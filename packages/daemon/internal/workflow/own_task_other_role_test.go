package workflow

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func retriedBy(t *testing.T, starts []record.SuperviseRequest, key string, agent claim.Agent, number string) bool {
	t.Helper()
	token := agentClaim(t, key, agent)
	return slices.ContainsFunc(starts, func(start record.SuperviseRequest) bool {
		return startClaim(t, key, start) == token && start.ResendEntry && strings.Contains(start.Task, " Pull request: sjawhar/legion#"+number+".")
	})
}

func otherRoleIssue(t *testing.T, pool *pgxpool.Pool, at phase.Phase) *Engine {
	t.Helper()
	root := stepRoot(t, pool, at)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskWaiting})
	step := 1
	if at == phase.Testing {
		step = 2
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, task)); err != nil {
				return err
			}
		}
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "b"), stepPlace(step), record.TaskRunning)
	})
	for _, row := range []struct {
		number       int
		branch, head string
	}{{42, claim.IssueBranch(root.Key), ownTaskHeadA}, {45, "legion/LEGION-208.b", ownTaskHeadB}} {
		pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: row.number, Branch: row.branch,
			Base: "main", HeadSHA: row.head, ConflictingHead: row.head, Failing: []string{}}
		seedPR(t, pool, pr)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutConflictNotice(t.Context(), tx, root.Key, pr.Repo, row.number, otherRoleNotice(t, at, row.head))
		})
	}
	for i, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester}[:step] {
		place := record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: i + 1}
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: role, Claim: agentClaim(t, root.Key, claim.Agent(role)), StepTask: "b", StepPlace: i + 1})
		seedRunAt(t, pool, root.Key, root.Generation, place, agentClaim(t, root.Key, claim.Agent(role)), record.RunEntry{Entry: 1}, stepClock, i+1 == step)
	}
	standAsRows(t, pool, root.Key)
	return returnEngine()
}

func otherRoleNotice(t *testing.T, at phase.Phase, head string) record.ConflictNoticeState {
	t.Helper()
	return record.ConflictNoticeState{Head: head, Generation: 1, Phase: at, Owner: agentClaim(t, "LEGION-208", claim.Agent(recordtest.LineRole(at))),
		Delivered: true, SentLaunch: 1}
}

func b45Notice(launch uint64) record.ConflictDelivery {
	return record.ConflictDelivery{Generation: 1, Phase: phase.Implementing, Repo: "sjawhar/legion", Number: 45, Head: ownTaskHeadB,
		SentLaunch: launch}
}

func conflictDeliveries(t *testing.T, pool *pgxpool.Pool) []record.ConflictDelivery {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = $1 and issue = 'LEGION-208'
		and payload->'conflict' is not null order by id`, string(record.OutboxKindRoleMessage))
	if err != nil {
		t.Fatalf("read the conflict notices of LEGION-208: %v", err)
	}
	defer rows.Close()
	deliveries := []record.ConflictDelivery{}
	for rows.Next() {
		var payload []byte
		var row record.RoleMessage
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &row); err != nil {
			t.Fatal(err)
		}
		deliveries = append(deliveries, *row.Conflict)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return deliveries
}

func TestARetryOfATaskOfAnotherRoleIsToldItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"b", "a"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, task)); err != nil {
				return err
			}
		}
		return nil
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})
	token := agentClaim(t, root.Key, "reviewer")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: token, StepTask: "b", StepPlace: 1})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1}, token,
		record.RunEntry{Entry: 1}, stepClock, true)
	standAsRows(t, pool, root.Key)
	apply := applyFacts(t, pool, engine)

	beforeA, beforeB := keptOf(t, pool, engine, "a"), keptOf(t, pool, engine, "b")
	if beforeA.state != record.TaskRunning || beforeB.state != record.TaskRunning || beforeB.entry != 1 {
		t.Fatalf("premise: a = %+v and b = %+v, want both running with b on entry 1", beforeA, beforeB)
	}
	mustTake(t, "the operator's retry of b's reviewer", apply("retry-b",
		intake.RestartPhase{Issue: root.Key, Role: claim.RoleReviewer, Claim: token}))

	if a, b := keptOf(t, pool, engine, "a"), keptOf(t, pool, engine, "b"); !reflect.DeepEqual(a, beforeA) || !reflect.DeepEqual(b, beforeB) {
		t.Fatalf("the retry changed the tasks: a = %+v, want %+v; b = %+v, want %+v", a, beforeA, b, beforeB)
	}
	retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing)
	if len(retries) != 1 || retries[0].Entry != 1 || !retriedBy(t, retries, root.Key, "reviewer", "45") ||
		strings.Contains(retries[0].Task, "sjawhar/legion#42") {
		t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want b's entry 1 re-sent, naming its pull request #45 and not #42", root.Key, retries)
	}
	assertStartOf(t, retries[0], "b")
}
