package server

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// parseTime accepts the forms a model (or a person) is likely to type:
//
//	""  or "now"            -> now
//	"-1h", "-30m", "-2d"    -> that long before now
//	"1h ago"                -> same as "-1h"
//	"2026-12-03T10:00:00Z"  -> RFC 3339
//	"1764756000"            -> Unix seconds
func parseTime(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	switch {
	case s == "" || s == "now":
		return now, nil
	case strings.HasSuffix(s, " ago"):
		s = "-" + strings.TrimSpace(strings.TrimSuffix(s, " ago"))
	}
	if strings.HasPrefix(s, "-") {
		d, err := parseDuration(s[1:])
		if err != nil {
			return time.Time{}, err
		}
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, strings.ToUpper(s)); err == nil {
		return t, nil
	}
	if sec, err := strconv.ParseFloat(s, 64); err == nil {
		whole := int64(sec)
		return time.Unix(whole, int64((sec-float64(whole))*1e9)).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("cannot read time %q: use RFC 3339 (2026-12-03T10:00:00Z), Unix seconds, \"now\" or a relative time like \"-1h\"", s)
}

// parseDuration is time.ParseDuration plus "d" (days) and "w" (weeks),
// which Prometheus users type all the time.
func parseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	unit := s[len(s)-1]
	if unit == 'd' || unit == 'w' {
		n, err := strconv.ParseFloat(s[:len(s)-1], 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("cannot read duration %q", s)
		}
		day := 24 * time.Hour
		if unit == 'w' {
			day *= 7
		}
		return time.Duration(n * float64(day)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("cannot read duration %q: use forms like 30s, 5m, 1h, 2d", s)
	}
	return d, nil
}
