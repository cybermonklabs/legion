package sessionlog

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestStopStatusKeepsEachCallExecutorAndPendingDetails(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, err := Open(ctx, testdb.Database(t, "legion_stop_status"), Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	owner := event.Actor{Kind: event.ActorPerson, ID: "status@example.com"}
	sid, err := l.Create(ctx, owner, SessionSpec{Agent: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	type started struct {
		id, call string
		inc      uuid.UUID
	}
	starts := []started{{"status-executor-a", "call-a", uuid.New()}, {"status-executor-b", "call-b", uuid.New()}}
	for _, start := range starts {
		_, err := l.RegisterExecutor(ctx, Registration{
			Executor: Executor{ID: start.id, URL: "http://executor", Token: "fixture-token", Incarnation: start.inc},
			HostRef:  "host:status:boot", Evidence: "reaper", RecordDirID: uuid.New(),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		for i, start := range starts {
			if _, err := tx.Exec(ctx, pg.Write(`update sessions set workspace = jsonb_build_object('executor_id',$2::text,'dir','/status') where id = $1`, sid, start.id)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, pg.Write(`insert into events(session_id,seq,kind,author,epoch,body) values
				($1,$2,'tool_planned','driver',1,jsonb_build_object('turn',1,'call_id',$3::text,'placement','executor')),
				($1,$2+1,'tool_started','executor',1,jsonb_build_object('call_id',$3::text,'executor_id',$4::text,
				'executor_incarnation',$5::text,'workspace_dir','/status','generation',1,'cgroup_id',$6::integer))`,
				sid, int64(i*2+1), start.call, start.id, start.inc.String(), 40+i)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, pg.Write(`insert into events(session_id,seq,kind,author,actor,epoch,body)
			values ($1,5,'stop_requested','gateway',$2,0,'{"delivery_id":"stop-status","reason":"test"}')`, sid, owner.String())); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, pg.Write(`update sessions set head_seq=5, open_turn=1,
			open_calls=array['call-a','call-b'], stop_pending=array[5]::bigint[], stop_cut=5, stop_last=5 where id=$1`, sid))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := l.StopStatus(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	want := []OpenCall{{CallID: "call-a", ExecutorID: "status-executor-a"}, {CallID: "call-b", ExecutorID: "status-executor-b"}}
	if !slices.Equal(got.OpenCalls, want) || len(got.Pending) != 1 || got.Pending[0].Seq != 5 || got.Pending[0].DeliveryID != "stop-status" || len(got.AwaitingEvidence) != 2 {
		t.Fatalf("status lost call/executor pairs or pending details: %+v", got)
	}
	wire, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var restored StopStatus
	if err := json.Unmarshal(wire, &restored); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(restored.OpenCalls, want) || len(restored.Pending) != 1 ||
		restored.Pending[0].Seq != got.Pending[0].Seq || restored.Pending[0].DeliveryID != got.Pending[0].DeliveryID ||
		!restored.Pending[0].Since.Equal(got.Pending[0].Since) || !slices.Equal(restored.AwaitingEvidence, got.AwaitingEvidence) {
		t.Fatalf("status wire round trip lost details: %+v", restored)
	}
}
