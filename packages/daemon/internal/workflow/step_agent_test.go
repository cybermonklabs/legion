package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestStepOfWalkNamesTheStepsAgentAndTheRetrosLastImplementer(t *testing.T) {
	t.Parallel()
	agentAt := func(w Walk, place record.TaskPlace) plan.AgentID {
		agent, _, _, _ := stepOfWalk(w, place)
		return agent
	}
	for _, tc := range []struct {
		words string
		at    []plan.AgentID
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
			unstored := Walk{Task: "a", Steps: rows}
			if got := agentAt(unstored, stepPlace(1)); got != "" {
				t.Errorf("a walk with no plan rows names the agent %q at step 1, want none", got)
			}
		})
	}
}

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

func seedQueuedClaim(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) {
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
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, $4, 1, 'ses', '/sessions/ses.jsonl', 'queued', 0, 0, 0, 0)`,
		string(token), project, key, string(role)); err != nil {
		t.Fatalf("seed the queued %s of %s: %v", role, key, err)
	}
}
