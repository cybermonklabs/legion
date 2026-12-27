package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// stepOfWalk gives the identity of the agent at each place of a walk (plan.Agent.ID, stepAgentOf),
// the agent a start of that place's work names (record.SuperviseRequest.Agent): the step at a step
// place, and for the retro the task's last step of the type implementation, which runs it, not the
// first. In `implementer reviewer implementer` that is step 3's agent, step:3:a, and in
// `implementer:a reviewer implementer:b` key b's; the merge and a walk with no plan rows name none.
// The fault: a start that names no agent, or one that reads a rule of its own for the retro, so the
// retro runs in an agent its claim does not record.
func TestStepOfWalkNamesTheStepsAgentAndTheRetrosLastImplementer(t *testing.T) {
	t.Parallel()
	agentAt := func(w Walk, place record.TaskPlace) plan.AgentID {
		agent, _, _, _ := stepOfWalk(w, place)
		return agent
	}
	for _, tc := range []struct {
		words string
		// at is the identity stepOfWalk gives at each step place from 1.
		at []plan.AgentID
		// retro is the identity of the retro's agent: the task's last step of the type implementation.
		retro plan.AgentID
	}{
		{words: "implementer reviewer implementer", at: []plan.AgentID{"step:1:a", "step:2:a", "step:3:a"}, retro: "step:3:a"},
		{words: "implementer:a reviewer implementer:b", at: []plan.AgentID{"key:a", "step:2:a", "key:b"}, retro: "key:b"},
	} {
		t.Run(tc.words, func(t *testing.T) {
			steps, err := plan.ParseSteps(tc.words)
			if err != nil {
				t.Fatalf("the steps %q: %v", tc.words, err)
			}
			rows := record.NameAgents(nil, nil, nil, planSteps(plan.BuiltinRoles(), "LEGION-208", 1, "a", steps))
			w := Walk{Stored: true, Task: "a", Steps: rows}
			for i, want := range tc.at {
				if got := agentAt(w, stepPlace(i+1)); got != want {
					t.Errorf("the agent at step %d = %q, want %q", i+1, got, want)
				}
			}
			if got := agentAt(w, record.TaskPlace{Kind: record.PlaceRetro}); got != tc.retro {
				t.Errorf("the retro's agent = %q, want %q", got, tc.retro)
			}
			if got := agentAt(w, record.TaskPlace{Kind: record.PlaceMerge}); got != "" {
				t.Errorf("the merge's agent = %q, want none", got)
			}
			if _, _, _, ok := stepOfWalk(w, stepPlace(len(rows)+1)); ok {
				t.Errorf("a place the task does not hold runs a step, want none")
			}
			// A walk with no plan rows names no agent at any place, so an issue with no plan rows
			// starts as before.
			unstored := Walk{Task: "a", Steps: rows}
			if got := agentAt(unstored, stepPlace(1)); got != "" {
				t.Errorf("a walk with no plan rows names the agent %q at step 1, want none", got)
			}
		})
	}
}

// Each transition's start of a step's worker names the agent of the step the issue moves into
// (record.SuperviseRequest.Agent), the identity stepAgent gives at that step's place: in
// `implementer reviewer tester` the implementer's start names step:1:a, the reviewer's step:2:a
// and the tester's step:3:a, so the claim each start reaches records that agent as its session's
// (supervise.Claim.SessionAgent) and starts it in a session of its own where its session is another
// agent's. The fault the new behaviour fixes: a start that names no agent, which takes whatever
// session its claim holds.
func TestATransitionStartNamesItsStepsAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "tester")

	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	assertStartAgent(t, pool, root.Key, claim.RoleImplementer, "step:1:a")

	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertStartAgent(t, pool, root.Key, claim.RoleReviewer, "step:2:a")

	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertStartAgent(t, pool, root.Key, claim.RoleTester, "step:3:a")
}

// assertStartAgent fails unless role's latest start of key names agent.
func assertStartAgent(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, agent plan.AgentID) {
	t.Helper()
	starts := roleStartsOf(t, pool, key, role)
	if len(starts) == 0 {
		t.Fatalf("%s has no start of %s, want one naming the agent %q", key, role, agent)
	}
	if got := starts[len(starts)-1].Agent; got != agent {
		t.Fatalf("the %s's latest start of %s names the agent %q, want %q", role, key, got, agent)
	}
}

// Each of the four resume paths names the agent of the worker's own step:
// sendOwedEntry, readyWorkerTask, startSuspendedOwner and repairSilence.
// The non-joined cases name step:1:a for the implementer and step:3:a for the tester.
// Both roles of tester+reviewer and reviewer+tester keep their own identities.
// Each queued start keeps the join's leading phase, including a start of its later step.
// Each joined case seeds a claim whose session already names the intended step's agent.
// These assertions inspect the queued start, not a session after delivery.
// The daemon package's TestAnOwedEntryStartCarriesItsStepsAgentToTheClaim exercises delivery and session reuse.
// Clearing Agent fails the non-joined cases.
// Selecting the agent from the original scope gives the later joined step its leading step's identity.
func TestEachResumeStartNamesItsStepsAgent(t *testing.T) {
	t.Parallel()

	t.Run("the send of an owed entry", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		issue := stepRoot(t, pool, phase.Implementing)
		seedRunningPlan(t, pool, issue.Key, issue.Generation, 1, "implementer", "reviewer", "tester")
		// The open run of the implementer's step holds the entry whose work the send owes.
		run := seedRunAt(t, pool, issue.Key, issue.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
			claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer)),
			record.RunEntry{Entry: 4, Task: "Continue root. Issue: " + issue.Key + ". Phase: implementing."}, stepClock, true)
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			s, err := engine.PromotedScope(ctx, tx, issue, claim.RoleImplementer)
			if err != nil {
				return err
			}
			return engine.SendOwedEntry(ctx, tx, s, claim.RoleImplementer, run)
		})
		assertStartAgent(t, pool, issue.Key, claim.RoleImplementer, "step:1:a")
	})

	t.Run("a ready worker level with its entry", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: "LEGION-209", Project: "LEGION", Title: "a child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
		seedSlot(t, pool, record.Slot{Issue: "LEGION-209", Index: 0})
		seedRunningPlan(t, pool, "LEGION-209", 1, 3, "implementer", "reviewer", "tester")
		seedPhaseWorker(t, pool, "LEGION-209", claim.RoleTester, "")
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready",
			intake.ClaimReady{Issue: "LEGION-209", Role: claim.RoleTester, Launch: 2},
			testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("apply the ready: %v", err)
		}
		assertStartAgent(t, pool, "LEGION-209", claim.RoleTester, "step:3:a")
	})

	t.Run("the boot's resume of a suspended owner", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true})
		seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
		seedRunningPlan(t, pool, "LEGION-208", 1, 1, "implementer", "reviewer", "tester")
		seedSuspendedClaim(t, pool, "LEGION-208", claim.RoleImplementer)
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
			testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
			t.Fatalf("apply the boot: %v", err)
		}
		assertStartAgent(t, pool, "LEGION-208", claim.RoleImplementer, "step:1:a")
	})

	t.Run("the silence repair", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedSilence(t, pool, aSilentTester())
		seedRunningPlan(t, pool, silenceIssue, 1, 3, "implementer", "reviewer", "tester")
		if err := applySilence(t, pool, testEngine(config.DesignGateRootIssues, nil), aSilenceOf(claim.RoleTester, 1)); err != nil {
			t.Fatalf("apply the silence: %v", err)
		}
		assertStartAgent(t, pool, silenceIssue, claim.RoleTester, "step:3:a")
	})

	for _, join := range []struct {
		words string
		at    phase.Phase
		roles []claim.Role
	}{
		{words: "tester+reviewer", at: phase.Testing, roles: []claim.Role{claim.RoleTester, claim.RoleReviewer}},
		{words: "reviewer+tester", at: phase.Reviewing, roles: []claim.Role{claim.RoleReviewer, claim.RoleTester}},
	} {
		for i, role := range join.roles {
			for _, path := range []string{"owed entry", "ready", "boot resume", "silence repair"} {
				t.Run(join.words+"/"+string(role)+"/"+path, func(t *testing.T) {
					t.Parallel()
					pool := migratedPool(t)
					engine := testEngine(config.DesignGateRootIssues, nil)
					issue := record.Issue{Key: silenceIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
						Tree: silenceIssue, Project: "LEGION", Title: "a joined task", Phase: join.at, Generation: 1,
						Status: "in_progress", Rank: "U", HandedOver: true}
					seedIssue(t, pool, issue)
					seedRunningPlan(t, pool, issue.Key, issue.Generation, 2, "implementer", join.words)
					token := claim.Token(treeRoleToken(t, issue.Key, role))
					switch path {
					case "silence repair":
						seedSilentWorker(t, pool, issue, role)
					case "boot resume":
						seedSlot(t, pool, record.Slot{Issue: issue.Key, Index: 0})
						seedSuspendedClaim(t, pool, issue.Key, role)
					default:
						seedSlot(t, pool, record.Slot{Issue: issue.Key, Index: 0})
						seedPhaseWorker(t, pool, issue.Key, role, "")
					}
					wantAgent := plan.Agent{Task: "a", Place: i + 2}.ID()
					var heldAgent string
					if err := pool.QueryRow(t.Context(), `update claims set session_agent = $2 where token = $1 returning session_agent`,
						string(token), string(wantAgent)).Scan(&heldAgent); err != nil {
						t.Fatalf("record the %s session's agent: %v", role, err)
					}
					var entry int64
					switch path {
					case "owed entry":
						entry = 4
						// The open run of the role's step holds the entry whose work the send owes.
						seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: role, Claim: token, StepTask: "a", StepPlace: i + 2})
						seedRunAt(t, pool, issue.Key, issue.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: i + 2}, token,
							record.RunEntry{Entry: entry, Task: "Continue the current step."}, stepClock, true)
					case "ready":
						if role == claim.RoleReviewer {
							entry = 1
							seedRunAt(t, pool, issue.Key, issue.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: i + 2}, token,
								record.RunEntry{Entry: entry, Task: "Review the current step."}, stepClock, true)
							seedGivenEntry(t, pool, token, entry)
						}
					case "silence repair":
						// repairSilence sends a worker level with its entry the phase's resume task with the
						// entry its phase row names as its fence (seedSilentWorker), as
						// TestASilentWorkerIsSentTheWorkOfTheEntryItIsBehind holds.
						entry = silenceEntry
					}
					switch path {
					case "owed entry", "ready":
						// The owed case reaches sendOwedEntry through the ready handler's behind-entry branch.
						if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:ready",
							intake.ClaimReady{Issue: issue.Key, Role: role, Launch: 2}, engine, admissionStub{}); err != nil {
							t.Fatalf("apply the ready: %v", err)
						}
					case "boot resume":
						if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1",
							intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
							t.Fatalf("apply the boot: %v", err)
						}
					case "silence repair":
						if err := applySilence(t, pool, engine, aSilenceOf(role, issue.Generation)); err != nil {
							t.Fatalf("apply the silence: %v", err)
						}
					}
					starts := roleStartsOf(t, pool, issue.Key, role)
					if len(starts) != 1 {
						t.Fatalf("the %s queued %d starts for %s, want one", path, len(starts), role)
					}
					start := starts[0]
					if start.Agent != plan.AgentID(heldAgent) {
						t.Errorf("the %s start names agent %q, want its session's agent %q at step %d",
							role, start.Agent, heldAgent, i+2)
					}
					if start.Phase != join.at {
						t.Errorf("the %s start names phase %q, want the join's leading phase %q", role, start.Phase, join.at)
					}
					if start.PlanTask != "a" || start.Entry != entry || start.ResumeTask != (path != "owed entry") ||
						start.RuleResume != (path == "boot resume") {
						t.Errorf("the %s start has task %q, entry %d, resumeTask %t and ruleResume %t, want a, %d, %t and %t",
							role, start.PlanTask, start.Entry, start.ResumeTask, start.RuleResume,
							entry, path != "owed entry", path == "boot resume")
					}
				})
			}
		}
	}
}

// seedRunningPlan writes the plan key's owner gave for its run generation as seedStepsPlan does.
// It parses words with plan.ParseSteps, including joins, and stores their Together metadata through planSteps.
// Its one task a runs at place, so the issue reads the step at that place, and each step a join
// runs together with it, as its running steps; the open run of each names that step's worker, and
// standAsRows writes the issue's standing. The plan an earlier seed of the issue wrote (seedAt),
// its default task and that task's open runs, is replaced, as the daemon package's
// seedRunningPlan replaces it, so a stays the plan's one task, as intake requires
// (record.HoldPlanSinks).
func seedRunningPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, place int, words ...string) {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}}
	parsed, err := plan.ParseSteps(strings.Join(words, " "))
	if err != nil {
		t.Fatalf("parse the running plan's steps: %v", err)
	}
	steps := planSteps(plan.BuiltinRoles(), key, generation, "a", parsed)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		open, err := records.OpenRuns(t.Context(), tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if run.Ref.Generation() == generation {
				if _, _, err := records.EndRun(t.Context(), tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		if err := records.DeletePlan(t.Context(), tx, key, generation); err != nil {
			return err
		}
		return records.PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
	})
	for at := place; at <= len(steps) && (at == place || steps[at-1].Together); at++ {
		role := claim.Role(steps[at-1].Role)
		seedRunAt(t, pool, key, generation, record.StepPlace{Task: task.Task, Kind: record.PlaceStep, Place: at},
			claim.Token(treeRoleToken(t, key, role)), record.RunEntry{}, stepClock, true)
	}
	standAsRows(t, pool, key)
}

// seedSuspendedClaim records role's claim of key suspended by the daemon, as the idle release or
// a stop leaves it, so the boot's resume by rule starts it (startSuspendedOwner).
func seedSuspendedClaim(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, $2, $3, $3, $4, 1, 'ses', '/sessions/ses.jsonl', 'suspended', 0, 0, 0, 0, 'daemon')`,
		string(token), project, key, string(role)); err != nil {
		t.Fatalf("seed the suspended %s of %s: %v", role, key, err)
	}
}
