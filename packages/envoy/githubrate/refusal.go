package githubrate

import (
	"bytes"
	"compress/gzip"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"sync"
)

var (
	primaryRefusalPrefixes = [...]string{"API rate limit exceeded", "API rate limit already exceeded"}
	// permissionMessages are the messages of GitHub's 403s that refuse access, not a rate:
	// a token without the permission (docs.github.com/rest/using-the-rest-api/troubleshooting-the-rest-api#resource-not-accessible),
	// an organization's SAML enforcement, an organization's IP allow list and a suspended installation.
	permissionMessages = [...]string{
		"Resource not accessible by integration",
		"Resource not accessible by personal access token",
		"Must have admin rights",
		"Resource protected by organization SAML enforcement",
		"Although you appear to have the correct authorization credentials",
		"This installation has been suspended",
	}
)

type ruleBody struct {
	read       bool
	said       LimitKind
	permission bool
}

func (b *ruleBody) note(errorType, message string) {
	said, permission := ruleMessage(message)
	if said == NoLimit && errorType == GraphQLRateLimitedType {
		said = UnclassifiedLimit
	}
	if saidRank(said) > saidRank(b.said) {
		b.said = said
	}
	b.permission = b.permission || permission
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

func ruleMessage(message string) (said LimitKind, permission bool) {
	if isSecondaryRefusalMessage(message) {
		return SecondaryLimit, false
	}
	for _, prefix := range primaryRefusalPrefixes {
		if hasRefusalPrefix(message, prefix) {
			return PrimaryLimit, false
		}
	}
	for _, prefix := range permissionMessages {
		if hasRefusalPrefix(message, prefix) {
			return NoLimit, true
		}
	}
	return NoLimit, false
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

func ruleKind(status int, header http.Header, body ruleBody) LimitKind {
	switch status {
	case http.StatusTooManyRequests:
	case http.StatusForbidden:
		if body.read && body.permission && body.said == NoLimit {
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
// message or a list of errors. A body of anything else (no JSON, JSON stopped short, an object with
// neither) is no envelope, so its ruleBody is not read and the rule names the answer a gap.
func parseRuleBody(body []byte) ruleBody {
	var reply struct {
		Message *string        `json:"message"`
		Errors  jsontext.Value `json:"errors"`
	}
	if json.Unmarshal(body, &reply) != nil {
		return ruleBody{}
	}
	var read ruleBody
	if reply.Message != nil {
		read.read = true
		read.note("", *reply.Message)
	}
	var entries []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if len(reply.Errors) != 0 && json.Unmarshal(reply.Errors, &entries) == nil && len(entries) != 0 {
		read.read = true
		for _, entry := range entries {
			read.note(entry.Type, entry.Message)
		}
	}
	return read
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
// limit, one that starts with a permission's message names that, and one that names either only
// after words of its own names nothing. Text in which no line names one is nothing the rule
// decoded: its ruleBody is not read, and the rule names the answer a gap.
func parseRuleText(body []byte) ruleBody {
	if read := parseRuleBody(body); read.read {
		return read
	}
	var read ruleBody
	for line := range bytes.Lines(body) {
		message := string(bytes.TrimSpace(line))
		if said, permission := ruleMessage(message); said != NoLimit || permission {
			read.read = true
			read.note("", message)
		}
	}
	return read
}

func decodeRuleText(reader io.Reader, compressed bool) (ruleBody, bool) {
	body, whole := peekRuleBody(reader, compressed)
	if !whole {
		return ruleBody{}, false
	}
	read := parseRuleText(body)
	return read, read.read
}

// readGraphQLRule reads a query's answer as GitHub's GraphQL envelope: an object whose data is an
// object or whose errors list at least one error. Anything else, an empty body or {} among them,
// is no envelope, and the rule names the answer a gap.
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
	errors := 0
	scanned, data := scanGraphQLEnvelope(reader, nil, func(errorType, message string) {
		errors++
		read.note(errorType, message)
	})
	if !scanned || !data && errors == 0 {
		return ruleBody{}, false
	}
	read.read = true
	return read, true
}

func readRefusal(response *http.Response, graphQL bool, finish func(quotaBodyResult)) {
	if graphQL && response.StatusCode == http.StatusOK {
		readRuleAnswer(response, true, readGraphQLRule, finish)
		return
	}
	readRuleAnswer(response, false, decodeRuleBody, finish)
}

// readRuleAnswer reads one of GitHub's answers by the rule as its body passes: the body of a 403 or
// a 429, or of a query's 200 (query), with decode, the reader of that body's form
// (decodeRuleBody, readGraphQLRule, decodeRuleText). Any other answer refused nothing, and its body
// is left as it was, unread.
func readRuleAnswer(response *http.Response, query bool, decode func(io.Reader, bool) (ruleBody, bool), finish func(quotaBodyResult)) {
	status, header := response.StatusCode, response.Header
	if !isRefusalStatus(status) && !query {
		finish(quotaBodyResult{NoLimit, true})
		return
	}
	unread := quotaBodyResult{ruleKind(status, header, ruleBody{}), false}
	if response.Body == nil || response.Body == http.NoBody {
		finish(unread)
		return
	}
	compressed, supported := quotaBodyEncoding(header)
	if !supported {
		finish(unread)
		return
	}
	parse := func(reader io.Reader) quotaBodyResult {
		read, inspected := decode(reader, compressed)
		return quotaBodyResult{ruleKind(status, header, read), inspected}
	}
	if buffered, ok := response.Body.(quotaBodySnapshotter); ok {
		body, complete := buffered.QuotaBodySnapshot()
		if !complete {
			finish(unread)
			return
		}
		finish(parse(bytes.NewReader(body)))
		return
	}
	observeQuotaBody(response, parse, finish)
}

// AnswerReading is the refusal rule's reading of one of GitHub's answers (ReadAnswer,
// ReadTextAnswer).
type AnswerReading struct {
	mu     sync.Mutex
	status int
	header http.Header
	done   bool
	result quotaBodyResult
}

// ReadAnswer reads GitHub's answer to one call by the refusal rule as its body passes, unchanged,
// to whoever reads the body it returns. The rule: a 429 is always a refusal; a 403 is one unless
// its body's message is one of GitHub's non-rate messages (permissionMessages: a missing
// permission, SAML enforcement, an IP allow list, a suspended installation), whatever its headers
// say; a GraphQL query's 200 (graphQL) is one when
// the errors of its body name a rate limit, by type RATE_LIMITED or by a documented rate message.
// A refusal's kind is primary for X-RateLimit-Remaining 0, else secondary for any Retry-After, else
// the limit its body's documented rate message names ("API rate limit exceeded" or "API rate limit
// already exceeded" primary, "You have exceeded a secondary rate limit" or "You have triggered an
// abuse detection mechanism" secondary), else unclassified. The body is read to the inspection
// limit (64 KiB of a 403's or a 429's body; for a query's 200, the bound the quota observer's
// GraphQL reader keeps); a body that is cut off, passes that limit or has an encoding the reader
// does not read is left to the headers, and the reading names that gap. Any other answer's body is
// returned as it was, and its reading names neither.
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
// the space around it, a message that names a limit or a non-rate refusal only where it starts
// with one of the documented messages. Text in which no line starts with one is nothing the rule
// decoded, so the reading names a gap, of the class the headers give, as it does for a body that
// is cut off, passes the limit or has an encoding the reader does not read. Every other answer, a
// 200's pack among them, is returned as it was, unread, and its reading names neither.
func ReadTextAnswer(status int, header http.Header, body io.ReadCloser) (io.ReadCloser, *AnswerReading) {
	reading := &AnswerReading{status: status, header: header}
	response := &http.Response{StatusCode: status, Header: header, Body: body}
	readRuleAnswer(response, false, decodeRuleText, reading.finish)
	return response.Body, reading
}

func (r *AnswerReading) finish(result quotaBodyResult) {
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
		if isRefusalStatus(r.status) {
			return ruleKind(r.status, r.header, ruleBody{}).RefusalClass(), true
		}
		return "", r.status == http.StatusOK
	}
	return r.result.kind.RefusalClass(), !r.result.inspected
}
