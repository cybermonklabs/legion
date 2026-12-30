package calls

import (
	"context"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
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
	if out.look, err = looked(read); err != nil {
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
		out.newest[each.Session] = each.newest()
		out.gaps = out.gaps || len(numbers.Gaps) != 0
		out.givenAgain = out.givenAgain || numbers.GivenAgain != nil
	}
	return out, nil
}
