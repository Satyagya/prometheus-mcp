package server

import (
	"testing"
	"time"
)

func TestParseTime(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	cases := map[string]time.Time{
		"":                     now,
		"now":                  now,
		"-1h":                  now.Add(-time.Hour),
		"30m ago":              now.Add(-30 * time.Minute),
		"-2d":                  now.Add(-48 * time.Hour),
		"-1w":                  now.Add(-7 * 24 * time.Hour),
		"2026-12-01T00:00:00Z": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		"1764756000":           time.Unix(1764756000, 0).UTC(),
	}
	for in, want := range cases {
		got, err := parseTime(in, now)
		if err != nil {
			t.Errorf("parseTime(%q): %v", in, err)
			continue
		}
		if !got.Equal(want) {
			t.Errorf("parseTime(%q) = %v, want %v", in, got, want)
		}
	}
	for _, bad := range []string{"yesterday", "-", "-abc", "--1h"} {
		if _, err := parseTime(bad, now); err == nil {
			t.Errorf("parseTime(%q) should fail", bad)
		}
	}
}
