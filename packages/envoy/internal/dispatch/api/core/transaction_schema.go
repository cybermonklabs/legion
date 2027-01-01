package core

import (
	"bytes"
	"context"
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type decodedWriteSchemaKey struct{}

func DecodedWriteSchema(r *http.Request) bool {
	held, _ := r.Context().Value(decodedWriteSchemaKey{}).(bool)
	return held
}

type SchemaAnswer struct {
	request    http.ResponseWriter
	header     http.Header
	status     int
	body       bytes.Buffer
	json       any
	holdsJSON  bool
	refusal    string
	code       apicode.Code
	callStatus int
}

func (answer *SchemaAnswer) Header() http.Header { return answer.header }

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the request's own writer.
func (answer *SchemaAnswer) Unwrap() http.ResponseWriter { return answer.request }

// HoldRefusal keeps the name of the refusal the step wrote, so that it implements
// accesslog.RefusalHolder: only the answer that goes out names it on the request's line.
func (answer *SchemaAnswer) HoldRefusal(name string) { answer.refusal = name }

// RecordRefusalCode keeps the code of the refusal the step wrote, so that it implements
// apirefusal.CodeRecorder: only the answer that goes out hands its code to the request's writer.
func (answer *SchemaAnswer) RecordRefusalCode(code apicode.Code, callStatus int) {
	answer.code, answer.callStatus = code, callStatus
}

func (answer *SchemaAnswer) WriteHeader(status int) {
	if answer.status == 0 {
		answer.status = status
	}
}

func (answer *SchemaAnswer) Write(body []byte) (int, error) {
	answer.WriteHeader(http.StatusOK)
	return answer.body.Write(body)
}

func (answer *SchemaAnswer) WriteJSON(status int, body any) {
	if answer.status != 0 {
		return
	}
	answer.status, answer.json, answer.holdsJSON = status, body, true
}

func UnderDecodedWriteSchema[T any](s *Server, w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request) T) T {
	type attempted struct {
		answer *SchemaAnswer
		value  T
	}
	made, err := docs.UnderTransactionSchema(r.Context(), func(ctx context.Context) (attempted, error) {
		answer := &SchemaAnswer{request: w, header: w.Header().Clone()}
		ctx = context.WithValue(ctx, decodedWriteSchemaKey{}, true)
		value := step(answer, r.WithContext(ctx))
		if s.DecodedWriteStepped != nil {
			s.DecodedWriteStepped()
		}
		staged := attempted{answer: answer, value: value}
		if answer.code == apicode.StaleEpoch {
			return staged, store.ErrFenceRefused
		}
		return staged, nil
	})
	if err != nil && !errors.Is(err, store.ErrFenceRefused) {
		s.WriteHandlerError(w, r, err)
		var zero T
		return zero
	}
	for name := range w.Header() {
		delete(w.Header(), name)
	}
	for name, values := range made.answer.header {
		w.Header()[name] = values
	}
	if made.answer.refusal != "" {
		accesslog.NoteRefusal(w, made.answer.refusal)
	}
	if !made.answer.code.IsZero() {
		apirefusal.RecordCode(w, made.answer.code, made.answer.callStatus)
	}
	if made.answer.holdsJSON {
		WriteJSON(w, made.answer.status, made.answer.json)
	} else if made.answer.status != 0 {
		w.WriteHeader(made.answer.status)
		_, _ = w.Write(made.answer.body.Bytes())
	}
	return made.value
}

func (s *Server) UnderDecodedWriteSchema(w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request)) {
	UnderDecodedWriteSchema(s, w, r, func(w http.ResponseWriter, r *http.Request) struct{} {
		step(w, r)
		return struct{}{}
	})
}
