package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type barrierRig struct {
	st     *store.Store
	pool   *store.Pool
	runner *outbox
	w      *workflowRuntime
}

func newBarrierRig(t *testing.T) *barrierRig {
	t.Helper()
	st := testpg.CloneStore(t, "legion_writer_barrier")
	pool := st.Pool()
	records := record.NewStore()
	return &barrierRig{st: st, pool: pool,
		runner: &outbox{log: quietLogger(), pool: pool, records: records, trees: st, project: "legion", dispatchProject: "LEGION", now: time.Now},
		w:      &workflowRuntime{pool: pool, records: records, log: quietLogger(), dispatchProject: "LEGION", repositories: &repositories{}},
	}
}

type writerRow struct {
	name    string
	prepare func(t *testing.T) (*store.Pool, func(context.Context) error)
}

func onBarrierRig(name string, setup func(*testing.T, *barrierRig), write func(context.Context, *barrierRig) error) writerRow {
	return writerRow{name: name, prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		rig := newBarrierRig(t)
		if setup != nil {
			setup(t, rig)
		}
		return rig.pool, func(ctx context.Context) error { return write(ctx, rig) }
	}}
}

func withWorkflowEngine(_ *testing.T, rig *barrierRig) {
	rig.w.engine = workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
}

func withWorkflowCore(_ *testing.T, rig *barrierRig) {
	rig.w.engine = workflow.New(rig.w.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), rig.w.workflowCore)
}

func onOwner(name string, open func(*testing.T) *ownerRig) writerRow {
	return writerRow{name: name, prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		rig := open(t)
		return rig.db, func(context.Context) error { return rig.run(t) }
	}}
}

func inRunnerStandIn(ctx context.Context, rig *barrierRig, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(pg.InClass(ctx, pg.ClassFacts), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		treelock.HeldOf(ctx).MarkRunner()
		return write(ctx, tx)
	})
}

func inPlainTransaction(ctx context.Context, rig *barrierRig, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(pg.InClass(ctx, pg.ClassFacts), rig.pool, write)
}

var barrierClaim = supervise.Claim{Token: claim.Token("barrier-claim"), Project: testpg.Project, Tree: "TEST-1", Issue: "TEST-1",
	Role: claim.RoleImplementer, Generation: 1, TreeEpoch: 1}

func barrierConsumers(t *testing.T, pool *store.Pool) (jetstream.JetStream, *intake.Consumers) {
	t.Helper()
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: time.Second, NakDelay: time.Millisecond, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the writer rows"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the writer rows"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return js, consumers
}

func consumeUntil(ctx context.Context, consumers *intake.Consumers, handled <-chan struct{}, handlers ...intake.Handler) error {
	run, stop := context.WithCancel(ctx)
	defer stop()
	ran := make(chan error, 1)
	go func() { ran <- consumers.Run(run, handlers...) }()
	ended := func() error {
		stop()
		if err := <-ran; err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		return ctx.Err()
	}
	select {
	case <-handled:
		return ended()
	case err := <-ran:
		return err
	case <-ctx.Done():
		return ended()
	}
}

func checksThroughTheConsumer(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	pool := testpg.CloneStore(t, "legion_writer_barrier").Pool()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: "CAPTURE-1", Tree: "CAPTURE-1", Project: "CAPTURE", Title: "widgets",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets"}, phase.Implementing); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 7, Branch: "legion/CAPTURE-1",
			HeadSHA: "f2f134541b30dfa5160a5d1ce5e17b76c967c661", State: record.PullRequestOpen, Generation: 1})
	}); err != nil {
		t.Fatalf("record CAPTURE-1's pull request acme/widgets#7: %v", err)
	}
	js, consumers := barrierConsumers(t, pool)
	group := func(names ...string) map[string]any { return map[string]any{"count": len(names), "checks": names} }
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": "acme/widgets", "number": "7", "sha": "f2f134541b30dfa5160a5d1ce5e17b76c967c661",
		"check_runs": []map[string]any{{"name": "unit", "id": 73}}, "generation": 1, "snapshot": "barrier-checks",
		"settled_at": time.Now().UnixMilli(), "failed": group(), "passed": group("unit"), "running": group(), "queued": group(),
		"cancelled": group(), "skipped": group(), "failing_checks": []any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]any{"event_id": "barrier-checks", "source": "github", "source_event_id": "barrier-checks",
		"topic": "checks", "dedupe_key": "barrier-checks", "issued_at": time.Now().UnixMilli(), "payload_summary": "checks settled",
		"payload": string(payload), "trace_id": "barrier-checks"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(context.Background(), "notifications.github.acme.widgets.pr.7.checks", envelope); err != nil {
		t.Fatalf("publish the checks settlement: %v", err)
	}
	handled := make(chan struct{})
	var once bool
	handler := applyFunc(func(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if _, ok := fact.(intake.PullRequestChecks); ok && !once {
			once = true
			close(handled)
		}
		return intake.Result{}, nil
	})
	return pool, func(ctx context.Context) error { return consumeUntil(ctx, consumers, handled, handler) }
}

func duplicateThroughTheConsumer(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	pool := testpg.CloneStore(t, "legion_writer_barrier").Pool()
	js, consumers := barrierConsumers(t, pool)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().MarkProcessed(ctx, tx, "dispatch", "dispatch-7")
		return err
	}); err != nil {
		t.Fatalf("mark the event applied: %v", err)
	}
	repo := "acme/widgets"
	ack, err := js.Publish(context.Background(), "notifications.dispatch.issue.CAPTURE-1.issue.updated",
		retainedIssueEnvelope(t, "CAPTURE-1", 7, 1, "todo", map[string]string{"kind": "user", "id": "a-person"}, &repo))
	if err != nil {
		t.Fatalf("publish the event again: %v", err)
	}
	none := applyFunc(func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) { return intake.Result{}, nil })
	return pool, func(ctx context.Context) error {
		handled := make(chan struct{})
		go func() {
			if testwait.Holds(testpg.BarrierWaitBound, testwait.Poll, func() bool {
				position, err := consumers.DispatchPosition(ctx)
				return err == nil && position.AckFloorStream >= int64(ack.Sequence)
			}) {
				close(handled)
			}
		}()
		return consumeUntil(ctx, consumers, handled, none)
	}
}

func listenerOK() outboxNotices { return &outboxPublisher{} }

func refusedNoReaderNotice(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	runner, id, _ := queueNoReaderNotice(t, newListenerStandIn(t, 413, listenerTooLarge))
	queued, ok := outboxRowOf(t, runner.pool, id)
	if !ok {
		t.Fatalf("UNKNOWN: the outbox holds no row %d", id)
	}
	return runner.pool, func(ctx context.Context) error { return runner.runRow(ctx, queued) }
}

func deliveredConflictNotice(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	runner, id, _ := queueConflictNoticeOn(t, listenerOK())
	queued, ok := outboxRowOf(t, runner.pool, id)
	if !ok {
		t.Fatalf("UNKNOWN: the outbox holds no row %d", id)
	}
	return runner.pool, func(ctx context.Context) error { return runner.runRow(ctx, queued) }
}

func closeWaitWithWithdrawal(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	since := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	entered := since.Add(time.Minute)
	putOutboxIssue(t, pool, records, waitingIssue(t, since, record.StoredWait{Entered: entered,
		Withdrawn: []record.WaitWithdrawal{{ID: 3, Text: "the retry never stops", Reason: "same as defect 5", At: entered.Add(time.Hour)}},
		Defects:   []record.WaitReason{{ID: 5, Kind: record.DefectKindDefect, Text: "the cache never expires", Since: entered}}}))
	runner := &outbox{log: slog.New(slog.NewTextHandler(io.Discard, nil)), pool: pool, records: records,
		dispatch: &closeWaitBoard{outboxDispatch: &outboxDispatch{}}}
	row := mustOutboxRow(t, "LEGION-208", record.CloseWaitPublish{Generation: 3}, time.Now())
	row.ID = 81
	return pool, func(ctx context.Context) error { return runner.execute(ctx, row) }
}

func noReaderRecord(t *testing.T, write func(context.Context, *testing.T, *noReaderReholdRig) error) (*store.Pool, func(context.Context) error) {
	t.Helper()
	rig := newNoReaderReholdRig(t, false, nil)
	return rig.pool, func(ctx context.Context) error { return write(ctx, t, rig) }
}

func pauseThroughTheService(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	r := newPauseRig(t, claim.RoleArchitect)
	service, err := pause.New(pause.Options{Store: r.st, Records: record.NewStore(), Project: "LEGION", Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	return r.pool, func(ctx context.Context) error {
		_, err := service.Pause(ctx, pauseOperator, "a barrier row")
		return err
	}
}

func leftPodPass(t *testing.T) *ownerRig {
	t.Helper()
	rig := newLeftPodRig(t, true)
	return &ownerRig{db: rig.pool, run: func(*testing.T) error {
		rig.w.closeLeftPods(context.Background())
		return nil
	}}
}

func followedResolution(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	r, w, branches := newRuntimeCorrectionRig(t)
	w.consumers = correctionConsumers(t, r.pool)
	w.engine, w.admission = r.engine, r.admission
	if _, err := branches.Named(context.Background(), ghrepo.MustParse("acme/widgets")); err != nil {
		t.Fatalf("read the default branch of the recorded repository: %v", err)
	}
	w.dispatch.(*repositoryDispatch).listed = []dispatch.IssueSummary{{Key: correctionKey, Title: "root", Status: "in_progress",
		Rank: "A", HandedOver: true, LastSeq: 1, ResolvedRepo: "acme/tools"}}
	return r.pool, func(ctx context.Context) error {
		_, err := w.followListing(ctx, nil)
		return err
	}
}

func reconciled(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	rig := newReconcileRig(t)
	return rig.direct, rig.reconcile
}

func barrierPost(t *testing.T, pool *store.Pool, handler http.Handler, path string, request any, check func(context.Context, pgx.Tx) error) (*store.Pool, func(context.Context) error) {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return pool, func(ctx context.Context) error {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body)))
		if err := ctx.Err(); err != nil {
			return err
		}
		if response.Code != http.StatusOK {
			err := fmt.Errorf("POST %s = %d %s, want 200", path, response.Code, response.Body)
			t.Error(err)
			return err
		}
		if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, check); err != nil {
			t.Errorf("POST %s: %v", path, err)
			return err
		}
		return nil
	}
}

func reviewAssignmentThroughAPI(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	const key = "CAPTURE-1"
	rig := newBarrierRig(t)
	seedAssignedReview(t, rig.pool)
	sup, _ := newOutboxSupervisor(t, "capture", t.TempDir())
	grants := credential.New(nil)
	architect := noticeGrant(t, t.Context(), sup, grants, linkedIssue(t, rig.pool, key), claim.RoleArchitect)
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: sup, Project: "capture", DispatchProject: "CAPTURE", Pool: rig.pool,
		Record: rig.runner.records, Grants: grants, Tokens: outboxTokens{}, GitHubAPI: assignedPullsGitHub(t, assignedHead), Log: quietLogger(),
	}).Handler
	request := api.ReviewAssignRequest{GrantID: architect, Issue: key, Repo: "acme/widgets", PullRequest: 42, Head: assignedHead}
	return barrierPost(t, rig.pool, handler, "/legion/v1/reviews/assign", request, func(ctx context.Context, tx pgx.Tx) error {
		assignment, err := rig.runner.records.ReviewAssignmentOf(ctx, tx, key)
		if err != nil {
			return err
		}
		if assignment == nil || assignment.Repo != request.Repo || assignment.Number != request.PullRequest || assignment.Head != request.Head {
			return fmt.Errorf("saved review assignment = %+v, want %s#%d at %s", assignment, request.Repo, request.PullRequest, request.Head)
		}
		return nil
	})
}

func retainedReviewThroughAPI(t *testing.T) (*store.Pool, func(context.Context) error) {
	t.Helper()
	const key = "CAPTURE-1"
	const generation = 1
	const entry = 1
	rig := newBarrierRig(t)
	issue := record.Issue{Key: key, Tree: key, Project: "CAPTURE", Title: "Review the pinned input",
		Generation: generation, Status: "in_progress", Rank: "U", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
	now := time.Now()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	var run record.Run
	writeRecords(t, rig.pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.Reviewing}); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, generation, key, now, true); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: "barrier-review-plan", GivenBy: "owner", GivenAt: now}
		tasks := []record.PlanTask{
			{Issue: key, Generation: generation, Task: "input", PlanVersion: 1, State: record.TaskPassed,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
			{Issue: key, Generation: generation, Task: "join", PlanVersion: 1, State: record.TaskRunning,
				Needs: []string{"input"}, Merges: true, Place: place},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: generation, Task: "input", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			{Issue: key, Generation: generation, Task: "join", Position: 1, Role: "planner", Type: "planning", Agent: "planner"},
			{Issue: key, Generation: generation, Task: "join", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, key, generation, "input", ownHead); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, key, generation, "join", ownHead, map[string]string{"input": ownHead}); err != nil {
			return err
		}
		if _, err := records.AdvanceJoinAttempt(ctx, tx, key, generation, "join"); err != nil {
			return err
		}
		task, err := recordtest.TaskOf(ctx, tx, records, key, generation, "join")
		if err != nil {
			return err
		}
		run, err = records.StartRun(ctx, tx, task, place, record.RunStart{Claim: captureReviewClaim, StartedAt: now,
			Entry: record.RunEntry{Entry: entry}, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, generation, ref.Place(), ref.Starts()), Task: "join",
					Step: 2, Kind: record.PlaceStep, Role: "reviewer", Type: "review", Agent: string(captureReviewClaim),
					Generation: generation, StartedAt: &now}
			}})
		return err
	})
	sup, _ := newOutboxSupervisor(t, "capture", t.TempDir())
	reviewer, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
		Token: captureReviewClaim, Project: "capture", Tree: key, Issue: key, Role: claim.RoleReviewer,
		State: supervise.StateReady, Generation: 1, Session: "ses-retained-review", CapabilityHash: []byte("retained-review-fixture"),
		ServingGeneration: generation, GivenEntry: entry, ServedEntry: entry,
	})
	if err != nil {
		t.Fatal(err)
	}
	grants := credential.New(nil)
	grant, err := grants.Mint(reviewer.Claim())
	if err != nil {
		t.Fatal(err)
	}
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: sup, Project: "capture", DispatchProject: "CAPTURE", Pool: rig.pool,
		Record: rig.runner.records, Grants: grants, Log: quietLogger(),
	}).Handler
	receipt := record.RetainedReviewReceipt{
		RetainedReviewTarget: record.RetainedReviewTarget{ComparisonID: "CAPTURE-1/1/join/2/1/1/1", InputHead: ownHead, BaseRef: "main"},
		BaseHead:             ownHead, Result: record.RetainedReviewEqual,
	}
	request := api.RetainedReviewRequest{GrantID: grant.ID, RetainedReviewReceipt: receipt}
	return barrierPost(t, rig.pool, handler, "/legion/v1/reviews/retained-input", request, func(ctx context.Context, tx pgx.Tx) error {
		saved, err := rig.runner.records.RetainedReview(ctx, tx, run.Ref)
		if err != nil {
			return err
		}
		if saved == nil || *saved != receipt {
			return fmt.Errorf("saved retained review = %+v, want %+v", saved, receipt)
		}
		return nil
	})
}

var writerRows = []writerRow{
	{name: "API: assign review", prepare: reviewAssignmentThroughAPI},
	{name: "API: report retained review", prepare: retainedReviewThroughAPI},
	{name: "intake handler: a GitHub checks fact published to the consumer", prepare: checksThroughTheConsumer},
	{name: "intake handler: a redelivered applied fact (recordDuplicate)", prepare: duplicateThroughTheConsumer},
	onBarrierRig("supervise loop: a ClaimFailed", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "supervise", "barrier-failed", intake.ClaimFailed{})
		return err
	}),
	onBarrierRig("supervise loop: AdmitClaim", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.AdmitClaim(ctx, barrierClaim)
		return err
	}),
	onBarrierRig("supervise loop: the start authorization", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.st.CheckLaunch(ctx, barrierClaim)
	}),
	onBarrierRig("supervise loop: the end of a declared wait at a send (waitHolds)", withWorkflowEngine, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.w.waitHolds(ctx, barrierClaim, supervise.Delivery{})
		return err
	}),
	onBarrierRig("timer: the owed-pass timer's OwedPass", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := intake.ApplyFact(ctx, rig.pool, "owed-pass", "barrier-owed", intake.OwedPass{})
		return err
	}),
	onBarrierRig("outbox lane: the workflow core told an owed start reached its claim (owedTaskDelivered, the core's runner)", withWorkflowCore, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.owedTaskDelivered(ctx, barrierClaim.Issue, 1, time.Now())
	}),
	onBarrierRig("outbox lane: a workflow core point at its time (deliverCorePoint, the core's runner)", withWorkflowCore, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.deliverCorePoint(ctx, barrierClaim.Issue, record.CorePoint{Core: workflowcore.Name, Project: "LEGION", ID: 1,
			Obligation: record.ObligationRef{Kind: "work", Subject: barrierClaim.Issue, Episode: 1}, Point: "due"})
	}),
	{name: "outbox lane: conflictRoleMessage", prepare: deliveredConflictNotice},
	onBarrierRig("outbox lane: dropHandover", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.dropHandover(ctx, "TEST-1", record.StatusWrite{})
	}),
	{name: "outbox lane: closeWaitPublish", prepare: closeWaitWithWithdrawal},
	onBarrierRig("outbox lane: writeSettlement", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.writeSettlement(ctx, "TEST-1", 1, func(context.Context, pgx.Tx) error { return nil })
	}),
	onBarrierRig("outbox lane: settleNews", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.settleNews(ctx, record.OutboxRow{ID: 1, Issue: "TEST-1"}, "TEST-1")
	}),
	onBarrierRig("outbox lane: noReaderNoticeDelivered", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.runner.noReaderNoticeDelivered(ctx, record.OutboxRow{ID: 1, Issue: "TEST-1"}, record.Notice{Kind: record.WorkspaceNoReaderNotice}, "barrier-mark")
	}),
	{name: "outbox lane: the end of a no-reader notice (noReaderRecordEnded)", prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		return noReaderRecord(t, func(ctx context.Context, _ *testing.T, rig *noReaderReholdRig) error {
			return rig.runner.noReaderRecordEnded(ctx, "LEGION-1", rig.row, rig.notice, store.NoReaderArchitect, "", "not delivered")
		})
	}},
	{name: "outbox lane: the re-hold of a no-reader notice (reholdNotice)", prepare: func(t *testing.T) (*store.Pool, func(context.Context) error) {
		rig := newNoReaderReholdRig(t, false, nil)
		report := rig.report(t, "evt-failed", 0)
		return rig.pool, func(ctx context.Context) error { return rig.runner.rehold(ctx, report) }
	}},
	{name: "outbox lane: the finish of a refused no-reader notice (endRefusedNoReader)", prepare: refusedNoReaderNotice},
	onOwner("outbox lane: checkLeftPodWorkspace", leftPodCloseOwner),
	onBarrierRig("repository cache: refreshLive", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.refreshLive(ctx)
	}),
	onOwner("store: ReleaseIdleIssue, through the left pod close", leftPodPass),
	onBarrierRig("store: ReleaseIdleIssueTx in its caller's transaction", nil, func(ctx context.Context, rig *barrierRig) error {
		return inRunnerStandIn(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := rig.st.ReleaseIdleIssueTx(ctx, tx, testpg.Project, "TEST-1", func(pods.IdleView) (store.IdleReleaseMark, error) {
				return store.IdleReleaseMark{}, nil
			})
			return err
		})
	}),
	onBarrierRig("store: declinePodDelete", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.DeclinePodReplacement(ctx, testpg.Project, "TEST-1", store.IdleReleaseDecline{At: time.Now(), Role: claim.RoleImplementer, Reason: pods.DeclineUnpushedWork})
		return err
	}),
	onBarrierRig("store: the suspend", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.IssueSuspension(ctx, testpg.Project, store.IssueClose{Issue: "TEST-1", Tree: "TEST-1", IssueGeneration: 1, TreeGeneration: 1, Row: 1},
			func(string) bool { return false })
		return err
	}),
	{name: "store: Pause, through the pause service", prepare: pauseThroughTheService},
	onBarrierRig("store: ReopenTreeForRetro", func(t *testing.T, rig *barrierRig) {
		t.Helper()
		if _, err := rig.st.OpenTreeLifecycle(context.Background(), testpg.Project, "TEST-1", treelifecycle.AuthorityOperator); err != nil {
			t.Fatal(err)
		}
		if _, _, err := rig.st.ReserveOperatorTreeCleanup(context.Background(), testpg.Project, "TEST-1"); err != nil {
			t.Fatal(err)
		}
	}, func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ReopenTreeForRetro(ctx, testpg.Project, "TEST-1")
		return err
	}),
	onBarrierRig("store: ReserveWorkflowTreeCleanup", nil, func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ReserveWorkflowTreeCleanup(ctx, testpg.Project, "TEST-1", 1)
		return err
	}),
	onBarrierRig("store: PodReleaseConfirmationNow", nil, func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.PodReleaseConfirmationNow(ctx, testpg.Project, "TEST-1", "pod-1")
		return err
	}),
	onBarrierRig("store: UsePodReleaseConfirmation", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.UsePodReleaseConfirmation(ctx, testpg.Project, "TEST-1", "pod-1", 1, store.PodReleaseLeftPodClose, time.Now())
		return err
	}),
	onBarrierRig("store: EndNoReaderNoticeTx in its caller's transaction", nil, func(ctx context.Context, rig *barrierRig) error {
		return inRunnerStandIn(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.EndNoReaderNoticeTx(ctx, tx, store.NoReaderArchitect, 1, store.NoReaderDelivered, time.Now())
			return err
		})
	}),
	onBarrierRig("store: ReopenNoReaderNoticeTx in its caller's transaction", nil, func(ctx context.Context, rig *barrierRig) error {
		return inRunnerStandIn(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.ReopenNoReaderNoticeTx(ctx, tx, 1)
			return err
		})
	}),
	onBarrierRig("store: the operator's tree open", nil, func(ctx context.Context, rig *barrierRig) error {
		_, err := rig.st.OpenTreeLifecycle(ctx, testpg.Project, "TEST-1", treelifecycle.AuthorityOperator)
		return err
	}),
	onBarrierRig("store: ReserveOperatorTreeCleanup", nil, func(ctx context.Context, rig *barrierRig) error {
		_, _, err := rig.st.ReserveOperatorTreeCleanup(ctx, testpg.Project, "TEST-1")
		return err
	}),
	onBarrierRig("store: CleanupReservedTree", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.st.CleanupReservedTree(ctx, testpg.Project, "TEST-1", 1, nil)
	}),
	{name: "daemon: the follow of Dispatch's resolution", prepare: followedResolution},
	onBarrierRig("daemon: the design-news queue", nil, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.queueDesignNews(ctx, []string{"TEST-1"})
	}),
	onBarrierRig("daemon: the root narrowing", nil, func(ctx context.Context, rig *barrierRig) error {
		_, _, _, err := rig.w.rootTask(ctx, barrierClaim, supervise.Delivery{Kept: []byte(`{}`)})
		return err
	}),
	onOwner("daemon: the rename pass", renameWriteOwner),
	onOwner("daemon: the backfill's fill of the records' repositories", backfillOwner("fill")),
	onOwner("daemon: the backfill's naming of the records' repositories", backfillOwner("name")),
	onBarrierRig("boot: OpenUncountedRuns", withWorkflowEngine, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.openUncountedRuns(ctx)
	}),
	onBarrierRig("boot: RepairOpenChecks", func(t *testing.T, rig *barrierRig) {
		withWorkflowEngine(t, rig)
		rig.w.bootRecord = recordedBoot(t, rig.pool)
	}, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.repairOpenChecks(ctx)
	}),
	onBarrierRig("boot: the recovery of the late counts (recoverLateCounts)", withWorkflowEngine, func(ctx context.Context, rig *barrierRig) error {
		return rig.w.recoverLateCounts(ctx, time.Minute)
	}),
	{name: "boot: the reconcile", prepare: reconciled},
}

func TestEveryTreeWriterTakesTheSharedBarrier(t *testing.T) {
	t.Parallel()
	t.Run("control: a plain transaction does not wait", func(t *testing.T) {
		t.Parallel()
		rig := newBarrierRig(t)
		plain := func(ctx context.Context) error {
			return inPlainTransaction(ctx, rig, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `select 1`)
				return err
			})
		}
		if testpg.WaitsBehindTheBarrier(t, rig.pool, plain) {
			t.Fatal("a plain transaction waited behind the barrier, so the check cannot tell a writer that skips it")
		}
	})
	for _, row := range writerRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			t.Run("with the barrier held", func(t *testing.T) {
				t.Parallel()
				pool, write := row.prepare(t)
				if !testpg.WaitsBehindTheBarrier(t, pool, write) {
					t.Errorf("%s did not wait behind the exclusive barrier", row.name)
				}
			})
			t.Run("control: with no barrier held", func(t *testing.T) {
				t.Parallel()
				_, control := row.prepare(t)
				if !testpg.ReturnsUnheld(t, control) {
					t.Errorf("%s did not return with no barrier held", row.name)
				}
			})
		})
	}
}

type barrierDiagnostics struct {
	testing.TB
	errors    []string
	arguments [][]any
	logs      []string
}

func (r *barrierDiagnostics) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
	r.arguments = append(r.arguments, args)
}

func (r *barrierDiagnostics) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func TestBarrierChecksDistinguishPanicsFromWriterReturns(t *testing.T) {
	t.Parallel()
	injected := errors.New("injected barrier writer failure")
	refused := errors.New("panic: an ordinary writer refusal")
	for _, path := range []struct {
		name         string
		held, behind bool
	}{
		{name: "unheld"},
		{name: "held early", held: true},
		{name: "held after release", held: true, behind: true},
	} {
		for _, outcome := range []struct {
			name   string
			err    error
			panics bool
		}{
			{name: "nil"},
			{name: "ordinary error", err: refused},
			{name: "recovered panic", panics: true},
		} {
			t.Run(path.name+"/"+outcome.name, func(t *testing.T) {
				t.Parallel()
				var rig *barrierRig
				if path.held {
					rig = newBarrierRig(t)
				}
				var writing context.Context
				unwound := false
				write := func(ctx context.Context) error {
					writing = ctx
					defer func() { unwound = true }()
					if path.behind {
						tx, err := rig.pool.BeginTx(context.Background(), pgx.TxOptions{})
						if err != nil {
							return err
						}
						defer tx.Rollback(context.Background())
						if err := treelock.HoldExclusiveForTests(context.Background(), tx, testpg.Project); err != nil {
							return err
						}
						if ctx.Err() != context.Canceled {
							return errors.New("the writer crossed the held barrier before its context ended")
						}
					}
					if outcome.panics {
						panic(injected)
					}
					return outcome.err
				}
				recorded := &barrierDiagnostics{TB: t}
				var accepted bool
				if path.held {
					accepted = testpg.WaitsBehindTheBarrier(recorded, rig.pool, write)
				} else {
					accepted = testpg.ReturnsUnheld(recorded, write)
				}
				want := !outcome.panics && (!path.held || path.behind)
				if accepted != want {
					t.Errorf("the barrier check returned %t, want %t", accepted, want)
				}
				if !unwound || writing == nil || writing.Err() != context.Canceled {
					t.Fatal("the barrier check returned before the writer unwound and its context was canceled")
				}
				if outcome.panics {
					if len(recorded.errors) != 1 || len(recorded.arguments) != 1 || len(recorded.arguments[0]) != 3 {
						t.Fatal("the recovered writer did not independently report exactly one failure with its value and stack")
					}
					args := recorded.arguments[0]
					if args[1] != injected {
						t.Fatalf("the recovered value = %v, want the original injected value", args[1])
					}
					stack, ok := args[2].([]byte)
					if !ok || !strings.Contains(string(stack), "TestBarrierChecksDistinguishPanicsFromWriterReturns") ||
						!strings.Contains(string(stack), "runtime/debug.Stack") || !strings.Contains(string(stack), "panic(") {
						t.Fatal("the recovered writer's failure has no recovery-time writer stack")
					}
					if !strings.Contains(recorded.errors[0], injected.Error()) || len(recorded.logs) != 0 {
						t.Fatal("the recovered writer lost its diagnostic or was also logged as an ordinary return")
					}
				} else {
					if len(recorded.errors) != 0 {
						t.Fatalf("an ordinary writer return reported failures: %v", recorded.errors)
					}
					if len(recorded.logs) != 1 || !strings.Contains(recorded.logs[0], fmt.Sprint(outcome.err)) {
						t.Fatal("the ordinary writer return was not retained in the diagnostic")
					}
				}
				if path.held {
					ctx, cancel := context.WithTimeout(context.Background(), testpg.BarrierWaitBound)
					defer cancel()
					tx, err := rig.pool.BeginTx(ctx, pgx.TxOptions{})
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(context.Background())
					if err := treelock.HoldExclusiveForTests(ctx, tx, testpg.Project); err != nil {
						t.Fatalf("the barrier check left its holder or writer transaction open: %v", err)
					}
				}
			})
		}
	}
}

func TestAnUnheldWriterPanicDuringCancellationStillFailsTheCheck(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		injected := errors.New("injected cancellation failure")
		recorded := &barrierDiagnostics{TB: t}
		unwound := false
		if testpg.ReturnsUnheld(recorded, func(ctx context.Context) error {
			defer func() { unwound = true }()
			<-ctx.Done()
			panic(injected)
		}) {
			t.Fatal("the unheld writer returned before its cancellation bound")
		}
		if !unwound || len(recorded.errors) != 1 || len(recorded.logs) != 0 {
			t.Fatal("the unheld check did not drain and report the canceled writer's recovered failure")
		}
		if len(recorded.arguments) != 1 || len(recorded.arguments[0]) != 3 || recorded.arguments[0][1] != injected {
			t.Fatal("the unheld check lost the original cancellation failure")
		}
	})
}
