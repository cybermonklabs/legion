package modelcall

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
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
