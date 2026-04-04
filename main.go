package main

import (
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
				{Pattern: "https://api-mainnet.helius-rpc.com/*"},
				{Pattern: "https://mainnet.helius-rpc.com/*"},
				{Pattern: "https://api.mainnet-beta.solana.com/*"},
			},
		},
		Features: []string{},
	}
}

// GetRateLimits returns rate limit definitions for the Helius API.
func (p *HeliusTaxPlugin) GetRateLimits() []plugin.RateLimit {
	return []plugin.RateLimit{
		{
			Command: tax.CMD_START_IMPORT,
			Scope:   []plugin.RateLimitScope{plugin.RateLimitScopeAPIKey},
			RPS:     plugin.CalculateRPS(10, 1),
			Burst:   1,
		},
	}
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
