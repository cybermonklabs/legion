package main

import (
	"cmp"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

type groupCancelApp struct {
	name         string
	clientID     string
	id           int64
	installation int64
	grant        map[string]string
	key          *rsa.PublicKey
}

type groupCancelRun struct {
	ID           int64
	Event        string
	Branch, Head string
	Status       string
	Created      time.Time
	Title, Actor string
}

func (run groupCancelRun) event() string { return cmp.Or(run.Event, "merge_group") }

func (run groupCancelRun) shape() map[string]any {
	created := run.Created.UTC().Format(time.RFC3339)
	return map[string]any{
		"id": run.ID, "name": "CI", "workflow_id": 61, "path": ".github/workflows/" + groupCancelWorkflow,
		"head_branch": run.Branch, "head_sha": run.Head, "event": run.event(), "status": run.Status, "conclusion": nil,
		"display_title": cmp.Or(run.Title, "CI"), "created_at": created, "updated_at": created, "run_started_at": created,
		"actor":    map[string]any{"login": cmp.Or(run.Actor, "github-merge-queue[bot]")},
		"html_url": "https://github.com/" + groupCancelRepo + "/actions/runs/" + strconv.FormatInt(run.ID, 10),
	}
}

type groupCancelToken struct {
	app         *groupCancelApp
	permissions map[string]string
}

type groupCancelRequest struct {
	At           time.Time
	Process      string
	Method, Path string
	Query        url.Values
	App, Auth    string
	Installation int64
	Token        string
	Permissions  map[string]string
	Kind         string
	Run          int64
	Status       int
	Remaining    int64
}

func (r groupCancelRequest) String() string {
	line := fmt.Sprintf("%s %s %s %s", r.At.Format("15:04:05.000"), r.Process, r.Method, r.Path)
	if len(r.Query) > 0 {
		line += "?" + r.Query.Encode()
	}
	return line + fmt.Sprintf(" (%s %s %d %s) %d", r.App, r.Auth, r.Installation, groupCancelPermissionText(r.Permissions), r.Status)
}

func groupCancelPermissionText(permissions map[string]string) string {
	pairs := make([]string, 0, len(permissions))
	for _, name := range slices.Sorted(maps.Keys(permissions)) {
		pairs = append(pairs, name+":"+permissions[name])
	}
	return strings.Join(pairs, ",")
}

func groupCancelNeed(kind string) (permission, level string, gated bool) {
	switch kind {
	case "list", "run":
		return "actions", "read", true
	case "ref", "compare":
		return "contents", "read", true
	case "cancel":
		return "actions", "write", true
	}
	return "", "", false
}

func groupCancelGrants(held map[string]string, permission, level string) bool {
	return held[permission] == level || held[permission] == "write"
}

func groupCancelWiden(held map[string]string, permission, level string) {
	if !groupCancelGrants(held, permission, level) {
		held[permission] = level
	}
}

func (r groupCancelRequest) branch() string {
	return strings.TrimPrefix(r.Path, groupCancelRepoPath+"/git/ref/heads/")
}

type groupCancelGitHub struct {
	t      *testing.T
	server *httptest.Server
	apps   []*groupCancelApp
	reset  int64

	mu       sync.Mutex
	runs     []groupCancelRun
	tokens   map[string]groupCancelToken
	requests []groupCancelRequest
}

func startGroupCancelGitHub(t *testing.T, primary, cancel *rsa.PublicKey) *groupCancelGitHub {
	t.Helper()
	g := &groupCancelGitHub{
		t: t,
		apps: []*groupCancelApp{
			{name: "primary", clientID: groupCancelPrimaryClientID, id: groupCancelPrimaryAppID, installation: groupCancelPrimaryInstallation, key: primary,
				grant: map[string]string{"actions": "read", "checks": "read", "contents": "read", "pull_requests": "read", "metadata": "read"}},
			{name: "cancel", clientID: groupCancelAppClientID, id: groupCancelAppID, installation: groupCancelAppInstallation, key: cancel,
				grant: map[string]string{"actions": "write", "contents": "read", "metadata": "read"}},
		},
		reset:  time.Now().Add(time.Hour).Unix(),
		runs:   groupCancelRuns(time.Now()),
		tokens: map[string]groupCancelToken{},
	}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *groupCancelGitHub) add(runs ...groupCancelRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs = append(g.runs, runs...)
}

func (g *groupCancelGitHub) workflowRuns() []groupCancelRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.runs)
}

func (g *groupCancelGitHub) sent() []groupCancelRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

func (g *groupCancelGitHub) where(keep func(groupCancelRequest) bool) []groupCancelRequest {
	var kept []groupCancelRequest
	for _, r := range g.sent() {
		if keep(r) {
			kept = append(kept, r)
		}
	}
	return kept
}

func (g *groupCancelGitHub) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		g.t.Errorf("read the body of %s %s: %v", r.Method, r.URL.Path, err)
	}
	req := groupCancelRequest{At: time.Now(), Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), App: "none", Auth: "none"}
	if name, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); ok && slices.Contains(groupCancelProcesses, name) {
		req.Process, req.Path = name, "/"+rest
	}
	var named int64
	req.Kind, named = groupCancelKind(req.Method, req.Path)
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	app := g.signer(bearer)
	g.mu.Lock()
	token, minted := g.tokens[bearer]
	switch {
	case app != nil:
		req.App, req.Auth = app.name, "app_jwt"
		if req.Kind == "grant" || req.Kind == "mint" {
			req.Installation = named
		}
	case minted:
		req.App, req.Auth, req.Installation = token.app.name, "installation_token", token.app.installation
		req.Token, req.Permissions = bearer, token.permissions
	}
	if req.Kind == "run" || req.Kind == "cancel" {
		req.Run = named
	}
	req.Remaining = groupCancelRateLimit - int64(len(g.requests)) - 1
	g.requests = append(g.requests, req)
	index := len(g.requests) - 1
	g.mu.Unlock()

	header := w.Header()
	header.Set("X-RateLimit-Limit", strconv.Itoa(groupCancelRateLimit))
	header.Set("X-RateLimit-Remaining", strconv.FormatInt(req.Remaining, 10))
	header.Set("X-RateLimit-Used", strconv.FormatInt(groupCancelRateLimit-req.Remaining, 10))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(g.reset, 10))
	header.Set("X-RateLimit-Resource", "core")
	if req.Kind == "list" && req.Query.Get("branch") == groupB.branch() || req.Kind == "run" && req.Run == groupBRun {
		select {
		case <-time.After(groupCancelLookupLatency):
		case <-r.Context().Done():
		}
	}
	status, answer := g.answer(req, app, body)
	g.mu.Lock()
	g.requests[index].Status = status
	g.mu.Unlock()
	w.WriteHeader(status)
	if answer != nil {
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			g.t.Errorf("encode the answer to %s: %v", req, err)
		}
	}
}

func groupCancelKind(method, path string) (string, int64) {
	get, post := method == http.MethodGet, method == http.MethodPost
	switch {
	case get && path == "/app":
		return "app", 0
	case get && path == "/app/installations":
		return "installations", 0
	case get && path == "/app/hook/deliveries":
		return "sweep", 0
	case get && path == groupCancelRepoPath+"/installation":
		return "installation", 0
	case get && path == groupCancelRepoPath+"/actions/workflows/"+groupCancelWorkflow+"/runs":
		return "list", 0
	case get && strings.HasPrefix(path, groupCancelRepoPath+"/git/ref/heads/"):
		return "ref", 0
	case get && strings.HasPrefix(path, groupCancelRepoPath+"/compare/"):
		return "compare", 0
	}
	if rest, ok := strings.CutPrefix(path, "/app/installations/"); ok {
		id, suffix, _ := strings.Cut(rest, "/")
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			switch {
			case get && suffix == "":
				return "grant", n
			case post && suffix == "access_tokens":
				return "mint", n
			}
		}
	}
	if rest, ok := strings.CutPrefix(path, groupCancelRepoPath+"/actions/runs/"); ok {
		id, suffix, _ := strings.Cut(rest, "/")
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			switch {
			case get && suffix == "":
				return "run", n
			case post && suffix == "force-cancel":
				return "cancel", n
			}
		}
	}
	return "other", 0
}

func (g *groupCancelGitHub) signer(bearer string) *groupCancelApp {
	for _, app := range g.apps {
		if issuer, ok := githubtest.JWTIssuer(bearer, app.key); ok && issuer == app.clientID {
			return app
		}
	}
	return nil
}

func (g *groupCancelGitHub) answer(req groupCancelRequest, app *groupCancelApp, body []byte) (int, any) {
	notFound := map[string]any{"message": "Not Found", "documentation_url": "https://docs.github.com/rest"}
	switch req.Kind {
	case "app", "installations", "sweep", "installation", "grant", "mint":
		if app == nil {
			return http.StatusUnauthorized, map[string]any{"message": "A JSON web token could not be decoded"}
		}
	case "list", "run", "ref", "compare", "cancel":
		if req.Auth != "installation_token" {
			return http.StatusUnauthorized, map[string]any{"message": "Bad credentials"}
		}
		if permission, level, _ := groupCancelNeed(req.Kind); !groupCancelGrants(req.Permissions, permission, level) {
			return http.StatusForbidden, map[string]any{"message": "Resource not accessible by integration", "documentation_url": "https://docs.github.com/rest"}
		}
	}
	installation := func() map[string]any {
		return map[string]any{"id": app.installation, "app_id": app.id, "app_slug": app.name, "account": map[string]any{"login": groupCancelOwner},
			"permissions": app.grant}
	}
	switch req.Kind {
	case "app":
		return http.StatusOK, map[string]any{"id": app.id, "slug": app.name, "name": app.name}
	case "installations", "sweep":
		return http.StatusOK, []any{}
	case "installation":
		return http.StatusOK, installation()
	case "grant":
		if req.Installation != app.installation {
			return http.StatusNotFound, notFound
		}
		return http.StatusOK, installation()
	case "mint":
		if req.Installation != app.installation {
			return http.StatusNotFound, notFound
		}
		return g.mint(req, app, body)
	case "list":
		return g.list(req)
	case "run", "cancel":
		g.mu.Lock()
		found := slices.IndexFunc(g.runs, func(run groupCancelRun) bool { return run.ID == req.Run })
		var run groupCancelRun
		if found >= 0 {
			run = g.runs[found]
		}
		g.mu.Unlock()
		switch {
		case found < 0:
			return http.StatusNotFound, notFound
		case req.Kind == "cancel":
			return http.StatusAccepted, nil
		}
		return http.StatusOK, run.shape()
	case "ref":
		branch := req.branch()
		sha := map[string]string{"main": groupCancelMainSHA, "release": groupCancelReleaseSHA}[branch]
		if sha == "" {
			return http.StatusNotFound, map[string]any{"message": "Not Found", "documentation_url": "https://docs.github.com/rest/git/refs#get-a-reference", "status": "404"}
		}
		return http.StatusOK, map[string]any{
			"ref": "refs/heads/" + branch, "node_id": "REF_" + branch,
			"url":    "https://api.github.com" + groupCancelRepoPath + "/git/refs/heads/" + branch,
			"object": map[string]any{"sha": sha, "type": "commit", "url": "https://api.github.com" + groupCancelRepoPath + "/git/commits/" + sha},
		}
	case "compare":
		return http.StatusOK, map[string]any{"status": "diverged", "ahead_by": 2, "behind_by": 5, "total_commits": 2}
	}
	return http.StatusNotFound, notFound
}

func (g *groupCancelGitHub) mint(req groupCancelRequest, app *groupCancelApp, body []byte) (int, any) {
	var asked struct {
		Repositories  []string          `json:"repositories"`
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal(body, &asked); err != nil {
		g.t.Errorf("decode the body of %s: %v", req, err)
		return http.StatusUnprocessableEntity, map[string]any{"message": "Problems parsing JSON"}
	}
	if app.name == "cancel" {
		within := len(asked.Permissions) > 0
		for name, level := range asked.Permissions {
			within = within && groupCancelGrants(app.grant, name, level)
		}
		if !within || !slices.Equal(asked.Repositories, []string{groupCancelName}) || len(asked.RepositoryIDs) != 0 {
			g.t.Errorf("%s asked for %s; the cancel App mints tokens of %s alone, by its name, each naming permissions its installation grants", req, body, groupCancelName)
			return http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"}
		}
	}
	permissions := maps.Clone(asked.Permissions)
	if len(permissions) == 0 {
		permissions = maps.Clone(app.grant)
	}
	permissions["metadata"] = "read"
	g.mu.Lock()
	token := fmt.Sprintf("ghs_%s_%d", app.name, len(g.tokens)+1)
	g.tokens[token] = groupCancelToken{app: app, permissions: permissions}
	g.mu.Unlock()
	answer := map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"permissions": permissions, "repository_selection": "all"}
	if len(asked.Repositories) > 0 || len(asked.RepositoryIDs) > 0 {
		answer["repository_selection"] = "selected"
		answer["repositories"] = []map[string]any{{"id": groupCancelRepoID, "full_name": groupCancelRepo}}
	}
	return http.StatusCreated, answer
}

func (g *groupCancelGitHub) list(req groupCancelRequest) (int, any) {
	q := req.Query
	since, until, ok := strings.Cut(q.Get("created"), "..")
	from, fromErr := time.Parse(time.RFC3339, since)
	to, toErr := time.Parse(time.RFC3339, until)
	perPage, perPageErr := strconv.Atoi(q.Get("per_page"))
	page, pageErr := strconv.Atoi(q.Get("page"))
	if !ok || fromErr != nil || toErr != nil || perPageErr != nil || pageErr != nil || perPage < 1 || page < 1 || q.Get("event") == "" {
		g.t.Errorf("%s: a listing names its event, its creation window, its page size and its page", req)
		return http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed"}
	}
	g.mu.Lock()
	var matched []groupCancelRun
	for _, run := range g.runs {
		created := run.Created.Truncate(time.Second)
		if run.event() != q.Get("event") || q.Has("status") && run.Status != q.Get("status") ||
			q.Has("branch") && run.Branch != q.Get("branch") || q.Has("head_sha") && run.Head != q.Get("head_sha") ||
			created.Before(from) || created.After(to) {
			continue
		}
		matched = append(matched, run)
	}
	g.mu.Unlock()
	slices.SortFunc(matched, func(a, b groupCancelRun) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(b.ID, a.ID))
	})
	start, end := min((page-1)*perPage, len(matched)), min(page*perPage, len(matched))
	runs := make([]map[string]any, 0, end-start)
	for _, run := range matched[start:end] {
		runs = append(runs, run.shape())
	}
	return http.StatusOK, map[string]any{"total_count": len(matched), "workflow_runs": runs}
}
