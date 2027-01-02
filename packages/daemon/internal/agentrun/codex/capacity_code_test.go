package codex_test

import (
	"encoding/json"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func TestAProtocolErrorCodeNeverReadsAsTheModelAPIsHTTPStatus(t *testing.T) {
	t.Parallel()
	yes := true
	for name, tc := range map[string]struct {
		failure error
		want    journal.TurnError
	}{
		"a protocol error that names 429 alone": {
			failure: &acp.RequestError{Code: 429, Message: "request refused"},
			want:    journal.TurnError{Code: "acp_429", Message: "request refused"},
		},
		"a protocol error that names 529 alone": {
			failure: &acp.RequestError{Code: 529, Message: "request refused"},
			want:    journal.TurnError{Code: "acp_529", Message: "request refused"},
		},
		"a turn whose model API answered 429": {
			failure: &acp.RequestError{Code: -32603, Message: "Internal error", Data: json.RawMessage(`{"message":"Codex turn failed.","codexErrorInfo":{"usageLimitExceeded":{"httpStatusCode":429}}}`)},
			want:    journal.TurnError{Code: "429", Message: "Codex turn failed.", Retryable: &yes},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			want := journal.Ending{Reason: launcherwire.EndReasonFailed, Error: tc.want}
			if got, want := asJSON(t, program.Ending(acp.PromptResponse{}, tc.failure)), asJSON(t, want); got != want {
				t.Fatalf("the ending is %s, want %s: the daemon counts a code of 429 or 529 as the model API's HTTP status", got, want)
			}
		})
	}
}
