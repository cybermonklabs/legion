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

// CleanupTree deletes every issue Sandbox of tree, and with each the role Secrets it owns and the
// kept volume it owns where its pod keeps one (deleteSandbox says how its foreground delete takes
// them). It keeps nothing for a child the tree carried into a tree of its own: an issue pod's
// ephemeral disk is the pod's own, which went with that pod, and a kept volume goes with its
// Sandbox here, so there is no disk to hand over and the child's next launch creates a Sandbox of
// its own (ensureSandbox). The tree's cleanup reservation calls it (store.CleanupReservedTree)
// once every stored claim of the tree has retired, or runs nothing and belongs to an issue that
// moved, so no launch creates a Sandbox of the tree meanwhile. The API's own listing by the
// tree's label is the census: each Sandbox it names is deleted, in any order, and awaited, and the
// listing is read again until none is left. Each delete is fenced to the listed object's UID and
// resourceVersion, and one the object changed since — the precondition the API refuses with 409,
// as a controller writing status through a foreground delete does — lists again after a recheck
// interval rather than spinning the census; a Sandbox the new tree's launch relabelled meanwhile
// fails the same fence and the next listing no longer names it, so it is left to that tree. A
// Sandbox already gone is gone, so a retry after a failure finishes the rest.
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
	uid      types.UID
	released bool
}

func (r *Runtime) noteTaken(name string, took sandboxTaken) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.caughtUp(name, took, nil) {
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

func (r *Runtime) dropCaughtUp(name string, event *unstructured.Unstructured) {
	if took, held := r.taken[name]; held && r.caughtUp(name, took, event) {
		delete(r.taken, name)
	}
}

func (r *Runtime) forgetTaken(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.taken, name)
}

func (r *Runtime) caughtUp(name string, took sandboxTaken, event *unstructured.Unstructured) bool {
	u, err := r.storedObject(name)
	switch {
	case err != nil:
		return false
	case u == nil || u.GetUID() != took.uid:
		return true
	}
	return took.released && (recordsRelease(u, took.uid) || recordsRelease(event, took.uid))
}

func recordsRelease(u *unstructured.Unstructured, uid types.UID) bool {
	if u == nil || u.GetUID() != uid {
		return false
	}
	record, _, _ := unstructured.NestedString(u.Object, "metadata", "annotations", secretsReleasedAnnotation)
	return record != "" && record == string(uid)
}

func (r *Runtime) deleteStoredSandbox(ctx context.Context, name string) error {
	for {
		object, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read sandbox %s: %w", name, err)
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
