package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestLeaveQueuesTheClaimRelease(t *testing.T) {
	t.Parallel()
	parkedTree := map[string]int{"supervise": 12, "issue_suspend": 2, "linger_close": 1}
	parkedChild := map[string]int{"supervise": 6, "issue_suspend": 1, "notice": 1}
	for _, tc := range []struct {
		name     string
		lingers  bool
		operator bool
		leave    func(ctx context.Context, tx pgx.Tx, engine *Engine, root, child record.Issue) error
		releases []string
		kinds    map[string]int
	}{
		{
			name: "a root moved to backlog",
			leave: func(ctx context.Context, tx pgx.Tx, engine *Engine, root, _ record.Issue) error {
				return engine.leave(ctx, tx, root, "backlog", "a test")
			},
			releases: []string{"LEGION-208"},
			kinds:    withRelease(parkedTree),
		},
		{
			name: "a root moved to icebox",
			leave: func(ctx context.Context, tx pgx.Tx, engine *Engine, root, _ record.Issue) error {
				return engine.leave(ctx, tx, root, "icebox", "a test")
			},
			releases: []string{"LEGION-208"},
			kinds:    withRelease(parkedTree),
		},
		{
			name: "a root moved to triage",
			leave: func(ctx context.Context, tx pgx.Tx, engine *Engine, root, _ record.Issue) error {
				return engine.leave(ctx, tx, root, "triage", "a test")
			},
			releases: []string{"LEGION-208"},
			kinds:    withRelease(parkedTree),
		},
		{
			name: "a child moved to backlog",
			leave: func(ctx context.Context, tx pgx.Tx, engine *Engine, _, child record.Issue) error {
				return engine.leave(ctx, tx, child, "backlog", "a test")
			},
			releases: []string{"LEGION-209"},
			kinds:    withRelease(parkedChild),
		},
		{
			name: "a root released for want of an admission slot",
			leave: func(ctx context.Context, tx pgx.Tx, engine *Engine, root, _ record.Issue) error {
				return engine.LeaveUnslotted(ctx, tx, root)
			},
			releases: []string{"LEGION-208"},
			kinds:    withRelease(parkedTree),
		},
		{
			name: "a root closed as done",
			leave: func(ctx context.Context, tx pgx.Tx, engine *Engine, root, _ record.Issue) error {
				return engine.leave(ctx, tx, root, "done", "a test")
			},
			kinds: map[string]int{"supervise": 12, "issue_suspend": 2, "linger_close": 1},
		},
		{
			name: "a child closed as done",
			leave: func(ctx context.Context, tx pgx.Tx, engine *Engine, _, child record.Issue) error {
				return engine.leave(ctx, tx, child, "done", "a test")
			},
			kinds: map[string]int{"supervise": 6, "issue_suspend": 1, "notice": 1},
		},
		{
			name:    "a root whose tree already lingers",
			lingers: true,
			leave: func(ctx context.Context, tx pgx.Tx, engine *Engine, root, _ record.Issue) error {
				return engine.leave(ctx, tx, root, "backlog", "a test")
			},
			kinds: map[string]int{},
		},
		{
			name:     "a root whose tree the operator holds",
			operator: true,
			leave: func(ctx context.Context, tx pgx.Tx, engine *Engine, root, _ record.Issue) error {
				return engine.leave(ctx, tx, root, "backlog", "a test")
			},
			releases: []string{"LEGION-208"},
			kinds:    withRelease(map[string]int{}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			if tc.lingers {
				until := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
				root.LingerUntil = &until
			}
			parent := root.Key
			child := record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
			seedAt(t, pool, root, phase.Implementing)
			seedAt(t, pool, child, phase.Implementing)
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implementer"})
			seedPhase(t, pool, record.PhaseRow{Issue: child.Key, Role: claim.RoleImplementer, Claim: "child-implementer"})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head-42", Failing: []string{}})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: child.Key, Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", HeadSHA: "head-43", Failing: []string{}})
			if tc.operator {
				seedOperatorTree(t, pool, root.Tree)
			} else {
				seedTreeLifecycle(t, pool, root.Tree)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return tc.leave(ctx, tx, engine, root, child)
			})

			if got := claimReleases(t, pool); !sameStrings(got, tc.releases) {
				t.Fatalf("claim_release rows = %v, want %v", got, tc.releases)
			}
			if got := finishedTaskKeys(t, pool); len(got) != 0 {
				t.Fatalf("the retained close queued task-finished notices for %v without Dispatch task facts", got)
			}
			if got := queuedKinds(t, pool); !sameCounts(got, tc.kinds) {
				t.Fatalf("queued rows = %v, want %v", got, tc.kinds)
			}
		})
	}
}

func TestAGoverningRootStopLeavesTheOperatorsTreeAlone(t *testing.T) {
	t.Parallel()
	for _, prepared := range []bool{false, true} {
		name := "direct"
		if prepared {
			name = "prepared from Dispatch"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			root, child := "LEGION-208", "LEGION-209"
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion",
				DefaultBranch: "main", Rank: "U", Status: "in_progress", Generation: 1, LastDispatchSeq: 1}, phase.Implementing)
			seedAt(t, pool, record.Issue{Key: child, Tree: root, Parent: &root, Project: "LEGION", Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion",
				DefaultBranch: "main", Rank: "V", Status: "in_progress", Generation: 1, LastDispatchSeq: 1}, phase.Implementing)
			seedOperatorTree(t, pool, root)
			engine := testEngine(config.DesignGateRootIssues, nil)
			fact := intake.DispatchIssue{Key: root, Status: "backlog", Type: "issue.updated", Seq: 2, Rank: "U", Title: root,
				ResolvedRepo: "sjawhar/legion", PersonActor: "smoke", StatusChanged: true}
			if prepared {
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					ctx = WithDispatchStop(ctx, root, parkStopActor(fact), fact.Seq, []string{root, child})
					_, err := engine.Apply(ctx, tx, fact)
					return err
				})
			} else {
				applyFacts(t, pool, engine)("person-backlog", fact)
			}
			if got := issueRecord(t, pool, root); got.StoppedBy != root {
				t.Fatalf("the stop of %s was recorded as %q, want its own key", root, got.StoppedBy)
			}
			if got := issueRecord(t, pool, child); got.StoppedBy != "" || got.Phase != phase.Implementing {
				t.Fatalf("the operator's member %s after the governing root stopped is at %s, stopped by %q; want its work left alone",
					child, got.Phase, got.StoppedBy)
			}
		})
	}
}

func withRelease(park map[string]int) map[string]int {
	kinds := map[string]int{"claim_release": 1}
	for kind, count := range park {
		kinds[kind] = count
	}
	return kinds
}

func applyInTx(t *testing.T, pool *pgxpool.Pool, engine *Engine, apply func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	bootBefore(t, pool, engine)
	factTx(t, pool, engine, apply)
}

func factTx(t *testing.T, pool *pgxpool.Pool, engine *Engine, apply func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		if err := apply(ctx, tx); err != nil {
			return fmt.Errorf("leave: %w", err)
		}
		if err := engine.SettleFact(ctx, tx); err != nil {
			return fmt.Errorf("settle: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	factLeft(t, pool)
}

func seedOperatorTree(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			return err
		}
		_, err = record.NewStore().OpenTreeLifecycle(testpg.Held(t, t.Context()), tx, project, key, treelifecycle.AuthorityOperator)
		return err
	})
}

func claimReleases(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select issue, payload::text from outbox where kind = 'claim_release' order by id")
	if err != nil {
		t.Fatalf("read claim releases: %v", err)
	}
	defer rows.Close()
	var issues []string
	for rows.Next() {
		var issue, payload string
		if err := rows.Scan(&issue, &payload); err != nil {
			t.Fatalf("scan claim release: %v", err)
		}
		if payload != "{}" {
			t.Fatalf("claim release of %s carries %s, want an empty payload", issue, payload)
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate claim releases: %v", err)
	}
	return issues
}

func finishedTaskKeys(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select issue || '/' || coalesce(payload->'taskFinished'->>'task', '')
		from outbox where kind = 'notice' and payload->>'kind' = 'task-finished' order by id`)
	if err != nil {
		t.Fatalf("read task-finished rows: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read task-finished issue and task keys: %v", err)
	}
	return keys
}

func queuedKinds(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind from outbox where kind <> $1`, string(record.OutboxKindStepRecord))
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("scan outbox kind: %v", err)
		}
		counts[kind]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate outbox kinds: %v", err)
	}
	return counts
}
