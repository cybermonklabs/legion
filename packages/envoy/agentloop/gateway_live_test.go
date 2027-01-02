//go:build modellive && harnesslive

package agentloop

import (
	"os"
	"strings"
	"testing"
	"time"
)

const (
	liveBaseURLEnv = "AGENTLOOP_LIVE_BASE_URL"
	liveKeyFileEnv = "AGENTLOOP_LIVE_KEY_FILE"
	liveModelEnv   = "AGENTLOOP_LIVE_MODEL"
)

func liveBaseURL(base string, kind Kind) string {
	root := strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1")
	if kind == AnthropicMessages {
		return root
	}
	return root + "/v1"
}

// A live anthropic-messages Call returns the tool call unrun, and a second Call that carries the
// tool's result, which the caller ran, answers with the object it is asked for.
func TestLiveCallAnthropicMessages(t *testing.T) {
	proveCallerToolRoundTrip(t, liveCallRequest(t, AnthropicMessages))
}

// A live openai-responses Call does the same on the Responses API.
func TestLiveCallOpenAIResponses(t *testing.T) {
	proveCallerToolRoundTrip(t, liveCallRequest(t, OpenAIResponses))
}

// A live anthropic-messages Call takes tool changes: a withdrawal of every tool keeps the model
// from calling the tool it calls without the withdrawal, and a limit to one of two tools under a
// required choice makes it call that one where it calls the other without the limit.
func TestLiveCallToolChangeAnthropicMessages(t *testing.T) {
	proveToolChanges(t, liveCallRequest(t, AnthropicMessages))
}

// A live openai-responses Call does the same with allowed tools.
func TestLiveCallToolChangeOpenAIResponses(t *testing.T) {
	proveToolChanges(t, liveCallRequest(t, OpenAIResponses))
}

// A live probe of Kimi K3.1 Pro and Gemini 4 Neon on openai-chat answers as
// TestRouteToolChangeCapability's recordings do: each calls the asked tool when unrestricted,
// calls none under tool_choice none, and the gateway rejects allowed_tools, so neither takes tool
// changes. AGENTLOOP_LIVE_MODEL may name any model; the test probes these two.
func TestLiveRouteToolChangeCapability(t *testing.T) {
	for _, id := range routeCapabilityModels {
		t.Run(id, func(t *testing.T) {
			req := liveCallRequest(t, OpenAIChat)
			probe, err := ProbeToolChanges(t.Context(), Model{ID: id, Endpoint: req.Model.Endpoint}, req.Time)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %+v", id, probe)
			checkRouteProbe(t, probe)
		})
	}
}

func liveCallRequest(t *testing.T, kind Kind) CallRequest {
	t.Helper()
	for _, name := range []string{liveBaseURLEnv, liveKeyFileEnv, liveModelEnv} {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is unset; run this proof by hand with prove-live-gateway.sh", name)
		}
	}
	return CallRequest{
		Model: Model{
			Endpoint: Endpoint{Kind: kind, BaseURL: liveBaseURL(os.Getenv(liveBaseURLEnv), kind), Token: fileToken(os.Getenv(liveKeyFileEnv))},
			ID:       os.Getenv(liveModelEnv), Price: livePrice,
		},
		OutputTokens: 2000, Time: min(runnerTime(t), 2*time.Minute),
	}
}
