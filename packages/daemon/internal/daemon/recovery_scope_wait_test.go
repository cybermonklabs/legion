package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestTheDaemonRunsItsOwnRecoveryAfterIssueGenerationMoves(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root, failed, fresh, shim := queueScopeWaitFreshSession(r, 960)
	launches := len(r.rt.launchesOf(failed.Token))
	r.sameSessionAndLaunches(failed, launches, "before moving the issue generation")
	wantScopeRecoveryMark(r, failed, fresh, record.RecoveryQueued, 0)

	runner := r.d.outbox.Load()
	if runner == nil {
		t.Fatal("the daemon did not attach its outbox")
	}
	// Move the issue, not the claim, its launch, or its tree. The held row
	// must still carry the old issue generation through the descriptor.
	var payload record.SuperviseRequest
	if err := store.TransactScoped(r.ctx, runner.pool, "move the issue generation while its recovery is queued",
		treelock.ForIssueIfRecorded(root.Key), func(ctx context.Context, tx pgx.Tx) error {
			var raw []byte
			if err := tx.QueryRow(ctx, `select payload from outbox where id = $1 and issue = $2 and coalesce(lease_token, '') = ''`,
				fresh.id, root.Key).Scan(&raw); err != nil {
				return fmt.Errorf("read the original unleased recovery row: %w", err)
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `update issues set generation = generation + 1 where key = $1 and tree = $2 and generation = $3`,
				root.Key, root.Tree, root.Generation)
			if err != nil || tag.RowsAffected() != 1 {
				return fmt.Errorf("move the recorded generation: %v, rows %d", err, tag.RowsAffected())
			}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	token, err := payload.ClaimOf(r.project, root.Key)
	if err != nil || token != failed.Token || payload.Tree != root.Tree || payload.Generation != root.Generation {
		t.Fatalf("queued recovery names claim %s, tree %s, issue generation %d (%v); want %s, %s, %d",
			token, payload.Tree, payload.Generation, err, failed.Token, root.Tree, root.Generation)
	}
	if got := r.recordOf(root.Key); got == nil || got.Generation != root.Generation+1 || got.Tree != root.Tree ||
		got.TreeRun() != root.TreeRun() || got.Phase != phase.Admitted {
		t.Fatalf("issue after moving its generation = %+v, want generation %d in the same admitted tree %s at run %d",
			got, root.Generation+1, root.Tree, root.TreeRun())
	}
	r.sameSessionAndLaunches(failed, launches, "after moving the issue generation but before releasing the recovery")
	wantScopeRecoveryMark(r, failed, fresh, record.RecoveryQueued, 0)

	wantScopeFreshSession(r, failed, fresh, launches, shim)
}

func TestTheDaemonRunsItsOwnRecoveryAfterAProjectPause(t *testing.T) {
	t.Parallel()
	t.Run("fresh session", func(t *testing.T) {
		t.Parallel()
		r := newOwnRecoveryRig(t)
		_, failed, fresh, shim := queueScopeWaitFreshSession(r, 961)
		launches := len(r.rt.launchesOf(failed.Token))
		leased := leaseScopeRecovery(r, fresh)
		r.pauseProject()
		retryAt := wantLeasedScopeRecoveryToWait(r, failed, fresh, leased, "project is paused", launches)
		wantScopeRecoveryHeldForPause(r, failed, fresh, retryAt)

		r.resumeProject()
		wantScopeFreshSession(r, failed, fresh, launches, shim)
	})
	t.Run("compaction", func(t *testing.T) {
		t.Parallel()
		r := newOwnRecoveryRig(t)
		root := r.root(r.issue(962), phase.Implementing)
		worker := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
		r.seed(root, worker)
		r.boot()
		sh := r.dialShim(pauseRigBootToken(worker.Token))
		for seq := uint64(1); seq <= 6; seq++ {
			r.providerError(worker.Token, worker.Generation, seq, 529)
		}
		r.awaitEffect(worker.Issue, "compact", "provider-errors")
		compact := r.effects(worker.Issue).wantStep(t, "before the project pause", "compact", "provider-errors", 1)

		// A running turn keeps the pause's own stop from ending the session
		// we need to compact. End it only after resume has cancelled that stop.
		r.handle(worker.Token, supervise.StreamTurnStart{Claim: worker.Token})
		r.awaitState(worker.Token, supervise.StateWorking, "the implementer works through the pause")
		launches := len(r.rt.launchesOf(worker.Token))
		leased := leaseScopeRecovery(r, compact)
		r.pauseProject()
		retryAt := wantLeasedScopeRecoveryToWait(r, worker, compact, leased, "project is paused", launches)
		wantScopeRecoveryHeldForPause(r, worker, compact, retryAt)
		r.resumeProject()
		r.handle(worker.Token, supervise.StreamTurnEnd{Claim: worker.Token})
		r.awaitState(worker.Token, supervise.StateIdle, "the turn finished after the project resumed")

		r.makeRecoveryDue(compact)
		for {
			switch f := sh.next().(type) {
			case shimwire.NegotiateProtocol:
				sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				sh.answerState(f.ID, false)
			case shimwire.Prompt:
				sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			case shimwire.Handoff:
				// The real handoff has reached this session. Until the shim
				// answers, that attempt is acting, not a recorded success.
				wantScopeRecoveryMark(r, worker, compact, record.RecoveryActing, worker.Generation)
				sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeHandoff, Success: true, Data: []byte(`{}`)})
				r.awaitFinished(compact)
				r.sameSessionAndLaunches(worker, launches, "after compaction on the resumed project")
				r.effects(worker.Issue).want(t, "after the compaction", []string{"compact"}, nil)
				wantScopeRecoveryMark(r, worker, compact, record.RecoveryRan, worker.Generation)
				return
			default:
				t.Fatalf("the resumed implementer received %#v, want the recovery handoff", f)
			}
		}
	})
}

func TestTheDaemonRunsItsOwnRecoveryAfterAnEarlyDaemonStop(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	// The existing serve latch holds the old runtime's store open while it
	// shuts down. It does not set or replace the recovery server's stop flag.
	servingReleased := make(chan struct{})
	releaseServing := sync.OnceFunc(func() { close(servingReleased) })
	defer releaseServing()
	r.o.beforeServingLatched = func(context.Context) { <-servingReleased }
	_, failed, fresh, shim := queueScopeWaitFreshSession(r, 963)
	launches := len(r.rt.launchesOf(failed.Token))
	leased := leaseScopeRecovery(r, fresh)

	sup := r.supervisor()
	// Keep the actual failed machine available across the stop so the
	// effect reaches the API stop check, not a failed machine lookup.
	_, releaseClaim, found, err := sup.MachineOf(t.Context(), failed.Token)
	if err != nil || !found {
		t.Fatalf("pin the failed claim for shutdown: found=%t, err=%v", found, err)
	}
	defer releaseClaim()
	r.d.cancel()
	testwait.Receive(t, "supervision to cancel after announcing the daemon stop", sup.ctx.Done())
	wantLeasedScopeRecoveryToWait(r, failed, fresh, leased, "daemon is stopping", launches)

	releaseServing()
	r.o.beforeServingLatched = nil
	r.restart()
	r.sameSessionAndLaunches(failed, launches, "on the next daemon before releasing the recovery")
	wantScopeRecoveryMark(r, failed, fresh, record.RecoveryQueued, 0)
	wantScopeFreshSession(r, failed, fresh, launches, shim)
}

func queueScopeWaitFreshSession(r *ownRecoveryRig, issue int) (record.Issue, supervise.Claim, ownRecoveryRow, *shim) {
	r.t.Helper()
	root := r.root(r.issue(issue), phase.Admitted)
	architect := r.running(root.Key, claim.RoleArchitect, supervise.StateIdle)
	// The architect already took its entry's work. Without that entry and
	// receipt, boot queues an ordinary start, which takes precedence over recovery.
	const entry = 1
	architect.LastReady = r.clock.Now()
	architect.GivenEntry, architect.ServedEntry = entry, entry
	r.seed(root, architect)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: architect.Role, Claim: architect.Token,
			Entry: entry, EntryTask: "Take the tree up.", EntryRaisedAt: architect.LastReady})
	}); err != nil {
		r.t.Fatalf("seed the architect's served entry: %v", err)
	}
	r.boot()
	sh := r.dialShim(pauseRigBootToken(architect.Token))
	r.providerError(architect.Token, architect.Generation, 1, 400)
	failed := r.awaitState(architect.Token, supervise.StateFailed, "the architect failed before recovery is queued")
	r.arm(root.Key, record.ArchitectClaimUnreachable, "before queuing the first unreachable recovery")
	r.pass("queue-unreachable-recovery")
	fresh := r.effects(root.Key).wantStep(r.t, "the architect's first unreachable recovery", "fresh_session", "claim-unreachable", 1)
	return root, failed, fresh, sh
}

// Hold the lane with the rig's normal test hook, then claim this row with
// the real store to choose exactly when its leased attempt crosses the gate.
func leaseScopeRecovery(r *ownRecoveryRig, recovery ownRecoveryRow) record.OutboxRow {
	r.t.Helper()
	var leased record.OutboxRow
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		var err error
		// The test hold may already have moved next_at into the future.
		leased, found, err = r.records.ClaimRow(ctx, tx, recovery.id, r.later().Add(time.Hour), time.Hour)
		if err != nil || !found || leased.LeaseToken == "" {
			return fmt.Errorf("lease recovery row %d: found=%t, err=%v", recovery.id, found, err)
		}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	return leased
}

func wantLeasedScopeRecoveryToWait(r *ownRecoveryRig, c supervise.Claim, recovery ownRecoveryRow, leased record.OutboxRow, reason string, launches int) time.Time {
	r.t.Helper()
	r.sameSessionAndLaunches(c, launches, "before the leased recovery tries to act")
	wantScopeRecoveryMark(r, c, recovery, record.RecoveryQueued, 0)
	if n := r.count(`select count(*) from outbox where id = $1 and lease_token = $2 and lease_until > now()`, leased.ID, leased.LeaseToken); n != 1 {
		r.t.Fatalf("recovery row %d has no live lease when it should encounter the wait", leased.ID)
	}
	runner := r.d.outbox.Load()
	if runner == nil {
		r.t.Fatal("the daemon did not attach its outbox")
	}
	// The lane would already be cancelled during shutdown. Drive its real
	// descriptor and settlement on the test context to observe the API wait.
	ctx := r.t.Context()
	err := runner.execute(ctx, leased)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), reason) {
		r.t.Fatalf("leased recovery row %d returned %v, want a wait because the %s", leased.ID, err, reason)
	}
	runner.settle(ctx, leased, err)

	r.sameSessionAndLaunches(c, launches, "after the leased recovery waited")
	r.effects(c.Issue).want(r.t, "after the leased recovery waited", []string{recovery.op}, nil)
	var leaseToken, lastError string
	var attempts int
	var retryAt time.Time
	if err := r.pool.QueryRow(ctx, `select coalesce(lease_token, ''), last_error, attempts, next_at from outbox where id = $1`, leased.ID).
		Scan(&leaseToken, &lastError, &attempts, &retryAt); err != nil {
		r.t.Fatalf("the waiting row %d did not survive settlement: %v", leased.ID, err)
	}
	if leaseToken != "" || attempts != leased.Attempts+1 || !strings.Contains(lastError, reason) {
		r.t.Fatalf("waiting row %d = lease %q, attempts %d, error %q; want no lease, attempt %d and the wait reason %q",
			leased.ID, leaseToken, attempts, lastError, leased.Attempts+1, reason)
	}
	wantScopeRecoveryMark(r, c, recovery, record.RecoveryQueued, 0)
	return retryAt
}

func wantScopeRecoveryHeldForPause(r *ownRecoveryRig, c supervise.Claim, row ownRecoveryRow, due time.Time) {
	r.t.Helper()
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.records.PauseHeldRows(ctx, tx, r.cfg.Project, due)
		if err != nil {
			return err
		}
		for _, candidate := range held {
			if candidate.ID == row.id && candidate.Claim == c.Token {
				return nil
			}
		}
		return fmt.Errorf("the project pause did not hold due recovery row %d for %s after the lease was released", row.id, c.Token)
	}); err != nil {
		r.t.Fatal(err)
	}
}

func wantScopeFreshSession(r *ownRecoveryRig, old supervise.Claim, row ownRecoveryRow, launches int, sh *shim) {
	r.t.Helper()
	fresh := r.fresh(old, row, launches, sh)
	if fresh.Token != old.Token || fresh.Issue != old.Issue || fresh.Tree != old.Tree || fresh.Session == old.Session {
		r.t.Fatalf("replacement = %s on %s in %s, session %q; want a new session for %s on %s in %s",
			fresh.Token, fresh.Issue, fresh.Tree, fresh.Session, old.Token, old.Issue, old.Tree)
	}
	r.effects(old.Issue).want(r.t, "after the fresh session registered", []string{"fresh_session"}, nil)
	wantScopeRecoveryMark(r, old, row, record.RecoveryRan, old.Generation)
}

func wantScopeRecoveryMark(r *ownRecoveryRig, c supervise.Claim, row ownRecoveryRow, outcome record.RecoveryOutcome, actingLaunch uint64) {
	r.t.Helper()
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		mark, found, err := r.records.RecoveryMark(ctx, tx, c.Token, record.RecoveryCase(row.caseName))
		if err != nil {
			return err
		}
		if !found || mark.Outcome != outcome || mark.Step != row.step || string(mark.Op) != row.op || mark.ActingLaunch != actingLaunch ||
			mark.Refusal != "" || !mark.ToldAt.IsZero() || mark.EndedAt.IsZero() != (outcome != record.RecoveryRan) {
			return fmt.Errorf("mark for %s row %d = %+v (found=%t), want %s %s step %d at acting launch %d, no refusal or notice",
				c.Token, row.id, mark, found, outcome, row.op, row.step, actingLaunch)
		}
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
}
