package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The entry of a step of a plan of several tasks records the claim the step runs on: the claim of
// the agent the plan names for the step (taskWorker), the claim its start names (started's
// workerNamed), and not its role's own. Tasks m (`implementer:k`) and n (`implementer:j`), with no
// needs, start their implementer steps at once, on the claims of k and of j, whose sessions are
// ses-k and ses-j. The implementer's phases row of m's step names k's claim and the row of n's step
// names j's (record.PhaseRow.Claim), and the record of each agent's design news, which its entry
// writes (baselineTold), is kept for the session of its own claim. A plan of one task records its
// role's own claim, as before (TestOneKeyOnTwoRolesKeepsEachStepsNewsOnTheRecordOfItsOwnClaim).
//
// The fault it catches is an entry that records its role's own claim for a step whose start names
// its agent's (its control: enter reading taskWorker(issue, nil, role), so that every entry takes
// stepClaim(issue, issue.Key, role), under which both rows name the implementer's own claim and
// neither record is kept for ses-k or ses-j).
func TestTheEntryOfAStepOfSeveralTasksRecordsTheClaimOfItsAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTold(t, pool, root.Key, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 2})
	sessions := map[claim.Agent]string{"k": "ses-k", "j": "ses-j"}
	for agent, session := range sessions {
		seedClaimSession(t, pool, agentClaim(t, root.Key, agent), session)
	}
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "n", steps: []string{"implementer:j"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)

	var rows []record.PhaseRow
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		rows, err = record.NewStore().Phases(t.Context(), tx, root.Key)
		return err
	})
	records := holderRecords(t, pool, root.Key, root.Key)
	for task, agent := range map[string]claim.Agent{"m": "k", "n": "j"} {
		want := agentClaim(t, root.Key, agent)
		if row, found := record.StepRowOf(rows, claim.RoleImplementer, task, 1); found != record.RowOfTheStep || row.Claim != want {
			t.Errorf("the implementer's row of task %s's step = %+v (found %v), want it to name %s's claim %s", task, row, found, agent, want)
		}
		if told, held := records[agent]; !held || told.Session != sessions[agent] {
			t.Errorf("the record of agent %s after its entry = %+v (held %t), want it kept for %s, the session of its own claim; the holder records are %+v",
				agent, told, held, sessions[agent], records)
		}
	}
}
