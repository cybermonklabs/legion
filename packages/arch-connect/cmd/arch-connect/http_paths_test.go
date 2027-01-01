package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestHTTPFixedPathAfterRuntimeHost(t *testing.T) {
	w := fixture(t, "", `
import "net/http"
func ping(http.ResponseWriter, *http.Request) {}
func install(m *http.ServeMux) { m.HandleFunc("GET /ping", ping) }
func probe(c *http.Client, address string) {
	check := func() { c.Get("http://" + address + "/ping") }
	check()
}
`)
	call := httpRowsAt(w)[`c.Get("http://" + address + "/ping")`]
	v := onlyVia(t, call)
	if v.Name != "GET /ping" || v.Open != "" || !strings.HasSuffix(handlerSymbol(call), ".ping") {
		t.Fatalf("the fixed /ping after a runtime host names the route: %+v", call)
	}
}

const httpGitHubCommand = `
import ("flag"; "net/http"; "strings")
type options struct{ repo, githubAPI string }
type apiClient struct {
	http   *http.Client
	github string
}
func (c *apiClient) send(method, path string) {
	req, _ := http.NewRequest(method, c.github+path, nil)
	c.http.Do(req)
}
func (c *apiClient) postCheck(repo string) { c.send(http.MethodPost, "/repos/"+repo+"/check-runs") }
func run(args []string) {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	var o options
	fs.StringVar(&o.repo, "repo", "cybermonklabs/legion", "GitHub owner/repository")
	fs.StringVar(&o.githubAPI, "github-api", "https://api.github.com", "GitHub REST API base URL")
	fs.Parse(args)
	c := &apiClient{http: &http.Client{}, github: strings.TrimRight(o.githubAPI, "/")}
	c.postCheck(o.repo)
}
func root(http.ResponseWriter, *http.Request) {}
func install(m *http.ServeMux) { m.HandleFunc("/", root) }
`

func TestHTTPGitHubBaseFromFlagDefault(t *testing.T) {
	call := httpRowsAt(fixture(t, "", httpGitHubCommand))["c.postCheck(o.repo)"]
	v := onlyVia(t, call)
	open, _ := call.To.(openEnd)
	if v.Medium != "github" || v.Store != "api.github.com" || !strings.Contains(open.Reason, "GitHub serves this request") || !strings.Contains(v.How, "by default https://api.github.com") {
		t.Fatalf("the flag's default names GitHub's API as the server: %+v", call)
	}
}

func TestHTTPGitHubRepositoryIsTwoSegments(t *testing.T) {
	call := httpRowsAt(fixture(t, "", httpGitHubCommand))["c.postCheck(o.repo)"]
	if v := onlyVia(t, call); v.Name != "POST /repos/{x}/{x}/check-runs" || !v.Pattern || !strings.Contains(v.How, "/repos/{owner}/{repo}") {
		t.Fatalf("GitHub's repository path has an owner and a repository segment: %+v", call)
	}
}

// A GitHub client value carries its repository's API root, /repos/{owner}/{repo} under GitHub's
// API, which a helper builds and returns; the caller hands the value to the function that reads.
func TestHTTPStructFieldFromReturnedClientKeepsRepositoryPrefix(t *testing.T) {
	w := fixture(t, "", `
import ("errors"; "net/http"; "strings")
type Repository struct{ owner, name string }
func (r Repository) String() string { return r.owner + "/" + r.name }
func APIRoot(endpoint string) string {
	if endpoint = strings.TrimRight(endpoint, "/"); endpoint == "" {
		return "https://api.github.com"
	}
	return endpoint
}
func RepositoryAPI(endpoint string, repository Repository) string {
	return APIRoot(endpoint) + "/repos/" + repository.String()
}
type Client struct{ Token, API string }
func (c Client) Get(path string) error {
	req, err := http.NewRequest(http.MethodGet, c.API+path, nil)
	if err != nil {
		return err
	}
	_, err = http.DefaultClient.Do(req)
	return err
}
type roles struct{ githubAPI string }
func (r *roles) readClient(repo Repository) (Client, error) {
	if repo.owner == "" {
		return Client{}, errors.New("no owner")
	}
	return Client{Token: "t", API: RepositoryAPI(r.githubAPI, repo)}, nil
}
func (r *roles) listAt(github Client) error { return github.Get("/contents/.legion/roles") }
func (r *roles) list(repo Repository) error {
	github, err := r.readClient(repo)
	if err != nil {
		return err
	}
	return r.listAt(github)
}
func Start(r *roles, repo Repository) error { return r.list(repo) }
func root(http.ResponseWriter, *http.Request) {}
func install(m *http.ServeMux) { m.HandleFunc("/", root) }
`)
	call := httpRowsAt(w)["r.listAt(github)"]
	v := onlyVia(t, call)
	if v.Name != "GET /repos/{x}/{x}/contents/.legion/roles" || v.Medium != "github" || v.Store != "api.github.com" {
		t.Fatalf("the client's API root keeps GitHub's /repos/{owner}/{repo} prefix: %+v", call)
	}
}

// A URL that is wholly a field of a by-value struct parameter, path included, stays open where
// the request is sent: the callers that pass the struct cannot fix a path the code never writes.
func TestHTTPStructFieldWholeURLStaysAtTheRequest(t *testing.T) {
	w := fixture(t, "", `
import ("net/http"; "strings")
type Login struct{ TokenURL string }
func refresh(client *http.Client, login Login) error {
	request, err := http.NewRequest(http.MethodPost, login.TokenURL, strings.NewReader("grant_type=refresh_token"))
	if err != nil {
		return err
	}
	_, err = client.Do(request)
	return err
}
func Refresh(client *http.Client, login Login) error { return refresh(client, login) }
`)
	got := httpRowsAt(w)
	if _, ok := got["refresh(client, login)"]; ok {
		t.Fatalf("no row moves to the caller: %v", got)
	}
	call, ok := got["client.Do(request)"]
	if !ok || call.Name != "POST (runtime path)" {
		t.Fatalf("the row stays at the request, open: %v", got)
	}
}

// The daemon's GitHub client has value-receiver methods; one sets a field of its copy of the
// receiver before it reads the API root, and a closure reads a client its enclosing function
// receives. Each request keeps the client's /repos/{owner}/{repo} root from where it is built.
func TestHTTPValueReceiverClientKeepsRepositoryPrefix(t *testing.T) {
	w := fixture(t, "", `
import ("context"; "errors"; "net/http"; "net/url"; "strings")
type Repository struct{ owner, name string }
func (r Repository) String() string { return r.owner + "/" + r.name }
func APIRoot(endpoint string) string {
	if endpoint = strings.TrimRight(endpoint, "/"); endpoint == "" {
		return "https://api.github.com"
	}
	return endpoint
}
func RepositoryAPI(endpoint string, repository Repository) string {
	return APIRoot(endpoint) + "/repos/" + repository.String()
}
type ETags struct{ seen map[string]string }
type Client struct {
	Token, API string
	ETags      *ETags
}
func (c Client) Get(ctx context.Context, path string) error {
	_, err := c.call(ctx, http.MethodGet, c.API+path)
	return err
}
func (c Client) GetRaw(ctx context.Context, path string) (string, error) { return c.getRaw(ctx, path, 0) }
func (c Client) getRaw(ctx context.Context, path string, limit int64) (string, error) {
	c.ETags = nil
	if _, err := c.exchange(ctx, http.DefaultClient, http.MethodGet, c.API+path); err != nil {
		return "", err
	}
	return "", nil
}
func (c Client) call(ctx context.Context, method, target string) (int, error) {
	return c.exchange(ctx, http.DefaultClient, method, target)
}
func (c Client) exchange(ctx context.Context, through *http.Client, method, target string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+c.Token)
	if c.ETags != nil {
		request.Header.Set("If-None-Match", "kept")
	}
	response, err := through.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}
type roles struct{ githubAPI string }
func (r *roles) readClient(repo Repository) (Client, error) {
	if repo.owner == "" {
		return Client{}, errors.New("no owner")
	}
	return Client{Token: "t", API: RepositoryAPI(r.githubAPI, repo)}, nil
}
func rawRoleFileAt(ctx context.Context, github Client, role string) (string, error) {
	return github.GetRaw(ctx, "/contents/.legion/roles/"+url.PathEscape(role))
}
func (r *roles) fetchSkills(ctx context.Context, github Client, commit string) error {
	tree := func(sha string) error { return github.Get(ctx, "/git/trees/"+url.PathEscape(sha)) }
	if err := tree(commit); err != nil {
		return err
	}
	_, err := github.GetRaw(ctx, "/git/blobs/"+url.PathEscape(commit))
	return err
}
func (r *roles) Fetch(ctx context.Context, repo Repository, role, commit string) error {
	github, err := r.readClient(repo)
	if err != nil {
		return err
	}
	if _, err := rawRoleFileAt(ctx, github, role); err != nil {
		return err
	}
	return r.fetchSkills(ctx, github, commit)
}
func Start(r *roles, repo Repository) error { return r.Fetch(context.Background(), repo, "controller", "head") }
`)
	got := httpRowsFrom(w, "(*example.org/fixture.roles).Fetch")
	for _, name := range []string{"GET /repos/{x}/{x}/contents/.legion/roles/{x}", "GET /repos/{x}/{x}/git/trees/{x}", "GET /repos/{x}/{x}/git/blobs/{x}"} {
		r, ok := got[name]
		if !ok {
			t.Fatalf("Fetch sends %s: %v", name, slices.Collect(maps.Keys(got)))
		}
		if v := onlyVia(t, r); v.Medium != "github" || v.Store != "api.github.com" {
			t.Fatalf("%s goes to GitHub: %+v", name, v)
		}
	}
}

// cmp.Or(configured, "https://api.github.com") is the configured base URL, or GitHub's API when
// none is set: the request goes to GitHub by default, as the broker's GitHub App calls do.
func TestHTTPCmpOrBaseWithAFixedDefault(t *testing.T) {
	call := httpRowsAt(fixture(t, "", `
import ("cmp"; "net/http"; "strings")
const githubAPIBase = "https://api.github.com"
type App struct {
	Base string
	HTTP *http.Client
}
func (m App) base() string { return cmp.Or(strings.TrimSuffix(m.Base, "/"), githubAPIBase) }
func (m App) Installations() error {
	request, _ := http.NewRequest(http.MethodGet, m.base()+"/app/installations", nil)
	_, err := m.HTTP.Do(request)
	return err
}
`))["m.HTTP.Do(request)"]
	if v := onlyVia(t, call); call.Name != "GET /app/installations" || v.Medium != "github" || v.Store != "api.github.com" || !strings.Contains(v.How, "by default https://api.github.com") {
		t.Fatalf("the request goes to GitHub's API by default: %+v", call)
	}
}
