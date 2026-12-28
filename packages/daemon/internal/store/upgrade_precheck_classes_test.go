package store

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const classIssue = "PROOF-1"

const classQuiet = "PROOF-2"

func classStore(t *testing.T) *Store {
	t.Helper()
	st := notConverted(t, storeBefore(t, int(versionObsoleteHolds)-1))
	recordBoot(t, st, precheckProject)
	return st
}

func issueRow(issue, status, phase, columns, values string) string {
	return fmt.Sprintf(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq%s)
		values ('%s', '%s', '%s', 'a fixture issue', '%s', 1, '%s', '%s', 1%s)`,
		columns, issue, issue, precheckProject, phase, status, issue, values)
}

func claimOf(issue string) string {
	return "legion-proof-" + strings.ToLower(issue) + "-implementer"
}

func markSeed(issue string, committed bool, kind, role, suspended string) string {
	return fmt.Sprintf(`insert into issue_releases (project, issue, generation, boundary_row, started_row, role,
		first_row, last_row, kind, committed, wake_row, suspended)
		values ('%s', '%s', 1, 1, 0, '%s', 1, 1, '%s', %t, 0, '%s')`,
		precheckProject, issue, role, kind, committed, suspended)
}

func pauseSeed(id int, issue string) []string {
	return []string{
		fmt.Sprintf(`insert into project_pauses (id, project, began_at, by_kind, reason)
			values (%d, '%s', now(), 'operator', 'a fixture pause')`, id, precheckProject),
		fmt.Sprintf(`insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
			values (%d, '%s', '%s', '%s', 'implementer', now())`, id, precheckProject, claimOf(issue), issue),
	}
}

const joinWaitReadback = `select coalesce((select state || ' ' || step_wait from plan_tasks where issue = '` +
	classIssue + `'), '-') || ' + ' ||
	(select count(*)::text from outbox where issue = '` + classIssue + `' and kind = 'issue_branch')`

func pauseStopAdmitted(t *testing.T, st *Store, role string) string {
	t.Helper()
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin a try of a pause stop of no issue: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
		select min(id), $1, $2, '', $3, now() from project_pauses`, precheckProject, "legion-proof-"+role+"-of-no-issue", role)
	var refused *pgconn.PgError
	switch {
	case err == nil:
		return role + " admitted"
	case errors.As(err, &refused) && refused.Code == "23514" && refused.ConstraintName == "project_pause_stops_issue_check":
		return role + " refused"
	}
	t.Fatalf("write a pause stop of no issue for the %s: %v", role, err)
	return ""
}

func pauseReadback(kept string) func(t *testing.T, st *Store) []string {
	return func(t *testing.T, st *Store) []string {
		t.Helper()
		return append(rowsAsText(t, st, kept), pauseStopAdmitted(t, st, "controller"), pauseStopAdmitted(t, st, "implementer"))
	}
}

type upgradeClassCase struct {
	version       int64
	class         string
	rows          int64
	outRows       int64
	noIssue       bool
	seed          func(issue, status string, n int) []string
	quiet         []string
	before, after string
	read          func(t *testing.T, st *Store) []string
	wantBefore    []string
	wantAfter     []string
}

func (tc upgradeClassCase) condition(label string) string {
	if tc.class != "" {
		return tc.class
	}
	return label
}

func (tc upgradeClassCase) readback(t *testing.T, st *Store, query string) []string {
	t.Helper()
	if tc.read != nil {
		return tc.read(t, st)
	}
	return rowsAsText(t, st, query)
}

func notesOfClass(precheck UpgradePrecheck, version int64, name string) []UpgradeNote {
	var found []UpgradeNote
	for _, note := range precheck.Reported {
		if note.Migration == version && note.Condition == name {
			found = append(found, note)
		}
	}
	return found
}

func findingsOfClass(precheck UpgradePrecheck, version int64, name string) []UpgradeFinding {
	var found []UpgradeFinding
	for _, finding := range precheck.Findings {
		if finding.Migration == version && finding.Condition == name {
			found = append(found, finding)
		}
	}
	return found
}

func classMigrations(t *testing.T, st *Store, tc upgradeClassCase) {
	t.Helper()
	if _, err := st.migrate(t.Context(), migrationsThrough(t, int(tc.version)-1)); err != nil {
		t.Fatalf("migrate to the schema before %d: %v", tc.version, err)
	}
	if got := tc.readback(t, st, tc.before); !slices.Equal(got, tc.wantBefore) {
		t.Fatalf("before migration %d the store reads %v; want %v: the row this class counts is gone before its own migration",
			tc.version, got, tc.wantBefore)
	}
	applyVersion(t, st, int(tc.version))
	if got := tc.readback(t, st, tc.after); !slices.Equal(got, tc.wantAfter) {
		t.Fatalf("after migration %d the store reads %v; want %v", tc.version, got, tc.wantAfter)
	}
}

// Each class of the cold upgrade path counts the row its migration rewrites or deletes and no
// other row, and the migration itself, run over the same fixture, changes exactly that row. A
// refusing class puts its in-workflow rows in findings; every other class, and the out-of-workflow
// rows of a refusing class, go to reported.
func TestEachClassCountsTheRowsItsMigrationRewrites(t *testing.T) {
	t.Parallel()
	stops := coldPathStops(t)
	for name, tc := range upgradeClassCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := classStore(t)
			seed := tc.seed(classIssue, "in_progress", 0)
			if len(tc.quiet) > 0 {
				seed = append(seed, tc.quiet...)
			}
			execAll(t, st, seed...)

			precheck := precheckRead(t, st, precheckProject)
			rows := tc.rows
			if rows == 0 {
				rows = 1
			}
			issues := []string{classIssue}
			if tc.noIssue {
				issues = []string{}
			}
			condition := tc.condition(name)
			notes := notesOfClass(precheck, tc.version, condition)
			findings := findingsOfClass(precheck, tc.version, condition)
			switch {
			case stops[condition]:
				if precheck.Status != UpgradeRefused {
					t.Fatalf("the precheck over a row of %s is %q; want %q", name, precheck.Status, UpgradeRefused)
				}
				if len(findings) != 1 || findings[0].Rows != rows || !slices.Equal(findings[0].Issues, issues) {
					t.Fatalf("%s refuses with %+v; want one finding of %d rows over %v", name, findings, rows, issues)
				}
				if len(notes) != 1 || !notes[0].OutOfWorkflow || notes[0].Rows != 0 {
					t.Fatalf("%s reports %+v; want its out-of-workflow note alone, at 0 rows", name, notes)
				}
			default:
				if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != UpgradeClean {
					t.Fatalf("over a row of %s the preservation check is %q; want %q", name, check.Status, UpgradeClean)
				}
				if len(findings) != 0 {
					t.Fatalf("%s refuses with %+v; want it reported only", name, findings)
				}
				if len(notes) != 2 || notes[0].OutOfWorkflow || !notes[1].OutOfWorkflow {
					t.Fatalf("%s reports %+v; want its in-workflow note and then its out-of-workflow note", name, notes)
				}
				if notes[0].Rows != rows || !slices.Equal(notes[0].Issues, issues) || notes[1].Rows != 0 {
					t.Fatalf("%s reports %+v; want %d rows over %v in the workflow and none out of it", name, notes, rows, issues)
				}
			}

			classMigrations(t, st, tc)
		})
	}
}

// A row of an issue the workflow has left never refuses: it is reported out of the workflow, with
// its own count. The control is one issue in each status of record.OutOfWorkflowStatuses.
func TestARefusingClassOnlyReportsAnIssueOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	stops := coldPathStops(t)
	ran := 0
	for name, tc := range upgradeClassCases() {
		if !stops[tc.condition(name)] {
			continue
		}
		ran++

		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := classStore(t)
			var seed []string
			for n, status := range record.OutOfWorkflowStatuses {
				seed = append(seed, tc.seed(fmt.Sprintf("PROOF-1%d", n), status, n)...)
			}
			execAll(t, st, seed...)

			precheck := precheckRead(t, st, precheckProject)
			rows := tc.outRows
			if rows == 0 {
				rows = int64(len(record.OutOfWorkflowStatuses)) * max(tc.rows, 1)
			}
			if precheck.Status == UpgradeRefused {
				t.Fatalf("a row of %s of an issue out of the workflow refuses with %+v; want it reported", name, precheck.Findings)
			}
			notes := notesOfClass(precheck, tc.version, tc.condition(name))
			if len(notes) != 1 || !notes[0].OutOfWorkflow || notes[0].Rows != rows {
				t.Fatalf("%s reports %+v for issues out of the workflow; want one out-of-workflow note of %d rows", name, notes, rows)
			}
			if int64(len(notes[0].Issues)) != rows/max(tc.rows, 1) {
				t.Fatalf("%s names %v for issues out of the workflow; want one key for each issue it counts", name, notes[0].Issues)
			}
		})
	}
	if refusing := refusingClasses(); ran != len(refusing) {
		t.Fatalf("%d cases refuse; the precheck refuses on %v", ran, refusing)
	}
}

func refusingClasses() []string {
	var named []string
	for _, class := range upgradeClasses {
		if class.refuses {
			named = append(named, class.name)
		}
	}
	slices.Sort(named)
	return named
}

func classNamed(t *testing.T, name string) upgradeClass {
	t.Helper()
	at := slices.IndexFunc(upgradeClasses, func(class upgradeClass) bool { return class.name == name })
	if at < 0 {
		t.Fatalf("the precheck reads no class named %s", name)
	}
	return upgradeClasses[at]
}

func classCaseAt(t *testing.T, class upgradeClass) upgradeClassCase {
	t.Helper()
	for label, tc := range upgradeClassCases() {
		if tc.condition(label) == class.name && tc.version == class.version {
			return tc
		}
	}
	t.Fatalf("no case shows %s at %d", class.name, class.version)
	return upgradeClassCase{}
}

func classCoverage(cases map[string]upgradeClassCase, classes []upgradeClass) (missing, extra []string) {
	for _, class := range classes {
		covered := false
		for label, tc := range cases {
			covered = covered || (tc.condition(label) == class.name && tc.version == class.version)
		}
		if !covered {
			missing = append(missing, fmt.Sprintf("%s at %d", class.name, class.version))
		}
	}
	for label, tc := range cases {
		if !slices.ContainsFunc(classes, func(class upgradeClass) bool {
			return class.name == tc.condition(label) && class.version == tc.version
		}) {
			extra = append(extra, label)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	return missing, extra
}

// Every class the precheck reads, at each migration it reads it for, has a case of its own here
// that names the same migration, and every case names a class the precheck reads at its
// migration. The precheck reads exactly the cold path's suspension classes by name, and refuses on
// exactly the classes the cold path marks as stopping. The control is the same comparison over a
// map with one case dropped and one case invented.
func TestEveryClassThePrecheckReadsHasItsOwnCase(t *testing.T) {
	t.Parallel()
	cases := upgradeClassCases()
	if missing, extra := classCoverage(cases, upgradeClasses); len(missing)+len(extra) != 0 {
		t.Fatalf("the classes %v have no case, and the cases %v name no class the precheck reads at their migration", missing, extra)
	}
	stops := coldPathStops(t)
	read := map[string]bool{}
	for _, class := range upgradeClasses {
		read[class.name] = true
		stop, named := stops[class.name]
		if !named || stop != class.refuses {
			t.Fatalf("the cold path names %s %t and stops on it %t; the precheck reads it at %d and refuses %t",
				class.name, named, stop, class.version, class.refuses)
		}
	}
	if len(stops) != len(read) {
		t.Fatalf("the cold path names %d suspension classes; the precheck reads %d", len(stops), len(read))
	}

	dropped := upgradeClasses[0]
	doctored := map[string]upgradeClassCase{"no class of the precheck": {}}
	for name, tc := range cases {
		if name != dropped.name {
			doctored[name] = tc
		}
	}
	missing, extra := classCoverage(doctored, upgradeClasses)
	if want := fmt.Sprintf("%s at %d", dropped.name, dropped.version); !slices.Equal(missing, []string{want}) ||
		!slices.Equal(extra, []string{"no class of the precheck"}) {
		t.Fatalf("over a map with %s dropped and one case invented the comparison reports %v and %v; want each named once",
			dropped.name, missing, extra)
	}
}

type guardedVacuityCase struct {
	erasedBy  int64
	remainder string
}

func guardedVacuityCases() map[string]guardedVacuityCase {
	return map[string]guardedVacuityCase{
		"claim.retired.stop_marked": {
			erasedBy:  versionClaimsOver,
			remainder: `select count(*)::text from claims where state = 'retired'`,
		},
		"claim.retired.start_outlived": {
			erasedBy: versionClaimsOver,
			remainder: `select count(*)::text from outbox o
				join claims c on c.issue = o.issue and c.role = o.payload->>'role'
				where o.kind = 'supervise' and o.payload->>'op' = 'start' and c.state = 'retired'`,
		},
		"claim.suspended.kept_phase_task": {
			erasedBy: versionClaimSuspensionRemoved,
			remainder: `select count(*)::text from claims c join pending_task_deliveries d on d.claim_token = c.token
				where c.state = 'suspended' and d.phase <> ''`,
		},
	}
}

func countClassRows(t *testing.T, st *Store, class upgradeClass) upgradeClassRows {
	t.Helper()
	ctx := t.Context()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin a read of %s: %v", class.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	counted, err := countUpgradeClass(ctx, tx, class)
	if err != nil {
		t.Fatalf("count %s: %v", class.name, err)
	}
	return counted
}

func rowsLeftWhereTheGuardedColumnsWent(t *testing.T, class upgradeClass, tc guardedVacuityCase, seed []string) string {
	t.Helper()
	st := classStore(t)
	execAll(t, st, seed...)
	if counted := countClassRows(t, st, class); counted.inWorkflow == 0 {
		t.Fatalf("%s counts no row of its own fixture while its guarded columns are there", class.name)
	}
	if _, err := st.migrate(t.Context(), migrationsThrough(t, int(tc.erasedBy))); err != nil {
		t.Fatalf("migrate through %d: %v", tc.erasedBy, err)
	}
	for _, guarded := range class.guarded {
		relation, column, _ := strings.Cut(guarded, ".")
		got := rowsAsText(t, st, `select count(*)::text from information_schema.columns
			where table_schema = current_schema() and table_name = $1 and column_name = $2`, relation, column)
		if !slices.Equal(got, []string{"0"}) {
			t.Fatalf("%s still holds %s after migration %d, so this case reads no guarded column at all",
				class.name, guarded, tc.erasedBy)
		}
	}
	left := rowsAsText(t, st, tc.remainder)
	if len(left) != 1 {
		t.Fatalf("the rows left of %s read %v; want one count", class.name, left)
	}
	return left[0]
}

// A guarded column is one whose absence means the upgrade has already taken every row its class
// could count, so the class may count nothing without saying it cannot tell. Each refusing class
// that guards a column proves it over its own fixture, at each migration it is read for: once the
// real migrations have dropped the column, no row the class describes is left. The control is a
// planted class that guards a column which only narrows what it counts, and whose rows the same
// migrations keep.
func TestAGuardedColumnGoesWithEveryRowItsClassCounts(t *testing.T) {
	t.Parallel()
	cases := guardedVacuityCases()
	var guarded []upgradeClass
	var names []string
	for _, class := range upgradeClasses {
		if class.refuses && len(class.guarded) > 0 {
			guarded = append(guarded, class)
			names = append(names, class.name)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	covered := make([]string, 0, len(cases))
	for name := range cases {
		covered = append(covered, name)
	}
	slices.Sort(covered)
	if !slices.Equal(covered, names) {
		t.Fatalf("this test covers %v; the refusing classes that guard a column are %v", covered, names)
	}

	for _, class := range guarded {
		t.Run(fmt.Sprintf("%s at %d", class.name, class.version), func(t *testing.T) {
			t.Parallel()
			seed := classCaseAt(t, class).seed(classIssue, "in_progress", 0)
			if left := rowsLeftWhereTheGuardedColumnsWent(t, class, cases[class.name], seed); left != "0" {
				t.Fatalf("%s at %d leaves %s row(s) its predicate describes once %v went; a guarded column may not narrow a class",
					class.name, class.version, left, class.guarded)
			}
		})
	}

	t.Run("control: a guarded column that only narrows its class", func(t *testing.T) {
		t.Parallel()
		planted := upgradeClass{
			version: versionStopRuleMarksRemoved,
			name:    "a planted class of a narrowing mark",
			refuses: true,
			reads:   []string{"outbox"},
			needs:   []string{"outbox.kind", "outbox.payload", "outbox.issue"},
			guarded: []string{"outbox.write_mark"},
			rows: `select o.issue from outbox o
				where o.kind = 'supervise' and o.payload->>'op' = 'start' and o.write_mark > 0`,
		}
		tc := guardedVacuityCase{
			erasedBy:  versionClaimsOver,
			remainder: `select count(*)::text from outbox where kind = 'supervise' and payload->>'op' = 'start'`,
		}
		seed := upgradeClassCases()["claim.retired.start_outlived"].seed(classIssue, "in_progress", 0)
		if left := rowsLeftWhereTheGuardedColumnsWent(t, planted, tc, seed); left == "0" {
			t.Fatalf("the planted class leaves no row once %v went, so this test cannot tell a narrowing column from a lossy one",
				planted.guarded)
		}
	})
}

// A statement an earlier check or class cannot run leaves every later read its own answer: each
// check, and each class query inside a check, reads in its own savepoint.
func TestAReadThatFailsLeavesTheLaterReadsTheirOwnAnswer(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string][]string{
		"a relation an earlier check reads": {`alter table core_subjects rename to core_subjects_renamed`},
		"a relation an earlier class reads": {
			fmt.Sprintf(`insert into project_pauses (id, project, began_at, by_kind, reason)
				values (1, '%s', now(), 'operator', 'a fixture pause')`, precheckProject),
			resumeSeed(classIssue, "1", ""),
			`alter table pod_resumes rename to pod_resumes_kept`,
			`create function refuse_to_read() returns boolean language plpgsql as $$ begin raise exception 'unreadable'; end $$`,
			`create view pod_resumes as select * from pod_resumes_kept where refuse_to_read()`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := classStore(t)
			execAll(t, st, append([]string{
				issueRow(classIssue, "in_progress", "implementing", "", ""),
				claimSeed(claimOf(classIssue), classIssue, "suspended", ", suspended_by", ", 'operator'"),
			}, broken...)...)

			precheck := precheckRead(t, st, precheckProject)

			if check := checkStatus(t, precheck, CheckSuspensionPreservation); check.Status != UpgradeRefused {
				t.Fatalf("with %s unreadable the preservation check is %q with code %q; want %q from its own read",
					name, check.Status, check.Code(), UpgradeRefused)
			}
			findings := findingsOfClass(precheck, versionSuspensionRemoved, "claim.suspended.operator")
			if len(findings) != 1 || findings[0].Rows != 1 || !slices.Equal(findings[0].Issues, []string{classIssue}) {
				t.Fatalf("with %s unreadable the claim the operator stopped is %+v; want one finding of one row over %s",
					name, findings, classIssue)
			}
			if notes := notesOfClass(precheck, versionUnownedReleaseRemoved, "release.history"); len(notes) != 2 {
				t.Fatalf("with %s unreadable a class after it reports %+v; want its two notes", name, notes)
			}
		})
	}
}

func classDescribes(t *testing.T, st *Store, name string) map[string]bool {
	t.Helper()
	described := map[string]bool{}
	read := 0
	for _, class := range upgradeClasses {
		if class.name != name {
			continue
		}
		read++
		rows, err := st.Pool().Query(t.Context(), class.rows)
		var issues []string
		if err == nil {
			issues, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		var gone *pgconn.PgError
		if errors.As(err, &gone) && (gone.Code == "42703" || gone.Code == "42P01") {
			continue
		}
		if err != nil {
			t.Fatalf("read %s at %d: %v", name, class.version, err)
		}
		for _, issue := range issues {
			described[issue] = true
		}
	}
	if read == 0 {
		t.Fatalf("the precheck reads no class named %s", name)
	}
	return described
}

func migrationTaking(t *testing.T, st *Store, name, row string, members, quiet []string) map[string]int64 {
	t.Helper()
	described := classDescribes(t, st, name)
	for _, issue := range members {
		if !described[issue] {
			t.Fatalf("before any migration %s does not describe %s, which its fixture seeds as a row of it", name, issue)
		}
	}
	for _, issue := range quiet {
		if described[issue] {
			t.Fatalf("before any migration %s describes %s, which its fixture seeds as no row of it", name, issue)
		}
	}
	rowsOf := func() map[string][]string {
		read := map[string][]string{}
		for _, issue := range members {
			read[issue] = rowsAsText(t, st, row, issue)
		}
		return read
	}
	recorded := rowsAsText(t, st, fmt.Sprintf(`select max(version)::text from schema_version where version <> %d`, unembeddedVersion))
	newest, err := strconv.Atoi(recorded[0])
	if err != nil {
		t.Fatalf("read the newest version the store records, %v: %v", recorded, err)
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	taken := map[string]int64{}
	before := rowsOf()
	for _, migration := range all {
		if len(taken) == len(members) {
			break
		}
		if migration.Version <= newest {
			continue
		}
		applyVersion(t, st, migration.Version)
		after, described := rowsOf(), classDescribes(t, st, name)
		for _, issue := range members {
			if _, done := taken[issue]; done || described[issue] {
				continue
			}
			if slices.Equal(before[issue], after[issue]) {
				t.Fatalf("after %s no read of %s describes %s, yet the migration left its row as it was: %v",
					migration.Name, name, issue, after[issue])
			}
			taken[issue] = int64(migration.Version)
		}
		before = after
	}
	for _, issue := range members {
		if _, done := taken[issue]; !done {
			t.Fatalf("no embedded migration takes the row of %s out of %s", issue, name)
		}
	}
	return taken
}

func migrationsNaming(precheck UpgradePrecheck, name string) map[string][]int64 {
	named := map[string][]int64{}
	for _, finding := range precheck.Findings {
		if finding.Condition == name {
			for _, issue := range finding.Issues {
				named[issue] = append(named[issue], finding.Migration)
			}
		}
	}
	for _, note := range precheck.Reported {
		if note.Condition == name {
			for _, issue := range note.Issues {
				named[issue] = append(named[issue], note.Migration)
			}
		}
	}
	return named
}

// Each row of a class that more than one migration takes is named once, under the migration whose
// statements take it. That migration comes from the real migrations, applied one at a time to a
// store that holds the row: the first after which no read of the class describes the row, and
// which rewrote or deleted the row itself. A row the class does not describe is named under none.
func TestEachRowOfASplitClassIsNamedAtTheMigrationThatTakesIt(t *testing.T) {
	t.Parallel()
	queued := func(issue, kind, payload string, release ...string) []string {
		return append([]string{issueRow(issue, "in_progress", "implementing", "", ""), outboxSeed(kind, issue, payload)}, release...)
	}
	recorded := func(issue string) string {
		return fmt.Sprintf(`insert into pod_releases (project, issue, at, issue_release_id)
			select '%s', '%s', now(), m.id from issue_releases m where m.issue = '%s'`, precheckProject, issue, issue)
	}
	beside := func(issue string) string {
		return fmt.Sprintf(`insert into issue_releases (project, issue, generation, boundary_row, started_row, role,
			first_row, last_row, kind, committed, wake_row, suspended)
			select '%s', '%s', 1, max(o.id) + 1, 0, 'implementer', max(o.id) + 1, max(o.id) + 1, 'idle', false, 0, '{}'
			from outbox o where o.issue = '%s'`, precheckProject, issue, issue)
	}
	outboxRow := func(kind string) string {
		return `select to_jsonb(o)::text from outbox o where o.issue = $1 and o.kind = '` + kind + `'`
	}
	stopped := func(issue, by string) []string { return keptPhaseTask(by)(issue, "in_progress", 0) }
	for name, tc := range map[string]struct {
		row            string
		members, quiet map[string][]string
	}{
		"release.queued.teardown": {
			row: outboxRow("issue_release"),
			members: map[string][]string{
				"PROOF-1": queued("PROOF-1", "issue_release", `{"op":"teardown"}`, releaseOverOutbox("PROOF-1", false)),
				"PROOF-2": queued("PROOF-2", "issue_release", `{"op":"teardown"}`, releaseOverOutbox("PROOF-2", true)),
				"PROOF-3": queued("PROOF-3", "issue_release", `{"op":"teardown"}`),
				"PROOF-4": queued("PROOF-4", "issue_release", `{"op":"teardown"}`, releaseOverOutbox("PROOF-4", false), recorded("PROOF-4")),
				"PROOF-5": queued("PROOF-5", "issue_release", `{"op":"teardown"}`, beside("PROOF-5")),
			},
		},
		"release.queued.workspace_check": {
			row: outboxRow("issue_bundle"),
			members: map[string][]string{
				"PROOF-1": queued("PROOF-1", "issue_bundle", `{}`, releaseOverOutbox("PROOF-1", false)),
				"PROOF-2": queued("PROOF-2", "issue_bundle", `{}`, releaseOverOutbox("PROOF-2", true)),
				"PROOF-3": queued("PROOF-3", "issue_bundle", `{}`),
			},
			quiet: map[string][]string{
				"PROOF-9": queued("PROOF-9", "issue_bundle", `{"close":true}`, releaseOverOutbox("PROOF-9", false)),
			},
		},
		"claim.suspended.kept_phase_task": {
			row: `select to_jsonb(c)::text from claims c where c.issue = $1`,
			members: map[string][]string{
				"PROOF-1": stopped("PROOF-1", "released"),
				"PROOF-2": stopped("PROOF-2", "operator"),
				"PROOF-3": stopped("PROOF-3", "controller"),
				"PROOF-4": stopped("PROOF-4", "project_release"),
			},
			quiet: map[string][]string{"PROOF-9": stopped("PROOF-9", "daemon")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := classStore(t)
			for _, seed := range tc.members {
				execAll(t, st, seed...)
			}
			for _, seed := range tc.quiet {
				execAll(t, st, seed...)
			}
			named := migrationsNaming(precheckRead(t, st, precheckProject), name)
			taken := migrationTaking(t, st, name, tc.row, slices.Sorted(maps.Keys(tc.members)), slices.Sorted(maps.Keys(tc.quiet)))
			for _, issue := range slices.Sorted(maps.Keys(tc.members)) {
				if got := named[issue]; !slices.Equal(got, []int64{taken[issue]}) {
					t.Errorf("the precheck names the row of %s under %s at %v; migration %d takes it", issue, name, got, taken[issue])
				}
			}
			for issue := range tc.quiet {
				if got := named[issue]; len(got) != 0 {
					t.Errorf("the precheck names the row of %s under %s at %v; the class does not describe it", issue, name, got)
				}
			}
		})
	}
}

const ofThisConversion = `conversion_id = (select u.conversion_id from upgrade_cutover u where u.state = 'converted')`

type convertedRecord struct {
	named string
	rows  string
	want  []string
}

func conversionRecordsOfRefusingClasses() map[string][]convertedRecord {
	heldClaim := func(class, reason string) []convertedRecord {
		return []convertedRecord{{
			named: "the hold of the stopped claim",
			rows: `select class || ' ' || token || ' ' || issue || ' ' || role || ' ' || quote_literal(reason)
				from claim_holds where ` + ofThisConversion + ` and issue = '` + classIssue + `' order by token`,
			want: []string{class + " " + claimOf(classIssue) + " " + classIssue + " implementer " + reason},
		}}
	}
	return map[string][]convertedRecord{
		"hold.person": {{
			named: "the person hold of the issue a person held",
			rows: `select issue || ' ' || generation::text || ' plan ' || plan_version::text || ' ' ||
				quote_literal(task) || ' ' || quote_literal(hold_reason)
				from person_holds where ` + ofThisConversion + ` and issue = '` + classIssue + `' order by task`,
			want: []string{classIssue + " 1 plan 0 '' ''"},
		}},
		"claim.suspended.operator":   heldClaim("operator", "''"),
		"claim.suspended.controller": heldClaim("controller", "''"),
		"claim.retired.stop_marked": {{
			named: "the holds of the stopped claim",
			rows: `select class || ' ' || token from claim_holds where ` + ofThisConversion + ` and issue = '` + classIssue + `'
				order by token`,
			want: nil,
		}, {
			named: "the stop mark of the stopped claim",
			rows: `select token || ' ' || state || ' ' || (stopped_start_row > 0)::text from claims
				where issue = '` + classIssue + `' order by token`,
			want: []string{claimOf(classIssue) + " queued true"},
		}},
		"claim.retired.start_outlived": {{
			named: "the start the stop outlived, archived",
			rows: `select relation || ' ' || reason || ' ' || (row_image->'payload'->>'op')
				from upgrade_archived_rows where ` + ofThisConversion + ` and relation = 'outbox'
					and row_image->>'issue' = '` + classIssue + `' order by row_key`,
			want: []string{"outbox superseded start"},
		}, {
			named: "the queued rows of its issue",
			rows:  `select kind from outbox where issue = '` + classIssue + `' order by id`,
			want:  nil,
		}},
		"claim.suspended.kept_phase_task": {{
			named: "the claim whose phase task the conversion keeps",
			rows: `select token || ' ' || state || ' ' || end_kept_task::text from claims
				where issue = '` + classIssue + `' order by token`,
			want: []string{claimOf(classIssue) + " queued true"},
		}},
	}
}

// A class that refuses the cold upgrade path refuses it on a store this build does not convert,
// and on a store it converts the precheck reports the same rows instead. There the conversion
// keeps the stop: the hold, the archived start or the kept phase task stands in the repaired
// schema. Its control is to drop that class's restore from conversionRepairSteps, which leaves
// the record empty.
func TestARefusingClassStopsTheColdUpgradeAndTheConversionKeepsItsStop(t *testing.T) {
	t.Parallel()
	kept := conversionRecordsOfRefusingClasses()
	stops := coldPathStops(t)
	for name, tc := range upgradeClassCases() {
		if !stops[name] {
			continue
		}
		records, named := kept[name]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !named {
				t.Fatalf("the class %s names no record of its stop; each refusing class leaves one the conversion keeps", name)
			}
			seed := append(tc.seed(classIssue, "in_progress", 0), tc.quiet...)

			cold := classStore(t)
			execAll(t, cold, seed...)
			refused := precheckRead(t, cold, precheckProject)
			findings := findingsOfClass(refused, tc.version, name)
			if refused.Status != UpgradeRefused || len(findings) != 1 {
				t.Fatalf("on a store this build does not convert the precheck over %s is %q with the findings %+v; "+
					"want it refused on one finding of the class", name, refused.Status, findings)
			}

			st, dsn := sOldStore(t)
			recordBoot(t, st, precheckProject)
			execAll(t, st, seed...)
			lifted := precheckRead(t, st, precheckProject)
			if check := checkStatus(t, lifted, CheckSuspensionPreservation); check.Status != UpgradeClean {
				t.Fatalf("on a store this build converts the preservation check over %s is %q with the findings %+v; want %q",
					name, check.Status, lifted.Findings, UpgradeClean)
			}
			notes := notesOfClass(lifted, tc.version, name)
			if len(notes) != 2 || notes[0].OutOfWorkflow || !notes[1].OutOfWorkflow {
				t.Fatalf("the converting store reports %+v for %s; want its in-workflow note and then its out-of-workflow note",
					notes, name)
			}
			if notes[0].Rows != findings[0].Rows || !slices.Equal(notes[0].Issues, findings[0].Issues) {
				t.Fatalf("the converting store reports %d rows over %v for %s; want the %d rows over %v the other store refuses",
					notes[0].Rows, notes[0].Issues, name, findings[0].Rows, findings[0].Issues)
			}

			booted := bootingStore(t, dsn, precheckProject)
			applied, err := booted.MigrateForBoot(testwait.Context(t), precheckProject)
			if err != nil || applied == 0 {
				t.Fatalf("the boot's conversion of the store holding a row of %s applied %d, %v; want every pending migration",
					name, applied, err)
			}
			for _, record := range records {
				if got := rowsAsText(t, st, record.rows); !slices.Equal(got, record.want) {
					t.Fatalf("after the conversion of a store holding a row of %s, %s reads %q; want %q",
						name, record.named, got, record.want)
				}
			}
		})
	}
}
