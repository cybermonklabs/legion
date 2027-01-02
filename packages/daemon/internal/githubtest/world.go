package githubtest

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type App struct {
	Slug   string
	ID     int64
	Login  string
	Role   string
	Owners map[string]string
}

type Repo struct {
	Owner, Name   string
	Private       bool
	DefaultBranch string
	Files         map[string]map[string]string
	Pulls         []Pull
	Issues        []int
}

type Pull struct {
	Number  int
	Title   string
	Head    string
	HeadRef string
	Base    string
	State   string
}

type WorldSpec struct {
	Apps               []App
	Repos              []Repo
	AllowAll           bool
	IgnoreRepositories bool
}

var (
	ErrNotInstalled = errors.New("the App is not installed on the owner")
	ErrNotHeld      = errors.New("the installation does not hold a repository the token names")
)

type Grant struct {
	Token        string
	App          string
	Login        string
	Owner        string
	Access       string
	Repositories []string
	Installation int64
}

func (g Grant) reaches(repo *repoState) bool {
	if !strings.EqualFold(g.Owner, repo.Owner) {
		return false
	}
	return len(g.Repositories) == 0 || slices.Contains(g.Repositories, strings.ToLower(repo.Name))
}

type Comment struct {
	ID     int64
	Body   string
	Author string
}

type Review struct {
	ID       int64
	Body     string
	Author   string
	State    string
	CommitID string
}

type Recorded struct {
	Method, Path, Query string
	Body                []byte
	Via                 string
	Host                string
	Token               string
	App, Owner, Access  string
	Status              int
}

type World struct {
	t                  testing.TB
	allowAll           bool
	ignoreRepositories bool
	server             *httptest.Server
	socket             string

	mu            sync.Mutex
	apps          map[string]App
	repos         map[string]*repoState
	grants        map[string]Grant
	installations map[string]int64
	nextID        int64
	requests      []Recorded
	onWrite       func(Recorded)
}

type repoState struct {
	Repo
	id       int64
	pulls    map[int]*Pull
	issues   map[int]bool
	comments map[int][]Comment
	reviews  map[int][]Review
}

func NewWorld(t testing.TB, spec WorldSpec) *World {
	t.Helper()
	w := &World{
		t: t, allowAll: spec.AllowAll, ignoreRepositories: spec.IgnoreRepositories,
		apps: map[string]App{}, repos: map[string]*repoState{}, grants: map[string]Grant{},
		installations: map[string]int64{}, nextID: 1_000_000,
	}
	for _, app := range spec.Apps {
		w.apps[app.Slug] = app
	}
	for _, repo := range spec.Repos {
		state := &repoState{
			Repo: repo, id: w.newID(), pulls: map[int]*Pull{}, issues: map[int]bool{},
			comments: map[int][]Comment{}, reviews: map[int][]Review{},
		}
		for i := range repo.Pulls {
			pull := repo.Pulls[i]
			state.pulls[pull.Number] = &pull
		}
		for _, number := range repo.Issues {
			state.issues[number] = true
		}
		w.repos[repoKey(repo.Owner, repo.Name)] = state
	}
	w.server = httptest.NewServer(w.handler("tcp"))
	t.Cleanup(w.server.Close)
	dir, err := os.MkdirTemp("/tmp", "world-")
	if err != nil {
		t.Fatalf("make the World's socket directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	w.socket = filepath.Join(dir, "github.sock")
	listener, err := net.Listen("unix", w.socket)
	if err != nil {
		t.Fatalf("listen on %s: %v", w.socket, err)
	}
	socketServer := &http.Server{Handler: w.handler("socket")}
	go socketServer.Serve(listener)
	t.Cleanup(func() { socketServer.Close() })
	return w
}

func (w *World) URL() string { return w.server.URL }

func (w *World) Socket() string { return w.socket }

func (w *World) Token(slug, owner string, read bool, repositories ...string) (Grant, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	app, ok := w.apps[slug]
	if !ok {
		return Grant{}, fmt.Errorf("the World has no App %s", slug)
	}
	installed, access := "", ""
	for account, may := range app.Owners {
		if strings.EqualFold(account, owner) {
			installed, access = account, may
		}
	}
	if installed == "" {
		return Grant{}, fmt.Errorf("%w: %s on %s", ErrNotInstalled, slug, owner)
	}
	if w.ignoreRepositories {
		repositories = nil
	}
	var reached []string
	for _, name := range repositories {
		if w.repos[repoKey(installed, name)] == nil {
			return Grant{}, fmt.Errorf("%w: %s holds no repository %s", ErrNotHeld, installed, name)
		}
		reached = append(reached, strings.ToLower(name))
	}
	if read {
		access = "read"
	}
	grant := Grant{
		Token: "ghs_" + randomText(36), App: app.Slug, Login: app.Login, Owner: installed, Access: access,
		Repositories: reached, Installation: w.installation(app.Slug, installed),
	}
	w.grants[grant.Token] = grant
	return grant, nil
}

func (w *World) installation(slug, owner string) int64 {
	key := slug + "@" + strings.ToLower(owner)
	id, ok := w.installations[key]
	if !ok {
		id = w.newID()
		w.installations[key] = id
	}
	return id
}

func (w *World) InstalledOwners(slug string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var owners []string
	for owner := range w.apps[slug].Owners {
		owners = append(owners, strings.ToLower(owner))
	}
	slices.Sort(owners)
	return owners
}

func (w *World) AppOfRole(role string) (App, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, app := range w.apps {
		if app.Role == role {
			return app, true
		}
	}
	return App{}, false
}

func (w *World) Comments(owner, repo string, number int) []Comment {
	w.mu.Lock()
	defer w.mu.Unlock()
	if state := w.repos[repoKey(owner, repo)]; state != nil {
		return slices.Clone(state.comments[number])
	}
	return nil
}

func (w *World) Reviews(owner, repo string, number int) []Review {
	w.mu.Lock()
	defer w.mu.Unlock()
	if state := w.repos[repoKey(owner, repo)]; state != nil {
		return slices.Clone(state.reviews[number])
	}
	return nil
}

func (w *World) MoveHead(owner, repo string, number int, sha string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	state := w.repos[repoKey(owner, repo)]
	if state == nil || state.pulls[number] == nil {
		w.t.Errorf("the World holds no pull request %s/%s#%d to move", owner, repo, number)
		return
	}
	state.pulls[number].Head = sha
}

func (w *World) OnWrite(hook func(Recorded)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.onWrite = hook
}

func (w *World) Requests() []Recorded {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.requests)
}

type answer struct {
	status int
	body   any
	write  bool
	link   string
}

func (w *World) handler(via string) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			w.t.Errorf("read the body of %s %s: %v", r.Method, r.URL.Path, err)
		}
		record := Recorded{
			Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Body: body, Via: via, Host: r.Host,
			Token: requestToken(r),
		}
		w.mu.Lock()
		grant, minted := w.grants[record.Token]
		if minted {
			record.App, record.Owner, record.Access = grant.App, grant.Owner, grant.Access
		}
		reply, routed := w.route(r.Method, r.URL.Path, r.URL.Query(), body, record.Token != "" && minted, grant)
		w.mu.Unlock()
		if !routed {
			record.Status = http.StatusNotFound
			w.mu.Lock()
			w.requests = append(w.requests, record)
			w.mu.Unlock()
			Unexpected(w.t, rw, r)
			return
		}
		record.Status = reply.status
		w.mu.Lock()
		w.requests = append(w.requests, record)
		hook := w.onWrite
		w.mu.Unlock()
		if reply.write && hook != nil {
			hook(record)
		}
		rw.Header().Set("Content-Type", "application/json; charset=utf-8")
		rw.Header().Set("X-Github-Api-Version-Selected", "2022-11-28")
		if reply.link != "" {
			rw.Header().Set("Link", reply.link)
		}
		rw.WriteHeader(reply.status)
		if reply.body != nil {
			if err := json.NewEncoder(rw).Encode(reply.body); err != nil {
				w.t.Errorf("write the answer to %s %s: %v", r.Method, r.URL.Path, err)
			}
		}
	})
}

const (
	docRepo          = "https://docs.github.com/rest/repos/repos#get-a-repository"
	docContents      = "https://docs.github.com/rest/repos/contents#get-repository-content"
	docPull          = "https://docs.github.com/rest/pulls/pulls#get-a-pull-request"
	docReviews       = "https://docs.github.com/rest/pulls/reviews#list-reviews-for-a-pull-request"
	docReviewCreate  = "https://docs.github.com/rest/pulls/reviews#create-a-review-for-a-pull-request"
	docComments      = "https://docs.github.com/rest/issues/comments#list-issue-comments"
	docCommentCreate = "https://docs.github.com/rest/issues/comments#create-an-issue-comment"
)

func (w *World) route(method, urlPath string, query map[string][]string, body []byte, authorized bool, grant Grant) (reply answer, routed bool) {
	if method == http.MethodGet && urlPath == "/installation/repositories" {
		return w.installationRepositories(query, authorized, grant), true
	}
	parts := strings.Split(strings.TrimPrefix(urlPath, "/"), "/")
	if len(parts) < 3 || parts[0] != "repos" {
		return answer{}, false
	}
	owner, name, rest := parts[1], parts[2], parts[3:]
	var doc string
	var serve func(*repoState) answer
	write := method == http.MethodPost || method == http.MethodPut
	switch {
	case len(rest) == 0 && method == http.MethodGet:
		doc, serve = docRepo, func(repo *repoState) answer { return answer{status: http.StatusOK, body: w.repoJSON(repo)} }
	case len(rest) >= 2 && rest[0] == "contents" && method == http.MethodGet:
		file := strings.Join(rest[1:], "/")
		ref := ""
		if refs := query["ref"]; len(refs) > 0 {
			ref = refs[0]
		}
		doc, serve = docContents, func(repo *repoState) answer { return w.contents(repo, file, ref) }
	case len(rest) >= 2 && rest[0] == "contents" && method == http.MethodPut:
		file := strings.Join(rest[1:], "/")
		doc, serve = docContents, func(repo *repoState) answer { return w.staleContentsUpdate(repo, file, body) }
	case len(rest) == 2 && rest[0] == "pulls" && method == http.MethodGet:
		doc, serve = docPull, w.withPull(rest[1], docPull, func(repo *repoState, pull *Pull) answer {
			return answer{status: http.StatusOK, body: w.pullJSON(repo, pull)}
		})
	case len(rest) == 3 && rest[0] == "pulls" && rest[2] == "reviews" && method == http.MethodGet:
		doc, serve = docReviews, w.withPull(rest[1], docReviews, func(repo *repoState, pull *Pull) answer {
			list := []any{}
			for _, review := range repo.reviews[pull.Number] {
				list = append(list, w.reviewJSON(repo, pull.Number, review))
			}
			return answer{status: http.StatusOK, body: list}
		})
	case len(rest) == 3 && rest[0] == "pulls" && rest[2] == "reviews" && method == http.MethodPost:
		doc, serve = docReviewCreate, w.withPull(rest[1], docReviewCreate, func(repo *repoState, pull *Pull) answer {
			return w.createReview(repo, pull, body, grant)
		})
	case len(rest) == 3 && rest[0] == "issues" && rest[2] == "comments" && (method == http.MethodGet || method == http.MethodPost):
		if write {
			doc = docCommentCreate
		} else {
			doc = docComments
		}
		serve = w.withIssue(rest[1], doc, func(repo *repoState, number int) answer {
			if !write {
				list := []any{}
				for _, comment := range repo.comments[number] {
					list = append(list, w.commentJSON(repo, number, comment))
				}
				return answer{status: http.StatusOK, body: list}
			}
			return w.createComment(repo, number, body, grant)
		})
	default:
		return answer{}, false
	}
	if !authorized {
		return answer{status: http.StatusUnauthorized, body: refusal(http.StatusUnauthorized, "Bad credentials", "https://docs.github.com/rest")}, true
	}
	repo := w.repos[repoKey(owner, name)]
	reached := repo != nil && grant.reaches(repo)
	if repo == nil || (repo.Private && !reached) {
		return answer{status: http.StatusNotFound, body: refusal(http.StatusNotFound, "Not Found", doc)}, true
	}
	if write && !w.allowAll && (!reached || grant.Access != "write") {
		return answer{status: http.StatusForbidden, body: refusal(http.StatusForbidden, "Resource not accessible by integration", doc)}, true
	}
	return serve(repo), true
}

func (w *World) installationRepositories(query map[string][]string, authorized bool, grant Grant) answer {
	if !authorized {
		return answer{status: http.StatusUnauthorized, body: refusal(http.StatusUnauthorized, "Bad credentials", docRepo)}
	}
	var names []string
	for name, repo := range w.repos {
		if grant.reaches(repo) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	readPositive := func(name string, fallback int) int {
		if values := query[name]; len(values) == 1 {
			if n, err := strconv.Atoi(values[0]); err == nil && n > 0 {
				return n
			}
		}
		return fallback
	}
	perPage := min(readPositive("per_page", 30), 100)
	page := readPositive("page", 1)
	start := len(names)
	if page-1 <= len(names)/perPage {
		start = (page - 1) * perPage
	}
	end := min(start+perPage, len(names))
	repos := make([]map[string]any, 0, end-start)
	for _, name := range names[start:end] {
		repos = append(repos, w.repoJSON(w.repos[name]))
	}
	reply := answer{status: http.StatusOK, body: map[string]any{"total_count": len(names), "repositories": repos}}
	if end < len(names) {
		reply.link = fmt.Sprintf("<%s/installation/repositories?per_page=%d&page=%d>; rel=\"next\"", w.URL(), perPage, page+1)
	}
	return reply
}

func (w *World) staleContentsUpdate(repo *repoState, file string, body []byte) answer {
	var request struct {
		Branch string `json:"branch"`
		SHA    string `json:"sha"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return answer{status: http.StatusBadRequest, body: refusal(http.StatusBadRequest, "Invalid request", docContents)}
	}
	if request.Branch == "" {
		request.Branch = repo.DefaultBranch
	}
	content, exists := repo.Files[request.Branch][file]
	if exists && request.SHA != blobSHA(content) {
		return answer{status: http.StatusConflict, body: refusal(http.StatusConflict, "The file's SHA does not match", docContents)}
	}
	return w.uncaptured("update repository contents", "an update with the file's current SHA or no existing file", docContents)
}

func (w *World) withPull(number, doc string, serve func(*repoState, *Pull) answer) func(*repoState) answer {
	return func(repo *repoState) answer {
		n, err := strconv.Atoi(number)
		if err != nil || repo.pulls[n] == nil {
			return answer{status: http.StatusNotFound, body: refusal(http.StatusNotFound, "Not Found", doc)}
		}
		return serve(repo, repo.pulls[n])
	}
}

func (w *World) withIssue(number, doc string, serve func(*repoState, int) answer) func(*repoState) answer {
	return func(repo *repoState) answer {
		n, err := strconv.Atoi(number)
		if err != nil || (repo.pulls[n] == nil && !repo.issues[n]) {
			return answer{status: http.StatusNotFound, body: refusal(http.StatusNotFound, "Not Found", doc)}
		}
		return serve(repo, n)
	}
}

func (w *World) contents(repo *repoState, file, ref string) answer {
	if ref == "" {
		ref = repo.DefaultBranch
	}
	content, ok := repo.Files[ref][file]
	if !ok {
		return answer{status: http.StatusNotFound, body: refusal(http.StatusNotFound, "Not Found", docContents)}
	}
	api := "https://api.github.com/repos/" + repo.Owner + "/" + repo.Name
	site := "https://github.com/" + repo.Owner + "/" + repo.Name
	sha := blobSHA(content)
	self := api + "/contents/" + file + "?ref=" + ref
	return answer{status: http.StatusOK, body: map[string]any{
		"name": path.Base(file), "path": file, "sha": sha, "size": len(content),
		"url": self, "html_url": site + "/blob/" + ref + "/" + file, "git_url": api + "/git/blobs/" + sha,
		"download_url": "https://raw.githubusercontent.com/" + repo.Owner + "/" + repo.Name + "/" + ref + "/" + file,
		"type":         "file", "content": wrappedBase64(content), "encoding": "base64",
		"_links": map[string]any{"self": self, "git": api + "/git/blobs/" + sha, "html": site + "/blob/" + ref + "/" + file},
	}}
}

func (w *World) createReview(repo *repoState, pull *Pull, body []byte, grant Grant) answer {
	var request struct {
		Body     string `json:"body"`
		Event    string `json:"event"`
		CommitID string `json:"commit_id"`
	}
	if err := json.Unmarshal(body, &request); err != nil && len(body) > 0 {
		w.t.Errorf("the World cannot read the review request %s: %v", body, err)
	}
	states := map[string]string{"": "PENDING", "APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}
	state, ok := states[request.Event]
	if !ok {
		w.t.Errorf("the World serves no review event %q", request.Event)
		return answer{status: http.StatusUnprocessableEntity, body: refusal(http.StatusUnprocessableEntity, "Unprocessable Entity", docReviewCreate)}
	}
	route := fmt.Sprintf("POST /repos/%s/%s/pulls/%d/reviews", repo.Owner, repo.Name, pull.Number)
	if request.Body == "" && (state == "COMMENTED" || state == "CHANGES_REQUESTED") {
		return w.uncaptured(route, "a "+request.Event+" review with no body", docReviewCreate)
	}
	if slices.ContainsFunc(repo.reviews[pull.Number], func(review Review) bool {
		return review.State == "PENDING" && review.Author == grant.Login
	}) {
		return w.uncaptured(route, "a review of "+grant.Login+" while its pending review is open", docReviewCreate)
	}
	if request.CommitID == "" {
		request.CommitID = pull.Head
	}
	review := Review{ID: w.newID(), Body: request.Body, Author: grant.Login, State: state, CommitID: request.CommitID}
	repo.reviews[pull.Number] = append(repo.reviews[pull.Number], review)
	return answer{status: http.StatusOK, body: w.reviewJSON(repo, pull.Number, review), write: true}
}

func (w *World) uncaptured(route, what, doc string) answer {
	w.t.Errorf("%s: the World holds no capture of GitHub's refusal of %s (422)", route, what)
	return answer{status: http.StatusUnprocessableEntity, body: refusal(http.StatusUnprocessableEntity, "Unprocessable Entity", doc)}
}

func (w *World) createComment(repo *repoState, number int, body []byte, grant Grant) answer {
	var request struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		w.t.Errorf("the World cannot read the comment request %s: %v", body, err)
	}
	if request.Body == "" {
		return w.uncaptured(fmt.Sprintf("POST /repos/%s/%s/issues/%d/comments", repo.Owner, repo.Name, number), "a comment with no body", docCommentCreate)
	}
	comment := Comment{ID: w.newID(), Body: request.Body, Author: grant.Login}
	repo.comments[number] = append(repo.comments[number], comment)
	return answer{status: http.StatusCreated, body: w.commentJSON(repo, number, comment), write: true}
}

func (w *World) repoJSON(repo *repoState) map[string]any {
	visibility := "public"
	if repo.Private {
		visibility = "private"
	}
	return map[string]any{
		"id": repo.id, "node_id": nodeID("R_", repo.id), "name": repo.Name, "full_name": repo.Owner + "/" + repo.Name,
		"private": repo.Private, "visibility": visibility, "owner": accountJSON(repo.Owner, "Organization", ""),
		"html_url": "https://github.com/" + repo.Owner + "/" + repo.Name, "description": nil, "fork": false,
		"url": "https://api.github.com/repos/" + repo.Owner + "/" + repo.Name, "default_branch": repo.DefaultBranch,
		"archived": false, "disabled": false,
		"permissions": map[string]any{"admin": false, "maintain": false, "push": false, "triage": false, "pull": false},
	}
}

const pullUpdated = "2026-12-18T07:06:36Z"

func (w *World) pullJSON(repo *repoState, pull *Pull) map[string]any {
	api := "https://api.github.com/repos/" + repo.Owner + "/" + repo.Name
	id := repo.id*1000 + int64(pull.Number)
	side := func(ref, sha string) map[string]any {
		return map[string]any{"label": repo.Owner + ":" + ref, "ref": ref, "sha": sha, "repo": w.repoJSON(repo)}
	}
	var closed, mergeable any
	mergeableState := "unknown"
	if pull.State == "closed" {
		closed = pullUpdated
	} else {
		mergeable, mergeableState = true, "clean"
	}
	return map[string]any{
		"url": api + "/pulls/" + strconv.Itoa(pull.Number), "id": id, "node_id": nodeID("PR_", id),
		"html_url": "https://github.com/" + repo.Owner + "/" + repo.Name + "/pull/" + strconv.Itoa(pull.Number),
		"number":   pull.Number, "state": pull.State, "locked": false, "title": pull.Title, "body": nil,
		"user": accountJSON(repo.Owner, "Organization", ""), "draft": false, "merged": false,
		"head": side(pull.HeadRef, pull.Head), "base": side(pull.Base, fakeSHA(repo.Owner+"/"+repo.Name+"@"+pull.Base)),
		"updated_at": pullUpdated, "closed_at": closed, "merged_at": nil,
		"mergeable": mergeable, "mergeable_state": mergeableState,
		"merge_commit_sha":    fakeSHA(repo.Owner + "/" + repo.Name + "#" + strconv.Itoa(pull.Number) + "@" + pull.Head),
		"requested_reviewers": []any{}, "requested_teams": []any{},
	}
}

func (w *World) reviewJSON(repo *repoState, number int, review Review) map[string]any {
	site := "https://github.com/" + repo.Owner + "/" + repo.Name + "/pull/" + strconv.Itoa(number) + "#pullrequestreview-" + strconv.FormatInt(review.ID, 10)
	pull := "https://api.github.com/repos/" + repo.Owner + "/" + repo.Name + "/pulls/" + strconv.Itoa(number)
	answer := map[string]any{
		"id": review.ID, "node_id": nodeID("PRR_", review.ID), "user": w.botJSON(review.Author),
		"body": review.Body, "state": review.State, "html_url": site, "pull_request_url": pull,
		"author_association": "NONE", "commit_id": review.CommitID,
		"_links": map[string]any{"html": map[string]any{"href": site}, "pull_request": map[string]any{"href": pull}},
	}
	if review.State != "PENDING" {
		answer["submitted_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	return answer
}

func (w *World) commentJSON(repo *repoState, number int, comment Comment) map[string]any {
	api := "https://api.github.com/repos/" + repo.Owner + "/" + repo.Name
	kind := "issues"
	if repo.pulls[number] != nil {
		kind = "pull"
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return map[string]any{
		"url": api + "/issues/comments/" + strconv.FormatInt(comment.ID, 10), "id": comment.ID,
		"node_id":   nodeID("IC_", comment.ID),
		"html_url":  "https://github.com/" + repo.Owner + "/" + repo.Name + "/" + kind + "/" + strconv.Itoa(number) + "#issuecomment-" + strconv.FormatInt(comment.ID, 10),
		"issue_url": api + "/issues/" + strconv.Itoa(number), "user": w.botJSON(comment.Author),
		"created_at": now, "updated_at": now, "author_association": "NONE", "body": comment.Body,
	}
}

func (w *World) botJSON(login string) map[string]any {
	for _, app := range w.apps {
		if app.Login == login {
			return accountJSON(login, "Bot", app.Slug)
		}
	}
	return accountJSON(login, "User", "")
}

func accountJSON(login, kind, slug string) map[string]any {
	id := int64(fakeNumber(login))
	html := "https://github.com/" + login
	if slug != "" {
		html = "https://github.com/apps/" + slug
	}
	return map[string]any{
		"login": login, "id": id, "node_id": nodeID("U_", id), "type": kind, "site_admin": false,
		"url": "https://api.github.com/users/" + login, "html_url": html,
		"avatar_url": "https://avatars.githubusercontent.com/u/" + strconv.FormatInt(id, 10) + "?v=4",
	}
}

func refusal(status int, message, doc string) map[string]any {
	return map[string]any{"message": message, "documentation_url": doc, "status": strconv.Itoa(status)}
}

func requestToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	for _, scheme := range []string{"token ", "Bearer ", "bearer "} {
		if token, ok := strings.CutPrefix(header, scheme); ok {
			return strings.TrimSpace(token)
		}
	}
	return ""
}

func (w *World) newID() int64 {
	w.nextID++
	return w.nextID
}

func repoKey(owner, name string) string { return strings.ToLower(owner + "/" + name) }

func blobSHA(content string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content)))
	return hex.EncodeToString(sum[:])
}

func wrappedBase64(content string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(content))
	var lines strings.Builder
	for len(encoded) > 60 {
		lines.WriteString(encoded[:60] + "\n")
		encoded = encoded[60:]
	}
	if encoded != "" {
		lines.WriteString(encoded + "\n")
	}
	return lines.String()
}

func fakeSHA(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

func fakeNumber(text string) int {
	sum := sha1.Sum([]byte(text))
	return int(sum[0])<<16 | int(sum[1])<<8 | int(sum[2]) + 1
}

func nodeID(prefix string, id int64) string {
	return prefix + base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

func randomText(n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	random := make([]byte, n)
	if _, err := rand.Read(random); err != nil {
		panic(err)
	}
	for i, b := range random {
		random[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(random)
}
