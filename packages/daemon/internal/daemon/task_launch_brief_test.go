package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
			 "definition":{"id":"build","role":"implementer","agent":"brief-worker","model":"saved-model","text":"Old task wording.","role_prompt":"Old same-role prompt.","repository":"acme/widgets","pull_request":17},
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
	got := deliverTaskBriefForTest(t, input, claim.RoleImplementer, false)
	for _, want := range []string{
		"Repair the retry loop.\n\nRetain the timeout paragraph.", "skill://test-driven-development", "docs/retry.md",
		"Preserve caller-visible outcomes.", "acme/widgets#17", "2222222222222222222222222222222222222222",
		"0123456789abcdef0123456789abcdef01234567", "Prepared the exact input.",
		"review-finding", "The caller retries before observing cancellation.", "The second timeout disappears.", "missing-finding",
		"/api/v2/issues/LEGION-209/runs/review/reports/review-finding",
		"/api/v2/issues/LEGION-209/runs/test/reports/test-finding",
		"CI check retry-ci failed in acme/widgets at revision 1111111111111111111111111111111111111111 on job retry-matrix (linux).\n[Job log](https://github.com/acme/widgets/actions/runs/304/job/519)",
		"CI check timeout-ci failed in acme/widgets at revision 1111111111111111111111111111111111111111.\n[Job log](https://github.com/acme/widgets/actions/runs/304/job/520)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("worker brief omitted %q:\n%s", want, got)
		}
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
			 "report":{"id":"new-work-receipt","run":"review-work-new","commit":"4444444444444444444444444444444444444444","summary":"Implementation ready for another review."}},
			{"id":"review-other","task":"other","task_key":"default/other","definition":{"role":"reviewer"},
			 "report":{"id":"other-receipt","run":"review-other","commit":"3333333333333333333333333333333333333333","summary":"This is a different task's review."}}
		]
	}`
	const reference = "/api/v2/issues/LEGION-209/runs/review-previous/reports/previous-receipt"
	t.Run("repeat review", func(t *testing.T) {
		got := deliverTaskBriefForTest(t, input, claim.RoleReviewer, false)
		for _, want := range []string{
			reference + " at revision 1111111111111111111111111111111111111111.",
			"Use acme/widgets at revision 4444444444444444444444444444444444444444.",
			"Review the bound revision.", "docs/review.md", "Explain what the diff breaks.",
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
		got := deliverTaskBriefForTest(t, first, claim.RoleReviewer, false)
		if strings.Contains(got, "review-previous") || strings.Contains(got, "1111111111111111111111111111111111111111") {
			t.Errorf("the first review received another attempt's report:\n%s", got)
		}
		if !strings.Contains(got, "Review the bound revision.") || strings.Contains(got, "A different role's instructions.") {
			t.Errorf("the first review received instructions from a different occurrence of the audit task:\n%s", got)
		}
	})
	t.Run("older Dispatch reconfirms the same binding", func(t *testing.T) {
		if got := deliverTaskBriefForTest(t, input, claim.RoleReviewer, true); !strings.Contains(got, reference) {
			t.Fatalf("older Dispatch did not deliver the same review: %s", got)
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

func deliverTaskBriefForTest(t *testing.T, input string, role claim.Role, firstResponseHasComparison bool) string {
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
	rig.sup.deps.Specs = briefLaunchSpecs{reuseModelSpecs{specs{models: []string{attempt.Definition.Model}}}}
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
	client := &briefLaunchConfirmations{
		taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: slot.ReadinessRevision},
		firstResponseHasComparison: firstResponseHasComparison,
	}
	workflow := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: rig.sup}}
	if err := workflow.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	started := rig.rt.CallsOf("Spawn")
	if len(started) != 1 || len(conn.Prompts()) != 0 || client.placement == nil || client.confirmations != 2 {
		t.Fatalf("before registering the selected worker: starts=%d prompts=%d confirmations=%d placement=%+v",
			len(started), len(conn.Prompts()), client.confirmations, client.placement)
	}
	attempt.Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: client.placement}}
	rig.sayReady(worker, machine)
	if err := workflow.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the bound task brief to reach the worker", machine.Wait)
	prompts := conn.Prompts()
	if len(prompts) != 1 || client.confirmations != 3 {
		t.Fatalf("worker got %d prompts and Dispatch saw %d confirmations of the same launch, want one prompt and three confirmations", len(prompts), client.confirmations)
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

type briefLaunchSpecs struct{ reuseModelSpecs }

func (s briefLaunchSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.reuseModelSpecs.SpawnSpec(ctx, c)
	if err != nil {
		return spec, err
	}
	launch, _ := taskLaunchFrom(ctx)
	spec.Repository, err = ghrepo.Parse("brief fixture placement", launch.Placement.Repository)
	return spec, err
}

type briefLaunchConfirmations struct {
	taskConfirmationTestClient
	placement                  *report.Placement
	bindingID                  string
	firstResponseHasComparison bool
}

func (c *briefLaunchConfirmations) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, b report.Binding) (report.Confirmation, error) {
	result, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, b)
	if err != nil {
		return result, err
	}
	if c.placement == nil {
		c.placement, c.bindingID = result.Placement, b.BindingID
		if c.firstResponseHasComparison {
			result.ReviewComparison = &report.ReviewComparison{Repository: result.Placement.Repository,
				PullRequest: result.Placement.PullRequest, Head: result.Placement.Revision, State: "unavailable"}
		}
	} else if *result.Placement != *c.placement || b.BindingID != c.bindingID {
		return report.Confirmation{}, &dispatch.Error{Status: 409}
	}
	return result, nil
}
