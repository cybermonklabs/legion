package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The entry of a step records the claim its start assigns to the step's stored run, not its
// role's own claim (enter, placeClaim). Tasks m (`implementer:k`) and n (`implementer:j`), with no
// needs, start their implementer steps at once, on the claims of k and of j, whose sessions are
// ses-k and ses-j. Each step's stored run names its agent's claim and keeps the entry its start
// raised. The record of each agent's design news, which its entry writes (baselineTold), is kept
// for the session of its own claim. Each claim records the implementer as its role, the role of
// its agent's first step (pods.AgentRoleSQL). Task z, `reviewer`, needing m and n, is the plan's one
// task that no task needs, as intake requires (record.HoldPlanSinks), and does not start.
//
// Taking the role's own claim at either start loses both that step's worker and its session's
// baseline record. The run's claim and the session on its own design record are checked together.
func TestTheEntryOfAStepOfSeveralTasksRecordsTheClaimOfItsAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: gateDoc, LatestVersion: 2, ApprovedVersion: new(2)})
	seedTold(t, pool, root.Key, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 2})
	sessions := map[claim.Agent]string{"k": "ses-k", "j": "ses-j"}
	for agent, session := range sessions {
		seedClaimSessionAs(t, pool, agentClaim(t, root.Key, agent), claim.RoleImplementer, session)
	}
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "n", steps: []string{"implementer:j"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"m", "n"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)

	var runs []record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		runs, err = record.NewStore().OpenRuns(t.Context(), tx, []string{root.Key})
		return err
	})
	records := holderRecords(t, pool, root.Key, root.Key)
	for task, agent := range map[string]claim.Agent{"m": "k", "n": "j"} {
		want := agentClaim(t, root.Key, agent)
		if run, found := record.RunOfStep(runs, root.Key, record.RunningStep{Task: task, Place: stepPlace(1)}); !found ||
			run.Claim != want || run.Role != claim.RoleImplementer || run.Entry.Entry == 0 {
			t.Errorf("the implementer's run of task %s's step = %+v (found %t), want an entry on %s's claim %s", task, run, found, agent, want)
		}
		if told, held := records[agent]; !held || told.Session != sessions[agent] {
			t.Errorf("the record of agent %s after its entry = %+v (held %t), want it kept for %s, the session of its own claim; the holder records are %+v",
				agent, told, held, sessions[agent], records)
		}
	}
}
