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
// work before it is not cut off mid-turn, and the start waits while the claim still runs: an
// event wait for any change of the claim (errStepClaimRuns, claimWait, record.WaitForClaim). The
// suspension's landing is such a change, which the machine tells (supervise.Deps.ClaimChanged), so
// the row is due at once when the claim runs nothing, and the decision that brings it back then
// leaves the session behind and records the start's agent (revive).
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
		return claimWait(held.Token, issue.Tree,
			wait.Errorf("the %s's start on %s waits for its claim %s to end its turn: %w", payload.Role, issue.Key, held.Token, errStepClaimRuns))
	}
	return nil
}

// errStepClaimRuns is the wait of a start whose claim the step preparation asked to suspend and
// that still runs (prepareClaimForStep). The claim holds that suspension until its turn ends or,
// while it launches, until its agent is ready (supervise.ErrSuspendHeld); or it refused the
// suspension because a crashed daemon left its launch unreconciled (launch_uncertain, a
// supervise.RefusedError), and then no suspension is held. Either way the row waits until the claim
// runs nothing (supervise.Claim.RunsNothing), which claimKeyWaits rechecks. It does not wait until
// no suspension is held: the refused suspension would read as ended at once, and the row would run
// again at once after every retry.
var errStepClaimRuns = wait.New("the claim runs until its step suspension lands")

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
// acts otherwise. The wait is one for any change of the claim (errStepSuspensionResolves,
// claimWait, record.WaitForClaim): that agent's start brings the claim back, clearing the mark, a
// change the machine tells (supervise.Deps.ClaimChanged), which makes the row due at once. The
// issue moving past that step also makes the old step's claim key due, in the transaction that
// moves its phase or task's place (workflow's moveTask). It reads the claim once, and the outbox
// calls it below the fences that finish a start. finished is whether the row is done; a wait is
// an error.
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
		r.log.Debug("outbox start names no agent and must act on a claim the daemon suspended for the step the issue stands at; waiting for its step's agent start",
			"row", row.ID, "issue", issue.Key, "role", payload.Role, "stepAgent", stepAgent)
		return false, claimWait(held.Token, issue.Tree,
			wait.Errorf("the %s start on %s waits for the claim's step suspension to resolve for the step's agent: %w", payload.Role, issue.Key, errStepSuspensionResolves))
	}
	r.log.Debug("outbox start names no agent on a claim whose step suspension the issue has moved past; acting on it",
		"row", row.ID, "issue", issue.Key, "role", payload.Role)
	return false, nil
}

// errStepSuspensionResolves is the wait of a start that names no agent and must act on a claim
// the step preparation suspended for the step the issue stands at (startOnStepSuspension): the row
// waits until the claim no longer reads step-suspended (supervise.Claim.StepSuspends), which
// claimKeyWaits rechecks.
var errStepSuspensionResolves = wait.New("the claim's step suspension waits for the start of its step's agent")

// workflowStart is whether payload is a start of a role in the workflow: not a look of the
// production check (payload.CheckLook), not a wake or a cancelled release's resume of a checker
// that waits between looks (checkWaitStart), and not a start of the retro after a close
// (afterCloseStart). A phase worker's start, an architect's, a wake that serves neither the check
// nor the retro, and a news start are all of this kind. Such a start is retired where its issue
// has left the workflow, and fenced on the issue's generation, phase and entry, where a look is
// fenced on its check, a checker's resume on its open check and worker claim
// (workflow.CheckWakeOf), and a retro on its run.
func workflowStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook == 0 && !checkWaitStart(payload) && !afterCloseStart(payload)
}

// checkWaitStart resumes a released checking session without opening a look. It reuses the
// check opening as its fence, so an older daemon can still decode the row.
func checkWaitStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook == 0 && !payload.CheckOpenedAt.IsZero() && (payload.WakeKind != "" || payload.ReleaseResume)
}

// entryHolds is whether a task of taskEntry still holds against roleEntry, the entry the role's
// phases row stands at now (record.PhaseRow.Entry): a task of an entry below the row's is work a
// later entry of the same phase and run has superseded. Its callers read it under a task of an
// entry (taskEntry > 0), where roleEntry is the row's.
func entryHolds(taskEntry, roleEntry int64) bool {
	return taskEntry >= roleEntry
}
