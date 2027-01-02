//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes/scheme"
)

const (
	imageDrift403ReviewPath = "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews"
	imageDrift403OwnerLabel = "legion.dev/project"
	imageDrift403OwnerCause = "may evict only pods labelled legion.dev/project="
	imageDrift403UIDCause   = "deleteOptions.preconditions.uid does not match the pod's UID"
	imageDrift403Refused    = "supervise: Kubernetes refused the eviction of this update round's pod, which stays; the next sweep asks again for the same pod"
	imageDrift403Replaced   = "sandbox runtime: an eviction the API server refused with 403 named a pod that a live successor has replaced; nothing is evicted"
	imageDrift403Admission  = "the daemon's role allows create on pods/eviction, so admission refused it"
)

//nolint:paralleltest // The kind arms share the service account and set fixture process environment.
func TestImageDriftRefusalKind(t *testing.T) {
	fixtureenv.Live(t)
	driverLog := os.Getenv(liveDaemonLogEnv)
	if driverLog == "" {
		t.Fatal("the kind runner must supply an evidence directory")
	}
	t.Run("admission", TestInstalledEvictionAdmissionKind)
	for _, state := range []struct {
		name            string
		replace, noRead bool
	}{
		{name: "same-uid"},
		{name: "successor-uid", replace: true},
		{name: "failed-read", noRead: true},
	} {
		t.Run(state.name, func(t *testing.T) {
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
				refusal = observeImageDriftRefusal(s, kube, state.replace, state.noRead)
			})
			r.step("controller-makes-the-image-update-due", func(s *upgradeStep) {
				refusal.originalRound = r.requestImageDriftRound(s)
				r.taskKept(s)
				r.snapshot(s, "round-open-between-turns")
			})
			r.step("original-process-exits", func(s *upgradeStep) {
				r.exitOriginal(s)
				close(refusal.exited)
			})
			r.step("eviction-refusal-"+state.name, refusal.prove)
		})
	}
}

type imageDriftRefusalCall struct {
	At         time.Time
	Method     string
	Path       string
	Status     int
	UID        string
	Owner      string
	Image      string
	Deleting   bool
	Mode       string
	Permission *authzv1.ResourceAttributes
	Allowed    bool
	Fault      string
	Response   string
}

type imageDriftRefusalAttempt struct {
	eviction, review, pod imageDriftRefusalCall
}

type imageDriftRefusal struct {
	kube                 *imageDriftKubernetes
	r                    *upgradeRun
	sandboxes            dynamic.ResourceInterface
	original             *corev1.Pod
	sandboxUID           types.UID
	originalRound        upgradeRound
	policy, cause        string
	podPath, sandboxPath string
	replace, noRead      bool
	exited               chan struct{}
	firstEviction        atomic.Bool
	failedRead           atomic.Bool
	mu                   sync.Mutex
	calls                []imageDriftRefusalCall
	successor            *corev1.Pod
}

func observeImageDriftRefusal(s *upgradeStep, kube *imageDriftKubernetes, replace, noRead bool) *imageDriftRefusal {
	r, ctx := s.r, s.r.t.Context()
	pod, err := r.kube.CoreV1().Pods(roleProfileNamespace).Get(ctx, r.pod1.Name, metav1.GetOptions{})
	if err != nil || string(pod.UID) != r.pod1.UID || pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || pod.Labels[imageDrift403OwnerLabel] != kube.project {
		s.fail("read the live original worker under its admission owner: pod=%+v error=%v", pod, err)
	}
	rc, err := kubeClient(config.Kubernetes{Kubeconfig: r.kubeconfig, Context: r.kubeContext})
	if err != nil {
		s.fail("read the disposable kind kubeconfig: %v", err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		s.fail("open the disposable kind Sandbox client: %v", err)
	}
	sandboxes := dyn.Resource(controllerSweepLiveSandboxes).Namespace(roleProfileNamespace)
	box, err := sandboxes.Get(ctx, pod.Name, metav1.GetOptions{})
	if err != nil || box.GetDeletionTimestamp() != nil || liveMode(box) == "Suspended" {
		s.fail("read the original worker's running Sandbox: sandbox=%+v error=%v", box, err)
	}
	owner := metav1.GetControllerOf(pod)
	if owner == nil || owner.UID != box.GetUID() {
		s.fail("the original pod's controller is %v, want Sandbox %s", owner, box.GetUID())
	}
	p := &imageDriftRefusal{
		kube: kube, r: r, sandboxes: sandboxes, original: pod, sandboxUID: box.GetUID(),
		policy: kube.policyName(), cause: imageDrift403UIDCause, replace: replace, noRead: noRead, exited: make(chan struct{}),
		podPath:     "/api/v1/namespaces/" + roleProfileNamespace + "/pods/" + pod.Name,
		sandboxPath: "/apis/agents.x-k8s.io/v1beta1/namespaces/" + roleProfileNamespace + "/sandboxes/" + pod.Name,
	}
	code, body := kube.requestEviction(ctx, pod.Namespace, pod.Name, pod.UID, true)
	if code != http.StatusCreated {
		s.fail("the matching live target did not pass the guide policy in dry-run: HTTP %d %s", code, body)
	}
	s.note("matching target dry-run: project=%s account=%s pod=%s/%s owner=%s image=%s uid=%s HTTP=%d",
		kube.project, kube.account, pod.Namespace, pod.Name, pod.Labels[imageDrift403OwnerLabel], pod.Spec.Containers[0].Image, pod.UID, code)
	if !replace {
		other := &imageDriftKubernetes{project: kube.project + "-refusal", account: kube.account, policy: kube.policy}
		p.policy, p.cause = other.policyName(), imageDrift403OwnerCause
		r.t.Cleanup(func() {
			if err := imageDriftKubectl(r, "", "delete", "validatingadmissionpolicybinding,validatingadmissionpolicy", other.policyName(), "--ignore-not-found"); err != nil {
				r.t.Error(err)
			}
		})
		if err := other.installPolicy(r, pod.Namespace); err != nil {
			s.fail("install the guide policy for a second project with the same disposable account: %v", err)
		}
		denial := s.await(30*time.Second, "the second project's guide policy to reject the original UID in dry-run", func() (bool, string) {
			code, body := kube.requestEviction(ctx, pod.Namespace, pod.Name, pod.UID, true)
			return p.admissionDenial(code, body), fmt.Sprintf("HTTP %d %s", code, body)
		})
		s.note("second project %s using account %s: %s", other.project, kube.account, denial)
	}
	kube.refusal.Store(p)
	r.t.Cleanup(func() {
		r.d.stop()
		calls, successor := p.snapshot()
		var newUID types.UID
		if successor != nil {
			newUID = successor.UID
		}
		body, err := json.MarshalIndent(struct {
			Project, Account, Policy, Pod, Owner, Image string
			Original, Successor                         types.UID
			Round                                       upgradeRound
			Calls                                       []imageDriftRefusalCall
		}{kube.project, kube.account, p.policy, pod.Name, pod.Labels[imageDrift403OwnerLabel], pod.Spec.Containers[0].Image,
			pod.UID, newUID, p.originalRound, calls}, "", "  ")
		if err == nil {
			err = os.WriteFile(filepath.Join(r.evidence, "eviction-refusal.json"), body, 0o600)
		}
		if err != nil {
			r.t.Error(err)
		}
	})
	return p
}

func (p *imageDriftRefusal) admissionDenial(status int, response string) bool {
	return status == http.StatusForbidden && strings.Contains(response, p.policy) && strings.Contains(response, p.cause)
}

func (p *imageDriftRefusal) recreate(ctx context.Context) error {
	pods := p.r.kube.CoreV1().Pods(p.original.Namespace)
	zero := int64(0)
	if err := pods.Delete(ctx, p.original.Name, metav1.DeleteOptions{
		GracePeriodSeconds: &zero, Preconditions: &metav1.Preconditions{UID: &p.original.UID},
	}); err != nil {
		return fmt.Errorf("fixture client removes original pod %s before forwarding the daemon's eviction: %w", p.original.UID, err)
	}
	return wait.PollUntilContextCancel(ctx, 40*time.Millisecond, true, func(ctx context.Context) (bool, error) {
		pod, err := pods.Get(ctx, p.original.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		owner := metav1.GetControllerOf(pod)
		if pod.UID == p.original.UID || pod.DeletionTimestamp != nil || owner == nil || owner.UID != p.sandboxUID || pod.Labels[imageDrift403OwnerLabel] != p.kube.project {
			return false, nil
		}
		p.mu.Lock()
		p.successor = pod
		p.mu.Unlock()
		code, body := p.kube.requestEviction(ctx, pod.Namespace, pod.Name, p.original.UID, true)
		return p.admissionDenial(code, body), nil
	})
}

func (p *imageDriftRefusal) snapshot() ([]imageDriftRefusalCall, *corev1.Pod) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]imageDriftRefusalCall(nil), p.calls...), p.successor
}

func (p *imageDriftRefusal) roundTrip(req *http.Request, next func(*http.Request) (*http.Response, error)) (resp *http.Response, err error) {
	call := imageDriftRefusalCall{At: time.Now().UTC(), Method: req.Method, Path: req.URL.Path}
	var result k8sruntime.Object
	switch {
	case req.Method == http.MethodPost && call.Path == p.podPath+"/eviction":
		result = &metav1.Status{}
	case req.Method == http.MethodPost && call.Path == imageDrift403ReviewPath:
		result = &authzv1.SelfSubjectAccessReview{}
	case req.Method == http.MethodGet && call.Path == p.podPath:
		result = &corev1.Pod{}
	case req.Method == http.MethodPatch && call.Path == p.sandboxPath:
		result = &unstructured.Unstructured{}
	default:
		return next(req)
	}
	defer func() {
		if err != nil {
			call.Response = err.Error()
		}
		p.mu.Lock()
		p.calls = append(p.calls, call)
		p.mu.Unlock()
	}()
	switch result.(type) {
	case *metav1.Status:
		call.UID, err = imageDriftEvictionUID(req)
		if err != nil {
			return nil, err
		}
		if p.firstEviction.CompareAndSwap(false, true) {
			select {
			case <-p.exited:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
			if p.replace && call.UID == string(p.original.UID) {
				if err := p.recreate(req.Context()); err != nil {
					return nil, fmt.Errorf("establish the live same-name successor: %w", err)
				}
			}
		}
	case *authzv1.SelfSubjectAccessReview:
		var review authzv1.SelfSubjectAccessReview
		if req.Body, err = imageDrift403Body(req.Body, &review); err != nil {
			return nil, err
		}
		call.Permission = review.Spec.ResourceAttributes
	case *corev1.Pod:
		calls, _ := p.snapshot()
		attempts := p.attempts(calls)
		if p.noRead && len(attempts) > 0 {
			a := attempts[len(attempts)-1]
			if p.admissionDenial(a.eviction.Status, a.eviction.Response) && a.review.Allowed && a.pod.Status == 0 &&
				p.failedRead.CompareAndSwap(false, true) {
				req = req.Clone(req.Context())
				req.Header.Set("Authorization", "Bearer "+p.kube.project+".invalid")
				call.Fault = "invalid authorization on the post-review pod GET"
			}
		}
	}
	resp, err = next(req)
	if err != nil {
		return resp, err
	}
	call.Status = resp.StatusCode
	if resp.StatusCode >= http.StatusBadRequest {
		result = &metav1.Status{}
	}
	if resp.Body, err = imageDrift403Body(resp.Body, result); err != nil {
		return nil, err
	}
	switch obj := result.(type) {
	case *metav1.Status:
		call.Response = obj.Message
	case *authzv1.SelfSubjectAccessReview:
		call.Allowed, call.Response = obj.Status.Allowed, obj.Status.Reason
	case *corev1.Pod:
		call.UID, call.Owner, call.Deleting = string(obj.UID), obj.Labels[imageDrift403OwnerLabel], obj.DeletionTimestamp != nil
		if len(obj.Spec.Containers) != 0 {
			call.Image = obj.Spec.Containers[0].Image
		}
	case *unstructured.Unstructured:
		call.UID, call.Mode = string(obj.GetUID()), liveMode(obj)
	}
	return resp, nil
}

func imageDrift403Body(body io.ReadCloser, into k8sruntime.Object) (io.ReadCloser, error) {
	data, err := io.ReadAll(body)
	closeErr := body.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if obj, ok := into.(*unstructured.Unstructured); ok {
		return io.NopCloser(bytes.NewReader(data)), json.Unmarshal(data, obj)
	}
	_, _, decodeErr := scheme.Codecs.UniversalDeserializer().Decode(data, nil, into)
	return io.NopCloser(bytes.NewReader(data)), decodeErr
}

func (p *imageDriftRefusal) attempts(calls []imageDriftRefusalCall) []imageDriftRefusalAttempt {
	var attempts []imageDriftRefusalAttempt
	var current *imageDriftRefusalAttempt
	for _, call := range calls {
		switch {
		case call.Path == p.podPath+"/eviction":
			attempts = append(attempts, imageDriftRefusalAttempt{eviction: call})
			current = &attempts[len(attempts)-1]
		case current == nil:
		case call.Path == imageDrift403ReviewPath && call.Permission != nil:
			a := call.Permission
			if a.Namespace == p.original.Namespace && a.Name == p.original.Name && a.Verb == "create" &&
				a.Resource == "pods" && a.Subresource == "eviction" && a.Group == "" && call.Status == http.StatusCreated {
				current.review = call
			}
		case call.Path == p.podPath && call.Method == http.MethodGet && current.review.Status != 0 && current.pod.Status == 0:
			current.pod = call
		}
	}
	return attempts
}

func (p *imageDriftRefusal) requireNoDelete(s *upgradeStep) {
	for _, call := range p.kube.operations() {
		if call.Method == http.MethodDelete && (call.Path == p.podPath || call.Path == p.sandboxPath ||
			call.Path == filepath.Dir(p.podPath) || call.Path == filepath.Dir(p.sandboxPath)) {
			s.fail("the daemon sent a delete for the refused target: %+v", call)
		}
	}
}

func (p *imageDriftRefusal) prove(s *upgradeStep) {
	r, ctx := s.r, s.r.t.Context()
	var refused, reviewed, read imageDriftRefusalCall
	var retried imageDriftRefusalAttempt
	var verdict map[string]any
	s.await(2*time.Minute, "the refused eviction, a permission review, a fresh pod read and the daemon's verdict", func() (bool, string) {
		calls, successor := p.snapshot()
		p.requireNoDelete(s)
		attempts := p.attempts(calls)
		if len(attempts) == 0 {
			return false, fmt.Sprintf("no eviction response; requests=%+v", calls)
		}
		for _, a := range attempts {
			if a.eviction.UID != string(p.original.UID) || !p.admissionDenial(a.eviction.Status, a.eviction.Response) {
				s.fail("expected Kubernetes to refuse the eviction of original UID %s under %s: %+v", p.original.UID, p.policy, a.eviction)
			}
		}
		first := attempts[0]
		refused, reviewed, read = first.eviction, first.review, first.pod
		for _, call := range calls {
			if call.Path == p.sandboxPath && call.Mode == "Suspended" && call.Status == http.StatusOK {
				s.fail("accepted a refused eviction without proof: Kubernetes accepted suspension of Sandbox %s: %+v", p.sandboxUID, call)
			}
		}
		box, err := p.sandboxes.Get(ctx, p.original.Name, metav1.GetOptions{})
		if err != nil {
			s.fail("read Sandbox %s after the 403: %v", p.sandboxUID, err)
		}
		round := r.round(s)
		if box.GetUID() != p.sandboxUID || liveMode(box) == "Suspended" || box.GetDeletionTimestamp() != nil ||
			box.GetAnnotations()["legion.dev/round-displaced-pod"] == string(p.original.UID) ||
			!p.replace && (round.Round != p.originalRound.Round || round.OpenedAt == nil || !round.OpenedAt.Equal(*p.originalRound.OpenedAt)) {
			s.fail("accepted a refused eviction without proof: Sandbox=%s mode=%q annotations=%v round=%+v, before=%+v",
				box.GetUID(), liveMode(box), box.GetAnnotations(), round, p.originalRound)
		}
		if !reviewed.Allowed || read.Status == 0 {
			return false, fmt.Sprintf("missing permission review or fresh read after the 403; requests=%+v", calls)
		}
		logs := r.d.logs.String()
		if p.replace {
			if successor == nil || read.Status != http.StatusOK || read.UID != string(successor.UID) || read.Deleting || read.UID == string(p.original.UID) {
				s.fail("the fresh read did not return the live same-name successor: read=%+v successor=%v", read, successor)
			}
			if read.Owner != p.kube.project {
				s.fail("the successor's fresh read identifies owner %q, want %q", read.Owner, p.kube.project)
			}
			for _, line := range loggedMessages(r.t, logs, imageDrift403Refused) {
				if line["pod"] == string(p.original.UID) {
					s.fail("reported a replaced pod as refused: the fresh read found live successor %s, but the daemon kept round pod %s: %v", read.UID, p.original.UID, line)
				}
			}
			standing, err := r.st.PodReplacementStands(ctx, r.project, r.issue)
			if err != nil {
				s.fail("read the durable replacement record after the successor's 403: %v", err)
			}
			for _, line := range loggedMessages(r.t, logs, imageDrift403Replaced) {
				if line["pod"] == p.original.Name && line["uid"] == string(p.original.UID) && line["successor"] == read.UID && line["permission"] == imageDrift403Admission {
					verdict = line
				}
			}
			return verdict != nil && round.Round != p.originalRound.Round && !standing,
				fmt.Sprintf("verdict=%v round=%+v durable replacement pending=%t", verdict, round, standing)
		}
		cause := "the pod still has that UID"
		if p.noRead {
			cause = "the read of the pod failed, which proves no replacement"
			if read.Status != http.StatusUnauthorized || read.Fault == "" {
				s.fail("the exact post-review GET did not receive the expected authentication failure: %+v", read)
			}
		} else if read.Status != http.StatusOK || read.UID != string(p.original.UID) || read.Owner != p.kube.project || read.Deleting {
			s.fail("the fresh read did not return the original live UID: %+v", read)
		}
		for _, line := range loggedMessages(r.t, logs, imageDrift403Refused) {
			reason, _ := line["reason"].(string)
			if line["issue"] == r.issue && line["round"] == p.originalRound.Round && line["pod"] == string(p.original.UID) &&
				strings.Contains(reason, cause) && strings.Contains(reason, imageDrift403Admission) && strings.Contains(reason, p.policy) {
				verdict = line
			}
		}
		if len(attempts) < 2 {
			return false, fmt.Sprintf("waiting for the same-UID retry; verdict=%v round=%+v requests=%+v", verdict, round, calls)
		}
		retried = attempts[1]
		if !retried.review.Allowed || retried.pod.Status == 0 {
			return false, fmt.Sprintf("waiting for the retry's permission review and read; requests=%+v", calls)
		}
		if retried.pod.Status != http.StatusOK || retried.pod.UID != string(p.original.UID) || retried.pod.Fault != "" || retried.pod.Deleting {
			s.fail("the retry did not read the live original UID with its usual credential: %+v", retried.pod)
		}
		return verdict != nil, fmt.Sprintf("verdict=%v round=%+v", verdict, round)
	})
	if !p.replace {
		r.taskKept(s)
	}
	r.d.stop()
	p.requireNoDelete(s)
	want := p.original.UID
	if p.replace {
		want = types.UID(read.UID)
	}
	var pod *corev1.Pod
	s.await(time.Minute, "a direct Kubernetes read of the running pod with the expected UID", func() (bool, string) {
		var err error
		pod, err = r.kube.CoreV1().Pods(p.original.Namespace).Get(ctx, p.original.Name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		if pod.UID != want || pod.DeletionTimestamp != nil || pod.Labels[imageDrift403OwnerLabel] != p.kube.project {
			s.fail("wanted live pod %s/%s uid=%s, got %+v", p.original.Namespace, p.original.Name, want, upgradePodOf(*pod))
		}
		return pod.Status.Phase == corev1.PodRunning, fmt.Sprintf("%s uid=%s phase=%s", pod.Name, pod.UID, pod.Status.Phase)
	})
	if !refused.At.Before(reviewed.At) || !reviewed.At.Before(read.At) {
		s.fail("the eviction, permission review and pod read were out of order: eviction=%+v review=%+v read=%+v", refused, reviewed, read)
	}
	s.note("eviction request HTTP %d: account=%s pod=%s/%s uid=%s response=%s", refused.Status, p.kube.account, pod.Namespace, pod.Name, refused.UID, refused.Response)
	s.note("permission review HTTP %d: attributes=%+v allowed=%t response=%s", reviewed.Status, *reviewed.Permission, reviewed.Allowed, reviewed.Response)
	s.note("fresh pod GET HTTP %d: path=%s uid=%q owner=%q image=%q fault=%q response=%q", read.Status, read.Path, read.UID, read.Owner, read.Image, read.Fault, read.Response)
	if p.replace {
		s.note("while the eviction was in flight, the fixture removed original UID %s and the Sandbox controller created same-name UID %s", p.original.UID, pod.UID)
	} else {
		s.note("same-UID retry HTTP %d, access review HTTP %d, fresh GET HTTP %d returned %s", retried.eviction.Status, retried.review.Status, retried.pod.Status, retried.pod.UID)
	}
	s.note("daemon verdict %v; direct Kubernetes read left pod %s/%s uid=%s; stored round %+v", verdict, pod.Namespace, pod.Name, pod.UID, r.round(s))
}
