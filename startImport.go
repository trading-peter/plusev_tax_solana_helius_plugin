package main

import (
	"fmt"
	"time"

	"github.com/plusev-terminal/go-plugin-common/plugin"
	"github.com/plusev-terminal/go-plugin-common/tax"
	"github.com/shopspring/decimal"
	"github.com/trading-peter/plusev_tax_solana_helius_plugin/helius"
)

const (
	maxPageSize = 100
	// wSOLMint is the wrapped SOL token mint address. In tokenTransfers, SOL movements
	// often appear as wSOL transfers. We treat these as native SOL equivalents.
	wSOLMint = "So11111111111111111111111111111111111111112"
	// minNativeLamports is the minimum native SOL amount (in lamports) for a transfer
	// to be worth recording. Tiny dust deposits (rent refunds, etc.) below this
	// threshold are skipped. 5000 lamports = 0.000005 SOL.
	minNativeLamports = 5000
)

// handleStartImport fetches Solana transactions from Helius and submits
// them as trades or transfers to the host depending on the transaction type.
func (p *HeliusTaxPlugin) handleStartImport(params map[string]any) plugin.Response {
	if p.client == nil {
		return plugin.ErrorResponseMsg("client not initialized")
	}

	walletAddr := p.client.WalletAddress()
	if walletAddr == "" {
		return plugin.ErrorResponseMsg("walletAddress is required")
	}

	importParams := tax.StartImportParamsFromMap(params)
	fromTime := importParams.ResolveFrom()
	toTime := importParams.ResolveTo()
	account := importParams.Account

	log.InfoWithData("Starting Helius import", map[string]any{
		"wallet": walletAddr,
		"from":   fromTime,
		"to":     toTime,
	})

	// Cache of mint address → resolved token info (symbol, decimals).
	tokenCache := map[string]helius.TokenInfo{
		"SOL": {Symbol: "SOL", Decimals: 9},
	}

	lastSignature := ""
	tradeCount := 0
	transferCount := 0
	swapFallbackCount := 0
	skippedTxCount := 0

	for {
		txs, err := p.client.FetchTransactions(lastSignature)
		if err != nil {
			return plugin.ErrorResponse(fmt.Errorf("error fetching from helius: %w", err))
		}

		if len(txs) == 0 {
			break
		}

		// Collect all unknown mints from this page and resolve them in one batch.
		if err := p.resolveTokens(txs, tokenCache); err != nil {
			log.WarnWithData("Failed to resolve token metadata, mints will be used as asset names", map[string]any{
				"error": err.Error(),
			})
		}

		shouldBreak := false
		for _, tx := range txs {
			txTime := time.Unix(tx.Timestamp, 0).UTC()
			if !fromTime.IsZero() && txTime.Before(fromTime) {
				shouldBreak = true
				break
			}
			lastSignature = tx.Signature

			// Helius returns newest-first; skip records newer than the upper bound
			// but keep paginating — older records within the window come later.
			if !toTime.IsZero() && txTime.After(toTime) {
				continue
			}

			if tx.Type == "SWAP" {
				fallbackCount, err := processSwap(tx, txTime, walletAddr, account, tokenCache)
				if err != nil {
					return plugin.ErrorResponse(err)
				}
				if fallbackCount >= 0 {
					// SWAP was processed as transfers (fallback path).
					swapFallbackCount++
					transferCount += fallbackCount
				} else {
					tradeCount++
				}
			} else {
				count, skipped, err := processTransfers(tx, txTime, walletAddr, account, tokenCache)
				if err != nil {
					return plugin.ErrorResponse(err)
				}
				transferCount += count
				skippedTxCount += skipped
			}
		}

		if shouldBreak || len(txs) < maxPageSize {
			break
		}
	}

	// Import staking rewards from configured stake accounts.
	stakingRewardCount := 0
	if stakeAccounts := p.client.StakeAccounts(); len(stakeAccounts) > 0 {
		count, err := p.importStakingRewards(stakeAccounts, account, fromTime)
		if err != nil {
			log.WarnWithData("Staking reward import failed", map[string]any{"error": err.Error()})
		} else {
			stakingRewardCount = count
			transferCount += count
		}
	}

	log.InfoWithData("Helius import finished", map[string]any{
		"trades":         tradeCount,
		"transfers":      transferCount,
		"totalSubmitted": tradeCount + transferCount,
		"swapFallbacks":  swapFallbackCount,
		"skippedRecords": skippedTxCount,
		"stakingRewards": stakingRewardCount,
	})

	return plugin.SuccessResponse(map[string]any{
		"trades":         tradeCount,
		"transfers":      transferCount,
		"totalSubmitted": tradeCount + transferCount,
		"swapFallbacks":  swapFallbackCount,
		"skippedRecords": skippedTxCount,
		"stakingRewards": stakingRewardCount,
	})
}

// importStakingRewards fetches inflation rewards for the given stake accounts
// by iterating over Solana epochs. Each reward is submitted as a DEPOSIT transfer
// with category "staking_reward".
//
// fromTime is used as a stop condition: once an epoch's block time is before fromTime,
// we stop iterating further back. Deduplication is handled by deterministic TxIDs —
// if a reward was already imported, SubmitTransfer will skip it.
func (p *HeliusTaxPlugin) importStakingRewards(stakeAccounts []string, account string, fromTime time.Time) (int, error) {
	// Check which stake accounts are closed (no longer on-chain).
	// Helius RPC returns null for getInflationReward on closed accounts,
	// so we query those via the public Solana RPC instead.
	closedAccounts := make(map[string]bool, len(stakeAccounts))
	var openAccounts, closedList []string
	for _, sa := range stakeAccounts {
		closed, err := p.client.IsAccountClosed(sa)
		if err != nil {
			log.WarnWithData("Failed to check if stake account is closed, assuming open", map[string]any{
				"stakeAccount": sa,
				"error":        err.Error(),
			})
			openAccounts = append(openAccounts, sa)
			continue
		}
		if closed {
			log.InfoWithData("Stake account is closed, will use public Solana RPC", map[string]any{
				"stakeAccount": sa,
			})
			closedAccounts[sa] = true
			closedList = append(closedList, sa)
		} else {
			openAccounts = append(openAccounts, sa)
		}
	}

	// Get the current epoch to know where to start.
	epochInfo, err := p.client.GetEpochInfo()
	if err != nil {
		return 0, fmt.Errorf("failed to get epoch info: %w", err)
	}

	currentEpoch := epochInfo.Epoch
	count := 0

	log.InfoWithData("Starting staking reward import", map[string]any{
		"stakeAccounts":  stakeAccounts,
		"openAccounts":   openAccounts,
		"closedAccounts": closedList,
		"currentEpoch":   currentEpoch,
	})

	// Iterate backwards from the current epoch. Solana epochs are ~2-3 days.
	// For each epoch, check its time first — stop once we're before fromTime.
	for epoch := currentEpoch; epoch > 0; epoch-- {
		// Check if this epoch is still within the import time range
		// by getting the block time of the epoch's first slot.
		if !fromTime.IsZero() {
			firstSlot := epochInfo.FirstSlotOfEpoch(epoch)

			epochTime, err := p.client.GetBlockTimeNear(firstSlot, false)
			if err != nil {
				log.WarnWithData("Failed to get block time for epoch, skipping", map[string]any{
					"epoch": epoch,
					"slot":  firstSlot,
					"error": err.Error(),
				})
				continue
			} else {
				log.DebugWithData("Epoch time check", map[string]any{
					"epoch":     epoch,
					"epochTime": time.Unix(epochTime, 0).UTC().Format(time.RFC3339),
					"fromTime":  fromTime.Format(time.RFC3339),
				})
			}

			if time.Unix(epochTime, 0).UTC().Before(fromTime) {
				log.InfoWithData("Reached epoch before import range, stopping", map[string]any{
					"epoch":     epoch,
					"epochTime": time.Unix(epochTime, 0).UTC().Format(time.RFC3339),
					"fromTime":  fromTime.Format(time.RFC3339),
				})
				break
			}
		}

		// Fetch rewards: open accounts via Helius, closed accounts via public RPC.
		rewards := make(map[string]*helius.InflationReward, len(stakeAccounts))

		if len(openAccounts) > 0 {
			openRewards, err := p.client.GetInflationReward(openAccounts, epoch, false)
			if err != nil {
				log.WarnWithData("Failed to fetch inflation reward (Helius) for epoch, skipping", map[string]any{
					"epoch": epoch,
					"error": err.Error(),
				})
			} else {
				for i, r := range openRewards {
					rewards[openAccounts[i]] = r
				}
			}
		}

		if len(closedList) > 0 {
			closedRewards, err := p.client.GetInflationReward(closedList, epoch, true)
			if err != nil {
				log.WarnWithData("Failed to fetch inflation reward (public RPC) for epoch, skipping", map[string]any{
					"epoch": epoch,
					"error": err.Error(),
				})
			} else {
				for i, r := range closedRewards {
					rewards[closedList[i]] = r
				}
			}
		}

		for _, stakeAddr := range stakeAccounts {
			reward := rewards[stakeAddr]
			if reward == nil || reward.Amount == 0 {
				continue
			}

			// Get the block time for this reward's effective slot.
			blockTime, err := p.client.GetBlockTime(reward.EffectiveSlot, false)
			if err != nil {
				log.WarnWithData("Failed to get block time for reward, skipping", map[string]any{
					"epoch": epoch,
					"slot":  reward.EffectiveSlot,
					"error": err.Error(),
				})
				continue
			}

			rewardTime := time.Unix(blockTime, 0).UTC()

			// Convert lamports to SOL.
			solAmount := decimal.NewFromInt(int64(reward.Amount)).Shift(-9)

			transfer := tax.PluginTransfer{
				TxID:             fmt.Sprintf("staking_reward_epoch_%d_%s", epoch, stakeAddr),
				Ts:               rewardTime.Format(time.RFC3339),
				Account:          account,
				Asset:            "SOL",
				Amount:           solAmount.String(),
				Action:           "DEPOSIT",
				TransferCategory: "staking_reward",
				Comment:          fmt.Sprintf("Staking reward epoch %d for %s", epoch, stakeAddr),
				Destination:      stakeAddr,
			}

			if err := tax.SubmitTransfer(transfer); err != nil {
				log.DebugWithData("Staking reward already imported, skipping", map[string]any{
					"epoch":        epoch,
					"stakeAccount": stakeAddr,
				})
				continue
			}
			count++
		}
	}

	log.InfoWithData("Staking reward import complete", map[string]any{
		"rewardCount": count,
	})

	return count, nil
}

// resolveTokens collects unknown SPL token mints from a page of transactions
// and batch-resolves them via the DAS API, populating the cache.
func (p *HeliusTaxPlugin) resolveTokens(txs []helius.HeliusTransaction, cache map[string]helius.TokenInfo) error {
	unknown := map[string]bool{}

	for _, tx := range txs {
		for _, tt := range tx.TokenTransfers {
			if _, ok := cache[tt.Mint]; !ok {
				unknown[tt.Mint] = true
			}
		}
		if swap := tx.Events.Swap; swap != nil {
			for _, t := range swap.TokenInputs {
				if _, ok := cache[t.Mint]; !ok {
					unknown[t.Mint] = true
				}
			}
			for _, t := range swap.TokenOutputs {
				if _, ok := cache[t.Mint]; !ok {
					unknown[t.Mint] = true
				}
			}
		}
	}

	if len(unknown) == 0 {
		return nil
	}

	mints := make([]string, 0, len(unknown))
	for m := range unknown {
		mints = append(mints, m)
	}

	resolved, err := p.client.GetAssetBatch(mints)
	if err != nil {
		return err
	}

	for mint, info := range resolved {
		cache[mint] = info
	}

	return nil
}

// tokenSymbol returns the resolved symbol for a mint, falling back to the mint address itself.
func tokenSymbol(mint string, cache map[string]helius.TokenInfo) string {
	if info, ok := cache[mint]; ok && info.Symbol != "" {
		return info.Symbol
	}
	return mint
}

// tokenDecimals returns the resolved decimals for a mint, defaulting to 0 if unknown.
func tokenDecimals(mint string, cache map[string]helius.TokenInfo) int {
	if info, ok := cache[mint]; ok {
		return info.Decimals
	}
	return 0
}

// hasResolvedDecimals returns true if the given mint has been resolved via the DAS API.
// Native SOL is always considered resolved.
func hasResolvedDecimals(mint string, cache map[string]helius.TokenInfo) bool {
	_, ok := cache[mint]
	return ok
}

// humanAmount shifts a raw integer amount string by the given number of decimals
// to produce a human-readable amount string.
func humanAmount(raw string, dec int) string {
	d, _ := decimal.NewFromString(raw)
	return d.Shift(int32(-dec)).String()
}

// humanPrice computes the human-readable price (quote per asset) from raw amounts and decimals.
func humanPrice(rawQuote, rawAsset decimal.Decimal, quoteDec, assetDec int) string {
	if rawAsset.IsZero() {
		return ""
	}
	humanQ := rawQuote.Shift(int32(-quoteDec))
	humanA := rawAsset.Shift(int32(-assetDec))
	return humanQ.Div(humanA).String()
}

// tradeValue computes Amount * Price from their string representations.
func tradeValue(amount, price string) string {
	a, _ := decimal.NewFromString(amount)
	p, _ := decimal.NewFromString(price)
	if a.IsZero() || p.IsZero() {
		return ""
	}
	return a.Mul(p).String()
}

// processSwap handles SWAP transactions. It uses the structured events.swap data
// from the Helius API when available, falling back to manual token flow aggregation.
// Returns (fallbackTransferCount, error). fallbackTransferCount is -1 when the swap
// was successfully submitted as a trade; >= 0 when it fell back to individual transfers.
func processSwap(tx helius.HeliusTransaction, txTime time.Time, walletAddr, account string, cache map[string]helius.TokenInfo) (int, error) {
	if swap := tx.Events.Swap; swap != nil {
		return processSwapFromEvent(tx, txTime, walletAddr, account, swap, cache)
	}
	return processSwapFromTransfers(tx, txTime, walletAddr, account, cache)
}

// findNetTokenFlow aggregates tokenTransfers for the wallet, excluding wSOL,
// and returns the mint and amount for the largest net-sent and
// net-received token. Sent amounts are returned as positive.
func findNetTokenFlow(transfers []helius.TokenTransfer, walletAddr string) (sentMint string, sentAmt decimal.Decimal, recvMint string, recvAmt decimal.Decimal) {
	flows := make(map[string]decimal.Decimal)
	for _, tt := range transfers {
		if tt.Mint == wSOLMint {
			continue
		}
		cur := flows[tt.Mint]
		if tt.FromUserAccount == walletAddr && tt.ToUserAccount != walletAddr {
			flows[tt.Mint] = cur.Sub(tt.TokenAmount)
		} else if tt.ToUserAccount == walletAddr && tt.FromUserAccount != walletAddr {
			flows[tt.Mint] = cur.Add(tt.TokenAmount)
		}
	}
	for mint, net := range flows {
		if net.IsNegative() && net.Neg().GreaterThan(sentAmt) {
			sentMint = mint
			sentAmt = net.Neg()
		} else if net.IsPositive() && net.GreaterThan(recvAmt) {
			recvMint = mint
			recvAmt = net
		}
	}
	return
}

// processSwapFromEvent uses the parsed events.swap structure for precise swap data.
func processSwapFromEvent(tx helius.HeliusTransaction, txTime time.Time, walletAddr, account string, swap *helius.SwapEvent, cache map[string]helius.TokenInfo) (int, error) {
	// Guard: if any token mint involved in the swap has unresolved decimals,
	// we cannot compute a correct price. Fall back to transfer import.
	for _, t := range swap.TokenInputs {
		if !hasResolvedDecimals(t.Mint, cache) {
			log.WarnWithData("SWAP has unresolved token decimals, falling back to transfers", map[string]any{"signature": tx.Signature, "mint": t.Mint})
			count, _, err := processTransfers(tx, txTime, walletAddr, account, cache)
			return count, err
		}
	}
	for _, t := range swap.TokenOutputs {
		if !hasResolvedDecimals(t.Mint, cache) {
			log.WarnWithData("SWAP has unresolved token decimals, falling back to transfers", map[string]any{"signature": tx.Signature, "mint": t.Mint})
			count, _, err := processTransfers(tx, txTime, walletAddr, account, cache)
			return count, err
		}
	}

	hasNativeIn := swap.NativeInput != nil && swap.NativeInput.Amount != "" && swap.NativeInput.Amount != "0"
	hasNativeOut := swap.NativeOutput != nil && swap.NativeOutput.Amount != "" && swap.NativeOutput.Amount != "0"
	hasTokenIn := len(swap.TokenInputs) > 0
	hasTokenOut := len(swap.TokenOutputs) > 0

	var asset, quote string
	var assetMint, quoteMint string
	var amount, price string

	switch {
	case hasTokenIn && hasTokenOut:
		// Token → Token swap
		in := swap.TokenInputs[0]
		out := swap.TokenOutputs[0]

		asset = tokenSymbol(out.Mint, cache)
		assetMint = out.Mint
		quote = tokenSymbol(in.Mint, cache)
		quoteMint = in.Mint

		amount = humanAmount(out.RawTokenAmount.TokenAmount, out.RawTokenAmount.Decimals)

		rawIn, _ := decimal.NewFromString(in.RawTokenAmount.TokenAmount)
		rawOut, _ := decimal.NewFromString(out.RawTokenAmount.TokenAmount)
		price = humanPrice(rawIn, rawOut, in.RawTokenAmount.Decimals, out.RawTokenAmount.Decimals)

	case hasNativeIn && hasTokenOut:
		// Possibly SOL → Token, but check tokenTransfers first: multi-hop swaps
		// (e.g. USDC → SOL → USA via Jupiter) report intermediate SOL as nativeInput
		// while the user actually spent a token.
		out := swap.TokenOutputs[0]
		asset = tokenSymbol(out.Mint, cache)
		assetMint = out.Mint
		amount = humanAmount(out.RawTokenAmount.TokenAmount, out.RawTokenAmount.Decimals)
		rawOut, _ := decimal.NewFromString(out.RawTokenAmount.TokenAmount)

		sentMint, sentAmt, _, _ := findNetTokenFlow(tx.TokenTransfers, walletAddr)
		if sentMint != "" && sentMint != out.Mint {
			// User actually sent a token (e.g. USDC), not SOL.
			qDec := tokenDecimals(sentMint, cache)
			quote = tokenSymbol(sentMint, cache)
			quoteMint = sentMint
			rawIn := sentAmt.Shift(int32(qDec))
			price = humanPrice(rawIn, rawOut, qDec, out.RawTokenAmount.Decimals)
		} else {
			quote = "SOL"
			rawIn, _ := decimal.NewFromString(swap.NativeInput.Amount)
			price = humanPrice(rawIn, rawOut, 9, out.RawTokenAmount.Decimals)
		}

	case hasTokenIn && hasNativeOut:
		// Possibly Token → SOL, but check tokenTransfers first: multi-hop swaps
		// may route through SOL internally while the user actually received a token.
		in := swap.TokenInputs[0]
		rawIn, _ := decimal.NewFromString(in.RawTokenAmount.TokenAmount)

		_, _, recvMint, recvAmt := findNetTokenFlow(tx.TokenTransfers, walletAddr)
		if recvMint != "" && recvMint != in.Mint {
			// User actually received a token (not SOL).
			aDec := tokenDecimals(recvMint, cache)
			asset = tokenSymbol(recvMint, cache)
			assetMint = recvMint
			quote = tokenSymbol(in.Mint, cache)
			quoteMint = in.Mint
			rawRecv := recvAmt.Shift(int32(aDec))
			amount = recvAmt.String()
			price = humanPrice(rawIn, rawRecv, in.RawTokenAmount.Decimals, aDec)
		} else {
			asset = "SOL"
			quote = tokenSymbol(in.Mint, cache)
			quoteMint = in.Mint
			amount = humanAmount(swap.NativeOutput.Amount, 9)
			rawOut, _ := decimal.NewFromString(swap.NativeOutput.Amount)
			price = humanPrice(rawIn, rawOut, in.RawTokenAmount.Decimals, 9)
		}

	case !hasTokenIn && !hasTokenOut && hasNativeOut:
		// Token → SOL via multi-route (e.g. Jupiter): top-level tokenInputs is empty,
		// token data only exists in innerSwaps. Find the token from tx.TokenTransfers.
		sentMint, sentHuman, _, _ := findNetTokenFlow(tx.TokenTransfers, walletAddr)
		if sentMint == "" {
			log.DebugWithData("SWAP event fallback: no sent token found, falling back to transfer processing", map[string]any{"signature": tx.Signature})
			return processSwapFromTransfers(tx, txTime, walletAddr, account, cache)
		}
		qDec := tokenDecimals(sentMint, cache)
		asset = "SOL"
		quote = tokenSymbol(sentMint, cache)
		quoteMint = sentMint
		amount = humanAmount(swap.NativeOutput.Amount, 9)
		rawSent := sentHuman.Shift(int32(qDec))
		nativeAmt, _ := decimal.NewFromString(swap.NativeOutput.Amount)
		price = humanPrice(rawSent, nativeAmt, qDec, 9)

	case !hasTokenIn && !hasTokenOut && hasNativeIn:
		// SOL → Token via multi-route: top-level tokenOutputs is empty.
		// Find the received token from tx.TokenTransfers.
		_, _, recvMint, recvHuman := findNetTokenFlow(tx.TokenTransfers, walletAddr)
		if recvMint == "" {
			log.DebugWithData("SWAP event fallback: no received token found, falling back to transfer processing", map[string]any{"signature": tx.Signature})
			return processSwapFromTransfers(tx, txTime, walletAddr, account, cache)
		}
		aDec := tokenDecimals(recvMint, cache)
		asset = tokenSymbol(recvMint, cache)
		assetMint = recvMint
		quote = "SOL"
		rawRecv := recvHuman.Shift(int32(aDec))
		amount = recvHuman.String()
		nativeAmt, _ := decimal.NewFromString(swap.NativeInput.Amount)
		price = humanPrice(nativeAmt, rawRecv, 9, aDec)

	default:
		log.DebugWithData("SWAP event fallback: no matching case, falling back to transfer processing", map[string]any{"signature": tx.Signature})
		return processSwapFromTransfers(tx, txTime, walletAddr, account, cache)
	}

	trade := tax.PluginTrade{
		TxID:         tx.Signature,
		Ts:           txTime.Format(time.RFC3339),
		Account:      account,
		Asset:        asset,
		AssetAddress: assetMint,
		Quote:        quote,
		QuoteAddress: quoteMint,
		Amount:       amount,
		Price:        price,
		Value:        tradeValue(amount, price),
		Action:       "BUY",
		OrderType:    "TAKER",
		Comment:      tx.Description,
	}

	if tx.FeePayer == walletAddr && tx.Fee > 0 {
		trade.FeeAmount = humanAmount(fmt.Sprintf("%d", tx.Fee), 9)
		trade.FeeCurrency = "SOL"
	}

	log.DebugWithData("Submitting SWAP as trade", map[string]any{"txId": trade.TxID, "asset": asset, "quote": quote, "amount": amount})
	if err := tax.SubmitTrade(trade); err != nil {
		return -1, err
	}
	return -1, nil
}

// processSwapFromTransfers handles SWAP transactions by aggregating net token flows per mint.
// Used as fallback when events.swap is not available.
func processSwapFromTransfers(tx helius.HeliusTransaction, txTime time.Time, walletAddr, account string, cache map[string]helius.TokenInfo) (int, error) {
	// Use the deterministic findNetTokenFlow helper which picks by largest magnitude.
	sentMint, sentAmount, receivedMint, receivedAmount := findNetTokenFlow(tx.TokenTransfers, walletAddr)

	// Guard: if any involved mint has unresolved decimals, fall back to transfers.
	if sentMint != "" && !hasResolvedDecimals(sentMint, cache) {
		log.WarnWithData("SWAP fallback has unresolved token decimals, submitting as transfers", map[string]any{"signature": tx.Signature, "mint": sentMint})
		count, _, err := processTransfers(tx, txTime, walletAddr, account, cache)
		return count, err
	}
	if receivedMint != "" && !hasResolvedDecimals(receivedMint, cache) {
		log.WarnWithData("SWAP fallback has unresolved token decimals, submitting as transfers", map[string]any{"signature": tx.Signature, "mint": receivedMint})
		count, _, err := processTransfers(tx, txTime, walletAddr, account, cache)
		return count, err
	}

	// Aggregate net SOL flow (excluding fee).
	var netSOL int64
	for _, nt := range tx.NativeTransfers {
		if nt.FromUserAccount == walletAddr && nt.ToUserAccount != walletAddr {
			netSOL -= int64(nt.Amount)
		} else if nt.ToUserAccount == walletAddr && nt.FromUserAccount != walletAddr {
			netSOL += int64(nt.Amount)
		}
	}

	var asset, quote string
	var assetMint, quoteMint string
	var amount, price string

	switch {
	case sentMint != "" && receivedMint != "":
		asset = tokenSymbol(receivedMint, cache)
		assetMint = receivedMint
		quote = tokenSymbol(sentMint, cache)
		quoteMint = sentMint
		amount = receivedAmount.String()
		if !receivedAmount.IsZero() {
			price = sentAmount.Div(receivedAmount).String()
		}

	case sentMint != "" && receivedMint == "" && netSOL > 0:
		asset = "SOL"
		quote = tokenSymbol(sentMint, cache)
		quoteMint = sentMint
		solHuman := decimal.NewFromInt(netSOL).Shift(-9)
		amount = solHuman.String()
		if !solHuman.IsZero() {
			price = sentAmount.Div(solHuman).String()
		}

	case receivedMint != "" && sentMint == "" && netSOL < 0:
		asset = tokenSymbol(receivedMint, cache)
		assetMint = receivedMint
		quote = "SOL"
		amount = receivedAmount.String()
		solSpent := decimal.NewFromInt(-netSOL).Shift(-9)
		if !receivedAmount.IsZero() {
			price = solSpent.Div(receivedAmount).String()
		}

	default:
		log.WarnWithData("SWAP transaction could not be parsed as trade, submitting as transfers", map[string]any{
			"signature": tx.Signature,
		})
		count, _, err := processTransfers(tx, txTime, walletAddr, account, cache)
		return count, err
	}

	trade := tax.PluginTrade{
		TxID:         tx.Signature,
		Ts:           txTime.Format(time.RFC3339),
		Account:      account,
		Asset:        asset,
		AssetAddress: assetMint,
		Quote:        quote,
		QuoteAddress: quoteMint,
		Amount:       amount,
		Price:        price,
		Value:        tradeValue(amount, price),
		Action:       "BUY",
		OrderType:    "TAKER",
		Comment:      tx.Description,
	}

	if tx.FeePayer == walletAddr && tx.Fee > 0 {
		trade.FeeAmount = humanAmount(fmt.Sprintf("%d", tx.Fee), 9)
		trade.FeeCurrency = "SOL"
	}

	log.DebugWithData("Submitting SWAP (from transfers) as trade", map[string]any{"txId": trade.TxID, "asset": asset, "quote": quote, "amount": amount})
	if err := tax.SubmitTrade(trade); err != nil {
		return -1, err
	}
	return -1, nil
}

// processTransfers handles non-swap transactions by submitting individual transfer
// records for each native SOL and SPL token movement involving the wallet.
func processTransfers(tx helius.HeliusTransaction, txTime time.Time, walletAddr, account string, cache map[string]helius.TokenInfo) (int, int, error) {
	count := 0
	skipped := 0
	feeAttached := false

	for i, nt := range tx.NativeTransfers {
		if nt.FromUserAccount != walletAddr && nt.ToUserAccount != walletAddr {
			skipped++
			continue
		}

		// Skip dust transfers (rent refunds, protocol micro-deposits, etc.)
		if nt.Amount < minNativeLamports {
			log.DebugWithData("Skipping dust native transfer", map[string]any{
				"signature": tx.Signature, "index": i, "amount": nt.Amount,
			})
			skipped++
			continue
		}

		action := "DEPOSIT"
		if nt.FromUserAccount == walletAddr {
			action = "WITHDRAWAL"
		}

		transfer := tax.PluginTransfer{
			TxID:        fmt.Sprintf("%s:native:%d", tx.Signature, i),
			Ts:          txTime.Format(time.RFC3339),
			Account:     account,
			Asset:       "SOL",
			Amount:      humanAmount(fmt.Sprintf("%d", nt.Amount), 9),
			Action:      action,
			Comment:     tx.Description,
			Source:      nt.FromUserAccount,
			Destination: nt.ToUserAccount,
		}

		if !feeAttached && tx.FeePayer == walletAddr && tx.Fee > 0 {
			transfer.Fee = humanAmount(fmt.Sprintf("%d", tx.Fee), 9)
			transfer.FeeCurrency = "SOL"
			feeAttached = true
		}

		log.DebugWithData("Submitting native transfer", map[string]any{"txId": transfer.TxID, "action": action, "amount": transfer.Amount})
		if err := tax.SubmitTransfer(transfer); err != nil {
			return count, skipped, fmt.Errorf("error submitting native transfer: %w", err)
		}
		count++
	}

	for i, tt := range tx.TokenTransfers {
		if tt.FromUserAccount != walletAddr && tt.ToUserAccount != walletAddr {
			skipped++
			continue
		}

		// Skip wSOL token transfers — these duplicate native SOL transfers
		// and would cause double-counting (e.g. wrap/unwrap operations).
		if tt.Mint == wSOLMint {
			log.DebugWithData("Skipping wSOL token transfer (covered by native transfers)", map[string]any{
				"signature": tx.Signature, "index": i,
			})
			skipped++
			continue
		}

		action := "DEPOSIT"
		if tt.FromUserAccount == walletAddr {
			action = "WITHDRAWAL"
		}

		transfer := tax.PluginTransfer{
			TxID:         fmt.Sprintf("%s:token:%d", tx.Signature, i),
			Ts:           txTime.Format(time.RFC3339),
			Account:      account,
			Asset:        tokenSymbol(tt.Mint, cache),
			AssetAddress: tt.Mint,
			Amount:       tt.TokenAmount.String(),
			Action:       action,
			Comment:      tx.Description,
			Source:       tt.FromUserAccount,
			Destination:  tt.ToUserAccount,
		}

		if !feeAttached && tx.FeePayer == walletAddr && tx.Fee > 0 {
			transfer.Fee = humanAmount(fmt.Sprintf("%d", tx.Fee), 9)
			transfer.FeeCurrency = "SOL"
			feeAttached = true
		}

		log.DebugWithData("Submitting token transfer", map[string]any{"txId": transfer.TxID, "asset": transfer.Asset, "action": action, "amount": transfer.Amount})
		if err := tax.SubmitTransfer(transfer); err != nil {
			return count, skipped, fmt.Errorf("error submitting token transfer: %w", err)
		}
		count++
	}

	return count, skipped, nil
}
