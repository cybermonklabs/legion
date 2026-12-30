//go:build testhooks

package testserver

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func NewListedTour(t *testing.T, database *store.Store, request bool, tracer pgx.QueryTracer) *RouteTour {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	mounted := NewRLSServer(t, database, request, TestServerOptions{Tracer: tracer, BrokerTokens: apitest.StubBrokerTokens(t, broker)})
	return &RouteTour{Handler: mounted.Handler, Database: database, Served: mounted.Served, BrokerTokens: broker}
}
