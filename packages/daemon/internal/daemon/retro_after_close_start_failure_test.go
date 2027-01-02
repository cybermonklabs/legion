package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestARetroThatStartsAfterTheCloseOnItsOverClaimEndsWhenThatClaimFails joins the start of a closed issue's own
// retro task on its over claim (supervise.RetroAfterClose) with the end of a retro whose agent's claim fails in task
// custody (claimDurableState, failsAnOpenRetro, the ClaimFailed marked RetroOnly). The start must come through
// RetroAfterClose: when its issue closes the queued retro claim is marked over, which every other start refuses
// (supervise's TaskStart.refuses), and Dispatch shows the task as a retro that stands after the close (taskStartOf).
// The retro after the close is then opened on that claim, as retroAgent can name a retro task's claim. When the
// claim's process dies and the claim runs out of launches, the retro ends stopped by its agent's going, and the task
// observation notices the launch's failure exactly once.
func TestARetroThatStartsAfterTheCloseOnItsOverClaimEndsWhenThatClaimFails(t *testing.T) {
	t.Parallel()
	p := newRetroRig(t, "")
	p.sup.deps.Limits.LaunchFailures = 1
	p.refusedThenClosed()
	// The close moved the issue out of the workflow, and the store marked its queued claim over
	// (issues_status_moves_claims_over, migration 20261228174929_open_check_claims_over). This rig closes the issue
	// in SQL; in a daemon, the workflow's close also keeps that claim (queuedCloseRetroClaim).
	if kept, found, err := p.st.ReadClaim(p.ctx, p.launch().Claim); err != nil || !found || !supervise.ClaimOver(&kept) {
		t.Fatalf("premise: after the close the retro's claim is %+v (found %t, %v), want it queued and over, which only RetroAfterClose starts",
			kept, found, err)
	}
	p.nextPacedRead(1)
	p.started(pacedLaunchHead)
	launch := p.launch()

	p.dispatch.mu.Lock()
	shown := *p.dispatch.snapshot
	p.dispatch.mu.Unlock()
	slot := shown.Tasks[0]
	attempt, found := taskAttemptOf(shown, slot.Attempt)
	if start := taskStartOf(shown, slot, attempt, p.w.dispatchProject); !found || start != supervise.RetroAfterClose {
		t.Fatalf("premise: Dispatch shows task %s of %s (open %t, status %s) as a start of kind %v (attempt found %t), want RetroAfterClose",
			slot.Key, shown.Issue, shown.Open, shown.Status, start, found)
	}
	machine, held := p.sup.Machine(launch.Claim)
	if !held {
		t.Fatalf("premise: the supervisor holds no machine for the retro's claim %s", launch.Claim)
	}
	// The start clears the over mark: claims.over is true only for a queued claim of an issue that left the workflow,
	// and the start moves the claim to launching. The failure path below reads no over mark. A change that keeps a
	// claim over once RetroAfterClose starts it fails here, rather than silently changing what this test covers.
	started := machine.Claim()
	if started.Over || started.State != supervise.StateLaunching || started.Locator == nil || !started.ProcessEndedAt().IsZero() {
		t.Fatalf("premise: once RetroAfterClose started it, the retro's claim %s is marked over: %t, in state %s with locator %+v; "+
			"want it not over and launching, with a process that has not ended", launch.Claim, started.Over, started.State, started.Locator)
	}
	if held, err := p.st.HasTaskClaim(p.ctx, launch.Claim); err != nil || !held {
		t.Fatalf("premise: the task custody holds the retro's claim %s: %t (%v), want it held", launch.Claim, held, err)
	}
	// The process's end can ask for another read of the issue; no more reads are awaited, so none may block on the rig.
	done := t.Context().Done()
	go func() {
		for {
			select {
			case <-p.applied:
			case <-done:
				return
			}
		}
	}()

	records := record.NewStore()
	opened := time.Now().Add(-time.Minute).UTC()
	if err := store.Transact(p.ctx, p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, p.issue, 1, p.issue, opened.Add(-time.Hour), true); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(ctx, tx, p.issue, 1, opened); err != nil {
			return err
		}
		return records.OpenRetroAfterClose(ctx, tx, p.issue, 1, p.issue, opened, launch.Claim, 0)
	}); err != nil {
		t.Fatalf("open the retro after the close of %s on the retro task's claim %s: %v", p.issue, launch.Claim, err)
	}
	open, err := p.st.OpenRetroAgents(p.ctx, []claim.Token{launch.Claim})
	if _, works := open[store.RetroAgent{Issue: p.issue, Agent: launch.Claim}]; err != nil || !works {
		t.Fatalf("premise: the open retro agents are %+v (%v), want %s the agent of the retro after the close of %s", open, err, launch.Claim, p.issue)
	}

	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: 24 * time.Hour}, quietLogger(), workflowtest.Core)
	p.w.handlers, p.w.life, p.w.limits = []intake.Handler{engine}, p.ctx, p.sup.deps.Limits
	p.sup.OnDurableState(p.w.claimDurableState)

	if err := p.rt.Stop(p.ctx, *started.Locator); err != nil {
		t.Fatalf("stop the retro's process: %v", err)
	}
	if err := machine.Handle(p.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *started.Locator, Kind: runtime.Gone, At: time.Now(),
	}}); err != nil {
		t.Fatalf("the retro's process ends: %v", err)
	}
	testwait.Returns(t, "the retro claim's machine's decisions in flight to end", machine.Wait)
	failed := machine.Claim()
	// A gone claim is not over either: the store marks only a queued claim over.
	if !supervise.IsGone(failed.State) || failed.Over {
		t.Fatalf("setup: after its process ended with one launch allowed, the retro's claim is %s (over %t, cause %q), want it gone and not over",
			failed.State, failed.Over, failed.FailureCause)
	}

	id := terminalEventID(failed, failed.State)
	rig := &failedRetroAgentRig{t: t, ctx: p.ctx, st: p.st, records: records, agent: launch.Claim}
	got := testwait.Until(t, "the failure of the retro's claim to end its retro", func() (failedRetroRow, bool) {
		applied, err := intake.Applied(p.ctx, p.st.Pool(), terminalSource, []string{id})
		if err != nil {
			t.Fatal(err)
		}
		row := rig.retro()
		return row, applied[id] && row.ended
	})
	if got.outcome != string(record.RetroOutcomeStopped) || got.endedBy != string(record.RetroEndAgentGone) {
		t.Fatalf("after the failure of the claim that RetroAfterClose started, the retro after the close is %+v; want it ended stopped by "+
			"its agent's going", got)
	}
	testwait.Until(t, "the task observation to notice the failed launch of the retro task", func() (int, bool) {
		var notices int
		if err := p.st.Pool().QueryRow(p.ctx, `select count(*) from processed_events where source = 'task-launch-failed' and event_id = $1`,
			launch.BindingID).Scan(&notices); err != nil {
			t.Fatal(err)
		}
		return notices, notices == 1
	})
	// The task observation records its notice once per launch (processed_events), and the workflow's RetroOnly fact,
	// applied above, queues none of its own, so the issue holds exactly one worker-died notice.
	if died := rig.workerDied(); died != 1 {
		t.Fatalf("the failed launch of the retro task queued %d worker-died notices, want exactly one", died)
	}
}
