package api

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// StateChanges gives changes with each claim's stored state as the claim word and the turn that the state shows.
func StateChanges(changes []stateevent.FieldChange) ([]stateevent.FieldChange, error) {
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
