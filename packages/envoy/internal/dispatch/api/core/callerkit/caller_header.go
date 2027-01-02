package callerkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
)

// KeepHeldCaller is the function that puts back the caller that ctx's request holds now, whatever is
// held on it in between. A write that runs again calls it before each run, so an answer never names a
// person whom only an earlier run accepted.
func KeepHeldCaller(ctx context.Context) (putBack func()) {
	held := sightkit.HeldCallerOf(ctx)
	if held == nil {
		return func() {}
	}
	actor, human, resolved := held.Caller()
	return func() {
		held.Guard.Lock()
		held.Resolved, held.Actor, held.Human = resolved, actor, human
		held.Guard.Unlock()
	}
}
