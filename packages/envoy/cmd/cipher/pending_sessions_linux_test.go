package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTwoSessionsOnOneSignInKeepTheirOwnRequests(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	args := useTestSecret(firstTTL, "0s")
	before := rig.asks.Load()
	if code, out, stderr := rig.as("session-a", args...); code != exitPending || !strings.Contains(stderr, joinedLine) || !strings.Contains(stderr, rig.first.RequestID+" to ") {
		t.Fatalf("session A repeat: exit %d, stdout %q, stderr %q; want A's pending request", code, out, stderr)
	}
	args[2] = "review the invoices"
	code, out, stderr := rig.as("session-b", args...)
	rows := rig.requests()
	if code != exitPending || out != "" || len(rows) != 2 || rows[1].State != "pending" ||
		strings.Contains(stderr, rig.first.RequestID) || rig.asks.Load() != before+2 {
		t.Fatalf("session B ask: exit %d, stdout %q, stderr %q, rows %+v; want a separate pending request", code, out, stderr, rows)
	}
	for _, id := range []string{rows[0].ID, rows[1].ID} {
		if _, err := os.Stat(filepath.Join(rig.renewalDir(), renewalPendingDir, id)); err != nil {
			t.Fatalf("sign-in renewer has no pending marker for %s: %v", id, err)
		}
	}
	code, out, stderr = rig.as("session-b", "self", "--json")
	var self SelfResult
	if err := json.Unmarshal([]byte(out), &self); code != 0 || err != nil || len(self.PendingRequests) != 2 ||
		orDashPtr(self.PendingRequests[0].SessionID) != "session-a" || self.PendingRequests[0].Reason != "read the invoices" ||
		orDashPtr(self.PendingRequests[1].SessionID) != "session-b" || self.PendingRequests[1].Reason != "review the invoices" {
		t.Fatalf("self --json: exit %d, stdout %q, stderr %q; want both requests with their sessions and reasons", code, out, stderr)
	}
	code, out, stderr = rig.as("session-b", "self")
	if code != 0 || !strings.Contains(out, "pending request: "+rows[0].ID+" (session session-a)\n  reason: read the invoices") ||
		!strings.Contains(out, "pending request: "+rows[1].ID+" (session session-b)\n  reason: review the invoices") {
		t.Fatalf("self: exit %d, stdout %q, stderr %q; want both request IDs, sessions and reasons", code, out, stderr)
	}
	if code, out, stderr := rig.as("session-b", "cancel", rows[0].ID); code == 0 || !strings.Contains(stderr, "NOT_YOURS") {
		t.Fatalf("session B cancelling A: exit %d, stdout %q, stderr %q; want NOT_YOURS", code, out, stderr)
	}
	rig.broker.Decide(t, *rig.first.RecordID, true)
	if code, out, stderr := rig.as("session-b", args...); code != exitPending || out != "" || !strings.Contains(stderr, rows[1].ID+" to ") ||
		!strings.Contains(stderr, joinedLine) || len(rig.releasedGrants()) != 0 {
		t.Fatalf("session B after A's approval: exit %d, stdout %q, stderr %q, releases %v; want B to wait on its own request", code, out, stderr, rig.releasedGrants())
	}
	grant, _, live := rig.grantOf(rows[0].ID)
	if !live {
		t.Fatal("session A's approval did not create a grant")
	}
	if code, out, stderr := rig.as("session-b", "grant", "revoke", grant); code != 1 || !strings.Contains(stderr, "does not belong to this session") {
		t.Fatalf("session B revoking A's grant: exit %d, stdout %q, stderr %q; want the session refusal", code, out, stderr)
	}
	if code, out, stderr := rig.as("session-a", "grant", "revoke", grant); code != 0 {
		t.Fatalf("session A revoking its own grant: exit %d, stdout %q, stderr %q", code, out, stderr)
	}
}

func TestTheEnrollmentSessionTakesPrecedenceOverTheCLISession(t *testing.T) {
	t.Parallel()
	rig := newPendingRigOf(t, "TEST_SECRET", func(rig *renewalRig) {
		if _, err := rig.broker.Store.Pool.Exec(rig.ctx, `update enrollments set session_id=$2 where id=$1`,
			rig.enrollmentID, "enrolled-session"); err != nil {
			t.Fatal(err)
		}
	})
	var submittedSession string
	if err := rig.broker.Store.Pool.QueryRow(rig.ctx, `select session_id from requests where id=$1`, rig.first.RequestID).Scan(&submittedSession); err != nil {
		t.Fatal(err)
	}
	if submittedSession != "session-a" {
		t.Fatalf("stored session_id = %q, want the well-formed submitted ID for the wake", submittedSession)
	}
	for _, session := range []string{"", "different-omp-session", "malformed session"} {
		code, out, stderr := rig.as(session, "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", firstTTL, "--json")
		var answer RequestResult
		if err := json.Unmarshal([]byte(out), &answer); code != exitPending || err != nil || answer.RequestID != rig.first.RequestID {
			t.Fatalf("request with session %q: exit %d, stdout %q, stderr %q; want the enrollment's pending request", session, code, out, stderr)
		}
	}
	if code, out, stderr := rig.as("malformed session", "cancel", rig.first.RequestID); code != 0 {
		t.Fatalf("cancel with ignored session: exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	code, out, stderr := rig.as("malformed session", "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", firstTTL, "--json")
	var next RequestResult
	if err := json.Unmarshal([]byte(out), &next); code != exitPending || err != nil || next.RecordID == nil {
		t.Fatalf("replacement request: exit %d, stdout %q, stderr %q; want a new pending request", code, out, stderr)
	}
	var storedSession *string
	if err := rig.broker.Store.Pool.QueryRow(rig.ctx, `select session_id from requests where id=$1`, next.RequestID).Scan(&storedSession); err != nil {
		t.Fatal(err)
	}
	if storedSession != nil {
		t.Fatalf("new request stored session_id %q, want NULL so a wake uses the enrollment", *storedSession)
	}
	rig.broker.Decide(t, *next.RecordID, true)
	grant, _, live := rig.grantOf(next.RequestID)
	if !live {
		t.Fatal("approval did not create a live grant")
	}
	code, out, stderr = rig.as("", "self")
	if code != 0 || !strings.Contains(out, "grant: "+grant) ||
		!strings.Contains(out, "  session: enrolled-session\n  reason: read the invoices") {
		t.Fatalf("self: exit %d, stdout %q, stderr %q; want the grant with its session and reason", code, out, stderr)
	}
	if code, out, stderr := rig.as("malformed session", "grant", "revoke", grant); code != 0 {
		t.Fatalf("revoke with ignored session: exit %d, stdout %q, stderr %q", code, out, stderr)
	}
	if _, _, live = rig.grantOf(next.RequestID); live {
		t.Fatal("the revoked grant is still live")
	}
}

func TestAnEnrollmentCapDoesNotWaitOnOrNoteAnotherSessionsRequest(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	for i := 2; i <= 16; i++ {
		code, out, stderr := rig.as("session-"+strconv.Itoa(i), "request", "TEST_SECRET", "--reason", "read the invoices", "--ttl", firstTTL)
		if code != exitPending {
			t.Fatalf("session %d: exit %d, stdout %q, stderr %q; want a pending request", i, code, out, stderr)
		}
	}
	note := filepath.Join(rig.renewalDir(), renewalPendingDir, rig.first.RequestID)
	if err := os.Remove(note); err != nil {
		t.Fatalf("remove session A's pending marker before the control: %v", err)
	}
	code, out, stderr := rig.as("session-17", useTestSecret(firstTTL, "0s")...)
	if code != 1 || out != "" || !strings.Contains(stderr, "PENDING_REQUEST_LIMIT") || strings.Contains(stderr, "waiting for approval") {
		t.Fatalf("session 17: exit %d, stdout %q, stderr %q; want the cap refusal without joining or waiting", code, out, stderr)
	}
	if _, err := os.Stat(note); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session 17's refusal must not record session A's request: stat error = %v", err)
	}
}

func TestAPendingProfileRequestDoesNotSkipAnotherSessionsCheck(t *testing.T) {
	t.Parallel()
	github := newHeldGitHub(t)
	rig := newAppPendingRig(t, github)
	before := github.tokens.Load()
	code, out, stderr := rig.as("session-b", "APP_KEY", "--reason", "read the invoices", "--ttl", firstTTL, "--wait", "0s", "--", "true")
	rows := rig.requests()
	if code != exitPending || out != "" || len(rows) != 2 || rows[1].State != "pending" ||
		strings.Contains(stderr, rig.first.RequestID) || github.tokens.Load()-before != 1 {
		t.Fatalf("session B ask: exit %d, stdout %q, stderr %q, requests %+v, %d checks; want its own checked request",
			code, out, stderr, rows, github.tokens.Load()-before)
	}
}

// TestSelfAndStatusNameEachRequestsOwnSession: under an enrollment that records a session of its
// own, as a helper's does, session_id names that one session for every grant and pending request,
// so self --json and status --json name each request's own session and when it was made beside it.
func TestSelfAndStatusNameEachRequestsOwnSession(t *testing.T) {
	t.Parallel()
	rig := newPendingRigOf(t, "TEST_SECRET", func(rig *renewalRig) {
		if _, err := rig.broker.Store.Pool.Exec(rig.ctx, `update enrollments set session_id=$2 where id=$1`,
			rig.enrollmentID, "enrolled-session"); err != nil {
			t.Fatal(err)
		}
	})
	rig.broker.Decide(t, *rig.first.RecordID, true)
	grant, _, live := rig.grantOf(rig.first.RequestID)
	if !live {
		t.Fatal("session A's approval did not create a live grant")
	}
	code, out, stderr := rig.as("session-b", "request", "TEST_SECRET", "--reason", "review the invoices", "--ttl", otherTTL, "--json")
	var second RequestResult
	if err := json.Unmarshal([]byte(out), &second); code != exitPending || err != nil || second.RequestID == rig.first.RequestID {
		t.Fatalf("session B's request: exit %d, stdout %q, stderr %q; want a pending request of its own", code, out, stderr)
	}
	made := func(requestID string) time.Time {
		t.Helper()
		var at time.Time
		if err := rig.broker.Store.Pool.QueryRow(rig.ctx, `select created_at from requests where id=$1`, requestID).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}

	code, out, stderr = rig.as("session-b", "self", "--json")
	var self struct {
		Grants          []map[string]any `json:"grants"`
		PendingRequests []map[string]any `json:"pending_requests"`
	}
	if err := json.Unmarshal([]byte(out), &self); code != 0 || err != nil || len(self.Grants) != 1 || len(self.PendingRequests) != 1 || self.Grants[0]["grant_id"] != grant {
		t.Fatalf("self --json: exit %d, stdout %q, stderr %q; want grant %s and one pending request", code, out, stderr, grant)
	}
	requireOwnSession(t, "self --json, the grant", self.Grants[0], rig.first.RequestID, "session-a", made(rig.first.RequestID))
	requireOwnSession(t, "self --json, the pending request", self.PendingRequests[0], second.RequestID, "session-b", made(second.RequestID))

	for _, row := range []struct{ requestID, session string }{{rig.first.RequestID, "session-a"}, {second.RequestID, "session-b"}} {
		code, out, stderr := rig.as("session-b", "status", row.requestID, "--json")
		var status map[string]any
		if err := json.Unmarshal([]byte(out), &status); code != 0 || err != nil {
			t.Fatalf("status %s --json: exit %d, stdout %q, stderr %q", row.requestID, code, out, stderr)
		}
		requireOwnSession(t, "status "+row.requestID+" --json", status, "", row.session, made(row.requestID))
	}
}

// requireOwnSession checks one listed request: the enrollment's session in session_id, as before,
// the request's own session in request_session_id and when the broker wrote it in created_at.
func requireOwnSession(t *testing.T, what string, item map[string]any, requestID, session string, created time.Time) {
	t.Helper()
	if requestID != "" && item["request_id"] != requestID {
		t.Errorf("%s: request_id %v; want %s", what, item["request_id"], requestID)
	}
	if item["session_id"] != "enrolled-session" {
		t.Errorf("%s: session_id %v; want the enrollment's own session, enrolled-session", what, item["session_id"])
	}
	if item["request_session_id"] != session {
		t.Errorf("%s: request_session_id %v; want the request's own session, %s", what, item["request_session_id"], session)
	}
	text, _ := item["created_at"].(string)
	if at, err := time.Parse(time.RFC3339Nano, text); err != nil || !at.Equal(created) {
		t.Errorf("%s: created_at %v; want %s, when the broker wrote the request", what, item["created_at"], created.Format(time.RFC3339Nano))
	}
}
