package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// prepareClaimForStep readies machine's claim, token, for the start of a phase entry (payload,
// phaseEntry) or of the retro Legion runs after the issue's close (retroAgentStart), before the
// start brings the claim back. The steps of one key are one claim, and its next step, or the retro
// after that close, may be of another agent than the one whose session it holds (work.Agent, the
// start's agent, startAgent, and supervise.Claim.SessionAgent). The process the claim may still run
// was started for the work before it, so the start asks that process to suspend, as the daemon and
// keeping its session, and is a wait (wait.ErrWaiting) on the row's backoff while the claim still
// runs: a claim in a turn holds the suspension for the turn's end and a launching one until its
// agent is ready (supervise's suspend rows), as stopElsewhere's suspension is held, so the work
// before it is not cut off mid-turn. Once the claim runs nothing the decision that brings it back
// leaves the session behind and records the start's agent (supervise.StartWork.Agent). A claim of
// the agent of its work, and a start of no phase entry and no retro — a wake, a resume brings back —
// are left as they stand.
//
// ctx carries the start's standing (stepStanding): its step's (stepStands) or its retro's
// (retroStands). The suspension judges it under the machine's lock: a step the issue left, or a
// retro that ended, before it is supervise.ErrStepLeft, with nothing of the claim changed, and work
// that stands commits the start (supervise.Standing). The outbox's start finishes a row so refused
// without acting, since the start of the step the issue stands in now readies its claim in the same
// way, and a retro that has ended is one its report, its bound or a todo ended.
func (r *outbox) prepareClaimForStep(ctx context.Context, machine *supervise.Machine, row record.OutboxRow, issue record.Issue, token claim.Token,
	payload record.SuperviseRequest, work supervise.StartWork) error {
	held := machine.Claim()
	step := phaseEntry(payload)
	retro := retroAgentStart(payload)
	if !((step || retro) && held.SessionOfAnotherAgent(work.Agent)) {
		return nil
	}
	if held.RunsNothing() {
		return nil
	}
	reason := fmt.Sprintf("its claim's next step on %s is another agent's", issue.Key)
	if retro {
		reason = fmt.Sprintf("its claim's next work on %s is another agent's", issue.Key)
	}
	return suspendUntilIdle(ctx, machine, token, reason, func(held supervise.Claim) error {
		return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn", payload.Role, issue.Key, token)
	})
}

// phaseEntry is whether payload is the start of a phase entry: it carries an entry and names a
// phase. That is the one start held to its entry by the entry fence of supervise, and one whose
// first act on its claim to pass under the machine's lock judges its work again there
// (stepStanding).
func phaseEntry(payload record.SuperviseRequest) bool {
	return payload.Entry > 0 && payload.Phase != ""
}

// lookStart is whether a start is of a look of its issue's production check (workflow's startLook),
// a start of the check's role that names no phase and no entry: record's validation holds a look
// to a start of the implementer or the tester with no phase.
func lookStart(payload record.SuperviseRequest) bool {
	return payload.CheckLook > 0
}

// retroAgentStart is whether a start is of the agent of the retro Legion runs after its issue's
// close (workflow's openRetroAfterClose, or a wake or a cancelled release's resume of that agent):
// a start that carries the run (record.SuperviseRequest.RetroRun).
func retroAgentStart(payload record.SuperviseRequest) bool {
	return payload.RetroRun > 0
}

// stepStanding is ctx carrying the standing of the work the start (payload) is for
// (supervise.Standing): the step of a phase entry (phaseEntry, stepStands), the look of the
// issue's production check (lookStart, lookStands), or the retro after the issue's close
// (retroAgentStart, retroStands), which token, the claim the start reached, must still work. It is
// the one standing of the start: the acts that make the claim ready for that work and record its
// agent (prepareClaimForStep, supervise.Machine.TakeSessionFor) each judge it under the machine's
// lock, and the first of them to pass commits the start. A start of none of them is answered ctx
// as it is, and those acts judge nothing.
func (r *outbox) stepStanding(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) context.Context {
	switch {
	case phaseEntry(payload):
		return supervise.Standing(ctx, func(ctx context.Context) (bool, error) { return r.stepStands(ctx, row, payload) })
	case lookStart(payload):
		return supervise.Standing(ctx, func(ctx context.Context) (bool, error) { return r.lookStands(ctx, row, payload, token) })
	case retroAgentStart(payload):
		return supervise.Standing(ctx, func(ctx context.Context) (bool, error) { return r.retroStands(ctx, row, payload, token) })
	}
	return ctx
}

// suspendUntilIdle asks machine's claim to suspend, as the daemon and keeping its session, and is
// waiting's wait (wait.ErrWaiting) while the claim still runs a process: a claim in a turn holds the
// suspension for the turn's end and a launching one until its agent is ready (supervise's suspend
// rows), so the step before is not cut off mid-turn, and the start waits on the row's backoff. A
// suspension the machine holds (supervise.ErrSuspendHeld) or refuses for the state it is in is no
// failure: the claim's state answers. ctx carries the start's standing where it has one
// (supervise.Standing), which the suspension judges under the machine's lock. Its one caller is
// the suspension a start asks of a claim that runs, for another agent's session
// (prepareClaimForStep).
func suspendUntilIdle(ctx context.Context, machine *supervise.Machine, token claim.Token, reason string, waiting func(held supervise.Claim) error) error {
	err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: reason})
	var refused *supervise.RefusedError
	if err != nil && !errors.Is(err, supervise.ErrSuspendHeld) && !errors.As(err, &refused) {
		return fmt.Errorf("suspend claim %s (%s): %w", token, reason, err)
	}
	if held := machine.Claim(); !held.RunsNothing() {
		return waiting(held)
	}
	return nil
}

// stepStands says whether the step a start of a phase entry (payload) is for is still the work its
// issue asks of the role, read from the record again: whether every fence of the outbox's run of
// the row holds — the issue's generation, the phase it serves and the entry its role stands at. They
// are the start's own fences (supervise), which the first act the start asks of its claim to pass
// under the machine's lock — the suspension, or the record of its agent on a running claim that
// records none — judges again there, and so commits the start (stepStanding), since a move or a
// later entry can commit between the fences' read and that lock.
func (r *outbox) stepStands(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (bool, error) {
	return r.standsAgain(ctx, row, "step", func(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
		if payload.Generation != issue.Generation {
			return false, nil
		}
		if payload.Phase != "" && !issue.HoldsStart(payload) {
			return false, nil
		}
		if payload.Entry > 0 && payload.Phase != "" {
			rows, err := r.records.Phases(ctx, tx, row.Issue)
			if err != nil {
				return false, err
			}
			if payload.Entry < record.PhaseRowOf(rows, payload.Role).Entry {
				return false, nil
			}
		}
		return true, nil
	})
}

// lookStands says whether the look a production check's start (payload) is for is still work of
// token, the claim the start reached, read from the record again: the look is still open in the
// check the row names, with the issue out of the workflow (WhyLookDoesNotHold, the one judgment the
// outbox's run of the row makes in checkLookHolds), and token still works the step of the look's
// role, the check's (record.WorkerClaim). The first act the look's start asks of its claim to pass
// under the machine's lock — the record of its agent on a running claim that records none — judges
// it again there, and so commits the start (stepStanding), since a report, the look's bound or a
// new run of the issue can commit between the run's read and that lock.
func (r *outbox) lookStands(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (bool, error) {
	return r.standsAgain(ctx, row, "look", func(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
		check, err := r.records.ProductionCheck(ctx, tx, row.Issue)
		if err != nil {
			return false, err
		}
		look := supervise.CheckLook{Look: payload.CheckLook, OpenedAt: payload.CheckOpenedAt}
		if record.WhyLookDoesNotHold(&issue, check, look, payload.LookID) != "" {
			return false, nil
		}
		rows, err := r.records.Phases(ctx, tx, row.Issue)
		if err != nil {
			return false, err
		}
		worker, err := record.WorkerClaim(r.project, row.Issue, payload.Role, rows)
		return worker == token, err
	})
}

// retroStands says whether the retro after a close a start of its agent (payload) is for is still
// work of token, the claim the start reached, read from the record again: the run's record holds
// that retro open, token is its agent, and the issue is out of the workflow (the one judgment the
// outbox's run of the row makes in retroHolds). The first act the retro's start asks of its claim
// to pass under the machine's lock — the suspension, or the record of its agent on a running claim
// that records none — judges it again there, and so commits the start (stepStanding), since the
// retro's report, its bound or a todo can commit between the run's read and that lock.
func (r *outbox) retroStands(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (bool, error) {
	return r.standsAgain(ctx, row, "retro", func(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
		retro, err := r.records.RunRetro(ctx, tx, row.Issue, payload.RetroRun)
		if err != nil {
			return false, err
		}
		if retro == nil || record.InWorkflow(issue) || !retro.AfterClose() || !retro.Open() || retro.Agent != token {
			return false, nil
		}
		return true, nil
	})
}

// standsAgain is the one read of a start's standing (stepStands, lookStands, retroStands): judge,
// asked of the issue of start row row as a read-only transaction reads the record again, holds
// with no error. An issue the record no longer holds stands for nothing. An error of the read or
// of judge stands for nothing either, and is answered wrapped with what the start is for (what: a
// step, a look or a retro).
func (r *outbox) standsAgain(ctx context.Context, row record.OutboxRow, what string,
	judge func(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error)) (bool, error) {
	stands := false
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil || issue == nil {
			return err
		}
		ok, err := judge(ctx, tx, *issue)
		stands = err == nil && ok
		return err
	})
	if err != nil {
		return false, fmt.Errorf("read the %s of start row %d of %s again: %w", what, row.ID, row.Issue, err)
	}
	return stands, nil
}
