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

const cutoverMergerTold = "The cutover from a Legion build with the phase `awaiting_merge` left the merger of this issue stopped. " +
	"The idle release stopped the pod of the merger while the issue waited for its merge. " +
	"Nothing would start the merger again. " +
	"The cutover owed the merger its merging task. " +
	"At its boot, the daemon queued that task. " +
	"The merger starts when the design gate of its tree allows it."

// 20261111225552); readyWorkerTask reads only a live
// merger that has completed merging. Then it reads the
// covered by a queued start of its phase (queuedRowCovers). A later start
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

func (e *Engine) oweCutoverMerger(ctx context.Context, tx pgx.Tx, owner suspendedOwner) error {
	issue, w := owner.scope.issue, owner.scope.walk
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
