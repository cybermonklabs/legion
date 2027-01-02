package sessionlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func forkOpen(t *testing.T, source uuid.UUID, at int64) event.Event {
	t.Helper()
	return mustEvent(t, event.KindCheckpoint, event.AuthorGateway, event.Checkpoint{
		Method: event.MethodFork, CoversToSeq: at, Fork: &event.ForkRef{Session: source, Seq: at},
	})
}

func requestRewind(t *testing.T, to, head int64) event.Event {
	t.Helper()
	return mustEvent(t, event.KindRewindRequested, event.AuthorGateway, event.RewindRequested{ToSeq: to, HeadSeq: head})
}

func rewindCheckpoint(t *testing.T, to, request, covers int64, cleared []int64, children ...uuid.UUID) event.Event {
	t.Helper()
	return mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: event.MethodRewind, CoversToSeq: covers,
		Rewind: &event.RewindRef{ToSeq: to, RequestSeq: request, ClearedInputs: cleared, ClosedChildren: children}})
}

func forkHead(t *testing.T, l *PG, sid uuid.UUID) Head {
	t.Helper()
	h, err := l.Head(testwait.Context(t), sid)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func newForkSource(t *testing.T, l *PG) uuid.UUID {
	t.Helper()
	return newForkSourceWithWorkspace(t, l, nil)
}

func newForkSourceWithWorkspace(t *testing.T, l *PG, workspace *event.WorkspaceRef) uuid.UUID {
	t.Helper()
	ctx := testwait.Context(t)
	digest, err := l.PutAgentDefinition(ctx, "fork-fixture", []byte("---\nmodel: m\n---\nFork fixture.\n"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := l.Create(ctx, testOwner, SessionSpec{Agent: "fork-fixture", AgentDigest: digest, AgentOrigin: "/fork-fixture.md", Workspace: workspace})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func appendDeniedAt(t *testing.T, l *PG, sid uuid.UUID, actor event.Actor, ev event.Event, head int64, want error) {
	t.Helper()
	seq, dup, err := l.AppendInput(testwait.Context(t), sid, actor, ev, AppendOpts{})
	if got := forkHead(t, l, sid).HeadSeq; !errors.Is(err, want) || seq != 0 || dup || got != head {
		t.Fatalf("%s: got seq=%d dup=%t err=%v head=%d, want %v without append at %d", ev.Kind, seq, dup, err, got, want, head)
	}
}

func TestTaskWritesUseParentFence(t *testing.T) {
	for _, fork := range []bool{false, true} {
		name := "fresh"
		if fork {
			name = "fork"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			l := openLog(t, time.Minute)
			parent := newForkSource(t, l)
			point, _ := mustAppend(t, l, parent, input(t, "opening", false, "source"), AppendOpts{})
			actor := event.SessionActor(parent)
			old := acquire(t, l, parent, "old-parent-driver")
			create := func(key string, epoch int64) (uuid.UUID, error) {
				spec := SessionSpec{Parent: &parent, ParentSeq: point, Key: key, ParentEpoch: epoch}
				if fork {
					spec.Fork = &ForkPoint{Session: parent, Seq: point}
					return l.CreateFork(ctx, uuid.New(), actor, spec, forkOpen(t, parent, point))
				}
				return l.Create(ctx, actor, spec)
			}
			child, err := create("before", old)
			if err != nil {
				t.Fatal(err)
			}
			if err := l.Release(ctx, parent, old); err != nil {
				t.Fatal(err)
			}
			takeover := acquire(t, l, parent, "new-parent-driver")
			if takeover <= old {
				t.Fatalf("takeover epoch %d did not advance %d", takeover, old)
			}
			if id, err := create("late", old); id != uuid.Nil || !errors.Is(err, ErrFenced) {
				t.Errorf("stale create: %s, %v; want ErrFenced", id, err)
			}
			if late, err := l.TaskChild(ctx, parent, "late"); err != nil || late.ID != uuid.Nil {
				t.Errorf("stale create became visible: %+v, %v", late, err)
			}
			if id, err := create("before", old); id != uuid.Nil || !errors.Is(err, ErrFenced) {
				t.Errorf("stale create retry: %s, %v; want ErrFenced before deduplication", id, err)
			}
			if id, err := create("epoch-omitted", 0); id != uuid.Nil || !errors.Is(err, ErrWriter) {
				t.Errorf("task create without an epoch: %s, %v; want ErrWriter", id, err)
			}
			task := mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{
				Source: event.SourceParent, DeliveryID: "task:" + child.String(), Wake: true,
				Items: []event.Item{event.Text(event.RoleUser, "start work")},
			})
			before := forkHead(t, l, child).HeadSeq
			if seq, dup, err := l.AppendInput(ctx, child, actor, task, AppendOpts{}); seq != 0 || dup || !errors.Is(err, ErrWriter) {
				t.Errorf("task append without an epoch: %d, %t, %v; want ErrWriter", seq, dup, err)
			}
			if seq, dup, err := l.AppendInput(ctx, child, actor, task, AppendOpts{ParentEpoch: old}); seq != 0 || dup || !errors.Is(err, ErrFenced) {
				t.Errorf("stale task append: %d, %t, %v; want ErrFenced", seq, dup, err)
			}
			if after := forkHead(t, l, child).HeadSeq; after != before {
				t.Errorf("stale append moved child's head from %d to %d", before, after)
			}
			if seq, dup, err := l.AppendInput(ctx, child, actor, task, AppendOpts{ParentEpoch: takeover}); seq != before+1 || dup || err != nil {
				t.Errorf("recovery did not deliver exactly the missing input: %d, %t, %v", seq, dup, err)
			}
			if seq, dup, err := l.AppendInput(ctx, child, actor, task, AppendOpts{ParentEpoch: takeover}); seq != before+1 || !dup || err != nil {
				t.Errorf("current holder's retry: %d, %t, %v; want the same input", seq, dup, err)
			}
			if seq, dup, err := l.AppendInput(ctx, child, actor, task, AppendOpts{ParentEpoch: old}); seq != 0 || dup || !errors.Is(err, ErrFenced) {
				t.Errorf("stale task retry: %d, %t, %v; want ErrFenced before deduplication", seq, dup, err)
			}
			if after := forkHead(t, l, child).HeadSeq; after != before+1 {
				t.Errorf("recovery moved child's head to %d; want one input after %d", after, before)
			}
		})
	}
}

func TestTaskWritesHoldParentLeaseThroughCommit(t *testing.T) {
	for _, name := range []string{"create", "append"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			l := openLog(t, 3*time.Second)
			parent := newForkSource(t, l)
			point, _ := mustAppend(t, l, parent, input(t, "opening", false, "source"), AppendOpts{})
			old := acquire(t, l, parent, "old-parent-driver")
			actor := event.SessionActor(parent)
			spec := SessionSpec{Parent: &parent, ParentSeq: point, Key: "held", ParentEpoch: old}
			workspace := event.WorkspaceRef{ExecutorID: "task-fence", Dir: "/task-fence/child"}
			block := pg.Lock(pg.KeyAgentSessionWorkspace, workspace.ExecutorID)
			write := func() error {
				spec.Workspace = &workspace
				_, err := l.Create(ctx, actor, spec)
				return err
			}
			if name == "append" {
				child, err := l.Create(ctx, actor, spec)
				if err != nil {
					t.Fatal(err)
				}
				block = pg.Write(`select 1 from sessions where id = $1 for update`, child)
				task := mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{
					Source: event.SourceParent, DeliveryID: "task:" + child.String(), Wake: true,
					Items: []event.Item{event.Text(event.RoleUser, "start work")},
				})
				write = func() error {
					_, _, err := l.AppendInput(ctx, child, actor, task, AppendOpts{ParentEpoch: old})
					return err
				}
			}

			held, release := make(chan int, 1), make(chan struct{})
			holdDone := make(chan error, 1)
			go func() {
				holdDone <- l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
					var pid int
					if err := tx.QueryRow(ctx, pg.Read(`select pg_backend_pid()`)).Scan(&pid); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, block); err != nil {
						return err
					}
					held <- pid
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				})
			}()
			var blocker int
			select {
			case blocker = <-held:
			case err := <-holdDone:
				t.Fatalf("holding the task write open: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			writeDone := make(chan error, 1)
			go func() { writeDone <- write() }()
			var writer int
			testwait.WithinPolling(t, 2*time.Second, 10*time.Millisecond, "task write to pass the parent check and block", func() bool {
				writer = taskFenceWaiter(t, l, blocker)
				return writer != 0
			})
			waitPastExpiry(t, l, parent)

			type acquisition struct {
				epoch int64
				err   error
			}
			acquired := make(chan acquisition, 1)
			go func() {
				epoch, err := l.Acquire(ctx, parent, "new-parent-driver")
				acquired <- acquisition{epoch, err}
			}()
			testwait.WithinPolling(t, 3*time.Second, 10*time.Millisecond, "takeover to wait for the admitted task write", func() bool {
				select {
				case got := <-acquired:
					close(release)
					holdErr, writeErr := <-holdDone, <-writeDone
					t.Fatalf("takeover epoch %d returned %v while the fenced task %s was still open (blocker: %v, write: %v)",
						got.epoch, got.err, name, holdErr, writeErr)
				default:
				}
				return taskFenceWaiter(t, l, writer) != 0
			})
			close(release)
			if err := <-holdDone; err != nil {
				t.Fatal(err)
			}
			if err := <-writeDone; err != nil {
				t.Fatalf("admitted task %s did not commit: %v", name, err)
			}
			if got := <-acquired; got.err != nil || got.epoch <= old {
				t.Fatalf("takeover after commit: %d, %v; want epoch above %d", got.epoch, got.err, old)
			}
		})
	}
}

func taskFenceWaiter(t *testing.T, l *PG, blocker int) int {
	t.Helper()
	var waiter int
	err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Observe(`select coalesce(min(pid), 0) from pg_stat_activity
			where datname = current_database() and $1::integer = any(pg_blocking_pids(pid))`, blocker)).Scan(&waiter)
	})
	if err != nil {
		t.Fatal(err)
	}
	return waiter
}

func TestRewindCheckpointWaitingOnRowLockChecksLeaseAfterExpiry(t *testing.T) {
	l := openLog(t, 3*time.Second)
	sid := newSession(t, l)
	point, _ := mustAppend(t, l, sid, input(t, "opening", false, "source"), AppendOpts{})
	request, _ := mustAppend(t, l, sid, requestRewind(t, point, point), AppendOpts{})
	cp := rewindCheckpoint(t, point, request, request, nil)
	err := writeThroughExpiry(t, l, sid, func(ctx context.Context, epoch int64) error {
		_, err := l.Write(ctx, sid, epoch, cp)
		return err
	})
	if !errors.Is(err, ErrFenced) {
		t.Fatalf("a rewind writer whose lease expired while waiting got %v, want ErrFenced", err)
	}
	head := forkHead(t, l, sid)
	if head.HeadSeq != request || !slices.Equal(head.PendingRewinds, []int64{request}) {
		t.Fatalf("refused rewind checkpoint changed the head: %+v", head)
	}
}

func TestTaskWritesCheckParentLeaseAfterWaitingForLock(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		t.Parallel()
		l := openLog(t, 3*time.Second)
		parent := newSession(t, l)
		point, _ := mustAppend(t, l, parent, input(t, "opening", false, "source"), AppendOpts{})
		err := writeThroughExpiry(t, l, parent, func(ctx context.Context, epoch int64) error {
			_, err := l.Create(ctx, event.SessionActor(parent), SessionSpec{Parent: &parent, ParentSeq: point, ParentEpoch: epoch, Key: "late"})
			return err
		})
		if !errors.Is(err, ErrFenced) {
			t.Fatalf("task creation after lease expiry got %v, want ErrFenced", err)
		}
	})
	t.Run("delivery", func(t *testing.T) {
		t.Parallel()
		l := openLog(t, 3*time.Second)
		parent := newSession(t, l)
		actor := event.SessionActor(parent)
		id, err := l.Create(testwait.Context(t), actor, SessionSpec{Parent: &parent})
		if err != nil {
			t.Fatal(err)
		}
		task := mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{
			Source: event.SourceParent, DeliveryID: "task:" + id.String(), Wake: true,
			Items: []event.Item{event.Text(event.RoleUser, "start work")},
		})
		err = writeThroughExpiry(t, l, parent, func(ctx context.Context, epoch int64) error {
			_, _, err := l.AppendInput(ctx, id, actor, task, AppendOpts{ParentEpoch: epoch})
			return err
		})
		if !errors.Is(err, ErrFenced) || forkHead(t, l, id).HeadSeq != 0 {
			t.Fatalf("task delivery after lease expiry got %v, want ErrFenced and no input", err)
		}
	})
}

func writeThroughExpiry(t *testing.T, l *PG, sid uuid.UUID, write func(context.Context, int64) error) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	epoch := acquire(t, l, sid, "old-driver")
	conn, err := pgx.ConnectConfig(ctx, l.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	hold, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	if _, err := hold.Exec(ctx, `select id from sessions where id = $1 for no key update`, sid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- write(ctx, epoch) }()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "writer to wait on the held row", func() bool {
		return taskFenceWaiter(t, l, int(conn.PgConn().PID())) != 0
	})
	waitPastExpiry(t, l, sid)
	if err := hold.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return testwait.Receive(t, "writer release", done)
}

func TestCreateFork(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	base := event.WorkspaceRef{ExecutorID: "executor", Dir: t.TempDir()}
	source := newForkSourceWithWorkspace(t, l, &base)
	for i := range 7 {
		mustAppend(t, l, source, input(t, fmt.Sprint(i), false, "source"), AppendOpts{})
	}
	t.Run("duplicate UUID without key", func(t *testing.T) {
		spec := SessionSpec{Fork: &ForkPoint{Session: source, Seq: 5}}
		got, err := l.CreateFork(ctx, source, testOwner, spec, forkOpen(t, source, 5))
		if got != uuid.Nil || !errors.Is(err, ErrSessionExists) || !strings.Contains(err.Error(), source.String()) {
			t.Fatalf("duplicate fork UUID %s: got %s, %v; want a conflict naming that id", source, got, err)
		}
	})
	for _, tc := range []struct {
		name  string
		actor event.Actor
		spec  ForkPoint
		open  event.Event
		want  error
	}{
		{"past the head", testOwner, ForkPoint{Session: source, Seq: 8}, forkOpen(t, source, 8), ErrForkPoint},
		{"no source", testOwner, ForkPoint{Session: uuid.Nil, Seq: 5}, forkOpen(t, uuid.Nil, 5), ErrNoSession},
		{"wrong checkpoint source", testOwner, ForkPoint{Session: source, Seq: 5}, forkOpen(t, uuid.New(), 5), ErrWriter},
		{"stranger", event.Person("stranger@example.com"), ForkPoint{Session: source, Seq: 5}, forkOpen(t, source, 5), ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			got, err := l.CreateFork(ctx, id, tc.actor, SessionSpec{Fork: &tc.spec}, tc.open)
			_, readErr := l.Head(ctx, id)
			if tc.name == "past the head" && readErr == nil {
				t.Fatal("a fork past the source head was created")
			}
			if got != uuid.Nil || !errors.Is(err, tc.want) || !errors.Is(readErr, ErrNoSession) {
				t.Fatalf("fork %s: id=%s err=%v read=%v, want %v without a new session", tc.name, got, err, readErr, tc.want)
			}
		})
	}
	t.Run("child authority", func(t *testing.T) {
		spec := SessionSpec{Fork: &ForkPoint{Session: source, Seq: 5}, Parent: &source, ParentSeq: 6}
		id, other := uuid.New(), newSession(t, l)
		creator := event.SessionActor(source)
		denied := spec
		denied.Parent = &other
		if _, err := l.CreateFork(ctx, id, creator, denied, forkOpen(t, source, 5)); !errors.Is(err, ErrForbidden) {
			t.Fatalf("fork as a child of another session: %v, want ErrForbidden", err)
		}
		if _, err := l.Head(ctx, id); !errors.Is(err, ErrNoSession) {
			t.Fatalf("refused child fork became visible: %v", err)
		}
		if got, err := l.CreateFork(ctx, id, creator, spec, forkOpen(t, source, 5)); got != id || err != nil {
			t.Fatalf("create child fork: %s, %v", got, err)
		}
		h := forkHead(t, l, id)
		if h.Owner != testOwner || !slices.Equal(h.Ancestors, []uuid.UUID{source}) || h.Spec.ParentSeq != 6 {
			t.Fatalf("child fork did not inherit its parent's authority and start seq: %+v", h)
		}
	})
	t.Run("workspace claim", func(t *testing.T) {
		ws := &event.WorkspaceRef{ExecutorID: "executor", Dir: "/claimed"}
		createAs(t, l, event.Person("other@example.com"), SessionSpec{Workspace: ws})
		spec := SessionSpec{Fork: &ForkPoint{Session: source, Seq: 5}, Workspace: ws}
		id := uuid.New()
		if _, err := l.CreateFork(ctx, id, testOwner, spec, forkOpen(t, source, 5)); !errors.Is(err, ErrForbidden) {
			t.Fatalf("fork into another owner's directory: %v, want ErrForbidden", err)
		}
		if _, err := l.Head(ctx, id); !errors.Is(err, ErrNoSession) {
			t.Fatalf("refused workspace fork became visible: %v", err)
		}
	})
	for _, keep := range [][]string{nil, {}} {
		id := uuid.New()
		spec := SessionSpec{Fork: &ForkPoint{Session: source, Seq: 5, Keep: keep}, WorktreePending: true, Key: id.String()}
		open := forkOpen(t, source, 5)
		if got, err := l.CreateFork(ctx, id, testOwner, spec, open); got != id || err != nil {
			t.Fatalf("create fork: %s, %v", got, err)
		}
		if got, err := l.CreateFork(ctx, uuid.New(), testOwner, spec, open); got != id || err != nil {
			t.Fatalf("retry fork: %s, %v, want %s", got, err, id)
		}
		snap, err := l.Load(ctx, id)
		if err != nil || snap.Head.HeadSeq != 6 || snap.Head.CheckpointSeq != 6 || snap.Checkpoint == nil ||
			len(snap.Tail) != 1 || snap.Tail[0].Seq != 6 || snap.Tail[0].Epoch != 0 || !reflect.DeepEqual(snap.Head.Spec.Fork, spec.Fork) {
			t.Fatalf("fork load: %+v, %v", snap, err)
		}
		refs, err := l.Checkpoints(ctx, id)
		if err != nil || len(refs) != 1 || refs[0].Seq != 6 || refs[0].ForkSeq != 5 || refs[0].Method != event.MethodFork {
			t.Fatalf("fork index: %+v, %v", refs, err)
		}
		if !snap.Head.WorktreePending || !unfinished(t, l, id) {
			t.Fatal("worktree waiting must make the fork unfinished")
		}
		if got, _ := mustAppend(t, l, id, input(t, "next", false, "next"), AppendOpts{}); got != 7 {
			t.Fatalf("first input seq = %d, want 7", got)
		}
		epoch := acquire(t, l, id, "worktree")
		ws := &event.WorkspaceRef{ExecutorID: base.ExecutorID, Dir: ForkWorktreeDir(base.Dir, id)}
		ready := mustEvent(t, event.KindWorkspaceSet, event.AuthorDriver, event.WorkspaceSet{Reason: event.WorkspaceForkWorktree, Workspace: ws})
		mustWrite(t, l, id, epoch, ready)
		head := forkHead(t, l, id)
		rows, err := l.Range(ctx, id, 8, 8)
		if head.WorktreePending || unfinished(t, l, id) || !reflect.DeepEqual(head.Spec.Workspace, ws) ||
			err != nil || len(rows) != 1 || rows[0].Actor != event.SessionActor(id) {
			t.Fatalf("worktree decision: head=%+v events=%+v err=%v", head, rows, err)
		}
	}
}

func TestExploreWorktreeAdmissionRespectsExistingClaims(t *testing.T) {
	tests := []struct {
		name   string
		source bool
	}{
		{"another owner reused an ended source", true},
		{"another owner holds the prospective destination", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			log := openLog(t, time.Minute)
			ws := event.WorkspaceRef{ExecutorID: "executor", Dir: t.TempDir()}
			src := createAs(t, log, testOwner, SessionSpec{Workspace: &ws})
			point, _ := mustAppend(t, log, src, input(t, "source", false, "source point"), AppendOpts{})
			other := ws
			if tc.source {
				mustEnd(t, log, src)
			} else {
				other.Dir = ws.Dir + ".forks"
			}
			createAs(t, log, event.Person("other@example.com"), SessionSpec{Workspace: &other})
			id := uuid.New()
			_, err := log.CreateFork(ctx, id, testOwner, SessionSpec{
				Fork: &ForkPoint{Session: src, Seq: point}, WorktreePending: true,
			}, forkOpen(t, src, point))
			if !errors.Is(err, ErrForbidden) {
				t.Fatalf("authorized another owner's workspace for a fork: %v", err)
			}
			if _, err := log.Head(ctx, id); !errors.Is(err, ErrNoSession) {
				t.Fatalf("refused workspace left a pending fork behind: %v", err)
			}
		})
	}
}

func TestPendingExploreWorktreeReservesItsDestination(t *testing.T) {
	ctx := testwait.Context(t)
	log := openLog(t, time.Minute)
	ws := event.WorkspaceRef{ExecutorID: "executor", Dir: t.TempDir()}
	src := createAs(t, log, testOwner, SessionSpec{Workspace: &ws})
	point, _ := mustAppend(t, log, src, input(t, "source", false, "source point"), AppendOpts{})
	id := uuid.New()
	if _, err := log.CreateFork(ctx, id, testOwner, SessionSpec{
		Fork: &ForkPoint{Session: src, Seq: point}, WorktreePending: true,
	}, forkOpen(t, src, point)); err != nil {
		t.Fatal(err)
	}
	dest := event.WorkspaceRef{ExecutorID: ws.ExecutorID, Dir: ws.Dir + ".forks"}
	if _, err := log.Create(ctx, event.Person("other@example.com"), SessionSpec{Workspace: &dest}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another owner could claim a pending worktree's sibling parent: %v", err)
	}
}

func TestForkWorktreeCannotCommitAfterClose(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	base := event.WorkspaceRef{ExecutorID: "executor", Dir: t.TempDir()}
	source, id := createAs(t, l, testOwner, SessionSpec{Workspace: &base}), uuid.New()
	mustAppend(t, l, source, input(t, "fork here", false, "fork-point"), AppendOpts{})
	if _, err := l.CreateFork(ctx, id, testOwner, SessionSpec{
		Fork: &ForkPoint{Session: source, Seq: 1}, WorktreePending: true,
	}, forkOpen(t, source, 1)); err != nil {
		t.Fatal(err)
	}
	epoch := acquire(t, l, id, "worktree")
	close := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close"})
	seq, _ := mustAppend(t, l, id, close, AppendOpts{})
	ready := mustEvent(t, event.KindWorkspaceSet, event.AuthorDriver, event.WorkspaceSet{
		Reason: event.WorkspaceForkWorktree, Workspace: &event.WorkspaceRef{ExecutorID: base.ExecutorID, Dir: ForkWorktreeDir(base.Dir, id)},
	})
	if _, err := l.Write(ctx, id, epoch, ready); !errors.Is(err, ErrEnded) {
		t.Fatalf("workspace write after close: %v, want ErrEnded", err)
	}
	if h := forkHead(t, l, id); h.HeadSeq != seq || h.Spec.Workspace != nil || !h.ClosePending {
		t.Fatalf("workspace write after close changed the fork: %+v", h)
	}
}

func TestForkWorktreeDecisionWinsAgainstTimeoutClose(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	base := event.WorkspaceRef{ExecutorID: "executor", Dir: t.TempDir()}
	source, id := createAs(t, l, testOwner, SessionSpec{Workspace: &base}), uuid.New()
	mustAppend(t, l, source, input(t, "fork here", false, "fork-point"), AppendOpts{})
	if _, err := l.CreateFork(ctx, id, testOwner, SessionSpec{
		Fork: &ForkPoint{Session: source, Seq: 1}, WorktreePending: true,
	}, forkOpen(t, source, 1)); err != nil {
		t.Fatal(err)
	}
	ws := &event.WorkspaceRef{ExecutorID: base.ExecutorID, Dir: ForkWorktreeDir(base.Dir, id)}
	mustWrite(t, l, id, acquire(t, l, id, "worktree"), mustEvent(t, event.KindWorkspaceSet, event.AuthorDriver,
		event.WorkspaceSet{Reason: event.WorkspaceForkWorktree, Workspace: ws}))
	close := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "timeout"})
	if _, _, err := l.AppendInput(ctx, id, testOwner, close, AppendOpts{IfNotClosing: true, IfWorktreePending: true}); !errors.Is(err, ErrHeadMoved) {
		t.Fatalf("timeout close after workspace write: %v, want ErrHeadMoved", err)
	}
	if h := forkHead(t, l, id); h.HeadSeq != 3 || h.WorktreePending || h.ClosePending || !reflect.DeepEqual(h.Spec.Workspace, ws) {
		t.Fatalf("timeout close changed the resolved fork: %+v", h)
	}
}

func TestRewindRequested(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newForkSource(t, l)
	mustAppend(t, l, sid, input(t, "first", false, "first"), AppendOpts{})
	for _, to := range []int64{0, 2} {
		appendDeniedAt(t, l, sid, testOwner, requestRewind(t, to, 1), 1, ErrRewindPoint)
	}
	for _, tc := range []struct {
		name string
		spec SessionSpec
		end  bool
		want error
	}{
		{"child", SessionSpec{Parent: &sid}, false, ErrNotRewindable},
		{"one-turn", SessionSpec{OneTurn: true}, false, ErrNotRewindable},
		{"ended", SessionSpec{}, true, ErrEnded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := createAs(t, l, testOwner, tc.spec)
			n, _ := mustAppend(t, l, id, input(t, "first", false, "first"), AppendOpts{})
			if tc.end {
				mustEnd(t, l, id)
				n++
			}
			seq, dup, err := l.AppendInput(ctx, id, testOwner, requestRewind(t, 1, n), AppendOpts{})
			if h := forkHead(t, l, id).HeadSeq; h != n {
				t.Fatalf("a rewind of a %s session appended: head moved from %d to %d", tc.name, n, h)
			}
			if seq != 0 || dup || !errors.Is(err, tc.want) {
				t.Fatalf("rewind of a %s session: %d, %t, %v; want %v", tc.name, seq, dup, err, tc.want)
			}
		})
	}

	request := requestRewind(t, 1, 1)
	seq, _ := mustAppend(t, l, sid, request, AppendOpts{})
	if seq != 2 || !unfinished(t, l, sid) || !slices.Equal(forkHead(t, l, sid).PendingRewinds, []int64{2}) {
		t.Fatalf("rewind request seq=%d; want 2 and pending unfinished rewind", seq)
	}
	assertRetry := func(head int64) {
		t.Helper()
		got, dup, err := l.AppendInput(ctx, sid, testOwner, request, AppendOpts{})
		if now := forkHead(t, l, sid).HeadSeq; got != 2 || !dup || err != nil || now != head {
			t.Fatalf("retry: seq=%d dup=%t err=%v head=%d, want first seq 2 and unchanged head %d", got, dup, err, now, head)
		}
	}
	assertRetry(2)
	mustAppend(t, l, sid, mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel"}), AppendOpts{})
	assertRetry(3)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, rewindCheckpoint(t, 1, 2, 2, nil))
	assertRetry(4)
	appendDeniedAt(t, l, sid, testOwner, requestRewind(t, 2, 1), 4, ErrHeadMoved)
	appendDeniedAt(t, l, sid, testOwner, requestRewind(t, 3, 4), 4, ErrRewindPoint)
	id := uuid.New()
	if _, err := l.CreateFork(ctx, id, testOwner, SessionSpec{Fork: &ForkPoint{Session: sid, Seq: 3}}, forkOpen(t, sid, 3)); !errors.Is(err, ErrForkPoint) {
		t.Fatalf("fork in rewind gap: %v, want ErrForkPoint", err)
	}
	fork := uuid.New()
	if _, err := l.CreateFork(ctx, fork, testOwner, SessionSpec{Fork: &ForkPoint{Session: sid, Seq: 4}}, forkOpen(t, sid, 4)); err != nil {
		t.Fatal(err)
	}
	if _, err := l.CreateFork(ctx, uuid.New(), testOwner, SessionSpec{Fork: &ForkPoint{Session: fork, Seq: 3}}, forkOpen(t, fork, 3)); !errors.Is(err, ErrForkPoint) {
		t.Fatalf("fork in inherited gap: %v, want ErrForkPoint", err)
	}
	appendDeniedAt(t, l, fork, testOwner, requestRewind(t, 3, 5), 5, ErrRewindPoint)
}

func TestLineThroughFork(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	if line, err := l.Line(ctx, uuid.New(), 20); line != nil || !errors.Is(err, ErrNoSession) {
		t.Fatalf("line for a missing session = %v, %v; want ErrNoSession and no line", line, err)
	}
	source := newForkSource(t, l)
	srcEpoch := acquire(t, l, source, "source")
	doc := mustEvent(t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{})
	docs := make([]event.Event, 300)
	for i := range docs {
		docs[i] = doc
	}
	mustWrite(t, l, source, srcEpoch, docs...)
	fork := uuid.New()
	if _, err := l.CreateFork(ctx, fork, testOwner, SessionSpec{Fork: &ForkPoint{Session: source, Seq: 300}}, forkOpen(t, source, 300)); err != nil {
		t.Fatal(err)
	}
	epoch := acquire(t, l, fork, "fork")
	mustWrite(t, l, fork, epoch, doc)
	line, err := l.Line(ctx, fork, 302)
	if err != nil {
		t.Fatal(err)
	}
	if seq, ok := PrevOnLine(line, 302); !ok || seq != 300 {
		t.Fatalf("before:302 in the fork = %d, %t; want inherited seq 300", seq, ok)
	}
	mustAppend(t, l, fork, requestRewind(t, 250, 302), AppendOpts{})
	mustWrite(t, l, fork, epoch, rewindCheckpoint(t, 250, 303, 303, nil), doc)
	line, err = l.Line(ctx, fork, 305)
	if want := []SeqRange{{1, 250}, {305, 305}}; err != nil || !slices.Equal(line, want) {
		t.Fatalf("rewound fork's line = %v, %v; want %v", line, err, want)
	}
	childFork := uuid.New()
	if _, err := l.CreateFork(ctx, childFork, testOwner, SessionSpec{Fork: &ForkPoint{Session: fork, Seq: 305}}, forkOpen(t, fork, 305)); err != nil {
		t.Fatal(err)
	}
	if got, err := l.Line(ctx, childFork, 306); err != nil || !slices.Equal(got, []SeqRange{{1, 250}, {305, 305}}) {
		t.Fatalf("line through two forks = %v, %v", got, err)
	}
}

func TestRetainedReadsThroughRewindAndFork(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	source := newForkSource(t, l)
	note := func(text string) event.Event {
		return mustEvent(t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{Doc: event.DocNotes, Text: text})
	}
	mustAppend(t, l, source, input(t, "retained-quiet", false, "retained quiet input"), AppendOpts{})
	sourceEpoch := acquire(t, l, source, "source")
	mustWrite(t, l, source, sourceEpoch, note("retained note"))
	fork := uuid.New()
	if _, err := l.CreateFork(ctx, fork, testOwner, SessionSpec{
		Fork: &ForkPoint{Session: source, Seq: 2},
	}, forkOpen(t, source, 2)); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, l, source, sourceEpoch, note("not inherited from the source"))
	mustAppend(t, l, fork, input(t, "abandoned-quiet", false, "abandoned quiet input"), AppendOpts{})
	epoch := acquire(t, l, fork, "fork")
	mustWrite(t, l, fork, epoch, note("abandoned note"))
	mustAppend(t, l, fork, requestRewind(t, 2, 5), AppendOpts{})
	mustWrite(t, l, fork, epoch, rewindCheckpoint(t, 2, 6, 6, nil))
	mustAppend(t, l, fork, input(t, "unread", false, "unread after rewind"), AppendOpts{})

	history, err := ReadRetainedLine(ctx, l, forkHead(t, l, fork), 8)
	if err != nil {
		t.Fatal(err)
	}
	mustAppend(t, l, fork, input(t, "later", false, "committed after snapshot"), AppendOpts{})
	rows, err := history.Range(ctx, fork, 1, 9)
	if err != nil || len(rows) != 3 || rows[0].Session != source || rows[0].Seq != 1 ||
		rows[1].Session != source || rows[1].Seq != 2 || rows[2].Session != fork || rows[2].Seq != 8 {
		t.Fatalf("retained history read %v (%v), want only source events 1 and 2 and fork event 8", rows, err)
	}
	ev, found, err := history.Newest(ctx, fork, event.KindDocRevision, 9)
	if err != nil || !found || ev.Session != source || ev.Seq != 2 {
		t.Fatalf("retained note = %v, %t, %v; want source event 2", ev, found, err)
	}
}

func TestRewindRetrySecondActor(t *testing.T) {
	ctx := testwait.Context(t)
	l := migratedActorLog(t, "op@example.com")
	sid := newSession(t, l)
	mustAppend(t, l, sid, input(t, "first", false, "first"), AppendOpts{})
	req := requestRewind(t, 1, 1)
	mustAppend(t, l, sid, req, AppendOpts{})
	mustWrite(t, l, sid, acquire(t, l, sid, "driver"), rewindCheckpoint(t, 1, 2, 2, nil))
	seq, dup, err := l.AppendInput(ctx, sid, event.Person("op@example.com"), req, AppendOpts{})
	if dup {
		t.Fatalf("a second actor's retry got the first result: seq %d", seq)
	}
	if h := forkHead(t, l, sid).HeadSeq; seq != 0 || h != 3 || !errors.Is(err, ErrHeadMoved) {
		t.Fatalf("second actor's retry: seq=%d head=%d err=%v, want ErrHeadMoved without append", seq, h, err)
	}
}

func TestInputRefusedWhileRewinding(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	first := input(t, "first", false, "first")
	first.Epoch = 99
	mustAppend(t, l, sid, first, AppendOpts{})
	if got, err := l.Range(ctx, sid, 1, 1); err != nil || len(got) != 1 || got[0].Epoch != 0 {
		t.Fatalf("unfenced gateway input retained an epoch: %v, %v", got, err)
	}
	mustAppend(t, l, sid, requestRewind(t, 1, 1), AppendOpts{})
	if seq, dup, err := l.AppendInput(ctx, sid, testOwner, first, AppendOpts{}); seq != 1 || !dup || err != nil {
		t.Fatalf("duplicate input during rewind: %d, %t, %v", seq, dup, err)
	}
	next := input(t, "next", true, "next")
	appendDeniedAt(t, l, sid, testOwner, next, 2, ErrRewinding)
	appendDeniedAt(t, l, sid, testOwner, input(t, "rewound:2:first", true, "forged replacement"), 2, ErrWriter)
	for _, ev := range []event.Event{
		mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel"}),
		mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "compact"}),
		mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{DeliveryID: "workspace", Reason: event.WorkspacePause}),
	} {
		mustAppend(t, l, sid, ev, AppendOpts{})
	}
	epoch := acquire(t, l, sid, "driver")
	forged := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodRewind, CoversToSeq: 5, RequestSeq: 4,
		Rewind: &event.RewindRef{ToSeq: 1, RequestSeq: 2},
	})
	if _, err := l.Write(ctx, sid, epoch, forged); !errors.Is(err, ErrWriter) {
		t.Fatalf("rewind that answers compaction: got %v, want ErrWriter", err)
	}
	mustWrite(t, l, sid, epoch, rewindCheckpoint(t, 1, 2, 5, nil))
	if !forkHead(t, l, sid).CompactPending {
		t.Fatal("rewind acknowledged a manual compaction request")
	}
	if got, _ := mustAppend(t, l, sid, next, AppendOpts{}); got != 7 {
		t.Fatalf("input after rewind = %d, want 7", got)
	}
}

func TestCloseRecordsRefusedRewinds(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustAppend(t, l, sid, input(t, "first", false, "first"), AppendOpts{})
	first, _ := mustAppend(t, l, sid, requestRewind(t, 1, 1), AppendOpts{})
	second, _ := mustAppend(t, l, sid, requestRewind(t, 1, first), AppendOpts{})
	closeSeq, _ := mustAppend(t, l, sid, mustEvent(t, event.KindCloseRequested, event.AuthorGateway,
		event.CloseRequested{DeliveryID: "close"}), AppendOpts{})
	end := func(code event.TurnCode, refused ...int64) event.Event {
		return mustEvent(t, event.KindSessionEnded, event.AuthorDriver,
			event.SessionEnded{Code: code, RefusedRewinds: refused})
	}
	for _, write := range []struct {
		name string
		ev   event.Event
		want error
	}{
		{"raced checkpoint", rewindCheckpoint(t, 1, first, closeSeq, nil), ErrClosing},
		{"missing refusals", end(event.CodeClosed), ErrWriter},
		{"partial refusals", end(event.CodeClosed, first), ErrWriter},
		{"reordered refusals", end(event.CodeClosed, second, first), ErrWriter},
		{"wrong end code", end(event.CodeDone, first, second), ErrWriter},
	} {
		if !t.Run(write.name, func(t *testing.T) {
			_, err := l.Write(ctx, sid, epoch, write.ev)
			head := forkHead(t, l, sid).HeadSeq
			if !errors.Is(err, write.want) || head != closeSeq {
				t.Fatalf("write %s after close: head %d, %v; want head %d and %v", write.ev.Kind, head, err, closeSeq, write.want)
			}
		}) {
			return
		}
	}
	appendDeniedAt(t, l, sid, testOwner, requestRewind(t, 1, closeSeq), closeSeq, ErrEnded)
	refused := []int64{first, second}
	ended := mustWrite(t, l, sid, epoch, end(event.CodeClosed, refused...))[0]
	h := forkHead(t, l, sid)
	if h.State != StateEnded || len(h.PendingRewinds) != 0 {
		t.Fatalf("closed head retained pending rewinds: %+v", h)
	}
	records, err := l.Range(ctx, sid, ended, ended)
	if err != nil || len(records) != 1 {
		t.Fatalf("read durable refusal: %v, %v", records, err)
	}
	body, err := event.Decode[event.SessionEnded](records[0].Body)
	if err != nil || !slices.Equal(body.RefusedRewinds, refused) {
		t.Fatalf("session ended: %+v, %v; want refusals %v", body, err, refused)
	}
}

func TestStartRefusedWhileRewinding(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	plan := func(turn int, id string, place event.Placement) event.Event {
		return mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: turn, CallID: id, Placement: place})
	}
	start := func(id string, author event.Author) event.Event {
		return mustEvent(t, event.KindToolStarted, author, event.ToolStarted{CallID: id})
	}
	mustWrite(t, l, sid, epoch, plan(1, "executor", event.PlacementExecutor), plan(1, "driver", event.PlacementDriver))
	mustAppend(t, l, sid, requestRewind(t, 1, 2), AppendOpts{})
	for _, ev := range []event.Event{start("executor", event.AuthorExecutor), start("driver", event.AuthorDriver)} {
		if _, err := l.Write(ctx, sid, epoch, ev); !errors.Is(err, ErrCancelled) || forkHead(t, l, sid).HeadSeq != 3 {
			t.Fatalf("%s tool start during rewind: %v, want ErrCancelled without append", ev.Author, err)
		}
		// A batch uses the locked Go head rather than the single-event SQL path.
		if _, err := l.Write(ctx, sid, epoch, plan(1, "rolled-back", event.PlacementDriver), ev); !errors.Is(err, ErrCancelled) || forkHead(t, l, sid).HeadSeq != 3 {
			t.Fatalf("%s batched tool start during rewind: %v, want ErrCancelled and rollback of the batch", ev.Author, err)
		}
	}
	for _, id := range []string{"executor", "driver"} {
		mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolResult, event.AuthorDriver, event.ToolResult{CallID: id, Status: event.StatusMayHaveRun}))
	}
	mustWrite(t, l, sid, epoch, rewindCheckpoint(t, 1, 3, 5, nil))
	mustWrite(t, l, sid, epoch, plan(2, "new", event.PlacementExecutor), start("new", event.AuthorExecutor))
}

func TestRewindCheckpointClearsPending(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	for _, id := range []string{"prompt-a", "prompt-b"} {
		mustAppend(t, l, sid, mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: id, Wake: true, Prompt: true}), AppendOpts{})
	}
	mustAppend(t, l, sid, requestRewind(t, 1, 2), AppendOpts{})
	for _, bad := range []event.Event{
		mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: event.MethodSoft, CoversToSeq: 4}),
		mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
			Method: event.MethodFork, CoversToSeq: 1, Fork: &event.ForkRef{Session: sid, Seq: 1},
		}),
		rewindCheckpoint(t, 2, 3, 3, []int64{1, 2}),
		rewindCheckpoint(t, 1, 3, 2, []int64{1, 2}),
		rewindCheckpoint(t, 1, 3, 3, []int64{1}),
		rewindCheckpoint(t, 1, 99, 3, []int64{1, 2}),
	} {
		if _, err := l.Write(ctx, sid, epoch, bad); !errors.Is(err, ErrWriter) || forkHead(t, l, sid).HeadSeq != 3 {
			t.Fatalf("invalid checkpoint: %v; want ErrWriter, unchanged head", err)
		}
	}
	mustWrite(t, l, sid, epoch, rewindCheckpoint(t, 1, 3, 3, []int64{1, 2}))
	h := forkHead(t, l, sid)
	if h.HeadSeq != 4 || len(h.PendingInputs) != 0 || len(h.PendingRewinds) != 0 || unfinished(t, l, sid) {
		t.Fatalf("rewind did not clear prompts, wake or rewind: %+v", h)
	}
}

func TestRewindCheckpointReappends(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustAppend(t, l, sid, input(t, "first", false, "first"), AppendOpts{})
	kept := createAs(t, l, testOwner, SessionSpec{Parent: &sid, ParentSeq: 1})
	abandoned := createAs(t, l, testOwner, SessionSpec{Parent: &sid, ParentSeq: 3})
	mustEnd(t, l, kept)
	mustEnd(t, l, abandoned)
	for i, source := range []event.Source{event.SourceACP, event.SourceACP, event.SourceEnvoy, event.SourceDispatch, event.SourceChildEnd, event.SourceChildEnd} {
		actor, author := testOwner, event.AuthorGateway
		actor.Via = "relay"
		b := event.Input{DeliveryID: fmt.Sprintf("delivery-%d", i), Source: source, Wake: true, Prompt: i == 0, Items: []event.Item{event.Text(event.RoleUser, "text")}}
		if source == event.SourceChildEnd {
			child, parentSeq := kept, int64(1)
			if i == 5 {
				child, parentSeq = abandoned, 3
			}
			actor, author = event.SessionActor(child), event.AuthorDriver
			b.DeliveryID = event.ChildEndDeliveryID(child)
			b.ChildEnd = &event.ChildEndRef{Child: child, ParentSeq: parentSeq}
		}
		if seq, _, err := l.AppendInput(ctx, sid, actor, mustEvent(t, event.KindInput, author, b), AppendOpts{}); seq != int64(i+2) || err != nil {
			t.Fatalf("fixture input %d: %d, %v", i, seq, err)
		}
	}
	forged := mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: "forged", OriginalDeliveryID: "delivery-0"})
	appendDeniedAt(t, l, sid, testOwner, forged, 7, ErrWriter)
	const reserved = "rewound:8:delivery-1"
	appendDeniedAt(t, l, sid, testOwner, input(t, reserved, false, "forged replacement"), 7, ErrWriter)
	appendDeniedAt(t, l, sid, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway,
		event.CancelRequested{DeliveryID: reserved}), 7, ErrWriter)
	mustAppend(t, l, sid, requestRewind(t, 1, 7), AppendOpts{})
	mustAppend(t, l, sid, requestRewind(t, 1, 8), AppendOpts{})
	mustWrite(t, l, sid, epoch, rewindCheckpoint(t, 1, 8, 9, []int64{2, 3, 4, 5, 6, 7}))
	assertCopies := func(originalFrom, checkpoint, request int64, want []int64) {
		t.Helper()
		orig, err := l.Range(ctx, sid, originalFrom, originalFrom+4)
		if err != nil || len(orig) != 5 {
			t.Fatalf("original inputs = %d, %v", len(orig), err)
		}
		rows, err := l.Range(ctx, sid, checkpoint, checkpoint+6)
		if err != nil || len(rows) != 6 {
			t.Fatalf("checkpoint plus five copies: got %d events, %v", len(rows), err)
		}
		cp, err := event.Decode[event.Checkpoint](rows[0].Body)
		if err != nil || cp.Rewind == nil || !slices.Equal(cp.Rewind.Reappended, want) || !slices.Equal(forkHead(t, l, sid).PendingInputs, want) {
			t.Fatalf("checkpoint reappended/pending: %+v, %v; want %v", cp.Rewind, err, want)
		}
		for i, copied := range rows[1:] {
			before, err := event.Decode[event.Input](orig[i].Body)
			if err != nil {
				t.Fatal(err)
			}
			after, err := event.Decode[event.Input](copied.Body)
			if before.OriginalDeliveryID == "" {
				before.OriginalDeliveryID = before.DeliveryID
			}
			before.DeliveryID = fmt.Sprintf("rewound:%d:%s", request, before.DeliveryID)
			if err != nil || copied.Kind != event.KindInput || copied.Seq != want[i] || copied.Author != orig[i].Author ||
				copied.Actor != orig[i].Actor || !after.Wake || !reflect.DeepEqual(after, before) {
				t.Fatalf("copy %d: event=%+v body=%+v, %v, want %+v with actor %v", i, copied, after, err, before, orig[i].Actor)
			}
		}
	}
	assertCopies(3, 10, 8, []int64{11, 12, 13, 14, 15})
	actor := testOwner
	actor.Via = "relay"
	if seq, dup, err := l.AppendInput(ctx, sid, actor, input(t, reserved, true, "retry"), AppendOpts{}); seq != 11 || !dup || err != nil {
		t.Fatalf("permitted repeat of a log-created replacement: %d, %t, %v", seq, dup, err)
	}
	forgedRetry := mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: reserved, OriginalDeliveryID: "delivery-1",
	})
	appendDeniedAt(t, l, sid, actor, forgedRetry, 15, ErrWriter)
	if _, err := l.Write(ctx, sid, epoch, rewindCheckpoint(t, 1, 9, 15, nil)); !errors.Is(err, ErrWriter) {
		t.Fatalf("second checkpoint omitted the copies: %v", err)
	}
	mustWrite(t, l, sid, epoch, rewindCheckpoint(t, 1, 9, 15, []int64{11, 12, 13, 14, 15}))
	assertCopies(11, 16, 9, []int64{17, 18, 19, 20, 21})
	for i, child := range []uuid.UUID{kept, abandoned} {
		in := mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{Source: event.SourceChildEnd, DeliveryID: event.ChildEndDeliveryID(child)})
		if seq, dup, err := l.AppendInput(ctx, sid, event.SessionActor(child), in, AppendOpts{}); err != nil || !dup || seq != int64(i+6) {
			t.Fatalf("retry after rewinds for child %s: (%d,%t,%v)", child, seq, dup, err)
		}
	}
}

func TestConfirmRewound(t *testing.T) {
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_sessionlog")
	l, _ := openLogAt(t, dsn, time.Minute)
	sid := newSession(t, l)
	mustAppend(t, l, sid, input(t, "first", false, "first"), AppendOpts{})
	mustAppend(t, l, sid, requestRewind(t, 1, 1), AppendOpts{})
	if got, err := l.ConfirmRewound(ctx, sid, 2); got != 0 || err != nil {
		t.Fatalf("before checkpoint: %d, %v", got, err)
	}
	mustWrite(t, l, sid, acquire(t, l, sid, "driver"), rewindCheckpoint(t, 1, 2, 2, nil))
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	confirmDSN, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := confirmDSN.Query()
	q.Set("pool_max_conns", "1")
	confirmDSN.RawQuery = q.Encode()
	confirmPool, err := pg.Open(ctx, confirmDSN.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(confirmPool.Close)
	var waiter uint32
	if err := confirmPool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Observe(`select pg_backend_pid()`)).Scan(&waiter)
	}); err != nil {
		t.Fatal(err)
	}
	reader := &PG{pool: confirmPool}
	namespace, key := RewindAnswerKey(sid, 2)
	if !t.Run("single-key isolation", func(t *testing.T) {
		// PostgreSQL stores the same pair of 32-bit values for the packed bigint,
		// but in a separate advisory lock space.
		packed := (int64(namespace) << 32) | int64(uint32(key))
		if _, err := conn.Exec(ctx, `select pg_advisory_lock($1::bigint)`, packed); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := conn.Exec(ctx, `select pg_advisory_unlock($1::bigint)`, packed); err != nil {
				t.Error(err)
			}
		}()
		check, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if seq, err := reader.ConfirmRewound(check, sid, 2); seq != 3 || err != nil {
			t.Fatalf("single-key lock blocked rewind confirmation: got %d, %v", seq, err)
		}
	}) {
		return
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1::integer, $2::integer)`, namespace, key); err != nil {
		t.Fatal(err)
	}
	answer := make(chan error, 1)
	go func() {
		seq, err := reader.ConfirmRewound(ctx, sid, 2)
		if seq != 3 || err != nil {
			answer <- fmt.Errorf("after checkpoint: %d, %v; want 3", seq, err)
			return
		}
		answer <- nil
	}()
	testwait.Eventually(t, "confirmation's backend to wait on the answer lock", func() bool {
		select {
		case err := <-answer:
			t.Fatalf("confirmation returned while the lock was held: %v", err)
		default:
		}
		var waiting bool
		if err := conn.QueryRow(ctx, `select $1::integer = any(pg_blocking_pids($2))`,
			conn.PgConn().PID(), waiter).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	select {
	case err := <-answer:
		t.Fatalf("confirmation returned while the lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_unlock($1::integer, $2::integer)`, namespace, key); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-answer:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("confirmation did not pass the released lock")
	}
}

func TestCheckpointAt(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	for seq := int64(1); seq <= 90; seq++ {
		switch seq {
		case 2, 40:
			method, covers := event.MethodOpen, int64(0)
			if seq == 40 {
				method, covers = event.MethodSoft, 30
			}
			mustWrite(t, l, sid, epoch, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: method, CoversToSeq: covers}))
		case 88:
			mustAppend(t, l, sid, requestRewind(t, 20, 87), AppendOpts{})
		case 89:
			mustAppend(t, l, sid, mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "gap"}), AppendOpts{})
		case 90:
			mustWrite(t, l, sid, epoch, rewindCheckpoint(t, 20, 88, 88, nil))
		default:
			mustWrite(t, l, sid, epoch, mustEvent(t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{}))
		}
	}
	for _, tc := range []struct{ at, want int64 }{{1, 2}, {39, 2}, {60, 40}, {95, 90}} {
		if got, err := l.Checkpoint(ctx, sid, tc.at); err != nil || got == nil || got.Seq != tc.want {
			t.Fatalf("checkpoint at %d: %+v, %v; want %d", tc.at, got, err, tc.want)
		}
	}
	refs, err := l.Checkpoints(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		point int64
		gap   bool
	}{{35, false}, {88, false}, {89, true}, {90, false}} {
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			inGap, err := pointInRewindGap(ctx, tx, sid, tc.point)
			if err != nil {
				return err
			}
			pure := InRewindGap(refs, tc.point)
			if inGap != pure || inGap != tc.gap {
				return fmt.Errorf("gap at %d: database=%t pure=%t want=%t", tc.point, inGap, pure, tc.gap)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestLineSegments(t *testing.T) {
	refs := []CheckpointRef{
		{Seq: 2, Method: event.MethodOpen},
		{Seq: 40, CoversTo: 30, Method: event.MethodSoft},
		{Seq: 90, CoversTo: 88, Method: event.MethodRewind, RewindTo: 20},
		{Seq: 120, CoversTo: 119, Method: event.MethodRewind, RewindTo: 50},
	}
	line := LineSegments(refs, 95)
	want := []SeqRange{{1, 1}, {3, 20}, {89, 89}, {91, 95}}
	if !slices.Equal(line, want) || OnLine(line, 50) || !OnLine(LineSegments(refs, 120), 50) {
		t.Fatalf("line at 95 = %v, want %v; seq 50 must return only after the second rewind", line, want)
	}
	if got, ok := PrevOnLine(line, 89); !ok || got != 20 {
		t.Fatalf("previous at 89 = %d, %t, want 20", got, ok)
	}
	if InRewindGap(refs, 88) || !InRewindGap(refs, 89) || InRewindGap(refs, 90) {
		t.Fatal("only seq 89 is strictly inside the gap between 88 and 90")
	}
	if got := LineSegments([]CheckpointRef{{Seq: 301, CoversTo: 300, Method: event.MethodFork, ForkSeq: 300}}, 305); !slices.Equal(got, []SeqRange{{302, 305}}) {
		t.Fatalf("fork's own line = %v, want 302..305 (301 is its checkpoint)", got)
	}
	fork := []CheckpointRef{
		{Seq: 301, CoversTo: 300, Method: event.MethodFork, ForkSeq: 300},
		{Seq: 313, CoversTo: 311, Method: event.MethodRewind, RewindTo: 250},
	}
	if got := LineSegments(fork, 315); !slices.Equal(got, []SeqRange{{312, 312}, {314, 315}}) {
		t.Fatalf("rewound fork's own segments = %v", got)
	}
	if got := LineSegments(refs, 60); !slices.Equal(got, []SeqRange{{1, 1}, {3, 39}, {41, 60}}) {
		t.Fatalf("compaction must not remove covered events from the line: %v", got)
	}
	if got := LineSegments(refs[1:2], 20); !slices.Equal(got, []SeqRange{{1, 20}}) {
		t.Fatalf("a later first checkpoint must not remove the target event: %v, want 1..20", got)
	}
}

func TestLineReadsIndexOnly(t *testing.T) {
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_sessionlog")
	l, _ := openLogAt(t, dsn, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustAppend(t, l, sid, input(t, "first", false, "first"), AppendOpts{})
	items := []event.Item{event.Text(event.RoleUser, strings.Repeat("x", 1<<20))}
	cp := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: event.MethodSoft, WindowItems: items})
	for range 50 {
		mustWrite(t, l, sid, epoch, cp)
	}
	children := []uuid.UUID{uuid.New(), uuid.New()}
	mustAppend(t, l, sid, requestRewind(t, 1, 51), AppendOpts{})
	mustWrite(t, l, sid, epoch, rewindCheckpoint(t, 1, 52, 52, nil, children...))
	mustAppend(t, l, sid, input(t, "after", false, "after"), AppendOpts{})
	expected := []SeqRange{{1, 1}, {54, 54}}
	var trace rowWireCount
	pool, err := pg.Open(ctx, dsn, pg.WithTracer(&trace))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	reader := &PG{pool: pool}
	assertLine := func() {
		t.Helper()
		if got, err := reader.Line(ctx, sid, 54); err != nil || !slices.Equal(got, expected) {
			t.Fatalf("line = %v, %v; want %v", got, err, expected)
		}
		if got, err := reader.NewestRewind(ctx, sid); err != nil || got == nil || got.Seq != 53 || !slices.Equal(got.ClosedChildren, children) {
			t.Fatalf("newest rewind = %+v, %v", got, err)
		}
	}
	assertLine()
	before := trace
	trace = rowWireCount{}
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`update events set body = '{}' where session_id = $1 and kind = 'checkpoint'`, sid))
		if tag.RowsAffected() != 51 {
			return fmt.Errorf("expected 51 checkpoint updates, got %d", tag.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertLine()
	if trace != before || trace.rows != 52 || trace.bytes < trace.rows || trace.bytes >= len(cp.Body) {
		t.Fatalf("Line and NewestRewind read %+v before and %+v after erasing bodies; want 52 narrow rows unchanged", before, trace)
	}
	t.Logf("Line and NewestRewind received %d DataRow bytes across %d rows with 50 windows of %d bytes each", trace.bytes, trace.rows, len(cp.Body))
}

type rowWireCount struct{ bytes, rows int }

func (r *rowWireCount) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	conn.PgConn().Frontend().Trace(r, pgproto3.TracerOptions{SuppressTimestamps: true})
	return ctx
}

func (*rowWireCount) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	conn.PgConn().Frontend().Untrace()
}

func (r *rowWireCount) Write(line []byte) (int, error) {
	if rest, ok := bytes.CutPrefix(line, []byte("B\tDataRow\t")); ok {
		size, _, _ := bytes.Cut(rest, []byte("\t"))
		n, err := strconv.Atoi(string(size))
		if err != nil {
			return 0, err
		}
		r.rows++
		r.bytes += n
	}
	return len(line), nil
}

func TestOpenChildren(t *testing.T) {
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	parent := newSession(t, l)
	first := createAs(t, l, testOwner, SessionSpec{Parent: &parent, ParentSeq: 1})
	ended := createAs(t, l, testOwner, SessionSpec{Parent: &parent, ParentSeq: 2})
	second := createAs(t, l, testOwner, SessionSpec{Parent: &parent, ParentSeq: 3, Detached: true})
	legacy := createAs(t, l, testOwner, SessionSpec{Parent: &parent})
	mustEnd(t, l, ended)
	want := []ChildRef{{ID: first, ParentSeq: 1}, {ID: second, ParentSeq: 3, Detached: true}, {ID: legacy}}
	if got, err := l.OpenChildren(ctx, parent); err != nil || !slices.Equal(got, want) {
		t.Fatalf("open children: %v, %v; want %v", got, err, want)
	}
}

func TestMigrationKeepsUnfinished(t *testing.T) {
	ctx := testwait.Context(t)
	l := openActorLog(t, nil)
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(m migration) bool { return strings.HasSuffix(m.name, "_fork_rewind.up.sql") })
	if i < 0 {
		t.Fatal("no fork/rewind migration")
	}
	if _, err := l.migrate(ctx, all[:i]); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(ctx, pg.Write(`insert into sessions (id,root_id,depth,agent,agent_digest,owner,ancestors,head_seq,checkpoint_seq,pending_inputs,pending_wake)
			values ($1,$1,0,'agent','','person:test-owner@example.com','{}',2,2,'{1}','{1}')`, id)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, pg.Write(`insert into events (session_id,seq,kind,author,actor,epoch,body) values
			($1,1,'input','gateway','person:test-owner@example.com',0,'{"delivery_id":"wake","wake":true}'),
			($1,2,'checkpoint','driver',null,1,'{"method":"open","covers_to_seq":0}')`, id))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !unfinished(t, l, id) {
		t.Fatal("migration fixture must start unfinished")
	}
	if _, err := l.migrate(ctx, all[i:]); err != nil {
		t.Fatal(err)
	}
	if !unfinished(t, l, id) {
		t.Fatal("migration lost pending wake work")
	}
	refs, err := l.Checkpoints(ctx, id)
	if err != nil || len(refs) != 1 || refs[0].Seq != 2 || refs[0].Method != event.MethodOpen {
		t.Fatalf("backfilled refs: %+v, %v", refs, err)
	}
}
