package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func seedPersonHolds(t *testing.T, st *Store) {
	t.Helper()
	execAll(t, st, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('TEST-7', 'TEST', 'TEST-7', 'Held work', 'implementing', 2, 'in_progress', 'A', 1),
			('TEST-8', 'TEST', 'TEST-8', 'Other held work', 'implementing', 2, 'in_progress', 'B', 1)`,
		`insert into person_holds (conversion_id, issue, generation, plan_version, task, hold_reason, waits_for, held_at)
		select c.conversion_id, h.issue, h.generation, 1, h.task, h.reason, '', now()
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

func TestAReleaseConsumesTheIssuesStandingPersonHoldsOnce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	seedPersonHolds(t, st)
	consume := func(consumption string) []PersonHold {
		var held []PersonHold
		if err := Transact(t.Context(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := takeExclusiveForTest(ctx, tx); err != nil {
				return err
			}
			var err error
			held, err = ConsumePersonHoldsTx(ctx, tx, "TEST-7", "the person alice", consumption)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	if got := personHoldTasks(consume("dispatch-41")); !slices.Equal(got, []string{"TEST-7/", "TEST-7/a"}) {
		t.Fatalf("the release consumed %q, want TEST-7's own hold and task a's", got)
	}
	if got := consume("dispatch-42"); len(got) != 0 {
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
	if _, err := ConsumePersonHoldsTx(t.Context(), nil, "TEST-7", "", "dispatch-43"); err == nil {
		t.Fatal("a consumption that names no actor was accepted")
	}
}
