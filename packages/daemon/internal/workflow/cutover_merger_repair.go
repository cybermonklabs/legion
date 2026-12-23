package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// cutoverMergerTold is the Dispatch message the cutover's repair posts on each issue whose merger
// it owed a start (cutoverMergerRepair): the message dispatch://INFRA-3274/spec R2 asks for, which
// says in plain words that the cutover left the merger stopped and owed the merger its merging
// task. It says the daemon queued that task, not that it gave it: the start takes the slot mark
// the slot rule gives `merging` (StartOrOwe), which is none, since merging is past the issue's
// review (record.KeepsSlot), so admission holds nothing of it; but the daemon's outbox holds it
// while the tree's design gate is closed (the outbox's mergerWaitsForTheDesignGate), so the boot
// may give the merger nothing yet.
const cutoverMergerTold = "The cutover from a Legion build with the phase `awaiting_merge` left the merger of this issue stopped. " +
	"The idle release stopped the pod of the merger while the issue waited for its merge. " +
	"Nothing would start the merger again. " +
	"The cutover owed the merger its merging task. " +
	"At its boot, the daemon queued that task. " +
	"The merger starts when the design gate of its tree allows it."

func (e *Engine) cutoverMergerRepair(ctx context.Context, tx pgx.Tx, _ intake.CutoverMergerRepair) (intake.Result, error) {
	owed := []string{}
	if e.cfg.Pods != nil {
		owners, err := e.suspendedPhaseOwners(ctx, tx)
		if err != nil {
			return intake.Result{}, err
		}
		for _, owner := range owners.suspended {
			stopped, err := e.cutoverStoppedMerger(ctx, tx, owner)
			if err != nil {
				return intake.Result{}, err
			}
			if !stopped {
				continue
			}
			if err := e.oweCutoverMerger(ctx, tx, owner); err != nil {
				return intake.Result{}, err
			}
			owed = append(owed, owner.scope.issue.Key)
		}
	}
	msg := fmt.Sprintf("cutover merger repair: owed a start to %d mergers", len(owed))
	if len(owed) > 0 {
		msg += ": " + strings.Join(owed, ", ")
	}
	e.logOnCommit(ctx, msg, "count", len(owed), "issues", owed)
	return intake.Result{}, nil
}

// cutoverStoppedMerger is whether owner, a suspended owner of an unfinished phase in a running
// tree (suspendedPhaseOwners), is a merger the cutover left stopped, by the terms of its own that
// cutoverMergerRepair states.
func (e *Engine) cutoverStoppedMerger(ctx context.Context, tx pgx.Tx, owner suspendedOwner) (bool, error) {
	issue, w := owner.scope.issue, owner.scope.walk
	if owner.scope.at() != phase.Merging || owner.run.Claim.SuspendedBy != supervise.SuspendedByReleased {
		return false, nil
	}
	pr, ran, err := e.runPullRequestRow(ctx, tx, owner.scope)
	if err == nil && !ran {
		pr, err = e.store.MergePullRequestRow(ctx, tx, issue.Key)
	}
	if err != nil || pr == nil || pr.State != record.PullRequestOpen {
		return false, err
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, claim.RoleMerger)
	if err != nil || row.HandoffCommit == "" {
		return false, err
	}
	armed, err := e.cfg.Pods.OpenPodBackstop(ctx, tx, issue.Key, owner.token)
	if err != nil || armed {
		return false, err
	}
	return StartFor(owner.run, owner.root, issue.Generation, phase.Merging), nil
}

// oweCutoverMerger owes the stopped merger owner its merging task (cutoverMergerRepair): it
// clears the merger's handoff on its phases row where the task of owner's scope stands, owes the
// start the boot gives a claim the daemon itself suspended (startSuspendedOwner) from the entry
// the merger's run there names (entryRunOn), posts the cutover's message on the issue, and logs on
// commit the slot mark the queued start carries, read back from the merger's queued rows, since
// the mark is StartOrOwe's to set.
func (e *Engine) oweCutoverMerger(ctx context.Context, tx pgx.Tx, owner suspendedOwner) error {
	issue, w := owner.scope.issue, owner.scope.walk
	// The clear moves no entry, and the merger's run is the one the selection read: nothing between
	// the two writes a queued row or the claim.
	if err := e.clearHandoff(ctx, tx, issue, w, claim.RoleMerger); err != nil {
		return err
	}
	entry, err := e.entryRunOn(ctx, tx, issue, w, claim.RoleMerger)
	if err != nil {
		return err
	}
	if _, err := e.startSuspendedOwner(ctx, tx, owner, entry); err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: cutoverMergerTold}); err != nil {
		return err
	}
	run, err := e.store.RoleRun(ctx, tx, owner.token, issue, claim.RoleMerger)
	if err != nil {
		return err
	}
	// The merger's own merging start, not a start queued for news alone beside it (StartsWork).
	var queued *record.SuperviseRequest
	for i := range run.Queued {
		if request := &run.Queued[i].Request; StartsWork(*request) && request.Phase == phase.Merging {
			queued = request
		}
	}
	if queued == nil {
		return fmt.Errorf("the cutover owed the merger of %s its merging task, and no start of it is queued", issue.Key)
	}
	e.logOnCommit(ctx, "workflow: the cutover owes a stopped merger its merging task", "issue", issue.Key, "needsSlot", queued.NeedsSlot)
	return nil
}
