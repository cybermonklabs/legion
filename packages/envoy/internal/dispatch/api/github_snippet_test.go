package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The repository the snippet tests read, the commit its main branch names, a commit the link
// names itself, the commit the branches whose names hold a / name, and the commit of the tag v1.
const (
	snippetRepository = "acme/widgets"
	snippetBranchHead = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	snippetCommit     = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	snippetSlashHead  = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	snippetTagHead    = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
)

// snippetLines is the file the tests read, one numbered line after another: line n reads
// "line n", so an answer's lines say which lines they are.
func snippetLines(count int) string {
	var text strings.Builder
	for line := 1; line <= count; line++ {
		fmt.Fprintf(&text, "line %d\n", line)
	}
	return text.String()
}

// snippetGitHub is the GitHub the snippet tests read through the App: one installation over every
// repository, each branch at the commit branches names, and each file at the content files names,
// by repository, commit and path. It records every request it is sent, and holds each contents read
// until hold closes where hold is set.
type snippetGitHub struct {
	mu       sync.Mutex
	branches map[string]string // "owner/repo@branch" → its commit
	files    map[string]string // "owner/repo@commit:path" → its content
	oversize map[string]bool   // "owner/repo@commit:path" of each file GitHub lists over 1 MiB
	requests []string          // every request, "METHOD path?query", in the order it came
	hold     chan struct{}
}

// sent is how many requests GitHub has been sent so far.
func (g *snippetGitHub) sent() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

// since is every request sent after the first sent of them.
func (g *snippetGitHub) since(sent int) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests[sent:])
}

// contentReads is how many requests read the contents of path of repository at ref, of every
// request sent after the first sent.
func (g *snippetGitHub) contentReads(sent int, repository, path, ref string) int {
	read := "GET /repos/" + repository + "/contents/" + path + "?ref=" + ref
	count := 0
	for _, request := range g.since(sent) {
		if request == read {
			count++
		}
	}
	return count
}

func (g *snippetGitHub) serve(t *testing.T) http.Handler {
	answer := func(w http.ResponseWriter, status int, body any) {
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("encode GitHub's answer: %v", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusOK, map[string]any{"id": 77, "app_slug": "dispatch-test", "permissions": map[string]string{"contents": "read"}})
	})
	mux.HandleFunc("POST /app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, http.StatusCreated, map[string]any{"token": "ghs_snippet", "expires_at": time.Now().Add(pastTheRun).Format(time.RFC3339)})
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{ref}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		commit, held := g.branches[r.PathValue("owner")+"/"+r.PathValue("repo")+"@"+r.PathValue("ref")]
		g.mu.Unlock()
		if !held {
			answer(w, http.StatusUnprocessableEntity, map[string]string{"message": "No commit found for SHA: " + r.PathValue("ref")})
			return
		}
		w.Header().Set("Content-Type", "application/vnd.github.sha")
		_, _ = w.Write([]byte(commit))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/contents/{path...}", func(w http.ResponseWriter, r *http.Request) {
		key := r.PathValue("owner") + "/" + r.PathValue("repo") + "@" + r.URL.Query().Get("ref") + ":" + r.PathValue("path")
		g.mu.Lock()
		hold, oversize := g.hold, g.oversize[key]
		content, held := g.files[key]
		g.mu.Unlock()
		if hold != nil {
			<-hold
		}
		switch {
		case oversize:
			answer(w, http.StatusOK, map[string]any{"type": "file", "size": notes.MaxFileSize + 1, "encoding": "none", "content": ""})
		case !held:
			answer(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		default:
			answer(w, http.StatusOK, map[string]any{
				"type": "file", "size": len(content), "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content)),
			})
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	return mux
}

// snippetRig is a Dispatch holding an App key whose GitHub is github.
type snippetRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	github   *snippetGitHub
}

// newSnippetRig builds the rig, its GitHub holding acme/widgets's main branch at snippetBranchHead
// and the file main.go, of 30 lines, at both that commit and snippetCommit; the branch
// feature/snippets, whose name holds a /, at snippetSlashHead with main.go; and the tag v1 at
// snippetTagHead, which holds no fix/main.go, beside the branch v1/fix at snippetSlashHead.
func newSnippetRig(t *testing.T) *snippetRig {
	t.Helper()
	github := &snippetGitHub{
		branches: map[string]string{
			snippetRepository + "@main":             snippetBranchHead,
			snippetRepository + "@feature/snippets": snippetSlashHead,
			snippetRepository + "@v1":               snippetTagHead,
			snippetRepository + "@v1/fix":           snippetSlashHead,
		},
		files: map[string]string{
			snippetRepository + "@" + snippetBranchHead + ":main.go": snippetLines(30),
			snippetRepository + "@" + snippetCommit + ":main.go":     snippetLines(30),
			snippetRepository + "@" + snippetSlashHead + ":main.go":  snippetLines(30),
		},
		oversize: map[string]bool{},
	}
	base := githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) {
			request := r.Method + " " + r.URL.Path
			if r.URL.RawQuery != "" {
				request += "?" + r.URL.RawQuery
			}
			github.mu.Lock()
			github.requests = append(github.requests, request)
			github.mu.Unlock()
		},
		Handle: github.serve(t).ServeHTTP,
	})
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.snippet", PEM: fixtureAppPEM(t)},
		githubAPIBase: base,
	})
	return &snippetRig{handler: handler, database: database, deps: deps, served: served, github: github}
}

// privateProjectNaming makes project key, alice's and private, with repository as its default
// repository, so alice sees a project that names it and bob, a full member it does not list,
// sees none.
func (rig *snippetRig) privateProjectNaming(t *testing.T, key, repository string) {
	t.Helper()
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
	}
	seedExec(t, rig.database, "the project's default repository", `update projects set default_repo = $2 where key = $1`, key, repository)
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, rig.deps.Events, key, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", key, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, key, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
}

// snippetTarget is the route's path for the lines from to to (0 for a link to one line) of path
// of repository at ref, its blob the ref and the path joined as a link joins them.
func snippetTarget(repository, ref, path string, from, to int) string {
	query := url.Values{"blob": {ref + "/" + path}, "from": {strconv.Itoa(from)}}
	if to != 0 {
		query.Set("to", strconv.Itoa(to))
	}
	return "/api/v2/repositories/" + repository + "/snippet?" + query.Encode()
}

// snippet is login's read of the lines from to to of path of repository at ref, failing t for any
// answer but a 200 the answer's shape decodes.
func (rig *snippetRig) snippet(t *testing.T, login, repository, ref, path string, from, to int) (gitHubSnippetAnswer, string) {
	t.Helper()
	return snippetAnswer(t, dispatchRequest(t, rig.handler, http.MethodGet, snippetTarget(repository, ref, path, from, to), nil, login))
}

func snippetAnswer(t *testing.T, response *httptest.ResponseRecorder) (gitHubSnippetAnswer, string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the snippet route answered %d %s, want 200", response.Code, response.Body.String())
	}
	return decodeBody[gitHubSnippetAnswer](t, response), response.Body.String()
}

// requireLines fails t unless answer holds lines from to to of snippetLines, read at commit.
func requireLines(t *testing.T, answer gitHubSnippetAnswer, commit string, from, to int) {
	t.Helper()
	if answer.Snippet == nil {
		t.Fatalf("the answer holds no snippet, want lines %d to %d at %s", from, to, commit)
	}
	var want []string
	for line := from; line <= to; line++ {
		want = append(want, fmt.Sprintf("line %d", line))
	}
	if answer.Snippet.Commit != commit || !slices.Equal(answer.Snippet.Lines, want) {
		t.Fatalf("the snippet is %+v, want lines %d to %d at %s: %q", *answer.Snippet, from, to, commit, want)
	}
}

// requireNoSnippet fails t unless the answer holds no snippet and no line of any file.
func requireNoSnippet(t *testing.T, what string, answer gitHubSnippetAnswer, body string) {
	t.Helper()
	if answer.Snippet != nil || strings.Contains(body, "lines") || strings.Contains(body, "line ") {
		t.Fatalf("%s: the answer is %s, want {\"snippet\":null} with no line", what, body)
	}
}

// A reader of a project whose repositories include the repository reads its lines; a reader who
// sees no such project reads none, and the route asks GitHub nothing for them. bob is a full member
// and alice's private project VAULT, which names acme/widgets as its default repository, lists
// neither him nor a group of his.
func TestASnippetIsReadOnlyByAReaderOfAProjectThatNamesItsRepository(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)

	answer, _ := rig.snippet(t, "alice", snippetRepository, snippetCommit, "main.go", 10, 20)
	requireLines(t, answer, snippetCommit, 10, 20)

	sent := rig.github.sent()
	for _, ref := range []string{snippetCommit, "main"} {
		answer, body := rig.snippet(t, "bob", snippetRepository, ref, "main.go", 10, 20)
		requireNoSnippet(t, "bob's read at "+ref, answer, body)
	}
	if asked := rig.github.since(sent); len(asked) != 0 {
		t.Errorf("bob's reads asked GitHub %q, want nothing", asked)
	}
}

// The repositories of a project include the repository an issue of it names as its own: bob, who
// sees the public project OPEN, reads the lines of the repository its issue names, which no
// project names as its default.
func TestASnippetIsReadByAReaderOfAProjectWhoseIssueNamesItsRepository(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "OPEN", "name": "Open"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project OPEN: %d %s", created.Code, created.Body.String())
	}
	answer, body := rig.snippet(t, "bob", snippetRepository, snippetCommit, "main.go", 3, 0)
	requireNoSnippet(t, "before any issue names the repository", answer, body)
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OPEN", "title": "Widgets", "repo": snippetRepository, "force": true,
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create an issue naming %s: %d %s", snippetRepository, created.Code, created.Body.String())
	}
	answer, _ = rig.snippet(t, "bob", snippetRepository, snippetCommit, "main.go", 3, 0)
	requireLines(t, answer, snippetCommit, 3, 3)
}

// A link at a branch reads the file at the commit the branch names when the snippet is read, and
// the answer names that commit.
func TestASnippetOfABranchIsReadAtTheCommitTheBranchNames(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	sent := rig.github.sent()
	answer, _ := rig.snippet(t, "alice", snippetRepository, "main", "main.go", 10, 20)
	requireLines(t, answer, snippetBranchHead, 10, 20)
	if reads := rig.github.contentReads(sent, snippetRepository, "main.go", snippetBranchHead); reads != 1 {
		t.Errorf("the read of main asked GitHub %q, want one contents read at %s", rig.github.since(sent), snippetBranchHead)
	}
}

// A link at a branch whose name holds a / is read at that branch's commit: the route tries the
// ref feature, which names no commit, then feature/snippets, and answers main.go at that commit.
// Where a shorter ref names a commit that does not hold the rest as a file (the tag v1, which holds
// no fix/main.go), the longer ref that does (the branch v1/fix) is the answer's. Both refs name
// snippetSlashHead, so each case reads on a rig of its own: on one rig the second would be
// answered from the file the first kept.
func TestASnippetOfABranchWhoseNameHoldsASlashIsReadAtThatBranch(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"feature/snippets", "v1/fix"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetRig(t)
			rig.privateProjectNaming(t, "VAULT", snippetRepository)
			sent := rig.github.sent()
			answer, _ := rig.snippet(t, "alice", snippetRepository, ref, "main.go", 2, 4)
			requireLines(t, answer, snippetSlashHead, 2, 4)
			if answer.Snippet.Path != "main.go" {
				t.Errorf("the snippet of %s/main.go names the path %q, want main.go", ref, answer.Snippet.Path)
			}
			if reads := rig.github.contentReads(sent, snippetRepository, "main.go", snippetSlashHead); reads != 1 {
				t.Errorf("the read of %s/main.go asked GitHub %q, want one contents read of main.go at %s",
					ref, rig.github.since(sent), snippetSlashHead)
			}
		})
	}
}

// A range that ends past the file's last line, or starts past it, is no snippet, while the range
// up to that line is one.
func TestASnippetPastTheFilesEndIsNoSnippet(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	answer, _ := rig.snippet(t, "alice", snippetRepository, snippetCommit, "main.go", 25, 30)
	requireLines(t, answer, snippetCommit, 25, 30)
	for _, lines := range [][2]int{{25, 31}, {31, 0}, {40, 50}} {
		answer, body := rig.snippet(t, "alice", snippetRepository, snippetCommit, "main.go", lines[0], lines[1])
		requireNoSnippet(t, fmt.Sprintf("lines %d to %d of 30", lines[0], lines[1]), answer, body)
	}
}

// A file GitHub does not hold, and a branch that names no commit, are no snippet and no error.
func TestASnippetOfAFileGitHubCannotReadIsNoSnippet(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	sent := rig.github.sent()
	answer, body := rig.snippet(t, "alice", snippetRepository, snippetCommit, "missing.go", 1, 2)
	requireNoSnippet(t, "a file the commit does not hold", answer, body)
	if reads := rig.github.contentReads(sent, snippetRepository, "missing.go", snippetCommit); reads != 1 {
		t.Errorf("the read of missing.go asked GitHub %q, want one contents read", rig.github.since(sent))
	}
	answer, body = rig.snippet(t, "alice", snippetRepository, "no-such-branch", "main.go", 1, 2)
	requireNoSnippet(t, "a branch that names no commit", answer, body)
}

// A file over the bound the App reads a file within (notes.MaxFileSize) is no snippet, and that
// fact of the file at its commit is kept: a second read of it asks GitHub nothing.
func TestASnippetOfAFileOverTheBoundIsNoSnippet(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	rig.github.mu.Lock()
	rig.github.oversize[snippetRepository+"@"+snippetCommit+":huge.go"] = true
	rig.github.mu.Unlock()
	sent := rig.github.sent()
	answer, body := rig.snippet(t, "alice", snippetRepository, snippetCommit, "huge.go", 1, 2)
	requireNoSnippet(t, "a file over 1 MiB", answer, body)
	if reads := rig.github.contentReads(sent, snippetRepository, "huge.go", snippetCommit); reads != 1 {
		t.Fatalf("the read of huge.go asked GitHub %q, want one contents read", rig.github.since(sent))
	}
	sent = rig.github.sent()
	answer, body = rig.snippet(t, "alice", snippetRepository, snippetCommit, "huge.go", 1, 2)
	requireNoSnippet(t, "a second read of a file over 1 MiB", answer, body)
	if asked := rig.github.since(sent); len(asked) != 0 {
		t.Errorf("the second read of huge.go asked GitHub %q, want nothing", asked)
	}
}

// A second draw of a link at a commit, of the same lines or of others, asks GitHub nothing.
func TestASecondSnippetAtACommitAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	sent := rig.github.sent()
	answer, _ := rig.snippet(t, "alice", snippetRepository, snippetCommit, "main.go", 10, 20)
	requireLines(t, answer, snippetCommit, 10, 20)
	if reads := rig.github.contentReads(sent, snippetRepository, "main.go", snippetCommit); reads != 1 {
		t.Fatalf("the first read asked GitHub %q, want one contents read", rig.github.since(sent))
	}
	sent = rig.github.sent()
	answer, _ = rig.snippet(t, "alice", snippetRepository, snippetCommit, "main.go", 10, 20)
	requireLines(t, answer, snippetCommit, 10, 20)
	answer, _ = rig.snippet(t, "alice", snippetRepository, strings.ToUpper(snippetCommit), "main.go", 5, 0)
	requireLines(t, answer, snippetCommit, 5, 5)
	if asked := rig.github.since(sent); len(asked) != 0 {
		t.Errorf("the second reads asked GitHub %q, want nothing", asked)
	}
}

// Twenty requests at once for two files at a commit, ten each, read each file from GitHub once:
// GitHub holds both reads until the other eighteen requests wait on them, and is then sent the two
// reads alone. The App's installation lookup and token are read first, through a read of a third
// file, so they are no request of the twenty.
func TestTwentySnippetsOfTwoFilesReadEachFileOnce(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	rig.github.mu.Lock()
	rig.github.files[snippetRepository+"@"+snippetCommit+":other.go"] = snippetLines(30)
	rig.github.files[snippetRepository+"@"+snippetCommit+":warm.go"] = snippetLines(1)
	rig.github.mu.Unlock()
	answer, _ := rig.snippet(t, "alice", snippetRepository, snippetCommit, "warm.go", 1, 0)
	requireLines(t, answer, snippetCommit, 1, 1)

	joined := make(chan string, 20)
	rig.served.githubSnippets.joined = func(key string) { joined <- key }
	hold := make(chan struct{})
	rig.github.mu.Lock()
	rig.github.hold = hold
	rig.github.mu.Unlock()
	sent := rig.github.sent()
	type answered struct {
		path     string
		response *httptest.ResponseRecorder
	}
	answers := make(chan answered, 20)
	for request := range 20 {
		path := []string{"main.go", "other.go"}[request%2]
		r := newDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, path, 10, 20), nil, "alice")
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, r)
			answers <- answered{path: path, response: response}
		}()
	}
	for range 18 {
		testwait.Receive(t, "a request to wait on a read another request started", joined)
	}
	close(hold)
	for range 20 {
		got := testwait.Receive(t, "a snippet's answer", answers)
		answer, _ := snippetAnswer(t, got.response)
		requireLines(t, answer, snippetCommit, 10, 20)
	}
	asked := rig.github.since(sent)
	slices.Sort(asked)
	want := []string{
		"GET /repos/" + snippetRepository + "/contents/main.go?ref=" + snippetCommit,
		"GET /repos/" + snippetRepository + "/contents/other.go?ref=" + snippetCommit,
	}
	if !slices.Equal(asked, want) {
		t.Errorf("the twenty requests asked GitHub %q, want %q", asked, want)
	}
}
