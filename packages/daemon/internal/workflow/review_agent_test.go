package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

const (
	firstRead  = "1111111111111111111111111111111111111111"
	secondRead = "5555555555555555555555555555555555555555"
	thirdRead  = "3333333333333333333333333333333333333333"
)

// seedAgentLine gives the one task the names register_plan gives its agents.
func seedAgentLine(t *testing.T, pool *pgxpool.Pool, words ...string) {
	t.Helper()
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, len(words))
	for i, word := range words {
		role, key, _ := strings.Cut(word, ":")
		steps[i] = record.PlanStep{Issue: "LEGION-208", Generation: 1, Task: "a", Position: i + 1, Role: role, AgentKey: key, Type: roles[role].Type}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		v := record.PlanVersion{Issue: "LEGION-208", Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: stepClock}
		task := record.PlanTask{Issue: "LEGION-208", Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	})
}

func reviewPRAt(t *testing.T, pool *pgxpool.Pool, head string) {
	t.Helper()
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: head, Failing: []string{}})
}

// reviewsAs reports a deciding review with the entry read from the reviewer's run, not its row.
func reviewsAs(t *testing.T, pool *pgxpool.Pool, engine *Engine, id int64, state, head, session string) {
	t.Helper()
	reviewPRAt(t, pool, head)
	var entry int64
	for _, run := range roleEntryRuns(t, pool, "LEGION-208", claim.RoleReviewer) {
		entry = max(entry, run.Entry.Entry)
	}
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, State: state, CommitID: head, Author: testReviewApp,
		Body: reviewBodyOfEntry("the review", session, head, entry), SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute)}
	if result := applyFacts(t, pool, engine)(fmt.Sprintf("review-%d", id), review); result.Refusal != nil {
		t.Fatalf("review %d was refused: %+v", id, result.Refusal)
	}
}

func reviewRunAt(t *testing.T, pool *pgxpool.Pool, place int) record.Run {
	t.Helper()
	return roleEntryRuns(t, pool, "LEGION-208", claim.RoleReviewer)[rowStep{"a", place}]
}

func agentRReviewsAtStepFourAndReturns(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Run {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedAgentLine(t, pool, "implementer:a", "reviewer:r", "tester", "reviewer:r")
	seedClaimSession(t, pool, agentClaim(t, "LEGION-208", "reviewer"), "ses-r")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reviewPRAt(t, pool, firstRead)
	completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer"), "implement", 1, firstRead)
	reviewsAs(t, pool, engine, 1, "approved", firstRead, "ses-r")
	completesAs(t, pool, engine, claim.RoleTester, agentClaim(t, "LEGION-208", "tester"), "test", 1, firstRead)
	four := reviewRunAt(t, pool, 4)
	if !strings.HasSuffix(four.Entry.Task, reviewround.Sentences(firstRead, four.Entry.Entry)) {
		t.Fatalf("step 4's first task = %q, want its own step-2 review %s", four.Entry.Task, firstRead)
	}
	reviewsAs(t, pool, engine, 2, "changes_requested", secondRead, "ses-r")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer"), "implement", 2, secondRead)
	return reviewRunAt(t, pool, 2)
}

func TestAnEarlierReviewerStepsNextRoundIsNamedItsAgentsNewerCommitOfALaterStep(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), textEngine()
	two := agentRReviewsAtStepFourAndReturns(t, pool, engine)
	if !strings.HasSuffix(two.Entry.Task, reviewround.Sentences(secondRead, two.Entry.Entry)) {
		t.Fatalf("step 2's next task = %q, want own step-4 review %s", two.Entry.Task, secondRead)
	}
}

func TestALaterReviewerStepsNextRoundIsNamedItsAgentsNewerCommitOfAnEarlierStep(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), textEngine()
	agentRReviewsAtStepFourAndReturns(t, pool, engine)
	reviewsAs(t, pool, engine, 3, "approved", thirdRead, "ses-r")
	completesAs(t, pool, engine, claim.RoleTester, agentClaim(t, "LEGION-208", "tester"), "test", 2, thirdRead)
	four := reviewRunAt(t, pool, 4)
	if !strings.HasSuffix(four.Entry.Task, reviewround.Sentences(thirdRead, four.Entry.Entry)) {
		t.Fatalf("step 4's next task = %q, want own step-2 review %s", four.Entry.Task, thirdRead)
	}
}

// The control removes namingTheReviewBefore from enter, leaving Last reviewed commit: none
// alone on reviewer-2's first run. That must fail the first subtest, not the build.
func TestAReviewAgentIsToldTheReviewBeforeItWasAnotherAgents(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{false, true} {
		name := "another agent reviewed before this run"
		if same {
			name = "one agent at two review steps"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), textEngine()
			root := stepRoot(t, pool, phase.Admitted)
			reviewer, later := "reviewer", claim.Agent("reviewer-2")
			if same {
				reviewer, later = "reviewer:r", "reviewer"
			}
			seedAgentLine(t, pool, "implementer", reviewer, "implementer", reviewer)
			seedClaimSession(t, pool, agentClaim(t, "LEGION-208", "reviewer"), "ses-r")
			if !same {
				seedClaimSession(t, pool, agentClaim(t, "LEGION-208", later), "ses-r2")
			}
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			reviewPRAt(t, pool, firstRead)
			completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer"), "implement", 1, firstRead)
			reviewsAs(t, pool, engine, 1, "approved", firstRead, "ses-r")
			reviewPRAt(t, pool, secondRead)
			completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer-2"), "implement", 2, secondRead)
			four := reviewRunAt(t, pool, 4)
			baseline := ""
			if same {
				baseline = firstRead
			}
			if !strings.HasSuffix(four.Entry.Task, reviewround.Sentences(baseline, four.Entry.Entry)) {
				t.Fatalf("first task = %q, want baseline %q at the end", four.Entry.Task, baseline)
			}
			if same {
				if strings.Contains(four.Entry.Task, "The review before this run") {
					t.Fatalf("one agent's task attributes another agent: %q", four.Entry.Task)
				}
			} else {
				want := "The review before this run read commit " + firstRead + " and was agent reviewer's. reviewer-2 reads the whole change in this round."
				if !strings.Contains(four.Entry.Task, want) {
					t.Fatalf("reviewer-2's first task = %q, want %q", four.Entry.Task, want)
				}
			}
			session := "ses-r2"
			if same {
				session = "ses-r"
			}
			reviewsAs(t, pool, engine, 2, "changes_requested", secondRead, session)
			assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
			reviewPRAt(t, pool, thirdRead)
			completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer"), "implement", 3, thirdRead)
			two := reviewRunAt(t, pool, 2)
			twoBaseline := firstRead
			if same {
				twoBaseline = secondRead
			}
			if !strings.HasSuffix(two.Entry.Task, reviewround.Sentences(twoBaseline, two.Entry.Entry)) {
				t.Fatalf("step 2's task = %q, want own baseline %s", two.Entry.Task, twoBaseline)
			}
			reviewsAs(t, pool, engine, 3, "approved", thirdRead, "ses-r")
			completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer-2"), "implement", 4, thirdRead)
			four = reviewRunAt(t, pool, 4)
			baseline = secondRead
			if same {
				baseline = thirdRead
			}
			if !strings.HasSuffix(four.Entry.Task, reviewround.Sentences(baseline, four.Entry.Entry)) {
				t.Fatalf("next task = %q, want own baseline %s", four.Entry.Task, baseline)
			}
			if !same {
				want := "The review before this run read commit " + thirdRead + " and was agent reviewer's."
				if !strings.Contains(four.Entry.Task, want) || strings.Contains(four.Entry.Task, "reads the whole change") {
					t.Fatalf("next task = %q, want prior review %q and a read since its own %s", four.Entry.Task, want, secondRead)
				}
			} else if strings.Contains(four.Entry.Task, "The review before this run") {
				t.Fatalf("one agent's next task attributes another agent: %q", four.Entry.Task)
			}
		})
	}
}

// A role-wide reviewed-commit carry fails both reviewer-2's first round and reviewer's return.
func TestEachAgentOfTheReviewerIsNamedOnlyTheCommitItsOwnReviewsRead(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedAgentLine(t, pool, "implementer", "reviewer", "implementer", "reviewer")
	seedClaimSession(t, pool, agentClaim(t, "LEGION-208", "reviewer"), "ses-r")
	seedClaimSession(t, pool, agentClaim(t, "LEGION-208", "reviewer-2"), "ses-r2")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reviewPRAt(t, pool, firstRead)
	completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer"), "implement", 1, firstRead)
	reviewsAs(t, pool, engine, 1, "changes_requested", firstRead, "ses-r")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	reviewPRAt(t, pool, secondRead)
	completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer"), "implement", 2, secondRead)
	reviewsAs(t, pool, engine, 2, "approved", secondRead, "ses-r")
	reviewPRAt(t, pool, thirdRead)
	completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer-2"), "implement", 3, thirdRead)
	four := reviewRunAt(t, pool, 4)
	row := rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 4}]
	if four.Claim != agentClaim(t, "LEGION-208", "reviewer-2") || row.ReviewedHead != "" ||
		!strings.HasSuffix(four.Entry.Task, reviewround.Sentences("", four.Entry.Entry)) {
		t.Fatalf("step 4's first run = %+v, row = %+v; want reviewer-2 with no own reviewed commit", four, row)
	}
	reviewsAs(t, pool, engine, 3, "changes_requested", thirdRead, "ses-r2")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	completesAs(t, pool, engine, claim.RoleImplementer, agentClaim(t, "LEGION-208", "implementer"), "implement", 4, thirdRead)
	two := reviewRunAt(t, pool, 2)
	if !strings.HasSuffix(two.Entry.Task, reviewround.Sentences(secondRead, two.Entry.Entry)) {
		t.Fatalf("step 2's task = %q, want reviewer's own %s, not reviewer-2's %s", two.Entry.Task, secondRead, thirdRead)
	}
}
