package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
			 "definition":{"id":"build","role":"implementer","agent":"brief-worker","model":"saved-model","text":"Old task wording.","role_prompt":"Old same-role prompt.","repository":"acme/widgets","pull_request":17,
			 "dependency_inputs":[{"issue":"LEGION-210","task_key":"default/work","repository":"acme/widgets","revision":"3333333333333333333333333333333333333333","evidence":"42017"}]},
			 "inputs":[{"attempt":"input"}],"findings":["review-finding","test-finding","missing-finding","review-finding"]},
			{"id":"input","task":"prepare","task_key":"default/prepare","report":{"id":"input-report","run":"input","commit":"0123456789abcdef0123456789abcdef01234567","summary":"Prepared the exact input."}},
			{"id":"review","task":"review","task_key":"default/review","report":{"id":"review-finding","run":"review","commit":"1111111111111111111111111111111111111111","summary":"Review found an early retry.","body":"The caller retries before observing cancellation."}},
			{"id":"test","task":"test","task_key":"default/test","report":{"id":"test-finding","run":"test","commit":"1111111111111111111111111111111111111111","summary":"Test found a dropped timeout.","body":"The second timeout disappears."}},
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
		"/api/v2/issues/LEGION-209/runs/review/reports/review-finding",
		"/api/v2/issues/LEGION-209/runs/test/reports/test-finding",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("worker brief omitted %q:\n%s", want, got)
		}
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
	briefParagraphWith(t, got, "Dependency LEGION-210 task default/work in acme/widgets",
		"at revision 3333333333333333333333333333333333333333.")
	if strings.Contains(got, "/events?ids=42017") {
		t.Errorf("worker brief linked to a task evidence event without an owning issue:\n%s", got)
	}
	if strings.Contains(got, "/reports/missing-finding") {
		t.Fatalf("worker brief supplied a link for a report outside its snapshot:\n%s", got)
	}
	if gotCount := strings.Count(got, "Review found an early retry."); gotCount != 1 {
		t.Errorf("worker saw the named review %d times, want once:\n%s", gotCount, got)
	}
}

func TestTheOwnersAcceptanceAfterAMergeDuringTheWaitTellsTheLaterText(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const oldText = "Accept only the original rollback procedure."
	const newText = "Check the revised rollback procedure against the child delivery."
	const repository = "acme/widgets"

	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	parent := createScratchDispatchIssue(t, board.base, "legion")
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/LEGION",
		map[string]string{"default_repository": repository}, nil)
	child := createBlockersIssue(t, board.base, "LEGION", "Child delivery for acceptance", parent, nil)
	setDispatchStatus(t, board.base, parent, "in_progress")
	setDispatchStatus(t, board.base, child, "in_progress")
	client := typedPlanDispatchClient(t, config.Config{Project: "LEGION", DispatchURL: board.base})
	if snapshot := readTypedPlan(t, client, parent); snapshot.Repository == nil || *snapshot.Repository != repository {
		t.Fatalf("parent %s repository = %v, want %s", parent, snapshot.Repository, repository)
	}

	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Accept child delivery', 'admitted', 1, 'in_progress', 'A', 1)`, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, parent); err != nil {
		t.Fatal(err)
	}
	st := openOutboxStore(t, pool)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	lifecycle, err := st.OpenTreeLifecycle(ctx, rig.project, parent, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := claim.NewToken(rig.project, parent, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: owner, Project: rig.project,
		Issue: parent, Tree: parent, TreeEpoch: lifecycle.Epoch, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	rig.conns.Register(owner, conn)
	rig.rt.ScriptPodRepository(owner, repository)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	rig.sayReady(owner, machine)
	if working := machine.Claim().WorkingRepository; working == nil || working.StringOrEmpty() != repository {
		t.Fatalf("owner %s working repository = %v, want %s", owner, working, repository)
	}
	ownerSession := machine.Claim().Session
	if err := client.PutRoleHolders(ctx, parent, []dispatch.RoleHolder{{Role: "architect", Session: ownerSession, Claim: string(owner)}}); err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{pool: pool, bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: rig.project,
		records: record.NewStore(), outbox: &outbox{supervisor: rig.sup}, log: quietLogger(), now: time.Now}

	childNeed := dispatch.DocumentRef(parent, false, "plan-md") + "#b-delegated"
	markdown := fmt.Sprintf(`:::plan_task{#delegated role="implementer" issue="dispatch://%s"}
Use the work delivered by the original child.
:::

:::plan_task{#accept role="acceptance" agent="owner" needs="%s"}
%s
:::
`, child, childNeed, oldText)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues/"+parent+"/artifacts",
		map[string]string{"name": "plan.md", "content": markdown}, &uploaded)
	planID := uuid.NewString()
	selectPlan := func(version int) {
		t.Helper()
		if _, err := client.PutTaskPlan(ctx, parent, planID, dispatch.TaskPlanWrite{
			Generation: 1, Source: "owner", Group: "owner",
			PlanDocument: &dispatch.PlanDocument{ArtifactID: uploaded.Artifact.ID, Version: version},
			Tasks: []dispatch.WorkflowTask{
				{ID: "delegated", Role: "implementer", ChildIssue: child, Needs: []string{}, Merges: new(false)},
				{ID: "accept", Role: "acceptance", Agent: "owner", Needs: []string{childNeed}},
			},
		}); err != nil {
			t.Fatalf("select acceptance plan version %d: %v", version, err)
		}
	}
	pass := func(snapshot dispatch.WorkflowSnapshot) {
		t.Helper()
		if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
			t.Fatalf("reconcile the acceptance task: %v", err)
		}
		testwait.Returns(t, "the owner's machine to finish the pass", machine.Wait)
	}
	starts := func() int { return len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")) }
	initialStarts := starts()
	requireHeld := func(version int, text string) {
		t.Helper()
		snapshot := readTypedPlan(t, client, parent)
		if snapshot.Plan == nil || snapshot.Plan.Version == nil || *snapshot.Plan.Version != version ||
			!slices.ContainsFunc(snapshot.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
				return task.ID == "accept" && task.Role == "acceptance" && task.Agent == "owner" && strings.TrimSpace(task.Text) == text
			}) {
			t.Fatalf("expected acceptance version %d with %q: %+v", version, text, snapshot.Plan)
		}
		delegated := typedPlanSlot(t, snapshot, "delegated")
		if delegated.Child == nil || delegated.Child.Issue != child || !delegated.Child.Open {
			t.Fatalf("expected the open original child %s: %+v", child, delegated.Child)
		}
		pass(snapshot)
		slot := typedPlanSlot(t, readTypedPlan(t, client, parent), "accept")
		if slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(conn.Prompts()) != 0 || starts() != initialStarts {
			t.Fatalf("version %d took or started acceptance while %s was open: %+v, prompts=%d, starts=%d",
				version, child, slot, len(conn.Prompts()), starts()-initialStarts)
		}
	}

	selectPlan(1)
	requireHeld(1, oldText)
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "replace", "find": oldText, "with": newText}}}, nil)
	selectPlan(2)
	requireHeld(2, newText)

	closeChild := func() (dispatch.CloseRecord, error) {
		t.Helper()
		view := readTypedPlan(t, client, child)
		return client.RequestClose(ctx, child, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: view.Revision})
	}
	var refused *dispatch.Error
	if _, err := closeChild(); !errors.As(err, &refused) || refused.Code != "CLOSE_DELIVERY_MISSING" {
		t.Fatalf("the child closed without its merge: %v", err)
	}
	recordScratchProtectedMerge(t, board.database, child)
	merged := readTypedPlan(t, client, child)
	if !merged.Open || !slices.ContainsFunc(merged.PullRequests, func(pull dispatch.WorkflowPull) bool {
		return pull.Repository == "acme/widgets" && pull.Number == 42 && pull.State == "merged" &&
			pull.Base == "main" && pull.Protected && pull.Merge == strings.Repeat("b", 40)
	}) {
		t.Fatalf("the protected merge of acme/widgets#42 must be attributed to the still-open child %s: %+v", child, merged.PullRequests)
	}
	requireHeld(2, newText)
	if closed, err := closeChild(); err != nil || closed.Issue != child || closed.Outcome != "closed" {
		t.Fatalf("verify close of the merged child: %+v, %v", closed, err)
	}
	closed := readTypedPlan(t, client, child)
	if closed.Open || closed.Status != "done" || closed.People == nil || closed.People.Status.Changed == nil ||
		closed.People.Status.Changed.EventID <= 0 {
		t.Fatalf("the child has no verified close event: %+v", closed.People)
	}
	evidence := strconv.FormatInt(closed.People.Status.Changed.EventID, 10)
	ready := readTypedPlan(t, client, parent)
	slot := typedPlanSlot(t, ready, "accept")
	wantInput := dispatch.WorkflowDependencyInput{Issue: child, Evidence: evidence}
	if !slot.Ready || slot.Attempt != "" || !slices.Equal(slot.DependencyInputs, []dispatch.WorkflowDependencyInput{wantInput}) {
		t.Fatalf("verified close did not release acceptance with %s's exact result %s: %+v", child, evidence, slot)
	}
	pass(ready)

	taken := readTypedPlan(t, client, parent)
	slot = typedPlanSlot(t, taken, "accept")
	attemptIndex := slices.IndexFunc(taken.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.ID == slot.Attempt })
	if !slot.LaunchReady || slot.Attempt == "" || attemptIndex < 0 {
		t.Fatalf("the daemon did not take the ready acceptance: %+v", slot)
	}
	attempt := &taken.Attempts[attemptIndex]
	if !slices.Equal(attempt.Definition.DependencyInputs, []dispatch.WorkflowDependencyInput{wantInput}) {
		t.Fatalf("the taken attempt lost the child's verified close: %+v", attempt.Definition.DependencyInputs)
	}
	attempt.Definition.Text = oldText
	pass(taken)

	launch, found, err := st.LatestTaskLaunch(ctx, parent, slot.Key, slot.Attempt)
	delivered := conn.Prompts()
	if err != nil || !found || launch.Claim != owner || launch.Session != ownerSession || launch.ProcessGeneration == 0 ||
		len(delivered) != 1 || delivered[0].DeliveryID != launch.BindingID || starts() != initialStarts {
		t.Fatalf("acceptance must start once in the designated owner %s/%s: launch=%+v, found=%t, err=%v, prompts=%d, new processes=%d",
			owner, ownerSession, launch, found, err, len(delivered), starts()-initialStarts)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: owner, DeliveryID: launch.BindingID}); err != nil {
		t.Fatal(err)
	}
	if c := machine.Claim(); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ID != launch.BindingID || c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the owner did not begin the bound acceptance turn: %s, pending=%+v", c.State, c.Pending)
	}
	brief := delivered[0].Message
	if !strings.Contains(brief, " of "+parent+" as acceptance.") || strings.Contains(brief, oldText) {
		t.Fatalf("the owner received the wrong acceptance brief:\n%s", brief)
	}
	editedAt := strings.Index(brief, newText)
	if editedAt < 0 {
		t.Fatalf("the acceptance brief omitted edited instructions %q:\n%s", newText, brief)
	}
	briefParagraphWith(t, brief[editedAt+len(newText):], "Dependency "+child+".", "/api/v1/issues/"+child+"/events?ids="+evidence+")")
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
	const reference = "/api/v2/issues/LEGION-209/runs/review-previous/reports/previous-receipt"
	t.Run("repeat review", func(t *testing.T) {
		got := deliverTaskBriefForTest(t, input, claim.RoleReviewer)
		briefParagraphWith(t, got, reference, "1111111111111111111111111111111111111111")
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
		{name: "proved ancestor", previous: prior, proved: new(true), command: "run `legion review-read diff " + prior + "`"},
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
			if !strings.Contains(got, "/runs/earlier-run/reports/confirmed-receipt at revision "+prior) ||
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
	lifecycle, err := st.OpenTreeLifecycle(ctx, rig.project, snapshot.Issue, treelifecycle.AuthorityWorkflow)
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
		TreeEpoch: lifecycle.Epoch, Role: role, State: supervise.StateQueued}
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
	prompts := conn.Prompts()
	if len(prompts) != 1 || client.confirmations != 1 {
		t.Fatalf("worker got %d prompts and Dispatch confirmed %d launches, want one of each", len(prompts), client.confirmations)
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
