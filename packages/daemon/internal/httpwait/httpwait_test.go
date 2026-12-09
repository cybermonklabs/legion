package httpwait

import (
	"math"
	"net/http"
	"testing"
	"time"
)

func TestRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		header string
		want   time.Duration
	}{
		{name: "absent", header: "", want: 0},
		{name: "blank", header: "   ", want: 0},
		{name: "zero seconds", header: "0", want: 0},
		{name: "delay seconds", header: " 42 ", want: 42 * time.Second},
		{name: "negative seconds ignored", header: "-5", want: 0},
		{name: "overflow saturates", header: "999999999999999999999999999", want: math.MaxInt64},
		{name: "future http date", header: now.Add(35 * time.Second).Format(http.TimeFormat), want: 35 * time.Second},
		{name: "past http date clamps to zero", header: now.Add(-10 * time.Second).Format(http.TimeFormat), want: 0},
		{name: "unreadable", header: "not-a-wait", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := http.Header{}
			if tc.header != "" {
				h.Set("Retry-After", tc.header)
			}
			if got := RetryAfter(h, now); got != tc.want {
				t.Fatalf("RetryAfter(%q) = %s, want %s", tc.header, got, tc.want)
			}
		})
	}
}
