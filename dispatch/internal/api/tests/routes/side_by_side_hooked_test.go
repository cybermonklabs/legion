//go:build testhooks

package routes_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest/callerfixture"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

// A world with test hooks writes its documents through a document service of its own
// (callerfixture.CallerHookedDocuments), which appends a hook's update and settles it a moment after the hook
// answers. The settle after a request waits for that service too, so the settlement is charged to
// the hook's request on every side and not raced into the next request.
func TestTheSettleAfterAHookWaitsForTheHookedDocumentService(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	callerfixture.CallerHookedDocuments(t, served, &deps, database)
	watched := slices.ContainsFunc(testserver.QuietServersOn(database.Pool.Config().ConnConfig.Database), func(quiet *testserver.QuietServer) bool {
		return quiet.Documents != nil && api.ServerDepsForTest(served).Docs == quiet.Documents
	})
	if !watched {
		t.Fatal("the settle of the world's database does not wait for the document service its hooks write through")
	}
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "hooked.md", "content": "- [ ] a task\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	testserver.AwaitSettledDocuments(t, database)
	hook := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/_test/emptied-task", nil, "alice")
	if hook.Code != http.StatusNoContent {
		t.Fatalf("the emptied-task hook: status=%d body=%s, want 204", hook.Code, hook.Body.String())
	}
	sideBySideSettle(t, served, database)
	var versions int
	var owed bool
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       exists (select 1 from doc_settlements_pending)`, artifact.ID).Scan(&versions, &owed); err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	if versions != 2 || owed {
		t.Errorf("once the hook's request is settled the document has %d versions and a settlement owed is %v, want 2 and false", versions, owed)
	}
}

// A document's settlement writes events of its own once the outbox has been found idle. The settle
// waits for those too: one it leaves is published while a later request runs, and counts as that one's.
func TestTheSettleWaitsForTheEventsOfADocumentsSettlement(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Second})
	issue := apitest.CreateInteractionIssue(t, handler, "LATE", "A question that is reworded", apitest.HeldTourQuestion)
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	apitest.OutsidePerson("alice").Must(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Which way is still open?", "with": "Which way stays open?"}},
	}, http.StatusOK)
	if _, err := database.Pool.Exec(t.Context(), `
		with published as (update event_delivery_state set published_at = now() where published_at is null)
		insert into duty_holds (name, holder, expires_at)
		values ('dispatch-outbox', gen_random_uuid(), clock_timestamp() + interval '4 seconds')`); err != nil {
		t.Fatalf("publish the events so far and hold the outbox: %v", err)
	}
	sideBySideSettle(t, served, database)
	var edited, unpublished int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where type = 'ask.edited'), count(*) filter (where published_at is null) from event_delivery`).Scan(&edited, &unpublished); err != nil {
		t.Fatalf("read the events: %v", err)
	}
	if edited != 1 || unpublished != 0 {
		t.Errorf("once the rewording is settled the log holds %d ask.edited events, and %d events are unpublished; want 1 and 0", edited, unpublished)
	}
}
