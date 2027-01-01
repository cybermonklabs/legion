package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The release before left task a at its tester, step 2 of the owner's plan implementer, tester,
// reviewer, and this release imported it. A rollback ran the release before again, as
// continueEarlierTester rolls one back: it ended the tester's run with a pass at the implementer's
// head, moved the task to its review, and started the reviewer at that head, as each start does
// with the totals it read of the reviewer's launches and the run's step record queued for
// Dispatch. The next boot of this release captures the review as a continuation of the import
// and delivers the step record. Dispatch's publisher had recorded the checks at that head before
// the upgrade, none of them for the pull request, and the recorded checks decide a tester's report
// (workflowstore's TestingDecision). So Dispatch passes the tester's report, accepts the
// continuation, and the reviewer goes on.
func TestAReviewTheReleaseBeforeStartedInARollbackGoesOnAfterTheTestersPass(t *testing.T) {
	t.Parallel()
	b := seedRolledBackReview(t, false)
	b.r.boot()
	if !testwait.Holds(stepRecordsWait, time.Second, b.continued) {
		t.Fatalf("Dispatch took no continuation of the review %s of %s within %s: Dispatch holds the tester's attempt %s with a "+
			"report: %t; the daemon's tries of the continuation: %q", b.pending, b.r.key, stepRecordsWait, b.tester, b.testerReported(), b.refusals())
	}
	if !b.testerReported() {
		t.Fatalf("Dispatch took the continuation of the review %s of %s, but holds the tester's attempt %s with no report",
			b.pending, b.r.key, b.tester)
	}
	b.r.awaitLaunch(b.r.token(claim.RoleReviewer))
}

const staleRefusalsWait = 3 * time.Minute

// The same rollback, but the tester hands off another head than the implementer's, where the
// review's launch starts. The import cannot prove that Dispatch's attempt of the tester tested that
// head, so it gives Dispatch no pass, and Dispatch refuses the review's continuation as stale at each
// try. The architect hears of it once: at the first refusal of a retry the daemon scheduled after
// Dispatch's first refusal of the same kept request, with Dispatch's refusal, and not again after a
// restart.
func TestTheArchitectHearsOnceOfAContinuationDispatchRefusesAsStale(t *testing.T) {
	t.Parallel()
	b := seedRolledBackReview(t, true)
	b.r.boot()
	b.refusedAtLeast(3)
	b.heardOnce("after 3 refusals")
	if b.testerReported() {
		t.Fatalf("Dispatch holds a report of the tester's attempt %s of %s, want none: the tester handed off another head than "+
			"the one its launch starts at, so the import forwards no pass", b.tester, b.r.key)
	}
	tries := len(b.refusals())
	b.r.d.stop()
	rebindHeldPorts(t, &b.r.cfg)
	b.r.boot()
	b.refusedAtLeast(tries + 2)
	b.heardOnce("after a restart and 2 more refusals")
}

// The same stale continuation, but after Dispatch's first refusal the continuation is no longer
// owed: the review's run ended, or the issue moved to another generation. The architect hears
// nothing of the refusals that follow.
func TestTheArchitectHearsNothingOfAStaleContinuationNoLongerOwed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, statement string
	}{
		{"the review's run ended", `update step_starts set run = 'ended' where issue = $1 and record->>'id' = $2`},
		{"the issue moved to another generation", `update issues set generation = generation + 1 where key = $1 and $2 <> ''`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := seedRolledBackReview(t, true)
			b.r.boot()
			b.refusedAtLeast(1)
			if _, err := b.r.st.Pool().Exec(context.Background(), tc.statement, b.r.key, b.pending); err != nil {
				t.Fatalf("write that %s for %s: %v", tc.name, b.r.key, err)
			}
			b.refusedAtLeast(len(b.refusals()) + 2)
			if heard := b.r.importNoticesOf(b.pending); len(heard) != 0 {
				t.Fatalf("the architect of %s heard %+v of the continuation %s, want nothing: %s after Dispatch's first refusal",
					b.r.key, heard, b.pending, tc.name)
			}
		})
	}
}

// The same rollback, but Dispatch's publisher has recorded no checks at the tested head yet. The
// tester's pass waits for them in Dispatch (workflowstore's TestingDecision), so Dispatch refuses the
// review's continuation as stale at each try. Dispatch received the pass at this boot, less than 10
// minutes before, and Dispatch itself tells the architect of a tester's report that still waits 10
// minutes after it came. So the refusals tell the architect nothing. Once the checks are recorded,
// Dispatch passes the report and takes the continuation, the reviewer goes on, and the architect has
// heard nothing of the refusals.
func TestTheArchitectHearsNothingOfAContinuationWhileTheTestersPassWaitsForItsChecks(t *testing.T) {
	t.Parallel()
	b := seedRolledBackReviewChecked(t, false, false)
	b.r.boot()
	b.refusedAtLeast(3)
	if decision := b.testerDecision(); decision != string(report.TaskWaiting) {
		t.Fatalf("Dispatch decides the tester's attempt %s of %s %q after %d refusals of the review's continuation, want %q: "+
			"no checks are recorded at the tested head %s", b.tester, b.r.key, decision, len(b.refusals()), report.TaskWaiting, b.head)
	}
	if heard := b.r.importNoticesOf(b.pending); len(heard) != 0 {
		t.Fatalf("the architect of %s heard %+v of the continuation %s after %d refusals, want nothing: the tester's pass, an input "+
			"of the review, waits for its checks in Dispatch", b.r.key, heard, b.pending, len(b.refusals()))
	}
	b.publishedChecks()
	if !testwait.Holds(stepRecordsWait, time.Second, b.continued) {
		t.Fatalf("Dispatch took no continuation of the review %s of %s within %s after the checks at %s were recorded: Dispatch "+
			"decides the tester's attempt %s %q; the daemon's tries of the continuation: %q", b.pending, b.r.key, stepRecordsWait, b.head,
			b.tester, b.testerDecision(), b.refusals())
	}
	if heard := b.r.importNoticesOf(b.pending); len(heard) != 0 {
		t.Fatalf("the architect of %s heard %+v of the continuation %s, want nothing: Dispatch took it once the checks were recorded",
			b.r.key, heard, b.pending)
	}
	b.r.awaitLaunch(b.r.token(claim.RoleReviewer))
}

func (b *rolledBackReview) refusedAtLeast(n int) {
	b.r.t.Helper()
	if !testwait.Holds(staleRefusalsWait, time.Second, func() bool { return len(b.refusals()) >= n }) {
		b.r.t.Fatalf("Dispatch refused the continuation %s of %s %d times within %s, want at least %d: %q",
			b.pending, b.r.key, len(b.refusals()), staleRefusalsWait, n, b.refusals())
	}
}

func (b *rolledBackReview) heardOnce(when string) {
	b.r.t.Helper()
	heard := b.r.importNoticesOf(b.pending)
	if len(heard) != 1 || !strings.Contains(heard[0].Reason, "RUN_REPORT_CONFLICT") || !strings.Contains(heard[0].Reason, b.tester) {
		b.r.t.Fatalf("the architect of %s heard %+v of the continuation %s %s, want one notice that names Dispatch's refusal "+
			"RUN_REPORT_CONFLICT and the tester's attempt %s, an input of the review with no report in Dispatch", b.r.key, heard, b.pending, when, b.tester)
	}
}

type rolledBackReview struct {
	r       *leftIssueRig
	tester  string
	pending string
	head    string
}

func seedRolledBackReview(t *testing.T, anotherHead bool) *rolledBackReview {
	t.Helper()
	return seedRolledBackReviewChecked(t, anotherHead, true)
}

func seedRolledBackReviewChecked(t *testing.T, anotherHead, checked bool) *rolledBackReview {
	t.Helper()
	ctx := context.Background()
	left := leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "tester", "reviewer"}, place: 2}
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), left)
	r.boot()
	b := &rolledBackReview{r: r}
	for _, attempt := range r.importedWorkflow().Attempts {
		if attempt.LegacyPlace == 2 && attempt.Current && attempt.Report == nil {
			b.tester = attempt.ID
		}
	}
	if b.tester == "" {
		t.Fatalf("the first import of %s holds no current tester's attempt without a report", r.key)
	}
	r.d.stop()
	back, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := r.st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s of %s in the release before's columns: %v", what, r.key, err)
		}
	}
	exec("the way back to "+fmt.Sprint(migrations.RetainedTaskHistory-1), back)
	branch := claim.IssueBranch(r.key)
	if err := r.st.Pool().QueryRow(ctx, `select handoff_commit from phases where issue = $1 and role = 'implementer'`, r.key).Scan(&b.head); err != nil {
		t.Fatalf("read the implementer's head of %s: %v", r.key, err)
	}
	if anotherHead {
		b.head = r.repo.Commit(t, branch, map[string]string{r.key + "-tested.txt": "the tester's change\n"}, r.key+": the tester's change")
	}
	if checked {
		b.publishedChecks()
	}
	tester, reviewer := r.token(claim.RoleTester), r.token(claim.RoleReviewer)
	testerSession, reviewerSession := r.sessions[claim.RoleTester], "ses_reviewer_"+strings.ToLower(r.key)
	const handoff = "5b2f8c1e-0d4a-4e7b-9a63-2f1c8d7e6a50"
	exec("the end of the tester's run", `update step_starts set run = 'ended', end_commit = $2,
		record = record || jsonb_build_object('result', 'passed', 'report', $3::text, 'session', $4::text, 'ended_at', now(), 'endCommit', $2::text)
		where issue = $1 and kind = 'step' and place = 2`, r.key, b.head, handoff, testerSession)
	exec("the tester's handoff", `update phases set completed_at = now(), verdict = 'pass', handoff_commit = $2,
		handoff_record = $3, handoff_version = 1, handoff_report = '{}', handoff_session = $4, summary = 'Tested.'
		where issue = $1 and role = 'tester'`, r.key, b.head, handoff, testerSession)
	exec("the tester's idle claim", `update claims set state = 'idle' where token = $1`, string(tester))
	exec("the move of task a to its review", `update plan_tasks set position = 3 where issue = $1 and task = 'a'`, r.key)
	var artifact string
	if err := r.st.Pool().QueryRow(ctx, `select artifact_id from issue_plans where issue = $1`, r.key).Scan(&artifact); err != nil {
		t.Fatalf("read the plan of %s: %v", r.key, err)
	}
	version := record.PlanVersion{Issue: r.key, Generation: 1, Source: record.PlanSourceOwner, ArtifactID: artifact, Version: 1}
	step := record.PlanStep{Issue: r.key, Generation: 1, Task: "a", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer"}
	entered := r.releaseBeforeTask(3)
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := putLegacyStepRun(ctx, tx, version, branch, legacyStepRun{Step: step, Claim: reviewer, Starts: 1,
			Entry:     record.RunEntry{Entry: 1, Task: entered, Given: entered, From: phase.Phase(r.enteredFrom(3))},
			StartedAt: time.Now().UTC().Truncate(time.Microsecond), Mark: record.RunOpen, StartCommit: b.head, Session: reviewerSession}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update step_starts set start_totals = $2::jsonb where issue = $1 and kind = 'step' and place = 3`,
			r.key, releaseBeforeStartTotals); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			select 'step_record', issue, record, 0, now(), '' from step_starts where issue = $1 and kind = 'step' and place = 3`, r.key)
		return err
	}); err != nil {
		t.Fatalf("open the reviewer's run of %s with its start's totals and its step record queued for Dispatch: %v", r.key, err)
	}
	exec("the reviewer's row", `insert into phases (issue, role, claim, entry, step_task, step_place, verdict, handoff_commit)
		values ($1, 'reviewer', $2, 1, 'a', 3, '', '')`, r.key, string(reviewer))
	exec("the reviewer's claim", `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry, given_entry)
		values ($1, $2, $3, $3, 'reviewer', 1, $4, $5, 'working', 0, 0, 0, 0, 1, 1, 1)`,
		string(reviewer), r.project, r.key, reviewerSession, sessionFile(reviewerSession))
	writePrompt(t, r.cfg, reviewer)
	r.keepSessionFile(r.key, reviewerSession)
	if _, err := r.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store of %s forward again: %v", r.key, err)
	}
	if err := r.st.Pool().QueryRow(ctx, `select run::text from task_workflow_continuations where issue = $1`, r.key).Scan(&b.pending); err != nil {
		t.Fatalf("the migration captured no continuation of the review of %s: %v", r.key, err)
	}
	rebindHeldPorts(t, &r.cfg)
	return b
}

func (b *rolledBackReview) continued() bool {
	b.r.t.Helper()
	var accepted bool
	if err := b.r.st.Pool().QueryRow(context.Background(), `select receipt is not null from task_workflow_continuations
		where issue = $1 and run = $2::uuid`, b.r.key, b.pending).Scan(&accepted); err != nil {
		b.r.t.Fatalf("read the continuation %s of %s: %v", b.pending, b.r.key, err)
	}
	return accepted
}

func (b *rolledBackReview) testerReported() bool {
	b.r.t.Helper()
	snapshot, err := typedPlanDispatchClient(b.r.t, b.r.cfg).WorkflowSnapshot(context.Background(), b.r.key)
	if err != nil {
		b.r.t.Fatalf("read Dispatch's workflow of %s: %v", b.r.key, err)
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.ID == b.tester {
			return attempt.Report != nil && attempt.Report.Facts.Verdict == "pass" && attempt.Report.Facts.Commit == b.head
		}
	}
	return false
}

func (b *rolledBackReview) testerDecision() string {
	b.r.t.Helper()
	snapshot, err := typedPlanDispatchClient(b.r.t, b.r.cfg).WorkflowSnapshot(context.Background(), b.r.key)
	if err != nil {
		b.r.t.Fatalf("read Dispatch's workflow of %s: %v", b.r.key, err)
	}
	for _, attempt := range snapshot.Attempts {
		if attempt.ID == b.tester {
			return attempt.Decision
		}
	}
	return ""
}

func (b *rolledBackReview) refusals() []string {
	b.r.t.Helper()
	var tries []string
	for _, line := range loggedLines(b.r.t, b.r.logs.String(), "could not reconcile a task issue") {
		if line["issue"] == b.r.key {
			tries = append(tries, fmt.Sprint(line["error"]))
		}
	}
	return tries
}

func (b *rolledBackReview) publishedChecks() {
	t, ctx := b.r.t, context.Background()
	t.Helper()
	var repo, branch string
	var number int64
	if err := b.r.st.Pool().QueryRow(ctx, `select repo, number, branch from pull_requests where issue = $1`, b.r.key).Scan(&repo, &number, &branch); err != nil {
		t.Fatalf("read the pull request of %s: %v", b.r.key, err)
	}
	conn, err := pgx.Connect(ctx, b.r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		values ($1, $2, 3570) on conflict (project, repo) do nothing`, b.r.project, repo); err != nil {
		t.Fatalf("record the GitHub repository of %s as Dispatch's GitHub reader does: %v", b.r.key, err)
	}
	tag, err := conn.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, title, url,
		 attribution_source, attribution_complete, event_at, checked_at, verified_head_repository,
		 verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id)
		values ($1, $2, $3, $4, 'main', $5, 'open', $6, $7, $8, 'title_body', true, now(), now(),
		 $1, $3, now(), 3570, $9)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, event_at = excluded.event_at,
		 checked_at = excluded.checked_at, verified_repository_head_sha = excluded.verified_repository_head_sha,
		 verified_repository_event_at = excluded.verified_repository_event_at
		where pull_request_heads.issue_key = excluded.issue_key`, repo, number, b.head, branch, b.r.repo.Head(t, "main"), b.r.key,
		b.r.key+": "+b.r.left.task, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), number)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the pull request #%d of %s at %s as Dispatch's GitHub reader does: %d rows, %v",
			number, b.r.key, b.head, tag.RowsAffected(), err)
	}
	if _, err := conn.Exec(ctx, `select check_states_owe($1)`, b.r.key); err != nil {
		t.Fatalf("leave the check states of %s owed to Dispatch's publisher: %v", b.r.key, err)
	}
	var published bool
	var readErr error
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		readErr = conn.QueryRow(ctx, `select exists (select from check_state_sets
				where issue_key = $1 and lower(repo) = lower($2) and head_sha = $3)
			and not exists (select from check_states_owed where issue_key = $1 and due_at <= now())`,
			b.r.key, repo, b.head).Scan(&published)
		return readErr == nil && published
	}) {
		t.Fatalf("Dispatch's publisher published no check set of %s at %s within %s (last read: %v)", b.r.key, b.head, stepRecordsWait, readErr)
	}
}
