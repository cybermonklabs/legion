package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

var _ runtime.CallerSource = (*Runtime)(nil)

type callerWake struct{ wake func() }

// WatchCallers makes the runtime call wake on each pod or Sandbox change that can start, replace or
// end a caller: a pod added, gone, finished or replaced by a pod of another UID, or whose
// controller or issue label changed; a Sandbox added, gone, replaced, or given another issue label.
// A status change of a running pod wakes nothing.
func (r *Runtime) WatchCallers(wake func()) {
	if wake == nil {
		r.callerWake.Store(nil)
		return
	}
	r.callerWake.Store(&callerWake{wake: wake})
}

func (r *Runtime) wakeCallers() {
	if w := r.callerWake.Load(); w != nil {
		w.wake()
	}
}

func (r *Runtime) callersInStep() error {
	if r.sandboxes == nil || r.pods == nil || !r.sandboxes.HasSynced() || !r.pods.HasSynced() {
		return errors.New("sandbox runtime: the Sandbox and pod stores have not synced, so the running callers are unknown")
	}
	return errors.Join(r.sandboxFeed.check(), r.podFeed.check())
}

const undecodedShown = 3

// Callers lists the caller of each Sandbox of the store, by UID. A caller is the current pod of one
// of the project's Sandboxes: the pod of the Sandbox's name that the Sandbox of the stored UID
// controls, and that has not finished. A pod of an older Sandbox of the same name, or one that no
// Sandbox controls, is no caller. A pod being deleted stays a caller until it is gone or finished,
// since its processes can call the gateway until they are killed. The controller's pod is the
// project's controller. An issue pod is a caller of the issue its workspace-init provisions, never
// of the Sandbox's issue label, which a later write can change while the pod runs. A warm pod is a
// caller only after an issue adopted it: of the issue that its own pod's label names, while the
// adoption binds that issue to its Sandbox. A probe, a repository cache and a warm pod that no
// issue adopted are no callers. A Sandbox that does not decode is skipped and reported: the callers
// of the others are returned with an error that wraps runtime.ErrCallersIncomplete.
//
// The caller record's pass reads the callers from the runtime's watch cache. After a watch breaks,
// the cache keeps its last state until the watch resumes from the last resource version it saw, or
// else until a new list returns. Until then, a pass writes that state: a caller that ended stays in
// the record, and a new caller has no entry. If the list or the watch call fails, the pass fails
// and writes nothing. A pass writes `high` for the controller, with no read of the store, and for
// each other caller the class that the pass read from the store. The UID of a pod that ended is
// not used again. When the class of an issue drops, for example when the issue is no longer P0, a
// write based on a read after the drop replaces the previous class. A pass that read the classes
// before the drop can still write the previous class again. A failed pass can leave the previous
// class in the record, and it can also have changed the record: an update whose answer was lost
// can have reached the API server.
func (r *Runtime) Callers(_ context.Context) ([]runtime.Caller, error) {
	if err := r.callersInStep(); err != nil {
		return nil, err
	}
	var callers []runtime.Caller
	var undecoded []error
	skipped := 0
	for _, obj := range r.sandboxes.GetStore().List() {
		u, ok := obj.(*unstructured.Unstructured)
		if !ok {
			continue
		}
		s, err := decodeSandbox(u)
		if err != nil {
			skipped++
			if len(undecoded) < undecodedShown {
				undecoded = append(undecoded, err)
			}
			continue
		}
		if c, running := r.callerOf(s); running {
			callers = append(callers, c)
		}
	}
	slices.SortFunc(callers, func(a, b runtime.Caller) int { return cmp.Compare(a.UID, b.UID) })
	if skipped > 0 {
		return callers, fmt.Errorf("sandbox runtime: %w: %d Sandbox(es) did not decode, so their callers are unknown; the first %d: %w",
			runtime.ErrCallersIncomplete, skipped, len(undecoded), errors.Join(undecoded...))
	}
	return callers, nil
}

func (r *Runtime) callerOf(s *sandbox) (runtime.Caller, bool) {
	if s == nil || s.Labels[labelProject] != r.project {
		return runtime.Caller{}, false
	}
	pod := r.storedPod(s.Name)
	if !ownedBy(pod, s.UID) || pod.UID == "" || terminal(pod) {
		return runtime.Caller{}, false
	}
	c := runtime.Caller{UID: string(pod.UID)}
	switch {
	case s.Name == r.controllerSandboxName():
		c.Controller = true
		return c, true
	case s.Labels[labelProbe] != "" || s.Labels[labelCache] != "":
		return runtime.Caller{}, false
	}
	issue, serves := podIssue(pod)
	if !serves {
		return runtime.Caller{}, false
	}
	if _, provisioned := provisionedIssue(pod.Spec); !provisioned {
		if guest, bound := r.adoptedGuest(labelValue(issue)); !bound || guest != s.Name {
			return runtime.Caller{}, false
		}
	}
	c.Issue = issue
	return c, true
}

func (r *Runtime) watchCallerChanges() error {
	if _, err := r.pods.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { r.podCallerChange(nil, obj, false) },
		UpdateFunc: func(old, obj any) { r.podCallerChange(old, obj, false) },
		DeleteFunc: func(obj any) { r.podCallerChange(nil, obj, true) },
	}); err != nil {
		return err
	}
	_, err := r.sandboxes.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { r.sandboxCallerChange(nil, obj) },
		UpdateFunc: func(old, obj any) { r.sandboxCallerChange(old, obj) },
		DeleteFunc: func(obj any) { r.sandboxCallerChange(nil, obj) },
	})
	return err
}

func untombed(obj any) any {
	if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		return tombstone.Obj
	}
	return obj
}

func controllerUID(p *corev1.Pod) types.UID {
	if owner := metav1.GetControllerOf(p); owner != nil {
		return owner.UID
	}
	return ""
}

func (r *Runtime) podCallerChange(oldObj, obj any, gone bool) {
	if r.callerWake.Load() == nil {
		return
	}
	pod, _ := untombed(obj).(*corev1.Pod)
	if pod == nil {
		return
	}
	old, _ := untombed(oldObj).(*corev1.Pod)
	switch {
	case gone, old == nil, old.UID != pod.UID:
	case terminal(pod):
		if terminal(old) {
			return
		}
	case controllerUID(old) == controllerUID(pod) && old.Labels[labelIssue] == pod.Labels[labelIssue]:
		return
	}
	r.wakeCallers()
}

func (r *Runtime) sandboxCallerChange(oldObj, obj any) {
	if r.callerWake.Load() == nil {
		return
	}
	u, _ := untombed(obj).(*unstructured.Unstructured)
	if u == nil {
		return
	}
	if old, _ := untombed(oldObj).(*unstructured.Unstructured); old != nil &&
		old.GetUID() == u.GetUID() && old.GetLabels()[labelIssue] == u.GetLabels()[labelIssue] {
		return
	}
	r.wakeCallers()
}
