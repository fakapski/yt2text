package config

import "testing"

// clearPresetEnv blanks every preset-related environment variable so a test's
// result depends only on what it sets explicitly.
func clearPresetEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"CEREBRAS_API_KEY", "OPENROUTER_API_KEY", "SAMBANOVA_API_KEY",
		"CLOUDFLARE_API_TOKEN", "CLOUDFLARE_ACCOUNT_ID",
	} {
		t.Setenv(k, "")
	}
}

func names(ps []Provider) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Name
	}
	return out
}

func TestResolveChainDefaultFromEnv(t *testing.T) {
	clearPresetEnv(t)
	t.Setenv("CEREBRAS_API_KEY", "k")

	chain, err := Config{}.ResolveChain("")
	if err != nil {
		t.Fatalf("ResolveChain: %v", err)
	}
	if got := names(chain); len(got) != 1 || got[0] != "cerebras" {
		t.Fatalf("chain = %v, want [cerebras]", got)
	}
	p := chain[0]
	if p.APIBase != "https://api.cerebras.ai/v1" || p.Model != "gemma-4-31b" {
		t.Errorf("preset defaults not applied: base=%q model=%q", p.APIBase, p.Model)
	}
	if p.APIKey != "k" {
		t.Errorf("APIKey = %q, want k (from env)", p.APIKey)
	}
}

func TestResolveChainConfigExtendedByEnv(t *testing.T) {
	clearPresetEnv(t)
	t.Setenv("OPENROUTER_API_KEY", "orkey")

	cfg := Config{Providers: []Provider{{Name: "cerebras", APIKey: "ckey"}}}
	chain, err := cfg.ResolveChain("")
	if err != nil {
		t.Fatalf("ResolveChain: %v", err)
	}
	// Configured provider first, then presets with a key available in env.
	if got := names(chain); len(got) != 2 || got[0] != "cerebras" || got[1] != "openrouter" {
		t.Fatalf("chain = %v, want [cerebras openrouter]", got)
	}
}

func TestResolveChainSkipsKeyless(t *testing.T) {
	clearPresetEnv(t)
	// Only sambanova has a key; the rest are skipped silently.
	t.Setenv("SAMBANOVA_API_KEY", "s")

	chain, err := Config{}.ResolveChain("")
	if err != nil {
		t.Fatalf("ResolveChain: %v", err)
	}
	if got := names(chain); len(got) != 1 || got[0] != "sambanova" {
		t.Fatalf("chain = %v, want [sambanova]", got)
	}
}

func TestResolveChainCloudflareNeedsAccountID(t *testing.T) {
	clearPresetEnv(t)
	t.Setenv("CLOUDFLARE_API_TOKEN", "t")

	// Token but no account ID: unusable, so an explicit selection fails.
	if _, err := (Config{}).ResolveChain("cloudflare"); err == nil {
		t.Fatal("expected error when Cloudflare account ID is missing")
	}

	t.Setenv("CLOUDFLARE_ACCOUNT_ID", "acct123")
	chain, err := Config{}.ResolveChain("cloudflare")
	if err != nil {
		t.Fatalf("ResolveChain: %v", err)
	}
	want := "https://api.cloudflare.com/client/v4/accounts/acct123/ai/v1"
	if chain[0].APIBase != want {
		t.Errorf("APIBase = %q, want %q", chain[0].APIBase, want)
	}
}

func TestResolveChainNoProviderIsError(t *testing.T) {
	clearPresetEnv(t)
	if _, err := (Config{}).ResolveChain(""); err == nil {
		t.Fatal("expected error when no provider has a key")
	}
}

func TestResolveChainUnknownProvider(t *testing.T) {
	clearPresetEnv(t)
	if _, err := (Config{}).ResolveChain("nope"); err == nil {
		t.Fatal("expected error for unknown provider name")
	}
}

func TestUpsertProvider(t *testing.T) {
	var cfg Config
	cfg.UpsertProvider("cerebras", "", "k1", "", "")
	cfg.UpsertProvider("openrouter", "", "k2", "", "")
	// Update existing: only non-empty fields change, order preserved.
	cfg.UpsertProvider("cerebras", "", "k1-new", "custom-model", "")

	if len(cfg.Providers) != 2 {
		t.Fatalf("providers = %d, want 2", len(cfg.Providers))
	}
	if cfg.Providers[0].Name != "cerebras" || cfg.Providers[0].APIKey != "k1-new" {
		t.Errorf("cerebras not updated in place: %+v", cfg.Providers[0])
	}
	if cfg.Providers[0].Model != "custom-model" {
		t.Errorf("model not set: %+v", cfg.Providers[0])
	}
	if cfg.Providers[1].Name != "openrouter" || cfg.Providers[1].APIKey != "k2" {
		t.Errorf("openrouter clobbered: %+v", cfg.Providers[1])
	}
}
