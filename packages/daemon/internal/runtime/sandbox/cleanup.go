package sandbox

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

func (r *Runtime) CleanupTree(ctx context.Context, tree string) error {
	for {
		sandboxes, err := r.treeSandboxes(ctx, tree)
		if err != nil {
			return err
		}
		if len(sandboxes) == 0 {
			return nil
		}
		for _, object := range sandboxes {
			err := r.deleteSandbox(ctx, object)
			if fault.Kubernetes(fault.KubeSandboxDelete, err).RecognizedTransient() {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(recheckInterval):
				}
				break
			}
			if err != nil {
				return err
			}
		}
	}
}

func (r *Runtime) treeSandboxes(ctx context.Context, tree string) ([]*unstructured.Unstructured, error) {
	list, err := r.sandboxClient().List(ctx, metav1.ListOptions{
		LabelSelector: labelProject + "=" + r.project + "," + labelTree + "=" + labelValue(tree),
	})
	if err != nil {
		return nil, fmt.Errorf("cleanup tree %s: list its Sandboxes: %w", tree, err)
	}
	var sandboxes []*unstructured.Unstructured
	for i := range list.Items {
		if object := &list.Items[i]; object.GetLabels()[labelProbe] == "" {
			sandboxes = append(sandboxes, object)
		}
	}
	return sandboxes, nil
}

func (r *Runtime) deleteSandbox(ctx context.Context, object *unstructured.Unstructured) error {
	s, err := decodeSandbox(object)
	if err != nil {
		return err
	}
	if err := r.guardSessionVolumeReap(ctx, s); err != nil {
		return err
	}
	r.meanToEndPodOf(ctx, s, daemonDeletedAct)
	name, uid, version := object.GetName(), object.GetUID(), object.GetResourceVersion()
	policy := metav1.DeletePropagationForeground
	options := metav1.DeleteOptions{
		PropagationPolicy: &policy,
		Preconditions:     &metav1.Preconditions{UID: &uid, ResourceVersion: &version},
	}
	err = r.sandboxClient().Delete(ctx, name, options)
	failure := fault.Kubernetes(fault.KubeSandboxDelete, err)
	if err != nil && failure.Class != fault.Gone {
		if failure.RecognizedTransient() {
			return err
		}
		return fmt.Errorf("delete Sandbox %s: %w", name, err)
	}
	r.forgetLauncherCredentials(s)
	r.noteTaken(name, sandboxTaken{uid: uid})
	return r.awaitSandboxDeleted(ctx, name)
}

type sandboxTaken struct {
	uid types.UID
}

func (r *Runtime) noteTaken(name string, took sandboxTaken) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.caughtUp(name, took) {
		r.taken[name] = took
	}
}

func (r *Runtime) storedTaken(name string) (*unstructured.Unstructured, sandboxTaken, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, err := r.storedObject(name)
	took, held := r.taken[name]
	return u, took, held, err
}

func (r *Runtime) dropCaughtUp(name string) {
	if took, held := r.taken[name]; held && r.caughtUp(name, took) {
		delete(r.taken, name)
	}
}

func (r *Runtime) forgetTaken(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.taken, name)
}

func (r *Runtime) caughtUp(name string, took sandboxTaken) bool {
	u, err := r.storedObject(name)
	return err == nil && (u == nil || u.GetUID() != took.uid)
}

func recordsRelease(u *unstructured.Unstructured, uid types.UID) bool {
	if u == nil || u.GetUID() != uid {
		return false
	}
	record, _, _ := unstructured.NestedString(u.Object, "metadata", "annotations", secretsReleasedAnnotation)
	return record != "" && record == string(uid)
}

func (r *Runtime) deleteStoredSandbox(ctx context.Context, name string, decided types.UID, whileSuspended bool) error {
	for {
		object, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read sandbox %s: %w", name, err)
		}
		if decided != "" && object.GetUID() != decided {
			return fmt.Errorf("delete sandbox %s: it is now %s, not %s, the one decided on, so nothing was written; the Sandbox in its place is kept", name, object.GetUID(), decided)
		}
		if mode, _, _ := unstructured.NestedString(object.Object, "spec", "operatingMode"); whileSuspended && mode != modeSuspended {
			return fmt.Errorf("sandbox %s is in mode %q where this launch read it Suspended over no pod, so it is not deleted: its delete would end the pod its controller makes; the next try judges the pod that stands",
				name, mode)
		}
		if err := r.deleteSandbox(ctx, object); !fault.Kubernetes(fault.KubeSandboxDelete, err).RecognizedTransient() {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(recheckInterval):
		}
	}
}

func (r *Runtime) awaitSandboxDeleted(ctx context.Context, name string) error {
	deadline := time.NewTimer(r.bootTimeout)
	defer deadline.Stop()
	for {
		_, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			return nil
		}
		if err != nil {
			return fmt.Errorf("confirm Sandbox %s deletion: %w", name, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("confirm Sandbox %s deletion: timed out after %s", name, r.bootTimeout)
		case <-time.After(recheckInterval):
		}
	}
}
