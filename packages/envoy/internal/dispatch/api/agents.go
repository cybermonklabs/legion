package api

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
)

type agentResponse struct {
	envoy.Session
	OpenAsks     int     `json:"open_asks"`
	LastActivity *string `json:"last_activity"`
}

func (s *server) agentOpenAskCounts(ctx context.Context, sessionIDs []string) (map[string]int, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select a.author->>'id', count(*)::int
		from asks a
		left join issues i on i.key = a.issue_key
		where a.state = 'open'
			and a.author->>'kind' = 'session'
			and a.author->>'id' = any($1::text[])
			and (a.issue_key is null or i.key is not null and i.closed_at is null)
		group by a.author->>'id'
	`, sessionIDs)
	if err != nil {
		return nil, fmt.Errorf("query agent open asks: %w", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var sessionID string
		var count int
		if err := rows.Scan(&sessionID, &count); err != nil {
			return nil, fmt.Errorf("scan agent open asks: %w", err)
		}
		counts[sessionID] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate agent open asks: %w", err)
	}
	return counts, nil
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
	seen, err := s.seenListedSessions(r.Context(), listing)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	activity, err := s.readListedActivity(r.Context(), listing, seen)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	listing.write(w, activity, seen)
}

func (s *server) agentsRoster(w http.ResponseWriter, r *http.Request, keep bool) (routeRoster, bool) {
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
	switch {
	case s.deps.ListenerRosterUncached:
		started := time.Now()
		roster, err = ownFetch()
		accesslog.TimingOf(r.Context()).AddRosterWait(time.Since(started))
	case keep:
		roster, err = s.readRouteRosterState(r.Context())
	default:
		roster, err = s.readRouteRoster(r.Context())
	}
	if err == nil && !roster.answered && s.lifetime.Err() != nil {
		roster, err = ownFetch()
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return routeRoster{}, false
	}
	if !roster.answered {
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

func (s *server) seenListedSessions(ctx context.Context, listing *agentsListing) ([]bool, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	visibility, err := s.agentRosterVisibility(ctx, listing.ids, false)
	if err != nil {
		return nil, err
	}
	seen := make([]bool, len(listing.ids))
	for slot, id := range listing.ids {
		seen[slot] = visibility.seen[id]
	}
	return seen, nil
}

func (s *server) readListedActivity(ctx context.Context, listing *agentsListing, seen []bool) ([]listedActivity, error) {
	ids := listing.ids
	if seen != nil {
		ids = make([]string, 0, len(listing.ids))
		for slot, id := range listing.ids {
			if seen[slot] {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return nil, nil
		}
	}
	rows, err := s.deps.Store.Pool.Query(ctx, agentActivityQuery, ids)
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
	if seen == nil {
		return activity, nil
	}
	openAsksSeen, err := s.agentOpenAskCounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		activity[listing.slots[id]].openAsks = openAsksSeen[id]
	}
	return activity, nil
}

var agentsListWriters = sync.Pool{New: func() any { return bufio.NewWriterSize(nil, 64<<10) }}

func (l *agentsListing) write(w http.ResponseWriter, activity []listedActivity, seen []bool) {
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
	wrote := false
	for _, row := range l.rows {
		object := l.objects[start:row.end]
		start = row.end
		if seen != nil && !seen[row.slot] {
			continue
		}
		if wrote {
			_ = out.WriteByte(',')
		}
		wrote = true
		_, _ = out.Write(object)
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

const agentRosterScope = "Project-based visibility fails closed while private projects exist and the session-project " +
	"backfill is unfinished. A signed-in person can still see their own session when a fresh, trusted pod binding " +
	"matches it and there is no project evidence for the session. A stored session owner takes precedence over " +
	"the owner attested by the pod."

type rosterVisibility struct {
	seen       map[string]bool
	bindings   map[string]podview.Binding
	bindingErr error
}

func (s *server) agentRosterVisibility(ctx context.Context, ids []string, withPods bool) (rosterVisibility, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return rosterVisibility{}, err
	}
	seen, err := s.projectVisibleSessions(ctx, ids, viewer)
	if err != nil {
		return rosterVisibility{}, err
	}
	result := rosterVisibility{seen: seen}
	canOwn := viewer.Person != "" && viewer.Session == "" && !access.SeesEveryRow(viewer) && len(seen) < len(ids)
	if s.deps.PodView == nil || !canOwn && (!withPods || len(seen) == 0) {
		return result, nil
	}
	result.bindings, result.bindingErr = s.deps.PodView.Bindings(ctx)
	if result.bindingErr != nil {
		if !errors.Is(result.bindingErr, podview.ErrNoLocations) {
			s.log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings", "error", result.bindingErr)
		}
		return result, nil
	}
	if canOwn {
		if err := s.addOwnedPodSessions(ctx, viewer, ids, result); err != nil {
			return rosterVisibility{}, err
		}
	}
	return result, nil
}

func (s *server) projectVisibleSessions(ctx context.Context, ids []string, viewer model.Viewer) (map[string]bool, error) {
	seen := make(map[string]bool, len(ids))
	if access.SeesEveryRow(viewer) || len(ids) == 0 {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, access.RosterSessionsSQL, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("query the sessions the caller sees: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a session the caller sees: %w", err)
		}
		seen[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate the sessions the caller sees: %w", err)
	}
	return seen, nil
}

var ownedPodSessionsStatement = ownedPodSessionsSelect("$1", "$2", "$3")

func ownedPodSessionsSelect(ids, owners, person string) string {
	return `select listed.id
	from unnest(` + ids + `::text[], ` + owners + `::text[]) as listed (id, pod_owner)
	where not exists (select from session_projects where session_id = listed.id)
		and not exists (select from session_reached_projects where session_id = listed.id)
		and coalesce(((select projects || '{}'::jsonb from route_roster_session_projects where id = true)->listed.id), '[]'::jsonb) = '[]'::jsonb
		and coalesce((select bool_and(login = ` + person + `) from session_owners where session_id = listed.id), listed.pod_owner = ` + person + `)`
}

func (s *server) addOwnedPodSessions(ctx context.Context, viewer model.Viewer, ids []string, visibility rosterVisibility) error {
	var candidates, owners []string
	for _, id := range ids {
		if binding, ok := visibility.bindings[id]; ok && !visibility.seen[id] {
			candidates = append(candidates, id)
			owners = append(owners, binding.Owner)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, ownedPodSessionsStatement, candidates, owners, viewer.Person)
	if err != nil {
		return fmt.Errorf("query the caller's unprojected pod sessions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return fmt.Errorf("scan a caller's unprojected pod session: %w", err)
		}
		visibility.seen[id] = true
	}
	return rows.Err()
}

type agentsSeen struct {
	viewer    []byte
	podIDs    []string
	podOwners []string
	person    string
}

func agentsSeenIDs(first int) string {
	viewer := fmt.Sprintf("$%d", first)
	return `select visible.id from (` +
		access.RosterSessions(access.RosterSessionCandidates(viewer), viewer) +
		`) visible union ` +
		ownedPodSessionsSelect(fmt.Sprintf("$%d", first+1), fmt.Sprintf("$%d", first+2), fmt.Sprintf("$%d", first+3))
}

func (s *server) agentsPageSeen(ctx context.Context) (*agentsSeen, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) {
		return nil, nil
	}
	seen := &agentsSeen{viewer: access.VisibilityArgument(viewer), podIDs: []string{}, podOwners: []string{}}
	if viewer.Person == "" || viewer.Session != "" || s.deps.PodView == nil {
		return seen, nil
	}
	bindings, err := s.deps.PodView.Bindings(ctx)
	if err != nil {
		if !errors.Is(err, podview.ErrNoLocations) {
			s.log().WarnContext(ctx, "dispatch: cannot read the recorded pod bindings", "error", err)
		}
		return seen, nil
	}
	seen.person = viewer.Person
	for id, binding := range bindings {
		seen.podIDs = append(seen.podIDs, id)
		seen.podOwners = append(seen.podOwners, binding.Owner)
	}
	return seen, nil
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
	query := v2Query[agentStatesQuery](r)
	if err := checkAgentStatesQuery(query); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	roster, ok := s.agentsRoster(w, r, false)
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
	var matched []envoy.Session
	for _, session := range sessions {
		if _, named := ids[session.SessionID]; !named && !slices.ContainsFunc(session.Roles, holdsNamedRole) {
			continue
		}
		matched = append(matched, session)
	}
	matchedIDs := make([]string, len(matched))
	for index, session := range matched {
		matchedIDs[index] = session.SessionID
	}
	visibility, err := s.agentRosterVisibility(r.Context(), matchedIDs, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for _, session := range matched {
		if !visibility.seen[session.SessionID] {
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
