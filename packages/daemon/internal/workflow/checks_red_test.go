package workflow

import (
	"context"
	"encoding/json"
	"reflect"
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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A CI settlement moves no issue, in any phase (dispatch://INFRA-714/spec R1): a failed check is
// information the worker holding the phase decides on - re-run, wait, or fix - and not the
// daemon's to read the semantics of. What the settlement says is told instead, as one ci-settled
// message per role to the roles that decide: the worker holding the issue's phase, the
// implementer, whose code the checks ran on, and the architect that owns the issue, here the
// root's, since the issue is the tree's root. In merging the implementer is not told: the merge
// and what breaks it are the merger's, which asks the implementer when it needs it. Each message
// names each check that did not pass with its
// conclusion, counts the passed ones, and goes at the urgency the settlement's rule gives its
// reader in that phase. A role named twice - the implementer holding the phase, the architect
// holding admitted or accepting - is told once, and a phase no worker holds names none. Nothing
// else happens: no phase moves, no architect hears checks-red, no worker is started, and no return
// is counted.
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
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
				Phase: tc.from, Generation: 1, Status: tc.status, Rank: "U"})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
			if role := RoleFor(tc.from); role != "" && role != claim.RoleImplementer {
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
			assertRoleMessages(t, pool, "LEGION-208", settledTold(t, tc.roles, tc.from, "head", 1, failed("unit")))
		})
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
	seedIssue(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key, Project: "LEGION", Title: "root",
		Phase: phase.Held, Hold: &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}, Generation: 1, Status: "testing", Rank: "U"})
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
	applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

	roles := []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer}
	assertRoleMessages(t, pool, key, settledTold(t, roles, phase.Held, "head", 1, failed("unit")))
}

// A settlement on an issue at step whose running step is a role the deployment defines tells that
// role beside the implementer and the architect: phase.RoleFor names no worker at step, and the
// checker works the step the issue stands at, so its message is med (the row names the role,
// texts.Variant.Role), the implementer's, whose code the checks ran on, is low, and so is the
// architect's, since a worker holds the step: the architect's row names that worker.
//
// The fault it catches is a rule that reads the phase's worker as phase.RoleFor alone (its control:
// tellChecks naming no role in the variant), which gives the checker a low message, one that starts
// no turn of a role whose pod was released, and the architect a med one.
func TestASettlementAtAStepOfADeploymentRoleIsMedToThatRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: "checker-claim"})
	applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

	roles := []claim.Role{claim.RoleArchitect, "checker", claim.RoleImplementer}
	told := settledTold(t, roles, phase.Step, "head", 1, failed("unit"))
	for i, urgency := range []texts.Urgency{texts.Low, texts.Med, texts.Low} {
		told[i].Urgency = urgency
	}
	assertRoleMessages(t, pool, root.Key, told)
}

// The settlement's message goes to the agent of the task's step that does its implementation work
// where the task stands (implementationAgent), whatever its role is called, as a merge forward's
// ask does. In `coder tester`, coder a role of the plan of the type implementation, a settlement in
// testing tells the architect, the tester and the coder, on the claim of the worker on the coder's
// step; the role implementer, which no step names and no agent works, is told nothing. The control
// is the same settlement on the default steps of a run with no plan rows, which tells the
// implementer.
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
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
				Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "tester-claim"})
			if len(tc.steps) > 0 {
				seedStepsPlanDefining(t, pool, "LEGION-208", 1, map[string]plan.Type{"coder": plan.TypeImplementation}, tc.steps...)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().MoveTask(t.Context(), tx, "LEGION-208", 1, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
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
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim"})
	engine := mergingEngine()
	messages := []roleTold{}
	testers := []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer}
	for i, step := range []struct {
		fact intake.Fact
		// told is what the roles are told, nil when the settlement says nothing new.
		told []roleTold
	}{
		{settledAt("head", 1, "unit"), settledTold(t, testers, phase.Testing, "head", 1, failed("unit"))},
		{settledAt("head", 2, "unit"), nil},
		{settledAt("head", 3), settledTold(t, testers, phase.Testing, "head", 2)},
		{settledAt("head", 4, "unit"), settledTold(t, testers, phase.Testing, "head", 1, failed("unit"))},
	} {
		applyRefusingNothing(t, pool, engine, step.fact)
		messages = append(messages, step.told...)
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
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"})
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
			pr, err = record.NewStore().PullRequest(t.Context(), tx, "LEGION-208")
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
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"})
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
	assertRoleMessages(t, pool, "LEGION-208", settledTold(t, []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer},
		phase.Testing, "head", 1, failed("pr-checks-result")))
}

// Linger holds a member of a closed tree where it stood (record.TreeLingers): every role of the
// tree is suspended there, so a settlement that reaches a lingering tree's issue is recorded and
// nobody is told - a message to a role nobody holds reaches nobody, and the tree is done.
func TestASettlementOfALingeringTreeTellsNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	until := time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until})
	parent := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Parent: &parent,
		Project: "LEGION", Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"})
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
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"})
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
				seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
					Phase: from, Generation: 1, Status: status, Rank: "U"})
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
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"})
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

	once := settledTold(t, []claim.Role{claim.RoleArchitect, claim.RoleTester, claim.RoleImplementer}, phase.Testing, "head", 1, failed("unit"))
	assertRoleMessages(t, pool, "LEGION-208", append(once, once...))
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
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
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

// A pull request recorded before the daemon kept its base (record.PullRequest.Base) conflicts as
// any other does: a conflict is its head's, so a confirmed conflict in testing, where no merge is
// asked, tells the tester once in the conflict notice, and the issue stays in its phase. The
// notice names the head and the pull request, and no base: the record holds none, and no read
// named one, so it leaves conflicts_with out rather than naming an empty base. No merge forward
// is asked and the architect gets no checks-red notice.
func TestAConflictOnAPullRequestWithNoRecordedBaseIsToldWithoutABase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	standsIn(t, pool, phase.Testing, "testing")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: conflictHead, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", Entry: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "tester-claim", Entry: 1})
	read := conflictingRead(nil)
	read.Base = ""
	applyRefusingNothing(t, pool, readsAfter(0), read)
	applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), read)
	pr := recordedPR(t, pool, "LEGION-208")
	if pr.Base != "" {
		t.Fatalf("the pull request records the base %q; this test is of one that records none", pr.Base)
	}
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("after the confirmed conflict the issue is in %s, want testing", got)
	}

	if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
		t.Fatalf("merge-forward messages %+v, want none: a conflict in testing asks no merge", messages)
	}
	if red := capNotices(t, pool, "checks-red"); red != 0 {
		t.Fatalf("%d checks-red notices, want none: no merge was asked", red)
	}
	notice := conflictNoticeTold(t, "LEGION-208", claim.RoleTester, &pr)
	assertRoleMessages(t, pool, "LEGION-208", []roleTold{notice})
	told := notice.Record.(texts.ConflictNoticeRecord)
	published, err := json.Marshal(told)
	if err != nil {
		t.Fatal(err)
	}
	if told.ConflictsWith != "" || strings.Contains(string(published), "conflicts_with") || told.Head != conflictHead || told.PullRequest != "sjawhar/legion#42" {
		t.Fatalf("the conflict notice is %s, want head %s of sjawhar/legion#42 and no base", published, conflictHead)
	}
}

// A pull request recorded before the daemon kept its base conflicts as any other does in a phase
// that needs the merge: in merging, a confirmed conflict asks the merger for it, and the issue
// stays in its phase. The merger's ask and the architect's checks-red notice name the head and the
// pull request, and no base: the record holds none, and no read named one, so each leaves
// conflicts_with out rather than naming an empty base. The merge being asked, the conflict notice
// of the test above is not sent.
func TestAConflictOnAPullRequestWithNoRecordedBaseAsksTheMergeForwardInMerging(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	standsIn(t, pool, phase.Merging, "retro")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: conflictHead, Failing: []string{}})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim", Entry: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleMerger, Claim: "merger-claim", Entry: 1})
	read := conflictingRead(nil)
	read.Base = ""
	applyRefusingNothing(t, pool, readsAfter(0), read)
	applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), read)
	if base := recordedPR(t, pool, "LEGION-208").Base; base != "" {
		t.Fatalf("the pull request records the base %q; this test is of one that records none", base)
	}
	if got := issuePhase(t, pool); got != phase.Merging {
		t.Fatalf("after the confirmed conflict the issue is in %s, want merging", got)
	}

	messages := mergeForwardMessages(t, pool)
	if len(messages) != 1 || messages[0].Role != claim.RoleMerger || messages[0].Step != record.MergeForwardAsk {
		t.Fatalf("merge-forward messages %+v, want the merger's ask alone", messages)
	}
	ask, err := json.Marshal(messages[0].Record("LEGION-208", recordedPR(t, pool, "LEGION-208")))
	if err != nil {
		t.Fatal(err)
	}
	if messages[0].Base != "" || strings.Contains(string(ask), `"conflicts_with":`) || !strings.Contains(string(ask), `"head":"`+conflictHead+`"`) ||
		!strings.Contains(string(ask), `"pull_request":"sjawhar/legion#42"`) {
		t.Fatalf("the merger's ask is %s, want head %s of sjawhar/legion#42 and no base", ask, conflictHead)
	}

	red := checksRedNotice(t, pool)
	if red.Phase != phase.Merging || red.ConflictsWith != "" || red.Head != conflictHead || red.PullRequest != "sjawhar/legion#42" ||
		red.Why != string(record.ConflictMergeNext) || red.Asked != claim.RoleMerger {
		t.Fatalf("the checks-red notice is %+v, want head %s of sjawhar/legion#42 in merging for %s, the merger asked, and no base", red, conflictHead, record.ConflictMergeNext)
	}
	notice, err := json.Marshal(red)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(notice), "conflicts_with") {
		t.Fatalf("the checks-red notice is %s, want no base", notice)
	}
	for _, message := range roleMessageRows(t, pool, "LEGION-208") {
		if message.Kind == texts.ConflictNotice {
			t.Fatalf("role message %+v is a conflict notice, want none: the merge was asked", message)
		}
	}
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

// failed is check, failed, as a ci-settled message names a check that did not pass.
func failed(check string) texts.CheckConclusion {
	return texts.CheckConclusion{Check: check, Conclusion: string(record.RunFailed)}
}

// roleTold is one role message a test expects: the role topic it goes to, the urgency it goes
// at, and the record it carries.
type roleTold struct {
	Role    string
	Urgency texts.Urgency
	Record  any
}

// settledTold is the ci-settled message of a settlement of LEGION-208's pull request 42 at head,
// in phase at, to each of roles at the urgency the settlement's rule gives it there: passed checks
// passed and the checks of red did not (workflow's tellChecks).
func settledTold(t *testing.T, roles []claim.Role, at phase.Phase, head string, passed int, red ...texts.CheckConclusion) []roleTold {
	t.Helper()
	told := make([]roleTold, 0, len(roles))
	for _, role := range roles {
		told = append(told, roleTold{Role: roleToken(t, role), Urgency: texts.UrgencyOf(texts.CISettled, role, texts.Variant{Phase: at}),
			Record: texts.CISettledRecord{RoleHead: texts.RoleHead{Kind: texts.CISettled, Issue: "LEGION-208"}, PullRequest: "sjawhar/legion#42",
				Head: head, Phase: at, NotPassed: red, Passed: passed, ListPassed: "gh pr checks 42 --repo sjawhar/legion"}})
	}
	return told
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

// assertRoleMessages holds the role messages the outbox has queued for issue, in order, to want:
// each goes to its role topic at its urgency and carries its kind's record, field for field.
func assertRoleMessages(t *testing.T, pool *pgxpool.Pool, issue string, want []roleTold) {
	t.Helper()
	got := roleMessageRows(t, pool, issue)
	if len(got) != len(want) {
		t.Fatalf("%d role messages %+v, want %d %+v", len(got), got, len(want), want)
	}
	for i, message := range got {
		rec, err := message.Record()
		if err != nil {
			t.Fatalf("role message %d carries no record: %v", i+1, err)
		}
		told := roleTold{Role: message.Role, Urgency: message.Urgency, Record: reflect.ValueOf(rec).Elem().Interface()}
		if !reflect.DeepEqual(told, want[i]) {
			t.Fatalf("role message %d is %+v, want %+v", i+1, told, want[i])
		}
	}
}

// roleMessageRows is every role message the outbox has queued for issue, in order.
func roleMessageRows(t *testing.T, pool *pgxpool.Pool, issue string) []record.RoleMessage {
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
			t.Fatalf("decode a role message %s: %v", payload, err)
		}
		got = append(got, message)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the role messages: %v", err)
	}
	return got
}

// checksRedNotice is the architect's checks-red notice the outbox holds, decoded as the outbox
// holds it (record.Notice): its phase is the phase the issue stays in while its head is merged
// forward (mergeForward).
func checksRedNotice(t *testing.T, pool *pgxpool.Pool) record.Notice {
	t.Helper()
	var payload []byte
	if err := pool.QueryRow(context.Background(), "select payload from outbox where kind = 'notice' and payload->>'kind' = 'checks-red'").Scan(&payload); err != nil {
		t.Fatalf("read the architect's checks-red notice: %v", err)
	}
	var notice record.Notice
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the checks-red notice %s: %v", payload, err)
	}
	return notice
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
	var pass int
	if err := pool.QueryRow(context.Background(), "select pass from phases where issue = 'LEGION-208' and role = 'implementer'").Scan(&pass); err != nil {
		t.Fatalf("read the implementer's pass: %v", err)
	}
	return pass
}

// implementerRounds is the implementer's count of the review rounds, which review_round_cap
// bounds (recordRound).
func implementerRounds(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var rounds int
	if err := pool.QueryRow(context.Background(), "select rounds from phases where issue = 'LEGION-208' and role = 'implementer'").Scan(&rounds); err != nil {
		t.Fatalf("read the implementer's rounds: %v", err)
	}
	return rounds
}

// recordedPR is issue's pull request as the store reads it back.
func recordedPR(t *testing.T, pool *pgxpool.Pool, issue string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		pr, err = record.NewStore().PullRequest(t.Context(), tx, issue)
		return err
	})
	if pr == nil {
		t.Fatalf("%s has no pull request recorded", issue)
	}
	return *pr
}

// A hold keeps the phase's work where it stood, so its worker still needs the CI result.
// In merging that worker is the merger, not the implementer. A parent held for its children
// stands at retro (record.StandsAt), whether held from merging or retro, so only the implementer
// and architect are told. Each ci-settled record names held, where no worker works, and takes
// the urgency its rule gives its reader there.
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
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Held, Hold: &tc.hold,
				Generation: 1, Status: PhaseStatus(tc.hold.From), Rank: "U"})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
				Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
			applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

			assertRoleMessages(t, pool, "LEGION-208", settledTold(t, tc.roles, phase.Held, "head", 1, failed("unit")))
			if issue := storedIssue(t, pool, "LEGION-208"); issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != tc.hold {
				t.Fatalf("the settlement changed the held issue to %+v", issue)
			}
			assertOutboxCount(t, pool, "supervise", 0)
		})
	}
}
