package admit

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type engineStub struct {
	store       record.Store
	recordChild *record.Issue
	done        string
}

func (e engineStub) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if e.recordChild != nil {
		if dispatch, ok := fact.(intake.DispatchIssue); ok && dispatch.Key == e.recordChild.Key {
			if err := seedPut(ctx, tx, e.store, *e.recordChild); err != nil {
				return intake.Result{}, err
			}
		}
	}
	if e.done != "" {
		stored, err := e.store.Issue(ctx, tx, e.done)
		if err != nil {
			return intake.Result{}, err
		}
		if stored == nil {
			return intake.Result{}, nil
		}
		stored.Phase = phase.Done
		if err := seedPut(ctx, tx, e.store, *stored); err != nil {
			return intake.Result{}, err
		}
	}
	return intake.Result{}, nil
}

const testProject = "LEGION"

const handed = true

var fixedNow = time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

var testRepositories = servedRepositories{"sjawhar/legion": "main", "acme/widgets": "main", "acme/tools": "release/v7.1"}

type servedRepositories map[string]string

func (r servedRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if branch, ok := r[resolved]; ok {
		return workflow.Resolution{Repo: resolved, DefaultBranch: branch, GitHubRepo: resolved}, nil
	}
	if resolved == "acme/gadgets" {
		return workflow.Resolution{Refusal: "the review App is not installed on acme/gadgets", LeftOut: true}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

func (r servedRepositories) prepared(fact intake.DispatchIssue) intake.DispatchIssue {
	if branch, ok := r[fact.ResolvedRepo]; ok {
		fact.RepositoryRead = &ghbranch.Repository{Name: ghrepo.MustParse(fact.ResolvedRepo), DefaultBranch: branch}
	}
	if fact.ResolvedRepo == "acme/gadgets" {
		fact.RepositoryRefusal, fact.RepositoryRefusalKind = "the review App is not installed on acme/gadgets", intake.RefusedByGitHub
	}
	return fact
}

func newAdmission(t *testing.T, cap int, log *slog.Logger) *Admission {
	t.Helper()
	return newAdmissionWithGate(t, cap, "", log)
}

func newAdmissionWithGate(t *testing.T, cap int, gate config.DesignGate, log *slog.Logger) *Admission {
	t.Helper()
	return newAdmissionWithSteps(t, cap, gate.Steps(), log)
}

func newAdmissionWithSteps(t *testing.T, cap int, steps []record.DesignStep, log *slog.Logger) *Admission {
	t.Helper()
	return newAdmissionForProject(t, testProject, cap, steps, log)
}

func newAdmissionForProject(t *testing.T, project string, cap int, steps []record.DesignStep, log *slog.Logger) *Admission {
	t.Helper()
	return newAdmissionDrawing(t, project, cap, steps, log, nil)
}

func newAdmissionDrawing(t *testing.T, project string, cap int, steps []record.DesignStep, log *slog.Logger, source func(uint64) (uint64, error)) *Admission {
	t.Helper()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: project, Repositories: testRepositories, Steps: steps,
		ExperimentSource: source, Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	admission := New(record.NewStore(), engine, cap, project, log)
	admission.now = func() time.Time { return fixedNow }
	return admission
}

func architectStart(t *testing.T, pool *pgxpool.Pool, admission *Admission, key, decided string) string {
	t.Helper()
	root := issue(t, pool, key)
	var start workflow.ArchitectStart
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		start, err = workflow.ArchitectStartOf(context.Background(), tx, record.NewStore(), admission.engine.RepositoryRenames(), admission.engine.GatedSteps(), root)
		if err != nil {
			t.Fatalf("read what the architect task of %s is derived from: %v", key, err)
		}
	})
	start.Decided = decided
	return workflow.ArchitectStartTask(start)
}

func apply(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string, fact intake.DispatchIssue, engine intake.Handler) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", eventID, fact, engine, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}

func applyDispatchClose(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler, key string) {
	t.Helper()
	recorded := issue(t, pool, key)
	closes := 0
	for _, row := range effects(t, pool) {
		if write, ok := row.payload.(record.StatusWrite); ok && row.issue == key && write.Kind == record.CloseStatusRow {
			closes++
		}
	}
	if closes != 1 || recorded.Status == record.DoneStatus {
		t.Fatalf("before Dispatch's close %s stands in %s at %s with %d close requests queued (outbox %+v), want one request and the status Dispatch showed kept",
			key, recorded.Phase, recorded.Status, closes, rowsFor(effects(t, pool), key))
	}
	apply(t, pool, admission, "dispatch-closed-"+key, intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: recorded.LastDispatchSeq + 1,
		Type: "issue.closed", Status: record.DoneStatus, Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent),
		HandedOver: recorded.HandedOver, DaemonActor: true}, engine)
}

var notStateRows = func() string {
	var kinds []string
	for _, kind := range record.LaneKinds(record.LaneState) {
		kinds = append(kinds, "'"+string(kind)+"'")
	}
	return "kind not in (" + strings.Join(kinds, ", ") + ")"
}()

type effect struct {
	kind    record.OutboxKind
	issue   string
	payload record.OutboxPayload
}

func assertEffects(t *testing.T, pool *pgxpool.Pool, want []effect) {
	t.Helper()
	if got := effects(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("outbox effects = %#v, want %#v", got, want)
	}
}

func effects(t *testing.T, pool *pgxpool.Pool) []effect {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select kind, issue, payload from outbox where `+notStateRows+` and kind <> $1 order by id`,
		string(record.OutboxKindCorePoint))
	if err != nil {
		t.Fatalf("list outbox: %v", err)
	}
	defer rows.Close()
	var got []effect
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan outbox: %v", err)
		}
		if row.Kind == record.OutboxKindStepRecord {
			continue
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode outbox: %v", err)
		}
		if start, ok := payload.(record.SuperviseRequest); ok {
			if start.Op == "start" && start.Task == "" && start.Phase != "" {
				continue
			}
			start.OwedEffect, start.Obligation, start.ObligationGeneration = 0, nil, 0
			payload = start
		}
		got = append(got, effect{kind: row.Kind, issue: row.Issue, payload: payload})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate outbox: %v", err)
	}
	return got
}

func assertSlots(t *testing.T, pool *pgxpool.Pool, want []record.Slot) {
	t.Helper()
	got := slots(t, pool)
	if len(got) != len(want) {
		t.Fatalf("slots = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i].Issue != want[i].Issue || got[i].Index != want[i].Index || !got[i].AdmittedAt.Equal(want[i].AdmittedAt) {
			t.Fatalf("slots = %#v, want %#v", got, want)
		}
	}
}

func waitingLine(t *testing.T, pool *pgxpool.Pool, project string, steps []record.DesignStep) []string {
	t.Helper()
	var got []string
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		issues, err := records.Issues(ctx, tx)
		if err != nil {
			t.Fatalf("list issues: %v", err)
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, project, issues, steps)
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		_, _, line, _, err := blockers.JudgeLine(ctx, tx, records, project, issues, slots, facts, nil, time.Now())
		if err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
		for _, waiting := range line {
			got = append(got, waiting.Issue.Key)
		}
	})
	return got
}

func assertWaiting(t *testing.T, pool *pgxpool.Pool, want []string) {
	t.Helper()
	if got := waitingLine(t, pool, testProject, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("waiting = %#v, want %#v", got, want)
	}
}

func slots(t *testing.T, pool *pgxpool.Pool) []record.Slot {
	t.Helper()
	var got []record.Slot
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		got, err = record.NewStore().Slots(context.Background(), tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
	})
	return got
}

func issue(t *testing.T, pool *pgxpool.Pool, key string) record.Issue {
	t.Helper()
	got := maybeIssue(t, pool, key)
	if got == nil {
		t.Fatalf("issue %s is missing", key)
	}
	return *got
}

func withoutMovement(issue record.Issue) record.Issue {
	issue.MovedAt, issue.RowVersion = time.Time{}, 0
	return issue
}

func maybeIssue(t *testing.T, pool *pgxpool.Pool, key string) *record.Issue {
	t.Helper()
	var got *record.Issue
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		got, err = record.NewStore().Issue(context.Background(), tx, key)
		if err != nil {
			t.Fatalf("read issue: %v", err)
		}
	})
	return got
}

func resumeTaskOf(t testing.TB, pool *pgxpool.Pool, engine *workflow.Engine, key string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the resume task of %s: %v", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	issue, err := record.NewStore().Issue(ctx, tx, key)
	if err != nil || issue == nil {
		t.Fatalf("read the record of %s: %+v, %v", key, issue, err)
	}
	s, err := engine.PromotedScope(ctx, tx, *issue, issue.RunWorkerAt(nil, "", issue.Phase))
	if err != nil {
		t.Fatalf("read the scope of %s for its resume task: %v", key, err)
	}
	task, err := engine.ResumeTask(ctx, tx, s)
	if err != nil {
		t.Fatalf("compose the resume task of %s: %v", key, err)
	}
	return task
}

func putIssue(t *testing.T, pool *pgxpool.Pool, issue record.Issue) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := seedPut(context.Background(), tx, record.NewStore(), issue); err != nil {
			t.Fatalf("seed %s at %s: %v", issue.Key, issue.Phase, err)
		}
	})
}

func confirmNeverMerged(t *testing.T, pool *pgxpool.Pool, keys ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		for _, key := range keys {
			if err := record.NewStore().ConfirmNeverMerged(context.Background(), tx, key); err != nil {
				t.Fatalf("confirm that the work of %s never merged: %v", key, err)
			}
		}
	})
}

func seedSlotted(t *testing.T, pool *pgxpool.Pool, key, rank string) {
	t.Helper()
	seedSlottedForProject(t, pool, testProject, key, rank)
}

func seedSlottedForProject(t *testing.T, pool *pgxpool.Pool, project, key, rank string) {
	t.Helper()
	seedSlottedInPhase(t, pool, project, key, rank, phase.Admitted, nil)
}

func seedSlottedInPhase(t *testing.T, pool *pgxpool.Pool, project, key, rank string, at phase.Phase, shape func(*record.Issue)) {
	t.Helper()
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: project, Title: key, Tree: key, Phase: at, Generation: 1, Status: "in_progress",
		Rank: rank, HandedOver: true}
	if shape != nil {
		shape(&issue)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := seedIssueAt(context.Background(), tx, records, issue, issue.Phase); err != nil {
			t.Fatalf("put active issue: %v", err)
		}
		slots, err := records.Slots(context.Background(), tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
		if err := records.PutSlot(context.Background(), tx, record.Slot{Issue: key, Index: len(slots), AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("put slot: %v", err)
		}
		seedLifecycleTxForProject(t, tx, project, key)
	})
}

func seedLifecycleTx(t *testing.T, tx pgx.Tx, key string) {
	t.Helper()
	seedLifecycleTxForProject(t, tx, testProject, key)
}

func seedLifecycleTxForProject(t *testing.T, tx pgx.Tx, project, key string) {
	t.Helper()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	if _, err := record.NewStore().OpenTreeLifecycle(testpg.Held(t, context.Background()), tx, token, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the tree lifecycle of %s: %v", key, err)
	}
}

func seedLifecycle(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedLifecycleForProject(t, pool, testProject, key)
}

func seedLifecycleForProject(t *testing.T, pool *pgxpool.Pool, project, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) { seedLifecycleTxForProject(t, tx, project, key) })
}

func seedWaiting(t *testing.T, pool *pgxpool.Pool, key, rank string) {
	t.Helper()
	seedWaitingForProject(t, pool, testProject, key, rank)
}

func seedWaitingForProject(t *testing.T, pool *pgxpool.Pool, project, key, rank string) {
	t.Helper()
	putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: project, Title: key, Tree: key, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: rank, HandedOver: true})
}

func readFixtureTaskAdmission(t *testing.T, pool *pgxpool.Pool, a *Admission, ctx context.Context, keys []string) context.Context {
	t.Helper()
	return fixtureTaskParents(t, pool, a.ReadTaskAdmission(ctx, keys))
}

func readFixtureTaskGrantChecks(t *testing.T, pool *pgxpool.Pool, a *Admission, ctx context.Context, reservations []record.SlotReservation) (context.Context, error) {
	t.Helper()
	ctx, _, err := a.ReadTaskGrantChecks(ctx, reservations)
	if err != nil {
		return ctx, err
	}
	return fixtureTaskParents(t, pool, ctx), nil
}

func fixtureTaskParents(t *testing.T, pool *pgxpool.Pool, ctx context.Context) context.Context {
	t.Helper()
	readings, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
	parents := make(map[string]intake.AncestryRead, len(readings))
	st := record.NewStore()
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		for key, workflow := range readings {
			root, err := st.Issue(ctx, tx, key)
			if err != nil || root == nil {
				if err != nil {
					return err
				}
				continue
			}
			read := intake.AncestryRead{Seq: max(workflow.revision, root.LastDispatchSeq, 1), Parent: intake.ParentKey(root.Parent), Complete: true}
			read.Parents = append(read.Parents, record.DispatchReading{Key: key, Project: root.Project, Seq: read.Seq, Parent: record.Carry(read.Parent)})
			for parent := read.Parent; claim.KeyOfProject(root.Project, parent); {
				if parent == key || slices.Contains(read.Chain, parent) {
					return fmt.Errorf("fixture ancestry of %s cycles at %s", key, parent)
				}
				row, err := st.Issue(ctx, tx, parent)
				if err != nil {
					return err
				}
				next, seq := "", int64(1)
				if row != nil {
					next, seq = intake.ParentKey(row.Parent), max(row.LastDispatchSeq, seq)
				}
				read.Chain = append(read.Chain, parent)
				read.Parents = append(read.Parents, record.DispatchReading{Key: parent, Project: root.Project, Seq: seq, Parent: record.Carry(next)})
				parent = next
			}
			parents[key] = read
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read fixture parentage: %v", err)
	}
	return WithQueuedRootReads(ctx, parents)
}

func inTx(t *testing.T, pool *pgxpool.Pool, fn func(pgx.Tx)) {
	t.Helper()
	tx, err := testpg.ForProject(pool).BeginTx(pg.InClass(context.Background(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}
	defer func() {
		if err := tx.Rollback(context.Background()); err != nil && err != pgx.ErrTxClosed {
			t.Errorf("rollback transaction: %v", err)
		}
	}()
	fn(tx)
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit transaction: %v", err)
	}
}

func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for real Postgres admission tests")
	}
	return testpg.ClonePool(t, "legion_admit_test")
}

func testJetStream(t *testing.T) jetstream.JetStream {
	t.Helper()
	js := testnats.JetStream(t)
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	return js
}

func reconcile(t *testing.T, pool *pgxpool.Pool, admission *Admission, summaries []dispatch.IssueSummary) {
	t.Helper()
	reconcileWithPosition(t, pool, admission, summaries, 1, 0, false)
}

const heldSource = intake.DispatchSource("the Dispatch consumer")

func consumerAt(admission *Admission, ackFloorStream int64, idle bool) intake.DispatchConsumerPosition {
	version, _ := admission.HoldBarrier()
	return intake.DispatchConsumerPosition{AckFloorStream: ackFloorStream, Idle: idle, HoldVersion: version, Source: heldSource}
}

func reconcileWithPosition(t *testing.T, pool *pgxpool.Pool, admission *Admission, summaries []dispatch.IssueSummary, target, ackFloorStream int64, idle bool) []string {
	t.Helper()
	listed := make([]intake.DispatchIssue, len(summaries))
	for i, summary := range summaries {
		listed[i] = intake.ListedIssue(summary)
	}
	return reconcileListed(t, pool, admission, listed, target, ackFloorStream, idle)
}

func provenListing(summary dispatch.IssueSummary, moved int64) intake.DispatchIssue {
	fact := intake.ListedIssue(summary)
	fact.TodoMoveSeq = moved
	return fact
}

func handOverEvent(child, parent string, seq int64) intake.DispatchIssue {
	return intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: "todo", StatusChanged: true,
		Title: child, Parent: parent, Rank: "B", HandedOver: handed, DaemonActor: true}
}

func reconcileListed(t *testing.T, pool *pgxpool.Pool, admission *Admission, listed []intake.DispatchIssue, target, ackFloorStream int64, idle bool) []string {
	t.Helper()
	var refused []string
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		var err error
		if refused, err = admission.Reconcile(ctx, tx, listed, intake.BarrierAt(heldSource, target), consumerAt(admission, ackFloorStream, idle)); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	drainRank(t, pool, admission)
	return refused
}

func recordMerged(t *testing.T, pool *pgxpool.Pool, number int, mergeSHA string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update pull_requests set state = 'merged', merge_sha = $2 where repo = 'acme/widgets' and number = $1`, number, mergeSHA); err != nil {
		t.Fatalf("record #%d merged: %v", number, err)
	}
}

func takeMergeOf(t *testing.T, pool *pgxpool.Pool, engine *workflow.Engine, key string, number int, mergeSHA string) {
	t.Helper()
	recordMerged(t, pool, number, mergeSHA)
	if err := store.TransactScoped(engine.OpenFact(context.Background()), testpg.ForProject(pool), "the test's merge take",
		treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			stored, err := record.NewStore().Issue(ctx, tx, key)
			if err != nil || stored == nil {
				return fmt.Errorf("read %s: %w", key, err)
			}
			return engine.TakeMerge(ctx, tx, *stored, "default", "acme/widgets", number, true)
		}); err != nil {
		t.Fatalf("take the merge of #%d for %s: %v", number, key, err)
	}
}
