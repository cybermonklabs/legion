//go:build testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
)

func NewAgentPublishRecorder() *conversations.AgentPublishRecorder {
	return &conversations.AgentPublishRecorder{}
}
