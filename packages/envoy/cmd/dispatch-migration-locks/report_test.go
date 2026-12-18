package main

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// reportFieldInventory is every verdict field of a report, the rule its lines name, and a
// judgement on which that rule alone fails. A verdict field added to report with no row here fails
// TestEveryRuleHasAVerdictInEveryReport by its name, so no rule is reported without a behavior
// that shows it failing. A field may have more rows, each a named way its rule alone fails.
var reportFieldInventory = []struct {
	name, field, rule string
	failing           func() judgement
}{
	{"OneTable", "OneTable", ruleOneTable, func() judgement {
		j := passingJudgement()
		j.Kept["others"] = true
		j.Statements = append(j.Statements, statementOf("create trigger others_t after insert on others for each row execute function f()", "others", "ShareRowExclusiveLock", 500*time.Millisecond))
		j.Transactions[0].Locks = append(j.Transactions[0].Locks, grantedLock("others", "ShareRowExclusiveLock", 100*time.Millisecond))
		return j
	}},
	{"EveryPageList", "EveryPageList", ruleEveryPageList, func() judgement {
		j := passingJudgement()
		j.Kept = map[string]bool{"messages": true}
		j.Statements = []pgmigrate.StatementLock{statementOf("alter table messages add column c text", "messages", "AccessExclusiveLock", 500*time.Millisecond)}
		j.Transactions[0].Locks = []observedLock{grantedLock("messages", "AccessExclusiveLock", 100*time.Millisecond)}
		for i := range j.Probes {
			j.Probes[i].Relation = "messages"
		}
		return j
	}},
	{"ReadProbe", "ReadProbe", ruleReadProbe, func() judgement {
		j := passingJudgement()
		j.Probes[0].Took = 1200 * time.Millisecond
		return j
	}},
	{"HoldTimer", "HoldTimer", ruleHoldTimer, func() judgement {
		j := passingJudgement()
		j.Transactions[0].Locks[0].Hold = 900 * time.Millisecond
		return j
	}},
	{"WriteBound", "WriteBound", ruleWriteBound, func() judgement {
		j := passingJudgement()
		j.Statements[0].Requests[0].Timeout = pgmigrate.EffectiveLockTimeout{Known: true, Duration: pgmigrate.LockTimeout}
		return j
	}},
	// The first ACCESS EXCLUSIVE on things is bounded at 500 ms and released by the rollback to
	// its savepoint; the second, of the same relation and mode, runs with lock_timeout 0.
	{"WriteBound_later_same_mode_request_unbounded", "WriteBound", ruleWriteBound, func() judgement {
		j := passingJudgement()
		unbounded := statementOf("lock table things in access exclusive mode", "things", "AccessExclusiveLock", 0)
		j.Statements = []pgmigrate.StatementLock{
			statementOf("lock table things in access exclusive mode", "things", "AccessExclusiveLock", 500*time.Millisecond),
			{Text: "rollback to savepoint before_lock", Timeout: pgmigrate.EffectiveLockTimeout{Known: true, Duration: 500 * time.Millisecond}},
			{Text: "set local lock_timeout = 0", Timeout: pgmigrate.EffectiveLockTimeout{Known: true}},
			unbounded,
		}
		return j
	}},
}

// passingJudgement is one migration inside all four rules: ACCESS EXCLUSIVE on a table outside
// the every-page list under a 500 ms bound, held 100 ms, with probes that waited 100 ms.
func passingJudgement() judgement {
	return judgement{
		Migration:     "20261207190000_things_column.up.sql",
		Statements:    []pgmigrate.StatementLock{statementOf("alter table things add column c text", "things", "AccessExclusiveLock", 500*time.Millisecond)},
		RunnerTimeout: pgmigrate.LockTimeout,
		Kept:          map[string]bool{"things": true},
		List:          everyPageList{"messages": {Relation: "messages", Source: "test"}},
		Transactions: []observedTransaction{{Run: "unheld things", PID: 7, Transaction: "3/14", Committed: true,
			End:   time.Date(2026, 12, 7, 19, 0, 1, 0, time.UTC),
			Locks: []observedLock{grantedLock("things", "AccessExclusiveLock", 100*time.Millisecond)},
		}},
		Probes: []probeResult{
			{Run: "unheld things", Relation: "things", Kind: holdRead, Trigger: "granted", LockTimeout: 2 * time.Second, Took: 100 * time.Millisecond},
			{Run: "unheld things", Relation: "things", Kind: holdWrite, Trigger: "granted", LockTimeout: writeBound, Took: 100 * time.Millisecond},
		},
	}
}

func statementOf(text, relation, mode string, bound time.Duration) pgmigrate.StatementLock {
	timeout := pgmigrate.EffectiveLockTimeout{Known: true, Duration: bound}
	return pgmigrate.StatementLock{Text: text, Timeout: timeout,
		Requests: []pgmigrate.RelationLockRequest{{Relation: relation, Mode: mode, Timeout: timeout}}}
}

func grantedLock(relation, mode string, hold time.Duration) observedLock {
	after := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	return observedLock{Relation: relation, Mode: mode, Granted: true, GrantAfter: after, GrantBy: after.Add(10 * time.Millisecond), Hold: hold, Source: "polls"}
}

// Every report holds five verdicts: one-table, every-page-list, read-probe, hold-timer and
// write-bound, with the read bound's probe and hold timer apart. Each verdict fails alone on a
// judgement that breaks its rule alone, naming the migration, the relation, the lock mode, the rule
// and its remedy; a migration whose run failed for another reason still reports all five, none of
// them passing, beside the failure.
func TestEveryRuleHasAVerdictInEveryReport(t *testing.T) {
	t.Parallel()
	var fields []string
	verdictType, reportType := reflect.TypeFor[verdict](), reflect.TypeFor[report]()
	for i := range reportType.NumField() {
		if field := reportType.Field(i); field.Type == verdictType {
			fields = append(fields, field.Name)
		}
	}
	var inventory []string
	for _, row := range reportFieldInventory {
		inventory = append(inventory, row.field)
	}
	for _, field := range fields {
		if !slices.Contains(inventory, field) {
			t.Errorf("report's verdict field %s has no row in reportFieldInventory: add a judgement on which its rule alone fails", field)
		}
	}
	for _, field := range inventory {
		if !slices.Contains(fields, field) {
			t.Errorf("reportFieldInventory names %s, which is no verdict field of report", field)
		}
	}
	if len(fields) != 5 {
		t.Errorf("report has %d verdict fields %v, want the five of R2's four rules", len(fields), fields)
	}

	// verdicts() is what the summary prints and what passed() reads: each field once, by rule.
	var r report
	listedVerdicts := r.verdicts()
	if len(listedVerdicts) != 5 {
		t.Errorf("verdicts() lists %d verdicts, want exactly five", len(listedVerdicts))
	}
	listed := map[*verdict]string{}
	for _, v := range listedVerdicts {
		if rule, ok := listed[v.Verdict]; ok {
			t.Errorf("verdicts() lists the same verdict more than once, as %q and %q", rule, v.Rule)
		}
		listed[v.Verdict] = v.Rule
	}
	value := reflect.ValueOf(&r).Elem()
	for _, row := range reportFieldInventory {
		field := value.FieldByName(row.field)
		if !field.IsValid() {
			continue
		}
		if rule, ok := listed[field.Addr().Interface().(*verdict)]; !ok || rule != row.rule {
			t.Errorf("verdicts() lists the field %s as %q, want it once as %q", row.field, rule, row.rule)
		}
	}

	passing := judge(passingJudgement())
	if !passing.passed() {
		var out bytes.Buffer
		passing.write(&out)
		t.Fatalf("the passing judgement did not pass:\n%s", out.String())
	}

	for _, row := range reportFieldInventory {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			j := row.failing()
			got := judge(j)
			var out bytes.Buffer
			got.write(&out)
			for _, v := range got.verdicts() {
				if v.Rule == row.rule {
					if v.Verdict.passed() || len(v.Verdict.Failures) == 0 {
						t.Errorf("%s passed on the judgement that breaks it:\n%s", v.Rule, out.String())
					}
					continue
				}
				if !v.Verdict.passed() {
					t.Errorf("%s failed on the judgement that breaks only %s:\n%s", v.Rule, row.rule, out.String())
				}
			}
			var failure string
			for line := range strings.SplitSeq(out.String(), "\n") {
				if strings.HasPrefix(line, "failure "+j.Migration+" "+row.rule+": ") {
					failure = line
				}
			}
			if failure == "" {
				t.Fatalf("no failure line names %s and %s:\n%s", j.Migration, row.rule, out.String())
			}
			v := ruleOf(&got, row.rule)
			d := v.Failures[0]
			for _, want := range []string{d.Relation, d.Mode, remedy(row.rule)} {
				if want == "" || !strings.Contains(failure, want) {
					t.Errorf("the failure line %q does not name %q", failure, want)
				}
			}
			if d.Relation == "" || d.Mode == "" {
				t.Errorf("the failure names relation %q and mode %q, want both", d.Relation, d.Mode)
			}
		})
	}
	if !strings.Contains(remedy(ruleWriteBound), "set local lock_timeout = '500ms'") {
		t.Errorf("the write bound's remedy %q does not name set local lock_timeout = '500ms'", remedy(ruleWriteBound))
	}
	if remedy(ruleOneTable) != remedy(ruleEveryPageList) || remedy(ruleOneTable) != remedy(ruleReadProbe) || remedy(ruleOneTable) != remedy(ruleHoldTimer) || remedy(ruleOneTable) == remedy(ruleWriteBound) {
		t.Errorf("the other three rules share one remedy apart from the write bound's: %q, %q, %q, %q", remedy(ruleOneTable), remedy(ruleEveryPageList), remedy(ruleReadProbe), remedy(ruleHoldTimer))
	}

	// A run that failed for another reason leaves no verdict passing and no verdict out.
	failed := passingJudgement()
	failed.Failures = []string{"the migration failed for another reason than a lock wait: ERROR: column \"nope\" does not exist (SQLSTATE 42703)"}
	failed.Transactions, failed.Probes = nil, nil
	got := judge(failed)
	var out bytes.Buffer
	got.write(&out)
	if got.passed() {
		t.Errorf("a report whose run failed passed:\n%s", out.String())
	}
	for _, v := range got.verdicts() {
		if v.Verdict.passed() {
			t.Errorf("%s passed although the run that gathers its evidence failed:\n%s", v.Rule, out.String())
		}
		if !strings.Contains(out.String(), "verdict "+failed.Migration+" "+v.Rule+": ") {
			t.Errorf("the failed run's report has no %s verdict:\n%s", v.Rule, out.String())
		}
	}
	if !strings.Contains(out.String(), "failure "+failed.Migration+": "+failed.Failures[0]) {
		t.Errorf("the failed run's report does not name its failure:\n%s", out.String())
	}
}

func ruleOf(r *report, rule string) *verdict {
	for _, v := range r.verdicts() {
		if v.Rule == rule {
			return v.Verdict
		}
	}
	return nil
}

// Empty tables cannot supply observations of row-trigger or cascade effects. The typed
// evidence must still reject these transactions, without restoring inventory-only FK paths.
func TestEmptyTablesRetainStaticRowEffects(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, testdb.DatabaseOn(t, serverURL(t), "", "empty_row_effects"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	if _, err := conn.Exec(ctx, `
		create table empty_source(id int primary key, note text);
		create table empty_child(id int references empty_source on update cascade);
		create table empty_audit(id int);
		create table empty_sink(id int);
		create function empty_child_effect() returns trigger language plpgsql as $$
			begin insert into empty_audit values(new.id); return new; end $$;
		create trigger empty_child_effect after update on empty_child for each row execute function empty_child_effect();
		create function empty_source_effect() returns trigger language plpgsql as $$
			begin insert into empty_sink values(new.id); return new; end $$;
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, setup, sql string
		rows, unobserved []string
	}{
		{"direct_updates", "", `update empty_source set note='filled'; update empty_sink set id=id`,
			[]string{"empty_sink", "empty_source"}, []string{"empty_audit", "empty_child"}},
		{"prior_nonkey_updates", `create table empty_referencing(id int references empty_source, note text)`,
			`update empty_referencing set note='first'; update public.empty_referencing set note='second'`,
			[]string{"empty_referencing", "empty_source"}, []string{"empty_source"}},
		{"cascade_and_trigger", "", `update empty_source set id=id+1`,
			[]string{"empty_audit", "empty_child", "empty_source"}, []string{"empty_audit", "empty_child"}},
		{"source_trigger", `create trigger empty_source_effect after update on empty_source for each row execute function empty_source_effect()`,
			`update empty_source set note='filled'`,
			[]string{"empty_audit", "empty_child", "empty_sink", "empty_source"}, []string{"empty_audit", "empty_child", "empty_sink"}},
		{"row_locks", "", `select s.id from empty_source s join empty_sink k on k.id=s.id for share of s,k`,
			[]string{"empty_sink", "empty_source"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if tc.setup != "" {
				if _, err := tx.Exec(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			statements, err := pgmigrate.StatementLocks(ctx, tx, tc.sql, pgmigrate.LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			j := judgement{Statements: statements, Kept: map[string]bool{
				"empty_source": true, "empty_child": true, "empty_referencing": true, "empty_audit": true, "empty_sink": true,
			}}
			if got := j.staticRowTables(); !slices.Equal(got, tc.rows) {
				t.Errorf("static row tables = %v, want %v", got, tc.rows)
			}
			if v := j.oneTable(); v.passed() {
				t.Errorf("empty-table static row effects passed the one-table rule: %+v", v)
			}
			if _, err := tx.Exec(ctx, tc.sql); err != nil {
				t.Fatal(err)
			}
			locks, err := tx.Query(ctx, `select c.relname::text, l.mode from pg_locks l
				join pg_class c on c.oid=l.relation where l.pid=pg_backend_pid() and l.granted
				and c.relname=any($1::text[])`, []string{"empty_source", "empty_child", "empty_referencing", "empty_audit", "empty_sink"})
			if err != nil {
				t.Fatal(err)
			}
			observed, err := pgx.CollectRows(locks, func(row pgx.CollectableRow) (observedLock, error) {
				lock := observedLock{Granted: true}
				err := row.Scan(&lock.Relation, &lock.Mode)
				return lock, err
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.unobserved {
				if slices.ContainsFunc(observed, func(lock observedLock) bool { return lock.Relation == name && locksRows(lock.Mode) }) {
					t.Errorf("empty-table setup unexpectedly observed row effects on %s: %+v", name, observed)
				}
			}
		})
	}
}
