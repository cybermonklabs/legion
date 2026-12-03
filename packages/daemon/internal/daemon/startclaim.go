package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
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
// left as they stand: a running claim that records no agent takes the start's agent when the start's
// task is queued (supervise's queue), not here.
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
	suspended, err := suspendClaim(ctx, machine, supervise.RequestSuspend{Claim: held.Token, By: supervise.SuspendedByDaemon, Reason: reason})
	if err != nil {
		return err
	}
	if !suspended.RunsNothing() {
		return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn", payload.Role, issue.Key, held.Token)
	}
	return nil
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

// workflowStart is whether payload is a start of a step's worker in the workflow: no look of the
// production check and no start of the retro Legion runs after a close (its agent's or the tree
// root's architect's for a finding of it, payload.RetroRun and payload.RetroWake). Such a start is
// retired where its issue has left the workflow, and fenced on the issue's generation, phase and
// entry, where a look is fenced on its check and a retro on its run.
func workflowStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook == 0 && payload.RetroRun == 0 && !payload.RetroWake
}

// servesGeneration is whether payload's start serves the issue's current run.
func servesGeneration(payload record.SuperviseRequest, issue record.Issue) bool {
	return payload.Generation == issue.Generation
}

// servesPhase is whether the issue still holds the phase payload's start was queued for
// (record.Issue.HoldsStart); a start of no phase is held to its generation alone.
func servesPhase(payload record.SuperviseRequest, issue record.Issue) bool {
	return payload.Phase == "" || issue.HoldsStart(payload)
}

// servesEntry is whether payload's entry is not below roleEntry, the entry the role's phases row
// stands at now (record.PhaseRow.Entry): a row below that number carries work a later entry of the
// same phase has superseded.
func servesEntry(payload record.SuperviseRequest, roleEntry int64) bool {
	return payload.Entry >= roleEntry
}

// whyRetroDoesNotHold is why the retro Legion runs after a close of the run payload names is no work
// of token, the claim the start reached, read from the issue and the run's retro, and "" where it
// holds: the run's record holds a retro after the close open, token is its agent, and the issue is
// out of the workflow.
func whyRetroDoesNotHold(issue record.Issue, retro *record.RunRetro, token claim.Token) string {
	switch {
	case retro == nil:
		return "the issue has no record of the run"
	case record.InWorkflow(issue):
		return fmt.Sprintf("the issue runs again (%s, %s)", issue.Phase, issue.Status)
	case !retro.AfterClose():
		return "no retro after a close was opened on the run"
	case !retro.Open():
		return fmt.Sprintf("the retro ended %s, by its %s", retro.Outcome, retro.EndedBy)
	case retro.Agent != token:
		return fmt.Sprintf("the retro is %s's", retro.Agent)
	}
	return ""
}
