// Package dispatchhttp is the Dispatch read client of the agent-host hooks: the same requests, deadlines,
// retries and failure texts as the plugins' DispatchClient, for the reads a hook makes.
package dispatchhttp

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

// Credential gives the headers that authorise one request.
type Credential interface {
	Headers(ctx context.Context, method, url, session string) (http.Header, error)
}

// StaleCredential is a credential that can drop a token Dispatch called no longer active, so that the
// next Headers call gets a new one.
type StaleCredential interface {
	Credential
	Stale()
}

// SecretCredential is a credential that names the secret it sends, so that the client's failure texts
// redact it.
type SecretCredential interface {
	Credential
	Secret() string
}

// Options bound and name a client's reads. Stderr takes what Bun's fetch writes to the process's
// stderr itself, such as a decompression error; os.Stderr when nil.
type Options struct {
	Deadline     time.Duration
	UserAgent    string
	RetryNoRoute bool
	Held         *hookkit.Held
	Stderr       io.Writer
}

// DefaultUserAgent is the User-Agent of a client whose options name none.
const DefaultUserAgent = "dispatch-client/0.1.0"

const (
	defaultDeadline    = 60 * time.Second
	dispatchURLSetting = "the configured Dispatch URL"
	waitOutRetries     = 2
	waitOutDefaultMs   = 1000
	waitOutJitterMs    = 250
	waitOutReserveMs   = 1000
)

var noRouteDelaysMs = []float64{1000, 2000, 4000}

// Client reads one Dispatch.
type Client struct {
	base       string
	credential Credential
	options    Options
	userAgent  string
	deadlineAt time.Time
	sent       sentTokens
	http       *http.Client
}

// New is a client of the Dispatch at baseURL. Its deadline, options.Deadline (60 s when zero), counts
// from now and bounds every call, retries included.
func New(baseURL string, credential Credential, options Options) *Client {
	base := hookkit.WithoutTrailingSlashes(baseURL)
	HoldURLUserinfo(base, options.Held)
	deadline := options.Deadline
	if deadline == 0 {
		deadline = defaultDeadline
	}
	userAgent := options.UserAgent
	if userAgent == "" {
		userAgent = DefaultUserAgent
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	return &Client{
		base:       base,
		credential: credential,
		options:    options,
		userAgent:  userAgent,
		deadlineAt: time.Now().Add(deadline),
		http: &http.Client{
			Transport: hookkit.FetchTransport{Base: transport, Stderr: options.Stderr},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Answer is one read's body as JSON.parse gives it (hookkit.DecodeJS values), with the cut Dispatch
// named: AsOf from Dispatch-As-Of, and Absent from Dispatch-As-Of-Absent when AsOf is set.
type Answer struct {
	Value  any
	AsOf   *string
	Absent []string
}

// AnswersQuery is the query of a session answers read, sent in this field order. A zero MaxChars and
// a false flag are left out of the query.
type AnswersQuery struct {
	Since            *string
	MaxChars         int
	CommandOutcomes  bool
	TargetedComments bool
}

// OpenAsks reads GET /api/v1/asks/open?author_session=<session>.
func (c *Client) OpenAsks(ctx context.Context, session string) (Answer, error) {
	return c.read(ctx, []string{"api", "v1", "asks", "open"}, [][2]string{{"author_session", session}})
}

// SessionAnswers reads GET /api/v1/agents/<session>/answers with q.
func (c *Client) SessionAnswers(ctx context.Context, session string, q AnswersQuery) (Answer, error) {
	var query [][2]string
	if q.Since != nil {
		query = append(query, [2]string{"since", *q.Since})
	}
	if q.MaxChars != 0 {
		query = append(query, [2]string{"max_chars", strconv.Itoa(q.MaxChars)})
	}
	if q.CommandOutcomes {
		query = append(query, [2]string{"command_outcomes", "true"})
	}
	if q.TargetedComments {
		query = append(query, [2]string{"targeted_comments", "true"})
	}
	return c.read(ctx, []string{"api", "v1", "agents", session, "answers"}, query)
}

func (c *Client) token() string {
	if secret, ok := c.credential.(SecretCredential); ok {
		return secret.Secret()
	}
	return ""
}

func (c *Client) tokens() []string { return c.sent.with(c.token()) }

func (c *Client) read(ctx context.Context, path []string, query [][2]string) (Answer, error) {
	url, err := c.url(path, query)
	if err != nil {
		return Answer{}, err
	}
	ctx, cancel := context.WithDeadline(ctx, c.deadlineAt)
	defer cancel()
	repeat := &readRepeat{}
	attempt := func() (Answer, error) {
		answer, err := c.send(ctx, url, repeat)
		if err != nil {
			return Answer{}, err
		}
		value, err := c.payload("GET", url, answer)
		if err != nil {
			return Answer{}, err
		}
		read := Answer{Value: value}
		if cut, ok := headerGet(answer.header, "Dispatch-As-Of"); ok {
			read.AsOf = &cut
			absent, _ := headerGet(answer.header, "Dispatch-As-Of-Absent")
			read.Absent = parseAsOfAbsent(absent)
		}
		return read, nil
	}
	if !c.options.RetryNoRoute {
		return attempt()
	}
	for _, delay := range noRouteDelaysMs {
		read, err := attempt()
		if err == nil || !isNoRoute(err) {
			return read, err
		}
		jittered := delay * (1 - 0.25 + rand.Float64()*2*0.25)
		if err := pause(ctx, jittered); err != nil {
			return Answer{}, ErrTimedOut
		}
	}
	read, err := attempt()
	if err == nil || !isNoRoute(err) {
		return read, err
	}
	return Answer{}, noRouteError()
}

func parseAsOfAbsent(header string) []string {
	var out []string
	for _, pointer := range strings.Split(header, ",") {
		if pointer = hookkit.TrimJS(pointer); pointer != "" {
			out = append(out, pointer)
		}
	}
	return out
}

func pause(ctx context.Context, ms float64) error {
	timer := time.NewTimer(time.Duration(ms * float64(time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

const goSpaceClass = `\t\n\v\f\r \x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

var pathNamesNothing = regexp.MustCompile(`^[` + goSpaceClass + `]*[./]*[` + goSpaceClass + `]*$`)

func (c *Client) url(path []string, query [][2]string) (string, error) {
	for _, segment := range path {
		if pathNamesNothing.MatchString(segment) {
			return "", emptyPathError(path)
		}
	}
	base, err := hookkit.ParseURL(c.base+"/", nil)
	if err != nil {
		return "", err
	}
	encoded := make([]string, len(path))
	for i, segment := range path {
		encoded[i] = hookkit.EncodeURIComponent(segment)
	}
	url, err := hookkit.ParseURL(strings.Join(encoded, "/"), base)
	if err != nil {
		return "", err
	}
	if len(query) > 0 {
		url.SetSearchParams(query)
	}
	return url.Href(), nil
}

func emptyPathError(path []string) error {
	shown := make([]string, len(path))
	for i, segment := range path {
		switch {
		case segment == "":
			shown[i] = "{empty}"
		case pathNamesNothing.MatchString(segment):
			shown[i] = "{" + hookkit.QuoteJS(segment) + "}"
		default:
			shown[i] = segment
		}
	}
	return errors.New("/" + strings.Join(shown, "/") + " holds a value that names nothing where the call names what it is about (empty, only white space, or only dots and slashes, which name no step of a path), so nothing was sent: a variable that gives it may be empty or unset")
}

type readRepeat struct{ spent bool }

type wholeAnswer struct {
	status     int
	statusText string
	header     http.Header
	body       []byte
}

func (a *wholeAnswer) ok() bool { return a.status >= 200 && a.status <= 299 }

func (c *Client) send(ctx context.Context, url string, repeat *readRepeat) (*wholeAnswer, error) {
	toldStale := false
	for attempt := 1; ; attempt++ {
		answer, err := c.readAnswer(ctx, url, repeat)
		if err != nil {
			return nil, err
		}
		if stale, ok := c.credential.(StaleCredential); ok && !toldStale && tokenNotLive(answer) {
			toldStale = true
			stale.Stale()
			if answer, err = c.readAnswer(ctx, url, repeat); err != nil {
				return nil, err
			}
		}
		refusal, err := c.refusalToWaitOut("GET", answer)
		if err != nil {
			return nil, err
		}
		if refusal == nil {
			return answer, nil
		}
		asked := retryAfterMs(answer.header, time.Now())
		waitMs := asked
		if waitMs == 0 {
			waitMs = waitOutDefaultMs
		}
		seconds := hookkit.FormatJSNumber(math.Ceil(waitMs / 1000))
		wait := waitMs + rand.Float64()*waitOutJitterMs
		attempts := "1 attempt"
		if attempt != 1 {
			attempts = strconv.Itoa(attempt) + " attempts"
		}
		refused := refusal.error + "; Dispatch refused " + attempts + " with " + strconv.Itoa(answer.status) + " " + refusal.codeText()
		if attempt > waitOutRetries {
			if asked > 0 {
				return nil, refusalError(answer, refusal, refused+", waiting out its Retry-After between them, so wait "+seconds+" s (Retry-After) and try again")
			}
			return nil, refusalError(answer, refusal, refused+", waiting between them, and the last asked for no wait the client could use, so wait "+seconds+" s and try again")
		}
		pastDeadline := refused + ", and waiting " + seconds + " s, as it asked for no wait the client could use, would pass the client's deadline, so wait " + seconds + " s and try again"
		if asked > 0 {
			pastDeadline = refused + ", and waiting the " + seconds + " s it asks for (Retry-After) would pass the client's deadline, so wait " + seconds + " s and try again"
		}
		if time.Now().Add(time.Duration((wait + waitOutReserveMs) * float64(time.Millisecond))).After(c.deadlineAt.Add(-time.Nanosecond)) {
			return nil, refusalError(answer, refusal, pastDeadline)
		}
		if err := pause(ctx, wait); err != nil {
			return nil, refusalError(answer, refusal, pastDeadline)
		}
	}
}

func (c *Client) readAnswer(ctx context.Context, url string, repeat *readRepeat) (*wholeAnswer, error) {
	answer, sent, err := c.askOnce(ctx, url)
	if err == nil {
		return answer, nil
	}
	if sent && ctx.Err() == nil && connectionBroke(err) && !repeat.spent {
		repeat.spent = true
		answer, _, err = c.askOnce(ctx, url)
	}
	return answer, err
}

func connectionBroke(err error) bool {
	var unreachable *UnreachableError
	if errors.As(err, &unreachable) {
		return !unreachable.ReachedNothing
	}
	var broken *brokenBodyError
	return errors.As(err, &broken)
}

func (c *Client) credentialContext(ctx context.Context) (context.Context, context.CancelFunc) {
	leftMs := math.Max(1, float64(time.Until(c.deadlineAt))/float64(time.Millisecond))
	reserveMs := math.Min(1000, leftMs/2)
	bound := time.Duration(math.Ceil(leftMs-reserveMs)) * time.Millisecond
	return context.WithTimeout(ctx, bound)
}

func (c *Client) askOnce(ctx context.Context, url string) (*wholeAnswer, bool, error) {
	credentialCtx, cancel := c.credentialContext(ctx)
	presented, err := c.credential.Headers(credentialCtx, "GET", url, "")
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, ErrTimedOut
		}
		return nil, false, err
	}
	c.sent.note(presented)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, err
	}
	request.Header.Set("Accept", "application/json")
	for name, values := range presented {
		if strings.EqualFold(name, "user-agent") {
			continue
		}
		request.Header.Del(name)
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	request.Header.Set("User-Agent", c.userAgent)
	response, err := c.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, true, ErrTimedOut
		}
		return nil, true, c.unreachable(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, true, ErrTimedOut
		}
		var decode *hookkit.FetchDecodeError
		if errors.As(err, &decode) {
			return nil, true, &brokenBodyError{decode.Error()}
		}
		return nil, true, &brokenBodyError{connectionClosedText}
	}
	_, reason, _ := strings.Cut(response.Status, " ")
	return &wholeAnswer{status: response.StatusCode, statusText: reason, header: response.Header, body: body}, true, nil
}

func (c *Client) unreachable(err error) error {
	class, reachedNothing := fetchFailureClass(err)
	return &UnreachableError{
		Message:        "Dispatch at " + hookkit.URLForText(c.base, dispatchURLSetting) + " is unreachable: " + class + ". If the Dispatch URL changed, restart this agent process so it picks up the new configuration.",
		ReachedNothing: reachedNothing,
		Failure:        class,
	}
}

type refusal struct {
	code    *string
	error   string
	hint    string
	hasHint bool
}

func (r *refusal) codeText() string {
	if r.code == nil {
		return "undefined"
	}
	return *r.code
}

func refusalIn(value any, parsed bool) *refusal {
	if !parsed {
		return nil
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil
	}
	message, _ := object.Get("error")
	text, ok := message.(string)
	if !ok {
		return nil
	}
	out := &refusal{error: text}
	if code, ok := object.Get("code"); ok {
		if s, ok := code.(string); ok {
			out.code = &s
		}
	}
	if hint, ok := object.Get("hint"); ok {
		if s, ok := hint.(string); ok {
			out.hint, out.hasHint = s, true
		}
	}
	return out
}

func refusalError(answer *wholeAnswer, r *refusal, message string) *ServiceError {
	code := "HTTP_" + strconv.Itoa(answer.status)
	if r.code != nil {
		code = *r.code
	}
	return &ServiceError{Code: code, Status: answer.status, Message: message, Hint: r.hint, RetryAfterMs: retryAfterMs(answer.header, time.Now())}
}

func waitsOut(method string, status int, code *string) bool {
	if code == nil {
		return false
	}
	if status == 429 {
		return *code == "OVERLOADED" || *code == "EDIT_QUEUE_FULL"
	}
	return status == 503 && method == "GET" && (*code == "DATABASE_BUSY" || *code == "REQUEST_TIMEOUT")
}

func (c *Client) refusalToWaitOut(method string, answer *wholeAnswer) (*refusal, error) {
	if (answer.status != 429 && answer.status != 503) || !isJSON(answer.header) {
		return nil, nil
	}
	value, parsed, err := parsedJSON(answer, decodeText(answer.body), c.tokens())
	if err != nil {
		return nil, err
	}
	r := refusalIn(value, parsed)
	if r != nil && waitsOut(method, answer.status, r.code) {
		return r, nil
	}
	return nil, nil
}

func tokenNotLive(answer *wholeAnswer) bool {
	if answer.status != 401 || !isJSON(answer.header) {
		return false
	}
	value, parsed, err := parsedJSON(answer, decodeText(answer.body), nil)
	if err != nil || !parsed {
		return false
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return false
	}
	code, _ := object.Get("code")
	return code == "BROKER_TOKEN_NOT_ACTIVE"
}

func headerGet(header http.Header, name string) (string, bool) {
	values := header.Values(name)
	if len(values) == 0 {
		return "", false
	}
	return strings.Join(values, ", "), true
}

func isJSON(header http.Header) bool {
	value, _ := headerGet(header, "Content-Type")
	mediaType, _, _ := strings.Cut(value, ";")
	mediaType = strings.ToLower(hookkit.TrimJS(mediaType))
	return mediaType == "application/json" || (len(mediaType) > len("+json") && strings.HasSuffix(mediaType, "+json"))
}

func isAttachment(header http.Header) bool {
	value, _ := headerGet(header, "Content-Disposition")
	kind, _, _ := strings.Cut(value, ";")
	return strings.ToLower(hookkit.TrimJS(kind)) == "attachment"
}

// DuplicateJSONKeyError is DuplicateJsonKeyError: an answer whose JSON repeats a key in one object.
type DuplicateJSONKeyError struct{ Message string }

func (e *DuplicateJSONKeyError) Error() string { return e.Message }

func parsedJSON(answer *wholeAnswer, text string, tokens []string) (any, bool, error) {
	if text == "" || !isJSON(answer.header) {
		return nil, false, nil
	}
	value, err := hookkit.DecodeJS([]byte(text))
	if err != nil {
		return nil, false, nil
	}
	if key, ok := firstDuplicateJSONKey(text); ok {
		shown := excerpt(strings.ReplaceAll(hookkit.QuoteJS(key), "<", `\u003c`), tokens)
		return nil, false, &DuplicateJSONKeyError{"Dispatch answered HTTP " + strconv.Itoa(answer.status) + " with duplicate JSON key " + shown + "."}
	}
	return value, true, nil
}

func firstDuplicateJSONKey(text string) (string, bool) {
	var objects []map[string]bool
	for at := 0; at < len(text); at++ {
		switch text[at] {
		case '{':
			objects = append(objects, map[string]bool{})
		case '}':
			if len(objects) > 0 {
				objects = objects[:len(objects)-1]
			}
		case '"':
			start := at
			at++
			for at < len(text) && text[at] != '"' {
				if text[at] == '\\' {
					at += 2
				} else {
					at++
				}
			}
			if len(objects) == 0 || !followedByColon(text, at+1) {
				continue
			}
			end := min(at+1, len(text))
			decoded, err := hookkit.DecodeJS([]byte(text[start:end]))
			key, ok := decoded.(string)
			if err != nil || !ok {
				continue
			}
			keys := objects[len(objects)-1]
			if keys[key] {
				return key, true
			}
			keys[key] = true
		}
	}
	return "", false
}

func followedByColon(text string, at int) bool {
	for ; at < len(text); at++ {
		switch text[at] {
		case ' ', '\t', '\r', '\n':
			continue
		case ':':
			return true
		default:
			return false
		}
	}
	return false
}

var nullBodyStatuses = map[int]bool{101: true, 204: true, 205: true, 304: true}

func (c *Client) payload(method, url string, answer *wholeAnswer) (any, error) {
	shown := func() string { return method + " " + hookkit.RequestForText(c.base, url, dispatchURLSetting) }
	if answer.ok() && isAttachment(answer.header) {
		return nil, errors.New(shown() + " answered " + strconv.Itoa(answer.status) + " with a stored file's bytes (Content-Disposition: attachment), not Dispatch's JSON, so none of it is read as the answer.")
	}
	text := decodeText(answer.body)
	value, parsed, err := parsedJSON(answer, text, c.tokens())
	if err != nil {
		return nil, err
	}
	var payload any = text
	if parsed {
		payload = value
	}
	if !answer.ok() {
		if r := refusalIn(value, parsed); r != nil {
			if answer.status == 409 && r.code != nil && *r.code == "KEY_COMMITTED" {
				return nil, landedError("KEY_COMMITTED", shown())
			}
			return nil, refusalError(answer, r, r.error)
		}
		return nil, c.gatewayError(method, url, answer, text, "Dispatch's error JSON")
	}
	if !parsed && !nullBodyStatuses[answer.status] {
		return nil, c.gatewayError(method, url, answer, text, "JSON")
	}
	replayed, _ := headerGet(answer.header, "Idempotency-Replayed")
	if hookkit.TrimJS(replayed) == "?1" && parsed {
		if object, ok := value.(hookkit.Object); ok {
			if code, _ := object.Get("code"); code == "ANSWER_NOT_KEPT" {
				return nil, landedError("ANSWER_NOT_KEPT", shown())
			}
		}
	}
	return payload, nil
}

func landedError(code, request string) error {
	lost := "its answer was lost on the way back"
	if code == "ANSWER_NOT_KEPT" {
		lost = "Dispatch gives no copy of its answer, which was too large to keep or holds a comment or a message that was deleted, or a document version name a delete replaced"
	}
	return errors.New(request + " was made, but " + lost + " (" + code + "), so this command cannot print what it made: read it back with `dispatch read`, or with the matching list for something it created.")
}

func outage(status int) bool { return status >= 500 || status == 408 || status == 429 }

func (c *Client) gatewayError(method, url string, answer *wholeAnswer, text, notWhat string) *ServiceError {
	tokens := c.tokens()
	body := bodyForText(text, tokens, notWhat)
	reason := ""
	if phrase := excerpt(answer.statusText, tokens); phrase != "" {
		reason = " " + phrase
	}
	redirected := ""
	location, hasLocation := headerGet(answer.header, "Location")
	if target, ok := redirectOrigin(answer.status, location, hasLocation, url, tokens); ok {
		redirected = " (a redirect to " + target + ", which this client does not follow)"
	}
	advice := "a retry gets the same answer until the Dispatch URL, or whatever answers in its place, is fixed"
	if outage(answer.status) || answer.ok() {
		advice = "a retry may succeed"
	}
	request := method + " " + hookkit.RequestForText(c.base, url, dispatchURLSetting)
	message := request + " answered " + strconv.Itoa(answer.status) + reason + redirected + " with " + body + ", which looks like a proxy or gateway page rather than Dispatch's own answer, so " + advice + "."
	return &ServiceError{Code: "HTTP_" + strconv.Itoa(answer.status), Status: answer.status, Message: message, Gateway: true}
}

var retryAfterDigits = regexp.MustCompile(`^[0-9]+$`)

func retryAfterMs(header http.Header, now time.Time) float64 {
	value, _ := headerGet(header, "Retry-After")
	value = hookkit.TrimJS(value)
	if retryAfterDigits.MatchString(value) {
		seconds, _ := strconv.ParseFloat(value, 64)
		return seconds * 1000
	}
	at, ok := parseJSDate(value)
	if !ok {
		return 0
	}
	return math.Max(0, float64(at.Sub(now))/float64(time.Millisecond))
}

var jsDateLayouts = []string{
	time.RFC1123,
	time.RFC1123Z,
	time.RFC850,
	time.ANSIC,
	"Mon, 2 Jan 2006 15:04:05 MST",
	"2006-01-02T15:04:05.000Z07:00",
	time.RFC3339Nano,
	time.RFC3339,
}

func parseJSDate(value string) (time.Time, bool) {
	for _, layout := range jsDateLayouts {
		if at, err := time.Parse(layout, value); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// HoldURLUserinfo is holdUrlUserinfo(url): the user name and password of url, decoded and not, their
// pair and its base64 are held secrets.
func HoldURLUserinfo(url string, held *hookkit.Held) {
	if held == nil {
		return
	}
	parsed, err := hookkit.ParseURL(url, nil)
	if err != nil || (parsed.Username() == "" && parsed.Password() == "") {
		return
	}
	user := decodeURIComponentOr(parsed.Username())
	password := decodeURIComponentOr(parsed.Password())
	for _, value := range []string{parsed.Username(), parsed.Password(), user, password} {
		held.Hold(value)
	}
	pair := user + ":" + password
	held.Hold(pair)
	held.Hold(base64.StdEncoding.EncodeToString([]byte(pair)))
}
