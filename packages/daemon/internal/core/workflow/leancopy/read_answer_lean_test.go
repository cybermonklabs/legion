//go:build leancopy

package leancopy_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readAnswerState is a plan of a, passed at head-a, and b, which needs a and waits for its attestation
// at its implementer's step, its own head hb. The ancestry read of hb compares b's input a at head-a,
// and its answer finds head:b and a.
var readAnswerState = workflow.State{Issue: "LEG-7", Tree: "LEG-1", Generation: 1, Attests: true, Tasks: []workflow.Task{
	{ID: "a", Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/implementer",
		Implements: true}}, At: 1, State: workflow.TaskPassed, PassedHead: "head-a"},
	{ID: "b", Line: []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "LEG-7/implementer",
		Implements: true}}, At: 1, State: workflow.TaskRunning, Wait: workflow.WaitAttestation, Needs: []string{"a"},
		PassedHead: "hb", JoinedHead: "hb"},
}}

var (
	readAnswerFound    = map[string]string{record.HeadReadKey("b"): "hb", "a": "head-a"}
	readAnswerCompared = map[string]string{"a": "head-a"}
)

// copyReadAnswer is the task the copy's write of b's read's answer leaves (answeredTask, Fact.lean),
// given the answer, the digest and the compared inputs' value the engine writes.
func copyReadAnswer(t *testing.T) workflow.Task {
	t.Helper()
	var answer []workflow.Input
	for _, key := range slices.Sorted(maps.Keys(readAnswerFound)) {
		answer = append(answer, workflow.Input{Key: key, Head: readAnswerFound[key]})
	}
	b, err := leancopy.ReadAnswer.RoundTrip(leancopy.ReadAnswerWrite, leancopy.EncodeReadAnswer(readAnswerState, "b", answer,
		record.ReadInputsDigest(readAnswerCompared), record.ReadComparedValue(readAnswerCompared)))
	if err != nil {
		t.Fatalf("the copy's write of the read's answer: %v", err)
	}
	task, err := leancopy.DecodeTask(b)
	if err != nil {
		t.Fatalf("decode the task the copy's write leaves: %v", err)
	}
	return task
}

// readAnswerDiff names the first difference between the task the copy's write leaves and the joined
// inputs the engine writes as the loader loads them (workflowcore.LoadedRead), "" where they agree.
func readAnswerDiff(copied workflow.Task, joined map[string]string, task string) string {
	inputs, compared, known := workflowcore.LoadedRead(joined, task)
	if !reflect.DeepEqual(copied.JoinedInputs, inputs) {
		return fmt.Sprintf("JoinedInputs: the copy writes %v, the engine's write loads as %v", copied.JoinedInputs, inputs)
	}
	if copied.ReadComparedKnown != known || !reflect.DeepEqual(copied.ReadCompared, compared) {
		return fmt.Sprintf("ReadCompared: the copy has %v (known %t), the engine's write loads as %v (known %t)",
			copied.ReadCompared, copied.ReadComparedKnown, compared, known)
	}
	return ""
}

// The engine's write of a read's answer (record.ReadAnswered, which the engine's attestationJoined
// writes), loaded as the core's loader loads it (workflowcore.LoadedRead), is the task the copy's write
// leaves: the same joined inputs under the same keys, the digest's and the compared inputs' among them,
// and the same inputs the read compared. A key the engine renames, or one the copy leaves out, fails.
func TestReadAnswerAgreesWithTheCopy(t *testing.T) {
	t.Parallel()
	requireLean(t)
	copied := copyReadAnswer(t)
	joined := record.ReadAnswered(readAnswerFound, "b", readAnswerCompared)
	if diff := readAnswerDiff(copied, joined, "b"); diff != "" {
		t.Fatal(diff)
	}
}

// A digest-only read, as a daemon that reads only the digest writes it (the answer's inputs beside the
// task's own head and the digest), loads as the copy's write names the inputs the read compared: the
// loader's read of it (workflowcore.LoadedRead) is the copy's ReadCompared, known.
func TestDigestOnlyReadLoadsAsTheCopyReadsIt(t *testing.T) {
	t.Parallel()
	requireLean(t)
	copied := copyReadAnswer(t)
	digestOnly := maps.Clone(readAnswerFound)
	digestOnly[record.ReadInputsKey("b")] = record.ReadInputsDigest(readAnswerCompared)
	_, compared, known := workflowcore.LoadedRead(digestOnly, "b")
	if !known || !reflect.DeepEqual(compared, copied.ReadCompared) {
		t.Fatalf("the digest-only read loads as %v (known %t); the copy's write names %v (known %t)",
			compared, known, copied.ReadCompared, copied.ReadComparedKnown)
	}
}

// The copy's read of a digest-only read (Fact.loadedDigestOnly over Fact.foundInputs) is the loader's
// (workflowcore.LoadedRead), for a digest of the inputs the answer found, which the loader names known,
// and for a digest of other inputs, which it leaves unknown. The copy holds the digest test opaque, so
// each case gives it the loader's answer to that test.
func TestDigestOnlyReadLoadsAsTheCopyModelsIt(t *testing.T) {
	t.Parallel()
	requireLean(t)
	for _, c := range []struct {
		name   string
		digest map[string]string
		kind   uint32
		known  bool
	}{
		{"digest of the inputs found", readAnswerCompared, leancopy.ReadDigestOnlyMatch, true},
		{"digest of other inputs", map[string]string{"a": "h-other"}, leancopy.ReadDigestOnlyNoMatch, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			joined := maps.Clone(readAnswerFound)
			joined[record.ReadInputsKey("b")] = record.ReadInputsDigest(c.digest)
			inputs, compared, known := workflowcore.LoadedRead(joined, "b")
			if known != c.known {
				t.Fatalf("the loader reads the digest-only read as known %t, want %t: this case proves nothing", known, c.known)
			}
			s := readAnswerState
			s.Tasks = slices.Clone(readAnswerState.Tasks)
			s.Tasks[1].JoinedInputs = inputs
			b, err := leancopy.ReadAnswer.RoundTrip(c.kind, leancopy.EncodeDigestOnlyRead(s, "b"))
			if err != nil {
				t.Fatalf("the copy's read of the digest-only read: %v", err)
			}
			copied, err := leancopy.DecodeTask(b)
			if err != nil {
				t.Fatalf("decode the task the copy's read leaves: %v", err)
			}
			if copied.ReadComparedKnown != known || !reflect.DeepEqual(copied.ReadCompared, compared) {
				t.Fatalf("the copy reads the digest-only read as %v (known %t); the loader as %v (known %t)",
					copied.ReadCompared, copied.ReadComparedKnown, compared, known)
			}
		})
	}
}

// carriedSettle is the state the store loads for a carried b, which has no run at its place and a
// digest-only read of hb for {a: ha}, while a runs at its step waiting for its attestation, its row
// completed (corerun/workflowcore's TestOneSettleMovesOnACarriedTaskWhoseDigestOnlyReadStands, as its
// runner loaded it), with each task's read loaded as the loader loads it now (workflowcore.LoadedRead).
func carriedSettle(t *testing.T) workflow.State {
	t.Helper()
	raw, err := os.ReadFile("testdata/digest_only_carried_settle.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var s workflow.State
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("decode the carried state: %v", err)
	}
	for i, task := range s.Tasks {
		joined := map[string]string{}
		for _, in := range task.JoinedInputs {
			joined[in.Key] = in.Head
		}
		_, s.Tasks[i].ReadCompared, s.Tasks[i].ReadComparedKnown = workflowcore.LoadedRead(joined, task.ID)
	}
	if len(s.Tasks) != 2 || len(s.Runs) != 0 || !s.Tasks[1].ReadComparedKnown || s.Tasks[0].State != workflow.TaskRunning {
		t.Fatalf("the carried state is not a running a and a carried b with no run whose digest-only read loads known: %+v", s.Tasks)
	}
	return s
}

// The digest-only carried read, Go against the copy: one Settle of the carried state makes a done and
// moves b (a merger with no run) into its merge in both, b's read standing for {a: ha} once the
// settle's first pass makes a passed. b is not returned to its implementer: it moves forward past its
// attesting step rather than back to its implementation step. Go and the copy agree event for event.
func TestDigestOnlyCarriedReadSettlesAsTheCopy(t *testing.T) {
	t.Parallel()
	requireLean(t)
	start := carriedSettle(t)
	var after workflow.State
	d, err := compareWithLean(leancopy.Copy, goWorkflow, start, []workflow.Event{workflow.NewSettle(0)},
		func(_ workflow.State, _ workflow.Event, next workflow.State, _ []workflow.Effect) {
			after = next
		})
	if err != nil {
		t.Fatal(err)
	}
	if d != nil {
		t.Fatalf("Go and the copy settle the carried state differently: %s", d)
	}
	// b's read stood, so the settle moved it into its merge (place past its attesting step), rather than
	// returning it to its implementation step (place 1, Pass raised) as a stale read would.
	if a, b := after.Tasks[0], after.Tasks[1]; a.State != workflow.TaskDone || b.At <= 1 || b.Pass != 0 {
		t.Fatalf("after one Settle a is %s and b stands at place %d (pass %d), %s: want a done and b moved into its merge",
			a.State, b.At, b.Pass, b.State)
	}
}

// Controls of TestReadAnswerAgreesWithTheCopy: a copy whose write leaves out the compared inputs'
// key, and an engine whose write holds the digest alone, each differ.
func TestReadAnswerAgreesWithTheCopy_PlantedFaults(t *testing.T) {
	t.Parallel()
	requireLean(t)
	copied := copyReadAnswer(t)
	joined := record.ReadAnswered(readAnswerFound, "b", readAnswerCompared)
	digestOnlyCopy := copied
	digestOnlyCopy.JoinedInputs = slices.DeleteFunc(slices.Clone(copied.JoinedInputs), func(in workflow.Input) bool {
		return in.Key == record.ReadComparedKey("b")
	})
	if len(digestOnlyCopy.JoinedInputs) == len(copied.JoinedInputs) {
		t.Fatalf("the copy's write holds no %s, so this control proves nothing: %v", record.ReadComparedKey("b"), copied.JoinedInputs)
	}
	if diff := readAnswerDiff(digestOnlyCopy, joined, "b"); diff == "" {
		t.Fatal("the comparison passed a copy whose write leaves out the compared inputs' key")
	}
	digestOnlyEngine := maps.Clone(joined)
	delete(digestOnlyEngine, record.ReadComparedKey("b"))
	if diff := readAnswerDiff(copied, digestOnlyEngine, "b"); diff == "" {
		t.Fatal("the comparison passed an engine whose write holds the digest alone")
	}
}
