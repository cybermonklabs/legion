package writerhold

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
)

// The serving broker's fixtures: two clusters, each with a broker Deployment in one namespace, the
// old broker's and the new one's, every broker pod's one container started from brokerRepository.
const (
	brokerClusterA   = "cluster-a"
	brokerClusterB   = "cluster-b"
	brokerNamespace  = "broker"
	oldBroker        = "broker-old"
	newBroker        = "broker-new"
	brokerContainer  = "broker"
	brokerRepository = "registry.internal.example/example/broker"
)

var (
	// checkedDigest is the digest whose build was checked before the window, otherDigest another.
	checkedDigest = "sha256:" + strings.Repeat("a", 64)
	otherDigest   = "sha256:" + strings.Repeat("b", 64)
	// brokerLabels are every broker Deployment's selector and every broker pod's labels, so a list
	// by a Deployment's selector alone names the pods of every broker Deployment in the namespace.
	brokerLabels = map[string]string{"app.kubernetes.io/name": "broker"}
)

// controllerRef is a controller ownerReference to kind name of uid, as the controllers write one.
func controllerRef(kind, name string, uid types.UID) metav1.OwnerReference {
	controller := true
	return metav1.OwnerReference{APIVersion: "apps/v1", Kind: kind, Name: name, UID: uid, Controller: &controller}
}

// brokerObjects are Deployment name in brokerNamespace, the one ReplicaSet it controls,
// <name>-5f7c9d, and that ReplicaSet's running pods, <name>-5f7c9d-<i>, the i-th's container at
// digests[i], as the kubelet reports a container started by that digest.
func brokerObjects(name string, digests ...string) []runtime.Object {
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: brokerNamespace, UID: types.UID(name + "-uid"), Labels: brokerLabels},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: brokerLabels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: brokerLabels},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: brokerContainer, Image: brokerRepository + "@" + checkedDigest}}},
			},
		},
	}
	set := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Name: name + "-5f7c9d", Namespace: brokerNamespace, UID: types.UID(name + "-5f7c9d-uid"), Labels: brokerLabels,
		OwnerReferences: []metav1.OwnerReference{controllerRef("Deployment", deployment.Name, deployment.UID)},
	}}
	objects := []runtime.Object{deployment, set}
	for i, digest := range digests {
		objects = append(objects, brokerPod(fmt.Sprintf("%s-%d", set.Name, i), &set.ObjectMeta, digest))
	}
	return objects
}

// brokerPod is pod name with brokerLabels, running, its container at digest, controlled by owner (a
// ReplicaSet), or by nothing when owner is nil.
func brokerPod(name string, owner *metav1.ObjectMeta, digest string) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: brokerNamespace, UID: types.UID(name + "-uid"), Labels: brokerLabels},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
			Name: brokerContainer, Image: brokerRepository + "@" + digest, ImageID: brokerRepository + "@" + digest, Ready: true,
		}}},
	}
	if owner != nil {
		pod.OwnerReferences = []metav1.OwnerReference{controllerRef("ReplicaSet", owner.Name, owner.UID)}
	}
	return pod
}

// brokerClusters are fake API servers, by cluster name.
type brokerClusters map[string]*fake.Clientset

// twoBrokerClusters are cluster-a with the old broker and cluster-b with the new one, each
// Deployment's pods at the digests given.
func twoBrokerClusters(oldDigests, newDigests []string) brokerClusters {
	return brokerClusters{
		brokerClusterA: fake.NewClientset(brokerObjects(oldBroker, oldDigests...)...),
		brokerClusterB: fake.NewClientset(brokerObjects(newBroker, newDigests...)...),
	}
}

// route is the BrokerRoute of an operator Job that runs in cluster job: its metadata server names
// job, and its in-cluster client is job's API server, read from c at each open.
func (c brokerClusters) route(job string) BrokerRoute {
	return BrokerRoute{
		JobCluster: func(context.Context) (string, error) { return job, nil },
		Client:     func() (kubernetes.Interface, error) { return c[job], nil },
	}
}

// apiCalls are the calls client's API server answered, each "<verb> <resource>", in order.
func apiCalls(client *fake.Clientset) []string {
	var calls []string
	for _, a := range client.Actions() {
		calls = append(calls, a.GetVerb()+" "+a.GetResource().Resource)
	}
	return calls
}

// apiWrites are client's calls that are neither a get nor a list.
func apiWrites(client *fake.Clientset) []string {
	var writes []string
	for _, a := range client.Actions() {
		if a.GetVerb() != "get" && a.GetVerb() != "list" {
			writes = append(writes, a.GetVerb()+" "+a.GetResource().Resource)
		}
	}
	return writes
}

// brokerArgs are sel as `hold set` and `hold broker-check` take it.
func brokerArgs(sel BrokerSelection) []string {
	return []string{"--broker-cluster", sel.Cluster, "--broker-namespace", sel.Namespace,
		"--broker-deployment", sel.Deployment, "--broker-digest", sel.Digest}
}

// selected is the selection of Deployment name in cluster at the checked digest.
func selected(cluster, name string) BrokerSelection {
	return BrokerSelection{Cluster: cluster, Namespace: brokerNamespace, Deployment: name, Digest: checkedDigest}
}

// brokerCheck runs `envoy-infra hold broker-check` with sel's flags on Deps whose one reach is
// read: a run that opens the broker's hold routes or the hub fails the test.
func brokerCheck(t *testing.T, read func(context.Context, BrokerSelection) (BrokerReading, error), sel BrokerSelection) (int, string, string) {
	t.Helper()
	deps := Deps{
		Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
			t.Error("broker-check opened the broker's hold routes")
			return nil, errors.New("no broker here")
		},
		Operator: func(context.Context, HubFlags) (*Operator, error) {
			t.Error("broker-check opened the hub")
			return nil, errors.New("no hub here")
		},
		ServingBroker: read,
	}
	var stdout, stderr bytes.Buffer
	code := CommandOn(context.Background(), append([]string{actionBrokerCheck}, brokerArgs(sel)...), &stdout, &stderr, deps)
	t.Logf("envoy-infra hold broker-check %s: exit %d\n%s%s", sel, code, stdout.String(), stderr.String())
	return code, stdout.String(), stderr.String()
}

// `hold broker-check` and `hold set`'s preflight reach the serving broker's read through one
// function, Deps.ServingBroker, which a spy counts: broker-check's run counts one, with the
// selection its flags name, and hold set's run a second, with the same selection, while the row is
// still prepare and the hold's journal holds no entry of hold set's, so the read comes before its
// intent; each read reached the selected Deployment's API server (a get of the Deployment each),
// and the set went on to its done entry. It fails when either word reads the serving broker some
// other way, or not at all.
func TestHoldBrokerCheckAndSetReadTheServingBrokerThroughOneFunction(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	// read is one call of the spy: its selection, the row's phase at that moment, and the journal
	// of the hold the row holds prepared then (none for broker-check, whose row is released).
	type read struct {
		sel     BrokerSelection
		phase   natsgrant.OperatorPhase
		journal []string
	}
	var reads []read
	through := h.d.ServingBroker
	h.d.ServingBroker = func(ctx context.Context, sel BrokerSelection) (BrokerReading, error) {
		row := h.row()
		r := read{sel: sel, phase: row.Phase}
		if row.Phase == natsgrant.OperatorPhasePrepare {
			r.journal = append([]string{}, h.journalCommands(row.HoldID)...)
		}
		reads = append(reads, r)
		return through(ctx, sel)
	}

	code, stdout, stderr := h.run(actionBrokerCheck)
	require.Zero(t, code, "broker-check: %s", stderr)
	require.Contains(t, stdout, "serving broker: "+h.broker.String()+" runs "+checkedDigest+" on its 2 running pods")
	require.Equal(t, []read{{sel: h.broker, phase: natsgrant.OperatorPhaseReleased}}, reads, "broker-check's read")

	code, _, stderr = h.run(actionSet, "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "the serving broker's read")
	require.Zero(t, code, "hold set: %s", stderr)
	require.Len(t, reads, 2, "hold set's preflight did not read the serving broker through Deps.ServingBroker")
	require.Equal(t, h.broker, reads[1].sel, "hold set's read")
	require.Equal(t, natsgrant.OperatorPhasePrepare, reads[1].phase, "hold set read the serving broker after its row move")
	require.Empty(t, reads[1].journal, "hold set read the serving broker after its intent")
	require.Equal(t, "done", latestState(h.journal(h.row().HoldID), holdrecord.CommandSet), "hold set's done entry")

	gets := 0
	for _, call := range apiCalls(h.brokers[brokerClusterA]) {
		if call == "get deployments" {
			gets++
		}
	}
	require.Equal(t, 2, gets, "the selected Deployment's API server answered %v", apiCalls(h.brokers[brokerClusterA]))
}

// `hold broker-check` sends the broker no request and the API server no write: run on the stack,
// whose broker serves the hold's routes, it opens no client of them, and the broker sees no
// request; the selected cluster's API server answers only gets and lists; the hub's API server and
// the minter auditor's namespace see no call. The control is the broker's own sight: `hold status`
// on the same stack is seen to send its request. It fails when broker-check reads or writes the
// hold, runs the minter auditor, or writes any object.
func TestHoldBrokerCheckSendsTheBrokerNoRequestAndTheAPIServerNoWrite(t *testing.T) {
	h := newHeldStack(t)
	var mu sync.Mutex
	var requests []string
	h.s.Broker.Intercept(func(_ http.ResponseWriter, req *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, req.Method+" "+req.URL.Path)
		return false
	})
	t.Cleanup(func() { h.s.Broker.Intercept(nil) })
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
	opened := 0
	records := h.d.Records
	h.d.Records = func(ctx context.Context, f HubFlags, signing bool) (*holdrecord.Client, error) {
		opened++
		return records(ctx, f, signing)
	}
	h.d.Operator = func(context.Context, HubFlags) (*Operator, error) {
		t.Error("broker-check opened the hub")
		return nil, errors.New("no hub here")
	}
	hubCalls, auditorCalls := len(h.s.Kube.Client.Actions()), len(h.auditor.Calls())

	code, _, stderr := h.run(actionBrokerCheck)
	require.Zero(t, code, "broker-check: %s", stderr)
	require.Empty(t, seen(), "broker-check sent the broker a request")
	require.Zero(t, opened, "broker-check opened the broker's hold routes")
	require.NotEmpty(t, apiCalls(h.brokers[brokerClusterA]), "the selected cluster's API server saw no read")
	require.Empty(t, apiWrites(h.brokers[brokerClusterA]), "broker-check wrote to the API server")
	require.Empty(t, apiCalls(h.brokers[brokerClusterB]), "broker-check reached the other cluster")
	require.Len(t, h.s.Kube.Client.Actions(), hubCalls, "broker-check reached the hub's API server")
	require.Len(t, h.auditor.Calls(), auditorCalls, "broker-check reached the minter auditor's namespace")

	code, _, stderr = h.run(actionStatus)
	require.Zero(t, code, "the control: hold status: %s", stderr)
	require.NotEmpty(t, seen(), "the control: the broker's intercept saw no request of hold status")
	require.Equal(t, 1, opened, "the control: hold status opened no client of the broker's hold routes")
}

// With the selection on another cluster than the one the operator's Job runs in, `hold
// broker-check` is UNKNOWN, naming the route it lacks: the Job's in-cluster client reads its own
// cluster alone, so the new broker's pods, though at the checked digest, are not read, and neither
// cluster's API server sees a call. So is a Job whose cluster's name does not read from the
// metadata server, and one whose in-cluster client does not open. The control: the old broker in
// the Job's own cluster, at the checked digest, passes. It fails when the read takes another
// cluster's broker through the Job's client, or a failed metadata read as a route.
func TestHoldBrokerCheckOnAnotherClusterThanTheJobsIsUnknown(t *testing.T) {
	clusters := twoBrokerClusters([]string{checkedDigest, checkedDigest}, []string{checkedDigest, checkedDigest})

	code, stdout, stderr := brokerCheck(t, clusters.route(brokerClusterA).Read, selected(brokerClusterB, newBroker))
	require.Equal(t, 2, code, "the new broker in another cluster than the Job's")
	require.Contains(t, stderr, "envoy-infra hold broker-check: UNKNOWN preflight: the serving broker's Deployment broker/broker-new in cluster cluster-b has no read route: the operator's Job runs in cluster cluster-a")
	require.Empty(t, stdout)
	require.Empty(t, apiCalls(clusters[brokerClusterA]), "the read reached the Job's cluster for another cluster's broker")
	require.Empty(t, apiCalls(clusters[brokerClusterB]), "the read reached another cluster than the Job's")

	noMetadata := BrokerRoute{
		JobCluster: func(context.Context) (string, error) {
			return "", errors.New("the metadata server answered 404 Not Found")
		},
		Client: func() (kubernetes.Interface, error) { return clusters[brokerClusterA], nil },
	}
	code, _, stderr = brokerCheck(t, noMetadata.Read, selected(brokerClusterA, oldBroker))
	require.Equal(t, 2, code, "a Job whose cluster's name does not read")
	require.Contains(t, stderr, "has no read route: the cluster the operator's Job runs in did not read from the GKE metadata server's cluster-name attribute: the metadata server answered 404 Not Found")

	noClient := clusters.route(brokerClusterA)
	noClient.Client = func() (kubernetes.Interface, error) {
		return nil, errors.New("unable to load in-cluster configuration")
	}
	code, _, stderr = brokerCheck(t, noClient.Read, selected(brokerClusterA, oldBroker))
	require.Equal(t, 2, code, "a Job whose in-cluster client does not open")
	require.Contains(t, stderr, "has no read route: the operator's in-cluster client did not open: unable to load in-cluster configuration")
	require.Empty(t, apiCalls(clusters[brokerClusterA]))

	code, stdout, stderr = brokerCheck(t, clusters.route(brokerClusterA).Read, selected(brokerClusterA, oldBroker))
	require.Zero(t, code, "the control: the old broker in the Job's cluster at the checked digest: %s", stderr)
	require.Equal(t, "serving broker: Deployment broker/broker-old in cluster cluster-a runs "+checkedDigest+" on its 2 running pods: broker-old-5f7c9d-0, broker-old-5f7c9d-1\n", stdout)
	require.Empty(t, apiWrites(clusters[brokerClusterA]))
}

// On two clusters, the old broker's and the new one's, with the operator's Job in the new broker's
// cluster and the new broker serving: the old broker's pods at the checked digest do not satisfy
// the check, which reads the serving Deployment alone (a serving pod at another digest is refused,
// and none running is UNKNOWN, the old broker's cluster seeing no call either way); a serving pod at
// another digest stops `hold set` before its intent, naming both digests, with the row still
// prepare and no entry of set's in the journal. The control: the selected serving Deployment with
// every pod at the checked digest passes, the broker-check and the same hold's `hold set --hold`,
// which then runs to its done entry. An absent selected Deployment, and one the API server refuses
// to read, are UNKNOWN. It fails when another Deployment's pods stand for the serving one's, or a
// pod at another digest passes.
func TestHoldTheServingBrokerOnTwoClusters(t *testing.T) {
	serving := selected(brokerClusterB, newBroker)

	t.Run("the old broker's pods at the checked digest do not satisfy the check", func(t *testing.T) {
		clusters := twoBrokerClusters([]string{checkedDigest, checkedDigest}, []string{checkedDigest, otherDigest})
		code, _, stderr := brokerCheck(t, clusters.route(brokerClusterB).Read, serving)
		require.Equal(t, 1, code, "a serving pod at another digest, the old broker's at the checked one")
		require.Contains(t, stderr, "envoy-infra hold broker-check: preflight: the serving broker's Deployment broker/broker-new in cluster cluster-b runs another build than the one checked: pod broker-new-5f7c9d-1's container broker runs "+otherDigest+", not "+checkedDigest)
		require.Empty(t, apiCalls(clusters[brokerClusterA]), "the read reached the old broker's cluster")

		clusters = twoBrokerClusters([]string{checkedDigest, checkedDigest}, nil)
		pending := brokerObjects(newBroker, checkedDigest)
		pending[2].(*corev1.Pod).Status.Phase = corev1.PodPending
		clusters[brokerClusterB] = fake.NewClientset(pending...)
		code, _, stderr = brokerCheck(t, clusters.route(brokerClusterB).Read, serving)
		require.Equal(t, 2, code, "no serving pod running, the old broker's at the checked digest")
		require.Contains(t, stderr, "UNKNOWN preflight: no pod of the serving broker's Deployment broker/broker-new in cluster cluster-b runs")
		require.Empty(t, apiCalls(clusters[brokerClusterA]), "the read reached the old broker's cluster")
	})

	t.Run("a serving pod at another digest stops hold set before its intent", func(t *testing.T) {
		h := newHeldStack(t)
		h.seedProtectedStreams()
		clusters := twoBrokerClusters([]string{checkedDigest, checkedDigest}, []string{checkedDigest, otherDigest})
		h.brokers, h.broker, h.d.ServingBroker = clusters, serving, clusters.route(brokerClusterB).Read

		code, _, stderr := h.run(actionSet, "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "a serving pod at another digest")
		require.Equal(t, 1, code, "hold set with a serving pod at another digest")
		require.Contains(t, stderr, "envoy-infra hold set: preflight: the serving broker's Deployment broker/broker-new in cluster cluster-b runs another build than the one checked: pod broker-new-5f7c9d-1's container broker runs "+otherDigest+", not "+checkedDigest)
		row := h.row()
		require.Equal(t, natsgrant.OperatorPhasePrepare, row.Phase, "hold set moved the row")
		require.Empty(t, h.journalCommands(row.HoldID), "hold set wrote an entry before its refusal")
		require.Empty(t, apiCalls(clusters[brokerClusterA]), "the read reached the old broker's cluster")

		clusters[brokerClusterB] = fake.NewClientset(brokerObjects(newBroker, checkedDigest, checkedDigest)...)
		code, _, stderr = brokerCheck(t, clusters.route(brokerClusterB).Read, serving)
		require.Zero(t, code, "the control: broker-check with every serving pod at the checked digest: %s", stderr)
		h.awaitStreamLeaders()
		code, stdout, stderr := h.run(actionSet, "--hold", row.HoldID, "--reason", "every serving pod at the checked digest")
		require.Zero(t, code, "the control: hold set with every serving pod at the checked digest: %s", stderr)
		require.Contains(t, stdout, "serving broker: Deployment broker/broker-new in cluster cluster-b runs "+checkedDigest+" on its 2 running pods")
		require.Equal(t, []string{"hold set intent", "hold set done"}, h.journalCommands(row.HoldID))
	})

	t.Run("an absent or unreadable selected Deployment is UNKNOWN", func(t *testing.T) {
		clusters := twoBrokerClusters([]string{checkedDigest, checkedDigest}, []string{checkedDigest, checkedDigest})
		clusters[brokerClusterB] = fake.NewClientset(brokerObjects(oldBroker, checkedDigest)...)
		code, _, stderr := brokerCheck(t, clusters.route(brokerClusterB).Read, serving)
		require.Equal(t, 2, code, "an absent selected Deployment")
		require.Contains(t, stderr, "UNKNOWN preflight: the serving broker's Deployment broker/broker-new in cluster cluster-b is absent")

		forbid := func(verb, resource string) *fake.Clientset {
			client := fake.NewClientset(brokerObjects(newBroker, checkedDigest, checkedDigest)...)
			client.PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: resource}, "", errors.New("the operator's Role grants no "+verb))
			})
			return client
		}
		for _, c := range []struct{ verb, resource, what string }{
			{"get", "deployments", "get its Deployment"},
			{"list", "pods", "list its pods"},
			{"get", "replicasets", "get ReplicaSet broker-new-5f7c9d, the controller of pod broker-new-5f7c9d-0"},
		} {
			clusters[brokerClusterB] = forbid(c.verb, c.resource)
			code, _, stderr := brokerCheck(t, clusters.route(brokerClusterB).Read, serving)
			require.Equal(t, 2, code, "a refused %s of %s", c.verb, c.resource)
			require.Contains(t, stderr, "UNKNOWN preflight: the serving broker's Deployment broker/broker-new in cluster cluster-b has no authorized read route: the API server refuses the operator's in-cluster client to "+c.what)
		}
	})
}

// A pod of another Deployment in the same namespace, whose labels match the selected Deployment's
// selector and whose ReplicaSet that other Deployment controls, is not read as the selection's,
// nor is a pod with those labels that no ReplicaSet controls: each runs another digest, and the
// check passes, naming the selected Deployment's pods alone. The control is a pod of the selected
// Deployment's own ReplicaSet at that digest, which is refused: the list does name pods by the
// labels, and the owners decide. It fails when the read takes a pod by its labels alone.
func TestHoldTheServingBrokerReadsNoPodOfAnotherDeployment(t *testing.T) {
	// others are the old broker's objects, at the checked digest, beside another Deployment's
	// and a bare pod, each at another digest, all of them with the same labels.
	others := func() []runtime.Object {
		objects := append(brokerObjects(oldBroker, checkedDigest, checkedDigest), brokerObjects("broker-canary", otherDigest)...)
		return append(objects, brokerPod("broker-bare", nil, otherDigest))
	}
	clusters := brokerClusters{brokerClusterA: fake.NewClientset(others()...)}

	code, stdout, stderr := brokerCheck(t, clusters.route(brokerClusterA).Read, selected(brokerClusterA, oldBroker))
	require.Zero(t, code, "the old broker beside another Deployment's pod at another digest: %s", stderr)
	require.Equal(t, "serving broker: Deployment broker/broker-old in cluster cluster-a runs "+checkedDigest+" on its 2 running pods: broker-old-5f7c9d-0, broker-old-5f7c9d-1\n", stdout)
	require.Empty(t, apiWrites(clusters[brokerClusterA]))

	objects := others()
	set := objects[1].(*appsv1.ReplicaSet)
	clusters[brokerClusterA] = fake.NewClientset(append(objects, brokerPod(set.Name+"-9", &set.ObjectMeta, otherDigest))...)
	code, _, stderr = brokerCheck(t, clusters.route(brokerClusterA).Read, selected(brokerClusterA, oldBroker))
	require.Equal(t, 1, code, "the control: a pod of the selected Deployment's own ReplicaSet at another digest")
	require.Contains(t, stderr, "pod broker-old-5f7c9d-9's container broker runs "+otherDigest+", not "+checkedDigest)
	require.NotContains(t, stderr, "broker-canary")
	require.NotContains(t, stderr, "broker-bare")
}

// The cluster the operator's Job runs in is the GKE metadata server's cluster-name attribute, read
// with the header Metadata-Flavor: Google, which the server requires (it answers 403 without). A
// server that answers anything but 200, or an empty name, is an error, which leaves the read no
// route.
func TestHoldTheJobsClusterIsTheMetadataServersClusterName(t *testing.T) {
	answer := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("cluster-a")) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/computeMetadata/v1/instance/attributes/cluster-name" || r.Header.Get("Metadata-Flavor") != "Google" {
			http.Error(w, "Missing Metadata-Flavor:Google header", http.StatusForbidden)
			return
		}
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	url := server.URL + strings.TrimPrefix(metadataClusterNameURL, "http://metadata.google.internal")

	name, err := metadataClusterName(t.Context(), server.Client(), url)
	require.NoError(t, err)
	require.Equal(t, "cluster-a", name)

	answer = func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) }
	_, err = metadataClusterName(t.Context(), server.Client(), url)
	require.ErrorContains(t, err, "the metadata server answered 404 Not Found")

	answer = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("\n")) }
	_, err = metadataClusterName(t.Context(), server.Client(), url)
	require.ErrorContains(t, err, "an empty cluster-name")
}

// `hold set` and `hold broker-check` take the serving broker's selection whole: each flag missing
// is a usage error naming it, as is a digest that is not sha256:<hex>, and broker-check takes no
// --hold. None of them reaches the broker, the hub or the read.
func TestHoldBrokerCheckAndSetTakeTheSelection(t *testing.T) {
	unreached := func(context.Context, BrokerSelection) (BrokerReading, error) {
		t.Error("a usage error read the serving broker")
		return BrokerReading{}, errors.New("no read here")
	}
	code, _, stderr := brokerCheck(t, unreached, BrokerSelection{})
	require.Equal(t, 2, code)
	for _, name := range []string{"broker-cluster", "broker-namespace", "broker-deployment", "broker-digest"} {
		require.Contains(t, stderr, "--"+name+" is required")
	}
	sel := selected(brokerClusterA, oldBroker)
	sel.Digest = "sha256:ABC"
	code, _, stderr = brokerCheck(t, unreached, sel)
	require.Equal(t, 2, code)
	require.Contains(t, stderr, `--broker-digest "sha256:ABC" is not sha256:<64 lowercase hex digits>`)

	var out bytes.Buffer
	deps := Deps{
		Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
			t.Error("a usage error opened the broker's hold routes")
			return nil, errors.New("no broker here")
		},
		ServingBroker: unreached,
	}
	args := append([]string{actionBrokerCheck, "--hold", "a-hold"}, brokerArgs(selected(brokerClusterA, oldBroker))...)
	require.Equal(t, 2, CommandOn(context.Background(), args, &out, &out, deps))
	require.Contains(t, out.String(), "--hold is not taken: broker-check reads the serving broker outside any hold")

	out.Reset()
	args = append([]string{actionSet, "--workflow", string(holdrecord.WorkflowBucketsCreate), "--reason", "r", "--minters-job", "j",
		"--nats", "nats://hub.internal.example:4222", "--probe-token-file", "/dev/null"}, commonArgs...)
	require.Equal(t, 2, CommandOn(context.Background(), args, &out, &out, deps))
	for _, name := range []string{"broker-cluster", "broker-namespace", "broker-deployment", "broker-digest"} {
		require.Contains(t, out.String(), "--"+name+" is required")
	}
}
