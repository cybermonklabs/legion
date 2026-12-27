package sessionlog

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func kindsOf(t *testing.T, l *PG, sid uuid.UUID) []event.Kind {
	t.Helper()
	ctx := testwait.Context(t)
	head, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	evs, err := l.Range(ctx, sid, 1, head.HeadSeq)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]event.Kind, 0, len(evs))
	for _, ev := range evs {
		kinds = append(kinds, ev.Kind)
	}
	return kinds
}

func TestAWakeInputHoldsADescendantUntilTheStopCompletes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	root := newSession(t, l)
	rootEpoch := acquire(t, l, root, "root-driver")
	child, err := l.CreateWithOpts(ctx, testOwner, SessionSpec{Parent: &root, Agent: "implementer",
		AgentDigest: "sha256:test", Depth: 1}, CreateOpts{ParentEpoch: &rootEpoch})
	if err != nil {
		t.Fatal(err)
	}
	request, _ := mustAppend(t, l, root, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-root", Reason: "test"}), AppendOpts{})

	if _, _, err := l.AppendInput(ctx, child, testOwner, input(t, "held", true, "work"), AppendOpts{}); err != nil {
		t.Fatalf("a wake input to an idle child of a stopping root: %v; want it held, not refused", err)
	}
	held, err := l.Head(ctx, child)
	if err != nil || !slices.Contains(held.HeldBy, root) {
		t.Fatalf("the child's holds are %v, %v; want the root as its origin", held.HeldBy, err)
	}
	if kinds := kindsOf(t, l, child); len(kinds) < 2 || kinds[len(kinds)-2] != event.KindHoldSet {
		t.Fatalf("the child's log is %v; want hold_set before the input", kinds)
	}
	if _, err := l.Write(ctx, child, acquire(t, l, child, "child-driver"), mustEvent(t, event.KindTurnStarted,
		event.AuthorDriver, event.TurnStarted{Turn: 1, InputSeqs: []int64{held.HeadSeq}})); !errors.Is(err, ErrStopping) {
		t.Fatal("a held child started a turn on an input above its hold")
	}

	mustWrite(t, l, root, rootEpoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-root"}))
	released, err := l.Head(ctx, child)
	if err != nil || len(released.HeldBy) != 0 {
		t.Fatalf("after the root's completion the child holds %v, %v; want none", released.HeldBy, err)
	}
	if kinds := kindsOf(t, l, child); kinds[len(kinds)-1] != event.KindHoldReleased {
		t.Fatalf("the child's log ends with %v; want hold_released", kinds)
	}
}

func TestAChildsCompletionReachesItsParent(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	root := newSession(t, l)
	rootEpoch := acquire(t, l, root, "root-driver")
	child, err := l.CreateWithOpts(ctx, testOwner, SessionSpec{Parent: &root, Agent: "implementer",
		AgentDigest: "sha256:test", Depth: 1}, CreateOpts{ParentEpoch: &rootEpoch})
	if err != nil {
		t.Fatal(err)
	}
	childEpoch := acquire(t, l, child, "child-driver")
	mustWrite(t, l, child, childEpoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	request, _ := mustAppend(t, l, root, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-tree", Reason: "test"}), AppendOpts{})

	status, err := l.StopStatus(ctx, root)
	if err != nil || len(status.Awaiting) != 1 || status.Awaiting[0] != child {
		t.Fatalf("the root awaits %v, %v; want the child", status.Awaiting, err)
	}
	if _, err := l.Write(ctx, root, rootEpoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-tree"})); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the root completed before its child: %v, want ErrStopNotDone", err)
	}

	childRequest := childStopRequest(t, l, child, event.StopTreeDeliveryID(root, request))
	mustWrite(t, l, child, childEpoch,
		mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeCancelled}),
		mustEvent(t, event.KindStopComplete, event.AuthorDriver, event.StopComplete{
			RequestSeq: childRequest, DeliveryID: event.StopTreeDeliveryID(root, request)}))
	if kinds := kindsOf(t, l, root); kinds[len(kinds)-1] != event.KindChildStopped {
		t.Fatalf("the root's log ends with %v; want child_stopped", kinds)
	}
	if _, err := l.Write(ctx, root, rootEpoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-tree"})); err != nil {
		t.Fatalf("the root's completion after its child answered: %v", err)
	}
}

func childStopRequest(t *testing.T, l *PG, sid uuid.UUID, deliveryID string) int64 {
	t.Helper()
	out, err := l.StopOutcome(testwait.Context(t), sid, deliveryID)
	if err != nil {
		t.Fatalf("the child's stop request %q: %v", deliveryID, err)
	}
	return out.RequestSeq
}
