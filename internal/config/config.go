// Package config loads and persists yt2text settings, merging them from
// (in priority order) CLI flags, environment variables, the config file and
// built-in defaults.
package config

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// Config holds all tunable settings for the utility.
type Config struct {
	// Providers is the ordered AI fallback chain: each entry is tried in turn
	// when the previous one is unavailable or rate-limited. An entry whose Name
	// matches a built-in preset (see presets.go) inherits that preset's base
	// URL, default model and API-key environment variable for any field left
	// blank here.
	Providers []Provider `yaml:"providers,omitempty"`

	// Global settings shared by all providers (a provider may override
	// Temperature / MaxTokens / ChunkSize individually).
	Temperature  float64 `yaml:"temperature,omitempty"`
	TimeoutSec   int     `yaml:"timeout,omitempty"`
	SystemPrompt string  `yaml:"system_prompt,omitempty"`
	Proxy        string  `yaml:"proxy,omitempty"`

	// Legacy single-provider fields, kept for backward compatibility. When
	// Providers is empty and APIBase/Model are set, they are treated as one
	// manual provider.
	APIBase string `yaml:"api_base,omitempty"`
	APIKey  string `yaml:"api_key,omitempty"`
	Model   string `yaml:"model,omitempty"`
}

// Provider describes one AI endpoint in the fallback chain. Fields left blank
// are filled from the matching built-in preset (when Name is a known preset)
// and from global Config settings.
type Provider struct {
	Name        string  `yaml:"name"`
	APIBase     string  `yaml:"api_base,omitempty"`
	APIKey      string  `yaml:"api_key,omitempty"`
	Model       string  `yaml:"model,omitempty"`
	AccountID   string  `yaml:"account_id,omitempty"` // Cloudflare-style URL templating
	Temperature float64 `yaml:"temperature,omitempty"`
	MaxTokens   int     `yaml:"max_tokens,omitempty"`
	ChunkSize   int     `yaml:"chunk_size,omitempty"`

	// RequestsPerMinute caps client-side request rate to stay under a provider's
	// free-tier limit (0 = no limit). Inherited from the preset when left blank.
	RequestsPerMinute int `yaml:"requests_per_minute,omitempty"`

	// Headers are extra HTTP headers sent with each request (from the preset,
	// e.g. OpenRouter attribution). Not persisted to the config file.
	Headers map[string]string `yaml:"-"`
}

// Defaults returns a Config populated with sensible built-in defaults.
func Defaults() Config {
	return Config{
		Temperature: 0.3,
		TimeoutSec:  180,
	}
}

// Path returns the location of the persistent config file, honoring
// $XDG_CONFIG_HOME when set and falling back to ~/.config.
func Path() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("определение домашней директории: %w", err)
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "yt2text", "config.yaml"), nil
}

// Load reads the persistent config file. A missing file is not an error: an
// empty Config is returned instead.
func Load() (Config, error) {
	var cfg Config
	path, err := Path()
	if err != nil {
		return cfg, err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("чтение конфига %s: %w", path, err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("разбор конфига %s: %w", path, err)
	}
	return cfg, nil
}

// Save writes the config to disk with 0600 permissions (it contains a secret
// token), creating the parent directory as needed.
func Save(cfg Config) (string, error) {
	path, err := Path()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("создание директории конфига: %w", err)
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("кодирование конфига: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("запись конфига %s: %w", path, err)
	}
	return path, nil
}

// ApplyEnv overlays environment variables onto cfg. Recognized variables are
// YT2TEXT_API_BASE / YT2TEXT_API_KEY / YT2TEXT_MODEL / YT2TEXT_PROXY, with
// OPENAI_BASE_URL and OPENAI_API_KEY accepted as convenient fallbacks.
func (cfg *Config) ApplyEnv() {
	if v := firstEnv("YT2TEXT_API_BASE", "OPENAI_BASE_URL"); v != "" {
		cfg.APIBase = v
	}
	if v := firstEnv("YT2TEXT_API_KEY", "OPENAI_API_KEY"); v != "" {
		cfg.APIKey = v
	}
	if v := os.Getenv("YT2TEXT_MODEL"); v != "" {
		cfg.Model = v
	}
	if v := os.Getenv("YT2TEXT_PROXY"); v != "" {
		cfg.Proxy = v
	}
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}
