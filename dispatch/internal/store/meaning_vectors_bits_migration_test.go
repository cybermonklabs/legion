package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const meaningVectorsBitsVersion = 20261223070000

const meaningVectorsItemVectorVersion = 20270101053000

const insertMigratedVectors = `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
	select 'LABL', kind, $1 || '#b1', $1, 'user', 'model', (` + signedVector + `)::halfvec(1536)
	from unnest(array['document_block', 'message_block']) kind`

// TestAMigrationThatRewritesTheVectorsEmptiesThemOnlyWhereTheirFillNeverRan: a fill that has never run
// writes every vector from the start, so the migration drops the rows the triggers made and rewrites none.
// A fill that has begun writes no vector twice, so every row stays, in the new layout. In the last
// row the fill's first batch is open when the migration starts and commits while it waits: the
// migration must read the position after it has the fill's row, or it drops the batch's vector and
// the fill never returns to it.
func TestAMigrationThatRewritesTheVectorsEmptiesThemOnlyWhereTheirFillNeverRan(t *testing.T) {
	t.Parallel()
	for _, migration := range []struct {
		name    string
		version int
		laidOut string
	}{
		{"the bits", meaningVectorsBitsVersion, `(document_bits is not null and embedding_prefix is null) = (kind = 'document_block')`},
		{"the vector in the row", meaningVectorsItemVectorVersion, `item_vector is not distinct from case when kind = 'message_block' then embedding end`},
	} {
		t.Run(migration.name, func(t *testing.T) {
			t.Parallel()
			testRewriteOfTheVectors(t, migration.version, migration.laidOut)
		})
	}
}

func testRewriteOfTheVectors(t *testing.T, version int, laidOutSQL string) {
	for _, test := range []struct {
		name, fill string
		openBatch  bool
		kept       int
	}{
		{"never run, paused for its backup", `kind = '', id = '', done = false, paused = true, requires_backup = true`, false, 0},
		{"never run, not paused", `kind = '', id = '', done = false, paused = false, requires_backup = false`, false, 0},
		{"at its first key", `kind = 'ask_part', id = 'ask/a#p1', done = false, paused = true, requires_backup = false`, false, 2},
		{"at the start of a later kind", `kind = 'issue', id = '', done = false, paused = false, requires_backup = false`, false, 2},
		{"done", `kind = '', id = '', done = true, paused = false, requires_backup = false`, false, 2},
		{"its first batch open", `kind = '', id = '', done = false, paused = false, requires_backup = false`, true, 4},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := openMigratedTestStore(t, version-1)
			execFixture(t, ctx, db, "make the project", `insert into projects (key, name, default_assignee) values ('LABL', 'LABL', 'alice')`)
			execFixture(t, ctx, db, "copy a vector as a trigger does", insertMigratedVectors, textRepeatDocument)
			execFixture(t, ctx, db, "set the fill", `update meaning_vectors_fill set `+test.fill)
			migrate := func() error { return db.migrate(ctx, migrationsThrough(t, version)) }
			if !test.openBatch {
				if err := migrate(); err != nil {
					t.Fatalf("migrate: %v", err)
				}
			} else {
				batch, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the batch: %v", err)
				}
				defer batch.Rollback(ctx)
				if _, err := batch.Exec(ctx, `select from meaning_vectors_fill where singleton for update`); err != nil {
					t.Fatalf("lock the fill's row: %v", err)
				}
				if _, err := batch.Exec(ctx, insertMigratedVectors, textRepeatOtherDocument); err != nil {
					t.Fatalf("copy the batch's vector: %v", err)
				}
				if _, err := batch.Exec(ctx, `update meaning_vectors_fill set kind = 'document_block', id = $1 where singleton`, textRepeatOtherDocument+"#b1"); err != nil {
					t.Fatalf("move the fill: %v", err)
				}
				migrated := make(chan error, 1)
				go func() { migrated <- migrate() }()
				awaitMigrationLockWait(t, db, BackendPID(batch))
				if err := batch.Commit(ctx); err != nil {
					t.Fatalf("commit the batch: %v", err)
				}
				if err := testwait.Receive(t, "the migration", migrated); err != nil {
					t.Fatalf("migrate beside the batch: %v", err)
				}
			}
			var rows, laidOut int
			if err := db.Pool.QueryRow(ctx, `select count(*), count(*) filter (where `+laidOutSQL+`)
				from meaning_vectors`).Scan(&rows, &laidOut); err != nil {
				t.Fatalf("read the vectors: %v", err)
			}
			if got, want := fmt.Sprintf("%d vectors, %d in the new layout", rows, laidOut), fmt.Sprintf("%d vectors, %d in the new layout", test.kept, test.kept); got != want {
				t.Errorf("after the migration: %s, want %s", got, want)
			}
		})
	}
}

func awaitMigrationLockWait(t *testing.T, store *Store, writer uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the runner's backend to wait on the writer's lock (backend %d)", writer), func() (bool, bool) {
		var waiting bool
		if err := store.Pool.QueryRow(context.Background(), `
			select exists (select 1 from pg_stat_activity
			where pid in (`+runnerBackend+`) and $2 = any(pg_blocking_pids(pid)))
		`, migrationLockKey, int32(writer)).Scan(&waiting); err != nil {
			t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
		}
		return waiting, waiting
	})
}
