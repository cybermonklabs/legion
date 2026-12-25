package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const flowHoldsVersion = 20261223185352

func TestTheFlowHoldsSwitchRefusesAControllerAuthor(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, flowHoldsVersion)
	at := time.Date(2026, 12, 23, 18, 53, 52, 0, time.UTC)
	record := func(by PauseActor) error {
		return Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return RecordFlowHoldsTx(ctx, tx, "LEGION", false, by, "review the flow target", at)
		})
	}
	if err := record(PauseActor{Kind: PauseByOperator}); err != nil {
		t.Fatalf("the operator's switch: got %v, want it recorded", err)
	}
	var refused *pgconn.PgError
	if err := record(PauseActor{Kind: PauseByController, Session: "ses_controller"}); err == nil || errors.As(err, &refused) {
		t.Errorf("RecordFlowHoldsTx with a controller as author: got %v, want a refusal before it writes", err)
	}
	_, err := st.Pool().Exec(t.Context(), `insert into project_flow_holds_changes(project,holds,by_kind,by_session,reason,changed_at)
		values ('LEGION', false, 'controller', 'ses_controller', 'an agent turns the holds off', $1)`, at)
	if !errors.As(err, &refused) || refused.Code != "23514" {
		t.Errorf("a controller-authored switch row written straight to the table: got %v, want a check violation", err)
	}
	var authors []string
	rows, err := st.Pool().Query(t.Context(), `select by_kind || ':' || by_session from project_flow_holds_changes order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var author string
		if err := rows.Scan(&author); err != nil {
			t.Fatal(err)
		}
		authors = append(authors, author)
	}
	if err := rows.Err(); err != nil || len(authors) != 1 || authors[0] != "operator:" {
		t.Errorf("recorded switch authors: got %v (%v), want only the operator's", authors, err)
	}
}
