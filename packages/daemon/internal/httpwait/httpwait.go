// Package httpwait parses HTTP Retry-After header values (RFC 9110 Section 10.2.3) for daemon
// clients that wait before retrying a rate-limited or unavailable response.
package httpwait

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// RetryAfter returns the wait named by header's Retry-After at now: unsigned integral
// delay-seconds (saturating to math.MaxInt64 on overflow) or an HTTP-date clamped at zero when
// already past. Returns 0 when absent or unreadable.
func RetryAfter(header http.Header, now time.Time) time.Duration {
	return ParseRetryAfter(header.Get("Retry-After"), now)
}

// ParseRetryAfter parses a raw Retry-After header value at now.
func ParseRetryAfter(raw string, now time.Time) time.Duration {
	value := strings.TrimSpace(raw)
	// ParseUint takes digits alone, no sign; ErrRange is a number of them past uint64's range.
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		return Seconds(seconds)
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(at.Sub(now), 0)
	}
	return 0
}

// Seconds converts an unsigned server wait without wrapping time.Duration.
func Seconds(seconds uint64) time.Duration {
	if seconds > uint64(math.MaxInt64/time.Second) {
		return math.MaxInt64
	}
	return time.Duration(seconds) * time.Second
}
