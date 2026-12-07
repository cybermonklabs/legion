package record_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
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
		_, _, err := records.EndRun(ctx, tx, run.Ref)
		must(t, err)
	}
	run, err := records.StartRun(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, place.Task).ID, TaskPlace{Kind: place.Kind, Position: place.Place}, RunStart{Claim: token, StartedAt: at,
		Entry: RunEntry{Entry: entry}, Record: func(StepRef) StepRecord {
			return StepRecord{Task: place.Task, Step: place.Place, Kind: place.Kind, Agent: string(token), Generation: issue.Generation, StartedAt: &at}
		}})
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
			if got := PhaseRowAt(tc.rows, tc.role, "t", tc.at, steps, true, standsIn); !reflect.DeepEqual(got, row) {
				t.Fatalf("PhaseRowAt(%s, %+v) = %+v, want RoleRowAt's row %+v", tc.role, tc.at, got, row)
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

// An issue in implementing whose implementer's row now holds no handoff is no issue handed off
// with no pull request, whatever the row of another place of the implementer holds: the row of an
// earlier step holds the commit it reported and the row of the step whose run raised the highest
// entry none. Once that row reports, the issue is listed once, with that row's commit.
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
		putLine(t, tx, issue, "a", claim.RoleImplementer, claim.RoleTester, claim.RoleImplementer)
		issue = seedAt(t, tx, issue, issue.Phase)
		const token claim.Token = "legion-legion-legion-297-implementer"
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: token,
			StepTask: "a", StepPlace: 1, HandoffCommit: "step-1-head"}))
		startEntryRun(t, tx, issue, stepOf("a", 1), token, 1, at(1))
		now := PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: token, StepTask: "a", StepPlace: 3}
		must(t, records.PutPhase(ctx, tx, now))
		startEntryRun(t, tx, issue, stepOf("a", 3), token, 3, at(3))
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

// A pull request lets an issue's implementation move on while it is open or merged as the issue's
// own merge (LetsImplementationMove); none, a closed one and one that merged into another issue's
// branch (PullRequest.MergedIntoIssueBase), which is no merge of the issue, let nothing move. The
// list of issues handed off with no pull request that lets them move
// (HandedOffWithoutOpenOrMergedPullRequest) reads the same rule in its SQL, so each issue here,
// in implementing with its implementer's handoff and one pull request of its own, is listed exactly
// where the predicate lets nothing move. The control is the merge into the default branch, which
// lets the implementation move and is not listed.
func TestTheHandedOffListReadsTheRuleOfLetsImplementationMove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	type pullRequestOf struct {
		state   PullRequestState
		stacked bool
	}
	cases := []struct {
		key   string
		pr    *pullRequestOf
		moves bool
	}{
		{key: "LEGION-340"},
		{key: "LEGION-341", pr: &pullRequestOf{state: PullRequestOpen}, moves: true},
		{key: "LEGION-342", pr: &pullRequestOf{state: PullRequestClosed}},
		{key: "LEGION-343", pr: &pullRequestOf{state: PullRequestMerged}, moves: true},
		{key: "LEGION-344", pr: &pullRequestOf{state: PullRequestMerged, stacked: true}},
	}
	var listed []string
	inTx(t, st, func(tx pgx.Tx) {
		for i, tc := range cases {
			issue := issueFixture(tc.key)
			seedAt(t, tx, issue, issue.Phase)
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "handoff"}))
			var pr *PullRequest
			if tc.pr != nil {
				pr = &PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 40 + i, Branch: "legion/" + issue.Key, Base: issue.DefaultBranch,
					HeadSHA: "handoff", Failing: []string{}, State: tc.pr.state}
				if tc.pr.stacked {
					pr.Base, pr.MergedIntoIssueBase = "legion/LEGION-341", true
				}
				must(t, records.PutPullRequest(ctx, tx, *pr))
			}
			if got := LetsImplementationMove(pr); got != tc.moves {
				t.Errorf("LetsImplementationMove of %s's pull request %+v = %t, want %t", issue.Key, tc.pr, got, tc.moves)
			}
			if !tc.moves {
				listed = append(listed, issue.Key)
			}
		}
	})
	var got []string
	inTx(t, st, func(tx pgx.Tx) {
		handedOff, err := records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, "LEGION")
		must(t, err)
		for _, issue := range handedOff {
			got = append(got, issue.Issue.Key)
		}
	})
	if !reflect.DeepEqual(got, listed) {
		t.Fatalf("the issues handed off with no pull request that lets them move = %v, want %v: the issues whose pull request "+
			"LetsImplementationMove lets nothing move", got, listed)
	}
}

// Of a plan of several tasks, each task that runs at its implementer's step while its issue stands
// at a step is listed as handed off with no pull request at the commit of that step's row, whatever
// row of the role stands above it. Tasks a and b of LEGION-298 run at their implementer's steps:
// b's implementer reported b-head with no pull request recorded, and a's implementer started
// since, raising the implementer's highest entry on the run of a's step, so a's row, which holds no
// commit, is the implementer's row now (RoleRowNow). The issue is listed once, for task b at
// b-head; a pull request open on a's branch lists it all the same, and one open on b's branch lists
// it no more. LEGION-299 holds the same plan, rows and runs and stands in awaiting_children, where
// it has no running step (RunningOf), and is never listed.
//
// The faults it catches are a task of a plan of several read off the implementer's row now, which
// lists the issue at another task's commit, or not at all (its control: handedOffSQL as the one
// lateral read of every issue's implementer's row now, `order by rowNowOrder("f") limit 1`, with
// its filter `phase = implementing`: its join
// `" join lateral (" + handedOffNowSQL + ") handed (handed_commit, handed_task)" +`
// and handedOffNowSQL's line
// `" where issues.phase = '" + string(phase.Implementing) + "'" +`
// in place of the join of handedOffNowSQL `union all` handedOffTasksSQL and of that line's count
// of the tasks, under which LEGION-298 is not listed); and a task listed while its issue stands at
// no step, whose read tells nothing (its control: handedOffTasksSQL without its line
// `" and " + issueStandsAtStepSQL +`, under which LEGION-299 is listed for task b at b-head).
func TestEachTaskHandedOffIsReadFromItsOwnImplementersStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-298")
	waiting := issueFixture("LEGION-299")
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &ChildrenWait{Start: phase.Implementing, Task: "Build a.", Reason: "a child of it is open", Since: planGivenAt.Add(time.Minute)}
	plan := func(key string) (PlanVersion, []PlanTask, []PlanStep) {
		v := PlanVersion{Issue: key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		for _, id := range []string{"a", "b"} {
			tasks = append(tasks, PlanTask{Issue: key, Generation: issue.Generation, Task: id, PlanVersion: 1, BlockText: "Build " + id + ".",
				State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}})
			steps = append(steps,
				PlanStep{Issue: key, Generation: issue.Generation, Task: id, Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: key, Generation: issue.Generation, Task: id, Position: 2, Role: "reviewer", Type: "review"})
		}
		return v, tasks, steps
	}
	read := func(tx pgx.Tx) []string {
		t.Helper()
		handedOff, err := records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, issue.Project)
		must(t, err)
		listed := make([]string, len(handedOff))
		for i, one := range handedOff {
			listed[i] = one.Issue.Key + " task " + one.Task + " at " + one.Commit
		}
		return listed
	}
	open := func(number int, branch string) PullRequest {
		return PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: number, Branch: branch, HeadSHA: "head-" + branch, State: PullRequestOpen,
			Failing: []string{}, Cancelled: []string{}}
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, one := range []Issue{issue, waiting} {
			v, tasks, steps := plan(one.Key)
			putPlan(t, tx, v, tasks, steps)
			seeded := seedAt(t, tx, one, one.Phase)
			token := claim.Token("legion-legion-" + strings.ToLower(one.Key) + "-implementer")
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: one.Key, Role: claim.RoleImplementer, Claim: token,
				StepTask: "b", StepPlace: 1, HandoffCommit: "b-head"}))
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: one.Key, Role: claim.RoleImplementer, Claim: token + "-2",
				StepTask: "a", StepPlace: 1}))
			// b's step started first and a's since, each raising the implementer's entry on its run,
			// which a later move ended.
			for _, started := range []struct {
				task  string
				entry int64
			}{{"b", 1}, {"a", 2}} {
				run := startEntryRun(t, tx, seeded, stepOf(started.task, 1), token, started.entry, planGivenAt.Add(time.Duration(started.entry)*time.Minute))
				_, _, err := records.EndRun(ctx, tx, run.Ref)
				must(t, err)
			}
		}
		branches := map[string]string{}
		for _, id := range []string{"a", "b"} {
			branch, err := records.AssignTaskBranch(ctx, tx, issue.Key, issue.Generation, id)
			must(t, err)
			branches[id] = branch
		}
		want := []string{"LEGION-298 task b at b-head"}
		if got := read(tx); !slices.Equal(got, want) {
			t.Fatalf("the tasks handed off with no pull request = %q, want %q: b's commit, read off b's own step's row, and no task of LEGION-299, which stands at no step",
				got, want)
		}
		must(t, records.PutPullRequest(ctx, tx, open(86, branches["a"])))
		if got := read(tx); !slices.Equal(got, want) {
			t.Fatalf("the tasks handed off with a's pull request open on %s = %q, want %q: a's pull request is not b's", branches["a"], got, want)
		}
		must(t, records.PutPullRequest(ctx, tx, open(87, branches["b"])))
		if got := read(tx); len(got) != 0 {
			t.Fatalf("the tasks handed off with b's pull request open on %s = %q, want none", branches["b"], got)
		}
	})
}
