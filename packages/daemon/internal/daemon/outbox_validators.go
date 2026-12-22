package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A validator reads what decides whether a row is still owed, before its executor runs, and drops
// a stale row: the row finishes without acting, with the line its check writes and the runner's
// "outbox row dropped by its validator" (execute). What it read is handed to the executor, so the
// check and the act read the issue and the claim once. A drop does what the executor's own end did
// after such a check: a supervise row settles the decisions it named (settleKept), and a start that
// carries an effect the workflow core owes tells the core it is done with it first
// (owedRowDropped), retrying with nothing settled where that fails; a notice settles what its
// catch-up told (settleTold), a hand-over drops its fence (dropHandover), a set-back queues the
// seeds its issue's moves may owe (finishUnwritten), a release's workspace check or teardown
// cancels the release (cancelRelease), and a held delivery ends undelivered and releases its review
// hold (heldClaim).

// validateGeneration is the validator of a kind whose row serves one generation of its issue
// (generation reads it from the payload): a row of a generation the issue has left finishes
// without acting, logged with line. fields are the payload's own fields of that line.
func validateGeneration[P record.OutboxPayload](r *outbox, line string, generation func(P) uint64, fields ...func(P) []any) func(context.Context, record.OutboxRow, P) (record.Issue, outboxkit.Verdict, error) {
	return func(ctx context.Context, row record.OutboxRow, payload P) (record.Issue, outboxkit.Verdict, error) {
		issue, err := r.issue(ctx, row.Issue)
		if err != nil {
			return record.Issue{}, outboxkit.Verdict{}, err
		}
		if served := generation(payload); served != issue.Generation {
			args := []any{"row", row.ID, "issue", issue.Key}
			for _, field := range fields {
				args = append(args, field(payload)...)
			}
			r.log.Info(line, append(args, "generation", served, "current", issue.Generation)...)
			return issue, outboxkit.Verdict{Drop: fmt.Sprintf("it serves generation %d, and the issue is at %d", served, issue.Generation)}, nil
		}
		return issue, outboxkit.Verdict{}, nil
	}
}

// mergeReadValidation is the record a merge read's validator read: the issue and its merge
// history, in one read-only transaction.
type mergeReadValidation struct {
	issue   record.Issue
	history record.MergeHistoryRow
}

// validateMergeRead drops a merge read of a generation its issue has left, or of an issue the
// record no longer holds.
func (r *outbox) validateMergeRead(ctx context.Context, row record.OutboxRow, payload record.MergeRead) (mergeReadValidation, outboxkit.Verdict, error) {
	var read mergeReadValidation
	if r.dispatch == nil {
		return read, outboxkit.Verdict{}, errors.New("merge read executor has no Dispatch client")
	}
	var issue *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, row.Issue); err != nil || issue == nil {
			return err
		}
		read.history, err = r.records.MergeHistoryOf(ctx, tx, row.Issue)
		return err
	}); err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("read the record of %s for its merge read: %w", row.Issue, err)
	}
	if issue == nil || issue.Generation != payload.Generation {
		r.log.Info("outbox merge read finished without reading: its issue's generation moved", "row", row.ID, "issue", row.Issue,
			"generation", payload.Generation)
		return read, outboxkit.Verdict{Drop: "its issue's generation moved"}, nil
	}
	read.issue = *issue
	return read, outboxkit.Verdict{}, nil
}

// noticeValidation is what a notice's validator read and composed: the issue and its tree as the
// one read of the delivery holds them (readNoticeTree), the notice as it is to be published (a
// catch-up composed again for the issues as they stand now, an owner-step's task as the plan in
// force words it), the architect it goes to, and whether its text withholds a kept approval.
type noticeValidation struct {
	tree      treeSnapshot
	payload   record.Notice
	architect claim.Token
	withheld  bool
}

// validateNotice holds a notice to what is still true when its row runs, every attempt, and drops
// one that is not: a row deleted under its lease, a changes request the person's approval
// followed, a notice no architect can reach, a catch-up a newer one supersedes or of a child out
// of the workflow, a task-stopped notice its own architect stopped, an owner-step whose run ended,
// a notice of a phase its issue left and a notice whose architect stopped with its finished tree.
// Each writes its line, and those that end a record of a pod no path can read end it
// (noReaderNoticeEnded). The changes-request and catch-up checks say why they stand where they do
// here; each other check says why beside it, below.
//
// A changes request the person's approval followed finishes first, with nothing published and
// one line that names the approved version (stillOwed's changesSuperseded): the workflow
// asked when it queued the notice (workflow's tellChanges), but a row waits here while its
// architect's pod is released or relaunching, and a copy a listener's report queued again
// (reholdNotice) comes through here too, so the delivery asks again on every attempt. It comes
// before the routing because nothing after it can make the request the person's word again: a
// released pod is not woken for it (wakeForDelivery), a later notice of the same architect, the
// approval's own design-approved notice among them, is not held behind it (earlierNoticeFor),
// and a tree whose architect stopped with it would not relay it to the controller either
// (parkDecision also asks workflow.NoticeSuperseded). One window is left: an approval that commits
// between that read and the publish, which reaches the architect after the request it answered.
//
// A catch-up is published as the issues its architect owns stand at this delivery, not as they
// stood when the row was queued: the delivery's one read of the tree composes it again for the
// row's own issue (readNoticeTree, workflow.TreeCatchUp: a root's whole tree, a child's own issue
// and every issue under it), and its record half (record.CatchUpTree) is replaced whole with what
// that read states, as the notice's Reason is, so a gate registered or an issue added while the
// row waited reaches the architect with the catch-up (dispatch://INFRA-2819). The Reason keeps in
// front of it the sentence of what the architect's last process ended that the row was queued
// with (record.CatchUp.Relaunch), which stays the row's. Decided is written again in that read
// from the decisions the row claimed, each asked of the gates as they stand then
// (workflow.SupersedingApproval), so a decision that stopped being the person's word while the row
// waited is not named. The order is the fence's: whether a newer catch-up supersedes this one
// (catchUpSuperseded) is read on the payload as the row holds it, before anything is replaced,
// because the fence compares the row's Generation and Launch with the row's issue and its
// architect's claim as they are now, and a payload composed from the issue now would compare the
// issue with itself and never be superseded. So Generation and Launch stay the row's. So does
// Kept: the row's own queueing claimed those decisions for this row (workflow.EnqueueNaming), and
// the settling that follows the publish (settleTold, supersededKept) is keyed to what the row
// claimed, not to what a read at delivery would name.
func (r *outbox) validateNotice(ctx context.Context, row record.OutboxRow, payload record.Notice) (noticeValidation, outboxkit.Verdict, error) {
	var read noticeValidation
	if r.notices == nil {
		return read, outboxkit.Verdict{}, errors.New("notice executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return read, outboxkit.Verdict{}, errors.New("notice executor has no claim supervisor")
	}
	queued := payload
	drop := func(why string) (noticeValidation, outboxkit.Verdict, error) {
		if err := r.settleTold(ctx, row, queued); err != nil {
			return read, outboxkit.Verdict{}, err
		}
		return read, outboxkit.Verdict{Drop: why}, nil
	}
	issue, tree, recomposed, err := r.readNoticeTree(ctx, row, payload)
	if errors.Is(err, errNoticeRowGone) {
		r.log.Info("outbox notice finished without publishing: its row was deleted under its lease", "row", row.ID, "kind", payload.Kind, "issue", row.Issue)
		if err := r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect, "not delivered: its outbox row was deleted before it ran"); err != nil {
			return read, outboxkit.Verdict{}, err
		}
		return drop("its row was deleted under its lease")
	}
	var superseded changesSuperseded
	if errors.As(err, &superseded) {
		r.log.Info("outbox changes request finished without publishing: the person's approval followed it", "row", row.ID, "issue", row.Issue,
			"version", payload.Version, "approved", superseded.approved)
		return drop("the person's approval followed the changes request")
	}
	if errors.Is(err, errNoticeUnroutable) {
		r.log.Error("outbox notice finished undelivered: it has no architect", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "error", err)
		if err := r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect, "not delivered: the issue has no architect the notice can reach"); err != nil {
			return read, outboxkit.Verdict{}, err
		}
		return drop("it has no architect it can reach")
	}
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	// A catch-up goes to the architect of its own issue and to no other (noticeArchitect), so it is
	// judged against that architect's claim and that issue's generation: a child's catch-up is
	// superseded by the child's architect's later launch, never by its tree root's.
	architect, err := noticeArchitect(tree.project, tree.issues, issue, payload, r.holdsItsRole)
	if err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("the architect of %s: %w", row.Issue, err)
	}
	var withheld bool
	if payload.CatchUp != nil {
		view, err := r.heldClaim(ctx, nil, architect)
		if err != nil {
			return read, outboxkit.Verdict{}, err
		}
		held := view.Claim
		if catchUpSuperseded(*payload.CatchUp, held, &issue) {
			// A row that published before told what it named and settles after this run
			// (settleTold); one that never published hands the decisions it names to a fresh
			// catch-up, since the newer catch-up was composed from what nobody claimed and left
			// them out. A catch-up that names none hands nothing over.
			if payload.CatchUp.Kept != nil {
				_, told := payload.Published(row.ID)
				if err := r.supersededKept(ctx, tree.root.Key, row.ID, told); err != nil {
					return read, outboxkit.Verdict{}, err
				}
			}
			r.log.Info("outbox catch-up finished without publishing: a newer catch-up supersedes it", "row", row.ID, "issue", row.Issue,
				"generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return drop("a newer catch-up supersedes it")
		}
		// A child out of the workflow (record.InWorkflow: by its status, or done, as a parked child
		// stays when a person writes a running status on it without a todo) has its architect
		// suspended or retired with its launch and its generation kept, so nothing supersedes the
		// row. It finishes here, before any publish, since no ready queues a catch-up while the
		// child is out of the workflow (workflow's claimReady, the same rule) and its next launch
		// writes a fresh one. A root's catch-up is not judged by this check: besides the endings
		// every notice has, it ends when a newer one supersedes it (catchUpSuperseded, above), when
		// its architect stopped with its finished tree (architectStoppedWithTree, below), or when no
		// session holds its role and its claim will not hold it again (noticeAnswered's
		// architectEnded).
		if !claim.IsTreeRoot(issue.Key, issue.Tree) && !record.InWorkflow(issue) {
			r.log.Info("outbox catch-up finished undelivered: its issue is out of the workflow", "row", row.ID, "issue", row.Issue,
				"status", issue.Status, "phase", issue.Phase, "generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return drop("its issue is out of the workflow")
		}
		delivered := *payload.CatchUp
		delivered.CatchUpTree, delivered.Decided = recomposed.tree, recomposed.decided
		payload.CatchUp, payload.Reason = &delivered, recomposed.reason
		withheld = recomposed.withheld
	}
	// The architect whose stop_task stopped the task is answered by its own call, so a
	// task-stopped notice that names it finishes here, and the one the issue's notices reach is
	// told only when that is another claim (record.Notice.StoppedBy). Published keeps the field,
	// so a re-held copy is judged the same way.
	if payload.StoppedBy == architect {
		r.log.Info("outbox notice finished without publishing: its architect stopped the task itself",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect)
		return drop("its architect stopped the task itself")
	}
	// An owner-step names the run of the acceptance it tells (record.Notice.OwnerStep), and a run
	// that ended, or an issue that a hold or a move took off its acceptance, makes it stale: it
	// finishes undelivered with one line, before it wakes anyone (ownerStepRuns). The Reason of one
	// that runs is the whole task of the owner's acceptance as the workflow composed it (workflow's
	// tellOwner), and a later version of the plan can change the text of its task's block while the
	// row waits, so the Reason takes the text the plan in force gives now for the run's own task
	// (record.NoticeStep.Task) in its owners part (withTextInForce) before Published, and the
	// publish and the copy noticeAnswered holds again carry one text. A notice records no
	// generation (record.Notice), so the read is held to the issue's generation as readNoticeTree
	// read it at the start of this delivery, before ownerStepRuns' own read; a new generation ends
	// the run, so a notice of an earlier generation is stopped by that run check. A failed read
	// retries the row rather than publish the text the Reason was composed with.
	if payload.OwnerStep != nil {
		runs, err := r.ownerStepRuns(ctx, row.Issue, *payload.OwnerStep)
		if err != nil {
			return read, outboxkit.Verdict{}, err
		}
		if !runs {
			r.log.Info(ownerStepStaleLine, "row", row.ID, "issue", row.Issue, "architect", architect, "phase", payload.Phase,
				"task", payload.OwnerStep.Task, "place", payload.OwnerStep.Place, "starts", payload.OwnerStep.Starts)
			return drop("the run its owner-step tells ended")
		}
		if payload.Reason, err = withTextInForce(ctx, r.pool, r.records, row.Issue, issue.Generation, issue.Generation, payload.OwnerStep.Task, payload.Reason); err != nil {
			return read, outboxkit.Verdict{}, fmt.Errorf("read the text of the task of %s's owner-step: %w", row.Issue, err)
		}
	}
	// A row waits while its architect's pod is released or relaunching, and a re-held copy comes
	// through here too, so every attempt asks again, of the issue as the read that routed it holds
	// it (treeSnapshot.phaseRead). A notice no longer true of its issue finishes with one line
	// before anything wakes its architect, and ends no record (noReaderNoticeEnded): a close-wait
	// notice is never the notice of a pod no path can read.
	if phase := tree.phaseRead; phase != nil && !phase.holds {
		r.log.Info("outbox notice finished without publishing: its issue left verifying",
			append([]any{"row", row.ID, "kind", payload.Kind, "issue", row.Issue}, phase.fields()...)...)
		return drop("its issue left the phase the notice is of")
	}
	// An architect that stopped with its finished tree will not hold its role for the notice, so
	// it finishes here, after every check above, before anything wakes that architect.
	stopped, err := r.architectStoppedWithTree(ctx, row, payload, tree, architect)
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	if stopped {
		return drop("its architect stopped with its finished tree")
	}
	return noticeValidation{tree: tree, payload: payload, architect: architect, withheld: withheld}, outboxkit.Verdict{}, nil
}

// validateControllerNotice drops a changes request relayed to the controller that is no longer
// the person's word: its row was deleted under its lease, or the person's approval followed it
// (stillOwed). Every attempt asks again, since the row can wait for a live holder of the role. An
// alert goes to its route whatever the request, and asks nothing.
func (r *outbox) validateControllerNotice(ctx context.Context, row record.OutboxRow, payload record.ControllerNotice) (struct{}, outboxkit.Verdict, error) {
	if class, _ := record.ControllerNoticeClass(payload.Kind); class == record.ClassAlert {
		return struct{}{}, outboxkit.Verdict{}, nil
	}
	if r.notices == nil {
		return struct{}{}, outboxkit.Verdict{}, errors.New("controller notice executor has no Envoy publisher")
	}
	if _, asks := record.ChangesRequest(payload); !asks {
		return struct{}{}, outboxkit.Verdict{}, nil
	}
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return r.stillOwed(ctx, tx, row, payload)
	})
	args := []any{"row", row.ID, "issue", row.Issue, "root", payload.Root, "ref", payload.Ref, "version", payload.Version}
	var superseded changesSuperseded
	switch {
	case errors.Is(err, errNoticeRowGone):
		r.log.Info("outbox relayed changes request finished without publishing: its row was deleted under its lease", args...)
		return struct{}{}, outboxkit.Verdict{Drop: "its row was deleted under its lease"}, nil
	case errors.As(err, &superseded):
		r.log.Info("outbox relayed changes request finished without publishing: the person's approval followed it",
			append(args, "approved", superseded.approved)...)
		return struct{}{}, outboxkit.Verdict{Drop: "the person's approval followed the changes request"}, nil
	case err != nil:
		return struct{}{}, outboxkit.Verdict{}, fmt.Errorf("read whether the changes request relayed for %s is still the person's word: %w", row.Issue, err)
	}
	return struct{}{}, outboxkit.Verdict{}, nil
}

// superviseValidation is what a supervise row's validator read and decided, which its executor
// acts on.
type superviseValidation struct {
	issue record.Issue
	// token and agent are the row's claim and agent (claim.ResolveSlot), resolved before anything
	// acts, so a claim of another project is refused before a tree close reserves the tree's
	// cleanup.
	token claim.Token
	agent claim.Agent
	// start is what a start's validator read for its executor (validateStart), nil for every other
	// operation.
	start *startValidation
	// stop is what the validator of a suspend, step stop, issue close or release read of the
	// claim the row acts on (claimStop), read once for the fence and the act.
	stop *claimStop
	// release keeps an evictable claim machine pinned from the validation read through its act.
	release func()
	// act is the executor's whole work for a row whose validator decided it: a pause's stop
	// (validatePauseStop), a close of the issue's own tree (validateTreeClose), a stop of a
	// tree the issue left (validateLeftTreeStop), and a look's or a task's retirement
	// (validateRetireLook, validateRetireTask). Nil for every other row, which the executor's own
	// switch runs.
	act func(context.Context) error
}

// validateSupervise holds a supervise row to the fences that decide whether it is still owed. A
// start goes to every fence that finishes it before it acts (validateStart). A row with a fence of
// its own is held to that fence: a pause's stop to its pause (validatePauseStop), a tree close to
// its tree's cleanup reservation and then the fences (validateTreeClose), a stop of a tree the
// issue left to the claim still standing there (validateLeftTreeStop), and a look's retirement to
// a machine (validateRetireLook). Every other row is held to the issue's generation
// (superviseFences); then a task's retirement to a machine (validateRetireTask), and a step stop,
// an issue close or a release of a tree its issue does not stand in is refused
// (superviseTreeMismatch), as a start of one is after its own fences (staleStart); then a release
// to its mark (validateRelease), and a suspend, step stop or issue close to its claim (a machine,
// or a stored claim that may still run, and something to stop), its supersession by a newer start
// (workflow.StopActs) and a left pod's close's turn fence (turnHoldsSuspend).
func (r *outbox) validateSupervise(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (superviseValidation, outboxkit.Verdict, error) {
	var read superviseValidation
	if r.supervisor == nil {
		return read, outboxkit.Verdict{}, errors.New("supervise executor has no claim supervisor")
	}
	if payload.Op == "pause_stop" {
		return r.validatePauseStop(ctx, row, payload)
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	token, agent, err := claim.ResolveSlot(r.project, row.Issue, payload.Role, payload.Claim)
	if err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	read = superviseValidation{issue: issue, token: token, agent: agent}
	if payload.Op == "start" {
		return r.validateStart(ctx, row, payload, read)
	}
	switch {
	case payload.Op == "tree_close" && payload.Tree == issue.Tree:
		return r.validateTreeClose(ctx, row, payload, read)
	case (payload.Op == "suspend" || payload.Op == "tree_close") && payload.Tree != issue.Tree:
		return r.validateLeftTreeStop(ctx, row, payload, read)
	case payload.Op == "retire_look":
		return r.validateRetireLook(ctx, row, payload, read)
	}
	stale, _, err := r.superviseFences(ctx, row, &payload, issue, token, nil)
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	if stale != "" {
		return r.dropSupervise(ctx, row, payload, stale)
	}
	if payload.Op == "retire_task" {
		return r.validateRetireTask(ctx, row, payload, read)
	}
	if payload.Tree != issue.Tree {
		return read, outboxkit.Verdict{}, superviseTreeMismatch(row, payload, issue)
	}
	if payload.Op != "suspend" && payload.Op != "step_stop" && payload.Op != "issue_close" && payload.Op != "release" {
		return read, outboxkit.Verdict{}, nil
	}
	return r.withSuperviseClaim(ctx, read, func(read superviseValidation, machine *supervise.Machine, found bool) (superviseValidation, outboxkit.Verdict, error) {
		read.stop = &claimStop{machine: machine, found: found}
		if payload.Op == "release" {
			return r.validateRelease(ctx, row, payload, read)
		}
		return r.validateClaimStop(ctx, row, payload, read)
	})
}

// withSuperviseClaim transfers a pinned machine to the executor only if the row will act.
func (r *outbox) withSuperviseClaim(ctx context.Context, read superviseValidation, validate func(superviseValidation, *supervise.Machine, bool) (superviseValidation, outboxkit.Verdict, error)) (superviseValidation, outboxkit.Verdict, error) {
	machine, release, found, err := r.supervisor.MachineOf(ctx, read.token)
	if err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("read claim %s: %w", read.token, err)
	}
	next, verdict, err := validate(read, machine, found)
	if err != nil || verdict.Drop != "" {
		if release != nil {
			release()
		}
	} else {
		next.release = release
	}
	return next, verdict, err
}

func (r *outbox) validateClaimStop(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read superviseValidation) (superviseValidation, outboxkit.Verdict, error) {
	issue, token, stop := read.issue, read.token, read.stop
	if !stop.found {
		return r.dropWithoutMachine(ctx, row, payload, token)
	}
	if payload.Op == "issue_close" {
		// A child's close is fenced as a suspend is, not as a tree close: no linger is involved,
		// and a newer start means a person set the child todo again, whose run the close must not
		// end.
		if last := stop.machine.Published().LastStartRow; !workflow.StopActs(row.ID, payload, last, nil) {
			r.log.Info("outbox issue close superseded by a newer start; finished without acting",
				"row", row.ID, "issue", issue.Key, "role", payload.Role, "start-row", last)
			return r.dropSupervise(ctx, row, payload, "a newer start superseded it")
		}
		return read, outboxkit.Verdict{}, nil
	}
	held, stoppable := claimToStop(stop.machine)
	if !stoppable {
		return r.dropSupervise(ctx, row, payload, "its claim has failed or retired: there is nothing to stop")
	}
	// Whether the suspend still acts is workflow.StopActs's rule, which promotion reads too, on the
	// claim claimToStop answered. Its LastStartRow is the newest start's even where that is the
	// published view: the start rows that write it (supervise.Machine.StartedBy) run on this row's
	// lane one row at a time, so none is in flight while this row runs. A left pod's close's
	// suspend is then held by the turn fence (turnHoldsSuspend).
	if last := held.LastStartRow; !workflow.StopActs(row.ID, payload, last, nil) {
		r.log.Info("outbox "+string(payload.Op)+" superseded by a newer start; finished without acting",
			"row", row.ID, "issue", issue.Key, "role", payload.Role, "phase", issue.Phase, "start-row", last)
		return r.dropSupervise(ctx, row, payload, "a newer start superseded it")
	}
	if r.turnHoldsSuspend(row, payload, issue, stop.machine) {
		return r.dropSupervise(ctx, row, payload, "its claim started a turn after the close's check")
	}
	return read, outboxkit.Verdict{}, nil
}

// dropSupervise finishes a stale supervise row: it settles the decisions the row named
// (settleKept), as the row's executor does after every run, and drops the row for why.
func (r *outbox) dropSupervise(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, why string) (superviseValidation, outboxkit.Verdict, error) {
	if err := r.settleKept(ctx, row, payload, false); err != nil {
		return superviseValidation{}, outboxkit.Verdict{}, err
	}
	return superviseValidation{}, outboxkit.Verdict{Drop: why}, nil
}

// superviseTreeMismatch refuses a supervise row of a tree its issue does not stand in, once the
// fences that can finish the row have let it through, so a row one of them finds stale is still
// dropped: a start's after its generation, check, retro and first-message fences (staleStart), and
// a step stop's, an issue close's or a release's after its generation (validateSupervise). A
// suspend or a tree close of a tree the issue left is validateLeftTreeStop's instead. It is an
// error, so the row retries as on any failed read.
func superviseTreeMismatch(row record.OutboxRow, payload record.SuperviseRequest, issue record.Issue) error {
	return fmt.Errorf("supervise row %d tree %s does not match issue %s tree %s", row.ID, payload.Tree, issue.Key, issue.Tree)
}

// owedDropped tells the workflow core that the outbox is done with the start payload carries for it
// (owedRowDropped) and answers why, the reason the validator drops the row for. A failure to tell
// the core is the error, with no reason, so the row is neither dropped nor settled and retries.
func (r *outbox) owedDropped(ctx context.Context, issue string, payload record.SuperviseRequest, why string) (string, error) {
	if err := r.owedRowDropped(ctx, issue, payload); err != nil {
		return "", err
	}
	return why, nil
}

// superviseFences holds a supervise row to its issue's generation, to the step its start serves
// and to its role's entry, and says why the row is stale, or nothing when it still serves them.
// run is the run the entry fence read. A stale row tells the workflow core it is done with the
// start it owed. For a claim the project release stopped, a stale start can still be its one
// restart: replace the validated request without carrying over the old work. Non-start callers
// pass no machine and never replace their payload.
func (r *outbox) superviseFences(ctx context.Context, row record.OutboxRow, payload *record.SuperviseRequest, issue record.Issue,
	token claim.Token, machine *supervise.Machine) (string, record.Run, error) {
	var run record.Run
	// A start of a tree root's architect runs on the tree's generation, which a next change of
	// the root leaves; every other row serves the issue's own (record.Issue.GenerationOf).
	if current := issue.GenerationOf(payload.Op, payload.Role); payload.Generation != current {
		released := machine != nil && machine.View().ProjectReleased()
		started, replace, err := r.releaseStoppedInRun(ctx, released, *payload, issue, "outbox supervise row serves an earlier generation; finished without acting",
			"serves an earlier generation", "row", row.ID, "issue", issue.Key,
			"generation", payload.Generation, "current", current, "op", payload.Op, "role", payload.Role)
		if err != nil {
			return "", run, err
		}
		if err := r.owedRowDropped(ctx, issue.Key, *payload); err != nil {
			return "", run, err
		}
		if !replace {
			return fmt.Sprintf("it serves generation %d, and the issue is at %d", payload.Generation, current), run, nil
		}
		*payload = started
	}
	// A task's retirement names the phase that was stopped, which the issue has left by design —
	// it waits in awaiting_children, or has come back to that phase on an entry of its own — so it
	// is decided after the generation check and before the phase and entry fences below, which
	// would finish it unrun. Its own bounds are the run and the entry it names
	// (retireStoppedTask). It carries no check look (record's validation refuses one on any
	// operation but a start), so it always reaches these fences.
	if payload.Op == "retire_task" {
		return "", run, nil
	}
	// A start names the phase it was queued for, the phase of the step a run of its claim works,
	// and one whose step no longer stands is not its work: the claim runs no open run of the issue
	// at that phase and run whose task is not held (stepStandsIn, over record.Store.StepStands).
	// The supervisor asks the same rule again under the machine's lock (supervise.StartWork, the
	// machine's own judge).
	if payload.Phase != "" {
		var stands bool
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			stands, err = outboxStartStands(ctx, tx, r.records, issue.Key, token, *payload)
			return err
		}); err != nil {
			return "", run, fmt.Errorf("read whether the step of outbox row %d of %s stands: %w", row.ID, issue.Key, err)
		}
		if !stands {
			started, replace := r.releaseStoppedStart(machine != nil && machine.View().ProjectReleased(), *payload, issue,
				"serves a phase the issue has left", "row", row.ID, "issue", issue.Key,
				"phase", payload.Phase, "current", issue.Phase, "role", payload.Role)
			if err := r.owedRowDropped(ctx, issue.Key, *payload); err != nil {
				return "", run, err
			}
			if !replace {
				return "the step its start serves no longer stands", run, nil
			}
			*payload = started
		}
	}
	// A start carries the phase entry its task is of (record.SuperviseRequest.Entry), and its
	// claim stands on the entry the start of its run raised (record.Run.Entry), the run the claim
	// runs or last ran at the issue's generation (startEntry), and an architect on its phases
	// row's entry (record.ArchitectRow): the numbering is one count for each issue and role. A row
	// below that number carries work a later entry of the role has superseded, and that entry's own
	// start carries that entry's task, so running this one would hand the worker work the record
	// has moved past. Finishing it here is what lets a start row be a message with no state of its
	// own: a row that outlives its entry is harmless rather than something to rewrite.
	//
	// Only a row that carries an entry and names a phase is held to it: a production check's look
	// carries neither and is fenced on its check, every start of no entry
	// (record.SuperviseRequest.Entry, which lists them) is held to the generation alone, and so is a
	// root architect's start, which carries an entry and names no phase, since that architect
	// serves every phase of its tree and its row must act whatever phase the root stands in. What
	// keeps one entry to one task for the architect is the claim's own rule: a delivery of an entry
	// it was already queued a task of queues no second one (supervise.Claim.GivenEntry).
	if payload.Entry > 0 && payload.Phase != "" {
		entry, entryRun, err := r.startEntry(ctx, issue, payload.Role, token)
		if err != nil {
			return "", run, err
		}
		if !entryHolds(payload.Entry, entry) {
			started, replace := r.releaseStoppedStart(machine != nil && machine.View().ProjectReleased(), *payload, issue,
				"serves an entry its role has left", "row", row.ID, "issue", issue.Key,
				"phase", payload.Phase, "entry", payload.Entry, "current", entry, "role", payload.Role)
			if err := r.owedRowDropped(ctx, issue.Key, *payload); err != nil {
				return "", run, err
			}
			if !replace {
				return "a later entry of its role superseded it", run, nil
			}
			*payload = started
			return "", run, nil
		}
		run = entryRun
	}
	return "", run, nil
}
