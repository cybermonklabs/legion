package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type RouteRoster struct {
	Answered   bool            `json:"-" dispatch:"private"`
	Reason     string          `json:"-" dispatch:"private"`
	RetryAfter string          `json:"-" dispatch:"private"`
	Sessions   []envoy.Session `json:"-" dispatch:"private"`
	entries    map[string]int
	holders    map[string]string
	shown      func(sessionID string) bool
	hides      func(model.Actor) bool
	Err        error `json:"-" dispatch:"private"`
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

const RouteRosterTimeout = 2 * time.Second

const (
	RouteRosterTTL        = 5 * time.Second
	RouteRosterSilenceTTL = 5 * time.Second
)

type RosterCache struct {
	Ttl        time.Duration `json:"-" dispatch:"private"`
	SilenceTTL time.Duration `json:"-" dispatch:"private"`
	timeout    time.Duration

	mu        sync.Mutex
	built     RouteRoster
	builtSent time.Time
	fetch     *rosterFetch
	waiting   atomic.Int32
}

type rosterFetch struct {
	done   chan struct{}
	roster RouteRoster
}

func (s *Server) ReadRouteRoster(ctx context.Context) (RouteRoster, error) {
	var b pgx.Batch
	read := s.QueueRouteRoster(&b)
	if b.Len() != 0 {
		started := time.Now()
		read.err = s.Deps.Store.Pool.SendBatch(ctx, &b).Close()
		read.readTime = time.Since(started)
	}
	return read.finish(ctx, s)
}

func (s *Server) finishRouteRoster(ctx context.Context, roster RouteRoster, fresh bool, now, seen time.Time) RouteRoster {
	if fresh {
		return roster
	}
	cache := &s.Rosters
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
		s.GoReadWorker(func() { s.fetchRouteRoster(s.Lifetime, fetch, now) })
	}
	cache.waiting.Add(1)
	cache.mu.Unlock()
	defer cache.waiting.Add(-1)
	select {
	case <-fetch.done:
		return fetch.roster
	case <-ctx.Done():
		return RouteRoster{Reason: model.RouteReasonUnreachable, Err: fmt.Errorf("%w: %w", envoy.ErrUnavailable, ctx.Err())}
	}
}

// ReadShownRoster is ReadRouteRoster as ctx's reader may see it: no route leads to a session that is hidden from them,
// and a role whose name gives a project hidden from them is a role that nobody holds. Sessions still lists every session.
func (s *Server) ReadShownRoster(ctx context.Context) (RouteRoster, error) {
	roster, err := s.ReadRouteRoster(ctx)
	if err != nil || !roster.Answered {
		return roster, err
	}
	ctx = asof.WithoutCut(ctx)
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return RouteRoster{}, err
	}
	if access.SeesEveryRow(viewer) {
		return roster, nil
	}
	ids := make([]string, len(roster.Sessions))
	for index, session := range roster.Sessions {
		ids[index] = session.SessionID
	}
	if roster.shown, err = ShownSessionsTo(ctx, s.Deps.Store.Pool, viewer, ids); err != nil {
		return RouteRoster{}, err
	}
	hidden, err := hiddenRoleProjects(ctx, s.Deps.Store.Pool, viewer, roster.Sessions)
	if err != nil {
		return RouteRoster{}, err
	}
	roster.holders = roleHolders(roster.Sessions, roster.shown, hidden)
	return roster, nil
}

func hiddenRoleProjects(ctx context.Context, q store.Queryer, viewer model.Viewer, sessions []envoy.Session) ([]string, error) {
	if !viewer.AnyPrivate {
		return nil, nil
	}
	var named []string
	for _, session := range sessions {
		for _, role := range session.Roles {
			named = append(named, legionclaim.RoleProjects(role)...)
		}
	}
	if len(named) == 0 {
		return nil, nil
	}
	slices.Sort(named)
	rows, err := q.Query(ctx, `select named.key from unnest($1::text[]) named(key) where not `+
		access.RoleProjectClause("named.key", "$2"), slices.Compact(named), access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which roles name a hidden project: %w", err)
	}
	hidden, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which roles name a hidden project: %w", err)
	}
	return hidden, nil
}

func (s *Server) RouteRosterOrUnknown(ctx context.Context) RouteRoster {
	return rosterOrUnknown(ctx, s.ReadRouteRoster)
}

// ShownRosterOrUnknown is ReadShownRoster with every route unknown where the read fails.
func (s *Server) ShownRosterOrUnknown(ctx context.Context) RouteRoster {
	return rosterOrUnknown(ctx, s.ReadShownRoster)
}

func rosterOrUnknown(ctx context.Context, read func(context.Context) (RouteRoster, error)) RouteRoster {
	roster, err := read(ctx)
	return routeRosterOrUnknown(ctx, roster, err)
}

func routeRosterOrUnknown(ctx context.Context, roster RouteRoster, err error) RouteRoster {
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: routes read unknown", "error", err)
		}
		roster.Answered = false
		roster.Reason = model.RouteReasonUnreachable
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

func (s *Server) storedRouteRoster(ctx context.Context) (RouteRoster, bool, time.Time, time.Time, error) {
	built, known := s.Rosters.storedBasis()
	return s.Rosters.scanStored(s.Deps.Store.Pool.QueryRow(ctx, routeRosterQuery, known), built)
}

type queuedRouteRoster struct {
	roster   RouteRoster
	fresh    bool
	now      time.Time
	sent     time.Time
	uncached bool
	err      error
	readTime time.Duration
}

func (s *Server) QueueRouteRoster(b *pgx.Batch) *queuedRouteRoster {
	if s.Deps.Envoy == nil {
		return nil
	}
	if s.Deps.ListenerRosterUncached {
		return &queuedRouteRoster{uncached: true}
	}
	read := new(queuedRouteRoster)
	built, known := s.Rosters.storedBasis()
	b.Queue(routeRosterQuery, known).QueryRow(func(row pgx.Row) error {
		start := time.Now()
		read.roster, read.fresh, read.now, read.sent, read.err = s.Rosters.scanStored(row, built)
		if read.err == nil {
			read.readTime = time.Since(start)
		}
		return read.err
	})
	return read
}

func (read *queuedRouteRoster) finish(ctx context.Context, s *Server) (RouteRoster, error) {
	if read == nil {
		return RouteRoster{Reason: model.RouteReasonUnreachable}, nil
	}
	wait := read.readTime
	defer func() { accesslog.TimingOf(ctx).AddRosterWait(wait) }()
	if read.err != nil {
		return RouteRoster{}, fmt.Errorf("read the stored listener answer: %w", read.err)
	}
	started := time.Now()
	var roster RouteRoster
	if read.uncached {
		roster = s.ListRouteRoster(ctx)
	} else {
		roster = s.finishRouteRoster(ctx, read.roster, read.fresh, read.now, read.sent)
	}
	wait += time.Since(started)
	return roster, nil
}

func (cache *RosterCache) builtExpires() time.Time {
	if cache.built.Answered {
		return cache.builtSent.Add(cache.Ttl)
	}
	return cache.builtSent.Add(cache.SilenceTTL)
}

func (cache *RosterCache) storedBasis() (RouteRoster, *time.Time) {
	cache.mu.Lock()
	built, builtSent := cache.built, cache.builtSent
	cache.mu.Unlock()
	if builtSent.IsZero() {
		return built, nil
	}
	return built, &builtSent
}

func (cache *RosterCache) scanStored(row pgx.Row, built RouteRoster) (roster RouteRoster, fresh bool, now, sent time.Time, err error) {
	var answered bool
	var reason, retryAfter string
	var sentAt, expiresAt *time.Time
	var sessions []byte
	if err := row.Scan(&now, &answered, &sentAt, &expiresAt, &reason, &retryAfter, &sessions); err != nil {
		return RouteRoster{}, false, time.Time{}, time.Time{}, err
	}
	if sentAt == nil {
		return RouteRoster{}, false, now, time.Time{}, nil
	}
	roster = built
	if sessions != nil {
		if roster, err = cache.remember(*sentAt, answered, reason, retryAfter, sessions); err != nil {
			return RouteRoster{}, false, time.Time{}, time.Time{}, err
		}
	}
	return roster, expiresAt.After(now), now, *sentAt, nil
}

func (c *RosterCache) remember(sent time.Time, answered bool, reason, retryAfter string, sessions []byte) (RouteRoster, error) {
	roster := RouteRoster{
		Reason:     cmp.Or(reason, model.RouteReasonUnreachable),
		RetryAfter: retryAfter,
		Err:        errListenerSilence,
	}
	if roster.Reason == model.RouteReasonRefilling {
		roster.Err = errListenerRefill
	}
	if answered {
		var listed []envoy.Session
		if err := json.Unmarshal(sessions, &listed); err != nil {
			return RouteRoster{}, err
		}
		for index := range listed {
			listed[index].State = cmp.Or(listed[index].State, envoy.StateLive)
		}
		roster = buildRouteRoster(listed)
	}
	c.keep(sent, roster)
	return roster, nil
}

func (c *RosterCache) keep(sent time.Time, roster RouteRoster) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sent.After(c.builtSent) {
		c.built, c.builtSent = roster, sent
	}
}

func (s *Server) fetchRouteRoster(ctx context.Context, fetch *rosterFetch, sent time.Time) {
	fetch.roster = s.storeRouteRoster(ctx, sent, s.ListRouteRoster(ctx))
	cache := &s.Rosters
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

func (s *Server) storeRouteRoster(ctx context.Context, sent time.Time, own RouteRoster) RouteRoster {
	sessions := []byte("[]")
	if len(own.Sessions) > 0 {
		encoded, err := json.Marshal(own.Sessions)
		if err != nil {
			return own
		}
		sessions = encoded
	}
	var stored bool
	err := s.Deps.Store.Pool.QueryRow(ctx, storeRouteRosterQuery,
		own.Answered, sessions, sent, s.Rosters.Ttl.Seconds(), s.Rosters.SilenceTTL.Seconds(),
		own.Reason, own.RetryAfter).Scan(&stored)
	if err == nil {
		s.Rosters.keep(sent, own)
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
	return buildRouteRoster(sessions)
}

func buildRouteRoster(listed []envoy.Session) RouteRoster {
	roster := RouteRoster{
		Answered: true,
		Sessions: listed,
		entries:  make(map[string]int, len(listed)),
		holders:  roleHolders(listed, everySession, nil),
	}
	for index, session := range listed {
		roster.entries[session.SessionID] = index
	}
	return roster
}

func roleHolders(listed []envoy.Session, shown func(sessionID string) bool, hiddenProjects []string) map[string]string {
	holders := map[string]string{}
	lastSeen := map[string]int64{}
	for _, session := range listed {
		if !shown(session.SessionID) {
			continue
		}
		for _, role := range session.Roles {
			if len(hiddenProjects) > 0 && slices.ContainsFunc(legionclaim.RoleProjects(role), func(project string) bool {
				return slices.Contains(hiddenProjects, project)
			}) {
				continue
			}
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

func (r RouteRoster) Reach(route *string) model.IssueRouteReach {
	if route == nil {
		return model.IssueRouteReach{}
	}
	if !r.Answered {
		return model.IssueRouteReach{
			RouteStatus: new(model.RouteUnknown), RouteStatusReason: new(r.Reason),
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
		if r.shown == nil || r.shown(parsed.ID) {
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

// Judging is r ready to judge claims: it reads which of their claimants are hidden from ctx's reader. A roster of
// ReadShownRoster needs it before ClaimLiveness; for any other it reads nothing.
func (r RouteRoster) Judging(ctx context.Context, q store.Queryer, claims ...*model.IssueClaim) (RouteRoster, error) {
	if r.shown == nil {
		return r, nil
	}
	var claimants []model.Actor
	for _, claim := range claims {
		if claim != nil {
			claimants = append(claimants, claim.Actor)
		}
	}
	var err error
	r.hides, err = HiddenActorsOf(ctx, q, claimants...)
	return r, err
}

// ClaimLiveness gives the state of claim's holder. Of a holder hidden from the reader it says only whether the claim
// can be taken.
func (r RouteRoster) ClaimLiveness(claim *model.IssueClaim, now time.Time) model.IssueClaimLiveness {
	if claim == nil || claim.Actor.Kind != "session" {
		return model.IssueClaimLiveness{}
	}
	if !r.Answered {
		return model.IssueClaimLiveness{HolderState: new(model.ClaimHolderUnknown)}
	}
	held := r.state(claim.Actor.ID)
	var lastSeen int64
	index, listed := r.entries[claim.Actor.ID]
	if listed {
		lastSeen = r.Sessions[index].LastSeen
	}
	judged := judgeClaim(held, lastSeen, now)
	if r.shown != nil && (listed && !r.shown(claim.Actor.ID) || r.hides(claim.Actor)) {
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

// Judge gives each of count issues, which at names by index, its route's reach and its claim's liveness.
func (r RouteRoster) Judge(ctx context.Context, q store.Queryer, count int, at func(int) *displaymodel.IssueSummary, now time.Time) error {
	if r.shown != nil {
		claims := make([]*model.IssueClaim, count)
		for index := range claims {
			claims[index] = at(index).Claim
		}
		var err error
		if r, err = r.Judging(ctx, q, claims...); err != nil {
			return err
		}
	}
	for index := range count {
		issue := at(index)
		issue.IssueRouteReach = r.Reach(issue.Route)
		if claim := issue.Claim; claim != nil && claim.Actor.Kind == "session" {
			liveness := r.ClaimLiveness(claim, now)
			issue.ClaimLiveness = &liveness
		}
	}
	return nil
}
