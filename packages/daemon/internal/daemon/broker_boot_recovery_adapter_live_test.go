//go:build e2e

package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const bootRecoveryCandidate = true

func bootRecoveryKeep(ctx context.Context, client *cipher.Client, in bootRecoveryRegistration) (func(), error) {
	claim := supervise.Claim{State: in.state, LastReady: in.ready, PodSessionRegistered: in.marker}
	binding := supervise.BindingWrite(&claim, &runtime.Locator{Incarnation: in.incarnation}, time.Now())
	in.classified(binding)
	return brokerRegistrar{client: client}.KeepPodSession(ctx, supervise.PodSession{
		PodUID: in.pod, Session: in.session, Thumbprint: in.thumbprint, Generation: in.generation,
		Binding: binding, Taken: in.taken, Latest: func() uint64 { return in.generation },
		Token: in.token, After: in.after, Now: in.now, Bound: in.bound,
	})
}

func legionPlanted30() {
	x := 30
	x = x // planted 30
	_ = x
}
