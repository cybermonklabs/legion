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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type closedProjectTasks struct {
	issue     string
	team      string
	client    dispatch.TaskWorkflowClient
	tasks     []dispatch.TaskRelease
	issueOpen bool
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
	closed.team, closed.client, closed.issueOpen = team, client, snapshot.Open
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
	clearLaunch := func(ctx context.Context, _ claim.Token, generation uint64) error {
		return w.bootStore.ClearUnstartedTaskProcess(ctx, launch, generation)
	}
	if settled, err := machine.SettleCutStart(ctx, launch.ProcessGeneration, clearLaunch); settled || err != nil {
		return err
	}
	_, tmuxStart := sup.deps.Runtime.(runtime.TaskProcessStartFencer)
	if !held.UnfinishedLaunch() && !supervise.IsGone(held.State) && !taskProcessSearchOwed(held, []store.SavedTaskLaunch{launch}, tmuxStart) {
		return fmt.Errorf("claim %s has no exact process evidence for launch %d", launch.Claim, launch.Launch)
	}
	s := supervision{supervisor: sup, runtime: sup.deps.Runtime}
	exact, err := s.recoverUnfinishedTaskProcess(ctx, machine, true)
	if err != nil {
		return err
	}
	if !exact {
		return store.ErrTaskCustodyChanged
	}
	return nil
}

func readScopeEnd(ctx context.Context, rt runtime.Runtime, loc *runtime.Locator, generation uint64) (runtime.ExecutionScopeEndKind, error) {
	reader, ok := rt.(runtime.ExecutionScopeEndReader)
	if loc == nil || !ok {
		return "", nil
	}
	return reader.ExecutionScopeEnd(ctx, *loc, generation)
}

func (s *supervisor) settleAvailableScopeEnd(ctx context.Context, rt runtime.Runtime, scope runtime.ExecutionScope) (bool, error) {
	kind, err := readScopeEnd(ctx, rt, scope.Locator, scope.Generation)
	if err != nil {
		return false, wait.Errorf("read the end of %s generation %d: %w", scope.Claim, scope.Generation, err)
	}
	if kind == "" {
		return false, nil
	}
	err = s.store.ResolveExecutionScope(ctx, scope.End(kind, s.deps.Clock.Now()))
	return err == nil, err
}

func (s *supervisor) requireScopeEnds(ctx context.Context, rt runtime.Runtime, read func() ([]runtime.ExecutionScope, error),
	applies func(runtime.ExecutionScope) bool) error {
	if s.store == nil {
		return nil
	}
	scopes, err := read()
	if err != nil {
		return err
	}
	resolved := false
	for _, scope := range scopes {
		if applies != nil && !applies(scope) {
			continue
		}
		settled, err := s.settleAvailableScopeEnd(ctx, rt, scope)
		if err != nil {
			return err
		}
		if !settled {
			return wait.Errorf("the runtime has not confirmed the stop of %s generation %d", scope.Claim, scope.Generation)
		}
		resolved = true
	}
	if resolved {
		current, err := read()
		if err != nil {
			return err
		}
		for _, scope := range current {
			if applies == nil || applies(scope) {
				return wait.Errorf("the runtime has not confirmed the stop of %s generation %d", scope.Claim, scope.Generation)
			}
		}
	}
	return nil
}

func (s *supervisor) requireClaimScopeEnds(ctx context.Context, token claim.Token, tree string) error {
	return s.requireScopeEnds(ctx, s.deps.Runtime, func() ([]runtime.ExecutionScope, error) {
		return s.store.UnresolvedClaimScopes(ctx, token)
	}, func(scope runtime.ExecutionScope) bool { return tree == "" || scope.Tree == tree })
}

func (s *supervisor) requireIssueScopeEnds(ctx context.Context, issue string, rt runtime.Runtime, applies func(runtime.ExecutionScope) bool) error {
	return s.requireScopeEnds(ctx, rt, func() ([]runtime.ExecutionScope, error) {
		return s.store.UnresolvedIssueScopes(ctx, s.project, issue)
	}, applies)
}

func (w *workflowRuntime) openProjectTaskGrant(ctx context.Context, client dispatch.TaskWorkflowClient, issue, team string, closed dispatch.TaskRelease, issueOpen bool) error {
	if closed.Launches == nil {
		return fmt.Errorf("release %s returned no confirmed-launch census", closed.ReleaseID)
	}
	if _, err := w.endTaskGrant(ctx, issue, closed.Task, team); err != nil {
		return err
	}
	s := w.outbox.supervisor
	if err := s.requireIssueScopeEnds(ctx, issue, s.deps.Runtime, nil); err != nil {
		return err
	}
	return w.openEndedTaskGrant(ctx, client, issue, team, closed, issueOpen)
}

func (r *projectReleaser) openIssueTasks(ctx context.Context, closed closedProjectTasks) error {
	for _, receipt := range closed.tasks {
		if err := r.taskWorkflow.openProjectTaskGrant(ctx, closed.client, closed.issue, closed.team, receipt, closed.issueOpen); err != nil {
			return fmt.Errorf("open Dispatch task %s of %s: %w", receipt.Task, closed.issue, err)
		}
	}
	return nil
}

// releaseEnded lets the starts a project release held go once its pause ends: the outbox's held
// start rows become due, and each issue's task work is read again unless the caller reads the
// roster itself. The supervisor's machines get their held tasks from the mark's own unmarked.
func (w *workflowRuntime) releaseEnded(ctx context.Context, roster bool) {
	if r := w.outboxWake.Load(); r != nil {
		r.expediteReleaseHeldStarts(ctx)
	}
	if roster && w.taskIssues != nil {
		w.taskIssues.requestRoster()
	}
}

// recoverReleaseEnd ends this process's release pause when the store holds that release's finish
// but its notice (projectReleaser.completed) never ran. A newer release, or the same one still
// running, keeps the pause.
func (w *workflowRuntime) recoverReleaseEnd(ctx context.Context) error {
	id, held := w.releaseMark.episode()
	if !held || w.bootStore == nil {
		return nil
	}
	release, found, err := w.bootStore.ReadProjectRelease(ctx, w.projectID)
	if err != nil {
		return fmt.Errorf("read whether release %d finished: %w", id, err)
	}
	if !found || release.ID != id || release.Runs() || !w.releaseMark.complete(id) {
		return nil
	}
	if w.log != nil {
		w.log.Info("project release: the store holds the finish of the release whose pause this process kept; the starts it held go now", "release", id)
	}
	w.releaseEnded(ctx, false)
	return nil
}

func (w *workflowRuntime) resumeProjectTaskReleases(ctx context.Context, client dispatch.TaskWorkflowClient, snapshot dispatch.WorkflowSnapshot) error {
	if w.releaseStopped == nil || len(w.releaseStopped.projectReleaseIDs) == 0 {
		return nil
	}
	for _, slot := range snapshot.Tasks {
		if slot.ClosedAt == nil || slot.ReleaseID == "" || slot.Attempt == "" || slot.Cancelled {
			continue
		}
		if !slices.ContainsFunc(w.releaseStopped.projectReleaseIDs, func(id int64) bool {
			return taskReleaseID("project", id, snapshot.Issue, snapshot.Issue, slot) == slot.ReleaseID
		}) {
			continue
		}
		team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
		if err != nil {
			return err
		}
		if team == "" || team != slot.TeamRun {
			continue
		}
		receipt, owned, err := closeOwnedTaskGrant(ctx, client, snapshot.Issue, slot, slot.ReleaseID)
		if taskCustodyRefusal(err) {
			continue
		}
		if err != nil {
			return err
		}
		if owned {
			if err := w.openProjectTaskGrant(ctx, client, snapshot.Issue, team, receipt, snapshot.Open); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *projectReleaser) stopClaims(ctx context.Context, run *releaseRun, issue string, tokens []claim.Token, reason string) (map[claim.Token]string, error) {
	r.cutStartsShort(run, tokens, reason)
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
		if issue == "" {
			controller := claim.ControllerToken(r.project)
			if err := r.machines.requireClaimScopeEnds(ctx, controller, ""); err != nil {
				pending = map[claim.Token]string{controller: err.Error()}
			}
			return nil
		}
		if len(closed.tasks) == 0 {
			return r.machines.requireIssueScopeEnds(ctx, issue, r.machines.deps.Runtime, nil)
		}
		return r.openIssueTasks(ctx, closed)
	})
	return pending, err
}

func (r *projectReleaser) cutStartsShort(run *releaseRun, tokens []claim.Token, reason string) {
	for _, c := range run.stop {
		if !slices.Contains(tokens, c.Token) {
			continue
		}
		m, ok := r.machines.Machine(c.Token)
		if !ok {
			continue
		}
		attempt, cut := m.CutStartShort(c.Generation, reason)
		if !cut {
			continue
		}
		run.mu.Lock()
		if run.cutStarts == nil {
			run.cutStarts = map[claim.Token]string{}
		}
		run.cutStarts[c.Token] = attempt
		run.mu.Unlock()
		r.log.Info("project release: cut short the start in flight of a claim it stops, so the issue's task order reaches its stop",
			"release", run.id, "claim", c.Token, "generation", c.Generation, "reason", reason)
	}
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
		each := request
		run.mu.Lock()
		each.StartAttempt = run.cutStarts[token]
		run.mu.Unlock()
		go r.endClaim(pg.Worker(ctx, pg.ClassSupervise), m, token, each, refused)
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
			v := m.View().Claim
			v.UnresolvedExecutionScopes = false
			if settledBy(v) {
				settled = append(settled, v)
			} else {
				unsettled[token] = v
			}
		}
		if len(unsettled) == 0 || last {
			for _, c := range settled {
				standing := claimStanding(c)
				if why := r.storedStopRefusal(ctx, c.Token, settledBy); why != "" {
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
	if err := r.machines.requireClaimScopeEnds(ctx, token, ""); err != nil {
		return err.Error()
	}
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
	return (c.State == supervise.StateQueued || supervise.IsGone(c.State)) && !c.UnresolvedExecutionScopes
}

func heldSettled(c supervise.Claim) bool {
	return stopSettled(c) && (c.State != supervise.StateQueued || !c.ProjectReleaseStopped)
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
		line.BootStarts = c.ProjectReleased() && !c.UnresolvedExecutionScopes && !leaves[line.Token]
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
	acceptanceArchitects := map[claim.Token]record.Issue{}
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
				left, err := workflow.LeftToTaskRestart(ctx, r.records, tx, issue, c.Role)
				if err != nil {
					return err
				}
				leaves[c.Token] = left
				if !left && record.HeldAcceptanceArchitect(issue, c.Role) {
					acceptanceArchitects[c.Token] = issue
				}
			default:
				start, err := workflow.OutOfWorkflowStartOf(ctx, r.records, tx, issue, c.Token, r.now())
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
	for token, issue := range acceptanceArchitects {
		active, err := acceptanceArchitectInWorkflow(ctx, r.dispatch, issue)
		if err != nil {
			return nil, err
		}
		leaves[token] = !active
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
