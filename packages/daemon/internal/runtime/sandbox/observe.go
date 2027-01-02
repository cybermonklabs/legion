package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const logTailLines = 20

type view struct {
	sandbox  *sandbox
	pod      *corev1.Pod
	stranger *corev1.Pod
}

func (r *Runtime) view(name string) (view, error) {
	for _, f := range []*feed{&r.sandboxFeed, &r.podFeed} {
		if err := f.check(); err != nil {
			return view{}, err
		}
	}
	s, err := r.storedSandbox(name)
	if err != nil {
		return view{}, err
	}
	return r.viewOf(name, s), nil
}

func (r *Runtime) viewOf(name string, s *sandbox) view {
	if s == nil {
		return view{}
	}
	v := view{sandbox: s, pod: r.storedPod(name)}
	if v.pod != nil && !ownedBy(v.pod, s.UID) {
		v.stranger, v.pod = v.pod, nil
	}
	return v
}

// WaitingForClusterRoom counts current issue pods of this project that cannot be scheduled.
func (r *Runtime) WaitingForClusterRoom() (int, error) {
	if err := r.callersInStep(); err != nil {
		return 0, err
	}
	now := r.now()
	waiting := 0
	for _, obj := range r.pods.GetStore().List() {
		pod := obj.(*corev1.Pod)
		if pod.Labels[labelProject] != r.project || pod.Labels[labelIssue] == "" ||
			!r.schedulingBlock(pod).waitingForRoom(now, r.bootTimeout) {
			continue
		}
		s, err := r.storedSandbox(pod.Name)
		if err != nil {
			r.log.Warn("sandbox: skipping an unreadable Sandbox when counting pods waiting for cluster room", "pod", pod.Name, "error", err)
			continue
		}
		if r.currentIssuePod(s, pod) {
			waiting++
		}
	}
	return waiting, nil
}

func (r *Runtime) currentIssuePod(s *sandbox, pod *corev1.Pod) bool {
	return s != nil && s.DeletionTimestamp == nil && s.mode() == modeRunning && s.Labels[labelProject] == r.project &&
		s.Labels[labelIssue] != "" && s.Labels[labelProbe] == "" && s.Labels[labelCache] == "" &&
		pod.Labels[labelProject] == r.project && pod.Labels[labelIssue] == s.Labels[labelIssue] && ownedBy(pod, s.UID)
}

// FindTaskProcess looks for the process of a launch that the claim does not name. A launcher that does not
// answer proves nothing, except in a pod that the daemon ends: no process of that pod goes on, and the next
// start waits until the pod is gone. So a pod that does not answer is ended here too: nothing else looks at it.
func (r *Runtime) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	name := r.sandboxOf(token)
	s, err := r.readSandbox(ctx, name)
	if err != nil || s == nil {
		return runtime.Locator{}, false, err
	}
	pod, err := r.kube.CoreV1().Pods(r.namespace).Get(ctx, name, metav1.GetOptions{})
	if fault.Kubernetes(fault.KubePodGet, err).Class == fault.Gone {
		return runtime.Locator{}, false, nil
	}
	if err != nil {
		return runtime.Locator{}, false, err
	}
	if !ownedBy(pod, s.UID) || terminal(pod) {
		return runtime.Locator{}, false, nil
	}
	slot, _ := token.Slot()
	loc := r.locatorFor(token, claim.Role(slot), pod.UID, generation)
	state, connected := r.launchers.State(token, string(pod.UID))
	switch {
	case !connected && endAskedFor(s, loc):
		return runtime.Locator{}, false, nil
	case r.lost(pod):
		r.endIf(ctx, r.lost, loc)
		return runtime.Locator{}, false, fmt.Errorf("the launcher of %s does not answer in pod %s, and the daemon is ending the pod", token, pod.UID)
	case podLack(pod, slot, claim.Role(slot)).Any():
		return runtime.Locator{}, false, nil
	case !connected:
		if _, _, stuck := neverStarted(pod, r.now(), r.startBound(s)); stuck {
			return runtime.Locator{}, false, nil
		}
		return runtime.Locator{}, false, fmt.Errorf("the launcher of %s has not reported its process in pod %s", token, pod.UID)
	}
	if state.Child != nil && state.Child.Generation == generation || state.LastExit != nil && state.LastExit.Generation == generation {
		return loc, true, nil
	}
	return runtime.Locator{}, false, nil
}

func (r *Runtime) ReadPreparedTaskStart(ctx context.Context, loc runtime.Locator) (found, absent bool, err error) {
	if err := r.checkOwnLocator(loc); err != nil {
		return false, false, err
	}
	ctx, cancel := call(ctx)
	defer cancel()
	pod, err := r.recordedPod(ctx, loc)
	if errors.Is(err, runtime.ErrPodGone) {
		return false, true, nil
	}
	if err != nil {
		return false, false, err
	}
	running, exited, empty := r.launchers.PreparedTaskStart(loc.Claim, loc.Sandbox.PodUID, loc.Sandbox.Generation, loc.PreparedOn)
	if running || exited && !terminal(pod) {
		return true, false, nil
	}
	var preparedAt time.Time
	if loc.PreparedOn != nil {
		preparedAt = loc.PreparedOn.PreparedAt
	}
	if ended, _ := taskScopeEndedInPod(pod, loc.Sandbox.Container, preparedAt); ended {
		return false, true, nil
	}
	if empty != nil {
		stop := r.stopFrame(loc.Sandbox.Generation)
		return false, r.launchers.ProvePreparedTaskScopeEnd(ctx, empty, stop), nil
	}
	return exited, false, nil
}

// ReadLegacyTaskStart checks the issue's regular and adopted Pods for a launch saved without a Pod UID.
func (r *Runtime) ReadLegacyTaskStart(ctx context.Context, token claim.Token) (bool, error) {
	issue, ok := token.Issue()
	if !ok {
		return false, fmt.Errorf("legacy task %s does not name an issue", token)
	}
	ctx, cancel := call(ctx)
	defer cancel()
	pod, err := r.apiPod(ctx, SandboxName(token))
	if ended, _ := taskScopeEndedInPod(pod, "", time.Time{}); err != nil || !ended {
		return false, err
	}
	pods, err := r.kube.CoreV1().Pods(r.namespace).List(ctx, metav1.ListOptions{
		LabelSelector: labelProject + "=" + r.project + "," + labelIssue + "=" + labelValue(issue),
	})
	if err != nil {
		return false, err
	}
	for i := range pods.Items {
		if ended, _ := taskScopeEndedInPod(&pods.Items[i], "", time.Time{}); !ended {
			return false, nil
		}
	}
	return true, nil
}

func (r *Runtime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	if err := r.checkOwnLocator(loc); err != nil {
		return runtime.Observation{}, err
	}
	return r.evaluate(ctx, loc), nil
}

func (r *Runtime) evaluate(ctx context.Context, loc runtime.Locator) runtime.Observation {
	uncertain := func(format string, args ...any) runtime.Observation {
		return runtime.Observation{Locator: loc, Kind: runtime.Uncertain, At: r.now(), Detail: fmt.Sprintf(format, args...)}
	}
	name := loc.Sandbox.Name
	v, err := r.view(name)
	if err != nil {
		return uncertain("%v", err)
	}
	obs := r.verdict(ctx, loc, v)
	stranded := false
	if ends(obs) && !names(v.sandbox, loc) {
		held, heldAt := r.strandedPod(name)
		current, err := r.readSandbox(ctx, name)
		if err != nil {
			return uncertain("the stores report %s (%s); reading sandbox %s to learn whether the daemon replaced pod %s failed: %v",
				obs.Kind, obs.Detail, name, loc.Sandbox.PodUID, err)
		}
		switch {
		case names(current, loc), frozenPod(current, loc), obs.PodEnd == "" && endedPod(current, loc) != "":
			v = r.viewOf(name, current)
			obs = r.verdict(ctx, loc, v)
		case current == nil:
			if now, nowAt := r.strandedPod(name); nowAt != heldAt {
				return uncertain("the stores report %s (%s); the API server holds no sandbox %s, but the daemon's record of the pods its sandbox replacements displaced moved while that read was out (pod %q held for it before, %q now), so whether the daemon replaced pod %s is read again",
					obs.Kind, obs.Detail, name, held, now, loc.Sandbox.PodUID)
			}
			stranded = held != "" && held == loc.Sandbox.PodUID
		}
	}
	if stranded || displaced(v, loc, obs) {
		obs.Displaced = true
		obs.Detail += fmt.Sprintf("; the daemon replaced pod %s to launch another role there", loc.Sandbox.PodUID)
	}
	if endsProcess(obs.Kind) {
		if end, ok := r.endReadingOf(loc.Sandbox.PodUID); ok {
			if end.words == deletedByAnother && strings.HasSuffix(endedPod(v.sandbox, loc), endedByDaemon) {
				end.reading, end.words = runtime.PodEndOurs, "the daemon ended the pod before its last restart"
			}
			if end.reading != "" {
				obs.EndReading = end.reading
				obs.Detail += "; " + end.detail()
			}
			if obs.Cause.Kind == "" {
				obs.Cause = end.death
			}
		}
	}
	if obs.running {
		r.observeDispatchToken(loc, obs.dispatchToken)
	}
	return obs.Observation
}

func (r *Runtime) readSandbox(ctx context.Context, name string) (*sandbox, error) {
	u, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeSandbox(u)
}

type observation struct {
	runtime.Observation
	initFailed             bool
	running, dispatchToken bool
}

func ends(obs observation) bool {
	return endsProcess(obs.Kind) && !obs.initFailed
}

func endsProcess(kind runtime.ObservationKind) bool {
	return kind == runtime.Gone || kind == runtime.NotRecordedProcess
}

func names(s *sandbox, loc runtime.Locator) bool {
	if s == nil {
		return false
	}
	named, ok := s.Annotations[displacedAnnotation]
	return ok && named == loc.Sandbox.PodUID
}

func endedPod(s *sandbox, loc runtime.Locator) string {
	if s == nil || s.Annotations[endedPodAnnotation] != loc.Sandbox.PodUID {
		return ""
	}
	return s.Annotations[endedPodEndAnnotation]
}

func withEndedPod(obs observation, s *sandbox, loc runtime.Locator) observation {
	if end := endedPod(s, loc); end != "" {
		obs.PodEnd = end
		obs.Detail += fmt.Sprintf("; pod %s had ended before a launch replaced it: %s", loc.Sandbox.PodUID, end)
	}
	return withFrozenPod(obs, s, loc)
}

func frozenPod(s *sandbox, loc runtime.Locator) bool {
	return s != nil && s.Annotations[frozenPodAnnotation] == loc.Sandbox.PodUID
}

func withFrozenPod(obs observation, s *sandbox, loc runtime.Locator) observation {
	if frozenPod(s, loc) {
		obs.Cause.Kind = runtime.DeathPodFroze
	}
	return obs
}

func displaced(v view, loc runtime.Locator, obs observation) bool {
	if !ends(obs) || !names(v.sandbox, loc) {
		return false
	}
	return v.pod == nil || string(v.pod.UID) != loc.Sandbox.PodUID || v.pod.DeletionTimestamp != nil
}

func (r *Runtime) verdict(ctx context.Context, loc runtime.Locator, v view) observation {
	observe := func(kind runtime.ObservationKind, format string, args ...any) observation {
		return observation{Observation: runtime.Observation{Locator: loc, Kind: kind, At: r.now(), Detail: fmt.Sprintf(format, args...)}}
	}
	name, container := loc.Sandbox.Name, loc.Sandbox.Container
	slot, _ := loc.Claim.Slot()
	role := claim.Role(slot)
	switch {
	case v.sandbox == nil:
		return observe(runtime.Gone, "sandbox %s/%s is absent", r.namespace, name)
	case v.pod == nil:
		return withEndedPod(observe(runtime.Gone, "%s", podAbsent(v)), v.sandbox, loc)
	case string(v.pod.UID) != loc.Sandbox.PodUID:
		return withEndedPod(observe(runtime.NotRecordedProcess, "pod %s is uid %s, not the recorded pod UID %s", name, v.pod.UID, loc.Sandbox.PodUID), v.sandbox, loc)
	}
	pod := v.pod
	initName, initExit := failedInit(pod)
	if terminal(pod) || initExit != nil {
		detail, ranOutOfMemory := r.ended(ctx, v, container, role, initName, initExit)
		ended := observe(runtime.Gone, "%s", detail)
		ended.initFailed = initExit != nil && pod.DeletionTimestamp == nil
		ended.markOutOfMemory(pod, ranOutOfMemory)
		ended.PodEnd = runtime.PodEnd(pod.Status.Reason, pod.Status.Message)
		return withFrozenPod(ended, v.sandbox, loc)
	}
	if endAskedFor(v.sandbox, loc) {
		return withEndedPod(observe(runtime.Gone, "the daemon asked for the end of pod %s (uid %s)", name, pod.UID), v.sandbox, loc)
	}
	if from, stopped := frozenFrom(pod); stopped && r.now().Before(from) {
		r.lookAgainAfter(from.Sub(r.now()), loc.Claim)
	} else if stopped {
		r.endIf(ctx, r.frozen, loc)
		return observe(runtime.Uncertain, "the launcher of pod %s (uid %s) no longer answers, and the daemon is ending the pod", name, pod.UID)
	}
	if blocked := r.keptPodBlocked(pod); blocked != "" {
		return observe(runtime.Uncertain, "%s", blocked)
	}
	if r.currentIssuePod(v.sandbox, pod) {
		if block := r.schedulingBlock(pod); block.waitingForRoom(r.now(), r.bootTimeout) {
			return observe(runtime.Uncertain, "%s", block.roomDetail(pod))
		}
	}
	if scheduled := podCondition(pod, corev1.PodScheduled); pod.Status.Phase == corev1.PodPending && pod.Spec.NodeName == "" &&
		scheduled != nil && scheduled.Status == corev1.ConditionFalse {
		if unscheduled := r.now().Sub(scheduledSince(pod, scheduled)); unscheduled > r.bootTimeout {
			return observe(runtime.Gone, "pod %s (uid %s) unscheduled for %s, past the boot timeout %s (PodScheduled=False %s: %s); events: %s",
				name, pod.UID, unscheduled.Round(time.Second), r.bootTimeout, scheduled.Reason, scheduled.Message, r.events(ctx, pod))
		}
	}
	if ready := v.sandbox.condition(conditionReady); ready != nil &&
		(ready.Reason == reasonMultiplePods || ready.Reason == reasonReconcilerError) {
		return observe(runtime.Uncertain, "sandbox %s Ready=%s %s: %s (pod uid %s)", name, ready.Status, ready.Reason, ready.Message, pod.UID)
	}
	switch pod.Status.Phase {
	case corev1.PodPending, "", corev1.PodRunning:
	default:
		return observe(runtime.Uncertain, "pod %s (uid %s) phase %s", name, pod.UID, pod.Status.Phase)
	}
	if moved := r.movedInPod(pod, role); len(moved) > 0 {
		return observe(runtime.StaleAddress, "pod %s (uid %s) holds addresses a pod launched now is not handed: %s", name, pod.UID, describeMoved(moved))
	}
	if pod.Status.Phase != corev1.PodRunning {
		return observe(runtime.Alive, "pod %s (uid %s) %s", name, pod.UID, phaseOf(pod))
	}
	status := containerStatus(pod, container)
	if status == nil {
		return observe(runtime.Uncertain, "pod %s (uid %s) Running has no status for container %s", name, pod.UID, container)
	}
	state, connected := r.launchers.State(loc.Claim, loc.Sandbox.PodUID)
	exited := exitedGeneration(state, loc.Sandbox.Generation)
	if connected && !exited && state.Child != nil && state.Child.Generation == loc.Sandbox.Generation {
		moved, carried, err := r.movedEnvironment(v.sandbox, pod, role, loc.Sandbox.Generation)
		var obs observation
		switch {
		case err != nil:
			obs = observe(runtime.StaleAddress, "pod %s (uid %s) role %s runs generation %d, whose addresses cannot be compared: %v",
				name, pod.UID, role, state.Child.Generation, err)
		case len(moved) > 0:
			obs = observe(runtime.StaleAddress, "pod %s (uid %s) role %s runs generation %d, started with addresses a generation started now is not handed: %s",
				name, pod.UID, role, state.Child.Generation, describeMoved(moved))
			obs.AfterTurn = waitsForTurn(moved)
		default:
			obs = observe(runtime.Alive, "pod %s (uid %s) role %s runs generation %d", name, pod.UID, role, state.Child.Generation)
		}
		obs.running, obs.dispatchToken = true, carried
		return obs
	}
	if ended := status.State.Terminated; ended != nil {
		gone := observe(runtime.Gone, "pod %s (uid %s) container %s terminated (%s, exit code %d); last lines of %s:\n%s",
			name, pod.UID, container, ended.Reason, ended.ExitCode, role, r.roleLog(ctx, name, container, role, builtRoles(pod.Spec)))
		gone.markOutOfMemory(pod, outOfMemory(container, ended))
		return gone
	}
	if !connected {
		return observe(runtime.Uncertain, "pod %s (uid %s) role %s's launcher is disconnected%s", name, pod.UID, role, containerRestarts(status))
	}
	switch {
	case state.Child != nil && state.Child.Generation != loc.Sandbox.Generation:
		return observe(runtime.NotRecordedProcess, "pod %s (uid %s) role %s runs generation %d, not the recorded %d",
			name, pod.UID, role, state.Child.Generation, loc.Sandbox.Generation)
	case exited && state.LastExit.Code == shimwire.LauncherExitMissingCheckout:
		ended := observe(runtime.Gone, "pod %s (uid %s) role %s could not prepare the requested checkout for generation %d",
			name, pod.UID, role, loc.Sandbox.Generation)
		ended.Cause.Kind = runtime.DeathMissingCheckout
		return ended
	case exited && state.LastExit.Code == shimwire.LauncherExitSetupFailed:
		return observe(runtime.Gone, "pod %s (uid %s) role %s reports generation %d failed to prepare the role before its agent started; last lines of %s:\n%s",
			name, pod.UID, role, state.LastExit.Generation, role, r.roleLog(ctx, name, container, role, builtRoles(pod.Spec)))
	case exited:
		gone := observe(runtime.Gone, "pod %s (uid %s) role %s reports generation %d exited (code %d, signal %s)",
			name, pod.UID, role, state.LastExit.Generation, state.LastExit.Code, state.LastExit.Signal)
		if !state.LastExit.ScopeEnded || state.Child != nil {
			gone.Detail += ". The launcher has not confirmed that the process scope ended"
		}
		return gone
	case state.LastExit != nil:
		return observe(runtime.NotRecordedProcess, "pod %s (uid %s) role %s last exited generation %d, not the recorded %d",
			name, pod.UID, role, state.LastExit.Generation, loc.Sandbox.Generation)
	default:
		gone := observe(runtime.Gone, "pod %s (uid %s) role %s's launcher reports no child%s", name, pod.UID, role, containerRestarts(status))
		gone.markOutOfMemory(pod, outOfMemory(container, status.LastTerminationState.Terminated))
		return gone
	}
}

func containerRestarts(status *corev1.ContainerStatus) string {
	var detail strings.Builder
	if waiting := status.State.Waiting; waiting != nil {
		fmt.Fprintf(&detail, "; container %s waiting (%s", status.Name, waiting.Reason)
		if waiting.Message != "" {
			fmt.Fprintf(&detail, ": %s", waiting.Message)
		}
		detail.WriteString(")")
	}
	if last := status.LastTerminationState.Terminated; last != nil {
		fmt.Fprintf(&detail, "; container %s restarted %d times, its last instance terminated (%s, exit code %d", status.Name, status.RestartCount, last.Reason, last.ExitCode)
		if !last.FinishedAt.IsZero() {
			fmt.Fprintf(&detail, " at %s", last.FinishedAt.UTC().Format(time.RFC3339))
		}
		detail.WriteString(")")
	}
	return detail.String()
}

func podAbsent(v view) string {
	s := v.sandbox
	detail := fmt.Sprintf("no pod of sandbox %s (operatingMode %s", s.Name, s.mode())
	if suspended := s.condition(conditionSuspended); suspended != nil {
		detail += fmt.Sprintf("; Suspended=%s %s", suspended.Status, suspended.Reason)
	}
	detail += ")"
	if v.stranger != nil {
		detail += fmt.Sprintf("; pod %s (uid %s) holds the name but is not controller-owned by the sandbox (uid %s)",
			v.stranger.Name, v.stranger.UID, s.UID)
	}
	return detail
}

func (r *Runtime) ended(ctx context.Context, v view, container string, role claim.Role, initName string, initExit *corev1.ContainerStateTerminated) (string, bool) {
	pod := v.pod
	kind, state := "container", initExit
	if initExit != nil {
		kind, container = "init container", initName
	} else if _, earlier := movedLayout(pod); earlier {
		container = string(role)
	}
	if state == nil {
		if status := containerStatus(pod, container); status != nil {
			state = status.State.Terminated
		}
	}
	var detail strings.Builder

	fmt.Fprintf(&detail, "pod %s (uid %s) %s", pod.Name, pod.UID, pod.Status.Phase)
	if pod.Status.Reason != "" {
		fmt.Fprintf(&detail, ": %s", pod.Status.Reason)
		if pod.Status.Message != "" {
			fmt.Fprintf(&detail, ": %s", pod.Status.Message)
		}
	}
	if state != nil {
		fmt.Fprintf(&detail, ": %s %s terminated (%s, exit code %d)", kind, container, state.Reason, state.ExitCode)
	}
	if finished := v.sandbox.condition(conditionFinished); finished != nil {
		fmt.Fprintf(&detail, "; sandbox Finished=%s %s", finished.Status, finished.Reason)
	}
	if initExit != nil {
		if container == initContainer {
			detail.WriteString(r.fetchCacheState(pod))
		}
		fmt.Fprintf(&detail, "; last lines of %s:\n%s", container, r.logTail(ctx, pod.Name, container))
	} else {
		fmt.Fprintf(&detail, "; last lines of %s:\n%s", role, r.roleLog(ctx, pod.Name, container, role, builtRoles(pod.Spec)))
	}
	return detail.String(), outOfMemory(container, state)
}

func outOfMemory(container string, state *corev1.ContainerStateTerminated) bool {
	return container == runtime.IssuePodContainer && state != nil && state.Reason == "OOMKilled"
}

func (o *observation) markOutOfMemory(pod *corev1.Pod, ranOut bool) {
	o.OutOfMemory = ranOut
	if !ranOut {
		return
	}
	for _, c := range pod.Spec.Containers {
		if limit := c.Resources.Limits.Memory().Value(); c.Name == runtime.IssuePodContainer && limit > 0 {
			o.Cause = runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: limit}
		}
	}
}

func (r *Runtime) fetchCacheState(pod *corev1.Pod) string {
	repo, ok := fetchRepository(pod)
	if !ok {
		return ""
	}
	if address := gitCacheOf(pod.Spec); address != "" {
		return "; workspace-init reads the git cache " + address
	}
	status, found := r.RepositoryCache(repo)
	if !found {
		return fmt.Sprintf("; the runtime knows no repository cache of %s, which workspace-init waits for", repo)
	}
	state := fmt.Sprintf("; the repository cache of %s, which workspace-init fills the clone from, is %s", repo, status.State)
	if status.Reason != "" {
		state += ": " + status.Reason
	}
	return state
}

type fillWait struct {
	waiting bool
	state   string
	since   time.Time
}

const readyBornWithin = 2 * time.Second

func readyBornFalse(pod *corev1.Pod, ready *corev1.PodCondition) bool {
	return ready.Status != corev1.ConditionTrue && pod.Status.StartTime != nil &&
		!ready.LastTransitionTime.After(pod.Status.StartTime.Add(readyBornWithin))
}

func (r *Runtime) fillWaitOf(pod *corev1.Pod) fillWait {
	status := initContainerStatus(pod, initContainer)
	repo, named := fetchRepository(pod)
	if status == nil || status.State.Running == nil || !named {
		return fillWait{}
	}
	began := status.State.Running.StartedAt.Time
	if status.RestartCount > 0 {
		if pod.Status.StartTime == nil {
			return fillWait{}
		}
		began = pod.Status.StartTime.Time
	}
	name := CacheSandboxName(r.project, repo)
	u, err := r.storedObject(name)
	if err != nil || u == nil || u.GetLabels()[labelCache] == "" {
		return fillWait{}
	}
	if held, err := cacheRepository(u.GetAnnotations()); err != nil || !sameRepository(held, repo) {
		return fillWait{}
	}
	cache := r.storedPod(name)
	if !ownedBy(cache, u.GetUID()) || cache.DeletionTimestamp != nil {
		return fillWait{}
	}
	since := cache.CreationTimestamp.Time
	if ready := podCondition(cache, corev1.PodReady); ready != nil {
		if ready.Status == corev1.ConditionTrue {
			return fillWait{}
		}
		if !ready.LastTransitionTime.IsZero() && !readyBornFalse(cache, ready) {
			since = ready.LastTransitionTime.Time
		}
	}
	state, _ := cachePodState(cache, true)
	if began.IsZero() || since.IsZero() || since.After(began) || state == cacheReady {
		return fillWait{}
	}
	return fillWait{waiting: true, state: state, since: since}
}

func fetchRepository(pod *corev1.Pod) (ghrepo.Repository, bool) {
	value, named := initFlag(pod.Spec, "--repo")
	if !named && poolGuestSpec(pod.Spec) {
		value, named = sidecarFlag(pod.Spec, "--repo")
	}
	if !named {
		return ghrepo.Repository{}, false
	}
	repo, err := ghrepo.Parse("--repo", value)
	return repo, err == nil
}

// sidecarFlag is the value that follows flag in the command of spec's vws sidecar, and false
// where that command holds no flag with a value after it.
func sidecarFlag(spec corev1.PodSpec, flag string) (string, bool) {
	for _, c := range spec.InitContainers {
		if at := slices.Index(c.Command, flag); c.Name == vwsContainer && at >= 0 && at+1 < len(c.Command) {
			return c.Command[at+1], true
		}
	}
	return "", false
}

func provisionedIssue(spec corev1.PodSpec) (string, bool) {
	issue, named := initFlag(spec, "--issue")
	return issue, named && issue != ""
}

func initFlag(spec corev1.PodSpec, flag string) (string, bool) {
	for _, c := range spec.InitContainers {
		if at := slices.Index(c.Command, flag); c.Name == initContainer && at >= 0 && at+1 < len(c.Command) {
			return c.Command[at+1], true
		}
	}
	return "", false
}

func fetchRepositoryName(pod *corev1.Pod) string {
	repo, named := fetchRepository(pod)
	if !named {
		return ""
	}
	return repo.String()
}

func containerStatus(pod *corev1.Pod, name string) *corev1.ContainerStatus {
	for i := range pod.Status.ContainerStatuses {
		if pod.Status.ContainerStatuses[i].Name == name {
			return &pod.Status.ContainerStatuses[i]
		}
	}
	return nil
}

func initContainerStatus(pod *corev1.Pod, name string) *corev1.ContainerStatus {
	for i := range pod.Status.InitContainerStatuses {
		if pod.Status.InitContainerStatuses[i].Name == name {
			return &pod.Status.InitContainerStatuses[i]
		}
	}
	return nil
}

func (r *Runtime) logTail(ctx context.Context, pod, container string) string {
	text, _, _, bounded, err := r.readLog(ctx, pod, container, logTailLines, logTailBytes, logTailReadBytes)
	if err != nil {
		return fmt.Sprintf("(the log could not be read: %v)", err)
	}
	if bounded {
		text += "\n" + logBoundNote(logTailReadBytes)
	}
	return text
}

const (
	sharedLogLines     = 2000
	sharedLogBytes     = 1 << 20
	sharedLogReadBytes = 8 << 20
	logTailBytes       = 64 << 10
	logTailReadBytes   = 1 << 20
)

func logBoundNote(read int) string {
	return fmt.Sprintf("(the log was read to its %d-byte bound: these are not the container's newest lines)", read)
}

const containerLinesHeader = "the container's own last lines, no role's:"

func (r *Runtime) roleLog(ctx context.Context, pod, container string, role claim.Role, built []claim.Role) string {
	if container != runtime.IssuePodContainer {
		return r.logTail(ctx, pod, container)
	}
	text, tail, whole, bounded, err := r.readLog(ctx, pod, container, sharedLogLines, sharedLogBytes, sharedLogReadBytes)
	if err != nil {
		return fmt.Sprintf("(the log could not be read: %v)", err)
	}
	if !whole {
		_, text, _ = strings.Cut(text, "\n")
	}
	quote := roleLines(text, role, logTailLines)
	if quote == "" {
		quote = fmt.Sprintf("(none of the container's last %d lines is %s's)", tail, role)
	}
	slots := append(slices.Clone(r.issueRoles), built...)
	if own := containerLines(text, logTailLines, slots); own != "" {
		quote += "\n" + containerLinesHeader + "\n" + own
	}
	if bounded {
		quote += "\n" + logBoundNote(sharedLogReadBytes)
	}
	return quote
}

func (r *Runtime) readLog(ctx context.Context, pod, container string, lines int64, limit, read int) (text string, tail int64, whole, bounded bool, err error) {
	reading, cancel := call(ctx)
	defer cancel()
	text, whole, seen, bounded, err := r.readLogOnce(reading, pod, container, lines, limit, read)
	if err != nil || !bounded {
		return text, lines, whole, bounded, err
	}
	fewer := max(1, seen/2)
	if fewer >= lines {
		return text, lines, whole, bounded, nil
	}
	again, againWhole, _, againBounded, err := r.readLogOnce(reading, pod, container, fewer, limit, read)
	if err != nil {
		return text, lines, whole, bounded, nil
	}
	return again, fewer, againWhole, againBounded, nil
}

func (r *Runtime) readLogOnce(ctx context.Context, pod, container string, lines int64, limit, read int) (text string, whole bool, seen int64, bounded bool, err error) {
	stream, err := r.kube.CoreV1().Pods(r.namespace).GetLogs(pod, &corev1.PodLogOptions{Container: container, TailLines: &lines}).Stream(ctx)
	if err != nil {
		return "", false, 0, false, err
	}
	defer stream.Close()
	counted := &logByteCounter{r: io.LimitReader(stream, int64(read)+1)}
	kept, cut, err := tailBytes(counted, limit)
	if err != nil {
		return "", false, 0, false, err
	}
	if cut {
		kept, whole = dropCutHead(kept)
	}
	bounded = counted.n > int64(read)
	if bounded {
		kept = kept[:bytes.LastIndexByte(kept, '\n')+1]
	}
	return strings.TrimRight(string(kept), "\n"), whole, counted.newlines, bounded, nil
}

type logByteCounter struct {
	r        io.Reader
	n        int64
	newlines int64
}

func (c *logByteCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	c.newlines += int64(bytes.Count(p[:n], []byte{'\n'}))
	return n, err
}

func roleLines(log string, role claim.Role, n int) string {
	prefix := string(role) + ": "
	var own []string
	for line := range strings.Lines(log) {
		if rest, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), prefix); ok {
			own = append(own, rest)
		}
	}
	return strings.Join(own[max(0, len(own)-n):], "\n")
}

func containerLines(log string, n int, roles []claim.Role) string {
	var own []string
	for line := range strings.Lines(log) {
		if line = strings.TrimRight(line, "\n"); !rolePrefixed(line, roles) {
			own = append(own, line)
		}
	}
	return strings.Join(own[max(0, len(own)-n):], "\n")
}

func rolePrefixed(line string, roles []claim.Role) bool {
	return slices.ContainsFunc(roles, func(role claim.Role) bool { return strings.HasPrefix(line, string(role)+": ") })
}

func (r *Runtime) events(ctx context.Context, pod *corev1.Pod) string {
	events, err := r.podEvents(ctx, pod)
	if err != nil {
		return fmt.Sprintf("(the events could not be read: %v)", err)
	}
	parts := make([]string, 0, len(events))
	for _, event := range events {
		parts = append(parts, fmt.Sprintf("%s %s: %s", event.Type, event.Reason, r.providersMountedKeyShown(event)))
	}
	if len(parts) == 0 {
		return "(none)"
	}
	return strings.Join(parts, " | ")
}

func (r *Runtime) providersMountedKeyShown(event corev1.Event) string {
	if event.Reason != "FailedMount" || !strings.Contains(event.Message, `volume "`+providersVolume+`"`) {
		return event.Message
	}
	before, setting, missing := r.missingProvidersKey(event.Message)
	if !missing {
		return event.Message
	}
	if setting == "" {
		setting = "one no setting names"
	}
	return before + "references a key the Secret does not hold: the key of " + setting
}

func (r *Runtime) podEvents(ctx context.Context, pod *corev1.Pod) ([]corev1.Event, error) {
	selector := fields.Set{"involvedObject.kind": "Pod", "involvedObject.name": pod.Name, "involvedObject.uid": string(pod.UID)}
	list, err := r.kube.CoreV1().Events(r.namespace).List(ctx, metav1.ListOptions{FieldSelector: selector.String()})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

func podCondition(pod *corev1.Pod, kind corev1.PodConditionType) *corev1.PodCondition {
	for i := range pod.Status.Conditions {
		if pod.Status.Conditions[i].Type == kind {
			return &pod.Status.Conditions[i]
		}
	}
	return nil
}

func phaseOf(pod *corev1.Pod) corev1.PodPhase {
	if pod.Status.Phase == "" {
		return corev1.PodPending
	}
	return pod.Status.Phase
}
