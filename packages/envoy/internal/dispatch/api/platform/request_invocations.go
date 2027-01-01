package platform

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"

	apiMoveCore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SweepRequestInvocations(ctx context.Context, pool *store.Pool) error {
	if err := DeleteSweepBatches(ctx, pool, `
		delete from request_invocation_steps where ctid = any(array(
			select step.ctid from request_invocation_steps step
			join request_invocations invocation using (login, generation)
			where invocation.created_at < now() - make_interval(secs => $1)
			limit $2 for update of invocation skip locked
		))
	`, contracts.IdempotencyKeyTTL.Seconds(), apiMoveCore.MaintenanceSweepBatch); err != nil {
		return err
	}
	return DeleteSweepBatches(ctx, pool, `
		delete from request_invocations where ctid in (
			select ctid from request_invocations invocation
			where created_at < now() - make_interval(secs => $1)
			and not exists (
				select from request_invocation_steps step
				where step.login = invocation.login and step.generation = invocation.generation
			) limit $2
		)
	`, contracts.IdempotencyKeyTTL.Seconds(), apiMoveCore.MaintenanceSweepBatch)
}
