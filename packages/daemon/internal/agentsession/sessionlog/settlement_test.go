package sessionlog

import (
	"context"
	"encoding/json"
	"testing"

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
