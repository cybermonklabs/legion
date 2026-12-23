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

const agentActivityQuery = `
		select k.session_id, k.open_asks, k.last_activity
		from agent_activity k
		where k.session_id = any($1::text[])
	`

type agentActivity struct {
	openAsks     int
	lastActivity *time.Time
}

func hostedSession(session envoy.Session) envoy.Session {
	session.Host = cmp.Or(session.Host, session.MachineID)
	return session
}

func agentAnswerRow(session envoy.Session, kept agentActivity) agentResponse {
	return agentResponse{Session: hostedSession(session), OpenAsks: kept.openAsks, LastActivity: timestampPtr(kept.lastActivity)}
}

func (s *server) listAgents(w http.ResponseWriter, r *http.Request) {
	roster, ok := s.agentsRoster(w, r, false)
	if !ok {
		return
	}
	if len(roster.sessions) == 0 {
		WriteJSON(w, http.StatusOK, []agentResponse{})
		return
	}
	listing := roster.listing
	if listing == nil {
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

func (s *server) agentsRoster(w http.ResponseWriter, r *http.Request, keep bool) (routeRoster, bool) {
	if !s.requireAuthenticated(w, r) {
		return routeRoster{}, false
	}
	return s.readAgentsRoster(w, r, keep)
}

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

type agentsListing struct {
	once    sync.Once
	err     error
	ids     []string
	slots   map[string]int
	rows    []agentsListingRow
	objects []byte
}

type agentsListingRow struct {
	slot int
	end  int
}

func (l *agentsListing) built(sessions []envoy.Session) error {
	l.once.Do(func() { l.err = l.build(sessions) })
	return l.err
}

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

type listedActivity struct {
	openAsks     int
	lastActivity time.Time
	active       bool
}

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
			return nil, fmt.Errorf("scan agent activity: the last_activity of session %q is %s", sessionID, lastActivity.InfinityModifier)
		}
		activity[slot] = listedActivity{openAsks: openAsks, lastActivity: lastActivity.Time, active: lastActivity.Valid}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent activity: %w", err)
	}
	return activity, nil
}

var agentsListWriters = sync.Pool{New: func() any { return bufio.NewWriterSize(nil, 64<<10) }}

func (l *agentsListing) write(w http.ResponseWriter, activity []listedActivity) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	out := agentsListWriters.Get().(*bufio.Writer)
	out.Reset(w)
	defer func() {
		out.Reset(nil)
		agentsListWriters.Put(out)
	}()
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
	ID   []string `query:"id"`
	Role []string `query:"role"`
}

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
