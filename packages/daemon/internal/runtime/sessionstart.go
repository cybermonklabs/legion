package runtime

import (
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/runtime/handle"
)

type SessionStart = handle.Start

const (
	IssueModeVariable      = "LEGION_ISSUE_MODE"
	SessionRequestVariable = "LEGION_SESSION_REQUEST_ID"
	SessionAttemptVariable = "LEGION_SESSION_ATTEMPT"
	RunEpochVariable       = "LEGION_RUN_EPOCH"
	ModeEpochVariable      = "LEGION_MODE_EPOCH"
	AuthorityEpochVariable = "LEGION_AUTHORITY_EPOCH"
)

func SessionVariables(start SessionStart, set func(string, string)) {
	if start.Mode == "" {
		return
	}
	set(IssueModeVariable, start.Mode)
	set(RunEpochVariable, strconv.FormatInt(start.RunEpoch, 10))
	set(ModeEpochVariable, strconv.FormatInt(start.ModeEpoch, 10))
	if start.Architect && start.AuthorityEpoch > 0 {
		set(AuthorityEpochVariable, strconv.FormatInt(start.AuthorityEpoch, 10))
	}
	if start.AttemptID != "" {
		set(SessionAttemptVariable, start.AttemptID)
	}
	if start.RequestID != "" {
		set(SessionRequestVariable, start.RequestID)
	}
}
