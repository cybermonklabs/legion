//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
)

func SettleServed(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	AwaitBackgroundWrites(t, served)
	SafeHorizon(t, served)
}
