package oldmail

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const (
	servers     = 3
	leadsAfter  = time.Second
	leadPause   = 50 * time.Millisecond
	leadWithin  = 300 * time.Millisecond
	firstWithin = 300 * time.Millisecond
)

var errLeadStays = errors.New("oldmail: another server leads the consumer")

type shown struct {
	copied  *delivery
	damaged *delivery
	without int
}

type finder struct {
	clock clock.Clock
	wire  wire
}

func (f finder) finds(ctx context.Context, numbers []uint64) ([]shown, error) {
	at, err := f.wire.leads(ctx)
	if err != nil {
		return nil, err
	}
	found := make([]shown, len(numbers))
	names := []string{at.server}
	for _, other := range at.others {
		if !other.Offline {
			names = append(names, other.Name)
		}
	}
	var silent []error
	for _, server := range names {
		err := f.asks(ctx, server, numbers, found)
		if errors.Is(err, errNoConsumer) {
			return nil, err
		}
		if err != nil {
			silent = append(silent, err)
		}
	}
	if len(silent) == len(names) && !slices.ContainsFunc(found, func(each shown) bool { return each.copied != nil }) {
		return nil, errors.Join(silent...)
	}
	if len(at.others) != servers-1 {
		for i := range found {
			found[i].without = 0
		}
	}
	return found, nil
}

func (f finder) asks(ctx context.Context, server string, numbers []uint64, found []shown) error {
	var open []int
	for i := range found {
		if found[i].copied == nil {
			open = append(open, i)
		}
	}
	if len(open) == 0 {
		return nil
	}
	slices.SortFunc(open, func(a, b int) int { return cmp.Compare(numbers[a], numbers[b]) })
	before, err := f.brings(ctx, server)
	if err != nil {
		return err
	}
	var without []int
	for _, i := range open {
		first, err := f.first(ctx, numbers[i])
		if err != nil {
			return err
		}
		if first == nil {
			break
		}
		switch {
		case first.number == numbers[i] && readable(*first):
			found[i].copied = first
		case first.number < numbers[i] || first.delivered != 1:
		default:
			if first.number == numbers[i] {
				found[i].damaged = first
			}
			without = append(without, i)
		}
	}
	if len(without) == 0 {
		return nil
	}
	after, err := f.wire.leads(ctx)
	if err != nil {
		return err
	}
	if before.since.IsZero() || after.server != before.server || !after.since.Equal(before.since) {
		return errLeadStays
	}
	for _, i := range without {
		found[i].without++
	}
	return nil
}

func (f finder) brings(ctx context.Context, server string) (lead, error) {
	at, err := f.wire.leads(ctx)
	if err != nil || at.server == server {
		return at, err
	}
	if err := f.wire.handsOver(ctx, server); errors.Is(err, errNoConsumer) {
		return lead{}, err
	}
	until := f.clock.Now().Add(leadsAfter)
	for f.clock.Now().Before(until) {
		if err := f.clock.Sleep(ctx, leadPause); err != nil {
			return lead{}, err
		}
		if at, err := f.looks(ctx); err == nil && at.server == server {
			return at, nil
		}
	}
	return lead{}, errLeadStays
}

func (f finder) looks(ctx context.Context) (lead, error) {
	ctx, cancel := f.clock.WithTimeout(ctx, leadWithin)
	defer cancel()
	return f.wire.leads(ctx)
}

func (f finder) first(ctx context.Context, number uint64) (*delivery, error) {
	if err := f.wire.resets(ctx, number); err != nil {
		return nil, err
	}
	var first *delivery
	err := f.wire.pulls(ctx, 2, firstWithin, func(d delivery) {
		if first == nil {
			first = &d
		}
	})
	return first, err
}
