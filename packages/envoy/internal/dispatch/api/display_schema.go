package api

import (
	"context"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type displaySchemaKey struct{}

type displaySchemaState struct {
	mu       sync.Mutex
	schema   pmdoc.Schema
	pinned   bool
	accepted bool
	err      error
	keeps    []func()
}

func displayState(ctx context.Context) *displaySchemaState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(displaySchemaKey{}).(*displaySchemaState)
	return state
}

func displayFailure(ctx context.Context, err error) {
	if state := displayState(ctx); state != nil {
		state.mu.Lock()
		state.err = err
		state.keeps = nil
		state.mu.Unlock()
	}
}

func displayError(ctx context.Context) error {
	if state := displayState(ctx); state != nil {
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.err
	}
	return nil
}

func underDisplaySchema[T any](ctx context.Context, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	return displayUnderSchema(ctx, false, work)
}

func prepareDisplayResponse[T any](ctx context.Context, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	return displayUnderSchema(ctx, true, work)
}

func displayUnderSchema[T any](ctx context.Context, response bool, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	parent := displayState(ctx)
	if parent != nil && parent.pinned {
		made, err := work(ctx, parent.schema)
		return made, parent.schema, err
	}
	for range 2 {
		schema := pmdoc.ServedSchema()
		state := &displaySchemaState{schema: schema, pinned: true}
		attempt := context.WithValue(docs.WithCapturedSchema(ctx, schema), displaySchemaKey{}, state)
		made, err := work(attempt, schema)
		if pmdoc.ServedSchema() != schema {
			continue
		}
		state.mu.Lock()
		failure, keeps := state.err, state.keeps
		state.keeps = nil
		state.mu.Unlock()
		if failure != nil {
			err = failure
		}
		if err != nil {
			var zero T
			return zero, schema, err
		}
		if parent == nil {
			for _, keep := range keeps {
				keep()
			}
		} else {
			parent.mu.Lock()
			if parent.schema != (pmdoc.Schema{}) && parent.schema != schema {
				parent.err = docs.ErrSchemaChangedDuringRead
				parent.keeps = nil
			}
			if parent.err == nil {
				parent.schema = schema
				parent.keeps = append(parent.keeps, keeps...)
				parent.accepted = response
			}
			parent.mu.Unlock()
		}
		return made, schema, nil
	}
	displayFailure(ctx, pmdoc.ErrSchemaChangedTwice)
	var zero T
	return zero, pmdoc.Schema{}, pmdoc.ErrSchemaChangedTwice
}

func keepDisplayAnswer(ctx context.Context, keep func()) {
	state := displayState(ctx)
	if state == nil {
		keep()
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.err == nil {
		state.keeps = append(state.keeps, keep)
	}
}

func keepDisplayResponse(w http.ResponseWriter, keep func()) {
	for {
		if guarded, ok := w.(*displaySchemaWriter); ok {
			keepDisplayAnswer(guarded.request.Context(), keep)
			return
		}
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			keep()
			return
		}
		w = wrapped.Unwrap()
	}
}

func (s *server) guardDisplayAnswer(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		state := &displaySchemaState{}
		r = r.WithContext(context.WithValue(r.Context(), displaySchemaKey{}, state))
		answer := &displaySchemaWriter{ResponseWriter: w, server: s, request: r, state: state}
		handler(answer, r)
	}
}

type displaySchemaWriter struct {
	http.ResponseWriter
	server  *server
	request *http.Request
	state   *displaySchemaState
	began   bool
	failure error
	refused bool
}

func (w *displaySchemaWriter) accept() bool {
	if w.refused {
		return false
	}
	w.state.mu.Lock()
	err, keeps := w.state.err, w.state.keeps
	if !w.state.accepted && w.state.schema != (pmdoc.Schema{}) && w.state.schema != pmdoc.ServedSchema() {
		err = docs.ErrSchemaChangedDuringRead
	}
	w.state.keeps = nil
	w.state.accepted = err == nil
	w.state.mu.Unlock()
	if err != nil {
		w.failure = err
		w.refused = true
		if w.began {
			panic(http.ErrAbortHandler)
		}
		w.Header().Del("ETag")
		w.Header().Del("Content-Encoding")
		w.Header().Set("Cache-Control", "no-store")
		w.server.writeHandlerError(w.ResponseWriter, w.request, err)
		return false
	}
	for _, keep := range keeps {
		keep()
	}
	return true
}

func (w *displaySchemaWriter) WriteHeader(status int) {
	if w.accept() {
		w.began = status >= http.StatusOK
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *displaySchemaWriter) Write(body []byte) (int, error) {
	if !w.accept() {
		return len(body), w.failure
	}
	w.began = true
	return w.ResponseWriter.Write(body)
}

func (w *displaySchemaWriter) FlushError() error {
	if !w.accept() {
		return w.failure
	}
	w.began = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *displaySchemaWriter) Flush() { _ = w.FlushError() }

func (w *displaySchemaWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
