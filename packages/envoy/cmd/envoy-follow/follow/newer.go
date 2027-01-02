package follow

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	wordWithin    = 10 * time.Second
	wordCountsFor = 10 * time.Second
	beatsWithin   = 2 * time.Minute
	askedEvery    = 5 * time.Second
	standsBackFor = 10 * time.Minute
	goesOnAfter   = 30 * time.Second
)

var errNewerCopy = fmt.Errorf("a newer copy of this program has run for %v, and only one may run, so this one ends", standsBackFor)

type newerCopy struct {
	ask   func(ctx context.Context, maxAge time.Duration) (isNewer, isFresh bool)
	clock clock.Clock
	say   func(line string)
	fails func(error)

	turn      chan struct{}
	since     time.Time
	unheardAt time.Time
	lackAt    time.Time
	isWithout atomic.Bool
	lastRan   atomic.Pointer[time.Time]
}

func newNewerCopy(c clock.Clock, say func(string), fails func(error), ask func(context.Context, time.Duration) (bool, bool)) *newerCopy {
	return &newerCopy{ask: ask, clock: c, say: say, fails: fails, turn: make(chan struct{}, 1)}
}

func (n *newerCopy) letsPost(ctx context.Context, isOwn bool) bool {
	if isOwn {
		isNewer, _ := n.runs(ctx, wordCountsFor)
		return !isNewer
	}
	isNewer, isFresh := n.runs(ctx, 0)
	return !isNewer && (isFresh || n.isWithout.Load())
}

func (n *newerCopy) ranAt() (last time.Time) {
	if at := n.lastRan.Load(); at != nil {
		last = *at
	}
	return last
}

func (n *newerCopy) isAbsent(ctx context.Context) bool {
	isNewer, isFresh := n.runs(ctx, 0)
	return isFresh && !isNewer
}

func (n *newerCopy) watches(ctx context.Context) {
	if isNewer, _ := n.runs(ctx, beatsWithin); isNewer {
		n.runs(ctx, wordCountsFor)
	}
}

func (n *newerCopy) runs(ctx context.Context, maxAge time.Duration) (isNewer, isFresh bool) {
	select {
	case n.turn <- struct{}{}:
		defer func() { <-n.turn }()
	case <-ctx.Done():
		return false, false
	}
	if !n.unheardAt.IsZero() && n.clock.Now().Sub(n.unheardAt) < min(maxAge, wordCountsFor) {
		return !n.since.IsZero(), false
	}
	question, cancel := n.clock.WithTimeout(ctx, wordWithin)
	defer cancel()
	if isNewer, isFresh = n.ask(question, maxAge); ctx.Err() == nil {
		n.hears(isNewer, isFresh, maxAge == 0)
	}
	return isNewer, isFresh
}

func (n *newerCopy) hears(isNewer, isFresh, isNeeded bool) {
	now := n.clock.Now()
	n.unheardAt = now
	if isFresh {
		n.unheardAt = time.Time{}
	}
	if isNewer || !n.since.IsZero() {
		n.lastRan.Store(&now)
	}
	switch {
	case isNewer && n.since.IsZero():
		n.since = now
		n.say(fmt.Sprintf("a newer copy of this program runs, so this one hands on nothing more. It ends in %v, unless the newer one ends before", standsBackFor))
	case !isNewer && !n.since.IsZero():
		n.since = time.Time{}
		n.say("the newer copy of this program has ended, so this one goes on")
	case isNewer && now.Sub(n.since) >= standsBackFor:
		n.fails(errNewerCopy)
	}
	switch {
	case isFresh || isNewer:
		n.lackAt = time.Time{}
		n.isWithout.Store(false)
	case !isNeeded:
	case n.lackAt.IsZero():
		n.lackAt = now.Add(goesOnAfter)
	case !now.Before(n.lackAt):
		n.lackAt = now.Add(saidAgainAt)
		n.isWithout.Store(true)
		n.say("Envoy does not say whether a newer copy of this program runs. Until it does, messages can be missing without a gap, " +
			"and the command leaves its list of topics as it is")
	}
}
