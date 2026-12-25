// Package authreplicas reads which ReplicaSets of the auth service can hold a running pod, and
// judges the build of each. It reads no pod: the identity that runs a held command may list
// ReplicaSets in every cluster the auth service runs in, and pods in none of them.
package authreplicas

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/clock"
)

// Deployment is a Deployment that runs the auth service, read through a client of its own cluster.
type Deployment struct {
	Client          kubernetes.Interface
	Namespace, Name string
}

func (d Deployment) String() string { return d.Namespace + "/" + d.Name }

// ReplicaSet is a ReplicaSet of an auth Deployment, as both of a Reader's reads list it.
type ReplicaSet struct {
	// Deployment is the Deployment that controls it.
	Deployment Deployment
	Name       string
	UID        types.UID
	Generation int64
	// Hash is its pod-template-hash label, which each of its pods carries.
	Hash string
	// Images are its pod template's containers' images.
	Images []string
	// Runs is whether it had a pod, one still terminating included, at either read.
	Runs bool
}

func (s ReplicaSet) String() string { return s.Deployment.Namespace + "/" + s.Name }

// Reader reads the ReplicaSets of the auth Deployments twice.
type Reader struct {
	// Deployments are every Deployment that runs the auth service.
	Deployments []Deployment
	// MaxGrace is the longest termination grace period the caller has counted into its hold. Read
	// refuses a longer one before it waits.
	MaxGrace time.Duration
	// Clock is the clock of the wait between the two reads, the real one where nil.
	Clock clock.Clock
}

// settle is how long past the longest grace period the second read waits, for the kubelet and the
// ReplicaSet's controller to report the last pod gone.
const settle = 30 * time.Second

// Read lists every ReplicaSet of each Deployment, those with no pod included, waits the longest
// termination grace period among their templates and 30 seconds, and lists them again. It refuses,
// naming the ReplicaSets, where the two lists differ in a ReplicaSet or in one's generation: a
// rollout or a scaling between them can leave a pod that neither read counts.
func (r Reader) Read(ctx context.Context) ([]ReplicaSet, error) {
	if len(r.Deployments) == 0 {
		return nil, errors.New("no auth Deployment is named, so no auth ReplicaSet is read")
	}
	first, grace, err := r.list(ctx)
	if err != nil {
		return nil, err
	}
	if grace > r.MaxGrace {
		return nil, fmt.Errorf("an auth pod may take %s to terminate, longer than the %s counted for it, so the second read of the auth ReplicaSets is not waited for", grace, r.MaxGrace)
	}
	waits := r.Clock
	if waits == nil {
		waits = clock.Real()
	}
	if err := waits.Sleep(ctx, grace+settle); err != nil {
		return nil, fmt.Errorf("wait for the second read of the auth ReplicaSets: %w", err)
	}
	second, _, err := r.list(ctx)
	if err != nil {
		return nil, err
	}
	return agreed(first, second)
}

// identity tells a ReplicaSet from one made again under its name.
type identity struct {
	deployment Deployment
	name       string
	uid        types.UID
}

func (s ReplicaSet) identity() identity { return identity{s.Deployment, s.Name, s.UID} }

func agreed(first, second []ReplicaSet) ([]ReplicaSet, error) {
	again := make(map[identity]ReplicaSet, len(second))
	for _, set := range second {
		again[set.identity()] = set
	}
	var changed []string
	for i, set := range first {
		later, listed := again[set.identity()]
		delete(again, set.identity())
		switch {
		case !listed:
			changed = append(changed, set.String()+" is gone")
		case later.Generation != set.Generation:
			changed = append(changed, fmt.Sprintf("%s moved from generation %d to %d", set, set.Generation, later.Generation))
		}
		first[i].Runs = set.Runs || later.Runs
	}
	for _, set := range second {
		if _, made := again[set.identity()]; made {
			changed = append(changed, set.String()+" is new")
		}
	}
	if len(changed) > 0 {
		return nil, fmt.Errorf("the auth ReplicaSets changed between two reads: %s", strings.Join(changed, "; "))
	}
	return first, nil
}

// list is every Deployment's ReplicaSets now, and the longest termination grace period among the
// Deployments' and the ReplicaSets' pod templates.
func (r Reader) list(ctx context.Context) ([]ReplicaSet, time.Duration, error) {
	var sets []ReplicaSet
	var grace time.Duration
	for _, d := range r.Deployments {
		deployment, err := d.Client.AppsV1().Deployments(d.Namespace).Get(ctx, d.Name, metav1.GetOptions{})
		if err != nil {
			return nil, 0, fmt.Errorf("read the auth Deployment %s: %w", d, err)
		}
		grace = max(grace, gracePeriod(deployment.Spec.Template))
		listed, err := d.Client.AppsV1().ReplicaSets(d.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, 0, fmt.Errorf("list the ReplicaSets of the auth Deployment %s: %w", d, err)
		}
		before := len(sets)
		for _, set := range listed.Items {
			if owner := metav1.GetControllerOf(&set); owner == nil || owner.UID != deployment.UID {
				continue
			}
			grace = max(grace, gracePeriod(set.Spec.Template))
			sets = append(sets, replicaSet(d, set))
		}
		if len(sets) == before {
			return nil, 0, fmt.Errorf("the auth Deployment %s controls no ReplicaSet", d)
		}
	}
	return sets, grace, nil
}

func replicaSet(d Deployment, set appsv1.ReplicaSet) ReplicaSet {
	read := ReplicaSet{
		Deployment: d, Name: set.Name, UID: set.UID, Generation: set.Generation,
		Hash: set.Labels[appsv1.DefaultDeploymentUniqueLabelKey],
		// An API server that does not count terminating pods leaves the field out.
		Runs: set.Status.Replicas > 0 || set.Status.TerminatingReplicas != nil && *set.Status.TerminatingReplicas > 0,
	}
	for _, container := range set.Spec.Template.Spec.Containers {
		read.Images = append(read.Images, container.Image)
	}
	return read
}

func gracePeriod(template corev1.PodTemplateSpec) time.Duration {
	seconds := int64(corev1.DefaultTerminationGracePeriodSeconds)
	if set := template.Spec.TerminationGracePeriodSeconds; set != nil {
		seconds = *set
	}
	return time.Duration(seconds) * time.Second
}
