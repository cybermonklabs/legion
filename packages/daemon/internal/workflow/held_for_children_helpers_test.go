package workflow

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var errReaderRolledBack = errors.New("the reader's transaction is rolled back")

type outboxReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func queuedSince(ctx context.Context, q outboxReader, mark int64) ([]heldRow, error) {
	rows, err := q.Query(ctx, `select id, kind, issue, payload from outbox where id > $1 order by id`, mark)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var queued []heldRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			return nil, err
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		queued = append(queued, heldRow{issue: row.Issue, payload: payload})
	}
	return queued, rows.Err()
}

func queuedOn[P record.OutboxPayload](queued []heldRow) []P {
	var on []P
	for _, row := range queued {
		if payload, ok := row.payload.(P); ok && row.issue == "LEGION-208" {
			on = append(on, payload)
		}
	}
	return on
}

func roleMessagesSince(t *testing.T, pool *pgxpool.Pool, mark int64) []string {
	t.Helper()
	queued, err := queuedSince(t.Context(), pool, mark)
	if err != nil {
		t.Fatalf("read the outbox rows queued since row %d: %v", mark, err)
	}
	told := []string{}
	for _, message := range queuedOn[record.RoleMessage](queued) {
		told = append(told, message.Role+": "+message.Body)
	}
	return told
}

type rigWrite func(ctx context.Context, tx pgx.Tx) (intake.Result, error)

func (r *retroRig) applying(fact intake.Fact) rigWrite {
	return func(ctx context.Context, tx pgx.Tx) (intake.Result, error) { return r.engine.Apply(ctx, tx, fact) }
}

func (r *retroRig) written(t *testing.T, key string, writes ...rigWrite) string {
	t.Helper()
	var got string
	err := store.TransactScoped(t.Context(), testpg.ForProject(r.pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		mark := lastOutboxID(t, tx)
		refused := []string{}
		for _, write := range writes {
			fact := r.engine.OpenFact(ctx)
			result, err := write(fact, tx)
			if err != nil {
				return err
			}
			if err := r.engine.SettleFact(fact, tx); err != nil {
				return err
			}
			refused = append(refused, refusalCode(result))
		}
		after, err := r.engine.store.Issue(ctx, tx, key)
		if err != nil || after == nil {
			return fmt.Errorf("read %s after the writes: %+v, %w", key, after, err)
		}
		hold := "none"
		if after.Hold != nil {
			hold = fmt.Sprintf("%q", after.Hold.Reason)
		}
		queued, err := queuedSince(ctx, tx, mark)
		if err != nil {
			return err
		}
		got = fmt.Sprintf("refused %q; %s, stands at %s, hold %s, generation %d, status %s, Dispatch shows %q; queued %v", refused,
			after.Phase, record.StandsAt(*after), hold, after.Generation, after.Status, after.DispatchStatus, comparedRows(queued))
		return errReaderRolledBack
	})
	if !errors.Is(err, errReaderRolledBack) {
		t.Fatalf("the writes' transaction: %v", err)
	}
	return got
}

func comparedRows(queued []heldRow) []string {
	compared := make([]string, 0, len(queued))
	for _, row := range queued {
		compared = append(compared, comparedRow(row))
	}
	return compared
}

func comparedRow(queued heldRow) string {
	row := fmt.Sprintf("%s %s", queued.issue, queued.payload.OutboxKind())
	switch p := queued.payload.(type) {
	case record.Notice:
		return fmt.Sprintf("%s %s %s %s", row, p.Kind, p.Role, p.Phase)
	case record.SuperviseRequest:
		return fmt.Sprintf("%s %s %s %s retro run %d", row, p.Op, p.Role, p.Phase, p.RetroRun)
	case record.StatusWrite:
		return fmt.Sprintf("%s %s", row, p.Status)
	case record.StepRecord:
		ended := "starts"
		if p.EndedAt != nil && p.Result != nil {
			ended = "ends " + *p.Result
		}
		return fmt.Sprintf("%s %s %d %s %s", row, p.Kind, p.Step, p.Role, ended)
	case record.RoleMessage:
		return fmt.Sprintf("%s to %s", row, p.Role)
	case record.MergeForwardMessage:
		return fmt.Sprintf("%s %s %s", row, p.Role, p.Step)
	}
	return row
}

func withAsk(pr record.PullRequest, ask record.MergeForward) record.PullRequest {
	pr.MergeForward = &ask
	return pr
}
