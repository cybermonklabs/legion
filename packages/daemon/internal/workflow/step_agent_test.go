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
			rows := record.NameAgents(nil, nil, nil, planSteps(plan.Deployment{Roles: plan.BuiltinRoles()}, "LEGION-208", 1, "a", steps))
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

// Each of the four starts of a step's worker the daemon makes outside a transition names the
// agent of the step the issue stands in (record.SuperviseRequest.Agent, stepAgent): the send of
// the work an entry owes (sendOwedEntry), the phase's task a ready worker level with its entry is
// given (readyWorkerTask), the boot's resume of a suspended owner (startSuspendedOwner) and the
// silence repair (repairSilence). In `implementer reviewer tester` the implementer's starts name
// step:1:a and the tester's step:3:a, so the claim each start reaches records that agent as its
// session's and resumes its session where it holds that agent already, beginning one of its own
// where its session is another agent's; that end is driven through the outbox by the daemon
// package's TestAnOwedEntryStartCarriesItsStepsAgentToTheClaim. The fault the new behaviour fixes:
// each of these starts named no agent, so the claim took whatever session it held. The control:
// naming "" again in any one of the four fails that start's case at assertStartAgent.
func TestEachResumeStartNamesItsStepsAgent(t *testing.T) {
	t.Parallel()

	t.Run("the send of an owed entry", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := testEngine(config.DesignGateRootIssues, nil)
		issue := stepRoot(t, pool, phase.Implementing)
		seedRunningPlan(t, pool, issue.Key, issue.Generation, 1, "implementer", "reviewer", "tester")
		row := record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Entry: 4,
			EntryTask: "Continue root. Issue: " + issue.Key + ". Phase: implementing."}
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			s, err := engine.PromotedScope(ctx, tx, issue, claim.RoleImplementer)
			if err != nil {
				return err
			}
			return engine.SendOwedEntry(ctx, tx, s, claim.RoleImplementer, row)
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
		if _, err := intake.ApplyFact(t.Context(), pool, "supervise", "supervise:tester:2:ready",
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
		if _, err := intake.ApplyFact(t.Context(), pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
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
}

// seedRunningPlan writes the plan key's owner gave for its run generation as seedStepsPlan does,
// with its one task a running at place, so the issue reads the step at that place as its running
// step (record.Issue.Running) and a reader of the issue's phase finds that step's worker.
func seedRunningPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, place int, words ...string) {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 2, BlockText: "Build the widget.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}}
	roles := plan.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		role, agentKey, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: "a", Position: i + 1, Role: role,
			AgentKey: agentKey, Type: roles[role].Type})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
	})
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

// A run with no plan rows starts in its worker's own claim and records it before a report: the
// planner's one start names no claim but the role's own and no agent, and its entry names no
// claim, since an entry of a walk with no plan rows leaves the row's claim as it was, empty at a
// first entry, as a stored walk's entry names none for the role's own claim (claimNamed); every
// reader takes an empty claim as the role's own token (record.ClaimOrOwn, record.WorkerClaimOfRow).
// The fault: an entry that records another agent's claim, a row stamped with a step, no row
// raised, or a start that names another agent.
func TestARunWithNoPlanRowsNamesNoAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	role := phase.RoleFor(issueAt(t, pool, root.Key))
	var row record.PhaseRow
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) (err error) {
		row, err = engine.phaseRow(ctx, tx, issue, role)
		return err
	})
	own := wakeTokenOf(t, root.Key, role)
	if row.Claim != "" || row.Entry != 1 || row.StepTask != "" {
		t.Fatalf("the %s's row = claim %q, entry %d, step %q; want no claim (the role's own, %s), 1 and no step", role, row.Claim, row.Entry, row.StepTask, own)
	}
	if starts := roleStartsOf(t, pool, root.Key, role); len(starts) != 1 || (starts[0].Claim != "" && starts[0].Claim != own) || starts[0].Agent != "" {
		t.Fatalf("the %s's starts of %s = %+v, want one, naming no claim but the role's own (%s) and no agent", role, root.Key, starts, own)
	}
}
