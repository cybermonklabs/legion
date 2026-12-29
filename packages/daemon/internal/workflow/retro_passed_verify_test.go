package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	coreworkflow "github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func loadedTasks(t *testing.T, rig *waitRig) map[string]coreworkflow.Task {
	t.Helper()
	tasks := map[string]coreworkflow.Task{}
	for _, task := range committedCoreState(t, rig.pool, rig.engine, waitRoot).Tasks {
		tasks[task.ID] = task
	}
	return tasks
}

func mergeOwnPullRequest(rig *waitRig) {
	rig.t.Helper()
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, HeadSHA: headOne})
}

func reportRetro(rig *waitRig, retroClaim claim.Token, generation uint64) intake.Result {
	return rig.fact(intake.RetroReport{Issue: waitRoot, Claim: retroClaim, Generation: generation,
		PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan named each input."}})
}

func walkedMergeBesideTasks(t *testing.T, others []planTask, mNeeds []string, prs ...record.PullRequest) (*waitRig, claim.Token, uint64) {
	t.Helper()
	pool := attestationPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	own := recordedPR(t, pool, root.Key)
	own.HeadSHA = headOne
	seedPR(t, pool, own)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, keyed(t, "m", "", []string{"implementer", "reviewer"}))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	assertAttestationRun(t, pool, key, gen)
	(&retroRig{pool: pool, engine: engine, apply: apply}).walkTo(t, key, phase.Merging)
	assertTask(t, tasksOf(t, pool, engine, key), "m", record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
	retro, found := runRetroOf(t, pool, key, gen)
	if !found || !retro.open() || retro.agent == "" {
		t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open on its agent's claim", key, retro, found)
	}

	roles := plan.BuiltinRoles()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		stored, err := store.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		version := stored.Version
		version.Version = 2
		var rows []record.PlanTask
		var steps []record.PlanStep
		for _, task := range stored.Tasks {
			task.PlanVersion = version.Version
			if task.Task == "m" {
				task.Needs = mNeeds
			}
			rows = append(rows, task)
			steps = append(steps, stored.Steps[task.Task]...)
		}
		for _, task := range others {
			rows = append(rows, record.PlanTask{Issue: key, Generation: gen, Task: task.id, PlanVersion: version.Version, BlockText: "Do " + task.id + ".",
				Needs: task.needs, State: task.state, Place: task.place})
			for i, word := range task.steps {
				role, agentKey, together := stepWord(word)
				steps = append(steps, record.PlanStep{Issue: key, Generation: gen, Task: task.id, Position: i + 1, Role: role, AgentKey: agentKey,
					Type: roles[role].Type, Agent: task.agents[i], Together: together})
			}
		}
		if err := store.PutPlan(ctx, tx, version, rows, steps); err != nil {
			return err
		}
		for _, task := range others {
			if !task.state.StepsPassed() {
				continue
			}
			head := "head-" + task.id
			if err := store.SetPassedHead(ctx, tx, key, gen, task.id, head); err != nil {
				return err
			}
			if err := store.SetJoinedHeads(ctx, tx, key, gen, task.id, head, nil); err != nil {
				return err
			}
		}
		return nil
	})
	for _, task := range others {
		seedTaskBranch(t, pool, key, task.id, claim.IssueBranch(key)+"."+task.id)
	}
	for _, pr := range prs {
		seedPR(t, pool, pr)
	}
	for _, task := range others {
		seedRunAt(t, pool, key, gen, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: 1},
			agentClaim(t, key, task.agents[0]), record.RunEntry{Entry: 1}, stepClock.Add(-time.Hour), task.state == record.TaskRunning)
	}
	standAsRows(t, pool, key)
	if m := tasksOf(t, pool, engine, key)["m"]; m.State != record.TaskRunning || m.Place != (record.TaskPlace{Kind: record.PlaceMerge}) ||
		!slices.Equal(m.Needs, mNeeds) {
		t.Fatalf("m after version 2 = %s at %+v needing %v, want still running at its merge, needing %v", m.State, m.Place, m.Needs, mNeeds)
	}
	return &waitRig{t: t, pool: pool, now: stepClock, engine: engine, apply: apply}, claim.Token(retro.agent), gen
}
