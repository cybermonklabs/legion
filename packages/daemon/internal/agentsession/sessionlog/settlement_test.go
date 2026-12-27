package sessionlog

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestSentBeforeStopIsKept(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, sid := replayFixture(t)
	owner := event.Actor{Kind: event.ActorPerson, ID: "replay@example.com"}
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into events(session_id,seq,kind,author,actor,epoch,body) values
			($1,1,'turn_started','driver',null,0,'{"turn":1}'),
			($1,2,'turn_ended','driver',null,0,'{"turn":1,"code":"done"}'),
			($1,3,'stop_requested','gateway',$2,0,'{"delivery_id":"stop","reason":"test"}')`, sid, owner.String()))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, pg.Write(`update sessions set head_seq=3,stop_pending=array[3]::bigint[],stop_cut=3,stop_last=3 where id=$1`, sid))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	mark := int64(0)
	in, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: "late", Source: event.SourceACP, Wake: true, ReceivedAfter: &mark,
		Items: []event.Item{event.Text(event.RoleUser, "before stop")},
	})
	if err != nil {
		t.Fatal(err)
	}
	seq, dup, err := l.AppendInput(ctx, sid, owner, in, AppendOpts{})
	if err != nil || dup {
		t.Fatalf("append late input: seq %d duplicate %v, %v", seq, dup, err)
	}
	stored, err := l.Range(ctx, sid, seq, seq)
	if err != nil || len(stored) != 1 {
		t.Fatalf("stored input: %v, %v", stored, err)
	}
	var body event.Input
	if err := json.Unmarshal(stored[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Wake || body.SettledBy != 3 || body.ReceivedAfter == nil || *body.ReceivedAfter != 0 {
		t.Fatalf("receipt settlement: %+v, want wake false, settled_by 3, received_after 0", body)
	}
	later := int64(99)
	retry, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: "late", Source: event.SourceACP, Wake: true, ReceivedAfter: &later,
		Items: []event.Item{event.Text(event.RoleUser, "before stop")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, dup, err := l.AppendInput(ctx, sid, owner, retry, AppendOpts{}); err != nil || !dup || got != seq {
		t.Fatalf("duplicate with later observation: seq %d duplicate %v, %v; want %d true", got, dup, err, seq)
	}
	var kept int
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select kept_inputs from sessions where id=$1`, sid)).Scan(&kept)
	}); err != nil || kept != 1 {
		t.Fatalf("kept input count %d, %v; want 1", kept, err)
	}
}

// TestLateChildResultSettledAtDelivery: a child's result that arrives after its own stop is kept
// quiet and names the stop that settled it; one that commits before any stop wakes the parent.
func TestLateChildResultSettledAtDelivery(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	parent := newSession(t, l)
	dir, err := canonicalDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parentEpoch := acquire(t, l, parent, "parent-driver")
	child, err := l.CreateWithOpts(ctx, testOwner, SessionSpec{Parent: &parent, Agent: "implementer",
		AgentDigest: "sha256:test", Depth: 1, Workspace: &event.WorkspaceRef{ExecutorID: "late-result-exec", Dir: dir}},
		CreateOpts{ParentEpoch: &parentEpoch})
	if err != nil {
		t.Fatal(err)
	}
	incarnation, err := l.RegisterExecutor(ctx, testRegistration(Executor{
		ID: "late-result-exec", URL: "http://127.0.0.1:1", Token: "test"}))
	if err != nil {
		t.Fatal(err)
	}
	start := openGenerationFor(t, l, child, "late-result-exec", dir, incarnation)
	start.CallID, start.CgroupID = "call-1", 91
	childEpoch := acquire(t, l, child, "child-driver")
	mustWrite(t, l, child, childEpoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
			Turn: 1, CallID: "call-1", Name: "bash", Placement: event.PlacementExecutor}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start))
	request, _ := mustAppend(t, l, child, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-child", Reason: "test"}), AppendOpts{})

	head, err := l.Head(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	mark := head.HeadSeq
	result, err := event.New(event.KindInput, event.AuthorDriver, event.Input{
		DeliveryID: event.ChildResultDeliveryID(child, "call-1"), Source: event.SourceChildResult,
		Wake: true, ReceivedAfter: &mark, SourceCall: "call-1",
		Items: []event.Item{event.Text(event.RoleUser, "the child answered")},
	})
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := l.AppendInput(ctx, parent, event.SessionActor(child), result,
		AppendOpts{SourceLease: &Held{Session: child, Epoch: childEpoch}})
	if err != nil {
		t.Fatalf("a late child result: %v; want it kept", err)
	}
	stored, err := l.Range(ctx, parent, seq, seq)
	if err != nil || len(stored) != 1 {
		t.Fatalf("the stored result: %v, %v", stored, err)
	}
	var body event.Input
	if err := json.Unmarshal(stored[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Wake || body.SettledBy != request {
		t.Fatalf("the late result is %+v; want it quiet and settled by the child's stop at %d", body, request)
	}
	after, err := l.Head(ctx, parent)
	if err != nil || len(after.PendingInputs) != 0 {
		t.Fatalf("the parent waits on %v, %v; want the settled result to wake nothing", after.PendingInputs, err)
	}
}
