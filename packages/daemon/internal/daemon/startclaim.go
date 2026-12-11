package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// prepareClaimForStep readies machine's claim for the start of a phase worker or of the retro
// Legion runs after the issue's close, before the start brings the claim back. The steps of one
// key are one claim, and its next step, or the retro after that close, may be of another agent than
// the one whose session it holds (work.Agent, supervise.Claim.SessionAgent): a running claim whose
// session is another agent's is suspended, as the daemon and keeping its session (suspendClaim), so
// the steps of one key follow one another across agents. A claim in a turn holds the suspension for
// the turn's end and a launching one until its agent is ready (supervise's suspend rows), so the
// work before it is not cut off mid-turn, and the start is a wait (wait.ErrWaiting) on the row's
// backoff while the claim still runs. Once it runs nothing the decision that brings it back leaves
// the session behind and records the start's agent (revive).
//
// A phase start and a retro's start name a step; a start of no phase and no retro names none, so it
// suspends nothing. A claim of the agent of its work, and a running claim that records no agent, are
// left as they stand here; a running claim that records no agent takes the start's agent at the
// acknowledgement of its task (the rule Delivery.Agent owns).
//
// The suspension is judged on issue and work as the outbox's fences read them, which a move that
// commits between that read and this decision can leave stale: a claim suspended for a step the
// issue has since left. The start of the issue's new step, which names its own agent, brings the
// claim back for it (revive), as any start of the agent whose work the claim next does, so that
// stale suspension costs the turn before it nothing. A start that names no agent — the merge, a walk
// with no plan rows and a step of the key owner name none — does not bring such a claim back; the
// outbox decides it (startOnStepSuspension).
func (r *outbox) prepareClaimForStep(ctx context.Context, machine *supervise.Machine, issue record.Issue,
	payload record.SuperviseRequest, work supervise.StartWork) error {
	held := machine.Claim()
	if held.RunsNothing() {
		return nil
	}
	if !((payload.Phase != "" || payload.RetroRun > 0) && held.SessionOfAnotherAgent(work.Agent)) {
		return nil
	}
	reason := fmt.Sprintf("its claim's next work on %s is another agent's", issue.Key)
	suspended, err := suspendClaim(ctx, machine, supervise.RequestSuspend{Claim: held.Token, By: supervise.SuspendedByDaemon, Reason: reason, StepSuspend: true})
	if err != nil {
		return err
	}
	if !suspended.RunsNothing() {
		return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn", payload.Role, issue.Key, held.Token)
	}
	return nil
}

// roleDefinitionChanged is why machine's claim runs a process launched under another definition of
// its role than a launch of it would run now, and "" where it does not: the definition the launch of
// that process was built for, which the claim keeps over a restart
// (supervise.Claim.LaunchedDefinition), against the one the supervisor's spec builder resolves from
// the plan in force (roleDefinition), both "" for a role no plan defines. So a version of the plan
// taken at any moment after the launch was built — before its agent came up, after, or before a
// restart of this daemon — reads as a change, and a version that gives the role block unchanged
// reads as none (claimRole.fingerprint).
//
// The claim's definition is the process's only while the claim's generation is the one that launch
// wrote (supervise.Claim.LaunchedGeneration). A release that keeps no definition, run in between
// after a rollback that skipped the way back, launched the process the claim records at a later
// generation and left the definition as this release wrote it, so that process is read as running
// no plan's definition, as a process of the release before this one is, and as changed where the
// plan in force defines its role.
//
// A claim that records no process has none to compare: one whose launch failed or was cut short
// after it let its process go, waiting to be tried again or for a suspension, or whose paced launch
// has not run. No start of it is in flight while Claim answers, since a launch holds the machine
// through its start, and the try that starts its next process builds its spec then, from the plan
// in force (supervise's spawnSpec). Neither has a claim that runs nothing, and an outbox with no
// reader of the definition (a test's) compares nothing.
func (r *outbox) roleDefinitionChanged(ctx context.Context, machine *supervise.Machine) (string, error) {
	held := machine.Claim()
	if r.roleDefinition == nil || held.RunsNothing() || held.Locator == nil {
		return "", nil
	}
	current, err := r.roleDefinition(ctx, held)
	if err != nil {
		return "", err
	}
	recorded := held.LaunchedGeneration == held.Generation
	launched := held.LaunchedDefinition
	if !recorded {
		launched = ""
	}
	switch {
	case launched == current:
		return "", nil
	case !recorded:
		return fmt.Sprintf("a release that records no definition of its role %s launched its process on %s", held.Role, held.Issue), nil
	}
	return fmt.Sprintf("the definition of its role %s on %s changed since its process launched", held.Role, held.Issue), nil
}

// suspendClaim asks machine's claim to suspend as request names it, tolerating a suspension the
// machine holds for a turn to end (supervise.ErrSuspendHeld) or refuses for the state it is in (a
// RefusedError), and answers the claim as it stands after (supervise.Machine.Claim): the daemon
// suspends a running claim so, keeping its session, and reads whether it still runs (RunsNothing)
// to answer a wait or leave it running, each the same two steps.
func suspendClaim(ctx context.Context, machine *supervise.Machine, request supervise.RequestSuspend) (supervise.Claim, error) {
	err := machine.Handle(ctx, request)
	var refused *supervise.RefusedError
	if err != nil && !errors.Is(err, supervise.ErrSuspendHeld) && !errors.As(err, &refused) {
		return supervise.Claim{}, fmt.Errorf("suspend claim %s (%s): %w", request.Claim, request.Reason, err)
	}
	return machine.Claim(), nil
}

// afterCloseStart is whether payload is a start that runs after the issue's close: the agent of the
// retro Legion runs then (payload.RetroRun), or the tree root's architect woken for a finding of it
// (payload.RetroWake). Such a start is fenced on its run's open retro, not the issue's generation
// and phase, and runs in a tree past its linger.
func afterCloseStart(payload record.SuperviseRequest) bool {
	return payload.RetroRun > 0 || payload.RetroWake
}

// resumeOrWake is whether payload is a resume or a wake, each carrying a mark of its own: the boot's
// rule resume (RuleResume, workflow's started), a cancelled idle release's resume (ReleaseResume, the
// daemon's releaseResume) and a wake (WakeKind, which workflow's wakeRow, PauseWakeRow and the retro
// wake set).
func resumeOrWake(payload record.SuperviseRequest) bool {
	return payload.RuleResume || payload.ReleaseResume || payload.WakeKind != ""
}

// startOnStepSuspension decides a start that names no agent on a claim the step preparation suspended
// as the daemon for another step's or the retro's agent (supervise.Claim.StepSuspends): the claim
// holds that agent's session. A resume or a wake naming none (resumeOrWake) — the boot's rule resume,
// a cancelled idle release's resume, a wake — would run it into that session, so it finishes here,
// above StartedBy. A start that must act — a production check's look, an owner's step — decides on the
// step the issue stands at now (workflow.StandingStepAgent): while that step is this role's and names
// an agent other than the claim's session (Claim.SessionOfAnotherAgent), the start of that agent is
// still to come and resolves the suspension (prepareClaimForStep, revive), so this start waits, and
// acts otherwise. It reads the claim once, and the outbox calls it below
// the fences that finish a start. finished is whether the row is done; a wait is an error.
func (r *outbox) startOnStepSuspension(ctx context.Context, row record.OutboxRow, issue record.Issue,
	payload record.SuperviseRequest, machine *supervise.Machine, found bool) (finished bool, err error) {
	if !found || payload.Agent != "" {
		return false, nil
	}
	held := machine.Claim()
	if !held.StepSuspends() {
		return false, nil
	}
	if resumeOrWake(payload) {
		r.log.Info("outbox resume or wake names no agent and would run a claim the daemon suspended for a step of another agent; finished without acting",
			"row", row.ID, "issue", issue.Key, "role", payload.Role, "wake", payload.WakeKind)
		return true, nil
	}
	var stepRole claim.Role
	var stepAgent stepplan.AgentID
	var standsInStep bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stepRole, stepAgent, standsInStep, err = workflow.StandingStepAgent(ctx, r.records, tx, issue)
		return err
	}); err != nil {
		return false, err
	}
	if standsInStep && stepRole == payload.Role && held.SessionOfAnotherAgent(stepAgent) {
		r.log.Info("outbox start names no agent and must act on a claim the daemon suspended for the step the issue stands at; waiting for its step's agent start",
			"row", row.ID, "issue", issue.Key, "role", payload.Role, "stepAgent", stepAgent)
		return false, routineWaiting{err: wait.Errorf("the %s start on %s waits for the claim's step suspension to resolve for the step's agent", payload.Role, issue.Key)}
	}
	r.log.Info("outbox start names no agent on a claim whose step suspension the issue has moved past; acting on it",
		"row", row.ID, "issue", issue.Key, "role", payload.Role)
	return false, nil
}

// workflowStart is whether payload is a start of a role in the workflow: not a look of the
// production check (payload.CheckLook) and not a start of the retro after a close (afterCloseStart).
// A phase worker's start, an architect's, a non-retro wake's and a news start's are all of this
// kind.
// Such a start is retired where its issue has left the workflow, and fenced on the issue's
// generation, phase and entry, where a look is fenced on its check and a retro on its run.
func workflowStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook == 0 && !afterCloseStart(payload)
}

// entryHolds is whether a task of taskEntry still holds against roleEntry, the entry the role's
// phases row stands at now (record.PhaseRow.Entry): a task of an entry below the row's is work a
// later entry of the same phase and run has superseded. Its callers read it under a task of an
// entry (taskEntry > 0), where roleEntry is the row's.
func entryHolds(taskEntry, roleEntry int64) bool {
	return taskEntry >= roleEntry
}
