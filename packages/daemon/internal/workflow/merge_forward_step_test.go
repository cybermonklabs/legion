package workflow

// A merge forward is asked at step as at the phases of Legion's own workers that read the head: an
// issue whose task runs a step of a role the deployment defines after the implementer, with its
// head confirmed in conflict with its base, keeps its step, the implementer is asked to merge the
// base forward, and the role of that step is told to hold (classify.MergeForwardStands,
// mergeForwardWorker, record.MergeForwardReaches); the landing of the merge tells that role it
// landed. Its completion at the head the merge replaced is then refused
// HANDOFF_HEAD_MERGED_FORWARD, naming the head the merge left, as a tester's is
// (mergedForwardRefusal), so no step passes on code the issue no longer stands on. The control is
// the same task's tester step, whose tester, under an ask an earlier release made in testing (a
// conflict no longer interrupts a tester's round), is told and refused the same way.
//
// The step of the type implementation is its agent's own wherever it runs, as implementing is the
// implementer's: in `coder checker`, coder a role the plan defines of that type, the coder's step
// runs as step, and a merge forward asked there is told, covered and dropped as one asked in
// implementing is (TestAMergeForwardAtTheImplementationStepAsksItsAgentAlone and the two tests
// after it).

import (
	"context"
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

// An ask of the agent of a task's implementation step belongs to that agent while the plan in force
// gives its role a step of the type implementation. Version 1 of the owner's plan is
// `coder prober implementer`, coder of the type implementation, and a confirmed conflict at the
// prober's step asks the coder, the agent of the implementation step before it. The owner stops
// the task and gives version 2, `builder coder implementer`, which gives the coder the type testing
// and builder the type implementation; the version restarts the stopped task at the builder's
// step (startAtFirstStep), whose entry withdraws the coder's ask (withdrawStaleAsk) and then drops
// the record's ask, since at the builder's own step the merge is the builder's work. The coder is
// told that the merge is no longer its work, and the withdrawal is delivered (MergeForwardAt
// gives no reason to end it) though the record holds no ask by then: the coder, which is not the
// agent of the step the issue stands at, stops merging in the workspace the builder works. It is
// delivered still once the task moves on to the coder's own step, of the type testing, which is no
// implementation step (withdrawalLeft); a withdrawal to the builder at its own step ends, since the
// merge is its own work there. Without the withdrawal the coder is told nothing; with it, but
// delivered only while the record holds an ask, the row ends undelivered, and so it does at the
// coder's step under a rule that ends a withdrawal to the role of the step the issue stands at.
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
	give(1, []string{"coder", "prober", "implementer"},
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
	give(2, []string{"builder", "coder", "implementer"},
		plan.PlanRole{Name: "builder", Type: plan.TypeImplementation, Prompt: "Write the change."},
		plan.PlanRole{Name: "coder", Type: plan.TypeTesting, Prompt: "Check the change."})

	if got, want := toldWho(mergeForwardMessages(t, pool)[before:]), []string{"coder withdrawn"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the restart at the builder's step queued %v, want %v", got, want)
	}
	if asked := recordedPR(t, pool, key).MergeForward; asked != nil {
		t.Fatalf("after the restart the record holds the ask %+v, want none at the builder's step", asked)
	}
	if left := queuedWithdrawalLeft(t, pool, engine.cfg.Deployment, key, "coder"); left != "" {
		t.Errorf("the coder's withdrawal at the builder's step ends undelivered (%s), want it delivered", left)
	}
	if left := queuedWithdrawalLeft(t, pool, engine.cfg.Deployment, key, "builder"); left == "" {
		t.Errorf("a withdrawal to the builder at its own implementation step is delivered, want it ended undelivered")
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, generation, "a"), stepPlace(2), record.TaskRunning)
	})
	if left := queuedWithdrawalLeft(t, pool, engine.cfg.Deployment, key, "coder"); left != "" {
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
		{name: "a step of a role the deployment defines", at: phase.Step, status: "in_progress", steps: []string{"implementer", "checker"}, worker: "checker"},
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
			// The read's ask names the required check with no pass on the head; the ask an earlier
			// release made names none.
			checks := []string{"ci"}
			if tc.at == phase.Testing {
				// No conflict interrupts a tester's round (classify.ConflictDefersForRound), so the
				// control stands on an ask an earlier release made in testing.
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

			complete := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: tc.worker, Claim: claim.Token(string(tc.worker) + "-claim"),
				Summary: "checked", Verdict: "pass", Commit: conflictHead}
			if tc.at == phase.Testing {
				complete.HandoffRecord, complete.HandoffVersion = "handoff-1", 1
			}
			result := applyFacts(t, pool, readsAfter(4*time.Minute))("at the replaced head", complete)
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

// A merge forward is asked at a step of a role the deployment defines only where that step stands
// after the implementer on its task's line, as at a planner's step: before the implementer the
// branch holds no implementation to merge the base into. The task `checker implementer linter`
// runs two steps at step, the checker's before the implementer and the linter's after it, so its
// line reads step at place 1 and at place 3, and only the place the task stands at tells them
// apart (classify.MergeForwardStands, which the workflow hands that place). At the checker's place
// 1 a confirmed conflict asks nothing and tells nobody; at the linter's place 3 the conflict asks
// the implementer and tells the linter to hold, the role of the running step (mergeForwardWorker).
// A push to the head or to the base asks the read of GitHub's merge state at either place, as it
// does for every issue in the workflow (mergeStateOwed). A rule that reads where the issue stands
// from its phase finds a step after the implementer on that line at either place, and fails place
// 1; a worker read that names only Legion's own workers tells the linter nothing, and fails place 3.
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
		// Every push of an issue in the workflow asks the read of its pull request (mergeStateOwed),
		// named by its repository and number, at either place.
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

// A merge forward tells nothing to the role of a step the deployment no longer defines: with the
// checker dropped from the settings, the issue at the checker's step has the implementer asked to
// merge the base forward and the checker sent no hold, and the merge's landing sends the checker
// no landed message, since that role's task is stopped until the role is defined again and a
// message held for its released claim would bring the claim back (mergeForwardWorker). The
// control is the same issue under a deployment that defines the checker, which is told both.
func TestAMergeForwardTellsNoRoleTheDeploymentLost(t *testing.T) {
	t.Parallel()
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	for _, tc := range []struct {
		name          string
		lost          bool
		asked, landed []string
	}{
		{name: "the checker lost", lost: true, asked: []string{"implementer ask"}, landed: []string{}},
		{name: "control: the checker defined", asked: []string{"implementer ask", "checker hold"}, landed: []string{"checker landed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := func(after time.Duration) *Engine {
				e := readsAfter(after)
				if tc.lost {
					e.cfg.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
				}
				return e
			}
			pool := seedConflictIssueOn(t, phase.Step, "in_progress", settledGreen("lint"), func(pool *pgxpool.Pool) {
				seedStepsPlan(t, pool, "LEGION-208", 1, "implementer", "checker")
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
				})
			})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: "checker", Claim: claim.Token("checker-claim")})
			seedStandingEntry(t, pool, "LEGION-208", "checker", record.RunEntry{Entry: 1}, firstConflictRead.Add(-time.Hour))

			applyRefusingNothing(t, pool, engine(0), conflictingRead(requiresCI))
			applyRefusingNothing(t, pool, engine(conflictConfirmWait), conflictingRead(requiresCI))
			if got := toldWho(mergeForwardMessages(t, pool)); !reflect.DeepEqual(got, tc.asked) {
				t.Fatalf("the merge forward queued %v, want %v", got, tc.asked)
			}
			asked := len(mergeForwardMessages(t, pool))
			applyRefusingNothing(t, pool, engine(3*time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead, Sender: "legion-implementer[bot]"})
			if got := toldWho(mergeForwardMessages(t, pool)[asked:]); !reflect.DeepEqual(got, tc.landed) {
				t.Fatalf("the landing queued %v, want %v", got, tc.landed)
			}
		})
	}
}

// The agent's name stays fixed when a keyed step changes its launch role.
type mergeForwardLaunchCase struct {
	name    string
	steps   []string
	agent   claim.Agent
	role    claim.Role
	dropped bool
	planned bool
	sends   bool
}

var mergeForwardLaunchCases = []mergeForwardLaunchCase{
	{name: "checker removed after the agent became implementer", steps: []string{"checker:a", "implementer:a"},
		agent: "checker", role: claim.RoleImplementer, dropped: true, sends: true},
	{name: "control: the origin checker role still defined", steps: []string{"checker:a", "implementer:a"},
		agent: "checker", role: claim.RoleImplementer, sends: true},
	{name: "the current checker role removed", steps: []string{"implementer:a", "checker:a"},
		agent: "implementer", role: "checker", dropped: true},
	{name: "control: the current checker role still defined", steps: []string{"implementer:a", "checker:a"},
		agent: "implementer", role: "checker", sends: true},
	{name: "the current checker role defined by the plan, not the deployment", steps: []string{"implementer:a", "checker:a"},
		agent: "implementer", role: "checker", dropped: true, planned: true, sends: true},
}

// Both runs name one claim, so the stored role and not a token suffix must decide the guard.
func seedMergeForwardLaunch(t *testing.T, pool *pgxpool.Pool, tc mergeForwardLaunchCase) (*Engine, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, plan.RunsAs(string(tc.role)))
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, tc.steps...)
	if tc.planned {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutPlanRoles(t.Context(), tx, root.Key, root.Generation, 2, []record.PlanRole{{
				Issue: root.Key, Generation: root.Generation, Role: "checker", PlanVersion: 2,
				Type: plan.TypeTesting, Prompt: "Check the widget.",
			}})
		})
	}
	token := agentClaim(t, root.Key, tc.agent)
	for i := range 2 {
		seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: i + 1}, token,
			record.RunEntry{Entry: 1, Task: "Do this step."}, stepClock.Add(time.Duration(i)*time.Second), i == 1)
	}
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: tc.role, Claim: token, StepTask: "a", StepPlace: 2})
	seedClaimSessionAs(t, pool, token, tc.role, "ses-key-a")
	asked := ownTaskAsk(phase.Testing)
	asked.Head = conflictHead
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), Base: "main", HeadSHA: conflictHead, ConflictingHead: conflictHead,
		Failing: []string{}, MergeForward: &asked})
	engine := deploymentEngine()
	if tc.dropped {
		engine.cfg.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
	}
	return engine, token
}

func wantMergeForwardLaunchAsk(t *testing.T, pool *pgxpool.Pool, tc mergeForwardLaunchCase, token claim.Token) {
	t.Helper()
	got := mergeForwardMessages(t, pool)
	if !tc.sends {
		if len(got) != 0 {
			t.Fatalf("the removed current role was sent %+v, want nothing", got)
		}
		return
	}
	want := sentAgain(implementerAsked(plan.RunsAs(string(tc.role)), record.ConflictCheckNotGreen), 1)
	if tc.agent != claim.Agent(claim.RoleImplementer) {
		want.Claim = token
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("the launch was sent %+v, want only %+v: the stored claim gets its own merge and no hold", got, want)
	}
}

func TestAReadyReasksTheStoredClaimByItsCurrentLaunchRole(t *testing.T) {
	t.Parallel()
	for _, tc := range mergeForwardLaunchCases {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, token := seedMergeForwardLaunch(t, pool, tc)
			ready := intake.ClaimReady{Issue: "LEGION-208", Role: tc.role, Claim: token, Launch: 1}
			apply := applyFacts(t, pool, engine)
			mustTake(t, "the launch's ready", apply("ready", ready))
			mustTake(t, "the same launch's later ready", apply("ready-again", ready))
			wantMergeForwardLaunchAsk(t, pool, tc, token)
		})
	}
}

func TestAnAskEndReasksTheStoredClaimByItsCurrentLaunchRole(t *testing.T) {
	t.Parallel()
	for _, tc := range mergeForwardLaunchCases {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, token := seedMergeForwardLaunch(t, pool, tc)
			ask := implementerAsked(phase.Testing, record.ConflictCheckNotGreen)
			for attempt := range 2 {
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					if err := intake.SerializeFacts(ctx, tx); err != nil {
						return err
					}
					again, err := MergeForwardAskEnded(ctx, engine.store, tx, engine.Deployment(), "LEGION-208", ask, token,
						tc.role, false, 0, 1, engine.now())
					if err == nil && again != (tc.sends && attempt == 0) {
						t.Errorf("ask end %d re-asked %t, want %t", attempt, again, tc.sends && attempt == 0)
					}
					return err
				})
			}
			wantMergeForwardLaunchAsk(t, pool, tc, token)
		})
	}
	t.Run("a delivered row records its launch before skipping a removed current role", func(t *testing.T) {
		tc := mergeForwardLaunchCase{steps: []string{"implementer:a", "checker:a"}, agent: "implementer", role: "checker", dropped: true}
		pool := migratedPool(t)
		engine, token := seedMergeForwardLaunch(t, pool, tc)
		ask := implementerAsked(phase.Testing, record.ConflictCheckNotGreen)
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			if err := intake.SerializeFacts(ctx, tx); err != nil {
				return err
			}
			again, err := MergeForwardAskEnded(ctx, engine.store, tx, engine.Deployment(), "LEGION-208", ask, token,
				tc.role, true, 1, 2, engine.now())
			if err == nil && again {
				t.Errorf("the delivered row's end re-asked a removed current role")
			}
			return err
		})
		if got := mergeForwardMessages(t, pool); len(got) != 0 {
			t.Fatalf("the removed current role was sent %+v, want nothing", got)
		}
		if mf := recordedPR(t, pool, "LEGION-208").MergeForward; mf == nil || mf.SentLaunch != 1 {
			t.Fatalf("the record's ask after the delivered row = %+v, want SentLaunch 1 recorded before skipping the re-ask", mf)
		}
	})
}

// coderThen writes the plan of LEGION-208, which seedConflictIssue seeded, whose task a has the
// steps `coder <then>`, coder a role the plan defines of the type implementation, with that task
// running at step place.
func coderThen(t *testing.T, pool *pgxpool.Pool, then string, place int) {
	t.Helper()
	seedStepsPlanDefining(t, pool, "LEGION-208", 1, map[string]plan.Type{"coder": plan.TypeImplementation}, "coder", then)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), stepPlace(place), record.TaskRunning)
	})
}

// toldOf is the merge-forward message step to role about conflictHead onto main, with the issue in
// at, for why.
func toldOf(role claim.Role, step record.MergeForwardStep, at phase.Phase, why record.ConflictWhy) record.MergeForwardMessage {
	return record.MergeForwardMessage{Role: role, Step: step, Head: conflictHead, Base: "main", Phase: at, Repo: "sjawhar/legion", PullRequest: 42, Why: why}
}

// A confirmed conflict asked of while the task stands at its implementation step asks the agent of
// that step alone, as the implementer is asked in implementing: the ask says its own assignment
// and its completion stand, no hold goes to anyone, and the architect is told nothing, since the
// work the conflict needs is already where the task stands. The merge that agent pushes lands
// with no message to it. In `coder checker` that is the coder at its step, which runs as step. The
// control is the implementer of the default steps of a run with no plan rows, in implementing.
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
			pool := seedConflictIssue(t, tc.at, "in_progress", settledGreen("lint"))
			if tc.plan {
				coderThen(t, pool, "checker", 1)
			}
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			asked := mergeForwardMessages(t, pool)
			if want := []record.MergeForwardMessage{withChecks(toldOf(tc.asked, record.MergeForwardAsk, tc.at, record.ConflictCheckNotGreen), "ci")}; !reflect.DeepEqual(asked, want) {
				t.Fatalf("merge-forward messages %+v, want %+v: the ask alone", asked, want)
			}
			if told := capNotices(t, pool, "checks-red"); told != 0 {
				t.Errorf("%d checks-red notices, want none: the work the conflict needs is already where the task stands", told)
			}
			own := fmt.Sprintf("Your own assignment in %s stands, and so does its completion.", tc.at)
			if text := asked[0].Message("LEGION-208", recordedPR(t, pool, "LEGION-208")); !strings.Contains(text, own) {
				t.Errorf("the ask reads %q, want it to say %q", text, own)
			}

			landsMergeForward(t, pool)
			if landed := mergeForwardMessages(t, pool)[len(asked):]; len(landed) != 0 {
				t.Errorf("the landing queued %+v, want nothing: the agent that pushed the merge is told nothing of it", landed)
			}
		})
	}
}

// An ask made while the task stands at its implementation step covers that step alone: the
// completion of that step at the head the ask names, without the merge, moves the task on, and
// the step it moves to asks again, with the hold of that step's worker and the architect's one
// checks-red notice naming where the issue stays. The move reads no rules, so the ask again is for
// rules unread (mergeForwardOnEntry, classify.ConflictNeedsMerge). In `coder checker` the coder's
// pass at its step moves the task to the checker's step. The control is Legion's implementer in
// `implementer checker`, whose completion in implementing moves the task to the checker's step.
// No conflict interrupts a tester's round (classify.ConflictDefersForRound), so the step moved to
// is a step of a role of the deployment, where a move asks again.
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
			pool := seedConflictIssue(t, tc.at, "in_progress", settledGreen("lint"))
			defined := map[string]plan.Type{}
			if tc.first == "coder" {
				defined["coder"] = plan.TypeImplementation
			}
			seedStepsPlanDefining(t, pool, "LEGION-208", 1, defined, tc.first, "checker")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), stepPlace(1), record.TaskRunning)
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
			if told := capNotices(t, pool, "checks-red"); told != 1 {
				t.Fatalf("%d checks-red notices, want one", told)
			}
			if _, stays := checksRedNotice(t, pool); stays != phase.Step {
				t.Errorf("the checks-red notice names %s, want step, the phase the issue stays in", stays)
			}
		})
	}
}

// A move into the task's implementation step drops the record's merge forward, as a move into
// implementing does: the agent of that step works the head there, and a head it pushes is read for
// a conflict of its own. In `coder tester` the tester's fail returns the task to the coder's step,
// which runs as step. The control is the tester's fail on the default steps, into implementing. No
// conflict interrupts a tester's round (classify.ConflictDefersForRound), so the ask each case
// stands on is one an earlier release made in testing (asksWhereItStands, legacyRoundAsk).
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
			pool := seedConflictIssue(t, phase.Testing, "testing", settledGreen("lint"))
			if tc.plan {
				coderThen(t, pool, "tester", 2)
			}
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
