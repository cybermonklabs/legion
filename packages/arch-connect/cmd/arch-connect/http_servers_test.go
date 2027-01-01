package main

import (
	"strings"
	"testing"
)

const httpGitOrigin = `
import ("net/http"; "strings")
type Repository struct{ owner, name string }
func (r Repository) String() string { return r.owner + "/" + r.name }
func GitHubURL(r Repository) string { return "https://github.com/" + r.String() }
type GitOrigin struct{ Base string }
func (o GitOrigin) URL(repository Repository) string {
	if o.Base == "" {
		return GitHubURL(repository)
	}
	return o.Base + "/" + repository.String()
}
func lsRefs(client *http.Client, url string) error {
	request, err := http.NewRequest(http.MethodPost, url, strings.NewReader("command=ls-refs"))
	if err != nil {
		return err
	}
	_, err = client.Do(request)
	return err
}
func NewOriginTips(origin GitOrigin) func(Repository) error {
	client := &http.Client{}
	return func(repository Repository) error {
		url := origin.URL(repository)
		return lsRefs(client, url+"/git-upload-pack")
	}
}
func Start(origin GitOrigin) func(Repository) error { return NewOriginTips(origin) }
`

// One request whose URL names GitHub or a configured server is one row with a way to each, and
// its open reason names both servers, not GitHub alone.
func TestHTTPOneRequestToGitHubOrAConfiguredServerNamesBoth(t *testing.T) {
	call := httpRowsAt(fixture(t, "", httpGitOrigin))[`lsRefs(client, url+"/git-upload-pack")`]
	if call.Name != "POST /{x}/{x}/git-upload-pack" || len(call.Via) != 2 {
		t.Fatalf("one row with a way to each server: %+v", call)
	}
	if call.Via[0].Medium != "github" || call.Via[0].Store != "github.com" || call.Via[1].Medium != "http" || call.Via[1].Store != "" {
		t.Fatalf("a way to GitHub and a way to the configured server: %+v", call.Via)
	}
	open, ok := call.To.(openEnd)
	if !ok || !strings.Contains(open.Reason, "GitHub (github.com)") || !strings.Contains(open.Reason, "field Base of parameter origin of example.org/fixture.NewOriginTips") {
		t.Fatalf("the open reason names both servers: %+v", call.To)
	}
}

// pprof.Index serves every profile below /debug/pprof/, so a request for one profile reaches its
// route, in preference to a catch-all that only accepts the path; the handler is the standard
// library's, so the row stays open and says so.
func TestHTTPPprofIndexServesItsSubtree(t *testing.T) {
	call := httpRowsAt(fixture(t, "", `
import ("net/http"; "net/http/pprof")
func notFound(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }
func Profiles() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/", notFound)
	return mux
}
func Heap(base string) (*http.Response, error) { return http.Get(base + "/debug/pprof/heap") }
`))[`http.Get(base + "/debug/pprof/heap")`]
	open, ok := call.To.(openEnd)
	if call.Name != "GET /debug/pprof/heap" || !ok ||
		!strings.Contains(open.Reason, "the one route that serves this request is * /debug/pprof/ at fixture.go:7") ||
		!strings.Contains(open.Reason, "net/http/pprof.Index, which code outside the repository defines") {
		t.Fatalf("the profile request reaches the pprof.Index route: %+v", call)
	}
	if call.Join.By != "route" || !strings.Contains(call.Join.Detail, "pprof.Index serves every profile below /debug/pprof/") ||
		!strings.Contains(call.Join.Detail, "more specific than the 1 other routes that accept the request: * / at fixture.go:9") {
		t.Fatalf("the join says why a prefix route serves the path and passes over the catch-all: %+v", call.Join)
	}
}

const httpRosterFront = `
import ("net/http"; "net/http/httputil"; "net/url"; "strings")
const SessionsRoute = "/v1/sessions"
type front struct{ upstream *url.URL; client *http.Client; proxy *httputil.ReverseProxy }
func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == SessionsRoute {
		f.sessions(w, r)
		return
	}
	f.proxy.ServeHTTP(w, r)
}
func (f *front) sessions(w http.ResponseWriter, r *http.Request) {
	target := *f.upstream
	target.Path = strings.TrimRight(target.Path, "/") + r.URL.Path
	target.RawQuery = r.URL.RawQuery
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target.String(), nil)
	if err != nil {
		return
	}
	req.Header = r.Header.Clone()
	resp, err := f.client.Do(req)
	if err != nil {
		return
	}
	resp.Body.Close()
}
func list(w http.ResponseWriter, r *http.Request) {}
func Install(m *http.ServeMux) { m.HandleFunc("GET /v1/sessions", list) }
func Front(u *url.URL) http.Handler { return &front{upstream: u, client: http.DefaultClient} }
`

// A URL copied from a base URL with its path set is the base's scheme and host and that path; an
// incoming request's path that every call of the function checks first is that constant.
func TestHTTPCopiedURLWithAGuardedRequestPath(t *testing.T) {
	call := httpRowsAt(fixture(t, "", httpRosterFront))["f.client.Do(req)"]
	if call.Name != "GET /v1/sessions" || !strings.HasSuffix(handlerSymbol(call), ".list") {
		t.Fatalf("the front's request joins the upstream's route: %+v", call)
	}
	v := onlyVia(t, call)
	if !strings.Contains(v.How, "field upstream of front") || !strings.Contains(v.How, `every call of (*example.org/fixture.front).sessions follows a check that it is "/v1/sessions"`) {
		t.Fatalf("the how names the base URL and the check: %+v", v)
	}
}
