package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func serveAnswer(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return testwait.Receive(t, request.Method+" "+request.URL.String()+" to answer", answered)
}

var (
	compatibilityDigest      = regexp.MustCompile(`sha256:[0-9a-f]{64}`)
	compatibilitySecret      = regexp.MustCompile(`"(token|secret)":"[^"]*"`)
	compatibilityHexTag      = regexp.MustCompile(`(tour-|session-tour-[a-z]+-|arch-|mapped-|snippet-)[0-9a-f]{8}`)
	compatibilityEventTag    = regexp.MustCompile(`tour-envelope-[0-9a-f-]+`)
	compatibilityEventID     = regexp.MustCompile(`"event_id":[0-9]+`)
	compatibilityTokenPrefix = regexp.MustCompile(`"prefix":"[A-Za-z0-9_-]{8}"`)
)

func compatibilityAnswer(t *testing.T, route apiRoute, response *httptest.ResponseRecorder) string {
	t.Helper()
	body := compatibilityDigest.ReplaceAll(response.Body.Bytes(), []byte("sha256:<digest>"))
	body = compatibilitySecret.ReplaceAll(body, []byte(`"$1":"<secret>"`))
	body = compatibilityEventTag.ReplaceAll(body, []byte("tour-envelope-<id>"))
	body = compatibilityEventID.ReplaceAll(body, []byte(`"event_id":"<id>"`))
	body = newReaderNormalizer(t, [][]byte{body}).apply(body)
	body = compatibilityHexTag.ReplaceAll(body, []byte("${1}<hex>"))
	if response.Code >= 200 && response.Code < 300 {
		path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
		if route.Method == http.MethodPost && path == "/me/agent-tokens" ||
			route.Method == http.MethodPatch && path == "/me/agent-tokens/{id}" {
			body = compatibilityTokenPrefix.ReplaceAll(body, []byte(`"prefix":"<prefix>"`))
		}
	}
	return string(body)
}

type rlsServer struct {
	handler  http.Handler
	served   *server
	database *store.Store
}

func newRLSServer(t *testing.T, database *store.Store, request bool, options testServerOptions) *rlsServer {
	t.Helper()
	options.store = database
	handler, _, deps, served := newRegisteredTestServer(t, options)
	if !request {
		deps.Store, deps.System = storetest.RequestAsOwner(t, database), database
		if deps.MergeBot != nil {
			deps.MergeBot = mergebotstore.New(deps.Store.Pool)
		}
		mux := http.NewServeMux()
		served = register(mux, t.Context(), deps)
		served.readWorkers = &duty.Work{}
		served.referencesBound = testReferencesClosureBound
		testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
		handler = mux
	}
	return &rlsServer{handler: handler, served: served, database: database}
}

func (s *rlsServer) serve(t *testing.T, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	return serveAnswer(t, s.handler, request)
}

func (s *rlsServer) awaitWork(t *testing.T) {
	t.Helper()
	rows, err := s.database.Pool.Query(context.Background(), `select key from projects`)
	if err != nil {
		t.Fatalf("list the projects whose statistics may be refreshing: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the project keys: %v", err)
	}
	idle := make(chan struct{})
	go func() {
		defer close(idle)
		if mark := s.served.bootMark; mark != nil {
			<-mark
		}
		s.served.readWorkers.Wait()
		for _, project := range projects {
			<-s.served.termStats.DoChan(project, func() (any, error) { return nil, nil })
		}
		s.served.detached.Wait()
	}()
	testwait.Receive(t, "the server's background work to end", idle)
}
