package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type historical struct {
	path, sha256 string
}

var (
	questionMapOriginal = historical{
		filepath.Join("..", "..", "internal", "dispatch", "store", "storetest", "testdata", "20261203165018_question_map_revisions.e46dcf5c.up.sql"),
		"e1b5d4fa6545e51a61eb16565cb75c40406b4df84f4c60482e45333452618c63",
	}
	sendKeyOriginal = historical{
		filepath.Join("testdata", "controls", "20261204090404_message_send_request_key.8added0b.up.sql"),
		"866ed3e85f5e4d24f7421865c2da887aaa42cd2b9ba2865c82479a184c060804",
	}
	roleGrammarOriginal = historical{
		filepath.Join("testdata", "controls", "20261202192055_check_results_role_grammar.16a30b68.up.sql"),
		"95d87f5fa83077cfb92c29667f34b69cf99f49c3ac999791f067668645c43d65",
	}
)

func (h historical) read(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(h.path)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != h.sha256 {
		t.Fatalf("%s holds sha256:%x, not its capture's sha256:%s (testdata/controls/provenance.md)", h.path, sum, h.sha256)
	}
	return string(data)
}

const controlBaseBefore = 20261203165018

// controlBaseSet is every embedded migration below the question-map migration (controlBaseBefore)
// except the files of the three originals' versions, on which the three original migrations run as
// their authors wrote them (testdata/controls/provenance.md).
func controlBaseSet(t *testing.T) fstest.MapFS {
	t.Helper()
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	originals := map[string]bool{}
	for _, h := range []historical{questionMapOriginal, sendKeyOriginal, roleGrammarOriginal} {
		prefix, _, _ := strings.Cut(filepath.Base(h.path), "_")
		originals[prefix] = true
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		prefix, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			t.Fatalf("the embedded migration file %s names no version: %v", entry.Name(), err)
		}
		if version >= controlBaseBefore || originals[prefix] {
			continue
		}
		data, err := fs.ReadFile(embedded, "migrations/"+entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	return set
}

type controlRun struct {
	kind         string
	relation     string
	holders      []string
	policy       releasePolicy
	releaseAfter time.Duration
}

func holderRun(relation string) controlRun {
	return controlRun{kind: "holder", relation: relation, holders: []string{holdRead, holdWrite}, policy: releaseAfterAttempt}
}

// exhaustedRun keeps its holders until the runner's retry budget, a proof's, ends the run.
func exhaustedRun(relation string, holders ...string) controlRun {
	return controlRun{kind: "holder", relation: relation, holders: holders, policy: releaseAtExit}
}

func releasedAfterWait(relation string, after time.Duration, holders ...string) controlRun {
	return controlRun{kind: "holder", relation: relation, holders: holders, policy: releaseAfterWait, releaseAfter: after}
}

// aloneRun has no probe, whose own time a hold that ends within 5 ms of the writer's bound would
// decide.
func aloneRun(relation string) controlRun {
	return controlRun{kind: "discovery", relation: relation}
}

func unheldRun(relation string) controlRun {
	return controlRun{kind: "unheld", relation: relation}
}

type judged struct {
	report     report
	statements []pgmigrate.StatementLock
	catalog    catalog
	runs       []runResult
	output     string
}

func judgeOn(t *testing.T, c *checker, template, set string, m pgmigrate.Migration, kept []string, runs []controlRun) judged {
	t.Helper()
	ctx := judgingContext(t)
	tg := &target{Migration: m, Set: set, Template: template}
	if err := c.readTarget(ctx, tg); err != nil {
		t.Fatal(err)
	}
	j := judgement{Migration: m.Name, Statements: tg.Statements, RunnerTimeout: c.runnerTimeout, List: c.list, Kept: map[string]bool{}}
	for _, name := range kept {
		j.Kept[name] = true
	}
	got := judged{statements: tg.Statements, catalog: tg.Catalog}
	for _, r := range runs {
		relation, ok := tg.Catalog.byName[r.relation]
		if !ok {
			t.Fatalf("a run of %s is on %s, which the schema does not hold", m.Name, r.relation)
		}
		options := runOptions{Kind: r.kind, Relation: relation, Holders: r.holders, Probes: r.kind != "discovery", Policy: r.policy, ReleaseAfter: r.releaseAfter}
		var made runResult
		if options.keepsHolders() {
			options.RetryBudget = proofBudget(tg)
			made = c.run(ctx, tg, options)
		} else {
			made = c.timedRun(ctx, tg, options)
		}
		got.runs = append(got.runs, made)
		j.Transactions = append(j.Transactions, made.Transactions...)
		j.Probes = append(j.Probes, made.Probes...)
		j.Failures = append(j.Failures, made.Failures...)
		j.Evidence = append(j.Evidence, runLines(made)...)
	}
	got.report = judge(j)
	var out bytes.Buffer
	got.report.write(&out)
	got.output = out.String()
	t.Logf("report:\n%s", got.output)
	return got
}

type controlDiagnostic struct {
	relation, mode string
	detail         []string
}

func (c controlDiagnostic) names(d diagnostic) bool {
	if d.Relation != c.relation || (d.Mode != c.mode && !slices.Contains(strings.Split(d.Mode, ", "), c.mode)) {
		return false
	}
	for _, want := range c.detail {
		if !strings.Contains(d.Detail, want) {
			return false
		}
	}
	return true
}

func checkVerdicts(t *testing.T, got judged, verdicts string, fails map[string][]controlDiagnostic) {
	t.Helper()
	marks := strings.Fields(verdicts)
	rules := got.report.verdicts()
	if len(marks) != len(rules) {
		t.Fatalf("the row gives %d verdicts, want one for each of the report's %d", len(marks), len(rules))
	}
	for _, failure := range got.report.Failures {
		t.Errorf("a run failed for another reason than a rule: %s", failure)
	}
	lines := strings.Split(got.output, "\n")
	for i, v := range rules {
		if marks[i] != "P" && marks[i] != "F" {
			t.Fatalf("the row's verdict %q for %s is neither P nor F", marks[i], v.Rule)
		}
		want := marks[i] == "P"
		if v.Verdict.passed() != want {
			t.Errorf("%s passed %t (judged %t, failures %+v), want %s", v.Rule, v.Verdict.passed(), v.Verdict.Judged, v.Verdict.Failures, marks[i])
		}
		if want {
			continue
		}
		if len(fails[v.Rule]) == 0 {
			t.Errorf("the row names no diagnostic its %s failure must give", v.Rule)
		}
		for _, wanted := range fails[v.Rule] {
			at := slices.IndexFunc(v.Verdict.Failures, wanted.names)
			if at < 0 {
				t.Errorf("no %s failure names %s, %s and %q: %+v", v.Rule, wanted.relation, wanted.mode, wanted.detail, v.Verdict.Failures)
				continue
			}
			d := v.Verdict.Failures[at]
			prefix := "failure " + got.report.Migration + " " + v.Rule + ": " + d.Relation + " " + d.Mode + ": "
			if !slices.ContainsFunc(lines, func(line string) bool {
				return strings.HasPrefix(line, prefix) && strings.HasSuffix(line, "; remedy: "+remedy(v.Rule))
			}) {
				t.Errorf("no line of the summary begins %q and ends with the remedy %q:\n%s", prefix, remedy(v.Rule), got.output)
			}
		}
	}
}

func summaryNames(t *testing.T, got judged, kept ...string) int {
	t.Helper()
	lines := strings.Split(got.output, "\n")
	names := func(tokens ...string) bool {
		return slices.ContainsFunc(lines, func(line string) bool {
			for _, token := range tokens {
				if !strings.Contains(line, token) {
					return false
				}
			}
			return true
		})
	}
	for _, v := range got.report.verdicts() {
		if !names("verdict " + got.report.Migration + " " + v.Rule + ": ") {
			t.Errorf("the summary has no %s verdict of %s:\n%s", v.Rule, got.report.Migration, got.output)
		}
	}
	requests := 0
	for _, s := range got.statements {
		for _, r := range s.Requests {
			if r.Created || !slices.Contains(kept, r.Relation) {
				continue
			}
			requests++
			if !r.Timeout.Known {
				t.Errorf("the request %s %s has no known bound: %s", r.Relation, modeName(r.Mode), r.Timeout.Reason)
				continue
			}
			if !names(r.Relation, modeName(r.Mode), r.Timeout.Duration.String()) {
				t.Errorf("no line of the summary names the request %s %s and its effective bound %s:\n%s", r.Relation, modeName(r.Mode), r.Timeout.Duration, got.output)
			}
		}
	}
	if requests == 0 {
		t.Errorf("the typed reader read no request on %v, so the summary names no lock mode or bound", kept)
	}
	waits := 0
	for _, r := range got.runs {
		for _, tx := range r.Transactions {
			for _, lock := range tx.Locks {
				if !slices.Contains(kept, lock.Relation) {
					continue
				}
				if lock.WaitStart != nil {
					waits++
					if !names(lock.Relation, modeName(lock.Mode), tx.Transaction, clockText(*lock.WaitStart)) {
						t.Errorf("no line of the summary names the wait for %s %s of transaction %s, waitstart %s:\n%s", lock.Relation, modeName(lock.Mode), tx.Transaction, clockText(*lock.WaitStart), got.output)
					}
				}
				if lock.Granted && lockModeRank[lock.Mode] >= lockModeRank["RowShareLock"] &&
					!names(lock.Relation, modeName(lock.Mode), tx.Transaction, clockText(lock.GrantAfter), clockText(lock.GrantBy)) {
					t.Errorf("no line of the summary names the hold of %s %s by transaction %s, granted within [%s, %s]:\n%s", lock.Relation, modeName(lock.Mode), tx.Transaction, clockText(lock.GrantAfter), clockText(lock.GrantBy), got.output)
				}
			}
		}
	}
	return waits
}

func waitedThenGranted(r runResult, relation, mode string) (observedTransaction, observedLock, bool) {
	for _, tx := range r.Transactions {
		for _, lock := range tx.Locks {
			if lock.Relation == relation && lock.Mode == mode && lock.Granted && lock.WaitStart != nil {
				return tx, lock, true
			}
		}
	}
	return observedTransaction{}, observedLock{}, false
}

func committedHolding(r runResult, relation, mode string) (observedTransaction, observedLock, bool) {
	for _, tx := range r.Transactions {
		if !tx.Committed {
			continue
		}
		for _, lock := range tx.Locks {
			if lock.Relation == relation && lock.Mode == mode && lock.Granted {
				return tx, lock, true
			}
		}
	}
	return observedTransaction{}, observedLock{}, false
}

func probesOf(probes []probeResult, transaction, kind, trigger string) []probeResult {
	var of []probeResult
	for _, p := range probes {
		if p.Transaction == transaction && p.Kind == kind && p.Trigger == trigger {
			of = append(of, p)
		}
	}
	return of
}

type controlRow struct {
	name          string
	file          string
	sql           string
	pre           string
	kept          []string
	runs          []controlRun
	runnerTimeout time.Duration
	verdicts      string
	fails         map[string][]controlDiagnostic
	check         func(t *testing.T, got judged)
}

var questionMapTables = []string{"artifact_versions", "artifacts", "asks", "comments", "document_blocks", "graph_nodes", "graph_tuples", "messages", "project_access", "projects"}

const (
	fillTables = `create table control_fill_a (id bigint primary key, note text);
create table control_fill_b (id bigint primary key, note text);
insert into control_fill_a (id) select generate_series(1, 100);
insert into control_fill_b (id) select generate_series(1, 100);
`
	controlNoop = "create function control_noop() returns trigger language plpgsql as $$ begin return null; end $$;\n"
	set500      = "set local lock_timeout = '500ms';\n"
	fkTables    = `create table control_fk_parent (id bigint primary key);
create table control_fk_mid (id bigint primary key, parent_id bigint not null references control_fk_parent (id), note text);
create table control_fk_child (mid_id bigint primary key references control_fk_mid (id) on delete cascade);
insert into control_fk_parent (id) values (1), (2);
insert into control_fk_mid (id, parent_id) select generate_series(1, 100), 1;
insert into control_fk_child (mid_id) select generate_series(1, 100);
`
)

func controlRows(questionMap, sendKey, roleGrammar string) []controlRow {
	roleGrammarRuns := []controlRun{releasedAfterWait("check_results", 200*time.Millisecond, holdRead, holdWrite), unheldRun("check_results")}
	return []controlRow{
		{
			name:     "question_map_original",
			file:     "20261203165018_question_map_revisions.up.sql",
			sql:      questionMap,
			kept:     questionMapTables,
			runs:     []controlRun{unheldRun("artifact_versions")},
			verdicts: "F P P P P",
			fails: map[string][]controlDiagnostic{
				ruleOneTable: {{relation: strings.Join(questionMapTables, ", "), mode: "SHARE ROW EXCLUSIVE"}},
			},
		},
		{
			name:     "two_table_fill",
			file:     "20261207200001_control_two_table_fill.up.sql",
			pre:      fillTables,
			sql:      set500 + "update control_fill_a set note = 'filled' where note is null;\nupdate control_fill_b set note = 'filled' where note is null;\n",
			kept:     []string{"control_fill_a", "control_fill_b"},
			runs:     []controlRun{unheldRun("control_fill_a")},
			verdicts: "F P P P P",
			fails: map[string][]controlDiagnostic{
				ruleOneTable: {{relation: "control_fill_a, control_fill_b", mode: "ROW EXCLUSIVE"}},
			},
		},
		{
			name:     "one_table_fill",
			file:     "20261207200002_control_one_table_fill.up.sql",
			pre:      fillTables,
			sql:      "update control_fill_a set note = 'filled' where note is null;\n",
			kept:     []string{"control_fill_a", versionTable},
			runs:     []controlRun{holderRun("control_fill_a"), unheldRun("control_fill_a")},
			verdicts: "P P P P P",
			check: func(t *testing.T, got judged) {
				summaryNames(t, got, "control_fill_a", versionTable)
				version, ok := got.catalog.byName[versionTable]
				if !ok {
					t.Fatalf("the catalog holds no %s", versionTable)
				}
				for _, r := range got.runs {
					if !slices.ContainsFunc(r.Audit, func(a auditRow) bool { return a.Version != 0 && a.Relation == version.OID }) {
						t.Errorf("run %s's commit audit read no lock of the runner's on %s, so nothing here shows its bookkeeping left out", r.Options.label(), versionTable)
					}
					for _, tx := range r.Transactions {
						for _, lock := range tx.Locks {
							if lock.Relation == versionTable {
								t.Errorf("run %s reads the runner's %s on %s as the migration's: %+v", r.Options.label(), modeName(lock.Mode), versionTable, lock)
							}
						}
					}
					if _, _, ok := committedHolding(r, "control_fill_a", "RowExclusiveLock"); !ok {
						t.Errorf("run %s read no committed transaction writing control_fill_a: %+v", r.Options.label(), r.Transactions)
					}
				}
			},
		},
		{
			name:     "one_table_fill_with_foreign_keys",
			file:     "20261207200015_control_one_table_fill_with_foreign_keys.up.sql",
			pre:      fkTables,
			sql:      set500 + "update control_fk_mid set note = 'filled' where note is null;\n",
			kept:     []string{"control_fk_parent", "control_fk_mid", "control_fk_child"},
			runs:     []controlRun{holderRun("control_fk_mid"), unheldRun("control_fk_mid")},
			verdicts: "P P P P P",
		},
		{
			name:     "one_table_fill_changing_a_foreign_key",
			file:     "20261207200016_control_one_table_fill_changing_a_foreign_key.up.sql",
			pre:      fkTables,
			sql:      set500 + "update control_fk_mid set parent_id = 2 where id <= 10;\n",
			kept:     []string{"control_fk_parent", "control_fk_mid", "control_fk_child"},
			runs:     []controlRun{unheldRun("control_fk_mid")},
			verdicts: "F P P P P",
			fails: map[string][]controlDiagnostic{
				ruleOneTable: {{relation: "control_fk_mid, control_fk_parent", mode: "ROW SHARE"}},
			},
		},
		{
			name: "trigger_writes_second",
			file: "20261207200003_control_trigger_writes_second.up.sql",
			pre: `create table control_source (id bigint primary key, note text);
create table control_sink (source_id bigint not null, note text);
create function control_source_copy() returns trigger language plpgsql as $$ begin insert into control_sink (source_id, note) values (new.id, new.note); return null; end $$;
create trigger control_source_copy after update on control_source for each row execute function control_source_copy();
insert into control_source (id) select generate_series(1, 100);
`,
			sql:      "update control_source set note = 'filled' where note is null;\n",
			kept:     []string{"control_sink", "control_source"},
			runs:     []controlRun{unheldRun("control_source")},
			verdicts: "F P P P P",
			fails: map[string][]controlDiagnostic{
				ruleOneTable: {{relation: "control_sink, control_source", mode: "ROW EXCLUSIVE"}},
			},
		},
		{
			name:     "new_and_existing",
			file:     "20261207200004_control_new_and_existing.up.sql",
			pre:      "create table control_existing (id bigint primary key, note text);\n",
			sql:      set500 + "create table control_new (id bigint primary key, existing_id bigint);\nlock table control_new in access exclusive mode;\nlock table control_existing in access exclusive mode;\n",
			kept:     []string{"control_existing", "control_new"},
			runs:     []controlRun{unheldRun("control_existing")},
			verdicts: "P P P P P",
		},
		{
			name:     "send_key_original",
			file:     "20261204090404_message_send_request_key.up.sql",
			sql:      sendKey,
			kept:     []string{"messages"},
			runs:     []controlRun{unheldRun("messages")},
			verdicts: "P F P P F",
			fails: map[string][]controlDiagnostic{
				ruleEveryPageList: {{relation: "messages", mode: "ACCESS EXCLUSIVE"}},
				ruleWriteBound:    {{relation: "messages", mode: "ACCESS EXCLUSIVE", detail: []string{pgmigrate.LockTimeout.String(), "alter table messages add column send_request_key text"}}},
			},
		},
		{
			name:     "messages_500",
			file:     "20261207200005_control_messages_500.up.sql",
			sql:      set500 + "alter table messages add column control_note text;\n",
			kept:     []string{"messages"},
			runs:     []controlRun{unheldRun("messages")},
			verdicts: "P F P P P",
			fails: map[string][]controlDiagnostic{
				ruleEveryPageList: {{relation: "messages", mode: "ACCESS EXCLUSIVE"}},
			},
		},
		{
			name:     "messages_index",
			file:     "20261207200006_control_messages_index.up.sql",
			pre:      "create index control_messages_author on messages (author);\n",
			sql:      set500 + "drop index control_messages_author;\n",
			kept:     []string{"messages"},
			runs:     []controlRun{unheldRun("messages")},
			verdicts: "P F P P P",
			fails: map[string][]controlDiagnostic{
				ruleEveryPageList: {{relation: "messages", mode: "ACCESS EXCLUSIVE"}},
			},
		},
		{
			name:     "read_sleep_2",
			file:     "20261207200007_control_read_sleep_2.up.sql",
			pre:      "create table control_sleep (id bigint primary key, note text);\n",
			sql:      set500 + "alter table control_sleep add column slept text;\nselect pg_sleep(2);\n",
			kept:     []string{"control_sleep"},
			runs:     []controlRun{unheldRun("control_sleep")},
			verdicts: "P P F F F",
			fails: map[string][]controlDiagnostic{
				ruleReadProbe:  {{relation: "control_sleep", mode: "ACCESS SHARE"}},
				ruleHoldTimer:  {{relation: "control_sleep", mode: "ACCESS EXCLUSIVE"}},
				ruleWriteBound: {{relation: "control_sleep", mode: "ROW EXCLUSIVE"}},
			},
			check: func(t *testing.T, got judged) {
				failures := ruleOf(&got.report, ruleReadProbe).Failures
				for _, p := range got.runs[0].Probes {
					if p.Kind != holdRead || p.Took <= time.Second {
						continue
					}
					wait := roundDuration(p.Took).String()
					if slices.ContainsFunc(failures, func(d diagnostic) bool { return strings.Contains(d.Detail, wait) }) {
						return
					}
				}
				t.Errorf("no read-probe failure names the wait of a reader probe that waited past 1 s, the bound plus 500 ms: %+v", failures)
			},
		},
		{
			name:     "trigger_sleep_1",
			file:     "20261207200008_control_trigger_sleep_1.up.sql",
			pre:      "create table control_trigger (id bigint primary key);\n" + controlNoop,
			sql:      set500 + "create trigger control_trigger_noop after insert on control_trigger for each row execute function control_noop();\nselect pg_sleep(1);\n",
			kept:     []string{"control_trigger"},
			runs:     []controlRun{unheldRun("control_trigger")},
			verdicts: "P P P F F",
			fails: map[string][]controlDiagnostic{
				ruleHoldTimer:  {{relation: "control_trigger", mode: "SHARE ROW EXCLUSIVE"}},
				ruleWriteBound: {{relation: "control_trigger", mode: "ROW EXCLUSIVE"}},
			},
			check: func(t *testing.T, got judged) {
				failures := ruleOf(&got.report, ruleHoldTimer).Failures
				_, lock, ok := committedHolding(got.runs[0], "control_trigger", "ShareRowExclusiveLock")
				if !ok {
					t.Fatalf("the run read no committed SHARE ROW EXCLUSIVE on control_trigger: %+v", got.runs[0].Transactions)
				}
				held := roundDuration(lock.Hold).String()
				if !slices.ContainsFunc(failures, func(d diagnostic) bool { return strings.Contains(d.Detail, held) }) {
					t.Errorf("no hold-timer failure names the time the lock was held, %s: %+v", held, failures)
				}
			},
		},
		{
			name:     "wait_400_hold_200",
			file:     "20261207200009_control_wait_400_hold_200.up.sql",
			pre:      "create table control_wait (id bigint primary key);\n",
			sql:      set500 + "alter table control_wait add column waited text;\nselect pg_sleep(0.2);\n",
			kept:     []string{"control_wait"},
			runs:     []controlRun{releasedAfterWait("control_wait", 400*time.Millisecond, holdRead)},
			verdicts: "P P P P F",
			fails: map[string][]controlDiagnostic{
				ruleWriteBound: {{relation: "control_wait", mode: "ROW EXCLUSIVE"}},
			},
			check: func(t *testing.T, got judged) {
				r := got.runs[0]
				tx, lock, ok := waitedThenGranted(r, "control_wait", "AccessExclusiveLock")
				if !ok {
					t.Fatalf("the holder run read no ACCESS EXCLUSIVE on control_wait that waited and was then granted: %+v", r.Transactions)
				}
				if lock.GrantAfter.IsZero() || lock.GrantBy.IsZero() || lock.Hold > holdBound {
					t.Errorf("the hold's grant bracket [%s, %s] and upper bound %s; want both ends and a hold within %s", clockText(lock.GrantAfter), clockText(lock.GrantBy), lock.Hold, holdBound)
				}
				reader := probesOf(r.Probes, tx.Transaction, holdRead, "queued")
				if len(reader) != 1 || !reader[0].ObservedWaiting || reader[0].TimedOut || reader[0].Err != "" || reader[0].LockTimeout != 2*time.Second || reader[0].Took <= 500*time.Millisecond {
					t.Errorf("the queued reader probes %+v; want one, seen waiting behind the queued request, that waited through the wait and the hold, past a writer's 500 ms, and returned under its own lock_timeout of 2 s", reader)
				}
				if len(probesOf(r.Probes, tx.Transaction, holdRead, "granted")) == 0 {
					t.Errorf("no reader probe ran while the granted lock was held: %+v", r.Probes)
				}
				writer := probesOf(r.Probes, tx.Transaction, holdWrite, "queued")
				if len(writer) != 1 || !writer[0].TimedOut {
					t.Errorf("the queued writer probes %+v; want one that timed out at its 500 ms behind the queued request", writer)
				}
			},
		},
		{
			name:     "hold_505",
			file:     "20261207200017_control_hold_505.up.sql",
			pre:      "create table control_505 (id bigint primary key);\n" + controlNoop,
			sql:      set500 + "create trigger control_505_noop after insert on control_505 for each row execute function control_noop();\nselect pg_sleep(0.505);\n",
			kept:     []string{"control_505"},
			runs:     []controlRun{aloneRun("control_505")},
			verdicts: "P P P F P",
			fails: map[string][]controlDiagnostic{
				ruleHoldTimer: {{relation: "control_505", mode: "SHARE ROW EXCLUSIVE"}},
			},
		},
		{
			name:     "own_600_late_probe",
			file:     "20261207200010_control_own_600_late_probe.up.sql",
			pre:      "create table control_late (id bigint primary key, kind text);\n",
			sql:      "set local lock_timeout = '600ms';\ncreate index control_late_kind on control_late (kind);\n",
			kept:     []string{"control_late"},
			runs:     []controlRun{releasedAfterWait("control_late", 400*time.Millisecond, holdRead, holdWrite)},
			verdicts: "P P P P F",
			fails: map[string][]controlDiagnostic{
				ruleWriteBound: {{relation: "control_late", mode: "SHARE", detail: []string{"600ms"}}},
			},
			check: func(t *testing.T, got judged) {
				r := got.runs[0]
				tx, _, ok := waitedThenGranted(r, "control_late", "ShareLock")
				if !ok {
					t.Fatalf("the holder run read no SHARE on control_late that waited and was then granted: %+v", r.Transactions)
				}
				writer := probesOf(r.Probes, tx.Transaction, holdWrite, "queued")
				if len(writer) != 1 || !writer[0].ObservedWaiting || writer[0].TimedOut || writer[0].Err != "" || writer[0].Took > 500*time.Millisecond {
					t.Errorf("the queued writer probes %+v; want one, seen waiting behind the request, that returned within its 500 ms, so that the probe alone shows no fault", writer)
				}
			},
		},
		{
			name:     "set_config_unknown",
			file:     "20261207200011_control_set_config_unknown.up.sql",
			pre:      "create table control_config (id bigint primary key);\n" + controlNoop,
			sql:      set500 + "select set_config('lock_timeout', '600ms', true);\ncreate trigger control_config_noop after insert on control_config for each row execute function control_noop();\n",
			kept:     []string{"control_config"},
			runs:     []controlRun{unheldRun("control_config")},
			verdicts: "P P P P F",
			fails: map[string][]controlDiagnostic{
				ruleWriteBound: {{relation: "control_config", mode: "SHARE ROW EXCLUSIVE", detail: []string{"set_config", "create trigger control_config_noop"}}},
			},
		},
		{
			name:     "role_grammar_default",
			file:     "20261202192055_check_results_role_grammar.up.sql",
			sql:      roleGrammar,
			kept:     []string{"check_results"},
			runs:     roleGrammarRuns,
			verdicts: "P P P P F",
			fails: map[string][]controlDiagnostic{
				ruleWriteBound: {{relation: "check_results", mode: "ACCESS EXCLUSIVE", detail: []string{pgmigrate.LockTimeout.String(), "alter table check_results"}}},
			},
		},
		{
			name:     "role_grammar_500",
			file:     "20261202192055_check_results_role_grammar.up.sql",
			sql:      set500 + roleGrammar,
			kept:     []string{"check_results"},
			runs:     roleGrammarRuns,
			verdicts: "P P P P P",
			check: func(t *testing.T, got judged) {
				if _, request, ok := pgmigrate.MatchStatementLock(got.statements, "check_results", "AccessExclusiveLock"); !ok || !request.Timeout.Known || request.Timeout.Duration != 500*time.Millisecond {
					t.Errorf("the typed reader reads ACCESS EXCLUSIVE on check_results under %+v (found %t), want the migration's 500 ms", request.Timeout, ok)
				}
				if waits := summaryNames(t, got, "check_results"); waits == 0 {
					t.Errorf("the runs saw no wait on check_results for the summary to name: the release's reader and writer were to hold it waiting for 200 ms")
				}
			},
		},
		{
			name:          "trigger_timeout_off",
			file:          "20261207200012_control_trigger_timeout_off.up.sql",
			pre:           "create table control_off (id bigint primary key);\n" + controlNoop,
			sql:           "create trigger control_off_noop after insert on control_off for each row execute function control_noop();\n",
			kept:          []string{"control_off"},
			runs:          []controlRun{unheldRun("control_off")},
			runnerTimeout: 24 * time.Hour,
			verdicts:      "P P P P F",
			fails: map[string][]controlDiagnostic{
				ruleWriteBound: {{relation: "control_off", mode: "SHARE ROW EXCLUSIVE", detail: []string{(24 * time.Hour).String()}}},
			},
		},
		{
			name:     "two_table_row_locks",
			file:     "20261207200013_control_two_table_row_locks.up.sql",
			pre:      fillTables,
			sql:      set500 + "select id from control_fill_a where id <= 10 for update;\nselect id from control_fill_b where id <= 10 for share;\n",
			kept:     []string{"control_fill_a", "control_fill_b"},
			runs:     []controlRun{unheldRun("control_fill_a")},
			verdicts: "F P P P P",
			fails: map[string][]controlDiagnostic{
				ruleOneTable: {{relation: "control_fill_a, control_fill_b", mode: "ROW SHARE"}},
			},
		},
		{
			name:     "held_while_waiting",
			file:     "20261207200014_control_held_while_waiting.up.sql",
			pre:      "create table control_held (id bigint primary key);\ncreate table control_waited (id bigint primary key);\n",
			sql:      "set local lock_timeout = '100ms';\nlock table control_held in share mode;\nlock table control_waited in share mode;\n",
			kept:     []string{"control_held", "control_waited"},
			runs:     []controlRun{exhaustedRun("control_waited", holdRead, holdWrite)},
			verdicts: "F P P P P",
			fails: map[string][]controlDiagnostic{
				ruleOneTable: {{relation: "control_held, control_waited", mode: "SHARE"}},
			},
			check: func(t *testing.T, got judged) {
				r := got.runs[0]
				if !slices.ContainsFunc(r.Transactions, func(tx observedTransaction) bool {
					return !tx.Committed &&
						slices.ContainsFunc(tx.Locks, func(l observedLock) bool {
							return l.Relation == "control_held" && l.Mode == "ShareLock" && l.Granted
						}) &&
						slices.ContainsFunc(tx.Locks, func(l observedLock) bool {
							return l.Relation == "control_waited" && l.Mode == "ShareLock" && !l.Granted && l.WaitStart != nil
						})
				}) {
					t.Errorf("no failed attempt read held SHARE on control_held while it waited for SHARE on control_waited: %+v", r.Transactions)
				}
				if !r.Retried {
					t.Errorf("the holder run did not exhaust its attempts under the writer and complete in a fresh child once it ended: %v", r.Failures)
				}
			},
		},
	}
}

func runControl(t *testing.T, name string) judged {
	t.Helper()
	rows := controlRows(questionMapOriginal.read(t), sendKeyOriginal.read(t), roleGrammarOriginal.read(t))
	row := rows[slices.IndexFunc(rows, func(r controlRow) bool { return r.name == name })]
	ctx := judgingContext(t)
	shared := controlBase.of(t, func() fstest.MapFS { return controlBaseSet(t) })
	c := checkerOn(t, shared.server, io.Discard)
	c.runnerTimeout = cmp.Or(row.runnerTimeout, c.runnerTimeout)
	template := c.server.nextName("r")
	if err := c.server.create(ctx, template, shared.template); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.server.drop(context.WithoutCancel(ctx), template); err != nil {
			t.Errorf("drop the row's copy of the base: %v", err)
		}
	})
	execOn(t, c, template, row.pre)
	m, dir := addedSet(t, c, "control", shared.set, row.file, row.sql)
	got := judgeOn(t, c, template, dir, m, row.kept, row.runs)
	checkVerdicts(t, got, row.verdicts, row.fails)
	if row.check != nil {
		row.check(t, got)
	}
	return got
}

var (
	// atABound are the rows whose hold or wait ends close to a bound, which load on the server could
	// carry past it.
	atABound = []string{"wait_400_hold_200", "hold_505"}
	// exhausting are the rows whose holders stay through every attempt that a proof's budget permits.
	exhausting = []string{"held_while_waiting"}
)

// Each row runs a migration that breaks one or more rules, or none, through the check's own runs on
// a copy of the base with its catalog pre-state, and asserts each of the five verdicts, P or F, as
// its row gives them, each failure naming the migration, the relation, the lock mode, the rule and
// its remedy. Each row makes the runs that bring out its rule; the job makes both runs of every
// touched table (TestEachTouchedTableGetsAHolderRunAndAnUnheldRun).
func TestTheControls(t *testing.T) {
	t.Parallel()
	for _, row := range controlRows("", "", "") {
		if !slices.Contains(slices.Concat(atABound, exhausting), row.name) {
			t.Run(row.name, func(t *testing.T) { runControl(t, row.name) })
		}
	}
}

func TestTheControlsThatExhaustTheirAttempts(t *testing.T) {
	t.Parallel()
	for _, name := range exhausting {
		t.Run(name, func(t *testing.T) { runControl(t, name) })
	}
}

// The rows at the edge of a bound keep their verdicts beside as many retry proofs as a judging
// target runs at once.
func TestTheControlsAtABoundBesideTheProofs(t *testing.T) {
	t.Parallel()
	const table = "control_beside"
	ctx := judgingContext(t)
	shared := controlBase.of(t, func() fstest.MapFS { return controlBaseSet(t) })
	c := checkerOn(t, shared.server, io.Discard)
	template := c.server.nextName("r")
	if err := c.server.create(ctx, template, shared.template); err != nil {
		t.Fatal(err)
	}
	execOn(t, c, template, "create table "+table+" (id bigint primary key, note text);\n")
	m, dir := addedSet(t, c, "beside", shared.set, "20261207200100_control_beside.up.sql", "update "+table+" set note = 'filled';\n")
	tg := &target{Migration: m, Set: dir, Template: template}
	if err := c.readTarget(ctx, tg); err != nil {
		t.Fatal(err)
	}
	var beside sync.WaitGroup
	t.Cleanup(beside.Wait)
	proofs := make([]runResult, maxConcurrentProofs)
	for i := range proofs {
		beside.Go(func() {
			proofs[i] = c.run(ctx, tg, runOptions{Kind: "retry proof", Relation: tg.Catalog.byName[table], Holders: []string{holdAccessExclusive}, ExpectRetries: true, RetryBudget: proofBudget(tg)})
		})
	}
	testwait.Until(t, "every proof's runner to wait on its holder", func() (int, bool) {
		var waiting int
		if err := c.server.admin.QueryRow(ctx, "select count(*) from pg_stat_activity where application_name like $1 and "+lockwaittest.Waiting,
			c.server.prefix+"_a%").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting >= len(proofs)
	})
	for _, name := range atABound {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := runControl(t, name)
			beside.Wait()
			for _, run := range got.runs {
				spanning := 0
				for i, proof := range proofs {
					t.Logf("proof %d beside %s: from %s to %s", i+1, run.Options.label(), proof.Started.UTC().Format(runTime), proof.Ended.UTC().Format(runTime))
					if len(proof.Failures) > 0 || !proof.Retried {
						t.Errorf("proof %d beside the row failed %v, retried %t", i+1, proof.Failures, proof.Retried)
					}
					if !proof.Started.IsZero() && proof.Started.Before(run.Started) && proof.Ended.After(run.Ended) {
						spanning++
					}
				}
				if spanning < maxConcurrentProofs {
					t.Errorf("%d proofs span the timed run %s, from %s to %s; want %d, as many as a judging target runs at once",
						spanning, run.Options.label(), run.Started.UTC().Format(runTime), run.Ended.UTC().Format(runTime), maxConcurrentProofs)
				}
			}
		})
	}
}

const batchesTable = "create table control_batches (id bigint primary key, note text);\ninsert into control_batches (id) select generate_series(1, 300);\n"

// A fill in three SQL batches, each its own migration and so its own transaction, is timed batch
// by batch. Each batch is judged as the check judges an added migration, on the progressing
// schema the batches before it left, with probes against its SHARE on the fill's table, which
// blocks writers and no reader. The first and third hold it 200 ms and pass all five verdicts; the
// middle holds it 600 ms and fails the hold timer and the write bound, a writer probe timing out
// while it holds, and no other verdict. No hold of one batch is added to another's, and the middle
// batch is judged like the others.
func TestFillBatchesAreTimedSeparately(t *testing.T) {
	t.Parallel()
	ctx := judgingContext(t)
	var out bytes.Buffer
	c := testChecker(t, &out)
	progress := fstest.MapFS{"migrations/1_control_batches.up.sql": {Data: []byte(batchesTable)}}
	migrations, err := pgmigrate.LoadBuilt(progress, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	template, err := c.buildBase(ctx, progress, migrations)
	if err != nil {
		t.Fatalf("build the batches' base: %v\n%s", err, out.String())
	}
	for i, batch := range []struct {
		held     time.Duration
		verdicts string
	}{
		{200 * time.Millisecond, "P P P P P"},
		{600 * time.Millisecond, "P P P F F"},
		{200 * time.Millisecond, "P P P P P"},
	} {
		file := fmt.Sprintf("2026120721000%d_control_fill_batch_%d.up.sql", i+1, i+1)
		sql := fmt.Sprintf("%slock table control_batches in share mode;\nupdate control_batches set note = 'batch %d' where id between %d and %d;\nselect pg_sleep(%g);\n",
			set500, i+1, i*100+1, (i+1)*100, batch.held.Seconds())
		m, dir := addedSet(t, c, fmt.Sprintf("batch-%d", i+1), progress, file, sql)
		got := judgeOn(t, c, template, dir, m, []string{"control_batches"}, []controlRun{unheldRun("control_batches")})
		var fails map[string][]controlDiagnostic
		if batch.held > holdBound {
			fails = map[string][]controlDiagnostic{
				ruleHoldTimer:  {{relation: "control_batches", mode: "SHARE"}},
				ruleWriteBound: {{relation: "control_batches", mode: "ROW EXCLUSIVE"}},
			}
		}
		t.Run(fmt.Sprintf("batch_%d_held_%s", i+1, batch.held), func(t *testing.T) {
			checkVerdicts(t, got, batch.verdicts, fails)
			tx, lock, ok := committedHolding(got.runs[0], "control_batches", "ShareLock")
			if !ok {
				t.Fatalf("the run read no committed SHARE on control_batches, so the batch's hold was not timed: %+v", got.runs[0].Transactions)
			}
			if batch.held <= holdBound {
				return
			}
			held := roundDuration(lock.Hold).String()
			if !slices.ContainsFunc(ruleOf(&got.report, ruleHoldTimer).Failures, func(d diagnostic) bool {
				return strings.Contains(d.Detail, held) && strings.Contains(d.Detail, tx.Transaction)
			}) {
				t.Errorf("no hold-timer failure names this batch's transaction %s and its hold, %s", tx.Transaction, held)
			}
			writers := probesOf(got.runs[0].Probes, tx.Transaction, holdWrite, "granted")
			if !slices.ContainsFunc(writers, func(p probeResult) bool { return p.TimedOut }) {
				t.Errorf("no writer probe timed out while this batch held its SHARE: %+v", writers)
			}
		})
		applied, err := c.applyOnce(ctx, template, dir, "progress "+m.Name)
		if err != nil || applied.Exit != 0 {
			t.Fatalf("apply %s to the progressing schema: %v %s", m.Name, err, applied.Error)
		}
		progress["migrations/"+file] = &fstest.MapFile{Data: []byte(sql)}
	}
}
