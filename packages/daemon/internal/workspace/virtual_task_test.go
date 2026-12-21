package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwstest"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// The lower layer is the task's fork from trunk, not its tip: jj writes just the task's
// differences above it. A busy unmount must keep the registered workspace and its edits.
func TestProvisionTaskVirtual(t *testing.T) {
	// Not parallel: the pod layout and record socket are redirected to the test's own directories.
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(testwait.Context(t), run, req)
	if err != nil {
		t.Fatal(err)
	}
	oldRoot, oldState := virtualWorkspaceRoot, virtualWorkspaceStateDir
	virtualWorkspaceRoot, virtualWorkspaceStateDir = WorkspaceRoot(req.StateDir), req.StateDir
	t.Cleanup(func() { virtualWorkspaceRoot, virtualWorkspaceStateDir = oldRoot, oldState })
	fork := commitOf(t, issue.Clone, "main@origin")
	base, err := hex.DecodeString(fork)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	busy := false
	mounted := map[string]bool{}
	server := vwstest.ServeRecord(t, func(r *vwsv1.Request) *vwsv1.Envelope {
		mu.Lock()
		defer mu.Unlock()
		if m := r.GetMountTaskCopy(); m != nil {
			if mounted[m.Part] {
				return vwstest.Failure(vwsv1.Error_BUSY, "task is mounted already")
			}
			if !bytes.Equal(m.CommitId, base) {
				t.Errorf("mount base = %x, want %s", m.CommitId, fork)
			}
			mounted[m.Part] = true
			if err := os.MkdirAll(issue.Dir+"."+m.Part, 0o755); err != nil {
				t.Error(err)
			}
			return vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_MountTaskCopy{MountTaskCopy: &vwsv1.MountTaskCopyResult{WorkspacePath: issue.Dir + "." + m.Part, MountId: []byte(m.Part)}}})
		}
		if u := r.GetUnmountTaskCopy(); u != nil {
			if busy {
				return vwstest.Failure(vwsv1.Error_BUSY, "task has a live cwd")
			}
			delete(mounted, u.Part)
			return vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_UnmountTaskCopy{UnmountTaskCopy: &vwsv1.UnmountTaskCopyResult{}}})
		}
		return vwstest.Failure(vwsv1.Error_PERMISSION, "admin requests are not served here")
	})
	oldRun := taskVWSRunDir
	taskVWSRunDir = server.Run
	t.Cleanup(func() { taskVWSRunDir = oldRun })
	vrun := &k6Runner{recordingRunner: run}
	for _, part := range []string{"plan-1", "plan-1.2"} {
		branch := claim.TaskBranch("WIDGETS-42", part)
		head := pushRemoteBranch(t, run.remote, branch, part+".txt")
		interrupted := &failVirtualAddOnce{Runner: vrun}
		if _, err := ProvisionTask(testwait.Context(t), testwait.Context(t), interrupted, issue.Dir, branch, req.Log); err == nil {
			t.Fatal("interrupted registration unexpectedly succeeded")
		}
		task, err := ProvisionTask(testwait.Context(t), testwait.Context(t), vrun, issue.Dir, branch, req.Log)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		mountedPart := mounted[part]
		mu.Unlock()
		if task.Dir != issue.Dir+"."+part || !mountedPart {
			t.Fatalf("task = %+v, mounted=%v", task, mountedPart)
		}
		if got := commitOf(t, task.Dir, "@-"); got != head {
			t.Fatalf("task parent = %s, want %s", got, head)
		}
		if body, err := os.ReadFile(filepath.Join(task.Dir, part+".txt")); err != nil || string(body) != "pushed from another clone\n" {
			t.Fatalf("task edit = %q, %v", body, err)
		}
		// A second adoption keeps the task's local edit rather than registering or checking it out again.
		edit := filepath.Join(task.Dir, "kept")
		if err := os.WriteFile(edit, []byte("local edit"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ProvisionTask(testwait.Context(t), testwait.Context(t), vrun, issue.Dir, branch, req.Log); err != nil {
			t.Fatal(err)
		}
		if body, err := os.ReadFile(edit); err != nil || string(body) != "local edit" {
			t.Fatalf("readopted edit = %q, %v", body, err)
		}
		mu.Lock()
		busy = true
		mu.Unlock()
		err = Remove(testwait.Context(t), vrun, task, nil)
		var refusal *vwsclient.Error
		if !errors.As(err, &refusal) || refusal.Code != vwsv1.Error_BUSY {
			t.Fatalf("busy removal = %v", err)
		}
		registered, err := workspaceRegistered(context.Background(), vrun, task.Clone, filepath.Base(task.Dir))
		if err != nil || !registered {
			t.Fatalf("busy removal registration = %v, %v", registered, err)
		}
		mu.Lock()
		busy = false
		mu.Unlock()
		if err := Remove(testwait.Context(t), vrun, task, nil); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		mountedPart = mounted[part]
		mu.Unlock()
		if mountedPart {
			t.Fatalf("task mount %s survived removal", part)
		}
	}
}
