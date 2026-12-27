package claudeacp

import (
	"encoding/json"
	"errors"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
)

// The errors below are the adapter's own answers, copied from the runs of 2026-12-27
// (/work/infra-8609/adapter-runs.md, row 7): claude-agent-acp 0.120.1 with Claude Code 2.1.327
// and 2.1.355.
func TestTurnErrorReadsTheAdaptersAnswers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		err       error
		raw       int
		status    int
		retryable bool
		kind      string
	}{
		{
			name: "529, with no raw message",
			err: &acp.RequestError{Code: -32603, Message: "Internal error: API Error: 529 Overloaded (stub 529). ",
				Data: json.RawMessage(`{"errorKind":"server_error"}`)},
			status: 529, retryable: true, kind: "server_error",
		},
		{
			name:   "401, with no number anywhere in the answer",
			err:    &acp.RequestError{Code: -32000, Message: "Authentication required"},
			status: 401, retryable: false,
		},
		{
			name: "the raw message's status wins over the text",
			err: &acp.RequestError{Code: -32603, Message: "Internal error: API Error: 500 whatever",
				Data: json.RawMessage(`{"errorKind":"server_error"}`)},
			raw: 529, status: 529, retryable: true, kind: "server_error",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := TurnError(tc.err, tc.raw)
			if got == nil {
				t.Fatal("TurnError = nil for the agent's own error")
			}
			if got.HTTPStatus != tc.status || got.Retryable != tc.retryable || got.Code != tc.kind {
				t.Errorf("TurnError = status %d retryable %t code %q, want %d %t %q",
					got.HTTPStatus, got.Retryable, got.Code, tc.status, tc.retryable, tc.kind)
			}
		})
	}
	if TurnError(nil, 0) != nil {
		t.Error("TurnError of no error is not nil")
	}
	if got := TurnError(errors.New("the pipe closed"), 0); got == nil || got.HTTPStatus != 0 || got.Retryable {
		t.Errorf("TurnError of a local failure = %+v, want a message with no status, not retryable", got)
	}
}

// The raw messages below are the adapter's own, from the same runs.
func TestRawStatus(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		raw  string
		want int
	}{
		"a retry notice":         {`{"type":"system","subtype":"api_retry","error_status":529,"error":"overloaded"}`, 529},
		"a turn's result":        {`{"type":"result","subtype":"success","is_error":true,"api_error_status":401}`, 401},
		"one wrapped in message": {`{"message":{"type":"system","subtype":"api_retry","error_status":401}}`, 401},
		"one with no status":     {`{"type":"user","message":{"content":"hi"}}`, 0},
	} {
		if got := RawStatus(json.RawMessage(tc.raw)); got != tc.want {
			t.Errorf("%s: RawStatus = %d, want %d", name, got, tc.want)
		}
	}
}

// A turn Claude Code started by itself ends with a usage_update the adapter marks; an ordinary
// usage_update is not that end.
func TestEndsAgentTurn(t *testing.T) {
	t.Parallel()
	marked := acpclient.Update{Kind: "usage_update", Raw: json.RawMessage(
		`{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":2787,"size":200000,"_meta":{"_claude/origin":{"kind":"task-notification","taskId":"b1"}}}}`)}
	if !EndsAgentTurn(marked) {
		t.Error("the marked usage_update did not end the agent's turn")
	}
	plain := acpclient.Update{Kind: "usage_update", Raw: json.RawMessage(
		`{"sessionId":"s","update":{"sessionUpdate":"usage_update","used":2787,"size":200000}}`)}
	if EndsAgentTurn(plain) {
		t.Error("an ordinary usage_update ended the agent's turn")
	}
	other := acpclient.Update{Kind: "agent_message_chunk", Raw: marked.Raw}
	if EndsAgentTurn(other) {
		t.Error("an update of another kind ended the agent's turn")
	}
}

// The usage_update that ends a turn carries the session's cost and its cumulative tokens. This
// one is the adapter's own, from the background run of 2026-12-27.
func TestReadUsageUpdate(t *testing.T) {
	t.Parallel()
	ending := acpclient.Update{Kind: "usage_update", Raw: json.RawMessage(
		`{"sessionId":"d690622a","update":{"sessionUpdate":"usage_update","used":18522,"size":1000000,` +
			`"cost":{"amount":0.00139113,"currency":"USD"},` +
			`"cumulativeUsage":{"totalTokens":38184,"inputTokens":37960,"outputTokens":224,"cachedReadTokens":32543,"cachedWriteTokens":4120},` +
			`"_meta":{"_claude/origin":{"kind":"human"}}}}`)}
	got, ok := ReadUsageUpdate(ending)
	if !ok {
		t.Fatal("the update that ends a turn carried no usage")
	}
	want := Usage{Input: 37960, Output: 224, CacheRead: 32543, CacheWrite: 4120, Total: 38184, CostUSD: 0.00139113}
	if got != want {
		t.Errorf("ReadUsageUpdate = %+v, want %+v", got, want)
	}

	during := acpclient.Update{Kind: "usage_update", Raw: json.RawMessage(
		`{"sessionId":"d690622a","update":{"sessionUpdate":"usage_update","used":18154,"size":1000000,"_meta":{"_claude/model":"anthropic/claude-haiku-5-5"}}}`)}
	if _, ok := ReadUsageUpdate(during); ok {
		t.Error("an update from inside the turn was read as carrying the turn's usage")
	}
	if _, ok := ReadUsageUpdate(acpclient.Update{Kind: "agent_message_chunk", Raw: ending.Raw}); ok {
		t.Error("an update of another kind was read as carrying usage")
	}
}

// A steer counts as taken only when Claude Code echoes its text as a user message.
func TestTookSteer(t *testing.T) {
	t.Parallel()
	echo := json.RawMessage(`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Additional instruction: include MANGO"}]}}`)
	if !TookSteer(echo, "include MANGO") {
		t.Error("the echo of the steer's text was not read as taken")
	}
	if TookSteer(echo, "include KIWI") {
		t.Error("another steer's text was read as taken")
	}
	assistant := json.RawMessage(`{"type":"assistant","message":{"content":[{"type":"text","text":"include MANGO"}]}}`)
	if TookSteer(assistant, "include MANGO") {
		t.Error("the model's own words were read as the steer taken")
	}
}

// The _meta Legion sends is the shape the adapter reads: emitRawSDKMessages beside options, not
// in it. The live client that drove the runs of 2026-12-27 sends it the same way.
func TestLegionMeta(t *testing.T) {
	t.Parallel()
	meta, err := LegionMeta("/opt/legion/claude-plugin").Meta()
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"claudeCode":{"emitRawSDKMessages":true,"options":{"idleCompaction":false,"permissionPrompts":"none","plugins":[{"path":"/opt/legion/claude-plugin","type":"local"}]}}}`
	if string(body) != want {
		t.Errorf("the _meta is\n%s\nwant\n%s", body, want)
	}
}
