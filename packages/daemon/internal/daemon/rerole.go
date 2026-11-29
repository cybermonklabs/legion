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
)

// prepareClaimForStep makes machine's claim, token, ready for the start of a phase entry (payload,
// phaseEntry), of a look of the issue's production check (lookStart), or of the retro Legion runs
// after the issue's close (retroAgentStart), before the start brings the claim back. The steps of
// one key are one claim, and its next step, the look of the issue's production check after its
// close, or the retro after that close, may be of another role than the claim holds (R3 of
// dispatch://INFRA-4112/spec); its next step, or that retro, may also be of another agent than the
// one whose session it holds (work.Agent, the start's agent, startAgent, and
// supervise.Claim.SessionAgent). Either way the process the claim may still run was started for
// the work before it, so the start asks that process to suspend, as the daemon and keeping its
// session, and is a wait (wait.ErrWaiting) on the row's backoff while the claim still runs: a claim
// in a turn holds the suspension for the turn's end and a launching one until its agent is ready
// (supervise's suspend rows), as stopElsewhere's suspension is held, so the work before it is not
// cut off mid-turn.
// Once the claim runs nothing it takes the role of the step, the look or the retro
// (supervise.Machine.Rerole), the one place a claim's role changes. The decision that brings the
// claim back then resumes it on its session in that role or, for another agent, leaves the session
// behind and records the start's agent (supervise.StartWork.Agent). A claim of the step's role and
// agent whose process was launched under another definition of its role than the plan in force
// gives now (roleDefinitionChanged) is suspended the same way, and the decision that brings it back
// relaunches it on its session with that definition, so no task of a version goes to a process of
// an earlier one, whose next mint would already act as the App of the new type. Any other claim of
// the role and the agent of its work, and a start of no phase entry, no look and no retro — a
// wake, a resume, a role admission brings back — are left as they stand.
//
// A start that gives the claim another role waits first for a launcher of the claim's slot that
// takes the new role's credential (reroleWaitsForCredential).
//
// ctx carries the start's standing (stepStanding): its step's (stepStands), its look's
// (lookStands) or its retro's (retroStands). Whichever of the suspension and the re-role comes
// first judges it under the machine's lock: a step the issue left, a look that ended, or a retro
// that ended, before it is supervise.ErrStepLeft, with nothing of the claim changed, and work that
// stands commits the start, so the other act then judges nothing (supervise.Standing). The
// outbox's start finishes a row so refused without acting, since the start of the step the issue
// stands in now readies its claim in the same way, a look that has ended is one its check has
// already answered or names again (workflow's checkReported and checkLookEnded), and a retro that
// has ended is one its report, its bound or a todo ended. A move after that act finds the start of
// a step under way: a re-role after a suspension that landed at once gives the claim the role all
// the same, and the claim is not brought back for the step the issue left (supervise.StartWork,
// through Deps.PhaseHolds). A suspension the machine holds for the turn's end lands at that end on
// the judgment it passed when it was asked, and the row waits; its next run carries a standing of
// its own, judged again by the re-role. So a move back in between costs the claim that one
// suspension, and the move back's own start resumes it on its session in the role it holds.
func (r *outbox) prepareClaimForStep(ctx context.Context, machine *supervise.Machine, row record.OutboxRow, issue record.Issue, token claim.Token,
	payload record.SuperviseRequest, work supervise.StartWork) error {
	held := machine.Claim()
	step := phaseEntry(payload)
	retro := retroAgentStart(payload)
	rerole := (step || lookStart(payload) || retro) && held.Role != payload.Role
	var reason string
	switch {
	case !step && !retro && !rerole:
		return nil
	case rerole:
		if err := r.reroleWaitsForCredential(ctx, row, issue, token, payload.Role); err != nil {
			return err
		}
		reason = fmt.Sprintf("its agent's next work on %s is the %s's", issue.Key, payload.Role)
	case held.SessionOfAnotherAgent(work.Agent):
		reason = fmt.Sprintf("its claim's next step on %s is another agent's", issue.Key)
		if retro {
			reason = fmt.Sprintf("its claim's next work on %s is another agent's", issue.Key)
		}
	case !step:
		return nil
	default:
		changed, err := r.roleDefinitionChanged(ctx, machine)
		if err != nil {
			return err
		}
		if changed == "" {
			return nil
		}
		reason = changed
	}
	if !held.RunsNothing() {
		err := suspendUntilIdle(ctx, machine, token, reason, func(held supervise.Claim) error {
			return wait.Errorf("the %s's start on %s waits for its claim %s to end its turn as %s", payload.Role, issue.Key, token, held.Role)
		})
		if err != nil {
			return err
		}
	}
	if !rerole {
		return nil
	}
	return machine.Rerole(ctx, payload.Role)
}

// roleDefinitionChanged is why machine's claim runs a process that runs another definition of its
// role than a launch of it would run now, and "" where it does not: the definition the launch of
// that process was built for, which the claim keeps over a restart
// (supervise.Claim.LaunchedDefinition), against the one the supervisor's spec builder resolves
// from the plan in force (roleDefinition), both "" for a role no plan defines. So a version of the
// plan taken at any moment after the launch was built — before its agent came up, after, or
// before a restart of this daemon — relaunches the process at the role's next step, and a block no
// version changed relaunches nothing.
//
// The claim's definition is the process's only while the claim's generation is the one that
// launch wrote (supervise.Claim.LaunchedGeneration). A release that keeps no definition, run in
// between after a rollback that skipped both ways back, launched the process the claim records
// at a later generation and left the definition as this release wrote it, so that process is read
// as running no plan's definition, as the release before's launches are, and relaunched where the
// plan in force defines its role.
//
// A claim that records no process has none to compare: one whose launch failed or was cut short
// after it let its process go, waiting to be tried again or for a suspension, or whose paced launch
// has not run. No start of it is in flight while Claim answers, since a launch holds the machine
// through its start, and the try that starts its next process builds its spec then, from the plan
// in force (supervise's spawnSpec). Neither has a claim that runs nothing, and an outbox with no
// reader of the definition (a test's) changes nothing.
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

// phaseEntry is whether payload is the start of a phase entry: it carries an entry and names a
// phase. That is the one start held to its entry by the entry fence of supervise, which says why
// no other start is, and, beside a look's start (lookStart), one whose first act on its claim to
// pass under the machine's lock judges its work again there (stepStanding).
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
// a start that carries the run (record.SuperviseRequest.RetroRun) and names no phase, whose role
// is the one that works the retro.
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
// the suspension a start asks of a claim that runs, for a re-role, for another agent's session or
// for a changed definition of its role (prepareClaimForStep).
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
// the row holds (startFenceOf, whose entry fence is record.StartLeft), the one judgment of them.
// They are the start's own fences (supervise), which the first act the start asks of its claim to
// pass under the machine's lock — the suspension, the re-role, or the record of its agent on a
// running claim that records none — judges again there, and so commits the start (stepStanding),
// since a move or a later entry can commit between the fences' read and that lock.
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
// role, the check's, as the run derived the claim (record.ReadWorkerClaim). The first act the
// look's start asks of its claim to pass under the machine's lock — the suspension, the re-role,
// or the record of its agent on a running claim that records none — judges it again there, and so
// commits the start (stepStanding), since a report, the look's bound or a new run of the issue can
// commit between the run's read and that lock.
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
// judgment the outbox's run of the row makes in retroHolds). The first act the retro's start asks
// of its claim to pass under the machine's lock — the suspension, the re-role, or the record of its
// agent on a running claim that records none — judges it again there, and so commits the start
// (stepStanding), since the retro's report, its bound or a todo can commit between the run's read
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
// replacement, or the pod's release, brings launchers that wait. Where nothing ends the wait, the
// deployment's idle release off and no process recorded in the pod, so the sweep reads no drift of
// it, the controller is told once, as roleWaitsForItsPod tells it (podWaitPrefix). A runtime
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
	prefix, err := r.podWaitPrefix(ctx, row, issue.Key, pod, role, token, "before "+launchersWaitedForCredential)
	if err != nil {
		return err
	}
	return wait.Errorf("%s%s of %s: the pod %s was built before %s; its update round or its release replaces it: %w",
		prefix, role, issue.Key, pod, launchersWaitedForCredential, runtime.ErrAwaitsPodUpdate)
}
