package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
	if pending || slot.Ready {
		if !pending {
			saved, err = w.bootStore.ReserveTaskTake(ctx, snapshot.Issue, slot.Key, slot.ReadinessRevision)
			if errors.Is(err, store.ErrTaskCustodyChanged) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		if saved.Attempt != "" {
			return nil
		}
		grant, err := client.TakeTask(ctx, saved.Issue, saved.Task, dispatch.TaskTake{
			TeamRun: saved.TeamRun, RequestID: saved.RequestID, ReadinessRevision: saved.ReadinessRevision,
		})
		if taskCustodyRefusal(err) {
			return w.bootStore.RefuseTaskTake(ctx, saved)
		}
		if err != nil {
			return err
		}
		if err := w.bootStore.RecordTaskTake(ctx, saved, grant.Attempt); err != nil {
			return err
		}
		if w.life != nil {
			go w.wakeTaskObservation(w.life, snapshot.Issue)
		}
		return nil
	}
	if !slot.LaunchReady || slot.Attempt == "" || slot.ClosedAt != nil || slot.Cancelled {
		return nil
	}
	team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
	if err != nil || team == "" || team != slot.TeamRun {
		return err
	}
	attempt, found := taskAttemptOf(snapshot, slot.Attempt)
	if !found || attempt.TaskKey != slot.Key || attempt.TeamRun != team || attempt.Report != nil {
		return nil
	}
	return w.runSelectedTask(ctx, client, snapshot, slot, attempt)
}

func (w *workflowRuntime) taskLaunchAllowed(ctx context.Context, issue string) (bool, error) {
	if w.releaseMark.held() {
		return false, nil
	}
	release, found, err := w.bootStore.ReadProjectRelease(ctx, w.projectID)
	if err != nil || found && release.EndedAt.IsZero() {
		return false, err
	}
	_, paused, err := w.bootStore.OpenPause(ctx, w.dispatchProject)
	if paused || err != nil {
		return false, err
	}
	stoppedBy, err := w.bootStore.IssueStopSource(ctx, issue)
	return stoppedBy == "" && err == nil, err
}

func taskCustodyRefusal(err error) bool {
	var refused *dispatch.Error
	return errors.As(err, &refused) && (refused.Status == http.StatusConflict || refused.Status == http.StatusNotFound)
}

func taskAttemptOf(snapshot dispatch.WorkflowSnapshot, id string) (dispatch.WorkflowAttempt, bool) {
	for _, attempt := range snapshot.Attempts {
		if attempt.ID == id {
			return attempt, true
		}
	}
	return dispatch.WorkflowAttempt{}, false
}

func taskAgentKey(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) string {
	if attempt.Definition.Role == string(claim.RoleArchitect) {
		return string(claim.RoleArchitect)
	}
	for prior := attempt.Previous; prior != ""; {
		a, found := taskAttemptOf(snapshot, prior)
		if !found || a.Definition.Agent != attempt.Definition.Agent || a.PlanID != attempt.PlanID {
			break
		}
		if len(a.Launches) != 0 && a.Launches[len(a.Launches)-1].Agent != "" {
			return a.Launches[len(a.Launches)-1].Agent
		}
		prior = a.Previous
	}
	key := attempt.Definition.Agent
	if key != "" {
		for _, input := range attempt.Inputs {
			a, found := taskAttemptOf(snapshot, input.Attempt)
			if found && input.Attests && slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool {
				return l.Agent == key && a.Report != nil && a.Report.Launch == l.Number
			}) {
				key = ""
				break
			}
		}
	}
	if key != "" {
		return key
	}
	sum := sha256.Sum256([]byte(attempt.TaskKey))
	return fmt.Sprintf("task-%x", sum[:12])
}

func (w *workflowRuntime) runSelectedTask(ctx context.Context, client dispatch.TaskWorkflowClient, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) error {
	sup := w.outbox.supervisor
	role := claim.Role(cmp.Or(attempt.Definition.Role, slot.Role))
	if role == "joiner" {
		role = claim.RoleImplementer
	}
	agent := taskAgentKey(snapshot, attempt)
	name := agent
	if !claim.IsRoleName(name) || slices.Contains(claim.PodNames, claim.Role(name)) {
		sum := sha256.Sum256([]byte(agent))
		name = fmt.Sprintf("task-%x", sum[:12])
	}
	worker, err := claim.AgentToken(w.projectID, snapshot.Issue, claim.Agent(name))
	if err != nil {
		return err
	}
	launch, found, err := w.bootStore.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, attempt.ID)
	if err != nil {
		return err
	}
	if found {
		worker = launch.Claim
	}
	m, unpin, exists, err := sup.MachineOf(ctx, worker)
	if err != nil {
		return err
	}
	if exists {
		defer unpin()
		c := m.View().Claim
		if c.State == supervise.StateLaunchUncertain {
			s := supervision{supervisor: sup, runtime: sup.deps.Runtime}
			if _, err := s.recoverUnfinishedTaskProcess(ctx, m); err != nil {
				return err
			}
			c = m.View().Claim
			if found && c.Locator == nil && launch.ProcessLocator == nil && launch.Session == "" {
				launch.ProcessGeneration = 0
			}
		}
		if found && launch.EndedAt == nil && launch.ProcessGeneration == c.Generation && !c.ProcessEndedAt().IsZero() {
			if c.EndedWork.Generation == c.Generation && c.EndedWork.Death == runtime.DeathMissingCheckout && launch.Session == "" {
				if err := w.bootStore.RecordTaskCheckoutMismatch(ctx, launch, c.Generation); err != nil {
					return err
				}
				launch.ProcessGeneration = 0
			} else if err := w.bootStore.RecordTaskProcessExit(ctx, launch); err != nil {
				return err
			}
			launch.EndedAt = &c.ProcessEnded.At
		}
		if found && launch.EndedAt == nil && launch.ProcessLocator != nil && (c.Locator == nil || c.Generation != launch.ProcessGeneration) {
			observed, err := sup.deps.Runtime.Probe(ctx, *launch.ProcessLocator)
			if err != nil {
				return err
			}
			if observed.Kind == runtime.Gone || observed.Kind == runtime.NotRecordedProcess {
				if err := w.bootStore.RecordObservedTaskExit(ctx, launch, observed); err != nil {
					return err
				}
				launch.EndedAt = &observed.At
				if observed.Cause.Kind == runtime.DeathMissingCheckout && launch.Session == "" {
					launch.ProcessGeneration = 0
				}
			}
		}
		if c.State == supervise.StateFailed && found {
			return w.noticeTaskLaunchFailure(ctx, c, launch)
		}
		if c.State == supervise.StateRetired {
			return nil
		}
		if p := c.Pending; p != nil && p.TaskLaunch != nil && (!found || *p.TaskLaunch != launch.TaskLaunch || launch.EndedAt != nil) {
			previous, recorded := taskAttemptOf(snapshot, p.TaskLaunch.Attempt)
			ended := found && *p.TaskLaunch == launch.TaskLaunch && launch.EndedAt != nil
			reported := recorded && previous.Report != nil && previous.Report.ForLaunch(snapshot.Issue, p.TaskLaunch.Attempt, p.TaskLaunch.Launch, c.Session)
			if !ended && (!reported || c.State == supervise.StateWorking) {
				return nil
			}
			if err := m.DropTaskDelivery(ctx, *p.TaskLaunch); err != nil {
				return err
			}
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
		a, recorded := taskAttemptOf(snapshot, other.Attempt)
		if recorded && a.Current && !taskReportReceipted(a, other) {
			return nil
		}
	}
	if found && launch.EndedAt != nil {
		retirement, err := w.retireSelectedTaskLaunch(ctx, launch)
		if err != nil && (launch.ProcessGeneration == 0 || !dispatch.Missing(err)) {
			return err
		}
		if retirement.Receipt != nil {
			if w.life != nil {
				go w.wakeTaskObservation(w.life, snapshot.Issue)
			}
			return nil
		}
	}
	if !found || launch.EndedAt != nil {
		number := uint64(1)
		if found {
			number = launch.Launch + 1
		}
		launch, err = w.bootStore.ReserveTaskLaunch(ctx, claim.TaskLaunch{
			Issue: snapshot.Issue, Task: slot.Key, Attempt: attempt.ID, Launch: number,
		}, attempt.TeamRun, worker)
		if err != nil {
			return err
		}
	}
	if !exists {
		c := supervise.Claim{Token: worker, Project: w.projectID, Issue: snapshot.Issue, Tree: snapshot.Issue,
			Role: role, State: supervise.StateQueued}
		if err := w.bootStore.AdmitTaskClaim(ctx, c); err != nil {
			return err
		}
		m, unpin, exists, err = sup.MachineOf(ctx, worker)
		if err != nil || !exists {
			return errors.Join(err, errors.New("the admitted task claim could not be loaded"))
		}
		defer unpin()
	}
	c := m.View().Claim
	if c.State == supervise.StateWorking || c.Pending != nil && (c.Pending.TaskLaunch == nil || *c.Pending.TaskLaunch != launch.TaskLaunch) {
		return nil
	}
	if c.Pending != nil {
		return m.Handle(ctx, supervise.ProjectReleaseCleared{Claim: c.Token})
	}
	binding := taskLaunchBinding(snapshot, attempt, slot, launch, agent)
	if binding.PullRequest != 0 && binding.Revision == "" {
		return nil
	}
	if c.Locator != nil && c.ProcessEndedAt().IsZero() && (c.State == supervise.StateReady || c.State == supervise.StateIdle) {
		if live, elsewhere := liveLaunchElsewhere(snapshot, held, c, launch, attempt); elsewhere {
			if err := w.endReleasedTaskLaunch(ctx, live); err != nil {
				return err
			}
			c = m.View().Claim
		} else {
			binding.Session = c.Session
		}
	}
	if launch.Session != "" && binding.Session != launch.Session {
		return nil
	}
	confirmed, err := client.ConfirmTaskLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch, binding)
	if taskCustodyRefusal(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if confirmed.Placement == nil {
		return errors.New("Dispatch returned no task launch placement")
	}
	if binding.PullRequest > 0 && (confirmed.Placement.PullRequest != binding.PullRequest ||
		!strings.EqualFold(confirmed.Placement.Repository, binding.Repository) || confirmed.Placement.Revision != binding.Revision) {
		return store.ErrTaskCustodyChanged
	}
	if binding.Session != "" {
		if err := w.bootStore.RecordTaskSession(ctx, launch, binding.Session); err != nil {
			return err
		}
		if err := w.bootStore.BindTaskProcess(ctx, launch, c.Generation); err != nil {
			return err
		}
		if allowed, err := w.taskLaunchAllowed(ctx, launch.Issue); !allowed || err != nil {
			return err
		}
		return m.Handle(ctx, supervise.RequestDeliver{Claim: worker, ID: launch.BindingID,
			Task: renderTaskLaunchBrief(snapshot, attempt, launch, *confirmed.Placement), PlanTask: slot.Key,
			TaskLaunch: &launch.TaskLaunch, TaskLaunchProof: launch.TaskLaunchProof})
	}
	if launch.ProcessGeneration != 0 || c.Locator != nil && c.ProcessEndedAt().IsZero() {
		return nil
	}
	start := withTaskLaunch(ctx, taskLaunchSpec{Task: launch.Task, Definition: taskLaunchDefinition(snapshot, attempt), Placement: *confirmed.Placement, Snapshot: snapshot})
	binding.Repository, binding.Revision, binding.PullRequest = confirmed.Placement.Repository, confirmed.Placement.Revision, confirmed.Placement.PullRequest
	err = m.StartTaskProcess(start, func(ctx context.Context, generation uint64) error {
		current, err := client.ConfirmTaskLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch, binding)
		if err != nil {
			return err
		}
		if current.Placement == nil || *current.Placement != *confirmed.Placement {
			return store.ErrTaskCustodyChanged
		}
		if allowed, err := w.taskLaunchAllowed(ctx, launch.Issue); !allowed || err != nil {
			return errors.Join(err, runtime.ErrProjectReleased)
		}
		return w.bootStore.BindTaskProcess(ctx, launch, generation)
	})
	var mismatch runtime.MissingCheckout
	if !errors.As(err, &mismatch) || confirmed.Placement.Revision == "" || mismatch.CheckoutMismatchRevision() != confirmed.Placement.Revision {
		return err
	}
	if err := w.bootStore.RecordTaskCheckoutMismatch(ctx, launch, m.View().Claim.Generation); err != nil {
		return err
	}
	retired, err := w.endTaskCheckoutMismatch(ctx, launch)
	if retired.Receipt != nil && w.life != nil {
		go w.wakeTaskObservation(w.life, snapshot.Issue)
	}
	return err
}

func taskLaunchBinding(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, slot dispatch.WorkflowTaskSlot, saved store.SavedTaskLaunch, agent string) report.Binding {
	b := report.Binding{TeamRun: saved.TeamRun, BindingID: saved.BindingID, ReadinessRevision: slot.ReadinessRevision, AgentKey: agent}
	opening := openingPullForDefaultCheck(snapshot, attempt)
	for _, confirmed := range attempt.Launches {
		p := confirmed.Placement
		if confirmed.Number != saved.Launch || confirmed.Retired || p == nil {
			continue
		}
		b.Repository, b.Revision, b.PullRequest = p.Repository, p.Revision, p.PullRequest
		if opening != nil {
			pull := taskLaunchPull(snapshot, opening.Repository, opening.Number)
			if pull == nil || p.PullRequest != opening.Number || !strings.EqualFold(p.Repository, opening.Repository) || p.Revision != pull.Head {
				b.Repository, b.PullRequest, b.Revision = opening.Repository, opening.Number, ""
			}
		}
		return b
	}
	b.Repository, b.PullRequest = attempt.Definition.Repository, attempt.Definition.PullRequest
	if opening != nil {
		b.Repository, b.PullRequest = opening.Repository, opening.Number
	}
	if b.Repository == "" && snapshot.Repository != nil {
		b.Repository = *snapshot.Repository
	}
	if pull := taskLaunchPull(snapshot, b.Repository, b.PullRequest); pull != nil {
		b.Revision = pull.Head
		if attempt.Definition.Type == "production" {
			b.Revision = pull.Merge
		}
		return b
	}
	if b.PullRequest != 0 {
		return b
	}
	for _, input := range slices.Backward(attempt.Inputs) {
		if a, found := taskAttemptOf(snapshot, input.Attempt); found && a.Report != nil && input.Attests {
			b.Revision = a.Report.Commit
			break
		}
	}
	return b
}

// liveLaunchElsewhere names the launch whose binding placed the claim's live process, when that
// place is not the one this launch is bound to, so the launch starts a process in its own place
// rather than going to that session. Both places are Dispatch's launch bindings in the snapshot. A
// launch not bound yet takes the place Dispatch binds an attempt's first launch to: its frozen
// definition's workspace, absent being the issue's copy.
func liveLaunchElsewhere(snapshot dispatch.WorkflowSnapshot, held []store.SavedTaskLaunch, c supervise.Claim, launch store.SavedTaskLaunch, attempt dispatch.WorkflowAttempt) (store.SavedTaskLaunch, bool) {
	want := boundTaskPlacement(snapshot, launch.TaskLaunch)
	if want == nil {
		workspace := "issue"
		if attempt.Definition.Workspace != nil {
			workspace = *attempt.Definition.Workspace
		}
		key := snapshot.Issue
		if workspace != "issue" {
			key += "/" + attempt.TaskKey
		}
		want = &report.Placement{Workspace: workspace, PlaceKey: key}
	}
	for _, other := range held {
		if other.TaskLaunch == launch.TaskLaunch || other.ProcessGeneration != c.Generation {
			continue
		}
		live := boundTaskPlacement(snapshot, other.TaskLaunch)
		return other, live != nil && (live.Workspace != want.Workspace || live.PlaceKey != want.PlaceKey)
	}
	return store.SavedTaskLaunch{}, false
}

func boundTaskPlacement(snapshot dispatch.WorkflowSnapshot, launch claim.TaskLaunch) *report.Placement {
	a, found := taskAttemptOf(snapshot, launch.Attempt)
	if !found {
		return nil
	}
	for _, l := range a.Launches {
		if l.Number == launch.Launch {
			return l.Placement
		}
	}
	return nil
}

func openingPullForDefaultCheck(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt) *report.ResultPullRequest {
	definition := attempt.Definition
	plan := snapshot.Plan
	if snapshot.OpeningPullRequest == nil || plan == nil || plan.Source != "default" || attempt.PlanID != plan.ID ||
		definition.PullRequest != 0 || definition.Repository != "" || definition.Type == "production" {
		return nil
	}
	switch {
	case definition.Role == "tester", definition.Role == "reviewer", definition.Role == "acceptance",
		definition.Type == "testing", definition.Type == "review", definition.Type == "reviewing":
	default:
		return nil
	}
	if slices.ContainsFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool {
		return task.Role == "implementer" || task.Role == "joiner" || task.Type == "implementation" || task.Type == "joining"
	}) {
		return nil
	}
	return snapshot.OpeningPullRequest
}

func taskLaunchPull(snapshot dispatch.WorkflowSnapshot, repository string, number int) *dispatch.WorkflowPull {
	if number == 0 {
		return nil
	}
	for i := range snapshot.PullRequests {
		pull := &snapshot.PullRequests[i]
		if pull.Number == number && strings.EqualFold(pull.Repository, repository) {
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
	closed, err := client.CloseTaskRelease(ctx, snapshot.Issue, slot.Key, dispatch.TaskReleaseClose{TeamRun: team, Attempt: slot.Attempt})
	if taskCustodyRefusal(err) {
		return nil
	}
	if err != nil || closed.ClosedAt == nil {
		return err
	}
	local, err := w.bootStore.TaskLaunches(ctx, snapshot.Issue, slot.Key)
	if err != nil {
		return err
	}
	for _, launch := range local {
		if err := w.endReleasedTaskLaunch(ctx, launch); err != nil {
			return err
		}
	}
	proof := make([]dispatch.TaskLaunchEnd, 0, len(closed.Launches))
	for _, ended := range closed.Launches {
		if !slices.ContainsFunc(local, func(l store.SavedTaskLaunch) bool { return l.Attempt == ended.Attempt && l.Launch == ended.Number }) {
			return fmt.Errorf("release %s has no local process proof for attempt %s launch %d", closed.ReleaseID, ended.Attempt, ended.Number)
		}
		proof = append(proof, ended)
	}
	_, err = client.OpenTaskRelease(ctx, snapshot.Issue, slot.Key, dispatch.TaskReleaseOpen{
		TeamRun: team, ReleaseID: closed.ReleaseID, Ended: proof,
	})
	if taskCustodyRefusal(err) {
		return nil
	}
	return err
}

func (w *workflowRuntime) endReleasedTaskLaunch(ctx context.Context, launch store.SavedTaskLaunch) error {
	sup := w.outbox.supervisor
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
	if launch.EndedAt != nil {
		return nil
	}
	if launch.ProcessGeneration == 0 {
		return w.bootStore.EndUnstartedTaskLaunch(ctx, launch)
	}
	if launch.ProcessLocator != nil && (!exists || m.View().Claim.Locator == nil || m.View().Claim.Generation != launch.ProcessGeneration) {
		runner := sup.deps.Runtime
		observed, err := runner.Probe(ctx, *launch.ProcessLocator)
		if err != nil {
			return err
		}
		if observed.Kind != runtime.Gone && observed.Kind != runtime.NotRecordedProcess {
			if err := runner.Suspend(ctx, *launch.ProcessLocator); err != nil {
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
	if c := m.View().Claim; c.State == supervise.StateLaunchUncertain || c.State == supervise.StateFailed && c.Locator == nil {
		s := supervision{supervisor: sup, runtime: sup.deps.Runtime}
		if _, err := s.recoverUnfinishedTaskProcess(ctx, m); err != nil {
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
