package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// startsSince is every start of key's outbox newer than mark (lastOutboxID), oldest first: the
// starts a write after mark queued. A start written over its task's start that no delivery ran is
// among them, since it is a row of its own (record.Postgres.EnqueueStart), while the starts of its
// role (startClaims) name its agent no more often than before.
func startsSince(t *testing.T, pool *pgxpool.Pool, key string, mark int64) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, request := range supervisesSince(t, pool, key, mark) {
		if request.Op == "start" {
			starts = append(starts, request)
		}
	}
	return starts
}

// seedAToE writes the plan of root, standing at admitted with its admission slot: tasks a to e of
// one step each, each step its own agent's, where c needs b, d needs a and c, and e needs d, so e
// is the task that merges, each waiting. Its first step then starts a and b.
func seedAToE(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"d"}, state: record.TaskWaiting})
}

// keyed is the plan_task block of task id as a version gives it: "Do <id>." with text added, its
// steps as words, `role` or `role:key`, and needs.
func keyed(t *testing.T, id, text string, words []string, needs ...string) plan.Task {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(words, " "))
	if err != nil {
		t.Fatalf("the steps %v: %v", words, err)
	}
	return plan.Task{ID: id, Text: "Do " + id + "." + text, Needs: needs, Steps: steps}
}

// stepWords is the stored steps of task of key's plan at its generation, each `role:key`.
func stepWords(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string) []string {
	t.Helper()
	stored := planStandingOf(t, pool, engine, key, issueOf(t, pool, engine, key).Generation).plan
	var words []string
	for _, step := range stored.Steps[task] {
		words = append(words, step.Role+":"+step.AgentKey)
	}
	return words
}
