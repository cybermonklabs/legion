package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  actorRuntimeContract,
		states: func(t *testing.T) []State { return []State{actorControllerState(t), actorArchitectState(t)} },
		carry:  withActorArchitectIssue,
	})
}

// actorArchitectIssue is the key of the issue withActorArchitectIssue adds to the carried state.
const actorArchitectIssue = "LEGION-990"

// withActorArchitectIssue adds to the state an issue whose architect runs in an actor, a copy of its
// first issue with an architect, so that the entry's band has a locator to take.
func withActorArchitectIssue(state State) State {
	for _, key := range slices.Sorted(maps.Keys(state.Issues)) {
		issue, ok := withActorArchitect(state.Issues[key])
		if !ok {
			continue
		}
		issue.Key = actorArchitectIssue
		issues := maps.Clone(state.Issues)
		issues[actorArchitectIssue] = issue
		state.Issues = issues
		return state
	}
	return state
}

// withActorArchitect gives the issue's architect, in its view and in its claims, the locator of a
// claim in an actor; false when the issue has no architect.
func withActorArchitect(issue Issue) (Issue, bool) {
	if issue.Architect == nil {
		return issue, false
	}
	architect := *issue.Architect
	architect.Locator = actorArchitectLocator()
	issue.Architect = &architect
	if issue.Claims != nil {
		claims := maps.Clone(issue.Claims)
		for token, entry := range claims {
			if entry.Role == claim.RoleArchitect {
				entry.Claim.Locator = actorArchitectLocator()
				claims[token] = entry
			}
		}
		issue.Claims = claims
	}
	return issue, true
}

const actorArchitectUID = "8d4f6f1e-2b7a-4c1e-9f3a-5a6b7c8d9e01"

func actorArchitectLocator() *runtime.Locator {
	return &runtime.Locator{
		Runtime: runtime.RuntimeActors, Incarnation: runtime.ActorIncarnation(actorArchitectUID, 1),
		Actor: &runtime.ActorLocator{Atespace: "legion-legion", Name: "legion-208-fmd26l5b", UID: actorArchitectUID, Role: claim.RoleArchitect, RoleGeneration: 1},
	}
}

// actorArchitectState is the populated state with the first issue's architect running in its
// issue's Agent Substrate actor: its claim's locator names the actor, not a pod.
func actorArchitectState(t *testing.T) State {
	t.Helper()
	state := populatedState(t)
	for _, key := range slices.Sorted(maps.Keys(state.Issues)) {
		if issue, ok := withActorArchitect(state.Issues[key]); ok {
			state.Issues[key] = issue
			return state
		}
	}
	t.Fatal("the populated state holds no issue with an architect")
	return state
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

// A caller below the actor-runtime entry is served the state without the locator of a claim that
// runs in an actor, which its schema refuses; a caller at the entry or above is served it whole.
//
// Control: drop the entry's band, and the callers below are served the actor's locator.
func TestACallerBelowTheActorRuntimeEntryIsServedNoActorClaimLocator(t *testing.T) {
	t.Parallel()
	state := actorArchitectState(t)
	key := ""
	for _, at := range slices.Sorted(maps.Keys(state.Issues)) {
		if architect := state.Issues[at].Architect; architect != nil && architect.Locator != nil && architect.Locator.Actor != nil {
			key = at
		}
	}
	handler := shapedServer(t, state, nil, &bytes.Buffer{})
	for _, tc := range []struct {
		contract int
		carried  bool
	}{
		{ServingFloor, false}, {entryNumber(actorRuntimeContract) - 1, false},
		{entryNumber(actorRuntimeContract), true}, {DaemonAPIVersion(), true},
	} {
		var served struct {
			Issues map[string]struct {
				Architect *struct {
					Locator *struct {
						Runtime string `json:"runtime"`
						Actor   *struct {
							UID string `json:"uid"`
						} `json:"actor"`
					} `json:"locator"`
				} `json:"architect"`
			} `json:"issues"`
		}
		body := stateStating(t, handler, "192.0.2.1:41000", tc.contract)
		if err := json.Unmarshal(body, &served); err != nil {
			t.Fatalf("decode the state served at %d: %v", tc.contract, err)
		}
		architect := served.Issues[key].Architect
		if architect == nil {
			t.Fatalf("a caller at %d is served no architect of %s", tc.contract, key)
		}
		locator := architect.Locator
		switch {
		case tc.carried && (locator == nil || locator.Runtime != "actors" || locator.Actor == nil || locator.Actor.UID != actorArchitectUID):
			t.Errorf("a caller at %d is served the architect locator %+v of %s, want the actor locator of UID %s", tc.contract, locator, key, actorArchitectUID)
		case !tc.carried && locator != nil:
			t.Errorf("a caller at %d is served the architect locator %+v of %s, want none: its schema admits no actor locator", tc.contract, locator, key)
		}
	}
}

// The operator's claim routes leave out the locator of a claim in an actor for a caller that states
// no contract or one below the actor-runtime entry, and serve it to a caller at the entry.
//
// Control: operatorClaimLocator without the actor-runtime step serves the locator to every caller.
func TestTheOperatorClaimRoutesLeaveOutAnActorLocatorBelowTheEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		contract string
		carried  bool
	}{
		{"", false}, {strconv.Itoa(ServingFloor), false}, {strconv.Itoa(entryNumber(actorRuntimeContract) - 1), false},
		{strconv.Itoa(entryNumber(actorRuntimeContract)), true},
	} {
		request := httptest.NewRequest(http.MethodGet, "/legion/v1/operator/claims", nil)
		if tc.contract != "" {
			request.Header.Set(pluginContractHeader, tc.contract)
		}
		if got := operatorClaimLocator(request, actorArchitectLocator()); (got != nil) != tc.carried {
			t.Errorf("a caller stating contract %q is served the locator %+v, want it carried %v", tc.contract, got, tc.carried)
		}
	}
}
