//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func PooledDocumentHandlerWith(
	t *testing.T,
	maxConns int32,
	deps docs.Deps,
	wrap func(*docs.Service) docs.API,
) (http.Handler, *docs.Service, *store.Store) {
	t.Helper()
	var service *docs.Service
	handler, database := NewInteractionHandler(t, func(database *store.Store) docs.API {
		config := database.Pool.Config().Copy()
		config.MaxConns = maxConns
		database.Pool.Close()
		pool, err := pgxpool.NewWithConfig(context.Background(), config)
		if err != nil {
			t.Fatalf("open test pool: %v", err)
		}
		database.Pool = store.NewPool(pool)
		testcleanup.Add(t, pool.Close)
		deps.Store = database
		service = docs.New(deps)
		testcleanup.Add(t, func() {
			if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		})
		if wrap != nil {
			return wrap(service)
		}
		return service
	})
	return handler, service, database
}
