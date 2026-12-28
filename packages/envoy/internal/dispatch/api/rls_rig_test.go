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

type rlsServer struct {
	handler  http.Handler
	served   *server
	database *store.Store
}

// newRLSServer mounts a server on database: with request one whose requests the policies judge, else one whose requests
// work as the tables' owner.
func newRLSServer(t *testing.T, database *store.Store, request bool, options testServerOptions) *rlsServer {
	t.Helper()
	options.store = database
	handler, _, deps, served := newRegisteredTestServer(t, options)
	if request {
		storetest.TurnRowSecurityOn(t, database)
	} else {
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
