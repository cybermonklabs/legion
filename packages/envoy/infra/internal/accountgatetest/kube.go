package accountgatetest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/censusfixturetest"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

const (
	deployToken = "example-deploy"
	jobToken    = "example-job"
)

type object interface {
	runtime.Object
	metav1.Object
}

// Kube is a Kubernetes API over the objects of one hub. It adds a container to each Job's pod, as some
// clusters do. It tells the deploy from the comparison's Job by their tokens, and lets the Job do no
// more than its Role: get the StatefulSet, the Endpoints of its Service and the ConfigMaps of its
// namespace. It speaks TLS, because client-go sends a kubeconfig's token to no other server.
type Kube struct {
	Kubeconfig string

	t       testing.TB
	url     string
	ca      []byte
	kubelet func(ctx context.Context, job *batchv1.Job, output io.Writer) (code int)

	mu       sync.Mutex
	objects  map[string]object
	logs     map[types.UID]string
	version  int
	requests []string
	byJob    []string
	refused  map[string]int
	early    int
	stuck    []corev1.ContainerStatus
	shownOf  int
	lost     bool
	raced    int
	readings int
	end      func()
}

// NewKube is an API that holds no object. Kubeconfig is the deploy's.
func NewKube(t testing.TB) *Kube {
	t.Helper()
	k := &Kube{t: t, objects: map[string]object{}, logs: map[types.UID]string{}, refused: map[string]int{}}
	server := httptest.NewTLSServer(k)
	t.Cleanup(server.Close)
	k.url, k.ca = server.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	k.Kubeconfig = k.kubeconfig(deployToken)
	return k
}

func (k *Kube) kubeconfig(token string) string {
	return fmt.Sprintf("apiVersion: v1\nkind: Config\ncurrent-context: example\ncontexts:\n- name: example\n  context: {cluster: example, user: example}\nclusters:\n- name: example\n  cluster: {server: %q, certificate-authority-data: %q}\nusers:\n- name: example\n  user: {token: %q}\n", k.url, base64.StdEncoding.EncodeToString(k.ca), token)
}

func pathOf(resource, namespace, name string) string {
	group := map[string]string{"statefulsets": "/apis/apps/v1", "jobs": "/apis/batch/v1"}[resource]
	if group == "" {
		group = "/api/v1"
	}
	return path.Join(group, "namespaces", namespace, resource, name)
}

func (k *Kube) resourceOf(held object) string {
	switch held.(type) {
	case *appsv1.StatefulSet:
		return "statefulsets"
	case *batchv1.Job:
		return "jobs"
	case *corev1.ConfigMap:
		return "configmaps"
	case *corev1.Endpoints:
		return "endpoints"
	case *corev1.Pod:
		return "pods"
	}
	k.t.Errorf("the test's Kubernetes API does not hold a %T", held)
	return ""
}

// Put makes held, or replaces it, as another program than the one under test does.
func (k *Kube) Put(held object) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.put(held)
}

func (k *Kube) put(held object) {
	k.version++
	held.SetResourceVersion(strconv.Itoa(k.version))
	if held.GetUID() == "" {
		held.SetUID(types.UID("example-uid-" + strconv.Itoa(k.version)))
	}
	k.objects[pathOf(k.resourceOf(held), held.GetNamespace(), held.GetName())] = held
}

// Delete removes an object, as another program than the one under test does.
func (k *Kube) Delete(resource, namespace, name string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.objects, pathOf(resource, namespace, name))
}

// Has is whether an object is there.
func (k *Kube) Has(resource, namespace, name string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.objects[pathOf(resource, namespace, name)] != nil
}

// Requests are the deploy's requests since the last call, each as its method and path.
func (k *Kube) Requests() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	requests := k.requests
	k.requests = nil
	return requests
}

// JobRequests are all requests of the comparison's Job so far, each as its method and path.
func (k *Kube) JobRequests() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.byJob)
}

// NoAnswer is the code for which Refuse ends the connection of each request in place of an answer.
const NoAnswer = -1

// Refuse answers each request of method for an object with code, and with the object again where code
// is 0.
func (k *Kube) Refuse(method, resource, namespace, name string, code int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.refused[method+" "+pathOf(resource, namespace, name)] = code
}

// RaceProofs has another program write natsproof.ProofsConfigMap just before each of its next writes
// through this API.
func (k *Kube) RaceProofs(writes int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.raced = writes
}

// EndJobsLate shows each Job that starts from now on as running in its first reads.
func (k *Kube) EndJobsLate(reads int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.early = reads
}

// StopJobsAt has Kubernetes run no container of each Job's pod to its end from now on. Each read of the Job
// brings the pod to the next of states. The Job has failed in the last of them, but where a container waits there:
// then the Job runs until its deadline, and its pod is gone. No state ends this.
func (k *Kube) StopJobsAt(states ...corev1.ContainerStatus) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.stuck = states
}

// LosePodsAtTheEnd fails the first list of the next Job's pods after that Job has ended.
func (k *Kube) LosePodsAtTheEnd() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.lost = true
}

func read[T any, P interface {
	*T
	object
}](k *Kube, resource, namespace, name string) P {
	k.mu.Lock()
	defer k.mu.Unlock()
	held, ok := k.objects[pathOf(resource, namespace, name)].(P)
	if !ok {
		return nil
	}
	return P(held.DeepCopyObject().(P))
}

// Proofs is the data of natsproof.ProofsConfigMap in namespace without the mark of the last run, nil where
// the ConfigMap is not there.
func (k *Kube) Proofs(namespace string) map[string]string {
	held := read[corev1.ConfigMap](k, "configmaps", namespace, natsproof.ProofsConfigMap)
	if held == nil {
		return nil
	}
	delete(held.Data, natsproof.LayoutRunKey)
	return held.Data
}

// SetProofs makes natsproof.ProofsConfigMap in namespace, or replaces it.
func (k *Kube) SetProofs(namespace string, data map[string]string) {
	k.Put(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: natsproof.ProofsConfigMap, Namespace: namespace}, Data: data})
}

func (k *Kube) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	at := r.Method + " " + r.URL.Path
	job := r.Header.Get("Authorization") == "Bearer "+jobToken
	if job {
		k.byJob = append(k.byJob, at)
		k.countReading(r)
	} else {
		k.requests = append(k.requests, at)
	}
	resource := path.Base(path.Dir(r.URL.Path))
	switch code := k.refused[at]; {
	case code == NoAnswer:
		panic(http.ErrAbortHandler)
	case code != 0:
		k.fail(out, code, "the test refuses it")
		return
	case job && !roleGives(r):
		k.fail(out, http.StatusForbidden, "the Role of the comparison's Job does not hold it")
		return
	}
	switch held := k.objects[r.URL.Path]; {
	case r.Method == http.MethodPost && path.Base(r.URL.Path) == "jobs":
		k.create(out, r)
	case r.Method == http.MethodGet && path.Base(r.URL.Path) == "pods":
		k.pods(out, r)
	case r.Method == http.MethodGet && path.Base(r.URL.Path) == "log":
		k.log(out, path.Dir(r.URL.Path), r.URL.Query().Get("container"))
	case held == nil:
		k.fail(out, http.StatusNotFound, r.URL.Path+" is not here")
	case r.Method == http.MethodGet:
		k.answer(out, http.StatusOK, k.shown(held))
	case r.Method == http.MethodPut && resource == "configmaps":
		k.update(out, r, held.(*corev1.ConfigMap))
	case r.Method == http.MethodDelete && resource == "jobs":
		k.remove(out, r, held)
	default:
		k.t.Errorf("the test's Kubernetes API does not answer %s", at)
		k.fail(out, http.StatusMethodNotAllowed, at)
	}
}

func (k *Kube) endAfter(readings int, end func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.readings, k.end = readings, end
	if readings == 0 {
		k.end = nil
	}
}

func (k *Kube) countReading(r *http.Request) {
	if k.end == nil || r.URL.Path != pathOf("endpoints", Namespace, Service) {
		return
	}
	if k.readings == 0 {
		k.end()
	} else {
		k.readings--
	}
}

func roleGives(r *http.Request) bool {
	at, config := r.URL.Path, pathOf("configmaps", Namespace, "any")
	return r.Method == http.MethodGet && (at == pathOf("statefulsets", Namespace, StatefulSet) || at == pathOf("endpoints", Namespace, Service) || path.Dir(at) == path.Dir(config))
}

func (k *Kube) shown(held object) object {
	job, ok := held.(*batchv1.Job)
	if !ok || job.Name != accountgate.JobName || len(job.Status.Conditions) == 0 {
		return held
	}
	if k.ended(job) {
		return held
	}
	job = job.DeepCopy()
	job.Status = batchv1.JobStatus{Active: 1}
	return job
}

func (k *Kube) ended(job *batchv1.Job) bool {
	if len(k.stuck) == 0 {
		if k.early == 0 {
			return true
		}
		k.early--
		return false
	}
	if k.shownOf == len(k.stuck) {
		if k.stuck[k.shownOf-1].State.Waiting != nil {
			k.take(job)
		}
		return true
	}
	state := k.stuck[k.shownOf]
	k.shownOf++
	pod := k.objects[pathOf("pods", job.Namespace, podName(job))].(*corev1.Pod)
	pod.Status = corev1.PodStatus{}
	if state.Name == pod.Spec.Containers[0].Name {
		for _, done := range pod.Spec.InitContainers {
			pod.Status.InitContainerStatuses = append(pod.Status.InitContainerStatuses, corev1.ContainerStatus{Name: done.Name, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed"}}})
		}
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{state}
	} else {
		waits := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}
		pod.Status.InitContainerStatuses = []corev1.ContainerStatus{state}
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: pod.Spec.Containers[0].Name, State: waits}}
	}
	return k.shownOf == len(k.stuck) && state.State.Waiting == nil
}

func podName(job *batchv1.Job) string { return job.Name + "-example" }

func (k *Kube) create(out http.ResponseWriter, r *http.Request) {
	var job batchv1.Job
	if !k.decode(out, r, &job) {
		return
	}
	at := path.Join(r.URL.Path, job.Name)
	if k.objects[at] != nil {
		k.fail(out, http.StatusConflict, at+" is here already")
		return
	}
	job.Namespace = path.Base(path.Dir(r.URL.Path))
	k.put(&job)
	uid := string(job.UID)
	own := maps.Clone(job.Spec.Template.Labels)
	if own == nil {
		own = map[string]string{}
	}
	own[batchv1.ControllerUidLabel] = uid
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podName(&job), Namespace: job.Namespace, Labels: own,
		OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(&job, batchv1.SchemeGroupVersion.WithKind("Job"))}}, Spec: job.Spec.Template.Spec}
	pod.Spec.Containers = append(slices.Clone(pod.Spec.Containers), corev1.Container{Name: "example-of-the-cluster"})
	k.put(pod)
	started := job.DeepCopy()
	if len(k.stuck) > 0 {
		k.shownOf = 0
		reason := batchv1.JobReasonBackoffLimitExceeded
		if k.stuck[len(k.stuck)-1].State.Waiting != nil {
			reason = batchv1.JobReasonDeadlineExceeded
		}
		job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: reason}}
		k.answer(out, http.StatusCreated, started)
		return
	}
	var output strings.Builder
	code := func() int {
		k.mu.Unlock()
		defer k.mu.Lock()
		return k.kubelet(r.Context(), started, &output)
	}()
	ended := batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue, Reason: batchv1.JobReasonCompletionsReached}
	if code != 0 {
		ended.Type, ended.Reason = batchv1.JobFailed, batchv1.JobReasonBackoffLimitExceeded
	}
	job.Status.Conditions = []batchv1.JobCondition{ended}
	k.logs[job.UID] = output.String()
	k.answer(out, http.StatusCreated, started)
}

func (k *Kube) pods(out http.ResponseWriter, r *http.Request) {
	matches, err := labels.Parse(r.URL.Query().Get("labelSelector"))
	if err != nil {
		k.fail(out, http.StatusBadRequest, err.Error())
		return
	}
	if k.lost && len(k.stuck) > 0 && k.shownOf == len(k.stuck) {
		k.lost = false
		k.fail(out, http.StatusInternalServerError, "the test loses it")
		return
	}
	list := &corev1.PodList{}
	for _, at := range slices.Sorted(maps.Keys(k.objects)) {
		if pod, ok := k.objects[at].(*corev1.Pod); ok && path.Dir(at) == r.URL.Path && matches.Matches(labels.Set(pod.Labels)) {
			list.Items = append(list.Items, *pod)
		}
	}
	k.answer(out, http.StatusOK, list)
}

func (k *Kube) log(out http.ResponseWriter, at, container string) {
	pod, ok := k.objects[at].(*corev1.Pod)
	if !ok {
		k.fail(out, http.StatusNotFound, at+" is not here")
		return
	}
	if len(pod.Spec.Containers) > 1 && container != pod.Spec.Containers[0].Name {
		k.fail(out, http.StatusBadRequest, "the pod has more than one container, and the request names none that ran")
		return
	}
	if len(pod.Status.ContainerStatuses) > 0 {
		k.fail(out, http.StatusBadRequest, "the container "+container+" waits to start")
		return
	}
	_, _ = io.WriteString(out, k.logs[pod.OwnerReferences[0].UID])
}

func (k *Kube) update(out http.ResponseWriter, r *http.Request, held *corev1.ConfigMap) {
	var given corev1.ConfigMap
	if !k.decode(out, r, &given) {
		return
	}
	if k.raced > 0 && held.Name == natsproof.ProofsConfigMap {
		k.raced--
		held = held.DeepCopy()
		k.put(held)
	}
	if given.ResourceVersion != held.ResourceVersion {
		k.fail(out, http.StatusConflict, "the object has been modified")
		return
	}
	if !maps.Equal(given.Data, held.Data) {
		held = held.DeepCopy()
		held.Data = given.Data
		k.put(held)
	}
	k.answer(out, http.StatusOK, held)
}

func (k *Kube) remove(out http.ResponseWriter, r *http.Request, held object) {
	var options metav1.DeleteOptions
	if !k.decode(out, r, &options) {
		return
	}
	if options.Preconditions == nil || options.Preconditions.UID == nil || *options.Preconditions.UID != held.GetUID() {
		k.fail(out, http.StatusConflict, "the UID is another")
		return
	}
	delete(k.objects, r.URL.Path)
	k.take(held)
	k.answer(out, http.StatusOK, held)
}

func (k *Kube) take(owner metav1.Object) {
	for at, object := range k.objects {
		if metav1.IsControlledBy(object, owner) {
			delete(k.objects, at)
		}
	}
}

func (k *Kube) decode(out http.ResponseWriter, r *http.Request, into runtime.Object) bool {
	err := censusfixturetest.DecodeObject(r, into)
	if err != nil {
		k.t.Errorf("%s %s: %v", r.Method, r.URL.Path, err)
		k.fail(out, http.StatusBadRequest, "the body")
	}
	return err == nil
}

func (k *Kube) fail(out http.ResponseWriter, code int, message string) {
	reason := map[int]metav1.StatusReason{http.StatusNotFound: metav1.StatusReasonNotFound, http.StatusForbidden: metav1.StatusReasonForbidden, http.StatusConflict: metav1.StatusReasonConflict}[code]
	k.answer(out, code, &metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Code: int32(code), Reason: reason, Message: message})
}

func (k *Kube) answer(out http.ResponseWriter, code int, body any) {
	out.Header().Set("Content-Type", "application/json")
	out.WriteHeader(code)
	if err := json.NewEncoder(out).Encode(body); err != nil {
		k.t.Error(err)
	}
}
