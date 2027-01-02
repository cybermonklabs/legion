package claude

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi/mod"
)

type heard struct {
	mu     sync.Mutex
	events []mod.Event
}

func hear(sink *Sink) *heard {
	h := &heard{}
	sink.link.observe(func(event mod.Event) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.events = append(h.events, event)
	})
	return h
}

func (h *heard) kinds() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	kinds := make([]string, 0, len(h.events))
	for _, event := range h.events {
		kinds = append(kinds, string(event.Kind))
	}
	return strings.Join(kinds, ",")
}

func TestHealthNamesTheLinkAndTheTerminalsCurrentSession(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	path := sink.SocketPath()
	if path != term.socket("session-x") {
		t.Fatalf("socket %q, want %q", path, term.socket("session-x"))
	}
	if got := health(t, path); got.Link != mod.HealthMarker || got.SessionID != "session-x" {
		t.Fatalf("health %+v", got)
	}
	term.goesTo("session-y")
	if got := health(t, path); got.SessionID != "session-y" {
		t.Fatalf("health after the terminal moved names %q, want session-y", got.SessionID)
	}
	if err := os.Remove(term.handoff); err != nil {
		t.Fatal(err)
	}
	got := ask(t, path, http.MethodGet, mod.RouteHealth, nil, nil, time.Second)
	if string(got.body) != `{"link":"claude-envoy-mod"}` {
		t.Fatalf("health with no handoff file = %s", got.body)
	}
}

func TestTheLinkRefusesUnknownRoutesAndBadBodies(t *testing.T) {
	term := newTerminal(t, "session-x")
	path := term.start("session-x").SocketPath()
	anonymous := newMod(t, "", path)
	for _, tc := range []struct {
		name, method, route string
		body                []byte
		status              int
		want                string
	}{
		{"unknown route", http.MethodPost, "/nothing", []byte("{}"), 404, `{"error":"no route POST /nothing"}`},
		{"events by GET", http.MethodGet, mod.RouteEvents, nil, 404, `{"error":"no route GET /events"}`},
		{"not JSON", http.MethodPost, mod.RouteEvents, []byte("{"), 400, `{"error":"the body is not JSON"}`},
		{"no events", http.MethodPost, mod.RouteEvents, []byte(`{"events":{}}`), 400, `{"error":"the body carries no events"}`},
		{"no results", http.MethodPost, mod.RouteResults, []byte(`{}`), 400, `{"error":"the body carries no results"}`},
		{"no row", http.MethodPost, mod.RouteRowAttribution, []byte(`{"token":"t","door":"note","phase":"after-write"}`), 400, `{"error":"the body names no row"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ask(t, path, tc.method, tc.route, nil, tc.body, time.Second)
			if got.status != tc.status || string(got.body) != tc.want {
				t.Fatalf("%s %s = %d %s, want %d %s", tc.method, tc.route, got.status, got.body, tc.status, tc.want)
			}
		})
	}
	if got := anonymous.post(mod.RouteEvents, []byte(""), nil); got.status != 400 {
		t.Fatalf("an empty events body = %d %s, want 400", got.status, got.body)
	}
}

func TestAnEventsPostIsCappedInJavaScriptCharacters(t *testing.T) {
	term := newTerminal(t, "session-x")
	path := term.start("session-x").SocketPath()
	header := http.Header{"Content-Type": {"application/json"}}
	shell := `{"events":[{"kind":"turn-start","turnId":""}]}`
	fill := func(unit string, units, chars int) []byte {
		return []byte(strings.Replace(shell, `""`, `"`+strings.Repeat(unit, (mod.PostCharsMax-len(shell)+chars)/units)+`"`, 1))
	}
	for _, tc := range []struct {
		name   string
		body   []byte
		status int
	}{
		{"ASCII at the cap", fill("a", 1, 0), 200},
		{"ASCII over the cap", fill("a", 1, 1), 413},
		{"three-byte characters at the cap", fill("€", 1, 0), 200},
		{"four-byte characters over the cap", fill("😀", 2, 2), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ask(t, path, http.MethodPost, mod.RouteEvents, header, tc.body, time.Minute); got.status != tc.status {
				t.Fatalf("a post of %d bytes = %d %s, want %d", len(tc.body), got.status, got.body, tc.status)
			}
		})
	}
}

func TestAModMustNameItsSessionAndASecondModIsRefused(t *testing.T) {
	term := newTerminal(t, "session-x")
	path := term.start("session-x").SocketPath()
	first, second := newMod(t, "mod-a", path), newMod(t, "mod-b", path)
	if got := first.events(mod.Event{Kind: mod.EventTurnStart, TurnID: "t1"}); got.status != mod.StatusUnnamed {
		t.Fatalf("events before hello = %d %s, want %d", got.status, got.body, mod.StatusUnnamed)
	}
	if got, _ := first.poll(); got.status != mod.StatusUnnamed {
		t.Fatalf("a poll before hello = %d %s, want %d", got.status, got.body, mod.StatusUnnamed)
	}
	if got := first.hello("session-x"); got.status != http.StatusOK || string(got.body) != `{"ok":true}` {
		t.Fatalf("hello = %d %s", got.status, got.body)
	}
	if got := second.hello("session-x"); got.status != mod.StatusTaken || string(got.body) != `{"error":"this link does not serve this mod"}` {
		t.Fatalf("a second mod's hello = %d %s, want %d", got.status, got.body, mod.StatusTaken)
	}
	if got, _ := second.poll(); got.status != mod.StatusTaken {
		t.Fatalf("a second mod's poll = %d %s, want %d", got.status, got.body, mod.StatusTaken)
	}
}

func TestAnEventsBatchIsTakenOnceAndARepeatAnswersOKWithoutReplay(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	events := hear(sink)
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	a.events(mod.Event{Kind: mod.EventTurnStart, TurnID: "t1"})
	if got := a.batch(2, mod.Event{Kind: mod.EventTurnStart, TurnID: "t1"}); got.status != 200 || string(got.body) != `{"ok":true}` {
		t.Fatalf("a repeat of batch 2 = %d %s", got.status, got.body)
	}
	if got := a.batch(1, mod.Event{Kind: mod.EventTurnStart, TurnID: "t0"}); got.status != 200 {
		t.Fatalf("a repeat of batch 1 = %d %s", got.status, got.body)
	}
	unnumbered := mod.EventsBody{Events: []mod.Event{{Kind: mod.EventTurnComplete, TurnID: "t1"}}}
	for range 2 {
		if got := a.post(mod.RouteEvents, unnumbered, nil); got.status != 200 {
			t.Fatalf("an unnumbered batch = %d %s", got.status, got.body)
		}
	}
	a.events(mod.Event{Kind: mod.EventSessionID, SessionID: "session-x"})
	if got, want := events.kinds(), "hello,turn-start,turn-complete,turn-complete"; got != want {
		t.Fatalf("the link heard %s, want %s", got, want)
	}
}

func TestAnEventsRepeatAfterTheHolderIsReplacedAnswersOKBeforeTheHolderCheck(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	events := hear(sink)
	a, b := newMod(t, "mod-a", sink.SocketPath()), newMod(t, "mod-b", sink.SocketPath())
	a.hello("session-x")
	a.events(mod.Event{Kind: mod.EventTurnStart, TurnID: "t1"})
	eventually(t, "a second mod taking the link of a mod gone for two looks", 20*testHold, func() bool {
		return b.hello("session-x").status == http.StatusOK
	})
	if got := a.batch(2, mod.Event{Kind: mod.EventTurnStart, TurnID: "t1"}); got.status != 200 || string(got.body) != `{"ok":true}` {
		t.Fatalf("the replaced mod's repeat of its batch 2 = %d %s, want 200 {\"ok\":true}", got.status, got.body)
	}
	if got := a.batch(3, mod.Event{Kind: mod.EventTurnComplete, TurnID: "t1"}); got.status != mod.StatusTaken {
		t.Fatalf("the replaced mod's new batch = %d %s, want %d", got.status, got.body, mod.StatusTaken)
	}
	if got, want := events.kinds(), "hello,turn-start,hello"; got != want {
		t.Fatalf("the link heard %s, want %s", got, want)
	}
}

func TestARepeatedPollReplaysItsStillPendingRequests(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.hello("session-x")
	first := sink.link.mustSend(t, string(mod.CallSessionState), mod.NoArgs{})
	_, body := a.pollNumbered(1)
	if len(body.Requests) != 1 || body.Requests[0].ID != first.wire.ID {
		t.Fatalf("poll 1 = %+v, want %s", body.Requests, first.wire.ID)
	}
	second := sink.link.mustSend(t, string(mod.CallSessionModel), mod.NoArgs{})
	_, body = a.pollNumbered(1)
	if ids := requestIDs(body); ids != first.wire.ID+","+second.wire.ID {
		t.Fatalf("the repeat of poll 1 answered %s, want %s then %s", ids, first.wire.ID, second.wire.ID)
	}
	a.result(first.wire.ID, mod.SessionState{Interactive: true, Unread: []string{}})
	started := time.Now()
	_, body = a.pollNumbered(1)
	if ids := requestIDs(body); ids != second.wire.ID {
		t.Fatalf("poll 1 after the first result answered %s, want %s", ids, second.wire.ID)
	}
	a.result(second.wire.ID, "claude-opus-5-5")
	started = time.Now()
	_, body = a.pollNumbered(2)
	if len(body.Requests) != 0 || time.Since(started) < testHold/2 {
		t.Fatalf("poll 2 with nothing pending answered %+v after %s, want an empty answer after the hold", body.Requests, time.Since(started))
	}
}

func requestIDs(body mod.RequestsBody) string {
	ids := make([]string, 0, len(body.Requests))
	for _, request := range body.Requests {
		ids = append(ids, request.ID)
	}
	return strings.Join(ids, ",")
}

func TestResultsBypassAdmissionAndResolveOnlyPendingRequests(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a, other := newMod(t, "mod-a", sink.SocketPath()), newMod(t, "mod-c", sink.SocketPath())
	a.hello("session-x")
	sent := sink.link.mustSend(t, string(mod.CallSessionModel), mod.NoArgs{})
	a.pollFor(string(mod.CallSessionModel))
	if got := other.result(sent.wire.ID, "from-c"); got.status != 200 || string(got.body) != `{"ok":true}` {
		t.Fatalf("a result from a mod that does not hold the link = %d %s", got.status, got.body)
	}
	if got := a.result(sent.wire.ID, "from-a"); got.status != 200 {
		t.Fatalf("a second result = %d %s", got.status, got.body)
	}
	if got := a.result("no-such-request", "x"); got.status != 200 {
		t.Fatalf("a result for no request = %d %s", got.status, got.body)
	}
	raw, err := sink.link.wait(t.Context(), sent, time.Second)
	if err != nil || string(raw) != `"from-c"` {
		t.Fatalf("the request resolved as %s, %v; want the first result, \"from-c\"", raw, err)
	}
}

func TestLeaveIsServedWithoutModAdmission(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a, server := newMod(t, "mod-a", sink.SocketPath()), newMod(t, "another-server", sink.SocketPath())
	a.hello("session-x")
	if got := server.post(mod.RouteLeave, mod.LeaveBody{SessionID: "session-x"}, nil); got.status != 200 || string(got.body) != `{"ok":true}` {
		t.Fatalf("leave from a requester that is not the holder = %d %s", got.status, got.body)
	}
	if got := a.events(mod.Event{Kind: mod.EventTurnStart, TurnID: "t1"}); got.status != 200 {
		t.Fatalf("the holder after a leave = %d %s", got.status, got.body)
	}
}

func TestRowAttributionMayRunBeforeTheFirstHolder(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	a, b := newMod(t, "mod-a", sink.SocketPath()), newMod(t, "mod-b", sink.SocketPath())
	row := mod.RowAttribution{Token: "t1", Door: mod.DoorNote, Phase: "before-write"}
	if got := a.post(mod.RouteRowAttribution, row, nil); got.status != 200 || string(got.body) != `{"saved":false}` {
		t.Fatalf("row attribution before any holder = %d %s", got.status, got.body)
	}
	b.hello("session-x")
	if got := a.post(mod.RouteRowAttribution, row, nil); got.status != mod.StatusTaken {
		t.Fatalf("row attribution from a mod that is not the holder = %d %s", got.status, got.body)
	}
	submitted := true
	next := mod.RowAttribution{Token: "t2", UUID: "u1", Door: mod.DoorDelivery, Phase: "before-next", Submitted: &submitted}
	if got := b.post(mod.RouteRowAttribution, next, nil); got.status != 200 {
		t.Fatalf("row attribution from the holder = %d %s", got.status, got.body)
	}
}

func TestTheSocketIsPrivateAndAStaleSocketIsReplaced(t *testing.T) {
	term := newTerminal(t, "")
	path := term.socket("session-x")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	stale, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()
	sink := term.start("session-x")
	if sink.SocketPath() != path {
		t.Fatalf("the server did not replace a stale socket: socket %q", sink.SocketPath())
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 || info.Mode().Type() != os.ModeSocket {
		t.Fatalf("socket %v, %v; want a socket of mode 0600", info.Mode(), err)
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("socket directory %v, %v; want mode 0700", info.Mode(), err)
	}
	var warned []string
	options := term.options("session-x")
	options.Warn = func(text string) { warned = append(warned, text) }
	second, err := Start(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if second.SocketPath() != "" || len(warned) != 1 || !strings.Contains(warned[0], "another claude-envoy server already serves this session at "+path) {
		t.Fatalf("a second server for a served session: socket %q, warnings %q", second.SocketPath(), warned)
	}
	if got := health(t, path); got.Link != mod.HealthMarker {
		t.Fatalf("the first server no longer answers: %+v", got)
	}
}

func TestASocketDirectoryOthersCanEnterIsRefused(t *testing.T) {
	term := newTerminal(t, "session-x")
	path := term.socket("session-x")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	var warned []string
	options := term.options("session-x")
	options.Warn = func(text string) { warned = append(warned, text) }
	sink, err := Start(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	if sink.SocketPath() != "" || exists(path) || len(warned) != 1 || !strings.Contains(warned[0], "is mode 750, which lets another user into this session's socket; chmod 700 it") {
		t.Fatalf("socket %q, warnings %q", sink.SocketPath(), warned)
	}
}

func TestAPollHoldOverrideMayOnlyShortenTheHold(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
		warns bool
	}{
		{"", mod.PollHoldMS * time.Millisecond, false},
		{"250", 250 * time.Millisecond, false},
		{"5000", 5 * time.Second, false},
		{"5001", 5 * time.Second, true},
		{"0", 5 * time.Second, true},
		{"1e3", 5 * time.Second, true},
	} {
		var warned []string
		got := pollHold(func(string) string { return tc.value }, func(text string) { warned = append(warned, text) })
		if got != tc.want || (len(warned) == 1) != tc.warns {
			t.Fatalf("%s=%q: hold %s, warnings %q; want %s", PollHoldVariable, tc.value, got, warned, tc.want)
		}
	}
}

func (l *link) mustSend(t *testing.T, call string, args any) *request {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	sent, err := l.send(call, raw)
	if err != nil {
		t.Fatal(err)
	}
	return sent
}
