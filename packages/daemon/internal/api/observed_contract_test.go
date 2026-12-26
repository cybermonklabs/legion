package api

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func observedContracts() []int {
	return append([]int{ServingFloor - 1}, SupportedContracts()...)
}

// observedMembers is the members of a whole state body the observed view carries, with the
// generation of state, which that body holds only below the pull-request-facts entry
// (pullRequestFactsFromDispatchContract) and the view holds at every contract.
func observedMembers(t *testing.T, body []byte, state State) map[string]any {
	t.Helper()
	var whole map[string]any
	if err := json.Unmarshal(body, &whole); err != nil {
		t.Fatalf("decode the whole state %s: %v", body, err)
	}
	issues := map[string]any{}
	for key, value := range whole["issues"].(map[string]any) {
		issue := value.(map[string]any)
		member := map[string]any{}
		for _, name := range []string{"key", "phase", "tree", "waitingOn"} {
			if field, carried := issue[name]; carried {
				member[name] = field
			}
		}
		if generation := state.Issues[key].Generation; generation > 0 {
			member["generation"] = float64(generation)
		}
		if slot, carried := issue["slot"].(map[string]any); carried {
			member["slot"] = map[string]any{"index": slot["index"]}
		}
		if architect, carried := issue["architect"].(map[string]any); carried {
			member["architect"] = observedClaimMembers(architect)
		}
		if workers, carried := issue["workers"].(map[string]any); carried && len(workers) > 0 {
			observed := map[string]any{}
			for role, worker := range workers {
				claim := worker.(map[string]any)["claim"].(map[string]any)
				observed[role] = map[string]any{"claim": observedClaimMembers(claim)}
			}
			member["workers"] = observed
		}
		issues[key] = member
	}
	if admission, carried := whole["admission"].(map[string]any); carried {
		delete(admission, "slots")
	}
	return map[string]any{
		"daemon": whole["daemon"], "settings": whole["settings"], "admission": whole["admission"], "issues": issues,
	}
}

func observedClaimMembers(view map[string]any) map[string]any {
	member := map[string]any{"state": view["state"]}
	if inTurn, carried := view["inTurn"]; carried {
		member["inTurn"] = inTurn
	}
	return member
}

func observedPart(state State) State {
	issues := make(map[string]Issue, len(state.Issues))
	for key, whole := range state.Issues {
		issue := Issue{Key: whole.Key, Generation: whole.Generation, Phase: whole.Phase, Tree: whole.Tree, WaitingOn: whole.WaitingOn}
		if whole.Slot != nil {
			issue.Slot = &SlotView{Index: whole.Slot.Index}
		}
		if whole.Architect != nil {
			issue.Architect = new(observedClaimPart(*whole.Architect))
		}
		if len(whole.Workers) > 0 {
			issue.Workers = make(map[claim.Role]PhaseView, len(whole.Workers))
			for role, worker := range whole.Workers {
				issue.Workers[role] = PhaseView{Claim: observedClaimPart(worker.Claim)}
			}
		}
		issues[key] = issue
	}
	admission := state.Admission
	admission.Slots = nil
	return State{Daemon: state.Daemon, Settings: state.Settings, Admission: admission, Issues: issues}
}

// generationsHeldBack is the number of issues of a whole state body that carry a generation in
// the state and none in that body: the generations the observed view serves and the whole state
// at this contract does not, which is the entry's one exception to the rule this file holds
// (pullRequestFactsFromDispatchContract). It fails where the body carries a generation the state
// does not, so the count never grows for a body nobody shaped.
func generationsHeldBack(t *testing.T, body []byte, state State, contract int) int {
	t.Helper()
	var whole struct {
		Issues map[string]struct {
			Generation *uint64 `json:"generation"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &whole); err != nil {
		t.Fatalf("decode the whole state %s: %v", body, err)
	}
	var held int
	for key, issue := range whole.Issues {
		switch generation := state.Issues[key].Generation; {
		case issue.Generation == nil && generation > 0:
			held++
		case issue.Generation != nil && *issue.Generation != generation:
			t.Fatalf("at contract %d the whole state serves %s's generation %d, and the state holds %d",
				contract, key, *issue.Generation, generation)
		}
	}
	return held
}

func observedClaimPart(view ClaimView) ClaimView {
	return ClaimView{State: view.State, InTurn: view.InTurn, stored: view.stored}
}

func TestTheObservedViewIsTheWholeStatesMembersAtEveryContract(t *testing.T) {
	t.Parallel()
	var seqHeld, seqServed, treesHeld, generationsServedOnlyByTheView int
	seqAdded := entryNumber(stateSeqContract)
	for i, state := range stateFixtures(t) {
		for _, caller := range callerKinds {
			for _, contract := range observedContracts() {
				if !caller.reaches(contract) {
					continue
				}
				claims := caller.claims(contract)
				options := stateOptions(state, claims)
				options.State = fakeSource{state: state, observed: observedPart(state), claims: claims}
				handler := NewServer("127.0.0.1", 8437, options).Handler

				wholeBody := caller.askedBody(t, handler, "/legion/v1/state", contract)
				want := observedMembers(t, wholeBody, state)
				body := caller.askedBody(t, handler, "/legion/v1/state?view=observed", contract)
				var got map[string]any
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatalf("decode the observed view %s: %v", body, err)
				}
				if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, []string{"admission", "daemon", "issues", "settings"}) {
					t.Errorf("state fixture %d, %s at contract %d: the observed view carries %v, want daemon, settings, admission and issues alone",
						i, caller.name, contract, keys)
				}
				for _, block := range []string{"daemon", "settings", "admission"} {
					if !reflect.DeepEqual(got[block], want[block]) {
						t.Errorf("state fixture %d, %s at contract %d: the observed view's %s is %v, and the whole state's at that contract is %v",
							i, caller.name, contract, block, got[block], want[block])
					}
				}
				gotIssues, wantIssues := got["issues"].(map[string]any), want["issues"].(map[string]any)
				if gotKeys, wantKeys := slices.Sorted(maps.Keys(gotIssues)), slices.Sorted(maps.Keys(wantIssues)); !slices.Equal(gotKeys, wantKeys) {
					t.Errorf("state fixture %d, %s at contract %d: the observed view lists %v, the whole state %v",
						i, caller.name, contract, gotKeys, wantKeys)
				}
				for key, wantIssue := range wantIssues {
					if gotIssue := gotIssues[key]; !reflect.DeepEqual(gotIssue, wantIssue) {
						t.Errorf("state fixture %d, %s at contract %d: the observed view's %s is %v, and the whole state's observed members at that contract are %v",
							i, caller.name, contract, key, gotIssue, wantIssue)
					}
				}

				daemon := want["daemon"].(map[string]any)
				_, carriesSeq := daemon["stateSeq"]
				switch {
				case state.Daemon.StateSeq != nil && contract < seqAdded && !carriesSeq:
					seqHeld++
				case state.Daemon.StateSeq != nil && contract >= seqAdded && carriesSeq:
					seqServed++
				}
				if _, carriesTrees := want["admission"].(map[string]any)["trees"]; contract < treeContract && !carriesTrees {
					treesHeld++
				}
				generationsServedOnlyByTheView += generationsHeldBack(t, wholeBody, state, contract)
			}
		}
	}
	if seqHeld == 0 || seqServed == 0 || treesHeld == 0 || generationsServedOnlyByTheView == 0 {
		t.Fatalf("the comparison met %d bodies holding `stateSeq` back, %d serving it, %d holding `admission.trees` back and %d serving a generation the whole state holds back, want each above 0: it proves nothing of the narrowing",
			seqHeld, seqServed, treesHeld, generationsServedOnlyByTheView)
	}
}
