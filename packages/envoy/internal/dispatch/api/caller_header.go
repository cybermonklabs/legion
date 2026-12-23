package api

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const callerHeader = "Dispatch-Caller"

type heldCallerKey struct{}

// decideBrokerToken and the document socket's credential rule (refuseDocumentSocketCredential) in
type heldCaller struct {
	guard    sync.Mutex
	resolved bool
	actor    model.Actor
	human    bool
}

func holdCaller(ctx context.Context, actor model.Actor, human bool) {
	held, _ := ctx.Value(heldCallerKey{}).(*heldCaller)
	if held == nil {
		return
	}
	held.guard.Lock()
	held.resolved, held.actor, held.human = true, actor, human
	held.guard.Unlock()
}

// HoldSignedInPerson records login, the person a request's sign-in resolved, as the caller its
// answer names, as optionalActor resolves a sign-in (signedInPerson). The routes package calls it
// where it names that person on the request's access-log line: in its login, which resolves the
// caller of POST /auth/logout, the RUM forward and the GitHub proxy, and in GET /auth/whoami and
// the GitHub link's start and completion.
func HoldSignedInPerson(ctx context.Context, login string) {
	holdCaller(ctx, signedInPerson(login), true)
}

func signedInPerson(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true}
}

func (held *heldCaller) value(r *http.Request) (string, bool) {
	held.guard.Lock()
	actor, human, resolved := held.actor, held.human, held.resolved
	held.guard.Unlock()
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
// caller behind it, GET /auth/whoami, POST /auth/logout, the RUM forward, the GitHub link's start
// and completion and the GitHub proxy.
func NameCaller(handler http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &callerWriter{ResponseWriter: w, request: r}
		handler.ServeHTTP(answer, r.WithContext(context.WithValue(r.Context(), heldCallerKey{}, &answer.held)))
	}
}

type callerWriter struct {
	http.ResponseWriter
	request *http.Request
	held    heldCaller
	named   bool
}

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
// line to that write (docs.UpgradeLineConn), as docs' processHeaderWriter adds the process's. A
// connection taken for a request that resolved no caller is handed out as it is.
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
	return docs.UpgradeLineConn(conn, []byte(callerHeader+": "+value+"\r\n")), buffered, nil
}

// Unwrap gives http.ResponseController the writer beneath, so a handler that moves its
// connection's deadlines reaches it through this wrapper.
func (w *callerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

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
