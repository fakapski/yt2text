package config

import (
	"fmt"
	"os"
	"strings"
)

// accountPlaceholder is substituted with the account ID in a preset base URL
// (used by Cloudflare Workers AI, whose endpoint embeds the account ID).
const accountPlaceholder = "{account_id}"

// preset holds the built-in defaults for a known provider. All values are
// verified against provider documentation; the free-tier model rosters churn,
// so Model is a sensible non-reasoning instruct default the user can override.
type preset struct {
	apiBase    string
	model      string
	envKey     string            // environment variable holding the API key/token
	accountEnv string            // environment variable holding the account ID, if any
	chunkSize  int               // per-provider chunk override (0 = use global default)
	rpm        int               // client-side requests-per-minute cap (0 = no limit)
	headers    map[string]string // extra HTTP headers to send
}

// presetOrder is the default fallback chain: try each in turn. Ordered so the
// most generous free daily budget (Cerebras, token-metered) leads, with
// OpenRouter and SambaNova as broad fallbacks and Cloudflare last (its endpoint
// needs an account ID, so it stays opt-in).
var presetOrder = []string{"cerebras", "openrouter", "sambanova", "cloudflare"}

var presets = map[string]preset{
	"cerebras": {
		apiBase: "https://api.cerebras.ai/v1",
		// gemma-4-31b is a non-reasoning instruct model — the best fit for
		// beautifying subtitles (the former llama-3.3-70b default was retired
		// and now 404s). Cerebras' free roster churns; verify with GET /v1/models.
		model:     "gemma-4-31b",
		envKey:    "CEREBRAS_API_KEY",
		chunkSize: 6000, // free tier caps context at 8k tokens
		// Free tier allows 5 requests/minute (token budget is generous at ~1M/day,
		// and 5 chunks of 6k chars stay well under the 30k tokens/min cap, so only
		// request rate needs throttling). Client-side limiting avoids 429s.
		rpm: 5,
	},
	"openrouter": {
		apiBase: "https://openrouter.ai/api/v1",
		// No free Gemma 4 on OpenRouter; gemma-3-27b-it is the closest free
		// non-reasoning Gemma. Model IDs are provider-specific — verify at
		// https://openrouter.ai/models.
		model:  "google/gemma-3-27b-it:free",
		envKey: "OPENROUTER_API_KEY",
		headers: map[string]string{
			"HTTP-Referer": "https://github.com/fakapski/yt2text",
			"X-Title":      "yt2text",
		},
	},
	"sambanova": {
		apiBase: "https://api.sambanova.ai/v1",
		// SambaNova hosts Gemma 4 31B (its own capitalized ID). Verify at
		// https://docs.sambanova.ai/docs/en/models/sambacloud-models.
		model:  "Gemma-4-31B-it",
		envKey: "SAMBANOVA_API_KEY",
	},
	"cloudflare": {
		apiBase: "https://api.cloudflare.com/client/v4/accounts/" + accountPlaceholder + "/ai/v1",
		// Cloudflare has no Gemma 4; gemma-3-12b-it is the current Gemma. Verify
		// at https://developers.cloudflare.com/workers-ai/models.
		model:      "@cf/google/gemma-3-12b-it",
		envKey:     "CLOUDFLARE_API_TOKEN",
		accountEnv: "CLOUDFLARE_ACCOUNT_ID",
	},
}

// PresetNames returns the built-in provider names in default fallback order.
func PresetNames() []string {
	names := make([]string, len(presetOrder))
	copy(names, presetOrder)
	return names
}

// IsPreset reports whether name refers to a built-in provider preset.
func IsPreset(name string) bool {
	_, ok := presets[name]
	return ok
}

// ResolveChain builds the ordered list of ready-to-use providers.
//
// The base list is the user's configured Providers followed by any built-in
// presets not already listed, so a preset whose key is present in the
// environment extends the fallback chain even after other providers have been
// saved. Each provider inherits its preset's defaults for blank fields and its
// API key/account ID from the environment when not set explicitly. Providers
// still missing a key (or account ID) are skipped, since they cannot be used.
// If only is non-empty, the chain is restricted to that single provider.
func (cfg Config) ResolveChain(only string) ([]Provider, error) {
	base := make([]Provider, 0, len(cfg.Providers)+len(presetOrder))
	base = append(base, cfg.Providers...)
	for _, n := range presetOrder {
		if !containsProvider(base, n) {
			base = append(base, Provider{Name: n})
		}
	}

	if only != "" && !IsPreset(only) && !containsProvider(base, only) {
		return nil, fmt.Errorf("неизвестный провайдер %q (известные пресеты: %s)",
			only, strings.Join(presetOrder, ", "))
	}

	var out []Provider
	for _, p := range base {
		if only != "" && p.Name != only {
			continue
		}
		if rp, ok := resolveOne(p); ok {
			out = append(out, rp)
		}
	}

	if len(out) == 0 {
		if only != "" {
			return nil, fmt.Errorf("у провайдера %q нет API-ключа: задайте его через `yt2text config --provider %s --api-key ...` или переменную окружения %s",
				only, only, envKeyHint(only))
		}
		return nil, fmt.Errorf("не настроен ни один AI-провайдер; зарегистрируйтесь (бесплатно, без карты) у одного из %s и задайте ключ, например `yt2text config --provider cerebras --api-key ...`",
			strings.Join(presetOrder, ", "))
	}
	return out, nil
}

// resolveOne fills a provider from its preset and environment, returning false
// if it lacks the credentials needed to be usable.
func resolveOne(p Provider) (Provider, bool) {
	if pr, ok := presets[p.Name]; ok {
		if p.APIBase == "" {
			p.APIBase = pr.apiBase
		}
		if p.Model == "" {
			p.Model = pr.model
		}
		if p.ChunkSize == 0 {
			p.ChunkSize = pr.chunkSize
		}
		if p.RequestsPerMinute == 0 {
			p.RequestsPerMinute = pr.rpm
		}
		if p.APIKey == "" {
			p.APIKey = os.Getenv(pr.envKey)
		}
		if pr.accountEnv != "" && p.AccountID == "" {
			p.AccountID = os.Getenv(pr.accountEnv)
		}
		p.Headers = pr.headers
	}

	if p.APIKey == "" || p.Model == "" || p.APIBase == "" {
		return p, false
	}
	if strings.Contains(p.APIBase, accountPlaceholder) {
		if p.AccountID == "" {
			return p, false
		}
		p.APIBase = strings.ReplaceAll(p.APIBase, accountPlaceholder, p.AccountID)
	}
	return p, true
}

func containsProvider(ps []Provider, name string) bool {
	for _, p := range ps {
		if p.Name == name {
			return true
		}
	}
	return false
}

// envKeyHint returns the API-key environment variable for a preset, for use in
// error messages.
func envKeyHint(name string) string {
	if pr, ok := presets[name]; ok {
		return pr.envKey
	}
	return "the provider's API key"
}

// UpsertProvider adds or updates a named provider in the chain, overwriting only
// the non-empty fields supplied. New providers are appended (preserving order).
func (cfg *Config) UpsertProvider(name, apiBase, apiKey, model, accountID string) {
	for i := range cfg.Providers {
		if cfg.Providers[i].Name == name {
			setIfNotEmpty(&cfg.Providers[i].APIBase, apiBase)
			setIfNotEmpty(&cfg.Providers[i].APIKey, apiKey)
			setIfNotEmpty(&cfg.Providers[i].Model, model)
			setIfNotEmpty(&cfg.Providers[i].AccountID, accountID)
			return
		}
	}
	cfg.Providers = append(cfg.Providers, Provider{
		Name:      name,
		APIBase:   apiBase,
		APIKey:    apiKey,
		Model:     model,
		AccountID: accountID,
	})
}

func setIfNotEmpty(dst *string, v string) {
	if v != "" {
		*dst = v
	}
}
