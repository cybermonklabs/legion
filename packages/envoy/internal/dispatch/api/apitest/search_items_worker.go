//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty/dutytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func RunWokenLoop(t *testing.T, build func(ctx context.Context) duty.WokenLoop) *dutytest.Run {
	t.Helper()
	return dutytest.RunWoken(t, dutytest.Loop{
		Name:     "the loop",
		Build:    build,
		Within:   poolguard.WithTransactionTracking,
		Register: func(end func()) { testcleanup.Add(t, end) },
	})
}

func RestAfter(t *testing.T, run *dutytest.Run, passes int64, what string) {
	t.Helper()
	for {
		wait := run.Next(t, what)
		if wait.Passes < passes {
			continue
		}
		if wait.OK {
			t.Fatalf("%s: after %d passes the worker arms a timer for %v, want a rest", what, wait.Passes, wait.At)
		}
		return
	}
}
