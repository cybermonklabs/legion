package main

// Two agent sessions that sign as one person's sign-in on one machine, through the built
// agent-secrets against the real broker (ciphertest.NewRig: real handlers, real Postgres). Both
// sign with the sign-in's one key, so the broker holds one enrollment for them, and each names its
// session by OMP_SESSION_ID. It skips without BROKER_TEST_DATABASE_URL, as every rig test does.
// Linux-only: the sign-in rig finds the renewers its commands start through /proc.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A second session opens its own card and can read the first session's requester diagnostics
// without being able to cancel its request.
func TestASignInListsOtherSessionsWithoutJoiningOrCancellingThem(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t, time.Hour)
	const reasonA = "renew the token the overnight code-owner approvals use"
	as := func(session string, args ...string) (int, string, string) {
		t.Helper()
		rig.machine.env["OMP_SESSION_ID"] = session
		return rig.machine.run(args...)
	}

	code, stdout, stderr := as("session-a", "request", "TEST_SECRET", "--reason", reasonA, "--ttl", "10m", "--json")
	if code != exitPending {
		t.Fatalf("session A's request: exit %d, stdout %q, stderr %q; want %d", code, stdout, stderr, exitPending)
	}
	var asked RequestResult
	if err := json.Unmarshal([]byte(stdout), &asked); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr = as("session-b", "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", "15m", "--json")
	var second RequestResult
	if err := json.Unmarshal([]byte(stdout), &second); code != exitPending || err != nil || second.RequestID == asked.RequestID || second.RecordID == nil {
		t.Fatalf("session B's request beside A's: exit %d, stdout %q, stderr %q; want its own pending request and approval card", code, stdout, stderr)
	}
	code, stdout, stderr = as("session-a", "request", "TEST_SECRET", "--reason", reasonA, "--ttl", "15m")
	for _, want := range []string{"(REQUEST_PENDING)", asked.RequestID, "session-a", reasonA, "this session's request"} {
		if code != 1 || !strings.Contains(stderr, want) {
			t.Fatalf("session A's different lifetime: exit %d, stdout %q, stderr %q; want exit 1 and stderr saying %q", code, stdout, stderr, want)
		}
	}

	code, stdout, stderr = as("session-b", "status", asked.RequestID, "--json")
	var read struct {
		State     string  `json:"state"`
		SessionID *string `json:"session_id"`
		Reason    string  `json:"reason"`
		Secrets   []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	if err := json.Unmarshal([]byte(stdout), &read); code != 0 || err != nil || read.State != "pending" || read.SessionID == nil ||
		*read.SessionID != "session-a" || read.Reason != reasonA || len(read.Secrets) != 1 || read.Secrets[0].Name != "TEST_SECRET" {
		t.Fatalf("session B's status of A's request: exit %d, stdout %q, stderr %q (%v); want it pending, of session-a, with A's reason and TEST_SECRET", code, stdout, stderr, err)
	}

	if code, stdout, stderr = as("session-b", "cancel", asked.RequestID); code != 1 || !strings.Contains(stderr, "NOT_YOURS") {
		t.Fatalf("session B cancelling A's request: exit %d, stdout %q, stderr %q; want NOT_YOURS", code, stdout, stderr)
	}
	if code, stdout, stderr = as("session-a", "cancel", asked.RequestID); code != 0 {
		t.Fatalf("session A cancelling its own request: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
	}
	if got := rig.requests(); len(got) != 2 || got[0].ID != asked.RequestID || got[0].State != "cancelled" ||
		got[1].ID != second.RequestID || got[1].State != "pending" {
		t.Fatalf("after A's cancel the requests are %+v; want A cancelled and B still pending", got)
	}
}
