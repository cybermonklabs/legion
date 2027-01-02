//go:build testhooks

package apitest

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
)

const (
	ShaOne   = "1111111111111111111111111111111111111111"
	ShaTwo   = "2222222222222222222222222222222222222222"
	ShaArch  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	ShaInfra = "cccccccccccccccccccccccccccccccccccccccc"
)

type FakeGitHubApp struct {
	Installations   map[string]string
	TokenMints      int
	Repos           map[string]*FakeArchitectureRepo
	Workflows       map[string]string
	WorkflowStatus  int
	workflowMessage string
	HeadReads       []string
	Limited         bool
	RepositoryRead  func()
}

var fixtureBranches = map[string]bool{"main": true, "release": true}

type FakeArchitectureRepo struct {
	Commit        string
	Files         map[string]string
	ciChecks      *string
	BranchMissing bool
	TreeStatus    int
}

func (f *FakeGitHubApp) repo(r *http.Request) *FakeArchitectureRepo {
	return f.Repos[r.PathValue("owner")+"/"+r.PathValue("repo")]
}

func (f *FakeGitHubApp) Handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		contents, ok := f.Installations[r.PathValue("owner")+"/"+r.PathValue("repo")]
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
		f.TokenMints++
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{
			"token":      fmt.Sprintf("ghs_fake_%d", f.TokenMints),
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		}); err != nil {
			t.Errorf("encode token: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if f.RepositoryRead != nil {
			f.RepositoryRead()
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_fake_") {
			t.Errorf("repository read used %q, want an installation token", r.Header.Get("Authorization"))
		}
		if f.Limited {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 77."}`)
			return
		}
		if _, ok := f.Installations[r.PathValue("owner")+"/"+r.PathValue("repo")]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"default_branch":"main"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/actions/workflows/{workflow}", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_fake_") {
			t.Errorf("workflow read used %q, want an installation token", r.Header.Get("Authorization"))
		}
		if f.WorkflowStatus != 0 {
			if f.WorkflowStatus == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "30")
			}
			message := f.workflowMessage
			if message == "" {
				message = "refused"
			}
			refused, err := json.Marshal(map[string]string{"message": message})
			if err != nil {
				t.Fatal(err)
			}
			http.Error(w, string(refused), f.WorkflowStatus)
			return
		}
		path := f.Workflows[r.PathValue("workflow")]
		if _, ok := f.Installations[r.PathValue("owner")+"/"+r.PathValue("repo")]; !ok || path == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"path":%q}`, path)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		f.HeadReads = append(f.HeadReads, r.PathValue("owner")+"/"+r.PathValue("repo")+"@"+r.PathValue("branch"))
		repo := f.repo(r)
		if repo == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if repo.BranchMissing {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s","documentation_url":"https://docs.github.com/rest/commits/commits#get-a-commit","status":"422"}`, r.PathValue("branch"))
			return
		}
		if r.Header.Get("Accept") == "application/vnd.github.sha" {
			w.Header().Set("Content-Type", "application/vnd.github.sha")
			fmt.Fprint(w, repo.Commit)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, repo.Commit)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/ref/heads/{branch...}", func(w http.ResponseWriter, r *http.Request) {
		branch := r.PathValue("branch")
		f.HeadReads = append(f.HeadReads, r.PathValue("owner")+"/"+r.PathValue("repo")+"@"+branch)
		repo := f.repo(r)
		if repo == nil || repo.BranchMissing || !fixtureBranches[branch] {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found","documentation_url":"https://docs.github.com/rest/git/refs#get-a-reference","status":"404"}`)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"ref":    "refs/heads/" + branch,
			"object": map[string]string{"sha": repo.Commit, "type": "commit"},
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
		if repo.TreeStatus != 0 {
			w.WriteHeader(repo.TreeStatus)
			return
		}
		names := make([]string, 0, len(repo.Files))
		for name := range repo.Files {
			names = append(names, name)
		}
		sort.Strings(names)
		digest := sha256.New()
		for _, name := range names {
			fmt.Fprintf(digest, "%s\x00%s\x00", name, repo.Files[name])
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
				"path": name, "mode": "100644", "type": "blob", "sha": "blob-" + name, "size": len(repo.Files[name]),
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
		content, ok := repo.Files[strings.TrimPrefix(blobSHA, "blob-")]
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

func ArchFiles() map[string]string {
	return map[string]string{
		"api.md":   "---\ntitle: HTTP API\ndepends_on: {store: build}\n---\nThe API.\n",
		"store.md": "---\ntitle: Store\n---\nThe store.\n",
	}
}

func InfraFiles() map[string]string {
	return map[string]string{"deploy.md": "---\ntitle: Deploy\n---\nShipping.\n"}
}

func TwoSourceFake() *FakeGitHubApp {
	return &FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "read", "acme/infra": "read"},
		Repos: map[string]*FakeArchitectureRepo{
			"legion/arch": {Commit: ShaArch, Files: ArchFiles()},
			"acme/infra":  {Commit: ShaInfra, Files: InfraFiles()},
		},
	}
}

type ArchitectureSourceResponse struct {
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

// String is the row without its timestamps and author, for comparing whole rows.
func (s ArchitectureSourceResponse) String() string {
	optional := func(value *string) string {
		if value == nil {
			return "-"
		}
		return *value
	}
	return fmt.Sprintf("%s %s@%s enabled=%t commit=%s error=%s components=%d",
		s.Project, s.Repo, s.Branch, s.Enabled, optional(s.LastCommit), optional(s.LastError), s.Components)
}

func DecodeStrict[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.DisallowUnknownFields()
	var value T
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode response body %q: %v", response.Body.String(), err)
	}
	return value
}

func CreateTestProject(t testing.TB, handler http.Handler, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if response := DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
			"key": key, "name": key,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
}

func SourceStrings(sources []ArchitectureSourceResponse) []string {
	rows := make([]string, len(sources))
	for index, source := range sources {
		rows[index] = source.String()
	}
	return rows
}

func SourcePath(project, repo string) string {
	return "/api/v2/projects/" + project + "/architecture-sources/" + repo
}

func SourceV1Path(project, repo string) string {
	return "/api/v1/projects/" + project + "/architecture-sources/" + repo
}

func SourceSyncPath(project, repo string) string {
	return SourceV1Path(project, repo) + "/sync"
}

func ArchitectureSyncsPath(project string) string {
	return "/api/v2/projects/" + project + "/architecture-syncs"
}

func ListSources(t *testing.T, handler http.Handler, project string) []ArchitectureSourceResponse {
	t.Helper()
	listed := DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/architecture-sources", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list %s sources: status=%d body=%s", project, listed.Code, listed.Body.String())
	}
	return DecodeStrict[[]ArchitectureSourceResponse](t, listed)
}
