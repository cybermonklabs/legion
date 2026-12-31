package protocols

import (
	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/agentloop/anthropicsdk"
	"github.com/cybermonklabs/legion/packages/envoy/agentloop/responsessdk"
)

func init() {
	agentloop.UseAnthropic(anthropicsdk.SDK{})
	agentloop.UseResponses(responsessdk.SDK{})
}
