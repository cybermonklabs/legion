//go:build e2e

// The warm wake live proof's driver (scripts/e2e/warm-wake-kind.sh, which builds it with `-tags
// e2e`, owns the throwaway kind cluster with its CSI hostpath driver, and reads the wake's
// workspace with kubectl). Its legion.yaml is read by the daemon's own loader, with warm_volumes on
// and the issue volumes on the CSI class that takes snapshots, and the Agent Sandbox runtime the
// daemon's own sandboxOptions builds starts one issue's root three times over, as a wake does after
// an idle release: a cold start, whose launch makes the repository cache and which finds no warm
// snapshot; the runtime's release of that pod (ReleaseIssue, the idle release's path); a warm fill
// of the repository through the runtime's own builder (sandbox.Runtime.NewWarmFill), whose
// snapshot this driver makes and waits on; and the wake, a launch of the same issue, whose volume
// the runtime makes from that snapshot. What the proof stands in for is the issue-pod start
// proof's (issue_pod_start_live_test.go): the agent is a sleep stub, the store answers for an
// issue's first launch, and the roles' gh files hold a placeholder token.

package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// warmWakeLiveWait bounds each of the proof's waits on the cluster: each launch, the repository
// cache's Ready, the warm fill's pod and its snapshot's readiness.
const warmWakeLiveWait = 30 * time.Minute

// warmWakeLiveBound is the driver's whole run for wakes wakes: the cold launch, the cache, the
// fill's pod and its snapshot, each wake's launch, each at its bound, and ten minutes for the
// releases, the deletes and the reads between them. The script runs the test binary with a
// -test.timeout above it.
func warmWakeLiveBound(wakes int) time.Duration {
	return time.Duration(4+wakes)*warmWakeLiveWait + 10*time.Minute
}

// volumeSnapshots is the CSI snapshot API's VolumeSnapshot, which the driver creates and reads
// through the dynamic client: the daemon links no typed client of it.
var volumeSnapshots = schema.GroupVersionResource{Group: "snapshot.storage.k8s.io", Version: "v1", Resource: "volumesnapshots"}

// TestWarmWakeLive writes the proof's legion.yaml and starts warmWakeLiveIssue's root on the
// repository LEGION_E2E_REPOSITORY names, whose default branch is LEGION_E2E_DEFAULT_BRANCH: cold,
// then, once the cache that launch made is Ready, it releases the pod through the runtime
// (ReleaseIssue), makes the warm snapshot of the repository (makeWarmSnapshot), and starts the
// issue again, the wake, LEGION_E2E_WAKES times (1 where it is unset), releasing each wake's pod
// but the last before the next. A container the kernel killed for memory (OOMKilled) fails the
// proof, naming it. The cold start's claim must name no data source, and each wake's must name the
// warm snapshot. It writes each start's workspace-init log to LEGION_E2E_WORK
// (`<start>-workspace-init.log`, and the warm fill's `fill-workspace-init.log`) and, one `<key>
// <value>` line each, to LEGION_E2E_RESULT what readStart and makeWarmSnapshot read, under the
// prefixes `cold-`, `fill-`, `wake<n>-` for each wake n but the last, and `wake-` for the last,
// whose pod stays up for the script's reads, then `wakes` and the issue.
func TestWarmWakeLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK",
		"LEGION_E2E_RESULT", "LEGION_E2E_REPOSITORY", "LEGION_E2E_DEFAULT_BRANCH"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/warm-wake-kind.sh sets it", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>); the proof runs only on the cluster its script creates", env["LEGION_E2E_KUBE_CONTEXT"])
	}
	repo, err := ghrepo.Parse("LEGION_E2E_REPOSITORY", env["LEGION_E2E_REPOSITORY"])
	if err != nil {
		t.Fatal(err)
	}
	branch, work := env["LEGION_E2E_DEFAULT_BRANCH"], env["LEGION_E2E_WORK"]
	wakes := 1
	if count := os.Getenv("LEGION_E2E_WAKES"); count != "" {
		if wakes, err = strconv.Atoi(count); err != nil || wakes < 1 {
			t.Fatalf("LEGION_E2E_WAKES %q is no count of wakes, at least 1", count)
		}
	}
	colds := 0
	if count := os.Getenv("LEGION_E2E_COLDS"); count != "" {
		if colds, err = strconv.Atoi(count); err != nil || colds < 0 {
			t.Fatalf("LEGION_E2E_COLDS %q is no count of cold starts after the cache is Ready, 0 or more", count)
		}
	}
	setupSleep := 0
	if seconds := os.Getenv("LEGION_E2E_SETUP_SLEEP"); seconds != "" {
		if setupSleep, err = strconv.Atoi(seconds); err != nil || setupSleep < 0 {
			t.Fatalf("LEGION_E2E_SETUP_SLEEP %q is no count of seconds, 0 or more", seconds)
		}
	}
	rolesDuringFill := os.Getenv("LEGION_E2E_ROLES_DURING_FILL") == "1"
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithTimeout(context.Background(), warmWakeLiveBound(wakes+colds))
	defer cancel()

	path := writeKindLiveConfig(t, filepath.Join(work, "warm-wake"), warmWakeLiveProject, env["LEGION_E2E_STREAM_HOST"],
		env["LEGION_E2E_IMAGE"], env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], warmWakeLiveStorageClass, warmWakeLiveBlockFor(rolesDuringFill, setupSleep))
	cfg, err := config.LoadForValidation(path, nil)
	if err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
	roots := startLiveRoots(ctx, t, cfg, log, repo, branch)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		read, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		if killed, err := outOfMemory(read, roots); err != nil {
			t.Errorf("list the pods of %s for a container killed for memory: %v", roots.namespace, err)
		} else if len(killed) > 0 {
			t.Errorf("%s", outOfMemoryText(killed))
		}
	})
	dyn, err := dynamic.NewForConfig(roots.restConfig)
	if err != nil {
		t.Fatal(err)
	}
	var result strings.Builder
	var names []string
	start := func(name string) startReading {
		started := time.Now()
		pod := awaitRolesRunning(roots, launchWithin(roots, warmWakeLiveIssue, warmWakeLiveWait), 2*time.Minute)
		fmt.Printf("ok %s start: launched %s/%s for %s on %s in %s: runtimeClassName %s, node %s\n", name, pod.Namespace, pod.Name, warmWakeLiveIssue, repo,
			time.Since(started).Round(time.Second), liveString(pod.Spec.RuntimeClassName), pod.Spec.NodeName)
		if liveString(pod.Spec.RuntimeClassName) != "gvisor" {
			t.Errorf("pod %s runs under %q, want gvisor", pod.Name, liveString(pod.Spec.RuntimeClassName))
		}
		if sidecar := liveSidecar(pod); sidecar != rolesDuringFill {
			t.Fatalf("pod %s runs its %s container as a sidecar %t, want %t: roles_during_fill is %t", pod.Name, runtime.IssuePodContainer, sidecar, rolesDuringFill, rolesDuringFill)
		}
		reading := readStart(roots, pod, name, work, setupSleep > 0)
		refuseOutOfMemory(ctx, roots)
		reading.record(&result, name)
		names = append(names, name)
		return reading
	}

	cold := start("cold")
	if cold.dataSource != "" {
		t.Fatalf("the cold start's claim %s is made from %s, want an empty volume: no warm snapshot existed", cold.claim, cold.dataSource)
	}
	waited := time.Now()
	cache := roots.awaitCache(warmWakeLiveWait)
	fmt.Printf("ok the repository cache %s of %s is Ready at %s after %s\n", cache.Sandbox, repo, cache.Address, time.Since(waited).Round(time.Second))

	authorize := func(context.Context) (bool, error) { return true, nil }
	release := func(pod string) {
		released := time.Now()
		if took, err := roots.rt.ReleaseIssue(ctx, warmWakeLiveIssue, warmWakeLiveIssue, authorize, nil); err != nil || !took {
			t.Fatalf("release %s, whose pod is %s: %v (released %t)", warmWakeLiveIssue, pod, err, took)
		}
		if _, err := roots.clients.CoreV1().Pods(roots.namespace).Get(ctx, pod, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("pod %s after the release of %s: %v, want it gone", pod, warmWakeLiveIssue, err)
		}
		fmt.Printf("ok ended pod %s through the runtime's release of %s in %s\n", pod, warmWakeLiveIssue, time.Since(released).Round(time.Second))
	}
	release(cold.pod)
	// The later cold starts find the repository's cache Ready, as a production pod's cold start
	// does, where the first one's workspace-init waited for the cache that launch made.
	for n := 2; n <= colds+1; n++ {
		name := "cold" + strconv.Itoa(n)
		again := start(name)
		if again.dataSource != "" {
			t.Fatalf("the %s's claim %s is made from %s, want an empty volume: no warm snapshot exists yet", name, again.claim, again.dataSource)
		}
		release(again.pod)
	}

	snapshot := makeWarmSnapshot(ctx, roots, dyn, repo, branch, warmWakeLiveSnapshotClass, work, &result)

	for n := 1; n <= wakes; n++ {
		name := "wake" + strconv.Itoa(n)
		if n == wakes {
			name = "wake"
		}
		wake := start(name)
		if wake.dataSource != snapshot {
			t.Fatalf("the %s's claim %s is made from %q, want the warm snapshot %s", name, wake.claim, wake.dataSource, snapshot)
		}
		if n < wakes {
			release(wake.pod)
		}
	}
	fmt.Fprintf(&result, "wakes %d\ncolds %d\nroles-during-fill %t\nsetup-sleep %d\nstarts %s\nissue %s\n", wakes, colds, rolesDuringFill, setupSleep, strings.Join(names, ","), warmWakeLiveIssue)
	if err := os.WriteFile(env["LEGION_E2E_RESULT"], []byte(result.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// startReading is what the driver reads of one start's pod as the API server holds it once its
// roles container runs: the pod, its issue claim, the volume that claim is bound to and the
// VolumeSnapshot it names as its data source ("" for none); the run of its workspace-init, its
// finishedAt less its startedAt; the time from its creation to its roles container's start and to
// its workspace-init's start; and the time from its claim's creation to its volume's, which on the
// CSI hostpath driver is the restore of a snapshot's copy. lines are the moments its logs stamp
// (startLines), each read against the pod's creation.
type startReading struct {
	pod, claim, volume, dataSource             string
	run, createToRoles, createToInit, toVolume time.Duration
	created                                    time.Time
	lines                                      startLines
}

// since is the time from the pod's creation to at in milliseconds, -1 for a moment not read.
func (s startReading) since(at time.Time) int64 {
	if at.IsZero() {
		return -1
	}
	return at.Sub(s.created).Milliseconds()
}

func (s startReading) record(result *strings.Builder, name string) {
	dataSource := s.dataSource
	if dataSource == "" {
		dataSource = "none"
	}
	fmt.Fprintf(result, "%[1]s-pod %[2]s\n%[1]s-claim %[3]s\n%[1]s-volume %[4]s\n%[1]s-data-source %[5]s\n%[1]s-run %[6]d\n%[1]s-create-to-roles %[7]d\n%[1]s-create-to-init %[8]d\n%[1]s-claim-to-volume %[9]d\n",
		name, s.pod, s.claim, s.volume, dataSource, int64(s.run/time.Second), int64(s.createToRoles/time.Second), int64(s.createToInit/time.Second), int64(s.toVolume/time.Second))
	fmt.Fprintf(result, "%[1]s-ms-fill-end %[2]d\n%[1]s-ms-connected %[3]d\n%[1]s-ms-spawned %[4]d\n%[1]s-ms-setup-done %[5]d\n",
		name, s.since(s.lines.fillEnd), s.since(s.lines.connected), s.since(s.lines.spawned), s.since(s.lines.setupDone))
}

// readStart reads pod, started as name, and writes its workspace-init log to
// `<dir>/<name>-workspace-init.log` and its roles log, with the kubelet's timestamps, to
// `<dir>/<name>-roles.log`. A workspace-init the kubelet restarted is two provisions, the second on
// what the first left, so it fails the proof. setup is whether the deployment names a setup
// command, whose line the read then waits for too (awaitStartLines).
func readStart(roots *liveRoots, pod *corev1.Pod, name, dir string, setup bool) startReading {
	t := roots.t
	t.Helper()
	claimName, volumeName := issuePodVolume(roots, pod)
	claim, err := roots.clients.CoreV1().PersistentVolumeClaims(pod.Namespace).Get(roots.ctx, claimName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read %s's claim %s: %v", pod.Name, claimName, err)
	}
	volume, err := roots.clients.CoreV1().PersistentVolumes().Get(roots.ctx, volumeName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read %s's volume %s: %v", pod.Name, volumeName, err)
	}
	reading := startReading{pod: pod.Name, claim: claimName, volume: volumeName, created: pod.CreationTimestamp.Time,
		toVolume: volume.CreationTimestamp.Sub(claim.CreationTimestamp.Time)}
	if source := claim.Spec.DataSourceRef; source != nil {
		if source.Kind != "VolumeSnapshot" {
			t.Fatalf("%s's claim %s is made from a %s, %s, want a VolumeSnapshot or nothing", pod.Name, claimName, source.Kind, source.Name)
		}
		reading.dataSource = source.Name
	}
	provision := liveContainerStatus(t, pod, pod.Status.InitContainerStatuses, issuePodStartLiveInit)
	ended := provision.State.Terminated
	if ended == nil || ended.ExitCode != 0 {
		t.Fatalf("pod %s's %s has not ended with 0: %+v", pod.Name, issuePodStartLiveInit, provision.State)
	}
	if provision.RestartCount != 0 {
		t.Fatalf("pod %s's %s ran %d times; its last run is not one provision's", pod.Name, issuePodStartLiveInit, provision.RestartCount+1)
	}
	roles := liveRolesStatus(t, pod)
	reading.run = ended.FinishedAt.Sub(ended.StartedAt.Time)
	reading.createToRoles = roles.State.Running.StartedAt.Sub(pod.CreationTimestamp.Time)
	reading.createToInit = ended.StartedAt.Sub(pod.CreationTimestamp.Time)
	log := podLog(roots, pod.Name, issuePodStartLiveInit)
	if err := os.WriteFile(filepath.Join(dir, name+"-workspace-init.log"), log, 0o600); err != nil {
		t.Fatal(err)
	}
	reading.lines = awaitStartLines(roots, pod.Name, filepath.Join(dir, name+"-roles.log"), setup)
	fmt.Printf("ok %s start: pod %s's claim %s (data source %q) is bound to volume %s %s after the claim; %s ran %s, from %s to %s; created %s, %s started %s after, roles started %s after\n",
		name, pod.Name, claimName, reading.dataSource, volumeName, reading.toVolume, issuePodStartLiveInit, reading.run,
		ended.StartedAt.UTC().Format(time.RFC3339), ended.FinishedAt.UTC().Format(time.RFC3339), pod.CreationTimestamp.UTC().Format(time.RFC3339),
		issuePodStartLiveInit, reading.createToInit, reading.createToRoles)
	fmt.Printf("ok %s start: from pod %s's creation, ms: %s's last line %d, the architect's launcher connected %d, its shim spawned its agent %d, its setup done %d\n",
		name, pod.Name, issuePodStartLiveInit, reading.since(reading.lines.fillEnd), reading.since(reading.lines.connected),
		reading.since(reading.lines.spawned), reading.since(reading.lines.setupDone))
	return reading
}

// liveSidecar is whether pod runs its roles container as a sidecar among its init containers, as
// a pod under roles_during_fill does.
func liveSidecar(pod *corev1.Pod) bool {
	for _, c := range pod.Spec.InitContainers {
		if c.Name == runtime.IssuePodContainer {
			return c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
		}
	}
	return false
}

// liveRolesStatus is the status of pod's roles container: among its main containers', or, in a pod
// under roles_during_fill, among its init containers'.
func liveRolesStatus(t *testing.T, pod *corev1.Pod) corev1.ContainerStatus {
	t.Helper()
	if liveSidecar(pod) {
		return liveContainerStatus(t, pod, pod.Status.InitContainerStatuses, runtime.IssuePodContainer)
	}
	return liveContainerStatus(t, pod, pod.Status.ContainerStatuses, runtime.IssuePodContainer)
}

// startLines are the moments, as the kubelet stamps each log line, at which one start reached
// the steps the proof measures: workspace-init's last line, the architect's launcher connected to
// the daemon, the architect's shim spawned its agent (`[worker-shim] spawned`, which comes before
// the setup command runs in the agent's start wrapper), and the setup command printed
// warmWakeLiveSetupDone. Zero for a line not read.
type startLines struct{ fillEnd, connected, spawned, setupDone time.Time }

// awaitStartLines reads pod's workspace-init log and its roles log, with the kubelet's timestamps,
// every two seconds until the roles log holds the architect's spawn line and, where setup is set,
// the setup's line, within three minutes, writes the last roles log read to rolesLog, and answers
// the moments it read.
func awaitStartLines(roots *liveRoots, pod, rolesLog string, setup bool) startLines {
	t := roots.t
	t.Helper()
	stamped := func(container string) []byte {
		log, err := roots.clients.CoreV1().Pods(roots.namespace).GetLogs(pod, &corev1.PodLogOptions{Container: container, Timestamps: true}).DoRaw(roots.ctx)
		if err != nil {
			t.Fatalf("the stamped log of %s in pod %s: %v", container, pod, err)
		}
		return log
	}
	var lines startLines
	for _, line := range strings.Split(strings.TrimSpace(string(stamped(issuePodStartLiveInit))), "\n") {
		if at, _, ok := kubeletStamp(line); ok {
			lines.fillEnd = at
		}
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		log := stamped(runtime.IssuePodContainer)
		lines.connected, lines.spawned, lines.setupDone = time.Time{}, time.Time{}, time.Time{}
		for _, line := range strings.Split(string(log), "\n") {
			at, text, ok := kubeletStamp(line)
			if !ok || !strings.HasPrefix(text, "architect: ") {
				continue
			}
			switch {
			case lines.connected.IsZero() && strings.Contains(text, "launcher: connected to the daemon"):
				lines.connected = at
			case lines.spawned.IsZero() && strings.Contains(text, "[worker-shim] spawned"):
				lines.spawned = at
			case lines.setupDone.IsZero() && strings.Contains(text, warmWakeLiveSetupDone):
				lines.setupDone = at
			}
		}
		if !lines.spawned.IsZero() && (!setup || !lines.setupDone.IsZero()) {
			if err := os.WriteFile(rolesLog, log, 0o600); err != nil {
				t.Fatal(err)
			}
			return lines
		}
		if time.Now().After(deadline) {
			_ = os.WriteFile(rolesLog, log, 0o600)
			t.Fatalf("pod %s's roles log holds no architect spawn line%s after three minutes; it is in %s", pod, map[bool]string{true: " and setup line", false: ""}[setup], rolesLog)
		}
		select {
		case <-roots.ctx.Done():
			t.Fatalf("reading pod %s's roles log: %v", pod, roots.ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

// kubeletStamp splits a log line the kubelet stamped into its time and its text.
func kubeletStamp(line string) (time.Time, string, bool) {
	stamp, text, found := strings.Cut(line, " ")
	if !found {
		return time.Time{}, "", false
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, "", false
	}
	return at, text, true
}

// podLog is container's whole log in pod of the proof's namespace.
func podLog(roots *liveRoots, pod, container string) []byte {
	roots.t.Helper()
	log, err := roots.clients.CoreV1().Pods(roots.namespace).GetLogs(pod, &corev1.PodLogOptions{Container: container}).DoRaw(roots.ctx)
	if err != nil {
		roots.t.Fatalf("the log of %s in pod %s: %v", container, pod, err)
	}
	return log
}

// makeWarmSnapshot makes the warm snapshot of repo as a warm fill does (sandbox.WarmFill): it
// creates the fill's claim, Secret and pod, waits for the pod to succeed, which its init container,
// the issue pod's workspace-init run for the warm issue, decides, writes that container's log to
// `<dir>/fill-workspace-init.log` and requires its warm-stamp step there, deletes the pod and the
// Secret, creates the snapshot of the claim on snapshotClass, waits for it to be ready to use, and
// deletes the claim. It writes the fill's pod, its init container's run, the snapshot, its restore
// size and the time from its creation to its readiness to result, under `fill-`, and answers the
// snapshot's name.
func makeWarmSnapshot(ctx context.Context, roots *liveRoots, dyn dynamic.Interface, repo ghrepo.Repository, branch, snapshotClass, dir string, result *strings.Builder) string {
	t := roots.t
	t.Helper()
	began := time.Now()
	fill, err := roots.rt.NewWarmFill(ctx, repo, branch, snapshotClass)
	if err != nil {
		t.Fatalf("the warm fill of %s: %v", repo, err)
	}
	core := roots.clients.CoreV1()
	if _, err := core.PersistentVolumeClaims(roots.namespace).Create(ctx, &fill.Claim, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the warm fill's claim %s: %v", fill.Claim.Name, err)
	}
	if _, err := core.Secrets(roots.namespace).Create(ctx, &fill.Secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the warm fill's Secret %s: %v", fill.Secret.Name, err)
	}
	if _, err := core.Pods(roots.namespace).Create(ctx, &fill.Pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the warm fill's pod %s: %v", fill.Pod.Name, err)
	}
	awaitLive(ctx, t, "the warm fill's pod "+fill.Pod.Name+" to succeed", func() (bool, error) {
		held, err := core.Pods(roots.namespace).Get(ctx, fill.Pod.Name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if held.Status.Phase == corev1.PodFailed {
			return false, fmt.Errorf("it failed: %+v", held.Status.InitContainerStatuses)
		}
		return held.Status.Phase == corev1.PodSucceeded, nil
	})
	held, err := core.Pods(roots.namespace).Get(ctx, fill.Pod.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	refuseOutOfMemory(ctx, roots)
	provision := liveContainerStatus(t, held, held.Status.InitContainerStatuses, issuePodStartLiveInit)
	ended := provision.State.Terminated
	if ended == nil || ended.ExitCode != 0 || provision.RestartCount != 0 {
		t.Fatalf("the warm fill's %s is %+v after %d restarts, want one run ended with 0", issuePodStartLiveInit, provision.State, provision.RestartCount)
	}
	run := ended.FinishedAt.Sub(ended.StartedAt.Time)
	log := podLog(roots, fill.Pod.Name, issuePodStartLiveInit)
	if err := os.WriteFile(filepath.Join(dir, "fill-workspace-init.log"), log, 0o600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "workspace-init: step warm-stamp took ") {
		t.Fatalf("the warm fill's %s log has no warm-stamp step:\n%s", issuePodStartLiveInit, log)
	}
	fmt.Printf("ok the warm fill's pod %s succeeded; its %s ran %s and stamped the warm workspace\n", fill.Pod.Name, issuePodStartLiveInit, run)
	if err := core.Pods(roots.namespace).Delete(ctx, fill.Pod.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete the warm fill's pod %s: %v", fill.Pod.Name, err)
	}
	if err := core.Secrets(roots.namespace).Delete(ctx, fill.Secret.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete the warm fill's Secret %s: %v", fill.Secret.Name, err)
	}
	awaitLive(ctx, t, "the warm fill's pod "+fill.Pod.Name+" to be gone", func() (bool, error) {
		_, err := core.Pods(roots.namespace).Get(ctx, fill.Pod.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	})

	snapshots := dyn.Resource(volumeSnapshots).Namespace(roots.namespace)
	created := time.Now()
	if _, err := snapshots.Create(ctx, fill.Snapshot, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the warm snapshot %s: %v", fill.Snapshot.GetName(), err)
	}
	var restore string
	awaitLive(ctx, t, "the warm snapshot "+fill.Snapshot.GetName()+" to be ready to use", func() (bool, error) {
		held, err := snapshots.Get(ctx, fill.Snapshot.GetName(), metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if message, found, _ := unstructured.NestedString(held.Object, "status", "error", "message"); found {
			fmt.Printf("   the warm snapshot %s reports: %s\n", held.GetName(), message)
		}
		ready, _, _ := unstructured.NestedBool(held.Object, "status", "readyToUse")
		restore, _, _ = unstructured.NestedString(held.Object, "status", "restoreSize")
		return ready, nil
	})
	ready := time.Since(created)
	if err := core.PersistentVolumeClaims(roots.namespace).Delete(ctx, fill.Claim.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete the warm fill's claim %s: %v", fill.Claim.Name, err)
	}
	fmt.Printf("ok the warm snapshot %s of claim %s is ready to use %s after its creation, restore size %s; the warm fill took %s in all\n",
		fill.Snapshot.GetName(), fill.Claim.Name, ready.Round(time.Second), restore, time.Since(began).Round(time.Second))
	fmt.Fprintf(result, "fill-pod %s\nfill-run %d\nfill-snapshot %s\nfill-restore-size %s\nfill-snapshot-ready %d\n",
		fill.Pod.Name, int64(run/time.Second), fill.Snapshot.GetName(), restore, int64(ready/time.Second))
	return fill.Snapshot.GetName()
}

// awaitLive asks done every two seconds until it answers true, within warmWakeLiveWait; an error
// it answers fails the proof, naming what.
func awaitLive(ctx context.Context, t *testing.T, what string, done func() (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(warmWakeLiveWait)
	for {
		ok, err := done()
		if err != nil {
			t.Fatalf("waiting for %s: %v", what, err)
		}
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %s: not after %s", what, warmWakeLiveWait)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", what, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}
