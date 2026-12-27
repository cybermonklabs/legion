package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestOperatorCompatibilityProjectionKeepsTheStoredSnapshotAndCurrentSchema(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stored supervise.ClaimState
		word   string
		inTurn bool
	}{
		{stored: supervise.StateQueued, word: "queued"},
		{stored: supervise.StateLaunching, word: "starting"},
		{stored: supervise.StateShimConnected, word: "starting"},
		{stored: supervise.StateRegistered, word: "starting"},
		{stored: supervise.StateReady, word: "running"},
		{stored: supervise.StateWorking, word: "running", inTurn: true},
		{stored: supervise.StateIdle, word: "running"},
		{stored: supervise.StateFailed, word: "failed to start"},
	} {
		t.Run(string(tc.stored), func(t *testing.T) {
			for _, target := range []int{entryNumber(claimWordsContract) - 1, DaemonAPIVersion()} {
				c := supervise.Claim{Token: architectToken, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleArchitect,
					State: tc.stored, PluginContract: target, Session: "ses_kept", SessionFile: "/sessions/ses_kept.jsonl",
					Budgets: supervise.Budgets{Deaths: 2}, Pending: &supervise.Delivery{ID: "delivery-kept", Task: "Keep the task."}}
				view := operatorView(c, supervise.StepRecord{})
				view.PhaseNotRestarted = "Keep the phase's wait."
				c.State = supervise.StateQueued
				current := jsonBytes(t, view)
				wantOperatorClaimWire(t, current, operatorReader{name: "the public schema", modern: true}, tc.stored, tc.word, tc.inTurn)
				for _, reader := range operatorReaders() {
					request := httptest.NewRequest(http.MethodGet, "/legion/v1/operator/claims", nil)
					if reader.contract != "" {
						request.Header.Set(pluginContractHeader, reader.contract)
					}
					recorder := httptest.NewRecorder()
					(&server{}).writeOperatorClaim(recorder, request, http.StatusOK, view)
					served := recorder.Body.Bytes()
					got := wantOperatorClaimWire(t, served, reader, tc.stored, tc.word, tc.inTurn)
					if got.PhaseNotRestarted != "Keep the phase's wait." || got.PluginContract != target ||
						got.Session != "ses_kept" || got.Pending == nil || got.Pending.Task != "Keep the task." {
						t.Errorf("%s at target contract %d lost the claim's other members: %+v", reader.name, target, got)
					}
					var before, after map[string]json.RawMessage
					if err := json.Unmarshal(current, &before); err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(served, &after); err != nil {
						t.Fatal(err)
					}
					delete(before, "state")
					delete(after, "state")
					delete(before, "inTurn")
					delete(after, "inTurn")
					if !reflect.DeepEqual(before, after) {
						t.Errorf("%s at target contract %d changed more than state and inTurn", reader.name, target)
					}
				}
				if after := jsonBytes(t, view); string(after) != string(current) {
					t.Errorf("projecting the stored state changed the full current view: %s", after)
				}
			}
		})
	}
}

func TestOperatorCompatibilityLeavesUnstatedStateAndAgentActionsCurrent(t *testing.T) {
	t.Parallel()
	state := claimWordsState(supervise.StateWorking)
	handler := stateServer(t, state, nil)
	for _, header := range []string{"", "not-a-contract", "0", "-1"} {
		request := operatorRead("/legion/v1/state")
		request.RemoteAddr = "192.0.2.1:41000"
		if header != "" {
			request.Header.Set(pluginContractHeader, header)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("state with contract %q = %d; body %s", header, recorder.Code, recorder.Body)
		}
		for role, view := range claimViewsOf(t, recorder.Body.Bytes(), true) {
			wantClaimView(t, "the unstated state's "+role, view, supervise.StateWorking, DaemonAPIVersion())
		}
	}
	s := &server{}
	for _, reader := range operatorReaders() {
		request := httptest.NewRequest(http.MethodPost, "/legion/v1/agents/retry", nil)
		if reader.contract != "" {
			request.Header.Set(pluginContractHeader, reader.contract)
		}
		recorder := httptest.NewRecorder()
		s.writeAnswer(recorder, request, AnswerAgentAction, http.StatusOK,
			agentActionAnswer(claimWordsClaim(claim.RoleImplementer, supervise.StateWorking), ""))
		var got struct {
			State  string          `json:"state"`
			InTurn json.RawMessage `json:"inTurn"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		want := "running"
		if contract, err := strconv.Atoi(reader.contract); err == nil && contract > 0 && contract < entryNumber(claimWordsContract) {
			want = "working"
		}
		if got.State != want || got.InTurn != nil {
			t.Errorf("%s agent action = %s, want state %q and no inTurn", reader.name, recorder.Body, want)
		}
	}
}
