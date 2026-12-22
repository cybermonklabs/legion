package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The validators of the supervise rows that stop, close or retire a claim rather than start it,
// each holding the row to its own fence before its executor runs: a pause's stop to its pause, a
// close of the issue's own tree to its tree's cleanup reservation and then the fences, a stop of a
// tree the issue left to the claim still standing there, and a look's or a task's retirement to
// a claim this daemon supervises. An end, step stop and issue close are held in validateSupervise
// itself. A row whose whole work is one call hands that call to the executor
// (superviseValidation.act); the others hand the executor the claim they read.

// claimStop is the pinned claim machine, if present, that a validated end or close acts on.
type claimStop struct {
	machine *supervise.Machine
	found   bool
}

// validatePauseStop holds a pause's stop to its pause (pauseStop): a row whose pause has ended
// finishes without acting, since the resume ended what it asked. The stop's other answers — no
// machine, a claim with nothing to stop — end the pause's stop row, which is the executor's act.
// It reads no issue: the row stops a role of the project whatever its issue's generation, phase or
// tree, and it may be keyed by the project.
func (r *outbox) validatePauseStop(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (superviseValidation, outboxkit.Verdict, error) {
	if r.trees == nil {
		return superviseValidation{}, outboxkit.Verdict{}, errors.New("pause stop executor has no store")
	}
	held, err := r.trees.PauseByID(ctx, payload.Pause)
	if err != nil {
		return superviseValidation{}, outboxkit.Verdict{}, err
	}
	if held.Ended() {
		r.pauseStopEnded(row, payload.ClaimIssue(row.Issue), payload.Role, held.ID)
		return r.dropSupervise(ctx, row, payload, "its pause has ended")
	}
	return superviseValidation{act: func(ctx context.Context) error { return r.pauseStop(ctx, row, payload, held) }}, outboxkit.Verdict{}, nil
}

// validateTreeClose runs a close of the issue's own tree through its tree's durable cleanup
// reservation (store.ReserveWorkflowTreeCleanup) before any fence, and only then holds a close that
// reserved nothing to its fences. A close reserves only while the root still lingers at the close's
// generation. Once it has, a re-admission that ends that linger cannot open the tree's next epoch
// until the cleanup confirms, so every close row of the tree, however stale its own or its root's
// generation has become, still retires its claim and drives the cleanup; were the fences to finish
// those rows without acting, the reservation would never confirm and the re-admitted tree would
// wait forever. A close that reserved, or found reserved, its tree's cleanup goes to its executor
// with the reservation and no fence (reservedTreeClose). One that reserved nothing finishes without
// acting on the first fence that holds it, in this order: its issue's generation (superviseFences),
// read on the issue validateSupervise read before the reservation, as the executor's fence read it
// before this validator took that fence; a claim this daemon supervises, looked up after the
// reservation; and the linger it closes (workflow.StopActs), read on the tree's root, which
// outbox.root reads in a transaction of its own after the reservation's. The linger fence is the
// one a re-admission ends, and it must read after the reservation: read before it, a re-admission
// could commit between that read and the reservation, which then reserves nothing, and the close
// would retire the claim of the tree's new run. A re-admission that commits after the issue's read
// and before the root's passes the generation fence on that issue, and the linger fence finishes
// the close.
func (r *outbox) validateTreeClose(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseValidation) (superviseValidation, outboxkit.Verdict, error) {
	lifecycle, reserved, err := r.trees.ReserveWorkflowTreeCleanup(ctx, r.project, payload.Tree, payload.Linger)
	if err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("reserve cleanup of workflow tree %s: %w", payload.Tree, err)
	}
	if reserved {
		issue, token := read.issue, read.token
		read.act = func(ctx context.Context) error {
			return r.reservedTreeClose(ctx, row, payload, issue, token, lifecycle)
		}
		return read, outboxkit.Verdict{}, nil
	}
	return r.validateUnreservedTreeClose(ctx, row, payload, read)
}

func (r *outbox) validateUnreservedTreeClose(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseValidation) (superviseValidation, outboxkit.Verdict, error) {
	stale, _, err := r.superviseFences(ctx, row, payload, read.issue, read.token)
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	if stale != "" {
		return r.dropSupervise(ctx, row, payload, stale)
	}
	return r.withSuperviseClaim(ctx, read, func(read superviseValidation, machine *supervise.Machine, found bool) (superviseValidation, outboxkit.Verdict, error) {
		if !found {
			return r.dropSupervise(ctx, row, payload, "this daemon supervises no claim of its role")
		}
		// The close belongs to the linger it expired (workflow.StopActs). Once re-admission ends
		// that linger, a close still backing off could retire the claim of the tree's new run.
		root, err := r.root(ctx, read.issue)
		if err != nil {
			return read, outboxkit.Verdict{}, err
		}
		if !workflow.StopActs(row.ID, payload, machine.View().LastStartRow, root) {
			r.log.Info("outbox tree close of a linger that has ended; finished without acting", "row", row.ID, "issue", read.issue.Key,
				"tree", read.issue.Tree, "role", payload.Role, "linger", payload.Linger)
			return r.dropSupervise(ctx, row, payload, "the linger it closes has ended")
		}
		token := read.token
		read.act = func(ctx context.Context) error { return r.closeTreeClaim(ctx, row.Issue, token, machine) }
		return read, outboxkit.Verdict{}, nil
	})
}

// validateLeftTreeStop holds an end or a tree close that names a tree its issue has left to the
// claim the row names (stopInLeftTree): it acts only while that claim still runs in the row's tree.
// With no machine it waits while the stored claim may still run there (a claim is stored before its
// machine is published) and otherwise finishes; a claim the machine has moved to another tree, or
// one that runs nothing there (stopCarried's guard, read through supervise.Machine.Claim, since it
// decides whether the claim still has to stop), finishes it too. This row and a new-tree start run
// on the issue's lifecycle lane, so the claim cannot be re-pointed between this read and the stop.
func (r *outbox) validateLeftTreeStop(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseValidation) (superviseValidation, outboxkit.Verdict, error) {
	issue, token := read.issue, read.token
	machine, found := r.supervisor.Machine(token)
	if !found {
		may, err := r.trees.StoredClaimMayRunIn(ctx, token, payload.Tree)
		if err != nil {
			return read, outboxkit.Verdict{}, err
		}
		if may {
			return read, outboxkit.Verdict{}, wait.Errorf("%s of tree %s, which %s has left for tree %s, waits for the supervising machine of its stored claim %s",
				payload.Op, payload.Tree, issue.Key, issue.Tree, token)
		}
		return r.dropSupervise(ctx, row, payload, "no claim of its role may run in the tree its issue left")
	}
	if machine.View().Tree != payload.Tree {
		return r.dropSupervise(ctx, row, payload, "its claim no longer stands in the tree its issue left")
	}
	held := machine.Claim()
	if held.Tree == issue.Tree || held.RunsNothing() {
		return r.dropSupervise(ctx, row, payload, "its claim runs nothing in the tree its issue left")
	}
	read.act = func(ctx context.Context) error { return r.stopInLeftTree(ctx, payload, issue, machine, held) }
	return read, outboxkit.Verdict{}, nil
}

// validateRetireLook drops a retirement only if the store has no claim; an evicted machine is
// rebuilt and pinned so its executor can retire the look's pending task.
func (r *outbox) validateRetireLook(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseValidation) (superviseValidation, outboxkit.Verdict, error) {
	return r.withSuperviseClaim(ctx, read, func(read superviseValidation, machine *supervise.Machine, found bool) (superviseValidation, outboxkit.Verdict, error) {
		if !found {
			r.log.Info("outbox look retirement finished without acting: the store holds no claim of the check's role", "row", row.ID,
				"issue", read.issue.Key, "role", payload.Role, "look", payload.CheckLook)
			return r.dropSupervise(ctx, row, payload, "this daemon supervises no claim of the check's role")
		}
		read.act = func(ctx context.Context) error { return r.retireLookTask(ctx, row, payload, read.issue, machine) }
		return read, outboxkit.Verdict{}, nil
	})
}

// validateRetireTask drops a retirement, after its generation fence, only if the store has no
// claim. Like a look's retirement, it can retire a task after a machine has been evicted.
func (r *outbox) validateRetireTask(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseValidation) (superviseValidation, outboxkit.Verdict, error) {
	return r.withSuperviseClaim(ctx, read, func(read superviseValidation, machine *supervise.Machine, found bool) (superviseValidation, outboxkit.Verdict, error) {
		if !found {
			return r.dropSupervise(ctx, row, payload, "this daemon supervises no claim of its role")
		}
		read.act = func(ctx context.Context) error { return r.retireStoppedTask(ctx, row, payload, read.issue, machine) }
		return read, outboxkit.Verdict{}, nil
	})
}

// dropWithoutMachine is an end or close whose
// claim has no machine (stopWithoutMachine): while the stored claim may still hold a process the
// row waits for the machine its publish brings, and otherwise it finishes, with nothing to stop.
func (r *outbox) dropWithoutMachine(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (superviseValidation, outboxkit.Verdict, error) {
	if err := r.stopWithoutMachine(ctx, row, token); err != nil {
		return superviseValidation{}, outboxkit.Verdict{}, err
	}
	return r.dropSupervise(ctx, row, payload, "no machine supervises its claim, and no stored claim of it may run")
}

// turnHoldsEnd is the turn fence of a left pod's close's end
// (record.SuperviseRequest.TurnStart), read on machine's claim, and logs the hold where it holds: a
// turn of the claim that started after the turn start the close's workspace check read may have
// made work that read did not see. The stop and the pod close both leave it running.
// The next pod pass can decide again with a new workspace read.
//
// The two compare on one precision. The fence is claims.last_turn_start, which the database keeps
// to the microsecond, and the machine's stamp of the same turn carries the nanoseconds of the clock
// that made it (supervise.Claim.LastTurnStart), so the stamp is read to the microsecond too: the
// turn the check saw then reads equal to the fence, not after it, and only a later turn holds the
// stop.
func (r *outbox) turnHoldsEnd(row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, machine *supervise.Machine) bool {
	fence, turned := payload.TurnStart, machine.Claim().LastTurnStart.Truncate(time.Microsecond)
	if fence == nil || !turned.After(*fence) {
		return false
	}
	r.log.Info("outbox end of a left pod's close held: the claim started a turn after the close's check; finished without acting",
		"row", row.ID, "issue", issue.Key, "role", payload.Role, "turn-start", turned, "check-turn-start", *fence)
	return true
}
