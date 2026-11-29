package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// readyClaimForStart makes machine's claim, which the start payload reaches, the claim that start
// brings back: it takes the role of the work the start is for where it holds another
// (reroleForStep), and it leaves the session a key's agent recorded where the start leaves one
// (suspendToLeave). That work is a step's entry (stepStart), a look of the issue's production
// check (lookStart) or the retro Legion runs after the issue's close (retroAgentStart), and a start
// of each carries its standing (stepStands, lookStands, retroStands). The role of a step's entry
// and of a look is the one the start names; the role of the retro is the retro's
// (workflow.RetroAgentRole), whatever role the start names. Each act asks a claim that
// still runs a process to suspend and is a wait (wait.ErrWaiting) until it runs nothing, each
// judges that standing again under the machine's lock, and work the record no longer asks of the
// claim there is supervise.ErrStepLeft with nothing of the claim changed: the outbox's start then
// finishes the row without acting, since the start of the step the issue stands in now readies its
// claim in the same way, a look that has ended is one its check has already answered or names
// again (workflow's checkReported and checkLookEnded), and a retro that has ended is one its report,
// its bound or a todo ended.
func (r *outbox) readyClaimForStart(ctx context.Context, machine *supervise.Machine, token claim.Token, row record.OutboxRow,
	issue record.Issue, payload record.SuperviseRequest, work supervise.StartWork) error {
	// The steps of one key are one claim, and its next step, the look of the issue's production
	// check after its close, or the retro after that close, may be of another role: the start gives
	// the claim that role (R3 of dispatch://INFRA-4112/spec). A start of no entry, no look and no
	// retro — a wake, a resume, a role admission brings back — starts the claim with the role it
	// holds. Whether the start leaves a session is suspendToLeave's one test.
	//
	// A start of the retro's agent is given the retro's role here, the one place every start of it
	// passes, and not the role it names: a wake of that agent names the role its claim held at its
	// release (workflow's wakeReleased), a cancelled release's resume of it the role the claim held
	// at the cancel (releaseResume), and a look of the production check, or a step of another role,
	// may have given the claim that role.
	var stands func(context.Context) (bool, error)
	role := startRole(payload)
	switch {
	case stepStart(payload):
		stands = func(ctx context.Context) (bool, error) { return r.stepStands(ctx, row, payload) }
	case lookStart(payload):
		stands = func(ctx context.Context) (bool, error) { return r.lookStands(ctx, row, payload, token) }
	case retroAgentStart(payload):
		stands = func(ctx context.Context) (bool, error) { return r.retroStands(ctx, row, payload, token) }
		// role is the retro's (startRole).
	}
	if stands != nil {
		ctx = supervise.Standing(ctx, stands)
		if machine.Claim().Role != role {
			if err := r.reroleWaitsForCredential(ctx, row, issue, token, role); err != nil {
				return err
			}
			if err := reroleForStep(ctx, machine, token, row.Issue, role); err != nil {
				return err
			}
		}
	}
	return suspendToLeave(ctx, machine, token, row.Issue, role, work)
}

// stepStart is whether a start names the entry of a phase's step rather than a production check's
// look (lookStart), a wake or a resume.
func stepStart(payload record.SuperviseRequest) bool {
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
// a start that carries the run (record.SuperviseRequest.RetroRun) and names no phase. Its claim
// works the retro in the retro's role (workflow.RetroAgentRole), whatever role the start names
// (startRole).
func retroAgentStart(payload record.SuperviseRequest) bool {
	return payload.RetroRun > 0
}

// startRole is the role a start runs its claim in: the retro's role for a start of the retro's
// agent (workflow.RetroAgentRole), whatever role the row names, and the row's role for every other
// start. The start's fence on its pod (the outbox's roleWaitsForItsPod) and its readying of the
// claim (readyClaimForStart) read this one role, so a pod is judged for the role the claim will run.
func startRole(payload record.SuperviseRequest) claim.Role {
	if retroAgentStart(payload) {
		return workflow.RetroAgentRole()
	}
	return payload.Role
}

// reroleForStep gives machine's claim the role of the work its agent is started for, a step, a look
// of the issue's production check or the retro after its close (readyClaimForStart), and is a wait
// (wait.ErrWaiting) while the claim still runs a process. That process runs the role it was started
// with, so the start asks it to suspend, as the daemon and keeping its session, and the start waits
// on the row's backoff: a claim in a turn holds the suspension for the turn's end and a launching
// one until its agent is ready (supervise's suspend rows), as stopElsewhere's suspension is held, so
// the work before it is not cut off mid-turn. Once the claim runs nothing it takes the role
// (supervise.Machine.Rerole), and the start resumes it on its session with that role. This is the
// one place a claim's role changes.
//
// The suspension and the re-role are asked with the start's standing (supervise.Standing,
// stepStands, lookStands, retroStands): each is judged under the machine's lock, the first of them
// to pass commits the start, and a step the issue left, a look that ended, or a retro that ended,
// before it is supervise.ErrStepLeft, with nothing of the claim changed. A suspension the machine
// holds for the turn's end lands at that end on the judgment it passed when it was asked: a move
// back in between costs the claim that one suspension, and the move back's own start resumes it on
// its session in the role it holds.
func reroleForStep(ctx context.Context, machine *supervise.Machine, token claim.Token, issue string, role claim.Role) error {
	if held := machine.Claim(); !held.RunsNothing() {
		err := suspendUntilIdle(ctx, machine, token, fmt.Sprintf("its agent's next work on %s is the %s's", issue, role), func(held supervise.Claim) error {
			return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn as %s", role, issue, token, held.Role)
		})
		if err != nil {
			return err
		}
	}
	return machine.Rerole(ctx, role)
}

// suspendUntilIdle asks machine's claim to suspend, as the daemon and keeping its session, and is
// waiting's wait (wait.ErrWaiting) while the claim still runs a process: a claim in a turn holds the
// suspension for the turn's end and a launching one until its agent is ready (supervise's suspend
// rows), so the step before is not cut off mid-turn, and the start waits on the row's backoff. A
// suspension the machine holds (supervise.ErrSuspendHeld) or refuses for the state it is in is no
// failure: the claim's state answers. ctx carries the start's standing where it has one
// (supervise.Standing), which the suspension judges under the machine's lock. Its callers are the
// two suspensions a start asks of a claim that runs: the re-role (reroleForStep) and the leave of a
// key's session (suspendToLeave).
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
// the row holds (startFenceOf), the one judgment of them. The suspension and the re-role a start asks of
// its claim judge it again under the machine's lock (supervise.Standing, reroleForStep), since a
// move or a later entry can commit between the fences' read and that lock.
func (r *outbox) stepStands(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (bool, error) {
	return r.standsAgain(ctx, row, "step", func(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
		fence, err := startFenceOf(issue, payload, func() ([]record.PhaseRow, error) { return r.records.Phases(ctx, tx, row.Issue) })
		return fence == fenceHolds, err
	})
}

// lookStands says whether the look a production check's start (payload) is for is still work of
// token, the claim the start reached, read from the record again: the look is still open in the
// check the row names, with the issue out of the workflow (lookEnded, the one judgment the
// outbox's run of the row makes in checkLookHolds), and token still works the step of the look's
// role, the check's, as the run derived the claim (record.ReadWorkerClaim). The suspension and the
// re-role a look's start asks of its claim judge it again under the machine's lock
// (supervise.Standing, reroleForStep), since a report, the look's bound or a new run of the issue
// can commit between the run's read and that lock.
func (r *outbox) lookStands(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (bool, error) {
	return r.standsAgain(ctx, row, "look", func(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
		check, err := r.records.ProductionCheck(ctx, tx, row.Issue)
		if err != nil || lookEnded(issue, check, payload) != "" {
			return false, err
		}
		worker, err := record.ReadWorkerClaim(ctx, r.records, tx, r.project, row.Issue, payload.Role)
		return worker == token, err
	})
}

// retroStands says whether the retro after a close a start of its agent (payload) is for is still
// work of token, the claim the start reached, read from the record again: the run's record holds
// that retro open, token is its agent, and the issue is out of the workflow (retroEnded, the one
// judgment the outbox's run of the row makes in retroHolds). The suspension and the re-role the
// start asks of its claim judge it again under the machine's lock (supervise.Standing,
// reroleForStep), since the retro's report, its bound or a todo can commit between the run's read
// and that lock.
func (r *outbox) retroStands(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (bool, error) {
	return r.standsAgain(ctx, row, "retro", func(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
		retro, err := r.records.RunRetro(ctx, tx, row.Issue, payload.RetroRun)
		if err != nil {
			return false, err
		}
		return retroEnded(issue, retro, token) == "", nil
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

// launchersWaitedForCredential is what a pod whose launcher of a slot starts a child at once was
// built before, in the words of the wait of a start that re-roles a claim in that slot
// (reroleWaitsForCredential): its pod-wait-held notice, its row's last error, and the reason of
// runtime.DriftCredentialWait that wait adds to the pod's round (credentialWaitReason).
const launchersWaitedForCredential = "its launchers waited for a new role's credential"

// reroleWaitsForCredential is the fence the start of an entry, a look or the retro after a close
// that re-roles its claim, token, carries where the claim's slot in the issue's live pod runs a
// launcher of an image before the credential wait (runtime.IssuePodRoles' SlotWaitsForCredential):
// that launcher starts a child at once, though the re-role has just written the new role's
// credential into the slot (the sandbox runtime's writeLaunchCredential), so the child would act as
// the App its gh files held, the earlier role's, until the next refresh and the kubelet's sync. It
// answers a wait, whose text begins with pods.StartWaitsForPodPrefix and which is
// runtime.ErrAwaitsPodUpdate too, as roleWaitsForItsPod's is, and the row tries again on its own
// backoff. The wait is what opens the pod's update round: the image of that launcher
// drains, so the pod is no drift that opens a round until such a start waits here, and the sweep
// then opens the round over the pod at once (waitingStartDrift, runtime.DriftCredentialWait), whose
// replacement, or the pod's release, brings launchers that wait. Where a claim of the issue records
// a pod, the walk alone tells what holds that round back (tellWaitHeld, tellPauseHeldWait,
// tellLimitHeldWait); where none does, no round can open, and the controller is told once, as
// roleWaitsForItsPod tells it (podWaitPrefix, podlessWaitNotice). A runtime
// with no pods answers nothing, and a start that re-roles nothing never asks. A slot with no
// launcher connected answers that it waits, which is what a daemon that has just restarted reads of
// every slot: the launch then judges the launcher it reaches, and refuses a start of another App
// into one that does not wait with the same runtime.ErrAwaitsPodUpdate, which the supervisor
// charges nothing (the sandbox runtime's relaunch). A claim whose token names no slot
// (claim.Token.Slot), and a slot the runtime refuses, is refused: no launcher serves it, so no
// answer that it waits can stand.
func (r *outbox) reroleWaitsForCredential(ctx context.Context, row record.OutboxRow, issue record.Issue, token claim.Token, role claim.Role) error {
	podRoles, ok := r.supervisor.deps.Runtime.(runtime.IssuePodRoles)
	if !ok {
		return nil
	}
	slot, ok := token.Slot()
	if !ok {
		return fmt.Errorf("the re-role of %s into %s: its claim token names no slot of a pod", token, role)
	}
	pod, waits, err := podRoles.SlotWaitsForCredential(issue.Key, slot)
	if err != nil {
		return fmt.Errorf("the re-role of %s into %s: %w", token, role, err)
	}
	if waits {
		return nil
	}
	prefix, err := r.podWaitPrefix(ctx, row, issue.Key, pod, role, "before "+launchersWaitedForCredential)
	if err != nil {
		return err
	}
	return wait.Errorf("%s%s of %s: the pod %s was built before %s; its update round or its release replaces it: %w",
		prefix, role, issue.Key, pod, launchersWaitedForCredential, runtime.ErrAwaitsPodUpdate)
}
