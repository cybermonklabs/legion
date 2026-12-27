package record

import (
	"testing"
	"time"
)

func TestTheClosedCheckFailedNoticeIsAnArchitectNotice(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	reason := "ACME-1 closed by its checks, and check c-done then recorded a fail: result result-9."
	row, err := NewOutboxRow("ACME-1", Notice{Kind: "closed-check-failed", Role: "architect", Reason: reason}, at)
	if err != nil {
		t.Fatalf("queue the late check failure for the architect: %v", err)
	}
	if row.Kind != "notice" || row.Issue != "ACME-1" {
		t.Fatalf("outbox row = %+v; want an ordinary notice for ACME-1", row)
	}
	payload, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := payload.(Notice)
	if !ok || got.Kind != "closed-check-failed" || got.Role != "architect" || got.Reason != reason {
		t.Fatalf("decoded notice = %+v; want the architect's late check failure with its result", payload)
	}
}
