package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The row of a role where a task stands: the row of its step there where that step is the role's;
// else the row of the role's latest place before it, the retro and the merge standing after every
// step; else the row of its first step after it, so a read or a write before the role's first step
// reaches that step's row, as the one row of a role did. A role the task gives no place has its row
// at place 0. A row that does not stand yet is the zero row stamped with the role, the task and the
// place it stands at, and a row of no step stands for the role's step until the step's own row
// does. An issue with no plan rows has one row for each role (PhaseRowOf).
func TestPhaseRowAtIsTheRowOfARolesStepWhereTheTaskStands(t *testing.T) {
	t.Parallel()
	steps := []PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "reviewer"}, {Task: "t", Position: 3, Role: "implementer"}}
	rows := []PhaseRow{
		{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Entry: 1},
		{Role: claim.RoleReviewer, StepTask: "t", StepPlace: 2, Entry: 2},
		{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3, Entry: 3},
		{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 0, Entry: 4},
		{Role: claim.RoleImplementer, Entry: 9},
	}
	step := func(position int) TaskPlace { return TaskPlace{Kind: PlaceStep, Position: position} }
	retro, merge := TaskPlace{Kind: PlaceRetro}, TaskPlace{Kind: PlaceMerge}
	for _, tc := range []struct {
		name string
		role claim.Role
		at   TaskPlace
		rows []PhaseRow
		want PhaseRow
	}{
		{"the implementer at its first step", claim.RoleImplementer, step(1), rows, rows[0]},
		{"the implementer while the reviewer's step runs", claim.RoleImplementer, step(2), rows, rows[0]},
		{"the implementer at its second step", claim.RoleImplementer, step(3), rows, rows[2]},
		{"the implementer's second step before its row stands", claim.RoleImplementer, step(3), rows[:2],
			PhaseRow{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3}},
		{"the implementer at the retro", claim.RoleImplementer, retro, rows, rows[3]},
		{"the implementer at the merge reads the retro's row", claim.RoleImplementer, merge, rows, rows[3]},
		{"the implementer at no act reads its first step's row", claim.RoleImplementer, TaskPlace{}, rows, rows[0]},
		{"the reviewer before its step", claim.RoleReviewer, step(1), rows, rows[1]},
		{"the reviewer after its step", claim.RoleReviewer, step(3), rows, rows[1]},
		{"the merger before the merge", claim.RoleMerger, step(2), rows, PhaseRow{Role: claim.RoleMerger, StepTask: "t"}},
		{"a role the task gives no place, with no row", claim.RoleTester, step(2), rows, PhaseRow{Role: claim.RoleTester, StepTask: "t"}},
		{"a role the task no longer gives a place reads its row now", claim.RoleTester, step(1),
			[]PhaseRow{{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Entry: 5}, {Role: claim.RoleTester, StepTask: "t", StepPlace: 4, Entry: 3}},
			PhaseRow{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Entry: 5}},
		{"a row of no step stands for the step's", claim.RoleImplementer, step(1), []PhaseRow{rows[1], rows[4]}, rows[4]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := PhaseRowAt(tc.rows, tc.role, "t", tc.at, steps); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("PhaseRowAt(%s, %+v) = %+v, want %+v", tc.role, tc.at, got, tc.want)
			}
		})
	}
	if got := PhaseRowAt(rows[3:], claim.RoleImplementer, "", step(2), nil); !reflect.DeepEqual(got, rows[4]) {
		t.Fatalf("PhaseRowAt with no plan rows = %+v, want the role's row now, %+v", got, rows[4])
	}
}

// The engine and the completion route read a role's row at one place (RowPlace): the place the
// task stands at; for a task at no act, the place on its line of the phase its issue stands in, so
// a task left at no act while its issue stands in the retro reads the retro's row, not the row of
// the implementer's first step, which PhaseRowAt reads at no act.
func TestARolesRowIsReadAtTheTasksPlaceOrItsIssuesPhaseOnTheLine(t *testing.T) {
	t.Parallel()
	line := Line([]PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "reviewer"}})
	for _, tc := range []struct {
		name     string
		at       TaskPlace
		standsIn phase.Phase
		want     TaskPlace
	}{
		{"a task at a step keeps it", TaskPlace{Kind: PlaceStep, Position: 1}, phase.Reviewing, TaskPlace{Kind: PlaceStep, Position: 1}},
		{"a task at no act in a step's phase", TaskPlace{}, phase.Reviewing, TaskPlace{Kind: PlaceStep, Position: 2}},
		{"a task at no act in the retro", TaskPlace{}, phase.Retro, TaskPlace{Kind: PlaceRetro}},
		{"a task at no act in the merge", TaskPlace{}, phase.Merging, TaskPlace{Kind: PlaceMerge}},
		{"a task at no act in a phase its line does not hold", TaskPlace{}, phase.Testing, TaskPlace{}},
	} {
		if got := RowPlace(tc.at, line, tc.standsIn); got != tc.want {
			t.Errorf("%s: RowPlace(%+v, %s) = %+v, want %+v", tc.name, tc.at, tc.standsIn, got, tc.want)
		}
	}
}

// The step's entry moves a role's row of no step, the row a new generation cleared, to the step
// (MovePhaseToStep), so the role keeps one row; where the step's own row already stands, the move
// writes nothing, and the two rows stand as they were.
func TestARowOfNoStepMovesToTheStepWhereNoRowOfTheStepStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-298")
	type row struct {
		task  string
		place int
		entry int64
	}
	read := func(tx pgx.Tx) []row {
		t.Helper()
		rows, err := records.Phases(ctx, tx, issue.Key)
		must(t, err)
		var got []row
		for _, r := range rows {
			got = append(got, row{r.StepTask, r.StepPlace, r.Entry})
		}
		return got
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Entry: 4}))
		must(t, records.MovePhaseToStep(ctx, tx, issue.Key, claim.RoleImplementer, "t", 1))
		if got, want := read(tx), []row{{"t", 1, 4}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the implementer's rows after the move = %+v, want %+v: the row of no step moved to step 1", got, want)
		}
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Entry: 5}))
		must(t, records.MovePhaseToStep(ctx, tx, issue.Key, claim.RoleImplementer, "t", 1))
		if got, want := read(tx), []row{{"", 0, 5}, {"t", 1, 4}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the implementer's rows after a move onto a step whose row stands = %+v, want %+v: nothing moved", got, want)
		}
	})
}

// An issue in implementing whose implementer's row now holds no handoff is no issue handed off
// with no pull request, whatever the row of another place of the implementer holds: the row of an
// earlier step holds the commit it reported and the row with the highest entry none. Once that row
// reports, the issue is listed once, with that row's commit.
func TestAnIssueHandedOffIsReadFromItsImplementersRowNow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-297")
	if issue.Phase != phase.Implementing {
		t.Fatalf("the fixture stands in %s, want implementing, where the read looks", issue.Phase)
	}
	at := func(minute int) time.Time { return time.Date(2026, 11, 22, 7, minute, 0, 0, time.UTC) }
	read := func(tx pgx.Tx) []HandedOff {
		t.Helper()
		handedOff, err := records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, issue.Project)
		must(t, err)
		return handedOff
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "legion-legion-legion-297-implementer",
			StepTask: "a", StepPlace: 1, Entry: 1, EntryRaisedAt: at(1), HandoffCommit: "step-1-head"}))
		now := PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "legion-legion-legion-297-implementer",
			StepTask: "a", StepPlace: 3, Entry: 3, EntryRaisedAt: at(3)}
		must(t, records.PutPhase(ctx, tx, now))
		if got := read(tx); len(got) != 0 {
			t.Fatalf("the issues handed off before the report of the row now = %+v, want none: the implementer's row now holds no handoff", got)
		}
		now.HandoffCommit = "step-3-head"
		must(t, records.PutPhase(ctx, tx, now))
		if got := read(tx); len(got) != 1 || got[0].Issue.Key != issue.Key || got[0].Commit != "step-3-head" {
			t.Fatalf("the issues handed off after the report of the row now = %+v, want %s once, at its commit", got, issue.Key)
		}
	})
}
