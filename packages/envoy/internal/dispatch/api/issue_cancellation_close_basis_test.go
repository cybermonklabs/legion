package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestManagingParentCloseKeepsVerifiedCompletionSeparateFromCancellation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		reason    string
		completed bool
	}{
		{name: "unfinished_without_reason"},
		{name: "complete_without_reason", completed: true},
		{name: "complete_with_reason", reason: cancellationReason, completed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			statuses, rig, parent := newCancellationEvidenceRig(t)
			caller := statuses.provenSession(t, childStatusArchitect)
			if tc.completed {
				recordCancellationEvidencePass(t, statuses, rig)
				rig.passStands(t, "d1", model.PassStandsYes)
			}
			parentBefore := childStatusSnapshotOf(t, statuses, parent)
			childBefore := childStatusSnapshotOf(t, statuses, rig.issue)
			requestID := uuid.NewString()
			request := map[string]any{"request_id": requestID, "expected_revision": rig.revision(t)}
			if tc.reason != "" {
				request["reason"] = tc.reason
			}
			// From here every check reads the production close route's answer and stored rows.
			t.Log("CAPACITY_NOTICE_PRODUCT_PHASE close-basis-" + tc.name)
			response := caller.send(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/close", request)
			if !tc.completed {
				wantCloseRefused(t, response, apicode.CloseCheckPending, "d1")
				requireChildStatusUnchanged(t, statuses, parentBefore, parent)
				requireChildStatusUnchanged(t, statuses, childBefore, rig.issue)
				if events := rig.events(t, "issue.closed"); events != 0 {
					t.Errorf("reasonless refusal left %d close events, want none", events)
				}
				return
			}
			if got := readMarkedIssueState(t, rig.database, parent).status; got != "in_progress" {
				t.Errorf("the completed child's close left the parent %s, want in_progress", got)
			}
			wantClosed(t, response, closeOutcomeClosed)
			mark := rig.closedMark(t)
			if status, events := rig.status(t), rig.events(t, "issue.closed"); status != "done" || events != 1 || mark == nil ||
				mark.Disposition != "verified" || mark.RequestID == nil || *mark.RequestID != requestID || mark.Actor.ID != childStatusArchitect {
				t.Errorf("completed child closed by the managing parent: status=%s events=%d mark=%+v, want one verified close attributed to the parent", status, events, mark)
			}
		})
	}
}
