package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	shaOne     = "1111111111111111111111111111111111111111"
	shaTwo     = "2222222222222222222222222222222222222222"
	shaArch    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaInfra   = "cccccccccccccccccccccccccccccccccccccccc"
	shaRelease = "dddddddddddddddddddddddddddddddddddddddd"
	shaBroken  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaNul     = "0000000000000000000000000000000000000000"
	shaNulKey  = "0000000000000000000000000000000000000001"
)

type fakeGitHubApp struct {
	installations  map[string]string
	tokenMints     int
	repos          map[string]*fakeArchitectureRepo
	workflows      map[string]string
	workflowStatus int
	headReads      []string
}

var fixtureBranches = map[string]bool{"main": true, "release": true}

type fakeArchitectureRepo struct {
	commit        string
	files         map[string]string
	ciChecks      *string
	branchMissing bool
	treeStatus    int
}

func (f *fakeGitHubApp) repo(r *http.Request) *fakeArchitectureRepo {
	return f.repos[r.PathValue("owner")+"/"+r.PathValue("repo")]
}

func (f *fakeGitHubApp) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		contents, ok := f.installations[r.PathValue("owner")+"/"+r.PathValue("repo")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"id":          77,
			"app_slug":    "dispatch-test",
			"permissions": map[string]string{"contents": contents},
		}); err != nil {
			t.Errorf("encode installation: %v", err)
		}
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		f.tokenMints++
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{
			"token":      fmt.Sprintf("ghs_fake_%d", f.tokenMints),
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		}); err != nil {
			t.Errorf("encode token: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_fake_") {
			t.Errorf("repository read used %q, want an installation token", r.Header.Get("Authorization"))
		}
		if _, ok := f.installations[r.PathValue("owner")+"/"+r.PathValue("repo")]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"default_branch":"main"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/workflows/{workflow}", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_fake_") {
			t.Errorf("workflow read used %q, want an installation token", r.Header.Get("Authorization"))
		}
		if f.workflowStatus != 0 {
			if f.workflowStatus == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "30")
			}
			http.Error(w, `{"message":"refused"}`, f.workflowStatus)
			return
		}
		path := f.workflows[r.PathValue("workflow")]
		if _, ok := f.installations[r.PathValue("owner")+"/"+r.PathValue("repo")]; !ok || path == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"path":%q}`, path)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		f.headReads = append(f.headReads, r.PathValue("owner")+"/"+r.PathValue("repo")+"@"+r.PathValue("branch"))
		repo := f.repo(r)
		if repo == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if repo.branchMissing {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s","documentation_url":"https://docs.github.com/rest/commits/commits#get-a-commit","status":"422"}`, r.PathValue("branch"))
			return
		}
		if r.Header.Get("Accept") == "application/vnd.github.sha" {
			w.Header().Set("Content-Type", "application/vnd.github.sha")
			fmt.Fprint(w, repo.commit)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, repo.commit)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/{branch...}", func(w http.ResponseWriter, r *http.Request) {
		branch := r.PathValue("branch")
		f.headReads = append(f.headReads, r.PathValue("owner")+"/"+r.PathValue("repo")+"@"+branch)
		repo := f.repo(r)
		if repo == nil || repo.branchMissing || !fixtureBranches[branch] {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found","documentation_url":"https://docs.github.com/rest/git/refs#get-a-reference","status":"404"}`)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"ref":    "refs/heads/" + branch,
			"object": map[string]string{"sha": repo.commit, "type": "commit"},
		}); err != nil {
			t.Errorf("encode ref: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		_, dir, ok := strings.Cut(r.PathValue("ref"), ":")
		if !ok || (dir != ".dispatch" && dir != architecture.SourceDir) {
			t.Errorf("tree read %q is neither .dispatch nor %s", r.PathValue("ref"), architecture.SourceDir)
		}
		repo := f.repo(r)
		if repo == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if repo.treeStatus != 0 {
			w.WriteHeader(repo.treeStatus)
			return
		}
		names := make([]string, 0, len(repo.files))
		for name := range repo.files {
			names = append(names, name)
		}
		sort.Strings(names)
		digest := sha256.New()
		for _, name := range names {
			fmt.Fprintf(digest, "%s\x00%s\x00", name, repo.files[name])
		}
		subSHA := "tree-" + hex.EncodeToString(digest.Sum(nil))[:12]
		if dir == ".dispatch" {
			entries := []map[string]any{
				{"path": "architecture", "mode": "040000", "type": "tree", "sha": subSHA},
			}
			dispatchDigest := sha256.New()
			_, _ = fmt.Fprintf(dispatchDigest, "architecture\x00%s\x00", subSHA)
			if repo.ciChecks != nil {
				sum := sha256.Sum256([]byte(*repo.ciChecks))
				blobSHA := "blob-cichecks-" + hex.EncodeToString(sum[:])[:12]
				_, _ = fmt.Fprintf(dispatchDigest, "%s\x00%s\x00", cichecks.FileName, blobSHA)
				entries = append(entries, map[string]any{
					"path": cichecks.FileName, "mode": "100644", "type": "blob", "sha": blobSHA, "size": len(*repo.ciChecks),
				})
			}
			if err := json.NewEncoder(w).Encode(map[string]any{
				"sha": "dispatch-" + hex.EncodeToString(dispatchDigest.Sum(nil))[:12], "truncated": false, "tree": entries,
			}); err != nil {
				t.Errorf("encode .dispatch tree: %v", err)
			}
			return
		}
		entries := []map[string]any{}
		for _, name := range names {
			entries = append(entries, map[string]any{
				"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(repo.files[name]),
			})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"sha": subSHA, "truncated": false, "tree": entries,
		}); err != nil {
			t.Errorf("encode tree: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		repo := f.repo(r)
		if repo == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		blobSHA := r.PathValue("sha")
		if strings.HasPrefix(blobSHA, "blob-cichecks-") {
			if repo.ciChecks == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if err := json.NewEncoder(w).Encode(map[string]any{
				"content": base64.StdEncoding.EncodeToString([]byte(*repo.ciChecks)), "encoding": "base64",
			}); err != nil {
				t.Errorf("encode ci-checks blob: %v", err)
			}
			return
		}
		content, ok := repo.files[strings.TrimPrefix(blobSHA, "blob-")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}); err != nil {
			t.Errorf("encode blob: %v", err)
		}
	})
	return mux
}

func newArchitectureSourceServer(t *testing.T, fake *fakeGitHubApp) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, architectureAppOptions(t, fake))
	return handler, database
}

func architectureAppOptions(t *testing.T, fake *fakeGitHubApp) testServerOptions {
	t.Helper()
	pemText := fixtureAppPEM(t)
	return testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: fake.handler(t).ServeHTTP}),
	}
}

func archFiles() map[string]string {
	return map[string]string{
		"api.md":   "---\ntitle: HTTP API\ndepends_on: {store: build}\n---\nThe API.\n",
		"store.md": "---\ntitle: Store\n---\nThe store.\n",
	}
}

func infraFiles() map[string]string {
	return map[string]string{"deploy.md": "---\ntitle: Deploy\n---\nShipping.\n"}
}

func twoSourceFake() *fakeGitHubApp {
	return &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read", "acme/infra": "read"},
		repos: map[string]*fakeArchitectureRepo{
			"legion/arch": {commit: shaArch, files: archFiles()},
			"acme/infra":  {commit: shaInfra, files: infraFiles()},
		},
	}
}

type architectureSourceResponse struct {
	Project    string          `json:"project"`
	Repo       string          `json:"repo"`
	Branch     string          `json:"branch"`
	Enabled    bool            `json:"enabled"`
	CreatedBy  json.RawMessage `json:"created_by"`
	CreatedAt  string          `json:"created_at"`
	LastSyncAt *string         `json:"last_sync_at"`
	LastCommit *string         `json:"last_commit"`
	LastError  *string         `json:"last_error"`
	Components int             `json:"components"`
}

type architectureSourceWrite struct {
	architectureSourceResponse
	writeRecipientFields
}

// String is the row without its timestamps and author, for comparing whole rows.
func (s architectureSourceResponse) String() string {
	optional := func(value *string) string {
		if value == nil {
			return "-"
		}
		return *value
	}
	return fmt.Sprintf("%s %s@%s enabled=%t commit=%s error=%s components=%d",
		s.Project, s.Repo, s.Branch, s.Enabled, optional(s.LastCommit), optional(s.LastError), s.Components)
}

func decodeStrict[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.DisallowUnknownFields()
	var value T
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode response body %q: %v", response.Body.String(), err)
	}
	return value
}

func createTestProject(t *testing.T, handler http.Handler, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": key, "name": key,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
}

func sourceStrings(sources []architectureSourceResponse) []string {
	rows := make([]string, len(sources))
	for index, source := range sources {
		rows[index] = source.String()
	}
	return rows
}

func sourcePath(project, repo string) string {
	return "/api/v1/projects/" + project + "/architecture-sources/" + repo
}

// putSource saves a source and waits for the import the save starts, so the test reads the source
// and the GitHub fake after that import and changes neither under it. It answers the row the save
// wrote.
func putSource(t *testing.T, handler http.Handler, project, repo, branch string) architectureSourceResponse {
	t.Helper()
	saved := dispatchRequest(t, handler, http.MethodPut, sourcePath(project, repo), map[string]string{"branch": branch}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("put %s source %s: status=%d body=%s", project, repo, saved.Code, saved.Body.String())
	}
	source := decodeStrict[architectureSourceWrite](t, saved).architectureSourceResponse
	waitForTheSavesImport(t, handler, source.Project, source.Repo)
	return source
}

// waitForTheSavesImport waits until the import a save of the source starts has written the
// source's row: the save clears last_sync_at, and that import sets it whether it succeeds or fails.
func waitForTheSavesImport(t *testing.T, handler http.Handler, project, repo string) {
	t.Helper()
	testwait.Until(t, "the import the save of "+repo+" in "+project+" starts to write the source's row (the rows last listed)", func() ([]string, bool) {
		sources := listSources(t, handler, project)
		for _, source := range sources {
			if source.Repo == repo {
				return sourceStrings(sources), source.LastSyncAt != nil
			}
		}
		return sourceStrings(sources), false
	})
}

//nolint:paralleltest // testing.AllocsPerRun changes GOMAXPROCS.
func TestAwaitingAnIdleArchitectureImporterDoesNotStartAWait(t *testing.T) {
	for _, tc := range []struct {
		name     string
		importer *architecture.Importer
	}{
		{"no importer", nil},
		{"idle importer", new(architecture.Importer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &server{deps: Deps{Architecture: tc.importer}}
			if allocations := testing.AllocsPerRun(100, func() { awaitArchitectureImports(t, srv) }); allocations != 0 {
				t.Errorf("waiting with no import running allocated %.0f times per call, want zero", allocations)
			}
		})
	}
}

// The import a save of an architecture source starts runs after the save answers and appends its
// own event. awaitBackgroundWrites, which a test calls before it counts events or fingerprints the
// database, waits for it: it does not return while the import is held in its read of the source's
// tree, and once it returns the source's row and the event log hold the import's read.
func TestAwaitingBackgroundWritesWaitsForTheImportASaveStarts(t *testing.T) {
	t.Parallel()
	fake := twoSourceFake()
	reached, held := make(chan struct{}), make(chan struct{})
	var reach, release sync.Once
	answers := fake.handler(t)
	options := architectureAppOptions(t, fake)
	options.githubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/git/trees/") {
			reach.Do(func() { close(reached) })
			<-held
		}
		answers.ServeHTTP(w, r)
	}})
	handler, database, _, served := newRegisteredTestServer(t, options)
	t.Cleanup(func() { release.Do(func() { close(held) }) })
	createTestProject(t, handler, "CORE")
	imports := func() int64 {
		return countRows(t, database, `select count(*) from events where project_key = 'CORE' and type like 'architecture.%'`)
	}

	saved := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]string{"branch": "main"}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("put CORE source legion/arch: status=%d body=%s", saved.Code, saved.Body.String())
	}
	testwait.Receive(t, "the save's import to read the source's tree", reached)
	awaited := make(chan struct{})
	go func() {
		defer close(awaited)
		awaitBackgroundWrites(t, served)
	}()
	testwait.Quiet(t, "awaitBackgroundWrites's return while the save's import is held", awaited, time.Second,
		"awaitBackgroundWrites cannot signal that it is still waiting for the held import")
	if got := imports(); got != 0 {
		t.Fatalf("the import held in its tree read appended %d architecture events, want none yet", got)
	}
	release.Do(func() { close(held) })
	testwait.Receive(t, "awaitBackgroundWrites's return once the import is released", awaited)
	sources := listSources(t, handler, "CORE")
	if len(sources) != 1 || sources[0].LastSyncAt == nil || sources[0].LastCommit == nil || *sources[0].LastCommit != shaArch {
		t.Fatalf("after awaitBackgroundWrites the sources are %v, want legion/arch read at %s", sourceStrings(sources), shaArch)
	}
	if got := imports(); got != 1 {
		t.Fatalf("after awaitBackgroundWrites the import appended %d architecture events, want 1", got)
	}
}

// treeHold holds each read of one commit's trees until it is let go, or until its request ends.
type treeHold struct {
	reached chan struct{}
	release chan struct{}
	reach   sync.Once
	let     sync.Once
	waiting atomic.Int32
}

func newTreeHold() *treeHold {
	return &treeHold{reached: make(chan struct{}), release: make(chan struct{})}
}

func (h *treeHold) letGo() { h.let.Do(func() { close(h.release) }) }

// movingArchitectureHead answers legion/arch's head lookups with head, and the trees and blobs of
// each commit from files. It holds each tree read of a commit the test holds (hold) until that
// hold is let go, and sends every other request to next.
type movingArchitectureHead struct {
	next  http.Handler
	files map[string]map[string]string

	mu    sync.Mutex
	head  string
	heads int
	holds map[string]*treeHold
}

// hold holds the tree reads of commit from now on, until the hold it answers is let go; the test's
// end lets it go.
func (m *movingArchitectureHead) hold(t *testing.T, commit string) *treeHold {
	t.Helper()
	held := newTreeHold()
	t.Cleanup(held.letGo)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.holds[commit] = held
	return held
}

func (m *movingArchitectureHead) moveHead(commit string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.head = commit
}

// headLookups counts the importer's lookups of the head (GET .../commits/main); a save's check of
// the branch reads git/ref/heads and is not counted.
func (m *movingArchitectureHead) headLookups() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.heads
}

func (m *movingArchitectureHead) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/legion/arch/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.heads++
		head := m.head
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/vnd.github.sha")
		fmt.Fprint(w, head)
	})
	mux.HandleFunc("GET /repos/legion/arch/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		commit, dir, _ := strings.Cut(r.PathValue("ref"), ":")
		m.mu.Lock()
		held := m.holds[commit]
		m.mu.Unlock()
		if held != nil {
			held.waiting.Add(1)
			held.reach.Do(func() { close(held.reached) })
			select {
			case <-held.release:
			case <-r.Context().Done():
				return
			}
		}
		files := m.files[commit]
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		digest := sha256.New()
		for _, name := range names {
			fmt.Fprintf(digest, "%s\x00%s\x00", name, files[name])
		}
		subSHA := "tree-" + hex.EncodeToString(digest.Sum(nil))[:12]
		var tree map[string]any
		if dir == ".dispatch" {
			tree = map[string]any{"sha": "dispatch-" + subSHA, "truncated": false, "tree": []map[string]any{
				{"path": "architecture", "mode": "040000", "type": "tree", "sha": subSHA},
			}}
		} else {
			entries := []map[string]any{}
			for _, name := range names {
				entries = append(entries, map[string]any{
					"path": name, "mode": "100644", "type": "blob", "sha": commit + "." + name, "size": len(files[name]),
				})
			}
			tree = map[string]any{"sha": subSHA, "truncated": false, "tree": entries}
		}
		if err := json.NewEncoder(w).Encode(tree); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.HandleFunc("GET /repos/legion/arch/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		commit, name, _ := strings.Cut(r.PathValue("sha"), ".")
		content, ok := m.files[commit][name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.Handle("/", m.next)
	mux.ServeHTTP(w, r)
}

// movingArchitectureRig is a server whose GitHub serves legion/arch's head at shaOne, then shaTwo
// once the test moves it. heldOne holds each tree read of shaOne until the test lets it go; the holds
// are let go before the GitHub server closes.
type movingArchitectureRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	moving   *movingArchitectureHead
	heldOne  *treeHold
	options  testServerOptions
}

// newMovingArchitectureServer serves CORE with the rig's GitHub.
func newMovingArchitectureServer(t *testing.T) movingArchitectureRig {
	t.Helper()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: archFiles()}},
	}
	rig := movingArchitectureRig{moving: &movingArchitectureHead{
		next: fake.handler(t), head: shaOne, holds: map[string]*treeHold{},
		files: map[string]map[string]string{shaOne: archFiles(), shaTwo: infraFiles()},
	}}
	rig.options = architectureAppOptions(t, fake)
	rig.options.githubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: rig.moving.ServeHTTP})
	rig.heldOne = rig.moving.hold(t, shaOne)
	rig.handler, rig.database, _, rig.served = newRegisteredTestServer(t, rig.options)
	createTestProject(t, rig.handler, "CORE")
	return rig
}

// anotherProcess starts a second server on the rig's database and GitHub, as a second process of
// one deployment: its importer shares no flight with the first server's.
func (rig movingArchitectureRig) anotherProcess(t *testing.T) http.Handler {
	t.Helper()
	options := rig.options
	options.store = rig.database
	handler, _, _, _ := newRegisteredTestServer(t, options)
	return handler
}

func saveArchSource(t *testing.T, handler http.Handler, what string) {
	t.Helper()
	saveArchSourceOn(t, handler, "main", what)
}

func saveArchSourceOn(t *testing.T, handler http.Handler, branch, what string) {
	t.Helper()
	saved := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]string{"branch": branch}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("%s of CORE's legion/arch: status=%d body=%s", what, saved.Code, saved.Body.String())
	}
}

func syncedCommits(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select payload->>'commit' from events where project_key = 'CORE' and type = 'architecture.synced' order by id
	`)
	if err != nil {
		t.Fatalf("read the architecture.synced events: %v", err)
	}
	defer rows.Close()
	var commits []string
	for rows.Next() {
		var commit string
		if err := rows.Scan(&commit); err != nil {
			t.Fatalf("scan an architecture.synced event: %v", err)
		}
		commits = append(commits, commit)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the architecture.synced events: %v", err)
	}
	return commits
}

func requireArchSourceSettledAt(t *testing.T, handler http.Handler, database *store.Store, commit string) {
	t.Helper()
	sources := listSources(t, handler, "CORE")
	if len(sources) != 1 || sources[0].LastCommit == nil || *sources[0].LastCommit != commit || sources[0].LastError != nil {
		t.Fatalf("the sources are %v; want legion/arch at %s with no error", sourceStrings(sources), commit)
	}
	if owed := countRows(t, database, `select count(*) from architecture_sources where read_owed_at is not null`); owed != 0 {
		t.Fatalf("%d sources are still owed a read; want none", owed)
	}
}

// A save in Settings during a read of the source leaves the read's claim in place, so no read starts
// beside it, and adds one to the source's count of saves, so the read, which read the settings the
// save replaced, stores nothing. Once the held read ends, the read the save owes is the one import
// after it: it reads the moved head, and only that head's import is recorded. Both saves go through
// the Settings PUT.
func TestASettingsSaveDuringAReadKeepsItsClaimAndTheReadStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	handler, database, served, moving, heldOne := rig.handler, rig.database, rig.served, rig.moving, rig.heldOne
	claimOf := func() (claim *string, saves int64) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `
			select read_claim, settings_saves from architecture_sources where project_key = 'CORE'
		`).Scan(&claim, &saves); err != nil {
			t.Fatalf("read the source's claim: %v", err)
		}
		return claim, saves
	}

	saveArchSource(t, handler, "the first save")
	testwait.Receive(t, "the first save's read to reach its tree read at "+shaOne, heldOne.reached)
	held, saves := claimOf()
	if held == nil {
		t.Fatal("the source holds no claim while the first save's read is held; want that read's claim")
	}
	moving.moveHead(shaTwo)
	saveArchSource(t, handler, "the second save, during the held read")
	if claim, after := claimOf(); claim == nil || *claim != *held || after != saves+1 {
		t.Fatalf("after the second save the source holds claim %v with %d saves; want the held read's claim %s kept and %d saves",
			claim, after, *held, saves+1)
	}
	lookups := moving.headLookups()
	heldOne.letGo()
	awaitBackgroundWrites(t, served)
	if more := moving.headLookups() - lookups; more != 1 {
		t.Fatalf("after the held read ended the importer looked the head up %d more times; want 1, the read the second save owes", more)
	}
	requireArchSourceSettledAt(t, handler, database, shaTwo)
	if got, want := syncedCommits(t, database), []string{shaTwo}; !reflect.DeepEqual(got, want) {
		t.Fatalf("architecture.synced events name %v; want %v: the held read stores nothing", got, want)
	}
}

// A read held at the head before a move, whose claim lapses as a stopped process's does, stores
// nothing once it ends: a person's sync read the moved head, and a save in Settings after that sync
// clears the read rows and owes a read, which reads the moved head again. The source and its events
// stay at the moved head. The save goes through the Settings PUT.
func TestASettingsReSaveAfterASyncPastAHeldReadNeverLeavesTheEarlierHead(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	handler, database, served, moving, heldOne := rig.handler, rig.database, rig.served, rig.moving, rig.heldOne

	saveArchSource(t, handler, "the first save")
	testwait.Receive(t, "the first save's read to reach its tree read at "+shaOne, heldOne.reached)
	if _, err := database.Pool.Exec(context.Background(),
		`update architecture_sources set read_claim_until = now() - interval '1 second' where read_claim is not null`); err != nil {
		t.Fatalf("let the held read's claim lapse: %v", err)
	}
	moving.moveHead(shaTwo)
	if synced := syncSource(t, handler, "CORE", "legion/arch"); synced.LastCommit == nil || *synced.LastCommit != shaTwo {
		t.Fatalf("the person's sync answered %s; want legion/arch at %s", synced, shaTwo)
	}
	saveArchSource(t, handler, "the save after the sync")
	heldOne.letGo()
	awaitBackgroundWrites(t, served)
	requireArchSourceSettledAt(t, handler, database, shaTwo)
	if got := syncedCommits(t, database); slices.Contains(got, shaOne) || !slices.Contains(got, shaTwo) {
		t.Fatalf("architecture.synced events name %v; want %s and never %s: the held read stores nothing", got, shaTwo, shaOne)
	}
}

// A person's Refresh whose read another process's Refresh took waits for a stored answer that covers
// its mark. A save in Settings after that answer clears the source's read and owes a new one, and
// the stored answer no longer covers the mark: the waiting Refresh answers the row the save's read
// stores, never the row the save cleared. The Refreshes and the save go through the HTTP routes; the
// second Refresh goes to a second server on the same database, as a second process, since a second
// Refresh in one process joins the first's flight.
func TestARefreshWhoseCoverASettingsSaveClearedAnswersTheSavesRead(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	handler, database, served, moving, heldOne := rig.handler, rig.database, rig.served, rig.moving, rig.heldOne
	refresh := func() <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- dispatchRequest(t, handler, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice")
		}()
		return answered
	}

	saveArchSource(t, handler, "the first save")
	testwait.Receive(t, "the first save's read to reach its tree read at "+shaOne, heldOne.reached)
	first := refresh()
	testwait.Eventually(t, "the first Refresh's read to wait at the tree read of "+shaOne+" beside the save's read",
		func() bool { return heldOne.waiting.Load() == 2 })
	moving.moveHead(shaTwo)
	other := rig.anotherProcess(t)
	if second := syncSource(t, other, "CORE", "legion/arch"); second.LastCommit == nil || *second.LastCommit != shaTwo {
		t.Fatalf("the second process's Refresh answered %s; want legion/arch at %s", second, shaTwo)
	}
	heldTwo := moving.hold(t, shaTwo)
	saveArchSource(t, handler, "the save after the second Refresh")
	testwait.Receive(t, "the save's read to reach its tree read at "+shaTwo, heldTwo.reached)
	var answeredMarks int64
	if err := database.Pool.QueryRow(context.Background(),
		`select answered_marks from architecture_sources where project_key = 'CORE'`).Scan(&answeredMarks); err != nil || answeredMarks != 0 {
		t.Fatalf("after the save the source's answered mark is %d (err %v); want 0: an answer stored before the save covers no mark", answeredMarks, err)
	}
	heldOne.letGo()
	testwait.Quiet(t, "the first Refresh's answer while the save's read is held", first, 5*time.Second,
		"a Refresh that waits for a cover looks at the row each 250 ms and leaves no state the test can read, "+
			"its Postgres I/O cannot run in synctest, and the one later action that ends its wait, letting the "+
			"save's read go, is what the span is before; 5 s is twenty of its looks after the rest of its read")
	heldTwo.letGo()
	answer := testwait.Receive(t, "the first Refresh's answer once the save's read is let go", first)
	if answer.Code != http.StatusOK {
		t.Fatalf("the first Refresh answered %d %s; want 200", answer.Code, answer.Body.String())
	}
	if got := decodeStrict[architectureSourceWrite](t, answer).architectureSourceResponse; got.LastCommit == nil || *got.LastCommit != shaTwo {
		t.Fatalf("the first Refresh answered %s; want legion/arch at %s, the save's read", got, shaTwo)
	}
	awaitBackgroundWrites(t, served)
	requireArchSourceSettledAt(t, handler, database, shaTwo)
}

// A save in Settings that moves a source to another branch while a person's Refresh reads the old
// branch fences that read: the Refresh stores nothing, then reads the new branch and answers it,
// never the row the save cleared. The Refresh and both saves go through the HTTP routes.
func TestARefreshDuringASaveThatChangesTheBranchAnswersTheNewBranch(t *testing.T) {
	t.Parallel()
	rig := newMovingArchitectureServer(t)
	handler, database, served, moving, heldOne := rig.handler, rig.database, rig.served, rig.moving, rig.heldOne
	answered := make(chan *httptest.ResponseRecorder, 1)

	saveArchSource(t, handler, "the save on main")
	testwait.Receive(t, "the save's read to reach its tree read at "+shaOne, heldOne.reached)
	go func() {
		answered <- dispatchRequest(t, handler, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice")
	}()
	testwait.Eventually(t, "the Refresh's read of main to wait at the tree read of "+shaOne+" beside the save's read",
		func() bool { return heldOne.waiting.Load() == 2 })
	moving.moveHead(shaTwo)
	saveArchSourceOn(t, handler, "release", "the save on release, during the Refresh")
	heldOne.letGo()
	answer := testwait.Receive(t, "the Refresh's answer", answered)
	if answer.Code != http.StatusOK {
		t.Fatalf("the Refresh answered %d %s; want 200", answer.Code, answer.Body.String())
	}
	got := decodeStrict[architectureSourceWrite](t, answer).architectureSourceResponse
	if got.Branch != "release" || got.LastCommit == nil || *got.LastCommit != shaTwo || got.LastError != nil {
		t.Fatalf("the Refresh answered %s; want legion/arch on release at %s with no error, not the row the save cleared", got, shaTwo)
	}
	awaitBackgroundWrites(t, served)
	requireArchSourceSettledAt(t, handler, database, shaTwo)
	if got := syncedCommits(t, database); slices.Contains(got, shaOne) || !slices.Contains(got, shaTwo) {
		t.Fatalf("architecture.synced events name %v; want %s and never %s: the reads of main store nothing", got, shaTwo, shaOne)
	}
}

func syncSource(t *testing.T, handler http.Handler, project, repo string) architectureSourceResponse {
	t.Helper()
	synced := dispatchRequest(t, handler, http.MethodPost, sourcePath(project, repo)+"/sync", nil, "alice")
	if synced.Code != http.StatusOK {
		t.Fatalf("sync %s source %s: status=%d body=%s", project, repo, synced.Code, synced.Body.String())
	}
	return decodeStrict[architectureSourceWrite](t, synced).architectureSourceResponse
}

func syncSources(t *testing.T, handler http.Handler, project string) []architectureSourceResponse {
	t.Helper()
	synced := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/sync", nil, "alice")
	if synced.Code != http.StatusOK {
		t.Fatalf("sync %s sources: status=%d body=%s", project, synced.Code, synced.Body.String())
	}
	return decodeStrict[[]architectureSourceResponse](t, synced)
}

func listSources(t *testing.T, handler http.Handler, project string) []architectureSourceResponse {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/architecture-sources", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list %s sources: status=%d body=%s", project, listed.Code, listed.Body.String())
	}
	return decodeStrict[[]architectureSourceResponse](t, listed)
}

func sourceID(t *testing.T, database *store.Store, project, repo string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(),
		`select id from architecture_sources where project_key = $1 and repo = $2`, project, repo).Scan(&id); err != nil {
		t.Fatalf("read the id of %s source %s: %v", project, repo, err)
	}
	return id
}

func sourceEvents(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(project_key, '') || ' ' || (payload->'source'->>'repo') || '@' || (payload->'source'->>'branch') ||
		       ' deleted=' || (payload->>'deleted') || ' by ' || (actor->>'id')
		from events where type = 'settings.architecture_source.updated' order by id
	`)
	if err != nil {
		t.Fatalf("query events: %v", err)
	}
	defer rows.Close()
	events := []string{}
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read events: %v", err)
	}
	return events
}

// A project lists its sources in the order it added them; saving a repository it already has
// changes that source's branch in place. Each save answers the row it wrote and imports the source
// at once, so the list after it shows that import.
func TestArchitectureSourcesListAddAndChangeBranch(t *testing.T) {
	t.Parallel()
	fake := twoSourceFake()
	fake.installations["legion/arch"] = "write"
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")

	if empty := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/architecture-sources", nil, "alice"); empty.Code != http.StatusOK ||
		strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("list without a source: status=%d body=%s", empty.Code, empty.Body.String())
	}
	if absent := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/NOPE/architecture-sources", nil, "alice"); absent.Code != http.StatusNotFound {
		t.Fatalf("list for a project that does not exist: status=%d body=%s", absent.Code, absent.Body.String())
	}

	saved := putSource(t, handler, "CORE", "Legion/Arch.git", "main")
	if got, want := saved.String(), "CORE legion/arch@main enabled=true commit=- error=- components=0"; got != want {
		t.Fatalf("saved source = %s, want %s", got, want)
	}
	if fake.tokenMints != 1 {
		t.Fatalf("the access check and the save's import minted %d tokens, want 1: the import takes the token the check minted", fake.tokenMints)
	}
	var installationID int64
	if err := database.Pool.QueryRow(context.Background(),
		"select installation_id from architecture_sources where project_key = 'CORE' and repo = 'legion/arch'").Scan(&installationID); err != nil || installationID != 77 {
		t.Fatalf("persisted installation id: got %d, err %v, want 77", installationID, err)
	}

	putSource(t, handler, "CORE", "acme/infra", "main")
	createTestProject(t, handler, "APP")
	putSource(t, handler, "APP", "acme/infra", "main")

	if got, want := sourceStrings(listSources(t, handler, "CORE")), []string{
		"CORE legion/arch@main enabled=true commit=" + shaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + shaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("CORE sources = %q, want %q", got, want)
	}
	settings := dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/architecture-sources", nil, "alice")
	if settings.Code != http.StatusOK {
		t.Fatalf("list every source: status=%d body=%s", settings.Code, settings.Body.String())
	}
	if got, want := sourceStrings(decodeStrict[[]architectureSourceResponse](t, settings)), []string{
		"APP acme/infra@main enabled=true commit=" + shaInfra + " error=- components=1",
		"CORE legion/arch@main enabled=true commit=" + shaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + shaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("every source = %q, want %q", got, want)
	}

	if got, want := sourceStrings(syncSources(t, handler, "CORE")), []string{
		"CORE legion/arch@main enabled=true commit=" + shaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + shaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("synced CORE sources = %q, want %q", got, want)
	}

	before := sourceID(t, database, "CORE", "legion/arch")
	if got, want := putSource(t, handler, "CORE", "legion/arch", "release").String(), "CORE legion/arch@release enabled=true commit=- error=- components=2"; got != want {
		t.Fatalf("re-saved source = %s, want %s", got, want)
	}
	if after := sourceID(t, database, "CORE", "legion/arch"); after != before {
		t.Fatalf("re-save moved legion/arch from id %d to %d", before, after)
	}
	if got, want := sourceStrings(listSources(t, handler, "CORE")), []string{
		"CORE legion/arch@release enabled=true commit=" + shaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + shaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("CORE sources after the re-save = %q, want %q", got, want)
	}

	if got, want := sourceEvents(t, database), []string{
		"CORE legion/arch@main deleted=false by alice",
		"CORE acme/infra@main deleted=false by alice",
		"APP acme/infra@main deleted=false by alice",
		"CORE legion/arch@release deleted=false by alice",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events = %q, want %q", got, want)
	}
}

// Removing one source retires only the components it projected: another source's components and
// edges stay, and an issue attached to one of each keeps the removed one as unknown. The times
// recorded for the removed components (component_facts) go with them; the other source's stay.
func TestArchitectureSourceDeleteRemovesOnlyItsComponents(t *testing.T) {
	t.Parallel()
	handler, database := newArchitectureSourceServer(t, twoSourceFake())
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	putSource(t, handler, "CORE", "acme/infra", "main")
	syncSources(t, handler, "CORE")
	issue := createComponentIssue(t, handler, "Both sources", nil, map[string]any{"mode": "explicit", "ids": []string{"api", "deploy"}})

	projection := func() string {
		t.Helper()
		var components string
		var depends, snapshots int
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce((select string_agg(s.repo || ' ' || c.id, ', ' order by s.id, c.id)
			                 from components c join architecture_sources s on s.project_key = c.project_key and s.id = c.source_id
			                 where c.project_key = 'CORE'), ''),
			       (select count(*) from component_depends where project_key = 'CORE'),
			       (select count(*) from architecture_snapshots where project_key = 'CORE')
		`).Scan(&components, &depends, &snapshots); err != nil {
			t.Fatalf("read the projection: %v", err)
		}
		return fmt.Sprintf("%s; depends=%d snapshots=%d", components, depends, snapshots)
	}
	if got, want := projection(), "legion/arch api, legion/arch store, acme/infra deploy; depends=1 snapshots=2"; got != want {
		t.Fatalf("projection before the delete = %q, want %q", got, want)
	}
	facts := func() string {
		t.Helper()
		var recorded string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(string_agg(id || ' made=' || (made_at is not null and changed_at = made_at and digest is not null), ', ' order by id), '')
			from component_facts where project_key = 'CORE'
		`).Scan(&recorded); err != nil {
			t.Fatalf("read the component facts: %v", err)
		}
		return recorded
	}
	if got, want := facts(), "api made=true, deploy made=true, store made=true"; got != want {
		t.Fatalf("component facts before the delete = %q, want %q", got, want)
	}

	if deleted := dispatchRequest(t, handler, http.MethodDelete, sourcePath("CORE", "Legion/Arch"), nil, "alice"); deleted.Code != http.StatusNoContent {
		t.Fatalf("delete legion/arch: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	if got, want := projection(), "acme/infra deploy; depends=0 snapshots=2"; got != want {
		t.Fatalf("projection after the delete = %q, want %q", got, want)
	}
	if got, want := facts(), "deploy made=true"; got != want {
		t.Fatalf("component facts after the delete = %q, want %q", got, want)
	}
	read := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"))
	if !reflect.DeepEqual(read.Components.IDs, []string{"deploy"}) || !reflect.DeepEqual(read.Components.Unknown, []string{"api"}) {
		t.Fatalf("issue components after the delete = %+v, want deploy live and api retired", read.Components)
	}
	if got, want := sourceStrings(listSources(t, handler, "CORE")), []string{
		"CORE acme/infra@main enabled=true commit=" + shaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("CORE sources after the delete = %q, want %q", got, want)
	}

	for _, repo := range []string{"legion/arch", "other/repo"} {
		again := dispatchRequest(t, handler, http.MethodDelete, sourcePath("CORE", repo), nil, "alice")
		if again.Code != http.StatusNotFound || decodeBody[map[string]string](t, again)["code"] != "SOURCE_NOT_FOUND" {
			t.Fatalf("delete %s, not a source: status=%d body=%s", repo, again.Code, again.Body.String())
		}
	}
	if got, want := sourceEvents(t, database), []string{
		"CORE legion/arch@main deleted=false by alice",
		"CORE acme/infra@main deleted=false by alice",
		"CORE legion/arch@main deleted=true by alice",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events = %q, want %q", got, want)
	}
}

func TestAgentUsesEveryArchitectureSourceRoute(t *testing.T) {
	t.Parallel()
	handler, database := newArchitectureSourceServer(t, twoSourceFake())
	createTestProject(t, handler, "CORE")
	session := func(id string) map[string]string { return map[string]string{"kind": "session", "id": id} }
	writer := personalTokenHolding(t, database, model.ScopeSettings)

	shared := agentRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]any{
		"branch": "main", "actor": session("agent-architecture-put"),
	}, "agent-token")
	if shared.Code != http.StatusForbidden || shared.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopeSettings) {
		t.Fatalf("the shared token's put: status=%d body=%s, want 403 naming settings", shared.Code, shared.Body.String())
	}
	unnamed := agentRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]any{"branch": "main"}, writer)
	if unnamed.Code != http.StatusBadRequest || decodeBody[map[string]string](t, unnamed)["code"] != "ACTOR_KIND" {
		t.Fatalf("agent put without an actor: status=%d body=%s", unnamed.Code, unnamed.Body.String())
	}
	for _, repo := range []string{"legion/arch", "acme/infra"} {
		saved := agentRequest(t, handler, http.MethodPut, sourcePath("CORE", repo), map[string]any{
			"branch": "main", "actor": session("agent-architecture-put"),
		}, writer)
		if saved.Code != http.StatusOK {
			t.Fatalf("agent put %s: status=%d body=%s", repo, saved.Code, saved.Body.String())
		}
		waitForTheSavesImport(t, handler, "CORE", repo)
	}
	var authors string
	if err := database.Pool.QueryRow(t.Context(), `
		select string_agg(repo || ' by ' || (created_by->>'id'), ', ' order by id) from architecture_sources where project_key = 'CORE'
	`).Scan(&authors); err != nil || authors != "legion/arch by agent-architecture-put, acme/infra by agent-architecture-put" {
		t.Fatalf("source authors = %q (err %v)", authors, err)
	}

	for _, target := range []string{"/api/v1/settings/architecture-sources", "/api/v1/projects/CORE/architecture-sources"} {
		listed := agentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
		if listed.Code != http.StatusOK || len(decodeStrict[[]architectureSourceResponse](t, listed)) != 2 {
			t.Fatalf("agent GET %s: status=%d body=%s", target, listed.Code, listed.Body.String())
		}
	}
	one := agentRequest(t, handler, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "agent-token")
	if one.Code != http.StatusOK {
		t.Fatalf("agent sync legion/arch: status=%d body=%s", one.Code, one.Body.String())
	}
	if got, want := decodeStrict[architectureSourceWrite](t, one).String(), "CORE legion/arch@main enabled=true commit="+shaArch+" error=- components=2"; got != want {
		t.Fatalf("agent synced legion/arch = %s, want %s", got, want)
	}
	every := agentRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/architecture-sources/sync", nil, "agent-token")
	if every.Code != http.StatusOK {
		t.Fatalf("agent sync every source: status=%d body=%s", every.Code, every.Body.String())
	}
	if got, want := sourceStrings(decodeStrict[[]architectureSourceResponse](t, every)), []string{
		"CORE legion/arch@main enabled=true commit=" + shaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + shaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("agent synced sources = %q, want %q", got, want)
	}
	if tree := agentRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/architecture", nil, "agent-token"); tree.Code != http.StatusOK {
		t.Fatalf("agent tree: status=%d body=%s", tree.Code, tree.Body.String())
	}
	removed := agentRequest(t, handler, http.MethodDelete, sourcePath("CORE", "acme/infra"), map[string]any{
		"actor": session("agent-architecture-delete"),
	}, writer)
	if removed.Code != http.StatusNoContent {
		t.Fatalf("agent delete acme/infra: status=%d body=%s", removed.Code, removed.Body.String())
	}
	if got, want := sourceEvents(t, database), []string{
		"CORE legion/arch@main deleted=false by agent-architecture-put",
		"CORE acme/infra@main deleted=false by agent-architecture-put",
		"CORE acme/infra@main deleted=true by agent-architecture-delete",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events = %q, want %q", got, want)
	}
}

func TestArchitectureSourceAccessFailuresAnswer409(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{installations: map[string]string{"legion/noread": "none"}}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")

	notInstalled := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/missing"), map[string]string{"branch": "main"}, "alice")
	body := decodeBody[map[string]string](t, notInstalled)
	if notInstalled.Code != http.StatusConflict || body["code"] != "SOURCE_ACCESS" || !strings.Contains(body["error"], "not installed on legion/missing") {
		t.Fatalf("uninstalled repository: status=%d body=%s", notInstalled.Code, notInstalled.Body.String())
	}

	noContents := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/noread"), map[string]string{"branch": "main"}, "alice")
	body = decodeBody[map[string]string](t, noContents)
	if noContents.Code != http.StatusConflict || body["code"] != "SOURCE_ACCESS" || !strings.Contains(body["error"], "Contents: read") {
		t.Fatalf("contents none: status=%d body=%s", noContents.Code, noContents.Body.String())
	}

	if sources := listSources(t, handler, "CORE"); len(sources) != 0 {
		t.Fatalf("refused saves wrote sources: %q", sourceStrings(sources))
	}
	if events := sourceEvents(t, database); len(events) != 0 {
		t.Fatalf("refused saves wrote events: %q", events)
	}
}

func TestArchitectureSourceWithoutAppKeyAnswers409(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, "CORE")
	response := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]string{"branch": "main"}, "alice")
	body := decodeBody[map[string]string](t, response)
	if response.Code != http.StatusConflict || body["code"] != "SOURCE_ACCESS" || !strings.Contains(body["error"], "private key") {
		t.Fatalf("no app key: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestArchitectureSourceInputValidation(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read", "mona-cat_octo/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"mona-cat_octo/arch": {commit: shaArch, files: archFiles()}},
	}
	handler, _ := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")

	for name, input := range map[string]struct{ repo, branch string }{
		"extra segment":                {"legion/arch%2Fdeep", "main"},
		"whitespace":                   {"legion/ar%20ch", "main"},
		"missing branch":               {"legion/arch", "  "},
		"owner charset":                {"leg!on/arch", "main"},
		"owner dot":                    {"le.gion/arch", "main"},
		"owner slash":                  {"leg%2Fion/arch", "main"},
		"owner edge dash":              {"-legion/arch", "main"},
		"owner edge underscore":        {"_legion/arch", "main"},
		"owner past 39 characters":     {strings.Repeat("a", 40) + "/arch", "main"},
		"dot-dot after .git trim":      {"legion/...git", "main"},
		"dot after .git trim":          {"legion/..git", "main"},
		"empty after .git trim":        {"legion/.git", "main"},
		"empty after two .git trims":   {"acme/.git.git", "main"},
		"dot-dot after two .git trims": {"acme/...git.git", "main"},
	} {
		t.Run(name, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", input.repo), map[string]string{"branch": input.branch}, "alice")
			if response.Code != http.StatusBadRequest || decodeBody[map[string]string](t, response)["code"] != "SOURCE_INPUT" {
				t.Fatalf("%s: status=%d body=%s", name, response.Code, response.Body.String())
			}
		})
	}
	for _, request := range []struct{ method, target string }{
		{http.MethodDelete, sourcePath("CORE", "leg!on/arch")},
		{http.MethodPost, sourcePath("CORE", "leg!on/arch") + "/sync"},
	} {
		response := dispatchRequest(t, handler, request.method, request.target, nil, "alice")
		if response.Code != http.StatusBadRequest || decodeBody[map[string]string](t, response)["code"] != "SOURCE_INPUT" {
			t.Fatalf("%s %s: status=%d body=%s", request.method, request.target, response.Code, response.Body.String())
		}
	}
	if fake.tokenMints != 0 {
		t.Fatalf("invalid input reached GitHub: %d mints", fake.tokenMints)
	}
	if owner, name, err := parseSourceRepo("/arch"); err == nil {
		t.Fatalf("parseSourceRepo(/arch) = %q, %q; want an empty owner refused", owner, name)
	}
	if owner, name, err := parseSourceRepo(" Legion/Arch.git\n"); err != nil || owner != "legion" || name != "arch" {
		t.Fatalf("parseSourceRepo(%q) = %q, %q, %v; want legion and arch", " Legion/Arch.git\n", owner, name, err)
	}

	if saved := putSource(t, handler, "CORE", "Mona-Cat_Octo/arch", "main"); saved.Repo != "mona-cat_octo/arch" {
		t.Fatalf("saved a managed user's source as %q, want mona-cat_octo/arch", saved.Repo)
	}

	missingProject := dispatchRequest(t, handler, http.MethodPut, sourcePath("NOPE", "legion/arch"), map[string]string{"branch": "main"}, "alice")
	if missingProject.Code != http.StatusNotFound {
		t.Fatalf("unknown project: status=%d body=%s", missingProject.Code, missingProject.Body.String())
	}
}

// A re-put checks GitHub's grant again before it writes: one GitHub refuses leaves the source as
// its save's import left it and writes no event.
func TestArchitectureSourceRePutRevalidatesBeforeWriting(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "write"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: archFiles()}},
	}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	before := listSources(t, handler, "CORE")
	if got, want := sourceStrings(before), []string{
		"CORE legion/arch@main enabled=true commit=" + shaOne + " error=- components=2",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sources after the save's import = %q, want %q", got, want)
	}

	fake.installations = map[string]string{}
	rePut := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]string{"branch": "release"}, "alice")
	if rePut.Code != http.StatusConflict || decodeBody[map[string]string](t, rePut)["code"] != "SOURCE_ACCESS" {
		t.Fatalf("re-put after uninstall: status=%d body=%s", rePut.Code, rePut.Body.String())
	}
	if after := listSources(t, handler, "CORE"); !reflect.DeepEqual(after, before) {
		t.Fatalf("sources after the refused re-put = %q, want them as before it, last_sync_at included, %q", sourceStrings(after), sourceStrings(before))
	}
	if got, want := sourceEvents(t, database), []string{"CORE legion/arch@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events after the refused re-put = %q, want only the save's, %q", got, want)
	}
}

// A branch the repository does not have is refused before any write, as the sync would refuse it:
// 409 SOURCE_ACCESS naming the branch and the repository, and no source row or event.
func TestArchitectureSourcePutRefusesAMissingBranch(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: archFiles(), branchMissing: true}},
	}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")

	refused := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]string{"branch": "gone"}, "alice")
	if refused.Code != http.StatusConflict {
		t.Fatalf("put on a missing branch: status=%d body=%s, want 409 SOURCE_ACCESS", refused.Code, refused.Body.String())
	}
	if body := decodeBody[map[string]string](t, refused); body["code"] != "SOURCE_ACCESS" || !strings.Contains(body["error"], "the branch does not exist: gone on legion/arch") {
		t.Fatalf("put on a missing branch: body=%s, want SOURCE_ACCESS naming gone on legion/arch", refused.Body.String())
	}
	if sources := listSources(t, handler, "CORE"); len(sources) != 0 {
		t.Fatalf("refused save wrote sources: %q", sourceStrings(sources))
	}
	if events := sourceEvents(t, database); len(events) != 0 {
		t.Fatalf("refused save wrote events: %q", events)
	}
}

// Re-pointing a source at a branch the repository does not have is refused the same way, and the
// stored source keeps its branch, its sync bookkeeping and its components.
func TestArchitectureSourceRePutRefusesAMissingBranch(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: archFiles()}},
	}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	synced := syncSource(t, handler, "CORE", "legion/arch")
	want := "CORE legion/arch@main enabled=true commit=" + shaOne + " error=- components=2"
	if got := synced.String(); got != want {
		t.Fatalf("synced source = %s, want %s", got, want)
	}

	fake.repos["legion/arch"].branchMissing = true
	refused := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]string{"branch": "gone"}, "alice")
	if refused.Code != http.StatusConflict {
		t.Fatalf("re-put on a missing branch: status=%d body=%s, want 409 SOURCE_ACCESS", refused.Code, refused.Body.String())
	}
	if body := decodeBody[map[string]string](t, refused); body["code"] != "SOURCE_ACCESS" || !strings.Contains(body["error"], "the branch does not exist: gone on legion/arch") {
		t.Fatalf("re-put on a missing branch: body=%s, want SOURCE_ACCESS naming gone on legion/arch", refused.Body.String())
	}
	sources := listSources(t, handler, "CORE")
	if got := sourceStrings(sources); !reflect.DeepEqual(got, []string{want}) {
		t.Fatalf("sources after the refused re-put = %q, want %q", got, []string{want})
	}
	if sources[0].LastSyncAt == nil || synced.LastSyncAt == nil || *sources[0].LastSyncAt != *synced.LastSyncAt {
		t.Fatalf("refused re-put moved last_sync_at from %v to %v", synced.LastSyncAt, sources[0].LastSyncAt)
	}
	if got, want := sourceEvents(t, database), []string{"CORE legion/arch@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("source events = %q, want %q", got, want)
	}
}

// A save takes only the name of a branch the repository has. A full commit SHA, a relative ref,
// HEAD or a `refs/` path each resolve to a commit on the sync's commits read, but none is a
// branch: each is refused before any write, 409 SOURCE_ACCESS naming the value and the
// repository, with no source row and no event; and re-pointing a saved source at one leaves the
// source on its branch.
func TestArchitectureSourcePutRefusesACommitThatIsNoBranch(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: archFiles()}},
	}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	commitish := []string{shaOne, "main~1", "main^", "HEAD", "refs/heads/main"}

	refuse := func(t *testing.T, branch string) {
		t.Helper()
		refused := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]string{"branch": branch}, "alice")
		if refused.Code != http.StatusConflict {
			t.Fatalf("put on %q: status=%d body=%s, want 409 SOURCE_ACCESS", branch, refused.Code, refused.Body.String())
		}
		if body := decodeBody[map[string]string](t, refused); body["code"] != "SOURCE_ACCESS" || !strings.Contains(body["error"], "the branch does not exist: "+branch+" on legion/arch") {
			t.Fatalf("put on %q: body=%s, want SOURCE_ACCESS naming %s on legion/arch", branch, refused.Body.String(), branch)
		}
	}
	for _, branch := range commitish {
		t.Run("save "+branch, func(t *testing.T) {
			refuse(t, branch)
			if sources := listSources(t, handler, "CORE"); len(sources) != 0 {
				t.Fatalf("refused save of %q wrote sources: %q", branch, sourceStrings(sources))
			}
			if events := sourceEvents(t, database); len(events) != 0 {
				t.Fatalf("refused save of %q wrote events: %q", branch, events)
			}
		})
	}

	putSource(t, handler, "CORE", "legion/arch", "main")
	saved := listSources(t, handler, "CORE")
	if got, want := sourceStrings(saved), []string{
		"CORE legion/arch@main enabled=true commit=" + shaOne + " error=- components=2",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sources after the save's import = %q, want %q", got, want)
	}
	for _, branch := range commitish {
		t.Run("re-save "+branch, func(t *testing.T) {
			refuse(t, branch)
			if got := listSources(t, handler, "CORE"); !reflect.DeepEqual(got, saved) {
				t.Fatalf("sources after the refused re-save of %q = %q, want them as the save's import left them, last_sync_at included, %q",
					branch, sourceStrings(got), sourceStrings(saved))
			}
			if got, want := sourceEvents(t, database), []string{"CORE legion/arch@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("source events after the refused re-save of %q = %q, want %q", branch, got, want)
			}
		})
	}
}

// The server's importer records a refusal of the notes under the build the server serves, so a
// process of another build reads that tree again.
func TestTheSyncRouteRecordsARefusalOfTheNotesUnderTheServersBuild(t *testing.T) {
	t.Parallel()
	fake := twoSourceFake()
	options := architectureAppOptions(t, fake)
	options.buildCommit = shaRelease
	handler, database, _ := newTestServer(t, options)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	arch := fake.repos["legion/arch"]
	arch.commit = shaBroken
	arch.files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}

	synced := syncSource(t, handler, "CORE", "legion/arch")
	if synced.LastError == nil || !strings.Contains(*synced.LastError, "duplicate component id") {
		t.Fatalf("the sync of notes that do not parse = %s; want the parse failure on the row", synced)
	}
	var build string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(failed_tree_build, '<null>') from architecture_sources
		where project_key = 'CORE' and repo = 'legion/arch' and failed_tree_at = last_sync_at`).Scan(&build); err != nil {
		t.Fatalf("read the recorded refusal: %v", err)
	}
	if build != shaRelease {
		t.Fatalf("the refusal is recorded under build %q; want the server's, %q", build, shaRelease)
	}
}

// The one-source Refresh route (and the `dispatch architecture-sync --repo` command that rides
// it): a happy import answers the updated row; a rejected model still answers 200 with the reason
// on the row, because the HTTP call itself succeeded and the previous projection stays up; a
// credential or branch problem is 409. It imports its own source only.
func TestArchitectureSourceSyncRoute(t *testing.T) {
	t.Parallel()
	fake := twoSourceFake()
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	arch := fake.repos["legion/arch"]
	arch.commit = shaOne

	if missing := agentRequest(t, handler, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "agent-token"); missing.Code != http.StatusNotFound ||
		decodeBody[map[string]string](t, missing)["code"] != "SOURCE_NOT_FOUND" {
		t.Fatalf("sync without a source: status=%d body=%s", missing.Code, missing.Body.String())
	}
	putSource(t, handler, "CORE", "legion/arch", "main")
	putSource(t, handler, "CORE", "acme/infra", "main")
	if want := []string{"legion/arch@main", "legion/arch@main", "acme/infra@main", "acme/infra@main"}; !reflect.DeepEqual(fake.headReads, want) {
		t.Fatalf("head reads of the saves = %q, want %q: each save's access check reads the branch and its import reads the head", fake.headReads, want)
	}
	infra := listSources(t, handler, "CORE")[1]
	if got, want := infra.String(), "CORE acme/infra@main enabled=true commit="+shaInfra+" error=- components=1"; got != want {
		t.Fatalf("acme/infra after its save's import = %s, want %s", got, want)
	}
	fake.headReads = nil
	if other := dispatchRequest(t, handler, http.MethodPost, sourcePath("CORE", "other/repo")+"/sync", nil, "alice"); other.Code != http.StatusNotFound ||
		decodeBody[map[string]string](t, other)["code"] != "SOURCE_NOT_FOUND" {
		t.Fatalf("sync of a repository that is not a source: status=%d body=%s", other.Code, other.Body.String())
	}

	synced := agentRequest(t, handler, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "agent-token")
	if synced.Code != http.StatusOK {
		t.Fatalf("sync: status=%d body=%s", synced.Code, synced.Body.String())
	}
	if got := decodeStrict[architectureSourceWrite](t, synced); got.String() != "CORE legion/arch@main enabled=true commit="+shaOne+" error=- components=2" || got.LastSyncAt == nil {
		t.Fatalf("sync response: %s (last_sync_at %v)", got, got.LastSyncAt)
	}
	components := func() string {
		t.Helper()
		var ids string
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(string_agg(id, ',' order by id), '') from components where project_key = 'CORE'
		`).Scan(&ids); err != nil {
			t.Fatalf("read components: %v", err)
		}
		return ids
	}
	// acme/infra's save imported its one component, deploy; the sync of legion/arch adds api and store.
	if got := components(); got != "api,deploy,store" {
		t.Fatalf("components = %q, want api,deploy,store", got)
	}

	arch.commit = shaBroken
	arch.files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
	rejected := syncSource(t, handler, "CORE", "legion/arch")
	if rejected.LastError == nil || !strings.Contains(*rejected.LastError, "duplicate component id") {
		t.Fatalf("rejected response last_error: %s", rejected)
	}
	if rejected.LastCommit == nil || *rejected.LastCommit != shaOne || rejected.Components != 2 {
		t.Fatalf("rejected import moved the source: %s", rejected)
	}
	if got := components(); got != "api,deploy,store" {
		t.Fatalf("components after a rejected import = %q, want api,deploy,store", got)
	}

	arch.commit = shaNul
	arch.files = map[string]string{"api.md": "---\ntitle: \"HTTP\\0API\"\n---\nThe API.\n", "store.md": "---\ntitle: Store\n---\nThe store.\n"}
	escaped := syncSource(t, handler, "CORE", "legion/arch")
	if escaped.LastError == nil || !strings.Contains(*escaped.LastError, "api.md: front matter title") || escaped.LastCommit == nil || *escaped.LastCommit != shaOne {
		t.Fatalf("front matter NUL response: %s", escaped)
	}

	arch.commit = shaNulKey
	arch.files = map[string]string{"api.md": "---\n\"\\0\": value\n---\nThe API.\n", "store.md": "---\ntitle: Store\n---\nThe store.\n"}
	key := syncSource(t, handler, "CORE", "legion/arch")
	if key.LastError == nil || !strings.Contains(*key.LastError, "api.md: front matter") || strings.IndexByte(*key.LastError, 0) >= 0 || key.LastCommit == nil || *key.LastCommit != shaOne {
		t.Fatalf("front matter NUL key response: %s", key)
	}

	arch.treeStatus = http.StatusInternalServerError
	syncUnderAKey := func() *httptest.ResponseRecorder {
		return keyedRequest(t, handler, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice", "sync-while-github-fails")
	}
	unread := syncUnderAKey()
	if unread.Code != http.StatusOK {
		t.Fatalf("sync while GitHub fails: status=%d body=%s", unread.Code, unread.Body.String())
	}
	failed := decodeStrict[architectureSourceWrite](t, unread)
	if failed.LastError == nil || !strings.Contains(*failed.LastError, "status 500") || failed.LastCommit == nil || *failed.LastCommit != shaOne {
		t.Fatalf("sync while GitHub fails: %s; want GitHub's failure on the row", failed)
	}
	arch.treeStatus = 0
	if again := syncUnderAKey(); again.Code != http.StatusOK || !replayed(again) || decodeStrict[architectureSourceWrite](t, again).String() != failed.String() {
		t.Fatalf("the same sync sent again under its key: status=%d replayed=%t body=%s; want %s replayed", again.Code, replayed(again), again.Body.String(), failed)
	}

	arch.branchMissing = true
	blocked := dispatchRequest(t, handler, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice")
	if blocked.Code != http.StatusConflict || decodeBody[map[string]string](t, blocked)["code"] != "SOURCE_ACCESS" {
		t.Fatalf("missing branch: status=%d body=%s", blocked.Code, blocked.Body.String())
	}

	for _, read := range fake.headReads {
		if read != "legion/arch@main" {
			t.Fatalf("the one-source sync read %s; head reads %q", read, fake.headReads)
		}
	}
	if got := listSources(t, handler, "CORE")[1]; !reflect.DeepEqual(got, infra) {
		t.Fatalf("acme/infra after legion/arch's syncs = %s (last_sync_at %v), want it as its save's import left it, %s (last_sync_at %v)",
			got, got.LastSyncAt, infra, infra.LastSyncAt)
	}
}

func TestASyncWhoseCommitFailsLandsOnceThroughARetry(t *testing.T) {
	t.Parallel()
	const v2 = "/api/v2/projects/CORE/architecture-syncs"
	const archHead, infraHead = "abababababababababababababababababababab", "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
	both := []string{"legion/arch", "acme/infra"}
	for _, route := range []struct {
		name, target string
		body         any
		imports      []string
	}{
		{"one source", sourcePath("CORE", "acme/infra") + "/sync", nil, []string{"acme/infra"}},
		{"every source", "/api/v1/projects/CORE/architecture-sources/sync", nil, both},
		{"every source for an older client", "/api/v1/projects/CORE/architecture-source/sync", nil, both},
		{"every source at v2", v2, map[string]any{}, both},
		{"named sources at v2", v2, map[string]any{"repos": both}, both},
	} {
		for _, commit := range []struct{ name, wrote string }{
			{"of the installation", `select installation_id = 77 from architecture_sources where repo = 'acme/infra'`},
			{"of the import", `select exists (select from components where id = 'deploy')`},
		} {
			t.Run(route.name+", the commit "+commit.name, func(t *testing.T) {
				t.Parallel()
				fake := twoSourceFake()
				handler, database := newArchitectureSourceServer(t, fake)
				createTestProject(t, handler, "CORE")
				putSource(t, handler, "CORE", "legion/arch", "main")
				putSource(t, handler, "CORE", "acme/infra", "main")
				// Each save imported its source (putSource waits for that import). The syncs below
				// start from the sources as a save leaves them before that import: no commit and no
				// components. The branches move to heads no import has stored, so each try imports a
				// commit with no snapshot yet, and the syncs count only the events after the saves'
				// imports.
				seedExec(t, database, "the sources before their saves' imports", `delete from components where project_key = 'CORE'`)
				seedExec(t, database, "installations that GitHub has replaced",
					`update architecture_sources set installation_id = 1, last_sync_at = null, last_commit = null, last_tree_sha = null`)
				fake.repos["legion/arch"].commit, fake.repos["acme/infra"].commit = archHead, infraHead
				var savesEvents int64
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&savesEvents); err != nil {
					t.Fatalf("read the last event of the saves: %v", err)
				}
				send := func(ctx context.Context) *httptest.ResponseRecorder {
					request := newDispatchRequest(t, http.MethodPost, route.target, route.body, "alice").WithContext(ctx)
					request.Header.Set(contracts.IdempotencyKeyHeader, "sync-after-a-failed-commit")
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					return response
				}

				var failed atomic.Bool
				broken := send(store.WithBeforeRequestWriteCommit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
					var wrote bool
					if err := tx.QueryRow(ctx, commit.wrote).Scan(&wrote); err != nil {
						return err
					}
					if wrote {
						failed.Store(true)
						return fmt.Errorf("the test fails the commit %s", commit.name)
					}
					return nil
				}))
				if !failed.Load() {
					t.Fatalf("no commit %s was failed: %d %s", commit.name, broken.Code, broken.Body)
				}
				if broken.Code != http.StatusInternalServerError {
					t.Errorf("the sync whose commit failed: %d %s, want 500", broken.Code, broken.Body)
				}
				for _, source := range listSources(t, handler, "CORE") {
					if source.LastError != nil {
						t.Errorf("the failed commit is recorded as the result of a sync: %s", source)
					}
				}
				again := send(t.Context())
				if again.Code != http.StatusOK || replayed(again) {
					t.Fatalf("the same sync sent again under its key: %d %s (replayed=%t), want 200 run", again.Code, again.Body, replayed(again))
				}
				want := []string{
					"CORE legion/arch@main enabled=true commit=- error=- components=0",
					"CORE acme/infra@main enabled=true commit=" + infraHead + " error=- components=1",
				}
				if len(route.imports) == 2 {
					want[0] = "CORE legion/arch@main enabled=true commit=" + archHead + " error=- components=2"
				}
				if got := sourceStrings(listSources(t, handler, "CORE")); !reflect.DeepEqual(got, want) {
					t.Errorf("both tries left the sources %q, want %q", got, want)
				}
				rows, err := database.Pool.Query(t.Context(), `
					select type || ' ' || (payload->>'repo') from events where type like 'architecture.%' and id > $1 order by id`, savesEvents)
				if err != nil {
					t.Fatalf("read the events of the imports: %v", err)
				}
				events, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read the events of the imports: %v", err)
				}
				synced := make([]string, len(route.imports))
				for index, repo := range route.imports {
					synced[index] = "architecture.synced " + repo
				}
				if !reflect.DeepEqual(events, synced) {
					t.Errorf("both tries left the events %q, want %q", events, synced)
				}
			})
		}
	}
}

// The every-source Refresh imports each source whatever another's import did, and answers every
// row with its own outcome: one source's model error or access failure is on that row, and the
// other source still imports.
func TestArchitectureSourcesSyncEverySource(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "CORE")
	for _, target := range []string{"/api/v1/projects/CORE/architecture-sources/sync", "/api/v1/projects/NOPE/architecture-sources/sync"} {
		missing := dispatchRequest(t, handler, http.MethodPost, target, nil, "alice")
		if missing.Code != http.StatusNotFound || decodeBody[map[string]string](t, missing)["code"] != "SOURCE_NOT_FOUND" {
			t.Fatalf("POST %s without a source: status=%d body=%s", target, missing.Code, missing.Body.String())
		}
	}

	healthy := map[string]string{
		"legion/arch": "CORE legion/arch@main enabled=true commit=" + shaArch + " error=- components=2",
		"acme/infra":  "CORE acme/infra@main enabled=true commit=" + shaInfra + " error=- components=1",
	}
	for _, tc := range []struct {
		name    string
		failing string
		access  bool
		want    string
	}{
		{"model error on the second source", "acme/infra", false,
			`CORE acme/infra@main enabled=true commit=` + shaInfra + ` error=broken.md: unknown parent "nowhere" components=1`},
		{"model error on the first source", "legion/arch", false,
			`CORE legion/arch@main enabled=true commit=` + shaArch + ` error=broken.md: unknown parent "nowhere" components=2`},
		{"access failure on the second source", "acme/infra", true,
			"CORE acme/infra@main enabled=true commit=" + shaInfra + " error=the branch does not exist: main on acme/infra components=1"},
		{"access failure on the first source", "legion/arch", true,
			"CORE legion/arch@main enabled=true commit=" + shaArch + " error=the branch does not exist: main on legion/arch components=2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := twoSourceFake()
			handler, _ := newArchitectureSourceServer(t, fake)
			createTestProject(t, handler, "CORE")
			putSource(t, handler, "CORE", "legion/arch", "main")
			putSource(t, handler, "CORE", "acme/infra", "main")
			if got, want := sourceStrings(syncSources(t, handler, "CORE")), []string{healthy["legion/arch"], healthy["acme/infra"]}; !reflect.DeepEqual(got, want) {
				t.Fatalf("first sync = %q, want %q", got, want)
			}

			failing := fake.repos[tc.failing]
			if tc.access {
				failing.branchMissing = true
			} else {
				failing.commit = shaBroken
				failing.files = map[string]string{"broken.md": "---\ntitle: Broken\nparent: nowhere\n---\nBroken.\n"}
			}
			fake.headReads = nil
			synced := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/CORE/architecture-sources/sync", nil, "alice")
			if synced.Code != http.StatusOK {
				t.Fatalf("sync every source: status=%d body=%s", synced.Code, synced.Body.String())
			}
			if want := []string{"legion/arch@main", "acme/infra@main"}; !reflect.DeepEqual(fake.headReads, want) {
				t.Fatalf("head reads = %q, want both sources attempted: %q", fake.headReads, want)
			}
			want := []string{healthy["legion/arch"], healthy["acme/infra"]}
			if tc.failing == "legion/arch" {
				want[0] = tc.want
			} else {
				want[1] = tc.want
			}
			rows := decodeStrict[[]architectureSourceResponse](t, synced)
			if got := sourceStrings(rows); !reflect.DeepEqual(got, want) {
				t.Fatalf("sync every source = %q, want %q", got, want)
			}
			for _, row := range rows {
				if row.LastSyncAt == nil || row.CreatedAt == "" || !strings.Contains(string(row.CreatedBy), `"alice"`) {
					t.Fatalf("row %s: last_sync_at %v created_at %q created_by %s", row, row.LastSyncAt, row.CreatedAt, row.CreatedBy)
				}
			}
			if got := sourceStrings(listSources(t, handler, "CORE")); !reflect.DeepEqual(got, want) {
				t.Fatalf("listed after the sync = %q, want %q", got, want)
			}
		})
	}
}

// Re-pointing a source at another branch whose architecture files are
// byte-identical must still re-project: the PUT resets the subtree memory so
// the save's import records a snapshot for the new branch's commit rather than
// taking the unchanged-tree short-circuit against the old branch's import.
func TestArchitectureSourceRePutReprojectsAnIdenticalTree(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: archFiles()}},
	}
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	syncSource(t, handler, "CORE", "legion/arch")

	fake.repos["legion/arch"].commit = shaRelease
	putSource(t, handler, "CORE", "legion/arch", "release")
	syncSource(t, handler, "CORE", "legion/arch")

	var snapshots int
	var snapshotCommit string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), (select commit from architecture_snapshots where project_key = 'CORE' order by id desc limit 1)
		from architecture_snapshots where project_key = 'CORE'
	`).Scan(&snapshots, &snapshotCommit); err != nil {
		t.Fatalf("snapshots: %v", err)
	}
	if snapshots != 2 || snapshotCommit != shaRelease {
		t.Fatalf("snapshots = %d newest %q, want 2 with %s (the re-pointed source must re-project)", snapshots, snapshotCommit, shaRelease)
	}
	var owned string
	if err := database.Pool.QueryRow(context.Background(), `
		select string_agg(distinct s.commit, ',') from components c
		join architecture_snapshots s on s.id = c.snapshot_id where c.project_key = 'CORE'
	`).Scan(&owned); err != nil || owned != shaRelease {
		t.Fatalf("components owned by snapshot %q err %v, want %s", owned, err, shaRelease)
	}
}
