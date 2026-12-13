package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// listenerWakeRig is an idle rig whose release is marked and whose implementer is still live.
type listenerWakeRig struct {
	*idleRig
	engine *workflow.Engine
}

func newListenerWakeRig(t *testing.T) listenerWakeRig {
	t.Helper()
	rig := newIdleRig(t)
	tables, err := rig.st.PodRecordsOf("legion")
	if err != nil {
		t.Fatalf("read the pod tables: %v", err)
	}
	engine := workflow.New(rig.issues, workflow.Config{Project: "LEGION", Repositories: testRepositories, Pods: tables}, quietLogger())
	rig.w.releaseIdlePod(context.Background(), rig.issue.Key)
	if !rig.marked(t) {
		t.Fatal("the idle release left no mark")
	}
	return listenerWakeRig{idleRig: rig, engine: engine}
}

// accept applies a report as the wake consumer does and answers the deferred row it committed.
func (r listenerWakeRig) accept(t *testing.T, report string, fact intake.ListenerWake) record.OutboxRow {
	t.Helper()
	fact.Report, fact.At = report, time.Now().UTC()
	if _, err := intake.ApplyFact(context.Background(), r.pool, "wake", report, fact, r.engine); err != nil {
		t.Fatalf("accept the listener report %s: %v", report, err)
	}
	var row record.OutboxRow
	if err := r.pool.QueryRow(context.Background(), `select id, kind, issue, payload, attempts, next_at from outbox
		where issue = $1 and kind = 'listener_wake_apply' order by id desc limit 1`, r.issue.Key).Scan(
		&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.Attempts, &row.NextAt); err != nil {
		t.Fatalf("read the accepted report's deferred wake: %v", err)
	}
	return row
}

// due sets row's next_at relative to the database's clock.
func (r listenerWakeRig) due(t *testing.T, row record.OutboxRow, after time.Duration) {
	t.Helper()
	if _, err := r.pool.Exec(context.Background(), `update outbox set next_at = now() + make_interval(secs => $2) where id = $1`,
		row.ID, after.Seconds()); err != nil {
		t.Fatalf("move deferred wake %d: %v", row.ID, err)
	}
}

// restarted is a new outbox over the rig's database, as a daemon that stopped and booted again.
func (r listenerWakeRig) restarted() *outbox {
	return &outbox{
		pool: r.pool, records: r.issues, project: "legion", dispatchProject: "LEGION", supervisor: r.sup, trees: r.st,
		notices: &outboxPublisher{}, dispatch: &roleHoldersDispatch{}, log: quietLogger(),
		now: func() time.Time { return time.Now().Add(time.Minute) }, handlers: []intake.Handler{r.engine},
	}
}

func drainWith(t *testing.T, runner *outbox) {
	t.Helper()
	for range 6 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
	}
}

func (r listenerWakeRig) resumeKinds(t *testing.T) []string {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `select kind from pod_resumes where issue = $1 order by id`, r.issue.Key)
	if err != nil {
		t.Fatalf("read the pod resumes: %v", err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("read a pod resume: %v", err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the pod resumes: %v", err)
	}
	return kinds
}

func (r listenerWakeRig) processed(t *testing.T, source, id string) bool {
	t.Helper()
	var marked bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where source = $1 and event_id = $2)`,
		source, id).Scan(&marked); err != nil {
		t.Fatalf("read processed event %s/%s: %v", source, id, err)
	}
	return marked
}

func (r listenerWakeRig) queued(t *testing.T, row record.OutboxRow) bool {
	t.Helper()
	var queued bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, row.ID).Scan(&queued); err != nil {
		t.Fatalf("read deferred wake %d: %v", row.ID, err)
	}
	return queued
}

// A report accepted while its release stands survives a daemon stop and a failed finish, waits on
// its row while the release stands, and wakes its released claim once the release ends.
func TestAnAcceptedListenerWakeTakesEffectOnceAfterAnotherStop(t *testing.T) {
	t.Parallel()
	for _, finishFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("finish fails %t", finishFails), func(t *testing.T) {
			rig := newListenerWakeRig(t)
			ctx := context.Background()
			row := rig.accept(t, "report-agent", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "ses-implementer"})
			if !rig.processed(t, "wake", "report-agent") {
				t.Fatal("the accepted report has no processed mark")
			}
			synthetic := fmt.Sprintf("listener-wake:%s:%d", rig.issue.Key, row.ID)

			waiting := rig.restarted()
			before := time.Now().Add(time.Minute + deliveryWakeInRelease)
			err := waiting.execute(ctx, row)
			after := time.Now().Add(time.Minute + deliveryWakeInRelease)
			if at, until := wait.UntilAt(err); !errors.Is(err, wait.ErrWaiting) || !routineWait(err) || !until || at.Before(before) || at.After(after) {
				t.Fatalf("the deferred wake during the release = %v, want a routine wait of the outbox's 30s", err)
			}
			if rig.processed(t, "outbox", synthetic) {
				t.Fatal("the waiting deferred wake kept its synthetic mark")
			}

			rig.due(t, row, 24*time.Hour)
			rig.drain(t)
			if got := rig.machine.Claim(); !got.Released() || rig.marked(t) {
				t.Fatalf("after the release the claim = %s by %s and mark = %t, want the release ended", got.State, got.SuspendedBy, rig.marked(t))
			}
			if !rig.queued(t, row) || len(rig.resumeKinds(t)) != 0 {
				t.Fatalf("before the restart the row queued = %t and resumes = %v, want the accepted wake still queued", rig.queued(t, row), rig.resumeKinds(t))
			}

			runner := rig.restarted()
			now := runner.now().UTC()
			runner.now = func() time.Time { return now }
			failed := false
			if finishFails {
				runner.failFinish = func(finished record.OutboxRow) error {
					if finished.ID == row.ID && !failed {
						failed = true
						return errors.New("the finish's connection is gone")
					}
					return nil
				}
			}
			rig.due(t, row, -time.Minute)
			if err := runner.runRow(ctx, row); err != nil {
				t.Fatalf("run the accepted listener wake: %v", err)
			}
			if !rig.processed(t, "outbox", synthetic) {
				t.Fatalf("the applied deferred wake has no synthetic mark %s", synthetic)
			}
			if kinds := rig.resumeKinds(t); !slices.Equal(kinds, []string{pods.WakeAgentMessage}) || rig.implementerStarts(t) != 1 {
				t.Fatalf("pod resumes = %v and starts queued = %d, want the one deferred agent wake and its one start",
					kinds, rig.implementerStarts(t))
			}
			if finishFails {
				if !failed {
					t.Fatal("the deferred wake's finish was never tried")
				}
				// A failed finish leaves a live lifecycle lease, which holds the start back.
				// The next daemon retries that row only once the lease has expired.
				var leaseUntil time.Time
				if err := rig.pool.QueryRow(ctx, `select lease_until from outbox where id = $1`, row.ID).Scan(&leaseUntil); err != nil {
					t.Fatalf("read the deferred wake's unfinished lease: %v", err)
				}
				now = leaseUntil.Add(time.Microsecond)
				if err := runner.runRow(ctx, row); err != nil {
					t.Fatalf("retry the deferred wake after its lease expired: %v", err)
				}
			}
			if rig.queued(t, row) {
				t.Fatal("the accepted wake's row was not finished")
			}

			var start record.OutboxRow
			if err := rig.pool.QueryRow(ctx, `select id, kind, issue from outbox where issue = $1
				and kind = 'supervise' and payload->>'op' = 'start'`, rig.issue.Key).Scan(&start.ID, &start.Kind, &start.Issue); err != nil {
				t.Fatalf("read the deferred wake's start: %v", err)
			}
			kept := rig.machine.Claim().Pending
			if kept == nil {
				t.Fatal("the released implementer lost its original phase task")
			}
			resumes := len(rig.rt.CallsOf("Resume"))
			if err := runner.runRow(ctx, start); err != nil {
				t.Fatalf("run the wake's start: %v", err)
			}
			rig.machine.Wait()
			launched := rig.machine.Claim()
			if launched.State != supervise.StateLaunching || launched.Locator == nil || len(rig.rt.CallsOf("Resume")) != resumes+1 {
				t.Fatalf("the start left claim %+v after %d resumes, want its launch recorded after one resume",
					launched, len(rig.rt.CallsOf("Resume"))-resumes)
			}
			conn := fake.NewConn()
			rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, conn)
			for _, ev := range []supervise.Event{
				supervise.StreamHello{Claim: rig.token, Generation: launched.Generation},
				supervise.RequestRegister{Claim: rig.token, Generation: launched.Generation, Session: launched.Session,
					SessionFile: launched.SessionFile, PluginContract: rig.sup.deps.PluginContract},
				supervise.RequestReady{Claim: rig.token, Generation: launched.Generation, Session: launched.Session},
			} {
				if err := rig.machine.Handle(ctx, ev); err != nil {
					t.Fatalf("bring the resumed implementer up with %T: %v", ev, err)
				}
			}
			rig.machine.Wait()
			awaitSent(t, rig.machine)
			if got := rig.machine.Claim().Pending; got == nil || got.ID != kept.ID {
				t.Fatalf("the resumed implementer holds %+v, want its kept phase task %s before the wake's task", got, kept.ID)
			}
			takeHeldTask(ctx, t, rig.machine, rig.token)
			endTurn(ctx, t, rig.machine, rig.token)
			rig.machine.Wait()
			if got := rig.machine.Claim(); got.State != supervise.StateIdle || got.Pending != nil {
				t.Fatalf("the kept phase task's turn did not settle: %+v", got)
			}
			// The start's task waited behind the phase task. Retry at the next_at its attempt
			// recorded, after that task's prompt result retired it.
			if err := rig.pool.QueryRow(ctx, `select next_at from outbox where id = $1`, start.ID).Scan(&now); err != nil {
				t.Fatalf("read when the wake's start retries: %v", err)
			}
			if err := runner.runRow(ctx, start); err != nil {
				t.Fatalf("retry the wake's start after the kept task ended: %v", err)
			}
			rig.machine.Wait()
			awaitSent(t, rig.machine)
			if kinds := rig.resumeKinds(t); !slices.Equal(kinds, []string{pods.WakeAgentMessage}) {
				t.Fatalf("pod resumes after the retries = %v, want the one deferred agent wake", kinds)
			}
			if got := rig.machine.Claim(); got.Released() || rig.implementerStarts(t) != 0 ||
				got.Pending == nil || got.Pending.ID != fmt.Sprintf("outbox:%d", start.ID) || len(rig.rt.CallsOf("Resume")) != resumes+1 {
				t.Fatalf("the settled claim = %+v with %d starts queued after %d resumes, want the wake task held, its start finished and one runtime resume",
					got, rig.implementerStarts(t), len(rig.rt.CallsOf("Resume"))-resumes)
			}
			if prompts := conn.Prompts(); len(prompts) != 2 || prompts[0].DeliveryID != kept.ID || prompts[1].DeliveryID != rig.machine.Claim().Pending.ID {
				t.Fatalf("the resumed implementer received %+v, want its kept task once and the wake's task once", prompts)
			}
		})
	}
}

// A later report of the same claim whose row comes due first waits for the earlier one.
func TestDeferredListenerWakesOfAClaimKeepTheirOrderWhenTheirDueTimesReverse(t *testing.T) {
	t.Parallel()
	rig := newListenerWakeRig(t)
	ctx := context.Background()
	first := rig.accept(t, "report-agent", intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "ses-implementer"})
	second := rig.accept(t, "report-role", intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(rig.token)})
	rig.due(t, first, 24*time.Hour)
	rig.due(t, second, 24*time.Hour)
	rig.drain(t)

	runner := rig.restarted()
	rig.due(t, second, -time.Minute)
	if err := runner.execute(ctx, second); !errors.Is(err, wait.ErrWaiting) || !routineWait(err) {
		t.Fatalf("the later wake before the earlier one = %v, want a routine wait", err)
	}
	if kinds := rig.resumeKinds(t); len(kinds) != 0 {
		t.Fatalf("pod resumes = %v, want none before the earlier wake", kinds)
	}
	rig.due(t, first, -2*time.Minute)
	drainWith(t, runner)
	rig.due(t, second, -time.Minute)
	drainWith(t, runner)
	if kinds := rig.resumeKinds(t); !slices.Equal(kinds, []string{pods.WakeAgentMessage}) {
		t.Fatalf("pod resumes = %v, want the earlier agent wake alone", kinds)
	}
	if rig.queued(t, first) || rig.queued(t, second) {
		t.Fatalf("deferred wakes queued: first %t, second %t; want both finished", rig.queued(t, first), rig.queued(t, second))
	}
}
