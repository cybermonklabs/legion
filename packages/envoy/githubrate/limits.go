package githubrate

import (
	"bytes"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// LimitKind distinguishes the primary request budget from secondary limits on usage.
type LimitKind uint8

const (
	NoLimit LimitKind = iota
	PrimaryLimit
	SecondaryLimit
)

const (
	rateLimitPhrase          = "rate limit"
	secondaryRateLimitPhrase = "secondary rate-limit"
	abuseDetectionPhrase     = "abuse detection mechanism"
)

// ClassifyLimit reports which rate limit a GitHub REST answer carries and how long to wait.
// An exhausted primary budget takes precedence over wording in the body.
func ClassifyLimit(status int, header http.Header, body []byte, now time.Time) (LimitKind, time.Duration) {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests {
		return NoLimit, 0
	}
	var kind LimitKind
	switch {
	case header.Get("X-RateLimit-Remaining") == "0":
		kind = PrimaryLimit
	case status == http.StatusTooManyRequests || len(header.Values("Retry-After")) > 0 ||
		ContainsFold(body, rateLimitPhrase) || ContainsFold(body, secondaryRateLimitPhrase) ||
		ContainsFold(body, abuseDetectionPhrase):
		kind = SecondaryLimit
	default:
		return NoLimit, 0
	}
	return kind, LimitWait(kind, header, now)
}

// LimitWait reads GitHub's Retry-After or a primary limit's reset. GitHub asks clients to
// wait a minute when neither names a wait. Already-passed times need no further wait.
func LimitWait(kind LimitKind, header http.Header, now time.Time) time.Duration {
	const largest = time.Duration(math.MaxInt64)
	const largestSeconds = uint64(largest / time.Second)
	retryAfter := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, ok := parseLimitSeconds(retryAfter); ok {
		if seconds <= 0 {
			return 0
		}
		if uint64(seconds) > largestSeconds {
			return largest
		}
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(retryAfter); err == nil {
		return max(date.Sub(now), 0)
	}
	if kind == PrimaryLimit {
		if reset, ok := parseLimitSeconds(header.Get("X-RateLimit-Reset")); ok {
			nowSeconds := now.Unix()
			if reset <= nowSeconds {
				return 0
			}
			// Subtract epoch seconds before converting to avoid overflowing time.Unix or Duration.
			seconds := uint64(reset) - uint64(nowSeconds)
			if seconds > largestSeconds+1 {
				return largest
			}
			nanos := seconds*uint64(time.Second) - uint64(now.Nanosecond())
			return time.Duration(min(nanos, uint64(largest)))
		}
	}
	return time.Minute
}

// ParseInt saturates on overflow, but can return ErrRange before seeing a malformed suffix.
func parseLimitSeconds(value string) (int64, bool) {
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err == nil {
		return seconds, true
	}
	if !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	first := 0
	if value[0] == '+' || value[0] == '-' {
		first++
	}
	for i := first; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	return seconds, true
}

// ContainsFold reports whether body holds phrase in any case, without copying the
// body. Phrase must be lower-case ASCII and start with a letter. Scanning for that
// first letter in either case took about half the time of copying a 1 MiB answer.
func ContainsFold(body []byte, phrase string) bool {
	first := string([]byte{phrase[0], phrase[0] - 'a' + 'A'})
	for len(body) >= len(phrase) {
		at := bytes.IndexAny(body[:len(body)-len(phrase)+1], first)
		if at < 0 {
			return false
		}
		if bytes.EqualFold(body[at:at+len(phrase)], []byte(phrase)) {
			return true
		}
		body = body[at+1:]
	}
	return false
}
