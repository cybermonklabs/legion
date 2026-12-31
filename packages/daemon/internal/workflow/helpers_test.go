package workflow

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func corePool(pool store.TxPool) corerun.Pool {
	return testpg.ForProject(pool).(corerun.Pool)
}

func refusalCode(result intake.Result) string {
	if result.Refusal == nil {
		return ""
	}
	return result.Refusal.Code
}

func namesInOrder(text string, names ...string) bool {
	for _, name := range names {
		_, after, found := strings.Cut(text, name)
		if !found {
			return false
		}
		text = after
	}
	return true
}

const (
	headEarlier = "9999999999999999999999999999999999999999"
	headOne     = "1111111111111111111111111111111111111111"
	headTwo     = "2222222222222222222222222222222222222222"
	headThree   = "3333333333333333333333333333333333333333"
)

func mergingEngine() *Engine {
	return mergingEngineAt(time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC))
}

func mergingEngineAt(now time.Time) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		ProductionCheckRole: claim.RoleTester,
		Clock:               func() time.Time { return now },
	}, nil, testCore)
}

func applyFacts(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(id string, fact intake.Fact) intake.Result {
	return applyFactsRaw(t, pool, engine)
}

type custodyResume struct{ records record.Store }

type custodyStopNotice struct{ records record.Store }

func (custody custodyStopNotice) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	stop, ok := fact.(intake.StopReached)
	if !ok || stop.Seq <= 0 {
		return intake.Result{}, nil
	}
	_, err := custody.records.HoldStopSeq(ctx, tx, stop.Issue, stop.By, stop.Seq)
	return intake.Result{}, err
}

func (custody custodyResume) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	move, ok := fact.(intake.DispatchIssue)
	if !ok || move.Status != "todo" {
		return intake.Result{}, nil
	}
	issue, err := custody.records.Issue(ctx, tx, move.Key)
	if err != nil || issue == nil || issue.StoppedBy == "" {
		return intake.Result{}, err
	}
	proven := int64(0)
	if issue.StoppedBy == issue.Key {
		proven = issue.LastDispatchSeq
	}
	ruling := CustodyOfTodo(*issue, move, issue.StoppedBy, proven)
	if ruling.Hold > 0 {
		if _, err := custody.records.HoldStopSeq(ctx, tx, move.Key, issue.StoppedBy, ruling.Hold); err != nil {
			return intake.Result{}, err
		}
	}
	if !ruling.Clears {
		return intake.Result{}, nil
	}
	_, err = custody.records.ResumeStopped(ctx, tx, move.Key)
	return intake.Result{}, err
}

func applyFactsRaw(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(id string, fact intake.Fact) intake.Result {
	documents := map[string]plan.Plan{}
	return func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		if done, ok := fact.(intake.HandoffComplete); ok {
			return completeRaw(t, pool, engine, id, done)
		}
		bootBefore(t, pool, engine)
		fact = namedReport(t, pool, fact)
		fact = heldAsRead(t, pool, documents, fact)
		result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact,
			custodyResume{engine.store}, historicalPlanWriter{engine}, admissionStub{}, custodyStopNotice{engine.store})
		if err != nil {
			t.Fatalf("ApplyFact %s: %v", id, err)
		}
		factLeft(t, pool)
		return result
	}
}

func complete(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.HandoffComplete) intake.Result {
	t.Helper()
	return completeRaw(t, pool, engine, id, fact)
}

func completeRaw(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.HandoffComplete) intake.Result {
	t.Helper()
	bootBefore(t, pool, engine)
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, completion(pool, engine, id), engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
	factLeft(t, pool)
	return result
}

func completion(pool store.TxPool, engine *Engine, id string) intake.Handler {
	return routedCompletion{workflowcore.Completion(runnerOf(corePool(pool), workflowcore.New(adapterStore(engine), engine), engine), id)}
}

func adapterStore(engine *Engine) record.Store {
	if reads, ok := engine.store.(*pullReads); ok {
		return reads.Store
	}
	return engine.store
}

func runnerOf(pool corerun.Pool, core workflowcore.Core, engine *Engine) workflowcore.CompletionRunner {
	return workflowcore.Runner(pool, core).WithClock(engine)
}

func testCore(_ record.Store, e *Engine) CoreEvents {
	core := workflowcore.New(adapterStore(e), e)
	return workflowcore.NewEvents(workflowcore.Runner(nil, core).WithClock(e), core)
}

type routedCompletion struct{ runner intake.Handler }

func (c routedCompletion) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if done, ok := fact.(intake.HandoffComplete); ok {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, done.Issue)
		if err != nil {
			return intake.Result{}, err
		}
		var stored *record.StoredPlan
		if issue != nil {
			if stored, err = records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
				return intake.Result{}, err
			}
		}
		fact = routed(done, issue, stored)
	}
	return c.runner.Apply(ctx, tx, fact)
}

func routed(fact intake.HandoffComplete, issue *record.Issue, stored *record.StoredPlan) intake.HandoffComplete {
	if fact.Serving == 0 {
		fact.Serving = fact.Generation
	}
	if fact.Report == "" && fact.HandoffRecord != "" && writesRecord(fact.Role, issue) {
		fact.Report = `{"head":` + strconv.Quote(fact.Commit) + `}`
	}
	if issue != nil {
		if project, err := claim.ProjectToken(issue.Project); err == nil {
			own, err := claim.NewToken(project, issue.Key, fact.Role)
			fact.OwnClaim = fact.OwnClaim || (err == nil && own == fact.Claim)
		}
	}
	if fact.Task == "" && stored != nil && len(stored.Tasks) == 1 {
		fact.Task = stored.Tasks[0].Task
	}
	return fact
}

func writesRecord(role claim.Role, issue *record.Issue) bool {
	for _, p := range []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing} {
		if _, writer, _ := phase.Handoff(p); writer == role {
			return role != claim.RoleImplementer || issue == nil || (issue.Phase != phase.Retro && issue.Phase != phase.Merging)
		}
	}
	return false
}

func heldAsRead(t *testing.T, pool *pgxpool.Pool, documents map[string]plan.Plan, fact intake.Fact) intake.Fact {
	t.Helper()
	given, ok := fact.(intake.PlanGiven)
	if !ok {
		return fact
	}
	documents[documentKey(given.Issue, given.Plan.ArtifactID, given.Plan.Version)] = given.Plan
	if given.Held.ArtifactID != "" {
		return fact
	}
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("read the plan in force of %s as register_plan reads it: %v", given.Issue, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := record.NewStore().Plan(ctx, tx, given.Issue, given.Generation)
	if err != nil {
		t.Fatalf("read the plan in force of %s at generation %d as register_plan reads it: %v", given.Issue, given.Generation, err)
	}
	if stored == nil || stored.Version.ArtifactID == "" {
		return fact
	}
	inForce := stored.Version
	given.Held = intake.HeldPlan{ArtifactID: inForce.ArtifactID, Version: inForce.Version}
	if inForce.ArtifactID == given.Plan.ArtifactID && inForce.Version < given.Plan.Version {
		if read, ok := documents[documentKey(given.Issue, inForce.ArtifactID, inForce.Version)]; ok {
			given.Held = intake.HeldPlanOf(read)
		}
	}
	return given
}

func documentKey(issue, artifactID string, version int) string {
	return issue + " " + artifactID + "@" + strconv.Itoa(version)
}

func namedReport(t *testing.T, pool *pgxpool.Pool, fact intake.Fact) intake.Fact {
	t.Helper()
	report, ok := fact.(intake.CheckReport)
	if !ok || !report.OpenedAt.IsZero() {
		return fact
	}
	if check := productionCheck(t, pool, report.Issue); check != nil {
		report.OpenedAt = check.OpenedAt
	}
	return report
}

func messageBodies(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'body' from outbox where kind = 'dispatch_message' order by id")
	if err != nil {
		t.Fatalf("read Dispatch messages: %v", err)
	}
	defer rows.Close()
	bodies := []string{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatalf("scan Dispatch message: %v", err)
		}
		bodies = append(bodies, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate Dispatch messages: %v", err)
	}
	return bodies
}
