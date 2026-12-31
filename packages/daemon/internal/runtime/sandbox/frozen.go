package sandbox

import (
	"context"
	"fmt"
	"maps"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	frozenPodAnnotation     = "legion.dev/frozen-pod"
	frozenPodAtAnnotation   = "legion.dev/frozen-pod-at"
	frozenPodHeldAnnotation = "legion.dev/frozen-pod-held"

	frozenAgainWithin = 6 * time.Hour
	frozenPodEnd      = "Frozen: the launcher of the pod no longer answered the readiness probe of its node, and the daemon replaced the pod"

	deletionByPodGC = "DeletionByPodGC"
)

var _ runtime.FrozenPodReplacer = (*Runtime)(nil)

func frozen(pod *corev1.Pod) bool {
	if pod == nil || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return false
	}
	probed := false
	for i := range pod.Spec.Containers {
		c := &pod.Spec.Containers[i]
		probed = probed || c.Name == runtime.IssuePodContainer && c.ReadinessProbe != nil
	}
	ready, status := podCondition(pod, corev1.PodReady), containerStatus(pod, runtime.IssuePodContainer)
	return probed && ready != nil && ready.Status == corev1.ConditionFalse &&
		status != nil && !status.Ready && status.State.Running != nil &&
		ready.LastTransitionTime.After(status.State.Running.StartedAt.Time)
}

func endProved(pod *corev1.Pod) bool {
	if target := disruptionTargetOf(pod); target != nil && target.Reason == deletionByPodGC {
		return true
	}
	status := containerStatus(pod, runtime.IssuePodContainer)
	return terminal(pod) && status != nil && status.State.Terminated != nil
}

type podEnding struct {
	at           time.Time
	proved, gone bool
}

func (r *Runtime) capturePodEnding(pod *corev1.Pod, gone bool) {
	proved := endProved(pod)
	if !proved && !gone {
		return
	}
	now := r.now()
	maps.DeleteFunc(r.podEndings, func(_ types.UID, end podEnding) bool { return now.Sub(end.at) > endReadingRecordLife })
	r.podEndings[pod.UID] = podEnding{at: now, proved: proved || r.podEndings[pod.UID].proved, gone: gone}
}

func (r *Runtime) podEnding(uid types.UID) podEnding {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.podEndings[uid]
}

type frozenEnd struct {
	uid   types.UID
	at    time.Time
	again bool
}

func (e frozenEnd) meanToEnd(_ context.Context, r *Runtime, _ *sandbox) {
	r.meanToEndPod(string(e.uid), "the daemon replaced the frozen pod")
}

func (e frozenEnd) annotations() map[string]*string {
	uid, at, end := string(e.uid), e.at.UTC().Format(time.RFC3339), frozenPodEnd
	annotations := map[string]*string{
		displacedAnnotation: &uid, endedPodAnnotation: &uid, endedPodEndAnnotation: &end,
		frozenPodAnnotation: &uid, frozenPodAtAnnotation: &at,
	}
	if e.again {
		annotations[frozenPodHeldAnnotation] = &uid
	}
	return annotations
}

func (r *Runtime) FrozenPod(issue string) (podUID string, held bool, err error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return "", false, err
	}
	s, err := r.storedSandbox(name)
	if err != nil || s == nil {
		return "", false, err
	}
	return s.Annotations[frozenPodAnnotation], s.Annotations[frozenPodHeldAnnotation] != "", nil
}

func (r *Runtime) ReplaceFrozenPod(ctx context.Context, issue, podUID string) (again bool, err error) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return false, fmt.Errorf("replace the frozen pod of %s: %w", issue, err)
	}
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return false, fmt.Errorf("replace the frozen pod of %s: take its launch turn: %w", issue, err)
	}
	defer release()
	s, err := r.readSandbox(ctx, name)
	if err != nil {
		return false, fmt.Errorf("replace the frozen pod of %s: read its Sandbox: %w", issue, err)
	}
	if s == nil {
		return false, nil
	}
	uid := types.UID(podUID)
	suspended := false
	if s.Annotations[frozenPodAnnotation] != podUID {
		pod := r.storedPod(name)
		if !ownedBy(pod, s.UID) || pod.UID != uid || s.mode() == modeSuspended || !frozen(pod) {
			return false, nil
		}
		before, unread := time.Parse(time.RFC3339, s.Annotations[frozenPodAtAnnotation])
		end := frozenEnd{uid: uid, at: r.now(), again: unread == nil && r.now().Sub(before) < frozenAgainWithin}
		if s, err = r.suspendOver(ctx, s, pod, end); err != nil {
			return false, fmt.Errorf("replace the frozen pod of %s: suspend its Sandbox: %w", issue, err)
		}
		suspended = true
		r.log.Warn("sandbox runtime: the launcher of this pod no longer answers its readiness probe; the pod is replaced",
			"issue", issue, "sandbox", name, "pod", podUID, "again", end.again)
	}
	again = s.Annotations[frozenPodHeldAnnotation] == podUID
	seen, err := r.awaitPodGone(ctx, s, false)
	if err != nil {
		if ctx.Err() == nil && ownedBy(r.storedPod(name), s.UID) {
			err = r.frozenUnproved(s, podUID, false)
		}
		return again, fmt.Errorf("replace the frozen pod of %s: %w", issue, err)
	}
	if suspended || seen[uid] {
		told := func(context.Context) (bool, error) { return r.podEnding(uid).gone, nil }
		if err := r.await(ctx, r.bootTimeout, "the last state of pod "+podUID, told); err != nil {
			return again, fmt.Errorf("replace the frozen pod of %s: %w", issue, err)
		}
	}
	if !r.podEnding(uid).proved {
		return again, fmt.Errorf("replace the frozen pod of %s: %w", issue, r.frozenUnproved(s, podUID, true))
	}
	if _, err := r.annotate(ctx, s, map[string]*string{frozenPodAnnotation: nil}); err != nil {
		return again, fmt.Errorf("replace the frozen pod of %s: take off its mark: %w", issue, err)
	}
	return again, nil
}

func (r *Runtime) frozenUnproved(s *sandbox, podUID string, gone bool) error {
	return &runtime.FrozenPodUnproved{Namespace: r.namespace, Sandbox: s.Name, PodUID: podUID, Gone: gone, Mark: frozenPodAnnotation}
}

func (r *Runtime) frozenPodHolds(s *sandbox) error {
	if uid := s.Annotations[frozenPodAnnotation]; uid != "" {
		return r.frozenUnproved(s, uid, r.storedPod(s.Name) == nil)
	}
	if uid := s.Annotations[frozenPodHeldAnnotation]; uid != "" {
		return fmt.Errorf("pod %s: %w", uid, runtime.ErrFrozenPodHeld)
	}
	return nil
}

func (r *Runtime) LetFrozenPodStart(ctx context.Context, issue string) error {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return fmt.Errorf("let the agents of %s start after its frozen pod: %w", issue, err)
	}
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return fmt.Errorf("let the agents of %s start after its frozen pod: %w", issue, err)
	}
	defer release()
	s, err := r.readSandbox(ctx, name)
	if err != nil || s == nil || s.Annotations[frozenPodHeldAnnotation] == "" {
		return err
	}
	_, err = r.annotate(ctx, s, map[string]*string{frozenPodHeldAnnotation: nil})
	return err
}
