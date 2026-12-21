package api

import (
	"testing"
	"time"
)

// The live-launches-complete entry's rows of this package's test tables (entryTestRows): a state
// body whose Dispatch credential carries `liveLaunchesComplete`, and that key carried into
// narrowingState, so the entry's band finds it there and writes its own line.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  liveLaunchesCompleteContract,
		states: func(*testing.T) []State { return []State{liveLaunchesCompleteState()} },
		carry: func(state State) State {
			if state.DispatchCredential != nil {
				credential := *state.DispatchCredential
				complete := true
				credential.LiveLaunchesComplete = &complete
				state.DispatchCredential = &credential
			}
			return state
		},
	})
}

// liveLaunchesCompleteState is a state whose Dispatch credential counts one live launch carrying a
// Dispatch token and says the count is not complete yet.
func liveLaunchesCompleteState() State {
	at := time.Date(2026, 12, 21, 14, 33, 20, 0, time.UTC)
	complete := false
	return State{
		Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 2, FirstBootAt: at, StartedAt: at},
		DispatchCredential: &DispatchCredentialView{Session: "legion-daemon:LEGION", LiveLaunchesWithDispatchToken: 1,
			LiveLaunchesComplete: &complete},
	}
}

// A caller below the live-launches-complete entry did not ask for `liveLaunchesComplete`: its band
// serves that caller the credential without it (withoutLiveLaunchesComplete) and writes the line
// that says so. A caller at the entry's contract, and one stating nothing from no pod, read it as
// the source holds it, and the source is left as it was.
func TestAnOlderContractSeesNoLiveLaunchesComplete(t *testing.T) {
	state := liveLaunchesCompleteState()
	const operator = "192.0.2.1:41000"
	for _, tc := range []struct {
		name    string
		stated  int
		carried bool
	}{
		{name: "a caller stating the contract just below", stated: entryNumber(liveLaunchesCompleteContract) - 1},
		{name: "a caller stating the contract", stated: entryNumber(liveLaunchesCompleteContract), carried: true},
		{name: "a caller in no pod stating nothing", carried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, narrowings := stateNarrowedStating(t, state, operator, podClaims(DaemonAPIVersion()), tc.stated)
			credential, served := dispatchCredentialServed(t, body)
			if !served {
				t.Fatalf("the state %s carries no dispatchCredential, want it with or without liveLaunchesComplete", body)
			}
			complete, carried := credential["liveLaunchesComplete"]
			if carried != tc.carried || (carried && complete != false) {
				t.Errorf("dispatchCredential.liveLaunchesComplete = %v (carried %v), want carried %v and false where carried",
					complete, carried, tc.carried)
			}
			said := false
			for _, line := range narrowings {
				said = said || line.Dropped == "dispatchCredential.liveLaunchesComplete"
			}
			if said == tc.carried {
				t.Errorf("a line saying liveLaunchesComplete was dropped is written = %v, want %v: %+v", said, !tc.carried, narrowings)
			}
		})
	}
	if got := state.DispatchCredential.LiveLaunchesComplete; got == nil || *got {
		t.Errorf("the source credential's liveLaunchesComplete is %v, want false left as it was", got)
	}
}
