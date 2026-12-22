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

// GitRepo is a fake GitHub repository whose refs and commits are a real bare git repository's: a
// test reads what the code under test made on GitHub with git itself, and fetches it as a clone's
// origin. Its Handler answers the REST calls that read the repository and write its branches, a
// merge of one branch into another included, that compare two commits, and that open, list, read
// and close pull requests, as GitHub answers them, and leaves every other path to the test's own
// handler.
type GitRepo struct {
	t             *testing.T
	owner, name   string
	defaultBranch string
	dir           string
	// env is the environment of each git the fake runs.
	env []string
	// mu holds each of the fake's own operations whole, so two requests, or a request and a test's
	// Commit, never interleave their reads and writes of one ref or of pulls.
	mu sync.Mutex
	// pulls is each pull request the fake opened, the one numbered n at n-1.
	pulls []PullRequest
}

// GitRepository is owner/name on a fake GitHub: a bare repository under t.TempDir() whose HEAD names
// defaultBranch, which holds one commit. Its git runs under fixtureenv.Isolated, so it reads no
// configuration, repository or credential but the test's own.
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

// Dir is the bare repository, which a test clones, or fetches and pushes as its origin.
func (g *GitRepo) Dir() string {
	return g.dir
}

// Commit is TryCommit on the test's own goroutine, which fails the test where the commit cannot be
// made.
func (g *GitRepo) Commit(t *testing.T, branch string, files map[string]string, message string) string {
	t.Helper()
	commit, err := g.TryCommit(branch, files, message)
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

// TryCommit adds a commit on branch that writes each of files (path to content) over its parent's
// tree, and answers its id. The parent is branch's head, or the default branch's head where the
// repository has no branch of that name, which the commit then makes. A test's own handler of the
// fake calls it, not Commit: the handler runs on the server's goroutine, where testing's FailNow
// must not run.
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
	// The tree is built in an index of the commit's own, since a bare repository has none.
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

// Head is TryHead on the test's own goroutine, which fails the test where the head cannot be read.
func (g *GitRepo) Head(t *testing.T, branch string) string {
	t.Helper()
	head, err := g.TryHead(branch)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

// TryHead is branch's head commit, or "" where the repository has no such branch. A test's own
// handler of the fake calls it, not Head, as it calls TryCommit.
func (g *GitRepo) TryHead(branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	head, err := g.head(branch)
	if err != nil {
		return "", fmt.Errorf("read the head of %s: %w", branch, err)
	}
	return head, nil
}

// PullRequest is a pull request the fake opened: its number, title and body, its base and head
// branches, its state, and the bearer token of the request that opened it, which a test reads to
// say which App opened it.
type PullRequest struct {
	Number                  int
	Title, Body, Base, Head string
	State                   string
	OpenedWith              string
	// closedAt is when the fake closed it, the zero time for a pull request it has not.
	closedAt time.Time
}

// PullRequests is each pull request the fake opened, in the order it opened them.
func (g *GitRepo) PullRequests() []PullRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.pulls)
}

// Handler answers r as GitHub's REST API answers it, where r is one of the calls the fake serves
// for its repository, and reports whether it did:
//
//   - GET /repos/{owner}/{name}: the repository's full_name and default_branch.
//   - GET /repos/{owner}/{name}/git/ref/heads/{branch}: the branch's head, or 404.
//   - POST /repos/{owner}/{name}/git/refs: the branch refs/heads/{branch} made at the commit it
//     names (201), or 422 "Reference already exists" with the ref left where it was.
//   - POST /repos/{owner}/{name}/merges, whose head is a branch or a full commit id: 201 with the
//     sha of a merge commit on base whose parents are base's head and the head's commit, in that
//     order; 204 with no body where base holds that commit already; 409 "Merge conflict" with base
//     left where it was; 404 for a base or head the repository lacks.
//   - GET /repos/{owner}/{name}/compare/{base}...{head}, each a branch or a full commit id: the
//     head's commits base lacks (ahead_by, total_commits, and in commits each one's id, parents
//     and message, oldest first and at most 250, as GitHub lists them) and base's commits the head
//     lacks (behind_by), the status they make (ahead, behind, identical or diverged), the merge
//     base and base's commit, and the files the head changes since the merge base; 404 for a
//     branch or commit the repository lacks.
//   - POST /repos/{owner}/{name}/pulls: 201 with the pull request it opens, numbered from 1, on
//     head (a branch, or owner:branch) against base; 422 for a head that has an open pull request
//     ("A pull request already exists for owner:branch." in errors[].message), for a head with no
//     commit base lacks ("No commits between base and head") and for a branch the repository lacks.
//   - GET /repos/{owner}/{name}/pulls, filtered by head (owner:branch) and state (open where it
//     names none, or closed, or all), and GET /repos/{owner}/{name}/pulls/{number}: the pull
//     requests the fake opened, each naming its head branch's commit as it stands when it is read.
//   - PATCH /repos/{owner}/{name}/pulls/{number} with the state closed: the pull request closed,
//     200, whether it was open or closed already; 422 "Validation Failed" for any other state; 404
//     for a number the fake did not give. It writes no comment: a comment on a pull request is a
//     path the fake leaves to the test's own handler, as it leaves every path beneath a pull
//     request ({number}/files, {number}/reviews and the like).
//   - GET /repos/{owner}/{name}/git/trees/{sha}, a full id of a tree or of a commit, whose root
//     tree it lists: each entry's path, mode, type and sha, and with `recursive` every entry
//     below the tree, trees included, as GitHub lists them; 404 for a sha the repository lacks.
//   - GET /repos/{owner}/{name}/git/blobs/{sha}: the blob's own bytes, as GitHub's raw media type
//     answers them; 404 for a sha the repository holds no blob of.
//
// Each branch and commit a request names is checked as the handler reads it, before any git runs:
// a branch must be a name the fake takes (branchPattern, lockOrHead), and the commit of a create a
// full commit id (commitPattern). A read, merge or compare naming anything else is 404, as GitHub
// answers a name it lacks, and a create is 422 "Invalid request.", as the fake answers a body it
// cannot read. Every name reaches git after --end-of-options, and a merge's commit message on
// git's standard input, so git reads none of a request's text as an option.
//
// Any other request is the caller's: Handler writes nothing for it and answers false, so a test's
// own handler goes on. A failure of the fake's own git fails the test and answers 500.
func (g *GitRepo) Handler(w http.ResponseWriter, r *http.Request) bool {
	prefix := "/repos/" + g.owner + "/" + g.name
	path := r.URL.Path
	number, onPull := strings.CutPrefix(path, prefix+"/pulls/")
	onPull = onPull && !strings.Contains(number, "/")
	switch {
	case r.Method == http.MethodGet && path == prefix:
		g.answer(w, http.StatusOK, map[string]string{"full_name": g.owner + "/" + g.name, "default_branch": g.defaultBranch})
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
	case r.Method == http.MethodGet && strings.HasPrefix(path, prefix+"/git/trees/"):
		g.readTree(w, strings.TrimPrefix(path, prefix+"/git/trees/"), r.URL.Query().Get("recursive") != "")
	case r.Method == http.MethodGet && strings.HasPrefix(path, prefix+"/git/blobs/"):
		g.readBlob(w, strings.TrimPrefix(path, prefix+"/git/blobs/"))
	default:
		return false
	}
	return true
}

// readTree answers the read of the tree sha names, a commit's root tree for a commit, each entry
// as GitHub lists it, and every entry below it where recursive asks; a sha that is no full object
// id, or one the repository holds no tree for, is 404.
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

// readBlob answers the blob sha names in its own bytes, which git's output carries untrimmed; a
// sha that is no full object id, or one the repository holds no blob of, is 404.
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

// readRef answers the read of branch's ref; a branch that is no name the fake takes is one the
// repository lacks.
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

// createRef answers the create of the branch ref r's body names, at the commit it names.
func (g *GitRepo) createRef(w http.ResponseWriter, r *http.Request) {
	var create struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	}
	// The ref and the sha are read into variables of their own before they are checked, and git is
	// handed only those: the ref spelled again from the branch the check passed.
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

// merge answers the merge of the head r's body names into its base, with its commit message.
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
	// The base and head are read into variables of their own before they are checked, and git is
	// handed only those. A base or head that is no name the fake takes is one the repository lacks.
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
	// The message reaches git on its standard input (-F -) rather than as an argument, ended with
	// a line break as -m ends it, so the merge commit is the one -m would make.
	if !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// A push into Dir() takes no lock of the fake's, so base can move between its read and the
	// merge commit's move of it; the merge is then made again on base's new head, as GitHub makes
	// a merge on the head base has when it lands.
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

// compare answers the compare of the two commits basehead names, base...head.
func (g *GitRepo) compare(w http.ResponseWriter, basehead string) {
	baseName, headName, ok := strings.Cut(basehead, "...")
	// A base or head that is no name the fake takes, a branch's or a commit id's (whose 40 hex
	// digits are a branch name too), is one the repository lacks.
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
	commits, err := g.commitsSince(base, head)
	if err != nil {
		g.failed(w, "list the commits "+headName+" has that "+baseName+" lacks", err)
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
		"files": files, "commits": commits,
	})
}

// distance is how many commits head has that base lacks, how many base has that head lacks, and
// their merge base.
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

// compareCommitCap is the most commits GitHub lists in one compare's answer.
const compareCommitCap = 250

// commitsSince is each commit head has that base lacks, oldest first and at most
// compareCommitCap, as GitHub lists a comparison's commits: its id, its parents' ids and its
// message. It is empty, not nil, for none.
func (g *GitRepo) commitsSince(base, head string) ([]map[string]any, error) {
	out, err := g.git("log", "--reverse", "--format=%H%x00%P%x00%B%x1e", "--end-of-options", base+".."+head)
	if err != nil {
		return nil, err
	}
	commits := []map[string]any{}
	for _, entry := range strings.Split(out, "\x1e") {
		fields := strings.SplitN(strings.TrimLeft(entry, "\n"), "\x00", 3)
		if len(fields) != 3 {
			continue
		}
		parents := []map[string]string{}
		for _, parent := range strings.Fields(fields[1]) {
			parents = append(parents, map[string]string{"sha": parent})
		}
		commits = append(commits, map[string]any{"sha": fields[0], "parents": parents,
			"commit": map[string]string{"message": strings.TrimRight(fields[2], "\n")}})
		if len(commits) == compareCommitCap {
			break
		}
	}
	return commits, nil
}

// changedFiles is each file head changes since from, as GitHub lists a comparison's files: its
// name, its name before a rename, and what the change did to it. It is empty, not nil, for none.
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

// pullDocumentation is the documentation_url of GitHub's 422 for the open of a pull request.
const pullDocumentation = "https://docs.github.com/rest/pulls/pulls#create-a-pull-request"

// openPull answers the open of the pull request r's body names: 201 with the pull request, or 422
// as GitHub refuses a head that has an open pull request already, a head that holds no commit base
// lacks, and a head or base the repository lacks.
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
	// The head and base are matched before any git runs, as every name of a request is
	// (branchPattern, lockOrHead): one that is no name the fake takes is a branch the repository
	// lacks.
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
		OpenedWith: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")}
	g.pulls = append(g.pulls, pull)
	g.answer(w, http.StatusCreated, g.pullAnswer(pull, head, base, false))
}

// listPulls answers the list of the pull requests the fake opened that r's head and state name,
// the newest first, as GitHub lists by default. An item has no `merged`, as GitHub's list has
// none.
func (g *GitRepo) listPulls(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	state := query.Get("state")
	if state == "" {
		state = "open"
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	listed := []map[string]any{}
	for _, pull := range slices.Backward(g.pulls) {
		if head := query.Get("head"); head != "" && head != g.owner+":"+pull.Head {
			continue
		}
		if state != "all" && state != pull.State {
			continue
		}
		answer, ok := g.pullRead(w, pull, true)
		if !ok {
			return
		}
		listed = append(listed, answer)
	}
	g.answer(w, http.StatusOK, listed)
}

// readPull answers the read of the pull request numbered number.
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

// updatePull answers the update of the pull request numbered number that r's body names, which is
// its close alone (state closed): 200 with the pull request closed, whether it was open or closed
// already; 422 for any other state, which the fake has no call for.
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
	if g.pulls[pull.Number-1].State != "closed" {
		g.pulls[pull.Number-1].State, g.pulls[pull.Number-1].closedAt = "closed", time.Now().UTC()
	}
	if answer, ok := g.pullRead(w, g.pulls[pull.Number-1], false); ok {
		g.answer(w, http.StatusOK, answer)
	}
}

// pullNumbered is the pull request numbered number, and whether the fake gave that number.
func (g *GitRepo) pullNumbered(number string) (PullRequest, bool) {
	n, err := strconv.Atoi(number)
	if err != nil || n < 1 || n > len(g.pulls) {
		return PullRequest{}, false
	}
	return g.pulls[n-1], true
}

// pullRead is GitHub's body of pull, its head and base branches at the commits they stand at now
// (pullAnswer), and whether the fake could read them; where it could not it has failed the test
// and answered 500.
func (g *GitRepo) pullRead(w http.ResponseWriter, pull PullRequest, listed bool) (map[string]any, bool) {
	head, err := g.head(pull.Head)
	if err == nil {
		var base string
		if base, err = g.head(pull.Base); err == nil {
			return g.pullAnswer(pull, head, base, listed), true
		}
	}
	g.failed(w, "read the branches of pull request "+strconv.Itoa(pull.Number), err)
	return nil, false
}

// pullAnswer is GitHub's body of pull, its head branch at head and its base branch at base: its
// number, state, title and body, the commits and the repository of its two branches, and when it
// closed. A list's item has no `merged`, listed.
func (g *GitRepo) pullAnswer(pull PullRequest, head, base string, listed bool) map[string]any {
	repo := map[string]string{"full_name": g.owner + "/" + g.name}
	answer := map[string]any{
		"number": pull.Number, "state": pull.State, "title": pull.Title, "body": pull.Body, "draft": false,
		"html_url":  fmt.Sprintf("https://github.com/%s/%s/pull/%d", g.owner, g.name, pull.Number),
		"base":      map[string]any{"label": g.owner + ":" + pull.Base, "ref": pull.Base, "sha": base, "repo": repo},
		"head":      map[string]any{"label": g.owner + ":" + pull.Head, "ref": pull.Head, "sha": head, "repo": repo},
		"merged_at": nil, "closed_at": nil, "merge_commit_sha": nil,
	}
	if !listed {
		answer["merged"] = false
	}
	if !pull.closedAt.IsZero() {
		answer["closed_at"] = pull.closedAt.Format(time.RFC3339)
	}
	return answer
}

// invalidPull answers 422 as GitHub refuses the open of a pull request whose field, head or base,
// names a branch the repository lacks.
func (g *GitRepo) invalidPull(w http.ResponseWriter, field string) {
	g.answer(w, http.StatusUnprocessableEntity, map[string]any{
		"message":           "Validation Failed",
		"errors":            []map[string]string{{"resource": "PullRequest", "field": field, "code": "invalid"}},
		"documentation_url": pullDocumentation, "status": "422",
	})
}

// customPull answers 422 as GitHub refuses the open of a pull request for a reason it words:
// `Validation Failed`, with the reason in errors[].message.
func (g *GitRepo) customPull(w http.ResponseWriter, reason string) {
	g.answer(w, http.StatusUnprocessableEntity, map[string]any{
		"message":           "Validation Failed",
		"errors":            []map[string]string{{"resource": "PullRequest", "code": "custom", "message": reason}},
		"documentation_url": pullDocumentation, "status": "422",
	})
}

// commitOf is the commit name names, a branch first and else a full commit id (commitPattern), or
// "" where the repository has neither.
func (g *GitRepo) commitOf(name string) (string, error) {
	if commit, err := g.head(name); err != nil || commit != "" || !commitPattern.MatchString(name) {
		return commit, err
	}
	return g.verify(name)
}

// head is branch's head commit, or "" where the repository has no such branch.
func (g *GitRepo) head(branch string) (string, error) {
	return g.verify("refs/heads/" + branch)
}

// verify is the commit rev names, or "" where the repository has no such commit.
func (g *GitRepo) verify(rev string) (string, error) {
	commit, err := g.git("rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return commit, err
}

// exitsZero runs git with args and answers whether it exited 0, where it exited 0 or 1.
func (g *GitRepo) exitsZero(args ...string) (bool, error) {
	_, err := g.git(args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// git runs git with args in the repository and answers its standard output, trimmed. Its error is
// the *exec.ExitError of a run that exited other than 0, with what git printed on stderr.
func (g *GitRepo) git(args ...string) (string, error) {
	return g.gitWith(g.env, "", args...)
}

// gitWith is git under env, with stdin as its standard input. It runs its own command rather than
// a fixturegit.Runner's: a request's git runs on the server's goroutine, where a failure is an
// answer of the fake's and no fatal of the test's, and git's standard output is read apart from
// its stderr.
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

// answer writes status and body, as JSON, under the JSON content type Server sets.
func (g *GitRepo) answer(w http.ResponseWriter, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		g.failed(w, "encode an answer", err)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(encoded)
}

// refuse writes status with GitHub's body of a refusal, its message.
func (g *GitRepo) refuse(w http.ResponseWriter, status int, message string) {
	g.answer(w, status, map[string]string{"message": message})
}

// failed fails the test for a failure of the fake's own, what it was doing and err, and answers 500.
func (g *GitRepo) failed(w http.ResponseWriter, what string, err error) {
	g.t.Errorf("the fake GitHub could not %s: %v", what, err)
	w.WriteHeader(http.StatusInternalServerError)
}

// refAnswer is GitHub's body of a ref and the commit it names.
func refAnswer(ref, sha string) map[string]any {
	return map[string]any{"ref": ref, "object": map[string]string{"sha": sha, "type": "commit"}}
}

// orZero is old, the value a ref must hold for update-ref to move it, or git's id of no object
// where the ref must not exist yet.
func orZero(old string) string {
	if old == "" {
		return strings.Repeat("0", 40)
	}
	return old
}

// firstLine is the first line of out.
func firstLine(out string) string {
	line, _, _ := strings.Cut(out, "\n")
	return line
}

// branchPattern matches a branch name of the shape the fake takes, one `git check-ref-format
// --branch` accepts: letters, digits and `-` in `/`-separated components, each a run of them with
// single `.`s between runs. So it starts with no `-`, which git would read as an option, and no
// `/`; it ends with no `/` and no `.`; and it holds no `//`, no `..`, no component that starts
// with `.`, and no `@{`. A handler matches each name a request gives with it in the `if` that
// refuses the request, before the name reaches git. git still refuses two kinds of name it
// matches: HEAD, and a name with a component that ends with `.lock` (lockOrHead).
var branchPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*(?:\.[A-Za-z0-9-]+)*(?:/[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*)*$`)

// commitPattern matches a full commit id as GitHub writes one: 40 lower-case hex digits.
var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// lockOrHead says whether name, which branchPattern matches, is still no branch name git takes:
// HEAD, or a name one of whose components ends with `.lock`.
func lockOrHead(name string) bool {
	return name == "HEAD" || strings.HasSuffix(name, ".lock") || strings.Contains(name, ".lock/")
}
