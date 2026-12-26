package main

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestConcurrentDropUsesTheExactQualifiedTarget(t *testing.T) {
	for _, row := range []struct {
		name   string
		absent bool
	}{
		{"absent_namesake", true},
		{"existing_quoted_target", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			const index = `"Drop.Schema"."1.index""part"`
			const namesake = `"1.index""part"`
			const table = `"Drop.Schema"."Table.Name"`
			setup := `create schema "Drop.Schema";
				create table ` + table + `(id int);
				create index ` + namesake + ` on messages(body);`
			if !row.absent {
				setup += `create index ` + namesake + ` on ` + table + `(id);`
			}
			sql := "-- pgmigrate:non-transactional\n" + "drop index concurrently if exists " + index + ";\n"
			judging := startAdded(t, "20261207170000_drop_qualified_index.up.sql", sql, setup)
			t.Parallel()
			ctx := judgingContext(t)
			result, c, applied, added := judging.finish(t)
			if !result.Report.passed() {
				t.Fatalf("the qualified concurrent drop does not pass: %+v", result.Report)
			}
			if row.absent {
				if len(result.Runs) != 1 || result.Runs[0].Options.Kind != "discovery" || len(result.Selection.Kept) != 0 {
					t.Errorf("an absent target made holder runs or selected tables: runs %+v, selection %+v", result.Runs, result.Selection)
				}
			} else {
				proof := provenRetry(t, result, wantProof{relation: table, kind: "r", holders: []string{holdRead, holdWrite}, phase: phaseConcurrentDrop, bound: proofIndexBuildTimeout,
					logged: milliseconds(proofIndexBuildTimeout), indexBuildTimeout: proofIndexBuildTimeout})
				for _, audit := range proof.Audit {
					if audit.LockType == "index target" {
						t.Errorf("a drop used a CREATE INDEX audit: %+v", audit)
					}
				}
			}
			conn, err := c.server.connect(ctx, applied)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			recorded := added.RecordedIdentity()
			var absent, namesakePresent bool
			var complete int
			if err := conn.QueryRow(ctx, `select to_regclass($1) is null, to_regclass($2) is not null,
				(select count(*) from `+versionTable+` where version = $3 and name = $4 and checksum = $5
					and applied_checksum = $6 and applied_at is not null)`,
				index, namesake, added.Version, recorded.Name, recorded.Checksum, added.Checksum).Scan(&absent, &namesakePresent, &complete); err != nil {
				t.Fatal(err)
			}
			if !absent || !namesakePresent || complete != 1 {
				t.Errorf("qualified target absent=%t, public namesake present=%t, complete version rows=%d; want true, true, 1", absent, namesakePresent, complete)
			}
		})
	}
	t.Parallel()
}

func TestConcurrentDropLogUsesItsInvocationBound(t *testing.T) {
	t.Parallel()
	const migration = "20261207180000_drop_index.up.sql"
	reason := (&pgmigrate.LockTimeoutError{
		Migration: migration, NonTransactional: true, Drop: true, Timeout: time.Second,
	}).Error()
	line, err := json.Marshal(map[string]any{
		"migration": migration, "attempt": 1, "lock_timeout": "1000ms", "reason": reason,
		"phase": phaseConcurrentDrop,
	})
	if err != nil {
		t.Fatal(err)
	}
	attempts, final, completionError := readChildLog(string(line))
	if len(attempts) != 1 || attempts[0].Phase != phaseConcurrentDrop || attempts[0].Reason != reason || final != "" || completionError != "" {
		t.Fatalf("concurrent-drop log = %+v, final %q; want the runner's error in its concurrent-drop phase", attempts, final)
	}
	target := &target{
		Migration:  pgmigrate.Migration{Name: migration, NonTransactional: true},
		Statements: []pgmigrate.StatementLock{statementOf("drop index concurrently if exists things_idx", "things", "ShareUpdateExclusiveLock", pgmigrate.IndexBuildLockTimeout)},
	}
	retry := readRetry(target, runOptions{Relation: relationInfo{Name: "things"}}, childRun{Attempts: attempts, Exit: 1})
	if !slices.Equal(retry.Phases, []string{phaseConcurrentDrop}) || len(retry.Bounds) != 1 ||
		!retry.Bounds[0].Known || retry.Bounds[0].Bound != time.Second || !slices.Equal(retry.RunnerLogged, []string{"1000ms"}) {
		t.Errorf("concurrent-drop evidence = %+v; want the logged invocation's one second, not the static five minutes", retry)
	}
}

func TestAbsentConcurrentDropStillRunsItsEventTriggerEffects(t *testing.T) {
	const target = "missing_trigger_target"
	setup := `create function absent_drop_effect() returns event_trigger language plpgsql as $effect$
		begin
			insert into things(kind) values ('absent drop effect');
			create table if not exists drop_effect_created(id int);
		end $effect$;
		create event trigger absent_drop_effect on ddl_command_start when tag in ('DROP INDEX')
			execute function absent_drop_effect();`
	sql := "-- pgmigrate:non-transactional\ndrop index concurrently if exists " + target + ";\n"
	judging := startAdded(t, "20261207190000_absent_drop_effect.up.sql", sql, setup)
	t.Parallel()
	ctx := judgingContext(t)
	result, c, applied, added := judging.finish(t)
	if !result.Report.passed() {
		t.Fatalf("the absent-target statement's effects do not pass: %+v", result.Report)
	}
	kinds := map[string]bool{}
	for _, run := range result.Runs {
		if run.Options.Relation.Name == "things" {
			kinds[run.Options.Kind] = true
		}
	}
	if !kinds["holder"] || !kinds["unheld"] {
		t.Errorf("the event trigger's table got runs %v; want holder and unheld", kinds)
	}
	provenRetry(t, result, wantProof{relation: "things", kind: "r", holders: []string{holdAccessExclusive}, phase: phaseConcurrentDrop, bound: proofIndexBuildTimeout,
		logged: milliseconds(proofIndexBuildTimeout), indexBuildTimeout: proofIndexBuildTimeout})
	conn, err := c.server.connect(ctx, applied)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	recorded := added.RecordedIdentity()
	var absent, created bool
	var effects, complete int
	if err := conn.QueryRow(ctx, `select to_regclass($1) is null, to_regclass('drop_effect_created') is not null,
		(select count(*) from things where kind = 'absent drop effect'),
		(select count(*) from `+versionTable+` where version = $2 and name = $3 and checksum = $4
			and applied_checksum = $5 and applied_at is not null)`,
		target, added.Version, recorded.Name, recorded.Checksum, added.Checksum).Scan(&absent, &created, &effects, &complete); err != nil {
		t.Fatal(err)
	}
	if !absent || !created || effects != 1 || complete != 1 {
		t.Errorf("target absent=%t, trigger-created table=%t, effect rows=%d, complete version rows=%d; want true, true, 1, 1", absent, created, effects, complete)
	}
}

func TestEachTouchedTableGetsAHolderRunAndAnUnheldRun(t *testing.T) {
	judging := startAdded(t, "20261207120000_touches.up.sql", `set local lock_timeout = '500ms';
create index things_kind on things (kind);
create index table_no_code_names_note on table_no_code_names (note);
create table made (id bigint);
alter table made add column note text;
`, "create table table_no_code_names (id bigint primary key, note text);\n")
	t.Parallel()
	result, _, _, _ := judging.finish(t)
	if len(result.Report.Failures) > 0 {
		t.Fatalf("the migration's runs failed: %v", result.Report.Failures)
	}
	touched := []string{"table_no_code_names", "things"}
	if got := slices.Sorted(maps.Keys(result.Selection.names())); !slices.Equal(got, touched) {
		t.Fatalf("sessions are on %v, want %v", got, touched)
	}
	runs := map[string][]runResult{}
	for _, run := range result.Runs {
		runs[run.Options.label()] = append(runs[run.Options.label()], run)
	}
	for _, name := range touched {
		holder, unheld := runs["holder "+name], runs["unheld "+name]
		if len(holder) != 1 || len(unheld) != 1 {
			t.Errorf("%s has %d holder runs and %d unheld runs, want one of each", name, len(holder), len(unheld))
			continue
		}
		if o := holder[0].Options; !slices.Equal(o.Holders, []string{holdRead, holdWrite}) || !o.Probes || o.Policy != releaseAfterAttempt {
			t.Errorf("%s's holder run had holders %v, probes %t and policy %v; want a reader and a writer until the first attempt is over, and probes", name, o.Holders, o.Probes, o.Policy)
		}
		if waits := waitedFor(&holder[0], name, "ShareLock"); waits == 0 {
			t.Errorf("the migration did not wait for SHARE on %s behind its sessions: %+v", name, holder[0].Transactions)
		}
		if o := unheld[0].Options; len(o.Holders) != 0 || !o.Probes {
			t.Errorf("%s's unheld run had holders %v and probes %t; want no holder, and probes", name, o.Holders, o.Probes)
		}
	}
	if want := []string{"discovery", "holder table_no_code_names", "holder things", "retry proof table_no_code_names", "unheld table_no_code_names", "unheld things"}; !slices.Equal(slices.Sorted(maps.Keys(runs)), want) {
		t.Errorf("the runs are %v, want %v", slices.Sorted(maps.Keys(runs)), want)
	}
}
