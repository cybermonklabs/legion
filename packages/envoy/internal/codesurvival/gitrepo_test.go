package codesurvival

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// jobLog is the code-survival job's patch command, the range left off.
var jobLog = []string{"-c", "core.quotePath=false", "log", "--reverse", "--first-parent", "-p", "-U0", "-M",
	"--no-color", "--format=%x01%H"}

// gitRepo is a repository a test builds with the real git, on the branch main. git runs under an
// environment of the test's own and none of the process's, so no GIT_DIR, configuration or
// credential a pod hands its processes reaches it
// (docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md).
type gitRepo struct {
	t   testing.TB
	dir string
	git string
	env []string
}

// gitCommit is one first-parent commit and its patch against its first parent, or against the
// empty tree for the root.
type gitCommit struct {
	SHA         string
	CommittedAt time.Time
	Patch       []byte
}

// treeEntry is one entry of `git ls-tree -r`: a blob, a symbolic link (mode 120000) or a submodule
// (type commit).
type treeEntry struct {
	Mode   string
	Type   string
	Object string
	Path   string
}

func newGitRepo(t testing.TB) *gitRepo {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	dir := filepath.Join(root, "repo")
	for _, made := range []string{home, dir} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatalf("make %s: %v", made, err)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("find git: %v", err)
	}
	repo := &gitRepo{t: t, dir: dir, git: git, env: []string{
		"PATH=" + filepath.Dir(git),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=codesurvival",
		"GIT_AUTHOR_EMAIL=codesurvival@example.invalid",
		"GIT_COMMITTER_NAME=codesurvival",
		"GIT_COMMITTER_EMAIL=codesurvival@example.invalid",
		"LC_ALL=C",
		"TZ=UTC",
	}}
	repo.gitText("init", "-q", "-b", "main")
	return repo
}

func (r *gitRepo) gitText(args ...string) string {
	r.t.Helper()
	return string(r.run(nil, args...))
}

func (r *gitRepo) run(extra []string, args ...string) []byte {
	r.t.Helper()
	command := exec.Command(r.git, args...)
	command.Dir = r.dir
	command.Env = append(slices.Clip(r.env), extra...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return out
}

func (r *gitRepo) write(path, text string) {
	r.t.Helper()
	r.writeBytes(path, []byte(text))
}

func (r *gitRepo) writeBytes(path string, data []byte) {
	r.t.Helper()
	full := r.path(path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatalf("make the directory of %s: %v", path, err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		r.t.Fatalf("write %s: %v", path, err)
	}
}

func (r *gitRepo) symlink(path, target string) {
	r.t.Helper()
	full := r.path(path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatalf("make the directory of %s: %v", path, err)
	}
	if err := os.Symlink(target, full); err != nil {
		r.t.Fatalf("link %s to %s: %v", path, target, err)
	}
}

func (r *gitRepo) rename(from, to string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(r.path(to)), 0o755); err != nil {
		r.t.Fatalf("make the directory of %s: %v", to, err)
	}
	r.gitText("mv", from, to)
}

func (r *gitRepo) remove(path string) {
	r.t.Helper()
	if err := os.Remove(r.path(path)); err != nil {
		r.t.Fatalf("delete %s: %v", path, err)
	}
}

// submodule stages a submodule entry at path that names commit; `git add -A` leaves the empty
// directory in its place as it is.
func (r *gitRepo) submodule(path, commit string) {
	r.t.Helper()
	if err := os.MkdirAll(r.path(path), 0o755); err != nil {
		r.t.Fatalf("make %s: %v", path, err)
	}
	r.gitText("update-index", "--add", "--cacheinfo", "160000,"+commit+","+path)
}

func (r *gitRepo) commit(message string, at time.Time) string {
	r.t.Helper()
	r.gitText("add", "-A")
	r.run(dates(at), "commit", "-q", "--allow-empty", "--no-verify", "-m", message)
	return r.head()
}

func (r *gitRepo) branch(name string) {
	r.t.Helper()
	r.gitText("checkout", "-q", "-b", name)
}

func (r *gitRepo) checkout(name string) {
	r.t.Helper()
	r.gitText("checkout", "-q", name)
}

func (r *gitRepo) merge(branch, message string, at time.Time) string {
	r.t.Helper()
	r.run(dates(at), "merge", "-q", "--no-ff", "--no-verify", "-m", message, branch)
	return r.head()
}

func (r *gitRepo) head() string {
	r.t.Helper()
	return strings.TrimSpace(r.gitText("rev-parse", "HEAD"))
}

// firstParents is the first-parent chain that ends at tip, oldest first, each commit's patch read
// by one run of command and split at the lines that start \x01, as the job splits it.
func (r *gitRepo) firstParents(tip string, command []string) []gitCommit {
	r.t.Helper()
	var chain []gitCommit
	for _, line := range strings.Split(strings.TrimSpace(r.gitText("log", "--reverse", "--first-parent",
		"--format=%H %ct", tip)), "\n") {
		sha, stamp, found := strings.Cut(line, " ")
		seconds, err := strconv.ParseInt(stamp, 10, 64)
		if !found || err != nil {
			r.t.Fatalf("git log wrote %q, want a SHA and a time", line)
		}
		chain = append(chain, gitCommit{SHA: sha, CommittedAt: time.Unix(seconds, 0).UTC()})
	}
	out := r.run(nil, append(slices.Clone(command), tip)...)
	if !bytes.HasPrefix(out, []byte{1}) {
		r.t.Fatalf("git %s wrote no commit line first: %q", strings.Join(command, " "), out[:min(len(out), 80)])
	}
	parts := bytes.Split(out[1:], []byte("\n\x01"))
	if len(parts) != len(chain) {
		r.t.Fatalf("git %s wrote %d commits where the chain holds %d", strings.Join(command, " "), len(parts), len(chain))
	}
	for index, part := range parts {
		sha, patch, _ := bytes.Cut(part, []byte{'\n'})
		if string(sha) != chain[index].SHA {
			r.t.Fatalf("git %s wrote %s where the chain holds %s", strings.Join(command, " "), sha, chain[index].SHA)
		}
		chain[index].Patch = patch
	}
	return chain
}

// githubDiff is commit's diff against its first parent, or the empty tree for a root, in the shape
// GitHub's diff media type serves: three lines of context, renames found.
func (r *gitRepo) githubDiff(commit string) []byte {
	r.t.Helper()
	parents := strings.Fields(r.gitText("log", "-1", "--format=%P", commit))
	base := strings.TrimSpace(r.gitText("hash-object", "-t", "tree", os.DevNull))
	if len(parents) > 0 {
		base = parents[0]
	}
	return r.run(nil, "diff", "--no-color", "-M", base, commit)
}

func (r *gitRepo) tree(commit string) []treeEntry {
	r.t.Helper()
	var entries []treeEntry
	for _, record := range strings.Split(r.gitText("ls-tree", "-r", "-z", commit), "\x00") {
		if record == "" {
			continue
		}
		meta, path, found := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !found || len(fields) != 3 {
			r.t.Fatalf("git ls-tree wrote %q", record)
		}
		entries = append(entries, treeEntry{Mode: fields[0], Type: fields[1], Object: fields[2], Path: path})
	}
	return entries
}

func (r *gitRepo) blob(object string) []byte {
	r.t.Helper()
	return r.run(nil, "cat-file", "blob", object)
}

func (r *gitRepo) blobAt(commit, path string) []byte {
	r.t.Helper()
	return r.run(nil, "show", commit+":"+path)
}

func (r *gitRepo) path(path string) string { return filepath.Join(r.dir, filepath.FromSlash(path)) }

func dates(at time.Time) []string {
	stamp := at.UTC().Format(time.RFC3339)
	return []string{"GIT_COMMITTER_DATE=" + stamp, "GIT_AUTHOR_DATE=" + stamp}
}
