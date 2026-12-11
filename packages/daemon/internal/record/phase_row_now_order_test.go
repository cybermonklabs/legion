package record

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The statements that pick a role's row now (rowNowOrder) put first the row RoleRowNow picks in Go,
// whatever collation the database sorts text in by default. The role's runs raised no entry, so
// both read the entry its rows hold, which a release before this one raised there
// (PhaseRowsEntry); the rows stand level on one entry, so the task decides, and their tasks sort one
// way in Go's byte order, which RoleRowNow compares, and another in a collation of a language:
// en_US passes over `-` and `_` at its first level, and it and ICU sort `B` after `a`. Two rows
// stand level on entry and task at two places, so the later place decides between them, and a row
// on a lower entry with a task above every other keeps the entry first. The same rows ordered with
// the task in such a collation pick another row, which this test would catch: so it fails on any
// server where the order drops its collation, and not only where the database's default is not
// byte order.
func TestTheRowNowOrderPicksRoleRowNowsRowInTheDatabase(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	rows := []PhaseRow{{Issue: issue, Role: claim.RoleImplementer, StepTask: "zz", StepPlace: 9, Entry: 4}}
	for place, task := range []string{"ab", "a-c", "a-b", "A", "a_b", "B"} {
		rows = append(rows, PhaseRow{Issue: issue, Role: claim.RoleImplementer, StepTask: task, StepPlace: place + 1, Entry: 5})
	}
	rows = append(rows, PhaseRow{Issue: issue, Role: claim.RoleImplementer, StepTask: "ab", StepPlace: 7, Entry: 5})
	// step is the task and the place of a row.
	type step struct {
		task  string
		place int
	}
	now := RoleRowNow(rows, nil, issue, claim.RoleImplementer)
	want := step{now.StepTask, now.StepPlace}
	values := make([]string, len(rows))
	args := make([]any, 0, 5*len(rows))
	for i, row := range rows {
		values[i] = fmt.Sprintf("($%d::text, $%d::text, $%d::bigint, $%d::text, $%d::integer)", 5*i+1, 5*i+2, 5*i+3, 5*i+4, 5*i+5)
		args = append(args, row.Issue, string(row.Role), row.Entry, row.StepTask, row.StepPlace)
	}
	// first is the step of the row a statement ordered by order, over the rows named r, puts first.
	first := func(t *testing.T, tx pgx.Tx, order string) step {
		t.Helper()
		var got step
		must(t, tx.QueryRow(t.Context(), `select r.step_task, r.step_place from (values `+strings.Join(values, ", ")+
			`) as r(issue, role, entry, step_task, step_place) order by `+order+` limit 1`, args...).Scan(&got.task, &got.place))
		return got
	}
	order := rowNowOrder("r")
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		// The database's default collation: its provider (c for libc, i for ICU, b for builtin, where
		// the server names one), its ICU or builtin locale, and its libc collation.
		var collation string
		must(t, tx.QueryRow(t.Context(), `select concat_ws(' ', to_jsonb(d)->>'datlocprovider',
			coalesce(to_jsonb(d)->>'datlocale', to_jsonb(d)->>'daticulocale'), d.datcollate)
			from pg_database d where d.datname = current_database()`).Scan(&collation))
		if got := first(t, tx, order); got != want {
			t.Fatalf("the statements' order puts first %+v in a database of collation %s, want %+v, the row RoleRowNow picks", got, collation, want)
		}
		// A collation of a language the server holds, in the database's encoding, preferring CI's.
		var language string
		err := tx.QueryRow(t.Context(), `select collname::text from pg_collation
			where collname::text = any($1::text[]) and collencoding in (-1, (select encoding from pg_database where datname = current_database()))
			order by array_position($1::text[], collname::text) limit 1`,
			[]string{"en_US.utf8", "en_US.UTF-8", "en_US", "en-US-x-icu", "und-x-icu"}).Scan(&language)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Skip("the server holds none of the collations en_US.utf8, en_US.UTF-8, en_US, en-US-x-icu and und-x-icu, " +
				"so the order's collation is held only where the database's default is not byte order")
		}
		must(t, err)
		faulty := strings.Replace(order, `step_task collate "C"`, fmt.Sprintf(`step_task collate %q`, language), 1)
		if faulty == order {
			t.Fatalf("the order %q names no step_task collate \"C\" to replace", order)
		}
		if got := first(t, tx, faulty); got == want {
			t.Fatalf("the order with the task in collation %s puts first %+v, the row RoleRowNow picks: these rows would not catch an order that drops its collation",
				language, got)
		}
		t.Logf("the database's collation is %s; in %s the order would put first another row than RoleRowNow's %+v", collation, language, want)
	})
}

// Both the stored architect role and its kept implementation role work an owner run. A SQL
// coalesce of those roles loses the architect's entry even though Go's WorksRole retains it.
func TestTheRowNowOrderCountsTheOwnersStoredAndWorkedRoles(t *testing.T) {
	t.Parallel()
	records := NewStore()
	issue := issueFixture("LEGION-1")
	owner, err := OwnerClaim(issue)
	must(t, err)
	inTx(t, migratedStore(t), func(tx pgx.Tx) {
		ctx := t.Context()
		must(t, records.PutIssue(ctx, tx, issue))
		version := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
			Source: PlanSourceOwner, GivenBy: owner, GivenAt: planGivenAt}
		tasks := []PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskWaiting}}
		steps := []PlanStep{
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "owner"},
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: 2, Role: "implementer", Type: "implementation", AgentKey: "owner"},
		}
		putPlan(t, tx, version, tasks, steps)
		stored := readPlan(t, tx, issue.Key, issue.Generation)
		for i, position := range []int{2, 1} {
			run, err := records.StartRun(ctx, tx, stored.Tasks[0].ID, TaskPlace{Kind: PlaceStep, Position: position},
				RunStart{Claim: owner, StartedAt: planGivenAt, Entry: RunEntry{Entry: int64(i + 2)},
					Record: func(ref StepRef) StepRecord {
						return StepRecord{ID: uuid.NewString(), Task: "a", Kind: PlaceStep, Step: position,
							Role: "implementer", Type: "implementation", Agent: string(owner), Generation: ref.Generation()}
					}})
			must(t, err)
			if run.Role != claim.RoleArchitect || run.Kept.Role != "implementer" {
				t.Fatalf("stored owner run = %+v", run)
			}
			_, _, err = records.EndRun(ctx, tx, run.Ref, "")
			must(t, err)
		}
		runs, err := records.EntryRuns(ctx, tx, []string{issue.Key})
		must(t, err)
		for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
			rows := []PhaseRow{
				{Issue: issue.Key, Role: role, StepTask: "a", StepPlace: 1},
				{Issue: issue.Key, Role: role, StepTask: "a", StepPlace: 2},
			}
			want := RoleRowNow(rows, runs, issue.Key, role)
			var got int
			must(t, tx.QueryRow(ctx, `select r.step_place from
				(values ($1::text, $2::text, 0::bigint, 'a'::text, 1), ($1, $2, 0, 'a', 2))
				as r(issue, role, entry, step_task, step_place) order by `+rowNowOrder("r")+` limit 1`,
				issue.Key, string(role)).Scan(&got))
			if want.StepPlace != 1 || got != want.StepPlace {
				t.Fatalf("%s row now is Go step %d and SQL step %d, want the stored owner's highest entry at step 1", role, want.StepPlace, got)
			}
		}
	})
}
