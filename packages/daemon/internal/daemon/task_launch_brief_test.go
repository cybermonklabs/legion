package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTaskLaunchDeliversSelectedBriefAndExactEvidence(t *testing.T) {
	t.Parallel()
	const input = `{
		"issue":"LEGION-209", "project":"LEGION", "open":true,
		"plan":{"version":2,"tasks":[
			{"id":"build","block_id":"LEGION-209/plan-md#build@1","role":"implementer","agent":"new-agent","model":"new-model",
			 "text":"Repair the retry loop.\n\nRetain the timeout paragraph.",
			 "guidance":{"skills":"skill://test-driven-development","docs":"docs/retry.md"},"role_prompt":"Preserve caller-visible outcomes."}
		]},
		"attempts":[
			{"id":"a73401a7-e801-46bd-b838-598b80b0cae1","task":"build","task_key":"LEGION-209/plan-md#build@1",
			 "definition":{"id":"build","role":"implementer","agent":"brief-worker","model":"saved-model","text":"Old task wording.","role_prompt":"Old same-role prompt.","repository":"acme/widgets","pull_request":17},
			 "inputs":[{"attempt":"input"}],"findings":["review-finding","test-finding","missing-finding","review-finding"]},
			{"id":"input","task":"prepare","task_key":"default/prepare","report":{"id":"input-report","run":"input","commit":"0123456789abcdef0123456789abcdef01234567","summary":"Prepared the exact input."}},
			{"id":"review","task":"review","task_key":"default/review","report":{"id":"review-finding","run":"review","commit":"1111111111111111111111111111111111111111","summary":"Review found an early retry.","body":"The caller retries before observing cancellation."}},
			{"id":"test","task":"test","task_key":"default/test","tested_commit":"3333333333333333333333333333333333333333","checks_not_passed":["a-proof","c-proof"],
			 "report":{"id":"test-finding","run":"test","summary":"Test found a dropped timeout.","body":"The second timeout disappears."}},
			{"id":"other","task":"other","task_key":"default/other","report":{"id":"other-finding","run":"other","summary":"Unrelated report must stay out."}}
		],
		"pull_requests":[{"repository":"acme/widgets","number":17,"head":"2222222222222222222222222222222222222222"}],
		"ci_failures":[
			{"fix":"a73401a7-e801-46bd-b838-598b80b0cae1","repository":"acme/widgets","check":"retry-ci","head":"1111111111111111111111111111111111111111","job_name":"retry-matrix (linux)","log_url":"https://github.com/acme/widgets/actions/runs/304/job/519"},
			{"fix":"a73401a7-e801-46bd-b838-598b80b0cae1","repository":"acme/widgets","check":"timeout-ci","head":"1111111111111111111111111111111111111111","job_name":null,"log_url":"https://github.com/acme/widgets/actions/runs/304/job/520"},
			{"fix":"other","repository":"acme/widgets","check":"unrelated-ci"}
		]
	}`
	got := deliverTaskBriefForTest(t, input, claim.RoleImplementer)
	if !strings.Contains(got, `"report_write_route":"reports"`) {
		t.Fatalf("worker's brief omitted the confirmed durable report route:\n%s", got)
	}
	for _, want := range []string{
		"Repair the retry loop.\n\nRetain the timeout paragraph.", "skill://test-driven-development", "docs/retry.md",
		"Preserve caller-visible outcomes.", "acme/widgets#17", "2222222222222222222222222222222222222222",
		"0123456789abcdef0123456789abcdef01234567", "Prepared the exact input.",
		"review-finding", "The caller retries before observing cancellation.", "The second timeout disappears.", "missing-finding",
		"Report receipt review-finding (attempt review).",
		"Report receipt test-finding (attempt test).",
		"Report test-finding from task default/test at revision 3333333333333333333333333333333333333333.",
		"Checks that did not pass: `a-proof`, `c-proof`.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("worker brief omitted %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "/reports/") {
		t.Errorf("worker brief names a receipt address that its worker cannot read:\n%s", got)
	}
	const failedRevision = "1111111111111111111111111111111111111111"
	const retryJob = "retry-matrix (linux)"
	briefParagraphWith(t, got, "retry-ci", "acme/widgets", failedRevision, retryJob,
		"https://github.com/acme/widgets/actions/runs/304/job/519")
	timeout := briefParagraphWith(t, got, "timeout-ci", "acme/widgets", failedRevision,
		"https://github.com/acme/widgets/actions/runs/304/job/520")
	if strings.Contains(timeout, retryJob) {
		t.Errorf("the failure without a job name was given another check's job: %s", timeout)
	}
	for _, excluded := range []string{"Old task wording.", "Old same-role prompt.", "Unrelated report must stay out.", "unrelated-ci"} {
		if strings.Contains(got, excluded) {
			t.Errorf("worker brief included %q:\n%s", excluded, got)
		}
	}
	if strings.Contains(got, "/reports/missing-finding") {
		t.Fatalf("worker brief supplied a link for a report outside its snapshot:\n%s", got)
	}
	if gotCount := strings.Count(got, "Review found an early retry."); gotCount != 1 {
		t.Errorf("worker saw the named review %d times, want once:\n%s", gotCount, got)
	}
}

func TestTaskLaunchBriefOfAMergingAttesterBindsItsOwnPullForTheNextReview(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base, joined := strings.Repeat("a", 40), strings.Repeat("b", 40)
	const inputPull, joinedPull = 41, 42
	provider := newRigGitHubCore(t, base)
	provider.parents[joined] = []string{base}
	routes := http.NewServeMux()
	provider.registerRoutes(routes, "/repos/"+liveRepo)
	routes.HandleFunc("GET /repos/"+liveRepo, func(w http.ResponseWriter, _ *http.Request) {
		provider.write(w, http.StatusOK, map[string]any{"full_name": liveRepo, "id": attestationRepositoryID, "default_branch": "main"})
	})
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, number := range []int{inputPull, joinedPull} {
		branch := fmt.Sprintf("work-%d", number)
		routes.HandleFunc(fmt.Sprintf("GET /repos/%s/pulls/%d", liveRepo, number), func(w http.ResponseWriter, _ *http.Request) {
			repo := map[string]any{"full_name": liveRepo, "id": attestationRepositoryID}
			provider.write(w, http.StatusOK, map[string]any{"number": number, "id": number + 1000, "state": "open", "updated_at": now,
				"head": map[string]any{"ref": branch, "sha": joined, "repo": repo},
				"base": map[string]any{"ref": "main", "sha": base, "repo": repo}})
		})
	}
	github := githubtest.Server(t, githubtest.Spec{Handle: routes.ServeHTTP})
	serverLog := &syncBuffer{}
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: github, log: serverLog})
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(serverLog.String())
		}
	})
	issue := createScratchDispatchIssue(t, board.base, "legion")
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/LEGION", map[string]any{"default_repository": liveRepo}, nil)
	setDispatchStatus(t, board.base, issue, "in_progress")
	db, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(testwait.Context(t)) })
	if _, err := db.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id) values ('LEGION', $1, $2)
		on conflict (project, repo) do update set repository_id = excluded.repository_id`, liveRepo, attestationRepositoryID); err != nil {
		t.Fatal(err)
	}
	for _, number := range []int{inputPull, joinedPull} {
		if _, err := db.Exec(ctx, `insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, title, url,
			 attribution_source, attribution_complete, event_at, checked_at, verified_head_repository,
			 verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id,
			 verified_repository_pull_repository_id, verified_repository_pull_request_id)
			values ($1, $2, $3, $4, 'main', $5, 'open', $6, $7, $8, 'title_body', true, $9, $9, $1, $3, $9, $10, $11, $10, $11)`,
			liveRepo, number, joined, fmt.Sprintf("work-%d", number), base, issue, issue+" work",
			fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number), now, attestationRepositoryID, number+1000); err != nil {
			t.Fatal(err)
		}
	}
	client := typedPlanDispatchClient(t, config.Config{Project: "LEGION", DispatchURL: board.base})
	_, err = client.PutTaskPlan(ctx, issue, uuid.NewString(), dispatch.TaskPlanWrite{Generation: 1, Source: record.PlanSourceDefault,
		Tasks: []dispatch.WorkflowTask{
			{ID: "input", Role: "implementer", Merges: new(false)},
			{ID: "join", Role: "joiner", Attests: []string{"input"}, Merges: new(true), Repository: liveRepo, PullRequest: joinedPull},
			{ID: "follow", Role: "reviewer", Attests: []string{"join"}},
		}})
	if err != nil {
		t.Fatalf("select the plan: %v", err)
	}
	team := uuid.NewString()
	launch := func(task, roleType, rev string, pull int) (string, report.Binding, report.Confirmation, error) {
		t.Helper()
		var grant dispatch.TaskGrant
		var slot dispatch.WorkflowTaskSlot
		testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "a grant for "+task, func() bool {
			slot = typedPlanSlot(t, readTypedPlan(t, client, issue), task)
			if !slot.Ready {
				return false
			}
			var err error
			grant, err = client.TakeTask(ctx, issue, slot.Key, dispatch.TaskTake{TeamRun: team, RequestID: uuid.NewString(),
				ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs})
			if err == nil {
				return true
			}
			requireAttestationRefusal(t, err, http.StatusConflict, "RUN_REPORT_CONFLICT", "saved authority or readiness")
			return false
		})
		slot = typedPlanSlot(t, readTypedPlan(t, client, issue), task)
		session := "session-" + task
		binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), Session: session, AgentKey: session,
			RoleType: roleType, Repository: liveRepo, PullRequest: pull, Revision: rev, ReadinessRevision: slot.ReadinessRevision}
		var confirmed report.Confirmation
		var confirmErr error
		testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "confirmation of "+task, func() bool {
			confirmed, confirmErr = client.ConfirmTaskLaunch(ctx, issue, grant.Attempt, 1, binding)
			var refused *dispatch.Error
			if !errors.As(confirmErr, &refused) || refused.Status != http.StatusConflict || refused.Code != "RUN_REPORT_CONFLICT" {
				return true
			}
			current := typedPlanSlot(t, readTypedPlan(t, client, issue), task)
			if current.Attempt != grant.Attempt || current.ReadinessRevision == binding.ReadinessRevision {
				return true
			}
			t.Logf("retry %s confirmation after readiness changed from %d to %d", task, binding.ReadinessRevision, current.ReadinessRevision)
			binding.ReadinessRevision = current.ReadinessRevision
			return false
		})
		return grant.Attempt, binding, confirmed, confirmErr
	}
	submit := func(run string, binding report.Binding, facts report.Facts) (report.Receipt, error) {
		t.Helper()
		return client.SubmitRunReport(ctx, issue, run, report.Submission{Launch: 1, Session: binding.Session, BindingID: binding.BindingID, Facts: facts})
	}
	inputRun, inputBinding, _, err := launch("input", "implementation", joined, inputPull)
	if err != nil {
		t.Fatalf("confirm input: %v", err)
	}
	if _, err := submit(inputRun, inputBinding, report.Facts{Summary: "Published the input.", Commit: joined, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: inputPull}}); err != nil {
		t.Fatalf("report input: %v", err)
	}
	joinRun, joinBinding, confirmed, err := launch("join", "review", joined, joinedPull)
	if err != nil {
		view := readTypedPlan(t, client, issue)
		t.Fatalf("confirm the join as a review: %v, slot %+v, attempt %+v, pulls %+v",
			err, typedPlanSlot(t, view, "join"), attestationAttempt(t, view, joinRun), view.PullRequests)
	}
	view := readTypedPlan(t, client, issue)
	attempt := attestationAttempt(t, view, joinRun)
	brief, err := renderTaskLaunchBrief(view, attempt, store.SavedTaskLaunch{
		TaskLaunch:      claim.TaskLaunch{Issue: issue, Task: attempt.TaskKey, Attempt: joinRun, Launch: 1},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: team, BindingID: joinBinding.BindingID},
	}, confirmed, taskTextOptions{TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	_, form, starts := strings.Cut(brief, "<<'REPORT'\n")
	body, _, ends := strings.Cut(form, "\nREPORT\n")
	var facts report.Facts
	if err := json.Unmarshal([]byte(body), &facts); !starts || !ends || err != nil || facts.Commit != joined {
		t.Fatalf("want a report form bound to the joined head %s, got %s (%v)", joined, brief, err)
	}
	if facts.PullRequest != nil {
		placed := confirmed.Placement
		facts.PullRequest = &report.ResultPullRequest{Repository: placed.Repository, Number: placed.PullRequest,
			RepositoryID: placed.RepositoryID, PullID: placed.PullID}
	}
	wrong := facts
	wrong.Commit, wrong.PullRequest = base, nil
	_, err = submit(joinRun, joinBinding, wrong)
	requireAttestationRefusal(t, err, http.StatusBadRequest, "RUN_REPORT_INPUT", "the commit bound to this launch")
	t.Log("Dispatch refused the report on a commit other than the one bound to the launch")
	saved, err := submit(joinRun, joinBinding, facts)
	if err != nil || saved.Commit != joined {
		t.Fatalf("submit the join report with the shown fields: %+v, %v", saved, err)
	}
	if facts.PullRequest != nil && (saved.PullRequest == nil || *saved.PullRequest != *facts.PullRequest) {
		t.Fatalf("the accepted report named a different output pull: got %+v, want %+v", saved.PullRequest, facts.PullRequest)
	}
	t.Logf("Dispatch accepted the join report at %s with pull %+v", saved.Commit, saved.PullRequest)
	_, _, next, err := launch("follow", "review", joined, joinedPull)
	if err != nil || next.ReportWriteRoute != report.DurableWriteRoute || next.Placement == nil ||
		next.Placement.Repository != liveRepo || next.Placement.PullRequest != joinedPull || next.Placement.Revision != joined {
		t.Fatalf("confirm the next review of %s#%d at %s after reporting the shown fields: %+v, %v", liveRepo, joinedPull, joined, next, err)
	}
	t.Logf("Dispatch confirmed the next review on %s#%d at %s", next.Placement.Repository, next.Placement.PullRequest, next.Placement.Revision)
}

func TestTaskLaunchBriefNamesTheSelectedHandoff(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	const body = "{\"summary\":\"The original tester report.\"}\n"
	const handoffLine = "Handoff 2ce08798-7bd6-4626-9cc1-30e70533b004 from session ses-original-tester. " +
		"Read it with `dispatch handoff-read --issue LEGION-209 --phase test --version 3`."
	original := report.Receipt{
		ID: "test-receipt", Issue: issue, Run: "test-attempt", Launch: 2, Session: "ses-original-tester",
		HandoffID: "2ce08798-7bd6-4626-9cc1-30e70533b004", HandoffVersion: 3,
		Facts: report.Facts{Summary: "The checks pass.", Body: body},
	}
	for _, tc := range []struct {
		name      string
		receipt   report.Receipt
		reference bool
	}{
		{"retained handoff", original, true},
		{"version unknown", report.Receipt{ID: original.ID, Issue: issue, Run: original.Run, Launch: 2,
			Session: original.Session, HandoffID: original.HandoffID, Facts: original.Facts}, false},
		{"no handoff ID", report.Receipt{ID: original.ID, Issue: issue, Run: original.Run, Launch: 2,
			Session: original.Session, HandoffVersion: 3, Facts: original.Facts}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			attempt := dispatch.WorkflowAttempt{ID: "review-attempt", TaskKey: "default/review",
				Definition: dispatch.WorkflowTask{Role: "reviewer"}, Inputs: []dispatch.WorkflowInput{{Attempt: original.Run, Attests: true}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{{
				ID: original.Run, TaskKey: "default/test", Definition: dispatch.WorkflowTask{Role: "tester"}, Report: &tc.receipt,
			}}}
			got, err := renderTaskLaunchBrief(snapshot, attempt, store.SavedTaskLaunch{},
				report.Confirmation{Placement: &report.Placement{}}, taskTextOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, body) {
				t.Fatalf("the selected report body changed:\n%s", got)
			}
			reference := briefParagraphWith(t, got, "Input report test-receipt (attempt test-attempt, launch 2).", strings.TrimSuffix(body, "\n"))
			if tc.reference {
				if !slices.Contains(strings.Split(reference, "\n"), handoffLine) {
					t.Fatalf("the selected report lacks the exact handoff reference %q:\n%s", handoffLine, reference)
				}
			} else if strings.Contains(reference, "handoff-read") {
				t.Fatalf("the report without a complete handoff reference gained a command:\n%s", reference)
			}
		})
	}
}

func TestTaskLaunchBriefNamesTheBranchOfTheTasksId(t *testing.T) {
	t.Parallel()
	const input = `{
		"issue":"LEGION-209", "project":"LEGION", "open":true,
		"plan":{"version":1,"generation":1,"tasks":[
			{"id":"a","role":"implementer","agent":"brief-worker","model":"saved-model"},
			{"id":"b","role":"implementer","agent":"brief-worker","model":"saved-model"}
		]},
		"attempts":[
			{"id":"a73401a7-e801-46bd-b838-598b80b0cae1","task":"b","task_key":"default/b",
			 "definition":{"id":"b","role":"implementer","agent":"brief-worker","model":"saved-model","repository":"acme/widgets"}}
		]
	}`
	got := deliverTaskBriefForTest(t, input, claim.RoleImplementer)
	for _, want := range []string{
		"Your task's branch is `legion/LEGION-209.b`.",
		"run `\"$(which legion)\" working-copy --branch legion/LEGION-209.b",
		`"branch":"legion/LEGION-209.b"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the brief of task b, which started first, omitted %q:\n%s", want, got)
		}
	}
}

func TestTaskLaunchDeliversTheImmediatelyPrecedingReview(t *testing.T) {
	t.Parallel()
	const input = `{
		"issue":"LEGION-209", "project":"LEGION", "open":true,
		"plan":{"version":2,"tasks":[
			{"id":"audit","block_id":"LEGION-209/plan-md#audit@1","role":"tester","text":"A different role's instructions.","role_prompt":"A different role's prompt."}
		]},
		"attempts":[
			{"id":"a73401a7-e801-46bd-b838-598b80b0cae1","task":"audit","task_key":"LEGION-209/plan-md#audit@1",
			 "previous_attempt":"review-previous",
			 "definition":{"id":"audit","role":"reviewer","agent":"brief-worker","repository":"acme/widgets","text":"Review the bound revision.","guidance":{"docs":"docs/review.md","skills":""},"role_prompt":"Explain what the diff breaks."},
			 "inputs":[{"attempt":"review-work-new","attests":true}]},
			{"id":"review-previous","task":"audit","task_key":"LEGION-209/plan-md#audit@1","previous_attempt":"review-older","definition":{"role":"reviewer"},
			 "report":{"id":"previous-receipt","run":"review-previous","commit":"1111111111111111111111111111111111111111","summary":"Review requested an edge case."}},
			{"id":"review-older","task":"audit","task_key":"LEGION-209/plan-md#audit@1","definition":{"role":"reviewer"},
			 "report":{"id":"older-receipt","run":"review-older","commit":"2222222222222222222222222222222222222222","summary":"This is the older review."}},
			{"id":"review-work-new","task":"work","task_key":"default/work",
			 "report":{"id":"new-work-receipt","run":"review-work-new","launch":2,"commit":"4444444444444444444444444444444444444444","summary":"Implementation ready for another review."}},
			{"id":"review-other","task":"other","task_key":"default/other","definition":{"role":"reviewer"},
			 "report":{"id":"other-receipt","run":"review-other","commit":"3333333333333333333333333333333333333333","summary":"This is a different task's review."}}
		]
	}`
	const reference = "Preceding review report previous-receipt (attempt review-previous) at revision 1111111111111111111111111111111111111111."
	t.Run("repeat review", func(t *testing.T) {
		got := deliverTaskBriefForTest(t, input, claim.RoleReviewer)
		briefParagraphWith(t, got, reference)
		if strings.Contains(got, "/reports/") {
			t.Errorf("review brief names a receipt address that its worker cannot read:\n%s", got)
		}
		briefParagraphWith(t, got, "acme/widgets", "4444444444444444444444444444444444444444")
		briefParagraphWith(t, got, "Input report new-work-receipt (attempt review-work-new, launch 2).", "4444444444444444444444444444444444444444")
		for _, want := range []string{
			"Review the bound revision.", "docs/review.md", "Explain what the diff breaks.",
			"Review requested an edge case.",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("review brief omitted %q:\n%s", want, got)
			}
		}
		for _, excluded := range []string{"older-receipt", "other-receipt", "A different role's instructions.", "A different role's prompt."} {
			if strings.Contains(got, excluded) {
				t.Errorf("review brief included %q:\n%s", excluded, got)
			}
		}
	})
	t.Run("first review", func(t *testing.T) {
		first := strings.Replace(input, `"previous_attempt":"review-previous",`, "", 1)
		first = strings.Replace(first, `"block_id":"LEGION-209/plan-md#audit@1","role":"tester"`,
			`"block_id":"LEGION-209/plan-md#audit@2","role":"reviewer"`, 1)
		got := deliverTaskBriefForTest(t, first, claim.RoleReviewer)
		briefParagraphWith(t, got, "Input report new-work-receipt (attempt review-work-new, launch 2).", "4444444444444444444444444444444444444444")
		if strings.Contains(got, "review-previous") || strings.Contains(got, "1111111111111111111111111111111111111111") {
			t.Errorf("the first review received another attempt's report:\n%s", got)
		}
		if !strings.Contains(got, "Review the bound revision.") || strings.Contains(got, "A different role's instructions.") {
			t.Errorf("the first review received instructions from a different occurrence of the audit task:\n%s", got)
		}
	})
}

func TestRepeatReviewBriefUsesTheConfirmedReceipt(t *testing.T) {
	t.Parallel()
	const prior = "1111111111111111111111111111111111111111"
	const current = "4444444444444444444444444444444444444444"
	const body = "The earlier comparison omitted the cancellation path."
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal([]byte(`{"issue":"LEGION-209","attempts":[
		{"id":"earlier-run","task_key":"default/review","definition":{"role":"reviewer"},
		 "launches":[{"number":1,"placement":{"revision":"`+prior+`"}},{"number":2,"placement":{"revision":"`+current+`"}}],
		 "report":{"id":"different-receipt","run":"earlier-run","commit":"2222222222222222222222222222222222222222","summary":"Stale summary."}}
	]}`), &snapshot); err != nil {
		t.Fatal(err)
	}
	attempt := dispatch.WorkflowAttempt{Previous: "earlier-run", TaskKey: "default/review", Definition: dispatch.WorkflowTask{Role: "reviewer"}}
	for _, tc := range []struct {
		name, previous, command string
		proved                  *bool
		imported                bool
	}{
		{name: "proved ancestor", previous: prior, proved: new(true), command: "run `\"$(which legion)\" review-read diff " + prior + "`"},
		{name: "proved divergence", previous: prior, proved: new(false), command: "Do not pass a preceding revision"},
		{name: "missing ancestry", previous: prior, command: "Do not pass a preceding revision"},
		{name: "earlier report from another pull", command: "Do not pass a preceding revision"},
		{name: "imported report uses its exact launch", imported: true, command: "Do not pass a preceding revision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var text strings.Builder
			commit := prior
			if tc.imported {
				commit = ""
			}
			writePrecedingTaskReview(&text, snapshot, attempt, report.Confirmation{
				ReviewComparison: &report.ReviewComparison{
					Repository: "acme/widgets", RepositoryID: 47, PullRequest: 17,
					State: "proved", Base: prior, Head: current, MergeBase: prior,
					PreviousReceipt: "confirmed-receipt", Previous: tc.previous, PreviousAncestor: tc.proved,
				},
				PrecedingReview: &report.Receipt{Issue: snapshot.Issue, ID: "confirmed-receipt", Run: "earlier-run", Launch: 1,
					Facts: report.Facts{Commit: commit, Summary: "Rework the cancellation path.", Body: body}},
			})
			got := text.String()
			if !strings.Contains(got, "Preceding review report confirmed-receipt (attempt earlier-run, launch 1) at revision "+prior) || strings.Contains(got, "/reports/") ||
				!strings.Contains(got, tc.command) || !strings.Contains(got, body) ||
				strings.Contains(got, "different-receipt") || strings.Contains(got, "Stale summary.") {
				t.Fatalf("the repeat brief must use the confirmed receipt and comparison: %s", got)
			}
		})
	}
}

func briefParagraphWith(t *testing.T, brief string, evidence ...string) string {
	t.Helper()
paragraphs:
	for paragraph := range strings.SplitSeq(brief, "\n\n") {
		for _, value := range evidence {
			if !strings.Contains(paragraph, value) {
				continue paragraphs
			}
		}
		return paragraph
	}
	t.Fatalf("no paragraph in the delivered brief carries the evidence %q together:\n%s", evidence, brief)
	return ""
}

func deliverTaskBriefForTest(t *testing.T, input string, role claim.Role) string {
	t.Helper()
	ctx := t.Context()
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal([]byte(input), &snapshot); err != nil {
		t.Fatal(err)
	}
	attempt := &snapshot.Attempts[0]
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.Specs = reuseModelSpecs{specs{models: []string{attempt.Definition.Model}}}
	_, err := st.OpenTreeLifecycle(ctx, rig.project, snapshot.Issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, snapshot.Issue, attempt.TaskKey, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt.ID); err != nil {
		t.Fatal(err)
	}
	attempt.TeamRun = take.TeamRun
	slot := dispatch.WorkflowTaskSlot{ID: attempt.Task, Key: attempt.TaskKey, TeamRun: take.TeamRun, Attempt: attempt.ID, ReadinessRevision: 6, LaunchReady: true}
	worker, err := claim.AgentToken(rig.project, snapshot.Issue, "brief-worker")
	if err != nil {
		t.Fatal(err)
	}
	workerClaim := supervise.Claim{Token: worker, Project: rig.project, Issue: snapshot.Issue, Tree: snapshot.Issue,
		Role: role, State: supervise.StateQueued}
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, workerClaim)
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	rig.conns.Register(worker, conn)
	placement := report.Placement{Workspace: "issue", PlaceKey: snapshot.Issue, Repository: attempt.Definition.Repository}
	previous := dispatch.WorkflowTask{ID: "previous", Role: string(role), Agent: "brief-worker", Model: attempt.Definition.Model, Repository: placement.Repository}
	initial := withTaskLaunch(ctx, taskLaunchSpec{Definition: previous, Placement: placement})
	if err := machine.Handle(initial, supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	rig.sayReady(worker, machine)
	snapshot.Attempts = append(snapshot.Attempts, recordReadyTaskLaunch(t, st, machine.Claim(), previous, &placement))
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: slot.ReadinessRevision}
	workflow := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: rig.sup}}
	if err := workflow.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the bound task brief to reach the worker", machine.Wait)
	confirmations := 1
	if role == claim.RoleReviewer {
		earlier := conn
		conn = fake.NewConn()
		rig.conns.Register(worker, conn)
		rig.sayReady(worker, machine)
		if err := workflow.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the bound task brief to reach the worker's next process", machine.Wait)
		if got := len(earlier.Prompts()); got != 0 {
			t.Fatalf("the process from before the review got %d prompts, want none", got)
		}
		confirmations = 3
	}
	prompts := conn.Prompts()
	if len(prompts) != 1 || client.confirmations != confirmations {
		t.Fatalf("worker got %d prompts and Dispatch confirmed its launch %d times, want 1 and %d", len(prompts), client.confirmations, confirmations)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	if err != nil || !found || launch.BindingID == "" || prompts[0].DeliveryID != launch.BindingID {
		t.Fatalf("delivery %s does not match the recorded launch %+v, found %v, err %v", prompts[0].DeliveryID, launch, found, err)
	}
	_, encoded, found := strings.Cut(prompts[0].Message, "\n\nTask report identity: ")
	var identity struct {
		Run       string `json:"run"`
		Launch    uint64 `json:"launch"`
		BindingID string `json:"binding_id"`
	}
	if err := json.Unmarshal([]byte(encoded), &identity); !found || err != nil || identity.Run != attempt.ID || identity.Launch != launch.Launch || identity.BindingID != launch.BindingID {
		t.Fatalf("worker report identity %q did not bind the actual launch %+v: %v", encoded, launch, err)
	}
	return prompts[0].Message
}

func TestTaskLaunchBriefNamesTheRepositoryOfARequiredResult(t *testing.T) {
	t.Parallel()
	const revision = "0123456789abcdef0123456789abcdef01234567"
	attempt := dispatch.WorkflowAttempt{ID: "a1", TaskKey: "default/use", Definition: dispatch.WorkflowTask{Role: "implementer",
		DependencyInputs: []dispatch.WorkflowDependencyInput{{Issue: "LEGION-100", TaskKey: "default/build", Repository: "acme/contributor", Revision: revision}}}}
	brief, err := renderTaskLaunchBrief(dispatch.WorkflowSnapshot{Issue: "LEGION-209"}, attempt,
		store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: "LEGION-209", Task: "use", Attempt: "a1", Launch: 1}},
		report.Confirmation{Placement: &report.Placement{Repository: "acme/widgets", Revision: strings.Repeat("b", 40)}}, taskTextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "\n\nRequired result from LEGION-100 (default/build) in acme/contributor at " + revision + "."; !strings.Contains(brief, want) {
		t.Fatalf("the brief of a consumer in acme/widgets omits %q, the repository of its required result:\n%s", want, brief)
	}
}
