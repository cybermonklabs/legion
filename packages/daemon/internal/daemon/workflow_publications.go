package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// queueGatedStepsPublish queues the deployment's design-gate steps for the project's Dispatch
// row. The boot queues it rather than writing it, so a Dispatch that is down or has not got the
// route refuses no boot; the outbox's first sweep after attach runs the row.
//
// It queues at every boot, because the daemon stores no list it last published: the route writes
// only a difference (`gated_steps is distinct from`), so a boot on an unchanged list touches no
// row and appends no event. A row of the kind still in the outbox is replaced rather than left
// standing (EnqueueGatedSteps), so the queued row always carries this boot's list: the row can
// have waited there since a boot on a list the operator has changed since, and a restart loop
// still queues no second row.
func (w *workflowRuntime) queueGatedStepsPublish(ctx context.Context) error {
	publish := record.GatedStepsPublish{Project: w.dispatchProject, Steps: w.gatedSteps}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.EnqueueGatedSteps(ctx, tx, publish, time.Now().UTC())
	}); err != nil {
		return fmt.Errorf("queue the gated-steps publish of %s: %w", w.dispatchProject, err)
	}
	return nil
}

// enqueueProjectController runs at boot and inside each controller mint or registration.
func (w *workflowRuntime) enqueueProjectController(ctx context.Context, tx pgx.Tx) error {
	return w.records.EnqueueProjectController(ctx, tx, w.dispatchProject, time.Now().UTC())
}

// queueRecordedGatesPublish replaces pending publications from the previous release
// before the outbox starts. The first boot also converts legacy approvals using this
// project's policy, which is not stored in the database.
func (w *workflowRuntime) queueRecordedGatesPublish(ctx context.Context) error {
	now := time.Now().UTC()
	err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		if err := w.backfillDesignOpenings(ctx, tx); err != nil {
			return err
		}
		all, err := w.records.PublicationIssues(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		keys := make([]string, 0, len(all))
		recorded := make(map[string]struct{}, len(all))
		for _, issue := range all {
			keys = append(keys, issue.Key)
			recorded[issue.Key] = struct{}{}
		}
		opened, err := w.records.DesignOpenings(ctx, tx, keys)
		if err != nil {
			return err
		}
		for _, issue := range all {
			if issue.DispatchStatus == record.DoneStatus {
				continue
			}
			var open *bool
			if _, known := recorded[issue.Tree]; known {
				open = new(opened[issue.Tree])
			}
			if err := w.records.EnqueueDesignGates(ctx, tx, record.DesignGatesPublish{Issue: issue.Key, Open: open}, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("queue the recorded design openings of %s: %w", w.dispatchProject, err)
	}
	return nil
}

func (w *workflowRuntime) backfillDesignOpenings(ctx context.Context, tx pgx.Tx) error {
	take, err := w.records.TakeDesignOpeningBackfill(ctx, tx, w.dispatchProject)
	if err != nil || !take {
		return err
	}
	issues, err := w.records.DesignOpeningBackfillIssues(ctx, tx, w.dispatchProject)
	if err != nil {
		return err
	}
	var legacy map[string]map[record.DesignStep]record.DesignGate
	if len(w.gatedSteps) != 0 {
		legacy, err = record.ImportLegacyDesignApprovals(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
	}
	for _, issue := range issues {
		gate := record.TreeGate{Steps: w.gatedSteps, Rows: legacy[issue.Key]}
		if len(w.gatedSteps) != 0 && !gate.EverOpened() {
			continue
		}
		if _, err := w.records.MarkDesignOpen(ctx, tx, issue); err != nil {
			return err
		}
	}
	return nil
}

// roleHoldersPublishWindow is how far back the boot looks for a claim change that a release
// before this one made and did not publish (queueRoleHoldersPublish): a claim whose last write is
// older and that does not hold its role is not read. The window bounds the boot's read.
// Each issue inside it costs the boot one outbox row and its lane one PUT, so a longer window
// costs a boot one more of each for every issue whose claims last changed inside the longer span.
const roleHoldersPublishWindow = 7 * 24 * time.Hour

// queueRoleHoldersPublish queues one role-holder publication for each issue of the project that has
// a claim that holds its role (supervise.HoldsRole), or a claim that changed in the last
// roleHoldersPublishWindow (RecentClaimIssues), in one transaction. Every claim write of this
// release that changes a holder queues its own publication in its own transaction (store's
// putClaim), so this pass recovers no change of this release. It publishes what a release that
// published nothing, or another set, left: a daemon that upgrades from such a release starts over
// sessions that Dispatch has never been told of, or, from a release that left a claim the idle
// release suspended out of the set, over such a claim whose role Dispatch no longer names, and a
// roll forward after a rollback to one finds the claims that release changed. A claim that release
// ended longer than roleHoldersPublishWindow before the roll forward stays listed on Dispatch
// until the next change of a claim on its issue. A boot that cannot write the rows fails the boot,
// as the design-gates pass does, and queueing rather than writing means a Dispatch that is down
// refuses no boot. The lane is woken on commit (enqueueRoleHolders), which before attach reaches
// nothing: the outbox's first sweep runs whatever this pass left.
func (w *workflowRuntime) queueRoleHoldersPublish(ctx context.Context) error {
	now := time.Now().UTC()
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := w.records.RecentClaimIssues(ctx, tx, w.dispatchProject, now.Add(-roleHoldersPublishWindow), now)
		if err != nil {
			return err
		}
		for _, issue := range issues {
			if err := w.enqueueRoleHolders(ctx, tx, issue, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("queue the role-holder publications of %s: %w", w.dispatchProject, err)
	}
	return nil
}

// roleHoldersChanged queues the publication of c's issue's role sessions for the ready route
// (api's Options.RoleHoldersChanged), before the claim takes a boot's or a role-regain's ready, in
// a transaction of its own, which owns the commit hook its write registers, so the board lane is
// woken once it commits; it queues none for an issue of another project (enqueueRoleHolders).
// An error is the route's to answer: it refuses the ready with 503, so no task goes first.
func (w *workflowRuntime) roleHoldersChanged(ctx context.Context, c supervise.Claim) error {
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.enqueueRoleHolders(ctx, tx, c.Issue, time.Now().UTC())
	}); err != nil {
		return fmt.Errorf("queue the role-holder publication of %s: %w", c.Issue, err)
	}
	return nil
}

// enqueueRoleHolders queues the publication of issue's role sessions in tx
// (store.EnqueueRoleHolders), and wakes the issue's board lane once tx commits, through the commit
// scope of ctx (store.Transact), which every caller opens. An issue of another project
// queues nothing and wakes nothing, since only that project's daemon runs a row keyed by its issue
// (claim.KeyOfProject). That is an ordinary path, not a fault: every ready of the operator's spawn
// of such an issue takes it, so it is passed over here, before the store, and logs nothing. The
// store's own refusal of such a key stands behind it for every other caller.
func (w *workflowRuntime) enqueueRoleHolders(ctx context.Context, tx pgx.Tx, issue string, nextAt time.Time) error {
	if !claim.KeyOfProject(w.dispatchProject, issue) {
		return nil
	}
	if _, err := store.EnqueueRoleHolders(ctx, tx, w.dispatchProject, issue, nextAt); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { w.wakeRoleHolders(issue) })
	return nil
}

// wakeRoleHolders wakes the board lane of issue, which runs the issue's role-holder publication:
// the wake the store calls once a claim write that queued the publication commits
// (store.Store.PublishRoleHolders), and the one enqueueRoleHolders registers.
func (w *workflowRuntime) wakeRoleHolders(issue string) {
	w.wakeOutbox(issue, record.OutboxKindRoleHoldersPublish)
}

// wakeClaimRelease wakes the claim lane of issue, which runs the release of the Dispatch claim a
// session the daemon left behind holds: the wake the store calls once a claim write that queued
// that release commits (store.Store.ReleaseLeftSessionClaims).
func (w *workflowRuntime) wakeClaimRelease(issue string) {
	w.wakeOutbox(issue, record.OutboxKindClaimRelease)
}
