package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	var b pgx.Batch
	read := s.queueRouteRoster(&b)
	if b.Len() != 0 {
		started := time.Now()
		read.err = s.deps.Store.Pool.SendBatch(ctx, &b).Close()
		read.readTime = time.Since(started)
	}
	return read.finish(ctx, s)
}

func (s *server) finishRouteRoster(ctx context.Context, roster routeRoster, fresh bool, now, seen time.Time) routeRoster {
	if fresh {
		return roster
	}
	cache := &s.rosters
	cache.mu.Lock()
	fetch := cache.fetch
	if fetch == nil {
		if cache.builtSent.After(seen) && cache.builtExpires().After(now) {
			roster = cache.built
			cache.mu.Unlock()
			return roster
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
		return fetch.roster
	case <-ctx.Done():
		return routeRoster{reason: model.RouteReasonUnreachable, err: fmt.Errorf("%w: %w", envoy.ErrUnavailable, ctx.Err())}
	}
}

func (s *server) routeRosterOrUnknown(ctx context.Context) routeRoster {
	roster, err := s.readRouteRoster(ctx)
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

const routeRosterQuery = `
	select statement_timestamp(), coalesce(r.answered, false), r.sent_at, r.expires_at,
	       coalesce(case when r.reason_sent_at = r.sent_at then r.reason end, ''),
	       coalesce(case when r.reason_sent_at = r.sent_at then r.retry_after end, ''),
	       case when r.sent_at is distinct from $1::timestamptz then r.sessions end
	from (values (true)) as one (present)
	left join route_roster r on true`

func (s *server) storedRouteRoster(ctx context.Context) (routeRoster, bool, time.Time, time.Time, error) {
	built, known := s.rosters.storedBasis()
	return s.rosters.scanStored(s.deps.Store.Pool.QueryRow(ctx, routeRosterQuery, known), built)
}

type queuedRouteRoster struct {
	roster   routeRoster
	fresh    bool
	now      time.Time
	sent     time.Time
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
	read := new(queuedRouteRoster)
	built, known := s.rosters.storedBasis()
	b.Queue(routeRosterQuery, known).QueryRow(func(row pgx.Row) error {
		start := time.Now()
		read.roster, read.fresh, read.now, read.sent, read.err = s.rosters.scanStored(row, built)
		if read.err == nil {
			read.readTime = time.Since(start)
		}
		return read.err
	})
	return read
}

func (read *queuedRouteRoster) finish(ctx context.Context, s *server) (routeRoster, error) {
	if read == nil {
		return routeRoster{reason: model.RouteReasonUnreachable}, nil
	}
	wait := read.readTime
	defer func() { accesslog.TimingOf(ctx).AddRosterWait(wait) }()
	if read.err != nil {
		return routeRoster{}, fmt.Errorf("read the stored listener answer: %w", read.err)
	}
	started := time.Now()
	var roster routeRoster
	if read.uncached {
		roster = s.listRouteRoster(ctx)
	} else {
		roster = s.finishRouteRoster(ctx, read.roster, read.fresh, read.now, read.sent)
	}
	wait += time.Since(started)
	return roster, nil
}

func (cache *rosterCache) builtExpires() time.Time {
	if cache.built.answered {
		return cache.builtSent.Add(cache.ttl)
	}
	return cache.builtSent.Add(cache.silenceTTL)
}

func (cache *rosterCache) storedBasis() (routeRoster, *time.Time) {
	cache.mu.Lock()
	built, builtSent := cache.built, cache.builtSent
	cache.mu.Unlock()
	if builtSent.IsZero() {
		return built, nil
	}
	return built, &builtSent
}

func (cache *rosterCache) scanStored(row pgx.Row, built routeRoster) (roster routeRoster, fresh bool, now, sent time.Time, err error) {
	var answered bool
	var reason, retryAfter string
	var sentAt, expiresAt *time.Time
	var sessions []byte
	if err := row.Scan(&now, &answered, &sentAt, &expiresAt, &reason, &retryAfter, &sessions); err != nil {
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
	if s.deps.RoleHolders != nil {
		held, err := s.deps.RoleHolders.Holders(ctx)
		if err != nil {
			return routeRoster{reason: model.RouteReasonUnreachable, err: err}
		}
		giveRolesToTheirHolders(sessions, held)
	}
	return buildRouteRoster(sessions)
}

func giveRolesToTheirHolders(listed []envoy.Session, held []envoy.HeldRole) {
	rolesOf := make(map[string][]string, len(held))
	leased := make(map[string]struct{}, len(held))
	for _, role := range held {
		rolesOf[role.SessionID] = append(rolesOf[role.SessionID], role.Role)
		leased[role.Role] = struct{}{}
	}
	for index := range listed {
		listenersOwn := slices.DeleteFunc(listed[index].Roles, func(role string) bool {
			_, elsewhere := leased[role]
			return elsewhere
		})
		listed[index].Roles = append(listenersOwn, rolesOf[listed[index].SessionID]...)
	}
}

func buildRouteRoster(listed []envoy.Session) routeRoster {
	roster := routeRoster{
		answered: true,
		sessions: listed,
		entries:  make(map[string]int, len(listed)),
		holders:  map[string]string{},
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
