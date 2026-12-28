package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func loadedTasks(t *testing.T, rig *waitRig) map[string]coreworkflow.Task {
	t.Helper()
	tasks := map[string]coreworkflow.Task{}
	for _, task := range committedCoreState(t, rig.pool, rig.engine, waitRoot).Tasks {
		tasks[task.ID] = task
	}
	return tasks
}

const companionAcceptance = "finish"

func mergeOwnPullRequest(rig *waitRig) {
	rig.t.Helper()
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, HeadSHA: headOne})
	t := rig.t
	if _, found := tasksOf(t, rig.pool, rig.engine, waitRoot)[companionAcceptance]; !found {
		return
	}
	onStored(t, rig.pool, rig.engine, waitRoot, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return rig.engine.StartReady(ctx, tx, issue, "m", claim.RoleMerger)
	})
	fact := rootsSignOff(t, rig.pool, rig.engine, waitRoot)
	fact.Task = companionAcceptance
	mustTake(t, "the owner's sign-off on the companion work after m merged", rig.fact(fact))
}

func reportRetro(rig *waitRig, retroClaim claim.Token, generation uint64) intake.Result {
	return rig.fact(intake.RetroReport{Issue: waitRoot, Claim: retroClaim, Generation: generation,
		PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan named each input."}})
}

func walkedMergeBesideTasks(t *testing.T, others []planTask, companionSinks []string, prs ...record.PullRequest) (*waitRig, claim.Token, uint64) {
	t.Helper()
	pool := attestationPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	own := recordedPR(t, pool, root.Key)
	own.HeadSHA = headOne
	seedPR(t, pool, own)
	key, gen := root.Key, root.Generation
	merger := keyed(t, "m", "", []string{"implementer", "reviewer"})
	merger.Merges = true
	initial := ownersPlan(t, key, gen, 1, merger)
	mustTake(t, "version 1", apply(planID(key, gen, 1), initial))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	assertAttestationRun(t, pool, key, gen)
	(&retroRig{pool: pool, engine: engine, apply: apply}).walkTo(t, key, phase.Merging)
	assertTask(t, tasksOf(t, pool, engine, key), "m", record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
	retro, found := runRetroOf(t, pool, key, gen)
	if !found || !retro.open() || retro.agent == "" {
		t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open on its agent's claim", key, retro, found)
	}

	tasks := []plan.Task{merger}
	var agents []string
	for _, task := range others {
		needs := task.needs
		if len(others) == 1 {
			needs = []string{merger.ID}
		}
		companion := keyed(t, task.id, "", task.steps, needs...)
		companion.MergeVeto = len(others) == 1
		for i, agent := range task.agents {
			companion.Steps[i].Key = string(agent)
			agents = append(agents, string(agent))
		}
		tasks = append(tasks, companion)
	}
	if len(others) > 1 {
		needs := append(slices.Clone(companionSinks), merger.ID)
		finish := keyed(t, companionAcceptance, "", []string{"acceptance:owner"}, needs...)
		finish.MergeVeto = true
		tasks = append(tasks, finish)
	}
	if len(agents) > 0 {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `insert into plan_key_names (issue, name, agent_key, generation)
				select $1, name, name, $2 from unnest($3::text[]) as name`, key, int64(gen), agents)
			return err
		})
	}
	version := ownersPlan(t, key, gen, 2, tasks...)
	version.Held = intake.HeldPlanOf(initial.Plan)

	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		store := record.NewStore()
		given, refusal, err := engine.versionRefusal(ctx, tx, version)
		if err != nil {
			return err
		}
		if refusal != nil {
			t.Fatalf("version 2 adding companion work was refused: %+v", refusal)
		}
		if _, err := engine.writeVersion(ctx, tx, version, given); err != nil {
			return err
		}
		stored, err := store.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		for _, task := range others {
			row, _ := stored.TaskOf(task.id)
			if err := store.MoveTask(ctx, tx, row.ID, task.place, task.state); err != nil {
				return err
			}
			if !task.state.StepsPassed() {
				continue
			}
			head := "head-" + task.id
			if err := store.SetPassedHead(ctx, tx, key, gen, task.id, head); err != nil {
				return err
			}
		}
		stored, err = store.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		for _, task := range others {
			if !task.state.StepsPassed() {
				continue
			}
			var inputs map[string]string
			if !stored.Implements(task.id) {
				var ready bool
				inputs, ready = stored.JoinInputs(task.id)
				if !ready {
					t.Fatalf("the passed companion %s has no current input heads", task.id)
				}
			}
			if err := store.SetJoinedHeads(ctx, tx, key, gen, task.id, "head-"+task.id, inputs); err != nil {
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
		!slices.Equal(m.Needs, merger.Needs) {
		t.Fatalf("m after version 2 = %s at %+v needing %v, want still running at its merge, needing %v", m.State, m.Place, m.Needs, merger.Needs)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		stored, err := store.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		pull, err := store.MergePullRequestRow(ctx, tx, key)
		if err != nil {
			return err
		}
		evidence, err := store.Attestations(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		m, _ := stored.TaskOf(merger.ID)
		if pull == nil || pull.Task != m.Task || pull.Number != waitRootNumber || pull.HeadSHA != headOne ||
			m.PassedHead != headOne || !stored.ReadStandsOnPull(m, pull, evidence) ||
			!stored.IndependentPassStandsAt(m.Task, headOne, evidence) {
			t.Fatalf("m's merge requires its native read and current independent pass at %s: m=%+v pull=%+v evidence=%+v", headOne, m, pull, evidence)
		}
		return nil
	})
	return &waitRig{t: t, pool: pool, now: stepClock, engine: engine, apply: apply}, claim.Token(retro.agent), gen
}
