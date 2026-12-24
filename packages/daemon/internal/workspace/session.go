package workspace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const CheckoutTargetEnv = "LEGION_CHECKOUT_TARGET"

// CheckoutLaunchEnv carries the target from the Sandbox launcher to role-init.
const CheckoutLaunchEnv = "LEGION_LAUNCH_CHECKOUT"

// Checkout is resolved by the runtime, not by the workflow engine.
type Checkout struct {
	Ref, Commit, Base, CopyKey, RequestID string
}

func (c Checkout) TargetRef() string {
	return "refs/legion/target/" + c.RequestID
}

func (c Checkout) ProvisionArgs(argv []string) []string {
	if c.Ref == "" {
		return argv
	}
	argv = append(argv, "--checkout-ref", c.Ref, "--request-id", c.RequestID)
	if c.Commit != "" {
		argv = append(argv, "--checkout-commit", c.Commit)
	}
	if c.Base != "" {
		argv = append(argv, "--checkout-base", c.Base)
	}
	if c.CopyKey != "" {
		argv = append(argv, "--copy-key", c.CopyKey)
	}
	return argv
}

type Copy struct {
	Workspace
	Head, Base, TargetRef string
}

func (c Copy) Variables(git string) [][2]string {
	if c.TargetRef == "" {
		return nil
	}
	vars := [][2]string{{CheckoutTargetEnv, c.TargetRef}}
	if git == "" {
		return vars
	}
	vars = append(vars, [2]string{ReviewHeadEnv, c.Head})
	if c.Base != "" {
		vars = append(vars, [2]string{ReviewBaseEnv, c.Base})
	}
	return append(vars, [2]string{ReviewGitExecEnv, git})
}

type Runtime struct {
	Runner  Runner
	Request Request
}

func (r Runtime) Provision(ctx context.Context, target Checkout) (Copy, error) {
	req, run := r.Request, r.Runner
	issue, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		return Copy{}, err
	}
	issue.DefaultBranch = req.DefaultBranch
	if _, err := guardWorkspace(issue.Dir, issue.Clone, false); err != nil {
		return Copy{}, err
	}
	if err := os.MkdirAll(filepath.Dir(issue.Dir), 0o700); err != nil {
		return Copy{}, err
	}
	unlock, err := lockTaskCopy(ctx, issue.Dir, req.Log)
	if err != nil {
		return Copy{}, err
	}
	if req.StoreLock == nil {
		req.StoreLock = CloneLock(issue.Clone)
	}
	issue, err = r.ensureIssue(ctx, req, issue)
	unlock()
	if err != nil {
		return Copy{}, err
	}
	return r.provisionTarget(ctx, run, req, issue, target)
}

func (r Runtime) ensureIssue(ctx context.Context, req Request, issue Workspace) (Workspace, error) {
	exists, err := pathExists(issue.Dir)
	if err != nil {
		return Workspace{}, err
	}
	marked, err := HasCheckoutMarker(issue.Dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Workspace{}, err
	}
	if exists && !marked {
		return issue, nil
	}
	return Provision(ctx, r.Runner, req)
}

const sessionCopyPart = "session-"

func isSessionCopyPart(part string) bool {
	digest, ok := strings.CutPrefix(part, sessionCopyPart)
	return ok && len(digest) == sha256.Size*2 && strings.IndexFunc(digest, func(c rune) bool {
		return (c < '0' || c > '9') && (c < 'a' || c > 'f')
	}) < 0
}

func CopyLocation(issue Workspace, key string) Workspace {
	if key != "" {
		issue.Dir += fmt.Sprintf(".%s%x", sessionCopyPart, sha256.Sum256([]byte(key)))
	}
	return issue
}

func (r Runtime) provisionTarget(ctx context.Context, run Runner, req Request, issue Workspace, target Checkout) (Copy, error) {
	if target.Ref == "" {
		return Copy{Workspace: issue}, nil
	}
	origin := ReviewOrigin{
		URL: req.Origin.URL(issue.Repo),
		credential: func() (remote, error) {
			return req.Source.open(issue.Repo, issue.Bookmark, issue.DefaultBranch)
		},
	}.Trusting(req.Origin)
	return provisionTarget(ctx, run, req, issue, target, origin)
}

// Attach prepares a session in a pod that already has an issue workspace.
func Attach(ctx context.Context, run Runner, dir, gitBase string, target Checkout, log func(string)) (Copy, error) {
	issue, err := layoutWorkspace(dir)
	if err != nil {
		return Copy{}, err
	}
	var origin GitOrigin
	if gitBase != "" {
		if origin.Base, err = ParseGitBaseURL(gitBase); err != nil {
			return Copy{}, err
		}
		origin.CAFile, _ = keptOriginCA(issue.Clone)
	}
	req := Request{Log: log, StoreLock: CloneLock(issue.Clone)}
	return provisionTarget(ctx, run, req, issue, target, OriginWithHelper(origin.URL(issue.Repo)).Trusting(origin))
}

func provisionTarget(ctx context.Context, run Runner, req Request, issue Workspace, target Checkout, origin ReviewOrigin) (Copy, error) {
	copy := Copy{Workspace: CopyLocation(issue, target.CopyKey)}
	if target.Ref == "" {
		return copy, nil
	}
	if _, err := guardWorkspace(copy.Dir, copy.Clone, false); err != nil {
		return Copy{}, err
	}
	if pinned, ok, err := pinnedTarget(ctx, run, copy, target); err != nil || ok {
		return pinned, err
	}
	cred, err := origin.credential()
	if err != nil {
		return Copy{}, err
	}
	defer func() { _ = cred.remove() }()
	store, err := openReviewObjectStore(ctx, run, issue.Dir)
	if err != nil {
		return Copy{}, err
	}
	defer store.close()
	tips, err := cloneTips(ctx, run, issue.Clone, store.isID)
	if err != nil {
		return Copy{}, err
	}

	copy.Head, err = store.fetchCheckoutRef(ctx, origin, cred, target.Ref, target.Commit, tips)
	if err != nil {
		return Copy{}, err
	}
	if target.Base != "" {
		baseCommit := ""
		if store.isID(target.Base) {
			baseCommit = target.Base
		}
		copy.Base, err = store.fetchCheckoutRef(ctx, origin, cred, target.Base, baseCommit, append(tips, copy.Head))
		if err != nil {
			return Copy{}, err
		}
	}

	if target.CopyKey != "" {
		unlock, err := lockTaskCopy(ctx, copy.Dir, req.Log)
		if err != nil {
			return Copy{}, err
		}
		defer unlock()
	}
	if lock, ok := req.StoreLock.(*CloneLocker); ok {
		if err := lock.LockContext(ctx); err != nil {
			return Copy{}, err
		}
	} else {
		req.StoreLock.Lock()
	}
	locked := &storeLock{locker: req.StoreLock, held: true}
	defer locked.unlock()
	copy.TargetRef = target.TargetRef()
	pin := func(ref, revision string) error {
		argv := slices.Concat(isolatedGit, []string{"--git-dir=" + filepath.Join(issue.Clone, ".git"), "update-ref", "--no-deref", ref, revision})
		_, err := RunChecked(ctx, run, argv, nil, issue.Clone)
		return err
	}
	if err := pin(copy.TargetRef, copy.Head); err != nil {
		return Copy{}, err
	}
	if copy.Base != "" {
		if err := pin("refs/legion/base/"+target.RequestID, copy.Base); err != nil {
			return Copy{}, err
		}
	}
	if target.CopyKey == "" {
		return copy, nil
	}
	exists, err := pathExists(copy.Dir)
	if err != nil {
		return Copy{}, err
	}
	if err := clearStaleAside(copy.Dir, nil); err != nil {
		return Copy{}, err
	}
	checkout, reset, err := prepareCheckoutMarker(ctx, run, copy.Workspace, exists, nil)
	if err != nil {
		return Copy{}, err
	}
	if !checkout {
		return copy, nil
	}
	if err := pin("refs/remotes/legion-runtime/target/"+target.RequestID, copy.Head); err != nil {
		return Copy{}, err
	}
	if _, err := runCheckedOnClone(ctx, run, issue.Clone, "git", "import"); err != nil {
		return Copy{}, err
	}
	if err := registerWorkspace(ctx, run, copy.Workspace, copy.Head, nil); err != nil {
		return Copy{}, err
	}
	if err := lockGitWorktree(copy.Clone, copy.Dir); err != nil {
		return Copy{}, err
	}
	locked.unlock()
	if reset {
		if err := deleteResetAside(copy.Dir, nil); err != nil {
			return Copy{}, err
		}
	}
	if err := finishCheckout(ctx, run, copy.Workspace, req.checkoutBound(), req.checkoutPlace); err != nil {
		return Copy{}, err
	}
	return copy, nil
}

func pinnedTarget(ctx context.Context, run Runner, copy Copy, target Checkout) (Copy, bool, error) {
	base := "refs/legion/base/" + target.RequestID
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + filepath.Join(copy.Clone, ".git"), "for-each-ref", "--format=%(refname) %(objectname)", target.TargetRef(), base})
	listed, err := RunChecked(ctx, run, argv, nil, copy.Clone)
	if err != nil {
		return Copy{}, false, fmt.Errorf("read the request's pinned checkout: %w", err)
	}
	pins := map[string]string{}
	for _, line := range nonEmptyLines(listed.Stdout) {
		if ref, id, ok := strings.Cut(line, " "); ok {
			pins[ref] = id
		}
	}
	copy.TargetRef, copy.Head, copy.Base = target.TargetRef(), pins[target.TargetRef()], pins[base]
	switch {
	case copy.Head == "" || (target.Commit != "" && copy.Head != target.Commit):
		return Copy{}, false, nil
	case target.Base != "" && (copy.Base == "" || (commitid.Valid(target.Base) && copy.Base != target.Base)):
		return Copy{}, false, nil
	case target.Base == "":
		copy.Base = ""
	}
	if target.CopyKey != "" {
		exists, err := pathExists(copy.Dir)
		if err != nil || !exists {
			return Copy{}, false, err
		}
		if marked, err := HasCheckoutMarker(copy.Dir); err != nil || marked {
			return Copy{}, false, err
		}
	}
	return copy, true, nil
}

func cloneTips(ctx context.Context, run Runner, clone string, isID func(string) bool) ([]string, error) {
	argv := slices.Concat(isolatedGit, []string{"--git-dir=" + filepath.Join(clone, ".git"), "for-each-ref", "--format=%(objectname)", "refs/remotes/", "refs/heads/", "refs/legion/"})
	listed, err := RunChecked(ctx, run, argv, nil, clone)
	if err != nil {
		return nil, fmt.Errorf("read the clone's tips: %w", err)
	}
	var tips []string
	for _, line := range nonEmptyLines(listed.Stdout) {
		if isID(line) && !slices.Contains(tips, line) {
			tips = append(tips, line)
		}
	}
	return tips, nil
}

func (store *reviewObjectStore) fetchCheckoutRef(ctx context.Context, origin ReviewOrigin, cred remote, ref, commit string, tips []string) (string, error) {
	if !strings.HasPrefix(ref, "refs/") && ref != "HEAD" && !store.isID(ref) {
		ref = "refs/heads/" + ref
	}
	if ref != "HEAD" && !store.isID(ref) {
		if _, err := store.gitOK(ctx, store.objects, "", "check-ref-format", ref); err != nil {
			return "", fmt.Errorf("%w: invalid ref %q", runtime.ErrCheckoutMismatch, ref)
		}
	}
	if commit != "" && !store.isID(commit) {
		return "", fmt.Errorf("%w: checkout needs a full commit ID", runtime.ErrCheckoutMismatch)
	}
	args := slices.Concat(reviewGit, []string{"--git-dir=" + store.metadata, "fetch", "--quiet", "--no-tags", "--no-auto-gc", "--recurse-submodules=no"})
	for _, tip := range tips {
		args = append(args, "--negotiation-tip="+tip)
	}
	args = append(args, origin.URL, ref)
	env := append(store.env(store.objects), cred.env...)
	result, runErr := runCommandTimeout(ctx, store.run, args, env, store.metadata, CloneTimeout)
	result.Stderr = cred.scrub(result.Stderr)
	if _, err := checkedResult(args, result, runErr); err != nil {
		if runErr == nil && !result.TimedOut && store.remoteLacks(ctx, origin, cred, ref) {
			return "", fmt.Errorf("%w: %s is not on the remote", runtime.ErrCheckoutMismatch, ref)
		}
		return "", fmt.Errorf("fetch checkout ref %s: %s", ref, cred.scrub(err.Error()))
	}
	tip, err := store.gitOK(ctx, store.objects, "", "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", err
	}
	if commit == "" {
		return strings.TrimSpace(tip.Stdout), nil
	}
	checked, err := store.gitRun(ctx, store.objects, "", "merge-base", "--is-ancestor", commit, strings.TrimSpace(tip.Stdout))
	if err != nil {
		return "", err
	}
	if checked.ExitCode != 0 {
		return "", fmt.Errorf("%w: commit %s is not reachable from %s", runtime.ErrCheckoutMismatch, commit, ref)
	}
	return commit, nil
}

func (store *reviewObjectStore) remoteLacks(ctx context.Context, origin ReviewOrigin, cred remote, ref string) bool {
	args := slices.Concat(reviewGit, []string{"--git-dir=" + store.metadata, "ls-remote", "--exit-code", origin.URL, ref})
	result, err := runCommandTimeout(ctx, store.run, args, append(store.env(store.objects), cred.env...), store.metadata, CloneTimeout)
	return err == nil && !result.TimedOut && result.ExitCode == 2
}
