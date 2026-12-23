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

// results_fetch_join.go holds the fetches of a commit's pull requests that a writer's results read
// of this server has started (commitPullFlights), which a later read of the same server joins rather
// than ask GitHub for the pair again (comparisonReader.fetchPair). A read joins inside learn, after
// its own access check, and only a fetch that has started: a planned pair whose fetch never starts
// has no flight. The leader's fetch runs on Dispatch's own repository token (Deps.resultsGitHub)
// whoever started it and ends on the leader's own bounds, and a joined read reads only its answer,
// so a joined read that leaves ends nothing the leader started. Reads of two processes do not join.

// commitPullFlights is each writer's started fetch of a pair's pull requests on this server, keyed
// as the claims key the pair (the repository as the read resolved it, and the commit), from the
// fetch's start until the leader's learn returns.
type commitPullFlights struct {
	mu      sync.Mutex
	flights map[[2]string]*commitPullFlight
}

// commitPullFlight is one writer's fetch of a pair's pull requests. landed is closed once the
// leader has published what it fetched, and no other field is read before. pulls holds heads of its
// own, since the walk that applies an answer stamps them (pullsOf). by and at are the leader's read
// id and the moment its fetch read at, the moment its stamps carry, and histories is the leader's
// history read error of each pull request its answer leaves incomplete at or past the commit, by
// number.
type commitPullFlight struct {
	landed    chan struct{}
	pulls     delivery.CommitPulls
	err       error
	whole     bool
	by        string
	at        time.Time
	histories map[int]error
}

// start is what a read's fetch of pair does as it starts, decided under the lock: the standing
// flight of pair to join (standingLocked); else, where lead is set, a flight of its own, registered
// for pair, which it fetches and publishes; else neither.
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

// stands is whether a flight of pair stands (standingLocked).
func (f *commitPullFlights) stands(pair [2]string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.standingLocked(pair) != nil
}

// standingLocked is pair's flight a read joins, one that has not landed or that landed with an
// answer that was not cut (cut), nil for none.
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

// leave removes each flight of reads, a read's planned pairs, that it registered and that still
// holds its pair. A joined read that holds a removed flight still reads its answer.
func (f *commitPullFlights) leave(reads map[[2]string]*commitPullRead) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for pair, read := range reads {
		if read.flight != nil && f.flights[pair] == read.flight {
			delete(f.flights, pair)
		}
	}
}

// publish records read, the leader's fetch, in f before its landing, with the leader's read id by,
// the moment at and histories.
func (f *commitPullFlight) publish(read commitPullRead, by string, at time.Time, histories map[int]error) {
	f.pulls = read.pulls
	f.pulls.Heads = slices.Clone(read.pulls.Heads)
	f.err, f.whole = read.err, read.whole
	f.by, f.at, f.histories = by, at, histories
}

// cut is whether the flight landed with no whole answer that GitHub gave or refused: returned after
// the leader's fetching context ended, or cut by the leader's GitHub deadline, on its ask or on a
// history read inside it, or with a history at GitHub's cap that the process's load did not finish
// for the leader (delivery.HistoryNotReadYet).
func (f *commitPullFlight) cut() bool {
	if !f.whole || errors.Is(f.err, errResultsGitHubDeadline) {
		return true
	}
	for _, err := range f.histories {
		if errors.Is(err, errResultsGitHubDeadline) || delivery.HistoryNotReadYet(err) {
			return true
		}
	}
	return false
}

// earlier is the leader's read, failed with err, as an earlier read's (EarlierRead).
func (f *commitPullFlight) earlier(err error) delivery.EarlierRead {
	return delivery.EarlierRead{By: f.by, At: f.at, Cause: githubreads.Cause(err.Error())}
}

// fetchPair is one planned pair's task in the read's fetch group (prefetchCommitPulls), on
// fetchCtx, the fetching context, for the read whose request is ctx. As it starts
// (commitPullFlights.start) it joins the standing flight of the pair (joinFlight), and fetches the
// pair itself where none stands: a writer's read registers a flight of its own first, a read-only
// caller's registers none, since its fetch ends with its request and stores nothing, and a
// join-only pair with no flight standing at its start stays unfetched, so the walk answers it as it
// would with no fetch. Where the flight it joined was cut, it goes back to the start while its
// request stands, so two reads that joined one cut flight ask GitHub once, and stays unfetched once
// its request has ended, as a fetch that has not started does. Its own fetch reads the read's
// answers as planning left them (answers).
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

// joinFlight waits for flight to land, for fetchCtx to end and for the read's own GitHub deadline,
// which fetchCtx carries (delivery.GitHubCall), holding no call slot, and makes what it finds read's
// answer. A whole answer becomes read's own fetched read, with heads of its own and each history
// error as the leader's (earlier). An answer GitHub failed becomes read's, its error as an earlier
// read's naming the leader, so the walk asks GitHub nothing for the pair. Either names the leader's
// read as by. Where the read's own deadline passes before the flight lands, read's error is the
// deadline's, and where fetchCtx ends before it lands, read stays unfetched. It reports whether the
// flight was cut (cut), and leaves read unfetched then.
func (c *comparisonReader) joinFlight(fetchCtx context.Context, read *commitPullRead, flight *commitPullFlight) bool {
	call, done := delivery.GitHubCall(fetchCtx)
	// A landed flight's answer needs no GitHub call, so a deadline that has already passed leaves it
	// as it would otherwise be; one select of both, each ready, would choose between them at random.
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
	if flight.err != nil {
		read.err = earlierReadErr(flight.err, flight.earlier(flight.err))
		return false
	}
	if len(flight.histories) > 0 {
		read.earlier = make(map[int]delivery.EarlierRead, len(flight.histories))
		for number, err := range flight.histories {
			read.earlier[number] = flight.earlier(err)
		}
	}
	return false
}

// historyErrors is the history read error this read's memo holds (delivery.CommitMessageReads.ReadError)
// of each open or merged pull request read's answer leaves incomplete at or past its commit, by
// number, nil where it holds none.
func (c *comparisonReader) historyErrors(read commitPullRead) map[int]error {
	var errs map[int]error
	for _, head := range read.pulls.Heads {
		if head.State != "open" && head.State != "merged" || head.AttributionComplete {
			continue
		}
		if err := c.messages.ReadError(read.repo, head.Number); err != nil {
			if errs == nil {
				errs = map[int]error{}
			}
			errs[head.Number] = err
		}
	}
	return errs
}
