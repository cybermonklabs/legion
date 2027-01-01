package sandbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	frozenPodAnnotation      = "legion.dev/frozen-pod"
	frozenPodAtAnnotation    = "legion.dev/frozen-pod-at"
	frozenPodNodeAnnotation  = "legion.dev/frozen-pod-node"
	frozenPodAgainAnnotation = "legion.dev/frozen-pod-again"

	frozenAgainWithin = 6 * time.Hour
	frozenEndDue      = 10 * time.Minute
	launcherMissedDue = 5 * time.Minute

	deletionByPodGC        = "DeletionByPodGC"
	deletionByTaintManager = "DeletionByTaintManager"
)

var _ runtime.FrozenPodReplacer = (*Runtime)(nil)

func frozen(pod *corev1.Pod) bool {
	if !probed(pod) || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	if pod.DeletionTimestamp != nil {
		target := disruptionTargetOf(pod)
		return target != nil && target.Reason == deletionByTaintManager
	}
	ready := podCondition(pod, corev1.PodReady)
	return unanswered(pod) && ready != nil && ready.Status == corev1.ConditionFalse &&
		ready.LastTransitionTime.After(containerStatus(pod, runtime.IssuePodContainer).State.Running.StartedAt.Time)
}

func probed(pod *corev1.Pod) bool {
	return pod != nil && slices.ContainsFunc(pod.Spec.Containers, func(c corev1.Container) bool {
		return c.Name == runtime.IssuePodContainer && c.ReadinessProbe != nil
	})
}

func unanswered(pod *corev1.Pod) bool {
	if !probed(pod) || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	status := containerStatus(pod, runtime.IssuePodContainer)
	return status != nil && !status.Ready && status.State.Running != nil
}

func (r *Runtime) launcherStarting(pod *corev1.Pod) bool {
	return unanswered(pod) && r.now().Sub(containerStatus(pod, runtime.IssuePodContainer).State.Running.StartedAt.Time) < r.bootTimeout
}

func frozenPodMarked(s *sandbox, loc runtime.Locator) bool {
	return s != nil && s.Annotations[frozenPodAnnotation] == loc.Sandbox.PodUID
}

func endProved(pod *corev1.Pod) bool {
	if target := disruptionTargetOf(pod); target != nil && target.Reason == deletionByPodGC {
		return true
	}
	status := containerStatus(pod, runtime.IssuePodContainer)
	return terminal(pod) && status != nil && status.State.Terminated != nil
}

type lastSeen struct {
	seen, frozen, proved bool
	goneAt               time.Time
}

func (e lastSeen) gone() bool { return !e.goneAt.IsZero() }

func (r *Runtime) capturePodEnding(pod *corev1.Pod, gone bool) {
	end := r.podsLastSeen[pod.UID]
	end.seen, end.proved = true, end.proved || endProved(pod)
	if gone {
		now := r.now()
		maps.DeleteFunc(r.podsLastSeen, func(_ types.UID, end lastSeen) bool {
			return end.gone() && now.Sub(end.goneAt) > endReadingRecordLife
		})
		end.goneAt = now
	}
	r.podsLastSeen[pod.UID] = end
	if gone && end.proved {
		go r.frozenPodEndProved(pod.Name, string(pod.UID), end.frozen)
	}
}

func (r *Runtime) lastSeen(uid string) lastSeen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.podsLastSeen[types.UID(uid)]
}

func (r *Runtime) markPodFrozen(uid string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	end := r.podsLastSeen[types.UID(uid)]
	end.seen, end.frozen = true, true
	r.podsLastSeen[types.UID(uid)] = end
}

func (r *Runtime) frozenPodEndProved(name, uid string, marked bool) {
	if !marked {
		s, err := r.storedSandbox(name)
		if err != nil || s == nil || s.Annotations[frozenPodAnnotation] != uid {
			return
		}
	}
	for failures := 1; ; failures++ {
		s, err := r.readSandbox(r.lifetime, name)
		if err == nil {
			if s == nil || s.Annotations[frozenPodAnnotation] != uid {
				return
			}
			if _, err = r.annotate(r.lifetime, s, map[string]*string{frozenPodAnnotation: nil}); err == nil {
				r.log.Info("sandbox runtime: the end of this frozen pod is proved; its mark is off", "sandbox", name, "pod", uid)
				return
			}
		}
		if r.lifetime.Err() != nil {
			return
		}
		r.log.Warn("sandbox runtime: take off the mark of a frozen pod whose end is proved; trying again", "sandbox", name, "pod", uid, "error", err)
		if backoff.Sleep(r.lifetime, backoff.Wait(time.Second, failures)) != nil {
			return
		}
	}
}

type frozenEnd struct {
	uid, node string
	at        time.Time
	again     bool
}

func (e frozenEnd) meanToEnd(_ context.Context, r *Runtime, _ *sandbox) {
	r.meanToEndPod(e.uid, "the daemon replaced the frozen pod")
}

func (e frozenEnd) annotations() map[string]*string {
	uid, at, end := e.uid, e.at.UTC().Format(time.RFC3339), runtime.FrozenPodEnd
	annotations := map[string]*string{
		displacedAnnotation: &uid, endedPodAnnotation: &uid, endedPodEndAnnotation: &end,
		frozenPodAnnotation: &uid, frozenPodAtAnnotation: &at, frozenPodNodeAnnotation: &e.node,
	}
	if e.again {
		annotations[frozenPodAgainAnnotation] = &uid
	}
	return annotations
}

func (r *Runtime) ReplaceFrozenPod(ctx context.Context, issue, podUID string) (again *runtime.FrozenPodHolds, err error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return nil, fmt.Errorf("replace the frozen pod of %s: %w", issue, err)
	}
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("replace the frozen pod of %s: take its launch turn: %w", issue, err)
	}
	defer release()
	ctx, cancel := call(ctx)
	defer cancel()
	s, err := r.readSandbox(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("replace the frozen pod of %s: read its Sandbox: %w", issue, err)
	}
	if s == nil {
		return nil, nil
	}
	if pod := r.storedPod(name); s.mode() != modeSuspended && ownedBy(pod, s.UID) && string(pod.UID) == podUID && frozen(pod) {
		if s, err = r.endFrozenPod(ctx, issue, s, pod); err != nil {
			return nil, err
		}
	}
	if s.Annotations[frozenPodAgainAnnotation] != podUID {
		return nil, nil
	}
	holds := r.frozenPodHoldsOf(s, frozenPodAgainAnnotation)
	return &holds, nil
}

func (r *Runtime) frozenPodHoldsOf(s *sandbox, mark string) runtime.FrozenPodHolds {
	return runtime.FrozenPodHolds{Namespace: r.namespace, Sandbox: s.Name, PodUID: s.Annotations[mark],
		Node: s.Annotations[frozenPodNodeAnnotation], Mark: mark, Again: mark == frozenPodAgainAnnotation}
}

func (r *Runtime) endFrozenPod(ctx context.Context, issue string, s *sandbox, pod *corev1.Pod) (*sandbox, error) {
	before, unread := time.Parse(time.RFC3339, s.Annotations[frozenPodAtAnnotation])
	end := frozenEnd{uid: string(pod.UID), node: pod.Spec.NodeName, at: r.now(), again: unread == nil && r.now().Sub(before) < frozenAgainWithin}
	r.markPodFrozen(end.uid)
	ended, err := r.suspendOver(ctx, s, pod, end)
	if err != nil {
		return nil, fmt.Errorf("replace the frozen pod of %s: suspend its Sandbox: %w", issue, err)
	}
	r.log.Warn("sandbox runtime: the launcher of this pod does not answer; the pod is replaced",
		"issue", issue, "sandbox", s.Name, "pod", end.uid, "node", pod.Spec.NodeName, "again", end.again)
	return ended, nil
}

func (r *Runtime) endPodAfterFailedTries(ctx context.Context, issue string, s *sandbox, pod *corev1.Pod) {
	ending, cancel := call(context.WithoutCancel(ctx))
	defer cancel()
	if _, err := r.endFrozenPod(ending, issue, s, pod); err != nil {
		r.log.Warn("sandbox runtime: end a pod whose launcher does not answer; the next try ends it",
			"issue", issue, "sandbox", s.Name, "pod", pod.UID, "error", err)
	}
}

func (r *Runtime) startMissedLauncher(ctx context.Context, issue string, s *sandbox, uid types.UID, kept, taskPod bool) (waits bool) {
	pod := r.storedPod(s.Name)
	if ctx.Err() != nil || !ownedBy(pod, s.UID) || pod.UID != uid {
		return false
	}
	if unanswered(pod) {
		if !taskPod && !r.launcherStarting(pod) {
			r.endPodAfterFailedTries(ctx, issue, s, pod)
		}
		return frozen(pod)
	}
	missed, row := r.launchers.Missed(string(uid), true, r.now())
	if missed && kept && row >= launcherMissedDue {
		r.endPodAfterFailedTries(ctx, issue, s, pod)
	}
	return missed && kept
}

func (r *Runtime) LauncherMissed(ctx context.Context, loc runtime.Locator) bool {
	issue, ofIssue := loc.Claim.IssueKey()
	if name, err := r.issueSandbox(issue); !ofIssue || err != nil || name != loc.Sandbox.Name || ctx.Err() != nil {
		return false
	}
	_, pod := r.runningPod(loc)
	if pod == nil {
		return false
	}
	missed, row := r.launchers.Missed(loc.Sandbox.PodUID, !unanswered(pod), r.now())
	if missed && row >= launcherMissedDue {
		if release, free := r.tryLockPod(loc.Sandbox.Name); free {
			go func() {
				defer release()
				if s, pod := r.runningPod(loc); pod != nil {
					r.endPodAfterFailedTries(ctx, issue, s, pod)
				}
			}()
		}
	}
	return missed
}

func (r *Runtime) runningPod(loc runtime.Locator) (*sandbox, *corev1.Pod) {
	s, err := r.storedSandbox(loc.Sandbox.Name)
	if err != nil || s == nil || s.mode() == modeSuspended || frozenPodMarked(s, loc) {
		return nil, nil
	}
	pod := r.storedPod(s.Name)
	if !ownedBy(pod, s.UID) || string(pod.UID) != loc.Sandbox.PodUID || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return nil, nil
	}
	return s, pod
}

func (r *Runtime) FrozenAgainSettled(ctx context.Context, issue, podUID string) error {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return err
	}
	s, err := r.readSandbox(ctx, name)
	if err != nil || s == nil || s.Annotations[frozenPodAgainAnnotation] != podUID {
		return err
	}
	_, err = r.annotate(ctx, s, map[string]*string{frozenPodAgainAnnotation: nil})
	return err
}

func (r *Runtime) awaitFrozenPodEnd(ctx context.Context, issue string, s *sandbox) (*sandbox, error) {
	if pod := r.storedPod(s.Name); s.mode() != modeSuspended && ownedBy(pod, s.UID) && frozen(pod) {
		var err error
		if s, err = r.endFrozenPod(ctx, issue, s, pod); err != nil {
			return nil, err
		}
	}
	mark := frozenPodAnnotation
	if s.Annotations[frozenPodAgainAnnotation] != "" {
		mark = frozenPodAgainAnnotation
	}
	holds := r.frozenPodHoldsOf(s, mark)
	if holds.PodUID == "" {
		return s, nil
	}
	asked, _ := time.Parse(time.RFC3339, s.Annotations[frozenPodAtAnnotation])
	refuse := func() (*sandbox, error) {
		if r.frozenPodHolds != nil && (holds.Again || r.now().Sub(asked) >= frozenEndDue) {
			r.frozenPodHolds(issue, holds)
		}
		return nil, &holds
	}
	if holds.Again {
		return refuse()
	}
	there := func() bool {
		pod := r.storedPod(s.Name)
		return pod != nil && string(pod.UID) == holds.PodUID
	}
	left := max(asked.Add(r.bootTimeout).Sub(r.now()), 0)
	_ = r.await(ctx, left, "the end of frozen pod "+holds.PodUID, func(context.Context) (bool, error) {
		end := r.lastSeen(holds.PodUID)
		return end.gone() || !end.seen && !there(), nil
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if end := r.lastSeen(holds.PodUID); !end.gone() || !end.proved {
		holds.Gone = !there()
		return refuse()
	}
	return r.annotate(ctx, s, map[string]*string{frozenPodAnnotation: nil})
}
