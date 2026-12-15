package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fixture repositories' commits: full 40-hex SHAs, the only answer Ref accepts.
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

// fakeGitHubApp is the GitHub App API surface the access check walks:
// installation lookup, token mint, and the repository read that proves the
// minted token works, plus the commit/tree/blob reads the architecture
// importer uses. installations maps "owner/repo" to its Contents permission;
// a missing repository answers 404. repos holds each repository's architecture
// branch under the same key, so two sources of a project read their own heads
// and files.
type fakeGitHubApp struct {
	installations map[string]string
	tokenMints    int
	repos         map[string]*fakeArchitectureRepo
	// headReads lists every branch head lookup, as "owner/repo@branch", in order: the saves'
	// exact branch reads and the syncs' commit reads, which sources each attempted.
	headReads []string
}

// fixtureBranches are the branches every fixture repository has, unless branchMissing: the exact
// branch read finds these names and no other, as GitHub's finds no SHA, `main~1`, `HEAD` or
// `refs/heads/main`, which the commits route resolves.
var fixtureBranches = map[string]bool{"main": true, "release": true}

// fakeArchitectureRepo is one repository's architecture branch. commit is the
// sha every commit-ish resolves to, and the head of each of fixtureBranches;
// branchMissing answers 422 instead on the commits route, and 404 on the exact
// branch read, as GitHub does for a branch that does not exist, and a repository
// absent from fakeGitHubApp.repos answers 404, as GitHub does for one it cannot find.
// files is keyed by file name inside architecture.SourceDir.
type fakeArchitectureRepo struct {
	commit        string
	files         map[string]string
	branchMissing bool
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
		fmt.Fprint(w, `{}`)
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
		// As GitHub does: the bare sha for Accept: application/vnd.github.sha, JSON otherwise.
		if r.Header.Get("Accept") == "application/vnd.github.sha" {
			w.Header().Set("Content-Type", "application/vnd.github.sha")
			fmt.Fprint(w, repo.commit)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, repo.commit)
	})
	// The exact branch read: GitHub answers 404 for any name that is not exactly a branch's.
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
		if _, dir, ok := strings.Cut(r.PathValue("ref"), ":"); !ok || dir != architecture.SourceDir {
			t.Errorf("tree read %q is not the %s subtree", r.PathValue("ref"), architecture.SourceDir)
		}
		repo := f.repo(r)
		if repo == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// The subtree sha is derived from the files, as git derives it: the
		// same files under another commit (or another repository) answer the
		// same sha, so the unchanged-tree short-circuit is reachable here.
		names := make([]string, 0, len(repo.files))
		for name := range repo.files {
			names = append(names, name)
		}
		sort.Strings(names)
		digest := sha256.New()
		entries := []map[string]any{}
		for _, name := range names {
			fmt.Fprintf(digest, "%s\x00%s\x00", name, repo.files[name])
			entries = append(entries, map[string]any{
				"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(repo.files[name]),
			})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"sha": "tree-" + hex.EncodeToString(digest.Sum(nil))[:12], "truncated": false, "tree": entries,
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
		content, ok := repo.files[strings.TrimPrefix(r.PathValue("sha"), "blob-")]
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

// architectureAppOptions is the options of a server whose GitHub App reads fake's repositories,
// for a test that sets more options of its own.
func architectureAppOptions(t *testing.T, fake *fakeGitHubApp) testServerOptions {
	t.Helper()
	return architectureAppOptionsRecording(t, fake, nil)
}

// architectureAppOptionsRecording is architectureAppOptions with record handed each request the
// App sends fake, before fake answers it (githubtest.Spec.Record).
func architectureAppOptionsRecording(t *testing.T, fake *fakeGitHubApp, record func(*http.Request)) testServerOptions {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Record: record, Handle: fake.handler(t).ServeHTTP}),
	}
}

// archFiles and infraFiles are the models of two sources with no component id in common:
// legion/arch's api depends on its store, and acme/infra holds deploy.
func archFiles() map[string]string {
	return map[string]string{
		"api.md":   "---\ntitle: HTTP API\ndepends_on: [store]\n---\nThe API.\n",
		"store.md": "---\ntitle: Store\n---\nThe store.\n",
	}
}

func infraFiles() map[string]string {
	return map[string]string{"deploy.md": "---\ntitle: Deploy\n---\nShipping.\n"}
}

// twoSourceFake is a GitHub where the App reads legion/arch and acme/infra, each at its own head.
func twoSourceFake() *fakeGitHubApp {
	return &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read", "acme/infra": "read"},
		repos: map[string]*fakeArchitectureRepo{
			"legion/arch": {commit: shaArch, files: archFiles()},
			"acme/infra":  {commit: shaInfra, files: infraFiles()},
		},
	}
}

// architectureSourceResponse is every field of a source row's JSON: decodeSources refuses any
// other, so a server detail (the source's id, its installation id) can never leak into it.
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

// architectureSourceWrite is the answer of a source write that answers one row (a save or a
// sync): every field of architectureSourceResponse and the write's recipients beside them, which
// every write whose answer is an object carries (write_recipients). decodeStrict refuses any
// other field of it too.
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

// createTestProject creates each project a test writes, as a person.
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

// sourcePath addresses project's source from repo ("owner/name").
func sourcePath(project, repo string) string {
	return "/api/v1/projects/" + project + "/architecture-sources/" + repo
}

func putSource(t *testing.T, handler http.Handler, project, repo, branch string) architectureSourceResponse {
	t.Helper()
	saved := dispatchRequest(t, handler, http.MethodPut, sourcePath(project, repo), map[string]string{"branch": branch}, "alice")
	if saved.Code != http.StatusOK {
		t.Fatalf("put %s source %s: status=%d body=%s", project, repo, saved.Code, saved.Body.String())
	}
	return decodeStrict[architectureSourceWrite](t, saved).architectureSourceResponse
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

// sourceEvents lists every settings.architecture_source.updated event as
// "<project> <repo>@<branch> deleted=<bool> by <actor id>", in order.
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
// changes that source's branch in place.
func TestArchitectureSourcesListAddAndChangeBranch(t *testing.T) {
	t.Parallel()
	fake := twoSourceFake()
	fake.installations["legion/arch"] = "write"
	handler, database := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")

	// No source is an ordinary answer, not a missing resource; a project that does not exist is.
	if empty := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/architecture-sources", nil, "alice"); empty.Code != http.StatusOK ||
		strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("list without a source: status=%d body=%s", empty.Code, empty.Body.String())
	}
	if absent := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/NOPE/architecture-sources", nil, "alice"); absent.Code != http.StatusNotFound {
		t.Fatalf("list for a project that does not exist: status=%d body=%s", absent.Code, absent.Body.String())
	}

	// The repository in the path is stored as an issue's own repository is: lowercase, .git trimmed.
	saved := putSource(t, handler, "CORE", "Legion/Arch.git", "main")
	if got, want := saved.String(), "CORE legion/arch@main enabled=true commit=- error=- components=0"; got != want {
		t.Fatalf("saved source = %s, want %s", got, want)
	}
	if fake.tokenMints != 1 {
		t.Fatalf("access check minted %d tokens, want 1", fake.tokenMints)
	}
	var installationID int64
	if err := database.Pool.QueryRow(context.Background(),
		"select installation_id from architecture_sources where project_key = 'CORE' and repo = 'legion/arch'").Scan(&installationID); err != nil || installationID != 77 {
		t.Fatalf("persisted installation id: got %d, err %v, want 77", installationID, err)
	}

	putSource(t, handler, "CORE", "acme/infra", "main")
	createTestProject(t, handler, "APP")
	putSource(t, handler, "APP", "acme/infra", "main")

	// Id order, not repository order: legion/arch was added first.
	if got, want := sourceStrings(listSources(t, handler, "CORE")), []string{
		"CORE legion/arch@main enabled=true commit=- error=- components=0",
		"CORE acme/infra@main enabled=true commit=- error=- components=0",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("CORE sources = %q, want %q", got, want)
	}
	settings := dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/architecture-sources", nil, "alice")
	if settings.Code != http.StatusOK {
		t.Fatalf("list every source: status=%d body=%s", settings.Code, settings.Body.String())
	}
	if got, want := sourceStrings(decodeStrict[[]architectureSourceResponse](t, settings)), []string{
		"APP acme/infra@main enabled=true commit=- error=- components=0",
		"CORE legion/arch@main enabled=true commit=- error=- components=0",
		"CORE acme/infra@main enabled=true commit=- error=- components=0",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("every source = %q, want %q", got, want)
	}

	if got, want := sourceStrings(syncSources(t, handler, "CORE")), []string{
		"CORE legion/arch@main enabled=true commit=" + shaArch + " error=- components=2",
		"CORE acme/infra@main enabled=true commit=" + shaInfra + " error=- components=1",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("synced CORE sources = %q, want %q", got, want)
	}

	// A re-save of legion/arch moves that source to another branch: the same row, its sync
	// bookkeeping reset for the next import, its components kept until then.
	before := sourceID(t, database, "CORE", "legion/arch")
	if got, want := putSource(t, handler, "CORE", "legion/arch", "release").String(), "CORE legion/arch@release enabled=true commit=- error=- components=2"; got != want {
		t.Fatalf("re-saved source = %s, want %s", got, want)
	}
	if after := sourceID(t, database, "CORE", "legion/arch"); after != before {
		t.Fatalf("re-save moved legion/arch from id %d to %d", before, after)
	}
	if got, want := sourceStrings(listSources(t, handler, "CORE")), []string{
		"CORE legion/arch@release enabled=true commit=- error=- components=2",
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

// Every source route is authAny: an agent session lists, saves, refreshes and removes sources,
// and a bearer save or removal is attributed to the session its body names.
func TestAgentUsesEveryArchitectureSourceRoute(t *testing.T) {
	t.Parallel()
	handler, database := newArchitectureSourceServer(t, twoSourceFake())
	createTestProject(t, handler, "CORE")
	session := func(id string) map[string]string { return map[string]string{"kind": "session", "id": id} }

	// A bearer write names its acting session, as every bearer write does.
	unnamed := agentRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]any{"branch": "main"}, "agent-token")
	if unnamed.Code != http.StatusBadRequest || decodeBody[map[string]string](t, unnamed)["code"] != "ACTOR_KIND" {
		t.Fatalf("agent put without an actor: status=%d body=%s", unnamed.Code, unnamed.Body.String())
	}
	for _, repo := range []string{"legion/arch", "acme/infra"} {
		saved := agentRequest(t, handler, http.MethodPut, sourcePath("CORE", repo), map[string]any{
			"branch": "main", "actor": session("agent-architecture-put"),
		}, "agent-token")
		if saved.Code != http.StatusOK {
			t.Fatalf("agent put %s: status=%d body=%s", repo, saved.Code, saved.Body.String())
		}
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
	}, "agent-token")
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

	// Neither refusal wrote anything: no source row, no event.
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

	// The repository is the path's {owner}/{repo}, each segment percent-decoded. The owner is a
	// login as GitHub serves them, so what no login can be is refused: a dot, a slash, an opening
	// hyphen or underscore, and more than GitHub's 39 characters.
	for name, input := range map[string]struct{ repo, branch string }{
		"extra segment":            {"legion/arch%2Fdeep", "main"},
		"whitespace":               {"legion/ar%20ch", "main"},
		"missing branch":           {"legion/arch", "  "},
		"owner charset":            {"leg!on/arch", "main"},
		"owner dot":                {"le.gion/arch", "main"},
		"owner slash":              {"leg%2Fion/arch", "main"},
		"owner edge dash":          {"-legion/arch", "main"},
		"owner edge underscore":    {"_legion/arch", "main"},
		"owner past 39 characters": {strings.Repeat("a", 40) + "/arch", "main"},
		"dot-dot after .git trim":  {"legion/...git", "main"},
		"dot after .git trim":      {"legion/..git", "main"},
		"empty after .git trim":    {"legion/.git", "main"},
		// The stored form is held to the rule too: canonicalising trims one `.git`, and every
		// later read trims another.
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
	// An empty owner never reaches the handler as one: net/http's ServeMux redirects a path that
	// holds `//` to its cleaned form first. So the parse is asked directly.
	if owner, name, err := parseSourceRepo("/arch"); err == nil {
		t.Fatalf("parseSourceRepo(/arch) = %q, %q; want an empty owner refused", owner, name)
	}
	// The parse trims the space around a repository before it reads it, as a deploy repository
	// typed with a space after it carries. The negative control is a parse that reads the value
	// untrimmed, which refuses it.
	if owner, name, err := parseSourceRepo(" Legion/Arch.git\n"); err != nil || owner != "legion" || name != "arch" {
		t.Fatalf("parseSourceRepo(%q) = %q, %q, %v; want legion and arch", " Legion/Arch.git\n", owner, name, err)
	}

	// A managed user's login ends in `_<shortcode>`, and a source in such an account is saved
	// under its lowercased owner like any other.
	if saved := putSource(t, handler, "CORE", "Mona-Cat_Octo/arch", "main"); saved.Repo != "mona-cat_octo/arch" {
		t.Fatalf("saved a managed user's source as %q, want mona-cat_octo/arch", saved.Repo)
	}

	missingProject := dispatchRequest(t, handler, http.MethodPut, sourcePath("NOPE", "legion/arch"), map[string]string{"branch": "main"}, "alice")
	if missingProject.Code != http.StatusNotFound {
		t.Fatalf("unknown project: status=%d body=%s", missingProject.Code, missingProject.Body.String())
	}
}

func TestArchitectureSourceRePutRevalidatesBeforeWriting(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "write"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: archFiles()}},
	}
	handler, _ := newArchitectureSourceServer(t, fake)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")

	// The App gets uninstalled; the re-PUT fails its revalidation and the
	// stored source survives untouched.
	fake.installations = map[string]string{}
	rePut := dispatchRequest(t, handler, http.MethodPut, sourcePath("CORE", "legion/arch"), map[string]string{"branch": "release"}, "alice")
	if rePut.Code != http.StatusConflict || decodeBody[map[string]string](t, rePut)["code"] != "SOURCE_ACCESS" {
		t.Fatalf("re-put after uninstall: status=%d body=%s", rePut.Code, rePut.Body.String())
	}
	if got, want := sourceStrings(listSources(t, handler, "CORE")), []string{
		"CORE legion/arch@main enabled=true commit=- error=- components=0",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("sources after the failed re-put = %q, want %q", got, want)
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
	for _, branch := range commitish {
		t.Run("re-save "+branch, func(t *testing.T) {
			refuse(t, branch)
			if got, want := sourceStrings(listSources(t, handler, "CORE")), []string{
				"CORE legion/arch@main enabled=true commit=- error=- components=0",
			}; !reflect.DeepEqual(got, want) {
				t.Fatalf("sources after the refused re-save of %q = %q, want %q", branch, got, want)
			}
			if got, want := sourceEvents(t, database), []string{"CORE legion/arch@main deleted=false by alice"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("source events after the refused re-save of %q = %q, want %q", branch, got, want)
			}
		})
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
	// Each save read its own branch head; only the syncs' reads below are the one-source sync's.
	if want := []string{"legion/arch@main", "acme/infra@main"}; !reflect.DeepEqual(fake.headReads, want) {
		t.Fatalf("head reads of the saves = %q, want %q", fake.headReads, want)
	}
	fake.headReads = nil
	if other := dispatchRequest(t, handler, http.MethodPost, sourcePath("CORE", "other/repo")+"/sync", nil, "alice"); other.Code != http.StatusNotFound ||
		decodeBody[map[string]string](t, other)["code"] != "SOURCE_NOT_FOUND" {
		t.Fatalf("sync of a repository that is not a source: status=%d body=%s", other.Code, other.Body.String())
	}

	// authAny: an agent bearer may refresh, which is how the command reaches it.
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
	if got := components(); got != "api,store" {
		t.Fatalf("components = %q, want api,store", got)
	}

	// A rejected model: 200, the reason on the row, the projection intact.
	arch.commit = shaBroken
	arch.files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
	rejected := syncSource(t, handler, "CORE", "legion/arch")
	if rejected.LastError == nil || !strings.Contains(*rejected.LastError, "duplicate component id") {
		t.Fatalf("rejected response last_error: %s", rejected)
	}
	if rejected.LastCommit == nil || *rejected.LastCommit != shaOne || rejected.Components != 2 {
		t.Fatalf("rejected import moved the source: %s", rejected)
	}
	if got := components(); got != "api,store" {
		t.Fatalf("components after a rejected import = %q, want api,store", got)
	}

	// Front matter that spells U+0000 as a YAML escape is a rejected model too, not a 500 that
	// records nothing (LEGION-527).
	arch.commit = shaNul
	arch.files = map[string]string{"api.md": "---\ntitle: \"HTTP\\0API\"\n---\nThe API.\n", "store.md": "---\ntitle: Store\n---\nThe store.\n"}
	escaped := syncSource(t, handler, "CORE", "legion/arch")
	if escaped.LastError == nil || !strings.Contains(*escaped.LastError, "api.md: front matter title") || escaped.LastCommit == nil || *escaped.LastCommit != shaOne {
		t.Fatalf("front matter NUL response: %s", escaped)
	}

	// An unknown front-matter key that YAML decodes to U+0000 reaches KnownFields before Parse can
	// name a decoded value. The recorded failure is made storable before it reaches the row/event,
	// so this route is still the same 200 with last_error (LEGION-527).
	arch.commit = shaNulKey
	arch.files = map[string]string{"api.md": "---\n\"\\0\": value\n---\nThe API.\n", "store.md": "---\ntitle: Store\n---\nThe store.\n"}
	key := syncSource(t, handler, "CORE", "legion/arch")
	if key.LastError == nil || !strings.Contains(*key.LastError, "api.md: front matter") || strings.IndexByte(*key.LastError, 0) >= 0 || key.LastCommit == nil || *key.LastCommit != shaOne {
		t.Fatalf("front matter NUL key response: %s", key)
	}

	// A credential- or branch-shaped failure is the one 409: something a human
	// must fix in GitHub or Settings.
	arch.branchMissing = true
	blocked := dispatchRequest(t, handler, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice")
	if blocked.Code != http.StatusConflict || decodeBody[map[string]string](t, blocked)["code"] != "SOURCE_ACCESS" {
		t.Fatalf("missing branch: status=%d body=%s", blocked.Code, blocked.Body.String())
	}

	// None of it touched the other source.
	for _, read := range fake.headReads {
		if read != "legion/arch@main" {
			t.Fatalf("the one-source sync read %s; head reads %q", read, fake.headReads)
		}
	}
	if got, want := listSources(t, handler, "CORE")[1].String(), "CORE acme/infra@main enabled=true commit=- error=- components=0"; got != want {
		t.Fatalf("acme/infra after legion/arch's syncs = %s, want %s", got, want)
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
			// The answer is what the rows now hold.
			if got := sourceStrings(listSources(t, handler, "CORE")); !reflect.DeepEqual(got, want) {
				t.Fatalf("listed after the sync = %q, want %q", got, want)
			}
		})
	}
}

// Re-pointing a source at another branch whose architecture files are
// byte-identical must still re-project: the PUT resets the subtree memory so
// the next sync records a snapshot for the new branch's commit rather than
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

// treeVouch reads CORE's one source from the tree the Architecture page reads (GET
// /api/v1/projects/CORE/architecture): the moment the page judges the source's freshness by, which
// is its trusted_at, or its last_sync_at where the tree answers no trusted_at, beside its
// last_sync_at, its commit and its error ("" for none).
func treeVouch(t *testing.T, handler http.Handler) (vouched, checked time.Time, commit, failure string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/CORE/architecture", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the tree: status=%d body=%s", response.Code, response.Body.String())
	}
	var tree struct {
		Sources []map[string]*string `json:"sources"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &tree); err != nil || len(tree.Sources) != 1 {
		t.Fatalf("the tree answers the sources of %s (err %v); want one", response.Body.String(), err)
	}
	source := tree.Sources[0]
	moment := func(key string) time.Time {
		t.Helper()
		if source[key] == nil {
			t.Fatalf("the tree answers %s null for legion/arch: %s", key, response.Body.String())
		}
		at, err := time.Parse(time.RFC3339Nano, *source[key])
		if err != nil {
			t.Fatalf("the tree's %s for legion/arch: %v", key, err)
		}
		return at
	}
	text := func(key string) string {
		if source[key] == nil {
			return ""
		}
		return *source[key]
	}
	checked = moment("last_sync_at")
	vouched = checked
	if _, answered := source["trusted_at"]; answered {
		vouched = moment("trusted_at")
	}
	return vouched, checked, text("last_commit"), text("last_error")
}

// A source a push's import covers stays trusted on the Architecture page while the import pass
// runs and the delivery intake keeps handling GitHub's events: each pass vouches for it on the tree
// the page reads, at 11, 30 and 55 minutes after the push's import alike, and none asks GitHub
// anything about it, though its branch has moved since with no push, as when GitHub's delivery of a
// push is lost. The controls are what the page must still see: with no pass for 11 minutes the
// tree's newest vouch is 11 minutes old, which the page calls stale; the first pass past the cover's
// hour reads GitHub, records the head the branch moved to, and vouches for the source only as of
// that read; and a push whose import fails is vouched for only as of the failure it recorded. Each
// pass is the import pass's two steps, its work list and a sync of each source on it
// (architecture's syncAll), because architecture.Run's own pass is due on the wall clock, and a
// second one inside the lease's period would be refused as served. Time passes on the database's
// clock, on which the pass judges the cover: the test moves the source's stamps back (advanceTo)
// and reads its ages against the database's now. It fails where the tree vouches for a covered
// source only as of the push's import, which the page calls stale ten minutes on although the
// importer is healthy.
func TestTheTreeKeepsASourceAPushCoversTrustedWhileTheImportPassRuns(t *testing.T) {
	t.Parallel()
	// staleAfter is STALE_AFTER_MS of packages/dispatch/web/src/features/architecture/logic/
	// architecture-model.ts, two import passes.
	const staleAfter = 2 * architecture.SyncInterval
	ctx := context.Background()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: archFiles()}},
	}
	// reads counts the App's requests about legion/arch: its installation, its branch's head, its
	// tree and its files.
	var reads atomic.Int64
	handler, database, deps := newTestServer(t, architectureAppOptionsRecording(t, fake, func(r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/legion/arch") {
			reads.Add(1)
		}
	}))
	importer := deps.Architecture
	// Registered after the server's, so it runs first: the push workers and their imports end
	// before the pool they write to closes.
	testcleanup.Add(t, importer.Close)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	syncComponentTree(t, handler, "legion/arch")

	// pushed hands the importer a push of legion/arch's main that left the branch at after, as the
	// delivery intake does, and waits until its import has recorded what landed holds of the row.
	pushed := func(after, landed string) {
		t.Helper()
		if err := importer.Pushed(ctx, "legion/arch", "main", after); err != nil {
			t.Fatalf("Pushed answered %v; want nil", err)
		}
		testwait.Eventually(t, "the import of the push of legion/arch's main to record "+landed, func() bool {
			var done bool
			err := database.Pool.QueryRow(ctx, `select coalesce(`+landed+`, false) from architecture_sources where project_key = 'CORE'`).Scan(&done)
			return err == nil && done
		})
	}
	pass := func() {
		t.Helper()
		sources, err := importer.ListEnabled(ctx)
		if err != nil {
			t.Fatalf("list the import pass's sources: %v", err)
		}
		for _, source := range sources {
			if _, err := importer.Sync(ctx, source.Project, source.Repo); err != nil {
				t.Fatalf("the pass's import of %s answered %v; want nil", source.Repo, err)
			}
		}
	}
	// advanceTo moves legion/arch's import stamps back so that after has passed on the database's
	// clock since the push's import, as the import pass reads them (architecture's ListEnabled).
	since := time.Duration(0)
	advanceTo := func(after time.Duration) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			update architecture_sources
			set last_sync_at = last_sync_at - make_interval(secs => $1),
			    push_synced_at = push_synced_at - make_interval(secs => $1),
			    cover_checked_at = cover_checked_at - make_interval(secs => $1)
			where project_key = 'CORE'
		`, (after - since).Seconds()); err != nil {
			t.Fatalf("move legion/arch's import stamps %s back: %v", after-since, err)
		}
		since = after
	}
	// age is how long ago moment was on the database's clock.
	age := func(moment time.Time) time.Duration {
		t.Helper()
		var now time.Time
		if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return now.Sub(moment)
	}
	// delivered records that the delivery intake handled a GitHub event now, on the database's
	// clock, as delivery.RecordEventAt stamps it after each event the intake handles.
	delivered := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into delivery_settings (deploy_repo, deploy_workflow_path, production_job_names, pr_checks_workflow_path, updated_by, last_event_at)
			values ('acme/widgets', '.github/workflows/deploy.yml', array['production / production-apply'], '.github/workflows/pr-checks.yml', '{"kind":"system","id":"test"}', now())
			on conflict (singleton) do update set last_event_at = excluded.last_event_at
		`); err != nil {
			t.Fatalf("record the delivery intake's newest event: %v", err)
		}
	}

	// The push names the head the source already records, so its import only stamps the source.
	pushed(shaOne, "push_synced_at = last_sync_at")
	fake.repos["legion/arch"].commit = shaTwo
	before := reads.Load()
	for _, after := range []time.Duration{11 * time.Minute, 30 * time.Minute, 55 * time.Minute} {
		advanceTo(after)
		delivered()
		pass()
		vouched, _, commit, failure := treeVouch(t, handler)
		if old := age(vouched); old > staleAfter {
			t.Fatalf("%s after the push's import and right after a pass, the tree vouches for legion/arch as of %s back; the page calls a source stale past %s, so it shows one the healthy import pass keeps covered as stale",
				after, old, staleAfter)
		}
		if commit != shaOne || failure != "" {
			t.Fatalf("%s after the push's import the tree answers legion/arch at %s (error %q); want %s, the push's, with no error", after, commit, failure, shaOne)
		}
		if asked := reads.Load() - before; asked != 0 {
			t.Fatalf("the passes up to %s after the push's import asked GitHub %d times about legion/arch; want none, the push's import covering it", after, asked)
		}
	}

	advanceTo(66 * time.Minute)
	if vouched, _, _, _ := treeVouch(t, handler); age(vouched) <= staleAfter {
		t.Fatalf("66 minutes after the push's import, with no pass since the one at 55, the tree vouches for legion/arch as of %s back; want more than %s, so the page shows the source of a stopped importer as stale",
			age(vouched), staleAfter)
	}
	delivered()
	pass()
	if reads.Load() == before {
		t.Fatal("the pass past the cover's hour asked GitHub nothing about legion/arch; want its head looked up, which repairs a push GitHub never delivered")
	}
	if vouched, checked, commit, failure := treeVouch(t, handler); commit != shaTwo || failure != "" || !vouched.Equal(checked) {
		t.Fatalf("after the pass past the cover's hour the tree answers legion/arch at %s (error %q), vouched for as of %s and checked at %s; want %s with no error, vouched for as of its check",
			commit, failure, vouched, checked, shaTwo)
	}

	fake.repos["legion/arch"].branchMissing = true
	pushed(shaRelease, "last_error is not null")
	if vouched, checked, _, failure := treeVouch(t, handler); failure == "" || !vouched.Equal(checked) {
		t.Fatalf("after a push whose import failed the tree answers legion/arch with error %q, vouched for as of %s and checked at %s; want the failure, vouched for as of the import that recorded it",
			failure, vouched, checked)
	}
}
