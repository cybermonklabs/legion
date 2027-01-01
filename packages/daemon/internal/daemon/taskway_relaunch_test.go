package daemon

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type taskwayRelaunchBoard struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	store *store.Store
	texts map[claim.TaskLaunch]*report.SavedTaskText

	retired []uint64
}

func (b *taskwayRelaunchBoard) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, input report.Binding) (report.Confirmation, error) {
	key := claim.TaskLaunch{Issue: issue, Task: "build", Attempt: attempt, Launch: number}
	row, err := b.store.ReadTaskLaunch(ctx, key, input.TeamRun)
	if err != nil || row.BindingID != input.BindingID || input.ReadinessRevision != 6 {
		return report.Confirmation{}, fmt.Errorf("confirmation does not match its reservation: %+v, %v", input, err)
	}
	if input.TaskText != nil {
		text := input.TaskText
		if text.Text == "" || text.PlanID != "" || text.PlanVersion != 0 || text.ReviewBase != "" || text.ReviewComparison != nil {
			return report.Confirmation{}, fmt.Errorf("text has unexpected composing inputs: %+v", text)
		}
		at := time.Now()
		b.texts[key] = &report.SavedTaskText{Text: text.Text, BoundAt: &at}
	}
	return report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, TaskText: b.texts[key],
		Placement: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: input.Repository}}, nil
}

func (b *taskwayRelaunchBoard) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if slices.Contains(b.retired, number) {
		return report.Retirement{}, nil
	}
	row, found, err := b.store.LatestTaskLaunch(ctx, issue, "build", attempt)
	if err != nil || !found || row.Launch != number || row.EndedAt == nil {
		return report.Retirement{}, fmt.Errorf("retirement has no ended launch: %+v, %v", row, err)
	}
	b.retired = append(b.retired, number)
	return report.Retirement{}, nil
}

func (b *taskwayRelaunchBoard) TaskLaunchText(ctx context.Context, key claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	row, err := b.store.ReadTaskLaunch(ctx, key, proof.TeamRun)
	if err != nil || row.TaskLaunchProof != proof || row.Session != session {
		return dispatch.TaskLaunchWord{}, fmt.Errorf("read does not hold the exact launch: %+v, %v", row, err)
	}
	return dispatch.TaskLaunchWord{Eligible: true, TaskText: b.texts[key]}, nil
}

func TestAnAgentRunBindsItsNextLaunchAfterDyingInsideATurn(t *testing.T) {
	t.Parallel()
	for _, alreadyHeld := range []bool{false, true} {
		t.Run(fmt.Sprintf("old relaunch already held=%t", alreadyHeld), func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = taskLeftSpecs{Specs: r.sup.deps.Specs, repository: ghrepo.MustParse("acme/widgets")}
			var releaseHeld atomic.Bool
			r.sup.deps.ProjectReleaseHolds = releaseHeld.Load
			registry := taskway.NewRegistry()
			var commandEnabled atomic.Bool
			commandEnabled.Store(true)
			r.sup.deps.AgentRun = func(token claim.Token, generation uint64) bool {
				run, found := registry.AgentRun(token)
				return commandEnabled.Load() && found && run.Generation == generation
			}
			life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			worker, machine, _ := readyExecutionWorker(t, r, life.Epoch, "restarted-command")
			c := machine.Claim()
			registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			first, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.BindTaskProcess(ctx, first, c.Generation); err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskSession(ctx, first, c.Session); err != nil {
				t.Fatal(err)
			}
			if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker}); err != nil {
				t.Fatal(err)
			}
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
				t.Fatal(err)
			}
			board := &taskwayRelaunchBoard{store: st, texts: map[claim.TaskLaunch]*report.SavedTaskText{}}
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), registry, r.sup.post, st, time.Now, quietLogger())
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: board, dispatchProject: "LEGION", projectID: r.project,
				outbox: &outbox{supervisor: r.sup}, agentRuns: runs, agentProgramRole: func(claim.Role) bool { return true }}
			attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"},
				Launches: []dispatch.WorkflowLaunch{{Number: first.Launch, Session: c.Session,
					Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: "acme/widgets"}}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.runSelectedTask(ctx, board, snapshot, slot, attempt); err != nil {
				t.Fatal(err)
			}
			c = machine.Claim()
			if c.Generation < 2 || c.State != supervise.StateLaunching {
				t.Fatalf("no new process: %+v", c)
			}
			registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
			releaseHeld.Store(true)
			commandEnabled.Store(!alreadyHeld)
			for _, ev := range []supervise.Event{
				supervise.RequestRegister{Claim: worker, Generation: c.Generation, Session: c.Session, SessionFile: c.SessionFile, PluginContract: api.DaemonAPIVersion()},
				supervise.RequestReady{Claim: worker, Generation: c.Generation, Session: c.Session},
			} {
				if err := machine.Handle(ctx, ev); err != nil {
					t.Fatal(err)
				}
			}
			commandEnabled.Store(true)
			if alreadyHeld && machine.Claim().Pending == nil {
				t.Fatal("fixture held no old relaunch delivery")
			}
			if !alreadyHeld && machine.Claim().Pending != nil {
				t.Errorf("new command process queued an old relaunch: %+v", machine.Claim().Pending)
			}
			if err := w.runSelectedTask(ctx, board, snapshot, slot, attempt); err != nil {
				t.Fatal(err)
			}
			second, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
			if err != nil || !found || second.Launch != 2 || second.Session != c.Session || second.ProcessGeneration != c.Generation {
				t.Fatalf("launch 2 never bound: %+v, found %t, %v; pending %+v", second, found, err, machine.Claim().Pending)
			}
			if got := machine.Claim(); got.Pending != nil || got.EndedWork.Tells() {
				t.Fatalf("old recovery remains: pending=%+v ended=%+v", got.Pending, got.EndedWork)
			}
			var sent []notify.Message
			notices := newTaskwayNotices(registry, taskway.NewAgents(), st, board, givesWork, nobodyWaits, func(_ context.Context, message notify.Message) error { sent = append(sent, message); return nil }, "LEGION", time.Now, quietLogger())
			notices.pass(ctx)
			if len(sent) != 1 || sent[0].Target != second.Session {
				t.Fatalf("launch 2 has no due notice: %+v", sent)
			}
		})
	}
}
