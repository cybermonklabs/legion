package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { storetest.SetDefaultParallel(); os.Exit(storetest.Main(m)) }

// TestTheDailyAgesNameARelationAsTheFreezeDoes: the daily read names each relation as the freeze's
// line and its oldest-relation line name it, pg_catalog.format('%I.%I', schema, name), so
// freeze-each-past-threshold and the age rules find a relation's lines by its reading's name. A
// table whose schema and name need quotes is read under its quoted name; the control is that this
// name is not the bare schema.name, so the test tells the two forms apart.
func TestTheDailyAgesNameARelationAsTheFreezeDoes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{`create schema "Upkeep Proof"`, `create table "Upkeep Proof"."Quoted ""Table""" (id int)`} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var quoted, bare string
	if err := db.Pool.QueryRow(ctx, `select pg_catalog.format('%I.%I', n.nspname, c.relname), n.nspname || '.' || c.relname
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.oid = '"Upkeep Proof"."Quoted ""Table"""'::regclass`).Scan(&quoted, &bare); err != nil {
		t.Fatal(err)
	}
	if quoted == bare {
		t.Fatalf("control: the quoted name %s is the bare one, so this test cannot tell them apart", quoted)
	}
	ages := dailyAges(ctx, t, db.Pool)
	names := make([]string, 0, len(ages))
	for _, reading := range ages {
		names = append(names, reading.Relation)
	}
	if !slices.Contains(names, quoted) {
		t.Errorf("the daily ages name no relation %s, the freeze's name of the table; bare %s read: %t", quoted, bare, slices.Contains(names, bare))
	}
}

// dailyAges reads the daily ages on q as collect reads them, for the login q signs in as, which is
// the login of the tests' server.
func dailyAges(ctx context.Context, t *testing.T, q querier) []AgeReading {
	t.Helper()
	var login string
	if err := q.QueryRow(ctx, `select current_user::text`).Scan(&login); err != nil {
		t.Fatal(err)
	}
	return dailyAgesOf(ctx, t, q, login)
}

// dailyAgesOf reads the daily ages on q as collect reads them, for Dispatch's login login.
func dailyAgesOf(ctx context.Context, t *testing.T, q querier, login string) []AgeReading {
	t.Helper()
	ages, _, err := reader{q: q, log: &statementLog{}, login: login}.ages(ctx)
	if err != nil {
		t.Fatalf("read the daily ages for the login %s: %v", login, err)
	}
	return ages
}

// TestTheDailyAgesLeaveOutWhatTheFreezeNeverVacuums: the daily ages read only the relations the
// freeze may vacuum (hnswfreeze.FreezePopulation) and their TOAST tables, so
// freeze-each-past-threshold judges no relation the freeze leaves alone by design. A temporary
// table belongs to its session, and the freeze never vacuums one: read past R1's threshold with no
// freeze line, it fails no rule. The first control is an ordinary table read the same way, which
// fails freeze-each-past-threshold, so the rule can fail on a relation the read holds; the second
// is that pg_class lists the temporary table to the session that reads the ages, so a read that
// leaves it out leaves it out by its population, not because it cannot see it.
func TestTheDailyAgesLeaveOutWhatTheFreezeNeverVacuums(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	session, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close(context.Background()) })
	if _, err := session.Exec(ctx, `create temporary table upkeep_temporary (id int)`); err != nil {
		t.Fatalf("create the temporary table: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `create table public.upkeep_ordinary (id int)`); err != nil {
		t.Fatalf("create the ordinary table: %v", err)
	}
	const ordinary = "public.upkeep_ordinary"
	var temporary string
	if err := session.QueryRow(ctx, `select pg_catalog.format('%I.%I', n.nspname, c.relname)
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.oid = 'pg_temp.upkeep_temporary'::regclass`).Scan(&temporary); err != nil {
		t.Fatal(err)
	}
	var listed bool
	if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace where pg_catalog.format('%I.%I', n.nspname, c.relname) = $1)`,
		temporary).Scan(&listed); err != nil || !listed {
		t.Fatalf("control: pg_class lists %s to another session: %t, %v", temporary, listed, err)
	}
	first := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	var readings []AgeReading
	for day := range 2 {
		for _, reading := range dailyAges(ctx, t, db.Pool) {
			reading.ReadAt = first.Add(time.Duration(day) * 24 * time.Hour)
			if reading.Relation == ordinary || reading.Relation == temporary {
				reading.Age = freezeThreshold + 2_000_000
			}
			readings = append(readings, reading)
		}
	}
	e := &evaluation{record: &Record{Ages: &Ages{Readings: readings}, ServerLines: &ServerLines{}}}
	e.freezes()
	failed := func(relation string) bool {
		return slices.ContainsFunc(e.failures, func(failure Failure) bool {
			return failure.Rule == "freeze-each-past-threshold" && strings.HasPrefix(failure.Detail, relation+"'s age ")
		})
	}
	if !failed(ordinary) {
		t.Fatalf("control: the ordinary table %s, read past R1's threshold with no freeze line, did not fail freeze-each-past-threshold: %+v",
			ordinary, e.failures)
	}
	if failed(temporary) {
		t.Errorf("freeze-each-past-threshold failed the temporary table %s, which the freeze never vacuums: %+v", temporary, e.failures)
	}
}

// TestTheDailyAgesAskDispatchsLoginWhatItMayVacuum: the daily ages read the relations Dispatch's
// login may vacuum, as its freeze asks them, not those of the login that reads them. For a login
// that holds MAINTAIN on one table and no other privilege, the read holds that table and its TOAST
// table, and neither the table nor the TOAST table of a second table it holds nothing on. The
// control reads the same database for the session's own login, which owns both tables and holds
// both, so the answer turns on the login the read names.
func TestTheDailyAgesAskDispatchsLoginWhatItMayVacuum(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	const granted, withheld = "public.upkeep_granted", "public.upkeep_withheld"
	for _, table := range []string{granted, withheld} {
		if _, err := db.Pool.Exec(ctx, `create table `+table+` (body text)`); err != nil {
			t.Fatalf("create %s: %v", table, err)
		}
	}
	login, err := testdb.NewDatabaseName("upkeep_login")
	if err != nil {
		t.Fatal(err)
	}
	role := pgx.Identifier{login}.Sanitize()
	if _, err := db.Pool.Exec(ctx, `create role `+role+` nologin`); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			testdb.SkipOutsideCI(t, "the test server's login may not create the login the read names: %v", err)
		}
		t.Fatalf("create the login the read names: %v", err)
	}
	t.Cleanup(func() {
		// A role spans the server: its grant goes first, while the test's database is there.
		for _, sql := range []string{`revoke maintain on ` + granted + ` from ` + role, `drop role ` + role} {
			if _, err := db.Pool.Exec(context.Background(), sql); err != nil {
				t.Errorf("%s: %v", sql, err)
			}
		}
	})
	if _, err := db.Pool.Exec(ctx, `grant maintain on `+granted+` to `+role); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{granted: true, withheld: false}
	for table, in := range map[string]bool{granted: true, withheld: false} {
		var toast string
		if err := db.Pool.QueryRow(ctx, `select pg_catalog.format('%I.%I', n.nspname, t.relname)
			from pg_catalog.pg_class c join pg_catalog.pg_class t on t.oid = c.reltoastrelid
			join pg_catalog.pg_namespace n on n.oid = t.relnamespace where c.oid = $1::regclass`, table).Scan(&toast); err != nil {
			t.Fatalf("read %s's TOAST table: %v", table, err)
		}
		want[toast] = in
	}
	holds := func(ages []AgeReading) map[string]bool {
		read := map[string]bool{}
		for _, reading := range ages {
			read[reading.Relation] = true
		}
		return read
	}
	own := holds(dailyAges(ctx, t, db.Pool))
	for name := range want {
		if !own[name] {
			t.Fatalf("control: the daily ages for the session's own login hold no %s", name)
		}
	}
	read := holds(dailyAgesOf(ctx, t, db.Pool, login))
	for name, in := range want {
		if read[name] != in {
			t.Errorf("the daily ages for the login %s hold %s: %t, want %t", login, name, read[name], in)
		}
	}
}

// sessionDependent is a call or a name in SQL whose answer depends on the session's login: a
// privilege check, a role membership test, or the login itself.
var sessionDependent = regexp.MustCompile(`(?i)\b(has_\w+_privilege|pg_has_role|current_user|current_role|session_user|user)\b`)

// askedOfDispatch reports why the daily ages would ask part of population, a FreezePopulation, of
// the read login: a session-dependent call or name that populationOf does not ask of $1, a count of
// $1::name that differs from the count of such calls, or no such call at all, which leaves this
// check with nothing to read.
func askedOfDispatch(population string) error {
	rewritten := populationOf(population)
	found := sessionDependent.FindAllStringIndex(rewritten, -1)
	if len(found) == 0 {
		return errors.New("the population holds no session-dependent call, so this check reads nothing")
	}
	var left []string
	for _, at := range found {
		if !strings.HasPrefix(rewritten[at[1]:], "($1::name, ") {
			left = append(left, rewritten[at[0]:at[1]])
		}
	}
	if asked := strings.Count(rewritten, "$1::name"); len(left) > 0 || asked != len(found) {
		return fmt.Errorf("populationOf writes $1::name %d times for the population's %d session-dependent calls, and leaves %q asked of the session's own login",
			asked, len(found), left)
	}
	return nil
}

// TestPopulationOfAsksEverySessionDependentCallOfDispatchsLogin: the daily ages run through the
// read login, so each call of hnswfreeze.FreezePopulation whose answer depends on the session's
// login must be one that populationOf asks of Dispatch's login ($1). A call it left would be asked
// of the read login and drop relations from the daily ages with no error, and the database tests,
// whose session is a superuser, would not see it. The controls are copies of the population with
// one more such check, a has_schema_privilege call or a comparison with current_user, which the
// check must refuse.
func TestPopulationOfAsksEverySessionDependentCallOfDispatchsLogin(t *testing.T) {
	t.Parallel()
	for name, extra := range map[string]string{
		"a has_schema_privilege call":    ` and pg_catalog.has_schema_privilege(c.relnamespace, 'USAGE')`,
		"a comparison with current_user": ` and pg_catalog.pg_get_userbyid(c.relowner) = current_user`,
	} {
		if err := askedOfDispatch(hnswfreeze.FreezePopulation + extra); err == nil {
			t.Errorf("control: the population with %s passed the check", name)
		}
	}
	if err := askedOfDispatch(hnswfreeze.FreezePopulation); err != nil {
		t.Errorf("hnswfreeze.FreezePopulation: %v", err)
	}
}
