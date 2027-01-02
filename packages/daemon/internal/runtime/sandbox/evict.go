package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) replaceRunningPod(ctx context.Context, s *sandbox, pod *corev1.Pod, repo ghrepo.Repository, branch string, due func(context.Context) error) error {
	issue, ok := podIssue(pod)
	if !ok {
		return fmt.Errorf("cannot identify the issue of pod %s", pod.UID)
	}
	if branch == "" {
		branch, _ = initFlag(pod.Spec, "--default-branch")
		if poolGuestSpec(pod.Spec) {
			_, adoption, err := r.adoptionOf(ctx, s)
			if err != nil {
				return err
			}
			branch = adoption.DefaultBranch
		}
	}
	l, err := r.podLaunch(runtime.SpawnSpec{Issue: issue, Tree: s.Labels[labelTree], Repository: repo,
		DefaultBranch: branch, KeepIssueVolume: ownsScopedVolume(s)}, s.Name)
	if err != nil {
		return err
	}
	if l.virtual != nil && keptVolume(l.kind, l.microVM, false) && ownsKeptVolume(s) {
		l.virtual = nil
		r.workspaceCache(&l)
	}
	if err := l.kind.prepare(&l); err != nil {
		return err
	}
	l.roles = r.issueRoles
	r.issueSlots(ctx, &l)
	r.limitExisting(&l, s)
	_, _, err = r.replaceByEviction(ctx, s, pod, &l, due)
	return err
}

func (r *Runtime) replaceByEviction(ctx context.Context, s *sandbox, old *corev1.Pod, l *launch, due func(context.Context) error) (*sandbox, *corev1.Pod, error) {
	boot, err := r.provisionSecret(ctx, l, s)
	if err != nil {
		return nil, nil, err
	}
	bundles, err := r.gitHubBundles(ctx, l)
	if err != nil {
		return nil, nil, err
	}
	if l.blockWork() != nil {
		l.workDiskNonce = uuid.NewString()
	}
	want, err := r.launchWant(ctx, *l)
	if err != nil {
		return nil, nil, err
	}
	current, err := r.pinnedIssueSandbox(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	if current.mode() != modeRunning || !sameJudgedSandbox(s, current) || !ownedBy(old, current.UID) || old.UID == "" {
		return nil, nil, runtime.ErrTaskPodHeld
	}
	mark := markOf(current)
	decision, _, err := r.markDecision(ctx, mark, want)
	if err != nil {
		return nil, nil, err
	}
	carried := templateWrite(mark, decision)
	l.gatewayMark = gatewayMark{high: carried.high, seq: carried.seq}
	template := r.podTemplate(*l)
	key := "replacement-" + uuid.NewString()
	for i := range template.Spec.Volumes {
		v := &template.Spec.Volumes[i]
		if v.Name == provisionVolume {
			v.Secret.Items = append(v.Secret.Items, corev1.KeyToPath{Key: key, Path: "replacement"})
		}
	}
	boot.Data[key] = []byte(old.UID)
	if err := r.releaseHolds("replace pod " + old.Name); err != nil {
		return nil, nil, err
	}
	if err := due(ctx); err != nil {
		return nil, nil, err
	}
	if err := r.evictRoundPod(ctx, old.Name, old.UID); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errRoundEviction, err)
	}
	pod, err := r.apiPod(ctx, old.Name)
	if err != nil {
		return nil, nil, err
	}
	if pod != nil && pod.UID == "" {
		return nil, nil, fmt.Errorf("the answer for pod %s has no UID", old.Name)
	}
	if pod != nil && pod.UID != old.UID {
		return nil, nil, errPodNotTheTarget
	}
	latest, err := r.pinnedIssueSandbox(ctx, current)
	if err != nil {
		return nil, nil, err
	}
	if !sameJudgedSandbox(current, latest) {
		return nil, nil, runtime.ErrTaskPodHeld
	}
	current = latest
	annotations := maps.Clone(current.Annotations)
	if annotations == nil {
		annotations = map[string]string{}
	}
	for name, value := range replacementAnnotations(current, old, displacement{uid: old.UID, kind: roundReplacement}) {
		if value == nil {
			delete(annotations, name)
		} else {
			annotations[name] = *value
		}
	}
	published, err := r.patch(ctx, current,
		jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: current.ResourceVersion},
		jsonPatchOp{Op: "add", Path: "/metadata/annotations", Value: annotations},
		jsonPatchOp{Op: "add", Path: "/spec/podTemplate", Value: template})
	if err != nil {
		return nil, nil, err
	}
	next, err := r.awaitNewPod(ctx, published, map[types.UID]bool{old.UID: true})
	if err != nil {
		r.tellFailure(ctx, published, runtime.PodFailure{Update: true}, err)
		return nil, nil, err
	}
	if next.UID == "" {
		return nil, nil, fmt.Errorf("the answer for pod %s has no UID", old.Name)
	}
	if !hasReplacementKey(next, key) {
		latest, err := r.pinnedIssueSandbox(ctx, published)
		if err != nil {
			return nil, nil, err
		}
		if !sameJudgedSandbox(published, latest) {
			return nil, nil, errPodNotTheTarget
		}
		_, err = r.patch(ctx, latest,
			jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: latest.ResourceVersion},
			jsonPatchOp{Op: "add", Path: "/spec/podTemplate", Value: current.Spec.PodTemplate})
		if err != nil {
			return nil, nil, fmt.Errorf("restore the previous template after pod %s won the replacement: %w", next.UID, err)
		}
		return nil, nil, errPodNotTheTarget
	}
	if l.spec.Claim == "" && !l.spec.KeepIssueVolume && (r.supersededDisk(published, *l) != "" || volumeReset(published, next) != "") {
		return published, next, nil
	}
	if err := r.writeRoleBundles(ctx, published, l, bundles); err != nil {
		return nil, nil, err
	}
	if err := r.upsertSecret(ctx, boot); err != nil {
		return nil, nil, err
	}
	if err := r.checkSelectedReplacement(ctx, published, next, key); err != nil {
		return nil, nil, err
	}
	if err := r.bindLauncherSecrets(ctx, published, l.roles, l.launcherSecrets, string(next.UID)); err != nil {
		return nil, nil, err
	}
	dropped := slices.DeleteFunc(templateRoles(s), func(role claim.Role) bool { return slices.Contains(l.roles, role) })
	if err := r.deleteRoleSecrets(ctx, published, dropped); err != nil {
		return nil, nil, err
	}
	return published, next, nil
}

var errRoundEviction = errors.New("the eviction of the update round's pod did not land")

func hasReplacementKey(pod *corev1.Pod, key string) bool {
	for _, v := range pod.Spec.Volumes {
		if v.Name == provisionVolume && v.Secret != nil {
			return slices.ContainsFunc(v.Secret.Items, func(item corev1.KeyToPath) bool { return item.Key == key })
		}
	}
	return false
}

func (r *Runtime) checkSelectedReplacement(ctx context.Context, s *sandbox, next *corev1.Pod, key string) error {
	pod, err := r.apiPod(ctx, s.Name)
	if err != nil {
		return err
	}
	if !ownedBy(pod, s.UID) || pod.UID == "" || pod.UID != next.UID || pod.DeletionTimestamp != nil || !hasReplacementKey(pod, key) {
		return errPodNotTheTarget
	}
	return nil
}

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
