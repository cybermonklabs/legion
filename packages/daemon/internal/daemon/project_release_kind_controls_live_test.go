//go:build e2e

package daemon

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

type releaseReaderCall struct {
	At    time.Time `json:"at"`
	Path  string    `json:"path"`
	Issue string    `json:"issue"`
}

type releaseObservedRuntime struct {
	*sandbox.Runtime
	mu    sync.Mutex
	reads []releaseReaderCall
}

func (r *releaseObservedRuntime) observeRead(path, issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, releaseReaderCall{At: time.Now(), Path: path, Issue: issue})
}

func (r *releaseObservedRuntime) ReadUnpushed(ctx context.Context, read runtime.UnpushedRead, token claim.Token) (runtime.UnpushedWork, error) {
	r.observeRead("direct", read.Issue)
	return r.Runtime.ReadUnpushed(ctx, read, token)
}

func (r *releaseObservedRuntime) PodWorkspaceWork(ctx context.Context, issue string, merged []string) (runtime.WorkspaceWork, error) {
	r.observeRead("launcher", issue)
	return r.Runtime.PodWorkspaceWork(ctx, issue, merged)
}

func (r *releaseObservedRuntime) callsSince(since time.Time) []releaseReaderCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	var calls []releaseReaderCall
	for _, read := range r.reads {
		if !read.At.Before(since) {
			calls = append(calls, read)
		}
	}
	return calls
}

func (w *releaseWorld) armControl() {
	w.t.Helper()
	w.control = os.Getenv("LEGION_E2E_RELEASE_CONTROL")
	switch w.control {
	case "", "old-reads", "direct-reader", "fallback-reader":
	case "drop-waiting-hold":
		w.t.Setenv("LEGION_E2E_RELEASE_FAULT_ISSUE", w.cases["W"].issue)
	case "drop-between-turn-hold":
		w.t.Setenv("LEGION_E2E_RELEASE_FAULT_ISSUE", w.cases["B"].issue)
	case "suppress-deletion":
		w.t.Setenv("LEGION_E2E_RELEASE_FAULT_ISSUE", w.cases["E1"].issue)
	default:
		w.t.Fatalf("unknown installed release control %q", w.control)
	}
}

func (w *releaseWorld) readerControl(calls []releaseReaderCall) {
	w.t.Helper()
	if w.control != "old-reads" && w.control != "direct-reader" && w.control != "fallback-reader" {
		return
	}
	var recorded [2]map[string]int
	recorded[0], recorded[1] = map[string]int{}, map[string]int{}
	for _, call := range calls {
		if call.At.Before(w.releaseStart) {
			recorded[0][call.Path]++
		} else {
			recorded[1][call.Path]++
		}
	}
	wantDirect, wantLauncher := w.control != "fallback-reader", w.control != "direct-reader"
	for _, window := range recorded {
		if (window["direct"] > 0) != wantDirect || (window["launcher"] > 0) != wantLauncher {
			w.t.Fatalf("the restored workspace reader did not reach the intended paths in both operations: dry run %v, release %v", recorded[0], recorded[1])
		}
	}
	w.r.note("RELEASE-CONTROL %s detected workspace calls in dry run and release (dry run %v, release %v)", w.control, recorded[0], recorded[1])
	w.r.fails("restored-workspace-read", "the daemon sent workspace reads through the runtime: dry run %v, release %v", recorded[0], recorded[1])
}

func (w *releaseWorld) checkHeldControl(c *releaseCase) {
	w.t.Helper()
	if !(w.control == "drop-waiting-hold" && c.name == "W" || w.control == "drop-between-turn-hold" && c.name == "B") {
		return
	}
	pod, err := w.podByUID(w.t.Context(), c.before.Pod, c.before.PodUID)
	line, byRelease := w.loggedDeletion(c.before.Sandbox)
	if err != nil || pod != nil || !byRelease || line.at.Before(w.releaseStart) || !c.before.Running || c.before.Binding == "" {
		w.t.Fatalf("case %s: the hold fault did not remove the original in-use pod %s through release: error %v, deleted %t", c.name, c.before.PodUID, err, byRelease)
	}
	w.r.note("RELEASE-CONTROL %s detected original pod %s removed during release", w.control, c.before.PodUID)
	w.r.fails("unfinished-task-pod-removed", "case %s: the original in-use pod did not survive the release bound", c.name)
}

func (w *releaseWorld) checkDeletionControl(c *releaseCase) {
	w.t.Helper()
	if w.control != "suppress-deletion" || c.name != "E1" {
		return
	}
	pod, err := w.podByUID(w.t.Context(), c.before.Pod, c.before.PodUID)
	line, found := outcomeOf(w.releaseNow(), c.issue)
	if err != nil || pod == nil || pod.DeletionTimestamp != nil || !found || line.Name != c.before.Sandbox || line.Outcome != api.ReleaseDeleted {
		w.t.Fatalf("case E1: the deletion fault did not leave the original pod %s with a deleted result: error %v, release %+v", c.before.PodUID, err, line)
	}
	w.r.note("RELEASE-CONTROL suppress-deletion detected original eligible pod %s still present", c.before.PodUID)
	w.r.fails("eligible-pod-survived", "case E1: release reported deletion while the original eligible pod still stands")
}
