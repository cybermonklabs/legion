package api_test

import (
	"encoding/json"
	"os"
	"testing"
)

// TestAnAuthenticatedRefusalWritesTheRecordItsListNames declares the same closed
// source members as audit's inventory. The shared declared testdata keeps each
// legacy return site beside its inputs, current mutations, approved row/line/count
// boundary and named native/runtime holder. In particular, credential-values
// endings are joint with their refusal, while shared airlock endings and completed
// reuse cleanup remain independent; denied-200 creation adds no second refusal.
//
// This first-written inventory runs no handler and claims no response, answer-ID,
// persisted-state or typed-event observation. Those assertions, canonical codes
// and HTTP answers need the actual producer at task wire. The OAuth transaction
// member stays in its named leg-2 native test, not the runtime driver. Parsing or
// logging this table is not evidence that any declared member passed.
func TestAnAuthenticatedRefusalWritesTheRecordItsListNames(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../audit/testdata/refusal-source-inventory.json")
	if err != nil {
		t.Fatal(err)
	}
	var inventory struct {
		Members []json.RawMessage `json:"members"`
	}
	if err := json.Unmarshal(raw, &inventory); err != nil {
		t.Fatal(err)
	}
	for _, member := range inventory.Members {
		t.Logf("Declared source member, not executed: %s", member)
	}
	t.Skip("task wire: INFRA-8586's canonical cipherwire.Code declarations and emitter are missing; real-handler refusal/answer-ID/state/typed-event assertions and canonical HTTP coverage are not executed by this declared source inventory")
}
