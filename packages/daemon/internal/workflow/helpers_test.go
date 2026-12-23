package workflow

import (
	"context"
	"crypto/sha256"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/reviewround"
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

// currentFixtureReviewEntry asks the fixture to use the standing reviewer's entry.
const currentFixtureReviewEntry = -1

// reviewerSubmitted describes an App review by the shared reviewer's claim at its current entry.
// Use submittedAt for an explicit entry, including zero to test a missing entry.
func reviewerSubmitted(head string) *record.SubmittedReview {
	return submittedAt(reviewClaim, head, currentFixtureReviewEntry)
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

// withReviewSubmission records the provenance ordinarily written by the App's submit route.
// Tests that deliver webhooks with no inline submission are left untouched.
func withReviewSubmission(t *testing.T, pool *pgxpool.Pool, engine *Engine, fact intake.Fact) intake.Fact {
	t.Helper()
	review, ok := fact.(intake.PullRequestReview)
	if !ok || review.Submitted == nil || !review.Decides() {
		return fact
	}
	ctx := t.Context()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		pr, err := engine.pullRequest(ctx, tx, review.Repo, review.Number)
		if err != nil || pr == nil {
			return err
		}
		submitted := *review.Submitted
		if review.ID == 0 {
			// Old fixtures omitted the GitHub ID for an otherwise ordinary App submission.
			// Give each one a fresh ID without colliding with explicitly numbered reviews.
			if err := tx.QueryRow(ctx, `select greatest(coalesce(max(review_id), 0), 1000000000000) + 1
				from submitted_reviews where lower(repo) = lower($1)`, pr.Repo).Scan(&review.ID); err != nil {
				return err
			}
		}
		records := record.NewStore()
		recorded, err := records.SubmittedReviewOf(ctx, tx, pr.Repo, review.ID)
		if err != nil {
			return err
		}
		if recorded != nil {
			review.Submitted = nil // A redelivery gets its provenance from the stored submission.
			return nil
		}
		if submitted.Entry == currentFixtureReviewEntry {
			scope, found, err := engine.issueOfPullRequest(ctx, tx, *pr)
			if err != nil || !found {
				return err
			}
			entry, err := engine.entryRunOn(ctx, tx, scope.issue, scope.walk, claim.RoleReviewer)
			if err != nil {
				return err
			}
			submitted.Entry = entry.Entry.Entry
			if place, placed := scope.walk.runPlace(claim.RoleReviewer); placed && submitted.Entry == 0 {
				// Some fixtures pre-open the run but do not deliver a worker task. Give
				// that run an entry without opening another run or giving it a task.
				tag, err := tx.Exec(ctx, `update step_starts
					set entry = (select coalesce(max(entry), 0) + 1 from step_starts where issue = $1 and role = 'reviewer')
					where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5
						and role = 'reviewer' and run = 'open' and entry = 0`,
					pr.Issue, int64(scope.issue.Generation), place.Task, place.Kind, place.Place)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 0 {
					entry, err := engine.entryRunOn(ctx, tx, scope.issue, scope.walk, claim.RoleReviewer)
					if err != nil {
						return err
					}
					submitted.Entry = entry.Entry.Entry
				}
			}
		}
		review.Submitted = &submitted
		if submitted.Claim == "" || !reviewround.IsHead(submitted.Head) {
			// Negative controls can carry provenance that the submit route cannot store.
			return nil
		}
		event := record.ReviewApprove
		if review.State == "changes_requested" {
			event = record.ReviewRequestChanges
		}
		submitted.Request = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s:%d", strings.ToLower(pr.Repo), review.ID))))
		submitted.Issue, submitted.Repo, submitted.Number = pr.Issue, pr.Repo, pr.Number
		submitted.Event, submitted.ReviewID = event, review.ID
		submitted.SubmittedAt, submitted.RecordedAt = review.SubmittedAt, engine.now()
		return records.PutSubmittedReview(ctx, tx, submitted)
	})
	return review
}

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
	raw := applyFactsRaw(t, pool, engine)
	return func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result := raw(id, fact)
		joinsEndAll(t, pool, engine)
		return result
	}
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
		fact = withReviewSubmission(t, pool, engine, fact)
		result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, engine, admissionStub{})
		if err != nil {
			t.Fatalf("ApplyFact %s: %v", id, err)
		}
		factLeft(t, pool)
		return result
	}
}

func complete(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.HandoffComplete) intake.Result {
	t.Helper()
	result := completeRaw(t, pool, engine, id, fact)
	joinsEndAll(t, pool, engine)
	return result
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
