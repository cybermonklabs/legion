package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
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
// session is another agent's has that session ended, keeping it (endClaim, supervise.RequestEnd),
// so the steps of one key follow one another across agents. A claim in a turn answers the end
// supervise.ErrInTurn and changes nothing, so the work before it is not cut off mid-turn, and the
// start is a wait (wait.ErrWaiting) on the row's backoff while the claim still runs. Once it runs
// nothing the spawn that brings it back leaves the session behind and records the start's agent
// (revive).
//
// A phase start and a retro's start name a step; a start of no phase and no retro names none, so it
// ends nothing. A claim of the agent of its work, and a running claim that records no agent, are
// left as they stand here; a running claim that records no agent takes the start's agent at the
// acknowledgement of its task (the rule Delivery.Agent owns).
//
// The end is judged on issue and work as the outbox's fences read them, which a move that commits
// between that read and this decision can leave stale: a claim ended for a step the issue has
// since left. The start of the issue's new step, which names its own agent, brings the claim back
// for it (revive), as any start of the agent whose work the claim next does, so that stale end
// costs the turn before it nothing. A start that names no agent — the merge, a walk with no plan
// rows and a step of the key owner name none — does not bring such a claim back while the step
// the issue stands at is another agent's; the outbox decides it (startOnAnotherAgentsSession).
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
	ended, err := endClaim(ctx, machine, supervise.RequestEnd{Claim: held.Token, Reason: reason})
	if err != nil {
		return err
	}
	if !ended.RunsNothing() {
		return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn", payload.Role, issue.Key, held.Token)
	}
	return nil
}

// endClaim asks machine's claim to end its session as request names it (supervise.RequestEnd),
// tolerating a claim in a turn (supervise.ErrInTurn) or a refusal for the state it is in (a
// RefusedError), and answers the claim as it stands after (supervise.Machine.Claim): the daemon
// ends a running claim so, keeping its session, and reads whether it still runs (RunsNothing) to
// answer a wait or leave it running, each the same two steps.
func endClaim(ctx context.Context, machine *supervise.Machine, request supervise.RequestEnd) (supervise.Claim, error) {
	err := machine.Handle(ctx, request)
	var refused *supervise.RefusedError
	if err != nil && !errors.Is(err, supervise.ErrInTurn) && !errors.As(err, &refused) {
		return supervise.Claim{}, fmt.Errorf("end the session of claim %s (%s): %w", request.Claim, request.Reason, err)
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
// rule resume (RuleResume, workflow's started) and a wake (WakeKind, which workflow's wakeRow sets).
func resumeOrWake(payload record.SuperviseRequest) bool {
	return payload.RuleResume || payload.WakeKind != ""
}

// sessionWakeStale is whether payload is the start a message queued for a role whose session had
// ended (workflow's sessionWake for a tree root's architect, or the notice core's start of any
// role, startSessionEnded: a wake of a message kind that is no retro's wake, and for a role but the
// architect no first message's start), and held, its claim, runs again: another start brought it
// back first. Its task says the session ended and this start is for a message, which a running
// session would read as untrue, so such a start finishes without acting.
func sessionWakeStale(payload record.SuperviseRequest, held supervise.Claim) bool {
	switch payload.WakeKind {
	case pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic:
	default:
		return false
	}
	if payload.RetroWake || payload.Role != claim.RoleArchitect && payload.FirstMessage {
		return false
	}
	return held.State != supervise.StateQueued
}

// startOnAnotherAgentsSession decides a start that names no agent on a queued claim whose recorded
// session is of an agent other than the one the step the issue stands at names for the start's
// role (workflow.StandingStepAgent, supervise.Claim.SessionOfAnotherAgent): a spawn would run the
// step in that other agent's session. A resume or a wake naming none (resumeOrWake) — the boot's
// resume, a wake — finishes here, above StartedBy, since the start of the step's agent brings the
// claim back for it (prepareClaimForStep, revive). A start that must act — a production check's
// look, an owner's step — waits for that start. Where the issue stands at no step of this role, or
// at one whose agent's session the claim holds, the start acts. It reads the claim once, and the
// outbox calls it below the fences that finish a start. finished is whether the row is done; a
// wait is an error.
func (r *outbox) startOnAnotherAgentsSession(ctx context.Context, row record.OutboxRow, issue record.Issue,
	payload record.SuperviseRequest, machine *supervise.Machine, found bool) (finished bool, err error) {
	if !found || payload.Agent != "" {
		return false, nil
	}
	held := machine.Claim()
	if held.State != supervise.StateQueued || held.SessionAgent == "" {
		return false, nil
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
	if !standsInStep || stepRole != payload.Role || !held.SessionOfAnotherAgent(stepAgent) {
		return false, nil
	}
	if resumeOrWake(payload) {
		r.log.Info("outbox resume or wake names no agent and would run the session of another agent than its step's; finished without acting",
			"row", row.ID, "issue", issue.Key, "role", payload.Role, "wake", payload.WakeKind, "stepAgent", stepAgent)
		return true, nil
	}
	r.log.Info("outbox start names no agent and must act on a claim whose session is another agent's than the step the issue stands at; waiting for its step's agent start",
		"row", row.ID, "issue", issue.Key, "role", payload.Role, "stepAgent", stepAgent)
	return false, routineWaiting{err: wait.Errorf("the %s start on %s waits for the start of its step's agent", payload.Role, issue.Key)}
}

// workflowStart is whether payload is a start of a role in the workflow: not a look of the
// production check (payload.CheckLook), not a wake of a checker that waits between looks
// (checkWaitStart), and not a start of the retro after a close (afterCloseStart). A phase worker's
// start, an architect's, a wake that serves neither the check
// nor the retro, and a news start are all of this kind. Such a start is retired where its issue
// has left the workflow, and fenced on the issue's generation, phase and entry, where a look is
// fenced on its check, a checker's resume on its open check and worker claim
// (workflow.CheckWakeOf), and a retro on its run.
func workflowStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook == 0 && !checkWaitStart(payload) && !afterCloseStart(payload)
}

// checkWaitStart is a wake of a checking session between looks, which opens no look. It reuses the
// check opening as its fence, so an older daemon can still decode the row.
func checkWaitStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook == 0 && !payload.CheckOpenedAt.IsZero() && payload.WakeKind != ""
}

// entryHolds compares a task's entry with the current entry of its stored run, or the
// architect's own row. A later entry supersedes an older task.
func entryHolds(taskEntry, roleEntry int64) bool {
	return taskEntry >= roleEntry
}
