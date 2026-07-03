package ai

import (
	"strings"
	"testing"
)

func TestChunkShort(t *testing.T) {
	text := "One sentence. Two sentence."
	got := Chunk(text, 100)
	if len(got) != 1 || got[0] != text {
		t.Errorf("got %#v", got)
	}
}

func TestChunkSplitsOnSentences(t *testing.T) {
	// Each sentence ~10 chars; limit 25 should group ~2 per chunk without
	// ever exceeding the limit or splitting a word.
	text := "Aaa bbb cc. Ddd eee ff. Ggg hhh ii. Jjj kkk ll."
	chunks := Chunk(text, 25)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %#v", chunks)
	}
	for _, c := range chunks {
		if len([]rune(c)) > 25 {
			t.Errorf("chunk exceeds limit: %q (%d)", c, len([]rune(c)))
		}
	}
	// No content lost.
	joined := strings.Join(chunks, " ")
	for _, word := range strings.Fields(text) {
		if !strings.Contains(joined, word) {
			t.Errorf("missing word %q in %q", word, joined)
		}
	}
}

func TestChunkLongSentence(t *testing.T) {
	// A single sentence longer than the limit must split on word boundaries.
	text := "word " + strings.Repeat("longword ", 20)
	chunks := Chunk(strings.TrimSpace(text), 30)
	for _, c := range chunks {
		if len([]rune(c)) > 30 {
			t.Errorf("chunk exceeds limit: %q", c)
		}
		if strings.Contains(c, "longwordlongword") {
			t.Errorf("word was split: %q", c)
		}
	}
}
