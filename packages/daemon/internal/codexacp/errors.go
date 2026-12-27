package codexacp

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	codeAuthRequired  = -32000
	codeQuotaExceeded = -32003
	codeInternalError = -32603
)

var errorKind = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

// TurnError reads the error of a failed Codex prompt. code is the JSON-RPC error code, message its message, and data its
// data member, which may be empty. It answers nil where no turn ended: the adapter refused the request, or Codex died,
// which AgentLost tells.
//
// codex-acp puts Codex's own error kind in data.codexErrorInfo, with the model's HTTP status where Codex names one. A
// failed turn is an error also where neither is known. Two refusals come with a code of their own and no kind. An
// authentication refusal (-32000) stands for an HTTP 401 and for Codex's kind "unauthorized" alike, and an exhausted
// quota or spend limit (-32003) carries at most the quota it exhausted, so neither has a status to keep.
func TurnError(code int, message string, data json.RawMessage) *shimwire.PromptError {
	switch code {
	case codeAuthRequired, codeQuotaExceeded:
		return &shimwire.PromptError{Message: "Codex reported a provider error: " + message}
	case codeInternalError:
		return failedTurn(data)
	}
	return nil
}

func failedTurn(data json.RawMessage) *shimwire.PromptError {
	kind, status := failureReason(data)
	if status >= 400 && status < 600 {
		return &shimwire.PromptError{
			Message:    fmt.Sprintf("Codex reported a provider error (HTTP %d)", status),
			HTTPStatus: status,
			Retryable:  status == 429 || status >= 500,
		}
	}
	failure := &shimwire.PromptError{Message: "Codex reported a failed turn"}
	if errorKind.MatchString(kind) {
		failure.Message += " (" + kind + ")"
	}
	if kind == "cyberPolicy" {
		failure.Code = "cyber_policy"
	}
	return failure
}

func failureReason(data json.RawMessage) (kind string, status int) {
	var failure struct {
		Info json.RawMessage `json:"codexErrorInfo"`
	}
	if json.Unmarshal(data, &failure) != nil || json.Unmarshal(failure.Info, &kind) == nil {
		return kind, 0
	}
	var detail map[string]struct {
		HTTPStatus int `json:"httpStatusCode"`
	}
	if json.Unmarshal(failure.Info, &detail) != nil || len(detail) != 1 {
		return "", 0
	}
	for name, body := range detail {
		kind, status = name, body.HTTPStatus
	}
	return kind, status
}
