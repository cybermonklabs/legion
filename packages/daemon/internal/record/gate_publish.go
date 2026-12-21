package record

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// PublishChangedGates records the first opening with the publications it owes.
// A child keeps its own mark in case it becomes a root, but publishes only its current root.
func PublishChangedGates(ctx context.Context, store Store, tx pgx.Tx, root Issue, now time.Time) error {
	changed, err := store.MarkDesignOpen(ctx, tx, root)
	if err != nil || !changed {
		return err
	}
	if !claim.IsTreeRoot(root.Key, root.Tree) {
		return nil
	}
	members, err := store.TreeIssues(ctx, tx, root.Key)
	if err != nil {
		return err
	}
	for _, member := range members {
		if member.DispatchStatus == DoneStatus {
			continue
		}
		if err := store.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: member.Key, Open: new(true)}, now); err != nil {
			return err
		}
	}
	return nil
}

// QueueGatePublication publishes the recorded tree root's mark, or unknown if there is no root.
func QueueGatePublication(ctx context.Context, store Store, tx pgx.Tx, issue Issue, now time.Time) error {
	open, err := ReadDesignOpening(ctx, tx, issue.Project, issue.Tree)
	if err != nil {
		return err
	}
	return store.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue.Key, Open: open}, now)
}

// ReadDesignOpening returns nil when this project has no record of the issue.
func ReadDesignOpening(ctx context.Context, tx pgx.Tx, project, key string) (*bool, error) {
	var open bool
	err := tx.QueryRow(ctx, `select exists (select 1 from design_openings where issue = issues.key)
		from issues where project = $1 and key = $2`, project, key).Scan(&open)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &open, nil
}
