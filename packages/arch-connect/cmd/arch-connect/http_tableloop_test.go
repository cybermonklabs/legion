package main

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const httpDaemonServer = `package api

import "net/http"

const taskTakePath = "/v1/tasks/take"

type server struct{ open bool }

type route struct {
	pattern string
	handler http.HandlerFunc
}

func NewServer(open bool, stream http.Handler) *http.Server {
	s := &server{open: open}
	mux := http.NewServeMux()
	for _, route := range s.routes() {
		mux.HandleFunc(route.pattern, route.handler)
	}
	if stream != nil {
		mux.Handle("GET /stream", stream)
	}
	return &http.Server{Handler: mux}
}

func (s *server) routes() []route {
	return []route{
		{"GET /v1/state", s.stateReader(s.stateRoute)},
		{"GET /healthz", s.healthRoute},
		{"POST /v1/claims/register", s.register},
		{"POST " + taskTakePath, s.takeTask},
		{"POST /v1/agents/suspend", s.removedSuspensionRoute},
		{"POST /v1/agents/resume", s.removedSuspensionRoute},
		{"POST /v1/operator/claims", s.operator(s.spawn)},
		{"POST /v1/operator/claims/{token}/deliver", s.operator(s.claimRequest("deliver", s.deliverEvent))},
		{"/", s.noRoute},
	}
}

func (s *server) stateReader(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.open {
			s.refuse(w, r, http.StatusForbidden, "no state")
			return
		}
		next(w, r)
	}
}

func (s *server) operator(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.open {
			s.refuse(w, r, http.StatusForbidden, "not an operator")
			return
		}
		next(w, r)
	}
}

func (s *server) claimRequest(request string, event func(http.ResponseWriter, *http.Request, string) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !event(w, r, r.PathValue("token")) {
			s.refuse(w, r, http.StatusConflict, request)
		}
	}
}

func (s *server) writeAnswer(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write([]byte(body))
}

func (s *server) writeFailure(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if r.Method == "" {
		code = "UNKNOWN"
	}
	s.writeAnswer(w, status, code+": "+message)
}

func (s *server) refuse(w http.ResponseWriter, r *http.Request, status int, message string) {
	s.writeAnswer(w, status, message)
}

func (s *server) stateRoute(w http.ResponseWriter, r *http.Request)  { s.writeAnswer(w, http.StatusOK, "{}") }
func (s *server) healthRoute(w http.ResponseWriter, r *http.Request) { s.writeAnswer(w, http.StatusOK, "ok") }
func (s *server) register(w http.ResponseWriter, r *http.Request)    { s.writeAnswer(w, http.StatusOK, r.URL.Path) }
func (s *server) takeTask(w http.ResponseWriter, r *http.Request)    { s.writeAnswer(w, http.StatusOK, r.URL.Path) }
func (s *server) spawn(w http.ResponseWriter, r *http.Request)       { s.writeAnswer(w, http.StatusCreated, r.URL.Path) }

func (s *server) deliverEvent(w http.ResponseWriter, r *http.Request, token string) bool {
	return token != ""
}

func (s *server) removedSuspensionRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route is removed.")
}

func (s *server) noRoute(w http.ResponseWriter, r *http.Request) {
	s.refuse(w, r, http.StatusNotFound, "no route")
}
`

// The daemon API's table loop gives one serve row per table element, each with the handler the
// element holds (through its adapters), the element's line, the loop's line, and, for a removed
// route, that its handler answers 410.
func TestHTTPTableLoopOfTheDaemonAPIGivesOneServeRowPerElement(t *testing.T) {
	w := httpTree(t, "example.org/fixture", "", map[string]string{
		"internal/api/server.go": httpDaemonServer,
		"cmd/legiond/main.go": `package main
import ("net/http"; "example.org/fixture/internal/api")
func main() { api.NewServer(true, http.NotFoundHandler()).ListenAndServe() }
`,
	})
	const file = "internal/api/server.go"
	at := func(needle string) string {
		return file + ":" + strconv.Itoa(httpLineOf(t, httpDaemonServer, needle))
	}
	const pkg = "(*example.org/fixture/internal/api.server)."
	want := map[string]struct{ handler, entry string }{
		"GET /v1/state":                            {pkg + "stateRoute", `{"GET /v1/state"`},
		"GET /healthz":                             {pkg + "healthRoute", `{"GET /healthz"`},
		"POST /v1/claims/register":                 {pkg + "register", `{"POST /v1/claims/register"`},
		"POST /v1/tasks/take":                      {pkg + "takeTask", `{"POST " + taskTakePath`},
		"POST /v1/agents/suspend":                  {pkg + "removedSuspensionRoute", `{"POST /v1/agents/suspend"`},
		"POST /v1/agents/resume":                   {pkg + "removedSuspensionRoute", `{"POST /v1/agents/resume"`},
		"POST /v1/operator/claims":                 {pkg + "spawn", `{"POST /v1/operator/claims",`},
		"POST /v1/operator/claims/{token}/deliver": {pkg + "claimRequest$1", `{"POST /v1/operator/claims/{token}/deliver"`},
		"* /": {pkg + "noRoute", `{"/", s.noRoute}`},
	}
	registration := at("mux.HandleFunc(route.pattern, route.handler)")
	loop := "the for-range at " + at("for _, route := range s.routes()") + " runs the registration once for each element of the slice routes returns"
	gone := "the handler answers 410 (Gone) on its only path: it passes 410 to (*server).writeFailure at " + at(`s.writeFailure(w, r, http.StatusGone`) +
		", and that status reaches (net/http.ResponseWriter).WriteHeader at " + at("w.WriteHeader(status)")
	got := map[string][]row{}
	for _, r := range routeRows(w.routes()) {
		if r.From[0].File+":"+strconv.Itoa(r.From[0].Line) == registration {
			got[r.Name] = append(got[r.Name], r)
		}
	}
	if len(got) != len(want) {
		t.Errorf("want one route per table element (%d), got %d: %v", len(want), len(got), slices.Sorted(maps.Keys(got)))
	}
	for name, e := range want {
		rows := got[name]
		if len(rows) != 1 {
			t.Errorf("%s: want one serve row, got %d", name, len(rows))
			continue
		}
		r := rows[0]
		v := onlyVia(t, r)
		if handlerSymbol(r) != e.handler {
			t.Errorf("%s: handler %q, want %q (to %+v)", name, handlerSymbol(r), e.handler, r.To)
		}
		how := "table entry in routes (" + at(e.entry) + ") at " + registration + "; " + loop + ";"
		if v.Role != "serve" || v.Store != "cmd/legiond" || !strings.HasPrefix(v.How, how) {
			t.Errorf("%s: via %+v\nwant how to start %q", name, v, how)
		}
		removed := strings.Contains(e.handler, "removed")
		if strings.Contains(v.How, gone) != removed {
			t.Errorf("%s: says it answers 410 = %v, want %v: %q", name, strings.Contains(v.How, gone), removed, v.How)
		}
	}
}

func httpLineOf(t *testing.T, src, needle string) int {
	t.Helper()
	if strings.Count(src, needle) != 1 {
		t.Fatalf("fixture must hold %q once", needle)
	}
	return strings.Count(src[:strings.Index(src, needle)], "\n") + 1
}

// A registration that reads one fixed element of the table, or an element a counted loop picks
// (even inside a for-range over the same table), or that a condition in the loop body can skip,
// does not say that a for-range registers each element; an unconditional one in a range over a
// parameter, or over a local variable that holds the slice a call returns, does.
func TestHTTPTableLoopNoteOnlyForARangeLoop(t *testing.T) {
	const src = `
import "net/http"
type route struct {
	pattern string
	handler http.HandlerFunc
}
func health(w http.ResponseWriter, r *http.Request) {}
func routes() []route { return []route{{"GET /healthz", health}} }
func Mount(mux *http.ServeMux, table []route, open bool) {
	first := routes()[0]
	mux.HandleFunc(first.pattern, first.handler)
	for range table {
		for i := 0; i < len(table); i++ {
			mux.HandleFunc(table[i].pattern, table[i].handler)
		}
	}
	for _, e := range table {
		if !open {
			continue
		}
		mux.HandleFunc(e.pattern, e.handler)
	}
	for _, r := range table {
		mux.HandleFunc(r.pattern, r.handler)
	}
	local := routes()
	for _, l := range local {
		mux.HandleFunc(l.pattern, l.handler)
	}
}
func Serve() { Mount(http.NewServeMux(), routes(), true) }
`
	w := fixture(t, "", src)
	loop := "the for-range at fixture.go:" + strconv.Itoa(httpLineOf(t, src, "for _, r := range table")+1) +
		" runs the registration once for each element of the slice in parameter table"
	localLoop := "the for-range at fixture.go:" + strconv.Itoa(httpLineOf(t, src, "for _, l := range local")+1) +
		" runs the registration once for each element of the slice routes returns"
	seen := map[string]int{}
	for _, r := range routeRows(w.routes()) {
		how := r.Via[0].How
		expr := r.From[0].Expr
		seen[expr]++
		switch expr {
		case "mux.HandleFunc(first.pattern, first.handler)", "mux.HandleFunc(table[i].pattern, table[i].handler)", "mux.HandleFunc(e.pattern, e.handler)":
			if strings.Contains(how, "the for-range at") {
				t.Errorf("%s: no for-range registers it once per element: %q", expr, how)
			}
		case "mux.HandleFunc(r.pattern, r.handler)":
			if !strings.Contains(how, loop) {
				t.Errorf("the range over parameter table registers each element: %q\nwant %q", how, loop)
			}
		case "mux.HandleFunc(l.pattern, l.handler)":
			if !strings.Contains(how, localLoop) {
				t.Errorf("the range over local variable local registers each element: %q\nwant %q", how, localLoop)
			}
		}
	}
	for _, expr := range []string{"mux.HandleFunc(first.pattern, first.handler)", "mux.HandleFunc(table[i].pattern, table[i].handler)", "mux.HandleFunc(e.pattern, e.handler)", "mux.HandleFunc(r.pattern, r.handler)", "mux.HandleFunc(l.pattern, l.handler)"} {
		if seen[expr] == 0 {
			t.Errorf("%s gave no row, so the test reads nothing for it", expr)
		}
	}
}

// A handler answers 410 when its one path writes the status 410: with WriteHeader or http.Error
// itself, or through a function that passes the status on to them. A 410 that only one branch
// writes, or that goes to something other than the status, says nothing.
func TestHTTPGoneHandlerSaysItAnswers410(t *testing.T) {
	const src = `
import "net/http"
type server struct{ seen int }
func (s *server) count(n int) { s.seen += n }
func (s *server) fail(w http.ResponseWriter, status int) { w.WriteHeader(status) }
func header(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) }
func plain(w http.ResponseWriter, r *http.Request)  { http.Error(w, "gone", 410) }
func (s *server) through(w http.ResponseWriter, r *http.Request) { s.fail(w, http.StatusGone) }
func (s *server) branch(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		s.fail(w, http.StatusGone)
	}
}
func (s *server) counted(w http.ResponseWriter, r *http.Request) { s.count(410); s.fail(w, http.StatusOK) }
func Mount(mux *http.ServeMux, s *server) {
	mux.HandleFunc("GET /header", header)
	mux.HandleFunc("GET /plain", plain)
	mux.HandleFunc("GET /through", s.through)
	mux.HandleFunc("GET /branch", s.branch)
	mux.HandleFunc("GET /counted", s.counted)
}
`
	w := fixture(t, "", src)
	at := func(needle string) string { return "fixture.go:" + strconv.Itoa(httpLineOf(t, src, needle)+1) }
	want := map[string]string{
		"GET /header":  "the handler answers 410 (Gone) on its only path: it passes 410 to (net/http.ResponseWriter).WriteHeader at " + at("w.WriteHeader(http.StatusGone)") + ";",
		"GET /plain":   "the handler answers 410 (Gone) on its only path: it passes 410 to net/http.Error at " + at(`http.Error(w, "gone", 410)`) + ";",
		"GET /through": "the handler answers 410 (Gone) on its only path: it passes 410 to (*server).fail at " + at("{ s.fail(w, http.StatusGone) }") + ", and that status reaches (net/http.ResponseWriter).WriteHeader at " + at("w.WriteHeader(status)") + ";",
		"GET /branch":  "",
		"GET /counted": "",
	}
	seen := 0
	for _, r := range routeRows(w.routes()) {
		note, ok := want[r.Name]
		if !ok {
			continue
		}
		seen++
		how := r.Via[0].How
		if note == "" && strings.Contains(how, "410") || note != "" && !strings.Contains(how, note) {
			t.Errorf("%s: how %q\nwant note %q", r.Name, how, note)
		}
	}
	if seen != len(want) {
		t.Fatalf("want %d routes, read %d", len(want), seen)
	}
}

// A registration that reads one element of a route table at a constant index is that element's
// route only; one that reads it at an index known only at run time is one open route, and no
// element of the table becomes its route. A for-range still takes every element.
func TestHTTPTableReadAtAnIndexTakesOnlyThatElement(t *testing.T) {
	const src = `
import "net/http"
type route struct {
	pattern string
	handler http.HandlerFunc
}
func a(w http.ResponseWriter, r *http.Request) {}
func b(w http.ResponseWriter, r *http.Request) {}
func c(w http.ResponseWriter, r *http.Request) {}
func routes() []route { return []route{{"GET /a", a}, {"GET /b", b}, {"GET /c", c}} }
type entry struct {
	Method, Pattern string
	Handle          http.HandlerFunc
}
func x(w http.ResponseWriter, r *http.Request) {}
func y(w http.ResponseWriter, r *http.Request) {}
func entries() []entry {
	return []entry{{Method: "GET", Pattern: "/x", Handle: x}, {Method: "POST", Pattern: "/y", Handle: y}}
}
var names = []string{"GET /one", "GET /two"}
func MountOne(mux *http.ServeMux) {
	one := routes()[1]
	mux.HandleFunc(one.pattern, one.handler)
}
func MountAt(mux *http.ServeMux, i int) {
	table := routes()
	mux.HandleFunc(table[i].pattern, table[i].handler)
}
func MountAll(mux *http.ServeMux) {
	for _, r := range routes() {
		mux.HandleFunc(r.pattern, r.handler)
	}
}
func MountEntry(mux *http.ServeMux, k int) {
	second := entries()[1]
	mux.HandleFunc(second.Method+" "+second.Pattern, second.Handle)
	some := entries()[k]
	mux.HandleFunc(some.Method+" "+some.Pattern, some.Handle)
}
func MountName(mux *http.ServeMux, j int) {
	mux.HandleFunc(names[1], a)
	mux.HandleFunc(names[j], a)
}
`
	w := fixture(t, "", src)
	at := func(needle string) string { return "fixture.go:" + strconv.Itoa(httpLineOf(t, src, needle)+1) }
	byExpr := map[string][]row{}
	for _, r := range routeRows(w.routes()) {
		byExpr[r.From[0].Expr] = append(byExpr[r.From[0].Expr], r)
	}
	names := func(rows []row) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Name)
		}
		slices.Sort(out)
		return out
	}
	one := byExpr["mux.HandleFunc(one.pattern, one.handler)"]
	if len(one) != 1 || one[0].Name != "GET /b" || handlerSymbol(one[0]) != "example.org/fixture.b" {
		t.Errorf("a constant index reads only element [1]: %+v", one)
	} else if note := "the registration reads only element [1] of the slice routes returns, at " + at("one := routes()[1]"); !strings.Contains(one[0].Via[0].How, note) {
		t.Errorf("the row should say which element it reads: %q\nwant %q", one[0].Via[0].How, note)
	}
	if got := names(byExpr["mux.HandleFunc(r.pattern, r.handler)"]); !slices.Equal(got, []string{"GET /a", "GET /b", "GET /c"}) {
		t.Errorf("a for-range takes every element: %v", got)
	}
	if got := names(byExpr["mux.HandleFunc(second.Method+\" \"+second.Pattern, second.Handle)"]); !slices.Equal(got, []string{"POST /y"}) {
		t.Errorf("a constant index of a field-built table reads only element [1]: %v", got)
	}
	if got := names(byExpr["mux.HandleFunc(names[1], a)"]); !slices.Equal(got, []string{"GET /two"}) {
		t.Errorf("a constant index of a list reads only element [1]: %v", got)
	}
	for expr, index := range map[string]string{
		"mux.HandleFunc(table[i].pattern, table[i].handler)":          "the index i is known only at run time",
		"mux.HandleFunc(some.Method+\" \"+some.Pattern, some.Handle)": "the index k is known only at run time",
		"mux.HandleFunc(names[j], a)":                                 "the index j is known only at run time",
	} {
		rows := byExpr[expr]
		if len(rows) != 1 {
			t.Errorf("%s: want one open route, got %v", expr, names(rows))
			continue
		}
		open, ok := rows[0].To.(openEnd)
		if rows[0].Name != "unresolved route" || !ok || !strings.Contains(open.Reason, index) || !strings.Contains(rows[0].Via[0].Open, index) {
			t.Errorf("%s: want an open route that says %q, got %+v", expr, index, rows[0])
		}
	}
}
