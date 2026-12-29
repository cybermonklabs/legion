package api

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const readAttempts = 5

var (
	errGrantsChanged      = errors.New("api: the caller's grants changed between the gates of this read and its snapshot, so it starts again")
	errGrantsKeepChanging = errors.New("api: the caller's grants changed between the gates and the snapshot of every attempt of this read")
)

var observeSnapshotOnceBegan func(ctx context.Context)

type readAttempt struct {
	mu                 sync.Mutex
	began, again, last bool
}

type readAttemptKey struct{}

func readAttemptOf(ctx context.Context) *readAttempt {
	attempt, _ := ctx.Value(readAttemptKey{}).(*readAttempt)
	return attempt
}

func withoutReadAttempt(ctx context.Context) context.Context {
	return context.WithValue(ctx, readAttemptKey{}, (*readAttempt)(nil))
}

func (s *server) readAgainWhereGrantsChanged(pattern string, next http.HandlerFunc) http.HandlerFunc {
	wildcards := PatternWildcards(pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if readAttemptOf(r.Context()) != nil {
			next(w, r)
			return
		}
		header, sent := w.Header().Clone(), make([]string, len(wildcards))
		for i, wildcard := range wildcards {
			sent[i] = r.PathValue(wildcard)
		}
		for number := range readAttempts {
			attempt := &readAttempt{last: number == readAttempts-1}
			next(&readAttemptWriter{ResponseWriter: w, attempt: attempt}, r.WithContext(context.WithValue(r.Context(), readAttemptKey{}, attempt)))
			if attempt.answers() {
				return
			}
			clear(w.Header())
			maps.Copy(w.Header(), header)
			for i, wildcard := range wildcards {
				r.SetPathValue(wildcard, sent[i])
			}
			dropSuccessorValues(r)
		}
		s.writeHandlerError(w, r, errGrantsKeepChanging)
	}
}

func refuseChangedGrants(ctx context.Context, gates, snapshot model.Viewer) error {
	attempt := readAttemptOf(ctx)
	if attempt == nil {
		return nil
	}
	attempt.mu.Lock()
	defer attempt.mu.Unlock()
	if attempt.began {
		if observeSnapshotOnceBegan != nil {
			observeSnapshotOnceBegan(ctx)
		}
		return nil
	}
	if sameViewer(gates, snapshot) {
		return nil
	}
	attempt.again = true
	return errGrantsChanged
}

func startsAgain(ctx context.Context) bool {
	attempt := readAttemptOf(ctx)
	if attempt == nil {
		return false
	}
	attempt.mu.Lock()
	defer attempt.mu.Unlock()
	return attempt.again
}

func answeredByALaterAttempt(ctx context.Context) bool {
	return startsAgain(ctx) && !readAttemptOf(ctx).last
}

func (a *readAttempt) answers() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.began = !a.again
	return a.began
}

type readAttemptWriter struct {
	http.ResponseWriter
	attempt *readAttempt
}

func (w *readAttemptWriter) WriteHeader(status int) {
	if w.attempt.answers() {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *readAttemptWriter) Write(body []byte) (int, error) {
	if !w.attempt.answers() {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}

func (w *readAttemptWriter) ReadFrom(body io.Reader) (int64, error) {
	if !w.attempt.answers() {
		return io.Copy(io.Discard, body)
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(writeOnly{w.ResponseWriter}, body)
}

func (w *readAttemptWriter) Flush() { _ = w.FlushError() }

func (w *readAttemptWriter) FlushError() error {
	if !w.attempt.answers() {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the writer below.
func (w *readAttemptWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func sameViewer(a, b model.Viewer) bool {
	return a.Person == b.Person && a.Session == b.Session && a.HeldTo == b.HeldTo &&
		a.Restricted == b.Restricted && a.Open == b.Open && a.All == b.All && a.AnyPrivate == b.AnyPrivate &&
		slices.Equal(a.Sees, b.Sees) && slices.Equal(a.Lists, b.Lists)
}
