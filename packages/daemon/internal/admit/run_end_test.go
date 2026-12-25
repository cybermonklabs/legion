package admit

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

type wayOut struct{}

func (wayOut) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	records := record.NewStore()
	child, err := records.Issue(ctx, tx, planning)
	if err != nil || child == nil {
		return intake.Result{}, err
	}
	stored, err := records.Plan(ctx, tx, planning, child.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	if stored == nil {
		return intake.Result{}, fmt.Errorf("%s at generation %d has no plan rows, which its seed writes", planning, child.Generation)
	}
	for _, task := range stored.Tasks {
		if err := records.MoveTask(ctx, tx, task.ID, task.Place, record.TaskLeft); err != nil {
			return intake.Result{}, err
		}
	}
	child.OwnState, child.Status = record.IssueDone, "backlog"
	return intake.Result{}, records.PutStanding(ctx, tx, *child, record.PhaseCopy{Phase: phase.Done})
}
