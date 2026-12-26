package daemon

import (
	"context"
	"errors"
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
		Name: "release the issue's tasks", Keys: []engine.Key{engine.Issue(issue)}, Root: engine.NoTree(), Open: act,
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
		}
	}
	return closed, nil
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
	var pending map[claim.Token]string
	err := r.inTaskIssueOrder(ctx, issue, func(ctx context.Context) error {
		closed, err := r.closeIssueTasks(ctx, run, issue)
		if err != nil {
			return err
		}
		refused := r.suspend(ctx, tokens, supervise.RequestSuspend{By: supervise.SuspendedByProjectRelease, Deadline: r.wallBound(run.bound), Reason: reason},
			newRefusals())
		pending = r.awaitSettled(ctx, tokens, false, r.stopDeadline(run), refused)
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
	return "not stored suspended within the stop timeout of " + r.stopTimeout.String() + " after the later of its stop and the bound"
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

func (r *projectReleaser) suspend(ctx context.Context, tokens []claim.Token, request supervise.RequestSuspend, refused *refusals) *refusals {
	for _, token := range tokens {
		m, ok := r.machines.Machine(token)
		if !ok {
			refused.set(token, releaseNoMachine)
			continue
		}
		go requestSuspend(pg.Worker(ctx, pg.ClassSupervise), m, token, request, refused)
	}
	return refused
}

func requestSuspend(ctx context.Context, m *supervise.Machine, token claim.Token, request supervise.RequestSuspend, refused *refusals) {
	request.Claim = token
	if err := m.Handle(ctx, request); err != nil && !errors.Is(err, supervise.ErrSuspendHeld) {
		refused.set(token, err.Error())
	}
}

func (r *projectReleaser) awaitSettled(ctx context.Context, tokens []claim.Token, byOperator bool, until time.Time,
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
			if v := m.View().Claim; stopSettled(v, byOperator) {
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
				if why := r.storedStopRefusal(ctx, c.Token, byOperator); why == "" {
					stored[c.Token] = standing
				} else {
					pending[c.Token] = "it stands " + standing + ", and " + why
				}
			}
			for _, token := range unsupervised {
				if why := r.storedStopRefusal(ctx, token, byOperator); why != "" {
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

func (r *projectReleaser) storedStopRefusal(ctx context.Context, token claim.Token, byOperator bool) string {
	row, found, err := r.store.ReadClaim(ctx, token)
	switch {
	case err != nil:
		return "its stored record could not be read: " + err.Error()
	case !found:
		return "the store holds no record of it"
	case !stopSettled(row, byOperator):
		return "the store holds it " + claimStanding(row)
	default:
		return ""
	}
}

func claimStanding(c supervise.Claim) string {
	if c.State == supervise.StateSuspended && c.SuspendedBy != "" {
		return string(c.State) + " by " + string(c.SuspendedBy)
	}
	return string(c.State)
}

func stopSettled(c supervise.Claim, byOperator bool) bool {
	switch c.State {
	case supervise.StateFailed, supervise.StateRetired:
		return true
	case supervise.StateSuspended:
		return !byOperator || c.SuspendedBy == supervise.SuspendedByOperator
	}
	return false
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
