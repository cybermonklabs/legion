package admit

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/jackc/pgx/v5"
)

func TestTheEndOfARunReadsNoOtherIssuesRuns(t *testing.T) {
	t.Parallel()
	type cost struct{ statements, rows int64 }
	measure := func(t *testing.T, others int) cost {
		t.Helper()
		pool, _, engine := seedFinishingTree(t)
		inTx(t, pool, func(tx pgx.Tx) {
			ctx, records := context.Background(), record.NewStore()
			for i := range others {
				key := fmt.Sprintf("LEGION-%d", 6000+i)
				other := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: testProject,
					Title: key, Phase: phase.Testing, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "Z", LastDispatchSeq: 1}
				if err := seedPut(ctx, tx, records, other); err != nil {
					t.Fatalf("seed %s: %v", key, err)
				}
			}
		})
		counter := &statementCounter{}
		counted := countedPool(t, pool, counter)
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(counted), "dispatch", "park-planning", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 4,
			Type: "issue.updated", Status: "backlog", Title: planning, Parent: finishedRoot, Rank: "B", HandedOver: true}, engine); err != nil {
			t.Fatalf("park %s: %v", planning, err)
		}
		measured := cost{counter.sent.Load(), counter.rows.Load()}
		assertStepWrites(t, pool, planning, end("stopped", "step", 1, 1, 1))
		var open int
		if err := pool.QueryRow(context.Background(), `select count(*) from step_starts where run = 'open' and issue ~ '^LEGION-6[0-9]{3}$'`).Scan(&open); err != nil || open != others {
			t.Fatalf("open runs of the other issues = %d, %v; want all %d still open", open, err, others)
		}
		return measured
	}
	few, many := measure(t, 2), measure(t, 200)
	if few != many {
		t.Errorf("parking one issue made %d statements reading %d rows with 200 other runs open, and %d reading %d with 2; want as many",
			many.statements, many.rows, few.statements, few.rows)
	}
}

func TestAStopReachedFromAnotherProjectEndsTheOpenRun(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	open := func(key string) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and run = 'open'`, key).Scan(&count); err != nil {
			t.Fatalf("read open runs of %s: %v", key, err)
		}
		return count
	}
	if open(planning) != 1 || open(inRetro) != 1 {
		t.Fatal("premise: the reached child and its sibling must each have an open run")
	}
	fact := intake.StopReached{Issue: planning, By: "OTHER-1", Cause: record.StopBacklog, BySeq: 1}
	if result, err := applyRankedFact(t, t.Context(), pool, "dispatch", "stop-reached", fact, engine, admission); err != nil || result.Refusal != nil {
		t.Fatalf("apply the stop: refusal %+v, error %v", result.Refusal, err)
	}
	if got := issue(t, pool, planning); got.Phase != phase.Done || got.StoppedBy != fact.By || open(planning) != 0 {
		t.Fatalf("the reached child = %+v with %d open runs, want it stopped with no open run", got, open(planning))
	}
	if open(inRetro) != 1 {
		t.Fatal("the stop also ended a sibling's run")
	}
}
