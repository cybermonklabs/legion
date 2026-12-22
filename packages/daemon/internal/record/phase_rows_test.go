package record_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// putLine writes version 1 of the plan of issue at its generation: one task, task, waiting at no
// act, whose steps are the roles of line in order, so each run of a step of it stores the role the
// line names there (Run.Role, which the run's start reads from the plan rows in force).
func putLine(t *testing.T, tx pgx.Tx, issue Issue, task string, line ...claim.Role) {
	t.Helper()
	steps := make([]PlanStep, len(line))
	for i, role := range line {
		steps[i] = PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task, Position: i + 1, Role: string(role),
			Type: BuiltinDeployment.Roles[string(role)].Type}
	}
	putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
		Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
		[]PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: task, PlanVersion: 1, BlockText: "Build " + task + ".", State: TaskWaiting}},
		steps)
}

// stepOf is the place of the step at position, from 1, of task.
func stepOf(task string, position int) StepPlace {
	return StepPlace{Task: task, Kind: PlaceStep, Place: position}
}

// startEntryRun starts the run of place on issue at its generation under token at at, raising entry
// on it as the start of the role's step raises it on the run it opens (RunStart.Entry, workflow's
// enter), and answers it as the store reads it back. It ends each open run of the issue first, as
// that start's settle ends the run the issue stood in. recordtest.SeedEntry seeds one entry where
// the issue's one task stands; this starts one at the step a test names, so a test can hand a role
// runs of several steps whose entries order them.
func startEntryRun(t *testing.T, tx pgx.Tx, issue Issue, place StepPlace, token claim.Token, entry int64, at time.Time) Run {
	t.Helper()
	ctx := context.Background()
	records := NewStore()
	open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	must(t, err)
	for _, run := range open {
		_, err := endTestRun(ctx, tx, run.Ref)
		must(t, err)
	}
	run, err := startTestRun(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, place.Task).ID,
		place.TaskPlace(), token, "", RunEntry{Entry: entry}, at)
	must(t, err)
	return run
}

// The row of a role where a task stands, with its place and how it was found (RoleRowAt), which
// PhaseRowAt answers the row of: the row of the role's step there where that step is the role's;
// else the row of the role's latest place before it, the retro and the merge standing after every
// step; else the row of its first step after it, so a read or a write before the role's first
// step reaches that step's row, which that step's entry raises. A row that does not stand yet is
// the zero row stamped with the role, the task and the place it stands at, and a row of no step
// stands for the role's step until the step's own row does. A role the task gives no place, and
// every role of an issue with no plan rows, has its row of no step (RowNow), the one row a role of
// an issue with no plan rows keeps, and where it has no row, the zero row of no step stamped with
// the role. Each task here stands where its issue does (PhaseAt).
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
		name  string
		role  claim.Role
		at    TaskPlace
		rows  []PhaseRow
		want  PhaseRow
		place int
		found RowFound
	}{
		{"the implementer at its first step", claim.RoleImplementer, step(1), rows, rows[0], 1, RowOfTheStep},
		{"the implementer while the reviewer's step runs", claim.RoleImplementer, step(2), rows, rows[0], 1, RowOfTheStep},
		{"the implementer at its second step", claim.RoleImplementer, step(3), rows, rows[2], 3, RowOfTheStep},
		{"the implementer's second step before its row stands", claim.RoleImplementer, step(3), rows[:2],
			PhaseRow{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 3}, 3, NoRowOfTheStep},
		{"the implementer at the retro", claim.RoleImplementer, retro, rows, rows[3], 0, RowOfTheStep},
		{"the implementer at the merge reads the retro's row", claim.RoleImplementer, merge, rows, rows[3], 0, RowOfTheStep},
		{"the implementer at no act in admitted reads its first step's row", claim.RoleImplementer, TaskPlace{}, rows, rows[0], 1, RowOfTheStep},
		{"the reviewer before its step", claim.RoleReviewer, step(1), rows, rows[1], 2, RowOfTheStep},
		{"the reviewer after its step", claim.RoleReviewer, step(3), rows, rows[1], 2, RowOfTheStep},
		{"the merger before the merge", claim.RoleMerger, step(2), rows, PhaseRow{Role: claim.RoleMerger, StepTask: "t"}, 0, NoRowOfTheStep},
		{"a role the task gives no place, with no row, has the zero row of no step", claim.RoleTester, step(2), rows,
			PhaseRow{Role: claim.RoleTester}, 0, RowNow},
		{"a role the task no longer gives a place reads its row of no step", claim.RoleTester, step(1),
			[]PhaseRow{{Role: claim.RoleTester, StepTask: "t", StepPlace: 2, Claim: "tester-2"}, {Role: claim.RoleTester, Claim: "tester"}},
			PhaseRow{Role: claim.RoleTester, Claim: "tester"}, 0, RowNow},
		{"a row of no step stands for the step's", claim.RoleImplementer, step(1), []PhaseRow{rows[1], rows[4]}, rows[4], 1, RowOfNoStep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			standsIn := PhaseAt(Line(steps, true), tc.at, TaskRunning)
			row, place, found := RoleRowAt(tc.rows, tc.role, "t", tc.at, steps, true, standsIn)
			if !reflect.DeepEqual(row, tc.want) || place != tc.place || found != tc.found {
				t.Fatalf("RoleRowAt(%s, %+v) = %+v at place %d, found %d; want %+v at place %d, found %d", tc.role, tc.at, row, place, found, tc.want, tc.place, tc.found)
			}
		})
	}
	if row, place, found := RoleRowAt(rows[3:], claim.RoleImplementer, "", step(2), nil, true, phase.Reviewing); !reflect.DeepEqual(row, rows[4]) || place != 0 || found != RowNow {
		t.Fatalf("RoleRowAt with no plan rows = %+v at place %d, found %d; want the role's row of no step, %+v, at place 0, found %d", row, place, found, rows[4], RowNow)
	}
}

// A role's row is read where the task stands: at the place the task stores, whatever phase its
// issue stands in; and, for a task at no act, at the place on its line of the phase its issue
// stands in, so a task left at no act while its issue stands in the retro or the merge reads the
// implementer's retro row, not the row of its first step, which a task at no act in admitted, or
// in a phase its line does not hold, reads.
func TestARolesRowIsReadAtTheTasksPlaceOrItsIssuesPhaseOnTheLine(t *testing.T) {
	t.Parallel()
	steps := []PlanStep{{Task: "t", Position: 1, Role: "implementer"}, {Task: "t", Position: 2, Role: "reviewer"}}
	rows := []PhaseRow{
		{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 1, Entry: 1},
		{Role: claim.RoleReviewer, StepTask: "t", StepPlace: 2, Entry: 2},
		{Role: claim.RoleImplementer, StepTask: "t", StepPlace: 0, Entry: 3},
	}
	for _, tc := range []struct {
		name     string
		role     claim.Role
		at       TaskPlace
		standsIn phase.Phase
		want     PhaseRow
	}{
		{"a task at its retro, its issue in implementing", claim.RoleImplementer, TaskPlace{Kind: PlaceRetro}, phase.Implementing, rows[2]},
		{"a task at its first step, its issue in the retro", claim.RoleImplementer, TaskPlace{Kind: PlaceStep, Position: 1}, phase.Retro, rows[0]},
		{"a task at no act in a step's phase", claim.RoleReviewer, TaskPlace{}, phase.Reviewing, rows[1]},
		{"a task at no act in the retro", claim.RoleImplementer, TaskPlace{}, phase.Retro, rows[2]},
		{"a task at no act in the merge", claim.RoleImplementer, TaskPlace{}, phase.Merging, rows[2]},
		{"a task at no act in admitted", claim.RoleImplementer, TaskPlace{}, phase.Admitted, rows[0]},
		{"a task at no act in a phase its line does not hold", claim.RoleImplementer, TaskPlace{}, phase.Testing, rows[0]},
	} {
		if got, place, found := RoleRowAt(rows, tc.role, "t", tc.at, steps, true, tc.standsIn); !reflect.DeepEqual(got, tc.want) || place != tc.want.StepPlace || found != RowOfTheStep {
			t.Errorf("%s: RoleRowAt(%s, %+v, %s) = %+v at place %d, found %d; want %+v, the row of its step", tc.name, tc.role, tc.at, tc.standsIn, got, place, found, tc.want)
		}
	}
}

// The step's entry moves a role's row of no step, the row a new generation cleared, to the step
// (MovePhaseToStep), so the role keeps one row. A row of no step beside the step's own row is a
// record no entry leaves, and the move over it is refused by the primary key, whose refusal fails
// the entry's transaction and leaves both rows as they stood.
func TestARowOfNoStepMovesToTheStepWhereNoRowOfTheStepStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-298")
	type row struct {
		task  string
		place int
		pass  int
	}
	read := func(tx pgx.Tx) []row {
		t.Helper()
		rows, err := records.Phases(ctx, tx, issue.Key)
		must(t, err)
		var got []row
		for _, r := range rows {
			got = append(got, row{r.StepTask, r.StepPlace, r.Pass})
		}
		return got
	}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Pass: 4}))
		must(t, records.MovePhaseToStep(ctx, tx, issue.Key, claim.RoleImplementer, "t", 1))
		if got, want := read(tx), []row{{"t", 1, 4}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the implementer's rows after the move = %+v, want %+v: the row of no step moved to step 1", got, want)
		}
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Pass: 5}))
	})
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.MovePhaseToStep(ctx, tx, issue.Key, claim.RoleImplementer, "t", 1)
	})
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "phases_pkey" {
		t.Fatalf("the move of a row of no step onto step 1, whose row stands = %v, want the primary key's refusal (23505 on phases_pkey)", err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		if got, want := read(tx), []row{{"", 0, 5}, {"t", 1, 4}}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the implementer's rows after the refused move = %+v, want %+v as they stood", got, want)
		}
	})
}

func TestLetsImplementationMoveOnlyOnAnOpenPullRequestOrItsOwnMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pr   *PullRequest
		want bool
	}{
		{name: "no pull request"},
		{name: "open", pr: &PullRequest{State: PullRequestOpen}, want: true},
		{name: "closed", pr: &PullRequest{State: PullRequestClosed}},
		{name: "own merge", pr: &PullRequest{State: PullRequestMerged}, want: true},
		{name: "merge into another issue", pr: &PullRequest{State: PullRequestMerged, MergedIntoIssueBase: true}},
	} {
		if got := LetsImplementationMove(tc.pr); got != tc.want {
			t.Errorf("%s: LetsImplementationMove = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestReviewHistoryClonesMapsWithoutAttributingLegacyHeads(t *testing.T) {
	t.Parallel()
	const own claim.Token = "legion-legion-legion-208-critic"
	const second claim.Token = "legion-legion-legion-208-critic-2"
	row := PhaseRow{Issue: "LEGION-208", Role: "critic", Claim: own, StepTask: "a", StepPlace: 2, Entry: 3, ReviewedHead: "first"}
	history, err := ReviewHistory("legion", row)
	if err != nil {
		t.Fatal(err)
	}
	if history != nil {
		t.Fatalf("phase metadata attributed a retained head: %v", history)
	}
	row.Reviews = map[claim.Token]ReviewRead{own: {Head: "first", Entry: 3}}
	history = row.Reviews
	before := row
	row.Claim, row.Entry, row.ReviewedHead = second, 4, ""
	if err := RecordReview("legion", &row, "second"); err != nil {
		t.Fatal(err)
	}
	if len(before.Reviews) != 1 || before.Reviews[second].Head != "" {
		t.Fatalf("recording a review mutated the old row's map: %v", before.Reviews)
	}
	if row.Reviews[own] != history[own] || row.Reviews[second] != (ReviewRead{Head: "second", Entry: 4}) ||
		row.ReviewedHead != "second" {
		t.Fatalf("recording the second agent lost history or its projection: %+v", row)
	}
	row.Claim, row.ReviewedHead = own, ""
	head, err := AnotherAgentsReview("legion", []PhaseRow{before}, row)
	if err != nil || head != "second" {
		t.Fatalf("the returning agent's other-agent head = %q, %v; want second", head, err)
	}
	row.Entry = 5
	if err := RecordReview("legion", &row, "returned"); err != nil {
		t.Fatal(err)
	}
	if row.Reviews[own] != (ReviewRead{Head: "returned", Entry: 5}) ||
		row.Reviews[second] != (ReviewRead{Head: "second", Entry: 4}) || len(before.Reviews) != 1 {
		t.Fatalf("the returning agent lost or changed review history: row %+v, original %v", row, before.Reviews)
	}
	legacy := before
	legacy.Claim, legacy.StepTask, legacy.Reviews = second, "", nil
	if history, err := ReviewHistory("legion", legacy); err != nil || history != nil {
		t.Fatalf("the retained head acquired an owner from phase metadata: %v, %v", history, err)
	}
	legacy.StepTask = "a"
	if latest, err := LatestReview("legion", []PhaseRow{before}, legacy, second); err != nil || latest.Head != "" {
		t.Fatalf("the supplied legacy row acquired a review: %+v, %v", latest, err)
	}
	for _, tc := range []struct {
		name  string
		owner claim.Token
	}{
		{name: "invalid", owner: "critic"},
		{name: "another project", owner: "legion-other-legion-208-critic"},
		{name: "another issue", owner: "legion-legion-legion-209-critic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unowned := before
			unowned.Claim, unowned.Reviews = tc.owner, nil
			if history, err := ReviewHistory("legion", unowned); err == nil || history != nil {
				t.Fatalf("the legacy head with owner %q = %v, %v; want an ownership error", tc.owner, history, err)
			}
			if _, err := LatestReview("legion", nil, unowned, own); err == nil {
				t.Fatal("the supplied legacy row with no valid owner was read without an ownership error")
			}
			current := PhaseRow{Issue: row.Issue, Role: row.Role, Claim: second, StepTask: "a", StepPlace: 3, Entry: 6}
			if _, err := LatestReview("legion", []PhaseRow{unowned}, current, own); err == nil {
				t.Fatal("a legacy snapshot with no valid owner was read without an ownership error")
			}
			if _, err := AnotherAgentsReview("legion", []PhaseRow{unowned}, current); err == nil {
				t.Fatal("a legacy snapshot with no valid owner was assigned to another agent")
			}
			current.Claim = tc.owner
			if _, err := AnotherAgentsReview("legion", []PhaseRow{before}, current); err == nil {
				t.Fatal("a current agent with no valid stored owner was inferred from its role")
			}
			for _, history := range []map[claim.Token]ReviewRead{nil, before.Reviews} {
				unowned.Reviews = history
				unchanged := unowned
				if err := RecordReview("legion", &unowned, "replacement"); err == nil {
					t.Fatal("a review with no valid stored owner was accepted")
				}
				if !reflect.DeepEqual(unowned, unchanged) || len(before.Reviews) != 1 {
					t.Fatalf("the refused review changed the stored history: got %+v, want %+v", unowned, unchanged)
				}
			}
			kept, err := ReviewHistory("legion", unowned)
			if err != nil || !reflect.DeepEqual(kept, before.Reviews) {
				t.Fatalf("explicit historical owners were lost behind missing current metadata: %v, %v", kept, err)
			}
		})
	}
	unowned := before
	unowned.Claim, unowned.Reviews = "", nil
	if history, err := ReviewHistory("legion", unowned); err != nil || history != nil {
		t.Fatalf("a missing legacy owner = %v, %v; want uncredited history", history, err)
	}
	current := PhaseRow{Issue: row.Issue, Role: row.Role, Claim: second, StepTask: "a", StepPlace: 3, Entry: 6}
	if latest, err := LatestReview("legion", []PhaseRow{unowned}, current, own); err != nil || latest.Head != "" {
		t.Fatalf("an unknown legacy head became own history: %+v, %v", latest, err)
	}
	if other, err := AnotherAgentsReview("legion", []PhaseRow{unowned}, current); err != nil || other != "" {
		t.Fatalf("an unknown legacy head became another agent's history: %q, %v", other, err)
	}
	current.Claim = ""
	if _, err := AnotherAgentsReview("legion", []PhaseRow{before}, current); err == nil {
		t.Fatal("a missing reporting identity was inferred from its role")
	}
	if err := RecordReview("legion", &current, "replacement"); err == nil {
		t.Fatal("a new review without a stored reporting identity was accepted")
	}
}

// Another-agent selection uses review entries, not place order or a row's copy-forward entry.
// Ties choose the greater token, regardless of map iteration or row order.
func TestAnotherAgentsReviewUsesTheReviewEntryAndTokenWithinOneTask(t *testing.T) {
	t.Parallel()
	const second claim.Token = "legion-legion-legion-208-critic-2"
	const third claim.Token = "legion-legion-legion-208-critic-3"
	row := PhaseRow{Issue: "LEGION-208", Role: "critic", Claim: "legion-legion-legion-208-critic", StepTask: "a", StepPlace: 2, Entry: 30}
	rows := []PhaseRow{
		{Issue: row.Issue, Role: row.Role, StepTask: "a", StepPlace: 1, Entry: 20,
			Reviews: map[claim.Token]ReviewRead{second: {Head: "stale", Entry: 1}}},
		{Issue: row.Issue, Role: row.Role, StepTask: "a", StepPlace: 3, Entry: 9,
			Reviews: map[claim.Token]ReviewRead{second: {Head: "second", Entry: 9}, third: {Head: "third", Entry: 9}}},
		{Issue: row.Issue, Role: row.Role, StepTask: "b", StepPlace: 4, Entry: 100,
			Reviews: map[claim.Token]ReviewRead{third: {Head: "another-task", Entry: 100}}},
	}
	for _, ordered := range [][]PhaseRow{rows, {rows[2], rows[1], rows[0]}} {
		head, err := AnotherAgentsReview("legion", ordered, row)
		if err != nil || head != "third" {
			t.Fatalf("other-agent head = %q, %v; want third", head, err)
		}
		own, err := LatestReview("legion", ordered, row, second)
		if err != nil || own != (ReviewRead{Head: "second", Entry: 9}) {
			t.Fatalf("second agent's newest review = %+v, %v; want second at entry 9", own, err)
		}
	}
}
