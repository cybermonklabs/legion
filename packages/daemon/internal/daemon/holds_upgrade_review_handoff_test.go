package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestHeldReviewHandoffRecoveryThroughMigration(t *testing.T) {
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
			heldReviewHandoffRecovery(t, tc.state)
		})
	}
}

func heldReviewHandoffRecovery(t *testing.T, state string) {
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
	treeStore := outboxTreeStore(t, pool, key)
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
		t.Fatalf("migration queued %d starts before judging the held review; want bare debt only", len(rows))
	}
	var episode int64
	if err := pool.QueryRow(ctx, `select coalesce(min(l.episode),0)
		from core_live_obligations l join core_effects e on (e.core,e.subject,e.id)=(l.core,l.issue,l.episode)
		where l.core='workflow' and l.project='LEGION' and l.issue=$1 and l.generation=$2
			and l.kind='step' and l.subject=$3 and e.kind='owe_entry'
			and e.effect->'Workflow'->'Owe' @> jsonb_build_object('Claim',$4::text,'Task','default','Place',4,'Role','reviewer','Entry',7)`,
		key, generation, subject, token).Scan(&episode); err != nil || episode <= 0 {
		t.Fatalf("migration left no bare debt for the accepted review handoff (verdict %q, episode %d, error %v)", state, episode, err)
	}
	assertHeldUpgradeEpisode(t, pool, key, generation, subject, episode)

	w := coreRuntime(t, pool, engine)
	w.admission = admit.New(records, engine, 1, "LEGION", w.log)
	w.handlers = []intake.Handler{engine, w.admission}
	var queued entryStartRow
	for boot := int64(1); boot <= 2; boot++ {
		if err := w.booted(ctx, boot); err != nil {
			t.Fatalf("apply boot %d for the released review: %v", boot, err)
		}
		w.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now())
		rows := roleStartRows(t, pool, key, role)
		if state == "approved" {
			var open bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from core_live_obligations
				where core='workflow' and project='LEGION' and issue=$1 and generation=$2 and kind='step' and subject=$3)`,
				key, generation, subject).Scan(&open); err != nil || open {
				t.Fatalf("pass %d: live debt after deciding the review = %t (%v); want none", boot, open, err)
			}
			if issue := readIssue(t, pool, key); issue == nil || issue.Phase != phase.Accepting || len(rows) != 0 {
				t.Fatalf("pass %d: decided issue = %+v, reviewer starts = %d; want accepting without a reviewer start", boot, issue, len(rows))
			}
			continue
		}
		if len(rows) != 1 {
			t.Fatalf("pass %d queued %d starts for the held reviewer whose handoff had no verdict; want one for entry %d", boot, len(rows), entry)
		}
		start := rows[0].request
		gotClaim, err := start.ClaimOf("legion", key)
		if err != nil || gotClaim != token || start.Generation != generation || start.PlanTask != task ||
			start.Entry != entry || start.Phase != phase.Reviewing || start.Task == "" || !start.ResendEntry || start.ResumeTask ||
			start.OwedEffect != episode || start.ObligationGeneration != generation || start.Obligation == nil ||
			*start.Obligation != (record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}) {
			t.Fatalf("pass %d queued %+v for %s (%v); want the original reviewer entry and episode %s/%d", boot, start, gotClaim, err, subject, episode)
		}
		if boot > 1 && (rows[0].row.ID != queued.row.ID || string(rows[0].row.Payload) != string(queued.row.Payload)) {
			t.Fatalf("pass %d replaced or changed the reviewer start: before %+v; after %+v", boot, queued, rows[0])
		}
		queued = rows[0]
		assertHandoff()
		if run := roleEntryRun(t, pool, key, role); run.Ref != held.Ref || run.Mark != record.RunOpen || run.Entry != held.Entry || run.Claim != token {
			t.Fatalf("pass %d changed the open review run: before %+v; after %+v", boot, held, run)
		}
	}
	if state == "approved" {
		return
	}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = treeStore
	machine, release, _, err := sup.Create(ctx, before, "")
	if err != nil {
		t.Fatalf("restore the failed reviewer's claim for delivery: %v", err)
	}
	defer release()
	out := w.newOutbox(nil, sup, nil, nil, false)
	out.acts = outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
		return workspace.Workspace{Dir: t.TempDir(), Bookmark: claim.IssueBranch(key)}, nil
	}}
	if err := out.execute(ctx, queued.row); err != nil {
		t.Fatalf("deliver the reviewer's ordinary start: %v", err)
	}
	machine.Wait()
	got := machine.Claim()
	if launches := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); launches != 1 ||
		got.Pending == nil || got.Pending.Entry != entry || got.Pending.PlanTask != task {
		t.Fatalf("reviewer made %d launches and holds pending work %+v; want one launch carrying original entry %d of %s", launches, got.Pending, entry, task)
	}
	assertHandoff()
}
