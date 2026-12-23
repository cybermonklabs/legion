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

// An issue's route says where its messages go; whether that reaches anyone is a separate fact,
// and an issue routed to a role nobody holds reads as owned while nobody is working it. So every
// issue read carries route_status beside the route (GET /api/v2/issues/{key} in reach, where
// include=reach asks for it), judged against the listener's live-session list (GET /v1/sessions,
// each row carrying the roles its session holds), never one lookup per issue. Every process
// judges against one stored copy of that list, the route_roster row (migration 0159), and GET
// /api/v1/agents and GET /api/v2/agents (agentsRoster) list the sessions of that same copy: a read
// uses it while it is fresh by the database's clock, so a route_status or an agents list can be up
// to routeRosterTTL (5 s) old, and inside that age every process reads a route the same way, and a
// filtered listing paged across processes is cut from one answer. A process that finds the row
// stale or missing asks the listener once however many of its reads are waiting, issue reads and
// agents lists alike (rosterCache's single-flight fetch), and stores the answer for every process;
// a read that finds the row about to go stale starts that fetch ahead of the expiry and waits for
// none of it (readRouteRoster).
// Like fetchHolderLiveness, the listener call runs with no transaction open and no pooled
// connection held (envoy_resolve.go carries the reason). A read that waits for the fetch waits on
// the listener too, so the rule binds every caller of readRouteRoster: both versions' issue lists
// (readIssueListing) and issue reads (getIssue, getIssueV2) call it only once their pooled reads
// have finished, agentsRoster before either agents list reads its kept rows, and a new caller
// must do the same.
//
// no_holder is one read and says only "nobody right now": a session that restarts or moves
// between agent boxes keeps its id but is absent from the listener for minutes. The read does not
// try to tell that gap from a vacancy with a last-seen time, because no such time comes with the
// roster: GET /v1/roles/{role} does report a lapsed holder's last_seen, and takes nothing from
// that holder to do it (its claim_released is always false), but it answers for one role per
// call, which is the lookup per issue this file's whole design refuses, and the last-seen memory
// behind it is the answering listener's own process cache, not the shared registry.
// `dispatch issues --help` (route_status) asks for two reads ten minutes apart instead.

// routeRoster is one listener answer about who is running. answered is false when the listener
// is unconfigured or gave no list; every route then reads unknown, and reason says why:
// model.RouteReasonRefilling for the listener's refilling answer, whose Retry-After rides in
// retryAfter, model.RouteReasonUnreachable for anything else. Both ride on the stored row with
// the answer they came with, so a refill one process met is a refill on every process
// (dispatch://INFRA-261). Its maps and its session slice are read-only once built, since every
// read in this process served from one stored answer shares them (rosterCache.built): a reader
// that sorts or edits the sessions copies them first, and never writes a session's Roles or
// Capabilities, which every copy shares too.
type routeRoster struct {
	answered bool
	// reason is why an unanswered roster gave no list: model.RouteReasonRefilling, with the
	// listener's Retry-After in retryAfter, or model.RouteReasonUnreachable. Both are stored on
	// the route_roster row beside the answer, so every process reads one silence the same way.
	reason     string
	retryAfter string
	// sessions is the listener's answer, in the listener's order. It carries the unresponsive
	// sessions as well as the live ones (the client asks with include=unresponsive), so a row's
	// presence is no longer liveness: every reader tests the row's State.
	sessions []envoy.Session
	// entries maps a session id to the index of its row in sessions, which holds the row itself:
	// a roster of a few hundred sessions keeps one copy of each. A session the registry holds no
	// record of, live or unresponsive, is simply absent, which is the one membership test left
	// in this file and means gone.
	entries map[string]int
	// holders maps a role to the session holding it, whatever that session's state. The listener
	// gives a role one holder (last claim wins); should two rows ever name one role, the most
	// recently seen session is named, and the id breaks a tie, so a read never flips between
	// them - and the most recently seen is the live one when a lapsed claim lingers beside it.
	holders map[string]string
	// err is why the roster did not answer: the listener client's own error when this process's
	// fetch got it, errListenerSilence or errListenerRefill when the silence was read from a row
	// another fetch stored, or, for a read whose request ended while it waited on the shared
	// fetch, envoy.ErrUnavailable wrapping the request's context error. It matches
	// envoy.ErrRefilling when reason is model.RouteReasonRefilling and envoy.ErrUnavailable
	// otherwise. It is nil when the roster answered or the listener is unconfigured.
	err error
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

// state is the state the roster holds for a session: the row's own, or envoy.StateGone when the
// roster holds no row for it. The roster lists every session the registry holds a record of,
// live and unresponsive alike, so an absent row is a session the registry has no record of -
// which is exactly gone. It answers for an unanswered roster too, and a caller that has not
// checked answered must not read that as gone.
func (r routeRoster) state(sessionID string) string {
	index, held := r.entries[sessionID]
	if !held {
		return envoy.StateGone
	}
	return r.sessions[index].State
}

// errListenerSilence is the err of a stored silence this process did not fetch itself: the row
// says only that the listener failed or did not answer, not the error the fetching process saw.
var errListenerSilence = fmt.Errorf("%w: the listener did not answer Dispatch's last read of its sessions", envoy.ErrUnavailable)

// errListenerRefill is the err of a stored refilling answer this process did not fetch itself:
// the row says the listener refused its session list while it refills, not the error the
// fetching process saw. Like the listener's own refusal it matches envoy.ErrRefilling and not
// envoy.ErrUnavailable, and the Retry-After the listener sent is the roster's retryAfter.
var errListenerRefill = fmt.Errorf("%w: the listener was refilling its sessions at Dispatch's last read of them", envoy.ErrRefilling)

// routeRosterTimeout bounds the one listener read a roster fetch makes. The listener answers in
// milliseconds; a listener that has stopped answering would otherwise hold every issue list and
// detail, and every agents list, waiting on that fetch for the client's whole five-second window,
// when the read's answer is only "unknown" (an issue read) or a 503 (the agents list). The bound
// runs on the server's clock (Deps.Clock), as the client's window does: a test whose stand-in
// holds the read runs the server on a clocktest fake and moves it to the bound to end the read,
// or holds the fake still so that neither the bound nor the window ends it.
const routeRosterTimeout = 2 * time.Second

// routeRosterTTL is how long one listener answer serves every process's issue reads and agents
// lists. A route that reads no_holder already means only "nobody right now" (above), and
// `dispatch issues` counts an issue unowned only when a read ten minutes later agrees, so five
// seconds of age changes no decision, nor does it
// for an agents list a human or a session reads to pick a target; it takes the listener call off
// every read but one in five seconds, and the decode of the whole fleet's list off every read but
// one per process. A test process may set another (Deps.RouteRosterTTL).
// No read is served an answer older than routeRosterTTL, counted from when its call was sent
// (fetchRouteRoster), however early its fetch began. So that the read after each expiry does not
// wait out a whole fetch, a read that finds the stored answer due to expire within the lead -
// twice this process's last fetch, at most half of routeRosterTTL, and zero before its first -
// starts the next fetch then and answers the stored answer at once (readRouteRoster): at ten
// times today's fleet, a fetch's store of the whole roster (storeRouteRosterQuery, whose
// agent_roster_kept trigger expands it into agent_roster) takes long enough that an answer fetched
// only once the last one expired lands near its own expiry, and every read until it lands waits.
// routeRosterSilenceTTL is how long a listener that failed or did not answer is left alone: every
// read in that window, on every process, answers at once rather than waiting out
// routeRosterTimeout of its own, an issue read with every route unknown and an agents list with a
// 503 ENVOY_UNAVAILABLE. An early fetch's failure opens no window (fetchRouteRoster). A failed
// fetch serves that failure, never an older answer, so this window changes no answer's age; it is
// as long as routeRosterTTL so that a listener that hangs costs fewer routeRosterTimeout waits:
// one shared wait per routeRosterTimeout+routeRosterSilenceTTL (7 s) rather than per 3 s. A
// route_status, unknown included, then lags the listener by at most routeRosterTTL, plus
// routeRosterTimeout while the listener hangs. A listener refilling its list is left alone for
// the silence window like any other unanswered fetch: its reason, and the Retry-After it sent, are
// the roster's and reach every read the window serves.
const (
	routeRosterTTL        = 5 * time.Second
	routeRosterSilenceTTL = 5 * time.Second
)

// rosterCache is how this process reads and refreshes the stored listener answer: the TTLs it
// stores an answer under, its one fetch in flight, how long its last fetch took, and the roster
// it last built from the stored row, so a read of a row that has not changed decodes nothing.
type rosterCache struct {
	// ttl and silenceTTL are how long an answered and an unanswered fetch's stored answer serves
	// reads; register sets routeRosterTTL (or Deps.RouteRosterTTL) and routeRosterSilenceTTL.
	// Zero keeps nothing past the fetch, though the reads that arrive while it runs still share it.
	ttl        time.Duration
	silenceTTL time.Duration
	// timeout overrides the bound on a fetch's listener read; zero, which every server the
	// deployment builds leaves it, means routeRosterTimeout. Either runs on the server's clock
	// (Deps.Clock). Only a test whose server runs on the real clock sets it, so that how long its
	// listener takes to answer is its own choice rather than a race against two seconds of wall
	// clock; a test on a clocktest fake moves the fake to the bound instead.
	timeout time.Duration

	mu sync.Mutex
	// built is the roster this process last built from a stored answer, whose sent is that
	// answer's sent_at, zero before any: a read of a row still carrying that sent_at takes built
	// rather than reading and decoding the row's sessions again, and a read that found an older
	// row stale takes built rather than fetching once more (readRouteRoster).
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
	// fetch is the listener read in flight, nil when none is.
	fetch *rosterFetch
	// waiting is how many reads wait on fetch: a read counts itself from the moment it holds the
	// fetch in flight, under mu, until it leaves its wait. Nothing in the process reads it; a test
	// waits on it for every read it started to have joined the fetch before it lets the listener
	// answer or ends a read's request.
	waiting atomic.Int32
}

// rosterFetch is one listener read that every read in this process arriving while it runs waits
// on. roster is set before done closes, except by an early fetch whose listener gave no answer,
// which stores nothing and leaves it zero (fetchRouteRoster).
type rosterFetch struct {
	done   chan struct{}
	roster routeRoster
	// ahead is the sent_at of the stored answer this fetch was started ahead of, by a read that
	// found that answer fresh but due to expire within the lead; zero for a fetch a read of a
	// stale or missing row started.
	ahead time.Time
}

// readRouteRoster answers who is running: the stored answer while it is fresh, else the answer of
// this process's one fetch in flight, starting it when none is. A listener that is unconfigured,
// does not answer, answers late, or is refilling its list leaves the roster unanswered with the
// reason that says which, and so does a read whose own request ends while it waits (its err then
// wraps envoy.ErrUnavailable and the request's context error both); the fetch runs on for the
// other reads, and stores its answer for every process. The fetch runs on the process's lifetime,
// so once a shutdown begins it ends or fails at once. What an unanswered roster means is the
// caller's: an issue read reads every route unknown, with the roster's reason, and still
// succeeds, while agentsRoster, the agents list of both versions, which has nothing to list
// without the listener, answers 503 with the roster's err, or, during a shutdown drain, asks the
// listener on its own request, storing the answer for GET /api/v2/agents' page
// (fetchAndStoreRouteRoster). The 503 of a read
// whose own client left while it waited is logged 499, since the client's leaving is no fault of
// the listener's (writeEnvoyError, accesslog.ClosedByClient). A read whose own read of the row
// fails answers that error: the failure is the database's, and a caller that filters by a judged
// state or lists the sessions answers it as one rather than as the listener's silence, while a
// caller that only shows a route may read it unknown (routeRosterOrUnknown).
//
// A read that found the row stale may reach the lock only after the fetch that was in flight
// while it read has stored its answer and gone. It then takes the answer this process built
// since its own read of the row (built.sent later than the sent_at that read saw) rather than
// starting a second fetch. The row's sent_at only grows, so that answer was stored after the read
// found the row stale - by this process's fetch, or by another process's later one, which counts
// as storeRouteRoster counts it - and it is the answer the read would have waited for had it
// reached the lock a moment sooner.
//
// A read that finds the stored answer fresh, but due to expire within the lead, starts the next
// fetch then (fetchRouteRosterAhead) and answers the stored answer at once, waiting for none of
// it, so the reads after the expiry find the next answer stored, or join its fetch, rather than
// each waiting out a whole fetch; the early fetch's answer still serves no read past its TTL,
// counted from its send (routeRosterTTL). An early fetch that meets a listener that fails, does
// not answer or is refilling stores nothing (fetchRouteRoster), so a listener's silence answers no
// read sooner than it would had no fetch started early, nor for longer once the listener has
// recovered. The reads that join an early fetch found the answer it ran ahead of expired, so one
// whose fetch stored nothing reads the row again, and fetches, as the first read after an expiry
// always does.
//
// The time a read takes - its read of the stored row and any wait on a fetch - goes on its
// request's access-log line as roster_wait_ms (accesslog.Timing), so an operator can tell a list
// that waited on the listener from one that waited on the database; a read with no listener
// configured reads no roster and adds nothing. The fetch itself runs on the server's lifetime, so
// its listener call and its write of the stored row add nothing to any request's line.
func (s *server) readRouteRoster(ctx context.Context) (routeRoster, error) {
	if s.deps.Envoy == nil {
		return routeRoster{reason: model.RouteReasonUnreachable}, nil
	}
	started := time.Now()
	defer func() { accesslog.TimingOf(ctx).AddRosterWait(time.Since(started)) }()
	if s.deps.ListenerRosterUncached {
		// An end-to-end test process: every read asks the listener itself, with no stored answer,
		// no shared fetch and nothing kept. Only its agents lists store what they got
		// (agentsRoster), since GET /api/v2/agents pages the stored rows.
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

// routeRosterOrUnknown is readRouteRoster for a read that only shows a route: a failed read of the
// stored answer is logged and every route reads unknown, since the issue itself was read. Its
// reason is the listener's own unreachable: an unanswered roster always names one (reach), and a
// stored answer this process cannot read is the listener's answer out of reach, whatever put it
// there.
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

// routeRosterQuery reads the stored answer and the database's now() in one statement, which
// answers one row whether route_roster holds one or not; $1 is the sent_at of the roster this
// process last built, and the sessions are left out when the row still carries it. The reason
// and its Retry-After are read only while they belong to the stored answer, which is what
// reason_sent_at records: the release before those columns updates the row without naming them,
// so its silence moves sent_at alone and reads unreachable, as that release answers it, rather
// than taking the reason of the answer before it.
const routeRosterQuery = `
	select now(), coalesce(r.answered, false), r.sent_at, r.expires_at,
	       coalesce(case when r.reason_sent_at = r.sent_at then r.reason end, ''),
	       coalesce(case when r.reason_sent_at = r.sent_at then r.retry_after end, ''),
	       case when r.sent_at is distinct from $1::timestamptz then r.sessions end
	from (values (true)) as one (present)
	left join route_roster r on true`

// storedRouteRoster reads the route_roster row on the pool, outside any transaction, and answers
// the roster it holds, how long it is still fresh by the database's clock (left, zero or less once
// it has expired), that clock's now(), and the row's sent_at, zero for no row. No row reads as not
// fresh, left zero.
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

// remember builds the roster a stored answer holds and keeps it as this process's built roster,
// answering the roster this process holds for that answer (keep).
// The stored sessions are envoy.Session rows; a field a row lacks reads as its zero value. A
// stored silence carries the reason the fetching process saw and the Retry-After that came with
// it, so a refill that process met reads as a refill here too; a row that carries no reason of
// its own - one the release before the reason was stored wrote - reads
// model.RouteReasonUnreachable, which is how that release answers it.
//
// A listed session that names no state is one the release before this change stored: that
// release asked the listener for the live list alone, having no include=unresponsive selector,
// so every session on its row is one it read live, and live is what that row means. Left at the
// zero state, every route built from such a row would read no_holder and every claim holder
// gone, for as long as that row serves every process - a rolling deploy reporting the whole
// fleet absent. It is the rule the listener client already applies to a listener that predates
// the field (envoy.Session's normalize), so a stateless answer means one thing wherever it is
// read. The field alone tells the two apart: a row this release stores names a state on every
// session it carries, and gone is never one of them, since a session the registry holds no
// record of is absent from the list rather than listed as gone.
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

// keep makes roster this process's built roster, unless the one it holds came from a later
// answer; roster's sent is the sent_at of the answer it was built from. It answers the roster
// this process serves for that answer: the one it holds when that came from the same answer, so
// that reads which each found the row changed and decoded it share one roster, and with it one
// agents listing, and roster otherwise.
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

// fetchRouteRoster runs one listener read, stores its answer for every process, and hands every
// read waiting on fetch the stored answer. An answer's TTL counts from sent, the database's clock
// before the call, so no read is served a list older than the TTL however long the listener took;
// a silence's counts from the moment it was known, so a read that timed out is still left alone.
// An early fetch whose listener gave no answer stores nothing and hands the reads waiting on it no
// roster: the answer it ran ahead of serves until its own expiry, and the first read after that
// fetches as a read of a stale row does. Stored, its silence could replace that answer once a
// slow call or a slow store had outlasted it, and answer every read of every process for the
// whole silence window though the listener had recovered. It keeps how long it ran, on the
// server's clock, as this process's last fetch (rosterCache.took), and, for such an early fetch,
// that it failed for the answer it ran ahead of (rosterCache.failedAhead).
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

// storeRouteRosterQuery stores one listener answer unless the stored one was sent later: a call
// that answers after a later call on another process never replaces that newer answer. A silence
// (answered false) replaces only a silence or an answer whose expires_at has come by the
// database's now(), so a failed call never cuts short an answer still inside its TTL: one an
// earlier call of another process stored while this call was out, or the one a read that asks the
// listener itself finds stored (fetchAndStoreRouteRoster). A silence's reason and the Retry-After
// that came with it are stored beside it, under the sent_at they belong to (routeRosterQuery). It
// returns a row only when it stored this one. Every parameter is cast, since $1 appears twice and
// $3 three times.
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

// storeRouteRoster stores own, the answer of a call sent at sent, and answers the roster every
// waiting read is served: own when it was stored, the stored one when it was not - an answer sent
// later, or one still inside its TTL that own, a silence, does not replace (storeRouteRosterQuery).
// A failed call is stored too, over a silence or an expired answer (answered false, for the
// silence, with the reason it failed for and the Retry-After a refilling listener sent), so every
// process reads unknown together, and reads one refill as a refill, rather than each waiting out
// the listener on its own; an early fetch's failed call never reaches it (fetchRouteRoster).
// Should the database refuse the write, the waiting reads in this process are served own, which
// no other process sees, and own's sent is still sent: GET /api/v1/agents lists it, and GET
// /api/v2/agents, whose page is the kept rows a store writes (agent_roster), refuses rather than
// page an older roster.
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

// listRouteRoster asks the listener who is running, within routeRosterTimeout on the server's
// clock, and answers its roster, unanswered with the listener client's error when it did not
// answer.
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

// buildRouteRoster indexes the listed sessions by id and by the roles they hold, and gives them an
// empty agents listing, which the roster's first GET /api/v1/agents builds.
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

// reach judges one route against the roster: null for no route, unknown with the roster's reason
// when the listener gave no list, live with the holder when a live session receives it,
// holder_unresponsive with that same holder when the session that receives it has missed its
// heartbeats, no_holder otherwise. A stored route that no longer parses reaches nobody.
//
// An unresponsive holder is named, not dropped: the message is stored for it and waits, so a
// reader that wants "nobody is working this" must ask for no_holder, which excludes it.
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

// claimLiveness is what an issue read says about the session holding its claim: the state this
// roster read for it, when it was last seen, and from when another agent may take the claim
// without a person's force. It answers the zero value - every field null - for an issue nobody
// holds and for one a person holds, which has no session state to read.
//
// What it says about taking the claim is the taking rule itself (judgeClaim in issue_claim.go),
// never a second copy of it: the refusal a take gets and the instant this read shows a person
// are one rule read twice, so a page cannot name an instant the write then disagrees with.
//
// This is the read side of the two sources that rule has, and the slacker of them: the roster is
// the server's copy of the listener's session list, up to routeRosterTTL (5 s) old, while a
// claim write re-reads the holder's own record from the listener (fetchHolderLiveness) and
// decides on that. The two can therefore disagree by that much; a read that cannot judge at all
// answers model.ClaimHolderUnknown and never fails, because an issue page must render while the
// listener is down, and only the write refuses.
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

// parseRouteStatusFilter reads the `route_status` list filter: empty for none, or one of live,
// holder_unresponsive, no_holder and unknown.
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
