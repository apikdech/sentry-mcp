package sentry

import (
	"testing"
	"time"
)

func TestParseWindow(t *testing.T) {
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	max := 168 * time.Hour
	tests := []struct {
		name     string
		from, to string
		max      time.Duration
		wantFrom time.Time
		wantTo   time.Time
		wantErr  bool
	}{
		{"defaults", "", "", max, now.Add(-time.Hour), now, false},
		{"now-2h", "now-2h", "now", max, now.Add(-2 * time.Hour), now, false},
		{"now-3d", "now-3d", "", max, now.Add(-72 * time.Hour), now, false},
		{"now-90s", "now-90s", "now-30s", max, now.Add(-90 * time.Second), now.Add(-30 * time.Second), false},
		{"rfc3339", "2026-11-13T01:00:00+07:00", "2026-11-13T02:00:00Z", max,
			time.Date(2026, 11, 12, 18, 0, 0, 0, time.UTC), time.Date(2026, 11, 13, 2, 0, 0, 0, time.UTC), false},
		{"from equals to", "now-1h", "now-1h", max, time.Time{}, time.Time{}, true},
		{"from after to", "now", "now-1h", max, time.Time{}, time.Time{}, true},
		{"too wide", "now-169h", "now", max, time.Time{}, time.Time{}, true},
		{"exactly max", "now-168h", "now", max, now.Add(-168 * time.Hour), now, false},
		{"garbage", "yesterday", "now", max, time.Time{}, time.Time{}, true},
		{"garbage to", "now-1h", "now+1h", max, time.Time{}, time.Time{}, true},
		{"zero amount", "now-0h", "now", max, time.Time{}, time.Time{}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, err := ParseWindow(tc.from, tc.to, now, tc.max)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %+v", w)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !w.From.Equal(tc.wantFrom) || !w.To.Equal(tc.wantTo) {
				t.Fatalf("got %v..%v want %v..%v", w.From, w.To, tc.wantFrom, tc.wantTo)
			}
			if w.From.Location() != time.UTC || w.To.Location() != time.UTC {
				t.Fatalf("window not in UTC")
			}
		})
	}
}
