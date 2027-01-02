package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (w *workflowRuntime) sendTaskTake(ctx context.Context, client dispatch.TaskWorkflowClient, saved store.SavedTaskTake) (refused bool, err error) {
	var inputs []dispatch.WorkflowDependencyInput
	if saved.TakeBasis != "" {
		if err := json.Unmarshal([]byte(saved.TakeBasis), &inputs); err != nil {
			return false, fmt.Errorf("read the saved dependency inputs for %s task %s: %w", saved.Issue, saved.Task, err)
		}
	}
	grant, err := client.TakeTask(ctx, saved.Issue, saved.Task, dispatch.TaskTake{
		TeamRun: saved.TeamRun, RequestID: saved.RequestID, ReadinessRevision: saved.ReadinessRevision, DependencyInputs: inputs,
	})
	if taskCustodyRefusal(err) {
		return true, w.bootStore.RefuseTaskTake(ctx, saved)
	}
	if err != nil {
		return false, err
	}
	if err := w.bootStore.RecordTaskTake(ctx, saved, grant.Attempt); err != nil {
		return false, err
	}
	w.readTaskIssueAgain(saved.Issue)
	return false, nil
}

func (w *workflowRuntime) launchSelectedTask(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) error {
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return errors.New("the daemon cannot take or confirm a task in Dispatch")
	}
	if allowed, err := w.taskLaunchAllowed(ctx, snapshot.Issue); !allowed || err != nil {
		return err
	}
	saved, pending, err := w.bootStore.PendingTaskTake(ctx, snapshot.Issue, slot.Key)
	if err != nil {
		return err
	}
	if saved.ReturnBasis != "" {
		return nil
	}
	if !legacyProductionTask(slot.Key) && (pending || slot.Ready) {
		if pending && slot.Ready && saved.ReadinessRevision < slot.ReadinessRevision {
			refused, err := w.sendTaskTake(ctx, client, saved)
			if err != nil || !refused {
				return err
			}
			pending = false
		}
		if !pending {
			var basis string
			if len(slot.DependencyInputs) != 0 {
				encoded, err := json.Marshal(slot.DependencyInputs)
				if err != nil {
					return err
				}
				basis = string(encoded)
			}
			saved, err = w.bootStore.ReserveTaskTakeWithBasis(ctx, snapshot.Issue, slot.Key, slot.ReadinessRevision, basis)
			if errors.Is(err, store.ErrTaskCustodyChanged) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		if saved.Attempt != "" || saved.ReturnBasis != "" {
			return nil
		}
		_, err := w.sendTaskTake(ctx, client, saved)
		return err
	}
	attempt, found := taskAttemptOf(snapshot, slot.Attempt)
	if !found {
		return nil
	}
	team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
	if err != nil || !launchReady(slot, attempt, team) {
		return err
	}
	return w.runSelectedTask(ctx, client, snapshot, slot, attempt)
}

func launchReady(slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt, team string) bool {
	return slot.LaunchReady && slot.ClosedAt == nil && !slot.Cancelled && team != "" && slot.TeamRun == team &&
		attempt.TeamRun == team && attempt.TaskKey == slot.Key && attempt.Report == nil
}

// taskWorkHold names what holds an issue's task work back.
type taskWorkHold string

const (
	taskWorkFree     taskWorkHold = ""
	taskWorkReplaced taskWorkHold = "the daemon is being replaced"
	taskWorkReleased taskWorkHold = "the project is being released"
	taskWorkPaused   taskWorkHold = "the project is paused"
	taskWorkStopped  taskWorkHold = "the issue is stopped"
	taskWorkUnread   taskWorkHold = "the daemon could not read it"
)

func (w *workflowRuntime) taskLaunchAllowed(ctx context.Context, issue string) (bool, error) {
	hold, err := w.taskWorkHold(ctx, issue)
	return hold == taskWorkFree && err == nil, err
}

var errTaskLaunchHeld = errors.New("the task launch is held")

func (w *workflowRuntime) taskLaunchHold(ctx context.Context, issue string) error {
	hold, err := w.taskWorkHold(ctx, issue)
	switch {
	case err != nil:
		return err
	case hold == taskWorkReplaced || hold == taskWorkReleased:
		return fmt.Errorf("%w: %s: %w", errTaskLaunchHeld, hold, runtime.ErrProjectReleased)
	case hold != taskWorkFree:
		return fmt.Errorf("%w: %s: %s", errTaskLaunchHeld, issue, hold)
	}
	return nil
}

// taskWorkHold says what holds the work of an issue back, and nothing when none does. A daemon that
// is being replaced, a project release and a pause hold the work for a while; a stopped issue ends
// it. The answer of "may I start" tells those apart, and taskLaunchAllowed does not.
func (w *workflowRuntime) taskWorkHold(ctx context.Context, issue string) (taskWorkHold, error) {
	if w.releaseMark.held() {
		return taskWorkReplaced, nil
	}
	release, found, err := w.bootStore.ReadProjectRelease(ctx, w.projectID)
	if err != nil {
		return taskWorkUnread, err
	}
	if found && release.Runs() {
		return taskWorkReleased, nil
	}
	_, paused, err := w.bootStore.OpenPause(ctx, w.dispatchProject)
	if err != nil {
		return taskWorkUnread, err
	}
	if paused {
		return taskWorkPaused, nil
	}
	stoppedBy, err := w.bootStore.IssueStopSource(ctx, issue)
	if err != nil {
		return taskWorkUnread, err
	}
	if stoppedBy != "" {
		return taskWorkStopped, nil
	}
	return taskWorkFree, nil
}

// bindTaskText saves the launch's task text in Dispatch. The agent of a run that gets its task with
// a command reads it there, so a launch without a saved text starts nothing. The text is written
// after the first confirmation, because it is written out of what that confirmation answered.
func (w *workflowRuntime) bindTaskText(ctx context.Context, client dispatch.TaskWorkflowClient,
	launch store.SavedTaskLaunch, binding report.Binding, snapshot dispatch.WorkflowSnapshot, confirmed report.Confirmation, text string,
) (report.Confirmation, error) {
	binding.TaskText = &report.TaskText{Text: text, ReviewBase: confirmed.ReviewBase, ReviewComparison: confirmed.ReviewComparison}
	if snapshot.Plan != nil {
		binding.TaskText.PlanID = snapshot.Plan.ID
		if snapshot.Plan.Version != nil {
			binding.TaskText.PlanVersion = *snapshot.Plan.Version
		}
	}
	saved := confirmed.TaskText
	alreadyBound := saved != nil && saved.BoundAt != nil && saved.Text != ""
	if alreadyBound {
		binding.TaskText.Text = saved.Text
	}
	pool := w.bootStore.Pool()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `update task_agent_launches set prepared_task_brief =
			case when $3 then $2::jsonb else coalesce(prepared_task_brief, $2::jsonb) end
			where binding_id = $1::uuid returning prepared_task_brief`, launch.BindingID, binding.TaskText, alreadyBound).Scan(&binding.TaskText)
	}); err != nil {
		return report.Confirmation{}, fmt.Errorf("reserve task text for launch %s: %w", launch.BindingID, err)
	}
	bound, err := client.ConfirmTaskLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch, binding)
	if err != nil {
		var refused *dispatch.Error
		if errors.As(err, &refused) && refused.Status == http.StatusConflict && refused.Code == "RUN_REPORT_CONFLICT" &&
			refused.Message == report.TaskTextStale {
			clearErr := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update task_agent_launches set prepared_task_brief = null
					where binding_id = $1::uuid and prepared_task_brief = $2::jsonb`, launch.BindingID, binding.TaskText)
				return err
			})
			err = errors.Join(err, clearErr)
		}
		return report.Confirmation{}, err
	}
	if bound.TaskText == nil || bound.TaskText.BoundAt == nil {
		return report.Confirmation{}, fmt.Errorf("Dispatch saved no task text for %s attempt %s launch %d, and its agent reads its task there",
			launch.Issue, launch.Attempt, launch.Launch)
	}
	if bound.TaskText.Text == "" {
		bound.TaskText.Text = binding.TaskText.Text
	}
	return bound, nil
}

func (w *workflowRuntime) retroLostToCleanup(ctx context.Context, issue, attempt string) (bool, error) {
	if begun, err := w.bootStore.TreeCleanupBegun(ctx, w.projectID, issue); !begun || err != nil {
		return false, err
	}
	if _, told := w.lostRetros.LoadOrStore(attempt, struct{}{}); !told {
		w.log.Warn("task launch: the retro of a closed issue does not start, since the cleanup of its tree has begun",
			"issue", issue, "attempt", attempt)
	}
	return true, nil
}

type waitingRetro struct {
	issue  string
	worker claim.Token
}

func (w *workflowRuntime) keepWaitingRetro(retro waitingRetro, unpin func()) {
	if earlier, kept := w.waitingRetros.Swap(retro, unpin); kept {
		earlier.(func())()
	}
}

func (w *workflowRuntime) letWaitingRetrosGo(issue string) {
	w.waitingRetros.Range(func(retro, _ any) bool {
		if retro.(waitingRetro).issue != issue {
			return true
		}
		if unpin, kept := w.waitingRetros.LoadAndDelete(retro); kept {
			unpin.(func())()
		}
		return true
	})
}

func taskCustodyRefusal(err error) bool {
	var refused *dispatch.Error
	return errors.As(err, &refused) && (refused.Status == http.StatusConflict || refused.Status == http.StatusNotFound)
}

func dispatchForbidden(err error) bool {
	var refused *dispatch.Error
	return errors.As(err, &refused) && refused.Status == http.StatusForbidden
}

const launchPullIdentityUnavailable = "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"

type taskLaunchRefusal struct{ error }

func (r taskLaunchRefusal) Unwrap() error { return r.error }

func confirmTaskLaunch(ctx context.Context, client dispatch.TaskWorkflowClient, launch claim.TaskLaunch, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := client.ConfirmTaskLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch, binding)
	var answer *dispatch.Error
	if taskCustodyRefusal(err) || errors.As(err, &answer) && answer.Code == launchPullIdentityUnavailable {
		err = taskLaunchRefusal{err}
	}
	return confirmed, err
}

func taskLaunchStands(snapshot dispatch.WorkflowSnapshot, sent dispatch.WorkflowTaskSlot, launch store.SavedTaskLaunch) (attempt dispatch.WorkflowAttempt, stands, moved bool) {
	slots := taskSlots(snapshot)
	at := slices.IndexFunc(slots, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == sent.Key })
	attempt, found := taskAttemptOf(snapshot, launch.Attempt)
	if at < 0 || !found {
		return attempt, false, false
	}
	slot := slots[at]
	stands = (snapshot.Open || ownRetro(snapshot, slot, attempt)) &&
		slot.Attempt == launch.Attempt && slot.TeamRun == launch.TeamRun && slot.ClosedAt == nil && !slot.Cancelled &&
		attempt.Current && attempt.TeamRun == launch.TeamRun && attempt.Report == nil &&
		!slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool {
			return l.Number > launch.Launch || l.Number == launch.Launch && (l.Retired || l.EndedAt != nil)
		})
	return attempt, stands, slot.ReadinessRevision != sent.ReadinessRevision || slot.LaunchReady != sent.LaunchReady
}

func ownRetro(snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) bool {
	return slot.Role == string(claim.RoleRetro) && strings.HasPrefix(slot.Key, claim.RetroTaskPrefix) &&
		(attempt.TeamIssue == "" || attempt.TeamIssue == snapshot.Issue)
}

func retroStandsAfterClose(snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt, project string) bool {
	return !snapshot.Open && snapshot.Status == record.DoneStatus && ownRetro(snapshot, slot, attempt) && attempt.Current &&
		(attempt.TeamIssue == "" || ownPlanStands(snapshot, project, attempt.TeamRun))
}

func taskStartOf(snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt, project string) supervise.TaskStart {
	switch {
	case retroStandsAfterClose(snapshot, slot, attempt, project):
		return supervise.RetroAfterClose
	case ownRetro(snapshot, slot, attempt):
		return supervise.RetroOfIssue
	}
	return supervise.EndsWithIssue
}

func (w *workflowRuntime) taskLaunchOwed(ctx context.Context, client dispatch.TaskWorkflowClient, sent dispatch.WorkflowTaskSlot, launch store.SavedTaskLaunch) (owed, moved bool, err error) {
	snapshot, err := client.WorkflowSnapshot(ctx, launch.Issue)
	if err != nil {
		return false, false, err
	}
	attempt, stands, moved := taskLaunchStands(snapshot, sent, launch)
	switch {
	case !stands || attempt.TeamIssue == "":
		return stands, moved, nil
	case attempt.TeamIssue == snapshot.Issue:
		return ownPlanStands(snapshot, w.dispatchProject, launch.TeamRun), moved, nil
	}
	team, err := client.WorkflowSnapshot(ctx, attempt.TeamIssue)
	return err == nil && holdsOwnPlan(team, w.dispatchProject, launch.TeamRun), moved, err
}

func (w *workflowRuntime) launchRefused(ctx context.Context, client dispatch.TaskWorkflowClient, issue string, revision int64, sent dispatch.WorkflowTaskSlot, launch store.SavedTaskLaunch, err error) error {
	var refusal taskLaunchRefusal
	if !errors.As(err, &refusal) {
		return errors.Join(err, w.custodyRefusals.refused(ctx, launch.Claim, launch, err))
	}
	refused, _ := refusedTaskLaunch(launch, err)
	w.custodyRefusals.note(w.log, refused.TaskLaunch, err)
	return w.settleRefusedLaunch(ctx, client, issue, revision, sent, launch, err)
}

func (w *workflowRuntime) settleRefusedLaunch(ctx context.Context, client dispatch.TaskWorkflowClient, issue string, revision int64, sent dispatch.WorkflowTaskSlot, launch store.SavedTaskLaunch, refusal error) error {
	refused, ending := refusedTaskLaunch(launch, refusal)
	waiting, cause := launch, "Dispatch has not confirmed it"
	if ending {
		waiting.Launch, cause = max(launch.Launch, refused.Launch+1), "Dispatch has not ended it"
	}
	owed, moved, err := w.taskLaunchOwed(ctx, client, sent, waiting)
	dispatchRefused := errors.As(refusal, new(*dispatch.Error))
	if dispatch.Missing(err) || moved && dispatchRefused || err == nil && !owed {
		return nil
	}
	if moved {
		cause = "its readiness moved while the daemon read it"
	}
	if allowed, err := w.taskLaunchAllowed(ctx, issue); !allowed || err != nil {
		return err
	}
	w.deferTaskLaunch(refused, revision, cause, errors.Join(refusal, err))
	return w.custodyRefusals.refused(ctx, launch.Claim, waiting, refusal)
}

func onlyTaskStartWait(err error) bool {
	return wait.OnlyWaits(err, runtime.ErrAwaitingPodRound, runtime.ErrTaskPodHeld,
		runtime.ErrTaskPreparation, runtime.ErrProcessStartStopped, runtime.ErrPreviousTreeInUse, runtime.ErrLaunchOfLeftTree)
}

func (w *workflowRuntime) deferBehindPreviousTree(launch store.SavedTaskLaunch, revision int64, err error) error {
	if !onlyTaskStartWait(err) {
		return err
	}
	why := "another tree holds its issue's Sandbox"
	if errors.Is(err, runtime.ErrLaunchOfLeftTree) {
		why = "its issue left the tree the launch names"
	} else if !errors.Is(err, runtime.ErrPreviousTreeInUse) {
		return err
	}
	w.deferTaskLaunch(launch, revision, why, err)
	return nil
}

func (w *workflowRuntime) deferTaskLaunch(launch store.SavedTaskLaunch, revision int64, why string, reason error) {
	w.deferTaskRead(launch.Issue, revision, why, reason, "task", launch.Task, "attempt", launch.Attempt, "launch", launch.Launch)
}

func (w *workflowRuntime) deferTaskRead(issue string, revision int64, why string, reason error, attrs ...any) {
	if w.taskIssues == nil {
		return
	}
	w.log.Warn("task launch: "+why+"; its claim waits for the next paced read of the issue",
		slices.Concat([]any{"issue", issue}, attrs, []any{"error", reason})...)
	w.taskIssues.deferRead(intake.IssueHint{Issue: issue, Revision: revision})
}

func (w *workflowRuntime) stopTaskIssueElsewhere(ctx context.Context, snapshot dispatch.WorkflowSnapshot, issue, tree string) (bool, error) {
	machines := w.outbox.claimsOfIssue(issue)
	var left []string
	for _, machine := range machines {
		if c := machine.View().Claim; c.Tree != tree && !c.RunsNothing() {
			left = append(left, fmt.Sprintf("%s:%s in tree %s", c.Token, c.State, c.Tree))
		}
	}
	stands := w.placedIn(issue, tree)
	var acted error
	if len(left) > 0 {
		acted = w.outbox.stopElsewhereWhile(ctx, record.Issue{Key: issue, Tree: tree}, stands)
	}
	if acted == nil {
		acted = retreeDormantClaims(ctx, machines, tree, stands)
	}
	if errors.Is(acted, supervise.ErrStepLeft) {
		w.deferTaskRead(snapshot.Issue, snapshot.Revision, "its issue moved after the launch read the issue's tree",
			fmt.Errorf("%s is no longer placed in tree %s that the launch read: %w", issue, tree, acted))
		return true, nil
	}
	if errors.Is(acted, wait.ErrWaiting) && w.taskIssues != nil {
		if told, _ := w.formerWaits.Swap(leftTreeWait(issue), tree); told != tree {
			w.log.Warn("a task waits for the workers of its issue in a tree the issue left", "error", acted)
		}
		w.taskIssues.readSoon(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
		return true, nil
	}
	w.formerWaits.Delete(leftTreeWait(issue))
	if acted != nil {
		return false, acted
	}
	if len(left) == 0 {
		return false, nil
	}
	if w.taskIssues != nil {
		w.log.Warn("the workers of a task's issue in a tree the issue left ended", "issue", issue, "tree", tree, "ended", strings.Join(left, ", "))
		w.taskIssues.readSoon(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
	}
	return true, nil
}

type leftTreeWait string

func (w *workflowRuntime) placedIn(issue, tree string) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		placed, err := w.bootStore.IssueTree(ctx, issue)
		return placed == tree, err
	}
}

func retreeDormantClaims(ctx context.Context, machines []*supervise.Machine, tree string, stands func(context.Context) (bool, error)) error {
	for _, machine := range machines {
		if c := machine.View().Claim; c.Tree != tree && c.RunsNothing() && !c.Gone() {
			if err := machine.Retree(supervise.Standing(ctx, stands), tree); err != nil {
				return err
			}
		}
	}
	return nil
}

// launchSettle keeps a move's end of a task worker and a launch of that worker apart. runSelectedTask holds the
// worker from before it reads the worker's process for the confirmation until it returns, and a move's end holds
// it while it ends the worker (settleBeforeMove). A launch that finds a move's end waits for its next pass,
// charging nothing. An end that finds a launch waits the same way only where the worker runs no process: a launch
// that confirms a live process binds the one it saw (BindTaskProcessSeen). The zero value holds nothing.
type launchSettle struct {
	mu   sync.Mutex
	held map[claim.Token]settleHolds
}

type settleHolds struct{ confirming, ending int }

func (s *launchSettle) confirm(worker claim.Token) (release func(), held bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held[worker].ending > 0 {
		return nil, false
	}
	return s.hold(worker, false), true
}

func (s *launchSettle) end(worker claim.Token) (release func(), confirming bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirming = s.held[worker].confirming > 0
	return s.hold(worker, true), confirming
}

func (s *launchSettle) hold(worker claim.Token, ending bool) (release func()) {
	s.count(worker, ending, 1)
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.count(worker, ending, -1)
	})
}

func (s *launchSettle) count(worker claim.Token, ending bool, by int) {
	h := s.held[worker]
	if ending {
		h.ending += by
	} else {
		h.confirming += by
	}
	if h == (settleHolds{}) {
		delete(s.held, worker)
		return
	}
	if s.held == nil {
		s.held = map[claim.Token]settleHolds{}
	}
	s.held[worker] = h
}

// settleBeforeMove lets a move end a worker that runs a process, and any other worker only once its launch is
// settled: no launch of the worker is under way, and its process is found or proven absent. It reads the claim
// under its hold, so a process that a launch has replaced does not count as the worker's. A task claim whose
// launch recorded no process is searched for first, as the launch path searches (recoverUnfinishedTaskProcess): the
// search adopts the process it finds, so the end stops it, or releases the launch it proves never started.
// Where it finds none and the launch only waits for its next try, the launch is settled too, and the end drops
// that try: in the tree the issue left, it can be refused and put off without end. While the launch is not
// settled it answers why, and the caller waits for its next pass, charging nothing; otherwise release lets the
// worker go once the end is over.
func (r *outbox) settleBeforeMove(ctx context.Context, machine *supervise.Machine) (why string, release func()) {
	release, confirming := r.launchSettle.end(machine.View().Claim.Token)
	c := machine.View().Claim
	if confirming && (c.Locator == nil || !c.ProcessEndedAt().IsZero()) {
		release()
		return fmt.Sprintf("%s:%s in tree %s, whose launch is under way", c.Token, c.State, c.Tree), nil
	}
	if !c.UnfinishedLaunch() {
		return "", release
	}
	s := supervision{supervisor: r.supervisor, runtime: r.supervisor.deps.Runtime}
	task, searched := s.recoverUnfinishedTaskProcess(ctx, machine, true)
	parked := machine.LaunchParkedAt(c.Generation)
	if c = machine.View().Claim; searched == nil && (!task || !c.UnfinishedLaunch() || parked) {
		return "", release
	}
	release()
	why = fmt.Sprintf("%s:%s in tree %s, whose launch at generation %d has no process found or proven absent", c.Token, c.State, c.Tree, c.Generation)
	if searched != nil {
		why += ": " + searched.Error()
	}
	return why, nil
}

func (w *workflowRuntime) taskTreeHold(ctx context.Context, issue string, c supervise.Claim) error {
	placed, err := w.bootStore.IssueTree(ctx, issue)
	if err != nil {
		return err
	}
	if placed != c.Tree {
		return fmt.Errorf("%w: %s is placed in tree %s, not in tree %s where %s would start", errTaskLaunchHeld, issue, placed, c.Tree, c.Token)
	}
	begun, err := w.bootStore.TreeCleanupBegun(ctx, w.projectID, issue)
	if err != nil {
		return err
	}
	if begun {
		return fmt.Errorf("%w: the cleanup of tree %s, where %s would start, has begun", errTaskLaunchHeld, c.Tree, c.Token)
	}
	return nil
}

func (w *workflowRuntime) followIssueTree(ctx context.Context, m *supervise.Machine, snapshot dispatch.WorkflowSnapshot, issue, tree string) (bool, error) {
	recorded, err := store.ReadIssueTree(ctx, w.bootStore.Pool(), w.dispatchProject, issue)
	if err != nil {
		return false, err
	}
	tree = cmp.Or(recorded, tree)
	c := m.View().Claim
	if c.Tree == tree {
		return true, nil
	}
	if !c.RunsNothing() {
		if w.taskIssues != nil {
			w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
		}
		return false, nil
	}
	if err := m.Retree(ctx, tree); err != nil {
		return false, err
	}
	return true, nil
}

func taskAttemptOf(snapshot dispatch.WorkflowSnapshot, id string) (dispatch.WorkflowAttempt, bool) {
	for _, attempt := range snapshot.Attempts {
		if attempt.ID == id {
			return attempt, true
		}
	}
	return dispatch.WorkflowAttempt{}, false
}

func taskAgentIdentity(key string) string {
	if key == "owner" {
		return string(claim.RoleArchitect)
	}
	return key
}

// taskSlotName names the pod slot of a task agent: its key, or a digest of a key that is no role name or that
// names a slot of the pod's own.
func taskAgentWroteCheckedWork(snapshot dispatch.WorkflowSnapshot, check dispatch.WorkflowAttempt, agent string) bool {
	contributors := make(map[string]bool)
	var collect func(string, bool)
	collect = func(id string, directlyAttested bool) {
		input, found := taskAttemptOf(snapshot, id)
		if !found || contributors[input.TaskKey] {
			return
		}
		d := input.Definition
		_, produced := taskCheckedWorkLaunch(input)
		if !directlyAttested && (input.Delivered || d.Merges != nil && *d.Merges || !produced) {
			return
		}
		contributors[input.TaskKey] = true
		for _, edge := range input.Inputs {
			collect(edge.Attempt, false)
		}
	}
	for _, input := range check.Inputs {
		if input.Attests {
			collect(input.Attempt, true)
		}
	}
	if len(contributors) == 0 {
		return false
	}
	return slices.ContainsFunc(snapshot.Attempts, func(input dispatch.WorkflowAttempt) bool {
		if !contributors[input.TaskKey] || input.Report == nil {
			return false
		}
		launch, produced := taskCheckedWorkLaunch(input)
		return produced && launch != nil && taskAgentIdentity(launch.Agent) == agent
	})
}

func taskCheckedWorkLaunch(input dispatch.WorkflowAttempt) (*dispatch.WorkflowLaunch, bool) {
	d := input.Definition
	var launch *dispatch.WorkflowLaunch
	if input.Report != nil {
		at := slices.IndexFunc(input.Launches, func(launch dispatch.WorkflowLaunch) bool {
			return launch.Number == input.Report.Launch && launch.Session == input.Report.Session
		})
		if at >= 0 {
			launch = &input.Launches[at]
		}
	} else if len(input.Launches) > 0 {
		launch = &input.Launches[len(input.Launches)-1]
	}
	if launch == nil {
		return nil, report.IsProducerTask(d.Role, cmp.Or(input.RoleType, d.Type), d.Attests)
	}
	return launch, report.IsLegacyProducerLaunch(d.Role, launch.RoleType) ||
		report.IsProducerTask(d.Role, cmp.Or(launch.RoleType, d.Type), d.Attests)
}

func taskSlotName(agent string) string {
	if !claim.IsRoleName(agent) || slices.Contains(claim.PodNames, claim.Role(agent)) {
		sum := sha256.Sum256([]byte(agent))
		return fmt.Sprintf("task-%x", sum[:12])
	}
	return agent
}

// expectPlanAgents records the slots that the issue's own team runs the open tasks of its plan in, taken or not,
// as runSelectedTask names them (store.ExpectPlanAgents). The first pod replacement of the issue then gives every
// planned task its slot, rather than one replacement for each new task agent.
func (w *workflowRuntime) expectPlanAgents(snapshot dispatch.WorkflowSnapshot) {
	if w.bootStore == nil {
		return
	}
	planned := map[string]dispatch.WorkflowTask{}
	if snapshot.Plan != nil {
		for _, task := range snapshot.Plan.Tasks {
			planned[task.ID] = task
		}
	}
	agents := map[claim.Agent]claim.Role{}
	for _, slot := range snapshot.Tasks {
		attempt, found := taskAttemptOf(snapshot, slot.Attempt)
		if definition, ok := planned[slot.ID]; !found && ok {
			// A task no team took yet: its first attempt runs the plan's definition under the slot's key.
			attempt, found = dispatch.WorkflowAttempt{TaskKey: slot.Key, Definition: definition}, true
		}
		if slot.Cancelled || slot.ClosedAt != nil || !found || attempt.Report != nil ||
			attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue {
			continue
		}
		// A task of the architect runs in the architect's own slot, which every issue pod has.
		agent := taskAgentKey(snapshot, attempt)
		if agent == string(claim.RoleArchitect) {
			continue
		}
		agents[claim.Agent(taskSlotName(agent))] = taskRuntimeRole(cmp.Or(attempt.Definition.Role, slot.Role))
	}
	w.bootStore.ExpectPlanAgents(snapshot.Issue, agents)
	w.bootStore.ExpectPlanRoles(snapshot.Issue, definedRoles(snapshot))
}

func definedRoles(snapshot dispatch.WorkflowSnapshot) []store.PlannedRole {
	if !snapshot.Open {
		return nil
	}
	var roles []store.PlannedRole
	define := func(issue string, d dispatch.WorkflowTask) {
		if d.RolePrompt != nil {
			roles = append(roles, store.PlannedRole{Issue: issue, Role: claim.Role(d.Role), Type: d.Type, Model: d.Model, Prompt: *d.RolePrompt})
		}
	}
	if snapshot.Plan != nil {
		for _, task := range snapshot.Plan.Tasks {
			define(snapshot.Issue, task)
		}
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.Current && attempt.Report == nil || slices.ContainsFunc(attempt.Launches, launchRuns) {
			define(cmp.Or(attempt.TeamIssue, snapshot.Issue), attempt.Definition)
		}
		for _, launch := range attempt.Launches {
			if launchRuns(launch) && (launch.RoleType != "" || attempt.Definition.RolePrompt == nil) {
				roles = append(roles, store.PlannedRole{Issue: cmp.Or(attempt.TeamIssue, snapshot.Issue), Role: claim.Role(attempt.Definition.Role), Type: launch.RoleType, TypeOnly: true})
			}
		}
	}
	return roles
}

func launchRuns(launch dispatch.WorkflowLaunch) bool {
	return launch.Session != "" && !launch.Retired && launch.EndedAt == nil
}

func taskAgentKey(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) string {
	if attempt.Definition.Role == string(claim.RoleArchitect) {
		return string(claim.RoleArchitect)
	}
	key := taskAgentIdentity(attempt.Definition.Agent)
	for prior := attempt.Previous; prior != ""; {
		a, found := taskAttemptOf(snapshot, prior)
		if !found || a.Definition.Agent != attempt.Definition.Agent || a.PlanID != attempt.PlanID {
			break
		}
		if len(a.Launches) != 0 && a.Launches[len(a.Launches)-1].Agent != "" {
			key = taskAgentIdentity(a.Launches[len(a.Launches)-1].Agent)
			break
		}
		prior = a.Previous
	}
	if key != "" && taskAgentWroteCheckedWork(snapshot, attempt, key) {
		key = ""
	}
	if key != "" {
		return key
	}
	sum := sha256.Sum256([]byte(attempt.TaskKey))
	return fmt.Sprintf("task-%x", sum[:12])
}

func taskWorkerName(agent, source, task string, outside bool, podSlot claim.Agent) claim.Agent {
	name := taskSlotName(agent)
	if !outside {
		return claim.Agent(name)
	}
	if podSlot != "" {
		return podSlot
	}
	sum := sha256.Sum256([]byte(source + "/" + task + "/" + name))
	return claim.Agent(fmt.Sprintf("task-%x", sum[:12]))
}

func (w *workflowRuntime) runSelectedTask(ctx context.Context, client dispatch.TaskWorkflowClient, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) (err error) {
	sup := w.outbox.supervisor
	tmuxRuntime, _ := sup.deps.Runtime.(*tmux.Runtime)
	if tmuxRuntime != nil && attempt.Definition.Workspace != nil && *attempt.Definition.Workspace == "pod" {
		return fmt.Errorf("task %s requests a pod workspace, which the tmux runtime cannot provide", slot.Key)
	}
	role := taskRuntimeRole(cmp.Or(attempt.Definition.Role, slot.Role))
	outsideTask := attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue
	start := taskStartOf(snapshot, slot, attempt, w.dispatchProject)
	afterClose := start == supervise.RetroAfterClose
	var podPlacement runtime.TaskPodPlacement
	var podSlot claim.Agent
	if outsideTask {
		podPlacement, podSlot = outsideTaskPodSlot(sup.deps.Runtime, role)
	}
	agent := taskAgentKey(snapshot, attempt)
	if attempt.Definition.Agent == "owner" && agent == string(claim.RoleArchitect) && podPlacement == nil {
		role = claim.RoleArchitect
	}
	moves := w.agentProgramRole != nil && w.agentProgramRole(role)
	issue, tree := snapshot.Issue, ""
	if outside := attempt.TeamIssue; outside != "" && outside != snapshot.Issue {
		team, err := store.ReadTaskTeam(ctx, w.bootStore.Pool(), w.dispatchProject, outside, attempt.TeamRun)
		if err != nil || !team.Admitted {
			return err
		}
		if err := w.settleOutsideTaskPredecessors(ctx, snapshot, attempt); err != nil {
			return err
		}
		issue, tree = outside, team.Tree
	} else {
		placed, err := w.bootStore.IssueTree(ctx, issue)
		if errors.Is(err, pgx.ErrNoRows) {
			w.deferTaskRead(snapshot.Issue, snapshot.Revision, "its issue has no recorded tree yet", err)
			return nil
		}
		if err != nil {
			return err
		}
		tree = placed
	}
	mayLaunch := func(ctx context.Context) (bool, error) {
		if afterClose {
			if lost, err := w.retroLostToCleanup(ctx, issue, attempt.ID); lost || err != nil {
				return false, err
			}
		}
		return w.taskLaunchAllowed(ctx, issue)
	}
	if afterClose {
		if lost, err := w.retroLostToCleanup(ctx, issue, attempt.ID); lost || err != nil {
			return err
		}
	}
	if stopped, err := w.stopTaskIssueElsewhere(ctx, snapshot, issue, tree); err != nil || stopped {
		return err
	}
	if podPlacement == nil {
		podSlot = ""
	}
	worker, err := claim.AgentToken(w.projectID, issue, taskWorkerName(agent, snapshot.Issue, slot.Key, outsideTask, podSlot))
	if err != nil {
		return err
	}
	launch, found, err := w.bootStore.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, attempt.ID)
	if err != nil {
		return err
	}
	var queued store.LegacyTaskDelivery
	if issue == snapshot.Issue {
		queued, err = w.importedQueuedTaskDelivery(ctx, snapshot.Issue, attempt.ID)
		if err != nil {
			return err
		}
	}
	if found {
		worker = launch.Claim
	} else if queued.ID != "" {
		worker = claim.Token(queued.Claim)
	}
	newAttempt := !found && queued.ID == ""
	if !outsideTask {
		free, err := w.endFormerTaskAgents(ctx, snapshot, slot.Key, worker)
		if errors.Is(err, wait.ErrWaiting) && w.taskIssues != nil {
			// As an error it would bring each notification of the issue back every second.
			w.log.Warn("a task waits for its former agent", "error", err)
			w.taskIssues.readSoon(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
			return nil
		}
		if err != nil || !free {
			return err
		}
	}
	m, unpin, exists, err := sup.MachineOf(ctx, worker)
	if err != nil {
		return err
	}
	defer func() {
		switch {
		case unpin == nil:
		case start != supervise.EndsWithIssue && errors.Is(err, runtime.ErrAwaitingPodRound):
			w.keepWaitingRetro(waitingRetro{issue: snapshot.Issue, worker: worker}, unpin)
		default:
			unpin()
		}
	}()
	if exists {
		c := m.View().Claim
		if !found && podPlacement != nil && (c.Locator != nil && c.ProcessEndedAt().IsZero() ||
			c.State == supervise.StateLaunching || c.UnfinishedLaunch() || c.Pending != nil) {
			exact, err := w.bootStore.HasTaskClaim(ctx, worker)
			if err != nil || !exact {
				return err
			}
		}
		if !found && queued.ID == "" && c.StopHolds() {
			position, err := w.bootStore.TaskTakePosition(ctx, snapshot.Issue, slot.Key, attempt.TeamRun, attempt.ID)
			if err != nil {
				return err
			}
			if err := m.LiftStopBefore(ctx, position); errors.Is(err, supervise.ErrStopHolds) {
				return nil
			} else if err != nil {
				return err
			}
			c = m.View().Claim
		}
		if !found && podPlacement != nil {
			// Keep the wait visible to the existing claim observation wake.
			launch, err = w.bootStore.ReserveTaskLaunch(ctx, claim.TaskLaunch{
				Issue: snapshot.Issue, Task: slot.Key, Attempt: attempt.ID, Launch: 1,
			}, attempt.TeamRun, worker)
			if err != nil {
				return err
			}
			found = true
		}
		if found && claimPassedLaunchSession(c, launch) {
			if launch, err = w.bootStore.FollowTaskSession(ctx, launch); err != nil {
				return err
			}
		}
		if c.UnfinishedLaunch() || found && !c.StopHolds() && taskProcessSearchOwed(c, []store.SavedTaskLaunch{launch}) {
			s := supervision{supervisor: sup, runtime: sup.deps.Runtime}
			if _, err := s.recoverUnfinishedTaskProcess(ctx, m, true); err != nil {
				if held := (unprovedEnd{}); errors.As(err, &held) {
					return errors.Join(err, w.noticeUnprovedTaskEnd(ctx, held.launch, err))
				}
				return err
			}
			w.unprovedEnds.Delete(launch.TaskLaunch)
			c = m.View().Claim
			if found {
				launch, err = w.bootStore.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
				if err != nil {
					return err
				}
			}
		}
		if launch.ProcessGeneration == c.Generation && c.Locator != nil && c.ProcessEndedAt().IsZero() {
			// The claim runs the start, so an earlier look that had no answer says nothing more.
			w.unprovedEnds.Delete(launch.TaskLaunch)
		}
		if found && launch.EndedAt == nil && launch.ProcessGeneration == c.Generation && !c.ProcessEndedAt().IsZero() {
			outside := isOutsideTaskLaunch(launch)
			if outside {
				if err := w.endOutsideTaskScope(ctx, launch, nil); err != nil {
					return err
				}
			}
			if c.EndedWork.Generation == c.Generation && c.EndedWork.Death == runtime.DeathMissingCheckout && launch.Session == "" {
				if err := w.bootStore.RecordTaskCheckoutMismatch(ctx, launch, c.Generation); err != nil {
					return err
				}
				launch.ProcessGeneration = 0
			} else if !outside {
				if err := w.bootStore.RecordTaskProcessExit(ctx, launch); err != nil {
					return err
				}
			}
			launch.EndedAt = &c.ProcessEnded.At
			if w.life != nil {
				go w.wakeTaskClaimSlot(w.life, c)
			}
		}
		if found && launch.EndedAt == nil && claimLeftLaunchProcess(c, launch) {
			observed, err := sup.deps.Runtime.Probe(ctx, *launch.ProcessLocator)
			if err != nil {
				return err
			}
			if observed.Kind == runtime.Gone || observed.Kind == runtime.NotRecordedProcess {
				if err := w.recordObservedTaskLaunchExit(ctx, launch, observed); err != nil {
					return err
				}
				launch.EndedAt = &observed.At
				if w.life != nil {
					go w.wakeTaskClaimSlot(w.life, c)
				}
				if observed.Cause.Kind == runtime.DeathMissingCheckout && launch.Session == "" {
					launch.ProcessGeneration = 0
				}
			} else if outsideTask && !supervise.IsGone(c.State) && !supervise.ClaimOver(&c) && !c.StopHolds() {
				// The task waits for the end of this start, and nothing asks for that end.
				if err := w.noticeUnprovedTaskEnd(ctx, launch, fmt.Errorf("its process is %s: %s", observed.Kind, observed.Detail)); err != nil {
					return err
				}
			}
		}
		if c.State == supervise.StateFailed && found && !outsideTask {
			resumed, err := m.ResumeImportedFailedTaskClaim(ctx, c.Generation, func(ctx context.Context) (bool, error) {
				return w.bootStore.ImportedLaunchOfAFailedClaim(ctx, launch)
			})
			if err != nil {
				return err
			}
			if resumed {
				c = m.View().Claim
			}
		}
		if supervise.IsGone(c.State) && found && (!outsideTask || launch.ProcessGeneration == c.Generation) {
			return w.noticeTaskLaunchFailure(ctx, c, launch)
		}
		if supervise.ClaimOver(&c) && !afterClose || outsideTask && supervise.IsGone(c.State) {
			return nil
		}
		if outsideTask && !c.ProcessEndedAt().IsZero() {
			if err := w.settleRetiredOutsideTaskProcess(ctx, m, c, snapshot, slot.Key); err != nil {
				return err
			}
			c = m.View().Claim
		}
		if (found || queued.ID != "") && c.StopHolds() {
			// A person or the controller stopped this worker on this attempt, or before an imported start of it:
			// the roster pass relaunches it no more until an asked retry, a reopen or a new task lifts the stop
			// (spec R36).
			return nil
		}
		if found && launch.EndedAt == nil {
			abandoned := launch
			if !outsideTask && launch.TeamRun == attempt.TeamRun && launch.Session == "" &&
				launch.ProcessGeneration == 0 && launch.ProcessLocator == nil && c.Abandoned.Session != "" &&
				c.State == supervise.StateQueued && (c.Locator == nil || !c.ProcessEndedAt().IsZero()) {
				for _, prior := range attempt.Launches {
					if prior.Session == c.Abandoned.Session && dispatchOpenTaskBinding(prior, launch) {
						abandoned.Session = prior.Session
						break
					}
				}
			}
			if taskSessionLost(c, abandoned) {
				if err := w.bootStore.EndLostTaskSession(ctx, abandoned, c.Abandoned.At); err != nil {
					return err
				}
				launch.Session, launch.EndedAt = abandoned.Session, &c.Abandoned.At
			}
		}
		if p := c.Pending; found && p != nil && p.TaskLaunch == nil {
			passed, err := w.passedImportedTaskDelivery(ctx, launch, p.ID)
			if err != nil {
				return err
			}
			if passed {
				if err := m.DropImportedTaskDelivery(ctx, p.ID); err != nil {
					return err
				}
				c = m.View().Claim
			}
		}
		if p := c.Pending; p != nil && p.TaskLaunch != nil && (!found || *p.TaskLaunch != launch.TaskLaunch || launch.EndedAt != nil) {
			if p.TaskLaunch.Issue != snapshot.Issue {
				return nil
			}
			if outsideTask {
				if p.TaskLaunchProof.TeamRun == "" || p.TaskLaunchProof.BindingID == "" {
					return nil
				}
				pendingLaunch, err := w.bootStore.ReadTaskLaunch(ctx, *p.TaskLaunch, p.TaskLaunchProof.TeamRun)
				if errors.Is(err, store.ErrTaskCustodyChanged) {
					return nil
				}
				if err != nil {
					return err
				}
				if pendingLaunch.Claim != c.Token || pendingLaunch.TaskLaunchProof != p.TaskLaunchProof ||
					pendingLaunch.EndedAt == nil && !outsideScopeEndedInSnapshot(snapshot, pendingLaunch) {
					return nil
				}
				if err := m.DropBoundTaskDelivery(ctx, pendingLaunch.TaskLaunch, pendingLaunch.TaskLaunchProof); err != nil {
					return err
				}
			} else {
				previous, recorded := taskAttemptOf(snapshot, p.TaskLaunch.Attempt)
				ended := found && *p.TaskLaunch == launch.TaskLaunch && launch.EndedAt != nil
				if !ended && recorded && !previous.Current && c.RunsNothing() && p.TaskLaunch.Task == slot.Key &&
					p.TaskLaunchProof.TeamRun != "" && p.TaskLaunchProof.TeamRun == previous.TeamRun {
					prior, err := w.bootStore.ReadTaskLaunch(ctx, *p.TaskLaunch, p.TaskLaunchProof.TeamRun)
					if err != nil && !errors.Is(err, store.ErrTaskCustodyChanged) {
						return err
					}
					ended = err == nil && prior.Claim == worker && prior.TaskLaunchProof == p.TaskLaunchProof && prior.EndedAt != nil
				}
				reported := recorded && previous.Report != nil && previous.Report.ForLaunch(snapshot.Issue, p.TaskLaunch.Attempt, p.TaskLaunch.Launch, c.Session)
				if !ended && (!reported || c.State == supervise.StateWorking) {
					return nil
				}
				// A reported task's drop waits for its turn's result, as settleTaskDelivery's does.
				drop := m.DropTaskDelivery
				if !ended {
					drop = m.DropSettledTaskDelivery
				}
				if err := drop(ctx, *p.TaskLaunch); err != nil {
					return err
				}
				if held := m.View().Claim.Pending; held != nil && held.TaskLaunch != nil && *held.TaskLaunch == *p.TaskLaunch {
					return nil
				}
			}
		}
		if !outsideTask {
			if follows, err := w.followIssueTree(ctx, m, snapshot, issue, tree); err != nil || !follows {
				return err
			}
			tree = m.View().Claim.Tree
		}
	}
	held, err := w.bootStore.TaskClaimLaunches(ctx, worker)
	if err != nil {
		return err
	}
	for _, other := range held {
		if found && other.TaskLaunch == launch.TaskLaunch {
			continue
		}
		if isOutsideTaskLaunch(other) {
			if !outsideTaskNeverStarted(other) && other.ScopeEnd == nil && !outsideScopeEndedInSnapshot(snapshot, other) {
				if other.EndedAt == nil {
					return nil
				}
				if err := w.endReleasedTaskLaunch(ctx, other); err != nil {
					return err
				}
			}
			continue
		}
		if outsideTask {
			if other.ProcessGeneration != 0 && other.EndedAt == nil {
				return nil
			}
			continue
		}
		a, recorded := taskAttemptOf(snapshot, other.Attempt)
		if recorded && a.Current && !taskReportReceipted(a, other) {
			return nil
		}
	}
	if role == claim.RoleMerger && issue == snapshot.Issue {
		if exists && m.View().State == supervise.StateWorking {
			return nil
		}
		if !found {
			failed, err := w.importedMergerFailed(ctx, snapshot.Issue, attempt.ID)
			if err != nil || failed {
				return err
			}
		}
		if err := w.taskMergerGate(ctx, snapshot.Issue); err != nil {
			return err
		}
	}
	var ended uint64
	if found && launch.EndedAt != nil {
		if isOutsideTaskLaunch(launch) && launch.ScopeEnd == nil {
			if err := w.endReleasedTaskLaunch(ctx, launch); err != nil {
				return err
			}
			proved, err := w.bootStore.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
			if err != nil {
				return err
			}
			if proved.ScopeEnd == nil {
				return fmt.Errorf("outside launch %s/%d still has no scope end", launch.Attempt, launch.Launch)
			}
		}
		endedByCommand := moves
		if !claim.IsBuiltin(role) {
			if endedByCommand, err = w.ranByCommand(ctx, launch); err != nil {
				return err
			}
		}
		if why := w.awaitsReport(launch, endedByCommand); why != "" {
			w.log.Info("an ended task launch stays open in Dispatch", "issue", launch.Issue, "task", launch.Task,
				"attempt", launch.Attempt, "launch", launch.Launch, "reason", why)
			if w.taskIssues != nil {
				w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
				// A state that the launcher told before the read was owed brought none.
				if w.awaitsReport(launch, endedByCommand) == "" {
					w.taskIssues.retryNow(snapshot.Issue)
				}
			}
			return nil
		}
		retirement, err := w.endTaskLaunch(ctx, launch)
		if err != nil {
			return w.launchRefused(ctx, client, issue, snapshot.Revision, slot, launch, err)
		}
		w.formerWaits.Delete(reportWait{launch.TaskLaunch})
		if retirement.Receipt != nil {
			w.readTaskIssueAgain(snapshot.Issue)
			return nil
		}
		ended = launch.Launch
	}
	if !found || launch.EndedAt != nil {
		number := uint64(1)
		sessionLost := found && exists && taskSessionLost(m.View().Claim, launch)
		if found {
			number = launch.Launch + 1
		} else if role == claim.RoleMerger && issue == snapshot.Issue && len(attempt.Launches) != 0 {
			last := attempt.Launches[len(attempt.Launches)-1]
			if !last.Retired {
				return nil
			}
			number = last.Number + 1
		}
		// Before the reservation: once launch 1 is saved, a later pass reads the attempt as launched and only
		// repeats the old failure.
		if exists && newAttempt {
			position, err := w.bootStore.TaskTakePosition(ctx, snapshot.Issue, slot.Key, attempt.TeamRun, attempt.ID)
			if err != nil {
				return err
			}
			if err := m.TakeNewTaskAttempt(ctx, position); err != nil {
				return err
			}
		}
		next := claim.TaskLaunch{Issue: snapshot.Issue, Task: slot.Key, Attempt: attempt.ID, Launch: number}
		var running supervise.Claim
		if sessionLost {
			running = m.View().Claim
		}
		if running.Locator != nil && running.ProcessEndedAt().IsZero() {
			if launch, err = w.bootStore.ReserveRunningTaskLaunch(ctx, next, attempt.TeamRun, worker, running.Generation); err != nil {
				return err
			}
			held = append(held, launch)
		} else if launch, err = w.bootStore.ReserveTaskLaunch(ctx, next, attempt.TeamRun, worker); err != nil {
			return err
		}
	}
	if exists && !outsideTask {
		if follows, err := w.followIssueTree(ctx, m, snapshot, issue, tree); err != nil || !follows {
			return err
		}
	}
	if !exists {
		if !outsideTask {
			recorded, err := store.ReadIssueTree(ctx, w.bootStore.Pool(), w.dispatchProject, issue)
			if err != nil {
				return err
			}
			tree = cmp.Or(recorded, tree)
		}
		c := supervise.Claim{Token: worker, Project: w.projectID, Issue: issue, Tree: tree,
			Role: role, State: supervise.StateQueued}
		if err := w.bootStore.AdmitTaskClaim(ctx, c); err != nil {
			return err
		}
		m, unpin, exists, err = sup.MachineOf(ctx, worker)
		if err != nil || !exists {
			return errors.Join(err, errors.New("the admitted task claim could not be loaded"))
		}
	}
	if c := m.View().Claim; !outsideTask {
		tree = c.Tree
	} else if c.Tree != tree && c.RunsNothing() {
		if err := m.Retree(ctx, tree); err != nil {
			return err
		}
	}
	if err := w.takeTaskReadmission(ctx, m, issue); err != nil {
		return err
	}
	settled, unmoved := w.outbox.launchSettle.confirm(worker)
	if !unmoved {
		w.deferTaskLaunch(launch, snapshot.Revision, "a move ends its worker in a tree its issue left",
			fmt.Errorf("%s in tree %s is ending", worker, m.View().Claim.Tree))
		return nil
	}
	defer settled()
	c := m.View().Claim
	processByCommand := w.agentRunOrdered(c.Token, c.Generation)
	reviewTask := taskUsesReviewRange(attempt.Definition)
	_, podRuntime := sup.deps.Runtime.(runtime.TaskPodPlacement)
	nativeInPod := podRuntime && !outsideTask
	worktrees, _ := sup.deps.Runtime.(interface{ SupportsTaskWorktrees() bool })
	podWorktrees := worktrees != nil && worktrees.SupportsTaskWorktrees()
	adoptQueued := c.Pending != nil && c.Pending.TaskLaunch == nil && c.Pending.ID == queued.ID &&
		string(c.Token) == queued.Claim && c.Issue == issue &&
		int64(c.Pending.Generation) == queued.Generation && cmp.Or(c.Pending.Entry, c.Pending.PhaseAssignmentEntry) ==
		cmp.Or(queued.Entry, queued.PhaseAssignmentEntry)
	serving := c
	if adoptQueued {
		serving.Pending = nil
	}
	binding, bindingErr := taskLaunchBinding(snapshot, attempt, slot, launch, agent)
	var served claimRole
	programRole := role
	if w.agentProgramRole != nil && !claim.IsBuiltin(role) {
		if served, err = w.servedTaskRole(ctx, sup.deps.Specs, serving, role, snapshot, attempt, issue, binding.Repository); err != nil {
			return err
		}
		programRole = served.typeServes
	}
	way := nextAgentWay(w.agentProgramRole, sup.deps.Runtime, c.Token, programRole)
	byCommand := supervise.TaskByCommand(serving, way.program != "", processByCommand)
	noDelivery := byCommand
	if noDelivery && c.Pending != nil && c.Pending.Relaunch() && c.Pending.TaskLaunch == nil {
		if err := m.DropAgentRelaunch(ctx, noDelivery); err != nil {
			return err
		}
		c = m.View().Claim
	}
	if c.State == supervise.StateWorking {
		return nil
	}
	if waitsForTheSamePod(sup.deps.Runtime, m, c) {
		if start != supervise.EndsWithIssue {
			// Only the retro's machine holds this wait, and a pass that ends with no error lets that machine go
			// (letWaitingRetrosGo), so no round would open for it.
			return fmt.Errorf("start %s: %w", worker, runtime.ErrAwaitingPodRound)
		}
		// The issue's pod refused this start for want of its slot, and only the pod's update round replaces
		// that pod, so a start now meets the same refusal. The round's end asks for this task again; the
		// bounded reoffer stays for a pod that goes without a round.
		if w.taskIssues != nil {
			w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
		}
		return nil
	}
	var recoverNotice func(supervise.Claim) bool
	var adopted string
	if adoptQueued {
		adopted = queued.ID
	}
	running := c.Locator != nil && c.ProcessEndedAt().IsZero()
	readyProcess := running && (c.State == supervise.StateReady || c.State == supervise.StateIdle)
	expected := taskSessionPlacement(snapshot, launch, attempt)
	expected.Repository = cmp.Or(expected.Repository, binding.Repository)
	var sandboxWorktree *string
	if podWorktrees && !newAttempt {
		if name := launch.SandboxWorktree; name != "" {
			sandboxWorktree = &name
		} else {
			sandboxWorktree, err = w.bootStore.FirstSandboxTaskWorktree(ctx, launch.TaskLaunch)
			if err != nil {
				return err
			}
		}
	}
	placementMatches := readyProcess && taskSessionPlacementMatches(snapshot, tree, c, held, launch, attempt, binding.Repository)
	retroCopy := retroWorktree(snapshot, attempt, issue, expected)
	if retroCopy.Name != "" {
		placementMatches = placementMatches && taskSessionOwnsLaunch(c, launch, attempt.TeamRun)
	} else if placementMatches && c.Role == claim.RoleRetro {
		placementMatches = !slices.ContainsFunc(held, func(previous store.SavedTaskLaunch) bool {
			if previous.ProcessGeneration != c.Generation {
				return false
			}
			prior, ok := taskAttemptOf(snapshot, previous.Attempt)
			return ok && (taskLaunchSpec{Definition: prior.Definition}).generatedRetro(c.Role)
		})
	}
	if placementMatches && retroCopy.Name == "" && podWorktrees && c.Locator.Sandbox != nil {
		liveWorktree := ""
		for _, previous := range held {
			if previous.ProcessGeneration == c.Generation && previous.SandboxWorktree != "" {
				liveWorktree = previous.SandboxWorktree
				break
			}
		}
		switch {
		case expected.Workspace != "worktree":
			placementMatches = liveWorktree == ""
		case sandboxWorktree != nil:
			placementMatches = liveWorktree == *sandboxWorktree
		default:
			imported, err := w.importedTaskWorktree(ctx, snapshot, attempt, issue, expected, nil)
			if err != nil {
				return err
			}
			want := taskLaunchSpec{Placement: expected, ImportedWorktree: imported}
			placementMatches = liveWorktree == want.taskWorktree(issue).Name
		}
	}
	pendingDelivery := c.Pending != nil && c.Pending.TaskLaunch != nil && *c.Pending.TaskLaunch == launch.TaskLaunch
	if tmuxRuntime != nil {
		if expected.Workspace == "pod" {
			return fmt.Errorf("task %s is bound to a pod workspace, which the tmux runtime cannot provide", slot.Key)
		}
		if readyProcess && expected.Workspace == "worktree" && (placementMatches || pendingDelivery) {
			if err := w.verifyTaskPane(ctx, tmuxRuntime, snapshot, attempt, c, expected); err != nil {
				return err
			}
		}
	}
	sessionOwed := readyProcess && launch.Session == ""
	attachRecoverySession := false
	resumesImport := launch.Session != "" && launch.ProcessGeneration == 0 && c.Session == launch.Session &&
		c.State == supervise.StateQueued && c.Locator == nil
	if c.Pending != nil && !adoptQueued && (!resumesImport || c.Pending.TaskLaunch != nil) {
		if c.Pending.TaskLaunch != nil && *c.Pending.TaskLaunch == launch.TaskLaunch {
			switch {
			case noDelivery:
				if err := m.DropBoundTaskDelivery(ctx, launch.TaskLaunch, launch.TaskLaunchProof); err != nil {
					return err
				}
				c = m.View().Claim
			case !sessionOwed && (running || launch.ProcessGeneration != 0):
				return m.Handle(ctx, supervise.ProjectReleaseCleared{Claim: c.Token})
			default:
				adopted = c.Pending.ID
			}
		} else if outsideTask || isOutsideTaskLaunch(launch) || !c.Pending.Relaunch() ||
			c.Pending.TaskLaunch != nil || launch.Launch <= 1 || launch.EndedAt != nil {
			if !noDelivery && c.Pending.TaskLaunch == nil && !c.Pending.Relaunch() &&
				(c.Locator == nil || !c.ProcessEndedAt().IsZero()) && configuredByCommand(w.agentProgramRole, c) {
				if allowed, err := mayLaunch(ctx); !allowed || err != nil {
					return err
				}
				err := m.StartTaskProcess(ctx, "", false, start, nil)
				if w.waitsForFailedPod(snapshot, err) {
					return nil
				}
				return w.deferBehindPreviousTree(launch, snapshot.Revision, err)
			}
			if noDelivery {
				m.TaskMessageBlocked("the held message is not the recovery notice of this unbound launch")
			}
			return nil
		} else if sessionOwed && c.Session != "" && taskSessionOwnsLaunch(c, launch, attempt.TeamRun) {
			attachRecoverySession = true
		} else {
			if launch.ProcessGeneration != 0 || launch.ProcessLocator != nil || launch.Session != "" ||
				launch.RecoveryNotice != "" && launch.RecoveryNotice != c.Pending.ID {
				if noDelivery {
					m.TaskMessageBlocked("the held message is not the recovery notice of this unbound launch")
				}
				return nil
			}
			ended := launch
			for {
				previous := ended.TaskLaunch
				previous.Launch--
				ended, err = w.bootStore.ReadTaskLaunch(ctx, previous, launch.TeamRun)
				if errors.Is(err, store.ErrTaskCustodyChanged) {
					return nil
				}
				if err != nil {
					return err
				}
				if ended.ProcessGeneration != 0 || ended.ProcessLocator != nil {
					break
				}
				if ended.Launch <= 1 || ended.Claim != c.Token || ended.RecoveryNotice != c.Pending.ID ||
					ended.EndedAt == nil || ended.Session != "" {
					return nil
				}
			}
			reservation := launch
			if ended.Launch+1 < launch.Launch && reservation.RecoveryNotice == "" {
				reservation.RecoveryNotice = c.Pending.ID
			}
			recoverNotice = func(current supervise.Claim) bool {
				current.Over = current.Over && !afterClose
				return (taskRecoveryNoticeMatches(current, ended, c.Pending.ID) ||
					taskRecoveryReplacementMatches(current, reservation, ended, c.Pending.ID)) &&
					current.Session == c.Session && current.SessionFile == c.SessionFile && current.Role == c.Role
			}
			if !recoverNotice(c) {
				if noDelivery {
					m.TaskMessageBlocked("the recovery notice does not match the recorded predecessor process")
				}
				return nil
			}
		}
	}
	if bindingErr != nil {
		if owed, moved, err := w.taskLaunchOwed(ctx, client, slot, launch); dispatch.Missing(err) || moved || err == nil && !owed {
			return nil
		} else if err != nil {
			return err
		}
		if allowed, err := w.taskLaunchAllowed(ctx, issue); !allowed || err != nil {
			return err
		}
		return w.noticeTaskPlacementRefused(ctx, c.Role, launch, bindingErr)
	}
	opening := openingPullForDefaultCheck(snapshot, attempt)
	plannedPull := opening == nil && taskHasPlannedPull(attempt)
	plannedCheck := plannedPull && taskChecksPull(attempt.Definition)
	renamedPull := boundTaskLaunchPull(snapshot, attempt.BoundPull)
	renamePossible := plannedPull && binding.Revision == "" &&
		(renamedPull != nil && renamedPull.Head != "" && !strings.EqualFold(binding.Repository, renamedPull.Repository) ||
			attempt.BoundPull == nil && hasRenamedPullHead(snapshot, binding))
	if binding.Revision == "" && !(renamePossible || plannedCheck && identifiedPullHead(snapshot, binding.PullRequest)) &&
		(binding.PullRequest != 0 || attempt.PreparedPlacement != nil) {
		retained := false
		if !podRuntime || podWorktrees {
			retained, err = w.revisionlessImportedPull(ctx, snapshot, attempt, issue, launch, binding)
			if err != nil {
				return err
			}
		}
		if !retained {
			if launch.ProcessGeneration != 0 && !sessionOwed {
				return nil
			}
			return w.settleRefusedLaunch(ctx, client, issue, snapshot.Revision, slot, launch,
				fmt.Errorf("the workflow names no commit of %s#%d to start at", binding.Repository, binding.PullRequest))
		}
	}
	var replaceSession string
	var reuseRoleType string
	// seen is the process of the live session the confirmation names, read before Dispatch confirms it; an end
	// that clears the claim's locator while Dispatch answers leaves the launch this process to end it by.
	var seen *runtime.Locator
	heldSession := launch.Session
	confirmedReportRoute := false
	dispatchHoldsSession := false
	for _, prior := range attempt.Launches {
		if prior.Number != launch.Launch || prior.Retired {
			continue
		}
		confirmedReportRoute = prior.Placement != nil && prior.ReportWriteRoute == report.DurableWriteRoute
		if prior.Session != "" {
			if heldSession != "" && heldSession != prior.Session {
				return nil
			}
			heldSession = prior.Session
			dispatchHoldsSession = dispatchOpenTaskBinding(prior, launch)
		}
		break
	}
	endedProcess := c.State == supervise.StateQueued && !c.ProcessEndedAt().IsZero()
	outside := issue != snapshot.Issue
	if readyProcess && outside && !taskSessionOwnsLaunch(c, launch, attempt.TeamRun) {
		return nil
	}
	if readyProcess && !placementMatches {
		if outside {
			return nil
		}
		replaceSession = "the live session is not in this task's bound workspace"
	}
	if !outside && heldSession == "" && launch.ProcessGeneration == 0 && c.Session != "" && (readyProcess || endedProcess) && replaceSession == "" {
		launchSpec, err := w.selectedTaskLaunchSpec(ctx, snapshot, attempt, issue, report.Placement{Repository: binding.Repository})
		if err != nil {
			return err
		}
		launchSpec.Way = &way
		replaceSession, reuseRoleType, err = taskSessionMismatch(ctx, sup.deps.Specs, c, role, launchSpec, m.LastAnswer().Model)
		if err != nil {
			return err
		}
	}
	d := attempt.Definition
	attests := len(d.Attests) != 0
	attestingProducerRole := attests && report.IsProducerTask(d.Role, cmp.Or(reuseRoleType, c.SessionRun.RoleType, d.Type), nil)
	restartForPull := readyProcess && !outside && replaceSession == "" && heldSession == "" && launch.ProcessGeneration == 0 &&
		(binding.PullRequest > 0 && (reviewTask || renamePossible) || binding.Revision != "" && attestingProducerRole)
	if readyProcess && replaceSession == "" && !restartForPull {
		binding.Session, seen = c.Session, c.Locator
		if !claim.IsBuiltin(role) && attempt.Definition.RolePrompt == nil {
			binding.RoleType = cmp.Or(reuseRoleType, c.SessionRun.RoleType)
		}
		if attests {
			binding.RoleType = taskBindingRoleType(d, cmp.Or(reuseRoleType, c.SessionRun.RoleType))
		}
	}
	if outsideTask && binding.Session == "" && (launch.ProcessGeneration != 0 || c.Locator != nil && c.ProcessEndedAt().IsZero()) {
		return nil
	}
	unboundConfirmedSession := !outside && dispatchHoldsSession && launch.Session == "" &&
		launch.ProcessGeneration == 0 && launch.ProcessLocator == nil && launch.PreparedPod == nil && launch.EndedAt == nil
	resumeHeldSession := !outside && c.State == supervise.StateQueued && c.Locator == nil && launch.PreparedPod == nil &&
		launch.ProcessGeneration == 0 && launch.ProcessLocator == nil && heldSession != "" &&
		(launch.Session == heldSession || unboundConfirmedSession) && c.HoldsSession(heldSession)
	if resumeHeldSession {
		binding.Session = heldSession
	}
	if heldSession != "" && binding.Session != heldSession {
		if unboundConfirmedSession && endedProcess && c.HoldsSession(heldSession) {
			if err := w.bootStore.BindTaskProcessSeen(ctx, launch, c.Generation, c.Locator); err != nil {
				return err
			}
			w.readTaskIssueAgain(snapshot.Issue)
			return nil
		}
		if unboundConfirmedSession && w.taskIssues != nil {
			w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
		}
		if launch.ProcessGeneration == 0 && c.Locator == nil && w.log != nil {
			w.log.Warn("task launch: the launch holds a session that its worker cannot resume; the launch waits",
				"issue", launch.Issue, "task", launch.Task, "attempt", launch.Attempt, "launch", launch.Launch,
				"launch_session", heldSession, "worker", c.Token, "worker_state", c.State, "worker_session", c.Session)
		}
		return nil
	}
	// An open update round replaces the pod of this live session, so a task not yet bound to it starts
	// in the new pod: the process that the replacement ends wakes this launch again.
	if binding.Session != "" && heldSession == "" && launch.ProcessGeneration == 0 && c.InOpenPodRound() {
		return nil
	}
	if (recoverNotice != nil || attachRecoverySession) && replaceSession != "" {
		return nil
	}
	awaitingProcessSession := launch.ProcessGeneration != 0 ||
		replaceSession == "" && !restartForPull && c.Locator != nil && c.ProcessEndedAt().IsZero()
	if binding.Session == "" && awaitingProcessSession && confirmedReportRoute {
		return nil
	}
	earlier, err := w.endEarlierTaskLaunches(ctx, attempt, launch, ended)
	if earlier.Receipt != nil {
		w.readTaskIssueAgain(snapshot.Issue)
		return nil
	}
	var confirmed report.Confirmation
	if err == nil {
		confirmed, err = confirmTaskLaunch(ctx, client, launch.TaskLaunch, binding)
	}
	if err != nil {
		return w.launchRefused(ctx, client, issue, snapshot.Revision, slot, launch, err)
	}
	if confirmed.Placement == nil {
		return errors.New("Dispatch returned no task launch placement")
	}
	if tmuxRuntime != nil {
		if confirmed.Placement.Workspace == "pod" {
			return fmt.Errorf("task %s was confirmed in a pod workspace, which the tmux runtime cannot provide", slot.Key)
		}
		if binding.Session != "" && confirmed.Placement.Workspace == "worktree" &&
			(expected.Workspace != "worktree" || expected.PlaceKey != confirmed.Placement.PlaceKey ||
				!strings.EqualFold(expected.Repository, confirmed.Placement.Repository)) {
			if err := w.verifyTaskPane(ctx, tmuxRuntime, snapshot, attempt, c, *confirmed.Placement); err != nil {
				return err
			}
		}
	}
	if legacyProductionTask(slot.Key) &&
		(confirmed.Placement.PullRequest <= 0 || confirmed.Placement.Repository == "" || !preparedCommit(confirmed.Placement.Revision)) {
		return store.ErrTaskCustodyChanged
	}
	renamed := attempt.PreparedPlacement == nil && confirmed.Placement.Repository != "" &&
		(opening != nil && opening.RepositoryID > 0 && opening.PullID > 0 ||
			(plannedCheck || renamePossible) && confirmed.Placement.RepositoryID > 0 && confirmed.Placement.PullID > 0)
	revisionMatches := confirmed.Placement.Revision == binding.Revision
	if binding.Revision == "" && (plannedCheck || renamePossible) {
		revisionMatches = preparedCommit(confirmed.Placement.Revision)
	}
	if binding.PullRequest > 0 && (confirmed.Placement.PullRequest != binding.PullRequest ||
		!renamed && !strings.EqualFold(confirmed.Placement.Repository, binding.Repository) || !revisionMatches) {
		return store.ErrTaskCustodyChanged
	}
	if opening != nil && !opening.MatchesIdentity(confirmed.Placement.RepositoryID, confirmed.Placement.PullID) ||
		renamePossible && attempt.BoundPull != nil && !attempt.BoundPull.MatchesIdentity(confirmed.Placement.RepositoryID, confirmed.Placement.PullID) {
		return store.ErrTaskCustodyChanged
	}
	if resumeHeldSession && launch.Session == "" {
		if err := w.bootStore.RecordTaskSession(ctx, launch, heldSession); err != nil {
			return err
		}
		launch.Session = heldSession
	}
	attachToProcess := binding.Session != "" && !resumeHeldSession
	if reviewTask && !attachToProcess && !awaitingProcessSession {
		p := confirmed.Placement
		identity := &report.ResultPullRequest{RepositoryID: p.RepositoryID, PullID: p.PullID}
		pull := taskLaunchPull(snapshot, p.Repository, p.PullRequest, identity, p.RepositoryID > 0 && p.PullID > 0)
		if pull != nil && pull.State == "closed" {
			reason := fmt.Errorf("pull request %s#%d closed without merging, so review task %s waits for it to reopen or for the plan to change",
				pull.Repository, pull.Number, slot.Key)
			w.deferTaskLaunch(launch, snapshot.Revision, "its review pull request closed", reason)
			key := fmt.Sprintf("%s/%s#%d", snapshot.Issue, strings.ToLower(pull.Repository), pull.Number)
			return w.noticeTaskLaunchOnce(ctx, snapshot.Issue, "pr-closed-unmerged", key,
				record.Notice{Kind: "pr-closed-unmerged", Role: claim.RoleArchitect, Reason: reason.Error()})
		}
	}
	switch {
	case attachToProcess || awaitingProcessSession:
		byCommand = processByCommand
	case running:
		serving.Locator = nil
		byCommand = supervise.TaskByCommand(serving, way.program != "", processByCommand)
	}
	noDelivery = byCommand
	branch, err := w.taskLaunchBranch(ctx, snapshot, attempt, launch, *confirmed.Placement)
	if err != nil {
		return err
	}
	roleType := cmp.Or(reuseRoleType, c.SessionRun.RoleType)
	if byCommand {
		roleType = string(served.def.Type)
	}
	text, err := renderTaskLaunchBrief(snapshot, attempt, launch, confirmed,
		taskTextOptions{CommentReviews: sup.deps.CommentReviews, TaskByCommand: byCommand, ServesAs: served.typeServes, RoleType: roleType, Branch: branch})
	if err != nil {
		return err
	}
	if byCommand {
		bound, err := w.bindTaskText(ctx, client, launch, binding, snapshot, confirmed, text)
		if taskCustodyRefusal(err) {
			w.custodyRefusals.note(w.log, launch.TaskLaunch, err)
			var refused *dispatch.Error
			if errors.As(err, &refused) && refused.Status == http.StatusConflict {
				return errors.Join(fmt.Errorf("bind task text for %s attempt %s launch %d: %w", launch.Issue, launch.Attempt, launch.Launch, err),
					w.custodyRefusals.refused(ctx, worker, launch, err))
			}
			return w.settleRefusedLaunch(ctx, client, issue, snapshot.Revision, slot, launch, err)
		}
		if err != nil {
			return errors.Join(err, w.custodyRefusals.refused(ctx, worker, launch, err))
		}
		if bound.Placement == nil || *bound.Placement != *confirmed.Placement {
			return store.ErrTaskCustodyChanged
		}
		confirmed = bound
		text = bound.TaskText.Text
	}
	delivery := supervise.RequestDeliver{Claim: worker, ID: launch.BindingID, Task: text, PlanTask: slot.Key,
		TaskLaunch: &launch.TaskLaunch, TaskLaunchProof: launch.TaskLaunchProof}
	if adoptQueued && noDelivery {
		if err := m.AdoptQueuedTaskDelivery(ctx, queued.ID, delivery, true); err != nil {
			return err
		}
		adopted = ""
		c = m.View().Claim
	}
	if attachToProcess {
		if issue != snapshot.Issue {
			if tracker, ok := sup.deps.Runtime.(runtime.TaskScopeTracker); ok {
				if err := tracker.TrackTaskScope(ctx, *c.Locator, c.Generation); err != nil {
					return err
				}
			}
		}
		if err := w.bootStore.BindTaskProcessSeen(ctx, launch, c.Generation, seen); err != nil {
			return err
		}
		if adopted != "" {
			// The recorded session opens the send of the kept delivery, so its text is written first.
			if err := m.AdoptQueuedTaskDelivery(ctx, adopted, delivery, false); err != nil {
				return err
			}
		}
		if err := w.bootStore.RecordTaskSession(ctx, launch, binding.Session); err != nil {
			return err
		}
		if attachRecoverySession {
			return nil
		}
		if allowed, err := mayLaunch(ctx); !allowed || err != nil {
			return err
		}
		if err := w.taskTreeHold(ctx, issue, m.View().Claim); err != nil {
			return err
		}
		if adopted != "" {
			return m.Handle(ctx, supervise.ProjectReleaseCleared{Claim: c.Token})
		}
		if noDelivery {
			return nil
		}
		if err := m.Handle(ctx, delivery); err != nil || issue != snapshot.Issue {
			return err
		}
		return w.giveEntryOfTaskLaunch(ctx, m)
	}
	if awaitingProcessSession {
		return nil
	}
	launchSpec, err := w.selectedTaskLaunchSpec(ctx, snapshot, attempt, issue, *confirmed.Placement)
	if err != nil {
		return err
	}
	launchSpec.ConfirmedReviewBase = &confirmed.ReviewBase
	launchSpec.SandboxWorktree = sandboxWorktree
	if (tmuxRuntime != nil || podWorktrees) && launchSpec.usesTaskWorktree() &&
		launchSpec.taskWorktree(issue).Revision == "" && launchSpec.ImportedWorktree == "" {
		return fmt.Errorf("task %s has no recorded worktree revision or matching imported workspace", slot.Key)
	}
	// Older daemons expect generated retros on Sandbox to have issue placement. Leave that
	// marker alone so a rollback keeps an already-bound process; the new daemon reuses it
	// only for its original launch. On tmux the marker distinguishes new and legacy panes.
	if launchSpec.RetroWorktree.Name != "" && tmuxRuntime != nil ||
		launchSpec.RetroWorktree.Name == "" && podWorktrees && launchSpec.usesTaskWorktree() {
		launch.SandboxWorktree = launchSpec.taskWorktree(issue).Name
	}
	launchSpec.ReviewComparison = confirmed.ReviewComparison
	if !byCommand {
		way.program = ""
	}
	launchSpec.Way = &way
	if replaceSession != "" || restartForPull {
		if allowed, err := mayLaunch(ctx); !allowed || err != nil {
			return err
		}
		if restartForPull {
			if err := m.StopReadyTaskProcess(ctx, c); err != nil {
				return err
			}
		} else if err := m.EndIncompatibleTaskSession(ctx, c, start, role, replaceSession); err != nil {
			return err
		}
	}
	if adopted != "" {
		if err := m.AdoptQueuedTaskDelivery(ctx, adopted, delivery, false); err != nil {
			return err
		}
	}
	binding.Repository, binding.Revision, binding.PullRequest = confirmed.Placement.Repository, confirmed.Placement.Revision, confirmed.Placement.PullRequest
	launchAllowed := func(ctx context.Context) error {
		if err := w.taskLaunchHold(ctx, issue); err != nil {
			return err
		}
		return w.taskTreeHold(ctx, issue, m.View().Claim)
	}
	confirm := func(ctx context.Context, roleType string) error {
		actual := binding
		actual.RoleType = taskBindingRoleType(d, roleType)
		current, err := confirmTaskLaunch(ctx, client, launch.TaskLaunch, actual)
		if err != nil {
			return err
		}
		if current.Placement == nil || *current.Placement != *confirmed.Placement || current.ReviewBase != confirmed.ReviewBase ||
			current.ReportWriteRoute != confirmed.ReportWriteRoute || !report.SameReviewComparison(current.ReviewComparison, confirmed.ReviewComparison) {
			return store.ErrTaskCustodyChanged
		}
		return launchAllowed(ctx)
	}
	prepare := func(ctx context.Context, generation uint64, roleType string) error {
		if err := confirm(ctx, roleType); err != nil {
			return err
		}
		return w.bootStore.BindTaskProcess(ctx, launch, generation)
	}
	if podPlacement != nil {
		slot, _ := worker.Slot()
		uid, lack, err := podPlacement.TaskPodPlacement(ctx, issue, slot, role)
		if err != nil || uid == "" || lack.Any() {
			return err
		}
		launchSpec.PodUID = uid
		launchSpec.PreparePod = func(ctx context.Context, loc runtime.Locator, roleType string) error {
			if err := confirm(ctx, roleType); err != nil {
				return err
			}
			return w.bootStore.BindTaskProcessAt(ctx, launch, loc)
		}
		prepare = nil
	} else if nativeInPod || podRuntime && (attempt.Definition.Type == "production" || reviewTask) {
		launchSpec.PreparePod = func(ctx context.Context, loc runtime.Locator, roleType string) error {
			if err := confirm(ctx, roleType); err != nil {
				return err
			}
			return w.bootStore.BindPreparedTaskPod(ctx, launch, loc)
		}
		prepare = nil
	}
	if recoverNotice != nil && launch.RecoveryNotice != c.Pending.ID {
		if err := w.bootStore.MarkTaskRecoveryNotice(ctx, launch, c.Pending.ID); err != nil {
			if errors.Is(err, store.ErrTaskCustodyChanged) {
				return nil
			}
			return err
		}
		launch.RecoveryNotice = c.Pending.ID
	}
	starting := withTaskLaunch(ctx, launchSpec)
	if recoverNotice == nil {
		err = m.StartTaskProcess(starting, launch.BindingID, nativeInPod, start, prepare)
	} else {
		if prepare != nil {
			prepare = func(ctx context.Context, generation uint64, _ string) error {
				if err := launchAllowed(ctx); err != nil {
					return err
				}
				return w.bootStore.BindTaskProcess(ctx, launch, generation)
			}
		}
		err = m.StartTaskProcessWithRecoveryNotice(starting, launch.BindingID, nativeInPod, start, recoverNotice, confirm, prepare)
	}
	if outsideTask && errors.Is(err, supervise.ErrLaunchesRanOut) {
		err = errors.Join(err, w.noticeTaskLaunchFailure(ctx, m.View().Claim, launch))
	}
	if errors.Is(err, supervise.ErrStopHolds) {
		return nil
	}
	if errors.Is(err, errOwnProcessStays) && w.taskIssues != nil {
		// As an error it would bring each notification of the issue back every second.
		w.log.Warn("a task waits for what its agent's last process left", "error", err)
		w.taskIssues.readSoon(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
		return nil
	}
	if w.waitsForFailedPod(snapshot, err) {
		return nil
	}
	if errors.Is(err, runtime.ErrProgramMissing) && w.taskIssues != nil {
		w.log.Warn("the start of a task ordered a program that the launcher of its pod is too old to run; the task starts again the old way", "error", err)
		w.taskIssues.readSoon(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
		return nil
	}
	var refusal taskLaunchRefusal
	if errors.As(err, &refusal) {
		return w.settleRefusedLaunch(ctx, client, issue, snapshot.Revision, slot, launch, err)
	}
	if onlyTaskStartWait(err) {
		round := errors.Is(err, runtime.ErrAwaitingPodRound)
		if round && start != supervise.EndsWithIssue {
			return err
		}
		retry := round || errors.Is(err, runtime.ErrReportsWait) || errors.Is(err, runtime.ErrTaskPreparation) ||
			errors.Is(err, runtime.ErrProcessStartStopped)
		if retry || errors.Is(err, runtime.ErrTaskPodHeld) {
			if (nativeInPod || retry) && w.taskIssues != nil {
				w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
			}
			return nil
		}
		if errors.Is(err, supervise.ErrTaskStartPaced) {
			// The wake pacing keeps the claim's place; at its turn the machine asks for this issue again
			// (taskStartDue), and that pass starts the process.
			return nil
		}
	}
	err = w.deferBehindPreviousTree(launch, snapshot.Revision, err)
	var mismatch runtime.MissingCheckout
	needsScopeProof := errors.Is(err, runtime.ErrPreparedCheckoutNeedsScopeProof)
	checkoutMismatch := errors.As(err, &mismatch)
	if !needsScopeProof && checkoutMismatch && launchSpec.RetroWorktree.Name != "" {
		w.deferTaskLaunch(launch, snapshot.Revision, "its retrospective checkout could not be opened at the reviewed input", err)
		return nil
	}
	if needsScopeProof || !checkoutMismatch || mismatch.CheckoutMismatchRevision() != confirmed.Placement.Revision ||
		confirmed.Placement.Revision == "" && (launchSpec.ImportedWorktree == "" || tmuxRuntime == nil && !podWorktrees) {
		return errors.Join(err, w.custodyRefusals.refused(ctx, worker, launch, err))
	}
	if launch.Session != "" {
		w.deferTaskLaunch(launch, snapshot.Revision, "its working copy lacks the commit that it starts at", err)
		return nil
	}
	if err := w.bootStore.RecordTaskCheckoutMismatch(ctx, launch, m.View().Claim.Generation); err != nil {
		return err
	}
	retirement, err := w.endTaskCheckoutMismatch(ctx, launch)
	if retirement.Receipt != nil {
		w.readTaskIssueAgain(snapshot.Issue)
	}
	return err
}

// giveEntryOfTaskLaunch records, once a task launch's delivery reaches a live worker, the latest entry of the
// worker's step on its issue as given to it, as the outbox's start of that entry records it. The launch's
// delivery names no entry. Where a re-admission took back the untaken task of the entry, the claim keeps the
// entry it served last, and the design news is never told to a claim whose given entry is behind its step's
// (record.ReadOwedHolders takes the same latest entry, record.NewsClaimTakes compares them), so a worker
// whose step runs on through its tree's re-admission would hear no news while its step runs.
func (w *workflowRuntime) giveEntryOfTaskLaunch(ctx context.Context, m *supervise.Machine) error {
	if w.records == nil {
		return nil
	}
	c := m.View().Claim
	var latest record.Run
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := w.records.EntryRuns(ctx, tx, []string{c.Issue})
		for _, run := range runs {
			if run.Claim == c.Token && run.Entry.Entry > latest.Entry.Entry {
				latest = run
			}
		}
		return err
	}); err != nil || latest.Entry.Entry == 0 {
		return err
	}
	return m.EntryGiven(ctx, latest.Role, latest.Entry.Entry)
}

// takeTaskReadmission has a task launch that reaches the worker take its issue's re-admission, a person's move
// of it or of its tree's root back to todo (spec R36), once, as the outbox's start of a re-admitted issue did
// (supervise.Machine.TakeTaskReadmission): the worker's failed-launch hour starts over and a failed worker is
// queued again. A run that was not re-admitted, or whose re-admission the worker took, starts nothing over.
func (w *workflowRuntime) takeTaskReadmission(ctx context.Context, m *supervise.Machine, issue string) error {
	readmitted, err := w.bootStore.IssueReadmission(ctx, issue)
	if err != nil || readmitted.Issue == "" {
		return err
	}
	return m.TakeTaskReadmission(ctx, readmitted)
}

func (w *workflowRuntime) taskStartDue(c supervise.Claim, passed func()) {
	if w.life != nil && c.Issue != "" {
		go w.wakeTaskClaimStart(w.life, c, passed)
	}
}

func taskRecoveryEndGeneration(c supervise.Claim, ended store.SavedTaskLaunch, notice string) uint64 {
	if ended.ProcessGeneration != 0 {
		return ended.ProcessGeneration
	}
	loc := ended.ProcessLocator
	if notice == "" || ended.RecoveryNotice != notice || ended.Session != "" || loc == nil ||
		loc.Runtime != runtime.RuntimeSandbox || loc.Claim != ended.Claim || loc.Validate() != nil ||
		c.EndedWork.Death != runtime.DeathMissingCheckout || c.EndedWork.Generation != loc.Sandbox.Generation {
		return 0
	}
	return loc.Sandbox.Generation
}

// waitsForTheSamePod says whether the claim's start waits for the update round of the issue's pod, and that pod
// is still the issue's live pod: a pod gets its slots when it is built, so a start now meets the same refusal.
// A start that only the pod's unsent reports hold back waits for no round: it replaces the pod itself, once they
// have an answer.
func waitsForTheSamePod(rt runtime.Runtime, m *supervise.Machine, c supervise.Claim) bool {
	if c.State != supervise.StateQueued || c.Locator != nil && c.ProcessEndedAt().IsZero() {
		return false
	}
	awaited, _ := m.AwaitsPod()
	pods, ok := rt.(runtime.IssuePodReader)
	if awaited == nil || !ok || m.AwaitsReports() {
		return false
	}
	live, read := pods.IssuePod(c.Issue)
	return read && live != "" && live == podOf(awaited)
}

func taskRecoveryNoticeMatches(c supervise.Claim, ended store.SavedTaskLaunch, notice string) bool {
	generation := taskRecoveryEndGeneration(c, ended, notice)
	if c.State != supervise.StateQueued || supervise.ClaimOver(&c) || c.ProjectReleased() || !c.EndKeptTask ||
		c.Pending == nil || c.Pending.ID != notice || !c.Pending.Relaunch() || c.Pending.TaskLaunch != nil ||
		c.Issue != ended.Issue || c.Token != ended.Claim || ended.EndedAt == nil || generation == 0 ||
		c.Generation != generation || c.Locator == nil || c.Locator.Claim != c.Token ||
		!reflect.DeepEqual(c.Locator, ended.ProcessLocator) {
		return false
	}
	_, inTurn := c.OpenTurn()
	death := c.ProcessEndedAt()
	// PostgreSQL stores the end receipt at microsecond precision.
	return !inTurn && !death.IsZero() && ended.EndedAt.UnixMicro() == death.UnixMicro()
}

// taskRecoveryReplacementMatches checks the claim after its launch write cleared the exact
// process end. The reservation must carry the notice marked at that end or passed through
// intervening reservations that ended without a process. A nil locator alone proves no custody.
func taskRecoveryReplacementMatches(c supervise.Claim, reservation, ended store.SavedTaskLaunch, notice string) bool {
	if notice == "" || reservation.RecoveryNotice != notice || reservation.Claim != c.Token ||
		reservation.EndedAt != nil || reservation.ProcessGeneration != 0 || reservation.ProcessLocator != nil ||
		reservation.Session != "" || reservation.Launch <= ended.Launch || reservation.Issue != ended.Issue ||
		reservation.Task != ended.Task || reservation.Attempt != ended.Attempt || reservation.TeamRun != ended.TeamRun {
		return false
	}
	generation := taskRecoveryEndGeneration(c, ended, notice)
	if c.State != supervise.StateQueued || supervise.ClaimOver(&c) || c.ProjectReleased() || !c.EndKeptTask ||
		c.Pending == nil || c.Pending.ID != notice || !c.Pending.Relaunch() || c.Pending.TaskLaunch != nil ||
		c.Issue != ended.Issue || c.Token != ended.Claim || ended.EndedAt == nil || generation == 0 ||
		ended.ProcessLocator == nil || c.Generation <= generation ||
		c.Locator != nil || c.ProcessEnded != (supervise.EndedProcess{}) {
		return false
	}
	_, inTurn := c.OpenTurn()
	return !inTurn
}

func (w *workflowRuntime) taskMergerGate(ctx context.Context, issue string) error {
	recorded, err := w.outbox.issue(ctx, issue)
	if err != nil {
		return err
	}
	return w.outbox.mergerWaitsForTheDesignGate(ctx, recorded, claim.RoleMerger)
}

// importedMergerFailed reads the import through the launch path's store, as importedQueuedTaskDelivery does.
func (w *workflowRuntime) importedMergerFailed(ctx context.Context, issue, attempt string) (bool, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.bootStore.Pool(), issue)
	if err != nil || !stage.Imported {
		return false, err
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return false, err
	}
	for _, run := range source.Runs {
		if run.Kind == "merge" && run.State == "open" && run.ID(issue) == attempt {
			c, found, err := w.bootStore.ReadClaim(ctx, claim.Token(run.Claim))
			return found && c.Issue == issue && supervise.IsGone(c.State), err
		}
	}
	return false, nil
}

func (w *workflowRuntime) verifyTaskDeliveryPlacement(ctx context.Context, client dispatch.TaskWorkflowClient,
	worker supervise.Claim, key claim.TaskLaunch,
) error {
	rt, ok := w.outbox.supervisor.deps.Runtime.(*tmux.Runtime)
	if !ok {
		return nil
	}
	snapshot, err := client.WorkflowSnapshot(ctx, key.Issue)
	if err != nil {
		return fmt.Errorf("read the task delivery's placement: %w", err)
	}
	attempt, found := taskAttemptOf(snapshot, key.Attempt)
	proof := worker.Pending.TaskLaunchProof
	if snapshot.Issue != key.Issue || !found || !attempt.Current || attempt.Report != nil ||
		attempt.TaskKey != key.Task || attempt.TeamRun != proof.TeamRun ||
		cmp.Or(attempt.TeamIssue, snapshot.Issue) != worker.Issue || len(attempt.Launches) == 0 {
		return store.ErrTaskCustodyChanged
	}
	current := attempt.Launches[len(attempt.Launches)-1]
	if current.Number != key.Launch || current.Session != worker.Session || current.Retired ||
		current.ScopeEndedAt != nil || current.Placement == nil ||
		current.BindingID != "" && current.BindingID != proof.BindingID {
		return store.ErrTaskCustodyChanged
	}
	if copy := retroWorktree(snapshot, attempt, worker.Issue, *current.Placement); copy.Name != "" {
		repo, err := ghrepo.Parse("retrospective placement repository", current.Placement.Repository)
		if err != nil {
			return err
		}
		if worker.Locator == nil {
			return store.ErrTaskCustodyChanged
		}
		placementErr := rt.VerifyTaskWorktree(ctx, *worker.Locator, repo, worker.Issue, copy.Name)
		if placementErr == nil || current.Placement.Workspace != "issue" {
			return placementErr
		}
		// A daemon upgrade does not move an already-bound pane out of the shared issue copy.
		saved, found, err := w.bootStore.LatestTaskLaunch(ctx, key.Issue, key.Task, key.Attempt)
		if err != nil {
			return errors.Join(placementErr, err)
		}
		if !found || saved.TaskLaunch != key || saved.TaskLaunchProof != proof || saved.EndedAt != nil ||
			saved.SandboxWorktree != "" || saved.Session == "" || saved.Session != worker.Session ||
			!taskSessionOwnsLaunch(worker, saved, attempt.TeamRun) {
			return placementErr
		}
		return rt.VerifyIssueWorkspace(ctx, *worker.Locator, repo, worker.Issue)
	}
	switch current.Placement.Workspace {
	case "issue":
		return nil
	case "worktree":
		return w.verifyTaskPane(ctx, rt, snapshot, attempt, worker, *current.Placement)
	default:
		return fmt.Errorf("tmux cannot deliver a task in workspace %q", current.Placement.Workspace)
	}
}

func (w *workflowRuntime) verifyTaskPane(ctx context.Context, rt *tmux.Runtime, snapshot dispatch.WorkflowSnapshot,
	attempt dispatch.WorkflowAttempt, worker supervise.Claim, placement report.Placement,
) error {
	if worker.Locator == nil {
		return store.ErrTaskCustodyChanged
	}
	repo, err := ghrepo.Parse("task placement repository", placement.Repository)
	if err != nil {
		return err
	}
	name, err := w.importedTaskWorktree(ctx, snapshot, attempt, worker.Issue, placement, nil)
	if err != nil {
		return err
	}
	launch := taskLaunchSpec{Placement: placement, ImportedWorktree: name}
	return rt.VerifyTaskWorktree(ctx, *worker.Locator, repo, worker.Issue, launch.taskWorktree(worker.Issue).Name)
}

func (w *workflowRuntime) selectedTaskLaunchSpec(ctx context.Context, snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, issue string, placement report.Placement) (taskLaunchSpec, error) {
	launch := taskLaunchSpec{Definition: taskLaunchDefinition(snapshot, attempt), Placement: placement, Snapshot: snapshot, Outside: issue != snapshot.Issue, WorkerIssue: issue}
	launch.RetroWorktree = retroWorktree(snapshot, attempt, issue, placement)
	name, err := w.importedTaskWorktree(ctx, snapshot, attempt, issue, placement, nil)
	if err != nil {
		return taskLaunchSpec{}, err
	}
	launch.ImportedWorktree = name
	if launch.Outside && w.defaultBranches != nil {
		repo, err := outsideTaskRepository(snapshot, attempt.Definition)
		if err != nil {
			return taskLaunchSpec{}, err
		}
		role := taskRuntimeRole(launch.Definition.Role)
		if launch.usesRepositoryRole(role) {
			launch.DefaultBranch, launch.RepositoryRole, err = w.readOutsideTaskRole(ctx, repo, placement.RepositoryID, role)
			return launch, err
		}
		read, err := w.defaultBranches.Named(ctx, repo)
		if err != nil {
			return taskLaunchSpec{}, err
		}
		launch.DefaultBranch = read.DefaultBranch
	}
	return launch, nil
}

func (w *workflowRuntime) importedTaskWorktree(ctx context.Context, snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt,
	issue string, placement report.Placement, retained *dispatch.WorkflowLaunch,
) (string, error) {
	branchIssue, part, valid := claim.BranchTask(placement.PlaceKey)
	if placement.Workspace != "worktree" || placement.Repository == "" || issue != snapshot.Issue ||
		!valid || branchIssue != issue || part == "" {
		return "", nil
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, w.bootStore.Pool(), issue)
	if err != nil || !stage.Imported {
		return "", err
	}
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &input); err != nil {
		return "", err
	}
	if input.ID != stage.ID || input.Plan == nil || input.Plan.ID != attempt.PlanID ||
		input.Plan.Generation != max(stage.Generation, 1) {
		return "", nil
	}
	imported := findImportAttempt(input.Attempts, attempt.ID)
	if imported == nil || imported.Task != attempt.Task || imported.TeamRun != attempt.TeamRun {
		return "", nil
	}
	launches := imported.Launches
	if retained != nil {
		if i := slices.IndexFunc(launches, func(old dispatch.TaskImportLaunch) bool { return old.Number == retained.Number }); i >= 0 {
			if launches[i].BindingID != retained.BindingID {
				return "", nil
			}
			launches = launches[i : i+1]
		}
	}
	for _, launch := range launches {
		if retained != nil && launch.Number > retained.Number {
			continue
		}
		if p := launch.Placement; launch.BindingID != "" && p != nil && p.Workspace == placement.Workspace && p.PlaceKey == placement.PlaceKey &&
			strings.EqualFold(p.Repository, placement.Repository) && p.PullRequest == placement.PullRequest && p.Revision == placement.Revision {
			return p.PlaceKey, nil
		}
	}
	return "", nil
}

func (w *workflowRuntime) revisionlessImportedPull(ctx context.Context, snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt,
	issue string, launch store.SavedTaskLaunch, binding report.Binding,
) (bool, error) {
	if issue != snapshot.Issue || attempt.PreparedPlacement != nil || binding.PullRequest <= 0 ||
		openingPullForDefaultCheck(snapshot, attempt) != nil {
		return false, nil
	}
	for _, prior := range slices.Backward(attempt.Launches) {
		if prior.Number > launch.Launch {
			continue
		}
		p := prior.Placement
		if p == nil || p.Workspace != "worktree" || p.Revision != "" || p.PullRequest != binding.PullRequest ||
			!strings.EqualFold(p.Repository, binding.Repository) {
			return false, nil
		}
		saved := launch
		if prior.Number != launch.Launch {
			previous := launch.TaskLaunch
			previous.Launch = prior.Number
			var err error
			saved, err = w.bootStore.ReadTaskLaunch(ctx, previous, launch.TeamRun)
			if errors.Is(err, store.ErrTaskCustodyChanged) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
		} else if prior.Retired {
			return false, nil
		}
		if saved.BindingID == "" {
			return false, nil
		}
		prior.BindingID = saved.BindingID
		name, err := w.importedTaskWorktree(ctx, snapshot, attempt, issue, *p, &prior)
		return name != "", err
	}
	return false, nil
}

// servedTaskRole is the role of a task that the plan or the repository defines, with the built-in role
// that it serves as. A role that nothing defines is refused later, where the start of its agent is built.
func (w *workflowRuntime) servedTaskRole(ctx context.Context, builder supervise.Specs, worker supervise.Claim, role claim.Role,
	snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, issue, repository string) (claimRole, error) {
	launch, err := w.selectedTaskLaunchSpec(ctx, snapshot, attempt, issue, report.Placement{Repository: repository})
	if err != nil {
		return claimRole{}, err
	}
	resolved, _, err := resolvedTaskRole(ctx, builder, worker, role, launch)
	if undefined := (undefinedTaskRoleError{}); errors.As(err, &undefined) {
		return claimRole{}, nil
	}
	return resolved, err
}

// resolvedTaskRole asks the builder of the starts for the role of a task. It answers false where the
// builder resolves none.
func resolvedTaskRole(ctx context.Context, builder supervise.Specs, worker supervise.Claim, role claim.Role, launch taskLaunchSpec) (claimRole, bool, error) {
	resolver, ok := builder.(interface {
		resolveTaskRole(context.Context, supervise.Claim, taskLaunchSpec, ghrepo.Repository, string) (claimRole, error)
	})
	if !ok {
		return claimRole{}, false, nil
	}
	var repo ghrepo.Repository
	branch := launch.DefaultBranch
	if source, ok := builder.(specs); ok && !claim.IsBuiltin(role) && launch.Definition.RolePrompt == nil &&
		source.repository != nil && !launch.Outside {
		read, err := source.repository(ctx, worker.Issue)
		if err != nil {
			return claimRole{}, false, err
		}
		repo, branch = read.Repo, read.DefaultBranch
	}
	if launch.Placement.Repository != "" {
		var err error
		repo, err = ghrepo.Parse("task placement repository", launch.Placement.Repository)
		if err != nil {
			return claimRole{}, false, err
		}
	}
	worker.Role = role
	resolved, err := resolver.resolveTaskRole(ctx, worker, launch, repo, branch)
	return resolved, err == nil, err
}

func taskSessionMismatch(ctx context.Context, builder supervise.Specs, worker supervise.Claim, role claim.Role, launch taskLaunchSpec, answeredModel string) (reason, roleType string, err error) {
	requestedModel := launch.Definition.Model
	var requestedBackend runtime.Backend
	resolved, ok, err := resolvedTaskRole(ctx, builder, worker, role, launch)
	if err != nil {
		return "", "", err
	}
	if ok {
		requestedModel, requestedBackend = resolved.def.Model, runtime.Backend(resolved.def.Backend)
		if len(launch.Definition.Attests) != 0 || !claim.IsBuiltin(role) && launch.Definition.RolePrompt == nil {
			roleType = string(resolved.def.Type)
		}
	}
	if roleType != "" && worker.SessionRun.RoleType != roleType && !(claim.IsBuiltin(role) && worker.SessionRun.RoleType == "") {
		return fmt.Sprintf("the task requires repository role type %q and the previous session recorded %q", roleType, worker.SessionRun.RoleType), "", nil
	}
	if now := worker.SessionRun.Backend; requestedBackend != "" && now != "" && runtime.Of(now) != runtime.Of(requestedBackend) {
		return fmt.Sprintf("the task uses backend %s and the previous session used %s", requestedBackend, now), "", nil
	}
	// An unspecified model leaves selection to the worker backend. A named model
	// needs positive evidence from the current session or its resolved launch.
	if requestedModel == "" || requestedModel == runtime.OhMyPiDefaultModel {
		return "", roleType, nil
	}
	model := cmp.Or(answeredModel, worker.SessionRun.WorkerModel)
	if model == requestedModel {
		return "", roleType, nil
	}
	if model == "" || model == runtime.OhMyPiDefaultModel {
		return fmt.Sprintf("the task requires model %s and the previous session has no matching model recorded", requestedModel), "", nil
	}
	return fmt.Sprintf("the task requires model %s and the previous session used %s", requestedModel, model), "", nil
}

func taskBindingRoleType(task dispatch.WorkflowTask, roleType string) string {
	if len(task.Attests) != 0 && report.IsProducerTask(task.Role, roleType, nil) {
		return "review"
	}
	return roleType
}

func taskLaunchBinding(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, slot dispatch.WorkflowTaskSlot, saved store.SavedTaskLaunch, agent string) (report.Binding, error) {
	b := report.Binding{TeamRun: saved.TeamRun, BindingID: saved.BindingID, ReadinessRevision: slot.ReadinessRevision, AgentKey: agent}
	opening := openingPullForDefaultCheck(snapshot, attempt)
	followRename := attempt.PreparedPlacement == nil && opening != nil && opening.RepositoryID > 0 && opening.PullID > 0
	for _, confirmed := range attempt.Launches {
		p := confirmed.Placement
		if confirmed.Number != saved.Launch || confirmed.Retired || p == nil {
			continue
		}
		b.AgentKey = cmp.Or(confirmed.Agent, agent)
		b.Repository, b.Revision, b.PullRequest = p.Repository, p.Revision, p.PullRequest
		if opening != nil {
			pull := taskLaunchPull(snapshot, opening.Repository, opening.Number, opening, followRename)
			if pull == nil || p.PullRequest != opening.Number || !followRename && !strings.EqualFold(p.Repository, opening.Repository) ||
				p.Revision != pull.Head || !opening.MatchesIdentity(p.RepositoryID, p.PullID) {
				b.Repository, b.PullRequest, b.Revision = opening.Repository, opening.Number, ""
			}
		}
		return b, nil
	}
	if legacyProductionTask(slot.Key) {
		return b, nil
	}
	b.Repository, b.PullRequest = attempt.Definition.Repository, attempt.Definition.PullRequest
	if opening != nil {
		b.Repository, b.PullRequest = opening.Repository, opening.Number
	}
	if b.Repository == "" && snapshot.Repository != nil {
		b.Repository = *snapshot.Repository
	}
	if prepared := attempt.PreparedPlacement; prepared != nil {
		pull := taskLaunchPull(snapshot, b.Repository, b.PullRequest, opening, false)
		if prepared.PullRequest <= 0 || prepared.PullRequest != b.PullRequest ||
			!strings.EqualFold(prepared.Repository, b.Repository) || !preparedCommit(prepared.Revision) ||
			opening != nil && pull == nil || pull != nil && (pull.State != "open" || pull.Head != prepared.Revision) {
			return b, nil
		}
		b.Revision = prepared.Revision
		return b, nil
	}
	if opening == nil && taskHasPlannedPull(attempt) && attempt.BoundPull != nil {
		if pull := boundTaskLaunchPull(snapshot, attempt.BoundPull); pull != nil &&
			strings.EqualFold(pull.Repository, b.Repository) && !taskChecksPull(attempt.Definition) {
			b.Revision = pull.Head
		}
		return b, nil
	}
	if pull := taskLaunchPull(snapshot, b.Repository, b.PullRequest, opening, followRename); pull != nil {
		if opening == nil && taskHasPlannedPull(attempt) && taskChecksPull(attempt.Definition) &&
			(pull.RepositoryID != 0 || pull.PullID != 0) {
			return b, nil
		}
		b.Revision = pull.Head
		if attempt.Definition.Type == "production" && !taskUsesReviewRange(attempt.Definition) {
			b.Revision = pull.Merge
		}
		return b, nil
	}
	if b.PullRequest != 0 {
		return b, nil
	}
	if len(attempt.Launches) != 0 {
		prior := attempt.Launches[len(attempt.Launches)-1]
		if p := prior.Placement; prior.Number < saved.Launch && prior.EndResult != report.CheckoutMismatch && p != nil {
			b.Repository, b.Revision, b.PullRequest = p.Repository, p.Revision, p.PullRequest
			return b, nil
		}
	}
	revision, err := attestedTaskRevision(snapshot, attempt, b.Repository)
	b.Revision = revision
	return b, err
}

func attestedTaskRevision(snapshot dispatch.WorkflowSnapshot, check dispatch.WorkflowAttempt, repository string) (string, error) {
	defaultRepository := ""
	if snapshot.Repository != nil {
		defaultRepository = *snapshot.Repository
	}
	lookup := func(id string) (report.InputRevision, bool) {
		source, found := taskAttemptOf(snapshot, id)
		if !found {
			return report.InputRevision{}, false
		}
		input := report.InputRevision{Inputs: source.Inputs, Delivered: source.Delivered}
		if source.Report == nil {
			input.Repository = report.ReportingInputRepository(nil, source.Definition.Repository, defaultRepository, nil)
			return input, false
		}
		input.Head = source.Report.Commit
		placement := taskBindingPlace(snapshot, claim.TaskLaunch{Attempt: source.ID, Launch: source.Report.Launch})
		input.Repository = report.ReportingInputRepository(placement, source.Definition.Repository, defaultRepository, source.Report.PullRequest)
		return input, true
	}
	if revision, covered := report.CoveringInputRevision(check.Inputs, repository, lookup); covered {
		return revision, nil
	}

	repositories := map[string]bool{}
	if repository != "" {
		repositories[strings.ToLower(repository)] = true
	}
	var names []string
	for _, edge := range check.Inputs {
		if !edge.Attests {
			continue
		}
		input, _ := lookup(edge.Attempt)
		if input.Delivered || input.Head == "" {
			continue
		}
		target, _ := taskAttemptOf(snapshot, edge.Attempt)
		names = append(names, cmp.Or(target.Task, target.Definition.ID, target.TaskKey, target.ID))
		if input.Repository != "" {
			repositories[strings.ToLower(input.Repository)] = true
		}
	}
	slices.Sort(names)
	task, inputs := cmp.Or(check.Task, check.Definition.ID), strings.Join(names, ", ")
	if len(repositories) > 1 {
		return "", fmt.Errorf("task %q attests inputs %s in different repositories. Give each repository its own check", task, inputs)
	}
	return "", fmt.Errorf("task %q attests inputs %s at different revisions and none contains the others. Add a task that joins them and include it in attests, or set pull_request on the check", task, inputs)
}

func (w *workflowRuntime) importedQueuedTaskDelivery(ctx context.Context, issue, attempt string) (store.LegacyTaskDelivery, error) {
	imported, stage, err := w.importedTaskAttempt(ctx, issue, attempt)
	if err != nil || imported == nil || len(imported.Launches) != 0 {
		return store.LegacyTaskDelivery{}, err
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return store.LegacyTaskDelivery{}, err
	}
	queued, err := source.QueuedTaskRuns(issue)
	return queued[attempt], err
}

func (w *workflowRuntime) importedTaskAttempt(ctx context.Context, issue, attempt string) (*dispatch.TaskImportAttempt, store.TaskWorkflowImportStage, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.bootStore.Pool(), issue)
	if err != nil || !stage.Imported {
		return nil, stage, err
	}
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &input); err != nil {
		return nil, stage, err
	}
	imported := findImportAttempt(input.Attempts, attempt)
	if imported == nil || !imported.Current {
		return nil, stage, nil
	}
	return imported, stage, nil
}

func (w *workflowRuntime) passedImportedTaskDelivery(ctx context.Context, launch store.SavedTaskLaunch, delivery string) (bool, error) {
	if isOutsideTaskLaunch(launch) {
		return false, nil
	}
	imported, stage, err := w.importedTaskAttempt(ctx, launch.Issue, launch.Attempt)
	if err != nil || imported == nil || len(imported.Launches) == 0 {
		return false, err
	}
	if slices.ContainsFunc(imported.Launches, func(l dispatch.TaskImportLaunch) bool {
		return l.Number > launch.Launch || l.Number == launch.Launch && launch.EndedAt == nil
	}) {
		return false, nil
	}
	source, err := decodeTaskImportSource(launch.Issue, stage)
	if err != nil {
		return false, err
	}
	at := slices.IndexFunc(source.Runs, func(run store.LegacyTaskRun) bool { return run.ID(launch.Issue) == launch.Attempt })
	if at < 0 {
		return false, nil
	}
	queued := source.DeliveryForRun(source.Runs[at])
	return queued != nil && queued.ID == delivery, nil
}

func claimLeftLaunchProcess(c supervise.Claim, launch store.SavedTaskLaunch) bool {
	return launch.ProcessLocator != nil && (c.Locator == nil || c.Generation != launch.ProcessGeneration)
}

func claimPassedLaunchSession(c supervise.Claim, launch store.SavedTaskLaunch) bool {
	return launch.EndedAt == nil && launch.ProcessLocator == nil && launch.Session != "" && launch.Session == c.Session &&
		launch.ProcessGeneration < c.Generation && (launch.ProcessGeneration != 0 || c.Locator != nil)
}

func taskSessionLost(c supervise.Claim, launch store.SavedTaskLaunch) bool {
	return launch.PreparedPod == nil && !isOutsideTaskLaunch(launch) && !claimLeftLaunchProcess(c, launch) &&
		launch.Session != "" && launch.Session != c.Session && launch.Session == c.Abandoned.Session &&
		(launch.EndedAt == nil || launch.EndedAt.UnixMicro() == c.Abandoned.At.UnixMicro())
}

func dispatchOpenTaskBinding(prior dispatch.WorkflowLaunch, launch store.SavedTaskLaunch) bool {
	return prior.Number == launch.Launch && prior.BindingID == launch.BindingID &&
		!prior.Retired && prior.EndedAt == nil && prior.ScopeEndedAt == nil
}

func taskSessionOwnsLaunch(c supervise.Claim, launch store.SavedTaskLaunch, team string) bool {
	return c.Locator != nil && launch.ProcessLocator != nil && launch.Claim == c.Token &&
		launch.TeamRun == team && launch.ProcessGeneration == c.Generation &&
		(launch.Session == "" || launch.Session == c.Session) &&
		launch.ProcessLocator.Claim == c.Locator.Claim && launch.ProcessLocator.Incarnation == c.Locator.Incarnation
}

func taskSessionPlacement(snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch, attempt dispatch.WorkflowAttempt) report.Placement {
	if want := taskBindingPlace(snapshot, launch.TaskLaunch); want != nil {
		return *want
	}
	workspace, key := "issue", snapshot.Issue
	if attempt.Definition.Workspace != nil {
		workspace = *attempt.Definition.Workspace
		if workspace != "issue" {
			key += "/" + attempt.TaskKey
		}
	}
	return report.Placement{Workspace: workspace, PlaceKey: key}
}

func taskSessionPlacementMatches(snapshot dispatch.WorkflowSnapshot, tree string, c supervise.Claim, held []store.SavedTaskLaunch,
	launch store.SavedTaskLaunch, attempt dispatch.WorkflowAttempt, repository string,
) bool {
	want := taskSessionPlacement(snapshot, launch, attempt)
	if c.WorkingRepository != nil && !strings.EqualFold(c.WorkingRepository.String(), repository) {
		return false
	}
	for _, previous := range held {
		if previous.ProcessGeneration != c.Generation {
			continue
		}
		live := taskBindingPlace(snapshot, previous.TaskLaunch)
		if live == nil && previous.TaskLaunch == launch.TaskLaunch {
			if slices.ContainsFunc(attempt.Launches, func(row dispatch.WorkflowLaunch) bool {
				return row.Number == launch.Launch
			}) {
				return false
			}
			return c.WorkingRepository != nil && c.WorkingRepository.StringOrEmpty() != "" &&
				c.Session != "" && previous.EndedAt == nil &&
				launch.BindingID != "" && previous.BindingID == launch.BindingID &&
				taskSessionOwnsLaunch(c, previous, attempt.TeamRun)
		}
		return live != nil && strings.EqualFold(live.Repository, repository) &&
			(live.Workspace == want.Workspace && live.PlaceKey == want.PlaceKey ||
				issueWorkspace(*live, snapshot.Issue, previous.Task) && issueWorkspace(want, snapshot.Issue, attempt.TaskKey))
	}
	return c.Issue == snapshot.Issue && (cmp.Or(c.SessionRun.Role, c.Role) == claim.RoleArchitect || issueSessionNeverPlaced(snapshot, tree, c, launch)) &&
		issueWorkspace(want, snapshot.Issue, attempt.TaskKey) &&
		(c.WorkingRepository != nil || repository == "")
}

func issueWorkspace(place report.Placement, issue, task string) bool {
	return place.Workspace == "issue" && place.PlaceKey != "" &&
		(place.PlaceKey == issue || place.PlaceKey == claim.IssueBranch(issue) || place.PlaceKey == task)
}

// issueSessionNeverPlaced answers whether a live session that no task launch holds runs where its
// claim started it: in the tree its issue is in. Once a claim other than an architect holds a task
// launch, its supervisor starts a process only for a launch (supervise.Machine.launchGated), and
// that launch stays bound to the process until the process ends. So a live process with no launch
// bound to its generation started before any task reached the claim. Dispatch must name the
// session on no launch but this one.
func issueSessionNeverPlaced(snapshot dispatch.WorkflowSnapshot, tree string, c supervise.Claim, launch store.SavedTaskLaunch) bool {
	if c.Session == "" || c.Tree != tree {
		return false
	}
	for _, attempt := range snapshot.Attempts {
		for _, row := range attempt.Launches {
			if row.Session == c.Session && (attempt.ID != launch.Attempt || row.Number != launch.Launch) {
				return false
			}
		}
	}
	return true
}

func taskBindingPlace(snapshot dispatch.WorkflowSnapshot, launch claim.TaskLaunch) *report.Placement {
	attempt, found := taskAttemptOf(snapshot, launch.Attempt)
	if !found {
		return nil
	}
	for _, binding := range attempt.Launches {
		if binding.Number == launch.Launch {
			return binding.Placement
		}
	}
	return nil
}

func taskHasPlannedPull(attempt dispatch.WorkflowAttempt) bool {
	task := attempt.Definition
	return attempt.PreparedPlacement == nil && task.PullRequest > 0 && task.Type != "production" &&
		!legacyProductionTask(attempt.TaskKey) && (task.Role == "implementer" || task.Type == "implementation" || taskChecksPull(task))
}

func taskChecksPull(task dispatch.WorkflowTask) bool {
	return task.Role == "tester" || task.Role == "reviewer" || task.Role == "acceptance" ||
		task.Type == "testing" || task.Type == "reviewing" || len(task.Attests) > 0
}

func boundTaskLaunchPull(snapshot dispatch.WorkflowSnapshot, pull *report.ResultPullRequest) *dispatch.WorkflowPull {
	if pull == nil || pull.Repository == "" || pull.RepositoryID <= 0 || pull.PullID <= 0 {
		return nil
	}
	return taskLaunchPull(snapshot, pull.Repository, pull.Number, pull, false)
}

func hasRenamedPullHead(snapshot dispatch.WorkflowSnapshot, binding report.Binding) bool {
	named := taskLaunchPull(snapshot, binding.Repository, binding.PullRequest, nil, false)
	return named != nil && named.RepositoryID > 0 && named.PullID > 0 &&
		slices.ContainsFunc(snapshot.PullRequests, func(pull dispatch.WorkflowPull) bool {
			return pull.Number == named.Number && pull.Head != "" && pull.RepositoryID == named.RepositoryID &&
				pull.PullID == named.PullID && !strings.EqualFold(pull.Repository, named.Repository)
		})
}

// identifiedPullHead reports whether Dispatch has read the head of an identified pull request with this
// number, under any repository name. Only then can Dispatch choose the revision of a planned launch.
func identifiedPullHead(snapshot dispatch.WorkflowSnapshot, number int) bool {
	return slices.ContainsFunc(snapshot.PullRequests, func(pull dispatch.WorkflowPull) bool {
		return pull.Number == number && pull.Head != "" && (pull.RepositoryID != 0 || pull.PullID != 0)
	})
}

func openingPullForDefaultCheck(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) *report.ResultPullRequest {
	definition := attempt.Definition
	plan := snapshot.Plan
	opening := snapshot.OpeningPullRequest
	if opening == nil || plan == nil || plan.Source != "default" || attempt.PlanID != plan.ID ||
		definition.Type == "production" ||
		definition.PullRequest > 0 && definition.PullRequest != opening.Number ||
		definition.Repository != "" && !strings.EqualFold(definition.Repository, opening.Repository) {
		return nil
	}
	switch {
	case definition.Role == "tester", definition.Role == "reviewer", definition.Role == "acceptance",
		definition.Type == "testing", definition.Type == "review", definition.Type == "reviewing":
	default:
		return nil
	}
	if slices.ContainsFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool {
		return report.IsProducerTask(task.Role, task.Type, task.Attests)
	}) {
		return nil
	}
	return opening
}

func taskLaunchPull(snapshot dispatch.WorkflowSnapshot, repository string, number int, opening *report.ResultPullRequest, followRename bool) *dispatch.WorkflowPull {
	if number == 0 {
		return nil
	}
	for i := range snapshot.PullRequests {
		pull := &snapshot.PullRequests[i]
		if pull.Number != number || opening != nil && !opening.MatchesIdentity(pull.RepositoryID, pull.PullID) {
			continue
		}
		if followRename || strings.EqualFold(pull.Repository, repository) {
			return pull
		}
	}
	return nil
}

func (w *workflowRuntime) releaseSelectedTask(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) error {
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return errors.New("the daemon cannot release a task in Dispatch")
	}
	team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
	if err != nil || team == "" || team != slot.TeamRun || slot.Attempt == "" {
		return err
	}
	release := ""
	if slot.ClosedAt == nil && !slot.Cancelled && !slot.ReleaseRequired {
		local, err := w.readLocalTaskIssueFacts(ctx, snapshot.Issue)
		if err != nil {
			return err
		}
		if local.stoppedBy != "" || dispatch.Parked(snapshot.Status) || !snapshot.Open {
			release = stopTaskReleaseID(snapshot.Issue, slot)
		}
	}
	return w.releaseTaskGrant(ctx, client, snapshot, slot, team, release)
}

func stopTaskReleaseID(issue string, slot dispatch.WorkflowTaskSlot) string {
	return taskReleaseID("stop", 0, issue, issue, slot)
}

func (w *workflowRuntime) reopenAfterRelease(ctx context.Context, snapshot dispatch.WorkflowSnapshot, team string, closed bool) error {
	if closed && snapshot.Open && team != "" {
		client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
		if !ok {
			return nil
		}
		fresh, err := client.WorkflowSnapshot(ctx, snapshot.Issue)
		if err != nil {
			return fmt.Errorf("read the tasks of %s after their release: %w", snapshot.Issue, err)
		}
		if fresh.Issue != snapshot.Issue {
			return fmt.Errorf("Dispatch returned the tasks of %s instead of %s", fresh.Issue, snapshot.Issue)
		}
		snapshot = fresh
	}
	return w.reopenStoppedTasks(ctx, snapshot, team)
}

func (w *workflowRuntime) reopenStoppedTasks(ctx context.Context, snapshot dispatch.WorkflowSnapshot, team string) error {
	if !snapshot.Open || team == "" {
		return nil
	}
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return nil
	}
	for _, slot := range snapshot.Tasks {
		if slot.ClosedAt == nil || slot.Cancelled || slot.ReleaseRequired || slot.Attempt == "" || slot.TeamRun != team ||
			slot.ReleaseID != stopTaskReleaseID(snapshot.Issue, slot) && !dispatchNamedRelease(slot.ReleaseID) {
			continue
		}
		stopped, err := w.closedByTheIssuesStop(ctx, snapshot, slot)
		if err != nil {
			return err
		}
		if !stopped {
			continue
		}
		waiting, err := w.closedTaskGrantWait(ctx, snapshot, slot)
		if err != nil {
			return err
		}
		if waiting != "" {
			w.logStoppedTaskKeptClosed(snapshot, slot, waiting)
			if w.taskIssues != nil {
				w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
			}
			continue
		}
		receipt, owned, err := closeOwnedTaskGrant(ctx, client, snapshot.Issue, slot, slot.ReleaseID)
		if taskCustodyRefusal(err) {
			w.logStoppedTaskKeptClosed(snapshot, slot, "Dispatch refused the repeated close: "+err.Error())
			continue
		}
		if err != nil {
			return err
		}
		if !owned {
			w.logStoppedTaskKeptClosed(snapshot, slot, "Dispatch holds release "+receipt.ReleaseID+" for the task")
			continue
		}
		if err := w.openTaskGrant(ctx, client, snapshot.Issue, team, receipt, snapshot.Open); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) logStoppedTaskKeptClosed(snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, why string) {
	if w.log != nil {
		w.log.Info("task release: the stopped task stays closed", "issue", snapshot.Issue, "task", slot.Key,
			"attempt", slot.Attempt, "release", slot.ReleaseID, "why", why)
	}
}

func dispatchNamedRelease(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.Version() == 4
}

func (w *workflowRuntime) closedByTheIssuesStop(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) (bool, error) {
	if slot.ReleaseID == stopTaskReleaseID(snapshot.Issue, slot) {
		return true, nil
	}
	key := snapshot.Issue + "/" + slot.Key + "/" + slot.ReleaseID
	if stopped, found := w.stopReleases.Load(key); found {
		return stopped.(bool), nil
	}
	why := ""
	imported, err := w.importStoppedTask(ctx, snapshot.Issue, slot)
	if err != nil {
		return false, err
	}
	if imported {
		why = "the workflow import closed the task, which stood stopped before it"
	} else if attempt, found := taskAttemptOf(snapshot, slot.Attempt); !found || attempt.StartedAt == nil {
		why = "Dispatch gives no start of the closed attempt, so no stop can be placed between its start and the close"
	} else {
		stopped, err := w.issueStoppedBetween(ctx, snapshot.Issue, *attempt.StartedAt, *slot.ClosedAt)
		if err != nil {
			return false, err
		}
		if !stopped {
			why = "the issue's Dispatch log shows no stop between the attempt's start and the close, so the task was closed for itself"
		}
	}
	if why != "" {
		w.logStoppedTaskKeptClosed(snapshot, slot, why)
	}
	w.stopReleases.Store(key, why == "")
	return why == "", nil
}

func (w *workflowRuntime) importStoppedTask(ctx context.Context, issue string, slot dispatch.WorkflowTaskSlot) (bool, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.bootStore.Pool(), issue)
	if err != nil || !stage.Imported || len(stage.Payload) == 0 {
		return false, err
	}
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &input); err != nil {
		return false, fmt.Errorf("decode the workflow import of %s: %w", issue, err)
	}
	return slices.Contains(input.Stopped, slot.ID) && slices.ContainsFunc(input.Attempts, func(a dispatch.TaskImportAttempt) bool {
		return strings.EqualFold(a.ID, slot.Attempt)
	}), nil
}

func (w *workflowRuntime) issueStoppedBetween(ctx context.Context, issue string, started, closed time.Time) (bool, error) {
	for after := int64(0); ; {
		page, err := w.dispatch.EventsPage(ctx, issue, after)
		if err != nil {
			return false, fmt.Errorf("read the event log of %s for a stop before its task closed: %w", issue, err)
		}
		for _, raw := range page.Events {
			var event struct {
				Type      string    `json:"type"`
				CreatedAt time.Time `json:"created_at"`
				Payload   struct {
					Status            string   `json:"status"`
					Changed           []string `json:"changed"`
					LegionLabelChange string   `json:"legion_label_change"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				return false, fmt.Errorf("decode an event of %s for a stop before its task closed: %w", issue, err)
			}
			if event.CreatedAt.After(closed) {
				return false, nil
			}
			stop := event.Type == intake.StopReachedEventType || event.Type == "issue.closed"
			if intake.IsIssueEvent(event.Type) {
				stop = stop || event.Payload.LegionLabelChange == "removed" ||
					slices.Contains(event.Payload.Changed, "status") && intake.TaskIssueParked(event.Payload.Status)
			}
			if stop && event.CreatedAt.After(started) {
				return true, nil
			}
		}
		if !page.More {
			return false, nil
		}
		after = page.Last
	}
}

func (w *workflowRuntime) releaseTaskGrant(ctx context.Context, client dispatch.TaskWorkflowClient, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, team, releaseID string) error {
	if slot.ClosedAt == nil {
		if slot.Cancelled {
			return nil
		}
		closed, err := client.CloseTaskRelease(ctx, snapshot.Issue, slot.Key, dispatch.TaskReleaseClose{
			TeamRun: team, Attempt: slot.Attempt, ReleaseID: releaseID,
		})
		if taskCustodyRefusal(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if closed.ClosedAt == nil {
			return fmt.Errorf("Dispatch did not close task %s of %s", slot.Key, snapshot.Issue)
		}
	}
	_, err := w.endTaskGrant(ctx, snapshot.Issue, slot.Key, team)
	return err
}

func taskReleaseID(operation string, row int64, teamIssue, issue string, slot dispatch.WorkflowTaskSlot) string {
	name := fmt.Appendf(nil, "legion-task-release/%s/%d/%s/%s/%s/%s/%s",
		operation, row, teamIssue, issue, slot.Key, slot.TeamRun, slot.Attempt)
	return uuid.NewSHA1(uuid.NameSpaceOID, name).String()
}

func outsideTeamTaskReleaseID(teamIssue, issue string, slot dispatch.WorkflowTaskSlot) string {
	// Source reconciliation can observe the same team stop before its lifecycle row runs.
	return taskReleaseID("outside-team-stop", 0, teamIssue, issue, slot)
}

func closeOwnedTaskGrant(ctx context.Context, client dispatch.TaskWorkflowClient, issue string, slot dispatch.WorkflowTaskSlot, id string) (dispatch.TaskRelease, bool, error) {
	if slot.ClosedAt != nil && slot.ReleaseID != id {
		return dispatch.TaskRelease{}, false, nil
	}
	closed, err := client.CloseTaskRelease(ctx, issue, slot.Key, dispatch.TaskReleaseClose{
		TeamRun: slot.TeamRun, Attempt: slot.Attempt, ReleaseID: id,
	})
	if err != nil {
		return dispatch.TaskRelease{}, false, err
	}
	if closed.ClosedAt == nil {
		return dispatch.TaskRelease{}, false, fmt.Errorf("Dispatch did not close task %s of %s", slot.Key, issue)
	}
	return closed, closed.ReleaseID == id, nil
}

func closeOwnedOutsideTaskGrant(ctx context.Context, client dispatch.TaskWorkflowClient, issue string, slot dispatch.WorkflowTaskSlot, id string) (dispatch.TaskRelease, bool, error) {
	closed, owned, err := closeOwnedTaskGrant(ctx, client, issue, slot, id)
	if err == nil && owned && (closed.Launches == nil || !closed.ScopeEndCensus) {
		return dispatch.TaskRelease{}, false, fmt.Errorf("outside release %s for %s task %s returned no scope-end census", id, issue, slot.Key)
	}
	return closed, owned, err
}

func (w *workflowRuntime) endTaskGrant(ctx context.Context, issue, task, team string) ([]store.SavedTaskLaunch, error) {
	local, err := w.bootStore.TaskGrantLaunches(ctx, issue, task, team)
	if err != nil {
		return nil, err
	}
	for _, launch := range local {
		if err := w.endReleasedTaskLaunch(ctx, launch); err != nil {
			return nil, err
		}
	}
	return local, nil
}

func (w *workflowRuntime) closedTaskGrantWait(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) (string, error) {
	local, err := w.bootStore.TaskGrantLaunches(ctx, snapshot.Issue, slot.Key, slot.TeamRun)
	if err != nil {
		return "", err
	}
	for _, launch := range local {
		if launch.EndedAt == nil {
			return fmt.Sprintf("launch %d of attempt %s has no observed end", launch.Launch, launch.Attempt), nil
		}
		if isOutsideTaskLaunch(launch) && launch.ScopeEnd == nil {
			return fmt.Sprintf("outside launch %d of attempt %s has no recorded scope end", launch.Launch, launch.Attempt), nil
		}
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey != slot.Key {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.Retired {
				if attempt.ID == slot.Attempt && attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue && launch.ScopeEndedAt == nil {
					return fmt.Sprintf("Dispatch holds no scope end for retired outside launch %d of attempt %s", launch.Number, attempt.ID), nil
				}
				continue
			}
			if !slices.ContainsFunc(local, func(l store.SavedTaskLaunch) bool {
				return l.TeamRun == slot.TeamRun && l.Attempt == attempt.ID && l.Launch == launch.Number && l.BindingID != "" &&
					l.EndedAt != nil && (!isOutsideTaskLaunch(l) || l.ScopeEnd != nil)
			}) {
				return fmt.Sprintf("Dispatch holds launch %d of attempt %s, which has no local end", launch.Number, attempt.ID), nil
			}
		}
	}
	return w.nativeTaskScopeWait(ctx, snapshot.Issue, local)
}

func (w *workflowRuntime) nativeTaskScopeWait(ctx context.Context, issue string, local []store.SavedTaskLaunch) (string, error) {
	if w.outbox == nil || w.outbox.supervisor == nil {
		return "", nil
	}
	reader, inPods := w.outbox.supervisor.deps.Runtime.(runtime.NativeTaskScopeEndReader)
	var native []store.SavedTaskLaunch
	for _, launch := range local {
		if isOutsideTaskLaunch(launch) {
			continue
		}
		loc := launch.ProcessLocator
		if loc == nil && launch.PreparedPod != nil {
			err := w.taskLaunchPodScopeEnded(ctx, launch)
			if errors.Is(err, wait.ErrWaiting) {
				return err.Error(), nil
			}
			if err != nil {
				return "", err
			}
		}
		if inPods && launch.ProcessGeneration != 0 && loc != nil && loc.Sandbox != nil &&
			loc.Sandbox.Container == runtime.IssuePodContainer {
			native = append(native, launch)
		}
	}
	if len(native) == 0 {
		return "", nil
	}
	scopes, err := w.bootStore.NativeIssueTaskScopes(ctx, w.projectID, issue)
	if err != nil {
		return "", err
	}
	for _, launch := range native {
		var recorded *time.Time
		for _, scope := range scopes {
			if scope.Claim == launch.Claim && scope.ProcessGeneration == launch.ProcessGeneration {
				recorded = scope.LaunchRecordedAt
			}
		}
		drained, err := reader.NativeTaskScopeEnd(ctx, *launch.ProcessLocator, launch.ProcessGeneration, recorded)
		if errors.Is(err, runtime.ErrPodGone) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !drained {
			return fmt.Sprintf("the native task scope of claim %s generation %d has not drained", launch.Claim, launch.ProcessGeneration), nil
		}
	}
	return "", nil
}

func (w *workflowRuntime) openTaskGrant(ctx context.Context, client dispatch.TaskWorkflowClient, issue, team string, closed dispatch.TaskRelease, issueOpen bool) error {
	if closed.Launches == nil {
		return fmt.Errorf("release %s returned no confirmed-launch census", closed.ReleaseID)
	}
	_, err := w.endTaskGrant(ctx, issue, closed.Task, team)
	if err != nil {
		return err
	}
	return w.openEndedTaskGrant(ctx, client, issue, team, closed, issueOpen)
}

func (w *workflowRuntime) openEndedTaskGrant(ctx context.Context, client dispatch.TaskWorkflowClient, issue, team string, closed dispatch.TaskRelease, issueOpen bool) error {
	put := func(ended dispatch.TaskLaunchEnd, written report.LaunchExecution) error {
		execution, ok := client.(dispatch.TaskLaunchExecutionClient)
		if !ok {
			return errors.New("Dispatch client cannot write task launch execution")
		}
		if err := execution.PutTaskLaunchExecution(ctx, issue, ended.Attempt, ended.Number, written); err != nil {
			return fmt.Errorf("record execution end for release %s attempt %s launch %d: %w", closed.ReleaseID, ended.Attempt, ended.Number, err)
		}
		return nil
	}
	proof := make([]dispatch.TaskLaunchEnd, 0, len(closed.Launches))
	for i, ended := range slices.Concat(closed.Launches, closed.RetiredWithoutEnd) {
		saved, err := w.bootStore.ReadTaskLaunch(ctx, claim.TaskLaunch{
			Issue: issue, Task: closed.Task, Attempt: ended.Attempt, Launch: ended.Number,
		}, team)
		if err != nil {
			return fmt.Errorf("read local process proof for release %s attempt %s launch %d: %w", closed.ReleaseID, ended.Attempt, ended.Number, err)
		}
		if saved.BindingID == "" || saved.EndedAt == nil || ended.BindingID != "" && ended.BindingID != saved.BindingID {
			return fmt.Errorf("release %s has no local process proof for attempt %s launch %d", closed.ReleaseID, ended.Attempt, ended.Number)
		}
		if isOutsideTaskLaunch(saved) {
			if saved.ScopeEnd == nil && outsideTaskNeverStarted(saved) {
				if err := w.bootStore.EndUnstartedTaskLaunch(ctx, saved); err != nil {
					return err
				}
				saved, err = w.bootStore.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
				if err != nil {
					return err
				}
			}
			if saved.ScopeEnd == nil {
				return fmt.Errorf("release %s has no recorded scope end for attempt %s launch %d", closed.ReleaseID, ended.Attempt, ended.Number)
			}
			if err := put(ended, report.LaunchExecution{TeamRun: team, BindingID: saved.BindingID, ScopeEnd: saved.ScopeEnd}); err != nil {
				return err
			}
		} else if saved.ExecutionEndedAt != nil {
			if err := put(ended, report.LaunchExecution{TeamRun: team, BindingID: saved.BindingID, EndedAt: saved.ExecutionEndedAt,
				ExecutionModel: saved.ExecutionModel}); err != nil {
				return err
			}
		}
		if i < len(closed.Launches) {
			ended.BindingID = saved.BindingID
			proof = append(proof, ended)
		}
	}
	if !issueOpen {
		return nil
	}
	opened, err := client.OpenTaskRelease(ctx, issue, closed.Task, dispatch.TaskReleaseOpen{
		TeamRun: team, ReleaseID: closed.ReleaseID, Ended: proof,
	})
	if dispatch.IssueClosed(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if opened.Task != closed.Task || opened.ReleaseID != closed.ReleaseID || opened.ClosedAt != nil {
		return fmt.Errorf("Dispatch did not acknowledge Open of release %s for %s task %s", closed.ReleaseID, issue, closed.Task)
	}
	return nil
}

func outsideScopeEndedInSnapshot(snapshot dispatch.WorkflowSnapshot, saved store.SavedTaskLaunch) bool {
	if snapshot.Issue != saved.Issue || saved.BindingID == "" {
		return false
	}
	team, ok := saved.Claim.Issue()
	prior, found := taskAttemptOf(snapshot, saved.Attempt)
	if !ok || !found || prior.Current || prior.TaskKey != saved.Task || prior.TeamIssue != team || prior.TeamRun != saved.TeamRun {
		return false
	}
	return slices.ContainsFunc(prior.Launches, func(remote dispatch.WorkflowLaunch) bool {
		return remote.Number == saved.Launch && remote.Retired && remote.BindingID == saved.BindingID &&
			remote.ScopeEndedAt != nil && (saved.Session == "" || saved.Session == remote.Session)
	})
}

func isOutsideTaskLaunch(launch store.SavedTaskLaunch) bool {
	issue, ok := launch.Claim.Issue()
	return ok && issue != launch.Issue
}

func outsideTaskNeverStarted(launch store.SavedTaskLaunch) bool {
	return launch.ProcessGeneration == 0 && launch.ProcessLocator == nil && launch.Session == ""
}

func (w *workflowRuntime) settleOutsideTaskPredecessors(ctx context.Context, snapshot dispatch.WorkflowSnapshot, current dispatch.WorkflowAttempt) error {
	previous := func(a dispatch.WorkflowAttempt) string {
		if a.CustodyPrevious != nil {
			return *a.CustodyPrevious
		}
		// An older producer does not distinguish custody from report history.
		return a.Previous
	}
	predecessors := make(map[string]dispatch.WorkflowAttempt)
	for child, id := current, previous(current); id != ""; id = previous(child) {
		prior, found := taskAttemptOf(snapshot, id)
		if !found || id == current.ID || prior.Current || predecessors[id].ID != "" {
			return fmt.Errorf("cannot identify the previous outside custody of %s task %s: attempt %s", snapshot.Issue, current.TaskKey, id)
		}
		if prior.TeamIssue != current.TeamIssue || prior.TeamRun != current.TeamRun ||
			prior.TeamProject != current.TeamProject || prior.TaskKey != current.TaskKey {
			if child.CustodyPrevious == nil && prior.TeamIssue != "" && prior.TeamRun != "" {
				break
			}
			return fmt.Errorf("outside custody of %s task %s does not match previous attempt %s", snapshot.Issue, current.TaskKey, id)
		}
		predecessors[id] = prior
		child = prior
	}
	if len(predecessors) == 0 {
		return nil
	}
	launches, err := w.bootStore.TaskLaunches(ctx, snapshot.Issue, current.TaskKey)
	if err != nil {
		return err
	}
	local := make(map[claim.TaskLaunch]store.SavedTaskLaunch, len(launches))
	for _, launch := range launches {
		if _, held := predecessors[launch.Attempt]; held {
			local[launch.TaskLaunch] = launch
		}
	}
	for _, prior := range predecessors {
		for _, remote := range prior.Launches {
			key := claim.TaskLaunch{Issue: snapshot.Issue, Task: current.TaskKey, Attempt: prior.ID, Launch: remote.Number}
			launch, found := local[key]
			if found && remote.BindingID != "" && launch.BindingID != remote.BindingID {
				return fmt.Errorf("outside replacement of %s task %s has a different binding for launch %s/%d", key.Issue, key.Task, key.Attempt, key.Launch)
			}
			if remote.ScopeEndedAt != nil && remote.BindingID != "" || found && launch.ScopeEnd != nil {
				delete(local, key)
				continue
			}
			teamIssue, scoped := launch.Claim.Issue()
			if !found || !remote.Retired || !scoped || teamIssue != prior.TeamIssue || launch.TeamRun != prior.TeamRun ||
				launch.Session != remote.Session && (launch.Session != "" || remote.BindingID == "") {
				return fmt.Errorf("outside replacement of %s task %s lacks exact retired launch %s/%d", key.Issue, key.Task, key.Attempt, key.Launch)
			}
			if outsideTaskNeverStarted(launch) && remote.Session == "" {
				err = w.bootStore.EndUnstartedTaskLaunch(ctx, launch)
			} else if launch.ProcessLocator == nil || launch.ProcessGeneration == 0 {
				return fmt.Errorf("outside replacement of %s task %s has no exact process for %s/%d", key.Issue, key.Task, key.Attempt, key.Launch)
			} else {
				err = w.endOutsideTaskScope(ctx, launch, nil)
			}
			if err != nil {
				return err
			}
			ended, err := w.bootStore.ReadTaskLaunch(ctx, key, launch.TeamRun)
			if err != nil {
				return err
			}
			if ended.BindingID != launch.BindingID || ended.ScopeEnd == nil {
				return fmt.Errorf("outside replacement of %s task %s lacks an exact scope end for %s/%d", key.Issue, key.Task, key.Attempt, key.Launch)
			}
			delete(local, key)
		}
	}
	for _, launch := range local {
		if launch.ScopeEnd == nil && !outsideTaskNeverStarted(launch) {
			return fmt.Errorf("outside replacement of %s task %s lacks a retirement record for %s/%d", snapshot.Issue, current.TaskKey, launch.Attempt, launch.Launch)
		}
	}
	return nil
}

func (w *workflowRuntime) settleRetiredOutsideTaskProcess(ctx context.Context, m *supervise.Machine, c supervise.Claim, snapshot dispatch.WorkflowSnapshot, task string) error {
	launches, err := w.bootStore.TaskProcessLaunches(ctx, c.Token, c.Generation)
	if err != nil {
		return err
	}
	for _, launch := range launches {
		if launch.Issue != snapshot.Issue || launch.Task != task || launch.Session == "" ||
			launch.ProcessLocator == nil || !reflect.DeepEqual(launch.ProcessLocator, c.Locator) {
			continue
		}
		prior, found := taskAttemptOf(snapshot, launch.Attempt)
		if !found || prior.Current || prior.TaskKey != task || prior.TeamIssue != c.Issue || prior.TeamRun != launch.TeamRun ||
			!slices.ContainsFunc(prior.Launches, func(l dispatch.WorkflowLaunch) bool {
				return l.Number == launch.Launch && l.Retired && l.Session == launch.Session
			}) {
			continue
		}
		if launch.ScopeEnd == nil && !outsideScopeEndedInSnapshot(snapshot, launch) {
			if err := w.endOutsideTaskScope(ctx, launch, nil); err != nil {
				return err
			}
		}
		if err := m.DropBoundTaskDelivery(ctx, launch.TaskLaunch, launch.TaskLaunchProof); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) endOutsideTaskScope(ctx context.Context, launch store.SavedTaskLaunch, observed *runtime.Observation) error {
	if launch.ScopeEnd != nil {
		return nil
	}
	stopper, ok := w.outbox.supervisor.deps.Runtime.(runtime.TaskScopeStopper)
	if !ok || launch.ProcessLocator == nil {
		return fmt.Errorf("release of %s task %s cannot prove its exact process scope ended", launch.Issue, launch.Task)
	}
	if err := stopper.StopTaskScope(ctx, *launch.ProcessLocator, launch.ProcessGeneration); err != nil {
		saved, readErr := w.bootStore.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
		if readErr == nil && saved.BindingID == launch.BindingID && saved.ScopeEnd != nil {
			return nil
		}
		return errors.Join(err, readErr, w.noticeUnprovedTaskEnd(ctx, launch, err))
	}
	end := runtime.Observation{Locator: *launch.ProcessLocator, Kind: runtime.Gone, At: w.clockNow()}
	if observed != nil {
		end.Cause = observed.Cause
	}
	return w.bootStore.RecordTaskScopeEnd(ctx, launch, end)
}

func (w *workflowRuntime) recordObservedTaskLaunchExit(ctx context.Context, launch store.SavedTaskLaunch, observed runtime.Observation) error {
	if isOutsideTaskLaunch(launch) {
		return w.endOutsideTaskScope(ctx, launch, &observed)
	}
	return w.bootStore.RecordObservedTaskExit(ctx, launch, observed)
}

// formerAgentNoticeAfter is how long a task waits for the end of its former agent before the architect
// hears of it.
const formerAgentNoticeAfter = 10 * time.Minute

// formerAgentRetry is how long a waiting task leaves its former agent before it asks again.
const formerAgentRetry = 5 * time.Second

// endFormerTaskAgents ends what an earlier agent of the task still runs, and says whether worker may
// have the task now. A former agent at work on another task, and the architect in its turn on this
// one, end that first, and the issue is read again. A person's word for the end of a launch is taken
// where the daemon has recorded none. A recorded exit is the end of the program alone: what the
// program left in the pod has to be gone too.
func (w *workflowRuntime) endFormerTaskAgents(ctx context.Context, snapshot dispatch.WorkflowSnapshot, task string, worker claim.Token) (free bool, err error) {
	launches, err := w.bootStore.TaskLaunches(ctx, snapshot.Issue, task)
	if err != nil {
		return false, err
	}
	for _, former := range launches {
		if former.Claim == worker || isOutsideTaskLaunch(former) || former.EndedAt != nil || taskLaunchEndSaid(snapshot, former) {
			continue
		}
		busy, spared, err := w.formerTaskAgentUse(ctx, snapshot, former)
		if err != nil {
			return false, err
		}
		if busy {
			if w.taskIssues != nil {
				w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
			}
			return false, nil
		}
		if spared {
			continue
		}
		if err := w.endReleasedTaskLaunch(ctx, former); err != nil {
			return false, w.formerAgentStays(ctx, former, former.TaskLaunch, err)
		}
	}
	// Read again: an end can have found the process of a launch that named none.
	if launches, err = w.bootStore.TaskLaunches(ctx, snapshot.Issue, task); err != nil {
		return false, err
	}
	for _, former := range launches {
		if former.Claim == worker || isOutsideTaskLaunch(former) || former.EndedAt == nil {
			continue
		}
		if err := w.taskLaunchPodScopeEnded(ctx, former); err != nil {
			return false, w.formerAgentStays(ctx, former, former.TaskLaunch, err)
		}
	}
	// The wait of worker's own start has a key of its own, which only the check before that start clears.
	for _, former := range launches {
		w.formerWaits.Delete(former.TaskLaunch)
	}
	return true, nil
}

func (w *workflowRuntime) taskLaunchPodScopeEnded(ctx context.Context, launch store.SavedTaskLaunch) error {
	loc := cmp.Or(launch.ProcessLocator, launch.PreparedPod)
	reader, inPods := w.outbox.supervisor.deps.Runtime.(runtime.NativeTaskScopeEndReader)
	if inPods && loc != nil && loc.Sandbox != nil {
		return w.formerPodScopeEnded(ctx, reader, *loc)
	}
	if launch.ProcessLocator == nil && launch.PreparedPod != nil {
		return wait.Errorf("the runtime cannot prove that the prepared pod scope of %s has ended", launch.Claim)
	}
	return nil
}

// errOwnProcessStays holds the start of a claim's process while what its last process left still runs.
var errOwnProcessStays = wait.New("what the agent's last process left still runs")

// ownStartWait keys, in formerWaits, the wait of a claim's own start for what its launch left. A pass of
// the task clears the waits of other agents for the end of that launch, which start anew when the task
// was the launch's own again, and leaves this one, or the architect would never hear of it.
type ownStartWait struct{ claim.TaskLaunch }

// checkProcessStart is the daemon's check before a claim starts a task process. The machine makes it
// under its lock, after it has written the end of the last process and before it lets that process go,
// so no end can come between the check and the start.
func (w *workflowRuntime) checkProcessStart(ctx context.Context, c supervise.Claim) error {
	if err := w.podTriesStopped(ctx, c); err != nil {
		return err
	}
	if err := w.checkArchitectProcessStart(ctx, c); err != nil {
		return err
	}
	return w.ownProcessScopeEnded(ctx, c)
}

// ownProcessScopeEnded asks for the end of what the claim's last process left, in the pod where that
// process ran. The launcher of a pod starts no process of its claim while what the last one left still
// runs there. But the next process can start in another pod: the issue's pod of today, when the
// Sandbox of the warm pod that the issue adopted is gone while its pod still ends.
func (w *workflowRuntime) ownProcessScopeEnded(ctx context.Context, c supervise.Claim) error {
	loc := c.Locator
	if loc == nil || loc.Sandbox == nil || c.ProcessEndedAt().IsZero() || w.outbox == nil || w.outbox.supervisor == nil {
		return nil
	}
	reader, inPods := w.outbox.supervisor.deps.Runtime.(runtime.NativeTaskScopeEndReader)
	if !inPods {
		return nil
	}
	launches, err := w.bootStore.TaskProcessLaunches(ctx, c.Token, c.Generation)
	if err != nil {
		return err
	}
	if err := w.formerPodScopeEnded(ctx, reader, *loc); err != nil {
		for _, launch := range launches {
			if launch.ProcessLocator != nil && launch.ProcessLocator.Incarnation == loc.Incarnation {
				err = w.formerAgentStays(ctx, launch, ownStartWait{launch.TaskLaunch}, err)
				break
			}
		}
		return fmt.Errorf("%w: %w: %w", errOwnProcessStays, supervise.ErrLaunchWaits, err)
	}
	for _, launch := range launches {
		w.formerWaits.Delete(ownStartWait{launch.TaskLaunch})
	}
	return nil
}

// formerPodScopeEnded asks for the pod that the launch itself names, which can have another name than
// the issue's pod of today. A pod that the cluster no longer knows has ended, as for every stop of the
// pod runtime: its node has confirmed the end of its containers, or is gone itself. When a person takes
// the pod off by force while its node is cut off, nobody has confirmed anything, and this cannot tell.
func (w *workflowRuntime) formerPodScopeEnded(ctx context.Context, reader runtime.NativeTaskScopeEndReader, loc runtime.Locator) error {
	// The launch itself keeps no generation when its checkout failed.
	generation := loc.Sandbox.Generation
	var recorded *time.Time
	if p := loc.PreparedOn; p != nil && !p.PreparedAt.IsZero() {
		recorded = &p.PreparedAt
	} else {
		at, err := w.bootStore.LaunchRecordedAt(ctx, loc.Claim, generation)
		if err != nil {
			return err
		}
		recorded = at
	}
	ended, err := reader.NativeTaskScopeEnd(ctx, loc, generation, recorded)
	switch {
	case errors.Is(err, runtime.ErrPodGone):
		return nil
	case err != nil:
		return err
	case !ended:
		return wait.Errorf("the pod %s/%s does not say that what the agent left has ended", loc.Sandbox.Namespace, loc.Sandbox.Name)
	}
	return nil
}

// formerAgentStays says why the task waits for the former agent. After formerAgentNoticeAfter it tells
// the architect too, once for each launch. key says which wait of formerWaits this is.
func (w *workflowRuntime) formerAgentStays(ctx context.Context, former store.SavedTaskLaunch, key any, cause error) error {
	stays := wait.Errorf("task %s of %s waits for the end of its former agent %s: %w", former.Task, former.Issue, former.Claim, cause)
	now := w.clockNow()
	first, _ := w.formerWaits.LoadOrStore(key, now)
	since := first.(time.Time)
	if now.Sub(since) < formerAgentNoticeAfter {
		return stays
	}
	var wayOut string
	if loc := former.ProcessLocator; loc != nil && loc.Sandbox != nil {
		wayOut = fmt.Sprintf(" If the task still waits, and the pod %s/%s still has the UID %s, delete that pod to go on. "+
			"A pod with another UID is a later one: leave it. The delete ends every agent in the pod. "+
			"Do not force it while the node of the pod runs, because then the work can go on unseen.", loc.Sandbox.Namespace, loc.Sandbox.Name, loc.Sandbox.PodUID)
	}
	slot, _ := former.Claim.Slot()
	if err := noticeKeeper(w.bootStore)(ctx, former.Issue, fmt.Sprintf("former-agent/%s/%d", former.Attempt, former.Launch),
		fmt.Sprintf("The task %s of %s has waited since %s for the end of its former agent %s (attempt %s, launch %d). "+
			"Legion starts nobody else on the task before that end, and goes on asking. This was so at %s.%s The last try: %s",
			former.Task, former.Issue, since.UTC().Format(time.RFC3339), slot, former.Attempt, former.Launch, now.UTC().Format(time.RFC3339), wayOut,
			storetext.FarSideError(cause.Error()))); err != nil {
		return errors.Join(stays, fmt.Errorf("save the notice about a former agent: %w", err))
	}
	return stays
}

// taskLaunchEndSaid says whether Dispatch has a person's word that nothing of the launch is left.
// That word retires the launch and records no end. A task that is removed and added again retires
// its launches too, but only with their ends recorded.
func taskLaunchEndSaid(snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) bool {
	a, _ := taskAttemptOf(snapshot, launch.Attempt)
	return slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool {
		return l.Number == launch.Launch && l.Retired && l.EndedAt == nil && l.EndResult != report.RepositoryCorrected
	})
}

// formerTaskAgentUse says whether the process of a former launch is busy with work that must end
// first, and whether it is the architect's, which serves the whole issue and is not ended for a task.
// An agent with no process is not busy, whatever tasks still wait for it.
func (w *workflowRuntime) formerTaskAgentUse(ctx context.Context, snapshot dispatch.WorkflowSnapshot, former store.SavedTaskLaunch) (busy, spared bool, err error) {
	m, unpin, exists, err := w.outbox.supervisor.MachineOf(ctx, former.Claim)
	if err != nil {
		return false, false, err
	}
	var runs, working bool
	var delivered *claim.TaskLaunch
	if exists {
		defer unpin()
		c := m.View().Claim
		runs, working = !c.RunsNothing(), c.State == supervise.StateWorking
		if c.Pending != nil {
			delivered = c.Pending.TaskLaunch
		}
		if c.Role == claim.RoleArchitect {
			return working && delivered != nil && *delivered == former.TaskLaunch, true, nil
		}
	}
	if !runs {
		return false, false, nil
	}
	// The turn of an agent that reads its tasks from Dispatch names no task. It is on the former
	// launch while that one has no report. After that it can be on any other.
	attempt, _ := taskAttemptOf(snapshot, former.Attempt)
	inTurnOn := func(other store.SavedTaskLaunch) bool {
		if delivered != nil {
			return working && *delivered == other.TaskLaunch
		}
		return working && taskReportReceipted(attempt, former)
	}
	held, err := w.bootStore.TaskClaimLaunches(ctx, former.Claim)
	if err != nil {
		return false, false, err
	}
	return slices.ContainsFunc(held, func(other store.SavedTaskLaunch) bool {
		if other.EndedAt != nil || other.Issue == snapshot.Issue && other.Task == former.Task {
			return false
		}
		a, recorded := taskAttemptOf(snapshot, other.Attempt)
		return other.Issue != snapshot.Issue || recorded && a.Current && (!taskReportReceipted(a, other) || inTurnOn(other))
	}), false, nil
}

func (w *workflowRuntime) endReleasedTaskLaunch(ctx context.Context, launch store.SavedTaskLaunch) error {
	outside := isOutsideTaskLaunch(launch)
	if outside && outsideTaskNeverStarted(launch) {
		return w.bootStore.EndUnstartedTaskLaunch(ctx, launch)
	}
	sup := w.outbox.supervisor
	if !outside && launch.ProcessLocator == nil && launch.PreparedPod != nil &&
		(launch.EndedAt != nil || launch.ProcessGeneration == 0) {
		if err := w.taskLaunchPodScopeEnded(ctx, launch); err != nil {
			return err
		}
	}
	m, unpin, exists, err := sup.MachineOf(ctx, launch.Claim)
	if err != nil {
		return err
	}
	if exists {
		defer unpin()
		if err := m.DropTaskDelivery(ctx, launch.TaskLaunch); err != nil {
			return err
		}
	}
	if launch.EndedAt != nil && !outside || outside && launch.ScopeEnd != nil {
		return nil
	}
	if launch.ProcessGeneration == 0 {
		return w.bootStore.EndUnstartedTaskLaunch(ctx, launch)
	}
	if outside {
		if launch.ProcessLocator == nil {
			if !exists || m.View().Claim.Generation != launch.ProcessGeneration {
				return fmt.Errorf("release of %s task %s has no exact process locator", launch.Issue, launch.Task)
			}
			c := m.View().Claim
			loc := c.Locator
			if loc == nil {
				reader, ok := sup.deps.Runtime.(runtime.TaskProcessFinder)
				if !ok {
					return fmt.Errorf("release of %s task %s cannot recover its exact process", launch.Issue, launch.Task)
				}
				recovered, found, err := reader.FindTaskProcess(ctx, c.Token, c.Generation)
				if err != nil || !found {
					return errors.Join(err, fmt.Errorf("release of %s task %s has no exact process evidence", launch.Issue, launch.Task))
				}
				if err := m.AdoptTaskProcess(ctx, c.Generation, recovered); err != nil {
					return err
				}
			}
			saved, err := w.bootStore.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
			if err != nil {
				return err
			}
			launch = saved
		}
		return w.endOutsideTaskScope(ctx, launch, nil)
	}
	var c supervise.Claim
	if exists {
		c = m.View().Claim
	}
	if loc := launch.ProcessLocator; loc != nil &&
		(c.Locator == nil || c.Generation != launch.ProcessGeneration || c.Locator.Incarnation != loc.Incarnation || c.Locator.Claim != loc.Claim) {
		runner := sup.deps.Runtime
		observed, err := runner.Probe(ctx, *launch.ProcessLocator)
		if err != nil {
			return err
		}
		if observed.Kind != runtime.Gone && observed.Kind != runtime.NotRecordedProcess {
			if err := runner.Stop(ctx, *launch.ProcessLocator); err != nil {
				return err
			}
			observed, err = runner.Probe(ctx, *launch.ProcessLocator)
			if err != nil {
				return err
			}
		}
		return w.bootStore.RecordObservedTaskExit(ctx, launch, observed)
	}
	if !exists {
		return fmt.Errorf("the task release cannot read claim %s for launch %d", launch.Claim, launch.Launch)
	}
	if c.UnfinishedLaunch() || supervise.IsGone(c.State) && c.Locator == nil || taskProcessSearchOwed(c, []store.SavedTaskLaunch{launch}) {
		s := supervision{supervisor: sup, runtime: sup.deps.Runtime}
		if _, err := s.recoverUnfinishedTaskProcess(ctx, m, true); err != nil {
			return err
		}
		if m.View().Claim.Locator == nil {
			return w.bootStore.EndUnstartedTaskLaunch(ctx, launch)
		}
	}
	if err := m.StopTaskProcess(ctx, launch.ProcessGeneration); err != nil {
		return err
	}
	return w.bootStore.RecordTaskProcessExit(ctx, launch)
}
