package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type actingOutput struct {
	keyFillOutput
	at  string
	act func()
}

func (out *actingOutput) Write(p []byte) (int, error) {
	if out.act != nil && strings.Contains(string(p), out.at) {
		act := out.act
		out.act = nil
		act()
	}
	return out.keyFillOutput.Write(p)
}

func changeDatabase(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func changeWithoutTriggers(t *testing.T, database *store.Store, statement string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), statement)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func openForKeyChecks(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	registerServer(t, database, countedServer, "counted0commit", true)
	endKeyFill(t, database)
	changeDatabase(t, database, `insert into projects (key, name, default_assignee) values ('ONE', 'One', 'carol')`,
		`insert into issues (key, project_key, number, title, rank, created_by)
			select 'ONE-' || n, 'ONE', n, 'checked', lpad(n::text, 20, '0'), '{"kind":"user","id":"carol"}' from generate_series(1, 3) n`,
		`insert into issue_links (issue_key, target_key, kind) values ('ONE-1', 'ONE-2', 'blocked_by')`)
	return database
}

func tablesWithoutRule(t *testing.T, database *store.Store) (tables []string, code int) {
	t.Helper()
	tables, err := store.KeyTablesWithoutRule(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) != 0 {
		return tables, 1
	}
	return nil, 0
}

func requireHeld(t *testing.T, database *store.Store, when string, code int, out string) {
	t.Helper()
	if _, want := tablesWithoutRule(t, database); code != want {
		t.Errorf("%s the program ends with %d, want %d, since every table with a rule can have its check:\n%s", when, code, want, out)
	}
	requireValidated(t, database, when)
}

func testKeyChecking(build string) keyChecking {
	return keyChecking{
		counting: keyCounting{clock: clock.Real(), poll: 20 * time.Millisecond, limit: time.Minute, lock: 2 * time.Second, build: build, duty: 1, lasts: true},
		lock:     keyCheckLock, pause: 20 * time.Millisecond, limit: time.Minute,
	}
}

func addKeyChecks(t *testing.T, database *store.Store) (int, string) {
	t.Helper()
	return addKeyChecksAnd(t, database, "", func() {})
}

func addKeyChecksAnd(t *testing.T, database *store.Store, at string, act func()) (int, string) {
	t.Helper()
	out := actingOutput{at: at, act: act}
	code := testKeyChecking("counted0commit").run(t.Context(), database.Pool.Config().ConnString(), &out, &out)
	if out.act != nil {
		t.Fatalf("the program never says %q:\n%s", at, out.String())
	}
	return code, out.String()
}

func shownKeyChecks(t *testing.T, database *store.Store) (int, string) {
	t.Helper()
	var out keyFillOutput
	code := keyFill(t.Context(), []string{"checks"}, database.Pool.Config().ConnString(), "counted0commit", &out, &out)
	return code, out.String()
}

type standingCheck struct {
	OID       uint32
	Validated bool
}

func standingChecks(t *testing.T, database *store.Store) map[string]standingCheck {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select conrelid::regclass::text, oid, convalidated from pg_constraint where conname like '%\_row\_security\_key\_check' and conparentid = 0`)
	if err != nil {
		t.Fatal(err)
	}
	standing := map[string]standingCheck{}
	var table string
	var check standingCheck
	if _, err := pgx.ForEachRow(rows, []any{&table, &check.OID, &check.Validated}, func() error {
		standing[table] = check
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return standing
}

func requireValidated(t *testing.T, database *store.Store, when string, without ...string) {
	t.Helper()
	standing := standingChecks(t, database)
	var wrong []string
	for _, table := range store.KeyCountTables() {
		if standing[table].Validated == slices.Contains(without, table) {
			wrong = append(wrong, table)
		}
	}
	if len(wrong) != 0 {
		t.Errorf("%s the checks of these tables are not as wanted, validated but for %v: %v", when, without, wrong)
	}
}

func requireWords(t *testing.T, when, text string, words ...string) {
	t.Helper()
	for _, part := range words {
		if !strings.Contains(text, part) {
			t.Errorf("%s the program does not say %q:\n%s", when, part, text)
		}
	}
}

const rowsWithoutKeys = `insert into issue_links (issue_key, target_key, kind) values ('ONE-2', 'ONE-3', 'blocked_by'), ('ONE-3', 'ONE-1', 'blocked_by')`

func TestTheKeyChecksHoldEveryTable(t *testing.T) {
	t.Parallel()
	database := openForKeyChecks(t)
	first, tables := store.KeyCountTables()[0], len(store.KeyCountTables())
	code, out := shownKeyChecks(t, database)
	if code != 4 {
		t.Errorf("before the start the checks end with %d, want 4", code)
	}
	requireWords(t, "before the start", out, "key-fill checks: issue_links: no check yet\n", fmt.Sprintf("0 of %d tables have their check validated", tables), "begins with "+first+"\n")

	code, out = addKeyChecks(t, database)
	requireHeld(t, database, "after the start", code, out)
	requireWords(t, "after the start", out, fmt.Sprintf("table 1 of %d, %s\n", tables, first), "key-fill add-checks: issue_links: check validated, in ", fmt.Sprintf("%d of %d tables have their check validated", tables, tables))
	_, want := tablesWithoutRule(t, database)
	if code, out = shownKeyChecks(t, database); code != want || strings.Contains(out, "begins with") {
		t.Errorf("after the start the checks end with %d, want %d and nothing left:\n%s", code, want, out)
	}
	requireWords(t, "after the start", out, "key-fill checks: issue_links: check validated\n")
	_, err := database.Pool.Exec(t.Context(), `set session_replication_role = replica; `+rowsWithoutKeys, pgx.QueryExecModeSimpleProtocol)
	if state := store.ReadSQLState(err); !state.Is("23514") || state.PgError().ConstraintName != "issue_links_row_security_key_check" {
		t.Errorf("new links without keys: %v, want the refusal of their check", err)
	}

	before := standingChecks(t, database)
	code, out = addKeyChecks(t, database)
	if code != want || strings.Contains(out, " rows read, ") || strings.Contains(out, "add-checks: table ") || !maps.Equal(before, standingChecks(t, database)) {
		t.Errorf("a start with nothing left ends with %d, want %d, no count and no change:\n%s", code, want, out)
	}
}

func TestTheKeyChecksBeginOnlyOnceNothingIsInTheWay(t *testing.T) {
	t.Parallel()
	database := openForKeyChecks(t)
	for _, c := range []struct {
		name, hinder, free string
		code               int
		says               []string
	}{
		{"beside a server of another build", `update server_processes set commit = 'another0commit'`, `update server_processes set commit = 'counted0commit'`, 4,
			[]string{"runs commit another0commit, and this program is commit counted0commit"}},
		{"before a step of the fill has ended", `update key_fills set done_at = null where table_name in ('comments', 'asks')`, `update key_fills set done_at = now()`, 4,
			[]string{"key-fill add-checks: nothing is changed: the key fill of asks has not ended; the key fill of comments has not ended\n"}},
		{"while only a step of another release is left", `insert into key_fills (table_name) values ('a_later_step')`, `delete from key_fills where table_name = 'a_later_step'`, 4,
			[]string{"key-fill add-checks: nothing is changed: the key fill of a_later_step, a step of another release, has not ended\n"}},
		{"while the fill is paused", `update key_fill_control set paused = true`, `update key_fill_control set paused = false`, 4,
			[]string{"key-fill add-checks: nothing is changed: the key fill is paused\n"}},
		{"with a wrong key", `update issue_links set project_key = null`, `update issue_links set project_key = 'ONE'`, 1,
			[]string{"wrong or unfinished keys in 1 of ", "issue_links: somebody has to look at them"}},
	} {
		changeWithoutTriggers(t, database, c.hinder)
		code, out := addKeyChecks(t, database)
		if code != c.code {
			t.Errorf("%s the program ends with %d, want %d:\n%s", c.name, code, c.code, out)
		}
		requireWords(t, c.name, out, append(c.says, "key-fill add-checks: nothing is changed")...)
		if standing := standingChecks(t, database); len(standing) != 0 {
			t.Errorf("%s the program has added %v, want no check", c.name, standing)
		}
		changeWithoutTriggers(t, database, c.free)
	}
	checking := testKeyChecking("counted0commit")
	checking.counting.lasts = false
	var out keyFillOutput
	if code := checking.run(t.Context(), database.Pool.Config().ConnString(), &out, &out); code != 5 || strings.Contains(out.String(), " rows read, ") || len(standingChecks(t, database)) != 0 {
		t.Errorf("while a server can store a wrong key right after the count the program ends with %d, want 5, no count and no check:\n%s", code, out.String())
	}
	code, text := addKeyChecks(t, database)
	requireHeld(t, database, "with nothing in the way", code, text)
}

func TestTheKeyChecksLeaveOutATableWithoutARuleAndHoldTheOthers(t *testing.T) {
	t.Parallel()
	database := openForKeyChecks(t)
	changeDatabase(t, database, `create table of_a_later_release (id int primary key, project_key text)`)
	ruleless, _ := tablesWithoutRule(t, database)
	if !slices.Contains(ruleless, "of_a_later_release") {
		t.Fatalf("the tables without a rule are %v, want of_a_later_release among them", ruleless)
	}
	tables := len(store.KeyCountTables())
	says := fmt.Sprintf("key-fill checks: %d of %d tables have no active rule in this release, so they get no check yet", len(ruleless), len(ruleless)+tables)
	if code, out := shownKeyChecks(t, database); code != 4 || !strings.Contains(out, says+": "+strings.Join(ruleless, ", ")+"\n") {
		t.Errorf("before the start the checks end with %d, want 4, %q and their names:\n%s", code, says, out)
	}
	code, out := addKeyChecks(t, database)
	requireHeld(t, database, "beside a table without a rule", code, out)
	requireWords(t, "beside a table without a rule", out, says, fmt.Sprintf("%d of %d tables have their check validated", tables, tables))
	if code, out := shownKeyChecks(t, database); code != 1 || strings.Contains(out, "begins with") {
		t.Errorf("once only such tables are left the checks end with %d, want 1 and no next table:\n%s", code, out)
	}
	for _, table := range ruleless {
		changeDatabase(t, database, `drop table `+table+` cascade`)
	}
	if code, out := addKeyChecks(t, database); code != 0 {
		t.Errorf("without such a table the program ends with %d, want 0:\n%s", code, out)
	}
}

func TestTheKeyChecksPassOverATableThatGoesBetweenTwo(t *testing.T) {
	t.Parallel()
	database := openForKeyChecks(t)
	code, out := addKeyChecksAnd(t, database, ", ask_followers\n", func() {
		changeDatabase(t, database, `drop table ask_followers cascade`)
	})
	_, want := tablesWithoutRule(t, database)
	if code != want {
		t.Errorf("with a table that goes the program ends with %d, want %d:\n%s", code, want, out)
	}
	requireWords(t, "with a table that goes", out, "key-fill add-checks: ask_followers: passed over, because the database no longer has it\n")
	requireValidated(t, database, "with a table that goes", "ask_followers")
	if code, out := shownKeyChecks(t, database); code != want || strings.Contains(out, "begins with") {
		t.Errorf("without that table the checks end with %d, want %d and nothing left:\n%s", code, want, out)
	}
}

// TestTheKeyChecksEndAtARowWithoutKeysAndGoOnAfterItsRepair stores rows without keys once the count has passed: before the
// table is looked at, and between that look and its check.
func TestTheKeyChecksEndAtARowWithoutKeysAndGoOnAfterItsRepair(t *testing.T) {
	t.Parallel()
	tables := store.KeyCountTables()
	later := tables[slices.Index(tables, "issue_links"):]
	for _, c := range []struct {
		name, at, says string
		stands         bool
	}{
		{"before the table's turn", ", " + tables[0] + "\n", "key-fill add-checks: ends at issue_links: rows without complete keys: 2, so it gets no check yet. What is validated stays\n", false},
		{"before the table's check", "issue_links: no row without complete keys\n", "key-fill add-checks: ends at issue_links: rows without complete keys: 2, so its check holds new rows and is not validated. What is validated stays\n", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := openForKeyChecks(t)
			code, out := addKeyChecksAnd(t, database, c.at, func() {
				changeWithoutTriggers(t, database, rowsWithoutKeys)
			})
			if code != 1 {
				t.Errorf("the first start ends with %d, want 1:\n%s", code, out)
			}
			requireWords(t, "the first start", out, c.says, "begins with issue_links\n")
			requireValidated(t, database, "after the first start", later...)
			first := standingChecks(t, database)
			if _, stands := first["issue_links"]; stands != c.stands {
				t.Errorf("after the first start issue_links has its check: %t, want %t", stands, c.stands)
			}
			if code, out := shownKeyChecks(t, database); code != 4 || !strings.Contains(out, "begins with issue_links\n") {
				t.Errorf("after the first start the checks end with %d, want 4 and issue_links as the next:\n%s", code, out)
			}

			_, repair, found := strings.Cut(out, "the next start goes on: ")
			repair, _, _ = strings.Cut(repair, "\n")
			if !found || !strings.HasPrefix(repair, `update "public"."issue_links" set "project_key" = "project_key" where (`) {
				t.Fatalf("the first start gives no statement that repairs the rows:\n%s", out)
			}
			changeDatabase(t, database, repair)
			code, out = addKeyChecks(t, database)
			requireHeld(t, database, "after the second start", code, out)
			if counted, checked := strings.Count(out, " rows read, "), strings.Count(out, "add-checks: table "); counted != len(later) || checked != len(later) {
				t.Errorf("the second start counts %d tables and checks %d, want the %d that have no validated check", counted, checked, len(later))
			}
			second := standingChecks(t, database)
			for table, check := range first {
				if second[table].OID != check.OID {
					t.Errorf("the second start made the check of %s again", table)
				}
			}
		})
	}
}

func TestTheKeyChecksEndBesideAServerOfAnotherBuild(t *testing.T) {
	t.Parallel()
	database := openForKeyChecks(t)
	code, out := addKeyChecksAnd(t, database, ", issue_links\n", func() { registerServer(t, database, olderServer, "another0commit", true) })
	if code != 4 {
		t.Errorf("beside a server of another build the program ends with %d, want 4:\n%s", code, out)
	}
	requireWords(t, "beside a server of another build", out, "ends at issue_links: the server "+olderServer+" runs commit another0commit", "begins with issue_links\n")
	if _, stands := standingChecks(t, database)["issue_links"]; stands {
		t.Error("beside a server of another build issue_links has got its check")
	}
}

// TestAHeldTableGetsItsCheckLaterAndKeepsNobodyWaiting: a save and a read that queue behind the program go on while the
// transaction that it waits for is still open, so it has given its place up.
func TestAHeldTableGetsItsCheckLaterAndKeepsNobodyWaiting(t *testing.T) {
	t.Parallel()
	database := openForKeyChecks(t)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `lock table issue_links in row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	checking := testKeyChecking("counted0commit")
	checking.limit = 2 * time.Second
	var out keyFillOutput
	ended := make(chan int, 1)
	go func() { ended <- checking.run(t.Context(), database.Pool.Config().ConnString(), &out, &out) }()
	for _, statement := range []string{`lock table issue_links in row exclusive mode`, `select from issue_links`} {
		testwait.Eventually(t, "the program to wait for issue_links", func() bool {
			var waits bool
			err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where datname = current_database() and application_name = 'envoy-dispatch key-fill add-checks' and `+lockwaittest.WaitingOn("relation")+`)`).Scan(&waits)
			return err == nil && waits
		})
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local lock_timeout = '10s'`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), statement)
			return err
		}); err != nil {
			t.Errorf("beside the program %s: %v, want it to go on once the program has given up", statement, err)
		}
	}
	if code := testwait.Receive(t, "the end of the program", ended); code != 4 {
		t.Errorf("with a table that stays held the program ends with %d, want 4:\n%s", code, out.String())
	}
	requireWords(t, "with a table that stays held", out.String(), "ends at issue_links: another transaction holds issue_links: ", "begins with issue_links\n")
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	code, text := addKeyChecks(t, database)
	requireHeld(t, database, "once the table is free", code, text)
}

func TestATableTakesARowWithoutKeysOnceItsCheckIsTakenOff(t *testing.T) {
	t.Parallel()
	database := openForKeyChecks(t)
	code, out := addKeyChecks(t, database)
	requireHeld(t, database, "after the start", code, out)
	changeDatabase(t, database, `alter table issue_links drop constraint issue_links_row_security_key_check`)
	requireValidated(t, database, "without the check", "issue_links")
	changeWithoutTriggers(t, database, rowsWithoutKeys)
	if code, out := shownKeyChecks(t, database); code != 4 || !strings.Contains(out, "key-fill checks: issue_links: no check yet\n") || !strings.Contains(out, "begins with issue_links\n") {
		t.Errorf("without the check the checks end with %d, want 4 and issue_links as the next:\n%s", code, out)
	}
	changeDatabase(t, database, `delete from issue_links where project_key is null`)
	code, out = addKeyChecks(t, database)
	requireHeld(t, database, "after the next start", code, out)
	if checked := strings.Count(out, "add-checks: table "); checked != 1 {
		t.Errorf("the next start checks %d tables, want issue_links alone:\n%s", checked, out)
	}
}
