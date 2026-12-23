package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A daemon upgraded over a record whose answered ancestry read holds its digest alone, as a release
// before the compared inputs were stored beside the digest wrote it, judges that read through its
// loader. The older plan: a implements, and its own tester attests it; b implements and needs a;
// c uses an externally prepared pull request to test b. So b's read finds a and its step 2
// attestation at a's head. The walk waits until b's read is answered and none is queued, so the
// old read cannot write its answer again. It stops the daemon, rewrites b's stored read without
// the compared inputs, reads that row back, then boots the daemon and walks to the end.
//   - The digest of the inputs the read found (a and its attestation at a's head): the loader takes
//     the read as known for those inputs, which are the inputs b needs, so b finishes with no fresh
//     read; its stored read is left as the earlier release wrote it.
//   - The digest of other inputs (a stored digest that does not match what the read found): the
//     loader does not take the read as known, so the daemon asks a fresh read of b's head, whose
//     answer stores the compared inputs beside their digest, and b finishes after it.
//
// Control: the loader takes every digest-only read as known with the inputs it found
// (record.ReadCompared's digest test dropped); the second case then finishes b on the stale read
// with no fresh read, and its assertion fails.
func TestAnUpgradedDaemonJudgesAReadThatHoldsItsDigestAlone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		others bool
	}{
		{"the digest of the inputs the read found", false},
		{"the digest of other inputs", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false)
			r.seedLegacyTasksPlan(tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"b": {"a"}, "c": {"b"}},
				steps: map[string]string{"a": "implementer tester", "b": "implementer", "c": "tester"}})
			r.openGate(phase.Implementing)
			r.walkOn(func() bool { return r.took("b", phase.Implementing) == 1 })
			compared, digestKey := record.ReadComparedKey("b"), record.ReadInputsKey("b")
			generation := r.planGeneration()
			var answered map[string]string
			testwait.Eventually(r.t, "b's answered read stored with its compared inputs, and no read of b queued", func() bool {
				answered = r.joinedInputsOf("b", generation)
				if _, ok := answered[compared]; !ok {
					return false
				}
				return !r.readQueued("b", generation)
			})
			found := map[string]string{}
			for key, head := range answered {
				if key != record.HeadReadKey("b") && key != digestKey && key != compared {
					found[key] = head
				}
			}
			attestation := "attestation:a:a:2" // a's attestation by its own tester, at step 2
			if len(found) != 2 || found["a"] == "" || found[attestation] != found["a"] || answered[digestKey] != record.ReadInputsDigest(found) {
				t.Fatalf("b's answered read is not one of a and its attestation at a's head, under its digest: %v", answered)
			}
			digest := record.ReadInputsDigest(found)
			if c.others {
				digest = record.ReadInputsDigest(map[string]string{"a": "0000000000000000000000000000000000000000"})
			}
			// The daemon is stopped while its record is rewritten, so nothing of its own reads or
			// writes b's read between the rewrite and the boot.
			r.d.stop()
			rebindHeldPorts(r.t, &r.cfg)
			r.exec(`update plan_tasks set joined_inputs = (joined_inputs - $4::text) || jsonb_build_object($5::text, $6::text)
				where issue = $1 and generation = $2 and task = $3`, r.key, int64(generation), "b", compared, digestKey, digest)
			stopped := r.joinedInputsOf("b", generation)
			if _, held := stopped[compared]; held || stopped[digestKey] != digest {
				t.Fatalf("the stopped daemon's record holds b's read as %v, want its digest %s and no %s", stopped, digest, compared)
			}
			t.Logf("b's read as an earlier release wrote it: %v", stopped)
			r.boot()
			for _, agent := range r.claims {
				agent.reconnect()
			}
			for !r.done {
				agent, step := r.nextStep("the next step after the restart")
				if step.task == "c" && step.phase == string(phase.Testing) {
					r.prepareLegacyTask(agent, step, r.lasts["b"])
				}
				r.workStep(agent, step)
			}
			if states := r.taskStates(); states["a"] != record.TaskDone || states["b"] != record.TaskDone || states["c"] != record.TaskDone {
				t.Fatalf("the walk ended with the tasks %v, want each done", states)
			}
			after := r.joinedInputsOf("b", generation)
			t.Logf("b's read after the walk: %v", after)
			if !c.others {
				if _, held := after[compared]; held || after[digestKey] != digest {
					t.Errorf("b's read that stood for the inputs it found was read again: %v", after)
				}
				return
			}
			if after[digestKey] != record.ReadInputsDigest(found) || after[compared] != record.ReadComparedValue(found) {
				t.Errorf("b finished on a read whose digest named other inputs, with no fresh read of its head: %v, want its digest %s and compared inputs %s",
					after, record.ReadInputsDigest(found), record.ReadComparedValue(found))
			}
		})
	}
}

// planGeneration is the generation of the issue's plan the store holds, the one joinedInputsOf reads.
func (r *tasksRig) planGeneration() uint64 {
	r.t.Helper()
	var generation uint64
	if err := r.st.Pool().QueryRow(context.Background(),
		`select max(generation) from plan_tasks where issue = $1`, r.key).Scan(&generation); err != nil {
		r.t.Fatalf("read the plan generation of %s: %v", r.key, err)
	}
	return generation
}

// joinedInputsOf is the joined inputs of task the store holds for the issue's plan of generation.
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

// readQueued says whether the outbox holds an ancestry read of task of the issue's plan of
// generation, whatever its attempt, position or entry: the rows record.Postgres.TaskAttestationReadQueued
// asks about, which answer a read by writing the task's joined inputs.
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
