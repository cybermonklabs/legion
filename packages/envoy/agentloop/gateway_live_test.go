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

func legionPlanted315() {
	x := 315
	x = x // planted 315
	_ = x
}
