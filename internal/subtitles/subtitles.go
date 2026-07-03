// Package subtitles converts downloaded subtitle files (json3 or vtt) into
// plain, timing-free text suitable for feeding to an AI.
package subtitles

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// ParseFile reads a subtitle file and returns its plain text. The format is
// chosen by extension: .json3/.json use the JSON parser, everything else is
// treated as WebVTT.
func ParseFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("чтение файла субтитров: %w", err)
	}
	if strings.HasSuffix(path, ".json3") || strings.HasSuffix(path, ".json") {
		return parseJSON3(data)
	}
	return parseVTT(string(data)), nil
}

type json3Doc struct {
	Events []struct {
		Segs []struct {
			UTF8 string `json:"utf8"`
		} `json:"segs"`
	} `json:"events"`
}

func parseJSON3(data []byte) (string, error) {
	var doc json3Doc
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("разбор субтитров json3: %w", err)
	}
	var lines []string
	for _, ev := range doc.Events {
		var b strings.Builder
		for _, s := range ev.Segs {
			b.WriteString(s.UTF8)
		}
		line := normalizeSpace(b.String())
		if line != "" {
			lines = append(lines, line)
		}
	}
	return joinDedup(lines), nil
}

var (
	vttTag       = regexp.MustCompile(`<[^>]+>`)
	vttTimestamp = regexp.MustCompile(`-->`)
	vttCueIndex  = regexp.MustCompile(`^\d+$`)
)

func parseVTT(content string) string {
	var lines []string
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" ||
			strings.HasPrefix(line, "WEBVTT") ||
			strings.HasPrefix(line, "Kind:") ||
			strings.HasPrefix(line, "Language:") ||
			strings.HasPrefix(line, "NOTE") ||
			vttTimestamp.MatchString(line) ||
			vttCueIndex.MatchString(line) {
			continue
		}
		line = normalizeSpace(vttTag.ReplaceAllString(line, ""))
		if line != "" {
			lines = append(lines, line)
		}
	}
	return joinDedup(lines)
}

var multiSpace = regexp.MustCompile(`\s+`)

func normalizeSpace(s string) string {
	return strings.TrimSpace(multiSpace.ReplaceAllString(s, " "))
}

// joinDedup joins lines with spaces, dropping lines identical to the previous
// one — auto-generated captions frequently repeat rolling text.
func joinDedup(lines []string) string {
	var out []string
	var prev string
	for _, l := range lines {
		if l == prev {
			continue
		}
		out = append(out, l)
		prev = l
	}
	return normalizeSpace(strings.Join(out, " "))
}
