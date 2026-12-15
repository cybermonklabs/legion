package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ownerMergeCurrent fences both sides of GitHub I/O. The workflow has bound the task to this
// join's isolated branch before the row runs and rechecks the fact in its own transaction.
func (r *outbox) ownerMergeCurrent(ctx context.Context, payload record.OwnerMergePrepare) (bool, error) {
	if r.engine == nil {
		return false, fmt.Errorf("owner merge preparation has no workflow engine")
	}
	var current bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, err = r.records.OwnerMergeCurrent(ctx, tx, payload, r.engine.OwnerJoinConfig())
		return err
	})
	return current, err
}

// ownerMergePrepare verifies the isolated join branch. It publishes no PR: the workflow first
// binds that branch while applying the result, then queues a separate fenced PR-open row.
func (r *outbox) ownerMergePrepare(ctx context.Context, row record.OutboxRow, payload record.OwnerMergePrepare) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if issue.Key != payload.Join.Issue || issue.Generation != payload.Join.Generation {
		return nil
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return err
	}
	if root != nil && root.Left() {
		return nil
	}
	if payload.Branch != payload.Join.Branch || payload.Join.Head == "" {
		return fmt.Errorf("owner merge preparation must use the verified join branch and head")
	}
	current, err := r.ownerMergeCurrent(ctx, payload)
	if err != nil || !current {
		return err
	}
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	work, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	head, err := ghbranch.Head(work, github, repo, payload.Branch)
	if err != nil {
		return err
	}
	if head != payload.Join.Head {
		return fmt.Errorf("owner join branch %s moved from its verified head %s to %s", payload.Branch, payload.Join.Head, head)
	}
	for _, heads := range []map[string]string{payload.Join.PartHeads, payload.Join.AttestationHeads} {
		for _, id := range slices.Sorted(maps.Keys(heads)) {
			comparison, err := github.Compare(work, heads[id], head)
			if err != nil {
				return fmt.Errorf("compare owner input %s with join branch: %w", id, err)
			}
			if comparison.Status != "ahead" && comparison.Status != "identical" {
				return fmt.Errorf("owner join branch %s does not contain input %s at %s", head, id, heads[id])
			}
		}
	}
	baseHead, err := ghbranch.Head(work, github, repo, payload.Base)
	if err != nil {
		return err
	}
	compared, err := github.Compare(work, baseHead, head)
	if err != nil {
		return err
	}
	result := intake.OwnerMergePrepared{Prepare: payload, Head: head, NoChange: compared.AheadBy == 0}
	if result.NoChange {
		for _, heads := range []map[string]string{payload.Join.PartHeads, payload.Join.AttestationHeads} {
			for _, id := range slices.Sorted(maps.Keys(heads)) {
				covered, err := github.Compare(work, heads[id], baseHead)
				if err != nil {
					return fmt.Errorf("compare owner input %s with base: %w", id, err)
				}
				if covered.Status != "ahead" && covered.Status != "identical" {
					return fmt.Errorf("base %s does not contain owner input %s at %s", baseHead, id, heads[id])
				}
			}
		}
	}
	current, err = r.ownerMergeCurrent(ctx, payload)
	if err != nil || !current {
		return err
	}
	branchNow, err := ghbranch.Head(work, github, repo, payload.Branch)
	if err != nil {
		return err
	}
	baseNow, err := ghbranch.Head(work, github, repo, payload.Base)
	if err != nil {
		return err
	}
	if branchNow != head || baseNow != baseHead {
		return fmt.Errorf("owner join branch or base moved while preparing the merge")
	}
	current, err = r.ownerMergeCurrent(ctx, payload)
	if err != nil || !current {
		return err
	}
	id := fmt.Sprintf("owner-merge-prepared:%s:%d:%s:%d", issue.Key, payload.Join.Generation, payload.Join.Task, row.ID)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, result, r.handlers...); err != nil {
		return fmt.Errorf("apply owner merge preparation for %s: %w", payload.Join.Task, err)
	}
	return nil
}
