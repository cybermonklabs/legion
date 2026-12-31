package accountgate

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// KindsGateWaiting is KindsGate with another time than 20 minutes for the logins from before to end, and
// none for a copy to connect again.
func KindsGateWaiting(ctx context.Context, kubeconfig string, r KindsRequest, start *Start, now clock.Clock, say func(line string), wait time.Duration) error {
	return letKindsGo(ctx, kubeconfig, r, start, now, say, pace{logins: wait})
}

// KindsShownNow is KindsShown with no time for a copy to connect again.
func KindsShownNow(ctx context.Context, kubeconfig string, r KindsRequest, now clock.Clock, say func(line string)) error {
	return awaitShown(ctx, kubeconfig, r, now, say, pace{logins: livePace.logins})
}

// TimesLookNow is TimesLook with no time for a copy to connect again.
func TimesLookNow(ctx context.Context, kubeconfig string, hub Hub, job Job, start *Start, now clock.Clock, say func(line string)) error {
	return lookAhead(ctx, kubeconfig, hub, job, start, now, say, pace{logins: livePace.logins})
}

// GateWaiting is Gate as KindsGateWaiting is KindsGate.
func GateWaiting(ctx context.Context, kubeconfig string, r Request, last Passed, now clock.Clock, say func(line string), wait time.Duration) (Passed, error) {
	return letHubGo(ctx, kubeconfig, r, last, now, say, pace{logins: wait})
}
