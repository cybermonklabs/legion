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

type releaseStopped struct {
	held  record.SuspendedClaim
	issue record.Issue
	root  record.Issue
	out   OutOfWorkflowStart
}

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
		run := ofClaim(runs[stopped.held.Token], project, stopped.issue.Key, stopped.held.Token)
		if !run.Claim.ProjectReleased() {
			continue
		}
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
	Look      *record.ProductionCheck
	RetroRun  uint64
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
	stopped, err := StoppedStepRole(ctx, records, tx, issue, "")
	return err == nil && stopped == role, err
}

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
