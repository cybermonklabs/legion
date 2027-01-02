package dispatchclient

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/tools"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Options configures one command's client and its route index. BaseURL and Doer name the
// Dispatch server and its credentialled transport. UserAgent is the command's product, version,
// and path. Deadline defaults to 60 seconds, limited further by the caller's context. Cache
// optionally persists OpenAPI documents. Index lets the frame share its route checks with Send.
// RefreshDoer supplies a new credential after Raw gets a definitive broker-token refusal.
type Options struct {
	BaseURL     string
	Doer        Doer
	Clock       Clock
	UserAgent   string
	Deadline    time.Duration
	Cache       string
	Index       Index
	RefreshDoer func(context.Context) (Doer, error)
}

// New constructs a Dispatch client for one command invocation. It reads no credentials or
// OpenAPI documents until a call needs them.
func New(opts Options) Client {
	opts = opts.defaults()
	reader, ok := opts.Index.(*routeIndex)
	if !ok {
		reader = newRouteIndex(opts)
	}
	if opts.Index == nil {
		opts.Index = reader
	}
	return &client{opts: opts, documents: reader}
}

type client struct {
	opts      Options
	documents *routeIndex
	mode      Mode
	modeMu    sync.Mutex
}

func (c *client) Mode(ctx context.Context) (Mode, error) {
	c.modeMu.Lock()
	defer c.modeMu.Unlock()
	if c.mode != "" {
		return c.mode, nil
	}
	fresh := c.documents.served(tools.Public)
	if fresh == nil {
		ctx, cancel := c.opts.callContext(ctx)
		defer cancel()
		var err error
		if fresh, err = c.documents.refresh(ctx, tools.Public, c.documents.load(tools.Public)); err != nil {
			return "", err
		}
	}
	c.mode = Keyed
	if fresh.doc.invocations {
		c.mode = Invocations
	}
	return c.mode, nil
}

func (c *client) Send(ctx context.Context, input Request, answer any) (Answer, error) {
	ctx, cancel := c.opts.callContext(ctx)
	defer cancel()
	path, err := expandPath(input.Route.Path, input.Path)
	if err != nil {
		return Answer{}, err
	}
	body, err := encodeBody(input.Body)
	if err != nil {
		return Answer{}, err
	}
	if query := input.Query.Encode(); query != "" {
		path += "?" + query
	}
	method := strings.ToUpper(input.Route.Method)
	req, err := c.opts.request(ctx, method, path, body.data)
	if err != nil {
		return Answer{}, err
	}
	if input.Route.Document != tools.Unlisted {
		if err := c.opts.Index.Check(ctx, input.Route, queryKeys(input.Query), body.members); err != nil {
			return Answer{}, err
		}
	}
	if body.contentType != "" {
		req.Header.Set("Content-Type", body.contentType)
	}
	if !input.Keyless && !isRead(method) && input.Key != "" {
		key := input.Key
		if len(key) < 2 || key[0] != '"' || key[len(key)-1] != '"' {
			key = strconv.Quote(key)
		}
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	if !input.Keyless && input.Invocation != nil {
		req.Header.Set(contracts.DispatchInvocationIDHeader, input.Invocation.ID)
		req.Header.Set(contracts.DispatchInvocationDigestHeader, input.Invocation.Digest)
	}
	if input.Recipients && !isRead(method) {
		req.Header.Set("Prefer", dispatchwire.RecipientPreference)
	}
	result, err := c.exchange(req, c.opts.Doer, &retryOptions{tokenNotChecked: input.RetryTokenNotChecked, deadlineMargin: input.RetryDeadlineMargin})
	if err != nil {
		return result, err
	}
	if answer != nil && result.Status != http.StatusNoContent && method != http.MethodHead {
		if err := decodeAnswer(result, input.Recipients, answer); err != nil {
			return result, localError("INVALID_RESPONSE", http.StatusBadGateway, unreadOutcome(method, result.Status), true, fmt.Sprintf("decode Dispatch response: %v", err))
		}
	}
	return result, nil
}

func decodeAnswer(result Answer, recipients bool, answer any) error {
	if !recipients || result.Header.Get("Preference-Applied") != dispatchwire.RecipientPreference {
		return json.Unmarshal(result.Body, answer)
	}
	var written struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(result.Body, &written); err != nil {
		return err
	}
	if len(written.Value) == 0 {
		return errors.New("the answer applied the recipient preference and holds no value member")
	}
	return json.Unmarshal(written.Value, answer)
}

func (c *client) Raw(ctx context.Context, method, path string, header http.Header, body []byte) (Answer, error) {
	ctx, cancel := c.opts.callContext(ctx)
	defer cancel()
	send := func(doer Doer) (Answer, error) {
		req, err := c.opts.request(ctx, method, path, body)
		if err != nil {
			return Answer{}, err
		}
		for name, values := range header {
			if strings.EqualFold(name, contracts.DispatchInvocationIDHeader) || strings.EqualFold(name, contracts.DispatchInvocationDigestHeader) {
				continue
			}
			if strings.EqualFold(name, "User-Agent") && c.opts.UserAgent != "" {
				continue
			}
			for _, value := range values {
				req.Header.Add(name, value)
			}
		}
		return c.exchange(req, doer, nil)
	}
	result, err := send(c.opts.Doer)
	if err != nil {
		return result, err
	}
	failure := problemOf(result, method)
	if failure == nil {
		return result, nil
	}
	mediaType, _, _ := mime.ParseMediaType(result.Header.Get("Content-Type"))
	const inactive = "BROKER_TOKEN_NOT_ACTIVE"
	if result.Status != http.StatusUnauthorized || failure.Problem.Code != inactive ||
		(mediaType != "application/json" && mediaType != "application/problem+json") || contextError(ctx, c.opts.Clock) != nil {
		return result, failure
	}
	doer := c.opts.Doer
	if c.opts.RefreshDoer != nil {
		doer, err = c.opts.RefreshDoer(ctx)
		if err != nil {
			failure.Problem.Hint = fmt.Sprintf("refresh Dispatch credential: %v", err)
			return result, failure
		}
	}
	result, err = send(doer)
	if err == nil {
		if failure := problemOf(result, method); failure != nil {
			err = failure
		}
	}
	return result, err
}

func (c *client) exchange(req *http.Request, doer Doer, options *retryOptions) (Answer, error) {
	ctx := req.Context()
	if err := contextError(ctx, c.opts.Clock); err != nil {
		return readAnswer(nil, err, req.Method, false)
	}
	var sent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	req = req.WithContext(ctx)
	var resp *http.Response
	var err error
	var priorUncertain bool
	if options != nil {
		resp, err, priorUncertain = retry(ctx, doer, c.opts.Clock, req, *options)
	} else {
		resp, err = doer.Do(req)
	}
	answer, failure := readAnswer(resp, err, req.Method, sent.Load() || resp != nil)
	if options == nil {
		return answer, failure
	}
	if failure == nil {
		if problem := problemOf(answer, req.Method); problem != nil {
			failure = problem
		}
	}
	if problem, ok := failure.(*Error); ok && priorUncertain &&
		(problem.Airlock != nil || (isTokenCheckProblem(answer.Status, answer.Header) && tokenNotCheckedCode(answer.Status, problem.Problem.Code))) {
		problem.Outcome = Unknown
		problem.Sent = true
		problem.Problem.Applied = string(Unknown)
	}
	return answer, failure
}

func readAnswer(resp *http.Response, err error, method string, sent bool) (Answer, error) {
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		if failure := asAirlockError(err); failure != nil {
			return Answer{}, failure
		}
		outcome := NotApplied
		if sent && !isRead(method) {
			outcome = Unknown
		}
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		return Answer{}, localError("TRANSPORT", status, outcome, sent, fmt.Sprintf("Dispatch did not answer: %v", err))
	}
	defer resp.Body.Close()
	answer := Answer{Status: resp.StatusCode, Header: resp.Header}
	answer.Body, err = io.ReadAll(resp.Body)
	if refusal := proxyProblem(resp, answer.Body, method); refusal != nil {
		return answer, refusal
	}
	if err != nil {
		return answer, localError("INVALID_RESPONSE", http.StatusBadGateway, unreadOutcome(method, resp.StatusCode), sent, fmt.Sprintf("read the Dispatch response: %v", err))
	}
	return answer, nil
}

func unreadOutcome(method string, status int) Outcome {
	if isRead(method) {
		return NotApplied
	}
	if status >= 200 && status < 300 {
		return AnswerLost
	}
	return Unknown
}

func problemOf(answer Answer, method string) *Error {
	success := answer.Status >= 200 && answer.Status < 300
	if success && answer.Status != http.StatusAccepted && answer.Header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
		mediaType, _, _ := mime.ParseMediaType(answer.Header.Get("Content-Type"))
		if mediaType != "application/problem+json" {
			return nil
		}
	}
	var decoded struct {
		dispatchwire.Problem
		Kept bool `json:"kept"`
	}
	if err := jsonv2.Unmarshal(answer.Body, &decoded); err != nil {
		decoded.Problem = dispatchwire.Problem{}
		decoded.Kept = false
	}
	problem := decoded.Problem
	if success && problem.Code != contracts.IdempotencyAnswerNotKept {
		if answer.Status != http.StatusAccepted || (!decoded.Kept && problem.Code != "KEPT") {
			return nil
		}
		problem.Code = "KEPT"
		if problem.Detail == "" && problem.Error == "" {
			problem.Detail = "Dispatch kept the write without delivering it"
		}
	}
	if problem.Code == "" {
		problem.Code = "HTTP_ERROR"
	}
	if problem.Type == "" {
		problem.Type = dispatchwire.ProblemType(problem.Code)
	}
	if problem.Title == "" {
		problem.Title = http.StatusText(answer.Status)
	}
	if problem.Status == 0 {
		problem.Status = answer.Status
	}
	if problem.Detail == "" {
		problem.Detail = problem.Error
		if problem.Detail == "" {
			problem.Detail = fmt.Sprintf("Dispatch returned HTTP %d", answer.Status)
		}
	}
	if problem.Error == "" {
		problem.Error = problem.Detail
	}
	return &Error{Problem: problem, Body: answer.Body, Outcome: problemOutcome(problem, answer, method), Sent: true}
}

func problemOutcome(p dispatchwire.Problem, answer Answer, method string) Outcome {
	status := answer.Status
	switch {
	case status == http.StatusUnprocessableEntity && p.Code == contracts.IdempotencyKeyReused:
		return Conflict
	case status == http.StatusConflict && p.Code == contracts.IdempotencyKeyCommitted:
		return AnswerLost
	case status >= 200 && status < 300 && p.Code == contracts.IdempotencyAnswerNotKept:
		return AnswerLost
	case status == http.StatusAccepted && p.Code == "KEPT":
		return Applied
	case isTokenCheckProblem(status, answer.Header) && tokenNotCheckedCode(status, p.Code):
		return NotApplied
	}
	switch outcome := Outcome(p.Applied); outcome {
	case Applied, AnswerLost, NotApplied, Unknown, Conflict:
		return outcome
	}
	if !isRead(method) && (status >= 500 || status == http.StatusRequestTimeout || p.Code == contracts.IdempotencyKeyInFlight) {
		return Unknown
	}
	return NotApplied
}

func localError(code string, status int, outcome Outcome, sent bool, detail string) *Error {
	problem := dispatchwire.Problem{Type: dispatchwire.ProblemType(code), Title: http.StatusText(status), Status: status, Code: code, Detail: detail, Error: detail, Applied: string(outcome)}
	return &Error{Problem: problem, Outcome: outcome, Sent: sent}
}

var problemMembers = func() map[string]bool {
	names := map[string]bool{}
	t := reflect.TypeFor[dispatchwire.Problem]()
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			names[name] = true
		}
	}
	return names
}()

// Members returns the members of the server's refusal that dispatchwire.Problem does not declare,
// such as the candidates of a 409 POSSIBLE_DUPLICATE, as the server wrote them. It returns nil
// when the refusal holds none or is not a JSON object.
func (e *Error) Members() map[string]json.RawMessage {
	var members map[string]json.RawMessage
	if json.Unmarshal(e.Body, &members) != nil {
		return nil
	}
	maps.DeleteFunc(members, func(name string, _ json.RawMessage) bool { return problemMembers[name] })
	if len(members) == 0 {
		return nil
	}
	return members
}

var routeParameter = regexp.MustCompile(`\{([^{}]+)\}`)

func expandPath(template string, values map[string]string) (string, error) {
	var missing string
	path := routeParameter.ReplaceAllStringFunc(template, func(placeholder string) string {
		name := placeholder[1 : len(placeholder)-1]
		value := values[name]
		if value == "" {
			missing = name
		}
		if value == "." || value == ".." {
			return strings.ReplaceAll(value, ".", "%2E")
		}
		return url.PathEscape(value)
	})
	if missing != "" {
		return "", localError("INVALID_REQUEST", http.StatusBadRequest, NotApplied, false, fmt.Sprintf("missing route parameter %q", missing))
	}
	return path, nil
}

type encodedBody struct {
	data        []byte
	contentType string
	members     []string
}

func encodeBody(value any) (encodedBody, error) {
	switch value := value.(type) {
	case nil:
		return encodedBody{}, nil
	case Multipart:
		return encodeMultipart(value)
	case *Multipart:
		if value == nil {
			return encodedBody{}, nil
		}
		return encodeMultipart(*value)
	}
	data, err := json.Marshal(value)
	if err != nil {
		return encodedBody{}, localError("INVALID_REQUEST", http.StatusBadRequest, NotApplied, false, fmt.Sprintf("encode Dispatch request: %v", err))
	}
	body := encodedBody{data: data, contentType: "application/json"}
	if len(data) == 0 || data[0] != '{' {
		return body, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return encodedBody{}, localError("INVALID_REQUEST", http.StatusBadRequest, NotApplied, false, fmt.Sprintf("read encoded request members: %v", err))
	}
	body.members = slices.Sorted(maps.Keys(object))
	return body, nil
}

func queryKeys(query url.Values) []string {
	var keys []string
	for key, values := range query {
		if len(values) != 0 {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func (o Options) request(ctx context.Context, method, path string, body []byte) (*http.Request, error) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, localError("INVALID_REQUEST", http.StatusBadRequest, NotApplied, false, "the Dispatch route must start with one slash")
	}
	base, err := url.Parse(o.BaseURL)
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return nil, localError("INVALID_REQUEST", http.StatusBadRequest, NotApplied, false, "the Dispatch server must be an HTTP URL without user information, query, or fragment")
	}
	req, err := http.NewRequestWithContext(ctx, method, o.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, localError("INVALID_REQUEST", http.StatusBadRequest, NotApplied, false, fmt.Sprintf("build Dispatch request: %v", err))
	}
	if req.URL.Fragment != "" {
		return nil, localError("INVALID_REQUEST", http.StatusBadRequest, NotApplied, false, "the Dispatch route must not include a URL fragment")
	}
	if o.UserAgent != "" {
		req.Header.Set("User-Agent", o.UserAgent)
	}
	return req, nil
}
