package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

const recordPackage = "../record"

type stateWords struct {
	Phases        []phase.Phase               `json:"phases"`
	ClaimStates   []ClaimWord                 `json:"claimStates"`
	HoldReasons   []record.HoldReason         `json:"holdReasons"`
	HeldReasons   []record.HeldReason         `json:"heldReasons"`
	WaitAnswers   []record.Answer             `json:"waitAnswers"`
	IntakeGiveUps []record.IntakeGiveUpReason `json:"intakeGiveUps"`
}

func TestStateWordsGolden(t *testing.T) {
	t.Parallel()
	words := stateWords{
		Phases:        append(slices.Clone(phase.All), stateevent.Unrecorded),
		HoldReasons:   constantsOf[record.HoldReason](t, recordPackage),
		HeldReasons:   constantsOf[record.HeldReason](t, recordPackage),
		WaitAnswers:   constantsOf[record.Answer](t, recordPackage),
		IntakeGiveUps: constantsOf[record.IntakeGiveUpReason](t, recordPackage),
	}
	for _, state := range claimStates(t) {
		if word := ClaimWordOf(state); !slices.Contains(words.ClaimStates, word) {
			words.ClaimStates = append(words.ClaimStates, word)
		}
	}
	golden(t, "state-words.json", words)
}
