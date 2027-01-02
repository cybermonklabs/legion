package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadRouteRoster returns the listener's answer once Dispatch has stored it. Every read that need
// not wait for that storage uses ReadRouteRosterOnArrival. For a caller who does not see every
// agent, Reach and ClaimLiveness hide each one until SeeAgentsOf or SeeEveryAgent has read which
// the caller sees, and a route to a role whose project the caller does not see has no holder
// (access.ReadsDelivery); Sessions and Holders still hold every one.
func (s *Server) ReadRouteRoster(ctx context.Context) (RouteRoster, error) {
	return s.sendRouteRoster(ctx).Finish(ctx, s, true)
}

func (s *Server) ReadRouteRosterOnArrival(ctx context.Context) (RouteRoster, error) {
	return s.sendRouteRoster(ctx).Finish(ctx, s, false)
}

func (s *Server) sendRouteRoster(ctx context.Context) *QueuedRouteRoster {
	var b pgx.Batch
	read := s.QueueRouteRoster(&b)
	if b.Len() != 0 {
		started := time.Now()
		read.Err = s.Deps.Store.Pool.SendBatch(ctx, &b).Close()
		read.readTime = time.Since(started)
	}
	return read
}

func (s *Server) finishRouteRoster(ctx context.Context, stored storedRosterRead, roster RouteRoster, left time.Duration, now, seen time.Time) (RouteRoster, error) {
	cache := &s.Rosters
	asked := now
	var rechecked time.Time
	for {
		if left > 0 {
			if roster.Answered {
				s.fetchRouteRosterAhead(left, now, seen)
			}
			return roster, nil
		}
		cache.Mu.Lock()
		fetch := cache.Fetch
		var storage *rosterStorage
		switch {
		case fetch != nil:
			storage = fetch.RosterStorage
		case cache.Storing != nil:
			storage = cmp.Or(cache.Pending, cache.Storing)
		case cache.Built.Sent.After(seen) && cache.Built.Sent.After(rechecked):
			rechecked = cache.Built.Sent
		default:
			fetch = s.startRouteRosterFetch(now, time.Time{})
			storage = fetch.RosterStorage
		}
		ordinary := fetch != nil && fetch.Ahead.IsZero()
		cache.Mu.Unlock()
		if storage != nil {
			if err := cache.Await(ctx, storage.Stored); err != nil {
				return RouteRoster{Reason: model.RouteReasonUnreachable, Err: err}, nil
			}
			if ordinary || cache.Expires(storage.Roster).After(asked) {
				return storage.Roster, nil
			}
		}
		var err error
		if roster, left, now, seen, err = stored(ctx); err != nil {
			return RouteRoster{}, fmt.Errorf("read the stored listener answer: %w", err)
		}
	}
}

func (s *Server) currentRouteRoster(ctx context.Context, read *QueuedRouteRoster) RouteRoster {
	cache := &s.Rosters
	since := read.sent
	if read.known.After(since) {
		since = read.known
	}
	var fallback RouteRoster
	ordinary := false
	for {
		cache.Mu.Lock()
		now := read.now.Add(s.Clock().Now().Sub(read.asked))
		var best RouteRoster
		for _, kept := range [...]*RouteRoster{&cache.Fetched, &cache.Built} {
			if kept.Sent.After(since) && kept.Sent.After(best.Sent) && cache.Expires(*kept).After(now) {
				best = *kept
			}
		}
		if !best.Sent.IsZero() {
			cache.Mu.Unlock()
			return best
		}
		if ordinary {
			cache.Mu.Unlock()
			return fallback
		}
		fetch := cache.Fetch
		if fetch == nil {
			fetch = s.startRouteRosterFetch(read.now, time.Time{})
		}
		cache.Mu.Unlock()
		if err := cache.Await(ctx, fetch.Answered); err != nil {
			return RouteRoster{Reason: model.RouteReasonUnreachable, Err: err}
		}
		if fetch.Ahead.IsZero() {
			fallback, ordinary = fetch.Answer, true
		}
	}
}

func (s *Server) fetchRouteRosterAhead(left time.Duration, now, seen time.Time) {
	cache := &s.Rosters
	cache.Mu.Lock()
	defer cache.Mu.Unlock()
	lead := min(2*cache.Took, cache.Ttl/2)
	if left > lead || cache.Fetch != nil || cache.Storing != nil || cache.Built.Sent.After(seen) || cache.FailedAhead.Equal(seen) {
		return
	}
	s.startRouteRosterFetch(now, seen)
}

func (s *Server) startRouteRosterFetch(now, ahead time.Time) *rosterFetch {
	fetch := &rosterFetch{
		RosterStorage: &rosterStorage{Stored: make(chan struct{})},
		Ahead:         ahead,
		Answered:      make(chan struct{}),
	}
	if s.GoReadWorker(s.Lifetime, func() { s.fetchRouteRoster(store.WithSystemWork(s.Lifetime), fetch, now) }) {
		s.Rosters.Fetch = fetch
		return fetch
	}
	fetch.Answer = RouteRoster{Reason: model.RouteReasonUnreachable, Err: ErrShuttingDown}
	fetch.Roster = fetch.Answer
	close(fetch.Answered)
	close(fetch.Stored)
	return fetch
}

// RouteRosterOrUnknown returns the listener's answer for an answer that shows those routes and claims (SeeAgentsOf),
// and one that knows of no agent where it could not be read.
func (s *Server) RouteRosterOrUnknown(ctx context.Context, shown []RouteAndClaim) RouteRoster {
	roster, err := s.ReadRouteRosterOnArrival(ctx)
	if err == nil {
		roster, err = s.SeeAgentsOf(ctx, roster, shown)
	}
	return RouteRosterOrUnknown(ctx, roster, err)
}

func (s *Server) storedRouteRoster(ctx context.Context) (RouteRoster, time.Duration, time.Time, time.Time, error) {
	built, known := s.Rosters.StoredBasis()
	return s.Rosters.ScanStored(s.Deps.Store.Pool.QueryRow(ctx, RouteRosterQuery, known), built)
}

type QueuedRouteRoster struct {
	roster   RouteRoster
	left     time.Duration
	now      time.Time
	sent     time.Time
	known    time.Time
	asked    time.Time
	Err      error `json:"-" dispatch:"private"`
	readTime time.Duration
}

func (s *Server) QueueRouteRoster(b *pgx.Batch) *QueuedRouteRoster {
	if s.Deps.Envoy == nil {
		return nil
	}
	return s.Deps.TestHooks.aroundRosterQueue(s.queueStoredRoster)(b)
}

func (s *Server) queueStoredRoster(b *pgx.Batch) *QueuedRouteRoster {
	built, known := s.Rosters.StoredBasis()
	read := &QueuedRouteRoster{known: built.Sent, asked: s.Clock().Now()}
	b.Queue(RouteRosterQuery, known).QueryRow(func(row pgx.Row) error {
		start := time.Now()
		read.roster, read.left, read.now, read.sent, read.Err = s.Rosters.ScanStored(row, built)
		if read.Err == nil {
			read.readTime = time.Since(start)
		}
		return read.Err
	})
	return read
}

func (read *QueuedRouteRoster) Finish(ctx context.Context, s *Server, awaitStorage bool) (RouteRoster, error) {
	roster, err := read.whole(ctx, s, awaitStorage)
	if err != nil {
		return RouteRoster{}, err
	}
	return roster.ReadBy(ctx), nil
}

func (read *QueuedRouteRoster) whole(ctx context.Context, s *Server, awaitStorage bool) (RouteRoster, error) {
	if read == nil {
		return RouteRoster{Reason: model.RouteReasonUnreachable}, nil
	}
	wait := read.readTime
	defer func() { accesslog.TimingOf(ctx).AddRosterWait(wait) }()
	if read.Err != nil {
		return RouteRoster{}, fmt.Errorf("read the stored listener answer: %w", read.Err)
	}
	started := time.Now()
	defer func() { wait += time.Since(started) }()
	return s.Deps.TestHooks.aroundStoredRoster(read.stored)(ctx, s, awaitStorage)
}

func (read *QueuedRouteRoster) stored(ctx context.Context, s *Server, awaitStorage bool) (RouteRoster, error) {
	if awaitStorage || read.left > 0 {
		return s.finishRouteRoster(ctx, s.storedRouteRoster, read.roster, read.left, read.now, read.sent)
	}
	return s.currentRouteRoster(ctx, read), nil
}

func (s *Server) storedRouteRosterState(ctx context.Context) (roster RouteRoster, left time.Duration, now, sent time.Time, err error) {
	var answered bool
	var reason, retryAfter string
	var sentAt, expiresAt *time.Time
	if err := s.Deps.Store.Pool.QueryRow(ctx, routeRosterStateQuery).
		Scan(&now, &answered, &sentAt, &expiresAt, &reason, &retryAfter); err != nil {
		return RouteRoster{}, 0, time.Time{}, time.Time{}, err
	}
	if sentAt == nil {
		return RouteRoster{}, 0, now, time.Time{}, nil
	}
	cache := &s.Rosters
	cache.Mu.Lock()
	roster = cache.Built
	cache.Mu.Unlock()
	if !roster.Sent.Equal(*sentAt) {
		roster = RouteRoster{Answered: true}
		if !answered {
			roster = storedRosterFailure(reason, retryAfter)
		}
		roster.Sent = *sentAt
	}
	return roster, expiresAt.Sub(now), now, *sentAt, nil
}

func (s *Server) fetchRouteRoster(ctx context.Context, fetch *rosterFetch, sent time.Time) {
	cache := &s.Rosters
	var answer RouteRoster
	newer := false
	reading, cancel := s.Clock().WithTimeout(ctx, cmp.Or(s.Rosters.Timeout, RouteRosterTimeout))
	_, left, now, seen, err := s.storedRouteRosterState(reading)
	if err == nil {
		if fetch.Ahead.IsZero() {
			sent = now
		}
		if left > 0 && seen.After(fetch.Ahead) {
			answer, left, _, _, err = s.storedRouteRoster(reading)
			newer = err == nil && left > 0
		}
	}
	cancel()
	begun := s.Clock().Now()
	if !newer {
		answer = s.ListRouteRoster(ctx)
		answer.Sent = sent
	}
	storage := fetch.RosterStorage
	storage.Begun = begun
	if newer || fetch.Ahead.IsZero() || answer.Answered {
		storage.Roster = answer
	}
	fetch.Answer = answer

	cache.Mu.Lock()
	cache.Fetch = nil
	switch {
	case newer:
	case !fetch.Ahead.IsZero() && !answer.Answered:
		cache.FailedAhead, cache.Took = fetch.Ahead, s.Clock().Now().Sub(begun)
	case cache.Storing == nil:
		cache.Storing = storage
	default:
		if cache.Pending != nil {
			cache.Pending.Roster = RouteRoster{}
		}
		storage.Superseded = cache.Pending
		cache.Pending = storage
	}
	storing, pending := cache.Storing == storage, cache.Pending == storage
	if (storing || pending) && answer.Sent.After(cache.Fetched.Sent) &&
		(answer.Answered || !cache.Fetched.Answered || !cache.Expires(cache.Fetched).After(answer.Sent)) {
		cache.Fetched = answer
	}
	cache.Mu.Unlock()
	close(fetch.Answered)
	switch {
	case storing:
		s.storeFetchedRosters(ctx, storage)
	case !pending:
		close(storage.Stored)
	}
}

func (s *Server) storeFetchedRosters(ctx context.Context, storage *rosterStorage) {
	cache := &s.Rosters
	for storage != nil {
		answer := storage.Roster
		roster, held := s.storeRouteRoster(ctx, answer.Sent, answer)
		cache.Mu.Lock()
		cache.Took = s.Clock().Now().Sub(storage.Begun)
		if held && cache.Fetched.Sent.Equal(answer.Sent) {
			cache.Fetched = RouteRoster{}
		}
		next := cache.Pending
		cache.Storing, cache.Pending = next, nil
		cache.Mu.Unlock()
		for done := storage; done != nil; done = done.Superseded {
			done.Roster = roster
			close(done.Stored)
		}
		storage = next
	}
}

func (s *Server) storeRouteRoster(ctx context.Context, sent time.Time, own RouteRoster) (roster RouteRoster, held bool) {
	own.Sent = sent
	sessions := []byte("[]")
	if len(own.Sessions) > 0 {
		encoded, err := json.Marshal(own.Sessions)
		if err != nil {
			return own, false
		}
		sessions = encoded
	}
	storing, cancel := s.Clock().WithTimeout(ctx, routeRosterStoreTimeout)
	defer cancel()
	var stored bool
	err := s.Deps.Store.Pool.QueryRow(storing, storeRouteRosterQuery,
		own.Answered, sessions, sent, s.Rosters.Ttl.Seconds(), s.Rosters.SilenceTTL.Seconds(),
		own.Reason, own.RetryAfter).Scan(&stored)
	if err == nil {
		s.Rosters.Keep(own)
		return own, true
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if newer, _, _, _, err := s.storedRouteRoster(storing); err == nil {
			return newer, true
		}
		return own, true
	}
	if ctx.Err() == nil {
		slog.Warn("dispatch: store the listener's answer; this process alone reads it", "error", err)
	}
	return own, false
}

func (s *Server) ListRouteRoster(ctx context.Context) RouteRoster {
	ctx, cancel := s.Clock().WithTimeout(ctx, cmp.Or(s.Rosters.Timeout, RouteRosterTimeout))
	defer cancel()
	sessions, err := s.Deps.Envoy.Sessions(ctx)
	var refilling *envoy.RefillingError
	switch {
	case errors.As(err, &refilling):
		return RouteRoster{Reason: model.RouteReasonRefilling, RetryAfter: refilling.RetryAfter, Err: err}
	case err != nil:
		return RouteRoster{Reason: model.RouteReasonUnreachable, Err: err}
	}
	return buildRouteRoster(sessions)
}
