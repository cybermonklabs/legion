package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type routeRoster struct {
	answered   bool
	reason     string
	retryAfter string
	sessions   []envoy.Session
	entries    map[string]int
	holders    map[string]string
	err        error
	sent       time.Time
	listing    *agentsListing
}

func (r routeRoster) state(sessionID string) string {
	index, held := r.entries[sessionID]
	if !held {
		return envoy.StateGone
	}
	return r.sessions[index].State
}

var errListenerSilence = fmt.Errorf("%w: the listener did not answer Dispatch's last read of its sessions", envoy.ErrUnavailable)

var errListenerRefill = fmt.Errorf("%w: the listener was refilling its sessions at Dispatch's last read of them", envoy.ErrRefilling)

const (
	routeRosterTimeout      = 2 * time.Second
	routeRosterStoreTimeout = 30 * time.Second
)

const (
	routeRosterTTL        = 5 * time.Second
	routeRosterSilenceTTL = 5 * time.Second
)

type rosterCache struct {
	ttl        time.Duration
	silenceTTL time.Duration
	timeout    time.Duration

	mu          sync.Mutex
	built       routeRoster
	fetched     routeRoster
	took        time.Duration
	failedAhead time.Time
	fetch       *rosterFetch
	storing     *rosterStorage
	pending     *rosterStorage
	waiting     atomic.Int32
}

type rosterFetch struct {
	*rosterStorage
	ahead    time.Time
	answered chan struct{}
	answer   routeRoster
}

type rosterStorage struct {
	stored     chan struct{}
	roster     routeRoster
	begun      time.Time
	superseded *rosterStorage
}

type storedRosterRead func(context.Context) (roster routeRoster, left time.Duration, now, sent time.Time, err error)

func (s *server) readRouteRoster(ctx context.Context) (routeRoster, error) {
	return s.sendRouteRoster(ctx).finish(ctx, s, true)
}

func (s *server) sendRouteRoster(ctx context.Context) *queuedRouteRoster {
	var b pgx.Batch
	read := s.queueRouteRoster(&b)
	if b.Len() != 0 {
		started := time.Now()
		read.err = s.deps.Store.Pool.SendBatch(ctx, &b).Close()
		read.readTime = time.Since(started)
	}
	return read
}

func (s *server) readRouteRosterState(ctx context.Context) (routeRoster, error) {
	if s.deps.Envoy == nil {
		return routeRoster{reason: model.RouteReasonUnreachable}, nil
	}
	started := time.Now()
	defer func() { accesslog.TimingOf(ctx).AddRosterWait(time.Since(started)) }()
	if s.deps.ListenerRosterUncached {
		return s.listRouteRoster(ctx), nil
	}
	roster, left, now, seen, err := s.storedRouteRosterState(ctx)
	if err != nil {
		return routeRoster{}, fmt.Errorf("read the stored listener answer: %w", err)
	}
	return s.finishRouteRoster(ctx, s.storedRouteRosterState, roster, left, now, seen)
}

func (s *server) finishRouteRoster(ctx context.Context, stored storedRosterRead, roster routeRoster, left time.Duration, now, seen time.Time) (routeRoster, error) {
	cache := &s.rosters
	asked := now
	var rechecked time.Time
	for {
		if left > 0 {
			if roster.answered {
				s.fetchRouteRosterAhead(left, now, seen)
			}
			return roster, nil
		}
		cache.mu.Lock()
		fetch := cache.fetch
		var storage *rosterStorage
		switch {
		case fetch != nil:
			storage = fetch.rosterStorage
		case cache.storing != nil:
			storage = cmp.Or(cache.pending, cache.storing)
		case cache.built.sent.After(seen) && cache.built.sent.After(rechecked):
			rechecked = cache.built.sent
		default:
			fetch = s.startRouteRosterFetch(now, time.Time{})
			storage = fetch.rosterStorage
		}
		ordinary := fetch != nil && fetch.ahead.IsZero()
		cache.mu.Unlock()
		if storage != nil {
			if err := cache.await(ctx, storage.stored); err != nil {
				return routeRoster{reason: model.RouteReasonUnreachable, err: err}, nil
			}
			if ordinary || cache.expires(storage.roster).After(asked) {
				return storage.roster, nil
			}
		}
		var err error
		if roster, left, now, seen, err = stored(ctx); err != nil {
			return routeRoster{}, fmt.Errorf("read the stored listener answer: %w", err)
		}
	}
}

func (s *server) currentRouteRoster(ctx context.Context, read *queuedRouteRoster) routeRoster {
	cache := &s.rosters
	since := read.sent
	if read.known.After(since) {
		since = read.known
	}
	var fallback routeRoster
	ordinary := false
	for {
		cache.mu.Lock()
		now := read.now.Add(s.clock().Now().Sub(read.asked))
		var best routeRoster
		for _, kept := range [...]*routeRoster{&cache.fetched, &cache.built} {
			if kept.sent.After(since) && kept.sent.After(best.sent) && cache.expires(*kept).After(now) {
				best = *kept
			}
		}
		if !best.sent.IsZero() {
			cache.mu.Unlock()
			return best
		}
		if ordinary {
			cache.mu.Unlock()
			return fallback
		}
		fetch := cache.fetch
		if fetch == nil {
			fetch = s.startRouteRosterFetch(read.now, time.Time{})
		}
		cache.mu.Unlock()
		if err := cache.await(ctx, fetch.answered); err != nil {
			return routeRoster{reason: model.RouteReasonUnreachable, err: err}
		}
		if fetch.ahead.IsZero() {
			fallback, ordinary = fetch.answer, true
		}
	}
}

func (c *rosterCache) await(ctx context.Context, done <-chan struct{}) error {
	c.waiting.Add(1)
	defer c.waiting.Add(-1)
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", envoy.ErrUnavailable, ctx.Err())
	}
}

func (c *rosterCache) expires(roster routeRoster) time.Time {
	if roster.answered {
		return roster.sent.Add(c.ttl)
	}
	return roster.sent.Add(c.silenceTTL)
}

func (s *server) fetchRouteRosterAhead(left time.Duration, now, seen time.Time) {
	cache := &s.rosters
	cache.mu.Lock()
	defer cache.mu.Unlock()
	lead := min(2*cache.took, cache.ttl/2)
	if left > lead || cache.fetch != nil || cache.storing != nil || cache.built.sent.After(seen) || cache.failedAhead.Equal(seen) {
		return
	}
	s.startRouteRosterFetch(now, seen)
}

func (s *server) startRouteRosterFetch(now, ahead time.Time) *rosterFetch {
	fetch := &rosterFetch{
		rosterStorage: &rosterStorage{stored: make(chan struct{})},
		ahead:         ahead,
		answered:      make(chan struct{}),
	}
	s.rosters.fetch = fetch
	s.detached.Begin(1)
	s.goReadWorker(func() {
		defer s.detached.Done()
		s.fetchRouteRoster(s.lifetime, fetch, now)
	})
	return fetch
}

func (s *server) routeRosterOrUnknown(ctx context.Context) routeRoster {
	roster, err := s.sendRouteRoster(ctx).finish(ctx, s, false)
	return routeRosterOrUnknown(ctx, roster, err)
}

func routeRosterOrUnknown(ctx context.Context, roster routeRoster, err error) routeRoster {
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: routes read unknown", "error", err)
		}
		roster.answered = false
		roster.reason = model.RouteReasonUnreachable
	}
	return roster
}

const (
	routeRosterStateColumns = `
	select statement_timestamp(), coalesce(r.answered, false), r.sent_at, r.expires_at,
	       coalesce(case when r.reason_sent_at = r.sent_at then r.reason end, ''),
	       coalesce(case when r.reason_sent_at = r.sent_at then r.retry_after end, '')`
	routeRosterRow = `
	from (values (true)) as one (present)
	left join route_roster r on true`

	routeRosterQuery = routeRosterStateColumns + `,
	       case when r.sent_at is distinct from $1::timestamptz then r.sessions end` + routeRosterRow
	routeRosterStateQuery = routeRosterStateColumns + routeRosterRow
)

func (s *server) storedRouteRoster(ctx context.Context) (routeRoster, time.Duration, time.Time, time.Time, error) {
	built, known := s.rosters.storedBasis()
	return s.rosters.scanStored(s.deps.Store.Pool.QueryRow(ctx, routeRosterQuery, known), built)
}

type queuedRouteRoster struct {
	roster   routeRoster
	left     time.Duration
	now      time.Time
	sent     time.Time
	known    time.Time
	asked    time.Time
	uncached bool
	err      error
	readTime time.Duration
}

func (s *server) queueRouteRoster(b *pgx.Batch) *queuedRouteRoster {
	if s.deps.Envoy == nil {
		return nil
	}
	if s.deps.ListenerRosterUncached {
		return &queuedRouteRoster{uncached: true}
	}
	built, known := s.rosters.storedBasis()
	read := &queuedRouteRoster{known: built.sent, asked: s.clock().Now()}
	b.Queue(routeRosterQuery, known).QueryRow(func(row pgx.Row) error {
		start := time.Now()
		read.roster, read.left, read.now, read.sent, read.err = s.rosters.scanStored(row, built)
		if read.err == nil {
			read.readTime = time.Since(start)
		}
		return read.err
	})
	return read
}

func (read *queuedRouteRoster) finish(ctx context.Context, s *server, awaitStorage bool) (routeRoster, error) {
	if read == nil {
		return routeRoster{reason: model.RouteReasonUnreachable}, nil
	}
	wait := read.readTime
	defer func() { accesslog.TimingOf(ctx).AddRosterWait(wait) }()
	if read.err != nil {
		return routeRoster{}, fmt.Errorf("read the stored listener answer: %w", read.err)
	}
	started := time.Now()
	defer func() { wait += time.Since(started) }()
	if read.uncached {
		return s.listRouteRoster(ctx), nil
	}
	if awaitStorage || read.left > 0 {
		return s.finishRouteRoster(ctx, s.storedRouteRoster, read.roster, read.left, read.now, read.sent)
	}
	return s.currentRouteRoster(ctx, read), nil
}

func (c *rosterCache) storedBasis() (routeRoster, *time.Time) {
	c.mu.Lock()
	built := c.built
	c.mu.Unlock()
	if built.sent.IsZero() {
		return built, nil
	}
	return built, &built.sent
}

func (c *rosterCache) scanStored(row pgx.Row, built routeRoster) (roster routeRoster, left time.Duration, now, sent time.Time, err error) {
	var answered bool
	var reason, retryAfter string
	var sentAt, expiresAt *time.Time
	var sessions []byte
	if err := row.Scan(&now, &answered, &sentAt, &expiresAt, &reason, &retryAfter, &sessions); err != nil {
		return routeRoster{}, 0, time.Time{}, time.Time{}, err
	}
	if sentAt == nil {
		return routeRoster{}, 0, now, time.Time{}, nil
	}
	roster = built
	if sessions != nil {
		if roster, err = c.remember(*sentAt, answered, reason, retryAfter, sessions); err != nil {
			return routeRoster{}, 0, time.Time{}, time.Time{}, err
		}
	}
	return roster, expiresAt.Sub(now), now, *sentAt, nil
}

func (s *server) storedRouteRosterState(ctx context.Context) (roster routeRoster, left time.Duration, now, sent time.Time, err error) {
	var answered bool
	var reason, retryAfter string
	var sentAt, expiresAt *time.Time
	if err := s.deps.Store.Pool.QueryRow(ctx, routeRosterStateQuery).
		Scan(&now, &answered, &sentAt, &expiresAt, &reason, &retryAfter); err != nil {
		return routeRoster{}, 0, time.Time{}, time.Time{}, err
	}
	if sentAt == nil {
		return routeRoster{}, 0, now, time.Time{}, nil
	}
	cache := &s.rosters
	cache.mu.Lock()
	roster = cache.built
	cache.mu.Unlock()
	if !roster.sent.Equal(*sentAt) {
		roster = routeRoster{answered: true}
		if !answered {
			roster = storedRosterFailure(reason, retryAfter)
		}
		roster.sent = *sentAt
	}
	return roster, expiresAt.Sub(now), now, *sentAt, nil
}

func (c *rosterCache) remember(sent time.Time, answered bool, reason, retryAfter string, sessions []byte) (routeRoster, error) {
	roster := storedRosterFailure(reason, retryAfter)
	if answered {
		var listed []envoy.Session
		if err := json.Unmarshal(sessions, &listed); err != nil {
			return routeRoster{}, err
		}
		for index := range listed {
			listed[index].State = cmp.Or(listed[index].State, envoy.StateLive)
		}
		roster = buildRouteRoster(listed)
	}
	roster.sent = sent
	return c.keep(roster), nil
}

func storedRosterFailure(reason, retryAfter string) routeRoster {
	failure := routeRoster{
		reason:     cmp.Or(reason, model.RouteReasonUnreachable),
		retryAfter: retryAfter,
		err:        errListenerSilence,
	}
	if failure.reason == model.RouteReasonRefilling {
		failure.err = errListenerRefill
	}
	return failure
}

func (c *rosterCache) keep(roster routeRoster) routeRoster {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case roster.sent.Equal(c.built.sent):
		return c.built
	case roster.sent.After(c.built.sent):
		c.built = roster
	}
	return roster
}

func (s *server) fetchRouteRoster(ctx context.Context, fetch *rosterFetch, sent time.Time) {
	cache := &s.rosters
	var answer routeRoster
	newer := false
	reading, cancel := s.clock().WithTimeout(ctx, cmp.Or(s.rosters.timeout, routeRosterTimeout))
	_, left, now, seen, err := s.storedRouteRosterState(reading)
	if err == nil {
		if fetch.ahead.IsZero() {
			sent = now
		}
		if left > 0 && seen.After(fetch.ahead) {
			answer, left, _, _, err = s.storedRouteRoster(reading)
			newer = err == nil && left > 0
		}
	}
	cancel()
	begun := s.clock().Now()
	if !newer {
		answer = s.listRouteRoster(ctx)
		answer.sent = sent
	}
	storage := fetch.rosterStorage
	storage.begun = begun
	if newer || fetch.ahead.IsZero() || answer.answered {
		storage.roster = answer
	}
	fetch.answer = answer

	cache.mu.Lock()
	cache.fetch = nil
	switch {
	case newer:
	case !fetch.ahead.IsZero() && !answer.answered:
		cache.failedAhead, cache.took = fetch.ahead, s.clock().Now().Sub(begun)
	case cache.storing == nil:
		cache.storing = storage
	default:
		if cache.pending != nil {
			cache.pending.roster = routeRoster{}
		}
		storage.superseded = cache.pending
		cache.pending = storage
	}
	storing, pending := cache.storing == storage, cache.pending == storage
	if (storing || pending) && answer.sent.After(cache.fetched.sent) &&
		(answer.answered || !cache.fetched.answered || !cache.expires(cache.fetched).After(answer.sent)) {
		cache.fetched = answer
	}
	cache.mu.Unlock()
	close(fetch.answered)
	switch {
	case storing:
		s.storeFetchedRosters(ctx, storage)
	case !pending:
		close(storage.stored)
	}
}

func (s *server) storeFetchedRosters(ctx context.Context, storage *rosterStorage) {
	cache := &s.rosters
	for storage != nil {
		answer := storage.roster
		roster, held := s.storeRouteRoster(ctx, answer.sent, answer)
		cache.mu.Lock()
		cache.took = s.clock().Now().Sub(storage.begun)
		if held && cache.fetched.sent.Equal(answer.sent) {
			cache.fetched = routeRoster{}
		}
		next := cache.pending
		cache.storing, cache.pending = next, nil
		cache.mu.Unlock()
		for done := storage; done != nil; done = done.superseded {
			done.roster = roster
			close(done.stored)
		}
		storage = next
	}
}

const storeRouteRosterQuery = `
	insert into route_roster (answered, sessions, sent_at, expires_at, reason, retry_after, reason_sent_at)
	values ($1::boolean, $2::jsonb, $3::timestamptz,
	        case when $1::boolean then $3::timestamptz + make_interval(secs => $4::float8)
	             else now() + make_interval(secs => $5::float8) end,
	        $6::text, $7::text, $3::timestamptz)
	on conflict (id) do update
	set answered = excluded.answered, sessions = excluded.sessions,
	    sent_at = excluded.sent_at, expires_at = excluded.expires_at,
	    reason = excluded.reason, retry_after = excluded.retry_after,
	    reason_sent_at = excluded.reason_sent_at
	where route_roster.sent_at < excluded.sent_at
	  and (excluded.answered or not route_roster.answered or route_roster.expires_at <= now())
	returning true`

func (s *server) storeRouteRoster(ctx context.Context, sent time.Time, own routeRoster) (roster routeRoster, held bool) {
	own.sent = sent
	sessions := []byte("[]")
	if len(own.sessions) > 0 {
		encoded, err := json.Marshal(own.sessions)
		if err != nil {
			return own, false
		}
		sessions = encoded
	}
	storing, cancel := s.clock().WithTimeout(ctx, routeRosterStoreTimeout)
	defer cancel()
	var stored bool
	err := s.deps.Store.Pool.QueryRow(storing, storeRouteRosterQuery,
		own.answered, sessions, sent, s.rosters.ttl.Seconds(), s.rosters.silenceTTL.Seconds(),
		own.reason, own.retryAfter).Scan(&stored)
	if err == nil {
		s.rosters.keep(own)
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

func (s *server) listRouteRoster(ctx context.Context) routeRoster {
	ctx, cancel := s.clock().WithTimeout(ctx, cmp.Or(s.rosters.timeout, routeRosterTimeout))
	defer cancel()
	sessions, err := s.deps.Envoy.Sessions(ctx)
	var refilling *envoy.RefillingError
	switch {
	case errors.As(err, &refilling):
		return routeRoster{reason: model.RouteReasonRefilling, retryAfter: refilling.RetryAfter, err: err}
	case err != nil:
		return routeRoster{reason: model.RouteReasonUnreachable, err: err}
	}
	return buildRouteRoster(sessions)
}

func (s *server) fetchAndStoreRouteRoster(ctx context.Context) (routeRoster, error) {
	var sent time.Time
	if err := s.deps.Store.Pool.QueryRow(ctx, `select now()`).Scan(&sent); err != nil {
		return routeRoster{}, fmt.Errorf("read the database's clock before the listener call: %w", err)
	}
	own := s.listRouteRoster(ctx)
	stored, _ := s.storeRouteRoster(ctx, sent, own)
	if !own.answered && stored.sent.Before(sent) {
		return own, nil
	}
	return stored, nil
}

func buildRouteRoster(listed []envoy.Session) routeRoster {
	roster := routeRoster{
		answered: true,
		sessions: listed,
		entries:  make(map[string]int, len(listed)),
		holders:  map[string]string{},
		listing:  &agentsListing{},
	}
	lastSeen := map[string]int64{}
	for index, session := range listed {
		roster.entries[session.SessionID] = index
		for _, role := range session.Roles {
			current, held := roster.holders[role]
			if held && (lastSeen[current] > session.LastSeen ||
				(lastSeen[current] == session.LastSeen && current < session.SessionID)) {
				continue
			}
			roster.holders[role] = session.SessionID
			lastSeen[session.SessionID] = session.LastSeen
		}
	}
	return roster
}

func (r routeRoster) reach(route *string) model.IssueRouteReach {
	if route == nil {
		return model.IssueRouteReach{}
	}
	if !r.answered {
		return model.IssueRouteReach{
			RouteStatus: new(model.RouteUnknown), RouteStatusReason: new(r.reason),
		}
	}
	parsed, err := model.ParseRoute(*route)
	if err != nil {
		return model.IssueRouteReach{RouteStatus: new(model.RouteNoHolder)}
	}
	holder := ""
	switch parsed.Kind {
	case "role":
		holder = r.holders[parsed.ID]
	case "session":
		holder = parsed.ID
	}
	switch r.state(holder) {
	case envoy.StateLive:
		return model.IssueRouteReach{RouteStatus: new(model.RouteLive), RouteHolder: &holder}
	case envoy.StateUnresponsive:
		return model.IssueRouteReach{
			RouteStatus: new(model.RouteHolderUnresponsive), RouteHolder: &holder,
		}
	}
	return model.IssueRouteReach{RouteStatus: new(model.RouteNoHolder)}
}

func (r routeRoster) claimLiveness(claim *model.IssueClaim, now time.Time) model.IssueClaimLiveness {
	if claim == nil || claim.Actor.Kind != "session" {
		return model.IssueClaimLiveness{}
	}
	if !r.answered {
		return model.IssueClaimLiveness{HolderState: new(model.ClaimHolderUnknown)}
	}
	held := r.state(claim.Actor.ID)
	var lastSeen int64
	if index, found := r.entries[claim.Actor.ID]; found {
		lastSeen = r.sessions[index].LastSeen
	}
	judged := judgeClaim(held, lastSeen, now)
	liveness := model.IssueClaimLiveness{HolderState: new(held)}
	if !judged.lastSeen.IsZero() {
		liveness.LastSeen = &judged.lastSeen
	}
	if !judged.takeableAt.IsZero() {
		liveness.TakeableAt = &judged.takeableAt
	}
	return liveness
}

func (r routeRoster) judge(issue *displaymodel.IssueSummary, now time.Time) {
	issue.IssueRouteReach = r.reach(issue.Route)
	if claim := issue.Claim; claim != nil && claim.Actor.Kind == "session" {
		liveness := r.claimLiveness(claim, now)
		issue.ClaimLiveness = &liveness
	}
}

func parseRouteStatusFilter(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	switch value {
	case "", model.RouteLive, model.RouteHolderUnresponsive, model.RouteNoHolder, model.RouteUnknown:
		return value, nil
	}
	return "", errorf(apicode.InvalidRouteStatus,
		"route_status must be %s, %s, %s or %s, got %q",
		model.RouteLive, model.RouteHolderUnresponsive, model.RouteNoHolder, model.RouteUnknown, raw)
}
