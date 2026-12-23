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

// A task at its second implementer step has no handoff until that step reports, whatever its
// earlier implementer step reported. Both starts keep their own stored run, and the task's place
// selects its current step.
func TestAnIssueHandedOffIsReadFromItsCurrentImplementersStep(t *testing.T) {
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
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, "a").ID,
			TaskPlace{Kind: PlaceStep, Position: 3}, TaskRunning))
		must(t, records.PutPhase(ctx, tx, now))
		startEntryRun(t, tx, issue, stepOf("a", 3), token, 3, at(3))
		if got := read(tx); len(got) != 0 {
			t.Fatalf("the tasks handed off before the current step's report = %+v, want none: step 3 holds no handoff", got)
		}
		now.HandoffCommit = "step-3-head"
		must(t, records.PutPhase(ctx, tx, now))
		if got := read(tx); len(got) != 1 || got[0].Issue.Key != issue.Key || got[0].Commit != "step-3-head" || got[0].Run.Task().String() != "a" || got[0].Run.Position() != 3 {
			t.Fatalf("the tasks handed off after the current step's report = %+v, want %s task a once at step 3's commit", got, issue.Key)
		}
	})
}

// A pull request lets an issue's implementation move on while it is open or merged, onto whatever
// base it merged (LetsImplementationMove); none and a closed one let nothing move. The list of
// issues handed off with no pull request that lets them move
// (HandedOffWithoutOpenOrMergedPullRequest) reads the same rule, so each issue here, in
// implementing with its implementer's handoff and one pull request of its own, is listed exactly
// where the predicate lets nothing move. LEGION-344's pull request merged into another issue's
// branch, its row marked as the release before marked such a merge
// (pull_requests.merged_into_issue_base), which this release reads nowhere: it moves and is not
// listed, as the merge into the default branch, its control, is not.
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
		{key: "LEGION-344", pr: &pullRequestOf{state: PullRequestMerged, stacked: true}, moves: true},
	}
	var listed []string
	inTx(t, st, func(tx pgx.Tx) {
		for i, tc := range cases {
			issue := issueFixture(tc.key)
			seeded := seedAt(t, tx, issue, issue.Phase)
			steps := seeded.RunningAt(phase.Implementing)
			if len(steps) != 1 {
				t.Fatalf("the seeded issue has running steps %+v, want its one implementation step", steps)
			}
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "implement-claim",
				StepTask: steps[0].Task, StepPlace: steps[0].Place.Position, HandoffCommit: "handoff"}))
			var pr *PullRequest
			if tc.pr != nil {
				pr = &PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 40 + i, Branch: "legion/" + issue.Key, Base: issue.DefaultBranch,
					HeadSHA: "handoff", Failing: []string{}, State: tc.pr.state}
				if tc.pr.stacked {
					pr.Base = "legion/LEGION-341"
				}
				must(t, records.PutPullRequest(ctx, tx, *pr))
				if tc.pr.stacked {
					_, err := tx.Exec(ctx, `update pull_requests set merged_into_issue_base = true where repo = $1 and number = $2`, pr.Repo, pr.Number)
					must(t, err)
				}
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

// Each task reads the completion of its current implementer step, including an ended stored run
// while the task still waits in implementing. A later entry of another task of the same role and
// an open pull request on that task's branch do not hide b's handoff. The pull request b's run
// names does. The same tasks and completions under the issue's children wait are excluded by
// StandingOfTask, not by the copied issue phase.
//
// Negative controls: replace the exact phases join in handedOffSQL with the role's row-now
// lateral read to lose b's handoff; prefix the StandingOfTask guard's predicate with `false &&`
// to list the issue awaiting its children too.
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
				State: TaskWaiting})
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
			listed[i] = one.Issue.Key + " task " + one.Run.Task().String() + " at " + one.Commit
		}
		return listed
	}
	open := func(number int, branch string) PullRequest {
		return PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: number, Branch: branch, HeadSHA: "head-" + branch, State: PullRequestOpen,
			Failing: []string{}, Cancelled: []string{}}
	}
	branches := map[string]string{}
	var bRun StepRef
	inTx(t, st, func(tx pgx.Tx) {
		for _, one := range []Issue{issue, waiting} {
			v, tasks, steps := plan(one.Key)
			putPlan(t, tx, v, tasks, steps)
			for _, id := range []string{"a", "b"} {
				branch, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, one.Key, one.Generation, id).ID)
				must(t, err)
				if one.Key == issue.Key {
					branches[id] = branch
				}
				must(t, records.MoveTask(ctx, tx, taskOf(t, tx, one.Key, one.Generation, id).ID,
					TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
			}
			if one.ChildrenWait != nil {
				// The wait of a plan of several tasks holds the start of the one task the test
				// names, read from the store: b, whose step's completion the guard must leave out.
				owned := *one.ChildrenWait
				owned.Owner = taskOf(t, tx, one.Key, one.Generation, "b").ID
				one.SetChildrenWait(&owned)
			}
			seeded := seedAt(t, tx, one, one.Phase)
			token := claim.Token("legion-legion-" + strings.ToLower(one.Key) + "-implementer")
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: one.Key, Role: claim.RoleImplementer, Claim: token,
				StepTask: "b", StepPlace: 1, HandoffCommit: "b-head", CompletedAt: planGivenAt.Add(2 * time.Minute)}))
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: one.Key, Role: claim.RoleImplementer, Claim: token + "-2",
				StepTask: "a", StepPlace: 1}))
			// b's step started first and a's since, each raising the implementer's entry on its run.
			// A later move ended the other runs; b stays open until it names its pull request.
			for _, started := range []struct {
				task  string
				entry int64
				claim claim.Token
			}{{"b", 1, token}, {"a", 2, token + "-2"}} {
				place := stepOf(started.task, 1)
				startedAt := planGivenAt.Add(time.Duration(started.entry) * time.Minute)
				var run Run
				if started.task == "b" {
					run = startEntryRun(t, tx, seeded, place, started.claim, started.entry, startedAt)
				} else {
					// Starting another task must not end b before its pull request is recorded.
					var err error
					run, err = startTestRun(ctx, tx, taskOf(t, tx, one.Key, one.Generation, started.task).ID,
						place.TaskPlace(), started.claim, "", RunEntry{Entry: started.entry}, startedAt)
					must(t, err)
				}
				if one.Key == issue.Key && started.task == "b" {
					bRun = run.Ref
					continue
				}
				_, _, err := records.EndRun(ctx, tx, run.Ref, "")
				must(t, err)
			}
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
		_, _, err := records.EndRun(ctx, tx, bRun, "")
		must(t, err)
		if got := read(tx); len(got) != 0 {
			t.Fatalf("the tasks handed off with b's pull request open on %s = %q, want none", branches["b"], got)
		}
	})
}

// One-task, upgraded-default and multi-task plans use the same stored task/run/branch rule.
// The stale issue hold and a higher copied role entry are deliberate adverse inputs, not fixture
// writers: neither copy owns the task's standing or completion. Ended runs remain readable while
// the task waits in implementing. Legacy completions keep the stored zero time for an unknown
// completion date. Dated reports from an older attempt or generation do not decide the result.
// A pull request opened on the branch after a run ends cannot replace the pull request it names
// or hide the handoff that still belongs to that run.
//
// Negative controls in handedOffSQL:
//   - Replace its exact phases join with a lateral phases read for the issue and implementer,
//     ordered by rowNowOrder("f") and limited to one. The first listed-run assertion then gets
//     wrong-role-head instead of own-head.
//   - Add `and issue.phase = 'implementing'` to its where clause. The same assertion gets none.
//   - Replace its completion-date predicate with `and $2::timestamptz is not null`. This keeps
//     the zero-time argument bound but lists the preceding attempt's report at the newer attempt.
//   - Replace `f.completed_at = $2` with `(false and f.completed_at = $2)`. The legacy-completion
//     assertion then lists nothing, although the handoff still belongs to its own stored run.
//   - Restore branch-based pull request selection. The late-PR assertion then lists nothing,
//     although the ended run still names its earlier closed pull request.
func TestHandedOffUsesTheStoredTaskRunAndBranchForEveryPlanShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, task string
		defaults   bool
		many       bool
	}{
		{name: "one task", task: "a"},
		{name: "upgraded default task", task: "default", defaults: true},
		{name: "several tasks", task: "b", many: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			records := NewStore()
			issue := issueFixture("LEGION-430")
			at := planGivenAt
			inTx(t, st, func(tx pgx.Tx) {
				position := 1
				if tc.defaults {
					position = 2
				} else {
					ids := []string{tc.task}
					if tc.many {
						ids = []string{"a", tc.task}
					}
					var tasks []PlanTask
					var steps []PlanStep
					for _, id := range ids {
						tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: id,
							PlanVersion: 1, State: TaskWaiting, BlockText: "Build " + id + "."})
						steps = append(steps,
							PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 1, Role: "implementer", Type: "implementation"},
							PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: id, Position: 2, Role: "reviewer", Type: "review"})
					}
					putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
						ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: at}, tasks, steps)
					for _, id := range ids {
						_, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, id).ID)
						must(t, err)
						must(t, records.MoveTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, id).ID,
							TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
					}
				}
				issue = seedAt(t, tx, issue, phase.Implementing)
				task := taskOf(t, tx, issue.Key, issue.Generation, tc.task)
				token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
				must(t, err)
				run := startEntryRun(t, tx, issue, stepOf(tc.task, position), token, 1, at)
				own := PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: token,
					StepTask: tc.task, StepPlace: position, HandoffCommit: "own-head", CompletedAt: at.Add(time.Minute)}
				must(t, records.PutPhase(ctx, tx, own))
				must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: token,
					StepTask: tc.task, HandoffCommit: "wrong-role-head"}))
				_, err = tx.Exec(ctx, `update phases set entry = 100 where issue = $1 and role = 'implementer' and step_place = 0`, issue.Key)
				must(t, err)
				_, err = tx.Exec(ctx, `update issues set phase = 'held', held_from = 'admitted', hold_reason = 'escalated' where key = $1`, issue.Key)
				must(t, err)
				otherBranch := claim.IssueBranch(issue.Key) + ".former-task"
				if tc.many {
					otherBranch = taskOf(t, tx, issue.Key, issue.Generation, "a").BranchOf(issue.Key)
				}
				pr := PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 86, Branch: otherBranch,
					Base: issue.DefaultBranch, State: PullRequestOpen, HeadSHA: "another-task-head", Failing: []string{}}
				must(t, records.PutPullRequest(ctx, tx, pr))
				listed := func(label string, want *Run, commit string) {
					t.Helper()
					got, err := records.HandedOffWithoutOpenOrMergedPullRequest(ctx, tx, issue.Project)
					must(t, err)
					if want == nil {
						if len(got) != 0 {
							t.Fatalf("%s: handed-off tasks = %+v, want none", label, got)
						}
						return
					}
					if len(got) != 1 || got[0].Run != want.Ref || got[0].Commit != commit {
						t.Fatalf("%s: handed-off tasks = %+v, want stored run %+v at %s", label, got, want.Ref, commit)
					}
				}
				listed("own run despite stale issue/role copies and another branch's PR", &run, "own-head")
				own.CompletedAt = time.Time{}
				must(t, records.PutPhase(ctx, tx, own))
				listed("legacy completion with unknown zero time", &run, "own-head")
				own.CompletedAt = at.Add(time.Minute)
				must(t, records.PutPhase(ctx, tx, own))
				_, _, err = records.EndRun(ctx, tx, run.Ref, "")
				must(t, err)
				listed("ended run while the task still waits in implementing", &run, "own-head")
				must(t, records.HoldTask(ctx, tx, task.ID, HoldEscalated))
				listed("authoritative task hold", nil, "")
				must(t, records.ReleaseTask(ctx, tx, task.ID))
				must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, tc.task, StepWaitAgent, &at))
				listed("authoritative agent wait", nil, "")
				must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, tc.task, StepWaitNone, nil))
				run = startEntryRun(t, tx, issue, stepOf(tc.task, position), token, 2, at.Add(2*time.Minute))
				listed("newer attempt has no completion of its own", nil, "")
				own.HandoffCommit, own.CompletedAt = "second-head", at.Add(3*time.Minute)
				must(t, records.PutPhase(ctx, tx, own))
				listed("newer attempt's own completion", &run, "second-head")
				otherPR := pr
				pr.Number, pr.Branch, pr.HeadSHA = 87, task.BranchOf(issue.Key), "second-head"
				must(t, records.PutPullRequest(ctx, tx, pr))
				listed("own branch's open PR", nil, "")
				pr.State = PullRequestClosed
				must(t, records.PutPullRequest(ctx, tx, pr))
				listed("own branch's closed PR", &run, "second-head")
				_, _, err = records.EndRun(ctx, tx, run.Ref, "")
				must(t, err)
				latePR := pr
				latePR.Number, latePR.State, latePR.HeadSHA = 88, PullRequestOpen, "later-head"
				must(t, records.PutPullRequest(ctx, tx, latePR))
				stored, found, err := records.Run(ctx, tx, run.Ref)
				must(t, err)
				if !found || stored.PullRequest == nil || stored.PullRequest.Number != pr.Number ||
					!strings.EqualFold(stored.PullRequest.Repo, pr.Repo) {
					t.Fatalf("the ended run after a later pull request opened = %+v, found %t, want its earlier %s#%d",
						stored, found, pr.Repo, pr.Number)
				}
				listed("later PR on the same branch leaves the ended run's own closed PR and handoff", &run, "second-head")
				must(t, records.StopTask(ctx, tx, task.ID, "stopped by its owner"))
				listed("authoritative task stop", nil, "")
				must(t, records.MoveTask(ctx, tx, task.ID, task.Place, TaskDone))
				listed("authoritative task completion", nil, "")
				latePR.State = PullRequestClosed
				must(t, records.PutPullRequest(ctx, tx, latePR))
				otherPR.State = PullRequestClosed
				must(t, records.PutPullRequest(ctx, tx, otherPR))
				must(t, records.CarryPlan(ctx, tx, issue.Key, issue.Generation, issue.Generation+1, false))
				issue.Generation++
				task = taskOf(t, tx, issue.Key, issue.Generation, tc.task)
				_, err = records.AssignTaskBranch(ctx, tx, task.ID)
				must(t, err)
				must(t, records.MoveTask(ctx, tx, task.ID, TaskPlace{Kind: PlaceStep, Position: position}, TaskRunning))
				issue = seedAt(t, tx, issue, phase.Implementing)
				listed("new generation before its first stored run", nil, "")
				run = startEntryRun(t, tx, issue, stepOf(tc.task, position), token, 3, at.Add(10*time.Minute))
				listed("old generation's dated completion", nil, "")
				own.HandoffCommit, own.CompletedAt = "current-generation-head", at.Add(11*time.Minute)
				must(t, records.PutPhase(ctx, tx, own))
				listed("current generation's own completion", &run, "current-generation-head")
				must(t, records.MoveTask(ctx, tx, run.Ref.Task(), run.Ref.Place().TaskPlace(), TaskLeft))
				listed("authoritative task departure", nil, "")
			})
		})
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
