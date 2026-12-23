package api

import (
	"encoding/json"
	"testing"
)

// dispatchCredentialServed is the `dispatchCredential` of a state body, as the plugin's reader sees
// it, and whether the key is on the wire at all.
func dispatchCredentialServed(t *testing.T, body []byte) (map[string]any, bool) {
	t.Helper()
	raw, carried := keysOf(t, body)["dispatchCredential"]
	if !carried {
		return nil, false
	}
	var credential map[string]any
	if err := json.Unmarshal(raw, &credential); err != nil {
		t.Fatalf("the state's dispatchCredential %s is not an object: %v", raw, err)
	}
	return credential, true
}

// The state route serves the daemon's Dispatch credential under dispatch_token_broker: the session
// its own calls run under and the two counts a deployment reads before it removes
// dispatch_token_transition_file, the time of the last transition launch null before the first.
func TestTheStateServesTheDaemonsDispatchCredential(t *testing.T) {
	t.Parallel()
	body := stateFrom(t, populatedState(t), "192.0.2.1:41000", podClaims(DaemonAPIVersion()))
	credential, carried := dispatchCredentialServed(t, body)
	want := map[string]any{
		"session": "legion-daemon:LEGION", "transitionLaunches": float64(2),
		"lastTransitionLaunchAt": "2126-09-22T09:17:03Z", "liveLaunchesWithDispatchToken": float64(3),
		"liveLaunchesComplete": true,
	}
	if !carried || len(credential) != len(want) {
		t.Fatalf("the state %s carries dispatchCredential %v (carried %v), want %v", body, credential, carried, want)
	}
	for key, value := range want {
		if credential[key] != value {
			t.Errorf("dispatchCredential.%s = %v, want %v", key, credential[key], value)
		}
	}

	state := populatedState(t)
	none := *state.DispatchCredential
	none.TransitionLaunches, none.LastTransitionLaunchAt = 0, nil
	state.DispatchCredential = &none
	credential, _ = dispatchCredentialServed(t, stateFrom(t, state, "192.0.2.1:41000", podClaims(DaemonAPIVersion())))
	if at, written := credential["lastTransitionLaunchAt"]; !written || at != nil {
		t.Errorf("a daemon that made no transition launch writes lastTransitionLaunchAt = %v (written %v), want null", at, written)
	}

	state.DispatchCredential = nil
	if credential, carried := dispatchCredentialServed(t, stateFrom(t, state, "192.0.2.1:41000", podClaims(DaemonAPIVersion()))); carried {
		t.Errorf("a daemon without the setting serves dispatchCredential %v, want no such key", credential)
	}
}
