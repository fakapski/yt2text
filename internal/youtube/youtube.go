// Package youtube extracts a video ID from a URL and wraps the external
// yt-dlp binary to fetch metadata and download subtitles.
package youtube

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// SubTrack describes one available subtitle in one format.
type SubTrack struct {
	Ext string `json:"ext"`
	URL string `json:"url"`
}

// Metadata is the subset of yt-dlp's JSON output that we care about.
type Metadata struct {
	Title    string                `json:"title"`
	ID       string                `json:"id"`
	Subs     map[string][]SubTrack `json:"subtitles"`
	AutoSubs map[string][]SubTrack `json:"automatic_captions"`
}

// EnsureAvailable verifies that yt-dlp is present in PATH.
func EnsureAvailable() error {
	if _, err := exec.LookPath("yt-dlp"); err != nil {
		return fmt.Errorf(
			"yt-dlp не найден в PATH.\n" +
				"установка (macOS): скачайте yt-dlp_macos с " +
				"https://github.com/yt-dlp/yt-dlp, затем:\n" +
				"  mv ~/Downloads/yt-dlp_macos ~/.local/bin/yt-dlp\n" +
				"  chmod +x ~/.local/bin/yt-dlp\n" +
				"  xattr -d com.apple.quarantine ~/.local/bin/yt-dlp")
	}
	return nil
}

// ParseVideoID extracts the 11-character video ID from a variety of YouTube
// URL shapes: watch?v=, youtu.be/, /shorts/, /live/, /embed/.
func ParseVideoID(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("разбор URL: %w", err)
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")

	switch {
	case host == "youtu.be":
		id := strings.Trim(u.Path, "/")
		if i := strings.IndexByte(id, '/'); i >= 0 {
			id = id[:i]
		}
		if id != "" {
			return id, nil
		}
	case host == "youtube.com" || host == "m.youtube.com" || host == "music.youtube.com":
		if v := u.Query().Get("v"); v != "" {
			return v, nil
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		for i, p := range parts {
			if (p == "shorts" || p == "live" || p == "embed" || p == "v") && i+1 < len(parts) {
				return parts[i+1], nil
			}
		}
	}
	return "", fmt.Errorf("не удалось извлечь ID видео YouTube из %q", raw)
}

// FetchMetadata runs `yt-dlp -J` to obtain the title and available subtitles
// without downloading the video.
func FetchMetadata(rawURL, proxy string) (*Metadata, error) {
	args := []string{"-J", "--skip-download", "--no-warnings"}
	if proxy != "" {
		args = append(args, "--proxy", proxy)
	}
	args = append(args, rawURL)

	cmd := exec.Command("yt-dlp", args...)
	out, err := cmd.Output()
	if err != nil {
		return nil, wrapExecErr("метаданные yt-dlp", err)
	}
	var md Metadata
	if err := json.Unmarshal(out, &md); err != nil {
		return nil, fmt.Errorf("разбор метаданных yt-dlp: %w", err)
	}
	return &md, nil
}

// SubtitleChoice records which language and kind (manual/auto) was selected.
type SubtitleChoice struct {
	Lang string
	Auto bool
}

// AvailableLanguages returns a sorted, de-duplicated list of every language
// that has subtitles (manual or automatic), for user-facing diagnostics.
func (md *Metadata) AvailableLanguages() []string {
	set := map[string]bool{}
	for l := range md.Subs {
		set[l] = true
	}
	for l := range md.AutoSubs {
		set[l] = true
	}
	langs := make([]string, 0, len(set))
	for l := range set {
		langs = append(langs, l)
	}
	sort.Strings(langs)
	return langs
}

// HasAny reports whether the video exposes any subtitles at all.
func (md *Metadata) HasAny() bool {
	return len(md.Subs) > 0 || len(md.AutoSubs) > 0
}

// SelectLanguage picks a subtitle track following the caller's priority list.
// Manual subtitles win over automatic ones; within each kind the priority
// order is honored. Matching is by the base language (so "en-US" matches
// priority "en"). Returns nil if nothing matches.
func (md *Metadata) SelectLanguage(priority []string) *SubtitleChoice {
	if c := matchLang(md.Subs, priority); c != nil {
		c.Auto = false
		return c
	}
	if c := matchLang(md.AutoSubs, priority); c != nil {
		c.Auto = true
		return c
	}
	return nil
}

func matchLang(tracks map[string][]SubTrack, priority []string) *SubtitleChoice {
	for _, want := range priority {
		// Exact match first.
		if _, ok := tracks[want]; ok {
			return &SubtitleChoice{Lang: want}
		}
		// Base-language match (e.g. "en" matches "en-US", "en-orig").
		for have := range tracks {
			if baseLang(have) == want {
				return &SubtitleChoice{Lang: have}
			}
		}
	}
	return nil
}

func baseLang(code string) string {
	code = strings.ToLower(code)
	for _, sep := range []byte{'-', '_'} {
		if i := strings.IndexByte(code, sep); i >= 0 {
			code = code[:i]
		}
	}
	return code
}

// DownloadSubtitle downloads the chosen subtitle via yt-dlp into a temporary
// directory and returns the path to the written file. The caller is
// responsible for removing the returned file's parent directory.
func DownloadSubtitle(rawURL string, choice *SubtitleChoice, proxy string) (path string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "yt2text-*")
	if err != nil {
		return "", nil, fmt.Errorf("создание временной директории: %w", err)
	}
	cleanup = func() { os.RemoveAll(dir) }

	args := []string{
		"--skip-download",
		"--no-warnings",
		"--sub-langs", choice.Lang,
		"--sub-format", "json3/vtt/best",
		"-o", filepath.Join(dir, "sub.%(ext)s"),
	}
	if choice.Auto {
		args = append(args, "--write-auto-subs")
	} else {
		args = append(args, "--write-subs")
	}
	if proxy != "" {
		args = append(args, "--proxy", proxy)
	}
	args = append(args, rawURL)

	if out, e := exec.Command("yt-dlp", args...).CombinedOutput(); e != nil {
		cleanup()
		return "", nil, fmt.Errorf("не удалось скачать субтитры через yt-dlp: %v\n%s", e, out)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("чтение временной директории: %w", err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			return filepath.Join(dir, e.Name()), cleanup, nil
		}
	}
	cleanup()
	return "", nil, fmt.Errorf("yt-dlp не создал файл субтитров для языка %q", choice.Lang)
}

func wrapExecErr(context string, err error) error {
	if ee, ok := err.(*exec.ExitError); ok {
		return fmt.Errorf("%s: %v\n%s", context, err, strings.TrimSpace(string(ee.Stderr)))
	}
	return fmt.Errorf("%s: %w", context, err)
}
