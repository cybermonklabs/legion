package agentloop

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop/anthropicsdk"
	"github.com/sjawhar/envoy/agentloop/responsessdk"
)

// init registers, for every test of the package, the SDKs agentloop/protocols registers for a
// binary. The package's own tests cannot import agentloop/protocols, which imports agentloop, so
// they register the two packages it registers, which import no part of agentloop.
func init() {
	UseAnthropic(anthropicsdk.SDK{})
	UseResponses(responsessdk.SDK{})
}

// A request on a protocol whose SDK no package registered is an error naming the protocol and
// agentloop/protocols, the package that registers it, and nothing reaches the endpoint: Run
// refuses it before it converts a message. Control: openai-chat, which runs on neither SDK, runs
// in the same binary, and its call reaches the endpoint.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // nor are its rows: it takes out the SDKs init registered and puts them back when it ends, and every other row on anthropic-messages, azure-anthropic or openai-responses needs them. go test starts the body of a test that calls t.Parallel only once every test that does not has returned, so none of those rows runs beside it.
func TestARequestOnAProtocolWhoseSDKNoPackageRegisteredIsRefused(t *testing.T) {
	anthropic, responses := anthropicUsed.Load(), responsesUsed.Load()
	t.Cleanup(func() {
		anthropicUsed.Store(anthropic)
		responsesUsed.Store(responses)
	})
	anthropicUsed.Store(nil)
	responsesUsed.Store(nil)

	s := newStandIn(t)
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic, OpenAIResponses} {
		t.Run(string(kind), func(t *testing.T) {
			f := newFixture(t, s, kind, 1)
			result, err := Run(context.Background(), f.req)
			if err == nil || !strings.Contains(err.Error(), "links no SDK for the "+string(kind)+" protocol") ||
				!strings.Contains(err.Error(), "github.com/sjawhar/envoy/agentloop/protocols") {
				t.Fatalf("Run answered %+v, %v; want the error naming %s and agentloop/protocols", result, err, kind)
			}
			if !reflect.DeepEqual(result, Result{}) {
				t.Errorf("the result is %+v, want nothing", result)
			}
		})
	}
	if n := len(s.attempts()); n != 0 {
		t.Errorf("%d requests reached the endpoint, want none", n)
	}

	t.Run("control: openai-chat", func(t *testing.T) {
		chat := newStandIn(t)
		f := newFixture(t, chat, OpenAIChat, 1)
		if _, err := Run(context.Background(), f.req); err != nil {
			t.Fatalf("the openai-chat run was refused: %v", err)
		}
		if n := len(chat.attempts()); n != 1 {
			t.Errorf("%d requests reached the endpoint, want the run's one call", n)
		}
	})
}

// The models that answer a forced tool choice with a 400 are those Anthropic's tool docs name,
// each as a whole version of the model id: Fable and Mythos 5.1 and 5.2, not 5 or 5.10.
// If this test fails because it is brittle, delete it.
func TestTheModelsThatRefuseAForcedToolChoiceAreAnthropicsList(t *testing.T) {
	t.Parallel()
	for id, refuses := range map[string]bool{
		"claude-opus-5-5":          true,
		"claude-opus-5-5-20261101": true,
		"claude-sonnet-5-5":        true,
		"claude-fable-5-1":         true,
		"claude-mythos-5-2":        true,
		"claude-fable-5":           false,
		"claude-fable-5-10":        false,
		"claude-mythos-5":          false,
		"claude-opus-4-8":          false,
	} {
		if got := refusesForcedToolUse(AnthropicMessages, id); got != refuses {
			t.Errorf("refusesForcedToolUse(%q) = %t, want %t", id, got, refuses)
		}
	}
	if refusesForcedToolUse(OpenAIChat, "claude-opus-5-5") {
		t.Error("a model on openai-chat is held to Anthropic's list")
	}
}
