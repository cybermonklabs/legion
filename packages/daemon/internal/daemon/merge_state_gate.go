package daemon

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	legionclock "github.com/cybermonklabs/legion/packages/envoy/clock"
)

type queryGate struct {
	turn  chan struct{}
	share float64
	mu    sync.Mutex
	hold  time.Time
	held  time.Duration
	next  time.Time
	clock legionclock.Clock
}

func newQueryGate(share float64) *queryGate {
	return &queryGate{turn: make(chan struct{}, 1), share: share, clock: legionclock.Real()}
}

func (w *workflowRuntime) queryGate(scope string) *queryGate {
	w.gateMu.Lock()
	defer w.gateMu.Unlock()
	if w.gates == nil {
		w.gates = map[string]*queryGate{}
	}
	gate := w.gates[scope]
	if gate == nil {
		gate = newQueryGate(w.queryShare())
		w.gates[scope] = gate
	}
	return gate
}

func (w *workflowRuntime) queryShare() float64 {
	if w.graphQLShare > 0 {
		return w.graphQLShare
	}
	return config.DefaultGitHubGraphQLShare
}

const queryHoldMost = 15 * time.Minute

func (g *queryGate) run(ctx context.Context, query func() error) error {
	select {
	case g.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-g.turn }()
	g.mu.Lock()
	until := g.hold
	if g.next.After(until) {
		until = g.next
	}
	g.mu.Unlock()
	if wait := until.Sub(g.clock.Now()); wait > 0 {
		timer := g.clock.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C():
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	start := g.clock.Now()
	err := query()
	took := g.clock.Now().Sub(start)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settle(err, took, g.clock.Now())
	return err
}

func (g *queryGate) settle(err error, took time.Duration, now time.Time) {
	g.next = now.Add(g.pause(took))
	after, _ := githubrest.RetryAfter(err)
	if after <= 0 {
		if githubrest.Answered(err) {
			g.held = 0
		}
		return
	}
	hold := after
	if g.held > 0 && now.Sub(g.hold) < g.held {
		hold = max(after, min(2*max(after, g.held), queryHoldMost))
	}
	g.held = hold
	if until := now.Add(hold); until.After(g.hold) {
		g.hold = until
	}
}

func (g *queryGate) pause(took time.Duration) time.Duration {
	wait := float64(took) * (1 - g.share) / g.share
	switch {
	case math.IsNaN(wait) || wait <= 0:
		return 0
	case wait >= float64(queryHoldMost):
		return queryHoldMost
	}
	return time.Duration(wait)
}
