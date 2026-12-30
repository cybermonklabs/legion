package conversations

import (
	"context"

	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func WithSweepCutoff(ctx context.Context, c clock.Clock, interval time.Duration) (context.Context, context.CancelFunc) {
	cutoff := core.SweepCutoff{Clock: c, At: c.Now().Add(interval)}
	return c.WithDeadline(context.WithValue(ctx, core.SweepCutoffKey{}, cutoff), cutoff.At)
}

const DeliveryResumeLease = "delivery-resume"

func RunDeliveryResume(ctx context.Context, interval time.Duration, leases duty.Leases, settle func(context.Context) error) {
	runDeliveryResumeOn(ctx, clock.Real(), interval, leases, settle)
}

func runDeliveryResumeOn(ctx context.Context, c clock.Clock, interval time.Duration, leases duty.Leases, settle func(context.Context) error) {
	duty.RunLeasedOn(ctx, c, nil, leases, DeliveryResumeLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pass, stop := WithSweepCutoff(ctx, c, interval)
		defer stop()
		if err := core.SweepPassError(pass, settle(pass)); err != nil {
			slog.Warn("dispatch: delivery sweep failed", "error", err)
		}
	})
}
