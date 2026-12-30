//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const DocumentSearchWord = "zebra"

const (
	DocumentSearchTitle     = "Zebra census plan"
	DocumentSearchSpec      = "The herd crosses the plateau in spring."
	DocumentSearchNotesOld  = "# Field notes\n\nQuagga sightings in the north.\n"
	DocumentSearchNotesNew  = "# Field notes\n\nZebra sightings in the north.\n"
	DocumentSearchAtlasText = "# Atlas\n\nZebra ranges of the plateau.\n"
)

func RunSearchStatement(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string, read func(pgx.CollectableRow) error) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the statement's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	RunSearchStatementIn(t, ctx, tx, statement, arguments, settings, read)
}

func RunSearchStatementIn(t *testing.T, ctx context.Context, tx pgx.Tx, statement string, arguments []any, settings []string, read func(pgx.CollectableRow) error) {
	t.Helper()
	for _, setting := range settings {
		exec := tx.Exec
		if setting == SearchWithoutApproximateIndexes {
			exec = store.ConnForTest(tx).Exec
		}
		if _, err := exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatalf("run the statement: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := read(rows); err != nil {
			t.Fatalf("read a row: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the statement's rows: %v", err)
	}
}
