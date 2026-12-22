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

// App is a GitHub App of the World, and the owners it is installed on.
type App struct {
	Slug  string
	ID    int64
	Login string // its bot login, "legion-implementer[bot]"
	// Role is the Legion App role it serves, "implement" or "review" (appauth.AppRole), which
	// worldauth.Source mints its tokens for.
	Role string
	// Owners holds, for each owner account the App is installed on, what its installation may do
	// there: "write" or "read".
	Owners map[string]string
}

// Repo is a repository of the World.
type Repo struct {
	Owner, Name   string
	Private       bool
	DefaultBranch string
	// Files holds, for each ref (a branch or a commit), the content of each path at it.
	Files  map[string]map[string]string
	Pulls  []Pull
	Issues []int // the numbers of its issues that are no pull request
}

// Pull is a pull request of a Repo.
type Pull struct {
	Number  int
	Title   string
	Head    string // the head commit
	HeadRef string // the head branch
	Base    string // the base branch
	State   string // "open" or "closed"
}

// WorldSpec is what a World starts with.
type WorldSpec struct {
	Apps  []App
	Repos []Repo
	// AllowAll makes no write refused: set only by a planted fault.
	AllowAll bool
	// IgnoreRepositories makes Token mint every token for all of its owner's repositories, whatever
	// it names: set only by a planted fault.
	IgnoreRepositories bool
}

var (
	// ErrNotInstalled is a token of an App the World has no installation of on the owner.
	ErrNotInstalled = errors.New("the App is not installed on the owner")
	// ErrNotHeld is a token naming a repository the owner's installation does not hold, which
	// GitHub's token exchange refuses (422).
	ErrNotHeld = errors.New("the installation does not hold a repository the token names")
)

// Grant is an installation token the World minted, and what it may do.
type Grant struct {
	Token  string
	App    string // the App's slug
	Login  string // the App's bot login
	Owner  string
	Access string // "write" or "read"
	// Repositories are the names of Owner's repositories the token reaches, lowercased, as a token
	// request's repositories narrow it; none is every repository of the installation, as GitHub
	// mints a token whose request names none.
	Repositories []string
	Installation int64
}

// reaches is whether the token reaches repo: a repository of its owner that it names, or any of
// its owner's where it names none.
func (g Grant) reaches(repo *repoState) bool {
	if !strings.EqualFold(g.Owner, repo.Owner) {
		return false
	}
	return len(g.Repositories) == 0 || slices.Contains(g.Repositories, strings.ToLower(repo.Name))
}

// Comment is an issue or pull request comment the World holds.
type Comment struct {
	ID     int64
	Body   string
	Author string // the login of its author
}

// Review is a pull request review the World holds.
type Review struct {
	ID       int64
	Body     string
	Author   string
	State    string // APPROVED, CHANGES_REQUESTED, COMMENTED or PENDING
	CommitID string
}

// Recorded is one request the World was sent, and its answer's status.
type Recorded struct {
	Method, Path, Query string
	Body                []byte
	Via                 string // "tcp" (URL) or "socket" (Socket)
	Host                string
	Token               string // the token the request carried, "" for none
	App, Owner, Access  string // the Grant of that token, "" for one the World did not mint
	Status              int
}

// World is a stateful stand-in GitHub, REST only: repositories with files, pull requests, reviews
// and issue comments, and Apps whose installation tokens may write one owner and only read another.
// Its routes are a closed list, each answered in the shape GitHub gives: the repository read the
// leak guard makes, a file's contents at a ref, a pull request, its reviews (list and create) and
// its or an issue's comments (list and create). Any other request fails the test naming its method
// and path, and is answered 404. A request with no token the World minted is 401, a read of a
// private repository the token does not reach (another owner's, or one of its owner's that a token
// naming repositories leaves out) is 404, and a write with a token that does not reach that
// repository or may only read gets GitHub's refusal (403, "Resource not accessible by integration",
// as testdata/captured holds it: README.md there, "The World's captures"). A write GitHub refuses
// with 422 fails the test naming the request, since no capture holds that answer: a COMMENT or
// REQUEST_CHANGES review with no body, any review of an App while its pending review on that pull
// request is open ("User can only have one pending review per pull request"), and a comment with no
// body. Known limit: the World keeps no commit history of a pull request, so it stores a review's
// commit_id as sent, where GitHub refuses one the pull request never held.
type World struct {
	t                  testing.TB
	allowAll           bool
	ignoreRepositories bool
	server             *httptest.Server
	socket             string

	mu            sync.Mutex
	apps          map[string]App        // by slug
	repos         map[string]*repoState // by lowercased owner/name
	grants        map[string]Grant      // by token
	installations map[string]int64      // by App slug and lowercased owner (installation)
	nextID        int64
	requests      []Recorded
	onWrite       func(Recorded)
}

// repoState is a Repo and the state the World keeps of it.
type repoState struct {
	Repo
	id       int64
	pulls    map[int]*Pull
	issues   map[int]bool
	comments map[int][]Comment
	reviews  map[int][]Review
}

// NewWorld starts the World on a TCP port (URL) and a unix socket (Socket); both close when the
// test ends.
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
	// A socket path holds at most 107 bytes, which a test's temporary directory can pass.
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

// URL is the World's address over TCP: the daemon's GitHub API base.
func (w *World) URL() string { return w.server.URL }

// Socket is the World's unix socket, which gh reaches as its http_unix_socket.
func (w *World) Socket() string { return w.socket }

// Token mints an installation token of the App slug on owner: one that may do what the App's
// installation there may do, or only read when read is set, and that reaches the repositories of
// owner it names, or all of them where it names none. It is ErrNotInstalled where the App is not
// installed on owner, and ErrNotHeld where it names a repository the World does not hold under
// owner. Each call mints a token of its own.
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

// installation is the id of the App slug's installation on owner: a fresh one the first time, under
// w.mu.
func (w *World) installation(slug, owner string) int64 {
	key := slug + "@" + strings.ToLower(owner)
	id, ok := w.installations[key]
	if !ok {
		id = w.newID()
		w.installations[key] = id
	}
	return id
}

// InstalledOwners are the owners the App slug is installed on, lowercased and sorted.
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

// AppOfRole is the World's App that serves role, "implement" or "review".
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

// Comments are the comments of issue or pull request number, oldest first.
func (w *World) Comments(owner, repo string, number int) []Comment {
	w.mu.Lock()
	defer w.mu.Unlock()
	if state := w.repos[repoKey(owner, repo)]; state != nil {
		return slices.Clone(state.comments[number])
	}
	return nil
}

// Reviews are the reviews of pull request number, oldest first.
func (w *World) Reviews(owner, repo string, number int) []Review {
	w.mu.Lock()
	defer w.mu.Unlock()
	if state := w.repos[repoKey(owner, repo)]; state != nil {
		return slices.Clone(state.reviews[number])
	}
	return nil
}

// MoveHead moves pull request number's head to sha, as a push to its branch does.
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

// OnWrite sets the hook run after a write is stored, before its answer is sent: a test stops the
// daemon there to show a write that landed is not made again.
func (w *World) OnWrite(hook func(Recorded)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.onWrite = hook
}

// Requests are the requests the World was sent, in the order it answered them.
func (w *World) Requests() []Recorded {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.requests)
}

// answer is what the World sends for one request: its status and its JSON body, nil for none.
type answer struct {
	status int
	body   any
	write  bool // a write the World stored
}

// handler serves the World's routes, recording each request as sent over via.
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
			w.t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			rw.WriteHeader(http.StatusNotFound)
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
		rw.WriteHeader(reply.status)
		if reply.body != nil {
			if err := json.NewEncoder(rw).Encode(reply.body); err != nil {
				w.t.Errorf("write the answer to %s %s: %v", r.Method, r.URL.Path, err)
			}
		}
	})
}

// Documentation addresses GitHub's refusals name, one per route.
const (
	docRepo          = "https://docs.github.com/rest/repos/repos#get-a-repository"
	docContents      = "https://docs.github.com/rest/repos/contents#get-repository-content"
	docPull          = "https://docs.github.com/rest/pulls/pulls#get-a-pull-request"
	docReviews       = "https://docs.github.com/rest/pulls/reviews#list-reviews-for-a-pull-request"
	docReviewCreate  = "https://docs.github.com/rest/pulls/reviews#create-a-review-for-a-pull-request"
	docComments      = "https://docs.github.com/rest/issues/comments#list-issue-comments"
	docCommentCreate = "https://docs.github.com/rest/issues/comments#create-an-issue-comment"
)

// route answers one request under w.mu; routed is false for a request no route of the World takes.
func (w *World) route(method, urlPath string, query map[string][]string, body []byte, authorized bool, grant Grant) (reply answer, routed bool) {
	parts := strings.Split(strings.TrimPrefix(urlPath, "/"), "/")
	if len(parts) < 3 || parts[0] != "repos" {
		return answer{}, false
	}
	owner, name, rest := parts[1], parts[2], parts[3:]
	var doc string
	var serve func(*repoState) answer
	write := method == http.MethodPost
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
	case len(rest) == 3 && rest[0] == "issues" && rest[2] == "comments" && (method == http.MethodGet || write):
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

// withPull is serve for the pull request number names, and 404 for one repo lacks.
func (w *World) withPull(number, doc string, serve func(*repoState, *Pull) answer) func(*repoState) answer {
	return func(repo *repoState) answer {
		n, err := strconv.Atoi(number)
		if err != nil || repo.pulls[n] == nil {
			return answer{status: http.StatusNotFound, body: refusal(http.StatusNotFound, "Not Found", doc)}
		}
		return serve(repo, repo.pulls[n])
	}
}

// withIssue is serve for the issue or pull request number names, and 404 for one repo lacks.
func (w *World) withIssue(number, doc string, serve func(*repoState, int) answer) func(*repoState) answer {
	return func(repo *repoState) answer {
		n, err := strconv.Atoi(number)
		if err != nil || (repo.pulls[n] == nil && !repo.issues[n]) {
			return answer{status: http.StatusNotFound, body: refusal(http.StatusNotFound, "Not Found", doc)}
		}
		return serve(repo, n)
	}
}

// contents is the file at path of ref, the default branch where ref is empty.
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

// createReview stores the review the request asks for, by grant's App: pending with no event, as
// GitHub keeps one.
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

// uncaptured fails the test for route, a write GitHub refuses as what says (422) and no capture holds
// the answer of, and answers it 422.
func (w *World) uncaptured(route, what, doc string) answer {
	w.t.Errorf("%s: the World holds no capture of GitHub's refusal of %s (422)", route, what)
	return answer{status: http.StatusUnprocessableEntity, body: refusal(http.StatusUnprocessableEntity, "Unprocessable Entity", doc)}
}

// createComment stores the comment the request asks for, by grant's App.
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

// repoJSON is a repository as GitHub's repository read answers it to an installation token.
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

// pullUpdated is the time the World names as each pull request's last update, and a closed one's
// close: it keeps no clock of its pull requests.
const pullUpdated = "2026-12-18T07:06:36Z"

// pullJSON is a pull request as GitHub's pull request read answers it. The World computes no merge
// state: an open pull request is mergeable and clean and a closed one's mergeability unknown, none is
// merged, and none has a review requested.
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

// reviewJSON is a review as GitHub's review create and list answer it; a pending review has no
// submitted_at.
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

// commentJSON is a comment as GitHub's comment create and list answer it.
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

// botJSON is the user GitHub names for an App's bot login, or for another login a test wrote.
func (w *World) botJSON(login string) map[string]any {
	for _, app := range w.apps {
		if app.Login == login {
			return accountJSON(login, "Bot", app.Slug)
		}
	}
	return accountJSON(login, "User", "")
}

// accountJSON is a GitHub account; an App's bot account links to the App's page.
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

// refusal is GitHub's error object: its message, the documentation of the route and the status as
// text.
func refusal(status int, message, doc string) map[string]any {
	return map[string]any{"message": message, "documentation_url": doc, "status": strconv.Itoa(status)}
}

// requestToken is the token of an `Authorization: token <t>` or `Bearer <t>` header.
func requestToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	for _, scheme := range []string{"token ", "Bearer ", "bearer "} {
		if token, ok := strings.CutPrefix(header, scheme); ok {
			return strings.TrimSpace(token)
		}
	}
	return ""
}

// newID is a fresh id of the World's objects, under w.mu or before the World serves.
func (w *World) newID() int64 {
	w.nextID++
	return w.nextID
}

// repoKey is the World's key of a repository: GitHub's names are case-insensitive.
func repoKey(owner, name string) string { return strings.ToLower(owner + "/" + name) }

// blobSHA is git's object id of content as a blob, which GitHub's contents read names as its sha.
func blobSHA(content string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content)))
	return hex.EncodeToString(sum[:])
}

// wrappedBase64 is content in base64 as GitHub's contents read sends it: lines of 60 characters,
// each ended by a newline.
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

// fakeSHA is a commit id the World names for text it holds no commit of.
func fakeSHA(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

// fakeNumber is a stable positive id for text.
func fakeNumber(text string) int {
	sum := sha1.Sum([]byte(text))
	return int(sum[0])<<16 | int(sum[1])<<8 | int(sum[2]) + 1
}

// nodeID is a GraphQL node id of the World's: its prefix and the object's id.
func nodeID(prefix string, id int64) string {
	return prefix + base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(id, 10)))
}

// randomText is n random letters and digits.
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
