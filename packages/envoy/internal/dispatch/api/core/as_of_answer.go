package core

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

type PastAnswer struct {
	http.ResponseWriter
	Route    string                      `json:"-" dispatch:"private"`
	Absent   []asof.AbsentField          `json:"-" dispatch:"private"`
	Cut      asof.Cut                    `json:"-" dispatch:"private"`
	Misnamed func(route, problem string) `json:"-" dispatch:"private"`
	req      *http.Request

	mu               sync.Mutex
	members          []string
	decided          bool
	refused          bool
	held             *bytes.Buffer
	status           int
	answeredInternal bool
}

func (a *PastAnswer) Serve(r *http.Request, next http.HandlerFunc) {
	a.req = r
	ctx := asof.WithLeaver(asof.WithCut(r.Context(), a.Cut), a.leave)
	NoteReadShape(ctx, ReadShape{})
	next(a, r.WithContext(context.WithValue(ctx, pastAnswerKey{}, a)))
	a.finish()
}

type pastAnswerKey struct{}

func sentAtTheCut(ctx context.Context, body []byte) ([]byte, error) {
	answer, held := ctx.Value(pastAnswerKey{}).(*PastAnswer)
	if !held {
		return body, nil
	}
	answer.mu.Lock()
	members := answer.members
	answer.mu.Unlock()
	return asof.OmitAbsent(body, members)
}

func (a *PastAnswer) leave(members []string) {
	a.mu.Lock()
	decided := a.decided
	if decided {
		a.refused = true
	} else {
		a.members = append(a.members, members...)
	}
	a.mu.Unlock()
	if decided {
		a.Misnamed(a.Route, "it leaves out "+strings.Join(members, ", ")+" after it wrote the answer's status")
	}
}

var refusedAnswerHeaders = []string{
	contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader,
	contracts.DispatchDocumentRetiredHeader,
	"Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Length", "ETag",
}

func (a *PastAnswer) refuse() {
	a.mu.Lock()
	a.refused = true
	a.mu.Unlock()
	a.answeredInternal = true
	header := a.Header()
	for _, name := range refusedAnswerHeaders {
		header.Del(name)
	}
	WriteError(a.ResponseWriter, a.req, apicode.InternalError, "internal server error")
}

func (a *PastAnswer) isRefused() bool {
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
func (a *PastAnswer) WriteHeader(status int) {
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
	if err := asof.WriteHeaders(a.Header(), a.Route, a.Absent, a.Cut, members); err != nil {
		a.Misnamed(a.Route, err.Error())
		a.refuse()
		return
	}
	if len(members) == 0 || status == http.StatusNotModified || status == http.StatusNoContent {
		a.ResponseWriter.WriteHeader(status)
		return
	}
	a.status, a.held = status, &bytes.Buffer{}
}

func (a *PastAnswer) start() {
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
func (a *PastAnswer) Write(body []byte) (int, error) {
	a.start()
	if a.isRefused() {
		return len(body), nil
	}
	if a.held != nil {
		return a.held.Write(body)
	}
	if AnswerNamesNoType(a.Header(), http.StatusOK) {
		a.Header().Set("Content-Type", "application/octet-stream")
	}
	return a.ResponseWriter.Write(body)
}

// ReadFrom keeps the server's own copy for a body written as it goes (a document version's bytes,
// which leave out no member). Once the answer is refused it reads the body and drops it.
func (a *PastAnswer) ReadFrom(body io.Reader) (int64, error) {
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
	return io.Copy(WriteOnly{a.ResponseWriter}, body)
}

// FlushError sends what the answer has so far and returns the inner writer's error, unless it is
// held or refused: a held body goes out whole, once its members are taken out, and a refused
// answer sends none of the handler's body.
func (a *PastAnswer) FlushError() error {
	a.start()
	if a.held != nil || a.isRefused() {
		return nil
	}
	return http.NewResponseController(a.ResponseWriter).Flush()
}

// Flush sends what the answer has so far, unless it is held or refused: a held body goes out
// whole, once its members are taken out, and a refused answer sends none of the handler's body.
func (a *PastAnswer) Flush() {
	_ = a.FlushError()
}

// Unwrap gives http.ResponseController the server's own writer.
func (a *PastAnswer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *PastAnswer) finish() {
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
		a.Misnamed(a.Route, err.Error())
		a.refuse()
		return
	}
	a.Header().Del("Content-Length")
	if AnswerNamesNoType(a.Header(), a.status) {
		a.Header().Set("Content-Type", "application/octet-stream")
	}
	a.ResponseWriter.WriteHeader(a.status)
	if _, err := a.ResponseWriter.Write(body); err != nil {
		slog.Warn("dispatch: write a past-time answer failed", "route", a.Route, "error", err)
	}
}
