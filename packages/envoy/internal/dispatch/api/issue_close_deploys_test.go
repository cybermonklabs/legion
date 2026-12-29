package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	closeDeployProgram = "delivery"
	closeDeployRun     = int64(8401)
	closeDeployActor   = `{"kind":"system","id":"rollback-floor"}`

	floorProgramLock = `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
	floorRunUpsert   = `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, case when $9::bool then null else now() end)
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at,
				fanned_out_at = case when $9::bool then null else deploys.fanned_out_at end,
				fan_out_cursor = case when $9::bool then null else deploys.fan_out_cursor end`
	floorRouteInsert = `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
			values ($1, $2, $3, $4, 'route', $5, $6, null)`
	floorFanOutSelect = `select id from deploys
			where fanned_out_at is null order by id limit 1 for no key update skip locked`
)

func floorRecord(ctx context.Context, database *store.Store, statement string, args ...any) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := store.ExecLockWait(ctx, tx, floorProgramLock, closeRepo, closeDeployProgram); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement, args...)
		return err
	})
}

func floorRecordRun(ctx context.Context, database *store.Store, commit string, at time.Time) error {
	return floorRecord(ctx, database, floorRunUpsert, closeRepo, commit, at, closeDeployRun, 1, "", closeDeployActor, at, true)
}

func floorFanOut(ctx context.Context, database *store.Store, issue string, selected func()) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var deploy int64
		if err := tx.QueryRow(ctx, floorFanOutSelect).Scan(&deploy); err != nil {
			return fmt.Errorf("select the deploy that owes events: %w", err)
		}
		selected()
		broker := events.NewBroker()
		owner := model.Event{IssueKey: &issue}
		if err := broker.LockOwners(ctx, tx, owner); err != nil {
			return err
		}
		owner.Type, owner.Actor = "deploy.recorded", model.Actor{Kind: "system", ID: "rollback-floor"}
		owner.Payload = map[string]any{"repo": closeRepo, "program": closeDeployProgram}
		if _, err := broker.Append(ctx, tx, owner); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update deploys set fanned_out_at = now(), fan_out_cursor = null where id = $1`, deploy)
		return err
	})
}

type batchStatementHook func(sql string)

func (batchStatementHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (batchStatementHook) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (hook batchStatementHook) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		hook(queued.SQL)
	}
	return ctx
}

func (batchStatementHook) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (batchStatementHook) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func locksTheProgramSet(sql string) bool {
	return strings.Contains(sql, "deploy-program-set:")
}

type closeDeployRig struct {
	*afterMergeRig
	issue string
}

func newCloseDeployRig(t *testing.T, program string, sampled, exact bool) closeDeployRig {
	t.Helper()
	rig := closeDeployRig{afterMergeRig: newAfterMergeRig(t)}
	attribute := ""
	if program != "" {
		attribute = fmt.Sprintf(" program=%q", program)
	}
	checks := ":::check{#live when=\"after_merge\" subject=\"production\"" + attribute + "}\nThe deployed program answers.\n:::\n"
	if exact {
		checks += "\n:::check{#branch when=\"after_merge\"}\nThe repaired gateway answers.\n:::\n"
	}
	rig.issue = rig.afterMergeRig.issue(t, "A close that reads the live deploy", checks)
	writeKnownMergeOnBase(t, rig.database, closeRepo, 31, headCommit, rig.issue, "main", afterMergeM)
	verifyFixturePullRepository(t, rig.database, closeRepo, 31)
	rig.github.carry("main", afterMergeM, afterMergeC1, afterMergeC2)
	rig.github.hold(afterMergeM, afterMergeC1, afterMergeC2)
	if sampled {
		if err := floorRecordRun(t.Context(), rig.database, afterMergeC1, time.Now().Add(-time.Minute)); err != nil {
			t.Fatalf("record the sampled deploy: %v", err)
		}
	}
	rig.record(t, rig.issue, "live", "tester", "pass", afterMergeC1)
	if exact {
		fail := recordBranchResultAsPerson(t, rig.handler, rig.issue, "bob",
			resultBody("branch", "fail", afterMergeC1, map[string]any{"failed": 1, "run_branch": "main"})).ID
		pass := recordBranchResultAsPerson(t, rig.handler, rig.issue, "bob",
			resultBody("branch", "pass", afterMergeC1, map[string]any{"run_branch": "main"})).ID
		annotateTestResult(t, rig.handler, pass, fail)
	}
	read, err := rig.served.readVerifiedCloseChecks(t.Context(), rig.issue)
	if err != nil {
		t.Fatal(err)
	}
	if deploys, held := read.deploys[closeRepo]; !held || deploys.implicit != (program == "") || (len(deploys.before) != 0) != sampled || read.readsExactBranches() != exact {
		t.Fatalf("the close samples the deploys %+v and the exact branches %v, want implicit %t, sampled %t and exact %t",
			read.deploys, read.exactCommits, program == "", sampled, exact)
	}
	return rig
}

func (rig closeDeployRig) serve(t *testing.T, hook batchStatementHook) (*server, http.Handler, uint32) {
	t.Helper()
	config := rig.database.Pool.Config()
	if hook != nil {
		config.ConnConfig.Tracer = hook
	}
	return oneConnectionServerOn(t, rig.served.deps, config)
}

func (rig closeDeployRig) startClose(t *testing.T, ctx context.Context, handler http.Handler) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return startJSONRequest(t, ctx, handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": readMarkedIssueState(t, rig.database, rig.issue).lastSeq,
	})
}

func (rig closeDeployRig) pauseAtCommit(t *testing.T) (ctx context.Context, reached <-chan struct{}, release func()) {
	t.Helper()
	paused, resumed := make(chan struct{}), make(chan struct{})
	pause := sync.OnceFunc(func() { close(paused) })
	release = sync.OnceFunc(func() { close(resumed) })
	t.Cleanup(release)
	return store.WithBeforeCommit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var closed bool
		if err := tx.QueryRow(ctx, `select exists (select from issue_close_requests where issue_key = $1)`, rig.issue).Scan(&closed); err != nil || !closed {
			return err
		}
		pause()
		<-resumed
		return nil
	}), paused, release
}

func (rig closeDeployRig) currentDeploy(t *testing.T) displaymodel.Deploy {
	t.Helper()
	deploys, err := delivery.CurrentDeploys(t.Context(), rig.database.Pool, closeRepo)
	if err != nil || len(deploys) != 1 {
		t.Fatalf("the current deploys are %+v, %v: want one", deploys, err)
	}
	return deploys[0]
}

func TestACloseThatReadsDeploysWaitsForItsOwnerWithNoTransactionID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, program    string
		sampled, several bool
	}{
		{"it names its program", closeDeployProgram, true, false},
		{"it names no program", "", true, false},
		{"no program is sampled", "", false, false},
		{"several programs are sampled", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, tc.program, tc.sampled, false)
			if tc.several {
				seedExec(t, rig.database, "another sampled program", `insert into deploys
					(repo, program, commit_sha, deployed_at, source, url, recorded_by, fanned_out_at)
					values ($1, 'worker', $2, clock_timestamp() - interval '1 minute', 'route', '', $3, null)`,
					closeRepo, afterMergeC1, closeDeployActor)
			}
			_, handler, pid := rig.serve(t, nil)
			holder := holdKeyOwner(t, rig.database, rig.issue)
			defer holder.Release()
			answered := rig.startClose(t, t.Context(), handler)
			if response, early := storetest.WaitForQueuedBehind(t, holder.Tx, pid, answered); early {
				t.Fatalf("the close answered %d %s before it waited for its owner", response.Code, response.Body)
			}
			if holds, err := storetest.HoldsTransactionID(t.Context(), rig.database, pid); err != nil || holds {
				t.Errorf("while the close waits for its owner, its backend holds a transaction id: %t, %v; want none", holds, err)
			}
			holder.Release()
			response := testwait.Receive(t, "the close once its owner is free", answered)
			if tc.sampled && !tc.several {
				wantClosed(t, response, closeOutcomeClosed)
			} else {
				wantCloseRefused(t, response, apicode.CloseCheckPending, "live")
			}
		})
	}
}

func TestAnExactCloseThatReadsDeploysAsksForItsOwnerWithNoTransactionID(t *testing.T) {
	t.Parallel()
	rig := newCloseDeployRig(t, "", true, true)
	var pid uint32
	var asks atomic.Int32
	deploysLocked := false
	askedAgain := make(chan struct{})
	_, handler, backend := rig.serve(t, func(sql string) {
		switch {
		case locksTheProgramSet(sql):
			deploysLocked = true
		case deploysLocked && sql == store.OwnerLockStatement:
			deploysLocked = false
			if holds, err := storetest.HoldsTransactionID(context.Background(), rig.database, pid); err != nil || holds {
				t.Errorf("as the exact close asks for its owner, its backend holds a transaction id: %t, %v; want none", holds, err)
			}
			if asks.Add(1) == 2 {
				close(askedAgain)
			}
		}
	})
	pid = backend
	holder := holdKeyOwner(t, rig.database, rig.issue)
	defer holder.Release()
	answered := rig.startClose(t, t.Context(), handler)
	testwait.Receive(t, "the exact close to ask for its held owner again", askedAgain)
	holder.Release()
	wantClosed(t, testwait.Receive(t, "the exact close once its owner is free", answered), closeOutcomeClosed)
}

func TestTheRollbackFloorsRecorderWaitsForACloseThatSampledItsProgram(t *testing.T) {
	t.Parallel()
	t.Log("A program that no deploy was ever recorded for is no sampled program, and this test says nothing about its first deploy.")
	for _, tc := range []struct {
		name   string
		record func(ctx context.Context, database *store.Store, at time.Time) error
	}{
		{"it updates the sampled row", func(ctx context.Context, database *store.Store, at time.Time) error {
			return floorRecordRun(ctx, database, afterMergeC2, at)
		}},
		{"it inserts a newer row of the sampled program", func(ctx context.Context, database *store.Store, at time.Time) error {
			return floorRecord(ctx, database, floorRouteInsert, closeRepo, closeDeployProgram, afterMergeC2, at, "", closeDeployActor)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, "", true, false)
			sampled := rig.currentDeploy(t)
			_, handler, closePID := rig.serve(t, nil)
			ctx, atCommit, release := rig.pauseAtCommit(t)
			defer release()
			answered := rig.startClose(t, ctx, handler)
			testwait.Receive(t, "the close to compare its deploys and reach its commit", atCommit)
			recorder, recorderPID := oneConnectionStoreOn(t, rig.database.Pool.Config())
			recorded := make(chan error, 1)
			go func() { recorded <- tc.record(context.Background(), recorder, time.Now()) }()
			if err, early := storetest.WaitForQueuedBehindBackend(t, rig.database, closePID, recorderPID, recorded); early {
				t.Fatalf("the recorder wrote (%v) between the close's comparison and its commit: the current deploy is %+v, and the close compared %+v",
					err, rig.currentDeploy(t), sampled)
			}
			if held := rig.currentDeploy(t); held.ID != sampled.ID || held.Commit != sampled.Commit || !held.DeployedAt.Equal(sampled.DeployedAt) {
				t.Fatalf("the current deploy is %+v before the close commits, and the close compared %+v", held, sampled)
			}
			release()
			wantClosed(t, testwait.Receive(t, "the close", answered), closeOutcomeClosed)
			if err := testwait.Receive(t, "the recorder after the close", recorded); err != nil {
				t.Fatal(err)
			}
			if held := rig.currentDeploy(t); held.Commit != afterMergeC2 {
				t.Fatalf("the current deploy is %+v after the recorder, want %s", held, afterMergeC2)
			}
		})
	}
}

func TestACloseAndTheRollbackFloorsDeployFanOutBothFinish(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name  string
		exact bool
	}{{"an ordinary close", false}, {"an exact close", true}} {
		serve := func(t *testing.T) (rig closeDeployRig, handler http.Handler, closePID uint32, tries *atomic.Int32) {
			t.Helper()
			rig = newCloseDeployRig(t, "", true, kind.exact)
			served, handler, closePID := rig.serve(t, nil)
			tries = &atomic.Int32{}
			served.afterIssueLoad = func(context.Context, string) { tries.Add(1) }
			return rig, handler, closePID, tries
		}
		finish := func(t *testing.T, rig closeDeployRig, response *httptest.ResponseRecorder, fanned <-chan error, tries *atomic.Int32) {
			t.Helper()
			if err := testwait.Receive(t, "the fan-out", fanned); err != nil {
				t.Errorf("the fan-out failed beside the close: %v", err)
			}
			wantClosed(t, response, closeOutcomeClosed)
			if got := tries.Load(); got != 1 {
				t.Errorf("the close took %d tries, want 1", got)
			}
			var announced int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'deploy.recorded'`,
				rig.issue).Scan(&announced); err != nil || announced != 1 {
				t.Errorf("the fan-out announced the deploy %d times, %v: want once", announced, err)
			}
		}
		t.Run(kind.name+" after the fan-out", func(t *testing.T) {
			t.Parallel()
			rig, handler, closePID, tries := serve(t)
			fanOut, fanOutPID := oneConnectionStoreOn(t, rig.database.Pool.Config())
			selected, resumed := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resumed) })
			t.Cleanup(release)
			fanned := make(chan error, 1)
			go func() {
				fanned <- floorFanOut(context.Background(), fanOut, rig.issue, func() {
					close(selected)
					<-resumed
				})
			}()
			testwait.Receive(t, "the fan-out to lock its deploy row", selected)
			answered := rig.startClose(t, t.Context(), handler)
			response, early := storetest.WaitForQueuedBehindBackend(t, rig.database, fanOutPID, closePID, answered)
			release()
			if !early {
				t.Error("the close waited for the deploy row that the fan-out holds")
				response = testwait.Receive(t, "the close once the fan-out goes on", answered)
			}
			finish(t, rig, response, fanned, tries)
		})
		t.Run(kind.name+" before the fan-out", func(t *testing.T) {
			t.Parallel()
			rig, handler, closePID, tries := serve(t)
			fanOut, fanOutPID := oneConnectionStoreOn(t, rig.database.Pool.Config())
			ctx, atCommit, release := rig.pauseAtCommit(t)
			defer release()
			answered := rig.startClose(t, ctx, handler)
			testwait.Receive(t, "the close to hold its owner at its commit", atCommit)
			fanned := make(chan error, 1)
			go func() { fanned <- floorFanOut(context.Background(), fanOut, rig.issue, func() {}) }()
			if err, early := storetest.WaitForQueuedBehindBackend(t, rig.database, closePID, fanOutPID, fanned); early {
				t.Fatalf("the fan-out ended (%v) before it waited for the owner that the close holds", err)
			}
			release()
			finish(t, rig, testwait.Receive(t, "the close", answered), fanned, tries)
		})
	}
}

func TestACloseWhoseDeployChangesAtEachTryStopsAfterThree(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct {
		name  string
		exact bool
	}{{"an ordinary close", false}, {"an exact close", true}} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, "", true, kind.exact)
			served, handler, _ := rig.serve(t, func(sql string) {
				if !locksTheProgramSet(sql) {
					return
				}
				if err := floorRecordRun(context.Background(), rig.database, afterMergeC2, time.Now()); err != nil {
					t.Errorf("record a deploy before the close holds its program: %v", err)
				}
			})
			var tries atomic.Int32
			served.afterIssueLoad = func(context.Context, string) { tries.Add(1) }
			response := testwait.Receive(t, "the close", rig.startClose(t, t.Context(), handler))
			wantCloseError(t, response, apicode.IssueChecksChanged)
			if got := tries.Load(); got != closeCheckAttempts {
				t.Errorf("the close took %d tries, want %d", got, closeCheckAttempts)
			}
		})
	}
}

func TestAnOrdinaryCloseRechecksADeployRecordedWhileItsProjectIsHeld(t *testing.T) {
	t.Parallel()
	for _, program := range []string{closeDeployProgram, ""} {
		t.Run("program="+program, func(t *testing.T) {
			t.Parallel()
			rig := newCloseDeployRig(t, program, true, false)
			_, handler, closePID := rig.serve(t, nil)
			holder, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if err := store.LockOwner(t.Context(), holder, store.ProjectOwner(afterMergeProject)); err != nil {
				t.Fatal(err)
			}
			recorder, recorderPID := oneConnectionStoreOn(t, rig.database.Pool.Config())
			recorded := make(chan error, 1)
			go func() {
				_, _, err := delivery.RecordDeploy(t.Context(), recorder.Pool, events.NewBroker(), displaymodel.Deploy{
					Repo: closeRepo, Program: closeDeployProgram, Commit: afterMergeC2, DeployedAt: time.Now(),
					RecordedBy: model.Actor{Kind: "system", ID: "deploy-test"},
				})
				recorded <- err
			}()
			if err, early := storetest.WaitForQueuedBehind(t, holder, recorderPID, recorded); early {
				t.Fatalf("the recorder answered %v before it waited for the project's owner", err)
			}
			answered := startJSONRequest(t, t.Context(), handler, http.MethodPatch, "/api/v1/issues/"+rig.issue, map[string]any{"status": "done"})
			if response, early := storetest.WaitForQueuedBehind(t, holder, closePID, answered); early {
				t.Fatalf("the close answered %d %s before the project was released", response.Code, response.Body)
			}
			if holds, err := storetest.HoldsTransactionID(t.Context(), rig.database, closePID); err != nil || holds {
				t.Errorf("the waiting close holds a transaction id: %t, %v; want none", holds, err)
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the recorder after the project is free", recorded); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "the ordinary close after the deploy commits", answered)
			closeCheckStatus(t, rig.database, rig.issue, "triage", false)
			closeCheckRefusal(t, response, http.StatusConflict, closeCheckNotPassing, "live")
			rig.record(t, rig.issue, "live", "tester", "pass", afterMergeC2)
			requireTaken(t, "close after the new deploy passes", closeCheckPatch(t, handler, rig.issue, "done"), http.StatusOK)
			closeCheckStatus(t, rig.database, rig.issue, "done", true)
		})
	}
}

func TestAStatusChangeRechecksEachIssuesDeployAfterItsEarlierStepCommits(t *testing.T) {
	t.Parallel()
	rig := newCloseDeployRig(t, "", true, false)
	parent := issueOfProject(t, rig.handler, afterMergeProject, "Parent closed with its children", "Context\n")
	first := issueOfProject(t, rig.handler, afterMergeProject, "Child closed before the deploy", "Context\n")
	for _, link := range []struct{ child, parent string }{{rig.issue, parent}, {first, rig.issue}} {
		requireTaken(t, "put the issues in a chain", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+link.child,
			map[string]any{"parent": link.parent}, "alice"), http.StatusOK)
	}
	served, handler, closePID := rig.serve(t, nil)
	firstCommitted, resumed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resumed) })
	defer release()
	served.statusChangeAfterStep = func(_ context.Context, step int) {
		if step == 0 {
			close(firstCommitted)
			<-resumed
		}
	}
	path := "/api/v1/issues/" + parent + "/status-change"
	body := map[string]any{"status": "done", "include_children": true}
	answered := startJSONRequest(t, t.Context(), handler, http.MethodPost, path, body)
	testwait.Receive(t, "the first issue to close", firstCommitted)
	closeCheckStatus(t, rig.database, first, "done", true)
	holder, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := store.LockOwner(t.Context(), holder, store.ProjectOwner(afterMergeProject)); err != nil {
		t.Fatal(err)
	}
	recorder, recorderPID := oneConnectionStoreOn(t, rig.database.Pool.Config())
	recorded := make(chan error, 1)
	go func() {
		_, _, err := delivery.RecordDeploy(t.Context(), recorder.Pool, events.NewBroker(), displaymodel.Deploy{
			Repo: closeRepo, Program: closeDeployProgram, Commit: afterMergeC2, DeployedAt: time.Now(),
			RecordedBy: model.Actor{Kind: "system", ID: "deploy-test"},
		})
		recorded <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, recorderPID, recorded); early {
		t.Fatalf("the recorder answered %v before it waited for the project's owner", err)
	}
	release()
	if response, early := storetest.WaitForQueuedBehind(t, holder, closePID, answered); early {
		t.Fatalf("the status change answered %d %s before the project was released", response.Code, response.Body)
	}
	if holds, err := storetest.HoldsTransactionID(t.Context(), rig.database, closePID); err != nil || holds {
		t.Errorf("the next step holds a transaction id while waiting: %t, %v; want none", holds, err)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the recorder after the project is free", recorded); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the status change after the deploy commits", answered)
	closeCheckStatus(t, rig.database, rig.issue, "triage", false)
	closeCheckStatus(t, rig.database, parent, "triage", false)
	closeCheckRefusal(t, response, http.StatusConflict, closeCheckNotPassing, "live")
	if got, want := changedOf(t, response), []string{first + " done under " + rig.issue}; !slices.Equal(got, want) {
		t.Errorf("the refused status change names %v, want exactly %v", got, want)
	}
	served.statusChangeAfterStep = nil
	rig.record(t, rig.issue, "live", "tester", "pass", afterMergeC2)
	response = dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
	requireTaken(t, "repeat the status change after the new deploy passes", response, http.StatusOK)
	if got, want := changedOf(t, response), []string{rig.issue + " done under " + parent, parent + " done under "}; !slices.Equal(got, want) {
		t.Errorf("the repeated status change names %v, want exactly %v", got, want)
	}
	closeCheckStatus(t, rig.database, rig.issue, "done", true)
	closeCheckStatus(t, rig.database, parent, "done", true)
}
