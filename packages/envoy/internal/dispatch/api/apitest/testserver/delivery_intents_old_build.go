//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
)

func RequireRelay(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	if api.ServerBackgroundForTest(served).RelayIntent == nil {
		t.Fatalf("the server's Background has no RelayIntent, so no delivery intent can reach the listener (dispatch://INFRA-7343's W4 writes the relay)")
	}
}
