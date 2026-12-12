package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// claimStorage is the relfilenode of claims and of each of its indexes by name, as pg_class and
// pg_index give them: the files that a build, a drop or a rebuild of an index of claims, or a
// rewrite of the table, changes. A database without claims holds none.
type claimStorage struct {
	table   int64
	indexes map[string]int64
}

// readClaimStorage reads claimStorage through q.
func readClaimStorage(t *testing.T, ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) claimStorage {
	t.Helper()
	rows, err := q.Query(ctx, `select '', relfilenode::bigint from pg_class where oid = to_regclass('claims')
		union all
		select i.indexrelid::regclass::text, c.relfilenode::bigint from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass('claims')`)
	if err != nil {
		t.Fatalf("read the relfilenodes of claims and its indexes: %v", err)
	}
	defer rows.Close()
	storage := claimStorage{indexes: map[string]int64{}}
	for rows.Next() {
		var name string
		var file int64
		if err := rows.Scan(&name, &file); err != nil {
			t.Fatal(err)
		}
		if name == "" {
			storage.table = file
		} else {
			storage.indexes[name] = file
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return storage
}

// changesTo is each change from s to after: an index of claims added or dropped, and claims or an
// index of it whose relfilenode moved.
func (s claimStorage) changesTo(after claimStorage) []string {
	var changes []string
	if s.table != after.table {
		changes = append(changes, fmt.Sprintf("rewrites claims (relfilenode %d, then %d)", s.table, after.table))
	}
	for name, file := range after.indexes {
		before, ok := s.indexes[name]
		if !ok {
			changes = append(changes, "adds the index "+name+" of claims")
		} else if before != file {
			changes = append(changes, fmt.Sprintf("rebuilds the index %s of claims (relfilenode %d, then %d)", name, before, file))
		}
	}
	for name := range s.indexes {
		if _, ok := after.indexes[name]; !ok {
			changes = append(changes, "drops the index "+name+" of claims")
		}
	}
	slices.Sort(changes)
	return changes
}

// migrationsAtBase is the file name of each migration testdata/migrations-at-base.txt lists.
func migrationsAtBase(t *testing.T) map[string]bool {
	t.Helper()
	text, err := os.ReadFile("testdata/migrations-at-base.txt")
	if err != nil {
		t.Fatalf("read the migrations at the base: %v", err)
	}
	names := map[string]bool{}
	for _, name := range strings.Fields(string(text)) {
		names[name] = true
	}
	return names
}

// No migration after the base builds, drops or rebuilds an index of claims, or rewrites the table.
// A migration runs in one transaction under the migration lock before the daemon serves
// (Store.Migrate), so a create index there holds a share lock on claims, which stops every claim
// write for as long as the build reads the table, and a drop, a reindex or a rewrite stops them
// too. testdata/migrations-at-base.txt holds the file name of each migration of main at
// 398b70c6, one a line, written with
//
//	git ls-tree --name-only 398b70c6 -- packages/daemon/internal/store/migrations/ | sed 's|.*/||' | grep '\.up\.sql$'
//
// Names mark the base, not versions, since a migration can merge after another of a higher
// version. The test applies every embedded migration in version order to an empty database and,
// for each one the file does not name, reads the indexes of claims from pg_index and the
// relfilenode of claims and of each index from pg_class before and after it. It fails where the
// migration adds or drops an index of claims, or moves a relfilenode, as a reindex or a rewrite of
// the table does; an alter index ... set (deduplicate_items = off) does neither. It also fails a
// name the file holds that no embedded migration has. A planted statement of each kind that
// changes the storage, run on the migrated database in a transaction that rolls back, reads as a
// change, and the alter as none.
//
// A change that adds an index of claims adds it to claimIndexes, which the daemon builds while it
// serves (Store.BuildClaimIndexes), not to a migration. The file is written again, with the
// command above at a later commit, only by a change that means a migration of its own to build,
// drop or rebuild an index of claims, or to rewrite the table, and says why claim writes can wait
// for it.
func TestEveryMigrationAfterTheBaseLeavesTheIndexesOfClaimsAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := migrationsAtBase(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for name := range base {
		if !slices.ContainsFunc(all, func(migration migrations.Migration) bool { return migration.Name == name }) {
			t.Errorf("testdata/migrations-at-base.txt names %s, which no embedded migration is", name)
		}
	}
	st := emptyStore(t)
	for _, migration := range all {
		if base[migration.Name] {
			if _, err := st.apply(ctx, migration); err != nil {
				t.Fatalf("apply %s: %v", migration.Name, err)
			}
			continue
		}
		before := readClaimStorage(t, ctx, st.pool)
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
		for _, change := range before.changesTo(readClaimStorage(t, ctx, st.pool)) {
			t.Errorf("%s, a migration after the base, %s, which stops claim writes while it runs", migration.Name, change)
		}
	}

	for _, planted := range []struct {
		statement string
		changes   bool
	}{
		{"create index planted_claims_tree on claims (tree)", true},
		{"drop index claims_session", true},
		{"reindex index claims_live", true},
		{"alter table claims add column planted float8 not null default random()", true},
		{"alter index claims_live set (deduplicate_items = off)", false},
	} {
		tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		before := readClaimStorage(t, ctx, tx)
		if _, err := tx.Exec(ctx, planted.statement); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: %v", planted.statement, err)
		}
		changes := before.changesTo(readClaimStorage(t, ctx, tx))
		_ = tx.Rollback(ctx)
		if got := len(changes) > 0; got != planted.changes {
			t.Errorf("a migration that runs %s changes the storage of claims = %t (%v), want %t", planted.statement, got, changes, planted.changes)
		}
	}
}

// queuedBehind runs write, which sends its statements on the backend writer, beside the open
// transaction of the backend holder, and answers whether writer queued behind holder before write
// returned, read from pg_blocking_pids through watch at testwait's pace, and the channel write's
// answer comes on. A write that queued answers only once holder's transaction ends.
func queuedBehind(t *testing.T, ctx context.Context, watch *pgxpool.Pool, holder, writer int32, what string, write func() error) (bool, <-chan error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- write() }()
	queued := testwait.Until(t, what+" to commit or to queue behind the open transaction", func() (bool, bool) {
		if len(done) > 0 {
			return false, true
		}
		var waiting bool
		if err := watch.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2))`, holder, writer).Scan(&waiting); err != nil {
			t.Fatalf("read whether %s queued behind the open transaction: %v", what, err)
		}
		return waiting, waiting
	})
	return queued, done
}

// backendOf is the process id of the backend q sends its next statement on.
func backendOf(t *testing.T, ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) int32 {
	t.Helper()
	var pid int32
	if err := q.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatalf("read the backend's process id: %v", err)
	}
	return pid
}

// The migration that turns deduplication off on claims_live and claims_issue builds, drops and
// rebuilds nothing, and blocks no claim write. On a database that records every embedded migration
// below it, its two statements run in a transaction left open, as Store.apply holds them until its
// commit. While they stand, the store's insert of a claim and its move of another claim from ready
// to working, on a connection of the store's own, commit, and that connection's backend never
// queues behind the migration's (pg_blocking_pids). Once the migration commits, claims and each of
// its indexes keep their relfilenode, and both indexes read deduplicate_items=off. The same insert
// beside an open plain create index of claims, the lock a migration that built an index would hold,
// queues behind it, so the test can fail.
func TestTheDeduplicationMigrationRewritesNothingAndBlocksNoClaimWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == claimsWithoutDeduplicationVersion
	})
	if at < 0 {
		t.Fatalf("no embedded migration has the version %d", claimsWithoutDeduplicationVersion)
	}
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, migration := range all[:at] {
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	writer := meteredStore(t, dsn, nil)
	writerBackend := backendOf(t, ctx, writer.pool)
	ready := tmuxClaim("legion-legion-legion-209-implementer")
	ready.State = supervise.StateReady
	if err := writer.PutClaim(ctx, ready); err != nil {
		t.Fatalf("put the ready claim: %v", err)
	}
	before := readClaimStorage(t, ctx, st.pool)

	watch, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watch.Close)
	migrating, err := watch.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = migrating.Rollback(context.Background()) })
	if _, err := migrating.Exec(ctx, all[at].SQL); err != nil {
		t.Fatalf("run %s: %v", all[at].Name, err)
	}
	migration := backendOf(t, ctx, migrating)
	inserted := tmuxClaim("legion-legion-legion-209-tester")
	inserted.Role = claim.RoleTester
	working := ready
	working.State = supervise.StateWorking
	for _, write := range []struct {
		what  string
		claim supervise.Claim
	}{
		{"the insert of a claim", inserted},
		{"the move of a claim from ready to working", working},
	} {
		queued, done := queuedBehind(t, ctx, watch, migration, writerBackend, write.what, func() error { return writer.PutClaim(ctx, write.claim) })
		if queued {
			_ = migrating.Rollback(ctx)
			testwait.Receive(t, write.what, done)
			t.Fatalf("%s queued behind the open transaction of %s, want it to commit while the migration stands", write.what, all[at].Name)
		}
		if err := testwait.Receive(t, write.what, done); err != nil {
			t.Fatalf("%s beside the open transaction of %s: %v", write.what, all[at].Name, err)
		}
	}
	var insertedState, movedState string
	if err := st.pool.QueryRow(ctx, `select (select state from claims where token = $1), (select state from claims where token = $2)`,
		string(inserted.Token), string(ready.Token)).Scan(&insertedState, &movedState); err != nil {
		t.Fatalf("read the written claims: %v", err)
	}
	if insertedState != string(inserted.State) || movedState != string(supervise.StateWorking) {
		t.Errorf("beside the migration's open transaction the inserted claim reads %q and the moved one %q, want %q and %q committed",
			insertedState, movedState, inserted.State, supervise.StateWorking)
	}
	if err := migrating.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", all[at].Name, err)
	}
	for _, change := range before.changesTo(readClaimStorage(t, ctx, st.pool)) {
		t.Errorf("%s %s", all[at].Name, change)
	}
	var options []string
	if err := st.pool.QueryRow(ctx, `select array_agg(relname || ' ' || coalesce(array_to_string(reloptions, ','), '') order by relname)
		from pg_class where relname in ('claims_issue', 'claims_live')`).Scan(&options); err != nil {
		t.Fatal(err)
	}
	if want := []string{"claims_issue deduplicate_items=off", "claims_live deduplicate_items=off"}; !slices.Equal(options, want) {
		t.Errorf("after %s the indexes read %q, want %q", all[at].Name, options, want)
	}

	building, err := watch.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = building.Rollback(context.Background()) })
	if _, err := building.Exec(ctx, "create index claims_planted on claims (tree)"); err != nil {
		t.Fatal(err)
	}
	another := tmuxClaim("legion-legion-legion-209-reviewer")
	another.Role = claim.RoleReviewer
	queued, done := queuedBehind(t, ctx, watch, backendOf(t, ctx, building), writerBackend, "an insert beside an open create index",
		func() error { return writer.PutClaim(ctx, another) })
	_ = building.Rollback(ctx)
	if err := testwait.Receive(t, "an insert beside an open create index", done); err != nil {
		t.Fatalf("the insert of a claim after the create index rolled back: %v", err)
	}
	if !queued {
		t.Error("the insert of a claim beside an open create index of claims never queued behind it, so the test cannot see a write the migration blocks")
	}
}
