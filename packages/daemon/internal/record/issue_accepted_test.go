package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// An architect's sign_off that moves an issue into its retro or its merge wakes a rebuilt project's
// controller, which keeps the top P0's approved pull request at the front of the merge queue
// (dispatch://INFRA-6331, c-p0-front). So the controller notice table classes issue-accepted a
// wake, which the controller's inbound filter lets through. It is queued as a controller notice,
// and refused as an architect's: the architect made the sign_off, and is answered by its own call.
func TestTheIssueAcceptedNoticeIsAControllerWake(t *testing.T) {
	t.Parallel()
	if class, classed := ControllerNoticeClass(IssueAcceptedNotice); !classed || class != ClassWake {
		t.Fatalf("the %s kind is classed %q (%t), want a wake, so a notice of it reaches the controller", IssueAcceptedNotice, class, classed)
	}
	if validNoticeKind(IssueAcceptedNotice) {
		t.Fatalf("the %s kind is on the architect's own list, so the architect would be told its own sign_off", IssueAcceptedNotice)
	}
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	reason := "ACME-1's architect signed it off, which moved it to merging. Its pull request is acme/widgets#42."
	if _, err := NewOutboxRow("ACME-1", ControllerNotice{Kind: IssueAcceptedNotice, Role: claim.RoleArchitect, Reason: reason}, at); err != nil {
		t.Fatalf("the controller notice the daemon writes is refused: %v", err)
	}
	if _, err := NewOutboxRow("ACME-1", Notice{Kind: IssueAcceptedNotice, Role: claim.RoleArchitect, Reason: reason}, at); err == nil {
		t.Fatal("the notice is taken as an architect's notice, and the architect that signed off needs no word of its own act")
	}
}
