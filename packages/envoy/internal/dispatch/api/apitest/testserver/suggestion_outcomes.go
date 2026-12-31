//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
)

func SafeHorizon(t *testing.T, srv *api.ServerForTest) int64 {
	t.Helper()
	safe, err := api.ServerHorizonForTest(srv).Await(t.Context())
	if err != nil {
		t.Fatalf("await the safe horizon: %v", err)
	}
	return safe
}
