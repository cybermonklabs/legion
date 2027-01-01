package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

var crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

func CheckInstalled(ctx context.Context, rc *rest.Config, ref InstallRef) error {
	c, err := clientsOf(requestConfig(rc))
	if err != nil {
		return err
	}
	return checkInstalled(ctx, c.dyn, c.kube, ref)
}

func checkInstalled(ctx context.Context, dyn dynamic.Interface, kube kubernetes.Interface, ref InstallRef) error {
	var errs []error
	crd, err := dyn.Resource(crdGVR).Get(ctx, ref.CRD, metav1.GetOptions{})
	if err != nil {
		errs = append(errs, refusal(fault.KubeGetCRD, "the Sandbox CRD "+ref.CRD, err))
	} else if !servesVersion(crd, sandboxGVR.Version) {
		errs = append(errs, fmt.Errorf("agent sandbox: the Sandbox CRD %s does not serve %s, the version this runtime speaks",
			ref.CRD, sandboxGVR.Version))
	}
	piece := "the Agent Sandbox controller Deployment " + ref.ControllerNamespace + "/" + ref.ControllerName
	deployment, err := kube.AppsV1().Deployments(ref.ControllerNamespace).Get(ctx, ref.ControllerName, metav1.GetOptions{})
	if err != nil {
		errs = append(errs, refusal(fault.KubeGetControllerDeployment, piece, err))
	} else if deployment.Status.AvailableReplicas < 1 {
		errs = append(errs, fmt.Errorf("agent sandbox: %s has %d available replicas; the controller is not running",
			piece, deployment.Status.AvailableReplicas))
	}
	return errors.Join(errs...)
}

// InstalledCluster names the cluster and namespace that rc and namespace reach: the UID the cluster gave the Sandbox
// CRD ref names, a slash, and namespace. Two clusters never give a CRD one UID, so a release that records it names its
// cluster. It is empty where the CRD carries no UID.
func InstalledCluster(ctx context.Context, rc *rest.Config, ref InstallRef, namespace string) (string, error) {
	c, err := clientsOf(requestConfig(rc))
	if err != nil {
		return "", err
	}
	return installedCluster(ctx, c.dyn, ref, namespace)
}

func installedCluster(ctx context.Context, dyn dynamic.Interface, ref InstallRef, namespace string) (string, error) {
	crd, err := dyn.Resource(crdGVR).Get(ctx, ref.CRD, metav1.GetOptions{})
	if err != nil {
		return "", refusal(fault.KubeGetCRD, "the Sandbox CRD "+ref.CRD, err)
	}
	if crd.GetUID() == "" {
		return "", nil
	}
	return string(crd.GetUID()) + "/" + namespace, nil
}

func refusal(op fault.Op, piece string, err error) error {
	switch fault.Kubernetes(op, err).Class {
	case fault.Gone:
		return fmt.Errorf("agent sandbox: %s is not installed (404): %w", piece, err)
	case fault.Permanent:
		return fmt.Errorf("agent sandbox: %s cannot be read (403): it is absent, or this identity may not get it: %w", piece, err)
	default:
		return fmt.Errorf("agent sandbox: %s could not be read: %w", piece, err)
	}
}

func servesVersion(crd *unstructured.Unstructured, version string) bool {
	versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
	for _, item := range versions {
		entry, _ := item.(map[string]any)
		if entry["name"] == version && entry["served"] == true {
			return true
		}
	}
	return false
}

func CensusLegacyIssueSandboxes(ctx context.Context, rc *rest.Config, namespace, project string, disks IssueDisks, log *slog.Logger) error {
	dyn, err := dynamic.NewForConfig(requestConfig(rc))
	if err != nil {
		return fmt.Errorf("sandbox runtime: dynamic client: %w", err)
	}
	return rejectLegacyIssueSandboxes(ctx, dyn.Resource(sandboxGVR).Namespace(namespace), project, disks, log)
}

type IssueDisks struct {
	Sandbox      SandboxConfig
	StorageClass string
	Volume       resource.Quantity
}

func (o Options) IssueDisks() IssueDisks {
	return IssueDisks{Sandbox: o.Sandbox, StorageClass: o.StorageClass, Volume: o.IssueVolume}
}

func (d IssueDisks) templates(project string, sandbox *unstructured.Unstructured) []volumeClaimTemplate {
	if limitsKept(d.Sandbox.MicroVM) && storedRefusedKept(sandbox) {
		return nil
	}
	mode, _, _ := unstructured.NestedString(sandbox.Object, "spec", "podTemplate", "metadata", "labels", labelWorkspace)
	return d.templatesFor(project, sandbox.GetLabels()[labelIssue], mode == workspaceVirtual, storedOwnsScopedVolume(sandbox))
}

func (d IssueDisks) templatesFor(project, label string, virtual, scoped bool) []volumeClaimTemplate {
	var microVM *MicroVM
	if d.Sandbox.ofIssueLabel(label) == SandboxMicroVM {
		microVM = d.Sandbox.MicroVM
		if microVM != nil && scoped {
			microVM = microVM.retainingVolume()
		}
	}
	if !keptVolume(issuePod{}, microVM, virtual) {
		return nil
	}
	return keptVolumeTemplates(project, label, claimSpec(d.StorageClass, d.Volume, issuePod{}, microVM))
}

func rejectLegacyIssueSandboxes(ctx context.Context, sandboxes dynamic.ResourceInterface, project string, disks IssueDisks, log *slog.Logger) error {
	list, err := sandboxes.List(ctx, metav1.ListOptions{LabelSelector: labelProject + "=" + project})
	if err != nil {
		return fmt.Errorf("sandbox runtime: census existing issue Sandboxes before layout migration: %w", err)
	}
	var refused []string
	for _, object := range list.Items {
		if object.GetLabels()[labelProbe] != "" {
			continue
		}
		if object.GetLabels()[labelCache] != "" {
			if reason := cacheSandboxShape(object); reason != "" {
				refused = append(refused, "cache Sandbox "+object.GetName()+reason)
			}
			continue
		}
		kind, err := podKindOf(object.GetLabels())
		if err != nil {
			refused = append(refused, "legacy issue Sandbox "+object.GetName()+": "+err.Error())
			continue
		}
		if reason := legacyIssueSandbox(object, kind); reason != "" {
			refused = append(refused, "legacy issue Sandbox "+object.GetName()+reason)
			continue
		}
		switch reason, replacement := treeVolumeLayout(object, kind, project, disks); {
		case reason != "":
			refused = append(refused, "Sandbox "+object.GetName()+reason)
		case replacement != "" && storedOwnsScopedVolume(&object):
			log.Warn("sandbox runtime: the issue Sandbox keeps a scoped disk that its next launch cannot replace",
				"sandbox", object.GetName(), "reason", string(replacement))
		case replacement != "":
			log.Info("sandbox runtime: the issue Sandbox does not have the disk shape its launch renders, so the issue's next launch that starts a pod replaces it",
				"sandbox", object.GetName(), "reason", string(replacement))
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return fmt.Errorf("sandbox runtime: %d of project %s's Sandboxes are not pods this runtime builds; migrate or remove each before enabling issue pods: %s",
		len(refused), project, strings.Join(refused, "; "))
}

func treeVolumeLayout(object unstructured.Unstructured, kind podKind, project string, disks IssueDisks) (reason string, replacement sandboxReplacement) {
	const upgrade = "; it is of the tree-volume layout before per-issue volumes, so drain and remove it as docs/kubernetes/upgrading-a-deployment-with-running-trees.md's \"Upgrading a deployment with running trees\" says"
	const unreadable = " has an unreadable volume claim template" + upgrade
	_, issue := kind.(issuePod)
	templates, found, err := unstructured.NestedSlice(object.Object, "spec", "volumeClaimTemplates")
	if err != nil {
		return unreadable, ""
	}
	if !issue && (!found || len(templates) == 0) {
		return " owns no volume" + upgrade, ""
	}
	var held []volumeClaimTemplate
	for _, raw := range templates {
		template, ok := raw.(map[string]any)
		if !ok {
			return unreadable, ""
		}
		name, _, _ := unstructured.NestedString(template, "metadata", "name")
		if name != issueVolume {
			return fmt.Sprintf(" owns a volume claim template named %q, not %q", name, issueVolume) + upgrade, ""
		}
		if issue {
			var decoded volumeClaimTemplate
			if err := k8sruntime.DefaultUnstructuredConverter.FromUnstructured(template, &decoded); err != nil {
				return unreadable, ""
			}
			held = append(held, decoded)
		}
	}
	if !issue {
		return "", ""
	}
	return "", diskShapeChange(held, disks.templates(project, &object))
}

func legacyIssueSandbox(object unstructured.Unstructured, kind podKind) string {
	containers, found, err := unstructured.NestedSlice(object.Object, "spec", "podTemplate", "spec", "containers")
	if err != nil || !found {
		return " has no issue-pod container shape"
	}
	var names []string
	for _, raw := range containers {
		container, ok := raw.(map[string]any)
		if !ok {
			return " has an unreadable container shape"
		}
		name, _ := container["name"].(string)
		names = append(names, name)
	}
	if slices.Equal(names, []string{kind.container()}) {
		return ""
	}
	if _, issue := kind.(issuePod); issue && earlierLayout(names) {
		return ""
	}
	return fmt.Sprintf(" runs containers %v, not the one container %s its labels name", names, kind.container())
}
