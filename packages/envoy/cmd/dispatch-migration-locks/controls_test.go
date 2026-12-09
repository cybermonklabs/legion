package main

//ci:reads packages/envoy/internal/dispatch/store/storetest/testdata/20261203165018_question_map_revisions.e46dcf5c.up.sql questionMapOriginal joins ../../internal/dispatch/store/storetest/testdata, whose capture of #6986's original question-map migration TestTheControls runs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// historical is one original migration as its author first wrote it: the file the controls read
// and the SHA-256 of its capture, which testdata/controls/provenance.md records with its source and
// the command that captured it.
type historical struct {
	path, sha256 string
}

// The three original migrations the controls run. The question-map migration is read where
// storetest keeps its capture, which this package does not copy.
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

// read answers the migration's text, refusing bytes that are not its capture's.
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

// controlBaseBefore is the version of the question-map migration,
// 20261203165018_question_map_revisions. The controls' base is every embedded migration below it
// except the files of the three originals' versions (controlBaseSet). That migration's ten tables,
// messages and check_results stand there as they stood for the three original migrations.
const controlBaseBefore = 20261203165018

// controlBaseSet is every embedded migration file below controlBaseBefore except the files of the
// three originals' versions, laid out as the runner reads a set, and its forward migrations in the
// runner's order. The embedded set holds the role-grammar migration, 20261202192055, below
// controlBaseBefore: leaving the three versions out runs each original under its own version on a
// base that records none of them.
func controlBaseSet(t *testing.T) (fstest.MapFS, []pgmigrate.Migration) {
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
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatalf("load the embedded migrations below %d: %v", controlBaseBefore, err)
	}
	return set, migrations
}

// controlRun is one run of a judged migration on one existing relation, made as the check makes
// its runs (checker.run), with probes: a holder run, whose sessions take the release's locks
// before the child starts and end as policy says, or an unheld run.
type controlRun struct {
	kind         string
	relation     string
	holders      []string
	policy       releasePolicy
	releaseAfter time.Duration
}

// holderRun keeps the release's reader and writer on relation through every attempt of the child,
// as the check's holder run does.
func holderRun(relation string) controlRun {
	return controlRun{kind: "holder", relation: relation, holders: []string{holdRead, holdWrite}, policy: releaseAtExit}
}

// releasedAfterWait keeps holders on relation until after has passed since the observer first saw
// the migration wait (releaseAfterWait): the migration waits about that long, then runs on.
func releasedAfterWait(relation string, after time.Duration, holders ...string) controlRun {
	return controlRun{kind: "holder", relation: relation, holders: holders, policy: releaseAfterWait, releaseAfter: after}
}

// unheldRun runs the child with no holder: the migration is granted its locks at once, and the
// probes run against them until its transaction ends.
func unheldRun(relation string) controlRun {
	return controlRun{kind: "unheld", relation: relation}
}

// judged is one judgement of a migration with what it read: the typed reader's statements, the
// catalog before the migration, each run, and the report as the summary prints it.
type judged struct {
	report     report
	statements []pgmigrate.StatementLock
	catalog    catalog
	runs       []runResult
	output     string
}

// addedSet loads file, holding sql, as the one forward migration a change adds, and writes the set
// its apply children run, set with file added, into the directory name under the checker's scratch.
func addedSet(t *testing.T, c *checker, name string, set fstest.MapFS, file, sql string) (pgmigrate.Migration, string) {
	t.Helper()
	added, err := pgmigrate.Load(fstest.MapFS{"migrations/" + file: {Data: []byte(sql)}}, "migrations")
	if err != nil {
		t.Fatalf("load %s: %v", file, err)
	}
	if len(added) != 1 {
		t.Fatalf("%s loads as %d forward migrations, want 1", file, len(added))
	}
	with := maps.Clone(set)
	with["migrations/"+file] = &fstest.MapFile{Data: []byte(sql)}
	dir, err := writeSet(c.scratch, name, with)
	if err != nil {
		t.Fatal(err)
	}
	return added[0], dir
}

// judgeOn judges m, whose set is in the directory set, as the check judges an added migration:
// the typed reader reads its statements on template, each of runs is a run of the check's own
// (checker.run: the runner in a fresh apply child on a file copy of template, the observer, the
// commit audit and the probes), and judge computes the five verdicts from what they read. The kept
// relations, the release's use, are kept, given rather than selected: a change of the selector,
// which TestTheSelectorKeepsTouchedRelationsTheReleaseUses tests, cannot hide a fault of the rules.
func judgeOn(t *testing.T, c *checker, template, set string, m pgmigrate.Migration, kept []string, runs []controlRun) judged {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := c.server.connect(ctx, template)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := pgmigrate.StatementLocks(ctx, conn, m.SQL, staticTimeout(m, c.runnerTimeout))
	if err != nil {
		conn.Close(ctx)
		t.Fatalf("the typed reader cannot read %s: %v", m.Name, err)
	}
	cat, err := readCatalog(ctx, conn)
	conn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{Migration: m, Set: set, Template: template, Statements: statements, Catalog: cat, VersionModes: map[string]bool{}}
	// As runAll reads them: the modes the migration's own statements request on the version table.
	for _, s := range statements {
		for _, r := range s.Requests {
			if r.Relation == versionTable {
				tg.VersionModes[r.Mode] = true
			}
		}
	}
	j := judgement{Migration: m.Name, Statements: statements, RunnerTimeout: c.runnerTimeout, List: c.list, Kept: map[string]bool{}}
	for _, name := range kept {
		j.Kept[name] = true
	}
	got := judged{statements: statements, catalog: cat}
	for _, r := range runs {
		relation, ok := cat.byName[r.relation]
		if !ok {
			t.Fatalf("a run of %s is on %s, which the schema does not hold", m.Name, r.relation)
		}
		made := c.run(ctx, tg, runOptions{Kind: r.kind, Relation: relation, Holders: r.holders, Probes: true, Policy: r.policy, ReleaseAfter: r.releaseAfter})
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

// controlDiagnostic is what a failing verdict's diagnostic must name: its relation (the tables
// joined, for the one-table rule), a lock mode as modeName spells it, and what more its detail
// must hold, such as an effective bound or a statement.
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

// checkVerdicts checks each of the report's five verdicts against verdicts, a P or an F for each
// of one-table, every-page-list, read-probe, hold-timer and write-bound, in that order; and, for
// each verdict that fails, that a failure of its rule names each of fails[rule], and that the
// summary's line of that failure names the migration, the rule, the relation, the lock mode and
// the rule's remedy. A run that failed for another reason, which leaves no verdict passing, fails
// the row by its own failure.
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

// summaryNames checks that a passing migration's summary names the migration in each verdict's
// line, and on each kept relation each request's lock mode and effective bound, each wait the runs
// saw by its transaction and waitstart, and each lock held by its transaction and both ends of its
// grant bracket. It answers the number of waits.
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

// waitedThenGranted is the transaction of r, and its lock, that waited for mode on relation and
// was then granted it.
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

// committedHolding is the transaction of r that committed holding mode on relation, and that lock.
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

// probesOf is the probes of kind against transaction that trigger started.
func probesOf(probes []probeResult, transaction, kind, trigger string) []probeResult {
	var of []probeResult
	for _, p := range probes {
		if p.Transaction == transaction && p.Kind == kind && p.Trigger == trigger {
			of = append(of, p)
		}
	}
	return of
}

// controlRow is one control: a migration, its catalog pre-state, the release's use, the runs that
// bring out its rule, and the five verdicts it must get.
type controlRow struct {
	name string
	// file is the migration's file name: an original's own version where the base records none,
	// else a version of the control's own.
	file string
	sql  string
	// pre are the statements run on the row's copy of the base before the migration is read: the
	// relations, rows, triggers and indexes it finds.
	pre string
	// kept is the release's use: the existing relations the release reads or writes that the
	// migration touches.
	kept []string
	runs []controlRun
	// runnerTimeout is the runner's Timeout the typed reader gives a statement that sets no
	// lock_timeout, zero for production's; the apply children keep production's discipline.
	runnerTimeout time.Duration
	// verdicts are one-table, every-page-list, read-probe, hold-timer and write-bound, P or F.
	verdicts string
	fails    map[string][]controlDiagnostic
	// check checks what else the row's rule asks of what the runs read.
	check func(t *testing.T, got judged)
}

// questionMapTables are the ten existing tables the original question-map migration creates its
// twenty-three triggers on, in the order the one-table rule names them.
var questionMapTables = []string{"artifact_versions", "artifacts", "asks", "comments", "document_blocks", "graph_nodes", "graph_tuples", "messages", "project_access", "projects"}

// Catalog pre-states the controls share: two tables of a hundred rows each, which the fills and
// row locks write or lock, and a trigger function that writes nothing.
const (
	fillTables = `create table control_fill_a (id bigint primary key, note text);
create table control_fill_b (id bigint primary key, note text);
insert into control_fill_a (id) select generate_series(1, 100);
insert into control_fill_b (id) select generate_series(1, 100);
`
	controlNoop = "create function control_noop() returns trigger language plpgsql as $$ begin return null; end $$;\n"
	set500      = "set local lock_timeout = '500ms';\n"
	// fkTables is a table between a parent its foreign key references and a child whose foreign
	// key references it, with a hundred rows each and two parents.
	fkTables = `create table control_fk_parent (id bigint primary key);
create table control_fk_mid (id bigint primary key, parent_id bigint not null references control_fk_parent (id), note text);
create table control_fk_child (mid_id bigint primary key references control_fk_mid (id) on delete cascade);
insert into control_fk_parent (id) values (1), (2);
insert into control_fk_mid (id, parent_id) select generate_series(1, 100), 1;
insert into control_fk_child (mid_id) select generate_series(1, 100);
`
)

// controlRows are the controls, row by row, over the three original migrations' texts.
func controlRows(questionMap, sendKey, roleGrammar string) []controlRow {
	roleGrammarRuns := []controlRun{releasedAfterWait("check_results", 200*time.Millisecond, holdRead, holdWrite), unheldRun("check_results")}
	return []controlRow{
		{
			// The original question-map migration: twenty-three triggers on ten existing tables in
			// one transaction, under its own 500 ms. The commit audit reads SHARE ROW EXCLUSIVE on
			// all ten held at once at its commit, though it waited for none of them.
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
			// One transaction updates rows of two existing tables: both its relation locks are ROW
			// EXCLUSIVE, which blocks no reader or writer, and it writes two tables' rows.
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
			// One transaction updates one table, under the runner's bound. The runner's own
			// bookkeeping, its insert into the version table, which the release's runner code
			// reads and writes too, is left out: it makes the fill no second table.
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
			// A fill of one table that changes no key column. Its foreign key's parent and the
			// child whose foreign key references it are tables the release uses, but PostgreSQL
			// checks a foreign key on an update only where a key changes, so the transaction
			// locks no row of either: it writes one table's rows.
			name:     "one_table_fill_with_foreign_keys",
			file:     "20261207200015_control_one_table_fill_with_foreign_keys.up.sql",
			pre:      fkTables,
			sql:      set500 + "update control_fk_mid set note = 'filled' where note is null;\n",
			kept:     []string{"control_fk_parent", "control_fk_mid", "control_fk_child"},
			runs:     []controlRun{holderRun("control_fk_mid"), unheldRun("control_fk_mid")},
			verdicts: "P P P P P",
		},
		{
			// The same fill where it changes the foreign key's value: PostgreSQL locks the new
			// parent's row (ROW SHARE), so the transaction writes one table's rows and locks
			// another's. The child's key does not change, so none of its rows is locked.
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
			// A fill of one table fires its trigger, which writes another table.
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
			// The transaction creates a table and takes ACCESS EXCLUSIVE on it and on one existing
			// table outside the list, under 500 ms. The release's use names the new table too, as
			// a release's code that names a table of its name would: the rules still leave it out,
			// since the transaction creates it.
			name:     "new_and_existing",
			file:     "20261207200004_control_new_and_existing.up.sql",
			pre:      "create table control_existing (id bigint primary key, note text);\n",
			sql:      set500 + "create table control_new (id bigint primary key, existing_id bigint);\nlock table control_new in access exclusive mode;\nlock table control_existing in access exclusive mode;\n",
			kept:     []string{"control_existing", "control_new"},
			runs:     []controlRun{unheldRun("control_existing")},
			verdicts: "P P P P P",
		},
		{
			// The original Send-key migration: ACCESS EXCLUSIVE on messages, a table every page
			// reads, under the runner's 5 s.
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
			// ACCESS EXCLUSIVE on messages under the migration's own 500 ms: the list rule fails it
			// whatever its bound, and the write bound passes it.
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
			// A non-concurrent DROP INDEX of an index on messages takes ACCESS EXCLUSIVE on its
			// table, messages, where the rules read it.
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
			// ACCESS EXCLUSIVE on a table outside the list under 500 ms, held through a 2 s sleep:
			// a reader probe waits past the bound plus 500 ms, the hold passes 500 ms, and a writer
			// probe times out.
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
			// A trigger's SHARE ROW EXCLUSIVE under 500 ms, held through a 1 s sleep: it blocks no
			// read, the hold passes 500 ms, and a writer probe times out while it is held.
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
			// ACCESS EXCLUSIVE on a table outside the list under 500 ms waits 400 ms behind the
			// release's reader, which ends then, and is held 200 ms: the hold and the reader probe
			// queued behind it pass, and the writer queued behind it waits past 500 ms.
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
				// The reader's own lock_timeout is the request's bound, 500 ms, plus 1.5 s.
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
			// A writer-blocking request under the migration's own 600 ms. The writer probe the
			// observer queues behind it sees only the part of its wait left, about 400 ms here,
			// since the release's sessions end 400 ms after the observer saw it wait, as a probe
			// started 200 ms into a 600 ms wait sees 400 ms: the probe passes its own 500 ms, and
			// the write bound fails on the request's effective bound, 600 ms, alone.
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
			// The migration sets 500 ms, then a set_config call that can set lock_timeout, before
			// a writer-blocking statement: that statement's bound is unknown.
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
			// The original role-grammar migration: one ACCESS EXCLUSIVE on check_results, outside
			// the list, with no lock_timeout of its own, so under the runner's 5 s. It waits behind
			// the release's reader and writer for 200 ms, as a holder run's would, and runs on.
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
			// The same file with the remedy's line added before it.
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
			// A single-table trigger with no lock_timeout of its own, read under a runner's very
			// large Timeout, both timeouts off: the typed reader gives its request that bound. The
			// unheld run waits out no part of it, and the apply child keeps production's.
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
			// One transaction locks rows of two existing tables, FOR UPDATE and FOR SHARE.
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
			// One transaction holds SHARE on one table outside the list while it waits for SHARE
			// on another, behind the release's writer kept through every attempt. Its 100 ms bound
			// keeps the writer probe queued behind it and its hold well inside 500 ms, so the
			// one-table rule alone fails it.
			name:     "held_while_waiting",
			file:     "20261207200014_control_held_while_waiting.up.sql",
			pre:      "create table control_held (id bigint primary key);\ncreate table control_waited (id bigint primary key);\n",
			sql:      "set local lock_timeout = '100ms';\nlock table control_held in share mode;\nlock table control_waited in share mode;\n",
			kept:     []string{"control_held", "control_waited"},
			runs:     []controlRun{holderRun("control_waited")},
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

// The controls: each row runs a migration that breaks one or more rules, or none, through the
// check's own runs (checker.run: the real runner in a fresh apply child, the observer, the commit audit and
// the probes) on its own copy of the base with its catalog pre-state, and asserts each of the five
// verdicts, P or F, as its row gives them, each failure naming the migration, the relation, the
// lock mode, the rule and its remedy. The base is every embedded migration below the question-map
// migration (controlBaseBefore) except the files of the three originals' versions, on which the
// three original migrations run as their authors wrote them (testdata/controls/provenance.md).
// Each row's kept relations, the release's use, are given, and each row makes the runs that bring
// out its rule, where the check makes a holder and an unheld run of every kept relation
// (TestEachKeptTableGetsAHolderRunAndAnUnheldRun).
func TestTheControls(t *testing.T) {
	// Not parallel: the rows hold locks and time waits in real time.
	ctx := testwait.Context(t)
	rows := controlRows(questionMapOriginal.read(t), sendKeyOriginal.read(t), roleGrammarOriginal.read(t))
	var out bytes.Buffer
	c := testChecker(t, "", &out)
	set, migrations := controlBaseSet(t)
	base, err := c.buildBase(ctx, fmt.Sprintf("the embedded migrations below %d", controlBaseBefore), set, migrations)
	if err != nil {
		t.Fatalf("build the controls' base: %v\n%s", err, out.String())
	}
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			template := c.server.name(fmt.Sprintf("r%d", i+1))
			if err := c.server.create(ctx, template, base); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := c.server.drop(context.WithoutCancel(ctx), template); err != nil {
					t.Errorf("drop the row's copy of the base: %v", err)
				}
			})
			if row.pre != "" {
				conn, err := c.server.connect(ctx, template)
				if err != nil {
					t.Fatal(err)
				}
				_, err = conn.Exec(ctx, row.pre)
				conn.Close(ctx)
				if err != nil {
					t.Fatalf("the row's catalog pre-state: %v", err)
				}
			}
			if row.runnerTimeout != 0 {
				production := c.runnerTimeout
				c.runnerTimeout = row.runnerTimeout
				defer func() { c.runnerTimeout = production }()
			}
			m, dir := addedSet(t, c, "control-"+row.name, set, row.file, row.sql)
			got := judgeOn(t, c, template, dir, m, row.kept, row.runs)
			checkVerdicts(t, got, row.verdicts, row.fails)
			if row.check != nil {
				row.check(t, got)
			}
		})
	}
}

// batchesTable is the table a fill in batches writes, three hundred rows of it.
const batchesTable = "create table control_batches (id bigint primary key, note text);\ninsert into control_batches (id) select generate_series(1, 300);\n"

// A fill in three SQL batches, each its own migration and so its own transaction, is timed batch
// by batch. Each batch is judged as the check judges an added migration, on the progressing
// schema the batches before it left, with probes against its SHARE on the fill's table, which
// blocks writers and no reader. The first and third hold it 200 ms and pass all five verdicts; the
// middle holds it 600 ms and fails the hold timer and the write bound, a writer probe timing out
// while it holds, and no other verdict. No hold of one batch is added to another's, and the middle
// batch is judged like the others.
func TestFillBatchesAreTimedSeparately(t *testing.T) {
	// Not parallel: the batches hold locks and time them in real time.
	ctx := testwait.Context(t)
	var out bytes.Buffer
	c := testChecker(t, "", &out)
	progress := fstest.MapFS{"migrations/1_control_batches.up.sql": {Data: []byte(batchesTable)}}
	migrations, err := pgmigrate.LoadBuilt(progress, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	template, err := c.buildBase(ctx, "the batches' table", progress, migrations)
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
