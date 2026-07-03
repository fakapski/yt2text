package youtube

import "testing"

func TestParseVideoID(t *testing.T) {
	cases := map[string]string{
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ":         "dQw4w9WgXcQ",
		"https://youtube.com/watch?v=dQw4w9WgXcQ&t=42s":       "dQw4w9WgXcQ",
		"https://youtu.be/dQw4w9WgXcQ":                        "dQw4w9WgXcQ",
		"https://youtu.be/dQw4w9WgXcQ?t=10":                   "dQw4w9WgXcQ",
		"https://www.youtube.com/shorts/dQw4w9WgXcQ":          "dQw4w9WgXcQ",
		"https://www.youtube.com/live/dQw4w9WgXcQ":            "dQw4w9WgXcQ",
		"https://www.youtube.com/embed/dQw4w9WgXcQ":           "dQw4w9WgXcQ",
		"https://m.youtube.com/watch?v=dQw4w9WgXcQ":           "dQw4w9WgXcQ",
	}
	for in, want := range cases {
		got, err := ParseVideoID(in)
		if err != nil {
			t.Errorf("%s: unexpected error: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

func TestParseVideoIDErrors(t *testing.T) {
	for _, in := range []string{"https://example.com/watch?v=x", "not a url", "https://youtube.com/"} {
		if _, err := ParseVideoID(in); err == nil {
			t.Errorf("%s: expected error, got nil", in)
		}
	}
}

func TestSelectLanguage(t *testing.T) {
	md := &Metadata{
		Subs:     map[string][]SubTrack{"en": nil},
		AutoSubs: map[string][]SubTrack{"ru": nil, "en": nil},
	}
	// Manual en preferred over auto ru even though ru has higher priority,
	// because manual beats auto.
	if c := md.SelectLanguage([]string{"ru", "en"}); c == nil || c.Lang != "en" || c.Auto {
		t.Errorf("expected manual en, got %+v", c)
	}

	// Only auto available for ru.
	mdAuto := &Metadata{AutoSubs: map[string][]SubTrack{"ru": nil}}
	if c := mdAuto.SelectLanguage([]string{"ru", "en"}); c == nil || c.Lang != "ru" || !c.Auto {
		t.Errorf("expected auto ru, got %+v", c)
	}

	// Base-language match: priority "en" matches "en-US".
	mdBase := &Metadata{Subs: map[string][]SubTrack{"en-US": nil}}
	if c := mdBase.SelectLanguage([]string{"en"}); c == nil || c.Lang != "en-US" {
		t.Errorf("expected en-US, got %+v", c)
	}

	// No match.
	if c := md.SelectLanguage([]string{"fr"}); c != nil {
		t.Errorf("expected nil, got %+v", c)
	}
}
