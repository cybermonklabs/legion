package claudeacp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acpbridge"
)

// The errors are claude-agent-acp 0.120.1's own answers, copied from the runs of 2026-12-27 with
// Claude Code 2.1.327 and 2.1.355. The 500 is made up, to differ from the raw status beside it.
func TestTurnErrorReadsTheAdaptersAnswers(t *testing.T) {
	t.Parallel()
	serverError := json.RawMessage(`{"errorKind":"server_error"}`)
	overloaded := "Internal error: API Error: 529 Overloaded (stub 529). "
	for name, tc := range map[string]struct {
		err  error
		raw  int
		want acpbridge.TurnFailure
	}{
		"529 in the text": {
			err:  &acp.RequestError{Code: -32603, Message: overloaded, Data: serverError},
			want: acpbridge.TurnFailure{Message: overloaded, HTTPStatus: 529, Code: "server_error"},
		},
		"401 with no number": {
			err:  &acp.RequestError{Code: -32000, Message: "Authentication required"},
			want: acpbridge.TurnFailure{Message: "Authentication required", HTTPStatus: 401},
		},
		"a raw status before the text": {
			err:  &acp.RequestError{Code: -32603, Message: "API Error: 500", Data: serverError},
			raw:  529,
			want: acpbridge.TurnFailure{Message: "API Error: 500", HTTPStatus: 529, Code: "server_error"},
		},
	} {
		if got := TurnError(tc.err, tc.raw); got == nil || *got != tc.want {
			t.Errorf("%s: TurnError = %+v, want %+v", name, got, tc.want)
		}
	}
	// A model error that Claude Code retried can come before each of these, so there is a status.
	for name, err := range map[string]error{
		"no error":          nil,
		"a lost connection": fmt.Errorf("%w: %w", acpclient.ErrLost, errors.New("the pipe closed")),
		"a stopped call":    context.Canceled,
		"nothing sent":      errors.Join(acpclient.ErrNotSent, context.Canceled),
	} {
		if got := TurnError(err, 529); got != nil {
			t.Errorf("%s: TurnError = %+v, want no failed turn", name, got)
		}
	}
}

// The params of these raw messages are the adapter's own, copied from the runs of 2026-12-27 and
// cut to the fields the profile reads. The adapter puts Claude Code's message under "message".
const (
	rawRetry529  = `{"sessionId":"b7aee468","message":{"type":"system","subtype":"api_retry","attempt":1,"error_status":529,"error":"overloaded"}}`
	rawResult529 = `{"sessionId":"b7aee468","message":{"type":"result","subtype":"success","is_error":true,"api_error_status":529}}`
	rawResultOK  = `{"sessionId":"b7aee468","message":{"type":"result","subtype":"success","is_error":false,"api_error_status":null}}`
	rawSteerEcho = `{"sessionId":"35158b76","message":{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Additional instruction: end your final reply with the word MANGO."}]},"isReplay":true}}`
	rawToolUser  = `{"sessionId":"35158b76","message":{"type":"user","message":{"role":"user","content":[{"tool_use_id":"toolu_01","type":"tool_result","content":"SLEPT","is_error":false}]}}}`
)

func TestRawStatus(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]int{rawRetry529: 529, rawResult529: 529, rawResultOK: 0, rawSteerEcho: 0} {
		if got := RawStatus(json.RawMessage(raw)); got != want {
			t.Errorf("RawStatus(%s) = %d, want %d", raw, got, want)
		}
	}
}

// The usage_update that ends a turn names what started the turn. Only a background task's is the
// end of a turn Claude Code began by itself.
func TestEndsAgentTurn(t *testing.T) {
	t.Parallel()
	for origin, want := range map[string]bool{
		`{"kind":"task-notification","producer":"session-task","runId":"0my5igw7x-b7b19ac0"}`: true,
		`{"kind":"human"}`: false,
	} {
		raw := json.RawMessage(`{"sessionId":"d690622a","update":{"sessionUpdate":"usage_update","used":19058,"size":1000000,"_meta":{"_claude/origin":` + origin + `}}}`)
		if got := EndsAgentTurn(acpclient.Update{Kind: "usage_update", Raw: raw}); got != want {
			t.Errorf("EndsAgentTurn with origin %s = %t, want %t", origin, got, want)
		}
	}
	during := json.RawMessage(`{"sessionId":"d690622a","update":{"sessionUpdate":"usage_update","used":18154,"size":1000000,"_meta":{"_claude/model":"anthropic/claude-haiku-5-5"}}}`)
	if EndsAgentTurn(acpclient.Update{Kind: "usage_update", Raw: during}) {
		t.Error("a usage_update from inside a turn ended it")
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

// A steer counts as taken only when Claude Code echoes its text as a user message, and a tool's
// result, which is a user message too, is no such echo.
func TestTookSteer(t *testing.T) {
	t.Parallel()
	const steer = "Additional instruction: end your final reply with the word MANGO."
	if !TookSteer(json.RawMessage(rawSteerEcho), steer) {
		t.Error("the recorded echo of the steer was not read as taken")
	}
	if TookSteer(json.RawMessage(rawSteerEcho), "another steer") {
		t.Error("the echo was read as another steer's")
	}
	if TookSteer(json.RawMessage(rawToolUser), "SLEPT") {
		t.Error("a tool's result was read as a steer taken")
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
