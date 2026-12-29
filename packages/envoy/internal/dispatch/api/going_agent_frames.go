package api

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

const agentInternalMessage = "internal server error"

var agentFrameCodes = func() map[string]apicode.Code {
	codes := map[string]apicode.Code{}
	for _, code := range apicode.All() {
		if name := code.FrameName(); name != "" {
			codes[name] = code
		}
	}
	return codes
}()

func agentError(code apicode.Code, message, reason string) *agentwire.Error {
	name := code.FrameName()
	if name == "" {
		name = code.Name()
	}
	if name == "" {
		slog.Error("dispatch: an agent refusal was written with a code the agent socket does not answer",
			"code", code.String(), "site", apirefusal.CallerSite())
		name, message, reason = apicode.InternalError.Name(), agentInternalMessage, ""
	}
	return &agentwire.Error{Code: name, Message: message, Reason: reason}
}

func agentBody(code apicode.Code, message string) json.RawMessage {
	body, _ := json.Marshal(agentError(code, message, ""))
	return body
}

func agentFrame(body any, refusal *agentwire.Error, limit int) ([]byte, error) {
	answer := agentwire.Answer{Error: refusal}
	if refusal == nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			answer.Error = agentError(apicode.InternalError, "encode the agent answer", "")
		} else {
			answer.Body = encoded
		}
	}
	frame, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	if len(frame) > limit {
		return json.Marshal(agentwire.Answer{Error: agentError(apicode.AgentTooLarge, fmt.Sprintf("answer exceeds %d bytes", limit), "")})
	}
	return frame, nil
}
