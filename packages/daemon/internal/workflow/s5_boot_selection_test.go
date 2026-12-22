package workflow

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// S5 (INFRA-3570): the boot's sweep takes the merge of a task at its merge through the pull request
// the task's merge run selected, the one the workflow core's loader reads (DepartingPull,
// corerun/workflowcore's mergeInputs), and not through the one the task's branch ranks.

// s5SelectionRepo is the repository of the pull requests of the selection tests.
const s5SelectionRepo = "sjawhar/legion"

// s5SelectionSeed seeds issue's plan at its generation as s5Merges does, task a at its merge with its
// step passed at head-a and the sibling's b where it has one, with a's pull requests made by rows
// from the branch a holds, and b's own open #45 on its own branch. The rows are written before any
// run starts: the write of a pull request names the branch's own pull request on each open run of
// that branch (record.Store.PutPullRequest), which would undo a run's own selection.
func s5SelectionSeed(t *testing.T, pool *pgxpool.Pool, issue record.Issue, sibling s5Sibling, rows func(branch string) []record.PullRequest) {
	t.Helper()
	tasks := []planTask{s5TaskA(record.TaskRunning, s5AtMergePlace)}
	if sibling.b != nil {
		tasks = append(tasks, *sibling.b)
	}
	seedTasks(t, pool, issue.Key, issue.Generation, tasks...)
	records := record.NewStore()
	var pulls []record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		// The issue's branch holds only its tasks' own pull requests, not stepRoot's #42.
		if err := records.DeletePullRequest(ctx, tx, s5SelectionRepo, 42); err != nil {
			return err
		}
		for _, task := range tasks {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, task.id))
			if err != nil {
				return err
			}
			if task.id != "a" {
				pulls = append(pulls, record.PullRequest{State: record.PullRequestOpen, Repo: s5SelectionRepo, Number: 45, Branch: branch, Base: "main",
					HeadSHA: "head-" + task.id, Failing: []string{}})
				continue
			}
			pulls = append(pulls, rows(branch)...)
			if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, task.id, "head-"+task.id); err != nil {
				return err
			}
		}
		return records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, stepClock, true)
	})
	for _, pr := range pulls {
		pr.Issue = issue.Key
		seedPR(t, pool, pr)
	}
}

// s5SelectionRow is a's pull request number on branch into main at head-a, open, or merged to main
// at mergedAt as merge-<number> where mergedAt is not zero.
func s5SelectionRow(number int, branch string, mergedAt time.Time) record.PullRequest {
	pr := record.PullRequest{State: record.PullRequestOpen, Repo: s5SelectionRepo, Number: number, Branch: branch, Base: "main", HeadSHA: "head-a",
		Failing: []string{}}
	if !mergedAt.IsZero() {
		pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, fmt.Sprintf("merge-%d", number), mergedAt
	}
	return pr
}

// s5StartRunNaming starts a run of task's place on issue under token at started, as the daemon's
// start writes it, with entry and the pull request that start decided, named
// (record.RunStart.PullRequestRead), whatever task's branch ranks; read, where it is not nil, makes
// it an extra run of that place (record.RunStart.AuxiliaryRead). It ends the run unless open.
func s5StartRunNaming(t *testing.T, pool *pgxpool.Pool, issue record.Issue, place record.StepPlace, token claim.Token, entry record.RunEntry,
	named record.PullRequest, read *record.AuxiliaryRead, started time.Time, open bool,
) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, place.Task),
			record.TaskPlace{Kind: place.Kind, Position: place.Place}, record.RunStart{Claim: token, StartedAt: started, Entry: entry,
				PullRequestRead: true, PullRequest: &named, AuxiliaryRead: read, Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: StepID(issue.Key, issue.Generation, place, ref.Starts()), Task: place.Task, Step: place.Place,
						Kind: place.Kind, Agent: string(token), Generation: issue.Generation, StartedAt: &started}
				}})
		if err != nil || open {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	})
}

// The boot's sweep (sweepMerged, recheckMerges) takes the merge of a task at its merge through the
// pull request its merge run selected, never through the one its branch ranks where the two differ:
// task a stands at its merge, and its merge run names #46, merged to main, while a's branch ranks
// #44 (record.Store.PullRequestRowOfTask), open on the branch a holds now while #46 merged from an
// earlier branch, or merged to main before #46 from the same branch (the lowest number into main
// ranks first). The boot takes #46 alone: the taken-merge mark (record.TakenMergeSource) and the end
// of a's merge step name it, a ends done, and the issue stands where b, still at work, puts it, its
// status unchanged, or, for a plan of a alone, verifies once. Neighbor: where the selection and the
// ranking agree on #44, merged to main, the boot takes #44.
//
// The control (s5-greenfix/boot-selection-ranking.patch): corerun/workflowcore's mergeInputs
// leaving DepartingPull unknown for a task of the plan, so the core reads the branch-ranked row. The
// open case then takes nothing and a stays at its merge, the merged case takes #44, and the neighbor
// still takes #44.
func TestBootTakesTheMergeRunsSelectionAndNotTheBranchRanking(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		rows     func(branch string) []record.PullRequest
		selected int
		ranked   int
	}{
		{name: "the-branch-ranks-an-open-row", selected: 46, ranked: 44, rows: func(branch string) []record.PullRequest {
			return []record.PullRequest{s5SelectionRow(44, branch, time.Time{}), s5SelectionRow(46, branch+"-earlier", stepClock)}
		}},
		{name: "the-branch-ranks-an-earlier-merge", selected: 46, ranked: 44, rows: func(branch string) []record.PullRequest {
			return []record.PullRequest{s5SelectionRow(44, branch, stepClock), s5SelectionRow(46, branch, stepClock.Add(time.Minute))}
		}},
		{name: "the-selection-and-the-ranking-agree", selected: 44, ranked: 44, rows: func(branch string) []record.PullRequest {
			return []record.PullRequest{s5SelectionRow(44, branch, stepClock)}
		}},
	} {
		for _, sibling := range []s5Sibling{
			{name: "before-the-last", early: true, b: s5BesideA(record.TaskRunning, stepPlace(1))},
			{name: "the-only-task"},
		} {
			t.Run(tc.name+"/"+sibling.name, func(t *testing.T) {
				t.Parallel()
				pool, engine := migratedPool(t), noCheckEngine()
				root := stepRoot(t, pool, phase.Implementing)
				s5SelectionSeed(t, pool, root, sibling, tc.rows)
				merger := seedReleasedAgent(t, pool, root.Key, claim.RoleMerger, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
				mergePlace := record.StepPlace{Task: "a", Kind: record.PlaceMerge}
				s5StartRunNaming(t, pool, root, mergePlace, merger, record.RunEntry{Entry: 1, Task: "Merge the pull request of task a."},
					*storedPullRequest(t, pool, s5SelectionRepo, tc.selected), nil, stepClock, true)
				var ranked *record.PullRequest
				var run record.Run
				var ran bool
				seedRecord(t, pool, func(tx pgx.Tx) (err error) {
					records := record.NewStore()
					if ranked, err = records.PullRequestRowOfTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a")); err != nil {
						return err
					}
					run, ran, err = records.LatestRun(t.Context(), tx, root.Key, mergePlace)
					return err
				})
				if ranked == nil || ranked.Number != tc.ranked || !ran || run.PullRequest == nil || run.PullRequest.Number != tc.selected {
					t.Fatalf("a's branch ranks %+v and its merge run names %+v (ran %t), want #%d ranked and #%d selected: this case proves nothing",
						ranked, run.PullRequest, ran, tc.ranked, tc.selected)
				}
				status, mark := storedIssue(t, pool, root.Key).Status, lastOutboxID(t, pool)
				if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				if sibling.early {
					s5EndsOnlyItsTask(t, pool, root, status, mark, phase.Implementing, "the boot")
				} else {
					s5VerifiesOnce(t, pool, root, mark, "the boot")
				}
				want := prName(s5SelectionRepo, tc.selected)
				prefix := fmt.Sprintf("%s:%d:", root.Key, root.Generation)
				if marks := textRows(t, pool, `select event_id from processed_events where source = $1 and starts_with(event_id, $2) order by event_id`,
					record.TakenMergeSource, prefix); !slices.Equal(marks, []string{prefix + "a:" + want}) {
					t.Fatalf("after the boot the taken-merge marks of %s are %v, want a's alone naming %s, its merge run's selection, not the branch's #%d",
						root.Key, marks, want, tc.ranked)
				}
				var ends []string
				for _, w := range stepWrites(t, pool, root.Key) {
					if w.Kind == string(record.PlaceMerge) && w.Task == "a" && isEnd(w) {
						ends = append(ends, pullRequestOfWrite(&w))
					}
				}
				if !slices.Equal(ends, []string{want}) {
					t.Fatalf("after the boot the ends of a's merge step name %q, want one naming %s, the merge the boot took", ends, want)
				}
			})
		}
	}
}

// The run whose pull request stands for a task's selection is the latest ordinary run of the place
// the task stands at, never an extra run of that place (record.Run.AuxiliaryRead), as the engine's
// read of that run passes over one (record.Store.PullRequestRowOfLatestRun): task a stands at its
// step, whose run named #46 and ended, and an extra run of that step named #47 after it, while a's
// branch ranks #44. The projection's read of each task's pull request
// (record.Store.ProjectionPullRequests) and the read of a task's merge
// (record.Store.MergeRunPullRequestRow), whose rule the core's loader reads too, each answer #46.
func TestARunSelectionPassesOverAnExtraRunOfItsPlace(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation, s5TaskA(record.TaskRunning, stepPlace(1)))
	records := record.NewStore()
	var pulls []record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if err := records.DeletePullRequest(ctx, tx, s5SelectionRepo, 42); err != nil {
			return err
		}
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"))
		if err != nil {
			return err
		}
		for _, number := range []int{44, 46, 47} {
			pr := s5SelectionRow(number, branch, time.Time{})
			if number != 44 {
				pr.State = record.PullRequestClosed
			}
			pulls = append(pulls, pr)
		}
		return nil
	})
	for _, pr := range pulls {
		pr.Issue = root.Key
		seedPR(t, pool, pr)
	}
	step, token := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, agentClaim(t, root.Key, "implementer")
	s5StartRunNaming(t, pool, root, step, token, record.RunEntry{Entry: 1, Task: "Do a."}, *storedPullRequest(t, pool, s5SelectionRepo, 46), nil,
		stepClock, false)
	s5StartRunNaming(t, pool, root, step, token, record.RunEntry{Entry: 2}, *storedPullRequest(t, pool, s5SelectionRepo, 47),
		&record.AuxiliaryRead{Head: "head-a", Inputs: map[string]string{"a": "head-a"}}, stepClock.Add(time.Minute), false)
	var ranked, merge *record.PullRequest
	var projected map[string]record.ProjectedPullRequests
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		ctx := t.Context()
		if ranked, err = records.PullRequestRowOfTask(ctx, tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a")); err != nil {
			return err
		}
		if projected, err = records.ProjectionPullRequests(ctx, tx, []string{root.Key}); err != nil {
			return err
		}
		merge, err = records.MergeRunPullRequestRow(ctx, tx, root.Key, "a")
		return err
	})
	if ranked == nil || ranked.Number != 44 {
		t.Fatalf("a's branch ranks %+v, want #44: this case proves nothing", ranked)
	}
	if own := projected[root.Key].Tasks["a"]; own == nil || own.Number != 46 {
		t.Errorf("the projection reads a's pull request as %+v, want #46, the pull request of its step's ordinary run, not the extra run's #47", own)
	}
	if merge == nil || merge.Number != 46 {
		t.Errorf("the merge read of a answers %+v, want #46, the pull request of its step's ordinary run, not the extra run's #47", merge)
	}
}

// The workflow core's loader reads each task's own pull request and the selection its run made
// from one read of the issue's pull requests (record.ReadPlanPullRequests), which answers as the
// reads of one task do: its own pull request as record.Store.PullRequestRowOfTask ranks it, and the
// run of its place as record.Store.PullRequestRowOfLatestRun reads it. Each task stands at its
// first step: a's run there named #46 while its branch ranks #44 (a selection), b's run named none
// while its branch ranks #45 (a run with no selection), and c's place has no run while its branch
// ranks #47 (no run). The read keeps b and c apart: b's run is a known absence, and c has none.
// The runs of a and b ended at a step before the merge, which the core reads as no selection and
// ranks the task's branch (corerun/workflowcore's
// TestATasksSelectionBeforeItsMergeIsItsOpenRunsAndAtItsMergeItsLatestRuns); at a task's merge, or
// while the run is open, b's known absence takes no merge.
//
// The control (s5-integ2/plant-plan-pulls-no-run.patch): ReadPlanPullRequests answering a run
// that names none for a task whose place has no run, under which c reads as b does.
func TestOneReadOfAPlansPullRequestsAnswersAsEachTasksOwnReads(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation, s5TaskA(record.TaskRunning, stepPlace(1)), *s5BesideA(record.TaskRunning, stepPlace(1)),
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskRunning, place: stepPlace(1)})
	records := record.NewStore()
	var pulls []record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if err := records.DeletePullRequest(ctx, tx, s5SelectionRepo, 42); err != nil {
			return err
		}
		for _, own := range []struct {
			task    string
			numbers []int
		}{{"a", []int{44, 46}}, {"b", []int{45}}, {"c", []int{47}}} {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, root.Key, root.Generation, own.task))
			if err != nil {
				return err
			}
			for _, number := range own.numbers {
				pr := s5SelectionRow(number, branch, time.Time{})
				if number == 46 {
					pr.State = record.PullRequestClosed
				}
				pulls = append(pulls, pr)
			}
		}
		return nil
	})
	for _, pr := range pulls {
		pr.Issue = root.Key
		seedPR(t, pool, pr)
	}
	s5StartRunNaming(t, pool, root, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, agentClaim(t, root.Key, "implementer"),
		record.RunEntry{Entry: 1, Task: "Do a."}, *storedPullRequest(t, pool, s5SelectionRepo, 46), nil, stepClock, false)
	// b's start decided no pull request (record.RunStart.PullRequestRead with none), so its run
	// names none.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, place, token, started := t.Context(), record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1}, agentClaim(t, root.Key, "implementer-2"), stepClock
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, root.Key, root.Generation, "b"), stepPlace(1),
			record.RunStart{Claim: token, StartedAt: started, Entry: record.RunEntry{Entry: 1, Task: "Do b."}, PullRequestRead: true,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: StepID(root.Key, root.Generation, place, ref.Starts()), Task: "b", Step: 1, Kind: record.PlaceStep,
						Agent: string(token), Generation: root.Generation, StartedAt: &started}
				}})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	})
	type ownReads struct {
		ranked, selected *record.PullRequest
		ran              bool
	}
	var read record.PlanPullRequests
	reads := map[string]ownReads{}
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		ctx := t.Context()
		if read, err = record.ReadPlanPullRequests(ctx, tx, root.Key); err != nil {
			return err
		}
		for _, task := range []string{"a", "b", "c"} {
			id := storedTaskID(t, tx, records, root.Key, root.Generation, task)
			var own ownReads
			if own.ranked, err = records.PullRequestRowOfTask(ctx, tx, id); err != nil {
				return err
			}
			if own.selected, own.ran, err = records.PullRequestRowOfLatestRun(ctx, tx, id, stepPlace(1)); err != nil {
				return err
			}
			reads[task] = own
		}
		return nil
	})
	number := func(pr *record.PullRequest) int {
		if pr == nil {
			return 0
		}
		return pr.Number
	}
	for task, want := range map[string]struct {
		ranked, selected int
		ran              bool
	}{"a": {44, 46, true}, "b": {45, 0, true}, "c": {47, 0, false}} {
		if own := reads[task]; number(own.ranked) != want.ranked || number(own.selected) != want.selected || own.ran != want.ran {
			t.Fatalf("the reads of task %s answer ranked #%d, run %t naming #%d; want #%d, %t, #%d (0: none): this case proves nothing", task,
				number(own.ranked), own.ran, number(own.selected), want.ranked, want.ran, want.selected)
		}
	}
	for _, task := range []string{"a", "b", "c"} {
		own := reads[task]
		if got := read.Ranked(task); number(got) != number(own.ranked) || got != nil && got.Repo != own.ranked.Repo {
			t.Errorf("the one read ranks %+v for task %s, want %+v, as PullRequestRowOfTask ranks it", got, task, own.ranked)
		}
		run, ran := read.Run(task)
		if ran != own.ran || number(run.Row) != number(own.selected) || run.Row != nil && run.Row.Repo != own.selected.Repo ||
			ran && (run.Named == nil) != (own.selected == nil) {
			t.Errorf("the one read answers task %s's run %+v (ran %t), want ran %t naming %+v, as PullRequestRowOfLatestRun reads it", task, run,
				ran, own.ran, own.selected)
		}
	}
}
