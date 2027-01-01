package issues

import (
	"context"

	"fmt"

	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func NewParentStatusRule(ctx context.Context, q store.Queryer, projects []string) (core.ParentStatusRule, error) {
	if len(projects) == 0 {
		return core.ParentStatusRule{}, nil
	}
	var unknown []string
	if err := q.QueryRow(ctx, `
		select coalesce(array_agg(listed.key order by listed.key), '{}')
		from unnest($1::text[]) as listed(key)
		where not exists (select 1 from projects p where p.key = listed.key)
	`, projects).Scan(&unknown); err != nil {
		return core.ParentStatusRule{}, fmt.Errorf("read the projects of DISPATCH_PARENT_STATUS_RULE_PROJECTS: %w", err)
	}
	if len(unknown) > 0 {
		return core.ParentStatusRule{}, fmt.Errorf("DISPATCH_PARENT_STATUS_RULE_PROJECTS names %s, which no project has: name only projects this Dispatch holds",
			strings.Join(unknown, ", "))
	}
	sorted := slices.Sorted(slices.Values(projects))
	return core.ParentStatusRule{Projects: slices.Compact(sorted)}, nil
}

type plannedWrite interface{ IssueWrite() core.IssueWriteStep }

func IssueWriteLocks[Step plannedWrite](steps []Step) []string {
	var keys []string
	for _, planned := range steps {
		step := planned.IssueWrite()
		keys = append(keys, step.Key)
		if step.ParentBefore != nil {
			keys = append(keys, *step.ParentBefore)
		}
		if step.ParentAfter != nil {
			keys = append(keys, *step.ParentAfter)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func locksHeld[Step plannedWrite](held []string, steps []Step) bool {
	for _, lock := range IssueWriteLocks(steps) {
		if _, locked := slices.BinarySearch(held, lock); !locked {
			return false
		}
	}
	return true
}

func LockIssueWriteOwners(ctx context.Context, tx pgx.Tx, keys []string) error {
	owners := make([]store.Owner, 0, len(keys))
	for _, key := range keys {
		owners = append(owners, store.IssueOwner(key))
	}
	return store.LockOwners(ctx, tx, owners...)
}

func previewReopenAbove(ctx context.Context, q core.Queryer, writer core.IssueWriter, rule core.ParentStatusRule, above []string) ([]core.StatusChangeEntry, error) {
	rows, err := issuekit.ReadIssueWriteRows(ctx, q, above)
	if err != nil {
		return nil, err
	}
	var entries []core.StatusChangeEntry
	for row := range rule.AncestorsToReopen(above, rows) {
		if issuekit.SeesAnswerProject(ctx, writer.CallerProject, row.Project, row.Private) {
			entries = append(entries, core.StatusChangeEntry{Key: row.Key, Status: "in_progress", Parent: row.Parent, PreviousLastSeq: row.LastSeq})
		}
	}
	return entries, nil
}
