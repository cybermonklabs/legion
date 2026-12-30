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

// namesSecondaryLimit is whether text mentions GitHub's secondary or abuse wording anywhere in it,
// in any case: "secondary rate limit", "secondary rate-limit" or "abuse detection mechanism".
func namesSecondaryLimit(body []byte) bool {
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
// hold of a 403 or a 422 depends on its body (holdReadsBody). A caller that records the hold by its
// kind (the Counter, Dispatch's REST client) reads the kind through WordedKind first, as main does.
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

// WordedKind is kind, HoldOf's kind of an answer of status whose body (its first bytes) is body, as
// main reads it (limitWithRefusalWording): a 403 or a 429 whose body carries GitHub's secondary or
// abuse wording is the secondary limit whatever its headers say. Its hold still ends where HoldOf
// says, at the reset where no request remains, but as a secondary limit it holds every transport
// of the installation and Dispatch's rate readings, not its REST calls alone. Any other kind, and
// any other answer's, is kept.
func WordedKind(status int, kind LimitKind, body []byte) LimitKind {
	if kind == PrimaryLimit && (status == http.StatusForbidden || status == http.StatusTooManyRequests) && namesSecondaryLimit(body) {
		return SecondaryLimit
	}
	return kind
}

// QueryHold is the hold of the installation whose token sent a GraphQL query, after GitHub answered
// it (QueryHoldOf).
type QueryHold struct {
	// Kind is NoLimit for an answer that holds nothing. Otherwise it is the kind of the first reading
	// below that holds the answer: HoldOf's, as WordedKind reads it, for an answer of a status the
	// rule reads, the rule's (ruleKind) for a query's 200, which may be UnclassifiedLimit, else
	// SecondaryLimit for a floor's hold that is Secondary and PrimaryLimit for one that is not.
	Kind LimitKind
	// Wait is how long the hold lasts from now: the longest wait of the readings that hold it.
	Wait time.Duration
	// Secondary is whether the hold is of a limit GitHub shares between the installation's REST calls
	// and its queries (a secondary limit), rather than of the installation's GraphQL budget alone.
	Secondary bool
	// Texts are the envelope's texts that name a limit, for a caller to show: the top-level message
	// and each error ("<type>: <message>") that the rule reads as a limit, that is typed
	// RATE_LIMITED, or that carries GitHub's secondary or abuse wording.
	Texts []string
	// Answered is whether the caller gets GitHub's answer as it came and the hold binds only the
	// queries after it: a 422 held by its authoritative rate headers alone (X-RateLimit-Remaining 0
	// and a reset), which no floor holds as a limit.
	Answered bool
}

// QueryHoldOf is the hold of a GraphQL query's answer: the status, header and body (the body's first
// bytes, all of them when whole) GitHub answered at now. It holds for the longest of:
//  1. HoldOf's hold, for an answer of a status the refusal rule reads (isRuleRefusalStatus) but a
//     422: the shared rule's hold of a refusal, of the kind WordedKind reads, as on main: a 403 or
//     a 429 whose body carries GitHub's secondary or abuse wording anywhere in its bytes, in a
//     message or not, is the secondary limit whatever its headers say, which holds the
//     installation's REST calls too (Secondary), unless no message of its envelope carries the
//     wording and an error of it is typed RATE_LIMITED. An answer of any other status refused
//     nothing, a 404 with a Retry-After among them: it holds by the floors below alone, as the
//     client held it before, and its caller gets GitHub's answer. A 422 is GitHub's answer to its
//     caller too, as on main: its Retry-After and its wording hold nothing, and its authoritative
//     rate headers (X-RateLimit-Remaining 0 and a reset) hold the queries after it until the reset,
//     Answered, unless a floor below holds the answer itself;
//  2. the rule's own reading of a query's 200 (the census's: readGraphQLRule and ruleKind), whose
//     errors name a limit, for LimitWait;
//  3. the envelope floor: an envelope whose top-level message or errors name a limit, an error typed
//     RATE_LIMITED or GitHub's secondary or abuse wording anywhere in a message, at any status, for
//     LimitWait. No answer holds less than before: the rule reads a message only where it starts with
//     a documented one, reads no 200's top-level message, and reads no answer of a status that is no
//     refusal, a 400 or a 502 among them, all of which the client held before;
//  4. the pacing floor: a 200 that shows X-RateLimit-Remaining 0 or a Retry-After, for LimitWait.
//     GitHub answers the query that spends the budget's last point with its data, and asks for a
//     pause on a served answer's window headers, which the rule reads as no refusal.
//
// Secondary is GitHub's secondary or abuse wording anywhere in the envelope; else the kind of 1 or
// 2 where it is SecondaryLimit and no error is typed RATE_LIMITED (that type says the GraphQL
// budget is spent); else a 200's Retry-After where no error is typed RATE_LIMITED and requests
// remain. Neither the scope nor the wait of an answer is narrower or shorter than the client's
// own reading gave it before. The envelope is read where the body mentions a limit at all (the type
// RATE_LIMITED, or a phrase BodyReading.MentionsRateLimit names), by the rule's own parse of an
// envelope (walkRuleEnvelope) and, at 200, the rule's GraphQL reading.
func QueryHoldOf(status int, header http.Header, body []byte, whole bool, now time.Time) QueryHold {
	var hold QueryHold
	held := func(kind LimitKind, wait time.Duration) {
		if hold.Kind == NoLimit {
			hold.Kind = kind
		}
		hold.Wait = max(hold.Wait, wait)
	}
	var answered time.Duration
	switch {
	case status == http.StatusUnprocessableEntity:
		if until, reset := resetWait(header, now); reset && until > 0 {
			answered = until
		}
	case isRuleRefusalStatus(status):
		if kind, wait := HoldOf(status, header, body, whole, now); kind != NoLimit {
			held(WordedKind(status, kind, body), wait)
		}
	}
	mentions := mentionsLimit(body)
	if status == http.StatusOK && whole && mentions {
		read, _ := readGraphQLRule(bytes.NewReader(body), false)
		if kind := ruleKind(status, header, read); kind != NoLimit {
			held(kind, LimitWait(header, now))
		}
	}
	var envelope queryEnvelope
	if mentions {
		envelope = readQueryEnvelope(body)
	}
	exhausted := header.Get("X-RateLimit-Remaining") == "0"
	retryAfter := header.Get("Retry-After") != ""
	hold.Secondary = envelope.worded || hold.Kind == SecondaryLimit && !envelope.spent ||
		status == http.StatusOK && retryAfter && !envelope.spent && !exhausted
	if envelope.spent || envelope.worded || status == http.StatusOK && (exhausted || retryAfter) {
		floor := PrimaryLimit
		if hold.Secondary {
			floor = SecondaryLimit
		}
		held(floor, LimitWait(header, now))
	}
	if hold.Kind == NoLimit {
		if answered > 0 {
			return QueryHold{Kind: PrimaryLimit, Wait: answered, Answered: true}
		}
		return QueryHold{}
	}
	hold.Wait = max(hold.Wait, answered)
	hold.Texts = envelope.texts
	return hold
}

// QueryEnvelopeNamesLimit reports a spent budget or secondary limit in a complete GraphQL
// envelope. A pause requested only by the response headers can accompany a successful query.
func QueryEnvelopeNamesLimit(body []byte) bool {
	if !mentionsLimit(body) {
		return false
	}
	envelope := readQueryEnvelope(body)
	return envelope.spent || envelope.worded
}

// mentionsLimit is whether body mentions a limit anywhere: the type RATE_LIMITED, or a phrase
// BodyReading.MentionsRateLimit names. A body that mentions none names no limit in its envelope.
func mentionsLimit(body []byte) bool {
	return bytes.Contains(body, []byte(GraphQLRateLimitedType)) || containsFold(body, rateLimitPhrase) ||
		containsFold(body, secondaryRateLimitHyphen) || containsFold(body, abuseDetectionPhrase) || bytes.Contains(body, []byte(`\u`))
}

// queryEnvelope is what QueryHoldOf reads of an envelope: whether an error is typed RATE_LIMITED
// (spent), whether a message carries GitHub's secondary or abuse wording (worded), and the texts
// that name a limit.
type queryEnvelope struct {
	spent, worded bool
	texts         []string
}

func readQueryEnvelope(body []byte) queryEnvelope {
	var envelope queryEnvelope
	walkRuleEnvelope(body, func(errorType, message string) {
		said, _ := ruleMessage(message)
		spent, worded := errorType == GraphQLRateLimitedType, namesSecondaryLimit([]byte(message))
		envelope.spent = envelope.spent || spent
		envelope.worded = envelope.worded || worded
		if said == NoLimit && !spent && !worded {
			return
		}
		switch {
		case errorType != "" && message != "":
			envelope.texts = append(envelope.texts, errorType+": "+message)
		case errorType != "":
			envelope.texts = append(envelope.texts, errorType)
		default:
			envelope.texts = append(envelope.texts, message)
		}
	})
	return envelope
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
