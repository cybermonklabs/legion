package workflow

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// booted is the daemon's boot (intake.DaemonBooted). It does four things, in this order.
//
// First, the upgrade's sweep (sweepMerged): an issue of this project that awaits its merge on a
// pull request already merged is one a release before left there, and the merge will never come
// again, so the boot takes it as the merge would have (closeMerged): the issue waits in verifying,
// where its close waits for the issues beneath it and its checks, and no running child is
// suspended under a mass of lingers. The sweep then reads and judges verifying issues and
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
// The claims it weighs are the suspended owners of the project's unfinished phases in running trees
// (suspendedPhaseOwners), the read the cutover's repair picks its mergers from too, and it starts
// each of them whose claim a ByRule source suspended. Each is given the start admission gives a
// re-admitted tree's mid-phase child, built where every start of a phase worker is built
// (Engine.started) and so written through the outbox's start like every other (StartOrOwe), and
// what that start carries is decided by the entry the role's run names, read here as the ready of
// such a claim reads it (catch_up.go's readyWorkerTask) and admission reads it for the same
// decision (admit's owedEntryRoles). A claim behind that entry is sent the work of that entry at
// that entry (startSuspendedOwner: OwedEntry, sendOwedEntry), which is the task the transition
// wrote when it raised the number: the resume says to carry the existing phase work on, and the
// work of an entry this claim was never given is work it does not have, so the resume would spend
// the claim's first turn after the boot on the wrong prompt and the completion it answered with
// would be refused as behind that entry. A claim level with that entry is sent the task that takes
// its phase on (ResumeTask), which the outbox does not deliver to a claim still holding its phase's
// task. Either start resumes the claim by rule and takes the slot mark the slot rule gives its
// phase (StartOrOwe), as every start of a phase worker built through started does, so it waits for
// the issue's admission slot in a phase that keeps one and for none in accepting, retro or merging;
// the fourth step's start of a phase owner level with its entry is enqueued directly and takes none
// (startStoppedClaim). A role a start already covers (StartFor) gets no second.
//
// Fourth, the start of every claim the project release stopped (startReleaseStopped), of every
// role: the release holds every start until this boot, and the claims it stopped are read by
// their source alone, `project_release` (supervise.SuspendedByProjectRelease), since nothing
// else records them for the boot. It runs after the resume by rule, which acts on none of them,
// and after the two other boot steps that can start such a claim, which write their starts
// before this fact: admission's first pass, the listing's reconcile, which sends a claim behind
// its entry that entry's work (admit's owedEntryRoles), and the cutover's repair. A claim one of
// them started is covered by that queued start (StartFor) and gets none here. Of an issue the
// workflow has taken out it starts only the claims that issue still runs, by the one rule of them
// (OutOfWorkflowStartOf): the role of an open production-check look, the agent of the issue's open
// retro after its close, and a closed tree root's own architect while its tree takes a retro's
// wake. Of an issue the stop of its task holds it leaves the claim of the stopped step's role to
// the task's restart (LeftToTaskRestart). A phase owner level with its entry starts with its
// phase's resume task, so its ready writes no second start (readyWorkerTask); a claim behind its
// entry gets that entry's work, the role of an open look that look, and any other claim no task.
//
// The sweep runs first so the resume reads the trees it closed as lingering. The stop of each task
// that still has to run a step no role may start, of a role neither the deployment nor the plan in
// force defines or of a role the plan defines on a model the deployment no longer lists
// (stopLostRoles), comes next, so the resume finds each of those issues held, or waiting where no
// role works, on a person or on its children, and starts no such role. Then each start the engine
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
	if err := e.startReleaseStopped(ctx, tx, owners); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, nil
}

// releaseStopped is one claim the project release stopped that the boot weighs a start of
// (startReleaseStopped): the claim as the store names it, its issue, and either the issue's tree
// root, for an issue in the workflow whose tree runs, or the start the boot gives the claim of an
// issue the workflow has taken out (OutOfWorkflowStartOf): the open production check look it
// works, the open retro after its close whose agent it is — both together where one claim is both
// — or the retro's wake its tree root's architect takes.
type releaseStopped struct {
	held  record.SuspendedClaim
	issue record.Issue
	root  record.Issue
	out   OutOfWorkflowStart
}

// startReleaseStopped is booted's fourth step: it starts again each claim of the project the
// project release stopped, every role but the controller, whose
// claim stands on no issue and which the controller keeper resumes, since it resumes every
// suspension but one that holds (supervise.SuspendSource.Holds; the daemon's controllerKeeper).
// It reads them by their source, with a read of its own (record.Store.SuspendedClaims): the claims
// of an issue in the workflow whose tree runs (record.RunningRoots, the rule the resume by rule
// reads), whose run it reads as the issue's record stands (record.RunKey); and, of an issue the
// workflow has taken out, the claims that issue still runs
// (OutOfWorkflowStartOf): the role that works an open look of its production check
// (record.ProductionCheck.Role), which the release stopped mid-look, the agent of its open retro
// after its close, and the architect of its tree's root while that tree takes a retro's wake.
// Every other such claim is left as it stands — any other claim of an issue taken out of the
// workflow is its close's to stop, and one of a tree that lingers or waits in the line is its
// first run's after its re-admission or its promotion, which starts every role of a mid-phase
// member (admit's returnOwedMembers, through startMidPhaseMembers) — as the resume by rule leaves
// those. A claim of the role of a stopped task's step, while the task's stop holds its issue, is
// left too, to the task's restart (LeftToTaskRestart, which startStoppedClaim reads).
//
// Each claim gets one start, two for a claim that is both a look's role and a retro's agent
// (below), and none when a queued start already covers it: for a claim of an issue in the
// workflow a start StartFor reads as covering it, the start of a phase owner behind the entry its
// phases row names that admission's first pass wrote, the cutover's repair of a merger, a start
// the release held in the outbox; and for one of an issue taken out a start of the same look, of
// the same retro, or of a retro's wake of the architect (retroWakeQueued), which the release held.
// Whichever start a claim of an issue in the workflow has, the claim is still started once the
// issue has left the phase, the entry, the run or the look that start names, by the start put in
// that start's place (record.ReleaseStoppedStart). A claim that is both a look's role and a
// retro's agent (a check whose role is the implementer, which only a check opened before its role
// was recorded holds, since `production_check` takes only `off` or `tester`) gets the look's start
// and the retro's, each unless a start of its own is queued: with the look's alone the claim would
// stay stopped where the look ends before that start runs, since the outbox then finishes it unrun
// (its checkLookHolds) and nothing else starts the retro's agent. The boot's own starts carry no
// task, so one of them that runs second finds the claim no longer stopped and gives it nothing,
// while the claim's resume sends the task it kept; a start the release held keeps its own task and
// delivers it when it runs, first or second. What a start carries is the work the record owes the
// role, and nothing else:
//
//   - A phase owner behind that entry is sent the work of that entry at that entry
//     (sendOwedEntry, with the ruleResume mark), as the resume by rule sends it.
//   - A phase owner level with its entry — its phase unfinished, nothing owed — gets one start of
//     its phase carrying the phase's resume task (Engine.ResumeTask, marked ResumeTask), a level
//     resume of the entry its phases row names (resend) and the ruleResume mark: its turn ended
//     with nothing pending, and readyWorkerTask, which gives such a worker that same task once it
//     reports ready, would otherwise write it a second start. The ruleResume mark makes the outbox
//     read the claim's phase completion first and give it no task its session completed; a turn
//     the release's ask interrupted records none (supervise.Machine.ReleaseAnswered), so that
//     owner is given the task again. The outbox delivers no resume task to a claim that still
//     holds a task of the phase, so a claim whose turn the release cut is sent its own kept task
//     on the resume and not this one.
//   - Every other claim — an architect, a sub-architect, a role of an earlier phase, the owner of
//     a phase its terminating fact has met, a role of a parent waiting in awaiting_children, a
//     phase no role works (phase.RoleFor), whose held start alone gives its worker work again
//     (ReturnFromChildren) — gets one start with no task and the ruleResume mark, enqueued
//     directly as admission's start of a role that does not own its member's phase is
//     (startMidPhaseMembers), so it waits for no slot. The outbox's start resumes the claim by
//     rule, paced as every launch is (supervise's reserveWake), and its pending task of no phase,
//     or of the phase and run its issue is still on, is sent on that resume, since a project
//     release does not retire it (supervise.SuspendSource.RetiresPhaseTask). A phase owner's
//     start names its phase, so the phase rules that read a queued start of the owner (StartFor,
//     OwedEntry, readyWorkerTask's cover) see it; any other role's names none, as an architect's
//     start names none, so the outbox's phase fence cannot end it when the phase moves while it
//     waits its turn. Its cover is read under both, the issue's phase and none, since a
//     promotion's start of such a role names the member's phase.
//   - The production check's role gets the open look's start again: a start carrying that look
//     (CheckLook), the check it belongs to and the look's id (record.ProductionCheck.CurrentLookID),
//     the shape startLook writes, without startLook's Looks++, which opens the next look rather
//     than this one, and without a new look id, which would end the task the claim kept. It is one
//     start an issue out of the workflow runs (the outbox's checkLookHolds, which finishes a start
//     with no look id or another one unrun). It carries no task: the look's own task is the one the
//     claim kept and is sent on the resume, and a task on this row would be delivered a second
//     time, since the outbox holds back no task of a start that names no phase.
//   - The agent of the open retro after the issue's close gets that retro's start again: a start
//     naming the retro's run (RetroRun) and no phase, the shape openRetroAfterClose writes, which
//     the outbox fences on that retro (its retroHolds) where it fences a phase's start on the
//     issue's standing. It carries no task, as the look's start carries none: the retro's own
//     task, which names its run, is the one the claim kept, and is sent on the resume.
//   - The architect of a closed tree's root, while the tree takes a retro's wake (RetroWakeOf),
//     gets that wake's start again: the shape retroWake writes, of the wake's kind and marked
//     RetroWake, which the outbox fences on the tree's retros (its retroWakeHolds). It carries no
//     task: the architect kept the task of the wake it was serving, which the send drops once the
//     tree takes the wake no more (supervise.Deps.RetroWakeHolds).
func (e *Engine) startReleaseStopped(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	stopped, err := e.store.SuspendedClaims(ctx, tx, project, supervise.SuspendedByProjectRelease)
	if err != nil || len(stopped) == 0 {
		return err
	}
	byKey := make(map[string]record.Issue, len(owners.issues))
	for _, issue := range owners.issues {
		byKey[issue.Key] = issue
	}
	candidates := make([]releaseStopped, 0, len(stopped))
	keys := make([]record.RoleRunKey, 0, len(stopped))
	for _, held := range stopped {
		issue, ok := byKey[held.Issue]
		if !ok || issue.Project != e.cfg.Project {
			continue
		}
		candidate := releaseStopped{held: held, issue: issue}
		if record.InWorkflow(issue) {
			root, ok := byKey[issue.Tree]
			if !ok {
				continue
			}
			if _, runs := owners.running[root.Key]; !runs {
				continue
			}
			candidate.root = root
		} else {
			out, err := OutOfWorkflowStartOf(ctx, e.store, tx, issue, held.Token, held.Role, e.now())
			if err != nil {
				return err
			}
			if !out.Starts() {
				continue
			}
			candidate.out = out
		}
		candidates = append(candidates, candidate)
		keys = append(keys, record.RunKey(held.Token, issue, held.Role))
	}
	if len(candidates) == 0 {
		return nil
	}
	runs, err := e.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return err
	}
	owned := make(map[claim.Token]*suspendedOwner, len(owners.suspended))
	for i := range owners.suspended {
		owned[owners.suspended[i].token] = &owners.suspended[i]
	}
	for _, stopped := range candidates {
		// Every cover check below reads only the queued rows that stand for the claim (ofClaim).
		run := ofClaim(runs[stopped.held.Token], project, stopped.issue.Key, stopped.held.Token)
		// The claim is read again with its run, and one no longer stopped by the release — a
		// resume between the two reads — is no longer this step's.
		if !run.Claim.ProjectReleased() {
			continue
		}
		// Only a claim of an issue in the workflow has an answer that starts nothing: one of an
		// issue taken out is a candidate only where its answer starts it.
		if !stopped.out.Starts() {
			if err := e.startStoppedClaim(ctx, tx, project, stopped, run, owned[stopped.held.Token]); err != nil {
				return err
			}
			continue
		}
		if stopped.out.Look != nil {
			if err := e.startStoppedLook(ctx, tx, project, stopped, run); err != nil {
				return err
			}
		}
		if stopped.out.RetroRun != 0 {
			if err := e.startStoppedRetro(ctx, tx, project, stopped, run); err != nil {
				return err
			}
		}
		if stopped.out.RetroWake {
			if err := e.startStoppedRetroWake(ctx, tx, stopped, run); err != nil {
				return err
			}
		}
	}
	return nil
}

// OutOfWorkflowStart is the start the daemon's boot gives a claim the project release stopped of
// an issue the workflow has taken out (startReleaseStopped), as OutOfWorkflowStartOf answers it:
// one of its three, the look's and the retro's together for a claim that is both the look's role
// and the retro's agent, and none for a claim the boot leaves as the release stopped it.
type OutOfWorkflowStart struct {
	// Look is the issue's open production check whose open look the claim's role works
	// (record.ProductionCheck.Role), nil for none.
	Look *record.ProductionCheck
	// RetroRun is the run of the issue's open retro after its close whose agent the claim is, 0
	// for none.
	RetroRun uint64
	// RetroWake is whether the claim is the architect of its tree's root while the tree takes a
	// retro's wake.
	RetroWake bool
}

// Starts is whether the boot starts the claim at all.
func (s OutOfWorkflowStart) Starts() bool { return s.Look != nil || s.RetroRun != 0 || s.RetroWake }

// OutOfWorkflowStartOf is the one rule of which claims of issue, an issue the workflow has taken
// out (not record.InWorkflow), the daemon's boot starts again after the project release stopped
// them, and with what start: token's claim of role is started, at now, where that issue still runs
// it. That is the role of an open production check of the issue while its look is open, which the
// release stopped mid-look (record.ProductionCheck.Role), and the agent of the issue's open retro
// after its close or the architect of a tree root while the tree takes a retro's wake, the claims
// a retro after a close holds a pod for, read by that one rule (RetroWakeOf). Each merge of an
// issue keeps its own check, so two checks can stand open side by side; the claim is started on
// the newest open check whose look is open and whose role is role, and a look of an older check
// the claim worked ends at its own bound (internal/daemon's checkLook). A claim that is both
// the look's role and the retro's agent (a check whose role is the implementer, which only a check
// opened before its role was recorded holds, since `production_check` takes only `off` or `tester`)
// is answered both, since the look's start alone would leave it stopped where the look ends before
// that start runs (startReleaseStopped). The look's role is never the architect, so it is answered
// no retro's wake. Every other claim of such an issue is its close's to stop, and the boot leaves
// it stopped.
// It is the one rule the boot's start (startReleaseStopped), the wait of a delivery for such a
// claim (internal/daemon's bootStartComing) and the release's line of each claim it stops
// (internal/daemon's bootLeaves) read, so they apply the same test, each at its own moment.
func OutOfWorkflowStartOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, role claim.Role,
	now time.Time) (OutOfWorkflowStart, error) {
	open, err := records.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	run, architect, err := RetroWakeOf(ctx, records, tx, issue, token, now)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	for i := len(open) - 1; i >= 0; i-- {
		if check := open[i]; check.Open() && check.LookOpen && check.Role == role {
			return OutOfWorkflowStart{Look: &check, RetroRun: run}, nil
		}
	}
	return OutOfWorkflowStart{RetroRun: run, RetroWake: architect}, nil
}

// LeftToTaskRestart is whether the daemon's boot leaves a claim of role on issue, an issue in the
// workflow, as the project release stopped it, for the restart of issue's stopped task: role is
// the role of the step whose process the task's stop stopped (StoppedStepRole), while that stop
// holds the issue, whether its architect stopped the task (stop_task) or a boot did for a role the
// deployment no longer defines (stopLostRoles). That role starts again only when its task does,
// by a start that sends it its work; every other start of it while the hold stands finishes at
// the outbox without acting, so a start of the boot's would leave the claim stopped by the
// release and every delivery for it waiting for a start that never runs. It is the one rule the
// boot's start (startStoppedClaim), the wait of a delivery for such a claim (internal/daemon's
// bootStartComing) and the release's line of each claim it stops (internal/daemon's bootLeaves)
// read, so they apply the same test, each at its own moment.
func LeftToTaskRestart(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, role claim.Role) (bool, error) {
	// Task "" asks for the step of the first stopped task while a task-stopped hold holds the
	// issue, the question the outbox's start asks of every start of a role.
	stopped, err := StoppedStepRole(ctx, records, tx, issue, "")
	return err == nil && stopped == role, err
}

// startStoppedLook gives the production check's role the release stopped mid-look the open
// look's start again, with the look's id, unless a start of that look that holds is already queued
// for the claim (run, the claim's own rows, startReleaseStopped): one the outbox's fence lets run
// (record.LookHolds), such as the boot's new task of a look RepairOpenChecks gave an id. A queued
// start of the look that gives no look id or another one finishes at that fence unrun, so it
// starts nothing and does not count.
func (e *Engine) startStoppedLook(ctx context.Context, tx pgx.Tx, project string, stopped releaseStopped, run record.RoleRun) error {
	issue, check := stopped.issue, *stopped.out.Look
	for _, queued := range run.Queued {
		look := supervise.CheckLook{Look: queued.Request.CheckLook, OpenedAt: queued.Request.CheckOpenedAt}
		if queued.Request.Op == "start" && record.LookHolds(&issue, &check, look, queued.Request.LookID) {
			return nil
		}
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, check.Role, stopped.held.Token)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role, Claim: named,
		Generation: issue.GenerationOf("start", check.Role), CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID(),
		RuleResume: true}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped on the production check look it was in",
		"issue", issue.Key, "role", check.Role, "look", check.Looks)
	return nil
}

// startStoppedRetro gives the agent of the open retro after the issue's close, which the project
// release stopped, that retro's start again, unless a start of that retro is already queued for
// the claim (run, the claim's own rows, startReleaseStopped): the start openRetroAfterClose writes,
// naming the retro's run and no phase, with no task, since the claim kept the retro's task, and
// the ruleResume mark.
func (e *Engine) startStoppedRetro(ctx context.Context, tx pgx.Tx, project string, stopped releaseStopped, run record.RoleRun) error {
	issue, role, retro := stopped.issue, stopped.held.Role, stopped.out.RetroRun
	for _, queued := range run.Queued {
		if queued.Request.Op == "start" && queued.Request.RetroRun == retro {
			return nil
		}
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, role, stopped.held.Token)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: named,
		Generation: issue.Generation, RetroRun: retro, RuleResume: true}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped on the retro after a close it was the agent of",
		"issue", issue.Key, "role", role, "run", retro)
	return nil
}

// startStoppedRetroWake gives the architect of a closed tree's root, which the project release
// stopped while the tree takes a retro's wake, that wake's start again, unless one is already
// queued (retroWakeQueued): the start retroWake writes, of the wake's kind and marked RetroWake,
// with no task, since the architect kept the task of the wake it was serving, and the ruleResume
// mark (startReleaseStopped).
func (e *Engine) startStoppedRetroWake(ctx context.Context, tx pgx.Tx, stopped releaseStopped, run record.RoleRun) error {
	if retroWakeQueued(run) {
		return nil
	}
	root, token := stopped.issue, string(stopped.held.Token)
	wake := wakeRow(root, claim.RoleArchitect, pods.WakeRoleMessage, token, 0, "")
	wake.RetroWake, wake.RuleResume = true, true
	if err := e.enqueue(ctx, tx, root.Key, wake); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a closed tree's root architect the project release stopped while its tree takes a retro's wake",
		"tree", root.Key, "architect", token)
	return nil
}

// ofClaim is run with only the queued rows that stand for token's claim
// (record.SuperviseRequest.ClaimOf), the rows the outbox acts on that claim with. RoleRuns gives a
// keyed agent's run every queued row of its role that names no claim, and such a row stands for
// the role's own token, so a start of that token would otherwise cover the keyed agent. A row
// whose named claim ClaimOf refuses, one of another project, stands for no claim of this daemon's
// and is left out: the outbox refuses it when it runs it.
func ofClaim(run record.RoleRun, project, issue string, token claim.Token) record.RoleRun {
	queued := make([]record.QueuedSupervise, 0, len(run.Queued))
	for _, q := range run.Queued {
		if of, err := q.Request.ClaimOf(project, issue); err == nil && of == token {
			queued = append(queued, q)
		}
	}
	run.Queued = queued
	return run
}

// startStoppedClaim gives a claim the project release stopped, of an issue in the workflow whose
// tree runs, its one start of the boot, unless a queued start covers it (startReleaseStopped) or
// the boot leaves it to its stopped task's restart (LeftToTaskRestart): a claim that works an open
// step of the issue, which the boot's read of the phase owners names with the scope of that
// step's task and the step's role (owner, from suspendedPhaseOwners; nil for a claim that works
// none), carries the entry it is behind, or else that step's phase's resume task, each read in
// that scope as startSuspendedOwner reads them; every other claim starts as a member with no phase
// and no task. Only a queued row that stands for the claim covers it: run holds only those
// (startReleaseStopped), and a run of the step's role read here is narrowed so too (ofClaim).
func (e *Engine) startStoppedClaim(ctx context.Context, tx pgx.Tx, project string, stopped releaseStopped, run record.RoleRun,
	owner *suspendedOwner) error {
	issue, root, role := stopped.issue, stopped.root, stopped.held.Role
	left, err := LeftToTaskRestart(ctx, e.store, tx, issue, role)
	if err != nil {
		return err
	}
	if left {
		e.logOnCommit(ctx, "workflow: the boot leaves a claim the project release stopped to its stopped task's restart", "issue", issue.Key,
			"role", role, "from", issue.Hold.From)
		return nil
	}
	if owner != nil {
		scope, stepRole, at := owner.scope, owner.role, owner.scope.at()
		stepRun := run
		if stepRole != role {
			read, err := e.store.RoleRun(ctx, tx, stopped.held.Token, issue, stepRole)
			if err != nil {
				return err
			}
			stepRun = ofClaim(read, project, issue.Key, stopped.held.Token)
		}
		if !StartFor(stepRun, root, issue.Generation, at) {
			return nil
		}
		entry, err := e.entryRunOn(ctx, tx, scope.issue, scope.walk, stepRole)
		if err != nil {
			return err
		}
		named, err := record.SuperviseClaimNamed(project, issue.Key, stepRole, stopped.held.Token)
		if err != nil {
			return err
		}
		if OwedEntry(stepRun, root, stepRole, entry.Entry.Entry) {
			if err := e.sendOwedEntry(ctx, tx, scope, stepRole, entry, nil, startMarks{ruleResume: true}); err != nil {
				return err
			}
			e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped behind the entry its run names on that entry's work",
				"issue", issue.Key, "role", stepRole, "phase", at, "entry", entry.Entry.Entry)
			return nil
		}
		// Level with its entry: the phase's resume task rides this start, so readyWorkerTask finds
		// the task held once the worker reports ready and writes no second start. It is enqueued
		// directly, as readyWorkerTask's is, and built by the same builder (startRequest), so it names
		// its step's plan task. Its marks are those of the boot's resume of a suspended owner level
		// with its entry (startSuspendedOwner, which adds reasserts), a level resume
		// (record.SuperviseRequest.LevelResume) marked ruleResume: its row fences the run's entry
		// while its delivery carries entry zero, and the ruleResume mark is what makes the outbox
		// read the claim's phase completion first and give it no task its session completed (the
		// daemon's start). readyWorkerTask's start carries no ruleResume, so it reads none. A turn
		// the release's ask interrupted records no completion (supervise.Machine.ReleaseAnswered).
		// The resume task is composed for the role's own step, a later step of a join among them
		// (TaskScope.of), as startSuspendedOwner composes it.
		resume, err := e.ResumeTask(ctx, tx, scope.of(stepRole))
		if err != nil {
			return err
		}
		request := startRequest(scope, stepRole, named, resume, entry.Entry.Entry, startMarks{resumeTask: true, resend: true, ruleResume: true})
		if err := e.enqueue(ctx, tx, issue.Key, request); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped", "issue", issue.Key, "role", stepRole,
			"phase", at, "ownsPhase", true)
		return nil
	}
	// The outbox's fence holds a start of the role to record.Issue.GenerationOf.
	generation := issue.GenerationOf("start", role)
	if !StartFor(run, root, generation, "") || !StartFor(run, root, generation, issue.Phase) {
		return nil
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, role, stopped.held.Token)
	if err != nil {
		return err
	}
	request := record.ReleaseStoppedStart(issue.Tree, role, named, generation)
	if err := e.enqueue(ctx, tx, issue.Key, request); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped", "issue", issue.Key, "role", role,
		"phase", issue.Phase, "ownsPhase", false)
	return nil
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
// workflow, its root does not linger, and its root is not itself waiting in the line for the
// tree to be opened. A lingering tree's claims stay suspended until re-admission runs the tree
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
		// opened its lifecycle and not closed it, the root does not linger, and the root is not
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
		// (suspendedRuns). Each owner's run is read under its step's role: a claim stored with the
		// role of its earlier step, such as a keyed agent the project release stopped before the
		// start of its next step ran, has its run of the step it works read again under that step's
		// role.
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
			held, ok := suspended[token]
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
			owners.suspended = append(owners.suspended, suspendedOwner{scope: scope, root: root, role: step.Role, token: token, run: run})
		}
	}
	return owners, nil
}

// suspendedRun is one suspended claim's run as suspendedRuns reads it: the run under role, the
// role the claim is stored with.
type suspendedRun struct {
	run  record.RoleRun
	role claim.Role
}

// suspendedRuns is the run of each stored claim of issue (record.Store.IssueClaims) whose claim
// stands suspended, by token, each under the role the claim is stored with, read in one batch of
// their runs (record.Store.RoleRuns). A claim of any role is read, since a claim stored with the
// role of its earlier step can work an open step of another role. Only a stored claim stands
// suspended, so an issue with none here has no suspended owner, and the boot's read of the owners
// (suspendedPhaseOwners) reads no open runs and no plan of it.
func (e *Engine) suspendedRuns(ctx context.Context, tx pgx.Tx, issue record.Issue) (map[claim.Token]suspendedRun, error) {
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
	suspended := make(map[claim.Token]suspendedRun, len(runs))
	for token, run := range runs {
		if run.Claim != nil && run.Claim.State == supervise.StateSuspended {
			suspended[token] = suspendedRun{run: run, role: roles[token]}
		}
	}
	return suspended, nil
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
