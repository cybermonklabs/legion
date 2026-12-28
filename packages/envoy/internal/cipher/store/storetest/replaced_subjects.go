package storetest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

func TestOnlyWriteReplacedSubjects(t testing.TB, st *store.Store, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`alter table replaced_person_subjects disable trigger replaced_person_subjects_guarded`, nil},
		{statement, args},
		{`alter table replaced_person_subjects enable trigger replaced_person_subjects_guarded`, nil},
	} {
		if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.sql, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}
