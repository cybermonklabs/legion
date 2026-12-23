package workflow

import (
	"context"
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
	if err := e.takeBootLinks(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	if err := e.sweepMerged(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	if err := e.stopLostRoles(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	if err := e.holdSinksAtBoot(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	if err := e.handBackRefusedStarts(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	owners, err := e.queuedPhaseOwners(ctx, tx)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.correctStatuses(ctx, tx, owners.issues, owners.running, "boot"); err != nil {
		return intake.Result{}, err
	}
	if err := e.startQueuedOwners(ctx, tx, owners, "boot"); err != nil {
		return intake.Result{}, err
	}
	if err := e.startReleaseStopped(ctx, tx, owners); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, nil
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
	owners, err := e.queuedPhaseOwners(ctx, tx)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.startQueuedOwners(ctx, tx, owners, "resume")
}

func (e *Engine) startQueuedOwners(ctx context.Context, tx pgx.Tx, owners phaseOwners, by string) error {
	for _, owner := range owners.queued {
		issue, at := owner.scope.issue, owner.scope.at()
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

func (e *Engine) handBackRefusedStarts(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if issue.Project != e.cfg.Project || issue.Phase == phase.Done || record.OutOfWorkflow(issue.Status) {
			continue
		}
		if record.HeldFor(issue, record.HoldPlanSinks) {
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

// AwaitBoot holds, until the fact of this process's boot, applied under source and eventID
// (intake.DaemonBooted), has been applied, a merge in merging (closeMerged), the close of an issue
// in verifying (judgeCloseNoting) and the opening of its production checks (openChecksInVerifying).
// Facts apply while the boot still reads the running issues' links from Dispatch and GitHub, and
// until that read lands the store lacks each link Dispatch gained while no daemon of this release
// ran. A merge judged then would judge the issue's set without a pull request of it that may still
// be open; a close made then would end the issue's work over that pull request, since the boot
// takes no link of an issue that left the workflow; and a check opened then would open while that
// pull request holds the close. The boot's fact takes those links first (takeBootLinks), and its
// sweep then takes every merge held here and judges every issue in verifying, asking a read of
// each, which opens its checks (sweepMerged, judgeEachOnChecks). It is called once, before any
// fact applies; an engine never told it holds nothing.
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

// TakeRead applies to a record what a Dispatch event of its issue applies past the sequence fence
// (dispatchIssue, engine_dispatch.go:108-208) that the issue reconcile's listing path does not,
// from the row that reconcile read: the links the row showed (takeLinks, with the reads of new
// links queued) and the refresh of a request that waits for its merge read, which any newer event
// of the issue refreshes (pendingRequestEvent, merge_read.go:467-475). The listing records the
// row's sequence, which fences the very events this carries, so without it a link a person added
// and the wait that person's link ends would both be lost until the issue's next event or the next
// boot.
//
// It runs for every record that took the read's sequence, in the workflow or out of it, as the
// event path does: a root at done whose request waits for its merge read is out of the workflow,
// and a person's link of the merged pull request is what ends that wait. A record the daemon does
// not hold, one admission held behind the read, and one a newer event moved past take nothing. The
// movement mark, the ancestors' read and the status moves stay with the listing and admission,
// which the listing documents.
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
		if !awaitsMerge(listed) {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, listed.Key)
		if err != nil || issue == nil || !awaitsMerge(*issue) {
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
		pr, err := e.store.MergeRunPullRequestRow(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if err := e.completeSnapshotFromRow(ctx, tx, issue, pr); err != nil {
			return err
		}
	}
	return e.judgeEachOnChecks(ctx, tx, issues)
}
