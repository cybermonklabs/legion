package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Checkout names a revision or the ref from which to resolve it. With a CopyKey,
// the revision seeds the copy on creation. A base, when supplied, is pinned independently.
type Checkout struct {
	Ref, Commit, Base, CopyKey, RequestID string
}

func (c Checkout) hasRevision() bool { return c.Ref != "" || c.Commit != "" }

// ErrWorkspaceCheckoutPending means attachment found a shared checkout before it finished.
var ErrWorkspaceCheckoutPending = errors.New("workspace checkout is pending")

// Copy carries any pins made by this call. Reopening a separate copy needs no pins.
type Copy struct {
	Workspace
	Head, Base, TargetRef string
}

func ProvisionCheckout(ctx context.Context, run Runner, req Request, target Checkout) (Copy, error) {
	if target.CopyKey == "" {
		issue, err := Location(req.StateDir, req.Repo, req.Issue)
		if err != nil {
			return Copy{}, err
		}
		issue.DefaultBranch = req.DefaultBranch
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
	if target.CopyKey != "" {
		return prepareSeparateCheckout(ctx, run, issue, origin, target, taskCopySeed{lock: lock}, log)
	}
	if _, err := guardWorkspace(issue.Dir, issue.Clone, true); err != nil {
		return Copy{}, err
	}
	marked, err := HasCheckoutMarker(issue.Dir)
	if err != nil {
		return Copy{}, err
	}
	if marked {
		return Copy{}, fmt.Errorf("open shared workspace %s: %w", issue.Dir, ErrWorkspaceCheckoutPending)
	}
	_, recorded, err := Created(issue.Dir)
	if err != nil {
		return Copy{}, err
	}
	if !recorded {
		return Copy{}, fmt.Errorf("open shared workspace %s: %w", issue.Dir, ErrWorkspaceCheckoutPending)
	}
	if underDirectory(virtualRoot, issue.Dir) {
		if err := verifyVirtualGitBackend(issue); err != nil {
			return Copy{}, err
		}
	} else if _, err := exactCheckoutGitDir(ctx, run, issue); err != nil {
		return Copy{}, err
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
	placed, err := provisionTaskCopy(ctx, ctx, run, issue.Dir, keyedCopyBranch(issue, target.CopyKey), log, &seed)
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
	if target.CopyKey != "" {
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
