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

// The directory swap models an overlay's retained upper: neither its edits nor its .jj
// can be inspected until the sidecar mounts it again.
type retainedTaskMount struct {
	mu             sync.Mutex
	t              *testing.T
	issue          Workspace
	base           []byte
	kept           string
	mounted        bool
	loseMountReply bool
}

func (m *retainedTaskMount) answer(request *vwsv1.Request) *vwsv1.Envelope {
	m.mu.Lock()
	defer m.mu.Unlock()
	path := m.issue.Dir + ".plan-1"
	if mount := request.GetMountTaskCopy(); mount != nil {
		if mount.Part != "plan-1" || !bytes.Equal(mount.CommitId, m.base) {
			return vwstest.Failure(vwsv1.Error_INVALID, "task mount does not name its Git fork")
		}
		result := vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_MountTaskCopy{MountTaskCopy: &vwsv1.MountTaskCopyResult{WorkspacePath: path, MountId: []byte("task")}}})
		if m.mounted {
			return result
		}
		if _, err := os.Stat(m.kept); err == nil {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				m.t.Error(err)
			}
			if err := os.Rename(m.kept, path); err != nil {
				m.t.Error(err)
			}
		} else if err := os.MkdirAll(path, 0o755); err != nil {
			m.t.Error(err)
		}
		m.mounted = true
		if m.loseMountReply {
			m.loseMountReply = false
			return nil
		}
		return result
	}
	if request.GetUnmountTaskCopy() != nil {
		if m.mounted {
			if err := os.Rename(path, m.kept); err != nil {
				m.t.Error(err)
			}
			if err := os.Mkdir(path, 0o755); err != nil {
				m.t.Error(err)
			}
			m.mounted = false
		}
		return vwstest.Response(&vwsv1.Response{Member: &vwsv1.Response_UnmountTaskCopy{UnmountTaskCopy: &vwsv1.UnmountTaskCopyResult{}}})
	}
	return vwstest.Failure(vwsv1.Error_PERMISSION, "only task operations are served")
}

func taskMountFixture(t *testing.T, issue Workspace, fork string) (*retainedTaskMount, *vwsclient.Client) {
	t.Helper()
	base, err := hex.DecodeString(fork)
	if err != nil {
		t.Fatal(err)
	}
	m := &retainedTaskMount{t: t, issue: issue, base: base, kept: filepath.Join(t.TempDir(), "upper")}
	server := vwstest.ServeRecord(t, m.answer)
	oldRun := taskVWSRunDir
	taskVWSRunDir = server.Run
	t.Cleanup(func() { taskVWSRunDir = oldRun })
	return m, vwsclient.New(server.Run)
}

func taskVirtualLayout(t *testing.T, root, state string) {
	t.Helper()
	oldRoot, oldState := virtualWorkspaceRoot, virtualWorkspaceStateDir
	virtualWorkspaceRoot, virtualWorkspaceStateDir = root, state
	t.Cleanup(func() { virtualWorkspaceRoot, virtualWorkspaceStateDir = oldRoot, oldState })
}

func TestVirtualTaskUsesCompleteGitAncestry(t *testing.T) {
	// Not parallel: redirects the pod layout and the role-visible socket.
	r := newVirtualRig(t)
	branch := claim.TaskBranch("WIDGETS-42", "plan-1")
	r.history.on("main", "HEAD")
	fork := r.history.write(map[string]*string{"base": new("fork\n")}, "fork")
	r.history.on(Bookmark("WIDGETS-42"), fork)
	r.history.write(map[string]*string{"issue": new("issue\n")}, "issue")
	r.history.on(branch, "HEAD")
	head := r.history.write(map[string]*string{"task": new("task\n")}, "task")
	r.history.on("main", fork)
	r.history.write(map[string]*string{"new-main": new("newer\n")}, "new main")
	r.history.write(nil, "newest main")
	r.history.push("main", Bookmark("WIDGETS-42"), branch)
	issue := r.provision()
	taskVirtualLayout(t, r.request.WorkspaceRoot, r.request.StateDir)
	// The task's fetch uses the fixture's local origin, never external credentials.
	runSetup(t, issue.Clone, "git", "remote", "set-url", "origin", r.run.remote)
	gitFork := runSetup(t, issue.Clone, "git", "merge-base", "origin/main", "refs/remotes/origin/"+branch)
	if nonEmptyLines(gitFork)[0] != fork || commitOf(t, issue.Clone, "main@origin") == fork {
		t.Fatal("fixture does not have an older Git fork")
	}
	taskMountFixture(t, issue, fork)
	task, err := ProvisionTask(testwait.Context(t), testwait.Context(t), r.run, issue.Dir, branch, r.log)
	if err != nil {
		t.Fatal(err)
	}
	if got := commitOf(t, task.Dir, "@-"); got != head {
		t.Fatalf("task parent = %s, want %s", got, head)
	}
	if got, err := os.ReadFile(filepath.Join(task.Dir, "task")); err != nil || string(got) != "task\n" {
		t.Fatalf("task bytes = %q, %v", got, err)
	}
}

type failAfterVirtualAdd struct {
	Runner
	failed bool
}

func (r *failAfterVirtualAdd) Run(ctx context.Context, command Command) (Result, error) {
	result, err := r.Runner.Run(ctx, command)
	if _, ok := parseVwsAdd(command.Argv); ok && !r.failed && err == nil && result.ExitCode == 0 {
		r.failed = true
		return Result{ExitCode: 1, Stderr: "interrupted after jj created the workspace"}, nil
	}
	return result, err
}

func TestVirtualTaskReadoptsRetainedRegistration(t *testing.T) {
	// Not parallel: redirects the pod layout and the role-visible socket.
	for _, afterAdd := range []bool{false, true} {
		t.Run(map[bool]string{false: "sidecar restart", true: "error after registration"}[afterAdd], func(t *testing.T) {
			run := newLocalRunner(t)
			req := provisionRequest(t)
			issue, err := Provision(testwait.Context(t), run, req)
			if err != nil {
				t.Fatal(err)
			}
			taskVirtualLayout(t, WorkspaceRoot(req.StateDir), req.StateDir)
			branch := claim.TaskBranch("WIDGETS-42", "plan-1")
			pushRemoteBranch(t, run.remote, branch, "task.txt")
			_, client := taskMountFixture(t, issue, commitOf(t, issue.Clone, "main@origin"))
			vrun := &k6Runner{recordingRunner: run}
			var first Runner = vrun
			fault := &failAfterVirtualAdd{Runner: vrun}
			if afterAdd {
				first = fault
			}
			_, err = ProvisionTask(testwait.Context(t), testwait.Context(t), first, issue.Dir, branch, req.Log)
			if afterAdd {
				if err == nil || !fault.failed {
					t.Fatalf("post-registration fault = %v, fired=%v", err, fault.failed)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			path := issue.Dir + ".plan-1"
			if !afterAdd {
				if err := os.WriteFile(filepath.Join(path, "kept"), []byte("unsnapshotted edit"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := client.UnmountTaskCopy(testwait.Context(t), &vwsv1.UnmountTaskCopyRequest{Part: "plan-1"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Stat(filepath.Join(path, ".jj")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unmounted registration is still visible: %v", err)
			}
			for retry := range 2 {
				if _, err := ProvisionTask(testwait.Context(t), testwait.Context(t), vrun, issue.Dir, branch, req.Log); err != nil {
					t.Fatalf("adoption %d: %v", retry+1, err)
				}
				if !afterAdd {
					if body, err := os.ReadFile(filepath.Join(path, "kept")); err != nil || string(body) != "unsnapshotted edit" {
						t.Fatalf("retained edit = %q, %v", body, err)
					}
				}
			}
		})
	}
}

func TestVirtualTaskRetriesCommittedMount(t *testing.T) {
	// Redirects the pod layout and its role-visible socket.
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "interrupted before registration", true: "missing mount reply"}[lost], func(t *testing.T) {
			run := newLocalRunner(t)
			req := provisionRequest(t)
			ctx := testwait.Context(t)
			issue, err := Provision(ctx, run, req)
			if err != nil {
				t.Fatal(err)
			}
			taskVirtualLayout(t, WorkspaceRoot(req.StateDir), req.StateDir)
			branch := claim.TaskBranch("WIDGETS-42", "plan-1")
			pushRemoteBranch(t, run.remote, branch, "task.txt")
			m, client := taskMountFixture(t, issue, commitOf(t, issue.Clone, "main@origin"))
			m.mu.Lock()
			m.loseMountReply = lost
			m.mu.Unlock()
			path := issue.Dir + ".plan-1"
			vrun := &k6Runner{recordingRunner: run}
			if lost {
				if _, err := ProvisionTask(ctx, testwait.Context(t), vrun, issue.Dir, branch, req.Log); err == nil {
					t.Fatal("provision succeeded without a mount reply")
				}
			} else if _, err := client.MountTaskCopy(ctx, &vwsv1.MountTaskCopyRequest{Part: "plan-1", CommitId: m.base}); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			mounted := m.mounted
			m.mu.Unlock()
			if !mounted {
				t.Fatal("first request did not commit the mount")
			}
			if _, err := os.Stat(filepath.Join(path, ".jj")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("task registered before retry: %v", err)
			}
			task, err := ProvisionTask(ctx, testwait.Context(t), vrun, issue.Dir, branch, req.Log)
			if err != nil {
				t.Fatalf("retry after committed mount: %v", err)
			}
			if task.Dir != path {
				t.Fatalf("registered %s, want %s", task.Dir, path)
			}
			if _, err := os.Stat(filepath.Join(path, "task.txt")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
