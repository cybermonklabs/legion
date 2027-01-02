package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestExploreWorkspaceGitRun(t *testing.T)   { checkExploreWorkspace(t, together, "git") }
func TestExploreWorkspaceGitSplit(t *testing.T) { checkExploreWorkspace(t, apart, "git") }
func TestExploreWorkspaceJJRun(t *testing.T)    { checkExploreWorkspace(t, together, "jj") }
func TestExploreWorkspaceJJSplit(t *testing.T)  { checkExploreWorkspace(t, apart, "jj") }

func newExploreWorkspaceRig(t *testing.T, m mode) *rig {
	t.Helper()
	t.Setenv("TMPDIR", "/dev/shm")
	t.Setenv("GOTMPDIR", "/dev/shm")
	return newForkRig(t, m)
}

func checkExploreWorkspace(t *testing.T, m mode, vcs string) {
	t.Helper()
	r := newExploreWorkspaceRig(t, m)
	initExploreRepo(t, r, vcs)
	r.startAll()
	c := r.dial()
	parent := r.session(c)
	promptDone(t, c, parent, "g10-first", "prime-source")
	req := defaultWorkspaceFork(t, r, parent)
	peer := r.dialAs("peer")
	_, denied := peer.conn.UnstableForkSession(peer.ctx, req)
	assertForbidden(t, parent.String(), "unrelated actor cannot provision the source workspace", "session/fork", denied)
	if _, err := os.Stat(r.workDir + ".forks"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused caller created a directory on the source executor: %v", err)
	}
	resp, err := c.conn.UnstableForkSession(c.ctx, req)
	if err != nil {
		t.Fatalf("default explore fork did not provision its own workspace: %v", err)
	}
	fork := observeExploreWorkspace(t, r, parent, resp)
	dir := filepath.Join(r.workDir+".forks", fork.String())
	if body, err := os.ReadFile(filepath.Join(dir, "tracked")); err != nil || string(body) != "source revision\n" {
		t.Fatalf("fork did not start at the requested source revision: %q, %v", body, err)
	}
	if vcs == "git" {
		if ref := exploreVCS(t, r, dir, "git", "rev-parse", "--abbrev-ref", "HEAD"); ref != "HEAD" {
			t.Fatalf("Git fork is on branch %q, want detached HEAD", ref)
		}
		if got, want := exploreVCS(t, r, dir, "git", "rev-parse", "HEAD"), exploreVCS(t, r, r.workDir, "git", "rev-parse", "HEAD"); got != want {
			t.Fatalf("fork commit %q differs from source HEAD %q", got, want)
		}
		if _, err := os.Stat(filepath.Join(dir, "uncommitted")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Git fork copied an uncommitted source path: %v", err)
		}
	} else if body, err := os.ReadFile(filepath.Join(dir, "uncommitted")); err != nil || string(body) != "jj working copy\n" {
		t.Fatalf("jj fork did not use the source's working-copy commit: %q, %v", body, err)
	}
	promptDone(t, c, fork, "g12-worktree-write", "fork-writes")
	if body, err := os.ReadFile(filepath.Join(dir, "fork-only.txt")); err != nil || string(body) != "isolated\n" {
		t.Fatalf("fork tool did not write in its own workspace: %q, %v", body, err)
	}
	if body, err := os.ReadFile(filepath.Join(dir, "tracked")); err != nil || string(body) != "fork revision\n" {
		t.Fatalf("fork did not overwrite its own tracked file: %q, %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(r.workDir, "fork-only.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fork wrote into the source workspace: %v", err)
	}
	if body, err := os.ReadFile(filepath.Join(r.workDir, "tracked")); err != nil || string(body) != "source revision\n" {
		t.Fatalf("fork changed the source's tracked file: %q, %v", body, err)
	}
	promptDone(t, c, parent, "g10-parent-next", "source-continues")
	forkExtension[legionacp.Committed](r, c, legionacp.MethodClose, legionacp.CloseParams{SessionID: fork.String(), Reason: "verify fork worktree survives close"})
	r.waitForkEvent(fork, event.KindSessionEnded, nil)
	if body, err := os.ReadFile(filepath.Join(dir, "fork-only.txt")); err != nil || string(body) != "isolated\n" {
		t.Fatalf("closing the fork removed its worktree: %q, %v", body, err)
	}
}

func observeExploreWorkspace(t *testing.T, r *rig, parent uuid.UUID, resp acp.UnstableForkSessionResponse) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(string(resp.SessionId))
	if err != nil || id == uuid.Nil || id == parent {
		t.Fatalf("default explore fork returned invalid id %q: %v", resp.SessionId, err)
	}
	r.trackSession(id)
	head := r.auditHead(id)
	want := filepath.Join(r.workDir+".forks", id.String())
	if head.WorktreePending || head.Spec.Workspace == nil || head.Spec.Workspace.Dir != want || head.Spec.Workspace.ExecutorID != r.auditHead(parent).Spec.Workspace.ExecutorID {
		t.Fatalf("default explore fork did not get its own workspace: got %+v pending %t, want %s on the source executor", head.Spec.Workspace, head.WorktreePending, want)
	}
	results := ofKind(r.events(id), event.KindWorkspaceSet)
	if len(results) != 1 || decode[event.WorkspaceSet](t, results[0]).Reason != event.WorkspaceForkWorktree || results[0].Epoch <= 0 {
		t.Fatalf("fork did not commit exactly one fenced workspace result: %+v", results)
	}
	return id
}

func defaultWorkspaceFork(t *testing.T, r *rig, parent uuid.UUID) acp.UnstableForkSessionRequest {
	t.Helper()
	// Cwd is a client hint, not authority to point the source executor at a different directory.
	req := acp.UnstableForkSessionRequest{SessionId: acp.SessionId(parent.String()), Cwd: r.mkdir("unrelated-client-directory")}
	if err := req.Meta.Set(legionacp.KeyDeliveryID, "explore-workspace"); err != nil {
		t.Fatal(err)
	}
	return req
}

func initExploreRepo(t *testing.T, r *rig, vcs string) {
	t.Helper()
	r.file("work/tracked", "source revision\n")
	run := func(program string, args ...string) {
		t.Helper()
		exploreVCS(t, r, r.workDir, program, args...)
	}
	if vcs == "git" {
		run("git", "init", "-q")
		run("git", "add", "tracked")
		run("git", "-c", "user.name=Workspace Fixture", "-c", "user.email=workspace@fixture.invalid", "commit", "-qm", "source")
		r.file("work/uncommitted", "git working copy\n")
		return
	}
	run("jj", "git", "init", "--colocate")
	run("jj", "config", "set", "--repo", "user.name", "Workspace Fixture")
	run("jj", "config", "set", "--repo", "user.email", "workspace@fixture.invalid")
	r.file("work/uncommitted", "jj working copy\n")
	run("jj", "describe", "-m", "source working copy")
}

func exploreVCS(t *testing.T, r *rig, dir, program string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(r.ctx, program, args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "JJ_CONFIG=/dev/null"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture %s %v: %v: %s", program, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestExploreWorkspaceNonrepoRun(t *testing.T)   { checkExploreWorkspaceNonrepo(t, together) }
func TestExploreWorkspaceNonrepoSplit(t *testing.T) { checkExploreWorkspaceNonrepo(t, apart) }

func checkExploreWorkspaceNonrepo(t *testing.T, m mode) {
	t.Helper()
	r := newExploreWorkspaceRig(t, m)
	r.startAll()
	c := r.dial()
	parent := r.session(c)
	promptDone(t, c, parent, "g10-first", "prime-source")
	_, err := c.conn.UnstableForkSession(c.ctx, defaultWorkspaceFork(t, r, parent))
	requireFailedExploreWorkspace(t, r, parent, err, "the source's workspace "+r.workDir+" is in no git or jj repository")
}

func TestExploreWorkspaceDetachedSource(t *testing.T) {
	r := newExploreWorkspaceRig(t, together)
	r.startAll()
	c := r.dial()
	parent := r.session(c)
	promptDone(t, c, parent, "g10-first", "prime-source")
	forkExtension[legionacp.Committed](r, c, legionacp.MethodWorkspace, legionacp.WorkspaceParams{
		SessionID: parent.String(), Reason: legionacp.WorkspaceRelease,
	})
	if src := r.auditHead(parent); src.Spec.Workspace != nil {
		t.Fatal("fixture did not detach the source's workspace")
	}
	resp, err := c.conn.UnstableForkSession(c.ctx, defaultWorkspaceFork(t, r, parent))
	if err != nil {
		t.Fatalf("source without a workspace could not be forked: %v", err)
	}
	id, err := uuid.Parse(string(resp.SessionId))
	if err != nil || id == parent {
		t.Fatalf("invalid detached fork id %q: %v", resp.SessionId, err)
	}
	r.trackSession(id)
	if fork := r.auditHead(id); fork.Spec.Workspace != nil || fork.WorktreePending {
		t.Fatalf("source without a workspace created workspace work: %+v", fork)
	}
	promptDone(t, c, id, "g10-fork-reply", "detached-fork")
}

func TestExploreWorkspaceWithoutDriver(t *testing.T) {
	r := newExploreWorkspaceRig(t, apart)
	initExploreRepo(t, r, "git")
	r.startAll()
	c := r.dial()
	parent := r.session(c)
	promptDone(t, c, parent, "g10-first", "prime-source")
	r.killForkProcess("driver")
	ctx, cancel := context.WithTimeout(c.ctx, 80*time.Second)
	defer cancel()
	started := time.Now()
	req := defaultWorkspaceFork(t, r, parent)
	_, err := c.conn.UnstableForkSession(ctx, req)
	if elapsed := time.Since(started); elapsed < 60*time.Second || elapsed >= 80*time.Second {
		t.Fatalf("missing driver was answered after %v, want the server's 60-second deadline: %v", elapsed, err)
	}
	id := failedExploreWorkspaceID(t, parent, err, "no driver made the fork's worktree within 60 s")
	r.trackSession(id)
	if head := r.auditHead(id); !head.ClosePending {
		t.Fatalf("no-driver worktree timeout did not commit a close request: %+v", head)
	}
	r.start("driver")
	end := r.waitForkEvent(id, event.KindSessionEnded, nil)
	rows := r.events(id)
	closes := ofKind(rows, event.KindCloseRequested)
	if decode[event.SessionEnded](t, end).Code != event.CodeClosed || len(closes) != 1 ||
		decode[event.CloseRequested](t, closes[0]).Reason != "fork_worktree_timeout" || len(ofKind(rows, event.KindWorkspaceSet)) != 0 {
		t.Fatalf("timeout did not leave one durable timeout close and no workspace decision: %+v", rows)
	}
	_, err = c.conn.UnstableForkSession(c.ctx, req)
	if retry := failedExploreWorkspaceID(t, parent, err, "no driver made the fork's worktree within 60 s"); retry != id {
		t.Fatalf("timeout replay named %s, want original fork %s", retry, id)
	}
	if _, err := os.Stat(r.workDir + ".forks"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a driver created a worktree after its fork timed out: %v", err)
	}
}

func requireFailedExploreWorkspace(t *testing.T, r *rig, parent uuid.UUID, err error, detail string) {
	t.Helper()
	id := failedExploreWorkspaceID(t, parent, err, detail)
	r.trackSession(id)
	r.waitForkEvent(id, event.KindSessionEnded, nil)
	rows := ofKind(r.events(id), event.KindWorkspaceSet)
	if len(rows) != 1 || decode[event.WorkspaceSet](t, rows[0]).Reason != event.WorkspaceForkWorktreeFailed {
		t.Fatalf("failed worktree did not commit one failure before ending: %+v", rows)
	}
}

func failedExploreWorkspaceID(t *testing.T, parent uuid.UUID, err error, detail string) uuid.UUID {
	t.Helper()
	var rpc *acp.RequestError
	var data legionacp.ErrorData
	if !errors.As(err, &rpc) || rpc.Code != -32602 || json.Unmarshal(rpc.Data, &data) != nil || data.Code != "worktree_failed" || !strings.Contains(string(rpc.Data)+" "+rpc.Message, detail) {
		t.Fatalf("workspace failure = %v, want worktree_failed containing %q", err, detail)
	}
	id, parse := uuid.Parse(data.SessionID)
	if parse != nil || id == uuid.Nil || id == parent {
		t.Fatalf("workspace failure did not name the failed fork: %+v, %v", data, parse)
	}
	return id
}
