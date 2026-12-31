//go:build testhooks

package apitest

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func RequireAgentCode(t *testing.T, err error, code string) {
	t.Helper()
	var wire *agentwire.Error
	var refusal *apirefusal.AgentRefusal
	switch {
	case errors.As(err, &wire) && wire.Code == code:
	case errors.As(err, &refusal) && refusal.Code == code:
	default:
		t.Fatalf("agent call = %v, want %s", err, code)
	}
}
