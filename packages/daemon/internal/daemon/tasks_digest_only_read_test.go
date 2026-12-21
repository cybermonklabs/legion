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
// loader. The plan: a implements; b implements and needs a; c tests b. Once b's own step passed and
// its read was answered, the walk stops the daemon, rewrites b's stored read as such a release
// wrote it (its compared inputs removed), and boots the daemon again; then c's tester passes, which
// makes b's attestation complete.
//   - The digest of the inputs the read found (b's own head and a's): the loader takes the read as
//     known for those inputs, which are the inputs b needs, so b finishes with no fresh read; its
//     stored read is left as the earlier release wrote it.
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
			r.giveTasksPlan(tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"b": {"a"}, "c": {"b"}},
				steps: map[string]string{"a": "implementer", "b": "implementer", "c": "tester"}})
			r.openGate(phase.Implementing)
			r.walkOn(func() bool { return r.took("b", phase.Implementing) == 1 })
			compared := record.ReadComparedKey("b")
			var answered map[string]string
			testwait.Eventually(r.t, "the answer of b's read, stored with its compared inputs", func() bool {
				answered = r.joinedInputsOf("b")
				_, ok := answered[compared]
				return ok
			})
			found := map[string]string{}
			for key, head := range answered {
				if key != record.HeadReadKey("b") && key != record.ReadInputsKey("b") && key != compared {
					found[key] = head
				}
			}
			if len(found) != 1 || found["a"] == "" || answered[record.ReadInputsKey("b")] != record.ReadInputsDigest(found) {
				t.Fatalf("b's answered read is not one of a at a head, under its digest: %v", answered)
			}
			digest := record.ReadInputsDigest(found)
			if c.others {
				digest = record.ReadInputsDigest(map[string]string{"a": "0000000000000000000000000000000000000000"})
			}
			r.exec(`update plan_tasks set joined_inputs = (joined_inputs - $3::text) || jsonb_build_object($4::text, $5::text)
				where issue = $1 and task = $2`, r.key, "b", compared, record.ReadInputsKey("b"), digest)
			r.restartAttestation()
			if stored := r.joinedInputsOf("b"); stored[compared] != "" || stored[record.ReadInputsKey("b")] != digest {
				t.Fatalf("the restarted daemon holds b's read as %v, want its digest %s alone", stored, digest)
			}
			t.Logf("b's read as an earlier release wrote it: %v", r.joinedInputsOf("b"))
			r.walkOn(nil)
			if states := r.taskStates(); states["a"] != record.TaskDone || states["b"] != record.TaskDone || states["c"] != record.TaskDone {
				t.Fatalf("the walk ended with the tasks %v, want each done", states)
			}
			after := r.joinedInputsOf("b")
			t.Logf("b's read after the walk: %v", after)
			if !c.others {
				if after[compared] != "" || after[record.ReadInputsKey("b")] != digest {
					t.Errorf("b's read that stood for the inputs it found was read again: %v", after)
				}
				return
			}
			if after[record.ReadInputsKey("b")] != record.ReadInputsDigest(found) || after[compared] != record.ReadComparedValue(found) {
				t.Errorf("b finished on a read whose digest named other inputs, with no fresh read of its head: %v, want its digest %s and compared inputs %s",
					after, record.ReadInputsDigest(found), record.ReadComparedValue(found))
			}
		})
	}
}

// joinedInputsOf is the joined inputs of task the store holds for the issue's plan.
func (r *tasksRig) joinedInputsOf(task string) map[string]string {
	r.t.Helper()
	var encoded []byte
	if err := r.st.Pool().QueryRow(context.Background(), `select joined_inputs from plan_tasks where issue = $1 and task = $2
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key, task).Scan(&encoded); err != nil {
		r.t.Fatalf("read the joined inputs of task %s of %s: %v", task, r.key, err)
	}
	joined := map[string]string{}
	if err := json.Unmarshal(encoded, &joined); err != nil {
		r.t.Fatalf("decode the joined inputs of task %s of %s: %v", task, r.key, err)
	}
	return joined
}
