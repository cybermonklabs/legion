package workflow

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The helpers of R7 of dispatch://INFRA-4382 (rule 17 of its plan): the retro after a close names
// the agent record.PlaceWorker names, and where that agent is the owner, the owner is told the
// retro as an owner-step and reports it on the done issue. Each case of
// TestEveryCloseOfAStartedRunWithNoRetroStartsItsRetro that reads them seeds the plan rows of its
// run (planned), since no plan this release takes reaches the owner's retro or two agents of one
// role, but the case of the group owner-alone, whose run walks the plan Legion writes for that
// group (drawnOwnerAlone).

// retroOfTask is the retro's place, which no plan names.
var retroOfTask = record.TaskPlace{Kind: record.PlaceRetro}

// seeded seeds the rig's tree: the root LEGION-208 at generation 1 where child is false, else the
// child LEGION-209 at generation 3 under a root in implementing, with its open pull request #43.
// It answers the key whose run the case starts, and its generation.
func (r *retroRig) seeded(t *testing.T, child bool) (string, uint64) {
	t.Helper()
	if !child {
		r.root(t, phase.Admitted)
		return "LEGION-208", 1
	}
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	return "LEGION-209", 3
}

// planned seeds the rig's tree (seeded) and starts the run of key on the plan words through the
// admission's own start of its first phase (StartFirstPhase). It answers key and its generation.
func (r *retroRig) planned(t *testing.T, child bool, words ...string) (string, uint64) {
	t.Helper()
	key, generation := r.seeded(t, child)
	seedStepsPlan(t, r.pool, key, generation, words...)
	firstStep(t, r.pool, r.engine, key)
	return key, generation
}

// drawnOwnerAlone seeds the rig's tree (seeded), records key as drawn into the arm c of the
// experiment planning, whose plan is owner-alone (drawnInto), and starts its run through the
// admission's own start of its first phase (StartFirstPhase). It seeds no plan rows: the run walks
// the plan Legion writes for that group (defaultRows), the one task default on the one step
// implementer:owner. It answers key and its generation.
func (r *retroRig) drawnOwnerAlone(t *testing.T, child bool) (string, uint64) {
	t.Helper()
	key, generation := r.seeded(t, child)
	drawnInto(t, r.pool, key, "planning", "c", "owner-alone")
	firstStep(t, r.pool, r.engine, key)
	return key, generation
}

// closeOf closes key by a person's done and fails unless it is done afterwards.
func (r *retroRig) closeOf(t *testing.T, key string) {
	t.Helper()
	r.person(t, key, "done")
	issueStandsIn(t, r.pool, key, phase.Done)
}

// ownersReport is the owner's rated report of key's retro after its close, of run generation: the
// fact the route complete_step builds from the retro's owner-step (api's ownersRetroReport).
func (r *retroRig) ownersReport(t *testing.T, key string, generation uint64) intake.Result {
	t.Helper()
	return r.apply(fmt.Sprintf("retro-after-close:%s:%d", key, generation), intake.RetroReport{Issue: key,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), Generation: generation,
		PlanRating: record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}})
}

// runTask is the one task of key's run of generation and that task's steps, read from that run's
// plan rows (record.StoredPlan.Task).
func runTask(t *testing.T, r *retroRig, key string, generation uint64) (string, []record.PlanStep) {
	t.Helper()
	var task record.PlanTask
	var steps []record.PlanStep
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(t.Context(), tx, key, generation)
		if err != nil || stored == nil {
			return fmt.Errorf("read the plan of %s at generation %d: %v", key, generation, err)
		}
		if task, err = stored.Task(); err != nil {
			return err
		}
		steps = stored.Steps[task.Task]
		return nil
	})
	return task.Task, steps
}

// placeWorkerClaim is the claim of the agent record.PlaceWorker names at place of key's run of
// generation, read from that run's plan rows (runTask): the owner's claim (record.OwnerClaim)
// where the owner does it, else the claim of the agent the place names (claim.AgentToken).
func placeWorkerClaim(t *testing.T, r *retroRig, key string, generation uint64, place record.TaskPlace) claim.Token {
	t.Helper()
	task, steps := runTask(t, r, key, generation)
	var token claim.Token
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(t.Context(), tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		worker, ok := record.PlaceWorker(task, place, steps)
		if !ok {
			return fmt.Errorf("no agent of %s's plan works %+v", key, place)
		}
		if worker.Owner() {
			token, err = record.OwnerClaim(*issue)
			return err
		}
		project, err := claim.ProjectToken(issue.Project)
		if err != nil {
			return err
		}
		token, err = claim.AgentToken(project, key, worker.Name(steps))
		return err
	})
	return token
}

// ownerStepsSince is every owner-step notice of key newer than mark, oldest first.
func ownerStepsSince(t *testing.T, r *retroRig, key string, mark int64) []record.Notice {
	t.Helper()
	var got []record.Notice
	for _, row := range rowsSince(t, r.pool, key, string(record.OutboxKindNotice), mark) {
		var notice record.Notice
		if err := json.Unmarshal(row.payload, &notice); err != nil {
			t.Fatalf("decode notice row %d of %s: %v", row.id, key, err)
		}
		if notice.Kind == record.OwnerStepNotice {
			got = append(got, notice)
		}
	}
	return got
}

// assertOwnersRetroAfterClose fails unless the close of key since mark told its owner the retro of
// run as R7 asks (rule 17's form (A)): exactly one owner-step since mark, of the retro of the run's
// one task (runTask: a of a seeded plan, default of the group owner-alone's), place 0, at the
// run's count of starts starts, whose task is the retro's after the close and names complete_step;
// that one is the only owner-step of that run the outbox holds, so a queued one was dropped; no
// start of any claim, the implementer's among them, and no start of a retro after a close; the
// owner's claim, the one record.PlaceWorker names at the retro, spared by the close; and the run's
// record open with that claim as the retro's agent. It answers the owner-step.
func assertOwnersRetroAfterClose(t *testing.T, r *retroRig, key string, run uint64, starts int64, mark int64) record.Notice {
	t.Helper()
	owner := claim.Token(treeRoleToken(t, key, claim.RoleArchitect))
	if worker := placeWorkerClaim(t, r, key, run, retroOfTask); worker != owner {
		t.Fatalf("record.PlaceWorker names %s at the retro of %s run %d, want the owner %s: this case proves nothing", worker, key, run, owner)
	}
	told := ownerStepsSince(t, r, key, mark)
	task, _ := runTask(t, r, key, run)
	want := record.NoticeStep{Task: task, Kind: record.PlaceRetro, Place: 0, Starts: starts}
	if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != want || told[0].Phase != phase.Retro ||
		!strings.Contains(told[0].Reason, "This issue is closed") || !strings.Contains(told[0].Reason, "complete_step, step 0") {
		t.Fatalf("the close of %s told %+v, want exactly one owner-step of the retro %+v whose task is the retro's after the close", key, told, want)
	}
	same := 0
	for _, notice := range ownerStepsSince(t, r, key, 0) {
		if notice.OwnerStep != nil && *notice.OwnerStep == want {
			same++
		}
	}
	if same != 1 {
		t.Fatalf("the outbox holds %d owner-steps of %s's run %+v, want one: a queued one is dropped beside the one the close told", same, key, want)
	}
	supervises := supervisesSince(t, r.pool, key, mark)
	for _, request := range supervises {
		if request.Op == "start" {
			t.Fatalf("the close of %s queued the start %+v, want none: the owner's retro is told, never started", key, request)
		}
	}
	for _, request := range supervises {
		if request.Claim == owner || request.Role == claim.RoleArchitect && request.Claim == "" {
			t.Fatalf("the close of %s queued %+v for its owner, want the owner's claim spared for the retro", key, request)
		}
	}
	row, found := runRetroOf(t, r.pool, key, run)
	if !found || !row.open() || row.agent != string(owner) {
		t.Fatalf("the run_retros row of %s run %d = %+v (found %t), want a retro after its close open by the owner %s", key, run, row, found, owner)
	}
	return told[0]
}

// assertOwnersReportTaken fails unless the owner's rated report of key's retro after its close, of
// run, is taken: the run's record ends passed by the report, the retro's step row ends, the rating
// is written on it, and the owner's claim the close kept is closed.
// rating is written on it.
func assertOwnersReportTaken(t *testing.T, r *retroRig, key string, run uint64) {
	t.Helper()
	mark := r.mark(t)
	if result := r.ownersReport(t, key, run); result.Refusal != nil {
		t.Fatalf("the owner's rated report of %s's retro after its close was refused: %+v", key, result.Refusal)
	}
	row, found := runRetroOf(t, r.pool, key, run)
	if !found || row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros row of %s run %d after the owner's report = %+v, want it ended passed by the report", key, run, row)
	}
	if _, ends, rated := retroStepsSince(t, r.pool, key, mark); len(ends) != 1 || len(rated) != 1 || rated[0].PlanRating.Rating != 4 {
		t.Fatalf("the retro step rows of %s after the owner's report: ends %+v, rated %+v; want the retro's end and its rating 4", key, ends, rated)
	}
}
