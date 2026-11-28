package api

// rls_test_helpers_test.go holds the helpers every test of this package builds a server or calls
// a method on under row security with (plan D1, "Every existing api, routes and docs test runs on
// the request store"): testDeps for the stores, viewed for a handler served without the route
// table's chain, testViewer and personViewer for a method called with a bare context that does
// request work, and loopContext for a background loop's pass a test runs itself.

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// testDeps is the stores a test server of this package runs on, as production's do: Store is the
// request store of database (storetest.Request), whose statements run as dispatch_app under the
// viewer each request's context carries, and System is database itself, the system store the
// work before the viewer and the API's own work run on. A test fills the rest of the input; a
// Deps literal takes its Store and System from the same answer.
func testDeps(t testing.TB, database *store.Store) DepsInput {
	t.Helper()
	return DepsInput{Store: storetest.Request(t, database), System: database}
}

// viewed is handler behind the viewer layer production mounts every row of the route table behind
// (withViewer), for a test that serves a handler of s directly rather than through the mux: the
// handler then reads under the viewer of the request's own caller, as it does in production.
func viewed(s *server, handler http.HandlerFunc) http.HandlerFunc {
	return s.withViewer(handler)
}

// testViewer is ctx carrying viewer (store.WithViewer), for a test that calls a method doing
// request work with a bare context: viewer is the one the test's caller resolves to, so the
// method's statements on the request store run as they run for that caller in production.
func testViewer(t testing.TB, ctx context.Context, viewer model.Viewer) context.Context {
	t.Helper()
	return store.WithViewer(ctx, viewer)
}

// personViewer is the viewer login's browser resolves to on database, the system store, as
// withViewer resolves a signed-in person's (access.Resolve over the cookie's credential): the
// viewer a test hands testViewer for a method it calls as that person.
func personViewer(t testing.TB, database *store.Store, login string) model.Viewer {
	t.Helper()
	viewer, err := access.Resolve(context.Background(), database.Pool, model.Actor{Kind: "user", ID: login, Credential: personCredential, Proven: true})
	if err != nil {
		t.Fatalf("resolve %s's viewer: %v", login, err)
	}
	return viewer
}

// asPerson is a bare context carrying the viewer login's browser resolves to on s's system store
// (personViewer): what a method of s that does request work runs under when a test calls it
// directly as that person. A goroutine's call takes a context made before the goroutine starts.
func asPerson(t testing.TB, s *server, login string) context.Context {
	t.Helper()
	return testViewer(t, context.Background(), personViewer(t, s.deps.System, login))
}

// requestBackend is the backend process id of the one connection requests, a request store of
// one connection (storetest.Request over a pool of one), runs every statement on: read with a
// statement of its own under a viewer that sees no project, since a request pool hands out no
// connection to read it from.
func requestBackend(t testing.TB, requests *store.Store) uint32 {
	t.Helper()
	var backend int32
	if err := requests.Pool.QueryRow(store.WithViewer(context.Background(), model.Viewer{}), `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatalf("read the request store's backend: %v", err)
	}
	return uint32(backend)
}

// loopContext is ctx marked as the server's own work (store.WithSystemWork), as cmd/dispatch marks
// the context it hands each background loop of this package and register marks a server's
// lifetime: a test that runs a loop or one of its passes itself runs it on what production runs it
// on, never under a viewer it injects.
func loopContext(ctx context.Context) context.Context {
	return store.WithSystemWork(ctx)
}
