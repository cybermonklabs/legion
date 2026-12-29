package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	legionruntime "github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestDueWorkerEvictionRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answers []int
		want    evictionOutcome
	}{
		{"accepted", []int{http.StatusCreated}, evictionAccepted},
		{"same name now holds B", []int{http.StatusConflict}, evictionSettled},
		{"overloaded then replaced", []int{http.StatusTooManyRequests, http.StatusConflict}, evictionSettled},
		{"budget then accepted", []int{http.StatusTooManyRequests, http.StatusCreated}, evictionAccepted},
		{"retry after then accepted", []int{http.StatusTooManyRequests, http.StatusCreated}, evictionAccepted},
		{"lost answer with successor present", []int{http.StatusGatewayTimeout}, evictionSettled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan policyv1.Eviction, len(tc.answers)+1)
			times := make(chan time.Time, len(tc.answers)+1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if tc.name == "lost answer with successor present" && req.Method == http.MethodGet && req.URL.Path == "/api/v1/namespaces/legion/pods/worker" {
					pod := corev1.Pod{TypeMeta: metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"}, ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "legion", UID: "pod-b"}}
					w.Header().Set("Content-Type", "application/json")
					if err := json.NewEncoder(w).Encode(pod); err != nil {
						t.Error(err)
					}
					return
				}
				if req.Method != http.MethodPost || req.URL.Path != "/api/v1/namespaces/legion/pods/worker/eviction" {
					t.Errorf("request = %s %s, want POST to the Pod eviction subresource", req.Method, req.URL.Path)
				}
				var body policyv1.Eviction
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Errorf("decode eviction: %v", err)
				}
				at := len(requests)
				select {
				case times <- time.Now():
				default:
					t.Error("too many eviction requests")
				}
				if tc.name == "retry after then accepted" && at == 0 {
					w.Header().Set("Retry-After", "1")
				}
				select {
				case requests <- body:
				default:
					t.Error("too many eviction requests")
				}
				w.Header().Set("Content-Type", "application/json")
				if at >= len(tc.answers) {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				code := tc.answers[at]
				status := metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Code: int32(code)}
				switch code {
				case http.StatusCreated:
					status.Status = metav1.StatusSuccess
				case http.StatusConflict:
					status.Status, status.Reason = metav1.StatusFailure, metav1.StatusReasonConflict
				case http.StatusTooManyRequests:
					status.Status, status.Reason = metav1.StatusFailure, metav1.StatusReasonTooManyRequests
					if tc.name == "budget then accepted" {
						status.Details = &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause}}}
					}
				case http.StatusGatewayTimeout:
					status.Status, status.Reason = metav1.StatusFailure, metav1.StatusReasonTimeout
				}
				w.WriteHeader(code)
				if err := json.NewEncoder(w).Encode(status); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			kube, err := coreClient(&rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
			if err != nil {
				t.Fatal(err)
			}
			r, err := configure(testOptions())
			if err != nil {
				t.Fatal(err)
			}
			r.kube, r.namespace, r.bootTimeout = kube, "legion", 3*time.Second
			got, err := r.evictWithin(launching(context.Background()), "worker", "pod-a", nil)
			if err != nil || got != tc.want {
				t.Fatalf("evict = %v, %v; want %v", got, err, tc.want)
			}
			if got := len(requests); got != len(tc.answers) {
				t.Fatalf("requests = %d, want %d", got, len(tc.answers))
			}
			if tc.name == "retry after then accepted" {
				first, retry := <-times, <-times
				if elapsed := retry.Sub(first); elapsed < time.Second {
					t.Errorf("retried after %v, earlier than Retry-After", elapsed)
				}
			}
			for range tc.answers {
				body := <-requests
				if body.APIVersion != "policy/v1" || body.Kind != "Eviction" || body.Name != "worker" || body.Namespace != "legion" {
					t.Errorf("unexpected eviction metadata: %+v", body)
				}
				if opts := body.DeleteOptions; opts == nil || opts.Preconditions == nil || opts.Preconditions.UID == nil ||
					*opts.Preconditions.UID != "pod-a" || opts.Preconditions.ResourceVersion != nil ||
					opts.GracePeriodSeconds != nil || opts.PropagationPolicy != nil || opts.OrphanDependents != nil || len(opts.DryRun) != 0 {
					t.Errorf("deleteOptions = %+v, want only a UID precondition for pod-a", opts)
				}
			}
		})
	}
}

func TestForbiddenWorkerEvictionReadsTheStandingPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		readCode int
		uid      types.UID
		settled  bool
	}{
		{name: "successor", readCode: http.StatusOK, uid: "pod-b", settled: true},
		{name: "same UID", readCode: http.StatusOK, uid: "pod-a"},
		{name: "missing UID", readCode: http.StatusOK},
		{name: "missing Pod", readCode: http.StatusNotFound},
		{name: "failed read", readCode: http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends, reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				const podPath = "/api/v1/namespaces/legion/pods/worker"
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.Method == http.MethodPost && req.URL.Path == podPath+"/eviction":
					sends.Add(1)
					var body policyv1.Eviction
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.APIVersion != "policy/v1" ||
						body.DeleteOptions == nil || body.DeleteOptions.Preconditions == nil ||
						body.DeleteOptions.Preconditions.UID == nil || *body.DeleteOptions.Preconditions.UID != "pod-a" {
						t.Errorf("expected eviction of the exact original Pod, body = %+v, decode error = %v", body, err)
					}
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(&metav1.Status{
						TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure,
						Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden, Message: "denied",
					})
				case req.Method == http.MethodGet && req.URL.Path == podPath:
					reads.Add(1)
					w.WriteHeader(tc.readCode)
					switch tc.readCode {
					case http.StatusOK:
						_ = json.NewEncoder(w).Encode(&corev1.Pod{
							TypeMeta:   metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
							ObjectMeta: metav1.ObjectMeta{Name: "worker", Namespace: "legion", UID: tc.uid},
						})
					case http.StatusNotFound:
						_ = json.NewEncoder(w).Encode(&metav1.Status{
							TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure,
							Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound,
						})
					default:
						_ = json.NewEncoder(w).Encode(&metav1.Status{
							TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure,
							Reason: metav1.StatusReasonInternalError, Code: http.StatusInternalServerError,
						})
					}
				default:
					t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
					http.NotFound(w, req)
				}
			}))
			defer server.Close()

			kube, err := coreClient(&rest.Config{Host: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			r, err := configure(testOptions())
			if err != nil {
				t.Fatal(err)
			}
			r.kube, r.namespace, r.bootTimeout = kube, "legion", 3*time.Second
			ctx := launching(t.Context())
			if _, err := r.evictWithin(ctx, "worker", "", nil); err == nil || sends.Load() != 0 || reads.Load() != 0 {
				t.Fatalf("missing recorded UID sent requests: POST=%d GET=%d error=%v", sends.Load(), reads.Load(), err)
			}
			outcome, err := r.evictWithin(ctx, "worker", "pod-a", nil)
			if tc.settled {
				if err != nil || outcome != evictionSettled {
					t.Errorf("successor UID did not settle eviction: outcome=%v error=%v", outcome, err)
				}
			} else if !apierrors.IsForbidden(err) {
				t.Errorf("did not retain the original refusal without a successor UID: %v", err)
			}
			if sends.Load() != 1 || reads.Load() != 1 {
				t.Errorf("expected one eviction and one fresh Pod read, POST=%d GET=%d", sends.Load(), reads.Load())
			}
		})
	}
}

func TestDueWorkerEvictionRechecksAuthorityAfterRetryAfter(t *testing.T) {
	t.Parallel()
	posts := make(chan time.Time, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/api/v1/namespaces/"+testNamespace+"/pods/worker/eviction" {
			t.Errorf("unexpected eviction request %s %s", req.Method, req.URL.Path)
		}
		select {
		case posts <- time.Now():
		default:
			t.Error("too many requests")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		if err := json.NewEncoder(w).Encode(metav1.Status{
			TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
			Status:   metav1.StatusFailure, Reason: metav1.StatusReasonTooManyRequests, Code: http.StatusTooManyRequests,
		}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	client, err := coreClient(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	r.kube, r.bootTimeout = client, 4*time.Second
	refusal := errors.New("project release now holds the pod")
	checked := 0
	_, err = r.evictWithin(launching(t.Context()), "worker", "pod-a", func(context.Context) error {
		checked++
		if checked == 1 {
			return nil
		}
		select {
		case sent := <-posts:
			if elapsed := time.Since(sent); elapsed < time.Second {
				t.Errorf("rechecked authority after %v, earlier than Retry-After", elapsed)
			}
		default:
			t.Error("authority was rechecked without observing the first eviction")
		}
		return refusal
	})
	if !errors.Is(err, refusal) || checked != 2 || len(posts) != 0 {
		t.Fatalf("eviction returned %v after %d authority checks, with %d extra POSTs", err, checked, len(posts))
	}
}

func TestDueWorkerReplacementCarriesItsDecisionAcrossRestart(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"A remains", "B first on reconciliation", "B arrives at eviction"} {
		t.Run(when, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			name, a := loc.Sandbox.Name, types.UID(loc.Sandbox.PodUID)
			owner := g.sandbox(name).UID
			installRoundEviction(g, when == "B arrives at eviction")
			connectRoundRoles(g, name)
			if err := g.r.ReplaceIssuePod(g.ctx, testTree, string(a), stillDue); err != nil {
				t.Fatal(err)
			}
			if s := g.sandbox(name); s.UID != owner || s.mode() != modeRunning || s.Annotations[roundDisplacedAnnotation] != string(a) || s.Annotations[roundSandboxUIDAnnotation] != string(owner) {
				t.Fatalf("recorded decision: mode %s, uid %s, annotations %v", s.mode(), s.UID, s.Annotations)
			}
			if state, decided, err := readAct(g, string(a)); err != nil || !decided || state != legionruntime.ActDecided {
				t.Fatalf("read recorded decision = %v, decided=%t, %v; want the decision pending while A stands", state, decided, err)
			}
			if got := dueWorkerEvictions(g); len(got) != 0 {
				t.Fatalf("recording the decision sent evictions %v", got)
			}
			var first types.UID
			if when == "B first on reconciliation" {
				if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
					t.Fatal(err)
				}
				g.eventually("a successor before the runtime restarts", func() bool {
					pod := g.pod(name)
					if pod == nil || pod.UID == a {
						return false
					}
					first = pod.UID
					return true
				})
				// The controller copies template annotations as well as its labels and spec.
				template := g.sandbox(name).Spec.PodTemplate
				g.update(g.pod(name), func(pod *corev1.Pod) {
					pod.Annotations = maps.Clone(template.Metadata.Annotations)
				})
				if pod := g.pod(name); pod.UID != first || !builtFromTemplate(pod, template) {
					t.Fatalf("the standing successor %s was not built from the unchanged template: %+v", first, pod)
				}
			}
			r2 := secondRuntime(t, g, func(o *Options) {
				if first == "" {
					o.Image = nextImage
				}
			})()
			connectRoundRoles(g, name)
			g.clearActions()
			next := resumeTester(t, g, r2, loc)
			want := []types.UID{a}
			if first != "" {
				want = nil
				if got := types.UID(next.Sandbox.PodUID); got != first {
					t.Errorf("started on %s, want the already standing successor %s", got, first)
				}
			}
			if got := dueWorkerEvictions(g); !slices.Equal(got, want) {
				t.Errorf("eviction UIDs = %v, want %v", got, want)
			}
			if first == "" {
				if image, moved := imageDrift(g.pod(name), nextImage); moved {
					t.Errorf("successor runs %s, want the prepared image %s", image, nextImage)
				}
			}
			if pod := g.pod(name); pod == nil || string(pod.UID) != next.Sandbox.PodUID || pod.UID == a {
				t.Errorf("Pod = %v, want the successor %s", pod, next.Sandbox.PodUID)
			}
			for _, write := range g.writes() {
				endsWorker := write.resource == "sandboxes" && write.name == name &&
					(write.verb == "delete" || write.verb == "patch" && modePatched(t, write.patch, modeSuspended))
				if endsWorker || write.resource == "pods" && write.verb == "delete" {
					t.Errorf("replacement also sent an ending write: %s %s %s", write.verb, write.resource, write.name)
				}
			}
			if len(want) > 0 {
				writes := g.writes()
				at := slices.IndexFunc(writes, func(w action) bool { return w.resource == "pods" && w.subresource == "eviction" })
				if at < 0 || !slices.ContainsFunc(writes[:at], func(w action) bool {
					return w.resource == "sandboxes" && w.name == name && strings.Contains(w.patch, nextImage)
				}) ||
					!slices.ContainsFunc(writes[:at], func(w action) bool {
						return w.resource == "secrets" && w.name == roleSecretName(podSecretBase(name, g.pod(name).Spec), claim.RoleTester)
					}) {
					t.Errorf("template and launcher Secret must be written before eviction: %v", writes)
				}
			}
			if state, decided, err := readAct(g, string(a)); err != nil || !decided || state != legionruntime.ActMade {
				t.Fatalf("read departed A = %v, decided=%t, %v; want the observed physical transition", state, decided, err)
			}
			if s := g.sandbox(name); s.UID != owner || s.mode() != modeRunning {
				t.Errorf("Sandbox after replacement = %s %s, want the same running %s", s.UID, s.mode(), owner)
			}
		})
	}
}

func TestDueWorkerReplacementRejectsForeignSandbox(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	object, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Get(g.ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	labels := object.GetLabels()
	labels[labelProject] = "other-project"
	object.SetLabels(labels)
	if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Update(g.ctx, object, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	g.clearActions()
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, func(context.Context) error {
		t.Error("asked whether replacement was due for another project's Sandbox")
		return nil
	}); err == nil {
		t.Fatal("accepted another project's Sandbox")
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("foreign Sandbox caused writes: %+v", writes)
	}
}

func TestDueWorkerReplacementRejectsDecisionCopiedFromAnotherSandbox(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	oldOwner := "another-sandbox-uid"
	if _, err := g.r.annotate(g.ctx, g.sandbox(name), map[string]*string{
		roundSandboxUIDAnnotation: &oldOwner, roundDisplacedAnnotation: &loc.Sandbox.PodUID,
	}); err != nil {
		t.Fatal(err)
	}
	g.clearActions()
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	if _, err := g.r.Resume(g.ctx, &loc, spec); err == nil || !strings.Contains(err.Error(), "no longer names this Sandbox UID") {
		t.Fatalf("launch with another Sandbox's mark = %v", err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("another Sandbox's decision caused writes: %+v", writes)
	}
}

func TestDueWorkerKeepsSecretsOfASuccessorDuringPreparation(t *testing.T) {
	t.Parallel()
	for _, changeOwner := range []bool{false, true} {
		t.Run(fmt.Sprintf("Sandbox owner changes=%t", changeOwner), func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			name := loc.Sandbox.Name
			connectRoundRoles(g, name)
			if err := g.r.ReplaceIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, stillDue); err != nil {
				t.Fatal(err)
			}
			original := g.pod(name)
			secret := g.secret(roleSecretName(name, claim.RoleTester)).DeepCopy()
			owner, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Get(g.ctx, name, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if changeOwner {
				owner.SetUID("sandbox-b")
				secret.OwnerReferences[0].UID = owner.GetUID()
				secret.UID = "secret-of-sandbox-b"
			}
			var fired atomic.Bool
			g.kube.PrependReactor("*", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
				if a.GetVerb() != "update" && a.GetVerb() != "create" || !fired.CompareAndSwap(false, true) {
					return false, nil, nil
				}
				successor := original.DeepCopy()
				successor.UID = "pod-b"
				if changeOwner {
					successor.OwnerReferences[0].UID = owner.GetUID()
					if err := g.dyn.Tracker().Update(sandboxGVR, owner, testNamespace); err != nil {
						return true, nil, err
					}
					if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), secret, testNamespace); err != nil {
						return true, nil, err
					}
				}
				if err := g.kube.Tracker().Update(podsGVR, successor, testNamespace); err != nil {
					return true, nil, err
				}
				return false, nil, nil
			})
			spec := workerSpec(t)
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
			if _, err := g.r.Resume(g.ctx, &loc, spec); err == nil || !fired.Load() {
				t.Fatalf("launch with a successor during Secret preparation = %v, race fired=%t", err, fired.Load())
			}
			got := g.secret(secret.Name)
			if got == nil || got.UID != secret.UID || !equality.Semantic.DeepEqual(got.OwnerReferences, secret.OwnerReferences) ||
				!equality.Semantic.DeepEqual(got.Data, secret.Data) {
				t.Fatal("the launch changed the standing successor's Secret")
			}
			if pod := g.pod(name); pod == nil || pod.UID != "pod-b" || len(dueWorkerEvictions(g)) != 0 {
				t.Fatal("the launch sent an eviction after the successor took the name during Secret preparation")
			}
		})
	}
}

func TestDueWorkerRestoresTheTemplateOfAnOldTemplateSuccessorAfterRestart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	connectRoundRoles(g, name)
	if err := g.r.ReplaceIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, stillDue); err != nil {
		t.Fatal(err)
	}
	previous := g.sandbox(name).Spec.PodTemplate
	first := secondRuntime(t, g, func(o *Options) { o.Image = nextImage })()
	connectRoundRoles(g, name)
	launching, crash := context.WithCancel(g.ctx)
	defer crash()
	var placed atomic.Bool
	first.launchAfterTemplate = func(context.Context, legionruntime.GatewayClassTarget) {
		pod := g.pod(name).DeepCopy()
		pod.UID = "pod-b"
		if err := g.kube.Tracker().Update(podsGVR, pod, testNamespace); err != nil {
			t.Error(err)
		}
		placed.Store(true)
		crash()
	}
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	if _, err := first.Resume(launching, &loc, spec); err == nil || !placed.Load() {
		t.Fatalf("first launch = %v, old-template successor placed=%t", err, placed.Load())
	}
	if sameBuiltTemplate(previous, g.sandbox(name).Spec.PodTemplate) {
		t.Fatal("the control did not leave the prepared template in place")
	}
	second := secondRuntime(t, g, func(o *Options) { o.Image = nextImage })()
	connectRoundRoles(g, name)
	next := resumeTester(t, g, second, loc)
	if next.Sandbox.PodUID != "pod-b" || len(dueWorkerEvictions(g)) != 0 {
		t.Fatalf("the restarted launch used pod %s and requested evictions %v", next.Sandbox.PodUID, dueWorkerEvictions(g))
	}
	if got := g.sandbox(name).Spec.PodTemplate; !sameBuiltTemplate(previous, got) {
		t.Fatal("the Sandbox did not recover the template that its actual Pod was built from")
	}
}

func TestDueWorkerStartsThePinnedTesterOnTheRetainedClaimAfterDelayedEviction(t *testing.T) {
	t.Parallel()
	keepDisk := func(o *Options) {
		o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()}
	}
	g := newRig(t, nil, withOptions(keepDisk))
	reviewer := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	name, a := reviewer.Sandbox.Name, types.UID(reviewer.Sandbox.PodUID)
	s := g.sandbox(name)
	if !ownsKeptVolume(s) || len(s.Spec.VolumeClaimTemplates) != 1 {
		t.Fatalf("reviewer Sandbox has no reusable workspace claim: %+v", s.Spec.VolumeClaimTemplates)
	}
	claimName := IssueClaimName(reviewer.Claim)
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: claimName, Namespace: testNamespace, UID: "pvc-retained",
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(s, sandboxGVR.GroupVersion().WithKind("Sandbox"))},
		},
		Spec: s.Spec.VolumeClaimTemplates[0].Spec,
	}
	if err := g.kube.Tracker().Add(pvc); err != nil {
		t.Fatal(err)
	}
	r := secondRuntime(t, g, func(o *Options) {
		keepDisk(o)
		o.SessionStore = cloudSQLStore
	})()
	spec := workerSpec(t)
	const merge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	spec.ReviewHead, spec.ReviewCheckoutOnly, spec.WaitForPodRound = merge, true, true
	g.launcher(spec.Claim)
	connectRoundRoles(g, name)
	reads := g.sendWorkspaceReadControls(otherToken, string(a))
	g.clearActions()
	_, err := r.Spawn(g.ctx, spec)
	var waiting *legionruntime.AwaitingPodRound
	if !errors.As(err, &waiting) || waiting.Pod.Sandbox == nil || waiting.Pod.Sandbox.PodUID != string(a) ||
		!strings.Contains(waiting.Reason, "different session store") {
		t.Fatalf("production tester did not wait for the reviewer's exact Pod %s over session-store drift: %v", a, err)
	}
	drift, err := r.IssuePodDrift(g.ctx, testTree, string(a), []claim.Role{claim.RoleReviewer})
	if err != nil || !slices.Contains(drift.Kinds(), legionruntime.DriftSessionStore) || slices.Contains(drift.Kinds(), legionruntime.DriftSupersededDisk) {
		t.Fatalf("reviewer drift = %v, %v; want session-store drift with reusable storage", drift, err)
	}
	held := errors.New("the reviewer's turn or background work is still active")
	if err := r.ReplaceIssuePod(g.ctx, testTree, string(a), func(context.Context) error { return held }); !errors.Is(err, held) {
		t.Fatalf("replacement under the activity hold = %v, want %v", err, held)
	}
	if writes := g.writes(); len(writes) != 0 || g.pod(name).UID != a {
		t.Fatalf("the activity hold did not preserve Pod %s: writes %v", a, writes)
	}
	if err := r.ReplaceIssuePod(g.ctx, testTree, string(a), stillDue); err != nil {
		t.Fatal(err)
	}
	installRoundEviction(g, true)
	loc, err := r.Spawn(g.ctx, spec)
	if err != nil || loc.Sandbox == nil || loc.Sandbox.PodUID == string(a) || loc.Claim != spec.Claim {
		t.Fatalf("start the pinned tester after the delayed eviction = %+v, %v", loc, err)
	}
	assertDuePreparation(t, g, name)
	b := g.pod(name)
	if b == nil || string(b.UID) != loc.Sandbox.PodUID || b.Status.Phase != corev1.PodRunning || g.sandbox(name).UID != s.UID ||
		!slices.ContainsFunc(b.Spec.Volumes, func(v corev1.Volume) bool {
			return v.Name == issueVolume && v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claimName
		}) {
		t.Fatalf("the reviewer Sandbox or its workspace binding changed after the delayed eviction: Pod %+v", b)
	}
	observed, err := g.kube.CoreV1().PersistentVolumeClaims(testNamespace).Get(g.ctx, claimName, metav1.GetOptions{})
	if err != nil || observed.UID != pvc.UID || !ownedBySandbox(observed.OwnerReferences, s.UID) {
		t.Fatalf("successor workspace claim = %+v, %v; want UID %s owned by %s", observed, err, pvc.UID, s.UID)
	}
	if start := lastStart(t, g, spec.Claim); start.Generation != spec.Generation || startEnv(start)[workspace.ReviewHeadEnv] != merge {
		t.Fatalf("tester started at %q generation %d, want %s generation %d", startEnv(start)[workspace.ReviewHeadEnv], start.Generation, merge, spec.Generation)
	}
	g.eventually("the tester's launcher to report the child on its successor Pod", func() bool {
		state, ok := r.launchers.state(spec.Claim, loc.Sandbox.PodUID)
		return ok && state.Child != nil && state.Child.Generation == spec.Generation
	})
	if err := r.ReplaceIssuePod(g.ctx, testTree, string(a), func(context.Context) error {
		return errors.New("the predecessor's authorization was reused")
	}); err != nil {
		t.Fatal(err)
	}
	if got := dueWorkerEvictions(g); !slices.Equal(got, []types.UID{a}) || len(g.workspaceReadsSent()) != reads || g.pod(name).UID != b.UID {
		t.Fatalf("replay changed the standing Pod or its effects: evictions %v, workspace reads %d to %d", got, reads, len(g.workspaceReadsSent()))
	}
}

func assertDuePreparation(t *testing.T, g *rig, name string) {
	t.Helper()
	assertDuePreparationFor(t, g, name, claim.RoleTester)
}

func assertDuePreparationFor(t *testing.T, g *rig, name string, launcher claim.Role) {
	t.Helper()
	requests := g.requests()
	base := podSecretBase(name, g.pod(name).Spec)
	role := roleSecretName(base, launcher)
	boot := secretName(base)
	index := func(verb, resource, name string) int {
		return slices.IndexFunc(requests, func(a action) bool {
			return a.verb == verb && a.resource == resource && a.name == name
		})
	}
	record := slices.IndexFunc(requests, func(a action) bool {
		return a.verb == "patch" && a.resource == "sandboxes" && a.name == name && strings.Contains(a.patch, roundSandboxUIDAnnotation)
	})
	render := slices.IndexFunc(requests, func(a action) bool {
		return a.verb == "patch" && a.resource == "sandboxes" && a.name == name && templatePatched(a.patch)
	})
	evict := slices.IndexFunc(requests, func(a action) bool {
		return a.verb == "create" && a.resource == "pods" && a.name == name && a.subresource == "eviction"
	})
	bootCreated, roleCreated := index("create", "secrets", boot), index("create", "secrets", role)
	if base == name || record < 0 || bootCreated <= record || roleCreated <= record || render <= max(bootCreated, roleCreated) || evict <= render {
		t.Fatalf("record=%d boot=%d role=%d template=%d eviction=%d; want the decision and staged Secrets before the template and eviction", record, bootCreated, roleCreated, render, evict)
	}
	for _, a := range g.writes() {
		if a.name == name && (a.resource == "sandboxes" && (a.verb == "delete" || strings.Contains(a.patch, `"Suspended"`)) ||
			a.resource == "pods" && a.verb == "delete") {
			t.Errorf("automatic replacement sent another pod-ending write: %+v", a)
		}
	}
}

func dueWorkerEvictions(g *rig) []types.UID {
	var uids []types.UID
	for _, request := range g.requests() {
		if request.resource == "pods" && request.subresource == "eviction" && request.verb == "create" {
			eviction := request.object.(*policyv1.Eviction)
			if eviction.DeleteOptions != nil && eviction.DeleteOptions.Preconditions != nil && eviction.DeleteOptions.Preconditions.UID != nil {
				uids = append(uids, *eviction.DeleteOptions.Preconditions.UID)
			} else {
				uids = append(uids, "")
			}
		}
	}
	return uids
}

func installRoundEviction(g *rig, lateSuccessor bool) {
	g.kube.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		g.record(a)
		e := a.(k8stesting.CreateAction).GetObject().(*policyv1.Eviction)
		pod := g.pod(e.Name)
		if lateSuccessor && pod != nil {
			g.hold.Store(true)
			defer g.hold.Store(false)
			if err := g.kube.Tracker().Delete(podsGVR, e.Namespace, e.Name); err != nil {
				return true, nil, err
			}
			g.createPod(g.sandbox(e.Name))
			pod = g.pod(e.Name)
		}
		if pod == nil {
			return true, nil, apierrors.NewNotFound(podsGVR.GroupResource(), e.Name)
		}
		if e.DeleteOptions == nil || e.DeleteOptions.Preconditions == nil || e.DeleteOptions.Preconditions.UID == nil || *e.DeleteOptions.Preconditions.UID != pod.UID {
			return true, nil, apierrors.NewConflict(podsGVR.GroupResource(), e.Name, fmt.Errorf("UID must match the standing Pod"))
		}
		return true, nil, g.kube.Tracker().Delete(podsGVR, e.Namespace, e.Name)
	})
}

func connectRoundRoles(g *rig, name string) {
	g.t.Helper()
	wanted := g.wantedRolesOf(name)
	if len(wanted) == 0 {
		g.t.Fatalf("no wanted role names the issue of sandbox %s", name)
	}
	issue, _, _ := wanted[0].Cut()
	pod := g.pod(name)
	for _, role := range templateRoles(g.sandbox(name)) {
		token := claim.Token(issue + "-" + string(role))
		if _, connected := g.r.launchers.state(token, string(pod.UID)); !connected {
			g.connect(token)
		}
	}
}
