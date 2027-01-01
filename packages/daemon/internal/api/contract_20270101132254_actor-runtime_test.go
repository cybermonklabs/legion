package api

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  actorRuntimeContract,
		states: func(t *testing.T) []State { return []State{actorControllerState(t)} },
	})
}

// actorControllerState is the populated state of a daemon whose controller runs in an Agent
// Substrate actor.
func actorControllerState(t *testing.T) State {
	t.Helper()
	return withControllerRuntime(populatedState(t), config.RuntimeActors)
}

func withControllerRuntime(state State, runtime string) State {
	state.ControllerLocator = &ControllerLocator{Runtime: runtime, External: true, SessionID: "ses_controller_actor",
		RegisteredAt: time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC), PluginContract: ServingFloor}
	return state
}

// controllerRuntimeServed reads the runtime of the controller locator a state body carries, and
// whether it carries a locator at all.
func controllerRuntimeServed(t *testing.T, body []byte) (string, bool) {
	t.Helper()
	var state struct {
		ControllerLocator *struct {
			Runtime string `json:"runtime"`
		} `json:"controllerLocator"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	if state.ControllerLocator == nil {
		return "", false
	}
	return state.ControllerLocator.Runtime, true
}

// A caller below the actor-runtime entry is served the controller locator of a tmux or Kubernetes
// controller as it stands: the entry's strip takes the locator of an actor's controller alone.
//
// Control: make the strip take every locator, whatever its runtime, and the caller below is served
// no locator here.
func TestACallerBelowTheActorRuntimeEntryKeepsAnOlderControllerLocator(t *testing.T) {
	t.Parallel()
	for _, runtime := range []string{"tmux", "kubernetes"} {
		logs := &bytes.Buffer{}
		handler := shapedServer(t, withControllerRuntime(populatedState(t), runtime), nil, logs)
		for _, contract := range []int{ServingFloor, entryNumber(actorRuntimeContract) - 1, DaemonAPIVersion()} {
			served, carried := controllerRuntimeServed(t, stateStating(t, handler, "192.0.2.1:41000", contract))
			if !carried || served != runtime {
				t.Errorf("a caller at %d is served the controller locator of a %s controller as %q (carried %v), want it as it stands",
					contract, runtime, served, carried)
			}
		}
		if logs.Len() != 0 {
			t.Errorf("the callers logged %s, want no line", logs)
		}
	}
}
