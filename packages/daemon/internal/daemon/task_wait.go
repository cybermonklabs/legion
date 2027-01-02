package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (w *workflowRuntime) scheduleTaskWaits(ctx context.Context, snapshot dispatch.WorkflowSnapshot, team string) error {
	for _, taskWait := range snapshot.TaskWaits() {
		attempt, found := taskAttemptOf(snapshot, taskWait.Attempt)
		if !taskWait.Current || !found {
			continue
		}
		issue, due := snapshot.Issue, record.WaitDue{ID: taskWait.ID}
		switch {
		case attempt.TeamProject == w.dispatchProject && attempt.TeamIssue != snapshot.Issue && claim.KeyOfProject(w.dispatchProject, attempt.TeamIssue):
			issue, due.SourceIssue = attempt.TeamIssue, snapshot.Issue
		case team == "" || attempt.TeamRun != team:
			continue
		}
		row, err := record.NewOutboxRow(issue, due, taskWait.WakeAt)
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
		if err := w.expediteMatchedTaskWait(ctx, snapshot, taskWait, issue); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) expediteMatchedTaskWait(ctx context.Context, snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait, issue string) error {
	if _, matched, err := readTaskWaitPass(ctx, w.dispatch, snapshot, taskWait); err != nil || !matched {
		if err != nil {
			w.log.Warn("the daemon could not read whether the check a wait waits for passed; the wait keeps its deadline",
				"issue", snapshot.Issue, "wait", taskWait.ID, "error", err)
		}
		return nil
	}
	moved := false
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = $2 and payload->>'id' = $3`,
			issue, string(record.OutboxKindWaitDue), taskWait.ID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		moved, err = w.records.ExpediteOutbox(ctx, tx, record.OutboxRow{ID: id, Kind: record.OutboxKindWaitDue, Issue: issue}, w.clockNow())
		return err
	})
	if err != nil {
		return fmt.Errorf("bring forward the wait %s of %s, whose check passed: %w", taskWait.ID, snapshot.Issue, err)
	}
	if moved {
		w.wakeOutbox(issue, record.OutboxKindWaitDue)
	}
	return nil
}

type taskWaitPass struct {
	check  string
	result dispatch.CheckResult
	open   []string
}

func protectedMerges(snapshot dispatch.WorkflowSnapshot) map[string]bool {
	merges := make(map[string]bool)
	for _, pull := range snapshot.PullRequests {
		if pull.State == "merged" && pull.Protected && pull.Merge != "" {
			merges[pull.Merge] = true
		}
	}
	return merges
}

func waitsForAfterMergeCheck(snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait) bool {
	plan := snapshot.PlanTask
	if !taskWait.Current || plan == nil || plan.Key != taskWait.Task || plan.Attempt != taskWait.Attempt || len(protectedMerges(snapshot)) == 0 {
		return false
	}
	attempt, found := taskAttemptOf(snapshot, taskWait.Attempt)
	if !found || !attempt.Current || attempt.Report != nil || attempt.TaskKey != taskWait.Task || len(attempt.Launches) == 0 {
		return false
	}
	launch := attempt.Launches[len(attempt.Launches)-1]
	return !launch.Retired && launch.Number == taskWait.Launch && launch.Session == taskWait.Session
}

func readTaskWaitPass(ctx context.Context, client any, snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait) (taskWaitPass, bool, error) {
	reader, ok := client.(dispatch.CheckResultsReader)
	if !ok || !waitsForAfterMergeCheck(snapshot, taskWait) {
		return taskWaitPass{}, false, nil
	}
	read, err := reader.ReadCheckResults(ctx, snapshot.Issue)
	if dispatch.Missing(err) {
		return taskWaitPass{}, false, nil
	}
	if err != nil {
		return taskWaitPass{}, false, fmt.Errorf("read the checks of %s for wait %s: %w", snapshot.Issue, taskWait.ID, err)
	}
	pass, matched := matchedTaskWaitPass(snapshot, taskWait, read)
	return pass, matched, nil
}

func matchedTaskWaitPass(snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait, read dispatch.CheckResults) (taskWaitPass, bool) {
	merges := protectedMerges(snapshot)
	var pass taskWaitPass
	matched := false
	for _, check := range read.Checks {
		if check.Issue != snapshot.Issue || check.When != dispatch.CheckAfterMerge && check.When != dispatch.CheckDefaultBranch {
			continue
		}
		if check.PassStands.Answer != dispatch.PassStandsYes {
			pass.open = append(pass.open, check.BlockID)
			continue
		}
		for _, result := range check.Results {
			stands := result.CommitStands
			if !slices.Contains(check.PassStands.Results, result.ID) || result.Verdict != dispatch.ResultPass ||
				result.CheckIssue != snapshot.Issue || result.Check != check.BlockID ||
				stands == nil || stands.Answer != dispatch.ResultAtBasis || stands.Basis == nil || !merges[stands.Basis.MergeCommit] ||
				!result.CreatedAt.After(taskWait.DeclaredAt) || result.CreatedAt.After(taskWait.WakeAt) {
				continue
			}
			if !matched || result.CreatedAt.After(pass.result.CreatedAt) {
				pass.check, pass.result, matched = check.BlockID, result, true
			}
		}
	}
	return pass, matched
}

func matchedTaskWaitText(issue string, taskWait report.TaskWait, pass taskWaitPass) string {
	text := fmt.Sprintf("What your wait %s waited for came: the post-merge check %s of %s passed on the protected merge %s (result %s).\n"+
		"You waited on this: %s\n", taskWait.ID, pass.check, issue, pass.result.CommitStands.Basis.MergeCommit, pass.result.ID, taskWait.WaitingOn)
	if len(pass.open) == 0 {
		text += fmt.Sprintf("Every post-merge check of %s has a standing pass now.", issue)
	} else {
		text += fmt.Sprintf("These post-merge checks of %s have no standing pass yet: %s.", issue, strings.Join(pass.open, ", "))
	}
	return text + "\nContinue the work as it stands. If you must wait more, declare a new wait."
}

// endTaskWaits ends each standing wait that is over and belongs to a launch of this daemon, and gives the snapshot in which
// it has ended.
func (w *workflowRuntime) endTaskWaits(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (dispatch.WorkflowSnapshot, error) {
	client, ok := w.dispatch.(dispatch.TaskWaitClient)
	if !ok || snapshot.People == nil {
		return snapshot, nil
	}
	people := *snapshot.People
	people.Waits = slices.Clone(people.Waits)
	snapshot.People = &people
	var failures error
	for i, held := range people.Waits {
		if held.TaskWait == nil || !held.TaskWait.Current {
			continue
		}
		launch, found, err := store.TaskWaitLaunch(ctx, w.pool, snapshot.Issue, held.TaskWait.Task, held.TaskWait.Attempt, held.TaskWait.Launch)
		if err != nil || !found || launch.Session != held.TaskWait.Session {
			failures = errors.Join(failures, err)
			continue
		}
		ended, over, err := endTaskWaitThatIsOver(ctx, w.pool, client, w.agentRuns, snapshot, *held.TaskWait, launch, w.clockNow(), w.log)
		if err != nil {
			failures = errors.Join(failures, err)
		} else if over {
			people.Waits[i].TaskWait, people.Waits[i].Current = &ended, false
		}
	}
	return snapshot, failures
}

// endTaskWaitThatIsOver ends a standing wait whose agent has started a turn since the turn that declared it, or is gone. An
// agent that is gone leaves a wait for its own job at once, and another wait at its time. So does a launch whose scope
// Dispatch ended.
func endTaskWaitThatIsOver(ctx context.Context, pool *store.Pool, client dispatch.TaskWaitClient, runs *taskwayRuns,
	snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait, launch store.SavedTaskLaunch, now time.Time, log *slog.Logger,
) (ended report.TaskWait, over bool, err error) {
	passed, err := store.TurnStartedAfterRequest(ctx, pool, taskWait.Session, taskWait.ID, runs.turnOf(launch.Claim, taskWait.Session))
	if err != nil {
		return taskWait, false, err
	}
	gone, err := store.TaskProcessEnded(ctx, pool, launch)
	if err != nil {
		return taskWait, false, err
	}
	end := report.TaskWaitEnd{TaskWaitProof: launch.TaskWaitProof()}
	switch due := !now.Before(taskWait.WakeAt); {
	case due && (passed || gone || taskWaitScopeEnded(snapshot, taskWait)):
		end.EndReason = report.WaitEndDeadline
	case passed:
		end.EndReason = report.WaitEndInterrupted
	case gone && taskWait.OwnJob != nil && *taskWait.OwnJob:
		end.EndReason = report.WaitEndAgentEnded
	default:
		return taskWait, false, nil
	}
	if ended, err = client.EndTaskWait(ctx, launch.Issue, taskWait.ID, end); err != nil {
		return taskWait, false, fmt.Errorf("end the wait %s of launch %d of %s: %w", taskWait.ID, launch.Launch, launch.Issue, err)
	}
	log.Info("a declared wait is over", "issue", launch.Issue, "attempt", launch.Attempt, "launch", launch.Launch, "wait", taskWait.ID, "reason", end.EndReason)
	return ended, true, nil
}

// declaredWaitStands says whether a wait that was declared for one of these launches stands.
func (w *workflowRuntime) declaredWaitStands(ctx context.Context, launches []store.SavedTaskLaunch) (bool, error) {
	client, ok := w.dispatch.(dispatch.TaskWaitClient)
	if !ok {
		return false, nil
	}
	var read []string
	for _, launch := range launches {
		if slices.Contains(read, launch.Issue) {
			continue
		}
		read = append(read, launch.Issue)
		snapshot, err := client.WorkflowSnapshot(ctx, launch.Issue)
		if dispatch.Missing(err) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read the waits of %s: %w", launch.Issue, err)
		}
		for _, taskWait := range snapshot.TaskWaits() {
			if taskWait.Current && slices.ContainsFunc(launches, func(held store.SavedTaskLaunch) bool {
				return held.Issue == launch.Issue && held.Task == taskWait.Task && held.Attempt == taskWait.Attempt &&
					held.Launch == taskWait.Launch && held.Session == taskWait.Session
			}) {
				return true, nil
			}
		}
	}
	return false, nil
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
		return w.admission.ReconcileTaskWait(ctx, tx, admit.TaskWaitFacts{
			Issue: snapshot.Issue, WaitingOn: reason,
			Runnable: runnable, ReleasedForWait: releasedForWait,
		})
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
	snapshot, err := client.WorkflowSnapshot(ctx, cmp.Or(due.SourceIssue, row.Issue))
	if dispatch.Missing(err) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	for _, taskWait := range snapshot.TaskWaits() {
		if taskWait.ID == due.ID {
			return true, r.deliverTaskWait(ctx, snapshot, taskWait, client)
		}
	}
	return true, nil
}

func (r *outbox) deliverTaskWait(ctx context.Context, snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait, client dispatch.TaskWaitClient) error {
	if !taskWait.Current {
		return taskWaitNotCurrent(snapshot, taskWait)
	}
	due := !taskWait.WakeAt.After(r.now())
	pass, matched, err := readTaskWaitPass(ctx, r.dispatch, snapshot, taskWait)
	switch {
	case err != nil && !due:
		return err
	case err != nil:
		r.log.Warn("the daemon could not read whether the check a wait waits for passed; its deadline wakes it",
			"issue", snapshot.Issue, "wait", taskWait.ID, "error", err)
	case !due && !matched:
		return wait.Until(taskWait.WakeAt, "the task wait deadline has not arrived")
	}
	launch, found, err := store.TaskWaitLaunch(ctx, r.pool, snapshot.Issue, taskWait.Task, taskWait.Attempt, taskWait.Launch)
	if err != nil || !found || launch.Session != taskWait.Session {
		return err
	}
	// Nobody has to hear that the time came when the agent is gone, when a turn has started since, or when Dispatch refuses
	// the launch for ever.
	if _, over, err := endTaskWaitThatIsOver(ctx, r.pool, client, r.agentRuns, snapshot, taskWait, launch, r.now(), r.log); over || err != nil {
		return err
	}
	end := report.TaskWaitEnd{TaskWaitProof: launch.TaskWaitProof(), EndReason: report.WaitEndDeadline}
	text := fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\nContinue the work as it stands. If you must wait more, declare a new wait.", taskWait.ID, taskWait.WaitingOn)
	key := "legion-task-wait/" + taskWait.ID
	if matched {
		gone, err := store.TaskProcessEnded(ctx, r.pool, launch)
		if err != nil {
			return err
		}
		end.EndReason = report.WaitEndMatched
		if gone {
			_, err := client.EndTaskWait(ctx, snapshot.Issue, taskWait.ID, end)
			return err
		}
		text, key = matchedTaskWaitText(snapshot.Issue, taskWait, pass), "legion-task-wait-matched/"+taskWait.ID
	}
	work, ok := r.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return fmt.Errorf("cannot read task authority for wait %s", taskWait.ID)
	}
	eligible, err := work.TaskLaunchEligible(ctx, launch.TaskLaunch, taskWait.Session, launch.TaskLaunchProof)
	if taskCustodyRefusal(err) || err == nil && !eligible {
		return r.refusedTaskWait(ctx, snapshot.Issue, taskWait.ID, client)
	}
	if err != nil {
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
	if err := r.reportSender(ctx, notify.Message{Target: taskWait.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
		Text: text, IdempotencyKey: key, LiveOnly: true}); err != nil {
		return err
	}
	_, err = client.EndTaskWait(ctx, snapshot.Issue, taskWait.ID, end)
	return err
}

func taskWaitNotCurrent(snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait) error {
	attempt, found := taskAttemptOf(snapshot, taskWait.Attempt)
	if taskWait.EndedAt != nil || !found || !attempt.Current || attempt.Report != nil || attempt.TaskKey != taskWait.Task ||
		len(attempt.Launches) == 0 {
		return nil
	}
	// A fold revokes the attempt for good, and Dispatch then asks for the release of the attempt's slot.
	if slices.ContainsFunc(taskSlots(snapshot), func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Attempt == taskWait.Attempt && slot.ReleaseRequired
	}) {
		return nil
	}
	launch := attempt.Launches[len(attempt.Launches)-1]
	if launch.Retired || launch.Number != taskWait.Launch || launch.Session != taskWait.Session {
		return nil
	}
	return wait.Routine(wait.Errorf("task wait %s is not current while its launch %d stands; its deadline waits for it to be current again",
		taskWait.ID, taskWait.Launch))
}

func taskWaitScopeEnded(snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait) bool {
	attempt, found := taskAttemptOf(snapshot, taskWait.Attempt)
	return found && slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == taskWait.Launch && launch.ScopeEndedAt != nil
	})
}

// refusedTaskWait reads the wait again after Dispatch refused its launch. A close between the row's read and its launch
// check makes the wait not current. A wait that is current again runs again: a reopen after that close, or a refusal that
// passes, such as a team whose architect is away for a moment, lets Dispatch take the launch again. A stop of the issue ends
// the launch's process, and the row then ends the wait as the wait of an ended process.
func (r *outbox) refusedTaskWait(ctx context.Context, issue, id string, client dispatch.TaskWaitClient) error {
	snapshot, err := client.WorkflowSnapshot(ctx, issue)
	if dispatch.Missing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, taskWait := range snapshot.TaskWaits() {
		if taskWait.ID != id {
			continue
		}
		if taskWait.Current {
			return wait.Errorf("Dispatch refused the launch of task wait %s, which is current again; its deadline runs again", id)
		}
		return taskWaitNotCurrent(snapshot, taskWait)
	}
	return nil
}
