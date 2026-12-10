package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The agents view's tests run a real server on a fake clock standing still (newInboxViewRig's),
// whose Envoy listener is a fake (newFakeListener) whose sessions a test changes. Every read asks
// the listener (rosters.ttl 0), so the refresher's read and a route's read find one answer. The
// refresher reads when the test moves the clock to its next read and says how many views it
// marked; each read of an agents view says which sessions it judged and read (agentsReadNote);
// and the hub says when each read ended, after the frame it sent, so a frame's absence is proved
// once the read that would have sent it has ended, never by a wait.

// rosterRole is the role token the agents view's tests name.
const rosterRole = "role-roster-t"

// rosterViewRig is that server, with the notes of its agents views' reads and of every list view
// read's end.
type rosterViewRig struct {
	*inboxViewRig
	listener *fakeListener
	reads    chan agentsReadNote
	readEnds chan listHubNote
	// idle is the refresher's latest read, whose next read the test moves the clock to.
	idle rosterRefresherNote
}

// newRosterViewRig starts the rig on a listener that lists sessions.
func newRosterViewRig(t *testing.T, sessions ...map[string]any) *rosterViewRig {
	t.Helper()
	listenerURL, listener := newFakeListener(t, nil, sessions)
	rig := &rosterViewRig{
		inboxViewRig: newInboxViewRig(t, testServerOptions{envoyURL: listenerURL}),
		listener:     listener,
		reads:        make(chan agentsReadNote, 256), readEnds: make(chan listHubNote, 256),
	}
	rig.served.rosters.ttl, rig.served.rosters.silenceTTL = 0, 0
	rig.served.rosterRefresher.agents.observe = func(note agentsReadNote) { offerNote(rig.reads, note) }
	inner := rig.served.listHub.observe
	rig.served.listHub.observe = func(note listHubNote) {
		inner(note)
		if note.what == "read end" {
			offerNote(rig.readEnds, note)
		}
	}
	return rig
}

// rosterScoped is a scoped agents view of query, naming seen where seen is set.
func rosterScoped(query string, seen bool) LiveView {
	view := LiveView{DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView, Query: &query}}
	if seen {
		view.Seen = json.RawMessage(`true`)
	}
	return view
}

// rosterAll is an agents view of every session, naming seen where seen is set.
func rosterAll(seen bool) LiveView {
	view := LiveView{DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView}, All: json.RawMessage(`true`)}
	if seen {
		view.Seen = json.RawMessage(`true`)
	}
	return view
}

// rosterQuery is a states read's query of ids and roles.
func rosterQuery(ids []string, roles ...string) string {
	return url.Values{"id": ids, "role": roles}.Encode()
}

// subscribe subscribes conn's sub to view for actor on the server's own hub, and answers its
// snapshot.
func (rig *rosterViewRig) subscribe(t *testing.T, conn *fakeLiveConn, actor model.Actor, sub string, view LiveView) DeliveryLiveSnapshot {
	t.Helper()
	if !rig.served.listHub.Subscribe(t.Context(), conn, actor, liveSubscribe(sub, view, "")) {
		t.Fatalf("subscribe %s to %+v: refused: %+v", sub, view, conn.next(t, "the refusal"))
	}
	return listSnapshot(t, conn, sub)
}

// settled settles the views the test subscribed (settle) and takes the refresher's latest read.
func (rig *rosterViewRig) settled(t *testing.T) {
	t.Helper()
	rig.settle(t)
	rig.idle = rig.refresherIdle(t, rosterRefresherNote{})
	rig.drain()
}

// drain drops the notes of what the test has already waited for.
func (rig *rosterViewRig) drain() {
	for {
		select {
		case <-rig.reads:
		case <-rig.readEnds:
		default:
			return
		}
	}
}

// change has the listener list what each of changes makes of its sessions, in turn.
func (rig *rosterViewRig) change(changes ...func([]map[string]any) []map[string]any) {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	for _, change := range changes {
		rig.listener.sessions = change(rig.listener.sessions)
	}
}

// refresh makes changes on the listener, moves the clock to the refresher's next read, and
// answers that read; where it marked a view, it moves the clock past the hub's quiet too, so each
// marked view reads.
func (rig *rosterViewRig) refresh(t *testing.T, changes ...func([]map[string]any) []map[string]any) rosterRefresherNote {
	t.Helper()
	rig.drain()
	rig.change(changes...)
	rig.idle = rig.refresherIdle(t, rig.idle)
	rig.clock.Set(rig.idle.next)
	read := testwait.Receive(t, "the refresher's read", rig.refreshes)
	rig.idle = read
	if read.marked > 0 {
		rig.passQuiet(t)
	}
	return read
}

// agentsReads answers the next n reads of agents views.
func (rig *rosterViewRig) agentsReads(t *testing.T, n int) []agentsReadNote {
	t.Helper()
	notes := make([]agentsReadNote, n)
	for index := range notes {
		notes[index] = testwait.Receive(t, "an agents view's read", rig.reads)
	}
	return notes
}

// readsEnded waits for the end of the next n list view reads.
func (rig *rosterViewRig) readsEnded(t *testing.T, n int) {
	t.Helper()
	for range n {
		testwait.Receive(t, "a list view read's end", rig.readEnds)
	}
}

// requireNoListFrame fails when conn holds a frame the test has not read. It waits for nothing.
func requireNoListFrame(t *testing.T, conn *fakeLiveConn, what string) {
	t.Helper()
	select {
	case sent := <-conn.frames:
		t.Errorf("%s: a frame came: %+v", what, sent.frame)
	default:
	}
}

// rosterBody is an agents view's body as a page reads it.
type rosterBody struct {
	Agents       []map[string]any `json:"agents"`
	Total        int              `json:"total"`
	Complete     bool             `json:"complete"`
	Listener     string           `json:"listener"`
	LastSeen     map[string]any   `json:"last_seen"`
	LastActivity map[string]any   `json:"last_activity"`
	OpenAsks     map[string]any   `json:"open_asks"`
	TmuxPlace    map[string]any   `json:"tmux_place"`
}

func rosterBodyOf(t *testing.T, raw json.RawMessage) rosterBody {
	t.Helper()
	var body rosterBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode an agents view's body %s: %v", raw, err)
	}
	return body
}

// ids is the session id of each row, in the body's order.
func (body rosterBody) ids() []string {
	ids := []string{}
	for _, row := range body.Agents {
		ids = append(ids, row["session_id"].(string))
	}
	return ids
}

// seenKeys is the keys each seen map holds, by map.
func (body rosterBody) seenKeys() map[string][]string {
	return map[string][]string{
		"last_seen": slices.Sorted(maps.Keys(body.LastSeen)), "last_activity": slices.Sorted(maps.Keys(body.LastActivity)),
		"open_asks": slices.Sorted(maps.Keys(body.OpenAsks)), "tmux_place": slices.Sorted(maps.Keys(body.TmuxPlace)),
	}
}

// fullRows is the full row of GET /api/v1/agents a page builds for each row of a seen view, by
// session id: the state row, with its seen entries in place of its last_seen.
func (body rosterBody) fullRows() map[string]map[string]any {
	rows := map[string]map[string]any{}
	for _, row := range body.Agents {
		id := row["session_id"].(string)
		full := maps.Clone(row)
		full["last_seen"] = body.LastSeen[id]
		full["open_asks"] = body.OpenAsks[id]
		full["last_activity"] = body.LastActivity[id]
		if place, held := body.TmuxPlace[id]; held {
			full["tmux_place"] = place
		}
		rows[id] = full
	}
	return rows
}

// rosterRouteRows is GET /api/v1/agents read as alice, by session id.
func rosterRouteRows(t *testing.T, handler http.Handler) map[string]map[string]any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	requireStatus(t, "GET /api/v1/agents", response, http.StatusOK)
	rows := map[string]map[string]any{}
	for _, row := range decodeBody[[]map[string]any](t, response) {
		rows[row["session_id"].(string)] = row
	}
	return rows
}

// rosterUpserts is the session id of each row a delta upserts, in order.
func rosterUpserts(t *testing.T, delta DeliveryLiveDelta) []string {
	t.Helper()
	ids := []string{}
	for _, raw := range delta.Items["agents"].Upsert {
		id, err := deliveryLiveItemID(raw, "session_id")
		if err != nil {
			t.Fatalf("an upserted row %s: %v", raw, err)
		}
		ids = append(ids, id)
	}
	return ids
}

// rosterUpsert is the row of id a delta upserts, decoded.
func rosterUpsert(t *testing.T, delta DeliveryLiveDelta, id string) map[string]any {
	t.Helper()
	for _, raw := range delta.Items["agents"].Upsert {
		var row map[string]any
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatalf("decode an upserted row %s: %v", raw, err)
		}
		if row["session_id"] == id {
			return row
		}
	}
	t.Fatalf("the delta upserts no row of %s: %v", id, rosterUpserts(t, delta))
	return nil
}

// rosterTmuxPlace is a pane of window index in the tmux window named window.
func rosterTmuxPlace(window string, index int) map[string]any {
	return map[string]any{
		"socket": "/tmp/tmux-1000/default", "server_pid": "4242", "session_name": "work",
		"window_id": fmt.Sprintf("@%d", index), "window_index": index, "window_name": window,
		"pane_id": fmt.Sprintf("%%%d", index), "pane_index": 0, "zoomed": false,
	}
}

// A scoped view's rows are the states read's rows for its query, the sessions it names by id and
// the holder of the role it names, each once, ordered by session id, with no row for a named id
// the listener does not list; with seen or without, the rows and the total are the same. With
// seen, its maps and its rows build the full rows of GET /api/v1/agents for its sessions, a tmux
// place, an open ask and a last activity among them; without, every map is empty.
func TestAScopedAgentsViewEqualsTheStatesReadOfItsQuery(t *testing.T) {
	t.Parallel()
	placed := statesSession("ses-scope-b", statesSeen+1_000)
	placed["tmux_place"] = rosterTmuxPlace("editor", 1)
	stalled := statesSession("ses-scope-c", statesSeen-600_000)
	stalled["state"] = envoy.StateUnresponsive
	rig := newRosterViewRig(t, statesSession("ses-scope-e", statesSeen), stalled, placed,
		statesSession("ses-scope-d", statesSeen, rosterRole), statesSession("ses-scope-a", statesSeen))
	issue := createPlainIssue(t, rig.handler, "TEST")
	openAskAs(t, rig.handler, issue, "ses-scope-a", "Which way?")
	query := rosterQuery([]string{"ses-scope-c", "ses-scope-a", "ses-scope-b", "ses-scope-a", "ses-not-running"}, rosterRole)

	plain := rosterBodyOf(t, rig.subscribe(t, newFakeLiveConn(), aliceCookie, "p", rosterScoped(query, false)).Body)
	seen := rosterBodyOf(t, rig.subscribe(t, newFakeLiveConn(), aliceCookie, "s", rosterScoped(query, true)).Body)
	route := decodeBody[statesAnswer](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents/states?"+query, nil, "alice"))
	if want := []string{"ses-scope-a", "ses-scope-b", "ses-scope-c", "ses-scope-d"}; !slices.Equal(route.sessionIDs(), want) {
		t.Fatalf("UNKNOWN: the states read lists %v, want %v", route.sessionIDs(), want)
	}
	for name, body := range map[string]rosterBody{"without seen": plain, "with seen": seen} {
		if !reflect.DeepEqual(body.Agents, route.Items) || body.Total != route.Total {
			t.Errorf("the view %s holds %v of %d, want the states read's %v of %d", name, body.Agents, body.Total, route.Items, route.Total)
		}
		if !body.Complete || body.Listener != agentsListenerAnswered {
			t.Errorf("the view %s is complete %v with listener %q, want complete and answered", name, body.Complete, body.Listener)
		}
	}
	for name, keys := range plain.seenKeys() {
		if len(keys) > 0 {
			t.Errorf("the view without seen holds %s entries %v, want none", name, keys)
		}
	}
	full, routeRows := seen.fullRows(), rosterRouteRows(t, rig.handler)
	for _, id := range route.sessionIDs() {
		if !reflect.DeepEqual(full[id], routeRows[id]) {
			t.Errorf("the seen view builds %s's full row %v, want GET /api/v1/agents's %v", id, full[id], routeRows[id])
		}
	}
	if full["ses-scope-a"]["open_asks"] != float64(1) || full["ses-scope-a"]["last_activity"] == nil || full["ses-scope-b"]["tmux_place"] == nil {
		t.Errorf("UNKNOWN: the full rows %v hold no open ask, last activity or tmux place to compare", full)
	}
}

// A view of every session holds the state rows of every session, in session id order, up to
// listAgentsBound, and the count of every one: 5,001 sessions give the first 5,000 and a total of
// 5,001, each row the states read's.
func TestAnAgentsViewOfEverySessionHoldsEveryRowTheReaderMaySee(t *testing.T) {
	t.Parallel()
	sessions := make([]map[string]any, 0, listAgentsBound+1)
	for index := range listAgentsBound + 1 {
		sessions = append(sessions, statesSession(fmt.Sprintf("ses-every-%05d", listAgentsBound-index), statesSeen))
	}
	rig := newRosterViewRig(t, sessions...)
	body := rosterBodyOf(t, rig.subscribe(t, newFakeLiveConn(), aliceCookie, "a", rosterAll(false)).Body)
	if len(body.Agents) != listAgentsBound || body.Total != listAgentsBound+1 || !body.Complete {
		t.Fatalf("the view holds %d rows of %d, complete %v, want the first %d of %d, complete", len(body.Agents), body.Total, body.Complete, listAgentsBound, listAgentsBound+1)
	}
	ids := body.ids()
	if ids[0] != "ses-every-00000" || ids[len(ids)-1] != fmt.Sprintf("ses-every-%05d", listAgentsBound-1) || !slices.IsSorted(ids) {
		t.Errorf("the view holds %s to %s, want ses-every-00000 to ses-every-%05d in order", ids[0], ids[len(ids)-1], listAgentsBound-1)
	}
	route := decodeBody[statesAnswer](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents/states?"+rosterQuery(ids[:100]), nil, "alice"))
	if !reflect.DeepEqual(body.Agents[:100], route.Items) {
		t.Errorf("the view's first 100 rows differ from the states read's of their sessions:\nview:  %v\nroute: %v", body.Agents[:100], route.Items)
	}
}

// A heartbeat moves no state row: it marks the view with seen, whose read sends that session's
// last_seen entry and no row, and leaves the view without seen unmarked, so it sends nothing.
func TestAHeartbeatMovesNoRow(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-beat-a", statesSeen), statesSession("ses-beat-b", statesSeen))
	query := rosterQuery([]string{"ses-beat-a", "ses-beat-b"})
	plain, seen := newFakeLiveConn(), newFakeLiveConn()
	rig.subscribe(t, plain, aliceCookie, "p", rosterScoped(query, false))
	rig.subscribe(t, seen, aliceCookie, "s", rosterScoped(query, true))
	rig.settled(t)

	read := rig.refresh(t, sessionSet("ses-beat-a", "last_seen", statesSeen+90_000))
	if read.marked != 1 {
		t.Fatalf("the heartbeat's refresh marked %d views, want the view with seen alone", read.marked)
	}
	delta := listDelta(t, seen, "s")
	if len(delta.Items) > 0 || len(delta.Set) > 0 || !slices.Equal(slices.Sorted(maps.Keys(delta.Maps)), []string{"last_seen"}) {
		t.Errorf("the seen view's delta sends rows %v, fields %v and maps %v, want the last_seen map alone", delta.Items, delta.Set, slices.Sorted(maps.Keys(delta.Maps)))
	}
	if got := liveMapValues(t, delta, "last_seen"); !reflect.DeepEqual(got, map[string]any{"ses-beat-a": float64(statesSeen + 90_000)}) {
		t.Errorf("the seen view's delta sends last_seen %v, want ses-beat-a's new moment alone", got)
	}
	rig.readsEnded(t, 1)
	requireNoListFrame(t, plain, "the view without seen, after the heartbeat")
}

// A session that joins, one whose state moves and one that leaves each reach the scoped view that
// names it and the view of every session, as one row or one removed id.
func TestAJoinALeaveAndAStateChangeReachTheViewsThatHoldTheSession(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-move-x", statesSeen), statesSession("ses-move-z", statesSeen))
	scoped, all := newFakeLiveConn(), newFakeLiveConn()
	rig.subscribe(t, scoped, aliceCookie, "s", rosterScoped(rosterQuery([]string{"ses-move-x", "ses-move-y"}), false))
	rig.subscribe(t, all, aliceCookie, "a", rosterAll(false))
	rig.settled(t)

	for _, step := range []struct {
		name           string
		change         func([]map[string]any) []map[string]any
		upsert, remove []string
		state          string
	}{
		{"a join", sessionsWith(statesSession("ses-move-y", statesSeen)), []string{"ses-move-y"}, nil, envoy.StateLive},
		{"a state's move", sessionSet("ses-move-x", "state", envoy.StateUnresponsive), []string{"ses-move-x"}, nil, envoy.StateUnresponsive},
		{"a leave", sessionsWithout("ses-move-x"), nil, []string{"ses-move-x"}, ""},
	} {
		if read := rig.refresh(t, step.change); read.marked != 2 {
			t.Fatalf("%s's refresh marked %d views, want both", step.name, read.marked)
		}
		for sub, conn := range map[string]*fakeLiveConn{"s": scoped, "a": all} {
			delta := listDelta(t, conn, sub)
			if got := rosterUpserts(t, delta); !slices.Equal(got, step.upsert) && (len(got) > 0 || len(step.upsert) > 0) {
				t.Errorf("after %s view %s upserts %v, want %v", step.name, sub, got, step.upsert)
			}
			if got := delta.Items["agents"].Remove; !slices.Equal(got, step.remove) && (len(got) > 0 || len(step.remove) > 0) {
				t.Errorf("after %s view %s removes %v, want %v", step.name, sub, got, step.remove)
			}
			for _, id := range step.upsert {
				if row := rosterUpsert(t, delta, id); row["state"] != step.state {
					t.Errorf("after %s view %s sends %s's state %v, want %s", step.name, sub, id, row["state"], step.state)
				}
			}
		}
	}
}

// After the last view closes, a missing or older stored row must not make the next view reuse
// the answer built before its read. The cases model the browser reset's deletion and an older
// in-flight fetch storing after that deletion. Reopening must include the session that joined
// in between.
func TestTheNextAgentsViewReadsTheListenerOnceTheStoredAnswerIsGoneOrOlder(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		move func(t *testing.T, rig *rosterViewRig)
	}{
		{"missing row", func(t *testing.T, rig *rosterViewRig) {
			seedExec(t, rig.database, "the stored listener answer's delete", `delete from route_roster`)
		}},
		{"older row", func(t *testing.T, rig *rosterViewRig) {
			ageStoredRoster(t, rig.database, time.Minute)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			want := []string{"ses-reopen-a", "ses-reopen-b", "ses-reopen-c"}
			rig := newRosterViewRig(t, statesSession(want[0], statesSeen), statesSession(want[1], statesSeen))
			rig.served.rosters.ttl = routeRosterTTL
			conn := newFakeLiveConn()
			if ids := rosterBodyOf(t, rig.subscribe(t, conn, aliceCookie, "a", rosterAll(false)).Body).ids(); !slices.Equal(ids, want[:2]) {
				t.Fatalf("UNKNOWN: the first view holds %v, want %v", ids, want[:2])
			}
			rig.settled(t)
			rig.served.listHub.Close(conn)
			rig.change(sessionsWith(statesSession(want[2], statesSeen)))
			test.move(t, rig)

			if ids := rosterBodyOf(t, rig.subscribe(t, newFakeLiveConn(), aliceCookie, "b", rosterAll(false)).Body).ids(); !slices.Equal(ids, want) {
				t.Errorf("the view opened after the last one closed holds %v, want the listener's new list %v", ids, want)
			}
		})
	}
}

// A scoped view that names a role holds its holder: when the listener moves the role from one
// session to another, neither named by id, the view gets the new holder's row and the old
// holder's id as removed.
func TestANewRoleHolderReachesAScopedViewThatNamesTheRole(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-role-p", statesSeen, rosterRole), statesSession("ses-role-q", statesSeen))
	conn := newFakeLiveConn()
	held := rosterBodyOf(t, rig.subscribe(t, conn, aliceCookie, "r", rosterScoped(rosterQuery(nil, rosterRole), false)).Body)
	if !slices.Equal(held.ids(), []string{"ses-role-p"}) {
		t.Fatalf("UNKNOWN: the view holds %v, want the role's holder ses-role-p", held.ids())
	}
	rig.settled(t)

	if read := rig.refresh(t, sessionSet("ses-role-p", "roles", []string{}), sessionSet("ses-role-q", "roles", []string{rosterRole})); read.marked != 1 {
		t.Fatalf("the role's move marked %d views, want the view that names it", read.marked)
	}
	delta := listDelta(t, conn, "r")
	if got := rosterUpserts(t, delta); !slices.Equal(got, []string{"ses-role-q"}) {
		t.Errorf("the role's move upserts %v, want the new holder ses-role-q", got)
	}
	if got := delta.Items["agents"].Remove; !slices.Equal(got, []string{"ses-role-p"}) {
		t.Errorf("the role's move removes %v, want the old holder ses-role-p", got)
	}
}

// A change to a session a scoped view does not hold - a state's move, a join, a leave - marks only
// the view of every session: the scoped view reads nothing and gets no frame.
func TestAChangeToASessionAScopedViewDoesNotHoldSendsItNothing(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-other-a", statesSeen), statesSession("ses-other-b", statesSeen))
	scoped, all := newFakeLiveConn(), newFakeLiveConn()
	rig.subscribe(t, scoped, aliceCookie, "s", rosterScoped(rosterQuery([]string{"ses-other-a"}), false))
	rig.subscribe(t, all, aliceCookie, "a", rosterAll(false))
	rig.settled(t)

	for _, step := range []struct {
		name   string
		change func([]map[string]any) []map[string]any
	}{
		{"a state's move", sessionSet("ses-other-b", "state", envoy.StateUnresponsive)},
		{"a join", sessionsWith(statesSession("ses-other-c", statesSeen))},
		{"a leave", sessionsWithout("ses-other-c")},
	} {
		if read := rig.refresh(t, step.change); read.marked != 1 {
			t.Fatalf("%s's refresh marked %d views, want the view of every session alone", step.name, read.marked)
		}
		listDelta(t, all, "a")
		if note := rig.agentsReads(t, 1)[0]; !agentsScopeOf(note.view.scope).all {
			t.Errorf("%s read the view of scope %q, want the view of every session", step.name, note.view.scope)
		}
		rig.readsEnded(t, 1)
		requireNoListFrame(t, scoped, "the scoped view, after "+step.name)
	}
}

// A page that moves its scoped view to a new set subscribes a new sub with a resume of what it
// holds, and gets one delta against it: from 3 sessions to 6, the 3 new rows and no removed id;
// from those 6 to 2 of the first 3, no row and the 4 others' ids as removed.
func TestASetChangeIsAnsweredWithOneDeltaAgainstTheHeldRows(t *testing.T) {
	t.Parallel()
	ids := []string{"ses-set-1", "ses-set-2", "ses-set-3", "ses-set-4", "ses-set-5", "ses-set-6"}
	sessions := make([]map[string]any, len(ids))
	for index, id := range ids {
		sessions[index] = statesSession(id, statesSeen)
	}
	rig := newRosterViewRig(t, sessions...)
	conn := newFakeLiveConn()
	first := rig.subscribe(t, conn, aliceCookie, "a", rosterScoped(rosterQuery(ids[:3]), false))

	if !rig.served.listHub.Subscribe(t.Context(), conn, aliceCookie, liveSubscribe("b", rosterScoped(rosterQuery(ids), false), listResumeFrame(t, first.Seq, first.Revs))) {
		t.Fatal("subscribe the set of six: refused")
	}
	rig.served.listHub.Unsubscribe(conn, "a")
	grown := listDelta(t, conn, "b")
	if grown.Seq != "2" || !slices.Equal(rosterUpserts(t, grown), ids[3:]) || len(grown.Items["agents"].Remove) > 0 {
		t.Errorf("the move to six answers seq %s, rows %v and removed %v, want seq 2, the three new rows and none removed",
			grown.Seq, rosterUpserts(t, grown), grown.Items["agents"].Remove)
	}

	held := liveApplyRevs(first.Revs, grown.Revs)
	if !rig.served.listHub.Subscribe(t.Context(), conn, aliceCookie, liveSubscribe("c", rosterScoped(rosterQuery(ids[:2]), false), listResumeFrame(t, grown.Seq, held))) {
		t.Fatal("subscribe the set of two: refused")
	}
	rig.served.listHub.Unsubscribe(conn, "b")
	shrunk := listDelta(t, conn, "c")
	if shrunk.Seq != "3" || len(shrunk.Items["agents"].Upsert) > 0 || !slices.Equal(shrunk.Items["agents"].Remove, ids[2:]) {
		t.Errorf("the move to two answers seq %s, rows %v and removed %v, want seq 3, no row and %v removed",
			shrunk.Seq, rosterUpserts(t, shrunk), shrunk.Items["agents"].Remove, ids[2:])
	}
}

// A seen view's four maps name the sessions of its rows alone, whatever else is running and active,
// and with its rows they build the full rows of GET /api/v1/agents for them, tmux_place included
// for the session in a pane and left out for the one in none.
func TestTheSeenMapsHoldTheSessionsOfTheRowsAlone(t *testing.T) {
	t.Parallel()
	placed := statesSession("ses-maps-a", statesSeen+2_000)
	placed["tmux_place"] = rosterTmuxPlace("shell", 2)
	stalled := statesSession("ses-maps-b", statesSeen-400_000)
	stalled["state"] = envoy.StateUnresponsive
	busy := statesSession("ses-maps-c", statesSeen)
	busy["tmux_place"] = rosterTmuxPlace("other", 3)
	rig := newRosterViewRig(t, placed, stalled, busy, statesSession("ses-maps-d", statesSeen))
	issue := createPlainIssue(t, rig.handler, "TEST")
	openAskAs(t, rig.handler, issue, "ses-maps-b", "Is b's question counted?")
	openAskAs(t, rig.handler, issue, "ses-maps-c", "Is c's question left out?")

	body := rosterBodyOf(t, rig.subscribe(t, newFakeLiveConn(), aliceCookie, "s", rosterScoped(rosterQuery([]string{"ses-maps-a", "ses-maps-b"}), true)).Body)
	want := map[string][]string{
		"last_seen": {"ses-maps-a", "ses-maps-b"}, "open_asks": {"ses-maps-a", "ses-maps-b"},
		"last_activity": {"ses-maps-b"}, "tmux_place": {"ses-maps-a"},
	}
	if got := body.seenKeys(); !reflect.DeepEqual(got, want) {
		t.Errorf("the seen maps name %v, want %v", got, want)
	}
	full, routeRows := body.fullRows(), rosterRouteRows(t, rig.handler)
	for _, id := range []string{"ses-maps-a", "ses-maps-b"} {
		if !reflect.DeepEqual(full[id], routeRows[id]) {
			t.Errorf("the view builds %s's full row %v, want GET /api/v1/agents's %v", id, full[id], routeRows[id])
		}
	}
}

// A move of a session's pane is a move of its record: it marks both views that name the session,
// and the view with seen sends that session's tmux_place entry and no row, while the view without
// seen reads and sends nothing.
func TestAPaneMoveSendsOneTmuxPlaceEntryToASeenViewAndNothingToAViewWithout(t *testing.T) {
	t.Parallel()
	placed := statesSession("ses-pane-a", statesSeen)
	placed["tmux_place"] = rosterTmuxPlace("one", 1)
	rig := newRosterViewRig(t, placed)
	query := rosterQuery([]string{"ses-pane-a"})
	plain, seen := newFakeLiveConn(), newFakeLiveConn()
	rig.subscribe(t, plain, aliceCookie, "p", rosterScoped(query, false))
	rig.subscribe(t, seen, aliceCookie, "s", rosterScoped(query, true))
	rig.settled(t)

	moved := rosterTmuxPlace("two", 1)
	if read := rig.refresh(t, sessionSet("ses-pane-a", "tmux_place", moved)); read.marked != 2 {
		t.Fatalf("the pane's move marked %d views, want both", read.marked)
	}
	delta := listDelta(t, seen, "s")
	if len(delta.Items) > 0 || len(delta.Set) > 0 || !slices.Equal(slices.Sorted(maps.Keys(delta.Maps)), []string{"tmux_place"}) {
		t.Errorf("the seen view's delta sends rows %v, fields %v and maps %v, want the tmux_place map alone", delta.Items, delta.Set, slices.Sorted(maps.Keys(delta.Maps)))
	}
	if got := liveMapValues(t, delta, "tmux_place"); !reflect.DeepEqual(got, map[string]any{"ses-pane-a": map[string]any{
		"socket": "/tmp/tmux-1000/default", "server_pid": "4242", "session_name": "work", "window_id": "@1", "window_index": float64(1),
		"window_name": "two", "pane_id": "%1", "pane_index": float64(0), "zoomed": false,
	}}) {
		t.Errorf("the seen view's delta sends tmux_place %v, want ses-pane-a's new place", got)
	}
	rig.readsEnded(t, 2)
	requireNoListFrame(t, plain, "the view without seen, after the pane's move")
}

// An ask a session opens moves its open_asks entry in a seen view, the close of the ask's issue
// moves it back, and the issue's reopen moves it again: each a delta of that one entry's map.
func TestAnAskEventAndAnIssuesCloseAndReopenMoveTheOpenAsksEntries(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-asks-x", statesSeen), statesSession("ses-asks-y", statesSeen))
	issue := createPlainIssue(t, rig.handler, "TEST")
	conn := newFakeLiveConn()
	held := rosterBodyOf(t, rig.subscribe(t, conn, aliceCookie, "s", rosterAll(true)).Body)
	if held.OpenAsks["ses-asks-x"] != float64(0) {
		t.Fatalf("UNKNOWN: ses-asks-x holds %v open asks before it asks, want 0", held.OpenAsks["ses-asks-x"])
	}
	rig.settled(t)

	for _, step := range []struct {
		name  string
		write func()
		want  float64
	}{
		{"an ask the session opens", func() { openAskAs(t, rig.handler, issue, "ses-asks-x", "Shall I go on?") }, 1},
		{"the issue's close", func() { closeIssue(t, rig.handler, issue) }, 0},
		{"the issue's reopen", func() {
			requireStatus(t, "reopen the issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "todo"}, "alice"), http.StatusOK)
		}, 1},
	} {
		rig.drain()
		if marked, _ := rig.marksOf(t, step.name, step.write); marked == 0 {
			t.Fatalf("%s marked no view", step.name)
		}
		rig.passQuiet(t)
		delta := listDelta(t, conn, "s")
		if got := liveMapValues(t, delta, "open_asks"); !reflect.DeepEqual(got, map[string]any{"ses-asks-x": step.want}) {
			t.Errorf("after %s the view sends open_asks %v, want ses-asks-x at %v", step.name, got, step.want)
		}
		if len(delta.Items) > 0 {
			t.Errorf("after %s the view sends rows %v, want none", step.name, delta.Items)
		}
	}
}

// An event a session writes moves that session's last_activity entry, and only its: an owned
// event (a comment on an issue) and an ownerless one (a message between sessions, owner sequence
// 0) alike, each read again for that session alone.
func TestAnEventOfASessionMovesItsLastActivityEntry(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-act-x", statesSeen), statesSession("ses-act-y", statesSeen))
	issue := createPlainIssue(t, rig.handler, "TEST")
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, aliceCookie, "s", rosterScoped(rosterQuery([]string{"ses-act-x", "ses-act-y"}), true))
	rig.settled(t)

	message := func() {
		tx, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the message: %v", err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		target := "session:ses-act-x"
		appended, err := rig.served.deps.Events.Append(t.Context(), tx, model.Event{
			Type: "message.created", Actor: model.Actor{Kind: "session", ID: "ses-act-y"},
			Payload: model.Message{
				ID: "4f1d2c3b-5a6e-4b7c-8d9e-0a1b2c3d4e5f", Author: model.Actor{Kind: "session", ID: "ses-act-y"},
				Body: "between sessions", Target: &target, CreatedAt: time.Now(),
			},
		})
		if err != nil {
			t.Fatalf("append the message between sessions: %v", err)
		}
		if appended.Seq != 0 {
			t.Fatalf("UNKNOWN: the message between sessions has owner sequence %d, want 0", appended.Seq)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatalf("commit the message between sessions: %v", err)
		}
	}
	comment := func() {
		requireStatus(t, "a session's comment", sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "a session's note", "actor": map[string]any{"kind": "session", "id": "ses-act-x"},
		}), http.StatusCreated)
	}
	for _, step := range []struct {
		name, session string
		write         func()
	}{
		{"an owned event of ses-act-x", "ses-act-x", comment},
		{"an ownerless event of ses-act-y", "ses-act-y", message},
	} {
		rig.drain()
		rig.marksOf(t, step.name, step.write)
		rig.passQuiet(t)
		delta := listDelta(t, conn, "s")
		if got := slices.Sorted(maps.Keys(liveMapValues(t, delta, "last_activity"))); !slices.Equal(got, []string{step.session}) {
			t.Errorf("after %s the view sends last_activity of %v, want %s's alone", step.name, got, step.session)
		}
		if note := rig.agentsReads(t, 1)[0]; !slices.Equal(note.activity, []string{step.session}) {
			t.Errorf("after %s the view read the last_activity of %v, want %s's alone", step.name, note.activity, step.session)
		}
	}
}

// When the listener does not answer, the view keeps its rows and says why: unreachable while it
// is down, refilling while it refills its list, and answered once it answers again, each a delta
// of the listener field alone.
func TestAListenerSilenceKeepsTheRowsAndSaysWhy(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-quiet-a", statesSeen), statesSession("ses-quiet-b", statesSeen))
	conn := newFakeLiveConn()
	held := rosterBodyOf(t, rig.subscribe(t, conn, aliceCookie, "a", rosterAll(false)).Body)
	rig.settled(t)
	refuse := func(answer func(w http.ResponseWriter)) func([]map[string]any) []map[string]any {
		return func(sessions []map[string]any) []map[string]any {
			rig.listener.refuseList = nil
			if answer != nil {
				rig.listener.refuseList = func(w http.ResponseWriter, _ string) bool {
					answer(w)
					return true
				}
			}
			return sessions
		}
	}
	for _, step := range []struct {
		name, listener string
		answer         func(w http.ResponseWriter)
	}{
		{"down", agentsListenerUnreachable, func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) }},
		{"refilling", agentsListenerRefilling, func(w http.ResponseWriter) { answerListRefilling(w, "7") }},
		{"answering again", agentsListenerAnswered, nil},
	} {
		if read := rig.refresh(t, refuse(step.answer)); read.marked != 1 {
			t.Fatalf("the listener %s marked %d views, want the view", step.name, read.marked)
		}
		delta := listDelta(t, conn, "a")
		if len(delta.Items) > 0 || !slices.Equal(slices.Sorted(maps.Keys(delta.Set)), []string{"listener"}) || string(delta.Set["listener"]) != `"`+step.listener+`"` {
			t.Errorf("with the listener %s the view sends rows %v and fields %v, want the listener %q alone and its rows kept", step.name, delta.Items, delta.Set, step.listener)
		}
	}
	if !slices.Equal(held.ids(), []string{"ses-quiet-a", "ses-quiet-b"}) {
		t.Errorf("UNKNOWN: the view held %v, want both sessions", held.ids())
	}
}

// rosterAccessSetup sets the access state of one row of the access table up: TEAM and DARK are
// two projects, reader R a member of TEAM alone and reader M of both, session T acted in TEAM and
// session S in DARK.
type rosterAccessSetup struct {
	name string
	// private makes TEAM and DARK private, and pairs writes S's and T's pairs and the marker that
	// the pairs are filled.
	private, pairs bool
	// want is R's three views' rows and complete: the one naming S and T, the one naming T alone,
	// and the one of every session.
	want map[string]rosterAccessWant
}

type rosterAccessWant struct {
	ids      []string
	complete bool
}

// setUpRosterAccess writes setup on the rig's server.
func setUpRosterAccess(t *testing.T, rig *rosterViewRig, setup rosterAccessSetup) {
	t.Helper()
	handler := rig.handler
	seedPeople(t, rig.database, inboxReader, inboxMember, inboxOther)
	createInboxProject(t, handler, "TEAM", inboxOther)
	createInboxProject(t, handler, "DARK", inboxOther)
	if setup.private {
		for _, project := range []string{"TEAM", "DARK"} {
			accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookVisibility, Project: project, Visibility: model.ProjectPrivate})
			accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookAdd, Project: project, Kind: "person", Principal: inboxMember})
		}
		accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookAdd, Project: "TEAM", Kind: "person", Principal: inboxReader})
	}
	if setup.pairs {
		accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookSessionProj, Session: "ses-acc-s", Project: "DARK"})
		accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookSessionProj, Session: "ses-acc-t", Project: "TEAM"})
		accessChange(t, handler, inboxOther, accessHookInput{Op: accessHookSessionFilled})
	}
}

// rosterAccessViews are R's three views of the access table.
var rosterAccessViews = map[string]LiveView{
	"S and T":       rosterScoped(rosterQuery([]string{"ses-acc-s", "ses-acc-t"}), true),
	"T alone":       rosterScoped(rosterQuery([]string{"ses-acc-t"}), true),
	"every session": rosterAll(true),
}

// Each agents view keeps the sessions SessionClause passes its reader, its seen maps name only
// those, and complete is false exactly where the clause withheld a session of the view's own
// scope: with no private project, R sees both sessions; with private projects and the pairs
// written, R sees T alone, so the view naming T alone is complete and the two holding S are not,
// while M, on both projects, sees both; with private projects and no pairs, R sees neither.
func TestAnAgentsViewWithholdsWhatTheClauseWithholdsInEachAccessState(t *testing.T) {
	t.Parallel()
	for _, setup := range []rosterAccessSetup{
		{name: "no private project", want: map[string]rosterAccessWant{
			"S and T": {[]string{"ses-acc-s", "ses-acc-t"}, true}, "T alone": {[]string{"ses-acc-t"}, true},
			"every session": {[]string{"ses-acc-s", "ses-acc-t"}, true},
		}},
		{name: "private projects with pairs", private: true, pairs: true, want: map[string]rosterAccessWant{
			"S and T": {[]string{"ses-acc-t"}, false}, "T alone": {[]string{"ses-acc-t"}, true},
			"every session": {[]string{"ses-acc-t"}, false},
		}},
		{name: "private projects with no pairs", private: true, want: map[string]rosterAccessWant{
			"S and T": {[]string{}, false}, "T alone": {[]string{}, false}, "every session": {[]string{}, false},
		}},
	} {
		t.Run(setup.name, func(t *testing.T) {
			t.Parallel()
			rig := newRosterViewRig(t, statesSession("ses-acc-s", statesSeen), statesSession("ses-acc-t", statesSeen))
			setUpRosterAccess(t, rig, setup)
			for name, view := range rosterAccessViews {
				body := rosterBodyOf(t, rig.subscribe(t, newFakeLiveConn(), inboxPerson(inboxReader), "r", view).Body)
				want := setup.want[name]
				if !slices.Equal(body.ids(), want.ids) || body.Complete != want.complete {
					t.Errorf("R's view of %s holds %v, complete %v, want %v, complete %v", name, body.ids(), body.Complete, want.ids, want.complete)
				}
				for map_, keys := range body.seenKeys() {
					if map_ != "last_activity" && map_ != "tmux_place" && !slices.Equal(keys, want.ids) {
						t.Errorf("R's view of %s names %v in %s, want its rows' sessions %v alone", name, keys, map_, want.ids)
					}
				}
			}
			if setup.private && setup.pairs {
				body := rosterBodyOf(t, rig.subscribe(t, newFakeLiveConn(), inboxPerson(inboxMember), "m", rosterAccessViews["S and T"]).Body)
				if !slices.Equal(body.ids(), []string{"ses-acc-s", "ses-acc-t"}) || !body.Complete {
					t.Errorf("M's view of S and T holds %v, complete %v, want both, complete", body.ids(), body.Complete)
				}
			}
		})
	}
}

// A change of R's access moves R's agents views to its new viewer: R's add to DARK brings S to
// both views that hold it, as one row each, and R's remove from DARK takes S out of both.
func TestAnAccessChangeMovesTheAgentsRowsOfTheReadersItMoves(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-acc-s", statesSeen), statesSession("ses-acc-t", statesSeen))
	setUpRosterAccess(t, rig, rosterAccessSetup{private: true, pairs: true})
	conns := map[string]*fakeLiveConn{"S and T": newFakeLiveConn(), "every session": newFakeLiveConn()}
	for name, conn := range conns {
		rig.subscribe(t, conn, inboxPerson(inboxReader), "r", rosterAccessViews[name])
	}
	rig.settled(t)

	for _, step := range []struct {
		name    string
		change  accessHookInput
		upserts bool
	}{
		{"R's add to DARK", accessHookInput{Op: accessHookAdd, Project: "DARK", Kind: "person", Principal: inboxReader}, true},
		{"R's remove from DARK", accessHookInput{Op: accessHookRemove, Project: "DARK", Kind: "person", Principal: inboxReader}, false},
	} {
		if _, moved := rig.marksOf(t, step.name, func() { accessChange(t, rig.handler, inboxOther, step.change) }); moved != 2 {
			t.Fatalf("%s moved %d subscriptions, want R's two", step.name, moved)
		}
		for name, conn := range conns {
			delta := listDelta(t, conn, "r")
			if step.upserts && !slices.Equal(rosterUpserts(t, delta), []string{"ses-acc-s"}) {
				t.Errorf("after %s R's view of %s upserts %v, want S", step.name, name, rosterUpserts(t, delta))
			}
			if !step.upserts && !slices.Equal(delta.Items["agents"].Remove, []string{"ses-acc-s"}) {
				t.Errorf("after %s R's view of %s removes %v, want S", step.name, name, delta.Items["agents"].Remove)
			}
			if got := liveMapValues(t, delta, "last_seen"); (got["ses-acc-s"] != nil) != step.upserts {
				t.Errorf("after %s R's view of %s sends last_seen %v, want S's entry to come with S and leave with it", step.name, name, got)
			}
		}
	}
}

// Where SessionClause takes a statement (a reader of a deployment that holds a private project),
// a refresh that moved only heartbeats judges no session; a move of a session's record judges that
// session alone, and a join the new session alone.
func TestARefreshThatMovesOnlyHeartbeatsRunsNoClause(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-acc-s", statesSeen), statesSession("ses-acc-t", statesSeen))
	setUpRosterAccess(t, rig, rosterAccessSetup{private: true, pairs: true})
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, inboxPerson(inboxReader), "r", rosterAll(true))
	rig.settled(t)

	for _, step := range []struct {
		name   string
		change func([]map[string]any) []map[string]any
		judged []string
	}{
		{"a heartbeat", sessionSet("ses-acc-t", "last_seen", statesSeen+90_000), nil},
		{"a state's move", sessionSet("ses-acc-t", "state", envoy.StateUnresponsive), []string{"ses-acc-t"}},
		{"a join", sessionsWith(statesSession("ses-acc-u", statesSeen)), []string{"ses-acc-u"}},
	} {
		if read := rig.refresh(t, step.change); read.marked != 1 {
			t.Fatalf("%s's refresh marked %d views, want R's", step.name, read.marked)
		}
		note := rig.agentsReads(t, 1)[0]
		if !slices.Equal(note.judged, step.judged) || note.clause != (len(step.judged) > 0) {
			t.Errorf("%s's read judged %v (a statement: %v), want %v", step.name, note.judged, note.clause, step.judged)
		}
	}
}

// A scoped view's query is the states read's, refused as that read refuses it, with the code and
// the message of its 400: more than 100 values, an empty id, a page past its bound, and a key it
// does not declare. A refused view starts nothing.
func TestAScopedAgentsViewPastTheStatesReadsLimitIsRefusedAsTheReadIs(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-limit-a", statesSeen))
	tooMany := url.Values{}
	for index := range 51 {
		tooMany.Add("id", fmt.Sprintf("ses-%d", index))
	}
	for index := range 50 {
		tooMany.Add("role", fmt.Sprintf("role-%d", index))
	}
	for name, query := range map[string]string{
		"101 values":         tooMany.Encode(),
		"an empty id":        "id=ses-limit-a&id=",
		"a page past bounds": "id=ses-limit-a&limit=101",
		"an undeclared key":  "id=ses-limit-a&project=TEST",
	} {
		conn := newFakeLiveConn()
		if rig.served.listHub.Subscribe(t.Context(), conn, aliceCookie, liveSubscribe("q", rosterScoped(query, false), "")) {
			t.Errorf("a view of %s was taken", name)
			continue
		}
		refusal, ok := conn.next(t, "the refusal of "+name).(LiveError)
		route := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents/states?"+query, nil, "alice")
		code, text := refusalOf(t, route)
		if route.Code != http.StatusBadRequest {
			t.Errorf("UNKNOWN: GET /api/v1/agents/states with %s answered %d, want 400", name, route.Code)
		}
		if !ok || refusal.Sub != "q" || refusal.Code != code || refusal.Message != text {
			t.Errorf("a view of %s is refused %+v, want the states read's %s %q", name, refusal, code, text)
		}
	}
	if got := listViewCount(rig.served.listHub); got != 0 {
		t.Errorf("the hub holds %d views, want none: a refused view starts nothing", got)
	}
}

// An agents view names query or all, either with or without seen, and nothing else: both, neither
// and seen alone are refused INVALID_FRAME, and so is any other member, by its name; a view that
// names its scope is served.
func TestAnAgentsViewNamesAQueryOrAllAndNothingElse(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-name-a", statesSeen))
	query, at, project, session, preset := "id=ses-name-a", "2026-01-01", "ACME", "ses-name-a", 7
	both := rosterAll(false)
	both.Query = &query
	for name, test := range map[string]struct {
		view   LiveView
		naming string
	}{
		"both query and all": {both, "not both"},
		"neither":            {LiveView{DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView}}, "or all"},
		"seen alone":         {LiveView{DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView}, Seen: json.RawMessage(`true`)}, "or all"},
		"a window":           {LiveView{DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView, Window: &DeliveryLiveWindow{Preset: &preset}}, All: json.RawMessage(`true`)}, "window"},
		"an at":              {LiveView{DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView, At: &at}, All: json.RawMessage(`true`)}, "at"},
		"a project":          {LiveView{DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView, Project: &project}, All: json.RawMessage(`true`)}, "project"},
		"an issue":           {LiveView{DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView, Issue: json.RawMessage(`"ACME-1"`)}, All: json.RawMessage(`true`)}, "issue"},
		"a session_id":       {LiveView{DeliveryLiveView: DeliveryLiveView{Kind: agentsLiveView}, All: json.RawMessage(`true`), SessionID: &session}, "session_id"},
	} {
		conn := newFakeLiveConn()
		if rig.served.listHub.Subscribe(t.Context(), conn, aliceCookie, liveSubscribe("v", test.view, "")) {
			t.Errorf("a view naming %s was taken", name)
			continue
		}
		if refusal, ok := conn.next(t, "the refusal of "+name).(LiveError); !ok || refusal.Code != "INVALID_FRAME" || !strings.Contains(refusal.Message, test.naming) {
			t.Errorf("a view naming %s is refused %+v, want INVALID_FRAME saying %q", name, refusal, test.naming)
		}
	}
	for name, view := range map[string]LiveView{"a query with seen": rosterScoped(query, true), "all with seen": rosterAll(true)} {
		if body := rosterBodyOf(t, rig.subscribe(t, newFakeLiveConn(), aliceCookie, "v", view).Body); !slices.Equal(body.ids(), []string{"ses-name-a"}) {
			t.Errorf("the view of %s holds %v, want ses-name-a", name, body.ids())
		}
	}
}

// An agents view is held to every member its frame names, whatever the member's value: one that
// names both query and all is refused though one of them is false or null, and so is one naming a
// member the kind does not read, by its name, and one with no usable scope. A member is
// matched as the frame's decode matches it, ignoring case, and seen is read by its value: a view
// naming seen false is served and holds no seen entry.
func TestAnAgentsViewFrameIsHeldToEveryMemberItNames(t *testing.T) {
	t.Parallel()
	listenerURL, _ := newFakeListener(t, nil, []map[string]any{statesSession("ses-frame-a", statesSeen)})
	rig := newLiveSocketRig(t, testServerOptions{envoyURL: listenerURL}, nil)
	for _, test := range []struct {
		name, view string
		naming     []string
	}{
		{"a login", `{"kind":"agents","all":true,"login":"other"}`, []string{"login"}},
		{"a query and all false", `{"kind":"agents","query":"id=ses-frame-a","all":false}`, []string{"query", "all"}},
		{"all and a null query", `{"kind":"agents","all":true,"query":null}`, []string{"query", "all"}},
		{"a Query and ALL false", `{"kind":"agents","Query":"id=ses-frame-a","ALL":false}`, []string{"query", "all"}},
		{"a null window", `{"kind":"agents","all":true,"window":null}`, []string{"window"}},
		{"all false alone", `{"kind":"agents","all":false}`, nil},
		{"a null query alone", `{"kind":"agents","query":null}`, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := rig.dialBuild(t, "dev", asUser("alice"))
			client.sendText(t, []byte(`{"type":"subscribe","sub":"v","view":`+test.view+`}`))
			refusal := client.refusal(t, "v", "INVALID_FRAME")
			for _, words := range test.naming {
				if !strings.Contains(refusal.Message, words) {
					t.Errorf("the refusal of %s says %q, which does not say %q", test.view, refusal.Message, words)
				}
			}
		})
	}
	for _, test := range []struct {
		name, view string
		seen       bool
	}{
		{"all with seen false", `{"kind":"agents","all":true,"seen":false}`, false},
		{"a Query with SEEN true", `{"kind":"agents","Query":"id=ses-frame-a","SEEN":true}`, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := rig.dialBuild(t, "dev", asUser("alice"))
			client.sendText(t, []byte(`{"type":"subscribe","sub":"v","view":`+test.view+`}`))
			body := rosterBodyOf(t, client.snapshot(t, "v").Body)
			if !slices.Equal(body.ids(), []string{"ses-frame-a"}) {
				t.Errorf("the view of %s holds %v, want ses-frame-a", test.view, body.ids())
			}
			if held := len(body.LastSeen) > 0; held != test.seen {
				t.Errorf("the view of %s holds the last_seen entries %v, want them held %t", test.view, body.LastSeen, test.seen)
			}
		})
	}
}

// The agents kind serves a credential without the person scope, as the agents reads do: the
// deployment's shared token and a personal token minted with no scope each get a snapshot.
func TestAnAgentsViewIsServedWithoutThePersonScope(t *testing.T) {
	t.Parallel()
	listenerURL, _ := newFakeListener(t, nil, []map[string]any{statesSession("ses-scope-less", statesSeen)})
	rig := newLiveSocketRig(t, testServerOptions{envoyURL: listenerURL}, nil)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "no-person", "scopes": []string{}}, "alice")
	requireStatus(t, "mint a token without the person scope", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted)
	if slices.Contains(token.Scopes, model.ScopePerson) {
		t.Fatalf("the token minted with no scopes holds %v", token.Scopes)
	}
	for name, header := range map[string]http.Header{
		"the shared token":                          withBearer("agent-token"),
		"a personal token without the person scope": withBearer(token.Token),
	} {
		t.Run(name, func(t *testing.T) {
			client := rig.dial(t, header)
			client.send(t, liveSubscribe("a", rosterAll(true), ""))
			if ids := rosterBodyOf(t, client.snapshot(t, "a").Body).ids(); !slices.Equal(ids, []string{"ses-scope-less"}) {
				t.Errorf("the view holds %v, want ses-scope-less", ids)
			}
		})
	}
}

// When the mark intake takes the relay's feed again, an event may have committed that no mark
// named, so each seen view reads every value of its rows again: an open ask that reached no mark
// (written with no event) moves the open_asks entry once the feed is taken again.
func TestTheMarkFeedTakenAgainReadsASeenViewWhole(t *testing.T) {
	t.Parallel()
	rig := newRosterViewRig(t, statesSession("ses-again-x", statesSeen))
	issue := createPlainIssue(t, rig.handler, "TEST")
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, aliceCookie, "s", rosterAll(true))
	rig.settled(t)

	seedExec(t, rig.database, "an open ask no event names", `insert into asks (issue_key, author, question, state) values ($1, $2::jsonb, 'Unmarked?', 'open')`,
		issue, `{"kind":"session","id":"ses-again-x"}`)
	relay := rig.served.eventRelay
	relay.mu.Lock()
	if generation := relay.generation; generation != nil {
		relay.endLocked(generation)
	}
	relay.mu.Unlock()
	testwait.Receive(t, "the mark intake to take the feed again", rig.taken)
	rig.passQuiet(t)
	delta := listDelta(t, conn, "s")
	if got := liveMapValues(t, delta, "open_asks"); !reflect.DeepEqual(got, map[string]any{"ses-again-x": float64(1)}) {
		t.Errorf("after the feed is taken again the view sends open_asks %v, want ses-again-x at 1", got)
	}
	if note := rig.agentsReads(t, 1)[0]; !slices.Equal(note.asks, []string{"ses-again-x"}) || !slices.Equal(note.judged, []string{"ses-again-x"}) {
		t.Errorf("the read after the feed is taken again read open_asks of %v and judged %v, want ses-again-x's both", note.asks, note.judged)
	}
}
