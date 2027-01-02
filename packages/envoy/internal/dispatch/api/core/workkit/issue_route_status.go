package workkit

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type RouteRoster struct {
	Answered   bool            `json:"-" dispatch:"private"`
	Reason     string          `json:"-" dispatch:"private"`
	RetryAfter string          `json:"-" dispatch:"private"`
	Sessions   []envoy.Session `json:"-" dispatch:"private"`
	entries    map[string]int
	Holders    map[string]string `json:"-" dispatch:"private"`
	newest     []string
	ByID       []string     `json:"-" dispatch:"private"`
	Sight      *rosterSight `json:"-" dispatch:"private"`
	Settled    bool         `json:"-" dispatch:"private"`
	Err        error        `json:"-" dispatch:"private"`
	Sent       time.Time    `json:"-" dispatch:"private"`
}

// SessionIDsIn answers the ids of every listed session in order, in a slice of the caller's own: every
// read until the next fetch shares the roster.
func (r RouteRoster) SessionIDsIn(order routing.QuerySort) []string {
	ids, reversed := r.newest, !order.Descending
	if order.Field == "session_id" {
		ids, reversed = r.ByID, order.Descending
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
	RouteRosterStoreTimeout = 30 * time.Second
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
	Timeout    time.Duration `json:"-" dispatch:"private"`

	Mu          sync.Mutex       `json:"-" dispatch:"private"`
	Built       RouteRoster      `json:"-" dispatch:"private"`
	Fetched     RouteRoster      `json:"-" dispatch:"private"`
	Took        time.Duration    `json:"-" dispatch:"private"`
	FailedAhead time.Time        `json:"-" dispatch:"private"`
	Fetch       *RosterFetch     `json:"-" dispatch:"private"`
	Storing     *RosterStorage   `json:"-" dispatch:"private"`
	Pending     *RosterStorage   `json:"-" dispatch:"private"`
	Hooks       rosterCacheHooks `json:"-" dispatch:"private"`
}

type RosterFetch struct {
	*RosterStorage `dispatch:"private"`
	Ahead          time.Time     `json:"-" dispatch:"private"`
	Answered       chan struct{} `json:"-" dispatch:"private"`
	Answer         RouteRoster   `json:"-" dispatch:"private"`
}

type RosterStorage struct {
	Stored     chan struct{}  `json:"-" dispatch:"private"`
	Roster     RouteRoster    `json:"-" dispatch:"private"`
	Begun      time.Time      `json:"-" dispatch:"private"`
	Superseded *RosterStorage `json:"-" dispatch:"private"`
}

type StoredRosterRead func(context.Context) (roster RouteRoster, left time.Duration, now, sent time.Time, err error)

func (c *RosterCache) Await(ctx context.Context, done <-chan struct{}) error {
	defer c.Hooks.BeforeWait()()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %w", envoy.ErrUnavailable, ctx.Err())
	}
}

func (c *RosterCache) Expires(roster RouteRoster) time.Time {
	if roster.Answered {
		return roster.Sent.Add(c.Ttl)
	}
	return roster.Sent.Add(c.SilenceTTL)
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
	       case when r.sent_at is distinct from $1::timestamptz then r.sessions end` + routeRosterRow
	RouteRosterStateQuery = routeRosterStateColumns + routeRosterRow
)

func (c *RosterCache) StoredBasis() (RouteRoster, *time.Time) {
	c.Mu.Lock()
	built := c.Built
	c.Mu.Unlock()
	if built.Sent.IsZero() {
		return built, nil
	}
	return built, &built.Sent
}

func (c *RosterCache) ScanStored(row pgx.Row, built RouteRoster) (roster RouteRoster, left time.Duration, now, sent time.Time, err error) {
	var answered bool
	var reason, retryAfter string
	var sentAt, expiresAt *time.Time
	var sessions []byte
	if err := row.Scan(&now, &answered, &sentAt, &expiresAt, &reason, &retryAfter, &sessions); err != nil {
		return RouteRoster{}, 0, time.Time{}, time.Time{}, err
	}
	if sentAt == nil {
		return RouteRoster{}, 0, now, time.Time{}, nil
	}
	roster = built
	if sessions != nil {
		if roster, err = c.remember(*sentAt, answered, reason, retryAfter, sessions); err != nil {
			return RouteRoster{}, 0, time.Time{}, time.Time{}, err
		}
	}
	return roster, expiresAt.Sub(now), now, *sentAt, nil
}

func (c *RosterCache) remember(sent time.Time, answered bool, reason, retryAfter string, sessions []byte) (RouteRoster, error) {
	roster := StoredRosterFailure(reason, retryAfter)
	if answered {
		var listed []envoy.Session
		if err := json.Unmarshal(sessions, &listed); err != nil {
			return RouteRoster{}, err
		}
		for index := range listed {
			listed[index].State = cmp.Or(listed[index].State, envoy.StateLive)
		}
		roster = BuildRouteRoster(listed)
	}
	roster.Sent = sent
	return c.Keep(roster), nil
}

func StoredRosterFailure(reason, retryAfter string) RouteRoster {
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

func (c *RosterCache) Keep(roster RouteRoster) RouteRoster {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	switch {
	case roster.Sent.Equal(c.Built.Sent):
		return c.Built
	case roster.Sent.After(c.Built.Sent):
		c.Built = roster
	}
	return roster
}

const StoreRouteRosterQuery = `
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

func BuildRouteRoster(listed []envoy.Session) RouteRoster {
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
	roster.newest, roster.ByID = orderedSessionIDs(listed)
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

func (r RouteRoster) holderOf(route string) string {
	parsed, err := model.ParseRoute(route)
	if err != nil {
		return ""
	}
	switch parsed.Kind {
	case "role":
		holder := r.Holders[parsed.ID]
		if r.Sight != nil && !access.ReadsDelivery(r.Sight.viewer, "role:"+parsed.ID, holder) {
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
