//go:build e2e

package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// bootRecoveryCandidate says which side of TestBrokerBootRecoveryLive this adapter is: this file
// is the candidate's. scripts/e2e/broker-boot-recovery.sh writes the base's adapter
// (scripts/e2e/lib/broker-boot-recovery-base.go.txt) in this file's place in a base tree.
const bootRecoveryCandidate = true

// bootRecoveryKeep hands one registration to the daemon's own registrar (brokerRegistrar over
// cipher.Client), marked a binding write or not by supervise.BindingWrite from the claim's
// record, as Machine.ensureRegistered marks it, with Binding, Now and Taken set as that function
// sets them. It is the one difference between the two sides.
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
