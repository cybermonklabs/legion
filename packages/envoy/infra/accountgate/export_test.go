package accountgate

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// KindsGateWaiting is KindsGate with another time than 20 minutes for the logins from before to end.
func KindsGateWaiting(ctx context.Context, kubeconfig string, r KindsRequest, now clock.Clock, say func(line string), wait time.Duration) error {
	return letKindsGo(ctx, kubeconfig, r, now, say, wait)
}

// GateWaiting is Gate with another time than 20 minutes for the logins from before to end.
func GateWaiting(ctx context.Context, kubeconfig string, r Request, last Passed, now clock.Clock, say func(line string), wait time.Duration) (Passed, error) {
	return letHubGo(ctx, kubeconfig, r, last, now, say, wait)
}
