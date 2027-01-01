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

type LimitKind uint8

const (
	NoLimit LimitKind = iota
	PrimaryLimit
	SecondaryLimit
	// UnclassifiedLimit is a refusal whose kind neither its headers nor its body tell: a 403 or a
	// 429 with no documented message and no rate header, or a GraphQL error typed RATE_LIMITED
	// whose message names neither limit.
	UnclassifiedLimit
)

// GitTransportClass is the class of a refusal of git's own transport (a 429 from the host git
// fetches and pushes over), which names no limit of the API's.
const GitTransportClass = "git_transport"

const (
	rateLimitPhrase          = "rate limit"
	secondaryRateLimitPhrase = "secondary rate limit"
	secondaryRateLimitHyphen = "secondary rate-limit"
	abuseDetectionPhrase     = "abuse detection mechanism"
)

const GraphQLRateLimitedType = "RATE_LIMITED"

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

func quotaLimitFromHeaders(status int, header http.Header) LimitKind {
	if remaining := header.Values("X-RateLimit-Remaining"); len(remaining) == 1 && remaining[0] == "0" {
		return PrimaryLimit
	}
	if status == http.StatusTooManyRequests {
		return SecondaryLimit
	}
	if values := header.Values("Retry-After"); len(values) == 1 {
		retry := strings.TrimSpace(values[0])
		if len(retry) != 0 && retry[0] >= '0' && retry[0] <= '9' {
			if _, ok := parseLimitSeconds(retry); ok {
				return SecondaryLimit
			}
		}
		if _, err := http.ParseTime(retry); err == nil {
			return SecondaryLimit
		}
	}
	return NoLimit
}

func limitWithRefusalWording(status int, kind LimitKind, body []byte) LimitKind {
	if isRefusalStatus(status) && (NamesSecondaryLimit(body) || kind == NoLimit && containsFold(body, rateLimitPhrase)) {
		return SecondaryLimit
	}
	return kind
}

// RefusalClass is the class a refusal of this kind is counted and logged under: primary,
// secondary or unclassified, and empty for NoLimit.
func (kind LimitKind) RefusalClass() string {
	switch kind {
	case PrimaryLimit:
		return "primary"
	case SecondaryLimit:
		return "secondary"
	case UnclassifiedLimit:
		return "unclassified"
	default:
		return ""
	}
}

func NamesSecondaryLimit(body []byte) bool {
	return containsFold(body, secondaryRateLimitPhrase) || containsFold(body, secondaryRateLimitHyphen) ||
		containsFold(body, abuseDetectionPhrase)
}

func isSecondaryRefusalMessage(message string) bool {
	for _, prefix := range [...]string{
		"You have exceeded a " + secondaryRateLimitPhrase,
		"You have exceeded a " + secondaryRateLimitHyphen,
		"You have triggered an " + abuseDetectionPhrase,
	} {
		if hasRefusalPrefix(message, prefix) {
			return true
		}
	}
	return false
}

func hasRefusalPrefix(message, prefix string) bool {
	return len(message) >= len(prefix) && strings.EqualFold(message[:len(prefix)], prefix) &&
		(len(message) == len(prefix) || strings.ContainsRune(" .,:;!?\t\r\n", rune(message[len(prefix)])))
}

// LimitWait is how long GitHub asks a client to wait from now: Retry-After, relative or a date, or
// else, with no requests remaining, until X-RateLimit-Reset, or else a minute. A wait until an end
// GitHub names (LimitEnd: a Retry-After date, or the reset) is the later of the end from now and
// the end from GitHub's Date header (EndByDate), so a reader whose clock is ahead of GitHub's holds
// as long as GitHub's own clock asks, and one whose clock is behind holds as long as its own clock
// asks: never shorter than either.
func LimitWait(header http.Header, now time.Time) time.Duration {
	if end, ok := LimitEnd(header); ok {
		wait := UntilEnd(end, now)
		if byDate, dated := EndByDate(header); dated {
			wait = max(wait, byDate)
		}
		return wait
	}
	if wait, ok := retryAfterWait(header, now); ok {
		return wait
	}
	return time.Minute
}

const (
	largestWait        = time.Duration(math.MaxInt64)
	largestWaitSeconds = uint64(largestWait / time.Second)
)

func retryAfterWait(header http.Header, now time.Time) (time.Duration, bool) {
	retryAfter := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, ok := parseLimitSeconds(retryAfter); ok {
		if seconds <= 0 {
			return 0, true
		}
		if uint64(seconds) > largestWaitSeconds {
			return largestWait, true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if date, err := http.ParseTime(retryAfter); err == nil {
		return max(date.Sub(now), 0), true
	}
	return 0, false
}

// LimitEnd answers the end GitHub names for its wait, in seconds since the epoch, where LimitWait
// waits until one: a Retry-After HTTP date, or else, with no Retry-After LimitWait reads and no
// requests remaining, X-RateLimit-Reset. A Retry-After in seconds names no end.
func LimitEnd(header http.Header) (int64, bool) {
	retryAfter := strings.TrimSpace(header.Get("Retry-After"))
	if _, ok := parseLimitSeconds(retryAfter); ok {
		return 0, false
	}
	if date, err := http.ParseTime(retryAfter); err == nil {
		return date.Unix(), true
	}
	if header.Get("X-RateLimit-Remaining") != "0" {
		return 0, false
	}
	return parseLimitSeconds(header.Get("X-RateLimit-Reset"))
}

// EndByDate is the wait until the end GitHub names (LimitEnd) from GitHub's Date header, which no
// offset of the reader's clock changes; false where LimitWait waits until no end GitHub names or
// GitHub sent no Date it can read.
func EndByDate(header http.Header) (time.Duration, bool) {
	end, ok := LimitEnd(header)
	if !ok {
		return 0, false
	}
	date, err := http.ParseTime(header.Get("Date"))
	if err != nil {
		return 0, false
	}
	return UntilEnd(end, date), true
}

// StatedEnd is the end of the wait GitHub asks for, on GitHub's own clock: its Date header plus the
// wait LimitWait reads at that Date, which for an end GitHub names (LimitEnd) is that end; or,
// with no Date it can read, the end GitHub names. So no reader's clock enters it. false where
// GitHub sent no Date and named no end (a Retry-After in seconds, or no Retry-After at all).
func StatedEnd(header http.Header) (time.Time, bool) {
	if date, err := http.ParseTime(header.Get("Date")); err == nil {
		return date.Add(LimitWait(header, date)), true
	}
	if end, ok := LimitEnd(header); ok {
		return time.Unix(end, 0), true
	}
	return time.Time{}, false
}

// UntilEnd is the wait from now until end, in seconds since the epoch; zero once it passed.
func UntilEnd(end int64, now time.Time) time.Duration {
	nowSeconds := now.Unix()
	if end <= nowSeconds {
		return 0
	}
	seconds := uint64(end) - uint64(nowSeconds)
	if seconds > largestWaitSeconds+1 {
		return largestWait
	}
	nanos := seconds*uint64(time.Second) - uint64(now.Nanosecond())
	return time.Duration(min(nanos, uint64(largestWait)))
}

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
