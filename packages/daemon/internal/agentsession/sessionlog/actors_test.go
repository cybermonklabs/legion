package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func openActorLog(t *testing.T, operators []string) *PG {
	t.Helper()
	l, err := Open(testwait.Context(t), testdb.Database(t, "legion_sessionlog"), Config{
		Operators: operators,
		Log:       slog.New(slog.NewTextHandler(new(testlog.Buffer), nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

func migratedActorLog(t *testing.T, operators ...string) *PG {
	t.Helper()
	l := openActorLog(t, operators)
	if _, err := l.Migrate(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return l
}

func createAs(t *testing.T, l *PG, actor event.Actor, spec SessionSpec) uuid.UUID {
	t.Helper()
	sid, err := l.Create(testwait.Context(t), actor, spec)
	if err != nil {
		t.Fatalf("create as %s: %v", actor, err)
	}
	return sid
}

func actorHead(t *testing.T, l *PG, sid uuid.UUID) Head {
	t.Helper()
	snap, err := l.Load(testwait.Context(t), sid)
	if err != nil {
		t.Fatal(err)
	}
	return snap.Head
}

func mustEnd(t *testing.T, l *PG, sid uuid.UUID) {
	t.Helper()
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
}

func TestCannotCreateUnderEndedParent(t *testing.T) {
	l := migratedActorLog(t)
	parent := createAs(t, l, event.Person("owner@example.com"), SessionSpec{})
	mustEnd(t, l, parent)
	_, err := l.Create(t.Context(), event.SessionActor(parent), SessionSpec{Parent: &parent, Key: "late"})
	if !errors.Is(err, ErrEnded) {
		t.Fatalf("create child under ended parent: %v; want ErrEnded", err)
	}
	children, err := l.Children(t.Context(), parent)
	if err != nil || len(children) != 0 {
		t.Fatalf("children after refused Create: %v, %v; want none", children, err)
	}
}

func TestRootSharesChildCapacityAcrossConcurrentParents(t *testing.T) {
	l := migratedActorLog(t)
	l.maxActiveDescendants = 6
	ctx := testwait.Context(t)
	owner := event.Person("owner@example.com")
	root := createAs(t, l, owner, SessionSpec{})
	other := createAs(t, l, owner, SessionSpec{})
	left := createAs(t, l, owner, SessionSpec{Parent: &root, Key: "left"})
	right := createAs(t, l, owner, SessionSpec{Parent: &root, Key: "right", Detached: true})

	parents := []uuid.UUID{left, right}
	epochs := []int64{acquire(t, l, left, "left-driver"), acquire(t, l, right, "right-driver")}
	for j, parent := range parents {
		mustWrite(t, l, parent, epochs[j], mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	}
	type result struct {
		id, parent uuid.UUID
		err        error
	}
	const tries = 16
	start, results := make(chan struct{}), make(chan result, tries)
	for i := range tries {
		go func() {
			<-start
			j := i % len(parents)
			id, err := l.CreateTaskChild(ctx, SessionSpec{Parent: &parents[j], Key: fmt.Sprint(i), Detached: i%2 == 0}, epochs[j], "work")
			results <- result{id, parents[j], err}
		}()
	}
	close(start)
	var admitted []result
	denied := 0
	for range tries {
		r := <-results
		switch {
		case r.err == nil:
			admitted = append(admitted, r)
		case strings.Contains(r.err.Error(), "active descendant limit"):
			denied++
		default:
			t.Fatalf("unexpected child creation failure: %v", r.err)
		}
	}
	if len(admitted) != 4 || denied != 12 {
		t.Fatalf("admitted %d grandchildren, denied %d; want four slots left in the shared six-child budget", len(admitted), denied)
	}
	if id, err := l.Create(ctx, owner, SessionSpec{Parent: &root, Key: "left"}); err != nil || id != left {
		t.Fatalf("replaying a creation with a full budget = %s, %v; want %s", id, err, left)
	}
	createAs(t, l, owner, SessionSpec{Parent: &other, Key: "different-root"})
	endAndPublish(t, l, admitted[0].id, admitted[0].parent)
	createAs(t, l, owner, SessionSpec{Parent: &root, Key: "freed-slot"})
}

func endAndPublish(t *testing.T, l *PG, sid, parent uuid.UUID) {
	t.Helper()
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindChildEndPublished, event.AuthorDriver,
		event.ChildEndPublished{Parent: parent, DeliveryID: event.ChildEndDeliveryID(sid)}))
}

// TestCapacityCountsDescendantsWithWork: a descendant holds a slot of its root's budget while it
// has work, not while it is merely open. Four idle children leave room for a fifth; four children
// with running turns fill the budget, a retry of an admitted child's key still succeeds, an ended
// child holds its slot until its end is delivered, and then frees it.
func TestCapacityCountsDescendantsWithWork(t *testing.T) {
	l := migratedActorLog(t)
	l.maxActiveDescendants = 4
	owner := event.Person("owner@example.com")
	root := createAs(t, l, owner, SessionSpec{})
	children := make([]uuid.UUID, 4)
	epochs := make([]int64, len(children))
	for i := range children {
		children[i] = createAs(t, l, owner, SessionSpec{Parent: &root, Key: fmt.Sprintf("child-%d", i)})
		epochs[i] = acquire(t, l, children[i], "driver")
		mustWrite(t, l, children[i], epochs[i],
			mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
			mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeDone}))
	}
	ctx := testwait.Context(t)
	if _, err := l.Create(ctx, owner, SessionSpec{Parent: &root, Key: "beside-idle"}); err != nil {
		t.Fatalf("creating a fifth child beside four idle ones: %v; an idle child must hold no slot", err)
	}
	for i, child := range children {
		mustWrite(t, l, child, epochs[i], mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 2}))
	}
	full := func(what string) {
		t.Helper()
		_, err := l.Create(ctx, owner, SessionSpec{Parent: &root, Key: "beside-busy"})
		if !errors.Is(err, ErrForbidden) || err == nil ||
			!strings.Contains(err.Error(), "active descendant limit 4: 4 descendants have work") {
			t.Fatalf("creating a child %s: %v; want the limit's refusal naming 4 descendants with work", what, err)
		}
	}
	full("beside four children with running turns")
	if id, err := l.Create(ctx, owner, SessionSpec{Parent: &root, Key: "child-0"}); err != nil || id != children[0] {
		t.Fatalf("retrying an admitted child's create key at capacity = %s, %v; want %s", id, err, children[0])
	}
	mustWrite(t, l, children[0], epochs[0],
		mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 2, Code: event.CodeDone}),
		mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
	full("while an ended child's end is not yet delivered")
	mustWrite(t, l, children[0], epochs[0], mustEvent(t, event.KindChildEndPublished, event.AuthorDriver,
		event.ChildEndPublished{Parent: root, DeliveryID: event.ChildEndDeliveryID(children[0])}))
	if _, err := l.Create(ctx, owner, SessionSpec{Parent: &root, Key: "beside-busy"}); err != nil {
		t.Fatalf("creating a child once an ended child's end was delivered: %v; want its slot free", err)
	}
}

// TestWakeTakesASlotLikeACreation: waking an idle descendant takes a slot of its root's budget,
// under the same lock and count as creating one, and a child's end passes its slot to its parent
// only when the tree has room without it.
func TestWakeTakesASlotLikeACreation(t *testing.T) {
	l := migratedActorLog(t)
	l.maxActiveDescendants = 2
	owner := event.Person("owner@example.com")
	ctx := testwait.Context(t)
	root := createAs(t, l, owner, SessionSpec{})
	busy := createAs(t, l, owner, SessionSpec{Parent: &root, Key: "busy"})
	idle := []uuid.UUID{createAs(t, l, owner, SessionSpec{Parent: &root, Key: "idle-0"}),
		createAs(t, l, owner, SessionSpec{Parent: &root, Key: "idle-1"})}
	busyEpoch := acquire(t, l, busy, "driver")
	mustWrite(t, l, busy, busyEpoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	grandchild := createAs(t, l, owner, SessionSpec{Parent: &busy, Key: "leaf"})
	leaves := []uuid.UUID{createAs(t, l, owner, SessionSpec{Parent: &idle[0], Key: "leaf"}),
		createAs(t, l, owner, SessionSpec{Parent: &idle[1], Key: "leaf"})}
	full := func(sid uuid.UUID, actor event.Actor, in event.Event, what string) {
		t.Helper()
		_, _, err := l.AppendInput(ctx, sid, actor, in, AppendOpts{})
		if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "active descendant limit 2: 2 descendants have work") {
			t.Fatalf("%s: %v; want the limit's refusal", what, err)
		}
	}
	childEnd := func(child uuid.UUID) event.Event {
		return mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{
			DeliveryID: event.ChildEndDeliveryID(child), Source: event.SourceChildEnd, Wake: true,
			Items: []event.Item{event.Text(event.RoleUser, "the child ended")},
		})
	}
	end := func(sid uuid.UUID) int64 {
		t.Helper()
		epoch := acquire(t, l, sid, "driver")
		mustWrite(t, l, sid, epoch, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
		return epoch
	}
	waking := func(sid uuid.UUID) bool { return len(actorHead(t, l, sid).PendingInputs) > 0 }

	start, results := make(chan struct{}), make(chan error, len(idle))
	for i, sid := range idle {
		go func() {
			<-start
			_, _, err := l.AppendInput(ctx, sid, owner, input(t, fmt.Sprintf("wake-%d", i), true, "go"), AppendOpts{})
			results <- err
		}()
	}
	close(start)
	var admitted, refused int
	for range idle {
		switch err := <-results; {
		case err == nil:
			admitted++
		case errors.Is(err, ErrForbidden) && strings.Contains(err.Error(), "active descendant limit 2: 2 descendants have work"):
			refused++
		default:
			t.Fatalf("waking an idle child: %v", err)
		}
	}
	if admitted != 1 || refused != 1 {
		t.Fatalf("two idle children woken for the last slot: %d admitted, %d refused; want one each", admitted, refused)
	}
	loser, loserLeaf := idle[1], leaves[1]
	if waking(idle[1]) {
		loser, loserLeaf = idle[0], leaves[0]
	}
	if waking(loser) {
		t.Fatal("both idle children hold a waking input after one was refused")
	}
	for _, actor := range []event.Actor{owner, event.SessionActor(loserLeaf)} {
		if _, _, err := l.AppendInput(ctx, loser, actor, childEnd(loserLeaf), AppendOpts{}); !errors.Is(err, ErrWriter) {
			t.Fatalf("forged child-end input was not rejected before capacity admission: %v", err)
		}
	}
	if _, _, err := l.AppendInput(ctx, loser, owner, input(t, "quiet", false, "later"), AppendOpts{}); err != nil {
		t.Fatalf("a quiet input to an idle child in a full tree: %v; it takes no slot", err)
	}

	mustWrite(t, l, busy, busyEpoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeDone}))
	if _, _, err := l.AppendInput(ctx, grandchild, owner, input(t, "task", true, "go"), AppendOpts{}); err != nil {
		t.Fatalf("waking a grandchild once the busy child's turn ended: %v; want the freed slot", err)
	}
	full(loser, owner, input(t, "again", true, "go"), "waking a child while a grandchild holds the freed slot")
	grandchildEpoch := end(grandchild)
	if _, _, err := l.AppendInput(ctx, busy, event.SessionActor(grandchild), childEnd(grandchild), AppendOpts{}); err != nil {
		t.Fatalf("a child's end delivered to its idle parent: %v", err)
	}
	if !waking(busy) {
		t.Fatal("an ending child's end did not wake its parent although the tree has room without the child")
	}
	mustWrite(t, l, grandchild, grandchildEpoch, mustEvent(t, event.KindChildEndPublished, event.AuthorDriver,
		event.ChildEndPublished{Parent: busy, DeliveryID: event.ChildEndDeliveryID(grandchild)}))
	full(loser, owner, input(t, "again", true, "go"), "waking a child after a grandchild passed its slot to its parent")

	end(loserLeaf)
	if _, _, err := l.AppendInput(ctx, loser, event.SessionActor(loserLeaf), childEnd(loserLeaf), AppendOpts{}); err != nil {
		t.Fatalf("a child's end delivered to its idle parent in a full tree: %v; it is kept, without waking the parent", err)
	}
	if waking(loser) {
		t.Fatal("a child's end woke its parent in a tree that is full without the child")
	}
}

func TestTaskChildAndFirstInputCommitTogetherUnderParentsLease(t *testing.T) {
	l := migratedActorLog(t)
	ctx := testwait.Context(t)
	parent := createAs(t, l, event.Person("owner@example.com"), SessionSpec{})
	epoch := acquire(t, l, parent, "driver")
	spec := SessionSpec{Parent: &parent, Key: "task-call"}
	if _, err := l.CreateTaskChild(ctx, spec, epoch-1, "first task"); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale task creation returned %v; want ErrFenced", err)
	}
	installTrigger := func(sql string) {
		t.Helper()
		if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write(sql))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	installTrigger(`create function refuse_task_input() returns trigger language plpgsql as
		$$ begin raise exception 'test blocked the child input'; end $$`)
	installTrigger(`create trigger refuse_task_input before insert on events for each row
		when (new.kind = 'input') execute function refuse_task_input()`)
	if _, err := l.CreateTaskChild(ctx, spec, epoch, "first task"); err == nil || !strings.Contains(err.Error(), "test blocked the child input") {
		t.Fatalf("creation with input trigger returned %v; want trigger failure", err)
	}
	if children, err := l.Children(ctx, parent); err != nil || len(children) != 0 {
		t.Fatalf("failed creation leaked a child: %v, %v", children, err)
	}
	installTrigger(`drop trigger refuse_task_input on events`)
	child, err := l.CreateTaskChild(ctx, spec, epoch, "first task")
	if err != nil {
		t.Fatal(err)
	}
	same, err := l.CreateTaskChild(ctx, spec, epoch, "do not replace the task")
	if err != nil || same != child {
		t.Fatalf("repeat returned %v, %v; want %v", same, err, child)
	}
	evs, err := l.Range(ctx, child, 1, 2)
	if err != nil || len(evs) != 1 || evs[0].Actor != event.SessionActor(parent) {
		t.Fatalf("child events %v, %v; want one input from its parent", evs, err)
	}
	in, err := event.Decode[event.Input](evs[0].Body)
	if err != nil || !in.Wake || in.Source != event.SourceParent || in.Items[0].Content[0].Text != "first task" {
		t.Fatalf("child task %+v, %v; want the first wake input unchanged", in, err)
	}
}

func TestForkTaskChildCommitsOpeningAndWakeTogether(t *testing.T) {
	l := migratedActorLog(t)
	ctx := testwait.Context(t)
	parent := newForkSource(t, l)
	point, _ := mustAppend(t, l, parent, input(t, "source", false, "source"), AppendOpts{})
	epoch := acquire(t, l, parent, "driver")
	id := uuid.New()
	spec := SessionSpec{Parent: &parent, ParentSeq: point, Key: "fork-task", Fork: &ForkPoint{Session: parent, Seq: point}}
	open := forkOpen(t, parent, point)
	if _, err := l.CreateForkTaskChild(ctx, id, spec, open, epoch-1, "start work"); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale fork task: got %v, want ErrFenced", err)
	}
	exec := func(sql string) {
		t.Helper()
		if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write(sql))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create function refuse_fork_task_input() returns trigger language plpgsql as $$
		begin
			if exists (select 1 from checkpoint_index where session_id = new.session_id) then
				raise exception 'test blocked wake after indexed opening';
			end if;
			raise exception 'test found no indexed opening before wake';
		end $$`)
	exec(`create trigger refuse_fork_task_input before insert on events for each row
		when (new.kind = 'input') execute function refuse_fork_task_input()`)
	if _, err := l.CreateForkTaskChild(ctx, id, spec, open, epoch, "start work"); err == nil || !strings.Contains(err.Error(), "test blocked wake after indexed opening") {
		t.Fatalf("fork task with input trigger: got %v, want refusal after indexed opening", err)
	}
	if _, err := l.Head(ctx, id); !errors.Is(err, ErrNoSession) {
		t.Fatalf("failed fork task left a session: got %v, want ErrNoSession", err)
	}
	exec(`drop trigger refuse_fork_task_input on events`)
	for _, task := range []string{"start work", "not a replacement"} {
		if child, err := l.CreateForkTaskChild(ctx, id, spec, open, epoch, task); child != id || err != nil {
			t.Fatalf("fork task %q: got %v, %v, want %v", task, child, err, id)
		}
	}
	h := forkHead(t, l, id)
	if h.CheckpointSeq != point+1 || h.HeadSeq != point+2 || len(h.PendingInputs) != 1 || h.PendingInputs[0] != point+2 {
		t.Fatalf("fork task head: checkpoint %d, head %d, pending %v", h.CheckpointSeq, h.HeadSeq, h.PendingInputs)
	}
	child, err := l.TaskChild(ctx, parent, spec.Key)
	if err != nil || child.ID != id || !child.Fork || !child.Delivered {
		t.Fatalf("task lookup: got %+v, %v, want delivered fork %s", child, err, id)
	}
}

func TestActorTable(t *testing.T) {
	t.Parallel()
	operators := []string{"op@example.com"}
	l := migratedActorLog(t, operators...)
	operators[0] = "stranger@example.com"
	ctx := testwait.Context(t)
	owner, op, stranger := event.Person("owner@example.com"), event.Person("op@example.com"), event.Person("stranger@example.com")
	r := createAs(t, l, owner, SessionSpec{})
	c := createAs(t, l, event.SessionActor(r), SessionSpec{Parent: &r})
	g := createAs(t, l, event.SessionActor(c), SessionSpec{Parent: &c})
	p := createAs(t, l, event.Person("other@example.com"), SessionSpec{})

	for i, row := range []struct {
		name, relation string
		sid            uuid.UUID
		actor          event.Actor
		allow          [6]bool
	}{
		{"owner on root", "owner", r, owner, [6]bool{true, true, true, true, true, true}},
		{"owner on child", "owner", c, owner, [6]bool{true, true, true, true, true, true}},
		{"owner on grandchild", "owner", g, owner, [6]bool{true, true, true, true, true, true}},
		{"operator on root", "operator", r, op, [6]bool{true, true, true, true, true, true}},
		{"operator on grandchild", "operator", g, op, [6]bool{true, true, true, true, true, true}},
		{"root on grandchild", "ancestor", g, event.SessionActor(r), [6]bool{true, true, true, true, false, false}},
		{"parent on grandchild", "ancestor", g, event.SessionActor(c), [6]bool{true, true, true, true, false, false}},
		{"grandchild on self", "self", g, event.SessionActor(g), [6]bool{true, true, false, false, true, false}},
		{"a peer", "other", c, event.SessionActor(p), [6]bool{true, true, false, false, false, false}},
		{"grandchild on root", "other", r, event.SessionActor(g), [6]bool{true, true, false, false, false, false}},
		{"service on root", "other", r, event.Service("dispatch"), [6]bool{true, true, false, false, false, false}},
		{"stranger on root", "none", r, stranger, [6]bool{false, false, false, false, false, false}},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := fmt.Sprintf("table-%d-", i)
			ws := &event.WorkspaceRef{ExecutorID: "E1", Dir: "/w/" + row.sid.String()}
			for j, cell := range []struct {
				name, action string
				ev           event.Event
			}{
				{"wake input", "message", input(t, id+"wake", true, "wake")},
				{"quiet input", "message", input(t, id+"quiet", false, "quiet")},
				{"cancel", "cancel", mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: id + "cancel"})},
				{"close", "close", mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: id + "close"})},
				{"compact", "compact", mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: id + "compact"})},
				{"workspace", "workspace", mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{DeliveryID: id + "ws", Workspace: ws, Reason: event.WorkspacePause})},
			} {
				t.Run(cell.name, func(t *testing.T) {
					before := actorHead(t, l, row.sid).HeadSeq
					seq, dup, err := l.AppendInput(ctx, row.sid, row.actor, cell.ev, AppendOpts{})
					after := actorHead(t, l, row.sid).HeadSeq
					if row.allow[j] {
						if err != nil || dup || seq != before+1 || after != seq {
							t.Fatalf("%s may %s: got (%d, %t, %v), head %d -> %d", row.name, cell.action, seq, dup, err, before, after)
						}
						return
					}
					if !errors.Is(err, ErrForbidden) || seq != 0 || dup || after != before {
						t.Fatalf("%s may not %s: got (%d, %t, %v), head %d -> %d; want ErrForbidden without an append", row.name, cell.action, seq, dup, err, before, after)
					}
					if detail := err.Error(); !strings.Contains(detail, row.actor.String()) || !strings.Contains(detail, row.relation+" to session ") || !strings.Contains(detail, "may not "+cell.action) {
						t.Fatalf("refusal does not name actor, relation and action: %s", detail)
					}
				})
			}
		})
	}

	rewindRoot := createAs(t, l, owner, SessionSpec{})
	if _, _, err := l.AppendInput(ctx, rewindRoot, owner, input(t, "rewind-base", false, "base"), AppendOpts{}); err != nil {
		t.Fatal(err)
	}

	for _, row := range []struct {
		name  string
		sid   uuid.UUID
		actor event.Actor
		want  error
	}{
		{"owner rewind", rewindRoot, owner, nil},
		{"operator rewind", rewindRoot, op, nil},
		{"ancestor rewind", g, event.SessionActor(r), ErrForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			head := actorHead(t, l, row.sid).HeadSeq
			req := requestRewind(t, 1, head)
			if row.want != nil {
				appendDeniedAt(t, l, row.sid, row.actor, req, head, row.want)
				return
			}
			seq, dup, err := l.AppendInput(ctx, row.sid, row.actor, req, AppendOpts{})
			if err != nil || dup || seq != head+1 || actorHead(t, l, row.sid).HeadSeq != seq {
				t.Fatalf("rewind by %s: got (%d, %t, %v), want append at %d", row.actor, seq, dup, err, head+1)
			}
		})
	}

	for _, actor := range []event.Actor{event.SessionActor(c), owner, op} {
		sid := createAs(t, l, actor, SessionSpec{Parent: &c})
		h := actorHead(t, l, sid)
		if h.Owner != owner || !slices.Equal(h.Ancestors, []uuid.UUID{r, c}) {
			t.Fatalf("child created by %s: owner %v, ancestors %v; want %v, [%s %s]", actor, h.Owner, h.Ancestors, owner, r, c)
		}
	}
	for _, actor := range []event.Actor{event.SessionActor(r), stranger} {
		if _, err := l.Create(ctx, actor, SessionSpec{Parent: &c}); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s creating a child of %s: %v; want ErrForbidden", actor, c, err)
		}
	}
	missing := uuid.New()
	if _, err := l.Create(ctx, owner, SessionSpec{Parent: &missing}); !errors.Is(err, ErrNoSession) {
		t.Fatalf("create with a missing parent: %v; want ErrNoSession", err)
	}
	for _, sid := range []uuid.UUID{r, c, g} {
		for _, actor := range []event.Actor{owner, op} {
			if err := l.Permit(ctx, sid, actor, access.Read); err != nil {
				t.Fatalf("%s may read %s: %v", actor, sid, err)
			}
		}
	}
	for _, row := range []struct {
		sid   uuid.UUID
		actor event.Actor
	}{
		{g, event.SessionActor(r)}, {g, event.SessionActor(g)}, {r, event.Service("dispatch")}, {r, stranger},
	} {
		if err := l.Permit(ctx, row.sid, row.actor, access.Read); !errors.Is(err, ErrForbidden) {
			t.Fatalf("%s reading %s: %v; want ErrForbidden", row.actor, row.sid, err)
		}
	}
	if err := l.Permit(ctx, missing, owner, access.Read); !errors.Is(err, ErrNoSession) {
		t.Fatalf("read of a missing session: %v; want ErrNoSession", err)
	}
}

func TestForbiddenBeforeDuplicate(t *testing.T) {
	t.Parallel()
	l := migratedActorLog(t)
	ctx := testwait.Context(t)
	owner, stranger := event.Person("owner@example.com"), event.Person("stranger@example.com")
	r := createAs(t, l, owner, SessionSpec{})
	in := input(t, "d1", true, "hi")
	first, dup, err := l.AppendInput(ctx, r, owner, in, AppendOpts{})
	if err != nil || dup || first != 1 {
		t.Fatalf("first append: (%d, %t, %v); want (1, false, nil)", first, dup, err)
	}
	cancel := mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "d1"})
	if seq, dup, err := l.AppendInput(ctx, r, stranger, cancel, AppendOpts{}); !errors.Is(err, ErrForbidden) || seq != 0 || dup {
		t.Fatalf("stranger's duplicate: (%d, %t, %v); want ErrForbidden, not a duplicate", seq, dup, err)
	}
	if seq, dup, err := l.AppendInput(ctx, r, event.Service("dispatch"), in, AppendOpts{}); !errors.Is(err, ErrDeliveryTaken) || seq != 0 || dup {
		t.Fatalf("service's duplicate: (%d, %t, %v); want ErrDeliveryTaken, not a duplicate", seq, dup, err)
	}
	if seq, dup, err := l.AppendInput(ctx, r, owner, in, AppendOpts{}); err != nil || seq != first || !dup {
		t.Fatalf("owner's duplicate: (%d, %t, %v); want (%d, true, nil)", seq, dup, err, first)
	}
	relayed := event.Actor{Kind: event.ActorPerson, ID: "owner@example.com", Via: "dispatch"}
	if seq, dup, err := l.AppendInput(ctx, r, relayed, in, AppendOpts{}); !errors.Is(err, ErrDeliveryTaken) || seq != 0 || dup {
		t.Fatalf("relayed duplicate: (%d, %t, %v); want ErrDeliveryTaken, not a duplicate", seq, dup, err)
	}
	mustEnd(t, l, r)
	if _, _, err := l.AppendInput(ctx, r, stranger, input(t, "d2", false, "hi"), AppendOpts{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger messaging an ended session: %v; want ErrForbidden", err)
	}
	if _, _, err := l.AppendInput(ctx, r, owner, input(t, "d2", false, "hi"), AppendOpts{}); !errors.Is(err, ErrEnded) {
		t.Fatalf("owner messaging an ended session: %v; want ErrEnded", err)
	}
}

func TestActorRecorded(t *testing.T) {
	t.Parallel()
	l := migratedActorLog(t, "op@example.com")
	ctx := testwait.Context(t)
	owner := event.Person("owner@example.com")
	actor := event.Actor{Kind: event.ActorPerson, ID: "op@example.com", Via: "dispatch"}
	r := createAs(t, l, owner, SessionSpec{})
	in := input(t, "d1", true, "hi")
	first, _, err := l.AppendInput(ctx, r, actor, in, AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	epoch := acquire(t, l, r, "driver")
	turn := mustWrite(t, l, r, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1, InputSeqs: []int64{first}}))[0]
	evs, err := l.Range(ctx, r, first, turn)
	if err != nil || len(evs) != 2 || evs[0].Actor != actor || evs[1].Actor != (event.Actor{}) {
		t.Fatalf("Range: %+v, %v; want actor %+v on input and no actor on turn start", evs, err, actor)
	}
	var stored, via *string
	err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select actor, actor_via from events where session_id = $1 and seq = $2`, r, first)).Scan(&stored, &via)
	})
	if err != nil || stored == nil || *stored != "person:op@example.com" || via == nil || *via != "dispatch" {
		t.Fatalf("storage of the input actor: %v, %v, %v; want person:op@example.com via dispatch", stored, via, err)
	}
	err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select actor, actor_via from events where session_id = $1 and seq = $2`, r, turn)).Scan(&stored, &via)
	})
	if err != nil || stored != nil || via != nil {
		t.Fatalf("storage of the turn's actor: %v, %v, %v; want nulls", stored, via, err)
	}
	for _, invalid := range []event.Actor{
		{}, event.Person("Owner@example.com"), event.Person("owner"), {Kind: event.ActorService, ID: "daemon", Via: "dispatch"},
	} {
		if _, _, err := l.AppendInput(ctx, r, invalid, in, AppendOpts{}); !errors.Is(err, ErrWriter) {
			t.Fatalf("append as %+v: %v; want ErrWriter", invalid, err)
		}
	}
	in.Actor = owner
	if _, _, err := l.AppendInput(ctx, r, owner, in, AppendOpts{}); !errors.Is(err, ErrWriter) {
		t.Fatalf("append with a caller-supplied event actor: %v; want ErrWriter", err)
	}
	if _, err := l.Create(ctx, event.Actor{}, SessionSpec{}); !errors.Is(err, ErrWriter) {
		t.Fatalf("create as the zero actor: %v; want ErrWriter", err)
	}
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into events (session_id, seq, kind, author, epoch, body, actor, actor_via)
			values ($1, $2, 'turn_started', 'driver', 1, '{}', null, 'dispatch')`, r, turn+1))
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "events_actor" || pgErr.Code != "23514" {
		t.Fatalf("raw insert with a via and no actor: %v; want the events_actor check to refuse", err)
	}
}

func TestInputStoresItsActor(t *testing.T) {
	t.Parallel()
	l := migratedActorLog(t)
	owner := event.Person("owner@example.com")
	root := createAs(t, l, owner, SessionSpec{})
	child := createAs(t, l, event.SessionActor(root), SessionSpec{Parent: &root})
	for _, tc := range []struct {
		actor event.Actor
		sid   uuid.UUID
	}{
		{event.Actor{Kind: event.ActorPerson, ID: owner.ID, Via: "dispatch"}, root},
		{event.SessionActor(root), child},
		{event.Service("dispatch"), root},
	} {
		t.Run(string(tc.actor.Kind), func(t *testing.T) {
			ctx := testwait.Context(t)
			seq, dup, err := l.AppendInput(ctx, tc.sid, tc.actor, input(t, "actor-"+string(tc.actor.Kind), false, "hi"), AppendOpts{})
			if err != nil || dup {
				t.Fatalf("append as %s: duplicate %t, error %v", tc.actor, dup, err)
			}
			evs, err := l.Range(ctx, tc.sid, seq, seq)
			if err != nil || len(evs) != 1 || evs[0].Actor != tc.actor {
				t.Fatalf("stored actor differs for %s: got %+v (%v), want %+v", tc.actor.Kind, evs, err, tc.actor)
			}
		})
	}
}

type actorWriteTrace struct {
	next  int
	open  map[uint32]int
	reads []int
	write int
}

func (tr *actorWriteTrace) TraceQueryStart(ctx context.Context, c *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	pid := c.PgConn().PID()
	sql := strings.ToLower(q.SQL)
	switch {
	case strings.HasPrefix(sql, "begin"):
		tr.next++
		tr.open[pid] = tr.next
	case sql == "commit" || sql == "rollback":
		delete(tr.open, pid)
	case (strings.HasPrefix(sql, "select") || strings.HasPrefix(sql, "with")) && strings.Contains(sql, "owner") && strings.Contains(sql, "ancestors"):
		tr.reads = append(tr.reads, tr.open[pid])
	case strings.HasPrefix(sql, "insert into events"):
		tr.write = tr.open[pid]
	}
	return ctx
}

func (*actorWriteTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *actorWriteTrace) TraceBatchStart(ctx context.Context, c *pgx.Conn, b pgx.TraceBatchStartData) context.Context {
	for _, query := range b.Batch.QueuedQueries {
		tr.TraceQueryStart(ctx, c, pgx.TraceQueryStartData{SQL: query.SQL})
	}
	return ctx
}

func (*actorWriteTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*actorWriteTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func TestActorCheckInTheWriteTransaction(t *testing.T) {
	t.Parallel()
	l := migratedActorLog(t)
	owner := event.Person("owner@example.com")
	sid := createAs(t, l, owner, SessionSpec{})
	ctx := testwait.Context(t)
	trace := &actorWriteTrace{open: make(map[uint32]int)}
	cfg := l.pool.Config()
	cfg.ConnConfig.Tracer = trace
	raw, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	writer := &PG{pool: pg.Wrap(raw)}
	t.Cleanup(writer.Close)

	if _, dup, err := writer.AppendInput(ctx, sid, owner, input(t, "before", false, "before revoke"), AppendOpts{}); err != nil || dup {
		t.Fatalf("append with grant: duplicate %t, error %v", dup, err)
	}
	if trace.write == 0 || len(trace.reads) != 1 || trace.reads[0] != trace.write {
		t.Errorf("authorization ran outside the write transaction: reads %v, append %d", trace.reads, trace.write)
	}

	revoked := make(chan int32, 1)
	commit := make(chan struct{})
	release := sync.OnceFunc(func() { close(commit) })
	defer release()
	revokeDone := make(chan error, 1)
	go func() {
		revokeDone <- l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			var pid int32
			err := tx.QueryRow(ctx, pg.Write(`update sessions set owner = $2 where id = $1 returning pg_backend_pid()`,
				sid, "person:successor@example.com")).Scan(&pid)
			if err != nil {
				return err
			}
			revoked <- pid
			select {
			case <-commit:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	var holder int32
	select {
	case holder = <-revoked:
	case err := <-revokeDone:
		t.Fatalf("revoke owner grant: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := l.Permit(ctx, sid, owner, access.Close); err != nil {
		t.Fatalf("precheck must see the old grant before the revoke commits: %v", err)
	}
	done := make(chan error, 1)
	in := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "after"})
	go func() {
		_, _, err := writer.AppendInput(ctx, sid, owner, in, AppendOpts{})
		done <- err
	}()
	testwait.Eventually(t, "the input write to wait behind the owner change", func() bool {
		select {
		case err := <-done:
			t.Fatalf("input answered before the owner change committed: %v", err)
		default:
		}
		var blocked bool
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Observe(`select exists (
				select from pg_stat_activity where datname = current_database()
				  and $1 = any(pg_blocking_pids(pid))
				  and query like '%for no key update%')`, holder)).Scan(&blocked)
		})
		if err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	release()
	if err := testwait.Receive(t, "the owner change to commit", revokeDone); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the input write to answer", done); !errors.Is(err, ErrForbidden) {
		t.Errorf("authorization ran outside the write transaction: revoked owner append answered %v, want ErrForbidden", err)
	}
	if seq := actorHead(t, l, sid).HeadSeq; seq != 1 {
		t.Errorf("the revoked owner's input advanced the head to %d, want 1", seq)
	}
}

func TestRootKeyPerOwner(t *testing.T) {
	t.Parallel()
	l := migratedActorLog(t)
	a, b := event.Person("a@example.com"), event.Person("b@example.com")
	spec := SessionSpec{Key: "k"}
	first := createAs(t, l, a, spec)
	if again := createAs(t, l, a, spec); again != first {
		t.Fatalf("same owner's key created %s; want %s", again, first)
	}
	if second := createAs(t, l, b, spec); second == first {
		t.Fatalf("different owner's key returned %s; want a new session", first)
	}
	if again := createAs(t, l, a, spec); again != first {
		t.Fatalf("same owner's key after another owner used it returned %s; want %s", again, first)
	}
}

func TestWorkspaceOfAnotherOwner(t *testing.T) {
	t.Parallel()
	l := migratedActorLog(t, "op@example.com")
	ctx := testwait.Context(t)
	a, b, op := event.Person("a@example.com"), event.Person("b@example.com"), event.Person("op@example.com")
	e1s := &event.WorkspaceRef{ExecutorID: "E1", Dir: "/w/s"}
	s := createAs(t, l, a, SessionSpec{Workspace: e1s})
	for _, dir := range []string{"/w/s", "/w/s/sub", "/w", "/w/another/../s/"} {
		if _, err := l.Create(ctx, b, SessionSpec{Workspace: &event.WorkspaceRef{ExecutorID: "E1", Dir: dir}}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), s.String()) {
			t.Fatalf("different owner claiming E1:%s: %v; want ErrForbidden naming %s", dir, err, s)
		}
	}
	e1t := &event.WorkspaceRef{ExecutorID: "E1", Dir: "/w/t"}
	createAs(t, l, b, SessionSpec{Workspace: e1t})
	createAs(t, l, b, SessionSpec{Workspace: &event.WorkspaceRef{ExecutorID: "E2", Dir: "/w/s"}})
	createAs(t, l, b, SessionSpec{Workspace: &event.WorkspaceRef{ExecutorID: "E1", Dir: "/w/sibling"}})
	same := createAs(t, l, a, SessionSpec{Workspace: e1s})
	operator := createAs(t, l, op, SessionSpec{Workspace: e1s})
	sub := &event.WorkspaceRef{ExecutorID: "E1", Dir: "/w/s/sub"}
	if _, err := l.Create(ctx, event.SessionActor(s), SessionSpec{Parent: &s, Workspace: sub}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), operator.String()) {
		t.Fatalf("the child naming a different directory in the shared workspace: %v; want ErrForbidden naming %s", err, operator)
	}
	mustEnd(t, l, operator)
	if _, err := l.Create(ctx, event.SessionActor(operator), SessionSpec{Parent: &operator, Workspace: e1s}); !errors.Is(err, ErrEnded) {
		t.Fatalf("the child of an ended parent claiming its former directory: %v; want ErrEnded", err)
	}
	fork := createAs(t, l, event.SessionActor(s), SessionSpec{Workspace: e1s})
	if h := actorHead(t, l, fork); h.Owner.String() != "session:"+s.String() {
		t.Fatalf("fork owner: %s; want session:%s", h.Owner, s)
	}
	chain := createAs(t, l, event.SessionActor(fork), SessionSpec{Workspace: e1s})
	if _, _, err := l.AppendInput(ctx, fork, event.SessionActor(s), mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway,
		event.WorkspaceSet{DeliveryID: "fork-ws", Workspace: e1s, Reason: event.WorkspacePause}), AppendOpts{}); err != nil {
		t.Fatalf("session actor sets its own fork's directory: %v", err)
	}
	forkDir := &event.WorkspaceRef{ExecutorID: "E1", Dir: "/w/only-fork"}
	if _, _, err := l.AppendInput(ctx, fork, event.SessionActor(s), mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway,
		event.WorkspaceSet{DeliveryID: "fork-move", Workspace: forkDir, Reason: event.WorkspacePause}), AppendOpts{}); err != nil {
		t.Fatalf("session actor moves its own fork's directory: %v", err)
	}
	if _, err := l.Create(ctx, b, SessionSpec{Workspace: forkDir}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), fork.String()) {
		t.Fatalf("different owner claiming the fork's directory: %v; want ErrForbidden naming %s", err, fork)
	}
	createAs(t, l, a, SessionSpec{Workspace: forkDir})
	mustEnd(t, l, same)
	mustEnd(t, l, fork)
	mustEnd(t, l, chain)

	bs := createAs(t, l, b, SessionSpec{})
	for _, row := range []struct {
		id    string
		actor event.Actor
		ws    *event.WorkspaceRef
		want  error
	}{
		{"borrow", b, e1s, ErrForbidden}, {"own", b, e1t, nil}, {"operator", op, e1s, nil},
	} {
		ev := mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{DeliveryID: row.id, Workspace: row.ws, Reason: event.WorkspacePause})
		before := actorHead(t, l, bs).HeadSeq
		seq, dup, err := l.AppendInput(ctx, bs, row.actor, ev, AppendOpts{})
		h := actorHead(t, l, bs)
		if !errors.Is(err, row.want) || dup {
			t.Fatalf("%s workspace_set: (%d, %t, %v); want %v", row.id, seq, dup, err, row.want)
		}
		if row.want != nil {
			if !strings.Contains(err.Error(), s.String()) || h.HeadSeq != before || h.Spec.Workspace != nil {
				t.Fatalf("refused workspace_set changed the head or did not name %s: %+v, %v", s, h, err)
			}
		} else if seq != before+1 || h.HeadSeq != seq || h.Spec.Workspace == nil || *h.Spec.Workspace != *row.ws {
			t.Fatalf("%s workspace_set did not commit: seq %d, head %+v", row.id, seq, h)
		}
	}
	mustEnd(t, l, bs)
	mustEnd(t, l, s)
	createAs(t, l, b, SessionSpec{Workspace: e1s})

	testConcurrentWorkspaceClaims(t, l)
}

func TestWorkspaceAliasesShareOneClaim(t *testing.T) {
	t.Parallel()
	l := migratedActorLog(t)
	ctx := testwait.Context(t)
	a, b := event.Person("a@example.com"), event.Person("b@example.com")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	ws := &event.WorkspaceRef{ExecutorID: "one", Dir: alias + "/./"}
	sid := createAs(t, l, a, SessionSpec{Workspace: ws})
	if got := actorHead(t, l, sid).Spec.Workspace.Dir; got != dir {
		t.Errorf("stored directory = %q, want canonical %q", got, dir)
	}
	real := &event.WorkspaceRef{ExecutorID: "one", Dir: dir}
	if _, err := l.Create(ctx, b, SessionSpec{Workspace: real}); !errors.Is(err, ErrForbidden) {
		t.Errorf("claim by a second owner through a different spelling: %v; want ErrForbidden", err)
	}
	other := createAs(t, l, b, SessionSpec{})
	ev := mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
		DeliveryID: "alias", Workspace: real, Reason: event.WorkspacePause,
	})
	if _, _, err := l.AppendInput(ctx, other, b, ev, AppendOpts{}); !errors.Is(err, ErrForbidden) {
		t.Errorf("switch to a second owner's directory: %v; want ErrForbidden", err)
	}
	t.Run("relative-directory", func(t *testing.T) {
		relative := &event.WorkspaceRef{ExecutorID: "one", Dir: "relative"}
		if _, err := l.Create(ctx, b, SessionSpec{Workspace: relative}); !errors.Is(err, ErrWriter) {
			t.Errorf("create with a relative workspace directory: %v; want ErrWriter", err)
		}
		before := actorHead(t, l, other).HeadSeq
		ev := mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
			DeliveryID: "relative", Workspace: relative, Reason: event.WorkspacePause,
		})
		if _, _, err := l.AppendInput(ctx, other, b, ev, AppendOpts{}); !errors.Is(err, ErrWriter) {
			t.Errorf("set a relative workspace directory: %v; want ErrWriter", err)
		}
		if h := actorHead(t, l, other); h.HeadSeq != before || h.Spec.Workspace != nil {
			t.Errorf("refused workspace change advanced the head or set the workspace: %+v", h)
		}
	})
}

func TestWorkspaceClaimsLookUpEventsByCall(t *testing.T) {
	t.Parallel()
	l := migratedActorLog(t)
	ctx := testwait.Context(t)
	var raw []byte
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(ctx, pg.Observe(`set local enable_seqscan = off`)); err != nil {
			return err
		}
		return tx.QueryRow(ctx, pg.Read(`explain (format json) `+directoryClaimsSQL,
			"one", uuid.Nil, event.Person("b@example.com").String(), uuid.Nil)).Scan(&raw)
	})
	if err != nil {
		t.Fatalf("explain workspace claims: %v", err)
	}
	plan := pgplan.OnePlan(t, raw)
	if scans := pgplan.SeqScans(t, plan, "events"); len(scans) != 0 {
		t.Fatalf("workspace claims scan events sequentially: %v\n%s", scans, raw)
	}
	scans := pgplan.IndexScans(t, plan, "events")
	if len(scans) == 0 {
		t.Fatalf("workspace claims plan has no events lookup:\n%s", raw)
	}
	for _, scan := range scans {
		if !strings.Contains(scan.IndexCond, "call_id =") {
			t.Errorf("workspace claims scan an events index without a call ID lookup: %s\n%s", scan, raw)
		}
	}
}

func testConcurrentWorkspaceClaims(t *testing.T, l *PG) {
	t.Helper()
	ctx := testwait.Context(t)
	var writers [2]*PG
	var pids [2]int32
	for i := range writers {
		cfg := l.pool.Config()
		cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0
		raw, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		writers[i] = &PG{pool: pg.Wrap(raw)}
		t.Cleanup(writers[i].Close)
		err = writers[i].pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(`select pg_backend_pid()`)).Scan(&pids[i])
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	release := make(chan struct{})
	unlock := sync.OnceFunc(func() { close(release) })
	defer unlock()
	held, holderDone := make(chan int32, 1), make(chan error, 1)
	go func() {
		holderDone <- l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			if _, err := tx.Exec(ctx, pg.Lock(pg.KeyAgentSessionWorkspace, "E1")); err != nil {
				return err
			}
			var pid int32
			if err := tx.QueryRow(ctx, pg.Read(`select pg_backend_pid()`)).Scan(&pid); err != nil {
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
	var holder int32
	select {
	case holder = <-held:
	case err := <-holderDone:
		t.Fatalf("hold the workspace lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	start := make(chan struct{})
	result := make(chan error, 2)
	for i, actor := range []event.Actor{event.Person("c@example.com"), event.Person("d@example.com")} {
		go func() {
			<-start
			_, err := writers[i].Create(ctx, actor, SessionSpec{Workspace: &event.WorkspaceRef{ExecutorID: "E1", Dir: "/x"}})
			result <- err
		}()
	}
	close(start)
	testwait.Eventually(t, "both workspace creates to queue for the executor lock", func() bool {
		select {
		case err := <-result:
			t.Fatalf("concurrent workspace claims: a create finished while the executor lock was held: %v", err)
		default:
		}
		var waiting bool
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(`select array[$3::int, $2::int] && pg_blocking_pids($1)
				and array[$3::int, $1::int] && pg_blocking_pids($2)`, pids[0], pids[1], holder)).Scan(&waiting)
		})
		if err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	unlock()
	if err := testwait.Receive(t, "the workspace lock holder to commit", holderDone); err != nil {
		t.Fatal(err)
	}
	first := testwait.Receive(t, "one workspace create to answer", result)
	second := testwait.Receive(t, "the other workspace create to answer", result)
	if !(first == nil && errors.Is(second, ErrForbidden) || second == nil && errors.Is(first, ErrForbidden)) {
		t.Fatalf("concurrent workspace claims: %v, %v; want one success and one ErrForbidden", first, second)
	}
}

func migratedLegacyLog(t *testing.T) (*PG, uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
	l := openActorLog(t, []string{"op@example.com"})
	ctx := testwait.Context(t)
	all, err := loadMigrations(migrationFiles)
	if err != nil || len(all) == 0 || all[0].name != "20261220101640_log.up.sql" {
		t.Fatalf("load migrations beginning with the original log: %v, %v", all, err)
	}
	if n, err := l.migrate(ctx, all[:1]); err != nil || n != 1 {
		t.Fatalf("apply the original migration: %d, %v", n, err)
	}
	root, child, other := uuid.New(), uuid.New(), uuid.New()
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(ctx, pg.Write(`insert into sessions (id, parent_id, root_id, depth, agent, agent_digest, head_seq, workspace, create_key)
			values ($1, null, $1, 0, 'a', 'd', 1, '{"executor_id":"E1","dir":"/w/legacy"}', 'legacy-root'),
			       ($2, $1, $1, 1, 'a', 'd', 0, null, null), ($3, null, $3, 0, 'a', 'd', 0, null, null)`, root, child, other)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, pg.Write(`insert into events (session_id, seq, kind, author, epoch, body)
			values ($1, 1, 'input', 'gateway', 0, '{"delivery_id":"old","source":"acp","wake":false,"items":[]}')`, root))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := l.Migrate(ctx); err != nil || n != len(all)-1 || n == 0 {
		t.Fatalf("migrate past the original schema: %d, %v", n, err)
	}
	return l, root, child, other
}

func TestActorsMigration(t *testing.T) {
	t.Parallel()
	l, root, child, other := migratedLegacyLog(t)
	ctx := testwait.Context(t)
	for _, row := range []struct {
		sid       uuid.UUID
		ancestors []uuid.UUID
	}{{root, nil}, {child, []uuid.UUID{root}}} {
		h := actorHead(t, l, row.sid)
		if h.Owner.String() != "service:unrecorded" || !slices.Equal(h.Ancestors, row.ancestors) {
			t.Fatalf("migrated session %s: owner %s, ancestors %v; want service:unrecorded, %v", row.sid, h.Owner, h.Ancestors, row.ancestors)
		}
	}
	legacyWorkspace := &event.WorkspaceRef{ExecutorID: "E1", Dir: "/w/legacy"}
	if _, err := l.Create(ctx, event.Service("dispatch"), SessionSpec{Workspace: legacyWorkspace}); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), root.String()) {
		t.Fatalf("service claiming the migrated root's directory: %v; want ErrForbidden naming %s", err, root)
	}
	if _, err := l.Create(ctx, event.SessionActor(root), SessionSpec{Parent: &root, Workspace: legacyWorkspace}); err != nil {
		t.Errorf("the migrated root's child could not share its workspace: %v", err)
	}
	fork, err := l.Create(ctx, event.SessionActor(root), SessionSpec{Workspace: legacyWorkspace})
	if err != nil {
		t.Errorf("the migrated root's session-owned fork could not share its workspace: %v", err)
	} else {
		set := mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{
			DeliveryID: "fork-workspace", Workspace: legacyWorkspace, Reason: event.WorkspacePause,
		})
		if _, _, err := l.AppendInput(ctx, fork, event.SessionActor(root), set, AppendOpts{}); err != nil {
			t.Errorf("setting the migrated root's workspace on its session-owned fork: %v", err)
		}
	}
	if _, err := l.Create(ctx, event.SessionActor(other), SessionSpec{Workspace: legacyWorkspace}); !errors.Is(err, ErrForbidden) {
		t.Errorf("another migrated root's fork claiming the workspace: %v; want ErrForbidden", err)
	}
	evs, err := l.Range(ctx, root, 1, 1)
	if err != nil || len(evs) != 1 || evs[0].Actor.String() != "service:unrecorded" || evs[0].Actor.Via != "" {
		t.Fatalf("migrated input: %+v, %v; want service:unrecorded", evs, err)
	}
	relay := event.Service("dispatch")
	seq, dup, err := l.AppendInput(ctx, root, relay, input(t, "relayed", false, "a new message"), AppendOpts{})
	if seq != 2 || dup || err != nil {
		t.Fatalf("a service's message to a pre-migration session was refused: (%d, %t, %v); want (2, false, nil)", seq, dup, err)
	}
	evs, err = l.Range(ctx, root, seq, seq)
	if err != nil || len(evs) != 1 || evs[0].Actor != relay {
		t.Fatalf("new input in migrated log: %+v, %v; want an input from %s", evs, err, relay)
	}
	closeReq := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close"})
	if _, _, err := l.AppendInput(ctx, root, event.Person("x@example.com"), closeReq, AppendOpts{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an unlisted person closing a migrated root: %v; want ErrForbidden", err)
	}
	if seq, dup, err := l.AppendInput(ctx, root, event.Person("op@example.com"), closeReq, AppendOpts{}); seq != 3 || dup || err != nil {
		t.Fatalf("operator closing the migrated root: (%d, %t, %v); want (3, false, nil)", seq, dup, err)
	}
}

func TestReservedActorRefused(t *testing.T) {
	t.Parallel()
	l, root, _, _ := migratedLegacyLog(t)
	ctx := testwait.Context(t)
	marker := event.Service("unrecorded")
	if sid, err := l.Create(ctx, marker, SessionSpec{Key: "legacy-root"}); sid != uuid.Nil || !errors.Is(err, ErrWriter) || !strings.Contains(err.Error(), marker.String()) {
		t.Fatalf("the migration marker with the migrated root's key returned %s, %v; want ErrWriter naming the marker and no session id", sid, err)
	}
	if sid, err := l.Create(ctx, marker, SessionSpec{}); sid != uuid.Nil || !errors.Is(err, ErrWriter) || !strings.Contains(err.Error(), marker.String()) {
		t.Fatalf("the migration marker creating a new root returned %s, %v; want ErrWriter naming the marker and no session id", sid, err)
	}
	for _, actor := range []event.Actor{marker, {Kind: event.ActorPerson, ID: "op@example.com", Via: "unrecorded"}} {
		if _, _, err := l.AppendInput(ctx, root, actor, input(t, "invalid-actor", false, "not a live actor"), AppendOpts{}); !errors.Is(err, ErrWriter) || !strings.Contains(err.Error(), "unrecorded") {
			t.Fatalf("appending from or through the migration marker %+v: %v; want ErrWriter naming the marker", actor, err)
		}
	}
	if err := l.Permit(ctx, root, marker, access.Read); !errors.Is(err, ErrForbidden) {
		t.Fatalf("reading as the migration marker: %v; want ErrForbidden", err)
	}
	if seq := actorHead(t, l, root).HeadSeq; seq != 1 {
		t.Fatalf("the refused actors advanced the migrated root's head to %d, want 1", seq)
	}
}

func TestCrossSessionWriteAfterLeaseLoss(t *testing.T) {
	t.Parallel()
	l := migratedActorLog(t)
	ctx := testwait.Context(t)
	parent := createAs(t, l, event.Person("owner@example.com"), SessionSpec{})
	child := createAs(t, l, event.SessionActor(parent), SessionSpec{Parent: &parent})
	old := acquire(t, l, child, "old-driver")
	mustWrite(t, l, child, old, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
	expireAuditLease(t, l, child)
	if next := acquire(t, l, child, "new-driver"); next <= old {
		t.Fatalf("the new driver's lease has epoch %d, want greater than %d", next, old)
	}
	if err := renewOne(ctx, l, child, old); !errors.Is(err, ErrFenced) {
		t.Fatalf("the old driver's lease renewal: %v, want ErrFenced", err)
	}

	actor := event.SessionActor(child)
	delivery := event.ChildEndDeliveryID(child)
	in := mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{
		DeliveryID: delivery, Source: event.SourceChildEnd, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, "the child ended")},
	})
	first, dup, err := l.AppendInput(ctx, parent, actor, in, AppendOpts{})
	if first != 1 || dup || err != nil {
		t.Fatalf("first child end after lease loss: (%d, %t, %v); want (1, false, nil)", first, dup, err)
	}
	again, dup, repeatErr := l.AppendInput(ctx, parent, actor, in, AppendOpts{})
	close := mustEvent(t, event.KindCloseRequested, event.AuthorDriver, event.CloseRequested{DeliveryID: "close-parent"})
	seq, closeDup, closeErr := l.AppendInput(ctx, parent, actor, close, AppendOpts{})
	evs, err := l.Range(ctx, parent, 1, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("the parent's log has %d events after cross-session writes (%v), want exactly one child end", len(evs), err)
	}
	if again != first || !dup || repeatErr != nil {
		t.Fatalf("the repeated child end: (%d, %t, %v); want (%d, true, nil)", again, dup, repeatErr, first)
	}
	if seq != 0 || closeDup || !errors.Is(closeErr, ErrForbidden) {
		t.Fatalf("a child closing its parent: (%d, %t, %v); want ErrForbidden and no append", seq, closeDup, closeErr)
	}
	if ev := evs[0]; ev.Seq != first || ev.Actor != actor || ev.Kind != event.KindInput {
		t.Fatalf("parent's committed input: %+v; want child %s at seq %d", ev, actor, first)
	}
}

func TestCrossSessionAppendNeedsNoSourceLease(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := migratedActorLog(t)
	parent := createAs(t, l, testOwner, SessionSpec{})
	child := createAs(t, l, event.SessionActor(parent), SessionSpec{Parent: &parent})
	mustEnd(t, l, child)
	expireAuditLease(t, l, child)
	actor := event.SessionActor(child)
	in := mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{
		DeliveryID: event.ChildEndDeliveryID(child), Source: event.SourceChildEnd, Wake: true,
		Items: []event.Item{event.Text(event.RoleUser, "the child ended")},
	})
	seq, dup, err := l.AppendInput(ctx, parent, actor, in, AppendOpts{})
	if err != nil || dup || seq != 1 {
		t.Fatalf("the first permitted cross-session append failed: seq %d, duplicate %t, error %v", seq, dup, err)
	}
	closeParent := mustEvent(t, event.KindCloseRequested, event.AuthorDriver, event.CloseRequested{DeliveryID: "close-parent"})
	if _, _, err := l.AppendInput(ctx, parent, actor, closeParent, AppendOpts{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a child closing its parent: %v, want ErrForbidden", err)
	}
	evs, err := l.Range(ctx, parent, 1, 10)
	if err != nil || len(evs) != 1 || evs[0].Seq != seq || evs[0].Actor != actor || evs[0].Kind != event.KindInput {
		t.Fatalf("parent log = %+v (%v), want only the child's input", evs, err)
	}
}
