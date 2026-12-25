package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) launchSelectedTask(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) error {
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return errors.New("the daemon cannot take or confirm a task in Dispatch")
	}
	if allowed, err := w.taskLaunchAllowed(ctx); !allowed || err != nil {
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

func (w *workflowRuntime) taskLaunchAllowed(ctx context.Context) (bool, error) {
	if w.releaseMark.held() {
		return false, nil
	}
	release, found, err := w.bootStore.ReadProjectRelease(ctx, w.projectID)
	if err != nil || found && release.EndedAt.IsZero() {
		return false, err
	}
	_, paused, err := w.bootStore.OpenPause(ctx, w.dispatchProject)
	return !paused && err == nil, err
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
			if err := w.bootStore.RecordTaskProcessExit(ctx, launch); err != nil {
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
		reports, ok := w.dispatch.(dispatch.RunReports)
		if !ok {
			return errors.New("the daemon cannot retire the task's ended launch in Dispatch")
		}
		retirement, err := reports.RetireReportLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch)
		if err != nil && !dispatch.Missing(err) {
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
		if live, elsewhere := liveLaunchElsewhere(held, c, launch, snapshot.Issue, attempt); elsewhere {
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
	if err := w.bootStore.RecordTaskConfirmation(ctx, launch, *confirmed.Placement, binding.Session); err != nil {
		return err
	}
	if binding.Session != "" {
		if err := w.bootStore.BindTaskProcess(ctx, launch, c.Generation); err != nil {
			return err
		}
		if allowed, err := w.taskLaunchAllowed(ctx); !allowed || err != nil {
			return err
		}
		return m.Handle(ctx, supervise.RequestDeliver{Claim: worker, ID: launch.BindingID,
			Task: taskLaunchText(snapshot, attempt, launch, *confirmed.Placement), PlanTask: slot.Key,
			TaskLaunch: &launch.TaskLaunch, TaskLaunchProof: launch.TaskLaunchProof})
	}
	if launch.ProcessGeneration != 0 || c.Locator != nil && c.ProcessEndedAt().IsZero() {
		return nil
	}
	start := withTaskLaunch(ctx, taskLaunchSpec{Task: launch.Task, Definition: attempt.Definition, Placement: *confirmed.Placement, Snapshot: snapshot})
	binding.Repository, binding.Revision, binding.PullRequest = confirmed.Placement.Repository, confirmed.Placement.Revision, confirmed.Placement.PullRequest
	return m.StartTaskProcess(start, func(ctx context.Context, generation uint64) error {
		current, err := client.ConfirmTaskLaunch(ctx, launch.Issue, launch.Attempt, launch.Launch, binding)
		if err != nil {
			return err
		}
		if current.Placement == nil || *current.Placement != *confirmed.Placement {
			return store.ErrTaskCustodyChanged
		}
		if allowed, err := w.taskLaunchAllowed(ctx); !allowed || err != nil {
			return errors.Join(err, runtime.ErrProjectReleased)
		}
		return w.bootStore.BindTaskProcess(ctx, launch, generation)
	})
}

func taskLaunchBinding(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, slot dispatch.WorkflowTaskSlot, saved store.SavedTaskLaunch, agent string) report.Binding {
	b := report.Binding{TeamRun: saved.TeamRun, BindingID: saved.BindingID, ReadinessRevision: slot.ReadinessRevision, AgentKey: agent}
	if p := saved.Placement; p != nil {
		b.Repository, b.Revision, b.PullRequest = p.Repository, p.Revision, p.PullRequest
		return b
	}
	b.Repository, b.PullRequest = attempt.Definition.Repository, attempt.Definition.PullRequest
	if b.Repository == "" && snapshot.Repository != nil {
		b.Repository = *snapshot.Repository
	}
	for _, pull := range snapshot.PullRequests {
		if b.PullRequest == pull.Number && strings.EqualFold(b.Repository, pull.Repository) {
			b.Revision = pull.Head
			if attempt.Definition.Type == "production" {
				b.Revision = pull.Merge
			}
			return b
		}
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
// rather than going to that session. A launch with no binding yet takes the place Dispatch binds
// an attempt's first launch to: its frozen definition's workspace, absent being the issue's copy.
func liveLaunchElsewhere(held []store.SavedTaskLaunch, c supervise.Claim, launch store.SavedTaskLaunch, issue string, attempt dispatch.WorkflowAttempt) (store.SavedTaskLaunch, bool) {
	want := launch.Placement
	if want == nil {
		workspace := "issue"
		if attempt.Definition.Workspace != nil {
			workspace = *attempt.Definition.Workspace
		}
		key := issue
		if workspace != "issue" {
			key += "/" + attempt.TaskKey
		}
		want = &report.Placement{Workspace: workspace, PlaceKey: key}
	}
	for _, other := range held {
		if other.TaskLaunch != launch.TaskLaunch && other.ProcessGeneration == c.Generation && other.Placement != nil {
			return other, other.Placement.Workspace != want.Workspace || other.Placement.PlaceKey != want.PlaceKey
		}
	}
	return store.SavedTaskLaunch{}, false
}

func taskLaunchText(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch, p report.Placement) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Work on task %s of %s as %s.", launch.Task, launch.Issue, attempt.Definition.Role)
	if p.Revision != "" {
		fmt.Fprintf(&text, "\n\nUse %s at revision %s.", p.Repository, p.Revision)
	}
	if place, err := taskPlace(p, launch.Task, attempt.Definition, launch.Issue); err == nil && place.OwnCopy() {
		fmt.Fprintf(&text, "\n\nWorking copy: your own, on branch %s; your process starts in it.", place.Branch)
	}
	if p.PullRequest != 0 {
		fmt.Fprintf(&text, "\n\nAssigned pull request: %s#%d.", p.Repository, p.PullRequest)
	}
	for _, input := range attempt.Inputs {
		if a, found := taskAttemptOf(snapshot, input.Attempt); found && a.Report != nil {
			fmt.Fprintf(&text, "\n\nInput %s at %s: %s\n%s", a.TaskKey, a.Report.Commit, a.Report.Summary, a.Report.Body)
		}
	}
	at := phase.Phase("step")
	switch claim.Role(attempt.Definition.Role) {
	case claim.RolePlanner:
		at = phase.Phase("planning")
	case claim.RoleImplementer, "joiner":
		at = phase.Implementing
	case claim.RoleTester:
		at = phase.Testing
	case claim.RoleReviewer:
		at = phase.Reviewing
	}
	identity := reportTaskIdentity{Run: launch.Attempt, Launch: launch.Launch, BindingID: launch.BindingID,
		reportTaskContext: reportTaskContext{Phase: at}}
	encoded, _ := json.Marshal(identity)
	fmt.Fprintf(&text, "\n\nTask report identity: %s", encoded)
	return text.String()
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
