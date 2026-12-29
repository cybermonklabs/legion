package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) booted(ctx context.Context, tx pgx.Tx, fact intake.DaemonBooted) (intake.Result, error) {
	if err := e.store.InitFlowBoot(ctx, tx, e.cfg.Project, e.now()); err != nil {
		return intake.Result{}, err
	}
	if err := e.stopLostRoles(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	if err := e.handBackRefusedStarts(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	owners, err := e.queuedPhaseOwners(ctx, tx)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.resumeQueuedLegacyOwners(ctx, tx, owners); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.recoverLegacyJoinWaits(ctx, tx, owners)
}

func (e *Engine) recoverLegacyJoinWaits(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
	var candidates []string
	for _, issue := range owners.issues {
		if issue.Project != e.cfg.Project || !record.InWorkflow(issue) {
			continue
		}
		if _, runs := owners.running[issue.Tree]; runs {
			candidates = append(candidates, issue.Key)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	waiting, err := e.store.IssuesWithJoinWaiters(ctx, tx, candidates)
	if err != nil || len(waiting) == 0 {
		return err
	}
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	written, ended := record.IssuesWritten(ctx), runs.named()
	for _, key := range waiting {
		if slices.Contains(written, key) || slices.Contains(ended, key) || runs.handsOff(key) {
			continue
		}
		if err := e.coreEvents.Settle(ctx, tx, key, "settle:"+key); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) projectResumed(ctx context.Context, tx pgx.Tx, fact intake.ProjectResumed) (intake.Result, error) {
	if fact.Pause == 0 {
		return intake.Result{}, nil
	}
	held, err := store.LockPauseTx(ctx, tx, fact.Pause)
	if err != nil {
		return intake.Result{}, err
	}
	if held.Project != e.cfg.Project || !held.Ended() {
		return intake.Result{}, fmt.Errorf("pause %d is not an ended pause of %s", fact.Pause, e.cfg.Project)
	}
	return intake.Result{}, nil
}

func (e *Engine) handBackRefusedStarts(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if issue.Project != e.cfg.Project || issue.Phase == phase.Done || record.OutOfWorkflow(issue.Status) {
			continue
		}
		if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
			return e.coreEvents.HandBack(ctx, tx, issue.Key)
		}); err != nil {
			pg.OnCommit(ctx, func() {
				e.log.Error("workflow: the boot hands back no refused start of an issue, since its hand-back failed; the boot goes on with the project's other issues",
					"issue", issue.Key, "error", err)
			})
		}
	}
	return nil
}

func (e *Engine) AwaitBoot(source, eventID string) {
	e.bootSource, e.bootEvent = source, eventID
}

func (e *Engine) awaitsBoot(ctx context.Context, tx pgx.Tx) (bool, error) {
	if e.bootEvent == "" || e.bootTaken.Load() {
		return false, nil
	}
	applied, err := e.store.Processed(ctx, tx, e.bootSource, e.bootEvent)
	if err != nil {
		return false, err
	}
	if applied {
		pg.OnCommit(ctx, func() { e.bootTaken.Store(true) })
	}
	return !applied, nil
}

func (e *Engine) TakeRead(ctx context.Context, tx pgx.Tx, read intake.DispatchIssue) error {
	issue, err := e.store.Issue(ctx, tx, read.Key)
	if err != nil || issue == nil {
		return err
	}
	if read.Seq == 0 || issue.LastDispatchSeq != read.Seq {
		return nil
	}
	if !read.LinksKnown {
		return nil
	}
	_, err = e.takeLinksOfRead(ctx, tx, read.Key, intake.IssueLinks{Seq: read.Seq, Links: read.Links})
	return err
}

func (e *Engine) takeLinksOfRead(ctx context.Context, tx pgx.Tx, key string, read intake.IssueLinks) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return false, err
	}
	if issue == nil {
		return false, nil
	}
	if read.Seq != 0 && read.Seq < issue.LastDispatchSeq {
		return false, nil
	}
	if _, err := e.takeLinks(ctx, tx, *issue, read.Links); err != nil {
		return false, err
	}
	return true, nil
}

type queuedOwner struct {
	scope TaskScope
	root  record.Issue
	role  claim.Role
	token claim.Token
	run   record.RoleRun
	entry record.Run
}

type phaseOwners struct {
	issues  []record.Issue
	running map[string]struct{}
	queued  []queuedOwner
}

func (e *Engine) queuedPhaseOwners(ctx context.Context, tx pgx.Tx) (phaseOwners, error) {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return phaseOwners{}, err
	}
	return e.queuedPhaseOwnersOf(ctx, tx, issues)
}

func (e *Engine) queuedPhaseOwnersOf(ctx context.Context, tx pgx.Tx, issues []record.Issue) (phaseOwners, error) {
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	facts, err := record.ReadLineFactsUnder(ctx, tx, e.store, e.cfg.Project, issues, e.cfg.Steps, e.cfg.SlotRule)
	if err != nil {
		return phaseOwners{}, err
	}
	owners := phaseOwners{issues: issues, running: record.RunningRoots(issues, facts)}
	for _, issue := range issues {
		if len(OpenStepsOf(issue)) == 0 || record.OutOfWorkflow(issue.Status) {
			continue
		}
		root, ok := byKey[issue.Tree]
		if !ok {
			continue
		}
		if _, runs := owners.running[root.Key]; !runs {
			continue
		}
		finished, err := e.phaseFinished(ctx, tx, issue)
		if err != nil {
			return phaseOwners{}, err
		}
		if finished {
			continue
		}
		queued, err := e.queuedRuns(ctx, tx, issue)
		if err != nil {
			return phaseOwners{}, err
		}
		if len(queued) == 0 {
			continue
		}
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return phaseOwners{}, err
		}
		runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return phaseOwners{}, err
		}
		runs = slices.DeleteFunc(runs, func(run record.Run) bool {
			return run.Mark != record.RunOpen || run.Ref.Generation() != issue.Generation
		})
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return phaseOwners{}, err
		}
		var answered []claim.Token
		for _, step := range OpenStepsOf(issue) {
			entry, open := record.RunOfStep(runs, issue.Key, step)
			if !open || entry.Role != step.Role {
				continue
			}
			token, ours := entry.ClaimOf(project)
			held, queuedHere := queued[token]
			if !ours || !queuedHere || slices.Contains(answered, token) {
				continue
			}
			answered = append(answered, token)

			run := held.run
			if held.role != step.Role {
				if run, err = e.store.RoleRun(ctx, tx, token, issue, step.Role); err != nil {
					return phaseOwners{}, err
				}
			}
			scope, err := scopeOfStepOn(issue, stored, step)
			if err != nil {
				return phaseOwners{}, err
			}
			owners.queued = append(owners.queued, queuedOwner{scope: scope, root: root, role: step.Role, token: token, run: run, entry: entry})
		}
	}
	return owners, nil
}

type queuedRun struct {
	run  record.RoleRun
	role claim.Role
}

func (e *Engine) queuedRuns(ctx context.Context, tx pgx.Tx, issue record.Issue) (map[claim.Token]queuedRun, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return nil, err
	}
	if len(claims) == 0 {
		return nil, nil
	}
	keys := make([]record.RoleRunKey, 0, len(claims))
	roles := make(map[claim.Token]claim.Role, len(claims))
	for _, held := range claims {
		keys = append(keys, record.RunKey(held.Token, issue, held.Role))
		roles[held.Token] = held.Role
	}
	runs, err := e.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	queued := make(map[claim.Token]queuedRun, len(runs))
	for token, run := range runs {
		if run.Claim != nil && run.Claim.State == supervise.StateQueued {
			queued[token] = queuedRun{run: run, role: roles[token]}
		}
	}
	return queued, nil
}

func (e *Engine) resumeQueuedLegacyOwners(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
	for _, owner := range owners.queued {
		issue := owner.scope.issue
		held := owner.run.Claim
		if issue.Project != e.cfg.Project || held == nil || held.State != supervise.StateQueued || held.Tree != owner.root.Key {
			continue
		}
		if held.StopHolds() || ActingStop(owner.run, owner.root) != 0 || owner.queuedStartCoversEntry() {
			continue
		}
		if e.cfg.BootRelaunches != nil && e.cfg.BootRelaunches(owner.token) {
			continue
		}
		native, err := store.TaskClaimHeldIn(ctx, tx, owner.token)
		if err != nil {
			return err
		}
		if native {
			continue
		}
		if _, err := e.startQueuedOwner(ctx, tx, owner, owner.entry); err != nil {
			return err
		}
	}
	return nil
}

func (owner queuedOwner) queuedStartCoversEntry() bool {
	at := owner.scope.startPhase()
	task := owner.entry.Ref.Task().String()
	for _, row := range owner.run.Queued {
		start := row.Request
		// The outbox only fences numbered entries. An unnumbered start can still do the work.
		if StartActs(row, 0, at) && start.Tree == owner.root.Key &&
			(start.PlanTask == "" || start.PlanTask == task) &&
			(start.Entry == 0 || start.Entry >= owner.entry.Entry.Entry) {
			return true
		}
	}
	return false
}

func (e *Engine) startQueuedOwner(ctx context.Context, tx pgx.Tx, owner queuedOwner, entry record.Run) (behind bool, err error) {
	marks := startMarks{ruleResume: true, worker: owner.token}
	// Boot already checked for stops and queued starts that can deliver this entry.
	if GivenEntry(owner.run, owner.role) < entry.Entry.Entry {
		return true, e.sendOwedEntry(ctx, tx, owner.scope, owner.role, entry, nil, marks)
	}
	resume, err := e.ResumeTask(ctx, tx, owner.scope.of(owner.role))
	if err != nil {
		return false, err
	}
	marks.resumeTask, marks.resend, marks.reasserts = true, true, true
	return false, e.started(ctx, tx, owner.scope, owner.role, resume, entry.Entry.Entry, marks)
}
