// Command yt2text downloads a YouTube video's subtitles and rewrites them into
// a readable article via an OpenAI-compatible AI API.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"github.com/fakapski/yt2text/internal/ai"
	"github.com/fakapski/yt2text/internal/config"
	"github.com/fakapski/yt2text/internal/subtitles"
	"github.com/fakapski/yt2text/internal/youtube"
)

// version is the release version. Left empty for `go install …@tag` builds and
// resolved from the module build info at runtime; override for local builds
// with -ldflags "-X main.version=v0.3.1".
var version = ""

// resolveVersion returns the human-readable version string, preferring an
// ldflags-injected value and falling back to the module's VCS build info.
func resolveVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return "(dev)"
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "ошибка:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "config":
			return runConfig(args[1:])
		case "version", "-v", "--version":
			fmt.Printf("yt2text %s\n", resolveVersion())
			return nil
		case "help", "-h", "--help":
			printHelp(os.Stdout)
			return nil
		}
	}
	return runConvert(args)
}

// printHelp writes usage, subcommands and the main flags to w.
func printHelp(w *os.File) {
	fmt.Fprintf(w, `yt2text %s — субтитры YouTube-видео в читаемую статью через AI.

Использование:
  yt2text <ссылка-youtube> [флаги]   преобразовать видео
  yt2text config [флаги]             сохранить настройки (провайдеры и т.п.)
  yt2text version                    показать версию
  yt2text help                       показать эту справку

Флаги преобразования:
  --loc <код>          язык субтитров, двухбуквенный код (по умолч. ru, затем en)
  --out <каталог>      каталог для результата (по умолч. текущий)
  --name <имя>         имя файла результата (по умолч. из названия видео)
  --provider <имя>     использовать только этого провайдера из цепочки, без фолбэка
  --api-base <url>     базовый URL AI API (ручной провайдер, отключает фолбэк)
  --api-key <токен>    токен AI API (ручной провайдер)
  --model <модель>     имя модели (ручной провайдер)
  --proxy <url>        прокси для yt-dlp (переопределяет конфиг)
  --temperature <n>    температура сэмплирования (переопределяет конфиг)
  --timeout <сек>      таймаут одного запроса, секунды (переопределяет конфиг)
  --chunk-size <n>     макс. символов на один AI-запрос (меньше = быстрее/безопаснее)
  --max-tokens <n>     лимит токенов на один AI-запрос (0 = вывести из chunk-size)
  --no-ai              только скачать субтитры, без обработки AI

Флаги config:
  --provider, --api-base, --api-key, --model, --account-id,
  --proxy, --system-prompt, --temperature, --timeout

Примеры:
  yt2text config --provider cerebras --api-key csk-...
  yt2text 'https://www.youtube.com/watch?v=dQw4w9WgXcQ'
  yt2text --loc en --out ./articles 'https://youtu.be/dQw4w9WgXcQ'
`, resolveVersion())
}

// runConfig persists settings passed as flags, merging them into any existing
// config file.
func runConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	provider := fs.String("provider", "", "provider name to add/update in the fallback chain (e.g. cerebras, openrouter)")
	apiBase := fs.String("api-base", "", "AI API base URL (e.g. https://api.openai.com/v1)")
	apiKey := fs.String("api-key", "", "AI API token")
	model := fs.String("model", "", "model name")
	accountID := fs.String("account-id", "", "account ID (Cloudflare Workers AI)")
	proxy := fs.String("proxy", "", "proxy URL for yt-dlp")
	systemPrompt := fs.String("system-prompt", "", "custom system prompt for the AI")
	temperature := fs.Float64("temperature", 0, "sampling temperature")
	timeout := fs.Int("timeout", 0, "per-request timeout in seconds")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	// Provider credentials: with --provider, upsert a named entry in the chain;
	// otherwise fall back to the legacy single-provider fields.
	if *provider != "" {
		cfg.UpsertProvider(*provider, *apiBase, *apiKey, *model, *accountID)
	} else {
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "api-base":
				cfg.APIBase = *apiBase
			case "api-key":
				cfg.APIKey = *apiKey
			case "model":
				cfg.Model = *model
			}
		})
	}
	// Global settings, regardless of provider selection.
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "proxy":
			cfg.Proxy = *proxy
		case "system-prompt":
			cfg.SystemPrompt = *systemPrompt
		case "temperature":
			cfg.Temperature = *temperature
		case "timeout":
			cfg.TimeoutSec = *timeout
		}
	})

	path, err := config.Save(cfg)
	if err != nil {
		return err
	}
	fmt.Printf("настройки сохранены в %s\n", path)
	return nil
}

func runConvert(rawArgs []string) error {
	videoURL, rest := extractURL(rawArgs)

	fs := flag.NewFlagSet("yt2text", flag.ContinueOnError)
	loc := fs.String("loc", "", "two-letter subtitle language code (default priority: ru, en)")
	out := fs.String("out", "", "output directory (default: current directory)")
	name := fs.String("name", "", "output file name (default: derived from video title)")
	provider := fs.String("provider", "", "use only this provider from the chain, disabling fallback (e.g. cerebras)")
	apiBase := fs.String("api-base", "", "AI API base URL (manual single provider, disables fallback)")
	apiKey := fs.String("api-key", "", "AI API token (manual single provider)")
	model := fs.String("model", "", "model name (manual single provider)")
	proxy := fs.String("proxy", "", "proxy URL for yt-dlp (overrides config)")
	temperature := fs.Float64("temperature", 0, "sampling temperature (overrides config)")
	timeout := fs.Int("timeout", 0, "per-request timeout in seconds (overrides config)")
	chunkSize := fs.Int("chunk-size", 0, "max characters per AI request (smaller = faster/safer for small models)")
	maxTokens := fs.Int("max-tokens", 0, "cap on tokens generated per AI request (0 = derive from chunk size)")
	noAI := fs.Bool("no-ai", false, "download subtitles only, skip AI processing")
	if err := fs.Parse(rest); err != nil {
		return err
	}

	if videoURL == "" {
		return fmt.Errorf("использование: yt2text <ссылка-youtube> [флаги]\n              yt2text config [флаги]\nсправка: yt2text help")
	}

	if err := youtube.EnsureAvailable(); err != nil {
		return err
	}

	// Merge settings: defaults < config file < env < CLI flags.
	cfg := config.Defaults()
	loaded, err := config.Load()
	if err != nil {
		return err
	}
	mergeConfig(&cfg, loaded)
	cfg.ApplyEnv()
	// The api-base/api-key/model flags define a one-off manual provider handled
	// during endpoint resolution below; only global settings are merged here.
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "proxy":
			cfg.Proxy = *proxy
		case "temperature":
			cfg.Temperature = *temperature
		case "timeout":
			cfg.TimeoutSec = *timeout
		}
	})

	priority := languagePriority(*loc)

	// 1. Validate URL early.
	if _, err := youtube.ParseVideoID(videoURL); err != nil {
		return err
	}

	// 2. Fetch metadata + available subtitles.
	fmt.Fprintln(os.Stderr, "получаю метаданные видео…")
	md, err := youtube.FetchMetadata(videoURL, cfg.Proxy)
	if err != nil {
		return err
	}
	if !md.HasAny() {
		fmt.Fprintln(os.Stderr, "предупреждение: у видео нет субтитров — обрабатывать нечего.")
		return nil
	}

	// 3. Select language.
	choice := md.SelectLanguage(priority)
	if choice == nil {
		fmt.Fprintf(os.Stderr,
			"предупреждение: нет субтитров для запрошенного языка (%s).\nдоступные языки: %s\n",
			strings.Join(priority, ", "), strings.Join(md.AvailableLanguages(), ", "))
		return nil
	}
	kind := "ручные"
	if choice.Auto {
		kind = "автоматические"
	}
	fmt.Fprintf(os.Stderr, "использую %s субтитры: %s\n", kind, choice.Lang)

	// 4. Download + parse subtitles.
	subPath, cleanup, err := youtube.DownloadSubtitle(videoURL, choice, cfg.Proxy)
	if err != nil {
		return err
	}
	defer cleanup()

	text, err := subtitles.ParseFile(subPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("скачанные субтитры пусты")
	}

	// 5. AI cleanup (unless skipped).
	body := text
	if !*noAI {
		endpoints, err := resolveEndpoints(cfg, *provider, *apiBase, *apiKey, *model, *chunkSize, *maxTokens)
		if err != nil {
			return err
		}
		cleaner := ai.NewCleaner(endpoints, cfg.SystemPrompt, time.Duration(cfg.TimeoutSec)*time.Second)
		names := make([]string, len(endpoints))
		for i, ep := range endpoints {
			names[i] = ep.Name
		}
		fmt.Fprintf(os.Stderr, "обрабатываю через AI (частей: %d, провайдеры: %s)…\n",
			cleaner.ChunkCount(text), strings.Join(names, " → "))
		body, err = cleaner.Clean(context.Background(), text, baseLang(choice.Lang))
		if err != nil {
			return err
		}
		// Sanity-check: a faithful beautify keeps roughly the original length.
		// A large drop suggests the model summarized or truncated rather than
		// just reformatting — warn so the user can review or pick another model.
		if in, outLen := len([]rune(text)), len([]rune(body)); in > 0 && outLen < in*70/100 {
			fmt.Fprintf(os.Stderr,
				"предупреждение: объём AI-вывода — %d%% от исходного; модель могла сократить или пересказать текст, проверьте результат.\n",
				outLen*100/in)
		}
	}

	// 6. Write output.
	outPath, err := resolveOutputPath(*out, *name, md.Title)
	if err != nil {
		return err
	}
	content := formatOutput(videoURL, md.Title, body)
	if err := os.WriteFile(outPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("запись файла: %w", err)
	}
	fmt.Printf("сохранено в %s\n", outPath)
	return nil
}

// mergeConfig overlays non-zero fields of src onto dst.
func mergeConfig(dst *config.Config, src config.Config) {
	if len(src.Providers) > 0 {
		dst.Providers = src.Providers
	}
	if src.APIBase != "" {
		dst.APIBase = src.APIBase
	}
	if src.APIKey != "" {
		dst.APIKey = src.APIKey
	}
	if src.Model != "" {
		dst.Model = src.Model
	}
	if src.Temperature != 0 {
		dst.Temperature = src.Temperature
	}
	if src.TimeoutSec != 0 {
		dst.TimeoutSec = src.TimeoutSec
	}
	if src.SystemPrompt != "" {
		dst.SystemPrompt = src.SystemPrompt
	}
	if src.Proxy != "" {
		dst.Proxy = src.Proxy
	}
}

// resolveEndpoints determines the ordered AI provider chain for this run.
// Precedence: explicit --api-base/--api-key/--model flags define a single manual
// provider (no fallback); otherwise a legacy flat config (no providers list) is
// used as one provider; otherwise the configured/preset chain is resolved,
// optionally narrowed to --provider. Global temperature and the --chunk-size /
// --max-tokens flags are applied to every endpoint.
func resolveEndpoints(cfg config.Config, provider, apiBase, apiKey, model string, chunkSize, maxTokens int) ([]ai.Endpoint, error) {
	var endpoints []ai.Endpoint

	manual := apiBase != "" || apiKey != "" || model != ""
	switch {
	case manual:
		base := firstNonEmpty(apiBase, cfg.APIBase)
		mdl := firstNonEmpty(model, cfg.Model)
		if base == "" || mdl == "" {
			return nil, fmt.Errorf("ручной провайдер задан не полностью: нужны --api-base и --model")
		}
		endpoints = []ai.Endpoint{{
			Name:    "свой",
			BaseURL: base,
			APIKey:  firstNonEmpty(apiKey, cfg.APIKey),
			Model:   mdl,
		}}
	case provider == "" && len(cfg.Providers) == 0 && cfg.APIBase != "":
		// Backward compatibility: legacy single-provider config.
		endpoints = []ai.Endpoint{{
			Name:    "свой",
			BaseURL: cfg.APIBase,
			APIKey:  cfg.APIKey,
			Model:   cfg.Model,
		}}
	default:
		chain, err := cfg.ResolveChain(provider)
		if err != nil {
			return nil, err
		}
		endpoints = toEndpoints(chain)
	}

	for i := range endpoints {
		if endpoints[i].Temperature == 0 {
			endpoints[i].Temperature = cfg.Temperature
		}
		if chunkSize > 0 {
			endpoints[i].ChunkSize = chunkSize
		}
		if maxTokens > 0 {
			endpoints[i].MaxTokens = maxTokens
		}
	}
	return endpoints, nil
}

func toEndpoints(providers []config.Provider) []ai.Endpoint {
	eps := make([]ai.Endpoint, len(providers))
	for i, p := range providers {
		eps[i] = ai.Endpoint{
			Name:              p.Name,
			BaseURL:           p.APIBase,
			APIKey:            p.APIKey,
			Model:             p.Model,
			Temperature:       p.Temperature,
			MaxTokens:         p.MaxTokens,
			ChunkSize:         p.ChunkSize,
			Headers:           p.Headers,
			RequestsPerMinute: p.RequestsPerMinute,
		}
	}
	return eps
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// extractURL pulls the first YouTube-looking argument out of args, returning it
// and the remaining arguments (so flags may appear before or after the URL).
func extractURL(args []string) (url string, rest []string) {
	for i, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if strings.Contains(a, "youtu") {
			rest = append(rest, args[:i]...)
			rest = append(rest, args[i+1:]...)
			return a, rest
		}
	}
	return "", args
}

// languagePriority returns the ordered list of languages to try.
func languagePriority(loc string) []string {
	if loc = strings.TrimSpace(loc); loc != "" {
		return []string{strings.ToLower(loc)}
	}
	return []string{"ru", "en"}
}

func baseLang(code string) string {
	code = strings.ToLower(code)
	for _, sep := range []string{"-", "_"} {
		if i := strings.Index(code, sep); i >= 0 {
			code = code[:i]
		}
	}
	return code
}

// resolveOutputPath determines the final output file path, generating a name
// from the title when none is given and avoiding overwriting existing files.
func resolveOutputPath(dir, name, title string) (string, error) {
	if dir == "" {
		dir = "."
	}
	if name == "" {
		name = sanitizeFilename(title)
		if name == "" {
			name = "transcript"
		}
	}
	if filepath.Ext(name) == "" {
		name += ".md"
	}
	return uniquePath(filepath.Join(dir, name)), nil
}

var illegalChars = regexp.MustCompile(`[\\/:*?"<>|]+`)

func sanitizeFilename(title string) string {
	s := illegalChars.ReplaceAllString(title, "-")
	s = strings.Join(strings.Fields(s), " ") // collapse whitespace
	s = strings.Trim(s, " .-")
	if len([]rune(s)) > 120 {
		s = strings.TrimSpace(string([]rune(s)[:120]))
	}
	return s
}

// uniquePath appends -1, -2, ... before the extension until the path is free.
func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	ext := filepath.Ext(path)
	stem := strings.TrimSuffix(path, ext)
	for i := 1; ; i++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, i, ext)
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
}

func formatOutput(url, title, body string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Original video](%s)\n\n", url)
	if strings.TrimSpace(title) != "" {
		fmt.Fprintf(&b, "# %s\n\n", title)
	}
	b.WriteString(strings.TrimSpace(body))
	b.WriteString("\n")
	return b.String()
}
