package runtime

import "strconv"

const (
	IssueModeVariable      = "LEGION_ISSUE_MODE"
	SessionRequestVariable = "LEGION_SESSION_REQUEST_ID"
	SessionAttemptVariable = "LEGION_SESSION_ATTEMPT"
	RunEpochVariable       = "LEGION_RUN_EPOCH"
	ModeEpochVariable      = "LEGION_MODE_EPOCH"
)

type SessionStart struct {
	Mode          string
	RunEpoch      int64
	ModeEpoch     int64
	RequestID     string
	Attempt       string
	RuntimeHandle string
}

func SessionVariables(start SessionStart, set func(name, value string)) {
	if start.Mode == "" {
		return
	}
	set(IssueModeVariable, start.Mode)
	set(RunEpochVariable, strconv.FormatInt(start.RunEpoch, 10))
	set(ModeEpochVariable, strconv.FormatInt(start.ModeEpoch, 10))
	if start.RequestID != "" {
		set(SessionRequestVariable, start.RequestID)
	}
	if start.Attempt != "" {
		set(SessionAttemptVariable, start.Attempt)
	}
}
