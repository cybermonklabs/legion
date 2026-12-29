package sandbox

import (
	"context"
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.ProjectPods = (*Runtime)(nil)

func (r *Runtime) ProjectSandboxes(context.Context) ([]runtime.ProjectSandbox, error) {
	if err := r.sandboxFeed.check(); err != nil {
		return nil, fmt.Errorf("list the project's Sandboxes: %w", err)
	}
	var listed []runtime.ProjectSandbox
	for _, obj := range r.sandboxes.GetStore().List() {
		listed = r.appendProjectSandbox(listed, obj.(*unstructured.Unstructured))
	}
	sortProjectSandboxes(listed)
	return listed, nil
}

func (r *Runtime) ProjectSandboxesFromAPI(ctx context.Context) ([]runtime.ProjectSandbox, error) {
	list, err := r.sandboxClient().List(ctx, metav1.ListOptions{LabelSelector: labelProject + "=" + r.project})
	if err != nil {
		return nil, fmt.Errorf("list the project's Sandboxes from the API server: %w", err)
	}
	var listed []runtime.ProjectSandbox
	for i := range list.Items {
		listed = r.appendProjectSandbox(listed, &list.Items[i])
	}
	sortProjectSandboxes(listed)
	return listed, nil
}

func (r *Runtime) appendProjectSandbox(listed []runtime.ProjectSandbox, u *unstructured.Unstructured) []runtime.ProjectSandbox {
	if u.GetDeletionTimestamp() != nil {
		return listed
	}
	return append(listed, r.projectSandbox(u))
}

func sortProjectSandboxes(listed []runtime.ProjectSandbox) {
	slices.SortFunc(listed, func(a, b runtime.ProjectSandbox) int { return strings.Compare(a.Name, b.Name) })
}

func (r *Runtime) projectSandbox(u *unstructured.Unstructured) runtime.ProjectSandbox {
	labels := u.GetLabels()
	listed := runtime.ProjectSandbox{Name: u.GetName(), UID: string(u.GetUID()), Kind: projectSandboxKind(labels)}
	if listed.Kind == runtime.ProjectSandboxIssue {
		listed.Issue, listed.Tree = labels[labelIssue], labels[labelTree]
	}
	pod := r.storedPod(u.GetName())
	if ownedBy(pod, u.GetUID()) && !terminal(pod) {
		listed.PodUID = string(pod.UID)
		listed.ConfiguredImage = r.configuredImageDrift(pod) == nil
	}
	return listed
}

// CheckProjectReleaseWorker reads the selected Sandbox and its exact living Pod from the API server.
func (r *Runtime) CheckProjectReleaseWorker(ctx context.Context, target runtime.ProjectSandbox) error {
	owner, err := r.sandboxClient().Get(ctx, target.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read the release's Sandbox %s: %w", target.Name, err)
	}
	labels := owner.GetLabels()
	if target.UID == "" || string(owner.GetUID()) != target.UID || owner.GetDeletionTimestamp() != nil ||
		labels[labelProject] != r.project || projectSandboxKind(labels) != target.Kind ||
		labels[labelIssue] != target.Issue || labels[labelTree] != target.Tree {
		return fmt.Errorf("the release's Sandbox %s no longer matches its inventory", target.Name)
	}
	pod, err := r.apiPod(ctx, target.Name)
	if err != nil {
		return err
	}
	if !ownedBy(pod, owner.GetUID()) || string(pod.UID) != target.PodUID || pod.DeletionTimestamp != nil || terminal(pod) {
		return fmt.Errorf("the release's Pod of Sandbox %s no longer matches its inventory", target.Name)
	}
	return nil
}

func projectSandboxKind(labels map[string]string) runtime.ProjectSandboxKind {
	switch {
	case labels[labelProbe] != "":
		return runtime.ProjectSandboxProbe
	case labels[labelCache] != "":
		return runtime.ProjectSandboxCache
	}
	switch kind, _ := podKindOf(labels); kind.(type) {
	case issuePod:
		return runtime.ProjectSandboxIssue
	case controllerPod:
		return runtime.ProjectSandboxController
	}
	return runtime.ProjectSandboxUnknown
}

func (r *Runtime) DeleteProjectSandbox(ctx context.Context, name string) error {
	release, err := r.lockPod(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	u, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		return nil
	}
	if err != nil {
		return fmt.Errorf("delete Sandbox %s: read it: %w", name, err)
	}
	labels := u.GetLabels()
	if labels[labelProject] != r.project {
		return fmt.Errorf("delete Sandbox %s: it is no Sandbox of project %s", name, r.project)
	}
	kind := projectSandboxKind(labels)
	if kind != runtime.ProjectSandboxCache && kind != runtime.ProjectSandboxProbe {
		return fmt.Errorf("delete Sandbox %s: it is a Sandbox of kind %s, which this delete does not take", name, kind)
	}
	if u.GetDeletionTimestamp() != nil {
		return nil
	}
	s, err := decodeSandbox(u)
	if err != nil {
		return err
	}
	return r.deleteFencedOrRefuse(ctx, s, "sandbox runtime: the project release deleted a Sandbox", "kind", string(kind))
}
