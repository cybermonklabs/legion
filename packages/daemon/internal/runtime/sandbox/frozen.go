package sandbox

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// probed says that Kubernetes asks the launcher of an issue pod whether it answers.
func probed(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Spec.Containers, func(c corev1.Container) bool {
		return c.Name == runtime.IssuePodContainer && c.ReadinessProbe != nil
	})
}

// unanswered says that the launcher of an issue pod does not answer its readiness probe while its
// container runs. It reads the mark of the container, because Kubernetes marks only the pod when the
// node is silent.
func unanswered(pod *corev1.Pod) bool {
	if pod == nil || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || !probed(pod) {
		return false
	}
	status := containerStatus(pod, runtime.IssuePodContainer)
	return status != nil && !status.Ready && status.State.Running != nil
}

func frozenFrom(pod *corev1.Pod) (time.Time, bool) {
	if !unanswered(pod) {
		return time.Time{}, false
	}
	markedByKubelet := podCondition(pod, corev1.ContainersReady)
	if markedByKubelet == nil || markedByKubelet.Status != corev1.ConditionFalse ||
		!markedByKubelet.LastTransitionTime.After(containerStatus(pod, runtime.IssuePodContainer).State.Running.StartedAt.Time) {
		return time.Time{}, false
	}
	return markedByKubelet.LastTransitionTime.Add(oneWholeProbe(pod)), true
}

func oneWholeProbe(pod *corev1.Pod) time.Duration {
	for _, c := range pod.Spec.Containers {
		if c.Name == runtime.IssuePodContainer && c.ReadinessProbe != nil {
			return time.Duration(c.ReadinessProbe.PeriodSeconds+c.ReadinessProbe.TimeoutSeconds) * time.Second
		}
	}
	return 0
}

func (r *Runtime) frozen(pod *corev1.Pod) bool {
	from, stopped := frozenFrom(pod)
	return stopped && !r.now().Before(from)
}

func (r *Runtime) lookAgainAfter(wait time.Duration, token claim.Token) {
	time.AfterFunc(wait, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.observer != nil {
			r.observer.mark(token)
		}
	})
}

// DeleteIssuePod ends a pod that somebody asked the daemon to end. That is no failure of the pod, so it counts for
// nothing.
func (r *Runtime) DeleteIssuePod(ctx context.Context, issue, end string) (string, error) {
	failed := func(err error) (string, error) {
		return "", fmt.Errorf("sandbox runtime: end the pod of %s: %w", issue, err)
	}
	name, err := r.issueSandbox(issue)
	if err != nil {
		return failed(err)
	}
	release, free := r.tryLockPod(name)
	if !free {
		return failed(runtime.ErrTurnBusy)
	}
	defer release()
	if err := r.releaseHolds("end the pod of " + issue); err != nil {
		return "", err
	}
	ctx, cancel := call(ctx)
	defer cancel()
	s, err := r.readSandbox(ctx, name)
	if err != nil {
		return failed(err)
	}
	if s == nil || s.mode() == modeSuspended {
		return "", nil
	}
	pod, err := r.apiPod(ctx, name)
	if err != nil {
		return failed(err)
	}
	if !ownedBy(pod, s.UID) {
		return "", nil
	}
	if podServes(pod) {
		uid := string(pod.UID)
		if why := r.unsentReports(issue, uid, true).Keeps(uid); why != "" {
			return failed(errors.New(why))
		}
	}
	if _, err := r.suspendOver(ctx, s, pod, frozenEnd{ownEnd: ownEnd{uid: pod.UID, end: end + endedByDaemon}}, false); err != nil {
		return failed(err)
	}
	r.log.Warn("sandbox runtime: ended the pod of an issue on request", "sandbox", name, "pod", pod.UID, "node", pod.Spec.NodeName, "end", end)
	return pod.Name, nil
}

const endedByDaemon = ", so the daemon ended the pod"

type frozenEnd struct {
	ownEnd
	counted bool
}

func (e frozenEnd) annotations() map[string]*string {
	named := e.ownEnd.annotations()
	if uid := string(e.uid); e.counted {
		named[frozenPodAnnotation] = &uid
	}
	return named
}

func (e frozenEnd) meanToEnd(_ context.Context, r *Runtime, _ *sandbox) {
	r.meanToEndPod(string(e.uid), e.end)
}

// endFrozenPod records the pod before it ends it, because no later look finds a pod that was ended. A second
// record of the same pod counts nothing.
func (r *Runtime) endFrozenPod(ctx context.Context, s *sandbox, pod *corev1.Pod) (*sandbox, error) {
	silent := fmt.Errorf("the launcher of pod %s on node %s did not answer", pod.Name, pod.Spec.NodeName)
	if err := r.recordPodFailure(ctx, s, pod, runtime.PodFailure{Frozen: true}, silent); err != nil {
		return nil, fmt.Errorf("record that it did not answer: %w", err)
	}
	ended, err := r.suspendOver(ctx, s, pod,
		frozenEnd{ownEnd: ownEnd{uid: pod.UID, end: silent.Error() + endedByDaemon}, counted: r.countsPod(s)}, false)
	if err != nil {
		return nil, err
	}
	r.log.Warn("sandbox runtime: the launcher of this pod does not answer; the daemon ended the pod",
		"sandbox", s.Name, "pod", pod.UID, "node", pod.Spec.NodeName)
	return ended, nil
}

// endIfFrozen ends the pod of loc when the API server too shows it as frozen. A launch that holds the pod's turn
// ends it itself, and the next look at the pod tries again after a failure.
func (r *Runtime) endIfFrozen(ctx context.Context, loc runtime.Locator) {
	release, free := r.tryLockPod(loc.Sandbox.Name)
	if !free {
		return
	}
	go func() {
		defer release()
		_, _ = r.endOrWarn(context.WithoutCancel(ctx), r.frozen, loc)
	}()
}

func (r *Runtime) endOrWarn(ctx context.Context, lost func(*corev1.Pod) bool, loc runtime.Locator) (ended bool, err error) {
	if r.releaseHolds("end a pod whose launcher does not answer") != nil {
		return false, nil
	}
	ctx, cancel := call(ctx)
	defer cancel()
	ended, err = r.endPodThatIs(ctx, lost, loc)
	if err != nil {
		r.log.Warn("sandbox runtime: end a pod whose launcher does not answer", "sandbox", loc.Sandbox.Name, "pod", loc.Sandbox.PodUID, "error", err)
	}
	return ended, err
}

func (r *Runtime) endSilentPod(ctx context.Context, loc runtime.Locator) {
	uid := loc.Sandbox.PodUID
	if _, asked := r.asking.LoadOrStore(uid, struct{}{}); asked {
		return
	}
	go func() {
		defer r.asking.Delete(uid)
		r.endIfSilent(context.WithoutCancel(ctx), loc)
	}()
}

func (r *Runtime) endIfSilent(ctx context.Context, loc runtime.Locator) (ended bool) {
	uid, viewStood := loc.Sandbox.PodUID, r.watchView()
	heard, stop := r.launchers.Listen(uid)
	defer stop()
	if !viewStood() {
		return false
	}
	if _, silent := r.silent(ctx, uid, heard, r.answerWait); !silent || !viewStood() {
		return false
	}
	release, err := r.lockPod(ctx, loc.Sandbox.Name)
	if err != nil {
		return false
	}
	defer release()
	pod := r.storedPod(loc.Sandbox.Name)
	if !r.neverReady(pod) || string(pod.UID) != uid {
		return false
	}
	quiet, silent := r.silent(ctx, uid, heard, r.lastAnswerWait)
	if !silent {
		return false
	}
	allow, refused := r.launchers.Refuse(uid, heard, quiet)
	if !refused {
		return false
	}
	if viewStood() {
		ended, err = r.endOrWarn(ctx, r.lost, loc)
		for tries := 1; err != nil && !refusedForGood(err) && tries < silentEndTries && backoff.Sleep(ctx, backoff.Wait(r.busyBackoff, tries)) == nil; tries++ {
			ended, err = r.endOrWarn(ctx, r.lost, loc)
		}
	}
	if !ended {
		allow()
	}
	return ended
}

func (r *Runtime) watchView() (stood func() bool) {
	read := func() (failures int, stands bool) {
		sandboxes, sandboxesStand := r.sandboxFeed.state()
		pods, podsStand := r.podFeed.state()
		return sandboxes + pods, sandboxesStand && podsStand
	}
	before, stands := read()
	return func() bool {
		now, _ := read()
		return stands && now == before
	}
}

func (r *Runtime) askAfterFailedStart(ctx context.Context, sandbox string, cause error) error {
	pod := r.storedPod(sandbox)
	if !r.neverReady(pod) || errors.Is(cause, context.Canceled) {
		return cause
	}
	loc := runtime.Locator{Sandbox: &runtime.SandboxLocator{Name: sandbox, PodUID: string(pod.UID)}}
	ended := r.endIfSilent(ctx, loc)
	if !ended {
		ctx, cancel := call(ctx)
		defer cancel()
		s, err := r.readSandbox(ctx, sandbox)
		ended = err == nil && frozenPod(s, loc)
	}
	if ended {
		return fmt.Errorf("%w: %w", runtime.ErrPodFailed, cause)
	}
	return cause
}

func (r *Runtime) silent(ctx context.Context, podUID string, heard <-chan struct{}, wait time.Duration) (quiet func(*launcherconn.Session) bool, silent bool) {
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	asked := r.launchers.ReadyInPod(podUID)
	quiet = func(s *launcherconn.Session) bool {
		return slices.Contains(asked, s) || !s.ToldState()
	}
	for _, session := range asked {
		go func() {
			asking, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait)
			defer cancel()
			ask := shimwire.LauncherRefreshGitHub{ID: rand.Text()}
			_, _, err := r.launchers.RequestSession(asking, session, ask, ask.ID)
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, os.ErrDeadlineExceeded) {
				r.launchers.Lives(podUID)
			}
		}()
	}
	go func() {
		if _, err := r.launchers.AwaitOther(waiting, podUID, asked); err == nil {
			r.launchers.Lives(podUID)
		}
	}()
	select {
	case <-heard:
		return nil, false
	case <-r.launchersClosed:
		return nil, false
	case <-waiting.Done():
		return quiet, ctx.Err() == nil
	}
}

// lost says that no start needs to wait for the launcher of a pod: it is frozen, or it did not answer once
// in the time that a start has, counted from the start of its container. Only the pod's own status counts, so
// a daemon that has just started judges a pod as any other does.
func (r *Runtime) lost(pod *corev1.Pod) bool {
	if _, stopped := frozenFrom(pod); stopped {
		return r.frozen(pod)
	}
	return unanswered(pod) &&
		r.now().Sub(containerStatus(pod, runtime.IssuePodContainer).State.Running.StartedAt.Time) >= r.bootTimeout
}

// logUnprobedPods names the issue pods that an earlier release made without the readiness probe. The daemon
// cannot see that one of them is frozen, and ends none of them for it.
func (r *Runtime) logUnprobedPods() {
	var names []string
	for _, object := range r.pods.GetStore().List() {
		pod, ok := object.(*corev1.Pod)
		if ok && pod.DeletionTimestamp == nil && !terminal(pod) && specContainer(pod, runtime.IssuePodContainer) && !probed(pod) {
			names = append(names, pod.Name)
		}
	}
	if len(names) > 0 {
		slices.Sort(names)
		r.log.Info("sandbox runtime: these issue pods have no readiness probe, so the daemon does not see when one of them stops answering; each gets the probe when it is replaced",
			"pods", names)
	}
}

func (r *Runtime) neverReady(pod *corev1.Pod) bool { return r.lost(pod) && !r.frozen(pod) }

// endAfterFailedStart ends the pod that a start waited for in vain when its launcher does not answer. A
// start that was cut, for example by the stop of the daemon, did not wait in vain.
func (r *Runtime) endAfterFailedStart(ctx context.Context, loc runtime.Locator, cause error) error {
	if errors.Is(cause, context.Canceled) {
		return nil
	}
	ctx, cancel := call(context.WithoutCancel(ctx))
	defer cancel()
	_, err := r.endPodThatIs(ctx, r.frozen, loc)
	return err
}

func (r *Runtime) endPodThatIs(ctx context.Context, lost func(*corev1.Pod) bool, loc runtime.Locator) (ended bool, err error) {
	s, err := r.readSandbox(ctx, loc.Sandbox.Name)
	if err != nil || s == nil {
		return false, err
	}
	if s.mode() == modeSuspended {
		return endAskedFor(s, loc), nil
	}
	if !lost(r.storedPod(loc.Sandbox.Name)) {
		return false, nil
	}
	pod, err := r.apiPod(ctx, s.Name)
	if err != nil || !ownedBy(pod, s.UID) || string(pod.UID) != loc.Sandbox.PodUID || !lost(pod) {
		return false, err
	}
	_, err = r.endFrozenPod(ctx, s, pod)
	return err == nil, err
}

// endAskedFor says that the daemon recorded the end of the pod of loc and suspended its Sandbox over it.
func endAskedFor(s *sandbox, loc runtime.Locator) bool {
	return s.mode() == modeSuspended && endedPod(s, loc) != ""
}
