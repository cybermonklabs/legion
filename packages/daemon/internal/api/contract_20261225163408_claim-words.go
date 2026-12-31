package api

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const claimWordsContract = 20261225163408

func init() {
	registerEntry(contractEntry{
		id: claimWordsContract, slug: "claim-words",
		bands: []stateNarrowing{{
			contract: claimWordsContract, issue: withoutInTurn, dropped: "the claim views' inTurn",
		}},
		valueStrips: []valueStrip{{issue: withStoredClaimStates, dropped: droppedClaimWord}},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "architect.state", values: claimWords},
			{answer: AnswerState, keyPath: issueKeyPath + "workers.*.claim.state", values: claimWords},
			{answer: AnswerState, keyPath: issueKeyPath + "claims.*.claim.state", values: claimWords},
			{answer: AnswerAgentAction, keyPath: "state", values: claimWords},
		},
	})
}

var claimWords = []EnumeratedValue{
	{Value: string(ClaimStarting), Since: claimWordsContract},
	{Value: string(ClaimRunning), Since: claimWordsContract},
	{Value: string(ClaimFailedToStart), Since: claimWordsContract},
}

const droppedClaimWord = "the claim word of every claim view a caller's reader does not admit, served as the stored state"

func withoutInTurn(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.InTurn = nil
		return view
	})
}

func withStoredClaimStates(issue Issue, restore int) (Issue, bool) {
	arrivals := arrivalsAt(issueKeyPath + "architect.state")
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		if arrivals.heldBack(view.State, restore) {
			view.State = string(view.stored)
		}
		return view
	})
}

func StateChangesAt(changes []stateevent.FieldChange, contract int) ([]stateevent.FieldChange, error) {
	changes = withExhaustedClaimsFailed(changes, contract)
	if contract < entryNumber(claimWordsContract) {
		return changes, nil
	}
	served := make([]stateevent.FieldChange, 0, len(changes))
	for _, change := range changes {
		if change.Field != stateevent.FieldClaim {
			served = append(served, change)
			continue
		}
		old, err := storedClaimState(change.Old)
		if err != nil {
			return nil, fmt.Errorf("the old value of the %s claim change: %w", change.Role, err)
		}
		moved, err := storedClaimState(change.New)
		if err != nil {
			return nil, fmt.Errorf("the new value of the %s claim change: %w", change.Role, err)
		}
		if oldWord, newWord := claimWordValue(old), claimWordValue(moved); string(oldWord) != string(newWord) {
			served = append(served, stateevent.FieldChange{Field: stateevent.FieldClaim, Role: change.Role, Old: oldWord, New: newWord})
		}
		if oldTurn, newTurn := inTurnValue(old), inTurnValue(moved); string(oldTurn) != string(newTurn) {
			served = append(served, stateevent.FieldChange{Field: stateevent.FieldInTurn, Role: change.Role, Old: oldTurn, New: newTurn})
		}
	}
	return served, nil
}

func storedClaimState(value json.RawMessage) (supervise.ClaimState, error) {
	var state *string
	if err := json.Unmarshal(value, &state); err != nil {
		return "", fmt.Errorf("%s is no JSON string and no null: %w", value, err)
	}
	if state == nil {
		return "", nil
	}
	switch *state {
	case "suspended", "retired":
		return supervise.StateQueued, nil
	case "launch_uncertain":
		return supervise.StateLaunching, nil
	}
	return supervise.ClaimState(*state), nil
}

func claimWordValue(state supervise.ClaimState) json.RawMessage {
	if state == "" {
		return stateevent.Null
	}
	encoded, _ := json.Marshal(string(ClaimWordOf(state)))
	return encoded
}

func inTurnValue(state supervise.ClaimState) json.RawMessage {
	if state == "" {
		return stateevent.Null
	}
	encoded, _ := json.Marshal(InTurn(state))
	return encoded
}
