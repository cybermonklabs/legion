package api

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The numbers of the numbered entries are written where every reader with no Go toolchain reads
// them: `released-contracts.json`, a JSON list of SupportedContracts' frozen list
// (frozenContracts), the numbered entries from ServingFloor up, in strictly ascending order. Its
// greatest number is L, to which `scripts/daemon-contract.sh`, `daemonContract()` of
// packages/contracts and `legion-pins` add the count of entry fixtures to read a commit's
// contract, and each of them refuses a file of another form. The list never moves, so neither
// does the file; a new entry changes neither.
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

// The closed set of causes a claim can fail under is two hand-kept lists — the constants of
// `supervise.FailureCause` and the `LEGION_FAILURE_CAUSES` enum of
// `packages/contracts/src/legion-api.ts`, which `failure.cause` and `pendingCause` are read
// through — and a word added to the Go list alone would make every strict plugin refuse the
// whole state body. So the Go roster is written where the contracts suite reads it, as the
// numbered contracts above are: this golden, which `legion-api.test.ts` holds equal to that enum,
// word for word and in order. A cause added to supervise leaves this fixture stale, and the
// fixture written again (`go test ./internal/api/ -update`) then fails the contracts case until
// the enum names the word too.
//
// The eight words are written out here beside it, so a constant renamed on the Go side — which
// would otherwise rewrite the fixture with nobody reading the diff — fails here by its own name.
func TestFailureCausesGolden(t *testing.T) {
	t.Parallel()
	want := []supervise.FailureCause{"launch_refused", "died", "never_registered", "stale_plugin",
		"prompt_retires_exhausted", "provider_error", "cyber_policy", "assigned_head_moved", "unrecorded"}
	if !slices.Equal(supervise.FailureCauses, want) {
		t.Fatalf("supervise.FailureCauses = %q, want the wire words %q", supervise.FailureCauses, want)
	}
	golden(t, "failure-causes.json", map[string][]supervise.FailureCause{"causes": supervise.FailureCauses})
}
