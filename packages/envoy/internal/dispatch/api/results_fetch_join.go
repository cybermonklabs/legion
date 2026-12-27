package api

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

type commitPullFlights struct {
	mu      sync.Mutex
	flights map[[2]string]*commitPullFlight
}

type commitPullFlight struct {
	landed    chan struct{}
	pulls     delivery.CommitPulls
	err       error
	whole     bool
	by        string
	at        time.Time
	histories map[pullHistoryKey]error
}

type pullHistoryKey struct {
	repo              string
	number            int
	head              string
	base, source, via string
}

type historyRowKey struct {
	repo, head string
	number     int
}

func pullHistoryOf(head delivery.PullRequestHead) pullHistoryKey {
	read := head.HistoryRead()
	return pullHistoryKey{repo: head.Repo, number: head.Number, head: head.HeadSHA, base: read.Base, source: read.Repo, via: read.Via}
}

func (f *commitPullFlights) start(pair [2]string, lead bool) (joined, own *commitPullFlight) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if flight := f.standingLocked(pair); flight != nil {
		return flight, nil
	}
	if !lead {
		return nil, nil
	}
	if f.flights == nil {
		f.flights = map[[2]string]*commitPullFlight{}
	}
	own = &commitPullFlight{landed: make(chan struct{})}
	f.flights[pair] = own
	return nil, own
}

func (f *commitPullFlights) stands(pair [2]string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.standingLocked(pair) != nil
}

func (f *commitPullFlights) standingLocked(pair [2]string) *commitPullFlight {
	flight := f.flights[pair]
	if flight == nil {
		return nil
	}
	select {
	case <-flight.landed:
		if flight.cut() {
			return nil
		}
	default:
	}
	return flight
}

func (f *commitPullFlights) leave(reads map[[2]string]*commitPullRead) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for pair, read := range reads {
		if read.flight != nil && f.flights[pair] == read.flight {
			delete(f.flights, pair)
		}
	}
}

func (f *commitPullFlight) publish(read commitPullRead, by string, at time.Time, histories map[pullHistoryKey]error) {
	f.pulls = read.pulls
	f.pulls.Heads = slices.Clone(read.pulls.Heads)
	f.err, f.whole = read.err, read.whole
	f.by, f.at, f.histories = by, at, histories
}

func (f *commitPullFlight) cut() bool {
	if !f.whole || errors.Is(f.err, errResultsGitHubDeadline) {
		return true
	}
	for _, err := range f.histories {
		if errors.Is(err, errResultsGitHubDeadline) {
			return true
		}
	}
	return false
}

func (f *commitPullFlight) earlier(err error) delivery.EarlierRead {
	return delivery.EarlierRead{By: f.by, At: f.at, Cause: githubreads.Cause(err.Error())}
}

func (c *comparisonReader) fetchPair(ctx, fetchCtx context.Context, read *commitPullRead, answers delivery.HeadAnswers) {
	pair := [2]string{read.repo, read.sha}
	joinOnly := read.joinOnly
	for {
		joined, own := c.server.commitPullFlights.start(pair, !c.readOnly && !joinOnly)
		if joined == nil {
			if joinOnly {
				return
			}
			read.flight = own
			break
		}
		if c.server.resultsJoined != nil {
			c.server.resultsJoined(read.repo, read.sha)
		}
		if !c.joinFlight(fetchCtx, read, joined) || ctx.Err() != nil {
			return
		}
		joinOnly = false
	}
	now := c.server.resultsNow()
	read.pulls, read.err = c.server.deps.Attributor.ReadCommitPulls(
		fetchCtx, c.server.deps.Store.Pool, c.server.deps.resultsGitHub(), &c.messages, answers, read.repo, read.sha, now)
	read.fetched, read.whole = true, fetchCtx.Err() == nil
	if c.server.resultsFetched != nil {
		c.server.resultsFetched(read.repo, read.sha)
	}
	if read.flight != nil {
		read.flight.publish(*read, delivery.ReadIDOf(fetchCtx), now, c.historyErrors(*read))
	}
}

func (c *comparisonReader) joinFlight(fetchCtx context.Context, read *commitPullRead, flight *commitPullFlight) bool {
	call, done := delivery.GitHubCall(fetchCtx)
	select {
	case <-flight.landed:
	default:
		select {
		case <-flight.landed:
		case <-call.Done():
			err := done(context.Cause(call))
			if fetchCtx.Err() == nil {
				read.err, read.fetched, read.whole = err, true, true
			}
			return false
		}
	}
	_ = done(nil)
	if flight.cut() {
		return true
	}
	read.pulls = flight.pulls
	read.pulls.Heads = slices.Clone(flight.pulls.Heads)
	read.fetched, read.whole, read.leader = true, fetchCtx.Err() == nil, delivery.EarlierRead{By: flight.by, At: flight.at}
	if len(flight.histories) > 0 {
		read.earlier = make(map[pullHistoryKey]delivery.EarlierRead, len(flight.histories))
		for key, err := range flight.histories {
			read.earlier[key] = flight.earlier(err)
		}
	}
	if flight.err != nil {
		read.err = earlierReadErr(flight.err, flight.earlier(flight.err))
	}
	return false
}

func (c *comparisonReader) historyErrors(read commitPullRead) map[pullHistoryKey]error {
	var errs map[pullHistoryKey]error
	for _, head := range read.pulls.Heads {
		if head.State != "open" && head.State != "merged" || head.AttributionComplete {
			continue
		}
		if err := head.HistoryRead().Err; err != nil {
			if errs == nil {
				errs = map[pullHistoryKey]error{}
			}
			errs[pullHistoryOf(head)] = err
		}
	}
	return errs
}
