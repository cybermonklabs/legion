package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

type pastAnswerKey struct{}

type pastAnswer struct {
	http.ResponseWriter
	route    string
	absent   []asof.AbsentField
	cut      asof.Cut
	req      *http.Request
	misnamed func(route string, err error)

	mu               sync.Mutex
	members          []string
	decided          bool
	refused          bool
	held             *bytes.Buffer
	status           int
	answeredInternal bool
}

func serveAtCut(w http.ResponseWriter, r *http.Request, route string, absent []asof.AbsentField, cut asof.Cut, source accesslog.CutSource, next http.HandlerFunc) {
	accesslog.NoteCut(r.Context(), source)
	(&pastAnswer{ResponseWriter: w, route: route, absent: absent, cut: cut, misnamed: misnamedAbsent}).serve(r, next)
}

func (a *pastAnswer) serve(r *http.Request, next http.HandlerFunc) {
	a.req = r
	ctx := context.WithValue(asof.WithCut(r.Context(), a.cut), pastAnswerKey{}, a)
	noteReadShape(ctx, readShape{})
	next(a, r.WithContext(ctx))
	a.finish()
}

func leaveOut(ctx context.Context, members ...string) {
	answer, _ := ctx.Value(pastAnswerKey{}).(*pastAnswer)
	if answer == nil {
		return
	}
	answer.leave(members)
}

func (a *pastAnswer) leave(members []string) {
	a.mu.Lock()
	decided := a.decided
	if decided {
		a.refused = true
	} else {
		a.members = append(a.members, members...)
	}
	a.mu.Unlock()
	if decided {
		a.misnamed(a.route, fmt.Errorf("it leaves out %s after it wrote the answer's status", strings.Join(members, ", ")))
	}
}

func misnamedAbsent(route string, err error) {
	if misnamedAbsentPanics {
		panic("dispatch: the past-time answer of " + route + " is wrong: " + err.Error())
	}
	logMisnamedAbsent(route, err)
}

func logMisnamedAbsent(route string, err error) {
	slog.Error("dispatch: a past-time answer names what it may not leave out; it is refused 500 with none of its body",
		append([]any{"route", route}, apirefusal.LogFields(err)...)...)
}

var misnamedAbsentPanics bool

// PanicOnMisnamedAbsentForTest makes a misnamed past-time answer panic rather than log and
// refuse the answer. A linking test binary calls it from its TestMain, or from an external test
// package's init where its TestMain cannot import api, before tests or server copies run.
func PanicOnMisnamedAbsentForTest() { misnamedAbsentPanics = true }

var refusedAnswerHeaders = []string{
	contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader,
	contracts.DispatchDocumentRetiredHeader,
	"Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Length", "ETag",
}

func (a *pastAnswer) refuse() {
	a.mu.Lock()
	a.refused = true
	a.mu.Unlock()
	a.answeredInternal = true
	header := a.Header()
	for _, name := range refusedAnswerHeaders {
		header.Del(name)
	}
	writeError(a.ResponseWriter, a.req, apicode.InternalError, "internal server error")
}

func (a *pastAnswer) isRefused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refused
}

func isAnswer(status int) bool {
	return status/100 == 2 || status == http.StatusNotModified
}

// WriteHeader decides the answer: for an answer it writes the headers of a past-time answer and,
// when members are left out, holds the status until finish; a refusal and an informational status
// go out as they are. An answer that leaves out a member the route's list does not hold is refused
// 500 (refuse).
func (a *pastAnswer) WriteHeader(status int) {
	if status < http.StatusOK {
		a.ResponseWriter.WriteHeader(status)
		return
	}
	a.mu.Lock()
	if a.decided {
		refused := a.refused
		a.mu.Unlock()
		if a.held == nil && !refused {
			a.ResponseWriter.WriteHeader(status)
		}
		return
	}
	a.decided = true
	members := a.members
	a.mu.Unlock()
	if !isAnswer(status) {
		a.ResponseWriter.WriteHeader(status)
		return
	}
	if err := asof.WriteHeaders(a.Header(), a.route, a.absent, a.cut, members); err != nil {
		a.misnamed(a.route, err)
		a.refuse()
		return
	}
	if len(members) == 0 || status == http.StatusNotModified || status == http.StatusNoContent {
		a.ResponseWriter.WriteHeader(status)
		return
	}
	a.status, a.held = status, &bytes.Buffer{}
}

func (a *pastAnswer) start() {
	a.mu.Lock()
	decided := a.decided
	a.mu.Unlock()
	if !decided {
		a.WriteHeader(http.StatusOK)
	}
}

// Write writes the body, or holds it while members are to be taken out of it, or drops it once
// the answer is refused. The media type is named here, on this writer, where the handler named
// none (answerNamesNoType says why in this function and not in a helper).
func (a *pastAnswer) Write(body []byte) (int, error) {
	a.start()
	if a.isRefused() {
		return len(body), nil
	}
	if a.held != nil {
		return a.held.Write(body)
	}
	if answerNamesNoType(a.Header(), http.StatusOK) {
		a.Header().Set("Content-Type", "application/octet-stream")
	}
	return a.ResponseWriter.Write(body)
}

// ReadFrom keeps the server's own copy for a body written as it goes (a document version's bytes,
// which leave out no member). Once the answer is refused it reads the body and drops it.
func (a *pastAnswer) ReadFrom(body io.Reader) (int64, error) {
	a.start()
	if a.isRefused() {
		return io.Copy(io.Discard, body)
	}
	if a.held != nil {
		return a.held.ReadFrom(body)
	}
	if from, ok := a.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(writeOnly{a.ResponseWriter}, body)
}

// FlushError sends what the answer has so far and returns the inner writer's error, unless it is
// held or refused: a held body goes out whole, once its members are taken out, and a refused
// answer sends none of the handler's body.
func (a *pastAnswer) FlushError() error {
	a.start()
	if a.held != nil || a.isRefused() {
		return nil
	}
	return http.NewResponseController(a.ResponseWriter).Flush()
}

// Flush sends what the answer has so far, unless it is held or refused: a held body goes out
// whole, once its members are taken out, and a refused answer sends none of the handler's body.
func (a *pastAnswer) Flush() {
	_ = a.FlushError()
}

// Unwrap gives http.ResponseController the server's own writer.
func (a *pastAnswer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *pastAnswer) finish() {
	a.start()
	switch {
	case a.answeredInternal:
		return
	case a.isRefused():
		if a.held == nil {
			panic(http.ErrAbortHandler)
		}
		a.refuse()
		return
	case a.held == nil:
		return
	}
	body, err := asof.OmitAbsent(a.held.Bytes(), a.members)
	if err != nil {
		a.misnamed(a.route, err)
		a.refuse()
		return
	}
	a.Header().Del("Content-Length")
	if answerNamesNoType(a.Header(), a.status) {
		a.Header().Set("Content-Type", "application/octet-stream")
	}
	a.ResponseWriter.WriteHeader(a.status)
	if _, err := a.ResponseWriter.Write(body); err != nil {
		slog.Warn("dispatch: write a past-time answer failed", "route", a.route, "error", err)
	}
}
