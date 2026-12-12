package intake

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ResolveSeededDispatchGapsAfterBoot releases seeded gaps after the daemon's boot listing and
// catch-up have both completed. A seeded gap has no Dispatch event cursor or old filters, so its
// original event range cannot be read back from the global log.
func (c *Consumers) ResolveSeededDispatchGapsAfterBoot(ctx context.Context) error {
	ctx = pg.Worker(ctx, pg.ClassFacts)
	name := dispatchConsumerName(c.spec.Project)
	var resolved []record.IntakeEpoch
	c.mu.Lock()
	err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		gaps, err := record.UnresolvedIntakeGaps(ctx, tx, []string{name})
		if err != nil {
			return err
		}
		for _, epoch := range gaps {
			if !seededDispatchGap(epoch) {
				continue
			}
			if err := record.ResolveIntakeGap(ctx, tx, name, epoch.Epoch); err != nil {
				return err
			}
			resolved = append(resolved, epoch)
		}
		return nil
	})
	c.mu.Unlock()
	if err != nil {
		return fmt.Errorf("resolve seeded Dispatch gaps after boot catch-up: %w", err)
	}
	for _, epoch := range resolved {
		c.spec.Logger.Warn("intake: boot listing and catch-up ran; the seeded event range was not re-read",
			"consumer", name, "from", epoch.Gap.From, "to", epoch.Gap.To, "reason", epoch.Gap.Reason)
	}
	return nil
}

func seededDispatchGap(epoch record.IntakeEpoch) bool {
	return epoch.Gap != nil && epoch.Gap.Filters == nil && epoch.CheckpointDispatchID == 0
}
