package ohmypi_test

import (
	"encoding/json"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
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
		"a turn whose model API answered 529": {
			failure: answered(`{"message":"529 scripted failure","retryable":true,"httpStatus":529}`),
			want:    journal.TurnError{Code: "529", Message: "529 scripted failure", Retryable: &yes},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, keep := inTheDatabase(t, nil)
			keep(question)
			agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
			agent.Put(conversation, "an old message")
			if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(program.Ending(acp.PromptResponse{}, tc.failure))
			if err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(journal.Ending{Reason: launcherwire.EndReasonFailed, Error: tc.want})
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Fatalf("the ending is %s, want %s: the daemon counts a code of 429 or 529 as the model API's HTTP status", got, want)
			}
		})
	}
}
