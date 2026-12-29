package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (w *workflowRuntime) scheduleTaskWaits(ctx context.Context, snapshot dispatch.WorkflowSnapshot, team string) error {
	for _, taskWait := range snapshot.TaskWaits() {
		attempt, found := taskAttemptOf(snapshot, taskWait.Attempt)
		if !taskWait.Current || !found || team == "" || attempt.TeamRun != team {
			continue
		}
		row, err := record.NewOutboxRow(snapshot.Issue, record.WaitDue{ID: taskWait.ID}, taskWait.WakeAt)
		if err != nil {
			return err
		}
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			fresh, err := w.records.MarkProcessed(ctx, tx, "task-wait-deadline", taskWait.ID)
			if err != nil || !fresh {
				return err
			}
			return w.records.Enqueue(ctx, tx, row)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) ownsStandingAdmissionWait(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
	if err != nil || team == "" {
		return false, err
	}
	for _, taskWait := range snapshot.TaskWaits() {
		attempt, found := taskAttemptOf(snapshot, taskWait.Attempt)
		if taskWait.EndedAt != nil || !found || !attempt.Current || attempt.Report != nil ||
			attempt.TaskKey != taskWait.Task || attempt.TeamRun != team ||
			attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue || len(attempt.Launches) == 0 {
			continue
		}
		launch := attempt.Launches[len(attempt.Launches)-1]
		if !launch.Retired && launch.Number == taskWait.Launch && launch.Session == taskWait.Session {
			return true, nil
		}
	}
	return false, nil
}
func taskWaitStanding(snapshot dispatch.WorkflowSnapshot, team string) (string, map[string]bool) {
	waiting := make(map[string]bool)
	var reason string
	for _, taskWait := range snapshot.TaskWaits() {
		attempt, found := taskAttemptOf(snapshot, taskWait.Attempt)
		if taskWait.Current && found && team != "" && attempt.TeamRun == team {
			waiting[taskWait.Attempt] = true
			reason = taskWait.WaitingOn
		}
	}
	return reason, waiting
}

func (w *workflowRuntime) reconcileTaskWaitAdmission(ctx context.Context, snapshot dispatch.WorkflowSnapshot,
	facts taskgraph.Issue, reason string, releasedForWait bool,
) error {
	if w.admission == nil || !facts.Runnable || len(snapshot.TaskWaits()) == 0 {
		return nil
	}
	if reason == "" && !releasedForWait {
		w.admission.ForgetTaskWait(snapshot.Issue)
		return nil
	}
	facts.Admitted = true
	var runnable bool
	for _, action := range taskgraph.Decide(facts) {
		runnable = runnable || action.Kind == taskgraph.Launch || action.Kind == taskgraph.SelectDefault
	}
	if runnable && !releasedForWait {
		return nil
	}
	return store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.admission.ReconcileTaskWait(ctx, tx, admit.TaskWaitFacts{Issue: snapshot.Issue, WaitingOn: reason, Runnable: runnable})
	})
}

func (r *outbox) taskWaitDue(ctx context.Context, row record.OutboxRow, due record.WaitDue) (bool, error) {
	native, err := store.ReadOnly(ctx, r.pool, "identify the task wait deadline", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var native bool
		err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source = 'task-wait-deadline' and event_id = $1)`,
			due.ID).Scan(&native)
		return native, err
	})
	if err != nil || !native {
		return native, err
	}
	client, ok := r.dispatch.(dispatch.TaskWaitClient)
	if !ok {
		return true, fmt.Errorf("cannot read Dispatch authority for task wait %s", due.ID)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, row.Issue)
	if dispatch.Missing(err) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	for _, taskWait := range snapshot.TaskWaits() {
		if taskWait.ID == due.ID {
			return true, r.deliverTaskWait(ctx, row, taskWait, client)
		}
	}
	return true, nil
}

func (r *outbox) deliverTaskWait(ctx context.Context, row record.OutboxRow, taskWait report.TaskWait, client dispatch.TaskWaitClient) error {
	if !taskWait.Current {
		return nil
	}
	if taskWait.WakeAt.After(r.now()) {
		return wait.Until(taskWait.WakeAt, "the task wait deadline has not arrived")
	}
	launch, found, err := store.TaskWaitLaunch(ctx, r.pool, row.Issue, taskWait.Task, taskWait.Attempt, taskWait.Launch)
	if err != nil || !found || launch.EndedAt != nil || launch.Session != taskWait.Session {
		return err
	}
	work, ok := r.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return fmt.Errorf("cannot read task authority for wait %s", taskWait.ID)
	}
	eligible, err := work.TaskLaunchEligible(ctx, launch.TaskLaunch, taskWait.Session, launch.TaskLaunchProof)
	if taskCustodyRefusal(err) {
		return nil
	}
	if err != nil || !eligible {
		return err
	}
	paused, err := store.ReadOnly(ctx, r.pool, "read the task wait's project pause", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var paused bool
		err := tx.QueryRow(ctx, `select exists (select 1 from project_pauses where project = $1 and ended_at is null)`,
			r.dispatchProject).Scan(&paused)
		return paused, err
	})
	if err != nil {
		return err
	}
	if paused {
		return wait.Errorf("task wait %s waits for project %s to resume", taskWait.ID, r.dispatchProject)
	}
	if r.reportSender == nil {
		return fmt.Errorf("cannot deliver task wait %s without a session sender", taskWait.ID)
	}
	if r.taskWaitProcess != nil {
		if ready, err := r.taskWaitProcess(ctx, taskWait, launch); !ready || err != nil {
			return err
		}
	}
	text := fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\nContinue the work as it stands. If you must wait more, declare a new wait.", taskWait.ID, taskWait.WaitingOn)
	if err := r.reportSender(ctx, notify.Message{Target: taskWait.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
		Text: text, IdempotencyKey: record.OutboxPublishKey(row.ID, row.CreatedAt), LiveOnly: true}); err != nil {
		return err
	}
	_, err = client.EndTaskWait(ctx, row.Issue, taskWait.ID, launch.TaskWaitProof())
	return err
}

func (w *workflowRuntime) taskWaitProcess(ctx context.Context, due report.TaskWait, launch store.SavedTaskLaunch) (bool, error) {
	sup := w.outbox.supervisor
	m, unpin, found, err := sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		return false, err
	}
	defer unpin()
	c := m.View().Claim
	if c.Issue != launch.Issue || c.Session != launch.Session || c.StopHolds() || supervise.ClaimOver(&c) || c.State == supervise.StateFailed {
		return false, nil
	}
	if allowed, err := w.taskLaunchAllowed(ctx, launch.Issue); err != nil || !allowed {
		if err == nil {
			err = wait.Errorf("task wait %s waits for its issue's launch authority", due.ID)
		}
		return false, err
	}
	resuming := c.NativeTaskStartBinding == launch.BindingID && c.EndedWork.TaskWait == due.ID
	if resuming && c.UnfinishedLaunch() {
		s := supervision{supervisor: sup, runtime: sup.deps.Runtime}
		if _, err := s.recoverUnfinishedTaskProcess(ctx, m); err != nil {
			return false, err
		}
		return false, wait.Errorf("task wait %s waits for the resumed process to register", due.ID)
	}
	sameProcess := c.Generation == launch.ProcessGeneration && reflect.DeepEqual(c.Locator, launch.ProcessLocator)
	if sameProcess && c.Locator != nil && c.ProcessEndedAt().IsZero() {
		if supervise.SaidReady(c.State) {
			return true, nil
		}
		return false, wait.Errorf("task wait %s waits for the worker to be ready", due.ID)
	}
	if !taskWaitCanResume(c, launch, due.ID) {
		return false, nil
	}
	client := w.dispatch.(dispatch.TaskWorkflowClient)
	snapshot, err := client.WorkflowSnapshot(ctx, launch.Issue)
	if taskCustodyRefusal(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	attempt, found := taskAttemptOf(snapshot, due.Attempt)
	if !found || len(attempt.Launches) == 0 {
		return false, nil
	}
	// The exact binding was authorized in deliverTaskWait. Same-issue
	// workflow reads omit it from the public launch snapshot.
	confirmed := attempt.Launches[len(attempt.Launches)-1]
	if confirmed.Number != launch.Launch || confirmed.Retired || confirmed.Session != launch.Session || confirmed.Placement == nil ||
		confirmed.BindingID != "" && confirmed.BindingID != launch.BindingID {
		return false, nil
	}
	spec, err := w.selectedTaskLaunchSpec(ctx, snapshot, attempt, c.Issue, *confirmed.Placement)
	if err != nil {
		return false, err
	}
	if taskUsesReviewRange(attempt.Definition) {
		placement := confirmed.Placement
		binding := report.Binding{TeamRun: launch.TeamRun, BindingID: launch.BindingID, AgentKey: confirmed.Agent, Session: c.Session,
			Repository: placement.Repository, Revision: placement.Revision, PullRequest: placement.PullRequest, RoleType: c.SessionRun.RoleType}
		review, err := client.ConfirmTaskLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch, binding)
		if taskCustodyRefusal(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		spec.ConfirmedReviewBase, spec.ReviewComparison = &review.ReviewBase, review.ReviewComparison
	}
	check := func(ctx context.Context, _ string) error {
		current, err := client.WorkflowSnapshot(ctx, launch.Issue)
		if taskCustodyRefusal(err) {
			return store.ErrTaskCustodyChanged
		}
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(current.TaskWaits(), func(wait report.TaskWait) bool {
			return wait.Current && wait.ID == due.ID && wait.Task == launch.Task &&
				wait.Attempt == launch.Attempt && wait.Launch == launch.Launch && wait.Session == launch.Session
		}) {
			return store.ErrTaskCustodyChanged
		}
		allowed, err := w.taskLaunchAllowed(ctx, launch.Issue)
		if err != nil {
			return err
		}
		if !allowed {
			return wait.Errorf("task wait %s waits for its issue's launch authority", due.ID)
		}
		return nil
	}
	matches := func(current supervise.Claim) bool {
		return current.Generation == c.Generation && current.SessionFile == c.SessionFile && taskWaitCanResume(current, launch, due.ID)
	}
	prepare := func(ctx context.Context, generation uint64, roleType string) error {
		if err := check(ctx, roleType); err != nil {
			return err
		}
		return w.bootStore.BindTaskWaitProcess(ctx, launch, generation)
	}
	if err := m.StartTaskProcessForWait(withTaskLaunch(ctx, spec), due.ID, launch.BindingID, matches, check, prepare); err != nil {
		if errors.Is(err, supervise.ErrStopHolds) || errors.Is(err, store.ErrTaskCustodyChanged) {
			return false, nil
		}
		return false, err
	}
	return false, wait.Errorf("task wait %s waits for the resumed worker", due.ID)
}

func taskWaitCanResume(c supervise.Claim, launch store.SavedTaskLaunch, id string) bool {
	if c.State != supervise.StateQueued || !c.EndKeptTask || c.Issue != launch.Issue || c.Token != launch.Claim || c.Session != launch.Session ||
		c.ProjectReleased() || supervise.ClaimOver(&c) || c.StopHolds() {
		return false
	}
	if p := c.Pending; p != nil && !p.Relaunch() && (p.TaskLaunch == nil || *p.TaskLaunch != launch.TaskLaunch || p.TaskLaunchProof != launch.TaskLaunchProof) {
		return false
	}
	if _, turning := c.OpenTurn(); turning {
		return false
	}
	if c.Locator == nil {
		return c.NativeTaskStartBinding == launch.BindingID && c.EndedWork.TaskWait == id && c.Generation >= launch.ProcessGeneration
	}
	return c.Generation == launch.ProcessGeneration && !c.ProcessEndedAt().IsZero() &&
		reflect.DeepEqual(c.Locator, launch.ProcessLocator)
}
