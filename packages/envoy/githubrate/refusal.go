package githubrate

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"sync"
)

// The kinds of a refusal of no rate, which QuotaNonRateRefusalMsg names: GitHub refused the call,
// and for something other than a rate limit.
const (
	// NonRatePermission is a 403 whose credential lacks the permission: "Resource not accessible by
	// integration" or "by personal access token", or "Must have admin rights".
	NonRatePermission = "permission"
	// NonRateSAMLEnforcement is a 403 of an organization's SAML enforcement: "Resource protected by
	// organization SAML enforcement".
	NonRateSAMLEnforcement = "saml_enforcement"
	// NonRateIPAllowList is a 403 of an organization's IP allow list: "Although you appear to have
	// the correct authorization credentials".
	NonRateIPAllowList = "ip_allow_list"
	// NonRateSuspendedInstallation is a 403 of a suspended installation: "This installation has
	// been suspended".
	NonRateSuspendedInstallation = "suspended_installation"
	// NonRateUnauthorized is any 401: GitHub does not take the credential.
	NonRateUnauthorized = "unauthorized"
)

var (
	primaryRefusalPrefixes = [...]string{"API rate limit exceeded", "API rate limit already exceeded"}
	// nonRateMessages are the messages of GitHub's 403s that refuse access, not a rate, each with
	// its kind: a token without the permission
	// (docs.github.com/rest/using-the-rest-api/troubleshooting-the-rest-api#resource-not-accessible),
	// an organization's SAML enforcement, an organization's IP allow list and a suspended installation.
	nonRateMessages = [...]struct{ prefix, kind string }{
		{"Resource not accessible by integration", NonRatePermission},
		{"Resource not accessible by personal access token", NonRatePermission},
		{"Must have admin rights", NonRatePermission},
		{"Resource protected by organization SAML enforcement", NonRateSAMLEnforcement},
		{"Although you appear to have the correct authorization credentials", NonRateIPAllowList},
		{"This installation has been suspended", NonRateSuspendedInstallation},
	}
)

// submittedTooQuickly is the message of GitHub's limit on content creation, a secondary limit it
// answers with a 422 (POLL efb4438d): an error's message in the 422's "Validation Failed" envelope,
// or the end of a top-level one, as in "Could not clone: was submitted too quickly".
const submittedTooQuickly = "was submitted too quickly"

// isSubmittedTooQuickly is whether message says it was submitted too quickly: it ends, once trimmed
// of its space and its final periods, with submittedTooQuickly as words of their own, in any case.
func isSubmittedTooQuickly(message string) bool {
	message = strings.TrimRight(strings.TrimSpace(message), ".")
	cut := len(message) - len(submittedTooQuickly)
	if cut < 0 || !strings.EqualFold(message[cut:], submittedTooQuickly) {
		return false
	}
	return cut == 0 || message[cut-1] == ' '
}

// ruleBody is what the rule read of a body: whether it read GitHub's envelope whole (read), the
// highest rate limit its messages name (said), the kind of the first top-level message that is a
// non-rate one (topNonRate): a REST envelope's message or a line of git's text, never an error of
// an errors array, since GitHub's documented exclusion is of the top-level message (rule (A)),
// empty for none; and whether a message, the top-level one or an error's, says it was submitted too
// quickly (quick), which ruleKind reads as the secondary limit on a 422 alone.
type ruleBody struct {
	read       bool
	said       LimitKind
	topNonRate string
	quick      bool
}

func (b *ruleBody) note(errorType, message string) {
	said, _ := ruleMessage(message)
	if said == NoLimit && errorType == GraphQLRateLimitedType {
		said = UnclassifiedLimit
	}
	if saidRank(said) > saidRank(b.said) {
		b.said = said
	}
	b.quick = b.quick || isSubmittedTooQuickly(message)
}

func saidRank(kind LimitKind) int {
	switch kind {
	case SecondaryLimit:
		return 3
	case PrimaryLimit:
		return 2
	case UnclassifiedLimit:
		return 1
	default:
		return 0
	}
}

func ruleMessage(message string) (said LimitKind, nonRate string) {
	if isSecondaryRefusalMessage(message) {
		return SecondaryLimit, ""
	}
	for _, prefix := range primaryRefusalPrefixes {
		if hasRefusalPrefix(message, prefix) {
			return PrimaryLimit, ""
		}
	}
	for _, known := range nonRateMessages {
		if hasRefusalPrefix(message, known.prefix) {
			return NoLimit, known.kind
		}
	}
	return NoLimit, ""
}

func ruleHeaders(header http.Header) LimitKind {
	if remaining := header.Values("X-RateLimit-Remaining"); len(remaining) == 1 && strings.TrimSpace(remaining[0]) == "0" {
		return PrimaryLimit
	}
	if len(header.Values("Retry-After")) != 0 {
		return SecondaryLimit
	}
	return NoLimit
}

// ruleKind is the rate limit the rule reads in an answer of status, from its headers and the body
// read, NoLimit for an answer that is no rate refusal. GitHub's documented non-rate exclusion comes
// first: a 403 whose top-level message is one of its non-rate messages (topNonRate) is no rate
// refusal, whatever its headers name, unless its body carries rate evidence (said: a documented
// rate message, the top-level one or an error's, or an error typed RATE_LIMITED), which wins, as on
// main (POLL 64d65476: the tie goes to counting). Rule (A) counts those messages on a 403 alone and
// from its top-level message alone: an error's non-rate message changes nothing, and a 422 of one
// is read as any 422. Else a 429 or a 403 is a refusal; a 422 is one only on rate evidence; a
// query's 200 is one when its errors name a limit, whatever other error is beside it; and any other
// answer is none. A refusal's kind is primary for X-RateLimit-Remaining 0, else secondary for any
// Retry-After, else the limit its messages name, else unclassified. On a 422 alone, a message that
// says it was submitted too quickly (quick) names the secondary limit (POLL efb4438d).
func ruleKind(status int, header http.Header, body ruleBody) LimitKind {
	if status == http.StatusUnprocessableEntity && body.read && body.quick {
		body.said = SecondaryLimit
	}
	if body.read && body.topNonRate != "" && body.said == NoLimit && status == http.StatusForbidden {
		return NoLimit
	}
	switch status {
	case http.StatusTooManyRequests, http.StatusForbidden:
	case http.StatusUnprocessableEntity:
		if ruleHeaders(header) == NoLimit && (!body.read || body.said != PrimaryLimit && body.said != SecondaryLimit) {
			return NoLimit
		}
	case http.StatusOK:
		if !body.read || body.said == NoLimit {
			return NoLimit
		}
	default:
		return NoLimit
	}
	if kind := ruleHeaders(header); kind != NoLimit {
		return kind
	}
	if body.read && (body.said == PrimaryLimit || body.said == SecondaryLimit) {
		return body.said
	}
	return UnclassifiedLimit
}

// parseRuleBody reads a REST answer's body as GitHub's error envelope: a JSON object with a
// message, or with a list of errors each naming its type or its message. Its message is the
// top-level one: where that is a non-rate message, it names topNonRate, and an error's does not. A
// body of anything else (no JSON, JSON stopped short, an object with neither, an empty message, an
// error that names neither type nor message beside no message) is no envelope, so its ruleBody is
// not read and the rule names the answer a gap.
func parseRuleBody(body []byte) ruleBody {
	var read ruleBody
	top, whole := walkRuleEnvelope(body, read.note)
	read.read = whole
	if top != "" {
		_, read.topNonRate = ruleMessage(top)
	}
	return read
}

// walkRuleEnvelope hands each message of body, read as GitHub's error envelope, to each: its
// top-level message where it is not empty (with no type), then each of its errors with its type. It
// returns that top-level message, empty for none, and whether body is the envelope parseRuleBody
// reads.
func walkRuleEnvelope(body []byte, each func(errorType, message string)) (top string, read bool) {
	var reply struct {
		Message *string        `json:"message"`
		Errors  jsontext.Value `json:"errors"`
	}
	if json.Unmarshal(body, &reply) != nil {
		return "", false
	}
	if reply.Message != nil && *reply.Message != "" {
		read = true
		top = *reply.Message
		each("", top)
	}
	var entries []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if len(reply.Errors) != 0 && json.Unmarshal(reply.Errors, &entries) == nil && len(entries) != 0 {
		named := true
		for _, entry := range entries {
			named = named && (entry.Type != "" || entry.Message != "")
			each(entry.Type, entry.Message)
		}
		read = read || named
	}
	return top, read
}

// peekRuleBody reads a refusal's body for the rule, gzip decoded where the answer says it is gzip:
// the whole of it, or nothing and false for a body that passes the inspection limit (limitPeek) on
// the wire or decoded, or that ends in an error.
func peekRuleBody(reader io.Reader, compressed bool) ([]byte, bool) {
	wire := &io.LimitedReader{R: reader, N: limitPeek + 1}
	reader = wire
	if compressed {
		gz, err := gzip.NewReader(wire)
		if err != nil {
			return nil, false
		}
		defer gz.Close()
		reader = gz
	}
	body, err := io.ReadAll(io.LimitReader(reader, limitPeek+1))
	if err != nil || wire.N == 0 || len(body) > limitPeek {
		return nil, false
	}
	return body, true
}

func decodeRuleBody(reader io.Reader, compressed bool) (ruleBody, bool) {
	body, whole := peekRuleBody(reader, compressed)
	if !whole {
		return ruleBody{}, false
	}
	read := parseRuleBody(body)
	return read, read.read
}

// parseRuleText reads the text body of an answer of git's smart HTTP (ReadTextAnswer): GitHub's
// JSON envelope where the body is one (parseRuleBody), else each line, trimmed of the space around
// it, as a message (ruleMessage), so a line that starts with a documented rate message names its
// limit, one that starts with a non-rate message (nonRateMessages) names that, and one that names
// either only after words of its own names nothing. Text has no errors array, so each line is a
// top-level message, and the first non-rate one names topNonRate. Text in which no line names one
// is nothing the rule decoded: its ruleBody is not read, and the rule names the answer a gap, but
// for a 403 whose headers name its limit (decodeRuleText).
func parseRuleText(body []byte) ruleBody {
	if read := parseRuleBody(body); read.read {
		return read
	}
	var read ruleBody
	for line := range bytes.Lines(body) {
		message := string(bytes.TrimSpace(line))
		if said, nonRate := ruleMessage(message); said != NoLimit || nonRate != "" {
			read.read = true
			read.note("", message)
			read.topNonRate = cmp.Or(read.topNonRate, nonRate)
		}
	}
	return read
}

// decodeRuleText is the reader of the text body of an answer of git's smart HTTP (parseRuleText)
// that ReadTextAnswer reads: a body that is cut off, passes the inspection limit or has an encoding
// the reader does not read is a gap whatever its headers, and text that names nothing is one too,
// but for an answer whose headers name its limit already (headed: a 403 with X-RateLimit-Remaining
// 0 or a Retry-After), whose class needs nothing of its text.
func decodeRuleText(headed bool) func(io.Reader, bool) (ruleBody, bool) {
	return func(reader io.Reader, compressed bool) (ruleBody, bool) {
		body, whole := peekRuleBody(reader, compressed)
		if !whole {
			return ruleBody{}, false
		}
		read := parseRuleText(body)
		return read, read.read || headed
	}
}

// readGraphQLRule reads a query's answer as GitHub's GraphQL envelope: an object whose data is an
// object or whose errors list at least one error, each of its errors naming its type or its
// message. Anything else, an empty body, {} or an error object that names neither ({"errors":[{}]})
// among them, is no envelope, and the rule names the answer a gap.
func readGraphQLRule(reader io.Reader, compressed bool) (ruleBody, bool) {
	if compressed {
		gz, err := gzip.NewReader(reader)
		if err != nil {
			return ruleBody{}, false
		}
		defer gz.Close()
		reader = gz
	}
	var read ruleBody
	errors, nameless := 0, false
	scanned, data := scanGraphQLEnvelope(reader, func(errorType, message string) {
		errors++
		nameless = nameless || errorType == "" && message == ""
		read.note(errorType, message)
	})
	if !scanned || nameless || !data && errors == 0 {
		return ruleBody{}, false
	}
	read.read = true
	return read, true
}

// ruleReading is the rule's reading of one answer: its rate kind and whether the body the rule
// needed was read whole (quotaBodyResult), and the kind of a refusal of no rate (nonRate):
// NonRateUnauthorized for a 401, the kind of the non-rate message of a 403 that is no rate
// refusal, and empty for any other answer.
type ruleReading struct {
	quotaBodyResult
	nonRate string
}

func readRefusal(response *http.Response, graphQL bool, finish func(ruleReading)) {
	if graphQL && response.StatusCode == http.StatusOK {
		readRuleAnswer(response, true, readGraphQLRule, finish)
		return
	}
	readRuleAnswer(response, false, decodeRuleBody, finish)
}

// readRuleAnswer reads one of GitHub's answers by the rule as its body passes: the body of a 403, a
// 422 or a 429, or of a query's 200 (query), with decode, the reader of that body's form
// (decodeRuleBody, readGraphQLRule, decodeRuleText). A 401 refuses the credential whatever its body
// says, so its body is left unread and the reading names NonRateUnauthorized. Any other answer
// refused nothing, and its body is left as it was, unread.
func readRuleAnswer(response *http.Response, query bool, decode func(io.Reader, bool) (ruleBody, bool), finish func(ruleReading)) {
	status, header := response.StatusCode, response.Header
	if status == http.StatusUnauthorized {
		finish(ruleReading{quotaBodyResult{NoLimit, true}, NonRateUnauthorized})
		return
	}
	if !isRuleRefusalStatus(status) && !query {
		finish(ruleReading{quotaBodyResult: quotaBodyResult{NoLimit, true}})
		return
	}
	unread := ruleReading{quotaBodyResult: quotaBodyResult{ruleKind(status, header, ruleBody{}), false}}
	if response.Body == nil || response.Body == http.NoBody {
		finish(unread)
		return
	}
	compressed, supported := quotaBodyEncoding(header)
	if !supported {
		finish(unread)
		return
	}
	// nonRate is set by parse before it returns its result, and read by done once that result is
	// handed on, which observeQuotaBody does only after parse has returned.
	var nonRate string
	parse := func(reader io.Reader) quotaBodyResult {
		read, inspected := decode(reader, compressed)
		kind := ruleKind(status, header, read)
		if kind == NoLimit && status == http.StatusForbidden {
			nonRate = read.topNonRate
		}
		return quotaBodyResult{kind, inspected}
	}
	done := func(result quotaBodyResult) { finish(ruleReading{result, nonRate}) }
	if buffered, ok := response.Body.(quotaBodySnapshotter); ok {
		body, complete := buffered.QuotaBodySnapshot()
		if !complete {
			finish(unread)
			return
		}
		done(parse(bytes.NewReader(body)))
		return
	}
	observeQuotaBody(response, parse, done)
}

// AnswerReading is the refusal rule's reading of one of GitHub's answers (ReadAnswer,
// ReadTextAnswer).
type AnswerReading struct {
	mu     sync.Mutex
	status int
	header http.Header
	done   bool
	result ruleReading
}

// ReadAnswer reads GitHub's answer to one call by the refusal rule as its body passes, unchanged,
// to whoever reads the body it returns. The rule: GitHub's documented non-rate exclusion comes
// first, so a 403 whose body's top-level message (its message, not an error of its errors array) is
// one of GitHub's non-rate messages (nonRateMessages: a missing permission, SAML enforcement, an IP
// allow list, a suspended installation) is no rate refusal, whatever its headers name, unless its
// body carries rate evidence: a documented rate message, the top-level one or an error's, or an
// error typed RATE_LIMITED, which wins. Else a 429 and a 403 are always a refusal; a 422 is one
// only on rate evidence, whatever its message: X-RateLimit-Remaining 0, any Retry-After, or a
// documented rate message in its body (on a 422, "was submitted too quickly", GitHub's limit on
// content creation, is a secondary one), so a 422 of a validation failure is none; a GraphQL
// query's 200 (graphQL) is one when the errors of its body name a rate limit, by type RATE_LIMITED
// or by a documented rate message, whatever other error is beside it. A refusal's kind is primary
// for X-RateLimit-Remaining 0, else secondary for any Retry-After, else the limit its body's
// documented rate message names ("API rate limit exceeded" or "API rate limit already exceeded"
// primary, "You have exceeded a secondary rate limit" or "You have triggered an abuse detection
// mechanism" secondary), else unclassified. The body is read to the inspection limit (64 KiB of a
// 403's, a 422's or a 429's body; for a query's 200, the bound the quota observer's GraphQL reader
// keeps); a body that is cut off, passes that limit or has an encoding the reader does not read is
// left to the headers, and the reading names that gap: for a 422 whose headers name no limit, a gap
// of no class. A 401, and a 403 of a non-rate message, refuse for no rate: the reading names no
// class and no gap, and a 403's kind is its top-level message's where that is a non-rate one
// (NonRate). Any other answer's body is returned as it was, and its reading names neither.
func ReadAnswer(status int, header http.Header, body io.ReadCloser, graphQL bool) (io.ReadCloser, *AnswerReading) {
	reading := &AnswerReading{status: status, header: header}
	response := &http.Response{StatusCode: status, Header: header, Body: body}
	readRefusal(response, graphQL, reading.finish)
	return response.Body, reading
}

// ReadTextAnswer reads an answer of git's smart HTTP on github.com (its ref advertisement and its
// pack exchange) by the rule ReadAnswer keeps, as its body passes, unchanged, to whoever reads the
// body it returns. The body of a 403 or a 429 there is text, not GitHub's JSON: it is read to the
// inspection limit as GitHub's envelope where it is one, else line by line, each line, trimmed of
// the space around it, a message that names a limit or a non-rate refusal only where it starts with
// one of the documented messages. Text has no errors array, so each line is a top-level message,
// and a 403 with a line of a non-rate message is no rate refusal unless another line names a limit,
// which wins. Text in which no line starts with one is nothing the rule decoded: a 403 whose
// headers name its limit (X-RateLimit-Remaining 0 primary, else a Retry-After secondary) is of that
// class and names no gap, since its class needs nothing of its text, and any other answer's reading
// names a gap, of the class the headers give (unclassified for a 403 with no rate evidence), as it
// does for a body that is cut off, passes the limit or has an encoding the reader does not read. A
// 401, and a 403 of a non-rate message, refuse for no rate, as they do for ReadAnswer. Every other
// answer, a 200's pack among them, is returned as it was, unread, and its reading names neither.
func ReadTextAnswer(status int, header http.Header, body io.ReadCloser) (io.ReadCloser, *AnswerReading) {
	reading := &AnswerReading{status: status, header: header}
	response := &http.Response{StatusCode: status, Header: header, Body: body}
	headed := status == http.StatusForbidden && ruleKind(status, header, ruleBody{}) != UnclassifiedLimit
	readRuleAnswer(response, false, decodeRuleText(headed), reading.finish)
	return response.Body, reading
}

func (r *AnswerReading) finish(result ruleReading) {
	r.mu.Lock()
	r.done, r.result = true, result
	r.mu.Unlock()
}

// Class is the reading's class (RefusalClass: primary, secondary, unclassified, or empty for an
// answer that refused nothing) and whether the body the rule needed was not read whole (gap). A
// body not yet read to its end or closed reads as a gap, of a class from the headers alone.
func (r *AnswerReading) Class() (class string, gap bool) {
	if r == nil {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.done {
		if isRuleRefusalStatus(r.status) {
			return ruleKind(r.status, r.header, ruleBody{}).RefusalClass(), true
		}
		return "", r.status == http.StatusOK
	}
	return r.result.kind.RefusalClass(), !r.result.inspected
}

// NonRate is the kind of the reading's refusal of no rate (NonRateUnauthorized for a 401, the kind
// of a 403's non-rate message, its top-level message's where that is one: NonRatePermission and the
// rest), and empty for an answer that is no such refusal, a rate refusal among them. A 403 whose
// body is not yet read to its end or closed names none: until the rule has read its message it is a
// rate refusal of a class from its headers (Class).
func (r *AnswerReading) NonRate() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result.nonRate
}
