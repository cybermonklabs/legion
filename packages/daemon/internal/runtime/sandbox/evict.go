package sandbox

import (
	"context"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) EvictIssuePod(ctx context.Context, issue string, pod runtime.PodIdentity) (runtime.EvictOutcome, error) {
	if pod.Name == "" || pod.UID == "" {
		return 0, fmt.Errorf("sandbox runtime: evict the pod of %s: %w", issue, runtime.ErrNoPodIdentity)
	}
	name, err := r.issueSandbox(issue)
	if err != nil {
		return 0, fmt.Errorf("sandbox runtime: evict the pod of %s: %w", issue, err)
	}
	if pod.Name != name {
		return 0, fmt.Errorf("sandbox runtime: evict the pod of %s: pod %s is not the pod of the issue's Sandbox %s", issue, pod.Name, name)
	}
	return r.evictPod(ctx, name, types.UID(pod.UID))
}

func (r *Runtime) evictPod(ctx context.Context, name string, uid types.UID) (runtime.EvictOutcome, error) {
	eviction := &policyv1.Eviction{
		ObjectMeta:    metav1.ObjectMeta{Name: name, Namespace: r.namespace},
		DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}},
	}
	answered, err := resend(ctx, r, "evict pod "+name, func() (apiAnswer, error) {
		err := r.kube.CoreV1().Pods(r.namespace).EvictV1(ctx, eviction)
		if err == nil || apierrors.IsConflict(err) || apierrors.IsNotFound(err) ||
			apierrors.IsTooManyRequests(err) && apierrors.HasStatusCause(err, policyv1.DisruptionBudgetCause) {
			return apiAnswer{refusal: err}, nil
		}
		return apiAnswer{}, err
	})
	switch refusal := answered.refusal; {
	case err != nil:
		return 0, fmt.Errorf("evict pod %s (uid %s): %w", name, uid, err)
	case refusal == nil:
		return runtime.Evicted, nil
	case apierrors.IsConflict(refusal):
		return runtime.Replaced, nil
	case apierrors.IsNotFound(refusal):
		return runtime.Absent, nil
	}
	return runtime.BudgetRefused, nil
}

type apiAnswer struct{ refusal error }

func (r *Runtime) evictWithin(ctx context.Context, name string, uid types.UID) (runtime.EvictOutcome, error) {
	bounded, cancel := r.clock.WithTimeout(ctx, r.bootTimeout)
	defer cancel()
	for refused := 0; ; refused++ {
		outcome, err := r.evictPod(bounded, name, uid)
		if err != nil || outcome != runtime.BudgetRefused {
			return outcome, err
		}
		if refused == 0 {
			r.log.Info("sandbox runtime: a disruption budget refused the eviction of the pod; nothing was written to it, and the eviction is asked again within its bound",
				"pod", name, "uid", uid, "bound", r.bootTimeout)
		}
		wait, stop := r.clock.WithTimeout(bounded, recheckInterval)
		<-wait.Done()
		stop()
		if bounded.Err() != nil {
			if err := ctx.Err(); err != nil {
				return outcome, err
			}
			return outcome, fmt.Errorf("a disruption budget refused the eviction of pod %s (uid %s) throughout %s; nothing was written to the pod", name, uid, r.bootTimeout)
		}
	}
}

// builtFromTemplate tells whether pod was built from template, where both could be: every value the
// template sets is the pod's. Admission adds containers, env entries, volumes, mounts and default
// resources, so what the pod carries beyond the template is not read. It decides only which template
// the Sandbox keeps as the record of a pod; it never replaces one.
func builtFromTemplate(pod *corev1.Pod, template corev1.PodSpec) bool {
	return pod != nil && serviceAccountOr(pod.Spec.ServiceAccountName) == serviceAccountOr(template.ServiceAccountName) &&
		heldVolumes(pod.Spec.Volumes, template.Volumes) &&
		sameRender(pod.Spec.InitContainers, template.InitContainers) && sameRender(pod.Spec.Containers, template.Containers)
}

func heldVolumes(built, rendered []corev1.Volume) bool {
	for _, want := range rendered {
		if !slices.ContainsFunc(built, func(v corev1.Volume) bool { return v.Name == want.Name }) {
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
