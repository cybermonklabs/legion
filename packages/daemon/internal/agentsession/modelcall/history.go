package modelcall

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// ReplayScope identifies the route that received a reply. OpenAI Responses binds encrypted
// reasoning to that scope. Both APIs use the scope to track a refusal of their request history.
// No credential value is read here. An account change behind an unchanged endpoint and
// credential selector is handled by the recorded 400 recovery, not guessed from token contents.
func (r Route) ReplayScope() string {
	e := r.Model.Endpoint
	fields := []string{string(e.Kind), r.Model.ID, r.Provider, r.Account, r.APIVersion,
		e.BaseURL, e.Query.Encode(), e.Deployment, r.credentialScope}
	h := sha256.New()
	for _, field := range fields {
		h.Write([]byte(field))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// OpenAI's SDK can retain only the message from an error body, so also recognize the
// provider's history-specific text. Do not retry unrelated 400s such as unsupported settings.
var rejectedHistory = regexp.MustCompile(`(?i)` +
	`invalid_encrypted_content|encrypted[_ ]content.{0,80}(invalid|expired|not issued)|` +
	`encrypted content[^.\n]*(?:could not be (?:verified|decrypted)|organization_id did not match)|` +
	`no tool output found for (?:function|custom tool) call|no tool call found for (?:function|custom tool) call output|` +
	`invalid.{0,16}signature.{0,32}thinking|reasoning.{0,80}required following item|` +
	`["']param["']\s*:\s*["'](?:input|messages)(?:[.\[]|["'])|(?:^|[\s"'])(?:input|messages)(?:\[[0-9]+\]|\.[0-9]+|\s*:)`)

func historyWasRefused(r agentloop.CallResult) bool {
	return r.Fault == agentloop.FaultProviderError && r.Status == http.StatusBadRequest && rejectedHistory.MatchString(r.Detail)
}

// withoutOpaque leaves message positions intact for ToolChanges, but makes the SDK encode a
// fresh prefix. No retry is made when there is nothing to remove, so no rejected body is resent.
func withoutOpaque(req Request) (Request, bool) {
	strip := func(messages []agentloop.Message) ([]agentloop.Message, bool) {
		var out []agentloop.Message
		for i, m := range messages {
			if !slices.ContainsFunc(m.Blocks, opaqueBlock) {
				continue
			}
			if out == nil {
				out = slices.Clone(messages)
			}
			out[i].Blocks = slices.DeleteFunc(slices.Clone(m.Blocks), opaqueBlock)
		}
		if out == nil {
			return messages, false
		}
		return out, true
	}
	history, h := strip(req.History)
	input, i := strip(req.Input)
	req.History, req.Input, req.Prefix = history, input, nil
	return req, h || i
}

func opaqueBlock(b agentloop.Block) bool {
	return b.Kind == agentloop.ReasoningBlock || b.Kind == agentloop.ThinkingBlock
}

func markHistoryRefusal(a *Attempt, opaque bool) {
	if opaque {
		a.HistoryRefusal = event.HistoryRefusedOpaque
	} else {
		a.HistoryRefusal = event.HistoryRefusedPlain
	}
	if !strings.HasPrefix(a.Result.Detail, "provider refused the request history:") {
		a.Result.Detail = "provider refused the request history: " + a.Result.Detail
	}
}
