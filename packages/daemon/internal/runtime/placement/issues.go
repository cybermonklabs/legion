package placement

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

func (r *Runtime) IssuePod(issue string) (string, bool) {
	found, err := r.find(issue)
	if err != nil {
		return "", false
	}
	read := true
	for _, rt := range found.runtimes[:found.n] {
		pod, ok := rt.IssuePod(issue)
		if pod != "" {
			return pod, ok
		}
		read = read && ok
	}
	return "", read
}
func (r *Runtime) IssueSandbox(issue string) (string, bool) {
	found, err := r.find(issue)
	if err != nil {
		return "", false
	}
	for _, rt := range found.runtimes[:found.n] {
		if name, ok := rt.IssueSandbox(issue); ok {
			return name, true
		}
	}
	return "", false
}
func (r *Runtime) IssuePodImage(issue string) runtime.PodImage {
	found, err := r.find(issue)
	if err != nil {
		return runtime.PodImageUnread
	}
	for _, rt := range found.runtimes[:found.n] {
		if image := rt.IssuePodImage(issue); image != runtime.PodImageUnread {
			return image
		}
	}
	return runtime.PodImageUnread
}
func (r *Runtime) IssueKeepsVolume(issue string, since time.Time) bool {
	found, err := r.find(issue)
	if err != nil {
		return false
	}
	for _, rt := range found.runtimes[:found.n] {
		if rt.IssueKeepsVolume(issue, since) {
			return true
		}
	}
	return false
}
func (r *Runtime) IssuePodContract(issue string) (sandbox.PodContract, bool) {
	found, err := r.find(issue)
	if err != nil {
		return sandbox.PodContract{}, false
	}
	for _, rt := range found.runtimes[:found.n] {
		if contract, ok := rt.IssuePodContract(issue); ok {
			return contract, true
		}
	}
	return sandbox.PodContract{}, false
}
func (r *Runtime) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	found, err := r.find(issue)
	if err != nil {
		return "", runtime.PodLack{}
	}
	for _, rt := range found.runtimes[:found.n] {
		if pod, lack := rt.PodLacks(issue, slot, role); pod != "" {
			return pod, lack
		}
	}
	return "", runtime.PodLack{}
}
func (r *Runtime) PodLacksTaskBranch(issue string) (string, bool) {
	found, err := r.find(issue)
	if err != nil {
		return "", false
	}
	for _, rt := range found.runtimes[:found.n] {
		if pod, lacks := rt.PodLacksTaskBranch(issue); pod != "" {
			return pod, lacks
		}
	}
	return "", false
}
func (r *Runtime) PlacementDrift(issue, podUID string) runtime.DriftReasons {
	found, err := r.find(issue)
	if err != nil {
		return nil
	}
	var reasons runtime.DriftReasons
	for _, rt := range found.runtimes[:found.n] {
		reasons = reasons.Union(rt.PlacementDrift(issue, podUID)...)
	}
	return reasons
}

func (r *Runtime) PodSlotsDrift(ctx context.Context, issue, podUID string) (runtime.DriftReasons, error) {
	ctx, release, err := r.take(ctx, issue)
	if err != nil {
		return nil, err
	}
	defer release()
	found, err := r.find(issue)
	if err != nil {
		return nil, err
	}
	var reasons runtime.DriftReasons
	for _, rt := range found.runtimes[:found.n] {
		more, err := rt.PodSlotsDrift(ctx, issue, podUID)
		if err != nil {
			return nil, err
		}
		reasons = reasons.Union(more...)
	}
	return reasons, nil
}
func (r *Runtime) IssuePodDrift(ctx context.Context, issue, podUID string, roles []claim.Role) (runtime.DriftReasons, error) {
	ctx, release, err := r.take(ctx, issue)
	if err != nil {
		return nil, err
	}
	defer release()
	found, err := r.find(issue)
	if err != nil {
		return nil, err
	}
	for _, rt := range found.runtimes[:found.n] {
		pod, read := rt.IssuePod(issue)
		if !read {
			return nil, errors.New("placement: the issue pod could not be read")
		}
		if pod == podUID {
			return rt.IssuePodDrift(ctx, issue, podUID, roles)
		}
	}
	return nil, runtime.ErrPodGone
}
func (r *Runtime) ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error {
	ctx, release, err := r.take(ctx, issue)
	if err != nil {
		return err
	}
	defer release()
	found, err := r.find(issue)
	if err != nil {
		return err
	}
	for _, rt := range found.runtimes[:found.n] {
		pod, read := rt.IssuePod(issue)
		if !read {
			return errors.New("placement: the issue pod could not be read")
		}
		if pod == podUID {
			return rt.ReplaceIssuePod(ctx, issue, podUID, due)
		}
	}
	return nil
}
func (r *Runtime) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error)) error {
	ctx, release, err := r.take(ctx, issue)
	if err != nil {
		return err
	}
	defer release()
	found, err := r.find(issue)
	if err != nil {
		return err
	}
	var errs []error
	for _, rt := range found.runtimes[:found.n] {
		errs = append(errs, rt.SuspendIssue(ctx, issue, tree, authorize))
	}
	return errors.Join(errs...)
}
func (r *Runtime) ReleaseIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error), writing func(context.Context) error) (bool, error) {
	ctx, release, err := r.take(ctx, issue)
	if err != nil {
		return false, err
	}
	defer release()
	found, err := r.find(issue)
	if err != nil {
		return false, err
	}
	var released bool
	var errs []error
	written := false
	once := func(ctx context.Context) error {
		if written || writing == nil {
			return nil
		}
		if err := writing(ctx); err != nil {
			return err
		}
		written = true
		return nil
	}
	for _, rt := range found.runtimes[:found.n] {
		did, err := rt.ReleaseIssue(ctx, issue, tree, authorize, once)
		released = released || did
		errs = append(errs, err)
	}
	return released, errors.Join(errs...)
}
func (r *Runtime) WorkspaceWork(ctx context.Context, issue string, role claim.Role) (runtime.WorkspaceWork, error) {
	ctx, release, err := r.take(ctx, issue)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	defer release()
	found, err := r.find(issue)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	if found.n != 1 {
		return runtime.WorkspaceWork{}, fmt.Errorf("placement: workspace read found %d Sandboxes of the issue", found.n)
	}
	selected := found.runtimes[0]
	work, err := selected.WorkspaceWork(ctx, issue, role)
	if err != nil {
		// The selected placement's refusal is kept whole; the pod and namespace say which
		// placement made it, since a role refusal names only the claim.
		pod, _ := selected.IssuePod(issue)
		return work, fmt.Errorf("placement: read %s's workspace in pod %s of namespace %s: %w", issue, pod, selected.Namespace(), err)
	}
	return work, nil
}
func (r *Runtime) PodWorkspaceWork(ctx context.Context, issue string, allHeads bool) (runtime.WorkspaceWork, error) {
	ctx, release, err := r.take(ctx, issue)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	defer release()
	found, err := r.find(issue)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	if found.n != 1 {
		return runtime.WorkspaceWork{}, fmt.Errorf("placement: pod workspace read found %d Sandboxes of the issue", found.n)
	}
	return found.runtimes[0].PodWorkspaceWork(ctx, issue, allHeads)
}
func (r *Runtime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	ctx, release, err := r.take(ctx, issue)
	if err != nil {
		return err
	}
	defer release()
	// Act target UIDs are cluster-wide. A missing target in one namespace cannot establish
	// that the same target is gone from the other namespace.
	state := runtime.ActMade
	for _, rt := range []*sandbox.Runtime{r.public, r.private} {
		if err := rt.ReadAct(ctx, issue, act, func(_ context.Context, read runtime.ActState) error {
			if read == runtime.ActNotMade || state == runtime.ActMade {
				state = read
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return decide(ctx, state)
}
