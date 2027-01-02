// Package workers reads what Agent Substrate's worker cluster and Compute Engine report about the
// workers that ran a daemon's actors, for the actor runtime's recovery (the INFRA-9380 spec's
// Recovery): Proof confirms that a recorded worker stopped, Watch tells the runtime when a worker pod
// or node goes away, and ReadCrashes gives it Agent Substrate's ate.actor.crashed events. Each reads
// the worker, its node or its instance, and never the actor.
package workers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/api/compute/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// InstanceIDAnnotation is the annotation on a GKE node that holds its Compute Engine instance's
// numeric id.
const InstanceIDAnnotation = "container.googleapis.com/instance_id"

// ErrInstanceNotFound is the answer of Instances.Get when Compute Engine holds no instance of the
// name.
var ErrInstanceNotFound = errors.New("compute engine holds no instance of that name")

// Instance is what Compute Engine reports of one instance: its numeric id and its status.
type Instance struct {
	ID     uint64
	Status string
}

// Instances reads one Compute Engine instance by its project, zone and name; it answers
// ErrInstanceNotFound when Compute Engine holds none.
type Instances interface {
	Get(ctx context.Context, project, zone, name string) (Instance, error)
}

// Proof is the actor runtime's StopProof on a worker cluster: Kube reads the worker pods and
// nodes, Instances the nodes' Compute Engine instances, and Workers Agent Substrate's Worker
// resources; a nil Workers reads no epoch.
type Proof struct {
	Kube      kubernetes.Interface
	Instances Instances
	Workers   substrate.Workers
}

var _ actors.StopProof = Proof{}

// Locate completes the worker of an activation from its placement with the node's UID and, on a
// GKE node, its Compute Engine project, zone, instance name and id. A placement names its node by
// name, and a node of that name made later is another node, so Locate takes the node only when the
// worker pod with the placement's pod UID is scheduled to that node name, and the node was made no
// later than the pod's scheduling: the node the pod was bound to. Any other answer is an error, and
// the worker then holds no node.
func (p Proof) Locate(ctx context.Context, activation string, placement substrate.Placement) (actors.Worker, error) {
	worker := actors.Worker{Activation: activation, Placement: placement}
	if placement.Node == "" || placement.Namespace == "" || placement.Pod == "" || placement.PodUID == "" {
		return worker, errors.New("the placement names no node or no worker pod")
	}
	pod, err := p.Kube.CoreV1().Pods(placement.Namespace).Get(ctx, placement.Pod, metav1.GetOptions{})
	if err != nil {
		return worker, fmt.Errorf("read worker pod %s/%s: %w", placement.Namespace, placement.Pod, err)
	}
	if string(pod.UID) != placement.PodUID || pod.Spec.NodeName != placement.Node {
		return worker, fmt.Errorf("worker pod %s/%s is pod %s on node %q, not the placement's pod %s on node %s",
			placement.Namespace, placement.Pod, pod.UID, pod.Spec.NodeName, placement.PodUID, placement.Node)
	}
	var scheduled *metav1.Time
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionTrue {
			scheduled = &condition.LastTransitionTime
		}
	}
	if scheduled == nil || scheduled.IsZero() {
		return worker, fmt.Errorf("worker pod %s/%s shows no time it was scheduled", placement.Namespace, placement.Pod)
	}
	node, err := p.Kube.CoreV1().Nodes().Get(ctx, placement.Node, metav1.GetOptions{})
	if err != nil {
		return worker, fmt.Errorf("read node %s: %w", placement.Node, err)
	}
	if node.CreationTimestamp.After(scheduled.Time) {
		return worker, fmt.Errorf("node %s was made at %s, after worker pod %s/%s was scheduled at %s: it is another node of that name",
			placement.Node, node.CreationTimestamp.UTC().Format(time.RFC3339), placement.Namespace, placement.Pod, scheduled.UTC().Format(time.RFC3339))
	}
	worker.NodeUID = string(node.UID)
	if project, zone, instance, ok := gceInstance(node.Spec.ProviderID); ok {
		id, err := strconv.ParseUint(node.Annotations[InstanceIDAnnotation], 10, 64)
		if err != nil || id == 0 {
			return worker, fmt.Errorf("node %s names no instance id in %s", placement.Node, InstanceIDAnnotation)
		}
		worker.Project, worker.Zone, worker.Instance, worker.InstanceID = project, zone, instance, id
	}
	return worker, nil
}

// Stopped names what confirms that the worker stopped. StopKubelet: the pod with the worker's pod
// UID has each of its containers terminated, or, once that pod object is gone, the worker's
// Finished records when a watch event's pod object showed its last container finished; and the
// node with the worker's node UID is Ready with a heartbeat after that finish, so its kubelet was
// alive to report the ends.
// StopCompute: Compute Engine holds no instance of the worker's name, or holds one with another id,
// or holds that id TERMINATED or STOPPED. StopWorkerRestarted: Agent Substrate's Worker of the
// worker's name has the worker's pod UID and a registered epoch above the epoch the activation ran
// under. A missing pod, a node that is gone, a Worker of another pod, a refused read or a timeout
// confirms nothing: Stopped is then empty, with the error of any read that failed.
func (p Proof) Stopped(ctx context.Context, worker actors.Worker) (actors.StopSource, error) {
	kubelet, kubeErr := p.kubeletStopped(ctx, worker)
	if kubelet {
		return actors.StopKubelet, nil
	}
	instance, computeErr := p.computeStopped(ctx, worker)
	if instance {
		return actors.StopCompute, nil
	}
	restarted, epochErr := p.workerRestarted(ctx, worker)
	if restarted {
		return actors.StopWorkerRestarted, nil
	}
	return "", errors.Join(kubeErr, computeErr, epochErr)
}

// DrainEnds reads when the drain of the worker ends. The kubelet sends the worker SIGTERM once the
// pod's deletion starts, at its deletion time less its grace period, and the worker's drain ends
// actors.DrainBudget after that, or at the deletion time when that comes first. It is zero when the
// pod with the worker's pod UID shows no deletion.
func (p Proof) DrainEnds(ctx context.Context, worker actors.Worker) (time.Time, error) {
	if worker.Namespace == "" || worker.Pod == "" || worker.PodUID == "" {
		return time.Time{}, nil
	}
	pod, err := p.Kube.CoreV1().Pods(worker.Namespace).Get(ctx, worker.Pod, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, fmt.Errorf("read worker pod %s/%s: %w", worker.Namespace, worker.Pod, err)
	case string(pod.UID) != worker.PodUID || pod.DeletionTimestamp == nil:
		return time.Time{}, nil
	}
	deleted := pod.DeletionTimestamp.Time
	var grace time.Duration
	if pod.DeletionGracePeriodSeconds != nil {
		grace = time.Duration(*pod.DeletionGracePeriodSeconds) * time.Second
	}
	if ends := deleted.Add(actors.DrainBudget - grace); ends.Before(deleted) {
		return ends, nil
	}
	return deleted, nil
}

func (p Proof) workerRestarted(ctx context.Context, worker actors.Worker) (bool, error) {
	if p.Workers == nil || worker.Worker == "" || worker.PodUID == "" || worker.Epoch <= 0 {
		return false, nil
	}
	read, err := p.Workers.GetWorker(ctx, worker.Worker)
	switch {
	case errors.Is(err, substrate.ErrGone):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read Agent Substrate's worker %s: %w", worker.Worker, err)
	}
	return read.PodUID == worker.PodUID && read.RegisteredEpoch > worker.Epoch, nil
}

func (p Proof) kubeletStopped(ctx context.Context, worker actors.Worker) (bool, error) {
	if worker.Namespace == "" || worker.Pod == "" || worker.PodUID == "" || worker.Node == "" || worker.NodeUID == "" {
		return false, nil
	}
	pod, err := p.Kube.CoreV1().Pods(worker.Namespace).Get(ctx, worker.Pod, metav1.GetOptions{})
	finished, ok := worker.Finished, !worker.Finished.IsZero()
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return false, fmt.Errorf("read worker pod %s/%s: %w", worker.Namespace, worker.Pod, err)
	case string(pod.UID) == worker.PodUID:
		finished, ok = Terminated(pod)
	}
	if !ok {
		return false, nil
	}
	node, err := p.Kube.CoreV1().Nodes().Get(ctx, worker.Node, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read node %s: %w", worker.Node, err)
	case string(node.UID) != worker.NodeUID:
		return false, nil
	}
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady {
			return condition.Status == corev1.ConditionTrue && condition.LastHeartbeatTime.After(finished), nil
		}
	}
	return false, nil
}

func (p Proof) computeStopped(ctx context.Context, worker actors.Worker) (bool, error) {
	if p.Instances == nil || worker.Project == "" || worker.Zone == "" || worker.Instance == "" || worker.InstanceID == 0 {
		return false, nil
	}
	instance, err := p.Instances.Get(ctx, worker.Project, worker.Zone, worker.Instance)
	switch {
	case errors.Is(err, ErrInstanceNotFound):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("read instance %s/%s/%s: %w", worker.Project, worker.Zone, worker.Instance, err)
	case instance.ID != worker.InstanceID:
		return instance.ID != 0, nil
	}
	return instance.Status == "TERMINATED" || instance.Status == "STOPPED", nil
}

// Terminated reports whether the kubelet reported each container of the pod terminated, and when
// the last of them finished.
func Terminated(pod *corev1.Pod) (time.Time, bool) {
	if len(pod.Status.ContainerStatuses) == 0 {
		return time.Time{}, false
	}
	var finished time.Time
	for _, status := range pod.Status.ContainerStatuses {
		ended := status.State.Terminated
		if ended == nil || ended.FinishedAt.IsZero() {
			return time.Time{}, false
		}
		if ended.FinishedAt.After(finished) {
			finished = ended.FinishedAt.Time
		}
	}
	return finished, true
}

func gceInstance(providerID string) (project, zone, instance string, ok bool) {
	rest, found := strings.CutPrefix(providerID, "gce://")
	if !found {
		return "", "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// ComputeInstances reads instances through the Compute Engine API with opts, or with the daemon's
// default credentials when opts names none. It makes its client at its first read.
func ComputeInstances(opts ...option.ClientOption) Instances {
	return &computeInstances{opts: opts}
}

type computeInstances struct {
	opts    []option.ClientOption
	once    sync.Once
	service *compute.Service
	err     error
}

func (c *computeInstances) Get(ctx context.Context, project, zone, name string) (Instance, error) {
	c.once.Do(func() {
		c.service, c.err = compute.NewService(context.WithoutCancel(ctx), c.opts...)
	})
	if c.err != nil {
		return Instance{}, fmt.Errorf("make the Compute Engine client: %w", c.err)
	}
	got, err := c.service.Instances.Get(project, zone, name).Context(ctx).Do()
	if apiErr := (*googleapi.Error)(nil); errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound {
		return Instance{}, ErrInstanceNotFound
	}
	if err != nil {
		return Instance{}, err
	}
	return Instance{ID: got.Id, Status: got.Status}, nil
}
