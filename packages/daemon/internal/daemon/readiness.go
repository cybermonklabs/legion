package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
)

// readinessRetry is the boot's wait for an unreachable NATS or Dispatch: one second, doubling,
// capped at one minute, retried forever (bootprobe.Retry's unbounded zero Attempts) — a
// dependency that is merely not up yet never makes the boot give up and exit into the crash a
// supervisor restarts straight back into the same dial (LEGION-580).
var readinessRetry = bootprobe.Retry{Initial: time.Second, Max: time.Minute}

// readinessAttempt adapts attempt to bootprobe.Run's Outcome: passed, retried (with err's own
// text as the Detail bootprobe.Run logs) when transient recognizes the failure, refused at once
// otherwise. Each attempt uses the bound its caller supplies: bootTimeout for the NATS
// readiness check, admissionReconcileBound for the first admission reconcile, and
// catchUpAttemptBound for the catch-up of the roots that run or wait on a person.
// The NATS dial (2 s) and individual Dispatch calls (dispatch.requestTimeout, 10 s)
// keep their own limits. JetStream uses the attempt deadline instead of its 5 s default.
// The reconcile's Postgres transaction also uses the attempt deadline, so an unresponsive
// database cannot hang the boot before bootprobe.Run reports the result.
func readinessAttempt(attempt func(context.Context) error, bound time.Duration, transient func(error) bool) func(context.Context) bootprobe.Outcome {
	return func(ctx context.Context) bootprobe.Outcome {
		bounded, cancel := context.WithTimeout(ctx, bound)
		defer cancel()
		err := attempt(bounded)
		if err == nil {
			return bootprobe.Outcome{Passed: true}
		}
		if transient(err) {
			return bootprobe.Outcome{Detail: err.Error()}
		}
		return bootprobe.Outcome{Refusal: err}
	}
}
