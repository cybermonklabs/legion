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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// routeRoster is the listener's answer. shown and sees are nil in one that hides nothing (readShownRoster).
type routeRoster struct {
	answered   bool
	reason     string
	retryAfter string
	sessions   []envoy.Session
	entries    map[string]int
	holders    map[string]string
	shown      map[string]bool
	sees       func(project string) bool
	err        error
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

	mu        sync.Mutex
	built     routeRoster
	builtSent time.Time
	fetch     *rosterFetch
	waiting   atomic.Int32
}

type rosterFetch struct {
	done   chan struct{}
	roster routeRoster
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
	roster, fresh, now, seen, err := s.storedRouteRoster(ctx)
	if err != nil {
		return routeRoster{}, fmt.Errorf("read the stored listener answer: %w", err)
	}
	if fresh {
		return roster, nil
	}
	cache := &s.rosters
	cache.mu.Lock()
	fetch := cache.fetch
	if fetch == nil {
		if cache.builtSent.After(seen) {
			roster = cache.built
			cache.mu.Unlock()
			return roster, nil
		}
		fetch = &rosterFetch{done: make(chan struct{})}
		cache.fetch = fetch
		s.goReadWorker(func() { s.fetchRouteRoster(s.lifetime, fetch, now) })
	}
	cache.waiting.Add(1)
	cache.mu.Unlock()
	defer cache.waiting.Add(-1)
	select {
	case <-fetch.done:
		return fetch.roster, nil
	case <-ctx.Done():
		return routeRoster{reason: model.RouteReasonUnreachable, err: fmt.Errorf("%w: %w", envoy.ErrUnavailable, ctx.Err())}, nil
	}
}

// readShownRoster is readRouteRoster for an answer or a filter that tells where a route leads (reach): a role that only
// sessions hidden from the caller hold has no holder, and a hidden session answers as one that is not live. A hidden
// session still counts where a claim is judged (claimLiveness, blockingClaimHolders): whether a claim can be taken shows
// nobody. It costs one statement more for a caller from whom something is hidden. Call it with no transaction open.
func (s *server) readShownRoster(ctx context.Context) (routeRoster, error) {
	roster, err := s.readRouteRoster(ctx)
	if err != nil || !roster.answered {
		return roster, err
	}
	ctx = asof.WithoutCut(ctx)
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return routeRoster{}, err
	}
	if viewerSeesEveryRow(viewer) {
		return roster, nil
	}
	ids := make([]string, len(roster.sessions))
	for index, session := range roster.sessions {
		ids[index] = session.SessionID
	}
	if roster.shown, err = s.projectVisibleSessions(ctx, ids, viewer); err != nil {
		return routeRoster{}, err
	}
	roster.holders = roleHolders(roster.sessions, roster.shown)
	roster.sees = referenceSeen(ctx)
	return roster, nil
}

func (s *server) routeRosterOrUnknown(ctx context.Context) routeRoster {
	return rosterOrUnknown(ctx, s.readRouteRoster)
}

func (s *server) shownRosterOrUnknown(ctx context.Context) routeRoster {
	return rosterOrUnknown(ctx, s.readShownRoster)
}

func rosterOrUnknown(ctx context.Context, read func(context.Context) (routeRoster, error)) routeRoster {
	roster, err := read(ctx)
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

func (s *server) storedRouteRoster(ctx context.Context) (roster routeRoster, fresh bool, now, sent time.Time, err error) {
	cache := &s.rosters
	cache.mu.Lock()
	built, builtSent := cache.built, cache.builtSent
	cache.mu.Unlock()
	var known *time.Time
	if !builtSent.IsZero() {
		known = &builtSent
	}
	var answered bool
	var reason, retryAfter string
	var sentAt, expiresAt *time.Time
	var sessions []byte
	if err := s.deps.Store.Pool.QueryRow(ctx, routeRosterQuery, known).
		Scan(&now, &answered, &sentAt, &expiresAt, &reason, &retryAfter, &sessions); err != nil {
		return routeRoster{}, false, time.Time{}, time.Time{}, err
	}
	if sentAt == nil {
		return routeRoster{}, false, now, time.Time{}, nil
	}
	roster = built
	if sessions != nil {
		if roster, err = cache.remember(*sentAt, answered, reason, retryAfter, sessions); err != nil {
			return routeRoster{}, false, time.Time{}, time.Time{}, err
		}
	}
	return roster, expiresAt.After(now), now, *sentAt, nil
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
	c.keep(sent, roster)
	return roster, nil
}

func (c *rosterCache) keep(sent time.Time, roster routeRoster) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sent.After(c.builtSent) {
		c.built, c.builtSent = roster, sent
	}
}

func (s *server) fetchRouteRoster(ctx context.Context, fetch *rosterFetch, sent time.Time) {
	fetch.roster = s.storeRouteRoster(ctx, sent, s.listRouteRoster(ctx))
	cache := &s.rosters
	cache.mu.Lock()
	cache.fetch = nil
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
	returning true`

func (s *server) storeRouteRoster(ctx context.Context, sent time.Time, own routeRoster) routeRoster {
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
		s.rosters.keep(sent, own)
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

func buildRouteRoster(listed []envoy.Session) routeRoster {
	roster := routeRoster{
		answered: true,
		sessions: listed,
		entries:  make(map[string]int, len(listed)),
		holders:  roleHolders(listed, nil),
	}
	for index, session := range listed {
		roster.entries[session.SessionID] = index
	}
	return roster
}

// roleHolders is the session last seen with each role, among those of listed that shown has, or among all where shown is
// nil.
func roleHolders(listed []envoy.Session, shown map[string]bool) map[string]string {
	holders := map[string]string{}
	lastSeen := map[string]int64{}
	for _, session := range listed {
		if shown != nil && !shown[session.SessionID] {
			continue
		}
		for _, role := range session.Roles {
			current, held := holders[role]
			if held && (lastSeen[current] > session.LastSeen ||
				(lastSeen[current] == session.LastSeen && current < session.SessionID)) {
				continue
			}
			holders[role] = session.SessionID
			lastSeen[session.SessionID] = session.LastSeen
		}
	}
	return holders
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
		if r.shown == nil || r.shown[parsed.ID] {
			holder = parsed.ID
		}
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
	index, listed := r.entries[claim.Actor.ID]
	if listed {
		lastSeen = r.sessions[index].LastSeen
	}
	judged := judgeClaim(held, lastSeen, now)
	if r.sees != nil && (hidesDispatchActor(claim.Actor, "", r.sees) || listed && !r.shown[claim.Actor.ID]) {
		// An unresponsive holder's takeable_at is its last_seen plus a fixed grace. So a reader from whom the holder is
		// hidden gets the time of this read, and only once the claim can be taken.
		hidden := model.IssueClaimLiveness{HolderState: new(model.ClaimHolderUnknown)}
		if judged.takeable {
			hidden.TakeableAt = new(now.UTC())
		}
		return hidden
	}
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
