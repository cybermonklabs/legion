package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestAgentBodyKeepsTheCompactProtocol(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		code    apicode.Code
		message string
		want    string
	}{
		{"frame", apicode.AgentRowSkipped, "required row 1 did not land", `{"code":"ROW_SKIPPED","message":"required row 1 did not land"}`},
		{"canonical v2 name", apicode.ParentCycle, "the write route refused the approved change", `{"code":"ISSUE_CYCLE","message":"the write route refused the approved change"}`},
		{"escaped message", apicode.AgentCallRefused, "a <b> & \"c\" é\u2028\n", `{"code":"CALL_REFUSED","message":"a \u003cb\u003e \u0026 \"c\" é\u2028\n"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := agentBody(row.code, row.message); string(got) != row.want {
				t.Errorf("body = %q, want %q", got, row.want)
			}
		})
	}
}

func TestAgentFramesKeepTheirProtocolBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		body    any
		refusal *agentwire.Error
		want    string
	}{
		{"success", json.RawMessage(`{"freed":2}`), nil, `{"body":{"freed":2}}`},
		{"empty body", struct{}{}, nil, `{"body":{}}`},
		{"empty reason", nil, agentError(apicode.Unauthorized, "no secret", ""), `{"error":{"code":"UNAUTHORIZED","message":"no secret"}}`},
		{"reason", nil, agentError(apicode.AgentGrantEnded, "signed out", "SESSION_ENDED"), `{"error":{"code":"GRANT_ENDED","message":"signed out","reason":"SESSION_ENDED"}}`},
		{"refusal takes precedence", func() {}, agentError(apicode.Unauthorized, "no secret", ""), `{"error":{"code":"UNAUTHORIZED","message":"no secret"}}`},
		{"unencodable success", func() {}, nil, `{"error":{"code":"INTERNAL","message":"encode the agent answer"}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := agentFrame(row.body, row.refusal, 4096)
			if err != nil || string(got) != row.want {
				t.Errorf("frame = %q, %v; want %q", got, err, row.want)
			}
		})
	}
}

func TestAgentFrameBoundsTheEncodedEnvelope(t *testing.T) {
	t.Parallel()
	const limit = 128
	padding := strings.Repeat("x", limit-len(`{"body":{"pad":""}}`))
	atLimit := `{"body":{"pad":"` + padding + `"}}`
	got, err := agentFrame(json.RawMessage(`{"pad":"`+padding+`"}`), nil, limit)
	if err != nil || len(got) != limit || string(got) != atLimit {
		t.Fatalf("frame at the limit = %q, %v; want %q", got, err, atLimit)
	}
	for _, row := range []struct {
		name    string
		body    any
		refusal *agentwire.Error
	}{
		{"success one byte over", json.RawMessage(`{"pad":"` + padding + `x"}`), nil},
		{"refusal over", nil, agentError(apicode.AgentGrantEnded, strings.Repeat("x", limit), "SESSION_ENDED")},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := agentFrame(row.body, row.refusal, limit)
			const want = `{"error":{"code":"TOO_LARGE","message":"answer exceeds 128 bytes"}}`
			if err != nil || string(got) != want {
				t.Errorf("oversized frame = %q, %v; want %q", got, err, want)
			}
		})
	}
}

func TestAgentRefusalCodesAreReadBackByTheirFrameNames(t *testing.T) {
	t.Parallel()
	for _, code := range []apicode.Code{apicode.AgentStaleLease, apicode.AgentGrantEnded, apicode.AgentCallRefused} {
		if got, ok := agentFrameCodes[agentError(code, "a refusal", "").Code]; !ok || got != code {
			t.Errorf("the refusal of %s reads back as %s (%t)", code, got, ok)
		}
	}
}

//nolint:paralleltest // each of its subtests swaps the default logger (captureLog, logtest.SetDefault).
func TestAgentRefusalRejectsCodesWithNoAgentName(t *testing.T) {
	const canary = "canary-from-invalid-agent-refusal"
	for _, row := range []struct {
		name string
		code apicode.Code
	}{
		{"zero", apicode.Code{}},
		{"v1 only", apicode.APIV1Ended},
		{"server", apicode.SigninFailed},
		{"relayed", apicode.Relayed("PEER_FAILURE", 502)},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := captureLog(t)
			got, err := agentFrame(nil, agentError(row.code, canary, canary), 4096)
			const want = `{"error":{"code":"INTERNAL","message":"internal server error"}}`
			if err != nil || string(got) != want {
				t.Errorf("invalid refusal = %q, %v; want %q", got, err, want)
			}
			logs := logged.String()
			if !strings.Contains(logs, "level=ERROR") || !strings.Contains(logs, "going_agent_frames_test.go:") {
				t.Errorf("invalid-code log = %q, want an ERROR line naming the caller's site", logs)
			}
			if strings.Contains(logs, canary) {
				t.Error("invalid-code log contains the refused message or reason")
			}
		})
	}
}
