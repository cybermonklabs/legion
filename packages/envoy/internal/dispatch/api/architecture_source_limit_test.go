package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
)

func TestAKeyedSourceWriteThatMetGitHubsLimitRunsOnceUnderItsKeyLater(t *testing.T) {
	t.Parallel()
	fake := twoSourceFake()
	fake.limited = true
	options := architectureAppOptions(t, fake)
	handler, database, _ := newTestServer(t, options)
	createTestProject(t, handler, "CORE")
	put := func(handler http.Handler) *httptest.ResponseRecorder {
		return keyedRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]string{"branch": "main"}, "alice", "limited-source")
	}
	requireStored := func(when string, want int64) {
		t.Helper()
		sources := countRows(t, database, `select count(*) from architecture_sources`)
		events := countRows(t, database, `select count(*) from events where type = 'settings.architecture_source.updated'`)
		if sources != want || events != want {
			t.Fatalf("%s the database holds %d sources and %d of their events, want %d of each", when, sources, events, want)
		}
	}

	limited := put(handler)
	limit, found, err := ratelimit.New(database.Pool).Get(t.Context(), githubapp.InstallationScope(77))
	if err != nil || !found || !limit.RESTOnly || limit.Cause != githubrate.CausePrimaryLimit {
		t.Fatalf("the installation's limit = %+v, found %t, %v; want a primary limit of REST alone", limit, found, err)
	}
	t.Logf("the request that met the limit: status=%d body=%s", limited.Code, limited.Body.String())
	requireStored("after the limited request", 0)

	fake.limited = false
	seedExec(t, database, "the end of the hold", `delete from github_rate_limits`)
	options.store = database
	// The client of the first server remembers the hold.
	later, _, _ := newTestServer(t, options)
	saved := put(later)
	if saved.Code != http.StatusOK || replayed(saved) {
		t.Fatalf("the repeat after the limit: status=%d replayed=%t body=%s, want the write made now", saved.Code, replayed(saved), saved.Body.String())
	}
	requireStored("after the repeat", 1)
	again := put(later)
	if again.Code != http.StatusOK || !replayed(again) || again.Body.String() != saved.Body.String() {
		t.Fatalf("a further repeat: status=%d replayed=%t body=%s, want the answer %s again", again.Code, replayed(again), again.Body.String(), saved.Body.String())
	}
	requireStored("after the further repeat", 1)
}
