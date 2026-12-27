package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestManagingParentsCancellationReceiptSurvivesRoleRotation(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	original := rig.provenSession(t, childStatusArchitect)
	child := rig.issue(t, nil, parent, "triage")
	wantStatus(t, "prove the original architect manages the child",
		childStatusRoutes[1].write(t, rig, original, child, "todo", false), http.StatusOK)
	path := "/api/v2/issues/" + child + "/close"
	requestID := uuid.NewString()
	request := map[string]any{"request_id": requestID, "expected_revision": issueLastSeq(t, rig.database, child), "reason": cancellationReason}
	// From here every check reads the production close route's answer and stored rows, except the
	// role rotation precondition, which names itself incomplete if it does not hold.
	t.Log("CAPACITY_NOTICE_PRODUCT_PHASE receipt-after-role-rotation")
	first := original.send(t, http.MethodPost, path, request)
	wantClosed(t, first, closeOutcomeClosed)
	const next = "ses-next-managing-parent"
	rig.publishRoles(t, parent, architectOf(next))
	rotation := readRoleHolderSessionSet(t, rig.handler, parent)
	if len(rotation.Holders) != 1 || rotation.Holders[0].Session != next || rotation.Holders[0].Role != "architect" {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE the managing parent did not rotate to %q: %+v", next, rotation.Holders)
	}
	before := childStatusSnapshotOf(t, rig, parent, child)

	replay := original.send(t, http.MethodPost, path, request)
	if !sameCloseRecord(replay, first) {
		t.Errorf("the original authenticated session replayed %d %s, want its first receipt %d %s", replay.Code, replay.Body.String(), first.Code, first.Body.String())
	}
	fresh := withFields(request, map[string]any{"request_id": uuid.NewString(), "expected_revision": issueLastSeq(t, rig.database, child)})
	wantStatus(t, "a former managing architect cannot make a new reasoned close request", original.send(t, http.MethodPost, path, fresh), http.StatusForbidden)
	changed := withFields(request, map[string]any{"reason": "The new reason does not match the receipt."})
	wantCloseError(t, original.send(t, http.MethodPost, path, changed), apicode.CloseRequestReused)
	requireChildStatusUnchanged(t, rig, before, parent, child)

	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, child).
		Scan(&count); err != nil || count != 1 {
		t.Fatalf("the rotated child's close events = %d, want one: %v", count, err)
	}
	held, found, err := readCloseRecord(t.Context(), rig.database.Pool, child, requestID)
	if err != nil || !found || held.Actor.ID != childStatusArchitect || held.Reason != cancellationReason || held.Outcome != closeOutcomeClosed {
		t.Errorf("stored result after role rotation = %+v, present=%t err=%v", held, found, err)
	}
}
