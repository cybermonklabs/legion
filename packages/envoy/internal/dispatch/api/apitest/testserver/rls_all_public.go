//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type AllPublicPair struct {
	Owner, Request *RlsServer
}

func NewAllPublicPairOn(t *testing.T, shared core.Deps, system *store.Store) AllPublicPair {
	t.Helper()
	build := func(request *store.Store) *RlsServer {
		deps := shared
		deps.Store, deps.System = request, system
		if deps.MergeBot != nil {
			deps.MergeBot = mergebotstore.New(request.Pool)
		}
		mux := http.NewServeMux()
		served := api.RegisterForTest(mux, t.Context(), deps)
		(*api.ServerReadWorkersForTest(served)) = &duty.Work{}
		(*api.ServerReferencesBoundForTest(served)) = apitest.TestReferencesClosureBound
		testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
		return &RlsServer{Handler: mux, Served: served, Database: system}
	}
	return AllPublicPair{
		Owner:   build(storetest.RequestAsOwner(t, system)),
		Request: build(storetest.Request(t, system)),
	}
}
