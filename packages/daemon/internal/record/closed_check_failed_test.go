package record

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A fail recorded after an issue closed by its checks is the controller's to route, as any defect
// is, and no architect's: the issue's tree has closed. So closed-check-failed is a controller-only
// kind on the one list. It is queued as a controller notice and refused as an architect's.
func TestTheClosedCheckFailedNoticeIsTheControllersAlone(t *testing.T) {
	entry, ok := texts.Lookup(ClosedCheckFailedNotice)
	if !ok || entry.Form != texts.ControllerNotice || !slices.Equal(entry.Readers, []claim.Role{claim.RoleController}) {
		t.Fatalf("the list holds %+v for %s, want a controller notice the controller alone reads, so no architect's topic is given it", entry, ClosedCheckFailedNotice)
	}
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	notice, err := ControllerNoticeOf(texts.ClosedCheckFailedRecord{NoticeHead: texts.NoticeHead{Kind: texts.ClosedCheckFailed, Issue: "ACME-1"},
		Check: "c-done", Result: "result-9"})
	if err != nil {
		t.Fatalf("the record of the kind is no controller notice: %v", err)
	}
	if _, err := NewOutboxRow("ACME-1", notice, at); err != nil {
		t.Fatalf("the controller notice the daemon writes is refused: %v", err)
	}
	if _, err := NewOutboxRow("ACME-1", Notice(notice), at); err == nil {
		t.Fatal("the notice is taken as an architect's notice, and no architect of a closed tree reads it")
	}
}
