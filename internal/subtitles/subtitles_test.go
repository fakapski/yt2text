package subtitles

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseJSON3(t *testing.T) {
	data := `{"events":[
		{"segs":[{"utf8":"Hello"},{"utf8":" world"}]},
		{"segs":[{"utf8":"\n"}]},
		{"segs":[{"utf8":"Hello world"}]},
		{"segs":[{"utf8":"second line"}]}
	]}`
	dir := t.TempDir()
	path := filepath.Join(dir, "sub.json3")
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Consecutive duplicate "Hello world" collapsed, whitespace-only dropped.
	want := "Hello world second line"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestParseVTT(t *testing.T) {
	data := "WEBVTT\nKind: captions\nLanguage: en\n\n" +
		"1\n00:00:01.000 --> 00:00:03.000\n<c>Hello</c> there\n\n" +
		"2\n00:00:03.000 --> 00:00:05.000\ngeneral <00:00:04.000>kenobi\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "sub.vtt")
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "Hello there general kenobi"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
