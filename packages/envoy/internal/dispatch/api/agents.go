package api

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type agentResponse struct {
	envoy.Session
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}

// agentActivityQuery reads the kept counts of the sessions $1 names from agent_activity
// (migration 20261218171501), one probe of its primary key each: a session's open asks on open
// issues and on project documents, and the created_at of its newest event. A session that holds
// no row has neither, which the caller reads as zero asks and no activity. The triggers on events,
// asks and issues.closed_at keep each row equal to the two reads the agents list made before it
// (frozenAgentOpenAskCounts and frozenAgentLastActivity, list_pages_test.go, hold them as
// 5273c550 sent them), for every writer of either build, and the boot's fill counts what was
// stored before them, so the list answers the same counts without reading a session's asks or
// events. The count reads the ask row's state, not its node's: the one writer of an answer state
// writes the two in one transaction (asks.Settle), so they differ only inside a roll's window,
// between a process of the release before writing an answer state to the row alone and the
// decisions step's catch-up tick that states it on the node; R3 holds the reads that show an
// answer to the node, and a count shows none.
const agentActivityQuery = `
		select k.session_id, k.open_asks, k.last_activity
		from agent_activity k
		where k.session_id = any($1::text[])
	`

// agentActivity is a session's kept counts: its open asks, and the time of its newest event, nil
// for none.
type agentActivity struct {
	openAsks     int
	lastActivity *time.Time
}

// hostedSession is session as GET /api/v1/agents and GET /api/v2/agents list it: with the
// machine_id standing in for a host the listener did not name.
func hostedSession(session envoy.Session) envoy.Session {
	// A listener that predates the "host" field (packages/envoy/internal/session's
	// SessionEntry.Host) answers with none; fall back to the routing machine_id rather than
	// showing an empty machine on the Agents page during a partial rollout.
	session.Host = cmp.Or(session.Host, session.MachineID)
	return session
}

// agentAnswerRow is one row of GET /api/v2/agents' page: session as hostedSession lists it, and
// its kept counts. GET /api/v1/agents writes the same row's bytes from its listing
// (agentsListing).
func agentAnswerRow(session envoy.Session, kept agentActivity) agentResponse {
	return agentResponse{Session: hostedSession(session), OpenAsks: kept.openAsks, LastActivity: timestampPtr(kept.lastActivity)}
}

// listAgents is readable by any authenticated caller: a session picks a target by the
// capabilities it advertises. Sending to a session without an issue needs the person scope
// (its route's OAuthScopes), since it writes to someone else's conversation. The list is
// the stored copy of the listener's sessions every process shares (agentsRoster), every session
// of it newest heartbeat first, then by session id, each with its kept counts
// (agentActivityQuery). It lists the roster this process holds, stored or not, so a roster whose
// store the database refused is still listed, as before the kept rows.
//
// The copy carries the unresponsive sessions as well as the live ones, each row with its own
// `state`, so the Agents page shows a session that missed its heartbeats as stalled rather than
// dropping it: it is still working, still holds its claims, and is still a target a reader may
// pick (dispatch://INFRA-392).
//
// All of the answer but the counts depends on the roster alone, which every list reads unchanged
// for up to routeRosterTTL: the order of the rows and each row's JSON up to its counts. So the
// roster's first list builds that once (agentsListing) and every list of the roster shares it; a
// list reads only the counts, of every listed session in one primary-key statement, and writes
// the body from the two. At 22,890 sessions and 12.6 lists a second, a list that copied, sorted
// and encoded the whole roster on every request took half of Dispatch's CPU
// (dispatch://INFRA-7293).
func (s *server) listAgents(w http.ResponseWriter, r *http.Request) {
	roster, ok := s.agentsRoster(w, r, false)
	if !ok {
		return
	}
	if len(roster.sessions) == 0 {
		// Nothing to look up: the read would bind an empty id list and return no rows.
		WriteJSON(w, http.StatusOK, []agentResponse{})
		return
	}
	listing := roster.listing
	if listing == nil {
		// A roster buildRouteRoster did not build, a struct literal, holds no listing: this list
		// builds one for itself alone.
		listing = &agentsListing{}
	}
	if err := listing.built(roster.sessions); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	activity, err := s.readListedActivity(r.Context(), listing)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	listing.write(w, activity)
}

// agentsRoster is the roster both versions of the agents route list, or the refusal it writes
// and false: the stored copy of the listener's sessions every process shares (readRouteRoster,
// the route_roster row), at most routeRosterTTL (5 s) old, so one listener call serves agents
// lists and issue reads alike. A listener that did not answer answers 503 for as long as that copy
// is a silence, a request that ends while it waits on the shared fetch answers 503 saying so,
// logged 499 where its own client closed it (writeEnvoyError), and a failed read of the stored
// copy answers as the database's error. Once the process is shutting down, a list the drain still
// serves asks the listener on its own request instead, since the shared fetch runs on the
// process's lifetime and can no longer answer, and an end-to-end process in the uncached mode
// (Deps.ListenerRosterUncached) asks the listener on every list's own request. Such an answer is
// stored first (fetchAndStoreRouteRoster) where keep is true, which GET /api/v2/agents asks,
// since its page reads agent_roster, the stored roster's rows, and must page the roster the
// request accepted; GET /api/v1/agents lists the roster it holds in Go and stores nothing, as
// before the kept rows, so its read writes no row (visual_shot_reads_test.go).
func (s *server) agentsRoster(w http.ResponseWriter, r *http.Request, keep bool) (routeRoster, bool) {
	if !s.requireAuthenticated(w, r) {
		return routeRoster{}, false
	}
	return s.readAgentsRoster(w, r, keep)
}

// readAgentsRoster is agentsRoster for a handler that has checked its caller itself: the roster
// in the listener's order, which every read shares, so a caller copies it before it sorts it.
func (s *server) readAgentsRoster(w http.ResponseWriter, r *http.Request, keep bool) (routeRoster, bool) {
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return routeRoster{}, false
	}

	ownFetch := func() (routeRoster, error) {
		if keep {
			return s.fetchAndStoreRouteRoster(r.Context())
		}
		return s.listRouteRoster(r.Context()), nil
	}
	var roster routeRoster
	var err error
	if s.deps.ListenerRosterUncached {
		started := time.Now()
		roster, err = ownFetch()
		accesslog.TimingOf(r.Context()).AddRosterWait(time.Since(started))
	} else {
		roster, err = s.readRouteRoster(r.Context())
	}
	if err == nil && !roster.answered && s.lifetime.Err() != nil {
		// The process is shutting down: the shared fetch runs on its lifetime, so it has ended or
		// failed at once, and its silence says nothing about the listener. A request the drain
		// still serves asks the listener on its own context instead, as every agents list did
		// before the copy existed.
		roster, err = ownFetch()
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return routeRoster{}, false
	}
	if !roster.answered {
		// The roster's reason is the one every process reads, stored on the row beside the
		// answer, so a refill one process met answers ENVOY_REFILLING here too, with the
		// Retry-After the listener sent, never the unreachable listener dispatch://INFRA-261
		// forbids (readIssueListing, the issue list of both versions, refuses a judged filter the
		// same way).
		if roster.reason == model.RouteReasonRefilling {
			writeEnvoyRefilling(w, r, roster.retryAfter)
			return routeRoster{}, false
		}
		s.writeEnvoyError(w, r, roster.err)
		return routeRoster{}, false
	}
	return roster, true
}

// agentsListing is GET /api/v1/agents' answer for one roster but its kept counts: the order of
// its rows, the session ids agentActivityQuery reads, and each row's JSON up to its counts. All
// of it depends on the roster alone, so the roster holds it (routeRoster.listing) and every list
// of that roster shares it, built by the first list that reads it (built) rather than on every
// request (listAgents says why).
type agentsListing struct {
	once sync.Once
	// err is why the listing could not be built: a session encoding/json refused. Every list of
	// the roster answers it.
	err error
	// ids is each session id of the roster once, in the list's order: agentActivityQuery's
	// parameter, whose `= any` reads the same rows with an id listed once or twice.
	ids []string
	// slots maps each of ids to its index there, the slot of its kept counts in a list's read of
	// them (readListedActivity).
	slots map[string]int
	// rows is the list's rows in its order, each with its session's slot and the end of its
	// object in objects; a row's object starts where the row before it ends.
	rows []agentsListingRow
	// objects is each row's JSON object as WriteJSON encodes it in an agentResponse, without the
	// two counts that end it and its closing brace: the session's fields, with the host
	// hostedSession gives it.
	objects []byte
}

// agentsListingRow is one row of an agentsListing: the slot of its session's kept counts, and the
// end of its object in the listing's objects.
type agentsListingRow struct {
	slot int
	end  int
}

// built builds the listing of sessions, the roster's list, on its first call and answers the
// build's error; a call while the build runs waits for it, and every later call answers the same.
func (l *agentsListing) built(sessions []envoy.Session) error {
	l.once.Do(func() { l.err = l.build(sessions) })
	return l.err
}

// build orders sessions as the list answers them, newest heartbeat first, then by session id byte
// for byte, and encodes each row's object. It sorts the sessions' indices rather than the
// sessions, which every read of the roster shares; the index breaks a remaining tie, so a session
// listed twice with one heartbeat keeps the listener's order, as the stable sort of a copy of the
// sessions the list made before kept it.
//
// Each object is what json.Marshal answers for the session, with the host hostedSession gives
// it, but its closing brace: agentResponse embeds the session first, so its object is the
// session's fields, then open_asks and last_activity. One encoder writes every object into one
// buffer, json.Marshal's bytes and a newline each, and the newline and the brace are cut off.
func (l *agentsListing) build(sessions []envoy.Session) error {
	order := make([]int, len(sessions))
	for index := range order {
		order[index] = index
	}
	slices.SortFunc(order, func(left, right int) int {
		return cmp.Or(
			cmp.Compare(sessions[right].LastSeen, sessions[left].LastSeen),
			strings.Compare(sessions[left].SessionID, sessions[right].SessionID),
			cmp.Compare(left, right),
		)
	})

	l.ids = make([]string, 0, len(sessions))
	l.slots = make(map[string]int, len(sessions))
	l.rows = make([]agentsListingRow, len(order))
	var objects bytes.Buffer
	encoder := json.NewEncoder(&objects)
	var session envoy.Session
	for position, index := range order {
		session = hostedSession(sessions[index])
		if err := encoder.Encode(&session); err != nil {
			return fmt.Errorf("encode session %q of the agents list: %w", session.SessionID, err)
		}
		objects.Truncate(objects.Len() - len("}\n"))
		slot, listed := l.slots[session.SessionID]
		if !listed {
			slot = len(l.ids)
			l.slots[session.SessionID] = slot
			l.ids = append(l.ids, session.SessionID)
		}
		l.rows[position] = agentsListingRow{slot: slot, end: objects.Len()}
	}
	l.objects = objects.Bytes()
	return nil
}

// listedActivity is one listed session's kept counts as a list reads them: its open asks, and the
// time of its newest event where active is true. It holds the time rather than a pointer to one,
// so a list's counts are one allocation however many of its sessions hold a row.
type listedActivity struct {
	openAsks     int
	lastActivity time.Time
	active       bool
}

// readListedActivity reads agent_activity for every session of listing in one statement
// (agentActivityQuery), answering each session's counts at its slot; a session that holds no row
// keeps the zero counts, no asks and no activity. The session id is scanned as the driver's own
// bytes, valid until the next row, and looked up without a copy, so a row allocates nothing.
func (s *server) readListedActivity(ctx context.Context, listing *agentsListing) ([]listedActivity, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, agentActivityQuery, listing.ids)
	if err != nil {
		return nil, fmt.Errorf("query agent activity: %w", err)
	}
	defer rows.Close()

	activity := make([]listedActivity, len(listing.ids))
	var sessionID pgtype.DriverBytes
	var openAsks int
	var lastActivity pgtype.Timestamptz
	for rows.Next() {
		if err := rows.Scan(&sessionID, &openAsks, &lastActivity); err != nil {
			return nil, fmt.Errorf("scan agent activity: %w", err)
		}
		slot, listed := listing.slots[string(sessionID)]
		if !listed {
			continue
		}
		if lastActivity.Valid && lastActivity.InfinityModifier != pgtype.Finite {
			// The scan into a *time.Time this read made before refuses an infinite time, so the
			// list still refuses it rather than answer the zero time for it.
			return nil, fmt.Errorf("scan agent activity: the last_activity of session %q is %s", sessionID, lastActivity.InfinityModifier)
		}
		activity[slot] = listedActivity{openAsks: openAsks, lastActivity: lastActivity.Time, active: lastActivity.Valid}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent activity: %w", err)
	}
	return activity, nil
}

// agentsListWriters holds the buffered writers GET /api/v1/agents writes its body through, 64 KiB
// each: the list of 22,890 sessions is about 10 MB, which a request writes a buffer at a time
// rather than building whole.
var agentsListWriters = sync.Pool{New: func() any { return bufio.NewWriterSize(nil, 64<<10) }}

// write answers the list with each row's kept counts at its slot of activity: 200 and, byte for
// byte, the body WriteJSON writes for the list's []agentResponse. That is "[", the rows separated
// by ",", then "]" and the newline json.Encoder ends a value with; each row is its object, then
// `,"open_asks":` and the count, `,"last_activity":` and null or the time between quotes, and the
// brace that closes it. The time is timestampValue's text, RFC 3339 in UTC, which holds no
// character JSON escapes. A write that fails ends the rows there and is logged as WriteJSON logs
// it: the writer keeps its first error, so every later write would fail at once, and Flush answers
// that error.
func (l *agentsListing) write(w http.ResponseWriter, activity []listedActivity) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	out := agentsListWriters.Get().(*bufio.Writer)
	out.Reset(w)
	defer func() {
		out.Reset(nil)
		agentsListWriters.Put(out)
	}()
	// counts is the end of each row in turn, from `,"open_asks":` to the closing brace, in one
	// buffer the request keeps for every row.
	counts := make([]byte, 0, 96)
	_ = out.WriteByte('[')
	start := 0
	for index, row := range l.rows {
		if index > 0 {
			_ = out.WriteByte(',')
		}
		_, _ = out.Write(l.objects[start:row.end])
		start = row.end
		kept := activity[row.slot]
		counts = strconv.AppendInt(append(counts[:0], `,"open_asks":`...), int64(kept.openAsks), 10)
		counts = append(counts, `,"last_activity":`...)
		if kept.active {
			counts = append(kept.lastActivity.UTC().AppendFormat(append(counts, '"'), time.RFC3339Nano), '"')
		} else {
			counts = append(counts, "null"...)
		}
		counts = append(counts, '}')
		if _, err := out.Write(counts); err != nil {
			break
		}
	}
	_, _ = out.WriteString("]\n")
	if err := out.Flush(); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
}

// agentStateRow omits fields that change during otherwise unchanged work, so heartbeats do not
// invalidate a page's state read. LastSeen is null while live and preserves the listener's last
// registration time when unresponsive. open_asks and last_activity change with work; tmux_place
// rides every registration. Those fields belong only to the full agents list.
type agentStateRow struct {
	SessionID    string   `json:"session_id"`
	Title        string   `json:"title"`
	Dir          string   `json:"dir"`
	MachineID    string   `json:"machine_id"`
	Host         string   `json:"host"`
	MachineLabel string   `json:"machine_label,omitempty"`
	Roles        []string `json:"roles"`
	Capabilities []string `json:"capabilities"`
	State        string   `json:"state" enum:"live,unresponsive"`
	LastSeen     *int64   `json:"last_seen"`
}

type agentStatesQuery struct {
	pageQuery
	// ID is one session id a page draws, repeated.
	ID []string `query:"id"`
	// Role is one role token a page draws, repeated: the read lists the session that holds it.
	Role []string `query:"role"`
}

// A role has at most one holder, so the query's name bound also bounds the number of sessions.
// One page can therefore hold the entire answer. Missing ids have no row because they name
// sessions that are not running.
func (s *server) listAgentStates(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[agentStatesQuery](r)
	if err := checkAgentStatesQuery(query); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	roster, ok := s.readAgentsRoster(w, r, false)
	if !ok {
		return
	}
	sessions := roster.sessions
	ids := make(map[string]struct{}, len(query.ID))
	for _, id := range query.ID {
		ids[id] = struct{}{}
	}
	roles := make(map[string]struct{}, len(query.Role))
	for _, role := range query.Role {
		roles[role] = struct{}{}
	}
	holdsNamedRole := func(role string) bool {
		_, named := roles[role]
		return named
	}
	rows := []agentStateRow{}
	for _, session := range sessions {
		if _, named := ids[session.SessionID]; !named && !slices.ContainsFunc(session.Roles, holdsNamedRole) {
			continue
		}
		row := agentStateRow{
			SessionID: session.SessionID, Title: session.Title, Dir: session.Dir, MachineID: session.MachineID,
			Host: cmp.Or(session.Host, session.MachineID), MachineLabel: session.MachineLabel, Roles: session.Roles,
			Capabilities: session.Capabilities, State: session.State,
		}
		if session.State != envoy.StateLive {
			row.LastSeen = &session.LastSeen
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(left, right agentStateRow) int { return strings.Compare(left.SessionID, right.SessionID) })
	WriteJSON(w, http.StatusOK, pageOf(rows, query.pageQuery))
}

// Validate names before reading the roster. Duplicates count toward the bound because it limits
// the submitted query, not only the resulting session set.
func checkAgentStatesQuery(query agentStatesQuery) error {
	switch named := len(query.ID) + len(query.Role); {
	case named == 0:
		return errorf(apicode.InvalidQuery,
			"id or role is required: name each session a page draws in an id parameter of its own and each role in a "+
				"role parameter of its own, 1 to %d values in all", contracts.KnownSessionsMax)
	case named > contracts.KnownSessionsMax:
		return errorf(apicode.InvalidQuery,
			"id and role name at most %d values in all (%d named)", contracts.KnownSessionsMax, named)
	}
	for _, parameter := range []struct {
		key    string
		values []string
	}{{"id", query.ID}, {"role", query.Role}} {
		for _, value := range parameter.values {
			switch {
			case value == "":
				return errorf(apicode.InvalidQuery, "%s holds an empty value", parameter.key)
			case len(value) > knownSessionIDMax:
				return errorf(apicode.InvalidQuery,
					"%s names a value of %d bytes, and no reference in text names one longer than %d",
					parameter.key, len(value), knownSessionIDMax)
			}
		}
	}
	return nil
}
