package waysback

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func plantedMigration(version int, name string, header ...string) migrations.Migration {
	lines := []string{"-- " + name + ".up.sql — a migration of the runner's tests.", "--"}
	for _, line := range header {
		lines = append(lines, strings.TrimRight("-- "+line, " "))
	}
	return migrations.Migration{Version: version, Name: name + ".up.sql", SQL: strings.Join(append(lines, "select 1;"), "\n") + "\n"}
}

func withWayBack(version int, name string, statements ...string) migrations.Migration {
	return plantedMigration(version, name, slices.Concat([]string{"begin;"}, statements, []string{"commit;"})...)
}

func withNoWayBack(version int, name string, prose ...string) migrations.Migration {
	return plantedMigration(version, name, append(prose, "", "It carries no way back.")...)
}

func stepNames(steps []step) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Migration.Name
	}
	return names
}

func TestTheRunnerSelectsBySetsAndOrdersByWhatTheStoreApplied(t *testing.T) {
	t.Parallel()
	newer := []migrations.Migration{
		withWayBack(1, "0001_a", "drop table a;", "delete from schema_version where version = 1;"),
		withNoWayBack(2, "0002_b"),
		withWayBack(3, "0003_c", "drop table c;", "delete from schema_version where version = 3;"),
		withWayBack(4, "0004_d", "drop table d;", "delete from schema_version where version = 4;"),
		withNoWayBack(5, "0005_e"),
		withWayBack(6, "0006_f", "drop table f;", "delete from schema_version where version = 6;"),
	}
	at := func(minute int) time.Time { return time.Date(2026, 12, 30, 12, minute, 0, 0, time.UTC) }
	// The earlier release held 1, 2 and 4. 3 landed late, under the newer release, below 4; 5 and 6 came
	// with it, 3 and 5 in one moment.
	recorded := []recordedVersion{{4, at(2)}, {1, at(1)}, {5, at(3)}, {6, at(4)}, {2, at(1)}, {3, at(3)}}
	steps, refusals := selectSteps(recorded, []int{1, 2, 4}, newer, map[int]Keeping{2: Kept, 5: Kept})
	if len(refusals) != 0 {
		t.Fatalf("the selection refused %q", refusals)
	}
	if got, want := stepNames(steps), []string{"0006_f.up.sql", "0005_e.up.sql", "0003_c.up.sql"}; !slices.Equal(got, want) {
		t.Fatalf("the selection ran %q, want %q: the late 3 by the sets, and 5 before 3 at one moment", got, want)
	}
	if want := []string{"drop table f;", "delete from schema_version where version = 6;"}; steps[1].WayBack != nil || !slices.Equal(steps[0].WayBack, want) {
		t.Fatalf("the ways back read %q and %q; want 0006_f's statements without begin and commit, and none for 0005_e", steps[0].WayBack, steps[1].WayBack)
	}
	// --plan prints the selection, and an operator who runs the rollback by hand takes the ways back
	// in the order it lists them (legiond ways-back --help: "the way back of each migration it lists,
	// in its order"). So the plan lists the migrations in the order of the selection, which is the
	// order of the run's Result.Selected and of its ways back.
	var plan strings.Builder
	(&runner{out: &plan}).printPlan(steps)
	var listed []string
	for line := range strings.SplitSeq(plan.String(), "\n") {
		if name, _, ok := strings.Cut(line, ": "); ok && strings.HasPrefix(name, "  ") {
			listed = append(listed, strings.TrimPrefix(name, "  "))
		}
	}
	if want := []string{"0006_f", "0005_e", "0003_c"}; !slices.Equal(listed, want) {
		t.Fatalf("the plan lists the migrations %q, want %q, the order of the selection:\n%s", listed, want, plan.String())
	}
}

func TestTheRunnerRefusesASelectionThatIsNotAnEarlierRelease(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	newer := []migrations.Migration{withWayBack(1, "0001_a", "drop table a;"), withWayBack(2, "0002_b", "drop table b;")}
	for _, tc := range []struct {
		name     string
		recorded []recordedVersion
		target   []int
		says     string
	}{
		{"a store of a newer release", []recordedVersion{{1, at}, {2, at}, {9, at}}, []int{1}, "9"},
		{"a target this release does not hold", []recordedVersion{{1, at}, {2, at}}, []int{1, 8}, "8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, refusals := selectSteps(tc.recorded, tc.target, newer, nil)
			if !slices.ContainsFunc(refusals, func(refusal string) bool { return strings.Contains(refusal, tc.says) }) {
				t.Fatalf("the selection refused %q, want a refusal naming %s", refusals, tc.says)
			}
		})
	}
}

func TestTheRunnerRefusesARollbackThatNeedsBlockAOfDoneByChecks(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	newer := []migrations.Migration{
		withWayBack(doneByChecks, "20261201223437_done_by_checks", "drop table done;"),
		withWayBack(treeRun, "20261204000400_tree_run", "drop table runs;"),
	}
	_, refusals := selectSteps([]recordedVersion{{doneByChecks, at}, {treeRun, at}}, []int{doneByChecks}, newer, nil)
	if !slices.ContainsFunc(refusals, func(refusal string) bool {
		return strings.Contains(refusal, "20261201223437_done_by_checks") && strings.Contains(refusal, "block A")
	}) {
		t.Fatalf("the selection refused %q, want the block A of 20261201223437_done_by_checks refused by name", refusals)
	}
}

func TestTheRunnerMarksEachStepItCannotRun(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	newer := []migrations.Migration{
		withWayBack(1, "0001_a", "drop table a;"),
		withWayBack(2, "0002_placeholder", "update outbox set payload = '{}' where project = '<PROJECT>';"),
		withNoWayBack(3, "0003_restore", "A rollback past it needs the database restored from a backup."),
		withNoWayBack(4, "0004_kept", "Earlier daemons ignore the column."),
		withNoWayBack(5, "0005_unclassified", "Earlier daemons ignore the column."),
		withNoWayBack(6, "0006_snapshot", "Recover the store from the pre-upgrade snapshot."),
		withNoWayBack(7, "0007_classified_restore", "Earlier daemons cannot read the table it rewrites."),
		withNoWayBack(8, "0008_kept_but_asks", "A rollback past it needs the database restored from a backup."),
		// The last paragraph of its header is no way back, and does not say it carries none.
		plantedMigration(9, "0009_malformed", "begin;", "drop table i;", "", "Earlier daemons ignore the column."),
	}
	keeping := map[int]Keeping{4: Kept, 7: Restore, 8: Kept, 9: Kept}
	recorded := []recordedVersion{{1, at}, {2, at}, {3, at}, {4, at}, {5, at}, {6, at}, {7, at}, {8, at}, {9, at}}
	steps, refusals := selectSteps(recorded, []int{1}, newer, keeping)
	if len(refusals) != 0 {
		t.Fatalf("the selection refused %q", refusals)
	}
	refused := map[string]string{}
	for _, s := range steps {
		refused[strings.TrimSuffix(s.Migration.Name, ".up.sql")] = s.Refusal
	}
	for name, says := range map[string][]string{
		"0002_placeholder": {"<PROJECT>"},
		// No entry of the table, and a sentence that asks for a restore: the refusal quotes it.
		"0003_restore": {"NoWayBack", "restored from a backup"},
		// No entry of the table, and no sentence the runner reads as a restore.
		"0005_unclassified": {"NoWayBack"},
		"0006_snapshot":     {"NoWayBack"},
		// The table says Restore, and its header does not ask for one: the refusal names the table's word.
		"0007_classified_restore": {"NoWayBack says Restore", "restore the database from a backup"},
		// The table keeps it, and its header asks for a restore: the runner trusts neither alone.
		"0008_kept_but_asks": {"restored from a backup"},
		// The table keeps it, and the runner still refuses a header it cannot read.
		"0009_malformed": {"holds no way back"},
	} {
		for _, say := range says {
			if !strings.Contains(refused[name], say) {
				t.Errorf("%s is refused for %q, want a refusal that says %q", name, refused[name], say)
			}
		}
	}
	if refused["0004_kept"] != "" {
		t.Errorf("0004_kept, which the table keeps and whose header asks for no restore, is refused for %q", refused["0004_kept"])
	}
}

// TestTheRunnerReadsWhetherAWayBackChangesWhatEveryProjectShares reads each step's scope from the
// text of its way back, whether the runner runs it or leaves it for the hand: a way back changes
// what every project shares unless each of its statements is a DELETE or an UPDATE of one table
// whose WHERE holds, joined by AND, the table's rows to the project. A mention of <PROJECT>
// elsewhere proves nothing, and a text the runner cannot read in full is shared.
func TestTheRunnerReadsWhetherAWayBackChangesWhatEveryProjectShares(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		migration migrations.Migration
		shared    bool
	}{
		{withWayBack(1, "0001_runs", "drop table a;", "delete from schema_version where version = 1;"), true},
		{withWayBack(2, "0002_drops_by_hand", "drop table b;", "delete from outbox where split_part(issue, '-', 1) = '<PROJECT>';"), true},
		{withWayBack(3, "0003_ledger_by_hand", "delete from outbox where split_part(issue, '-', 1) = '<PROJECT>';", "delete from schema_version where version = 3;"), true},
		// A comment that names <PROJECT> does not make the drop after it one project's.
		{plantedMigration(4, "0004_commented", "-- Block A, with <PROJECT> its key.", "delete from outbox where project = '<PROJECT>';", "-- Block B, once.", "alter table c drop column d;"), true},
		{plantedMigration(5, "0005_rows_by_hand", "delete from outbox where split_part(issue, '-', 1) = '<PROJECT>';", "update issues set hold_reason = null where project = '<PROJECT>';"), false},
		// A DO block runs what its body says, whatever it names.
		{withWayBack(6, "0006_do_block_in_one_transaction", "do $$ begin perform 1 from issues where project = '<PROJECT>'; end $$;", "delete from intake_failures where project = '<PROJECT>';"), true},
		{withNoWayBack(7, "0007_none"), false},
		{plantedMigration(8, "0008_notice_then_drop", "do $$ begin raise notice 'taking back <PROJECT>'; alter table review_shared_scope drop column payload; end $$;"), true},
		{plantedMigration(9, "0009_every_other_project", "update review_shared_scope set marker = 1 where project <> '<PROJECT>';"), true},
		{withWayBack(10, "0010_rows_of_one_project",
			"-- The plan records of one project.",
			"delete from outbox where kind = 'plan_record' and split_part(issue, '-', 1) = '<PROJECT>';",
			`update outbox set payload = jsonb_set(payload, '{kind}', '"ordinary"') where kind = 'x' and payload->>'kind' = 'y'`,
			"  and split_part(issue, '-', 1) = '<PROJECT>';"), false},
		{plantedMigration(11, "0011_or_every_row", "delete from outbox where kind = 'x' or kind = 'y' and project = '<PROJECT>';"), true},
		{plantedMigration(12, "0012_moves_a_row", "update issues set project = 'OTHER' where project = '<PROJECT>';"), true},
		{plantedMigration(13, "0013_calls_a_function", "update issues set hold_reason = refresh_every_project() where project = '<PROJECT>';"), true},
		// With a FROM, an unqualified project could be a column of another table of the FROM.
		{plantedMigration(14, "0014_joins", "update issues set hold_reason = null from outbox where project = '<PROJECT>';"), true},
		{plantedMigration(15, "0015_case", "delete from outbox where case when kind = 'x' and project = '<PROJECT>' and true then true else true end;"), true},
		{plantedMigration(16, "0016_not_equal", "delete from outbox where kind = 'x' and project <> '<PROJECT>';"), true},
		{plantedMigration(17, "0017_issues_of_the_project", "delete from outbox where kind = 'x' and issue in (select key from issues where project = '<PROJECT>');"), false},
		{plantedMigration(18, "0018_dollar_quote", "delete from outbox where project = '<PROJECT>' and kind = $k$x$k$;"), true},
		{plantedMigration(19, "0019_joined_to_the_projects_issues", "update production_checks as c set closed_at = now(), look_open = false from issues as i",
			"where c.issue = i.key and c.closed_at is null and i.project = '<PROJECT>' and i.status not in ('done', 'backlog');"), false},
		// Every check of every project, once the project holds an issue.
		{plantedMigration(20, "0020_not_joined", "update production_checks as c set closed_at = now() from issues as i where c.closed_at is null and i.project = '<PROJECT>';"), true},
		{plantedMigration(21, "0021_joined_to_another_project", "update production_checks as c set closed_at = now() from issues as i where c.issue = i.key and i.project <> '<PROJECT>';"), true},
		{plantedMigration(22, "0022_check_of_a_column", "alter table outbox add constraint outbox_project check (split_part(issue, '-', 1) <> '<PROJECT>');"), true},
		{plantedMigration(23, "0023_partial_index", "create index outbox_of_the_project on outbox (id) where project = '<PROJECT>';"), true},
		{plantedMigration(24, "0024_column_default", "alter table issues alter column hold_reason set default '<PROJECT>';"), true},
		{plantedMigration(25, "0025_sequence", "select setval('outbox_id_seq', (select max(id) from outbox where split_part(issue, '-', 1) = '<PROJECT>'));"), true},
		{plantedMigration(26, "0026_every_row", "update issues set hold_reason = '<PROJECT>';"), true},
		{plantedMigration(27, "0027_common_table", "with gone as (delete from schema_version where version = 5 returning 1) delete from outbox where split_part(issue, '-', 1) = '<PROJECT>';"), true},
		// The comment names <PROJECT>; the statement after it drops a column every project shares.
		{plantedMigration(28, "0028_comment_before_a_drop", "-- once for <PROJECT>:", "alter table c drop column d;"), true},
		{plantedMigration(29, "0029_open_quote", "delete from outbox where split_part(issue, '-', 1) = '<PROJECT>;"), true},
		{plantedMigration(30, "0030_open_dollar_quote", "delete from outbox where project = '<PROJECT>' and kind = $$x;"), true},
		// A block comment hides its text from PostgreSQL: this deletes the rows of every project.
		{plantedMigration(37, "0037_block_comment_hides_the_key", "delete from outbox where true /* and project = '<PROJECT>' and */ and true;"), true},
		// A condition on the key is a whole term: this one also takes each row whose project is null.
		{plantedMigration(38, "0038_more_than_the_key", "delete from outbox where project = '<PROJECT>' is not false;"), true},
		// The rule reads no BETWEEN, whose AND joins no two conditions, and no string with a prefix,
		// whose escapes it does not read: each statement with one is shared.
		{plantedMigration(39, "0039_between", "delete from outbox where issue between 'A' and 'Z' and project = '<PROJECT>';"), true},
		{plantedMigration(40, "0040_escape_string", `delete from outbox where project = '<PROJECT>' and kind = E'\\';`), true},
		{plantedMigration(41, "0041_unicode_string", `delete from outbox where project = '<PROJECT>' and kind = U&'\0041';`), true},
		// SET col = DEFAULT runs the column's default, which can call a function that writes the rows
		// of every project; a constant runs nothing.
		{plantedMigration(42, "0042_column_default", "update review_control set counter = default where project = '<PROJECT>';"), true},
		{plantedMigration(43, "0043_constant", "update review_control set counter = 1 where project = '<PROJECT>';"), false},
	} {
		s := stepOf(tc.migration, Kept)
		if s.Shared != tc.shared {
			t.Errorf("%s: Shared = %t (runs %t, refused %q), want %t", tc.migration.Name, s.Shared, s.WayBack != nil, s.Refusal, tc.shared)
		}
	}
	// A step the runner refuses with no way back that it reads, whose answer is a restore of the
	// database or hand work of unknown scope, changes every project. A migration that NoWayBack
	// keeps, with no way back, changes nothing.
	const asks = "A rollback past it needs the database restored from a backup taken before it applied."
	for _, tc := range []struct {
		migration migrations.Migration
		keeping   Keeping
		shared    bool
	}{
		{withNoWayBack(31, "0031_restore"), Restore, true},
		{withNoWayBack(32, "0032_unclassified"), 0, true},
		{withNoWayBack(33, "0033_unclassified_asks_for_a_restore", asks), 0, true},
		{withNoWayBack(34, "0034_kept_asks_for_a_restore", asks), Kept, true},
		{plantedMigration(35, "0035_unreadable", "It takes nothing back, and says no more."), Kept, true},
		{withNoWayBack(36, "0036_kept"), Kept, false},
	} {
		s := stepOf(tc.migration, tc.keeping)
		if (s.Refusal != "") != tc.shared || s.Shared != tc.shared {
			t.Errorf("%s: Shared = %t (refused %q), want %t", tc.migration.Name, s.Shared, s.Refusal, tc.shared)
		}
	}
	// The store's own migrations: each way back that the runner runs is shared, each migration it
	// refuses is shared but for exactly these seven ways back, which change the rows of one project
	// alone, and each migration that NoWayBack keeps with no way back is not. A rule that reads one
	// more as local, or one fewer, fails here.
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var local []string
	for _, m := range all {
		switch s := stepOf(m, NoWayBack[m.Version]); {
		case s.WayBack != nil && !s.Shared:
			t.Errorf("%s: the runner runs its way back, and Shared = false", m.Name)
		case s.WayBack == nil && s.Refusal == "" && s.Shared:
			t.Errorf("%s: NoWayBack keeps it and it carries no way back, and Shared = true", m.Name)
		case s.Refusal != "" && !s.Shared:
			local = append(local, migrationName(m))
		}
	}
	slices.Sort(local)
	if want := []string{
		"20261117023932_outbox_kinds_with_the_plan_record",
		"20261120012547_set_back_observed_seq",
		"20261120144241_intake_failures",
		"20261127171352_production_check_look_id",
		"20261127204213_design_gate_verdict",
		"20261201135504_slot_binding",
		"20261207052802_status_write_ids",
	}; !slices.Equal(local, want) {
		t.Errorf("the ways back left for the hand that change one project's rows are %q, want %q", local, want)
	}
}

// TestTheRunnerReadsTheTablesAWayBackOfOneProjectsRowsChangesByName reads what each statement of a
// way back of one project's rows changes, for the runner to ask the database what else the change
// reaches: the table by its name, which the database knows, not by the alias the statement reads it
// by; and the names in the statement that the database finds by the search path, or in the schema
// the text gives them: a call, a type and a relation with that schema, whose last part can be a
// keyword. A way back that is not one project's rows by its text changes nothing the runner asks
// about.
func TestTheRunnerReadsTheTablesAWayBackOfOneProjectsRowsChangesByName(t *testing.T) {
	t.Parallel()
	block := "begin;\n" +
		"delete from outbox as o where o.project = '<PROJECT>';\n" +
		"update issues i set hold_reason = null where i.project = '<PROJECT>';\n" +
		"update design_gates g set approved_version = 1 from issues j where g.issue = j.key and j.project = '<PROJECT>';\n" +
		"update outbox set payload = pg_catalog.jsonb_set(payload - 'x'::public.review_key, '{k}', '1'), note = review_other.now() where project = '<PROJECT>' and exists (select 1 from public.review_reads r, review_other.where w, public.review_more as m where r.project = '<PROJECT>' and review_other.where(1));\n" +
		"commit;\n"
	want := []change{{table: "outbox", delete: true}, {table: "issues"}, {table: "design_gates"}, {table: "outbox"}}
	changes, local := localChanges(block)
	if !local || !slices.EqualFunc(changes, want, func(got, want change) bool { return got.table == want.table && got.delete == want.delete }) {
		t.Fatalf("localChanges = %+v, %t; want the tables and deletes of %+v, true", changes, local, want)
	}
	if reads := changes[2].reads; !slices.Equal(reads, []string{"issues"}) {
		t.Errorf("the update of design_gates reads %q, want issues: the table it changes is no read", reads)
	}
	last := changes[3]
	if want := []string{"exists", "pg_catalog.jsonb_set", "review_other.now", "review_other.where"}; !slices.Equal(last.calls, want) {
		t.Errorf("the last update calls %q, want %q: each call with the schema its text gives it", last.calls, want)
	}
	if !slices.Contains(last.operators, "-") || !slices.Contains(last.operators, "~~") || !slices.Contains(last.operators, "~") || !slices.Contains(last.operators, "!~") ||
		!slices.Equal(last.types, []string{"public.review_key"}) || !slices.Equal(last.reads, []string{"public.review_more", "public.review_reads", "review_other.where"}) {
		t.Errorf("the last update uses %q, names the types %q and reads %q; want - and the operators PostgreSQL finds by name, among them ~~ of LIKE and ~ and !~ of SIMILAR TO, public.review_key, and public.review_more, public.review_reads and review_other.where",
			last.operators, last.types, last.reads)
	}
	if changes, local := localChanges("update outbox o set payload = '{}' where o.project <> '<PROJECT>';"); local || changes != nil {
		t.Errorf("localChanges of an update of every other project = %+v, %t; want nil, false", changes, local)
	}
}

// TestTheRunnerReadsEachRelationThatAWayBackOfOneProjectsRowsReads reads the relations that a way
// back of one project's rows reads, in each place where SQL names one: each item of a FROM list,
// whatever item comes before it (a JOIN and its ON condition, a table with a star, a function, a
// LATERAL function, a subquery, or a JOIN in parentheses), each table that a JOIN names, and the
// table of a TABLE command. The runner asks the database about each relation (readCheck), so one
// that it misses can run code that changes the rows of other projects. A FROM list that the runner
// cannot read in full leaves the way back shared; the FROM of IS DISTINCT FROM lists nothing.
func TestTheRunnerReadsEachRelationThatAWayBackOfOneProjectsRowsReads(t *testing.T) {
	t.Parallel()
	const update = "update outbox set kind = 'x' where project = '<PROJECT>' and exists "
	for _, tc := range []struct {
		name, query string
		// reads are the relations that the update reads but outbox; nil where it is shared.
		reads []string
	}{
		{"a FROM of one relation", "(select 1 from review_v)", []string{"review_v"}},
		{"a TABLE command", "(table review_other.read_effect)", []string{"review_other.read_effect"}},
		{"a TABLE command of ONLY a table", "(table only review_v)", []string{"review_v"}},
		{"a TABLE command of a table with a star", "(table review_v *)", []string{"review_v"}},
		{"a TABLE command whose name is a keyword", "(table review_other.where)", []string{"review_other.where"}},
		{"a TABLE command after UNION ALL", "(select * from review_a union all table review_v)", []string{"review_a", "review_v"}},
		{"an item after a JOIN and its ON condition", "(select 1 from review_a join review_b on true, review_v)", []string{"review_a", "review_b", "review_v"}},
		{"an item after a JOIN whose ON condition compares columns", "(select 1 from review_a a join review_b b on b.id = a.id, review_v)", []string{"review_a", "review_b", "review_v"}},
		{"an item after a LEFT OUTER JOIN", "(select 1 from review_a left outer join review_b on true, review_v)", []string{"review_a", "review_b", "review_v"}},
		{"an item after a NATURAL JOIN and a CROSS JOIN", "(select 1 from review_a natural join review_b cross join review_c, review_v)", []string{"review_a", "review_b", "review_c", "review_v"}},
		{"an item after an ON condition that holds a JOIN in a subquery", "(select 1 from review_a join review_b on exists (select 1 from review_c natural join review_d), review_v)",
			[]string{"review_a", "review_b", "review_c", "review_d", "review_v"}},
		{"an item after a table with a star", "(select 1 from review_a *, review_v)", []string{"review_a", "review_v"}},
		{"an item after a function", "(select 1 from now() n, review_v)", []string{"review_v"}},
		{"an item after a function of pg_catalog WITH ORDINALITY", "(select 1 from pg_catalog.now() with ordinality n, review_v)", []string{"review_v"}},
		{"an item after a LATERAL function", "(select 1 from review_a, lateral now() n, review_v)", []string{"review_a", "review_v"}},
		{"an item after a subquery", "(select 1 from review_a, (select 1) s, review_v)", []string{"review_a", "review_v"}},
		{"the tables of a JOIN in parentheses, and an item after it", "(select 1 from review_a, (review_b cross join review_c) j, review_v)",
			[]string{"review_a", "review_b", "review_c", "review_v"}},
		{"IS DISTINCT FROM", "(select 1 from review_v where review_v.id is not distinct from 1)", []string{"review_v"}},
		{"a FROM list that the runner cannot read in full: a table sample", "(select 1 from review_v tablesample now (1))", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			changes, local := localChanges(update + tc.query + ";")
			switch {
			case tc.reads == nil && local:
				t.Errorf("the way back is one project's, reading %q; want it shared: the runner cannot read its FROM list in full, so it cannot say what it reads", changes[0].reads)
			case tc.reads != nil && (!local || len(changes) != 1 || !slices.Equal(changes[0].reads, tc.reads)):
				t.Errorf("localChanges = %+v, %t; want one change that reads %q", changes, local, tc.reads)
			}
		})
	}
}

// TestTheRunnerReadsEveryRelationThatTheFenceReads reads the relations of the fence's bodies, as
// 20261222035058_tree_fence creates them, whose FROM lists hold functions WITH ORDINALITY with the
// names of their columns and JOINs with ON conditions: the runner asks the database about each
// (triggerCheck).
func TestTheRunnerReadsEveryRelationThatTheFenceReads(t *testing.T) {
	t.Parallel()
	want := []string{"claims", "issues", "pull_requests", "pg_attribute", "pg_constraint", "pg_proc", "pg_trigger"}
	if f := fenceBodies(); f.body == "" || !slices.Equal(f.reads, want) {
		t.Errorf("the fence reads %q (body read: %t), want %q: those of legion_tree_fence, then those of legion_fence_cascades", f.reads, f.body != "", want)
	}
}
