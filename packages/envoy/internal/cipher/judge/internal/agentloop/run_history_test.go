package agentloop

import (
	"bytes"
	"context"
	"reflect"
	"testing"
)

// An OpenAI Responses run of a request that sets no cache field replays every reasoning item of
// the history with its id and encrypted content byte for byte, runs stateless at the model's
// effort within the run's output token bound, marks the end of the history for the cache once,
// sends the first call's reasoning back in the second, offers no tool on the last call, and
// reports each call's output items as the API sent them.
func TestOpenAIResponsesReplaysReasoningItemsByteForByteAndSendsTheStepsReasoningBack(t *testing.T) {
	t.Parallel()
	stepOne := []string{
		openaiReasoning("rs_s1", "gAAAAstep+/one==", "Checking the note"),
		openaiToolCall("fc_s1", "call_s1", toolName, map[string]any{"path": "note.txt"}),
	}
	stepTwo := []string{openaiMessage("msg_s2", "It said plum.")}
	s := newStandIn(t,
		openaiStream(openaiUsage{Input: 1000, CacheWrite: 900, Output: 50, Reasoning: 20}, "", stepOne...),
		openaiStream(openaiUsage{Input: 1100, Cached: 900, Output: 30}, "", stepTwo...),
	)
	f := newFixture(t, s, OpenAIResponses, 2)
	f.req.History = openaiHistory()
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" || result.Text != "It said plum." {
		t.Fatalf("result %+v, want the answer and no fault", result)
	}
	got := s.requests()
	if len(got) != 2 {
		t.Fatalf("%d model calls, want 2", len(got))
	}
	for i, r := range got {
		if r.path != "/v1/responses" {
			t.Errorf("call %d went to %s, want /v1/responses", i+1, r.path)
		}
		body := r.decoded(t)
		if body["store"] != false || !reflect.DeepEqual(body["include"], []any{"reasoning.encrypted_content"}) {
			t.Errorf("call %d: store %v, include %v; want a stateless call returning the encrypted reasoning", i+1, body["store"], body["include"])
		}
		if reasoning, _ := body["reasoning"].(map[string]any); reasoning["effort"] != "high" {
			t.Errorf("call %d's reasoning %v, want effort high, the model's", i+1, body["reasoning"])
		}
		if body["max_output_tokens"] != 4000.0 {
			t.Errorf("call %d's max_output_tokens %v, want the run's bound", i+1, body["max_output_tokens"])
		}
		if last := i == 1; (body["tool_choice"] == "none") != last {
			t.Errorf("call %d's tool_choice %v; want none on the last call only", i+1, body["tool_choice"])
		}
		for _, encrypted := range []string{openaiHistoryOne, openaiHistoryTwo} {
			if !bytes.Contains(r.body, []byte(`"encrypted_content":`+quote(encrypted))) {
				t.Errorf("call %d does not carry %s byte for byte", i+1, encrypted)
			}
		}
		var ids, breakpoints []string
		for _, item := range inputItems(t, r) {
			if item["type"] == "reasoning" {
				ids = append(ids, item["id"].(string))
			}
			if countKey(item, "prompt_cache_breakpoint") > 0 {
				breakpoints = append(breakpoints, item["type"].(string)+":"+item["call_id"].(string))
			}
		}
		wantIDs := []string{"rs_h1", "rs_h2"}
		if i == 1 {
			wantIDs = append(wantIDs, "rs_s1")
		}
		if !reflect.DeepEqual(ids, wantIDs) {
			t.Errorf("call %d's reasoning items %v, want %v", i+1, ids, wantIDs)
		}
		if !reflect.DeepEqual(breakpoints, []string{"function_call_output:call_h1"}) {
			t.Errorf("call %d's cache breakpoints %v, want one on the history's last tool result", i+1, breakpoints)
		}
	}
	if !bytes.Contains(got[1].body, []byte(`"encrypted_content":"gAAAAstep+/one=="`)) {
		t.Error("the second call does not carry the first call's reasoning")
	}
	if len(result.Steps) != 2 {
		t.Fatalf("%d steps, want 2", len(result.Steps))
	}
	for i, want := range [][]string{stepOne, stepTwo} {
		var native []string
		for _, item := range result.Steps[i].Native {
			native = append(native, string(item))
		}
		if !reflect.DeepEqual(native, want) {
			t.Errorf("step %d's output items\n%v\nwant them as the API sent them\n%v", i+1, native, want)
		}
	}
}
