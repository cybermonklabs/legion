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
	secondaryRateLimitPhrase = "secondary rate limit"
	secondaryRateLimitHyphen = "secondary rate-limit"
	abuseDetectionPhrase     = "abuse detection mechanism"
)

// GraphQLRateLimitedType is the exact type GitHub puts in a GraphQL errors entry.
const GraphQLRateLimitedType = "RATE_LIMITED"

// ClassifyGraphQLError classifies one already-parsed provider errors entry for pacing.
func ClassifyGraphQLError(errorType, message string) LimitKind {
	return classifyGraphQLError(errorType, NamesSecondaryLimit([]byte(message)))
}

func classifyGraphQLError(errorType string, secondaryWording bool) LimitKind {
	switch {
	case secondaryWording:
		return SecondaryLimit
	case errorType == GraphQLRateLimitedType:
		return PrimaryLimit
	default:
		return NoLimit
	}
}

// ClassifyLimit reports which rate limit a GitHub REST answer carries and how long to wait.
// Explicit secondary-limit wording takes precedence over an exhausted primary budget.
// Without either, a 429, Retry-After or general rate-limit wording signals a secondary limit.
func ClassifyLimit(status int, header http.Header, body []byte, now time.Time) (LimitKind, time.Duration) {
	kind := limitWithRefusalWording(status, limitFromHeaders(status, header), body)
	if kind == NoLimit {
		return NoLimit, 0
	}
	return kind, LimitWait(header, now)
}

func limitFromHeaders(status int, header http.Header) LimitKind {
	switch {
	case !isRefusalStatus(status):
		return NoLimit
	case header.Get("X-RateLimit-Remaining") == "0":
		return PrimaryLimit
	case status == http.StatusTooManyRequests || header.Get("Retry-After") != "":
		return SecondaryLimit
	default:
		return NoLimit
	}
}

func limitWithRefusalWording(status int, kind LimitKind, body []byte) LimitKind {
	if isRefusalStatus(status) && (NamesSecondaryLimit(body) || kind == NoLimit && containsFold(body, rateLimitPhrase)) {
		return SecondaryLimit
	}
	return kind
}

// RefusalClass is the label used in quota metrics and receipts.
func (kind LimitKind) RefusalClass() string {
	switch kind {
	case PrimaryLimit:
		return "primary"
	case SecondaryLimit:
		return "secondary"
	default:
		return ""
	}
}

// NamesSecondaryLimit is whether body holds GitHub's wording of a secondary limit, in any case:
// "secondary rate limit", "secondary rate-limit" or "abuse detection mechanism". ClassifyLimit and
// Dispatch's GraphQL envelope reader both read that wording through this one check.
func NamesSecondaryLimit(body []byte) bool {
	return containsFold(body, secondaryRateLimitPhrase) || containsFold(body, secondaryRateLimitHyphen) ||
		containsFold(body, abuseDetectionPhrase)
}

// LimitWait reads GitHub's Retry-After, then X-RateLimit-Reset if no requests remain.
// GitHub asks clients to wait a minute when neither names a wait. Already-passed times
// need no further wait.
func LimitWait(header http.Header, now time.Time) time.Duration {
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
	if header.Get("X-RateLimit-Remaining") == "0" {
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

// containsFold reports whether body holds phrase in any case, without copying the
// body. Phrase must be lower-case ASCII and start with a letter. Scanning for that
// first letter in either case took about half the time of copying a 1 MiB answer.
func containsFold(body []byte, phrase string) bool {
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
