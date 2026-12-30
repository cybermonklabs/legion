package core

import (
	"bytes"
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

type decodedWriteSchemaKey struct{}

func DecodedWriteSchema(r *http.Request) bool {
	held, _ := r.Context().Value(decodedWriteSchemaKey{}).(bool)
	return held
}

type SchemaAnswer struct {
	request   http.ResponseWriter
	header    http.Header
	status    int
	body      bytes.Buffer
	json      any
	holdsJSON bool
}

func (answer *SchemaAnswer) Header() http.Header { return answer.header }

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the request's own writer.
func (answer *SchemaAnswer) Unwrap() http.ResponseWriter { return answer.request }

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
		return attempted{answer: answer, value: value}, nil
	})
	if err != nil {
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
