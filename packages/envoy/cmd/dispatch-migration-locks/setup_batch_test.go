package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSetupBatchesKeepExactBeforeSchemasAcrossVersionGaps(t *testing.T) {
	t.Parallel()
	ctx := judgingContext(t)
	ch := fixtureChange(t, files(
		"4_first.up.sql", "create table setup_order (step integer primary key, timeout text not null); insert into setup_order values (4, current_setting('lock_timeout')); set lock_timeout = '17ms';\n",
		"6_second.up.sql", "insert into setup_order values (6, current_setting('lock_timeout'));\n",
		"8_third.up.sql", "insert into setup_order values (8, current_setting('lock_timeout'));\n",
		"11_fourth.up.sql", "insert into setup_order values (11, current_setting('lock_timeout'));\n",
		"20_fifth.up.sql", "insert into setup_order values (20, current_setting('lock_timeout'));\n",
		"30_unneeded.up.sql", "select 1 / 0;\n",
	))
	var out bytes.Buffer
	c := testChecker(t, &out)
	c.share, c.shares = 1, 3
	base, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	if err != nil {
		t.Fatal(err)
	}
	targets, first, err := c.startingSchemas(ctx, base, ch, 4)
	if err != nil || first != "" || len(targets) != 2 {
		t.Fatalf("starting schemas: %d targets, first unrecorded %q, error %v\n%s", len(targets), first, err, out.String())
	}
	assertSetupSteps(t, c, c.scratchProgressDatabase(t), []int{4, 6, 8, 11})
	progress, err := c.server.connect(ctx, c.scratchProgressDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := pgmigrate.ReadRecorded(ctx, progress, versionTable)
	if err != nil {
		t.Fatal(err)
	}
	if err := progress.Close(context.WithoutCancel(ctx)); err != nil {
		t.Fatal(err)
	}
	check := pgmigrate.CheckRecorded(slices.Concat(ch.BaseMigrations, ch.Added), recorded)
	if !check.OK() || !slices.Equal(check.Pending, []string{"20_fifth.up.sql", "30_unneeded.up.sql"}) {
		t.Errorf("the progress schema did not stop before the last assigned migration: %+v", check)
	}
	for i, row := range []struct {
		name   string
		before []int
		after  []int
	}{
		{"6_second.up.sql", []int{4}, []int{4, 6}},
		{"20_fifth.up.sql", []int{4, 6, 8, 11}, []int{4, 6, 8, 11, 20}},
	} {
		target := targets[i]
		if target.Migration.Name != row.name {
			t.Fatalf("target %d is %s, want %s", i, target.Migration.Name, row.name)
		}
		t.Run(row.name, func(t *testing.T) {
			prefix := prefixChecker(t, c, target)
			assertSetupSteps(t, prefix, target.Template, row.before)
			database := prefix.server.nextName("prefix")
			if err := prefix.server.create(ctx, database, target.Template); err != nil {
				t.Fatal(err)
			}
			run, err := prefix.applyOnce(ctx, database, target.Set, "apply immutable prefix")
			if err != nil || run.Exit != 0 {
				t.Fatalf("apply %s's immutable prefix: %v %s", row.name, err, run.Error)
			}
			assertSetupSteps(t, prefix, database, row.after)
			assertSetupSteps(t, prefix, target.Template, row.before)
		})
	}
}

func TestSetupBatchesIsolateBaselinesAndRecordTheLastAssignedBaseline(t *testing.T) {
	t.Parallel()
	ctx := judgingContext(t)
	added := files(
		"4_first.up.sql", "create table setup_order (step integer primary key, timeout text not null); insert into setup_order values (4, current_setting('lock_timeout'));\n",
		"6_second.up.sql", "insert into setup_order values (6, current_setting('lock_timeout'));\n",
		"8_third.up.sql", "insert into setup_order values (8, current_setting('lock_timeout'));\n",
		"20_after.up.sql", "insert into setup_order values (20, current_setting('lock_timeout'));\n",
	)
	covered := files()
	for name, sql := range baseFiles {
		covered[name] = sql
	}
	for name, sql := range added {
		covered[name] = sql
	}
	covers := []string{"1_people.up.sql", "2_messages.up.sql", "4_first.up.sql", "6_second.up.sql", "8_third.up.sql", "9_things.up.sql", "10_widgets.up.sql"}
	added["15_baseline.up.sql"] = baselineOver(covered, "select 1 / 0;\n", covers...)
	covers = append(covers, "20_after.up.sql")
	added["40_last_baseline.up.sql"] = baselineOver(covered, "select 1 / 0;\n", covers...)
	ch := fixtureChange(t, added)
	var out bytes.Buffer
	c := testChecker(t, &out)
	c.share, c.shares = 1, 2
	base, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	if err != nil {
		t.Fatal(err)
	}
	targets, first, err := c.startingSchemas(ctx, base, ch, 5)
	if err != nil || first != "" || len(targets) != 3 {
		t.Fatalf("starting schemas: %d targets, first unrecorded %q, error %v\n%s", len(targets), first, err, out.String())
	}
	if targets[0].Migration.Name != "6_second.up.sql" || targets[1].Migration.Name != "15_baseline.up.sql" || targets[2].Migration.Name != "40_last_baseline.up.sql" {
		t.Fatalf("assigned migrations: %s, %s, %s", targets[0].Migration.Name, targets[1].Migration.Name, targets[2].Migration.Name)
	}
	prefix := prefixChecker(t, c, targets[0])
	assertSetupSteps(t, prefix, targets[0].Template, []int{4})
	database := prefix.server.nextName("baselineprefix")
	if err := prefix.server.create(ctx, database, targets[0].Template); err != nil {
		t.Fatal(err)
	}
	run, err := prefix.applyOnce(ctx, database, targets[0].Set, "ordinary prefix before baselines")
	if err != nil || run.Exit != 0 {
		t.Fatalf("apply the prefix before either baseline: %v %s", err, run.Error)
	}
	assertSetupSteps(t, prefix, database, []int{4, 6})
	conn, err := prefix.server.connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	var baselines int
	if err := conn.QueryRow(ctx, "select count(*) from "+versionTable+" where version in (15, 40)").Scan(&baselines); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(context.WithoutCancel(ctx)); err != nil {
		t.Fatal(err)
	}
	if baselines != 0 {
		t.Errorf("the ordinary prefix recorded %d future baselines, want none", baselines)
	}
	conn, err = c.server.connect(ctx, c.scratchProgressDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	rows, err := pgmigrate.ReadRecorded(ctx, conn, versionTable)
	if err != nil {
		t.Fatal(err)
	}
	check := pgmigrate.CheckRecorded(slices.Concat(ch.BaseMigrations, ch.Added), rows)
	if !check.OK() || len(check.Pending) != 0 || len(check.Backfills) != 0 {
		t.Fatalf("the last assigned baseline was not fully recorded: %+v", check)
	}
	assertSetupSteps(t, c, c.scratchProgressDatabase(t), []int{4, 6, 8, 20})
}

func TestSetupBatchFailureBetweenAssignedSnapshotsKeepsEarlierTargets(t *testing.T) {
	t.Parallel()
	const bad = "7_bad.up.sql"
	ch := fixtureChange(t, files(
		"4_first.up.sql", "create table setup_order (step integer primary key, timeout text not null); insert into setup_order values (4, current_setting('lock_timeout'));\n",
		"6_second.up.sql", "insert into setup_order values (6, current_setting('lock_timeout'));\n",
		bad, "insert into setup_order values (7, current_setting('lock_timeout')); insert into things (no_such_column) values (1);\n",
		"8_after.up.sql", "insert into setup_order values (8, current_setting('lock_timeout'));\n",
		"20_assigned_after.up.sql", "insert into setup_order values (20, current_setting('lock_timeout'));\n",
	))
	var out bytes.Buffer
	c := testChecker(t, &out)
	c.share, c.shares = 1, 3
	ctx := judgingContext(t)
	base, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	if err != nil {
		t.Fatal(err)
	}
	targets, first, err := c.startingSchemas(ctx, base, ch, 4)
	if err == nil || first != bad || len(targets) != 1 {
		t.Fatalf("failed batch: %d targets, first unrecorded %q, error %v; want one target and %s", len(targets), first, err, bad)
	}
	if !strings.Contains(err.Error(), "no_such_column") || !strings.Contains(err.Error(), "SQLSTATE 42703") {
		t.Errorf("the batch lost PostgreSQL's original error: %v", err)
	}
	assertSetupSteps(t, c, c.scratchProgressDatabase(t), []int{4, 6})
	prefix := prefixChecker(t, c, targets[0])
	assertSetupSteps(t, prefix, targets[0].Template, []int{4})
	database := prefix.server.nextName("earlier")
	if err := prefix.server.create(ctx, database, targets[0].Template); err != nil {
		t.Fatal(err)
	}
	run, err := prefix.applyOnce(ctx, database, targets[0].Set, "earlier target after batch failure")
	if err != nil || run.Exit != 0 {
		t.Fatalf("the earlier target could not apply: %v %s", err, run.Error)
	}
	assertSetupSteps(t, prefix, database, []int{4, 6})
}

func TestSetupBatchFailureKeepsEarlierVerdictsAndLaterWorkUnjudged(t *testing.T) {
	t.Parallel()
	const before, bad, later = "6_second.up.sql", "7_bad.up.sql", "20_assigned_after.up.sql"
	ch := fixtureChange(t, files(
		"4_first.up.sql", "create table setup_order (step integer primary key, timeout text not null); insert into setup_order values (4, current_setting('lock_timeout'));\n",
		before, "create table setup_second (id bigint);\n",
		bad, "insert into things (no_such_column) values (1);\n",
		"8_after.up.sql", "create table after_unassigned_failure (id bigint);\n",
		later, "create table assigned_after_failure (id bigint);\n",
	))
	var out bytes.Buffer
	c := testChecker(t, &out)
	c.share, c.shares = 1, 3
	passed, err := c.judgeChange(judgingContext(t), ch)
	if err != nil || passed {
		t.Fatalf("the failed setup passed %t, error %v; want false with the earlier target judged\n%s", passed, err, out.String())
	}
	output := out.String()
	if verdicts := linesWith(output, "verdict "+before+" "); len(verdicts) != 5 || slices.ContainsFunc(verdicts, func(line string) bool { return !strings.HasSuffix(line, ": pass") }) {
		t.Errorf("the earlier target did not retain all five passing verdicts: %q", verdicts)
	}
	if len(linesWith(output, "NOT JUDGED "+later+": "+bad)) != 1 || len(linesWith(output, "verdict "+later+" ")) != 0 {
		t.Errorf("the target after the failed batch was judged or omitted:\n%s", output)
	}
	if !strings.Contains(output, "starting-schema setup failed: ") || !strings.Contains(output, "no_such_column") || !strings.Contains(output, "SQLSTATE 42703") {
		t.Errorf("the failed setup lost the original child error:\n%s", output)
	}
}

func TestSetupBatchPreparationFailureKeepsTheOriginalError(t *testing.T) {
	t.Parallel()
	ctx := judgingContext(t)
	ch := fixtureChange(t, files(
		"4_first.up.sql", "create table setup_order (step integer primary key, timeout text not null); insert into setup_order values (4, current_setting('lock_timeout'));\n",
		"6_second.up.sql", "insert into setup_order values (6, current_setting('lock_timeout'));\n",
		"8_assigned.up.sql", "insert into setup_order values (8, current_setting('lock_timeout'));\n",
	))
	var out bytes.Buffer
	c := testChecker(t, &out)
	c.share, c.shares = 2, 3
	base, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	if err != nil {
		t.Fatal(err)
	}
	execOn(t, c, base, "update "+versionTable+" set checksum = repeat('f', 64) where version = 10")
	targets, first, err := c.startingSchemas(ctx, base, ch, 2)
	if err == nil || first != "" || len(targets) != 0 {
		t.Fatalf("preparation failure: %d targets, first unrecorded %q, error %v; want no target or inferred migration", len(targets), first, err)
	}
	if !strings.Contains(err.Error(), "migrations refused, none applied") || !strings.Contains(err.Error(), "version 10") {
		t.Errorf("the preparation failure lost the runner's refusal: %v", err)
	}
}

func TestSetupBatchCancellationMakesNoLaterSnapshot(t *testing.T) {
	t.Parallel()
	ctx := judgingContext(t)
	ch := fixtureChange(t, files(
		"4_first.up.sql", "create table setup_order (step integer primary key, timeout text not null); insert into setup_order values (4, current_setting('lock_timeout'));\n",
		"6_second.up.sql", "insert into setup_order values (6, current_setting('lock_timeout'));\n",
		"7_wait.up.sql", "select pg_sleep(120) /* setup_batch_cancel_wait */; insert into setup_order values (7, current_setting('lock_timeout'));\n",
		"8_after.up.sql", "insert into setup_order values (8, current_setting('lock_timeout'));\n",
		"20_assigned.up.sql", "insert into setup_order values (20, current_setting('lock_timeout'));\n",
	))
	var out bytes.Buffer
	c := testChecker(t, &out)
	c.share, c.shares = 1, 3
	base, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	if err != nil {
		t.Fatal(err)
	}
	progress := c.scratchProgressDatabase(t)
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	type answer struct {
		targets []*target
		first   string
		err     error
	}
	answered := make(chan answer, 1)
	go func() {
		targets, first, err := c.startingSchemas(runCtx, base, ch, 4)
		answered <- answer{targets, first, err}
	}()
	testwait.UntilBeforeAnswer(t, "the setup child executing the cancellable migration", "starting schemas", answered, func() (int, bool) {
		executing, err := c.server.sessionsIfRunning(ctx, `select count(*) from pg_stat_activity
			where datname = $1 and state = 'active' and query like '%setup_batch_cancel_wait%'`, progress)
		if err != nil {
			t.Fatal(err)
		}
		return executing, executing > 0
	})
	cancel(errors.New("the starting-schema context ended"))
	got := testwait.Receive(t, "the interrupted setup child", answered)
	if !errors.Is(got.err, context.Canceled) || got.first != "" || len(got.targets) != 1 {
		t.Fatalf("cancelled setup: %d targets, first unrecorded %q, error %v; want one earlier target and context cancellation without an inferred migration", len(got.targets), got.first, got.err)
	}
	if _, err := c.server.admin.Exec(ctx, "select pg_cancel_backend(pid) from pg_stat_activity where datname = $1", progress); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the interrupted child's progress connection to close", func() bool {
		var active bool
		if err := c.server.admin.QueryRow(ctx, "select exists (select from pg_stat_activity where datname = $1)", progress).Scan(&active); err != nil {
			t.Fatal(err)
		}
		return !active
	})
	assertSetupSteps(t, c, progress, []int{4, 6})
	assertSetupSteps(t, prefixChecker(t, c, got.targets[0]), got.targets[0].Template, []int{4})
}

func TestSetupBatchCleanupFailureKeepsRecordedVersionsFailed(t *testing.T) {
	t.Parallel()
	ctx := judgingContext(t)
	ch := fixtureChange(t, files(
		"4_release_key.up.sql", `create function release_setup_key() returns event_trigger language plpgsql as $body$
			begin perform pg_advisory_unlock_all(); end $body$;
			create event trigger release_setup_key on ddl_command_end when tag in ('CREATE INDEX') execute function release_setup_key();`,
		"6_index.up.sql", "-- pgmigrate:non-transactional\ncreate index concurrently if not exists setup_kind on things (kind);\n",
		"8_assigned.up.sql", "create table after_failed_cleanup (id bigint);\n",
	))
	var out bytes.Buffer
	c := testChecker(t, &out)
	c.share, c.shares = 2, 3
	passed, err := c.judgeChange(ctx, ch)
	if err == nil || passed {
		t.Fatalf("the setup cleanup failure passed %t, error %v; want the original error\n%s", passed, err, out.String())
	}
	if !strings.Contains(err.Error(), "pg_advisory_unlock answered false") {
		t.Errorf("the setup lost its cleanup failure: %v", err)
	}
	conn, err := c.server.connect(ctx, c.scratchProgressDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	rows, err := pgmigrate.ReadRecorded(ctx, conn, versionTable)
	if err != nil {
		t.Fatal(err)
	}
	check := pgmigrate.CheckRecorded(slices.Concat(ch.BaseMigrations, ch.Added[:2]), rows)
	if !check.OK() || len(check.Pending) != 0 {
		t.Errorf("the failed setup did not commit both batch versions: %+v", check)
	}
	var index, later bool
	if err := conn.QueryRow(ctx, "select to_regclass('setup_kind') is not null, to_regclass('after_failed_cleanup') is not null").Scan(&index, &later); err != nil {
		t.Fatal(err)
	}
	if !index || later {
		t.Errorf("the failed setup left index %t and later table %t, want true and false", index, later)
	}
}

func assertSetupSteps(t *testing.T, c *checker, database string, want []int) {
	t.Helper()
	ctx := judgingContext(t)
	conn, err := c.server.connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	rows, err := conn.Query(ctx, "select step from setup_order order by step")
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the schema's committed steps are %v, want %v", got, want)
	}
	var wrongTimeouts int
	if err := conn.QueryRow(ctx, "select count(*) from setup_order where timeout <> '5s'").Scan(&wrongTimeouts); err != nil {
		t.Fatal(err)
	}
	if wrongTimeouts != 0 {
		t.Errorf("%d migrations inherited another migration's lock_timeout", wrongTimeouts)
	}
}

func (c *checker) scratchProgressDatabase(t *testing.T) string {
	t.Helper()
	c.server.mu.Lock()
	defer c.server.mu.Unlock()
	for _, name := range c.server.created {
		if strings.HasPrefix(name, c.server.prefix+"_base") {
			return name
		}
	}
	t.Fatal("the setup made no progress database")
	return ""
}
