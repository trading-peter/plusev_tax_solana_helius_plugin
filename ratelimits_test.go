package main

import (
	"reflect"
	"testing"
	"time"

	m "github.com/plusev-terminal/go-plugin-common/meta"
)

// TestRateLimitDeclarations pins the manifest rate limits so the declared
// budgets cannot silently drift. Numbers sourced 2026-10-31 from:
//   - https://www.helius.dev/docs/billing/rate-limits (Free plan: RPC 10 req/s,
//     DAS & Enhanced APIs 2 req/s, per API key)
//   - https://solana.com/docs/references/clusters (public RPC, per IP:
//     100 req/10 s total, 40 req/10 s per single RPC method)
func TestRateLimitDeclarations(t *testing.T) {
	targets := (&HeliusTaxPlugin{}).GetMeta().Resources.AllowedNetworkTargets

	want := map[string][]m.RateLimitRule{
		"https://api-mainnet.helius-rpc.com/*": {
			{
				ID:       "enhanced",
				Label:    "Enhanced API (free plan)",
				Limit:    2,
				WindowMs: (1 * time.Second).Milliseconds(),
				Scope:    m.RateLimitScopeCredential,
				Paths:    []string{"/v0/"},
			},
		},
		"https://mainnet.helius-rpc.com/*": {
			{
				ID:       "rpc",
				Label:    "RPC (free plan)",
				Limit:    10,
				WindowMs: (1 * time.Second).Milliseconds(),
				Scope:    m.RateLimitScopeCredential,
			},
			{
				ID:            "das",
				Label:         "DAS API (free plan)",
				Limit:         2,
				WindowMs:      (1 * time.Second).Milliseconds(),
				Scope:         m.RateLimitScopeCredential,
				PerKeyEnabled: true,
			},
		},
		"https://api.mainnet-beta.solana.com/*": {
			{
				ID:       "total",
				Label:    "Public RPC total (per IP)",
				Limit:    100,
				WindowMs: (10 * time.Second).Milliseconds(),
			},
			{
				ID:            "per-method",
				Label:         "Public RPC per method (per IP)",
				Limit:         40,
				WindowMs:      (10 * time.Second).Milliseconds(),
				PerKeyEnabled: true,
			},
		},
	}

	if len(targets) != len(want) {
		t.Fatalf("expected %d network targets, got %d: %+v", len(want), len(targets), targets)
	}

	for _, target := range targets {
		rules, ok := want[target.Pattern]
		if !ok {
			t.Fatalf("unexpected network target pattern %q", target.Pattern)
		}
		if target.TradingReserve != nil {
			t.Errorf("%s: expected no TradingReserve, got %v", target.Pattern, *target.TradingReserve)
		}
		got := target.Limits
		if len(got) != len(rules) {
			t.Fatalf("%s: expected %d rules, got %d: %+v", target.Pattern, len(rules), len(got), got)
		}
		for i, exp := range rules {
			if !reflect.DeepEqual(got[i], exp) {
				t.Errorf("%s rule %d: expected %+v, got %+v", target.Pattern, i, exp, got[i])
			}
		}
	}
}

// TestGetRateLimitsOptsOutOfLegacyLayer guards the explicit opt-out: manifest
// limits are declared above, so the legacy per-command limiter must be empty
// to avoid double throttling.
func TestGetRateLimitsOptsOutOfLegacyLayer(t *testing.T) {
	limits := (&HeliusTaxPlugin{}).GetRateLimits()
	if limits == nil {
		t.Fatal("GetRateLimits must return an empty slice, not nil, to keep the export")
	}
	if len(limits) != 0 {
		t.Fatalf("expected no legacy rate limits, got %+v", limits)
	}
}
