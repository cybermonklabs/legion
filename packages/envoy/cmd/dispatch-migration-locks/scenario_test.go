package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Every existing table that a migration touches gets a reader and a writer session until its first
// attempt is over, in a run of its own, and a run with no session. No code names the table
// table_no_code_names. The table that the migration makes gets neither.
func TestEachTouchedTableGetsAHolderRunAndAnUnheldRun(t *testing.T) {
	t.Parallel()
	result, _, _, _ := judgeAdded(t, "20261207120000_touches.up.sql", `set local lock_timeout = '500ms';
create index things_kind on things (kind);
create index table_no_code_names_note on table_no_code_names (note);
create table made (id bigint);
alter table made add column note text;
`, "create table table_no_code_names (id bigint primary key, note text);\n")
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

func TestConcurrentDropUsesTheExactQualifiedTarget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		absent bool
	}{
		{"absent_namesake", true},
		{"existing_quoted_target", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := judgingContext(t)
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
			result, c, applied, added := judgeAdded(t, "20261207170000_drop_qualified_index.up.sql", sql, setup)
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
}

func TestConcurrentDropLogUsesItsInvocationBound(t *testing.T) {
	t.Parallel()
	const migration = "20261207180000_drop_index.up.sql"
	reason := (&pgmigrate.LockTimeoutError{
		Migration: migration, NonTransactional: true, Drop: true, Timeout: time.Second,
	}).Error()
	line, err := json.Marshal(map[string]any{
		"migration": migration, "attempt": 1, "lock_timeout": "1000ms", "reason": reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	attempts, final := readChildLog(string(line))
	if len(attempts) != 1 || attempts[0].Phase != phaseConcurrentDrop || attempts[0].Reason != reason || final != "" {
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
	t.Parallel()
	ctx := judgingContext(t)
	const target = "missing_trigger_target"
	setup := `create function absent_drop_effect() returns event_trigger language plpgsql as $effect$
		begin
			insert into things(kind) values ('absent drop effect');
			create table if not exists drop_effect_created(id int);
		end $effect$;
		create event trigger absent_drop_effect on ddl_command_start when tag in ('DROP INDEX')
			execute function absent_drop_effect();`
	sql := "-- pgmigrate:non-transactional\ndrop index concurrently if exists " + target + ";\n"
	result, c, applied, added := judgeAdded(t, "20261207190000_absent_drop_effect.up.sql", sql, setup)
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

// A migration's own effect on an unowned sequence (nextval) or on a materialized view of a
// constant (a read of it) can wait: a session whose transaction stays open, and may roll back,
// can hold a lock on that relation that conflicts with the effect's. So the runner's bounded retry
// is proven on that exact relation, never on a table, which a constant's materialized view does not
// read: a holder on it keeps every budget-permitted attempt waiting for the effect's own lock there
// until each times out, the child exits non-zero, and once the holder is released a fresh child on
// that same database completes. Every safety rule passes, and the progressing schema records the
// version once, with the sequence or materialized view still in place.
//
//   - transactional_sequence, transactional_matview: the migration's SQL calls nextval on the
//     sequence or selects from the materialized view, so the attempts time out in the
//     migration-SQL phase under the runner's own 5 s, which the migration does not replace.
//   - absent_drop_sequence, absent_drop_matview: a marked DROP INDEX CONCURRENTLY IF EXISTS of an
//     index that does not exist fires a DROP INDEX event trigger with that same effect, so the
//     attempts time out in the concurrent-drop phase under the failed child's one-second bound.
func TestRetryProofBlocksSequenceAndMaterializedViewEffects(t *testing.T) {
	t.Parallel()
	const (
		sequence = "retry_effect_sequence"
		view     = "retry_effect_view"
		missing  = "missing_effect_target"
	)
	createSequence := "create sequence " + sequence + ";\n"
	createView := "create materialized view " + view + " as select 1 as one;\n"
	sequenceEffect := "nextval('" + sequence + "')"
	viewEffect := "one from " + view
	onDrop := func(effect string) string {
		return `create function retry_effect_on_drop() returns event_trigger language plpgsql as $effect$
			begin
				perform ` + effect + `;
			end $effect$;
			create event trigger retry_effect_on_drop on ddl_command_start when tag in ('DROP INDEX')
				execute function retry_effect_on_drop();`
	}
	absentDrop := "-- pgmigrate:non-transactional\ndrop index concurrently if exists " + missing + ";\n"
	sqlLogged := fmt.Sprintf("%dms", pgmigrate.LockTimeout.Milliseconds())
	dropLogged := fmt.Sprintf("%dms", proofIndexBuildTimeout.Milliseconds())
	for _, row := range []struct {
		name, file, setup, sql string
		effect, kind, mode     string
		phase                  string
		bound                  time.Duration
		logged                 string
		indexBuildTimeout      time.Duration
		drop                   bool
	}{
		{
			name:   "transactional_sequence",
			file:   "20261207200000_sequence_effect.up.sql",
			setup:  createSequence,
			sql:    "select " + sequenceEffect + ";\n",
			effect: sequence,
			kind:   "S",
			mode:   "RowExclusiveLock",
			phase:  phaseSQL,
			bound:  pgmigrate.LockTimeout,
			logged: sqlLogged,
		},
		{
			name:   "transactional_matview",
			file:   "20261207210000_matview_effect.up.sql",
			setup:  createView,
			sql:    "select " + viewEffect + ";\n",
			effect: view,
			kind:   "m",
			mode:   "AccessShareLock",
			phase:  phaseSQL,
			bound:  pgmigrate.LockTimeout,
			logged: sqlLogged,
		},
		{
			name:              "absent_drop_sequence",
			file:              "20261207220000_absent_drop_sequence_effect.up.sql",
			setup:             createSequence + onDrop(sequenceEffect),
			sql:               absentDrop,
			effect:            sequence,
			kind:              "S",
			mode:              "RowExclusiveLock",
			phase:             phaseConcurrentDrop,
			bound:             proofIndexBuildTimeout,
			logged:            dropLogged,
			indexBuildTimeout: proofIndexBuildTimeout,
			drop:              true,
		},
		{
			name:              "absent_drop_matview",
			file:              "20261207230000_absent_drop_matview_effect.up.sql",
			setup:             createView + onDrop(viewEffect),
			sql:               absentDrop,
			effect:            view,
			kind:              "m",
			mode:              "AccessShareLock",
			phase:             phaseConcurrentDrop,
			bound:             proofIndexBuildTimeout,
			logged:            dropLogged,
			indexBuildTimeout: proofIndexBuildTimeout,
			drop:              true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := judgingContext(t)
			effectKind := relationInfo{Kind: row.kind}.kindName()
			result, c, applied, added := judgeAdded(t, row.file, row.sql, row.setup)
			if !result.Report.passed() {
				t.Fatalf("the migration whose effect locks the %s %s does not pass: %+v", effectKind, row.effect, result.Report)
			}
			// A sequence takes the writer's nextval, and a materialized view takes no writer. Neither
			// blocks the effect, so the proof's holder is the one lock that does.
			proof := provenRetry(t, result, wantProof{relation: row.effect, kind: row.kind, holders: []string{holdAccessExclusive}, phase: row.phase, bound: row.bound,
				logged: row.logged, indexBuildTimeout: row.indexBuildTimeout})
			if waited := waitedFor(proof, row.effect, row.mode); waited < proof.Retry.Attempts {
				t.Errorf("%d of the proof's transactions were seen waiting for %s on %s, want one for each of the %d distinct attempts: %+v", waited, modeName(row.mode), row.effect, proof.Retry.Attempts, proof.Transactions)
			}
			commit := versionCommit(t, proof, added)
			if !row.drop && !holdsAt(commit, proof.Options.Relation, row.mode) {
				t.Errorf("the fresh child's version transaction holds no %s on %s, the migration's own effect's: %+v", modeName(row.mode), row.effect, commit)
			}

			conn, err := c.server.connect(ctx, applied)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			recorded := added.RecordedIdentity()
			var oid int64
			var kind string
			var targetAbsent bool
			var complete int
			if err := conn.QueryRow(ctx, `select coalesce(to_regclass($1)::oid::bigint, 0),
				coalesce((select relkind::text from pg_class where oid = to_regclass($1)), ''),
				to_regclass($2) is null,
				(select count(*) from `+versionTable+` where version = $3 and name = $4 and checksum = $5
					and applied_checksum = $6 and applied_at is not null)`,
				row.effect, missing, added.Version, recorded.Name, recorded.Checksum, added.Checksum).Scan(&oid, &kind, &targetAbsent, &complete); err != nil {
				t.Fatal(err)
			}
			if oid != int64(proof.Options.Relation.OID) || kind != row.kind || complete != 1 || row.drop && !targetAbsent {
				t.Errorf("the progressing schema holds %s as oid %d of kind %q, %d complete version rows, absent target %s %t; want the proof's oid %d of kind %q, one complete row and, for the drop, no target",
					row.effect, oid, kind, complete, missing, targetAbsent, proof.Options.Relation.OID, row.kind)
			}
			if kind == "S" {
				var last int64
				var called bool
				if err := conn.QueryRow(ctx, "select last_value, is_called from "+sequence).Scan(&last, &called); err != nil {
					t.Fatal(err)
				}
				if last != 1 || !called {
					t.Errorf("%s holds last_value %d, is_called %t; want the progressing schema's one nextval: 1, true", sequence, last, called)
				}
			}
		})
	}
}
