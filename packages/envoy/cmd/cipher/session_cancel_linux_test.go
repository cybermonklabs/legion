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

// TestASessionOfASignInCancelsOnlyItsOwnRequest: session A asks for the human-tier TEST_SECRET and
// waits for its person. Session B, asking for it for another lifetime, is refused REQUEST_PENDING
// naming A's request, session A and A's reason, and calling it no request of B's; B's cancel of
// A's request is refused NOT_THIS_SESSION naming session A, and the request stays pending; B's
// status of it names session A, A's reason and the name; and A's own cancel ends it.
func TestASessionOfASignInCancelsOnlyItsOwnRequest(t *testing.T) {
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

	code, stdout, stderr = as("session-b", "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", "15m")
	// Errorf, not Fatalf: the cancel below is the defect this test exists for, so a wrong refusal
	// here still lets the run show what the cancel does.
	for _, want := range []string{"(REQUEST_PENDING)", asked.RequestID, "session-a", reasonA, "not this session's"} {
		if code != 1 || !strings.Contains(stderr, want) {
			t.Errorf("session B's request beside A's: exit %d, stdout %q, stderr %q; want exit 1 and stderr saying %q", code, stdout, stderr, want)
			break
		}
	}
	t.Logf("session B's request beside A's: %s", stderr)

	code, stdout, stderr = as("session-b", "cancel", asked.RequestID)
	if code != 1 || !strings.Contains(stderr, "(NOT_THIS_SESSION)") || !strings.Contains(stderr, "session-a") {
		t.Fatalf("session B cancelling A's request: exit %d, stdout %q, stderr %q; want exit 1, NOT_THIS_SESSION naming session-a", code, stdout, stderr)
	}
	t.Logf("session B cancelling A's request: %s", stderr)
	if got := rig.requests(); len(got) != 1 || got[0].ID != asked.RequestID || got[0].State != "pending" {
		t.Fatalf("after session B's cancel the sign-in's requests are %+v; want A's request %s still pending", got, asked.RequestID)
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

	if code, stdout, stderr = as("session-a", "cancel", asked.RequestID); code != 0 {
		t.Fatalf("session A cancelling its own request: exit %d, stdout %q, stderr %q; want 0", code, stdout, stderr)
	}
	if got := rig.requests(); len(got) != 1 || got[0].State != "cancelled" {
		t.Fatalf("after session A's cancel the sign-in's requests are %+v; want A's request cancelled", got)
	}
}
