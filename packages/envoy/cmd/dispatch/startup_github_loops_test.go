package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDispatchBootRecordsTheDefaultBranchOutsideTheMergeWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repo = "acme/new-project"
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, default_repo)
		values ('NEWBR', 'New project', 'alice', $1)`, repo); err != nil {
		t.Fatal(err)
	}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /app/installations":
			fmt.Fprint(w, `[]`)
		case "GET /repos/" + repo + "/installation":
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read"}}`)
		case "POST /app/installations/77/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_test","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "GET /repos/" + repo:
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, repo)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: githubAppEnv(t, github.URL)})
	process.waitHealthy(t)
	var branch string
	var inWindow bool
	testwait.Until(t, "the boot pass to record acme/new-project's default branch", func() (withOutput[string], bool) {
		err := database.Pool.QueryRow(t.Context(), `select
			coalesce((select default_branch from repository_default_branches where repo = $1), ''),
			exists(select 1 from merge_window_repositories where repo = $1)`, repo).Scan(&branch, &inWindow)
		return readWith(fmt.Sprintf("branch=%q in_window=%t err=%v", branch, inWindow, err), process.Output), branch != "" || err != nil
	})
	if branch != "main" || inWindow {
		t.Fatalf("boot stored branch %q, in merge window %t, want main outside the merge window", branch, inWindow)
	}
	t.Logf("boot stored %s on %s outside the merge window", repo, branch)
}
