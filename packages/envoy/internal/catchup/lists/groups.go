package lists

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

const (
	// SignInWait is how long a sign-in waits from its arrival for its place and its group together.
	SignInWait = 7 * time.Second
	groupSize  = 1000
	groupFor   = time.Minute

	signInGroups = 3
	otherGroups  = 1
	groupTimeout = 3 * time.Second
)

type logReads struct {
	flights singleflight.Group
	turns   *groupTurns
	last    chan struct{}
	read    *readGroups
}

type readGroups struct {
	mu sync.Mutex
	at map[uint64]time.Time
}

func newReadGroups() *readGroups { return &readGroups{at: make(map[uint64]time.Time)} }

func newLogReads(groups int, read *readGroups) *logReads {
	return &logReads{turns: newGroupTurns(groups), last: make(chan struct{}, 1), read: read}
}

func (k *Keeper) logReadsOf(c *call) *logReads {
	if c.ask.Start {
		return k.signIns
	}
	return k.others
}

// AwaitGroup waits for a sign-in until both ends of the group of seq, 1,000 numbers of the log, were read in the last
// minute. The server then has their blocks in memory, so that the condition of a write loads none while other writes
// wait. For that a number without a message is as good, and so is a message with a broken header. ctx alone limits the
// wait: a sign-in has SignInWait from its arrival for its place and its group together.
//
// At most four groups are read at one time, three for sign-ins and one for all others, which wait behind no sign-in.
// Those that wait are read in the order of the log, and behind the highest again from the lowest, so that one block of
// the log serves all of its groups with one load.
func (k *Keeper) AwaitGroup(ctx context.Context, store *stores.Store, seq uint64) error {
	return k.awaitGroup(ctx, k.signIns, store, seq)
}

func (k *Keeper) awaitGroup(ctx context.Context, reads *logReads, store *stores.Store, seq uint64) error {
	return reads.awaitGroup(ctx, k.settings.Clock, seq, func(ctx context.Context, seq uint64) error {
		if _, err := store.ReadLog(ctx, seq); err != nil && !stores.MissingNumber(err) && !errors.Is(err, bus.ErrBrokenHeader) {
			return err
		}
		return nil
	})
}

// GroupIsRead tells whether AwaitGroup would return at once.
func (k *Keeper) GroupIsRead(seq uint64) bool {
	return seq == 0 || k.signIns.read.fresh(k.settings.Clock, groupOf(seq))
}

func groupOf(seq uint64) uint64 { return (seq - 1) / groupSize }

func (r *logReads) awaitGroup(ctx context.Context, c clock.Clock, seq uint64, load func(context.Context, uint64) error) error {
	if seq == 0 {
		return nil
	}
	group := groupOf(seq)
	if r.read.fresh(c, group) {
		return nil
	}
	read := r.flights.DoChan(strconv.FormatUint(group, 10), func() (any, error) {
		return nil, r.loadGroup(context.WithoutCancel(ctx), c, group, load)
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

func (r *logReads) loadGroup(ctx context.Context, c clock.Clock, group uint64, load func(context.Context, uint64) error) error {
	r.turns.take(group)
	defer r.turns.release()
	if r.read.fresh(c, group) {
		return nil
	}
	for _, seq := range []uint64{group*groupSize + 1, (group + 1) * groupSize} {
		if err := within(ctx, c, seq, load); err != nil {
			return err
		}
	}
	r.read.note(c, group)
	return nil
}

func (g *readGroups) fresh(c clock.Clock, group uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	at, known := g.at[group]
	return known && c.Now().Sub(at) < groupFor
}

func (g *readGroups) note(c clock.Clock, group uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := c.Now()
	maps.DeleteFunc(g.at, func(_ uint64, at time.Time) bool { return now.Sub(at) >= groupFor })
	g.at[group] = now
}

func within(ctx context.Context, c clock.Clock, seq uint64, load func(context.Context, uint64) error) error {
	ctx, cancel := c.WithTimeout(ctx, groupTimeout)
	defer cancel()
	return load(ctx, seq)
}
