//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest/callerfixture"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/sidebyside"
)

// The recorder sends nothing to a hook of sideBySideUnsettled, at /api/v1 or /api/v2, and names the
// reason, and sends each other selected mount its world serves.
func TestTheRecorderSendsNothingToAHookThatLeavesADocumentUnsettled(t *testing.T) {
	t.Parallel()
	mounts := callerfixture.CallerMounts(t)
	unsettled := []string{
		"POST /api/v1/artifacts/{id}/_test/newer-content",
		"POST /api/v1/artifacts/{id}/_test/outside-schema",
		"POST /api/v2/_test/artifacts/{id}/newer-content",
		"POST /api/v2/_test/artifacts/{id}/outside-schema",
	}
	selection := sidebyside.Selection{Mounts: append([]string{
		"POST /api/v1/artifacts/{id}/_test/emptied-task",
		"POST /api/v2/_test/artifacts/{id}/emptied-task",
		"GET /api/v1/artifacts/_test/rooms",
	}, unsettled...)}
	sent, unsent := sideBySideSends(selection, callerfixture.CallerServer{Hooks: true}, false, mounts)
	var names []string
	for _, mount := range sent {
		names = append(names, mount.Name())
	}
	if want := []string{"POST /api/v1/artifacts/{id}/_test/emptied-task", "POST /api/v2/_test/artifacts/{id}/emptied-task"}; !slices.Equal(names, want) {
		t.Errorf("the writes world with test hooks sends %q, want %q", names, want)
	}
	if got := slices.Sorted(maps.Keys(unsent)); !slices.Equal(got, unsettled) || unsent[unsettled[0]] == "" || unsent[unsettled[3]] == "" {
		t.Errorf("the mounts it sends nothing are %q (%v), want %q, each with its reason", got, unsent, unsettled)
	}
	if sent, unsent := sideBySideSends(selection, callerfixture.CallerServer{}, false, mounts); len(sent) != 0 || len(unsent) != 0 {
		t.Errorf("the writes world without test hooks sends %v and refuses %v, want nothing of either", sent, unsent)
	}
}

// Each hook of sideBySideUnsettled leaves a document that owes its settlement once the server is
// idle: the settlement skips it, so no settle of the world after it ends. When a build settles the
// document, this fails and the hook goes back into the run.
func TestEachHookTheRunSendsNothingLeavesADocumentThatOwesItsSettlement(t *testing.T) {
	t.Parallel()
	for _, mount := range slices.Sorted(maps.Keys(sideBySideUnsettled)) {
		t.Run(mount, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true})
			issue := apitest.CreateArtifactIssue(t, handler)
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
				"name": "unsettled.md", "content": "before\n",
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
			}
			artifact := apitest.DecodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			testserver.AwaitSettledDocuments(t, database)
			_, pattern, _ := strings.Cut(mount, " ")
			hook := apitest.DispatchRequest(t, handler, http.MethodPost, strings.ReplaceAll(pattern, "{id}", artifact.ID), nil, "alice")
			if hook.Code != http.StatusNoContent {
				t.Fatalf("%s: status=%d body=%s, want 204", mount, hook.Code, hook.Body.String())
			}
			testserver.AwaitQuietDatabase(t, database, false)
			rows, err := database.Pool.Query(t.Context(), `select artifact_id::text from doc_settlements_pending`)
			if err != nil {
				t.Fatalf("read the documents owing their settlement: %v", err)
			}
			owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the documents owing their settlement: %v", err)
			}
			if !slices.Equal(owed, []string{artifact.ID}) {
				t.Errorf("after %s, once the server is idle, the documents owing their settlement are %q, want the hooked document %s", mount, owed, artifact.ID)
			}
		})
	}
}
