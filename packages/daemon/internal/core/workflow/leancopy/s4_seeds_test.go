package leancopy_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// s4Seeds are seeds the time-seeded comparison found on the TREE lane's stack (RunningParentLander), each INFRA-3570 S4
// parity: 1797853764, where the settle's round runs the owner's sign-off pass first, so s's retro is owed and d waits
// for its agent; and 1797854307, where the entry into an acceptance clears the completion of an earlier visit (enter's
// visit guard). That lane's generator is not this tree's, so each seed is held as its recorded step,
// testdata/s4_seed_<seed>.json: the state before it and its event as that lane recorded them, and Go's answer to them on
// this tree, the state after and the effects, each as encoding/json wrote it. Go must still give that answer
// (recordedS4Seed, in every build), and the copy must agree with Go on the step (TestS4SeedsAgreeWithLean, with the tag
// leancopy).
var s4Seeds = []uint64{1797853764, 1797854307}

// s4SeedStep is a recorded step of s4Seeds, its answer kept as the encoding the record holds.
type s4SeedStep struct {
	Before  workflow.State
	Event   workflow.Event
	After   json.RawMessage
	Effects json.RawMessage
}

// readS4Seed reads seed's recorded step: the state before the event and the event as the TREE lane recorded them, and
// Go's answer to them as this tree's fixture holds it. A record that holds no task or no event proves nothing, and
// fails here rather than compare an empty step.
func readS4Seed(t *testing.T, seed uint64) s4SeedStep {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("testdata/s4_seed_%d.json", seed))
	if err != nil {
		t.Fatal(err)
	}
	var recorded s4SeedStep
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatalf("seed %d: decode the recorded step: %v", seed, err)
	}
	if len(recorded.Before.Tasks) == 0 || recorded.Event.Kind == "" {
		t.Fatalf("seed %d: the recorded step holds no task or no event: this case proves nothing", seed)
	}
	return recorded
}

// recordedS4Seed reads seed's recorded step (readS4Seed) and holds Go's Step to its answer: Step's state after the
// event and its effects, as encoding/json encodes them, are the recorded after and effects, compacted, byte for byte.
// So a change of Go's answer on the seed fails here, whether or not the copy changes with it; where the change is
// meant, the fixture's after and effects are rewritten as Step's encodings, its before and event kept.
// TestS4SeedsKeepTheirRecordedAnswer is its one caller: it runs in every build, the tagged ones included.
func recordedS4Seed(t *testing.T, seed uint64) {
	t.Helper()
	recorded := readS4Seed(t, seed)
	after, effects := workflow.Step(recorded.Before, recorded.Event)
	for _, answer := range []struct {
		name     string
		got      any
		recorded json.RawMessage
	}{{"after", after, recorded.After}, {"effects", effects, recorded.Effects}} {
		got, err := json.Marshal(answer.got)
		if err != nil {
			t.Fatalf("seed %d: encode Go's %s: %v", seed, answer.name, err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, answer.recorded); err != nil {
			t.Fatalf("seed %d: the recorded step's %s: %v", seed, answer.name, err)
		}
		if want := compact.Bytes(); !bytes.Equal(got, want) {
			at := 0
			for at < len(got) && at < len(want) && got[at] == want[at] {
				at++
			}
			t.Errorf("seed %d: Go's %s differs from the recorded one from byte %d: Go has …%s…, the record …%s…", seed,
				answer.name, at, got[max(at-60, 0):min(at+60, len(got))], want[max(at-60, 0):min(at+60, len(want))])
		}
	}
}

// TestS4SeedsKeepTheirRecordedAnswer holds Go to each seed's recorded answer. This file has no build tag, so it runs in
// every build, a plain `go test` included, where the comparison with the copy needs the tag leancopy and its archive.
func TestS4SeedsKeepTheirRecordedAnswer(t *testing.T) {
	t.Parallel()
	for _, seed := range s4Seeds {
		recordedS4Seed(t, seed)
	}
}
