package core

import (
	"time"
)

type InterruptRecovery struct {
	SessionID string    `json:"session_id"`
	TurnID    string    `json:"turn_id"`
	Withdrawn []string  `json:"withdrawn"`
	PressedAt time.Time `json:"pressed_at"`
}
