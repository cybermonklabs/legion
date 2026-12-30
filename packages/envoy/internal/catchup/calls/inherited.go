package calls

import (
	"context"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

// inheritance is what waits in the mailboxes of the replaced sessions that lead to one session.
type inheritance struct {
	newest     map[string]uint64
	gaps       bool
	givenAgain bool
	unfinished []string
}

// inherited reads each unfinished mailbox whose session leads to that of at.
func (c *Calls) inherited(ctx context.Context, store *stores.Store, at lists.State) (inheritance, error) {
	out := inheritance{newest: map[string]uint64{}}
	read, err := c.settleReplaced(ctx, store, at, at.Record.Unfinished)
	if err != nil {
		return out, err
	}
	for _, each := range read {
		if each.finished() {
			continue
		}
		numbers, err := forms.Numbers(each.Session, each.At.Record)
		if err != nil {
			return out, err
		}
		out.newest[each.Session] = each.newest()
		out.gaps = out.gaps || len(numbers.Gaps) != 0
		out.givenAgain = out.givenAgain || numbers.GivenAgain != nil
	}
	out.unfinished = finished(at.Record.Unfinished, read)
	return out, nil
}
