package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type retryWriteKey struct{}
type retryWriteFailure struct{ err error }

// HTTP writers report SQL failures through writeHandlerError. Holding only the
// deadlock answer lets an aborted attempt finish its existing rollback path.
func (s *server) retryWrite(w http.ResponseWriter, r *http.Request, writer string, write func(*http.Request, pgx.Tx)) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	err = store.RetryDeadlock(r.Context(), pool, writer, func(tx pgx.Tx) error {
		failure := &retryWriteFailure{}
		attempt := r.WithContext(context.WithValue(r.Context(), retryWriteKey{}, failure))
		write(attempt, tx)
		return failure.err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func deferDeadlockAnswer(r *http.Request, err error) bool {
	if r == nil {
		return false
	}
	failure, ok := r.Context().Value(retryWriteKey{}).(*retryWriteFailure)
	if !ok {
		return false
	}
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "40P01" {
		return false
	}
	failure.err = err
	return true
}

func retryWriteResult[T any](ctx context.Context, pool *store.Pool, writer string, write func(pgx.Tx) (T, error)) (T, error) {
	var result T
	err := store.RetryDeadlock(ctx, pool, writer, func(tx pgx.Tx) error {
		var err error
		result, err = write(tx)
		return err
	})
	return result, err
}
