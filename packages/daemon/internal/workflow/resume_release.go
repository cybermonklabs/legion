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
	held  record.ReleaseStoppedClaim
	issue record.Issue
	root  record.Issue
	out   OutOfWorkflowStart
}

// startReleaseStopped starts each project-release claim again where its issue still needs it.
// It reads only claims the release marked (ReleaseStoppedClaims). The controller has no issue
// and its own keeper starts it. In a running tree a queued start of the exact claim can cover
// the restart, as can the start admission wrote for an entry the claim is behind. A stopped
// task's step waits for its own restart (LeftToTaskRestart).
//
// An issue out of the workflow starts only the claims that still work for it: its open look,
// its open retro, or the architect of its root while the tree takes a retro's finding. A claim
// that works both a look and a retro needs both starts unless each already has its own queued
// row. Serving only one would leave the other without a start if the first ended while queued.
//
// For a step owner behind its entry the start sends that entry's work. A level owner gets the
// phase's resume task unless it still has the task the release kept. Other starts carry no
// task; the claim's kept task, if it still holds, is sent when the claim comes back. The release
// mark, not RuleResume, tells the executor how to start the claim.
func (e *Engine) startReleaseStopped(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	stopped, err := e.store.ReleaseStoppedClaims(ctx, tx, project)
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
	owned := make(map[claim.Token]*queuedOwner, len(owners.queued))
	for i := range owners.queued {
		owned[owners.queued[i].token] = &owners.queued[i]
	}
	for _, stopped := range candidates {
		// RoleRuns matches the claim name, role and generation before decoding a queued row.
		run := runs[stopped.held.Token]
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
// (record.LookHolds), such as the boot's new task of a look RepairOpenChecks gave an id. An
// unreadable row of the claim also holds the start back. A readable start with the wrong look
// ID finishes at the fence without starting anything and does not count.
func (e *Engine) startStoppedLook(ctx context.Context, tx pgx.Tx, project string, stopped releaseStopped, run record.RoleRun) error {
	issue, check := stopped.issue, *stopped.out.Look
	for _, queued := range run.Queued {
		if queued.Unreadable != nil {
			return nil
		}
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
		Generation: issue.GenerationOf("start", check.Role), CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID()}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped on the production check look it was in",
		"issue", issue.Key, "role", check.Role, "look", check.Looks)
	return nil
}

// startStoppedRetro gives the agent of the open retro after the issue's close, which the project
// release stopped, that retro's start again, unless a start of that retro is already queued for
// the claim, or it has a queued row this build cannot read. The new start names the retro's run
// with no phase or task, since the claim kept the retro's task.
func (e *Engine) startStoppedRetro(ctx context.Context, tx pgx.Tx, project string, stopped releaseStopped, run record.RoleRun) error {
	issue, role, retro := stopped.issue, stopped.held.Role, stopped.out.RetroRun
	for _, queued := range run.Queued {
		if queued.Unreadable != nil || queued.Request.Op == "start" && queued.Request.RetroRun == retro {
			return nil
		}
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, role, stopped.held.Token)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: named,
		Generation: issue.GenerationOf("start", role), RetroRun: retro}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped on the retro after a close it was the agent of",
		"issue", issue.Key, "role", role, "run", retro)
	return nil
}

// startStoppedRetroWake gives the architect of a closed tree's root, which the project release
// stopped while the tree takes a retro's wake, that wake's start again, unless one is already
// queued (retroWakeQueued): the start retroWake writes, of the wake's kind and marked RetroWake,
// with no task, since the architect kept the task of the wake it was serving.
func (e *Engine) startStoppedRetroWake(ctx context.Context, tx pgx.Tx, stopped releaseStopped, run record.RoleRun) error {
	if retroWakeQueued(run) {
		return nil
	}
	root, token := stopped.issue, string(stopped.held.Token)
	wake := wakeRow(root, claim.RoleArchitect, pods.WakeRoleMessage, token, "")
	wake.RetroWake = true
	if err := e.enqueue(ctx, tx, root.Key, wake); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a closed tree's root architect the project release stopped while its tree takes a retro's wake",
		"tree", root.Key, "architect", token)
	return nil
}

// startStoppedClaim gives a claim the project release stopped, of an issue in the workflow whose
// tree runs, its one start of the boot, unless a queued start covers it (startReleaseStopped) or
// the boot leaves it to its stopped task's restart (LeftToTaskRestart): a claim that works an open
// step of the issue, which the boot's read of the phase owners names with the scope of that
// step's task and the step's role (owner, from queuedPhaseOwners; nil for a claim that works
// none), carries the entry it is behind or its phase's resume task. Other claims start as
// members with no phase or task.
func (e *Engine) startStoppedClaim(ctx context.Context, tx pgx.Tx, project string, stopped releaseStopped, run record.RoleRun,
	owner *queuedOwner) error {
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
			stepRun, err = e.store.RoleRun(ctx, tx, stopped.held.Token, issue, stepRole)
			if err != nil {
				return err
			}
		}
		if !stepRun.Claim.ProjectReleased() || !StartFor(stepRun, root, issue.Generation, at) {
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
			if err := e.sendOwedEntry(ctx, tx, scope, stepRole, entry, nil, startMarks{}); err != nil {
				return err
			}
			e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped behind the entry its run names on that entry's work",
				"issue", issue.Key, "role", stepRole, "phase", at, "entry", entry.Entry.Entry)
			return nil
		}
		// Enqueue a level resume directly, with the same plan task and entry fence as
		// readyWorkerTask. The retained task, if any, takes precedence when the claim starts.
		resume, err := e.ResumeTask(ctx, tx, scope.of(stepRole))
		if err != nil {
			return err
		}
		request := startRequest(scope, stepRole, named, resume, entry.Entry.Entry, startMarks{resumeTask: true, resend: true})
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
