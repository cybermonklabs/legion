package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestHistoricalRecoveryBootCancelsBeforeSupervisionAndReplaysDurableStarts(t *testing.T) {
	t.Parallel()
	r, st := historicalRecoveryOutbox(t)
	ctx := context.Background()
	seedHistoricalRecoveryClaim(t, st)
	seedHistoricalRecoveryMark(t, st, false)
	if err := r.recoverHistoricalReleases(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverHistoricalReleases(ctx); err != nil {
		t.Fatal(err)
	}
	var marks, starts int
	if err := st.Pool().QueryRow(ctx, `select count(*) from issue_releases`).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start'`).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if marks != 0 || starts != 1 {
		t.Fatalf("after repeated boot: marks=%d starts=%d", marks, starts)
	}
}

func TestHistoricalRecoveryBootLeavesCommittedTeardownBeforeReplacement(t *testing.T) {
	t.Parallel()
	r, st := historicalRecoveryOutbox(t)
	ctx := context.Background()
	seedHistoricalRecoveryClaim(t, st)
	seedHistoricalRecoveryMark(t, st, true)
	if err := r.recoverHistoricalReleases(ctx); err != nil {
		t.Fatal(err)
	}
	var starts int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start'`).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if starts != 0 {
		t.Fatalf("replacement starts before old teardown = %d", starts)
	}
	if err := r.finishHistoricalRelease(ctx, "LEGION-208", 0, errors.New("record write gave up")); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverHistoricalReleases(ctx); err != nil {
		t.Fatal(err)
	}
	var marks, giveUps int
	if err := st.Pool().QueryRow(ctx, `select count(*) from issue_releases`).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from pod_release_give_ups`).Scan(&giveUps); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start'`).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if marks != 0 || giveUps != 1 || starts != 1 {
		t.Fatalf("finished recovery: marks=%d give-ups=%d starts=%d", marks, giveUps, starts)
	}
}

func TestHistoricalRecoveryCannotClearItsLastProvenanceBeforeDebt(t *testing.T) {
	t.Parallel()
	r, st := historicalRecoveryOutbox(t)
	ctx := context.Background()
	seedHistoricalRecoveryClaim(t, st)
	seedHistoricalRecoveryMark(t, st, true)
	if _, err := st.Pool().Exec(ctx, `create function refuse_historical_start() returns trigger language plpgsql as $$
		begin
			if new.kind = 'supervise' and new.payload->>'op' = 'start' then
				raise exception 'durable recovery start refused';
			end if;
			return new;
		end $$;
		create trigger refuse_historical_start before insert on outbox for each row execute function refuse_historical_start()`); err != nil {
		t.Fatal(err)
	}
	if err := r.finishHistoricalRelease(ctx, "LEGION-208", 0, nil); err == nil {
		t.Fatal("a refused durable start allowed teardown completion")
	}
	var marks, starts int
	if err := st.Pool().QueryRow(ctx, `select count(*) from issue_releases`).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start'`).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if marks != 1 || starts != 0 {
		t.Fatalf("failed completion lost provenance: marks=%d starts=%d", marks, starts)
	}
}

func historicalRecoveryOutbox(t *testing.T) (*outbox, *store.Store) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	r := &outbox{pool: st.Pool(), records: record.NewStore(), trees: st, project: "legion", dispatchProject: "LEGION",
		log: quietLogger(), now: time.Now, supervisor: &supervisor{store: st}}
	return r, st
}

func seedHistoricalRecoveryClaim(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.Pool().Exec(ctx, `insert into issues (key,tree,project,title,phase,generation,tree_generation,status,rank,last_dispatch_seq)
		values ('LEGION-208','LEGION-208','LEGION','kept','implementing',9,3,'in_progress','A',1);
		insert into claims (token,project,tree,issue,role,generation,session,session_file,state,suspended_by,serving_generation,launch_failures,prompt_failures,prompt_retires,uncertain_streak)
		values ('legion-legion-legion-208-architect','legion','LEGION-208','LEGION-208','architect',27,'kept-session','','suspended','released',3,0,0,0,0)`); err != nil {
		t.Fatal(err)
	}
}

func seedHistoricalRecoveryMark(t *testing.T, st *store.Store, committed bool) {
	t.Helper()
	ctx := context.Background()
	var first, last int64
	if err := st.Pool().QueryRow(ctx, `insert into outbox (kind,issue,payload,attempts,next_at,last_error) values
		('supervise','LEGION-208','{"op":"release","tree":"LEGION-208","role":"architect","generation":9}',0,now(),'') returning id`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `insert into outbox (kind,issue,payload,attempts,next_at,last_error) values
		('issue_release','LEGION-208','{"tree":"LEGION-208","generation":9,"treeGeneration":3}',0,now(),'') returning id`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issue_releases (project,issue,generation,first_row,boundary_row,last_row,started_row,role,suspended,marked_at,committed)
		values ('legion','LEGION-208',9,$1,$1,$2,0,'architect',array['legion-legion-legion-208-architect'],now(),$3)`, first, last, committed); err != nil {
		t.Fatal(err)
	}
}
