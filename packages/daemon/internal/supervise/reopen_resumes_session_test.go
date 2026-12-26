package supervise

import "testing"

func TestAReopenedClosedClaimResumesTheSessionItKept(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	if before := h.claim(); before.Session != session {
		t.Fatalf("claim %+v before the close, want it recording session %s", before, session)
	}

	h.must(RequestIssueClose{Claim: testToken})
	h.restart()
	if kept := h.claim(); kept.Session != session {
		t.Fatalf("claim %+v after the close, want the session kept for the reopen", kept)
	}

	h.must(RequestRetry{Claim: testToken, From: AskedLaunch()})
	h.wantState(StateLaunching)

	last := h.lastStartCall()
	if last.Method != "Resume" {
		t.Fatalf("the reopened claim was launched with %s, want Resume: A10 says a reopened done "+
			"child resumes each worker's old session, and a Spawn starts an agent that has read "+
			"none of the work it continues", last.Method)
	}
}
