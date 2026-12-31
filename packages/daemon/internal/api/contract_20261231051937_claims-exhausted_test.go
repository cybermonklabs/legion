package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  claimsExhaustedContract,
		states: func(*testing.T) []State { return []State{exhaustedState()} },
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{AnswerAgentAction: {bodies: []any{
				agentActionAnswer(claimWordsClaim(claim.RoleImplementer, supervise.StateExhausted), ""),
			}}}
		},
	})
}

// exhaustedState holds claimWordsIssue with an idle architect and an implementer that spent its
// budget, the implementer listed among the issue's claims too, and a project release that stopped
// it and a tester that failed.
func exhaustedState() State {
	state := claimWordsState(supervise.StateIdle)
	issue := state.Issues[claimWordsIssue]
	worker := claimWordsClaim(claim.RoleImplementer, supervise.StateExhausted)
	view := ClaimViewOf(worker)
	issue.Workers = map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: view}}
	issue.Claims = map[claim.Token]IssueClaimView{worker.Token: {Role: claim.RoleImplementer, Claim: view}}
	state.Issues[claimWordsIssue] = issue
	release := goldenProjectRelease()
	release.Result.Claims = append(slices.Clone(release.Result.Claims),
		ReleasedClaim{Token: worker.Token, Issue: claimWordsIssue, Role: claim.RoleImplementer, Session: worker.Session,
			Ended: ReleasedClaimEnd(supervise.StateExhausted)},
		ReleasedClaim{Token: "legion-legion-legion-208-tester", Issue: claimWordsIssue, Role: claim.RoleTester, Session: "ses_tester",
			Ended: ReleasedClaimEnd(supervise.StateFailed)})
	state.ProjectRelease = &release
	return state
}

// exhaustedServedAt is what a caller at contract is served for an exhausted claim, written out
// here rather than read from claimStateAt, so the test does not grade the code with itself.
func exhaustedServedAt(contract int) (word, stored string) {
	switch {
	case contract >= entryNumber(claimsExhaustedContract):
		return "exhausted", "exhausted"
	case contract >= entryNumber(claimWordsContract):
		return "failed to start", "failed"
	}
	return "failed", "failed"
}

func TestAnExhaustedWorkerIsServedTheOlderValueThatStandsForItBelowTheEntry(t *testing.T) {
	t.Parallel()
	entry, words := entryNumber(claimsExhaustedContract), entryNumber(claimWordsContract)
	if words >= entry {
		t.Fatalf("the claim words' entry is numbered %d, at or above this entry's %d; this proves nothing", words, entry)
	}
	state := exhaustedState()
	opts := stateOptions(state, podClaims(0))
	opts.State = fakeSource{state: state, observed: state, claims: podClaims(0)}
	handler := NewServer("127.0.0.1", 8437, opts).Handler
	exhausted := claimWordsClaim(claim.RoleImplementer, supervise.StateExhausted)
	for _, contract := range []int{words - 1, words, entry - 1, entry, DaemonAPIVersion()} {
		word, stored := exhaustedServedAt(contract)
		t.Run(strconv.Itoa(contract), func(t *testing.T) {
			whole := stateStating(t, handler, "192.0.2.1:41000", contract)
			for route, body := range map[string][]byte{
				"the state route":   whole,
				"the observed view": observedStating(t, handler, contract),
			} {
				if got := claimViewsOf(t, body, true)["implementer"]["state"]; got != word {
					t.Errorf("%s at %d serves the exhausted implementer as %v, want %q", route, contract, got, word)
				}
			}
			record := recordOf(t, handler, "192.0.2.1:41000", claimWordsIssue, contract)
			if got := claimViewsOf(t, record, false)["implementer"]["state"]; got != word {
				t.Errorf("the issue record at %d serves the exhausted implementer as %v, want %q", contract, got, word)
			}
			if contract >= entryNumber(claimIdentitiesContract) {
				at := claimWordsIssue + " claims." + string(exhausted.Token)
				if got, carried := exhaustedClaimsServed(t, whole)[at]; got != word {
					t.Errorf("the issue's claims at %d serve the exhausted implementer as %q (carried %t), want %q", contract, got, carried, word)
				}
			}
			if contract >= entryNumber(projectReleaseContract) {
				ended := releasedEndsServed(t, whole)
				if len(ended) == 0 {
					t.Fatalf("the state at %d carries no project release's claims: this proves nothing", contract)
				}
				if got := ended[string(exhausted.Token)]; got != stored {
					t.Errorf("the project release at %d serves the exhausted implementer's end as %q, want %q", contract, got, stored)
				}
				if got := ended["legion-legion-legion-208-tester"]; got != "failed" {
					t.Errorf("the project release at %d serves the failed tester's end as %q, want failed", contract, got)
				}
			}

			shaped, _ := shapeAnswer(AnswerAgentAction, agentActionAnswer(exhausted, ""), contract, contract)
			if got := shaped.(AgentActionResponse).State; got != word {
				t.Errorf("the agent actions' answer at %d serves the exhausted implementer as %q, want %q", contract, got, word)
			}

			request := httptest.NewRequest(http.MethodGet, "/legion/v1/operator/claims", nil)
			request.Header.Set(pluginContractHeader, strconv.Itoa(contract))
			recorder := httptest.NewRecorder()
			refusalServer().writeOperatorClaim(recorder, request, http.StatusOK, operatorView(exhausted, supervise.StepRecord{}))
			var operator struct {
				State string `json:"state"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &operator); err != nil {
				t.Fatal(err)
			}
			if operator.State != word {
				t.Errorf("the operator's claim route stating %d serves the exhausted implementer as %q, want %q", contract, operator.State, word)
			}
		})
	}

	request := httptest.NewRequest(http.MethodGet, "/legion/v1/operator/claims", nil)
	recorder := httptest.NewRecorder()
	refusalServer().writeOperatorClaim(recorder, request, http.StatusOK, operatorView(exhausted, supervise.StepRecord{}))
	var unstated struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &unstated); err != nil {
		t.Fatal(err)
	}
	if unstated.State != "failed" {
		t.Errorf("the operator's claim route stating no contract serves the exhausted implementer as %q, want the stored failed a deployed operator reads", unstated.State)
	}
}

func TestTheStateLaneServesAnExhaustedClaimAsFailedBelowTheEntry(t *testing.T) {
	t.Parallel()
	claimMove := func(old, moved string) stateevent.FieldChange {
		return stateevent.FieldChange{Field: stateevent.FieldClaim, Role: claim.RoleImplementer, Old: json.RawMessage(old), New: json.RawMessage(moved)}
	}
	entry, words := entryNumber(claimsExhaustedContract), entryNumber(claimWordsContract)
	for _, tc := range []struct {
		name  string
		row   stateevent.FieldChange
		below map[int][]stateevent.FieldChange
	}{
		{name: "a launch's budget running out", row: claimMove(`"launching"`, `"exhausted"`), below: map[int][]stateevent.FieldChange{
			words - 1: {claimMove(`"launching"`, `"failed"`)},
			words:     {claimMove(`"starting"`, `"failed to start"`)},
			entry - 1: {claimMove(`"starting"`, `"failed to start"`)},
			entry:     {claimMove(`"starting"`, `"exhausted"`)},
		}},
		{name: "a failed claim moved to exhausted", row: claimMove(`"failed"`, `"exhausted"`), below: map[int][]stateevent.FieldChange{
			words - 1: {},
			words:     {},
			entry - 1: {},
			entry:     {claimMove(`"failed to start"`, `"exhausted"`)},
		}},
		{name: "an exhausted claim's retry", row: claimMove(`"exhausted"`, `"queued"`), below: map[int][]stateevent.FieldChange{
			words - 1: {claimMove(`"failed"`, `"queued"`)},
			words:     {claimMove(`"failed to start"`, `"queued"`)},
			entry - 1: {claimMove(`"failed to start"`, `"queued"`)},
			entry:     {claimMove(`"exhausted"`, `"queued"`)},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, contract := range slices.Sorted(maps.Keys(tc.below)) {
				served, err := StateChangesAt([]stateevent.FieldChange{tc.row}, contract)
				if err != nil {
					t.Fatalf("at %d: %v", contract, err)
				}
				if got, want := jsonOf(t, served), jsonOf(t, tc.below[contract]); got != want {
					t.Errorf("at %d the row %s is served %s, want %s", contract, jsonOf(t, tc.row), got, want)
				}
			}
		})
	}
}

func exhaustedClaimsServed(t *testing.T, body []byte) map[string]string {
	t.Helper()
	served := claimStatesServed(t, body)
	var state struct {
		Issues map[string]struct {
			Claims map[string]struct {
				Claim struct {
					State string `json:"state"`
				} `json:"claim"`
			} `json:"claims"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	for key, issue := range state.Issues {
		for token, entry := range issue.Claims {
			served[fmt.Sprintf("%s claims.%s", key, token)] = entry.Claim.State
		}
	}
	return served
}

func releasedEndsServed(t *testing.T, body []byte) map[string]string {
	t.Helper()
	var state struct {
		ProjectRelease *struct {
			Result struct {
				Claims []struct {
					Token string `json:"token"`
					Ended string `json:"ended"`
				} `json:"claims"`
			} `json:"result"`
		} `json:"projectRelease"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	ended := map[string]string{}
	if state.ProjectRelease == nil {
		return ended
	}
	for _, line := range state.ProjectRelease.Result.Claims {
		ended[line.Token] = line.Ended
	}
	return ended
}
