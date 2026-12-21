package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// graphTuplesCurrentInVersion is the version of graph_tuples_current_in's marked build, an index no
// later migration of the embedded set drops.
const graphTuplesCurrentInVersion = 20261220000107

// owedByALeftoverLine is the line the migration runner logs where, under the index build budget, it
// records a small marked build as owed because an INVALID index of its name stands on its table.
const owedByALeftoverLine = "dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it"

// An operator's command migrates under the index build budget (openMigratedWithoutBlockSchema): on
// a database migrated through the migration before graph_tuples_current_in's marked build, on which
// an INVALID index of that name stands, as a build cancelled in mid-build leaves one, and no
// transaction is open, envoy-dispatch backfill-block-ids, which opens through openMigrated and
// writes nothing there, exits 0 with that build's version and every later one recorded, the
// leftover still standing and not valid, and the leftover's own line in its output. The command
// runs as a child process of the built binary, which keeps the block schema it installs for its
// whole process out of this one. The control is the command's open without the budget, which drops
// the leftover and builds the index in the step, so the index is valid.
func TestAnOperatorCommandMigratesWithTheIndexBuildBudget(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	migrations := loadStoreMigrations(t)
	at := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == graphTuplesCurrentInVersion })
	if at < 1 {
		t.Fatalf("the store's migrations hold %d at %d, want it after at least one other", graphTuplesCurrentInVersion, at)
	}
	before := migrations[at-1].Version
	database := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d, the migration before %d", before, graphTuplesCurrentInVersion), func(databaseURL string) error {
		ctx := context.Background()
		opened, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer opened.Pool.Close()
		return opened.MigrateThrough(ctx, before)
	})
	databaseURL := databaseURLOf(t, database)
	pending, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		t.Fatalf("read the versions the database has still to apply: %v", err)
	}
	if want := migrations[at].Name; len(pending.Pending) != len(migrations)-at || pending.Pending[0] != want {
		t.Fatalf("the database has %v still to apply, want %s and every migration after it", pending.Pending, want)
	}
	leftover := leaveAnInvalidIndex(t, database, "graph_tuples_current_in", "create index concurrently graph_tuples_current_in on graph_tuples (to_kind, to_id)")

	code, out := runDispatchCommand(t, cmdtest.Build(t, "envoy-dispatch"), databaseURL, "backfill-block-ids")
	t.Logf("backfill-block-ids:\n%s", out)
	if code != 0 {
		t.Fatalf("backfill-block-ids exited %d, want 0", code)
	}
	check, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		t.Fatalf("read the versions the database has still to apply after the command: %v", err)
	}
	if len(check.Pending) != 0 {
		t.Errorf("after backfill-block-ids the database has %v still to apply, want %d and every later version recorded", check.Pending, graphTuplesCurrentInVersion)
	}
	var oid uint32
	var valid bool
	if err := database.Pool.QueryRow(ctx, `select i.indexrelid, i.indisvalid from pg_index i
		where i.indexrelid = to_regclass('public.graph_tuples_current_in') and i.indrelid = 'public.graph_tuples'::regclass`).Scan(&oid, &valid); err != nil {
		t.Fatalf("read graph_tuples_current_in on graph_tuples from pg_index: %v", err)
	}
	if oid != leftover || valid {
		t.Errorf("graph_tuples_current_in is oid %d, valid %t; want the INVALID leftover %d still standing, the build owed", oid, valid, leftover)
	}
	var lines []string
	for line := range strings.Lines(out) {
		if strings.Contains(line, `msg="`+owedByALeftoverLine+`"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], " index=public.graph_tuples_current_in ") || !strings.Contains(lines[0], " table=public.graph_tuples") {
		t.Errorf("backfill-block-ids logged %q; want one line %q of index public.graph_tuples_current_in on public.graph_tuples", lines, owedByALeftoverLine)
	}
}

// leaveAnInvalidIndex leaves an INVALID index named name on database, as a concurrent build
// cancelled in mid-build leaves one, and answers its oid: build, a create index concurrently of
// that name, waits for the snapshot of a repeatable read transaction this helper holds, and once
// pg_index lists the index the helper cancels the build and ends that transaction. It closes both
// of its sessions before it returns, so it leaves no transaction open on database.
func leaveAnInvalidIndex(t *testing.T, database *store.Store, name, build string) uint32 {
	t.Helper()
	ctx := testwait.Context(t)
	config := database.Pool.Config().ConnConfig
	holder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the snapshot's holder: %v", err)
	}
	defer holder.Close(context.Background())
	builder, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect the build of %s: %v", name, err)
	}
	defer builder.Close(context.Background())
	snapshot, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin the snapshot's transaction: %v", err)
	}
	if _, err := snapshot.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("take the snapshot: %v", err)
	}
	built := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, err := builder.Exec(context.Background(), build)
		built <- err
	}()
	// The snapshot's end is the end of the build's wait, so the build returns before builder closes
	// on every path, a failed wait included.
	defer func() {
		_ = snapshot.Rollback(context.Background())
		<-returned
	}()
	oid := testwait.Until(t, "an INVALID "+name+" while its build waits for the held snapshot", func() (uint32, bool) {
		var oid uint32
		var valid bool
		err := database.Pool.QueryRow(ctx, `select i.indexrelid, i.indisvalid from pg_index i
			join pg_class c on c.oid = i.indexrelid where c.relname = $1`, name).Scan(&oid, &valid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read %s from pg_index: %v", name, err)
		}
		return oid, !valid
	})
	if _, err := database.Pool.Exec(ctx, "select pg_cancel_backend($1)", builder.PgConn().PID()); err != nil {
		t.Fatalf("cancel the build of %s: %v", name, err)
	}
	if err := testwait.Receive(t, "the cancelled build of "+name+" to return", built); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the cancelled build of %s returned %v, want SQLSTATE 57014", name, err)
	}
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatalf("end the snapshot's transaction: %v", err)
	}
	return oid
}

// runDispatchCommand runs one subcommand of a build against databaseURL, in a home of its own and
// with nothing of the caller's environment, and answers its exit code and its whole output.
func runDispatchCommand(t *testing.T, binary, databaseURL string, args ...string) (int, string) {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command(binary, args...)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + databaseURL,
		"DISPATCH_NATS_DISABLED=1",
	}
	sort.Strings(cmd.Env)
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run %s %s: %v\n%s", filepath.Base(binary), strings.Join(args, " "), err, out)
	}
	return code, strings.TrimRight(string(out), "\n")
}
