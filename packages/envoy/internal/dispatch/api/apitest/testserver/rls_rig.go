//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func CompatibilityAnswer(t *testing.T, route core.ApiRouteForTest, response *httptest.ResponseRecorder) string {
	t.Helper()
	body := apitest.CompatibilityDigest.ReplaceAll(response.Body.Bytes(), []byte("sha256:<digest>"))
	body = apitest.CompatibilitySecret.ReplaceAll(body, []byte(`"$1":"<secret>"`))
	body = apitest.CompatibilityEventTag.ReplaceAll(body, []byte("tour-envelope-<id>"))
	body = apitest.CompatibilityEventID.ReplaceAll(body, []byte(`"event_id":"<id>"`))
	body = apitest.NewReaderNormalizer(t, [][]byte{body}).Apply(body)
	body = apitest.CompatibilityBodyTag.ReplaceAll(body, []byte("${1}<digest>"))
	body = apitest.CompatibilityHexTag.ReplaceAll(body, []byte("${1}<hex>"))
	if response.Code >= 200 && response.Code < 300 {
		path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
		if route.Method == http.MethodPost && path == "/me/agent-tokens" ||
			route.Method == http.MethodPatch && path == "/me/agent-tokens/{id}" {
			body = apitest.CompatibilityTokenPrefix.ReplaceAll(body, []byte(`"prefix":"<prefix>"`))
		}
	}
	return string(body)
}

type RlsServer struct {
	Handler  http.Handler
	Served   *api.ServerForTest
	Database *store.Store
}

func NewRLSServer(t *testing.T, database *store.Store, request bool, options TestServerOptions) *RlsServer {
	t.Helper()
	options.Store = database
	handler, _, deps, served := NewRegisteredTestServer(t, options)
	if !request {
		deps.Store, deps.System = storetest.RequestAsOwner(t, database), database
		if deps.MergeBot != nil {
			deps.MergeBot = mergebotstore.New(deps.Store.Pool)
		}
		mux := http.NewServeMux()
		served = api.RegisterForTest(mux, t.Context(), deps)
		(*api.ServerReadWorkersForTest(served)) = &duty.Work{}
		(*api.ServerReferencesBoundForTest(served)) = apitest.TestReferencesClosureBound
		testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
		handler = mux
	}
	return &RlsServer{Handler: handler, Served: served, Database: database}
}

func (s *RlsServer) Serve(t *testing.T, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.ServeAnswer(t, s.Handler, request)
}

func (s *RlsServer) AwaitWork(t *testing.T) {
	t.Helper()
	idle := make(chan struct{})
	go func() {
		defer close(idle)
		if mark := api.ServerBootMarkForTest(s.Served); mark != nil {
			<-mark
		}
		(*api.ServerReadWorkersForTest(s.Served)).Wait()
		api.ServerDetachedForTest(s.Served).Wait()
	}()
	testwait.Receive(t, "the server's background work to end", idle)
}
