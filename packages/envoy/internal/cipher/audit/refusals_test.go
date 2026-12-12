package audit

import (
	"encoding/json"
	"os"
	"testing"
)

// TestEveryRefusalCodeIsInTheList declares the current source members before the
// refusal behavior changes. The shared testdata file records routes, legacy error
// families, stages, call sites, inputs, current writes, required records and their
// native/runtime holders. It is declared data, not captured output or a second
// code registry. Sharing it with the API inventory keeps the two member lists
// identical without importing the store, request machine or database into audit.
//
// There is deliberately no assertion that this copied source snapshot exhausts
// canonical codes or proves behavior. Task wire must reconcile it against the
// actual canonical producer and bind each reachable route/stage to its holder.
// A skipped inventory is not a passing execution of any declared member.
func TestEveryRefusalCodeIsInTheList(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/refusal-source-inventory.json")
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
	t.Skip("task wire: INFRA-8586's canonical cipherwire.Code declarations and emitter are missing; canonical code/route/stage reconciliation and behavioral coverage are not verified by this declared source inventory")
}
