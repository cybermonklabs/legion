package githubtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

type GitRepo struct {
	t             *testing.T
	owner, name   string
	defaultBranch string
	dir           string
	env           []string
	mu            sync.Mutex
	pulls         []PullRequest
	id            int64
}

func GitRepository(t *testing.T, owner, name, defaultBranch string) *GitRepo {
	t.Helper()
	root := t.TempDir()
	g := &GitRepo{
		t:             t,
		owner:         owner,
		name:          name,
		defaultBranch: defaultBranch,
		dir:           filepath.Join(root, name+".git"),
		env:           fixtureenv.Isolated(filepath.Join(root, "home")),
	}
	fixturegit.Runner{TB: t, Env: g.env}.Run(root, fixturegit.InitBare(g.dir, defaultBranch)...)
	g.Commit(t, defaultBranch, map[string]string{"README.md": "# " + name + "\n"}, "Initial commit")
	return g
}

func (g *GitRepo) Dir() string {
	return g.dir
}

// Identify makes the stand-in answer with GitHub's numeric ids as GitHub does: the repository's
// id on its read and on each pull's base and head, and each pull's own id, id*10000+number.
// A repository never identified answers without ids, as an old stand-in did.
func (g *GitRepo) Identify(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.id = id
}

func (g *GitRepo) repository() map[string]any {
	repo := map[string]any{"full_name": g.owner + "/" + g.name}
	if g.id > 0 {
		repo["id"] = g.id
	}
	return repo
}

// PullCommits returns the commits introduced by the pull's observed head.
func (g *GitRepo) PullCommits(base, head string) ([]map[string]any, error) {
	if !commitPattern.MatchString(base) || !commitPattern.MatchString(head) {
		return nil, fmt.Errorf("pull commit range requires two full revisions, got %q and %q", base, head)
	}
	log, err := g.git("log", "--reverse", "-z", "--format=%H%x00%B", "--end-of-options", base+".."+head)
	if err != nil {
		return nil, err
	}
	commits := []map[string]any{}
	if log == "" {
		return commits, nil
	}
	fields := strings.Split(strings.TrimSuffix(log, "\x00"), "\x00")
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("pull commit range %s..%s returned incomplete commit fields", base, head)
	}
	for i := 0; i < len(fields); i += 2 {
		commits = append(commits, map[string]any{
			"sha": fields[i], "commit": map[string]string{"message": strings.TrimSpace(fields[i+1])},
		})
	}
	return commits, nil
}

func (g *GitRepo) Commit(t *testing.T, branch string, files map[string]string, message string) string {
	t.Helper()
	commit, err := g.TryCommit(branch, files, message)
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func (g *GitRepo) TryCommit(branch string, files map[string]string, message string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	old, err := g.head(branch)
	parent := old
	if err == nil && parent == "" {
		parent, err = g.head(g.defaultBranch)
	}
	if err != nil {
		return "", fmt.Errorf("read the head of %s: %w", branch, err)
	}
	indexDir, err := os.MkdirTemp(filepath.Dir(g.dir), "index-")
	if err != nil {
		return "", fmt.Errorf("make the index of a commit on %s: %w", branch, err)
	}
	defer os.RemoveAll(indexDir)
	index := append(g.env[:len(g.env):len(g.env)], "GIT_INDEX_FILE="+filepath.Join(indexDir, "index"))
	read := []string{"read-tree", "--empty"}
	if parent != "" {
		read = []string{"read-tree", parent}
	}
	if _, err := g.gitWith(index, "", read...); err != nil {
		return "", fmt.Errorf("read the parent's tree of a commit on %s: %w", branch, err)
	}
	for path, content := range files {
		blob, err := g.gitWith(index, content, "hash-object", "-w", "--stdin")
		if err == nil {
			_, err = g.gitWith(index, "", "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
		}
		if err != nil {
			return "", fmt.Errorf("write %s for a commit on %s: %w", path, branch, err)
		}
	}
	tree, err := g.gitWith(index, "", "write-tree")
	if err != nil {
		return "", fmt.Errorf("write the tree of a commit on %s: %w", branch, err)
	}
	args := []string{"commit-tree", tree, "-m", message}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	commit, err := g.git(args...)
	if err != nil {
		return "", fmt.Errorf("make a commit on %s: %w", branch, err)
	}
	if _, err := g.git("update-ref", "refs/heads/"+branch, commit, orZero(old)); err != nil {
		return "", fmt.Errorf("move %s to its new commit: %w", branch, err)
	}
	return commit, nil
}

func (g *GitRepo) Head(t *testing.T, branch string) string {
	t.Helper()
	head, err := g.TryHead(branch)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func (g *GitRepo) TryHead(branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	head, err := g.head(branch)
	if err != nil {
		return "", fmt.Errorf("read the head of %s: %w", branch, err)
	}
	return head, nil
}

type PullRequest struct {
	Number                  int
	Title, Body, Base, Head string
	State                   string
	OpenedWith              string
	headSHA, baseSHA        string
	updatedAt               time.Time
	closedAt                time.Time
	mergeSHA                string
}

func (p *PullRequest) markUpdated() {
	at := time.Now().UTC().Truncate(time.Microsecond)
	if !at.After(p.updatedAt) {
		at = p.updatedAt.Add(time.Microsecond)
	}
	p.updatedAt = at
}

func (g *GitRepo) PullRequests() []PullRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.pulls)
}

func (g *GitRepo) Handler(w http.ResponseWriter, r *http.Request) bool {
	prefix := "/repos/" + g.owner + "/" + g.name
	path := r.URL.Path
	number, onPull := strings.CutPrefix(path, prefix+"/pulls/")
	onPull = onPull && !strings.Contains(number, "/")
	switch {
	case r.Method == http.MethodGet && path == prefix:
		g.mu.Lock()
		repo := g.repository()
		g.mu.Unlock()
		repo["default_branch"] = g.defaultBranch
		g.answer(w, http.StatusOK, repo)
	case r.Method == http.MethodGet && strings.HasPrefix(path, prefix+"/git/ref/heads/"):
		g.readRef(w, strings.TrimPrefix(path, prefix+"/git/ref/heads/"))
	case r.Method == http.MethodPost && path == prefix+"/git/refs":
		g.createRef(w, r)
	case r.Method == http.MethodPost && path == prefix+"/merges":
		g.merge(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, prefix+"/compare/"):
		g.compare(w, strings.TrimPrefix(path, prefix+"/compare/"))
	case r.Method == http.MethodPost && path == prefix+"/pulls":
		g.openPull(w, r)
	case r.Method == http.MethodGet && path == prefix+"/pulls":
		g.listPulls(w, r)
	case r.Method == http.MethodGet && onPull:
		g.readPull(w, number)
	case r.Method == http.MethodPatch && onPull:
		g.updatePull(w, r, number)
	case r.Method == http.MethodPut && strings.HasPrefix(path, prefix+"/pulls/") && strings.HasSuffix(number, "/merge"):
		g.squashPull(w, r, strings.TrimSuffix(number, "/merge"))
	case r.Method == http.MethodGet && strings.HasPrefix(path, prefix+"/git/trees/"):
		g.readTree(w, strings.TrimPrefix(path, prefix+"/git/trees/"), r.URL.Query().Get("recursive") != "")
	case r.Method == http.MethodGet && strings.HasPrefix(path, prefix+"/git/blobs/"):
		g.readBlob(w, strings.TrimPrefix(path, prefix+"/git/blobs/"))
	case r.Method == http.MethodGet && strings.HasPrefix(path, prefix+"/git/commits/"):
		return g.readCommit(w, strings.TrimPrefix(path, prefix+"/git/commits/"))
	default:
		return false
	}
	return true
}

func (g *GitRepo) readTree(w http.ResponseWriter, sha string, recursive bool) {
	if !commitPattern.MatchString(sha) {
		g.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	args := []string{"ls-tree"}
	if recursive {
		args = append(args, "-r", "-t")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	out, err := g.git(append(args, "--end-of-options", sha+"^{tree}")...)
	if err != nil {
		g.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	entries := []map[string]string{}
	for line := range strings.Lines(out) {
		meta, file, cut := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		fields := strings.Fields(meta)
		if !cut || len(fields) != 3 {
			continue
		}
		entries = append(entries, map[string]string{"path": file, "mode": fields[0], "type": fields[1], "sha": fields[2]})
	}
	g.answer(w, http.StatusOK, map[string]any{"sha": sha, "tree": entries, "truncated": false})
}

// readCommit answers GitHub's git data for a commit the repository holds, and leaves any other
// commit to the caller's own handler.
func (g *GitRepo) readCommit(w http.ResponseWriter, sha string) bool {
	if !commitPattern.MatchString(sha) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	out, err := g.git("show", "-s", "--format=%H%n%T%n%P%n%cI%n%B", "--end-of-options", sha+"^{commit}")
	if err != nil {
		return false
	}
	fields := strings.SplitN(out, "\n", 5)
	if len(fields) < 4 || fields[0] != sha {
		return false
	}
	parents := []map[string]string{}
	for _, parent := range strings.Fields(fields[2]) {
		parents = append(parents, map[string]string{"sha": parent})
	}
	message := ""
	if len(fields) == 5 {
		message = strings.TrimRight(fields[4], "\n")
	}
	g.answer(w, http.StatusOK, map[string]any{"sha": sha, "tree": map[string]string{"sha": fields[1]}, "parents": parents,
		"committer": map[string]string{"date": fields[3]}, "message": message})
	return true
}

func (g *GitRepo) readBlob(w http.ResponseWriter, sha string) {
	if !commitPattern.MatchString(sha) {
		g.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	command := exec.Command("git", "cat-file", "blob", sha)
	command.Dir, command.Env = g.dir, g.env
	out, err := command.Output()
	if err != nil {
		g.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	w.Header().Set("Content-Type", "application/vnd.github.raw")
	_, _ = w.Write(out)
}

func (g *GitRepo) readRef(w http.ResponseWriter, branch string) {
	if !branchPattern.MatchString(branch) || lockOrHead(branch) {
		g.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	head, err := g.head(branch)
	switch {
	case err != nil:
		g.failed(w, "read refs/heads/"+branch, err)
	case head == "":
		g.refuse(w, http.StatusNotFound, "Not Found")
	default:
		g.answer(w, http.StatusOK, refAnswer("refs/heads/"+branch, head))
	}
}

func (g *GitRepo) createRef(w http.ResponseWriter, r *http.Request) {
	var create struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	}
	err := json.NewDecoder(r.Body).Decode(&create)
	branch, heads := strings.CutPrefix(create.Ref, "refs/heads/")
	sha := create.SHA
	if err != nil || !heads || !branchPattern.MatchString(branch) || lockOrHead(branch) || !commitPattern.MatchString(sha) {
		g.refuse(w, http.StatusUnprocessableEntity, "Invalid request.")
		return
	}
	ref := "refs/heads/" + branch
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, err := g.git("rev-parse", "--verify", "--quiet", "--end-of-options", ref); err == nil {
		g.refuse(w, http.StatusUnprocessableEntity, "Reference already exists")
		return
	}
	if _, err := g.git("cat-file", "-e", "--end-of-options", sha+"^{commit}"); err != nil {
		g.refuse(w, http.StatusUnprocessableEntity, "Object does not exist")
		return
	}
	if _, err := g.git("update-ref", "--end-of-options", ref, sha, orZero("")); err != nil {
		g.failed(w, "create "+ref, err)
		return
	}
	g.answer(w, http.StatusCreated, refAnswer(ref, sha))
}

func (g *GitRepo) PreviewMerge(base, head, at string) (string, error) {
	tree, err := g.git("merge-tree", "--write-tree", "--end-of-options", base, head)
	if err != nil {
		return "", err
	}
	env := append(slices.Clone(g.env), "GIT_AUTHOR_DATE="+at, "GIT_COMMITTER_DATE="+at)
	return g.gitWith(env, "Test merge\n", "commit-tree", "-p", base, "-p", head, "-F", "-", "--end-of-options", firstLine(tree))
}

func (g *GitRepo) merge(w http.ResponseWriter, r *http.Request) {
	var merge struct {
		Base          string `json:"base"`
		Head          string `json:"head"`
		CommitMessage string `json:"commit_message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&merge); err != nil || merge.Base == "" || merge.Head == "" {
		g.refuse(w, http.StatusUnprocessableEntity, "Invalid request.")
		return
	}
	baseName, headName, message := merge.Base, merge.Head, merge.CommitMessage
	if !branchPattern.MatchString(baseName) || lockOrHead(baseName) {
		g.refuse(w, http.StatusNotFound, "Base does not exist")
		return
	}
	if !branchPattern.MatchString(headName) || lockOrHead(headName) {
		g.refuse(w, http.StatusNotFound, "Head does not exist")
		return
	}
	if message == "" {
		message = "Merge " + headName + " into " + baseName
	}
	if !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for attempt := 1; ; attempt++ {
		base, err := g.head(baseName)
		if err != nil {
			g.failed(w, "read the merge's base "+baseName, err)
			return
		}
		if base == "" {
			g.refuse(w, http.StatusNotFound, "Base does not exist")
			return
		}
		head, err := g.commitOf(headName)
		if err != nil {
			g.failed(w, "read the merge's head "+headName, err)
			return
		}
		if head == "" {
			g.refuse(w, http.StatusNotFound, "Head does not exist")
			return
		}
		switch holds, err := g.exitsZero("merge-base", "--is-ancestor", "--end-of-options", head, base); {
		case err != nil:
			g.failed(w, "read whether "+baseName+" holds "+headName, err)
			return
		case holds:
			w.WriteHeader(http.StatusNoContent)
			return
		}
		tree, err := g.git("merge-tree", "--write-tree", "--end-of-options", base, head)
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			g.refuse(w, http.StatusConflict, "Merge conflict")
			return
		}
		if err != nil {
			g.failed(w, "merge "+headName+" into "+baseName, err)
			return
		}
		commit, err := g.gitWith(g.env, message, "commit-tree", "-p", base, "-p", head, "-F", "-", "--end-of-options", firstLine(tree))
		if err != nil {
			g.failed(w, "make the merge commit of "+headName+" into "+baseName, err)
			return
		}
		if _, err := g.git("update-ref", "--end-of-options", "refs/heads/"+baseName, commit, base); err != nil {
			if now, read := g.head(baseName); read == nil && now != base && attempt < 5 {
				continue
			}
			g.failed(w, "move "+baseName+" to its merge commit", err)
			return
		}
		g.answer(w, http.StatusCreated, map[string]any{
			"sha":     commit,
			"parents": []map[string]string{{"sha": base}, {"sha": head}},
		})
		return
	}
}

func (g *GitRepo) compare(w http.ResponseWriter, basehead string) {
	baseName, headName, ok := strings.Cut(basehead, "...")
	if !ok || !branchPattern.MatchString(baseName) || lockOrHead(baseName) || !branchPattern.MatchString(headName) || lockOrHead(headName) {
		g.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	base, err := g.commitOf(baseName)
	if err != nil {
		g.failed(w, "read the compare's base "+baseName, err)
		return
	}
	head, err := g.commitOf(headName)
	if err != nil {
		g.failed(w, "read the compare's head "+headName, err)
		return
	}
	if base == "" || head == "" {
		g.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	ahead, behind, mergeBase, err := g.distance(base, head)
	if err != nil {
		g.failed(w, "compare "+baseName+" with "+headName, err)
		return
	}
	files, err := g.changedFiles(mergeBase, head)
	if err != nil {
		g.failed(w, "list the files "+headName+" changes since "+baseName, err)
		return
	}
	status := "diverged"
	switch {
	case ahead == 0 && behind == 0:
		status = "identical"
	case behind == 0:
		status = "ahead"
	case ahead == 0:
		status = "behind"
	}
	g.answer(w, http.StatusOK, map[string]any{
		"status": status, "ahead_by": ahead, "behind_by": behind, "total_commits": ahead,
		"base_commit": map[string]string{"sha": base}, "merge_base_commit": map[string]string{"sha": mergeBase},
		"files": files,
	})
}

func (g *GitRepo) distance(base, head string) (ahead, behind int, mergeBase string, err error) {
	if mergeBase, err = g.git("merge-base", "--end-of-options", base, head); err != nil {
		return 0, 0, "", err
	}
	for _, count := range []struct {
		into  *int
		since string
	}{{&ahead, base + ".." + head}, {&behind, head + ".." + base}} {
		out, err := g.git("rev-list", "--count", "--end-of-options", count.since)
		if err == nil {
			*count.into, err = strconv.Atoi(out)
		}
		if err != nil {
			return 0, 0, "", err
		}
	}
	return ahead, behind, mergeBase, nil
}

func (g *GitRepo) changedFiles(from, head string) ([]map[string]string, error) {
	out, err := g.git("diff", "--name-status", "-M", "-z", "--end-of-options", from, head)
	if err != nil {
		return nil, err
	}
	statuses := map[byte]string{'A': "added", 'D': "removed", 'M': "modified", 'R': "renamed", 'C': "copied", 'T': "changed"}
	files := []map[string]string{}
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		kind := fields[i][0]
		file := map[string]string{"status": statuses[kind], "filename": fields[i+1]}
		if (kind == 'R' || kind == 'C') && i+2 < len(fields) {
			i++
			file["previous_filename"], file["filename"] = fields[i], fields[i+1]
		}
		files = append(files, file)
	}
	return files, nil
}

const pullDocumentation = "https://docs.github.com/rest/pulls/pulls#create-a-pull-request"

func (g *GitRepo) openPull(w http.ResponseWriter, r *http.Request) {
	var open struct {
		Title string `json:"title"`
		Head  string `json:"head"`
		Base  string `json:"base"`
		Body  string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&open); err != nil || open.Head == "" || open.Base == "" {
		g.invalidPull(w, "head")
		return
	}
	branch := open.Head
	if owner, named, forked := strings.Cut(open.Head, ":"); forked {
		if owner != g.owner {
			g.invalidPull(w, "head")
			return
		}
		branch = named
	}
	if !branchPattern.MatchString(branch) || lockOrHead(branch) {
		g.invalidPull(w, "head")
		return
	}
	if !branchPattern.MatchString(open.Base) || lockOrHead(open.Base) {
		g.invalidPull(w, "base")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	base, err := g.head(open.Base)
	if err != nil {
		g.failed(w, "read the pull request's base "+open.Base, err)
		return
	}
	head, err := g.head(branch)
	if err != nil {
		g.failed(w, "read the pull request's head "+branch, err)
		return
	}
	switch {
	case head == "":
		g.invalidPull(w, "head")
		return
	case base == "":
		g.invalidPull(w, "base")
		return
	case slices.ContainsFunc(g.pulls, func(p PullRequest) bool { return p.State == "open" && p.Head == branch }):
		g.customPull(w, fmt.Sprintf("A pull request already exists for %s:%s.", g.owner, branch))
		return
	}
	ahead, _, _, err := g.distance(base, head)
	if err != nil {
		g.failed(w, "compare the pull request's base "+open.Base+" with "+branch, err)
		return
	}
	if ahead == 0 {
		g.customPull(w, fmt.Sprintf("No commits between %s and %s", open.Base, open.Head))
		return
	}
	pull := PullRequest{Number: len(g.pulls) + 1, Title: open.Title, Body: open.Body, Base: open.Base, Head: branch, State: "open",
		OpenedWith: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), headSHA: head, baseSHA: base}
	pull.markUpdated()
	g.pulls = append(g.pulls, pull)
	g.answer(w, http.StatusCreated, g.pullAnswer(pull, head, base, false))
}

func (g *GitRepo) listPulls(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	state := query.Get("state")
	if state == "" {
		state = "open"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	listed := []map[string]any{}
	for i, pull := range slices.Backward(g.pulls) {
		if head := query.Get("head"); head != "" && head != g.owner+":"+pull.Head {
			continue
		}
		if state != "all" && state != pull.State {
			continue
		}
		answer, ok := g.pullRead(w, &g.pulls[i], true)
		if !ok {
			return
		}
		listed = append(listed, answer)
	}
	g.answer(w, http.StatusOK, listed)
}

func (g *GitRepo) readPull(w http.ResponseWriter, number string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, ok := g.pullNumbered(number)
	if !ok {
		g.refuse(w, http.StatusNotFound, "Not Found")
		return
	}
	if answer, ok := g.pullRead(w, pull, false); ok {
		g.answer(w, http.StatusOK, answer)
	}
}

func (g *GitRepo) squashPull(w http.ResponseWriter, r *http.Request, number string) {
	var merge struct {
		Head    string `json:"sha"`
		Method  string `json:"merge_method"`
		Message string `json:"commit_message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&merge); err != nil || merge.Method != "squash" || merge.Head == "" {
		g.refuse(w, http.StatusUnprocessableEntity, "Expected a squash merge with a head SHA")
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, ok := g.pullNumbered(number)
	if !ok || pull.State != "open" {
		g.refuse(w, http.StatusNotFound, "Open pull request not found")
		return
	}
	head, err := g.head(pull.Head)
	if err != nil {
		g.failed(w, "read the head of pull request "+number, err)
		return
	}
	if head != merge.Head {
		g.refuse(w, http.StatusConflict, "Head changed")
		return
	}
	base, err := g.head(pull.Base)
	if err != nil {
		g.failed(w, "read the base of pull request "+number, err)
		return
	}
	tree, err := g.git("merge-tree", "--write-tree", "--end-of-options", base, head)
	if err != nil {
		g.failed(w, "merge pull request "+number, err)
		return
	}
	commit, err := g.git("commit-tree", "-p", base, "-m", merge.Message, "--end-of-options", firstLine(tree))
	if err != nil {
		g.failed(w, "write the squash commit of pull request "+number, err)
		return
	}
	if _, err := g.git("update-ref", "--end-of-options", "refs/heads/"+pull.Base, commit, base); err != nil {
		g.failed(w, "move the base of pull request "+number, err)
		return
	}
	pull.markUpdated()
	pull.State, pull.closedAt, pull.mergeSHA = "closed", pull.updatedAt, commit
	g.answer(w, http.StatusOK, map[string]any{"sha": commit, "merged": true})
}

func (g *GitRepo) updatePull(w http.ResponseWriter, r *http.Request, number string) {
	var update struct {
		State string `json:"state"`
	}
	err := json.NewDecoder(r.Body).Decode(&update)
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, ok := g.pullNumbered(number)
	switch {
	case !ok:
		g.refuse(w, http.StatusNotFound, "Not Found")
		return
	case err != nil || update.State != "closed":
		g.refuse(w, http.StatusUnprocessableEntity, "Validation Failed")
		return
	}
	if pull.State != "closed" {
		pull.markUpdated()
		pull.State, pull.closedAt = "closed", pull.updatedAt
	}
	if answer, ok := g.pullRead(w, pull, false); ok {
		g.answer(w, http.StatusOK, answer)
	}
}

func (g *GitRepo) pullNumbered(number string) (*PullRequest, bool) {
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 || n > len(g.pulls) {
		return nil, false
	}
	return &g.pulls[n-1], true
}

func (g *GitRepo) pullRead(w http.ResponseWriter, pull *PullRequest, listed bool) (map[string]any, bool) {
	head, err := g.head(pull.Head)
	if err == nil {
		var base string
		if base, err = g.head(pull.Base); err == nil {
			if head != pull.headSHA || base != pull.baseSHA {
				pull.headSHA, pull.baseSHA = head, base
				pull.markUpdated()
			}
			return g.pullAnswer(*pull, head, base, listed), true
		}
	}
	g.failed(w, "read the branches of pull request "+strconv.Itoa(pull.Number), err)
	return nil, false
}

func (g *GitRepo) pullAnswer(pull PullRequest, head, base string, listed bool) map[string]any {
	repo := g.repository()
	answer := map[string]any{
		"number": pull.Number, "state": pull.State, "title": pull.Title, "body": pull.Body, "draft": false,
		"updated_at": pull.updatedAt,
		"html_url":   fmt.Sprintf("https://github.com/%s/%s/pull/%d", g.owner, g.name, pull.Number),
		"base":       map[string]any{"label": g.owner + ":" + pull.Base, "ref": pull.Base, "sha": base, "repo": repo},
		"head":       map[string]any{"label": g.owner + ":" + pull.Head, "ref": pull.Head, "sha": head, "repo": repo},
		"merged_at":  nil, "closed_at": nil, "merge_commit_sha": nil,
	}
	if g.id > 0 {
		answer["id"] = g.id*10000 + int64(pull.Number)
	}
	if !listed {
		answer["merged"] = pull.mergeSHA != ""
	}
	if !pull.closedAt.IsZero() {
		answer["closed_at"] = pull.closedAt.Format(time.RFC3339)
	}
	if pull.mergeSHA != "" {
		answer["merged_at"], answer["merge_commit_sha"] = pull.closedAt.Format(time.RFC3339), pull.mergeSHA
	}
	return answer
}

func (g *GitRepo) invalidPull(w http.ResponseWriter, field string) {
	g.answer(w, http.StatusUnprocessableEntity, map[string]any{
		"message":           "Validation Failed",
		"errors":            []map[string]string{{"resource": "PullRequest", "field": field, "code": "invalid"}},
		"documentation_url": pullDocumentation, "status": "422",
	})
}

func (g *GitRepo) customPull(w http.ResponseWriter, reason string) {
	g.answer(w, http.StatusUnprocessableEntity, map[string]any{
		"message":           "Validation Failed",
		"errors":            []map[string]string{{"resource": "PullRequest", "code": "custom", "message": reason}},
		"documentation_url": pullDocumentation, "status": "422",
	})
}

func (g *GitRepo) commitOf(name string) (string, error) {
	if commit, err := g.head(name); err != nil || commit != "" || !commitPattern.MatchString(name) {
		return commit, err
	}
	return g.verify(name)
}

func (g *GitRepo) head(branch string) (string, error) {
	return g.verify("refs/heads/" + branch)
}

func (g *GitRepo) verify(rev string) (string, error) {
	commit, err := g.git("rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return commit, err
}

func (g *GitRepo) exitsZero(args ...string) (bool, error) {
	_, err := g.git(args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

func (g *GitRepo) git(args ...string) (string, error) {
	return g.gitWith(g.env, "", args...)
}

func (g *GitRepo) gitWith(env []string, stdin string, args ...string) (string, error) {
	command := exec.Command("git", args...)
	command.Dir = g.dir
	command.Env = env
	command.Stdin = strings.NewReader(stdin)
	var stderr strings.Builder
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func (g *GitRepo) answer(w http.ResponseWriter, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		g.failed(w, "encode an answer", err)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}

func (g *GitRepo) refuse(w http.ResponseWriter, status int, message string) {
	g.answer(w, status, map[string]string{"message": message})
}

func (g *GitRepo) failed(w http.ResponseWriter, what string, err error) {
	g.t.Errorf("the fake GitHub could not %s: %v", what, err)
	w.WriteHeader(http.StatusInternalServerError)
}

func refAnswer(ref, sha string) map[string]any {
	return map[string]any{"ref": ref, "object": map[string]string{"sha": sha, "type": "commit"}}
}

func orZero(old string) string {
	if old == "" {
		return strings.Repeat("0", 40)
	}
	return old
}

func firstLine(out string) string {
	line, _, _ := strings.Cut(out, "\n")
	return line
}

var branchPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*(?:\.[A-Za-z0-9-]+)*(?:/[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*)*$`)

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func lockOrHead(name string) bool {
	return name == "HEAD" || strings.HasSuffix(name, ".lock") || strings.Contains(name, ".lock/")
}
