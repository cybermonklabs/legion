package runtime

import (
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	IssueModeVariable      = "LEGION_ISSUE_MODE"
	ArchitectKindVariable  = "LEGION_ARCHITECT_KIND"
	SessionRequestVariable = "LEGION_SESSION_REQUEST_ID"
	SessionAttemptVariable = "LEGION_SESSION_ATTEMPT"
	RunEpochVariable       = "LEGION_RUN_EPOCH"
	ModeEpochVariable      = "LEGION_MODE_EPOCH"
)

func SessionVariables(start SessionStart, set func(string, string)) {
	if start.Mode == "" {
		return
	}
	set(IssueModeVariable, start.Mode)
	set(RunEpochVariable, strconv.FormatInt(start.RunEpoch, 10))
	set(ModeEpochVariable, strconv.FormatInt(start.ModeEpoch, 10))
	if start.AttemptID != "" {
		set(SessionAttemptVariable, start.AttemptID)
	}
	if start.RequestID != "" {
		set(SessionRequestVariable, start.RequestID)
	}
	if start.Mode == "a2" && start.ReviewRoundID != "" {
		set(shimwire.ReviewRoundVariable, start.ReviewRoundID)
	}
}
