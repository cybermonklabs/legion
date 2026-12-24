package record

import (
	"testing"
	"time"
)

func TestTheClosedCheckFailedNoticeIsTheControllersAlone(t *testing.T) {
	t.Parallel()
	if class, classed := ControllerNoticeClass(ClosedCheckFailedNotice); !classed || class != ClassWake {
		t.Fatalf("the %s kind is classed %q (%t), want a wake, so a notice of it reaches the controller", ClosedCheckFailedNotice, class, classed)
	}
	if ValidNoticeKind(ClosedCheckFailedNotice) {
		t.Fatalf("the %s kind is on the architect's own list, so an architect would be told a fail after its tree closed", ClosedCheckFailedNotice)
	}
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	reason := "ACME-1 closed by its checks, and check c-done then recorded a fail: result result-9."
	if _, err := NewOutboxRow("ACME-1", ControllerNotice{Kind: ClosedCheckFailedNotice, Reason: reason}, at); err != nil {
		t.Fatalf("the controller notice the daemon writes is refused: %v", err)
	}
	if _, err := NewOutboxRow("ACME-1", Notice{Kind: ClosedCheckFailedNotice, Reason: reason}, at); err == nil {
		t.Fatal("the notice is taken as an architect's notice, and no architect of a closed tree reads it")
	}
}
