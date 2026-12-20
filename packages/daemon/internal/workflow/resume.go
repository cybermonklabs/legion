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
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// booted is the daemon's boot (intake.DaemonBooted). It does three things, in this order.
//
// First, the upgrade's sweep (sweepMerged): an issue of this project that awaits its merge on a
// pull request already merged is one a release before left there, and the merge will never come
// again, so the boot takes it as the merge would have (closeMerged): the issue waits in verifying,
// where its close waits for the issues beneath it and its checks, and no running child is
// suspended under a mass of tree closes. The sweep then reads and judges verifying issues and
// each open next change that is not parked (checksJudged).
//
// Second, the status repair (correctStatuses): every issue the daemon works whose recorded
// Dispatch status is not the status of its phase gets the Dispatch status write that corrects it,
// so a write the daemon lost before the restart is put back by it. The controller tick runs the
// same repair, so no later loss waits for a restart.
//
// Third, the resume by rule: every claim of this project that owns its issue's current phase and
// that the daemon or its own exit suspended (supervise's ByRule) is started again. Nothing else
// would start it: the phase's start ran before the restart, a re-admission's starts are queued
// only when a tree is re-admitted, and the next start is the next phase's. This is the one trigger
// main did not have, so it acts on no other source: a suspension that holds stays until a resume
// lifts it, and a suspension recorded before the source existed (unknown) may be
// a drain made before the upgrade, so both are left as they are. A released claim is the one ByRule
// source the boot leaves too: the daemon released its idle pod, which held no unpushed work, and
// what brings the pod back is the next wake for its role, not a daemon restart, so a boot that
// started it would raise a pod nothing asked for. Two other boot steps can start a released claim.
// Admission's pass at the boot sends the work of an entry to a released claim that stands behind
// the entry its run names (admit's owedEntryRoles), as each of its passes does. And the
// cutover's repair (cutoverMergerRepair), a fact of its own that the boot applies once per project,
// before its consumers start, owes a start to each merger the `awaiting_merge` cutover left
// released with no wake to come.
//
// The claims it weighs are the suspended owners of the project's unfinished phases in running
// trees (suspendedPhaseOwners), the read the cutover's repair picks its mergers from too, and it
// starts each of them whose claim a ByRule source suspended. Each is given the start
// admission gives a re-admitted tree's mid-phase child, built where every start of a phase worker
// is built (Engine.started) and so written through the outbox's start like every other
// (StartOrOwe), and what that start carries is decided by the entry the role's run names,
// read here as the ready of such a claim reads it (catch_up.go's readyWorkerTask) and admission
// reads it for the same decision (admit's owedEntryRoles). A claim behind that entry is sent the
// work of that entry at that entry (startSuspendedOwner: OwedEntry, sendOwedEntry), which is the
// task the transition wrote when it raised the number: the resume says to carry the existing phase
// work on, and the work of an entry this claim was never given is work it does not have, so the
// resume would spend the claim's first turn after the boot on the wrong prompt and the completion
// it answered with would be refused as behind that entry. A claim level with that entry is sent
// the task that takes its phase on (ResumeTask), which the outbox does not deliver to a claim
// still holding its phase's task. Either start resumes the claim by rule and takes the slot mark
// the slot rule gives its phase (StartOrOwe), as every start of a phase worker does, so it waits
// for the issue's admission slot in a phase that keeps one and for none in accepting, retro or merging. A role a start
// already covers (StartFor) gets no second.
//
// The sweep runs first so the resume reads the trees it closed as out of the workflow. The
// conversion of each task an earlier release held for its children at its merge
// (convertLegacyMerges) comes next, so the steps after it read that task running at its merge with
// its merger owed. The stop of each task
// that still has to run a step no role may start, of a role neither the deployment nor the plan in
// force defines or of a role the plan defines on a model the deployment no longer lists
// (stopLostRoles), comes next, so the resume finds each of those issues held, or waiting where no
// role works, on a person, and starts no such role. Then each start the engine
// refused because the deployment no longer defined its step's role or model starts where this
// boot's deployment defines the role or lists the model again (handBackRefusedStarts); a start
// still refused stands stopped by that stop, and starts nothing. The owners' read
// (suspendedPhaseOwners) comes next, and the status repair runs on the issues and running roots
// that read holds, before any start. The read writes nothing, and the repair writes none of the
// pull requests, claims and queued starts the read takes beside the issues, so the read answers
// what it would answer after the repair.
func (e *Engine) booted(ctx context.Context, tx pgx.Tx, fact intake.DaemonBooted) (intake.Result, error) {
	if err := e.takeBootLinks(ctx, tx, fact); err != nil {
		return intake.Result{}, err
	}
	if err := e.sweepMerged(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	if err := e.convertLegacyMerges(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	if err := e.stopLostRoles(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	if err := e.handBackRefusedStarts(ctx, tx); err != nil {
		return intake.Result{}, err
	}
	owners, err := e.suspendedPhaseOwners(ctx, tx)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.correctStatuses(ctx, tx, owners.issues, owners.running, "boot"); err != nil {
		return intake.Result{}, err
	}
	for _, owner := range owners.suspended {
		issue, held, at := owner.scope.issue, owner.run.Claim, owner.scope.at()
		if !held.SuspendedBy.ByRule() || !StartFor(owner.run, owner.root, issue.Generation, at) {
			continue
		}
		entry, err := e.entryRunOn(ctx, tx, issue, owner.scope.walk, owner.role)
		if err != nil {
			return intake.Result{}, err
		}
		behind, err := e.startSuspendedOwner(ctx, tx, owner, entry)
		if err != nil {
			return intake.Result{}, err
		}
		if behind {
			e.logOnCommit(ctx, "workflow: the boot starts a suspended claim behind the entry its run names on that entry's work",
				"issue", issue.Key, "role", owner.role, "phase", at, "entry", entry.Entry.Entry, "suspendedBy", held.SuspendedBy)
			continue
		}
		e.logOnCommit(ctx, "workflow: the boot starts a suspended claim that owns its issue's phase", "issue", issue.Key, "role", owner.role,
			"phase", at, "suspendedBy", held.SuspendedBy)
	}
	return intake.Result{}, nil
}

// handBackRefusedStarts has the workflow core start again each start of a step of the project's
// issues in the workflow that the engine refused because the deployment no longer defined the
// step's role or model (refuseLostStart), and that the core still owes (CoreEvents.HandBack): the
// deployment is set when the engine is built, so a boot is where a role or a model comes back. Each
// starts once, on the refused start's own obligation, where this deployment defines its role or
// lists its model; the pass over the runs no start counted opened none for it
// (OpenUncountedRuns). A start stopLostRoles stopped before it stands stopped, and starts nothing.
//
// Each issue's hand-back runs under a savepoint of its own (pg.Savepoint). One that fails, on a
// kept effect that does not decode or a start whose run holds another entry than the one the core
// owes (CoreEvents.HandBack), is rolled back whole and logged at ERROR once the boot commits, and
// the pass goes on to the next issue: that one issue's start stays refused, and a boot fact that
// failed instead would retry without end while AwaitBoot holds every merge, close and check
// opening of the project.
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

// legacyChildrenHold is the hold reason an earlier release wrote on a task it held for its
// children (store migration 20261204000100_task_held), which this release writes on no task.
const legacyChildrenHold = record.HoldReason("children")

// legacyHeldMerge says whether task is a row an earlier release held for its children at its
// merge, which store migration 20261219223719_children_holds leaves for the boot to convert
// (convertLegacyMerges): held, for that reason, at its merge.
func legacyHeldMerge(task record.PlanTask) bool {
	return task.State == record.TaskHeld && task.HoldReason == legacyChildrenHold && task.Place.Kind == record.PlaceMerge
}

// errLegacyMergeNotConverted is the failure of a conversion the workflow core declined, which rolls
// the release back.
var errLegacyMergeNotConverted = errors.New("the workflow core converted nothing of the task")

// convertLegacyMerges converts each task an earlier release held for its children at its merge, a
// row store migration 20261219223719_children_holds leaves for the boot: held, for that reason, at
// its merge. A row of an issue in the workflow, at the issue's current generation, whose tree does
// not linger, is converted in a savepoint of its own (convertLegacyMerge). One the core declines,
// or whose conversion fails, is rolled back whole and logged at ERROR once the boot commits; it
// stays held, which the loader reads as a stop of unknown cause, never restarted on its own, and the
// boot goes on with the other rows, since a boot fact that failed would retry without end. A row of
// a generation the issue left, of an issue out of the workflow, or of a tree that lingers, as a tree
// whose root a person parked does, is left held: the re-admission of that tree releases it
// (ReleaseHeldTasks). A converted row is held no more, so a later boot converts nothing twice.
func (e *Engine) convertLegacyMerges(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for _, issue := range issues {
		if issue.Project != e.cfg.Project || !record.InWorkflow(issue) {
			continue
		}
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		if stored == nil {
			continue
		}
		var legacy []record.PlanTask
		for _, task := range stored.Tasks {
			if legacyHeldMerge(task) {
				legacy = append(legacy, task)
			}
		}
		if len(legacy) == 0 {
			continue
		}
		lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
		if err != nil {
			return err
		}
		if lingers {
			continue
		}
		for _, task := range legacy {
			if err := pg.Savepoint(ctx, tx, func(ctx context.Context, tx pgx.Tx) error {
				return e.convertLegacyMerge(ctx, tx, issue, task)
			}); err != nil {
				pg.OnCommit(ctx, func() {
					e.log.Error("workflow: the boot converts no task held for its children at its merge, which stays held; the boot goes on with the project's other tasks",
						"issue", issue.Key, "task", task.Task, "generation", issue.Generation, "error", err)
				})
			}
		}
	}
	return nil
}

// convertLegacyMerge converts task of issue, held for its children at its merge, as the live move
// into the merge would have moved it once its children no longer held it (startMove): the task runs
// at its merge again (record.Store.ReleaseTask), the issue stands where its tasks then put it
// (WriteIssue), and the workflow core enters the merge (CoreEvents.ConvertLegacyMerge), owing the
// merger's start or taking a merge already made. Where the task's run walks the retro beside the
// merge, the retro opens as the live move opens it (giveRetroBesideMerge), on the run's record, which
// opens nothing where the run's retro already opened, as the take of a merge already made opens it.
func (e *Engine) convertLegacyMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.PlanTask) error {
	if err := e.store.ReleaseTask(ctx, tx, task.ID); err != nil {
		return err
	}
	if err := e.WriteIssue(ctx, tx, issue); err != nil {
		return err
	}
	key := fmt.Sprintf("convert_legacy_merge:%s:%d:%s", issue.Key, issue.Generation, task.Task)
	converted, err := e.coreEvents.ConvertLegacyMerge(ctx, tx, issue.Key, key, task.Task)
	if err != nil {
		return err
	}
	if !converted {
		return errLegacyMergeNotConverted
	}
	stood, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if stood == nil {
		return fmt.Errorf("convert task %s of %s: the record holds the issue no more", task.Task, issue.Key)
	}
	s, err := e.scopeOf(ctx, tx, *stood, task.Task)
	if err != nil || !s.walk.RetroBesideMerge {
		return err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	return e.giveRetroBesideMerge(ctx, tx, s, pr, false)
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

// awaitsBoot says whether the boot AwaitBoot names is still to be applied as tx reads the store,
// so whether a merge in merging, the close of an issue in verifying or the opening of its
// production checks waits for it: its fact's mark commits with the fact (record.Store.Processed),
// so the answer holds under the fact lock, and inside the boot's own transaction the fact is
// already applied, since its mark is taken before its handlers run.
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

// takeBootLinks applies the boot's read of each running issue's links from Dispatch
// (fact.Links.Issues) and of each linked pull request from GitHub (fact.Links.Reads) before
// sweepMerged judges any close (dispatch://INFRA-5910 decision 9): a link added or removed while
// the daemon was down, or a linked pull request that opened, merged or closed while the daemon was
// down, is recorded first, so the sweep never closes an issue over an open linked pull request and
// closes one whose last open linked pull request merged or went. A link marked read with nothing
// recorded (record.PullRequestLink.ClearedRead) records nothing of a pull request GitHub shows
// merged or closed (pullRequestLinkRead, dispatch://INFRA-5910 D3), and no read records a merge or
// a close GitHub made before the issue's run began (D6). An issue that left the workflow
// meanwhile is skipped (D10: a done issue is never reopened by its links), and an issue whose
// record already applied a Dispatch event newer than the boot's read keeps that newer event's
// links. The issues' links are taken in the order of their keys, so an issue that took a link from
// another while the daemon was down can be taken before the issue that held it, and takes the link
// from that issue (takeLinks). A boot that read none (fact.Links nil) changes nothing.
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
	// Any link whose read the boot could not complete (for example a transient GitHub error) is
	// queued for the outbox executor so it is read on backoff rather than left unread until the
	// next boot. The boot read a link under the name Dispatch's URL carries, and a link of an
	// issue's own repository by the other name of a configured rename is written in the issue's
	// name (takeLinks), so the reads are looked up under both names of its pair (ghrepo.Under).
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
	// Only a record that took this read's sequence takes what the read carries. A record still
	// behind it is one admission held for the Dispatch consumer to catch up (admit's applySummary
	// with hold): the events the stream holds for it apply after this, and each names the links
	// whole as of its own sequence, so links taken from a later read here would be set back by an
	// older event and judged for its merge in between (takeLinks, judgeMergeWait). A record past
	// it took a newer event, which carried its own.
	if read.Seq == 0 || issue.LastDispatchSeq != read.Seq {
		return nil
	}
	if err := e.pendingRequestEvent(ctx, tx, *issue, read); err != nil {
		return err
	}
	if !read.LinksKnown {
		return nil
	}
	// The refresh above may have written the issue's row, so its record is read again below.
	_, err = e.takeLinksOfRead(ctx, tx, read.Key, intake.IssueLinks{Seq: read.Seq, Links: read.Links}, true, false)
	return err
}

// takeLinksOfRead is the one body TakeRead and takeBootLinks share for a read's links: it answers
// whether it wrote them as key's. inWorkflowOnly is the boot's rule, which reads the links of the
// issues it resumes.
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

// suspendedOwner is a claim that owns its issue's unfinished phase in a running tree and stands
// suspended (suspendedPhaseOwners), with what a start of it is weighed against and built from:
// the scope of the owner's step's task (scopeOfStepOn), which stands where that task stands and
// which every reader of the owner reads, and on which the start the boot gives the claim is built; its tree
// root, which StartFor and OwedEntry read; the role that works the phase; that role's claim token;
// and the role's queued rows and claim at the issue's generation, whose Claim is never nil.
type suspendedOwner struct {
	scope TaskScope
	root  record.Issue
	role  claim.Role
	token claim.Token
	run   record.RoleRun
}

// phaseOwners is what suspendedPhaseOwners reads: every issue the store holds, which the daemon's
// store holds of the project alone (internal/daemon's projectRecords); the roots of the project's
// trees that run (record.RunningRoots); and the suspended owners of the project's unfinished
// phases in those trees, in the order the store lists the issues.
type phaseOwners struct {
	issues    []record.Issue
	running   map[string]struct{}
	suspended []suspendedOwner
}

// suspendedPhaseOwners reads, for each issue of the project, the suspended owner of its phase
// while that phase is unfinished and the issue's tree runs. The boot's resume by rule (booted) and
// the cutover's repair of the mergers the `awaiting_merge` cutover left stopped
// (cutoverMergerRepair) both read their owners here, and each narrows them by terms of its own,
// booted to a claim a ByRule source suspended and the repair to a merger the idle release
// suspended, so a change to how either picks a suspended owner reaches both. Admission's pass at
// the boot reads its phase workers by a read of its own (admit's phaseWorkers) and sends only the
// work of an entry a claim stands behind (owedEntryRoles). It writes nothing.
//
// The phase's owners are the workers of the issue's steps that take work (OpenStepsOf: each
// running step that is not held and is no architect's) on an issue in the
// workflow whose tree is running — this generation of it, by the one rule every reader of that
// question asks (record.RunningRoots, record.TreeRuns): its lifecycle stands open under the
// workflow, its root is in the workflow, and its root is not itself waiting in the line for the
// tree to be opened. A closed tree's claims stay suspended until re-admission runs the tree
// again, and a queued root's members are started by the promotion that opens the tree, which
// gives each mid-phase member its own start (admit's startMidPhaseMembers): a start queued for
// such an owner instead would re-point the claim at a tree with no lifecycle, and would put the
// member in the line's first part ahead of its own root. It is the lifecycle rather than the
// root's row because a row says the daemon has started that one issue and nothing about the
// tree: a root that arrived from another tree carries one while the tree of its own has still to
// be opened (record.KeepsSlot).
// A phase its own terminating fact has already met is given no owner either (PhaseFinished): a
// root whose pull request merged into another issue's branch stands in merging, since that merge
// moves nothing (record.PullRequest.MergedIntoIssueBase), until a person closes it, and resuming
// its merger there would hand it the same phase again at every boot, for days.
// The owner of admitted and of accepting is an architect and no phase worker, so no issue in
// either is given one. On a root it is the root's own architect, which admission starts with the
// tree. On a child it is the architect that owns it: its own while that claim holds its role,
// else the one above. At admitted that is the one above, since the child's own has not started
// yet or a leave suspended or retired it, unless a person set the child back to todo while it ran
// or was held: that re-entry starts and stops nothing, so a child's own architect that held its
// role still holds it (ReenterChild). An owner is answered only while its claim at the issue's
// generation stands suspended, whatever the source: which sources a start may act on is each
// caller's to judge.
func (e *Engine) suspendedPhaseOwners(ctx context.Context, tx pgx.Tx) (phaseOwners, error) {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return phaseOwners{}, err
	}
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
		// The tree must be running — this generation of it, by the one rule every reader of that
		// question asks (record.TreeRuns, read here through record.RunningRoots): the workflow has
		// opened its lifecycle and not closed it, the root is in the workflow, and the root is not
		// itself waiting in the line for the tree to be opened, whose architect's first task comes
		// with its promotion.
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
		// Each running step's worker is an owner of its own, on the scope of its step's task at the
		// phase the step runs as (scopeOfStepOn), under the claim of that step's open run
		// (StepWorker, over one read of the issue's open runs; a step whose run is not open is its
		// role's own claim's), so a suspended agent on a step of another task or another role is
		// found under its own claim, and one claim that works two steps is answered once, for the
		// first. The open runs and the plan are read only for an issue that holds a suspended claim
		// of the role of one of those steps, and each owner's run is the one read of that claim
		// (suspendedRuns).
		suspended, err := e.suspendedRuns(ctx, tx, issue)
		if err != nil {
			return phaseOwners{}, err
		}
		if len(suspended) == 0 {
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
			run, ok := suspended[token]
			if !ok {
				continue
			}
			scope, err := scopeOfStepOn(issue, stored, step)
			if err != nil {
				return phaseOwners{}, err
			}
			owners.suspended = append(owners.suspended, suspendedOwner{scope: scope, root: root, role: step.Role, token: token, run: run})
		}
	}
	return owners, nil
}

// suspendedRuns is the run of each stored claim of issue (record.Store.IssueClaims) of the role of
// one of its open steps (OpenStepsOf) whose claim stands suspended, by token, read in one batch of
// their runs (record.Store.RoleRuns). Only a stored claim stands suspended, so an issue with none
// here has no suspended owner, and the boot's read of the owners (suspendedPhaseOwners) reads no
// open runs and no plan of it.
func (e *Engine) suspendedRuns(ctx context.Context, tx pgx.Tx, issue record.Issue) (map[claim.Token]record.RoleRun, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return nil, err
	}
	open := OpenStepsOf(issue)
	var keys []record.RoleRunKey
	for _, held := range claims {
		if slices.ContainsFunc(open, func(step record.RunningStep) bool { return step.Role == held.Role }) {
			keys = append(keys, record.RunKey(held.Token, issue, held.Role))
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	runs, err := e.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(runs, func(_ claim.Token, run record.RoleRun) bool {
		return run.Claim == nil || run.Claim.State != supervise.StateSuspended
	})
	return runs, nil
}

// startSuspendedOwner owes owner the start the boot gives a claim the daemon itself suspended,
// built from the entry the run names, the run of the owner's entry where its step's task
// stands (entryRunOn), and says whether the claim stands behind that entry. A claim behind it
// (OwedEntry, which reads the owner's root for a tree close) is sent the work of that entry at that
// entry (sendOwedEntry). A level claim's resume row names that entry for fencing;
// its delivered task retains entry zero and does not change the entry handshake.
// The boot's resume by rule (booted) and the
// cutover's repair of a merger the `awaiting_merge` cutover left released (oweCutoverMerger) both
// build their start here, so the two are built alike. Neither hands it a claim under a suspension
// that holds: such a suspension stays until a resume lifts it.
//
// Neither start raises an entry (Engine.enter is called on neither): the boot hands the role no
// number the record does not already name. The ruleResume mark is what tells the outbox to
// finish the row rather than retry a claim that spends its launch budget resuming
// (record.SuperviseRequest.RuleResume). It names this door, the boot's start of a claim the
// daemon itself suspended, by rule (booted) or by the idle release (cutoverMergerRepair), and not
// the task's text, so both starts carry it.
//
// Both starts are re-assertions (startMarks.reasserts): the boot is the daemon coming back, no
// fact of the issue, and the work each sends is work the record already owes the role, so neither
// marks a movement of the issue. sendOwedEntry sets the mark itself on the start it writes, and
// the resume task's start sets it here.
func (e *Engine) startSuspendedOwner(ctx context.Context, tx pgx.Tx, owner suspendedOwner, entry record.Run) (behind bool, err error) {
	if OwedEntry(owner.run, owner.root, owner.role, entry.Entry.Entry) {
		return true, e.sendOwedEntry(ctx, tx, owner.scope, owner.role, entry, nil, startMarks{ruleResume: true})
	}
	resume, err := e.ResumeTask(ctx, tx, owner.scope.of(owner.role))
	if err != nil {
		return false, err
	}
	return false, e.started(ctx, tx, owner.scope, owner.role, resume, entry.Entry.Entry, startMarks{resumeTask: true, resend: true, ruleResume: true, reasserts: true})
}

// sweepMerged takes every merge of the project's issues that GitHub already reported while the
// issue awaited it (booted): the merge of the pull request of its task that merges, the one its
// merger's run names, ended or not, and before any run the one the record ranks
// (record.Store.MergeRunPullRequestRow), which that task takes (pullRequestScope), so a merged pull
// request of another task of its plan takes nothing. A release before left such an issue in
// merging, waiting for the issues beneath it, and so does a merge this process applied before its
// boot's fact (AwaitBoot); the boot moves it into verifying, whose close
// waits for those issues as a term (closeMerged; D16, door 4). Each is re-read before its move: a
// child's close may have moved the merged issues above it. An issue it moves is told close-waits
// once, at that move. The sweep skips merges recorded as merges into the branches of other issues'
// pull requests (record.PullRequest.MergedIntoIssueBase), and moves nothing of an issue whose
// merge a pull request of its set still holds (closeMerged). Then it reads again, completes the
// merge snapshot of each issue in verifying whose snapshot is not complete (record.Merge.Complete)
// from its merged row (completeSnapshotFromRow), since a release before could enter verifying with
// none, and recovers eligible close and open-change judgments (judgeEachOnChecks). A read whose
// row a restart stopped runs again as the durable row it is. Recovery queues a read where none
// waits and makes a waiting one due now. The read the boot asks of an issue whose snapshot its row
// could not complete fills the fields that row lacks from GitHub (daemon's closeRead). Nothing is
// told again of a wait that stood in verifying before the boot.
func (e *Engine) sweepMerged(ctx context.Context, tx pgx.Tx) error {
	issues, err := e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	for _, listed := range issues {
		if !awaitsMerge(listed) {
			continue
		}
		pr, err := e.store.MergeRunPullRequestRow(ctx, tx, listed.Key)
		if err != nil || pr == nil || pr.State != record.PullRequestMerged {
			if err != nil {
				return err
			}
			continue
		}
		issue, err := e.store.Issue(ctx, tx, listed.Key)
		if err != nil || issue == nil || !awaitsMerge(*issue) {
			if err != nil {
				return err
			}
			continue
		}
		if pr.MergedIntoIssueBase {
			continue
		}
		s, err := pullRequestScope(ctx, e.store, tx, *issue, *pr)
		if err != nil {
			return err
		}
		holds, err := e.closeMerged(ctx, tx, s, pr, nil)
		if err != nil {
			return err
		}
		if len(holds) > 0 {
			continue
		}
		e.logOnCommit(ctx, "workflow: the boot takes the merge of an issue whose pull request merged before the upgrade", "issue", issue.Key,
			"tree", issue.Tree, "pullRequest", pr.Number, "phase", issue.Phase)
	}
	issues, err = e.store.Issues(ctx, tx)
	if err != nil {
		return err
	}
	// The list is read in this transaction just above, and the loop writes only the merge columns of
	// the issue it reaches and the never-merged confirmation, which record.Issue does not hold, so
	// each listed copy is the issue as it stands: no read again is needed.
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
