package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// startValidation is what validateStart reads for the executor: the claim's pinned machine,
// any production check or approved design news, and the request that passed the fences. The
// request can be a taskless restart of a claim the project release stopped.
type startValidation struct {
	machine *supervise.Machine
	found   bool
	check   *record.ProductionCheck
	news    startNews
	payload record.SuperviseRequest
}

// validateStart holds a start to every fence that finishes it, or holds it, before it acts, in
// this order, and drops a start one of them finds stale through dropSupervise, which settles the
// decisions the row named. A merger's start first waits for a marked merger start to finish its
// launch (waitForMarkedMergerStart). A start of a role in the workflow (workflowStart) then retires
// the claims of a left issue that no start ran against (retireUnstartedOfLeftIssue) and is held to
// its issue's generation, the step it serves and its role's entry (superviseFences); every other
// start is fenced on its own record instead (staleStart): a look's on its check, a checker's wake
// on its open check, and a retro's start or wake on its retro. Every start is then held to the
// fences its executor read after those, before it creates, retrees or hands anything to a claim
// (staleStart).
func (r *outbox) validateStart(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseValidation) (superviseValidation, outboxkit.Verdict, error) {
	issue, token := read.issue, read.token
	if err := r.waitForMarkedMergerStart(ctx, row, issue, payload, token); err != nil {
		return read, outboxkit.Verdict{}, err
	}
	inWorkflow := workflowStart(payload)
	if inWorkflow {
		// A claim no start has run against, of an issue that no longer stands in the workflow, is
		// retired here, before the fences below finish that start's retry and every later start of
		// the issue without acting (retireUnstartedOfLeftIssue, which says why). A look's start is
		// fenced on its check instead, and starts its look in a lingering tree, and so is a
		// checker's resume between looks, and a retro's start on its retro, which starts the
		// retro's agent after the close: none is a workflowStart.
		if _, err := r.retireUnstartedOfLeftIssue(ctx, row, issue.Key); err != nil {
			return read, outboxkit.Verdict{}, err
		}
	}
	return r.withSuperviseClaim(ctx, read, func(read superviseValidation, machine *supervise.Machine, found bool) (superviseValidation, outboxkit.Verdict, error) {
		start := &startValidation{machine: machine, found: found, payload: payload}
		read.start = start
		var run record.Run
		if inWorkflow {
			stale, fenced, err := r.superviseFences(ctx, row, &start.payload, issue, token, machine)
			if err != nil {
				return read, outboxkit.Verdict{}, err
			}
			if stale != "" {
				return r.dropSupervise(ctx, row, payload, stale)
			}
			run = fenced
		}
		why, err := r.staleStart(ctx, row, issue, token, run, start)
		if err != nil {
			return read, outboxkit.Verdict{}, err
		}
		if why != "" {
			return r.dropSupervise(ctx, row, payload, why)
		}
		return read, outboxkit.Verdict{}, nil
	})
}

// staleStart is why start's row finishes before it acts, "" for a start every fence lets through,
// or the wait one of them holds it on, or the refusal of a start of a tree its issue does not stand
// in (superviseTreeMismatch), each an error, as any other failed read. Each fence writes the
// line it wrote when the executor read it, and run is the run the entry fence read (superviseFences),
// which the design gate's fence of a first phase reads its move from (firstPhaseStart). start is
// the claim's machine and request from validateStart; this fills in the check and news and may
// replace the request with a taskless start of a claim the project release stopped.
//
// A look's start (CheckLook) is fenced on the open check — the instance the row names — its look
// and the look's id (checkLookHolds), where a phase start is fenced on the generation and the
// phase. An ordinary check's look may run while its issue verifies, or after it is done. Its issue
// may have entered another run and its tree may linger. A checker's wake or a cancelled release's
// resume between looks (checkWaitStart) names the open check and no look: it is fenced on that
// check and its worker claim (workflow.CheckWakeOf), and on the claim's state (checkerWakeEnded)
// (checkerWakeHolds). The two starts of the retro Legion runs after a close are fenced on their
// retro instead: the start of the retro's agent (RetroRun), its task's or the wake of the agent the
// idle release released, on the run's open retro and its agent (retroHolds), and the wake of a
// tree root's architect for a finding that retro publishes (RetroWake) on the tree's open retros
// (retroWakeHolds).
func (r *outbox) staleStart(ctx context.Context, row record.OutboxRow, issue record.Issue, token claim.Token,
	run record.Run, start *startValidation) (string, error) {
	payload := &start.payload
	switch {
	case payload.CheckLook > 0:
		check, why, err := r.checkLookHolds(ctx, row, *payload, issue, token)
		if err != nil {
			return "", err
		}
		if why != "" {
			released := start.found && start.machine.View().ProjectReleased()
			replacement, run, err := r.releaseStoppedInRun(ctx, released, *payload, issue, "production check start finishes without acting",
				"serves a look that does not hold", "row", row.ID, "issue", row.Issue, "look", payload.CheckLook, "why", why)
			if err != nil || !run {
				return why, err
			}
			*payload = replacement
		} else {
			start.check = check
		}
	case checkWaitStart(*payload):
		if why, err := r.checkerWakeHolds(ctx, row, *payload, issue, token, start.machine, start.found); err != nil || why != "" {
			return why, err
		}
	case payload.RetroRun > 0:
		if why, err := r.retroHolds(ctx, row, *payload, issue, token); err != nil || why != "" {
			return why, err
		}
	case payload.RetroWake:
		if why, err := r.retroWakeHolds(ctx, row, *payload, issue); err != nil || why != "" {
			return why, err
		}
	}
	if payload.FirstMessage {
		if why, err := r.firstMessageHolds(ctx, row, *payload, issue, token); err != nil || why != "" {
			return why, err
		}
	}
	// A start of a tree its issue does not stand in is refused here, after the fences above, which
	// can finish it, and ahead of every fence below (superviseTreeMismatch).
	if payload.Tree != issue.Tree {
		return "", superviseTreeMismatch(row, *payload, issue)
	}
	// A wake's start (WakeKind) brings a released role back, and one a park, a close or a moved
	// phase took over while the row waited — the pause holds a wake's row for as long as it stands —
	// is that path's to start again, not the wake's: the row finishes here, above StartedBy, so it
	// records no start against the claim (decision 10 of dispatch://INFRA-3759). A wake of the retro
	// after a close (afterCloseStart: its agent's, or the tree root's architect for a finding of it)
	// is the one wake of a claim the daemon took over: the close or the linger suspended that claim,
	// and the retro's open record, which fenced the row above, is what says it is wanted back. The
	// wake of a tree root's architect its own exit suspended (record.SuperviseRequest.ExitWake)
	// finishes here too, once the claim is no longer suspended by its exit: another start or a
	// delivery's exitWake resumed it, or another holder took it over, and its task, which says that
	// exit stopped the session and this wake starts it again, would reach a session that is running
	// or held. If the project release took over, the boot counts this wake as the claim's
	// one start. Where the boot would start it, use the row to restart it without that task.
	if start.found && (payload.WakeKind != "" || payload.ExitWake) {
		held := start.machine.Claim()
		if payload.WakeKind != "" && !afterCloseStart(*payload) &&
			held.State == supervise.StateSuspended && held.SuspendedBy == supervise.SuspendedByDaemon {
			r.log.Info("outbox wake start of a role the daemon took over; finished without acting", "row", row.ID,
				"issue", issue.Key, "role", payload.Role, "wake", payload.WakeKind, "pause", payload.Pause)
			return "the daemon took over the role it wakes", nil
		}
		if payload.ExitWake && !held.ExitSuspended() {
			replacement, run, err := r.releaseStoppedInRun(ctx, held.ProjectReleased(), *payload, issue,
				"outbox wake start of a role its own exit no longer holds suspended; finished without acting",
				"serves a wake of a role its own exit no longer holds suspended", "row", row.ID, "issue", issue.Key,
				"role", payload.Role, "wake", payload.WakeKind, "state", held.State, "suspendedBy", held.SuspendedBy)
			if err != nil || !run {
				return "its own exit no longer holds the role it wakes suspended", err
			}
			*payload = replacement
		}
	}
	if workflowStart(*payload) {
		if why, err := r.workflowStartStale(ctx, row, *payload, issue, start.found); err != nil || why != "" {
			return why, err
		}
	}
	if payload.WaitID != "" {
		current, err := r.waitTimeCurrent(ctx, issue.Key, token, payload.WaitID)
		if err != nil {
			return "", err
		}
		if !current {
			r.log.Info("outbox wait-time start is stale; finished without a launch or delivery", "row", row.ID, "wait", payload.WaitID, "claim", token)
			return r.owedDropped(ctx, issue.Key, *payload, "its wait time is stale")
		}
	}
	finished, err := r.startOnStepSuspension(ctx, row, issue, *payload, start.machine, start.found)
	if err != nil {
		return "", err
	}
	if finished {
		return "it names no agent, and its claim is suspended for another agent's step", nil
	}
	news, why, err := r.startNewsOf(ctx, row, issue, *payload, run, start.machine, start.found, token)
	if err != nil || why != "" {
		return why, err
	}
	start.news = news
	return "", nil
}

// workflowStartStale is why a start of a role in the workflow (workflowStart) finishes before it
// acts on the issue as it stands, "" for none, or the wait of a child's own architect's first start
// for its tree. found is whether the daemon supervises the start's claim. A stale start tells the
// workflow core it is done with the start it owed before it says why (owedDropped).
//
// An issue the workflow has taken out — closed, parked, iceboxed, sent back to triage — has had its
// Sandbox given back by the departure that took it out, so a start that reaches the runner behind
// that departure would build the pod again and pick up the claim that departure had just put down.
// The row finishes here, above machine.StartedBy, so it records no start against the claim: the
// departure's own stop is not superseded by it, and the suspension that follows that stop is not
// dropped for a start that started nothing. admit.(*Admission).finishFencedStarts deletes an owed
// start of the same shape on the same predicate, so a row that never reaches a lane and one that
// does are declined alike.
//
// The status read is the issue's own recorded Status and not its DispatchStatus: a close the daemon
// authored writes Status with the rows that carry it out and leaves DispatchStatus at what the
// board last showed until Dispatch's echo arrives, while Engine.keepStatus writes DispatchStatus and
// keeps Status for a status the daemon sets back, which leaves the issue in the workflow and its
// start a start. It is the issue's own status and not its root's, because a child carried into a
// tree of its own stands in the workflow while the tree it left lingers, and the tree is what the
// linger's fence below reads. A production check's look is exempt — it is a start an issue out of
// the workflow still runs — which workflowStart gives it, and so are a checker's resume between
// looks (checkWaitStart) and the starts of the retro after a close (afterCloseStart), which run
// after the close too: the check or the retro record that fenced the row holds it to an issue out
// of the workflow.
func (r *outbox) workflowStartStale(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, found bool) (string, error) {
	if record.OutOfWorkflow(issue.Status) {
		r.log.Info("outbox start of an issue that has left the workflow; finished without acting", "row", row.ID,
			"issue", issue.Key, "status", issue.Status, "role", payload.Role)
		return r.owedDropped(ctx, issue.Key, payload, "its issue has left the workflow")
	}
	// The role of a stopped task's step starts again only when its task does
	// (workflow.StoppedStepRole): the start that a later version of the plan, or a person's todo on
	// a stopped root, queues for it comes with the hold cleared. Every other start of that role
	// while the hold stands — a promotion's start of a held member's roles after a hand-over or a
	// re-admission, a wake — finishes here, the one place every start row of a role runs, above
	// StartedBy, so it records no start and the claim stays where the stop left it. A stopped task's
	// step is no running step, so its role is read from the plan rows, of the task the start names
	// (record.SuperviseRequest.PlanTask), or, for a start that names none, of the first stopped
	// task, and only for an issue its stopped task holds.
	if record.HeldFor(issue, record.HoldTaskStopped) {
		var stopped claim.Role
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			stopped, err = workflow.StoppedStepRole(ctx, r.records, tx, issue, payload.PlanTask)
			return err
		}); err != nil {
			return "", fmt.Errorf("read the stopped step of %s for outbox row %d: %w", issue.Key, row.ID, err)
		}
		if stopped == payload.Role {
			r.log.Info("outbox start of the role of a stopped task's step; finished without acting", "row", row.ID,
				"issue", issue.Key, "role", payload.Role, "from", issue.Hold.From)
			return r.owedDropped(ctx, issue.Key, payload, "it starts the role of a stopped task's step")
		}
	}
	// A tree that lingers has left the workflow, and linger holds each member where it stood: a
	// start that reaches its claim after the close (queued before it and backing off) finishes
	// without acting and records no start, so the close's suspend still applies. Re-admission starts
	// the member again (admit's startMidPhaseMembers). A check start is one start a lingering tree
	// runs: a look of a closed issue's production check, on the role that check records
	// (record.ProductionCheck.Role), whose worker the linger spares. A checker's resume between looks
	// (checkWaitStart) is another. The starts of a retro after a close are the last
	// (afterCloseStart): the retro's agent, and the root's architect a finding of it wakes.
	//
	// One start waits on its backoff rather than finishing: the first start of a child's own
	// architect that finds no claim (childArchitectFirstStart), for as long as its tree lingers or
	// its root waits in the line for the tree to be opened again (record.QueuedRoot), and then until
	// the branch row the re-admission queued for the child has finished. Re-admission brings back a
	// member's own architect only where it holds a claim, so that start finished here is one nothing
	// queues again, and the child would run to its close with no architect of its own.
	first := !found && childArchitectFirstStart(issue, payload)
	root, waitsFor, err := r.startRoot(ctx, issue, first)
	if err != nil {
		return "", err
	}
	if waitsFor != "" {
		return "", wait.Routine(wait.Errorf("the first start of the own architect of %s waits for %s", issue.Key, waitsFor))
	}
	if root != nil && root.Lingers() {
		r.log.Info("outbox start of a member of a lingering tree; finished without acting", "row", row.ID, "issue", issue.Key,
			"tree", issue.Tree, "role", payload.Role)
		return r.owedDropped(ctx, issue.Key, payload, "its tree lingers")
	}
	return "", nil
}

// checkerWakeHolds is why a checker's wake or a cancelled release's resume between looks
// (checkWaitStart) has nothing to start, "" for one that does: no open check of the issue names the
// row's opening and worker claim with the row's role (workflow.CheckWakeOf), no machine supervises
// that claim, or the claim has failed or retired (checkerWakeEnded). Each ends the wake's rejected
// resume first (finishCheckerWake), and the reason is that one's. machine and found are the claim's
// machine as the validator looked it up.
func (r *outbox) checkerWakeHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token,
	machine *supervise.Machine, found bool) (string, error) {
	var waiting *record.ProductionCheck
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		waiting, err = workflow.CheckWakeOf(ctx, r.records, tx, issue, token, payload.CheckOpenedAt)
		return err
	}); err != nil {
		return "", err
	}
	var reason string
	switch {
	case waiting == nil || waiting.Role != payload.Role:
		reason = "no matching open check and role"
	case !found:
		reason, machine = "no supervising machine", nil
	case checkerWakeEnded(payload, machine.Claim().State):
		reason = "claim failed or retired"
	default:
		return "", nil
	}
	if err := r.finishCheckerWake(ctx, row, issue.Key, token, machine, reason); err != nil {
		return "", err
	}
	return reason, nil
}

// firstMessageHolds is why a first message's start (record.SuperviseRequest.FirstMessage) no longer
// names a live task's role, "" for one that does: a fresh read of the issue, in a read-only
// transaction of its own, shows another tree or another run of the role, or the workflow finds no
// step of a live task running on the claim with the row's role and agent
// (workflow.Engine.FirstMessageWorker), as it asked before it queued the start.
func (r *outbox) firstMessageHolds(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue, token claim.Token) (string, error) {
	if r.engine == nil {
		return "", fmt.Errorf("recheck the first-message start %d: no workflow engine", row.ID)
	}
	var valid bool
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		current, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil || current == nil || current.Tree != payload.Tree ||
			current.GenerationOf("start", payload.Role) != payload.Generation {
			return err
		}
		role, agent, found, err := r.engine.FirstMessageWorker(ctx, tx, *current, token)
		valid = found && role == payload.Role && agent == payload.Agent
		return err
	})
	if err != nil {
		return "", fmt.Errorf("recheck the first-message start %d: %w", row.ID, err)
	}
	if valid {
		return "", nil
	}
	r.log.Info("first-message start no longer names a live task role; finished without acting",
		"row", row.ID, "issue", issue.Key, "role", payload.Role)
	return "it no longer names a live task role", nil
}
