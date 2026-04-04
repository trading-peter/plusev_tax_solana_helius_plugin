package helius

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/plusev-terminal/go-plugin-common/logging"
	"github.com/plusev-terminal/go-plugin-common/plugin"
	"github.com/plusev-terminal/go-plugin-common/requester"
	rt "github.com/plusev-terminal/go-plugin-common/requester/types"
)

const (
	baseURL      = "https://api-mainnet.helius-rpc.com"
	dasBaseURL   = "https://mainnet.helius-rpc.com"
	publicRPCURL = "https://api.mainnet-beta.solana.com"

	heliusRateLimit    = 150 * time.Millisecond
	publicRPCRateLimit = 5 * time.Second
)

// Client is the Helius API client for fetching Solana transaction history.
type Client struct {
	requester     rt.RequestDoer
	log           *logging.Logger
	apiKey        string
	walletAddress string
	stakeAccounts []string
	SleepFunc     func(time.Duration) // injected sleep function (e.g. wasmutils.Sleep)
}

// NewClient creates a new Helius API client.
func NewClient(req rt.RequestDoer) *Client {
	return &Client{
		requester: req,
		log:       logging.NewLogger("helius-solana-import"),
	}
}

func (c *Client) SetCredentials(creds map[string]string) {
	if apiKey, ok := creds["apiKey"]; ok {
		c.apiKey = apiKey
	}
	if addr, ok := creds["walletAddress"]; ok {
		c.walletAddress = addr
	}
	if sa, ok := creds["stakeAccounts"]; ok && sa != "" {
		var accounts []string
		for _, a := range strings.Split(sa, ",") {
			a = strings.TrimSpace(a)
			if a != "" {
				accounts = append(accounts, a)
			}
		}
		c.stakeAccounts = accounts
	}
}

// WalletAddress returns the configured wallet address.
func (c *Client) WalletAddress() string {
	return c.walletAddress
}

// StakeAccounts returns the configured stake account addresses.
func (c *Client) StakeAccounts() []string {
	return c.stakeAccounts
}

// GetConfigFields returns the configuration fields for the Helius plugin.
func (c *Client) GetConfigFields() []plugin.ConfigField {
	return []plugin.ConfigField{
		{
			Name:        "apiKey",
			Label:       "Helius API Key",
			Type:        "secret",
			Required:    true,
			Encrypt:     true,
			Mask:        true,
			Description: "Your free tier Helius API key",
		},
		{
			Name:        "walletAddress",
			Label:       "Solana Wallet Address",
			Type:        "text",
			Required:    true,
			Description: "The Solana wallet address to import transactions for",
		},
		{
			Name:        "stakeAccounts",
			Label:       "Stake Account Addresses",
			Type:        "text",
			Required:    false,
			Description: "Comma-separated list of Solana stake account addresses to import staking rewards from",
		},
	}
}

// FetchTransactions fetches parsed transactions for the configured wallet from the Helius API.
// If lastSignature is non-empty, it is used as a pagination cursor to fetch older transactions.
func (c *Client) FetchTransactions(lastSignature string) ([]HeliusTransaction, error) {
	url := fmt.Sprintf("%s/v0/addresses/%s/transactions?api-key=%s&limit=100", baseURL, c.walletAddress, c.apiKey)
	if lastSignature != "" {
		url += "&before=" + lastSignature
	}

	req := &rt.Request{
		Method: "GET",
		URL:    url,
	}

	var txs []HeliusTransaction
	resp, err := c.requester.Send(req, &txs)
	if err != nil {
		return nil, fmt.Errorf("helius request failed: %w", err)
	}

	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("helius API returned %d: %s", resp.Status, string(resp.Body))
	}

	return txs, nil
}

// NewRequester creates a standard requester for use with the client.
func NewRequester() rt.RequestDoer {
	return requester.NewRequester()
}

// GetAssetBatch resolves token metadata (symbol, decimals) for a batch of mint addresses
// using the Helius DAS API (getAssetBatch). Returns a map of mint → TokenInfo.
func (c *Client) GetAssetBatch(mints []string) (map[string]TokenInfo, error) {
	if len(mints) == 0 {
		return nil, nil
	}

	url := fmt.Sprintf("%s/?api-key=%s", dasBaseURL, c.apiKey)

	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "resolve-tokens",
		"method":  "getAssetBatch",
		"params": map[string]any{
			"ids": mints,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal DAS request: %w", err)
	}

	req := &rt.Request{
		Method:  "POST",
		URL:     url,
		Headers: map[string]string{"Content-Type": "application/json"},
		Body:    body,
	}

	var dasResp struct {
		Result []struct {
			ID      string `json:"id"`
			Content *struct {
				Metadata *struct {
					Symbol string `json:"symbol"`
				} `json:"metadata"`
			} `json:"content"`
			TokenInfo *struct {
				Decimals int `json:"decimals"`
			} `json:"token_info"`
		} `json:"result"`
	}

	resp, err := c.requester.Send(req, &dasResp)
	if err != nil {
		return nil, fmt.Errorf("DAS getAssetBatch failed: %w", err)
	}

	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("DAS API returned %d: %s", resp.Status, string(resp.Body))
	}

	result := make(map[string]TokenInfo, len(dasResp.Result))
	for _, asset := range dasResp.Result {
		info := TokenInfo{}
		if asset.Content != nil && asset.Content.Metadata != nil {
			info.Symbol = asset.Content.Metadata.Symbol
		}
		if asset.TokenInfo != nil {
			info.Decimals = asset.TokenInfo.Decimals
		}
		result[asset.ID] = info
	}

	return result, nil
}

// EpochInfo holds the current epoch information from the Solana RPC.
type EpochInfo struct {
	Epoch        uint64 `json:"epoch"`
	SlotIndex    uint64 `json:"slotIndex"`
	SlotsInEpoch uint64 `json:"slotsInEpoch"`
	AbsoluteSlot uint64 `json:"absoluteSlot"`
}

// FirstSlotOfEpoch computes the first slot of a given epoch based on the current epoch info.
func (e *EpochInfo) FirstSlotOfEpoch(epoch uint64) uint64 {
	currentFirstSlot := e.AbsoluteSlot - e.SlotIndex
	if epoch >= e.Epoch {
		return currentFirstSlot + (epoch-e.Epoch)*e.SlotsInEpoch
	}
	return currentFirstSlot - (e.Epoch-epoch)*e.SlotsInEpoch
}

// IsAccountClosed checks if a Solana account is closed (no longer exists on-chain).
func (c *Client) IsAccountClosed(address string) (bool, error) {
	c.rateLimit(false)

	url := fmt.Sprintf("%s/?api-key=%s", dasBaseURL, c.apiKey)

	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "get-account-info",
		"method":  "getAccountInfo",
		"params":  []any{address, map[string]any{"encoding": "jsonParsed"}},
	})
	if err != nil {
		return false, fmt.Errorf("failed to marshal getAccountInfo request: %w", err)
	}

	req := &rt.Request{
		Method:  "POST",
		URL:     url,
		Headers: map[string]string{"Content-Type": "application/json"},
		Body:    body,
	}

	var rpcResp struct {
		Result struct {
			Value *json.RawMessage `json:"value"`
		} `json:"result"`
	}

	resp, err := c.requester.Send(req, &rpcResp)
	if err != nil {
		return false, fmt.Errorf("getAccountInfo failed: %w", err)
	}
	if resp.Status != http.StatusOK {
		return false, fmt.Errorf("getAccountInfo returned %d: %s", resp.Status, string(resp.Body))
	}

	return rpcResp.Result.Value == nil, nil
}

// rateLimit sleeps for the appropriate duration based on which RPC endpoint is being used.
func (c *Client) rateLimit(usePublicRPC bool) {
	if c.SleepFunc == nil {
		return
	}

	if usePublicRPC {
		c.SleepFunc(publicRPCRateLimit)
	} else {
		c.SleepFunc(heliusRateLimit)
	}
}

// rpcURLForStaking returns the public Solana RPC URL if usePublicRPC is true,
// otherwise returns the Helius RPC URL with API key.
func (c *Client) rpcURLForStaking(usePublicRPC bool) string {
	if usePublicRPC {
		return publicRPCURL
	}
	return fmt.Sprintf("%s/?api-key=%s", dasBaseURL, c.apiKey)
}

// GetEpochInfo returns the current epoch info from the Solana RPC.
func (c *Client) GetEpochInfo() (*EpochInfo, error) {
	url := fmt.Sprintf("%s/?api-key=%s", dasBaseURL, c.apiKey)

	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "get-epoch-info",
		"method":  "getEpochInfo",
	})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal getEpochInfo request: %w", err)
	}

	req := &rt.Request{
		Method:  "POST",
		URL:     url,
		Headers: map[string]string{"Content-Type": "application/json"},
		Body:    body,
	}

	var rpcResp struct {
		Result EpochInfo `json:"result"`
	}

	resp, err := c.requester.Send(req, &rpcResp)
	if err != nil {
		return nil, fmt.Errorf("getEpochInfo failed: %w", err)
	}
	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("getEpochInfo returned %d: %s", resp.Status, string(resp.Body))
	}

	return &rpcResp.Result, nil
}

// InflationReward holds the staking reward data for a single epoch.
type InflationReward struct {
	Epoch         uint64 `json:"epoch"`
	EffectiveSlot uint64 `json:"effectiveSlot"`
	Amount        uint64 `json:"amount"`
	PostBalance   uint64 `json:"postBalance"`
}

// GetInflationReward fetches the staking reward for the given addresses at a specific epoch.
// Returns nil entries for addresses that have no reward for that epoch.
// If usePublicRPC is true, uses the public Solana RPC (needed for closed stake accounts).
func (c *Client) GetInflationReward(addresses []string, epoch uint64, usePublicRPC bool) ([]*InflationReward, error) {
	c.rateLimit(usePublicRPC)

	url := c.rpcURLForStaking(usePublicRPC)

	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "get-inflation-reward",
		"method":  "getInflationReward",
		"params": []any{
			addresses,
			map[string]any{"epoch": epoch},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal getInflationReward request: %w", err)
	}

	req := &rt.Request{
		Method:  "POST",
		URL:     url,
		Headers: map[string]string{"Content-Type": "application/json"},
		Body:    body,
	}

	var rpcResp struct {
		Result []*InflationReward `json:"result"`
	}

	resp, err := c.requester.Send(req, &rpcResp)
	if err != nil {
		return nil, fmt.Errorf("getInflationReward failed: %w", err)
	}

	if resp.Status != http.StatusOK {
		return nil, fmt.Errorf("getInflationReward returned %d: %s", resp.Status, string(resp.Body))
	}

	return rpcResp.Result, nil
}

// GetBlockTime returns the estimated production time of a block as a Unix timestamp.
// If usePublicRPC is true, uses the public Solana RPC.
func (c *Client) GetBlockTime(slot uint64, usePublicRPC bool) (int64, error) {
	c.rateLimit(usePublicRPC)

	url := c.rpcURLForStaking(usePublicRPC)

	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      "get-block-time",
		"method":  "getBlockTime",
		"params":  []uint64{slot},
	})
	if err != nil {
		return 0, fmt.Errorf("failed to marshal getBlockTime request: %w", err)
	}

	req := &rt.Request{
		Method:  "POST",
		URL:     url,
		Headers: map[string]string{"Content-Type": "application/json"},
		Body:    body,
	}

	var rpcResp struct {
		Result *int64 `json:"result"`
	}

	resp, err := c.requester.Send(req, &rpcResp)
	if err != nil {
		return 0, fmt.Errorf("getBlockTime failed: %w", err)
	}
	if resp.Status != http.StatusOK {
		return 0, fmt.Errorf("getBlockTime returned %d: %s", resp.Status, string(resp.Body))
	}

	if rpcResp.Result == nil {
		return 0, fmt.Errorf("getBlockTime returned null for slot %d", slot)
	}

	return *rpcResp.Result, nil
}

// GetBlockTimeNear returns the block time for the given slot, or if that slot
// was skipped, tries the next few slots until a valid one is found.
func (c *Client) GetBlockTimeNear(slot uint64, usePublicRPC bool) (int64, error) {
	for i := 0; i < 50; i++ {
		t, err := c.GetBlockTime(slot+uint64(i), usePublicRPC)
		if err == nil {
			return t, nil
		}
	}
	return 0, fmt.Errorf("getBlockTimeNear: no valid block time found in slots %d–%d", slot, slot+49)
}
