package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// An earlier release held a reviewer after its technical handoff: the reviewer at default/4 took
// entry 7, completed its step with a handoff (its phases row completed), and its claim failed while
// its run stayed open; the issue's copy is held from reviewing. In approved, the review App's
// approval of the recorded head was taken while the issue was held. The migration releases the task
// as it releases every completed step: it writes no step obligation, no point and no start for the
// reviewer, and leaves the handoff, the decision, the run and the claim as they were, so the issue
// stands at reviewing. Before, the migration staged the reviewer's entry 7 as an open step
// obligation, for a review-round judge before any reviewer start.
func TestAHeldReviewerWhoseHandoffStandsIsReleasedAsACompletedStepThroughMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state string
	}{
		{name: "undecided"},
		{name: "approved", state: "approved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			heldReviewHandoffRelease(t, tc.state)
		})
	}
}

// heldReviewHandoffRelease seeds the held reviewer after its handoff, with the review App's
// decision state taken while held where state names one, migrates once, and reads the rows.
func heldReviewHandoffRelease(t *testing.T, state string) {
	t.Helper()
	const key, repo, head = "LEGION-208", "acme/widgets", "0123456789abcdef0123456789abcdef01234567"
	const generation, place, entry = 1, 4, 7
	const role, task, work = claim.RoleReviewer, "default", "Review the recorded head and submit its verdict."
	const subject = key + "/default/4/reviewer/7"
	const session = "review-session"
	const reviewApp = "legion-reviewer[bot]"
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token := mustClaimToken(t, key, role)
	now := time.Now().UTC().Truncate(time.Microsecond)

	putOutboxIssue(t, pool, records, record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "Review",
		Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Phase: phase.Reviewing, Generation: generation,
		Status: "needs_review", DispatchStatus: "needs_review", Rank: "U", HandedOver: true})
	outboxTreeStore(t, pool, key)
	holdSlot(t, pool, key)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: repo,
			Number: 42, Base: "main", Branch: claim.IssueBranch(key), HeadSHA: head, CheckedHead: head,
			Failing: []string{}, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, StateReadAt: now})
	}); err != nil {
		t.Fatalf("record the review's pull request: %v", err)
	}
	held := seedEntryRun(t, pool, key, role, record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Testing}, now)
	if held.Mark != record.RunOpen || held.Ref.Generation() != generation || held.Ref.Task().String() != task ||
		held.Ref.Position() != place || held.Claim != token || held.Entry.Entry != entry || !held.PullRequest.Names(repo, 42) {
		t.Fatalf("predecessor review run = %+v; want the open reviewer at default/4, entry 7, on pull request 42", held)
	}
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, TreeEpoch: 1,
		Role: role, Generation: 1, ServingGeneration: generation, State: supervise.StateFailed,
		Session: session, SessionFile: "/tmp/review-session.jsonl", GivenEntry: entry, ServedEntry: entry,
		Failure: "the launch budget ran out", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: now, Budgets: supervise.Budgets{LaunchFailures: 3}}); err != nil {
		t.Fatalf("record the failed reviewer on its given entry: %v", err)
	}

	// The predecessor can take a technical handoff, hold the failed reviewer's run, then
	// record an approval while held.
	report := record.PhaseRow{Issue: key, Role: role, Claim: token, StepTask: task, StepPlace: place, CompletedAt: now,
		HandoffRecord: "review-1", HandoffVersion: 1, HandoffCommit: head,
		HandoffSession: session, HandoffReport: "Reviewed this head.", Summary: "reviewed"}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: reviewApp}, quietLogger(), workflowtest.Core)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, report); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason=''
			where (issue,generation,task)=($1,$2,$3)`, key, generation, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='reviewing', hold_reason=null
			where (key,generation)=($1,$2)`, key, generation); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, key, now)
		return err
	}); err != nil {
		t.Fatalf("load the held reviewer's predecessor rows: %v", err)
	}
	if state == "approved" {
		approvalAt := time.Now().UTC()
		submitted := record.SubmittedReview{Request: strings.Repeat("a", 64), Issue: key, Repo: repo, Number: 42,
			Head: head, Event: record.ReviewApprove, Claim: token, Session: session, Entry: entry,
			ReviewID: 11, SubmittedAt: approvalAt, RecordedAt: approvalAt}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutSubmittedReview(ctx, tx, submitted)
		}); err != nil {
			t.Fatalf("record the reviewer's submission to GitHub: %v", err)
		}
		applyFact(t, pool, "github", "held-review-approved", intake.PullRequestReview{
			Repo: repo, Number: 42, ID: submitted.ReviewID, State: state, CommitID: head, HeadSHA: head,
			Author: reviewApp, Body: "Approved.", SubmittedAt: approvalAt, Submitted: &submitted,
		}, engine)
	}

	assertHandoff := func() {
		t.Helper()
		var commit, id, body, from, verdict, decisionHead string
		var version int
		var completedAt time.Time
		if err := pool.QueryRow(ctx, `select handoff_commit,handoff_record,handoff_version,handoff_report,handoff_session,completed_at,
			coalesce(decision->>'state',''),coalesce(decision->>'head','') from phases
			where (issue,step_task,step_place,role,claim)=($1,$2,$3,$4,$5)`,
			key, task, place, role, token).Scan(&commit, &id, &version, &body, &from, &completedAt, &verdict, &decisionHead); err != nil {
			t.Fatalf("read the saved technical review handoff: %v", err)
		}
		if commit != head || id != report.HandoffRecord || version != report.HandoffVersion || body != report.HandoffReport ||
			from != session || !completedAt.Equal(now) || verdict != state ||
			(state == "" && decisionHead != "" || state != "" && decisionHead != head) {
			t.Fatalf("review handoff = commit %q, record %q v%d, body %q, session %q, completed %v, decision %q on %q; want the original handoff and decision %q",
				commit, id, version, body, from, completedAt, verdict, decisionHead, state)
		}
	}
	var heldFrom, taskState string
	if err := pool.QueryRow(ctx, `select i.held_from,t.state
		from issues i join plan_tasks t on (t.issue,t.generation)=(i.key,i.generation)
		where (i.key,i.generation,t.task)=($1,$2,$3) and i.phase='held' and t.running_kind='step' and t.position=$4`,
		key, generation, task, place).Scan(&heldFrom, &taskState); err != nil || heldFrom != "reviewing" || taskState != "held" {
		t.Fatalf("predecessor hold = %q / %q (%v); want the current task held from reviewing", heldFrom, taskState, err)
	}
	if got := roleStartRows(t, pool, key, role); len(got) != 0 {
		t.Fatalf("predecessor held reviewer has %d queued starts; want none", len(got))
	}
	before, ok, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !ok || before.State != supervise.StateFailed || before.GivenEntry != entry ||
		before.ServedEntry != entry || before.Pending != nil {
		t.Fatalf("predecessor reviewer claim = %+v (found %t, error %v); want failed with entry 7 given and served, no pending delivery", before, ok, err)
	}
	assertHandoff()

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the held review: %v", err)
	}
	if issue := readIssue(t, pool, key); issue == nil || issue.Phase != phase.Reviewing || issue.Generation != generation {
		t.Fatalf("after migration, issue = %+v; want its hold cleared, still reviewing at generation 1", issue)
	}
	assertHandoff()
	if rows := roleStartRows(t, pool, key, role); len(rows) != 0 {
		t.Fatalf("migration queued %d starts for the reviewer whose handoff stands; want none, as for any completed step", len(rows))
	}
	var obligations, points int
	var wait string
	if err := pool.QueryRow(ctx, `select (select count(*) from core_live_obligations where core='workflow' and issue=$1),
		(select count(*) from outbox where kind='core_point' and issue=$1), t.state, t.step_wait
		from plan_tasks t where (t.issue,t.generation,t.task)=($1,$2,$3)`, key, generation, task).Scan(&obligations, &points, &taskState, &wait); err != nil {
		t.Fatalf("read the obligations and the task of %s: %v", key, err)
	}
	if obligations != 0 || points != 0 || taskState != "running" || wait != "" {
		t.Fatalf("after migration, %s has %d obligations and %d points, task %s waiting for %q; want no debt for %s and the task running with no wait",
			key, obligations, points, taskState, wait, subject)
	}
	after, ok, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !ok || after.State != supervise.StateFailed || after.GivenEntry != entry ||
		after.ServedEntry != entry || after.Pending != nil {
		t.Fatalf("after migration, reviewer claim = %+v (found %t, error %v); want it as it was: failed with entry 7 given and served, no pending delivery", after, ok, err)
	}
	if run := roleEntryRun(t, pool, key, role); run.Ref != held.Ref || run.Mark != record.RunOpen || run.Entry != held.Entry || run.Claim != token {
		t.Fatalf("migration changed the open review run: before %+v; after %+v", held, run)
	}
}
