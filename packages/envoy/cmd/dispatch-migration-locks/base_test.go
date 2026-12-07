package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// linesWith answers the lines of output that begin with prefix.
func linesWith(output, prefix string) []string {
	var lines []string
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

// The base's schema is every migration file of the base commit's directory, read from git's
// objects, a file the head deletes and the base's rollback script included and the head's added
// files left out, applied through the runner from an empty PostgreSQL 18 database in version order
// (9 before 10, which its file name sorts before), each recorded as the runner records it, and
// each named as setup in that order.
func TestTheBaseSchemaIsEveryBaseFileFromTheBaseCommitInVersionOrder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r, _ := releaseFixture(t, twoAddedMigrations...)
	ch, err := readChange(ctx, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	set, migrations, err := readBaseSet(ctx, ch.Root, ch.Base)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for name := range set {
		files = append(files, strings.TrimPrefix(name, "migrations/"))
	}
	slices.Sort(files)
	want := strings.Split(r.git("ls-tree", "--name-only", ch.Base+":"+migrationsDir), "\n")
	slices.Sort(want)
	if !slices.Equal(files, want) || !slices.Contains(files, "10_widgets.up.sql") || !slices.Contains(files, "10_widgets.down.sql") {
		t.Errorf("the base's set holds %v, want every file of the base commit's directory %v, 10_widgets's which the head deletes among them", files, want)
	}
	if slices.ContainsFunc(files, func(name string) bool { return strings.HasPrefix(name, "2026120711") }) {
		t.Errorf("the base's set holds the head's added files: %v", files)
	}
	if got, wantOrder := addedNames(migrations), []string{"1_people.up.sql", "2_messages.up.sql", "9_things.up.sql", "10_widgets.up.sql"}; !slices.Equal(got, wantOrder) {
		t.Errorf("the base's migrations in the runner's order are %v, want %v", got, wantOrder)
	}

	var out bytes.Buffer
	c := testChecker(t, r.dir, &out)
	template, err := c.buildBase(ctx, ch.Base, set, migrations)
	if err != nil {
		t.Fatalf("build the base: %v\n%s", err, out.String())
	}
	conn, err := c.server.connect(ctx, template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var major int
	if err := conn.QueryRow(ctx, "select current_setting('server_version_num')::int / 10000").Scan(&major); err != nil || major != requiredMajor {
		t.Errorf("the base was built on PostgreSQL %d (%v), want %d", major, err, requiredMajor)
	}
	rows, err := conn.Query(ctx, "select name from "+versionTable+" order by applied_at, version")
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recorded, addedNames(migrations)) {
		t.Errorf("the base database recorded %v in the order they applied, want %v", recorded, addedNames(migrations))
	}
	var widgets, gadgets bool
	if err := conn.QueryRow(ctx, "select to_regclass('widgets') is not null, to_regclass('gadgets') is not null").Scan(&widgets, &gadgets); err != nil {
		t.Fatal(err)
	}
	if !widgets || gadgets {
		t.Errorf("the base schema holds widgets %t (the deleted base file's table, want true) and gadgets %t (an added migration's, want false)", widgets, gadgets)
	}
	var named []string
	for _, line := range linesWith(out.String(), "setup ") {
		if fields := strings.Fields(line); len(fields) > 1 && strings.HasSuffix(fields[1], ".up.sql") {
			named = append(named, fields[1])
		}
	}
	if !slices.Equal(named, addedNames(migrations)) {
		t.Errorf("the log names %v as setup, want each base migration in version order %v:\n%s", named, addedNames(migrations), out.String())
	}
}

// The base's migrations are setup: the built check names each as setup and judges none, so the
// base's ACCESS EXCLUSIVE on messages, a table every page reads, fails nothing, while the one
// added migration is judged under all five verdicts and passes.
func TestBaseMigrationsAreSetupAndNeverJudged(t *testing.T) {
	// Not parallel: the check's runs hold locks and time waits in real time.
	r, _ := releaseFixture(t, map[string]string{
		migration("20261207110000_gadgets.up.sql"): "create table gadgets (id bigserial primary key, name text);\n",
	})
	code, output := runCheckCommand(t, r.dir, serverURL(t))
	if code != 0 {
		t.Fatalf("the check exited %d, want 0:\n%s", code, output)
	}
	for _, base := range []string{"1_people.up.sql", "2_messages.up.sql", "9_things.up.sql", "10_widgets.up.sql"} {
		if !slices.ContainsFunc(linesWith(output, "setup "), func(line string) bool { return strings.HasPrefix(line, "setup "+base+" ") }) {
			t.Errorf("the log does not name %s as setup:\n%s", base, output)
		}
		for _, prefix := range []string{"judge " + base, "verdict " + base, "failure " + base} {
			if len(linesWith(output, prefix)) > 0 {
				t.Errorf("the base migration %s was judged (%q):\n%s", base, prefix, output)
			}
		}
	}
	added := "20261207110000_gadgets.up.sql"
	if got := linesWith(output, "verdict "+added+" "); len(got) != 5 {
		t.Errorf("the added migration has %d verdict lines, want 5:\n%s", len(got), output)
	}
	if len(linesWith(output, "setup "+added)) > 0 {
		t.Errorf("the added migration was applied as setup:\n%s", output)
	}
	setupEnd := strings.LastIndex(output, "\nsetup ")
	if judged := strings.Index(output, "\njudge "+added); judged < setupEnd {
		t.Errorf("the added migration was judged before setup ended:\n%s", output)
	}
}

// Each added forward migration is judged once, in version order, after setup and on the schema
// the base and the added migrations before it leave: the second, added first, alters the table the
// first creates and references the table of a base file the head deletes, and is judged after it.
func TestEachAddedForwardMigrationIsJudgedOnceInVersionOrder(t *testing.T) {
	// Not parallel: the check's runs hold locks and time waits in real time.
	r, commits := releaseFixture(t, twoAddedMigrations...)
	code, output := runCheckCommand(t, r.dir, serverURL(t))
	if code == 2 {
		t.Fatalf("the check could not be taken:\n%s", output)
	}
	if !strings.Contains(output, "dispatch-migration-locks: newest release "+commits["release"]) {
		t.Errorf("the log does not name the newest release %s:\n%s", commits["release"], output)
	}
	judged := linesWith(output, "judge ")
	if len(judged) != 2 || !strings.HasPrefix(judged[0], "judge 20261207110000_gadgets.up.sql ") || !strings.HasPrefix(judged[1], "judge 20261207120000_gadget_widgets.up.sql ") {
		t.Fatalf("the judged migrations are %q, want each added one once, 20261207110000_gadgets then 20261207120000_gadget_widgets:\n%s", judged, output)
	}
	for _, added := range []string{"20261207110000_gadgets.up.sql", "20261207120000_gadget_widgets.up.sql"} {
		if got := linesWith(output, "verdict "+added+" "); len(got) != 5 {
			t.Errorf("%s has %d verdict lines, want 5:\n%s", added, len(got), output)
		}
		if len(linesWith(output, "setup "+added)) > 0 {
			t.Errorf("%s was applied as setup:\n%s", added, output)
		}
		if failures := linesWith(output, "failure "+added+": "); len(failures) > 0 {
			t.Errorf("%s failed to run: %q", added, failures)
		}
	}
	if strings.Index(output, "judge 20261207120000_gadget_widgets.up.sql") < strings.Index(output, "applied to the progressing schema") {
		t.Errorf("the second migration was judged before the first applied to the progressing schema:\n%s", output)
	}
}

// A migration that fails for another reason than a lock wait fails the check with PostgreSQL's
// own error, naming the migration, and its report still holds all five verdicts, none passing.
func TestAnAddedMigrationThatFailsForAnotherReasonFailsNamingIt(t *testing.T) {
	// Not parallel: the check's runs hold locks and time waits in real time.
	added := "20261207110000_bad_column.up.sql"
	r, _ := releaseFixture(t, map[string]string{migration(added): "insert into things (no_such_column) values (1);\n"})
	code, output := runCheckCommand(t, r.dir, serverURL(t))
	if code != 1 {
		t.Fatalf("the check exited %d, want 1:\n%s", code, output)
	}
	failures := linesWith(output, "failure "+added+": ")
	if !slices.ContainsFunc(failures, func(line string) bool {
		return strings.Contains(line, "no_such_column") && strings.Contains(line, "SQLSTATE 42703") && strings.Contains(line, "another reason than a lock wait")
	}) {
		t.Errorf("no failure of %s names PostgreSQL's error, SQLSTATE 42703 on no_such_column:\n%s", added, output)
	}
	verdicts := linesWith(output, "verdict "+added+" ")
	if len(verdicts) != 5 {
		t.Errorf("the failed migration's report has %d verdicts, want 5:\n%s", len(verdicts), output)
	}
	for _, line := range verdicts {
		if strings.HasSuffix(line, ": pass") {
			t.Errorf("a verdict of the failed migration passed: %q", line)
		}
	}
	if !strings.Contains(output, "dispatch-migration-locks: NOT OK") {
		t.Errorf("the check did not end NOT OK:\n%s", output)
	}
}
