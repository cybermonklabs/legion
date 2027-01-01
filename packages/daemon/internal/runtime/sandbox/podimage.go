package sandbox

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodReader            = (*Runtime)(nil)
	_ runtime.IssueVolumeReader         = (*Runtime)(nil)
	_ runtime.IssueVolumeRecoveryReader = (*Runtime)(nil)
	_ runtime.WorkerImageReader         = (*Runtime)(nil)
)

func (r *Runtime) WorkerImageReference(issue string) (string, bool) {
	pod := r.liveIssuePod(issue)
	if pod == nil {
		return "", false
	}
	for _, container := range pod.Spec.Containers {
		if container.Name == runtime.IssuePodContainer && container.Image != "" {
			return container.Image, true
		}
	}
	return "", false
}

func (r *Runtime) liveIssuePod(issue string) *corev1.Pod {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return nil
	}
	s, err := r.storedSandbox(name)
	if err != nil || s == nil {
		return nil
	}
	pod := r.storedPod(name)
	if !ownedBy(pod, s.UID) || terminal(pod) {
		return nil
	}
	return pod
}

type podLiveness struct {
	live, stuck                    bool
	unstarted, scheduledFor, bound time.Duration
}

func (r *Runtime) podLiveness(pod *corev1.Pod, uid types.UID, suspended, keptVolume bool) podLiveness {
	_, initExit := failedInit(pod)
	l := podLiveness{bound: r.startBoundFor(keptVolume)}
	l.live = !suspended && ownedBy(pod, uid) && !terminal(pod) && initExit == nil
	l.unstarted, l.scheduledFor, l.stuck = neverStarted(pod, r.now(), l.bound)
	return l
}

func (r *Runtime) IssueSandbox(issue string) (string, bool) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return "", false
	}
	u, took, kept, err := r.storedTaken(name)
	if err != nil || u == nil {
		return "", false
	}
	deleting, _, _ := unstructured.NestedFieldNoCopy(u.Object, "metadata", "deletionTimestamp")
	if deleting != nil || kept && took.uid == u.GetUID() || releasedKept(u) {
		return "", false
	}
	return name, true
}

func releasedKept(u *unstructured.Unstructured) bool {
	mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode")
	return mode == modeSuspended && recordsRelease(u, u.GetUID()) && storedOwnsKeptVolume(u)
}

func (r *Runtime) IssueKeepsVolume(issue string, since time.Time) bool {
	return r.IssueVolumeRecovery(issue, since).Kept
}

// IssueDiskEndsWithPod reads the issue's Sandbox from the daemon's Sandbox store and answers
// whether it owns no kept claim, so its disk ends with its pod. It answers false where it cannot
// read the Sandbox or its claim templates.
func (r *Runtime) IssueDiskEndsWithPod(issue string) bool {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return false
	}
	u, err := r.storedObject(name)
	if err != nil || u == nil {
		return false
	}
	if _, readable := storedClaimTemplates(u); !readable {
		return false
	}
	return !storedOwnsKeptVolume(u)
}

func (r *Runtime) IssueVolumeRecovery(issue string, since time.Time) runtime.IssueVolumeRecovery {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return runtime.IssueVolumeRecovery{}
	}
	u, err := r.storedObject(name)
	if err != nil || u == nil {
		return runtime.IssueVolumeRecovery{}
	}
	return r.issueVolumeRecovery(u, since)
}

func (r *Runtime) keepsIssueVolume(u *unstructured.Unstructured, since time.Time) bool {
	recovery := r.issueVolumeRecovery(u, since)
	return recovery.Kept && recovery.BlockedBy == ""
}

func (r *Runtime) issueVolumeRecovery(u *unstructured.Unstructured, since time.Time) runtime.IssueVolumeRecovery {
	if !storedOwnsKeptVolume(u) || !u.GetCreationTimestamp().Time.Before(since.Truncate(time.Second)) {
		return runtime.IssueVolumeRecovery{}
	}
	scoped := storedOwnsScopedVolume(u)
	if mark, _, _ := unstructured.NestedString(u.Object, "metadata", "annotations", volumeResetAnnotation); mark != "" && !scoped {
		return runtime.IssueVolumeRecovery{}
	}
	held, readable := storedClaimTemplates(u)
	if !readable {
		return runtime.IssueVolumeRecovery{}
	}
	want := IssueDisks{Sandbox: r.sandboxConfig, StorageClass: r.storageClass, Volume: r.volumeSize}.templates(r.project, u)
	change := diskShapeChange(held, want)
	if change == "" || scoped {
		return runtime.IssueVolumeRecovery{Kept: true, BlockedBy: string(change)}
	}
	return runtime.IssueVolumeRecovery{}
}

func storedClaimTemplates(u *unstructured.Unstructured) ([]volumeClaimTemplate, bool) {
	field, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "volumeClaimTemplates")
	stored, _ := field.([]any)
	templates := make([]volumeClaimTemplate, 0, len(stored))
	for _, item := range stored {
		object, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		var template volumeClaimTemplate
		if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(object, &template); err != nil {
			return nil, false
		}
		templates = append(templates, template)
	}
	return templates, true
}

func (r *Runtime) IssuePod(issue string) (string, bool) {
	pod, read := r.ownedIssuePod(issue)
	if pod == nil {
		return "", read
	}
	return string(pod.UID), read
}

// IssuePodProcess reports whether the original Pod is absent, available, or still present but unavailable.
func (r *Runtime) IssuePodProcess(issue, podUID string) runtime.IssuePodProcessState {
	if podUID == "" {
		return runtime.IssuePodProcessUnread
	}
	pod, read := r.ownedIssuePod(issue)
	switch {
	case !read:
		return runtime.IssuePodProcessUnread
	case pod == nil || string(pod.UID) != podUID:
		return runtime.IssuePodProcessAbsent
	case terminal(pod) || pod.DeletionTimestamp != nil:
		return runtime.IssuePodProcessUnavailable
	default:
		return runtime.IssuePodProcessAvailable
	}
}

func (r *Runtime) ownedIssuePod(issue string) (*corev1.Pod, bool) {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return nil, false
	}
	u, err := r.storedObject(name)
	if err != nil {
		return nil, false
	}
	if u == nil {
		return nil, true
	}
	pod := r.storedPod(name)
	if !ownedBy(pod, u.GetUID()) {
		return nil, true
	}
	return pod, true
}

func (r *Runtime) VirtualWorkspaceOf(loc runtime.Locator) (bool, error) {
	if loc.Sandbox == nil || loc.Sandbox.Namespace != r.namespace || loc.Sandbox.Container != runtime.IssuePodContainer {
		return false, fmt.Errorf("locator does not name an issue pod in %s", r.namespace)
	}
	place := loc.Sandbox
	owner, err := r.storedObject(place.Name)
	if err != nil || owner == nil {
		return false, fmt.Errorf("read sandbox %s for workspace kind: %v", place.Name, err)
	}
	pod := r.storedPod(place.Name)
	if !ownedBy(pod, owner.GetUID()) || string(pod.UID) != place.PodUID {
		return false, fmt.Errorf("pod %s with uid %s is not the live pod of %s", place.Name, place.PodUID, place.Name)
	}
	return pod.Labels[labelWorkspace] == workspaceVirtual, nil
}
