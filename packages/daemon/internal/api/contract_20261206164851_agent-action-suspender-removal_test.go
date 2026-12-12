package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The suspender-removal entry (contract_20261206164851_agent-action-suspender-removal.go) adds no
// route, request, answer or key, so it registers no test rows: its fixture's removal of the two key
// paths is read from what the agent actions' fixture bodies are served at the entry's number
// (agentActionBodies), as every entry's fixture is.

// assertRetiredActionField holds one of the agent actions' two retired source rows
// (retiredActionSourcePaths) to the one value the daemon still serves there: bodies, the agent
// actions' fixture bodies, shaped at every contract from the field's arrival up, carry the key at
// every contract below the suspender-removal entry, each with the stand-in `unknown` and no other
// value, which the row admits at that contract; and none of them carries it at the entry or above.
func assertRetiredActionField(t *testing.T, field EnumeratedField, bodies []any) {
	t.Helper()
	removed := entryNumber(agentActionSuspenderRemovalContract)
	arrived := entryNumber(agentActionsContract)
	asked := 0
	for _, contract := range SupportedContracts() {
		if contract < arrived {
			continue
		}
		var values []any
		for _, body := range bodies {
			shaped, _ := shapeAnswer(AnswerAgentAction, body, contract, contract)
			encoded, err := json.Marshal(shaped)
			if err != nil {
				t.Fatalf("marshal the agent action %+v at %d: %v", body, contract, err)
			}
			var served map[string]any
			if err := json.Unmarshal(encoded, &served); err != nil {
				t.Fatalf("read the agent action back: %v", err)
			}
			if value, carried := served[field.KeyPath]; carried {
				values = append(values, value)
			}
		}
		if contract >= removed {
			if len(values) != 0 {
				t.Errorf("contract %d, at or above the suspender-removal entry %d: the agent actions carry `%s` %v, want no body to carry it",
					contract, removed, field.KeyPath, values)
			}
			continue
		}
		asked++
		if len(values) == 0 {
			t.Errorf("contract %d, below the suspender-removal entry %d: no agent action carries `%s`, which the reader there requires: serve it the stand-in `unknown`",
				contract, removed, field.KeyPath)
		}
		for _, value := range values {
			if value != string(supervise.SuspendedByUnknown) {
				t.Errorf("contract %d: an agent action carries `%s` %v, want the stand-in `unknown` alone: no session learns who holds a suspension",
					contract, field.KeyPath, value)
			}
		}
		if !slices.ContainsFunc(field.Values, func(row EnumeratedValue) bool {
			return row.Value == string(supervise.SuspendedByUnknown) && row.Since <= contract
		}) {
			t.Errorf("contract %d: the row of `%s` does not admit `unknown`, the stand-in its reader is served", contract, field.KeyPath)
		}
	}
	if asked == 0 {
		t.Errorf("no supported contract lies between the agent-actions entry %d and the suspender-removal entry %d: this proves nothing of `%s`",
			arrived, removed, field.KeyPath)
	}
}

// Below the suspender-removal entry the agent actions carry each source key where the answer
// carried it before, a landed suspension's `suspendedBy` and a held one's `suspensionHeldBy`, with
// the stand-in `unknown` alone, and at the entry and above neither key; every other key stays. The
// two retired rows are held over the fixture bodies the records are taken from too.
//
// The control: a stand-in that names `controller`, or one written at the entry, fails this test.
func TestEveryOlderAgentActionReceivesOnlyUnknownSuspensionSources(t *testing.T) {
	retired := 0
	for _, field := range EnumeratedFields() {
		if retiredActionSourcePaths[retiredKeyPath{answer: field.Answer, keyPath: field.KeyPath}] {
			assertRetiredActionField(t, field, agentActionBodies())
			retired++
		}
	}
	if retired != len(retiredActionSourcePaths) {
		t.Fatalf("the table declares %d of the %d retired source rows, want both: the historical rows stay", retired, len(retiredActionSourcePaths))
	}
	removed := entryNumber(agentActionSuspenderRemovalContract)
	for _, action := range []AgentActionResponse{
		{State: "suspended"},
		{State: "working", SuspensionHeld: true},
		{State: "suspended", SuspensionHeld: true},
		{State: "retired"},
		{State: "launching"},
	} {
		for _, contract := range []int{removed - 1, removed, DaemonAPIVersion()} {
			shaped, _ := shapeAnswer(AnswerAgentAction, action, contract, contract)
			encoded, err := json.Marshal(shaped)
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(encoded, &body); err != nil {
				t.Fatal(err)
			}
			if body["state"] != action.State {
				t.Errorf("contract %d: the action %+v is served state %v", contract, action, body["state"])
			}
			if _, held := body["suspensionHeld"]; held != action.SuspensionHeld {
				t.Errorf("contract %d: the action %+v is served suspensionHeld %t", contract, action, held)
			}
			for key, carriedBefore := range map[string]bool{"suspendedBy": action.State == "suspended", "suspensionHeldBy": action.SuspensionHeld} {
				value, carried := body[key]
				want := contract < removed && carriedBefore
				if carried != want || carried && value != "unknown" {
					t.Errorf("contract %d, the action %+v: %s = %v (carried %t), want carried %t and `unknown` alone",
						contract, action, key, value, carried, want)
				}
			}
		}
	}
}

// The agent actions' answer is placed by its caller's pod with every claim of that pod that records
// a contract, those at shapedAnswersContract and above included, where every other answer keeps
// that cutoff: an old pod restores at its contract, a mixed pod restores at its lowest and strips at
// its highest, and a pod with no eligible claim, or a caller in another pod, is served this daemon's
// own body. A stated contract decides alone, whatever the pod. The answers a pod reading moves are
// placed before they are shaped: a suspended claim, a held suspension and a retry's sentence.
//
// The control: podContractsFor with the cutoff left on for the agent actions fails the first two
// rows; placedByPod reading `phaseNotRestarted` alone fails the last loop.
func TestAgentActionPlacementCountsNewerPodContractsWithoutChangingOtherAnswers(t *testing.T) {
	old, newest := entryNumber(agentActionSuspenderRemovalContract)-1, DaemonAPIVersion()
	s := &server{callerPod: fixturePodOf, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	request := httptest.NewRequest(http.MethodPost, "/legion/v1/agents/suspend", nil)
	request.RemoteAddr = statePodAddr + ":41000"
	for _, tc := range []struct {
		name      string
		claims    []supervise.Claim
		low, high int
	}{
		{name: "an old pod", claims: podClaims(old), low: old, high: old},
		{name: "a mixed pod", claims: mixedPodClaims(old, newest), low: old, high: newest},
		{name: "no claim that holds a process", claims: []supervise.Claim{{Token: "legion-legion-legion-208-tester", PluginContract: old}}, low: newest, high: newest},
		{name: "another pod", claims: []supervise.Claim{claimInPod("legion-legion-legion-208-tester", "another-pod", old)}, low: newest, high: newest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, id := range []AnswerID{AnswerState, AnswerIssueRecord, AnswerAgentAction, AnswerReleaseRecords, AnswerRefusal} {
				at := s.contractsForAnswer(request, tc.claims, id)
				low, high := newest, newest
				if id == AnswerAgentAction {
					low, high = tc.low, tc.high
				}
				if at.restore != low || at.strip != high {
					t.Errorf("the %s answer is placed at %+v, want restore %d and strip %d", id, at, low, high)
				}
			}
		})
	}
	for _, contract := range []int{old, newest} {
		request.Header.Set(pluginContractHeader, strconv.Itoa(contract))
		if at := s.contractsForAnswer(request, mixedPodClaims(old, newest), AnswerAgentAction); at.restore != contract || at.strip != contract || at.pod != "" {
			t.Errorf("a caller stating %d from a mixed pod is placed at %+v, want its header alone", contract, at)
		}
	}
	for _, body := range []AgentActionResponse{
		{State: "suspended"},
		{State: "working", SuspensionHeld: true},
		{State: "failed", PhaseNotRestarted: "the start waits for a slot"},
	} {
		if !placedByPod(AnswerAgentAction, body) {
			t.Errorf("the agent action %+v is not placed by its pod before it is shaped", body)
		}
	}
	if placedByPod(AnswerAgentAction, AgentActionResponse{State: "ready"}) {
		t.Error("an agent action that is the same at every contract reads the pod's claims")
	}
}
