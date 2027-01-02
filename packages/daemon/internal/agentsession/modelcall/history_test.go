package modelcall

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestInputRefusalRebuildsOnceWithoutOpaqueItems(t *testing.T) {
	for _, tc := range []struct {
		name, detail string
		refuseTwice  bool
		want         int
	}{
		{"recovers", `messages.1.content.0: Invalid signature in thinking block`, false, 2},
		{"stops", `input[1].encrypted_content is invalid`, true, 2},
		{"not history", `invalid temperature`, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := request()
			req.Prefix = new(agentloop.RequestPrefix)
			req.History = []agentloop.Message{{Role: agentloop.Assistant, Blocks: []agentloop.Block{
				{Kind: agentloop.ThinkingBlock, Text: "thought", Signature: "opaque"},
				{Kind: agentloop.TextBlock, Text: "keep this"},
			}}}
			var calls, records int
			client := Client{Model: func(_ context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
				calls++
				if calls == 2 {
					if records != 1 || req.Prefix != nil || len(req.History[0].Blocks) != 1 || req.History[0].Blocks[0].Text != "keep this" {
						t.Fatalf("retry did not fence and rebuild: %d records, request %+v", records, req)
					}
					if !tc.refuseTwice {
						return agentloop.CallResult{}, nil
					}
				}
				return agentloop.CallResult{Fault: agentloop.FaultProviderError, Status: 400, Detail: tc.detail}, nil
			}}
			route := Route{Model: agentloop.Model{ID: "test", Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages}}}
			out, err := client.Call(t.Context(), []Route{route}, 0, same(req), func(Attempt) error { records++; return nil })
			if err != nil || calls != tc.want || records != calls {
				t.Fatalf("calls=%d records=%d, error=%v, want %d calls and records", calls, records, err, tc.want)
			}
			if tc.refuseTwice && out.Answer != nil || !tc.refuseTwice && out.Answer == nil {
				t.Fatalf("unexpected outcome: %+v", out)
			}
		})
	}
}

func TestRefusedNativeOpeningIsNotSentAgainAfterStrippingThinking(t *testing.T) {
	req := request()
	req.History = []agentloop.Message{
		{Role: agentloop.Assistant, Blocks: []agentloop.Block{{Kind: agentloop.CompactionBlock, Encrypted: "native"}}},
		{Role: agentloop.Assistant, Blocks: []agentloop.Block{
			{Kind: agentloop.ThinkingBlock, Signature: "opaque"},
			{Kind: agentloop.TextBlock, Text: "visible answer"},
		}},
	}
	var calls int
	client := Client{Model: func(_ context.Context, _ agentloop.CallRequest) (agentloop.CallResult, error) {
		calls++
		return agentloop.CallResult{Fault: agentloop.FaultProviderError, Status: 400, Detail: "input[0].encrypted_content is invalid"}, nil
	}}
	out, err := client.Call(t.Context(), []Route{{Model: agentloop.Model{ID: "test"}}}, 0, same(req), nil)
	if err != nil || calls != 1 || out.Code != event.CodeHistoryRefused || len(out.Attempts) != 1 ||
		out.Attempts[0].HistoryRefusal != event.HistoryRefusedPlain {
		t.Fatalf("native refusal called the provider %d times, outcome %+v, error %v", calls, out, err)
	}
}

func TestHistoryRefusalFromProviderErrorBody(t *testing.T) {
	const (
		responses = agentloop.OpenAIResponses
		chat      = agentloop.OpenAIChat
		anthropic = agentloop.AnthropicMessages
		refused   = event.CodeHistoryRefused
	)
	for _, tc := range []struct {
		name   string
		kind   agentloop.Kind
		body   string
		want   event.TurnCode
		opaque string
	}{
		{"verification", responses, `{"error":{"code":"invalid_encrypted_content","message":"The encrypted content for item rs_abc could not be verified.","param":"input","type":"invalid_request_error"}}`, refused, "encrypted_content"},
		{"organization", responses, `{"error":{"code":"invalid_encrypted_content","message":"Encrypted content organization_id did not match the target organization","param":"input","type":"invalid_request_error"}}`, refused, "encrypted_content"},
		{"missing output", responses, `{"error":{"message":"No tool output found for function call call_abc.","param":"input","type":"invalid_request_error"}}`, refused, ""},
		{"missing call", chat, `{"error":{"message":"No tool call found for function call output call_abc.","param":"messages","type":"invalid_request_error"}}`, refused, ""},
		{"signature", anthropic, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid signature in thinking block"}}`, refused, "signature"},
		{"bad model", responses, `{"error":{"message":"The requested model 'test' does not exist.","param":"model","type":"invalid_request_error"}}`, event.CodeProviderError, ""},
		{"unsupported parameter", chat, `{"error":{"code":"unsupported_parameter","message":"Unsupported parameter: 'temperature' is not supported with this model.","param":"temperature","type":"invalid_request_error"}}`, event.CodeProviderError, ""},
		{"content policy", responses, `{"error":{"code":"invalid_prompt","message":"Invalid prompt: your prompt was flagged as potentially violating our usage policy.","type":"invalid_request_error"}}`, event.CodeProviderError, ""},
		{"context window", responses, `{"error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model.","param":"input","type":"invalid_request_error"}}`, event.CodeContextOverflow, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := newStandIn(t, func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, tc.body)
			})
			req := request()
			if tc.opaque != "" {
				block := agentloop.Block{Kind: agentloop.ThinkingBlock, Text: "thinking", Signature: "some-signature"}
				if tc.kind == responses {
					block = agentloop.Block{Kind: agentloop.ReasoningBlock, ItemID: "rs_abc", Encrypted: "some-ciphertext"}
				}
				req.History = []agentloop.Message{
					{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "first question"}}},
					{Role: agentloop.Assistant, Blocks: []agentloop.Block{block, {Kind: agentloop.TextBlock, Text: "first answer"}}},
				}
			}
			route := Route{Model: agentloop.Model{ID: "test", Endpoint: agentloop.Endpoint{
				Kind: tc.kind, BaseURL: model.server.URL, Token: func(context.Context) (string, error) { return "key", nil },
			}}}
			out, err := (Client{}).Call(t.Context(), []Route{route}, 0, same(req), nil)
			if err != nil || out.Code != tc.want {
				t.Fatalf("code = %q, error = %v; want %q; attempts = %+v", out.Code, err, tc.want, out.Attempts)
			}
			model.mu.Lock()
			defer model.mu.Unlock()
			wantCalls := 1
			if tc.opaque != "" {
				wantCalls = 2
			}
			if len(model.bodies) != wantCalls {
				t.Fatalf("sent %d HTTP requests, want %d", len(model.bodies), wantCalls)
			}
			if tc.opaque != "" {
				switch tc.kind {
				case responses:
					if !strings.Contains(string(model.bodies[0]), `"encrypted_content":"some-ciphertext"`) ||
						strings.Contains(string(model.bodies[1]), `"encrypted_content":"some-ciphertext"`) {
						t.Fatalf("did not remove encrypted history from retry: %s", model.bodies)
					}
				case anthropic:
					if !strings.Contains(string(model.bodies[0]), `"signature":"some-signature"`) ||
						strings.Contains(string(model.bodies[1]), `"signature":"some-signature"`) {
						t.Fatalf("did not remove thinking signature from retry: %s", model.bodies)
					}
				}
				if out.Attempts[0].HistoryRefusal != event.HistoryRefusedOpaque ||
					out.Attempts[1].HistoryRefusal != event.HistoryRefusedPlain ||
					!strings.Contains(string(model.bodies[1]), "first answer") {
					t.Fatalf("did not persist both refusals and keep portable history: %+v", out.Attempts)
				}
			}
		})
	}
}

func TestClientNeverSendsAWindowAlreadyRefused(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		routes := []Route{{Model: agentloop.Model{ID: "blocked"}}}
		if fallback {
			routes = append(routes, Route{Model: agentloop.Model{ID: "another"}})
		}
		var sent []string
		client := Client{Model: func(_ context.Context, req agentloop.CallRequest) (agentloop.CallResult, error) {
			sent = append(sent, req.Model.ID)
			return agentloop.CallResult{}, nil
		}}
		out, err := client.Call(t.Context(), routes, 0, func(route Route) (Request, error) {
			req := request()
			req.RefusedHistory = route.Model.ID == "blocked"
			return req, nil
		}, nil)
		if err != nil || len(out.Attempts) == 0 || out.Attempts[0].Err != ErrHistoryNeedsCompaction {
			t.Fatalf("fallback %v: result %+v, error %v", fallback, out, err)
		}
		if !fallback && (len(sent) != 0 || out.Code != event.CodeHistoryRefused) {
			t.Fatalf("resubmitted a refused request or lost the reason: sent %v, outcome %+v", sent, out)
		}
		if fallback && (len(sent) != 1 || sent[0] != "another" || out.Answer == nil) {
			t.Fatalf("did not send only the unaffected route: sent %v, outcome %+v", sent, out)
		}
	}
}
