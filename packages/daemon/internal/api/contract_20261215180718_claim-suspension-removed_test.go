package api

import (
	"encoding/json"
	"testing"
)

// A reader below the claim-suspension-removed entry requires `strandedClaims`, so it is served the
// key, always `[]`; a reader at the entry or above it is served no such key. The source's state
// holds no report at all, so what each caller reads is the stand-in and nothing of the state.
func TestClaimSuspensionRemovedContractServesTheStrandedStandInBelowItsEntry(t *testing.T) {
	entry := entryNumber(claimSuspensionRemovedContract)
	handler := stateServer(t, State{}, nil)
	for _, tc := range []struct {
		contract int
		want     string
	}{
		{contract: entry - 1, want: `[]`},
		{contract: entry},
		{contract: DaemonAPIVersion()},
	} {
		var served map[string]json.RawMessage
		if err := json.Unmarshal(stateStating(t, handler, "192.0.2.1:41000", tc.contract), &served); err != nil {
			t.Fatal(err)
		}
		if got := string(served["strandedClaims"]); got != tc.want {
			t.Errorf("contract %d was served strandedClaims %q, want %q", tc.contract, got, tc.want)
		}
	}
}
