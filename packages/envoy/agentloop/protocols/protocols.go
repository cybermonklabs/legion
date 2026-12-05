// Package protocols registers the SDKs of the agentloop protocols that run on a vendor's own:
// Anthropic's for anthropic-messages and azure-anthropic (agentloop/anthropicsdk), and OpenAI's
// for openai-responses (agentloop/responsessdk). A binary that runs anthropic-messages,
// azure-anthropic or openai-responses imports it for that effect alone:
//
//	import _ "github.com/sjawhar/envoy/agentloop/protocols"
//
// agentloop.Run refuses a request on one of those three protocols in a binary that does not.
// openai-chat and systemone run on no such SDK, and a binary that runs only those links neither.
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
