package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func seedPersonHolds(t *testing.T, st *Store) {
	t.Helper()
	execAll(t, st, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('TEST-7', 'TEST', 'TEST-7', 'Held work', 'implementing', 2, 'in_progress', 'A', 1),
			('TEST-8', 'TEST', 'TEST-8', 'Other held work', 'implementing', 2, 'in_progress', 'B', 1)`,
		`insert into person_holds (conversion_id, issue, generation, plan_version, task, hold_reason, waits_for, held_at, captured_seq)
		select c.conversion_id, h.issue, h.generation, 1, h.task, h.reason, '', now(), 1
		from upgrade_cutover c, (values
			('TEST-7', 2, 'a', 'escalated'),
			('TEST-7', 2, '', ''),
			('TEST-7', 1, 'b', ''),
			('TEST-8', 2, 'c', '')
		) as h (issue, generation, task, reason)
		where c.state <> 'reversed'`)
}

func personHoldTasks(holds []PersonHold) []string {
	var tasks []string
	for _, h := range holds {
		tasks = append(tasks, h.Issue+"/"+h.Task)
	}
	slices.Sort(tasks)
	return tasks
}

func TestThePersonHoldsOfAnIssueStandAtItsCurrentGenerationOnly(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedPersonHolds(t, st)
	holds, err := ReadStandingPersonHolds(t.Context(), st.pool, "TEST-7")
	if err != nil {
		t.Fatal(err)
	}
	if got := personHoldTasks(holds); !slices.Equal(got, []string{"TEST-7/", "TEST-7/a"}) {
		t.Fatalf("standing person holds of TEST-7 = %q, want its own and task a's at generation 2, not task b's at generation 1", got)
	}
	if holds, err := ReadStandingPersonHolds(t.Context(), st.pool, "TEST-9"); err != nil || len(holds) != 0 {
		t.Fatalf("standing person holds of an issue the store lacks = %v, %v, want none", holds, err)
	}
}

func consumePersonHolds(t *testing.T, st *Store, consumption string, seq int64) []PersonHold {
	t.Helper()
	var held []PersonHold
	if err := Transact(t.Context(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := takeExclusiveForTest(ctx, tx); err != nil {
			return err
		}
		var err error
		held, err = ConsumePersonHoldsTx(ctx, tx, "TEST-7", "the person alice", consumption, seq)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestAReleaseConsumesOnlyThePersonHoldsCapturedBeforeItsEvent(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedPersonHolds(t, st)
	execAll(t, st, `update person_holds set captured_seq = 6 where issue = 'TEST-7'`)
	for _, seq := range []int64{5, 6} {
		if got := consumePersonHolds(t, st, fmt.Sprintf("dispatch-%d", seq), seq); len(got) != 0 {
			t.Fatalf("a release of event %d consumed %q, want nothing: the holds were captured when the store had taken event 6",
				seq, personHoldTasks(got))
		}
	}
	if got := personHoldTasks(consumePersonHolds(t, st, "dispatch-7", 7)); !slices.Equal(got, []string{"TEST-7/", "TEST-7/a"}) {
		t.Fatalf("a release of event 7 consumed %q, want TEST-7's own hold and task a's", got)
	}
}

func TestAReleaseLeavesStandingExactlyThePersonHoldsItDoesNotConsume(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedPersonHolds(t, st)
	execAll(t, st, `update person_holds set captured_seq = case task when '' then 5 else 6 end where issue = 'TEST-7'`)
	var standing []CapturedPersonHold
	var consumed []PersonHold
	if err := Transact(t.Context(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := takeExclusiveForTest(ctx, tx); err != nil {
			return err
		}
		var err error
		if standing, err = PersonHoldsCapturedSinceTx(ctx, tx, "TEST-7", 6); err != nil {
			return err
		}
		consumed, err = ConsumePersonHoldsTx(ctx, tx, "TEST-7", "the person alice", "dispatch-6", 6)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, h := range standing {
		left = append(left, h.Issue+"/"+h.Task)
	}
	if got := personHoldTasks(consumed); !slices.Equal(got, []string{"TEST-7/"}) || !slices.Equal(left, []string{"TEST-7/a"}) {
		t.Fatalf("a release of event 6 consumed %q and left %q standing, want it to consume the hold captured at event 5 alone and leave task a's, captured at event 6",
			got, left)
	}
}

func TestAReleaseConsumesTheIssuesStandingPersonHoldsOnce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedPersonHolds(t, st)
	if got := personHoldTasks(consumePersonHolds(t, st, "dispatch-41", 41)); !slices.Equal(got, []string{"TEST-7/", "TEST-7/a"}) {
		t.Fatalf("the release consumed %q, want TEST-7's own hold and task a's", got)
	}
	if got := consumePersonHolds(t, st, "dispatch-42", 42); len(got) != 0 {
		t.Fatalf("the repeated release consumed %q, want nothing more", personHoldTasks(got))
	}
	rows, err := st.Pool().Query(t.Context(), `select issue || '/' || task || '/' || coalesce(consumed_by, '-') || '/' || coalesce(consumption_id, '-')
		|| '/' || (consumed_at is not null)::text from person_holds order by issue, generation, task`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"TEST-7/b/-/-/false",
		"TEST-7//the person alice/dispatch-41/true",
		"TEST-7/a/the person alice/dispatch-41/true",
		"TEST-8/c/-/-/false",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("person holds after two releases = %q, want %q", got, want)
	}
	if _, err := ConsumePersonHoldsTx(t.Context(), nil, "TEST-7", "", "dispatch-43", 43); err == nil {
		t.Fatal("a consumption that names no actor was accepted")
	}
}

func TestAReplayedReleaseTakesNoLaterPersonHoldOfTheIssue(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedPersonHolds(t, st)
	if got := personHoldTasks(consumePersonHolds(t, st, "dispatch-41", 41)); !slices.Equal(got, []string{"TEST-7/", "TEST-7/a"}) {
		t.Fatalf("the first release consumed %q, want TEST-7's own hold and task a's", got)
	}
	execAll(t, st, append(slices.Clone(secondConversion), `insert into person_holds (conversion_id, issue, generation, plan_version, task,
			hold_reason, waits_for, held_at, captured_seq)
		select c.conversion_id, 'TEST-7', 2, 1, h.task, '', '', now(), 1 from upgrade_cutover c, (values (''), ('a')) as h (task)
		where c.state = 'converted'`)...)
	rows := func() []string {
		t.Helper()
		rows, err := st.Pool().Query(t.Context(), `select c.state || '/' || h.issue || '/' || h.generation || '/' || h.task || '/'
			|| coalesce(h.consumption_id, '-') from person_holds h join upgrade_cutover c using (conversion_id)
			order by c.state, h.issue, h.generation, h.task`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := []string{"reversed/TEST-7/1/b/-", "reversed/TEST-7/2//dispatch-41", "reversed/TEST-7/2/a/dispatch-41", "reversed/TEST-8/2/c/-"}

	if got := consumePersonHolds(t, st, "dispatch-41", 41); len(got) != 0 {
		t.Fatalf("the replayed release consumed %q, want nothing: its consumption is the first conversion's", personHoldTasks(got))
	}
	if got, want := rows(), append([]string{"converted/TEST-7/2//-", "converted/TEST-7/2/a/-"}, first...); !slices.Equal(got, want) {
		t.Fatalf("person holds after the replayed release = %q, want %q", got, want)
	}

	if got := personHoldTasks(consumePersonHolds(t, st, "dispatch-57", 57)); !slices.Equal(got, []string{"TEST-7/", "TEST-7/a"}) {
		t.Fatalf("a new release consumed %q, want the second conversion's holds of TEST-7", got)
	}
	if got, want := rows(), append([]string{"converted/TEST-7/2//dispatch-57", "converted/TEST-7/2/a/dispatch-57"}, first...); !slices.Equal(got, want) {
		t.Fatalf("person holds after a new release = %q, want %q", got, want)
	}
}

func TestTheUpgradeRepairsWayBackRunsOverHoldsAlreadyConsumed(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	execAll(t, st, `insert into person_holds (conversion_id, issue, generation, plan_version, held_at, captured_seq,
			consumed_at, consumed_by, consumption_id)
		select conversion_id, 'TEST-7', 1, 1, now(), 1, now(), 'person alice', 'dispatch-4' from upgrade_cutover`,
		`insert into claim_holds (conversion_id, token, class, project, role, tree_epoch, claim_generation, held_at,
			consumed_at, consumed_by, consumed_by_session, consumption_id)
		select conversion_id, 'legion-test-test-7-implementer', 'operator', 'TEST', 'implementer', 1, 1, now(),
			now(), 'operator', '', 'resume-1' from upgrade_cutover`)
	if _, err := st.Pool().Exec(t.Context(), wayBackOf(t, migrations.UpgradeRepair, "upgrade repair")); err != nil {
		t.Fatalf("the way back over a consumed person hold and a consumed claim hold = %v, want it to run", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = $1`, migrations.UpgradeRepair); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the way back left version rows %q, want the repair's gone", got)
	}
}

func TestTheUpgradeRepairGivesAPersonHoldAnEarlierRunWroteItsIssuesSequence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	execAll(t, st, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('TEST-7', 'TEST', 'TEST-7', 'Held work', 'implementing', 1, 'in_progress', 'A', 4),
			('TEST-8', 'TEST', 'TEST-8', 'Other held work', 'implementing', 1, 'in_progress', 'B', 3)`,
		`insert into dispatch_issues (key, project, status, dispatch_seq, applied_seq) values ('TEST-7', 'TEST', 'in_progress', 9, 9)`,
		`alter table person_holds drop column captured_seq`,
		`insert into person_holds (conversion_id, issue, generation, plan_version, held_at)
		select conversion_id, issue, 1, 1, now() from upgrade_cutover, (values ('TEST-7'), ('TEST-8')) as h (issue)`)
	if _, err := st.Pool().Exec(ctx, upgradeRepairMigration(t).SQL); err != nil {
		t.Fatalf("run the repair again over holds an earlier run wrote: %v", err)
	}
	if got, want := rowsAsText(t, st, `select issue || '/' || captured_seq from person_holds order by issue`), []string{"TEST-7/9", "TEST-8/3"}; !slices.Equal(got, want) {
		t.Fatalf("captured sequences = %q, want %q: the greater of each issue's applied Dispatch sequence and its record's", got, want)
	}
	if _, err := st.Pool().Exec(ctx, `insert into person_holds (conversion_id, issue, generation, plan_version, held_at)
		select conversion_id, 'TEST-7', 1, 1, now() from upgrade_cutover`); err == nil {
		t.Fatal("a person hold with no captured sequence was written")
	}
	execAll(t, st, `update person_holds set consumed_at = now(), consumed_by = 'person alice', consumption_id = 'dispatch-10'`,
		wayBackOf(t, migrations.UpgradeRepair, "upgrade repair"))
	if got := rowsAsText(t, st, `select coalesce(to_regclass('person_holds')::text, '')`); !slices.Equal(got, []string{""}) {
		t.Fatalf("after the way back the table %q stands, want none", got)
	}
	if _, err := st.migrate(ctx, everyMigrationBut(t, 0)); err != nil {
		t.Fatalf("roll forward again: %v", err)
	}
	if got := rowsAsText(t, st, `select is_nullable from information_schema.columns
		where table_name = 'person_holds' and column_name = 'captured_seq'`); !slices.Equal(got, []string{"NO"}) {
		t.Fatalf("captured_seq after rolling forward again is nullable %q, want a required column", got)
	}
}
