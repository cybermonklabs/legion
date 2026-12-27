package pg

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func beginOn(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func connOn(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func beginOnConn(t *testing.T, conn *pgx.Conn) pgx.Tx {
	t.Helper()
	tx, err := conn.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func daemonHold(t *testing.T, conn *pgx.Conn, project string) bool {
	t.Helper()
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, took, _, err := TryLockDaemon(ctx, tx, project)
	if err != nil {
		t.Fatalf("try the hold of %s the way a daemon does: %v", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return took
}

// TryLeaderKey takes the key an epoch take holds exclusively and a gated write holds shared: it
// answers false while either holds the project's key, true for another project's free key, and
// once it took a key a gated write of that project waits for its transaction.
func TestTryLeaderKeyTakesTheKeyOfTheEpochTakeAndTheGatedWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	observer := observerOf(t, testdb.Database(t, "legion_pg_fence_try"))
	taker, writer, prober := beginOn(t, observer), beginOn(t, observer), beginOn(t, observer)
	if err := TakeLock(ctx, taker, KeyLeader, "FENCETAKEN"); err != nil {
		t.Fatalf("take the leader key the way an epoch take does: %v", err)
	}
	if _, err := writer.Exec(ctx, takeLeaderShared, "FENCEWRITTEN"); err != nil {
		t.Fatalf("take the leader key the way a gated write does: %v", err)
	}

	for _, row := range []struct {
		project string
		want    bool
	}{{"FENCETAKEN", false}, {"FENCEWRITTEN", false}, {"FENCEFREE", true}} {
		took, err := TryLeaderKey(ctx, prober, row.project)
		if err != nil || took != row.want {
			t.Errorf("TryLeaderKey of %s = %t, %v; want %t", row.project, took, err, row.want)
		}
	}
	if _, err := writer.Exec(ctx, "set local lock_timeout = '100ms'"); err != nil {
		t.Fatal(err)
	}
	var waited *pgconn.PgError
	if _, err := writer.Exec(ctx, takeLeaderShared, "FENCEFREE"); !errors.As(err, &waited) || waited.Code != "55P03" {
		t.Errorf("a gated write of the key TryLeaderKey took = %v, want it to wait until its lock timeout (55P03)", err)
	}
}

// AdmitLeaderWrites gives a transaction both facts the leader_admission trigger reads: a write of
// leader after it is admitted, while a transaction that holds only the migration lock, or only the
// admission contract, is refused.
func TestAdmitLeaderWritesIsWhatTheLeaderAdmissionTriggerAsksOfAWrite(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	dsn := testdb.Database(t, "legion_pg_fence_admit")
	pool, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Migrate(ctx, all); err != nil {
		t.Fatalf("migrate the database that holds the leader_admission trigger: %v", err)
	}
	observer := observerOf(t, dsn)
	const write = `insert into leader (project, epoch) values ('FENCEADMIT', 1)
		on conflict (project) do update set epoch = leader.epoch + 1, boot = null`

	for _, row := range []struct {
		name    string
		prepare []string
	}{
		{name: "the migration lock alone", prepare: []string{takeMigrate}},
		{name: "the admission contract alone", prepare: []string{"select set_config('legion.leader_admission', '" + LeaderAdmissionContract + "', true)"}},
	} {
		tx := beginOn(t, observer)
		for _, statement := range row.prepare {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
		}
		var refused *pgconn.PgError
		if _, err := tx.Exec(ctx, write); !errors.As(err, &refused) || refused.Code != "LGA01" {
			t.Errorf("control: a write of leader with %s = %v, want leader_admission's refusal (LGA01)", row.name, err)
		}
	}
	admitted := beginOn(t, observer)
	if err := AdmitLeaderWrites(ctx, admitted); err != nil {
		t.Fatalf("AdmitLeaderWrites: %v", err)
	}
	for range 2 {
		if _, err := admitted.Exec(ctx, write); err != nil {
			t.Fatalf("a write of leader after AdmitLeaderWrites: %v", err)
		}
	}
	if err := admitted.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var epoch int64
	if err := observer.QueryRow(ctx, "select epoch from leader where project = 'FENCEADMIT'").Scan(&epoch); err != nil || epoch != 2 {
		t.Errorf("the admitted insert and update left epoch %d, %v; want 2", epoch, err)
	}
}

// TryDaemonKey takes the key a serving daemon holds on its session: it answers false while a
// daemon of the project holds it, true for another project's free key, and while its transaction
// holds that key a daemon of the project cannot take its hold, which it takes once the transaction
// ends.
func TestTryDaemonKeyTakesTheKeyAServingDaemonHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testdb.PlainDatabase(t, "legion_pg_fence_daemon")
	daemon, prober, other := connOn(t, dsn), connOn(t, dsn), connOn(t, dsn)
	if !daemonHold(t, daemon, "DAEMONHELD") {
		t.Fatal("the daemon of DAEMONHELD could not take its hold on a database no one else uses")
	}
	tx := beginOnConn(t, prober)

	for _, row := range []struct {
		project string
		want    bool
	}{{"DAEMONHELD", false}, {"DAEMONFREE", true}} {
		took, err := TryDaemonKey(ctx, tx, row.project)
		if err != nil || took != row.want {
			t.Errorf("TryDaemonKey of %s = %t, %v; want %t", row.project, took, err, row.want)
		}
	}
	if daemonHold(t, other, "DAEMONFREE") {
		t.Error("a daemon of DAEMONFREE took its hold while TryDaemonKey's transaction holds the key, want it refused")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !daemonHold(t, other, "DAEMONFREE") {
		t.Error("a daemon of DAEMONFREE could not take its hold after TryDaemonKey's transaction ended, want it taken")
	}
}

// ProjectKeysHeld names the keys of a project that another session holds: a daemon's hold, a gated
// write's shared leader key and an epoch take's exclusive one. The reading session's own keys, and
// a project whose keys no session holds, read as held by no one.
func TestProjectKeysHeldReadsTheKeysAnotherSessionHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testdb.PlainDatabase(t, "legion_pg_fence_held")
	daemon, writer, prober := connOn(t, dsn), connOn(t, dsn), connOn(t, dsn)
	if !daemonHold(t, daemon, "KEYSHOLD") {
		t.Fatal("the daemon of KEYSHOLD could not take its hold on a database no one else uses")
	}
	written := beginOnConn(t, writer)
	if _, err := written.Exec(ctx, takeLeaderShared, "KEYSWRITE"); err != nil {
		t.Fatalf("take the leader key the way a gated write does: %v", err)
	}
	if err := TakeLock(ctx, written, KeyLeader, "KEYSTAKE"); err != nil {
		t.Fatalf("take the leader key the way an epoch take does: %v", err)
	}
	reader := beginOnConn(t, prober)
	for _, try := range []func(context.Context, Querier, string) (bool, error){TryDaemonKey, TryLeaderKey} {
		if took, err := try(ctx, reader, "KEYSOWN"); err != nil || !took {
			t.Fatalf("take a key of KEYSOWN on the reading session: %t, %v", took, err)
		}
	}

	for _, row := range []struct {
		project      string
		hold, writer bool
	}{
		{"KEYSHOLD", true, false},
		{"KEYSWRITE", false, true},
		{"KEYSTAKE", false, true},
		{"KEYSOWN", false, false},
		{"KEYSFREE", false, false},
	} {
		hold, writer, err := ProjectKeysHeld(ctx, reader, row.project)
		if err != nil || hold != row.hold || writer != row.writer {
			t.Errorf("ProjectKeysHeld of %s = hold %t, writer %t, %v; want hold %t, writer %t", row.project, hold, writer, err, row.hold, row.writer)
		}
	}
}

// ProjectKeysOf computes the rows pg_locks shows for a project's keys: the daemon hold's 64-bit key
// split across classid and objid, and the leader key's namespace and object. Another project's
// keys differ from both.
func TestProjectKeysOfAreTheKeysPgLocksShowsForAProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testdb.PlainDatabase(t, "legion_pg_fence_keys")
	daemon, writer, observer := connOn(t, dsn), connOn(t, dsn), connOn(t, dsn)
	if !daemonHold(t, daemon, "KEYSOF") {
		t.Fatal("the daemon of KEYSOF could not take its hold on a database no one else uses")
	}
	if err := TakeLock(ctx, beginOnConn(t, writer), KeyLeader, "KEYSOF"); err != nil {
		t.Fatalf("take the leader key of KEYSOF: %v", err)
	}
	const shown = `select classid::bigint, objid::bigint from pg_locks
		where pid = $1 and locktype = 'advisory' and granted and objsubid = $2`
	var holdClass, holdObject, writerClass, writerObject int64
	if err := observer.QueryRow(ctx, shown, daemon.PgConn().PID(), 1).Scan(&holdClass, &holdObject); err != nil {
		t.Fatalf("read the daemon's hold from pg_locks: %v", err)
	}
	if err := observer.QueryRow(ctx, shown, writer.PgConn().PID(), 2).Scan(&writerClass, &writerObject); err != nil {
		t.Fatalf("read the leader key from pg_locks: %v", err)
	}
	want := ProjectKeys{Hold: int64(uint64(holdClass)<<32 | uint64(holdObject)), WriterClass: writerClass, Writer: writerObject}

	got, err := ProjectKeysOf(ctx, observer, "KEYSOF")
	if err != nil || got != want {
		t.Errorf("ProjectKeysOf of KEYSOF = %+v, %v; want the rows pg_locks shows, %+v", got, err, want)
	}
	other, err := ProjectKeysOf(ctx, observer, "KEYSOTHER")
	if err != nil || other.Hold == want.Hold || other.Writer == want.Writer {
		t.Errorf("control: ProjectKeysOf of KEYSOTHER = %+v, %v; want keys other than KEYSOF's %+v", other, err, want)
	}
}

func leaderRows(t *testing.T, q Querier) []string {
	t.Helper()
	var rows []string
	if err := q.QueryRow(context.Background(), `select coalesce(array_agg(project || ' ' || epoch || ' ' || coalesce(boot, 0)
		order by project collate "C"), '{}') from leader`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// FenceEpochsTx moves each project's epoch one on and clears its boot, but not the epoch of a
// project it is told to leave, and returns each move. It admits its own writes: the same update
// with no admission is refused by the leader_admission trigger.
func TestFenceEpochsTxMovesEveryEpochButTheOnesItLeaves(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	dsn := testdb.Database(t, "legion_pg_fence_epochs")
	pool, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Migrate(ctx, all); err != nil {
		t.Fatalf("migrate the database that holds the leader_admission trigger: %v", err)
	}
	observer := observerOf(t, dsn)
	seed := beginOn(t, observer)
	if err := AdmitLeaderWrites(ctx, seed); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Exec(ctx, `insert into leader (project, epoch, boot) values ('FENCEA', 2, 7), ('FENCEB', 5, 3), ('FENCEC', 1, null)`); err != nil {
		t.Fatal(err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	unadmitted := beginOn(t, observer)
	_, err = unadmitted.Exec(ctx, `update leader set `+epochMove)
	if rollback := unadmitted.Rollback(ctx); rollback != nil {
		t.Fatal(rollback)
	}
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "LGA01" {
		t.Fatalf("control: the epoch move with no admission = %v, want leader_admission's refusal (LGA01)", err)
	}
	tx := beginOn(t, observer)

	for _, step := range []struct {
		name   string
		except []string
		fenced []Epoch
		rows   []string
	}{
		{"every project but FENCEB", []string{"FENCEB"},
			[]Epoch{{"FENCEA", 3, 2}, {"FENCEC", 2, 1}}, []string{"FENCEA 3 0", "FENCEB 5 3", "FENCEC 2 0"}},
		{"every project", nil,
			[]Epoch{{"FENCEA", 4, 3}, {"FENCEB", 6, 5}, {"FENCEC", 3, 2}}, []string{"FENCEA 4 0", "FENCEB 6 0", "FENCEC 3 0"}},
	} {
		fenced, err := FenceEpochsTx(ctx, tx, step.except...)
		if err != nil || !slices.Equal(fenced, step.fenced) {
			t.Fatalf("FenceEpochsTx of %s = %v, %v; want %v", step.name, fenced, err, step.fenced)
		}
		if got := leaderRows(t, tx); !slices.Equal(got, step.rows) {
			t.Errorf("after the fence of %s leader reads %v, want %v", step.name, got, step.rows)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fences: %v", err)
	}
	if got, want := leaderRows(t, observer), []string{"FENCEA 4 0", "FENCEB 6 0", "FENCEC 3 0"}; !slices.Equal(got, want) {
		t.Errorf("after the fences committed leader reads %v, want %v", got, want)
	}
}

// ReadEpoch reads a project's stored epoch, not its boot, and 0 for a project with no leader row.
func TestReadEpochReadsTheStoredEpochOfAProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	observer := observerOf(t, leaderDatabase(t, "legion_pg_read_epoch"))
	if _, err := observer.Exec(ctx, `insert into leader (project, epoch, boot) values ('READEPOCH', 4, 9)`); err != nil {
		t.Fatal(err)
	}

	for _, row := range []struct {
		project string
		want    int64
	}{{"READEPOCH", 4}, {"READNONE", 0}} {
		if got, err := ReadEpoch(ctx, observer, row.project); err != nil || got != row.want {
			t.Errorf("ReadEpoch of %s = %d, %v; want %d", row.project, got, err, row.want)
		}
	}
}
