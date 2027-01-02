package storetest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func PastTheTriggers(t testing.TB, database *store.Store, what string, statements ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range append([]string{`set local session_replication_role = replica`}, statements...) {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func PastTheTriggersWithoutTimeout(t testing.TB, database *store.Store, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	if err := WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}); err != nil {
		t.Fatalf("run %.200s: %v", strings.Join(strings.Fields(statement), " "), err)
	}
}
