package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestTheDaemonRunsItsOwnRecoveryReplayAfterLaunchMoved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		op   string
		step int
	}{
		{"G5 direct fresh session", "fresh_session", 2},
		{"L3 compaction fallback", "compact", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwnRecoveryRig(t)
			if tc.op == "compact" {
				r.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}
			}
			c, row, oldShim := bootRecoveryReplay(t, r, tc.op, tc.step)
			launches, stops := len(r.rt.launchesOf(c.Token)), recoveryReplayStops(r, c.Token)
			interruptRecoveryFinish(t, r, c, row, oldShim)

			r.awaitLaunch(c.Token, launches+1)
			launch := lastLaunch(t, r.rt.Runtime, c.Token)
			if launch.Generation != c.Generation+1 || launch.ResumeSessionFile != "" {
				t.Fatalf("first fresh launch = %+v; want generation %d and no session to resume", launch, c.Generation+1)
			}
			// The replacement can accept a fresh session. Leaving it still starting
			// could let a refusal hide a replay that tried to act again.
			r.dialShim(launch.BootToken)
			r.awaitState(c.Token, supervise.StateShimConnected, "the replacement shim connected")
			session := c.Session + "-replacement"
			r.handle(c.Token, supervise.RequestRegister{Claim: c.Token, Generation: launch.Generation, Session: session,
				SessionFile: "/sessions/" + session + ".jsonl", PluginContract: c.PluginContract})
			r.handle(c.Token, supervise.RequestReady{Claim: c.Token, Generation: launch.Generation, Session: session})
			replacement := r.stored(c.Token)
			if !supervise.SaidReady(replacement.State) || replacement.State == supervise.StateWorking ||
				replacement.Generation != c.Generation+1 || replacement.Session != session || replacement.Abandoned.Session != c.Session {
				t.Fatalf("before replay: replacement = %+v; want generation %d, ready in %q with %q left behind", replacement, c.Generation+1, session, c.Session)
			}
			r.sameSessionAndLaunches(replacement, launches+1, "before replay")
			wantRecoveryReplay(t, r, c, row, record.RecoveryActing, true)
			if got := recoveryReplayStops(r, c.Token); got != stops+1 {
				t.Fatalf("before replay: fresh session stopped the old process %d times, want one", got-stops)
			}

			r.makeRecoveryDue(row)
			r.awaitFinished(row)
			r.sameSessionAndLaunches(replacement, launches+1, "after replay at the later launch")
			if got := recoveryReplayStops(r, c.Token); got != stops+1 {
				t.Fatalf("replay stopped the replacement process: %d stops since the first attempt, want one", got-stops)
			}
			wantRecoveryReplay(t, r, c, row, record.RecoveryRan, false)
		})
	}
}

func TestTheDaemonRunsItsOwnRecoveryReplayAtTheSameLaunch(t *testing.T) {
	t.Parallel()
	t.Run("R1 committed fallback before its first effect", func(t *testing.T) {
		t.Parallel()
		r := newOwnRecoveryRig(t)
		c, row, oldShim := bootRecoveryReplay(t, r, "compact", 1)
		launches, stops := len(r.rt.launchesOf(c.Token)), recoveryReplayStops(r, c.Token)
		// Recreate the committed state after BeforeAct, without pretending to
		// cut the process at that instruction. Compaction is possible on this
		// shim, so a replay that reads the queued op instead of the mark will
		// ask for a handoff and never reach its fresh launch.
		writeRecoveryReplayFixture(t, r, c.Issue, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.StartFallback(ctx, tx, c.Token, record.RecoveryProviderErrors, 1, 2, c.Generation)
		})
		wantRecoveryReplay(t, r, c, row, record.RecoveryActing, true)
		r.sameSessionAndLaunches(c, launches, "before the fallback's first effect")

		fresh := r.fresh(c, row, launches, oldShim)
		if fresh.Generation != c.Generation+1 || recoveryReplayStops(r, c.Token) != stops+1 {
			t.Fatalf("fallback replay did not replace just the original launch: generation %d from %d, stops %d from %d",
				fresh.Generation, c.Generation, recoveryReplayStops(r, c.Token), stops)
		}
		wantRecoveryReplay(t, r, c, row, record.RecoveryRan, false)
	})
	t.Run("R3 admitted fresh session before its launch write", func(t *testing.T) {
		t.Parallel()
		r := newOwnRecoveryRig(t)
		var block, cut atomic.Bool
		token := r.token(r.issue(945), claim.RoleImplementer)
		r.o.checkLaunch = func(_ context.Context, c supervise.Claim) error {
			if c.Token == token && block.Load() && c.Session == "" {
				cut.Store(true)
				return errors.New("interrupt the fresh session after admission and before its launch write")
			}
			return nil
		}
		c, row, oldShim := bootRecoveryReplay(t, r, "fresh_session", 2)
		launches, stops := len(r.rt.launchesOf(c.Token)), recoveryReplayStops(r, c.Token)
		block.Store(true)
		interruptRecoveryFinish(t, r, c, row, oldShim)
		if !cut.Load() {
			t.Fatal("the first attempt did not reach the launch check after leaving the old session")
		}

		queued := r.stored(c.Token)
		if queued.State != supervise.StateQueued || queued.Generation != c.Generation || queued.Locator != nil ||
			queued.Session != "" || queued.SessionFile != "" || queued.Abandoned.Session != c.Session ||
			len(r.rt.launchesOf(c.Token)) != launches || recoveryReplayStops(r, c.Token) != stops+1 {
			t.Fatalf("before replay: claim = %+v; want queued at generation %d with %q left behind, one stop and no launch", queued, c.Generation, c.Session)
		}
		wantRecoveryReplay(t, r, c, row, record.RecoveryActing, true)
		block.Store(false)

		fresh := r.fresh(c, row, launches)
		if fresh.Generation != c.Generation+1 || recoveryReplayStops(r, c.Token) != stops+1 {
			t.Fatalf("replay of the queued claim should start once without another stop: generation %d from %d, stops %d from %d",
				fresh.Generation, c.Generation, recoveryReplayStops(r, c.Token), stops)
		}
		wantRecoveryReplay(t, r, c, row, record.RecoveryRan, false)
	})
}

func bootRecoveryReplay(t *testing.T, r *ownRecoveryRig, op string, step int) (supervise.Claim, ownRecoveryRow, *shim) {
	t.Helper()
	root := r.root(r.issue(945), phase.Implementing)
	c := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
	r.seed(root, c)
	r.boot()
	sh := r.dialShim(pauseRigBootToken(c.Token))
	r.awaitState(c.Token, supervise.StateIdle, "the fixture claim can act before replay")
	registerProjectController(t, r.pool, r.cfg.Project)
	c = r.stored(c.Token)
	// Provider-errors has no separate already-ready fast path that could
	// hide a broken acting-launch check in the later-launch cases.
	writeRecoveryReplayFixture(t, r, root.Key, func(ctx context.Context, tx pgx.Tx) error {
		return record.EnqueueRecovery(ctx, tx, r.records, root, c.Token, c.Role, record.RecoveryProviderErrors, step, 0, r.dueNow())
	})
	return c, r.effects(root.Key).wantStep(t, "before the first attempt", op, "provider-errors", step), sh
}

func writeRecoveryReplayFixture(t *testing.T, r *ownRecoveryRig, issue string, write func(context.Context, pgx.Tx) error) {
	t.Helper()
	if err := store.TransactScoped(r.ctx, r.pool, "prepare a durable recovery replay fixture", treelock.ForIssueIfRecorded(issue), write); err != nil {
		t.Fatal(err)
	}
}

// Let runRecovery commit BeforeAct and enter the real fresh-session path. Refuse
// only its completion write, then leave the same row to be leased again. This
// produces the durable input to replay without killing the test's daemon.
func interruptRecoveryFinish(t *testing.T, r *ownRecoveryRig, c supervise.Claim, row ownRecoveryRow, oldShim *shim) {
	t.Helper()
	if _, err := r.pool.Exec(r.ctx, `alter table recoveries add constraint recovery_replay_unfinished
		check (outcome in ('queued', 'acting')) not valid`); err != nil {
		t.Fatalf("install the recovery finish fault: %v", err)
	}
	entered, release := r.rt.gateStop(t, c.Token)
	r.makeRecoveryDue(row)
	testwait.Receive(t, "the first recovery's stop, after its acting mark committed", entered)
	r.runRecovery.Store(0)
	wantRecoveryReplay(t, r, c, row, record.RecoveryActing, true)
	if err := oldShim.conn.Close(); err != nil {
		t.Fatalf("close the old stream once the recovery stops its process: %v", err)
	}
	r.eventually("the listener to release the old stream", func() bool { return !r.built.connected(c.Token) })
	release()
	r.eventually("the interrupted finish to leave its row for replay", func() bool {
		return strings.Contains(r.logs.String(), "recovery_replay_unfinished") &&
			r.count(`select count(*) from outbox where id = $1 and coalesce(lease_token, '') = ''`, row.id) == 1
	})
	if _, err := r.pool.Exec(r.ctx, `alter table recoveries drop constraint recovery_replay_unfinished`); err != nil {
		t.Fatalf("remove the recovery finish fault: %v", err)
	}
}

func wantRecoveryReplay(t *testing.T, r *ownRecoveryRig, c supervise.Claim, row ownRecoveryRow, outcome record.RecoveryOutcome, queued bool) {
	t.Helper()
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			effects := readOwnRecoveryEffects(t, ctx, tx, c.Issue)
			effects.want(t, "durable recovery replay", []string{row.op}, nil)
			if effects.steps[0].id != row.id || effects.controllerRows != 0 {
				t.Fatalf("recovery wrote other work: original row %d, ledger %+v", row.id, effects)
			}
			var queuedNow bool
			if err := tx.QueryRow(ctx, `select exists (select from outbox where id = $1)`, row.id).Scan(&queuedNow); err != nil {
				return err
			}
			if queuedNow != queued {
				t.Fatalf("original outbox row %d still queued = %t, want %t", row.id, queuedNow, queued)
			}
			mark, found, err := r.records.RecoveryMark(ctx, tx, c.Token, record.RecoveryProviderErrors)
			if err != nil {
				return err
			}
			if !found || mark.Step != 2 || mark.Op != "fresh_session" || mark.Outcome != outcome || mark.ActingLaunch != c.Generation ||
				mark.EndedAt.IsZero() != queued || mark.Refusal != "" || !mark.ToldAt.IsZero() {
				t.Fatalf("recovery mark (found %t) = %+v; want %s fresh_session step 2 at launch %d, no refusal or notice", found, mark, outcome, c.Generation)
			}
			issue, err := r.records.Issue(ctx, tx, c.Issue)
			if err != nil {
				return err
			}
			if issue == nil || issue.Phase == phase.Held || issue.Hold != nil || issue.Status != "in_progress" {
				t.Fatalf("recovery replay left a held or stopped issue: %+v", issue)
			}
			var held bool
			if err := tx.QueryRow(ctx, `select exists (select from plan_tasks where issue = $1
				and (state in ('held', 'stopped') or coalesce(hold_reason, '') <> '')) or
				exists (select from outbox_written where issue = $1 and
				((kind = 'notice' and payload->>'kind' = 'held') or kind in ('issue_suspend', 'issue_release') or
				(kind = 'supervise' and payload->>'op' in ('suspend', 'idle_release', 'release', 'end_session'))))`, c.Issue).Scan(&held); err != nil {
				return err
			}
			if held {
				t.Fatal("recovery replay wrote a hold, suspension, or idle release")
			}
			return nil
		}); err != nil {
		t.Fatalf("read recovery replay for %s: %v", c.Token, err)
	}
}

func recoveryReplayStops(r *ownRecoveryRig, token claim.Token) int {
	n := 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			n++
		}
	}
	return n
}
