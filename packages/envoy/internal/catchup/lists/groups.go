package lists

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	// SignInWait is how long a sign-in waits from its arrival for its place and its group together.
	SignInWait = 7 * time.Second
	groupSize  = 1000
	groupFor   = time.Minute
	groupReads = 4

	groupTimeout = 3 * time.Second
)

type groups struct {
	flights singleflight.Group
	reads   chan struct{}

	mu   sync.Mutex
	read map[uint64]time.Time
}

func newGroups() groups {
	return groups{reads: make(chan struct{}, groupReads), read: make(map[uint64]time.Time)}
}

// AwaitGroup waits until both ends of the group of seq, 1,000 numbers of the log, were read in the last minute. The
// server then has their blocks in memory, so that the condition of a write loads none while other writes wait. For that
// a number without a message is as good, and so is a message with a broken header. It ends after SignInWait, or earlier
// with ctx, whose deadline can hold the wait for a place too.
func (k *Keeper) AwaitGroup(ctx context.Context, store *stores.Store, seq uint64) error {
	return k.groups.await(ctx, k.settings.Clock, seq, func(ctx context.Context, seq uint64) error {
		if _, err := store.ReadLog(ctx, seq); err != nil && !stores.MissingNumber(err) && !errors.Is(err, bus.ErrBrokenHeader) {
			return err
		}
		return nil
	})
}

// GroupIsRead tells whether AwaitGroup would return at once.
func (k *Keeper) GroupIsRead(seq uint64) bool {
	return seq == 0 || k.groups.fresh(k.settings.Clock, groupOf(seq))
}

func groupOf(seq uint64) uint64 { return (seq - 1) / groupSize }

func (g *groups) await(ctx context.Context, c clock.Clock, seq uint64, load func(context.Context, uint64) error) error {
	if seq == 0 {
		return nil
	}
	group := groupOf(seq)
	if g.fresh(c, group) {
		return nil
	}
	ctx, cancel := c.WithTimeout(ctx, SignInWait)
	defer cancel()
	read := g.flights.DoChan(strconv.FormatUint(group, 10), func() (any, error) {
		return nil, g.load(context.WithoutCancel(ctx), c, group, load)
	})
	select {
	case got := <-read:
		if got.Err != nil {
			return &TryAgain{Why: "the numbers around the session's list were not read", Err: fromLog(got.Err), Crowded: errors.Is(got.Err, stores.ErrNoPlace)}
		}
		return nil
	case <-ctx.Done():
		return &TryAgain{Why: "others wait for their lists too", Err: ctx.Err(), Crowded: true, Group: true}
	}
}

func (g *groups) fresh(c clock.Clock, group uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, known := g.read[group]
	return known && c.Now().Sub(at) < groupFor
}

func (g *groups) load(ctx context.Context, c clock.Clock, group uint64, load func(context.Context, uint64) error) error {
	g.reads <- struct{}{}
	defer func() { <-g.reads }()
	if g.fresh(c, group) {
		return nil
	}
	for _, seq := range []uint64{group*groupSize + 1, (group + 1) * groupSize} {
		if err := within(ctx, c, seq, load); err != nil {
			return err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := c.Now()
	maps.DeleteFunc(g.read, func(_ uint64, at time.Time) bool { return now.Sub(at) >= groupFor })
	g.read[group] = now
	return nil
}

func within(ctx context.Context, c clock.Clock, seq uint64, load func(context.Context, uint64) error) error {
	ctx, cancel := c.WithTimeout(ctx, groupTimeout)
	defer cancel()
	return load(ctx, seq)
}
