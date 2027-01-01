package githubtest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

func (g *hubRepository) pullID(n int) string { return fmt.Sprintf("PR_hub_%d_%d", g.id, n) }

func (h *Hub) createPull(w http.ResponseWriter, r *http.Request, g *hubRepository, actor string) {
	g.openPullWith(w, r, func(pull *PullRequest, head, base string) map[string]any {
		pull.author, pull.createdAt = actor, time.Now().UTC()
		pull.updatedAt, pull.headSHA, pull.baseSHA = pull.createdAt, head, base
		h.pullHook(g, *pull, "opened", actor, "")
		h.recordCI(g, *pull)
		return g.restPull(*pull)
	})
}

func (g *hubRepository) currentPull(p PullRequest) PullRequest {
	if p.State == "open" {
		if head, _ := g.head(p.Head); head != "" {
			p.headSHA = head
		}
		if base, _ := g.head(p.Base); base != "" {
			p.baseSHA = base
		}
	}
	return p
}

// pullAt returns a copy of the numbered pull request; the Hub's handlers edit that copy and store
// it back. It returns the zero pull request for a number that names none.
func (g *hubRepository) pullAt(number string) (PullRequest, bool) {
	if p, ok := g.pullNumbered(number); ok {
		return *p, true
	}
	return PullRequest{}, false
}

func (g *hubRepository) pullFiles(p PullRequest) ([]map[string]string, error) {
	origin, err := g.git("merge-base", p.baseSHA, p.headSHA)
	if err != nil {
		return nil, err
	}
	return g.changedFiles(origin, p.headSHA)
}

func (g *hubRepository) restPull(p PullRequest) map[string]any {
	result := g.pullResource(p)
	mergeable := g.mergeable(p)
	result["mergeable"], result["mergeable_state"] = mergeable, g.mergeState(p, mergeable)
	if files, err := g.pullFiles(p); err == nil {
		result["changed_files"] = len(files)
	}
	return result
}

func (g *hubRepository) pullResource(p PullRequest) map[string]any {
	result := g.pullAnswer(p, p.headSHA, p.baseSHA, false)
	result["node_id"] = g.pullID(p.Number)
	result["url"] = fmt.Sprintf("%s/pulls/%d", g.apiURL(), p.Number)
	if !p.Merged {
		result["merged_by"] = nil
	}
	for _, name := range []string{"head", "base"} {
		result[name].(map[string]any)["repo"] = g.metadata()
	}
	return result
}

func (g *hubRepository) mergeable(p PullRequest) bool {
	if p.State != "open" || p.baseSHA == "" || p.headSHA == "" {
		return false
	}
	_, err := g.git("merge-tree", "--write-tree", p.baseSHA, p.headSHA)
	return err == nil
}

func (g *hubRepository) mergeState(p PullRequest, mergeable bool) string {
	switch {
	case p.State != "open":
		return "unknown"
	case p.draft:
		return "draft"
	case !mergeable:
		return "dirty"
	case !g.requiredPassed(p):
		return "blocked"
	default:
		return "clean"
	}
}

func (h *Hub) servePull(w http.ResponseWriter, r *http.Request, g *hubRepository, tail, actor string) bool {
	if tail == "" && r.Method == http.MethodPost {
		h.createPull(w, r, g, actor)
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if tail == "" && r.Method == http.MethodGet {
		q := r.URL.Query()
		state := q.Get("state")
		if state == "" {
			state = "open"
		}
		pulls := []PullRequest{}
		for _, p := range g.pulls {
			head, base := q.Get("head"), q.Get("base")
			if (state == "all" || state == p.State) && (head == "" || head == g.owner+":"+p.Head || head == p.Head) && (base == "" || base == p.Base) {
				pulls = append(pulls, p)
			}
		}
		sortBy := q.Get("sort")
		switch sortBy {
		case "updated":
			slices.SortStableFunc(pulls, func(a, b PullRequest) int { return a.updatedAt.Compare(b.updatedAt) })
		case "popularity":
			slices.SortStableFunc(pulls, func(a, b PullRequest) int { return len(g.comments[a.Number]) - len(g.comments[b.Number]) })
		}
		direction := q.Get("direction")
		if direction == "desc" || (direction == "" && sortBy != "long-running") {
			slices.Reverse(pulls)
		}
		rows := []map[string]any{}
		for _, p := range hubPage(w, r, pulls) {
			rows = append(rows, g.restPull(g.currentPull(p)))
		}
		hubJSON(w, 200, rows)
		return true
	}
	number, route, _ := strings.Cut(tail, "/")
	if !hubPullRoute(r.Method, route) {
		return false
	}
	p, found := g.pullAt(number)
	if !found {
		hubMessage(w, 404, "Not Found")
		return true
	}
	p = g.currentPull(p)
	switch route {
	case "":
		if r.Method == http.MethodPatch {
			h.editPull(w, r, g, p, actor)
		} else {
			hubJSON(w, 200, g.restPull(p))
		}
	case "merge":
		if r.Method == http.MethodGet {
			if p.Merged {
				w.WriteHeader(204)
			} else {
				hubMessage(w, 404, "Pull Request is not merged")
			}
		} else {
			h.mergePull(w, r, g, p, actor)
		}
	case "files":
		files, err := g.pullFiles(p)
		if err != nil {
			g.failed(w, "read pull files", err)
			break
		}
		hubJSON(w, 200, hubPage(w, r, files))
	case "commits":
		commits, err := g.PullCommits(p.baseSHA, p.headSHA)
		if err != nil {
			g.failed(w, "read pull commits", err)
			break
		}
		rows := []map[string]any{}
		for _, ref := range hubPage(w, r, commits) {
			commit, err := g.restCommit(ref["sha"].(string))
			if err != nil {
				g.failed(w, "read pull commit", err)
				return true
			}
			rows = append(rows, commit)
		}
		hubJSON(w, 200, rows)
	case "reviews":
		if r.Method == http.MethodPost {
			h.reviewPull(w, r, g, p, actor)
		} else {
			hubJSON(w, 200, hubPage(w, r, hubSlice(g.reviews[p.Number])))
		}
	}
	return true
}

func hubPullRoute(method, route string) bool {
	switch route {
	case "":
		return method == http.MethodGet || method == http.MethodPatch
	case "merge":
		return method == http.MethodGet || method == http.MethodPut
	case "files", "commits":
		return method == http.MethodGet
	case "reviews":
		return method == http.MethodGet || method == http.MethodPost
	default:
		return false
	}
}

func (h *Hub) editPull(w http.ResponseWriter, r *http.Request, g *hubRepository, p PullRequest, actor string) {
	var update struct{ State, Title, Body, Base *string }
	if json.NewDecoder(r.Body).Decode(&update) != nil {
		hubMessage(w, 422, "Validation Failed")
		return
	}
	previous := p
	changes := map[string]any{}
	if update.Title != nil && *update.Title != p.Title {
		changes["title"] = map[string]string{"from": p.Title}
		p.Title = *update.Title
	}
	if update.Body != nil && *update.Body != p.Body {
		changes["body"] = map[string]string{"from": p.Body}
		p.Body = *update.Body
	}
	if update.Base != nil && *update.Base != p.Base {
		base, err := g.head(*update.Base)
		if err != nil || base == "" || p.Merged {
			hubMessage(w, 422, "Invalid base branch")
			return
		}
		changes["base"] = map[string]any{"ref": map[string]string{"from": p.Base}, "sha": map[string]string{"from": p.baseSHA}}
		p.Base, p.baseSHA = *update.Base, base
	}
	action := ""
	now := time.Now().UTC()
	if update.State != nil && *update.State != p.State {
		switch {
		case *update.State == "closed":
			action, p.State, p.closedAt = "closed", "closed", now
		case *update.State == "open" && !p.Merged:
			action, p.State, p.closedAt = "reopened", "open", time.Time{}
			p = g.currentPull(p)
		default:
			hubMessage(w, 422, "Invalid pull request state")
			return
		}
	}
	if action != "" || len(changes) != 0 {
		p.updatedAt = now
		g.pulls[p.Number-1] = p
	}
	if action != "" {
		h.pullHook(g, p, action, actor, "")
		h.issueEvent(g, p, action, actor)
	}
	if len(changes) != 0 {
		h.emitPull(g, p, "edited", actor, map[string]any{"changes": changes})
	}
	if p.State == "open" && (p.Base != previous.Base || (action == "reopened" && p.headSHA != previous.headSHA)) {
		h.recordCI(g, p)
	}
	hubJSON(w, 200, g.restPull(p))
}

func (h *Hub) mergePull(w http.ResponseWriter, r *http.Request, g *hubRepository, p PullRequest, actor string) {
	var merge struct {
		SHA    string
		Method string `json:"merge_method"`
		Title  string `json:"commit_title"`
		Body   string `json:"commit_message"`
	}
	if json.NewDecoder(r.Body).Decode(&merge) != nil {
		hubMessage(w, 422, "Invalid merge request")
		return
	}
	before := g.heads()
	if merge.SHA != before[p.Head] || merge.SHA == "" {
		hubMessage(w, 409, "Head branch was modified")
		return
	}
	if p.State != "open" || p.draft || !g.requiredPassed(p) {
		hubMessage(w, 405, "Pull Request is not mergeable")
		return
	}
	method := merge.Method
	if method == "" {
		method = "merge"
	}
	if method != "merge" && method != "squash" && method != "rebase" {
		hubMessage(w, 422, "Invalid merge method")
		return
	}
	if merge.Title == "" {
		merge.Title = fmt.Sprintf("%s (#%d)", p.Title, p.Number)
	}
	message := strings.TrimSpace(merge.Title+"\n\n"+merge.Body) + "\n"
	sha, err := g.mergeCommit(p, method, message)
	if err != nil {
		hubMessage(w, 405, "Pull Request is not mergeable")
		return
	}
	if _, err := g.git("update-ref", "refs/heads/"+p.Base, sha, p.baseSHA); err != nil {
		hubMessage(w, 409, "Base branch was modified")
		return
	}
	at := time.Now().UTC()
	p.State, p.Merged, p.MergeCommitSHA, p.MergedBy = "closed", true, sha, actor
	p.MergedAt, p.closedAt, p.updatedAt = at, at, at
	g.pulls[p.Number-1] = p
	h.refChanges(g, before, actor, p.Base)
	h.issueEvent(g, p, "merged", actor)
	h.issueEvent(g, p, "closed", actor)
	h.pullHook(g, p, "closed", actor, "")
	hubJSON(w, 200, map[string]any{"sha": sha, "merged": true, "message": "Pull Request successfully merged"})
}

func (g *hubRepository) mergeCommit(p PullRequest, method, message string) (string, error) {
	if method == "rebase" {
		commits, err := g.PullCommits(p.baseSHA, p.headSHA)
		if err != nil {
			return "", err
		}
		current := p.baseSHA
		for _, commit := range commits {
			sha := commit["sha"].(string)
			out, err := g.git("show", "-s", "--format=%P%n%an%n%ae%n%aI%n%B", sha)
			if err != nil {
				return "", err
			}
			fields := strings.SplitN(out, "\n", 5)
			if len(fields) != 5 || !commitPattern.MatchString(fields[0]) {
				return "", fmt.Errorf("cannot rebase merge or root commit %s", sha)
			}
			tree, err := g.git("merge-tree", "--write-tree", "--merge-base="+fields[0], current, sha)
			if err != nil {
				return "", err
			}
			env := append(slices.Clone(g.env), "GIT_AUTHOR_NAME="+fields[1], "GIT_AUTHOR_EMAIL="+fields[2], "GIT_AUTHOR_DATE="+fields[3])
			current, err = g.gitWith(env, fields[4]+"\n", "commit-tree", firstLine(tree), "-p", current, "-F", "-")
			if err != nil {
				return "", err
			}
		}
		return current, nil
	}
	tree, err := g.git("merge-tree", "--write-tree", p.baseSHA, p.headSHA)
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", firstLine(tree), "-p", p.baseSHA, "-F", "-"}
	if method == "merge" {
		args = append(args, "-p", p.headSHA)
	}
	return g.gitWith(g.env, message, args...)
}

func hubSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (h *Hub) reviewPull(w http.ResponseWriter, r *http.Request, g *hubRepository, p PullRequest, actor string) {
	var add struct {
		Event, Body string
		Commit      string `json:"commit_id"`
	}
	if json.NewDecoder(r.Body).Decode(&add) != nil {
		hubMessage(w, 422, "Invalid review")
		return
	}
	state := map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}[strings.ToUpper(add.Event)]
	if state == "" {
		hubMessage(w, 422, "Invalid review event")
		return
	}
	if add.Commit == "" {
		add.Commit = p.headSHA
	}
	id := h.id()
	review := map[string]any{"id": id, "node_id": fmt.Sprintf("PRR_hub_%d", id), "state": state, "body": add.Body,
		"user": hubUser(actor), "commit_id": add.Commit, "submitted_at": time.Now().UTC(),
		"html_url": fmt.Sprintf("%s/pull/%d#pullrequestreview-%d", g.webURL(), p.Number, id)}
	g.reviews[p.Number] = append(g.reviews[p.Number], review)
	hook := map[string]any{}
	for k, v := range review {
		hook[k] = v
	}
	hook["state"] = strings.ToLower(state)
	h.emit(g, "pull_request_review", "submitted", actor, map[string]any{"pull_request": g.pullResource(p), "review": hook})
	hubJSON(w, 200, review)
}

func (h *Hub) issueEvent(g *hubRepository, p PullRequest, event, actor string) {
	g.events[p.Number] = append(g.events[p.Number], map[string]any{"id": h.id(), "event": event, "actor": hubUser(actor),
		"created_at": p.updatedAt, "commit_id": p.MergeCommitSHA})
}

func (h *Hub) serveIssue(w http.ResponseWriter, r *http.Request, g *hubRepository, tail, actor string) bool {
	number, action, _ := strings.Cut(tail, "/")
	if !(r.Method == http.MethodGet && (action == "events" || action == "comments")) && !(r.Method == http.MethodPost && action == "comments") {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := g.pullAt(number)
	if !ok {
		hubMessage(w, 404, "Not Found")
		return true
	}
	if action == "events" {
		hubJSON(w, 200, hubPage(w, r, hubSlice(g.events[p.Number])))
	} else if r.Method == http.MethodGet {
		hubJSON(w, 200, hubPage(w, r, hubSlice(g.comments[p.Number])))
	} else {
		var comment struct{ Body string }
		if json.NewDecoder(r.Body).Decode(&comment) != nil || comment.Body == "" {
			hubMessage(w, 422, "Invalid comment")
			return true
		}
		hubJSON(w, 201, h.addComment(g, p, comment.Body, actor))
	}
	return true
}

func (h *Hub) addComment(g *hubRepository, p PullRequest, body, actor string) map[string]any {
	id, at := h.id(), time.Now().UTC()
	row := map[string]any{"id": id, "node_id": "IC_hub_" + strconv.FormatInt(id, 10), "body": body, "user": hubUser(actor),
		"created_at": at, "updated_at": at, "html_url": fmt.Sprintf("%s/pull/%d#issuecomment-%d", g.webURL(), p.Number, id)}
	g.comments[p.Number] = append(g.comments[p.Number], row)
	return row
}
