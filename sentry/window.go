package sentry

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// Window is a closed time range, always in UTC.
type Window struct{ From, To time.Time }

var relativeTime = regexp.MustCompile(`^now(?:-([1-9][0-9]*)(s|m|h|d))?$`)

func unitDuration(u string) time.Duration {
	switch u {
	case "s":
		return time.Second
	case "m":
		return time.Minute
	case "h":
		return time.Hour
	default: // "d"
		return 24 * time.Hour
	}
}

func parseTimeValue(s string, now time.Time) (time.Time, error) {
	if m := relativeTime.FindStringSubmatch(s); m != nil {
		if m[1] == "" {
			return now.UTC(), nil
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n > 100000 {
			return time.Time{}, fmt.Errorf("time %q: amount too large", s)
		}
		return now.Add(-time.Duration(n) * unitDuration(m[2])).UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("time %q: use RFC 3339 or now / now-<N>(s|m|h|d)", s)
	}
	return t.UTC(), nil
}

// ParseWindow accepts RFC 3339 or now / now-<N>(s|m|h|d); "" means now-1h for
// from and now for to. It requires from < to and to-from <= max.
func ParseWindow(from, to string, now time.Time, max time.Duration) (Window, error) {
	if from == "" {
		from = "now-1h"
	}
	if to == "" {
		to = "now"
	}
	f, err := parseTimeValue(from, now)
	if err != nil {
		return Window{}, fmt.Errorf("from: %w", err)
	}
	t, err := parseTimeValue(to, now)
	if err != nil {
		return Window{}, fmt.Errorf("to: %w", err)
	}
	if !f.Before(t) {
		return Window{}, errors.New("from must be before to")
	}
	if t.Sub(f) > max {
		return Window{}, fmt.Errorf("window %s is longer than the allowed %s", t.Sub(f), max)
	}
	return Window{From: f, To: t}, nil
}
