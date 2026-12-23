package workflow

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
// issue's plan defines on a model the deployment no longer lists (stopLostRoles). That role starts
// again only when its task does,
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
		if queued.Request.Op == "start" && record.LookHolds(&issue, &check, stopped.held.Role, look, queued.Request.LookID) {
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
