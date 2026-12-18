package intake

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// cursorlessGapNote is the note of a Dispatch gap with no cursor that the boot's listing and
// catch-up covered: they read the present of every issue, not the events the gap lost.
const cursorlessGapNote = "covered by the boot's listing and catch-up; the lost events were not read again"

// ResolveCursorlessDispatchGapsAfterBoot resolves the Dispatch gaps that have no Dispatch event
// cursor (cursorlessDispatchGap) once the daemon's boot listing and catch-up have both completed:
// no range of the global log is known to cover them, and the listing and catch-up read the
// present of every issue and root they could have changed. Run's repair never reads the log for
// such a gap; a gap of this kind found while the daemon runs stops intake for a restart, whose boot
// resolves it here (cursorlessGapError).
func (c *Consumers) ResolveCursorlessDispatchGapsAfterBoot(ctx context.Context) error {
	ctx = pg.Worker(ctx, pg.ClassFacts)
	d := c.durables[dispatchDurable]
	var resolved []record.IntakeEpoch
	c.mu.Lock()
	err := writeTyped(ctx, c.pool, func(ctx context.Context, tx pg.Tx) error {
		gaps, err := record.UnresolvedIntakeGaps(ctx, tx, []string{d.name})
		if err != nil {
			return err
		}
		for _, epoch := range gaps {
			if !cursorlessDispatchGap(epoch) {
				continue
			}
			if err := record.ResolveIntakeGap(ctx, tx, d.name, epoch.Epoch, cursorlessGapNote, false); err != nil {
				return err
			}
			resolved = append(resolved, epoch)
		}
		return nil
	})
	c.mu.Unlock()
	if err != nil {
		return fmt.Errorf("resolve the Dispatch gaps with no cursor after the boot's catch-up: %w", err)
	}
	for _, epoch := range resolved {
		c.spec.Logger.Warn("intake: the boot's listing and catch-up covered a Dispatch gap with no cursor; its lost events were not read again",
			"consumer", d.name, "epoch", epoch.Epoch, "from", epoch.Gap.From, "to", epoch.Gap.To, "reason", epoch.Gap.Reason)
	}
	return nil
}
