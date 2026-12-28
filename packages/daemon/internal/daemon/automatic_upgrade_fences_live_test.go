//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

type upgradeAuditRuntime struct {
	*sandbox.Runtime
	run   *upgradeRun
	stale sync.Once
}

func (x *upgradeAuditRuntime) PodDrift(ctx context.Context, known runtime.Known) (runtime.DriftReasons, error) {
	reasons, err := x.Runtime.PodDrift(ctx, known)
	if err == nil && x.run.fixture == "ordinary" && known.Claim == x.run.implementer && len(reasons) != 0 {
		kind := "other"
		if slices.Equal(reasons.Kinds(), []runtime.DriftKind{runtime.DriftImage}) {
			kind = "image-only"
		}
		x.run.drifts.add(kind)
	}
	return reasons, err
}

func (x *upgradeAuditRuntime) ReplacePod(ctx context.Context, known runtime.Known, due func(context.Context) error) (runtime.RoundMark, error) {
	if x.run.fixture != "stale" || known.Locator == nil || known.Locator.Sandbox == nil || known.Claim != x.run.implementer {
		return x.Runtime.ReplacePod(ctx, known, due)
	}
	var mark runtime.RoundMark
	err := x.replaceWithStaleTarget(ctx, known.Locator.Sandbox.PodUID, due, func(ctx context.Context, callback func(context.Context) error) error {
		var err error
		mark, err = x.Runtime.ReplacePod(ctx, known, callback)
		return err
	})
	return mark, err
}

func (x *upgradeAuditRuntime) ReplaceIssuePod(ctx context.Context, issue, uid string, due func(context.Context) error) (runtime.RoundMark, error) {
	if x.run.fixture != "stale" || issue != x.run.issue {
		return x.Runtime.ReplaceIssuePod(ctx, issue, uid, due)
	}
	var mark runtime.RoundMark
	err := x.replaceWithStaleTarget(ctx, uid, due, func(ctx context.Context, callback func(context.Context) error) error {
		var err error
		mark, err = x.Runtime.ReplaceIssuePod(ctx, issue, uid, callback)
		return err
	})
	return mark, err
}

type upgradeStaleAttempt struct {
	newPod         upgradePod
	firstOperation int
	dueCalled      bool
	err            error
}

const upgradeStaleAttemptSpan = 5 * time.Minute

func (x *upgradeAuditRuntime) replaceWithStaleTarget(ctx context.Context, uid string, due func(context.Context) error,
	replace func(context.Context, func(context.Context) error) error) error {
	if uid != x.run.pod1.UID {
		return fmt.Errorf("stale fixture received replacement for %s instead of original UID %s", uid, x.run.pod1.UID)
	}
	var result error
	x.stale.Do(func() {
		attempt := upgradeStaleAttempt{firstOperation: x.run.kubePosition()}
		wait, cancel := context.WithTimeout(context.WithoutCancel(ctx), upgradeStaleAttemptSpan)
		defer cancel()
		attempt.newPod, attempt.err = x.recreate(wait, uid)
		if attempt.err == nil {
			attempt.err = replace(wait, func(ctx context.Context) error {
				attempt.dueCalled = true
				return due(ctx)
			})
		}
		result = attempt.err
		x.run.staleAttempt <- attempt
	})
	return result
}

func (x *upgradeAuditRuntime) recreate(ctx context.Context, uid string) (upgradePod, error) {
	pods := x.run.kube.CoreV1().Pods(roleProfileNamespace)
	old, err := pods.Get(ctx, x.run.pod1.Name, metav1.GetOptions{})
	if err != nil {
		return upgradePod{}, fmt.Errorf("read the target at the actual runtime boundary: %w", err)
	}
	owner := metav1.GetControllerOf(old)
	if owner == nil || owner.Kind != "Sandbox" || string(old.UID) != uid {
		return upgradePod{}, fmt.Errorf("before recreation, %s has UID %s and owner %v; expected %s owned by its Sandbox", old.Name, old.UID, owner, uid)
	}
	zero := int64(0)
	if err := pods.Delete(ctx, old.Name, metav1.DeleteOptions{GracePeriodSeconds: &zero, Preconditions: &metav1.Preconditions{UID: &old.UID}}); err != nil {
		return upgradePod{}, fmt.Errorf("fixture deletes original pod %s: %w", uid, err)
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		newPod, err := pods.Get(ctx, old.Name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return upgradePod{}, fmt.Errorf("read the recreated pod: %w", err)
		}
		if err == nil && newPod.UID != old.UID {
			newOwner := metav1.GetControllerOf(newPod)
			if newOwner == nil || newOwner.UID != owner.UID {
				return upgradePod{}, fmt.Errorf("new pod %s has a different Sandbox owner than %s", newPod.UID, old.UID)
			}
			if seen, ok := x.Runtime.IssuePod(x.run.issue); ok && seen == string(newPod.UID) {
				return upgradePodOf(*newPod), nil
			}
		}
		select {
		case <-ctx.Done():
			return upgradePod{}, fmt.Errorf("real runtime did not observe a new UID owned by Sandbox %s: %w", owner.UID, ctx.Err())
		case <-tick.C:
		}
	}
}

func (r *upgradeRun) requireStaleTargetStayed(s *upgradeStep) {
	ctx, cancel := context.WithTimeout(r.t.Context(), upgradeStaleAttemptSpan+2*time.Minute)
	defer cancel()
	var attempt upgradeStaleAttempt
	select {
	case <-ctx.Done():
		s.fail("the authorized replacement did not enter the real runtime with the original target: %v", ctx.Err())
	case attempt = <-r.staleAttempt:
	}
	if attempt.newPod.UID == "" {
		s.fail("the fixture could not recreate the pod at the runtime boundary: %v", attempt.err)
	}
	s.note("fixture recreated %s as %s under Sandbox %s immediately before the original UID reached the replacement", r.pod1.UID, attempt.newPod.UID, attempt.newPod.Sandbox)
	if displaced := r.roundSuspensionsSince(attempt.firstOperation, attempt.newPod.Sandbox); len(displaced) > 0 {
		s.fail("the stale replacement deleted the newer pod %s", displaced[0])
	}
	if attempt.err != nil || attempt.dueCalled {
		s.fail("the stale target reached the final lifecycle callback instead of stopping at the UID fence: callback=%t err=%v", attempt.dueCalled, attempt.err)
	}
	r.noInspection(s)
}
