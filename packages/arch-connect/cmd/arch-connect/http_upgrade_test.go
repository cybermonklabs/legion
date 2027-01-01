package main

import (
	"strings"
	"testing"
)

func httpRouteRow(t *testing.T, w *world, expr string) row {
	t.Helper()
	r, ok := httpRowsAt(w)[expr]
	if !ok {
		t.Fatalf("no row for %s", expr)
	}
	return r
}

func TestHTTPUpgradeAnyRouteWithAGetCheckServesGet(t *testing.T) {
	w := fixture(t, `require github.com/gorilla/websocket v1.5.3`, `
import ("context"; "net/http"; "net/url"; "github.com/gorilla/websocket")
type Sockets struct { upgrader websocket.Upgrader; open int }
func writeJSONError(w http.ResponseWriter, status int, msg string) { w.WriteHeader(status); w.Write([]byte(msg)) }
func (s *Sockets) admit() int {
	if s.open > 3 {
		return http.StatusTooManyRequests
	}
	return 0
}
func (s *Sockets) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if r.PathValue("session") == "" {
		writeJSONError(w, http.StatusBadRequest, "no session")
		return
	}
	if status := s.admit(); status != 0 {
		writeJSONError(w, status, "busy")
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn.Close()
}
func socketRoute(s *Sockets) http.Handler {
	if s == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { writeJSONError(w, http.StatusNotFound, "not found") })
	}
	return http.HandlerFunc(s.serve)
}
func sessions(http.ResponseWriter, *http.Request) {}
func install(m *http.ServeMux, s *Sockets) {
	m.Handle("/v1/sessions/{session}/relay", socketRoute(s))
	m.Handle("/v1/sessions/", http.HandlerFunc(sessions))
}
func dial(ctx context.Context, base, session string) {
	websocket.DefaultDialer.DialContext(ctx, base+"/v1/sessions/"+url.PathEscape(session)+"/relay", nil)
}
func post(c *http.Client, base, session string) {
	request, _ := http.NewRequest(http.MethodPost, base+"/v1/sessions/"+url.PathEscape(session)+"/relay", nil)
	c.Do(request)
}
`)
	route := httpRouteRow(t, w, `m.Handle("/v1/sessions/{session}/relay", socketRoute(s))`)
	v := onlyVia(t, route)
	if route.Name != "GET /v1/sessions/{session}/relay" || v.Name != "GET /v1/sessions/{x}/relay" || v.Medium != "websocket" {
		t.Fatalf("a route whose handler refuses every method but GET before it upgrades serves GET: %+v", route)
	}
	if !strings.Contains(v.How, "compares the request method with GET at fixture.go:") || !strings.Contains(v.How, "every other method is refused at fixture.go:") {
		t.Fatalf("the how names the method test and the refusal: %s", v.How)
	}
	got := httpRowsAt(w)
	dial := got[`websocket.DefaultDialer.DialContext(ctx, base+"/v1/sessions/"+url.PathEscape(session)+"/relay", nil)`]
	if !strings.HasSuffix(handlerSymbol(dial), ".serve") || !strings.Contains(dial.Join.Detail, "GET /v1/sessions/{x}/relay") {
		t.Fatalf("a dial, a GET, still joins the route: %+v", dial)
	}
	post := got[`c.Do(request)`]
	open, ok := post.To.(openEnd)
	if !ok || !strings.Contains(open.Reason, "only GET is served") || !strings.Contains(open.Reason, "/v1/sessions/{x}/relay") {
		t.Fatalf("a POST reaches the route, as its pattern names no method, and is refused there; it does not fall to the subtree route: %+v", post)
	}
}

func TestHTTPUpgradeAnyRouteWithoutACheckKeepsAny(t *testing.T) {
	w := fixtureModule(t, "example.org/websocket", "", `
import "net/http"
type Conn struct{}
func Accept(w http.ResponseWriter, r *http.Request) (*Conn, error) { return &Conn{}, nil }
func live(w http.ResponseWriter, r *http.Request) {
	if _, err := Accept(w, r); err != nil {
		return
	}
}
func install(m *http.ServeMux) { m.HandleFunc("/live", live) }
`)
	route := httpRouteRow(t, w, `m.HandleFunc("/live", live)`)
	v := onlyVia(t, route)
	if route.Name != "* /live" || v.Name != "* /live" || v.Medium != "websocket" {
		t.Fatalf("with no GET check the route keeps the pattern's method: %+v", route)
	}
	if !strings.Contains(v.How, "the code shows no GET check") || !strings.Contains(v.How, "example.org/websocket.Accept is not a WebSocket upgrade whose own refusal of other methods was read") {
		t.Fatalf("the how says why the route keeps *: %s", v.How)
	}
}

func TestHTTPUpgradeAnyRouteRefusedByTheLibraryServesGet(t *testing.T) {
	for _, c := range []struct{ deps, src, want string }{{
		`require github.com/gorilla/websocket v1.5.3`, `
import ("net/http"; "github.com/gorilla/websocket")
var upgrader = websocket.Upgrader{}
func live(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn.Close()
}
func install(m *http.ServeMux) { m.HandleFunc("/live", live) }
`, "(*github.com/gorilla/websocket.Upgrader).Upgrade answers 405 to every method but GET before it upgrades (github.com/gorilla/websocket@v1.5.3 server.go:136)",
	}, {
		`require github.com/coder/websocket v1.8.17`, `
import ("net/http"; "github.com/coder/websocket")
func live(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.CloseNow()
}
func install(m *http.ServeMux) { m.HandleFunc("/live", live) }
`, "github.com/coder/websocket.Accept answers 405 to every method but GET before it upgrades (github.com/coder/websocket@v1.8.17 accept.go:202)",
	}} {
		w := fixture(t, c.deps, c.src)
		route := httpRouteRow(t, w, `m.HandleFunc("/live", live)`)
		v := onlyVia(t, route)
		if route.Name != "GET /live" || v.Name != "GET /live" || v.Medium != "websocket" {
			t.Fatalf("a handler that answers only refusals unless it upgrades, through a library that refuses every method but GET, serves GET: %+v", route)
		}
		if !strings.Contains(v.How, c.want) {
			t.Fatalf("the how cites the library's own test: %s", v.How)
		}
	}
}

func TestHTTPUpgradeAnyRouteThatServesAnotherBranchKeepsAny(t *testing.T) {
	w := fixture(t, `require github.com/gorilla/websocket v1.5.3`, `
import ("net/http"; "github.com/gorilla/websocket")
var upgrader = websocket.Upgrader{}
func page(w http.ResponseWriter, r *http.Request) {
	if !websocket.IsWebSocketUpgrade(r) {
		w.Write([]byte("page"))
		return
	}
	conn, _ := upgrader.Upgrade(w, r, nil)
	conn.Close()
}
func mixed(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		conn, _ := upgrader.Upgrade(w, r, nil)
		conn.Close()
		return
	}
	w.Write([]byte("posted"))
}
func install(m *http.ServeMux) {
	m.HandleFunc("/page", page)
	m.HandleFunc("/mixed", mixed)
}
`)
	for _, expr := range []string{`m.HandleFunc("/page", page)`, `m.HandleFunc("/mixed", mixed)`} {
		route := httpRouteRow(t, w, expr)
		v := onlyVia(t, route)
		if !strings.HasPrefix(route.Name, "* /") || v.Medium != "websocket" {
			t.Fatalf("a handler that serves a branch without upgrading or refusing serves every method: %+v", route)
		}
		if !strings.Contains(v.How, "without reaching the upgrade or answering a refusal") || !strings.Contains(v.How, "returns at fixture.go:") {
			t.Fatalf("the how names the return that serves another method: %s", v.How)
		}
	}
}
