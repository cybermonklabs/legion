package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func linesWith(output, prefix string) []string {
	var lines []string
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

func names(migrations []pgmigrate.Migration) []string {
	var names []string
	for _, m := range migrations {
		names = append(names, m.Name)
	}
	return names
}

var twoAddedMigrations = []map[string]string{
	files("20261207120000_gadget_widgets.up.sql", "set local lock_timeout = '500ms';\nalter table gadgets add column widget_id bigint;\n"),
	files(
		"20261207110000_gadgets.up.sql", "create table gadgets (id bigserial primary key, name text);\n",
		"20261207110000_gadgets.down.sql", "drop table gadgets;\n",
		"10_widgets.up.sql", "",
		"10_widgets.down.sql", "",
	),
}

// A fresh database reaches the base's schema through the base's own files: its baseline, then each
// file the baseline does not cover, 9 before 10, one that the head deletes included and none that
// the head adds.
func TestTheBaseSchemaIsTheBasesFilesInTheRunnersOrder(t *testing.T) {
	t.Parallel()
	ctx := judgingContext(t)
	ch := fixtureChange(t, twoAddedMigrations...)
	if got := names(ch.BaseMigrations); !slices.Equal(got, baseOrder) {
		t.Errorf("the base's migrations are %v, want %v", got, baseOrder)
	}
	if got, want := names(ch.Added), []string{"20261207110000_gadgets.up.sql", "20261207120000_gadget_widgets.up.sql"}; !slices.Equal(got, want) {
		t.Errorf("the change adds %v, want %v", got, want)
	}
	var out bytes.Buffer
	c := testChecker(t, &out)
	template, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	t.Logf("base setup:\n%s", out.String())
	if err != nil {
		t.Fatalf("build the base: %v\n%s", err, out.String())
	}
	conn, err := c.server.connect(ctx, template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var major int
	var widgets, fromBaseline, gadgets bool
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int / 10000,
		to_regclass('widgets') is not null, to_regclass('people_from_baseline') is not null, to_regclass('gadgets') is not null`).
		Scan(&major, &widgets, &fromBaseline, &gadgets); err != nil {
		t.Fatal(err)
	}
	if major != requiredMajor || !widgets || !fromBaseline || gadgets {
		t.Errorf("PostgreSQL %d holds the deleted base file's table %t, the baseline's own index %t and an added migration's table %t; want %d, true, true and false",
			major, widgets, fromBaseline, gadgets, requiredMajor)
	}
	rows, err := conn.Query(ctx, "select name from "+versionTable+" order by applied_at, version")
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recorded, baseOrder) {
		t.Errorf("the database recorded %v in the order they applied, want %v", recorded, baseOrder)
	}
	want := []string{
		"setup 3_baseline.up.sql: applied, the base's baseline",
		"setup 1_people.up.sql: covered by the base's baseline",
		"setup 2_messages.up.sql: covered by the base's baseline",
		"setup 9_things.up.sql: applied",
		"setup 10_widgets.up.sql: applied",
	}
	var logged []string
	for _, line := range linesWith(out.String(), "setup ") {
		if strings.Contains(line, ".up.sql: ") {
			logged = append(logged, line)
		}
	}
	if !slices.Equal(logged, want) {
		t.Errorf("the log names the setup as\n%s\nwant\n%s", strings.Join(logged, "\n"), strings.Join(want, "\n"))
	}
}

// Setup applies each added migration to make the schema of the later ones, which is no verdict:
// each is judged under all five verdicts, on the schema that the base and the ones before it make.
// The base's own ACCESS EXCLUSIVE on messages, a table every page reads, fails nothing.
func TestEachAddedMigrationIsJudgedAndNoBaseMigrationIs(t *testing.T) {
	var out logtest.Buffer
	c := testChecker(t, &out)
	ctx, cancel := context.WithCancel(judgingContext(t))
	t.Cleanup(cancel)
	ch := fixtureChange(t, twoAddedMigrations...)
	done := make(chan struct{})
	var passed bool
	var err error
	go func() {
		passed, err = c.judgeChange(ctx, ch)
		close(done)
		out.Notify()
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if t.Failed() {
			t.Logf("judging ended: passed %t, error %v\n%s", passed, err, out.String())
		}
	})
	awaitRetryProof(t, &out, "gadgets", done)
	t.Parallel()
	<-done
	output := out.String()
	t.Logf("report:\n%s", output)
	if err != nil || !passed {
		t.Fatalf("the check passed %t (%v), want true:\n%s", passed, err, output)
	}
	for _, base := range baseOrder {
		if judged := linesWith(output, "verdict "+base); len(judged) > 0 {
			t.Errorf("the base migration %s was judged: %q", base, judged)
		}
	}
	for _, added := range []string{"20261207110000_gadgets.up.sql", "20261207120000_gadget_widgets.up.sql"} {
		if got := linesWith(output, "verdict "+added+" "); len(got) != 5 {
			t.Errorf("%s has %d verdict lines, want 5:\n%s", added, len(got), output)
		}
		if setup := linesWith(output, "setup "+added); len(setup) > 0 {
			t.Errorf("%s was applied as the base's setup: %q", added, setup)
		}
	}
	var timed [][2]string
	for line := range strings.SplitSeq(output, "\n") {
		var from, to string
		if _, when, ok := strings.Cut(line, ": from "); ok && strings.HasPrefix(line, "  timed run ") {
			from, to, _ = strings.Cut(when, " to ")
			timed = append(timed, [2]string{from, to})
		}
	}
	slices.SortFunc(timed, func(a, b [2]string) int { return strings.Compare(a[0], b[0]) })
	if len(timed) != 4 {
		t.Errorf("the log times %d runs, want 4: one alone for each migration, and two on gadgets:\n%s", len(timed), output)
	}
	for i := 1; i < len(timed); i++ {
		if timed[i][0] < timed[i-1][1] {
			t.Errorf("the timed run from %s starts before the one from %s ends, at %s", timed[i][0], timed[i-1][0], timed[i-1][1])
		}
	}
	for _, run := range []string{"holder gadgets", "unheld gadgets", "retry proof gadgets"} {
		if len(linesWith(output, "  run "+run+": child ")) == 0 {
			t.Errorf("the second migration has no %s run on the table that the first creates:\n%s", run, output)
		}
	}
}

// An added migration that fails for another reason than a lock wait fails the check with
// PostgreSQL's own error, and one after it, whose schema it was to make, is not judged.
func TestAnAddedMigrationThatFailsStopsTheOnesAfterIt(t *testing.T) {
	t.Parallel()
	const bad, after = "20261207110000_bad_column.up.sql", "20261207120000_after.up.sql"
	var out bytes.Buffer
	c := testChecker(t, &out)
	passed, err := c.judgeChange(judgingContext(t), fixtureChange(t, files(
		bad, "insert into things (no_such_column) values (1);\n",
		after, "create table after_bad (id bigint);\n",
	)))
	output := out.String()
	if err != nil || passed {
		t.Fatalf("the check passed %t (%v), want false:\n%s", passed, err, output)
	}
	if !slices.ContainsFunc(linesWith(output, "failure "+bad+": "), func(line string) bool {
		return strings.Contains(line, "no_such_column") && strings.Contains(line, "SQLSTATE 42703") && strings.Contains(line, "another reason than a lock wait")
	}) {
		t.Errorf("no failure of %s names PostgreSQL's error, SQLSTATE 42703 on no_such_column:\n%s", bad, output)
	}
	verdicts := linesWith(output, "verdict "+bad+" ")
	if len(verdicts) != 5 || slices.ContainsFunc(verdicts, func(line string) bool { return strings.HasSuffix(line, ": pass") }) {
		t.Errorf("the failed migration's verdicts are %q, want five, none passed", verdicts)
	}
	if got := linesWith(output, "NOT JUDGED "+after+": "+bad); len(got) != 1 || len(linesWith(output, "verdict "+after)) > 0 {
		t.Errorf("the log does not say once that %s is not judged, since %s did not apply:\n%s", after, bad, output)
	}
}

func TestAnAddedBaselineIsRecordedNotJudged(t *testing.T) {
	t.Parallel()
	const baseline, after = "20261207110000_baseline.up.sql", "20261207120000_after.up.sql"
	var out bytes.Buffer
	c := testChecker(t, &out)
	covered := slices.DeleteFunc(slices.Clone(baseOrder), func(name string) bool { return name == "3_baseline.up.sql" })
	passed, err := c.judgeChange(judgingContext(t), fixtureChange(t, files(
		baseline, baselineOver(baseFiles, "lock table messages in access exclusive mode;\n", covered...),
		after, "create table after_baseline (id bigint);\n",
	)))
	output := out.String()
	t.Logf("baseline report:\n%s", output)
	if err != nil || !passed {
		t.Fatalf("the check passed %t (%v), want true: a baseline's statements run on no database that records a version:\n%s", passed, err, output)
	}
	if len(linesWith(output, "recorded "+baseline+", not judged: ")) != 1 || strings.Contains(output, "verdict "+baseline) {
		t.Errorf("the log does not say once that the added baseline is recorded and not judged:\n%s", output)
	}
	if got := linesWith(output, "verdict "+after+" "); len(got) != 5 {
		t.Errorf("the migration after the baseline has %d verdict lines, want 5:\n%s", len(got), output)
	}
}

func TestAChangeWithNoMigrationPassesAndSaysSo(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	passed, err := (&checker{out: &out}).judgeChange(t.Context(), fixtureChange(t))
	if want := "no forward migration added to the base's 5\n"; err != nil || !passed || out.String() != want {
		t.Errorf("the check passed %t (%v) and said %q, want true and %q", passed, err, out.String(), want)
	}
}

// A target that its deadline ends names each migration whose verdict it did not write.
func TestADeadlineNamesEachMigrationItLeftUnjudged(t *testing.T) {
	t.Parallel()
	const quick, slow = "20261207110000_quick.up.sql", "20261207120000_slow.up.sql"
	var out logtest.Buffer
	c := testChecker(t, &out)
	ctx, cancel := context.WithCancelCause(judgingContext(t))
	defer cancel(nil)
	ch := fixtureChange(t, files(
		quick, "create table quick (id bigint);\n",
		slow, "set local lock_timeout = '500ms';\nalter table things add column slow text;\n",
	))
	type answer struct {
		passed bool
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		passed, err := c.judgeChange(ctx, ch)
		answered <- answer{passed, err}
	}()
	logtest.AwaitLogged(t, &out, "the quick migration's verdicts", "verdict "+quick+" "+ruleWriteBound+": pass")
	ended := errors.New("this target's time ended")
	cancel(ended)
	got := testwait.Receive(t, "the judging's end", answered)
	passed, err := got.passed, got.err
	output := out.String()
	if err != nil || passed {
		t.Fatalf("the check passed %t (%v), want false:\n%s", passed, err, output)
	}
	if got, want := linesWith(output, "NOT JUDGED "), []string{fmt.Sprintf("NOT JUDGED %s: %v; %s", slow, ended, splitRemedy)}; !slices.Equal(got, want) {
		t.Errorf("the log says %q, want %q:\n%s", got, want, output)
	}
}

func TestARunInCIWithNoBaseFails(t *testing.T) {
	const child = "DISPATCH_MIGRATION_LOCKS_BASE_CHILD"
	if os.Getenv(child) == "1" {
		changeBase(t)
		return
	}
	t.Parallel()
	dir := t.TempDir()
	for name, text := range map[string]string{"with/state": "base\n", "without/state": "none\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		name     string
		env      map[string]string
		noBase   bool
		required bool
	}{
		{"unset_in_ci", files("GITHUB_ACTIONS", "true"), true, true},
		{"unset_on_the_remote_route", files("LEGION_BASE_REQUIRED", "1"), true, true},
		{"none_in_ci", files("GITHUB_ACTIONS", "true", "DISPATCH_MIGRATION_BASE_STATE", "without/state", "RUNFILES_DIR", dir), true, true},
		{"unset_elsewhere", nil, true, false},
		{"base", files("DISPATCH_MIGRATION_BASE_STATE", "with/state", "TEST_SRCDIR", dir), false, false},
	} {
		getenv := func(name string) string { return row.env[name] }
		base, err := stagedBase(getenv)
		if errors.Is(err, errNoBase) != row.noBase || (base == nil) != row.noBase || baseRequired(getenv) != row.required {
			t.Errorf("%s: base %v, error %v, required %t; want no base %t, required %t", row.name, base, err, baseRequired(getenv), row.noBase, row.required)
		}
	}
	unread := files("DISPATCH_MIGRATION_BASE_STATE", "missing/state", "RUNFILES_DIR", dir)
	if _, err := stagedBase(func(name string) string { return unread[name] }); err == nil || errors.Is(err, errNoBase) {
		t.Errorf("a state file that cannot be read gives %v, want an error of its own, which skips no run", err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, ci, required string
		fail               bool
	}{
		{"ci", "true", "", true},
		{"remote", "", "1", true},
		{"developer", "", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestARunInCIWithNoBaseFails$", "-test.v")
			env := slices.DeleteFunc(os.Environ(), func(pair string) bool {
				key, _, _ := strings.Cut(pair, "=")
				return slices.Contains([]string{"GITHUB_ACTIONS", "LEGION_BASE_REQUIRED", "DISPATCH_MIGRATION_BASE_STATE", "XML_OUTPUT_FILE", "TESTBRIDGE_TEST_ONLY", child}, key)
			})
			cmd.Env = append(env, child+"=1", "DISPATCH_MIGRATION_BASE_STATE=", "GITHUB_ACTIONS="+row.ci, "LEGION_BASE_REQUIRED="+row.required)
			output, err := cmd.CombinedOutput()
			failed, skipped := bytes.Contains(output, []byte("--- FAIL: TestARunInCIWithNoBaseFails")), bytes.Contains(output, []byte("--- SKIP: TestARunInCIWithNoBaseFails"))
			if (err != nil) != row.fail || failed != row.fail || skipped == row.fail || !bytes.Contains(output, []byte("no change base")) {
				t.Errorf("actual changeBase decision: error=%v failed=%t skipped=%t, want failed=%t:\n%s", err, failed, skipped, row.fail, output)
			}
		})
	}
}
