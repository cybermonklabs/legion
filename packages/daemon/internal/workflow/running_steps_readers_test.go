package workflow

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// twoRunningTasks writes key's plan at generation of three tasks, each with the steps `implementer
// reviewer tester` of agents of its own: a running at the implementer's step 1, b running at the
// reviewer's step 2, and c stopped at the tester's step 3. The rows are written through the record
// directly, so each task stands where the case puts it without driving its moves, and then the
// copy of where they put key (standAsRows). It answers the issue as the store reads it, whose
// running steps are the implementer's and the reviewer's: a stopped task's step is no running step.
func twoRunningTasks(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) record.Issue {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	roles := plan.BuiltinRoles()
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for i, task := range []string{"a", "b", "c"} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}})
		for position, role := range []string{"implementer", "reviewer", "tester"} {
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task, Position: position + 1, Role: role,
				Type: roles[role].Type, Agent: claim.Agent(role + "-" + task)})
		}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		store := record.NewStore()
		if err := store.PutPlan(t.Context(), tx, v, tasks, steps); err != nil {
			return err
		}
		return store.StopTask(t.Context(), tx, storedTaskID(t, tx, store, key, generation, "c"), "the owner stopped it")
	})
	standAsRows(t, pool, key)
	read := issueRecord(t, pool, key)
	if read == nil {
		t.Fatalf("premise: %s is not recorded", key)
	}
	var running []claim.Role
	for _, step := range read.Running {
		running = append(running, step.Role)
	}
	if want := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}; !slices.Equal(running, want) || len(OpenStepsOf(*read)) != 2 {
		t.Fatalf("premise: %s reads the running steps %+v, want the implementer's and the reviewer's, each taking work", key, read.Running)
	}
	return *read
}

// settlementScopeReads injects record failures after the settlement is written and the
// merge-state hook reads its row again, or, after the settlement is written, while addressing a
// report: the read of the open runs that names each recipient's worker (addressRoles). Earlier
// reads, including putPullRequest's comparison with the previous row, still use the real store.
type settlementScopeReads struct {
	record.Store
	written    bool
	mergeRead  bool
	issueErr   error
	planErr    error
	addressErr error
}

func (s *settlementScopeReads) PutPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	if err := s.Store.PutPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	s.written = true
	return nil
}

func (s *settlementScopeReads) PullRequestRowByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	if s.written {
		s.mergeRead = true
	}
	return s.Store.PullRequestRowByNumber(ctx, tx, repo, number)
}

func (s *settlementScopeReads) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	if s.mergeRead && s.issueErr != nil {
		return nil, s.issueErr
	}
	return s.Store.Issue(ctx, tx, key)
}

func (s *settlementScopeReads) Plan(ctx context.Context, tx pgx.Tx, key string, generation uint64) (*record.StoredPlan, error) {
	if s.mergeRead && s.planErr != nil {
		return nil, s.planErr
	}
	return s.Store.Plan(ctx, tx, key, generation)
}

func (s *settlementScopeReads) OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]record.Run, error) {
	if s.written && s.addressErr != nil {
		return nil, s.addressErr
	}
	return s.Store.OpenRuns(ctx, tx, issues)
}

// A settlement commits through the real Apply even when no task of its plan merges. Unmarked
// runs keep their durable wakes and role messages; marked runs report each new run or status to
// workers and send the owner a ci-failed notice only at a failing head, without inventing a task
// or its next act. A task-owned branch still reaches only that task's steps and keeps its
// merge-state and next-act behavior.
//
// The faults it catches are tellChecks and Apply's merge-state post-hook requiring a merging
// task and rolling the settlement and its outcomes back. Both hooks keep real read errors.
func TestASettlementWithoutASingleMergingTaskCommitsItsWakeAndNews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		task         string
		selectedOff  bool
		enabled      bool
		succeeded    bool
		status       record.CommitStatusState
		wantNotice   bool
		live         claim.Role
		wantWakes    []claim.Role
		wantMessages []claim.Role
	}{
		{name: "unselected run", wantWakes: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, wantMessages: []claim.Role{claim.RoleArchitect}},
		{name: "selected off run", selectedOff: true, wantWakes: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, wantMessages: []claim.Role{claim.RoleArchitect}},
		{name: "live implementer", selectedOff: true, live: claim.RoleImplementer, wantWakes: []claim.Role{claim.RoleReviewer}, wantMessages: []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{name: "a owns the branch", task: "a", wantWakes: []claim.Role{claim.RoleImplementer}, wantMessages: []claim.Role{claim.RoleArchitect}},
		{name: "b owns the branch", task: "b", wantWakes: []claim.Role{claim.RoleReviewer}, wantMessages: []claim.Role{claim.RoleArchitect, claim.RoleImplementer}},
		{name: "b owns the branch and its reviewer is live", task: "b", live: claim.RoleReviewer, wantMessages: []claim.Role{claim.RoleArchitect, claim.RoleReviewer, claim.RoleImplementer}},
		{name: "enabled run reports unresolved scope", enabled: true, wantNotice: true, wantMessages: []claim.Role{claim.RoleImplementer}},
		{name: "enabled run reports to a live implementer", enabled: true, live: claim.RoleImplementer, wantNotice: true, wantMessages: []claim.Role{claim.RoleImplementer}},
		{name: "enabled run reports commit statuses", enabled: true, status: record.CommitStatusFailure, wantNotice: true, wantMessages: []claim.Role{claim.RoleImplementer}},
		{name: "enabled success-only run reports to workers without an owner copy", enabled: true, succeeded: true, status: record.CommitStatusSuccess, wantMessages: []claim.Role{claim.RoleImplementer}},
		{name: "enabled failed-status-only run notifies the owner", enabled: true, succeeded: true, status: record.CommitStatusFailure, wantNotice: true, wantMessages: []claim.Role{claim.RoleImplementer}},
		{name: "enabled run on a task branch keeps its merge-state read", enabled: true, task: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			const key = "LEGION-208"
			issueBefore := twoRunningTasks(t, rig.pool, key, wakeIssueGeneration)
			seedReleasedClaim(t, rig.pool, claim.RoleReviewer, "session-reviewer")
			seedReleasedClaim(t, rig.pool, claim.RoleTester, "session-tester")
			if tc.task != "" {
				seedTaskBranch(t, rig.pool, key, "a", "legion/LEGION-208.a")
				seedTaskBranch(t, rig.pool, key, "b", "legion/LEGION-208.b")
				pr := record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion",
					Number: 42, Branch: "legion/LEGION-208." + tc.task, HeadSHA: "head1", Failing: []string{}}
				if tc.task == "a" {
					pr.ConflictingHead = "head1"
					pr.HeadChecks = record.HeadChecksRunning
				}
				seedPR(t, rig.pool, pr)
			}
			if tc.live != "" {
				tag, err := rig.pool.Exec(t.Context(), `update claims set state = 'idle', suspended_by = '' where token = $1`, string(wakeToken(t, tc.live)))
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("make the %s live: %d claims changed, %v", tc.live, tag.RowsAffected(), err)
				}
			}
			if tc.enabled || tc.selectedOff {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					if tc.enabled {
						return rig.engine.store.MarkRunFixesCI(t.Context(), tx, key, wakeIssueGeneration)
					}
					return rig.engine.store.SettleRunFixesCI(t.Context(), tx, key, wakeIssueGeneration)
				})
			}
			// Consumption reads the stored choice, not the opposite current default.
			rig.engine.cfg.FixesCI = new(!tc.enabled)
			var reads []PullRequestKey
			rig.engine.cfg.ReadMergeState = func(pr PullRequestKey, hasFix bool) {
				if hasFix {
					t.Error("the settlement's merge-state read names a fix, want none")
				}
				reads = append(reads, pr)
			}
			fact := settlement("head1", "build")
			conclusion := record.RunFailed
			if tc.succeeded {
				fact.Failing = nil
				conclusion = record.RunSucceeded
			}
			if tc.status != "" {
				fact.Statuses = []record.CommitStatus{{Context: "legacy", State: tc.status, CreatedAt: wakeAt}}
			}
			var planBefore *record.StoredPlan
			if tc.enabled && tc.task == "" {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					var err error
					planBefore, err = rig.engine.store.Plan(t.Context(), tx, key, wakeIssueGeneration)
					return err
				})
			}
			result, err := intake.ApplyFact(t.Context(), rig.pool, "github", "settled", fact, rig.engine, admissionStub{})
			if err != nil {
				t.Fatalf("apply the settlement through Engine.Apply: %v", err)
			}
			mustTake(t, "the settlement", result)
			pr := pullRequestsOf(t, rig.pool, key)[42]
			if pr.Repo != fact.Repo || pr.Number != fact.Number || pr.Task != tc.task || pr.HeadSHA != fact.HeadSHA ||
				pr.CheckedHead != fact.HeadSHA || pr.Generation != fact.Generation || pr.Snapshot != fact.Snapshot || !slices.Equal(pr.Failing, fact.Failing) ||
				len(pr.CheckRuns) != 1 || pr.CheckRuns[0].Name != "build" || pr.CheckRuns[0].ID != 1 ||
				pr.CheckRuns[0].Head != fact.HeadSHA || pr.CheckRuns[0].Conclusion != conclusion {
				t.Fatalf("the committed settlement = %+v, want task %q at %s with snapshot %s and build %s", pr, tc.task, fact.HeadSHA, fact.Snapshot, conclusion)
			}
			if tc.status != "" && (len(pr.Statuses) != 1 || pr.Statuses[0].Context != "legacy" ||
				pr.Statuses[0].State != tc.status || pr.Statuses[0].Head != fact.HeadSHA ||
				!pr.Statuses[0].CreatedAt.Equal(wakeAt)) {
				t.Fatalf("the committed statuses = %+v, want legacy %s at head1 with its real timestamp", pr.Statuses, tc.status)
			}
			var wantReads []PullRequestKey
			if tc.task == "a" {
				wantReads = []PullRequestKey{{Repo: fact.Repo, Number: fact.Number}}
			}
			if !slices.Equal(reads, wantReads) {
				t.Fatalf("the committed merge-state reads = %+v, want %+v for the reached task", reads, wantReads)
			}
			starts := superviseRowsOf(t, rig.pool, key, "start")
			var started []claim.Role
			var wantResumes [][2]string
			for _, start := range starts {
				started = append(started, start.Role)
				if start.WakeKind != pods.WakeChecks || start.WakeDetail != "head1 failed build" ||
					!strings.Contains(start.Task, "head1 failed build") {
					t.Fatalf("the committed wake = %+v, want a checks-settled wake naming head1 failed build", start)
				}
			}
			for _, role := range tc.wantWakes {
				wantResumes = append(wantResumes, [2]string{string(role), pods.WakeChecks})
			}
			if !slices.Equal(started, tc.wantWakes) {
				t.Fatalf("the committed wakes started %v, want %v: each released worker of the reached steps once", started, tc.wantWakes)
			}
			if resumes := wakeResumes(t, rig.pool); !slices.Equal(resumes, wantResumes) {
				t.Fatalf("the committed pod resumes = %v, want %v", resumes, wantResumes)
			}
			var wantBodies, wantRows []record.RoleMessage
			for _, role := range tc.wantMessages {
				token := string(wakeToken(t, role))
				body := toldBody(`CI settled at head1: "build" failed`)
				row := settledHead("head1", "build="+string(conclusion)).to(token)
				if tc.enabled {
					body = `Pull request #42 at head1: CI run "build" 1 ` + string(conclusion)
					if tc.status != "" {
						body += `, commit status "legacy" ` + string(tc.status)
						row.Statuses = []string{"legacy=" + string(tc.status)}
					}
					body += ". These are GitHub's conclusions. Dispatch's state of each check decides: read it with dispatch results --issue LEGION-208." +
						" Legion starts no fix: the plan holds no one task that merges."
				}
				wantBodies = append(wantBodies, record.RoleMessage{Role: token, Body: body})
				wantRows = append(wantRows, row)
			}
			assertRoleMessages(t, rig.pool, key, wantBodies)
			assertToldRows(t, rig.pool, key, wantRows)
			assertOwnerNotices := func(want int) {
				t.Helper()
				notices := noticesOf(t, rig.pool, key, "ci-failed")
				if len(notices) != want {
					t.Fatalf("the owner's ci-failed notices = %+v, want %d", notices, want)
				}
				for _, notice := range notices {
					if !reflect.DeepEqual(notice, record.Notice{Kind: "ci-failed", Role: claim.RoleArchitect,
						Phase: record.StandsAt(issueBefore), Reason: notice.Reason}) {
						t.Fatalf("the owner's notice = %+v, want only the kind, role, current phase and reason, with no task or stop", notice)
					}
					failure := `"build" failed`
					if tc.succeeded {
						failure = `"legacy" failure`
					}
					assertNames(t, "the owner's failure notice", notice.Reason,
						[]string{"sjawhar/legion#42", "head1", failure, "no fix", "no one task", "owner", "which task", "failure"})
				}
			}
			wantNotices := 0
			if tc.wantNotice {
				wantNotices = 1
			}
			assertOwnerNotices(wantNotices)
			fixes := &fixRig{t: t, pool: rig.pool, engine: rig.engine}
			fixes.assertNoFixWork()
			news := fixes.newsOf()
			if tc.enabled && tc.task != "" {
				var tokens []string
				for _, n := range news {
					if n.Purpose != record.CINewsRuns || n.Task != tc.task || n.Head != fact.HeadSHA || n.Next != record.CINextNone ||
						len(n.Runs) != 1 || n.Runs[0].ID != 1 {
						t.Fatalf("the scoped marked settlement's news = %+v, want the reached task's run without a next act", n)
					}
					tokens = append(tokens, n.Role)
				}
				if want := []string{string(wakeToken(t, claim.RoleArchitect)), string(wakeToken(t, claim.RoleImplementer))}; !slices.Equal(tokens, want) {
					t.Fatalf("the scoped marked settlement reached %v, want %v once each", tokens, want)
				}
			} else if len(news) != 0 {
				t.Fatalf("the settlement queued CI news %+v, want only its real wakes, ordinary worker messages and owner notice", news)
			}
			if !tc.enabled || tc.task != "" {
				return
			}
			effects := func() []string {
				return outboxStrings(t, rig.pool, `select kind || ':' || payload::text from outbox where issue = $1 order by id`, key)
			}
			beforeReplay := effects()
			replay, err := intake.ApplyFact(t.Context(), rig.pool, "github", "settled", fact, rig.engine, admissionStub{})
			if err != nil || !replay.Duplicate {
				t.Fatalf("replay the same fact: %+v, %v, want a committed duplicate", replay, err)
			}
			if after := effects(); !slices.Equal(after, beforeReplay) {
				t.Fatalf("replay emitted outcomes %v, want the same %v", after, beforeReplay)
			}
			assertOwnerNotices(wantNotices)
			if after := pullRequestsOf(t, rig.pool, key)[42]; !reflect.DeepEqual(after, pr) {
				t.Fatalf("the replay changed the committed settlement: before %+v, after %+v", pr, after)
			}
			same := fact
			same.Generation++
			same.Snapshot = "head1-same-observations"
			result, err = intake.ApplyFact(t.Context(), rig.pool, "github", "same-observations", same, rig.engine, admissionStub{})
			if err != nil {
				t.Fatalf("apply a distinct fact with the same observations: %v", err)
			}
			mustTake(t, "the same observations under a new fact", result)
			if after := effects(); !slices.Equal(after, beforeReplay) {
				t.Fatalf("the same observations emitted outcomes %v, want the same %v", after, beforeReplay)
			}
			assertOwnerNotices(wantNotices)
			if pr := pullRequestsOf(t, rig.pool, key)[42]; pr.Generation != same.Generation || pr.Snapshot != same.Snapshot {
				t.Fatalf("the distinct fact's fence = %d/%s, want committed %d/%s without another report", pr.Generation, pr.Snapshot, same.Generation, same.Snapshot)
			}
			rerun := same
			rerun.Generation++
			rerun.Snapshot = "head1-rerun"
			rerun.CheckRuns = []record.AttemptRun{{Name: "build", ID: 2}}
			result, err = intake.ApplyFact(t.Context(), rig.pool, "github", "rerun", rerun, rig.engine, admissionStub{})
			if err != nil {
				t.Fatalf("apply a rerun with the same conclusion: %v", err)
			}
			mustTake(t, "the rerun with a new run identity", result)
			for i, role := range tc.wantMessages {
				body := `Pull request #42 at head1: CI run "build" 2 ` + string(conclusion) + `. These are GitHub's conclusions. Dispatch's state of each check decides: read it with dispatch results --issue LEGION-208.` +
					" Legion starts no fix: the plan holds no one task that merges."
				wantBodies = append(wantBodies, record.RoleMessage{Role: string(wakeToken(t, role)), Body: body})
				wantRows = append(wantRows, wantRows[i])
			}
			assertRoleMessages(t, rig.pool, key, wantBodies)
			assertToldRows(t, rig.pool, key, wantRows)
			if tc.wantNotice {
				wantNotices++
			}
			assertOwnerNotices(wantNotices)
			if pr := pullRequestsOf(t, rig.pool, key)[42]; pr.Generation != rerun.Generation || pr.Snapshot != rerun.Snapshot ||
				len(pr.CheckRuns) != 1 || pr.CheckRuns[0].ID != 2 || pr.CheckRuns[0].Conclusion != conclusion {
				t.Fatalf("the committed rerun = %+v, want run 2 %s at head1 with its new fence", pr, conclusion)
			}
			if tc.status != "" {
				status := rerun
				status.Generation++
				status.Snapshot = "head1-new-status"
				status.Statuses = []record.CommitStatus{{Context: "legacy", State: tc.status, CreatedAt: wakeAt.Add(time.Second)}}
				result, err = intake.ApplyFact(t.Context(), rig.pool, "github", "new-status", status, rig.engine, admissionStub{})
				if err != nil {
					t.Fatalf("apply a new commit status with the same state: %v", err)
				}
				mustTake(t, "the new commit status", result)
				for i, role := range tc.wantMessages {
					body := `Pull request #42 at head1: commit status "legacy" ` + string(tc.status) + `. These are GitHub's conclusions. Dispatch's state of each check decides: read it with dispatch results --issue LEGION-208.` +
						" Legion starts no fix: the plan holds no one task that merges."
					wantBodies = append(wantBodies, record.RoleMessage{Role: string(wakeToken(t, role)), Body: body})
					wantRows = append(wantRows, wantRows[i])
				}
				assertRoleMessages(t, rig.pool, key, wantBodies)
				assertToldRows(t, rig.pool, key, wantRows)
				if tc.wantNotice {
					wantNotices++
				}
				assertOwnerNotices(wantNotices)
				if pr := pullRequestsOf(t, rig.pool, key)[42]; len(pr.Statuses) != 1 || !pr.Statuses[0].CreatedAt.Equal(status.Statuses[0].CreatedAt) {
					t.Fatalf("the committed new status = %+v, want its newer real timestamp", pr.Statuses)
				}
			}
			fixes.assertNoFixWork()
			if news, starts, resumes := fixes.newsOf(), superviseRowsOf(t, rig.pool, key, "start"), wakeResumes(t, rig.pool); len(news) != 0 || len(starts) != 0 || len(resumes) != 0 {
				t.Fatalf("unresolved marked settlements invented news %+v, starts %+v or resumes %+v", news, starts, resumes)
			}
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				after, err := rig.engine.store.Plan(t.Context(), tx, key, wakeIssueGeneration)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(after, planBefore) {
					t.Fatalf("the unresolved settlements changed the plan's tasks or steps: before %+v, after %+v", planBefore, after)
				}
				issue, err := rig.engine.store.Issue(t.Context(), tx, key)
				if err == nil && (issue == nil || issue.Phase != issueBefore.Phase || !reflect.DeepEqual(issue.Hold, issueBefore.Hold) ||
					!reflect.DeepEqual(issue.Running, issueBefore.Running)) {
					t.Fatalf("the unresolved settlements changed the issue's phase, hold or running steps: before %+v, after %+v", issueBefore, issue)
				}
				return err
			})
			if stops := noticesOf(t, rig.pool, key, "task-stopped"); len(stops) != 0 {
				t.Fatalf("the unresolved settlements stopped a task: %+v", stops)
			}
		})
	}
	for _, marked := range []bool{false, true} {
		name := "unmarked"
		if marked {
			name = "marked"
		}
		t.Run(name+" old-head settlement commits through the hook", func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			const key = "LEGION-208"
			twoRunningTasks(t, rig.pool, key, wakeIssueGeneration)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				if marked {
					return rig.engine.store.MarkRunFixesCI(t.Context(), tx, key, wakeIssueGeneration)
				}
				return rig.engine.store.SettleRunFixesCI(t.Context(), tx, key, wakeIssueGeneration)
			})
			rig.engine.cfg.ReadMergeState = func(pr PullRequestKey, hasFix bool) {
				t.Errorf("an unresolved old-head settlement asked for a task's merge-state read: %+v, fix %t", pr, hasFix)
			}
			before := pullRequestsOf(t, rig.pool, key)
			result, err := intake.ApplyFact(t.Context(), rig.pool, "github", "old-head", settlement("head0", "build"), rig.engine, admissionStub{})
			if err != nil {
				t.Fatalf("commit the old-head settlement through Engine.Apply: %v", err)
			}
			mustTake(t, "the old-head settlement", result)
			if after := pullRequestsOf(t, rig.pool, key); !reflect.DeepEqual(after, before) {
				t.Fatalf("the old-head settlement changed the current pull request: before %+v, after %+v", before, after)
			}
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				processed, err := rig.engine.store.Processed(t.Context(), tx, "github", "old-head")
				if err == nil && !processed {
					t.Error("the old-head settlement's processed mark did not commit")
				}
				return err
			})
			if outcomes := outboxStrings(t, rig.pool, `select kind from outbox where issue = $1 order by id`, key); len(outcomes) != 0 {
				t.Fatalf("the old-head settlement emitted outcomes %v, want none", outcomes)
			}
			(&fixRig{t: t, pool: rig.pool, engine: rig.engine}).assertNoFixWork()
			if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
				t.Fatalf("the old-head settlement resumed %v, want nobody", resumes)
			}
		})
		t.Run(name+" read and addressing errors still roll back", func(t *testing.T) {
			t.Parallel()
			for _, failure := range []string{"hook issue", "hook plan", "addressing"} {
				t.Run(failure, func(t *testing.T) {
					t.Parallel()
					rig := newWakeRig(t)
					const key = "LEGION-208"
					twoRunningTasks(t, rig.pool, key, wakeIssueGeneration)
					// Task a's branch resolves the scope, so these probes reach record read
					// failures rather than the absence of a merging task.
					seedTaskBranch(t, rig.pool, key, "a", "legion/LEGION-208.a")
					seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion",
						Number: 42, Branch: "legion/LEGION-208.a", HeadSHA: "head1", Failing: []string{}})
					seedReleasedClaim(t, rig.pool, claim.RoleReviewer, "session-reviewer")
					seedRecord(t, rig.pool, func(tx pgx.Tx) error {
						if marked {
							return rig.engine.store.MarkRunFixesCI(t.Context(), tx, key, wakeIssueGeneration)
						}
						return rig.engine.store.SettleRunFixesCI(t.Context(), tx, key, wakeIssueGeneration)
					})
					wantErr := errors.New("the settlement's record read failed")
					records := &settlementScopeReads{Store: rig.engine.store}
					switch failure {
					case "hook issue":
						records.issueErr = wantErr
					case "hook plan":
						records.planErr = wantErr
					case "addressing":
						records.addressErr = wantErr
					}
					rig.engine.store = records
					rig.engine.cfg.ReadMergeState = func(pr PullRequestKey, hasFix bool) {
						t.Errorf("a failed settlement committed a merge-state read: %+v, fix %t", pr, hasFix)
					}
					before := pullRequestsOf(t, rig.pool, key)
					_, err := intake.ApplyFact(t.Context(), rig.pool, "github", "unreadable", settlement("head1", "build"), rig.engine, admissionStub{})
					if !errors.Is(err, wantErr) {
						t.Fatalf("apply with a %s error = %v, want the original %v", failure, err, wantErr)
					}
					if after := pullRequestsOf(t, rig.pool, key); !reflect.DeepEqual(after, before) {
						t.Fatalf("the read failure committed the settlement: before %+v, after %+v", before, after)
					}
					seedRecord(t, rig.pool, func(tx pgx.Tx) error {
						processed, err := records.Processed(t.Context(), tx, "github", "unreadable")
						if err == nil && processed {
							t.Error("the failed settlement's processed mark committed")
						}
						return err
					})
					if outcomes := outboxStrings(t, rig.pool, `select kind from outbox where issue = $1 order by id`, key); len(outcomes) != 0 {
						t.Fatalf("the read failure committed outcomes %v, want none", outcomes)
					}
					(&fixRig{t: t, pool: rig.pool, engine: rig.engine}).assertNoFixWork()
					if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
						t.Fatalf("the read failure committed pod resumes %v, want none", resumes)
					}
				})
			}
		})
	}
	t.Run("a resolved scope still names the next act", func(t *testing.T) {
		t.Parallel()
		engine := returnEngine()
		engine.cfg.FixesCI = new(false)
		engine.cfg.ReadMergeState = func(PullRequestKey, bool) {}
		r := newFixRig(t, engine, []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady)
		r.testerCompletedAt(fixHead)
		r.engine.cfg.FixesCI = new(true)
		r.engine.cfg.Pods = wakePods(t, r.pool)
		r.releasedBesideTheFix(claim.RoleTester)
		r.engine.cfg.ReadMergeState = func(pr PullRequestKey, hasFix bool) {
			t.Errorf("the next-act settlement unexpectedly asked for a merge-state read of %+v (fix %t)", pr, hasFix)
		}
		r.settles(settledAt(fixHead, 1))
		assertStrings(t, "the committed next-act reports", r.news(record.CINewsRuns),
			[]string{"architect next=testing-move", "implementer next=testing-move", "tester next=testing-move"})
		for _, role := range newsRoles {
			assertStrings(t, "the "+string(role)+"'s role messages", r.told(role), nil)
		}
		if resumes := wakeResumes(t, r.pool); !slices.Equal(resumes, [][2]string{{string(claim.RoleTester), pods.WakeChecks}}) {
			t.Fatalf("the committed pod resumes = %v, want the tester's settlement wake alone", resumes)
		}
		var wakes int
		for _, start := range superviseRowsOf(t, r.pool, "LEGION-208", "start") {
			if start.WakeKind == pods.WakeChecks {
				wakes++
				if start.Role != claim.RoleTester || !strings.Contains(start.WakeDetail, "Legion decides the testing step of task a") ||
					!strings.Contains(start.Task, start.WakeDetail) {
					t.Fatalf("the committed next-act wake = %+v, want the tester's task and detail to name Legion's testing decision", start)
				}
			}
		}
		if wakes != 1 {
			t.Fatalf("the committed next-act wakes = %d, want one", wakes)
		}
	})
}

// Each path that gives a claim work at a boot or a wake reaches each running step of an issue:
// with task a at the implementer's step 1, task b at the reviewer's step 2 and task c stopped at the
// tester's step 3, while the issue stands in implementing, each path reaches the claim of the
// implementer's step and of the reviewer's, each once, and not the tester's, whose task runs no
// step. The paths are the readers of the worker of an issue's open step:
//   - the boot's resume by rule names each step's suspended claim as an owner, at the phase its step
//     runs as (suspendedPhaseOwners);
//   - a paused release's cancel selects each open step's worker for its backstop (OpenStepsOf, StepWorker);
//   - a CI settlement wakes each step's released claim (wakeOnSettlement);
//   - the catch-up gives the ready claim of each step its step's task (readyStep, which
//     readyWorkerTask reads), at the phase its step runs as (record.RunningStep.Phase);
//   - the silence repair names each step's worker its unprompted worker (unpromptedPhaseWorker,
//     which phaseWorkerRecord's guard shares);
//   - the stranded-claim report names each step's failed claim (Stranded);
//   - a promotion selects each step's worker and task scope (OpenStepWorkers);
//   - the idle release keeps each step's claim under its phase reminder (idlePhaseOpen).
//
// An issue of one task reaches its one role on each path, since the steps of an issue of one
// task that take work name the role of the phase it stands in, and at step the role of its step
// (TestTheStepsOfAnIssueOfOneTaskThatTakeWorkNameThePhasesRoleAndAtStepTheStepsRole). Each path
// that composes a step's start (the boot's start, the ready's start, the silence repair's prompt)
// is held at its selection here: that start reads the walk of the issue's run, which reads the one
// task of a plan.
//
// The fault it catches is a running step that no resume path reaches (its control: one path read
// through the role of the issue's phase alone, recordtest.LineRole, which gives the reviewer
// nothing on that path).
func TestEachResumePathReachesEachRunningStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	roles := []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester}
	reached := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}
	// stepPhase is the phase each reached role's step runs as.
	stepPhase := map[claim.Role]phase.Phase{claim.RoleImplementer: phase.Implementing, claim.RoleReviewer: phase.Reviewing}
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: "LEGION", Title: "a root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
	seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
	stored := twoRunningTasks(t, pool, key, 1)

	t.Run("the boot's resume by rule", func(t *testing.T) {
		seedTreeLifecycle(t, pool, key)
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			t.Fatal(err)
		}
		for _, role := range roles {
			seedRuleSuspendedOwner(t, pool, project, key, role)
		}
		engine := testEngine(config.DesignGateRootIssues, nil)
		var owners phaseOwners
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			var err error
			owners, err = engine.suspendedPhaseOwners(t.Context(), tx)
			return err
		}); err != nil {
			t.Fatalf("read the boot's owners: %v", err)
		}
		var got []claim.Role
		for _, owner := range owners.suspended {
			if owner.scope.issue.Key == key {
				got = append(got, owner.role)
				if at := owner.scope.at(); at != stepPhase[owner.role] {
					t.Errorf("the boot's owner %s of %s stands at %s, want %s, the phase its step runs as", owner.role, key, at, stepPhase[owner.role])
				}
			}
		}
		if !slices.Equal(got, reached) {
			t.Fatalf("the boot's owners of %s = %v, want %v: each running step's worker once", key, got, reached)
		}
	})

	// An issue of one task at a step of a role the deployment defines: the boot's resume by rule
	// starts its suspended worker again, at step.
	t.Run("the boot's resume of a step of the deployment", func(t *testing.T) {
		const atStep = "LEGION-210"
		seedIssue(t, pool, record.Issue{Key: atStep, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: atStep, Project: "LEGION", Title: "a root at a step of the deployment", Phase: phase.Step, Generation: 1,
			Status: "in_progress", Rank: "V"})
		seedSlot(t, pool, record.Slot{Issue: atStep, Index: 1})
		v := record.PlanVersion{Issue: atStep, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: claim.Token(treeRoleToken(t, atStep, claim.RoleArchitect)), GivenAt: stepClock}
		task := record.PlanTask{Issue: atStep, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Check the widget.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
		steps := []record.PlanStep{{Issue: atStep, Generation: 1, Task: "a", Position: 1, Role: "checker", Type: "review"}}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
		})
		standAsRows(t, pool, atStep)
		seedTreeLifecycle(t, pool, atStep)
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			t.Fatal(err)
		}
		seedRuleSuspendedOwner(t, pool, project, atStep, "checker")
		engine := testEngine(config.DesignGateRootIssues, nil)
		var owners phaseOwners
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			var err error
			owners, err = engine.suspendedPhaseOwners(t.Context(), tx)
			return err
		}); err != nil {
			t.Fatalf("read the boot's owners: %v", err)
		}
		var got []claim.Role
		for _, owner := range owners.suspended {
			if owner.scope.issue.Key == atStep {
				got = append(got, owner.role)
				if at := owner.scope.at(); at != phase.Step {
					t.Errorf("the boot's owner %s of %s stands at %s, want step", owner.role, atStep, at)
				}
			}
		}
		if want := []claim.Role{"checker"}; !slices.Equal(got, want) {
			t.Fatalf("the boot's owners of %s at a step of the deployment = %v, want %v: the suspended worker of its step", atStep, got, want)
		}
	})

	t.Run("a paused release cancel's backstop workers", func(t *testing.T) {
		var got []claim.Token
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			runs, err := record.NewStore().OpenRuns(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			for _, step := range OpenStepsOf(stored) {
				worker, err := StepWorker(wakeProjectToken(t), key, step, runs)
				if err != nil {
					return err
				}
				if !slices.Contains(got, worker) {
					got = append(got, worker)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var want []claim.Token
		for _, role := range reached {
			want = append(want, wakeTokenOf(t, key, role))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("the workers a paused release cancel considers for a backstop = %v; want %v, each running step's worker once", got, want)
		}
	})

	t.Run("a CI settlement's wake", func(t *testing.T) {
		rig := newWakeRigOn(t, func(pool *pgxpool.Pool) { twoRunningTasks(t, pool, "LEGION-208", wakeIssueGeneration) })
		seedRun(t, rig.pool, "LEGION-208", wakeIssueGeneration, "a", 1, wakeToken(t, claim.RoleImplementer), true)
		seedRun(t, rig.pool, "LEGION-208", wakeIssueGeneration, "b", 2, wakeToken(t, claim.RoleReviewer), true)
		seedReleasedClaim(t, rig.pool, claim.RoleReviewer, "session-reviewer")
		seedReleasedClaim(t, rig.pool, claim.RoleTester, "session-tester")
		var woke []claim.Token
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			woke, err = rig.engine.wakeOnSettlement(ctx, tx, settlement("head1", "build"))
			return err
		}); err != nil {
			t.Fatalf("wake on the settlement: %v", err)
		}
		// Each running step's worker is its role's own claim here: no row names another.
		var wantWoken []claim.Token
		for _, role := range reached {
			wantWoken = append(wantWoken, wakeToken(t, role))
		}
		if !slices.Equal(woke, wantWoken) {
			t.Fatalf("the settlement woke %v, want %v: each running step's released worker once", woke, wantWoken)
		}
		var started []claim.Role
		for _, start := range wakeStarts(t, rig.pool) {
			started = append(started, start.Role)
		}
		if !slices.Equal(started, reached) {
			t.Fatalf("the settlement's wakes started %v, want %v", started, reached)
		}
	})

	t.Run("the catch-up's ready of each claim", func(t *testing.T) {
		for _, role := range roles {
			step, ok := readyStep(stored, role)
			if want := slices.Contains(reached, role); ok != want {
				t.Fatalf("the ready of the %s reaches a running step %t, want %t", role, ok, want)
			}
			if ok && (step.Role != role || step.Phase != stepPhase[role]) {
				t.Fatalf("the ready of the %s reaches %+v, standing at %s", role, step, step.Phase)
			}
		}
	})

	t.Run("the silence repair", func(t *testing.T) {
		for _, role := range roles {
			s := aSilentImplementer()
			s.issue.Running, s.role = stored.Running, role
			step, _ := readyStep(s.issue, s.role)
			if got, want := unpromptedPhaseWorker(s.issue, s.root, s.gate, s.role, step.Phase, s.run), slices.Contains(reached, role); got != want {
				t.Errorf("the %s, up between turns with no task, is named the unprompted worker of a running step %t, want %t", role, got, want)
			}
		}
	})

	t.Run("the stranded claim", func(t *testing.T) {
		issue := strandedIssue(key, key, phase.Implementing)
		issue.Running = stored.Running
		var claims []supervise.Claim
		saved := map[claim.Token]supervise.Claim{}
		for _, role := range roles {
			c := strandedClaim(t, key, key, role, supervise.StateFailed)
			claims = append(claims, c)
			saved[c.Token] = c
		}
		s := &strandedStore{issues: []record.Issue{issue}, slots: slotsOf(key), claims: saved}
		got, err := Stranded(t.Context(), nil, s, "LEGION", nil, claims, nil, strandedNow)
		if err != nil {
			t.Fatalf("Stranded: %v", err)
		}
		if want := claims[:2]; !slices.Equal(names(got), names(want)) {
			t.Fatalf("stranded = %v, want %v: each running step's failed claim once", names(got), names(want))
		}
	})

	t.Run("a promotion", func(t *testing.T) {
		seedRun(t, pool, key, stored.Generation, "a", 1, wakeTokenOf(t, key, claim.RoleImplementer), true)
		seedRun(t, pool, key, stored.Generation, "b", 2, wakeTokenOf(t, key, claim.RoleReviewer), true)
		var owners []OpenStepWorker
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			ctx, records := t.Context(), record.NewStore()
			plans, err := records.PlansOf(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			rows, err := records.PhasesOf(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			runs, err := records.OpenRuns(ctx, tx, []string{key})
			if err != nil {
				return err
			}
			owners, err = OpenStepWorkers(stored, plans[key], rows[key], runs)
			return err
		}); err != nil {
			t.Fatalf("read the promotion's workers of %s: %v", key, err)
		}
		var got []claim.Role
		var gotClaims, wantClaims []claim.Token
		for _, owner := range owners {
			got = append(got, owner.Step.Role)
			gotClaims = append(gotClaims, owner.Token)
		}
		for _, role := range reached {
			wantClaims = append(wantClaims, wakeTokenOf(t, key, role))
		}
		if !slices.Equal(got, reached) || !slices.Equal(gotClaims, wantClaims) {
			t.Fatalf("the promotion's workers of %s = %v on %v, want %v on %v", key, got, gotClaims, reached, wantClaims)
		}
	})

	t.Run("the idle release", func(t *testing.T) {
		// The idle view carries the work of each claim's stored run.
		view := pods.IdleView{Issue: key, Project: wakeProjectToken(t), StepStanding: pods.StepStanding{Phase: stored.Phase, Planned: true,
			Running: []pods.RunningRow{
				{Task: "a", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), At: 1},
				{Task: "b", Kind: "step", Position: 2, Role: string(claim.RoleReviewer), At: 2},
			}}, Generation: stored.Generation}
		for _, role := range roles {
			c := pods.IdleClaim{Token: wakeTokenOf(t, key, role), Role: role, ServingGeneration: stored.Generation}
			if role == claim.RoleImplementer {
				c.WorkTask, c.WorkRole, c.WorkPhase = "a", role, phase.Implementing
			} else if role == claim.RoleReviewer {
				c.WorkTask, c.WorkRole, c.WorkPhase = "b", role, phase.Reviewing
			}
			if got, want := idlePhaseOpen(view, IdleOpenSteps(view), c), slices.Contains(reached, role); got != want {
				t.Errorf("the %s's claim is the worker of an open step of the idle view %t, want %t", role, got, want)
			}
		}
	})
}

// The idle release takes no claim of a running step: with task a at the implementer's step and
// task b at the reviewer's while the issue stands in implementing, the phase reminder of each one's
// claim, due now, holds the pod (IdleHoldReminder, idlePhaseOpen over the view's running steps), and
// a due reminder of the tester's claim, whose role runs no step, holds nothing, so the pod is
// released.
//
// The fault it catches is a release that reads the role of the issue's phase alone (its control:
// idlePhaseOpen on recordtest.LineRole(view.Phase), which releases the pod and takes the reviewer's
// claim under its due reminder).
func TestTheIdleReleaseTakesNoClaimOfARunningStep(t *testing.T) {
	t.Parallel()
	view := idleChild()
	view.Planned = true
	view.Running = []pods.RunningRow{
		{Task: "a", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), At: 1},
		{Task: "b", Kind: "step", Position: 2, Role: string(claim.RoleReviewer), At: 2},
	}
	implementer := view.Claims[0]
	liveOf := func(role claim.Role, due bool) pods.IdleClaim {
		c := implementer
		c.Role, c.Token = role, wakeTokenOf(t, view.Issue, role)
		c.WorkTask, c.WorkRole, c.WorkPhase = "", "", ""
		if role == claim.RoleImplementer {
			c.WorkTask, c.WorkRole, c.WorkPhase = "a", role, phase.Implementing
		} else if role == claim.RoleReviewer {
			c.WorkTask, c.WorkRole, c.WorkPhase = "b", role, phase.Reviewing
		}
		if due {
			c.ActivityNextReminderAt = idleNow.Add(-time.Minute)
		}
		return c
	}
	for _, tc := range []struct {
		name string
		due  claim.Role
		want IdleHold
	}{
		{"the implementer's reminder is due", claim.RoleImplementer, IdleHoldReminder},
		{"the reviewer's reminder is due", claim.RoleReviewer, IdleHoldReminder},
		{"the tester's reminder is due", claim.RoleTester, IdleHoldNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := view
			v.Claims = nil
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester} {
				v.Claims = append(v.Claims, liveOf(role, role == tc.due))
			}
			got := IdleRelease(v, idleNow, idlePeriod, runtime.PodImageConfigured, false)
			if got.Hold != tc.want || got.Release != (tc.want == IdleHoldNone) {
				t.Fatalf("the idle release = %+v, want the hold %s (a release where none)", got, tc.want)
			}
		})
	}
}

// The steps of an issue of one task that take work (OpenStepsOf), in every phase of phase.All and
// in each hold the issue can take, name the role of the phase it stands in (recordtest.LineRole) and, at
// step, the role of the step the plan names. They name none at the architect's admitted and
// accepting, none while the issue is held and none where no role works. Each row reads its running
// steps from the rows the read of its plan rows gives (pods.RunningColumn: one row for its task
// while that task runs, none for a task waiting, stopped or done), as the issue's own record reads
// them (record.IssueStanding).
//
// The fault it catches is a change to OpenStepsOf itself: one that reads a held issue's steps as
// taking work fails the rows of the holds, and one that takes the architect's step fails accepting.
func TestTheStepsOfAnIssueOfOneTaskThatTakeWorkNameThePhasesRoleAndAtStepTheStepsRole(t *testing.T) {
	t.Parallel()
	row := func(kind string, position int, role string, at int) []pods.RunningRow {
		key := ""
		if role == "acceptance" {
			key = "owner"
		}
		return []pods.RunningRow{{Task: "a", Kind: kind, Position: position, Role: role, Key: key, At: at}}
	}
	step := func(position int, role string) []pods.RunningRow { return row("step", position, role, position) }
	for _, tc := range []struct {
		name     string
		at       phase.Phase
		heldFrom phase.Phase
		rows     []pods.RunningRow
		want     claim.Role
	}{
		{name: "admitted", at: phase.Admitted},
		{name: "awaiting a person", at: phase.AwaitingPerson, rows: step(1, "planner")},
		{name: "awaiting its children", at: phase.AwaitingChildren, rows: step(2, "implementer")},
		{name: "planning", at: phase.Planning, rows: step(1, "planner"), want: claim.RolePlanner},
		{name: "implementing", at: phase.Implementing, rows: step(2, "implementer"), want: claim.RoleImplementer},
		{name: "testing", at: phase.Testing, rows: step(3, "tester"), want: claim.RoleTester},
		{name: "reviewing", at: phase.Reviewing, rows: step(4, "reviewer"), want: claim.RoleReviewer},
		{name: "a step of the deployment", at: phase.Step, rows: step(5, "checker"), want: "checker"},
		{name: "accepting", at: phase.Accepting, rows: step(6, "acceptance")},
		{name: "retro", at: phase.Retro, rows: row("retro", 0, "implementer", 2), want: claim.RoleImplementer},
		{name: "merging", at: phase.Merging, rows: row("merge", 0, "", 0), want: claim.RoleMerger},
		{name: "verifying", at: phase.Verifying, rows: row("merge", 0, "", 0)},
		{name: "done", at: phase.Done},
		{name: "held by a failed claim", at: phase.Held, heldFrom: phase.Implementing, rows: step(2, "implementer")},
		{name: "held for an escalation", at: phase.Held, heldFrom: phase.Step, rows: step(5, "checker")},
		{name: "held for its children", at: phase.Held, heldFrom: phase.Retro, rows: row("retro", 0, "implementer", 2)},
		{name: "held for its stopped task", at: phase.Held, heldFrom: phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A held task's row carries its hold, as pods.RunningColumn reads it; the owner's
			// acceptance likewise carries its owner key rather than a phase worker's agent.
			for i := range tc.rows {
				tc.rows[i].Held = tc.at == phase.Held
			}
			issue := record.IssueStanding("LEGION-208", pods.StepStanding{Phase: tc.at, HeldFrom: tc.heldFrom, Planned: true, Running: tc.rows})
			var got []claim.Role
			for _, step := range OpenStepsOf(issue) {
				got = append(got, step.Role)
			}
			var want []claim.Role
			if tc.want != "" {
				want = []claim.Role{tc.want}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("the steps that take work of an issue at %s (held from %q) are of the roles %v, want %v", tc.at, tc.heldFrom, got, want)
			}
		})
	}
}
