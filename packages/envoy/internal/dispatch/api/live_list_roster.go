package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The roster refresher: while a process holds a list view whose rows the listener's session list
// moves, one refresher on that process reads the stored listener answer (readRouteRoster) each
// time that answer reaches routeRosterTTL by its own sent_at - exactly when a read finds it stale
// and fetches the listener's list again - so it reads an answer at most that old, and an answer
// another process fetched serves it as it serves every read (fetchRouteRoster). Where the process
// reads no stored answer (rosterStored off) it reads every routeRosterTTL on its own clock. A
// process with no listener configured has no roster to read and starts no refresher.
//
// An agents view starts it and takes its rows from it (live_list_agents.go): the refresher builds
// the state rows of each answer it reads once (rosterAnswer), and marks each agents view a change
// from the answer before can move (agentsViews.rosterMoved), which then reads the refresher's
// latest answer; a view's first read waits for the refresher's first answer (latest). An inbox
// view starts it too, since each of its rows carries the reach of its issue's route
// (loadAskReaches): after each read the refresher marks each inbox view one of whose routes the
// answer judges otherwise than the view last sent it (inboxRouteMoved). While an agents view
// stands, each of its reads counts as one listener read of the agents kind
// (envoy_dispatch_list_view_reads_total).
//
// Under Deps.TestHooksEnabled its reads are counted on /metrics
// (envoy_dispatch_list_roster_reads_total) by the age of the stored answer each found
// (rosterSeen.age): fresh, under a fifth of the TTL, an answer a read on some process had just
// fetched; due, at least nine tenths of it, the read the refresher was timed for; between, any
// other age, which only a refresher timed by something other than the answer's own sent_at would
// find; and snapshot, the read the refresher makes as a view starts it, which that view times. A
// read that found no stored answer to age counts as none. A check reads the counter; a deployment
// counts nothing of it.

// The ages envoy_dispatch_list_roster_reads_total counts a refresher's read by.
const (
	listRosterFresh    = "fresh"
	listRosterDue      = "due"
	listRosterBetween  = "between"
	listRosterSnapshot = "snapshot"
	listRosterNone     = "none"
)

// listRosterReadsMetric counts the roster refresher's reads, by the age of the answer each found;
// only a process with the test hooks counts it.
const listRosterReadsMetric = "envoy_dispatch_list_roster_reads_total"

// rosterRefresher is one process's roster refresher: it runs while views count on it.
type rosterRefresher struct {
	server *server
	// work counts its loop, which waitBackground waits out.
	work  duty.Work
	reads *metrics.Counter
	// observe, when set, is told of each read once its next is armed; tests set it before any view
	// starts.
	observe func(rosterRefresherNote)
	// agents is what each agents view keeps of its reads and its marks.
	agents agentsViews

	mu    sync.Mutex
	views int
	// agentViews counts the agents views among views, whose listener read each read is.
	agentViews int
	// stop ends the loop that runs, and current is that loop's answers; both nil while none runs.
	// turned is closed, and replaced, each time current changes, which a read waiting for the
	// loop's first answer waits on (latest).
	stop    context.CancelFunc
	current *rosterRun
	turned  chan struct{}
}

// rosterRun is the answers of one run of the refresher's loop: answer, its latest, under the
// refresher's mu, and ready, closed once answer holds the run's first.
type rosterRun struct {
	ready  chan struct{}
	answer *rosterAnswer
}

// rosterRefresherNote is one read of the refresher, for a test's observe: the age it counted it
// by, how many views it marked, and when its next read is armed for.
type rosterRefresherNote struct {
	age    string
	marked int
	next   time.Time
}

// newRosterRefresher is s's refresher, its reads counted on s's registry where the test hooks are
// on; a nil counter counts nothing (metrics.Counter.Add).
func newRosterRefresher(s *server) *rosterRefresher {
	refresher := &rosterRefresher{server: s, turned: make(chan struct{}), agents: agentsViews{states: map[*listView]*agentsViewState{}}}
	if s.deps.Metrics != nil && s.deps.TestHooksEnabled {
		refresher.reads = s.deps.Metrics.NewCounter(listRosterReadsMetric,
			"Reads of the stored listener answer by the list views' roster refresher, by the age of the answer each found: fresh (under 1 s), due (at least 4.5 s), between, none for a read that found no stored answer, or snapshot for the read a view's start made; only a process with the test hooks counts it.")
	}
	return refresher
}

// start counts view on the refresher, starting its loop for the first, and answers what stops it:
// the last view stops the loop. A process with no listener configured starts nothing.
func (r *rosterRefresher) start(*listView) func() {
	if r.server.deps.Envoy == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.views++
	if r.views == 1 {
		ctx, stop := context.WithCancel(r.server.lifetime)
		current := &rosterRun{ready: make(chan struct{})}
		r.stop, r.current = stop, current
		r.turnLocked()
		r.work.Go(func() { r.run(ctx, current) })
	}
	return sync.OnceFunc(r.leave)
}

// startAgents is start for an agents view, which it counts among the agents views first, so the
// read the view's start makes counts as its listener read. What it answers also drops what the
// view kept (agentsViews.forget), on a process with no listener too.
func (r *rosterRefresher) startAgents(view *listView) func() {
	r.mu.Lock()
	r.agentViews++
	r.mu.Unlock()
	stop := r.start(view)
	return sync.OnceFunc(func() {
		r.agents.forget(view)
		r.mu.Lock()
		r.agentViews--
		r.mu.Unlock()
		if stop != nil {
			stop()
		}
	})
}

// leave counts one view less, and stops the loop with the last.
func (r *rosterRefresher) leave() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.views--
	if r.views == 0 && r.stop != nil {
		r.stop()
		r.stop, r.current = nil, nil
		r.turnLocked()
	}
}

// turnLocked wakes each read waiting on the loop that runs, with mu held: current changed.
func (r *rosterRefresher) turnLocked() {
	close(r.turned)
	r.turned = make(chan struct{})
}

// latest is the latest answer of the loop that runs, once it has one: a view's read waits here for
// the first answer of the loop its start started, or ends with ctx.
func (r *rosterRefresher) latest(ctx context.Context) (*rosterAnswer, error) {
	for {
		r.mu.Lock()
		current, turned := r.current, r.turned
		r.mu.Unlock()
		var ready chan struct{}
		if current != nil {
			ready = current.ready
		}
		select {
		case <-ready:
			r.mu.Lock()
			answer := current.answer
			r.mu.Unlock()
			return answer, nil
		case <-turned:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// run is the refresher's loop, until ctx ends: it reads at once, for the view that started it,
// then again each time the answer it last found is due (rosterSeen.wait), on the list hub's clock.
func (r *rosterRefresher) run(ctx context.Context, current *rosterRun) {
	clock := r.server.listHub.clock
	kick := make(chan struct{}, 1)
	snapshot := true
	for {
		age, seen, marked := r.read(ctx, current, snapshot)
		if ctx.Err() != nil {
			return
		}
		next := clock.Now().Add(seen.wait(r.period()))
		timer := clock.At(next, func() { signal(kick) })
		r.note(rosterRefresherNote{age: age, marked: marked, next: next})
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-kick:
		}
		snapshot = false
	}
}

// read reads the roster once, counts the read by the age it answers (snapshot for the read a
// view's start made, else the age of the answer it found), marks each inbox view a route of which
// moved and each agents view the answer moved (answer), and answers that age, what it saw of the
// stored answer and how many views it marked. A read of the stored answer that fails reads every
// route unknown, as an inbox view's own read of it does (routeRosterOrUnknown), and the listener
// unreachable.
func (r *rosterRefresher) read(ctx context.Context, current *rosterRun, snapshot bool) (string, rosterSeen, int) {
	roster, seen, err := r.server.readRouteRosterSeen(ctx)
	if ctx.Err() != nil {
		return "", seen, 0
	}
	age := listRosterSnapshot
	if !snapshot {
		age = seen.age(r.period())
	}
	r.reads.Inc([2]string{"age", age})
	if err != nil {
		slog.Warn("dispatch: the list views' roster refresher could not read the stored listener answer; routes read unknown", "error", err)
		roster = routeRoster{reason: model.RouteReasonUnreachable}
	}
	marked := r.server.listHub.mark(inboxLiveView, inboxRouteMoved(roster))
	return age, seen, marked + r.answer(current, roster)
}

// answer builds current's next answer from roster (rosterAnswer.next), counts the read as the
// agents views' listener read while one stands, and marks each agents view what moved from the
// answer before can move, answering how many it marked. The run's first answer marks none: each
// view's first read waits for it.
func (r *rosterRefresher) answer(current *rosterRun, roster routeRoster) int {
	r.mu.Lock()
	previous, agents := current.answer, r.agentViews > 0
	r.mu.Unlock()
	next := previous.next(roster)
	r.mu.Lock()
	current.answer = next
	if previous == nil {
		close(current.ready)
	}
	r.mu.Unlock()
	hub := r.server.listHub
	if agents {
		hub.counters.reads.Inc([2]string{"kind", agentsLiveView}, [2]string{"source", listSourceListener})
	}
	if previous == nil || next == previous {
		return 0
	}
	moves := movesBetween(previous, next)
	return hub.mark(agentsLiveView, func(view *listView) bool { return r.agents.rosterMoved(view, moves) })
}

// period is how long one stored answer serves reads (rosterCache.ttl), routeRosterTTL where the
// process keeps none past its fetch.
func (r *rosterRefresher) period() time.Duration {
	if ttl := r.server.rosters.ttl; ttl > 0 {
		return ttl
	}
	return routeRosterTTL
}

// age is the age a refresher's read counts the answer seen by, for answers that serve reads for
// period: fresh under a fifth of it, due at least nine tenths, between otherwise, and none for a
// read that found no stored answer.
func (seen rosterSeen) age(period time.Duration) string {
	if seen.sent.IsZero() {
		return listRosterNone
	}
	switch age := seen.now.Sub(seen.sent); {
	case age < period/5:
		return listRosterFresh
	case age >= period*9/10:
		return listRosterDue
	}
	return listRosterBetween
}

// wait is how long after a read that saw seen the refresher reads next: until the stored answer it
// found stops serving reads, where it found one fresh; period where it fetched one, which then
// serves period from that read; and period on the refresher's own clock where it read no stored
// answer.
func (seen rosterSeen) wait(period time.Duration) time.Duration {
	if seen.fresh {
		return seen.expires.Sub(seen.now)
	}
	return period
}

// wait returns once the loop has, after the lifetime ended.
func (r *rosterRefresher) wait() { r.work.Wait() }

func (r *rosterRefresher) note(n rosterRefresherNote) {
	if r.observe != nil {
		r.observe(n)
	}
}
