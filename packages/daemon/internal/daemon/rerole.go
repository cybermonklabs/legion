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
// brings back: it leaves a session another agent holds where the start's step is another agent's
// (prepareClaimForStep), and it takes the role of the work the start is for where it holds another
// (reroleForStep). That work is a step's entry (stepStart), a look of the issue's production check
// (lookStart) or the retro Legion runs after the issue's close (retroAgentStart), and a start of
// each carries its standing (stepStands, lookStands, retroStands). The role of a step's entry and
// of a look is the one the start names; the role of the retro is the retro's
// (workflow.RetroAgentRole), whatever role the start names (startRole).
//
// A re-role waits first, with nothing of the claim changed, while the claim holds a task of the
// role it holds that no turn has taken and whose work the record still holds — a phase entry's, a
// look's or the retro's (supervise.Machine.ReroleWaits, the rule of supervise's
// untakenRoleWorkStands): that task's turn runs first, in that role, rather than the re-role
// retiring it unsent. A claim that failed or retired does not wait: it sends the task it kept only
// when a start retries it, this start is that start, and its re-role retires the task. It waits
// too where the claim's slot in the issue's live pod runs a launcher runtime.DriftCredentialWait
// names (reroleWaitsForCredential). It then asks a claim that still runs a process to suspend, as a
// re-role's suspension, whose hold gives way to such a task that reaches the claim later
// (reroleForStep), and is a wait (wait.ErrWaiting) until the claim runs nothing. It judges the
// start's standing again under the machine's lock, and work the record no longer asks of the claim
// there is supervise.ErrStepLeft with nothing of the claim's role changed: the outbox's start then
// finishes the row without acting, since the start of the step the issue stands in now readies its
// claim in the same way, a look that has ended was answered or comes back, if at all, as a later
// look of the check with a start of its own (the workflow's checkLookEnded), and a retro that has
// ended is one its report, its bound or a todo ended.
//
// The leave of another agent's session is prepareClaimForStep's own rule, judged on the fences'
// read with no standing, and it comes before the re-role's suspension: a running claim whose
// session is another agent's is suspended as a step preparation's suspension, which the claim marks
// (supervise.Claim.StepSuspends), so a resume or a wake that names no agent does not run it into
// that session while the start waits, and the re-role then finds it running nothing.
func (r *outbox) readyClaimForStart(ctx context.Context, machine *supervise.Machine, token claim.Token, slot claim.Agent,
	row record.OutboxRow, issue record.Issue, payload record.SuperviseRequest, work supervise.StartWork) error {
	// The steps of one key are one claim, and its next step, the look of the issue's production
	// check after its close, or the retro after that close, may be of another role: the start gives
	// the claim that role. A start of no entry, no look and no retro — a wake, a resume of no entry,
	// a role admission brings back — starts the claim with the role it holds. A level resume names
	// the entry of the run it resumes (record.SuperviseRequest.LevelResume), so it is a step's start
	// and re-roles too, held like any other to the run its claim works now, of its own role
	// (startFenceOf's fenceRun): a level resume of a step the key has left re-roles nothing.
	//
	// A start of the retro's agent is given the retro's role here, and not the role it names: a
	// cancelled release's resume of it names the role the claim held at the cancel (releaseResume),
	// and a look of the production check, or a step of another role, may have given the claim that
	// role.
	var stands func(context.Context) (bool, error)
	role := startRole(payload)
	switch {
	case stepStart(payload):
		stands = func(ctx context.Context) (bool, error) { return r.stepStands(ctx, row, payload, token) }
	case lookStart(payload):
		stands = func(ctx context.Context) (bool, error) { return r.lookStands(ctx, row, payload, token) }
	case retroAgentStart(payload):
		stands = func(ctx context.Context) (bool, error) { return r.retroStands(ctx, row, payload, token) }
	}
	rerole := stands != nil && machine.Claim().Role != role
	if rerole {
		// The owner's retro runs on its architect's claim without changing that claim's role.
		// Its delivery keeps the retro role's entry in RoleEntries, as the owner's other work does.
		owner, err := record.OwnerClaim(issue)
		if err != nil {
			return err
		}
		rerole = token != owner
	}
	if rerole {
		if err := machine.ReroleWaits(ctx, role); err != nil {
			return err
		}
		if err := r.reroleWaitsForCredential(ctx, row, issue, token, slot, role); err != nil {
			return err
		}
	}
	if err := r.prepareClaimForStep(ctx, machine, issue, payload, work); err != nil {
		return err
	}
	if !rerole {
		return nil
	}
	return reroleForStep(supervise.Standing(ctx, stands), machine, token, issue.Key, role)
}

// stepStart is whether a start names the entry of a phase's step rather than a production check's
// look (lookStart), a wake or a resume of no entry: the one start the run and entry fences hold
// (startFenceOf). A level resume (record.SuperviseRequest.LevelResume) names the entry of the run
// it resumes, so it is one.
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
// start. The start's fence on its pod (the outbox's roleWaitsForItsPod), its readying of the claim
// (readyClaimForStart) and its wait on a pod that refused its launch read this one role, so a pod
// is judged for the role the claim will run.
func startRole(payload record.SuperviseRequest) claim.Role {
	if retroAgentStart(payload) {
		return workflow.RetroAgentRole()
	}
	return payload.Role
}

// reroleForStep gives machine's claim the role of the work its agent is started for, a step, a look
// of the issue's production check or the retro after its close (readyClaimForStart), and is a wait
// (wait.ErrWaiting) while the claim still runs a process. That process runs the role it was started
// with, so the start asks it to suspend, as the daemon and keeping its session (suspendClaim), and
// the start waits on the row's backoff: a claim in a turn holds the suspension for the turn's end
// and a launching one until its agent is ready (supervise's suspend rows), as stopElsewhere's
// suspension is held, so the work before it is not cut off mid-turn. The suspension it asks is
// marked a re-role's (supervise.RequestSuspend.Rerole): where a task of the role the claim holds
// that no turn has taken and whose work stands (supervise's untakenRoleWorkStands) reaches the
// claim after it was asked, by another start's queue or a death's take-back, a hold of it gives
// way to that task rather than land over it (supervise's giveWayToRoleWork), the task is sent, and
// this start is tried again (readyClaimForStart). Once the claim runs nothing it takes the role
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
		reason := fmt.Sprintf("its agent's next work on %s is the %s's", issue, role)
		suspended, err := suspendClaim(ctx, machine, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: reason, Rerole: true})
		if err != nil {
			return err
		}
		if !suspended.RunsNothing() {
			return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn as %s", role, issue, token, suspended.Role)
		}
	}
	return machine.Rerole(ctx, role)
}

// stepStands says whether the step a start of a phase entry (payload) is for is still the work its
// issue asks of token, the claim the start reached, read from the record again: whether every fence
// of the outbox's run of the row holds (startFenceOf), the one judgment of them, over the runs the
// record holds (stepStandsIn, startEntryTx). The suspension and the re-role a start asks of its
// claim judge it again under the machine's lock (supervise.Standing, reroleForStep), since a move
// or a later entry can commit between the fences' read and that lock.
func (r *outbox) stepStands(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (bool, error) {
	return r.standsAgain(ctx, row, "step", func(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
		fence, _, _, err := startFenceOf(issue, payload, func() (bool, error) {
			return stepStandsIn(ctx, tx, r.records, issue.Key, payload.Generation, token, payload.Phase)
		}, func() (int64, record.Run, error) {
			return startEntryTx(ctx, tx, r.records, issue, payload.Role, token)
		})
		return fence == fenceHolds, err
	})
}

// lookStands says whether the look a production check's start (payload) is for is still work of
// token, the claim the start reached, read from the record again: the look is still open in the
// check the row names, with the issue out of the workflow (lookEnded, the one judgment the
// outbox's run of the row makes in checkLookHolds), and token is still the claim of the checking
// role's run at the check's generation (workflow.CheckWorkerNamed, the claim workflow's startLook
// names on the row, else the role's own). The suspension and the re-role a look's start asks of its
// claim judge it again under the machine's lock (supervise.Standing, reroleForStep), since a
// report, the look's bound or a new run of the issue can commit between the run's read and that
// lock.
func (r *outbox) lookStands(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) (bool, error) {
	return r.standsAgain(ctx, row, "look", func(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
		check, err := r.records.ProductionCheckAt(ctx, tx, row.Issue, payload.CheckOpenedAt)
		if err != nil || lookEnded(issue, check, payload) != "" {
			return false, err
		}
		named, err := workflow.CheckWorkerNamed(ctx, r.records, tx, issue, *check)
		if err != nil {
			return false, err
		}
		worker, err := record.ClaimOrOwn(r.project, row.Issue, payload.Role, named)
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

// reroleWaitsForCredential is the fence the start of an entry, a look or the retro after a close
// that re-roles its claim, token, into role carries where the claim's slot in the issue's live pod
// runs a launcher runtime.DriftCredentialWait names (runtime.IssuePodRoles'
// SlotWaitsForCredential): the launch after the re-role writes the new role's credential into
// the slot (the sandbox runtime's writeLaunchCredential), and such a launcher would start the child as the
// App its gh files held, the earlier role's, until the next refresh and the kubelet's sync, or
// ready the child's workspace by its slot. It answers a wait, told as every wait of a start on its
// pod by the start's own fence is (podWaitPrefix, with the pod made before
// launchersWaitedForCredential), which is runtime.ErrAwaitsPodUpdate too, as roleWaitsForItsPod's
// is, and the row tries again on its own backoff with nothing of the claim changed. The wait is
// what opens the pod's update round: the image of that launcher drains, so the pod is no drift that
// opens a round until such a start waits here, and the sweep then opens the round over the pod at
// once (waitingStartDrift, runtime.DriftCredentialWait), whose replacement, or the pod's release,
// brings launchers that kind does not name. A runtime with no pods answers nothing, and a start
// that re-roles nothing never asks. A slot with no launcher connected is unread
// (runtime.ErrSlotLauncherUnread), which is what a daemon that has just restarted reads of every
// slot: the start goes on, and the launch judges the launcher it reaches (the sandbox runtime's
// relaunch, runtime.PodRefusal). slot is the slot the claim runs in, which the outbox's start read
// from its token (claim.Token.Slot). A slot the runtime refuses is refused: no launcher serves it,
// so no answer that it waits can stand.
func (r *outbox) reroleWaitsForCredential(ctx context.Context, row record.OutboxRow, issue record.Issue, token claim.Token,
	slot claim.Agent, role claim.Role) error {
	podRoles, ok := r.supervisor.deps.Runtime.(runtime.IssuePodRoles)
	if !ok {
		return nil
	}
	pod, waits, err := podRoles.SlotWaitsForCredential(issue.Key, slot)
	switch {
	case errors.Is(err, runtime.ErrSlotLauncherUnread):
		return nil
	case err != nil:
		return fmt.Errorf("the re-role of %s into %s: %w", token, role, err)
	case waits:
		return nil
	}
	return r.podWait(ctx, row, issue.Key, slot, role, pod, "before "+launchersWaitedForCredential)
}
