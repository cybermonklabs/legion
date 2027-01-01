package api

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: keptVolumeLimitContract,
		carry: withKeptVolumesCarried,
		states: func(*testing.T) []State {
			return []State{{KeptVolumes: &KeptVolumesView{Claims: 3, Limit: new(3), Refusals: 1}}}
		},
	})
}

func withKeptVolumesCarried(state State) State {
	state.KeptVolumes = &KeptVolumesView{Claims: 2, Limit: new(0), Refusals: 4}
	return state
}

func TestKeptVolumesStateContractBoundary(t *testing.T) {
	t.Parallel()
	state := carriedState(t)
	at := entryNumber(keptVolumeLimitContract)
	want, err := json.Marshal(state.KeptVolumes)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != `{"claims":2,"limit":0,"refusals":4}` {
		t.Fatalf("keptVolumes encodes as %s, want a limit of 0 written as 0", want)
	}
	for _, tc := range []struct {
		name   string
		stated int
	}{
		{"at the Dispatch credential", dispatchCredentialContract},
		{"just below the entry", at - 1},
		{"at the entry", at},
		{"current caller with no header or pod", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, lines := stateNarrowedStating(t, state, "192.0.2.1:41000", nil, tc.stated)
			contract := tc.stated
			if contract == 0 {
				contract = DaemonAPIVersion()
			}
			below := contract < at
			served, carried := keysOf(t, body)["keptVolumes"]
			if below && carried {
				t.Errorf("caller at %d was served keptVolumes %s", contract, served)
			}
			if !below && !bytes.Equal(served, want) {
				t.Errorf("caller at %d was served keptVolumes %s, want %s", contract, served, want)
			}
			said := slices.ContainsFunc(lines, func(line narrowingLine) bool { return line.Dropped == "the project's kept volume count" })
			if said != below {
				t.Errorf("caller at %d was written a line dropping keptVolumes = %v, want %v: %+v", contract, said, below, lines)
			}
			wantNarrowings(t, lines, contract, narrowingsExpected(state, contract))
		})
	}
}

func TestKeptVolumesAreAbsentWhereNoIssuePodKeepsAVolume(t *testing.T) {
	t.Parallel()
	state := carriedState(t)
	state.KeptVolumes = nil
	body, _ := stateNarrowedStating(t, state, "192.0.2.1:41000", nil, 0)
	if served, carried := keysOf(t, body)["keptVolumes"]; carried {
		t.Errorf("a state with no kept volume reading served keptVolumes %s", served)
	}
}
