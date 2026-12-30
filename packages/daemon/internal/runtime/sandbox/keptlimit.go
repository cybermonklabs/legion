package sandbox

import (
	"context"
	"fmt"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// KeptVolumeLimitReason is the reason of the Event the daemon records on an issue Sandbox it
// made with a pod-owned disk because the project's kept issue-volume claims were at their limit.
const KeptVolumeLimitReason = "KeptVolumeLimitReached"

const keptLimitComponent = "legion-daemon"

// KeptVolumes is a project's count of issue Sandboxes that own a kept claim, read from the
// daemon's Sandbox store, beside the configured limit (nil: no limit) and the number of new
// Sandboxes this process made with a pod-owned disk because the count was at the limit.
type KeptVolumes struct {
	Claims   int
	Limit    *int
	Refusals int64
}

type keptRefusal struct {
	issue        string
	count, limit int
}

func limitsKept(m *MicroVM) bool { return m != nil && m.KeepVolume && m.KeepVolumeLimit != nil }

func (r *Runtime) limitsKeptVolumes() bool { return limitsKept(r.sandboxConfig.MicroVM) }

func (l launch) limitable() bool { return !l.spec.KeepIssueVolume && !l.runsCodex() }

func (r *Runtime) limitExisting(l *launch, s *sandbox) {
	if r.limitsKeptVolumes() && l.limitable() && l.keepsVolume() && !ownsKeptVolume(s) {
		l.keptLimited = true
	}
}

func (r *Runtime) takeKeptTurn(ctx context.Context) (func(), error) {
	select {
	case r.keptTurn <- struct{}{}:
		return func() { <-r.keptTurn }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for the project's turn to count its kept volumes: %w", ctx.Err())
	}
}

func (r *Runtime) countKeptVolumes(ctx context.Context) (int, error) {
	reading, cancel := call(ctx)
	defer cancel()
	list, err := r.sandboxClient().List(reading, metav1.ListOptions{LabelSelector: labelProject + "=" + r.project})
	if err != nil {
		return 0, fmt.Errorf("count the project's Sandboxes that own a kept volume: %w", err)
	}
	count := 0
	for i := range list.Items {
		if storedOwnsKeptVolume(&list.Items[i]) {
			count++
		}
	}
	return count, nil
}

func (r *Runtime) createIssueSandbox(ctx context.Context, l launch) (*sandbox, *keptRefusal, error) {
	if !r.limitsKeptVolumes() || !l.keepsVolume() {
		created, err := r.createSandbox(ctx, l)
		return created, nil, err
	}
	release, err := r.takeKeptTurn(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	if !l.limitable() {
		created, err := r.createSandbox(ctx, l)
		return created, nil, err
	}
	count, err := r.countKeptVolumes(ctx)
	if err != nil {
		return nil, nil, err
	}
	limit := *r.sandboxConfig.MicroVM.KeepVolumeLimit
	if count < limit {
		created, err := r.createSandbox(ctx, l)
		return created, nil, err
	}
	l.keptLimited = true
	refusal := &keptRefusal{issue: l.spec.Issue, count: count, limit: limit}
	created, err := r.createSandbox(ctx, l)
	return created, refusal, err
}

func (r *Runtime) recordKeptRefusal(ctx context.Context, refusal *keptRefusal, s *sandbox) {
	if refusal == nil || ownsKeptVolume(s) {
		return
	}
	r.keptRefusals.Add(1)
	r.log.Warn("sandbox runtime: the project's kept volumes are at their limit, so the issue's new Sandbox gets a pod-owned disk",
		"reason", KeptVolumeLimitReason, "project", r.dispatchProject, "issue", refusal.issue, "sandbox", s.Name, "uid", s.UID,
		"kept", refusal.count, "limit", refusal.limit)
	at := metav1.NewTime(r.clock.Now())
	event := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name: s.Name + "." + strconv.FormatInt(at.UnixNano(), 16), Namespace: r.namespace,
			Labels: map[string]string{labelProject: r.project},
		},
		InvolvedObject: corev1.ObjectReference{
			APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox", Namespace: r.namespace, Name: s.Name, UID: s.UID,
		},
		Reason: KeptVolumeLimitReason,
		Message: fmt.Sprintf("project %s: issue %s gets a pod-owned disk, which ends with its pod: %d issue Sandboxes own a kept volume, at the limit of %d",
			r.dispatchProject, refusal.issue, refusal.count, refusal.limit),
		Type:           corev1.EventTypeWarning,
		Source:         corev1.EventSource{Component: keptLimitComponent},
		FirstTimestamp: at, LastTimestamp: at, Count: 1,
	}
	writing, cancel := call(context.WithoutCancel(ctx))
	defer cancel()
	if _, err := r.kube.CoreV1().Events(r.namespace).Create(writing, event, metav1.CreateOptions{}); err != nil {
		r.log.Warn("sandbox runtime: could not record the kept volume limit's Event on the Sandbox",
			"reason", KeptVolumeLimitReason, "project", r.dispatchProject, "issue", refusal.issue, "sandbox", s.Name, "err", err)
	}
}

// KeptVolumes reads the project's issue Sandboxes that own a kept claim from the daemon's
// Sandbox store; it answers false where no issue pod keeps a volume.
func (r *Runtime) KeptVolumes() (KeptVolumes, bool) {
	m := r.sandboxConfig.MicroVM
	if m == nil || !m.KeepVolume || r.sandboxes == nil {
		return KeptVolumes{}, false
	}
	claims := 0
	for _, item := range r.sandboxes.GetStore().List() {
		if u, ok := item.(*unstructured.Unstructured); ok && storedOwnsKeptVolume(u) {
			claims++
		}
	}
	return KeptVolumes{Claims: claims, Limit: m.KeepVolumeLimit, Refusals: r.keptRefusals.Load()}, true
}
