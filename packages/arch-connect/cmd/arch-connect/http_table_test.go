package main

import (
	"strings"
	"testing"
)

func httpRoutesByName(w *world) map[string][]route {
	got := map[string][]route{}
	for _, r := range w.routes() {
		got[r.name()] = append(got[r.name()], r)
	}
	return got
}

const httpBrokerTable = `
import "net/http"
type server struct{}
type routeHandler struct {
	serve func(*server, http.ResponseWriter, *http.Request)
	bound int
}
type apiRoute struct {
	Method  string
	Pattern string
	Handler routeHandler
}
func public(h func(*server, http.ResponseWriter, *http.Request)) routeHandler {
	return routeHandler{serve: func(s *server, w http.ResponseWriter, r *http.Request) { h(s, w, r) }}
}
func bounded(n int, h routeHandler) routeHandler { h.bound = n; return h }
func (s *server) createEnrollment(http.ResponseWriter, *http.Request) {}
func (s *server) readSelf(http.ResponseWriter, *http.Request)         {}
func (s *server) token(http.ResponseWriter, *http.Request)            {}
func routes() []apiRoute {
	return []apiRoute{
		{http.MethodPost, "/v1/enrollments", public((*server).createEnrollment)},
		{http.MethodGet, "/v1/enrollments/self", bounded(3, public((*server).readSelf))},
		{http.MethodPost, "/v1/oauth/token", public((*server).token)},
	}
}
func (s *server) handle(route apiRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { route.Handler.serve(s, w, r) }
}
func formGate(http.ResponseWriter, *http.Request) bool { return true }
var picked = map[string]func(http.ResponseWriter, *http.Request) bool{
	"GET /v1/enrollments/self": nil,
	"POST /v1/oauth/token":     formGate,
}
func Register(mux *http.ServeMux) {
	s := &server{}
	for _, route := range routes() {
		mux.HandleFunc(route.Method+" "+route.Pattern, s.handle(route))
	}
}
func RegisterEdge(mux *http.ServeMux) {
	s := &server{}
	for _, route := range routes() {
		pattern := route.Method + " " + route.Pattern
		gate, mounted := picked[pattern]
		if !mounted {
			continue
		}
		next := s.handle(route)
		if gate == nil {
			mux.HandleFunc(pattern, next)
			continue
		}
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if gate(w, r) {
				next(w, r)
			}
		})
	}
}
func enroll(c *http.Client, base string) {
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/enrollments", nil)
	c.Do(req)
}
`

func TestHTTPRouteTableRowsOfFieldPatternsAndAdaptedHandlers(t *testing.T) {
	w := fixture(t, "", httpBrokerTable)
	got := httpRoutesByName(w)
	want := map[string]string{
		"POST /v1/enrollments":     "createEnrollment",
		"GET /v1/enrollments/self": "readSelf",
		"POST /v1/oauth/token":     "token",
	}
	for name, handler := range want {
		var inRegister []route
		for _, r := range got[name] {
			if r.mounts[0].Name() == "Register" {
				inRegister = append(inRegister, r)
			}
		}
		if len(inRegister) != 1 || inRegister[0].handler == nil || !strings.HasSuffix(inRegister[0].handler.Symbol, ")."+handler) {
			t.Fatalf("%s: want one Register route served by %s, got %+v", name, handler, got[name])
		}
		if !strings.Contains(inRegister[0].detail, "table entry in routes") {
			t.Fatalf("%s: the route should name its table row: %q", name, inRegister[0].detail)
		}
	}
	if rows := got["unresolved route"]; len(rows) != 0 {
		t.Fatalf("every registration of the table should resolve, got %+v", rows)
	}
	call := httpRowsAt(w)["c.Do(req)"]
	if !strings.HasSuffix(handlerSymbol(call), ").createEnrollment") {
		t.Fatalf("the client should reach the table row's handler: %+v", call)
	}
}

func TestHTTPRouteTableKeepsOnlyRowsTheGuardingMapNames(t *testing.T) {
	w := fixture(t, "", httpBrokerTable)
	edge := map[string]int{}
	for _, r := range w.routes() {
		if r.mounts[0].Name() != "RegisterEdge" {
			continue
		}
		edge[r.name()] = r.registration.Line
		if r.handler == nil {
			t.Fatalf("edge route %s should keep the row's handler: %+v", r.name(), r)
		}
	}
	if len(edge) != 2 {
		t.Fatalf("the edge mounts the two rows the map names, got %v", edge)
	}
	self, token := edge["GET /v1/enrollments/self"], edge["POST /v1/oauth/token"]
	if self == 0 || token == 0 || self == token {
		t.Fatalf("the ungated row registers at the plain HandleFunc and the gated one at the gate's, got %v", edge)
	}
}

func TestHTTPOneHandlerOnTwoMuxesOfOneProgramJoins(t *testing.T) {
	w := httpTree(t, "example.org/fixture", "", map[string]string{
		"broker/broker.go": "package broker\n" + httpBrokerTable + `
func Token(c *http.Client, base string) {
	token, _ := http.NewRequest(http.MethodPost, base+"/v1/oauth/token", nil)
	c.Do(token)
}
`,
		"cmd/cipherd/main.go": `package main
import ("net/http"; "example.org/fixture/broker")
func main() {
	mux, edge := http.NewServeMux(), http.NewServeMux()
	broker.Register(mux)
	broker.RegisterEdge(edge)
	http.ListenAndServe(":1", mux)
	http.ListenAndServe(":2", edge)
}
`})
	call := httpRowsAt(w)["c.Do(token)"]
	if !strings.HasSuffix(handlerSymbol(call), ").token") || !strings.Contains(call.Join.Detail, "2 registrations of one handler") {
		t.Fatalf("the request reaches the one handler both muxes of cipherd register: %+v", call)
	}
}

// A table whose elements hold the handler itself, a method value or the function an adapter
// returns, as the daemon's routes() does, keeps the handlers the older table reader resolves:
// the reader of field-built patterns does not take it over.
func TestHTTPTableOfMethodValuesKeepsItsHandlers(t *testing.T) {
	w := fixture(t, "", `
import "net/http"
type server struct{ open bool }
type route struct {
	pattern string
	handler http.HandlerFunc
}
func (s *server) stateReader(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.open {
			next(w, r)
		}
	}
}
func (s *server) state(w http.ResponseWriter, r *http.Request) {}
func (s *server) health(w http.ResponseWriter, r *http.Request) {}
func (s *server) routes() []route {
	return []route{
		{"GET /v1/state", s.stateReader(s.state)},
		{"GET /healthz", s.health},
	}
}
func NewServer(s *server) *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range s.routes() {
		mux.HandleFunc(route.pattern, route.handler)
	}
	return mux
}
`)
	got := map[string]string{}
	for _, r := range w.routes() {
		if r.handler != nil {
			got[r.name()] = r.handler.Symbol
		} else {
			got[r.name()] = "open: " + r.handlerOpen
		}
	}
	if got["GET /healthz"] != "(*example.org/fixture.server).health" || got["GET /v1/state"] != "(*example.org/fixture.server).state" {
		t.Fatalf("each table row keeps the handler it holds: %v", got)
	}
}

// A table whose elements hold no handler, registered with a closure that passes an element's
// field on, as the intake receiver's routes are, has that closure as each route's handler.
func TestHTTPTableRegisteredWithAClosureHasTheClosureAsHandler(t *testing.T) {
	w := fixture(t, "", `
import "net/http"
type Route struct {
	Path  string
	Route string
}
func Routes() []Route {
	return []Route{{Path: "/webhook/github", Route: "github"}, {Path: "/webhook/slack", Route: "slack"}}
}
type Receiver struct{ seen []string }
func (r *Receiver) answer(w http.ResponseWriter, request *http.Request, route string) { r.seen = append(r.seen, route) }
func (r *Receiver) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, route := range Routes() {
		mux.HandleFunc(route.Path, func(w http.ResponseWriter, request *http.Request) {
			r.answer(w, request, route.Route)
		})
	}
	return mux
}
`)
	got := map[string]string{}
	for _, r := range w.routes() {
		if r.handler != nil {
			got[r.name()] = r.handler.Symbol
		} else {
			got[r.name()] = "open: " + r.handlerOpen
		}
	}
	if got["* /webhook/github"] != "(*example.org/fixture.Receiver).Handler$1" || got["* /webhook/slack"] != "(*example.org/fixture.Receiver).Handler$1" {
		t.Fatalf("each route's handler is the registered closure: %v", got)
	}
}

// A test rig that registers the broker's route again, on a mux no main package serves, does not
// compete with the broker's own route: the request joins the route a program serves.
func TestHTTPRouteNoProgramServesDoesNotCompete(t *testing.T) {
	w := httpTree(t, "example.org/fixture", "", map[string]string{
		"broker/broker.go": "package broker\n" + httpBrokerTable + `
func Token(c *http.Client, base string) {
	token, _ := http.NewRequest(http.MethodPost, base+"/v1/oauth/token", nil)
	c.Do(token)
}
`,
		"brokertest/rig.go": `package brokertest
import "net/http"
func fakeToken(http.ResponseWriter, *http.Request) {}
func Rig() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/oauth/token", fakeToken)
	return mux
}
`,
		"cmd/cipherd/main.go": `package main
import ("net/http"; "example.org/fixture/broker")
func main() {
	mux, edge := http.NewServeMux(), http.NewServeMux()
	broker.Register(mux)
	broker.RegisterEdge(edge)
	http.ListenAndServe(":1", mux)
	http.ListenAndServe(":2", edge)
}
`})
	call := httpRowsAt(w)["c.Do(token)"]
	if !strings.HasSuffix(handlerSymbol(call), ").token") {
		t.Fatalf("the request joins the broker's route, not the rig's: %+v", call)
	}
	if !strings.Contains(call.Join.Detail, "1 routes that no main package serves also match") || !strings.Contains(call.Join.Detail, "brokertest/rig.go") {
		t.Fatalf("the join names the rig's route it passed over: %+v", call.Join)
	}
}
