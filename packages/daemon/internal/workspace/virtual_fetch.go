package workspace

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
)

type virtualFetch struct {
	request       FetchRequest
	held          *fetchCredential
	deadline      time.Time
	url           string
	defaultBranch string
	defaults      []string
	format        commitid.Format
	bookmark      string
	gitCache      GitCache
	token         func() (string, error)
	history       string
	hasHistory    bool
}

func (f *virtualFetch) advertise(ctx context.Context, run Runner, gitDir string) (map[string]string, error) {
	listing, err := remoteRefs(ctx, run, f.request, gitDir, f.held, f.deadline, "refs/heads/*")
	if err != nil {
		return nil, err
	}
	defaults, err := issueDefaults(f.request.Repo, listing.Head, listing.Refs, f.defaultBranch)
	if err != nil {
		return nil, err
	}
	if len(defaults) == 0 {
		return nil, fmt.Errorf("GitHub names no default branch for %s", f.request.Repo)
	}
	if !slices.Contains(defaults, f.defaultBranch) {
		f.defaultBranch = defaults[0]
	}
	f.defaults = defaults
	// A default branch is a listed ref, and parseRemoteListing took each listed id as a full commit
	// id, so the listing has a format.
	f.format, _ = listing.Format()
	return listing.Refs, nil
}

func (f *virtualFetch) transfer(ctx context.Context, run Runner, gitDir, dir string, args ...string) error {
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir, "fetch", "--no-tags", "--quiet"}, args)
	_, err := transferWithRetries(ctx, run, f.request, gitHubTransfer{verb: "fetch", argv: argv, dir: dir}, f.held, f.deadline)
	return err
}

type virtualHistory struct {
	head, branch string
	onMain       bool
}

func shallowHistory(ctx context.Context, run Runner, f *virtualFetch, dir, scratch string, deepen bool, branches map[string]string) (virtualHistory, error) {
	gitDir := filepath.Join(dir, ".git")
	defaultRef, branchRef := "refs/heads/"+f.defaultBranch, "refs/heads/"+f.bookmark
	history := virtualHistory{head: branches[defaultRef], branch: branches[branchRef]}
	if history.head == "" {
		return virtualHistory{}, fmt.Errorf("GitHub has no branch %s of %s", f.defaultBranch, f.request.Repo)
	}
	depth, exclude := []string{"--filter=blob:none"}, []string{"--filter=blob:none"}
	if deepen {
		depth = append(depth, "--depth=1")
		exclude = append(exclude, "--shallow-exclude="+defaultRef)
	}
	defaults := []string{f.url}
	for _, branch := range f.defaults {
		defaults = append(defaults, "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
	}
	if err := f.transfer(ctx, run, gitDir, dir, slices.Concat(depth, defaults)...); err != nil {
		return virtualHistory{}, err
	}
	if history.branch == "" {
		return history, nil
	}
	history.onMain = history.branch == history.head
	if !history.onMain {
		if _, err := RunChecked(ctx, run, []string{"git", "init", "--bare", "--quiet", scratch}, isolatedGitConfig, filepath.Dir(scratch)); err != nil {
			return virtualHistory{}, err
		}
		if _, err := CacheGit(ctx, run, scratch, "config", "remote.origin.promisor", "true"); err != nil {
			return virtualHistory{}, err
		}
		if fetched := f.transfer(ctx, run, scratch, scratch, "--filter=tree:0", "--shallow-exclude="+defaultRef, f.url, "+"+branchRef+":"+branchRef); fetched != nil {
			question := "whether the branch's head " + history.branch + " is a commit of " + f.defaultBranch
			heads, err := f.heads(ctx, run, []string{history.branch})
			var uncached *uncachedCommit
			switch {
			case errors.As(err, &uncached):
				return virtualHistory{}, fmt.Errorf("%w; the git cache does not hold the branch's head %s as a commit of %s either", fetched, history.branch, f.defaultBranch)
			case err != nil:
				return virtualHistory{}, fmt.Errorf("%w; %w", fetched, f.cacheFailure(question, err))
			case !slices.Equal(heads, []string{history.branch}):
				return virtualHistory{}, fmt.Errorf("%w; the git cache named %s when asked %s", fetched, strings.Join(heads, ", "), question)
			}
			history.onMain = true
		}
	}
	branch := exclude
	if history.onMain {
		branch = depth
	}
	if err := f.transfer(ctx, run, gitDir, dir, slices.Concat(branch, []string{f.url, "+" + branchRef + ":refs/remotes/origin/" + f.bookmark})...); err != nil {
		return virtualHistory{}, err
	}
	return history, nil
}

func forkPoint(ctx context.Context, run Runner, f *virtualFetch, history virtualHistory, scratch string) (string, string, error) {
	switch {
	case history.branch == "":
		return history.head, "", nil
	case history.onMain:
		return history.branch, "", nil
	}
	own, parents, err := scratchCommits(ctx, run, scratch)
	if err != nil {
		return "", "", err
	}
	var boundary []string
	for _, parent := range parents {
		if !slices.Contains(own, parent) && !slices.Contains(boundary, parent) {
			boundary = append(boundary, parent)
		}
	}
	switch len(boundary) {
	case 0:
		return "", fmt.Sprintf("branch %s shares no commit with %s", f.bookmark, f.defaultBranch), nil
	case 1:
		return boundary[0], "", nil
	}
	for len(boundary) > 0 {
		heads, err := f.heads(ctx, run, boundary)
		var uncached *uncachedCommit
		switch {
		case errors.As(err, &uncached):
			boundary = slices.DeleteFunc(boundary, func(commit string) bool { return commit == uncached.commit })
			continue
		case err != nil:
			return "", "", f.cacheFailure("for the heads of "+strings.Join(boundary, ", "), err)
		case len(heads) == 1:
			return heads[0], "", nil
		default:
			return "", fmt.Sprintf("fork point not unique: the git cache names %s as the heads of %s", strings.Join(heads, ", "), strings.Join(boundary, ", ")), nil
		}
	}
	return "", fmt.Sprintf("fork point not found: the git cache holds none of the parents of %s's own commits", f.bookmark), nil
}

func scratchCommits(ctx context.Context, run Runner, scratch string) (own, parents []string, err error) {
	listed, err := CacheGit(ctx, run, scratch, "cat-file", "--batch-all-objects", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, nil, err
	}
	for _, line := range OutputLines(listed.Stdout) {
		if id, kind, ok := strings.Cut(line, " "); ok && kind == "commit" {
			own = append(own, id)
		}
	}
	if len(own) == 0 {
		return nil, nil, fmt.Errorf("the fork point's repository %s holds no commit of the branch", scratch)
	}
	read, err := CacheGitStdin(ctx, run, scratch, strings.Join(own, "\n")+"\n", "cat-file", "--batch")
	if err != nil {
		return nil, nil, err
	}
	rest := read.Stdout
	for range own {
		header, body, ok := strings.Cut(rest, "\n")
		fields := strings.Fields(header)
		if !ok || len(fields) != 3 || fields[1] != "commit" {
			return nil, nil, fmt.Errorf("git cat-file --batch answered %q for a commit of %s", header, scratch)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size+1 > len(body) {
			return nil, nil, fmt.Errorf("git cat-file --batch answered %q, a size %s does not hold", header, scratch)
		}
		object, _, _ := strings.Cut(body[:size], "\n\n")
		for _, line := range strings.Split(object, "\n") {
			if parent, ok := strings.CutPrefix(line, "parent "); ok {
				parents = append(parents, parent)
			}
		}
		rest = body[size+1:]
	}
	return own, parents, nil
}

func fetchCommit(ctx context.Context, run Runner, f *virtualFetch, dir, commit string, deepen bool) error {
	gitDir := filepath.Join(dir, ".git")
	probe := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir, "cat-file", "-e", commit + "^{commit}"})
	held, err := runCommand(ctx, run, probe, slices.Concat(isolatedGitConfig, []string{"GIT_NO_LAZY_FETCH=1"}), dir)
	if err := answered(probe, held, err); err != nil {
		return err
	}
	if held.ExitCode == 0 {
		return nil
	}
	args := []string{"--filter=blob:none"}
	if deepen {
		args = append(args, "--depth=1")
	}
	return f.transfer(ctx, run, gitDir, dir, append(args, f.url, commit)...)
}

func fetchIssueRefs(ctx context.Context, run Runner, f *virtualFetch, dir string) error {
	family := issuePodRefspecs(f.defaults[0], f.bookmark)[1:]
	return f.transfer(ctx, run, filepath.Join(dir, ".git"), dir, slices.Concat([]string{"--prune", "--filter=tree:0", f.url}, family)...)
}

func completeHistory(ctx context.Context, run Runner, f *virtualFetch, dir string) error {
	gitDir := filepath.Join(dir, ".git")
	if shallow, err := pathExists(filepath.Join(gitDir, "shallow")); err != nil || !shallow {
		return err
	}
	listed, err := CacheGit(ctx, run, gitDir, "for-each-ref", "--format=%(objectname)", "refs/remotes/origin/")
	if err != nil {
		return err
	}
	tips := OutputLines(listed.Stdout)
	if len(tips) == 0 {
		return fmt.Errorf("the shallow clone %s holds no ref of origin, whose history it would complete", dir)
	}
	slices.Sort(tips)
	return f.transfer(ctx, run, gitDir, dir, slices.Concat([]string{"--unshallow", "--filter=tree:0", f.url}, slices.Compact(tips))...)
}

type uncachedCommit struct{ commit string }

func (e *uncachedCommit) Error() string {
	return "the git cache's default branch does not reach " + e.commit
}

type cacheRefusal struct{ err error }

func (e *cacheRefusal) Error() string { return e.err.Error() }

func (e *cacheRefusal) Unwrap() error { return e.err }

func (f *virtualFetch) cacheFailure(question string, err error) error {
	if refused := (*cacheRefusal)(nil); errors.As(err, &refused) {
		return fmt.Errorf("the git cache refused the pod's token when asked %s: %w", question, err)
	}
	return fmt.Errorf("the git cache failed when asked %s: %w", question, err)
}

func (f *virtualFetch) heads(ctx context.Context, run Runner, commits []string) ([]string, error) {
	if !f.hasHistory {
		if _, err := RunChecked(ctx, run, []string{"git", "init", "--bare", "--quiet", f.history}, isolatedGitConfig, filepath.Dir(f.history)); err != nil {
			return nil, err
		}
		if _, err := CacheGit(ctx, run, f.history, "config", "remote.origin.promisor", "true"); err != nil {
			return nil, err
		}
		timeout, err := remaining(f.request.Clock, f.deadline, "fetch's", f.request.bound(), "the fetch from the git cache")
		if err != nil {
			return nil, err
		}
		ref := "refs/heads/" + f.defaultBranch
		if err := fetchFromGitCache(ctx, run, f.gitCache, f.token, f.history, timeout, []string{"--filter=tree:0"}, "+"+ref+":"+ref); err != nil {
			return nil, err
		}
		f.hasHistory = true
	}
	noFetch := slices.Concat(isolatedGitConfig, []string{"GIT_NO_LAZY_FETCH=1"})
	for _, commit := range commits {
		probe := slices.Concat(isolatedGit, []string{"--git-dir=" + f.history, "cat-file", "-e", commit + "^{commit}"})
		held, err := runCommand(ctx, run, probe, noFetch, f.history)
		if err := answered(probe, held, err); err != nil {
			return nil, err
		}
		if held.ExitCode != 0 {
			return nil, &uncachedCommit{commit: commit}
		}
	}
	independent := slices.Concat(isolatedGit, []string{"--git-dir=" + f.history, "merge-base", "--independent"}, commits)
	listed, err := RunChecked(ctx, run, independent, noFetch, f.history)
	if err != nil {
		return nil, err
	}
	heads := OutputLines(listed.Stdout)
	if len(heads) == 0 {
		return nil, fmt.Errorf("git merge-base --independent named no head of %s", strings.Join(commits, ", "))
	}
	return heads, nil
}
