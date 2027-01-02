//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func WireError(refusal *apirefusal.AgentRefusal) error {
	if refusal == nil {
		return nil
	}
	return &agentwire.Error{Code: refusal.Code, Message: refusal.Message, Reason: refusal.Reason}
}
