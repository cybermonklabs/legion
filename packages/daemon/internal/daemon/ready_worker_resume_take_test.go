package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestEveryComeBackInANewSessionGivesAPhaseHolderItsTaskWithinTwoMinutes(t *testing.T) {
	t.Parallel()
	testTakeComeBacks(t, "ses-replacement", true)
}

func TestEveryComeBackInTheSessionThatFinishedItsTaskGivesThePhaseHolderNothing(t *testing.T) {
	t.Parallel()
	testTakeComeBacks(t, "ses-tester", false)
}

func testTakeComeBacks(t *testing.T, session string, wantTask bool) {
	t.Helper()
	for _, name := range []string{"operator suspend and resume", "relaunch after a death", "pod replacement"} {
		t.Run(name, func(t *testing.T) {
			rig, values := newTakeIssueRig(t)
			runner, issue := taskOutbox(t, rig.sup, phase.Testing, "testing")
			st := openOutboxStore(t, runner.pool)
			rig.sup.deps.Store = st
			rig.sup.deps.ClaimActivity = st.ClaimActivity
			e := workflow.New(runner.records, workflow.Config{Project: issue.Project, Repositories: testRepositories}, quietLogger())
			w := &workflowRuntime{pool: runner.pool, records: runner.records, handlers: []intake.Handler{e}, log: quietLogger()}
			runner.handlers = w.handlers
			token, m := rig.ready(claim.RoleTester, fake.NewConn())
			handleTaskEvent(t, m, supervise.RequestDeliver{Claim: token, Task: "Test it.", ID: "outbox:1", Phase: phase.Testing, Generation: 1})
			if a := takeValue(t, m, values); a.Outcome != supervise.TakeOutcomeAccepted {
				t.Fatalf("initial take = %+v, want accepted", a)
			}
			c := m.Claim()
			number := c.Pending.Number
			handleTaskEvent(t, m, supervise.StreamTurnStart{Claim: token})
			handleTaskEvent(t, m, supervise.StreamTurnEnd{Claim: token})
			handleTaskEvent(t, m, supervise.RequestTurnOutcome{Claim: token, Generation: c.Generation, Sequence: 1, Task: number})
			m.Wait()
			if done := m.Claim(); done.TaskFinished != number || done.TaskFinishedSession != c.Session || done.Pending != nil {
				t.Fatalf("task %d did not finish in session %q: %+v", number, c.Session, done.Pending)
			}
			putActivity(t, st, token, c.Generation)
			rig.sup.OnDurableState(w.terminal)
			if wantTask {
				rig.rt.OnResume = func(context.Context) error { return runtime.ErrSessionFileMissing }
			}
			switch name {
			case "operator suspend and resume":
				operatorSuspend(t, rig.sup, token)
				handleTaskEvent(t, m, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
			case "relaunch after a death", "pod replacement":
				handleTaskEvent(t, m, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *m.Claim().Locator,
					Kind: runtime.Gone, Displaced: name == "pod replacement", At: time.Now()}})
			}
			m.Wait()
			c = m.Claim()
			handleTaskEvent(t, m, supervise.StreamHello{Claim: token, Generation: c.Generation})
			handleTaskEvent(t, m, supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: session,
				SessionFile: "/sessions/" + session + ".jsonl", PluginContract: rig.sup.deps.PluginContract})
			handleTaskEvent(t, m, supervise.RequestReady{Claim: token, Generation: c.Generation, Session: session})
			m.Wait()
			if c := m.Claim(); c.Generation != 2 || c.Session != session {
				t.Fatalf("comeback is at launch %d in %q, want 2 in %q", c.Generation, c.Session, session)
			}
			var count int
			if err := runner.pool.QueryRow(t.Context(), `select count(*) from outbox where issue=$1 and kind=$2 and payload->>'op'='start'`,
				issue.Key, string(record.OutboxKindSupervise)).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if !wantTask {
				if c := m.Claim(); count != 0 || c.Pending != nil || c.TaskWritten != number {
					t.Fatalf("same session holds %+v, wrote task %d, queued %d starts; want no new task", c.Pending, c.TaskWritten, count)
				}
				return
			}
			if count != 1 {
				t.Fatalf("fresh session ready queued %d starts, want one", count)
			}
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			m.Wait()
			fresh := m.Claim()
			if p := fresh.Pending; p == nil || p.Number != number+1 || p.Origin != supervise.OriginResume || p.Phase != phase.Testing ||
				p.Task != resumeTaskOf(t, runner.pool, e, issue.Key) ||
				p.QueuedAt.Before(fresh.LastReady) || p.QueuedAt.Sub(fresh.LastReady) > taskWithinOfReady {
				t.Fatalf("the fresh session holds %+v after ready at %s, want its numbered resume task within two minutes", p, fresh.LastReady)
			}
		})
	}
}
