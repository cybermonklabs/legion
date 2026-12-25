// Package roleservice stops and starts Envoy's role service for a hold, by the count of its
// Deployment's scale and nothing else. The held command's identity may get and patch that one scale
// subresource, by name: it reads no pod and changes no pod template.
package roleservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/clock"
)

// The role service's Deployment.
const (
	Namespace  = "envoy"
	Deployment = "envoy-role-service"
)

// Margin is how far past the grace ceiling the two reads that end a stop are apart: the kubelet and
// the ReplicaSet's controller report a pod gone some time after it ends.
const Margin = 30 * time.Second

const pollEvery = 5 * time.Second

// ErrNoGraceCeiling is a stop that found the role service and was given no ceiling, so it could not
// tell when the last pod has ended.
var ErrNoGraceCeiling = errors.New("the role service's grace ceiling is not given, so its last pod's end is not known")

// Scale stops and starts the role service.
type Scale struct {
	Client kubernetes.Interface
	// GraceCeiling is the longest termination grace period of any render of the Deployment. The
	// deployment that renders it gives the value, since the scale names no pod template.
	GraceCeiling time.Duration
	// Clock is the clock of the stop's waits, the real one where nil.
	Clock clock.Clock
}

// Reading is what a stop found.
type Reading struct {
	// Absent is a stack that renders no role service.
	Absent bool
	// Replicas is the count the Deployment was scaled to.
	Replicas int32
}

// Stop scales the role service to none and returns once no pod of it can still run: once two reads
// of its scale, GraceCeiling and Margin apart, each count none, since the scale counts no pod that
// is terminating. It has record write what it found to the hold's journal before it changes
// anything. A stack that renders no role service has nothing to stop, and needs no GraceCeiling.
//
// Any other answer to a read, a scale that another client wrote after the stop read it, and pods
// that stay for three times that interval are errors, by which the caller keeps writers held.
func (s Scale) Stop(ctx context.Context, record func(context.Context, Reading) error) error {
	replicas, version, _, err := s.read(ctx)
	if apierrors.IsNotFound(err) {
		return record(ctx, Reading{Absent: true})
	}
	if err != nil {
		return err
	}
	if s.GraceCeiling <= 0 {
		return ErrNoGraceCeiling
	}
	if err := record(ctx, Reading{Replicas: replicas}); err != nil {
		return err
	}
	if err := s.patch(ctx, version, replicas, 0); err != nil {
		return err
	}
	return s.awaitNone(ctx)
}

// Start scales the role service to replicas, the count of the hold's first Reading that found it.
// It fails as Stop does on a scale that another client wrote after it read it.
func (s Scale) Start(ctx context.Context, replicas int32) error {
	current, version, _, err := s.read(ctx)
	if err != nil {
		return err
	}
	return s.patch(ctx, version, current, replicas)
}

func (s Scale) awaitNone(ctx context.Context) error {
	waits := s.Clock
	if waits == nil {
		waits = clock.Real()
	}
	apart := s.GraceCeiling + Margin
	deadline := waits.Now().Add(3 * apart)
	var none time.Time
	for {
		replicas, _, pods, err := s.read(ctx)
		now := waits.Now()
		switch {
		case err != nil:
			return err
		case replicas != 0:
			return fmt.Errorf("the role service was scaled to %d while its stop waited for its pods to end", replicas)
		case pods != 0:
			none = time.Time{}
		case none.IsZero():
			none = now
		case now.Sub(none) >= apart:
			return nil
		}
		wait := pollEvery
		if !none.IsZero() {
			wait = none.Add(apart).Sub(now)
		}
		if now.Add(wait).After(deadline) {
			return fmt.Errorf("the role service's stop is not shown within %s: its scale counts %d pod(s)", 3*apart, pods)
		}
		if err := waits.Sleep(ctx, wait); err != nil {
			return fmt.Errorf("wait for the role service's pods to end: %w", err)
		}
	}
}

func (s Scale) read(ctx context.Context) (replicas int32, version string, pods int32, err error) {
	scale, err := s.Client.AppsV1().Deployments(Namespace).GetScale(ctx, Deployment, metav1.GetOptions{})
	if err != nil {
		return 0, "", 0, fmt.Errorf("read the scale of %s/%s: %w", Namespace, Deployment, err)
	}
	return scale.Spec.Replicas, scale.ResourceVersion, scale.Status.Replicas, nil
}

// patch sends the resource version its caller read, at which alone the API server takes the count.
func (s Scale) patch(ctx context.Context, version string, from, to int32) error {
	if from == to {
		return nil
	}
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]string{"resourceVersion": version},
		"spec":     map[string]int32{"replicas": to},
	})
	if err != nil {
		return err
	}
	if _, err := s.Client.AppsV1().Deployments(Namespace).Patch(ctx, Deployment, types.MergePatchType, body, metav1.PatchOptions{}, "scale"); err != nil {
		return fmt.Errorf("scale %s/%s from %d to %d: %w", Namespace, Deployment, from, to, err)
	}
	return nil
}
