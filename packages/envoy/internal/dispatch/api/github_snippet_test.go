package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	snippetRepository = "acme/widgets"
	snippetBranchHead = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	snippetCommit     = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	snippetSlashHead  = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	snippetTagHead    = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
)

const snippetQuery = "POST /graphql"

func snippetLines(count int) string {
	var text strings.Builder
	for line := 1; line <= count; line++ {
		fmt.Fprintf(&text, "line %d\n", line)
	}
	return text.String()
}

type snippetGitHub struct {
	mu       sync.Mutex
	branches map[string]string
	files    map[string]string
	oversize map[string]bool
	gone     map[string]bool
	failing  bool
	requests []string
	hold     chan struct{}
	arrived  chan struct{}
}

func (g *snippetGitHub) sent() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.requests)
}

func (g *snippetGitHub) since(sent int) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests[sent:])
}

func (g *snippetGitHub) queries(sent int) int {
	count := 0
	for _, request := range g.since(sent) {
		if request == snippetQuery {
			count++
		}
	}
	return count
}

func (g *snippetGitHub) commitOf(repository, ref string) string {
	if commit, named := g.branches[repository+"@"+ref]; named {
		return commit
	}
	for key := range g.files {
		if strings.HasPrefix(key, repository+"@"+ref+":") {
			return ref
		}
	}
	return ""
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
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !strings.HasPrefix(request.Query, "query GitHubSnippet(") {
			t.Errorf("GitHub was sent a GraphQL request that is no snippet's read: %q (%v)", request.Query, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		g.mu.Lock()
		hold, arrived := g.hold, g.arrived
		g.mu.Unlock()
		if arrived != nil {
			arrived <- struct{}{}
		}
		if hold != nil {
			<-hold
		}
		repository := request.Variables["owner"] + "/" + request.Variables["name"]
		g.mu.Lock()
		failing, gone := g.failing, g.gone[repository]
		g.mu.Unlock()
		switch {
		case failing:
			answer(w, http.StatusBadGateway, map[string]string{"message": "Server Error"})
			return
		case gone:
			answer(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": nil}, "errors": []any{map[string]any{
				"type": "NOT_FOUND", "path": []string{"repository"},
				"message": fmt.Sprintf("Could not resolve to a Repository with the name '%s'.", repository),
			}}})
			return
		}
		found := map[string]any{"databaseId": int64(3130), "visibility": "PUBLIC"}
		var notFound []any
		g.mu.Lock()
		for index := 0; ; index++ {
			alias := "c" + strconv.Itoa(index)
			ref, more := request.Variables["e"+strconv.Itoa(index)]
			if !more {
				break
			}
			path := request.Variables["p"+strconv.Itoa(index)]
			commit := g.commitOf(repository, ref)
			if commit == "" {
				found[alias] = nil
				continue
			}
			key := repository + "@" + commit + ":" + path
			content, held := g.files[key]
			var file any
			switch {
			case g.oversize[key]:
				file = map[string]any{"object": map[string]any{"byteSize": notes.MaxFileSize + 1, "isBinary": false, "isTruncated": false, "text": nil}}
			case held:
				file = map[string]any{"object": map[string]any{"byteSize": len(content), "isBinary": false, "isTruncated": false, "text": content}}
			default:
				notFound = append(notFound, map[string]any{
					"type": "NOT_FOUND", "path": []string{"repository", alias, "file"},
					"message": fmt.Sprintf("Could not resolve file for path '%s'.", path),
				})
			}
			found[alias] = map[string]any{"oid": commit, "file": file}
		}
		g.mu.Unlock()
		body := map[string]any{"data": map[string]any{"repository": found}}
		if len(notFound) > 0 {
			body["errors"] = notFound
		}
		answer(w, http.StatusOK, body)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	return mux
}

type snippetRig struct {
	handler  http.Handler
	database *store.Store
	deps     Deps
	served   *server
	github   *snippetGitHub
}

func newSnippetRig(t *testing.T) *snippetRig {
	t.Helper()
	return snippetRigOn(t, testServerOptions{})
}

func snippetRigOn(t *testing.T, options testServerOptions) *snippetRig {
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
			snippetRepository + "@" + snippetTagHead + ":README.md":  snippetLines(3),
		},
		oversize: map[string]bool{},
		gone:     map[string]bool{},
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
	options.app = &auth.AppConfig{ClientID: "Iv1.snippet", PEM: fixtureAppPEM(t)}
	options.githubAPIBase = base
	handler, database, deps, served := newRegisteredTestServer(t, options)
	return &snippetRig{handler: handler, database: database, deps: deps, served: served, github: github}
}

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

func snippetTarget(repository, ref, path string, from, to int) string {
	query := url.Values{"blob": {ref + "/" + path}, "from": {strconv.Itoa(from)}}
	if to != 0 {
		query.Set("to", strconv.Itoa(to))
	}
	return "/api/v2/repositories/" + repository + "/snippet?" + query.Encode()
}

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

func requireNoSnippet(t *testing.T, what string, answer gitHubSnippetAnswer, body string) {
	t.Helper()
	if answer.Snippet != nil || strings.Contains(body, "lines") || strings.Contains(body, "line ") {
		t.Fatalf("%s: the answer is %s, want {\"snippet\":null} with no line", what, body)
	}
}

func requireQueries(t *testing.T, github *snippetGitHub, sent, want int, what string) {
	t.Helper()
	if asked := github.since(sent); len(asked) != want || github.queries(sent) != want {
		t.Errorf("%s asked GitHub %q, want %d GraphQL requests and nothing else", what, asked, want)
	}
}

func TestASnippetIsReadOnlyByAReaderOfAProjectThatNamesItsRepository(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)

	answer, _ := rig.snippet(t, "alice", snippetRepository, snippetCommit, "main.go", 10, 20)
	requireLines(t, answer, snippetCommit, 10, 20)

	sent := rig.github.sent()
	for _, ref := range []string{snippetCommit, "main", "feature/snippets"} {
		answer, body := rig.snippet(t, "bob", snippetRepository, ref, "main.go", 10, 20)
		requireNoSnippet(t, "bob's read at "+ref, answer, body)
	}
	requireQueries(t, rig.github, sent, 0, "bob's reads")
}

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

func TestASnippetOfABranchIsReadAtTheCommitTheBranchNames(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	answer, _ := rig.snippet(t, "alice", snippetRepository, "main", "main.go", 10, 20)
	requireLines(t, answer, snippetBranchHead, 10, 20)
	if answer.Snippet.Path != "main.go" {
		t.Errorf("the snippet of main/main.go names the path %q, want main.go", answer.Snippet.Path)
	}
	sent := rig.github.sent()
	answer, _ = rig.snippet(t, "alice", snippetRepository, "main", "main.go", 2, 3)
	requireLines(t, answer, snippetBranchHead, 2, 3)
	requireQueries(t, rig.github, sent, 0, "a second read of main within its fresh window")
}

func TestASnippetOfABranchWhoseNameHoldsASlashIsReadAtThatBranch(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"feature/snippets", "v1/fix"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetRig(t)
			rig.privateProjectNaming(t, "VAULT", snippetRepository)
			answer, _ := rig.snippet(t, "alice", snippetRepository, ref, "main.go", 2, 4)
			requireLines(t, answer, snippetSlashHead, 2, 4)
			if answer.Snippet.Path != "main.go" {
				t.Errorf("the snippet of %s/main.go names the path %q, want main.go", ref, answer.Snippet.Path)
			}
			if queries := rig.github.queries(0); queries != 1 {
				t.Errorf("the read of %s/main.go asked GitHub %q, want one GraphQL request", ref, rig.github.since(0))
			}
		})
	}
}

func TestASnippetOfABranchOfTwentyNamesIsReadAtThatBranch(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	names := make([]string, 20)
	for index := range names {
		names[index] = "n" + strconv.Itoa(index)
	}
	branch := strings.Join(names, "/")
	rig.github.mu.Lock()
	rig.github.branches[snippetRepository+"@"+branch] = snippetSlashHead
	rig.github.mu.Unlock()
	answer, _ := rig.snippet(t, "alice", snippetRepository, branch, "main.go", 2, 4)
	requireLines(t, answer, snippetSlashHead, 2, 4)
	if answer.Snippet.Path != "main.go" {
		t.Errorf("the snippet of %s/main.go names the path %q, want main.go", branch, answer.Snippet.Path)
	}
	if queries := rig.github.queries(0); queries != 1 {
		t.Errorf("the read of %s/main.go asked GitHub %q, want one GraphQL request", branch, rig.github.since(0))
	}
}

func TestASnippetOfAPathThatHoldsASpaceIsRead(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	rig.github.mu.Lock()
	for _, commit := range []string{snippetCommit, snippetBranchHead} {
		rig.github.files[snippetRepository+"@"+commit+":test data/main.go"] = snippetLines(30)
	}
	rig.github.mu.Unlock()
	answer, _ := rig.snippet(t, "alice", snippetRepository, snippetCommit, "test data/main.go", 5, 6)
	requireLines(t, answer, snippetCommit, 5, 6)
	answer, _ = rig.snippet(t, "alice", snippetRepository, "main", "test data/main.go", 5, 6)
	requireLines(t, answer, snippetBranchHead, 5, 6)
	if answer.Snippet.Path != "test data/main.go" {
		t.Errorf("the snippet of main/test data/main.go names the path %q, want test data/main.go", answer.Snippet.Path)
	}

	refused := dispatchRequest(t, rig.handler, http.MethodGet,
		snippetTarget(snippetRepository, snippetCommit, "test\tdata/main.go", 1, 0), nil, "alice")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "INVALID_QUERY") {
		t.Errorf("a blob holding a tab answered %d %s, want 400 INVALID_QUERY", refused.Code, refused.Body.String())
	}
}

func TestASnippetOfABranchIsReadAgainOnceItsAnswerIsNoLongerFresh(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC).UnixNano())
	rig.served.githubSnippets.now = func() time.Time { return time.Unix(0, clock.Load()) }
	answer, _ := rig.snippet(t, "alice", snippetRepository, "main", "main.go", 1, 2)
	requireLines(t, answer, snippetBranchHead, 1, 2)

	rig.github.mu.Lock()
	rig.github.branches[snippetRepository+"@main"] = snippetCommit
	rig.github.mu.Unlock()
	clock.Add(int64(store.GitHubSnippetBranchFresh - time.Second))
	sent := rig.github.sent()
	answer, _ = rig.snippet(t, "alice", snippetRepository, "main", "main.go", 1, 2)
	requireLines(t, answer, snippetBranchHead, 1, 2)
	requireQueries(t, rig.github, sent, 0, "a read of main within its fresh window")

	clock.Add(int64(time.Second))
	answer, _ = rig.snippet(t, "alice", snippetRepository, "main", "main.go", 1, 2)
	requireLines(t, answer, snippetCommit, 1, 2)
	requireQueries(t, rig.github, sent, 1, "a read of main once its answer is no longer fresh")
}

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

func TestASnippetOfAFileGitHubCannotReadIsNoSnippet(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	for _, link := range [][2]string{{snippetCommit, "missing.go"}, {"main", "src/missing.go"}, {"no-such-branch", "main.go"}} {
		sent := rig.github.sent()
		answer, body := rig.snippet(t, "alice", snippetRepository, link[0], link[1], 1, 2)
		requireNoSnippet(t, link[0]+"/"+link[1], answer, body)
		if queries := rig.github.queries(sent); queries != 1 {
			t.Errorf("the read of %s/%s asked GitHub %q, want one GraphQL request", link[0], link[1], rig.github.since(sent))
		}
	}
}

func TestAFileMissingAtACommitIsReadOnceAndEveryOtherMissIsReadAgain(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	rig.privateProjectNaming(t, "GONE", "acme/gone")
	rig.github.mu.Lock()
	rig.github.gone["acme/gone"] = true
	rig.github.mu.Unlock()
	read := func(repository, ref, path string) int {
		t.Helper()
		sent := rig.github.sent()
		answer, body := rig.snippet(t, "alice", repository, ref, path, 1, 2)
		requireNoSnippet(t, repository+" at "+ref+"/"+path, answer, body)
		return rig.github.queries(sent)
	}
	for _, row := range []struct {
		what              string
		repository, ref   string
		path              string
		first, afterwards int
	}{
		{"a file missing at a commit", snippetRepository, snippetCommit, "missing.go", 1, 0},
		{"a file missing at main's commit, read at main", snippetRepository, "main", "src/missing.go", 1, 1},
		{"the same file at the commit main resolved to", snippetRepository, snippetBranchHead, "src/missing.go", 0, 0},
		{"a ref that names no commit", snippetRepository, "no-such-branch", "main.go", 1, 1},
		{"a repository GitHub answers none of", "acme/gone", snippetCommit, "main.go", 1, 1},
	} {
		if queries := read(row.repository, row.ref, row.path); queries != row.first {
			t.Errorf("%s: the first read sent %d GraphQL requests, want %d", row.what, queries, row.first)
		}
		if queries := read(row.repository, row.ref, row.path); queries != row.afterwards {
			t.Errorf("%s: the second read sent %d GraphQL requests, want %d", row.what, queries, row.afterwards)
		}
	}

	rig.github.mu.Lock()
	rig.github.failing = true
	rig.github.mu.Unlock()
	if queries := read(snippetRepository, snippetCommit, "main.go"); queries != 1 {
		t.Errorf("a read GitHub failed sent %d GraphQL requests, want 1", queries)
	}
	rig.github.mu.Lock()
	rig.github.failing = false
	rig.github.mu.Unlock()
	sent := rig.github.sent()
	answer, _ := rig.snippet(t, "alice", snippetRepository, snippetCommit, "main.go", 1, 2)
	requireLines(t, answer, snippetCommit, 1, 2)
	requireQueries(t, rig.github, sent, 1, "the read after GitHub answered again")
}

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
	if queries := rig.github.queries(sent); queries != 1 {
		t.Fatalf("the read of huge.go asked GitHub %q, want one GraphQL request", rig.github.since(sent))
	}
	sent = rig.github.sent()
	answer, body = rig.snippet(t, "alice", snippetRepository, snippetCommit, "huge.go", 1, 2)
	requireNoSnippet(t, "a second read of a file over 1 MiB", answer, body)
	requireQueries(t, rig.github, sent, 0, "the second read of huge.go")
}

func TestASecondSnippetAtACommitAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	sent := rig.github.sent()
	answer, _ := rig.snippet(t, "alice", snippetRepository, snippetCommit, "main.go", 10, 20)
	requireLines(t, answer, snippetCommit, 10, 20)
	if queries := rig.github.queries(sent); queries != 1 {
		t.Fatalf("the first read asked GitHub %q, want one GraphQL request", rig.github.since(sent))
	}
	sent = rig.github.sent()
	answer, _ = rig.snippet(t, "alice", snippetRepository, snippetCommit, "main.go", 10, 20)
	requireLines(t, answer, snippetCommit, 10, 20)
	answer, _ = rig.snippet(t, "alice", snippetRepository, strings.ToUpper(snippetCommit), "main.go", 5, 0)
	requireLines(t, answer, snippetCommit, 5, 5)
	requireQueries(t, rig.github, sent, 0, "the second reads")
}

func TestASnippetAtTheCommitABranchWasReadAtAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	answer, _ := rig.snippet(t, "alice", snippetRepository, "main", "main.go", 10, 20)
	requireLines(t, answer, snippetBranchHead, 10, 20)
	sent := rig.github.sent()
	answer, _ = rig.snippet(t, "alice", snippetRepository, snippetBranchHead, "main.go", 3, 4)
	requireLines(t, answer, snippetBranchHead, 3, 4)
	requireQueries(t, rig.github, sent, 0, "a read at the commit main resolved to")
}

func TestTwentySnippetsOfTwoFilesReadEachFileOnce(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{snippetCommit, "main", "feature/snippets"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			rig := newSnippetRig(t)
			rig.privateProjectNaming(t, "VAULT", snippetRepository)
			commit := rig.github.commitOf(snippetRepository, ref)
			rig.github.mu.Lock()
			rig.github.files[snippetRepository+"@"+commit+":other.go"] = snippetLines(30)
			rig.github.files[snippetRepository+"@"+snippetTagHead+":warm.go"] = snippetLines(1)
			rig.github.mu.Unlock()
			answer, _ := rig.snippet(t, "alice", snippetRepository, snippetTagHead, "warm.go", 1, 0)
			requireLines(t, answer, snippetTagHead, 1, 1)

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
				first := 1 + request/2
				r := newDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, ref, path, first, first+5), nil, "alice")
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
				if answer.Snippet == nil || answer.Snippet.Commit != commit || answer.Snippet.Path != got.path || len(answer.Snippet.Lines) != 6 {
					t.Errorf("a read of %s/%s answered %+v, want six lines of %s at %s", ref, got.path, answer.Snippet, got.path, commit)
				}
			}
			requireQueries(t, rig.github, sent, 2, "the twenty requests")
		})
	}
}

func TestAJoinedSnippetReadAnswersAfterTheStartingRequestsControllerWasReplacedAndThatRequestsOwnWriteIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	rig.github.mu.Lock()
	rig.github.files[snippetRepository+"@"+snippetTagHead+":warm.go"] = snippetLines(1)
	rig.github.mu.Unlock()
	answer, _ := rig.snippet(t, "alice", snippetRepository, snippetTagHead, "warm.go", 1, 0)
	requireLines(t, answer, snippetTagHead, 1, 1)

	errReplaced := errors.New("the controller this request was admitted under was replaced")
	var replaced atomic.Bool
	step := func(context.Context, pgx.Tx) error {
		if replaced.Load() {
			return errReplaced
		}
		return nil
	}
	joined := make(chan string, 1)
	rig.served.githubSnippets.joined = func(key string) { joined <- key }
	arrived := make(chan struct{}, 1)
	hold := make(chan struct{})
	rig.github.mu.Lock()
	rig.github.hold, rig.github.arrived = hold, arrived
	rig.github.mu.Unlock()
	read := func(admitted bool) <-chan *httptest.ResponseRecorder {
		r := newDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 1, 6), nil, "alice")
		if admitted {
			r = r.WithContext(store.WithBeforeRequestWriteCommit(r.Context(), step))
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, r)
			answered <- response
		}()
		return answered
	}
	started := read(true)
	testwait.Receive(t, "the admitted request's read of main.go to reach GitHub", arrived)
	joining := read(false)
	testwait.Receive(t, "a second request to join the admitted request's read", joined)
	replaced.Store(true)
	close(hold)

	answer, body := snippetAnswer(t, testwait.Receive(t, "the joined request's answer", joining))
	if answer.Snippet == nil || answer.Snippet.Commit != snippetCommit || len(answer.Snippet.Lines) != 6 {
		t.Fatalf("the request that joined the admitted request's read answered %s; want six lines of main.go at %s: the shared read is no write "+
			"of the request that started it, so that request's recheck must not refuse it", body, snippetCommit)
	}
	testwait.Receive(t, "the admitted request's answer", started)

	admitted := store.WithBeforeRequestWriteCommit(context.Background(), step)
	tx, err := rig.database.Pool.Begin(admitted)
	if err != nil {
		t.Fatalf("begin the admitted request's own write: %v", err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(admitted, `update projects set name = 'renamed' where key = 'VAULT'`); err != nil {
		t.Fatalf("the admitted request's own write: %v", err)
	}
	if err := tx.Commit(admitted); !errors.Is(err, errReplaced) {
		t.Fatalf("the admitted request's own write committed with error %v; want its recheck's refusal, %v", err, errReplaced)
	}
	var name string
	if err := rig.database.Pool.QueryRow(context.Background(), `select name from projects where key = 'VAULT'`).Scan(&name); err != nil {
		t.Fatalf("read the project row: %v", err)
	}
	if name != "VAULT" {
		t.Fatalf("the admitted request's refused write renamed the project to %q; want nothing of it stored", name)
	}
}
