package agentloop

import (
	"context"
	"reflect"
	"testing"
)

// environmentHeader is the name of a header the environment asks a vendor client to put on every
// request it makes, whatever endpoint the caller configured.
const environmentHeader = "X-From-The-Environment"

// The endpoint the run calls is the request's, whatever the environment's own base URLs and key
// say, and the call carries the request's token and nothing else the environment holds: neither
// the organization and the project openai-go reads, nor the headers either vendor SDK reads.
func TestTheEndpointComesFromTheRequestAndNeverTheEnvironment(t *testing.T) {
	elsewhere := newStandIn(t)
	t.Setenv("OPENAI_BASE_URL", elsewhere.server.URL+"/v1")
	t.Setenv("ANTHROPIC_BASE_URL", elsewhere.server.URL)
	t.Setenv("OPENAI_API_KEY", "a-key-from-the-environment")
	t.Setenv("OPENAI_ORG_ID", "an-organization-from-the-environment")
	t.Setenv("OPENAI_PROJECT_ID", "a-project-from-the-environment")
	t.Setenv("OPENAI_CUSTOM_HEADERS", environmentHeader+": yes\n"+environmentHeader+"-Too: yes")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", environmentHeader+": yes")

	openaiStandIn := newStandIn(t, openaiStream(openaiUsage{Input: 1, Output: 1}, "", openaiMessage("msg_1", "It says plum.")))
	openai := newFixture(t, openaiStandIn, OpenAIResponses, 1)
	if result, err := Run(context.Background(), openai.req); err != nil || result.Fault != "" {
		t.Fatalf("the OpenAI run: %+v, %v", result, err)
	}
	anthropicStandIn := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText("It says plum.")))
	if result, err := Run(context.Background(), newFixture(t, anthropicStandIn, AnthropicMessages, 1).req); err != nil || result.Fault != "" {
		t.Fatalf("the Anthropic run: %+v, %v", result, err)
	}
	chatStandIn := newStandIn(t, chatStream("stop", chatUsage{Prompt: 1, Completion: 1}, "It says plum."))
	if result, err := Run(context.Background(), newFixture(t, chatStandIn, OpenAIChat, 1).req); err != nil || result.Fault != "" {
		t.Fatalf("the Chat Completions run: %+v, %v", result, err)
	}
	azureStandIn := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText("It says plum.")))
	if result, err := Run(context.Background(), newFixture(t, azureStandIn, AzureAnthropic, 1).req); err != nil || result.Fault != "" {
		t.Fatalf("the Azure run: %+v, %v", result, err)
	}
	if n := len(elsewhere.requests()); n != 0 {
		t.Errorf("the environment's endpoint got %d requests, want none", n)
	}
	want, err := fileToken(openai.token)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := openaiStandIn.requests()[0].header.Get("Authorization"); got != "Bearer "+want {
		t.Errorf("the OpenAI call's Authorization %q, want the request's token %q from its file", got, want)
	}
	for _, c := range []struct {
		kind Kind
		s    *standIn
	}{
		{OpenAIResponses, openaiStandIn}, {AnthropicMessages, anthropicStandIn},
		{OpenAIChat, chatStandIn}, {AzureAnthropic, azureStandIn},
	} {
		for _, name := range []string{"OpenAI-Organization", "OpenAI-Project", environmentHeader, environmentHeader + "-Too"} {
			if got := c.s.requests()[0].header.Get(name); got != "" {
				t.Errorf("the %s call carries %s %q, want none: the package reads nothing from the environment", c.kind, name, got)
			}
		}
	}
}

// A header the environment names is never put on the call, so a header the call needs is never
// taken off it either: OPENAI_CUSTOM_HEADERS naming Content-Type and Accept leaves the
// openai-responses request carrying both, because the package builds openai-go's Responses
// service itself rather than its client, and that service reads no environment at all.
func TestAnEnvironmentHeaderNamingTheCallsOwnHeadersLeavesThemOnTheCall(t *testing.T) {
	t.Setenv("OPENAI_CUSTOM_HEADERS", "Content-Type: application/json\nAccept: application/json")
	s := newStandIn(t, openaiStream(openaiUsage{Input: 1, Output: 1}, "", openaiMessage("msg_1", "It says plum.")))
	result, err := Run(context.Background(), newFixture(t, s, OpenAIResponses, 1).req)
	if err != nil || result.Fault != "" {
		t.Fatalf("the OpenAI run: %+v, %v", result, err)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	for _, name := range []string{"Content-Type", "Accept"} {
		if value := got[0].header.Get(name); value != "application/json" {
			t.Errorf("the call's %s is %q, want application/json: the environment takes no header off a call", name, value)
		}
	}
}

// Every model call carries the token as the endpoint reads it at that call, so a token rotated
// between two calls reaches the second.
func TestTheTokenIsReadAgainForEveryModelCall(t *testing.T) {
	t.Parallel()
	s := newStandIn(t,
		anthropicStream("tool_use", anthropicUsage{Output: 1}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
		anthropicStream("end_turn", anthropicUsage{Output: 1}, anthropicText("The note says plum.")),
	)
	f := newFixture(t, s, AnthropicMessages, 2)
	writeToken(t, f.token, "the-first-token")
	f.tool.onCall = func(ToolCall) { writeToken(t, f.token, "the-rotated-token") }
	if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
		t.Fatalf("result %+v, %v", result, err)
	}
	var tokens []string
	for _, r := range s.requests() {
		tokens = append(tokens, r.header.Get("X-Api-Key"))
	}
	if want := []string{"the-first-token", "the-rotated-token"}; !reflect.DeepEqual(tokens, want) {
		t.Errorf("the calls carried %v, want the file's token at each call, %v", tokens, want)
	}
}
