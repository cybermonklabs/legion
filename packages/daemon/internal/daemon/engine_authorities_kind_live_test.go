//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

const (
	engineOwnerMessage     = "may evict only pods labelled legion.dev/project="
	engineUIDMessage       = "deleteOptions.preconditions.uid does not match the pod's UID"
	engineMissingMessage   = "eviction must set deleteOptions.preconditions.uid"
	engineNamespaceMessage = "may evict pods only in namespace"
	engineNoParamsMessage  = "no params found"
)

const engineStopAPIServer = `found=0
for p in /proc/[0-9]*; do
  if [ "$(cat "$p/comm" 2>/dev/null)" = kube-apiserver ]; then kill -KILL "${p#/proc/}" && found=1; fi
done
test "$found" = 1`

func engineUndecided(code int, body string) bool {
	if code == 0 || code == http.StatusUnauthorized || code >= http.StatusInternalServerError || code == http.StatusTooManyRequests {
		return true
	}
	return strings.Contains(body, "not yet ready") || strings.Contains(body, "not yet synced")
}

//nolint:paralleltest // The kind cases share the daemon's service account, one API server and fixture process environment.
func TestEngineAuthoritiesKind(t *testing.T) {
	fixtureenv.Live(t)
	driverLog := os.Getenv(liveDaemonLogEnv)
	if driverLog == "" {
		t.Fatal("the kind runner must supply an evidence directory")
	}
	t.Run("installed-ownership", func(t *testing.T) {
		r, _, kube := startImageDriftCase(t, driverLog, true)
		defer r.writeReport()
		a := newEngineAdmission(t, r, kube)
		a.ownership()
	})
	t.Run("cold-cache", func(t *testing.T) {
		r, kube := startEngineAdmission(t, driverLog)
		defer r.writeReport()
		a := newEngineAdmission(t, r, kube)
		a.coldCache()
	})
	t.Run("absent-target", func(t *testing.T) {
		r, kube := startEngineAdmission(t, driverLog)
		defer r.writeReport()
		a := newEngineAdmission(t, r, kube)
		a.absentTarget()
	})
	t.Run("permitted-retry", func(t *testing.T) { enginePermittedRetry(t, driverLog) })
	for _, state := range []struct {
		name            string
		replace, noRead bool
	}{
		{name: "same-uid"},
		{name: "successor-uid", replace: true},
		{name: "failed-read", noRead: true},
	} {
		t.Run("refused-"+state.name, func(t *testing.T) { engineRefusal(t, driverLog, state.name, state.replace, state.noRead) })
	}
	t.Run("workspace-backends", engineAuthoritiesBackends)
}

type engineEviction struct {
	Case         string     `json:"case"`
	At           time.Time  `json:"at"`
	Project      string     `json:"project"`
	Account      string     `json:"account"`
	Policy       string     `json:"policy"`
	Namespace    string     `json:"namespace"`
	Pod          string     `json:"pod"`
	Owner        string     `json:"owner"`
	Image        string     `json:"image"`
	LiveUID      string     `json:"liveUid"`
	RequestedUID string     `json:"requestedUid"`
	DryRun       bool       `json:"dryRun"`
	Status       int        `json:"status"`
	Response     string     `json:"response"`
	After        string     `json:"after,omitempty"`
	Server       string     `json:"server,omitempty"`
	ServerBefore string     `json:"serverBefore,omitempty"`
	Down         *time.Time `json:"down,omitempty"`
	Undecided    int        `json:"undecided,omitempty"`
	Waiting      []string   `json:"waiting,omitempty"`
}

type engineAdmission struct {
	t    *testing.T
	r    *upgradeRun
	kube *imageDriftKubernetes
	mu   sync.Mutex
	seen []engineEviction
}

func startEngineAdmission(t *testing.T, driverLog string) (*upgradeRun, *imageDriftKubernetes) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(driverLog), filepath.Base(t.Name()))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(liveDaemonLogEnv, filepath.Join(dir, "daemon.log"))
	r := newUpgradeRun(t)
	kube := observeImageDriftKubernetes(t, r)
	return r, kube
}

func newEngineAdmission(t *testing.T, r *upgradeRun, kube *imageDriftKubernetes) *engineAdmission {
	t.Helper()
	a := &engineAdmission{t: t, r: r, kube: kube}
	t.Cleanup(func() {
		a.mu.Lock()
		body, err := json.MarshalIndent(a.seen, "", "  ")
		a.mu.Unlock()
		if err == nil {
			err = os.WriteFile(filepath.Join(r.evidence, "engine-authorities.json"), body, 0o600)
		}
		if err != nil {
			t.Error(err)
		}
	})
	return a
}

func (a *engineAdmission) pod(s *upgradeStep, namespace, name string, labels map[string]string) *corev1.Pod {
	ctx := a.r.t.Context()
	pods := a.r.kube.CoreV1().Pods(namespace)
	pod, err := pods.Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "worker", Image: a.r.images[0], Command: []string{"/bin/sleep", "900"}}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		s.fail("make disposable pod %s/%s: %v", namespace, name, err)
	}
	a.t.Cleanup(func() {
		_ = pods.Delete(context.Background(), pod.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &pod.UID}})
	})
	s.await(2*time.Minute, "the disposable running pod "+namespace+"/"+name, func() (bool, string) {
		live, err := pods.Get(ctx, name, metav1.GetOptions{})
		return err == nil && live.UID == pod.UID && live.Status.Phase == corev1.PodRunning, fmt.Sprintf("%+v %v", live.Status.Phase, err)
	})
	return pod
}

func (a *engineAdmission) namespace(s *upgradeStep, name string) {
	ctx := a.r.t.Context()
	if _, err := a.r.kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{}); err != nil {
		s.fail("make disposable namespace %s: %v", name, err)
	}
	a.t.Cleanup(func() { _ = a.r.kube.CoreV1().Namespaces().Delete(context.Background(), name, metav1.DeleteOptions{}) })
}

func (a *engineAdmission) record(s *upgradeStep, seen engineEviction) {
	seen.Project, seen.Account, seen.Policy = a.kube.project, a.kube.account, a.kube.policyName()
	a.mu.Lock()
	a.seen = append(a.seen, seen)
	a.mu.Unlock()
	s.note("%s: project=%s account=%s pod=%s/%s owner=%q image=%s liveUID=%q requestedUID=%q dryRun=%t HTTP=%d after=%s server=%s response=%s",
		seen.Case, seen.Project, seen.Account, seen.Namespace, seen.Pod, seen.Owner, seen.Image, seen.LiveUID, seen.RequestedUID,
		seen.DryRun, seen.Status, seen.After, seen.Server, seen.Response)
}

func (a *engineAdmission) decided(code int, body string, want int, message string) bool {
	return code == want && strings.Contains(body, message) && (want != http.StatusForbidden || strings.Contains(body, a.kube.policyName()))
}

func engineEvictionOf(name string, pod *corev1.Pod, uid types.UID, dryRun bool) engineEviction {
	seen := engineEviction{Case: name, At: time.Now().UTC(), Namespace: pod.Namespace, Pod: pod.Name,
		Owner: pod.Labels[imageDrift403OwnerLabel], LiveUID: string(pod.UID), RequestedUID: string(uid), DryRun: dryRun}
	if len(pod.Spec.Containers) != 0 {
		seen.Image = pod.Spec.Containers[0].Image
	}
	return seen
}

func (a *engineAdmission) expect(s *upgradeStep, name string, pod *corev1.Pod, uid types.UID, dryRun bool, want int, message string) {
	seen := engineEvictionOf(name, pod, uid, dryRun)
	code, body := a.kube.requestEviction(a.r.t.Context(), pod.Namespace, pod.Name, uid, dryRun)
	seen.Status, seen.Response = code, strings.TrimSpace(body)
	if !a.decided(code, body, want, message) {
		a.record(s, seen)
		s.fail("%s: wanted HTTP %d containing %q, got HTTP %d: %s", name, want, message, code, seen.Response)
	}
	seen.After = a.after(s, name, pod, !dryRun && want == http.StatusCreated)
	a.record(s, seen)
}

func (a *engineAdmission) after(s *upgradeStep, name string, pod *corev1.Pod, gone bool) string {
	if pod.UID == "" {
		return ""
	}
	ctx := a.r.t.Context()
	pods := a.r.kube.CoreV1().Pods(pod.Namespace)
	if gone {
		s.await(time.Minute, name+" to remove the target UID", func() (bool, string) {
			live, err := pods.Get(ctx, pod.Name, metav1.GetOptions{})
			return apierrors.IsNotFound(err) || err == nil && live.UID != pod.UID, fmt.Sprint(err)
		})
		return "absent"
	}
	live, err := pods.Get(ctx, pod.Name, metav1.GetOptions{})
	if err != nil || live.UID != pod.UID || live.DeletionTimestamp != nil {
		s.fail("%s: the refused target %s/%s UID %s did not stay: %+v %v", name, pod.Namespace, pod.Name, pod.UID, live, err)
	}
	return "remains"
}

func (a *engineAdmission) ownership() {
	r, ns, k := a.r, roleProfileNamespace, a.kube
	own := map[string]string{imageDrift403OwnerLabel: k.project}
	const other = "engine-authorities-other"
	var worker, evictable, kept, foreign, unknown, elsewhere *corev1.Pod
	r.step("disposable-targets-beside-the-live-worker", func(s *upgradeStep) {
		live, err := r.kube.CoreV1().Pods(ns).Get(r.t.Context(), r.pod1.Name, metav1.GetOptions{})
		if err != nil || string(live.UID) != r.pod1.UID || live.DeletionTimestamp != nil || live.Labels[imageDrift403OwnerLabel] != k.project {
			s.fail("read the daemon's live worker %s under its owner label %s: %+v %v", r.pod1.UID, k.project, live, err)
		}
		if owner := metav1.GetControllerOf(live); owner == nil || owner.Kind != "Sandbox" {
			s.fail("the daemon's live worker %s has controller %v, want its Sandbox", live.UID, owner)
		}
		worker = live
		a.namespace(s, other)
		evictable = a.pod(s, ns, "engine-own-evictable", own)
		kept = a.pod(s, ns, "engine-own-kept", own)
		foreign = a.pod(s, ns, r.pod1.Name+"-foreign", map[string]string{imageDrift403OwnerLabel: "foreign"})
		unknown = a.pod(s, ns, r.pod1.Name+"-unknown", nil)
		elsewhere = a.pod(s, other, "engine-own-elsewhere", own)
		s.note("the daemon account %s of project %s, live worker %s/%s uid=%s image=%s", k.account, k.project, ns, worker.Name, worker.UID, worker.Spec.Containers[0].Image)
	})
	r.step("ownership-and-uid-decide-each-disposable-target", func(s *upgradeStep) {
		a.expect(s, "allowed-owner-and-uid", evictable, evictable.UID, false, http.StatusCreated, "")
		a.expect(s, "foreign-owner-with-correct-uid", foreign, foreign.UID, false, http.StatusForbidden, engineOwnerMessage)
		a.expect(s, "unknown-owner-with-correct-uid", unknown, unknown.UID, false, http.StatusForbidden, engineOwnerMessage)
		a.expect(s, "missing-uid", kept, "", false, http.StatusForbidden, engineMissingMessage)
		a.expect(s, "wrong-uid", kept, foreign.UID, false, http.StatusForbidden, engineUIDMessage)
	})
	r.step("the-namespace-fence-refuses-an-own-pod-elsewhere", func(s *upgradeStep) {
		a.expect(s, "other-namespace", elsewhere, elsewhere.UID, false, http.StatusForbidden, engineNamespaceMessage)
	})
	r.step("the-live-worker-is-evictable-only-by-its-own-uid", func(s *upgradeStep) {
		a.expect(s, "live-worker-with-its-uid", worker, worker.UID, true, http.StatusCreated, "")
		a.expect(s, "live-worker-with-another-uid", worker, foreign.UID, true, http.StatusForbidden, engineUIDMessage)
		a.expect(s, "live-worker-without-uid", worker, "", true, http.StatusForbidden, engineMissingMessage)
	})
	r.step("absent-target-and-same-name-successor", func(s *upgradeStep) {
		pods := r.kube.CoreV1().Pods(ns)
		zero := int64(0)
		if err := pods.Delete(r.t.Context(), kept.Name, metav1.DeleteOptions{
			GracePeriodSeconds: &zero, Preconditions: &metav1.Preconditions{UID: &kept.UID},
		}); err != nil {
			s.fail("remove the kept pod %s: %v", kept.UID, err)
		}
		s.await(time.Minute, "the kept pod to be absent", func() (bool, string) {
			_, err := pods.Get(r.t.Context(), kept.Name, metav1.GetOptions{})
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
		absent := kept.DeepCopy()
		absent.UID = ""
		a.expect(s, "absent-target", absent, kept.UID, false, http.StatusNotFound, "")
		successor := a.pod(s, ns, kept.Name, own)
		if successor.UID == kept.UID {
			s.fail("the same-name successor kept UID %s", kept.UID)
		}
		s.await(30*time.Second, "the policy to read the same-name successor", func() (bool, string) {
			code, body := k.requestEviction(r.t.Context(), ns, successor.Name, kept.UID, true)
			return a.decided(code, body, http.StatusForbidden, engineUIDMessage), fmt.Sprintf("HTTP %d %s", code, body)
		})
		a.expect(s, "same-name-successor-with-original-uid", successor, kept.UID, false, http.StatusForbidden, engineUIDMessage)
	})
	r.step("removed-binding-control-lets-the-foreign-request-through", func(s *upgradeStep) {
		if err := imageDriftKubectl(r, "", "delete", "validatingadmissionpolicybinding", k.policyName()); err != nil {
			s.fail("remove the installed admission binding for the isolated control: %v", err)
		}
		s.await(30*time.Second, "the server without the binding to let the foreign request through in dry-run", func() (bool, string) {
			code, body := k.requestEviction(r.t.Context(), ns, foreign.Name, foreign.UID, true)
			return code == http.StatusCreated, fmt.Sprintf("HTTP %d %s", code, body)
		})
		a.expect(s, "removed-binding-allows-foreign-uid", foreign, foreign.UID, false, http.StatusCreated, "")
		if err := k.installPolicy(r, ns); err != nil {
			s.fail("restore the installed admission policy and binding: %v", err)
		}
		again := a.pod(s, ns, r.pod1.Name+"-foreign", map[string]string{imageDrift403OwnerLabel: "foreign"})
		s.await(30*time.Second, "the restored binding to refuse the foreign worker in dry-run", func() (bool, string) {
			code, body := k.requestEviction(r.t.Context(), ns, again.Name, again.UID, true)
			return a.decided(code, body, http.StatusForbidden, engineOwnerMessage), fmt.Sprintf("HTTP %d %s", code, body)
		})
		a.expect(s, "restored-binding-refuses-foreign-uid", again, again.UID, false, http.StatusForbidden, engineOwnerMessage)
	})
}

func (a *engineAdmission) apiServer() (corev1.Pod, string, error) {
	pods, err := a.r.kube.CoreV1().Pods("kube-system").List(a.r.t.Context(), metav1.ListOptions{LabelSelector: "component=kube-apiserver"})
	if err != nil {
		return corev1.Pod{}, "", err
	}
	if len(pods.Items) != 1 {
		return corev1.Pod{}, "", fmt.Errorf("found %d API server pods, want one", len(pods.Items))
	}
	pod := pods.Items[0]
	for _, c := range pod.Status.ContainerStatuses {
		if c.Name == "kube-apiserver" && c.State.Running != nil && c.Ready {
			return pod, c.ContainerID, nil
		}
	}
	return pod, "", nil
}

func (a *engineAdmission) stopServer(s *upgradeStep) (string, time.Time) {
	ctx := a.r.t.Context()
	server, before, err := a.apiServer()
	if err != nil || before == "" {
		s.fail("read the running API server before its restart: %+v %v", server.Status.ContainerStatuses, err)
	}
	privileged, root := true, int64(0)
	pods := a.r.kube.CoreV1().Pods("kube-system")
	stop, err := pods.Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "engine-cold-cache-"},
		Spec: corev1.PodSpec{
			NodeName: server.Spec.NodeName, HostPID: true, RestartPolicy: corev1.RestartPolicyNever,
			Tolerations: []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
			Containers: []corev1.Container{{
				Name: "stop-api-server", Image: a.r.images[0], Command: []string{"/bin/sh", "-c", engineStopAPIServer},
				SecurityContext: &corev1.SecurityContext{Privileged: &privileged, RunAsUser: &root},
			}},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		s.fail("start the pod that stops the API server process: %v", err)
	}
	a.t.Cleanup(func() { _ = pods.Delete(context.Background(), stop.Name, metav1.DeleteOptions{}) })
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(50 * time.Millisecond) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.kube.endpoint+"/readyz", nil)
		if err != nil {
			s.fail("build the API server readiness request: %v", err)
		}
		resp, err := a.kube.client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return before, time.Now().UTC()
		}
		if time.Now().After(deadline) {
			s.fail("the API server container %s still accepted connections 2m after pod %s was started to stop it: %v", before, stop.Name, err)
		}
	}
}

func (a *engineAdmission) firstLookup(s *upgradeStep, name string, pod *corev1.Pod, uid types.UID, want int, message string) {
	before, down := a.stopServer(s)
	seen := engineEvictionOf(name, pod, uid, false)
	seen.ServerBefore, seen.Down = before, &down
	var code int
	var body string
	waiting := map[string]bool{}
	for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
		code, body = a.kube.requestEviction(a.r.t.Context(), pod.Namespace, pod.Name, uid, false)
		if !engineUndecided(code, body) {
			break
		}
		seen.Undecided++
		answer := fmt.Sprintf("HTTP %d %s", code, strings.TrimSpace(body))
		if !waiting[answer] && len(waiting) < 20 {
			waiting[answer] = true
			seen.Waiting = append(seen.Waiting, answer)
		}
		if time.Now().After(deadline) {
			s.fail("%s: the API server stopped at %s gave no admission decision within 4m; the last answer: %s", name, down.Format(time.RFC3339Nano), answer)
		}
	}
	seen.At, seen.Status, seen.Response = time.Now().UTC(), code, strings.TrimSpace(body)
	seen.Server = s.await(4*time.Minute, "the kubelet to report the new API server container after "+before, func() (bool, string) {
		_, id, err := a.apiServer()
		if err != nil || id == "" || id == before {
			return false, fmt.Sprintf("container %q: %v", id, err)
		}
		return true, id
	})
	if !a.decided(code, body, want, message) {
		a.record(s, seen)
		s.fail("%s: the first decision after the API server restarted (%s stopped at %s, %s answered after %d undecided tries) was HTTP %d, want HTTP %d containing %q: %s",
			name, before, down.Format(time.RFC3339Nano), seen.Server, seen.Undecided, code, want, message, seen.Response)
	}
	seen.After = a.after(s, name, pod, want == http.StatusCreated)
	a.record(s, seen)
}

func (a *engineAdmission) coldCache() {
	r, ns, k := a.r, roleProfileNamespace, a.kube
	own := map[string]string{imageDrift403OwnerLabel: k.project}
	var allowed, kept, foreign *corev1.Pod
	r.step("live-targets-under-the-installed-policy", func(s *upgradeStep) {
		allowed = a.pod(s, ns, "engine-cold-allowed", own)
		kept = a.pod(s, ns, "engine-cold-kept", own)
		foreign = a.pod(s, ns, "engine-cold-foreign", map[string]string{imageDrift403OwnerLabel: "foreign"})
		s.note("targets under account %s of project %s: allowed %s uid=%s, kept %s uid=%s, foreign %s uid=%s",
			k.account, k.project, allowed.Name, allowed.UID, kept.Name, kept.UID, foreign.Name, foreign.UID)
	})
	r.step("allowed-owner-and-uid-on-an-empty-cache", func(s *upgradeStep) {
		a.firstLookup(s, "cold-allowed-owner-and-uid", allowed, allowed.UID, http.StatusCreated, "")
	})
	r.step("foreign-owner-on-an-empty-cache", func(s *upgradeStep) {
		a.firstLookup(s, "cold-foreign-owner-with-correct-uid", foreign, foreign.UID, http.StatusForbidden, engineOwnerMessage)
	})
	r.step("wrong-uid-on-an-empty-cache", func(s *upgradeStep) {
		a.firstLookup(s, "cold-wrong-uid", kept, foreign.UID, http.StatusForbidden, engineUIDMessage)
	})
}

func (a *engineAdmission) absentTarget() {
	r, ns, k := a.r, roleProfileNamespace, a.kube
	r.step("truly-absent-target-among-live-pods", func(s *upgradeStep) {
		live := a.pod(s, ns, "engine-absent-neighbour", map[string]string{imageDrift403OwnerLabel: k.project})
		name := "engine-absent-" + upgradeHex(r.t, 4)
		if _, err := r.kube.CoreV1().Pods(ns).Get(r.t.Context(), name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			s.fail("the absent target %s/%s exists or could not be read: %v", ns, name, err)
		}
		uid := types.UID("00000000-0000-4000-8000-" + upgradeHex(r.t, 6))
		a.expect(s, "truly-absent-target", &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}, uid, false, http.StatusNotFound, "")
		if _, err := r.kube.CoreV1().Pods(ns).Get(r.t.Context(), name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			s.fail("the absent target %s/%s appeared after the request: %v", ns, name, err)
		}
		a.after(s, "truly-absent-target neighbour", live, false)
	})
	r.step("empty-namespace-has-no-parameters", func(s *upgradeStep) {
		const empty = "engine-authorities-empty"
		a.namespace(s, empty)
		if err := k.installPolicy(r, empty); err != nil {
			s.fail("install the policy for the empty namespace: %v", err)
		}
		a.t.Cleanup(func() {
			if err := k.installPolicy(r, ns); err != nil {
				a.t.Error(err)
			}
		})
		target := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: empty, Name: "engine-absent"}}
		uid := types.UID("00000000-0000-4000-8000-" + upgradeHex(r.t, 6))
		s.await(30*time.Second, "the empty namespace's binding to find no parameter", func() (bool, string) {
			code, body := k.requestEviction(r.t.Context(), empty, target.Name, uid, true)
			return code == http.StatusUnprocessableEntity || code == http.StatusNotFound, fmt.Sprintf("HTTP %d %s", code, body)
		})
		a.expect(s, "empty-namespace", target, uid, false, http.StatusUnprocessableEntity, engineNoParamsMessage)
	})
}

func enginePermittedRetry(t *testing.T, driverLog string) {
	t.Helper()
	r, wire, kube := startImageDriftCase(t, driverLog, true)
	defer r.writeReport()
	r.step("ordinary-drift-keeps-original-pod-and-active-turn", func(s *upgradeStep) {
		r.heldRequest = r.model.holding()
		if r.heldRequest == 0 {
			s.fail("the original turn ended before the worker image changed")
		}
		r.d.stop()
		bootImageDrift(s, r.images[1], wire, kube)
		r.sameProcess(s)
		r.noRound(s)
		r.resume(s)
		r.stands(s)
	})
	r.step("arm-pod-disruption-budget", holdImageDriftBudget)
	var notBefore time.Time
	r.step("controller-makes-the-image-update-due", func(s *upgradeStep) {
		notBefore = *r.requestImageDriftRound(s).OpenedAt
		r.taskKept(s)
	})
	r.step("original-process-exits", r.exitOriginal)
	r.step("budget-refuses-and-daemon-retries-the-original-uid", func(s *upgradeStep) {
		path := "/api/v1/namespaces/" + roleProfileNamespace + "/pods/" + r.pod1.Name + "/eviction"
		s.await(3*time.Minute, "two refusals of the original UID by the disruption budget after admission", func() (bool, string) {
			refused := 0
			calls := kube.evictions()
			for _, call := range calls {
				if call.Path != path || call.UID != r.pod1.UID || call.Account != kube.account || call.Project != kube.project {
					s.fail("the daemon's eviction request named pod %s UID %q under %s (HTTP %d), want the original %s UID %q under %s",
						call.Pod, call.UID, call.Account, call.Status, r.pod1.Name, r.pod1.UID, kube.account)
				}
				if call.Status == http.StatusForbidden {
					s.fail("the installed admission refused the daemon's eviction of the original UID: %+v", call)
				}
				if call.Status == http.StatusTooManyRequests {
					refused++
				}
			}
			return refused >= 2, fmt.Sprintf("API server eviction calls %+v", calls)
		})
		liftImageDriftBudget(s, kube, false, notBefore)
	})
	r.step("kubernetes-evicts-original-before-replacement", r.awaitEviction)
	r.step("eviction-request-names-only-the-original-uid", kube.assertEviction)
	r.step("successor-takes-its-first-turn", r.successor)
	r.step("no-other-eviction-through-the-successor-turn", kube.assertEviction)
}

type engineRefusalReceipt struct {
	Case        string                  `json:"case"`
	Project     string                  `json:"project"`
	Account     string                  `json:"account"`
	Policy      string                  `json:"policy"`
	Pod         string                  `json:"pod"`
	Original    types.UID               `json:"original"`
	Successor   types.UID               `json:"successor,omitempty"`
	Kept        types.UID               `json:"kept"`
	Disposition string                  `json:"disposition"`
	Eviction    imageDriftRefusalCall   `json:"eviction"`
	Review      imageDriftRefusalCall   `json:"review"`
	Read        imageDriftRefusalCall   `json:"read"`
	Attempts    int                     `json:"attempts"`
	Accepted    int                     `json:"accepted"`
	Suspended   int                     `json:"suspended"`
	Deleted     int                     `json:"deleted"`
	Released    int                     `json:"released"`
	Replaced    int                     `json:"replaced"`
	Verdicts    []map[string]any        `json:"verdicts"`
	Calls       []imageDriftRefusalCall `json:"calls"`
}

func engineRefusal(t *testing.T, driverLog, name string, replace, noRead bool) {
	t.Helper()
	r, wire, kube := startImageDriftCase(t, driverLog, true)
	defer r.writeReport()
	r.step("boot-the-upgrade-and-resume-the-original-worker", func(s *upgradeStep) {
		r.heldRequest = r.model.holding()
		if r.heldRequest == 0 {
			s.fail("the original turn ended before the image changed")
		}
		r.d.stop()
		bootImageDrift(s, r.images[1], wire, kube)
		r.noRound(s)
		r.resume(s)
	})
	var refusal *imageDriftRefusal
	r.step("arm-the-installed-eviction-refusal", func(s *upgradeStep) {
		refusal = observeImageDriftRefusal(s, kube, replace, noRead)
	})
	r.step("controller-makes-the-image-update-due", func(s *upgradeStep) {
		refusal.originalRound = r.requestImageDriftRound(s)
		r.taskKept(s)
	})
	r.step("original-process-exits", func(s *upgradeStep) {
		r.exitOriginal(s)
		close(refusal.exited)
	})
	r.step("eviction-refusal-"+name, refusal.prove)
	r.step("refusal-joined-to-the-fresh-read-"+name, func(s *upgradeStep) { engineRefusalJoin(s, kube, refusal, name) })
}

func engineRefusalJoin(s *upgradeStep, kube *imageDriftKubernetes, p *imageDriftRefusal, name string) {
	r := s.r
	calls, successor := p.snapshot()
	attempts := p.attempts(calls)
	if len(attempts) == 0 {
		s.fail("no eviction attempt of %s was recorded", p.original.UID)
	}
	receipt := engineRefusalReceipt{Case: name, Project: kube.project, Account: kube.account, Policy: p.policy, Pod: p.original.Name,
		Original: p.original.UID, Eviction: attempts[0].eviction, Review: attempts[0].review, Read: attempts[0].pod,
		Attempts: len(attempts), Calls: calls}
	if successor != nil {
		receipt.Successor = successor.UID
	}
	for _, call := range calls {
		switch {
		case call.Path == p.podPath+"/eviction" && (call.Status == http.StatusOK || call.Status == http.StatusCreated):
			receipt.Accepted++
		case call.Path == p.sandboxPath && call.Method == http.MethodPatch && call.Mode == "Suspended" && call.Status == http.StatusOK:
			receipt.Suspended++
		}
	}
	for _, call := range kube.operations() {
		if call.Method == http.MethodDelete && (call.Path == p.podPath || call.Path == p.sandboxPath) {
			receipt.Deleted++
		}
	}
	receipt.Released = receipt.Accepted + receipt.Suspended + receipt.Deleted
	logs := r.d.logs.String()
	replacements := map[string]bool{}
	for _, line := range loggedMessages(r.t, logs, imageDrift403Replaced) {
		if line["pod"] == p.original.Name && line["uid"] == string(p.original.UID) {
			successor, _ := line["successor"].(string)
			replacements[successor] = true
			receipt.Verdicts = append(receipt.Verdicts, line)
		}
	}
	receipt.Replaced = len(replacements)
	for _, line := range loggedMessages(r.t, logs, imageDrift403Refused) {
		if line["pod"] == string(p.original.UID) {
			receipt.Verdicts = append(receipt.Verdicts, line)
		}
	}
	live, err := r.kube.CoreV1().Pods(p.original.Namespace).Get(r.t.Context(), p.original.Name, metav1.GetOptions{})
	if err != nil || live.DeletionTimestamp != nil {
		s.fail("read the pod that the refusal kept: %+v %v", live, err)
	}
	receipt.Kept = live.UID
	switch {
	case p.replace:
		receipt.Disposition = "successor-replaced"
	case p.noRead:
		receipt.Disposition = "refused-without-proof"
	default:
		receipt.Disposition = "refused-same-uid"
	}
	defer func() {
		body, err := json.MarshalIndent(receipt, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(r.evidence, "engine-refusal.json"), body, 0o600)
		}
		if err != nil {
			r.t.Error(err)
		}
	}()
	if receipt.Released != 0 {
		s.fail("the daemon released the refused target: accepted evictions %d, Sandbox suspensions %d, deletes %d", receipt.Accepted, receipt.Suspended, receipt.Deleted)
	}
	first := attempts[0]
	if first.eviction.UID != string(p.original.UID) || !p.admissionDenial(first.eviction.Status, first.eviction.Response) ||
		!first.review.Allowed || first.pod.Status == 0 || !first.eviction.At.Before(first.review.At) || !first.review.At.Before(first.pod.At) {
		s.fail("the denied request under %s is not joined to its permission review and fresh pod GET: %+v", kube.account, first)
	}
	if p.replace {
		if successor == nil || receipt.Kept != successor.UID || receipt.Kept == p.original.UID || first.pod.UID != string(successor.UID) || receipt.Replaced != 1 {
			s.fail("the fresh GET %s and the replaced verdicts %d do not name the live successor %v that was kept (%s)", first.pod.UID, receipt.Replaced, successor, receipt.Kept)
		}
	} else {
		if receipt.Kept != p.original.UID || receipt.Replaced != 0 || len(attempts) < 2 {
			s.fail("the refusal kept %s with %d replaced verdicts after %d attempts, want original %s kept, no replacement and a retry", receipt.Kept, receipt.Replaced, len(attempts), p.original.UID)
		}
		if p.noRead && (first.pod.Status != http.StatusUnauthorized || first.pod.Fault == "") || !p.noRead && (first.pod.Status != http.StatusOK || first.pod.UID != string(p.original.UID)) {
			s.fail("the fresh GET after the denial is %+v, want %s", first.pod, map[bool]string{true: "a failed read", false: "the original UID"}[p.noRead])
		}
	}
	s.note("joined: account=%s project=%s policy=%s denied eviction HTTP %d uid=%s at %s; review allowed=%t at %s; fresh GET HTTP %d uid=%q owner=%q image=%q fault=%q at %s",
		kube.account, kube.project, p.policy, first.eviction.Status, first.eviction.UID, first.eviction.At.Format(time.RFC3339Nano),
		first.review.Allowed, first.review.At.Format(time.RFC3339Nano), first.pod.Status, first.pod.UID, first.pod.Owner, first.pod.Image, first.pod.Fault,
		first.pod.At.Format(time.RFC3339Nano))
	s.note("disposition=%s kept=%s original=%s successor=%s attempts=%d replaced=%d released=%d (accepted=%d suspended=%d deleted=%d)",
		receipt.Disposition, receipt.Kept, receipt.Original, receipt.Successor, receipt.Attempts, receipt.Replaced, receipt.Released,
		receipt.Accepted, receipt.Suspended, receipt.Deleted)
}
