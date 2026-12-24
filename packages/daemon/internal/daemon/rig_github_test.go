package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

type rigGitHubCore struct {
	t          *testing.T
	url        string
	mu         sync.Mutex
	parents    map[string][]string
	refs       map[string]string
	repository string
	requests   *rigGitHubRequests
}

type rigGitHubRequests struct {
	served    int
	unserved  []string
	refWrites []doneByChecksRefWrite
}

type doneByChecksRefWrite struct {
	method, branch, sha, caller string
}

func newRigGitHubCore(t *testing.T, base string) *rigGitHubCore {
	return &rigGitHubCore{t: t, parents: map[string][]string{base: nil}, refs: map[string]string{"main": base}}
}

func (g *rigGitHubCore) registerRoutes(routes *http.ServeMux, repo string) {
	g.repository = strings.TrimPrefix(repo, "/repos/")
	routes.HandleFunc("GET /app", g.app)
	routes.HandleFunc("GET /app/hook/deliveries", g.hookDeliveries)
	routes.HandleFunc("GET /app/installations", g.installations)
	routes.HandleFunc("GET "+repo+"/installation", g.installation)
	routes.HandleFunc("POST /app/installations/{id}/access_tokens", g.accessToken)
	routes.HandleFunc("GET /installation/repositories", g.repositories)
	routes.HandleFunc("GET "+repo+"/commits/{ref}", g.commit)
	routes.HandleFunc("GET "+repo+"/compare/{basehead}", g.compare)
	routes.HandleFunc("GET "+repo+"/git/ref/heads/{branch...}", g.ref)
	routes.HandleFunc("GET "+repo+"/git/refs/heads/{branch...}", g.ref)
	routes.HandleFunc("PATCH "+repo+"/git/refs/heads/{branch...}", g.updateRef)
	routes.HandleFunc("POST "+repo+"/git/refs", g.createRef)
	routes.HandleFunc("GET "+repo+"/collaborators/{user}/permission", g.permission)
	routes.HandleFunc("GET "+repo+"/actions/workflows/{workflow}", g.workflow)
	routes.HandleFunc("GET "+repo+"/actions/workflows/{workflow}/runs", g.workflowRuns)
	routes.HandleFunc("/", g.noRoute)
}

func standInCaller(r *http.Request) string {
	if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+workflowAppToken) {
		return "daemon"
	}
	return "dispatch"
}

func (g *rigGitHubCore) countServed() {
	if g.requests != nil {
		g.mu.Lock()
		g.requests.served++
		g.mu.Unlock()
	}
}

func (g *rigGitHubCore) write(w http.ResponseWriter, status int, body any) {
	g.countServed()
	encoded, err := json.Marshal(body)
	if err != nil {
		g.t.Errorf("encode the stand-in's answer: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}

func (g *rigGitHubCore) noRoute(w http.ResponseWriter, r *http.Request) {
	if g.requests != nil {
		g.mu.Lock()
		g.requests.unserved = append(g.requests.unserved, standInCaller(r)+" "+r.Method+" "+r.URL.RequestURI())
		g.mu.Unlock()
	}
	g.t.Logf("github stand-in: no route for %s %s from %s: 404", r.Method, r.URL.RequestURI(), standInCaller(r))
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

func (g *rigGitHubCore) installationAnswer() map[string]any {
	owner, _, _ := strings.Cut(g.repository, "/")
	return map[string]any{"id": 77, "app_slug": "dispatch-scratch", "account": map[string]any{"login": owner}, "permissions": doneByChecksPermissions()}
}

func doneByChecksPermissions() map[string]string {
	return map[string]string{"contents": "read", "pull_requests": "read", "actions": "read", "statuses": "read", "checks": "read", "metadata": "read"}
}

func (g *rigGitHubCore) installations(w http.ResponseWriter, _ *http.Request) {
	g.write(w, http.StatusOK, []any{g.installationAnswer()})
}

func (g *rigGitHubCore) installation(w http.ResponseWriter, _ *http.Request) {
	g.write(w, http.StatusOK, g.installationAnswer())
}

func (g *rigGitHubCore) app(w http.ResponseWriter, _ *http.Request) {
	g.write(w, http.StatusOK, map[string]any{"id": 1, "slug": "dispatch-scratch", "name": "Dispatch scratch"})
}

func (g *rigGitHubCore) hookDeliveries(w http.ResponseWriter, _ *http.Request) {
	g.write(w, http.StatusOK, []any{})
}

var rigGitHubWorkflows = map[string]int{".github/workflows/deploy.yaml": 101, ".github/workflows/ci.yaml": 102}

func (g *rigGitHubCore) workflow(w http.ResponseWriter, r *http.Request) {
	path := r.PathValue("workflow")
	id, ok := rigGitHubWorkflows[path]
	if !ok {
		g.noRoute(w, r)
		return
	}
	g.write(w, http.StatusOK, map[string]any{"id": id, "path": path, "state": "active"})
}

func (g *rigGitHubCore) workflowRuns(w http.ResponseWriter, r *http.Request) {
	if _, ok := rigGitHubWorkflows[r.PathValue("workflow")]; !ok {
		g.noRoute(w, r)
		return
	}
	g.write(w, http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}})
}

func (g *rigGitHubCore) accessToken(w http.ResponseWriter, _ *http.Request) {
	g.write(w, http.StatusCreated, map[string]any{
		"token": doneByChecksAppToken, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": doneByChecksPermissions(),
	})
}

func (g *rigGitHubCore) repositories(w http.ResponseWriter, _ *http.Request) {
	g.write(w, http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{map[string]any{"full_name": g.repository}}})
}

func (g *rigGitHubCore) resolve(ref string) (string, bool) {
	if head, branch := g.refs[ref]; branch {
		return head, true
	}
	_, held := g.parents[ref]
	return ref, held
}

func (g *rigGitHubCore) holds(commit, ancestor string) bool {
	if commit == ancestor {
		return true
	}
	for _, parent := range g.parents[commit] {
		if g.holds(parent, ancestor) {
			return true
		}
	}
	return false
}

func (g *rigGitHubCore) commit(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	sha, held := g.resolve(r.PathValue("ref"))
	g.mu.Unlock()
	if !held {
		g.write(w, http.StatusUnprocessableEntity, map[string]string{"message": "No commit found for SHA: " + r.PathValue("ref")})
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "vnd.github.sha") {
		g.countServed()
		_, _ = io.WriteString(w, sha)
		return
	}
	g.write(w, http.StatusOK, map[string]string{"sha": sha})
}

func (g *rigGitHubCore) compare(w http.ResponseWriter, r *http.Request) {
	baseRef, headRef, cut := strings.Cut(r.PathValue("basehead"), "...")
	g.mu.Lock()
	base, baseHeld := g.resolve(baseRef)
	head, headHeld := g.resolve(headRef)
	status := "diverged"
	switch {
	case base == head:
		status = "identical"
	case g.holds(base, head):
		status = "behind"
	case g.holds(head, base):
		status = "ahead"
	}
	g.mu.Unlock()
	if !cut || !baseHeld || !headHeld {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.write(w, http.StatusOK, map[string]any{"status": status, "base_commit": map[string]string{"sha": base}, "commits": []any{}})
}

func rigGitHubRef(branch, sha string) map[string]any {
	return map[string]any{"ref": "refs/heads/" + branch, "object": map[string]string{"sha": sha, "type": "commit"}}
}

func (g *rigGitHubCore) ref(w http.ResponseWriter, r *http.Request) {
	branch := r.PathValue("branch")
	g.mu.Lock()
	head, held := g.refs[branch]
	g.mu.Unlock()
	if !held {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.write(w, http.StatusOK, rigGitHubRef(branch, head))
}

func (g *rigGitHubCore) setRef(branch, sha, method, caller string) {
	g.refs[branch] = sha
	if g.requests != nil {
		g.requests.refWrites = append(g.requests.refWrites, doneByChecksRefWrite{method: method, branch: branch, sha: sha, caller: caller})
	}
}

func (g *rigGitHubCore) createRef(w http.ResponseWriter, r *http.Request) {
	var made struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(r.Body).Decode(&made); err != nil {
		g.write(w, http.StatusBadRequest, map[string]string{"message": "Problems parsing JSON"})
		return
	}
	branch, isBranch := strings.CutPrefix(made.Ref, "refs/heads/")
	g.mu.Lock()
	_, exists := g.refs[branch]
	_, held := g.parents[made.SHA]
	if isBranch && !exists && held {
		g.setRef(branch, made.SHA, http.MethodPost, standInCaller(r))
	}
	g.mu.Unlock()
	switch {
	case !isBranch || !held:
		g.write(w, http.StatusUnprocessableEntity, map[string]string{"message": "Object does not exist"})
	case exists:
		g.write(w, http.StatusUnprocessableEntity, map[string]string{"message": "Reference already exists"})
	default:
		g.write(w, http.StatusCreated, rigGitHubRef(branch, made.SHA))
	}
}

func (g *rigGitHubCore) updateRef(w http.ResponseWriter, r *http.Request) {
	var moved struct {
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(r.Body).Decode(&moved); err != nil {
		g.write(w, http.StatusBadRequest, map[string]string{"message": "Problems parsing JSON"})
		return
	}
	branch := r.PathValue("branch")
	g.mu.Lock()
	_, exists := g.refs[branch]
	_, held := g.parents[moved.SHA]
	if exists && held {
		g.setRef(branch, moved.SHA, http.MethodPatch, standInCaller(r))
	}
	g.mu.Unlock()
	if !exists || !held {
		g.write(w, http.StatusUnprocessableEntity, map[string]string{"message": "Reference does not exist"})
		return
	}
	g.write(w, http.StatusOK, rigGitHubRef(branch, moved.SHA))
}

func (g *rigGitHubCore) permission(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("user") != stepRecordsPerson {
		g.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	g.write(w, http.StatusOK, map[string]any{"permission": "write", "user": map[string]string{"login": stepRecordsPerson}})
}

type rigGitHubPull struct {
	number             int
	branch, head, base string
	repository         string
	merged             bool
	merge              string
	openedAt           time.Time
	updatedAt          time.Time
	mergedAt           time.Time
	before             string
	conflicting        bool
}

func (p rigGitHubPull) url() string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", p.repository, p.number)
}

func (p rigGitHubPull) answer(title string, labels []any) map[string]any {
	answer := map[string]any{
		"number": p.number, "title": title, "body": "", "html_url": p.url(),
		"user": map[string]any{"login": stepRecordsPerson}, "labels": labels,
		"state": "open", "merged": false, "merged_at": nil, "closed_at": nil, "merge_commit_sha": nil,
		"mergeable": true, "mergeable_state": "clean", "additions": 1, "deletions": 0,
		"created_at": p.openedAt.UTC().Format(time.RFC3339), "updated_at": p.updatedAt.UTC().Format(time.RFC3339),
		"head": map[string]any{"ref": p.branch, "sha": p.head, "repo": map[string]any{"full_name": p.repository}},
		"base": map[string]any{"ref": p.base, "repo": map[string]any{"full_name": p.repository}},
	}
	if p.conflicting {
		answer["mergeable"], answer["mergeable_state"] = false, "dirty"
	}
	if p.merged {
		merged := p.mergedAt.UTC().Format(time.RFC3339)
		answer["state"], answer["merged"], answer["merged_at"], answer["closed_at"] = "closed", true, merged, merged
		answer["merge_commit_sha"], answer["mergeable_state"] = p.merge, "unknown"
	}
	return answer
}

func (g *doneByChecksGitHub) synchronizeRigPull(number int, push rigDaemonPush, mergeable bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.pulls[number]
	pull.before, pull.head, pull.updatedAt = pull.head, push.Head, time.Now().UTC()
	pull.conflicting = !mergeable
	g.refs[pull.branch] = push.Head
	if prior := g.refs[pull.base]; prior != push.Main {
		g.parents[push.Main] = []string{prior}
		g.refs[pull.base] = push.Main
	}
	g.parents[push.Head] = push.Parents
}

func publishRigPull(p *liveProof, pull rigGitHubPull, title, body, action, event string) string {
	p.t.Helper()
	subject, payload := rigPullEvent(p.t, pull, title, body, action)
	return p.publish(subject, "github", event, payload)
}

func rigPullEvent(t testing.TB, pull rigGitHubPull, title, body, action string) (string, string) {
	t.Helper()
	fields := map[string]string{
		"action": action, "kind": "pr", "repo": pull.repository, "number": strconv.Itoa(pull.number), "title": title,
		"url": pull.url(), "body": body, "author": stepRecordsPerson, "head_ref": pull.branch, "head_sha": pull.head,
		"head_repo": pull.repository, "base_ref": pull.base, "merged": strconv.FormatBool(pull.merged),
		"updated_at": pull.updatedAt.UTC().Format(time.RFC3339),
	}
	if action == "synchronize" && pull.before != "" {
		fields["before"] = pull.before
	}
	if pull.merged {
		fields["merge_commit_sha"], fields["merged_by"] = pull.merge, stepRecordsPerson
		fields["merged_at"] = pull.mergedAt.UTC().Format(time.RFC3339)
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(ghrepo.MustParse(pull.repository)), pull.number), string(payload)
}
