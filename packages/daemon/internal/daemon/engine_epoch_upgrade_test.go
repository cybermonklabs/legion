package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const engineEpochMigration = 20261223132952

func TestEpochUpgradePreservesHistoricalRunAndClaimLaunchIdentities(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_engine_epoch_upgrade"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return m.Version == engineEpochMigration || m.Version == 20261223213027
	}))
	pool := st.Pool()
	const issue = "LEGION-29"
	token := string(mustClaimToken(t, issue, claim.RoleImplementer))
	recordtest.Seed(t, pool, record.Issue{Key: issue, Tree: issue, Project: "LEGION", Title: issue, Generation: 8,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "in_progress"}, phase.Implementing)
	for _, seed := range []string{
		`insert into engine_issues (issue_key,project,status,revision,run_epoch,mode,mode_epoch,legion,applied_event_seq)
		 values ($1,'LEGION','in_progress',51,3,'a2',1,true,31)`,
		`insert into step_starts (issue,generation,task,kind,place,starts,claim,started_at,run,entry,branch,role)
		 select $1,g,'migration-probe','step',2,1,'old-token',now(),'ended',0,'legion/LEGION-29','implementer' from unnest(array[6,7,8]) g`,
		`insert into outbox (issue,kind,payload,next_at,created_at,attempts,last_error)
		 select $1,'role_message',jsonb_build_object('role','legion-legion-legion-29-implementer','body','ready after upgrade'),now(),now(),0,''`,
	} {
		if _, err := pool.Exec(ctx, seed, issue); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into claims (token,project,tree,issue,role,state,generation,serving_generation,
		session,session_file,launch_failures,prompt_failures,prompt_retires,uncertain_streak)
		values ($2,'legion',$1,$1,'implementer','ready',19,8,'current-session','',0,0,0,0)`, issue, token); err != nil {
		t.Fatal(err)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 2 {
		t.Fatalf("epoch migrations applied %d steps, error %v; want two", applied, err)
	}
	var launches, epoch int64
	if err := pool.QueryRow(ctx, `select generation,run_epoch from claims where token=$1`, token).Scan(&launches, &epoch); err != nil || launches != 19 || epoch != 3 {
		t.Fatalf("claim launches %d, epoch %d, error %v; want 19 and 3", launches, epoch, err)
	}
	var keys, epochs []int64
	if err := pool.QueryRow(ctx, `select array_agg(generation order by generation),array_agg(run_epoch order by generation)
		from step_starts where issue=$1 and task='migration-probe'`, issue).Scan(&keys, &epochs); err != nil || !slices.Equal(keys, []int64{6, 7, 8}) || !slices.Equal(epochs, []int64{0, 0, 3}) {
		t.Fatalf("legacy keys %v, epochs %v, error %v; want two distinct historical keys and one current epoch", keys, epochs, err)
	}
	var row int64
	if err := pool.QueryRow(ctx, `select id from outbox where issue=$1 and kind='role_message'`, issue).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, claimed, err := record.NewStore().ClaimRow(ctx, tx, row, time.Now(), time.Minute)
		if err == nil && !claimed {
			t.Error("the A2 role message of the upgraded issue could not take a lease")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
