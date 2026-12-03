package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestADeployOfARepositoryNoProjectTheCallerSeesHoldsIsNotFound (INFRA-7328, the architect's
// decision dispatch://INFRA-7328/comment/44075918-4176-4e55-8b32-8082c1e87472): a deploy of a
// repository only a private project the caller may not see holds, and one of a repository no
// project holds, answer alike, 404 NOT_FOUND, on both versions, and record nothing; a deploy of a
// repository a project the caller sees holds is recorded.
func TestADeployOfARepositoryNoProjectTheCallerSeesHoldsIsNotFound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	server := newRLSServer(t, database, rlsServerConfig{})
	for _, project := range []string{rlsOpen, rlsHush} {
		server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
		if _, err := database.Pool.Exec(context.Background(), `update projects set default_repo = $2 where key = $1`, project, "acme/"+strings.ToLower(project)); err != nil {
			t.Fatalf("give %s its repository: %v", project, err)
		}
	}
	server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{"project": rlsHush, "title": "The hushed issue"}, http.StatusCreated)
	makeRLSPrivate(t, database, server.deps.Events, rlsHush)
	for _, route := range []string{"/api/v1/deploys", "/api/v2/deploys"} {
		deploy := func(repo string) map[string]any {
			return map[string]any{"repo": repo, "program": "worker", "commit": afterMergeC1}
		}
		hidden := server.as(t, rlsMember, http.MethodPost, route, deploy("acme/"+strings.ToLower(rlsHush)))
		missing := server.as(t, rlsMember, http.MethodPost, route, deploy("acme/nobody"))
		if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() || missing.Code != hidden.Code {
			t.Errorf("POST %s of %s's repository answered %d %s, and of a repository no project holds %d %s; want both 404 alike",
				route, rlsHush, hidden.Code, hidden.Body, missing.Code, missing.Body)
		}
		expectRefusal(t, "POST "+route+" of a repository no project holds", missing, http.StatusNotFound, "NOT_FOUND")
		var recorded int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from deploys where repo in ('acme/nobody', $1)`, "acme/"+strings.ToLower(rlsHush)).Scan(&recorded); err != nil || recorded != 0 {
			t.Fatalf("POST %s: the refused deploys recorded %d rows (%v), want none", route, recorded, err)
		}
		server.asOK(t, rlsMember, http.MethodPost, route, deploy("acme/"+strings.ToLower(rlsOpen)), http.StatusCreated)
		if _, err := database.Pool.Exec(context.Background(), `delete from deploys`); err != nil {
			t.Fatalf("clear the deploys: %v", err)
		}
	}
}
