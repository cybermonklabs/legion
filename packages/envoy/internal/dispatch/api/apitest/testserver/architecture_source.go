//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func NewArchitectureSourceServer(t *testing.T, fake *apitest.FakeGitHubApp) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := NewTestServer(t, ArchitectureAppOptions(t, fake))
	return handler, database
}

func ArchitectureAppOptions(t *testing.T, fake *apitest.FakeGitHubApp) TestServerOptions {
	t.Helper()
	pemText := apitest.FixtureAppPEM(t)
	return TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: fake.Handler(t).ServeHTTP}),
	}
}

type ArchitectureSourceWrite struct {
	apitest.ArchitectureSourceResponse
	core.WriteRecipientFieldsForTest
}

type ArchitectureSyncWrite struct {
	core.Page[apitest.ArchitectureSourceResponse]
	core.WriteRecipientFieldsForTest
}

func PutSource(t *testing.T, handler http.Handler, project, repo, branch string) apitest.ArchitectureSourceResponse {
	t.Helper()
	saved := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/projects/"+project+"/architecture-sources/"+repo, map[string]string{"branch": branch}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("put %s source %s: status=%d body=%s", project, repo, saved.Code, saved.Body.String())
	}
	return apitest.DecodeStrict[ArchitectureSourceWrite](t, saved).ArchitectureSourceResponse
}

func SyncSource(t *testing.T, handler http.Handler, project, repo string) apitest.ArchitectureSourceResponse {
	t.Helper()
	synced := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.ArchitectureSyncsPath(project), map[string]any{"repos": []string{repo}}, "alice")
	if synced.Code != http.StatusOK {
		t.Fatalf("sync %s source %s: status=%d body=%s", project, repo, synced.Code, synced.Body.String())
	}
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	return SyncedSource(t, synced)
}

func SyncedSources(t *testing.T, synced *httptest.ResponseRecorder) []apitest.ArchitectureSourceResponse {
	t.Helper()
	return apitest.DecodeStrict[architectureSyncWrite](t, synced).Items
}

func SyncedSource(t *testing.T, synced *httptest.ResponseRecorder) apitest.ArchitectureSourceResponse {
	t.Helper()
	sources := SyncedSources(t, synced)
=======
	sources := apitest.DecodeStrict[ArchitectureSyncWrite](t, synced).Items
>>>>>>> 7d74987e09d8
	if len(sources) != 1 {
		t.Fatalf("the sync answered %q, want one source alone", apitest.SourceStrings(sources))
	}
	return sources[0]
}
