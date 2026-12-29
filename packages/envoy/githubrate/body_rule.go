package githubrate

import "net/http"

// BodyReading is the refusal rule's reading of one of GitHub's answers whose body its caller read
// before it asked (ReadBody). Class is the refusal's class (RefusalClass: primary, secondary,
// unclassified), empty for an answer that refused nothing or refused for no rate. Gap is whether
// the body the rule needed was not read whole. NonRate is the kind of a refusal of no rate
// (NonRateUnauthorized for a 401, the kind of a 403's non-rate message: NonRatePermission and the
// rest), empty for any other answer, a rate refusal among them. Read is whether the rule reads an
// answer of that status as a refusal it may write (a 401's, a 403's, a 422's or a 429's), so a
// caller decides by the rule's own status predicate and keeps no list of statuses of its own.
// MentionsRateLimit is whether the body's bytes, whole or not, mention a rate limit anywhere in
// them: "rate limit", "secondary rate-limit" or "abuse detection mechanism", in any case, read only
// where the answer names no content encoding. It is the mention for which the counter holds a 403
// or a 422 at least its LimitWait, whatever its class (HoldOf's wording floor).
type BodyReading struct {
	Class             string
	Gap               bool
	NonRate           string
	Read              bool
	MentionsRateLimit bool
}

// ReadBody reads one of GitHub's answers by the refusal rule ReadAnswer keeps, for a caller that
// read the body before it asked: body holds the body's first bytes, all of them when whole. It is
// the reading LogRefusal writes its lines from for the same answer, so a caller that decides by it
// (whether to retry, how to count the attempt) decides as the census counts: a 429 is always a
// refusal; a 403 is one unless its body's top-level message is one of GitHub's non-rate messages
// and its body carries no rate evidence (a documented rate message or an error typed RATE_LIMITED),
// whatever its headers say; a 422 is one only on rate evidence, so a 422 of a validation failure is
// none; its class is primary for X-RateLimit-Remaining 0, else secondary for any Retry-After, else
// the limit its body's documented rate message names, else unclassified (never for a 422). A 403's,
// a 422's or a 429's body not whole, past the inspection limit or not GitHub's envelope is read
// from the headers alone, and the reading names a gap. A 401, and a 403 of a non-rate message,
// refuse for no rate: the reading names their kind (NonRate), no class and no gap. Any other
// answer, a 404 or a 5xx among them, refused nothing: the reading names neither, and is not Read.
// The rule reads the bytes where they lie (snapshotBody), so the reading is whole when ReadBody
// returns, and it starts no goroutine.
func ReadBody(status int, header http.Header, body []byte, whole bool) BodyReading {
	reading := BodyReading{Read: isRuleRefusalStatus(status)}
	if compressed, supported := quotaBodyEncoding(header); !compressed && supported {
		reading.MentionsRateLimit = containsFold(body, rateLimitPhrase) || containsFold(body, secondaryRateLimitHyphen) ||
			containsFold(body, abuseDetectionPhrase)
	}
	response := &http.Response{StatusCode: status, Header: header, Body: snapshotBody(body, whole)}
	readRefusal(response, false, func(result ruleReading) {
		reading.Class, reading.Gap, reading.NonRate = result.kind.RefusalClass(), !result.inspected, result.nonRate
	})
	return reading
}
