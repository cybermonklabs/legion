package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// virtualFetch is what a virtual provision's transfers from GitHub and its asks of the pod's cache
// share: the fetch's request, credential and deadline (FetchRequest, fetchCredential), the
// repository's URL at the origin, the default branch the provision works against and every default
// branch the clone takes (advertise), the issue's bookmark, and the cache: the repository cache
// (cache), or a git cache (gitCache), read under the provisioning token (token) into history, a
// bare repository of the default branch's commits, which hasHistory says is filled.
type virtualFetch struct {
	request       FetchRequest
	held          *fetchCredential
	deadline      time.Time
	url           string
	defaultBranch string
	defaults      []string
	bookmark      string
	cache         CacheStream
	gitCache      GitCache
	token         func() (string, error)
	history       string
	hasHistory    bool
}

// advertise reads every branch GitHub has, and from them the default branches the clone takes as
// an issue pod's checkout takes them (issueDefaults: GitHub's HEAD's first, then the recorded
// default where GitHub still has it), and the default branch the provision works against: the
// recorded one where GitHub still has it, as a checkout starts a new issue there, else GitHub's
// HEAD's, so a default branch renamed since the issue was admitted is followed as a checkout
// follows it. It answers the branches, each ref's commit.
func (f *virtualFetch) advertise(ctx context.Context, run Runner, gitDir string) (map[string]string, error) {
	head, branches, err := remoteRefs(ctx, run, f.request, gitDir, f.held, f.deadline, "refs/heads/*")
	if err != nil {
		return nil, err
	}
	defaults, err := issueDefaults(f.request.Repo, head, branches, f.defaultBranch)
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
	return branches, nil
}

// transfer runs `git fetch <args…>` into gitDir as a transfer from GitHub (transferWithRetries), in
// dir.
func (f *virtualFetch) transfer(ctx context.Context, run Runner, gitDir, dir string, args ...string) error {
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + gitDir, "fetch", "--no-tags", "--quiet"}, args)
	_, err := transferWithRetries(ctx, run, f.request, gitHubTransfer{verb: "fetch", argv: argv, dir: dir}, f.held, f.deadline)
	return err
}

// virtualHistory is what shallowHistory found on GitHub: the default branch's head, the issue
// branch's head ("" where GitHub has no such branch), and whether that branch holds no commit of its
// own, its head being a commit of the default branch (onMain), as the branch the daemon makes at
// the default branch is until its issue pushes.
type virtualHistory struct {
	head, branch string
	onMain       bool
}

// shallowHistory is step 3 of a virtual provision: the head of each default branch (advertise)
// and the issue branch's own commits, into the clone whose directory is dir, each with no blob,
// from branches, every branch GitHub has with its head. deepen gives the default branches a depth
// of one and the issue branch the history of the default branch the provision works against as
// its shallow boundary (--shallow-exclude); a clone that holds its whole history (one a checkout
// made on a kept volume) takes the same refs with neither, which would cut its history short.
//
// The issue branch's own commits are fetched first, with no tree, into scratch, a bare repository
// of their own that forkPoint reads: the clone may hold commits of the branch and of the default
// branch from an earlier provision, which no local read tells apart. A fetch against the default
// branch's history selects no commit of a branch that holds none of its own, so where that fetch
// fails and the pod's cache holds the branch's head as a commit of the default branch (heads), the
// branch is one of the default branch's commits and is fetched at depth one.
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
				return virtualHistory{}, fmt.Errorf("%w; %s does not hold the branch's head %s as a commit of %s either", fetched, f.cacheName(), history.branch, f.defaultBranch)
			case err != nil:
				return virtualHistory{}, fmt.Errorf("%w; %w", fetched, f.cacheFailure(question, err))
			case !slices.Equal(heads, []string{history.branch}):
				return virtualHistory{}, fmt.Errorf("%w; %s named %s when asked %s", fetched, f.cacheName(), strings.Join(heads, ", "), question)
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

// forkPoint is step 4 of a virtual provision: F, the commit of the default branch whose tree vwsd
// mounts as the workspace's lower layer, and "" with the reason when there is no one such commit.
// A branch GitHub does not have, or one with no commit of its own, has its own head as F (the
// default branch's head where there is no branch).
//
// Otherwise P is the parents that the branch's own commits (scratch, shallowHistory) name and that
// are not among them. One parent is F. Several are asked of the pod's cache (heads): the shallow
// boundary stops at the newest commit with a parent on the default branch, so P holds that
// commit's other parents, the branch's, as well, which the cache, answering for the default branch
// alone, says it does not hold; each is taken out and the rest asked again.
// One head is F, and more than one is no fork point: `fork point not unique`.
//
// F decides only how large the upper directory is, never what the workspace holds: jj's vws working
// copy writes diff(F, the issue's commit) over F's tree.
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
			return "", fmt.Sprintf("fork point not unique: %s names %s as the heads of %s", f.cacheName(), strings.Join(heads, ", "), strings.Join(boundary, ", ")), nil
		}
	}
	return "", fmt.Sprintf("fork point not found: %s holds none of the parents of %s's own commits", f.cacheName(), f.bookmark), nil
}

// scratchCommits is every commit scratch holds, and every parent each names, read from the commit
// objects themselves: git's own walk takes a shallow commit to have no parent at all.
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

// fetchCommit fetches commit into the clone whose directory is dir, with no blob and, under deepen,
// at depth one, unless the clone holds it already.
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

// fetchIssueRefs is step issue-refs of a virtual provision: every branch of the issue's family on
// GitHub, the issue's branch and its tasks' branches (issuePodRefspecs' wildcard, with the
// exclusions that keep LEGION-10's from LEGION-1's), with no tree, into the clone whose directory
// is dir, each remote-tracking ref of the family GitHub no longer has taken away (--prune), as an
// issue pod's checkout fetches them (fetchIssuePod). It runs before jj imports the clone's refs
// and before the workspace is registered, so neither reads a ref of a branch GitHub deleted. The
// release's read takes every origin ref's ancestry as pushed, so a task branch the clone lacks
// lists work GitHub holds as unpushed, and a ref of a branch GitHub deleted hides work it no
// longer holds.
func fetchIssueRefs(ctx context.Context, run Runner, f *virtualFetch, dir string) error {
	family := issuePodRefspecs(f.defaults[0], f.bookmark)[1:]
	return f.transfer(ctx, run, filepath.Join(dir, ".git"), dir, slices.Concat([]string{"--prune", "--filter=tree:0", f.url}, family)...)
}

// completeHistory is step commit-history of a virtual provision: every commit behind the shallow
// boundary of the clone whose directory is dir that origin's refs reach in it, with no tree and no
// blob, so the clone holds every commit those refs reach and has no .git/shallow. The work read
// walks that history in Git, and fails a shallow clone that lacks part of it (ReadWork,
// historyWhole). The trees the workspace reads came with shallowHistory's and fetchCommit's
// fetches; this adds commits alone, about 1.1 KB each (Legion's 7,464 commits of origin/main
// measured 8.0 MB). It asks for the commits those refs name, not for the refs, so no ref moves
// past what jj imported. It fetches from the provision's own remote (f.url, the request's
// GitOrigin), as every other fetch of the provision does, and names none of its own. A clone with
// no .git/shallow holds that history already.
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

// uncachedCommit is the cache's answer that it holds no commit commit: it holds the default branch
// alone.
type uncachedCommit struct{ commit string }

func (e *uncachedCommit) Error() string {
	return "the cache holds no commit " + e.commit
}

// cacheRefusal is the cache's refusal of the pod's token: the repository cache's 401, or a git
// cache's 401 or 403 (fetchFromGitCache).
type cacheRefusal struct{ err error }

func (e *cacheRefusal) Error() string { return e.err.Error() }

func (e *cacheRefusal) Unwrap() error { return e.err }

// cacheFailure is err, the pod's cache's failure to answer question, said as what happened: the
// cache refused the pod's token (*cacheRefusal), or it failed. A cache's answer that it lacks a
// commit (*uncachedCommit) is none: its callers say so themselves.
func (f *virtualFetch) cacheFailure(question string, err error) error {
	if refused := (*cacheRefusal)(nil); errors.As(err, &refused) {
		return fmt.Errorf("%s refused the pod's token when asked %s: %w", f.cacheName(), question, err)
	}
	return fmt.Errorf("%s failed when asked %s: %w", f.cacheName(), question, err)
}

// independentHeads asks the repository cache's POST /v1/independent: of commits, those no other
// of them reaches (`git merge-base --independent` over the cache's default branch). A 404 naming
// one of commits is an *uncachedCommit. An answer that refuses the token, names another repository
// (CacheRepositoryHeader) or names a head that is not one of commits is refused.
func independentHeads(ctx context.Context, stream CacheStream, commits []string) ([]string, error) {
	body, err := json.Marshal(map[string][]string{"commits": commits})
	if err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(ctx, cacheAsk)
	defer cancel()
	cache := strings.TrimSuffix(stream.URL, "/")
	ask, err := http.NewRequestWithContext(bounded, http.MethodPost, cache+"/v1/independent", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	ask.Header.Set("Authorization", "Bearer "+stream.Token)
	ask.Header.Set("Content-Type", "application/json")
	client := cacheClientFor(stream.CA)
	defer client.CloseIdleConnections()
	response, err := client.Do(ask)
	if err != nil {
		return nil, fmt.Errorf("ask the repository cache %s for the heads of %s: %w", stream.URL, strings.Join(commits, ", "), err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read the repository cache %s's heads: %w", stream.URL, err)
	}
	if response.StatusCode == http.StatusUnauthorized {
		return nil, &cacheRefusal{fmt.Errorf("POST %s/v1/independent answered %s: it is not the cache whose token this pod holds", cache, response.Status)}
	}
	if named := strings.TrimSpace(response.Header.Get(CacheRepositoryHeader)); !strings.EqualFold(named, stream.Repo.String()) {
		return nil, fmt.Errorf("the repository cache %s is the repository cache of %q, not of %s", stream.URL, named, stream.Repo)
	}
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		for _, commit := range commits {
			if strings.Contains(string(answer), commit) {
				return nil, &uncachedCommit{commit: commit}
			}
		}
		fallthrough
	default:
		return nil, fmt.Errorf("POST %s/v1/independent answered %s: %s", cache, response.Status, strings.Join(strings.Fields(string(answer)), " "))
	}
	var heads struct {
		Heads []string `json:"heads"`
	}
	if err := json.Unmarshal(answer, &heads); err != nil {
		return nil, fmt.Errorf("POST %s/v1/independent answered a body that is no list of heads: %w", cache, err)
	}
	for _, head := range heads.Heads {
		if !slices.Contains(commits, head) {
			return nil, fmt.Errorf("POST %s/v1/independent named %q, which is none of the commits it was asked about", cache, head)
		}
	}
	if len(heads.Heads) == 0 {
		return nil, fmt.Errorf("POST %s/v1/independent named no head of %s", cache, strings.Join(commits, ", "))
	}
	return heads.Heads, nil
}

// heads answers independentHeads' question of the pod's cache: the repository cache's POST
// /v1/independent, or a git cache's answer (gitCacheHeads).
func (f *virtualFetch) heads(ctx context.Context, run Runner, commits []string) ([]string, error) {
	if f.gitCache.URL == "" {
		return independentHeads(ctx, f.cache, commits)
	}
	return f.gitCacheHeads(ctx, run, commits)
}

// cacheName is how a miss names the pod's cache.
func (f *virtualFetch) cacheName() string {
	if f.gitCache.URL == "" {
		return "the repository cache"
	}
	return "the git cache"
}

// gitCacheHeads is independentHeads answered from the git cache, with git. The default branch's
// commits, with no tree and no blob, fetched once a provision into history, are every commit the
// default branch reaches and no other: a commit history lacks is an *uncachedCommit, as the
// repository cache, which holds the default branch alone, answers it; of the rest, the heads are
// `git merge-base --independent`'s. Every read of history fetches nothing it lacks
// (GIT_NO_LAZY_FETCH).
func (f *virtualFetch) gitCacheHeads(ctx context.Context, run Runner, commits []string) ([]string, error) {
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
