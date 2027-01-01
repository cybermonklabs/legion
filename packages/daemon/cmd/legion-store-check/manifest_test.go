package main

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func TestThePrecheckNamesEachStopOfItsMigrationAndNoOther(t *testing.T) {
	t.Parallel()
	all, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	stops := map[string]bool{}
	for _, migration := range all {
		if migrationName(migration) == obsoleteHolds {
			for _, stop := range regexp.MustCompile(`raise exception '([^':]+):`).FindAllStringSubmatch(migration.SQL, -1) {
				stops[stop[1]] = false
			}
		}
	}
	if len(stops) == 0 {
		t.Fatal("the migration obsolete_holds stops at nothing")
	}
	for _, named := range regexp.MustCompile(`'((?:obsolete hold|inconsistent obsolete hold|plan of)[^']*)'`).FindAllStringSubmatch(obsoleteHoldsPrecheck, -1) {
		if _, stop := stops[named[1]]; !stop {
			t.Errorf("the precheck names %q, at which the migration does not stop", named[1])
		}
		stops[named[1]] = true
	}
	for stop, named := range stops {
		if !named {
			t.Errorf("the migration stops at %q, which the precheck does not name", stop)
		}
	}
}

func TestTheManifestHoldsTheMigrationsThatItReviewed(t *testing.T) {
	t.Parallel()
	m, err := loadManifest(reviewedJSON)
	if err != nil {
		t.Fatal(err)
	}
	all, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	digests := map[string][]string{}
	for _, migration := range all {
		digests[migrationName(migration)] = append(digests[migrationName(migration)], migrationDigest(migration))
	}
	for _, reviewed := range m.Migrations {
		if !slices.Contains(digests[reviewed.Name], reviewed.SHA256) {
			t.Errorf("reviewed.json reviews %s with the sha256 %s, and the build has it with %q", reviewed.Name, reviewed.SHA256, digests[reviewed.Name])
		}
	}
}

func newMigrations(t *testing.T) (count int) {
	t.Helper()
	all, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if migration.Version > oldStoreVersion {
			count++
		}
	}
	return count
}

func TestADigestKeepsItsValueUnderANewNumberAndNewComments(t *testing.T) {
	t.Parallel()
	was := migrations.Migration{Name: "20260101000000_a_change.up.sql", SQL: "-- why\nselect 1;\n  -- more\nselect 2;\n"}
	is := migrations.Migration{Name: "20270101000000_a_change.up.sql", SQL: "-- another why\n-- 20260101000000\nselect 1;\nselect 2;\n"}
	other := migrations.Migration{Name: is.Name, SQL: "select 1;\nselect 3;\n"}
	if migrationName(was) != "a_change" || migrationName(was) != migrationName(is) || migrationDigest(was) != migrationDigest(is) {
		t.Error("a new number or new comments change what the manifest compares")
	}
	if migrationDigest(is) == migrationDigest(other) {
		t.Error("another statement keeps the digest")
	}
}

func TestSandboxWorktreeWayBackWaitsForAttemptSettlement(t *testing.T) {
	t.Parallel()
	const version = 20270101050546
	back, err := migrations.WayBack(version)
	if err != nil {
		t.Fatal(err)
	}
	db := migratedStore(t)
	alter(t, db, `with team as (
			insert into task_issue_custody (issue) values ('FIX-8') returning team_run
		), attempts as (
			select task, gen_random_uuid() as id
			from (values ('running'), ('paused'), ('waiting'), ('finished'), ('shared')) as keys(task)
		)
		insert into task_agent_launches
			(issue, task_key, attempt, launch, claim_token, team_run, process_generation, ended_at, settled, sandbox_worktree)
		select 'FIX-8', a.task, a.id, f.launch, 'legion-fix-fix-8-tester', team.team_run, f.generation,
			case when f.ended then now() end, f.settled, f.worktree
		from (values
			('running',  1, 1, false, false, 'running-copy'),
			('paused',   1, 1, true,  false, 'paused-copy'),
			('waiting',  1, 1, true,  false, 'waiting-copy'),
			('waiting',  2, 0, false, false, ''),
			('finished', 1, 1, true,  false, 'finished-copy'),
			('finished', 2, 2, true,  true,  ''),
			('shared',   1, 1, false, false, '')
		) as f(task, launch, generation, ended, settled, worktree) join attempts a using (task) cross join team;`)
	srv := storesServer(t)
	snapshot := func() string {
		t.Helper()
		var rows string
		err := srv.on(db, func(ctx context.Context, conn *pgx.Conn) error {
			return conn.QueryRow(ctx, `select jsonb_build_array(
				(select jsonb_agg(l order by l.issue, l.attempt, l.launch) from task_agent_launches l),
				(select jsonb_agg(t order by t.issue) from task_issue_custody t),
				(select jsonb_agg(v order by v.version) from schema_version v))::text`).Scan(&rows)
		})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	refuse := func(stage string) {
		t.Helper()
		before := snapshot()
		err := srv.execute(db, back)
		if err == nil || !strings.Contains(err.Error(), "assigned worktrees") {
			t.Fatalf("%s: way back returned %v, want refusal because attempts hold assigned worktrees", stage, err)
		}
		if after := snapshot(); after != before {
			t.Fatalf("%s: refused way back changed task custody or schema versions", stage)
		}
	}
	refuse("running, paused and waiting attempts")

	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == version })
	if i < 0 {
		t.Fatal("no Sandbox worktree migration")
	}
	headerStatement := func(verb string) string {
		t.Helper()
		_, sql, found := strings.Cut(all[i].SQL, "\n-- "+verb+" ")
		if !found {
			t.Fatalf("the header has no %s statement", verb)
		}
		sql, _, _ = strings.Cut(sql, "\n--\n")
		return verb + " " + strings.TrimSuffix(strings.ReplaceAll(sql, "\n-- ", "\n"), ";")
	}
	query := headerStatement("select")
	list := func(want ...string) {
		t.Helper()
		var got []string
		err := srv.on(db, func(ctx context.Context, conn *pgx.Conn) error {
			rows, err := conn.Query(ctx, `select task_key || '/' || sandbox_worktree from (`+query+`) outstanding order by 1`)
			if err != nil {
				return err
			}
			got, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("the documented query listed %q, %v; want %q", got, err, want)
		}
	}
	list("paused/paused-copy", "running/running-copy", "waiting/waiting-copy")
	setSettled := func(settled bool, tasks ...string) {
		t.Helper()
		err := srv.on(db, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `update task_agent_launches set settled = $1
				where task_key = any($2) and ended_at is null`, settled, tasks)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	setSettled(true, "running", "waiting")
	alter(t, db, `update task_agent_launches set ended_at = now() where task_key = 'running'`)
	list("paused/paused-copy")
	refuse("only the paused attempt")
	alter(t, db, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, settled)
		select issue, task_key, attempt, launch + 1, claim_token, team_run, true from task_agent_launches
		where task_key = 'paused'`)
	list()
	setSettled(false, "waiting")
	list("waiting/waiting-copy")
	refuse("only the waiting attempt")
	setSettled(true, "waiting")

	alter(t, db, `insert into task_agent_launches
		(issue, task_key, attempt, launch, claim_token, team_run, process_generation, sandbox_worktree)
		select issue, 'closing', gen_random_uuid(), 1, claim_token, team_run, 1, 'closing-copy'
		from task_agent_launches where task_key = 'running'`)
	list("closing/closing-copy")
	refuse("only the running attempt")
	setSettled(true, "closing")
	refuse("only the settled attempt whose worker still runs")
	list("closing/closing-copy")
	alter(t, db, `update task_agent_launches set ended_at = now() where task_key = 'closing'`)
	list()
	alter(t, db, `insert into task_agent_launches
		(issue, task_key, attempt, launch, claim_token, team_run, process_generation, ended_at, sandbox_worktree)
		select issue, 'released', gen_random_uuid(), 1, claim_token, team_run, 1, now(), 'released-copy'
		from task_agent_launches where task_key = 'running'`)
	list("released/released-copy")
	refuse("the ended launch whose attempt was released")
	clear := strings.NewReplacer("'binding-id-from-query'", "$1", "'worktree-from-query'", "$2").
		Replace(headerStatement("update"))
	err = srv.on(db, func(ctx context.Context, conn *pgx.Conn) error {
		var binding, name string
		if err := conn.QueryRow(ctx, `select binding_id::text, sandbox_worktree from (`+query+`) outstanding`).
			Scan(&binding, &name); err != nil {
			return err
		}
		tag, err := conn.Exec(ctx, clear, binding, name)
		if err == nil && tag.RowsAffected() != 1 {
			t.Errorf("the documented update cleared %d launch rows, want one", tag.RowsAffected())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	list()
	if err := srv.execute(db, back); err != nil {
		t.Fatalf("way back refused after settlement and the operator cleared the released assignment: %v", err)
	}
	var column, recorded bool
	err = srv.on(db, func(ctx context.Context, conn *pgx.Conn) error {
		return conn.QueryRow(ctx, `select
			exists (select 1 from information_schema.columns where table_schema = current_schema()
				and table_name = 'task_agent_launches' and column_name = 'sandbox_worktree'),
			exists (select 1 from schema_version where version = $1)`, int64(version)).Scan(&column, &recorded)
	})
	if err != nil || column || recorded {
		t.Fatalf("way back left column=%t version=%t, err=%v", column, recorded, err)
	}
}

func TestAnIncompleteManifestDoesNotLoad(t *testing.T) {
	t.Parallel()
	const digest = `"0000000000000000000000000000000000000000000000000000000000000000"`
	for name, c := range map[string]struct{ manifest, says string }{
		"no reason": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","verdict":"no longer needed"}]}`,
			"no reason"},
		"an unknown verdict": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"fine"}]}`,
			"unknown verdict"},
		"a change that its migration does not name": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":"adds"}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed"}]}`,
			"the migration m does not name its change a"},
		"an unknown group": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","match":{"kind":"x"},"migration":"m","reason":"r","verdict":"no longer needed"}]}`,
			"which is no group of t"},
		"a hold without the evidence that it needs": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"hold"}]}`,
			"must name the evidence that it needs"},
		"a change without its two values": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"changed","columns":["c"],"migration":"m","reason":"r","verdict":"no longer needed"}]}`,
			"from which value to which value"},
		"a row kept nowhere": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"kept elsewhere"}]}`,
			"not where the store then holds it"},
		"an entry that rests on nothing": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed"}]}`,
			"lets its rows go and rests on nothing"},
		"an entry that rests on rows without a condition": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed","basis":"rows"}]}`,
			"must have a condition that they meet"},
		"an entry that cites no decision": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed","basis":"decision"}]}`,
			"must cite the decision on which it rests"},
		"an entry that cites no source": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"no longer needed","basis":"source"}]}`,
			"must cite the source on which it rests"},
		"a hold that rests on a decision": {`{"migrations":[{"name":"m","sha256":` + digest + `,"effect":["a"]}],"changes":[{"id":"a","table":"t","difference":"deleted","migration":"m","reason":"r","verdict":"hold","evidence":"e","basis":"decision","cites":"c"}]}`,
			"holds its rows, so it rests on nothing"},
		"an unread kind that does not hold": {`{"unread":[{"name":"k","reason":"r","verdict":"no longer needed"}]}`, "the unread entry k does not hold"},
		"an unknown field":                  {`{"migration":[]}`, "unknown field"},
		"a protected class without a line":  {`{}`, "no line says which rows are the pauses"},
		"a protected class in a table that another one takes over": {`{"maps":{"tables":{"project_pauses":"pauses"}},"classes":[{"name":"pauses","table":"project_pauses","where":"true","source":"s","control":{}}]}`,
			"the pauses are in project_pauses, which another table takes over"},
		"a protected class without a control row": {`{"classes":[{"name":"pauses","table":"project_pauses","where":"true","source":"s"}]}`,
			"lacks its name, table, condition, source or control row"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadManifest([]byte(c.manifest)); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("error %v; want one that says %q", err, c.says)
			}
		})
	}
}
