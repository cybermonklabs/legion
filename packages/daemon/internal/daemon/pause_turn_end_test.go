package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
// The control is the hook taken out (agents-a-pause-expedite-off.patch, which drops the daemon's
// supervise.Deps.TurnOver): the rows then wait pauseStopWait of the wall clock, and the test fails
// at A's wait.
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

// A turn that ends while the pause's stop row of its claim is held by the row's run — after the
// claim answered that run that it is in a turn, before the run's retry is written — still stops
// the role at once. The end's word (projectPause.turnOver) finds the row held, its due moment
// already past, and moves nothing; the retry then writes pauseStopWait out. The run reads the
// claim's turn again once its retry stands (pauseStopInTurn) and makes the row due. The test holds
// the run at that point by making the lane's own steps itself — the claim of the row
// (record.Store.ClaimRow), its run (outbox.execute) and its settle (outbox.settle) — and ends the
// turn between the run and the settle.
//
// The control is the settle's follow-up taken out (agents-a-pause-expedite-held-off.patch): the
// row then waits pauseStopWait out, and the test fails at its read of the row's due moment.
func TestATurnThatEndsWhileItsStopRowIsHeldStillStopsTheRole(t *testing.T) {
	t.Parallel()
	r := newPauseRig(t)
	sup, rt := r.supervisor()
	r.pauses.supervisor = sup
	sup.deps.TurnOver = r.pauses.turnOver
	token := mustClaimToken(t, pauseIssue, claim.RoleImplementer)
	machine := launchedClaimAs(t, sup, pauseIssue, pauseIssue, claim.RoleImplementer, "ses-implementer", token)
	if _, err := r.st.PutClaim(r.ctx, machine.Claim()); err != nil {
		t.Fatalf("store the implementer's claim: %v", err)
	}
	if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("the implementer's turn starts: %v", err)
	}
	r.pauseLegion()

	listed := record.OutboxRow{Kind: record.OutboxKindSupervise}
	if err := r.pool.QueryRow(r.ctx, `select id, issue, payload from outbox where kind = 'supervise' and issue = $1
		and payload->>'op' = 'pause_stop' and payload->>'role' = $2`, pauseIssue, string(claim.RoleImplementer)).
		Scan(&listed.ID, &listed.Issue, &listed.Payload); err != nil {
		t.Fatalf("read the pause's stop row of the implementer: %v", err)
	}
	records := record.NewStore()
	var row record.OutboxRow
	var claimed bool
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, claimed, err = records.ClaimRow(ctx, tx, listed.ID, time.Now(), outboxLease)
		return err
	}); err != nil || !claimed {
		t.Fatalf("claim the stop row as a lane does = %v, %v; want it claimed", claimed, err)
	}
	runner := &outbox{pool: r.pool, records: records, supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	ran := runner.execute(r.ctx, row)
	if ran == nil || !strings.Contains(ran.Error(), "waits for the claim's turn to end") {
		t.Fatalf("the stop row's run in the implementer's turn = %v, want it to wait for the turn", ran)
	}

	// The turn ends while the run holds the row, before its settle.
	if err := machine.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("the implementer's turn ends: %v", err)
	}
	if moved := r.lines(pauseStopAskedAtTurnEndLine); len(moved) != 0 {
		t.Fatalf("the turn's end made the row due while its run held it (%v), want it to move nothing: the case is not the one this test holds", moved)
	}
	if c := machine.Claim(); c.State != supervise.StateIdle || len(rt.CallsOf("Stop")) != 0 {
		t.Fatalf("after its turn's end the implementer is %s after %d stops, want idle and not yet stopped", c.State, len(rt.CallsOf("Stop")))
	}

	runner.settle(r.ctx, row, ran)
	settled := time.Now()
	var nextAt time.Time
	var leased bool
	if err := r.pool.QueryRow(r.ctx, `select next_at, lease_token <> '' from outbox where id = $1`, row.ID).Scan(&nextAt, &leased); err != nil {
		t.Fatalf("read the stop row after its settle: %v", err)
	}
	if leased || nextAt.After(settled) {
		t.Fatalf("after its settle the stop row is due at %s (leased %v), want it free and due by %s: the turn it waited on is over",
			nextAt, leased, settled)
	}

	// The row's next run stops the role.
	if err := runner.execute(r.ctx, row); err != nil {
		t.Fatalf("the stop row's run after the turn: %v", err)
	}
	if c := machine.Claim(); c.State != supervise.StateQueued || c.Session != "ses-implementer" || len(rt.CallsOf("Stop")) != 1 {
		t.Fatalf("after its turn the implementer is %s on %q after %d stops, want queued, its session kept, stopped once",
			c.State, c.Session, len(rt.CallsOf("Stop")))
	}
}
