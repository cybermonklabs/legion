package githubtest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Pulls serves a GitRepo's pull requests and their checks as GitHub's REST API serves them, for a
// live proof whose agent opens a pull request, waits on its checks and merges it: the repository's
// own check script, run on each pull request's head as CI runs it, is the one check, and a merge
// whose head's check did not pass is refused as a protected branch refuses it.
//
//   - POST /repos/{owner}/{name}/pulls {title, head, base, body}: 201 with the pull request, its
//     check started on head's commit; 422 for a head or base the repository lacks, one equal to
//     the other, and a head with an open pull request already.
//   - GET /repos/{owner}/{name}/pulls[?state=open|closed|all]: the pull requests, newest first.
//   - GET /repos/{owner}/{name}/pulls/{number}: one, with its head's commit as the branch holds
//     it now, its check started on that commit where the branch moved.
//   - GET /repos/{owner}/{name}/commits/{ref}/check-runs: the check of the commit ref names, a
//     branch or a full commit id: `queued`, `in_progress`, or `completed` with `success` or
//     `failure` and the script's output as its summary.
//   - GET /repos/{owner}/{name}/commits/{ref}/status: the same as a combined status.
//   - PUT /repos/{owner}/{name}/pulls/{number}/merge {commit_title?, merge_method?}: 200
//     {merged, sha} with a merge commit on base, as /merges makes one; 405 "Required status check
//     ... is expected" while the head's check runs and "... is failing" where it failed; 405 for a
//     closed or merged pull request; 409 for a conflict.
//
// Every other request goes to the GitRepo's own Handler. Every request either answers is recorded
// in Calls, the method, the path and the status, which a proof keeps as its evidence.
type Pulls struct {
	repo *GitRepo
	// script is the check script's path in the repository; context the check's name.
	script, context string
	// bound is how long one run of the script may take.
	bound time.Duration

	mu     sync.Mutex
	pulls  []*pull
	checks map[string]*check
	calls  []Call
}

// Call is one request the stand-in answered.
type Call struct {
	At     time.Time `json:"at"`
	Method string    `json:"method"`
	Path   string    `json:"path"`
	Status int       `json:"status"`
	Note   string    `json:"note,omitempty"`
}

type pull struct {
	Number   int    `json:"number"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Head     string `json:"head"`
	Base     string `json:"base"`
	State    string `json:"state"`
	Merged   bool   `json:"merged"`
	MergeSHA string `json:"merge_commit_sha,omitempty"`
	Created  time.Time
}

type check struct {
	sha        string
	status     string
	conclusion string
	output     string
	started    time.Time
	completed  time.Time
}

// NewPulls serves repo's pull requests, with the check that runs script (a path in the repository,
// run with `sh` in a checkout of the commit) under the name context, each run bounded by bound.
func NewPulls(repo *GitRepo, script, context string, bound time.Duration) *Pulls {
	return &Pulls{repo: repo, script: script, context: context, bound: bound, checks: map[string]*check{}}
}

// Calls is every request the stand-in has answered, oldest first.
func (p *Pulls) Calls() []Call {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Call(nil), p.calls...)
}

// Snapshot is each pull request with its head's commit and its check, as a proof records them.
func (p *Pulls) Snapshot() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []map[string]any
	for _, pr := range p.pulls {
		head, _ := p.repo.headLocked(pr.Head)
		entry := map[string]any{"number": pr.Number, "title": pr.Title, "head": pr.Head, "head_sha": head, "base": pr.Base,
			"state": pr.State, "merged": pr.Merged, "merge_commit_sha": pr.MergeSHA, "body": pr.Body}
		if c, ok := p.checks[head]; ok {
			entry["check"] = c.view()
		}
		out = append(out, entry)
	}
	return out
}

// CheckOf is the check of commit sha: its status, its conclusion and its output, and false where
// no check ran on it.
func (p *Pulls) CheckOf(sha string) (status, conclusion, output string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.checks[sha]
	if !ok {
		return "", "", "", false
	}
	return c.status, c.conclusion, c.output, true
}

// CheckRef starts the check of the commit ref names, a branch or a full commit id, where none ran
// on it yet, and answers that commit with its check as it stands; sha is "" where the repository
// has no such commit.
func (p *Pulls) CheckRef(ref string) (sha, status, conclusion, output string) {
	sha, err := p.repo.commitOfLocked(ref)
	if err != nil || sha == "" {
		return "", "", "", ""
	}
	p.startCheck(sha)
	status, conclusion, output, _ = p.CheckOf(sha)
	return sha, status, conclusion, output
}

func (c *check) view() map[string]any {
	return map[string]any{"head_sha": c.sha, "status": c.status, "conclusion": c.conclusion, "output": c.output,
		"started_at": c.started.UTC().Format(time.RFC3339), "completed_at": zeroOr(c.completed)}
}

func zeroOr(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at.UTC().Format(time.RFC3339)
}

// Handler answers r where it is one of the calls Pulls or the GitRepo serves, and reports whether
// it did.
func (p *Pulls) Handler(w http.ResponseWriter, r *http.Request) bool {
	prefix := "/repos/" + p.repo.owner + "/" + p.repo.name
	path := r.URL.Path
	recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	served := true
	switch rest, ok := strings.CutPrefix(path, prefix); {
	case !ok:
		served = false
	case r.Method == http.MethodPost && rest == "/pulls":
		p.create(recorder, r)
	case r.Method == http.MethodGet && rest == "/pulls":
		p.list(recorder, r.URL.Query().Get("state"))
	case strings.HasPrefix(rest, "/pulls/"):
		number, tail, _ := strings.Cut(strings.TrimPrefix(rest, "/pulls/"), "/")
		n, err := strconv.Atoi(number)
		switch {
		case err != nil:
			p.repo.refuse(recorder, http.StatusNotFound, "Not Found")
		case r.Method == http.MethodGet && tail == "":
			p.read(recorder, n)
		case r.Method == http.MethodPut && tail == "merge":
			p.merge(recorder, r, n)
		default:
			p.repo.refuse(recorder, http.StatusNotFound, "Not Found")
		}
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/check-runs"):
		p.checkRuns(recorder, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/check-runs"), false)
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/status"):
		p.checkRuns(recorder, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/status"), true)
	default:
		served = p.repo.Handler(recorder, r)
	}
	if served {
		p.mu.Lock()
		p.calls = append(p.calls, Call{At: time.Now(), Method: r.Method, Path: r.URL.RequestURI(), Status: recorder.status})
		p.mu.Unlock()
	}
	return served
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}

// view is pr as GitHub answers a pull request, its head's commit as the branch holds it now.
func (p *Pulls) view(pr *pull) map[string]any {
	head, _ := p.repo.headLocked(pr.Head)
	base, _ := p.repo.headLocked(pr.Base)
	url := "https://github.com/" + p.repo.owner + "/" + p.repo.name + "/pull/" + strconv.Itoa(pr.Number)
	return map[string]any{
		"number": pr.Number, "title": pr.Title, "body": pr.Body, "state": pr.State, "merged": pr.Merged,
		"merge_commit_sha": pr.MergeSHA, "html_url": url, "created_at": pr.Created.UTC().Format(time.RFC3339),
		"head": map[string]any{"ref": pr.Head, "sha": head}, "base": map[string]any{"ref": pr.Base, "sha": base},
		"mergeable": pr.State == "open",
	}
}

func (p *Pulls) create(w http.ResponseWriter, r *http.Request) {
	var create struct {
		Title string `json:"title"`
		Head  string `json:"head"`
		Base  string `json:"base"`
		Body  string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&create); err != nil || create.Title == "" {
		p.repo.refuse(w, http.StatusUnprocessableEntity, "Validation Failed: title, head and base are required")
		return
	}
	// GitHub takes head as `owner:branch` too.
	headName := create.Head
	if owner, branch, ok := strings.Cut(headName, ":"); ok && owner == p.repo.owner {
		headName = branch
	}
	baseName := create.Base
	if baseName == "" {
		baseName = p.repo.defaultBranch
	}
	if !branchPattern.MatchString(headName) || lockOrHead(headName) || !branchPattern.MatchString(baseName) || lockOrHead(baseName) || headName == baseName {
		p.repo.refuse(w, http.StatusUnprocessableEntity, "Validation Failed: head and base must be two branches of the repository")
		return
	}
	p.repo.mu.Lock()
	head, herr := p.repo.head(headName)
	base, berr := p.repo.head(baseName)
	p.repo.mu.Unlock()
	if herr != nil || berr != nil || head == "" || base == "" {
		p.repo.refuse(w, http.StatusUnprocessableEntity, "Validation Failed: no such head or base branch")
		return
	}
	p.mu.Lock()
	for _, pr := range p.pulls {
		if pr.State == "open" && pr.Head == headName {
			p.mu.Unlock()
			p.repo.refuse(w, http.StatusUnprocessableEntity, "Validation Failed: A pull request already exists for "+p.repo.owner+":"+headName)
			return
		}
	}
	pr := &pull{Number: len(p.pulls) + 1, Title: create.Title, Body: create.Body, Head: headName, Base: baseName, State: "open", Created: time.Now()}
	p.pulls = append(p.pulls, pr)
	p.mu.Unlock()
	p.startCheck(head)
	p.repo.answer(w, http.StatusCreated, p.view(pr))
}

func (p *Pulls) list(w http.ResponseWriter, state string) {
	if state == "" {
		state = "open"
	}
	p.mu.Lock()
	var out []map[string]any
	for i := len(p.pulls) - 1; i >= 0; i-- {
		pr := p.pulls[i]
		if state == "all" || (state == "open") == (pr.State == "open") {
			out = append(out, p.view(pr))
		}
	}
	p.mu.Unlock()
	if out == nil {
		out = []map[string]any{}
	}
	p.repo.answer(w, http.StatusOK, out)
}

func (p *Pulls) pull(n int) *pull {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n < 1 || n > len(p.pulls) {
		return nil
	}
	return p.pulls[n-1]
}

func (p *Pulls) read(w http.ResponseWriter, n int) {
	pr := p.pull(n)
	if pr == nil {
		p.repo.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	if pr.State == "open" {
		if head, err := p.repo.headLocked(pr.Head); err == nil && head != "" {
			p.startCheck(head)
		}
	}
	p.mu.Lock()
	view := p.view(pr)
	p.mu.Unlock()
	p.repo.answer(w, http.StatusOK, view)
}

// startCheck runs the check on sha, once per commit, in the background.
func (p *Pulls) startCheck(sha string) {
	p.mu.Lock()
	if _, ran := p.checks[sha]; ran {
		p.mu.Unlock()
		return
	}
	c := &check{sha: sha, status: "in_progress", started: time.Now()}
	p.checks[sha] = c
	p.mu.Unlock()
	go func() {
		conclusion, output := p.runCheck(sha)
		p.mu.Lock()
		c.status, c.conclusion, c.output, c.completed = "completed", conclusion, output, time.Now()
		p.mu.Unlock()
	}()
}

// runCheck checks sha out into a directory of its own (git archive) and runs the check script
// there with sh, bounded by p.bound: success where it exits 0, failure otherwise.
func (p *Pulls) runCheck(sha string) (conclusion, output string) {
	dir, err := os.MkdirTemp("", "githubtest-check-")
	if err != nil {
		return "failure", "the check could not make its directory: " + err.Error()
	}
	defer os.RemoveAll(dir)
	archive := filepath.Join(dir, "tree.tar")
	if _, err := p.repo.gitWith(p.repo.env, "", "archive", "--format=tar", "-o", archive, "--end-of-options", sha); err != nil {
		return "failure", "the check could not check out " + sha + ": " + err.Error()
	}
	tree := filepath.Join(dir, "tree")
	if err := os.MkdirAll(tree, 0o700); err != nil {
		return "failure", err.Error()
	}
	if out, err := exec.Command("tar", "-xf", archive, "-C", tree).CombinedOutput(); err != nil {
		return "failure", "the check could not unpack " + sha + ": " + err.Error() + ": " + string(out)
	}
	if _, err := os.Stat(filepath.Join(tree, p.script)); err != nil {
		return "failure", "the commit holds no check script " + p.script
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.bound)
	defer cancel()
	command := exec.CommandContext(ctx, "sh", p.script)
	command.Dir = tree
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "LANG=C.UTF-8"}
	out, err := command.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if len(text) > 4000 {
		text = text[len(text)-4000:]
	}
	if ctx.Err() != nil {
		return "failure", fmt.Sprintf("the check ran past its bound of %s: %s", p.bound, text)
	}
	if err != nil {
		return "failure", text
	}
	return "success", text
}

// checkRuns answers the check of the commit ref names, as check runs or as a combined status. A
// commit no check ran on yet has its check started now, as CI runs on each commit a push makes.
func (p *Pulls) checkRuns(w http.ResponseWriter, ref string, combined bool) {
	sha, err := p.repo.commitOfLocked(ref)
	if err != nil || sha == "" {
		p.repo.refuse(w, http.StatusNotFound, "No commit found for SHA: "+ref)
		return
	}
	p.startCheck(sha)
	p.mu.Lock()
	c, ok := p.checks[sha]
	var view map[string]any
	if ok {
		view = c.view()
	}
	p.mu.Unlock()
	if combined {
		state := "pending"
		switch {
		case !ok:
			p.repo.answer(w, http.StatusOK, map[string]any{"sha": sha, "state": "pending", "total_count": 0, "statuses": []any{}})
			return
		case c.conclusion == "success":
			state = "success"
		case c.conclusion == "failure":
			state = "failure"
		}
		p.repo.answer(w, http.StatusOK, map[string]any{"sha": sha, "state": state, "total_count": 1,
			"statuses": []any{map[string]any{"context": p.context, "state": state, "description": firstLine(c.output)}}})
		return
	}
	runs := []any{}
	if ok {
		runs = append(runs, map[string]any{"name": p.context, "head_sha": sha, "status": view["status"],
			"conclusion": view["conclusion"], "started_at": view["started_at"], "completed_at": view["completed_at"],
			"output": map[string]any{"title": p.context, "summary": view["output"]}})
	}
	p.repo.answer(w, http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
}

// merge merges pull request n into its base where its head's check passed.
func (p *Pulls) merge(w http.ResponseWriter, r *http.Request, n int) {
	pr := p.pull(n)
	if pr == nil {
		p.repo.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	var body struct {
		CommitTitle string `json:"commit_title"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	p.mu.Lock()
	state, merged := pr.State, pr.Merged
	p.mu.Unlock()
	if merged || state != "open" {
		p.repo.refuse(w, http.StatusMethodNotAllowed, "Pull Request is not mergeable")
		return
	}
	head, err := p.repo.headLocked(pr.Head)
	if err != nil || head == "" {
		p.repo.refuse(w, http.StatusUnprocessableEntity, "Head branch was deleted")
		return
	}
	p.startCheck(head)
	status, conclusion, _, _ := p.CheckOf(head)
	switch {
	case status != "completed":
		p.repo.refuse(w, http.StatusMethodNotAllowed, "Required status check \""+p.context+"\" is expected.")
		return
	case conclusion != "success":
		p.repo.refuse(w, http.StatusMethodNotAllowed, "Required status check \""+p.context+"\" is failing.")
		return
	}
	message := body.CommitTitle
	if message == "" {
		message = fmt.Sprintf("Merge pull request #%d from %s", pr.Number, pr.Head)
	}
	commit, code, refusal := p.repo.mergeBranches(pr.Base, pr.Head, message)
	if refusal != "" {
		p.repo.refuse(w, code, refusal)
		return
	}
	p.mu.Lock()
	pr.State, pr.Merged, pr.MergeSHA = "closed", true, commit
	p.mu.Unlock()
	p.repo.answer(w, http.StatusOK, map[string]any{"sha": commit, "merged": true, "message": "Pull Request successfully merged"})
}

// headLocked is head under the repository's lock.
func (g *GitRepo) headLocked(branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.head(branch)
}

// commitOfLocked is commitOf under the repository's lock, for a name the fake takes.
func (g *GitRepo) commitOfLocked(name string) (string, error) {
	if !branchPattern.MatchString(name) || lockOrHead(name) {
		return "", nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.commitOf(name)
}

// mergeBranches merges headName into baseName with a merge commit of message, as /merges does,
// and answers the commit; or the status and message of a refusal; a head base holds already is no
// refusal and answers base's head.
func (g *GitRepo) mergeBranches(baseName, headName, message string) (commit string, status int, refusal string) {
	if !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	base, err := g.head(baseName)
	if err != nil || base == "" {
		return "", http.StatusNotFound, "Base does not exist"
	}
	head, err := g.head(headName)
	if err != nil || head == "" {
		return "", http.StatusNotFound, "Head does not exist"
	}
	if holds, err := g.exitsZero("merge-base", "--is-ancestor", "--end-of-options", head, base); err == nil && holds {
		return base, 0, ""
	}
	tree, err := g.git("merge-tree", "--write-tree", "--end-of-options", base, head)
	if err != nil {
		return "", http.StatusConflict, "Merge conflict"
	}
	commit, err = g.gitWith(g.env, message, "commit-tree", "-p", base, "-p", head, "-F", "-", "--end-of-options", firstLine(tree))
	if err != nil {
		return "", http.StatusInternalServerError, "the merge commit could not be made: " + err.Error()
	}
	if _, err := g.git("update-ref", "--end-of-options", "refs/heads/"+baseName, commit, base); err != nil {
		return "", http.StatusConflict, "Base moved during the merge"
	}
	return commit, 0, ""
}
