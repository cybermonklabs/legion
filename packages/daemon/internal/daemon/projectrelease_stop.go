package daemon

import (
	"cmp"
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
	clearLaunch := func(ctx context.Context, _ claim.Token, generation uint64) error {
		return w.bootStore.ClearUnstartedTaskProcess(ctx, launch, generation)
	}
	if settled, err := machine.SettleCutStart(ctx, launch.ProcessGeneration, clearLaunch); settled || err != nil {
		return err
	}
	if !held.UnfinishedLaunch() && held.State != supervise.StateFailed && !taskProcessSearchOwed(held, []store.SavedTaskLaunch{launch}) {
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
			if err := w.openTaskGrant(ctx, client, snapshot.Issue, team, receipt); err != nil {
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
	var forecast bootForecast
	var claimsErr error
	err := r.tryBounded(ctx, r.retry, "project release: read the claims, or which of them the next boot starts, at its end; reading them again", func() error {
		claims, claimsErr = r.store.IssuesClaims(ctx, r.project, issues)
		if claimsErr != nil || r.bootLeaves == nil {
			return claimsErr
		}
		var forecastErr error
		forecast, forecastErr = r.bootLeaves(ctx, run.stop)
		return forecastErr
	}, "release", run.id)
	var unread string
	if err != nil {
		r.log.Error("project release: read the claims, or which of them the next boot starts, at its end", "release", run.id, "error", err)
		unread = "how it stands is not known: the release could not read the claims, or which of them the next boot starts, at its end: " +
			err.Error()
	}
	stored := map[claim.Token]supervise.Claim{}
	for _, c := range claims {
		stored[c.Token] = c
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	for i := range run.result.Claims {
		line := &run.result.Claims[i]
		if claimsErr != nil {
			line.Detail, line.Ended, line.BootStarts = storetext.FarSideError(unread), "", false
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
		if !c.ProjectReleased() {
			line.BootStarts = false
			continue
		}
		starts, unknown := forecast.starts(line.Token)
		if err != nil {
			starts, unknown = false, "the release could not read whether the next boot starts it: "+err.Error()
		}
		line.BootStarts, line.BootStartUnknown = starts, unknown != ""
		if unknown != "" {
			// The line keeps what explains how the claim ended, and adds what the forecast could not tell.
			line.Detail = storetext.FarSideError(strings.Join(slices.DeleteFunc([]string{detail, unknown}, func(s string) bool { return s == "" }), "; "))
		}
	}
}

// bootForecast is the release's forecast of the next boot: the claims it stopped that the boot leaves stopped, and
// the claims whose start the boot cannot tell before Dispatch decides it, with the reason.
type bootForecast struct {
	leaves  map[claim.Token]bool
	unknown map[claim.Token]string
}

// starts says whether the forecast has the next boot start the claim, or why it cannot tell.
func (f bootForecast) starts(token claim.Token) (bool, string) {
	if why, ok := f.unknown[token]; ok {
		return false, why
	}
	return !f.leaves[token], ""
}

func (r *outbox) bootLeaves(ctx context.Context, stop []store.ProjectReleaseClaim) (bootForecast, error) {
	forecast := bootForecast{leaves: map[claim.Token]bool{}, unknown: map[claim.Token]string{}}
	keys := make([]string, 0, len(stop))
	var architects []claim.Token
	for _, c := range stop {
		if c.Issue != "" {
			keys = append(keys, c.Issue)
		}
		if claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
			architects = append(architects, c.Token)
		}
	}
	if len(keys) == 0 {
		return forecast, nil
	}
	slices.Sort(keys)
	type releasedRoot struct {
		issue    record.Issue
		released *record.RoleClaim
		route    releasedArchitectRoute
	}
	roots := map[claim.Token]releasedRoot{}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := record.ReadIssuesAndTreeRoots(ctx, tx, r.records, r.dispatchProject, keys)
		if err != nil {
			return err
		}
		running, err := record.ReadRunningRoots(ctx, tx, r.records, r.dispatchProject, slices.Collect(maps.Values(issues)), r.gatedSteps)
		if err != nil {
			return err
		}
		held, err := r.records.RoleClaims(ctx, tx, architects)
		if err != nil {
			return err
		}
		for _, c := range stop {
			if c.Issue == "" {
				continue
			}
			issue, ok := issues[c.Issue]
			_, runs := running[issue.Tree]
			switch {
			case !ok:
				forecast.leaves[c.Token] = true
			case record.InWorkflow(issue) && claim.IsTreeArchitect(c.Role, issue.Key, issue.Tree):
				// The decision the message wait makes too (releasedArchitectStartComes).
				released := releasedAsTheReleaseLeavesIt(held[c.Token])
				route, err := releasedArchitectRouteTx(ctx, tx, issue, runs, c.Token, released, false)
				if err != nil {
					return err
				}
				if route == releasedArchitectLeft {
					forecast.leaves[c.Token] = true
					continue
				}
				roots[c.Token] = releasedRoot{issue: issue, released: released, route: route}
			case record.InWorkflow(issue):
				if !runs {
					forecast.leaves[c.Token] = true
					continue
				}
				left, err := workflow.LeftToTaskRestart(ctx, r.records, tx, issue, c.Role)
				if err != nil {
					return err
				}
				forecast.leaves[c.Token] = left
			default:
				start, err := workflow.OutOfWorkflowStartOf(ctx, r.records, tx, issue, c.Token, c.Role, r.now())
				if err != nil {
					return err
				}
				forecast.leaves[c.Token] = !start.Starts()
			}
		}
		return nil
	}); err != nil {
		return bootForecast{}, fmt.Errorf("read which claims the project release stopped the next boot leaves stopped: %w", err)
	}
	for token, root := range roots {
		waits, err := r.taskImportHoldsStart(ctx, token)
		if err != nil {
			return bootForecast{}, err
		}
		if waits != "" {
			forecast.unknown[token], forecast.leaves[token] = waits, true
			continue
		}
		starts, unknown, err := r.releasedArchitectStarts(ctx, root.issue, token, root.released, root.route)
		if err != nil {
			return bootForecast{}, err
		}
		if unknown != "" {
			forecast.unknown[token] = unknown
		}
		forecast.leaves[token] = !starts
	}
	return forecast, nil
}

func (r *outbox) taskImportHoldsStart(ctx context.Context, token claim.Token) (string, error) {
	if r.taskStore == nil {
		return "", nil
	}
	c, found, err := r.taskStore.ReadClaim(ctx, token)
	if err != nil || !found {
		return "", err
	}
	c.State, c.ProjectReleaseStopped, c.Locator = supervise.StateQueued, true, nil
	pending, err := pendingArchitectTaskImport(ctx, r.taskStore, c)
	if err != nil {
		return "", fmt.Errorf("read whether a task import holds the start of %s: %w", token, err)
	}
	if !pending {
		return "", nil
	}
	return fmt.Sprintf("%s waits for the task import of %s, which the daemon has still to finish, and that import decides whether the next boot starts it",
		token, c.Issue), nil
}

// releasedAsTheReleaseLeavesIt is the claim as the release's stop leaves it for the next boot: queued, marked stopped
// by the release, with its session kept. A forecast made before the stop decides on it as the boot will.
func releasedAsTheReleaseLeavesIt(c *record.RoleClaim) *record.RoleClaim {
	if c == nil {
		return nil
	}
	left := *c
	left.State, left.ProjectReleaseStopped = supervise.StateQueued, true
	return &left
}

// nativeArchitectBootStarts forecasts whether the task roster starts the root architect native custody holds, its
// claim as released: a task the roster launches runs on its claim, as selectedTaskWorkerOf resolves it, where no stop
// of a person or the controller holds the start. When only Dispatch can tell the worker of a ready task, or only
// admission can tell when the issue gets the slot the roster needs, it reports why instead of a start.
func (r *outbox) nativeArchitectBootStarts(ctx context.Context, issue record.Issue, token claim.Token,
	released *record.RoleClaim) (bool, string, error) {
	client, ok := r.dispatch.(dispatch.TaskWorkflowClient)
	if !ok || r.taskStore == nil {
		return false, "", fmt.Errorf("read native task custody of %s for release prediction: task workflow is unavailable", issue.Key)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, issue.Key)
	if err != nil {
		return false, "", fmt.Errorf("read native task custody of %s for release prediction: %w", issue.Key, err)
	}
	if snapshot.Issue != issue.Key || snapshot.Project != issue.Project || snapshot.Revision < issue.LastDispatchSeq {
		return false, "", fmt.Errorf("Dispatch returned stale or mismatched task custody while predicting the release of %s", issue.Key)
	}
	if !snapshot.Open || !snapshot.Labeled || record.OutOfWorkflow(snapshot.Status) {
		return false, "", nil
	}
	st := r.taskStore
	team, err := st.TaskTeamRun(ctx, issue.Key)
	if err != nil {
		return false, "", err
	}
	local, err := readLocalTaskIssueFacts(ctx, r.pool, issue.Key)
	if err != nil {
		return false, "", err
	}
	// The roster launches the tasks of an issue that holds an admission slot (taskgraph.Decide). An issue that waits
	// for one launches them once admission gives it a slot, which the release cannot foresee.
	var admission string
	if local.stoppedBy == "" && taskIssueWaitsForAdmission(snapshot, local) {
		local.admitted = true
		admission = fmt.Sprintf("%s waits for an admission slot, and admission decides when the task roster starts its task", issue.Key)
	}
	starts := func() (bool, string, error) {
		if admission != "" {
			return false, admission, nil
		}
		return true, "", nil
	}
	marks := supervise.Claim{LastStartRow: released.LastStartRow, StoppedStartRow: released.StoppedStartRow}
	facts, slots, _ := taskGraphInputs(snapshot, local, team, r.now())
	var unknown string
	for _, action := range taskgraph.Decide(facts) {
		if action.Kind != taskgraph.Launch {
			continue
		}
		slot := slots[action.Task]
		take, pending, err := st.PendingTaskTake(ctx, issue.Key, slot.Key)
		if err != nil {
			return false, "", err
		}
		if taskSlotTakes(slot, pending) {
			architect, why := takenTaskWorkerIsArchitect(snapshot, slot)
			unknown = cmp.Or(unknown, why)
			// The attempt Dispatch opens keeps its take's outbox position, at which the roster's launch lifts a stop
			// or keeps it (LiftStopBefore). A take the roster reserves now comes after every stop.
			if architect && !(pending && marks.StopHoldsTake(take.ReservedOutboxRow)) {
				return starts()
			}
			continue
		}
		if !taskSlotRunsOn(slot, team) {
			continue
		}
		attempt, selected := selectedTaskAttempt(snapshot, slot, team)
		if !selected || !attempt.Current || attempt.TeamIssue != "" && attempt.TeamIssue != issue.Key {
			continue
		}
		var named claim.Token
		if taskAgentKey(snapshot, attempt) == string(claim.RoleArchitect) {
			named = token
		}
		chosen, err := selectedTaskWorkerOf(ctx, st, issue.Key, slot, attempt, named, true)
		if err != nil {
			return false, "", err
		}
		if chosen.claim != token {
			continue
		}
		held, err := chosen.stopHeld(ctx, st, issue.Key, slot, attempt, marks)
		if err != nil {
			return false, "", err
		}
		if !held {
			return starts()
		}
	}
	return false, unknown, nil
}

// takenTaskWorkerIsArchitect says whether the attempt Dispatch opens when the roster takes slot runs on the root
// architect, as taskAgentKey resolves its worker. Where only Dispatch can tell, it reports why instead: which of
// several newest attempts it links, or which results it picks for a task that attests one the architect reported.
func takenTaskWorkerIsArchitect(snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) (bool, string) {
	opened, planned, linked := taskAttemptDispatchOpens(snapshot, slot)
	architect := string(claim.RoleArchitect)
	switch {
	case !planned:
		return false, ""
	case !linked:
		return false, fmt.Sprintf("ready task %s has more than one newest attempt, and the one Dispatch links when it opens the task decides its worker",
			slot.Key)
	case taskAgentKey(snapshot, opened) != architect:
		return false, ""
	}
	task := opened.Definition
	// An attested result the architect reported hands the task to a fresh worker.
	attested := make([]string, 0, len(task.Attests))
	for _, s := range snapshot.Tasks {
		if slices.Contains(task.Attests, s.ID) {
			attested = append(attested, s.Key)
		}
	}
	if slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
		return (slices.Contains(attested, a.TaskKey) || slices.Contains(task.Attests, a.Definition.ID)) && a.Report != nil &&
			slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool {
				return taskLaunchAgent(snapshot.Issue, l) == architect && a.Report.Launch == l.Number
			})
	}) {
		return false, fmt.Sprintf("ready task %s attests a result the architect reported, and the results Dispatch picks when it opens the task decide its worker",
			slot.Key)
	}
	return true, ""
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
