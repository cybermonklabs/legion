package claudecode_test

import (
	"encoding/json"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func TestAProtocolErrorCodeNeverReadsAsTheModelAPIsHTTPStatus(t *testing.T) {
	t.Parallel()
	const (
		retry529  = `{"type":"system","subtype":"api_retry","attempt":10,"max_retries":10,"error_status":529,"error":"overloaded"}`
		failed429 = `{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"total_cost_usd":0,"terminal_reason":"api_error","origin":{"kind":"human"}}`
	)
	yes := true
	for name, tc := range map[string]struct {
		messages []string
		failure  error
		want     journal.TurnError
	}{
		"a protocol error that names 429 alone": {
			failure: &acp.RequestError{Code: 429, Message: "request refused"},
			want:    journal.TurnError{Code: "acp_429", Message: "request refused"},
		},
		"a retried 529 that ends in a protocol error that names 529": {
			messages: []string{retry529},
			failure:  &acp.RequestError{Code: 529, Message: "request refused"},
			want:     journal.TurnError{Code: "acp_529", Message: "request refused"},
		},
		"a retried 529 whose terminal result names 429": {
			messages: []string{retry529, failed429},
			failure:  &acp.RequestError{Code: -32603, Message: "Internal error: API Error: 429 Too Many Requests.", Data: json.RawMessage(`{"errorKind":"server_error"}`)},
			want:     journal.TurnError{Code: "429", Message: "API Error: 429 Too Many Requests.", Retryable: &yes},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			claude, _ := prepare(t)
			for _, message := range tc.messages {
				raw(claude, message)
			}
			got := claude.Ending(acp.PromptResponse{}, tc.failure)
			want := journal.Ending{Reason: launcherwire.EndReasonFailed, Error: tc.want}
			if gotJSON, wantJSON := asJSON(t, got), asJSON(t, want); gotJSON != wantJSON {
				t.Fatalf("the ending is %s, want %s: the daemon counts a code of 429 or 529 as the model API's HTTP status", gotJSON, wantJSON)
			}
		})
	}
}
