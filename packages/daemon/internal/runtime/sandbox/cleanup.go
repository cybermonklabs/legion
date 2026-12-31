package sandbox

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
		retained := 0
		for _, object := range sandboxes {
			kept, err := r.cleanupTreeSandbox(ctx, tree, object)
			if err == nil {
				if kept {
					retained++
				}
				continue
			}
			if fault.Kubernetes(fault.KubeSandboxDelete, err).RecognizedTransient() {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(recheckInterval):
				}
				break
			}
			return err
		}
		if retained == len(sandboxes) {
			return nil
		}
	}
}

func (r *Runtime) cleanupTreeSandbox(ctx context.Context, tree string, object *unstructured.Unstructured) (bool, error) {
	release, err := r.lockPod(ctx, object.GetName())
	if err != nil {
		return false, err
	}
	defer release()

	s, err := decodeSandbox(object)
	if err != nil {
		return false, err
	}
	issue, provisioned := provisionedIssue(s.Spec.PodTemplate.Spec)
	if !provisioned {
		issue = s.Labels[labelIssue]
	}
	label := s.Labels[labelTree]
	// The act is decided on a read of the issue's home that holds back every move of the issue and every change of
	// its trees until the act is made, so a move that commits after the read cannot meet a delete decided before it.
	// The wait for the deleted Sandbox to go comes after the hold.
	var kept, deleted bool
	err = r.store.ActOnIssueHome(ctx, r.project, issue, tree, func(ctx context.Context, read runtime.IssueHome) error {
		kept, deleted = false, false
		home, held, waits := homeFrom(read, issue, label)
		switch {
		case home == "" || labelValue(home) == label && !waits:
			deleted = true
			return r.requestSandboxDelete(ctx, object)
		case labelValue(home) == label:
			// The tree's root was moved back to todo after its cleanup was reserved: it waits for its slot to open
			// the tree again, and the tree's Sandboxes stay for it, as the orphan sweep keeps them once the cleanup
			// is confirmed.
			r.log.Info("sandbox runtime: kept a sandbox at its tree's cleanup while the tree's root waits for its slot",
				"sandbox", s.Name, "uid", s.UID, "tree", tree)
			kept = true
			return nil
		case held != "":
			r.log.Info("sandbox runtime: kept a sandbox at its tree's cleanup while a role of its issue still runs outside the tree the issue is in",
				"sandbox", s.Name, "uid", s.UID, "tree", tree, "for", home, "running", held)
			kept = true
			return nil
		}
		kept = true
		return r.relabelForHome(ctx, s, home)
	})
	if err != nil || !deleted {
		return kept, err
	}
	return false, r.awaitSandboxDeleted(ctx, object.GetName(), object.GetUID())
}

// sandboxHome reads the tree whose Sandboxes the Sandbox of issue, labelled with tree label, belongs to (home,
// "" for none), a role of the issue that still runs outside that tree (held), and whether that tree's root waits
// for its slot to open the tree again (waits), in one snapshot of the store (ReadIssueHome).
func (r *Runtime) sandboxHome(ctx context.Context, issue, label string) (home, held string, waits bool, err error) {
	read, err := r.store.ReadIssueHome(ctx, r.project, issue)
	if err != nil {
		return "", "", false, err
	}
	home, held, waits = homeFrom(read, issue, label)
	return home, held, waits, nil
}

// homeFrom decides, from read alone, what sandboxHome returns: the tree the Sandbox of issue labelled with tree label
// belongs to (home, "" for none), a role of the issue that still runs outside that tree (held), and whether that
// tree's root waits for its slot (waits).
func homeFrom(read runtime.IssueHome, issue, label string) (home, held string, waits bool) {
	if read.Tree == "" || labelValue(read.Tree) == label {
		return read.Tree, "", read.TreeWaits
	}
	// A root that waits for its slot opens its tree again when it is admitted; until then its tree is not live,
	// and the Sandboxes of its issues stay for it.
	if read.Tree != issue && !read.TreeLive && !read.TreeWaits {
		return "", "", false
	}
	if label == labelValue(issue) && !read.OwnTreeLive {
		return read.Tree, "", read.TreeWaits
	}
	return read.Tree, read.RunsElsewhere, read.TreeWaits
}

func (r *Runtime) relabelForHome(ctx context.Context, s *sandbox, home string) error {
	tree := s.Labels[labelTree]
	_, err := r.patch(ctx, s, jsonPatchOp{Op: "test", Path: labelPatchPath(labelTree), Value: tree},
		jsonPatchOp{Op: "add", Path: labelPatchPath(labelTree), Value: labelValue(home)})
	switch {
	case err == nil:
		r.log.Info("sandbox runtime: relabelled a sandbox for the tree its issue is in, keeping its pod",
			"sandbox", s.Name, "uid", s.UID, "tree", tree, "for", home)
	case fault.Kubernetes(fault.KubeSandboxPatch, err).RecognizedTransient():
		r.log.Info("sandbox runtime: did not relabel a sandbox for the tree its issue is in; the orphan sweep decides it again",
			"sandbox", s.Name, "uid", s.UID, "tree", tree, "for", home, "error", err)
	default:
		return fmt.Errorf("relabel Sandbox %s for tree %s: %w", s.Name, home, err)
	}
	return nil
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
	if err := r.requestSandboxDelete(ctx, object); err != nil {
		return err
	}
	return r.awaitSandboxDeleted(ctx, object.GetName(), object.GetUID())
}

// requestSandboxDelete asks the API server to delete the Sandbox at object's uid and version, and waits for nothing.
func (r *Runtime) requestSandboxDelete(ctx context.Context, object *unstructured.Unstructured) error {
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
	return nil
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

func (r *Runtime) deleteStoredSandbox(ctx context.Context, s *sandbox, authorize func(context.Context) (bool, error)) (bool, error) {
	name := s.Name
	for {
		object, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("read sandbox %s: %w", name, err)
		}
		if object.GetUID() != s.UID || object.GetGeneration() != s.Generation {
			return false, runtime.ErrSandboxChanged
		}
		if authorize != nil {
			act, err := authorize(ctx)
			if err != nil || !act {
				return false, err
			}
		}
		if err := r.deleteSandbox(ctx, object); !fault.Kubernetes(fault.KubeSandboxDelete, err).RecognizedTransient() {
			return err == nil, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(recheckInterval):
		}
	}
}

func (r *Runtime) awaitSandboxDeleted(ctx context.Context, name string, uid types.UID) error {
	deadline := time.NewTimer(r.bootTimeout)
	defer deadline.Stop()
	for {
		object, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
		if fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
			return nil
		}
		if err != nil {
			return fmt.Errorf("confirm Sandbox %s deletion: %w", name, err)
		}
		if object.GetUID() != uid {
			return nil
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
