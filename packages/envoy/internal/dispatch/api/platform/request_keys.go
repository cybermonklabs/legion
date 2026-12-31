package platform

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	apiMoveCore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// requestKeyExpired is the SQL test that a key is past its lifetime and no longer kept. A checked
// admission receipt outlives the lifetime while the issue it admitted stays open and in progress,
// at whatever revision: a later event on the issue, such as the eligibility notice a reopened
// blocker writes (R68), moves its revision but leaves the grant committed, and an exact retry of
// the admission request is no fresh decision, so it gets the stored receipt (R52). A changed
// request under the key is refused as reused while the receipt is kept. Once the issue leaves
// in_progress or closes, the receipt expires with the lifetime, and a repeat is decided afresh.
func RequestKeyExpired(lifetime string) string {
	return `request_keys.created_at < now() - make_interval(secs => ` + lifetime + `)
		and not exists (
			select 1 from issues i
			where i.key = request_keys.recovery->>'admission_issue'
			  and i.status = 'in_progress' and i.closed_at is null
		)`
}

func SweepRequestKeys(ctx context.Context, pool *store.Pool) error {
	return DeleteSweepBatches(ctx, pool, `
		delete from request_keys where ctid in (
			select ctid from request_keys where `+RequestKeyExpired("$1")+` limit $2
		)
	`, contracts.IdempotencyKeyTTL.Seconds(), apiMoveCore.MaintenanceSweepBatch)
}
