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

// ownerJoin carries out the immutable snapshot on its own branch. The currentness read fences
// obsolete rows before GitHub writes; the fact applies the same snapshot under the workflow lock
// after the I/O, so a change during the join cannot authorize a report.
func (r *outbox) ownerJoin(ctx context.Context, row record.OutboxRow, payload record.OwnerJoin) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if issue.Generation != payload.Generation || issue.Key != payload.Issue {
		return nil
	}
	root, err := r.root(ctx, issue)
	if err != nil {
		return err
	}
	if root != nil && root.Left() {
		return nil
	}
	if r.engine == nil {
		return fmt.Errorf("owner join has no workflow engine")
	}
	var current bool
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		current, err = r.records.OwnerJoinCurrent(ctx, tx, payload, r.engine.OwnerJoinConfig())
		return err
	}); err != nil {
		return fmt.Errorf("read current owner join of %s task %s: %w", issue.Key, payload.Task, err)
	}
	if !current {
		return nil
	}
	head, conflicts, err := r.joinOwnerParts(ctx, row, issue, payload.Branch, payload.SourceHeads, payload.PartHeads, payload.AttestationHeads)
	if err != nil {
		return fmt.Errorf("join parts of task %s of %s: %w", payload.Task, issue.Key, err)
	}
	payload.Head, payload.Conflicts = head, conflicts
	id := fmt.Sprintf("owner-joined:%s:%d:%s:%d", issue.Key, payload.Generation, payload.Task, row.ID)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, intake.OwnerJoined{Join: payload}, r.handlers...); err != nil {
		return fmt.Errorf("apply owner join of task %s of %s: %w", payload.Task, issue.Key, err)
	}
	return nil
}

// joinOwnerParts merges the sink and required attestation commits, then proves that the resulting
// head contains every required part and attestation. Conflicts are returned for the owner to repair.
// Each need names a recorded commit, so the join keeps no heads on row (joinBranchAt's immutable).
func (r *outbox) joinOwnerParts(ctx context.Context, row record.OutboxRow, issue record.Issue, branch string, sources, parts, attestations map[string]string) (string, []string, error) {
	ids := slices.Sorted(maps.Keys(sources))
	needs := make([]record.PlanTask, 0, len(ids)+len(attestations))
	for _, id := range ids {
		needs = append(needs, record.PlanTask{Task: id, Branch: sources[id]})
	}
	for _, id := range slices.Sorted(maps.Keys(attestations)) {
		needs = append(needs, record.PlanTask{Task: id, Branch: attestations[id]})
	}
	conflicts, unmerged, github, repo, err := r.joinBranchAt(ctx, row, nil, issue, branch, needs, true)
	if err != nil {
		return "", nil, err
	}
	if unmerged {
		return "", nil, fmt.Errorf("join branch of %s could not be incorporated into %s", issue.Key, branch)
	}
	if len(conflicts) != 0 {
		return "", conflicts, nil
	}
	read, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	head, err := ghbranch.Head(read, github, repo, branch)
	if err != nil {
		return "", nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(parts)) {
		compared, err := github.Compare(read, parts[id], head)
		if err != nil {
			return "", nil, fmt.Errorf("compare part %s with owner join: %w", id, err)
		}
		if compared.Status != "ahead" && compared.Status != "identical" {
			return "", nil, fmt.Errorf("owner join %s does not contain part %s at %s", head, id, parts[id])
		}
	}
	for _, id := range slices.Sorted(maps.Keys(attestations)) {
		compared, err := github.Compare(read, attestations[id], head)
		if err != nil {
			return "", nil, fmt.Errorf("compare attestation %s with owner join: %w", id, err)
		}
		if compared.Status != "ahead" && compared.Status != "identical" {
			return "", nil, fmt.Errorf("owner join %s does not contain attestation %s at %s", head, id, attestations[id])
		}
	}
	return head, nil, nil
}
