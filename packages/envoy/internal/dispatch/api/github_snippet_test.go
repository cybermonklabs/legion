package api

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// snippetQuery is what GitHub is sent for a snippet: one GraphQL request, as the request recorder
// writes it.
const snippetQuery = "POST /graphql"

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
// repository, each branch or tag at the commit branches names, and each file at the content files
// names, by repository, commit and path. It answers the GraphQL query githubapp.Client.FileAtRefs
// sends as GitHub answered it for cybermonklabs/legion: each alias c<i> the object its ref $e<i>
// names, null for none, as a commit with its oid and the file at $p<i> in that commit, a null file
// with a NOT_FOUND error for a path the commit does not hold. It records every request it is sent,
// holds each GraphQL request until hold closes where hold is set, answers a repository of gone as
// GitHub answers one it cannot find, and answers 502 to every GraphQL request while failing is
// set.
type snippetGitHub struct {
	mu       sync.Mutex
	branches map[string]string // "owner/repo@ref" → its commit
	files    map[string]string // "owner/repo@commit:path" → its content
	oversize map[string]bool   // "owner/repo@commit:path" of each file GitHub lists over 1 MiB
	gone     map[string]bool   // "owner/repo" of each repository GitHub answers none of
	failing  bool
	requests []string // every request, "METHOD path?query", in the order it came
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

// queries is how many GraphQL requests were sent after the first sent requests.
func (g *snippetGitHub) queries(sent int) int {
	count := 0
	for _, request := range g.since(sent) {
		if request == snippetQuery {
			count++
		}
	}
	return count
}

// commitOf is the commit ref names in repository: the commit a branch or a tag names, or ref itself
// where it is a commit some file of the repository is held at; "" for none.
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
		hold := g.hold
		g.mu.Unlock()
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
	return newSnippetRigRenaming(t, refs.Renames{})
}

// newSnippetRigRenaming is newSnippetRig whose server is given renames, as a boot reads its pairs.
func newSnippetRigRenaming(t *testing.T, renames refs.Renames) *snippetRig {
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
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.snippet", PEM: fixtureAppPEM(t)},
		githubAPIBase: base,
		renames:       renames,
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

// requireQueries fails t unless GitHub was sent want requests after the first sent, each a
// snippet's GraphQL read.
func requireQueries(t *testing.T, github *snippetGitHub, sent, want int, what string) {
	t.Helper()
	if asked := github.since(sent); len(asked) != want || github.queries(sent) != want {
		t.Errorf("%s asked GitHub %q, want %d GraphQL requests and nothing else", what, asked, want)
	}
}

// A reader of a project whose repositories include the repository reads its lines; a reader who
// sees no such project reads none, even of a file the process keeps, and the route asks GitHub
// nothing for them. bob is a full member and alice's private project VAULT, which names
// acme/widgets as its default repository, lists neither him nor a group of his.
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

// A project names its repository under an old name where its row was written before the rename
// pair and the boot's pass has not rewritten it yet: here acme/gadgets, renamed to acme/widgets.
// alice reads lines through VAULT's default repository and bob through an issue of the public
// project OPEN, each stored under the old name, at a link to either name; bob reads none before
// the issue names it, and GitHub is asked the new name alone.
func TestASnippetIsReadByAReaderOfAProjectThatNamesItsRepositoryByAnOldName(t *testing.T) {
	t.Parallel()
	const oldName = "acme/gadgets"
	rig := newSnippetRigRenaming(t, refs.NewRenames([]store.RepoRename{{From: oldName, To: snippetRepository}}))
	rig.privateProjectNaming(t, "VAULT", oldName)
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "OPEN", "name": "Open"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project OPEN: %d %s", created.Code, created.Body.String())
	}
	for _, repository := range []string{snippetRepository, oldName} {
		answer, _ := rig.snippet(t, "alice", repository, snippetCommit, "main.go", 1, 2)
		requireLines(t, answer, snippetCommit, 1, 2)
		answer, body := rig.snippet(t, "bob", repository, snippetCommit, "main.go", 1, 2)
		requireNoSnippet(t, "bob's read of "+repository+" before an issue of OPEN names it", answer, body)
	}

	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OPEN", "title": "Gadgets", "repo": snippetRepository, "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create an issue naming %s: %d %s", snippetRepository, created.Code, created.Body.String())
	}
	issue := decodeBody[model.Issue](t, created)
	seedExec(t, rig.database, "the issue's repository under its old name", `update issues set repo = $2 where key = $1`, issue.Key, oldName)
	for _, repository := range []string{snippetRepository, oldName} {
		answer, _ := rig.snippet(t, "bob", repository, snippetCommit, "main.go", 1, 2)
		requireLines(t, answer, snippetCommit, 1, 2)
	}
	for _, request := range rig.github.since(0) {
		if strings.Contains(request, oldName) {
			t.Errorf("GitHub was asked %q, which names the old name", request)
		}
	}
}

// A link at a branch reads the file at the commit the branch names, in one GraphQL request that
// resolves the branch and reads the file in that commit, and the answer names that commit.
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

// A link at a branch whose name holds a / is read at that branch's commit, its splits all read in
// one GraphQL request: the route asks for the ref feature, which names no commit, beside
// feature/snippets, and answers main.go at that commit. Where a shorter ref names a commit that
// does not hold the rest as a file (the tag v1, which holds no fix/main.go), the longer ref that
// does (the branch v1/fix) is the answer's. Both refs name snippetSlashHead, so each case reads on
// a rig of its own: on one rig the second would be answered from the file the first kept.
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

// A link at a branch of twenty names is read at that branch's commit: every split of its blob is
// tried in the one GraphQL request, and the nineteen shorter refs, which name no commit, give way
// to the branch.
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

// A path may hold a space, as `test data/main.go` does once a link's %20 is read, at a commit and
// at a branch, whose split at the space's directory names no commit; a control character in the
// blob is still 400 INVALID_QUERY.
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

// A link at a branch stands for the commit it was read at for store.GitHubSnippetBranchFresh, and
// is read again, at the commit the branch names then, once that is past.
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

// A file the commit does not hold, a path no split's commit holds, and a branch that names no
// commit are no snippet and no error, each read in one GraphQL request.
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

// A path a commit holds no file at is a fact of that commit, kept as the file it is not: a second
// read of it asks GitHub nothing, and nor does a read at the commit a branch's read resolved to
// where that read found no file. A ref that names no commit, a repository GitHub answers none of,
// and a GitHub that did not answer are no fact of a commit, so each is asked again, and the file
// a failed read missed is read once GitHub answers.
func TestAFileMissingAtACommitIsReadOnceAndEveryOtherMissIsReadAgain(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	rig.privateProjectNaming(t, "GONE", "acme/gone")
	rig.github.mu.Lock()
	rig.github.gone["acme/gone"] = true
	rig.github.mu.Unlock()
	// read reads repository's ref/path as alice, who sees both projects, and answers how many
	// GraphQL requests the read sent GitHub.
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

// A file over the bound Dispatch reads a file within (notes.MaxFileSize) is no snippet, and that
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
	if queries := rig.github.queries(sent); queries != 1 {
		t.Fatalf("the read of huge.go asked GitHub %q, want one GraphQL request", rig.github.since(sent))
	}
	sent = rig.github.sent()
	answer, body = rig.snippet(t, "alice", snippetRepository, snippetCommit, "huge.go", 1, 2)
	requireNoSnippet(t, "a second read of a file over 1 MiB", answer, body)
	requireQueries(t, rig.github, sent, 0, "the second read of huge.go")
}

// A second draw of a link at a commit, of the same lines or of others, asks GitHub nothing.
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

// A read at a commit that a branch's read resolved to asks GitHub nothing: the branch's read kept
// the file under that commit. The link at the branch and the one at its commit are two links, so
// read cold at once each asks GitHub, but read one after the other the second asks nothing.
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

// Twenty requests at once for two files, ten each, read each file from GitHub once, in one GraphQL
// request each, whether the links name a commit, a branch or a branch whose name holds a /:
// GitHub holds both requests until the other eighteen requests wait on them, and is sent the two
// alone. The App's installation lookup and token are read first, through a read of a file at a
// commit, so they are no request of the twenty. Each ref reads on a rig of its own, so no case is
// answered from what another kept.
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
