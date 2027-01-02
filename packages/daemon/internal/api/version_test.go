package api

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/apifixture"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestReleasedContractsGolden(t *testing.T) {
	t.Parallel()
	if greatest := frozenContracts[len(frozenContracts)-1]; greatest != LastNumberedContract {
		t.Errorf("the frozen list ends at %d, want L (%d)", greatest, LastNumberedContract)
	}
	if !*updateGolden {
		path := apifixture.Path("released-contracts.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s (run `go test ./internal/api/ -update`): %v", path, err)
		}
		var onFile []int
		if err := json.Unmarshal(raw, &onFile); err != nil || onFile == nil {
			t.Fatalf("%s is no JSON list of integers (%v), the one form its readers take", path, err)
		}
		for at := 1; at < len(onFile); at++ {
			if onFile[at] <= onFile[at-1] {
				t.Errorf("%s lists %d after %d: its readers take a list in strictly ascending order", path, onFile[at], onFile[at-1])
			}
		}
	}
	golden(t, "released-contracts.json", frozenContracts)
}

func TestFailureCausesGolden(t *testing.T) {
	t.Parallel()
	want := []supervise.FailureCause{"launch_refused", "died", "never_registered", "stale_plugin",
		"prompt_retires_exhausted", "provider_error", "cyber_policy", "assigned_head_moved", "unrecorded"}
	if !slices.Equal(supervise.FailureCauses, want) {
		t.Fatalf("supervise.FailureCauses = %q, want the wire words %q", supervise.FailureCauses, want)
	}
	golden(t, "failure-causes.json", map[string][]supervise.FailureCause{"causes": supervise.FailureCauses})
}
