package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) booted(ctx context.Context, tx pgx.Tx, fact intake.DaemonBooted) (intake.Result, error) {
	if runs, ok := ctx.Value(factRunsKey{}).(*factRuns); ok {
		runs.boot = true
	}
	if err := e.store.InitFlowBoot(ctx, tx, e.cfg.Project, e.now()); err != nil {
		return intake.Result{}, err
	}
	if err := e.takeBootLinks(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	if err := e.sweepMerged(ctx, tx); err != nil {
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
	if !e.taskSynchronize {
		if err := e.startQueuedOwners(ctx, tx, owners, "boot"); err != nil {
			return intake.Result{}, err
		}
		if err := e.startReleaseStopped(ctx, tx, owners); err != nil {
			return intake.Result{}, err
		}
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
	if e.taskSynchronize {
		return intake.Result{}, nil
	}
	owners, err := e.queuedPhaseOwners(ctx, tx)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.startQueuedOwners(ctx, tx, owners, "resume")
}

func (e *Engine) startQueuedOwners(ctx context.Context, tx pgx.Tx, owners phaseOwners, by string) error {
	for _, owner := range owners.queued {
		issue, at := owner.scope.issue, owner.scope.at()
		fenced, err := e.leftToItsStop(ctx, tx, by, issue.Key, owner.token, owner.role)
		if err != nil {
			return err
		}
		if fenced {
			continue
		}
		if e.cfg.BootRelaunches != nil && e.cfg.BootRelaunches(owner.token) {
			e.logOnCommit(ctx, "workflow: the "+by+" leaves a queued claim that owns its issue's phase to the boot's relaunch of its unfinished launch",
				"issue", issue.Key, "role", owner.role, "phase", at)
			continue
		}
		if !StartFor(owner.run, owner.root, issue.Generation, at) {
			continue
		}
		entry, err := e.entryRunOn(ctx, tx, issue, owner.scope.walk, owner.role)
		if err != nil {
			return err
		}
		behind, err := e.startQueuedOwner(ctx, tx, owner, entry)
		if err != nil {
			return err
		}
		if behind {
			e.logOnCommit(ctx, "workflow: the "+by+" starts a queued claim behind the entry its run names on that entry's work",
				"issue", issue.Key, "role", owner.role, "phase", at, "entry", entry.Entry.Entry)
			continue
		}
		e.logOnCommit(ctx, "workflow: the "+by+" starts a queued claim that owns its issue's phase", "issue", issue.Key, "role", owner.role,
			"phase", at)
	}
	return nil
}

func (e *Engine) leftToItsStop(ctx context.Context, tx pgx.Tx, by, issue string, token claim.Token, role claim.Role) (bool, error) {
	held, err := store.ClaimTx(ctx, tx, token)
	if err != nil || !held.StopFenced() {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: the "+by+" starts no claim a stop released; only a start queued after the stop, or a retry, starts it",
		"issue", issue, "role", role, "claim", token, "stoppedStartRow", held.StoppedStartRow, "lastStartRow", held.LastStartRow)
	return true, nil
}

// bootLeavesToItsStop reports whether the boot's fact is about to queue a start for a claim that a stop released, with no
// start handed to it since. The new row would sit above the stop's row, so its delivery would lift the stop, and a row the
// boot writes is no authority for that: only a start queued after the stop, or a retry, starts the claim. It names the
// claim from the start itself, as the outbox does, and a claim with no record is not stopped.
func (e *Engine) bootLeavesToItsStop(ctx context.Context, tx pgx.Tx, issue record.Issue, start record.SuperviseRequest) (bool, error) {
	if runs, ok := ctx.Value(factRunsKey{}).(*factRuns); !ok || !runs.boot {
		return false, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return false, err
	}
	token, err := start.ClaimOf(project, issue.Key)
	if err != nil {
		return false, err
	}
	var held supervise.Claim
	err = tx.QueryRow(ctx, `select last_start_row, stopped_start_row from claims where token = $1`, string(token)).
		Scan(&held.LastStartRow, &held.StoppedStartRow)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !held.StopFenced() {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether a stop released claim %s: %w", token, err)
	}
	e.logOnCommit(ctx, "workflow: the boot starts no claim a stop released; only a start queued after the stop, or a retry, starts it",
		"issue", issue.Key, "role", start.Role, "claim", token, "task", start.PlanTask, "stoppedStartRow", held.StoppedStartRow,
		"lastStartRow", held.LastStartRow)
	return true, nil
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

func (e *Engine) takeBootLinks(ctx context.Context, tx pgx.Tx, fact intake.DaemonBooted) error {
	if fact.Links == nil {
		return nil
	}
	boot := *fact.Links
	read := map[PullRequestKey]bool{}
	for _, r := range boot.Reads {
		read[PullRequestKey{Repo: strings.ToLower(r.Repo), Number: r.Number}] = true
	}
	var updated []string
	for _, key := range slices.Sorted(maps.Keys(boot.Issues)) {
		booted := boot.Issues[key]
		took, err := e.takeLinksOfRead(ctx, tx, key, booted, false, true)
		if err != nil {
			return err
		}
		if took {
			updated = append(updated, key)
		}
	}
	if err := e.settleRoundsAfter(ctx, tx, func(ctx context.Context) error {
		for _, r := range boot.Reads {
			if _, err := e.pullRequestLinkRead(ctx, tx, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, key := range updated {
		links, err := e.store.PullRequestLinksOf(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, link := range links {
			if wasRead, _ := ghrepo.Under(e.cfg.RepositoryRenames, link.Repo, func(name string) (bool, error) {
				return read[PullRequestKey{Repo: strings.ToLower(name), Number: link.Number}], nil
			}); wasRead {
				continue
			}
			switch {
			case link.Refused.OutOfSet():
				continue
			case !link.Refused.HoldsClose():
				pr, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, link.Repo, link.Number)
				if err != nil {
					return err
				}
				if pr != nil {
					continue
				}
			}
			if err := e.enqueue(ctx, tx, key, record.PullRequestLinkRead{Repo: link.Repo, Number: link.Number}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) TakeRead(ctx context.Context, tx pgx.Tx, read intake.DispatchIssue) error {
	issue, err := e.store.Issue(ctx, tx, read.Key)
	if err != nil || issue == nil {
		return err
	}
	if read.Seq == 0 || issue.LastDispatchSeq != read.Seq {
		return nil
	}
	if err := e.pendingRequestEvent(ctx, tx, *issue, read); err != nil {
		return err
	}
	if !read.LinksKnown {
		return nil
	}
	_, err = e.takeLinksOfRead(ctx, tx, read.Key, intake.IssueLinks{Seq: read.Seq, Links: read.Links}, true, false)
	return err
}

func (e *Engine) takeLinksOfRead(ctx context.Context, tx pgx.Tx, key string, read intake.IssueLinks, queueReads bool, inWorkflowOnly bool) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return false, err
	}
	if issue == nil || inWorkflowOnly && !InWorkflow(*issue) {
		return false, nil
	}
	if read.Seq != 0 && read.Seq < issue.LastDispatchSeq {
		return false, nil
	}
	if _, err := e.takeLinks(ctx, tx, *issue, read.Links, queueReads); err != nil {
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
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return phaseOwners{}, err
		}
		var answered []claim.Token
		for _, step := range OpenStepsOf(issue) {
			token, err := StepWorker(project, issue.Key, step, runs)
			if err != nil {
				return phaseOwners{}, err
			}
			if slices.Contains(answered, token) {
				continue
			}
			answered = append(answered, token)
			held, ok := queued[token]
			if !ok {
				continue
			}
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
			owners.queued = append(owners.queued, queuedOwner{scope: scope, root: root, role: step.Role, token: token, run: run})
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

func (e *Engine) startQueuedOwner(ctx context.Context, tx pgx.Tx, owner queuedOwner, entry record.Run) (behind bool, err error) {
	if OwedEntry(owner.run, owner.root, owner.role, entry.Entry.Entry) {
		return true, e.sendOwedEntry(ctx, tx, owner.scope, owner.role, entry, nil, startMarks{ruleResume: true})
	}
	resume, err := e.ResumeTask(ctx, tx, owner.scope.of(owner.role))
	if err != nil {
		return false, err
	}
	return false, e.started(ctx, tx, owner.scope, owner.role, resume, entry.Entry.Entry, startMarks{resumeTask: true, resend: true, ruleResume: true, reasserts: true})
}

func (e *Engine) sweepMerged(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for _, listed := range issues {
		if !mergeMayWaitAtBoot(listed) {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, listed.Key)
		if err != nil || issue == nil || !mergeMayWaitAtBoot(*issue) {
			if err != nil {
				return err
			}
			continue
		}
		if _, err := e.closeAwaitingMerge(ctx, tx, *issue, nil, "daemon boot"); err != nil {
			return err
		}
	}
	issues, err = e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for i := range issues {
		issue := &issues[i]
		if issue.Phase != phase.Verifying || issue.Merge.Complete() {
			continue
		}
		pr, err := e.newestMergeOfRun(ctx, tx, *issue, nil)
		if err != nil {
			return err
		}
		if err := e.completeSnapshotFromRow(ctx, tx, issue, pr); err != nil {
			return err
		}
	}
	return e.judgeEachOnChecks(ctx, tx, issues)
}

func mergeMayWaitAtBoot(issue record.Issue) bool {
	return InWorkflow(issue) && issue.Phase != phase.Verifying && (awaitsMerge(issue) || issue.Merge.Merged())
}
