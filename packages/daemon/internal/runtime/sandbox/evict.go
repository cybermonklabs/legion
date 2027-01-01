package sandbox

import (
	"context"
	"errors"
	"fmt"

	authzv1 "k8s.io/api/authorization/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

// errPodNotTheTarget is an eviction that found no pod of that name with the UID it names: the pod is
// gone, or a successor stands in its place. Nothing of the successor is touched.
var errPodNotTheTarget = errors.New("the pod of that name is not the pod the eviction names")

// evictRoundPod asks the API server to evict the pod by its name, on the condition that it still has
// the UID the replacement decided on, so a late request cannot end a successor of the same name.
func (r *Runtime) evictRoundPod(ctx context.Context, name string, uid types.UID) error {
	displacement{uid: uid, kind: roundReplacement}.meanToEnd(ctx, r, nil)
	err := r.kube.CoreV1().Pods(r.namespace).EvictV1(ctx, &policyv1.Eviction{
		ObjectMeta:    metav1.ObjectMeta{Name: name, Namespace: r.namespace},
		DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}},
	})
	switch {
	case err == nil:
		return nil
	case apierrors.IsNotFound(err), apierrors.IsConflict(err):
		err = fmt.Errorf("evict pod %s (%s): %w: %w", name, uid, errPodNotTheTarget, err)
	case apierrors.IsTooManyRequests(err):
		err = fmt.Errorf("evict pod %s (%s): a disruption budget holds it: %w: %w", name, uid, runtime.ErrEvictionRefused, err)
	case apierrors.IsForbidden(err):
		err = r.forbiddenEviction(ctx, name, uid, err)
	default:
		err = fmt.Errorf("evict pod %s (%s): %w", name, uid, err)
	}
	r.forgetIntendedEnd(string(uid))
	return err
}

// forbiddenEviction reads the daemon's permission and the pod again after a 403. Only a live pod of
// that name with another UID proves that the pod was replaced; the same UID is a refusal, and a read
// that fails proves nothing. It never falls back to a delete.
func (r *Runtime) forbiddenEviction(ctx context.Context, name string, uid types.UID, refusal error) error {
	permission := r.evictionPermission(ctx, name)
	pod, err := r.apiPod(ctx, name)
	switch {
	case err != nil:
		return fmt.Errorf("evict pod %s (%s): the API server answered 403 (%w), %s, and the read of the pod failed, which proves no replacement (%w): %w",
			name, uid, refusal, permission, err, runtime.ErrEvictionRefused)
	case pod == nil:
		return fmt.Errorf("evict pod %s (%s): the API server answered 403 (%w), %s, and no pod of that name stands, which proves no replacement: %w",
			name, uid, refusal, permission, runtime.ErrEvictionRefused)
	case pod.UID == uid:
		return fmt.Errorf("evict pod %s (%s): the API server answered 403 (%w), %s, and the pod still has that UID: %w",
			name, uid, refusal, permission, runtime.ErrEvictionRefused)
	case pod.DeletionTimestamp != nil:
		return fmt.Errorf("evict pod %s (%s): the API server answered 403 (%w), %s, and pod %s of that name is ending, which proves no replacement: %w",
			name, uid, refusal, permission, pod.UID, runtime.ErrEvictionRefused)
	}
	r.log.Info("sandbox runtime: an eviction the API server refused with 403 named a pod that a live successor has replaced; nothing is evicted",
		"pod", name, "uid", uid, "successor", pod.UID, "permission", permission)
	return fmt.Errorf("evict pod %s (%s): live pod %s stands in its place: %w", name, uid, pod.UID, errPodNotTheTarget)
}

func (r *Runtime) evictionPermission(ctx context.Context, name string) string {
	review, err := r.kube.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authzv1.SelfSubjectAccessReview{
		Spec: authzv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authzv1.ResourceAttributes{
			Namespace: r.namespace, Verb: "create", Resource: "pods", Subresource: "eviction", Name: name,
		}},
	}, metav1.CreateOptions{})
	switch {
	case err != nil:
		return "the daemon could not read its permission to evict it (" + err.Error() + ")"
	case review.Status.Allowed:
		return "the daemon's role allows create on pods/eviction, so admission refused it"
	}
	return "the daemon's role does not allow create on pods/eviction (" + review.Status.Reason + ")"
}

func (r *Runtime) forgetIntendedEnd(uid string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.intendedEnds, uid)
}
