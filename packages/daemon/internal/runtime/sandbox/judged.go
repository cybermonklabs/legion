package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) endJudgedPod(ctx context.Context, s *sandbox, judged *corev1.Pod, names suspensionNames) error {
	if !ownedBy(judged, s.UID) {
		if err := r.noPodStands(ctx, s); err != nil {
			return err
		}
		if names != nil {
			names.meanToEnd(ctx, r, s)
		}
		return nil
	}
	if names != nil {
		names.meanToEnd(ctx, r, s)
	}
	outcome, err := r.evictWithin(ctx, s.Name, judged.UID)
	if err != nil {
		return fmt.Errorf("evict the pod it judged, %s: %w; nothing that ends a pod was sent, and the next try judges the pod again", judged.UID, err)
	}
	if outcome != runtime.Evicted {
		return fmt.Errorf("the pod it judged, %s, is %s, so nothing was evicted and nothing that ends a pod was sent; the next try judges the pod in its place",
			judged.UID, outcome)
	}
	r.log.Info("sandbox runtime: the API server evicted the pod the launch judged, by its UID; the Sandbox write that follows ends no other pod with a launch",
		"sandbox", s.Name, "uid", s.UID, "pod", judged.UID)
	return nil
}

func (r *Runtime) noPodStands(ctx context.Context, s *sandbox) error {
	reading, cancel := call(ctx)
	defer cancel()
	pod, err := r.kube.CoreV1().Pods(r.namespace).Get(reading, s.Name, metav1.GetOptions{})
	switch {
	case fault.Kubernetes(fault.KubePodGet, err).Class == fault.Gone:
		return nil
	case err != nil:
		return fmt.Errorf("read the pod of sandbox %s, where the launch observed none of its own: %w; nothing that ends a pod was sent", s.Name, err)
	}
	owner := "no Sandbox"
	if ref := metav1.GetControllerOf(pod); ref != nil {
		owner = "the Sandbox of UID " + string(ref.UID)
	}
	return fmt.Errorf("pod %s, owned by %s, stands in sandbox %s (UID %s), where the launch observed no pod of its own, so nothing that ends a pod was sent; the next try judges the pod that stands",
		pod.UID, owner, s.Name, s.UID)
}

func (r *Runtime) suspendFenced(ctx context.Context, s *sandbox, judged *corev1.Pod, holds func() bool, names suspensionNames) (*sandbox, error) {
	names.meanToEnd(ctx, r, s)
	annotations := suspensionAnnotations(s, judged, names)
	read, err := r.readToSuspend(ctx, s)
	if err != nil {
		return nil, err
	}
	basis := suspensionBasisOf(read)
	for sent := 1; ; sent++ {
		sending, cancel := call(ctx)
		patched, err := r.fencedSuspension(sending, s.Name, s.UID, read.GetResourceVersion(), annotations)
		cancel()
		if err == nil {
			return patched, nil
		}
		lost := answerLost(err)
		if sent > 1 || !lost && !apierrors.IsConflict(err) || ctx.Err() != nil {
			return nil, fmt.Errorf("suspend sandbox %s on resourceVersion %s, read after the launch's own writes: %w", s.Name, read.GetResourceVersion(), err)
		}
		again, rerr := r.readToSuspend(ctx, s)
		if rerr != nil {
			return nil, fmt.Errorf("suspend sandbox %s on resourceVersion %s: %w; nothing more was sent, as %w", s.Name, read.GetResourceVersion(), err, rerr)
		}
		if lost && suspendedWith(again, annotations) {
			r.log.Info("sandbox runtime: the answer to a suspension was lost, and a read shows it landed; it is not sent again",
				"sandbox", s.Name, "uid", s.UID, "resourceVersion", again.GetResourceVersion(), "err", err)
			return decodeSandbox(again)
		}
		changed, rerr := r.rejudged(ctx, s, judged, holds, basis, suspensionBasisOf(again))
		switch {
		case rerr != nil:
			return nil, fmt.Errorf("suspend sandbox %s on resourceVersion %s: %w; nothing more was sent, as its judgment could not be read again: %w", s.Name, read.GetResourceVersion(), err, rerr)
		case changed != "":
			return nil, fmt.Errorf("suspend sandbox %s on resourceVersion %s: %w; since its judgment %s, so the suspension is abandoned and nothing more is written; the next try judges the pod that stands",
				s.Name, read.GetResourceVersion(), err, changed)
		}
		r.log.Info("sandbox runtime: a suspension was refused or its answer lost, and its judgment holds on a read made since; it is sent once more on that read's resourceVersion",
			"sandbox", s.Name, "uid", s.UID, "resourceVersion", again.GetResourceVersion(), "err", err)
		read = again
	}
}

func (r *Runtime) readToSuspend(ctx context.Context, s *sandbox) (*unstructured.Unstructured, error) {
	reading, cancel := call(ctx)
	defer cancel()
	read, err := r.sandboxClient().Get(reading, s.Name, metav1.GetOptions{})
	switch {
	case fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone:
		return nil, fmt.Errorf("sandbox %s is gone before its suspension; nothing was suspended, and the next try judges the sandbox again", s.Name)
	case err != nil:
		return nil, fmt.Errorf("read sandbox %s before its suspension: %w; nothing was suspended", s.Name, err)
	case read.GetUID() != s.UID:
		return nil, fmt.Errorf("sandbox %s is UID %s, not %s, before its suspension; nothing was suspended, and the next try judges the sandbox again",
			s.Name, read.GetUID(), s.UID)
	}
	return read, nil
}

type suspensionBasis struct {
	mode     string
	labels   map[string]string
	template any
	volumes  any
	launches map[string]string
}

func suspensionBasisOf(u *unstructured.Unstructured) suspensionBasis {
	mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode")
	if mode == "" {
		mode = modeRunning
	}
	spec, _ := u.Object["spec"].(map[string]any)
	launches := map[string]string{}
	for key, value := range u.GetAnnotations() {
		if !strings.HasPrefix(key, addressesAnnotation("")) {
			continue
		}
		var record addressRecord
		if json.Unmarshal([]byte(value), &record) != nil {
			launches[key] = value
			continue
		}
		launches[key] = "generation " + strconv.FormatUint(record.Generation, 10)
	}
	return suspensionBasis{mode: mode, labels: u.GetLabels(), template: spec["podTemplate"], volumes: spec["volumeClaimTemplates"], launches: launches}
}

func (was suspensionBasis) changedTo(now suspensionBasis) string {
	switch {
	case now.mode != was.mode:
		return "the Sandbox's mode moved from " + was.mode + " to " + now.mode
	case !maps.Equal(now.labels, was.labels):
		return "the Sandbox's labels changed"
	case !maps.Equal(now.launches, was.launches):
		return fmt.Sprintf("a launch was recorded in it (%v, where the judgment read %v)", now.launches, was.launches)
	case !reflect.DeepEqual(now.template, was.template) || !reflect.DeepEqual(now.volumes, was.volumes):
		return "its pod template or its volume claims were written"
	}
	return ""
}

func (r *Runtime) rejudged(ctx context.Context, s *sandbox, judged *corev1.Pod, holds func() bool, was, now suspensionBasis) (string, error) {
	if holds != nil && !holds() {
		return "this launch no longer holds the pod's launch turn", nil
	}
	if changed := was.changedTo(now); changed != "" {
		return changed, nil
	}
	reading, cancel := call(ctx)
	defer cancel()
	pod, err := r.kube.CoreV1().Pods(r.namespace).Get(reading, s.Name, metav1.GetOptions{})
	var stands, judgedUID types.UID
	switch {
	case fault.Kubernetes(fault.KubePodGet, err).Class == fault.Gone:
	case err != nil:
		return "", fmt.Errorf("read the pod of sandbox %s: %w", s.Name, err)
	default:
		stands = pod.UID
	}
	if judged != nil {
		judgedUID = judged.UID
	}
	if stands != judgedUID {
		return fmt.Sprintf("the pod of its name is %q, where the launch judged %q", stands, judgedUID), nil
	}
	return "", nil
}

func answerLost(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return true
	}
	code := status.Status().Code
	return apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || code == 0 || code == http.StatusRequestTimeout || code >= http.StatusInternalServerError
}

func suspendedWith(u *unstructured.Unstructured, annotations map[string]*string) bool {
	if mode, _, _ := unstructured.NestedString(u.Object, "spec", "operatingMode"); mode != modeSuspended {
		return false
	}
	held := u.GetAnnotations()
	for key, value := range annotations {
		got, carried := held[key]
		if value == nil && carried || value != nil && (!carried || got != *value) {
			return false
		}
	}
	return true
}

func (r *Runtime) holdPod(ctx context.Context, sandbox string) (release func(), holds func() bool, err error) {
	taken, err := r.lockPod(ctx, sandbox)
	if err != nil {
		return nil, nil, err
	}
	var released atomic.Bool
	return func() {
		if released.CompareAndSwap(false, true) {
			taken()
		}
	}, func() bool { return !released.Load() }, nil
}

func (r *Runtime) fencedSuspension(ctx context.Context, name string, uid types.UID, version string, annotations map[string]*string) (*sandbox, error) {
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"uid": string(uid), "resourceVersion": version, "annotations": annotations},
		"spec":     map[string]any{"operatingMode": modeSuspended},
	})
	if err != nil {
		return nil, err
	}
	patched, err := r.sandboxClient().Patch(ctx, name, types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		return nil, err
	}
	return decodeSandbox(patched)
}
