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

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheDaemonRunsItsOwnRecoveryAfterRootLingersBeforeFreshStart(t *testing.T) {
	t.Parallel()
	t.Run("an unleased row during admission", func(t *testing.T) {
		testLateRecoveryLinger(t, false)
	})
	t.Run("a leased row after validation", func(t *testing.T) {
		testLateRecoveryLinger(t, true)
	})
}

func testLateRecoveryLinger(t *testing.T, leased bool) {
	t.Helper()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(919), phase.Admitted)
	child := r.root(r.issue(921), phase.Implementing)
	child.Tree, child.Parent = root.Key, &root.Key
	r.seed(root)
	worker, active := seedOpenRecoveryChild(t, r, child)

	executing, release := make(chan record.OutboxRow, 1), make(chan struct{})
	var releaseOnce sync.Once
	resume := func() { releaseOnce.Do(func() { close(release) }) }
	defer resume()
	if leased {
		r.o.outboxAttached = func(runner *outbox) {
			runner.beforeExecute = func(row record.OutboxRow) {
				if row.Issue != child.Key || row.Kind != record.OutboxKindSupervise {
					return
				}
				var start record.SuperviseRequest
				if json.Unmarshal(row.Payload, &start) != nil || !start.RecoveryRestart {
					return
				}
				select {
				case executing <- row:
				case <-release:
				}
				<-release
			}
		}
	}
	holdRecovery := r.o.holdOutbox
	r.o.holdOutbox = func(row record.OutboxRow) bool {
		if row.Issue == child.Key && row.Kind == record.OutboxKindSupervise {
			var start record.SuperviseRequest
			if json.Unmarshal(row.Payload, &start) == nil && start.Op == "start" && start.Role == worker.Role {
				// Always hold the ordinary retry that the owning core may owe.
				// In the unleased case also return the typed row before admission.
				return !start.RecoveryRestart || !leased
			}
		}
		return holdRecovery(row)
	}
	r.boot()
	r.eventually("the boot's workflow and admission pass to commit", func() bool {
		return r.count(`select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`) == 1
	})
	if got := r.recordOf(root.Key); got == nil || got.Status != "in_progress" || got.Lingers() {
		t.Fatalf("root after boot = %+v, want open work before the legacy linger", got)
	}
	if n := r.count(`select count(*) from slots where issue = $1`, child.Key); n != 1 {
		t.Fatalf("the child has %d admission slots before recovery, want one", n)
	}
	sh := r.dialShim(pauseRigBootToken(worker.Token))
	launches := len(r.rt.launchesOf(worker.Token))
	failed, recovery := failOpenRecoveryChild(t, r, worker, active)
	// The old worker is already failed. Its fake runtime cannot close the fixture's socket.
	if err := sh.conn.Close(); err != nil {
		t.Fatalf("close the failed worker's stream: %v", err)
	}
	r.eventually("the listener to remove the failed worker's stream", func() bool {
		return !r.built.connected(worker.Token)
	})
	r.makeRecoveryDue(recovery)

	var startID int64
	var payload []byte
	if leased {
		r.eventually("the lifecycle lane to validate the leased restart", func() bool {
			select {
			case row := <-executing:
				if row.LeaseToken == "" || r.count(`select count(*) from outbox where id = $1 and lease_token = $2`, row.ID, row.LeaseToken) != 1 {
					t.Fatalf("restart row %d did not retain the lifecycle lane's lease", row.ID)
				}
				startID, payload = row.ID, row.Payload
				return true
			default:
				return false
			}
		})
	} else {
		// Read the live row, not just its audit copy. It must be unleased.
		r.eventually("RestartPhase to commit a typed start held before launch", func() bool {
			err := r.pool.QueryRow(r.ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'recoveryRestart' = 'true'
				and last_error = $2 and coalesce(lease_token, '') = ''`, child.Key, errOutboxRowHeld.Error()).Scan(&startID, &payload)
			if errors.Is(err, pgx.ErrNoRows) {
				return false
			}
			if err != nil {
				t.Fatalf("read the held recovery start: %v", err)
			}
			return true
		})
	}
	var start record.SuperviseRequest
	if err := json.Unmarshal(payload, &start); err != nil {
		t.Fatalf("decode recovery start row %d: %v", startID, err)
	}
	entry, task, generation := active.Entry.Entry, active.Ref.Task().String(), active.Ref.Generation()
	if startID <= recovery.id || !start.FreshSession || !start.ResendEntry || !start.NeedsSlot ||
		start.Role != worker.Role || start.Tree != root.Key || start.Phase != phase.Implementing ||
		start.PlanTask != task || start.Generation != generation || start.Entry != entry ||
		(start.Claim != "" && start.Claim != worker.Token) {
		t.Fatalf("typed restart %d = %+v, want the fresh resend of %s's implementing task %s, generation %d, entry %d",
			startID, start, child.Key, task, generation, entry)
	}
	if got := r.recordOf(child.Key); got == nil || got.Tree != root.Key || got.Status != "in_progress" || got.Phase != phase.Implementing {
		t.Fatalf("child before the legacy linger = %+v, want its phase still open", got)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, found, err := r.records.Run(ctx, tx, active.Ref)
		if err != nil {
			return err
		}
		if !found || run.Mark != record.RunOpen || run.Claim != worker.Token || run.Entry.Entry != entry {
			return fmt.Errorf("run after RestartPhase = %+v (found %t), want %s's original open entry %d", run, found, worker.Token, entry)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	beforeLinger := r.stored(worker.Token)
	if n := len(r.rt.launchesOf(worker.Token)); n != launches || beforeLinger.Generation != failed.Generation {
		t.Fatalf("before the legacy linger: %d launches, generation %d; want %d launches and failed generation %d",
			n, beforeLinger.Generation, launches, failed.Generation)
	}
	r.effects(child.Key).want(t, "after RestartPhase and before the legacy linger", []string{"fresh_session"}, nil)

	until := r.clock.Now().Add(time.Hour).Truncate(time.Microsecond)
	tag, err := r.pool.Exec(r.ctx, `update issues set linger_until = $2
		where key = $1 and tree = $1 and status = 'in_progress' and linger_until is null
		  and exists (select 1 from slots where issue = $3)`, root.Key, until, child.Key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set only the root's legacy linger while the child still has a slot: wrote %d rows, error %v", tag.RowsAffected(), err)
	}
	if leased {
		// No admission pass races the leased executor. Its own recheck must
		// settle the row with the refusal before any start reaches the machine.
		resume()
		r.awaitFinished(ownRecoveryRow{id: startID, op: "start"})
	} else {
		r.pass("root-lingers-before-fresh-start")
	}
	if n := r.count(`select count(*) from outbox where id = $1`, startID); n != 0 {
		t.Fatalf("the typed recovery start %d is still pending after its linger refusal", startID)
	}
	rows := r.effects(child.Key)
	rows.want(t, "the typed recovery start under a lingering root", []string{"fresh_session"}, []string{"notice/worker-died"})
	const refusalLog = "workflow: recovery refusal recorded"
	r.eventually("the RecoveryRefused fact to commit", func() bool {
		return len(r.linesOf(refusalLog, worker.Token)) != 0
	})
	if got := r.linesOf(refusalLog, worker.Token); len(got) != 1 || got[0]["issue"] != child.Key ||
		got[0]["launch"] != float64(failed.Generation) {
		t.Fatalf("committed RecoveryRefused facts = %v, want exactly one for %s's launch %d", got, worker.Token, failed.Generation)
	}
	notice := rows.notices[0]
	if notice.phase != string(phase.Implementing) || notice.cause != string(supervise.CauseProviderError) ||
		notice.detail != failed.Failure || !strings.Contains(notice.reason, "linger") {
		t.Fatalf("worker-died = %+v, want the exact provider failure and the root's linger as the refusal", notice)
	}
	mark := r.wantMark(worker.Token, "failed-worker", 1, "fresh_session", "spent")
	if !strings.Contains(mark.refusal, "linger") {
		t.Fatalf("late refusal mark = %+v, want the root's linger as the refusal", mark)
	}

	key := fmt.Sprintf("worker-failed:%s:%d", worker.Token, failed.Generation)
	place := active.Ref.Place().TaskPlace().Position
	if n := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2
		and fx #>> '{Workflow,Kind}' = 'end_step' and fx #>> '{Workflow,Step,Claim}' = $3
		and fx #>> '{Workflow,Step,Task}' = $4 and (fx #>> '{Workflow,Step,Entry}')::bigint = $5
		and (fx #>> '{Workflow,Step,Generation}')::bigint = $6 and fx #>> '{Workflow,Step,Result}' = 'failed'
		and (fx #>> '{Workflow,Step,Place}')::bigint = $7 and (fx #>> '{Workflow,Step,ReturnedTo}')::bigint = $7
		and position('fresh session refused: ' in fx #>> '{Workflow,Step,Reason}') > 0
		and position($8 in fx #>> '{Workflow,Step,Reason}') > 0`,
		child.Key, key, string(worker.Token), task, entry, generation, place, mark.refusal); n != 1 {
		t.Fatalf("the owning core recorded %d failed ends of the original entry %d with the exact recovery refusal, want one", n, entry)
	}
	if n := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2
		and fx #>> '{Workflow,Kind}' in ('owe_task', 'owe_entry') and fx #>> '{Workflow,Owe,Claim}' = $3
		and fx #>> '{Workflow,Owe,Task}' = $4 and (fx #>> '{Workflow,Owe,Entry}')::bigint = $5
		and (fx #>> '{Workflow,Owe,Place}')::bigint = $6 and fx #>> '{Workflow,Owe,MovedBack}' = 'true'`,
		child.Key, key, string(worker.Token), task, entry+1, place); n != 1 {
		t.Fatalf("the owning core recorded %d retries of the failed step at entry %d, want one", n, entry+1)
	}

	r.applyFact("supervise", "same-failure-after-fencing-the-recovery-start", intake.ClaimFailedOf(failed, r.supervisor().deps.Limits))
	r.pass("root-still-lingers-after-refusal")
	r.effects(child.Key).want(t, "after replaying the failure and the admission pass", []string{"fresh_session"}, []string{"notice/worker-died"})
	if n := len(r.linesOf(refusalLog, worker.Token)); n != 1 {
		t.Fatalf("replaying the failure left %d committed RecoveryRefused facts, want one", n)
	}
	r.sameSessionAndLaunches(beforeLinger, launches, "the fenced recovery and its replay")
	if got := r.recordOf(root.Key); got == nil || got.LingerUntil == nil || !got.LingerUntil.Equal(until) || got.Status != "in_progress" {
		t.Fatalf("the refusal changed the root's legacy linger: %+v", got)
	}
	if got := r.recordOf(child.Key); got == nil || got.Lingers() || got.Hold != nil || got.Phase == phase.Held {
		t.Fatalf("the refusal left a linger or a hold on the child: %+v", got)
	}
	if n := r.count(`select count(*) from slots where issue in ($1, $2)`, root.Key, child.Key); n != 0 {
		t.Fatalf("the ordinary linger admission pass left %d slots for the tree, want none", n)
	}
	if n := r.count(`select count(*) from plan_tasks where issue = $1
		and (state in ('held', 'stopped') or coalesce(hold_reason, '') <> '')`, child.Key); n != 0 {
		t.Fatalf("the refusal wrote %d held or stopped child tasks, want none", n)
	}
	if n := r.count(`select count(*) from outbox_written where issue in ($1, $2) and id > $3 and
		((kind = 'notice' and payload->>'kind' = 'held') or kind in ('issue_suspend', 'issue_release') or
		 (kind = 'supervise' and payload->>'op' in ('suspend', 'idle_release', 'release', 'end_session')))`, root.Key, child.Key, startID); n != 0 {
		t.Fatalf("the late refusal wrote %d legacy held, stop or idle-release effects, want none", n)
	}
}
