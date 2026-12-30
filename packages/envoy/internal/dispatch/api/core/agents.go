package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

type AgentResponse struct {
	envoy.Session
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}
