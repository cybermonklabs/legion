package api

import "github.com/cybermonklabs/legion/packages/daemon/internal/supervise"

type UpdateState string

const (
	UpdateStateNone     UpdateState = "none"
	UpdateStateOpen     UpdateState = "open"
	UpdateStateAsked    UpdateState = "asked"
	UpdateStateAnswered UpdateState = "answered"
)

func UpdateStateOf(c supervise.Claim) UpdateState {
	switch {
	case c.UpdateSignalledAt != nil:
		return UpdateStateAnswered
	case c.UpdateRound == "":
		return UpdateStateNone
	case c.UpdateTaskedAt != nil:
		return UpdateStateAsked
	default:
		return UpdateStateOpen
	}
}
