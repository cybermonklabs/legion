package workers

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

type instanceTable map[string]Instance

func (t instanceTable) Get(_ context.Context, project, zone, name string) (Instance, error) {
	if project == "fail" {
		return Instance{}, errors.New("compute engine refused the read")
	}
	instance, ok := t[project+"/"+zone+"/"+name]
	if !ok {
		return Instance{}, ErrInstanceNotFound
	}
	return instance, nil
}

type workerTable map[string]substrate.Worker

func (t workerTable) GetWorker(_ context.Context, name string) (substrate.Worker, error) {
	if name == "fail" {
		return substrate.Worker{}, errors.New("agent substrate refused the read")
	}
	worker, ok := t[name]
	if !ok {
		return substrate.Worker{}, substrate.ErrGone
	}
	return worker, nil
}

var finishedAt = time.Date(2027, 1, 1, 21, 0, 0, 0, time.UTC)

func workerPod(uid string, terminated ...bool) *corev1.Pod {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ate-workers", Name: "worker-a", UID: types.UID(uid)}}
	for i, ended := range terminated {
		status := corev1.ContainerStatus{Name: "c" + string(rune('0'+i))}
		if ended {
			status.State.Terminated = &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(finishedAt.Add(time.Duration(-i) * time.Second))}
		} else {
			status.State.Running = &corev1.ContainerStateRunning{}
		}
		pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, status)
	}
	return pod
}

func workerNode(uid string, ready corev1.ConditionStatus, heartbeat time.Time) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-a", UID: types.UID(uid), Annotations: map[string]string{InstanceIDAnnotation: "4242"}},
		Spec:       corev1.NodeSpec{ProviderID: "gce://proj-a/us-central1-b/gke-node-a"},
		Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready, LastHeartbeatTime: metav1.NewTime(heartbeat)}}},
	}
}

func recordedWorker() actors.Worker {
	return actors.Worker{
		Activation: "act-1", Placement: substrate.Placement{Namespace: "ate-workers", Pod: "worker-a", PodUID: "pod-uid", Node: "node-a"},
		NodeUID: "node-uid", Project: "proj-a", Zone: "us-central1-b", Instance: "gke-node-a", InstanceID: 4242,
	}
}

// Stopped confirms only the kubelet's report that each container of the recorded pod ended, read
// from the pod or, once the pod object is gone, from the end the record holds, on the recorded node
// while it was Ready after the ends, or Compute Engine's report that the recorded instance is
// stopped or deleted, or Agent Substrate's report that the recorded pod's Worker registered a
// later epoch. A missing pod with no recorded end, a pod or node of another UID, a running
// container, a heartbeat from before the end, a running instance, a Worker of another pod or of the
// same epoch, and a refused read confirm nothing.
func TestStoppedConfirmsOnlyTheKubeletOrComputeEndOfTheRecordedWorker(t *testing.T) {
	t.Parallel()
	running := instanceTable{"proj-a/us-central1-b/gke-node-a": {ID: 4242, Status: "RUNNING"}}
	after := finishedAt.Add(time.Minute)
	for _, tc := range []struct {
		name    string
		objects []runtime.Object
		table   instanceTable
		workers workerTable
		edit    func(*actors.Worker)
		want    actors.StopSource
		wantErr bool
	}{
		{name: "every container terminated on a Ready node", objects: []runtime.Object{workerPod("pod-uid", true, true), workerNode("node-uid", corev1.ConditionTrue, after)}, table: running, want: actors.StopKubelet},
		{name: "a container still runs", objects: []runtime.Object{workerPod("pod-uid", true, false), workerNode("node-uid", corev1.ConditionTrue, after)}, table: running},
		{name: "the pod holds no container status", objects: []runtime.Object{workerPod("pod-uid"), workerNode("node-uid", corev1.ConditionTrue, after)}, table: running},
		{name: "the pod is missing", objects: []runtime.Object{workerNode("node-uid", corev1.ConditionTrue, after)}, table: running},
		{name: "a pod of another UID", objects: []runtime.Object{workerPod("other-uid", true), workerNode("node-uid", corev1.ConditionTrue, after)}, table: running},
		{name: "the pod is missing and the record holds its end", objects: []runtime.Object{workerNode("node-uid", corev1.ConditionTrue, after)}, table: running,
			edit: func(w *actors.Worker) { w.Finished = finishedAt }, want: actors.StopKubelet},
		{name: "a pod of another UID holds the name and the record holds the end", objects: []runtime.Object{workerPod("other-uid", false), workerNode("node-uid", corev1.ConditionTrue, after)}, table: running,
			edit: func(w *actors.Worker) { w.Finished = finishedAt }, want: actors.StopKubelet},
		{name: "the recorded end is after the node's heartbeat", objects: []runtime.Object{workerNode("node-uid", corev1.ConditionTrue, after)}, table: running,
			edit: func(w *actors.Worker) { w.Finished = after.Add(time.Second) }},
		{name: "the recorded end and a node of another UID", objects: []runtime.Object{workerNode("other-uid", corev1.ConditionTrue, after)}, table: running,
			edit: func(w *actors.Worker) { w.Finished = finishedAt }},
		{name: "the node's heartbeat is from before the end", objects: []runtime.Object{workerPod("pod-uid", true), workerNode("node-uid", corev1.ConditionTrue, finishedAt.Add(-time.Second))}, table: running},
		{name: "the node is not Ready", objects: []runtime.Object{workerPod("pod-uid", true), workerNode("node-uid", corev1.ConditionUnknown, after)}, table: running},
		{name: "a node of another UID", objects: []runtime.Object{workerPod("pod-uid", true), workerNode("other-uid", corev1.ConditionTrue, after)}, table: running},
		{name: "the node is missing and its instance runs", objects: []runtime.Object{workerPod("pod-uid", true)}, table: running},
		{name: "the instance is deleted", table: instanceTable{}, want: actors.StopCompute},
		{name: "a new instance of another id holds the name", table: instanceTable{"proj-a/us-central1-b/gke-node-a": {ID: 9, Status: "RUNNING"}}, want: actors.StopCompute},
		{name: "the instance is terminated", table: instanceTable{"proj-a/us-central1-b/gke-node-a": {ID: 4242, Status: "TERMINATED"}}, want: actors.StopCompute},
		{name: "the instance is stopped", table: instanceTable{"proj-a/us-central1-b/gke-node-a": {ID: 4242, Status: "STOPPED"}}, want: actors.StopCompute},
		{name: "the instance is stopping", table: instanceTable{"proj-a/us-central1-b/gke-node-a": {ID: 4242, Status: "STOPPING"}}},
		{name: "the instance runs", table: running},
		{name: "compute engine refuses the read", table: running, edit: func(w *actors.Worker) { w.Project = "fail" }, wantErr: true},
		{name: "the record names no instance id", table: instanceTable{}, edit: func(w *actors.Worker) { w.InstanceID = 0 }},
		{name: "the record names no node UID", objects: []runtime.Object{workerPod("pod-uid", true), workerNode("node-uid", corev1.ConditionTrue, after)}, table: running, edit: func(w *actors.Worker) { w.NodeUID = "" }},
		{name: "the pod's worker registered a later epoch", table: running, workers: workerTable{"worker-a": {Name: "worker-a", PodUID: "pod-uid", RegisteredEpoch: 4}}, want: actors.StopWorkerRestarted},
		{name: "the pod's worker runs the activation's epoch", table: running, workers: workerTable{"worker-a": {Name: "worker-a", PodUID: "pod-uid", RegisteredEpoch: 3}}},
		{name: "a worker of another pod holds the name at a later epoch", table: running, workers: workerTable{"worker-a": {Name: "worker-a", PodUID: "other-uid", RegisteredEpoch: 9}}},
		{name: "agent substrate holds no worker of the name", table: running, workers: workerTable{}},
		{name: "agent substrate refuses the worker read", table: running, workers: workerTable{}, edit: func(w *actors.Worker) { w.Worker = "fail" }, wantErr: true},
		{name: "the record names no epoch", table: running, workers: workerTable{"worker-a": {Name: "worker-a", PodUID: "pod-uid", RegisteredEpoch: 4}}, edit: func(w *actors.Worker) { w.Epoch = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			worker := recordedWorker()
			worker.Worker, worker.Epoch = "worker-a", 3
			if tc.edit != nil {
				tc.edit(&worker)
			}
			proof := Proof{Kube: fake.NewClientset(tc.objects...), Instances: tc.table}
			if tc.workers != nil {
				proof.Workers = tc.workers
			}
			got, err := proof.Stopped(t.Context(), worker)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("Stopped = %q, %v; want %q, error %t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

// Locate records the node's UID and its Compute Engine project, zone, instance name and id, which
// the node's provider ID and annotation give; a node outside Compute Engine gives no instance, and
// a missing node is an error.
// The drain of a worker ends 30 minutes after the kubelet's SIGTERM, at the pod's deletion time
// less its grace period, or at the deletion time when that comes first. A pod that shows no
// deletion, a pod of another UID and a missing pod give no end.
func TestDrainEndsComesFromTheWorkerPodsDeletion(t *testing.T) {
	t.Parallel()
	deleting := func(uid string, grace int64) *corev1.Pod {
		pod := workerPod(uid)
		pod.DeletionTimestamp = &metav1.Time{Time: finishedAt}
		pod.DeletionGracePeriodSeconds = &grace
		return pod
	}
	for _, tc := range []struct {
		name string
		pod  *corev1.Pod
		want time.Time
	}{
		{"the worker pod's grace of an hour", deleting("pod-uid", 3600), finishedAt.Add(-time.Hour + actors.DrainBudget)},
		{"a grace shorter than the drain", deleting("pod-uid", 60), finishedAt},
		{"no deletion", workerPod("pod-uid"), time.Time{}},
		{"another pod", deleting("other-uid", 3600), time.Time{}},
		{"no pod", nil, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kube := fake.NewClientset()
			if tc.pod != nil {
				kube = fake.NewClientset(tc.pod)
			}
			got, err := Proof{Kube: kube}.DrainEnds(t.Context(), recordedWorker())
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("DrainEnds = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLocateRecordsTheNodesUIDAndInstance(t *testing.T) {
	t.Parallel()
	placement := substrate.Placement{Namespace: "ate-workers", Pod: "worker-a", PodUID: "pod-uid", Node: "node-a"}
	proof := Proof{Kube: fake.NewClientset(workerNode("node-uid", corev1.ConditionTrue, finishedAt))}
	got, err := proof.Locate(t.Context(), "act-1", placement)
	want := recordedWorker()
	if err != nil || got != want {
		t.Fatalf("Locate = %+v, %v; want %+v", got, err, want)
	}
	kind := workerNode("node-uid", corev1.ConditionTrue, finishedAt)
	kind.Spec.ProviderID = "kind://docker/legion/node-a"
	got, err = Proof{Kube: fake.NewClientset(kind)}.Locate(t.Context(), "act-1", placement)
	if err != nil || got.NodeUID != "node-uid" || got.Instance != "" || got.InstanceID != 0 {
		t.Fatalf("Locate on a node outside Compute Engine = %+v, %v; want its UID and no instance", got, err)
	}
	noID := workerNode("node-uid", corev1.ConditionTrue, finishedAt)
	delete(noID.Annotations, InstanceIDAnnotation)
	if _, err := (Proof{Kube: fake.NewClientset(noID)}).Locate(t.Context(), "act-1", placement); err == nil {
		t.Fatal("Locate took a GKE node that names no instance id")
	}
	if _, err := (Proof{Kube: fake.NewClientset()}).Locate(t.Context(), "act-1", placement); err == nil {
		t.Fatal("Locate of a missing node answered no error")
	}
}
