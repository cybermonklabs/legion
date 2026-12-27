package codexacp

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	codeAuthRequired  = -32000
	codeQuotaExceeded = -32003
)

// TurnError reads the error of a failed Codex prompt. code is the JSON-RPC error code, message its
// message, and data its data member, which may be empty. It answers nil where the failure is not the
// model's.
//
// codex-acp puts Codex's own error kind in data.codexErrorInfo, with the model's HTTP status where
// Codex names one. Two refusals come with a code of their own and no kind. An authentication refusal
// (-32000) stands for an HTTP 401 and for Codex's kind "unauthorized" alike, and an exhausted quota
// or spend limit (-32003) carries at most the quota it exhausted, so neither has a status to keep.
func TurnError(code int, message string, data json.RawMessage) *shimwire.PromptError {
	switch code {
	case codeAuthRequired, codeQuotaExceeded:
		return &shimwire.PromptError{Message: "Codex reported a provider error: " + message}
	}
	var failure struct {
		Info json.RawMessage `json:"codexErrorInfo"`
	}
	if json.Unmarshal(data, &failure) != nil {
		return nil
	}
	var kind string
	if json.Unmarshal(failure.Info, &kind) == nil {
		return namedError(kind)
	}
	var detail map[string]*struct {
		HTTPStatus *int `json:"httpStatusCode"`
	}
	if json.Unmarshal(failure.Info, &detail) != nil || len(detail) != 1 {
		return nil
	}
	for kind, body := range detail {
		switch kind {
		case "httpConnectionFailed", "responseStreamConnectionFailed", "responseStreamDisconnected", "responseTooManyFailedAttempts":
			if body != nil {
				return connectionError(body.HTTPStatus)
			}
		}
	}
	return nil
}

func namedError(kind string) *shimwire.PromptError {
	switch kind {
	case "cyberPolicy":
		return &shimwire.PromptError{Message: "Codex reported a failed turn", Code: "cyber_policy"}
	case "usageLimitExceeded", "rateLimitExceeded", "flexUnavailable", "serverOverloaded", "modelNotFound",
		"policyCapacityUnavailable", "internalServerError", "unauthorized", "badRequest":
		return &shimwire.PromptError{Message: "Codex reported a failed turn"}
	}
	return nil
}

func connectionError(status *int) *shimwire.PromptError {
	switch {
	case status == nil:
		return &shimwire.PromptError{Message: "Codex reported a failed turn"}
	case *status < 400 || *status >= 600:
		return nil
	}
	return &shimwire.PromptError{
		Message:    fmt.Sprintf("Codex reported a provider error (HTTP %d)", *status),
		HTTPStatus: *status,
		Retryable:  *status == 429 || *status >= 500,
	}
}
