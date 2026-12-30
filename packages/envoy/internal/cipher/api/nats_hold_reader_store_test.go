package api_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
)

func TestHoldReaderNeedsTheTransactionalStore(t *testing.T) {
	for _, hold := range []api.NATSHold{
		{Readers: []identity.Account{ofGoogle(holdGoogleReader)}},
		{ReaderToken: func(context.Context, string) (identity.Caller, error) { return identity.Caller{}, nil }},
		{ClusterReaders: []api.HoldClusterReader{{Account: inCluster(holdClusterReader), Issuer: "example-cluster"}}},
		{Store: natshold.Store{Schema: "public"}, Readers: []identity.Account{ofGoogle(holdGoogleReader)}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("reader-only wiring mounted without its store pool and schema")
				}
			}()
			api.Register(http.NewServeMux(), api.Deps{NATSHold: hold})
		}()
	}
}
