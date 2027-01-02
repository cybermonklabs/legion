package answer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

const RefusalMessage = "broker: answer refused"

const ServedMessage = "broker: answer served"

const Header = "X-Broker-Answer-Id"

const correlationHeader = "X-Correlation-Id"

// FieldBytes bounds each text field of a line the broker writes about a request (Clip,
// ClipFields): whatever the caller wrote into it - the method, the path, the host, a reason or
// an error that quotes the host or its address, the correlation id, each secret name, a form
// field or an approver a relay names - is at most this many bytes of it. It is exported for a
// line that builds a field out of whole parts, such as proxy's list of the addresses a
// dial tried, which keeps only as many whole parts as fit rather than have the cut split one.
const FieldBytes = 256

const secretNamesBytes = 32 << 10

var invalidUTF8Bytes = func() int {
	written, _ := json.Marshal("\xff")
	return len(written) - len(`""`)
}()

const (
	CallerPublic          = "public"
	CallerUnauthenticated = "unauthenticated"
	CallerLauncher        = "launcher"
	CallerSession         = "session"
	CallerAccount         = "account"
	CallerService         = "service"
	CallerEdgeListener    = "edge-listener"
	CallerSignIn          = "sign-in"
	CallerAirlock         = "airlock"
)

const (
	outcomeServed      = "served"
	outcomeRefused     = "refused"
	outcomeRateLimited = "rate_limited"
	outcomePending     = "pending"
	outcomeFailed      = "failed"
	outcomeCancelled   = "cancelled"
)

const (
	oauthSlowDown             = "slow_down"
	oauthAuthorizationPending = "authorization_pending"
)

var codePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

func NewAnswers(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_answers_total",
		"Answers of the broker's API port, its edge and its airlock's proxy port, by outcome (served, refused, rate_limited, pending, failed, cancelled), the code the answer named and the caller's class; the edge's answers also carry the label port=edge, which the other two ports' do not.")
}

type recorderKey struct{}

type attributionKey struct{}

// Attribution records the verified person and the member kind used for one decision.
type Attribution struct {
	mu         sync.Mutex
	person     string
	memberKind string
}

// WithAttribution starts a fresh attribution for a request.
func WithAttribution(ctx context.Context) context.Context {
	return new(Attribution).Context(ctx)
}

// Context attaches this attribution to a request's context.
func (a *Attribution) Context(ctx context.Context) context.Context {
	if a == nil {
		return ctx
	}
	return context.WithValue(ctx, attributionKey{}, a)
}

// AttributionOf returns the attribution installed for this request, if any.
func AttributionOf(ctx context.Context) *Attribution {
	a, _ := ctx.Value(attributionKey{}).(*Attribution)
	return a
}

// NotePerson selects a person proved by the caller or the decision.
func (a *Attribution) NotePerson(person string) {
	if a == nil || person == "" || person == "none" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.person != person {
		a.person, a.memberKind = person, ""
	}
}

// NoteMemberKind records the latest classification of the verified person.
func (a *Attribution) NoteMemberKind(person, kind string) {
	if a == nil || person == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.person == person {
		a.memberKind = kind
	}
}

// PersonAndKind returns the verified attribution before log formatting.
func (a *Attribution) PersonAndKind() (person, kind string) {
	if a == nil {
		return "none", "unknown"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return attributedPerson(a.person, a.memberKind)
}

func attributedPerson(person, kind string) (string, string) {
	if person == "" || person == "none" {
		return "none", "unknown"
	}
	switch kind {
	case "full":
		return person, "full"
	case "restricted", "limited":
		return person, "limited"
	default:
		return person, "unknown"
	}
}

type Recorder struct {
	http.ResponseWriter
	id          string
	correlation string
	arrived     time.Time
	attribution Attribution

	mu          sync.Mutex
	class       string
	caller      string
	secrets     SecretNames
	code        string
	hint        string
	refusal     RefusalNote
	callerEnded bool
	quiet       bool
	carried     bool
	podCluster  time.Duration

	status  int
	holding bool
	body    bytes.Buffer
	port    string
}

const PortEdge = "edge"

func EdgeMiddleware(next http.Handler, answers *metrics.Counter) http.Handler {
	return middleware(next, answers, PortEdge, clock.Real())
}

func Middleware(next http.Handler, answers *metrics.Counter) http.Handler {
	return MiddlewareOn(next, answers, nil)
}

func MiddlewareOn(next http.Handler, answers *metrics.Counter, clk clock.Clock) http.Handler {
	if clk == nil {
		clk = clock.Real()
	}
	return middleware(next, answers, "", clk)
}

func middleware(next http.Handler, answers *metrics.Counter, port string, clk clock.Clock) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &Recorder{ResponseWriter: w, id: NewID(), correlation: CorrelationID(r), arrived: clk.Now(), class: CallerPublic, port: port}
		r = r.WithContext(context.WithValue(rec.attribution.Context(r.Context()), recorderKey{}, rec))
		completed := false
		defer func() {
			if !completed {
				rec.mu.Lock()
				class := rec.class
				rec.mu.Unlock()
				countAt(answers, http.StatusInternalServerError, "", class, port)
			}
		}()
		next.ServeHTTP(rec, r)
		completed = true
		rec.finish(r, answers)
	})
}

func FromContext(ctx context.Context) *Recorder {
	rec, _ := ctx.Value(recorderKey{}).(*Recorder)
	return rec
}

func FromWriter(w http.ResponseWriter) *Recorder {
	for {
		switch writer := w.(type) {
		case *Recorder:
			return writer
		case interface{ Unwrap() http.ResponseWriter }:
			w = writer.Unwrap()
		default:
			return nil
		}
	}
}

func (rec *Recorder) ID() string {
	if rec == nil {
		return ""
	}
	return rec.id
}

// RefusalFields returns the attribution and reason for a supplemental refusal log.
func (rec *Recorder) RefusalFields(reason string, attrs ...any) []any {
	return rec.RefusalFieldsFor("", reason, attrs...)
}

// RefusalFieldsFor attributes a supplemental log to a person verified by that decision.
func (rec *Recorder) RefusalFieldsFor(person, reason string, attrs ...any) []any {
	var recordedPerson, kind string
	if rec != nil {
		recordedPerson, kind = rec.attribution.PersonAndKind()
	}
	if person == "" {
		person = recordedPerson
	}
	if !strings.EqualFold(person, recordedPerson) {
		kind = "unknown"
	}
	person, kind = attributedPerson(person, kind)
	if reason == "" {
		reason = "unknown"
	}
	fields := []any{"person", LogPersonID(person), "member_kind", kind, "reason", Clip(MaskLogText(reason))}
	return MaskLogFields(append(fields, attrs...)...)
}

func (rec *Recorder) Arrived(clk clock.Clock) time.Time {
	if rec == nil {
		return clk.Now()
	}
	return rec.arrived
}

// NotePodClusterCall adds took to the time that the request has spent in calls to the cluster of the
// persons' pods.
func (rec *Recorder) NotePodClusterCall(took time.Duration) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.podCluster += took
	rec.mu.Unlock()
}

// PodClusterTime is the time that the request has spent in calls to the cluster of the persons' pods.
func (rec *Recorder) PodClusterTime() time.Duration {
	if rec == nil {
		return 0
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.podCluster
}

func (rec *Recorder) NoteCaller(class, id string) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.class, rec.caller = class, id
	rec.mu.Unlock()
}

func (rec *Recorder) NoteSecrets(names ...string) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.secrets.Note(names...)
	rec.mu.Unlock()
}

func (rec *Recorder) NoteQuiet() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.quiet = true
	rec.mu.Unlock()
}

type RefusalNote struct {
	Reason           string
	Session, Subject string
	Holder           string
}

func (rec *Recorder) NoteRefusal(note RefusalNote) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.refusal = note
	rec.mu.Unlock()
}

func (n RefusalNote) fields(extras []any) ([]any, []any) {
	if n.Reason != "" {
		extras = append(extras, "reason", n.Reason)
	}
	var trailing []any
	if n.Session != "" {
		trailing = append(trailing, "session", n.Session)
	}
	if n.Subject != "" {
		trailing = append(trailing, "subject", n.Subject)
	}
	if n.Holder != "" {
		trailing = append(trailing, "holder", n.Holder)
	}
	return extras, trailing
}

func (rec *Recorder) NoteCarried() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.carried = true
	rec.mu.Unlock()
}

func (rec *Recorder) isCarried() bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.carried
}

type SecretNames struct {
	listed  []string
	bytes   int
	omitted int
}

func (n *SecretNames) Note(names ...string) {
	for _, name := range names {
		if n.omitted == 0 {
			name = Clip(MaskLogText(name))
			if written := listedBytes(name); n.bytes+written <= secretNamesBytes {
				n.listed = append(n.listed, name)
				n.bytes += written
				continue
			}
		}
		n.omitted++
	}
}

func listedBytes(name string) int {
	written := len(`""`)
	for i := 0; i < len(name); {
		if b := name[i]; b < utf8.RuneSelf {
			switch {
			case b == '"' || b == '\\' || b == '\b' || b == '\f' || b == '\n' || b == '\r' || b == '\t':
				written += 2
			case b < ' ':
				written += len(`\u0000`)
			default:
				written++
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(name[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			written += invalidUTF8Bytes
		case r == '\u2028' || r == '\u2029':
			written += len(`\u2028`)
		default:
			written += size
		}
		i += size
	}
	return written
}

func (n *SecretNames) AppendFields(fields []any) []any {
	listed := n.listed
	if listed == nil {
		listed = []string{}
	}
	fields = append(fields, "secrets", listed, "secrets_count", len(n.listed)+n.omitted)
	if n.omitted > 0 {
		fields = append(fields, "secrets_omitted", n.omitted)
	}
	return fields
}

// RefusalLine is the fields a refusal's line names on every port of the broker that answers a
// caller, which a reader of the log filters on by name: Middleware writes the line of the API port
// and of the edge by it and the airlock's proxy port its own, so each names each field alike and
// in one order. No alert this repository describes reads the line: the operate guide's alert on
// refusals reads broker_answers_total{outcome="refused",port!="edge"}, which counts each answer the
// line records on the private ports; the edge also counts the refusals it writes no line for.
type RefusalLine struct {
	ID          string
	Status      int
	Code        string
	Method      string
	Route       string
	CallerClass string
	Caller      string
	Person      string
	MemberKind  string
	Secrets     SecretNames
	Correlation string
	Hint        string
}

const refusalLineFields = 58

func (l RefusalLine) Fields(extras []any, trailing ...any) []any {
	fields := make([]any, 0, refusalLineFields)
	person, kind := attributedPerson(l.Person, l.MemberKind)
	fields = append(fields,
		"answer_id", l.ID,
		"status", l.Status,
		"code", l.Code,
		"method", l.Method,
		"route", l.Route,
		"caller_class", l.CallerClass,
		"caller", l.Caller,
		"person", LogPersonID(person),
		"member_kind", kind,
	)
	fields = l.Secrets.AppendFields(fields)
	if l.Hint != "" {
		fields = append(fields, "hint", l.Hint)
	}
	var reason string
	fields = appendRefusalFields(fields, extras, &reason)
	if l.Correlation != "" {
		fields = append(fields, "correlation_id", l.Correlation)
	}
	fields = appendRefusalFields(fields, trailing, &reason)
	if reason == "" {
		reason = l.Code
		if reason == "" {
			reason = httpCode(l.Status)
		}
	}
	return ClipFields(MaskLogFields(append(fields, "reason", reason)...))
}

func appendRefusalFields(fields, args []any, reason *string) []any {
	for i := 0; i < len(args); i++ {
		switch arg := args[i].(type) {
		case string:
			if arg == "reason" && i+1 < len(args) {
				i++
				if *reason == "" {
					*reason, _ = args[i].(string)
				}
				continue
			}
			if i+1 < len(args) {
				fields = append(fields, arg, args[i+1])
				i++
				continue
			}
		case slog.Attr:
			if arg.Key == "reason" {
				if *reason == "" && arg.Value.Kind() == slog.KindString {
					*reason = arg.Value.String()
				}
				continue
			}
		}
		fields = append(fields, args[i])
	}
	return fields
}

func (rec *Recorder) NoteCode(code string) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.code = code
	rec.mu.Unlock()
}

func (rec *Recorder) NoteHint(hint string) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.hint = hint
	rec.mu.Unlock()
}

func (rec *Recorder) NoteCallerEnded() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.callerEnded = true
	rec.mu.Unlock()
}

func (rec *Recorder) WriteHeader(status int) {
	switch {
	case rec.status != 0:
		if !rec.holding {
			rec.ResponseWriter.WriteHeader(status)
		}
		return
	case status >= 100 && status < 200 && status != http.StatusSwitchingProtocols:
		rec.ResponseWriter.WriteHeader(status)
		return
	}
	rec.status = status
	rec.Header().Set(Header, rec.id)
	if refusal(status) && !rec.isCarried() {
		rec.holding = true
		return
	}
	rec.ResponseWriter.WriteHeader(status)
}

func (rec *Recorder) Write(body []byte) (int, error) {
	if rec.status == 0 {
		rec.WriteHeader(http.StatusOK)
	}
	if rec.holding {
		return rec.body.Write(body)
	}
	return rec.ResponseWriter.Write(body)
}

func (rec *Recorder) ReadFrom(body io.Reader) (int64, error) {
	if rec.status == 0 {
		rec.WriteHeader(http.StatusOK)
	}
	from, ok := rec.ResponseWriter.(io.ReaderFrom)
	if rec.holding || !ok {
		return io.Copy(writerOnly{rec}, body)
	}
	return from.ReadFrom(body)
}

type writerOnly struct{ io.Writer }

func (rec *Recorder) Flush() {
	if rec.status == 0 {
		rec.WriteHeader(http.StatusOK)
	}
	rec.release()
	if flusher, ok := rec.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (rec *Recorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := rec.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	rec.release()
	conn, buffered, err := hijacker.Hijack()
	if err == nil && rec.status == 0 {
		rec.status = http.StatusSwitchingProtocols
	}
	return conn, buffered, err
}

func (rec *Recorder) Unwrap() http.ResponseWriter { return rec.ResponseWriter }

func (rec *Recorder) release() {
	if !rec.holding {
		return
	}
	rec.holding = false
	rec.ResponseWriter.WriteHeader(rec.status)
	_, _ = rec.ResponseWriter.Write(rec.body.Bytes())
}

func (rec *Recorder) finish(r *http.Request, answers *metrics.Counter) {
	if rec.status == 0 {
		rec.status = http.StatusOK
		rec.Header().Set(Header, rec.id)
	}
	rec.mu.Lock()
	class, caller, secrets, noted, hint, refused, ended, quiet, carried := rec.class, rec.caller, rec.secrets, rec.code, rec.hint, rec.refusal, rec.callerEnded, rec.quiet, rec.carried
	rec.mu.Unlock()
	person, memberKind := rec.attribution.PersonAndKind()
	if !ended && !quiet && rec.status >= 200 && rec.status < 300 && person != "none" && memberKind != "unknown" {
		rec.logServed(r, class, person, memberKind)
	}

	body := rec.body.Bytes()
	answerCode := httpCode(rec.status)
	var fields map[string]json.RawMessage
	if refusal(rec.status) && !carried {
		fields = jsonObject(rec.Header(), body)
		answerCode = refusalCode(rec.status, fields, noted)
	}
	switch {
	case ended:
		answers.Inc(rec.labels(outcome(outcomeCancelled), code(answerCode), callerClass(class))...)
	case carried:
		answers.Inc(rec.labels(outcome(outcomeServed), code(answerCode), callerClass(class))...)
	default:
		if Refused(rec.status, answerCode) && !rec.unrouted(r) && !quiet {
			line := RefusalLine{ID: rec.id, Status: rec.status, Code: answerCode, Method: r.Method, Route: r.Pattern,
				CallerClass: class, Caller: caller, Person: person, MemberKind: memberKind, Secrets: secrets, Correlation: rec.correlation, Hint: hint}
			var extras []any
			if rec.port != "" {
				extras = []any{"port", rec.port}
			}
			extras, trailing := refused.fields(extras)
			slog.Warn(RefusalMessage, line.Fields(extras, trailing...)...)
		}
		countAt(answers, rec.status, answerCode, class, rec.port)
	}

	if !rec.holding {
		return
	}
	rec.holding = false
	if fields != nil {
		if _, named := fields["answer_id"]; !named {
			body = withAnswerID(body, rec.id)
		}
	}
	rec.Header().Del("Content-Length")
	rec.ResponseWriter.WriteHeader(rec.status)
	_, _ = rec.ResponseWriter.Write(body)
}

func (rec *Recorder) logServed(r *http.Request, class, person, memberKind string) {
	fields := []any{"answer_id", rec.id, "status", rec.status, "person", LogPersonID(person), "member_kind", memberKind,
		"caller_class", class, "method", r.Method, "route", r.Pattern}
	if rec.port != "" {
		fields = append(fields, "port", rec.port)
	}
	if rec.correlation != "" {
		fields = append(fields, "correlation_id", rec.correlation)
	}
	slog.Info(ServedMessage, ClipFields(MaskLogFields(fields...))...)
}

func Count(answers *metrics.Counter, status int, answerCode, class string) {
	countAt(answers, status, answerCode, class, "")
}

func countAt(answers *metrics.Counter, status int, answerCode, class, port string) {
	answerCode = countedCode(status, answerCode)
	labels := [][2]string{outcome(outcomeOf(status, answerCode)), code(answerCode), callerClass(class)}
	if port != "" {
		labels = append(labels, portLabel(port))
	}
	answers.Inc(labels...)
}

func (rec *Recorder) labels(labels ...[2]string) [][2]string {
	if rec.port != "" {
		labels = append(labels, portLabel(rec.port))
	}
	return labels
}

func (rec *Recorder) unrouted(r *http.Request) bool {
	return rec.port == PortEdge && r.Pattern == "" &&
		(rec.status == http.StatusNotFound || rec.status == http.StatusMethodNotAllowed || r.RequestURI == "*")
}

func CountCarried(answers *metrics.Counter, status int, class string) {
	answers.Inc(outcome(outcomeServed), code(httpCode(status)), callerClass(class))
}

func CountCallerEnded(answers *metrics.Counter, status int, answerCode, class string) {
	answers.Inc(outcome(outcomeCancelled), code(countedCode(status, answerCode)), callerClass(class))
}

func countedCode(status int, answerCode string) string {
	if !codePattern.MatchString(answerCode) {
		return httpCode(status)
	}
	return answerCode
}

func outcome(value string) [2]string     { return [2]string{"outcome", value} }
func code(value string) [2]string        { return [2]string{"code", value} }
func callerClass(value string) [2]string { return [2]string{"caller_class", value} }
func portLabel(value string) [2]string   { return [2]string{"port", value} }

func refusal(status int) bool { return status >= 400 && status < 500 }

// Refused reports whether an answer of status naming answerCode is a refusal that writes its
// line under RefusalMessage: a status from 400 to 499 but a 429 and the device grant's slow_down
// and authorization_pending, which are counted and not logged (outcomeOf). The airlock's proxy
// port writes its refusal line by it, and the approval page prints the answer id by it.
func Refused(status int, answerCode string) bool {
	return outcomeOf(status, answerCode) == outcomeRefused
}

func outcomeOf(status int, answerCode string) string {
	switch {
	case status == http.StatusTooManyRequests, refusal(status) && answerCode == oauthSlowDown:
		return outcomeRateLimited
	case refusal(status) && answerCode == oauthAuthorizationPending:
		return outcomePending
	case refusal(status):
		return outcomeRefused
	case status >= 500:
		return outcomeFailed
	}
	return outcomeServed
}

func refusalCode(status int, fields map[string]json.RawMessage, noted string) string {
	answerCode := noted
	if named := stringMember(fields, "code"); named != "" {
		answerCode = named
	} else if named := stringMember(fields, "error"); named != "" {
		answerCode = named
	}
	if !codePattern.MatchString(answerCode) {
		return httpCode(status)
	}
	return answerCode
}

func httpCode(status int) string { return "HTTP_" + strconv.Itoa(status) }

func jsonObject(header http.Header, body []byte) map[string]json.RawMessage {
	media, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || (media != "application/json" && !strings.HasSuffix(media, "+json")) {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return nil
	}
	return fields
}

func stringMember(fields map[string]json.RawMessage, name string) string {
	var value string
	if raw, ok := fields[name]; !ok || json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func withAnswerID(body []byte, id string) []byte {
	end := bytes.LastIndexByte(body, '}')
	quoted, _ := json.Marshal(id)
	var out []byte
	out = append(out, body[:end]...)
	if !bytes.HasSuffix(bytes.TrimRight(body[:end], " \t\r\n"), []byte("{")) {
		out = append(out, ',')
	}
	out = append(out, `"answer_id":`...)
	out = append(out, quoted...)
	return append(out, body[end:]...)
}

func NewID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func CorrelationID(r *http.Request) string {
	sent := r.Header.Get(correlationHeader)
	kept := make([]byte, 0, min(len(sent), FieldBytes))
	for i := 0; i < len(sent) && len(kept) < FieldBytes; i++ {
		if sent[i] >= ' ' && sent[i] <= '~' {
			kept = append(kept, sent[i])
		}
	}
	return string(kept)
}

func Clip(text string) string {
	if len(text) <= FieldBytes {
		return text
	}
	return strings.ToValidUTF8(text[:FieldBytes], "")
}

func ClipFields(fields []any) []any {
	for i := 0; i < len(fields); i++ {
		if _, key := fields[i].(string); key && i+1 < len(fields) {
			i++
		}
		fields[i] = clipValue(fields[i])
	}
	return fields
}

func clipValue(value any) any {
	switch held := value.(type) {
	case string:
		if len(held) > FieldBytes {
			return Clip(held)
		}
	case error:
		if text := held.Error(); len(text) > FieldBytes {
			return Clip(text)
		}
	case slog.Attr:
		switch held.Value.Kind() {
		case slog.KindString:
			if text := held.Value.String(); len(text) > FieldBytes {
				return slog.String(held.Key, Clip(text))
			}
		case slog.KindAny:
			if err, ok := held.Value.Any().(error); ok {
				if text := err.Error(); len(text) > FieldBytes {
					return slog.String(held.Key, Clip(text))
				}
			}
		}
	}
	return value
}
