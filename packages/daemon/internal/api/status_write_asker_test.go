package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func askerRows(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	return askerRowsOf(t, h, issue, `row(reading_seq, status, requester, person)::text`)
}

func askerRowsWhole(t *testing.T, h *harness, issue string) []string {
	t.Helper()
	return askerRowsOf(t, h, issue, `row(reading_seq, status, requester, person, operation)::text`)
}

func askerRowsOf(t *testing.T, h *harness, issue, selected string) []string {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select `+selected+` from own_write_askers where issue = $1 order by reading_seq`, issue)
	if err != nil {
		t.Fatalf("read the askers of %s: %v", issue, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the askers of %s: %v", issue, err)
	}
	return held
}

func standingAsker(t *testing.T, h *harness, asker record.OwnWriteAsker) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, recorded, err := record.NewStore().RecordOwnWriteAsker(ctx, tx, asker)
		if err == nil && !recorded {
			err = fmt.Errorf("an asker of %s already stands at sequence %d", asker.Issue, asker.ReadingSeq)
		}
		return err
	}); err != nil {
		t.Fatalf("record the asker of another route's write: %v", err)
	}
}

func applyEcho(t *testing.T, h *harness, id string, echo intake.DispatchIssue) intake.DispatchIssue {
	t.Helper()
	seen := &factRecorder{}
	if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", id, echo, seen); err != nil {
		t.Fatalf("apply the echo %s of %s: %v", id, echo.Key, err)
	}
	facts := seen.recorded()
	if len(facts) != 1 {
		t.Fatalf("the handlers saw %d facts for the echo %s, want one", len(facts), id)
	}
	return facts[0].(intake.DispatchIssue)
}
