package api

import (
	"testing"
	"time"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  liveLaunchesCompleteContract,
		states: func(*testing.T) []State { return []State{liveLaunchesCompleteState()} },
	})
}

func liveLaunchesCompleteState() State {
	at := time.Date(2026, 12, 21, 14, 33, 20, 0, time.UTC)
	complete := false
	return State{
		Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 2, FirstBootAt: at, StartedAt: at},
		DispatchCredential: &DispatchCredentialView{Session: "legion-daemon:LEGION", LiveLaunchesWithDispatchToken: 1,
			LiveLaunchesComplete: &complete},
	}
}

func TestAnOlderContractSeesNoLiveLaunchesComplete(t *testing.T) {
	t.Parallel()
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
