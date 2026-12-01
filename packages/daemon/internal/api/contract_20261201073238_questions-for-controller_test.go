package api

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  questionsForControllerContract,
		states: func(t *testing.T) []State { return []State{withControllerQuestions(populatedState(t))} },
		carry:  withControllerQuestions,
	})
}

func withControllerQuestions(state State) State {
	state.QuestionsForController = make([]QuestionForController, 0, len(questionRoles))
	for i, role := range questionRoles {
		state.QuestionsForController = append(state.QuestionsForController, QuestionForController{
			ID: fmt.Sprintf("dispatch:question-%d", i+1), Issue: "LEGION-207", Role: claim.Role(role.Value),
			Session: "ses_parked", Asker: "user:alice", Ref: "dispatch://LEGION-207", Reason: "needs_work",
			PassedAt: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
			Writes:   []record.AgentQuestionWrite{{Seq: 1, Command: "pr comment", Repository: "acme/widgets", Exit: new(int)}},
		})
	}
	return state
}
