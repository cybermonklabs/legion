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

func observedMembers(t *testing.T, body []byte) map[string]any {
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
		if generation, _ := issue["generation"].(float64); generation > 0 {
			member["generation"] = generation
		}
		if slot, carried := issue["slot"].(map[string]any); carried {
			member["slot"] = map[string]any{"index": slot["index"]}
		}
		if architect, carried := issue["architect"].(map[string]any); carried {
			member["architect"] = map[string]any{"state": architect["state"]}
		}
		if workers, carried := issue["workers"].(map[string]any); carried && len(workers) > 0 {
			observed := map[string]any{}
			for role, worker := range workers {
				claim := worker.(map[string]any)["claim"].(map[string]any)
				observed[role] = map[string]any{"claim": map[string]any{"state": claim["state"]}}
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

func observedPart(state State) State {
	issues := make(map[string]Issue, len(state.Issues))
	for key, whole := range state.Issues {
		issue := Issue{Key: whole.Key, Generation: whole.Generation, Phase: whole.Phase, Tree: whole.Tree, WaitingOn: whole.WaitingOn}
		if whole.Slot != nil {
			issue.Slot = &SlotView{Index: whole.Slot.Index}
		}
		if whole.Architect != nil {
			issue.Architect = &ClaimView{State: whole.Architect.State}
		}
		if len(whole.Workers) > 0 {
			issue.Workers = make(map[claim.Role]PhaseView, len(whole.Workers))
			for role, worker := range whole.Workers {
				issue.Workers[role] = PhaseView{Claim: ClaimView{State: worker.Claim.State}}
			}
		}
		issues[key] = issue
	}
	admission := state.Admission
	admission.Slots = nil
	return State{Daemon: state.Daemon, Settings: state.Settings, Admission: admission, Issues: issues}
}

func TestTheObservedViewIsTheWholeStatesMembersAtEveryContract(t *testing.T) {
	t.Parallel()
	var seqHeld, seqServed, treesHeld, observedGenerations int
	seqAdded := entryNumber(stateSeqContract)
	runState := entryNumber(engineRunStateContract)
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

				want := observedMembers(t, caller.askedBody(t, handler, "/legion/v1/state", contract))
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
					if generation := state.Issues[key].Generation; contract >= runState && generation > 0 {
						wantIssue.(map[string]any)["generation"] = float64(generation)
						observedGenerations++
					}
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
			}
		}
	}
	if seqHeld == 0 || seqServed == 0 || treesHeld == 0 {
		t.Fatalf("the comparison met %d bodies holding `stateSeq` back, %d serving it and %d holding `admission.trees` back, want each above 0: it proves nothing of the narrowing",
			seqHeld, seqServed, treesHeld)
	}
	if observedGenerations == 0 {
		t.Fatal("no observed issue at or above engine-run-state carried a generation from its source")
	}
}
