//go:build testhooks

package apitest

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
)

func RequireAgentCode(t *testing.T, err error, code string) {
	t.Helper()
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) || refusal.Code != code {
		t.Fatalf("agent call = %v, want %s", err, code)
	}
}
