package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

const operatorLocatorPod = "5d7e2b19-0c4a-4e8f-b6d2-91f3a8c47e05"

func operatorLocatorKeys(t *testing.T, label string, claim json.RawMessage) (repository, outside, prepared bool) {
	t.Helper()
	var view struct {
		Locator *struct {
			OutsideTask *json.RawMessage `json:"outsideTask"`
			PreparedOn  *json.RawMessage `json:"preparedOn"`
			Sandbox     *struct {
				TaskRepository *json.RawMessage `json:"taskRepository"`
			} `json:"sandbox"`
		} `json:"locator"`
	}
	if err := json.Unmarshal(claim, &view); err != nil {
		t.Fatalf("%s: decode the claim: %v; body %s", label, err, claim)
	}
	if view.Locator == nil || view.Locator.Sandbox == nil {
		t.Fatalf("%s: the claim carries no sandbox locator: %s", label, claim)
	}
	return view.Locator.Sandbox.TaskRepository != nil, view.Locator.OutsideTask != nil, view.Locator.PreparedOn != nil
}

func TestTheOperatorClaimRoutesServeALocatorKeyOnlyToACallerThatReadsIt(t *testing.T) {
	t.Parallel()
	for _, reader := range []struct {
		name                          string
		contract                      string
		repository, outside, prepared bool
	}{
		{name: "a caller that states no contract"},
		{name: "a caller below the task repository entry", contract: strconv.Itoa(entryNumber(locatorTaskRepositoryContract) - 1)},
		{name: "a caller below the outside task entry", contract: strconv.Itoa(entryNumber(locatorOutsideTaskContract) - 1), repository: true},
		{name: "a caller below the prepared start entry", contract: strconv.Itoa(entryNumber(locatorPreparedOnContract) - 1), repository: true, outside: true},
		{name: "a caller at the prepared start entry", contract: strconv.Itoa(entryNumber(locatorPreparedOnContract)), repository: true, outside: true, prepared: true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.runtime.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
				Runtime: runtime.RuntimeSandbox, Claim: architectToken, Incarnation: runtime.SandboxIncarnation(operatorLocatorPod, 1),
				OutsideTask: true,
				PreparedOn:  &runtime.LauncherConnection{LauncherID: operatorLocatorPod, ConnectionID: "connection-1"},
				Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-legion-208", PodUID: operatorLocatorPod,
					Container: runtime.IssuePodContainer, Generation: 1, TaskRepository: "acme/widgets"},
			}})
			header := http.Header{"Authorization": {"Bearer " + testOperatorToken}}
			if reader.contract != "" {
				header.Set(pluginContractHeader, reader.contract)
			}
			const route = "/legion/v1/operator/claims"
			spawned := h.request(http.MethodPost, route, spawnBody(), header)
			if spawned.Code != http.StatusCreated {
				t.Fatalf("spawn = %d; body %s", spawned.Code, spawned.Body)
			}
			listed := h.request(http.MethodGet, route, nil, header)
			if listed.Code != http.StatusOK {
				t.Fatalf("list = %d; body %s", listed.Code, listed.Body)
			}
			var list struct {
				Claims []json.RawMessage `json:"claims"`
			}
			if err := json.Unmarshal(listed.Body.Bytes(), &list); err != nil {
				t.Fatalf("decode the list: %v; body %s", err, listed.Body)
			}
			if len(list.Claims) != 1 {
				t.Fatalf("the list holds %d claims, want the architect alone: %s", len(list.Claims), listed.Body)
			}
			for label, claim := range map[string]json.RawMessage{"the spawn's claim": spawned.Body.Bytes(), "the listed claim": list.Claims[0]} {
				repository, outside, prepared := operatorLocatorKeys(t, label, claim)
				if repository != reader.repository || outside != reader.outside || prepared != reader.prepared {
					t.Errorf("%s served to %s carries taskRepository %t, outsideTask %t and preparedOn %t, want %t, %t and %t: %s",
						label, reader.name, repository, outside, prepared, reader.repository, reader.outside, reader.prepared, claim)
				}
			}
		})
	}
}
