package protocols

import (
	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/agentloop/anthropicsdk"
	"github.com/sjawhar/envoy/agentloop/responsessdk"
)

func init() {
	agentloop.UseAnthropic(anthropicsdk.SDK{})
	agentloop.UseResponses(responsessdk.SDK{})
}
