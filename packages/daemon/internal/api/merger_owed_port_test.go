package api

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// importBinds writes the task workflow import of issue so that it binds each worker's current
// process to an open step run of its own, as seedImportedHandoffClaim (handoff_test.go) binds one.
// The completion route takes a phase completion only from a claim so bound, and claims/owed names a
// phase only to such a claim (R34, spec.md:277). A test of which phase owed names a positional worker
// seeds this binding first. A later call writes the import again from the workers it names.
func importBinds(t *testing.T, h *harness, issue string, workers ...liveClaim) {
	t.Helper()
	var source store.LegacyTaskSource
	steps := make([]map[string]any, 0, len(workers))
	for i, worker := range workers {
		held, ok := h.supervisor.Machine(worker.token)
		if !ok || held.Claim().Generation == 0 {
			t.Fatalf("%s has no process generation to bind", worker.token)
		}
		c, place := held.Claim(), i+1
		source.Runs = append(source.Runs, store.LegacyTaskRun{Generation: 1, Task: "default", Kind: "step", Place: place, Starts: 2,
			Claim: string(worker.token), Role: string(c.Role), State: "open"})
		source.Claims = append(source.Claims, store.LegacyTaskClaim{Token: string(worker.token), Session: c.Session, Generation: c.Generation})
		steps = append(steps, map[string]any{"id": fmt.Sprintf("retained-%d", place), "generation": 1,
			"legacy_task": "default", "legacy_place": place, "role": string(c.Role)})
	}
	legacy, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Pool().Exec(t.Context(), `
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', gen_random_uuid(), 1, $2::jsonb, $3::jsonb)
		on conflict (issue) do update set tasks = excluded.tasks, legacy = excluded.legacy`, issue, tasks, legacy); err != nil {
		t.Fatalf("bind the workers of %s by its import: %v", issue, err)
	}
}
