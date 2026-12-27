package api

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type commitPullFlights struct {
	mu      sync.Mutex
	flights map[commitPullFlightKey]*commitPullFlight
}

type commitPullFlightKey struct {
	repo, sha string
}

func flightKeyOf(repo, sha string) commitPullFlightKey {
	return commitPullFlightKey{repo: strings.ToLower(repo), sha: sha}
}

type commitPullFlight struct {
	done   chan struct{}
	pulls  delivery.CommitPulls
	err    error
	whole  bool
	leader delivery.EarlierRead
}

func (f *commitPullFlights) lead(key commitPullFlightKey) (*commitPullFlight, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, found := f.flights[key]; found {
		return held, false
	}
	if f.flights == nil {
		f.flights = map[commitPullFlightKey]*commitPullFlight{}
	}
	flight := &commitPullFlight{done: make(chan struct{})}
	f.flights[key] = flight
	return flight, true
}

func (f *commitPullFlights) find(key commitPullFlightKey) *commitPullFlight {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.flights[key]
}

func (f *commitPullFlights) land(ctx context.Context, key commitPullFlightKey, flight *commitPullFlight, at time.Time, pulls delivery.CommitPulls, err error, whole bool) {
	flight.pulls, flight.err, flight.whole = copiedPulls(pulls), err, whole
	flight.leader = delivery.EarlierReadOf(ctx, at, err)
	if !whole {
		f.leave(key, flight)
	}
	close(flight.done)
}

func (f *commitPullFlights) leave(key commitPullFlightKey, flight *commitPullFlight) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.flights[key] == flight {
		delete(f.flights, key)
	}
}

func (flight *commitPullFlight) taken() delivery.CommitPulls {
	return copiedPulls(flight.pulls)
}

func copiedPulls(pulls delivery.CommitPulls) delivery.CommitPulls {
	pulls.Heads = slices.Clone(pulls.Heads)
	pulls.Failures = slices.Clone(pulls.Failures)
	return pulls
}
