package store

// Scratch for INFRA-10310 (not for merge): the candidates for the test of a write that PostgreSQL plans again.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

const scratchLingerLeft = `update issues i set linger_until = now() + interval '1 hour'
	where i.project = $1 and i.key <> i.tree and i.phase = 'done' and i.status = any($2) and i.linger_until is null
		and exists (select 1 from claims c where c.issue = i.key and c.project = $3)`

func TestScratchWriteReplanCandidates(t *testing.T) {
	t.Parallel()
	off := `alter table claims set (autovacuum_enabled = false);
alter table issues set (autovacuum_enabled = false);
alter table outbox set (autovacuum_enabled = false)`
	for _, c := range []struct {
		name  string
		seeds []string
		sql   string
		args  []any
	}{
		{"linger_left_no_issue_triggers", []string{pgplan.ClaimsFixture, planSeed, off, "alter table issues disable trigger user"}, scratchLingerLeft, []any{"legion", []string{"done"}, "legion"}},
		{"linger_left", []string{pgplan.ClaimsFixture, planSeed, off}, scratchLingerLeft, []any{"legion", []string{"done"}, "legion"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			template := migratedStoreTemplate.Clone(t, "legion_store_plan_writes")
			seedDatabase(t, template, c.seeds...)
			sealer, err := pgxpool.New(context.Background(), template)
			if err != nil {
				t.Fatal(err)
			}
			pgplan.Seal(t, sealer, "claims")
			sealer.Close()
			send := func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, c.sql, c.args...)
				return err
			}
			reused, reusedRuns := measureAfterAPlanDrop(t, template, false, send)
			again, againRuns := measureAfterAPlanDrop(t, template, true, send)
			t.Logf("CANDIDATE %s: measured runs %d with the cached plan, %d after a drop; rows read %d then %d; heap rows fetched %d then %d",
				c.name, reusedRuns, againRuns, reused.RowsRead, again.RowsRead, reused.HeapRowsFetched, again.HeapRowsFetched)
		})
	}
}
