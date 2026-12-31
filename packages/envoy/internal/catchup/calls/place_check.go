package calls

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

func (c *Calls) placeIsWrong(ctx context.Context, page *stores.MailboxPage, at lists.State, replaced bool) (bool, error) {
	place, above, err := placeAboveAll(at, replaced)
	if err != nil || !above {
		return false, err
	}
	switch _, found := c.settings.Walker.One(ctx, page, at.Session, place); found {
	case chains.Foreign, chains.Absent:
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
	place = numbers.Place.Seq
	if replaced {
		place = max(place, numbers.OthersPlace.Seq)
	}
	return place, numbers.MailboxID == at.Mailboxes.Name && place > newestIn(at) && place >= at.Mailboxes.Info.State.FirstSeq, nil
}
