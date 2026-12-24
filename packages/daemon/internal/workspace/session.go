package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

func ProvisionCheckout(ctx context.Context, run Runner, req Request, target Checkout) (Copy, error) {
	issue, err := Provision(ctx, run, req)
	if err != nil {
		return Copy{}, err
	}
	origin := ReviewOrigin{
		URL: req.Origin.URL(issue.Repo),
		credential: func() (remote, error) {
			return req.Source.open(issue.Repo, issue.Bookmark, issue.DefaultBranch)
		},
	}.Trusting(req.Origin)
	return PrepareCheckout(ctx, run, issue, origin, req.StoreLock, target, req.Log)
}

func PrepareCheckout(ctx context.Context, run Runner, issue Workspace, origin ReviewOrigin, store sync.Locker, target Checkout, log func(string)) (Copy, error) {
	copy := Copy{Workspace: issue}
	if target.Ref == "" {
		return copy, nil
	}
	review, err := openReviewObjectStore(ctx, run, issue.Dir)
	if err != nil {
		return Copy{}, err
	}
	defer review.close()
	held := &storeLock{locker: store}
	held.lock()
	defer held.unlock()
	if copy.Head, copy.Base, err = review.fetchCheckout(ctx, origin, target); err != nil {
		return Copy{}, err
	}
	copy.TargetRef = target.TargetRef()
	pins := [][2]string{{copy.TargetRef, copy.Head}}
	if copy.Base != "" {
		pins = append(pins, [2]string{"refs/legion/base/" + target.RequestID, copy.Base})
	}
	if target.CopyKey != "" {
		pins = append(pins, [2]string{"refs/remotes/legion-runtime/target/" + target.RequestID, copy.Head})
	}
	for _, pin := range pins {
		argv := slices.Concat(isolatedGit, []string{"--git-dir=" + filepath.Join(issue.Clone, ".git"), "update-ref", "--no-deref", pin[0], pin[1]})
		if _, err := RunChecked(ctx, run, argv, nil, issue.Clone); err != nil {
			return Copy{}, err
		}
	}
	held.unlock()
	if target.CopyKey == "" {
		return copy, nil
	}
	if copy.Workspace, err = provisionTaskCopy(ctx, ctx, run, issue.Dir, keyedCopyBranch(issue, target.CopyKey), copy.Head, log); err != nil {
		return Copy{}, err
	}
	return copy, nil
}

func KeyedCopy(issue Workspace, key string) (Workspace, error) {
	return taskLocation(issue, keyedCopyBranch(issue, key))
}

// keyedCopyBranch names a task copy for the key, since a copy key need not be a task slug.
func keyedCopyBranch(issue Workspace, key string) string {
	sum := sha256.Sum256([]byte(key))
	return claim.TaskBranch(strings.ToUpper(filepath.Base(issue.Dir)), "copy-"+hex.EncodeToString(sum[:16]))
}
