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
	for _, token := range []claim.Token{A, B} {
		r.eventually(fmt.Sprintf("the pause's stop of %s to wait for its turn", token), func() bool { return inTurn(token) >= 1 })
		if c := r.claim(token); c.State != supervise.StateWorking {
			t.Fatalf("%s is %s once the pause asked its stop, want its turn still running", token, c.State)
		}
	}

	r.handle(A, supervise.StreamTurnEnd{Claim: A})
	r.awaitState(A, supervise.StateQueued, "the pause stops A at its turn's end")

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

	if err := runner.execute(r.ctx, row); err != nil {
		t.Fatalf("the stop row's run after the turn: %v", err)
	}
	if c := machine.Claim(); c.State != supervise.StateQueued || c.Session != "ses-implementer" || len(rt.CallsOf("Stop")) != 1 {
		t.Fatalf("after its turn the implementer is %s on %q after %d stops, want queued, its session kept, stopped once",
			c.State, c.Session, len(rt.CallsOf("Stop")))
	}
}
