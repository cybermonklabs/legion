package main

import (
	"fmt"
	"strings"
	"testing"
)

func httpFixtureLineOf(t *testing.T, src, needle string) int {
	t.Helper()
	i := strings.Index(src, needle)
	if i < 0 {
		t.Fatalf("fixture has no %q", needle)
	}
	return strings.Count(src[:i], "\n") + 2
}

func httpServeVias(t *testing.T, w *world) map[string]via {
	t.Helper()
	out := map[string]via{}
	for _, r := range routeRows(w.routes()) {
		for _, v := range r.Via {
			if v.Name != "" {
				out[v.Name] = v
			}
		}
	}
	return out
}

const httpGatedSource = `
import ("errors"; "net/http"; "os"; "strings")
type settingValue struct { value string; set bool }
type settingValues map[string]settingValue
func readSettings(lookup func(string) (string, bool), names []string) settingValues {
	values := make(settingValues, len(names))
	read := func(name string) {
		value, set := lookup(name)
		values[name] = settingValue{value: value, set: set}
	}
	for _, name := range names { read(name) }
	return values
}
func processSettings() settingValues { return readSettings(os.LookupEnv, []string{"FIXTURE_TEST_HOOKS", "FIXTURE_DEV_SIGNIN"}) }
func (values settingValues) lookup(name string) (string, bool) {
	value, ok := values[name]
	if !ok { panic("unlisted " + name) }
	return value.value, value.set
}
func (values settingValues) get(name string) string { value, _ := values.lookup(name); return value }
func unsetForCheck(env settingValues, name string) { env[name] = settingValue{} }
func modelGroup(env settingValues, prefix, kind string) { env[prefix+"KIND"] = settingValue{value: kind, set: true} }
type problems struct{ n int }
func (p *problems) stop() bool { return p.n > 0 }
type bootConfig struct { TestHooksEnabled, DevSignIn bool }
func collectBoot(env settingValues, p *problems) bootConfig {
	boot := bootConfig{
		TestHooksEnabled: env.get("FIXTURE_TEST_HOOKS") == "1",
	}
	var devSignIn bool
	switch flag := env.get("FIXTURE_DEV_SIGNIN"); flag {
	case "":
	case "1":
		devSignIn = true
	default:
		p.n++
	}
	if devSignIn && !p.stop() {
		boot.DevSignIn = true
	}
	return boot
}
type AppContextOptions struct { TestHooksEnabled, DevSignIn bool; ServerURL string }
func appContextOptions(boot bootConfig, built AppContextOptions) AppContextOptions {
	built.TestHooksEnabled = boot.TestHooksEnabled
	built.DevSignIn = boot.DevSignIn
	return built
}
type DepsInput struct { TestHooksEnabled bool }
type Deps struct { TestHooksEnabled bool }
func NewDeps(input DepsInput) (Deps, error) { return Deps{TestHooksEnabled: input.TestHooksEnabled}, nil }
type AppContext struct { devSignInHost string; debug bool; apiDeps Deps }
func devSignInOrigin(serverURL string) (string, error) {
	if !strings.HasPrefix(serverURL, "http://127.0.0.1") { return "", errors.New("not loopback") }
	return strings.TrimPrefix(serverURL, "http://"), nil
}
func BuildAppContext(opts AppContextOptions) (*AppContext, error) {
	var devSignInHost string
	if opts.DevSignIn {
		host, err := devSignInOrigin(opts.ServerURL)
		if err != nil { return nil, err }
		devSignInHost = host
	}
	apiDeps, err := NewDeps(DepsInput{TestHooksEnabled: opts.TestHooksEnabled})
	if err != nil { return nil, err }
	return &AppContext{devSignInHost: devSignInHost, debug: os.Getenv("FIXTURE_DEBUG") == "1", apiDeps: apiDeps}, nil
}
func testContext() *AppContext { return &AppContext{debug: true} }
type server struct { deps Deps }
type routeDecl struct { Method, Pattern string; Handler func(*server, http.ResponseWriter, *http.Request); TestHook bool }
type RouteRef struct{}
type declaration struct { decl routeDecl; ref RouteRef }
var declared []declaration
func declareRoute(route routeDecl) RouteRef { declared = append(declared, declaration{decl: route}); return RouteRef{} }
func testHookV2Pattern(pattern string) string {
	rest := strings.TrimPrefix(pattern, "/api/v1")
	rest = strings.Replace(rest, "/_test", "", 1)
	return "/api/v2/_test" + rest
}
type apiRoute struct { Method, Pattern string; Handler func(*server, http.ResponseWriter, *http.Request) }
func v1Route(decl routeDecl) apiRoute { return apiRoute{decl.Method, decl.Pattern, decl.Handler} }
func testHookRoutes(decl routeDecl) []apiRoute { return []apiRoute{v1Route(decl), {decl.Method, testHookV2Pattern(decl.Pattern), decl.Handler}} }
func (s *server) routes() []apiRoute {
	var routes []apiRoute
	for _, declaration := range declared {
		switch {
		case !declaration.decl.TestHook:
			routes = append(routes, v1Route(declaration.decl))
		case s.deps.TestHooksEnabled:
			routes = append(routes, testHookRoutes(declaration.decl)...)
		}
	}
	return routes
}
func (s *server) mountRouteTable(mux *http.ServeMux, routes []apiRoute) {
	for _, route := range routes {
		mux.HandleFunc(route.Method+" "+route.Pattern, func(w http.ResponseWriter, r *http.Request) { route.Handler(s, w, r) })
	}
}
func register(mux *http.ServeMux, deps Deps) *server {
	s := &server{deps: deps}
	routes := s.routes()
	s.mountRouteTable(mux, routes)
	return s
}
func DeclaredRoutes() []string {
	var out []string
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		out = append(out, route.Method+" "+route.Pattern)
	}
	return out
}
func (s *server) cut(http.ResponseWriter, *http.Request) {}
func (s *server) read(http.ResponseWriter, *http.Request) {}
var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/artifacts/{id}/_test/block-cut", Handler: (*server).cut, TestHook: true})
var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/artifacts/{id}", Handler: (*server).read})
func signin(http.ResponseWriter, *http.Request) {}
func home(http.ResponseWriter, *http.Request) {}
func debugPage(http.ResponseWriter, *http.Request) {}
func mountOn(ctx *AppContext, mux *http.ServeMux) {
	mux.HandleFunc("GET /", home)
	if ctx.devSignInHost != "" {
		mux.HandleFunc("GET /auth/_dev/signin", signin)
	}
	if ctx.debug {
		mux.HandleFunc("GET /debug", debugPage)
	}
	register(mux, ctx.apiDeps)
}
func run() {
	p := &problems{}
	boot := collectBoot(processSettings(), p)
	ctx, err := BuildAppContext(appContextOptions(boot, AppContextOptions{}))
	if err != nil { return }
	mountOn(ctx, http.NewServeMux())
}
`

// A route the code registers only under a field that only a branch on an environment setting
// sets says so: the setting and the line that reads it. A route under a field a second store sets
// to true without the setting says nothing.
func TestHTTPEnvGatedMountSaysTheSetting(t *testing.T) {
	vias := httpServeVias(t, fixtureModule(t, dispatchAPI, "", httpGatedSource))
	want := fmt.Sprintf("FIXTURE_DEV_SIGNIN=1 (fixture.go:%d)", httpFixtureLineOf(t, httpGatedSource, "switch flag := env.get"))
	signin := vias["GET /auth/_dev/signin"]
	if signin.OnlyWhen != want {
		t.Errorf("dev sign-in only_when = %q, want %q (how %q)", signin.OnlyWhen, want, signin.How)
	}
	if !strings.Contains(signin.How, "mounted only when "+want) {
		t.Errorf("dev sign-in how does not say the setting: %q", signin.How)
	}
	for _, name := range []string{"GET /", "GET /debug"} {
		if v, ok := vias[name]; !ok || v.OnlyWhen != "" {
			t.Errorf("%s needs no setting the code shows: only_when %q (present %v)", name, v.OnlyWhen, ok)
		}
	}
}

// A test hook route, at both its paths, is mounted only when the setting that the server's
// TestHooksEnabled field comes from is "1"; a server built only to list the routes, with the field
// true, mounts nothing and does not hide the setting.
func TestHTTPTestHookRouteSaysTheSetting(t *testing.T) {
	vias := httpServeVias(t, fixtureModule(t, dispatchAPI, "", httpGatedSource))
	want := fmt.Sprintf("FIXTURE_TEST_HOOKS=1 (fixture.go:%d)", httpFixtureLineOf(t, httpGatedSource, `TestHooksEnabled: env.get("FIXTURE_TEST_HOOKS")`))
	for _, name := range []string{"POST /api/v1/artifacts/{x}/_test/block-cut", "POST /api/v2/_test/artifacts/{x}/block-cut"} {
		v := vias[name]
		if v.OnlyWhen != want {
			t.Errorf("%s only_when = %q, want %q (how %q)", name, v.OnlyWhen, want, v.How)
		}
		if !strings.Contains(v.How, "left out: the stores at fixture.go:") {
			t.Errorf("%s how does not name the left-out store: %q", name, v.How)
		}
	}
	if v, ok := vias["GET /api/v1/artifacts/{x}"]; !ok || v.OnlyWhen != "" {
		t.Errorf("a route without TestHook needs no setting: only_when %q (present %v)", v.OnlyWhen, ok)
	}
}

const httpAnswersSource = `
import ("encoding/json"; "net/http")
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
type server struct{}
func (s *server) refuse(w http.ResponseWriter, r *http.Request, status int, message string) {
	encoded, err := json.Marshal(message)
	if err != nil {
		http.Error(w, "encode failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	w.Write(encoded)
}
func notFound(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }
func plain(w http.ResponseWriter, r *http.Request) { http.Error(w, "gone", http.StatusNotFound) }
func branchy(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/x" {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusNotFound)
}
func silent(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		http.NotFound(w, r)
	}
}
func install(mux *http.ServeMux, s *server) {
	mux.HandleFunc("/v1", func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not found")
	})
	mux.HandleFunc("/nf", notFound)
	mux.HandleFunc("/plain", plain)
	mux.HandleFunc("/no-route", func(w http.ResponseWriter, r *http.Request) { s.refuse(w, r, http.StatusNotFound, "no route") })
	mux.HandleFunc("/branchy", branchy)
	mux.HandleFunc("/silent", silent)
}
`

// A handler whose every path writes 404 first, itself or through helpers it passes the status
// to, answers "not found"; one that can write another status on some path (200 on a branch, 500
// when encoding fails, or 200 by returning with nothing written) answers nothing.
func TestHTTPNotFoundHandlerAnswersNotFound(t *testing.T) {
	vias := httpServeVias(t, fixture(t, "", httpAnswersSource))
	for name, want := range map[string]string{
		"* /v1": "not found", "* /nf": "not found", "* /plain": "not found",
		"* /no-route": "", "* /branchy": "", "* /silent": "",
	} {
		v, ok := vias[name]
		if !ok {
			t.Errorf("no row for %s (rows %v)", name, vias)
			continue
		}
		if v.Answers != want {
			t.Errorf("%s answers %q, want %q (how %q)", name, v.Answers, want, v.How)
		}
		if want != "" && !strings.Contains(v.How, "answers 404 to every request") {
			t.Errorf("%s how does not say why: %q", name, v.How)
		}
	}
}
