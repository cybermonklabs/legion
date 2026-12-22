package daemon

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A pause stops a role in a turn at that turn's end, and a turn the agent starts after the pause
// puts the stop off no later than that turn's end. The pause's stop of a role in a turn answers
// that the role is in a turn (supervise.ErrInTurn), and its `pause_stop` row would ask again only
// pauseStopWait of the wall clock later; the end of the turn makes that row due at once
// (projectPause.turnOver, supervise.Deps.TurnOver). Roles A of issue X and B of issue Y are each in
// a turn when the project is paused, and each stop's row has answered so. A's turn ends, and A
// stops. B's turn ends and its agent starts another turn of its own at once: where that turn
// started before the stop's row ran again, the row answers once more that B is in a turn, and the
// end of the second turn stops B. Each role's process is stopped once.
//
// The control is the hook taken out (reports/agents-a-pause-expedite-off.patch, which drops the
// daemon's supervise.Deps.TurnOver): the rows then wait pauseStopWait of the wall clock, and the
// test fails at A's wait.
func TestAPauseStopsARoleInATurnAtThatTurnsEnd(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.AdmissionCap = 8 })
	X, Y := r.issue(1), r.issue(2)
	A, B := r.token(X, claim.RoleImplementer), r.token(Y, claim.RoleImplementer)
	r.seed(r.root(X, phase.Implementing), r.running(X, claim.RoleImplementer, supervise.StateWorking))
	r.seed(r.root(Y, phase.Implementing), r.running(Y, claim.RoleImplementer, supervise.StateWorking))
	r.boot()

	pause := r.pauseProject()
	inTurn := func(token claim.Token) int {
		want := fmt.Sprintf("pause %d's stop of %s waits for the claim's turn to end", pause.ID, token)
		n := 0
		for _, line := range r.lines("outbox row waits") {
			if text, _ := line["error"].(string); strings.Contains(text, want) {
				n++
			}
		}
		return n
	}
	// Each stop has asked once and been told its role is in a turn, so its row waits.
	for _, token := range []claim.Token{A, B} {
		r.eventually(fmt.Sprintf("the pause's stop of %s to wait for its turn", token), func() bool { return inTurn(token) >= 1 })
		if c := r.claim(token); c.State != supervise.StateWorking {
			t.Fatalf("%s is %s once the pause asked its stop, want its turn still running", token, c.State)
		}
	}

	// A's turn ends, and A stops.
	r.handle(A, supervise.StreamTurnEnd{Claim: A})
	r.awaitState(A, supervise.StateQueued, "the pause stops A at its turn's end")

	// B's turn ends, and its agent starts another turn of its own at once. A stop that ran between
	// the two left B queued, and the second turn's events find no process; otherwise the stop
	// asked again during the second turn, and its end stops B.
	asked := inTurn(B)
	r.handle(B, supervise.StreamTurnEnd{Claim: B})
	r.handle(B, supervise.StreamTurnStart{Claim: B})
	r.eventually(fmt.Sprintf("%s to be stopped, or its stop to ask again during the turn it started after the pause", B), func() bool {
		return r.claim(B).State == supervise.StateQueued || inTurn(B) > asked
	})
	r.handle(B, supervise.StreamTurnEnd{Claim: B})
	r.awaitState(B, supervise.StateQueued, "the pause stops B at the end of the turn it started after the pause")

	for _, token := range []claim.Token{A, B} {
		if got := r.rt.suspendedOf(token); got != 1 {
			t.Fatalf("%s's process was stopped %d times, want once at its turn's end", token, got)
		}
		if c := r.claim(token); c.Session != "ses-"+string(token) {
			t.Fatalf("%s after its stop holds session %q, want its session kept", token, c.Session)
		}
	}
	t.Logf("asks of B's stop answered in a turn: %d", inTurn(B))
}
