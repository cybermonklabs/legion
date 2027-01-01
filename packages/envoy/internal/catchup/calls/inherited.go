package calls

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

type inheritance struct {
	newest     map[string]uint64
	gaps       bool
	givenAgain bool
	read       []replaced
	look       map[string]bool
}

func (c *Calls) inherited(ctx context.Context, store *stores.Store, at lists.State) (inheritance, error) {
	out := inheritance{newest: map[string]uint64{}}
	read, err := c.settleReplaced(ctx, store, at, at.Record.Unfinished)
	if err != nil {
		return out, err
	}
	out.read = read
	if out.look, err = looked(read, c.settings.Clock.Now().UnixMilli()); err != nil {
		return out, err
	}
	for _, each := range read {
		if out.look[each.Session] {
			continue
		}
		numbers, err := forms.Numbers(each.Session, each.At.Record)
		if err != nil {
			return out, err
		}
		out.newest[each.Session] = newestIn(each.At.State)
		out.gaps = out.gaps || len(numbers.Gaps) != 0
		out.givenAgain = out.givenAgain || givesSomeAgain(numbers)
	}
	return out, nil
}

func givesSomeAgain(numbers mailrules.MailboxNumbers) bool {
	return numbers.GivenAgain != nil || len(numbers.Late) != 0
}
