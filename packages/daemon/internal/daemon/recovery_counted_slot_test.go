package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestTheDaemonRunsItsOwnRecoveryWithACountedChildSlot(t *testing.T) {
	t.Parallel()
	t.Run("no typed restart gives the slot back as out of work", func(t *testing.T) {
		r := newCountedRecoveryRig(t, false)
		r.putOutOfWorkflow(r.rootIssue)
		r.pass("out-of-work-with-no-recovery")
		r.awaitChildSlotReturned()
		r.wantNoTreeSlots()
		if n := r.count(`select count(*) from outbox_written where issue = $1 and kind = 'supervise'
			and payload->>'recoveryRestart' = 'true'`, r.child.Key); n != 0 {
			t.Fatalf("the child without a recovery wrote %d typed restarts, want none", n)
		}
		r.sameSessionAndLaunches(r.worker, r.launches, "the child without recovery")
		r.wantTreeLaunches(0)
	})

	t.Run("only the typed restart may use the slot", func(t *testing.T) {
		r := newCountedRecoveryRig(t, false)
		r.holdRestart.Store(true)
		failed, restart := r.queueRestart()
		r.awaitHeldRestart(restart)
		// Prove both competing rows are claimable on the child's ordinary
		// slot, using the same lease predicate we will exercise after the
		// standing change. A duplicate typed payload still has a different ID.
		r.wantCompetingClaim(restart, false, true)
		r.wantCompetingClaim(restart, true, true)

		r.putOutOfWorkflow(r.rootIssue)
		r.pass("out-of-work-with-an-exact-recovery")
		r.awaitRestrictedSlot(restart)
		r.wantCompetingClaim(restart, false, false)
		r.wantCompetingClaim(restart, true, false)
		r.finishRestart(failed, restart)
	})

	t.Run("the full ordinary cap keeps the exact restart pending", func(t *testing.T) {
		r := newCountedRecoveryRig(t, true)
		r.putOutOfWorkflow(r.rootIssue)
		r.pass("out-of-work-before-the-recovery-is-owed")
		r.awaitChildSlotReturned()
		r.wantNoTreeSlots()
		r.wantHolderOnly()

		// Do not hold the typed start in the outbox here: only admission and the
		// real lease predicate should keep it from launching while the cap is full.
		failed, restart := r.queueRestart()
		r.eventually("Dispatch rank to include the unadmitted child's return", func() bool {
			r.wantPendingRestart(restart)
			r.wantNoTreeSlots()
			state, err := store.ReadOnly(r.ctx, r.pool, "read the counted recovery's rank", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
				return r.records.RankState(ctx, tx, r.cfg.Project)
			})
			if err != nil {
				t.Fatal(err)
			}
			return state.Decision != nil && state.Unread == nil && slices.ContainsFunc(state.Decision.Bands, func(band record.RankBand) bool {
				return slices.Contains(band.Returned, r.child.Key)
			})
		})
		r.pass("exact-recovery-at-the-full-cap")
		r.wantPendingRestart(restart)
		r.wantHolderOnly()
		r.sameSessionAndLaunches(failed, r.launches, "the exact restart waiting for a counted slot")
		r.wantTreeLaunches(0)
		r.wantOrdinaryRetryKeepsRestart(restart)

		// Hold only after the full-cap observation, to read the granted slot's
		// durable row identity before allowing the lifecycle lane to consume it.
		r.holdRestart.Store(true)
		holder := r.recordOf(r.holder)
		if holder == nil {
			t.Fatalf("ordinary holder %s has no issue record", r.holder)
		}
		r.board.show(r.holder, "backlog")
		r.applyFact("dispatch", "free-the-ordinary-holder", intake.DispatchIssue{
			Key: holder.Key, Seq: holder.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog",
			Title: holder.Title, Rank: holder.Rank, HandedOver: true, ResolvedRepo: liveRepo,
		})
		r.pass("exact-recovery-after-the-ordinary-holder-leaves")
		r.awaitRestrictedSlot(restart)
		r.awaitHeldRestart(restart)
		r.finishRestart(failed, restart)
	})
}

type countedRecoveryRig struct {
	*ownRecoveryRig
	rootIssue, child record.Issue
	worker           supervise.Claim
	active           record.Run
	stream           *shim
	launches         int
	treeLaunches     int
	holder           string
	holdRestart      atomic.Bool
}

func newCountedRecoveryRig(t *testing.T, fullCap bool) *countedRecoveryRig {
	t.Helper()
	r := &countedRecoveryRig{ownRecoveryRig: newOwnRecoveryRig(t)}
	r.waitFor = func(what string, holds func() bool) {
		testwait.WithinPolling(t, 30*time.Second, 25*time.Millisecond, what, holds)
	}
	r.rootIssue = r.root(r.issue(932), phase.Admitted)
	r.child = r.root(r.issue(934), phase.Implementing)
	r.child.Tree, r.child.Parent = r.rootIssue.Key, &r.rootIssue.Key
	r.seed(r.rootIssue)
	r.worker, r.active = seedOpenRecoveryChild(t, r.ownRecoveryRig, r.child)
	r.board.sequence(r.child.Key, r.child.Rank, r.child.LastDispatchSeq)
	if fullCap {
		// Model an existing project whose cap is now one. The seeded active
		// tree held slots before the cap changed. A real admission pass must
		// take both back before recovery, leaving only the separate holder.
		r.cfg.AdmissionCap = 1
		holder := r.root(r.issue(936), phase.Implementing)
		holder.Priority = record.P2
		r.holder = holder.Key
		holding := r.running(holder.Key, r.worker.Role, supervise.StateIdle)
		holding.GivenEntry, holding.ServedEntry = 11, 11
		r.seed(holder, holding)
		seedEntryRun(t, r.pool, holder.Key, holding.Role,
			record.RunEntry{Entry: 11, Task: "Work the other issue."}, r.clock.Now())
		level := 2
		r.board.prioritize(holder.Key, liveDispatchPriority{own: &level, resolved: &level, from: holder.Key})
	}

	hold := r.o.holdOutbox
	r.o.holdOutbox = func(row record.OutboxRow) bool {
		if r.holdRestart.Load() && row.Issue == r.child.Key && row.Kind == record.OutboxKindSupervise {
			var req record.SuperviseRequest
			if json.Unmarshal(row.Payload, &req) == nil && req.Op == "start" && req.RecoveryRestart {
				return true
			}
		}
		return hold(row)
	}
	r.boot()
	r.eventually("the boot's admission pass to commit", func() bool {
		return r.count(`select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`) == 1
	})
	if got := r.recordOf(r.rootIssue.Key); got == nil || got.Status != "in_progress" || got.Lingers() {
		t.Fatalf("root after boot = %+v, want open work before the standing change", got)
	}
	if n := r.count(`select count(*) from slots where issue in ($1, $2)`, r.rootIssue.Key, r.child.Key); n != 2 {
		t.Fatalf("tree before the standing change holds %d slots, want its root and open child each to have one", n)
	}
	r.stream = r.dialShim(pauseRigBootToken(r.worker.Token))
	r.launches = len(r.rt.launchesOf(r.worker.Token))
	r.treeLaunches = r.recoveryTreeLaunches()
	return r
}

func (r *countedRecoveryRig) putOutOfWorkflow(root record.Issue) {
	r.t.Helper()
	// Change only the root's standing. A status fact would also stop its
	// tree, which is a different case, as is setting a linger deadline.
	tag, err := r.pool.Exec(r.ctx, `update issues set phase = 'done'
		where key = $1 and tree = $1 and status = 'in_progress' and linger_until is null`, root.Key)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("change only the root's standing: wrote %d rows, error %v", tag.RowsAffected(), err)
	}
	if got := r.recordOf(root.Key); got == nil || record.InWorkflow(*got) || got.Phase != phase.Done || got.Lingers() {
		r.t.Fatalf("root standing = %+v, want out of workflow without linger", got)
	}
}

func (r *countedRecoveryRig) awaitChildSlotReturned() {
	r.t.Helper()
	// A tick can return the root's slot before the following rank read returns
	// the child's. Read the reason on the pass that actually returns the child's.
	r.eventually("the pass to report the child slot taken for out_of_work", func() bool {
		for _, line := range r.lines(admit.PassMovedSlotsLine) {
			taken, _ := line["taken"].([]any)
			for _, item := range taken {
				slot, _ := item.(map[string]any)
				if slot["issue"] == r.child.Key && slot["reason"] == "out_of_work" {
					return true
				}
			}
		}
		return false
	})
}

func (r *countedRecoveryRig) wantNoTreeSlots() {
	r.t.Helper()
	if n := r.count(`select count(*) from slots where issue in ($1, $2)`, r.rootIssue.Key, r.child.Key); n != 0 {
		r.t.Fatalf("tree holds %d slots, want neither root nor child to hold one", n)
	}
	if got := r.recordOf(r.child.Key); got == nil || !record.InWorkflow(*got) || got.Tree != r.rootIssue.Key ||
		got.Generation != r.child.Generation || got.Phase != phase.Implementing || got.Hold != nil || got.Lingers() {
		r.t.Fatalf("child after the tree's ordinary slots are gone = %+v, want the same open implementation with no hold or linger", got)
	}
}

func (r *countedRecoveryRig) wantHolderOnly() {
	r.t.Helper()
	state := r.d.state()
	if state.Admission.Cap != 1 || !slices.Equal(state.Admission.Active, []string{r.holder}) ||
		state.Admission.P0Holders == nil || *state.Admission.P0Holders != 0 {
		r.t.Fatalf("admission at the full cap = %+v, want the cap of one held by ordinary holder %s alone", state.Admission, r.holder)
	}
	r.wantNoTreeSlots()
}

type countedRecoveryRestart struct {
	id      int64
	payload []byte
	request record.SuperviseRequest
}

func (r *countedRecoveryRig) queueRestart() (supervise.Claim, countedRecoveryRestart) {
	r.t.Helper()
	_, recovery := failOpenRecoveryChild(r.t, r.ownRecoveryRig, r.worker, r.active)
	if err := r.stream.conn.Close(); err != nil {
		r.t.Fatalf("close the failed worker's stream: %v", err)
	}
	r.eventually("the listener to remove the failed worker's stream", func() bool { return !r.built.connected(r.worker.Token) })
	r.makeRecoveryDue(recovery)
	r.awaitFinished(recovery)

	// Use the audit of the real insert to name the row even on the bad base,
	// where admission may delete it before the test can read the live outbox.
	var restart countedRecoveryRestart
	if err := r.pool.QueryRow(r.ctx, `select id, payload from outbox_written where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'recoveryRestart' = 'true' order by id limit 1`,
		r.child.Key).Scan(&restart.id, &restart.payload); err != nil {
		r.t.Fatalf("read the typed restart written by recovery row %d: %v", recovery.id, err)
	}
	if err := json.Unmarshal(restart.payload, &restart.request); err != nil {
		r.t.Fatalf("decode the typed restart %d: %v", restart.id, err)
	}
	p := restart.request
	token, err := p.ClaimOf(r.project, r.child.Key)
	if restart.id <= recovery.id || err != nil || token != r.worker.Token || !p.FreshSession || !p.ResendEntry || !p.NeedsSlot ||
		p.Role != r.worker.Role || p.Tree != r.rootIssue.Key || p.Phase != phase.Implementing ||
		p.PlanTask != r.active.Ref.Task().String() || p.Generation != r.active.Ref.Generation() || p.Entry != r.active.Entry.Entry {
		r.t.Fatalf("typed restart %d = %+v (claim %s, %v), want a fresh resend of %s's exact run %+v", restart.id, p, token, err, r.worker.Token, r.active)
	}
	r.wantPendingRestart(restart)
	return r.stored(r.worker.Token), restart
}

func (r *countedRecoveryRig) wantPendingRestart(restart countedRecoveryRestart) {
	r.t.Helper()
	var payload []byte
	var lease string
	if err := r.pool.QueryRow(r.ctx, `select payload, coalesce(lease_token, '') from outbox where id = $1 and issue = $2`,
		restart.id, r.child.Key).Scan(&payload, &lease); err != nil || !bytes.Equal(payload, restart.payload) || lease != "" {
		r.t.Fatalf("typed restart %d is not still pending with its original payload: lease %q, payload %s, error %v", restart.id, lease, payload, err)
	}
}

func (r *countedRecoveryRig) awaitHeldRestart(restart countedRecoveryRestart) {
	r.t.Helper()
	r.eventually("the outbox to see the exact restart before it takes a lease", func() bool {
		r.wantPendingRestart(restart)
		return r.count(`select count(*) from outbox where id = $1 and last_error = $2`, restart.id, errOutboxRowHeld.Error()) == 1
	})
}

func (r *countedRecoveryRig) awaitRestrictedSlot(restart countedRecoveryRestart) {
	r.t.Helper()
	r.eventually(fmt.Sprintf("one counted child slot restricted to restart %d", restart.id), func() bool {
		r.wantPendingRestart(restart)
		// The JSON lookup lets the test reach the behavioral assertion on a
		// pre-migration base, where the slot is missing or has no restriction.
		return r.count(`select count(*) from slots s where s.issue = $1 and to_jsonb(s)->>'recovery_restart' = $2::bigint::text`,
			r.child.Key, restart.id) == 1
	})
	if n := r.count(`select count(*) from slots`); n != 1 {
		r.t.Fatalf("after granting recovery %d the project holds %d slots, want the child's one slot alone", restart.id, n)
	}
	state := r.d.state()
	if slices.Contains(state.Admission.Trees, r.rootIssue.Key) || state.Admission.P0Holders == nil || *state.Admission.P0Holders != 0 {
		r.t.Fatalf("admission after granting recovery %d = %+v, want no live root and no P0 holder", restart.id, state.Admission)
	}
}

func (r *countedRecoveryRig) wantCompetingClaim(restart countedRecoveryRestart, typed, want bool) {
	r.t.Helper()
	competing := restart.request
	competing.RecoveryRestart = typed
	now := r.later()
	row := mustOutboxRow(r.t, r.child.Key, competing, now)
	// Exercise the same conditional claim the daemon uses. Roll back the
	// competing row and its possible lease so neither can do work or replace
	// the existing restart between these observations.
	rollback := errors.New("roll back the competing start probe")
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		id, err := r.records.EnqueueID(ctx, tx, row)
		if err != nil {
			return err
		}
		_, claimed, err := r.records.ClaimRow(ctx, tx, id, now, time.Minute)
		if err != nil {
			return err
		}
		if claimed != want {
			return fmt.Errorf("competing start %d (typed %t) leased = %t, want %t beside restart %d", id, typed, claimed, want, restart.id)
		}
		return rollback
	}); !errors.Is(err, rollback) {
		r.t.Fatalf("probe whether a competing start can use the slot: %v", err)
	}
}

func (r *countedRecoveryRig) wantOrdinaryRetryKeepsRestart(restart countedRecoveryRestart) {
	r.t.Helper()
	retry := restart.request
	retry.RecoveryRestart, retry.FreshSession = false, false
	row := mustOutboxRow(r.t, r.child.Key, retry, r.later())
	rollback := errors.New("roll back the ordinary retry probe")
	if err := store.TransactScoped(r.ctx, r.pool, "probe a retry beside recovery", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.EnqueueStart(ctx, tx, row); err != nil {
			return err
		}
		var kept bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where id = $1 and payload = $2::jsonb)`,
			restart.id, string(restart.payload)).Scan(&kept); err != nil {
			return err
		}
		if !kept {
			return fmt.Errorf("ordinary retry replaced exact recovery row %d while it waited for a slot", restart.id)
		}
		return rollback
	}); !errors.Is(err, rollback) {
		r.t.Fatal(err)
	}
}

func (r *countedRecoveryRig) finishRestart(failed supervise.Claim, restart countedRecoveryRestart) {
	r.t.Helper()
	r.holdRestart.Store(false)
	fresh := r.fresh(r.worker, ownRecoveryRow{id: restart.id, op: "start"}, r.launches)
	if fresh.LastStartRow != restart.id || fresh.Generation <= failed.Generation {
		r.t.Fatalf("registered replacement recorded start %d at launch %d, want original row %d after failed launch %d",
			fresh.LastStartRow, fresh.Generation, restart.id, failed.Generation)
	}
	r.wantTreeLaunches(1)
	wantRecoveredOpenChild(r.t, r.ownRecoveryRig, r.worker, fresh)
	if n := r.count(`select count(*) from outbox_written where issue = $1 and kind = 'supervise'
		and payload->>'recoveryRestart' = 'true'`, r.child.Key); n != 1 {
		r.t.Fatalf("the child wrote %d typed restarts, want only the original row %d", n, restart.id)
	}
}

func (r *countedRecoveryRig) recoveryTreeLaunches() int {
	n := 0
	for _, launch := range r.rt.launches() {
		if key, _ := launch.claim.IssueKey(); key == r.rootIssue.Key || key == r.child.Key {
			n++
		}
	}
	return n
}

func (r *countedRecoveryRig) wantTreeLaunches(want int) {
	r.t.Helper()
	if got := r.recoveryTreeLaunches() - r.treeLaunches; got != want {
		r.t.Fatalf("the root and child had %d new launches, want %d", got, want)
	}
}
