package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
// b6a63ec1, one a line, written with
//
//	git ls-tree --name-only b6a63ec1 -- packages/daemon/internal/store/migrations/ | sed 's|.*/||' | grep '\.up\.sql$'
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
// for it, or by a merge of main that brings such a migration. The base is b6a63ec1 because main's
// migration 20261211045931_issues_lingering_roots builds claims_issue_lifecycle and says why claim
// writes can wait for it: they wait within the migration step's own bound, and an operator may
// build the index beforehand with create index concurrently, which the migration then skips.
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
// but it, its two statements run in a transaction left open, as pg.Pool.Migrate holds them until its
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
	for _, migration := range all {
		if migration.Version == claimsWithoutDeduplicationVersion {
			continue
		}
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

// claimIndexClone is a store on a clone of the migrated template of its own, and the clone's URL,
// with claims_architect dropped, so that a call of BuildClaimIndexes on it builds the index.
func claimIndexClone(t *testing.T) (string, *Store) {
	t.Helper()
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_claim_index")
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.pool.Exec(ctx, "drop index claims_architect"); err != nil {
		t.Fatalf("drop claims_architect: %v", err)
	}
	return dsn, st
}

// holdingSession is a connection of its own to dsn, as pgxpool parses it, named name, outside every
// pool and without the idle bound Open gives a store's connections, so a transaction the test
// holds open on it stays open for as long as a build waits for it.
func holdingSession(t *testing.T, dsn, name string) *pgx.Conn {
	t.Helper()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return sessionOn(t, config.ConnConfig, name)
}

// claimsArchitect is claims_architect as the catalog holds it: its oid and relfilenode, whether it
// is valid (indisvalid, indisready and indislive) and its definition (pg_get_indexdef). found is
// false where claims has no index of that name.
type claimsArchitect struct {
	found      bool
	oid, file  int64
	valid      bool
	definition string
}

// readClaimsArchitect reads claims_architect in st's database.
func readClaimsArchitect(t *testing.T, ctx context.Context, st *Store) claimsArchitect {
	t.Helper()
	index := claimsArchitect{found: true}
	err := st.pool.QueryRow(ctx, `select c.oid::bigint, c.relfilenode::bigint, i.indisvalid and i.indisready and i.indislive, pg_get_indexdef(c.oid)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where i.indrelid = to_regclass('claims') and c.relname = 'claims_architect'`).Scan(&index.oid, &index.file, &index.valid, &index.definition)
	if errors.Is(err, pgx.ErrNoRows) {
		return claimsArchitect{}
	}
	if err != nil {
		t.Fatalf("read claims_architect: %v", err)
	}
	return index
}

// requireClaimsArchitectBuilt fails t unless claims holds claims_architect, valid and of its
// planned definition (plannedClaimIndexes), and answers it.
func requireClaimsArchitectBuilt(t *testing.T, ctx context.Context, st *Store) claimsArchitect {
	t.Helper()
	index := readClaimsArchitect(t, ctx, st)
	if want := plannedClaimIndexes["claims_architect"]; !index.found || !index.valid || index.definition != want {
		t.Fatalf("claims_architect reads %+v, want it valid, as %s", index, want)
	}
	return index
}

// buildWaitingIn waits until the build of an index of claims stands in phase
// (pg_stat_progress_create_index) and waits on the backend holder (pg_blocking_pids), and answers
// the build's backend. It requires claims_architect in pg_index, not valid, as a build that has not
// ended leaves it. A call of BuildClaimIndexes that answers on built first fails t with its answer.
func buildWaitingIn(t *testing.T, ctx context.Context, st *Store, built <-chan error, phase string, holder int32) int32 {
	t.Helper()
	builder := testwait.Until(t, "the build of claims_architect to wait in the phase "+phase, func() (int32, bool) {
		if len(built) > 0 {
			return 0, true
		}
		var pid int32
		err := st.pool.QueryRow(ctx, `select pid from pg_stat_progress_create_index
			where relid = to_regclass('claims') and phase = $1 and $2::int = any(pg_blocking_pids(pid))`, phase, holder).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the phase of the build of claims_architect: %v", err)
		}
		return pid, true
	})
	if builder == 0 {
		t.Fatalf("BuildClaimIndexes answered %v before its build waited in the phase %s behind session %d", <-built, phase, holder)
	}
	if index := readClaimsArchitect(t, ctx, st); !index.found || index.valid {
		t.Fatalf("while its build waits in the phase %s, claims_architect reads %+v, want it in pg_index and not valid", phase, index)
	}
	return builder
}

// A build of claims_architect lets claim writes commit in each phase it waits in. A session of the
// test's own keeps the build in each phase with an open transaction: an open write of a claim
// keeps it waiting for writers before it builds, a second one, begun while the first stands,
// waiting for writers before it validates, and a repeatable read snapshot taken before the second
// commits, waiting for old snapshots. In each phase the store's insert of a claim and its move of
// another claim from ready to working, on a connection of the store's own, commit, and that
// connection's backend never queues behind the build's (pg_blocking_pids); pg_index holds
// claims_architect, not valid. Once the last hold ends the call answers nil and the index is valid,
// of its planned definition.
func TestTheClaimIndexBuildLetsClaimWritesCommitWhileItWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, st := claimIndexClone(t)
	phases := []string{"waiting for writers before build", "waiting for writers before validation", "waiting for old snapshots"}
	claimOf := func(issue int, role claim.Role, state supervise.ClaimState) supervise.Claim {
		c := tmuxClaim(claim.Token(fmt.Sprintf("legion-legion-legion-%d-%s", issue, role)))
		c.Issue, c.Role, c.State = fmt.Sprintf("LEGION-%d", issue), role, state
		return c
	}
	// held[i] is the claim the open write of phase i updates, ready[i] the claim the store moves
	// to working in phase i, and inserted[i] the claim it inserts there.
	var held, ready, inserted []supervise.Claim
	for i := range phases {
		held = append(held, claimOf(300+i, claim.RoleImplementer, supervise.StateIdle))
		ready = append(ready, claimOf(400+i, claim.RoleImplementer, supervise.StateReady))
		inserted = append(inserted, claimOf(500+i, claim.RoleTester, supervise.StateIdle))
	}
	for _, c := range append(slices.Clone(held), ready...) {
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("put %s: %v", c.Token, err)
		}
	}
	writer := meteredStore(t, dsn, nil)
	writerBackend := backendOf(t, ctx, writer.pool)
	watch, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watch.Close)
	// hold opens the transaction that keeps the build in phase i, on a session of its own, and
	// answers it with its backend.
	hold := func(i int) (pgx.Tx, int32) {
		session := holdingSession(t, dsn, "legion test: holds the claim index build")
		options, statement, args := pgx.TxOptions{}, "update claims set generation = generation + 1 where token = $1", []any{string(held[i].Token)}
		if phases[i] == "waiting for old snapshots" {
			options.IsoLevel, statement, args = pgx.RepeatableRead, "select count(*) from schema_version", nil
		}
		tx, err := session.BeginTx(ctx, options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("hold the build in the phase %s: %v", phases[i], err)
		}
		return tx, backendOf(t, ctx, tx)
	}

	holding, holder := hold(0)
	built := make(chan error, 1)
	go func() { built <- st.BuildClaimIndexes(ctx) }()
	for i, phase := range phases {
		builder := buildWaitingIn(t, ctx, st, built, phase, holder)
		moved := ready[i]
		moved.State = supervise.StateWorking
		for _, write := range []struct {
			what  string
			claim supervise.Claim
		}{
			{"the insert of a claim while the build waits in the phase " + phase, inserted[i]},
			{"the move of a claim from ready to working while the build waits in the phase " + phase, moved},
		} {
			queued, done := queuedBehind(t, ctx, watch, builder, writerBackend, write.what, func() error { return writer.PutClaim(ctx, write.claim) })
			if queued {
				_ = holding.Rollback(ctx)
				testwait.Receive(t, write.what, done)
				t.Fatalf("%s queued behind the build, want it to commit", write.what)
			}
			if err := testwait.Receive(t, write.what, done); err != nil {
				t.Fatalf("%s: %v", write.what, err)
			}
		}
		if i+1 < len(phases) {
			next, nextHolder := hold(i + 1)
			if err := holding.Commit(ctx); err != nil {
				t.Fatalf("end the hold of the phase %s: %v", phase, err)
			}
			holding, holder = next, nextHolder
		}
	}
	if err := holding.Rollback(ctx); err != nil {
		t.Fatalf("end the snapshot: %v", err)
	}
	if err := testwait.Receive(t, "the build of claims_architect once no hold stands", built); err != nil {
		t.Fatalf("BuildClaimIndexes: %v", err)
	}
	requireClaimsArchitectBuilt(t, ctx, st)
	for i := range phases {
		var insertedState, movedState string
		if err := st.pool.QueryRow(ctx, `select (select state from claims where token = $1), (select state from claims where token = $2)`,
			string(inserted[i].Token), string(ready[i].Token)).Scan(&insertedState, &movedState); err != nil {
			t.Fatalf("read the claims written in the phase %s: %v", phases[i], err)
		}
		if insertedState != string(supervise.StateIdle) || movedState != string(supervise.StateWorking) {
			t.Errorf("the claims written in the phase %s read %q and %q, want %q and %q", phases[i], insertedState, movedState, supervise.StateIdle, supervise.StateWorking)
		}
	}
}

// A build that stops before it ends leaves claims_architect INVALID, and the next call drops that
// leftover and builds the index again, valid, without stopping claim writes. An open snapshot of
// the test's own keeps the build waiting for old snapshots, the wait that lasts longest in
// production, and the build is then stopped in each of three ways: pg_cancel_backend,
// pg_terminate_backend, which a lost connection is to the server, and the end of the call's
// context, which the daemon's stop gives, where pgx cancels the statement. Before the next call
// the stopped build's backend has left pg_stat_activity: pgconn sends the cancel of an ended
// context from a goroutine of its own, so the old backend can still hold the build's key when the
// call returns. The next call starts while an open write of a claim stands, so its drop of the
// leftover waits behind that write; while it waits, the store's insert of a claim and its move of
// another claim from ready to working commit on a connection of the store's own, whose backend
// never queues behind the rebuild's (pg_blocking_pids). A drop that is not concurrent takes a lock
// those writes queue behind, so the test can fail.
func TestBuildClaimIndexesDropsAnInvalidLeftoverAndBuildsItAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(ctx context.Context, st *Store, builder int32, cancel context.CancelFunc) error
	}{
		{"pg_cancel_backend", func(ctx context.Context, st *Store, builder int32, _ context.CancelFunc) error {
			_, err := st.pool.Exec(ctx, "select pg_cancel_backend($1)", builder)
			return err
		}},
		{"pg_terminate_backend", func(ctx context.Context, st *Store, builder int32, _ context.CancelFunc) error {
			_, err := st.pool.Exec(ctx, "select pg_terminate_backend($1)", builder)
			return err
		}},
		{"the end of the call's context", func(_ context.Context, _ *Store, _ int32, cancel context.CancelFunc) error {
			cancel()
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dsn, st := claimIndexClone(t)
			snapshot, err := holdingSession(t, dsn, "legion test: holds an old snapshot").BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = snapshot.Rollback(context.Background()) })
			if _, err := snapshot.Exec(ctx, "select count(*) from schema_version"); err != nil {
				t.Fatal(err)
			}
			call, cancel := context.WithCancel(ctx)
			defer cancel()
			built := make(chan error, 1)
			go func() { built <- st.BuildClaimIndexes(call) }()
			builder := buildWaitingIn(t, ctx, st, built, "waiting for old snapshots", backendOf(t, ctx, snapshot))
			if err := tc.stop(ctx, st, builder, cancel); err != nil {
				t.Fatalf("stop the build: %v", err)
			}
			if err := testwait.Receive(t, "BuildClaimIndexes once its build was stopped", built); err == nil {
				t.Fatal("BuildClaimIndexes answered nil for a build that was stopped")
			}
			testwait.Eventually(t, "the stopped build's backend to leave pg_stat_activity", func() bool {
				var alive bool
				if err := st.pool.QueryRow(ctx, "select exists (select 1 from pg_stat_activity where pid = $1)", builder).Scan(&alive); err != nil {
					t.Fatalf("read whether the stopped build's backend is alive: %v", err)
				}
				return !alive
			})
			leftover := readClaimsArchitect(t, ctx, st)
			if !leftover.found || leftover.valid {
				t.Fatalf("after the stop claims_architect reads %+v, want an INVALID leftover", leftover)
			}
			if err := snapshot.Rollback(ctx); err != nil {
				t.Fatal(err)
			}

			claimOf := func(issue int, role claim.Role, state supervise.ClaimState) supervise.Claim {
				c := tmuxClaim(claim.Token(fmt.Sprintf("legion-legion-legion-%d-%s", issue, role)))
				c.Issue, c.Role, c.State = fmt.Sprintf("LEGION-%d", issue), role, state
				return c
			}
			held, ready := claimOf(700, claim.RoleImplementer, supervise.StateIdle), claimOf(701, claim.RoleImplementer, supervise.StateReady)
			inserted := claimOf(702, claim.RoleTester, supervise.StateIdle)
			for _, c := range []supervise.Claim{held, ready} {
				if err := st.PutClaim(ctx, c); err != nil {
					t.Fatalf("put %s: %v", c.Token, err)
				}
			}
			holding, err := holdingSession(t, dsn, "legion test: holds a claim write open").BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holding.Rollback(context.Background()) })
			if _, err := holding.Exec(ctx, "update claims set generation = generation + 1 where token = $1", string(held.Token)); err != nil {
				t.Fatalf("hold a claim write open: %v", err)
			}
			holder := backendOf(t, ctx, holding)
			writer := meteredStore(t, dsn, nil)
			writerBackend := backendOf(t, ctx, writer.pool)
			watch, err := pgxpool.New(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(watch.Close)

			rebuilding := make(chan error, 1)
			go func() { rebuilding <- st.BuildClaimIndexes(ctx) }()
			rebuilder := testwait.Until(t, "the rebuild's drop of the leftover to wait behind the open claim write", func() (int32, bool) {
				if len(rebuilding) > 0 {
					return 0, true
				}
				// pg_stat_activity answers a statement from one snapshot of every backend's state and
				// query, taken when the statement first reads it, while pg_blocking_pids and the view's
				// wait_event read the backend live. The rebuild runs short read-only transactions, each
				// ended by commit, just before its drop, so the statement that finds it waiting can
				// show it in a statement it has since left (#10021's merge group, run 49996574183, read
				// "commit"). Its query is read in a statement of its own, while it still waits behind
				// the claim write: that statement's snapshot is taken after it was seen waiting there,
				// a wait it cannot leave while the write stands, so the snapshot shows the statement it
				// waits in.
				var pid int32
				err := watch.QueryRow(ctx, `select pid from pg_stat_activity
					where $1::int = any(pg_blocking_pids(pid)) and pid <> $2 order by pid limit 1`, holder, writerBackend).Scan(&pid)
				if errors.Is(err, pgx.ErrNoRows) {
					return 0, false
				}
				if err != nil {
					t.Fatalf("read what waits behind the open claim write: %v", err)
				}
				var query string
				err = watch.QueryRow(ctx, `select query from pg_stat_activity where pid = $1 and $2::int = any(pg_blocking_pids(pid))`, pid, holder).Scan(&query)
				if errors.Is(err, pgx.ErrNoRows) {
					return 0, false
				}
				if err != nil {
					t.Fatalf("read the statement backend %d waits in behind the open claim write: %v", pid, err)
				}
				if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(query)), "drop index") {
					t.Fatalf("the rebuild waits behind the open claim write in %q, want its drop of the leftover", query)
				}
				return pid, true
			})
			if rebuilder == 0 {
				t.Fatalf("BuildClaimIndexes answered %v before its drop of the leftover waited behind the open claim write", <-rebuilding)
			}
			moved := ready
			moved.State = supervise.StateWorking
			for _, write := range []struct {
				what  string
				claim supervise.Claim
			}{
				{"the insert of a claim while the rebuild drops the leftover", inserted},
				{"the move of a claim from ready to working while the rebuild drops the leftover", moved},
			} {
				queued, done := queuedBehind(t, ctx, watch, rebuilder, writerBackend, write.what, func() error { return writer.PutClaim(ctx, write.claim) })
				if queued {
					_ = holding.Rollback(ctx)
					testwait.Receive(t, write.what, done)
					t.Fatalf("%s queued behind the rebuild, want it to commit while the open claim write stands", write.what)
				}
				if err := testwait.Receive(t, write.what, done); err != nil {
					t.Fatalf("%s: %v", write.what, err)
				}
			}
			var insertedState, movedState string
			if err := st.pool.QueryRow(ctx, `select (select state from claims where token = $1), (select state from claims where token = $2)`,
				string(inserted.Token), string(ready.Token)).Scan(&insertedState, &movedState); err != nil {
				t.Fatalf("read the claims written beside the rebuild: %v", err)
			}
			if insertedState != string(supervise.StateIdle) || movedState != string(supervise.StateWorking) {
				t.Errorf("the claims written beside the rebuild read %q and %q, want %q and %q", insertedState, movedState, supervise.StateIdle, supervise.StateWorking)
			}
			if err := holding.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the rebuild once the open claim write ended", rebuilding); err != nil {
				t.Fatalf("BuildClaimIndexes over the leftover: %v", err)
			}
			if rebuilt := requireClaimsArchitectBuilt(t, ctx, st); rebuilt.oid == leftover.oid {
				t.Errorf("claims_architect kept the leftover's oid %d, want the leftover dropped and the index built again", leftover.oid)
			}
		})
	}
}

// claimIndexBuildLock is main's value of the build's key, which pg.KeyClaimIndexBuild holds: a
// foreign session takes it by value, as a build of another release does.
const claimIndexBuildLock int64 = 0x434C41494D494458

// While another session holds the build's key (claimIndexBuildLock), as a killed daemon's backend
// that still builds does, a call builds nothing and answers ErrClaimIndexBuildHeld at once; once
// that session lets the key go, the next call builds claims_architect.
func TestBuildClaimIndexesBuildsNothingWhileAnotherSessionHoldsItsKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, st := claimIndexClone(t)
	holder := holdingSession(t, dsn, "legion test: holds the claim index build's key")
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", claimIndexBuildLock); err != nil {
		t.Fatalf("take the build's key: %v", err)
	}
	if err := st.BuildClaimIndexes(ctx); !errors.Is(err, ErrClaimIndexBuildHeld) {
		t.Fatalf("BuildClaimIndexes while another session holds its key answered %v, want ErrClaimIndexBuildHeld", err)
	}
	if index := readClaimsArchitect(t, ctx, st); index.found {
		t.Fatalf("BuildClaimIndexes built claims_architect (%+v) while another session held its key", index)
	}
	if _, err := holder.Exec(ctx, "select pg_advisory_unlock($1)", claimIndexBuildLock); err != nil {
		t.Fatalf("let the build's key go: %v", err)
	}
	if err := st.BuildClaimIndexes(ctx); err != nil {
		t.Fatalf("BuildClaimIndexes once the key was let go: %v", err)
	}
	requireClaimsArchitectBuilt(t, ctx, st)
}

// A call keeps a valid claims_architect of its definition, the one an operator built by hand
// included: the index keeps its oid and relfilenode. A relation of its name that is no such index
// fails the call with ErrClaimIndexNameTaken, naming the relation and what differs, and the call
// builds, drops and rebuilds nothing: a table of the name, an index of the name on another table,
// and a valid index of claims of the name whose key, predicate, options or access method differ.
func TestBuildClaimIndexesKeepsAValidIndexAndRefusesAnotherRelationOfItsName(t *testing.T) {
	t.Parallel()
	t.Run("a valid claims_architect", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		_, st := claimIndexClone(t)
		if _, err := st.pool.Exec(ctx, `create index claims_architect on claims (tree) with (deduplicate_items = off) where role = 'architect' and not retired`); err != nil {
			t.Fatal(err)
		}
		before := requireClaimsArchitectBuilt(t, ctx, st)
		if err := st.BuildClaimIndexes(ctx); err != nil {
			t.Fatalf("BuildClaimIndexes over a valid claims_architect: %v", err)
		}
		if after := readClaimsArchitect(t, ctx, st); after != before {
			t.Errorf("claims_architect reads %+v after the call, want it as it was, %+v", after, before)
		}
	})
	for _, tc := range []struct {
		name, relation string
		// differs is what the error names of the relation.
		differs string
	}{
		{"a table of its name", "create table claims_architect (tree text)", "table"},
		{"an index of its name on another table", "create index claims_architect on issues (tree)", "issues"},
		{"an index of claims of another key", "create index claims_architect on claims (issue) with (deduplicate_items = off) where role = 'architect' and not retired", `"issue"`},
		{"an index of claims with no predicate", "create index claims_architect on claims (tree) with (deduplicate_items = off)", "predicate"},
		{"an index of claims that deduplicates", "create index claims_architect on claims (tree) where role = 'architect' and not retired", "options"},
		{"a hash index of claims", "create index claims_architect on claims using hash (tree) where role = 'architect' and not retired", `"hash"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			_, st := claimIndexClone(t)
			if _, err := st.pool.Exec(ctx, tc.relation); err != nil {
				t.Fatal(err)
			}
			// relation is each relation named claims_architect, by its kind, oid and relfilenode.
			relation := func() string {
				rows, err := st.pool.Query(ctx, `select format('%s %s %s', relkind, oid, relfilenode) from pg_class where relname = 'claims_architect'`)
				if err != nil {
					t.Fatal(err)
				}
				relations, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return strings.Join(relations, ", ")
			}
			before := relation()
			err := st.BuildClaimIndexes(ctx)
			if !errors.Is(err, ErrClaimIndexNameTaken) || !strings.Contains(err.Error(), "claims_architect") || !strings.Contains(err.Error(), tc.differs) {
				t.Errorf("BuildClaimIndexes beside %s answered %v, want ErrClaimIndexNameTaken naming claims_architect and %s", tc.relation, err, tc.differs)
			}
			if after := relation(); after != before {
				t.Errorf("the relations named claims_architect read %q after the call, want %q as before it", after, before)
			}
		})
	}
}

// A build that ends in an error closes the connection it dialled, whichever error: the key that
// another session holds (ErrClaimIndexBuildHeld), and a relation of the index's name
// (ErrClaimIndexNameTaken). Once BuildClaimIndexes answers, class hold counts no connection, and
// within letGoBound, well before the idle bound its session carries from the pool's configuration,
// the server holds no backend on the database that was not there before the call.
//
// Control: close the build's connection only where BuildClaimIndexes answers nil: hold counts one
// connection and the build's backend stays, and both rows fail. (Dropping the close outright fails
// earlier, at the template's own build, which every clone waits on.)
func TestAClaimIndexBuildThatFailsClosesItsConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dsn string, st *Store)
		want  error
	}{
		{"the key is held", func(t *testing.T, dsn string, _ *Store) {
			holder := holdingSession(t, dsn, "legion test: holds the claim index build's key")
			if _, err := holder.Exec(context.Background(), "select pg_advisory_lock($1)", claimIndexBuildLock); err != nil {
				t.Fatalf("take the build's key: %v", err)
			}
		}, ErrClaimIndexBuildHeld},
		{"a table holds the index's name", func(t *testing.T, _ string, st *Store) {
			if _, err := st.pool.Exec(context.Background(), "create table claims_architect (tree text)"); err != nil {
				t.Fatal(err)
			}
		}, ErrClaimIndexNameTaken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dsn, st := claimIndexClone(t)
			tc.setup(t, dsn, st)
			observer := holdingSession(t, dsn, "legion test: counts the database's backends")
			backends := func() []int32 {
				rows, err := observer.Query(ctx, `select pid from pg_stat_activity
					where datname = current_database() and backend_type = 'client backend' order by pid`)
				if err != nil {
					t.Fatalf("list the database's backends: %v", err)
				}
				pids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
				if err != nil {
					t.Fatalf("list the database's backends: %v", err)
				}
				return pids
			}
			before := backends()
			if err := st.BuildClaimIndexes(ctx); !errors.Is(err, tc.want) {
				t.Fatalf("BuildClaimIndexes answered %v, want %v", err, tc.want)
			}
			if inUse := st.PG().ClassCounts()[pg.ClassHold].InUse; inUse != 0 {
				t.Errorf("class hold counts %d connections after the failed build, want none", inUse)
			}
			envoytestwait.WithinPolling(t, letGoBound, envoytestwait.Poll, "the failed build's backend to end", func() bool {
				return slices.Equal(backends(), before)
			})
		})
	}
}
