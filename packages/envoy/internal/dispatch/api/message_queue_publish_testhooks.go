//go:build testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
)

func NewAgentPublishRecorder() *conversations.AgentPublishRecorder {
	return &conversations.AgentPublishRecorder{}
}
