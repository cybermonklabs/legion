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
	// sent is the sent_at of the answer the roster is: the stored row's for a roster read from
	// it, and for one this process's call got, when that call counts as sent (storeRouteRoster),
	// whether or not its store succeeded. Zero for a roster no store has seen. GET /api/v2/agents
	// holds its page to it: a page whose kept rows (agent_roster_state) are older than the roster
	// the request accepted is a store that failed, and is refused rather than answered.
	sent time.Time
	// listing is GET /api/v1/agents' listing of sessions (agentsListing), built by the roster's
	// first list and shared, like sessions, by every copy of the roster, so the roster's rows are
	// ordered and encoded once however many lists read it. It is nil for a roster
	// buildRouteRoster did not build, whose list builds a listing for itself.
	listing *agentsListing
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

const routeRosterTimeout = 2 * time.Second

const (
	routeRosterTTL        = 5 * time.Second
	routeRosterSilenceTTL = 5 * time.Second
)

type rosterCache struct {
	ttl        time.Duration
	silenceTTL time.Duration
	timeout    time.Duration

	mu    sync.Mutex
	built routeRoster
	// took is how long this process's last fetch ran, its listener call and its store of the
	// answer, on the server's clock (Deps.Clock), so a test on a fake that stands still
	// (clocktest.New) measures zero; it is zero before the first fetch. Twice it, at most half of
	// ttl, is the lead: a read of a stored answer due to expire within it starts the next fetch
	// (fetchRouteRosterAhead).
	took time.Duration
	// failedAhead is the sent_at of the stored answer whose early fetch met a listener that failed,
	// did not answer or was refilling, zero while none has: no read starts a second early fetch
	// for that answer, and the first read after its expiry fetches as a read of a stale row does.
	failedAhead time.Time
	fetch       *rosterFetch
	waiting     atomic.Int32
}

type rosterFetch struct {
	done   chan struct{}
	roster routeRoster
	// ahead is the sent_at of the stored answer this fetch was started ahead of, by a read that
	// found that answer fresh but due to expire within the lead; zero for a fetch a read of a
	// stale or missing row started.
	ahead time.Time
}

func (s *server) readRouteRoster(ctx context.Context) (routeRoster, error) {
	if s.deps.Envoy == nil {
		return routeRoster{reason: model.RouteReasonUnreachable}, nil
	}
	started := time.Now()
	defer func() { accesslog.TimingOf(ctx).AddRosterWait(time.Since(started)) }()
	if s.deps.ListenerRosterUncached {
		return s.listRouteRoster(ctx), nil
	}
	cache := &s.rosters
	for {
		roster, left, now, seen, err := s.storedRouteRoster(ctx)
		if err != nil {
			return routeRoster{}, fmt.Errorf("read the stored listener answer: %w", err)
		}
		if left > 0 {
			if roster.answered {
				s.fetchRouteRosterAhead(left, now, seen)
			}
			return roster, nil
		}
		cache.mu.Lock()
		fetch := cache.fetch
		if fetch == nil {
			if cache.built.sent.After(seen) {
				roster = cache.built
				cache.mu.Unlock()
				return roster, nil
			}
			fetch = s.startRouteRosterFetch(now, time.Time{})
		}
		cache.waiting.Add(1)
		cache.mu.Unlock()
		select {
		case <-fetch.done:
			cache.waiting.Add(-1)
		case <-ctx.Done():
			cache.waiting.Add(-1)
			return routeRoster{reason: model.RouteReasonUnreachable, err: fmt.Errorf("%w: %w", envoy.ErrUnavailable, ctx.Err())}, nil
		}
		// A fetch a read of a stale row started answers an answer sent after that row. An early
		// fetch whose listener gave no answer answers no roster, and this read found the answer it
		// ran ahead of expired: it reads the row again.
		if fetch.ahead.IsZero() || fetch.roster.sent.After(seen) {
			return fetch.roster, nil
		}
	}
}

// fetchRouteRosterAhead starts the next fetch for a read that found the stored answer, sent at
// seen, fresh for left more by the database's clock, whose now() it read as now: when left is
// within the lead (twice this process's last fetch, at most half the answered TTL), no fetch is
// in flight, this process has not built a later answer already (which the row's next read shows),
// and no early fetch has failed for this answer. The fetch runs on the server's lifetime, its call
// counted as sent at now, as a fetch a read of a stale row starts does, and the read that calls
// this waits for none of it. A stored silence starts none (readRouteRoster): it keeps its window.
func (s *server) fetchRouteRosterAhead(left time.Duration, now, seen time.Time) {
	cache := &s.rosters
	cache.mu.Lock()
	defer cache.mu.Unlock()
	lead := min(2*cache.took, cache.ttl/2)
	if left > lead || cache.fetch != nil || cache.built.sent.After(seen) || cache.failedAhead.Equal(seen) {
		return
	}
	s.startRouteRosterFetch(now, seen)
}

// startRouteRosterFetch makes a fetch this process's one in flight and starts it, its call counted
// as sent at now, the database's clock on the read that starts it; ahead is the sent_at of the
// stored answer it runs ahead of, zero for a read of a stale or missing row. It is called with
// s.rosters.mu held and no fetch in flight.
func (s *server) startRouteRosterFetch(now, ahead time.Time) *rosterFetch {
	fetch := &rosterFetch{done: make(chan struct{}), ahead: ahead}
	s.rosters.fetch = fetch
	// The fetch is every waiting read's, so it runs on the server's lifetime rather than on the
	// request that started it, whose end must not end it and whose values (its
	// transaction-tracking mark among them) belong to that request alone; the fetch bound still
	// limits it, and a shutdown ends it.
	s.goReadWorker(func() { s.fetchRouteRoster(s.lifetime, fetch, now) })
	return fetch
}

func (s *server) routeRosterOrUnknown(ctx context.Context) routeRoster {
	roster, err := s.readRouteRoster(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: routes read unknown", "error", err)
		}
		roster.answered = false
		roster.reason = model.RouteReasonUnreachable
	}
	return roster
}

const routeRosterQuery = `
	select now(), coalesce(r.answered, false), r.sent_at, r.expires_at,
	       coalesce(case when r.reason_sent_at = r.sent_at then r.reason end, ''),
	       coalesce(case when r.reason_sent_at = r.sent_at then r.retry_after end, ''),
	       case when r.sent_at is distinct from $1::timestamptz then r.sessions end
	from (values (true)) as one (present)
	left join route_roster r on true`

func (s *server) storedRouteRoster(ctx context.Context) (roster routeRoster, left time.Duration, now, sent time.Time, err error) {
	cache := &s.rosters
	cache.mu.Lock()
	built := cache.built
	cache.mu.Unlock()
	var known *time.Time
	if !built.sent.IsZero() {
		known = &built.sent
	}
	var answered bool
	var reason, retryAfter string
	var sentAt, expiresAt *time.Time
	var sessions []byte
	if err := s.deps.Store.Pool.QueryRow(ctx, routeRosterQuery, known).
		Scan(&now, &answered, &sentAt, &expiresAt, &reason, &retryAfter, &sessions); err != nil {
		return routeRoster{}, 0, time.Time{}, time.Time{}, err
	}
	if sentAt == nil {
		return routeRoster{}, 0, now, time.Time{}, nil
	}
	roster = built
	if sessions != nil {
		if roster, err = cache.remember(*sentAt, answered, reason, retryAfter, sessions); err != nil {
			return routeRoster{}, 0, time.Time{}, time.Time{}, err
		}
	}
	return roster, expiresAt.Sub(now), now, *sentAt, nil
}

func (c *rosterCache) remember(sent time.Time, answered bool, reason, retryAfter string, sessions []byte) (routeRoster, error) {
	roster := routeRoster{
		reason:     cmp.Or(reason, model.RouteReasonUnreachable),
		retryAfter: retryAfter,
		err:        errListenerSilence,
	}
	if roster.reason == model.RouteReasonRefilling {
		roster.err = errListenerRefill
	}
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
	begun := s.clock().Now()
	own := s.listRouteRoster(ctx)
	failedAhead := !fetch.ahead.IsZero() && !own.answered
	if !failedAhead {
		fetch.roster = s.storeRouteRoster(ctx, sent, own)
	}
	took := s.clock().Now().Sub(begun)
	cache := &s.rosters
	cache.mu.Lock()
	cache.fetch = nil
	cache.took = took
	if failedAhead {
		cache.failedAhead = fetch.ahead
	}
	cache.mu.Unlock()
	close(fetch.done)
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

func (s *server) storeRouteRoster(ctx context.Context, sent time.Time, own routeRoster) routeRoster {
	own.sent = sent
	sessions := []byte("[]")
	if len(own.sessions) > 0 {
		encoded, err := json.Marshal(own.sessions)
		if err != nil {
			return own
		}
		sessions = encoded
	}
	var stored bool
	err := s.deps.Store.Pool.QueryRow(ctx, storeRouteRosterQuery,
		own.answered, sessions, sent, s.rosters.ttl.Seconds(), s.rosters.silenceTTL.Seconds(),
		own.reason, own.retryAfter).Scan(&stored)
	if err == nil {
		s.rosters.keep(own)
		return own
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if newer, _, _, _, err := s.storedRouteRoster(ctx); err == nil {
			return newer
		}
		return own
	}
	if ctx.Err() == nil {
		slog.Warn("dispatch: store the listener's answer; this process alone reads it", "error", err)
	}
	return own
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

// fetchAndStoreRouteRoster asks the listener who is running on ctx, as a read with no shared fetch
// to wait on does, and stores its answer for every process (storeRouteRoster), its call counted as
// sent at the database's clock just before it: GET /api/v2/agents in the uncached mode of an
// end-to-end process, and during a shutdown drain, whose process's own fetch can no longer answer.
// So the roster such a read accepts is the one it pages, from the rows its store kept. GET
// /api/v1/agents asks the listener the same way and stores nothing (agentsRoster).
// A failed read of the database's clock answers that error. A listener that failed answers this
// read with that failure, as it did before a silence stopped replacing an answer inside its TTL
// (storeRouteRosterQuery): such a read asked the listener itself, so the stored answer that the
// store kept is not its answer. A silence the store refused because another process stored a
// later answer still accepts that answer, as it always has.
func (s *server) fetchAndStoreRouteRoster(ctx context.Context) (routeRoster, error) {
	var sent time.Time
	if err := s.deps.Store.Pool.QueryRow(ctx, `select now()`).Scan(&sent); err != nil {
		return routeRoster{}, fmt.Errorf("read the database's clock before the listener call: %w", err)
	}
	own := s.listRouteRoster(ctx)
	stored := s.storeRouteRoster(ctx, sent, own)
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
