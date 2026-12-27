package sessionlog

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestUpgradeQueuesLegacyNamespaceObligations(t *testing.T) {
	ctx := testwait.Context(t)
	dsn := testdb.PlainDatabase(t, "legion_upgrade_namespace")
	l, err := Open(ctx, dsn, Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	const lastNamespaceSchema = "20261225142917_active_descendants_with_work.up.sql"
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	last := slices.IndexFunc(all, func(m migration) bool { return m.name == lastNamespaceSchema })
	if last < 0 {
		t.Fatal("missing the namespace-capable predecessor schema")
	}
	if _, err := l.migrate(ctx, all[:last+1]); err != nil {
		t.Fatal(err)
	}
	open, ended, inc := uuid.New(), uuid.New(), uuid.New()
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(ctx, pg.Write(`insert into executors (id,url,token,incarnation,expires_at)
			values ('d33','http://127.0.0.1:9','fixture-only',$1, clock_timestamp() + interval '1 minute')`, inc)); err != nil {
			return err
		}
		for _, row := range []struct {
			id    uuid.UUID
			state string
		}{{open, "open"}, {ended, "ended"}} {
			if _, err := tx.Exec(ctx, pg.Write(`insert into sessions
				(id,root_id,depth,agent,agent_digest,workspace,owner,ancestors,state,head_seq)
				values ($1,$1,0,'worker','','{"executor_id":"d33","dir":"/d33-fixture"}','person:fixture@example.com','{}',$2,3)`,
				row.id, row.state)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, pg.Write(`insert into events (session_id,seq,kind,author,epoch,body) values
				($1,1,'tool_planned','driver',1,'{"call_id":"namespace-call","turn":1,"placement":"executor"}'),
				($1,2,'tool_started','executor',1,jsonb_build_object('call_id','namespace-call','executor_id','d33',
					'executor_incarnation',$2::text,'workspace_dir','/d33-fixture','namespace',true)),
				($1,3,'tool_result','executor',1,'{"call_id":"namespace-call","status":"ok"}')`, row.id, inc.String())); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, pg.Write(`insert into events (session_id,seq,kind,author,epoch,body)
			values ($1,4,'session_ended','driver',2,'{"code":"done"}')`, ended)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, pg.Write(`update sessions set head_seq=4 where id=$1`, ended))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check := func(wantOpen int) {
		t.Helper()
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			var openStops, endedStops int
			var endedEpoch *int64
			if err := tx.QueryRow(ctx, pg.Read(`select count(*) filter (where session_id=$1), count(*) filter (where session_id=$2),
				max(epoch) filter (where session_id=$2) from executor_stops where executor_id='d33' and call_id='namespace-call'`,
				open, ended)).Scan(&openStops, &endedStops, &endedEpoch); err != nil {
				return err
			}
			if openStops != wantOpen || endedStops != 1 || endedEpoch == nil || *endedEpoch != 2 {
				t.Errorf("namespace calls before/after migration: open=%d ended=%d ended epoch=%v; want open=%d and the original ended obligation",
					openStops, endedStops, endedEpoch, wantOpen)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check(0)
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	check(1)
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var fabricated int
		if err := tx.QueryRow(ctx, pg.Read(`select count(*) from events where session_id in ($1,$2)
			and kind in ('stop_complete','processes_ended','calls_fenced')`, open, ended)).Scan(&fabricated); err != nil {
			return err
		}
		if fabricated != 0 {
			t.Fatalf("migration turned a namespace obligation into evidence: %d records", fabricated)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
