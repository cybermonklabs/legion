package supervise

import "testing"

// A claim whose issue closed as done and is then started again — the child set back to todo, or a
// failed production check reopening it — continues the session it recorded rather than starting a
// fresh agent. Which runtime it is does not change the requirement: whatever the deployment's
// session store, the worker that comes back is the one that did the work.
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

	h.must(RequestRetry{Claim: testToken})
	h.wantState(StateLaunching)

	last := h.lastStartCall()
	if last.Method != "Resume" {
		t.Fatalf("the reopened claim was launched with %s, want Resume: A10 says a reopened done "+
			"child resumes each worker's old session, and a Spawn starts an agent that has read "+
			"none of the work it continues", last.Method)
	}
}
