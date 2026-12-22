package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func readNamedCheck(t *testing.T, rig *waitRig, check record.ProductionCheck) record.ProductionCheck {
	t.Helper()
	var got *record.ProductionCheck
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		got, err = record.NewStore().ProductionCheckAt(t.Context(), tx, check.Issue, check.OpenedAt)
		return err
	})
	if got == nil {
		t.Fatalf("no check of %s opened at %s", check.Issue, check.OpenedAt)
	}
	return *got
}

func twoMergeChecks(t *testing.T, phaseAt phase.Phase, status string) (*waitRig, record.ProductionCheck, record.ProductionCheck) {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phaseAt, status)
	issue := rig.issue(waitRoot)
	open := func(merge record.Merge) {
		factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
			return rig.engine.openCheck(ctx, tx, issue, merge, false)
		})
	}
	open(record.Merge{Repo: waitRepo, Number: 41, SHA: waitRootMerge})
	open(record.Merge{Repo: waitRepo, Number: 42, SHA: waitLaterMerge})
	open(record.Merge{Repo: waitRepo, Number: 41, SHA: waitRootMerge})
	var checks []record.ProductionCheck
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		checks, err = record.NewStore().OpenProductionChecksOfTree(t.Context(), tx, issue.Tree)
		return err
	})
	if len(checks) != 2 || checks[0].MergeSHA != waitRootMerge || checks[1].MergeSHA != waitLaterMerge ||
		rig.rows(waitRoot, "check_bound") != 2 {
		t.Fatalf("tree's open checks = %+v, want one check per merge in opening order", checks)
	}
	return rig, checks[0], checks[1]
}

func TestEachRowOfACheckActsOnTheCheckItNames(t *testing.T) {
	t.Parallel()
	type run func(*testing.T, *waitRig, record.ProductionCheck, record.ProductionCheck)
	end := func(rig *waitRig, first record.ProductionCheck) {
		rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, Cause: "look bound"})
	}
	unchanged := func(t *testing.T, rig *waitRig, second record.ProductionCheck) {
		t.Helper()
		if got := readNamedCheck(t, rig, second); !reflect.DeepEqual(got, second) {
			t.Fatalf("the second check changed: %+v -> %+v", second, got)
		}
	}
	started := func(last bool) run {
		return func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
			got := readNamedCheck(t, rig, first)
			if !got.Open() || !got.LookOpen || got.Looks != 2 || got.Last != last {
				t.Fatalf("first check = %+v, want look 2 open with Last=%t", got, last)
			}
			starts := superviseRowsOf(t, rig.pool, waitRoot, "start")
			if start := starts[len(starts)-1]; start.CheckLook != 2 || !start.CheckOpenedAt.Equal(first.OpenedAt) {
				t.Fatalf("start = %+v, want the first check's second look", start)
			}
			unchanged(t, rig, second)
		}
	}
	closed := func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
		for _, check := range []record.ProductionCheck{first, second} {
			if got := readNamedCheck(t, rig, check); got.Open() || got.Outcome != record.CheckNotRun {
				t.Fatalf("old check = %+v, want it retained as not_run", got)
			}
		}
	}
	// The report route and outbox start have separate adapter tests.
	for _, tc := range []struct {
		name      string
		act, want run
	}{
		{"check_look",
			func(_ *testing.T, rig *waitRig, first, _ record.ProductionCheck) { end(rig, first) },
			func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				if got := readNamedCheck(t, rig, first); got.LookOpen || !got.Open() || got.WakeAt == nil {
					t.Fatalf("first check after its look bound = %+v", got)
				}
				unchanged(t, rig, second)
			}},
		{"check_wake and start",
			func(t *testing.T, rig *waitRig, first, _ record.ProductionCheck) {
				end(rig, first)
				check := readNamedCheck(t, rig, first)
				if check.WakeAt == nil {
					t.Fatal("the first check did not name a wake")
				}
				rig.now = *check.WakeAt
				rig.fact(intake.CheckWakeDue{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, WakeAt: *check.WakeAt})
			}, started(false)},
		{"check_bound",
			func(_ *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				end(rig, first)
				rig.now = second.BoundAt.Add(time.Hour) // Both are due; the fact names the first.
				rig.fact(intake.CheckBound{Issue: waitRoot, OpenedAt: first.OpenedAt})
			}, started(true)},
		{"report",
			func(t *testing.T, rig *waitRig, first, _ record.ProductionCheck) {
				if answer := rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, Verdict: "pass"}); answer.Refusal != nil {
					t.Fatal(answer.Refusal)
				}
			},
			func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				if got := readNamedCheck(t, rig, first); got.Open() || got.Outcome != record.CheckRecorded {
					t.Fatalf("first check after its pass = %+v", got)
				}
				if rig.rows(waitRoot, "issue_suspend") != 0 {
					t.Fatal("the first pass suspended the issue while the second look was open")
				}
				unchanged(t, rig, second)
			}},
		{"leave",
			func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				rig.seedChild(waitChild, phase.Done, "done")
				child := rig.issue(waitChild)
				// The record keys a pull request by its repository and number, and the root holds #42.
				second.Number = 44
				seedPR(t, rig.pool, record.PullRequest{Issue: child.Key, Repo: waitRepo, Number: second.Number,
					Branch: "legion/" + child.Key, Base: "main", State: record.PullRequestMerged, MergeSHA: second.MergeSHA})
				first.Issue, second.Issue = child.Key, child.Key
				second.ClosedAt, second.Outcome, second.LookOpen = &rig.now, record.CheckRecorded, false
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					if err := records.PutProductionCheck(t.Context(), tx, first); err != nil {
						return err
					}
					return records.PutProductionCheck(t.Context(), tx, second)
				})
				leave := func() {
					factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
						return rig.engine.leave(ctx, tx, child, "done", "a test")
					})
				}
				leave()
				if got := rig.rows(child.Key, "issue_suspend"); got != 0 {
					t.Fatalf("leave with the earlier check open queued %d pod suspensions, want none", got)
				}
				// Close the remaining check without effects, so the only suspension can come from leave.
				first.ClosedAt, first.Outcome, first.LookOpen = &rig.now, record.CheckRecorded, false
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().PutProductionCheck(t.Context(), tx, first)
				})
				leave()
			},
			func(t *testing.T, rig *waitRig, _, _ record.ProductionCheck) {
				if got := rig.rows(waitChild, "issue_suspend"); got != 1 {
					t.Fatalf("leave with both checks closed queued %d pod suspensions, want one", got)
				}
			}},
		{"re-entry",
			func(t *testing.T, rig *waitRig, _, _ record.ProductionCheck) {
				// The re-entry API reads a child in a running tree.
				root := rig.issue(waitRoot)
				root.Key, root.Tree, root.Phase, root.Status = waitChild, waitChild, phase.Implementing, "in_progress"
				seedIssue(t, rig.pool, root)
				seedTreeLifecycle(t, rig.pool, root.Key)
				child := rig.issue(waitRoot)
				child.Tree, child.Parent = root.Key, &root.Key
				seedIssue(t, rig.pool, child)
				factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					return rig.engine.ReenterChild(ctx, tx, child, intake.DispatchIssue{Key: child.Key, Parent: root.Key, Status: "todo", Title: child.Title, Seq: 2})
				})
			}, func(t *testing.T, rig *waitRig, first, second record.ProductionCheck) {
				retired := superviseRowsOf(t, rig.pool, waitRoot, "retire_look")
				for _, check := range []record.ProductionCheck{first, second} {
					unchanged(t, rig, check)
					if !slices.ContainsFunc(retired, func(row record.SuperviseRequest) bool {
						return row.CheckOpenedAt.Equal(check.OpenedAt) && row.CheckLook == check.Looks
					}) {
						t.Errorf("re-entry did not retire the task of check %s", check.OpenedAt)
					}
				}
			}},
		{"next change",
			func(t *testing.T, rig *waitRig, _, _ record.ProductionCheck) {
				issue := rig.issue(waitRoot)
				factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					_, err := rig.engine.StartNextChange(ctx, tx, issue, nil, ChangePlace{})
					return err
				})
			}, closed},
		{"new generation",
			func(t *testing.T, rig *waitRig, _, _ record.ProductionCheck) {
				issue := rig.issue(waitRoot)
				issue.Generation++
				factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
					return rig.engine.openCheck(ctx, tx, issue, record.Merge{Number: 43, SHA: "next", Repo: waitRepo}, false)
				})
			}, closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, first, second := twoMergeChecks(t, phase.Done, "done")
			tc.act(t, rig, first, second)
			tc.want(t, rig, first, second)
		})
	}
}

func TestTheCloseWaitsForEachCheckOfTheGeneration(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	first := productionCheck(t, rig.pool, waitRoot)
	rig.laterMerge()
	answer := answerOf(waitRoot, nil, passing("c-after", waitLaterMerge))
	rig.read(waitRoot, answer)
	second := productionCheck(t, rig.pool, waitRoot)
	stored := rig.stored(waitRoot)
	if len(stored.ProductionChecks) != 2 || stored.ProductionChecks[0].MergeSHA != waitRootMerge || stored.ProductionChecks[1].MergeSHA != waitLaterMerge {
		t.Fatalf("stored wait = %+v, want both checks oldest first", stored.ProductionChecks)
	}
	doc, err := record.CloseWaitDocument(rig.issue(waitRoot))
	if err != nil {
		t.Fatal(err)
	}
	for _, merge := range []string{waitRootMerge, waitLaterMerge} {
		if !strings.Contains(doc, merge) {
			t.Fatalf("close-wait.md does not name merge %s", merge)
		}
	}
	rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1, OpenedAt: second.OpenedAt, Verdict: "pass"})
	rig.read(waitRoot, answer)
	rig.stands(waitRoot, phase.Verifying, "testing")
	if holds := rig.stored(waitRoot).ProductionChecks; len(holds) != 1 || holds[0].MergeSHA != first.MergeSHA {
		t.Fatalf("stored wait after the newer merge passes = %+v, want the earlier check alone", holds)
	}
	rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, Verdict: "pass"})
	rig.read(waitRoot, answer)
	rig.stands(waitRoot, phase.Done, "done")
}

func TestATakenMergeOpensItsCheckBeforeTheFirstCloseRead(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	checks := checkOfEachMerge(t, rig.pool, waitRoot, "taking the merge before reading Verification",
		record.Merge{Repo: waitRepo, Number: waitRootNumber, SHA: waitRootMerge})
	if got := checks[0]; !got.LookOpen || got.Looks != 1 {
		t.Fatalf("the taken merge has check %+v, want its first look open before a close read", got)
	}
}

func TestUnfinishedChildHoldsTheChecksOfTwoTaskMerges(t *testing.T) {
	t.Parallel()
	rig, a, b := twoMergingTasks(t, claim.RoleTester, record.TaskPlace{Kind: record.PlaceMerge})
	rig.seedChild("LEGION-210", phase.Implementing, "in_progress")
	mustTake(t, "GitHub's merge of a", rig.fact(a))
	checkOfEachMerge(t, rig.pool, waitRoot, "a merges while the child is unfinished")
	mustTake(t, "GitHub's merge of b", rig.fact(b))
	rig.stands(waitRoot, phase.Verifying, "testing")
	checkOfEachMerge(t, rig.pool, waitRoot, "b merges while the child is unfinished")
	answer := answerOf(waitRoot, nil, passing("c-after", b.MergeSHA))
	rig.read(waitRoot, answer)
	checkOfEachMerge(t, rig.pool, waitRoot, "the close read while the child is unfinished")
	mustTake(t, "the child leaves", rig.fact(intake.DispatchIssue{
		Key: "LEGION-210", Type: "issue.closed", Status: "done", Title: "LEGION-210", Parent: waitRoot, Rank: "V", Seq: 2,
	}))
	rig.read(waitRoot, answer)
	checks := checkOfEachMerge(t, rig.pool, waitRoot, "the child leaves",
		record.Merge{Repo: a.Repo, Number: a.Number, SHA: a.MergeSHA},
		record.Merge{Repo: b.Repo, Number: b.Number, SHA: b.MergeSHA})
	if checks[0].Task != "a" || checks[1].Task != "b" {
		t.Fatalf("the child released checks for the wrong tasks: %+v", checks)
	}
}

func twoMergingTasks(t *testing.T, role claim.Role, bPlace record.TaskPlace) (*waitRig, intake.PullRequestMerged, intake.PullRequestMerged) {
	t.Helper()
	rig := newWaitRig(t, role)
	seedIssue(t, rig.pool, record.Issue{Key: waitRoot, Tree: waitRoot, Project: "LEGION", Title: "root", Repo: waitRepo,
		DefaultBranch: "main", GitHubRepo: waitRepo, Generation: waitGeneration, Status: "retro", DispatchStatus: "retro", Rank: "U",
		LastDispatchSeq: 1})
	seedTreeLifecycle(t, rig.pool, waitRoot)
	branch := claim.IssueBranch(waitRoot)
	steps := []string{"implementer", "tester:shared", "acceptance:owner"}
	seedTasks(t, rig.pool, waitRoot, waitGeneration,
		planTask{id: "input", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"},
			state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "a", steps: steps, agents: []claim.Agent{"implementer", "tester", "architect"},
			needs: []string{"input"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: steps, agents: []claim.Agent{"implementer-2", "tester", "architect"},
			state: record.TaskRunning, place: bPlace})
	seedTaskBranch(t, rig.pool, waitRoot, "a", branch)
	seedTaskBranch(t, rig.pool, waitRoot, "b", branch+".b")
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo,
		Number: waitRootNumber, Branch: branch, Base: "main", HeadSHA: headOne, Failing: []string{}})
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo,
		Number: waitChildNumber, Branch: branch + ".b", Base: "main", HeadSHA: headTwo, Failing: []string{}})
	seedRunAt(t, rig.pool, waitRoot, waitGeneration, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		agentClaim(t, waitRoot, "tester"), record.RunEntry{Entry: 1, Task: "Test A."}, waitMergedAt.Add(-time.Hour), false)
	// Only the test seeds these running tasks; the release's boot path predates several merge runs.
	rig.apply = func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(t.Context(), testpg.ForProject(rig.pool), "api", id, fact, rig.engine, admissionStub{})
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}
	return rig,
		intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, HeadSHA: headOne, MergedAt: waitMergedAt},
		intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitLaterMerge, HeadSHA: headTwo, MergedAt: waitMergedAt.Add(time.Second)}
}

func TestALinkedMergeWithoutATaskGivesItsCheckToAFreshTester(t *testing.T) {
	t.Parallel()
	rig, _, _ := twoMergingTasks(t, claim.RoleTester, record.TaskPlace{Kind: record.PlaceMerge})
	aTester := agentClaim(t, waitRoot, "tester")
	bTester := agentClaim(t, waitRoot, "tester-2")
	seedRunAt(t, rig.pool, waitRoot, waitGeneration, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2},
		bTester, record.RunEntry{Entry: 2, Task: "Test B."}, waitMergedAt.Add(-time.Hour), false)
	issue := rig.issue(waitRoot)
	merge := record.Merge{Repo: "acme/linked", Number: 61, SHA: waitChildMerge}
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.openCheck(ctx, tx, issue, merge, false)
	})
	check := checkOfEachMerge(t, rig.pool, waitRoot, "the separate linked merge", merge)[0]
	if check.Task != "" || !check.LookOpen || check.Worker == "" || check.Worker == aTester || check.Worker == bTester {
		t.Fatalf("the linked merge opened check %+v; want a fresh tester and no task guessed from the plan", check)
	}
	lookStartsOn(t, rig, waitRoot, check.Worker)
}

func TestEachMergeOfTheTasksThatMergeHasItsOwnProductionCheck(t *testing.T) {
	t.Parallel()
	rig, a, _ := twoMergingTasks(t, claim.RoleTester, stepPlace(1))
	mustTake(t, "GitHub's merge of a", rig.fact(a))
	stillOpen(t, rig.pool, waitRoot, phase.Implementing, "a's early merge")
	want := record.Merge{Repo: a.Repo, Number: a.Number, SHA: a.MergeSHA}
	first := checkOfEachMerge(t, rig.pool, waitRoot, "a's merge while b implements", want)[0]
	if first.Task != "a" || first.Generation != waitGeneration || !first.LookOpen || first.LookID == "" {
		t.Fatalf("check after a merges = %+v, want a's first active look in this run", first)
	}
	starts := superviseRowsOf(t, rig.pool, waitRoot, "start")
	if !slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
		return start.CheckLook == 1 && start.CheckOpenedAt.Equal(first.OpenedAt) && start.LookID == first.LookID &&
			start.Claim != "" && start.Claim != agentClaim(t, waitRoot, "tester")
	}) {
		t.Fatalf("no first look on a separate tester claim; b still needs the tester shared with a")
	}
	_ = rig.fact(a)
	if replay := checkOfEachMerge(t, rig.pool, waitRoot, "redelivery of a's merge", want)[0]; !reflect.DeepEqual(first, replay) {
		t.Fatalf("replay changed a's existing check: got %+v, want %+v", replay, first)
	}
}

func TestClosingAfterTwoTaskMergesWaitsForTheEarlierCheckToo(t *testing.T) {
	t.Parallel()
	rig, a, b := twoMergingTasks(t, claim.RoleTester, record.TaskPlace{Kind: record.PlaceMerge})
	mustTake(t, "GitHub's merge of a", rig.fact(a))
	mustTake(t, "GitHub's merge of b", rig.fact(b))
	rig.stands(waitRoot, phase.Verifying, "testing")
	checks := checkOfEachMerge(t, rig.pool, waitRoot, "both task merges, before the close read",
		record.Merge{Repo: a.Repo, Number: a.Number, SHA: a.MergeSHA},
		record.Merge{Repo: b.Repo, Number: b.Number, SHA: b.MergeSHA})
	first, second := checks[0], checks[1]
	if first.Task != "a" || second.Task != "b" || !first.LookOpen || !second.LookOpen || first.LookID == second.LookID {
		t.Fatalf("checks after both merges = %+v, want each task and a distinct active look", checks)
	}
	// A timeout of the earlier look must not retire the later look or its task.
	rig.fact(intake.CheckLookEnded{Issue: waitRoot, OpenedAt: first.OpenedAt, Look: first.Looks, Cause: wakeNamed})
	if got := readNamedCheck(t, rig, second); !reflect.DeepEqual(got, second) {
		t.Fatalf("timing out a's look changed b's check: got %+v, want %+v", got, second)
	}
	mustTake(t, "b's production pass", rig.fact(intake.CheckReport{Issue: waitRoot, Look: second.Looks, OpenedAt: second.OpenedAt, Verdict: "pass"}))
	answer := answerOf(waitRoot, nil, passing("c-after", b.MergeSHA))
	rig.read(waitRoot, answer)
	rig.stands(waitRoot, phase.Verifying, "testing")
	if holds := rig.stored(waitRoot).ProductionChecks; len(holds) != 1 || holds[0].MergeSHA != a.MergeSHA {
		t.Fatalf("after b's pass the close waits for %+v, want only a's check", holds)
	}
	mustTake(t, "a's production pass", rig.fact(intake.CheckReport{Issue: waitRoot, Look: first.Looks, OpenedAt: first.OpenedAt, Verdict: "pass"}))
	rig.read(waitRoot, answer)
	rig.stands(waitRoot, phase.Done, "done")
}

func TestClosingOnChecksUsesTheRecordedVerifyingTask(t *testing.T) {
	t.Parallel()
	rig, a, b := twoMergingTasks(t, claim.RoleTester, record.TaskPlace{Kind: record.PlaceMerge})
	ctx := t.Context()
	branch := claim.IssueBranch(waitRoot)
	for i, merge := range []intake.PullRequestMerged{a, b} {
		branchOf := branch
		if i == 1 {
			branchOf += ".b"
		}
		seedPR(t, rig.pool, record.PullRequest{Issue: waitRoot, Repo: merge.Repo, Number: merge.Number, Branch: branchOf,
			Base: "main", State: record.PullRequestMerged, HeadSHA: merge.HeadSHA, MergeSHA: merge.MergeSHA, MergedAt: merge.MergedAt,
			MergedAsOwn: true, Failing: []string{}})
	}
	// Seed taken merges here so no earlier merge router can hide a failure in the close.
	if _, err := rig.pool.Exec(ctx, `update plan_tasks set state = 'done', verifying_over = (task = 'b')
		where issue = $1 and generation = $2`, waitRoot, int64(waitGeneration)); err != nil {
		t.Fatal(err)
	}
	issue := rig.issue(waitRoot)
	issue.OwnState, issue.Phase, issue.Status = record.IssueVerifying, phase.Verifying, "testing"
	issue.Merge = record.Merge{Repo: b.Repo, Number: b.Number, SHA: b.MergeSHA, Head: b.HeadSHA, MergedAt: b.MergedAt, Base: "main"}
	// The fixture writes the verifying state directly, so it must also stamp that entry before the read.
	wait, err := enteredAt(issue, rig.now.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := putStoredWait(&issue, wait); err != nil {
		t.Fatal(err)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		if err := record.NewStore().PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Verifying}); err != nil {
			return err
		}
		if _, err := record.NewStore().PutMergeSnapshot(ctx, tx, issue.Key, issue.Merge); err != nil {
			return err
		}
		_, err := record.NewStore().PutCheckRead(ctx, tx, record.CheckRead{Issue: waitRoot, Generation: waitGeneration,
			ReadAt: rig.now, RecordedAt: rig.now, Answer: []byte(`{"results":{"issue":"LEGION-208"}}`)})
		return err
	})
	passed := func(merge intake.PullRequestMerged) {
		t.Helper()
		rig.now = rig.now.Add(time.Second)
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			return record.NewStore().PutProductionCheck(ctx, tx, record.ProductionCheck{
				Issue: waitRoot, Project: issue.Project, Tree: issue.Tree, Repo: merge.Repo, Number: merge.Number, MergeSHA: merge.MergeSHA,
				OpenedAt: rig.now, BoundAt: rig.now.Add(time.Hour), ClosedAt: &rig.now, Outcome: record.CheckRecorded, Role: claim.RoleTester,
				Generation: issue.Generation, OpenedGeneration: issue.Generation,
			})
		})
	}
	judge := func() {
		t.Helper()
		factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
			current, err := rig.engine.store.Issue(ctx, tx, waitRoot)
			if err != nil || current == nil {
				return fmt.Errorf("read %s before closing on checks: issue=%v err=%v", waitRoot, current, err)
			}
			return rig.engine.judgeClose(ctx, tx, *current)
		})
	}
	passed(b)
	judge()
	rig.stands(waitRoot, phase.Verifying, "testing")
	if holds := rig.stored(waitRoot).ProductionHolds(); len(holds) != 1 || holds[0].MergeSHA != a.MergeSHA || holds[0].State != record.ProductionOpening {
		t.Fatalf("the close's missing-check wait = %+v, want an opening for a's merge only", holds)
	}
	passed(a)
	judge()
	rig.stands(waitRoot, phase.Done, "done")
}

func TestAResultOpensNoLookOnACheckOfAnEarlierGeneration(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration-1, waitRootMerge, record.CheckNotRun)
	old := *productionCheck(t, rig.pool, waitRoot)
	answer := answerOf(waitRoot, nil, noResult("c-after", waitRootMerge))
	// Record the preceding read without letting its handler open the current check.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		encoded, err := json.Marshal(answer)
		if err != nil {
			return err
		}
		_, err = record.NewStore().PutCheckRead(t.Context(), tx, record.CheckRead{
			Issue: waitRoot, Generation: waitGeneration, ReadAt: rig.now, RecordedAt: rig.now, Answer: encoded,
		})
		return err
	})
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 10, Check: "c-after", ResultID: "r-new", Verdict: "pass", Commit: waitRootMerge})
	if got := readNamedCheck(t, rig, old); !reflect.DeepEqual(got, old) {
		t.Fatalf("result changed the earlier generation's check: closed=%v looks=%d relookSeq=%d, want closed not_run at look 1", !got.Open(), got.Looks, got.RelookSeq)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if got := readNamedCheck(t, rig, old); !reflect.DeepEqual(got, old) {
		t.Fatalf("result or fresh read changed an earlier generation's check: %+v -> %+v", old, got)
	}
	if current := productionCheck(t, rig.pool, waitRoot); current.Generation != waitGeneration || current.Looks != 1 {
		t.Fatalf("current check = %+v, want generation %d's first look alone", current, waitGeneration)
	}
}

func TestAResultAtALaterCommitReopensTheNewestMergesCheck(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckNotRun)
	closed := *productionCheck(t, rig.pool, waitRoot)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 10, Check: "c-after", ResultID: "r-new", Verdict: "pass", Commit: headThree})
	if got := readNamedCheck(t, rig, closed); !got.Open() || !got.LookOpen || got.Looks != 2 || got.LastWakeKind != wakeResult {
		t.Fatalf("check after result at a later commit: open=%t lookOpen=%t looks=%d wake=%q, want look 2 woken by result", got.Open(), got.LookOpen, got.Looks, got.LastWakeKind)
	}
}

func TestAPassingReadReopensBothNotRunChecks(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckNotRun)
	first := *productionCheck(t, rig.pool, waitRoot)
	rig.laterMerge()
	rig.now = rig.now.Add(time.Minute)
	rig.seedCheck(waitRoot, waitGeneration, waitLaterMerge, record.CheckNotRun)
	second := *productionCheck(t, rig.pool, waitRoot)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitLaterMerge)))
	for _, closed := range []record.ProductionCheck{first, second} {
		if got := readNamedCheck(t, rig, closed); !got.Open() || !got.LookOpen || got.Looks != 2 || got.LastWakeKind != wakeRead {
			t.Errorf("check %s after a passing read: open=%t lookOpen=%t looks=%d wake=%q, want look 2 woken by read",
				got.MergeSHA, got.Open(), got.LookOpen, got.Looks, got.LastWakeKind)
		}
	}
}

func TestAResultWithoutAMatchingMergeReopensBothNotRunChecks(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckNotRun)
	first := *productionCheck(t, rig.pool, waitRoot)
	rig.laterMerge()
	rig.now = rig.now.Add(time.Minute)
	rig.seedCheck(waitRoot, waitGeneration, waitLaterMerge, record.CheckNotRun)
	second := *productionCheck(t, rig.pool, waitRoot)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitLaterMerge)))
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 10, Check: "c-after", ResultID: "r-new", Verdict: "pass", Commit: headThree})
	for _, closed := range []record.ProductionCheck{first, second} {
		if got := readNamedCheck(t, rig, closed); !got.Open() || !got.LookOpen || got.Looks != 2 || got.LastWakeKind != wakeResult {
			t.Errorf("check %s after an unmatched result: open=%t lookOpen=%t looks=%d wake=%q, want look 2 woken by result",
				got.MergeSHA, got.Open(), got.LookOpen, got.Looks, got.LastWakeKind)
		}
	}
}

func TestAResultAtTheFirstMergesCommitReopensOnlyThatCheck(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckNotRun)
	first := *productionCheck(t, rig.pool, waitRoot)
	rig.laterMerge()
	rig.now = rig.now.Add(time.Minute)
	rig.seedCheck(waitRoot, waitGeneration, waitLaterMerge, record.CheckNotRun)
	second := *productionCheck(t, rig.pool, waitRoot)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitLaterMerge)))
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 10, Check: "c-after", ResultID: "r-first", Verdict: "pass", Commit: waitRootMerge})
	if got := readNamedCheck(t, rig, first); !got.Open() || !got.LookOpen || got.Looks != 2 || got.LastWakeKind != wakeResult {
		t.Errorf("matched check after the result: open=%t lookOpen=%t looks=%d wake=%q, want look 2 woken by result",
			got.Open(), got.LookOpen, got.Looks, got.LastWakeKind)
	}
	if got := readNamedCheck(t, rig, second); !reflect.DeepEqual(got, second) {
		t.Errorf("unmatched check changed: %+v -> %+v", second, got)
	}
}

func TestTheLastActiveLookKeepsItsRoleLiveIfAnotherCheckStillNeedsIt(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Done, phase.Verifying} {
		for _, verdict := range []string{"pass", "fail"} {
			t.Run(string(at)+"/"+verdict, func(t *testing.T) {
				status := PhaseStatus(at)
				rig, first, second := twoMergeChecks(t, at, status)
				rig.fact(intake.CheckReport{Issue: waitRoot, OpenedAt: first.OpenedAt, Look: 1, Verdict: "pending", Summary: "waiting for deployment"})
				pending := readNamedCheck(t, rig, first)
				rig.fact(intake.CheckReport{Issue: waitRoot, OpenedAt: second.OpenedAt, Look: 1, Verdict: verdict, Summary: "the second merge was checked"})
				if got := superviseRowsOf(t, rig.pool, waitRoot, "suspend"); len(got) != 0 {
					t.Fatalf("suspensions after last active look %s = %+v, want the pending checker's live session kept", verdict, got)
				}
				if got := rig.rows(waitRoot, "issue_suspend"); got != 0 {
					t.Fatalf("issue suspend rows = %d, want ordinary idle release to decide the pod", got)
				}
				if got := readNamedCheck(t, rig, first); !reflect.DeepEqual(got, pending) {
					t.Fatalf("closing the second check changed the pending first check: %+v -> %+v", pending, got)
				}
			})
		}
	}
}

func TestADroppedWakeOfOneCheckLeavesTheOtherChecksWakes(t *testing.T) {
	t.Parallel()
	rig, first, second := twoMergeChecks(t, phase.Done, "done")
	for _, check := range []record.ProductionCheck{first, second} {
		wake := check.OpenedAt.Add(time.Hour)
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			for _, at := range []time.Time{{}, wake} {
				payload := record.CheckWakeDue{OpenedAt: check.OpenedAt, Look: 1, WakeAt: at, Reason: "queued retry"}
				if err := rig.engine.enqueueAt(t.Context(), tx, waitRoot, payload, wake); err != nil {
					return err
				}
			}
			return nil
		})
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return record.NewStore().DropUnfencedCheckWakes(t.Context(), tx, first) })
	rows := issueOutboxOf(t, rig.pool, waitRoot, "check_wake")
	if len(rows) != 3 {
		t.Fatalf("wakes after drop = %d, want three", len(rows))
	}
	for _, row := range rows {
		var wake record.CheckWakeDue
		if err := json.Unmarshal(row.payload, &wake); err != nil {
			t.Fatal(err)
		}
		if wake.OpenedAt.Equal(first.OpenedAt) && wake.WakeAt.IsZero() {
			t.Fatalf("the named check's unfenced wake survived: %+v", wake)
		}
	}
}

func TestAFailedClaimCountsAgainstTheCheckItWorked(t *testing.T) {
	t.Parallel()
	rig, first, second := twoMergeChecks(t, phase.Done, "done")
	fact := failedClaim(waitRoot, claim.RoleTester)
	fact.OpenedAt = first.OpenedAt
	rig.fact(fact)
	got, other := readNamedCheck(t, rig, first), readNamedCheck(t, rig, second)
	if got.LookOpen || got.FailedLooks != 1 || !got.Open() || !reflect.DeepEqual(other, second) {
		t.Fatalf("after named failure: first = %+v, second = %+v, want only the first to back off", got, other)
	}
	// A stored fact without an opening still uses the release-before reading of the newest row.
	fact.OpenedAt = time.Time{}
	rig.fact(fact)
	if after := readNamedCheck(t, rig, first); !reflect.DeepEqual(after, got) {
		t.Fatalf("legacy failure changed the first check: %+v -> %+v", got, after)
	}
	if after := readNamedCheck(t, rig, second); after.LookOpen || after.FailedLooks != 1 {
		t.Fatalf("legacy failure left the newest check %+v, want its look ended and counted", after)
	}
}

func TestAFailedClaimCountsAgainstItsPendingLookBeforeTheTurnStarts(t *testing.T) {
	t.Parallel()
	rig, first, second := twoMergeChecks(t, phase.Verifying, "testing")
	first.Generation--
	closedAt := rig.now
	first.ClosedAt, first.LookOpen, first.Outcome = &closedAt, false, record.CheckNotRun
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(t.Context(), tx, first)
	})
	first = readNamedCheck(t, rig, first)
	// The failed claim still serves A for reporting, but failed trying to deliver B's look.
	previous := supervise.CheckLook{Look: first.Looks, OpenedAt: first.OpenedAt}
	pending := supervise.CheckLook{Look: second.Looks, OpenedAt: second.OpenedAt}
	failure := failedClaim(waitRoot, claim.RoleTester)
	c := supervise.Claim{Issue: waitRoot, Project: "LEGION", Role: claim.RoleTester, Token: second.Worker, State: supervise.StateFailed,
		ServingCheckLook: previous, Pending: &supervise.Delivery{CheckLook: pending, Generation: second.Generation},
		Failure: "could not start the check", FailureCause: failure.Cause, Budgets: failure.Budgets}
	if got := c.ServingCheck(); got != previous {
		t.Fatalf("claim serves %+v, want the stored look until the pending task starts", got)
	}
	rig.fact(intake.ClaimFailedOf(c, failure.Limits))
	if got := readNamedCheck(t, rig, second); got.FailedLooks != 1 || got.LookOpen || !got.Open() {
		t.Fatalf("pending check after claim failure: failedLooks=%d lookOpen=%t open=%t, want one failure and its look ended", got.FailedLooks, got.LookOpen, got.Open())
	}
	if got := readNamedCheck(t, rig, first); !reflect.DeepEqual(got, first) {
		t.Fatalf("old check changed: %+v -> %+v", first, got)
	}
}

// A checking claim that fails while it holds a pending task of no look, a phase's or an
// operator's, ends the look of the check it served on a verifying or done issue, as a failure
// with no pending task does. The check it served is the older of two, so the failure is charged
// to that check and not to whichever is newest. An unread pending look still overrides the
// served look and charges its own check.
func TestAFailedClaimWithAPendingTaskOfNoLookCountsAgainstTheCheckItServed(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Done, phase.Verifying} {
		status := PhaseStatus(at)
		for _, tc := range []struct {
			name    string
			pending func(second record.ProductionCheck) *supervise.Delivery
			ownLook bool
		}{
			{name: "a phase task", pending: func(second record.ProductionCheck) *supervise.Delivery {
				return &supervise.Delivery{Phase: phase.Testing, Generation: second.Generation, Entry: 1}
			}},
			{name: "an operator's task", pending: func(record.ProductionCheck) *supervise.Delivery {
				return &supervise.Delivery{ID: "operator-task", Task: "Read the deploy log."}
			}},
			{name: "an unread look of the newer check", ownLook: true, pending: func(second record.ProductionCheck) *supervise.Delivery {
				return &supervise.Delivery{CheckLook: supervise.CheckLook{Look: second.Looks, OpenedAt: second.OpenedAt}, Generation: second.Generation}
			}},
		} {
			t.Run(string(at)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig, first, second := twoMergeChecks(t, at, status)
				failure := failedClaim(waitRoot, claim.RoleTester)
				charged, other := first, second
				if tc.ownLook {
					charged, other = second, first
				}
				c := supervise.Claim{Issue: waitRoot, Project: "LEGION", Role: claim.RoleTester, Token: charged.Worker, State: supervise.StateFailed,
					ServingCheckLook: supervise.CheckLook{Look: first.Looks, OpenedAt: first.OpenedAt}, Pending: tc.pending(second),
					Failure: "could not start the task", FailureCause: failure.Cause, Budgets: failure.Budgets}
				rig.fact(intake.ClaimFailedOf(c, failure.Limits))
				if got := readNamedCheck(t, rig, charged); got.FailedLooks != 1 || got.LookOpen || !got.Open() {
					t.Fatalf("the check the failure names after it: failedLooks=%d lookOpen=%t open=%t, want one failure and its look ended",
						got.FailedLooks, got.LookOpen, got.Open())
				}
				if got := readNamedCheck(t, rig, other); !reflect.DeepEqual(got, other) {
					t.Fatalf("the failure changed the other check: %+v -> %+v", other, got)
				}
			})
		}
	}
}

// A checking claim's failure whose pending task names a look of a verifying or done issue that is
// not the current look of an open check charges no check and moves no issue: a stale look number,
// a closed check, and an opening at which no check stands. A done issue's failure tells nobody,
// as every failure on a done issue that ends no look; a verifying issue's tells its architect
// through the phase path, which holds nothing there.
func TestAFailedClaimNamingALookThatNoLongerHoldsChargesNoCheck(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Done, phase.Verifying} {
		status := PhaseStatus(at)
		for _, tc := range []struct {
			name string
			// look readies the checks and answers the look the failed claim's pending task names.
			look func(t *testing.T, rig *waitRig, first record.ProductionCheck) supervise.CheckLook
		}{
			{"a stale look number", func(t *testing.T, rig *waitRig, first record.ProductionCheck) supervise.CheckLook {
				rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, Cause: "look bound"})
				ended := readNamedCheck(t, rig, first)
				if ended.WakeAt == nil {
					t.Fatal("the first check named no wake after its look bound")
				}
				rig.now = *ended.WakeAt
				rig.fact(intake.CheckWakeDue{Issue: waitRoot, Look: 1, OpenedAt: first.OpenedAt, WakeAt: *ended.WakeAt})
				if got := readNamedCheck(t, rig, first); got.Looks != 2 || !got.LookOpen {
					t.Fatalf("the first check after its wake = %+v, want look 2 open", got)
				}
				return supervise.CheckLook{Look: 1, OpenedAt: first.OpenedAt}
			}},
			{"a closed check", func(t *testing.T, rig *waitRig, first record.ProductionCheck) supervise.CheckLook {
				closed := rig.now
				first.ClosedAt, first.LookOpen, first.Outcome = &closed, false, record.CheckNotRun
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().PutProductionCheck(t.Context(), tx, first)
				})
				return supervise.CheckLook{Look: first.Looks, OpenedAt: first.OpenedAt}
			}},
			{"an opening with no check", func(_ *testing.T, _ *waitRig, first record.ProductionCheck) supervise.CheckLook {
				return supervise.CheckLook{Look: 1, OpenedAt: first.OpenedAt.Add(time.Hour)}
			}},
		} {
			t.Run(string(at)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig, first, second := twoMergeChecks(t, at, status)
				look := tc.look(t, rig, first)
				first, second = readNamedCheck(t, rig, first), readNamedCheck(t, rig, second)
				before := rig.issue(waitRoot)
				died := len(noticesOfKind(t, rig.pool, waitRoot, "worker-died"))
				failure := failedClaim(waitRoot, claim.RoleTester)
				c := supervise.Claim{Issue: waitRoot, Role: claim.RoleTester, State: supervise.StateFailed,
					Pending: &supervise.Delivery{CheckLook: look, Generation: first.Generation},
					Failure: "could not start the look", FailureCause: failure.Cause, Budgets: failure.Budgets}
				rig.fact(intake.ClaimFailedOf(c, failure.Limits))
				for _, check := range []record.ProductionCheck{first, second} {
					if got := readNamedCheck(t, rig, check); !reflect.DeepEqual(got, check) {
						t.Fatalf("a failure naming a look that no longer holds changed a check: %+v -> %+v", check, got)
					}
				}
				if got := rig.issue(waitRoot); got.Phase != before.Phase || got.Status != before.Status || got.Phase != at {
					t.Fatalf("a failure naming a look that no longer holds moved the issue: %s (%s), want %s (%s)", got.Phase, got.Status, before.Phase, before.Status)
				}
				want := died
				if at == phase.Verifying {
					want++
				}
				notices := noticesOfKind(t, rig.pool, waitRoot, "worker-died")
				if len(notices) != want {
					t.Fatalf("worker-died notices = %d after the failure, want %d", len(notices), want)
				}
				if want > died {
					if told := notices[len(notices)-1]; told.Role != claim.RoleTester || told.Phase != at || told.Failure == nil ||
						told.Failure.Cause != string(failure.Cause) {
						t.Fatalf("the worker-died = %+v, want the tester's at %s with its failure of cause %s", told, at, failure.Cause)
					}
				}
			})
		}
	}
}

// The read in verifying opens the check the close's production term counts beside a check of the
// issue's merge that the term does not count: one of generation 0, which an older binary opened,
// and one that names no merge commit (record.ProductionCheck.CountsFor). The opening and the term
// read one rule (checkStands), so the close never waits on an opening that nothing makes.
func TestTheReadInVerifyingOpensTheCheckTheTermCounts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation uint64
		merge      string
	}{
		{"beside a check of generation 0", 0, waitRootMerge},
		{"beside a check that names no merge commit", waitGeneration, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.seedCheck(waitRoot, tc.generation, tc.merge, record.CheckRecorded)
			rig.now = rig.now.Add(time.Hour)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			if check := rig.check(waitRoot); !check.Open() || check.Generation != waitGeneration || check.MergeSHA != waitRootMerge {
				t.Fatalf("the newest check after the read = %+v, want generation %d's open on %s, the check the term counts", check, waitGeneration, waitRootMerge)
			}
		})
	}
}

// An open check with no generation, one an older binary opened that no boot gave one, reads as of
// no earlier run (ofRunBefore), as a leave reads it (ranAgain): the opening of a later merge's
// check, which closes an earlier run's checks, leaves it open.
func TestAnOpenCheckWithNoGenerationIsOfNoEarlierRun(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Done, "done")
	rig.seedCheck(waitRoot, 0, waitRootMerge, "")
	unbound := rig.check(waitRoot)
	rig.now = rig.now.Add(time.Hour)
	issue := rig.issue(waitRoot)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.openCheck(ctx, tx, issue, record.Merge{Repo: waitRepo, Number: 44, SHA: waitLaterMerge}, false)
	})
	if got := readNamedCheck(t, rig, unbound); !got.Open() {
		t.Fatalf("the check with no generation after a later merge's check opened = %+v, want it open: it is of no earlier run", got)
	}
	if check := rig.check(waitRoot); !check.Open() || check.MergeSHA != waitLaterMerge {
		t.Fatalf("the newest check = %+v, want the later merge's open", check)
	}
}

// A report that names no opening, as an older fact would, reads the issue's newest check, as a
// bound and a claim failure that name none do (checkNamedOrNewest): one rule for the check a fact
// names.
func TestAReportThatNamesNoOpeningReadsTheNewestCheck(t *testing.T) {
	t.Parallel()
	rig, first, second := twoMergeChecks(t, phase.Done, "done")
	var result intake.Result
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = rig.engine.checkReported(ctx, tx, intake.CheckReport{Issue: waitRoot, Look: 1, Verdict: "pass", Summary: "seen"})
		return err
	})
	if result.Refusal != nil {
		t.Fatalf("the report that names no opening was refused: %+v", result.Refusal)
	}
	if got := readNamedCheck(t, rig, second); got.Open() || got.Outcome != record.CheckRecorded {
		t.Fatalf("the newest check after the report = %+v, want it recorded", got)
	}
	if got := readNamedCheck(t, rig, first); !got.Open() {
		t.Fatalf("the first check after the report = %+v, want it still open", got)
	}
}

// A report that names an opening at which the issue has no check is refused CHECK_NOT_OPEN, and
// the refusal names the current look of the issue's newest open check in the one sentence the
// route's refusal gives too (intake.AnotherCheckOpen).
func TestAReportOfNoCheckNamesTheOpenCheckInTheRoutesWords(t *testing.T) {
	t.Parallel()
	rig, _, second := twoMergeChecks(t, phase.Done, "done")
	var result intake.Result
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = rig.engine.checkReported(ctx, tx, intake.CheckReport{Issue: waitRoot, Look: 1, Verdict: "pass", Summary: "seen",
			OpenedAt: second.OpenedAt.Add(time.Minute)})
		return err
	})
	if result.Refusal == nil || result.Refusal.Code != "CHECK_NOT_OPEN" || !strings.Contains(result.Refusal.Message, intake.AnotherCheckOpen(second.Looks)) {
		t.Fatalf("the report of no check = %+v, want CHECK_NOT_OPEN naming %q", result.Refusal, intake.AnotherCheckOpen(second.Looks))
	}
}

// A merge of a linked pull request of a second repository, made after the task's own merge in the
// same run, opens its check beside the own merge's check, which stands as it was: each merge of a
// run keeps its own check, a linked one included. LEGION-208's own sjawhar/legion#42 merges at
// 09:00, the issue waits in verifying, and the read of its checks opens the check of #42 at
// merge-42. A person then links acme/deploy#6990, whose read finds it open, so it holds the close;
// a later read finds it merged at 10:00, the newest merge of the set, and the issue enters
// verifying again at that merge. The next read of its checks opens the check of #6990 at
// merge-6990, and the check of #42 stays open and unchanged.
//
// The fault it catches: an entry into verifying at a newer merge of the run that closes the check
// of the earlier merge as not run, or an opening that replaces it, under which the close no longer
// waits on the own merge's check and that check's look ends unreported.
func TestALinkedMergeOfASecondRepositoryOpensItsCheckBesideTheOwnMergesCheck(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	ten := nine.Add(time.Hour)
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	apply := applyFacts(t, pool, engine)
	own := ownMergedFact()
	own.MergedAt = nine
	mustSpend(t, "the merge of #42 at 09:00", apply("merged-42", own))
	closedDone(t, pool, root.Key, "the merge of #42")
	readTheChecks(t, pool, apply, root.Key)
	first := productionCheck(t, pool, root.Key)
	if first == nil || !first.Open() || first.Repo != "sjawhar/legion" || first.Number != 42 || first.MergeSHA != "merge-42" {
		t.Fatalf("premise: after the read of its checks the check of %s = %+v, want the open check of sjawhar/legion#42 at merge-42", root.Key, first)
	}

	clock.now = clock.now.Add(time.Minute)
	linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
	clock.now = clock.now.Add(time.Minute)
	mustSpend(t, "the read of "+linkedPR+", merged at 10:00", apply("read-6990-merged", mergedDeployRead(root.Key, ten, ten.Add(30*time.Minute))))
	closedDone(t, pool, root.Key, "the merge of "+linkedPR)
	wait, err := storedWaitOf(storedIssue(t, pool, root.Key))
	if err != nil {
		t.Fatal(err)
	}
	mustSpend(t, "the read of the checks after the merge of "+linkedPR, apply("close-read-after-6990", intake.CloseChecksRead{Issue: root.Key,
		Generation: root.Generation, ReadAt: wait.Entered.Add(time.Second), Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: root.Key}}}))

	var checks []record.ProductionCheck
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		checks, err = record.NewStore().ProductionChecksOfIssue(t.Context(), tx, root.Key)
		return err
	})
	if len(checks) != 2 {
		t.Fatalf("the checks of %s after the read at the merge of %s = %+v, want two: #42's and %s's", root.Key, linkedPR, checks, linkedPR)
	}
	if !reflect.DeepEqual(checks[0], *first) {
		t.Errorf("the check of #42 after the merge of %s = %+v, want it standing unchanged: %+v", linkedPR, checks[0], *first)
	}
	if second := checks[1]; !second.Open() || second.Repo != deployLink.Repo || second.Number != deployLink.Number || second.MergeSHA != "merge-6990" {
		t.Errorf("the second check of %s = %+v, want the open check of %s at merge-6990", root.Key, second, linkedPR)
	}
}
