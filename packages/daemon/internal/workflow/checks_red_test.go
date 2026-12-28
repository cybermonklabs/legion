package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestASettlementMovesNothingAndTellsTheThreeRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from   phase.Phase
		status string
		roles  []claim.Role
	}{
		{phase.Admitted, "in_progress", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{phase.Implementing, "in_progress", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{phase.Testing, "testing", []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer}},
		{phase.Reviewing, "needs_review", []claim.Role{claim.RoleArchitect, claim.RoleReviewer, claim.RoleImplementer}},
		{phase.Accepting, "needs_review", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{phase.Retro, "retro", []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{phase.Merging, "retro", []claim.Role{claim.RoleArchitect, claim.RoleMerger}},
	} {
		t.Run(string(tc.from), func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
				Phase: tc.from, Generation: 1, Status: tc.status, Rank: "U"}, tc.from)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			role := recordtest.LineRole(tc.from)
			if tc.from == phase.Admitted {
				role = claim.RoleArchitect
			}
			if role != "" && role != claim.RoleImplementer {
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: claim.Token(string(role) + "-claim")})
			}
			applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

			if got := issuePhase(t, pool); got != tc.from {
				t.Fatalf("after the settlement the issue is in %s, want it left in %s: a CI result moves nothing", got, tc.from)
			}
			if got := noticeKinds(t, pool, "LEGION-208"); len(got) != 0 {
				t.Fatalf("the architect was told %v, want nothing but the role message", got)
			}
			assertOutboxCount(t, pool, "supervise", 0)
			assertOutboxCount(t, pool, "dispatch_status", 0)
			if pass := implementerPass(t, pool); pass != 0 {
				t.Fatalf("pass = %d, want none counted: nothing went back", pass)
			}
			want := make([]record.RoleMessage, 0, len(tc.roles))
			for _, role := range tc.roles {
				want = append(want, record.RoleMessage{Role: roleToken(t, role), Body: toldBody("CI settled at head: \"build\" succeeded, \"unit\" failed")})
			}
			assertRoleMessages(t, pool, "LEGION-208", want)
		})
	}
}

func TestTheCIMessageListsEachChecksAppAndFailedRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "tester-claim"})
	engine := mergingEngine()
	runs := []record.AttemptRun{{Name: "build", ID: 1, AppID: 15368}, {Name: "ci-ok", ID: 3, AppID: 15368}, {Name: "unit", ID: 2}}
	applyRefusingNothing(t, pool, engine, settledRunsAt("head", 1, runs, "unit"))
	messages := roleMessagesOf(t, pool, "LEGION-208")
	if len(messages) != 3 {
		t.Fatalf("role messages = %+v, want one to each of the architect, the tester and the implementer", messages)
	}
	want := []listedCheck{{name: "unit", word: "failed", run: 2}, {name: "build", word: "succeeded", app: 15368}, {name: "ci-ok", word: "succeeded", app: 15368}}
	for _, message := range messages {
		if checks, left, _, _ := readListed(t, message.Body); !slices.Equal(checks, want) || left != 0 {
			t.Fatalf("the message to %s lists %+v, %d left out; want %+v", message.Role, checks, left, want)
		}
	}
	runs[2].AppID = 15368
	applyRefusingNothing(t, pool, engine, settledRunsAt("head", 2, runs, "unit"))
	if again := roleMessagesOf(t, pool, "LEGION-208"); len(again) != len(messages) {
		t.Fatalf("role messages after a settlement that changes no word = %+v, want none new", again[len(messages):])
	}
}

func TestASettlementTellsTheRoleOfTheStepAStopEnded(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	issue := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key, Project: "LEGION", Title: "root",
		Phase: phase.Held, Hold: &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}, Generation: 1, Status: "testing", Rank: "U"}
	seedIssue(t, pool, issue)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/" + key, HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: "tester-claim"})
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskStopped,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, StoppedReason: "stopped by its owner"}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing"},
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
	})
	seedAt(t, pool, issue, phase.Held)
	applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

	want := make([]record.RoleMessage, 0, 3)
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer} {
		want = append(want, record.RoleMessage{Role: roleToken(t, role), Body: toldBody("CI settled at head: \"build\" succeeded, \"unit\" failed")})
	}
	assertRoleMessages(t, pool, key, want)
}

func TestASettlementTellsTheAgentOfTheTasksImplementationStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		roles []claim.Role
	}{
		{name: "coder tester", steps: []string{"coder", "tester"}, roles: []claim.Role{claim.RoleArchitect, claim.RoleTester, "coder"}},
		{name: "control: the default steps", roles: []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
				Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}
			if len(tc.steps) > 0 {
				seedIssue(t, pool, root)
			} else {
				seedAt(t, pool, root, phase.Testing)
			}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "tester-claim"})
			if len(tc.steps) > 0 {
				seedStepsPlanDefining(t, pool, "LEGION-208", 1, map[string]plan.Type{"coder": plan.TypeImplementation}, tc.steps...)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
				})
			}
			applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

			want := make([]record.RoleMessage, 0, len(tc.roles))
			for _, role := range tc.roles {
				want = append(want, record.RoleMessage{Role: roleToken(t, role), Body: toldBody("CI settled at head: \"build\" succeeded, \"unit\" failed")})
			}
			assertRoleMessages(t, pool, "LEGION-208", want)
		})
	}
}

func TestASettlementTellsTheStandingRoleAndNotTheOneThatLeftItsPlace(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key, Project: "LEGION", Title: "root",
		Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42, Branch: "legion/" + key, HeadSHA: "head"})
	seedTasks(t, pool, key, 1, planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
		state: record.TaskRunning, place: stepPlace(2)})
	left := seedRunAt(t, pool, key, 1, stepPlace(2).StepPlace("a"), claim.Token(roleToken(t, claim.RoleReviewer)), record.RunEntry{Entry: 3}, stepClock, false)
	if left.Role != claim.RoleReviewer {
		t.Fatalf("the run at place 2 under version 1 is %+v, want the reviewer's", left)
	}
	seedStepsPlan(t, pool, key, 1, "implementer", "tester")
	standAsRows(t, pool, key)
	applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

	want := make([]record.RoleMessage, 0, 3)
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer} {
		want = append(want, record.RoleMessage{Role: roleToken(t, role), Body: toldBody("CI settled at head: \"build\" succeeded, \"unit\" failed")})
	}
	assertRoleMessages(t, pool, key, want)
}

func TestASettlementThatSaysNothingNewTellsNobodyAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim"})
	engine := mergingEngine()
	messages := []record.RoleMessage{}
	for i, step := range []struct {
		fact    intake.Fact
		settled string
	}{
		{settledAt("head", 1, "unit"), "CI settled at head: \"build\" succeeded, \"unit\" failed"},
		{settledAt("head", 2, "unit"), ""},
		{settledAt("head", 3), "CI settled at head: \"build\" succeeded, \"unit\" succeeded"},
		{settledAt("head", 4, "unit"), "CI settled at head: \"build\" succeeded, \"unit\" failed"},
	} {
		applyRefusingNothing(t, pool, engine, step.fact)
		if step.settled != "" {
			for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer} {
				messages = append(messages, record.RoleMessage{Role: roleToken(t, role), Body: toldBody(step.settled)})
			}
		}
		if got := issuePhase(t, pool); got != phase.Testing {
			t.Fatalf("after settlement %d the issue is in %s, want testing", i+1, got)
		}
		assertRoleMessages(t, pool, "LEGION-208", messages)
	}
}

func TestARedeliveredSettlementWhoseCheckNameHoldsNULAddsNoStepToTheHeadRun(t *testing.T) {
	t.Parallel()
	const dev = "legion-implementer[bot]"
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: "head-c", HeadUpdatedAt: lateApplied, CheckedHead: "head-c", Failing: []string{}, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim"})
	facts, engine := testpg.ForProject(pool), testEngine(config.DesignGateRootIssues, nil)
	settlement := settledRunsAt("head-d", 1, []record.AttemptRun{{Name: "unit\x00tests", ID: 7}}, "unit\x00tests")
	steps := func(after string) []record.RunStep {
		t.Helper()
		var pr *record.PullRequest
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			pr, err = record.NewStore().PullRequestOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
			return err
		})
		if pr == nil || pr.Run == nil {
			t.Fatalf("after %s the pull request holds no open head run: %+v", after, pr)
		}
		return pr.Run.Steps
	}

	for i, fact := range []intake.Fact{namedSync("head-c", "head-d", dev, lateApplied.Add(time.Minute)), settlement} {
		if result, err := intake.ApplyFact(context.Background(), testpg.ForProject(facts), "github", "delivery-"+strconv.Itoa(i), fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("apply %T = %+v, %v; want it applied", fact, result.Refusal, err)
		}
	}
	settled := steps("the settlement")
	if last := settled[len(settled)-1]; last.Settlement == nil || len(last.Settlement.CheckRuns) != 1 || last.Settlement.CheckRuns[0].Name != "unit\uFFFDtests" {
		t.Fatalf("the head run's last step is %+v, want the settlement of %q, as the store keeps its name", last, "unit\uFFFDtests")
	}
	if result, err := intake.ApplyFact(context.Background(), testpg.ForProject(facts), "github", "redelivery", settlement, engine, admissionStub{}); err != nil || result.Refusal != nil {
		t.Fatalf("apply the redelivered settlement = %+v, %v; want it applied", result.Refusal, err)
	}
	if redelivered := steps("the redelivery"); len(redelivered) != len(settled) {
		t.Fatalf("the redelivery left the head run %d steps, want the %d it had: %+v", len(redelivered), len(settled), redelivered)
	}
}

func TestACheckGitHubNeverRanIsToldLikeAnyOtherConclusion(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim"})
	applyRefusingNothing(t, pool, mergingEngine(), intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head",
		CheckRuns: []record.AttemptRun{{Name: "unit", ID: 1}}, Generation: 1, Snapshot: "never-ran",
		Failing: []string{"pr-checks-result"}})

	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("after the settlement the issue is in %s, want testing: nothing classifies a conclusion", got)
	}
	if got := noticeKinds(t, pool, "LEGION-208"); len(got) != 0 {
		t.Fatalf("the architect was told %v, want nothing but the role message", got)
	}
	assertOutboxCount(t, pool, "supervise", 0)
	want := []record.RoleMessage{}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer} {
		want = append(want, record.RoleMessage{Role: roleToken(t, role), Body: toldBody("CI settled at head: \"pr-checks-result\" failed, \"unit\" succeeded")})
	}
	assertRoleMessages(t, pool, "LEGION-208", want)
}

func TestASettlementOfALingeringTreeTellsNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	until := time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}, phase.Done)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Parent: &parent,
		Project: "LEGION", Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: "implement-claim"})
	applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

	assertRoleMessages(t, pool, "LEGION-209", nil)
	if checked := recordedPR(t, pool, "LEGION-209").CheckedHead; checked != "head" {
		t.Fatalf("the settlement stands for %q, want it recorded at head while the tree lingers", checked)
	}
}

func TestASettlementThatStandsForNoHeadTellsNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	applyRefusingNothing(t, pool, mergingEngine(), settledAt("another-commit", 1, "unit"))

	assertRoleMessages(t, pool, "LEGION-208", nil)
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("the issue is in %s, want testing", got)
	}
}

func TestAPushThatCompletesItsMoveMovesNothingAndTellsNobody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		head string
		fact intake.Fact
	}{
		{"the push arrives after its head", "head", pushedFromTo("code", "head", "legion-implementer[bot]")},
		{"the head arrives over a push already known", "code", syncedTo("head")},
	} {
		for _, from := range []phase.Phase{phase.Testing, phase.Merging} {
			t.Run(tc.name+", in "+string(from), func(t *testing.T) {
				pool := migratedPool(t)
				status := map[phase.Phase]string{phase.Testing: "testing", phase.Merging: "retro"}[from]
				seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
					Phase: from, Generation: 1, Status: status, Rank: "U"}, from)
				pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208", HeadSHA: tc.head, CheckedHead: "code",
					CheckRuns: []record.AttemptRun{{Name: "unit", ID: 1}}, Failing: []string{"unit"}}
				if tc.head == "code" {
					pr.Pushes = []record.ClassifiedPush{{SHA: "head", Before: "code"}}
				}
				seedPR(t, pool, pr)
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
				applyRefusingNothing(t, pool, mergingEngine(), tc.fact)

				if got := recordedPR(t, pool, "LEGION-208"); got.HeadSHA != "head" || got.CheckedHead != "code" {
					t.Fatalf("after the move the head is %q and its settlement is of %q, want head above the code head's settlement", got.HeadSHA, got.CheckedHead)
				}
				if got := issuePhase(t, pool); got != from {
					t.Fatalf("after the move the issue is in %s, want it left in %s", got, from)
				}
				assertRoleMessages(t, pool, "LEGION-208", nil)
				if got := noticeKinds(t, pool, "LEGION-208"); len(got) != 0 {
					t.Fatalf("the architect was told %v, want nothing", got)
				}
				assertOutboxCount(t, pool, "supervise", 0)
			})
		}
	}
}

func TestAReopenStartsTheCheckSettlementAfreshAndTellsItAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head", HeadUpdatedAt: time.Date(2026, 9, 24, 0, 0, 0, 0, time.UTC)})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim"})
	engine := mergingEngine()
	applyRefusingNothing(t, pool, engine, settledAt("head", 1, "unit"))
	applyRefusingNothing(t, pool, engine,
		intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head", UpdatedAt: time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC)},
		intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head",
			UpdatedAt: time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC), Reopened: true},
		settledAt("head", 2, "unit"))

	want := []record.RoleMessage{}
	for range 2 {
		for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer} {
			want = append(want, record.RoleMessage{Role: roleToken(t, role), Body: toldBody("CI settled at head: \"build\" succeeded, \"unit\" failed")})
		}
	}
	assertRoleMessages(t, pool, "LEGION-208", want)
}

func TestACompletionHandsOnASettledHeadWithoutReadingIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failing []string
	}{
		{"a check failed", []string{"unit"}},
		{"every check passed", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)})
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyRefusingNothing(t, pool, engine, settledAt("head", 1, tc.failing...))
			if got := issuePhase(t, pool); got != phase.Implementing {
				t.Fatalf("after the settlement the issue is in %s, want implementing", got)
			}
			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
				Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer), Commit: "head", Summary: "implemented",
				HandoffRecord: "implement-1", HandoffVersion: 1})

			if got := issuePhase(t, pool); got != phase.Testing {
				t.Fatalf("after the implementer's completion the issue is in %s, want testing", got)
			}
			if got := noticeKinds(t, pool, "LEGION-208"); containsNotice(got, "checks-red") {
				t.Fatalf("notices %v, want no checks-red", got)
			}
			if pass := implementerPass(t, pool); pass != 0 {
				t.Fatalf("pass = %d, want none: nothing went back", pass)
			}
		})
	}
}

func TestNoMergeabilityReadMovesTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		at         phase.Phase
		status     string
		mergeable  record.Mergeability
		mergeState record.MergeState
	}{
		{"conflicting in implementing", phase.Implementing, "in_progress", record.MergeabilityConflicting, record.MergeStateDirty},
		{"conflicting in testing", phase.Testing, "testing", record.MergeabilityConflicting, record.MergeStateDirty},
		{"conflicting in reviewing", phase.Reviewing, "needs_review", record.MergeabilityConflicting, record.MergeStateDirty},
		{"conflicting in accepting", phase.Accepting, "needs_review", record.MergeabilityConflicting, record.MergeStateDirty},
		{"conflicting in retro", phase.Retro, "retro", record.MergeabilityConflicting, record.MergeStateDirty},
		{"conflicting in merging", phase.Merging, "retro", record.MergeabilityConflicting, record.MergeStateDirty},
		{"unknown in merging: GitHub has not computed it yet", phase.Merging, "retro", record.MergeabilityUnknown, record.MergeStateUnknown},
		{"mergeable in merging", phase.Merging, "retro", record.MergeabilityMergeable, record.MergeStateClean},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := seedConflictIssue(t, tc.at, tc.status, settledGreen("lint"))
			read := conflictingRead()
			read.Mergeable, read.MergeState = tc.mergeable, tc.mergeState
			applyRefusingNothing(t, pool, readsAfter(0), read)
			applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), read)
			if got, status := issuePhase(t, pool), recordedStatus(t, pool, "LEGION-208"); got != tc.at || status != tc.status {
				t.Fatalf("after the two reads the issue is in %s with status %q, want it still in %s with %q", got, status, tc.at, tc.status)
			}
			assertOutboxCount(t, pool, "supervise", 0)
			assertOutboxCount(t, pool, "dispatch_status", 0)
			if pass := implementerPass(t, pool); pass != 0 {
				t.Fatalf("pass = %d, want none counted: nothing went back", pass)
			}
		})
	}
}

func TestAnAlreadyConfirmedConflictNeedsNoSecondRead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", record.PullRequest{ConflictingHead: conflictHead})
	applyRefusingNothing(t, pool, readsAfter(0), conflictingRead())
	if due := conflictConfirms(t, pool); len(due) != 0 {
		t.Fatalf("second reads due at %v, want none: the record already held the conflict", due)
	}
	applyRefusingNothing(t, pool, readsAfter(time.Minute), conflictingRead())
	if due := conflictConfirms(t, pool); len(due) != 0 {
		t.Fatalf("after another conflicting read, second reads due at %v, want none", due)
	}
	pr := recordedPR(t, pool, "LEGION-208")
	assertRoleMessages(t, pool, pr.Issue, []record.RoleMessage{{
		Role: treeRoleToken(t, pr.Issue, claim.RoleMerger), Body: record.ConflictNotice(&pr),
	}})
}

func settledAt(head string, generation int64, failing ...string) intake.Fact {
	return settledRunsAt(head, generation, []record.AttemptRun{{Name: "build", ID: generation}, {Name: "unit", ID: generation}}, failing...)
}

func settledRunsAt(head string, generation int64, runs []record.AttemptRun, failing ...string) intake.Fact {
	return intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, CheckRuns: runs,
		Generation: generation, Snapshot: head + "-" + strconv.FormatInt(generation, 10),
		Failing: append([]string{}, failing...)}
}

func syncedTo(head string) intake.Fact {
	return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: head}
}

func pushedFromTo(from, to, pusher string) intake.Fact {
	return intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: from, After: to, Pusher: pusher}
}

func toldBody(settled string) string {
	return toldMarker + settled
}

const toldMarker = "\x00the CI message of: "

func saysTheSettlement(t *testing.T, body, settled string) string {
	t.Helper()
	pairs := func(list string) (names, words []string, after string) {
		for {
			quoted, err := strconv.QuotedPrefix(list)
			if err != nil {
				return names, words, list
			}
			name, _ := strconv.Unquote(quoted)
			rest := strings.TrimPrefix(list[len(quoted):], " ")
			end := strings.IndexAny(rest, ",;")
			if end < 0 {
				end = len(rest)
			}
			names, words = append(names, name), append(words, rest[:end])
			list = strings.TrimPrefix(rest[end:], ", ")
			if !strings.HasPrefix(rest[end:], ", ") {
				return names, words, rest[end:]
			}
		}
	}
	rest := strings.TrimPrefix(settled, "CI settled at ")
	head := rest[:strings.IndexAny(rest+":", ": ")]
	rest = strings.TrimPrefix(strings.TrimPrefix(rest[len(head):], ": "), " reporting no check")
	names, words, rest := pairs(rest)
	wantChecks := make(map[string]string, len(names))
	for i, name := range names {
		wantChecks[name] = words[i]
	}
	var wantStatuses []listedStatus
	if list, found := strings.CutPrefix(rest, "; commit statuses: "); found {
		contexts, states, _ := pairs(list)
		for i, context := range contexts {
			wantStatuses = append(wantStatuses, listedStatus{context: context, state: states[i]})
		}
	}
	switch {
	case !strings.HasPrefix(body, "Pull request sjawhar/legion#42: "):
		return "it is not of pull request 42"
	case !strings.Contains(body, " "+head+listedChecksLead) && !strings.Contains(body, " "+head+listedNoChecks):
		return "it does not name the head " + head + " before its list"
	case strings.Contains(body, skippedRanNothing) != strings.Contains(settled, skippedRanNothing):
		return "it does not say what a skipped check is as the line does"
	case !strings.HasSuffix(body, ciMessageEnd):
		return "it does not end with the message's last sentence"
	}
	checks, checksLeft, statuses, statusesLeft := readListed(t, body)
	gotChecks := make(map[string]string, len(checks))
	for _, check := range checks {
		gotChecks[check.name] = check.word
	}
	if !maps.Equal(gotChecks, wantChecks) || checksLeft != 0 {
		return fmt.Sprintf("it lists the checks %v, %d left out, where the line names %v", gotChecks, checksLeft, wantChecks)
	}
	if !slices.Equal(statuses, wantStatuses) || statusesLeft != 0 {
		return fmt.Sprintf("it lists the statuses %v, %d left out, where the line names %v", statuses, statusesLeft, wantStatuses)
	}
	return ""
}

func roleToken(t *testing.T, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken("legion", "LEGION-208", role)
	if err != nil {
		t.Fatalf("role token of %s: %v", role, err)
	}
	return string(token)
}

func roleMessagesOf(t *testing.T, pool *pgxpool.Pool, issue string) []record.RoleMessage {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'role', payload->>'body' from outbox where kind = 'role_message' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read the role messages: %v", err)
	}
	defer rows.Close()
	var got []record.RoleMessage
	for rows.Next() {
		var message record.RoleMessage
		if err := rows.Scan(&message.Role, &message.Body); err != nil {
			t.Fatalf("scan a role message: %v", err)
		}
		got = append(got, message)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the role messages: %v", err)
	}
	return got
}

func assertRoleMessages(t *testing.T, pool *pgxpool.Pool, issue string, want []record.RoleMessage) {
	t.Helper()
	got := roleMessagesOf(t, pool, issue)
	if len(got) != len(want) {
		t.Fatalf("%d role messages %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i, message := range got {
		settled, isCI := strings.CutPrefix(want[i].Body, toldMarker)
		if !isCI && message != want[i] {
			t.Fatalf("role message %d is %+v, want %+v", i+1, message, want[i])
		}
		if isCI && message.Role != want[i].Role {
			t.Fatalf("role message %d goes to %s, want %s", i+1, message.Role, want[i].Role)
		}
		if isCI {
			if why := saysTheSettlement(t, message.Body, settled); why != "" {
				t.Fatalf("role message %d, %q, does not say %q: %s", i+1, message.Body, settled, why)
			}
		}
	}
}

func checksRedNotice(t *testing.T, pool *pgxpool.Pool) (reason string, stays phase.Phase) {
	t.Helper()
	var named string
	if err := pool.QueryRow(context.Background(), "select payload->>'reason', coalesce(payload->>'phase', '') from outbox where kind = 'notice' and payload->>'kind' = 'checks-red'").Scan(&reason, &named); err != nil {
		t.Fatalf("read the architect's checks-red notice: %v", err)
	}
	return reason, phase.Phase(named)
}

func applyRefusingNothing(t *testing.T, pool *pgxpool.Pool, engine *Engine, facts ...intake.Fact) {
	t.Helper()
	apply := applyFacts(t, pool, engine)
	for _, fact := range facts {
		if result := apply(t.Name()+randomSuffix(t), fact); result.Refusal != nil {
			t.Fatalf("apply %T = %+v", fact, result.Refusal)
		}
	}
}

func startTask(t *testing.T, pool *pgxpool.Pool, role claim.Role) string {
	t.Helper()
	var task string
	if err := pool.QueryRow(context.Background(), `select coalesce(max(payload->>'task'), '') from outbox
		where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $1`, string(role)).Scan(&task); err != nil {
		t.Fatalf("read the %s's start: %v", role, err)
	}
	return task
}

func implementerPass(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return returnCountsOf(t, pool, "LEGION-208").Pass
}

func returnCountsOf(t *testing.T, pool *pgxpool.Pool, key string) record.ReturnCounts {
	t.Helper()
	var counts record.ReturnCounts
	seedRecord(t, pool, func(tx pgx.Tx) error {
		generation, task, err := countedTask(t.Context(), tx, key)
		if err != nil {
			return err
		}
		counts, err = record.NewStore().ReturnCounts(t.Context(), tx, key, generation, task)
		return err
	})
	return counts
}

func seedReturnCounts(t *testing.T, pool *pgxpool.Pool, key string, counts record.ReturnCounts) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		generation, task, err := countedTask(t.Context(), tx, key)
		if err != nil {
			return err
		}
		return record.NewStore().PutReturnCounts(t.Context(), tx, key, generation, task, counts)
	})
}

func countedTask(ctx context.Context, tx pgx.Tx, key string) (uint64, string, error) {
	records := record.NewStore()
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return 0, "", fmt.Errorf("read %s for its counts of returns: %v", key, err)
	}
	stored, err := records.Plan(ctx, tx, key, issue.Generation)
	if err != nil || stored == nil {
		return issue.Generation, defaultTask, err
	}
	if len(stored.Tasks) != 1 {
		return 0, "", fmt.Errorf("%s's plan holds %d tasks, want one to count the returns of", key, len(stored.Tasks))
	}
	return issue.Generation, stored.Tasks[0].Task, nil
}

func recordedPR(t *testing.T, pool *pgxpool.Pool, issue string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		pr, err = record.NewStore().PullRequestOnBranch(t.Context(), tx, issue, claim.IssueBranch(issue))
		return err
	})
	if pr == nil {
		t.Fatalf("%s has no pull request recorded", issue)
	}
	return *pr
}

func TestASettlementOfAHeldIssueTellsTheWorkerOfItsHeldPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		hold  record.Hold
		roles []claim.Role
	}{
		{"testing", record.Hold{From: phase.Testing}, []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer}},
		{"reviewing", record.Hold{From: phase.Reviewing}, []claim.Role{claim.RoleArchitect, claim.RoleReviewer, claim.RoleImplementer}},
		{"merging", record.Hold{From: phase.Merging}, []claim.Role{claim.RoleArchitect, claim.RoleMerger}},
		{"merging, escalated", record.Hold{From: phase.Merging, Reason: record.HoldEscalated}, []claim.Role{claim.RoleArchitect, claim.RoleMerger}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Held, Hold: &tc.hold,
				Generation: 1, Status: PhaseStatus(tc.hold.From), Rank: "U"}, phase.Held)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
			applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

			want := make([]record.RoleMessage, 0, len(tc.roles))
			for _, role := range tc.roles {
				want = append(want, record.RoleMessage{Role: roleToken(t, role), Body: toldBody("CI settled at head: \"build\" succeeded, \"unit\" failed")})
			}
			assertRoleMessages(t, pool, "LEGION-208", want)
			if issue := storedIssue(t, pool, "LEGION-208"); issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != tc.hold {
				t.Fatalf("the settlement changed the held issue to %+v", issue)
			}
			assertOutboxCount(t, pool, "supervise", 0)
		})
	}
}

func TestASettlementTellsTheCompletedNumberedImplementerOfItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root, implemented, tester := numberedImplementerAtTesting(t, pool, engine)
	before := len(roleMessageTokens(t, pool))

	applyRefusingNothing(t, pool, engine, settledAt("head", 1, "unit"))

	got := roleMessageTokens(t, pool)[before:]
	want := []string{treeRoleToken(t, root.Key, claim.RoleArchitect), string(tester.Claim), string(implemented.Claim)}
	if !slices.Equal(got, want) {
		t.Fatalf("the settlement's recipients = %q, want %q: the completed numbered implementer beside the tester and architect", got, want)
	}
	if at := issueAt(t, pool, root.Key); at != phase.Testing {
		t.Fatalf("the settlement moved the task to %s, want testing unchanged", at)
	}
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, scope TaskScope) error {
		active, err := engine.taskWorkerOf(ctx, tx, scope, claim.RoleImplementer)
		if err == nil && active == implemented.Claim {
			t.Fatalf("active-worker lookup returned ended run %+v's claim %s", implemented.Ref, active)
		}
		return err
	})
}
