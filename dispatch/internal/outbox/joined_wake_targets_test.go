package outbox

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
)

func finalizedEventOfEachPull(t *testing.T, database *store.Store) map[int64]int {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		select issue_key, number, 'pull_request.finalized', '{"kind":"system","id":"pull-request-finalized"}',
			jsonb_build_object('repository', repo, 'number', number, 'head', head_sha, 'merge', merge_commit_sha,
				'state', state, 'base', base_ref, 'protected', true), false
		from pull_request_heads order by number returning id, seq`)
	if err != nil {
		t.Fatalf("store the event of each pull request: %v", err)
	}
	pulls := map[int64]int{}
	var id int64
	var number int
	if _, err := pgx.ForEachRow(rows, []any{&id, &number}, func() error {
		pulls[id] = number
		return nil
	}); err != nil {
		t.Fatalf("store the event of each pull request: %v", err)
	}
	return pulls
}

func TestAMergeWakesTheIssuesWhosePullRequestsMergedThroughIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sources := storetest.SeedMergeSources(t, database.Pool)
	pulls := finalizedEventOfEachPull(t, database)
	check := func(reader string) {
		t.Helper()
		targets, err := readTaskJoinedWakeTargets(t.Context(), database.Pool, slices.Collect(maps.Keys(pulls)))
		if err != nil {
			t.Fatalf("%s: %v", reader, err)
		}
		woken := map[int][]string{}
		for id, issues := range targets {
			for _, target := range issues {
				if target.project != storetest.MergeSourcesProject {
					t.Errorf("%s wakes %s in the project %q, want %q", reader, target.issue, target.project, storetest.MergeSourcesProject)
				}
				woken[pulls[id]] = append(woken[pulls[id]], target.issue)
			}
		}
		sources.Require(t, reader, woken)
	}
	check("the wake read")
	if _, err := database.Pool.Exec(t.Context(), `drop index if exists pull_request_heads_merged_repository_merge_commit`); err != nil {
		t.Fatal(err)
	}
	check("the wake read while its index is owed")
}

func TestTheJoinedWakeReadLeavesTheRepositorysOtherMergesUnread(t *testing.T) {
	t.Parallel()
	const unrelated, most = 5000, 200
	database := storetest.Open(t)
	storetest.SeedMergeSources(t, database.Pool)
	var merged int64
	for id, number := range finalizedEventOfEachPull(t, database) {
		if number == storetest.MergeSourcesChain {
			merged = id
		}
	}
	storetest.SeedUnrelatedMerges(t, database.Pool, unrelated)

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	recorded := &explaintest.RecordedTx{Tx: tx}
	targets, err := readTaskJoinedWakeTargets(t.Context(), recorded, []int64{merged})
	if err != nil || len(targets[merged]) != 3 {
		t.Fatalf("the merge that three pull requests merged through wakes %v, want their three issues: %v", targets[merged], err)
	}
	statement := recorded.Holding(t, "merge_targets")
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, t.Context(), tx, statement, mode, "json")
		read := map[string]float64{}
		for _, scan := range explaintest.ScanReads(t, plan) {
			read[scan.Relation] += scan.RowsRead
		}
		for _, relation := range []string{"pull_request_heads", "issues"} {
			if read[relation] == 0 || read[relation] > most {
				t.Errorf("under %s, beside %d other merges, the read takes %.0f rows of %s, want some and at most %d:\n%s",
					mode, unrelated, read[relation], relation, most, explaintest.Outline(t, plan))
			}
		}
	}
}
