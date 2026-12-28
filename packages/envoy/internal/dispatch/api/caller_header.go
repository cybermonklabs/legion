package api

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const callerHeader = "Dispatch-Caller"

type heldCallerKey struct{}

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

// HoldSignedInPerson retains a successful foreground sign-in even when a later lookup fails.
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

func callerAllowsNotModified(r *http.Request) bool {
	if r.Header.Get("Authorization") == "" && r.Header.Get("Cookie") == "" &&
		r.Header.Get(identity.UserHeader) == "" && r.Header.Get(identity.IAPAssertionHeader) == "" {
		return true
	}
	held, _ := r.Context().Value(heldCallerKey{}).(*heldCaller)
	if held == nil {
		return true
	}
	held.guard.Lock()
	resolved := held.resolved
	held.guard.Unlock()
	return resolved
}

// NameCaller names the request's resolved caller without changing response bodies.
// It must wrap all response writers so cached bodies and refusals use the current resolution.
// Its cache policy must revalidate caller metadata even when the same credential's scopes change.
// A refused read is not stored, so none is served again under its own ETag. A refused write is only
// revalidated: a cache answers no later read from it, and a browser test that reads a refused
// write's body lost it in some runs with no-store and in none without.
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

func (w *callerWriter) name(status int) {
	if w.named {
		return
	}
	w.named = true
	header := w.Header()
	fields := [...]string{"Authorization", "Cookie", identity.UserHeader, identity.IAPAssertionHeader}
	var varied [len(fields)]bool
	for _, line := range header.Values("Vary") {
		for member := range strings.SplitSeq(line, ",") {
			member = strings.TrimSpace(member)
			for index, field := range fields {
				if strings.EqualFold(member, field) {
					varied[index] = true
				}
			}
		}
	}
	for index, field := range fields {
		if !varied[index] {
			header.Add("Vary", field)
		}
	}
	value, resolved := w.held.value(w.request)
	if !resolved {
		delete(header, callerHeader)
		return
	}
	header[callerHeader] = []string{value}
	for _, line := range header.Values("Cache-Control") {
		for directive := range strings.SplitSeq(line, ",") {
			name, _, _ := strings.Cut(directive, "=")
			if strings.EqualFold(strings.TrimSpace(name), "no-store") {
				return
			}
		}
	}
	policy := taggedAnswerCacheControl
	if status >= http.StatusBadRequest && (w.request.Method == http.MethodGet || w.request.Method == http.MethodHead) {
		policy = "private, no-store"
	}
	header.Set("Cache-Control", policy)
}

func (w *callerWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.name(status)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *callerWriter) Write(body []byte) (int, error) {
	w.name(http.StatusOK)
	return w.ResponseWriter.Write(body)
}

func (w *callerWriter) ReadFrom(body io.Reader) (int64, error) {
	w.name(http.StatusOK)
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(w.ResponseWriter, body)
}

func (w *callerWriter) FlushError() error {
	w.name(http.StatusOK)
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *callerWriter) Flush() {
	_ = w.FlushError()
}

// Hijack serves a socket's upgrade. The upgrader (gorilla/websocket, which the live socket and the
// document service's ygo both use) takes the connection and writes its 101 answer on it in one
// write, reading no header of the writer's, so the connection this hands out adds the caller's
// line to that write (docs.UpgradeLineConn), as docs' upgradeHeaderWriter adds the process's. A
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
