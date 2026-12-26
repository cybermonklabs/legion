package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Checkout names a revision or the ref from which to resolve it.
// TaskBranch selects the path already named by task placement. CopyKey selects a separate copy for callers without a task branch.
type Checkout struct {
	Ref, Commit, Base, CopyKey, TaskBranch, RequestID string
}

func (c Checkout) hasRevision() bool { return c.Ref != "" || c.Commit != "" }

func (c Checkout) separate() bool { return c.CopyKey != "" || c.TaskBranch != "" }

const (
	TaskCheckoutRequestEnv      = "LEGION_TASK_CHECKOUT_REQUEST_ID"
	TaskCheckoutBaseEnv         = "LEGION_TASK_CHECKOUT_BASE"
	InitExitWorkspaceUnopenable = 4
	InitExitCheckoutMismatch    = 5
)

var ErrWorkspaceUnopenable = runtime.ErrWorkspaceUnopenable

type workspaceOpenError struct {
	dir string
	err error
}

func (e *workspaceOpenError) Error() string {
	return fmt.Sprintf("open workspace %s: %v", e.dir, e.err)
}
func (e *workspaceOpenError) Unwrap() error             { return e.err }
func (e *workspaceOpenError) Is(target error) bool      { return target == ErrWorkspaceUnopenable }
func (e *workspaceOpenError) WorkspaceOpenPath() string { return e.dir }

func workspaceOpenFailure(dir string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &workspaceOpenError{dir: dir, err: err}
}

// ErrWorkspaceCheckoutPending means attachment found a shared checkout before it finished.
var ErrWorkspaceCheckoutPending = errors.New("workspace checkout is pending")

// Copy carries any pins made by this call. Reopening a separate copy needs no pins.
type Copy struct {
	Workspace
	Head, Base, TargetRef string
}

func ProvisionCheckout(ctx context.Context, run Runner, req Request, target Checkout) (Copy, error) {
	if !target.separate() {
		issue, err := Location(req.StateDir, req.Repo, req.Issue)
		if err != nil {
			return Copy{}, err
		}
		issue.DefaultBranch = req.DefaultBranch
		if _, err := guardWorkspace(issue.Dir, issue.Clone, false); err != nil {
			return Copy{}, workspaceOpenFailure(issue.Dir, err)
		}
		if err := os.MkdirAll(filepath.Dir(issue.Dir), 0o700); err != nil {
			return Copy{}, workspaceOpenFailure(issue.Dir, err)
		}
		unlock, err := lockTaskCopy(ctx, issue.Dir, req.Log)
		if err != nil {
			return Copy{}, err
		}
		defer unlock()
		exists, err := pathExists(issue.Dir)
		if err != nil {
			return Copy{}, err
		}
		if !exists {
			issue, err = provision(ctx, run, req, true)
			if err != nil {
				return Copy{}, err
			}
		}
		return PrepareCheckout(ctx, run, issue, checkoutOrigin(req, issue), req.StoreLock, target, req.Log)
	}
	issue, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		return Copy{}, err
	}
	issue.DefaultBranch = req.DefaultBranch
	seed := taskCopySeed{lock: req.StoreLock, prepareClone: func() error {
		if ready, err := pathExists(filepath.Join(issue.Clone, ".jj")); err != nil || ready {
			return err
		}
		return provisionCloneOnly(ctx, run, issue, req)
	}}
	return prepareSeparateCheckout(ctx, run, issue, checkoutOrigin(req, issue), target, seed, req.Log)
}

func checkoutOrigin(req Request, issue Workspace) ReviewOrigin {
	if req.Source == nil {
		return ReviewOrigin{}
	}
	return ReviewOrigin{
		URL: req.Origin.URL(issue.Repo),
		credential: func() (remote, error) {
			return req.Source.open(issue.Repo, issue.Bookmark, issue.DefaultBranch)
		},
	}.Trusting(req.Origin)
}

func PrepareCheckout(ctx context.Context, run Runner, issue Workspace, origin ReviewOrigin, lock sync.Locker, target Checkout, log func(string)) (Copy, error) {
	if target.separate() {
		return prepareSeparateCheckout(ctx, run, issue, origin, target, taskCopySeed{lock: lock}, log)
	}
	if _, err := guardWorkspace(issue.Dir, issue.Clone, true); err != nil {
		return Copy{}, workspaceOpenFailure(issue.Dir, err)
	}
	marked, err := HasCheckoutMarker(issue.Dir)
	if err != nil {
		return Copy{}, workspaceOpenFailure(issue.Dir, err)
	}
	if marked {
		return Copy{}, workspaceOpenFailure(issue.Dir, ErrWorkspaceCheckoutPending)
	}
	_, recorded, err := Created(issue.Dir)
	if err != nil {
		return Copy{}, workspaceOpenFailure(issue.Dir, err)
	}
	if !recorded {
		return Copy{}, workspaceOpenFailure(issue.Dir, ErrWorkspaceCheckoutPending)
	}
	if underDirectory(virtualRoot, issue.Dir) {
		if err := verifyVirtualGitBackend(issue); err != nil {
			return Copy{}, workspaceOpenFailure(issue.Dir, err)
		}
	} else if _, err := exactCheckoutGitDir(ctx, run, issue); err != nil {
		return Copy{}, workspaceOpenFailure(issue.Dir, err)
	}
	copy := Copy{Workspace: issue}
	if !target.hasRevision() {
		return copy, nil
	}
	if lock == nil {
		lock = CloneLock(issue.Clone)
	}
	held := &storeLock{locker: lock}
	held.lock()
	defer held.unlock()
	if err := pinCheckout(ctx, run, issue, origin, target, &copy); err != nil {
		return Copy{}, err
	}
	return copy, nil
}

func PreparePodCheckout(ctx context.Context, run Runner, issueDir, gitBase string, target Checkout, log func(string)) (Copy, error) {
	issue, err := layoutWorkspace(issueDir)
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
	return PrepareCheckout(ctx, run, issue, OriginWithHelper(origin.URL(issue.Repo)).Trusting(origin), nil, target, log)
}

func prepareSeparateCheckout(ctx context.Context, run Runner, issue Workspace, origin ReviewOrigin, target Checkout, seed taskCopySeed, log func(string)) (Copy, error) {
	copy := Copy{Workspace: issue}
	if target.hasRevision() {
		seed.pin = func() (string, error) {
			if err := pinCheckout(ctx, run, issue, origin, target, &copy); err != nil {
				return "", err
			}
			if _, err := runCheckedOnClone(ctx, run, issue.Clone, "git", "import"); err != nil {
				return "", err
			}
			return copy.Head, nil
		}
	}
	branch := target.TaskBranch
	if branch == "" {
		branch = keyedCopyBranch(issue, target.CopyKey)
	}
	placed, err := provisionTaskCopy(ctx, ctx, run, issue.Dir, branch, log, seed)
	if err != nil {
		return Copy{}, err
	}
	copy.Workspace = placed
	return copy, nil
}

func pinCheckout(ctx context.Context, run Runner, issue Workspace, origin ReviewOrigin, target Checkout, copy *Copy) error {
	if target.RequestID == "" {
		return fmt.Errorf("pin checkout: no request ID")
	}
	located, err := layoutWorkspace(issue.Dir)
	if err != nil {
		return err
	}
	gitDir := filepath.Join(located.Clone, ".git")
	hash, err := ObjectHash(ctx, run, gitDir)
	if err != nil {
		return err
	}
	format := reviewSHA1
	if hash().Size() == reviewSHA256.bytes {
		format = reviewSHA256
	}
	review, err := openReviewObjectStore(ctx, run, issue.Dir, format)
	if err != nil {
		return err
	}
	defer review.close()
	head, base, err := review.checkoutCommits(ctx, origin, target)
	if err != nil {
		return err
	}

	ref := "refs/legion/target/" + target.RequestID
	pins := [][2]string{{ref, head}}
	if base != "" {
		pins = append(pins, [2]string{"refs/legion/base/" + target.RequestID, base})
	}
	if target.separate() {
		pins = append(pins, [2]string{"refs/remotes/legion-runtime/target/" + target.RequestID, head})
	}
	var updates strings.Builder
	for _, pin := range pins {
		if _, err := CacheGit(ctx, run, gitDir, "check-ref-format", pin[0]); err != nil {
			return fmt.Errorf("pin checkout request %q: %w", target.RequestID, err)
		}
		fmt.Fprintf(&updates, "update %s %s\n", pin[0], pin[1])
	}
	if _, err := CacheGitStdin(ctx, run, gitDir, updates.String(), "update-ref", "--no-deref", "--stdin"); err != nil {
		return err
	}
	copy.Head, copy.Base, copy.TargetRef = head, base, ref
	return nil
}

func KeyedCopy(issue Workspace, key string) (Workspace, error) {
	return TaskLocation(issue, keyedCopyBranch(issue, key))
}

func keyedCopyBranch(issue Workspace, key string) string {
	sum := sha256.Sum256([]byte(key))
	return claim.TaskBranch(strings.ToUpper(filepath.Base(issue.Dir)), "copy-"+hex.EncodeToString(sum[:16]))
}
