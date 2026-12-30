package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTaskTextBindingKeepsTheReviewInputs(t *testing.T) {
	t.Parallel()
	c := taskTextOf("reviewer")
	c.snapshot.Plan = &dispatch.WorkflowPlan{ID: "selected-review-plan", Version: new(4)}
	c.launch.Issue, c.launch.Attempt, c.launch.Launch = custodyTestIssue, custodyTestAttempt, 1
	c.confirmed.ReviewComparison = &report.ReviewComparison{Repository: "acme/widgets", RepositoryID: 100,
		PullRequest: 17, Base: c.confirmed.ReviewBase, Head: c.confirmed.Placement.Revision,
		State: report.ReviewComparisonProved, MergeBase: c.confirmed.ReviewBase}
	client := &commandTaskConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{
		team: c.launch.TeamRun, acceptedRevision: 6, reviewBase: c.confirmed.ReviewBase},
		plan: c.snapshot.Plan, reviewComparison: c.confirmed.ReviewComparison}
	text, err := renderTaskLaunchBrief(c.snapshot, c.attempt, c.launch, c.confirmed, taskTextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	binding := report.Binding{TeamRun: c.launch.TeamRun, BindingID: c.launch.BindingID, ReadinessRevision: 6,
		Repository: c.confirmed.Placement.Repository, Revision: c.confirmed.Placement.Revision, PullRequest: 17}
	w := &workflowRuntime{}
	if _, err := w.bindTaskText(t.Context(), client, c.launch, binding, c.snapshot, c.confirmed, text); err != nil {
		t.Fatalf("bind the reviewer's text: %v", err)
	}
	if len(client.saved) != 1 || !strings.Contains(client.saved[0].Text, c.confirmed.ReviewBase) {
		t.Fatalf("saved review task = %+v, want its confirmed comparison and text", client.saved)
	}
}

type changingTaskTextBoard struct {
	*commandTaskConfirmation
	snapshot dispatch.WorkflowSnapshot
	reads    int
}

func (b *changingTaskTextBoard) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	b.reads++
	return b.snapshot, nil
}

func (b *changingTaskTextBoard) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func TestAPlanChangedBeforeTextBindingIsLoggedAndRetriedFromANewSnapshot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = taskLeftSpecs{Specs: r.sup.deps.Specs, repository: ghrepo.MustParse("acme/widgets")}
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, _ := readyExecutionWorker(t, r, life.Epoch, "command-worker")
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	old := &dispatch.WorkflowPlan{ID: "plan-before", Version: new(1), Tasks: []dispatch.WorkflowTask{
		{ID: "build", BlockID: "build", Role: "implementer", Text: "The old selected instructions."}}}
	current := &dispatch.WorkflowPlan{ID: "plan-after", Version: new(2), Tasks: []dispatch.WorkflowTask{
		{ID: "build", BlockID: "build", Role: "implementer", Text: "The new selected instructions."}}}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"}}
	board := &changingTaskTextBoard{commandTaskConfirmation: &commandTaskConfirmation{
		taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}, plan: old},
		snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Plan: old, Attempts: []dispatch.WorkflowAttempt{attempt}}}
	board.beforeBind = func() { board.plan, board.snapshot.Plan = current, current }
	logged := &syncBuffer{}
	runs := newTaskwayRuns()
	registry := taskway.NewRegistry()
	registry.Ordered(worker, taskway.Run{Generation: machine.Claim().Generation})
	runs.serve(taskway.NewAgents(), registry, r.sup.post, st, time.Now, quietLogger())
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: board, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, agentRuns: runs, agentProgramRole: func(claim.Role) bool { return true },
		life: ctx, log: slog.New(slog.NewJSONHandler(logged, nil)), issueReconcileWake: make(chan struct{}, 1)}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	err = w.runSelectedTask(ctx, board, board.snapshot, slot, attempt)
	var refused *dispatch.Error
	if !errors.As(err, &refused) || refused.Status != http.StatusConflict {
		t.Fatalf("the stale binding returned %v, want a wrapped refusal so the queue reads again", err)
	}
	if len(board.saved) != 0 {
		t.Fatal("the stale snapshot's text was saved")
	}
	if got, _, err := st.LatestTaskLaunch(ctx, launch.Issue, launch.Task, launch.Attempt); err != nil || got.ProcessGeneration != 0 {
		t.Fatalf("the stale snapshot started a task: %+v, %v", got, err)
	}
	if text := logged.String(); !strings.Contains(text, refused.Message) || !strings.Contains(text, custodyTestAttempt) || !strings.Contains(text, `"launch":1`) {
		t.Fatalf("the refusal log lacks its message or launch: %s", text)
	}
	retryErr := err
	applied := make(chan error, 1)
	q, err := newTaskIssueQueue(w, board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		err := w.runSelectedTask(ctx, board, snapshot, slot, snapshot.Attempts[0])
		applied <- err
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues = q
	q.retryAfter(ctx, intake.IssueHint{Issue: custodyTestIssue, Reload: true})(retryErr)
	if !q.owesRetry() {
		t.Fatal("the queue owes no read after the rejected text")
	}
	q.retry(ctx)
	if err := testwait.Receive(t, "the task starts after the queue reads the new plan", applied); err != nil {
		t.Fatal(err)
	}
	if board.reads != 1 || len(board.saved) != 1 || board.saved[0].PlanID != current.ID ||
		!strings.Contains(board.saved[0].Text, "The new selected instructions.") || strings.Contains(board.saved[0].Text, "The old selected instructions.") {
		t.Fatalf("fresh reads %d, saved text %+v, want only the new plan's text", board.reads, board.saved)
	}
	if got, _, err := st.LatestTaskLaunch(ctx, launch.Issue, launch.Task, launch.Attempt); err != nil || got.ProcessGeneration != machine.Claim().Generation {
		t.Fatalf("the new snapshot did not start the task: %+v, %v", got, err)
	}
}

func TestTaskCustodyRefusalsNameTheLaunchAndDispatchMessageOnce(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"start task", "waiting notice"} {
		t.Run(path, func(t *testing.T) {
			logged := &syncBuffer{}
			log := slog.New(slog.NewJSONHandler(logged, nil))
			refused := &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN", Message: "the launch belongs to another session"}
			authority := &startTaskAuthority{err: refused}
			row := startTaskLaunchRow(mustClaimToken(t, startTaskIssue, claim.RoleImplementer), startTaskSession, startTaskGeneration)
			var run func()
			if path == "start task" {
				rig := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority)
				rig.runs.log = log
				run = func() { rig.ask(t, startTaskGeneration, startTaskSession) }
			} else {
				rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{row})
				rig.authority.err = refused
				rig.notices.log = log
				run = func() {
					rig.at = rig.at.Add(taskNoticeLongest)
					rig.pass()
				}
			}
			run()
			run()
			text := logged.String()
			if strings.Count(text, refused.Message) != 1 || !strings.Contains(text, startTaskIssue) ||
				!strings.Contains(text, startTaskAttempt) || !strings.Contains(text, `"launch":1`) {
				t.Fatalf("the refusal was not logged once with its launch and message: %s", text)
			}
			refused.Message = "the selected plan has changed"
			run()
			if strings.Count(logged.String(), refused.Message) != 1 {
				t.Fatalf("a different refusal was suppressed: %s", logged.String())
			}
		})
	}
}
