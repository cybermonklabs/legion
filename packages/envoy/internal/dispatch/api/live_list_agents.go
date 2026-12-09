package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

// The agents list view: the rows of the states read (agentStateRow), in two scopes. A scoped view
// names the query GET /api/v1/agents/states reads, the sessions and the roles a page draws
// (`{"kind": "agents", "query": "id=…&role=…"}`), and holds the rows that read answers for it:
// each session it names by id and each holder of a role it names, once. A view of every session
// names `"all": true` and holds every row, at most listAgentsBound of them. Either may name
// `"seen": true`, which adds the maps a full row of GET /api/v1/agents adds to a state row, for
// the sessions of its rows alone (agentsLiveBody). The kind needs no person scope: the agents
// reads serve any authenticated caller.
//
// Its rows come from the process's roster refresher (live_list_roster.go), which reads the stored
// listener answer each time that answer is routeRosterTTL old and builds the state rows from each
// answer once (rosterAnswer). Each refresh marks the views a change can move (rosterMoved): a view
// of every session for any join, leave or record move; a scoped view for one of a session it names
// or of a holder, before or after, of a role it names; a seen view for a heartbeat of a session
// of its rows; and every view when what the listener said moved. A marked view reads the
// refresher's latest answer, and the hub's diff sends what differs from what each page holds, so
// a heartbeat moves no row and sends a seen view its one last_seen entry.
//
// A view keeps only the rows that pass access.SessionClause for its reader, judged in one
// statement over a list of session ids, and only for a session new to the view, a session whose
// listener record moved, a session an event marked, and every session once the reader's access
// changed or the mark feed was taken again (listKind.missed): a refresh that moved only heartbeats
// judges nothing. A viewer the clause passes every session for, the server's own or an open one
// while no project is private, runs no statement: the clause's own SQL answers it so. Complete
// says whether the clause withheld a session of the view's scope that the answer lists.
//
// A seen view's open_asks and last_activity are read again (agentOpenAskCounts, agentLastActivity)
// only for the sessions of its rows an event marked (agentsViews.takesMark): an event whose actor
// is a session marks that session's last_activity; an ask event marks its author's open_asks; and
// an issue's close or reopen marks the open_asks of each session with an open ask on it, which one
// statement finds at the read (agentsAskAuthorsQuery). Every other value is the one the view last
// read, which a session new to its rows reads first.
//
// What each view keeps of its reads and its marks (agentsViewState) is held by the refresher
// (rosterRefresher.agents), by view, from the view's first read or mark to its last subscription's
// end, so the marks a view takes before its first read has ended are kept too.

// listAgentsBound is how many rows an agents view of every session holds: about three times the
// 1,580 sessions a deployment runs, and past it the first rows by session id and the total.
const listAgentsBound = 5000

// What an agents view's listener field says the listener's last answer was (agentsListenerOf).
const (
	agentsListenerAnswered    = "answered"
	agentsListenerRefilling   = "refilling"
	agentsListenerUnreachable = "unreachable"
)

// agentStatesPattern is the states read's row (route_api_v2_agents_states+get.go), whose query a
// scoped agents view names and is parsed by.
const agentStatesPattern = "/agents/states"

// agentsKind is the agents list view kind. Its source is s's roster refresher, which keeps what
// each view keeps of its reads (s.rosterRefresher.agents) and which register makes first.
func (s *server) agentsKind() listKind {
	views := &s.rosterRefresher.agents
	states := sync.OnceValue(s.agentStatesDecoder)
	return listKind{
		classes: listLiveKinds[agentsLiveView],
		members: []string{"query", "all", "seen"},
		parse: func(_ model.Actor, view LiveView) (string, *LiveError) {
			return parseAgentsView(states(), view)
		},
		read:      s.readAgentsView,
		start:     s.rosterRefresher.startAgents,
		marks:     views.takesMark,
		reresolve: accessChanged,
		missed:    views.missed,
	}
}

// agentStatesDecoder is the decoder of the states read's query, as its /api/v2 mount reads it.
func (s *server) agentStatesDecoder() *v2Decoder {
	for _, row := range s.routeRows() {
		if row.Method != http.MethodGet || row.Pattern != agentStatesPattern {
			continue
		}
		for _, route := range mountRow(row) {
			if route.Version == apiV2 {
				return mustV2Decoder(route)
			}
		}
	}
	panic("api: no route row declares GET " + agentStatesPattern + ", whose query a scoped agents view names")
}

// parseAgentsView reads an agents view's scope into the key its views are held under
// (agentsScopeOf reads it back), or refuses it: all and seen are decoded as booleans, accepting
// null as false, and any other value is refused INVALID_FRAME naming the member. A view that
// names both query and all, whatever either holds (LiveView.names), or holds neither a query nor
// all true, is refused INVALID_FRAME, and a query the states read refuses is refused as that
// read refuses it (readAgentStatesQuery).
// The key holds a scoped view's ids and roles sorted and each once, so two pages that draw one set
// in another order share a view.
func parseAgentsView(states *v2Decoder, view LiveView) (string, *LiveError) {
	var all, seen bool
	if len(view.All) > 0 {
		if err := json.Unmarshal(view.All, &all); err != nil {
			return "", invalidLiveView("INVALID_FRAME", "an agents view's all must be a boolean or null: "+err.Error())
		}
	}
	if len(view.Seen) > 0 {
		if err := json.Unmarshal(view.Seen, &seen); err != nil {
			return "", invalidLiveView("INVALID_FRAME", "an agents view's seen must be a boolean or null: "+err.Error())
		}
	}
	switch {
	case view.names("query") && view.names("all"):
		return "", invalidLiveView("INVALID_FRAME",
			"an agents view names query, the sessions and roles a page draws, or all, every session, and not both")
	case !all && view.Query == nil:
		return "", invalidLiveView("INVALID_FRAME",
			"an agents view names query, the query of GET /api/v1/agents/states for the sessions and roles a page draws, or all: true for every session")
	}
	scope := url.Values{}
	if all {
		scope.Set("all", "true")
	} else {
		query, refusal := readAgentStatesQuery(states, *view.Query)
		if refusal != nil {
			return "", refusal
		}
		scope["id"] = slices.Compact(slices.Sorted(slices.Values(query.ID)))
		scope["role"] = slices.Compact(slices.Sorted(slices.Values(query.Role)))
		scope.Set("limit", strconv.Itoa(query.Limit))
		scope.Set("offset", strconv.Itoa(query.Offset))
	}
	if seen {
		scope.Set("seen", "true")
	}
	return scope.Encode(), nil
}

// readAgentStatesQuery parses raw as the states read parses its query, with that route's own
// decoder and rule (checkAgentStatesQuery), and refuses what it refuses with the same code and
// message: an undeclared key QUERY_KEY_UNKNOWN, and every other refusal INVALID_QUERY,
// INVALID_LIMIT or INVALID_OFFSET, naming the parameter.
func readAgentStatesQuery(states *v2Decoder, raw string) (agentStatesQuery, *LiveError) {
	request := &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/api/v2" + agentStatesPattern, RawQuery: raw}, Header: http.Header{}}
	decoded, err := states.readQuery(request)
	var query agentStatesQuery
	if err == nil {
		query = v2Query[agentStatesQuery](decoded)
		err = checkAgentStatesQuery(query)
	}
	if err == nil {
		return query, nil
	}
	var unknown *queryKeyUnknownError
	var answered *apiError
	switch {
	case errors.As(err, &unknown):
		return agentStatesQuery{}, invalidLiveView(apicode.QueryKeyUnknown.V1Name(), unknown.Error())
	case errors.As(err, &answered):
		return agentStatesQuery{}, invalidLiveView(answered.code.V1Name(), answered.message)
	}
	return agentStatesQuery{}, invalidLiveView(apicode.InvalidQuery.V1Name(), err.Error())
}

// agentsScope is an agents view's scope as its key holds it (parseAgentsView): every session, or
// the sessions ids names and the holders of the roles roles names with the page of them page
// names; and whether it names seen.
type agentsScope struct {
	all, seen  bool
	ids, roles map[string]struct{}
	page       pageQuery
}

// agentsScopeOf reads a view's key back into its scope. The key is one parseAgentsView wrote, so
// it always parses.
func agentsScopeOf(key string) agentsScope {
	values, _ := url.ParseQuery(key)
	scope := agentsScope{all: values.Has("all"), seen: values.Has("seen"), ids: map[string]struct{}{}, roles: map[string]struct{}{}}
	for _, id := range values["id"] {
		scope.ids[id] = struct{}{}
	}
	for _, role := range values["role"] {
		scope.roles[role] = struct{}{}
	}
	scope.page.Limit, _ = strconv.Atoi(values.Get("limit"))
	scope.page.Offset, _ = strconv.Atoi(values.Get("offset"))
	return scope
}

// rosterAnswer is one listener answer as the agents views read it, built once from each answer the
// refresher reads (next): every session's state row (agentStateRowOf) and its listener record, by
// session id; where each sits (index); the rows holding each role (holders); and, for each session,
// the answer's gen in which its record last moved (moved): the answer it joined in, or the latest
// in which a field of it moved but its last_seen (sameRecord). Listener is what the listener said;
// an answer it gave no list keeps the rows of the answer before. Everything in it is read-only once
// built, since every view of the process reads it.
type rosterAnswer struct {
	roster   routeRoster
	gen      uint64
	listener string
	rows     []agentStateRow
	sessions []envoy.Session
	index    map[string]int
	holders  map[string][]int
	moved    map[string]uint64
}

// next is the answer of roster, a read that followed previous (nil for none): previous itself
// where roster is the very answer it was built from (sameRoster), so a refresh that found the
// stored answer unchanged builds nothing.
func (previous *rosterAnswer) next(roster routeRoster) *rosterAnswer {
	if previous != nil && sameRoster(previous.roster, roster) {
		return previous
	}
	gen := uint64(1)
	if previous != nil {
		gen = previous.gen + 1
	}
	listener := agentsListenerOf(roster)
	if !roster.answered {
		if previous == nil {
			return &rosterAnswer{
				roster: roster, gen: gen, listener: listener,
				index: map[string]int{}, holders: map[string][]int{}, moved: map[string]uint64{},
			}
		}
		kept := *previous
		kept.roster, kept.gen, kept.listener = roster, gen, listener
		return &kept
	}
	// The roster's sessions are every read's (routeRoster), so the sort orders a copy: by session
	// id, as the states read orders its rows, and the latest registration first among sessions
	// the listener named twice, which the answer keeps alone.
	sessions := slices.Clone(roster.sessions)
	slices.SortStableFunc(sessions, func(a, b envoy.Session) int {
		return cmp.Or(strings.Compare(a.SessionID, b.SessionID), cmp.Compare(b.LastSeen, a.LastSeen))
	})
	sessions = slices.CompactFunc(sessions, func(a, b envoy.Session) bool { return a.SessionID == b.SessionID })
	answer := &rosterAnswer{
		roster: roster, gen: gen, listener: listener,
		rows: make([]agentStateRow, len(sessions)), sessions: sessions,
		index: make(map[string]int, len(sessions)), holders: map[string][]int{}, moved: make(map[string]uint64, len(sessions)),
	}
	for index, session := range sessions {
		answer.rows[index] = agentStateRowOf(session)
		answer.index[session.SessionID] = index
		for _, role := range session.Roles {
			answer.holders[role] = append(answer.holders[role], index)
		}
		answer.moved[session.SessionID] = gen
		if previous == nil {
			continue
		}
		if at, held := previous.index[session.SessionID]; held && sameRecord(previous.sessions[at], session) {
			answer.moved[session.SessionID] = previous.moved[session.SessionID]
		}
	}
	return answer
}

// sameRoster reports whether a and b are one built answer: the same word of the listener and the
// same session list, which every read served from one stored answer shares (routeRoster).
func sameRoster(a, b routeRoster) bool {
	if a.answered != b.answered || a.reason != b.reason || len(a.sessions) != len(b.sessions) {
		return false
	}
	return len(a.sessions) == 0 || &a.sessions[0] == &b.sessions[0]
}

// sameRecord reports whether two registrations of one session say the same but for their
// last_seen, which every heartbeat moves: a record that moved is one SessionClause is judged again
// for, and its row or its tmux place may have moved with it.
func sameRecord(a, b envoy.Session) bool {
	samePlace := (a.TmuxPlace == nil) == (b.TmuxPlace == nil) && (a.TmuxPlace == nil || *a.TmuxPlace == *b.TmuxPlace)
	return samePlace && a.SessionID == b.SessionID && a.Title == b.Title && a.Dir == b.Dir && a.MachineID == b.MachineID &&
		a.Host == b.Host && a.State == b.State && slices.Equal(a.Roles, b.Roles) && slices.Equal(a.Capabilities, b.Capabilities)
}

// agentsListenerOf is what an agents view says of roster: answered, or the reason it gave no list.
func agentsListenerOf(roster routeRoster) string {
	switch {
	case roster.answered:
		return agentsListenerAnswered
	case roster.reason == model.RouteReasonRefilling:
		return agentsListenerRefilling
	}
	return agentsListenerUnreachable
}

// scoped is the index of each row of the answer that scope holds, in the answer's order: every
// row for a view of every session; else each row whose session scope names by id or that holds a
// role scope names, once.
func (answer *rosterAnswer) scoped(scope agentsScope) []int {
	if scope.all {
		indexes := make([]int, len(answer.rows))
		for index := range indexes {
			indexes[index] = index
		}
		return indexes
	}
	picked := map[int]struct{}{}
	for id := range scope.ids {
		if index, held := answer.index[id]; held {
			picked[index] = struct{}{}
		}
	}
	for role := range scope.roles {
		for _, index := range answer.holders[role] {
			picked[index] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(picked))
}

// rosterMoves is what moved from one answer to the next (movesBetween): whether the listener's
// word moved; each session that joined, left or whose record moved, and each role such a session
// holds or held; and each session whose last_seen alone moved, a heartbeat.
type rosterMoves struct {
	listener               bool
	sessions, roles, beats map[string]struct{}
}

// movesBetween is what moved from previous to next, two answers of one refresher.
func movesBetween(previous, next *rosterAnswer) rosterMoves {
	moves := rosterMoves{
		listener: previous.listener != next.listener,
		sessions: map[string]struct{}{}, roles: map[string]struct{}{}, beats: map[string]struct{}{},
	}
	moved := func(session envoy.Session) {
		moves.sessions[session.SessionID] = struct{}{}
		for _, role := range session.Roles {
			moves.roles[role] = struct{}{}
		}
	}
	for _, session := range next.sessions {
		at, held := previous.index[session.SessionID]
		switch {
		case next.moved[session.SessionID] == next.gen:
			moved(session)
			if held {
				moved(previous.sessions[at])
			}
		case held && previous.sessions[at].LastSeen != session.LastSeen:
			moves.beats[session.SessionID] = struct{}{}
		}
	}
	for id, at := range previous.index {
		if _, held := next.index[id]; !held {
			moved(previous.sessions[at])
		}
	}
	return moves
}

// agentsViews is what every agents view of a process keeps of its reads and its marks, by view,
// which the refresher holds (rosterRefresher.agents): made at the view's first read or mark and
// dropped once its last subscription ended (forget). observe, when set, is told of each read;
// tests set it before any view starts.
type agentsViews struct {
	mu      sync.Mutex
	states  map[*listView]*agentsViewState
	observe func(agentsReadNote)
}

// agentsReadNote is one read of an agents view, for a test's observe: the sessions whose clause it
// judged and whether a statement judged them, and the sessions whose last_activity and open_asks
// it read.
type agentsReadNote struct {
	view           listViewKey
	judged         []string
	clause         bool
	activity, asks []string
}

// agentsViewState is what one agents view keeps: its scope; whether its viewer passes every
// session without a statement (everyone); and, under mu, what its last read judged and read
// (judged, by each session of its scope; values and rows, by each session of its rows) and the
// marks since that read began (pending), which its next read takes. read is set once a read has
// ended. Its maps are replaced by each read, never changed in place, so a read reads them without
// mu once it has taken them.
type agentsViewState struct {
	scope    agentsScope
	everyone bool

	mu      sync.Mutex
	read    bool
	judged  map[string]agentsJudgement
	values  map[string]agentsSeenValues
	rows    map[string]struct{}
	pending agentsPending
}

// agentsJudgement is one session's clause verdict for a view, and the gen of the record it was
// judged on (rosterAnswer.moved).
type agentsJudgement struct {
	moved  uint64
	passed bool
}

// agentsSeenValues is what a seen view last read of one session of its rows: the moment of its
// newest event (empty for none) and its count of open asks.
type agentsSeenValues struct {
	activity string
	openAsks int
}

// agentsPending is what an agents view's marks asked of its next read: rejudge every session's
// clause (an access change, a feed taken again), read every seen value again (a feed taken again),
// and, by what each mark named, the sessions an event's actor is, the asks an ask event names,
// and the issues a close or a reopen names.
type agentsPending struct {
	rejudge, reread        bool
	sessions, asks, issues map[string]struct{}
}

// add adds key to the set at set, making it.
func (pending *agentsPending) add(set *map[string]struct{}, key string) {
	if *set == nil {
		*set = map[string]struct{}{}
	}
	(*set)[key] = struct{}{}
}

// merge adds what other asks to pending: what a failed read took is asked of the next.
func (pending *agentsPending) merge(other agentsPending) {
	pending.rejudge = pending.rejudge || other.rejudge
	pending.reread = pending.reread || other.reread
	for _, from := range []struct {
		into *map[string]struct{}
		keys map[string]struct{}
	}{{&pending.sessions, other.sessions}, {&pending.asks, other.asks}, {&pending.issues, other.issues}} {
		for key := range from.keys {
			pending.add(from.into, key)
		}
	}
}

// of is what view keeps, made at its first call. A view whose last subscription has ended is
// answered a state kept nowhere, so a read that ends after the view's source stopped keeps nothing.
func (views *agentsViews) of(view *listView) *agentsViewState {
	views.mu.Lock()
	defer views.mu.Unlock()
	if state := views.states[view]; state != nil {
		return state
	}
	state := &agentsViewState{scope: agentsScopeOf(view.scope), everyone: view.viewer.SeesEveryProject()}
	if view.ctx.Err() == nil {
		views.states[view] = state
	}
	return state
}

// forget drops what view keeps, once its last subscription has ended.
func (views *agentsViews) forget(view *listView) {
	views.mu.Lock()
	defer views.mu.Unlock()
	delete(views.states, view)
}

// holds reports whether the session id can be a session of the view's scope, with mu held: any
// before its first read has ended, else one its last read judged or one it names by id.
func (state *agentsViewState) holds(id string) bool {
	if !state.read {
		return true
	}
	if _, judged := state.judged[id]; judged {
		return true
	}
	_, named := state.scope.ids[id]
	return named
}

// takesMark is the agents kind's marks, under the hub's lock: whether mark can move view for its
// reader, keeping what the mark asks of its next read. An access change (accessChanged) judges
// every session again. An event whose actor is a session of the view's scope judges that session
// again and, for a seen view, reads its last_activity again; a view of a viewer every session
// passes takes it only where it names seen. A seen view takes every ask event, whose author's
// open_asks it reads again, and every close or reopen of an issue, whose open asks' authors it
// reads again, since neither author is in the mark.
func (views *agentsViews) takesMark(view *listView, mark listMark) bool {
	state := views.of(view)
	state.mu.Lock()
	defer state.mu.Unlock()
	if accessChanged(mark) {
		state.pending.rejudge = true
		return true
	}
	took := false
	if mark.ActorKind == "session" && mark.ActorID != "" && state.holds(mark.ActorID) && (state.scope.seen || !state.everyone) {
		state.pending.add(&state.pending.sessions, mark.ActorID)
		took = true
	}
	if !state.scope.seen {
		return took
	}
	if strings.HasPrefix(mark.Type, "ask.") && mark.Ask != "" {
		state.pending.add(&state.pending.asks, mark.Ask)
		took = true
	}
	if mark.Issue != "" && (mark.Type == "issue.closed" || (mark.Type == "issue.updated" && changedHolds(mark.Changed, "closed_at"))) {
		state.pending.add(&state.pending.issues, mark.Issue)
		took = true
	}
	return took
}

// missed is the agents kind's missed, under the hub's lock: the mark feed was taken again, so the
// view's next read judges every session and reads every seen value again.
func (views *agentsViews) missed(view *listView) {
	state := views.of(view)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.pending.rejudge, state.pending.reread = true, true
}

// rosterMoved reports, under the hub's lock, whether moves, a refresh's, can move view: any move
// before its first read has ended, and a move of what the listener said, marks every view; a join,
// a leave or a record's move marks a view of every session, and a scoped view that names the
// session or a role it holds or held; and a heartbeat marks a seen view whose rows hold its
// session.
func (views *agentsViews) rosterMoved(view *listView, moves rosterMoves) bool {
	state := views.of(view)
	state.mu.Lock()
	defer state.mu.Unlock()
	if moves.listener || !state.read {
		return true
	}
	if state.scope.all && len(moves.sessions) > 0 {
		return true
	}
	if !state.scope.all && (anyHeld(moves.sessions, state.scope.ids) || anyHeld(moves.roles, state.scope.roles)) {
		return true
	}
	return state.scope.seen && anyHeld(moves.beats, state.rows)
}

// anyHeld reports whether a key of keys is in set.
func anyHeld(keys, set map[string]struct{}) bool {
	if len(set) < len(keys) {
		keys, set = set, keys
	}
	for key := range keys {
		if _, held := set[key]; held {
			return true
		}
	}
	return false
}

// readAgentsView is an agents view's read: the refresher's latest answer (waiting for its first),
// the rows of the view's scope that its reader may see, judged again where the answer or a mark
// can have moved the verdict, and, for a seen view, its maps, read again where a mark named a
// session or the session is new to its rows. A process with no listener configured answers no
// row, unreachable. The read counts as a database read where it ran a statement, and as no read
// where it took everything from the refresher's answer, which counts its own listener reads.
func (s *server) readAgentsView(ctx context.Context, view *listView) (listViewAnswer, error) {
	views := &s.rosterRefresher.agents
	state := views.of(view)
	if s.deps.Envoy == nil {
		return listViewAnswer{body: newAgentsLiveBody(nil, 0, true, agentsListenerUnreachable)}, nil
	}
	answer, err := s.rosterRefresher.latest(ctx)
	if err != nil {
		return listViewAnswer{}, err
	}
	state.mu.Lock()
	pending, judged, values := state.pending, state.judged, state.values
	state.pending = agentsPending{}
	state.mu.Unlock()
	read, err := s.readAgentsAnswer(ctx, view, state, answer, pending, judged, values)
	if err != nil {
		state.mu.Lock()
		state.pending.merge(pending)
		state.mu.Unlock()
		return listViewAnswer{}, err
	}
	state.mu.Lock()
	state.read, state.judged, state.values, state.rows = true, read.judged, read.values, read.rows
	state.mu.Unlock()
	if views.observe != nil {
		views.observe(read.note)
	}
	source := ""
	if read.queried {
		source = listSourceDatabase
	}
	return listViewAnswer{body: read.body, source: source}, nil
}

// agentsRead is one read of an agents view: its body, what it keeps (agentsViewState), whether it
// ran a statement, and its note.
type agentsRead struct {
	body    agentsLiveBody
	judged  map[string]agentsJudgement
	values  map[string]agentsSeenValues
	rows    map[string]struct{}
	queried bool
	note    agentsReadNote
}

// readAgentsAnswer reads view from answer with pending, what its marks asked, and judged and
// values, what its last read kept.
func (s *server) readAgentsAnswer(ctx context.Context, view *listView, state *agentsViewState, answer *rosterAnswer,
	pending agentsPending, judged map[string]agentsJudgement, values map[string]agentsSeenValues,
) (agentsRead, error) {
	scope := state.scope
	read := agentsRead{note: agentsReadNote{view: view.key}}
	inScope := answer.scoped(scope)
	judging := map[string]struct{}{}
	for _, index := range inScope {
		id := answer.rows[index].SessionID
		was, held := judged[id]
		_, marked := pending.sessions[id]
		if pending.rejudge || !held || was.moved != answer.moved[id] || marked {
			judging[id] = struct{}{}
			read.note.judged = append(read.note.judged, id)
		}
	}
	passed := map[string]bool{}
	if len(read.note.judged) > 0 {
		if state.everyone {
			for _, id := range read.note.judged {
				passed[id] = true
			}
		} else {
			var err error
			if passed, err = s.agentsClause(ctx, view.viewer, read.note.judged); err != nil {
				return agentsRead{}, err
			}
			read.note.clause, read.queried = true, true
		}
	}
	read.judged = make(map[string]agentsJudgement, len(inScope))
	visible := make([]int, 0, len(inScope))
	for _, index := range inScope {
		id := answer.rows[index].SessionID
		verdict := judged[id].passed
		if _, judgedNow := judging[id]; judgedNow {
			verdict = passed[id]
		}
		read.judged[id] = agentsJudgement{moved: answer.moved[id], passed: verdict}
		if verdict {
			visible = append(visible, index)
		}
	}
	shown := visible[:min(len(visible), listAgentsBound)]
	if !scope.all {
		shown = pageOf(visible, scope.page).Items
	}
	rows := make([]agentStateRow, len(shown))
	read.rows = make(map[string]struct{}, len(shown))
	for at, index := range shown {
		rows[at] = answer.rows[index]
		read.rows[answer.rows[index].SessionID] = struct{}{}
	}
	read.body = newAgentsLiveBody(rows, len(visible), len(visible) == len(inScope), answer.listener)
	read.values = map[string]agentsSeenValues{}
	if !scope.seen {
		return read, nil
	}
	if err := s.readAgentsSeen(ctx, &read, answer, shown, pending, values); err != nil {
		return agentsRead{}, err
	}
	return read, nil
}

// readAgentsSeen fills a seen view's maps for its rows, shown, into read: last_seen and tmux_place
// from the answer, and last_activity and open_asks from values, what the view last read, but for
// the sessions new to its rows, those the marks named, and every one where pending asks to read
// every value again, which it reads now.
func (s *server) readAgentsSeen(ctx context.Context, read *agentsRead, answer *rosterAnswer, shown []int,
	pending agentsPending, values map[string]agentsSeenValues,
) error {
	authors := map[string]struct{}{}
	if !pending.reread && len(pending.asks)+len(pending.issues) > 0 {
		var err error
		if authors, err = s.agentsAskAuthors(ctx, pending.asks, pending.issues); err != nil {
			return err
		}
		read.queried = true
	}
	readActivity, readAsks := map[string]struct{}{}, map[string]struct{}{}
	for _, index := range shown {
		id := answer.rows[index].SessionID
		_, held := values[id]
		_, acted := pending.sessions[id]
		_, authored := authors[id]
		if pending.reread || !held || acted {
			readActivity[id] = struct{}{}
			read.note.activity = append(read.note.activity, id)
		}
		if pending.reread || !held || authored {
			readAsks[id] = struct{}{}
			read.note.asks = append(read.note.asks, id)
		}
	}
	activity := map[string]string{}
	if len(read.note.activity) > 0 {
		moments, err := s.agentLastActivity(ctx, read.note.activity)
		if err != nil {
			return err
		}
		for id, moment := range moments {
			activity[id] = timestampValue(moment)
		}
		read.queried = true
	}
	counts := map[string]int{}
	if len(read.note.asks) > 0 {
		var err error
		if counts, err = s.agentOpenAskCounts(ctx, read.note.asks); err != nil {
			return err
		}
		read.queried = true
	}
	for _, index := range shown {
		session := answer.sessions[index]
		id := session.SessionID
		seen := values[id]
		if _, reread := readActivity[id]; reread {
			seen.activity = activity[id]
		}
		if _, reread := readAsks[id]; reread {
			seen.openAsks = counts[id]
		}
		read.values[id] = seen
		read.body.LastSeen[id] = session.LastSeen
		read.body.OpenAsks[id] = seen.openAsks
		if seen.activity != "" {
			read.body.LastActivity[id] = seen.activity
		}
		if session.TmuxPlace != nil {
			read.body.TmuxPlace[id] = *session.TmuxPlace
		}
	}
	return nil
}

// newAgentsLiveBody is an agents view's body of rows, with every map empty.
func newAgentsLiveBody(rows []agentStateRow, total int, complete bool, listener string) agentsLiveBody {
	if rows == nil {
		rows = []agentStateRow{}
	}
	return agentsLiveBody{
		Agents: rows, Total: total, Complete: complete, Listener: listener,
		LastSeen: map[string]int64{}, LastActivity: map[string]string{}, OpenAsks: map[string]int{},
		TmuxPlace: map[string]listenerwire.TmuxPlace{},
	}
}

// agentsClauseQuery judges access.SessionClause for every session of a list ($1) for one viewer
// ($2, its visibility argument), in one statement, and answers the sessions that pass.
var agentsClauseQuery = `select s.id from unnest($1::text[]) as s (id) where ` + access.SessionClause("s.id", "$2")

// agentsClause is the sessions of ids that pass access.SessionClause for viewer.
func (s *server) agentsClause(ctx context.Context, viewer model.Viewer, ids []string) (map[string]bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, agentsClauseQuery, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("judge the agents view's sessions: %w", err)
	}
	defer rows.Close()
	passed := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a session the agents view's reader may see: %w", err)
		}
		passed[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("judge the agents view's sessions: %w", err)
	}
	return passed, nil
}

// agentsAskAuthorsQuery reads the session authors of the asks ($1) and of the open asks on the
// issues ($2) a seen view's marks named, whose open_asks those marks moved: an ask event moves its
// author's count whatever the ask's state, and an issue's close or reopen the counts of its open
// asks' authors (agentOpenAskCounts counts open asks on open issues).
const agentsAskAuthorsQuery = `
	select distinct a.author->>'id'
	from asks a
	where a.author->>'kind' = 'session'
		and (a.id = any($1::uuid[]) or (a.issue_key = any($2::text[]) and a.state = 'open'))
`

// agentsAskAuthors is the sessions that author an ask of asks or an open ask on an issue of
// issues. An ask id that is no UUID names no ask.
func (s *server) agentsAskAuthors(ctx context.Context, asks, issues map[string]struct{}) (map[string]struct{}, error) {
	askIDs := make([]string, 0, len(asks))
	for id := range asks {
		if parsed, err := uuid.Parse(id); err == nil {
			askIDs = append(askIDs, parsed.String())
		}
	}
	issueKeys := slices.Collect(maps.Keys(issues))
	if issueKeys == nil {
		issueKeys = []string{}
	}
	rows, err := s.deps.Store.Pool.Query(ctx, agentsAskAuthorsQuery, askIDs, issueKeys)
	if err != nil {
		return nil, fmt.Errorf("read the authors of the asks an agents view's marks named: %w", err)
	}
	defer rows.Close()
	authors := map[string]struct{}{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan an author of an ask an agents view's marks named: %w", err)
		}
		authors[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the authors of the asks an agents view's marks named: %w", err)
	}
	return authors, nil
}
