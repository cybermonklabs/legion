package daemon

import (
	"context"
	"encoding/json"
)

func (r *tasksRig) planGeneration() uint64 {
	r.t.Helper()
	var generation uint64
	if err := r.st.Pool().QueryRow(context.Background(),
		`select max(generation) from plan_tasks where issue = $1`, r.key).Scan(&generation); err != nil {
		r.t.Fatalf("read the plan generation of %s: %v", r.key, err)
	}
	return generation
}

func (r *tasksRig) joinedInputsOf(task string, generation uint64) map[string]string {
	r.t.Helper()
	var encoded []byte
	if err := r.st.Pool().QueryRow(context.Background(),
		`select joined_inputs from plan_tasks where issue = $1 and generation = $2 and task = $3`,
		r.key, int64(generation), task).Scan(&encoded); err != nil {
		r.t.Fatalf("read the joined inputs of task %s of %s: %v", task, r.key, err)
	}
	joined := map[string]string{}
	if err := json.Unmarshal(encoded, &joined); err != nil {
		r.t.Fatalf("decode the joined inputs of task %s of %s: %v", task, r.key, err)
	}
	return joined
}

func (r *tasksRig) readQueued(task string, generation uint64) bool {
	r.t.Helper()
	var queued bool
	if err := r.st.Pool().QueryRow(context.Background(),
		`select exists (select 1 from outbox where issue = $1 and kind = 'task_branch'
			and payload->>'readAttestations' = 'true' and (payload->>'generation')::bigint = $2
			and payload->>'task' = $3)`, r.key, int64(generation), task).Scan(&queued); err != nil {
		r.t.Fatalf("read whether an ancestry read of task %s of %s is queued: %v", task, r.key, err)
	}
	return queued
}
