package launcher

import (
	"cmp"
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const pgDiskFillRows = 10000

func (r *pgDiskRig) fill(t *testing.T, name string, steps int) {
	t.Helper()
	r.setup(t, r.databaseDSN(name), "create table tpg_fill (n integer) with (autovacuum_enabled = false)",
		fmt.Sprintf("insert into tpg_fill select generate_series(1, %d)", steps*pgDiskFillRows))
}

type pgDiskDatabase struct {
	name, owner, pretty string
	size                int64
}

func (r *pgDiskRig) heldBySize(t *testing.T) []pgDiskDatabase {
	t.Helper()
	conn := r.connect(t, r.superuserSocketDSN())
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(testwait.Context(t), "select datname, pg_get_userbyid(datdba), size, pg_size_pretty(size) from (select datname, datdba, pg_database_size(oid) as size from pg_database where datname not in ('template0', 'template1')) as sized")
	if err != nil {
		t.Fatal(err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgDiskDatabase, error) {
		var database pgDiskDatabase
		err := row.Scan(&database.name, &database.owner, &database.size, &database.pretty)
		return database, err
	})
	if err != nil {
		t.Fatalf("the databases the cluster holds, each with its name, owner, size and pg_size_pretty size: %v", err)
	}
	slices.SortFunc(held, func(a, b pgDiskDatabase) int {
		return cmp.Or(cmp.Compare(b.size, a.size), strings.Compare(a.name, b.name))
	})
	return held
}

func (r *pgDiskRig) makeDatabasesOfSizes(t *testing.T, count int) []pgDiskDatabase {
	t.Helper()
	names := []string{"legion_test"}
	for i := range count - 2 {
		names = append(names, fmt.Sprintf("tpg_%02d", i))
	}
	phase := time.Now()
	r.makeDatabases(t, names[1:]...)
	createTime := time.Since(phase)
	phase = time.Now()
	for i, steps := range rand.New(rand.NewPCG(1, 1)).Perm(len(names)) {
		r.fill(t, names[i], steps+1)
	}
	fillTime := time.Since(phase)
	phase = time.Now()
	held := r.heldBySize(t)
	t.Logf("fixture ranking phases: create=%s fill=%s inventory=%s", createTime, fillTime, time.Since(phase))
	if len(held) != count {
		t.Fatalf("before the reset the cluster holds %d databases but template0 and template1, want %d: %v", len(held), count, held)
	}
	for i := 1; i < len(held); i++ {
		if held[i].size == held[i-1].size {
			t.Fatalf("before the reset %s and %s are both of %d bytes, want every database of a size of its own: %v", held[i-1].name, held[i].name, held[i].size, held)
		}
	}
	if smallest := held[len(held)-1]; smallest.name != "postgres" {
		t.Fatalf("before the reset the smallest database is %s, want postgres: %v", smallest.name, held)
	}
	return held
}

func (r *pgDiskRig) restSize(t *testing.T, held []pgDiskDatabase) string {
	t.Helper()
	var total int64
	for _, database := range held[pgDiskNamed:] {
		total += database.size
	}
	conn := r.connect(t, r.dsn)
	defer func() { _ = conn.Close(context.Background()) }()
	var pretty string
	if err := conn.QueryRow(testwait.Context(t), "select pg_size_pretty($1::numeric)", total).Scan(&pretty); err != nil {
		t.Fatal(err)
	}
	return pretty
}

var pgDiskEntry = regexp.MustCompile(`([^ ,]+) \(owner [^,]+, [^)]+\)`)

func assertNamesTheLargest(t *testing.T, line string, held []pgDiskDatabase, rest string) {
	t.Helper()
	entries := make([]string, pgDiskNamed)
	for i, database := range held[:pgDiskNamed] {
		entries[i] = fmt.Sprintf("%s (owner %s, %s)", database.name, database.owner, database.pretty)
	}
	want := fmt.Sprintf("; it held %s, and %d more, %s", strings.Join(entries, ", "), len(held)-pgDiskNamed, rest)
	if !strings.HasSuffix(line, want) {
		t.Errorf("the reset line %q does not end %q: the %d largest databases the cluster held, largest first, each with its owner and its size, and the count and total size of the rest",
			line, want, pgDiskNamed)
	}
	_, list, _ := strings.Cut(line, "; it held ")
	named := map[string]bool{}
	smallest := held[0]
	for _, entry := range pgDiskEntry.FindAllStringSubmatch(list, -1) {
		named[entry[1]] = true
	}
	for _, database := range held {
		if named[database.name] && database.size < smallest.size {
			smallest = database
		}
	}
	for _, database := range held {
		if !named[database.name] && database.size > smallest.size {
			t.Errorf("the reset line leaves out %s, of %d bytes, which is larger than %s, of %d bytes, which it names", database.name, database.size, smallest.name, smallest.size)
		}
	}
}

func TestPGDiskTheResetLineNamesTheTwentyLargestDatabasesAndCountsTheRest(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	held := r.makeDatabasesOfSizes(t, pgDiskNamed+1)
	rest := r.restSize(t, held)
	r.check(pgDiskUnder)
	line := r.assertReset(t)
	assertNamesTheLargest(t, line, held, rest)
	if _, list, _ := strings.Cut(line, "; it held "); strings.Contains(list, "postgres (owner ") {
		t.Errorf("the reset line %q names postgres, the smallest of the %d databases, which it leaves out", line, pgDiskNamed+1)
	}
}

func TestPGDiskTheResetLineLeavesOutNoDatabaseLargerThanOneItNames(t *testing.T) {
	t.Parallel()
	phase := time.Now()
	r := newPGDiskRig(t)
	startTime := time.Since(phase)
	held := r.makeDatabasesOfSizes(t, pgDiskNamed+4)
	phase = time.Now()
	rest := r.restSize(t, held)
	restTime := time.Since(phase)
	phase = time.Now()
	r.check(pgDiskUnder)
	resetTime := time.Since(phase)
	phase = time.Now()
	assertNamesTheLargest(t, r.assertReset(t), held, rest)
	t.Logf("fixture reset phases: start=%s rest=%s reset=%s verify=%s", startTime, restTime, resetTime, time.Since(phase))
}

func TestPGDiskTheResetLineReplacesANewlineInADatabaseName(t *testing.T) {
	t.Parallel()
	r := newPGDiskRig(t)
	name := "tpg_one\n" + testPGProgram + ": reset forged"
	owner := "tpg_owner\n" + testPGProgram + ": reset forged by its owner"
	r.makeDatabases(t, `"`+name+`"`, "tpg_two")
	r.setup(t, r.superuserSocketDSN(), `create role "`+owner+`"`, `alter database tpg_two owner to "`+owner+`"`)
	r.check(pgDiskUnder)
	line := r.assertReset(t)
	if want := "tpg_one?" + testPGProgram + ": reset forged (owner legion_test, "; !strings.Contains(line, want) {
		t.Errorf("the reset line %q does not name the database %q as %q…", line, name, want)
	}
	if want := "tpg_two (owner tpg_owner?" + testPGProgram + ": reset forged by its owner, "; !strings.Contains(line, want) {
		t.Errorf("the reset line %q does not name the owner %q as %q…", line, owner, want)
	}
	if len(line) >= maxLogLine {
		t.Errorf("the reset line is %d bytes, want it under the launcher's %d-byte bound on one line", len(line), maxLogLine)
	}
}
