package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The backfill must copy the known merges, not open PRs or a linked merge presented as an own take.
// Job daemon-go-9jzhj also runs the rollback chain: it must restore the old index and remove this table.
func TestThePullRequestMergeMigrationKeepsOnlyRecordedMerges(t *testing.T) {
	t.Parallel()
	const issue, repo, branch, base = "LEGION-208", "acme/widgets", "legion/LEGION-208", "legion/LEGION-300"
	st := emptyStore(t)
	migrateThrough(t, st, 20261222141703-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch, merge_number, merge_repo, merge_sha, merge_base)
		values ('LEGION-208', 'LEGION-300', 'LEGION', 'the child', 'verifying', 3, 'testing', 'B', 1,
		'acme/widgets', 'acme/widgets', 'main', 43, 'acme/widgets', 'm43', 'legion/LEGION-300')`,
		`insert into pull_requests (issue, repo, number, branch, base, state, head_sha, head_updated_at, failing,
		fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted, merge_sha, merged_at, merged_into_issue_base, merged_as_own)
		values
		('LEGION-208', 'acme/widgets', 43, 'legion/LEGION-208', 'legion/LEGION-300', 'merged', 'h43', now(), '[]', 0, 0, '[]', 3, '', '', 'm43', now(), true, true),
		('LEGION-208', 'acme/widgets', 44, 'legion/LEGION-208', 'main', 'merged', 'h44', now(), '[]', 0, 0, '[]', 3, '', '', 'm44', now(), false, false),
		('LEGION-208', 'acme/widgets', 45, 'legion/LEGION-208', 'main', 'open', 'h45', now(), '[]', 0, 0, '[]', 3, '', '', '', null, false, false)`)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		merges, err := records.PullRequestMergesFrom(ctx, tx, []string{repo}, branch)
		if err != nil {
			return err
		}
		if len(merges) != 2 || merges[0].Number != 43 || merges[1].Number != 44 {
			t.Fatalf("backfilled merges = %+v, want #43 and #44 but not open pull request #45", merges)
		}
		own, err := records.LatestOwnMerge(ctx, tx, issue)
		if err != nil {
			return err
		}
		if own == nil || own.Number != 43 || own.Head != "h43" || own.SHA != "m43" || own.Base != base || !own.MergedIntoIssueBase {
			t.Fatalf("backfilled own merge = %+v, want the child's recorded stacked merge #43", own)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
