package main

import (
	"time"

	"github.com/plusev-terminal/go-plugin-common/logging"
	m "github.com/plusev-terminal/go-plugin-common/meta"
	"github.com/plusev-terminal/go-plugin-common/plugin"
	"github.com/plusev-terminal/go-plugin-common/requester"
	"github.com/plusev-terminal/go-plugin-common/tax"
	"github.com/plusev-terminal/go-plugin-common/wasmutils"
	"github.com/trading-peter/plusev_tax_solana_helius_plugin/helius"
)

// ============================================================================
// Main - Register the plugin
// ============================================================================

func init() {
	p := &HeliusTaxPlugin{}
	plugin.RegisterPlugin(p)
}

var log = logging.NewLogger("helius-solana-import")

func main() {}

// ============================================================================
// Plugin Implementation
// ============================================================================

// HeliusTaxPlugin implements the plugin.Plugin interface for importing
// Solana transaction history via the Helius API.
type HeliusTaxPlugin struct {
	config *plugin.ConfigStore
	client *helius.Client
}

// GetMeta returns the plugin metadata.
func (p *HeliusTaxPlugin) GetMeta() m.Meta {
	return m.Meta{
		PluginID:    "helius-solana-import",
		Name:        "Solana Helius Importer",
		AppID:       "plusev_taxes",
		Category:    "Import",
		Description: "Imports swaps and transfers from a Solana wallet using Helius API",
		Author:      "trading_peter",
		Version:     "v1.0.0",
		Tags:        []string{"solana", "helius", "crypto", "tax", "import"},
		Resources: m.ResourceAccess{
			AllowedNetworkTargets: []m.NetworkTargetRule{
				{
					Pattern: "https://api-mainnet.helius-rpc.com/*",
					// Enhanced Transactions API (GET /v0/addresses/...): shares the
					// "DAS & Enhanced APIs" budget — 2 requests/s on the Free plan,
					// per API key.
					// Source (retrieved 2026-10-31):
					//   - https://www.helius.dev/docs/billing/rate-limits (Standard Rate Limits)
					Limits: []m.RateLimitRule{
						// 2 rps "DAS & Enhanced APIs", Free plan, per key: https://www.helius.dev/docs/billing/rate-limits
						m.NewRateLimitRule("enhanced", 2, time.Second).
							WithLabel("Enhanced API (free plan)").
							PerCredential().
							ForPaths("/v0/"),
					},
				},
				{
					Pattern: "https://mainnet.helius-rpc.com/*",
					// JSON-RPC over "/" carries two Free-plan budgets: standard RPC
					// 10 requests/s, DAS 2 requests/s (both per API key). PerKey keys
					// the DAS rule on the JSON-RPC method so getAssetBatch gets
					// exactly its 2 rps budget; the plain RPC methods share the
					// 10 rps rule and additionally fall under a 2 rps per-method cap
					// (conservative: the docs keep separate buckets, but DAS and RPC
					// ride the same path so a rule cannot target only getAssetBatch).
					// Source (retrieved 2026-10-31):
					//   - https://www.helius.dev/docs/billing/rate-limits (Standard Rate Limits)
					Limits: []m.RateLimitRule{
						// 10 rps RPC, Free plan, per key: https://www.helius.dev/docs/billing/rate-limits
						m.NewRateLimitRule("rpc", 10, time.Second).
							WithLabel("RPC (free plan)").
							PerCredential(),
						// 2 rps DAS, Free plan, per key: https://www.helius.dev/docs/billing/rate-limits
						m.NewRateLimitRule("das", 2, time.Second).
							WithLabel("DAS API (free plan)").
							PerCredential().
							PerKey(),
					},
				},
				{
					Pattern: "https://api.mainnet-beta.solana.com/*",
					// Public Solana RPC (no API key; used only for closed stake
					// accounts), limited per IP: 100 requests per 10 s overall and
					// 40 requests per 10 s for a single RPC method. PerKey keys the
					// second rule on the JSON-RPC method.
					// Source (retrieved 2026-10-31):
					//   - https://solana.com/docs/references/clusters (Rate Limits)
					Limits: []m.RateLimitRule{
						// 100 requests/10 s per IP: https://solana.com/docs/references/clusters
						m.NewRateLimitRule("total", 100, 10*time.Second).
							WithLabel("Public RPC total (per IP)"),
						// 40 requests/10 s per method per IP: https://solana.com/docs/references/clusters
						m.NewRateLimitRule("per-method", 40, 10*time.Second).
							WithLabel("Public RPC per method (per IP)").
							PerKey(),
					},
				},
			},
		},
		Features: []string{},
	}
}

// GetRateLimits intentionally returns no legacy per-command limits: the Helius
// and public Solana RPC budgets are declared as manifest Limits on the network
// targets above, and an empty slice opts out of the legacy layer so requests
// are not double-throttled.
func (p *HeliusTaxPlugin) GetRateLimits() []plugin.RateLimit {
	return []plugin.RateLimit{}
}

// GetConfigFields returns the configuration fields needed by this plugin.
func (p *HeliusTaxPlugin) GetConfigFields() []plugin.ConfigField {
	if p.client == nil {
		p.client = helius.NewClient(requester.NewRequester())
		p.client.SleepFunc = wasmutils.Sleep
	}
	return p.client.GetConfigFields()
}

// OnInit is called when the plugin is initialized with user configuration.
func (p *HeliusTaxPlugin) OnInit(config *plugin.ConfigStore) error {
	p.config = config

	p.client = helius.NewClient(requester.NewRequester())
	p.client.SleepFunc = wasmutils.Sleep

	credentials := make(map[string]string)
	if apiKey := config.GetString("apiKey"); apiKey != "" {
		credentials["apiKey"] = apiKey
	}
	if walletAddress := config.GetString("walletAddress"); walletAddress != "" {
		credentials["walletAddress"] = walletAddress
	}
	if stakeAccounts := config.GetString("stakeAccounts"); stakeAccounts != "" {
		credentials["stakeAccounts"] = stakeAccounts
	}

	p.client.SetCredentials(credentials)

	return nil
}

// OnShutdown is called when the plugin is being shut down.
func (p *HeliusTaxPlugin) OnShutdown() error {
	return nil
}

// RegisterCommands registers all command handlers.
func (p *HeliusTaxPlugin) RegisterCommands(router *plugin.CommandRouter) {
	router.Register(tax.CMD_START_IMPORT, p.handleStartImport)
}
