package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	// marks is what the list holds of the standing marks: a list that may leave one out cannot
	// show that a session it does not name is gone.
	marks envoy.Marks
	// fieldsVisible is set on a request's copy, never on the shared roster.
	// Nil means the server is reading the roster without a viewer filter.
	fieldsVisible map[string]bool
	err           error
}

func (r routeRoster) state(sessionID string) string {
	index, held := r.entries[sessionID]
	if !held {
		return r.unlisted()
	}
	if r.fieldsVisible != nil && !r.fieldsVisible[sessionID] {
		return model.ClaimHolderUnknown
	}
	return r.sessions[index].State
}

func (r routeRoster) unlisted() string {
	if r.marks == envoy.MarksPartial {
		return model.ClaimHolderUnknown
	}
	return envoy.StateGone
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
	read := s.queueRouteRoster(&b, rosterAskScope{})
	if b.Len() != 0 {
		started := time.Now()
		read.err = s.deps.Store.Pool.SendBatch(ctx, &b).Close()
		read.readTime = time.Since(started)
	}
	return read.finish(ctx, s)
}

func (s *server) finishRouteRoster(ctx context.Context, stored storedRoster) routeRoster {
	if stored.fresh {
		roster := stored.roster
		roster.fieldsVisible = stored.fieldsVisible
		return roster
	}
	cache := &s.rosters
	cache.mu.Lock()
	fetch := cache.fetch
	if fetch == nil {
		if cache.builtSent.After(stored.sent) && cache.builtExpires().After(stored.now) {
			roster := cache.built
			cache.mu.Unlock()
			return roster
		}
		fetch = &rosterFetch{done: make(chan struct{})}
		cache.fetch = fetch
		now := stored.now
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

type routeSelection struct {
	routes    iter.Seq[*string]
	claimants iter.Seq[string]
}

// A nil selection is for filters applied before pagination. Other readers know their routes.
func (r routeRoster) candidates(selection *routeSelection) []rosterCandidate {
	if selection == nil {
		return rosterCandidates(r.sessions)
	}
	var rows []rosterCandidate
	seen := make(map[string]struct{})
	add := func(id string) {
		index, listed := r.entries[id]
		if _, repeated := seen[id]; !listed || repeated {
			return
		}
		seen[id] = struct{}{}
		rows = append(rows, rosterCandidate{ID: id, Projects: r.sessions[index].Projects})
	}
	if selection.routes != nil {
		for route := range selection.routes {
			add(r.routeHolder(route))
		}
	}
	if selection.claimants != nil {
		for claimant := range selection.claimants {
			add(claimant)
		}
	}
	return rows
}

func (s *server) issueRouteRoster(ctx context.Context, route *string, claim *model.IssueClaim) routeRoster {
	return s.routeRosterOrUnknown(ctx, &routeSelection{
		routes: slices.Values([]*string{route}), claimants: slices.Values([]string{issueClaimSession(claim)}),
	})
}

// pageRouteSelection names the routes and claim holders of rows already read, so the viewer
// check reads only those sessions.
func pageRouteSelection[T any](rows []T, summary func(*T) *displaymodel.IssueSummary) *routeSelection {
	return &routeSelection{routes: func(yield func(*string) bool) {
		for i := range rows {
			if !yield(summary(&rows[i]).Route) {
				return
			}
		}
	}, claimants: func(yield func(string) bool) {
		for i := range rows {
			if !yield(issueClaimSession(summary(&rows[i]).Claim)) {
				return
			}
		}
	}}
}

// readRouteRosterForViewer answers the viewer's view of the shared roster, or an error and no
// roster: the shared roster carries no viewer filter, so a caller that kept it after a failed
// viewer check would show every holder's current state.
func (s *server) readRouteRosterForViewer(ctx context.Context, selection *routeSelection) (routeRoster, error) {
	roster, err := s.readRouteRoster(ctx)
	if err != nil {
		return routeRoster{}, err
	}
	return s.routeRosterForViewer(ctx, roster, selection)
}

func (s *server) routeRosterForViewer(ctx context.Context, roster routeRoster, selection *routeSelection) (routeRoster, error) {
	if len(roster.sessions) == 0 {
		return roster, nil
	}
	if roster.fieldsVisible == nil {
		candidates := roster.candidates(selection)
		if len(candidates) == 0 {
			roster.fieldsVisible = map[string]bool{}
			return roster, nil
		}
		viewer, err := s.requestViewer(ctx)
		if err != nil {
			return routeRoster{}, err
		}
		visible, err := s.readRosterFieldVisibility(ctx, viewer, candidates)
		if err != nil {
			return routeRoster{}, err
		}
		roster.fieldsVisible = visible
	}
	view := rosterView{server: s, ctx: ctx}
	defer view.close()
	for id, visible := range roster.fieldsVisible {
		index, listed := roster.entries[id]
		if visible && listed {
			row := roster.sessions[index]
			roster.fieldsVisible[id] = view.confirm(id, row.State, row.Owner)
		}
	}
	return roster, nil
}

// If the shared answer or its viewer check fails, report every route and claim unknown, naming no
// holder, without hiding the issue.
func (s *server) routeRosterOrUnknown(ctx context.Context, selection *routeSelection) routeRoster {
	roster, err := s.readRouteRosterForViewer(ctx, selection)
	return routeRosterOrUnknown(ctx, roster, err)
}

func routeRosterOrUnknown(ctx context.Context, roster routeRoster, err error) routeRoster {
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: routes read unknown", "error", err)
		}
		return routeRoster{reason: model.RouteReasonUnreachable}
	}
	return roster
}

var routeRosterQuery = `
	select statement_timestamp(), coalesce(r.answered, false), r.sent_at, r.expires_at,
	       coalesce(case when r.reason_sent_at = r.sent_at then r.reason end, ''),
	       coalesce(case when r.reason_sent_at = r.sent_at then r.retry_after end, ''),
	       ` + storedRosterMarks + `,
	       case when r.sent_at is distinct from $1::timestamptz then r.sessions end,
	       case when $2::jsonb is not null and r.answered and r.expires_at > statement_timestamp() then (
	           select coalesce(jsonb_object_agg(candidate.session_id, ` + access.RosterFieldsClause("candidate.session_id", "candidate.projects", "$2") + `), '{}'::jsonb)
	           from jsonb_to_recordset(r.sessions) as candidate(session_id text, projects jsonb, roles jsonb)
	           where (candidate.session_id = any($3::text[]) or candidate.roles ?| $4::text[])
	             and ` + access.SessionClause("candidate.session_id", "$2") + `
	       ) end
	from (values (true)) as one (present)
	left join route_roster r on true`

// storedRosterMarks is what the stored answer holds of the standing marks. A release before the
// marks column writes the row without naming it, so the column counts only for its own sent_at.
const storedRosterMarks = `coalesce(case when r.marks_sent_at = r.sent_at then r.marks end, '')`

// rosterMarksAsked is what this process's list asks of the standing marks; MarksPartial stands
// for an answer it could not take whole.
func (s *server) rosterMarksAsked() envoy.Marks {
	if s.deps.Envoy != nil && s.deps.Envoy.IncludesSuspended() {
		return envoy.MarksPartial
	}
	return envoy.MarksNotAsked
}

// rosterMarksAccepted restricts each process to lists requested with its own display setting.
func (s *server) rosterMarksAccepted() []string {
	if s.rosterMarksAsked() == envoy.MarksNotAsked {
		return []string{string(envoy.MarksNotAsked)}
	}
	return []string{string(envoy.MarksComplete), string(envoy.MarksPartial)}
}

type storedRoster struct {
	roster        routeRoster
	fieldsVisible map[string]bool
	held          bool
	fresh         bool
	now           time.Time
	sent          time.Time
}

func (s *server) storedRouteRoster(ctx context.Context) (storedRoster, error) {
	built, known := s.rosters.storedBasis()
	return s.rosters.scanStored(s.deps.Store.Pool.QueryRow(ctx, routeRosterQuery, known, nil, nil, nil), built, s.rosterMarksAccepted())
}

type queuedRouteRoster struct {
	storedRoster
	uncached bool
	err      error
	readTime time.Duration
}

type rosterAskScope struct {
	viewer   []byte
	sessions []string
	roles    []string
}

func (s *server) queueRouteRoster(b *pgx.Batch, scope rosterAskScope) *queuedRouteRoster {
	if s.deps.Envoy == nil {
		return nil
	}
	if s.deps.ListenerRosterUncached {
		return &queuedRouteRoster{uncached: true}
	}
	read := new(queuedRouteRoster)
	built, known := s.rosters.storedBasis()
	accepted := s.rosterMarksAccepted()
	b.Queue(routeRosterQuery, known, scope.viewer, scope.sessions, scope.roles).QueryRow(func(row pgx.Row) error {
		start := time.Now()
		read.storedRoster, read.err = s.rosters.scanStored(row, built, accepted)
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
		roster = s.finishRouteRoster(ctx, read.storedRoster)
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

func (cache *rosterCache) scanStored(row pgx.Row, built routeRoster, accepted []string) (storedRoster, error) {
	var answered bool
	var reason, retryAfter, marks string
	var sentAt, expiresAt *time.Time
	var sessions []byte
	var stored storedRoster
	if err := row.Scan(&stored.now, &answered, &sentAt, &expiresAt, &reason, &retryAfter, &marks, &sessions, &stored.fieldsVisible); err != nil {
		return storedRoster{}, err
	}
	if sentAt == nil {
		return stored, nil
	}
	stored.sent = *sentAt
	if !slices.Contains(accepted, marks) {
		return stored, nil
	}
	stored.roster = built
	if sessions != nil {
		var err error
		if stored.roster, err = cache.remember(*sentAt, answered, reason, retryAfter, envoy.Marks(marks), sessions); err != nil {
			return storedRoster{}, err
		}
	}
	stored.held, stored.fresh = true, expiresAt.After(stored.now)
	return stored, nil
}

func (c *rosterCache) remember(sent time.Time, answered bool, reason, retryAfter string, marks envoy.Marks, sessions []byte) (routeRoster, error) {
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
	roster.marks = marks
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
	insert into route_roster (answered, sessions, sent_at, expires_at, reason, retry_after, reason_sent_at, marks, marks_sent_at)
	values ($1::boolean, $2::jsonb, $3::timestamptz,
	        case when $1::boolean then $3::timestamptz + make_interval(secs => $4::float8)
	             else now() + make_interval(secs => $5::float8) end,
	        $6::text, $7::text, $3::timestamptz, $8::text, $3::timestamptz)
	on conflict (id) do update
	set answered = excluded.answered, sessions = excluded.sessions,
	    sent_at = excluded.sent_at, expires_at = excluded.expires_at,
	    reason = excluded.reason, retry_after = excluded.retry_after,
	    reason_sent_at = excluded.reason_sent_at,
	    marks = excluded.marks, marks_sent_at = excluded.marks_sent_at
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
		own.reason, own.retryAfter, string(own.marks)).Scan(&stored)
	if err == nil {
		s.rosters.keep(sent, own)
		return own
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if newer, err := s.storedRouteRoster(ctx); err == nil && newer.held {
			return newer.roster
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
	listed, err := s.deps.Envoy.SessionListing(ctx)
	var refilling *envoy.RefillingError
	switch {
	case errors.As(err, &refilling):
		return routeRoster{reason: model.RouteReasonRefilling, retryAfter: refilling.RetryAfter, marks: s.rosterMarksAsked(), err: err}
	case err != nil:
		return routeRoster{reason: model.RouteReasonUnreachable, marks: s.rosterMarksAsked(), err: err}
	}
	roster := buildRouteRoster(listed.Sessions)
	roster.marks = listed.Marks
	return roster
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

func (r routeRoster) routeHolder(route *string) string {
	if route == nil {
		return ""
	}
	parsed, err := model.ParseRoute(*route)
	if err != nil {
		return ""
	}
	switch parsed.Kind {
	case "role":
		return r.holders[parsed.ID]
	case "session":
		return parsed.ID
	default:
		return ""
	}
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
	holder := r.routeHolder(route)
	switch r.state(holder) {
	case model.ClaimHolderUnknown:
		return model.IssueRouteReach{RouteStatus: new(model.RouteUnknown)}
	case envoy.StateLive:
		return model.IssueRouteReach{RouteStatus: new(model.RouteLive), RouteHolder: &holder}
	case envoy.StateUnresponsive, envoy.StateSuspended:
		return model.IssueRouteReach{
			RouteStatus: new(model.RouteHolderUnresponsive), RouteHolder: &holder,
		}
	}
	return model.IssueRouteReach{RouteStatus: new(model.RouteNoHolder)}
}

// unlistedRoute is reach's answer for a route whose holder the roster does not list.
func (r routeRoster) unlistedRoute() string {
	if r.unlisted() == model.ClaimHolderUnknown {
		return model.RouteUnknown
	}
	return model.RouteNoHolder
}

func (r routeRoster) claimLiveness(claim *model.IssueClaim, now time.Time) model.IssueClaimLiveness {
	if claim == nil || claim.Actor.Kind != "session" {
		return model.IssueClaimLiveness{}
	}
	if !r.answered {
		return model.IssueClaimLiveness{HolderState: new(model.ClaimHolderUnknown)}
	}
	held := r.state(claim.Actor.ID)
	if held == model.ClaimHolderUnknown {
		return model.IssueClaimLiveness{HolderState: new(model.ClaimHolderUnknown)}
	}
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
