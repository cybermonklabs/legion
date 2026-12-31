//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TakeDispositionTask(t *testing.T, rig TaskWorkflowRig, slot workflowstore.TaskSlot, team string) string {
	t.Helper()
	response := apitest.WantStatus(t, "take the selected task by its stable key", rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take",
		rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), slot.ReadinessRevision)), http.StatusOK)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, response)
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("take %s = %+v, want an attempt for team %s", slot.Key, grant, team)
	}
	return grant.Attempt
}

func ServeDispositionArchive(t *testing.T, rig TaskWorkflowRig, tag, tip string) {
	t.Helper()
	const archiveFixtureCredential = "example-disposition-archive-fixture"
	repositoryID := apitest.TestRepositoryIDOf(apitest.DispositionRepo)
	rig.Github.Answer(http.MethodGet, "/repos/"+apitest.DispositionRepo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-tour","permissions":{"contents":"read"}}`)
	})
	rig.Github.Answer(http.MethodGet, "/repos/"+apitest.DispositionRepo, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q}`, repositoryID, apitest.DispositionRepo)
	})
	rig.Github.Answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read"},"repository_selection":"selected","repositories":[{"id":%d,"full_name":%q}]}`,
			archiveFixtureCredential, time.Now().Add(time.Hour).Format(time.RFC3339), repositoryID, apitest.DispositionRepo)
	})
	rig.Github.Answer(http.MethodGet, "/repos/"+apitest.DispositionRepo+"/git/ref/tags/"+tag, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+archiveFixtureCredential {
			t.Error("the archive read did not use the repository installation token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"ref":%q,"object":{"type":"commit","sha":%q}}`, "refs/tags/"+tag, tip)
	})
}
