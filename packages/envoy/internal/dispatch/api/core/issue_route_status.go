package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type RouteRoster struct {
	Answered   bool            `json:"-" dispatch:"private"`
	Reason     string          `json:"-" dispatch:"private"`
	RetryAfter string          `json:"-" dispatch:"private"`
	Sessions   []envoy.Session `json:"-" dispatch:"private"`
	entries    map[string]int
	Holders    map[string]string `json:"-" dispatch:"private"`
	Unreadable []string          `json:"-" dispatch:"private"`
	newest     []string
	byID       []string
	sight      *rosterSight
	settled    bool
	Err        error `json:"-" dispatch:"private"`
	sent       time.Time
}

// SessionIDsIn answers the ids of every listed session in order, in a slice of the caller's own: every
// read until the next fetch shares the roster.
func (r RouteRoster) SessionIDsIn(order routing.QuerySort) []string {
	ids, reversed := r.newest, !order.Descending
	if order.Field == "session_id" {
		ids, reversed = r.byID, order.Descending
	}
	ids = slices.Clone(ids)
	if reversed {
		slices.Reverse(ids)
	}
	return ids
}

// SessionsOf answers the sessions of those ids that the roster lists, in the order of ids.
func (r RouteRoster) SessionsOf(ids []string) []envoy.Session {
	sessions := make([]envoy.Session, 0, len(ids))
	for _, id := range ids {
		if index, held := r.entries[id]; held {
			sessions = append(sessions, r.Sessions[index])
		}
	}
	return sessions
}

func (r RouteRoster) Lists(sessionID string) bool {
	_, held := r.entries[sessionID]
	return held
}

func (r RouteRoster) state(sessionID string) string {
	index, held := r.entries[sessionID]
	if !held {
		return envoy.StateGone
	}
	return r.Sessions[index].State
}

var errListenerSilence = fmt.Errorf("%w: the listener did not answer Dispatch's last read of its sessions", envoy.ErrUnavailable)

var errListenerRefill = fmt.Errorf("%w: the listener was refilling its sessions at Dispatch's last read of them", envoy.ErrRefilling)

const (
	RouteRosterTimeout      = 2 * time.Second
	routeRosterStoreTimeout = 30 * time.Second
)

const (
	RouteRosterTTL        = 5 * time.Second
	RouteRosterSilenceTTL = 5 * time.Second
)

// RosterCache holds the listener's last answers about its sessions, and the fetch and the stores that
// run. Reads that need a new answer share one fetch, by a flight of its own and not by singleflight:
// the fetch ends twice, once when the listener answers and once when that answer is stored, and
// while one store runs the newest later answer waits for the next.
type RosterCache struct {
	Ttl        time.Duration `json:"-" dispatch:"private"`
	SilenceTTL time.Duration `json:"-" dispatch:"private"`
	timeout    time.Duration

	mu          sync.Mutex
	built       RouteRoster
	fetched     RouteRoster
	took        time.Duration
	failedAhead time.Time
	fetch       *rosterFetch
	storing     *rosterStorage
	pending     *rosterStorage
	Hooks       rosterCacheHooks `json:"-" dispatch:"private"`
}

type rosterFetch struct {
	*rosterStorage
	ahead    time.Time
	answered chan struct{}
	answer   RouteRoster
}

type rosterStorage struct {
	stored     chan struct{}
	roster     RouteRoster
	begun      time.Time
	superseded *rosterStorage
}

type storedRosterRead func(context.Context) (roster RouteRoster, left time.Duration, now, sent time.Time, err error)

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
				return RouteRoster{Reason: model.RouteReasonUnreachable, Err: err}, nil
			}
			if ordinary || cache.expires(storage.roster).After(asked) {
				return storage.roster, nil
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
		cache.mu.Lock()
		now := read.now.Add(s.Clock().Now().Sub(read.asked))
		var best RouteRoster
		for _, kept := range [...]*RouteRoster{&cache.fetched, &cache.built} {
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
			return RouteRoster{Reason: model.RouteReasonUnreachable, Err: err}
		}
		if fetch.ahead.IsZero() {
			fallback, ordinary = fetch.answer, true
		}
	}
}

func (c *RosterCache) await(ctx context.Context, done <-chan struct{}) error {
	defer c.Hooks.BeforeWait()()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", envoy.ErrUnavailable, ctx.Err())
	}
}

func (c *RosterCache) expires(roster RouteRoster) time.Time {
	if roster.Answered {
		return roster.sent.Add(c.Ttl)
	}
	return roster.sent.Add(c.SilenceTTL)
}

func (s *Server) fetchRouteRosterAhead(left time.Duration, now, seen time.Time) {
	cache := &s.Rosters
	cache.mu.Lock()
	defer cache.mu.Unlock()
	lead := min(2*cache.took, cache.Ttl/2)
	if left > lead || cache.fetch != nil || cache.storing != nil || cache.built.sent.After(seen) || cache.failedAhead.Equal(seen) {
		return
	}
	s.startRouteRosterFetch(now, seen)
}

func (s *Server) startRouteRosterFetch(now, ahead time.Time) *rosterFetch {
	fetch := &rosterFetch{
		rosterStorage: &rosterStorage{stored: make(chan struct{})},
		ahead:         ahead,
		answered:      make(chan struct{}),
	}
	if s.GoReadWorker(s.Lifetime, func() { s.fetchRouteRoster(store.WithSystemWork(s.Lifetime), fetch, now) }) {
		s.Rosters.fetch = fetch
		return fetch
	}
	fetch.answer = RouteRoster{Reason: model.RouteReasonUnreachable, Err: ErrShuttingDown}
	fetch.roster = fetch.answer
	close(fetch.answered)
	close(fetch.stored)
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

func WarnRoutesUnknown(ctx context.Context, err error) {
	if ctx.Err() == nil {
		slog.Warn("dispatch: routes read unknown", apirefusal.LogFields(err)...)
	}
}

func RouteRosterOrUnknown(ctx context.Context, roster RouteRoster, err error) RouteRoster {
	if err != nil {
		WarnRoutesUnknown(ctx, err)
		roster.Answered = false
		roster.Reason = model.RouteReasonUnreachable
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

	RouteRosterQuery = routeRosterStateColumns + `,
	       case when r.sent_at is distinct from $1::timestamptz then r.sessions end,
	       case when r.unreadable_sent_at = r.sent_at then r.unreadable_roles end` + routeRosterRow
	routeRosterStateQuery = routeRosterStateColumns + routeRosterRow
)

func (s *Server) storedRouteRoster(ctx context.Context) (RouteRoster, time.Duration, time.Time, time.Time, error) {
	built, known := s.Rosters.storedBasis()
	return s.Rosters.scanStored(s.Deps.Store.Pool.QueryRow(ctx, RouteRosterQuery, known), built)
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
	built, known := s.Rosters.storedBasis()
	read := &QueuedRouteRoster{known: built.sent, asked: s.Clock().Now()}
	b.Queue(RouteRosterQuery, known).QueryRow(func(row pgx.Row) error {
		start := time.Now()
		read.roster, read.left, read.now, read.sent, read.Err = s.Rosters.scanStored(row, built)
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
	return roster.readBy(ctx), nil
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

func (c *RosterCache) storedBasis() (RouteRoster, *time.Time) {
	c.mu.Lock()
	built := c.built
	c.mu.Unlock()
	if built.sent.IsZero() {
		return built, nil
	}
	return built, &built.sent
}

func (c *RosterCache) scanStored(row pgx.Row, built RouteRoster) (roster RouteRoster, left time.Duration, now, sent time.Time, err error) {
	var answered bool
	var reason, retryAfter string
	var sentAt, expiresAt *time.Time
	var sessions []byte
	var unreadable []string
	if err := row.Scan(&now, &answered, &sentAt, &expiresAt, &reason, &retryAfter, &sessions, &unreadable); err != nil {
		return RouteRoster{}, 0, time.Time{}, time.Time{}, err
	}
	if sentAt == nil {
		return RouteRoster{}, 0, now, time.Time{}, nil
	}
	roster = built
	if sessions != nil {
		if roster, err = c.remember(*sentAt, answered, reason, retryAfter, sessions, unreadable); err != nil {
			return RouteRoster{}, 0, time.Time{}, time.Time{}, err
		}
	}
	return roster, expiresAt.Sub(now), now, *sentAt, nil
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
	cache.mu.Lock()
	roster = cache.built
	cache.mu.Unlock()
	if !roster.sent.Equal(*sentAt) {
		roster = RouteRoster{Answered: true}
		if !answered {
			roster = storedRosterFailure(reason, retryAfter)
		}
		roster.sent = *sentAt
	}
	return roster, expiresAt.Sub(now), now, *sentAt, nil
}

func (c *RosterCache) remember(
	sent time.Time, answered bool, reason, retryAfter string, sessions []byte, unreadable []string,
) (RouteRoster, error) {
	roster := storedRosterFailure(reason, retryAfter)
	if answered {
		var listed []envoy.Session
		if err := json.Unmarshal(sessions, &listed); err != nil {
			return RouteRoster{}, err
		}
		for index := range listed {
			listed[index].State = cmp.Or(listed[index].State, envoy.StateLive)
		}
		roster = buildRouteRoster(listed)
		roster.Unreadable = unreadable
	}
	roster.sent = sent
	return c.keep(roster), nil
}

func storedRosterFailure(reason, retryAfter string) RouteRoster {
	failure := RouteRoster{
		Reason:     cmp.Or(reason, model.RouteReasonUnreachable),
		RetryAfter: retryAfter,
		Err:        errListenerSilence,
	}
	if failure.Reason == model.RouteReasonRefilling {
		failure.Err = errListenerRefill
	}
	return failure
}

func (c *RosterCache) keep(roster RouteRoster) RouteRoster {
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

func (s *Server) fetchRouteRoster(ctx context.Context, fetch *rosterFetch, sent time.Time) {
	cache := &s.Rosters
	var answer RouteRoster
	newer := false
	reading, cancel := s.Clock().WithTimeout(ctx, cmp.Or(s.Rosters.timeout, RouteRosterTimeout))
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
	begun := s.Clock().Now()
	if !newer {
		answer = s.ListRouteRoster(ctx)
		answer.sent = sent
	}
	storage := fetch.rosterStorage
	storage.begun = begun
	if newer || fetch.ahead.IsZero() || answer.Answered {
		storage.roster = answer
	}
	fetch.answer = answer

	cache.mu.Lock()
	cache.fetch = nil
	switch {
	case newer:
	case !fetch.ahead.IsZero() && !answer.Answered:
		cache.failedAhead, cache.took = fetch.ahead, s.Clock().Now().Sub(begun)
	case cache.storing == nil:
		cache.storing = storage
	default:
		if cache.pending != nil {
			cache.pending.roster = RouteRoster{}
		}
		storage.superseded = cache.pending
		cache.pending = storage
	}
	storing, pending := cache.storing == storage, cache.pending == storage
	if (storing || pending) && answer.sent.After(cache.fetched.sent) &&
		(answer.Answered || !cache.fetched.Answered || !cache.expires(cache.fetched).After(answer.sent)) {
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

func (s *Server) storeFetchedRosters(ctx context.Context, storage *rosterStorage) {
	cache := &s.Rosters
	for storage != nil {
		answer := storage.roster
		roster, held := s.storeRouteRoster(ctx, answer.sent, answer)
		cache.mu.Lock()
		cache.took = s.Clock().Now().Sub(storage.begun)
		if held && cache.fetched.sent.Equal(answer.sent) {
			cache.fetched = RouteRoster{}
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
	insert into route_roster (answered, sessions, sent_at, expires_at, reason, retry_after, reason_sent_at,
	                          unreadable_roles, unreadable_sent_at)
	values ($1::boolean, $2::jsonb, $3::timestamptz,
	        case when $1::boolean then $3::timestamptz + make_interval(secs => $4::float8)
	             else now() + make_interval(secs => $5::float8) end,
	        $6::text, $7::text, $3::timestamptz, $8::text[], $3::timestamptz)
	on conflict (id) do update
	set answered = excluded.answered, sessions = excluded.sessions,
	    sent_at = excluded.sent_at, expires_at = excluded.expires_at,
	    reason = excluded.reason, retry_after = excluded.retry_after,
	    reason_sent_at = excluded.reason_sent_at,
	    unreadable_roles = excluded.unreadable_roles, unreadable_sent_at = excluded.unreadable_sent_at
	where route_roster.sent_at < excluded.sent_at
	  and (excluded.answered or not route_roster.answered or route_roster.expires_at <= now())
	returning true`

func (s *Server) storeRouteRoster(ctx context.Context, sent time.Time, own RouteRoster) (roster RouteRoster, held bool) {
	own.sent = sent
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
		own.Reason, own.RetryAfter, own.Unreadable).Scan(&stored)
	if err == nil {
		s.Rosters.keep(own)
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
	ctx, cancel := s.Clock().WithTimeout(ctx, cmp.Or(s.Rosters.timeout, RouteRosterTimeout))
	defer cancel()
	sessions, err := s.Deps.Envoy.Sessions(ctx)
	var refilling *envoy.RefillingError
	switch {
	case errors.As(err, &refilling):
		return RouteRoster{Reason: model.RouteReasonRefilling, RetryAfter: refilling.RetryAfter, Err: err}
	case err != nil:
		return RouteRoster{Reason: model.RouteReasonUnreachable, Err: err}
	}
	if s.Deps.RoleHolders == nil {
		return buildRouteRoster(sessions)
	}
	held, err := s.Deps.RoleHolders.Holders(ctx)
	if err != nil {
		return RouteRoster{Reason: model.RouteReasonUnreachable, Err: err}
	}
	var last RouteRoster
	if len(held.Unreadable) > 0 {
		if last, _, _, _, err = s.storedRouteRoster(ctx); err != nil {
			slog.Warn("dispatch: read who last held the roles that cannot be read now; their routes read unknown", "error", err)
		}
	}
	unreadable := giveRolesToTheirHolders(sessions, held, last.Holders)
	roster := buildRouteRoster(sessions)
	roster.Unreadable = unreadable
	return roster
}

func giveRolesToTheirHolders(listed []envoy.Session, held envoy.HeldRoles, last map[string]string) (unreadable []string) {
	holderOf := maps.Clone(held.Holders)
	for role := range held.Unreadable {
		holderOf[role] = last[role]
	}
	rolesOf := make(map[string][]string, len(holderOf))
	for _, role := range slices.Sorted(maps.Keys(holderOf)) {
		rolesOf[holderOf[role]] = append(rolesOf[holderOf[role]], role)
	}
	unread := maps.Clone(held.Unreadable)
	for index := range listed {
		listenersOwn := slices.DeleteFunc(listed[index].Roles, func(role string) bool {
			_, elsewhere := holderOf[role]
			return elsewhere
		})
		own := rolesOf[listed[index].SessionID]
		listed[index].Roles = append(listenersOwn, own...)
		for _, role := range own {
			delete(unread, role)
		}
	}
	return slices.Sorted(maps.Keys(unread))
}

func buildRouteRoster(listed []envoy.Session) RouteRoster {
	roster := RouteRoster{
		Answered: true,
		Sessions: listed,
		entries:  make(map[string]int, len(listed)),
		Holders:  map[string]string{},
	}
	lastSeen := map[string]int64{}
	for index, session := range listed {
		roster.entries[session.SessionID] = index
		for _, role := range session.Roles {
			current, held := roster.Holders[role]
			if held && (lastSeen[current] > session.LastSeen ||
				(lastSeen[current] == session.LastSeen && current < session.SessionID)) {
				continue
			}
			roster.Holders[role] = session.SessionID
			lastSeen[session.SessionID] = session.LastSeen
		}
	}
	roster.newest, roster.byID = orderedSessionIDs(listed)
	return roster
}

func orderedSessionIDs(listed []envoy.Session) (newest, byID []string) {
	ordered := make([]*envoy.Session, len(listed))
	for index := range listed {
		ordered[index] = &listed[index]
	}
	slices.SortFunc(ordered, func(left, right *envoy.Session) int {
		return cmp.Or(cmp.Compare(right.LastSeen, left.LastSeen), strings.Compare(left.SessionID, right.SessionID))
	})
	newest = make([]string, len(ordered))
	for index, session := range ordered {
		newest[index] = session.SessionID
	}
	byID = slices.Clone(newest)
	slices.Sort(byID)
	return newest, byID
}

func (r RouteRoster) Reach(route *string) model.IssueRouteReach {
	if route == nil {
		return model.IssueRouteReach{}
	}
	if !r.Answered {
		return model.IssueRouteReach{
			RouteStatus: new(model.RouteUnknown), RouteStatusReason: new(r.Reason),
		}
	}
	if parsed, err := model.ParseRoute(*route); err == nil && parsed.Kind == "role" && slices.Contains(r.Unreadable, parsed.ID) && r.readsRole(parsed.ID, "") {
		return model.IssueRouteReach{
			RouteStatus: new(model.RouteUnknown), RouteStatusReason: new(model.RouteReasonUnreachable),
		}
	}
	holder := r.holderOf(*route)
	if r.hides(holder) {
		return model.IssueRouteReach{RouteStatus: new(model.RouteNoHolder)}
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

func (r RouteRoster) readsRole(role, holder string) bool {
	return r.sight == nil || access.ReadsDelivery(r.sight.viewer, "role:"+role, holder)
}

func (r RouteRoster) holderOf(route string) string {
	parsed, err := model.ParseRoute(route)
	if err != nil {
		return ""
	}
	switch parsed.Kind {
	case "role":
		holder := r.Holders[parsed.ID]
		if !r.readsRole(parsed.ID, holder) {
			return ""
		}
		return holder
	case "session":
		return parsed.ID
	}
	return ""
}

func (r RouteRoster) ClaimLiveness(claim *model.IssueClaim, now time.Time) model.IssueClaimLiveness {
	if claim == nil || claim.Actor.Kind != "session" {
		return model.IssueClaimLiveness{}
	}
	if !r.Answered {
		return model.IssueClaimLiveness{HolderState: new(model.ClaimHolderUnknown)}
	}
	held := r.state(claim.Actor.ID)
	var lastSeen int64
	if index, found := r.entries[claim.Actor.ID]; found {
		lastSeen = r.Sessions[index].LastSeen
	}
	judged := JudgeClaim(held, lastSeen, now)
	if r.hides(claim.Actor.ID) {
		if !judged.Takeable {
			return model.IssueClaimLiveness{HolderState: new(model.ClaimHolderUnknown)}
		}
		return model.IssueClaimLiveness{HolderState: new(envoy.StateGone), TakeableAt: new(now.UTC())}
	}
	liveness := model.IssueClaimLiveness{HolderState: new(held)}
	if !judged.LastSeen.IsZero() {
		liveness.LastSeen = &judged.LastSeen
	}
	if !judged.TakeableAt.IsZero() {
		liveness.TakeableAt = &judged.TakeableAt
	}
	return liveness
}

func (r RouteRoster) Judge(issue *displaymodel.IssueSummary, now time.Time) {
	issue.IssueRouteReach = r.Reach(issue.Route)
	if claim := issue.Claim; claim != nil && claim.Actor.Kind == "session" {
		liveness := r.ClaimLiveness(claim, now)
		issue.ClaimLiveness = &liveness
	}
}
