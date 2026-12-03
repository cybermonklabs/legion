package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnUnseenRepositoryReadsAsOneTheAppIsNotInstalledOn (INFRA-7328, R2): the App's installation
// on a repository only a private project holds is that project's to know, so a caller who does
// not see the project is answered installed false on both versions, as for a repository the App
// is not installed on, and GitHub is not asked. rlsHush is private and holds acme/hush as its
// default repository, which its issue resolves to; rlsMember is on no list of it, and rlsOwner owns it. The server holds no App
// key, so a read that asks GitHub answers 503 GITHUB_APP_UNCONFIGURED, which rlsOwner's read shows
// it does, and which rlsMember's would answer if it asked.
func TestAnUnseenRepositoryReadsAsOneTheAppIsNotInstalledOn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	server := newRLSServer(t, database, rlsServerConfig{})
	for _, project := range []string{rlsOpen, rlsHush} {
		server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	if _, err := database.Pool.Exec(context.Background(), `update projects set default_repo = 'acme/hush' where key = $1`, rlsHush); err != nil {
		t.Fatalf("give %s its repository: %v", rlsHush, err)
	}
	// The repository rule (dispatch_repo_visible) reads a repository as a project's where an issue
	// of the project resolves to it, here through the project's default repository.
	server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{"project": rlsHush, "title": "The hushed issue"}, http.StatusCreated)
	makeRLSPrivate(t, database, server.deps.Events, rlsHush)
	for _, path := range []string{"/api/v1/github/app-installation/acme/hush", "/api/v2/repositories/acme/hush/app-installation"} {
		unseen := decodeBody[appInstallationResponse](t, server.asOK(t, rlsMember, http.MethodGet, path, nil, http.StatusOK))
		if unseen.Installed {
			t.Errorf("%s as %s, who does not see %s: installed true, want false", path, rlsMember, rlsHush)
		}
		expectRefusal(t, path+" as "+rlsOwner+", who sees "+rlsHush, server.as(t, rlsOwner, http.MethodGet, path, nil),
			http.StatusServiceUnavailable, "GITHUB_APP_UNCONFIGURED")
	}
}
