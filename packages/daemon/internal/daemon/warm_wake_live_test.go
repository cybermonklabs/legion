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

// warmWakeLiveBound is the driver's whole run for wakes wakes: the first and cold launches, the
// cache, the fill's pod and its snapshot, each wake's launch, each at its bound, and ten minutes
// for the releases, the deletes and the reads between them. The script runs the test binary with
// a -test.timeout above it (30 × (5 + wakes) + 20 minutes).
func warmWakeLiveBound(wakes int) time.Duration {
	return time.Duration(5+wakes)*warmWakeLiveWait + 10*time.Minute
}

// volumeSnapshots is the CSI snapshot API's VolumeSnapshot, which the driver creates and reads
// through the dynamic client: the daemon links no typed client of it.
var volumeSnapshots = schema.GroupVersionResource{Group: "snapshot.storage.k8s.io", Version: "v1", Resource: "volumesnapshots"}

// TestWarmWakeLive writes the proof's legion.yaml and starts warmWakeLiveIssue's root on the
// repository LEGION_E2E_REPOSITORY names, whose default branch is LEGION_E2E_DEFAULT_BRANCH: first,
// whose launch makes the repository cache, then, once that cache is Ready and the first pod is
// released through the runtime (ReleaseIssue), cold, on the idle cache, and, once that pod is
// released too, it makes the warm snapshot of the repository (makeWarmSnapshot) and starts the
// issue again, the wake, LEGION_E2E_WAKES times (1 where it is unset), releasing each wake's pod
// but the last before the next. A container the kernel killed for memory (OOMKilled) fails the
// proof, naming it. The first and cold starts' claims must name no data source, and each wake's
// must name the warm snapshot. It writes each start's workspace-init log to LEGION_E2E_WORK
// (`<start>-workspace-init.log`, and the warm fill's `fill-workspace-init.log`) and, one `<key>
// <value>` line each, to LEGION_E2E_RESULT what readStart and makeWarmSnapshot read, under the
// prefixes `first-`, `cold-`, `fill-`, `wake<n>-` for each wake n but the last, and `wake-` for
// the last, whose pod stays up for the script's reads, then `wakes` and the issue.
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
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithTimeout(context.Background(), warmWakeLiveBound(wakes))
	defer cancel()

	path := writeKindLiveConfig(t, filepath.Join(work, "warm-wake"), warmWakeLiveProject, env["LEGION_E2E_STREAM_HOST"],
		env["LEGION_E2E_IMAGE"], env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], warmWakeLiveStorageClass, warmWakeLiveBlock)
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
	start := func(name string) startReading {
		started := time.Now()
		pod := awaitRolesRunning(roots, launchWithin(roots, warmWakeLiveIssue, warmWakeLiveWait), 2*time.Minute)
		fmt.Printf("ok %s start: launched %s/%s for %s on %s in %s: runtimeClassName %s, node %s\n", name, pod.Namespace, pod.Name, warmWakeLiveIssue, repo,
			time.Since(started).Round(time.Second), liveString(pod.Spec.RuntimeClassName), pod.Spec.NodeName)
		if liveString(pod.Spec.RuntimeClassName) != "gvisor" {
			t.Errorf("pod %s runs under %q, want gvisor", pod.Name, liveString(pod.Spec.RuntimeClassName))
		}
		reading := readStart(roots, pod, name, work)
		refuseOutOfMemory(ctx, roots)
		reading.record(&result, name)
		return reading
	}

	authorize := func(context.Context) (bool, error) { return true, nil }
	// release ends the start's pod through the runtime and waits until the volume its claim was
	// bound to is gone: the CSI hostpath driver serves one call at a time, and its delete of a
	// volume of a whole crates.io-index checkout takes minutes, which the next start's claim would
	// otherwise wait on and count as its own.
	release := func(started startReading) {
		released := time.Now()
		if took, err := roots.rt.ReleaseIssue(ctx, warmWakeLiveIssue, warmWakeLiveIssue, authorize, nil); err != nil || !took {
			t.Fatalf("release %s, whose pod is %s: %v (released %t)", warmWakeLiveIssue, started.pod, err, took)
		}
		if _, err := roots.clients.CoreV1().Pods(roots.namespace).Get(ctx, started.pod, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("pod %s after the release of %s: %v, want it gone", started.pod, warmWakeLiveIssue, err)
		}
		fmt.Printf("ok ended pod %s through the runtime's release of %s in %s\n", started.pod, warmWakeLiveIssue, time.Since(released).Round(time.Second))
		deleting := time.Now()
		awaitLive(ctx, t, "the volume "+started.volume+" of pod "+started.pod+" to be deleted", func() (bool, error) {
			_, err := roots.clients.CoreV1().PersistentVolumes().Get(ctx, started.volume, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return true, nil
			}
			return false, err
		})
		fmt.Printf("ok the volume %s of pod %s is deleted, %s after the release\n", started.volume, started.pod, time.Since(deleting).Round(time.Second))
	}
	// The first start's launch makes the repository cache, so its workspace-init waits on the
	// cache's own fill. The cold start the wakes are held against is the second, on the idle cache,
	// as the issue-pod start proof measures its second pod.
	for _, name := range []string{"first", "cold"} {
		reading := start(name)
		if reading.dataSource != "" {
			t.Fatalf("the %s start's claim %s is made from %s, want an empty volume: no warm snapshot existed", name, reading.claim, reading.dataSource)
		}
		if name == "first" {
			waited := time.Now()
			cache := roots.awaitCache(warmWakeLiveWait)
			fmt.Printf("ok the repository cache %s of %s is Ready at %s after %s\n", cache.Sandbox, repo, cache.Address, time.Since(waited).Round(time.Second))
		}
		release(reading)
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
			release(wake)
		}
	}
	fmt.Fprintf(&result, "wakes %d\nissue %s\n", wakes, warmWakeLiveIssue)
	if err := os.WriteFile(env["LEGION_E2E_RESULT"], []byte(result.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// startReading is what the driver reads of one start's pod as the API server holds it once its
// roles container runs: the pod, its issue claim, the volume that claim is bound to and the
// VolumeSnapshot it names as its data source ("" for none); the run of its workspace-init, its
// finishedAt less its startedAt; the time from its creation to its roles container's start and to
// its workspace-init's start; and the time from its claim's creation to its volume's, which on the
// CSI hostpath driver is the restore of a snapshot's copy.
type startReading struct {
	pod, claim, volume, dataSource             string
	run, createToRoles, createToInit, toVolume time.Duration
}

func (s startReading) record(result *strings.Builder, name string) {
	dataSource := s.dataSource
	if dataSource == "" {
		dataSource = "none"
	}
	fmt.Fprintf(result, "%[1]s-pod %[2]s\n%[1]s-claim %[3]s\n%[1]s-volume %[4]s\n%[1]s-data-source %[5]s\n%[1]s-run %[6]d\n%[1]s-create-to-roles %[7]d\n%[1]s-create-to-init %[8]d\n%[1]s-claim-to-volume %[9]d\n",
		name, s.pod, s.claim, s.volume, dataSource, int64(s.run/time.Second), int64(s.createToRoles/time.Second), int64(s.createToInit/time.Second), int64(s.toVolume/time.Second))
}

// readStart reads pod, started as name, and writes its workspace-init log to
// `<dir>/<name>-workspace-init.log`. A workspace-init the kubelet restarted is two provisions,
// the second on what the first left, so it fails the proof.
func readStart(roots *liveRoots, pod *corev1.Pod, name, dir string) startReading {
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
	reading := startReading{pod: pod.Name, claim: claimName, volume: volumeName,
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
	roles := liveContainerStatus(t, pod, pod.Status.ContainerStatuses, runtime.IssuePodContainer)
	reading.run = ended.FinishedAt.Sub(ended.StartedAt.Time)
	reading.createToRoles = roles.State.Running.StartedAt.Sub(pod.CreationTimestamp.Time)
	reading.createToInit = ended.StartedAt.Sub(pod.CreationTimestamp.Time)
	log := podLog(roots, pod.Name, issuePodStartLiveInit)
	if err := os.WriteFile(filepath.Join(dir, name+"-workspace-init.log"), log, 0o600); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("ok %s start: pod %s's claim %s (data source %q) is bound to volume %s %s after the claim; %s ran %s, from %s to %s; created %s, %s started %s after, roles started %s after\n",
		name, pod.Name, claimName, reading.dataSource, volumeName, reading.toVolume, issuePodStartLiveInit, reading.run,
		ended.StartedAt.UTC().Format(time.RFC3339), ended.FinishedAt.UTC().Format(time.RFC3339), pod.CreationTimestamp.UTC().Format(time.RFC3339),
		issuePodStartLiveInit, reading.createToInit, reading.createToRoles)
	return reading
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
	// The CSI snapshotter retries a snapshot its driver did not take within its timeout and records
	// each try's error; each new error is printed once.
	var restore, reported string
	awaitLive(ctx, t, "the warm snapshot "+fill.Snapshot.GetName()+" to be ready to use", func() (bool, error) {
		held, err := snapshots.Get(ctx, fill.Snapshot.GetName(), metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if message, found, _ := unstructured.NestedString(held.Object, "status", "error", "message"); found && message != reported {
			reported = message
			fmt.Printf("   the warm snapshot %s reports, while the snapshotter retries: %s\n", held.GetName(), message)
		}
		ready, _, _ := unstructured.NestedBool(held.Object, "status", "readyToUse")
		restore, _, _ = unstructured.NestedString(held.Object, "status", "restoreSize")
		return ready, nil
	})
	ready := time.Since(created)
	bound, err := core.PersistentVolumeClaims(roots.namespace).Get(ctx, fill.Claim.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the warm fill's claim %s: %v", fill.Claim.Name, err)
	}
	if err := core.PersistentVolumeClaims(roots.namespace).Delete(ctx, fill.Claim.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete the warm fill's claim %s: %v", fill.Claim.Name, err)
	}
	// As release does for a start's volume: the first wake's claim would otherwise wait on the CSI
	// hostpath driver's delete of this one.
	awaitLive(ctx, t, "the warm fill's volume "+bound.Spec.VolumeName+" to be deleted", func() (bool, error) {
		_, err := core.PersistentVolumes().Get(ctx, bound.Spec.VolumeName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	})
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
