package record

import (
	"testing"
	"time"
)

// An older controller copy must still decode so its delivery can be converted to a Dispatch ask.
func TestAClosedCheckFailedCopyIsStillReadableAsAHistoricalRow(t *testing.T) {
	if class, classed := ControllerNoticeClass(ClosedCheckFailedNotice); !classed || class != ClassWake {
		t.Fatalf("the historical %s kind is classed %q (%t), want a readable wake", ClosedCheckFailedNotice, class, classed)
	}
	if validNoticeKind(ClosedCheckFailedNotice) {
		t.Fatalf("the %s kind is on the architect's own list, so an architect would be told a fail after its tree closed", ClosedCheckFailedNotice)
	}
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	reason := "ACME-1 closed by its checks, and check c-done then recorded a fail: result result-9."
	if _, err := DecodeOutboxPayload(OutboxRow{Issue: "ACME-1", Kind: OutboxKindControllerNotice,
		CreatedAt: at, Payload: []byte(`{"kind":"closed-check-failed","reason":"ACME-1 closed by its checks, and check c-done then recorded a fail: result result-9."}`)}); err != nil {
		t.Fatalf("an older failed-check copy could not decode: %v", err)
	}
	if _, err := NewOutboxRow("ACME-1", Notice{Kind: ClosedCheckFailedNotice, Reason: reason}, at); err == nil {
		t.Fatal("the notice is taken as an architect's notice, and no architect of a closed tree reads it")
	}
}
