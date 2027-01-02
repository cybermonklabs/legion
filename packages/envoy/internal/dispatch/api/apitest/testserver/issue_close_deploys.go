//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	CloseDeployProgram = "delivery"
	CloseDeployActor   = `{"kind":"system","id":"rollback-floor"}`

	closeDeployRun = int64(8401)

	floorProgramLock = `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
	floorRunUpsert   = `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, case when $9::bool then null else now() end)
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at,
				fanned_out_at = case when $9::bool then null else deploys.fanned_out_at end,
				fan_out_cursor = case when $9::bool then null else deploys.fan_out_cursor end`
)

func FloorRecord(ctx context.Context, database *store.Store, statement string, args ...any) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := store.ExecLockWait(ctx, tx, floorProgramLock, apitest.CloseRepo, CloseDeployProgram); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, args...)
		return err
	})
}

func FloorRecordRun(ctx context.Context, database *store.Store, commit string, at time.Time) error {
	return FloorRecord(ctx, database, floorRunUpsert, apitest.CloseRepo, commit, at, closeDeployRun, 1, "", CloseDeployActor, at, true)
}

type BatchStatementHook func(sql string)

func (BatchStatementHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (BatchStatementHook) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (hook BatchStatementHook) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		hook(queued.SQL)
	}
	return ctx
}

func (BatchStatementHook) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (BatchStatementHook) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type CloseDeployRig struct {
	*AfterMergeRig
	Key string
}

func LiveDeployCheck(program string) string {
	attribute := ""
	if program != "" {
		attribute = fmt.Sprintf(" program=%q", program)
	}
	return ":::check{#live when=\"after_merge\" subject=\"production\"" + attribute + "}\nThe deployed program answers.\n:::\n"
}

func NewCloseDeployRig(t *testing.T, program string, sampled, exact bool) CloseDeployRig {
	t.Helper()
	return NewCloseDeployRigWithSource(t, nil, program, sampled, exact)
}

// NewCloseDeployRigWithSource is NewCloseDeployRig on a server that reads GitHub through source alone,
// without the App (NewAfterMergeRigWithSource); a nil source is the App.
func NewCloseDeployRigWithSource(t *testing.T, source githubapp.RepositoryTokenSource, program string, sampled, exact bool) CloseDeployRig {
	t.Helper()
	rig := CloseDeployRig{AfterMergeRig: NewAfterMergeRigWithSource(t, source)}
	checks := LiveDeployCheck(program)
	if exact {
		checks += "\n:::check{#branch when=\"after_merge\"}\nThe repaired gateway answers.\n:::\n"
	}
	rig.Key = rig.Issue(t, "A close that reads the live deploy", checks)
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 31, apitest.HeadCommit, rig.Key, "main", apitest.AfterMergeM)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, 31)
	rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	if sampled {
		if err := FloorRecordRun(t.Context(), rig.Database, apitest.AfterMergeC1, apitest.DatabaseClock(t, rig.Database).Add(-time.Minute)); err != nil {
			t.Fatalf("record the sampled deploy: %v", err)
		}
	}
	rig.Record(t, rig.Key, "live", "tester", "pass", apitest.AfterMergeC1)
	if exact {
		fail := apitest.RecordBranchResultAsPerson(t, rig.Handler, rig.Key, "bob",
			apitest.ResultBody("branch", "fail", apitest.AfterMergeC1, map[string]any{"failed": 1, "run_branch": "main"})).ID
		pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, rig.Key, "bob",
			apitest.ResultBody("branch", "pass", apitest.AfterMergeC1, map[string]any{"run_branch": "main"})).ID
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+pass+"/supersession",
			apitest.SupersessionBody(fail, "The second measurement repeats the check after a change to its environment."), "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("annotate the result: %d %s", response.Code, response.Body)
		}
	}
	read, err := issuekit.Of(rig.Served.Server).ReadVerifiedCloseChecks(t.Context(), rig.Key)
	if err != nil {
		t.Fatal(err)
	}
	sample, branches := issuekit.VerifiedCloseDeploysForTest(read, apitest.CloseRepo), issuekit.VerifiedCloseReadsExactBranchesForTest(read)
	if !sample.Held || sample.Implicit != (program == "") || (len(sample.Deploys) != 0) != sampled || branches != exact {
		t.Fatalf("the close samples the deploys %+v and exact branches: %t, want implicit %t, sampled %t and exact %t",
			sample, branches, program == "", sampled, exact)
	}
	return rig
}

func (rig CloseDeployRig) Serve(t *testing.T, hook BatchStatementHook) (*api.ServerForTest, http.Handler, storetest.CurrentPID) {
	t.Helper()
	config := rig.Database.Pool.Config()
	if hook != nil {
		config.ConnConfig.Tracer = hook
	}
	return OneConnectionServerOn(t, rig.Served.Deps, config)
}

func AdvisoryKeyHolders(t *testing.T, database *store.Store, keys ...string) []uint32 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select pid from pg_locks
		where locktype = 'advisory' and granted
			and database = (select oid from pg_database where datname = current_database())
			and (classid::bigint << 32 | objid::bigint) in (select hashtextextended(key, 0) from unnest($1::text[]) key)`, keys)
	if err != nil {
		t.Fatalf("read the holders of %v: %v", keys, err)
	}
	holders, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
	if err != nil {
		t.Fatalf("read the holders of %v: %v", keys, err)
	}
	return holders
}

func RecordNewerDeploy(t *testing.T, database *store.Store) <-chan error {
	t.Helper()
	at := apitest.DatabaseClock(t, database)
	recorded := make(chan error, 1)
	go func() {
		_, _, err := delivery.RecordDeploy(context.Background(), database.Pool, events.NewBroker(), model.Deploy{
			Repo: apitest.CloseRepo, Program: CloseDeployProgram, Commit: apitest.AfterMergeC2, DeployedAt: at,
			RecordedBy: model.Actor{Kind: "system", ID: "deploy-recorder"},
		})
		recorded <- err
	}()
	return recorded
}
