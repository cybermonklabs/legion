package docs

import (
	"context"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (c *lossCheck) held(fragment *crdt.YXmlFragment) (pmdoc.AuthoredText, error) {
	written := make(map[string]struct{}, len(c.inserted))
	for block := range c.inserted {
		written[block] = struct{}{}
	}
	held, err := pmdoc.AuthoredTextRuns(fragment, c.client, c.since, written)
	if err != nil {
		return nil, documentSchemaError(err)
	}
	return held, nil
}

func lossAtStep(ledger *Ledger, write *liveWrite) *lossCheck {
	if ledger != nil && ledger.stepping {
		if check, held := ledger.staged.losses[write.artifactID]; held {
			return check
		}
	}
	return write.loss
}

func keepOwnDeletionsOut(ctx context.Context, write *liveWrite, fragment *crdt.YXmlFragment, change func() error) error {
	ledger := ledgerFrom(ctx)
	check := lossAtStep(ledger, write)
	if check == nil {
		return change()
	}
	before, err := check.held(fragment)
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	if lossAtStep(ledger, write) != check {
		return nil
	}
	after, err := check.held(fragment)
	if err != nil {
		return err
	}
	own := before.Without(after)
	if len(own) == 0 {
		return nil
	}
	var next *lossCheck
	if inserted := check.inserted.Without(own); len(inserted) > 0 {
		kept := *check
		kept.inserted = inserted
		next = &kept
	}
	if ledger != nil {
		ledger.stageLoss(write, next)
	} else {
		write.loss = next
	}
	return nil
}
