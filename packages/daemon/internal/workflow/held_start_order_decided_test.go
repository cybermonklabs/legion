package workflow

import (
	"cmp"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// decidedHeldOrder is the order the workflow core decided the held starts of key's tasks in: each
// task whose step waits for its agent now, by the newest await_agent the core held its start on,
// in the core's order of its waiters (Since, then task, then episode: core/workflow's waitAgent),
// read from the effects of the applies that held them (core_events), not from the record's wait
// rows, which a reload reads.
func decidedHeldOrder(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) []string {
	t.Helper()
	type held struct {
		task  string
		since core.Time
		id    core.EffectID
	}
	byTask := map[string]held{}
	rows, err := pool.Query(t.Context(), `select effects from core_events where subject = $1`, key)
	if err != nil {
		t.Fatalf("read the core's results of %s: %v", key, err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan a core result of %s: %v", key, err)
		}
		var effects []composed.WorkflowEffect
		if err := json.Unmarshal(raw, &effects); err != nil {
			t.Fatalf("decode a core result of %s: %v", key, err)
		}
		for _, f := range effects {
			w := f.Workflow
			if f.Part != composed.PartWorkflow || f.Issue != key || w.Kind != coreworkflow.EffectAwaitAgent {
				continue
			}
			if was, ok := byTask[w.Owe.Task]; !ok || w.ID > was.id {
				byTask[w.Owe.Task] = held{task: w.Owe.Task, since: w.AgentWait.Since, id: w.ID}
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the core's results of %s: %v", key, err)
	}
	tasks := tasksOf(t, pool, engine, key)
	var waiting []held
	for task, h := range byTask {
		if tasks[task].StepWait == record.StepWaitAgent {
			waiting = append(waiting, h)
		}
	}
	slices.SortFunc(waiting, func(a, b held) int {
		return cmp.Or(cmp.Compare(a.since, b.since), cmp.Compare(a.task, b.task), cmp.Compare(a.id, b.id))
	})
	order := make([]string, len(waiting))
	for i, h := range waiting {
		order[i] = h.task
		t.Logf("the core held %s's start on await_agent %d from %s", h.task, h.id, time.UnixMilli(int64(h.since)).UTC().Format(time.RFC3339Nano))
	}
	return order
}
