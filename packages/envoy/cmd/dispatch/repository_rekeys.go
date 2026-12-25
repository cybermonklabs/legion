package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const repositoryRekeysLease = "repository-rekeys"

func (startup *startupState) runRepositoryRekeys() {
	retry := duty.Backoff{First: time.Second, Max: time.Minute}
	duty.RunWoken(startup.ctx, duty.WokenLoop{
		Lease:  repositoryRekeysLease,
		Leases: startup.leases.repositoryRekeys,
		Wake:   startup.wakes.repositoryRekeys,
		Retry:  time.Second,
		Pass: func(ctx context.Context) time.Time {
			err := startup.database.DrainRepositoryRekeys(ctx)
			if err == nil || ctx.Err() != nil {
				retry.Reset()
				return time.Time{}
			}
			slog.Error("dispatch: propagate repository ownership", "error", err)
			return time.Now().Add(retry.Next())
		},
	})
}
