package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func replayFixture(t *testing.T) (*PG, uuid.UUID) {
	t.Helper()
	ctx := testwait.Context(t)
	l, err := Open(ctx, testdb.Database(t, "legion_replay"), Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	sid, err := l.Create(ctx, event.Actor{Kind: event.ActorPerson, ID: "replay@example.com"}, SessionSpec{Agent: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	return l, sid
}

func TestReplayAtHeadSkipsTailAndDoesNotPinConnection(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, sid := replayFixture(t)
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(ctx, pg.Write(`alter table events drop constraint events_actor`)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, pg.Write(`insert into events(session_id,seq,kind,author,actor,epoch,body,body_version)
			values($1,1,'model_reply','driver','invalid actor',1,jsonb_build_object('payload',repeat('x',8388608)),99)`, sid))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, pg.Write(`update sessions set head_seq=1 where id=$1`, sid))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	after := int64(1)
	cursor, start, err := l.OpenReplay(ctx, sid, &after)
	if err != nil {
		t.Fatalf("opening replay at head touched the unsupported tail: %v", err)
	}
	defer cursor.Close()
	if start.Head.HeadSeq != 1 || start.Checkpoint != nil {
		t.Fatalf("start: %+v", start)
	}
	if got := l.pool.Stat().AcquiredConns(); got != 0 {
		t.Fatalf("idle replay pins %d database connections", got)
	}
	if _, err := cursor.Next(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("at-head next: %v, want EOF", err)
	}
}

func TestReplayKeepsLargeBodyAndCapturedHead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, sid := replayFixture(t)
	large := strings.Repeat("x", 2<<20)
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into events(session_id,seq,kind,author,epoch,body,raw)
			values($1,1,'model_reply','driver',1,jsonb_build_object('text',$2::text),$3)`, sid, large, []byte("provider raw")))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, pg.Write(`update sessions set head_seq=1 where id=$1`, sid))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cursor, start, err := l.OpenReplay(ctx, sid, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Close()
	if start.Head.HeadSeq != 1 {
		t.Fatalf("captured head: %d", start.Head.HeadSeq)
	}
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into events(session_id,seq,kind,author,epoch,body) values($1,2,'turn_started','driver',1,'{"turn":1}')`, sid))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, pg.Write(`update sessions set head_seq=2 where id=$1`, sid))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := cursor.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(got.Body, &body); err != nil || body.Text != large || got.Raw != nil {
		t.Fatalf("large event was altered or included raw data: body length %d, raw %d, %v", len(body.Text), len(got.Raw), err)
	}
	if _, err := cursor.Next(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("event committed after captured head leaked: %v", err)
	}
}

func TestReplayStopsBeforeUnreadableEvent(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, sid := replayFixture(t)
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(ctx, pg.Write(`alter table events drop constraint events_actor`)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, pg.Write(`insert into events(session_id,seq,kind,author,actor,epoch,body,body_version) values
			($1,1,'turn_started','driver',null,1,'{"turn":1}',0),
			($1,2,'model_reply','driver','invalid actor',1,'{}',99),
			($1,3,'turn_ended','driver',null,1,'{"turn":1,"code":"done"}',0)`, sid))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, pg.Write(`update sessions set head_seq=3,quarantined=true,fault_reason='unsupported version',fault_count=1,unreadable_at=2 where id=$1`, sid))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cursor, start, err := l.OpenReplay(ctx, sid, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Close()
	if start.Head.UnreadableAt != 2 || start.Head.HeadSeq != 3 {
		t.Fatalf("captured head: %+v", start.Head)
	}
	got, err := cursor.Next(ctx)
	if err != nil || got.Seq != 1 {
		t.Fatalf("readable prefix: %+v, %v", got, err)
	}
	if _, err := cursor.Next(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("poison row was read: %v", err)
	}
}

func TestReplayStopsIfSchemaChanges(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, sid := replayFixture(t)
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into events(session_id,seq,kind,author,epoch,body)
			values($1,1,'turn_started','driver',1,'{"turn":1}')`, sid))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, pg.Write(`update sessions set head_seq=1 where id=$1`, sid))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cursor, _, err := l.OpenReplay(ctx, sid, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Close()
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into schema_version(version) values(29991231235959)`))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cursor.Next(ctx); !errors.Is(err, ErrReplayChanged) {
		t.Fatalf("schema changed between pages: %v, want ErrReplayChanged", err)
	}
}

func TestReplaySelectsSafeCheckpointForCursor(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, sid := replayFixture(t)
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(ctx, pg.Write(`alter table events drop constraint events_actor`)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, pg.Write(`insert into events(session_id,seq,kind,author,actor,epoch,body,body_version) values
			($1,1,'turn_started','driver',null,1,'{"turn":1}',0),
			($1,2,'checkpoint','driver',null,1,'{"method":"soft","covers_to_seq":1}',0),
			($1,3,'model_reply','driver',null,1,'{}',0),
			($1,4,'model_reply','driver','invalid actor',1,'{}',99),
			($1,5,'checkpoint','driver',null,1,'{"method":"soft","covers_to_seq":3}',0)`, sid))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, pg.Write(`update sessions set head_seq=5,checkpoint_seq=5,
			quarantined=true,fault_reason='unsupported version',fault_count=1,unreadable_at=4 where id=$1`, sid))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, after := range []*int64{nil, new(int64)} {
		cursor, start, err := l.OpenReplay(ctx, sid, after)
		if err != nil {
			t.Fatal(err)
		}
		if start.Checkpoint == nil || start.Checkpoint.Seq != 2 || start.CoversToSeq != 1 {
			cursor.Close()
			t.Fatalf("checkpoint before unreadable row: %+v", start)
		}
		got, err := cursor.Next(ctx)
		if err != nil || got.Seq != 3 {
			cursor.Close()
			t.Fatalf("checkpoint suffix: %+v, %v", got, err)
		}
		if _, err := cursor.Next(ctx); !errors.Is(err, io.EOF) {
			cursor.Close()
			t.Fatalf("unexpected unreadable event: %v", err)
		}
		cursor.Close()
	}
	after := int64(1)
	cursor, start, err := l.OpenReplay(ctx, sid, &after)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Close()
	if start.Checkpoint != nil || start.CoversToSeq != 1 {
		t.Fatalf("already covered cursor returned checkpoint: %+v", start)
	}
	if got, err := cursor.Next(ctx); err != nil || got.Seq != 3 {
		t.Fatalf("resumed suffix: %+v, %v", got, err)
	}
}
