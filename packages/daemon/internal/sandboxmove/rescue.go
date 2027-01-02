package sandboxmove

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// GitSaver carries each working copy's work from a copy of an issue's disk to the copy's branch on
// GitHub, as "Carrying unpushed work out of an issue's pod" did by hand (docs/kubernetes at
// 6a849ab03304^): it rebuilds the work from the clone's objects and refs and the copy's files under
// configurations git init wrote, so that no configuration, hook or filter a role left on the disk
// runs, commits the edits no commit held, and pushes a fast-forward of the branch.
type GitSaver struct {
	// Remote answers the URL of a repository, owner/name; nil is https://github.com/<owner>/<name>.git.
	Remote func(repository string) string
	// Token answers a token that may push to the repository, the implement App's; nil sends none.
	Token func(ctx context.Context, repository string) (string, error)
	// CAFile is a CA bundle that git trusts for Remote's URLs alone (config git_ca_file); empty
	// trusts the system's roots.
	CAFile string
	// Git is the git executable; empty is git on PATH.
	Git string
	// TempDir holds the rebuilt repositories; empty is the system's.
	TempDir string
}

var (
	commitID     = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	pushRefusals = []string{"[rejected]", "non-fast-forward", "fetch first", "refusing to allow", "protected branch", "[remote rejected]"}
)

// workingCopy is one working copy of the issue on the disk.
type workingCopy struct {
	repository string // owner/name
	dir        string // its directory under root
	rel        string // the same, relative to root
	branch     string
}

// workingCopies lists the issue's working copies under root/workspaces: the issue's own directory,
// named for its key in lower case, and one for each task with a branch of its own, <key>.<part>.
// A name that ends in .removing is a copy the daemon was deleting.
func workingCopies(root, issue string) ([]workingCopy, error) {
	base := filepath.Join(root, "workspaces")
	owners, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	key := strings.ToLower(issue)
	var copies []workingCopy
	for _, owner := range owners {
		if !owner.IsDir() {
			continue
		}
		names, err := os.ReadDir(filepath.Join(base, owner.Name()))
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if !name.IsDir() {
				continue
			}
			dirs, err := os.ReadDir(filepath.Join(base, owner.Name(), name.Name()))
			if err != nil {
				return nil, err
			}
			for _, dir := range dirs {
				part, dotted := strings.CutPrefix(dir.Name(), key+".")
				switch {
				case !dir.IsDir(), dir.Name() != key && !dotted, strings.HasSuffix(dir.Name(), ".removing"):
					continue
				case dotted && !claim.IsTaskSlug(strings.SplitN(part, ".", 2)[0]):
					continue
				}
				branch := claim.IssueBranch(issue)
				if dotted {
					branch += "." + part
				}
				rel := filepath.Join("workspaces", owner.Name(), name.Name(), dir.Name())
				copies = append(copies, workingCopy{repository: owner.Name() + "/" + name.Name(), dir: filepath.Join(root, rel), rel: rel, branch: branch})
			}
		}
	}
	slices.SortFunc(copies, func(a, b workingCopy) int { return strings.Compare(a.rel, b.rel) })
	return copies, nil
}

// Save rebuilds and pushes each working copy of issue under root. It answers a HeldError for work
// that no push can carry: a branch GitHub moved elsewhere, a push it refused, a copy with no
// worktree record.
func (g GitSaver) Save(ctx context.Context, root, issue string, at time.Time) (Work, error) {
	copies, err := workingCopies(root, issue)
	if err != nil {
		return Work{}, fmt.Errorf("list the issue's working copies: %w", err)
	}
	if len(copies) == 0 {
		return Work{Outcome: OutcomeNothing}, nil
	}
	temp, err := os.MkdirTemp(g.TempDir, "legion-rescue-")
	if err != nil {
		return Work{}, err
	}
	defer os.RemoveAll(temp)
	work := Work{Outcome: OutcomePushed}
	bare := map[string]string{}
	var held []string
	for _, c := range copies {
		saved, err := g.saveCopy(ctx, root, temp, bare, c, at)
		work.Copies = append(work.Copies, saved)
		var h *HeldError
		switch {
		case errors.As(err, &h):
			held = append(held, c.branch+": "+h.Why)
			continue
		case err != nil:
			return work, fmt.Errorf("save %s: %w", c.branch, err)
		}
		if saved.Changed {
			work.Outcome = OutcomeRescued
		}
	}
	if len(held) > 0 {
		return work, &HeldError{Why: strings.Join(held, "; ")}
	}
	return work, nil
}

func (g GitSaver) saveCopy(ctx context.Context, root, temp string, bare map[string]string, c workingCopy, at time.Time) (CopyWork, error) {
	saved := CopyWork{Directory: c.rel, Repository: c.repository, Branch: c.branch}
	owner, name, _ := strings.Cut(c.repository, "/")
	clone := filepath.Join(root, "repos", "github.com", owner, name, ".git")
	base, err := worktreeBase(clone, c.rel)
	if err != nil {
		return saved, &HeldError{Why: err.Error()}
	}
	format := "sha1"
	if len(base.id) == 64 {
		format = "sha256"
	}
	git := g.runner(temp)
	pod, ok := bare[c.repository]
	if !ok {
		if pod, err = g.podRepository(ctx, git, clone, filepath.Join(temp, owner, name, "pod.git"), format); err != nil {
			return saved, err
		}
		bare[c.repository] = pod
	}
	if base.ref != "" {
		id, err := git.out(ctx, pod, "rev-parse", "--verify", "--end-of-options", base.ref+"^{commit}")
		if err != nil {
			return saved, &HeldError{Why: fmt.Sprintf("the worktree record's HEAD names %s, which the clone does not hold", base.ref)}
		}
		base.id = id
	}
	saved.Base = base.id
	// The working copy's files, under a repository of their own whose objects are the clone's.
	for _, own := range []string{".git", ".jj", ".codegraph"} {
		if err := os.RemoveAll(filepath.Join(c.dir, own)); err != nil {
			return saved, err
		}
	}
	if _, err := git.out(ctx, "", "init", "-q", "--object-format="+format, c.dir); err != nil {
		return saved, err
	}
	if err := os.WriteFile(filepath.Join(c.dir, ".git", "objects", "info", "alternates"), []byte(filepath.Join(pod, "objects")+"\n"), 0o600); err != nil {
		return saved, err
	}
	if _, err := git.out(ctx, c.dir, "symbolic-ref", "HEAD", "refs/heads/rescue"); err != nil {
		return saved, err
	}
	if _, err := git.out(ctx, c.dir, "reset", "-q", base.id); err != nil {
		return saved, &HeldError{Why: fmt.Sprintf("the clone lacks the working copy's base %s: %v", base.id, err)}
	}
	if _, err := git.out(ctx, c.dir, "-c", "core.excludesFile=/dev/null", "add", "-A"); err != nil {
		return saved, err
	}
	if _, err := git.out(ctx, c.dir, "diff", "--cached", "--quiet"); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return saved, err
		}
		saved.Changed = true
		stamp := at.UTC().Format(time.RFC3339)
		if _, err := git.with("GIT_AUTHOR_DATE="+stamp, "GIT_COMMITTER_DATE="+stamp).out(ctx, c.dir,
			"-c", "user.name=Legion move", "-c", "user.email=legion-move@invalid", "-c", "commit.gpgSign=false",
			"commit", "-q", "--no-verify", "-m", "Edits left in the working copy of "+c.branch+" when its Sandbox moved to an actor"); err != nil {
			return saved, err
		}
	}
	local, err := git.out(ctx, c.dir, "rev-parse", "HEAD")
	if err != nil {
		return saved, err
	}
	return g.push(ctx, git, c, local, saved)
}

// push pushes local to the copy's branch on GitHub when GitHub lacks it, and reads the branch back.
func (g GitSaver) push(ctx context.Context, git gitRunner, c workingCopy, local string, saved CopyWork) (CopyWork, error) {
	remote := fmt.Sprintf("https://github.com/%s.git", c.repository)
	if g.Remote != nil {
		remote = g.Remote(c.repository)
	}
	if g.Token != nil {
		token, err := g.Token(ctx, c.repository)
		if err != nil {
			return saved, fmt.Errorf("get a token for %s: %w", c.repository, err)
		}
		// The header goes to the remote's URL alone, as the daemon's other Git reads scope it.
		git = git.withConfig("http."+remote+".extraheader",
			"AUTHORIZATION: basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)))
	}
	if g.CAFile != "" {
		git = git.withConfig("http."+remote+".sslCAInfo", g.CAFile)
	}
	ref := "refs/heads/" + c.branch
	listed, err := git.out(ctx, c.dir, "ls-remote", "--symref", remote, "HEAD", ref)
	if err != nil {
		return saved, fmt.Errorf("list %s on GitHub: %w", ref, err)
	}
	head, defaultBranch := "", ""
	for line := range strings.SplitSeq(listed, "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 3 && fields[0] == "ref:" && fields[2] == "HEAD":
			defaultBranch = fields[1]
		case len(fields) == 2 && fields[1] == ref:
			head = fields[0]
		}
	}
	fetch := []string{"fetch", "-q", "--no-tags", "--no-write-fetch-head", remote}
	if defaultBranch != "" {
		fetch = append(fetch, "+"+defaultBranch+":refs/remotes/origin/default")
	}
	if head != "" {
		fetch = append(fetch, "+"+ref+":refs/remotes/origin/branch")
	}
	if len(fetch) > 5 {
		if _, err := git.out(ctx, c.dir, fetch...); err != nil {
			return saved, fmt.Errorf("fetch %s from GitHub: %w", c.repository, err)
		}
	}
	contains := func(ref string) bool {
		_, err := git.out(ctx, c.dir, "merge-base", "--is-ancestor", local, ref)
		return err == nil
	}
	switch {
	case head != "" && contains("refs/remotes/origin/branch"):
		saved.Head = head
		return saved, nil
	case head == "" && defaultBranch != "" && contains("refs/remotes/origin/default"):
		// The branch was never pushed and the copy holds nothing its default branch lacks.
		return saved, nil
	}
	if _, err := git.out(ctx, c.dir, "push", "-q", "--no-verify", remote, local+":"+ref); err != nil {
		if refused := err.Error(); slices.ContainsFunc(pushRefusals, func(word string) bool { return strings.Contains(refused, word) }) {
			return saved, &HeldError{Why: fmt.Sprintf("GitHub refused the push of %s to %s: %v", local, c.branch, err)}
		}
		return saved, fmt.Errorf("push %s to %s: %w", local, c.branch, err)
	}
	saved.Pushed = local
	after, err := git.out(ctx, c.dir, "ls-remote", remote, ref)
	if err != nil {
		return saved, fmt.Errorf("read %s back from GitHub: %w", ref, err)
	}
	if fields := strings.Fields(after); len(fields) < 1 || fields[0] != local {
		return saved, fmt.Errorf("%s on GitHub is %q after the push of %s", c.branch, after, local)
	}
	saved.Head = local
	return saved, nil
}

// base is the commit a worktree record's HEAD names, or the ref it names.
type base struct{ id, ref string }

// worktreeBase reads the worktree record of the clone whose gitdir names the working copy rel, and
// the commit or ref its HEAD names. It reads the files alone and runs nothing.
func worktreeBase(clone, rel string) (base, error) {
	records, err := os.ReadDir(filepath.Join(clone, "worktrees"))
	if err != nil {
		return base{}, fmt.Errorf("read the clone's worktree records: %w", err)
	}
	suffix := "/" + filepath.ToSlash(rel) + "/.git"
	for _, record := range records {
		gitdir, err := os.ReadFile(filepath.Join(clone, "worktrees", record.Name(), "gitdir"))
		if err != nil {
			continue
		}
		named := filepath.ToSlash(filepath.Clean(strings.TrimSpace(string(gitdir))))
		if !strings.HasSuffix("/"+strings.TrimPrefix(named, "/"), suffix) {
			continue
		}
		head, err := os.ReadFile(filepath.Join(clone, "worktrees", record.Name(), "HEAD"))
		if err != nil {
			return base{}, fmt.Errorf("read the worktree record %s's HEAD: %w", record.Name(), err)
		}
		text := strings.TrimSpace(string(head))
		if ref, ok := strings.CutPrefix(text, "ref: "); ok && strings.HasPrefix(ref, "refs/heads/") && !strings.Contains(ref, "..") {
			return base{ref: ref}, nil
		}
		if !commitID.MatchString(text) {
			return base{}, fmt.Errorf("the worktree record %s's HEAD is %q, no commit", record.Name(), text)
		}
		return base{id: text}, nil
	}
	return base{}, fmt.Errorf("no worktree record of the clone names %s", rel)
}

// podRepository makes a bare repository at dir that holds the clone's objects and refs and nothing
// else of it: no configuration, no hooks, and no objects/info, so that no alternates file borrows
// objects from elsewhere. It moves them out of the copy.
func (g GitSaver) podRepository(ctx context.Context, git gitRunner, clone, dir, format string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", err
	}
	if _, err := git.out(ctx, "", "init", "-q", "--bare", "--object-format="+format, dir); err != nil {
		return "", err
	}
	for _, part := range []string{"objects", "refs"} {
		if err := os.RemoveAll(filepath.Join(dir, part)); err != nil {
			return "", err
		}
		if err := os.Rename(filepath.Join(clone, part), filepath.Join(dir, part)); err != nil {
			return "", fmt.Errorf("take the clone's %s: %w", part, err)
		}
	}
	if err := os.RemoveAll(filepath.Join(dir, "objects", "info")); err != nil {
		return "", err
	}
	if err := os.Mkdir(filepath.Join(dir, "objects", "info"), 0o700); err != nil {
		return "", err
	}
	if err := os.Rename(filepath.Join(clone, "packed-refs"), filepath.Join(dir, "packed-refs")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return dir, nil
}

// gitRunner runs git under a configuration of its own: no system or global file, a home of its
// own, no hooks, no fsmonitor, no prompt, and no variable of the daemon's but PATH.
type gitRunner struct {
	git   string
	home  string
	env   []string
	extra [][2]string
}

func (g GitSaver) runner(home string) gitRunner {
	return gitRunner{git: cmpOr(g.Git, "git"), home: home}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (r gitRunner) with(env ...string) gitRunner {
	r.env = append(slices.Clone(r.env), env...)
	return r
}

func (r gitRunner) withConfig(key, value string) gitRunner {
	r.extra = append(slices.Clone(r.extra), [2]string{key, value})
	return r
}

func (r gitRunner) out(ctx context.Context, dir string, args ...string) (string, error) {
	args = append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "credential.helper=",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0"}, args...)
	cmd := exec.CommandContext(ctx, r.git, args...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "LANG=C", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/false", "SSH_ASKPASS=/bin/false"}, r.env...)
	if len(r.extra) > 0 {
		cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(r.extra)))
		for i, kv := range r.extra {
			cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]))
		}
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[10], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}
