package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// todaysStoredSteps is the steps of a project that names no default_steps, as the walk stores
// them (stepsOfTask): today's line up to the owner's acceptance, each with the type of its role,
// the tester before the reviewer.
var todaysStoredSteps = []string{"planner/planning", "implementer/implementation", "tester/testing", "reviewer/review", "acceptance:owner/review"}

// engineRunningByDefault is returnEngine for a project whose default_steps are words
// (config.Project.RunsByDefault, which the daemon wires as Config.DefaultSteps).
func engineRunningByDefault(t *testing.T, words ...string) *Engine {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(words, " "))
	if err != nil {
		t.Fatal(err)
	}
	engine := returnEngine()
	engine.cfg.DefaultSteps = steps
	return engine
}

func TestDefaultRowsRunTheOpenedPullRequestWithoutImplementation(t *testing.T) {
	t.Parallel()
	pr := plan.MustParsePullRequest("acme/widgets#41")
	engine := engineRunningByDefault(t, "planner", "implementer", "reviewer", "acceptance:owner")
	for _, tc := range []struct {
		name   string
		opened plan.PullRequest
		roles  []string
	}{
		{"opened for a pull request", pr, []string{"planner", "reviewer", "acceptance"}},
		{"ordinary issue", plan.PullRequest{}, []string{"planner", "implementer", "reviewer", "acceptance"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, tasks, steps := engine.defaultRows(record.Issue{Key: "LEGION-208", Generation: 1, OpenedFor: tc.opened}, nil, nil, record.NameClaims{})
			var roles []string
			for _, step := range steps {
				roles = append(roles, step.Role)
			}
			if len(tasks) != 1 || tasks[0].PullRequest != tc.opened || !reflect.DeepEqual(roles, tc.roles) {
				t.Fatalf("default tasks = %+v, roles = %v; want pull request %s and roles %v", tasks, roles, tc.opened, tc.roles)
			}
		})
	}
}

func TestAnOwnerCanRunOrdinaryWorkOnAnOpenedForIssue(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	root.OpenedFor = plan.MustParsePullRequest(root.GitHubRepo + "#41")
	seedIssue(t, pool, root)
	task := givenTask(t, "Implement another change.", "implementer", "reviewer", "acceptance:owner")
	mustTake(t, "the owner's plan", applyFactsRaw(t, pool, engine)("ordinary-plan", ownersPlan(t, root.Key, root.Generation, 1, task)))
	firstStepRaw(t, pool, engine, root.Key)
	if rows := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindIssueBranch)); len(rows) != 1 {
		t.Fatalf("ordinary work queued %d issue branch writes, want one", len(rows))
	}
	if rows := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindTaskPullRequestRead)); len(rows) != 0 {
		t.Fatalf("ordinary work queued bindings: %+v", rows)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("ordinary work started %d implementers, want one", len(starts))
	}
}

func TestAnExistingPullRequestIsReadBeforeItsFirstStep(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"open", "closed", "merged"} {
		t.Run(name, func(t *testing.T) {
			pool := attestationPool(t)
			engine := returnEngine()
			engine.cfg.WorkspaceDir = func(name string, _ ghrepo.Repository) string { return "/copies/" + name }
			root := stepRoot(t, pool, phase.Admitted)
			opened := plan.MustParsePullRequest(root.GitHubRepo + "#41")
			task := givenTask(t, "Review the dependency bump.", "reviewer", "acceptance:owner")
			task.PullRequest = opened
			planGiven := ownersPlan(t, root.Key, root.Generation, 1, task)
			apply := applyFactsRaw(t, pool, engine)
			mustTake(t, "the owner's plan", apply("owner-plan", planGiven))
			firstStepRaw(t, pool, engine, root.Key)
			rows := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindTaskPullRequestRead))
			if len(rows) != 1 {
				t.Fatalf("binding reads = %+v, want one", rows)
			}
			var payload record.TaskPullRequestRead
			if err := json.Unmarshal(rows[0].payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Repo != root.GitHubRepo || payload.Number != 41 || payload.Task != task.ID {
				t.Fatalf("binding read = %+v, want %s for %s", payload, opened, task.ID)
			}
			noBranchWrites := func() {
				t.Helper()
				for _, kind := range []record.OutboxKind{record.OutboxKindIssueBranch, record.OutboxKindTaskBranch, record.OutboxKindTaskPullRequestsClose} {
					if got := issueOutboxOf(t, pool, root.Key, string(kind)); len(got) != 0 {
						t.Fatalf("unexpected %s rows: %+v", kind, got)
					}
				}
			}
			noBranchWrites()
			if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
				t.Fatalf("reviewer started before GitHub answered: %+v", starts)
			}
			read := pullRequestObservation(payload.Repo, 41, record.PullRequestState(name), "deps/widgets")
			apply("binding-answer", intake.TaskPullRequestReadDone{Issue: root.Key, PullRequestObservation: read,
				Generation: payload.Generation, Task: payload.Task, PlanVersion: payload.PlanVersion})
			noBranchWrites()
			stored := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t)
			starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
			if name != "open" {
				if len(starts) != 0 || stored.State != record.TaskWaiting || stored.Branch != "deps/widgets" {
					t.Fatalf("%s answer: task = %+v, starts = %+v; want bound waiting task", name, stored, starts)
				}
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					pr, err := engine.store.PullRequestRowOfTask(ctx, tx, stored.ID)
					if err == nil && (pr == nil || pr.State != read.State) {
						t.Fatalf("bound pull request = %+v; want state %s", pr, read.State)
					}
					return err
				})
				var told bool
				for _, row := range issueOutboxOf(t, pool, root.Key, string(record.OutboxKindNotice)) {
					var notice record.Notice
					if err := json.Unmarshal(row.payload, &notice); err != nil {
						t.Fatal(err)
					}
					told = told || notice.Role == claim.RoleArchitect && strings.Contains(notice.Reason, opened.String()) && strings.Contains(notice.Reason, name)
				}
				if !told {
					t.Fatalf("%s answer did not tell the owner why %s could not start", name, opened)
				}
				return
			}
			if stored.Branch != "deps/widgets" || stored.PassedHead != "head-41" || len(starts) != 1 {
				t.Fatalf("bound task = %+v, starts = %+v", stored, starts)
			}
			if !planStandingOf(t, pool, engine, root.Key, root.Generation).plan.TaskAttestations {
				t.Fatal("the imported pull request started without its attestation gate")
			}
			if got := planStandingOf(t, pool, engine, root.Key, root.Generation).plan.PlanAttesters()[task.ID]; !reflect.DeepEqual(got, []record.PlanAttester{{Task: task.ID, Place: 1}}) {
				t.Fatalf("required attesters = %+v, want the task's first step", got)
			}
			start := starts[0]
			if start.Branch != "legion/LEGION-208.a" ||
				!strings.Contains(start.Task, "Working copy: branch deps/widgets, directory /copies/LEGION-208.a.") ||
				!strings.Contains(start.Task, "`legion working-copy --branch legion/LEGION-208.a --ref deps/widgets`") ||
				!strings.Contains(start.Task, "Existing pull request work.") || !strings.Contains(start.Task, "Pull request: "+opened.String()) {
				t.Fatalf("reviewer's start does not name the imported pull request and its copy: %+v", start)
			}
			replacement := givenTask(t, "Implement another change.", "implementer", "reviewer", "acceptance:owner")
			replacement.ID = "b"
			result := apply("remove-bound-task", ownersPlan(t, root.Key, root.Generation, 2, replacement))
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !result.Unspent ||
				!strings.Contains(result.Refusal.Message, "task a has implementation work (the branch deps/widgets, pull request #41") {
				t.Fatalf("removing the bound task = %+v (refusal %+v), want an unspent refusal naming its branch and pull request", result, result.Refusal)
			}
			if got := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); !reflect.DeepEqual(got, stored) {
				t.Fatalf("bound task after the refusal = %+v, want unchanged %+v", got, stored)
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := engine.store.PullRequestRowOfTask(ctx, tx, stored.ID)
				if err != nil {
					return err
				}
				if pr == nil || pr.Number != 41 || pr.Task != task.ID || pr.HeadSHA != "head-41" || pr.State != record.PullRequestOpen {
					t.Fatalf("the task's pull request = %+v", pr)
				}
				var repo string
				var number int
				if err := tx.QueryRow(ctx, `select pr_repo, pr_number from step_starts
					where issue = $1 and generation = $2 and task = $3 and kind = 'step' and place = 1`,
					root.Key, int64(root.Generation), task.ID).Scan(&repo, &number); err != nil {
					return err
				}
				if number != 41 || repo != root.GitHubRepo {
					t.Fatalf("the run's pull request = %s#%d; want %s", repo, number, opened)
				}
				return nil
			})
			noBranchWrites()
			if got := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindTaskCopyRemove)); len(got) != 0 {
				t.Fatalf("removal queued a copy remove: %+v", got)
			}
		})
	}
}

func TestAnExistingPullRequestCanRunOnlyOwnerAcceptanceAndMerge(t *testing.T) {
	t.Parallel()
	pool := attestationPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	pr := plan.MustParsePullRequest(root.GitHubRepo + "#41")
	task := givenTask(t, "Accept the existing pull request.", "acceptance:owner")
	task.PullRequest = pr
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "the owner's plan", apply("owner-plan", ownersPlan(t, root.Key, root.Generation, 1, task)))
	firstStepRaw(t, pool, engine, root.Key)
	read := pullRequestObservation(pr.Repo.String(), int(pr.Number), record.PullRequestOpen, "deps/widgets")
	apply("binding-answer", intake.TaskPullRequestReadDone{Issue: root.Key, PullRequestObservation: read, Generation: root.Generation, Task: task.ID, PlanVersion: 1})
	stillOpen(t, pool, root.Key, phase.Accepting, "the binding")
	mustSpend(t, "owner acceptance", apply("owner-acceptance", rootsSignOff(t, pool, engine, root.Key)))
	stillOpen(t, pool, root.Key, phase.Merging, "the owner's sign-off")
	starts := roleStartsOf(t, pool, root.Key, claim.RoleMerger)
	if len(starts) != 1 || !strings.Contains(starts[0].Task, "Pull request: "+pr.String()) {
		t.Fatalf("merger starts = %+v, want one naming %s", starts, pr)
	}
	retros := retroStartsOf(superviseRowsOf(t, pool, root.Key, "start"))
	if len(retros) != 1 || retros[0].Branch != "legion/LEGION-208.a" || !strings.Contains(retros[0].Task, "Working copy: branch deps/widgets") ||
		!strings.Contains(retros[0].Task, "`legion working-copy --branch legion/LEGION-208.a --ref deps/widgets`") {
		t.Fatalf("the owner's retro does not name the imported work copy: %+v", retros)
	}
}

// An approval can arrive while GitHub still blocks a reviewed head. The core must see that
// observation without ending the review, and a later read of the same head must still reach it.
func TestImportedPullRequestObservationsReachCoreBeforeSettlement(t *testing.T) {
	t.Parallel()
	f := startImportedReview(t)
	blocked := intake.PullRequestMergeability{
		Repo: f.pull.Repo, Number: f.pull.Number, HeadSHA: f.pull.HeadSHA, Base: f.pull.Base,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, ReviewsRequested: new(0),
		HeadChecks: record.HeadChecksRunning, ReadAt: f.pull.UpdatedAt.Add(time.Minute),
	}
	f.assertObservedWithoutEnd(t, "blocked-before-report", blocked)
	f.report(t)
	f.assertReview(t, "the report alone")

	approval := f.decision("approved", f.pull.HeadSHA)
	f.assertObservedWithoutEnd(t, "approval-with-checks-running", approval)

	// This read still blocks the same approval and report. A key based only on the task,
	// report, decision and head would swallow the clean read that follows it.
	blocked.ReadAt = approval.SubmittedAt.Add(time.Minute)
	f.assertObservedWithoutEnd(t, "still-blocked", blocked)

	clean := blocked
	clean.MergeState, clean.HeadChecks = record.MergeStateClean, record.HeadChecksConcluded
	clean.ReadAt = blocked.ReadAt.Add(time.Minute)
	wrongHead := clean
	wrongHead.HeadSHA = "old-head"
	f.observe(t, "clean-wrong-head", wrongHead)
	f.assertReview(t, "a clean read of another head")
	f.observe(t, "clean-current-head", clean)
	f.assertEnd(t, "passed")
}

// Rejection does not itself imply that the reviewer reported. Even a decisive GitHub review
// must leave the step open when the report is absent or the pull request has moved since it.
func TestImportedPullRequestLateRejectionRequiresCurrentReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		report bool
		head   string
		end    string
	}{
		{name: "absent_report", head: "head-41"},
		{name: "stale_report", report: true, head: "new-head"},
		{name: "current_report", report: true, head: "head-41", end: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startImportedReview(t)
			wantReportHead := ""
			if tc.report {
				f.report(t)
				wantReportHead = f.pull.HeadSHA
			}
			if tc.head != f.pull.HeadSHA {
				f.observe(t, "github-synchronize", intake.PullRequestSynchronized{
					Repo: f.pull.Repo, Number: f.pull.Number, Branch: f.pull.Branch, Base: f.pull.Base,
					Before: f.pull.HeadSHA, HeadSHA: tc.head, UpdatedAt: f.pull.UpdatedAt.Add(time.Minute),
				})
			}
			f.assertReview(t, "before GitHub rejects the current head")
			if task := tasksOf(t, f.pool, f.engine, f.issue.Key)[f.task]; task.PassedHead != tc.head {
				t.Fatalf("the bound task holds head %q, want %q", task.PassedHead, tc.head)
			}
			decision := f.decision("changes_requested", tc.head)
			f.observe(t, "github-request-changes", decision)
			if tc.end != "" {
				f.assertEnd(t, tc.end)
				return
			}
			row := taskRoleRow(t, f.pool, f.engine, f.issue.Key, f.task, claim.RoleReviewer)
			if row.Decision == nil || row.Decision.State != "changes_requested" || row.Decision.Head != tc.head ||
				row.HandoffCommit != wantReportHead || row.Completed() != tc.report {
				t.Fatalf("after GitHub's rejection at %q: recorded decision %+v, report head %q, completed %t; want the rejection and report head %q, completed %t",
					tc.head, row.Decision, row.HandoffCommit, row.Completed(), wantReportHead, tc.report)
			}
			f.assertReview(t, "GitHub's request for changes")
		})
	}
}

// Two kept synchronizes can describe the same head at the same time. Only their intake
// identities distinguish them, and the older-than-recording synchronize must not apply.
func TestImportedPullRequestReplayUsesEachKeptObservationIdentity(t *testing.T) {
	t.Parallel()
	f := startImportedReviewWith(t, func(f *importedReviewFixture) {
		point := func(seq uint64) intake.StreamPoint {
			return intake.StreamPoint{Created: f.pull.UpdatedAt, Seq: seq}
		}
		f.pull.StreamAt = point(2)
		for _, event := range []struct {
			seq        uint64
			source, id string
		}{
			{1, "github", "sync-before-binding"},
			{3, "github", "sync-after-binding"},
			{4, "github-read", "sync-after-binding"},
		} {
			ctx := intake.WithStreamPositionForTests(t.Context(), f.issue.Project, point(event.seq), f.pull.UpdatedAt)
			result, err := intake.ApplyFact(ctx, countedFixturePool(f.pool), event.source, event.id, intake.PullRequestSynchronized{
				Repo: f.pull.Repo, Number: f.pull.Number, Branch: f.pull.Branch, Base: f.pull.Base,
				HeadSHA: f.pull.HeadSHA, UpdatedAt: f.pull.UpdatedAt,
			}, f.engine, admissionStub{})
			if err != nil {
				t.Fatalf("keep %s/%s: %v", event.source, event.id, err)
			}
			mustTake(t, event.id, result)
		}
	})
	f.assertReview(t, "the kept synchronizes")
	var total, fresh int
	if err := f.pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where strpos(key, 'sync-after-binding') > 0)
		from core_events where core = $1 and subject = $2 and key like 'pull_request:%'`,
		workflowcore.Name, f.issue.Key).Scan(&total, &fresh); err != nil {
		t.Fatalf("read the replay's core receipts: %v", err)
	}
	if total != 2 || fresh != 2 {
		t.Fatalf("the replay gave the core %d pull request observations (%d from after the binding read), want exactly two fresh observations", total, fresh)
	}
}

const importedReviewReport = "imported-review-report"

type importedReviewFixture struct {
	pool   *pgxpool.Pool
	engine *Engine
	issue  record.Issue
	task   string
	pull   intake.PullRequestObservation
	run    record.Run
	apply  func(string, intake.Fact) intake.Result
}

func startImportedReview(t *testing.T) importedReviewFixture {
	t.Helper()
	return startImportedReviewWith(t, nil)
}

func startImportedReviewWith(t *testing.T, beforeBinding func(*importedReviewFixture)) importedReviewFixture {
	t.Helper()
	pool, engine := attestationPool(t), returnEngine()
	issue := stepRoot(t, pool, phase.Admitted)
	task := givenTask(t, "Review the dependency bump.", "reviewer", "acceptance:owner")
	task.PullRequest = plan.MustParsePullRequest(issue.GitHubRepo + "#41")
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "the owner's plan", apply("owner-plan", ownersPlan(t, issue.Key, issue.Generation, 1, task)))
	firstStepRaw(t, pool, engine, issue.Key)
	f := importedReviewFixture{pool: pool, engine: engine, issue: issue, task: task.ID,
		pull: pullRequestObservation(issue.GitHubRepo, 41, record.PullRequestOpen, "deps/widgets"), apply: apply}
	if beforeBinding != nil {
		beforeBinding(&f)
	}
	mustTake(t, "the imported pull request binding", apply("binding-answer", intake.TaskPullRequestReadDone{
		Issue: issue.Key, PullRequestObservation: f.pull, Generation: issue.Generation, Task: task.ID, PlanVersion: 1,
	}))
	deliverStart(t, pool, issue.Key, task.ID, claim.RoleReviewer)
	f.run = taskRoleRun(t, pool, engine, issue.Key, task.ID, claim.RoleReviewer)
	return f
}

func (f importedReviewFixture) report(t *testing.T) {
	t.Helper()
	mustTake(t, "the reviewer's report", f.apply("reviewer-report", intake.HandoffComplete{
		Issue: f.issue.Key, Generation: f.issue.Generation, Task: f.task, Role: claim.RoleReviewer,
		Claim: f.run.Claim, Entry: f.run.Entry.Entry, Commit: f.pull.HeadSHA, Summary: "Reviewed the dependency update.",
		HandoffRecord: importedReviewReport, HandoffVersion: 1,
	}))
}

func (f importedReviewFixture) observe(t *testing.T, id string, fact intake.Fact) {
	t.Helper()
	bootBefore(t, f.pool, f.engine)
	result, err := intake.ApplyFact(t.Context(), countedFixturePool(f.pool), "github", id, fact, f.engine, admissionStub{})
	if err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
	factLeft(t, f.pool)
	mustTake(t, id, result)
}

func (f importedReviewFixture) decision(state, head string) intake.PullRequestReview {
	return intake.PullRequestReview{
		Repo: f.pull.Repo, Number: f.pull.Number, ID: 1, State: state, CommitID: head, HeadSHA: head,
		Author: "maintainer", AuthorCanWrite: true, SubmittedAt: f.pull.UpdatedAt.Add(2 * time.Minute),
	}
}

// The real runner spends a pull request event's key even when the core emits no effects.
func (f importedReviewFixture) receipts(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from core_events where core = $1 and subject = $2`,
		workflowcore.Name, f.issue.Key).Scan(&n); err != nil {
		t.Fatalf("read the workflow core receipts of %s: %v", f.issue.Key, err)
	}
	return n
}

func (f importedReviewFixture) assertObservedWithoutEnd(t *testing.T, id string, fact intake.Fact) {
	t.Helper()
	before := f.receipts(t)
	f.observe(t, id, fact)
	f.assertReview(t, id)
	if got := f.receipts(t) - before; got != 1 {
		t.Errorf("%s produced %d workflow core receipts, want 1", id, got)
	}
}

func (f importedReviewFixture) assertReview(t *testing.T, after string) {
	t.Helper()
	stillOpen(t, f.pool, f.issue.Key, phase.Reviewing, after)
	_, end := runOf(stepWrites(t, f.pool, f.issue.Key), "step", 1)
	if isEnd(end) {
		t.Fatalf("after %s, the review ended as %q, want it still open", after, resultOf(end))
	}
}

func (f importedReviewFixture) assertEnd(t *testing.T, want string) {
	t.Helper()
	stillOpen(t, f.pool, f.issue.Key, phase.Accepting, "GitHub settled the reported review")
	_, end := runOf(stepWrites(t, f.pool, f.issue.Key), "step", 1)
	if resultOf(end) != want || end.Report == nil || *end.Report != importedReviewReport {
		t.Fatalf("the review ended as %q with report %v, want %q with %s", resultOf(end), end.Report, want, importedReviewReport)
	}
}

// assertDefaultPlan fails unless key's run at generation holds the plan of the default steps
// alone: version 0 of the source default, with no document and no giver, and one task,
// default, whose block text says so and whose steps are steps, run by default.
func assertDefaultPlan(t *testing.T, stored *record.StoredPlan, key string, generation uint64, steps []string) {
	t.Helper()
	if stored == nil {
		t.Fatalf("%s at generation %d holds no plan rows, want the default steps", key, generation)
	}
	if v := stored.Version; v.Issue != key || v.Generation != generation || v.Version != 0 || v.Source != record.PlanSourceDefault ||
		v.ArtifactID != "" || v.GivenBy != "" {
		t.Fatalf("the version in force of %s = %+v, want version 0 of the source default with no document and no giver", key, v)
	}
	if len(stored.Tasks) != 1 {
		t.Fatalf("the tasks of %s = %+v, want the one task default", key, stored.Tasks)
	}
	if task := stored.Tasks[0]; task.Task != plan.DefaultTask || task.PlanVersion != 0 || task.BlockText != "The project's default steps." ||
		!task.StepsByDefault {
		t.Fatalf("the one task of %s = %+v, want default of version 0, its text the project's default steps, run by default", key, task)
	}
	if got := stepsOfTask(stored, plan.DefaultTask); !reflect.DeepEqual(got, steps) {
		t.Fatalf("the steps of default = %v, want %v", got, steps)
	}
}

// An issue whose owner gives no plan stores the project's default steps at the start of its work
// (StartFirstPhase's gateOpened): one version 0 of the source default, one task default, the
// project's default_steps, and the first of them running, which is planning for a project that
// names none and implementing for `default_steps: [implementer, reviewer]`, whose run starts no
// planner. An owner's plan whose one block names no steps stores the project's default steps under
// the block's id, and the first step writes no default plan beside it.
func TestAnIssueWithNoPlanStoresTheDefaultSteps(t *testing.T) {
	t.Parallel()
	t.Run("a project that names no default_steps stores today's line and starts planning", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)

		firstStep(t, pool, engine, root.Key)

		now := planStandingOf(t, pool, engine, root.Key, root.Generation)
		assertDefaultPlan(t, now.plan, root.Key, root.Generation, todaysStoredSteps)
		want := walkStanding{phase.Planning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", root.Key, got, want)
		}
		if planners := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(planners) != 1 {
			t.Fatalf("the planner's starts = %+v, want one", planners)
		}
	})

	t.Run("default_steps implementer reviewer starts implementing, and no planner", func(t *testing.T) {
		pool := migratedPool(t)
		engine := engineRunningByDefault(t, "implementer", "reviewer")
		root := stepRoot(t, pool, phase.Admitted)

		firstStep(t, pool, engine, root.Key)

		steps := []string{"implementer/implementation", "reviewer/review"}
		assertDefaultPlan(t, planStandingOf(t, pool, engine, root.Key, root.Generation).plan, root.Key, root.Generation, steps)
		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, steps}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v", root.Key, got, want)
		}
		if planners := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(planners) != 0 {
			t.Fatalf("the planner's starts = %+v, want none: the project's default steps name no planner", planners)
		}
		if implementers := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(implementers) != 1 || implementers[0].Phase != phase.Implementing {
			t.Fatalf("the implementer's starts = %+v, want one, of implementing", implementers)
		}
	})

	t.Run("an owner's block that names no steps stores the project's default steps under its id", func(t *testing.T) {
		pool := migratedPool(t)
		engine := engineRunningByDefault(t, "implementer", "reviewer")
		root := stepRoot(t, pool, phase.Admitted)
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget."))))

		firstStep(t, pool, engine, root.Key)

		now := planStandingOf(t, pool, engine, root.Key, root.Generation)
		if task := now.task(t); task.Task != "a" || !task.StepsByDefault {
			t.Fatalf("the one task = %+v, want a, whose block named no steps", task)
		}
		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"1 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after its first step stands at %+v, want %+v: the owner's task on the project's default steps, and no default plan", root.Key, got, want)
		}
	})
}

// An owner's plan starts its first step: `implementer reviewer` given while the root stands
// at admitted starts implementing at its first step, and no planner claim starts. A plan the owner
// gave at generation 0 for a child the daemon had not recorded is carried to the child's
// generation when its first step starts (StartFirstPhase), each task from its start, and the child
// walks it; the rows at generation 0 stay. Where the first step passes over an earlier owner's
// plan of the child's own generation and carries the owner's plan of generation 0, the log line
// and the notice name the plan it runs: the carried one. The twin: a child whose owner gave no
// plan runs the default steps, from planning.
func TestAnOwnersPlanStartsItsFirstStep(t *testing.T) {
	t.Parallel()
	const notTaken = "workflow: a plan of an earlier owner is not taken"

	t.Run("a plan given at admitted starts its first step, and no planner", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))

		firstStep(t, pool, engine, root.Key)

		assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		if got := planStandingOf(t, pool, engine, root.Key, root.Generation).versions; !reflect.DeepEqual(got, []string{"1 owner"}) {
			t.Fatalf("the versions of %s = %v, want the owner's alone", root.Key, got)
		}
		if planners := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(planners) != 0 {
			t.Fatalf("the planner's starts = %+v, want none", planners)
		}
		if implementers := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(implementers) != 1 || implementers[0].Phase != phase.Implementing {
			t.Fatalf("the implementer's starts = %+v, want one, of implementing", implementers)
		}
	})

	t.Run("a plan given at generation 0 for a child is carried to its generation", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		mustTake(t, "version 1 at generation 0", applyFacts(t, pool, engine)(planID("LEGION-209", 0, 1),
			ownersPlan(t, "LEGION-209", 0, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))))
		recordedAt(t, pool, "LEGION-209", "LEGION-208")
		logged.Reset()

		firstStep(t, pool, engine, "LEGION-209")

		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"1 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, "LEGION-209", 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("LEGION-209 after its first step stands at %+v, want %+v, the owner's plan carried from generation 0", got, want)
		}
		if got := planRowsOf(t, pool, "LEGION-209"); got != [3]int{2, 2, 4} {
			t.Fatalf("the plan rows of LEGION-209 = %v, want the plan at generation 0 and its copy at generation 1", got)
		}
		if planners := roleStartsOf(t, pool, "LEGION-209", claim.RolePlanner); len(planners) != 0 {
			t.Fatalf("the planner's starts = %+v, want none", planners)
		}
		if strings.Contains(logged.String(), notTaken) || len(noticesOf(t, pool, "LEGION-209", "plan-not-taken")) != 0 {
			t.Fatalf("the carry of the owner's plan logged or told a plan not taken:\n%s", logged.String())
		}
		// The child's architect is told the phase the child starts, its plan's first step.
		started := []record.Notice{{Kind: "child-status", Role: claim.RoleArchitect,
			Reason: "LEGION-209 starts implementing under LEGION-208: it reached the front of the waiting line and took an admission slot" + childStartedOwnership}}
		if got := noticesOf(t, pool, "LEGION-209", "child-status"); !reflect.DeepEqual(got, started) {
			t.Fatalf("the child-status notices = %+v, want %+v", got, started)
		}
	})

	t.Run("a plan passed over at the child's generation names the carried plan it runs", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		earlier, owner := architectOf(t), claim.Token(treeRoleToken(t, "LEGION-209", claim.RoleArchitect))
		recordedAt(t, pool, "LEGION-209", "LEGION-208")
		mustTake(t, "the earlier owner's version 1", applyFacts(t, pool, engine)(planID("LEGION-209", 1, 1),
			ownersPlan(t, "LEGION-209", 1, 1, givenTask(t, "Build the widget.", "implementer", "tester"))))
		recordedAt(t, pool, "LEGION-209", "LEGION-209")
		given := ownersPlan(t, "LEGION-209", 0, 2, givenTask(t, "Build the widget.", "implementer", "reviewer"))
		given.GivenBy = owner
		mustTake(t, "the owner's version 2 at generation 0", applyFacts(t, pool, engine)(planID("LEGION-209", 0, 2), given))
		logged.Reset()

		firstStep(t, pool, engine, "LEGION-209")

		assertWalksAt(t, pool, engine, "LEGION-209", phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
		if got := stepsOfTask(planStandingOf(t, pool, engine, "LEGION-209", 1).plan, "a"); !reflect.DeepEqual(got, []string{"implementer/implementation", "reviewer/review"}) {
			t.Fatalf("the steps LEGION-209 walks = %v, want the owner's, carried", got)
		}
		runs := "version 2 of document " + planArtifact + ", given by " + string(owner)
		if line := `msg="` + notTaken + `" issue=LEGION-209 generation=1 version=1 document=` + planArtifact + " giver=" + string(earlier) + ` runs="` + runs + `"`; strings.Count(logged.String(), notTaken) != 1 || !strings.Contains(logged.String(), line) {
			t.Fatalf("the log =\n%s\nwant the one line %s", logged.String(), line)
		}
		want := []record.Notice{{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: "The first step of LEGION-209 took no plan of an earlier owner: version 1 of document " +
			planArtifact + ", given by " + string(earlier) + ". It runs " + runs + ". To run a plan it did not take, give it again with register_plan as your own."}}
		if got := noticesOf(t, pool, "LEGION-209", "plan-not-taken"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the plan-not-taken notices = %+v, want %+v", got, want)
		}
	})

	t.Run("the twin: a child whose owner gave no plan runs the default steps from planning", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		recordedAt(t, pool, "LEGION-208", "LEGION-208")
		recordedAt(t, pool, "LEGION-209", "LEGION-208")

		firstStep(t, pool, engine, "LEGION-209")

		want := walkStanding{phase.Planning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default"}, todaysStoredSteps}
		if got := walkStandingOf(t, pool, engine, "LEGION-209", 1); !reflect.DeepEqual(got, want) {
			t.Fatalf("LEGION-209 after its first step stands at %+v, want %+v", got, want)
		}
		started := []record.Notice{{Kind: "child-status", Role: claim.RoleArchitect,
			Reason: "LEGION-209 starts planning under LEGION-208: it reached the front of the waiting line and took an admission slot" + childStartedOwnership}}
		if got := noticesOf(t, pool, "LEGION-209", "child-status"); !reflect.DeepEqual(got, started) {
			t.Fatalf("the child-status notices = %+v, want %+v", got, started)
		}
	})
}

// An issue admitted in this release that its owner gave no plan holds the rows of the task
// default from its first step, so a plan its owner gives later is judged as a later version over
// them, never with the text of an issue that started its work before Legion took plans: a version
// that replaces default is refused while default runs, and still once the owner stopped it, since
// default holds implementation work (its branch, the issue's pull request and the run of its step
// 1) whose removal needs a recorded disposition; a version that keeps default and gives it new
// steps is taken once it is stopped, and default starts again at its first step. The twin: an issue
// that started its work before the release, with no plan rows, is refused with that earlier
// release's text.
func TestAnIssueOfThisReleaseJudgesALaterPlanAsALaterVersion(t *testing.T) {
	t.Parallel()
	t.Run("the default task's work refuses its removal, running or stopped, and the stopped default takes new steps", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		apply := applyFacts(t, pool, engine)
		root := stepRoot(t, pool, phase.Admitted)
		key, gen := root.Key, root.Generation
		firstStep(t, pool, engine, key)
		id, version1 := planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
		refused := intake.PlanRefused([]plan.Refusal{intake.TaskWorkRemoved(plan.DefaultTask,
			[]string{"the branch " + claim.IssueBranch(key), "pull request #42", "a run of step 1"})})

		before := planStandingOf(t, pool, engine, key, gen)
		assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, version1), refused, before)

		if result := apply("stop", ownersStop(t, root, plan.DefaultTask)); result.Refusal != nil {
			t.Fatalf("the owner's stop of default was refused: %+v", result.Refusal)
		}
		stopped := planStandingOf(t, pool, engine, key, gen)
		assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, version1), refused, stopped)

		kept := givenTask(t, "Build the widget.", "implementer", "reviewer")
		kept.ID = plan.DefaultTask
		mustTake(t, "version 2, which keeps default with new steps", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, kept)))

		want := walkStanding{phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, []string{"0 default", "2 owner"},
			[]string{"implementer/implementation", "reviewer/review"}}
		if got := walkStandingOf(t, pool, engine, key, gen); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after version 2 stands at %+v, want %+v", key, got, want)
		}
	})

	t.Run("the twin: an issue recorded past admitted with no plan rows is refused with StartedBeforePlans", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		// An issue that left the workflow before Legion took plans stands at done (OwnState
		// IssueDone) with no plan rows; its generation is still refused StartedBeforePlans.
		root := stepRoot(t, pool, phase.Done)
		seedAt(t, pool, root, phase.Done)
		before := planStandingOf(t, pool, engine, root.Key, root.Generation)
		id := planID(root.Key, root.Generation, 1)
		assertPlanRefusal(t, pool, engine, root.Key, root.Generation, id,
			applyFacts(t, pool, engine)(id, ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))),
			intake.PlanRefused([]plan.Refusal{intake.StartedBeforePlans(root.Key)}), before)
	})
}
