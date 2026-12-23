// Package answer records each answer a handler of the broker's API port or of its edge writes.
// Middleware wraps the mux each of them serves (cmd/cipherd puts only the request deadline, which
// writes no answer, outside it), so it sees the answer of every route, of the OAuth provider's
// library, of the approval page and of the mux's own 404 and 405, whichever of them wrote it. It
// never sees the answers net/http writes itself before any handler runs - a 400 for a malformed
// request, a 431 for headers over its limit, a 417 for an Expect it does not know - so those carry
// no answer id, are counted nowhere and write no line. For each answer it sees it:
//
//   - mints an answer id, which the answer carries in its X-Broker-Answer-Id header and, in a
//     JSON refusal body, as answer_id, so a refused caller has a thing to quote;
//   - counts the answer in broker_answers_total by outcome, code and caller class (NewAnswers);
//   - and, for a refusal, writes one line at WARN under RefusalMessage naming the answer id, the
//     status, the code, the method, the route, the caller's class and identity, the secret names
//     the request named (SecretNames: the first of them, up to 32 KiB of names as the line writes
//     them, and how many it named), the hint its writer noted for it (NoteHint), the caller's
//     X-Correlation-Id when it sent one, and what the handler noted of why it refused and whom
//     (NoteRefusal). Those fields are RefusalLine's, which the airlock's proxy port writes its
//     refusal line by too, and each text field of them is cut to FieldBytes (ClipFields), so
//     whatever the caller sends, the line stays one Cloud Logging entry.
//
// A refusal is an answer with a status from 400 to 499, but for an upstream's own answer a handler
// carries to its caller (NoteCarried), which is counted served and writes no line. Three of them
// are counted and write no line, because a caller is told each again and again while nothing
// changes: a 429, and the OAuth device grant's slow_down and authorization_pending (RFC 8628
// section 3.5), which a machine polls once an interval for as long as its person has not decided.
// A 5xx writes no line here either: the writer of each one already logs its cause.
//
// The edge is recorded by EdgeMiddleware: its lines name port=edge and its samples carry
// port="edge", so a reader can leave it out, and the mux's own 404 and 405 there, and the
// refusals the edge's gates mark (NoteQuiet), which anyone on the internet can send at any rate,
// are counted and write no refusal line. The edge's access log (cmd/cipherd), outside this
// recorder, writes a line of its own for every request the edge answers.
//
// The line never holds a secret's value. It names the code, and the code is read from the answer
// (refusalCode), not the words around it, and it holds no refusal's message but for one sentence:
// a hint its writer noted (NoteHint), for a refusal whose code names dozens of causes, since the
// OAuth provider's library answers invalid_request to every malformed or refused request. The
// token route also notes a fixed cause for an invalid_grant (NoteRefusal), whose code alone does
// not say which of its causes refused the trade; that cause names no value of the request.
//
// What a handler knows and the answer does not, it notes on the request's Recorder, which
// FromContext and FromWriter reach: the caller it authenticated (NoteCaller), the secrets the
// request named (NoteSecrets), the code of a refusal whose body names none, such as the
// approval page's HTML (NoteCode), why a refusal was given where its code alone does not say
// (NoteHint), why it refused and the session and subject the request named (NoteRefusal), an
// upstream's answer it carries as it came (NoteCarried), and a caller that went away before its
// answer (NoteCallerEnded). A request with no Recorder notes nothing, so a handler notes whether
// or not it runs behind Middleware.
//
// It is a leaf: the standard library, internal/metrics and internal/clock, so the packages that
// note on it (api, approval, oauth, requests) take nothing else through it.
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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/metrics"
)

// RefusalMessage is the line one refusal of the broker writes, at WARN. It is the one message a
// reader filters the broker's refusals on.
const RefusalMessage = "broker: answer refused"

// Header is the answer's own header naming its answer id, which every answer a handler of either
// port writes carries, and no answer net/http writes itself before any handler runs.
const Header = "X-Broker-Answer-Id"

// correlationHeader is the header a caller names its own request id in, which the refusal line
// carries as correlation_id, at most FieldBytes of it.
const correlationHeader = "X-Correlation-Id"

// FieldBytes bounds each text field of a line the broker writes about a request (Clip,
// ClipFields): whatever the caller wrote into it - the method, the path, the host, a reason or
// an error that quotes the host or its address, the correlation id, each secret name, a form
// field or an approver a relay names - is at most this many bytes of it. It is exported for a
// line that builds a field out of whole parts, such as proxy's list of the addresses a
// dial tried, which keeps only as many whole parts as fit rather than have the cut split one.
const FieldBytes = 256

// secretNamesBytes bounds the secret names a refusal's line lists (SecretNames), counted as the
// bytes the line writes for them (listedBytes): each name, already cut to FieldBytes, as a JSON
// string, its escapes and its two quotes included. Cloud Logging refuses an entry over 262,144
// bytes, and a request may name thousands of names; this count alone keeps the line below that.
// The list is at most 32 KiB of written names and one comma between each two, and a name is
// written as at least its two quotes, so it has at most 16,384 names and fewer commas: some 48 KiB
// in all, which leaves the rest of the line, each caller-written field of it cut to FieldBytes,
// far below the limit. Counted by the names' own bytes, 32,768 names of one control byte, each
// written as 8, would make a line of about 288 KiB.
const secretNamesBytes = 32 << 10

// invalidUTF8Bytes is what the line writes for a byte of a name that is not UTF-8: encoding/json,
// which writes the secrets list (slog's JSON handler writes a slice through it), writes U+FFFD in
// its place, as itself (3 bytes) while the toolchain's jsonv2 experiment is on and as the escape
// \ufffd (6) while it is off, so the count asks encoding/json once rather than assume either.
var invalidUTF8Bytes = func() int {
	written, _ := json.Marshal("\xff")
	return len(written) - len(`""`)
}()

// The caller classes a line and the counter name: how the broker established who sent the
// request, which a handler notes once it knows (NoteCaller).
const (
	// CallerPublic is a request to a route that takes no credential, and a request no route
	// took at all (the mux's 404 and 405). It is the class a request has until a handler notes
	// another.
	CallerPublic = "public"
	// CallerUnauthenticated is a request to a route that takes a credential, refused before the
	// credential established a caller: a refusal raised in authentication.
	CallerUnauthenticated = "unauthenticated"
	// CallerLauncher is a machine's launcher, by the id of the launcher credential its proof
	// proved.
	CallerLauncher = "launcher"
	// CallerSession is an enrolled agent session or pod, by its enrollment id.
	CallerSession = "session"
	// CallerAccount is a caller BROKER_API_ACCOUNTS lists, by the name it gives the caller.
	CallerAccount = "account"
	// CallerService is a service logged in with its own ServiceAccount token, by the service and
	// the account it presented.
	CallerService = "service"
	// CallerEdgeListener is an edge listener, by the platform account an edge-listener entry of
	// BROKER_NATS_SERVICES names.
	CallerEdgeListener = "edge-listener"
	// CallerSignIn is a person signed in to the broker's approval page, by their login.
	CallerSignIn = "sign-in"
	// CallerAirlock is a call through the airlock's proxy port, by the grant and the enrollment
	// its credential names.
	CallerAirlock = "airlock"
)

// The outcome label of broker_answers_total: what the answer was.
const (
	outcomeServed      = "served"
	outcomeRefused     = "refused"
	outcomeRateLimited = "rate_limited"
	outcomePending     = "pending"
	outcomeFailed      = "failed"
	// outcomeCancelled is an answer to a caller that had already gone (NoteCallerEnded). It is the
	// word broker_mint_attempts_total uses for the same event, a call whose caller's request
	// ended.
	outcomeCancelled = "cancelled"
)

// The two RFC 8628 poll answers a client is told once an interval while nothing changes: the
// grant's own rate limit, and its person not having decided yet.
const (
	oauthSlowDown             = "slow_down"
	oauthAuthorizationPending = "authorization_pending"
)

// codePattern is a code the line and the counter accept as the answer's: a word the broker or
// its OAuth library chose, never free text. Anything else is recorded as HTTP_<status>, so the
// counter's code label stays a small set.
var codePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)

// NewAnswers registers broker_answers_total on r and answers it, for Middleware, which serves the
// API port, EdgeMiddleware, which serves the edge, and the airlock's proxy port, which count their
// answers on the one counter (Count, CountCarried, CountCallerEnded); its HELP names the three
// ports and the port label the edge's samples alone carry (PortEdge).
func NewAnswers(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_answers_total",
		"Answers of the broker's API port, its edge and its airlock's proxy port, by outcome (served, refused, rate_limited, pending, failed, cancelled), the code the answer named and the caller's class; the edge's answers also carry the label port=edge, which the other two ports' do not.")
}

// recorderKey carries the request's Recorder on its context.
type recorderKey struct{}

// Recorder is one answer's response writer and the facts its record names. It wraps the server's
// writer and carries through what a handler may take it for: Flusher, Hijacker and ReaderFrom,
// and Unwrap for http.ResponseController.
//
// It holds a refusal's body until the handler returns, so it can read the code from it and add
// answer_id to it; every other answer passes straight through.
type Recorder struct {
	http.ResponseWriter
	id string
	// correlation is the caller's X-Correlation-Id, clipped (CorrelationID); empty when it sent
	// none.
	correlation string
	// arrived is when Middleware first saw the request, on the clock it was given, before the mux
	// routed it or any route authenticated its caller (Arrived).
	arrived time.Time

	// mu guards the notes: a handler may note from a goroutine of its own while the answer is
	// being written.
	mu      sync.Mutex
	class   string
	caller  string
	secrets SecretNames
	code    string
	// hint is why the refusal was given where its code alone does not say (NoteHint).
	hint string
	// refusal is what the handler noted of why it refused and whom (NoteRefusal).
	refusal RefusalNote
	// callerEnded is whether the caller went away before the answer (NoteCallerEnded).
	callerEnded bool
	// quiet is whether this answer is counted and writes no refusal line (NoteQuiet).
	quiet bool
	// carried is whether the answer is an upstream's own, carried as it came (NoteCarried).
	carried bool

	// status is the answer's status, 0 until the handler has set one.
	status int
	// holding is whether body is a refusal held back from the server's writer, written on when
	// the handler returns; body keeps a refusal's bytes either way, for the code.
	holding bool
	body    bytes.Buffer
	// port is PortEdge for an answer of the broker's edge (EdgeMiddleware), and empty for one of
	// its API port (Middleware).
	port string
}

// PortEdge is the value of the port field of the edge's refusal lines and of the port label of
// its broker_answers_total samples (EdgeMiddleware). The API port's and the airlock's proxy port's
// lines and samples carry no port, so a filter or an alert that leaves the edge out reads
// port!="edge", which every one of theirs matches.
const PortEdge = "edge"

// EdgeMiddleware is Middleware for the broker's edge, whose callers are anyone on the internet:
// each refusal line it writes names port=edge, each sample it counts carries port="edge", and the
// mux's own 404 and 405 (an answer to a path or a method the edge serves no route for, which a
// scanner sends at its own rate) and the refusals a handler marks NoteQuiet are counted and write
// no line.
func EdgeMiddleware(next http.Handler, answers *metrics.Counter) http.Handler {
	return middleware(next, answers, PortEdge, clock.Real())
}

// Middleware records every answer next writes: it gives the answer its id, counts it on answers
// (nil counts nothing), writes a refusal's line, and adds answer_id to a JSON refusal body that
// does not hold it. The line's route is the Pattern the mux sets on the request it is handed, read
// from the request Middleware hands next, so next is the mux itself: a handler between the two
// that hands the mux a request of its own (r.WithContext) leaves every line's route empty. It
// reads each request's arrival on the wall clock (MiddlewareOn with a nil clock).
func Middleware(next http.Handler, answers *metrics.Counter) http.Handler {
	return MiddlewareOn(next, answers, nil)
}

// MiddlewareOn is Middleware with clk the clock each request's arrival is read on (Arrived): the
// one the port's handlers count a promised answer's time on, nil for clock.Real().
func MiddlewareOn(next http.Handler, answers *metrics.Counter, clk clock.Clock) http.Handler {
	if clk == nil {
		clk = clock.Real()
	}
	return middleware(next, answers, "", clk)
}

// middleware is Middleware for the port port names, "" for the API port and PortEdge for the edge,
// with each arrival read on clk.
func middleware(next http.Handler, answers *metrics.Counter, port string, clk clock.Clock) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &Recorder{ResponseWriter: w, id: NewID(), correlation: CorrelationID(r), arrived: clk.Now(), class: CallerPublic, port: port}
		// The request the mux is handed, whose Pattern names the route once next has returned.
		r = r.WithContext(context.WithValue(r.Context(), recorderKey{}, rec))
		completed := false
		defer func() {
			// A handler that panicked answers nothing net/http will send - it closes the
			// connection or resets the stream - so the answer is counted failed, as the 500 it
			// would have been, and the panic goes on to net/http.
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

// FromContext is the Recorder of the request ctx belongs to, and nil for one Middleware does not
// record. Every method of Recorder takes a nil one and does nothing.
func FromContext(ctx context.Context) *Recorder {
	rec, _ := ctx.Value(recorderKey{}).(*Recorder)
	return rec
}

// FromWriter is the Recorder w is or wraps (through Unwrap, as http.ResponseController reaches a
// writer), and nil when it is none: for a writer that is handed no request, such as the approval
// page's refusals.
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

// ID is the answer's id, which its X-Broker-Answer-Id header carries; empty on a nil Recorder.
func (rec *Recorder) ID() string {
	if rec == nil {
		return ""
	}
	return rec.id
}

// Arrived is when the request reached the broker's code, before its route authenticated its
// caller, on the clock Middleware was given: the moment a handler that promises an answer by a
// time counts that time from, on that same clock, which clk is. On a nil Recorder, a request
// served outside Middleware, it is clk's present, the moment it is asked, so such a request
// counts from there.
func (rec *Recorder) Arrived(clk clock.Clock) time.Time {
	if rec == nil {
		return clk.Now()
	}
	return rec.arrived
}

// NoteCaller names who the broker established sent the request: class, one of the Caller
// constants, and id, that class's identity. The last note wins, so a handler that authenticates
// its own caller notes over what the route's authentication noted.
func (rec *Recorder) NoteCaller(class, id string) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.class, rec.caller = class, id
	rec.mu.Unlock()
}

// NoteSecrets adds names to the secret names the request named, which a refusal's line lists
// (SecretNames).
func (rec *Recorder) NoteSecrets(names ...string) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.secrets.Note(names...)
	rec.mu.Unlock()
}

// NoteQuiet marks this answer as one to count and write no refusal line for: the broker's edge
// marks its gate refusals (the caller's address or body, a grant it does not trade, a person of
// the Workspace), which come before any bucket and so at whatever rate a caller on the internet
// chooses, as the unrouted 404 and 405 there are (unrouted). broker_answers_total still counts
// each with its code and port="edge".
func (rec *Recorder) NoteQuiet() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.quiet = true
	rec.mu.Unlock()
}

// RefusalNote is what a handler knows of a refusal beyond its code, which the refusal's line
// names (NoteRefusal), each field "" where the handler knows none.
type RefusalNote struct {
	// Reason is fixed words of the broker's for why it refused, naming no value the request
	// carried, since an agent reads the line. The line writes it as reason, among the fields
	// before correlation_id, where the airlock's proxy port writes its own reason.
	Reason string
	// Session is the session name the refused request named or was decided under, and Subject
	// who it named as its subject. The line writes them as session and subject, after
	// correlation_id, where the airlock's proxy port writes the session of its grant.
	Session, Subject string
	// Holder is the principal that holds the session name the request was refused, as the broker
	// records it, which the line writes as holder after subject.
	Holder string
}

// NoteRefusal names, for this answer's refusal line, why the handler refused and whom: the token
// route notes it for an invalid_grant (oauth's writeError), and createRequest for a
// REQUEST_PENDING, naming the session_id the request reported. The last note wins. An answer that is
// no refusal, or that writes no line, writes none of it. Session may hold a name the caller chose,
// so the line cuts each field to FieldBytes, as it cuts every text field (ClipFields), and the
// broker's placeholder mask writes a placeholder in any of them as its mark; a reader that hands
// the line to an agent leaves out a session that is not a plain name.
func (rec *Recorder) NoteRefusal(note RefusalNote) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.refusal = note
	rec.mu.Unlock()
}

// fields is the note's fields as a refusal's line writes them: extras, a port's own fields that
// come before correlation_id, with reason after them, and the fields that come after
// correlation_id, session, subject and holder; each only where the note names it.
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

// NoteCarried marks this answer as an upstream's own, carried to the caller as it came: GitHub's
// answer to an App operation the broker made (POST /v1/github/app-operations). The status is the
// upstream's and the broker refused nothing, so a 4xx is not held, gains no answer_id, writes no
// refusal line and is counted served under HTTP_<status>, as the airlock's proxy port counts a
// service's answer (CountCarried). It is noted before the status is written.
func (rec *Recorder) NoteCarried() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.carried = true
	rec.mu.Unlock()
}

// isCarried is whether the handler noted this answer as carried (NoteCarried).
func (rec *Recorder) isCarried() bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.carried
}

// SecretNames is the secret names a request named as a refusal's line lists them: the first of
// them, in the request's order and each cut by Clip, up to secretNamesBytes of names as the line
// writes them (listedBytes), and a count of the names after them. The first name that would pass
// the bound ends the list, so the list is always a prefix of what the request named, and the
// names it leaves out are counted, never kept. Middleware's Recorder notes the names of the API
// port and of the edge, which Middleware serves both, on one, and the airlock's proxy port the
// name its call was handled for, so every port's lines list names by this one rule. The zero
// value has noted none.
type SecretNames struct {
	// listed is the names the line lists, and bytes what the line writes for them.
	listed []string
	bytes  int
	// omitted counts the names noted once the list had ended.
	omitted int
}

// Note adds names to those the request named, in its order.
func (n *SecretNames) Note(names ...string) {
	for _, name := range names {
		if n.omitted == 0 {
			name = Clip(name)
			if written := listedBytes(name); n.bytes+written <= secretNamesBytes {
				n.listed = append(n.listed, name)
				n.bytes += written
				continue
			}
		}
		n.omitted++
	}
}

// listedBytes is the bytes a refusal's line writes for name in its secrets list: name as a JSON
// string, its two quotes included, the comma between two names not. slog's JSON handler writes the
// list, a []string, through encoding/json with HTML escaping off, so this counts by encoding/json's
// escapes, not the ones slog writes a string attribute with: 2 bytes for a quote, a backslash, \b,
// \f, \n, \r and \t; 6 for any other byte below 0x20 (\u00XX) and for U+2028 and U+2029 (\u2028,
// \u2029); invalidUTF8Bytes for a byte that is not UTF-8; and every other byte as itself, the
// HTML characters <, > and & among them.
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

// AppendFields appends to fields, a line's attributes as slog takes them, the attributes that
// name the noted names: secrets, the names listed (an empty list for none); secrets_count, how many
// were noted; and secrets_omitted, how many the list left out, only when it left any out.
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
	// ID is the answer's id, which the answer carries in its X-Broker-Answer-Id header.
	ID string
	// Status is the answer's status, and Code the code it names.
	Status int
	Code   string
	// Method is the request's method, which the line cuts as it cuts every text field (Fields).
	Method string
	// Route is the pattern of the route the mux of the API port or the edge matched, and empty
	// for none.
	Route string
	// CallerClass is one of the Caller constants, and Caller that class's identity.
	CallerClass string
	Caller      string
	// Secrets is the secret names the request named.
	Secrets SecretNames
	// Correlation is the caller's X-Correlation-Id as CorrelationID keeps it, empty for none.
	Correlation string
	// Hint is why the refusal was given where its code alone does not say (Recorder.NoteHint),
	// empty for none.
	Hint string
}

// refusalLineFields is the room Fields makes for a line's attributes, keys and values counted
// alike, before it appends them: the line's own at most, 24 (its seven pairs, the names' three
// pairs, hint's pair and correlation_id's pair), and the most a port adds, the airlock's proxy
// port's 28 (host, reason, path and client_address before correlation_id; issue, ci_check_run_id,
// session, runtime, slot, placeholder_grant, placeholder_sha256_prefix, not_live, ended_at and
// revoked_by after it), so no port's line grows its list. A port that adds more is appended past
// it.
const refusalLineFields = 52

// Fields is the line's attributes as slog takes them, in the one order every port writes:
// answer_id, status, code, method, route, caller_class, caller, the names
// (SecretNames.AppendFields), hint when one was noted, then extras, a port's own fields that come
// before correlation_id, then correlation_id when the caller sent one, then trailing, a port's own
// fields that come after it. The API port names what its handler noted (RefusalNote: reason as an
// extra, session and subject as trailing), the edge names port=edge as an extra beside that, and
// the airlock's proxy port names its host, reason, path and client address as extras, and what it
// knows of the grant and the placeholder the call presented as trailing.
//
// Every text field of the line, extras and trailing included, is cut by Clip here (ClipFields),
// where it enters the line, rather than by each writer: the method, the host and the path are
// the caller's own text, and a reason may quote the host, so a field a writer adds later is cut
// with them. The secret names are a list, which SecretNames bounds.
//
// The list starts at refusalLineFields and grows by append past it, never at a capacity summed
// from the lengths of extras and trailing, whose sum a caller's slices could overflow.
func (l RefusalLine) Fields(extras []any, trailing ...any) []any {
	fields := make([]any, 0, refusalLineFields)
	fields = append(fields,
		"answer_id", l.ID,
		"status", l.Status,
		"code", l.Code,
		"method", l.Method,
		"route", l.Route,
		"caller_class", l.CallerClass,
		"caller", l.Caller,
	)
	fields = l.Secrets.AppendFields(fields)
	if l.Hint != "" {
		fields = append(fields, "hint", l.Hint)
	}
	fields = append(fields, extras...)
	if l.Correlation != "" {
		fields = append(fields, "correlation_id", l.Correlation)
	}
	return ClipFields(append(fields, trailing...))
}

// NoteCode names the code of the refusal about to be written, for a writer whose body names none
// (the approval page's HTML). A code the body names wins over it (refusalCode), and an answer
// outside 400 to 499 is counted under HTTP_<status> whatever was noted: a 500 its writer answered
// in place of the refusal it noted is the 500 it is.
func (rec *Recorder) NoteCode(code string) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.code = code
	rec.mu.Unlock()
}

// NoteHint names why the refusal about to be written was given, where its code alone does not
// say: an OAuth refusal's hint, the sentence its error_description adds to the fixed words of its
// error. The line names it as hint, cut to FieldBytes as every text field is, and names no hint
// for an empty one. A writer notes no credential: an OAuth hint names what to fix and repeats no
// token.
func (rec *Recorder) NoteHint(hint string) {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.hint = hint
	rec.mu.Unlock()
}

// NoteCallerEnded notes that the caller ended the request before the handler owed its answer,
// while the handler waited on its behalf: it closed the connection, by a Ctrl-C, a timeout of its
// own or a front door that cut the call, so nobody reads the answer. The answer is counted
// outcome="cancelled", under the code its status gives, and writes no line, whatever its status.
// A handler notes it only where its request's context ended by cancellation, which on the API
// port is the caller's connection closing alone (cmd/cipherd gives the server no base context to
// cancel, and net/http clears the read deadline before the handler runs), and only before the
// time it promised its answer: a caller that gives up after it, a store that stalled say, is a
// failure the handler logs and counts as one.
func (rec *Recorder) NoteCallerEnded() {
	if rec == nil {
		return
	}
	rec.mu.Lock()
	rec.callerEnded = true
	rec.mu.Unlock()
}

// WriteHeader records the answer's status and sets its id header. A refusal's status is held back
// with its body until the handler returns, but for a carried answer's (NoteCarried); any other goes
// on at once. A 1xx informational answer goes on as it is, and the final status still follows it.
func (rec *Recorder) WriteHeader(status int) {
	switch {
	case rec.status != 0:
		// A second status: the server's writer reports it as superfluous. One for a held refusal
		// is dropped here, since the server's writer has been told no status yet.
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

// ReadFrom keeps the server's own copy for a handler that streams a body with io.Copy, and copies
// a held refusal into what it holds.
func (rec *Recorder) ReadFrom(body io.Reader) (int64, error) {
	if rec.status == 0 {
		rec.WriteHeader(http.StatusOK)
	}
	from, ok := rec.ResponseWriter.(io.ReaderFrom)
	if rec.holding || !ok {
		// Through Write, which holds or passes on, without handing io.Copy this ReadFrom again.
		return io.Copy(writerOnly{rec}, body)
	}
	return from.ReadFrom(body)
}

// writerOnly hides every method of its writer but Write.
type writerOnly struct{ io.Writer }

// Flush sends on what the handler has written, a held refusal included: a handler that flushes is
// streaming, so the rest of its refusal streams through and the line reads its code from what had
// been held.
func (rec *Recorder) Flush() {
	if rec.status == 0 {
		rec.WriteHeader(http.StatusOK)
	}
	rec.release()
	if flusher, ok := rec.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Hijack hands the handler the connection, sending a held refusal on first. A connection taken
// before any status is recorded as the 101 an upgrade is; what the handler writes on it is not
// this answer's.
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

// Unwrap gives http.ResponseController the server's own writer.
func (rec *Recorder) Unwrap() http.ResponseWriter { return rec.ResponseWriter }

// release sends a held refusal on as it stands, its status and what the handler has written of
// its body, and holds nothing more.
func (rec *Recorder) release() {
	if !rec.holding {
		return
	}
	rec.holding = false
	rec.ResponseWriter.WriteHeader(rec.status)
	_, _ = rec.ResponseWriter.Write(rec.body.Bytes())
}

// finish records the answer to r, the request the mux was handed, once the handler has returned:
// its line when it is a refusal, its count, and then a held refusal's status and body, answer_id
// added to a JSON object that names none. The line is written before the body, so whoever reads
// the answer can find its line. An answer whose caller had gone (NoteCallerEnded) writes no line
// and is counted cancelled.
func (rec *Recorder) finish(r *http.Request, answers *metrics.Counter) {
	if rec.status == 0 {
		// A handler that wrote nothing answers 200 with no body, which net/http sends once it
		// returns.
		rec.status = http.StatusOK
		rec.Header().Set(Header, rec.id)
	}
	rec.mu.Lock()
	class, caller, secrets, noted, hint, refused, ended, quiet, carried := rec.class, rec.caller, rec.secrets, rec.code, rec.hint, rec.refusal, rec.callerEnded, rec.quiet, rec.carried
	rec.mu.Unlock()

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
				CallerClass: class, Caller: caller, Secrets: secrets, Correlation: rec.correlation, Hint: hint}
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
	// The handler's length is the body it wrote, which this may have lengthened.
	rec.Header().Del("Content-Length")
	rec.ResponseWriter.WriteHeader(rec.status)
	_, _ = rec.ResponseWriter.Write(body)
}

// Count counts one answer the broker wrote on answers (nil counts nothing): an answer of status
// naming answerCode, which is HTTP_<status> when it names none codePattern accepts, for a caller
// of class. Its outcome is read from the two (outcomeOf). It is the one rule of
// broker_answers_total's labels: Middleware counts by it each answer a handler of the API port or
// of the edge writes but one whose caller had gone (NoteCallerEnded), and the airlock's proxy port
// each answer it writes itself but one of 500 and above whose caller had gone (CountCallerEnded).
// An answer net/http writes before any handler runs is counted by neither.
func Count(answers *metrics.Counter, status int, answerCode, class string) {
	countAt(answers, status, answerCode, class, "")
}

// countAt is Count for the port port names, whose samples carry it as their port label when it
// is not empty (PortEdge).
func countAt(answers *metrics.Counter, status int, answerCode, class, port string) {
	answerCode = countedCode(status, answerCode)
	labels := [][2]string{outcome(outcomeOf(status, answerCode)), code(answerCode), callerClass(class)}
	if port != "" {
		labels = append(labels, portLabel(port))
	}
	answers.Inc(labels...)
}

// labels is a sample's labels for this answer's port: labels, then port when the answer is the
// edge's.
func (rec *Recorder) labels(labels ...[2]string) [][2]string {
	if rec.port != "" {
		labels = append(labels, portLabel(rec.port))
	}
	return labels
}

// unrouted reports whether this is an edge answer the mux wrote itself for a request the edge
// serves no route for: a 404 or a 405 with no route matched, and the 400 the mux answers a request
// whose target is * (such as GET * HTTP/1.1; net/http answers OPTIONS * itself). EdgeMiddleware
// counts such an answer and writes it no line, since anyone on the internet can send it at any
// rate.
func (rec *Recorder) unrouted(r *http.Request) bool {
	return rec.port == PortEdge && r.Pattern == "" &&
		(rec.status == http.StatusNotFound || rec.status == http.StatusMethodNotAllowed || r.RequestURI == "*")
}

// CountCarried counts one answer the broker carried rather than wrote: a call the airlock's
// proxy port forwarded to a service, whose status is the service's own. It is served whatever
// that status is, because the service chose it and the broker refused nothing, and its code is
// HTTP_<status>.
func CountCarried(answers *metrics.Counter, status int, class string) {
	answers.Inc(outcome(outcomeServed), code(httpCode(status)), callerClass(class))
}

// CountCallerEnded counts one answer the broker wrote to a caller that had already gone: outcome
// cancelled, as Middleware counts an answer whose caller ended (NoteCallerEnded), under answerCode,
// which is HTTP_<status> when it names none codePattern accepts, for a caller of class. The
// airlock's proxy port counts by it each answer of 500 and above it writes itself whose request's
// context ended with context.Canceled: a command that closed its connection or ended its request
// before the proxy answered, whom nobody's answer reaches.
func CountCallerEnded(answers *metrics.Counter, status int, answerCode, class string) {
	answers.Inc(outcome(outcomeCancelled), code(countedCode(status, answerCode)), callerClass(class))
}

// countedCode is the code label an answer of status naming answerCode is counted under:
// answerCode, or HTTP_<status> when it names none codePattern accepts.
func countedCode(status int, answerCode string) string {
	if !codePattern.MatchString(answerCode) {
		return httpCode(status)
	}
	return answerCode
}

// The labels of broker_answers_total, in the order every sample names them: outcome, code and
// caller_class on every sample, then port on the edge's alone.
func outcome(value string) [2]string     { return [2]string{"outcome", value} }
func code(value string) [2]string        { return [2]string{"code", value} }
func callerClass(value string) [2]string { return [2]string{"caller_class", value} }
func portLabel(value string) [2]string   { return [2]string{"port", value} }

// refusal reports whether status is a refusal's: 400 to 499.
func refusal(status int) bool { return status >= 400 && status < 500 }

// Refused reports whether an answer of status naming answerCode is a refusal that writes its
// line under RefusalMessage: a status from 400 to 499 but a 429 and the device grant's slow_down
// and authorization_pending, which are counted and not logged (outcomeOf). The airlock's proxy
// port writes its refusal line by it, and the approval page prints the answer id by it.
func Refused(status int, answerCode string) bool {
	return outcomeOf(status, answerCode) == outcomeRefused
}

// outcomeOf is the outcome label of an answer of status naming answerCode.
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

// refusalCode is the code a refusal of status names: its JSON body's `code` member (every API
// refusal, and oauth.WriteRefusal's), else its RFC 6749 `error` member (the OAuth library's
// own), else the code its writer noted (the approval page), else HTTP_<status> (the mux's 404 and
// 405). The first of those the answer has is its code, and one codePattern does not accept is
// HTTP_<status>.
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

// httpCode is the code of an answer that names none.
func httpCode(status int) string { return "HTTP_" + strconv.Itoa(status) }

// jsonObject is body's members when header says it is JSON and it is one JSON object, and nil
// otherwise.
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

// stringMember is the string fields holds under name, and "" for none or for another JSON value.
func stringMember(fields map[string]json.RawMessage, name string) string {
	var value string
	if raw, ok := fields[name]; !ok || json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

// withAnswerID is body, one JSON object, with the member answer_id naming id added after its
// last member: before the closing brace, which is the last one in the body since only white
// space may follow an object.
func withAnswerID(body []byte, id string) []byte {
	end := bytes.LastIndexByte(body, '}')
	// A string always marshals.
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

// NewID is a fresh answer id: 16 random bytes, in hex. Middleware mints one for each answer it
// records, and the airlock's proxy port one for each of its own.
func NewID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

// CorrelationID is the caller's X-Correlation-Id as a refusal's line keeps it: its printable
// ASCII, at most FieldBytes of it. Middleware reads it for the API port and the edge, and the
// airlock's proxy port for its own refusals.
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

// Clip keeps caller-written text of at most FieldBytes as it came, and cuts longer text to its
// first FieldBytes, dropping every invalid UTF-8 run in the bytes it keeps (strings.ToValidUTF8),
// a rune the cut splits among them: what a line written for an answer keeps of each text field
// (ClipFields), a refusal's line of each secret name (SecretNames), and the broker's standard
// logger of the first line of each write to it (logmask.StandardLog).
func Clip(text string) string {
	if len(text) <= FieldBytes {
		return text
	}
	return strings.ToValidUTF8(text[:FieldBytes], "")
}

// ClipFields cuts each text value of fields, a line's attributes as slog takes them, by Clip, in
// place, and answers fields. It is where the caller's text enters a line the broker writes about
// a request: the refusal line of every port (RefusalLine.Fields), the airlock's call line, its
// joined connection's line, its upstream failure line and the line net/http writes through its
// ErrorLog, and the API port's and the approval page's lines that name a form field, an approver
// or a provider's error pass their whole list through it. So each text field - the method, the
// path, the host, a reason or an error that quotes the host or its address, the correlation id,
// and any field a line adds later - is at most FieldBytes, and the line stays under the 262,144
// bytes of one Cloud Logging entry whatever the caller sends. The net/http line passes only its
// error through it; the stack of a recovered panic, the server's own text, is added after the cut
// and kept whole (proxy's slogWriter).
//
// It reads the list as slog does, so that what it cuts is what the line writes: a string is a
// key and the value after it, a string with no value after it is written as the value of
// !BADKEY, and anything else in a key's place - a slog.Attr, or a value of another type, which
// is written under !BADKEY too - is an argument of its own (clipValue).
func ClipFields(fields []any) []any {
	for i := 0; i < len(fields); i++ {
		if _, key := fields[i].(string); key && i+1 < len(fields) {
			i++
		}
		fields[i] = clipValue(fields[i])
	}
	return fields
}

// clipValue is one value of a line as the line writes it, cut to FieldBytes: a string, an error,
// whose text a longer one is written as once cut, and a slog.Attr holding either. A value of any
// other kind, such as the secret names' list, is itself: a list is bounded where it is built
// (SecretNames), and a number or a time is no caller's text.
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
		// An Attr's error is a KindAny the handler writes as its text, as it writes the error
		// above, so both are cut to a string of that text.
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
