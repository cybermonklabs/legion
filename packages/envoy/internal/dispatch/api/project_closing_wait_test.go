package api

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

// The switch's 503 for a count the broker did not answer carries the wait the broker's own 503
// named, rounded up to whole seconds, as the broker names one while it cannot read the key set of
// the issuer of Dispatch's account token (ISSUER_UNAVAILABLE). Every other failure carries none:
// a 503 naming no wait or a wait of zero, a refusal at another status, and a call no answer came
// back to.
func TestTheSwitchsCountUnansweredCarriesTheBrokersWait(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name string
		err  error
		want int
	}{
		{"a 503 ISSUER_UNAVAILABLE naming 5 s", &cipher.Error{Status: http.StatusServiceUnavailable, Code: "ISSUER_UNAVAILABLE", RetryAfter: "5"}, 5},
		{"a 503 naming a date 90 s on", &cipher.Error{Status: http.StatusServiceUnavailable, RetryAfter: now.Add(90 * time.Second).Format(http.TimeFormat)}, 90},
		{"a 503 naming no wait", &cipher.Error{Status: http.StatusServiceUnavailable}, 0},
		{"a 503 naming a wait of zero", &cipher.Error{Status: http.StatusServiceUnavailable, RetryAfter: "0"}, 0},
		{"a 401 naming a wait", &cipher.Error{Status: http.StatusUnauthorized, RetryAfter: "5"}, 0},
		{"no answer", errors.New("dial tcp: connection refused"), 0},
	} {
		if got := countUnansweredWait(fmt.Errorf("count: %w", row.err), now); got != row.want {
			t.Errorf("%s: the switch's 503 carries Retry-After %d, want %d", row.name, got, row.want)
		}
	}
}
