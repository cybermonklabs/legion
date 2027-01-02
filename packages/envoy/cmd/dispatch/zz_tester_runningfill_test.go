//go:build twobuild && testhooks

package main

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	ztTurnKey   = int64(8150071)
	ztRunnerKey = int64(8150001)
)

type ztKeyed struct{ name, strip, id, keys, none string }

// ztKeyedTables lists each table whose rows store keys that may be null, with the statement that takes them away.
func ztKeyedTables(t *testing.T, b *twoBuilds) []ztKeyed {
	t.Helper()
	var tables []ztKeyed
	for _, name := range slices.Sorted(maps.Keys(store.RowSecurityClasses)) {
		class := store.RowSecurityClasses[name]
		if !class.Keyed() || class.TargetOnly || class.Leaving != "" || class.View || len(class.CustomKeyColumns) != 0 || name == ztMarks || ztGone(t, b, name) {
			continue
		}
		wanted := []string{"copied_project_keys", "copied_owner_required", "copied_parties"}
		for _, column := range store.RowSecurityColumns(store.RowSecurityClasses, name) {
			wanted = append(wanted, column.Name)
		}
		columns := ztOne[[]string](t, b, `select coalesce(array_agg(a.attname::text order by a.attnum), '{}') from pg_attribute a
			where a.attrelid = ('public.' || $1)::regclass and a.attnum > 0 and not a.attisdropped and not a.attnotnull and a.attgenerated = '' and a.attname = any($2)`, name, wanted)
		identity := ztOne[[]string](t, b, `select coalesce(array_agg(a.attname::text order by a.attnum), '{}') from pg_index i
			join pg_attribute a on a.attrelid = i.indrelid and a.attnum = any(i.indkey) where i.indrelid = ('public.' || $1)::regclass and i.indisprimary`, name)
		if len(columns) == 0 || len(identity) == 0 {
			continue
		}
		tables = append(tables, ztKeyed{
			name:  name,
			strip: `update public.` + name + ` set ` + strings.Join(columns, ` = null, `) + ` = null`,
			id:    `jsonb_build_array(t.` + strings.Join(identity, `, t.`) + `)`, keys: `jsonb_build_array(t.` + strings.Join(columns, `, t.`) + `)`,
			none: `jsonb_build_array(` + strings.TrimSuffix(strings.Repeat(`null, `, len(columns)), `, `) + `)`,
		})
	}
	return tables
}

func ztTakeKeys(t *testing.T, b *twoBuilds, tables []ztKeyed) []ztKeyed {
	t.Helper()
	var taken []ztKeyed
	for _, table := range tables {
		if err := pgx.BeginFunc(testwait.Context(t), b.database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), table.strip)
			return err
		}); err != nil {
			t.Logf("SKIPPED %s, which refuses rows without keys: %v", table.name, err)
			continue
		}
		taken = append(taken, table)
	}
	return taken
}

// ztLeft leaves out the tables that the servers of both builds delete in the background, such as those of the older search upkeep.
func ztLeft(t *testing.T, b *twoBuilds, tables []ztKeyed) []ztKeyed {
	t.Helper()
	return slices.DeleteFunc(slices.Clone(tables), func(table ztKeyed) bool {
		gone := ztGone(t, b, table.name)
		if gone {
			t.Logf("WENT without the change: %s", table.name)
		}
		return gone
	})
}

func ztKeepKeys(t *testing.T, b *twoBuilds, schema string, tables []ztKeyed) (rows int) {
	t.Helper()
	ztExec(t, b, `create schema `+schema)
	for _, table := range tables {
		ztExec(t, b, `create table `+schema+`.`+table.name+` as select `+table.id+` as id, `+table.keys+` as keys from public.`+table.name+` t`)
		rows += ztOne[int](t, b, `select count(*) from `+schema+`.`+table.name+` where keys <> `+table.none)
	}
	return rows
}

// ztKeysLike compares each row with what it held in a schema of ztKeepKeys.
func ztKeysLike(t *testing.T, b *twoBuilds, schema string, tables []ztKeyed) (same, without, other int, named []string) {
	t.Helper()
	for _, table := range ztLeft(t, b, tables) {
		var equal, none, differ int
		if err := b.database.Pool.QueryRow(testwait.Context(t), `select count(*) filter (where n.keys = z.keys), count(*) filter (where n.keys <> z.keys and n.keys = `+table.none+`),
			count(*) filter (where n.keys <> z.keys and n.keys <> `+table.none+`) from `+schema+`.`+table.name+` z
			join (select `+table.id+` as id, `+table.keys+` as keys from public.`+table.name+` t) n on n.id = z.id where z.keys <> `+table.none).Scan(&equal, &none, &differ); err != nil {
			t.Fatalf("compare the keys of %s: %v", table.name, err)
		}
		same, without, other = same+equal, without+none, other+differ
		if none+differ != 0 {
			named = append(named, fmt.Sprintf("%s (%d without keys, %d with others)", table.name, none, differ))
		}
	}
	return same, without, other, named
}

func ztScript(t *testing.T, b *twoBuilds, script string) {
	t.Helper()
	if err := storetest.RunScript(testwait.Context(t), b.database.Pool, script); err != nil {
		t.Fatalf("%.200s: %v", script, err)
	}
}

func ztOpenAll(t *testing.T, b *twoBuilds, duty float64) {
	t.Helper()
	ztExec(t, b, `update key_fills set started_at = null, done_at = null, next_block = 0, stale = 0, filled = 0, unsourced = null
		where table_name <> $1 and table_name not in (select step from zz_was.unwalked) and not `+ztRetired, store.MovedPostWritersStep)
	ztExec(t, b, `update key_fill_control set paused = false, stopped_because = null, rest_by = null, rest_until = null, waits_for = null, wal_bytes_per_second = 1099511627776, duty = $1`, duty)
}

const ztOpenCount = `select count(*) from key_fills where done_at is null and table_name <> '` + store.MovedPostWritersStep + `'`

// ztFilled waits until no step is open, or the fill is stopped.
func ztFilled(t *testing.T, b *twoBuilds, limit time.Duration) (open int, stop string, took time.Duration) {
	t.Helper()
	for began := time.Now(); ; time.Sleep(200 * time.Millisecond) {
		open = ztOne[int](t, b, ztOpenCount)
		stop = ztOne[string](t, b, `select case when paused or stopped_because is not null then 'paused ' || paused || ', ' || coalesce(stopped_because, 'no reason') else '' end from key_fill_control`)
		if took = time.Since(began); open == 0 || stop != "" || took > limit {
			return open, stop, took
		}
	}
}

// ztFreeze takes the turn of the fill's batches once the fill has come to a place, so that it stands there until release.
func ztFreeze(t *testing.T, b *twoBuilds, what, reached string) (release func()) {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), b.databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	for began := time.Now(); ; time.Sleep(2 * time.Millisecond) {
		var there bool
		if err := conn.QueryRow(t.Context(), reached).Scan(&there); err != nil {
			t.Fatal(err)
		}
		if there {
			break
		}
		if time.Since(began) > 4*time.Minute {
			t.Fatalf("the fill never came to %s: %d steps are open, the control is %s", what, ztOne[int](t, b, ztOpenCount), ztOne[string](t, b, `select to_jsonb(c)::text from key_fill_control c`))
		}
	}
	if _, err := conn.Exec(t.Context(), `select pg_advisory_lock($1)`, ztTurnKey); err != nil {
		t.Fatal(err)
	}
	t.Logf("FROZEN at %s: %d steps done, %d open; begun and not ended: %s; the marks: %s", what, ztOne[int](t, b, `select count(*) from key_fills where done_at is not null`), ztOne[int](t, b, ztOpenCount),
		ztOne[string](t, b, `select coalesce(string_agg(table_name || ' at block ' || next_block, ', '), 'none') from key_fills where started_at is not null and done_at is null`), ztRow(t, b))
	return func() { _ = conn.Close(t.Context()) }
}

type ztRunning struct {
	b       *twoBuilds
	tables  []ztKeyed
	old     *dispatchProcess
	project string
	issue   string
	first   string
	second  string
}

// ztRunningFill is an earlier build in the middle of its key fill over rows without keys. The fill has run once before over
// the same rows with every table in place, and what it gave them is kept in the schema zz_want.
func ztRunningFill(t *testing.T, earlier previousBuild, duty float64) *ztRunning {
	t.Helper()
	b := unmigratedPair(t, earlier)
	writer := b.startPrevious(t, nil)
	one := ztWrite(t, b, writer, "One")
	two := ztWrite(t, b, writer, "Two")
	for n := range 12 {
		writer.call(t, http.MethodPost, "/api/v1/issues/"+[]string{one.issue, two.issue}[n%2]+"/comments", fmt.Sprintf(`{"body":"Words %d"}`, n), http.StatusCreated)
	}
	ztSeed(t, b, one.project, one.spec)
	stop(t, writer)
	r := &ztRunning{b: b, tables: ztKeyedTables(t, b)}
	rows := ztKeepKeys(t, b, "zz_was", r.tables)
	ztExec(t, b, `create table zz_was.unwalked (step text)`)
	r.tables = ztTakeKeys(t, b, r.tables)
	ztOpenAll(t, b, 1)
	baseline := ztStartFilling(t, b)
	open, stopped, took := ztFilled(t, b, time.Minute)
	steps := len(ztStepsWalked(baseline))
	stop(t, baseline)
	if open != 0 && stopped == "" {
		var unwalked []string
		for _, step := range ztOne[[]string](t, b, `select coalesce(array_agg(table_name order by table_name), '{}') from key_fills where done_at is null`) {
			if step != store.MovedPostWritersStep && !slices.Contains(ztStepsWalked(baseline), step) {
				unwalked = append(unwalked, step)
			}
		}
		t.Logf("NOT WALKED by commit %s, though a row names them: %q", earlier.commit, unwalked)
		for _, step := range unwalked {
			ztExec(t, b, `insert into zz_was.unwalked values ($1)`, step)
			ztExec(t, b, `update key_fills set started_at = now(), done_at = now() where table_name = $1`, step)
			open--
		}
	}
	if open != 0 || stopped != "" {
		t.Fatalf("the fill without the change leaves %d steps and the stop %q; its lines: %q", open, stopped, ztFillLines(baseline, true))
	}
	same, without, other, named := ztKeysLike(t, b, "zz_was", r.tables)
	r.tables = ztLeft(t, b, r.tables)
	given := ztKeepKeys(t, b, "zz_want", r.tables)
	t.Logf("WITHOUT THE CHANGE commit %s walks %d steps in %s over %d tables; of %d rows with keys it gives %d the same again, %d others, and leaves %d without (%q)",
		earlier.commit, steps, took.Round(time.Millisecond), len(r.tables), rows, same, other, without, named)
	ztScript(t, b, `begin; set local session_replication_role = replica; insert into project_role_holder_marks (project_key) select 'MANY-' || repeat('M', 200) || n from generate_series(1, 12000) n; commit`)
	ztTakeKeys(t, b, r.tables)
	if left, _, _, _ := ztKeysLike(t, b, "zz_want", r.tables); given < 50 || left != 0 {
		t.Fatalf("%d rows were given keys and %d still hold them", given, left)
	}
	ztOpenAll(t, b, duty)
	ztScript(t, b, `create schema zz; create table zz.changes (at timestamptz default clock_timestamp(), paused boolean, stopped text, waits text);
		create function zz.note() returns trigger language plpgsql as $$ begin insert into zz.changes (paused, stopped, waits) values (new.paused, new.stopped_because, new.waits_for); return null; end $$;
		create trigger zz_note after update on public.key_fill_control for each row when (old.paused is distinct from new.paused or old.stopped_because is distinct from new.stopped_because
			or old.waits_for is distinct from new.waits_for) execute function zz.note()`)
	r.old = ztStartFilling(t, b)
	r.project = uniqueProjectKey(t, "ZF")
	r.old.createProject(t, r.project, "Load")
	r.issue = createLegionIssue(t, r.old, r.project, "Load")
	_, r.first = createDocument(t, r.old, r.project, "First", "# First\n\nEdit 0.\n")
	_, r.second = createDocument(t, r.old, r.project, "Second", "# Second\n\nEdit 0.\n")
	return r
}

// ztChangeNow runs this tree's whole migrate step beside the frozen fill, which goes on once the step holds its key.
func (r *ztRunning) ztChangeNow(t *testing.T, release func()) {
	t.Helper()
	pending := ztOne[int](t, r.b, `select count(*) from schema_migrations`)
	began := time.Now()
	step := startLaneMigrate(t, r.b.executable, r.b.databaseURL(t), lanePage(t), nil)
	held := false
	for !held && time.Since(began) < time.Minute && ztStanding(t, r.b) == len(ztTables) {
		held = ztOne[bool](t, r.b, `select exists (select from pg_locks where locktype = 'advisory' and granted and mode = 'ExclusiveLock' and classid = 0 and objid = $1::bigint::oid
			and database = (select oid from pg_database where datname = current_database()))`, ztRunnerKey)
	}
	release()
	finishLaneMigrate(t, step, 0)
	t.Logf("CHANGED the migrate step took %s and applied %d migrations; the fill was free again while it held its key: %t; the marks: %s", time.Since(began).Round(time.Millisecond),
		ztOne[int](t, r.b, `select count(*) from schema_migrations`)-pending, held, ztRow(t, r.b))
	if stand := ztStanding(t, r.b); stand != 0 {
		t.Fatalf("%d of the tables stand after the migrate step", stand)
	}
}

func (r *ztRunning) ztEnds(t *testing.T, what string) {
	t.Helper()
	open, stopped, took := ztFilled(t, r.b, 6*time.Minute)
	same, without, other, named := ztKeysLike(t, r.b, "zz_want", r.tables)
	done, err := r.b.database.KeyFillsDone(t.Context())
	for began := time.Now(); err == nil && !done && open == 0 && time.Since(began) < 30*time.Second; time.Sleep(500 * time.Millisecond) {
		done, err = r.b.database.KeyFillsDone(t.Context())
	}
	t.Logf("ENDED %s after %s: %d steps open, stop %q, the head counts the fill as done: %t (%v); %d rows as without the change, %d without keys, %d with others; the fill noted a wait for a migration %d times; pauses or stops: %d",
		what, took.Round(time.Millisecond), open, stopped, done, err, same, without, other,
		ztOne[int](t, r.b, `select count(*) from zz.changes where waits like 'a migration%'`), ztOne[int](t, r.b, `select count(*) from zz.changes where paused or stopped is not null`))
	if open != 0 || stopped != "" || !done || without != 0 || other != 0 || same == 0 || ztOne[int](t, r.b, `select count(*) from zz.changes where paused or stopped is not null`) != 0 {
		t.Errorf("%s: open steps %s; rows that differ %q; lines of the earlier build: %q", what,
			ztOne[string](t, r.b, `select coalesce(string_agg(table_name, ', '), 'none') from key_fills where done_at is null`), named, ztFillLines(r.old, true))
	}
}

func ztStepDone(step string) string {
	return `select exists (select from key_fills where table_name = '` + step + `' and done_at is not null)`
}

// TestZZTesterTheChangeMeetsARunningKeyFill runs the change beside an earlier build in the middle of its key fill, with this
// tree's server beside it, and under load.
func TestZZTesterTheChangeMeetsARunningKeyFill(t *testing.T) {
	earlier := openPreviousBuild(t)
	for _, run := range []struct {
		name, reached string
		rolls         bool
	}{
		{"before the step, both builds stay", "", false},
		{"in the middle of the step, both builds stay", `select exists (select from key_fills where table_name = '` + ztMarks + `' and started_at is not null and done_at is null and next_block > 0)`, false},
		{"before the step, the earlier build ends as in a roll", "", true},
		{"after the step, the earlier build ends as in a roll", ztStepDone("question_document_revisions"), true},
	} {
		t.Run(run.name, func(t *testing.T) {
			r := ztRunningFill(t, earlier, 0.3)
			reached := run.reached
			if reached == "" {
				reached = ztStepDone("decision_keeps")
				if ztOne[bool](t, r.b, `select exists (select from schema_migrations where version = 20270101183000)`) {
					reached = ztStepDone("projects")
				}
			}
			release := ztFreeze(t, r.b, run.name, reached)
			load := ztStartLoad(t, r.old, r.project, r.issue, r.first, r.second)
			time.Sleep(time.Second)
			r.ztChangeNow(t, release)
			head := r.b.startCurrent(t, map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"})
			time.Sleep(3 * time.Second)
			load.finish(t, "the migrate step and the start of the head beside the fill")
			walked := len(ztStepsWalked(r.old))
			if run.rolls {
				stop(t, r.old)
				t.Logf("ROLLED the earlier build ended with %d steps open", ztOne[int](t, r.b, ztOpenCount))
			}
			r.ztEnds(t, run.name)
			t.Logf("WALKED the earlier build ended %d steps until the head stood beside it and %d in all, the head %d", walked, len(ztStepsWalked(r.old)), len(ztStepsWalked(head)))
			if !run.rolls {
				stop(t, r.old)
			}
			stop(t, head)
			ztCleanLog(t, "earlier build", r.old)
			ztCleanLog(t, "current build", head)
		})
	}

	t.Run("before the fill begins, with everything that this tree still has to apply", func(t *testing.T) {
		b := unmigratedPair(t, earlier)
		writer := b.startPrevious(t, nil)
		ztWrite(t, b, writer, "Early")
		ztExec(t, b, `update key_fills set started_at = null, done_at = null, next_block = 0`)
		ztExec(t, b, `update key_fill_control set paused = true`)
		before := ztOne[int](t, b, `select count(*) from schema_migrations`)
		finishLaneMigrate(t, startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil), 0)
		t.Logf("NOT BEGUN the whole migrate step applied %d migrations; agreements refused it: %t; the marks: %s; steps that look begun: %d", ztOne[int](t, b, `select count(*) from schema_migrations`)-before,
			ztStanding(t, b) != 0, ztRow(t, b), ztOne[int](t, b, `select count(*) from key_fills where started_at is not null and done_at is distinct from started_at`))
		stop(t, writer)
	})

	t.Run("control: the drops without the row of key_fills", func(t *testing.T) {
		r := ztRunningFill(t, earlier, 0.3)
		release := ztFreeze(t, r.b, "the step before the marks", ztStepDone("project_rank_orders"))
		ztOthers(t, r.b)
		applied, err := r.b.database.MigrateLoaded(t.Context(), store.EmbeddedMigrations, func(version int) bool { return version != ztChange[0] })
		if err != nil || len(applied) != len(ztChange)-1 {
			t.Fatalf("the drops alone: %v, %v", applied, err)
		}
		release()
		open, stopped, took := ztFilled(t, r.b, time.Minute)
		_, without, _, named := ztKeysLike(t, r.b, "zz_want", r.tables)
		t.Logf("CONTROL after %s: %d steps open, %d rows without keys (%q), %s", took.Round(time.Millisecond), open, without, named, stopped)
		if open == 0 || without == 0 || !strings.Contains(stopped, ztMarks) {
			t.Error("the control did not stop the fill")
		}
		stop(t, r.old)
	})
	t.Run("fails on purpose so that Bazel prints the log", func(t *testing.T) { t.Error("not a finding") })
}
