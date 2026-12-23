package api

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// GET /api/v1/agents writes its body from the roster's listing (agentsListing), and that body is,
// byte for byte, the one WriteJSON wrote for the []agentResponse the list built before the
// listing: the roster's sessions sorted stably newest heartbeat first, then by session id, each
// agentAnswerRow of its session and its kept counts. It holds for the listener's own answer, for
// rosters a listener's JSON cannot carry (nil lists, bytes that are not UTF-8), for a roster whose
// body is many times the list's 64 KiB writer, for each built as a literal with no listing, and
// for the empty roster. Each roster is listed twice with other counts held between the two, so
// the second list, served by the listing the first built, answers the counts agent_activity holds
// by then.
func TestAgentsListWritesWhatWriteJSONWroteForItsRowsOnEveryRoster(t *testing.T) {
	t.Parallel()
	everyCase, bulk := agentsListEveryCase(), agentsListBulk()
	first, second := agentsListActivity(everyCase, bulk)
	listenerURL, _ := sessionsListener(t, listenerAnswer(t, everyCase))
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL})
	// pastTheRun, so each roster stored below serves every list of it however slow the machine is.
	served.rosters.ttl = pastTheRun
	list := func() *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	}

	holdAgentActivity(t, database, first)
	listed := list()
	fetched := builtRouteRoster(served)
	if len(fetched.sessions) != len(everyCase) {
		t.Fatalf("the roster the listener's answer built holds %d sessions, want the %d it sent", len(fetched.sessions), len(everyCase))
	}
	requireAgentsListAnswered(t, listed, agentsListBeforeTheListing(fetched.sessions, first), "the listener's answer")
	holdAgentActivity(t, database, second)
	requireAgentsListAnswered(t, list(), agentsListBeforeTheListing(fetched.sessions, second), "the listener's answer, listed again")

	sent := fetched.sent
	for _, row := range []struct {
		what     string
		sessions []envoy.Session
		// holds is text each list of the roster must hold, so the roster still carries the cases
		// it is named for. encoding/json writes U+FFFD for each byte that is not UTF-8, and
		// escapes neither it nor DEL.
		holds []string
		// longerThan is the length in bytes each list of the roster must exceed.
		longerThan int
	}{
		{
			what: "a roster of every case of a row", sessions: everyCase,
			holds: []string{`\u003c`, `\u003e`, `\u0026`, `\u2028`, `\u2029`, "\ufffd", `\"`, `\\`, `\t`, `\u0001`, "\x7f",
				`"roles":null`, `"capabilities":[]`, `"layout"`, `"host":""`, `"last_activity":null`},
		},
		{what: "a roster of many times the list's 64 KiB writer", sessions: bulk, longerThan: 8 * 64 << 10},
		{what: "the empty roster", sessions: nil},
	} {
		for _, literal := range []bool{false, true} {
			what, roster := row.what, buildRouteRoster(row.sessions)
			if literal {
				what, roster = row.what+" built as a literal", routeRoster{answered: true, sessions: row.sessions}
			}
			sent = sent.Add(time.Second)
			served.storeRouteRoster(t.Context(), sent, roster)
			if kept := builtRouteRoster(served); !kept.sent.Equal(sent) {
				t.Fatalf("%s: the server holds the roster sent at %s, want the one stored at %s", what, kept.sent, sent)
			}
			fractions := map[int]bool{}
			for index, kept := range []map[string]agentActivity{first, second} {
				holdAgentActivity(t, database, kept)
				want := agentsListBeforeTheListing(row.sessions, kept)
				for _, text := range row.holds {
					if !strings.Contains(want.Body.String(), text) {
						t.Fatalf("%s: the list WriteJSON wrote holds no %q", what, text)
					}
				}
				if want.Body.Len() <= row.longerThan {
					t.Fatalf("%s: the list WriteJSON wrote is %d bytes, want more than %d", what, want.Body.Len(), row.longerThan)
				}
				for _, match := range agentsListTimes.FindAllStringSubmatch(want.Body.String(), -1) {
					fractions[len(match[1])] = true
				}
				requireAgentsListAnswered(t, list(), want, fmt.Sprintf("%s, list %d", what, index+1))
			}
			for length := range 7 {
				if len(row.sessions) > 0 && !fractions[length] {
					t.Fatalf("%s: the two lists WriteJSON wrote hold no time with a fraction of %d digits (0 for a whole second), want one of each length from 0 to 6: agentsListActivity's times no longer cover them", what, length)
				}
			}
		}
	}
}

// agentsListTimes matches each time a list's body holds in a row's last_activity, and captures the
// fraction of it: the digits after the "." RFC 3339 writes, with their trailing zeros trimmed,
// none for a whole second.
var agentsListTimes = regexp.MustCompile(`"last_activity":"[^".]*(?:\.([0-9]+))?Z"`)

// agentsListBeforeTheListing is GET /api/v1/agents' answer as the list wrote it before its listing
// (agentsListing), for the roster sessions and the counts kept holds: WriteJSON of the
// []agentResponse it built from a copy of the sessions, sorted stably newest heartbeat first, then
// by session id, each row agentAnswerRow of its session and the counts kept holds for it, none for
// a session kept names not.
func agentsListBeforeTheListing(sessions []envoy.Session, kept map[string]agentActivity) *httptest.ResponseRecorder {
	sorted := slices.Clone(sessions)
	sort.SliceStable(sorted, func(left, right int) bool {
		if sorted[left].LastSeen != sorted[right].LastSeen {
			return sorted[left].LastSeen > sorted[right].LastSeen
		}
		return sorted[left].SessionID < sorted[right].SessionID
	})
	rows := make([]agentResponse, 0, len(sorted))
	for _, session := range sorted {
		rows = append(rows, agentAnswerRow(session, kept[session.SessionID]))
	}
	answer := httptest.NewRecorder()
	WriteJSON(answer, http.StatusOK, rows)
	return answer
}

// requireAgentsListAnswered holds got, an answer of GET /api/v1/agents, to want's status, content
// type and body, byte for byte, naming the first byte at which the two bodies differ.
func requireAgentsListAnswered(t *testing.T, got, want *httptest.ResponseRecorder, what string) {
	t.Helper()
	if got.Code != want.Code || got.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
		t.Fatalf("%s: GET /api/v1/agents answered %d %q: %.500s, want %d %q", what,
			got.Code, got.Header().Get("Content-Type"), got.Body.String(), want.Code, want.Header().Get("Content-Type"))
	}
	answered, wrote := got.Body.Bytes(), want.Body.Bytes()
	if bytes.Equal(answered, wrote) {
		return
	}
	at := 0
	for at < min(len(answered), len(wrote)) && answered[at] == wrote[at] {
		at++
	}
	from := max(at-80, 0)
	t.Fatalf("%s: GET /api/v1/agents answered %d bytes and WriteJSON wrote %d, which differ from byte %d:\nanswered %q\n   wrote %q",
		what, len(answered), len(wrote), at, answered[from:min(at+80, len(answered))], wrote[from:min(at+80, len(wrote))])
}

// builtRouteRoster is the roster the server holds, the one its next read of a fresh stored answer
// serves.
func builtRouteRoster(served *server) routeRoster {
	served.rosters.mu.Lock()
	defer served.rosters.mu.Unlock()
	return served.rosters.built
}

// holdAgentActivity makes agent_activity hold the counts kept names and no other row.
func holdAgentActivity(t *testing.T, database *store.Store, kept map[string]agentActivity) {
	t.Helper()
	ids := make([]string, 0, len(kept))
	asks := make([]int, 0, len(kept))
	times := make([]*time.Time, 0, len(kept))
	for id, activity := range kept {
		ids = append(ids, id)
		asks = append(asks, activity.openAsks)
		times = append(times, activity.lastActivity)
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from agent_activity`); err != nil {
		t.Fatalf("empty agent_activity: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into agent_activity (session_id, open_asks, last_activity)
		select * from unnest($1::text[], $2::integer[], $3::timestamptz[])`, ids, asks, times); err != nil {
		t.Fatalf("hold %d rows of agent_activity: %v", len(kept), err)
	}
}

// agentsListActivity is two sets of kept counts for the sessions of rosters and for one session
// none of them lists. Of the session ids in byte order, the first set holds no row for every third
// one, a count with no activity for the next, and a count, zero for some, with a time for the one
// after; the second set moves each id one step on. So each set holds every kind of row, each
// session holds a row in one set at least, and a second list of a roster answers other counts
// than its first. The times, in the order the ids hand them out, are each a second after the one
// before, and a part of a second that cycles through every fraction length RFC 3339 trims to, a
// whole second among them, so that each roster's two lists hold a time of each length
// (TestAgentsListWritesWhatWriteJSONWroteForItsRowsOnEveryRoster holds them to it).
func agentsListActivity(rosters ...[]envoy.Session) (first, second map[string]agentActivity) {
	ids := []string{"ses-listed-nowhere"}
	for _, roster := range rosters {
		for _, session := range roster {
			ids = append(ids, session.SessionID)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	// The times are written in a zone of their own and read back in UTC. Their fractions are
	// 0, .1, .12, .123, .1234, .12345 and .123456 of a second, as microseconds.
	zone := time.FixedZone("UTC+2", 2*60*60)
	fractions := [...]time.Duration{0, 100_000, 120_000, 123_000, 123_400, 123_450, 123_456}
	step := 0
	at := func() *time.Time {
		at := time.Date(2026, 12, 4, 11, 0, 0, 0, zone).
			Add(time.Duration(step)*time.Second + fractions[step%len(fractions)]*time.Microsecond)
		step++
		return &at
	}
	first, second = map[string]agentActivity{}, map[string]agentActivity{}
	for index, id := range ids {
		switch index % 3 {
		case 0:
			second[id] = agentActivity{openAsks: index%5 + 1}
		case 1:
			first[id] = agentActivity{openAsks: index%5 + 1}
			second[id] = agentActivity{openAsks: index % 4, lastActivity: at()}
		default:
			first[id] = agentActivity{openAsks: index % 4, lastActivity: at()}
		}
	}
	return first, second
}

// agentsListEveryCase is a roster that holds each case a row's bytes turn on: HTML characters,
// U+2028 and U+2029, bytes that are not UTF-8, quotes, backslashes and control characters in
// string fields; a tmux place with its layout, one without, and none; nil and empty roles and
// capabilities; an empty host, with and without a machine_id; one session listed three times, two
// of them with one heartbeat; and heartbeats that tie, which the session id orders byte for byte
// against the listener's order.
func agentsListEveryCase() []envoy.Session {
	place := &listenerwire.TmuxPlace{
		Socket: "/tmp/tmux-1000/<default>", ServerPID: "4242", SessionName: `work "&" play`, WindowID: "@3",
		WindowIndex: 2, WindowName: "edit\u2028view", PaneID: "%7", PaneIndex: 1, Layout: "b25d,80x24,0,0{40x24,0,0,7}", Zoomed: true,
	}
	unlaid := &listenerwire.TmuxPlace{Socket: `C:\tmux\`, ServerPID: "17", SessionName: "half \xc3 rune", WindowID: "@0", PaneID: "%0"}
	return []envoy.Session{
		{
			SessionID: "ses-controls", Title: "tab\tline\nfeed\rreturn\x01\x1f\x7f", Dir: "/w/é 🚀", MachineID: "box-c", Host: "host-c",
			Roles: []string{}, Capabilities: []string{}, LastSeen: 0, State: envoy.StateStopped,
		},
		{
			SessionID: "ses-tie-c", Title: "third of the tie by id", MachineID: "box-t", Host: "host-t",
			Roles: []string{"sre"}, Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive,
		},
		{
			SessionID: "ses-dup", Title: "the listener's first entry", MachineID: "box-d", Host: "host-d1",
			Roles: []string{}, Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive,
		},
		{
			SessionID: "ses-html", Title: "<b>bold</b> & <script>x</script>", Dir: "/w/a&b", MachineID: "box-a", Host: "host-<a>",
			TmuxPlace: place, Roles: []string{"planner", "<sre>"}, Capabilities: []string{"btw", "a&b"}, LastSeen: 300, State: envoy.StateLive,
		},
		{
			SessionID: "ses-tie-a", Title: "second of the tie by id", MachineID: "box-t", Host: "",
			Roles: []string{}, Capabilities: []string{"btw"}, LastSeen: 100, State: envoy.StateUnresponsive,
		},
		{
			SessionID: "ses-separators", Title: "line\u2028paragraph\u2029end", Dir: "/w/\u2029", MachineID: "box-s",
			LastSeen: 300, State: envoy.StateUnresponsive,
		},
		{
			SessionID: "ses-dup", Title: "the listener's second entry", MachineID: "box-d", Host: "host-d2",
			Roles: []string{"reviewer"}, Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive,
		},
		{
			SessionID: "ses-invalid", Title: "not \xff\xfe UTF-8", Dir: "/w/\xed\xa0\x80", MachineID: "box-\xff",
			TmuxPlace: unlaid, Roles: []string{"\xffrole"}, Capabilities: []string{}, LastSeen: 200, State: "live\xff",
		},
		{
			SessionID: `ses-"quoted"\path`, Title: `say "hi" \n is no newline\`, Dir: `C:\work\"dir"\`,
			Roles: []string{}, Capabilities: []string{`"cap"`, `\`}, LastSeen: 200, State: envoy.StateLive,
		},
		{
			SessionID: "ses-tie-B", Title: "first of the tie by id, byte for byte", MachineID: "box-t", Host: "host-t",
			Capabilities: []string{}, LastSeen: 100, State: envoy.StateLive,
		},
		{
			SessionID: "ses-dup", Title: "a newer entry", MachineID: "box-d",
			Roles: []string{}, Capabilities: []string{}, LastSeen: 400, State: envoy.StateLive,
		},
		{
			SessionID: "ses-before-the-epoch", Title: "a heartbeat before 1970", MachineID: "box-n", Host: "host-n",
			LastSeen: -5, State: envoy.StateLive,
		},
	}
}

// agentsListBulk is a roster of 1,500 sessions whose list is many times the 64 KiB the list
// writes at a time, so its rows and counts fall across the writer's flushes: titles of every
// length to 200 bytes holding characters JSON escapes, heartbeats that tie in 37 values, every
// 50th session listed again under the id of the one before it, every third with a tmux place,
// every fourth with nil roles and every fifth with no host.
func agentsListBulk() []envoy.Session {
	place := &listenerwire.TmuxPlace{
		Socket: "/tmp/tmux-1000/default", ServerPID: "99", SessionName: "bulk", WindowID: "@1",
		WindowIndex: 1, WindowName: "w", PaneID: "%1", Layout: "c0de,80x24,0,0,1",
	}
	sessions := make([]envoy.Session, 0, 1500)
	for index := range 1500 {
		id := index
		if index%50 == 49 {
			id = index - 1
		}
		session := envoy.Session{
			SessionID: fmt.Sprintf("ses-bulk-%04d", id), Title: fmt.Sprintf(`bulk <%d> & "%d" `, index, index) + strings.Repeat("x", index%200),
			Dir: "/work/bulk", MachineID: fmt.Sprintf("box-%d", index%9), Host: fmt.Sprintf("host-%d", index%7),
			Roles: []string{"worker"}, Capabilities: []string{"btw"}, LastSeen: int64(index % 37), State: envoy.StateLive,
		}
		if index%3 == 0 {
			session.TmuxPlace = place
		}
		if index%4 == 0 {
			session.Roles = nil
		}
		if index%5 == 0 {
			session.Host = ""
		}
		sessions = append(sessions, session)
	}
	return sessions
}
