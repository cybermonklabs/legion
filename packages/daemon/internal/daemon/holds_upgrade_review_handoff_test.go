package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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

func heldReviewHandoffRelease(t *testing.T, state string) {
	t.Helper()
	const key, repo, head = "LEGION-208", "acme/widgets", "0123456789abcdef0123456789abcdef01234567"
	const generation, place, entry = 1, 4, 7
	const role, task, work = claim.RoleReviewer, "default", "Review the recorded head and submit its verdict."
	const subject = key + "/default/4/reviewer/7"
	const session = "review-session"
	const number = 42
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool, records := st.Pool(), record.NewStore()
	token := mustClaimToken(t, key, role)
	now := time.Now().UTC().Truncate(time.Microsecond)

	branch := claim.IssueBranch(key)
	pr := record.PullRequest{Issue: key, Repo: repo,
		Number: number, Base: "main", Branch: branch, HeadSHA: head, CheckedHead: head,
		Failing: []string{}, CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean, StateReadAt: now}
	report := record.PhaseRow{Issue: key, Role: role, Claim: token, StepTask: task, StepPlace: place, CompletedAt: now,
		HandoffRecord: "review-1", HandoffVersion: 1, HandoffCommit: head,
		HandoffSession: session, HandoffReport: "Reviewed this head.", Summary: "reviewed"}
	var submitted record.SubmittedReview
	if state == "approved" {
		approvalAt := time.Now().UTC()
		submitted = record.SubmittedReview{Request: strings.Repeat("a", 64), Issue: key, Repo: repo, Number: number,
			Head: head, Event: record.ReviewApprove, Claim: token, Session: session, Entry: entry,
			ReviewID: 11, SubmittedAt: approvalAt, RecordedAt: approvalAt}
		order := record.ReviewOrder{ID: submitted.ReviewID, SubmittedAt: approvalAt}
		decision := record.ReviewDecision{State: state, Head: head, Body: "Approved.", ReviewID: submitted.ReviewID}
		pr.ReviewSeen, pr.ReviewApplied = order, order
		pr.DirectReview = &record.DirectReview{Order: order, Head: head, Decision: &decision}
		decisionOfRun := decision
		decisionOfRun.PullRequest = &record.StepPullRequest{Repo: repo, Number: number}
		report.Decision = &decisionOfRun
		report.ReviewedHead = head
		report.Reviews = map[claim.Token]record.ReviewRead{token: {Head: head, Entry: entry}}
	}
	if err := seedPredecessor(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: key, Project: "LEGION", Tree: key, Title: "Review",
			Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Phase: phase.Reviewing, Generation: generation,
			Status: "needs_review", DispatchStatus: "needs_review", Rank: "U", HandedOver: true}
		if err := seedLegacyBootIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := putLegacyOpenPullRequest(ctx, tx, pr); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update step_starts set run='ended'
			where (issue,generation,task,kind,place,starts,run)=($1,$2,$3,'step',$4,1,'open')`, key, generation, task, place)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("the predecessor seed ended %d initial reviewer runs, want one", tag.RowsAffected())
		}
		return putLegacyStepRun(ctx, tx, record.PlanVersion{Issue: key, Generation: generation}, branch, legacyStepRun{
			Step: record.TodaysSteps[place-1], Claim: token, Starts: 2, StartedAt: now, Mark: record.RunOpen,
			Entry:       record.RunEntry{Entry: entry, Task: work, Given: work, From: phase.Testing},
			PullRequest: &record.RunPullRequest{Repo: repo, Number: number},
		})
	}); err != nil {
		t.Fatalf("load the predecessor's reviewer plan, pull request and entry: %v", err)
	}
	outboxTreeStore(t, pool, key)
	if err := seedPredecessor(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("give %s the admission slot its work holds: %v", key, err)
	}
	held := predecessorEntryRun(t, st, key, role)
	if held.Mark != record.RunOpen || held.Ref.Generation() != generation || held.Ref.Task().String() != task ||
		held.Ref.Position() != place || held.Claim != token || held.Entry.Entry != entry || !held.PullRequest.Names(repo, 42) {
		t.Fatalf("predecessor review run = %+v; want the open reviewer at default/4, entry 7, on pull request 42", held)
	}
	putFailedClaimAsMain(t, pool, failedClaimAsMain{token: token, key: key, role: role, generation: int64(generation), given: int64(entry),
		session: session, sessionFile: "/tmp/review-session.jsonl"}, now)

	restore := openRetainedHistory(t, st)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if state == "approved" {
			if err := records.PutSubmittedReview(ctx, tx, submitted); err != nil {
				return err
			}
		}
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

	restore()
	phases := "phases"
	assertHandoff := func() {
		t.Helper()
		var commit, id, body, from, verdict, decisionHead string
		var version int
		var completedAt time.Time
		if err := pool.QueryRow(ctx, `select handoff_commit,handoff_record,handoff_version,handoff_report,handoff_session,completed_at,
			coalesce(decision->>'state',''),coalesce(decision->>'head','') from `+phases+`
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
	var beforeState string
	var beforeGiven, beforeServed int64
	var beforePending bool
	if err := pool.QueryRow(ctx, `select c.state, c.given_entry, c.served_entry,
		exists (select 1 from pending_task_deliveries d where d.claim_token = c.token)
		from claims c where c.project = 'legion' and c.token = $1`, string(token)).
		Scan(&beforeState, &beforeGiven, &beforeServed, &beforePending); err != nil || beforeState != string(supervise.StateFailed) ||
		beforeGiven != int64(entry) || beforeServed != int64(entry) || beforePending {
		t.Fatalf("predecessor reviewer claim is %s, given %d, served %d, pending delivery %t (%v); want failed with entry 7 given and served, no pending delivery",
			beforeState, beforeGiven, beforeServed, beforePending, err)
	}
	assertHandoff()

	applyObsoleteHoldsByHand(t, st)
	if issue := predecessorIssue(t, st, key); issue == nil || issue.Phase != phase.Reviewing || issue.Generation != generation {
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
	if run := predecessorEntryRun(t, st, key, role); run.Ref != held.Ref || run.Mark != record.RunOpen ||
		run.Entry != held.Entry || run.Claim != token || !run.PullRequest.Names(repo, number) {
		t.Fatalf("migration changed the open review run: before %+v; after %+v", held, run)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the held review: %v", err)
	}
	phases = "retained_phases"
	assertHandoff()
	after, ok, err := st.ClaimOfProject(ctx, "legion", token)
	if err != nil || !ok || after.State != supervise.StateFailed || after.GivenEntry != entry ||
		after.ServedEntry != entry || after.Pending != nil || after.Session != session {
		t.Fatalf("after migration, reviewer claim = %+v (found %t, error %v); want failed with session %s and entry 7 given and served, no pending delivery",
			after, ok, err, session)
	}
}
