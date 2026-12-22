package record

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// EnqueueRecovery returns only an error. Observe the real conditional writer's
// result without replacing it or the outbox insert.
type recoveryQueueWitness struct {
	*Postgres
	calls int
	won   bool
}

func (w *recoveryQueueWitness) QueueRecovery(ctx context.Context, tx pgx.Tx, token claim.Token, c RecoveryCase,
	step int, op SuperviseOp, failedLaunch uint64, at time.Time) (bool, error) {
	w.calls++
	won, err := w.Postgres.QueueRecovery(ctx, tx, token, c, step, op, failedLaunch, at)
	w.won = won
	return won, err
}

func TestTwoRecoveryQueueDecisionsHaveOneWinner(t *testing.T) {
	t.Parallel()
	st, records := migratedStore(t), NewStore()
	issue := issueFixture("TEST-624")
	issue.Project, issue.Parent = testpg.Project, nil
	const role = claim.RoleImplementer
	const recovery = RecoveryProviderErrors
	project, err := claim.ProjectToken(issue.Project)
	must(t, err)
	token, err := claim.AgentToken(project, issue.Key, "implementer-2")
	must(t, err)
	must(t, store.TransactScoped(t.Context(), st.Pool(), "seed the recovery queue issue", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error { return writeIssue(ctx, tx, records, issue) }))
	_, err = st.OpenTreeLifecycle(t.Context(), project, issue.Tree, treelifecycle.AuthorityWorkflow)
	must(t, err)
	reportedAt := time.Unix(1000, 0).UTC()
	_, err = st.AdmitClaim(t.Context(), supervise.Claim{
		Token: token, Project: project, Issue: issue.Key, Tree: issue.Tree,
		Role: role, Generation: issue.Generation, State: supervise.StateIdle, Session: "queue-race",
		ProviderErrorRun: 6, ProviderErrorAt: reportedAt,
	})
	must(t, err)

	type decision struct {
		index int
		at    time.Time
		calls int
		won   bool
		err   error
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	ready := make(chan uint32, 2)
	write := make(chan struct{})
	finished := make(chan decision, 2)
	for i := range 2 {
		workers.Go(func() {
			at := reportedAt.Add(time.Duration(i+1) * time.Second)
			witness := &recoveryQueueWitness{Postgres: records}
			err := testpg.TransactNoBarrierYet(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				c, ok, err := st.ClaimOfProjectTx(ctx, tx, project, token)
				if err != nil {
					return err
				}
				if !ok || c.ProviderErrorRun != 6 || !c.ProviderErrorAt.Equal(reportedAt) {
					return fmt.Errorf("claim %s found=%t with run %d at %s, want six errors at %s",
						token, ok, c.ProviderErrorRun, c.ProviderErrorAt, reportedAt)
				}
				mark, found, err := records.RecoveryMark(ctx, tx, token, recovery)
				if err != nil {
					return err
				}
				due, step := ProviderErrorDue(mark, found, c.ProviderErrorRun, c.ProviderErrorAt, c.CleanTurnAt)
				if found || due != DueStep || step != 1 {
					return fmt.Errorf("mark found=%t (%+v), decision=(%v, %d); want no mark and step 1", found, mark, due, step)
				}
				ready <- tx.Conn().PgConn().PID()
				select {
				case <-write:
				case <-ctx.Done():
					return ctx.Err()
				}
				// Both decisions are already made. The tree lock orders the writes,
				// but neither decision rereads the mark under that lock.
				if err := treelock.Take(ctx, tx, treelock.ForClaims(string(token))); err != nil {
					return err
				}
				return EnqueueRecovery(ctx, tx, witness, issue, token, role, recovery, step, 0, at)
			})
			finished <- decision{index: i, at: at, calls: witness.calls, won: witness.won, err: err}
		})
	}

	var pids [2]uint32
	for i := range pids {
		select {
		case pids[i] = <-ready:
		case result := <-finished:
			t.Fatalf("decision %d ended before both reads: %v", result.index+1, result.err)
		case <-ctx.Done():
			t.Fatalf("only %d decision reads reached the barrier: %v", i, ctx.Err())
		}
	}
	if pids[0] == 0 || pids[1] == 0 || pids[0] == pids[1] {
		t.Fatalf("decision backends at the barrier = %v, want two distinct live PostgreSQL backends", pids)
	}
	close(write)

	var results [2]decision
	for range results {
		select {
		case result := <-finished:
			if result.err != nil || result.calls != 1 {
				t.Fatalf("decision %d: QueueRecovery called %d times, transaction error %v; want one call and a commit",
					result.index+1, result.calls, result.err)
			}
			results[result.index] = result
		case <-ctx.Done():
			t.Fatalf("recovery writes did not both finish: %v", ctx.Err())
		}
	}

	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		mark, found, err := records.RecoveryMark(ctx, tx, token, recovery)
		must(t, err)
		stored, err := tx.Query(ctx, `select `+outboxColumns+` from outbox where issue = $1 and kind = 'supervise' order by id`, issue.Key)
		must(t, err)
		rows, err := pgx.CollectRows(stored, func(row pgx.CollectableRow) (OutboxRow, error) { return scanOutbox(row) })
		must(t, err)
		if results[0].won == results[1].won || len(rows) != 1 {
			t.Fatalf("QueueRecovery results = (%t, %t), outbox rows = %v; want one true, one false and one compact row",
				results[0].won, results[1].won, outboxKeys(rows))
		}
		winner := results[0]
		if results[1].won {
			winner = results[1]
		}
		if !found || mark.Op != "compact" || mark.Step != 1 || mark.Outcome != RecoveryQueued || !mark.QueuedAt.Equal(winner.at) {
			t.Fatalf("recovery mark found=%t, %+v; want compact step 1 queued by decision %d at %s",
				found, mark, winner.index+1, winner.at)
		}
		row := rows[0]
		payload, unreadable := DecodeOutboxPayload(row)
		request, ok := payload.(SuperviseRequest)
		wantRecovery := RecoveryRef{Case: recovery, Step: 1}
		if unreadable != nil || !ok || request.Op != "compact" || request.Claim != token || request.Role != role ||
			request.Tree != issue.Tree || request.Generation != issue.Generation || request.Recovery == nil || *request.Recovery != wantRecovery ||
			row.Lane != LaneLifecycle || !row.NextAt.Equal(winner.at) {
			t.Fatalf("outbox row %d = %s, unreadable=%v, lane=%q, next_at=%s; want decision %d's readable compact step 1 of %s at %s",
				row.ID, row.Payload, unreadable, row.Lane, row.NextAt, winner.index+1, token, winner.at)
		}
	})
}
