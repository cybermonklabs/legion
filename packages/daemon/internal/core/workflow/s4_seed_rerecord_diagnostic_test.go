package workflow

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

func TestRerecordS4SeedOutputs(t *testing.T) {
	for _, seed := range []int{1797853764, 1797854307} {
		raw, err := os.ReadFile(fmt.Sprintf("leancopy/testdata/s4_seed_%d.json", seed))
		if err != nil {
			t.Fatal(err)
		}
		var input struct {
			Before State
			Event  Event
		}
		if err := json.Unmarshal(raw, &input); err != nil {
			t.Fatal(err)
		}
		if len(input.Before.Tasks) == 0 || input.Event.Kind == "" {
			t.Fatalf("seed %d has no input task or event", seed)
		}
		after, effects := Step(input.Before, input.Event)
		out, err := json.Marshal(struct {
			After   State
			Effects []Effect
		}{after, effects})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("RERECORDED_S4_SEED %d %s", seed, out)
	}
}
