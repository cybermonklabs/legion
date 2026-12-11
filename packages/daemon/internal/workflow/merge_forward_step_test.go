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

import (
	"context"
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
// checker dropped from the engine's deployment (Config.Deployment), the issue at the checker's step
// has the implementer asked to merge the base forward and the checker sent no hold, and the
// merge's landing sends the checker no landed message, since that role's task is stopped
// (stopLostRole) and a message held for its released claim would bring the claim back
// (mergeForwardWorker). The control is the same issue under a deployment that defines the checker,
// which is told both.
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

// mergeForwardLaunchCase keeps an agent's name separate from its current launch role. A key
// that started as checker now runs as implementer; the reverse case keeps a canonical
// implementer slot while its current checker role is removed.
type mergeForwardLaunchCase struct {
	name    string
	steps   []string
	agent   claim.Agent
	role    claim.Role
	dropped bool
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
}

// seedMergeForwardLaunch records both steps of one key on one claim, with its first run ended
// and its second open. The stored claim holds the second step's role, and #42 holds an owed
// implementer ask that no launch has been told. The deployment drops checker only after those
// records have been written.
func seedMergeForwardLaunch(t *testing.T, pool *pgxpool.Pool, tc mergeForwardLaunchCase) (*Engine, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, plan.RunsAs(string(tc.role)))
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, tc.steps...)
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

// wantMergeForwardLaunchAsk holds both routing and deduplication: one ask reaches this claim,
// no hold contradicts that agent's own merge, and a removed current role is sent nothing.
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

// The ready of checker:a implementer:a's claim still asks that claim after checker is removed:
// its concrete launch runs as implementer, which the deployment defines. Conversely, a launch
// still running as a removed checker is asked nothing even in an implementer-named slot.
// The defined-role twins receive the ask, and a second ready queues no duplicate or self-hold.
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

// An undelivered ask's end uses the current launch role, not the row's implementer role or
// the claim's agent name. It re-asks a checker-named claim now running as implementer, skips a
// claim still running as a removed checker, and leaves an already-queued ask undoubled.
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
