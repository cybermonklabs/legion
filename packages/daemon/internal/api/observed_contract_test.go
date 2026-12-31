package api

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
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

func observedClaimPart(view ClaimView) ClaimView {
	return ClaimView{State: view.State, InTurn: view.InTurn, stored: view.stored}
}

func TestTheObservedViewIsTheWholeStatesMembersAtEveryContract(t *testing.T) {
	t.Parallel()
	var seqHeld, seqServed, p0Held int
	seqAdded := entryNumber(stateSeqContract)
	p0Added := entryNumber(p0BoundContract)
	claims := podClaims(DaemonAPIVersion())
	for i, state := range stateFixtures(t) {
		for _, contract := range observedContracts() {
			options := stateOptions(state, claims)
			options.State = fakeSource{state: state, observed: observedPart(state), claims: claims}
			handler := NewServer("127.0.0.1", 8437, options).Handler

			want := observedMembers(t, statedBody(t, handler, "/legion/v1/state", contract))
			body := statedBody(t, handler, "/legion/v1/state?view=observed", contract)
			var got map[string]any
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("decode the observed view %s: %v", body, err)
			}
			if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, []string{"admission", "daemon", "issues", "settings"}) {
				t.Errorf("state fixture %d at contract %d: the observed view carries %v, want daemon, settings, admission and issues alone",
					i, contract, keys)
			}
			for _, block := range []string{"daemon", "settings", "admission"} {
				if !reflect.DeepEqual(got[block], want[block]) {
					t.Errorf("state fixture %d at contract %d: the observed view's %s is %v, and the whole state's at that contract is %v",
						i, contract, block, got[block], want[block])
				}
			}
			gotIssues, wantIssues := got["issues"].(map[string]any), want["issues"].(map[string]any)
			if gotKeys, wantKeys := slices.Sorted(maps.Keys(gotIssues)), slices.Sorted(maps.Keys(wantIssues)); !slices.Equal(gotKeys, wantKeys) {
				t.Errorf("state fixture %d at contract %d: the observed view lists %v, the whole state %v",
					i, contract, gotKeys, wantKeys)
			}
			for key, wantIssue := range wantIssues {
				if gotIssue := gotIssues[key]; !reflect.DeepEqual(gotIssue, wantIssue) {
					t.Errorf("state fixture %d at contract %d: the observed view's %s is %v, and the whole state's observed members at that contract are %v",
						i, contract, key, gotIssue, wantIssue)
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
			if _, carriesP0 := want["admission"].(map[string]any)["p0Holders"]; state.Admission.P0Holders != nil && contract < p0Added && !carriesP0 {
				p0Held++
			}
		}
	}
	if seqHeld == 0 || seqServed == 0 || p0Held == 0 {
		t.Fatalf("the comparison met %d bodies holding `stateSeq` back, %d serving it and %d holding `admission.p0Holders` back, want each above 0: it proves nothing of the narrowing",
			seqHeld, seqServed, p0Held)
	}
}
