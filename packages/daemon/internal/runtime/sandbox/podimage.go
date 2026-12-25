package sandbox

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var (
	_ runtime.IssuePodReader    = (*Runtime)(nil)
	_ runtime.IssueVolumeReader = (*Runtime)(nil)
	_ runtime.WorkerImageReader = (*Runtime)(nil)
)

func (r *Runtime) IssuePodImage(issue string) runtime.PodImage {
	pod := r.liveIssuePod(issue)
	if pod == nil {
		return runtime.PodImageUnread
	}
	if _, drifted := imageDrift(pod, r.image); drifted {
		return runtime.PodImageOther
	}
	return runtime.PodImageConfigured
}

func (r *Runtime) WorkerImageReference(loc runtime.Locator) (string, bool) {
	if r.checkLocator(loc) != nil {
		return "", false
	}
	pod := r.liveNamedPod(loc.Sandbox.Name)
	if pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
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
	return r.liveNamedPod(name)
}

func (r *Runtime) liveNamedPod(name string) *corev1.Pod {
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
	return r.IssueKeepsVolumeOf(issue, "", since)
}

func (r *Runtime) IssueKeepsVolumeOf(issue, sandbox string, since time.Time) bool {
	name, err := r.issueSandbox(issue)
	if err != nil {
		return false
	}
	if sandbox != "" {
		token, err := issueToken(r.project, issue)
		if err != nil || !KeyedSandbox(token, sandbox) {
			return false
		}
		name = sandbox
	}
	u, err := r.storedObject(name)
	if err != nil || u == nil {
		return false
	}
	return r.keepsIssueVolume(u, since)
}

func (r *Runtime) keepsIssueVolume(u *unstructured.Unstructured, since time.Time) bool {
	if !storedOwnsKeptVolume(u) || !u.GetCreationTimestamp().Time.Before(since.Truncate(time.Second)) {
		return false
	}
	if mark, _, _ := unstructured.NestedString(u.Object, "metadata", "annotations", volumeResetAnnotation); mark != "" {
		return false
	}
	held, readable := storedClaimTemplates(u)
	if !readable {
		return false
	}
	label, _, _ := unstructured.NestedString(u.Object, "metadata", "labels", labelIssue)
	mode, _, _ := unstructured.NestedString(u.Object, "spec", "podTemplate", "metadata", "labels", labelWorkspace)
	want := IssueDisks{Sandbox: r.sandboxConfig, StorageClass: r.storageClass, Volume: r.volumeSize}.templates(r.project, label, mode == workspaceVirtual)
	return diskShapeChange(held, want) == ""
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
	return r.IssuePodOf(issue, "")
}

func (r *Runtime) IssuePodOf(issue, podUID string) (string, bool) {
	name, _, err := r.issuePodSandbox(issue, podUID)
	if err != nil {
		return "", false
	}
	u, err := r.storedObject(name)
	if err != nil {
		return "", false
	}
	if u == nil {
		return "", true
	}
	pod := r.storedPod(name)
	if !ownedBy(pod, u.GetUID()) {
		return "", true
	}
	return string(pod.UID), true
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
