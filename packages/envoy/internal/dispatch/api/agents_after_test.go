// agents_after_test.go holds the check c-agents-after:
// GET /api/v2/agents is a log on the session id. It answers the listener's sessions in the order of
// their session id, takes after and before, session ids, and answers only the sessions whose id
// sorts after the one and before the other, in byte order, with total the count of the sessions
// that positions select, so a reader that pages the whole list by after reads each session that
// stood through its read once, whatever joins or leaves before the position between two pages.
// GET /api/v1/agents answers as it did: the newest heartbeat first, then by session id.
package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// agentsListener is the stand-in for Envoy's listener that holds sessions: GET /v1/sessions answers
// the sessions it holds now, so a session joins or leaves between two reads of the agents list.
// The server under test reads it on every request (Deps.ListenerRosterUncached), as an end-to-end
// process does, so no stored copy of an earlier answer stands in for the listener's present one.
type agentsListener struct {
	mu       sync.Mutex
	sessions map[string]int
}

// newAgentsListener starts a listener that holds each session of heartbeats, by id, the larger
// heartbeat the later, and the server that reads it. The listener keeps the map and join and leave
// change it, so a test that reads a table another test reads passes a maps.Clone of it.
func newAgentsListener(t *testing.T, heartbeats map[string]int) (*agentsListener, http.Handler) {
	t.Helper()
	listener := &agentsListener{sessions: heartbeats}
	stand := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		listener.mu.Lock()
		defer listener.mu.Unlock()
		entries := make([]string, 0, len(listener.sessions))
		for id, heartbeat := range listener.sessions {
			entries = append(entries, fmt.Sprintf(`{"session_id":%q,"title":"worker","last_seen":%d}`, id, heartbeat))
		}
		_, _ = w.Write([]byte("[" + strings.Join(entries, ",") + "]"))
	}))
	t.Cleanup(stand.Close)
	database := storetest.Open(t)
	mux := http.NewServeMux()
	served := register(mux, t.Context(), Deps{
		Store:                  database,
		Identity:               headerIdentity(database),
		AgentTokens:            sharedAgentTokens(t, "agent-token"),
		Envoy:                  envoy.New(stand.URL),
		ListenerRosterUncached: true,
	})
	t.Cleanup(func() { waitBackgroundOf(t, served) })
	return listener, mux
}

// join puts the session id in the listener's list, with heartbeat.
func (l *agentsListener) join(id string, heartbeat int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessions[id] = heartbeat
}

// leave takes the session id out of the listener's list.
func (l *agentsListener) leave(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.sessions, id)
}

// agentsRead is one read of GET /api/v2/agents: its status, the session ids of its items in the
// order the answer holds them, and the envelope's counts.
type agentsRead struct {
	status        int
	ids           []string
	total         int
	limit, offset int
	body          string
	order         string
}

// readAgentsV2 reads GET /api/v2/agents with query as alice.
func readAgentsV2(t *testing.T, handler http.Handler, query string) agentsRead {
	t.Helper()
	target := "/api/v2/agents"
	if query != "" {
		target += "?" + query
	}
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	read := agentsRead{
		status: response.Code,
		body:   response.Body.String(),
		order:  response.Header().Get("Dispatch-Agents-Order"),
	}
	if response.Code != http.StatusOK {
		return read
	}
	var answer struct {
		Items []struct {
			SessionID string `json:"session_id"`
		} `json:"items"`
		Total  int `json:"total"`
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("GET %s: decode %s: %v", target, response.Body.String(), err)
	}
	if answer.Items == nil {
		t.Fatalf("GET %s: items is not an array: %s", target, response.Body.String())
	}
	for _, item := range answer.Items {
		read.ids = append(read.ids, item.SessionID)
	}
	read.total, read.limit, read.offset = answer.Total, answer.Limit, answer.Offset
	return read
}

// requireAgents fails t unless read is a 200 holding exactly ids in order, of total sessions.
func requireAgents(t *testing.T, what string, read agentsRead, total int, ids ...string) {
	t.Helper()
	if read.status != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, read.status, read.body)
	}
	if !slices.Equal(read.ids, ids) || read.total != total {
		t.Errorf("%s answers %v with total %d, want %v with total %d", what, read.ids, read.total, ids, total)
	}
}

// agentsHeartbeats are six sessions whose heartbeat order (the newest first: s-e, s-b, s-f, s-a,
// s-d, s-c) is not the order of their ids.
var agentsHeartbeats = map[string]int{"s-a": 300, "s-b": 500, "s-c": 100, "s-d": 200, "s-e": 600, "s-f": 400}

// GET /api/v2/agents answers its sessions in the order of their session id, whatever their
// heartbeats, and GET /api/v1/agents answers them as before: the newest heartbeat first, then by
// session id, on the same listener's list.
func TestAgentsV2AnswersTheSessionsInTheOrderOfTheirSessionID(t *testing.T) {
	t.Parallel()
	_, handler := newAgentsListener(t, maps.Clone(agentsHeartbeats))
	requireAgents(t, "GET /api/v2/agents", readAgentsV2(t, handler, ""), 6, "s-a", "s-b", "s-c", "s-d", "s-e", "s-f")
	if v1 := agentIDs(t, handler); !slices.Equal(v1, []string{"s-e", "s-b", "s-f", "s-a", "s-d", "s-c"}) {
		t.Errorf("GET /api/v1/agents answers %v, want the newest heartbeat first, as before: [s-e s-b s-f s-a s-d s-c]", v1)
	}
	// Two sessions of one heartbeat keep v1's order by id, and v2 has no heartbeat to look at.
	tied, tiedHandler := newAgentsListener(t, map[string]int{"s-b": 100, "s-a": 100, "s-c": 200})
	requireAgents(t, "GET /api/v2/agents of two sessions of one heartbeat", readAgentsV2(t, tiedHandler, ""), 3, "s-a", "s-b", "s-c")
	tied.join("s-0", 1)
	requireAgents(t, "GET /api/v2/agents once a session of the oldest heartbeat joined", readAgentsV2(t, tiedHandler, ""), 4, "s-0", "s-a", "s-b", "s-c")
}

func TestAgentsV2MarksSessionIDOrderOnEveryPage(t *testing.T) {
	t.Parallel()
	_, handler := newAgentsListener(t, maps.Clone(agentsHeartbeats))
	for _, row := range []struct {
		query string
		total int
		ids   []string
	}{
		{"limit=2", 6, []string{"s-a", "s-b"}},
		{"limit=2&offset=2", 6, []string{"s-c", "s-d"}},
		{"limit=2&after=s-b&offset=0", 4, []string{"s-c", "s-d"}},
		{"limit=2&after=s-e&offset=0", 1, []string{"s-f"}},
		{"limit=2&after=s-f&offset=0", 0, nil},
	} {
		t.Run(row.query, func(t *testing.T) {
			read := readAgentsV2(t, handler, row.query)
			requireAgents(t, row.query, read, row.total, row.ids...)
			if read.order != "session_id" {
				t.Errorf("Dispatch-Agents-Order = %q, want session_id", read.order)
			}
		})
	}
	legacy := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	if legacy.Code != http.StatusOK || legacy.Header().Get("Dispatch-Agents-Order") != "" {
		t.Errorf("GET /api/v1/agents: status=%d headers=%v, want 200 without Dispatch-Agents-Order", legacy.Code, legacy.Header())
	}
}

func TestOpenAPIV2DeclaresAgentSessionIDOrderHeader(t *testing.T) {
	t.Parallel()
	var document map[string]any
	if err := json.Unmarshal(renderOpenAPI(t, apiV2), &document); err != nil {
		t.Fatal(err)
	}
	schema := openAPIAt(document, "paths", "/api/v2/agents", "get", "responses", "200",
		"headers", "Dispatch-Agents-Order", "schema")
	if schema["type"] != "string" {
		t.Errorf("GET /api/v2/agents OpenAPI header schema = %v, want type string", schema)
	}
}

// after keeps the sessions whose id sorts after it, and total counts them: a page by limit and
// offset of that position answers its slice, and a position past the last session answers 200 with
// no item. An after that names no session (one that left, or none ever) is a position all the
// same, and an empty after is the position before every id.
func TestAgentsV2AfterKeepsTheSessionsWhoseIDSortsAfterIt(t *testing.T) {
	t.Parallel()
	_, handler := newAgentsListener(t, maps.Clone(agentsHeartbeats))
	for _, row := range []struct {
		name, query string
		total       int
		ids         []string
	}{
		{"after a session", "after=s-c", 3, []string{"s-d", "s-e", "s-f"}},
		{"after a session, a first page", "after=s-c&limit=2", 3, []string{"s-d", "s-e"}},
		{"after a session, a second page", "after=s-c&limit=2&offset=2", 3, []string{"s-f"}},
		{"after the last session", "after=s-f", 0, nil},
		{"after the first session", "after=s-a", 5, []string{"s-b", "s-c", "s-d", "s-e", "s-f"}},
		{"after an id no session holds, between two", "after=s-cc", 3, []string{"s-d", "s-e", "s-f"}},
		{"after an id before every session", "after=a", 6, []string{"s-a", "s-b", "s-c", "s-d", "s-e", "s-f"}},
		{"after an id past every session", "after=zzz", 0, nil},
		{"after nothing", "after=", 6, []string{"s-a", "s-b", "s-c", "s-d", "s-e", "s-f"}},
		{"after an id with a space, escaped", "after=" + url.QueryEscape("s-b "), 4, []string{"s-c", "s-d", "s-e", "s-f"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireAgents(t, "GET /api/v2/agents?"+row.query, readAgentsV2(t, handler, row.query), row.total, row.ids...)
		})
	}
	if first := readAgentsV2(t, handler, "after=s-c&limit=2&offset=2"); first.limit != 2 || first.offset != 2 {
		t.Errorf("the envelope names limit %d and offset %d, want the 2 and 2 the request sent", first.limit, first.offset)
	}
}

// before keeps the sessions whose id sorts before it, in byte order, and total counts them. The
// log has one order, the session id's, so a before alone reads from the first session up and
// never down from the before, and a page by limit and offset of that position answers its slice
// from the first. As an after, a before names no session in particular: an id that has left, or
// none ever held, is a position all the same, and an empty before keeps every session. With an
// after it is a window, the sessions whose id sorts after the one and before the other, and a
// window whose after is not below its before holds none.
func TestAgentsV2BeforeKeepsTheSessionsWhoseIDSortsBeforeIt(t *testing.T) {
	t.Parallel()
	_, handler := newAgentsListener(t, maps.Clone(agentsHeartbeats))
	all := []string{"s-a", "s-b", "s-c", "s-d", "s-e", "s-f"}
	for _, row := range []struct {
		name, query string
		total       int
		ids         []string
	}{
		{"before a session", "before=s-d", 3, []string{"s-a", "s-b", "s-c"}},
		{"before a session, a first page", "before=s-d&limit=2", 3, []string{"s-a", "s-b"}},
		{"before a session, a second page", "before=s-d&limit=2&offset=2", 3, []string{"s-c"}},
		{"before the first session", "before=s-a", 0, nil},
		{"before the last session", "before=s-f", 5, []string{"s-a", "s-b", "s-c", "s-d", "s-e"}},
		{"before an id no session holds, between two", "before=s-cc", 3, []string{"s-a", "s-b", "s-c"}},
		{"before an id before every session", "before=a", 0, nil},
		{"before an id past every session", "before=zzz", 6, all},
		{"before nothing", "before=", 6, all},
		{"before an id with a space, escaped", "before=" + url.QueryEscape("s-b "), 2, []string{"s-a", "s-b"}},
		{"after and before, a window", "after=s-a&before=s-e", 3, []string{"s-b", "s-c", "s-d"}},
		{"after and before, a window's first page", "after=s-a&before=s-f&limit=2", 4, []string{"s-b", "s-c"}},
		{"after and before, a window's second page", "after=s-a&before=s-f&limit=2&offset=2", 4, []string{"s-d", "s-e"}},
		{"after and before that name no session", "after=s-aa&before=s-dd", 3, []string{"s-b", "s-c", "s-d"}},
		{"after and before one id", "after=s-c&before=s-c", 0, nil},
		{"after and before next to each other", "after=s-c&before=s-d", 0, nil},
		{"after above before", "after=s-e&before=s-b", 0, nil},
		{"after and an empty before", "after=s-c&before=", 3, []string{"s-d", "s-e", "s-f"}},
		{"an empty after and before", "after=&before=s-c", 2, []string{"s-a", "s-b"}},
		{"an empty after and an empty before", "after=&before=", 6, all},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireAgents(t, "GET /api/v2/agents?"+row.query, readAgentsV2(t, handler, row.query), row.total, row.ids...)
		})
	}
	if first := readAgentsV2(t, handler, "before=s-d&limit=2&offset=2"); first.limit != 2 || first.offset != 2 {
		t.Errorf("the envelope names limit %d and offset %d, want the 2 and 2 the request sent", first.limit, first.offset)
	}
	for _, row := range []struct{ query, code string }{
		{"limit=0&before=s-d", "INVALID_LIMIT"},
		{"limit=201&before=s-d", "INVALID_LIMIT"},
		{"limit=0&after=s-a&before=s-d", "INVALID_LIMIT"},
		{"offset=-1&before=s-d", "INVALID_OFFSET"},
	} {
		read := readAgentsV2(t, handler, row.query)
		var refusal refusalAnswer
		_ = json.Unmarshal([]byte(read.body), &refusal)
		if read.status != http.StatusBadRequest || refusal.Code != row.code {
			t.Errorf("GET /api/v2/agents?%s answers %d %s, want 400 %s", row.query, read.status, read.body, row.code)
		}
	}

	// A window holds the sessions between its two ids whatever joins or leaves outside it, which
	// is what lets a reader page a window by offset.
	listener, windowed := newAgentsListener(t, maps.Clone(agentsHeartbeats))
	requireAgents(t, "the window before a session joins and one leaves", readAgentsV2(t, windowed, "after=s-a&before=s-e"), 3, "s-b", "s-c", "s-d")
	listener.join("s-0", 1)
	listener.leave("s-f")
	requireAgents(t, "the window once a session below it joined and one above it left", readAgentsV2(t, windowed, "after=s-a&before=s-e"), 3, "s-b", "s-c", "s-d")
	listener.join("s-cc", 1)
	requireAgents(t, "the window once a session joined inside it", readAgentsV2(t, windowed, "after=s-a&before=s-e"), 4, "s-b", "s-c", "s-cc", "s-d")
}

// A read of the whole list by after, a page at a time, with offset 0 and the last session id it
// holds as the next after, reads each session that stood through the read exactly once, though
// sessions join and leave at places before its position between the pages: nothing the read has
// passed moves a session of the next page. A read by offset over the same list, with one session
// leaving before its position, skips a session, which is why the list is a log.
func TestAReadOfTheAgentsByAfterReadsEachSessionThatStoodThroughItOnce(t *testing.T) {
	t.Parallel()
	heartbeats := map[string]int{}
	for index := 1; index <= 9; index++ {
		heartbeats[fmt.Sprintf("s-%02d", index)] = 1000 - index*7%11
	}
	listener, handler := newAgentsListener(t, maps.Clone(heartbeats))
	standing := []string{"s-03", "s-04", "s-05", "s-06", "s-07", "s-08", "s-09"}

	var read []string
	after := ""
	for page := 1; ; page++ {
		// Between two pages, before the position: a session that joins, and one that leaves.
		switch page {
		case 2:
			listener.join("s-00", 5)
			listener.leave("s-01")
		case 3:
			listener.leave("s-02")
			listener.join("s-035", 6)
		}
		query := "limit=2&offset=0"
		if after != "" {
			query += "&after=" + url.QueryEscape(after)
		}
		answer := readAgentsV2(t, handler, query)
		if answer.status != http.StatusOK {
			t.Fatalf("page %d (%s): status=%d body=%s", page, query, answer.status, answer.body)
		}
		if answer.order != "session_id" {
			t.Errorf("page %d (%s): Dispatch-Agents-Order = %q, want session_id", page, query, answer.order)
		}
		read = append(read, answer.ids...)
		if len(answer.ids) < 2 {
			break
		}
		after = answer.ids[len(answer.ids)-1]
		if page > 10 {
			t.Fatalf("the read has not ended after %d pages: %v", page, read)
		}
	}
	for _, id := range standing {
		if count := strings.Count(strings.Join(read, " ")+" ", id+" "); count != 1 {
			t.Errorf("the read of the agents by after read %s %d times, want once: %v", id, count, read)
		}
	}
	if !slices.IsSorted(read) {
		t.Errorf("the read of the agents by after is not in the order of the session id, so a page came back out of its position: %v", read)
	}

	// The same churn under a read by offset: s-01 leaves before the position of the first page.
	offsetListener, offsetHandler := newAgentsListener(t, maps.Clone(heartbeats))
	first := readAgentsV2(t, offsetHandler, "limit=2&offset=0")
	requireAgents(t, "the first page by offset", first, 9, "s-01", "s-02")
	offsetListener.leave("s-01")
	second := readAgentsV2(t, offsetHandler, "limit=2&offset=2")
	if slices.Contains(second.ids, "s-03") {
		t.Errorf("the second page by offset holds s-03 after s-01 left: %v, so this case does not show the skip that by after cannot make", second.ids)
	}
}

// limit keeps the bounds the list had: 1 to 200, 50 where none is sent, and a limit of 0 or 201 is
// 400 INVALID_LIMIT, with after as without it; an offset below 0 is 400 INVALID_OFFSET.
func TestAgentsV2PageBounds(t *testing.T) {
	t.Parallel()
	heartbeats := map[string]int{}
	for index := range 205 {
		heartbeats[fmt.Sprintf("s-%03d", index)] = index
	}
	_, handler := newAgentsListener(t, heartbeats)
	for _, row := range []struct{ query, code string }{
		{"limit=0", "INVALID_LIMIT"},
		{"limit=201", "INVALID_LIMIT"},
		{"limit=0&after=s-010", "INVALID_LIMIT"},
		{"limit=201&after=s-010", "INVALID_LIMIT"},
		{"offset=-1", "INVALID_OFFSET"},
	} {
		read := readAgentsV2(t, handler, row.query)
		var refusal refusalAnswer
		_ = json.Unmarshal([]byte(read.body), &refusal)
		if read.status != http.StatusBadRequest || refusal.Code != row.code {
			t.Errorf("GET /api/v2/agents?%s answers %d %s, want 400 %s", row.query, read.status, read.body, row.code)
		}
	}
	if read := readAgentsV2(t, handler, ""); read.status != http.StatusOK || len(read.ids) != 50 || read.total != 205 || read.limit != 50 {
		t.Errorf("GET /api/v2/agents with no limit answers %d items, total %d, limit %d (status %d), want 50 of 205 at limit 50", len(read.ids), read.total, read.limit, read.status)
	}
	if read := readAgentsV2(t, handler, "limit=200"); read.status != http.StatusOK || len(read.ids) != 200 || read.total != 205 {
		t.Errorf("GET /api/v2/agents?limit=200 answers %d items, total %d (status %d), want 200 of 205", len(read.ids), read.total, read.status)
	}
	if read := readAgentsV2(t, handler, "limit=200&after=s-009"); read.status != http.StatusOK || len(read.ids) != 195 || read.total != 195 || read.ids[0] != "s-010" {
		t.Errorf("GET /api/v2/agents?limit=200&after=s-009 answers %d items from %v, total %d (status %d), want 195 from s-010 of 195", len(read.ids), read.ids[:min(1, len(read.ids))], read.total, read.status)
	}
}
