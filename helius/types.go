package helius

import "github.com/shopspring/decimal"

// HeliusTransaction represents a parsed transaction from the Helius Enhanced Transactions API.
type HeliusTransaction struct {
	Description string `json:"description"`
	Type        string `json:"type"`
	Source      string `json:"source"`
	Fee         uint64 `json:"fee"`
	FeePayer    string `json:"feePayer"`
	Signature   string `json:"signature"`
	Slot        uint64 `json:"slot"`
	Timestamp   int64  `json:"timestamp"`

	NativeTransfers []NativeTransfer `json:"nativeTransfers"`
	TokenTransfers  []TokenTransfer  `json:"tokenTransfers"`
	Events          Events           `json:"events"`
}

// NativeTransfer represents a SOL transfer within a transaction.
type NativeTransfer struct {
	FromUserAccount string `json:"fromUserAccount"`
	ToUserAccount   string `json:"toUserAccount"`
	Amount          uint64 `json:"amount"`
}

// TokenTransfer represents an SPL token transfer within a transaction.
type TokenTransfer struct {
	FromUserAccount string          `json:"fromUserAccount"`
	ToUserAccount   string          `json:"toUserAccount"`
	Mint            string          `json:"mint"`
	TokenAmount     decimal.Decimal `json:"tokenAmount"`
}

// Events contains parsed event data from the Helius API.
type Events struct {
	Swap *SwapEvent `json:"swap,omitempty"`
}

// SwapEvent represents a parsed swap from an enhanced transaction.
type SwapEvent struct {
	NativeInput  *NativeSwapAmount  `json:"nativeInput,omitempty"`
	NativeOutput *NativeSwapAmount  `json:"nativeOutput,omitempty"`
	TokenInputs  []SwapToken        `json:"tokenInputs"`
	TokenOutputs []SwapToken        `json:"tokenOutputs"`
	NativeFees   []NativeSwapAmount `json:"nativeFees"`
	TokenFees    []SwapToken        `json:"tokenFees"`
	InnerSwaps   []any              `json:"innerSwaps"`
}

// NativeSwapAmount represents a SOL amount in a swap event.
type NativeSwapAmount struct {
	Account string `json:"account"`
	Amount  string `json:"amount"`
}

// SwapToken represents a token leg in a swap event.
type SwapToken struct {
	UserAccount    string         `json:"userAccount"`
	TokenAccount   string         `json:"tokenAccount"`
	Mint           string         `json:"mint"`
	RawTokenAmount RawTokenAmount `json:"rawTokenAmount"`
}

// RawTokenAmount contains the raw token amount string and its decimal precision.
type RawTokenAmount struct {
	TokenAmount string `json:"tokenAmount"`
	Decimals    int    `json:"decimals"`
}

// TokenInfo holds resolved metadata for an SPL token mint.
type TokenInfo struct {
	Symbol   string
	Decimals int
}
