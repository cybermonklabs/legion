package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type closedProjectTasks struct {
	issue  string
	team   string
	client dispatch.TaskWorkflowClient
	tasks  []dispatch.TaskRelease
}

type heldTaskRelease struct {
	pod     *releasePod
	custody closedProjectTasks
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

func (r *projectReleaser) closeIssueTasks(ctx context.Context, run *releaseRun, issue string) (closedProjectTasks, error) {
	closed := closedProjectTasks{issue: issue}
	w := r.taskWorkflow
	if issue == "" || w == nil {
		return closed, nil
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
	closed.team, closed.client = team, client
	for _, slot := range snapshot.Tasks {
		if slot.TeamRun != team || slot.Attempt == "" || slot.Cancelled {
			continue
		}
		id := taskReleaseID("project", run.id, issue, issue, slot)
		receipt, owned, err := closeOwnedTaskGrant(ctx, client, issue, slot, id)
		if err != nil {
			return closed, fmt.Errorf("close Dispatch task %s of %s: %w", slot.Key, issue, err)
		}
		if owned {
			closed.tasks = append(closed.tasks, receipt)
			if err := w.recoverProjectTaskLocators(ctx, issue, slot.Key, team); err != nil {
				return closed, fmt.Errorf("recover the process of Dispatch task %s of %s before ending its claim: %w", slot.Key, issue, err)
			}
		}
	}
	return closed, nil
}

func (w *workflowRuntime) recoverProjectTaskLocators(ctx context.Context, issue, task, team string) error {
	launches, err := w.bootStore.TaskLaunches(ctx, issue, task)
	if err != nil {
		return err
	}
	for _, launch := range launches {
		if launch.TeamRun != team || launch.EndedAt != nil ||
			launch.ProcessGeneration == 0 || launch.ProcessLocator != nil || isOutsideTaskLaunch(launch) {
			continue
		}
		if err := w.recoverProjectTaskLocator(ctx, launch); err != nil {
			return err
		}
	}
	return nil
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

func (r *projectReleaser) openIssueTasks(ctx context.Context, closed closedProjectTasks) error {
	for _, receipt := range closed.tasks {
		if err := r.taskWorkflow.openTaskGrant(ctx, closed.client, closed.issue, closed.team, receipt); err != nil {
			return fmt.Errorf("open Dispatch task %s of %s: %w", receipt.Task, closed.issue, err)
		}
	}
	return nil
}

// resumeProjectTaskReleases opens each task a project release closed and left closed, when the daemon that
// ran the release ended before it opened them and the boot ended the release (R64: restart sees the current
// completion even if its notice was missed). It answers whether it opened any, so the caller applies what
// Dispatch holds after the open, not the snapshot that shows the task closed. A close or open Dispatch
// refuses (409, 404) is custody this daemon no longer holds: it opens nothing, leaves the task there and
// records that it does (leaveClosed), so no delivery waits for a start from it.
func (w *workflowRuntime) resumeProjectTaskReleases(ctx context.Context, client dispatch.TaskWorkflowClient, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	if w.releaseStopped == nil || len(w.releaseStopped.projectReleaseIDs) == 0 {
		return false, nil
	}
	var opened bool
	for _, slot := range snapshot.Tasks {
		if slot.ClosedAt == nil || slot.Attempt == "" || slot.Cancelled || !w.closedByProjectRelease(snapshot.Issue, slot, slot.ReleaseID) {
			continue
		}
		team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
		if err != nil {
			return opened, err
		}
		if team == "" || team != slot.TeamRun {
			continue
		}
		receipt, owned, err := closeOwnedTaskGrant(ctx, client, snapshot.Issue, slot, slot.ReleaseID)
		if taskCustodyRefusal(err) || err == nil && !owned {
			w.releaseStopped.leaveClosed(slot.ReleaseID)
			continue
		}
		if err != nil {
			return opened, err
		}
		err = w.openTaskGrant(ctx, client, snapshot.Issue, team, receipt)
		if taskCustodyRefusal(err) {
			w.releaseStopped.leaveClosed(slot.ReleaseID)
			continue
		}
		if err != nil {
			return opened, err
		}
		opened = true
	}
	return opened, nil
}

// closedByProjectRelease reports whether releaseID is the ID a project release the boot ended closed the
// slot's attempt under (taskReleaseID). Dispatch keeps that ID on the slot across the open and the next
// take.
func (w *workflowRuntime) closedByProjectRelease(issue string, slot dispatch.WorkflowTaskSlot, releaseID string) bool {
	return w.releaseStopped != nil && releaseID != "" && slices.ContainsFunc(w.releaseStopped.projectReleaseIDs, func(id int64) bool {
		return taskReleaseID("project", id, issue, issue, slot) == releaseID
	})
}

// projectReleaseRetake reports whether attempt is the take that follows a project release's close and open
// of the slot's attempt before it: the same task again, not a new one.
func (w *workflowRuntime) projectReleaseRetake(snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) bool {
	previous, found := taskAttemptOf(snapshot, attempt.Previous)
	return found && previous.TaskKey == slot.Key && w.closedByProjectRelease(snapshot.Issue,
		dispatch.WorkflowTaskSlot{Key: slot.Key, TeamRun: previous.TeamRun, Attempt: previous.ID}, slot.ReleaseID)
}

func (r *projectReleaser) stopClaims(ctx context.Context, run *releaseRun, issue string, tokens []claim.Token, reason string) (map[claim.Token]string, error) {
	var pending map[claim.Token]string
	err := r.inTaskIssueOrder(ctx, issue, func(ctx context.Context) error {
		closed, err := r.closeIssueTasks(ctx, run, issue)
		if err != nil {
			return err
		}
		refused := r.endClaims(ctx, run, tokens, supervise.RequestEnd{ProjectRelease: true, Reason: reason}, newRefusals())
		pending = r.awaitSettled(ctx, tokens, stopSettled, r.stopDeadline(run), refused)
		if len(pending) != 0 {
			return nil
		}
		return r.openIssueTasks(ctx, closed)
	})
	return pending, err
}

func (r *projectReleaser) settleHeldTaskReleases(ctx context.Context, run *releaseRun, pending map[claim.Token]string) {
	for _, held := range run.heldTasks {
		if slices.ContainsFunc(held.pod.stop, func(c store.ProjectReleaseClaim) bool { return pending[c.Token] != "" }) {
			continue
		}
		if err := r.inTaskIssueOrder(ctx, held.custody.issue, func(ctx context.Context) error {
			return r.openIssueTasks(ctx, held.custody)
		}); err != nil {
			run.mu.Lock()
			why := run.result.Sandboxes[held.pod.line].Reason
			run.mu.Unlock()
			r.recordLeftPod(ctx, run, held.pod, why+reasonSeparator+r.keepWhole(err.Error(), "release", run.id, "sandbox", held.pod.sandbox.Name))
		}
	}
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
	request.Claim, request.CutsTurn = token, true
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

// bootLeaves answers which claims the project release stopped the next boot leaves stopped. On the task
// path the boot starts a claim of a workflow issue only through its task reconcile, so those claims are
// read from current Dispatch facts (taskBootStarts); a claim with no issue, or of an issue out of the
// workflow, is read from the issue's records.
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
	var onTasks []store.ProjectReleaseClaim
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
			case record.InWorkflow(issue) && r.taskBootStarts != nil:
				onTasks = append(onTasks, c)
			case record.InWorkflow(issue):
				if _, runs := running[issue.Tree]; !runs {
					leaves[c.Token] = true
					continue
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
	starts := map[string]map[claim.Token]bool{}
	for _, c := range onTasks {
		of, read := starts[c.Issue]
		if !read {
			var err error
			if of, err = r.taskBootStarts(ctx, c.Issue); err != nil {
				return nil, fmt.Errorf("read which claims of %s the next boot's task reconcile starts: %w", c.Issue, err)
			}
			starts[c.Issue] = of
		}
		leaves[c.Token] = !of[c.Token]
	}
	return leaves, nil
}

// taskBootStarts answers which claims of a workflow issue the boot's task reconcile starts, from current
// Dispatch facts and the decision that reconcile makes (taskgraph.Decide): each task it launches starts the
// worker that runs it, unless the task's attempt has its report. Nothing else on the task path starts a
// claim a project release stopped, so a release by itself starts nothing (Envoy ebfa6d47). A project
// release's claim lines and the deliveries that wait for those starts both read it.
func (w *workflowRuntime) taskBootStarts(ctx context.Context, issue string) (map[claim.Token]bool, error) {
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return nil, fmt.Errorf("the daemon cannot read Dispatch task custody for %s", issue)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, issue)
	if dispatch.Missing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Dispatch task custody for %s: %w", issue, err)
	}
	local, err := w.readLocalTaskIssueFacts(ctx, issue)
	if err != nil {
		return nil, err
	}
	team, err := w.bootStore.TaskTeamRun(ctx, issue)
	if err != nil {
		return nil, err
	}
	snapshot.Tasks = slices.Clone(snapshot.Tasks)
	for i, slot := range snapshot.Tasks {
		// A task a release closed and left closed, which the boot opens again (resumeProjectTaskReleases),
		// is read as Dispatch holds it after that open: ready to take unless its attempt has its report. One
		// the boot left closed, its custody lost, stays as Dispatch shows it.
		if slot.ClosedAt == nil || slot.Attempt == "" || slot.Cancelled || team == "" || slot.TeamRun != team ||
			!w.closedByProjectRelease(issue, slot, slot.ReleaseID) || w.releaseStopped.closedForGood(slot.ReleaseID) {
			continue
		}
		closed, found := taskAttemptOf(snapshot, slot.Attempt)
		slot.ClosedAt, slot.Attempt, slot.TeamRun, slot.LaunchReady = nil, "", "", false
		slot.Ready = found && closed.Report == nil
		snapshot.Tasks[i] = slot
	}
	facts, slots, _ := taskGraphInputs(snapshot, local, team, w.clockNow())
	starts := map[claim.Token]bool{}
	for _, action := range taskgraph.Decide(facts) {
		if action.Kind != taskgraph.Launch {
			continue
		}
		worker, starting, err := w.taskBootWorker(ctx, snapshot, slots[action.Task], team)
		if err != nil {
			return nil, err
		}
		if starting {
			starts[worker] = true
		}
	}
	return starts, nil
}

// taskBootWorker answers the worker a launch of the slot starts, as launchSelectedTask and runSelectedTask
// choose it for a task of the issue's own team: a slot ready to take starts its next attempt, which follows
// the attempt before it; a slot this team holds starts the worker of its attempt's latest launch, or of
// the attempt, unless the attempt has its report.
func (w *workflowRuntime) taskBootWorker(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, team string) (claim.Token, bool, error) {
	var attempt dispatch.WorkflowAttempt
	switch {
	case slot.Ready && snapshot.Plan != nil:
		task := slices.IndexFunc(snapshot.Plan.Tasks, func(t dispatch.WorkflowTask) bool { return t.ID == slot.ID })
		if task < 0 {
			return "", false, nil
		}
		attempt = dispatch.WorkflowAttempt{TaskKey: slot.Key, PlanID: snapshot.Plan.ID, Definition: snapshot.Plan.Tasks[task],
			Previous: lastTaskAttempt(snapshot, slot.Key)}
	case slot.LaunchReady && slot.Attempt != "" && team != "" && slot.TeamRun == team:
		held, found := taskAttemptOf(snapshot, slot.Attempt)
		if !found || held.Report != nil || held.TeamIssue != "" && held.TeamIssue != snapshot.Issue {
			return "", false, nil
		}
		launch, found, err := w.bootStore.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, held.ID)
		if err != nil || found {
			return launch.Claim, err == nil, err
		}
		attempt = held
	default:
		return "", false, nil
	}
	worker, err := claim.AgentToken(w.projectID, snapshot.Issue, claim.Agent(taskWorkerName(taskAgentKey(snapshot, attempt))))
	return worker, err == nil, err
}

// lastTaskAttempt answers the slot's newest attempt: the one no other attempt of the slot follows.
func lastTaskAttempt(snapshot dispatch.WorkflowSnapshot, key string) string {
	var last string
	for _, a := range snapshot.Attempts {
		if a.TaskKey == key && !slices.ContainsFunc(snapshot.Attempts, func(b dispatch.WorkflowAttempt) bool {
			return b.TaskKey == key && b.Previous == a.ID
		}) {
			last = a.ID
		}
	}
	return last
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
