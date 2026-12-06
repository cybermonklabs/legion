package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An agent of a role with no name reads and writes the record of the approved design of the role's
// claim, the claim and the session it runs in (record.RunningStep.ToldAgent, toldAgentOf), never
// the issue's own record (agent ""), which a step of the key owner and a member that runs no step
// read. Tasks a and b are each `implementer reviewer`, a's agents named for their roles and b's with
// none (record.NameAgents). a's implementer enters first and writes the implementer's record; a's
// step passes, and b's implementer starts on the freed implementer's claim: its entry keeps the
// implementer's record and writes none (enter, baselineTold). The gate's opening then settles the
// opening of each open step on that step's record (tellGateMoved): b's implementer's on the
// implementer's record, a's reviewer's on the reviewer's, each taking its next opening number. No
// holder record of agent "" is written.
//
// The fault it catches is the record keyed by the agent's name alone (agentOf at the entry,
// record.RunningStep.Agent at the opening): b's agent, named "", writes the issue's own record at
// its entry, and its opening is settled on the issue's own record, so the implementer's record,
// which b's agent reads, is never settled.
func TestAnAgentOfARoleWithNoNameEntersOnTheRecordOfItsRolesClaim(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := namedTasks(t,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting},
		keyedTask{id: "b", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting})
	if _, held := agentVersions(t, pool, root.Key, root.Key, claim.Agent(claim.RoleImplementer)); !held {
		t.Fatalf("%s holds no record of the implementer after a's implementer entered, want one", root.Key)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "b")
	if _, held := agentVersions(t, pool, root.Key, root.Key, ""); held {
		t.Fatalf("%s holds a record of agent \"\" after b's implementer entered, want none: b's agent reads the implementer's record", root.Key)
	}

	implementer, reviewer := claim.Agent(claim.RoleImplementer), claim.Agent(claim.RoleReviewer)
	before := map[claim.Agent]int{implementer: openingOf(t, pool, root.Key, implementer), reviewer: openingOf(t, pool, root.Key, reviewer)}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.tellGateMoved(ctx, tx, root.Key, record.DesignStepSpec, "doc-spec", 1, 1, true, nil, nil)
	})
	if _, held := agentVersions(t, pool, root.Key, root.Key, ""); held {
		t.Fatalf("%s holds a record of agent \"\" after the gate's opening, want none: b's step settles the opening on the implementer's record", root.Key)
	}
	for agent, was := range before {
		if now := openingOf(t, pool, root.Key, agent); now <= was {
			t.Fatalf("the %s's record of %s holds opening %d after the gate's opening, want above %d: its open step settles the opening there", agent, root.Key, now, was)
		}
	}
}

// A fresh agent's record starts from the record of the agent of its task's step that ran last
// before it (baselineTold's BeforeOf), and that record is the record of the claim that step ran on,
// so an agent of a role with no name stands for the record of its role's claim, never the issue's
// own. Tasks a and b are each `implementer reviewer`, a's agents named for their roles and b's with
// none (record.NameAgents). a's implementer passes and a's review is approved, so b's implementer
// runs on the implementer's claim. The implementer's record then stands at spec 3 and the issue's
// own record at spec 1, and the reviewer's record is gone, so the reviewer's entry for b's review
// is a fresh agent's. b's implementer passes: b's reviewer enters, and its record starts from the
// implementer's, at spec 3, the record of the step that ran before it on task b.
//
// The fault it catches is the agent before read by its name alone (agentOf): b's implementer,
// named "", reads as the issue's own record, and b's reviewer's record starts from it, at spec 1.
func TestAFreshAgentStartsFromTheRecordOfTheClaimTheStepBeforeItRanOn(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := namedTasks(t,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting},
		keyedTask{id: "b", steps: []string{"implementer", "reviewer"}, state: record.TaskWaiting})
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(1), record.StepWaitNone)

	seedAgentTold(t, pool, root.Key, record.AudienceHolder, claim.Agent(claim.RoleImplementer), map[record.DesignStep]int{record.DesignStepSpec: 3})
	seedTold(t, pool, root.Key, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 1})
	if _, err := pool.Exec(t.Context(), `delete from design_news_told where issue = $1 and audience = 'holder' and agent = $2`,
		root.Key, string(claim.RoleReviewer)); err != nil {
		t.Fatalf("delete the reviewer's record of %s: %v", root.Key, err)
	}

	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), record.StepWaitNone)
	want := map[record.DesignStep]int{record.DesignStepSpec: 3}
	if got, held := agentVersions(t, pool, root.Key, root.Key, claim.Agent(claim.RoleReviewer)); !held || !reflect.DeepEqual(got, want) {
		t.Fatalf("the reviewer's record of %s after b's reviewer entered = %v (held %t), want %v: it starts from the implementer's record, b's step before it",
			root.Key, got, held, want)
	}
}

// openingOf is the number of the last settlement of the gate's opening on the holder record of
// agent of key, its own tree's root (record.DesignTold.Opening), failing the test where key holds no
// record of agent.
func openingOf(t *testing.T, pool *pgxpool.Pool, key string, agent claim.Agent) int {
	t.Helper()
	opening, held := 0, false
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().TreeTold(t.Context(), tx, key)
		for _, row := range rows {
			if row.Issue == key && row.Audience == record.AudienceHolder && row.Agent == agent {
				opening, held = row.Opening, true
			}
		}
		return err
	})
	if !held {
		t.Fatalf("%s holds no record of agent %q", key, agent)
	}
	return opening
}
