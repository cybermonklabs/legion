package calls

import (
	"context"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

type copyLook struct {
	chains.Single
	ended bool
}

func (c *Calls) copyAt(ctx context.Context, store *stores.Store, own, at lists.State, seq uint64) (out copyLook, err error) {
	page := store.OpenMailboxPage(own.Mailboxes)
	out.Single = c.settings.Walker.One(ctx, page, at.Session, seq)
	closed, err := page.Close(ctx)
	switch {
	case errors.Is(err, bus.ErrStreamIdentityChanged):
		return out, fmt.Errorf("%w: %w", lists.ErrChanged, err)
	case err != nil:
		return out, err
	}
	below := closed.Info
	if out.Found != chains.Below {
		below = bus.StreamInfo{}
	}
	out.ended, _ = hasEnded(c.settings.Clock.Now().UnixMilli(), seq, chains.Index(at.Row, at.Mailboxes), at.Row, below)
	return out, nil
}

func (c *Calls) placeIsWrong(ctx context.Context, page *stores.MailboxPage, at lists.State, replaced bool) (bool, error) {
	place, above, err := placeAboveAll(at, replaced)
	if err != nil || !above {
		return false, err
	}
	switch c.settings.Walker.One(ctx, page, at.Session, place).Found {
	case chains.Foreign, chains.Absent, chains.Nowhere:
		return true, nil
	case chains.NoAnswer:
		return false, errors.New("calls: the entry at the place was not read")
	}
	return false, nil
}

func placeAboveAll(at lists.State, replaced bool) (place uint64, above bool, err error) {
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return 0, false, err
	}
	place = numbers.PlaceFor(replaced).Seq
	return place, numbers.MailboxID == at.Mailboxes.Name && place > newestIn(at) && place >= at.Mailboxes.Info.State.FirstSeq, nil
}
