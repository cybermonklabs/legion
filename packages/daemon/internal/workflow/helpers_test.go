package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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

func reviewerSubmitted(head string) *record.SubmittedReview {
	return submittedAt(reviewClaim, head, 0)
}

func submittedAt(by claim.Token, head string, entry int64) *record.SubmittedReview {
	return &record.SubmittedReview{Claim: by, Head: head, Entry: entry}
}

func roundSubmitted(t *testing.T, pool *pgxpool.Pool, by claim.Token, head string) *record.SubmittedReview {
	t.Helper()
	return submittedAt(by, head, entryOf(t, pool, "LEGION-208", claim.RoleReviewer).Entry.Entry)
}

func submittedBy(author, head string) *record.SubmittedReview {
	if author == testReviewApp {
		return reviewerSubmitted(head)
	}
	return nil
}

func mergingEngine() *Engine {
	return mergingEngineAt(time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC))
}

func mergingEngineAt(now time.Time) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Linger: time.Hour, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		ProductionCheckRole: claim.RoleTester,
		Clock:               func() time.Time { return now },
	}, nil, testCore)
}

func applyFacts(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(id string, fact intake.Fact) intake.Result {
	return applyFactsRaw(t, pool, engine)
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
		result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, historicalPlanWriter{engine}, admissionStub{})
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

func seedArchitectClaim(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	token, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("architect token of %s: %v", root, err)
	}
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $2, 'architect', 1, 'session-architect', '', 'working', 0, 0, 0, 0)`, string(token), root); err != nil {
		t.Fatalf("seed the architect claim of %s: %v", root, err)
	}
}

func noticesOfKind(t *testing.T, pool *pgxpool.Pool, issue string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = 'notice' and issue = $1
		and payload->>'kind' = $2 order by id`, issue, string(kind))
	if err != nil {
		t.Fatalf("read the %s notices of %s: %v", kind, issue, err)
	}
	defer rows.Close()
	notices := []record.Notice{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a %s notice of %s: %v", kind, issue, err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			t.Fatalf("decode a %s notice of %s: %v", kind, issue, err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the %s notices of %s: %v", kind, issue, err)
	}
	return notices
}

func controllerNoticesOn(t *testing.T, pool *pgxpool.Pool, issue string) []string {
	t.Helper()
	return outboxStrings(t, pool, `select payload->>'kind' from outbox where kind = 'controller_notice' and issue = $1 order by id`, issue)
}

func reconcileAwaiting(t *testing.T, pool *pgxpool.Pool, engine *Engine) []string {
	t.Helper()
	entered := []string{}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := record.NewStore().Issues(ctx, tx)
		if err != nil {
			return err
		}
		entered, _, err = engine.ReconcileAwaiting(ctx, tx, "LEGION", issues, nil)
		return err
	}); err != nil {
		t.Fatalf("reconcile the roots that wait: %v", err)
	}
	return entered
}

func admissionPass(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	admissionPassHolding(t, pool, engine, nil)
}

func admissionPassHolding(t *testing.T, pool *pgxpool.Pool, engine *Engine, held func(string) bool) {
	t.Helper()
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the test's admission pass", treelock.Exclusive(), func(scoped context.Context, tx pgx.Tx) error {
		scoped = engine.OpenFact(scoped)
		store := record.NewStore()
		read := func() ([]record.Issue, []record.Slot, record.LineFacts) {
			issues, err := store.Issues(scoped, tx)
			if err != nil {
				t.Fatalf("list issues: %v", err)
			}
			facts, err := record.ReadLineFacts(scoped, tx, store, "LEGION", issues)
			if err != nil {
				t.Fatalf("read the line facts: %v", err)
			}
			slots, err := store.Slots(scoped, tx)
			if err != nil {
				t.Fatalf("list slots: %v", err)
			}
			return issues, slots, facts
		}
		issues, slots, facts := read()
		byKey := make(map[string]record.Issue, len(issues))
		for _, issue := range issues {
			byKey[issue.Key] = issue
		}
		live := record.LiveRoots(issues, facts)
		for _, slot := range slots {
			issue, recorded := byKey[slot.Issue]
			_, running := live[issue.Tree]
			if recorded && record.NeedsSlot(issue, byKey[issue.Tree], running) {
				continue
			}
			if err := store.ReleaseSlot(scoped, tx, slot.Issue); err != nil {
				t.Fatalf("release the slot of %s: %v", slot.Issue, err)
			}
		}
		issues, slots, facts = read()
		mirrored, err := store.DispatchIssues(scoped, tx, "LEGION")
		if err != nil {
			t.Fatalf("list the mirror: %v", err)
		}
		rows := blockers.Rows(mirrored)
		rows, facts, _, _, err = blockers.JudgeLine(scoped, tx, store, "LEGION", issues, slots, facts, rows, time.Now())
		if err != nil {
			t.Fatalf("judge the line: %v", err)
		}
		for _, slot := range slots {
			if _, waits := facts.Waits[slot.Issue]; !waits {
				continue
			}
			if err := store.ReleaseSlotForWait(scoped, tx, slot.Issue, time.Date(2026, 11, 13, 8, 0, 0, 0, time.UTC)); err != nil {
				t.Fatalf("release the slot of %s for what it waits on: %v", slot.Issue, err)
			}
		}
		issues, slots, facts = read()
		rows, _, line, _, err := blockers.JudgeLine(scoped, tx, store, "LEGION", issues, slots, facts, rows, time.Now())
		if err != nil {
			t.Fatalf("judge the line again: %v", err)
		}
		for _, entry := range line {
			if held != nil && held(entry.Issue.Key) {
				break
			}
			if entry.Kind != record.LineFirstPhase || len(blockers.Holds(rows, entry.Issue)) > 0 {
				continue
			}
			if err := engine.StartFirstPhase(scoped, tx, entry.Issue, rows[entry.Issue.Key].Blockers); err != nil {
				t.Fatalf("StartFirstPhase %s: %v", entry.Issue.Key, err)
			}
		}
		if err := engine.SettleFact(scoped, tx); err != nil {
			return fmt.Errorf("settle: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func treeRoleToken(t *testing.T, issue string, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		t.Fatalf("role token of %s's %s: %v", issue, role, err)
	}
	return string(token)
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}
