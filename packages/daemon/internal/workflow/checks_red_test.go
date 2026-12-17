package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A CI settlement moves no issue, in any phase (dispatch://INFRA-714/spec R1): a failed check is
// information the worker holding the phase decides on - re-run, wait, or fix - and not the
// daemon's to read the semantics of. What the settlement says is told instead, as one message per
// role to the roles that decide: the worker holding the issue's phase, the implementer, whose code
// the checks ran on, and the architect that owns the issue, here the root's, since the issue is the
// tree's root. In merging the implementer is not told: the merge and what breaks it are the
// merger's, which asks the implementer when it needs it (cybermonklabs/legion#4979). Each message
// names every check the settlement reports and the conclusion it reports for it, in name order. A
// role named twice - the implementer holding the phase, the architect holding admitted or
// accepting - is told once, and a phase no worker holds names none. Nothing else happens: no phase
// moves, no architect hears checks-red, no worker is started, and no return is counted.
func TestASettlementMovesNothingAndTellsTheThreeRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from   phase.Phase
		status string
		// roles are the roles told, in the order tellChecks addresses them.
		roles []claim.Role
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

// The CI message a live role is told carries the list a settlement wake's task carries
// (checksListed): each check with its word and the App that posted its run, and the run id of a
// check that failed, so a role reads the head's CI, a required check's App among it, from the
// message rather than from GitHub. What is new is still the settlement's line (settledChecks), so
// a settlement that changes no word tells nobody again.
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
	// The same runs settled again, an App aside, change no word: nobody is told again.
	runs[2].AppID = 15368
	applyRefusingNothing(t, pool, engine, settledRunsAt("head", 2, runs, "unit"))
	if again := roleMessagesOf(t, pool, "LEGION-208"); len(again) != len(messages) {
		t.Fatalf("role messages after a settlement that changes no word = %+v, want none new", again[len(messages):])
	}
}

// A settlement on an issue of one task whose owner stopped it in testing tells the tester, the role
// of the step the stop ended, beside the architect and the implementer: a stopped task's step is no
// running step, so the roles told are read with the step its stop ended (record.WorkingRoles).
//
// The fault it catches is a settlement that reads the running steps alone (its control: the roles
// of issue.RunningAt(record.StandsAt(*issue)), which names no role of the stopped task).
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

// The settlement's message goes to the agent of the task's step that does its implementation work
// where the task stands (implementationAgent), whatever its role is called, as a merge forward's
// ask does. In `coder tester`, coder a role of the plan of the type implementation, a settlement in
// testing tells the architect, the tester and the coder, on the claim of the worker on the coder's
// step; the role implementer, which no step names and no agent works, is told nothing. The control
// is the same settlement on the default plan, which a seed at testing writes (recordtest.SeedAt),
// and which tells the implementer.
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

// The message is the whole of what the daemon knows of the head's CI, so a settlement that leaves
// it the same says nothing new and tells nobody again: the listener redelivers a settlement, and a
// re-run that ends as the run before it did settles the same head with the same conclusions. A
// settlement that changes a conclusion is told, so a check flapping red, green and red again tells
// each change - and moves nothing any of the three times, where the rule this replaced sent the
// work back on the first red and could not take it back.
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
		fact intake.Fact
		// settled is the line the roles are told, "" when the settlement says nothing new.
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

// A check run's name is CI's own text, so it can hold a NUL, which the store keeps as U+FFFD in
// the head run's step. The listener redelivers a settlement under a new event id, and a head run
// takes a redelivery of one of its steps that changes nothing as no step (classify's
// redundantSettlement), so that the redeliveries do not use up the run's bound of steps: the
// redelivery of a settlement whose check name holds a NUL is the same settlement as the step the
// store kept of it, and adds none.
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
	facts, engine := store.NewPool(pool), testEngine(config.DesignGateRootIssues, nil)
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

	// The head arrives before the push that moved it, which opens a head run the settlement is a
	// step of.
	for i, fact := range []intake.Fact{namedSync("head-c", "head-d", dev, lateApplied.Add(time.Minute)), settlement} {
		if result, err := intake.ApplyFact(context.Background(), facts, "github", "delivery-"+strconv.Itoa(i), fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("apply %T = %+v, %v; want it applied", fact, result.Refusal, err)
		}
	}
	settled := steps("the settlement")
	if last := settled[len(settled)-1]; last.Settlement == nil || len(last.Settlement.CheckRuns) != 1 || last.Settlement.CheckRuns[0].Name != "unit\uFFFDtests" {
		t.Fatalf("the head run's last step is %+v, want the settlement of %q, as the store keeps its name", last, "unit\uFFFDtests")
	}
	if result, err := intake.ApplyFact(context.Background(), facts, "github", "redelivery", settlement, engine, admissionStub{}); err != nil || result.Refusal != nil {
		t.Fatalf("apply the redelivered settlement = %+v, %v; want it applied", result.Refusal, err)
	}
	if redelivered := steps("the redelivery"); len(redelivered) != len(settled) {
		t.Fatalf("the redelivery left the head run %d steps, want the %d it had: %+v", len(redelivered), len(settled), redelivered)
	}
}

// A check GitHub produced no run for - an aggregate job whose needs: never ran, so it never
// started - reaches the three roles like any other conclusion, and moves nothing, because nothing
// classifies it (dispatch://INFRA-622). The settlement reports its runs and names that check as
// failed; the message names it beside the checks that ran, and the worker holding the phase
// decides what it means.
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

// Linger holds a member of a closed tree where it stood (record.TreeLingers): every role of the
// tree is suspended there, so a settlement that reaches a lingering tree's issue is recorded and
// nobody is told - a message to a role nobody holds reaches nobody, and the tree is done.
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

// A settlement of a commit the head's settlement is not - an earlier head the branch has left -
// stands for no head, so there is nothing to tell: the daemon knows nothing of the head's CI, and
// a message naming another commit's checks would be read as the head's.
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

// A push recorded after its head arrived completes the chain of the move that left the code head
// behind, and so does the head arriving over a push already known. Either way nothing moves and
// nobody is told again: the roles were told what the settlement said when it arrived, and it goes
// on standing for the code head it names. The rule this replaced sent the work back from whatever
// phase the move completed in.
func TestAPushThatCompletesItsMoveMovesNothingAndTellsNobody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// head is the pull request's recorded head before the fact, and fact the one that
		// completes the move.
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

// A reopen starts the pull request's CI settlement afresh (classify.Reopen): the settlement
// recorded before the close is of a head GitHub has run nothing on since, so the daemon knows
// nothing of the reopened head's CI until one arrives. The first settlement after the reopen is
// therefore told, even when it says what the settlement before the close said.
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

// The implementer pushes and completes without waiting for CI, so a check can settle on its head
// while the issue is still in implementing. The completion reads none of it: the issue goes on to
// testing whatever the settlement said, since a CI result moves nothing and the roles were told
// what it said when it arrived. The rule this replaced read the settlement here and sent the work
// straight back to implementing rather than through a tester round.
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
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyRefusingNothing(t, pool, engine, settledAt("head", 1, tc.failing...))
			if got := issuePhase(t, pool); got != phase.Implementing {
				t.Fatalf("after the settlement the issue is in %s, want implementing", got)
			}
			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
				Role: claim.RoleImplementer, Claim: "implement-claim", Commit: "head", Summary: "implemented",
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

// A read of GitHub's mergeability moves no issue, in any phase (dispatch://INFRA-4374 R1): a
// confirmed conflict that needs a merge is merged forward in the phase the issue stands in
// (mergeForward, which TestAConflictKeepsPhaseAndAsksTheImplementerToMergeForward reads), and
// GitHub's UNKNOWN, which it answers until it has computed mergeability, and MERGEABLE leave
// nothing to act on. Nothing goes back, so no worker is started, no status is written, and the
// implementer is counted no pass and no round. Each case reads the head twice, a minute apart, so
// a CONFLICTING answer is a confirmed conflict, and every case's base requires a check that is not
// green on the head, so that conflict needs the merge in every phase that acts on one.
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
			read := conflictingRead(&record.BaseRules{Required: []string{"ci"}})
			read.Mergeable, read.MergeState = tc.mergeable, tc.mergeState
			if tc.mergeable != record.MergeabilityConflicting {
				// A read carries the base's rules only when it finds the head conflicting
				// (intake.PullRequestMergeability.Rules).
				read.Rules = nil
			}
			applyRefusingNothing(t, pool, readsAfter(0), read)
			applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), read)
			if got, status := issuePhase(t, pool), recordedStatus(t, pool, "LEGION-208"); got != tc.at || status != tc.status {
				t.Fatalf("after the two reads the issue is in %s with status %q, want it still in %s with %q", got, status, tc.at, tc.status)
			}
			assertOutboxCount(t, pool, "supervise", 0)
			assertOutboxCount(t, pool, "dispatch_status", 0)
			if pass, rounds := implementerPass(t, pool), implementerRounds(t, pool); pass != 0 || rounds != 0 {
				t.Fatalf("pass = %d, rounds = %d; want neither counted: nothing went back", pass, rounds)
			}
		})
	}
}

// The handler decides on every CONFLICTING read of a head the record already holds conflicting,
// not only on the read that confirmed it: the confirmation may have come while the issue stood in
// a phase that needed no merge, and deciding only then would leave that conflict unacted on for
// good once a later phase needs one. So a read of such a head decides at once, with no first read
// to wait out. What stops the repeat from asking twice is the ask itself: the record keeps the
// merge forward it asked for that head (record.PullRequest.MergeForward), so the same read again
// asks nothing and tells nobody a second time.
func TestEveryConflictingReadDecidesAndTheAskItselfStopsTheRepeat(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", record.PullRequest{ConflictingHead: conflictHead})
	applyRefusingNothing(t, pool, readsAfter(0), conflictingRead(&record.BaseRules{}))
	if due := conflictConfirms(t, pool); len(due) != 0 {
		t.Fatalf("second reads due at %v, want none: the record already held the conflict", due)
	}
	askedOnce(t, pool, phase.Merging, "retro", record.ConflictMergeNext, "")

	applyRefusingNothing(t, pool, readsAfter(time.Minute), conflictingRead(&record.BaseRules{}))
	askedOnce(t, pool, phase.Merging, "retro", record.ConflictMergeNext, "")
}

// settledAt is a CI settlement of head reporting the two check runs build and unit, generation
// numbering it and its fence, with the checks named failing.
func settledAt(head string, generation int64, failing ...string) intake.Fact {
	return settledRunsAt(head, generation, []record.AttemptRun{{Name: "build", ID: generation}, {Name: "unit", ID: generation}}, failing...)
}

// settledRunsAt is a CI settlement of head reporting runs, generation numbering it among that
// head's own settlements, with the checks named failing. A check the settlement does not report
// at all is one it says nothing about: still running, or never seen there.
func settledRunsAt(head string, generation int64, runs []record.AttemptRun, failing ...string) intake.Fact {
	return intake.PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: head, CheckRuns: runs,
		Generation: generation, Snapshot: head + "-" + strconv.FormatInt(generation, 10),
		Failing: append([]string{}, failing...)}
}

// codeHeadRuns is the runs of a code head's own CI at attempt: the two checks of a push, and
// pr-title, which GitHub runs for the pull request rather than for the code.
func codeHeadRuns(attempt int64) []record.AttemptRun {
	return []record.AttemptRun{{Name: "build", ID: attempt}, {Name: "pr-title", ID: attempt}, {Name: "unit", ID: attempt}}
}

// syncedTo is GitHub's synchronize of the pull request to head.
func syncedTo(head string) intake.Fact {
	return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: head}
}

// pushedFromTo is the branch push that replaced from with to, by pusher.
func pushedFromTo(from, to, pusher string) intake.Fact {
	return intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: from, After: to, Pusher: pusher}
}

// toldBody stands for the whole message a role is sent for one settlement of pull request 42
// (workflow's tellChecks), by settled, the line of that settlement (settledChecks). It is no text
// of the message: assertRoleMessages holds a message to it by the data the message carries
// (saysTheSettlement), so a test of who is told reads none of the message's words.
func toldBody(settled string) string {
	return toldMarker + settled
}

// toldMarker begins what toldBody gives, which no message of the daemon begins with.
const toldMarker = "\x00the CI message of: "

// saysTheSettlement is why body, a CI message of pull request 42, does not carry what settled, a
// settlement's line, says, and "" where it does: the head; each check with the word the line names
// it by, and none left out; each commit status with its state, in order; the sentence that a
// skipped check ran nothing where the line says it; and the message's last sentence. The line is
// read as settledChecks writes it, and the message through its list's form (readListed).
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

// ciTold is what one settlement of pull request 42 tells each role, as the role message carries it
// beside its sentence (workflow's settlementMessage): the head the settlement stands for, and each
// check as name=word in name order, with no commit status. The zero value is a settlement that
// tells nobody.
type ciTold struct {
	head   string
	checks []string
}

// settledHead is a settlement of head that tells checks, each name=word, and no commit status.
func settledHead(head string, checks ...string) ciTold {
	return ciTold{head: head, checks: checks}
}

// to is the role message the settlement sends token, with its body left out, as assertToldRows
// compares a row.
func (c ciTold) to(token string) record.RoleMessage {
	return record.RoleMessage{Role: token, PullRequest: 42, Head: c.head, Checks: c.checks}
}

// assertToldRows holds the role messages the outbox has queued for issue, in order, to want: each
// row decoded whole as its role receives it and compared with its body left out, after a check
// that it has one.
func assertToldRows(t *testing.T, pool *pgxpool.Pool, issue string, want []record.RoleMessage) {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload from outbox where kind = 'role_message' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read the role messages: %v", err)
	}
	defer rows.Close()
	var got []record.RoleMessage
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a role message: %v", err)
		}
		var message record.RoleMessage
		if err := json.Unmarshal(payload, &message); err != nil {
			t.Fatalf("decode the role message %s: %v", payload, err)
		}
		if message.Body == "" {
			t.Fatalf("the role message %s has no body", payload)
		}
		message.Body = ""
		got = append(got, message)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the role messages: %v", err)
	}
	if !reflect.DeepEqual(got, want) && (len(got) != 0 || len(want) != 0) {
		t.Fatalf("the role messages %+v, want %+v", got, want)
	}
}

// roleToken is the Envoy role token of LEGION-208's role, the address a role message carries.
func roleToken(t *testing.T, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken("legion", "LEGION-208", role)
	if err != nil {
		t.Fatalf("role token of %s: %v", role, err)
	}
	return string(token)
}

// roleMessagesOf is every role message the outbox has queued for issue, in order.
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

// assertRoleMessages holds the role messages the outbox has queued for issue, in order, to want.
func assertRoleMessages(t *testing.T, pool *pgxpool.Pool, issue string, want []record.RoleMessage) {
	t.Helper()
	got := roleMessagesOf(t, pool, issue)
	if len(got) != len(want) {
		t.Fatalf("%d role messages %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i, message := range got {
		settled, isCI := strings.CutPrefix(want[i].Body, toldMarker)
		if !isCI && (message.Role != want[i].Role || message.Body != want[i].Body) {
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

// checksRedNotice is the architect's checks-red notice the outbox holds: its reason, and the phase
// it names, the phase the issue stays in while its head is merged forward (mergeForward).
func checksRedNotice(t *testing.T, pool *pgxpool.Pool) (reason string, stays phase.Phase) {
	t.Helper()
	var named string
	if err := pool.QueryRow(context.Background(), "select payload->>'reason', coalesce(payload->>'phase', '') from outbox where kind = 'notice' and payload->>'kind' = 'checks-red'").Scan(&reason, &named); err != nil {
		t.Fatalf("read the architect's checks-red notice: %v", err)
	}
	return reason, phase.Phase(named)
}

// phaseStartKeys is every key a phase worker's start payload carries
// (record.SuperviseRequest): the operation, the issue's tree, the role, its task, the issue
// generation, the phase the start serves and the phase entry that task is of. The list is
// asserted whole rather than key by key, so a start that grows a field nobody meant it to carry —
// a role to wait for before it acts, say — fails here.
const phaseStartKeys = "entry,generation,needsSlot,op,phase,role,task,tree"

// implementerStart is the task of the implementer's start the outbox holds, the one row a phase
// worker's start is (workflow.StartOrOwe); the task tells it from a start admission writes for a
// role it brings back beside a worker, which carries none. That row carries phaseStartKeys and
// nothing else; needsSlot is among them, because the delivery of a worker's task is the one part
// of a transition that waits, for the issue's admission slot.
func implementerStart(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var task, keys string
	if err := pool.QueryRow(context.Background(), `select payload->>'task',
		(select string_agg(key, ',' order by key) from jsonb_object_keys(payload) as key)
		from outbox where kind = 'supervise' and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> '' and payload->>'role' = 'implementer'`).Scan(&task, &keys); err != nil {
		t.Fatalf("read the implementer's start: %v", err)
	}
	if keys != phaseStartKeys {
		t.Fatalf("the implementer's start carries %s, want %s", keys, phaseStartKeys)
	}
	return task
}

// applyRefusingNothing applies each fact as its own event, and fails the test on a refusal.
func applyRefusingNothing(t *testing.T, pool *pgxpool.Pool, engine *Engine, facts ...intake.Fact) {
	t.Helper()
	apply := applyFacts(t, pool, engine)
	for _, fact := range facts {
		if result := apply(t.Name()+randomSuffix(t), fact); result.Refusal != nil {
			t.Fatalf("apply %T = %+v", fact, result.Refusal)
		}
	}
}

// startTask is the task role was last started with, "" when it was not started.
func startTask(t *testing.T, pool *pgxpool.Pool, role claim.Role) string {
	t.Helper()
	var task string
	if err := pool.QueryRow(context.Background(), `select coalesce(max(payload->>'task'), '') from outbox
		where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $1`, string(role)).Scan(&task); err != nil {
		t.Fatalf("read the %s's start: %v", role, err)
	}
	return task
}

// implementerPass is the implementer's count of the issue's moves back into an earlier phase.
func implementerPass(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return returnCountsOf(t, pool, "LEGION-208").Pass
}

// implementerRounds is the implementer's count of the review rounds, which review_round_cap
// bounds (recordRound).
func implementerRounds(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return returnCountsOf(t, pool, "LEGION-208").Rounds
}

// returnCountsOf is the counts of returns of key's one task at its generation, where the workflow
// keeps them (record.Store.ReturnCounts): on the task of its plan of one task, or on its
// implementer's phases row where its generation has no plan rows.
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

// seedReturnCounts writes counts as the counts of returns of key's one task at its generation,
// where returnCountsOf reads them and the workflow counts on from them
// (record.Store.PutReturnCounts): the counts of the moves back behind the issue before the test's
// own moves.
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

// countedTask is key's generation and the task whose counts of returns it keeps there: the one
// task of its plan, or defaultTask where its generation has no plan rows.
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

// recordedPR is issue's pull request as the store reads it back.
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

// A hold keeps the phase's work where it stood, so its worker still needs the CI result.
// In merging that worker is the merger, and the implementer is not a substitute for it. A parent
// held for its children stands at its retro (record.StandsAt), whether its hold is from merging or
// from retro, so the implementer, whose code the checks ran on, is told, and no merger.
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
		{"retro, for its children", record.Hold{From: phase.Retro, Reason: record.HoldForChildren}, []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{"merging, for its children", record.Hold{From: phase.Merging, Reason: record.HoldForChildren}, []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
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

// CI still tells the implementer whose run ended when testing began. A legal plan-key revision
// numbered that agent; resolving only active workers instead addresses the unsuffixed role.
// Negative control: insert `to.worker = ""` just before tellChecks appends each role recipient.
// addressRoles then uses OpenRuns/RoleWorker, and the recipient assertion ends in implementer,
// not implementer-2.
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
