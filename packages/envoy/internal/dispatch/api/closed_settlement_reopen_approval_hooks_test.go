//go:build testhooks

package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// settleClosedEdit has alice's browser make edit in the spec of a closed issue, waits until the
// store holds it, which leaves the spec owed, and runs the resumption, which arms the spec's
// settlement on the closed issue. It waits until the spec owes nothing, moving f's clocks through
// that settlement (awaitOwingNothingOn), and answers the spec's latest version then.
func settleClosedEdit(t *testing.T, f closedEditFixture, edit func(*pmdoc.Node) error) int {
	t.Helper()
	stored := storedUpdateCount(t, f.database, f.spec)
	f.peer.edit(t, edit)
	f.peer.barrier(t)
	awaitStoredUpdates(t, f.database, f.spec, stored+1)
	if err := f.documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatalf("resume the closed issue's owed settlements: %v", err)
	}
	awaitOwingNothingOn(t, f.database, f.spec, f.clocks...)
	return readApproval(t, f.handler, f.spec).Approval.LatestVersion
}

// reopenAndSettle reopens issue through PATCH /api/v1/issues/{key} as alice and runs the
// resumption, which arms the settlement of whatever the reopen left owed, as the room's next load
// or its timer would, and waits until the spec owes nothing, moving f's clocks through that
// settlement (awaitOwingNothingOn).
func reopenAndSettle(t *testing.T, f closedEditFixture, issue string) {
	t.Helper()
	if reopened := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if err := f.documents.ResumeOwedSettlementsForTest(context.Background(), 0); err != nil {
		t.Fatalf("resume the reopened issue's owed settlements: %v", err)
	}
	awaitOwingNothingOn(t, f.database, f.spec, f.clocks...)
}
