package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/fault"
)

type evictionOutcome int

const (
	evictionSettled evictionOutcome = iota
	evictionAccepted
	evictionBudgetHeld
	evictionOverloaded
)

var errEvictionTargetGone = errors.New("the recorded eviction target no longer stands")

type evictionAnswer struct {
	outcome evictionOutcome
	err     error
	wait    time.Duration
}

func (r *Runtime) evictWithin(ctx context.Context, name string, uid types.UID, guard func(context.Context) error) (evictionOutcome, error) {
	if uid == "" {
		return evictionSettled, fmt.Errorf("evict pod %s: missing its recorded UID", name)
	}
	bounded, cancel := r.clock.WithTimeout(ctx, r.bootTimeout)
	defer cancel()
	eviction := &policyv1.Eviction{
		ObjectMeta:    metav1.ObjectMeta{Name: name, Namespace: r.namespace},
		DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}},
	}
	for attempts := 1; ; attempts++ {
		answer, err := resend(bounded, r, "evict pod "+name, func() (evictionAnswer, error) {
			if guard != nil {
				if err := guard(bounded); err != nil {
					if errors.Is(err, errEvictionTargetGone) {
						return evictionAnswer{outcome: evictionSettled}, nil
					}
					return evictionAnswer{err: err}, nil
				}
			}
			retryAfter, err := r.sendEviction(bounded, eviction)
			switch {
			case err == nil:
				return evictionAnswer{outcome: evictionAccepted}, nil
			case apierrors.IsConflict(err), apierrors.IsNotFound(err):
				return evictionAnswer{outcome: evictionSettled}, nil
			case apierrors.IsForbidden(err):
				pod, readErr := r.apiPod(bounded, name)
				if readErr == nil && pod != nil && pod.UID != "" && pod.UID != uid {
					return evictionAnswer{outcome: evictionSettled}, nil
				}
				return evictionAnswer{err: errors.Join(err, readErr)}, nil
			case apierrors.IsTooManyRequests(err):
				if seconds, ok := apierrors.SuggestsClientDelay(err); ok {
					retryAfter = max(retryAfter, time.Duration(seconds)*time.Second)
				}
				if apierrors.HasStatusCause(err, policyv1.DisruptionBudgetCause) {
					return evictionAnswer{outcome: evictionBudgetHeld, wait: max(retryAfter, recheckInterval)}, nil
				}
				return evictionAnswer{outcome: evictionOverloaded, wait: max(retryAfter, backoff.Wait(r.busyBackoff, attempts))}, nil
			case evictionAnswerLost(err):
				pod, readErr := r.apiPod(bounded, name)
				if readErr == nil && (pod == nil || pod.UID != uid || pod.DeletionTimestamp != nil) {
					return evictionAnswer{outcome: evictionSettled}, nil
				}
				if readErr == nil && fault.Kubernetes(fault.KubeResend, err).RecognizedTransient() {
					return evictionAnswer{}, err
				}
				return evictionAnswer{err: errors.Join(err, readErr)}, nil
			default:
				return evictionAnswer{}, err
			}
		})
		if err := errors.Join(err, answer.err); err != nil {
			return evictionSettled, fmt.Errorf("evict pod %s (uid %s): %w", name, uid, err)
		}
		if answer.outcome != evictionBudgetHeld && answer.outcome != evictionOverloaded {
			return answer.outcome, nil
		}
		wait, stop := r.clock.WithTimeout(bounded, answer.wait)
		<-wait.Done()
		stop()
		if bounded.Err() != nil {
			return answer.outcome, fmt.Errorf("eviction of pod %s (uid %s) stayed refused: %w", name, uid, bounded.Err())
		}
	}
}

type evictionResponseHeaders struct{}

type evictionTransport struct{ http.RoundTripper }

func (t evictionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.RoundTripper.RoundTrip(req)
	if after, ok := req.Context().Value(evictionResponseHeaders{}).(*string); ok && response != nil {
		*after = response.Header.Get("Retry-After")
	}
	return response, err
}

func (r *Runtime) sendEviction(ctx context.Context, eviction *policyv1.Eviction) (time.Duration, error) {
	core := r.kube.CoreV1()
	client := core.RESTClient()
	if client == nil {
		return 0, core.Pods(r.namespace).EvictV1(ctx, eviction)
	}
	if configured, ok := client.(*rest.RESTClient); ok && configured == nil {
		return 0, core.Pods(r.namespace).EvictV1(ctx, eviction)
	}
	var after string
	ctx = context.WithValue(ctx, evictionResponseHeaders{}, &after)
	err := client.Post().Namespace(r.namespace).Resource("pods").Name(eviction.Name).SubResource("eviction").
		MaxRetries(0).Body(eviction).Do(ctx).Error()
	if n, parseErr := strconv.ParseInt(after, 10, 32); parseErr == nil && n > 0 {
		return time.Duration(n) * time.Second, err
	}
	if until, parseErr := http.ParseTime(after); parseErr == nil {
		return max(0, until.Sub(r.clock.Now())), err
	}
	return 0, err
}

func evictionAnswerLost(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return true
	}
	code := status.Status().Code
	return code == 0 || code == http.StatusRequestTimeout || code >= http.StatusInternalServerError || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err)
}

func builtFromTemplate(pod *corev1.Pod, template podTemplate) bool {
	return builtFromTemplateSpec(pod, template) &&
		heldValues(pod.Labels, template.Metadata.Labels) && heldValues(pod.Annotations, template.Metadata.Annotations)
}

func builtFromTemplateSpec(pod *corev1.Pod, template podTemplate) bool {
	return pod != nil && serviceAccountOr(pod.Spec.ServiceAccountName) == serviceAccountOr(template.Spec.ServiceAccountName) &&
		heldVolumes(pod.Spec.Volumes, template.Spec.Volumes) &&
		sameRender(pod.Spec.InitContainers, template.Spec.InitContainers) && sameRender(pod.Spec.Containers, template.Spec.Containers)
}

func heldValues(built, rendered map[string]string) bool {
	for key, want := range rendered {
		if got, held := built[key]; !held || got != want {
			return false
		}
	}
	return true
}

func heldVolumes(built, rendered []corev1.Volume) bool {
	for _, want := range rendered {
		if !slices.ContainsFunc(built, func(v corev1.Volume) bool {
			if v.Name != want.Name {
				return false
			}
			if want.PersistentVolumeClaim != nil && (v.PersistentVolumeClaim == nil ||
				*v.PersistentVolumeClaim != *want.PersistentVolumeClaim) {
				return false
			}
			if want.Secret != nil && (v.Secret == nil || v.Secret.SecretName != want.Secret.SecretName) {
				return false
			}
			if want.Name == roleSecretsVolume && want.Projected != nil {
				if v.Projected == nil {
					return false
				}
				for _, source := range want.Projected.Sources {
					if source.Secret != nil && !slices.ContainsFunc(v.Projected.Sources, func(s corev1.VolumeProjection) bool {
						return s.Secret != nil && s.Secret.Name == source.Secret.Name
					}) {
						return false
					}
				}
			}
			return true
		}) {
			return false
		}
	}
	return true
}

func sameRender(built, rendered []corev1.Container) bool {
	for _, want := range rendered {
		at := slices.IndexFunc(built, func(c corev1.Container) bool { return c.Name == want.Name })
		if at < 0 {
			return false
		}
		got := built[at]
		if got.Image != want.Image || !slices.Equal(got.Command, want.Command) || !slices.Equal(got.Args, want.Args) {
			return false
		}
		for _, env := range want.Env {
			if i := slices.IndexFunc(got.Env, func(e corev1.EnvVar) bool { return e.Name == env.Name }); i < 0 || got.Env[i].Value != env.Value {
				return false
			}
		}
		for _, mount := range want.VolumeMounts {
			if !slices.ContainsFunc(got.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == mount.Name && m.MountPath == mount.MountPath }) {
				return false
			}
		}
		if !heldResources(got.Resources.Limits, want.Resources.Limits) || !heldResources(got.Resources.Requests, want.Resources.Requests) {
			return false
		}
	}
	return true
}

func heldResources(built, rendered corev1.ResourceList) bool {
	for name, want := range rendered {
		if got, ok := built[name]; !ok || got.Cmp(want) != 0 {
			return false
		}
	}
	return true
}
