package recoverykit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// InterruptRecovery is a stop that its session answered: what it withdrew, and whose press it was.
type InterruptRecovery struct {
	Actor     model.Actor `json:"actor"`
	SessionID string      `json:"session_id"`
	TurnID    string      `json:"turn_id"`
	Withdrawn []string    `json:"withdrawn"`
	PressedAt time.Time   `json:"pressed_at"`
}
