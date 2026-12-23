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

// corePool is pool as the workflow core's runner takes it (corerun.Pool): the daemon's hand-out of
// a raw fixture pool (testpg.ForProject), the same one a fact of these tests applies on, since the
// runner's own transaction inside a fact (corerun's Apply) joins the fact's only on that pool
// (pg.ErrTransactionOnAnotherPool), and it waits in that pool's fact gate as the daemon's does.
func corePool(pool store.TxPool) corerun.Pool {
	return testpg.ForProject(pool).(corerun.Pool)
}

// refusalCode is the code of a fact's refusal, or "" when it was not refused.
func refusalCode(result intake.Result) string {
	if result.Refusal == nil {
		return ""
	}
	return result.Refusal.Code
}

// namesInOrder says whether text names each of names, each after the one before it: a check of
// which names a task or a notice holds, and in what order, that reads none of the words between.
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

// A review the reviewer submits through the daemon decides a round only when the head the daemon
// posted it at is the pull request's current head, and the daemon posts a review only at a head
// spelled as GitHub spells it - 40 lowercase hexadecimal characters (record.SubmittedReview,
// refusesRound). So every fixture whose round a review decides seeds its heads from these, one per
// head of the branch, and gives its reviews a record with reviewerSubmitted.
const (
	// headEarlier is a head the branch left before headOne, for a fixture that needs a head no
	// round of it stands at.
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

// submittedAt is the daemon's record of a review submitted at head for by while by served entry.
func submittedAt(by claim.Token, head string, entry int64) *record.SubmittedReview {
	return &record.SubmittedReview{Claim: by, Head: head, Entry: entry}
}

// roundSubmitted is the daemon's record of by's review of the round that stands, submitted while
// by served the entry LEGION-208's reviewer stands on when the review is built, its run's
// (entryOf, record.RunEntry.Entry). Build the review after the round's entry is raised.
func roundSubmitted(t *testing.T, pool *pgxpool.Pool, by claim.Token, head string) *record.SubmittedReview {
	t.Helper()
	return submittedAt(by, head, entryOf(t, pool, "LEGION-208", claim.RoleReviewer).Entry.Entry)
}

// submittedBy is the record reviewerSubmitted gives a review the review App submitted, and none for
// anyone else's: a person's review decides on the commit_id the webhook carried it with
// (refusesRound).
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

// mergingEngine is an engine of a gated project with a fixed clock, which the tests that drive an
// issue through its later phases share.
func mergingEngine() *Engine {
	return mergingEngineAt(time.Date(2026, 9, 25, 0, 0, 0, 0, time.UTC))
}

// mergingEngineAt is mergingEngine with its clock at now.
func mergingEngineAt(now time.Time) *Engine {
	return New(record.NewStore(), Config{
		Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		// The project opens its production check with the tester, the role a project that names
		// no production_check gets (INFRA-809); an engine with no role opens no check at all.
		ProductionCheckRole: claim.RoleTester,
		Clock:               func() time.Time { return now },
	}, nil, testCore)
}

// applyFacts is applyFactsRaw that then ends the join of each task whose step waits for one
// (joinsEndAll), as the outbox's row of that join ends it: a task that starts on a branch of its
// own starts its step when its join ends, so a test whose fact starts such a task reads the plan
// as the start left it once the join ended. A test of the wait itself applies its facts raw.
func applyFacts(t *testing.T, pool *pgxpool.Pool, engine *Engine) func(id string, fact intake.Fact) intake.Result {
	raw := applyFactsRaw(t, pool, engine)
	return func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result := raw(id, fact)
		joinsEndAll(t, pool, engine)
		return result
	}
}

// applyFactsRaw applies each fact to pool through engine, failing the test on an error, and
// returns the fact's result. The boot's open of each run no start counted comes before each fact
// (bootBefore), as it comes before any fact the daemon applies, and what the fact left is kept
// for the next pass's check (factLeft). A plan given carries the read of the plan in force that
// register_plan makes before its fact (heldAsRead), from the plans given through the same apply.
// A completion applies as the route applies it (completeRaw), so a table of facts of every kind
// applies each as the daemon does.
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

// complete applies fact, a phase worker's completion, under id as the completion route applies
// it (internal/api's handoff.go): the workflow core's runner over engine first (completion), then
// engine and admission, in the fact's own transaction, with the boot's pass before it and the
// joins its start waits for ended after it, as applyFacts gives every other fact.
func complete(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.HandoffComplete) intake.Result {
	t.Helper()
	result := completeRaw(t, pool, engine, id, fact)
	joinsEndAll(t, pool, engine)
	return result
}

// completeRaw is complete with the joins left waiting, as applyFactsRaw leaves them.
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

// completion is the handler the completion route applies a completion under id through: the
// workflow core's runner over engine (runnerOf), given each completion as the route sends it
// (routed).
func completion(pool store.TxPool, engine *Engine, id string) intake.Handler {
	return routedCompletion{workflowcore.Completion(runnerOf(corePool(pool), workflowcore.New(adapterStore(engine), engine), engine), id)}
}

// adapterStore is the store the workflow core's adapter reads over engine: engine's own, less the
// counter of a test that counts the engine's reads up to a start (pullReads), so the count is of
// the engine's start path alone, not of the core's load of its state.
func adapterStore(engine *Engine) record.Store {
	if reads, ok := engine.store.(*pullReads); ok {
		return reads.Store
	}
	return engine.store
}

// runnerOf is the workflow core's runner of core, the adapter over engine's writes, on engine's
// clock, as the daemon builds it over its own engine (internal/daemon's openWorkflow).
func runnerOf(pool corerun.Pool, core workflowcore.Core, engine *Engine) workflowcore.CompletionRunner {
	return workflowcore.Runner(pool, core).WithClock(engine)
}

// testCore is the workflow core of each engine this package's tests build (CoreDoor), as
// internal/workflow/workflowtest's Core builds it for other packages' tests: the adapter over the
// engine's store less a test's counter of the engine's own reads (adapterStore), so that count is
// of the engine's start path alone, and the core's runner on the engine's clock. The engine applies
// each event in its fact's transaction (corerun.Runner.ApplyIn), which takes no pool, so the runner
// holds none.
func testCore(_ record.Store, e *Engine) CoreEvents {
	core := workflowcore.New(adapterStore(e), e)
	return workflowcore.NewEvents(workflowcore.Runner(nil, core).WithClock(e), core)
}

// routedCompletion is runner, the runner's handler, given each completion as the route sends it.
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

// routed is fact as the route sends it of issue and its plan stored (each nil where the store
// holds none). A test's completion names the generation of the run its claim serves (Generation)
// and leaves Serving unset, where the route sets both to it. It leaves OwnClaim unset, which the
// route reads off the claim (api's ownClaim). Of a plan of one task it names no task, where the
// route names the task it stands on whatever the plan's count of tasks (api's handoffPosition).
// A completion naming a handoff record of a phase whose record its role writes carries the
// report the route wrote that record from, which a test that names a record leaves empty.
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

// writesRecord says role's completion is of a phase whose handoff record it writes
// (phase.Handoff): a plan-defined role writes none, nor does the implementer
// of a retro, the implementer's completion while issue stands in retro or merging.
func writesRecord(role claim.Role, issue *record.Issue) bool {
	for _, p := range []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing} {
		if _, writer, _ := phase.Handoff(p); writer == role {
			return role != claim.RoleImplementer || issue == nil || (issue.Phase != phase.Retro && issue.Phase != phase.Merging)
		}
	}
	return false
}

// heldAsRead is fact, where it is a plan given that carries no read of the plan in force
// (intake.PlanGiven.Held), with the read register_plan makes before its fact (api's heldAt): the
// version in force at its generation, and, where the version given is a later version of the same
// document, that version's tasks as the plan given at that version holds them. documents is every
// plan given through the same apply, by issue, document and version, which stands for what
// Dispatch serves of each version; heldAsRead adds fact's own. A version in force no give wrote,
// one a test seeded, reads as blocks that name no part, parent or owner. A fact that carries a
// read keeps it, so a test can give the read of a version that is no longer in force.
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

// documentKey is the key heldAsRead keeps the plan given at version of issue's document artifactID
// under.
func documentKey(issue, artifactID string, version int) string {
	return issue + " " + artifactID + "@" + strconv.Itoa(version)
}

// namedReport is fact with the check instance a report names, as the route sends it: the route
// refuses a report without check_opened_at and gives the fact the OpenedAt of the open check it
// matched (api's checkReport). A test's report that names no instance is given the OpenedAt of the
// issue's check as it stands, so it names that check; one that names an instance keeps it, and an
// issue with no check keeps a report as it is.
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

// messageBodies is every Dispatch message the outbox holds, in order.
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
