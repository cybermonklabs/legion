package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestProjectPlansListsFinishedWorkAcrossStepsAndTaskAttempts(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	project, mixed := legionProjectOf(rig.issue.Key), rig.issue.Key
	file := func(title string) string {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": project, "title": title,
		}, "alice")
		return decodeBody[tourIssue](t, wantStatus(t, "file "+title, response, http.StatusCreated)).Key
	}
	standard := file("The default run")
	unplanned := file("Only a non-retro rating")
	unfinished := file("Still working")
	daemon := daemonSessionOf(project)
	ownerPlan, taskPlan, defaultPlan := uuid.NewString(), uuid.NewString(), uuid.NewString()
	putPlanRecordOK(t, rig.handler, mixed, ownerPlan, withFields(defaultPlanBody(daemon, 1), map[string]any{
		"source": "owner", "artifact_id": rig.issue.Document, "version": 1,
	}))
	putPlanRecordOK(t, rig.handler, standard, defaultPlan, defaultPlanBody(daemon, 1))
	putPlanRecordOK(t, rig.handler, unfinished, uuid.NewString(), defaultPlanBody(daemon, 1))
	prior := recordRuns(t, rig.handler, project, mixed,
		run{"step", "reviewer", 4, new(at(4)), new(at(7)), "failed"},
		run{"retro", "implementer", 0, new(at(15)), new(at(16)), "passed"},
		run{"retro", "implementer", 0, new(at(17)), new(at(18)), "passed"},
	)
	rateRetro(t, rig.handler, project, mixed, prior[1], 1, 4, "The review found the defect.")
	rateRetro(t, rig.handler, project, mixed, prior[2], 1, 2, "The original tests missed a regression.")
	recordRuns(t, rig.handler, project, standard,
		run{"step", "implementer", 2, new(at(1)), new(at(3)), "passed"},
		run{"retro", "implementer", 0, new(at(3)), new(at(5)), "passed"},
	)
	ordinary := recordRuns(t, rig.handler, project, unplanned, run{"step", "implementer", 2, new(at(2)), new(at(4)), "passed"})[0]
	seedExec(t, rig.database, "give an ordinary step a stored rating", `
		update workflow_nodes set attributes = attributes || '{"rating": 5, "rating_reason": "This was not a retro."}'::jsonb
		where kind = 'step' and id = $1`, ordinary)

	wantStatus(t, "select a newer task plan", rig.call(t, http.MethodPut, "/plans/"+taskPlan, rig.daemon, map[string]any{
		"source": "default", "generation": 2,
		"tasks": []map[string]any{
			{"id": "join", "role": "joiner", "merges": true},
			{"id": "review", "role": "reviewer", "attests": []string{"join"}},
		},
	}), http.StatusOK)
	const repository, pullRequest = "acme/widgets", 70
	team := uuid.NewString()
	source := rig.take(t, "join", team)
	joining := rig.worker(t, "session-project-plans-joiner")
	binding := uuid.NewString()
	wantStatus(t, "confirm the source revision", rig.call(t, http.MethodPut, "/runs/"+source+"/launches/1", rig.daemon, map[string]any{
		"team_run": team, "session": joining.Token, "agent_key": "join-author", "binding_id": binding,
		"repository": repository, "pull_request": pullRequest, "revision": taskWorkflowHead,
		"readiness_revision": rig.launchRevision(t, source),
	}), http.StatusOK)
	wantStatus(t, "record joined work", rig.submit(t, source, binding, joining,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead}), http.StatusOK)
	writeHead(t, rig.database, repository, pullRequest, taskWorkflowHead, "open", mixed)
	review := rig.take(t, "review", team)
	reviewer := rig.worker(t, "session-project-plans-reviewer")
	reviewBinding := rig.confirm(t, review, team, reviewer)
	settler := newCheckStatesSettler(rig.served.deps, nil, checkStatesTestSchedule, checkStatesHooks{})
	head := headStates{repo: repository, head: taskWorkflowHead, pullRequests: []int{pullRequest}, checks: []string{"unit", "integration"}, states: []checkStateAt{
		{check: "unit", state: "no", reason: "fail", ciCase: "failure", version: 1},
		{check: "integration", state: "no", reason: "fail", ciCase: "failure", version: 1},
	}}
	if _, err := settler.publish(t.Context(), mixed, nil, 0, checkStatesComputed{artifact: &rig.issue.Document, heads: []headStates{head}}); err != nil {
		t.Fatal(err)
	}
	fix := ""
	for _, task := range rig.snapshot(t).Tasks {
		if task.ID == "join" {
			fix = task.Attempt
		}
	}
	if fix == "" || fix == source {
		t.Fatalf("the CI failures did not replace attempt %s with one fix: %s", source, fix)
	}
	failure := report.Facts{Summary: "Changes requested", Verdict: "fail", Commit: taskWorkflowHead,
		Body: `{"plan_rating": 5, "plan_reason": "A review is not a retro."}`}
	first := decodeBody[report.Receipt](t, wantStatus(t, "record failed review", rig.submit(t, review, reviewBinding, reviewer, failure), http.StatusOK))
	retry := decodeBody[report.Receipt](t, wantStatus(t, "retry failed report", rig.submit(t, review, reviewBinding, reviewer, failure), http.StatusOK))
	if first.ID == "" || first.ID != retry.ID {
		t.Fatalf("a retry changed the authored receipt: %s and %s", first.ID, retry.ID)
	}
	projection := map[string]any{"actor": daemon, "task": "default", "step": 4, "kind": "step", "role": "reviewer", "generation": 1}
	putStepOK(t, rig.handler, mixed, review, withFields(projection, map[string]any{"started_at": at(10)}))
	putStepOK(t, rig.handler, mixed, review, withFields(projection, map[string]any{"ended_at": at(14), "result": "failed", "returned_to": 2}))
	seedExec(t, rig.database, "set the actual task start and report times", `
		with attempts as (
			update workflow_task_attempts set started_at = case id when $2::uuid then $4::timestamptz else $5::timestamptz end
			where issue_key = $1 returning id
		), handoff_time as (
			update handoffs h set created_at = $7 from workflow_run_reports r
			where r.run_id = $3 and h.id = r.handoff_id
		)
		update events set created_at = case payload->>'run' when $3::uuid::text then $7::timestamptz else $6::timestamptz end
		where issue_key = $1 and type = 'workflow.report.accepted'
			and payload->>'run' in (select id::text from attempts)`, mixed, source, review, at(0), at(9), at(8), at(37))

	closeIssueAt(t, rig.handler, rig.database, mixed, at(100))
	closeIssueAt(t, rig.handler, rig.database, standard, at(90))
	closeIssueAt(t, rig.handler, rig.database, unplanned, at(80))

	type finished struct {
		Issue           string             `json:"issue"`
		Plan            *model.PlanRecord  `json:"plan"`
		Plans           []model.PlanRecord `json:"plans"`
		Ratings         []model.PlanRating `json:"ratings"`
		DurationSeconds *int64             `json:"duration_seconds"`
		Attempts        *int               `json:"attempts"`
		Failures        *int               `json:"failures"`
		FailedSteps     int                `json:"failed_steps"`
		Fixes           int                `json:"fixes"`
	}
	v1path := "/api/v1/projects/" + project + "/plans"
	v2path := "/api/v2/projects/" + project + "/plans"
	legacy := decodeBody[struct {
		Issues        []finished `json:"issues"`
		Total         int        `json:"total"`
		FinishedTotal int        `json:"finished_total"`
	}](t, wantStatus(t, "read mixed project as the CLI does", dispatchRequest(t, rig.handler, http.MethodGet, v1path+"?planned_or_rated=true&limit=20", nil, "alice"), http.StatusOK))
	v2 := decodeBody[page[finished]](t, wantStatus(t, "read mixed project as the page does", dispatchRequest(t, rig.handler, http.MethodGet, v2path, nil, "alice"), http.StatusOK))
	if len(legacy.Issues) != 2 || legacy.Total != 2 || legacy.FinishedTotal != 3 {
		t.Errorf("the planned-or-rated read returned %+v, want the two planned issues out of three finished", legacy)
	}
	for _, rows := range [][]finished{legacy.Issues, v2.Items} {
		if len(rows) < 2 || rows[0].Issue != mixed || rows[1].Issue != standard {
			t.Fatalf("project read returned %+v, want %s and %s first", rows, mixed, standard)
		}
		row := rows[0]
		var plans []string
		for _, plan := range row.Plans {
			plans = append(plans, plan.ID)
		}
		if !slices.Equal(plans, []string{taskPlan, ownerPlan}) || row.Plan == nil || row.Plan.ID != taskPlan {
			t.Errorf("selected plans = %v and newest %v, want %s then %s", plans, row.Plan, taskPlan, ownerPlan)
		}
		if row.Attempts == nil || *row.Attempts != 6 || row.Failures == nil || *row.Failures != 2 || row.FailedSteps != 2 || row.Fixes != 1 {
			t.Errorf("mixed work: %s, want six attempts, two failures, two legacy failed steps and one fix", asJSON(t, row))
		}
		if row.DurationSeconds == nil || *row.DurationSeconds != 2220 {
			t.Errorf("mixed work duration = %v, want 37 minutes from the first take to its last accepted report", asJSON(t, row.DurationSeconds))
		}
		if len(row.Ratings) != 2 || row.Ratings[0].StepID != prior[1] || row.Ratings[0].Rating != 4 || row.Ratings[0].Reason != "The review found the defect." ||
			row.Ratings[1].StepID != prior[2] || row.Ratings[1].Rating != 2 || row.Ratings[1].Reason != "The original tests missed a regression." {
			t.Errorf("ratings = %+v, want only the two authored retros", row.Ratings)
		}
		row = rows[1]
		if row.Plan == nil || row.Plan.ID != defaultPlan || row.Plan.Source != "default" || len(row.Ratings) != 0 || row.DurationSeconds == nil || *row.DurationSeconds != 240 || row.Attempts == nil || *row.Attempts != 2 {
			t.Errorf("default work: %s, want the default plan, two runs spanning four minutes, and no rating", asJSON(t, row))
		}
	}
	if len(v2.Items) != 3 || v2.Total != 3 || v2.Items[2].Issue != unplanned || len(v2.Items[2].Ratings) != 0 {
		t.Errorf("unfiltered page returned %+v, want the unrated control and no unfinished issue", v2)
	}
	seedExec(t, rig.database, "make the finished project private to its owner", `update projects set visibility = 'private', owner = 'alice' where key = $1`, project)
	for _, path := range []string{v1path, v2path} {
		wantStatus(t, "the owner still reads the private project", dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
		wantStatus(t, "an unrelated reader cannot see the finished issues", dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob"), http.StatusNotFound)
	}
}

func TestProjectPlansUsesLatestRecordedLaunchEndWithoutStandingReport(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	issue := rig.issue.Key
	project := legionProjectOf(issue)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	firstWorker := rig.worker(t, "session-plans-first-launch")
	firstBinding := rig.confirm(t, attempt, team, firstWorker)
	firstLaunch := "/runs/" + attempt + "/launches/1"
	secondLaunch := "/runs/" + attempt + "/launches/2"
	recordEnd := func(path, binding string, ended time.Time) {
		t.Helper()
		wantStatus(t, "record the launch end", rig.call(t, http.MethodPut, path+"/execution", rig.daemon, map[string]any{
			"team_run": team, "binding_id": binding, "ended_at": ended,
		}), http.StatusOK)
	}
	wantStatus(t, "retire the first launch", rig.call(t, http.MethodDelete, firstLaunch, rig.daemon, nil), http.StatusOK)
	secondWorker := rig.worker(t, "session-plans-second-launch")
	secondBinding := uuid.NewString()
	wantStatus(t, "confirm a second launch of the same attempt", rig.call(t, http.MethodPut, secondLaunch, rig.daemon, map[string]any{
		"team_run": team, "session": secondWorker.Token, "binding_id": secondBinding,
		"readiness_revision": rig.launchRevision(t, attempt),
	}), http.StatusOK)
	wantStatus(t, "retire the second launch", rig.call(t, http.MethodDelete, secondLaunch, rig.daemon, nil), http.StatusOK)
	recordEnd(secondLaunch, secondBinding, at(6))
	end := at(9)
	recordEnd(firstLaunch, firstBinding, end)
	late := decodeBody[report.Receipt](t, wantStatus(t, "keep a late failure as history",
		rig.submit(t, attempt, firstBinding, firstWorker, report.Facts{
			Summary: "The first launch failed", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}",
		}), http.StatusOK))
	if late.ID == "" || late.Status != report.Historical || late.Verdict != "fail" {
		t.Fatalf("first launch report = %+v, want a historical failure", late)
	}
	seedExec(t, rig.database, "set the attempt start time", `
		update workflow_task_attempts set started_at = $3 where issue_key = $1 and id = $2`,
		issue, attempt, at(2))
	closeIssueAt(t, rig.handler, rig.database, issue, at(100))

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/projects/" + project + "/plans?planned_or_rated=true&limit=1"
			response := wantStatus(t, "read the finished issue", dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
			var rows []model.FinishedIssue
			if version == "v1" {
				rows = decodeBody[model.ProjectPlans](t, response).Issues
			} else {
				rows = decodeBody[page[model.FinishedIssue]](t, response).Items
			}
			if len(rows) != 1 || rows[0].Issue != issue {
				t.Fatalf("want exactly the finished issue %s, got %s", issue, response.Body)
			}
			row := rows[0]
			if row.EndedAt == nil || !row.EndedAt.Equal(end) {
				t.Errorf("ended_at = %s, want %s", asJSON(t, row.EndedAt), end)
			}
			if row.DurationSeconds == nil || *row.DurationSeconds != 420 {
				t.Errorf("duration_seconds = %s, want 420", asJSON(t, row.DurationSeconds))
			}
			if row.Attempts == nil || *row.Attempts != 1 || row.Failures == nil || *row.Failures != 0 {
				t.Errorf("finished issue = %s, want one attempt and zero failures", asJSON(t, row))
			}
		})
	}
}

func TestProjectPlansPreservesMixedRunEndAndRatingOrder(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	issue, project := rig.issue.Key, legionProjectOf(rig.issue.Key)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "retro", "role": "retro"})

	workTeam := uuid.NewString()
	work := rig.take(t, "work", workTeam)
	workBinding := rig.confirm(t, work, workTeam, rig.worker(t, "session-mixed-plans-work"))
	launch := "/runs/" + work + "/launches/1"
	wantStatus(t, "record the task launch end", rig.call(t, http.MethodPut, launch+"/execution", rig.daemon,
		report.LaunchExecution{TeamRun: workTeam, BindingID: workBinding, EndedAt: new(at(37))}), http.StatusOK)
	wantStatus(t, "retire the task launch", rig.call(t, http.MethodDelete, launch, rig.daemon, nil), http.StatusOK)

	projection := map[string]any{
		"actor": daemonSessionOf(project), "task": "default", "step": 1, "kind": "step",
		"role": "implementer", "generation": 1,
	}
	putStepOK(t, rig.handler, issue, work, withFields(projection, map[string]any{"started_at": at(0)}))
	putStepOK(t, rig.handler, issue, work, withFields(projection, map[string]any{"ended_at": at(60), "result": "passed"}))

	legacy := recordRuns(t, rig.handler, project, issue,
		run{"retro", "implementer", 0, new(at(1)), new(at(5)), "passed"},
		run{"retro", "implementer", 0, new(at(20)), new(at(23)), "passed"},
	)
	rateRetro(t, rig.handler, project, issue, legacy[0], 1, 3, "Earlier legacy retro.")
	rateRetro(t, rig.handler, project, issue, legacy[1], 1, 5, "Later legacy retro.")

	retroTeam := uuid.NewString()
	retro := rig.take(t, "retro", retroTeam)
	retroWorker := rig.worker(t, "session-mixed-plans-retro")
	retroBinding := rig.confirm(t, retro, retroTeam, retroWorker)
	wantStatus(t, "record the retro launch end", rig.call(t, http.MethodPut, "/runs/"+retro+"/launches/1/execution", rig.daemon,
		report.LaunchExecution{TeamRun: retroTeam, BindingID: retroBinding, EndedAt: new(at(30))}), http.StatusOK)
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the task retro",
		rig.submit(t, retro, retroBinding, retroWorker, report.Facts{
			Summary: "Task retro", Rating: new(4), RatingReason: new("Middle task retro."),
		}), http.StatusOK))
	if receipt.ID == "" || receipt.Run != retro || receipt.Status != report.Accepted {
		t.Fatalf("want a standing task retro, got %+v", receipt)
	}
	seedExec(t, rig.database, "record distinct task start times", `
		update workflow_task_attempts
		set started_at = case id when $2::uuid then $4::timestamptz else $5::timestamptz end
		where issue_key = $1 and id in ($2, $3)`, issue, work, retro, at(0), at(10))
	closeIssueAt(t, rig.handler, rig.database, issue, at(100))

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/projects/" + project + "/plans"
			response := wantStatus(t, "read the mixed finished issue",
				dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
			answer := decodeBody[struct {
				Issues []model.FinishedIssue `json:"issues"`
				Items  []model.FinishedIssue `json:"items"`
			}](t, response)
			rows := answer.Issues
			if version == "v2" {
				rows = answer.Items
			}
			if len(rows) != 1 || rows[0].Issue != issue {
				t.Fatalf("want exactly the finished issue %s, got %s", issue, response.Body)
			}
			row := rows[0]
			if row.EndedAt == nil || !row.EndedAt.Equal(at(60)) || row.DurationSeconds == nil || *row.DurationSeconds != 3600 {
				t.Errorf("mixed work ended at %s after %s seconds, want the shared legacy run's last end at %s and 3600 seconds",
					asJSON(t, row.EndedAt), asJSON(t, row.DurationSeconds), at(60))
			}
			if row.Attempts == nil || *row.Attempts != 4 || row.Failures == nil || *row.Failures != 0 {
				t.Errorf("want four original runs and zero failures, got %s", response.Body)
			}
			if len(row.Ratings) != 3 || row.Ratings[0].StepID != legacy[0] || row.Ratings[1].StepID != retro ||
				row.Ratings[2].StepID != legacy[1] || row.Ratings[1].Rating != 4 ||
				row.Ratings[1].Reason != "Middle task retro." || row.Ratings[1].EndedAt == nil || !row.Ratings[1].EndedAt.Equal(at(30)) {
				t.Errorf("ratings = %+v, want the earlier legacy, middle task, and later legacy retro in run order", row.Ratings)
			}
		})
	}
}

func TestProjectPlansKeepsVersionsOfTheSameSelection(t *testing.T) {
	tour := newRouteTour(t)
	rig := newDependencyPlanIssue(t, tour, "work")
	prerequisite := newDependencyPlanIssue(t, tour, "prerequisite")
	need := prerequisite.need("prerequisite")
	editToVersion(t, tour.handler, rig.issue.Document, 2, map[string]any{
		"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
	})
	wantStatus(t, "select version 2 of the same plan", tour.serve(
		rig.versionSelection(t, rig.plan, 1, 2, graphTask("work", need)),
	), http.StatusOK)
	rig.assertSelectedVersion(t, 2)
	setIssueStatus(t, tour.handler, rig.issue.Key, "done")

	assertVersion := func(t *testing.T, plan *model.PlanRecord, version int, needs []string) {
		t.Helper()
		if plan == nil || plan.ID != rig.plan || plan.Issue != rig.issue.Key || plan.Generation != 1 ||
			plan.ArtifactID == nil || *plan.ArtifactID != rig.issue.Document || plan.Version == nil || *plan.Version != version {
			t.Fatalf("want the recorded plan %s version %d, got %s", rig.plan, version, planRecordLine(plan))
		}
		if len(plan.Tasks) != 1 {
			t.Fatalf("version %d tasks = %+v, want one task", version, plan.Tasks)
		}
		task := plan.Tasks[0]
		var gotNeeds []string
		if task.Needs != nil {
			gotNeeds = *task.Needs
		}
		if task.ID != "work" || !slices.Equal(gotNeeds, needs) {
			t.Fatalf("version %d tasks = %+v, want work with needs %v", version, plan.Tasks, needs)
		}
	}
	for _, apiVersion := range []string{"v1", "v2"} {
		t.Run(apiVersion, func(t *testing.T) {
			project := legionProjectOf(rig.issue.Key)
			path := "/api/" + apiVersion + "/projects/" + project + "/plans?planned_or_rated=true&limit=1"
			response := wantStatus(t, "read the recorded plans", dispatchRequest(t, tour.handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
			var issues []model.FinishedIssue
			if apiVersion == "v1" {
				legacy := decodeBody[model.ProjectPlans](t, response)
				if legacy.Project != project || legacy.Total == nil || *legacy.Total != 1 || legacy.FinishedTotal == nil || *legacy.FinishedTotal != 1 {
					t.Fatalf("the legacy Plans read should count one planned and finished issue: %s", response.Body.String())
				}
				issues = legacy.Issues
			} else {
				paged := decodeBody[page[model.FinishedIssue]](t, response)
				if paged.Total != 1 || paged.Limit != 1 || paged.Offset != 0 {
					t.Fatalf("the Plans page should count one issue with limit 1 and offset 0: %s", response.Body.String())
				}
				issues = paged.Items
			}
			if len(issues) != 1 || issues[0].Issue != rig.issue.Key {
				t.Fatalf("want only the finished issue %s: %s", rig.issue.Key, response.Body.String())
			}
			issue := issues[0]
			assertVersion(t, issue.Plan, 2, []string{need})
			if len(issue.Plans) != 2 {
				t.Fatalf("plan %s history has %d selections, want versions 2 and 1", rig.plan, len(issue.Plans))
			}
			assertVersion(t, &issue.Plans[0], 2, []string{need})
			assertVersion(t, &issue.Plans[1], 1, nil)
		})
	}
}

func TestProjectPlansCountsAuthoredFailureAfterProtectedDelivery(t *testing.T) {
	t.Parallel()
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	issue, project := f.issue.Key, legionProjectOf(f.issue.Key)
	setDefaultRepository(t, f.handler, project, settlementRepo)
	seedExec(t, f.database, "record the repository's default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())
		on conflict (repo) do update set default_branch = excluded.default_branch
	`, settlementRepo, strings.Repeat("b", 40))

	producer := f.take(t, "join", f.team)
	joiner := f.worker(t, "session-delivered-report-joiner")
	f.reportFor(t, producer, f.confirmAt(t, producer, joiner, taskWorkflowHead), joiner, report.Facts{
		Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-delivered-report-reviewer")
	reviewBinding := f.confirmAt(t, review, reviewer, taskWorkflowHead)

	now := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
		Repo: settlementRepo, Number: settlementPull, HeadSHA: taskWorkflowHead,
		VerifiedHeadRepository: settlementRepo,
		HeadRef:                "legion/work", BaseRef: "main", State: "merged",
		MergeCommitSHA: strings.Repeat("c", 40), MergedAt: &now, EventAt: &now, CheckedAt: &now,
		IssueKey: &issue, AttributionComplete: true, AttributionSource: "title",
		URL: "https://github.com/acme/widgets/pull/70",
	}); err != nil {
		t.Fatalf("record protected delivery: %v", err)
	}
	var delivered bool
	for _, attempt := range f.workflow(t).Attempts {
		if attempt.ID == producer {
			delivered = attempt.Delivered
		}
	}
	if !delivered {
		t.Fatalf("the selected production attempt %s has no protected delivery", producer)
	}
	authored := f.reportReview(t, review, reviewBinding, reviewer, "fail")
	var verdict, decision string
	if err := f.database.Pool.QueryRow(t.Context(), `
		select verdict, task_decision from workflow_run_reports where id = $1
	`, authored.ID).Scan(&verdict, &decision); err != nil || verdict != "fail" || decision != "pass" {
		t.Fatalf("delivered-work receipt has authored verdict %q and task decision %q, want fail and pass: %v", verdict, decision, err)
	}

	for _, id := range []string{review, producer} {
		projection := map[string]any{"actor": daemonSessionOf(project), "task": "default", "step": 4, "kind": "step", "role": "reviewer", "generation": 1}
		putStepOK(t, f.handler, issue, id, withFields(projection, map[string]any{"started_at": at(4)}))
		putStepOK(t, f.handler, issue, id, withFields(projection, map[string]any{"ended_at": at(7), "result": "failed", "returned_to": 2}))
	}
	recordRuns(t, f.handler, project, issue, run{"step", "reviewer", 4, new(at(8)), new(at(9)), "failed"})
	closeIssueAt(t, f.handler, f.database, issue, at(100))

	path := "/api/v1/projects/" + project + "/plans"
	got := decodeBody[struct {
		Issues []model.FinishedIssue `json:"issues"`
	}](t, wantStatus(t, "read completed work", dispatchRequest(t, f.handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
	if len(got.Issues) != 1 || got.Issues[0].Issue != issue {
		t.Fatalf("project read returned %+v, want the closed issue %s", got.Issues, issue)
	}
	row := got.Issues[0]
	if row.Attempts == nil || *row.Attempts != 3 || row.Failures == nil || *row.Failures != 2 || row.FailedSteps != 3 {
		t.Fatalf("project counted %s, want three original runs, two authored or legacy-only failures and three failed legacy projections", asJSON(t, row))
	}
}

func TestProjectPlansHidePrivateBindingsInEachRecordedSelection(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	child, public := rig.routeTour.issue(t), rig.routeTour.issue(t)
	childRef, publicRef := "dispatch://"+child.Key, "dispatch://"+public.Key
	wantStatus(t, "attach the delegated issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+child.Key,
		map[string]string{"parent": rig.issue.Key}, "alice"), http.StatusOK)
	doc := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md",
		":::plan_task{#delegate issue=\""+childRef+"\"}\nDelegate to the child.\n:::\n\n"+
			":::plan_task{#follow}\nUse the two sources.\n:::\n")
	awaitSettled(t, rig.database, doc.ID)
	delegation := graphTask("delegate")
	delegation["child_issue"] = child.Key
	tasks := []map[string]any{delegation, graphTask("follow", childRef, publicRef)}
	first, latest := uuid.NewString(), uuid.NewString()
	for index, id := range []string{first, latest} {
		wantStatus(t, "select a plan using the actual child and dependency writer",
			rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, map[string]any{
				"source": "owner", "artifact_id": doc.ID, "version": 1, "generation": index + 1, "tasks": tasks,
			}), http.StatusOK)
	}
	setIssueStatus(t, rig.handler, child.Key, "done")
	setIssueStatus(t, rig.handler, rig.issue.Key, "done")

	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	hiddenProject := legionProjectOf(child.Key)
	if _, _, err := access.SetOwner(ctx, tx, rig.served.deps.Events, hiddenProject, actor.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.served.deps.Events, hiddenProject, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "Bob cannot read the delegated issue", dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+child.Key,
		nil, "bob"), http.StatusNotFound)
	project := legionProjectOf(rig.issue.Key)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/" + project + "/plans"
		for _, person := range []string{"alice", "bob"} {
			response := wantStatus(t, "read project plans as "+person,
				dispatchRequest(t, rig.handler, http.MethodGet, path, nil, person), http.StatusOK)
			answer := decodeBody[struct {
				Issues []model.FinishedIssue `json:"issues"`
				Items  []model.FinishedIssue `json:"items"`
			}](t, response)
			rows := answer.Issues
			if version == "v2" {
				rows = answer.Items
			}
			if len(rows) != 1 || rows[0].Issue != rig.issue.Key || rows[0].Plan == nil || rows[0].Plan.ID != latest ||
				len(rows[0].Plans) != 2 || rows[0].Plans[0].ID != latest || rows[0].Plans[1].ID != first {
				t.Fatalf("%s as %s lost the public newest or historical plans: %s", path, person, response.Body)
			}
			for _, plan := range append([]model.PlanRecord{*rows[0].Plan}, rows[0].Plans...) {
				if len(plan.Tasks) != 2 || plan.Tasks[1].Needs == nil || !slices.Contains(*plan.Tasks[1].Needs, publicRef) {
					t.Errorf("%s as %s lost the readable dependency of plan %s", path, person, plan.ID)
				}
				if person == "alice" && (len(plan.Tasks) != 2 || plan.Tasks[0].ChildIssue != child.Key ||
					!slices.ContainsFunc(plan.Tasks[1].QualifiedNeeds, func(need model.TaskNeed) bool { return need.Issue == child.Key })) {
					t.Errorf("%s did not expose Alice's authorized child and dependency in plan %s", path, plan.ID)
				}
			}
			if person == "bob" && strings.Contains(response.Body.String(), child.Key) {
				t.Errorf("%s leaked the private binding or dependency in the public project plans", path)
			}
		}
	}
}
