package sandboxmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes/scheme"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// The Agent Sandbox runtime's names, as package sandbox writes them (names.go, probe.go, types.go).
// The move reads them from a cluster that a daemon of the Sandbox runtime ran on; it imports
// nothing of that runtime, which the actors runtime does not build.
var sandboxGVR = schema.GroupVersionResource{Group: "agents.x-k8s.io", Version: "v1beta1", Resource: "sandboxes"}

const (
	labelProject  = "legion.dev/project"
	labelTree     = "legion.dev/tree"
	labelIssue    = "legion.dev/issue"
	labelRole     = "legion.dev/role"
	labelCache    = "legion.dev/cache"
	labelProbe    = "legion.dev/probe"
	diskTemplate  = "issue"
	modeSuspended = "Suspended"
	copyContainer = "copy"
	copyDeadline  = int64(3600)
	// rolesContainer is the container of an issue pod that runs its roles, whose /legion is the
	// issue's disk (runtime.IssuePodContainer).
	rolesContainer = "roles"
)

var copyDigest = regexp.MustCompile(`^[^[:space:]@]+@sha256:[0-9a-f]{64}$`)

// CopyPlacement is where a copy pod runs: a node that can attach the old disks.
type CopyPlacement struct {
	NodeSelector map[string]string
	Tolerations  []corev1.Toleration
}

// Kubernetes is the old cluster of a project that the Agent Sandbox runtime ran.
type Kubernetes struct {
	Project   string
	Namespace string
	Config    *rest.Config
	Core      coreclient.CoreV1Interface
	Dynamic   dynamic.Interface
	// Image is the copy pod's image, pinned by digest; it needs sh and tar.
	Image     string
	Placement CopyPlacement
	// InPlace is the project release under the Sandbox runtime, which stopped the pod's claims
	// itself before the move: the fence then suspends nothing, and the copy tars the disk in the
	// running pod's roles container, so an issue pod whose only disk goes with it is saved too. A
	// kept disk with no pod still needs the copy pod and its Image.
	InPlace bool
	// Poll is the pause between reads that wait; zero is a second. Bound bounds each wait; zero is
	// five minutes.
	Poll  time.Duration
	Bound time.Duration
}

// Check refuses a configuration the move cannot run with.
func (k Kubernetes) Check() error {
	switch {
	case k.Project == "" || k.Namespace == "":
		return errors.New("the move needs the project and the old cluster's namespace")
	case !k.InPlace && !copyDigest.MatchString(k.Image), k.Image != "" && !copyDigest.MatchString(k.Image):
		return fmt.Errorf("the move's copy image %q is not pinned by digest", k.Image)
	case k.Core == nil || k.Dynamic == nil || k.Config == nil:
		return errors.New("the move needs clients of the old cluster")
	}
	return nil
}

func (k Kubernetes) poll() time.Duration {
	if k.Poll > 0 {
		return k.Poll
	}
	return time.Second
}

func (k Kubernetes) bound() time.Duration {
	if k.Bound > 0 {
		return k.Bound
	}
	return 5 * time.Minute
}

func (k Kubernetes) sandboxes() dynamic.ResourceInterface {
	return k.Dynamic.Resource(sandboxGVR).Namespace(k.Namespace)
}

// KindOf is the kind of a Sandbox by its labels, as the Sandbox runtime reads them.
func KindOf(labels map[string]string) Kind {
	switch {
	case labels[labelProbe] != "":
		return KindProbe
	case labels[labelCache] != "":
		return KindCache
	case labels[labelIssue] != "":
		return KindIssue
	case labels[labelRole] == "controller" && labels[labelTree] == "":
		return KindController
	}
	return KindUnknown
}

func (k Kubernetes) Sandboxes(ctx context.Context) ([]Sandbox, error) {
	list, err := k.sandboxes().List(ctx, metav1.ListOptions{LabelSelector: labelProject + "=" + k.Project})
	if err != nil {
		return nil, err
	}
	var listed []Sandbox
	for i := range list.Items {
		u := &list.Items[i]
		if u.GetLabels()[labelProject] != k.Project {
			continue
		}
		s := Sandbox{Name: u.GetName(), UID: string(u.GetUID()), Kind: KindOf(u.GetLabels())}
		if s.Kind == KindIssue {
			s.Issue = u.GetLabels()[labelIssue]
		}
		if keptDisk(u) {
			s.Claim = diskTemplate + "-" + s.Name
		}
		pod, err := k.pod(ctx, s)
		if err != nil {
			return nil, err
		}
		if pod != nil {
			s.PodUID = string(pod.UID)
		}
		listed = append(listed, s)
	}
	slices.SortFunc(listed, func(a, b Sandbox) int { return strings.Compare(a.Name, b.Name) })
	return listed, nil
}

// keptDisk says whether the Sandbox owns its disk as a claim of its own, which its suspension
// keeps: the controller's, and a kept volume of an issue's microVM pod.
func keptDisk(u *unstructured.Unstructured) bool {
	templates, _, _ := unstructured.NestedSlice(u.Object, "spec", "volumeClaimTemplates")
	for _, t := range templates {
		if m, ok := t.(map[string]any); ok {
			if name, _, _ := unstructured.NestedString(m, "metadata", "name"); name == diskTemplate {
				return true
			}
		}
	}
	return false
}

// pod answers the Sandbox's pod that is not done, or nil. The Sandbox's pod has the Sandbox's name
// and the Sandbox as its controller.
func (k Kubernetes) pod(ctx context.Context, s Sandbox) (*corev1.Pod, error) {
	pod, err := k.Core.Pods(k.Namespace).Get(ctx, s.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	owned := slices.ContainsFunc(pod.OwnerReferences, func(o metav1.OwnerReference) bool { return string(o.UID) == s.UID })
	if !owned {
		return nil, nil
	}
	return pod, nil
}

// Fence suspends the Sandbox, with its UID as the precondition, and waits until its pod is gone. A
// Sandbox whose running pod holds its only disk is refused with ErrDiskGoesWithPod. In place, the
// release stopped the pod's claims, and the fence suspends nothing.
func (k Kubernetes) Fence(ctx context.Context, s Sandbox) error {
	if k.InPlace {
		return nil
	}
	pod, err := k.pod(ctx, s)
	if err != nil {
		return err
	}
	if pod != nil && s.Claim == "" && s.Kind != KindCache && s.Kind != KindProbe {
		return ErrDiskGoesWithPod
	}
	body, err := json.Marshal(map[string]any{"metadata": map[string]any{"uid": s.UID}, "spec": map[string]any{"operatingMode": modeSuspended}})
	if err != nil {
		return err
	}
	if _, err := k.sandboxes().Patch(ctx, s.Name, types.MergePatchType, body, metav1.PatchOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("suspend the Sandbox %s: %w", s.Name, err)
	}
	waiting, cancel := context.WithTimeout(ctx, k.bound())
	defer cancel()
	return wait.PollUntilContextCancel(waiting, k.poll(), true, func(ctx context.Context) (bool, error) {
		pod, err := k.pod(ctx, s)
		return pod == nil, err
	})
}

func (k Kubernetes) copyPod(s Sandbox, name string) (*corev1.Pod, error) {
	if len(validation.IsDNS1123Label(name)) != 0 || len(validation.IsDNS1123Subdomain(s.Claim)) != 0 {
		return nil, fmt.Errorf("a copy pod needs a DNS label for its name and a claim, not %q and %q", name, s.Claim)
	}
	no, yes, root := false, true, int64(0)
	deadline := copyDeadline
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: k.Namespace, Name: name, Labels: map[string]string{labelProject: k.Project, "legion.dev/move-copy": "true"}},
		Spec: corev1.PodSpec{
			AutomountServiceAccountToken: &no, EnableServiceLinks: &no,
			RestartPolicy: corev1.RestartPolicyNever, ActiveDeadlineSeconds: &deadline,
			NodeSelector: maps.Clone(k.Placement.NodeSelector), Tolerations: slices.Clone(k.Placement.Tolerations),
			SecurityContext: &corev1.PodSecurityContext{RunAsUser: &root, RunAsGroup: &root,
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			Volumes: []corev1.Volume{{Name: "disk", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: s.Claim, ReadOnly: true}}}},
			Containers: []corev1.Container{{Name: copyContainer, Image: k.Image, Command: []string{"sleep", "3600"},
				// DAC_OVERRIDE alone, so tar reads each role's files whatever their owner; the disk
				// is mounted read-only.
				SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: &no, ReadOnlyRootFilesystem: &yes,
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: []corev1.Capability{"DAC_OVERRIDE"}}},
				VolumeMounts: []corev1.VolumeMount{{Name: "disk", MountPath: "/legion", ReadOnly: true}}}},
		},
	}, nil
}

// copyScript tars the paths that exist under /legion, less the caches of the volume, and tar alone
// reads the disk. It writes an empty stream when no path exists.
const copyScript = `cd /legion || exit 1
set -- $(for p in "$@"; do if [ -e "$p" ] || [ -L "$p" ]; then printf '%s\n' "$p"; fi; done)
[ "$#" -gt 0 ] || exit 0
exec tar --numeric-owner --exclude=./scratch/tmp --exclude=./go/build --exclude=./scratch/cache --exclude=./scratch/bun/install/cache -cf - "$@"`

// Copy copies paths of the Sandbox's disk through a copy pod that mounts its claim read-only, or, in
// place, through tar in the Sandbox's running pod.
func (k Kubernetes) Copy(ctx context.Context, s Sandbox, name string, paths []string, out io.Writer) (err error) {
	for _, p := range paths {
		if _, err := Name(p); err != nil {
			return err
		}
	}
	if k.InPlace {
		pod, err := k.pod(ctx, s)
		switch {
		case err != nil:
			return err
		case pod != nil && pod.Status.Phase == corev1.PodRunning:
			ctx, cancel := context.WithTimeout(ctx, time.Duration(copyDeadline)*time.Second)
			defer cancel()
			return k.tar(ctx, s, pod.Name, rolesContainer, paths, out)
		case s.Claim == "":
			return ErrNoDisk
		case k.Image == "":
			return fmt.Errorf("the kept disk of %s has no running pod to tar it in, and the release names no copy image", s.Name)
		}
	}
	if s.Claim == "" {
		if pod, err := k.pod(ctx, s); err != nil || pod != nil {
			return errors.Join(err, ErrDiskGoesWithPod)
		}
		return ErrNoDisk
	}
	spec, err := k.copyPod(s, name)
	if err != nil {
		return err
	}
	pods := k.Core.Pods(k.Namespace)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(copyDeadline)*time.Second)
	defer cancel()
	pod, err := pods.Create(ctx, spec, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create the copy pod %s: %w", name, err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if gone, removeErr := k.RemoveCopyPod(cleanup, name); removeErr != nil || !gone {
			err = errors.Join(err, removeErr, fmt.Errorf("the copy pod %s may remain", name))
		}
	}()
	if err := wait.PollUntilContextCancel(ctx, k.poll(), true, func(ctx context.Context) (bool, error) {
		current, err := pods.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		if current.UID != pod.UID || current.Status.Phase == corev1.PodFailed || current.Status.Phase == corev1.PodSucceeded {
			return false, errors.New("the copy pod ended or changed before it copied")
		}
		for _, status := range current.Status.ContainerStatuses {
			if status.Name == copyContainer && status.State.Running != nil {
				return true, nil
			}
		}
		return false, nil
	}); err != nil {
		return fmt.Errorf("wait for the copy pod %s: %w", name, err)
	}
	return k.tar(ctx, s, name, copyContainer, paths, out)
}

// tar runs copyScript in the container of the pod and writes its tar stream to out.
func (k Kubernetes) tar(ctx context.Context, s Sandbox, pod, container string, paths []string, out io.Writer) error {
	command := append([]string{"sh", "-c", copyScript, "copy"}, paths...)
	request := k.Core.RESTClient().Post().Resource("pods").Namespace(k.Namespace).Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{Container: container, Command: command, Stdout: true, Stderr: true}, scheme.ParameterCodec)
	exec, err := remotecommand.NewSPDYExecutor(k.Config, http.MethodPost, request.URL())
	if err != nil {
		return err
	}
	var stderr strings.Builder
	if err := exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: out, Stderr: &limited{w: &stderr, n: 4096}}); err != nil {
		return fmt.Errorf("tar the disk of %s: %w: %s", s.Name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

type limited struct {
	w io.Writer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if l.n > 0 {
		keep := p[:min(len(p), l.n)]
		l.n -= len(keep)
		_, _ = l.w.Write(keep)
	}
	return len(p), nil
}

func (k Kubernetes) RemoveCopyPod(ctx context.Context, name string) (bool, error) {
	pods := k.Core.Pods(k.Namespace)
	if err := pods.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("delete the copy pod %s: %w", name, err)
	}
	waiting, cancel := context.WithTimeout(ctx, k.bound())
	defer cancel()
	err := wait.PollUntilContextCancel(waiting, k.poll(), true, func(ctx context.Context) (bool, error) {
		_, err := pods.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	})
	return err == nil, err
}

// Delete deletes the Sandbox, with its UID as the precondition, then its claim, and waits until a
// read shows both gone.
func (k Kubernetes) Delete(ctx context.Context, s Sandbox) error {
	uid := types.UID(s.UID)
	foreground := metav1.DeletePropagationForeground
	err := k.sandboxes().Delete(ctx, s.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}, PropagationPolicy: &foreground})
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return fmt.Errorf("delete the Sandbox %s: %w", s.Name, err)
	}
	waiting, cancel := context.WithTimeout(ctx, k.bound())
	defer cancel()
	if err := wait.PollUntilContextCancel(waiting, k.poll(), true, func(ctx context.Context) (bool, error) {
		u, err := k.sandboxes().Get(ctx, s.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return err == nil && string(u.GetUID()) != s.UID, err
	}); err != nil {
		return fmt.Errorf("wait until the Sandbox %s is gone: %w", s.Name, err)
	}
	if s.Claim == "" {
		return nil
	}
	claims := k.Core.PersistentVolumeClaims(k.Namespace)
	claim, err := claims.Get(ctx, s.Claim, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	// The claim is the Sandbox's own only when the Sandbox was its owner; a claim of the same name
	// that another Sandbox owns is left.
	if len(claim.OwnerReferences) > 0 && !slices.ContainsFunc(claim.OwnerReferences, func(o metav1.OwnerReference) bool { return string(o.UID) == s.UID }) {
		return nil
	}
	claimUID := claim.UID
	if err := claims.Delete(ctx, s.Claim, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &claimUID}}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete the claim %s: %w", s.Claim, err)
	}
	return wait.PollUntilContextCancel(waiting, k.poll(), true, func(ctx context.Context) (bool, error) {
		c, err := claims.Get(ctx, s.Claim, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return err == nil && c.UID != claimUID, err
	})
}

// Name checks a path relative to /legion, as volumetar.Name does.
func Name(p string) (string, error) {
	if p == "" || strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), "..") || strings.HasPrefix(p, "-") {
		return "", fmt.Errorf("the copy path %q is no relative path under /legion", p)
	}
	return p, nil
}
