package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// serveAnswer carries one request through handler and answers what it answered, through the shared
// wait: a walk of the table sends every row, and a row that never answers fails the walk at the
// wait's bound naming its request, where the test binary's deadline would name none.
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

// rlsServer is one server a row-security test compares with another on the same database, and the
// system store of that database, on which awaitWork lists the projects.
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

// serve carries one request through the server (serveAnswer).
func (s *rlsServer) serve(t *testing.T, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	return serveAnswer(t, s.handler, request)
}

// awaitWork waits until no work the server's earlier requests left running is left - its boot mark,
// every read stage, the term statistics refresh of every project and every detached run - so the
// next request, on this server or on another of the same database, reads the state they left.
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
