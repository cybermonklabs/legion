//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ReadOriginalPullWorkflow(t *testing.T, rig TaskWorkflowRig) apitest.OriginalPullWorkflow {
	t.Helper()
	return apitest.DecodeBody[apitest.OriginalPullWorkflow](t, apitest.WantStatus(t, "read workflow pull request evidence",
		rig.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK))
}

func ServeOriginalPull(t *testing.T, rig TaskWorkflowRig, status int, headRepo string) *atomic.Int64 {
	t.Helper()
	return ServeOriginalPullWithBody(t, rig, status, headRepo, "")
}

func ServeOriginalPullWithBody(t *testing.T, rig TaskWorkflowRig, status int, headRepo, body string) *atomic.Int64 {
	t.Helper()
	rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-tour","permissions":{"contents":"read","issues":"read","pull_requests":"read"}}`)
	})
	rig.Github.Answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_tour","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	calls := new(atomic.Int64)
	rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/pulls/73", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer ghs_tour" {
			t.Errorf("pull request read used Authorization %q, want the fixture installation token", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tx, err := rig.Database.Pool.Begin(r.Context())
		if err != nil {
			t.Errorf("open a transaction to check whether GitHub was called under the issue lock: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		locked, err := store.TryLockOwners(r.Context(), tx, store.IssueOwner(rig.Issue.Key))
		rollbackErr := tx.Rollback(r.Context())
		if err != nil || rollbackErr != nil || len(locked) != 1 {
			t.Errorf("the GitHub request could not acquire the issue lock: locks=%v, probe=%v, rollback=%v", locked, err, rollbackErr)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(status)
		if status != http.StatusOK {
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		repositoryID, pullID := apitest.TestPullIDs("acme/widgets", 73)
		headRepositoryID, _ := apitest.TestPullIDs(headRepo, 73)
		fmt.Fprintf(w, `{"id":%d,"number":73,"title":"Bump dependencies","body":%q,"html_url":"https://github.com/acme/widgets/pull/73","user":{"login":"renovate[bot]"},"state":"open","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T01:00:00Z","head":{"ref":"deps/x","sha":%q,"repo":{"full_name":%q,"id":%d}},"base":{"sha":%q,"ref":"main","repo":{"full_name":"acme/widgets","id":%d}}}`, pullID, body, apitest.TaskWorkflowHead, headRepo, headRepositoryID, apitest.OriginalPullBaseCommit, repositoryID)
	})
	return calls
}
