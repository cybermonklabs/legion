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
	case status != http.StatusForbidden && status != http.StatusTooManyRequests:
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
	if (status == http.StatusForbidden || status == http.StatusTooManyRequests) && (NamesSecondaryLimit(body) || kind == NoLimit && containsFold(body, rateLimitPhrase)) {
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

// LimitWait is how long a limit GitHub answered with lasts from now: its Retry-After (delta
// seconds or an HTTP date), else its reset where X-RateLimit-Remaining is 0, else a minute.
func LimitWait(header http.Header, now time.Time) time.Duration {
	if wait, named := retryAfterWait(header, now); named {
		return wait
	}
	if wait, named := resetWait(header, now); named {
		return wait
	}
	return time.Minute
}

const largestLimitWait = time.Duration(math.MaxInt64)

// retryAfterWait is the wait the answer's Retry-After names, in delta seconds or as an HTTP date,
// and whether it names one the reader can read.
func retryAfterWait(header http.Header, now time.Time) (time.Duration, bool) {
	const largestSeconds = uint64(largestLimitWait / time.Second)
	retryAfter := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, ok := parseLimitSeconds(retryAfter); ok {
		if seconds <= 0 {
			return 0, true
		}
		if uint64(seconds) > largestSeconds {
			return largestLimitWait, true
		}
		return time.Duration(seconds) * time.Second, true
	}
	if date, err := http.ParseTime(retryAfter); err == nil {
		return max(date.Sub(now), 0), true
	}
	return 0, false
}

// resetWait is the wait until the answer's X-RateLimit-Reset where its X-RateLimit-Remaining is 0,
// and whether the answer names such a reset.
func resetWait(header http.Header, now time.Time) (time.Duration, bool) {
	const largestSeconds = uint64(largestLimitWait / time.Second)
	if header.Get("X-RateLimit-Remaining") != "0" {
		return 0, false
	}
	reset, ok := parseLimitSeconds(header.Get("X-RateLimit-Reset"))
	if !ok {
		return 0, false
	}
	nowSeconds := now.Unix()
	if reset <= nowSeconds {
		return 0, true
	}
	seconds := uint64(reset) - uint64(nowSeconds)
	if seconds > largestSeconds+1 {
		return largestLimitWait, true
	}
	nanos := seconds*uint64(time.Second) - uint64(now.Nanosecond())
	return time.Duration(min(nanos, uint64(largestLimitWait))), true
}

// HoldOf is the hold of the installation, the App or the user whose credential GitHub answered
// with status, header and body (the body's first bytes, all of them when whole) at now, by the
// refusal rule's reading of that answer (ReadBody) and nothing else. It holds until the latest of:
//  1. the Retry-After of any 4xx but a 401;
//  2. the reset of any 4xx but a 401 that shows X-RateLimit-Remaining 0 and an X-RateLimit-Reset,
//     whatever the rule reads it as, a refusal of no rate among them;
//  3. the rule's own hold, LimitWait (its Retry-After, else its reset, else a minute), of a
//     secondary refusal, of an unclassified 429, and of a primary refusal whose reset 2 does not
//     read (one with no X-RateLimit-Reset, or whose message names the limit while requests
//     remain);
//  4. the wording floor: LimitWait of a 403 or a 422 whose body mentions a rate limit anywhere
//     (BodyReading.MentionsRateLimit: "rate limit", "secondary rate-limit" or "abuse detection
//     mechanism", in any case), whatever the rule reads it as, an unclassified refusal and a
//     refusal of no rate among them;
//  5. the header floor: a minute for a 403, a 422 or a 429 (a refusal the rule reads, but a 401)
//     that shows X-RateLimit-Remaining 0 and no reset 2 reads, or a Retry-After 1 cannot read,
//     whatever the rule reads it as.
//
// A refusal of no rate (BodyReading.NonRate) holds by 1, 2, 4 and 5 alone, and a 401 by none of
// them, since its headers describe the caller's address rather than the credential. kind is
// PrimaryLimit when the hold ends at a reset (2, or a reset LimitWait read), else SecondaryLimit,
// and wait is the hold's end less now. An answer that holds nothing is NoLimit and 0. Only the
// hold of a 403 or a 422 depends on its body (holdReadsBody).
func HoldOf(status int, header http.Header, body []byte, whole bool, now time.Time) (kind LimitKind, wait time.Duration) {
	if !mayHold(status) {
		return NoLimit, 0
	}
	note := func(end LimitKind, until time.Duration) {
		if kind == NoLimit || until > wait || until == wait && end == PrimaryLimit {
			kind, wait = end, until
		}
	}
	retryAfterUntil, retryAfter := retryAfterWait(header, now)
	resetUntil, reset := resetWait(header, now)
	limitWait := func() {
		if reset && !retryAfter {
			note(PrimaryLimit, LimitWait(header, now))
		} else {
			note(SecondaryLimit, LimitWait(header, now))
		}
	}
	reading := ReadBody(status, header, body, whole)
	if status != http.StatusUnauthorized {
		if retryAfter {
			note(SecondaryLimit, retryAfterUntil)
		}
		if reset {
			note(PrimaryLimit, resetUntil)
		}
		if reading.Read && (header.Get("X-RateLimit-Remaining") == "0" && !reset || header.Get("Retry-After") != "" && !retryAfter) {
			note(SecondaryLimit, time.Minute)
		}
	}
	unclassified := reading.Class == UnclassifiedLimit.RefusalClass()
	if reading.Class == SecondaryLimit.RefusalClass() || unclassified && status == http.StatusTooManyRequests ||
		reading.Class == PrimaryLimit.RefusalClass() && !reset {
		limitWait()
	}
	if reading.MentionsRateLimit && holdReadsBody(status) {
		limitWait()
	}
	return kind, wait
}

// holdReadsBody is whether HoldOf's hold of an answer of status depends on its body: a 403's or a
// 422's, whose class and mention of a rate limit the rule reads there. A 429's hold is the
// rule's own hold whatever its body says, and a 401's and any other 4xx's are their headers'.
func holdReadsBody(status int) bool {
	return status == http.StatusForbidden || status == http.StatusUnprocessableEntity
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
