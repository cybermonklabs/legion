package main

// lists_built_test.go holds c-identity of dispatch://INFRA-7293 (R2) on a built server: the
// envoy-dispatch this tree builds, booted on a database of its own, names the caller of each
// answer in the Dispatch-Caller header, in the members GET /api/v2/me answers the same
// credential, on the read the command lines make first and on a comment list answered from what
// the server kept. The header is named here as a string, and read with a parser of RFC 9651's
// Dictionary written in this file, so the test holds the built server's header to the standard
// rather than to whatever the server's own serializer writes.
//
// The parser and callerHeaderDifference are a copy of the routes package's
// (internal/dispatch/routes/caller_header_test.go, TestEveryAuthenticatedAnswerNamesItsCaller's),
// since the test files of two packages share no code; the two copies hold one contract.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// callerHeader is the header an answer names its caller in.
const callerHeader = "Dispatch-Caller"

// sfKind is the type of one bare item of a Structured Field (RFC 9651, section 3.3).
type sfKind int

const (
	sfInteger sfKind = iota
	sfDecimal
	sfString
	sfToken
	sfByteSequence
	sfBoolean
	sfDate
	sfDisplayString
)

func (kind sfKind) String() string {
	return [...]string{"integer", "decimal", "string", "token", "byte sequence", "boolean", "date", "display string"}[kind]
}

// sfBare is one bare item: its kind, and the value of that kind. An integer and a date are
// integer, a string, a token and a display string text (a display string's decoded), a byte
// sequence bytes and a boolean boolean.
type sfBare struct {
	kind    sfKind
	integer int64
	decimal float64
	text    string
	bytes   []byte
	boolean bool
}

// sfParameter is one parameter of an item or an inner list, in the order the field wrote them.
type sfParameter struct {
	key   string
	value sfBare
}

// sfItem is one item: a bare item and its parameters.
type sfItem struct {
	bare       sfBare
	parameters []sfParameter
}

// sfMember is one member's value of a Dictionary: an item, or an inner list of items (inner),
// with the parameters of the item or of the list.
type sfMember struct {
	inner      bool
	item       sfBare
	items      []sfItem
	parameters []sfParameter
}

// sfEntry is one member of a Dictionary, under its key, in the order the field wrote them. A key
// written twice is two entries here: RFC 9651 keeps the last, and the test refuses the field.
type sfEntry struct {
	key    string
	member sfMember
}

// sfParser reads one field value from field[at:].
type sfParser struct {
	field string
	at    int
}

// parseSFDictionary parses field as an RFC 9651 Dictionary (sections 4.2 and 4.2.2), failing on
// anything the RFC fails parsing on.
func parseSFDictionary(field string) ([]sfEntry, error) {
	p := &sfParser{field: field}
	p.skipSpaces()
	var entries []sfEntry
	for !p.done() {
		key, err := p.key()
		if err != nil {
			return nil, err
		}
		var member sfMember
		if p.peek() == '=' {
			p.at++
			if member, err = p.itemOrInnerList(); err != nil {
				return nil, fmt.Errorf("member %q: %w", key, err)
			}
		} else {
			member.item = sfBare{kind: sfBoolean, boolean: true}
			if member.parameters, err = p.parameters(); err != nil {
				return nil, fmt.Errorf("member %q: %w", key, err)
			}
		}
		entries = append(entries, sfEntry{key: key, member: member})
		p.skipWhitespace()
		if p.done() {
			return entries, nil
		}
		if p.peek() != ',' {
			return nil, fmt.Errorf("after member %q, %q where a comma or the end belongs", key, p.rest())
		}
		p.at++
		p.skipWhitespace()
		if p.done() {
			return nil, errors.New("a comma ends the dictionary")
		}
	}
	return entries, nil
}

func (p *sfParser) done() bool   { return p.at >= len(p.field) }
func (p *sfParser) rest() string { return p.field[p.at:] }

// peek is the byte at the parser's place, 0 at the end.
func (p *sfParser) peek() byte {
	if p.done() {
		return 0
	}
	return p.field[p.at]
}

func (p *sfParser) skipSpaces() {
	for p.peek() == ' ' {
		p.at++
	}
}

// skipWhitespace skips OWS, spaces and tabs, as a list or dictionary does between members.
func (p *sfParser) skipWhitespace() {
	for p.peek() == ' ' || p.peek() == '\t' {
		p.at++
	}
}

func sfLowerAlpha(c byte) bool { return c >= 'a' && c <= 'z' }
func sfAlpha(c byte) bool      { return sfLowerAlpha(c) || c >= 'A' && c <= 'Z' }
func sfDigit(c byte) bool      { return c >= '0' && c <= '9' }

// sfTokenChar is tchar (RFC 9110), and ':' and '/', the characters of a token past its first.
func sfTokenChar(c byte) bool {
	return sfAlpha(c) || sfDigit(c) || strings.IndexByte("!#$%&'*+-.^_`|~:/", c) >= 0
}

// key parses a key (section 4.2.3.3).
func (p *sfParser) key() (string, error) {
	start := p.at
	if c := p.peek(); !sfLowerAlpha(c) && c != '*' {
		return "", fmt.Errorf("%q where a key belongs", p.rest())
	}
	for c := p.peek(); sfLowerAlpha(c) || sfDigit(c) || strings.IndexByte("_-.*", c) >= 0; c = p.peek() {
		p.at++
	}
	return p.field[start:p.at], nil
}

// itemOrInnerList parses a member's value (section 4.2.1.1).
func (p *sfParser) itemOrInnerList() (sfMember, error) {
	if p.peek() == '(' {
		return p.innerList()
	}
	item, err := p.item()
	return sfMember{item: item.bare, parameters: item.parameters}, err
}

// innerList parses an Inner List (section 4.2.1.2).
func (p *sfParser) innerList() (sfMember, error) {
	p.at++
	member := sfMember{inner: true, items: []sfItem{}}
	for !p.done() {
		p.skipSpaces()
		if p.peek() == ')' {
			p.at++
			parameters, err := p.parameters()
			member.parameters = parameters
			return member, err
		}
		item, err := p.item()
		if err != nil {
			return member, err
		}
		member.items = append(member.items, item)
		if c := p.peek(); c != ' ' && c != ')' {
			return member, fmt.Errorf("%q where a space or the inner list's end belongs", p.rest())
		}
	}
	return member, errors.New("an inner list with no end")
}

// item parses an Item (section 4.2.3).
func (p *sfParser) item() (sfItem, error) {
	bare, err := p.bareItem()
	if err != nil {
		return sfItem{}, err
	}
	parameters, err := p.parameters()
	return sfItem{bare: bare, parameters: parameters}, err
}

// parameters parses Parameters (section 4.2.3.2).
func (p *sfParser) parameters() ([]sfParameter, error) {
	var parameters []sfParameter
	for p.peek() == ';' {
		p.at++
		p.skipSpaces()
		key, err := p.key()
		if err != nil {
			return nil, err
		}
		value := sfBare{kind: sfBoolean, boolean: true}
		if p.peek() == '=' {
			p.at++
			if value, err = p.bareItem(); err != nil {
				return nil, fmt.Errorf("parameter %q: %w", key, err)
			}
		}
		parameters = append(parameters, sfParameter{key: key, value: value})
	}
	return parameters, nil
}

// bareItem parses a Bare Item (section 4.2.3.1).
func (p *sfParser) bareItem() (sfBare, error) {
	switch c := p.peek(); {
	case c == '-' || sfDigit(c):
		return p.number()
	case c == '"':
		text, err := p.quoted()
		return sfBare{kind: sfString, text: text}, err
	case c == '*' || sfAlpha(c):
		start := p.at
		for p.at++; sfTokenChar(p.peek()); p.at++ {
		}
		return sfBare{kind: sfToken, text: p.field[start:p.at]}, nil
	case c == ':':
		return p.byteSequence()
	case c == '?':
		return p.boolean()
	case c == '@':
		p.at++
		date, err := p.number()
		if err == nil && date.kind != sfInteger {
			err = errors.New("a date that is no integer")
		}
		return sfBare{kind: sfDate, integer: date.integer}, err
	case c == '%':
		return p.displayString()
	}
	return sfBare{}, fmt.Errorf("%q where a bare item belongs", p.rest())
}

// number parses an Integer or a Decimal (section 4.2.4).
func (p *sfParser) number() (sfBare, error) {
	start := p.at
	if p.peek() == '-' {
		p.at++
	}
	if !sfDigit(p.peek()) {
		return sfBare{}, fmt.Errorf("%q where a number's digits belong", p.rest())
	}
	digits, point := 0, -1
	for ; sfDigit(p.peek()) || (p.peek() == '.' && point < 0); p.at++ {
		if p.peek() == '.' {
			if digits > 12 {
				return sfBare{}, errors.New("a decimal of more than 12 integer digits")
			}
			point = digits
			continue
		}
		digits++
		if point < 0 && digits > 15 {
			return sfBare{}, errors.New("an integer of more than 15 digits")
		}
	}
	text := p.field[start:p.at]
	if point < 0 {
		integer, err := strconv.ParseInt(text, 10, 64)
		return sfBare{kind: sfInteger, integer: integer}, err
	}
	if fraction := digits - point; fraction == 0 || fraction > 3 {
		return sfBare{}, fmt.Errorf("the decimal %q has %d fraction digits, want 1 to 3", text, fraction)
	}
	decimal, err := strconv.ParseFloat(text, 64)
	return sfBare{kind: sfDecimal, decimal: decimal}, err
}

// quoted parses a String (section 4.2.5): printable ASCII between double quotes, a backslash
// escaping only a double quote or a backslash.
func (p *sfParser) quoted() (string, error) {
	p.at++
	var text strings.Builder
	for !p.done() {
		c := p.field[p.at]
		p.at++
		switch {
		case c == '\\':
			if next := p.peek(); next != '"' && next != '\\' {
				return "", fmt.Errorf("a backslash before %q in a string", next)
			}
			text.WriteByte(p.field[p.at])
			p.at++
		case c == '"':
			return text.String(), nil
		case c < 0x20 || c > 0x7e:
			return "", fmt.Errorf("the byte %#x in a string", c)
		default:
			text.WriteByte(c)
		}
	}
	return "", errors.New("a string with no closing quote")
}

// byteSequence parses a Byte Sequence (section 4.2.7).
func (p *sfParser) byteSequence() (sfBare, error) {
	p.at++
	end := strings.IndexByte(p.rest(), ':')
	if end < 0 {
		return sfBare{}, errors.New("a byte sequence with no closing colon")
	}
	encoded := p.rest()[:end]
	p.at += end + 1
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return sfBare{kind: sfByteSequence, bytes: decoded}, err
}

// boolean parses a Boolean (section 4.2.8).
func (p *sfParser) boolean() (sfBare, error) {
	p.at++
	switch p.peek() {
	case '1', '0':
		value := p.peek() == '1'
		p.at++
		return sfBare{kind: sfBoolean, boolean: value}, nil
	}
	return sfBare{}, fmt.Errorf("%q where a boolean's 0 or 1 belongs", p.rest())
}

// displayString parses a Display String (section 4.2.10): %"…" holding printable ASCII but '%'
// and '"', and each other byte as '%' and two lower-case hex digits, the whole UTF-8.
func (p *sfParser) displayString() (sfBare, error) {
	p.at++
	if p.peek() != '"' {
		return sfBare{}, fmt.Errorf("%q where a display string's opening quote belongs", p.rest())
	}
	p.at++
	var decoded []byte
	for !p.done() {
		c := p.field[p.at]
		p.at++
		switch {
		case c == '"':
			if !utf8.Valid(decoded) {
				return sfBare{}, errors.New("a display string that is not UTF-8")
			}
			return sfBare{kind: sfDisplayString, text: string(decoded)}, nil
		case c == '%':
			if p.at+2 > len(p.field) || strings.Trim(p.field[p.at:p.at+2], "0123456789abcdef") != "" {
				return sfBare{}, fmt.Errorf("%q where a display string's two lower-case hex digits belong", p.rest())
			}
			octet, _ := strconv.ParseUint(p.field[p.at:p.at+2], 16, 8)
			decoded = append(decoded, byte(octet))
			p.at += 2
		case c < 0x20 || c > 0x7e:
			return sfBare{}, fmt.Errorf("the byte %#x in a display string", c)
		default:
			decoded = append(decoded, c)
		}
	}
	return sfBare{}, errors.New("a display string with no closing quote")
}

// asciiPrintable is whether text is printable ASCII alone, which an sf-string carries; any other
// text the header writes as a Display String.
func asciiPrintable(text string) bool {
	for index := range len(text) {
		if text[index] < 0x20 || text[index] > 0x7e {
			return false
		}
	}
	return true
}

// sfStringDifference says how bare fails to be the text value of a member of GET /api/v2/me's
// answer: an sf-string where value is printable ASCII, a Display String otherwise, holding value.
func sfStringDifference(bare sfBare, value string) string {
	want := sfString
	if !asciiPrintable(value) {
		want = sfDisplayString
	}
	if bare.kind != want || bare.text != value {
		return fmt.Sprintf("is the %s %q, want the %s %q", bare.kind, bare.text, want, value)
	}
	return ""
}

// callerHeaderDifference says how the Dispatch-Caller values of header fail to name the caller
// GET /api/v2/me answered as me, its JSON decoded, and "" where they name it. The field is one
// line holding an RFC 9651 Dictionary whose members are me's, each key once and with no
// parameter: a member whose JSON value is null or absent is left out, a string is an sf-string or,
// where it is not printable ASCII, a Display String, an array of strings an Inner List of them (()
// for an empty one), and a boolean a Boolean.
func callerHeaderDifference(values []string, me map[string]any) string {
	if len(values) != 1 {
		return fmt.Sprintf("the answer carries %d %s lines %q, want one", len(values), callerHeader, values)
	}
	entries, err := parseSFDictionary(values[0])
	if err != nil {
		return fmt.Sprintf("%s %q is no RFC 9651 Dictionary: %v", callerHeader, values[0], err)
	}
	var problems []string
	seen := map[string]bool{}
	for _, entry := range entries {
		if seen[entry.key] {
			problems = append(problems, fmt.Sprintf("names %q twice", entry.key))
			continue
		}
		seen[entry.key] = true
		if problem := callerMemberDifference(entry.member, me[entry.key]); problem != "" {
			problems = append(problems, fmt.Sprintf("member %q %s", entry.key, problem))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(me)) {
		if value := me[key]; value != nil && !seen[key] {
			problems = append(problems, fmt.Sprintf("leaves out %q, which GET /api/v2/me answers %v", key, value))
		}
	}
	if len(problems) == 0 {
		return ""
	}
	return fmt.Sprintf("%s %q %s", callerHeader, values[0], strings.Join(problems, "; "))
}

// callerMemberDifference says how member fails to be value, the JSON value GET /api/v2/me answers
// under the member's key, as callerHeaderDifference reads them.
func callerMemberDifference(member sfMember, value any) string {
	if len(member.parameters) > 0 {
		return fmt.Sprintf("carries %d parameters, want none", len(member.parameters))
	}
	switch value := value.(type) {
	case nil:
		return "is no member of GET /api/v2/me's answer, or one it answers null"
	case string:
		if member.inner {
			return fmt.Sprintf("is an inner list, want the text %q", value)
		}
		return sfStringDifference(member.item, value)
	case bool:
		if member.inner || member.item.kind != sfBoolean || member.item.boolean != value {
			return fmt.Sprintf("is not the boolean %t", value)
		}
		return ""
	case []any:
		if !member.inner || len(member.items) != len(value) {
			return fmt.Sprintf("is not an inner list of the %d items %v", len(value), value)
		}
		for index, want := range value {
			text, ok := want.(string)
			if !ok {
				return fmt.Sprintf("GET /api/v2/me answers the item %v, which is no text", want)
			}
			item := member.items[index]
			if len(item.parameters) > 0 {
				return fmt.Sprintf("item %d carries parameters", index)
			}
			if problem := sfStringDifference(item.bare, text); problem != "" {
				return fmt.Sprintf("item %d %s", index, problem)
			}
		}
		return ""
	}
	return fmt.Sprintf("GET /api/v2/me answers %v (%T), which this test writes no member for", value, value)
}

// builtServerOrigin is DISPATCH_SERVER_URL of the built server: the origin a broker token's proof
// names in its htu (proofOrigins), whatever loopback port the test reaches the process at.
const builtServerOrigin = "http://dispatch.test"

// builtCredential is one credential a request to the built server presents: present puts it on a
// request's header for method and path (a broker token with a fresh proof of the rig's key, signed
// for that target), and me is GET /api/v2/me's answer to it, its JSON decoded.
type builtCredential struct {
	name    string
	present func(t *testing.T, header http.Header, method, path string)
	me      map[string]any
}

// builtServer is the process under test with what reaches it: the secrets broker it asks about
// broker tokens, the key every broker token of the test is bound to, and the count of requests
// sent, which gives each its own User-Agent so its access-log line is found by it.
type builtServer struct {
	process *dispatchProcess
	broker  *ciphertokentest.StubBroker
	holder  *ciphertokentest.Caller
	sent    int
}

// builtAnswer is one answer of the built server, with the User-Agent its request carried.
type builtAnswer struct {
	httpAnswer
	userAgent string
}

// startBuiltServer builds this tree's envoy-dispatch (cmdtest.Build, through
// startDispatchProcessWith) and boots it on a database of its own, with a secrets broker of the
// test's for its broker tokens (DISPATCH_AGENT_SECRETS_URL), and waits for it to serve.
func startBuiltServer(t *testing.T) *builtServer {
	t.Helper()
	database := storetest.Open(t)
	server := &builtServer{broker: ciphertokentest.NewStubBroker(t), holder: ciphertokentest.NewCaller(t)}
	server.process = startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{Env: map[string]string{
		"DISPATCH_SERVER_URL":                       builtServerOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                server.broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "account-token", "lists-built-account-token\n"),
	}})
	server.process.waitHealthy(t)
	return server
}

// read sends GET path as credential presents it, under a User-Agent of its own, and answers what
// the process answered.
func (s *builtServer) read(t *testing.T, credential builtCredential, path string) builtAnswer {
	t.Helper()
	s.sent++
	userAgent := "lists-built/" + strconv.Itoa(s.sent)
	header := http.Header{"User-Agent": {userAgent}}
	credential.present(t, header, http.MethodGet, path)
	return builtAnswer{httpAnswer: s.process.send(t, http.MethodGet, path, "", header), userAgent: userAgent}
}

// withMe is credential with me, GET /api/v2/me's answer to it, decoded.
func (s *builtServer) withMe(t *testing.T, credential builtCredential) builtCredential {
	t.Helper()
	answer := s.read(t, credential, "/api/v2/me")
	if answer.status != http.StatusOK {
		t.Fatalf("GET /api/v2/me with %s answered %s, want 200", credential.name, answer)
	}
	if err := json.Unmarshal(answer.body, &credential.me); err != nil || credential.me == nil {
		t.Fatalf("GET /api/v2/me with %s answered %s, which is no JSON object (%v)", credential.name, answer.body, err)
	}
	return credential
}

// bearerCredential is a credential of token under the Bearer scheme.
func bearerCredential(name, token string) builtCredential {
	return builtCredential{name: name, present: func(_ *testing.T, header http.Header, _, _ string) {
		header.Set("Authorization", "Bearer "+token)
	}}
}

// brokerCredential is a credential of token, which the test's broker answers as answer, under the
// DPoP scheme with a fresh proof of the holder's key for each request it is put on, signed for
// builtServerOrigin and the request's path.
func (s *builtServer) brokerCredential(name, token string, answer ciphertoken.Introspection) builtCredential {
	s.broker.Says(token, answer)
	return builtCredential{name: name, present: func(t *testing.T, header http.Header, method, path string) {
		t.Helper()
		target, _, _ := strings.Cut(path, "?")
		signed := s.holder.Signed(t, method, builtServerOrigin+target, token)
		header.Set("Authorization", signed.Header.Get("Authorization"))
		header.Set("DPoP", signed.Header.Get("DPoP"))
	}}
}

// personalToken mints login's personal token holding person (POST /api/v1/me/agent-tokens, sent
// as login through the header identity every process of this package trusts) and answers its
// plaintext. The v1 comparison (lists_v1_compare_test.go) mints its people's tokens with it too.
func (p *dispatchProcess) personalToken(t *testing.T, login string) string {
	t.Helper()
	answer := p.send(t, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"lists-built","scopes":["person"]}`, asUser(login))
	var minted struct {
		Token string `json:"token"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &minted) != nil || minted.Token == "" {
		t.Fatalf("mint %s's personal token: %s, want 201 with the token", login, answer)
	}
	return minted.Token
}

// statements is the count of statements answer's request sent, as its access-log line counts
// them (db_calls), and the line, waiting for it, since the process writes it once the handler has
// returned.
func (s *builtServer) statements(t *testing.T, answer builtAnswer) (int, string) {
	t.Helper()
	marks := []string{`msg="` + accesslog.Message + `"`, " user_agent=" + answer.userAgent + " "}
	line := testwait.Until(t, "the access-log line of the request "+answer.userAgent, func() (withOutput[string], bool) {
		if lines := s.process.logLines(marks...); len(lines) > 0 {
			return readWith(lines[0], s.process.Output), true
		}
		return readWith("no line holds "+strings.Join(marks, " and "), s.process.Output), false
	}).read
	line = strings.TrimSpace(line)
	_, after, _ := strings.Cut(line, " db_calls=")
	value, _, _ := strings.Cut(after, " ")
	statements, err := strconv.Atoi(value)
	if err != nil {
		t.Fatalf("the access-log line %q counts no statements: %v", line, err)
	}
	return statements, line
}

// requireCallersApart fails the test where GET /api/v2/me answers two of credentials alike: a
// header naming the other one's caller would then pass for this one's.
func requireCallersApart(t *testing.T, credentials ...builtCredential) {
	t.Helper()
	for index, one := range credentials {
		for _, other := range credentials[index+1:] {
			if reflect.DeepEqual(one.me, other.me) {
				t.Fatalf("GET /api/v2/me answers %s and %s alike, %v: their headers could not be told apart", one.name, other.name, one.me)
			}
		}
	}
}

// TestEachAnswerNamesItsCallerOnABuiltServer holds c-identity (dispatch://INFRA-7293, R2) on the
// server this tree builds. The read the command lines make first, GET /api/v1/issues/{key}, is
// sent once with each of three credentials - a person's personal token, the deployment's shared
// token and a broker token with a cut - and each answer's Dispatch-Caller, an RFC 9651
// Dictionary, holds GET /api/v2/me's members for the same credential, member by member
// (callerHeaderDifference): the caller's identity and, for the token with a cut, its effective
// cut. The three name three different callers, so a header naming another's fails.
//
// Then one issue's comment list is read twice with no change between, first with alice's
// personal token and then with bob's. The second is answered from the answer the server kept
// (api/list_answers.go), which this test reads off the process itself: the two access-log lines'
// db_calls, since the kept answer is written once the list's validator is read and reads no
// comment, so the second read sends fewer statements than the first, which built the list. The
// base build exposes no count of kept answers, so the line is the fact read. Each answer names
// its own reader, and the second does not name alice: a header kept with the list's bytes would.
func TestEachAnswerNamesItsCallerOnABuiltServer(t *testing.T) {
	t.Parallel()
	server := startBuiltServer(t)
	const project = "CALL"
	server.process.createProject(t, project, "The caller header")
	issue, _ := server.process.createIssueIn(t, project, "The issue each credential reads", "# Spec\n\nThe read a command line makes first.\n")
	// The comments make the list longer than a kilobyte (api's compressibleMinimum), so it goes out
	// compressed to a client that takes gzip, as Go's does, and is kept: a shorter list goes out
	// plain to such a client and is kept under no key (writeListAnswer).
	for _, ordinal := range []string{"first", "second", "third"} {
		body := "The " + ordinal + " comment. " + strings.Repeat("It says what the issue's readers keep reading again. ", 8)
		server.process.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", fmt.Sprintf(`{"body":%q}`, body), http.StatusCreated)
	}
	// The cut stands after the issue and its comments were written, so the issue read at it
	// answers the issue rather than 404, and before every read below. The token is the machine
	// login's read token with a cut, as the broker's own test holds its answer to the golden file.
	cut := time.Now().UTC().Truncate(time.Microsecond)
	cutAnswer := ciphertokentest.NarrowedAnswers(t, server.holder.JKT(), "ses_lists_built", time.Now().Add(time.Hour).Unix())["machine-login-with-a-cut"]
	if cutAnswer.AsOf == "" {
		t.Fatal("the golden machine-login-with-a-cut answer names no cut")
	}
	cutAnswer.AsOf = cut.Format(time.RFC3339Nano)

	alice := server.withMe(t, bearerCredential("alice's personal token", server.process.personalToken(t, dispatchTestLogin)))
	credentials := []builtCredential{
		alice,
		server.withMe(t, bearerCredential("the shared token", dispatchTestAgentToken)),
		server.withMe(t, server.brokerCredential("a broker token with a cut", "lists-built-cut-token", cutAnswer)),
	}
	if credentials[2].me["cut"] == nil {
		t.Fatalf("GET /api/v2/me with %s answered %v, which names no cut: the header's cut would be held to nothing", credentials[2].name, credentials[2].me)
	}
	requireCallersApart(t, credentials...)
	for _, credential := range credentials {
		answer := server.read(t, credential, "/api/v1/issues/"+issue)
		if answer.status != http.StatusOK {
			t.Errorf("GET /api/v1/issues/%s with %s answered %s, want 200", issue, credential.name, answer)
		}
		if problem := callerHeaderDifference(answer.header.Values(callerHeader), credential.me); problem != "" {
			t.Errorf("GET /api/v1/issues/%s with %s: %s", issue, credential.name, problem)
		}
	}

	bob := server.withMe(t, bearerCredential("bob's personal token", server.process.personalToken(t, "bob")))
	readers := []builtCredential{alice, bob}
	requireCallersApart(t, readers...)
	path := "/api/v1/issues/" + issue + "/comments"
	first := server.read(t, alice, path)
	second := server.read(t, bob, path)
	for index, answer := range []builtAnswer{first, second} {
		if answer.status != http.StatusOK {
			t.Fatalf("GET %s with %s answered %s, want 200", path, readers[index].name, answer)
		}
	}
	if string(first.body) != string(second.body) || first.header.Get("ETag") == "" || first.header.Get("ETag") != second.header.Get("ETag") {
		t.Fatalf("the two reads of one list with no change between answered %s under %q and %s under %q, want one answer under one ETag",
			first.body, first.header.Get("ETag"), second.body, second.header.Get("ETag"))
	}
	built, builtLine := server.statements(t, first)
	kept, keptLine := server.statements(t, second)
	t.Logf("GET %s sent %d statements with %s, which built the list, and %d with %s; their access-log lines:\n%s\n%s",
		path, built, alice.name, kept, bob.name, builtLine, keptLine)
	if kept >= built {
		t.Fatalf("the second read sent %d statements and the first, which built the list, %d: the second was not answered from the kept answer", kept, built)
	}
	for index, answer := range []builtAnswer{first, second} {
		if problem := callerHeaderDifference(answer.header.Values(callerHeader), readers[index].me); problem != "" {
			t.Errorf("the read of the comment list with %s (sending %d statements): %s", readers[index].name, []int{built, kept}[index], problem)
		}
	}
	if callerHeaderDifference(second.header.Values(callerHeader), alice.me) == "" {
		t.Errorf("the kept answer to %s names %s, who read the list first: the header was kept with the list", bob.name, alice.name)
	}
}
