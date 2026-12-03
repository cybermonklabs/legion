package api

// caller_header.go names, on every answer to a request whose credential resolved, the caller that
// credential resolved as: the Dispatch-Caller header (dispatch://INFRA-7293, R2). A client learns
// who it is, and the cut it reads at, from the answer of the read it makes anyway, rather than from
// a GET /api/v2/me of its own first. The header's value is GET /api/v2/me's answer for the same
// credential (meOf), written as an RFC 9651 Dictionary (callerHeaderValue), so the two cannot
// drift. It is on no answer to a request that resolved no credential, or whose credential was
// refused, and it is never kept: the kept list answers (list_answers.go) keep a list's bytes, and
// a keyed write's kept answer (request_keys.go) keeps the headers its handler set on the keyed
// layer's own writer, while this header is set beneath both, on each request's own answer.

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// callerHeader is the header an answer names its caller in.
const callerHeader = "Dispatch-Caller"

// heldCallerKey carries the request's heldCaller, which NameCaller puts on the request and the
// caller's one resolution fills.
type heldCallerKey struct{}

// heldCaller is the caller a request's credential resolved as, which its answer names. The
// resolution that decides the caller fills it where it decides it - optionalActor and
// decideBrokerToken in this package, the routes package's login through HoldSignedInPerson - so
// the answer's writer, outside every layer that resolves, reads what they resolved and resolves
// nothing again: no second lookup of a personal token or a session, and no DPoP proof presented
// twice.
type heldCaller struct {
	// mu guards every field: a socket's heartbeat resolves its caller again on a goroutine of its
	// own (whileCallerResolves) beside the handler's, which reads the holder when it answers.
	mu       sync.Mutex
	resolved bool
	actor    model.Actor
	human    bool
	// line is the request's context inside its access-log line, on a mount whose caller a
	// sign-in outside this package resolves and names on that line alone (holdLinePerson).
	line context.Context
}

// holdCaller records actor (human for a person at a browser), the caller the request ctx carries
// resolved as, on the request's holder, for its answer to name. A context that carries no holder
// - a test's, a background worker's - records nothing.
func holdCaller(ctx context.Context, actor model.Actor, human bool) {
	held, _ := ctx.Value(heldCallerKey{}).(*heldCaller)
	if held == nil {
		return
	}
	held.mu.Lock()
	held.resolved, held.actor, held.human = true, actor, human
	held.mu.Unlock()
}

// HoldSignedInPerson records login, the person a request's sign-in resolved, as the caller its
// answer names, as optionalActor resolves a sign-in (signedInPerson). The routes package's login,
// which resolves the caller of GET /auth/whoami, POST /auth/logout and the GitHub proxy, calls it
// where it names that person on the request's access-log line.
func HoldSignedInPerson(ctx context.Context, login string) {
	holdCaller(ctx, signedInPerson(login), true)
}

// signedInPerson is the caller a person's sign-in resolves as: the person, holding every scope
// (personCredential) and naming no agent that acted for them, and Proven, since the sign-in proved
// the login.
func signedInPerson(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}
}

// holdLinePerson serves next, a mount whose caller a sign-in outside this package resolves, with
// the request's context inside its access-log line on the holder. The document socket is that
// mount: docs.Service admits it by a person's sign-in alone and names that person on the line
// (accesslog.Note) and nowhere this package reads, so the answer names the person the line names
// (heldCaller.value). It resolves nothing itself; it sits just inside the line.
func holdLinePerson(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if held, _ := r.Context().Value(heldCallerKey{}).(*heldCaller); held != nil {
			held.mu.Lock()
			held.line = r.Context()
			held.mu.Unlock()
		}
		next(w, r)
	}
}

// value is the Dispatch-Caller value of the caller held for r, and whether one resolved: the
// caller a resolution recorded, or on a mount holdLinePerson serves, the person its access-log
// line names. r is the request as NameCaller was given it, whose Authorization scheme says whether
// its caller is a broker-issued token (meOf).
func (held *heldCaller) value(r *http.Request) (string, bool) {
	held.mu.Lock()
	actor, human, resolved, line := held.actor, held.human, held.resolved, held.line
	held.mu.Unlock()
	if !resolved && line != nil {
		if kind, login := accesslog.Caller(line); kind == accesslog.KindUser {
			actor, human, resolved = signedInPerson(login), true, true
		}
	}
	if !resolved {
		return "", false
	}
	return callerHeaderValue(meOf(r, actor, human)), true
}

// NameCaller serves handler, the whole chain of a mount that resolves a caller, through the writer
// that names that caller on its answer (callerWriter), with the holder its resolution fills on the
// request. It is outermost of the mount's writers, outside its access-log line, as the Link writer
// of /api/v1 is (linkSuccessor): it sets the header when the status of whichever layer answered is
// written - a refusal after the caller resolved, a keyed replay, a kept list answer, a 304, the
// handler's own - and changes no byte of the body the line counts. register mounts every row of
// the table and both sockets behind it; the routes package mounts its own routes that resolve a
// caller behind it, GET /auth/whoami, POST /auth/logout and the GitHub proxy.
func NameCaller(handler http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &callerWriter{ResponseWriter: w, request: r}
		handler.ServeHTTP(answer, r.WithContext(context.WithValue(r.Context(), heldCallerKey{}, &answer.held)))
	}
}

// callerWriter is the answer's writer that sets Dispatch-Caller when the answer's status is
// written: the moment every layer has resolved whatever it resolves, and the last one at which a
// header can still go out. A socket's upgrade writes its answer on the connection it takes, so
// there the header goes into that answer (Hijack).
type callerWriter struct {
	http.ResponseWriter
	request *http.Request
	// held is the holder the request's resolution fills (heldCaller).
	held heldCaller
	// named is true once the header is decided: the answer's status written, or its connection
	// taken.
	named bool
}

// name sets the header of the answer whose status is being written, once: the held caller's,
// where the request's credential resolved, and none otherwise, so no answer to a request that
// resolved nothing names anyone.
func (w *callerWriter) name() {
	if w.named {
		return
	}
	w.named = true
	if value, resolved := w.held.value(w.request); resolved {
		w.Header()[callerHeader] = []string{value}
		return
	}
	delete(w.Header(), callerHeader)
}

// WriteHeader names the caller on the answer's final status; an informational one (100 Continue)
// carries no header of the answer.
func (w *callerWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.name()
	}
	w.ResponseWriter.WriteHeader(status)
}

// Write names the caller for a handler that writes a body without a status of its own, which
// net/http answers 200 for.
func (w *callerWriter) Write(body []byte) (int, error) {
	w.name()
	return w.ResponseWriter.Write(body)
}

// ReadFrom and Flush are forwarded as successorWriter forwards them, each naming the caller first,
// since each can be the moment the answer's head goes out: a file's bytes are copied with
// ReadFrom, and an event stream flushes.
func (w *callerWriter) ReadFrom(body io.Reader) (int64, error) {
	w.name()
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(w.ResponseWriter, body)
}

func (w *callerWriter) Flush() {
	w.name()
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Hijack serves a socket's upgrade. The upgrader (gorilla/websocket, which the live socket and the
// document service's ygo both use) takes the connection and writes its 101 answer on it in one
// write, reading no header of the writer's, so the connection this hands out adds the caller's
// line to that write (callerConn), as docs' processHeaderWriter adds the process's. A connection
// taken for a request that resolved no caller is handed out as it is.
func (w *callerWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil || w.named {
		return conn, buffered, err
	}
	w.named = true
	value, resolved := w.held.value(w.request)
	if !resolved {
		return conn, buffered, nil
	}
	return &callerConn{Conn: conn, line: []byte(callerHeader + ": " + value + "\r\n")}, buffered, nil
}

// Unwrap gives http.ResponseController the writer beneath, so a handler that moves its
// connection's deadlines reaches it through this wrapper.
func (w *callerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// callerConn is a hijacked connection whose first write, the upgrade's answer, gains line after its
// status line. line is cleared by that write, which the upgrade makes before it hands the
// connection to any other goroutine, so every later write, the socket's frames, passes straight
// through.
type callerConn struct {
	net.Conn
	line []byte
}

func (c *callerConn) Write(p []byte) (int, error) {
	line := c.line
	if line == nil {
		return c.Conn.Write(p)
	}
	c.line = nil
	status := bytes.Index(p, []byte("\r\n"))
	if status < 0 || !bytes.HasPrefix(p, []byte("HTTP/1.1 101 ")) {
		return c.Conn.Write(p)
	}
	status += len("\r\n")
	written, err := c.Conn.Write(slices.Concat(p[:status], line, p[status:]))
	// What was written, counted in p's bytes.
	switch {
	case written <= status:
	case written < status+len(line):
		written = status
	default:
		written -= len(line)
	}
	return written, err
}

// callerHeaderValue is me, GET /api/v2/me's answer, as Dispatch-Caller carries it: an RFC 9651
// Dictionary (section 4.1.2) holding one member per member of the JSON answer, in its order, each
// key the JSON key. A member the JSON answers null is left out. A text is an sf-string, or a
// Display String where it is not printable ASCII (appendSFText); scopes is an Inner List of them,
// () where it holds none; and sign_in_required a Boolean, which the RFC writes as the key alone
// where it is true. No member carries a parameter. A member meV2 gains is a member this writes
// too, or TestEveryAuthenticatedAnswerNamesItsCaller fails naming it.
func callerHeaderValue(me meV2) string {
	field := appendSFText(append(make([]byte, 0, 160), "kind="...), me.Kind)
	for _, member := range [...]struct {
		key   string
		value *string
	}{
		{"person", me.Person}, {"session", me.Session}, {"service", me.Service},
		{"project", me.Project}, {"project_scope", me.ProjectScope},
	} {
		if member.value != nil {
			field = appendSFText(append(append(append(field, ", "...), member.key...), '='), *member.value)
		}
	}
	field = append(field, ", scopes=("...)
	for index, scope := range me.Scopes {
		if index > 0 {
			field = append(field, ' ')
		}
		field = appendSFText(field, scope)
	}
	field = append(field, ')')
	if me.Cut != nil {
		field = appendSFText(append(field, ", cut="...), *me.Cut)
	}
	field = append(field, ", sign_in_required"...)
	if !me.SignInRequired {
		field = append(field, "=?0"...)
	}
	return string(field)
}

// appendSFText appends text as RFC 9651 writes it: an sf-string (section 4.1.6), a backslash
// before each double quote and backslash, where every byte is printable ASCII, and otherwise a
// Display String (section 4.1.11), its UTF-8 written as it is but for a percent sign, a double
// quote and each byte outside printable ASCII, each written as % and two lower-case hex digits.
// A byte that is not UTF-8 ranges as utf8.RuneError, written as U+FFFD, the character
// encoding/json writes for it in GET /api/v2/me's answer.
func appendSFText(field []byte, text string) []byte {
	printable := true
	for index := range len(text) {
		if text[index] < 0x20 || text[index] > 0x7e {
			printable = false
			break
		}
	}
	if printable {
		field = append(field, '"')
		for index := range len(text) {
			if text[index] == '"' || text[index] == '\\' {
				field = append(field, '\\')
			}
			field = append(field, text[index])
		}
		return append(field, '"')
	}
	const lowerHex = "0123456789abcdef"
	field = append(field, '%', '"')
	for _, char := range text {
		var encoded [utf8.UTFMax]byte
		for _, octet := range encoded[:utf8.EncodeRune(encoded[:], char)] {
			if octet < 0x20 || octet > 0x7e || octet == '%' || octet == '"' {
				field = append(field, '%', lowerHex[octet>>4], lowerHex[octet&0x0f])
				continue
			}
			field = append(field, octet)
		}
	}
	return append(field, '"')
}
