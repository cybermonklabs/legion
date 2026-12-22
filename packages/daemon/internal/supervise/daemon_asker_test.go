package supervise

import "testing"

func TestTheDaemonsFreshSessionTakesItsTurnInTheWakePacing(t *testing.T) {
	t.Parallel()
	if exemptWake(RequestFreshSession{By: AskedByDaemon}) {
		t.Error("the daemon's fresh session bypassed wake pacing")
	}
	if exemptWake(RequestAskedRetry{By: AskedByDaemon}) {
		t.Error("the daemon's retry in a new session bypassed wake pacing")
	}
	if !exemptWake(RequestFreshSession{By: AskedByOperator}) {
		t.Error("control: an operator's fresh session did not bypass wake pacing")
	}
	reason, err := forgottenBy(AskedByDaemon)
	const want = "the daemon's own recovery of this agent started it in a new session"
	if err != nil || reason != want {
		t.Fatalf("daemon's fresh-session record = %q, %v; want %q", reason, err, want)
	}
}
