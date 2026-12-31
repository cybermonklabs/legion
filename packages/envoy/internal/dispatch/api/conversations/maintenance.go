package conversations

import (
	"context"

	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

const DeliveryResumeLease = "delivery-resume"

func RunDeliveryResume(ctx context.Context, interval time.Duration, leases duty.Leases, settle func(context.Context) error) {
	runDeliveryResumeOn(ctx, clock.Real(), interval, leases, settle)
}

func runDeliveryResumeOn(ctx context.Context, c clock.Clock, interval time.Duration, leases duty.Leases, settle func(context.Context) error) {
	duty.RunLeasedOn(ctx, c, nil, leases, DeliveryResumeLease, interval, duty.TickAfterInterval, func(ctx context.Context) {
		pass, stop := core.WithSweepCutoff(ctx, c, interval)
		defer stop()
		if err := core.SweepPassError(pass, settle(pass)); err != nil {
			slog.Warn("dispatch: delivery sweep failed", "error", err)
		}
	})
}
