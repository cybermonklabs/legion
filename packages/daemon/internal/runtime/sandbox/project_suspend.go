package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const suspendedByPauseAnnotation = "legion.dev/suspended-by-pause"

const pauseSuspendedAct = "a pause of the project suspended the pod's sandbox"

// SuspendProject sets Suspended each Sandbox of the runtime's project that is not Suspended, one
// whose pod runs a turn included, and names pause on it in the same write, so that RestoreProject
// brings back exactly those. It answers the names of the Sandboxes it suspended, and an error that
// names each Sandbox it could not read or write, or the failed list. The caller sets the pause's
// hold first: the list waits for each write under way that starts a pod (startPod), so it sees
// that write's Sandbox Running, and each later such write reads the hold and is refused.
func (r *Runtime) SuspendProject(ctx context.Context, pause int64) ([]string, error) {
	r.podStarts.Lock()
	list, err := r.listProjectSandboxes(ctx)
	r.podStarts.Unlock()
	if err != nil {
		return nil, err
	}
	mark := strconv.FormatInt(pause, 10)
	var suspended []string
	var failed []error
	for i := range list.Items {
		s, err := decodeSandbox(&list.Items[i])
		if err != nil {
			failed = append(failed, fmt.Errorf("read Sandbox %s: %w", list.Items[i].GetName(), err))
			continue
		}
		if s.mode() == modeSuspended || s.DeletionTimestamp != nil {
			continue
		}
		r.meanToEndPodOf(ctx, s, pauseSuspendedAct)
		writing, cancel := call(ctx)
		_, err = r.suspendAnnotating(writing, s, map[string]*string{suspendedByPauseAnnotation: &mark})
		cancel()
		if err != nil {
			failed = append(failed, fmt.Errorf("suspend Sandbox %s: %w", s.Name, err))
			continue
		}
		suspended = append(suspended, s.Name)
	}
	return suspended, errors.Join(failed...)
}

// RestoreProject sets Running each Sandbox of the runtime's project that SuspendProject suspended
// for pause and that is still Suspended, and takes the name of pause off it in the same write. It
// leaves every other Sandbox as it is. It restores all of them or none: at the first Sandbox it
// cannot read or write it stops, suspends again each it set Running, with the name of pause on it,
// and answers an error that names that Sandbox and each it could not suspend again. It answers the
// names of the Sandboxes it set Running.
func (r *Runtime) RestoreProject(ctx context.Context, pause int64) ([]string, error) {
	list, err := r.listProjectSandboxes(ctx)
	if err != nil {
		return nil, err
	}
	mark := strconv.FormatInt(pause, 10)
	var restored []*sandbox
	for i := range list.Items {
		if list.Items[i].GetAnnotations()[suspendedByPauseAnnotation] != mark {
			continue
		}
		s, err := decodeSandbox(&list.Items[i])
		if err != nil {
			return nil, errors.Join(fmt.Errorf("read Sandbox %s: %w", list.Items[i].GetName(), err), r.suspendAgain(ctx, restored, mark))
		}
		if s.mode() != modeSuspended || s.DeletionTimestamp != nil {
			continue
		}
		writing, cancel := call(ctx)
		running, err := r.mergePatch(writing, s, modeRunning, map[string]*string{suspendedByPauseAnnotation: nil})
		cancel()
		if err != nil {
			return nil, errors.Join(fmt.Errorf("set Sandbox %s running: %w", s.Name, err), r.suspendAgain(ctx, restored, mark))
		}
		restored = append(restored, running)
	}
	names := make([]string, len(restored))
	for i, s := range restored {
		names[i] = s.Name
	}
	return names, nil
}

// suspendAgain sets Suspended again, with the name of pause on it, each Sandbox a restore that
// failed had set Running, and answers an error that names each it could not.
func (r *Runtime) suspendAgain(ctx context.Context, restored []*sandbox, mark string) error {
	var failed []error
	for _, s := range restored {
		r.meanToEndPodOf(ctx, s, pauseSuspendedAct)
		writing, cancel := call(ctx)
		_, err := r.suspendAnnotating(writing, s, map[string]*string{suspendedByPauseAnnotation: &mark})
		cancel()
		if err != nil {
			failed = append(failed, fmt.Errorf("suspend Sandbox %s again: %w", s.Name, err))
		}
	}
	return errors.Join(failed...)
}

func (r *Runtime) listProjectSandboxes(ctx context.Context) (*unstructured.UnstructuredList, error) {
	listing, cancel := call(ctx)
	defer cancel()
	list, err := r.sandboxClient().List(listing, metav1.ListOptions{LabelSelector: labelProject + "=" + r.project})
	if err != nil {
		return nil, fmt.Errorf("list the Sandboxes of project %s: %w", r.project, err)
	}
	return list, nil
}
