package record

import (
	"fmt"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// ForceStartPublish names a decision, not an instruction to start. The executor
// reads the immutable result at send, with no generation or deadline recomputation.
// It writes the issue's Dispatch row on LaneBoard, so step and plan records cannot
// delay the operator's result. A project pause does not hold it.
type ForceStartPublish struct {
	RequestID string `json:"request_id"`
}

func (ForceStartPublish) OutboxKind() OutboxKind { return OutboxKindForceStartPublish }

func validateForceStartResult(result dispatch.ForceStartResult) error {
	if _, err := uuid.Parse(result.RequestID); err != nil {
		return fmt.Errorf("force start result requires a request uuid: %w", err)
	}
	switch result.State {
	case "started":
		if result.Generation == nil || result.Code != "" || result.Message != "" {
			return fmt.Errorf("started requires a generation and no refusal")
		}
	case "refused":
		if result.Code == "" || result.Message == "" {
			return fmt.Errorf("refused requires its prerequisite code and message")
		}
	default:
		return fmt.Errorf("unknown force start state %q", result.State)
	}
	return nil
}
