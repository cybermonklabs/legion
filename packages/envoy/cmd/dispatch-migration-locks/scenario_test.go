package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The kept-table run inventory: every relation the selector keeps gets exactly one holder run,
// whose reader and writer hold their locks through every attempt of a fresh child, with probes,
// and exactly one unheld run, a fresh child with probes and no holder; a touched relation the
// release does not reach gets neither. A kept relation missing a run of either kind fails by name.
// Here the migration takes SHARE on things and people, both of which the release's code reaches,
// and ACCESS EXCLUSIVE on gadgets, which only the head's first migration created.
func TestEachKeptTableGetsAHolderRunAndAnUnheldRun(t *testing.T) {
	// Not parallel: the runs hold locks and time waits in real time.
	ctx := testwait.Context(t)
	r, _ := releaseFixture(t,
		files(migration("20261207110000_gadgets.up.sql"), "create table gadgets (id bigserial primary key, name text);\n"),
		files(migration("20261207120000_kind_indexes.up.sql"), "set local lock_timeout = '500ms';\ncreate index things_kind on things (kind);\ncreate index people_kind on people (member_kind);\nalter table gadgets add column note text;\n"),
	)
	ch, err := readChange(ctx, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Added) != 2 {
		t.Fatalf("the fixture adds %d migrations, want 2", len(ch.Added))
	}
	var out bytes.Buffer
	c := testChecker(t, r.dir, &out)
	release, _, err := resolveRelease(ctx, ch.Root)
	if err != nil {
		t.Fatal(err)
	}
	if c.release, err = readReleaseSource(ctx, ch.Root, release); err != nil {
		t.Fatal(err)
	}
	set, migrations, err := readBaseSet(ctx, ch.Root, ch.Base)
	if err != nil {
		t.Fatal(err)
	}
	template, err := c.buildBase(ctx, ch.Base, set, migrations)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	sets := make([]string, len(ch.Added))
	progress := maps.Clone(set)
	for i, m := range ch.Added {
		progress["migrations/"+m.Name] = &fstest.MapFile{Data: []byte(m.SQL)}
		if sets[i], err = writeSet(c.scratch, fmt.Sprintf("set-%d", i+1), progress); err != nil {
			t.Fatal(err)
		}
	}
	if applied, err := c.applyOnce(ctx, template, sets[0], "progress"); err != nil || applied.Exit != 0 {
		t.Fatalf("apply the first added migration to the progressing schema: %v %s", err, applied.Error)
	}

	result := c.judgeMigration(ctx, &target{Migration: ch.Added[1], Set: sets[1], Template: template})
	var report bytes.Buffer
	result.Report.write(&report)
	t.Logf("report:\n%s", report.String())
	if len(result.Report.Failures) > 0 {
		t.Fatalf("the migration's runs failed: %v", result.Report.Failures)
	}
	var kept []string
	for _, k := range result.Selection.Kept {
		kept = append(kept, k.Info.Name)
	}
	if want := []string{"people", "things"}; !slices.Equal(kept, want) {
		t.Fatalf("kept %v, want %v (gadgets is touched, and the release's code does not reach it)\n%s", kept, want, report.String())
	}
	runs := map[string][]runResult{}
	for _, run := range result.Runs {
		runs[run.Options.label()] = append(runs[run.Options.label()], run)
	}
	for _, name := range kept {
		holder, unheld := runs["holder "+name], runs["unheld "+name]
		if len(holder) != 1 {
			t.Errorf("kept %s has %d holder runs, want 1", name, len(holder))
		} else if o := holder[0].Options; !slices.Equal(o.Holders, []string{holdRead, holdWrite}) || !o.Probes || o.Policy != releaseAtExit || !holder[0].Retried {
			t.Errorf("kept %s's holder run had holders %v, probes %t, policy %v and retried %t; want a reader and a writer held through every attempt, probes, and a fresh child completing after them",
				name, o.Holders, o.Probes, o.Policy, holder[0].Retried)
		}
		if len(unheld) != 1 {
			t.Errorf("kept %s has %d unheld runs, want 1", name, len(unheld))
		} else if o := unheld[0].Options; len(o.Holders) != 0 || !o.Probes || len(unheld[0].Children) != 1 || unheld[0].Children[0].Exit != 0 {
			t.Errorf("kept %s's unheld run had holders %v, probes %t and children %+v; want no holder, probes and one fresh child that completes", name, o.Holders, o.Probes, unheld[0].Children)
		}
	}
	for label := range runs {
		switch label {
		case "discovery", "holder people", "unheld people", "holder things", "unheld things":
		default:
			t.Errorf("a run %q of no kept relation", label)
		}
	}
	if len(runs["discovery"]) != 1 {
		t.Errorf("%d discovery runs, want 1", len(runs["discovery"]))
	}
	if !result.Applied {
		t.Errorf("the migration did not apply to the progressing schema after its runs")
	}
}

func TestConcurrentDropUsesTheExactQualifiedTarget(t *testing.T) {
	// Not parallel: the existing-target row holds a writer through real retry bounds and pauses.
	for _, row := range []struct {
		name   string
		absent bool
	}{
		{"absent_namesake", true},
		{"existing_quoted_target", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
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
			result, c, template, added := judgeAddedWithSetup(t, files(migration("20261207170000_drop_qualified_index.up.sql"), sql), setup)
			if !result.Report.passed() || !result.Applied {
				var out bytes.Buffer
				result.Report.write(&out)
				t.Fatalf("the qualified concurrent drop did not pass and progress the schema:\n%s", out.String())
			}
			if row.absent {
				if len(result.Runs) != 1 || result.Runs[0].Options.Kind != "discovery" || len(result.Selection.Touched) != 0 {
					t.Errorf("an absent target made holder runs or selected tables: runs %+v, selection %+v", result.Runs, result.Selection)
				}
			} else {
				var proof *runResult
				for i := range result.Runs {
					if result.Runs[i].Options.Kind == "retry proof" {
						proof = &result.Runs[i]
					}
				}
				if proof == nil || !proof.Retried || proof.Options.Relation.Name != table ||
					proof.Retry == nil || !slices.Equal(proof.Retry.Phases, []string{phaseConcurrentDrop}) {
					t.Fatalf("the exact schema target has no completed concurrent-drop retry proof: %+v", proof)
				}
				if len(proof.Retry.Bounds) != 1 || !proof.Retry.Bounds[0].Known || proof.Retry.Bounds[0].Bound != proofIndexBuildTimeout {
					t.Errorf("the qualified drop's invocation bounds = %+v, want the proof's one second", proof.Retry.Bounds)
				}
				for _, audit := range proof.Audit {
					if audit.LockType == "index target" {
						t.Errorf("a drop used a CREATE INDEX audit: %+v", audit)
					}
				}
			}
			conn, err := c.server.connect(ctx, template)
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
	// Not parallel: the retry proof holds a real lock through the runner's bounds and pauses.
	ctx := testwait.Context(t)
	const target = "missing_trigger_target"
	setup := `create function absent_drop_effect() returns event_trigger language plpgsql as $effect$
		begin
			insert into things(kind) values ('absent drop effect');
			create table if not exists drop_effect_created(id int);
		end $effect$;
		create event trigger absent_drop_effect on ddl_command_start when tag in ('DROP INDEX')
			execute function absent_drop_effect();`
	sql := "-- pgmigrate:non-transactional\ndrop index concurrently if exists " + target + ";\n"
	result, c, template, added := judgeAddedWithSetup(t, files(migration("20261207190000_absent_drop_effect.up.sql"), sql), setup)
	if !result.Report.passed() || !result.Applied {
		var out bytes.Buffer
		result.Report.write(&out)
		t.Fatalf("the absent-target statement's effects did not pass and apply:\n%s", out.String())
	}
	if !result.Selection.keptNames()["things"] {
		t.Fatalf("the absent target hid the event trigger's existing table: %+v", result.Selection)
	}
	kinds := map[string]bool{}
	var proof *runResult
	for i := range result.Runs {
		run := &result.Runs[i]
		if run.Options.Relation.Name == "things" {
			kinds[run.Options.Kind] = true
		}
		if run.Options.Kind == "retry proof" {
			proof = run
		}
	}
	if !kinds["holder"] || !kinds["unheld"] || !kinds["retry proof"] {
		t.Errorf("the event trigger's table got runs %v; want holder, unheld and retry proof", kinds)
	}
	if proof == nil || !proof.Retried || len(proof.Failures) != 0 ||
		proof.Options.Relation.Name != "things" || !slices.Equal(proof.Options.Holders, []string{holdAccessExclusive}) {
		t.Fatalf("no successful retry proof blocked the event trigger's own SQL: %+v", proof)
	}
	if proof.Retry == nil || proof.Retry.Attempts != pgmigrate.LockTimeoutAttempts ||
		!slices.Equal(proof.Retry.Phases, []string{phaseConcurrentDrop}) || len(proof.Retry.Bounds) != 1 ||
		!proof.Retry.Bounds[0].Known || proof.Retry.Bounds[0].Bound != proofIndexBuildTimeout {
		t.Errorf("the event trigger's retries = %+v; want all attempts in the concurrent-drop invocation under one second", proof.Retry)
	}
	if len(proof.Children) != 2 || proof.Children[0].Exit == 0 || proof.Children[1].Exit != 0 {
		t.Errorf("the event-trigger proof's children = %+v; want failed attempts, then fresh completion", proof.Children)
	}
	for _, run := range result.Runs {
		for i, child := range run.Children {
			want := time.Duration(0)
			if run.Options.Kind == "retry proof" && i == 0 {
				want = proofIndexBuildTimeout
			}
			if child.IndexBuildTimeout != want {
				t.Errorf("%s child %d set index timeout %s, want %s", run.Options.label(), i, child.IndexBuildTimeout, want)
			}
		}
	}
	conn, err := c.server.connect(ctx, template)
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
// read: a holder on it keeps a fresh child's three attempts waiting for the effect's own lock there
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
	// Not parallel: each row's proof holds a real lock through the runner's bounds and pauses.
	const (
		sequence = "retry_effect_sequence"
		view     = "retry_effect_view"
		missing  = "missing_effect_target"
	)
	createSequence := "create sequence " + sequence + ";\n"
	createView := "create materialized view " + view + " as select 1 as one;\n"
	// Each effect as a migration's SELECT and PL/pgSQL's PERFORM both read it after their keyword.
	sequenceEffect := "nextval('" + sequence + "')"
	viewEffect := "one from " + view
	// onDrop makes a DDL event trigger that runs effect at the start of every DROP INDEX.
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
		// effect is the relation the migration's effect locks, kind its relkind, and mode the lock
		// the effect asks for there, which every failed attempt waits for.
		effect, kind, mode string
		// phase is the phase every attempt times out in, bound its effective lock_timeout, and
		// logged the lock_timeout the runner's log names for each attempt.
		phase  string
		bound  time.Duration
		logged string
		// indexBuildTimeout is the proof's failed child's index build bound, zero for production's.
		indexBuildTimeout time.Duration
		// drop says the migration is the marked concurrent drop of an absent index, which records
		// its version in a transaction of its own, apart from the effect's.
		drop bool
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
			ctx := testwait.Context(t)
			effectKind := relationInfo{Kind: row.kind}.kindName()
			result, c, template, added := judgeAddedWithSetup(t, files(migration(row.file), row.sql), row.setup)
			if !result.Report.passed() || !result.Applied {
				var out bytes.Buffer
				result.Report.write(&out)
				t.Fatalf("the migration whose effect locks the %s %s did not pass and apply:\n%s", effectKind, row.effect, out.String())
			}
			var labels []string
			var proofs []*runResult
			discovery := 0
			for i := range result.Runs {
				run := &result.Runs[i]
				labels = append(labels, run.Options.label())
				if run.Options.Kind == "discovery" {
					discovery++
				}
				if run.Options.ExpectRetries {
					proofs = append(proofs, run)
				}
			}
			if discovery != 1 {
				t.Errorf("%d discovery runs, want 1: runs %v", discovery, labels)
			}
			if len(proofs) != 1 || proofs[0].Options.Relation.Name != row.effect || proofs[0].Options.Relation.Kind != row.kind {
				t.Fatalf("the runs %v hold no one retry proof on the %s %s, the relation the migration's effect locks", labels, effectKind, row.effect)
			}
			proof := proofs[0]
			if len(proof.Options.Holders) == 0 || len(proof.Failures) > 0 || !proof.Retried {
				t.Fatalf("the proof on %s held %v, failed %v, retried %t; want a holder, no failure and a retry", row.effect, proof.Options.Holders, proof.Failures, proof.Retried)
			}
			retry := proof.Retry
			if retry == nil || retry.Relation != row.effect || retry.Attempts != pgmigrate.LockTimeoutAttempts || retry.Exit == 0 || !slices.Equal(retry.Phases, []string{row.phase}) {
				t.Fatalf("the failed child's retry evidence is %+v; want %d attempts held on %s, each timed out in its %s phase, and a non-zero exit", retry, pgmigrate.LockTimeoutAttempts, row.effect, row.phase)
			}
			if !slices.ContainsFunc(retry.Bounds, func(b phaseBound) bool { return b.Phase == row.phase && b.Known && b.Bound == row.bound }) {
				t.Errorf("the attempts' effective bounds are %v, want %s in the %s phase", retry.Bounds, row.bound, row.phase)
			}
			for _, logged := range retry.RunnerLogged {
				if logged != row.logged {
					t.Errorf("the runner's log names lock_timeout %v for the attempts, want %s each", retry.RunnerLogged, row.logged)
					break
				}
			}
			// Each failed attempt is a transaction of its own that the observer saw waiting for the
			// effect's lock on the held relation itself.
			waited := map[string]bool{}
			for _, tx := range proof.Transactions {
				if slices.ContainsFunc(tx.Locks, func(l observedLock) bool {
					return l.Relation == row.effect && l.Mode == row.mode && !l.Granted && l.WaitStart != nil
				}) {
					waited[tx.Transaction] = true
				}
			}
			if len(waited) < pgmigrate.LockTimeoutAttempts {
				t.Errorf("%d of the proof's transactions were seen waiting for %s on %s, want one for each of the %d attempts: %+v", len(waited), modeName(row.mode), row.effect, pgmigrate.LockTimeoutAttempts, proof.Transactions)
			}
			exits := make([]string, len(proof.Children))
			for i, child := range proof.Children {
				exits[i] = fmt.Sprintf("%s exited %d", child.Label, child.Exit)
			}
			if len(proof.Children) != 2 || proof.Children[0].Exit == 0 || proof.Children[1].Exit != 0 {
				t.Fatalf("the proof's children %v; want the failed child, then a fresh child that completed", exits)
			}
			if proof.Children[0].Application == proof.Children[1].Application {
				t.Errorf("the failed child and the fresh child ran as one application, %s; want a fresh process", proof.Children[0].Application)
			}
			for _, run := range result.Runs {
				for i, child := range run.Children {
					want := time.Duration(0)
					if run.Options.ExpectRetries && i == 0 {
						want = row.indexBuildTimeout
					}
					if child.IndexBuildTimeout != want {
						t.Errorf("run %s's child %s set the index build bound %s, want %s: every safety run keeps production's", run.Options.label(), child.Label, child.IndexBuildTimeout, want)
					}
				}
			}
			commits := slices.DeleteFunc(slices.Clone(proof.Audit), func(a auditRow) bool { return a.Version != int64(added.Version) })
			if len(commits) == 0 {
				t.Fatalf("the proof's commit audit read no transaction that recorded version %d", added.Version)
			}
			if commits[0].PID == 0 || slices.ContainsFunc(commits, func(a auditRow) bool { return a.Transaction != commits[0].Transaction }) {
				t.Errorf("the version was recorded by more than the fresh child's one transaction: %+v", commits)
			}
			if !row.drop && !slices.ContainsFunc(commits, func(a auditRow) bool {
				return a.Relation == proof.Options.Relation.OID && a.Mode == row.mode && a.Granted
			}) {
				t.Errorf("the fresh child's version transaction holds no %s on %s, the migration's own effect's: %+v", modeName(row.mode), row.effect, commits)
			}

			conn, err := c.server.connect(ctx, template)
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
