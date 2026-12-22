package protocols

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// A binary that imports this package runs each of the three protocols it registers: the run
// reaches the model service, which here refuses every call, instead of being refused for want
// of an SDK before any call.
func TestEachRegisteredProtocolRuns(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"type":"invalid_request_error","message":"refused"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(service.Close)
	for _, kind := range []agentloop.Kind{agentloop.AnthropicMessages, agentloop.AzureAnthropic, agentloop.OpenAIResponses} {
		t.Run(string(kind), func(t *testing.T) {
			result, err := agentloop.Run(context.Background(), agentloop.Request{
				Model: agentloop.Model{
					Endpoint: agentloop.Endpoint{Kind: kind, BaseURL: service.URL, Token: func(context.Context) (string, error) { return "token", nil }},
					ID:       "model",
				},
				Input:  []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: "hello"}}}},
				Bounds: agentloop.Bounds{Time: 10 * time.Second, Calls: 1, OutputTokens: 16},
			})
			if err != nil && strings.Contains(err.Error(), "links no SDK") {
				t.Fatalf("Run refused %s: %v", kind, err)
			}
			if result.Status != http.StatusBadRequest {
				t.Fatalf("Run answered %+v, %v; want the model service's 400", result, err)
			}
		})
	}
}
