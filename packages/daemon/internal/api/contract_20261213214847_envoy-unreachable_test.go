package api

import (
	"bytes"
	"maps"
	"net/http"
	"testing"
	"time"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  envoyUnreachableContract,
		states: func(t *testing.T) []State { return []State{withEnvoyMarks(populatedState(t))} },
		carry:  withEnvoyMarks,
	})
}

func withEnvoyMarks(state State) State {
	mark := &UnreachableView{Since: time.Date(2026, 11, 12, 15, 45, 0, 0, time.UTC),
		LastSeen: new(time.Date(2026, 11, 12, 15, 44, 0, 0, time.UTC))}
	state.Issues = maps.Clone(state.Issues)
	for key, issue := range state.Issues {
		issue, _ = withEachClaimView(issue, func(view ClaimView) ClaimView {
			view.EnvoyUnreachable = mark
			return view
		})
		state.Issues[key] = issue
	}
	if state.ControllerLocator != nil {
		locator := *state.ControllerLocator
		locator.EnvoyUnreachable = mark
		state.ControllerLocator = &locator
	}
	return state
}

func TestAnOlderContractSeesNoEnvoyUnreachable(t *testing.T) {
	state := withEnvoyMarks(populatedState(t))
	for _, row := range []struct {
		contract int
		marked   bool
	}{
		{entryNumber(envoyUnreachableContract) - 1, false},
		{entryNumber(envoyUnreachableContract), true},
	} {
		handler := stateServer(t, state, nil)
		for _, target := range []string{"/legion/v1/state", "/legion/v1/issues/LEGION-208/record"} {
			rec := asked(t, handler, "192.0.2.1:41000", target, row.contract)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s = %d: %s", target, rec.Code, rec.Body)
			}
			if got := bytes.Contains(rec.Body.Bytes(), []byte(`"envoyUnreachable"`)); got != row.marked {
				t.Fatalf("%s at %d marked %t, want %t: %s", target, row.contract, got, row.marked, rec.Body)
			}
		}
	}
	if state.ControllerLocator == nil || state.ControllerLocator.EnvoyUnreachable == nil {
		t.Fatal("narrowing mutated source controller locator")
	}
	if state.Issues["LEGION-208"].Architect.EnvoyUnreachable == nil {
		t.Fatal("narrowing mutated source architect")
	}
}
