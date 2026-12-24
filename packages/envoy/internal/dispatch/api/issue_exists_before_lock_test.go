package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// Each write that takes the owner lock of an issue its request names reads that the issue exists
// before it takes any lock. Another session holds the owner lock of the next issue key of a
// project, which no issue has yet, as the create that numbers that issue does: a request of each
// such write that names the key answers the refusal it gives a missing issue while the lock is
// still held, and writes nothing. A write that took the key's lock before it read whether the
// issue exists would wait for that create, so the create's new issue would not be a lock class of
// its own (advisorystore's README). A person sends each write a person may send; a Legion daemon
// or an agent session, on the shared agent token, sends the others.
func TestAWriteNamingAnIssueNotYetCreatedAnswersWithoutItsLock(t *testing.T) {
	t.Parallel()
	listenerURL, listener := newFakeListener(t, nil, nil)
	rig := newScopedRigOn(t, testServerOptions{testHooks: true, envoyURL: listenerURL})
	var next int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select next_number from projects where key = 'BETA'`).Scan(&next); err != nil {
		t.Fatalf("read BETA's next issue number: %v", err)
	}
	unborn := fmt.Sprintf("BETA-%d", next)
	listener.mu.Lock()
	listener.interests["watcher"] = []string{"notifications.dispatch.issue." + unborn + ".>"}
	listener.mu.Unlock()

	type sender func(t *testing.T, method, path string, body any) (<-chan *httptest.ResponseRecorder, uint32)
	asPerson := sender(rig.asPersonAsync)
	asAgent := func(t *testing.T, method, path string, body any) (<-chan *httptest.ResponseRecorder, uint32) {
		t.Helper()
		return sendAlone(t, rig.deps, brokerRequest(t, method, path, body, "Bearer agent-token", ""))
	}
	under := "/api/v1/issues/" + unborn
	daemon := daemonSessionOf("BETA")
	lens, check := "dispatch://lens/"+uuid.NewString(), "dispatch://lens/"+uuid.NewString()
	for _, tc := range []struct {
		route        string
		send         sender
		method, path string
		body         any
		status       int
		code         string
	}{
		{"POST /api/v1/issues/{key}/comments", asPerson, http.MethodPost, under + "/comments",
			map[string]any{"body": "A remark on an issue not yet created."}, http.StatusNotFound, "NOT_FOUND"},
		{"POST /api/v1/issues/{key}/asks", asPerson, http.MethodPost, under + "/asks",
			map[string]any{"question": "Which store do we use?"}, http.StatusNotFound, "NOT_FOUND"},
		{"POST /api/v1/issues/{key}/handoffs/{phase}", asAgent, http.MethodPost, under + "/handoffs/test",
			map[string]any{"body": `{"tested":"H1"}`, "actor": sessionActor()}, http.StatusNotFound, "NOT_FOUND"},
		{"POST /api/v1/issues/{key}/messages", asPerson, http.MethodPost, under + "/messages",
			map[string]any{"body": "A note on an issue not yet created."}, http.StatusNotFound, "NOT_FOUND"},
		{"PUT /api/v1/issues/{key}/role-holders", asAgent, http.MethodPut, under + "/role-holders",
			map[string]any{"holders": []any{}, "actor": daemon}, http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"PUT /api/v1/issues/{key}/design-gates", asPerson, http.MethodPut, under + "/design-gates",
			map[string]any{"gates": []any{}}, http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"PUT /api/v1/issues/{key}/steps/{id}", asPerson, http.MethodPut, under + "/steps/" + uuid.NewString(),
			map[string]any{}, http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"PUT /api/v1/issues/{key}/steps/{id}/rating", asAgent, http.MethodPut, under + "/steps/" + uuid.NewString() + "/rating",
			map[string]any{"rating": 3, "rating_reason": "It held.", "actor": daemon}, http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"PUT /api/v1/issues/{key}/steps/{id}/experiment", asAgent, http.MethodPut, under + "/steps/" + uuid.NewString() + "/experiment",
			map[string]any{"experiment": "e1", "variant": "v1", "actor": daemon}, http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"PUT /api/v1/issues/{key}/plans/{id}", asAgent, http.MethodPut, under + "/plans/" + uuid.NewString(),
			map[string]any{"generation": 1, "source": "default", "tasks": []any{}, "actor": daemon}, http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"POST /api/v1/issues/{key}/constraints", asPerson, http.MethodPost, under + "/constraints",
			map[string]any{"standard": "A standard", "reference": "Its notes"}, http.StatusNotFound, "NOT_FOUND"},
		{"POST /api/v1/issues/{key}/risks with prevented_by", asPerson, http.MethodPost, under + "/risks", map[string]any{
			"lens": lens, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.", "prevented_by": check,
		}, http.StatusNotFound, "NOT_FOUND"},
		{"POST /api/v1/issues/{key}/nodes/{id}/pointers with prevented_by", asPerson, http.MethodPost, under + nodePath(lens, "pointers"),
			map[string]any{"kind": graphstore.TuplePreventedBy, "action": pointerAppend, "to": check}, http.StatusNotFound, "NOT_FOUND"},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", asPerson, http.MethodPost, under + "/artifacts/premortem/premortem-convert",
			map[string]any{"prevented_by": []any{}, "dry_run": true}, http.StatusNotFound, "ARTIFACT_NOT_FOUND"},
		{"DELETE /api/v1/issues/{key}/subscribers/{session_id} by a person", asPerson, http.MethodDelete, under + "/subscribers/watcher",
			nil, http.StatusNotFound, "NOT_FOUND"},
		{"POST /api/v1/issues/{key}/_test/events", asPerson, http.MethodPost, under + "/_test/events",
			map[string]any{"type": testEventArtifactRemoved}, http.StatusNotFound, "ISSUE_NOT_FOUND"},
		{"POST /api/v1/issues/{key}/_test/ask-repair", asPerson, http.MethodPost, under + "/_test/ask-repair",
			nil, http.StatusNotFound, "NOT_FOUND"},
	} {
		t.Run(tc.route, func(t *testing.T) {
			hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: unborn + "'s owner lock"}, store.IssueOwner(unborn))
			answered, backend := tc.send(t, tc.method, tc.path, tc.body)
			answer := requireAnsweredWhileHeld(t, hold, backend, answered, tc.route+" naming "+unborn)
			requireRefusedAs(t, tc.route+" naming "+unborn, answer, tc.status, tc.code)
			if written := countRows(t, rig.database, `select count(*) from events where issue_key = $1`, unborn); written != 0 {
				t.Fatalf("%s naming %s appended %d events on it, want none", tc.route, unborn, written)
			}
		})
	}
	if calls := listener.unsubscribeCalls(); len(calls) != 0 {
		t.Fatalf("the listener was asked to unsubscribe %#v, want nothing removed for %s", calls, unborn)
	}
}
