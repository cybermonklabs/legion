//go:build e2e

package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/repocache"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	cacheRemakeBound          = 45 * time.Minute
	cacheRemakePodWait        = 8 * time.Minute
	cacheRemakeRecoverWait    = 15 * time.Minute
	cacheRemakeSecretWait     = 3 * time.Minute // Three ticks at the runtime's default one-minute interval.
	cacheRemakePoll           = 5 * time.Second
	cacheRemakeTokenKey       = "LEGION_REPOSITORY_CACHE_TOKEN"
	cacheRemake401            = " answered 401 Unauthorized: it is not the cache whose token this pod holds"
	cacheRemakeRefreshMessage = "sandbox runtime: repository cache token refreshed"
)

type cacheRemakeLive struct {
	*liveRoots
	sandboxes dynamic.ResourceInterface
	cache     string
	base      bool
}

// TestAnIssuePodStartsAfterItsCacheIsMadeAgainLive launches two issues with the same cache token.
// After it remakes the cache, only Kubernetes and the restarted runtime can bring their pods up.
func TestAnIssuePodStartsAfterItsCacheIsMadeAgainLive(t *testing.T) {
	// Not parallel: fixtureenv.Live restores environment variables to the process.
	fixtureenv.Live(t)
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK", "LEGION_E2E_EXPECT"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/cache-remake-kind.sh sets it", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is not a kind context", env["LEGION_E2E_KUBE_CONTEXT"])
	}
	arm := env["LEGION_E2E_EXPECT"]
	if arm != "base" && arm != "head" {
		t.Fatalf("LEGION_E2E_EXPECT is %q, want base or head", arm)
	}
	ctx, cancel := context.WithTimeout(context.Background(), cacheRemakeBound)
	defer cancel()
	r := &cacheRemakeLive{base: arm == "base"}
	want401, wantRefreshes := 0, 1
	if r.base {
		want401, wantRefreshes = 1, 0
	}
	var cfg config.Config
	var a, b *corev1.Pod
	var c1, c2 string
	var cacheUID types.UID
	phase1Log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	r.check(t, "launch", func() {
		path := writeBurstableLiveConfig(t, filepath.Join(env["LEGION_E2E_WORK"], cacheRemakeConfig), cacheRemakeProject,
			env["LEGION_E2E_STREAM_HOST"], env["LEGION_E2E_IMAGE"], env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], cacheRemakeResources)
		var err error
		cfg, err = config.LoadForValidation(path, nil)
		if err != nil {
			t.Fatalf("load %s: %v", path, err)
		}
		r.liveRoots = startLiveRoots(ctx, t, cfg, phase1Log, burstableLiveRepository, cacheRemakeBranch, cacheRemakeSlowRefresh)
		dyn, err := dynamic.NewForConfig(r.restConfig)
		if err != nil {
			t.Fatalf("open the Sandbox client: %v", err)
		}
		r.sandboxes = dyn.Resource(controllerSweepLiveSandboxes).Namespace(r.namespace)
		r.cache = sandbox.CacheSandboxName(r.project, r.repo)
		a = launchWithin(r.liveRoots, cacheRemakeIssueA, 4*time.Minute)
		cacheUID, c1 = r.readyCache()
		b = launchWithin(r.liveRoots, cacheRemakeIssueB, 4*time.Minute)
		for _, pod := range []*corev1.Pod{a, b} {
			r.awaitReady(pod)
			name := pod.Name + "-boot"
			token, err := r.readToken(ctx, name)
			if err != nil || token != c1 {
				t.Fatalf("Secret %s: token equals C1=%t, read error=%v", name, token == c1, err)
			}
			fmt.Printf("   pod %s uid=%s Ready under gvisor, boot token equals C1=true\n", pod.Name, pod.UID)
		}
	})

	r.check(t, "remake", func() {
		foreground := metav1.DeletePropagationForeground
		if err := r.sandboxes.Delete(ctx, r.cache, metav1.DeleteOptions{PropagationPolicy: &foreground, Preconditions: &metav1.Preconditions{UID: &cacheUID}}); err != nil {
			t.Fatalf("delete cache Sandbox %s uid=%s: %v", r.cache, cacheUID, err)
		}
		var sandboxErr, secretErr error
		if !testwait.Holds(2*time.Minute, cacheRemakePoll, func() bool {
			_, sandboxErr = r.sandboxes.Get(ctx, r.cache, metav1.GetOptions{})
			_, secretErr = r.clients.CoreV1().Secrets(r.namespace).Get(ctx, r.cache+"-token", metav1.GetOptions{})
			return apierrors.IsNotFound(sandboxErr) && apierrors.IsNotFound(secretErr)
		}) {
			t.Fatalf("cache Sandbox %s and its token Secret must both be gone: Sandbox GET=%v, Secret GET=%v (nil means it still exists)", r.cache, sandboxErr, secretErr)
		}
		if err := r.rt.EnsureRepositoryCache(ctx, r.repo); err != nil {
			t.Fatalf("make cache Sandbox %s again: %v", r.cache, err)
		}
		var uid types.UID
		uid, c2 = r.readyCache()
		if uid == cacheUID || c2 == c1 {
			t.Fatalf("cache %s: C1 uid=%s, C2 uid=%s, tokens equal=%t; want different uids and tokens", r.cache, cacheUID, uid, c2 == c1)
		}
		fmt.Printf("   cache %s: removed C1 uid=%s and its Secret; C2 uid=%s Ready, tokens equal=false\n", r.cache, cacheUID, uid)
	})

	r.check(t, "stuck-a", func() {
		deadline := time.Now().Add(cacheRemakePodWait)
		r.deletePod(a)
		a, _ = r.watchInit("stuck-a", a, true, deadline, 2, false, nil)
	})

	var restarted time.Time
	var phase2Log testlog.Buffer
	var readings cacheRemakeSecretReadings
	// The recovery polls and the secret polls share a five-second cadence. This records B's
	// three-minute deadline during recover-a, rather than starting a new wait after that row.
	observe := func() {
		t.Helper()
		readings.sample(r, a.Name, b.Name, c1, c2)
	}
	r.check(t, "restart", func() {
		restarted = time.Now()
		observe()
		log := slog.New(slog.NewJSONHandler(io.MultiWriter(os.Stdout, &phase2Log), nil))
		if err := r.startRuntime(cfg, log); err != nil {
			t.Fatalf("start the default-interval runtime on the same worker stream: %v", err)
		}
		fmt.Printf("   phase 2 started on the same worker stream; sampling both boot Secrets every %s\n", cacheRemakePoll)
	})

	r.check(t, "recover-a", func() {
		r.watchInit("recover-a", a, false, restarted.Add(cacheRemakeRecoverWait), want401, r.base, observe)
	})

	r.check(t, "secret-b", func() {
		deadline := restarted.Add(cacheRemakeSecretWait)
		testwait.Holds(time.Until(deadline), cacheRemakePoll, func() bool {
			observe()
			return !readings.firstC2.IsZero()
		})
		if !r.base && (readings.firstC2.IsZero() || readings.firstC2.After(deadline) || !readings.bMatchesC2) {
			t.Fatalf("boot Secret %s-boot: first observation of C2=%t within %s, latest read equals C2=%t",
				b.Name, !readings.firstC2.IsZero() && !readings.firstC2.After(deadline), cacheRemakeSecretWait, readings.bMatchesC2)
		}
		fmt.Printf("   %d samples found both boot tokens nonempty; B equals C1=%t, equals C2=%t\n",
			readings.count, readings.bMatchesC1, readings.bMatchesC2)
	})

	r.check(t, "pod-b", func() {
		deadline := time.Now().Add(cacheRemakePodWait)
		r.deletePod(b)
		_, status := r.watchInit("pod-b", b, true, deadline, want401, r.base, nil)
		if !r.base && status.RestartCount != 0 {
			t.Fatalf("replacement for pod %s: workspace-init exited 0 with restartCount=%d, want 0", b.Name, status.RestartCount)
		}
	})

	r.check(t, "log", func() {
		entries := loggedMessages(t, phase2Log.String(), cacheRemakeRefreshMessage)
		count := map[string]int{}
		for _, entry := range entries {
			name, _ := entry["sandbox"].(string)
			stamp, _ := entry["time"].(string)
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if (name != a.Name && name != b.Name) || entry["msg"] != cacheRemakeRefreshMessage || entry["level"] != "INFO" ||
				entry["repo"] != r.repo.String() || entry["cache"] != r.cache || err != nil || !at.After(restarted) {
				t.Fatalf("unexpected refresh record: sandbox matches A or B=%t, INFO=%t, repo matches=%t, cache matches=%t, after restart=%t",
					name == a.Name || name == b.Name, entry["level"] == "INFO", entry["repo"] == r.repo.String(), entry["cache"] == r.cache, err == nil && at.After(restarted))
			}
			count[name]++
		}
		if count[a.Name] != wantRefreshes || count[b.Name] != wantRefreshes {
			t.Fatalf("cache %s refresh records after restart: A=%d B=%d, want %d each", r.cache, count[a.Name], count[b.Name], wantRefreshes)
		}
		fmt.Printf("   cache %s refresh records after restart: A=%d B=%d\n", r.cache, count[a.Name], count[b.Name])
	})
	fmt.Printf("cache-remake driver verdict: %s\n", arm)
}

func (r *cacheRemakeLive) check(t *testing.T, name string, body func()) {
	t.Helper()
	started := time.Now()
	fmt.Printf("== %s\n", name)
	defer func() {
		if t.Failed() {
			fmt.Printf("FAIL %s: see the observation above\n", name)
		}
	}()
	body()
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}

// readyCache reads the same cache through the runtime's readiness check and the API's Sandbox,
// pod and Secret. The owner checks also rule out reading a dependent left by the previous UID.
func (r *cacheRemakeLive) readyCache() (types.UID, string) {
	r.t.Helper()
	status := r.awaitCache(2 * time.Minute)
	s, err := r.sandboxes.Get(r.ctx, r.cache, metav1.GetOptions{})
	if err != nil || status.Sandbox != r.cache {
		r.t.Fatalf("Ready cache %s, expected Sandbox %s: GET=%v", status.Sandbox, r.cache, err)
	}
	pod, err := r.clients.CoreV1().Pods(r.namespace).Get(r.ctx, r.cache, metav1.GetOptions{})
	if err != nil {
		r.t.Fatalf("read cache pod %s: %v", r.cache, err)
	}
	r.requireGVisor(pod)
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.Kind != "Sandbox" || owner.Name != r.cache || owner.UID != s.GetUID() || liveCondition(pod, corev1.PodReady) != corev1.ConditionTrue {
		r.t.Fatalf("cache pod %s uid=%s: owner=%v Ready=%s, want Sandbox %s uid=%s and Ready=True",
			pod.Name, pod.UID, owner, liveCondition(pod, corev1.PodReady), r.cache, s.GetUID())
	}
	token, err := r.readToken(r.ctx, r.cache+"-token")
	if err != nil {
		r.t.Fatal(err)
	}
	return s.GetUID(), token
}

func (r *cacheRemakeLive) readToken(ctx context.Context, name string) (string, error) {
	secret, err := r.clients.CoreV1().Secrets(r.namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read Secret %s: %w", name, err)
	}
	if token := secret.Data[cacheRemakeTokenKey]; len(token) != 0 {
		return string(token), nil
	}
	return "", fmt.Errorf("Secret %s has an empty %s", name, cacheRemakeTokenKey)
}

func (r *cacheRemakeLive) requireGVisor(pod *corev1.Pod) {
	r.t.Helper()
	if got := liveString(pod.Spec.RuntimeClassName); got != "gvisor" {
		r.t.Fatalf("pod %s uid=%s runtimeClassName=%q, want gvisor", pod.Name, pod.UID, got)
	}
}

func (r *cacheRemakeLive) awaitReady(pod *corev1.Pod) {
	r.t.Helper()
	r.requireGVisor(pod)
	ready := liveCondition(pod, corev1.PodReady)
	if ready == corev1.ConditionTrue {
		return
	}
	if !testwait.Holds(time.Minute, cacheRemakePoll, func() bool {
		current := r.readPod(pod.Name)
		if current == nil || current.UID != pod.UID {
			r.t.Fatalf("pod %s uid=%s disappeared before it was Ready", pod.Name, pod.UID)
		}
		ready = liveCondition(current, corev1.PodReady)
		return ready == corev1.ConditionTrue
	}) {
		r.t.Fatalf("pod %s uid=%s: Ready=%q after a minute, want True", pod.Name, pod.UID, ready)
	}
}

func (r *cacheRemakeLive) readPod(name string) *corev1.Pod {
	r.t.Helper()
	pod, err := r.clients.CoreV1().Pods(r.namespace).Get(r.ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		r.t.Fatalf("read pod %s: %v", name, err)
	}
	return pod
}

func (r *cacheRemakeLive) deletePod(pod *corev1.Pod) {
	r.t.Helper()
	if err := r.clients.CoreV1().Pods(r.namespace).Delete(r.ctx, pod.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pod.UID}}); err != nil {
		r.t.Fatalf("delete pod %s uid=%s: %v", pod.Name, pod.UID, err)
	}
}

type cacheRemakeSecretReadings struct {
	count      int
	firstC2    time.Time
	bMatchesC1 bool
	bMatchesC2 bool
}

func (s *cacheRemakeSecretReadings) sample(r *cacheRemakeLive, a, b, c1, c2 string) {
	r.t.Helper()
	if _, err := r.readToken(r.ctx, a+"-boot"); err != nil {
		r.t.Fatalf("restart Secret sample %d: %v", s.count+1, err)
	}
	token, err := r.readToken(r.ctx, b+"-boot")
	if err != nil {
		r.t.Fatalf("restart Secret sample %d: %v", s.count+1, err)
	}
	s.count++
	s.bMatchesC1 = token == c1
	s.bMatchesC2 = token == c2
	if s.bMatchesC2 && s.firstC2.IsZero() {
		s.firstC2 = time.Now()
	}
	if r.base && !s.bMatchesC1 {
		r.t.Fatalf("secret-b sample %d: %s-boot holds token equal to C1=false, equal to C2=%t", s.count, b, s.bMatchesC2)
	}
}

// watchInit pins the pod UID as soon as it sees the requested replacement. want401=0 waits for
// success; otherwise it requires that many distinct exit-3 attempts with the cache's 401 line.
// Base keeps watching for success until the window ends. For recover-a it additionally requires
// the latest termination at that point to show the 401.
func (r *cacheRemakeLive) watchInit(row string, original *corev1.Pod, replace bool, deadline time.Time, want401 int, hold bool, sample func()) (*corev1.Pod, corev1.ContainerStatus) {
	r.t.Helper()
	owner := metav1.GetControllerOf(original)
	if owner == nil || owner.Kind != "Sandbox" || owner.UID == "" {
		r.t.Fatalf("pod %s uid=%s controller=%v, want a Sandbox", original.Name, original.UID, owner)
	}
	var uid types.UID
	if !replace {
		uid = original.UID
	}
	var pod *corev1.Pod
	var status corev1.ContainerStatus
	var lastLogError string
	verified := map[string]bool{}
	requireLatest := hold && !replace
	found := testwait.Holds(time.Until(deadline), cacheRemakePoll, func() bool {
		if sample != nil {
			sample()
		}
		pod = r.readPod(original.Name)
		if uid == "" && (pod == nil || pod.UID == original.UID) {
			return false
		}
		if pod == nil || (uid != "" && pod.UID != uid) || pod.DeletionTimestamp != nil {
			r.t.Fatalf("pod %s uid=%s did not stay in place: found=%t, matching non-deleting pod=false", original.Name, uid, pod != nil)
		}
		if uid == "" {
			uid = pod.UID
			fmt.Printf("   pod %s: uid %s replaced by %s\n", pod.Name, original.UID, uid)
		}
		r.requireGVisor(pod)
		if got := metav1.GetControllerOf(pod); got == nil || got.Kind != owner.Kind || got.Name != owner.Name || got.UID != owner.UID {
			r.t.Fatalf("pod %s uid=%s controller=%v, want Sandbox %s uid=%s", pod.Name, uid, got, owner.Name, owner.UID)
		}
		var present bool
		status, present = cacheRemakeInit(pod)
		if !present {
			return false
		}
		for _, ended := range []*corev1.ContainerStateTerminated{status.State.Terminated, status.LastTerminationState.Terminated} {
			if ended == nil || ended.ExitCode != 0 {
				continue
			}
			if want401 != 0 {
				r.t.Fatalf("pod %s uid=%s workspace-init exited 0 unexpectedly (restartCount=%d)", pod.Name, uid, status.RestartCount)
			}
			if !ended.FinishedAt.Time.After(deadline) {
				fmt.Printf("   pod %s uid=%s workspace-init exit=0 restartCount=%d\n", pod.Name, uid, status.RestartCount)
				return true
			}
		}
		beforeDeadline := time.Now().Before(deadline)
		if want401 == 0 || (requireLatest && beforeDeadline) {
			return false
		}

		latest401 := false
		for i, ended := range []*corev1.ContainerStateTerminated{status.State.Terminated, status.LastTerminationState.Terminated} {
			if ended == nil {
				continue
			}
			if ended.ExitCode == 3 && ended.ContainerID != "" && (requireLatest || (!ended.FinishedAt.Time.After(deadline) && !verified[ended.ContainerID])) {
				line, why := r.init401(pod, status, i == 1)
				lastLogError = why
				if line != "" {
					verified[ended.ContainerID] = true
					latest401 = true
					fmt.Printf("401 %s pod=%s uid=%s previous=%t finished=%s exit=3: %s\n", row, pod.Name, uid, i == 1, ended.FinishedAt, line)
				}
			}
			if requireLatest {
				break
			}
		}
		if requireLatest {
			return latest401
		}
		return (!hold || !beforeDeadline) && len(verified) >= want401
	})
	if !found {
		r.t.Fatalf("pod %s uid=%s: want %d verified exit-3 cache 401 attempts (0 means exit 0) by %s; got %d, latest init state=%+v, last termination=%+v, restartCount=%d, log read=%q",
			original.Name, uid, want401, deadline.Format(time.RFC3339), len(verified), status.State, status.LastTerminationState.Terminated, status.RestartCount, lastLogError)
	}
	return pod, status
}

// The shared liveContainerStatus helper fails when status has not appeared yet. Polling a new
// pod must accept that state without treating it as an exit or a failed row.
func cacheRemakeInit(pod *corev1.Pod) (corev1.ContainerStatus, bool) {
	statuses := pod.Status.InitContainerStatuses
	i := slices.IndexFunc(statuses, func(s corev1.ContainerStatus) bool { return s.Name == issuePodStartLiveInit })
	if i < 0 {
		return corev1.ContainerStatus{}, false
	}
	return statuses[i], true
}

// init401 takes the matching log from the current or previous container. If the kubelet moved
// to another attempt while the log was read, poll again instead of counting one attempt twice.
func (r *cacheRemakeLive) init401(pod *corev1.Pod, status corev1.ContainerStatus, previous bool) (line, why string) {
	r.t.Helper()
	raw, err := r.clients.CoreV1().Pods(r.namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
		Container: issuePodStartLiveInit, Previous: previous, TailLines: new(int64(20)),
	}).DoRaw(r.ctx)
	if err != nil {
		return "", err.Error()
	}
	current := r.readPod(pod.Name)
	if current == nil || current.UID != pod.UID {
		return "", "pod UID changed during log read"
	}
	held, _ := cacheRemakeInit(current)
	if held.RestartCount != status.RestartCount || !sameTermination(held.State.Terminated, status.State.Terminated) ||
		!sameTermination(held.LastTerminationState.Terminated, status.LastTerminationState.Terminated) {
		return "", "termination changed during log read"
	}
	prefix := fmt.Sprintf("GET http://%s.%s.svc:%d/", r.cache, r.namespace, repocache.Port)
	for text := range strings.SplitSeq(string(raw), "\n") {
		start := strings.Index(text, prefix)
		if start >= 0 {
			path, _, ok := strings.Cut(text[start+len(prefix):], cacheRemake401)
			if ok && (path == "tar" || path == "packs") {
				return text[start : start+len(prefix)+len(path)+len(cacheRemake401)], ""
			}
		}
	}
	return "", "workspace-init log did not contain the cache's 401 line"
}

func sameTermination(a, b *corev1.ContainerStateTerminated) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ContainerID == b.ContainerID && a.ExitCode == b.ExitCode && a.FinishedAt.Equal(&b.FinishedAt)
}
