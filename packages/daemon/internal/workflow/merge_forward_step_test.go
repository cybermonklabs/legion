package workflow

import (
	"fmt"
	"reflect"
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
)

func TestARestartOnAVersionThatTakesTheImplementationFromTheRoleAskedWithdrawsItsAsk(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, generation := root.Key, root.Generation
	give := func(version int, words []string, roles ...plan.PlanRole) {
		given := ownersPlan(t, key, generation, version, givenTask(t, "Build the widget.", words...))
		given.Plan.Roles = roles
		mustTake(t, fmt.Sprintf("version %d of the plan", version), apply(planID(key, generation, version), given))
	}
	give(1, []string{"coder", "prober", "implementer", "tester"},
		plan.PlanRole{Name: "coder", Type: plan.TypeImplementation, Prompt: "Write the change."},
		plan.PlanRole{Name: "prober", Type: plan.TypeTesting, Prompt: "Probe the change."})
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	pr := settledGreen("lint")
	pr.State, pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.HeadSHA, pr.Failing =
		record.PullRequestOpen, key, "sjawhar/legion", 42, claim.IssueBranch(key), "main", conflictHead, []string{}
	seedPR(t, pool, pr)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, generation, "a"), stepPlace(2), record.TaskRunning)
	})
	seedPhase(t, pool, record.PhaseRow{Issue: key, Role: "prober", Claim: claim.Token("prober-claim"), Entry: 1})
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	if asked := recordedPR(t, pool, key).MergeForward; asked == nil || asked.Role != "coder" || asked.Withdrawn {
		t.Fatalf("the conflict at the prober's step recorded %+v, want an ask of the coder", asked)
	}
	before := len(mergeForwardMessages(t, pool))

	mustTake(t, "the owner's stop of task a", apply("stop", ownersStop(t, root, "a")))
	give(2, []string{"builder", "coder", "implementer", "tester"},
		plan.PlanRole{Name: "builder", Type: plan.TypeImplementation, Prompt: "Write the change."},
		plan.PlanRole{Name: "coder", Type: plan.TypeTesting, Prompt: "Check the change."})

	if got, want := toldWho(mergeForwardMessages(t, pool)[before:]), []string{"coder withdrawn"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the restart at the builder's step queued %v, want %v", got, want)
	}
	if asked := recordedPR(t, pool, key).MergeForward; asked != nil {
		t.Fatalf("after the restart the record holds the ask %+v, want none at the builder's step", asked)
	}
	if left := queuedWithdrawalLeft(t, pool, key, "coder"); left != "" {
		t.Errorf("the coder's withdrawal at the builder's step ends undelivered (%s), want it delivered", left)
	}
	if left := queuedWithdrawalLeft(t, pool, key, "builder"); left == "" {
		t.Errorf("a withdrawal to the builder at its own implementation step is delivered, want it ended undelivered")
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, generation, "a"), stepPlace(2), record.TaskRunning)
	})
	if left := queuedWithdrawalLeft(t, pool, key, "coder"); left != "" {
		t.Errorf("the coder's withdrawal at its own step of the type testing ends undelivered (%s), want it delivered", left)
	}
}

func TestAMergeForwardAtAStepOfADeploymentRoleTellsThatRole(t *testing.T) {
	t.Parallel()
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		status string
		steps  []string
		worker claim.Role
	}{
		{name: "a step of a role the issue's plan defines", at: phase.Step, status: "in_progress", steps: []string{"implementer", "checker"}, worker: "checker"},
		{name: "control: a tester's step", at: phase.Testing, status: "testing", steps: []string{"implementer", "tester"}, worker: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := seedConflictIssueOn(t, tc.at, tc.status, settledGreen("lint"), func(pool *pgxpool.Pool) {
				seedStepsPlan(t, pool, "LEGION-208", 1, tc.steps...)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
				})
			})
			if tc.at == phase.Step {
				seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: tc.worker, Claim: claim.Token(string(tc.worker) + "-claim")})
				seedStandingEntry(t, pool, "LEGION-208", tc.worker, record.RunEntry{Entry: 1}, firstConflictRead.Add(-time.Hour))
			}

			confirmsConflict(t, pool, requiresCI)
			checks := []string{"ci"}
			if tc.at == phase.Testing {
				if got := toldWho(mergeForwardMessages(t, pool)); len(got) != 0 {
					t.Fatalf("the confirmed conflict in testing queued %v, want nothing", got)
				}
				legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictCheckNotGreen)
				checks = nil
			}
			askedOnce(t, pool, tc.at, tc.status, record.ConflictCheckNotGreen, tc.worker, checks...)

			asked := len(mergeForwardMessages(t, pool))
			landsMergeForward(t, pool)
			want := []string{string(tc.worker) + " landed"}
			if got := toldWho(mergeForwardMessages(t, pool)[asked:]); !reflect.DeepEqual(got, want) {
				t.Fatalf("the landing queued %v, want %v", got, want)
			}
			if got := issuePhase(t, pool); got != tc.at {
				t.Fatalf("after the merge landed the issue is in %s, want it still in %s", got, tc.at)
			}

			done := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: tc.worker, Claim: wakeTokenOf(t, "LEGION-208", tc.worker),
				Summary: "checked", Verdict: "pass", Commit: conflictHead}
			if tc.at == phase.Testing {
				done.HandoffRecord, done.HandoffVersion = "handoff-1", 1
			}
			result := complete(t, pool, readsAfter(4*time.Minute), "at the replaced head", done)
			if code := refusalCode(result); code != "HANDOFF_HEAD_MERGED_FORWARD" {
				t.Fatalf("the %s's completion at %s, the head the merge replaced, was answered %q (%+v), want HANDOFF_HEAD_MERGED_FORWARD",
					tc.worker, conflictHead, code, result.Refusal)
			}
			if says := "do the phase's work at head " + forwardHead; !strings.Contains(result.Refusal.Message, says) {
				t.Fatalf("the refusal reads %q, want it to say %q", result.Refusal.Message, says)
			}
			if got := issuePhase(t, pool); got != tc.at {
				t.Fatalf("after the refused completion the issue is in %s, want it still in %s", got, tc.at)
			}
		})
	}
}

func TestAMergeForwardIsAskedAtADeploymentStepOnlyAfterTheImplementer(t *testing.T) {
	t.Parallel()
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	for _, tc := range []struct {
		name  string
		at    int
		role  claim.Role
		asked bool
	}{
		{name: "the checker's place 1, before the implementer", at: 1, role: "checker"},
		{name: "the linter's place 3, after the implementer", at: 3, role: "linter", asked: true},
	} {
		seed := func(t *testing.T) *pgxpool.Pool {
			t.Helper()
			pool := seedConflictIssueOn(t, phase.Step, "in_progress", settledGreen("lint"), func(pool *pgxpool.Pool) {
				seedStepsPlan(t, pool, "LEGION-208", 1, "checker", "implementer", "linter")
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: tc.at}, record.TaskRunning)
				})
			})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: tc.role, Claim: claim.Token(string(tc.role) + "-claim")})
			seedStandingEntry(t, pool, "LEGION-208", tc.role, record.RunEntry{Entry: 1}, firstConflictRead.Add(-time.Hour))
			return pool
		}
		reads := []string{"sjawhar/legion#42"}

		t.Run(tc.name+", a confirmed conflict", func(t *testing.T) {
			pool := seed(t)
			confirmsConflict(t, pool, requiresCI)
			if got := issuePhase(t, pool); got != phase.Step {
				t.Fatalf("after the confirmed conflict the issue is in %s, want it still at step", got)
			}
			if !tc.asked {
				if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked != nil {
					t.Fatalf("the conflict at place %d asked a merge forward %+v, want none before the implementer", tc.at, asked)
				}
				if told := toldWho(mergeForwardMessages(t, pool)); len(told) != 0 {
					t.Fatalf("the conflict at place %d queued %v, want no merge-forward message", tc.at, told)
				}
				return
			}
			askedOnce(t, pool, phase.Step, "in_progress", record.ConflictCheckNotGreen, tc.role, "ci")
		})
		t.Run(tc.name+", a head push", func(t *testing.T) {
			pool := seed(t)
			asked := []string{}
			applyRefusingNothing(t, pool, readingEngine(&asked), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: headTwo, Before: conflictHead, Sender: "legion-implementer[bot]"})
			if !reflect.DeepEqual(asked, reads) {
				t.Fatalf("the head push at place %d asked reads of %v, want %v", tc.at, asked, reads)
			}
		})
		t.Run(tc.name+", a base push", func(t *testing.T) {
			pool := seed(t)
			asked := []string{}
			applyRefusingNothing(t, pool, readingEngine(&asked), basePushOntoMain)
			if !reflect.DeepEqual(asked, reads) {
				t.Fatalf("the base push at place %d asked reads of %v, want %v", tc.at, asked, reads)
			}
		})
	}
}

func coderThen(t *testing.T, pool *pgxpool.Pool, then string, place int) {
	t.Helper()
	seedStepsPlanDefining(t, pool, "LEGION-208", 1, map[string]plan.Type{"coder": plan.TypeImplementation}, "coder", then)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), stepPlace(place), record.TaskRunning)
	})
}

func toldOf(role claim.Role, step record.MergeForwardStep, at phase.Phase, why record.ConflictWhy) record.MergeForwardMessage {
	return record.MergeForwardMessage{Role: role, Step: step, Head: conflictHead, Base: "main", Phase: at, Repo: "sjawhar/legion", PullRequest: 42, Why: why}
}

func TestAMergeForwardAtTheImplementationStepAsksItsAgentAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		plan  bool
		asked claim.Role
	}{
		{name: "coder checker, at the coder's step", at: phase.Step, plan: true, asked: "coder"},
		{name: "control: the default steps, in implementing", at: phase.Implementing, asked: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ownPlan func(pool *pgxpool.Pool)
			if tc.plan {
				ownPlan = func(pool *pgxpool.Pool) { coderThen(t, pool, "checker", 1) }
			}
			pool := seedConflictIssueOn(t, tc.at, "in_progress", settledGreen("lint"), ownPlan)
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			asked := mergeForwardMessages(t, pool)
			if want := []record.MergeForwardMessage{withChecks(toldOf(tc.asked, record.MergeForwardAsk, tc.at, record.ConflictCheckNotGreen), "ci")}; !reflect.DeepEqual(asked, want) {
				t.Fatalf("merge-forward messages %+v, want %+v: the ask alone", asked, want)
			}
			if told := noticeCount(t, pool, "checks-red"); told != 0 {
				t.Errorf("%d checks-red notices, want none: the work the conflict needs is already where the task stands", told)
			}
			own := fmt.Sprintf("Your own assignment in %s stands, and so does its completion.", tc.at)
			if text := asked[0].MessageOf("LEGION-208", recordedPR(t, pool, "LEGION-208"), false); !strings.Contains(text, own) {
				t.Errorf("the ask reads %q, want it to say %q", text, own)
			}

			landsMergeForward(t, pool)
			if landed := mergeForwardMessages(t, pool)[len(asked):]; len(landed) != 0 {
				t.Errorf("the landing queued %+v, want nothing: the agent that pushed the merge is told nothing of it", landed)
			}
		})
	}
}

func TestAnAskAtTheImplementationStepIsAskedAgainOnceTheTaskMovesOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		first string
		asked claim.Role
		done  func(t *testing.T) intake.HandoffComplete
	}{
		{name: "coder checker, the coder's pass", at: phase.Step, first: "coder", asked: "coder",
			done: func(t *testing.T) intake.HandoffComplete {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: "coder", Claim: claim.Token(treeRoleToken(t, "LEGION-208", "coder")),
					Summary: "implemented", Verdict: "pass", Commit: conflictHead}
			}},
		{name: "control: implementer checker, the implementer's completion", at: phase.Implementing, first: "implementer", asked: claim.RoleImplementer,
			done: func(t *testing.T) intake.HandoffComplete {
				return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer),
					Summary: "implemented", Commit: conflictHead, HandoffRecord: "implement-1", HandoffVersion: 1}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defined := map[string]plan.Type{}
			if tc.first == "coder" {
				defined["coder"] = plan.TypeImplementation
			}
			pool := seedConflictIssueOn(t, tc.at, "in_progress", settledGreen("lint"), func(pool *pgxpool.Pool) {
				seedStepsPlanDefining(t, pool, "LEGION-208", 1, defined, tc.first, "checker")
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), stepPlace(1), record.TaskRunning)
				})
			})
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), tc.done(t))
			if got := issuePhase(t, pool); got != phase.Step {
				t.Fatalf("after the completion at %s the issue is in %s, want step", tc.at, got)
			}
			want := []record.MergeForwardMessage{withChecks(toldOf(tc.asked, record.MergeForwardAsk, tc.at, record.ConflictCheckNotGreen), "ci"),
				toldOf(tc.asked, record.MergeForwardAsk, phase.Step, record.ConflictRulesUnread),
				toldOf("checker", record.MergeForwardHold, phase.Step, record.ConflictRulesUnread)}
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
				t.Errorf("merge-forward messages %+v, want %+v: the checker's step asks again what the implementation step asked", got, want)
			}
			if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Own || asked.Phase != phase.Step || asked.Why != record.ConflictRulesUnread {
				t.Errorf("the record's merge forward = %+v, want the one asked at the checker's step", asked)
			}
			if told := noticeCount(t, pool, "checks-red"); told != 1 {
				t.Fatalf("%d checks-red notices, want one", told)
			}
			if _, stays := checksRedNotice(t, pool); stays != phase.Step {
				t.Errorf("the checks-red notice names %s, want step, the phase the issue stays in", stays)
			}
		})
	}
}

func TestAMoveIntoTheImplementationStepDropsTheMergeForward(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		plan bool
		back phase.Phase
	}{
		{name: "coder tester, the tester's fail", plan: true, back: phase.Step},
		{name: "control: the default steps, the tester's fail", back: phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ownPlan func(pool *pgxpool.Pool)
			if tc.plan {
				ownPlan = func(pool *pgxpool.Pool) { coderThen(t, pool, "tester", 2) }
			}
			pool := seedConflictIssueOn(t, phase.Testing, "testing", settledGreen("lint"), ownPlan)
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			if tc.plan {
				asksWhereItStands(t, pool, record.ConflictCheckNotGreen)
			} else {
				legacyRoundAsk(t, pool, conflictConfirmWait, record.ConflictCheckNotGreen)
			}
			if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Phase != phase.Testing {
				t.Fatalf("the record's merge forward = %+v, want the one asked in testing", asked)
			}
			applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
				Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested", Verdict: "fail", Commit: conflictHead,
				HandoffRecord: "test-1", HandoffVersion: 1})
			if got := issuePhase(t, pool); got != tc.back {
				t.Fatalf("after the tester's fail the issue is in %s, want %s", got, tc.back)
			}
			if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked != nil {
				t.Fatalf("the record's merge forward = %+v, want none: the move into the implementation step drops it", asked)
			}
		})
	}
}
