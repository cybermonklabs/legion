package main

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestCatalogIdentityIgnoresDisplaySettings(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "catalog_identity", "select 1;", `create schema other; create table other.messages(id int); create table other.schema_migrations(id int);`)
	ctx := judgingContext(t)
	conn, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	for _, settings := range []string{
		"set quote_all_identifiers=off; set search_path=public,other,pg_catalog",
		"set quote_all_identifiers=on; set search_path=other,public,pg_catalog",
	} {
		if _, err := conn.Exec(ctx, settings); err != nil {
			t.Fatal(err)
		}
		cat, err := readCatalog(ctx, conn)
		if err != nil {
			t.Fatal(err)
		}
		public, other := cat.byName["messages"], cat.byName["other.messages"]
		if public.OID == 0 || other.OID == 0 || public.OID == other.OID {
			t.Fatalf("lost distinct identities: public=%+v other=%+v", public, other)
		}
		for _, row := range []struct {
			name    string
			blocked bool
		}{{"messages", true}, {`"public"."messages"`, true}, {"other.messages", false}} {
			j := judgement{Catalog: cat, List: everyPageList{"messages": {Relation: "messages", Source: "shell"}}, Statements: []pgmigrate.StatementLock{statementOf("lock", row.name, "AccessExclusiveLock", writeBound)}}
			if j.everyPageList().passed() == row.blocked {
				t.Errorf("%s policy identity changed under %s", row.name, settings)
			}
		}
		version := cat.byName[versionTable]
		reduced := []reducedTransaction{{Locks: []reducedLock{{Relation: version.OID, LockType: "relation", Mode: "RowExclusiveLock", Granted: true}, {Relation: cat.byName["other.schema_migrations"].OID, LockType: "relation", Mode: "RowExclusiveLock", Granted: true}}}}
		named := nameTransactions("identity", reduced, cat, nil, nil, 0)
		if len(named) != 1 || len(named[0].Locks) != 1 || named[0].Locks[0].Relation != "other.schema_migrations" {
			t.Fatalf("version bookkeeping identity changed: %+v", named)
		}
		statement, _ := holderStatement(holdRead, public)
		if _, err := conn.Exec(ctx, "begin; "+statement); err != nil {
			t.Fatal(err)
		}
		var held bool
		if err := conn.QueryRow(ctx, `select exists(select from pg_catalog.pg_locks where pid=pg_catalog.pg_backend_pid() and relation=$1::pg_catalog.oid and granted)`, public.OID).Scan(&held); err != nil || !held {
			t.Fatalf("holder redirected: held=%t error=%v", held, err)
		}
		if _, err := conn.Exec(ctx, "rollback"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestComputedTimeoutRefusalSurvivesLaterKnownSet(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, prefix, refusal string
	}{
		{"computed", "select pg_catalog.set_config('lock_timeout','20' || 's',true);", "set_config"},
		{"reset", "reset lock_timeout;", ""},
		{"default", "set local lock_timeout=default;", ""},
		{"discard", "discard plans;", "discard plans"},
		{"known_safe", "set local lock_timeout='100ms';", ""},
		{"allowed_limit", "set local lock_timeout='10s';", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, target := runtimeTarget(t, row.name, row.prefix+" set local lock_timeout='500ms'; create table made(id int);")
			if row.name == "discard" {
				for _, change := range target.Statements[0].TimeoutChanges {
					if change.Explicit {
						t.Fatalf("DISCARD became an explicit timeout assignment: %+v", change)
					}
				}
			}
			g := c.startJudging(judgingContext(t), target)
			c.runTables(judgingContext(t), g)
			result := g.finish()
			if row.refusal != "" {
				if len(result.Runs) != 0 || result.Report.passed() || len(result.Report.Failures) != 1 {
					t.Fatalf("computed timeout was not refused before execution: %+v", result)
				}
				failure := result.Report.Failures[0]
				if !strings.Contains(failure, row.refusal) || !strings.Contains(failure, "lock_timeout") {
					t.Fatalf("refusal lost source identity: %s", failure)
				}
				for _, v := range result.Report.verdicts() {
					if v.Verdict.passed() {
						t.Errorf("unexercised %s passed", v.Rule)
					}
				}
			} else if !result.Report.passed() || len(result.Runs) != 1 {
				t.Fatalf("restored safe input failed: %+v", result)
			}
		})
	}
}

func TestRetryBoundsUseObservedContentionMode(t *testing.T) {
	t.Parallel()
	const name = "attribution.up.sql"
	cat := catalog{byOID: map[uint32]relationInfo{17000: {OID: 17000, Name: "things", Schema: "public", Relname: "things", Kind: "r"}}, byName: map[string]relationInfo{}}
	cat.byName["things"] = cat.byOID[17000]
	target := &target{Migration: pgmigrate.Migration{Name: name}, Catalog: cat, Statements: []pgmigrate.StatementLock{
		statementOf("select from things", "things", "AccessShareLock", 100*time.Millisecond),
		statementOf("update things set kind='x'", "things", "RowExclusiveLock", 300*time.Millisecond),
	}}
	child := childRun{Attempts: []childAttempt{{Key: "migration", Name: name, Attempt: 1, Phase: phaseSQL, LockTimeout: "5s"}}}
	for _, row := range []struct {
		name, mode string
		bound      time.Duration
		known      bool
	}{
		{"read", "AccessShareLock", 100 * time.Millisecond, true},
		{"write", "RowExclusiveLock", 300 * time.Millisecond, true},
		{"unexplained", "ShareLock", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			e := readRetry(target, runOptions{Relation: cat.byName["things"], Holders: []string{holdAccessExclusive}}, child)
			e.Contention = []attemptContention{{Attempt: 1, retryContention: retryContention{Relation: 17000, LockType: "relation", Mode: row.mode}}}
			e.resolveBounds(target)
			if len(e.Bounds) != 1 || e.Bounds[0].Known != row.known || row.known && e.Bounds[0].Bound != row.bound {
				t.Fatalf("wrong observed request bound: %+v", e.Bounds)
			}
			if !row.known && e.boundsKnown() {
				t.Fatal("unexplained contention qualified")
			}
		})
	}
	e := readRetry(target, runOptions{Relation: cat.byName["things"], Holders: []string{holdAccessExclusive}}, child)
	e.Contention = []attemptContention{{Attempt: 1, retryContention: retryContention{Relation: 17000, LockType: "relation", Mode: "AccessShareLock"}}}
	target.Statements = append(target.Statements, statementOf("select id from things", "things", "AccessShareLock", 200*time.Millisecond))
	e.resolveBounds(target)
	if e.boundsKnown() || e.Bounds[0].Known {
		t.Fatalf("indistinguishable same-mode bounds qualified: %+v", e.Bounds)
	}
}

func TestProbeWaitingIndexKeepsPIDAndWindowBoundaries(t *testing.T) {
	t.Parallel()
	at := time.Now()
	p := probes{}
	for _, pid := range []int32{7, 8, 9} {
		p.record(probeRun{pid: pid, start: at, end: at.Add(time.Second)})
	}
	p.record(probeRun{pid: 7, start: at.Add(2 * time.Second), end: at.Add(3 * time.Second)})
	got := p.results([]observation{{Client: at.Add(3 * time.Second), WaitingProbes: []int32{7}}, {Client: at, WaitingProbes: []int32{8}}, {Client: at.Add(time.Second), WaitingProbes: []int32{7}}})
	want := []bool{true, true, false, true}
	for i := range want {
		if got[i].ObservedWaiting != want[i] {
			t.Errorf("probe %d waiting=%t want=%t", i, got[i].ObservedWaiting, want[i])
		}
	}
}

func TestStaticRowsDoNotBecomeObservedModes(t *testing.T) {
	t.Parallel()
	j := judgement{Kept: map[string]bool{"a": true, "b": true}, Statements: []pgmigrate.StatementLock{{RowEffects: pgmigrate.StatementRowEffects{Writes: []string{"a", "b"}}}}, Transactions: []observedTransaction{{Locks: []observedLock{{Relation: "a", Mode: "RowExclusiveLock", Granted: true}}}}}
	v := j.oneTable()
	if v.passed() {
		t.Fatal("static second-table effect passed")
	}
	for _, d := range v.Failures {
		if strings.Contains(d.Mode, "typed") || strings.Contains(d.Mode, "rows") {
			t.Errorf("row evidence became a lock mode: %+v", d)
		}
	}
}

func TestProbeMissingNameNeedsCatalogConfirmedCompletion(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "probe_completion", "select 1;", "create table renamed_probe(id int); create table unrelated_probe(id int);")
	ctx := judgingContext(t)
	conn, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	for _, action := range []string{"rename", "drop", "unrelated", "unplanned", "wrong_destination"} {
		t.Run(action, func(t *testing.T) {
			relation := target.Catalog.byName["renamed_probe"]
			p := probes{ctx: ctx, relation: relation, reader: time.Second}
			p.completion = relationCompletion{planned: true, schema: "public", name: "completed_probe", drop: action == "drop"}
			command := p.command(conn, holdRead)
			if action == "unrelated" || action == "unplanned" {
				p.completion = relationCompletion{}
			}
			switch action {
			case "rename":
				_, err = conn.Exec(ctx, "alter table renamed_probe rename to completed_probe")
			case "unplanned":
				_, err = conn.Exec(ctx, "alter table renamed_probe rename to completed_probe")
			case "wrong_destination":
				_, err = conn.Exec(ctx, "alter table renamed_probe rename to unexpected_probe")
			case "drop":
				_, err = conn.Exec(ctx, "drop table renamed_probe")
			default:
				command.statement = "select from unrelated_missing_probe"
			}
			if err != nil {
				t.Fatal(err)
			}
			_, gotErr := p.probe(conn, command, "queued", transactionKey{}, false)
			results := p.results(nil)
			if len(results) != 1 {
				t.Fatal(results)
			}
			if action == "unrelated" || action == "unplanned" || action == "wrong_destination" {
				var pgErr *pgconn.PgError
				if !errors.As(gotErr, &pgErr) || pgErr.Code != pgerrcode.UndefinedTable || results[0].Err == "" {
					t.Fatalf("unrelated missing relation was excused: %+v %v", results, gotErr)
				}
				if action == "unplanned" {
					_, err = conn.Exec(ctx, "alter table completed_probe rename to renamed_probe")
				}
				if action == "wrong_destination" {
					_, err = conn.Exec(ctx, "alter table unexpected_probe rename to renamed_probe")
				}
				if err != nil {
					t.Fatal(err)
				}
			} else {
				if gotErr != nil || results[0].Err != "" || results[0].Completion == "" {
					t.Fatalf("catalog-confirmed %s failed: %+v %v", action, results, gotErr)
				}
				if action == "rename" {
					_, err = conn.Exec(ctx, "alter table completed_probe rename to renamed_probe")
				} else {
					_, err = conn.Exec(ctx, "create table renamed_probe(id int)")
				}
				if err != nil {
					t.Fatal(err)
				}
				cat, err := readCatalog(ctx, conn)
				if err != nil {
					t.Fatal(err)
				}
				target.Catalog = cat
			}
		})
	}
	j := passingJudgement()
	j.Probes[0].Completion = "renamed"
	j.Probes[0].Took = 2 * time.Second
	if j.readProbe().passed() {
		t.Fatal("rename completion excused excessive reader duration")
	}
	j.Probes[1].Completion = "dropped"
	j.Probes[1].TimedOut = true
	if j.writeBound().passed() {
		t.Fatal("drop completion excused writer timeout")
	}
	var output bytes.Buffer
	judge(j).write(&output)
	if !slices.ContainsFunc(judge(j).ReadProbe.Failures, func(d diagnostic) bool { return d.Relation == "things" }) {
		t.Fatalf("duration failure lost relation: %s", output.String())
	}
}

func TestEarlierRoleDefaultCannotHideLaterProtectedLock(t *testing.T) {
	var out logtest.Buffer
	c := testChecker(t, &out)
	ctx, cancel := context.WithCancel(judgingContext(t))
	t.Cleanup(cancel)
	role := c.server.nextName("role")
	identifier := pgx.Identifier{role}.Sanitize()
	if _, err := c.server.admin.Exec(ctx, "create role "+identifier+" login superuser password 'migration-display-test'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.server.mu.Lock()
		created := slices.Clone(c.server.created)
		c.server.mu.Unlock()
		for _, database := range created {
			if err := c.server.drop(context.WithoutCancel(ctx), database); err != nil {
				t.Errorf("remove isolated role's database: %v", err)
			}
		}
		if _, err := c.server.admin.Exec(context.WithoutCancel(ctx), "drop role "+identifier); err != nil {
			t.Errorf("remove isolated migration role: %v", err)
		}
	})
	loginURL := *c.server.url
	loginURL.User = url.UserPassword(role, "migration-display-test")
	c.server.url = &loginURL
	const defaults = "20261226130000_display_default.up.sql"
	const protected = "20261226130001_protected_lock.up.sql"
	const ordinary = "20261226130002_ordinary_lock.up.sql"
	ch := fixtureChange(t, files(
		defaults, "alter role "+identifier+" set quote_all_identifiers=on;",
		protected, set500+"alter table public.messages add column protected_note text;",
		ordinary, set500+"alter table public.things add column ordinary_note text;",
	))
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
	awaitRetryProof(t, &out, "messages", done)
	awaitRetryProof(t, &out, "things", done)
	t.Parallel()
	<-done
	if err != nil || passed {
		t.Fatalf("protected lock under earlier role default: passed=%t error=%v:\n%s", passed, err, out.String())
	}
	if !strings.Contains(out.String(), "verdict "+protected+" every-page-list: FAIL") {
		t.Fatalf("whole-change policy missed protected messages:\n%s", out.String())
	}
	for _, rule := range []string{ruleOneTable, ruleEveryPageList, ruleReadProbe, ruleHoldTimer, ruleWriteBound} {
		if !strings.Contains(out.String(), "verdict "+ordinary+" "+rule+": pass") {
			t.Errorf("opposite ordinary migration did not pass %s:\n%s", rule, out.String())
		}
	}
	found := false
	c.server.mu.Lock()
	created := slices.Clone(c.server.created)
	c.server.mu.Unlock()
	for _, database := range created {
		login, err := c.server.connect(ctx, database)
		if err != nil {
			t.Fatal(err)
		}
		var quoted string
		err = login.QueryRow(ctx, "select pg_catalog.current_setting('quote_all_identifiers')").Scan(&quoted)
		login.Close(context.WithoutCancel(ctx))
		if err != nil || quoted != "on" {
			t.Fatalf("earlier role default did not reach later sessions: %q %v", quoted, err)
		}
		found = true
		break
	}
	if !found {
		t.Fatal("whole-change setup created no database")
	}
	var setting string
	if err := c.server.admin.QueryRow(ctx, "select pg_catalog.current_setting('quote_all_identifiers')").Scan(&setting); err != nil || setting != "off" {
		t.Fatalf("isolated role default contaminated administrator: setting=%s error=%v", setting, err)
	}
	t.Logf("whole-change report:\n%s", out.String())
}

func TestQueuedProbeAcceptsOnlyCommittedRenameOrDrop(t *testing.T) {
	t.Parallel()
	c, tg := runtimeTarget(t, "queued_completion", "select 1;", "create table queued_rename(id int);")
	ctx := judgingContext(t)
	control, err := c.server.connect(ctx, tg.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close(context.WithoutCancel(ctx))
	for _, action := range []string{"rename", "drop", "rollback"} {
		t.Run(action, func(t *testing.T) {
			cat, err := readCatalog(ctx, control)
			if err != nil {
				t.Fatal(err)
			}
			relation := cat.byName["queued_rename"]
			holder, err := c.server.connect(ctx, tg.Template)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close(context.WithoutCancel(ctx))
			probe, err := c.server.connect(ctx, tg.Template)
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Close(context.WithoutCancel(ctx))
			statement := "alter table queued_rename rename to completed_rename"
			if action == "drop" {
				statement = "drop table queued_rename"
			}
			statements, err := pgmigrate.StatementLocks(ctx, control, statement, writeBound)
			if err != nil {
				t.Fatal(err)
			}
			target := &target{Statements: statements, Catalog: cat}
			completion := target.relationCompletion(relation)
			if !completion.planned || completion.drop != (action == "drop") {
				t.Fatalf("DDL target not tracked: %+v", completion)
			}
			if _, err := holder.Exec(ctx, "begin; "+statement); err != nil {
				t.Fatal(err)
			}
			p := probes{ctx: ctx, relation: relation, reader: 2 * time.Second, completion: completion}
			done := make(chan error, 1)
			go func() {
				_, err := p.probe(probe, p.command(probe, holdRead), "queued", transactionKey{}, false)
				done <- err
			}()
			t.Cleanup(func() { holder.Close(context.WithoutCancel(ctx)); probe.Close(context.WithoutCancel(ctx)) })
			testwait.Until(t, "the reader probe to queue behind the DDL", func() (bool, bool) {
				var waiting bool
				err := control.QueryRow(ctx, "select exists(select from pg_catalog.pg_stat_activity where pid=$1 and "+lockwaittest.WaitingOn("relation")+")", int32(probe.PgConn().PID())).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting
			})
			ending := "commit"
			if action == "rollback" {
				ending = "rollback"
			}
			if _, err := holder.Exec(ctx, ending); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the queued probe's statement and rollback", done); err != nil {
				t.Fatal(err)
			}
			results := p.results(nil)
			if len(results) != 1 || results[0].Err != "" || results[0].TimedOut || (results[0].Completion != "") != (action != "rollback") {
				t.Fatalf("%s queued probe: %+v", action, results)
			}
			switch action {
			case "rename":
				_, err = control.Exec(ctx, "alter table completed_rename rename to queued_rename")
			case "drop":
				_, err = control.Exec(ctx, "create table queued_rename(id int)")
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRetryProofUsesObservedModeWithDifferentTypedBounds(t *testing.T) {
	judging := startAdded(t, "20261226140000_observed_retry_bound.up.sql",
		"set local lock_timeout='100ms'; select id from things; set local lock_timeout='300ms'; update things set kind='filled';", "")
	judging.awaitProof(t, "things")
	t.Parallel()
	result, _, _, _ := judging.finish(t)
	proof := provenRetry(t, result, wantProof{relation: "things", kind: "r", holders: []string{holdAccessExclusive},
		phase: phaseSQL, bound: 100 * time.Millisecond, logged: milliseconds(pgmigrate.LockTimeout)})
	if len(proof.Retry.Bounds) != proof.Retry.Attempts || !proof.Retry.boundsKnown() {
		t.Fatalf("retry qualified without every effective bound: %+v", proof.Retry)
	}
	for _, bound := range proof.Retry.Bounds {
		if bound.Bound != 100*time.Millisecond {
			t.Errorf("later UPDATE's bound replaced observed SELECT: %+v", bound)
		}
	}
	for _, wait := range proof.Retry.Contention {
		if wait.Relation != proof.Options.Relation.OID || wait.Mode != "AccessShareLock" || wait.LockType != "relation" {
			t.Errorf("effective timeout lost actual SELECT contention: %+v", wait)
		}
	}
}
