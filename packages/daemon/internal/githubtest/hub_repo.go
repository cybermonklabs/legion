package githubtest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (g *hubRepository) fullName() string { return g.owner + "/" + g.name }
func (g *hubRepository) webURL() string   { return "https://github.com/" + g.fullName() }
func (g *hubRepository) apiURL() string   { return "https://api.github.com/repos/" + g.fullName() }
func (g *hubRepository) nodeID() string   { return fmt.Sprintf("R_hub_%d", g.id) }

func (g *hubRepository) metadata() map[string]any {
	repo := g.repository()
	owner := hubUser(g.owner)
	owner["type"] = "Organization"
	maps.Copy(repo, map[string]any{"name": g.name, "node_id": g.nodeID(), "default_branch": g.defaultBranch, "private": false,
		"visibility": "public", "fork": false, "archived": false, "owner": owner, "html_url": g.webURL(), "url": g.apiURL(),
		"clone_url": g.webURL() + ".git", "ssh_url": "git@github.com:" + g.fullName() + ".git",
		"allow_merge_commit": true, "allow_squash_merge": true, "allow_rebase_merge": true, "allow_auto_merge": false,
		"permissions": map[string]bool{"admin": true, "push": true, "pull": true}})
	return repo
}

func hubPage[T any](w http.ResponseWriter, r *http.Request, rows []T) []T {
	q := r.URL.Query()
	size, _ := strconv.Atoi(q.Get("per_page"))
	if size <= 0 {
		size = 30
	}
	size = min(size, 100)
	page, _ := strconv.Atoi(q.Get("page"))
	page = max(1, page)
	last := (len(rows) + size - 1) / size
	if page > last {
		return rows[:0]
	}
	if page < last {
		q.Set("page", strconv.Itoa(page+1))
		u := *r.URL
		u.Scheme, u.Host, u.RawQuery = "https", "api.github.com", q.Encode()
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, &u))
	}
	start := (page - 1) * size
	return rows[start:min(start+size, len(rows))]
}

func (h *Hub) serveRepository(w http.ResponseWriter, r *http.Request, g *hubRepository, route string, auth hubCredential) bool {
	actor := auth.actor
	first, tail, _ := strings.Cut(route, "/")
	method := r.Method
	if !auth.allows(g) || auth.kind == "invalid" {
		hubMessage(w, 403, "Resource not accessible by integration")
		return true
	}
	switch {
	case route == "" && (method == http.MethodGet || method == http.MethodHead):
		hubJSON(w, 200, g.metadata())
		return true
	case first == "pulls":
		return h.servePull(w, r, g, tail, actor)
	case first == "issues":
		return h.serveIssue(w, r, g, tail, actor)
	case first == "commits" && method == http.MethodGet:
		return h.serveCommit(w, r, g, tail)
	case first == "actions" && method == http.MethodGet:
		return h.serveActions(w, r, g, tail)
	case first == "activity" && method == http.MethodGet && tail == "":
		rows := []map[string]any{}
		q := r.URL.Query()
		for _, row := range slices.Backward(g.activity) {
			if ref, kind := q.Get("ref"), q.Get("activity_type"); (ref == "" || ref == row["ref"]) && (kind == "" || kind == row["activity_type"]) {
				rows = append(rows, row)
			}
		}
		if q.Get("direction") == "asc" {
			slices.Reverse(rows)
		}
		hubJSON(w, 200, hubPage(w, r, rows))
		return true
	case first == "contents" && method == http.MethodGet:
		g.contents(w, r, tail)
		return true
	case route == "readme" && method == http.MethodGet:
		g.contents(w, r, "README.md")
		return true
	case strings.HasPrefix(route, "git/blobs/") && method == http.MethodGet:
		g.serveBlob(w, r, strings.TrimPrefix(route, "git/blobs/"))
		return true
	case first == "branches" && method == http.MethodGet && tail != "":
		g.branch(w, tail)
		return true
	case strings.HasPrefix(route, "rules/branches/") && method == http.MethodGet:
		branch := strings.TrimPrefix(route, "rules/branches/")
		rules := []any{}
		if branch == g.defaultBranch && len(g.required) != 0 {
			rules = append(rules, map[string]any{"type": "required_status_checks", "ruleset_source_type": "Repository",
				"ruleset_source": g.fullName(), "ruleset_id": 1, "parameters": map[string]any{
					"strict_required_status_checks_policy": false, "required_status_checks": g.checkContexts("integration_id")}})
		}
		hubJSON(w, 200, rules)
		return true
	case strings.HasPrefix(route, "git/matching-refs/heads") && method == http.MethodGet:
		prefix := strings.TrimPrefix(route, "git/matching-refs/heads")
		if prefix != "" && !strings.HasPrefix(prefix, "/") {
			return false
		}
		rows := []map[string]any{}
		g.mu.Lock()
		heads := g.heads()
		g.mu.Unlock()
		for _, branch := range slices.Sorted(maps.Keys(heads)) {
			if strings.HasPrefix(branch, strings.TrimPrefix(prefix, "/")) {
				rows = append(rows, refAnswer("refs/heads/"+branch, heads[branch]))
			}
		}
		hubJSON(w, 200, hubPage(w, r, rows))
		return true
	case strings.HasPrefix(route, "git/refs/heads/") && method == http.MethodGet:
		g.readRef(w, strings.TrimPrefix(route, "git/refs/heads/"))
		return true
	case strings.HasPrefix(route, "git/refs/heads/") && (method == http.MethodPatch || method == http.MethodDelete):
		h.updateRef(w, r, g, strings.TrimPrefix(route, "git/refs/heads/"), actor)
		return true
	case method == http.MethodPost && (route == "git/refs" || route == "merges"):
		g.mu.Lock()
		before := g.heads()
		g.mu.Unlock()
		handled := g.Handler(w, r)
		g.mu.Lock()
		h.refChanges(g, before, actor, "")
		g.mu.Unlock()
		return handled
	case first == "collaborators" && method == http.MethodGet && strings.HasSuffix(tail, "/permission"):
		hubJSON(w, 200, map[string]any{"permission": "admin", "role_name": "admin", "user": hubUser(strings.TrimSuffix(tail, "/permission"))})
		return true
	}
	request := r.Clone(r.Context())
	request.URL.Path = "/repos/" + g.fullName() + "/" + route
	return g.Handler(w, request)
}

func (g *hubRepository) heads() map[string]string {
	out, _ := g.git("for-each-ref", "--format=%(refname:strip=2) %(objectname)", "refs/heads/")
	refs := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if branch, sha, ok := strings.Cut(line, " "); ok {
			refs[branch] = sha
		}
	}
	return refs
}

func (h *Hub) refChanges(g *hubRepository, before map[string]string, actor, changedByMerge string) {
	after := g.heads()
	for _, branch := range slices.Sorted(maps.Keys(after)) {
		old, head := before[branch], after[branch]
		if old == head {
			continue
		}
		kind := "push"
		if branch == changedByMerge {
			kind = "pr_merge"
		} else if old == "" {
			kind = "branch_creation"
		}
		h.addActivity(g, branch, kind, old, head, actor)
		for i := range g.pulls {
			pull := &g.pulls[i]
			if pull.State == "open" && pull.Head == branch {
				pull.headSHA, pull.updatedAt = head, time.Now().UTC()
				if base := after[pull.Base]; base != "" {
					pull.baseSHA = base
				}
				h.pullHook(g, *pull, "synchronize", actor, old)
				h.recordCI(g, *pull)
			}
		}
	}
	for _, branch := range slices.Sorted(maps.Keys(before)) {
		if _, ok := after[branch]; !ok {
			h.addActivity(g, branch, "branch_deletion", before[branch], "", actor)
		}
	}
}

func (h *Hub) addActivity(g *hubRepository, branch, kind, before, after, actor string) {
	g.activity = append(g.activity, map[string]any{"id": h.id(), "ref": "refs/heads/" + branch,
		"activity_type": kind, "before": orZero(before), "after": orZero(after), "actor": hubUser(actor), "timestamp": time.Now().UTC()})
}

func (h *Hub) updateRef(w http.ResponseWriter, r *http.Request, g *hubRepository, branch, actor string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	before := g.heads()
	old := before[branch]
	ref := "refs/heads/" + branch
	if old == "" {
		hubMessage(w, 404, "Not Found")
		return
	}
	if r.Method == http.MethodDelete {
		if branch == g.defaultBranch {
			hubMessage(w, 422, "Cannot delete the default branch")
			return
		}
		if _, err := g.git("update-ref", "-d", ref, old); err != nil {
			g.failed(w, "delete ref", err)
			return
		}
		h.refChanges(g, before, actor, "")
		w.WriteHeader(204)
		return
	}
	var change struct {
		SHA   string
		Force bool
	}
	if json.NewDecoder(r.Body).Decode(&change) != nil || !commitPattern.MatchString(change.SHA) {
		hubMessage(w, 422, "Invalid ref update")
		return
	}
	if _, err := g.git("cat-file", "-e", change.SHA+"^{commit}"); err != nil {
		hubMessage(w, 422, "Object does not exist")
		return
	}
	if ff, _ := g.exitsZero("merge-base", "--is-ancestor", old, change.SHA); !ff && !change.Force {
		hubMessage(w, 422, "Update is not a fast forward")
		return
	}
	if _, err := g.git("update-ref", ref, change.SHA, old); err != nil {
		g.failed(w, "update ref", err)
		return
	}
	h.refChanges(g, before, actor, "")
	hubJSON(w, 200, refAnswer(ref, change.SHA))
}

func (g *hubRepository) checkContexts(appField string) []map[string]any {
	checks := []map[string]any{}
	for _, name := range g.required {
		checks = append(checks, map[string]any{"context": name, appField: hubActionsAppID})
	}
	return checks
}

func (g *hubRepository) branch(w http.ResponseWriter, tail string) {
	branch, statusChecks := strings.CutSuffix(tail, "/protection/required_status_checks")
	branch, protection := strings.CutSuffix(branch, "/protection")
	head, err := g.TryHead(branch)
	if err != nil || head == "" {
		hubMessage(w, 404, "Not Found")
		return
	}
	protected := branch == g.defaultBranch && len(g.required) != 0
	// The scenarios' rule: gate passes on every pull request that adds no .fail-me file, so a
	// branch behind its base may merge and the Hub advertises no up-to-date requirement.
	checks := map[string]any{"strict": false, "contexts": g.required, "checks": g.checkContexts("app_id")}
	switch {
	case !protection && !statusChecks:
		hubJSON(w, 200, map[string]any{"name": branch, "commit": map[string]string{"sha": head}, "protected": protected})
	case !protected:
		hubMessage(w, 404, "Branch not protected")
	case statusChecks:
		hubJSON(w, 200, checks)
	default:
		hubJSON(w, 200, map[string]any{"required_status_checks": checks})
	}
}

func (g *hubRepository) contents(w http.ResponseWriter, r *http.Request, file string) {
	ref := r.URL.Query().Get("ref")
	if ref == "" {
		ref = g.defaultBranch
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	commit, err := g.commitOf(strings.TrimPrefix(ref, "refs/heads/"))
	if err != nil || commit == "" || (file != "" && (path.Clean(file) != file || strings.HasPrefix(file, "../"))) {
		hubMessage(w, 404, "Not Found")
		return
	}
	object := commit + ":" + file
	typ, err := g.git("cat-file", "-t", object)
	if err != nil {
		hubMessage(w, 404, "Not Found")
		return
	}
	if typ == "tree" {
		rows, err := g.git("ls-tree", "-z", object)
		if err != nil {
			g.failed(w, "list contents", err)
			return
		}
		entries := []map[string]any{}
		for line := range strings.SplitSeq(strings.TrimSuffix(rows, "\x00"), "\x00") {
			meta, name, ok := strings.Cut(line, "\t")
			fields := strings.Fields(meta)
			if ok && len(fields) == 3 {
				entryType := "file"
				if fields[1] == "tree" {
					entryType = "dir"
				}
				entries = append(entries, map[string]any{"type": entryType, "name": name, "path": path.Join(file, name), "sha": fields[2]})
			}
		}
		hubJSON(w, 200, entries)
		return
	}
	cmd := exec.CommandContext(r.Context(), "git", "cat-file", "blob", object)
	cmd.Dir, cmd.Env = g.dir, g.env
	content, err := cmd.Output()
	if err != nil {
		g.failed(w, "read contents", err)
		return
	}
	if accept := r.Header.Get("Accept"); strings.Contains(accept, ".raw") || strings.Contains(accept, ".v3.raw") {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(content)
		return
	}
	sha, _ := g.git("rev-parse", "--verify", object)
	hubJSON(w, 200, map[string]any{"name": path.Base(file), "path": file, "sha": sha, "type": "file", "size": len(content),
		"encoding": "base64", "content": base64.StdEncoding.EncodeToString(content), "html_url": g.webURL() + "/blob/" + ref + "/" + file})
}

func (g *hubRepository) serveBlob(w http.ResponseWriter, r *http.Request, sha string) {
	if !commitPattern.MatchString(sha) {
		hubMessage(w, 404, "Not Found")
		return
	}
	if strings.Contains(r.Header.Get("Accept"), ".raw") {
		g.readBlob(w, sha)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	data, err := g.blob(sha)
	if err != nil {
		hubMessage(w, 404, "Not Found")
		return
	}
	hubJSON(w, 200, map[string]any{"sha": sha, "size": len(data), "encoding": "base64",
		"content": base64.StdEncoding.EncodeToString(data), "url": g.apiURL() + "/git/blobs/" + sha})
}
