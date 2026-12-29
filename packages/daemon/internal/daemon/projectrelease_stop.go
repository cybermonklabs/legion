package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type closedProjectTask struct {
	intent      store.ProjectTaskReleaseIntent
	receipt     dispatch.TaskRelease
	first       bool
	predecessor bool
}

type closedProjectTasks struct {
	client dispatch.TaskWorkflowClient
	tasks  []closedProjectTask
}

func (r *projectReleaser) inTaskIssueOrder(ctx context.Context, issue string, act func(context.Context) error) error {
	if issue == "" || r.taskWorkflow == nil || r.taskWorkflow.taskIssues == nil {
		return act(ctx)
	}
	_, err := r.taskWorkflow.taskIssues.engine.Submit(ctx, engine.Task{
		Name: "release the issue's tasks", Keys: []engine.Key{engine.Issue(issue)}, Root: engine.NoTree(),
		Open: func(ctx context.Context) error {
			return act(pg.ForConcurrentWorker(ctx))
		},
	})
	return err
}

func (r *projectReleaser) closeIssueTasksFor(ctx context.Context, run *releaseRun, issue string, scope *projectReleaseScope) (closedProjectTasks, error) {
	var closed closedProjectTasks
	w := r.taskWorkflow
	if issue == "" || w == nil {
		return closed, nil
	}
	if scope.pod.sandbox.PodUID != "" {
		run.mu.Lock()
		preserved := run.abortWorkers[scope.pod.sandbox.PodUID]
		run.mu.Unlock()
		if preserved {
			return closed, store.ErrTaskCustodyChanged
		}
		aborted, err := w.bootStore.ProjectReleaseHasWorkerAbort(ctx, r.project, run.id, scope.pod.sandbox)
		if err != nil {
			return closed, err
		}
		if aborted {
			return closed, store.ErrTaskCustodyChanged
		}
	}
	team, err := w.bootStore.TaskTeamRun(ctx, issue)
	if err != nil {
		return closed, fmt.Errorf("read local task custody for %s: %w", issue, err)
	}
	if team == "" {
		return closed, nil
	}
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return closed, fmt.Errorf("the daemon cannot read Dispatch task custody for %s", issue)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return closed, fmt.Errorf("read Dispatch task custody for %s: %w", issue, err)
	}
	if snapshot.Issue != issue {
		return closed, fmt.Errorf("Dispatch returned task custody for %s instead of %s", snapshot.Issue, issue)
	}
	closed.client = client
	var tasks []closedProjectTask
	for _, slot := range taskSlots(snapshot) {
		if slot.TeamRun != team || slot.Attempt == "" || slot.Cancelled {
			continue
		}
		id := taskReleaseID("project", run.id, issue, issue, slot)
		if slot.ClosedAt != nil && slot.ReleaseID != id {
			continue
		}
		operation, intent, err := w.bootStore.ReadProjectTaskReleaseIntent(ctx, r.project, id)
		if err != nil {
			return closed, err
		}
		if intent.Abort != "" || slot.ClosedAt == nil && slot.ReleaseID == id {
			return closed, store.ErrTaskCustodyChanged
		}
		if operation == 0 && slot.ClosedAt == nil {
			intent, err = w.prepareProjectReleaseLaunches(ctx, snapshot, slot, id, scope)
		} else if operation != run.id || !matchesProjectTaskIntent(intent, issue, slot, id) || intent.Pod != scope.pod.sandbox {
			err = store.ErrTaskCustodyChanged
		}
		if err != nil {
			return closed, fmt.Errorf("prove custody of Dispatch task %s of %s before Close: %w", slot.Key, issue, err)
		}
		tasks = append(tasks, closedProjectTask{intent: intent, first: operation == 0})
	}
	for _, task := range tasks {
		intent := task.intent
		if !scope.current() {
			return closed, supervise.ErrProjectReleaseTargetChanged
		}
		if err := r.checkProjectReleasePod(ctx, scope.pod); err != nil {
			return closed, err
		}
		if err := w.bootStore.RecordProjectTaskReleaseIntent(ctx, r.project, run.id, intent); err != nil {
			return closed, fmt.Errorf("record exact Close intent for Dispatch task %s of %s: %w", intent.Task, issue, err)
		}
		receipt, err := closeProjectTaskExact(ctx, client, intent)
		if err != nil && ctx.Err() == nil {
			receipt, err = confirmProjectClose(ctx, client, intent, scope, err)
		}
		if err != nil {
			return closed, fmt.Errorf("close Dispatch task %s of %s: %w", intent.Task, issue, err)
		}
		task.receipt = receipt
		closed.tasks = append(closed.tasks, task)
	}
	return closed, nil
}

func matchesProjectTaskIntent(intent store.ProjectTaskReleaseIntent, issue string, slot dispatch.WorkflowTaskSlot, id string) bool {
	return intent.Issue == issue && intent.Task == slot.Key && intent.TeamRun == slot.TeamRun &&
		intent.Attempt == slot.Attempt && intent.ReleaseID == id && intent.Launches != nil
}

func closeProjectTaskExact(ctx context.Context, client dispatch.TaskWorkflowClient, intent store.ProjectTaskReleaseIntent) (dispatch.TaskRelease, error) {
	exact, ok := client.(dispatch.TaskExactCloseClient)
	if !ok {
		return dispatch.TaskRelease{}, errors.New("Dispatch does not provide exact project task Close")
	}
	expected := make([]report.TaskExactReleaseLaunch, 0, len(intent.Launches))
	for _, launch := range intent.Launches {
		expected = append(expected, report.TaskExactReleaseLaunch{
			Attempt: launch.Attempt, Number: int64(launch.Number), BindingID: launch.BindingID,
		})
	}
	receipt, err := exact.CloseTaskReleaseExact(ctx, intent.Issue, intent.Task, report.TaskExactCloseInput{
		TeamRun: intent.TeamRun, Attempt: intent.Attempt, ReleaseID: intent.ReleaseID, ExpectedLaunches: expected,
	})
	if err != nil {
		return dispatch.TaskRelease{}, err
	}
	if receipt.Task != intent.Task || receipt.ReleaseID != intent.ReleaseID || receipt.ClosedAt == nil ||
		!receipt.ScopeEndCensus || receipt.Launches == nil || len(receipt.RetiredWithoutEnd) != 0 ||
		len(receipt.Launches) != len(intent.Launches) {
		return dispatch.TaskRelease{}, store.ErrTaskCustodyChanged
	}
	remaining := make(map[dispatch.TaskLaunchEnd]bool, len(intent.Launches))
	for _, launch := range intent.Launches {
		remaining[dispatch.TaskLaunchEnd{Attempt: launch.Attempt, Number: launch.Number, BindingID: launch.BindingID}] = true
	}
	for _, launch := range receipt.Launches {
		if !remaining[launch] {
			return dispatch.TaskRelease{}, store.ErrTaskCustodyChanged
		}
		delete(remaining, launch)
	}
	return receipt, nil
}

func confirmProjectClose(ctx context.Context, client dispatch.TaskWorkflowClient, intent store.ProjectTaskReleaseIntent,
	scope *projectReleaseScope, closeErr error,
) (dispatch.TaskRelease, error) {
	after, err := client.WorkflowSnapshot(ctx, intent.Issue)
	if err != nil || after.Issue != intent.Issue {
		return dispatch.TaskRelease{}, errors.Join(closeErr, err)
	}
	for _, got := range taskSlots(after) {
		if matchesProjectTaskIntent(intent, after.Issue, got, got.ReleaseID) && got.ClosedAt != nil && scope.current() {
			return closeProjectTaskExact(ctx, client, intent)
		}
	}
	return dispatch.TaskRelease{}, closeErr
}

func (w *workflowRuntime) recoverProjectTaskLocator(ctx context.Context, launch store.SavedTaskLaunch) error {
	sup := w.outbox.supervisor
	machine, unpin, found, err := sup.MachineOf(ctx, launch.Claim)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("cannot read claim %s for launch %d", launch.Claim, launch.Launch)
	}
	defer unpin()
	held := machine.View().Claim
	if held.Generation != launch.ProcessGeneration {
		return store.ErrTaskCustodyChanged
	}
	if held.Locator != nil {
		return w.bootStore.BindTaskProcess(ctx, launch, held.Generation)
	}
	if !held.UnfinishedLaunch() && held.State != supervise.StateFailed {
		return fmt.Errorf("claim %s has no exact process evidence for launch %d", launch.Claim, launch.Launch)
	}
	s := supervision{supervisor: sup, runtime: sup.deps.Runtime}
	exact, err := s.recoverUnfinishedTaskProcess(ctx, machine)
	if err != nil {
		return err
	}
	if !exact {
		return store.ErrTaskCustodyChanged
	}
	return nil
}

func (w *workflowRuntime) isProjectTaskClose(ctx context.Context, issue string, slot dispatch.WorkflowTaskSlot) (bool, error) {
	if slot.ClosedAt == nil || slot.ReleaseID == "" {
		return false, nil
	}
	if w.recordedProjectTaskOperation(issue, slot) != 0 {
		return true, nil
	}
	id, _, err := w.bootStore.ReadProjectTaskReleaseIntent(ctx, w.projectID, slot.ReleaseID)
	return id != 0, err
}

func (w *workflowRuntime) recordedProjectTaskOperation(issue string, slot dispatch.WorkflowTaskSlot) int64 {
	if w.releaseStopped != nil {
		for _, operation := range w.releaseStopped.projectReleaseIDs {
			if taskReleaseID("project", operation, issue, issue, slot) == slot.ReleaseID {
				return operation
			}
		}
	}
	return 0
}

func (w *workflowRuntime) resumeProjectTaskReleases(ctx context.Context, client dispatch.TaskWorkflowClient, snapshot dispatch.WorkflowSnapshot) error {
	if w.releaseStopped == nil || len(w.releaseStopped.projectReleaseIDs) == 0 {
		return nil
	}
	for _, slot := range taskSlots(snapshot) {
		if slot.ReleaseID == "" || slot.Attempt == "" || slot.Cancelled {
			continue
		}
		recordedOperation := w.recordedProjectTaskOperation(snapshot.Issue, slot)
		if recordedOperation == 0 {
			continue
		}
		operation, intent, err := w.bootStore.ReadProjectTaskReleaseIntent(ctx, w.projectID, slot.ReleaseID)
		if err != nil {
			return err
		}
		if operation != 0 && (operation != recordedOperation || !matchesProjectTaskIntent(intent, snapshot.Issue, slot, slot.ReleaseID)) {
			continue
		}
		team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
		if err != nil {
			return err
		}
		if team == "" || team != slot.TeamRun {
			continue
		}
		if intent.Abort != "" {
			if intent.Abort == store.ProjectTaskAbortPending && !slot.ReleaseRequired && !taskSnapshotStops(snapshot) {
				if err := w.replayProjectTaskAbort(ctx, client, operation, intent, slot.ClosedAt != nil); err != nil {
					return err
				}
			}
			continue
		}
		if slot.ClosedAt == nil {
			continue
		}
		if operation == 0 {
			task, err := w.provePredecessorProjectClose(ctx, snapshot, slot)
			if errors.Is(err, store.ErrTaskCustodyChanged) {
				if w.log != nil {
					w.log.Warn("cannot prove all launches of the predecessor Close ended", "issue", snapshot.Issue,
						"task", slot.Key, "release", slot.ReleaseID, "error", err)
				}
				continue
			}
			if err != nil {
				return err
			}
			if err := w.openProjectTaskWithCurrentCensus(ctx, client, task); err != nil {
				return err
			}
			continue
		}
		receipt, err := closeProjectTaskExact(ctx, client, intent)
		if taskCustodyRefusal(err) {
			continue
		}
		if err != nil {
			return err
		}
		for _, launch := range intent.Launches {
			saved, err := w.readExactProjectLaunch(ctx, intent, launch)
			if err != nil {
				return err
			}
			if err := w.stopExactProjectLaunchAtBoot(ctx, intent, launch, saved); err != nil {
				return err
			}
		}
		if err := w.openProjectTask(ctx, client, closedProjectTask{intent: intent, receipt: receipt}); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) provePredecessorProjectClose(ctx context.Context, snapshot dispatch.WorkflowSnapshot,
	slot dispatch.WorkflowTaskSlot,
) (closedProjectTask, error) {
	var task closedProjectTask
	if snapshot.Project != w.dispatchProject || !claim.KeyOfProject(snapshot.Project, snapshot.Issue) {
		return task, store.ErrTaskCustodyChanged
	}
	local, err := w.bootStore.TaskLaunches(ctx, snapshot.Issue, slot.Key)
	if err != nil {
		return task, err
	}
	ended := make(map[claim.TaskLaunch]store.SavedTaskLaunch)
	for _, launch := range local {
		if launch.TeamRun != slot.TeamRun {
			continue
		}
		teamIssue, ok := launch.Claim.Issue()
		if !ok || teamIssue != snapshot.Issue || launch.BindingID == "" || launch.EndedAt == nil {
			return task, fmt.Errorf("local attempt %s launch %d has no exact durable end: %w",
				launch.Attempt, launch.Launch, store.ErrTaskCustodyChanged)
		}
		ended[launch.TaskLaunch] = launch
	}
	owner, found := taskAttemptOf(snapshot, slot.Attempt)
	if !found || owner.TaskKey != slot.Key || !projectReleaseAttemptHeldBy(snapshot, slot.TeamRun, owner) {
		return task, store.ErrTaskCustodyChanged
	}
	task.intent = store.ProjectTaskReleaseIntent{Issue: snapshot.Issue, Task: slot.Key, TeamRun: slot.TeamRun,
		Attempt: slot.Attempt, ReleaseID: slot.ReleaseID, Launches: []store.ProjectTaskReleaseLaunch{}}
	task.predecessor = true
	task.receipt = dispatch.TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt,
		Launches: []dispatch.TaskLaunchEnd{}}
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey != slot.Key {
			continue
		}
		for _, launch := range attempt.Launches {
			key := claim.TaskLaunch{Issue: snapshot.Issue, Task: slot.Key, Attempt: attempt.ID, Launch: launch.Number}
			local, ok := ended[key]
			if !projectReleaseAttemptHeldBy(snapshot, slot.TeamRun, attempt) || !ok ||
				!samePredecessorLaunchBinding(local, launch) {
				return task, fmt.Errorf("retained attempt %s launch %d has no matching durable end: %w",
					attempt.ID, launch.Number, store.ErrTaskCustodyChanged)
			}
			if loc := local.ProcessLocator; loc != nil && loc.Sandbox != nil {
				owner, found, err := w.bootStore.ReadClaim(ctx, local.Claim)
				if err != nil {
					return task, err
				}
				if found && (owner.Project != w.projectID || owner.Issue != snapshot.Issue) {
					return task, store.ErrTaskCustodyChanged
				}
				reading := projectReleaseProcessContext(ctx, runtime.ProjectSandbox{}, snapshot.Issue, owner.Tree, loc)
				if _, err := w.probeProjectSandboxExit(reading, *loc); err != nil {
					return task, err
				}
			}
			task.intent.Launches = append(task.intent.Launches, store.ProjectTaskReleaseLaunch{
				Attempt: local.Attempt, Number: local.Launch, BindingID: local.BindingID, Session: local.Session,
			})
			task.receipt.Launches = append(task.receipt.Launches, dispatch.TaskLaunchEnd{
				Attempt: local.Attempt, Number: local.Launch, BindingID: local.BindingID,
			})
			delete(ended, key)
		}
	}
	if len(task.receipt.Launches) == 0 || len(ended) != 0 {
		return task, fmt.Errorf("retained launch history does not match the predecessor Close: %w", store.ErrTaskCustodyChanged)
	}
	return task, nil
}

func projectReleaseAttemptHeldBy(snapshot dispatch.WorkflowSnapshot, team string, attempt dispatch.WorkflowAttempt) bool {
	return attempt.TeamRun == team && (attempt.TeamIssue == "" || attempt.TeamIssue == snapshot.Issue) &&
		(attempt.TeamProject == "" || attempt.TeamProject == snapshot.Project)
}

func samePredecessorLaunchBinding(local store.SavedTaskLaunch, remote dispatch.WorkflowLaunch) bool {
	if remote.BindingID != "" {
		return remote.BindingID == local.BindingID && (remote.Session == "" || remote.Session == local.Session)
	}
	return remote.Session != "" && remote.Session == local.Session
}

var errProjectReleaseActivityChanged = errors.New("the issue's quiet claim basis changed before project release")
var errProjectReleaseAdmissionBusy = errors.New("the issue's claims could not be reserved for project release")

type projectReleaseScope struct {
	pod      *releasePod
	machines map[claim.Token]*supervise.Machine
	targets  map[claim.Token]supervise.ProjectReleaseTarget
}

func projectReleaseTarget(selected store.ProjectReleaseClaim, c supervise.Claim, pod *releasePod) (supervise.ProjectReleaseTarget, bool) {
	target := supervise.ProjectReleaseTarget{Claim: selected.Token, Issue: selected.Issue, Tree: selected.Tree,
		Generation: selected.Generation, Session: selected.Session, Locator: selected.Locator}
	if target.Locator == nil {
		target.Locator = c.Locator
	}
	if loc := target.Locator; loc != nil && loc.Sandbox != nil {
		if pod.sandbox.Name != "" && (pod.sandbox.PodUID == "" || loc.Sandbox.PodUID != pod.sandbox.PodUID || loc.Sandbox.Name != pod.sandbox.Name) ||
			pod.sandbox.Name == "" && selected.Locator == nil {
			return target, false
		}
	}
	return target, target.Matches(c)
}

func (s *projectReleaseScope) current() bool {
	for token, target := range s.targets {
		if !target.Matches(s.machines[token].View().Claim) {
			return false
		}
	}
	return true
}

func (r *projectReleaser) checkProjectReleasePod(ctx context.Context, pod *releasePod) error {
	target := pod.sandbox
	if target.PodUID == "" {
		return nil
	}
	if checker, ok := r.pods.(interface {
		CheckProjectReleaseWorker(context.Context, runtime.ProjectSandbox) error
	}); ok {
		return checker.CheckProjectReleaseWorker(ctx, target)
	}
	listed, err := r.pods.ProjectSandboxesFromAPI(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(listed, func(current runtime.ProjectSandbox) bool {
		return current.Name == target.Name && current.Kind == target.Kind && current.Issue == target.Issue &&
			current.Tree == target.Tree && current.PodUID == target.PodUID
	}) {
		return supervise.ErrProjectReleaseTargetChanged
	}
	return nil
}

func (r *projectReleaser) admitPodRelease(ctx context.Context, run *releaseRun, pod *releasePod, basis []supervise.ClaimView,
	cutsTurn bool,
) (context.Context, *projectReleaseScope, func(), error) {
	scope := &projectReleaseScope{pod: pod, machines: map[claim.Token]*supervise.Machine{},
		targets: map[claim.Token]supervise.ProjectReleaseTarget{}}
	selected := make(map[claim.Token]store.ProjectReleaseClaim, len(pod.stop))
	keys := releaseStopTokens(pod.stop)
	for _, c := range pod.stop {
		selected[c.Token] = c
	}
	if !cutsTurn {
		for _, view := range basis {
			keys = append(keys, view.Token)
		}
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	machines := make([]*supervise.Machine, 0, len(keys))
	var pins []func()
	unpin := func() {
		for _, release := range pins {
			release()
		}
	}
	for _, token := range keys {
		machine, release, found, err := r.machines.MachineOf(ctx, token)
		if err != nil || !found {
			unpin()
			return ctx, nil, nil, errors.Join(supervise.ErrProjectReleaseTargetChanged, err)
		}
		pins = append(pins, release)
		machines = append(machines, machine)
		scope.machines[token] = machine
	}
	var changed bool
	admitted, release, ok := supervise.AdmitProjectRelease(ctx, machines, func(current []supervise.ClaimView) bool {
		for _, view := range current {
			if original, selected := selected[view.Token]; selected {
				target, matches := projectReleaseTarget(original, view.Claim, pod)
				if !matches || view.Project != r.project {
					changed = true
					return false
				}
				scope.targets[view.Token] = target
			}
		}
		if cutsTurn {
			return true
		}
		return r.now().Before(run.bound) && !inTurn(current) &&
			sameReleaseActivityBasis(basis, current) && sameReleaseActivityBasis(basis, r.issueViews(pod.sandbox.Issue)) &&
			slices.EqualFunc(basis, current, func(a, b supervise.ClaimView) bool {
				return !b.Stopping && supervise.SameProjectReleaseLocator(a.Locator, b.Locator)
			})
	})
	if !ok {
		unpin()
		if err := ctx.Err(); err != nil {
			return ctx, nil, nil, err
		}
		if changed {
			return ctx, nil, nil, supervise.ErrProjectReleaseTargetChanged
		}
		if cutsTurn {
			return ctx, nil, nil, errProjectReleaseAdmissionBusy
		}
		return ctx, nil, nil, errProjectReleaseActivityChanged
	}
	return admitted, scope, func() {
		release()
		unpin()
	}, nil
}

func (w *workflowRuntime) prepareProjectReleaseLaunches(ctx context.Context, snapshot dispatch.WorkflowSnapshot,
	slot dispatch.WorkflowTaskSlot, id string, scope *projectReleaseScope,
) (store.ProjectTaskReleaseIntent, error) {
	intent := store.ProjectTaskReleaseIntent{Issue: snapshot.Issue, Task: slot.Key, TeamRun: slot.TeamRun,
		Attempt: slot.Attempt, ReleaseID: id, Pod: scope.pod.sandbox, Launches: []store.ProjectTaskReleaseLaunch{}}
	expected := make(map[claim.TaskLaunch]dispatch.WorkflowLaunch)
	var selected bool
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey != slot.Key {
			continue
		}
		if attempt.ID == slot.Attempt {
			selected = attempt.TeamRun == slot.TeamRun && (attempt.TeamIssue == "" || attempt.TeamIssue == snapshot.Issue)
		}
		for _, launch := range attempt.Launches {
			if launch.Retired {
				continue
			}
			if attempt.TeamRun != slot.TeamRun || attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue {
				return intent, store.ErrTaskCustodyChanged
			}
			key := claim.TaskLaunch{Issue: snapshot.Issue, Task: slot.Key, Attempt: attempt.ID, Launch: launch.Number}
			expected[key] = launch
		}
	}
	if !selected {
		return intent, store.ErrTaskCustodyChanged
	}
	local, err := w.bootStore.TaskLaunches(ctx, snapshot.Issue, slot.Key)
	if err != nil {
		return intent, err
	}
	for _, saved := range local {
		launch, found := expected[saved.TaskLaunch]
		if !found {
			continue
		}
		if saved.TeamRun != slot.TeamRun || saved.BindingID == "" || isOutsideTaskLaunch(saved) ||
			launch.Session != "" && launch.Session != saved.Session {
			return intent, store.ErrTaskCustodyChanged
		}
		if saved.EndedAt == nil {
			target, found := scope.targets[saved.Claim]
			if !found && (saved.Attempt != slot.Attempt || saved.ProcessGeneration != 0 || saved.ProcessLocator != nil || saved.Session != "") {
				return intent, store.ErrTaskCustodyChanged
			}
			if saved.ProcessGeneration != 0 {
				saved, err = w.bindProjectReleaseLaunch(ctx, scope, target, saved)
				if err != nil {
					return intent, err
				}
			}
		}
		intent.Launches = append(intent.Launches, store.ProjectTaskReleaseLaunch{Attempt: saved.Attempt,
			Number: saved.Launch, BindingID: saved.BindingID, Claim: saved.Claim, Session: saved.Session,
			Generation: saved.ProcessGeneration, Locator: saved.ProcessLocator, Tree: scope.targets[saved.Claim].Tree})
		delete(expected, saved.TaskLaunch)
	}
	if len(expected) != 0 {
		return intent, store.ErrTaskCustodyChanged
	}
	return intent, nil
}

func (w *workflowRuntime) bindProjectReleaseLaunch(ctx context.Context, scope *projectReleaseScope,
	target supervise.ProjectReleaseTarget, saved store.SavedTaskLaunch,
) (store.SavedTaskLaunch, error) {
	if target.Generation != saved.ProcessGeneration || saved.Session != target.Session {
		return saved, store.ErrTaskCustodyChanged
	}
	var err error
	if target.Locator == nil {
		if err := w.recoverProjectTaskLocator(ctx, saved); err != nil {
			return saved, err
		}
		current := scope.machines[saved.Claim].View().Claim
		var matched bool
		for _, original := range scope.pod.stop {
			if original.Token == saved.Claim {
				target, matched = projectReleaseTarget(original, current, scope.pod)
				break
			}
		}
		if !matched {
			return saved, supervise.ErrProjectReleaseTargetChanged
		}
		scope.targets[saved.Claim] = target
		saved, err = w.bootStore.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
		if err != nil {
			return saved, err
		}
	}
	if saved.ProcessLocator == nil && target.Locator != nil {
		if target.Locator.Sandbox == nil {
			err = w.bootStore.BindTaskProcess(ctx, saved, target.Generation)
		} else {
			err = w.bootStore.BindTaskProcessAt(ctx, saved, *target.Locator)
		}
		if err != nil {
			return saved, err
		}
		saved, err = w.bootStore.ReadTaskLaunch(ctx, saved.TaskLaunch, saved.TeamRun)
		if err != nil {
			return saved, err
		}
	}
	if saved.ProcessGeneration != target.Generation || saved.Session != target.Session || saved.ProcessLocator == nil ||
		!supervise.SameProjectReleaseLocator(saved.ProcessLocator, target.Locator) {
		return saved, store.ErrTaskCustodyChanged
	}
	return saved, nil
}

func (w *workflowRuntime) readExactProjectLaunch(ctx context.Context, intent store.ProjectTaskReleaseIntent,
	before store.ProjectTaskReleaseLaunch,
) (store.SavedTaskLaunch, error) {
	key := claim.TaskLaunch{Issue: intent.Issue, Task: intent.Task, Attempt: before.Attempt, Launch: before.Number}
	saved, err := w.bootStore.ReadTaskLaunch(ctx, key, intent.TeamRun)
	if err != nil {
		return saved, err
	}
	if before.BindingID == "" || saved.BindingID != before.BindingID || saved.Claim != before.Claim ||
		saved.Session != before.Session || saved.ProcessGeneration != before.Generation ||
		!supervise.SameProjectReleaseLocator(saved.ProcessLocator, before.Locator) || isOutsideTaskLaunch(saved) {
		return saved, store.ErrTaskCustodyChanged
	}
	return saved, nil
}

func (w *workflowRuntime) stopExactProjectLaunchAtBoot(ctx context.Context, intent store.ProjectTaskReleaseIntent,
	launch store.ProjectTaskReleaseLaunch, saved store.SavedTaskLaunch,
) error {
	if saved.EndedAt != nil || launch.Generation == 0 {
		return nil
	}
	sup := w.outbox.supervisor
	m, unpin, found, err := sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		return err
	}
	defer unpin()
	target := supervise.ProjectReleaseTarget{Claim: launch.Claim, Issue: intent.Issue, Tree: launch.Tree,
		Generation: launch.Generation, Session: launch.Session, Locator: launch.Locator}
	if !target.Matches(m.View().Claim) {
		// A successor can coexist with a proved end of the original launch.
		// Leave the successor alone and let openProjectTask require that end proof.
		return nil
	}
	ctx = projectReleaseProcessContext(ctx, intent.Pod, intent.Issue, launch.Tree, launch.Locator)
	return m.Handle(ctx, supervise.RequestEnd{Claim: launch.Claim, ProjectRelease: true, CutsTurn: true,
		ProjectTarget: &target, Reason: "the daemon boot resumes the exact project release"})
}

func projectReleaseProcessContext(ctx context.Context, worker runtime.ProjectSandbox, issue, tree string, loc *runtime.Locator) context.Context {
	if loc == nil || loc.Sandbox == nil {
		return ctx
	}
	if worker.Name == "" {
		worker = runtime.ProjectSandbox{Name: loc.Sandbox.Name, Kind: runtime.ProjectSandboxIssue,
			Issue: issue, Tree: tree, PodUID: loc.Sandbox.PodUID}
	}
	return runtime.WithProjectReleaseWorker(ctx, worker)
}

func (w *workflowRuntime) openProjectTask(ctx context.Context, client dispatch.TaskWorkflowClient, task closedProjectTask) error {
	for _, launch := range task.intent.Launches {
		saved, err := w.readExactProjectLaunch(ctx, task.intent, launch)
		if err != nil {
			return err
		}
		if saved.ProcessLocator != nil && saved.ProcessLocator.Sandbox != nil {
			reading := projectReleaseProcessContext(ctx, task.intent.Pod, task.intent.Issue, launch.Tree, saved.ProcessLocator)
			observed, probeErr := w.probeProjectSandboxExit(reading, *saved.ProcessLocator)
			if probeErr != nil {
				return probeErr
			}
			if saved.EndedAt == nil {
				err = w.bootStore.RecordObservedTaskExit(ctx, saved, observed)
			}
		} else if saved.EndedAt != nil {
			continue
		} else if saved.ProcessGeneration == 0 {
			err = w.bootStore.EndUnstartedTaskLaunch(ctx, saved)
		} else {
			err = w.bootStore.RecordTaskProcessExit(ctx, saved)
			if errors.Is(err, store.ErrTaskCustodyChanged) && saved.ProcessLocator != nil {
				observed, probeErr := w.outbox.supervisor.deps.Runtime.Probe(ctx, *saved.ProcessLocator)
				if probeErr != nil {
					return probeErr
				}
				err = w.bootStore.RecordObservedTaskExit(ctx, saved, observed)
			}
		}
		if err != nil {
			return err
		}
	}
	return w.openProjectTaskWithCurrentCensus(ctx, client, task)
}

// Saved end times can come from ordinary cached observations. Probe the original
// Sandbox process before allowing its end to reopen a project release.
func (w *workflowRuntime) probeProjectSandboxExit(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	observed, err := w.outbox.supervisor.deps.Runtime.Probe(ctx, loc)
	if err != nil {
		return observed, err
	}
	if observed.Kind != runtime.Gone || observed.Displaced || observed.At.IsZero() ||
		!supervise.SameProjectReleaseLocator(&observed.Locator, &loc) {
		return observed, store.ErrTaskCustodyChanged
	}
	return observed, nil
}

func (w *workflowRuntime) openProjectTaskWithCurrentCensus(ctx context.Context, client dispatch.TaskWorkflowClient, task closedProjectTask) error {
	snapshot, err := client.WorkflowSnapshot(ctx, task.intent.Issue)
	if err != nil {
		return err
	}
	current, err := projectOpenCensus(snapshot, task)
	if err != nil {
		return err
	}
	for {
		err := w.openEndedTaskGrant(ctx, client, task.intent.Issue, task.intent.TeamRun, current)
		var refusal *dispatch.Error
		if ctx.Err() != nil || !errors.As(err, &refusal) ||
			refusal.Status != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
			return err
		}
		snapshot, readErr := client.WorkflowSnapshot(ctx, task.intent.Issue)
		if readErr != nil {
			return errors.Join(err, readErr)
		}
		next, censusErr := projectOpenCensus(snapshot, task)
		if censusErr != nil {
			return censusErr
		}
		if len(next.Launches) >= len(current.Launches) || slices.ContainsFunc(next.Launches, func(launch dispatch.TaskLaunchEnd) bool {
			return !slices.Contains(current.Launches, launch)
		}) {
			return err
		}
		current = next
	}
}

// Ordinary Open consumes the still-active members of the original Close census.
// The caller has already proved a local end for every original launch.
func projectOpenCensus(snapshot dispatch.WorkflowSnapshot, task closedProjectTask) (dispatch.TaskRelease, error) {
	receipt := task.receipt
	if snapshot.Issue != task.intent.Issue || receipt.ClosedAt == nil || !slices.ContainsFunc(taskSlots(snapshot), func(slot dispatch.WorkflowTaskSlot) bool {
		return matchesProjectTaskIntent(task.intent, snapshot.Issue, slot, slot.ReleaseID) && !slot.Cancelled &&
			slot.ClosedAt != nil && slot.ClosedAt.Equal(*task.receipt.ClosedAt)
	}) {
		return receipt, store.ErrTaskCustodyChanged
	}
	original := make(map[claim.TaskLaunch]dispatch.TaskLaunchEnd, len(receipt.Launches))
	for _, launch := range receipt.Launches {
		original[claim.TaskLaunch{Issue: task.intent.Issue, Task: receipt.Task, Attempt: launch.Attempt, Launch: launch.Number}] = launch
	}
	bindings := make(map[claim.TaskLaunch]store.ProjectTaskReleaseLaunch, len(task.intent.Launches))
	for _, launch := range task.intent.Launches {
		bindings[claim.TaskLaunch{Issue: task.intent.Issue, Task: receipt.Task, Attempt: launch.Attempt, Launch: launch.Number}] = launch
	}
	receipt.Launches = make([]dispatch.TaskLaunchEnd, 0, len(original))
	var selected bool
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey != receipt.Task {
			continue
		}
		sameTeam := projectReleaseAttemptHeldBy(snapshot, task.intent.TeamRun, attempt)
		if attempt.ID == task.intent.Attempt && sameTeam {
			selected = true
		}
		for _, launch := range attempt.Launches {
			key := claim.TaskLaunch{Issue: task.intent.Issue, Task: receipt.Task, Attempt: attempt.ID, Launch: launch.Number}
			originalLaunch, found := original[key]
			if !found && launch.Retired && !task.predecessor {
				continue
			}
			if !found || !sameTeam || launch.BindingID != "" && launch.BindingID != originalLaunch.BindingID ||
				launch.Session != "" && launch.Session != bindings[key].Session {
				return receipt, store.ErrTaskCustodyChanged
			}
			delete(original, key)
			if launch.Retired {
				continue
			}
			receipt.Launches = append(receipt.Launches, originalLaunch)
		}
	}
	if !selected || len(original) != 0 {
		return receipt, store.ErrTaskCustodyChanged
	}
	return receipt, nil
}

func (r *projectReleaser) stopPodClaims(ctx context.Context, run *releaseRun, pod *releasePod, basis []supervise.ClaimView) (map[claim.Token]string, error) {
	return nil, r.stopClaimsWithBasis(ctx, run, pod, basis, "the project release stops it to delete its pod", false)
}

func (r *projectReleaser) stopClaims(ctx context.Context, run *releaseRun, issue string, tokens []claim.Token, reason string) (map[claim.Token]string, error) {
	if issue == "" {
		refused := r.endClaims(ctx, run, tokens, supervise.RequestEnd{ProjectRelease: true, CutsTurn: true, Reason: reason}, newRefusals())
		return r.awaitSettled(ctx, tokens, stopSettled, r.stopDeadline(run), refused), nil
	}
	pod := &releasePod{sandbox: runtime.ProjectSandbox{Issue: issue}}
	for _, selected := range run.stop {
		if selected.Issue == issue && slices.Contains(tokens, selected.Token) {
			pod.stop = append(pod.stop, selected)
		}
	}
	if len(pod.stop) != len(tokens) {
		return nil, supervise.ErrProjectReleaseTargetChanged
	}
	return nil, r.stopClaimsWithBasis(ctx, run, pod, nil, reason, true)
}

func (r *projectReleaser) stopClaimsWithBasis(ctx context.Context, run *releaseRun, pod *releasePod, basis []supervise.ClaimView,
	reason string, force bool,
) error {
	deadline := time.Now().Add(r.stopTimeout)
	if latest := r.wallBound(run.bound).Add(r.stopTimeout); latest.Before(deadline) {
		deadline = latest
	}
	budget, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	return r.inTaskIssueOrder(budget, pod.sandbox.Issue, func(stopping context.Context) error {
		cutsTurn := force || !r.now().Before(run.bound)
		admitted, scope, release, err := r.admitPodRelease(stopping, run, pod, basis, cutsTurn)
		for errors.Is(err, errProjectReleaseAdmissionBusy) {
			select {
			case <-stopping.Done():
				return errors.Join(err, stopping.Err())
			case <-time.After(r.poll):
				admitted, scope, release, err = r.admitPodRelease(stopping, run, pod, basis, cutsTurn)
			}
		}
		if err != nil {
			return err
		}
		releaseHere := true
		defer func() {
			if releaseHere {
				release()
			}
		}()
		closed, err := r.closeIssueTasksFor(admitted, run, pod.sandbox.Issue, scope)
		if err != nil {
			if len(closed.tasks) != 0 {
				return fmt.Errorf("closed %d task grants before an end could be sent: %w", len(closed.tasks), err)
			}
			return err
		}
		if err := r.checkProjectReleasePod(admitted, pod); err != nil {
			return err
		}
		if err := stopping.Err(); err != nil {
			return err
		}
		type stopResult struct {
			token claim.Token
			err   error
		}
		results := make(chan stopResult, len(scope.targets))
		frames := make(map[claim.Token]*runtime.ProjectStopFrame, len(scope.targets))
		for token, target := range scope.targets {
			frame := &runtime.ProjectStopFrame{}
			frames[token] = frame
			go func() {
				request := supervise.RequestEnd{Claim: token, ProjectRelease: true, CutsTurn: cutsTurn, Reason: reason, ProjectTarget: &target}
				ending := projectReleaseProcessContext(admitted, pod.sandbox, target.Issue, target.Tree, target.Locator)
				worker := runtime.TrackProjectStopFrame(pg.Worker(ending, pg.ClassSupervise), frame)
				results <- stopResult{token, scope.machines[token].Handle(worker, request)}
			}()
		}
		var failures error
		notSent := make(map[claim.Token]bool)
		collect := func(result stopResult) {
			delete(frames, result.token)
			failures = errors.Join(failures, result.err)
			notSent[result.token] = errors.Is(result.err, runtime.ErrProjectStopNotSent)
		}
	collectResults:
		for range scope.targets {
			select {
			case result := <-results:
				collect(result)
			case <-stopping.Done():
				failures = errors.Join(failures, stopping.Err())
				for len(frames) > 0 {
					select {
					case result := <-results:
						collect(result)
					default:
						for token, frame := range frames {
							notSent[token] = frame.Prevent()
						}
						break collectResults
					}
				}
				break collectResults
			}
		}
		if failures != nil {
			tasks := abortableProjectTasks(closed, scope, notSent)
			if len(tasks) == 0 {
				return failures
			}
			run.mu.Lock()
			if run.abortWorkers == nil {
				run.abortWorkers = make(map[string]bool)
			}
			run.abortWorkers[pod.sandbox.PodUID] = true
			run.mu.Unlock()
			releaseHere = false
			settled := make(chan error, 1)
			go func() {
				abortCtx, cancel := context.WithTimeout(pg.Worker(r.ctx, pg.ClassSupervise), r.stopTimeout)
				defer cancel()
				err := r.restoreRefusedProjectTasks(abortCtx, run.id, closed.client, tasks)
				release()
				if err != nil {
					r.log.Warn("project release: could not acknowledge exact task Abort", "release", run.id, "issue", pod.sandbox.Issue, "error", err)
				}
				settled <- err
			}()
			select {
			case err := <-settled:
				return errors.Join(failures, err)
			case <-stopping.Done():
				return errors.Join(failures, stopping.Err())
			}
		}
		release()
		for _, task := range closed.tasks {
			if err := r.taskWorkflow.openProjectTask(stopping, closed.client, task); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *projectReleaser) settlementClock() clock.Clock {
	if r.settleOnBoundClock {
		return r.boundClock
	}
	return clock.Real()
}

func (r *projectReleaser) stopDeadline(run *releaseRun) time.Time {
	from := r.settlementClock().Now()
	bound := run.bound
	if !r.settleOnBoundClock {
		bound = r.wallBound(bound)
	}
	if bound.After(from) {
		from = bound
	}
	return from.Add(r.stopTimeout)
}

func (r *projectReleaser) stopWaitRanOut() string {
	return "not stored stopped within the stop timeout of " + r.stopTimeout.String() + " after the later of its stop and the bound"
}

type refusals struct {
	mu  sync.Mutex
	why map[claim.Token]string
}

func newRefusals() *refusals { return &refusals{why: map[claim.Token]string{}} }

func (f *refusals) set(token claim.Token, why string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.why[token] = why
}

func (f *refusals) of(token claim.Token) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	why, ok := f.why[token]
	return why, ok
}

func (r *projectReleaser) endClaims(ctx context.Context, run *releaseRun, tokens []claim.Token, request supervise.RequestEnd, refused *refusals) *refusals {
	for _, token := range tokens {
		m, ok := r.machines.Machine(token)
		if !ok {
			refused.set(token, releaseNoMachine)
			continue
		}
		go r.endClaim(pg.Worker(ctx, pg.ClassSupervise), m, token, request, refused)
	}
	return refused
}

func (r *projectReleaser) endClaim(ctx context.Context, m *supervise.Machine, token claim.Token, request supervise.RequestEnd, refused *refusals) {
	request.Claim = token
	if err := m.Handle(ctx, request); err != nil {
		refused.set(token, err.Error())
	}
}

func (r *projectReleaser) stopHeld(ctx context.Context, m *supervise.Machine, token claim.Token, refused *refusals) {
	if err := m.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByDaemon}); err != nil {
		refused.set(token, err.Error())
	}
}

func (r *projectReleaser) awaitSettled(ctx context.Context, tokens []claim.Token, settledBy func(supervise.Claim) bool, until time.Time,
	refused *refusals) map[claim.Token]string {
	if len(tokens) == 0 {
		return nil
	}
	settleClock := r.settlementClock()
	var deadline <-chan time.Time
	if r.settleOnBoundClock {
		timer := settleClock.NewTimer(until.Sub(settleClock.Now()))
		defer timer.Stop()
		deadline = timer.C()
	}
	stored := map[claim.Token]string{}
	for {
		last := !settleClock.Now().Before(until) || ctx.Err() != nil
		pending := map[claim.Token]string{}
		var settled []supervise.Claim
		unsettled := map[claim.Token]supervise.Claim{}
		var unsupervised []claim.Token
		for _, token := range tokens {
			m, ok := r.machines.Machine(token)
			if !ok {
				unsupervised = append(unsupervised, token)
				continue
			}
			if v := m.View().Claim; settledBy(v) {
				settled = append(settled, v)
			} else {
				unsettled[token] = v
			}
		}
		if len(unsettled) == 0 || last {
			for _, c := range settled {
				standing := claimStanding(c)
				if stored[c.Token] == standing {
					continue
				}
				if why := r.storedStopRefusal(ctx, c.Token, settledBy); why == "" {
					stored[c.Token] = standing
				} else {
					pending[c.Token] = "it stands " + standing + ", and " + why
				}
			}
			for _, token := range unsupervised {
				if why := r.storedStopRefusal(ctx, token, settledBy); why != "" {
					pending[token] = why
				}
			}
		}
		if (len(unsettled) > 0 || len(pending) > 0) && !last {
			wait := r.poll
			if len(unsettled) == 0 {
				wait = r.reread
			}
			if deadline == nil {
				wait = min(wait, time.Until(until))
			}
			select {
			case <-ctx.Done():
			case <-deadline:
			case <-time.After(wait):
			}
			continue
		}
		for token, c := range unsettled {
			pending[token] = "it stands " + claimStanding(c)
		}
		for token, stands := range pending {
			if why, ok := refused.of(token); ok {
				pending[token] = why + "; " + stands
			}
		}
		return pending
	}
}

func (r *projectReleaser) storedStopRefusal(ctx context.Context, token claim.Token, settledBy func(supervise.Claim) bool) string {
	row, found, err := r.store.ReadClaim(ctx, token)
	switch {
	case err != nil:
		return "its stored record could not be read: " + err.Error()
	case !found:
		return "the store holds no record of it"
	case !settledBy(row):
		return "the store holds it " + claimStanding(row)
	default:
		return ""
	}
}

func claimStanding(c supervise.Claim) string {
	if c.ProjectReleased() {
		return string(c.State) + " by " + string(api.ReleasedClaimStopped)
	}
	return string(c.State)
}

func stopSettled(c supervise.Claim) bool {
	return c.State == supervise.StateQueued || c.State == supervise.StateFailed
}

func heldSettled(c supervise.Claim) bool {
	return c.State == supervise.StateQueued && !c.ProjectReleaseStopped || c.State == supervise.StateFailed
}

func releaseStopTokens(claims []store.ProjectReleaseClaim) []claim.Token {
	tokens := make([]claim.Token, len(claims))
	for i, c := range claims {
		tokens[i] = c.Token
	}
	return tokens
}

func pendingWords(pending map[claim.Token]string) string {
	tokens := slices.Sorted(maps.Keys(pending))
	words := make([]string, len(tokens))
	for i, token := range tokens {
		words[i] = string(token) + " (" + pending[token] + ")"
	}
	return strings.Join(words, ", ")
}

func (r *projectReleaser) writeClaims(ctx context.Context, run *releaseRun, pending map[claim.Token]string) {
	issues := make([]string, 0, len(run.stop))
	for _, c := range run.stop {
		if !slices.Contains(issues, c.Issue) {
			issues = append(issues, c.Issue)
		}
	}
	var claims []supervise.Claim
	var leaves map[claim.Token]bool
	err := r.tryBounded(ctx, r.retry, "project release: read the claims, or which of them the next boot starts, at its end; reading them again", func() error {
		var err error
		if claims, err = r.store.IssuesClaims(ctx, r.project, issues); err != nil || r.bootLeaves == nil {
			return err
		}
		leaves, err = r.bootLeaves(ctx, run.stop)
		return err
	}, "release", run.id)
	var unread string
	if err != nil {
		r.log.Error("project release: read the claims, or which of them the next boot starts, at its end", "release", run.id, "error", err)
		unread = storetext.FarSideError("how it stands is not known: the release could not read the claims, or which of them the next boot starts, at its end: " +
			err.Error())
	}
	stored := map[claim.Token]supervise.Claim{}
	for _, c := range claims {
		stored[c.Token] = c
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	for i := range run.result.Claims {
		line := &run.result.Claims[i]
		if err != nil {
			line.Detail, line.Ended, line.BootStarts = unread, "", false
			continue
		}
		detail, explained := run.detail[line.Token]
		if why, ok := pending[line.Token]; ok {
			detail, explained = why, true
		}
		if explained {
			line.Detail = storetext.FarSideError(detail)
		}
		c, ok := stored[line.Token]
		if !ok {
			line.Ended, line.BootStarts = api.ReleasedClaimUnrecorded, false
			continue
		}
		line.Ended = api.ReleasedClaimEndOf(c)
		line.BootStarts = c.ProjectReleased() && !leaves[line.Token]
	}
}

func (r *outbox) bootLeaves(ctx context.Context, stop []store.ProjectReleaseClaim) (map[claim.Token]bool, error) {
	leaves := map[claim.Token]bool{}
	keys := make([]string, 0, len(stop))
	for _, c := range stop {
		if c.Issue != "" {
			keys = append(keys, c.Issue)
		}
	}
	if len(keys) == 0 {
		return leaves, nil
	}
	slices.Sort(keys)
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := record.ReadIssuesAndTreeRoots(ctx, tx, r.records, r.dispatchProject, keys)
		if err != nil {
			return err
		}
		running, err := record.ReadRunningRoots(ctx, tx, r.records, r.dispatchProject, slices.Collect(maps.Values(issues)), r.gatedSteps)
		if err != nil {
			return err
		}
		for _, c := range stop {
			if c.Issue == "" {
				continue
			}
			issue, ok := issues[c.Issue]
			switch {
			case !ok:
				leaves[c.Token] = true
			case record.InWorkflow(issue):
				if _, runs := running[issue.Tree]; !runs {
					leaves[c.Token] = true
					continue
				}
				if c.Role == claim.RoleArchitect {
					acceptance, held, err := workflow.AcceptingReleaseOf(ctx, r.records, tx, issue, c.Token, supervise.AcceptingResume{})
					if err != nil {
						return err
					}
					if held {
						starts := acceptance.Task != "" && c.Session != "" && c.Tree == issue.Tree && c.State != supervise.StateFailed
						if starts {
							run, err := r.records.RoleRun(ctx, tx, c.Token, issue, c.Role)
							if err != nil {
								return err
							}
							saved := run.Claim
							starts = saved != nil && !saved.StopHolds() && !saved.Over && saved.State != supervise.StateFailed &&
								saved.Tree == issue.Tree && saved.Role == c.Role && saved.Session == c.Session && workflow.ActingStop(run, issue) == 0
						}
						leaves[c.Token] = !starts
						continue
					}
				}
				left, err := workflow.LeftToTaskRestart(ctx, r.records, tx, issue, c.Role)
				if err != nil {
					return err
				}
				leaves[c.Token] = left
			default:
				start, err := workflow.OutOfWorkflowStartOf(ctx, r.records, tx, issue, c.Token, c.Role, r.now())
				if err != nil {
					return err
				}
				leaves[c.Token] = !start.Starts()
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which claims the project release stopped the next boot leaves stopped: %w", err)
	}
	return leaves, nil
}

func podlessStops(stop []store.ProjectReleaseClaim, pods []*releasePod) map[string][]claim.Token {
	withPod := map[string]bool{}
	for _, pod := range pods {
		withPod[pod.sandbox.Issue] = true
	}
	podless := map[string][]claim.Token{}
	for _, c := range stop {
		if c.Issue != "" && !withPod[c.Issue] {
			podless[c.Issue] = append(podless[c.Issue], c.Token)
		}
	}
	return podless
}
