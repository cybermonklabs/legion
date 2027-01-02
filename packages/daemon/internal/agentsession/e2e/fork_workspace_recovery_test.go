package e2e

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestExploreWorkspaceRecoveryRun(t *testing.T) {
	checkExploreWorkspaceRecovery(t, together, "git", "")
}

func TestExploreWorkspaceRecoverySplit(t *testing.T) {
	checkExploreWorkspaceRecovery(t, apart, "jj", "")
}

func TestExploreWorkspaceRecoveryRefusesMovedSource(t *testing.T) {
	checkExploreWorkspaceRecovery(t, apart, "git", "different")
}

func TestExploreWorkspaceRecoveryRefusesReattachedSource(t *testing.T) {
	checkExploreWorkspaceRecovery(t, apart, "git", "same")
}

func checkExploreWorkspaceRecovery(t *testing.T, m mode, vcs, reattach string) {
	t.Helper()
	r := newExploreWorkspaceRig(t, m)
	initExploreRepo(t, r, vcs)
	r.startAll()
	c := r.dial()
	parent := r.session(c)
	promptDone(t, c, parent, "g10-first", "prime-source")

	// Block only the workspace decision, not lease acquisition or fork creation.
	hold, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Close(context.Background()) })
	if _, err := hold.Exec(r.ctx, `create table explore_workspace_target (source uuid primary key)`); err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(r.ctx, `insert into explore_workspace_target values ($1)`, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(r.ctx, `
		create function explore_workspace_hold() returns trigger language plpgsql as $$
		begin
			if not exists (select 1 from explore_workspace_target where source = old.fork_session) then
				return new;
			end if;
			if not exists (select 1 from events where session_id = old.id and seq = new.head_seq
				and kind = 'workspace_set' and body ->> 'reason' = 'fork_worktree') then
				return new;
			end if;
			if not exists (select 1 from events where session_id = old.id and seq = new.head_seq
				and epoch = old.lease_epoch and kind = 'workspace_set') then
				raise exception 'workspace gate did not see its own fenced workspace_set';
			end if;
			perform pg_advisory_xact_lock(299317001::bigint);
			return new;
		end
		$$;
		create trigger explore_workspace_hold before update of worktree_pending on sessions
		for each row when (old.worktree_pending and not new.worktree_pending)
		execute function explore_workspace_hold();
		select pg_advisory_lock(299317001::bigint)
	`); err != nil {
		t.Fatal(err)
	}
	req := defaultWorkspaceFork(t, r, parent)
	type answer struct {
		response acp.UnstableForkSessionResponse
		err      error
	}
	result := make(chan answer, 1)
	go func() {
		response, err := c.conn.UnstableForkSession(c.ctx, req)
		result <- answer{response, err}
	}()
	var id uuid.UUID
	var epoch int64
	var dir string
	testwait.WithinPolling(t, forkTestBound, testwait.Poll, "the fork directory and its uncommitted fenced workspace decision", func() bool {
		select {
		case answer := <-result:
			t.Fatalf("fork answered before a successful worktree decision reached the gate: %v", answer.err)
		default:
		}
		const pending = `select id, lease_epoch from sessions where fork_session = $1 and worktree_pending`
		if err := hold.QueryRow(r.ctx, pending, parent).Scan(&id, &epoch); err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return false
		}
		var waiting bool
		const blocked = `select exists (select 1 from pg_stat_activity where $1::integer = any(pg_blocking_pids(pid)))`
		if err := hold.QueryRow(r.ctx, blocked, int32(hold.PgConn().PID())).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		dir = filepath.Join(r.workDir+".forks", id.String())
		_, err := os.Stat(filepath.Join(dir, "tracked"))
		return waiting && epoch > 0 && err == nil
	})
	r.trackSession(id)
	if n := len(ofKind(r.events(id), event.KindWorkspaceSet)); n != 0 {
		t.Fatalf("crash gate did not hold workspace_set: %d committed", n)
	}
	if err := os.WriteFile(filepath.Join(dir, "before-restart"), []byte("incomplete fork survives\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var moved string
	if reattach != "" {
		if err := r.proc(r.driverRole()).cmd.Process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		current := r.auditHead(parent).Spec.Workspace
		ws := &legionacp.WorkspaceRef{ExecutorID: current.ExecutorID, Dir: current.Dir}
		if reattach == "different" {
			ws.ExecutorID = "moved-source"
			moved = r.startReplacementExecutor(ws.ExecutorID)
			ws.Dir = moved
			exploreVCS(t, r, moved, "git", "init", "-q")
			exploreVCS(t, r, moved, "git", "-c", "user.name=Workspace Fixture", "-c", "user.email=workspace@fixture.invalid", "commit", "--allow-empty", "-qm", "moved source")
		}
		// This must commit while the first driver is still held at the workspace gate.
		forkExtension[legionacp.Committed](r, c, legionacp.MethodWorkspace, legionacp.WorkspaceParams{
			SessionID: parent.String(), Reason: legionacp.WorkspaceRelease, Workspace: ws,
		})
	}
	r.killForkProcess(r.driverRole())
	if _, err := hold.Exec(r.ctx, `select pg_advisory_unlock(299317001::bigint)`); err != nil {
		t.Fatal(err)
	}
	r.start(r.driverRole())
	var got answer
	if m == together {
		if first := testwait.Receive(t, "first gateway to disconnect", result); first.err == nil {
			t.Fatal("the killed gateway answered before the workspace decision committed")
		}
		retry := r.dial()
		got.response, got.err = retry.conn.UnstableForkSession(retry.ctx, req)
	} else {
		got = testwait.Receive(t, "live gateway to return the fork after driver takeover", result)
	}
	if reattach != "" {
		const detail = "the source workspace changed before the fork's worktree was ready"
		if failed := failedExploreWorkspaceID(t, parent, got.err, detail); failed != id {
			t.Fatalf("moved-source failure named %s, want %s", failed, id)
		}
		requireFailedExploreWorkspace(t, r, parent, got.err, detail)
		if fork := r.auditHead(id); fork.Spec.Workspace != nil || fork.State != "ended" {
			t.Fatalf("moved-source fork adopted a workspace or stayed open: %+v", fork)
		}
		_, retryErr := c.conn.UnstableForkSession(c.ctx, req)
		if retry := failedExploreWorkspaceID(t, parent, retryErr, detail); retry != id {
			t.Fatalf("moved-source retry named %s, want original fork %s", retry, id)
		}
		if n := len(ofKind(r.events(id), event.KindToolStarted)); n != 0 {
			t.Fatalf("moved-source fork used an unauthorized workspace for %d calls", n)
		}
		if moved != "" {
			if _, err := os.Stat(moved + ".forks"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("retry created a second worktree at the moved source: %v", err)
			}
		}
	} else {
		if got.err != nil {
			t.Fatalf("explore fork did not recover the worktree after driver death: %v", got.err)
		}
		if fork := observeExploreWorkspace(t, r, parent, got.response); fork != id {
			t.Fatalf("retry answered with %s instead of the original fork %s", fork, id)
		}
		workspace := ofKind(r.events(id), event.KindWorkspaceSet)[0]
		if workspace.Epoch <= epoch {
			t.Fatalf("workspace_set epoch %d did not advance beyond killed epoch %d", workspace.Epoch, epoch)
		}
		if recovered := r.auditHead(id).Epoch; workspace.Epoch != recovered {
			t.Fatalf("workspace_set epoch %d differs from recovered lease epoch %d", workspace.Epoch, recovered)
		}
	}
	if body, err := os.ReadFile(filepath.Join(dir, "before-restart")); err != nil || string(body) != "incomplete fork survives\n" {
		t.Fatalf("retry replaced the existing worktree: %q, %v", body, err)
	}
	checkouts, err := os.ReadDir(filepath.Dir(dir))
	if err != nil || len(checkouts) != 1 || checkouts[0].Name() != filepath.Base(dir) || !checkouts[0].IsDir() {
		t.Fatalf("driver restart did not leave exactly the original checkout %s: %v (%v)", dir, checkouts, err)
	}
	var count int
	if err := hold.QueryRow(r.ctx, `select count(*) from sessions where fork_session = $1`, parent).Scan(&count); err != nil || count != 1 {
		t.Fatalf("driver restart left %d fork rows, want one (%v)", count, err)
	}
}
