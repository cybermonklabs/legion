package dispatchsettings

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	brokerURLSetting  = "the broker URL"
	maxRetryAfterMs   = 60_000
	issuerUnavailable = "ISSUER_UNAVAILABLE"
	openIDUserAgent   = "openid-client/v6.8.7"
	formContentType   = "application/x-www-form-urlencoded;charset=UTF-8"
	headerDPoPHolder  = "DPoP-Holder"
	oauthParseError   = "OAUTH_PARSE_ERROR"
	oauthInvalid      = "OAUTH_INVALID_RESPONSE"
	oauthNotJSON      = "OAUTH_RESPONSE_IS_NOT_JSON"
	oauthNotConform   = "OAUTH_RESPONSE_IS_NOT_CONFORM"
	oauthUnsupported  = "OAUTH_UNSUPPORTED_OPERATION"
	oauthChallenge    = "OAUTH_WWW_AUTHENTICATE_CHALLENGE"
	oauthTimeout      = "OAUTH_TIMEOUT"
	oauthAbort        = "OAUTH_ABORT"
)

type dpopNonce struct {
	mu    sync.Mutex
	value string
}

func (n *dpopNonce) get() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.value
}

func (n *dpopNonce) set(value string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.value = value
}

type formField struct{ name, value string }

type tradeProgress struct {
	mu        sync.Mutex
	stage     string
	startedAt time.Time
	sentAt    time.Time
}

func (p *tradeProgress) to(stage string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stage = stage
	if stage == "sent" {
		p.sentAt = time.Now()
	}
}

func (p *tradeProgress) read() (string, time.Time, time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stage, p.startedAt, p.sentAt
}

type grantCall struct {
	endpoint      string
	grantType     string
	clientID      string
	form          []formField
	key           *dpopKey
	holderKey     *dpopKey
	nonce         *dpopNonce
	progress      *tradeProgress
	tokenExchange bool
	rawForm       bool
	clientSecret  string
	insecure      bool
	timeout       time.Duration
	idToken       func(token string) error
}

type grantAnswer struct {
	object hookkit.Object
	text   string
	body   any
}

type responseBodyError struct {
	status      int
	header      http.Header
	code        string
	description any
}

func (e *responseBodyError) Error() string {
	return "server responded with an error in the response body"
}

func (e *responseBodyError) jsName() string { return "ResponseBodyError" }

func (e *responseBodyError) jsCode() string { return "OAUTH_RESPONSE_BODY_ERROR" }

func (e *responseBodyError) jsSyscall() string { return "" }

type wwwAuthenticateError struct {
	status int
	header http.Header
}

func (e *wwwAuthenticateError) Error() string {
	return "server responded with a challenge in the WWW-Authenticate HTTP Header"
}

func (e *wwwAuthenticateError) jsName() string { return "WWWAuthenticateChallengeError" }

func (e *wwwAuthenticateError) jsCode() string { return oauthChallenge }

func (e *wwwAuthenticateError) jsSyscall() string { return "" }

type oauthClientError struct {
	message string
	code    string
	status  int
	header  http.Header
	cause   error
}

func (e *oauthClientError) Error() string { return e.message }

func (e *oauthClientError) jsName() string { return "ClientError" }

func (e *oauthClientError) jsCode() string { return e.code }

func (e *oauthClientError) jsSyscall() string { return "" }

func (e *oauthClientError) Unwrap() error { return e.cause }

var fetchErrnoNames = map[syscall.Errno]bool{
	syscall.ECONNREFUSED: true, syscall.ECONNRESET: true, syscall.EHOSTUNREACH: true, syscall.ENETUNREACH: true,
	syscall.ETIMEDOUT: true, syscall.EPIPE: true, syscall.EADDRNOTAVAIL: true, syscall.EACCES: true, syscall.EPERM: true,
}

func fetchFailure(err error) error {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsNotFound {
			return &codedError{message: "fetch failed", code: "ENOTFOUND", syscall: "getaddrinfo"}
		}
		return &codedError{message: "fetch failed", code: "EAI_AGAIN", syscall: "getaddrinfo"}
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		var errno syscall.Errno
		if errors.As(err, &errno) && fetchErrnoNames[errno] {
			return &codedError{message: "fetch failed", code: unix.ErrnoName(errno)}
		}
		return &codedError{message: "fetch failed", code: "ECONNREFUSED"}
	}
	return &codedError{message: "fetch failed", code: "ECONNRESET"}
}

func formByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '*' || c == '-' || c == '.' || c == '_'
}

func formEncode(fields []formField) string {
	var out strings.Builder
	write := func(value string) {
		for _, c := range []byte(value) {
			switch {
			case formByte(c):
				out.WriteByte(c)
			case c == ' ':
				out.WriteByte('+')
			default:
				out.WriteString("%" + strings.ToUpper(strconv.FormatInt(int64(c)>>4, 16)) + strings.ToUpper(strconv.FormatInt(int64(c)&15, 16)))
			}
		}
	}
	for at, field := range fields {
		if at > 0 {
			out.WriteByte('&')
		}
		write(field.name)
		out.WriteByte('=')
		write(field.value)
	}
	return out.String()
}

type sentBody struct {
	reader   io.Reader
	progress *tradeProgress
	once     sync.Once
}

func (b *sentBody) Read(p []byte) (int, error) {
	b.once.Do(func() { b.progress.to("sent") })
	return b.reader.Read(p)
}

var brokerHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type proofAnswer struct {
	status int
	header http.Header
	body   []byte
}

func sendOnce(ctx context.Context, call grantCall, body string) (*proofAnswer, error) {
	call.progress.to("unsent")
	nonce := ""
	if call.nonce != nil {
		nonce = call.nonce.get()
	}
	proof := ""
	if call.key != nil {
		made, err := call.key.proof(http.MethodPost, call.endpoint, nonce, "")
		if err != nil {
			return nil, err
		}
		proof = made
	}
	var reader io.Reader = strings.NewReader(body)
	if call.progress != nil {
		reader = &sentBody{reader: reader, progress: call.progress}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, call.endpoint, reader)
	if err != nil {
		return nil, err
	}
	request.ContentLength = int64(len(body))
	request.Header.Set("User-Agent", openIDUserAgent)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", formContentType)
	if proof != "" {
		request.Header.Set("DPoP", proof)
	}
	if call.holderKey != nil {
		held, err := call.holderKey.proof(http.MethodPost, call.endpoint, nonce, "")
		if err != nil {
			return nil, err
		}
		request.Header.Set(headerDPoPHolder, held)
	}
	response, err := brokerHTTP.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctxAbort(ctx)
		}
		return nil, fetchFailure(err)
	}
	call.progress.to("answered")
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<26))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctxAbort(ctx)
		}
		return nil, fetchFailure(err)
	}
	return &proofAnswer{status: response.StatusCode, header: response.Header, body: raw}, nil
}

func ctxAbort(ctx context.Context) error {
	if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		return &abortError{message: "The operation timed out.", name: "TimeoutError"}
	}
	return &abortError{message: "The operation was aborted.", name: "AbortError"}
}

func sendWithProof(ctx context.Context, call grantCall, body string) (*proofAnswer, error) {
	answer, err := sendOnce(ctx, call, body)
	if err != nil {
		return nil, err
	}
	given := answer.header.Get("DPoP-Nonce")
	if given != "" && call.nonce != nil {
		call.nonce.set(given)
	}
	if call.key != nil && answer.status == http.StatusBadRequest && given != "" {
		if object, ok := jsonObjectOf(answer.body); ok {
			if code, _ := object.Get("error"); code == useDPoPNonce {
				return sendOnce(ctx, call, body)
			}
		}
	}
	return answer, nil
}

func jsonObjectOf(raw []byte) (hookkit.Object, bool) {
	value, ok := jsonValueOf(decodeUTF8(raw))
	object, isObject := value.(hookkit.Object)
	return object, ok && isObject
}

func jsonValueOf(text string) (any, bool) {
	if !json.Valid([]byte(text)) {
		return nil, false
	}
	value, err := decodeJSONValue(text)
	return value, err == nil
}

func contentTypeOf(header http.Header) string {
	values, ok := header["Content-Type"]
	if !ok || len(values) == 0 {
		return ""
	}
	joined := strings.Join(values, ", ")
	before, _, _ := strings.Cut(joined, ";")
	return before
}

func jsNumberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := strconv.ParseFloat(string(typed), 64)
		if err != nil {
			return math.Inf(1), true
		}
		return parsed, true
	case float64:
		return typed, true
	}
	return 0, false
}

var parseFloatPrefix = regexp.MustCompile(`^[+-]?(Infinity|(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?)`)

func jsParseFloat(value any) float64 {
	text := ""
	switch typed := value.(type) {
	case string:
		text = typed
	case bool:
		text = strconv.FormatBool(typed)
	default:
		return math.NaN()
	}
	match := parseFloatPrefix.FindString(strings.TrimLeftFunc(text, hookkit.IsJSSpace))
	if match == "" {
		return math.NaN()
	}
	switch strings.TrimLeft(match, "+-") {
	case "Infinity":
		if strings.HasPrefix(match, "-") {
			return math.Inf(-1)
		}
		return math.Inf(1)
	}
	parsed, err := strconv.ParseFloat(match, 64)
	if err != nil {
		return math.Inf(1)
	}
	return parsed
}

func processTokenAnswer(call grantCall, answer *proofAnswer) (hookkit.Object, error) {
	if answer.status != http.StatusOK {
		if challenge := strings.TrimSpace(answer.header.Get("WWW-Authenticate")); challenge != "" {
			return nil, &wwwAuthenticateError{status: answer.status, header: answer.header}
		}
		if answer.status > 399 && answer.status < 500 {
			if contentTypeOf(answer.header) != "application/json" {
				return nil, &oauthClientError{message: "unexpected response content-type", code: oauthNotJSON, status: answer.status, header: answer.header}
			}
			if object, ok := jsonObjectOf(answer.body); ok {
				if code, _ := object.Get("error"); code != nil {
					if text, isText := code.(string); isText && text != "" {
						description, _ := object.Get("error_description")
						return nil, &responseBodyError{status: answer.status, header: answer.header, code: text, description: description}
					}
				}
			}
		}
		return nil, &oauthClientError{message: "unexpected HTTP response status code", code: oauthNotConform, status: answer.status, header: answer.header}
	}
	invalid := func() error {
		return &oauthClientError{message: "invalid response encountered", code: oauthInvalid, cause: &codedError{message: "invalid response", code: oauthInvalid, name: "OperationProcessingError"}}
	}
	value, parsed := jsonValueOf(decodeUTF8(answer.body))
	if !parsed {
		if contentTypeOf(answer.header) != "application/json" {
			return nil, &oauthClientError{message: "unexpected response content-type", code: oauthNotJSON, status: answer.status, header: answer.header}
		}
		return nil, &oauthClientError{message: "parsing error occured", code: oauthParseError, cause: &codedError{message: "failed to parse \"response\" body as JSON", code: oauthParseError, name: "OperationProcessingError"}}
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil, invalid()
	}
	nonEmpty := func(key string) bool {
		got, _ := object.Get(key)
		text, isText := got.(string)
		return isText && text != ""
	}
	if !nonEmpty("access_token") || !nonEmpty("token_type") {
		return nil, invalid()
	}
	tokenType, _ := object.Get("token_type")
	object = setField(object, "token_type", strings.ToLower(tokenType.(string)))
	if given, present := object.Get("expires_in"); present && given != hookkit.Undefined {
		seconds, isNumber := jsNumberValue(given)
		if !isNumber {
			seconds = jsParseFloat(given)
		}
		if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
			return nil, invalid()
		}
		object = setField(object, "expires_in", seconds)
	}
	if given, present := object.Get("refresh_token"); present && !nonEmpty("refresh_token") {
		_ = given
		return nil, invalid()
	}
	if given, present := object.Get("scope"); present {
		if _, isText := given.(string); !isText {
			return nil, invalid()
		}
	}
	if given, present := object.Get("id_token"); present {
		if !nonEmpty("id_token") {
			return nil, invalid()
		}
		if call.idToken != nil {
			if err := call.idToken(given.(string)); err != nil {
				return nil, err
			}
		}
	}
	lowered := strings.ToLower(tokenType.(string))
	if !(call.tokenExchange && lowered == "n_a") && lowered != "dpop" && lowered != "bearer" {
		return nil, &oauthClientError{message: "unsupported operation", code: oauthUnsupported, cause: &codedError{message: "unsupported `token_type` value", code: oauthUnsupported, name: "UnsupportedOperationError"}}
	}
	return object, nil
}

func setField(object hookkit.Object, key string, value any) hookkit.Object {
	out := make(hookkit.Object, len(object))
	copy(out, object)
	for at := range out {
		if out[at].Key == key {
			out[at].Value = value
			return out
		}
	}
	return append(out, hookkit.Field{Key: key, Value: value})
}

func grantRequest(ctx context.Context, call grantCall) (grantAnswer, error) {
	fields := call.form
	if !call.rawForm {
		fields = append(append([]formField{}, call.form...), formField{"grant_type", call.grantType}, formField{"client_id", call.clientID})
		if call.clientSecret != "" {
			fields = append(fields, formField{"client_secret", call.clientSecret})
		}
	}
	if parsed, ok := hookkit.HTTPURL(call.endpoint); ok && parsed.Protocol() == "http:" && !call.insecure {
		return grantAnswer{}, &oauthClientError{message: "only requests to HTTPS are allowed", code: "OAUTH_HTTP_REQUEST_FORBIDDEN"}
	}
	if call.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, call.timeout)
		defer cancel()
	}
	body := formEncode(fields)
	answer, err := sendWithProof(ctx, call, body)
	if err != nil {
		if isAbort(err) {
			code := oauthAbort
			message := "operation aborted"
			if err.(*abortError).name == "TimeoutError" {
				code, message = oauthTimeout, "operation timed out"
			}
			return grantAnswer{}, &oauthClientError{message: message, code: code, cause: err}
		}
		return grantAnswer{}, err
	}
	text := decodeUTF8(answer.body)
	got := grantAnswer{text: text}
	if value, ok := jsonValueOf(text); ok {
		got.body = value
	}
	object, err := processTokenAnswer(call, answer)
	if err != nil {
		return got, err
	}
	got.object = object
	return got, nil
}

func responseOf(err error) (int, http.Header, bool) {
	cause := err
	for depth := 0; depth < 4 && cause != nil; depth++ {
		switch typed := cause.(type) {
		case *responseBodyError:
			return typed.status, typed.header, true
		case *wwwAuthenticateError:
			return typed.status, typed.header, true
		case *oauthClientError:
			if typed.status != 0 {
				if depth+1 < 4 {
					return typed.status, typed.header, true
				}
				return 0, nil, false
			}
		}
		cause = errors.Unwrap(cause)
	}
	return 0, nil, false
}

func statusOf(err error) int {
	status, _, _ := responseOf(err)
	return status
}

var retryAfterSeconds = regexp.MustCompile(`^\d+$`)

func brokerRetryAfterMs(header http.Header, now time.Time) float64 {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if retryAfterSeconds.MatchString(value) {
		seconds, _ := strconv.ParseFloat(value, 64)
		return seconds * 1000
	}
	at, err := http.ParseTime(value)
	if err != nil {
		if at, err = time.Parse(time.RFC3339Nano, value); err != nil {
			return 0
		}
	}
	return math.Max(0, float64(at.UnixMilli()-now.UnixMilli()))
}

func brokerRefusal(doing, refused, endpoint string, err error, context refusalContext, body any, held *hookkit.Held) error {
	if rejected, ok := err.(*responseBodyError); ok && rejected.status >= 400 && rejected.status < 500 {
		description, _ := rejected.description.(string)
		return newBrokerRefusedError(rejected.status, rejected.code, description, refused, context, held)
	}
	status, header, _ := responseOf(err)
	waitMs := 0.0
	if status == 503 && header != nil {
		waitMs = math.Min(brokerRetryAfterMs(header, time.Now()), maxRetryAfterMs)
	}
	broker := hookkit.URLForText(endpoint, brokerURLSetting)
	if object, ok := body.(hookkit.Object); ok && status >= 500 {
		if code, _ := object.Get("code"); code == issuerUnavailable {
			shown := ""
			if said, isText := valueOf(object, "error").(string); isText {
				shown = shownOAuthCode(said)
			}
			if shown != "" {
				shown = " " + shown
			}
			return &brokerTradeFailedError{message: "the secrets broker at " + broker + " could not check " + refused + ", because its issuer's discovery document or key set could not be read: HTTP " + itoa(status) + shown, retryAfterMs: waitMs}
		}
	}
	said := errorClass(err)
	if status != 0 {
		said = "HTTP " + itoa(status) + ": " + said
	}
	return &brokerTradeFailedError{message: doing + " " + refused + " at " + broker + ": " + said, retryAfterMs: waitMs}
}

func valueOf(object hookkit.Object, key string) any {
	value, _ := object.Get(key)
	return value
}
