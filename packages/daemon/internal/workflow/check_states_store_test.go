package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const statesRepo = "sjawhar/legion"

func TestTheEngineTakesAStateEventAndChangesNothing(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: issue, Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo,
		Tree: issue, Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: PhaseStatus(phase.Testing), Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: issue, Repo: statesRepo,
		Number: 42, Branch: "legion/" + issue, HeadSHA: headOne})
	seedPhase(t, pool, record.PhaseRow{Issue: issue, Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: issue, Role: claim.RoleTester, Claim: "tester-claim"})
	engine := mergingEngine()
	failed := intake.DispatchCheckState{Key: issue, Mark: record.EventMark{Seq: 1003, At: stepClock}, Repo: statesRepo, Head: headOne,
		PullRequests: []int{42}, Checks: []string{"k1", "k2"}, Check: "k1", State: "unknown", Reason: "read_failed", Roles: []string{"implementer"},
		CICase: "failure", Results: []string{"ci-run:7"}, FailedCIRunIDs: []int64{7}}
	const eventID = "dispatch-event:LEGION-208:1003"
	if result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "dispatch", eventID, failed, engine, admissionStub{}); err != nil || result.Refusal != nil {
		t.Fatalf("apply the state event: %+v, %v", result.Refusal, err)
	}

	var processed int
	var got *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(t.Context(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`, eventID).Scan(&processed); err != nil {
			return err
		}
		var err error
		got, err = record.NewStore().Issue(t.Context(), tx, issue)
		return err
	})
	if processed != 1 {
		t.Fatalf("the state event left %d processed records, want its record", processed)
	}
	if got == nil || got.Phase != phase.Testing {
		t.Fatalf("%s after the state event = %+v, want it still in testing: a state moves nothing", issue, got)
	}
	if messages := roleMessagesOf(t, pool, issue); len(messages) != 0 {
		t.Fatalf("the state event of a failed CI run sent %+v, want no message: the task workflow's read tells a failure", messages)
	}

	reader := mergingEngine()
	totals := 0
	reader.cfg.ReadTotals = func(context.Context, []claim.Token, bool) (FactReads, FactPendingFinals, FactSkippedReads) {
		totals++
		return nil, nil, nil
	}
	counted := &beginCounter{Pool: pool}
	reader.ReadFact(t.Context(), counted, failed)
	if counted.begun != 0 || totals != 0 {
		t.Fatalf("before the state event's transaction ReadFact began %d transactions and read totals %d times, want neither: it starts and ends no step",
			counted.begun, totals)
	}
}

type beginCounter struct {
	*pgxpool.Pool
	begun int
}

func (p *beginCounter) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	p.begun++
	return p.Pool.BeginTx(ctx, options)
}
