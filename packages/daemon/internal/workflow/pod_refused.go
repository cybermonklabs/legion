package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// podRefusedLaunch tells the issue and the controller that a claim cannot start until its issue's
// pod is replaced, and queues a start of the claim wherever the outbox holds no start that brings
// it back (queueRefusedStart, startBringsBack), read in the fact's own transaction. The supervisor
// decides how often it is told — at the first refusal, then hourly — so every fact that reaches
// here is reported.
//
// The outbox, not the supervisor, says whether a start stands behind the claim, because the launch
// the pod refused may have come after the start that raised it had finished: the outbox start of a
// suspended claim whose resume the wake pacing parked finishes once it has delivered its task, and
// so does one whose launch's write failed and whose retry the machine arms, while the launch runs
// at the wake's turn or at that retry. The suspension the refusal ends in retires the task, and
// with no start left nothing would resume the claim but a boot. Where the outbox start whose own
// launch the pod refused still stands, it waits for the pod (the outbox's ErrAwaitsPodUpdate wait)
// and resumes the claim once another pod stands, so nothing more is queued; and once a start this
// queued stands, an hourly report queues no second.
//
// What the report says starts the claim again is what does (refusedRestart, told): a start of the
// claim, standing or queued here, which resumes it once another pod stands; the restart of the
// stopped task whose step's role it holds, or the re-admission of the lingering tree its issue is a
// member of, each of which queues a start of its own (queueRefusedStart); and nothing, for an issue
// out of the workflow with no start of the claim standing, such as one whose look or retro had its
// launch refused after its start row finished, where no start waits on the pod to open its round.
// With no standing start, a launch whose current role the deployment no longer defines queues
// no restart (restartedByLostRole); its report says to define that role again before starting
// the claim.
//
// The report is judged against the claim the store holds, in this transaction (refusalStands): a
// claim that launched since the refusal tells nobody it cannot be started and is queued nothing.
func (e *Engine) podRefusedLaunch(ctx context.Context, tx pgx.Tx, fact intake.PodRefusedLaunch) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if stands, err := e.refusalStands(ctx, tx, fact.Claim, fact.Generation, fact.Pod); err != nil || !stands {
		return intake.Result{}, err
	}
	restart, err := e.startRefusedClaim(ctx, tx, *issue, fact.Role, fact.Claim, fact.Pod)
	if err != nil {
		return intake.Result{}, err
	}
	told := fmt.Sprintf("The %s of %s cannot be started: the issue's pod %s cannot run it until that pod's update round or its release replaces it: %s. Nothing is charged; %s",
		fact.Role, issue.Key, fact.Pod, strconv.Quote(fact.Detail), restart.told(fact.Role))
	if err := e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: told}); err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, "workflow: a claim's launch waits for its issue's pod to be replaced", "issue", issue.Key, "role", fact.Role, "claim", fact.Claim, "pod", fact.Pod, "detail", fact.Detail)
	return intake.Result{}, e.enqueue(ctx, tx, issue.Key, record.ControllerNotice(record.Notice{
		Kind: record.PodWaitHeldNotice, Role: fact.Role, Phase: issue.Phase, Reason: told}))
}

// refusedStartEnded reads the claim's queued starts again once a start row of a claim whose last
// launch its pod refused has ended (intake.RefusedStartEnded), and queues the claim's start where
// none stands (startRefusedClaim), marked with the pod the fact names, the one refusing the claim
// when the row ended. The refusal's own fact reads the outbox in its transaction, and it can read a
// row as the claim's start that then ends without bringing the claim back: a row the wake pacing
// parked a launch for, which has delivered its task and returned when that launch's turn comes and
// whose finish has not committed yet, or a start a refusal no row raised read, which then ends at a
// fence the issue's move set. The outbox applies this once the row's finish has committed and it
// has read the refusal on the claim's machine (internal/daemon's startRowEnded); facts are applied
// one at a time (intake.ApplyFact), so whichever of the two comes second reads what the first left,
// and the claim has one start whichever order they run in. It tells nobody. It is judged against
// the claim the store holds, as the report is (refusalStands).
func (e *Engine) refusedStartEnded(ctx context.Context, tx pgx.Tx, fact intake.RefusedStartEnded) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	if stands, err := e.refusalStands(ctx, tx, fact.Claim, fact.Generation, fact.Pod); err != nil || !stands {
		return intake.Result{}, err
	}
	_, err = e.startRefusedClaim(ctx, tx, *issue, fact.Role, fact.Claim, fact.Pod)
	return intake.Result{}, err
}

// refusalStands is whether a fact of the refused launch of token at generation (its claim's
// generation when the pod refused it) still describes the claim the store holds, read in the fact's
// own transaction: a claim the store holds at a later generation has launched since, on the pod
// that replaced pod, so the fact tells nobody that it cannot be started, which is no longer true,
// and queues no start, whose owed entry would hand the running worker its task again. The read
// locks the claim's row for the rest of the transaction (record.Store.ClaimLaunchedSince), so a
// launch whose first write comes after it waits for this fact's commit, and the fact's effects
// stand for a claim that had not launched; either order leaves the record true. The daemon's tries
// of the fact also drop it once the machine no longer reports the refusal (internal/daemon's
// applyRefusalFact), which spares a try; this read is the one that decides.
func (e *Engine) refusalStands(ctx context.Context, tx pgx.Tx, token claim.Token, generation uint64, pod string) (bool, error) {
	launched, err := e.store.ClaimLaunchedSince(ctx, tx, token, generation)
	if err != nil {
		return false, err
	}
	if launched {
		e.logOnCommit(ctx, "workflow: a fact of a refused launch applies nothing: its claim has launched since", "claim", token, "generation", generation, "pod", pod)
	}
	return !launched, nil
}

// refusedRestart is what starts a claim whose launch its issue's pod refused again
// (startRefusedClaim), as the refusal's report tells it (podRefusedLaunch).
type refusedRestart int

const (
	// restartedByStart is a start of the claim, one that stood or one queued for the refusal, which
	// waits for the pod and resumes the claim once another pod stands.
	restartedByStart refusedRestart = iota
	// restartedByTaskRestart is the restart of the stopped task whose step's role the claim holds
	// (StoppedStepRole): that restart's own start starts it.
	restartedByTaskRestart
	// restartedByReadmission is the re-admission of the lingering tree the claim's issue is a member
	// of: that re-admission starts it.
	restartedByReadmission
	// restartedByNothing is an issue out of the workflow with no start of the claim queued: nothing
	// starts it until a start of it is queued, and no start waits on the pod to open its update
	// round, which for a launcher runtime.DriftCredentialWait names only a waiting start opens
	// (internal/daemon's waitingStartDrift).
	restartedByNothing
	// restartedByLostRole is a refused launch whose current role the deployment no longer defines:
	// no start of that role can run until the role is defined again.
	restartedByLostRole
)

// told is the sentence of the refusal's report that says what starts the claim of role again.
func (r refusedRestart) told(role claim.Role) string {
	switch r {
	case restartedByTaskRestart:
		return fmt.Sprintf("the %s's step is of a stopped task, so the daemon starts the %s again only if that task is restarted.", role, role)
	case restartedByReadmission:
		return fmt.Sprintf("the issue's tree lingers, so the daemon starts the %s again only if the tree is re-admitted.", role)
	case restartedByNothing:
		return fmt.Sprintf("the issue is out of the workflow and no start of the %s is queued, so nothing starts it again until one is, and no start waits to open that pod's update round for it.", role)
	case restartedByLostRole:
		return fmt.Sprintf("the deployment no longer defines the %s's role, so no start is queued; define that role again before starting the claim.", role)
	}
	return fmt.Sprintf("the daemon starts the %s again once another pod stands.", role)
}

// startRefusedClaim queues the start of token, the claim of role whose launch its issue's pod, pod,
// refused (queueRefusedStart) unless a queued start that reaches the claim brings it back
// (startBringsBack), read in the caller's transaction, and answers what starts the claim again.
func (e *Engine) startRefusedClaim(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, token claim.Token, pod string) (refusedRestart, error) {
	queued, err := e.store.ClaimQueued(ctx, tx, token, issue.Key, issue.GenerationOf("start", role))
	if err != nil || startBringsBack(queued) {
		return restartedByStart, err
	}
	return e.queueRefusedStart(ctx, tx, issue, role, token, pod)
}

// startBringsBack is whether a queued start of the claim resumes it once the pod that refused the
// claim's launch is replaced (podRefusedLaunch): any start that reaches the claim's token at the
// issue's generation, whatever role its payload names (record.Store.ClaimQueued), the outbox start
// whose own launch the pod refused among them, but a wake's. A keyed agent's claim holds the role
// of each of its steps in turn, so the start of its next step reaches it as much as a start of the
// role it holds now. A wake's start (record.SuperviseRequest.WakeKind) finishes without acting on a
// claim the daemon suspended, and the daemon suspends every claim whose launch its pod refused
// (supervise's podRefused). A start of an earlier generation finishes without acting too, and
// ClaimQueued reads none.
func startBringsBack(queued []record.QueuedSupervise) bool {
	return slices.ContainsFunc(queued, func(row record.QueuedSupervise) bool {
		return row.Request.Op == "start" && row.Request.WakeKind == ""
	})
}

// queueRefusedStart queues the start of token, the claim of role whose launch its issue's pod, pod,
// refused, where the outbox holds no start that brings the claim back (podRefusedLaunch), and
// answers what starts the claim again. The suspension that refusal ended in retired the phase task
// the claim held (supervise's settle), and the record holds that work all the same: where the claim
// is the worker of an open step of role (OpenStepWorkers: the claim of the step's open run, the one
// rule every reader of that claim reads), the start is that step's owed entry (sendOwedEntry), the
// entry and the task of the run of its role's entry where the step's task stands (entryRunOn),
// marked as a resend of that entry so the claim, which was given it, is given it again. Any other
// is a start naming the claim, of no
// phase, which resumes it with whatever it holds. The outbox runs either as a wait for the pod
// while that pod stands (supervise's podStillRefuses) and resumes the claim once another stands or
// none.
//
// A launch whose current role the deployment no longer defines is queued no start (lostRole),
// and the skip is logged. The role is the refused launch's, not the role its agent's name came
// from: a checker-named claim now running as a defined implementer still gets its restart.
// That launch role gets the claim's slot in a new pod (sandbox.issueSlots); a missing slot in an
// older pod is an update wait, not a lost role.
//
// Either start is marked with the pod whose refusal queued it (pod,
// record.SuperviseRequest.RefusedPod), so that its end asks for no further start while that pod
// refuses the claim (the daemon outbox's startRowEnded says why).
//
// Nor is a start queued that the outbox would finish without acting, before it reaches the claim
// (the daemon outbox's start): the start of the role of the step of the claim's task while that
// task stands stopped (scopeOfRole, StoppedStepRole), whose task the owner starts again with a
// start of its own (restartTask), and any start of a
// member of a tree that lingers, which re-admission starts again. Such a start would bring the
// claim back no more than none, and it is logged as skipped. An issue held for another reason, an
// escalation or the issues beneath it, is not one of these: the outbox runs a start of no phase
// of its claim as it runs any other, and the machine judges a start that names no phase by nothing
// (supervise's startHolds). Nor is one queued for an issue out of the workflow, such as one whose
// look or retro had its launch refused after its start row finished: nothing starts the claim
// again until a start of it is queued, and that is logged too.
func (e *Engine) queueRefusedStart(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, token claim.Token, pod string) (refusedRestart, error) {
	if record.OutOfWorkflow(issue.Status) {
		e.logOnCommit(ctx, "workflow: no start is queued for a refused launch of a claim whose issue is out of the workflow; nothing starts it until a start of it is queued",
			"issue", issue.Key, "status", issue.Status, "role", role, "claim", token)
		return restartedByNothing, nil
	}
	if lostRole(role, e.cfg.Deployment) {
		e.logOnCommit(ctx, "workflow: no start is queued for a refused launch whose current role the deployment no longer defines",
			"issue", issue.Key, "role", role, "claim", token)
		return restartedByLostRole, nil
	}
	scope, err := e.scopeOfRole(ctx, tx, issue, role, token)
	if err != nil {
		return restartedByStart, err
	}
	stopped, err := StoppedStepRole(ctx, e.store, tx, issue, scope.walk.Task)
	if err != nil {
		return restartedByStart, err
	}
	if stopped != "" && stopped == role {
		e.logOnCommit(ctx, "workflow: no start is queued for a refused launch of the role of a stopped task's step; the task's restart starts it",
			"issue", issue.Key, "role", role, "claim", token)
		return restartedByTaskRestart, nil
	}
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil {
		return restartedByStart, err
	}
	if root != nil && root.Lingers() {
		e.logOnCommit(ctx, "workflow: no start is queued for a refused launch of a member of a lingering tree; re-admission starts it",
			"issue", issue.Key, "tree", issue.Tree, "role", role, "claim", token)
		return restartedByReadmission, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return restartedByStart, err
	}
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return restartedByStart, err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return restartedByStart, err
	}
	workers, err := OpenStepWorkers(issue, stored, rows, runs)
	if err != nil {
		return restartedByStart, err
	}
	for _, worker := range workers {
		if worker.Step.Role != role || worker.Token != token {
			continue
		}
		entry, err := e.entryRunOn(ctx, tx, issue, worker.Scope.walk, role)
		if err != nil {
			return restartedByStart, err
		}
		if entry.Entry.Entry > 0 {
			return restartedByStart, e.sendOwedEntry(ctx, tx, worker.Scope, role, entry, rows, startMarks{resend: true, refusedPod: pod})
		}
		break
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return restartedByStart, err
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, role, token)
	if err != nil {
		return restartedByStart, err
	}
	return restartedByStart, e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: named,
		Generation: issue.GenerationOf("start", role), RefusedPod: pod})
}
