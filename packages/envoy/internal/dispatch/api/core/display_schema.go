package core

import (
	"context"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type DisplaySchemaKey struct{}

type DisplaySchemaState struct {
	mu       sync.Mutex
	Schema   pmdoc.Schema `json:"-" dispatch:"private"`
	Pinned   bool         `json:"-" dispatch:"private"`
	accepted bool
	err      error
	keeps    []func()
}

func DisplayState(ctx context.Context) *DisplaySchemaState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(DisplaySchemaKey{}).(*DisplaySchemaState)
	return state
}

func displayFailure(ctx context.Context, err error) {
	if state := DisplayState(ctx); state != nil {
		state.mu.Lock()
		state.err = err
		state.keeps = nil
		state.mu.Unlock()
	}
}

func DisplayError(ctx context.Context) error {
	if state := DisplayState(ctx); state != nil {
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.err
	}
	return nil
}

func underDisplaySchema[T any](ctx context.Context, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	return displayUnderSchema(ctx, false, work)
}

func PrepareDisplayResponse[T any](ctx context.Context, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	return displayUnderSchema(ctx, true, work)
}

func displayUnderSchema[T any](ctx context.Context, response bool, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	parent := DisplayState(ctx)
	if parent != nil && parent.Pinned {
		made, err := work(ctx, parent.Schema)
		return made, parent.Schema, err
	}
	for range 2 {
		schema := pmdoc.ServedSchema()
		state := &DisplaySchemaState{Schema: schema, Pinned: true}
		attempt := context.WithValue(docs.WithCapturedSchema(ctx, schema), DisplaySchemaKey{}, state)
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
			if parent.Schema != (pmdoc.Schema{}) && parent.Schema != schema {
				parent.err = docs.ErrSchemaChangedDuringRead
				parent.keeps = nil
			}
			if parent.err == nil {
				parent.Schema = schema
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

func KeepDisplayAnswer(ctx context.Context, keep func()) {
	state := DisplayState(ctx)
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
		if guarded, ok := w.(*DisplaySchemaWriter); ok {
			KeepDisplayAnswer(guarded.Request.Context(), keep)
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

type DisplaySchemaWriter struct {
	http.ResponseWriter
	Server  *Server             `json:"-" dispatch:"private"`
	Request *http.Request       `json:"-" dispatch:"private"`
	State   *DisplaySchemaState `json:"-" dispatch:"private"`
	began   bool
	failure error
	refused bool
}

func (w *DisplaySchemaWriter) accept() bool {
	if w.refused {
		return false
	}
	w.State.mu.Lock()
	err, keeps := w.State.err, w.State.keeps
	if !w.State.accepted && w.State.Schema != (pmdoc.Schema{}) && w.State.Schema != pmdoc.ServedSchema() {
		err = docs.ErrSchemaChangedDuringRead
	}
	w.State.keeps = nil
	w.State.accepted = err == nil
	w.State.mu.Unlock()
	if err != nil {
		w.failure = err
		w.refused = true
		if w.began {
			panic(http.ErrAbortHandler)
		}
		w.Header().Del("ETag")
		w.Header().Del("Content-Encoding")
		w.Header().Set("Cache-Control", "no-store")
		w.Server.WriteHandlerError(w.ResponseWriter, w.Request, err)
		return false
	}
	for _, keep := range keeps {
		keep()
	}
	return true
}

func (w *DisplaySchemaWriter) WriteHeader(status int) {
	if w.accept() {
		w.began = status >= http.StatusOK
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *DisplaySchemaWriter) Write(body []byte) (int, error) {
	if !w.accept() {
		return len(body), w.failure
	}
	w.began = true
	return w.ResponseWriter.Write(body)
}

func (w *DisplaySchemaWriter) FlushError() error {
	if !w.accept() {
		return w.failure
	}
	w.began = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *DisplaySchemaWriter) Flush() { _ = w.FlushError() }

func (w *DisplaySchemaWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
