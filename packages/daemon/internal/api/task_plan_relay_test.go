package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func TestRegisterTaskPlanRelaysTheRedeemedArchitectSession(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const attempt = "86e7a510-52ae-4016-aef3-9779bbbf02b6"
	const blockID = "54471dd0-900d-47c9-8d1b-ce4b9233a9cc"
	type write struct {
		ArchitectSession string                  `json:"architect_session"`
		PlanAttempt      string                  `json:"plan_attempt"`
		Actor            struct{ ID string }     `json:"actor"`
		Tasks            []dispatch.WorkflowTask `json:"tasks"`
	}
	writes := make(chan write, 1)
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if r.URL.Path != "/api/v2/issues/"+issue+"/workflow" {
				t.Errorf("unexpected snapshot path %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
				Issue: issue, Project: "LEGION", Open: true,
				Plan:     &dispatch.WorkflowPlan{ID: "authored", Generation: 1, Group: "owner"},
				PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: attempt},
				Attempts: []dispatch.WorkflowAttempt{{ID: attempt, Task: "@plan", TaskKey: "@plan", Current: true, TeamIssue: issue}},
			})
		case http.MethodPut:
			if r.URL.Path != "/api/v2/issues/"+issue+"/plans/authored" {
				t.Errorf("unexpected plan path %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			var got write
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("decode the plan relay: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			writes <- got
			id, version := planDoc, 1
			_ = json.NewEncoder(w).Encode(dispatch.WorkflowPlan{ID: "authored", Generation: 1, ArtifactID: &id, Version: &version})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(board.Close)
	client := dispatch.New(board.URL, DaemonAPIVersion(), board.Client().Transport)
	h, _, documents := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.Dispatch = taskPlanRelayFixture{Client: opts.Dispatch, TaskPlanClient: client}
	})
	seedTree(t, h, issue)
	documents.documents = map[string]string{planDoc: issue}
	documents.approvals = map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 1}}
	documents.plans = map[string]dispatch.DocumentVersion{}
	documents.givePlan(planDoc, 1, dispatch.DocumentBlock{
		ID: "work", BlockID: blockID, Type: plan.TaskBlockType, Text: "Do the work.",
		Attributes: map[string]string{"role": "implementer"},
	})
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	if result := registerPlan(h, architect.grant(t), issue, planDoc, 1); result.Code != http.StatusOK {
		t.Fatalf("register the authored plan: HTTP %d %s", result.Code, result.Body)
	}
	select {
	case got := <-writes:
		if got.ArchitectSession != architect.session || got.PlanAttempt != attempt || got.Actor.ID != dispatch.DaemonSession(issue) {
			t.Fatalf("Dispatch received session %q, attempt %q and actor %q, want redeemed session %q, attempt %s and daemon actor", got.ArchitectSession, got.PlanAttempt, got.Actor.ID, architect.session, attempt)
		}
		if len(got.Tasks) != 1 || got.Tasks[0].ID != "work" || got.Tasks[0].BlockID != blockID {
			t.Fatalf("Dispatch received tasks %+v, want work at selected document block %s", got.Tasks, blockID)
		}
	default:
		t.Fatal("registration answered without sending the claimed plan to Dispatch")
	}
}

func TestRegisterPlanRelaysTypedTasksWithoutReadingTheDocument(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	h, documents, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
		issue: {Issue: issue, Project: "LEGION", Open: true, Plan: &dispatch.WorkflowPlan{ID: selected, Generation: 1, Group: "owner"}},
	}, "")
	seedTree(t, h, issue)
	documents.documents[planDoc] = issue
	documents.approvals[planDoc] = dispatch.Approval{LatestVersion: 1}
	documents.givePlan(planDoc, 1, dispatch.DocumentBlock{
		ID: "from-document", BlockID: "54471dd0-900d-47c9-8d1b-ce4b9233a9cc",
		Type: plan.TaskBlockType, Text: "Read from the document.",
		Attributes: map[string]string{"role": "implementer"},
	})
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	documents.reads = nil

	answer := h.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": grant, "issue": issue, "artifactId": planDoc, "version": 1,
		"tasks": []map[string]any{{"id": "from-request", "role": "implementer", "needs": []string{}}},
	}, nil)
	if answer.Code != http.StatusOK {
		t.Fatalf("register typed tasks: HTTP %d %s", answer.Code, answer.Body)
	}
	got := requireTaskPlanWrite(t, writes)
	if len(got.Tasks) != 1 || got.Tasks[0].ID != "from-request" {
		t.Errorf("Dispatch received tasks %+v, want the one task from the request", got.Tasks)
	}
	if got.PlanDocument == nil || got.ArtifactID != planDoc || got.Version != 1 {
		t.Errorf("Dispatch received document reference %+v, want version 1 of %s", got.PlanDocument, planDoc)
	}
	for _, read := range documents.reads {
		if strings.HasPrefix(read, "plan:") || strings.HasPrefix(read, "approval:") {
			t.Errorf("typed registration read a Dispatch document: %s", read)
		}
	}
}

func TestRegisterTypedPlanRejectsInvalidTaskListsWithoutReadingDocuments(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	h, documents, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
		issue: {Issue: issue, Project: "LEGION", Open: true, Plan: &dispatch.WorkflowPlan{ID: "authored", Generation: 1, Group: "owner"}},
	}, "")
	seedTree(t, h, issue)
	documents.documents[planDoc] = issue
	documents.approvals[planDoc] = dispatch.Approval{LatestVersion: 1}
	documents.givePlan(planDoc, 1, dispatch.DocumentBlock{
		ID: "build", BlockID: "54471dd0-900d-47c9-8d1b-ce4b9233a9cc", Type: plan.TaskBlockType,
		Attributes: map[string]string{"role": "implementer"}, Text: "Build the widget.",
	})
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	for _, tc := range []struct {
		name  string
		tasks any
	}{
		{name: "null task list", tasks: nil},
		{name: "omitted needs", tasks: []map[string]any{{"id": "build", "role": "implementer"}}},
		{name: "null needs", tasks: []map[string]any{{"id": "build", "role": "implementer", "needs": nil}}},
		{name: "forged type", tasks: []map[string]any{{"id": "build", "role": "implementer", "needs": []string{}, "type": "testing"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			documents.reads = nil
			answer := h.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
				"grantId": grant, "issue": issue, "artifactId": planDoc, "version": 1, "tasks": tc.tasks,
			}, nil)
			if answer.Code != http.StatusBadRequest {
				t.Errorf("invalid typed tasks: HTTP %d %s, want 400", answer.Code, answer.Body)
			}
			if len(documents.reads) != 0 {
				t.Errorf("invalid typed tasks read Dispatch documents: %v", documents.reads)
			}
			requireNoTaskPlanWrite(t, writes)
		})
	}
}

func TestRegisterTypedPlanRelaysCustodyAndReturnedAttempts(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const attempt = "86e7a510-52ae-4016-aef3-9779bbbf02b6"
	const buildAttempt = "55cea32a-070d-41a6-9ec3-293c7096e8b9"
	const reviewAttempt = "0999b383-4477-43f0-afcb-7456e6fc9a11"
	h, _, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
		issue: {
			Issue: issue, Project: testDispatchProject, Open: true,
			Plan:     &dispatch.WorkflowPlan{ID: "authored", Generation: 1, Group: "owner"},
			PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: attempt},
			Attempts: []dispatch.WorkflowAttempt{{ID: attempt, Task: "@plan", TaskKey: "@plan", Current: true, TeamIssue: issue}},
		},
	}, "",
		dispatch.PlanAttemptSummary{Task: "build", TaskKey: "build-slot", Attempt: buildAttempt, State: "running"},
		dispatch.PlanAttemptSummary{Task: "review", TaskKey: "review-slot", Attempt: reviewAttempt, State: "waiting"},
	)
	seedTree(t, h, issue)
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	answer := h.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": architect.grant(t), "issue": issue, "artifactId": planDoc, "version": 1,
		"tasks": []map[string]any{
			{"id": "build", "role": "implementer", "needs": []string{}},
			{"id": "review", "role": "reviewer", "model": "sonnet", "needs": []string{"build"}, "attests": []string{"build"}},
		},
	}, nil)
	if answer.Code != http.StatusOK {
		t.Fatalf("register typed work: HTTP %d %s", answer.Code, answer.Body)
	}
	got := requireTaskPlanWrite(t, writes)
	if got.PlanAttempt != attempt || got.ArchitectSession != architect.session || got.Actor.ID != dispatch.DaemonSession(testDispatchProject) {
		t.Errorf("typed write has attempt %q, session %q and actor %q", got.PlanAttempt, got.ArchitectSession, got.Actor.ID)
	}
	if len(got.Tasks) != 2 || got.Tasks[1].Role != "reviewer" || got.Tasks[1].Model != "sonnet" {
		t.Errorf("typed write lost the explicit review role or model: %+v", got.Tasks)
	}
	var receipt PlanRegisterResponse
	decodeInto(t, answer, &receipt)
	want := []RegisteredAttempt{
		{Task: "build", TaskKey: "build-slot", Attempt: buildAttempt, State: "running"},
		{Task: "review", TaskKey: "review-slot", Attempt: reviewAttempt, State: "waiting"},
	}
	if !slices.Equal(receipt.Plan.Attempts, want) {
		t.Errorf("attempts = %+v, want %+v", receipt.Plan.Attempts, want)
	}
}

func TestRegisterTaskPlanRelaysDocumentReferences(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	h, documents, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
		issue: {Issue: issue, Project: "LEGION", Open: true, Plan: &dispatch.WorkflowPlan{ID: selected, Generation: 1, Group: "owner"}},
	}, "")
	seedTree(t, h, issue, "LEGION-209")
	documents.documents[planDoc] = issue
	documents.approvals[planDoc] = dispatch.Approval{LatestVersion: 4}
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	for i, tc := range []struct {
		name, attribute, value string
		needs                  []string
		child                  string
		refuse                 bool
	}{
		{
			name: "qualified task and whole issue", attribute: "needs",
			value: "prepare dispatch://OTHER-27/artifact/plan-md#b-build@v2 dispatch://WAIT-19",
			needs: []string{"prepare", "dispatch://OTHER-27/artifact/plan-md#b-build@v2", "dispatch://WAIT-19"},
		},
		{name: "child issue key", attribute: "issue", value: "dispatch://LEGION-209", child: "LEGION-209"},
		{name: "unresolved local prerequisite", attribute: "needs", value: "missing", refuse: true},
		{name: "missing parent block", attribute: "parent", value: "dispatch://LEGION-208/spec#b-missing", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version := i + 1
			documents.givePlan(planDoc, version,
				dispatch.DocumentBlock{
					ID: "prepare", BlockID: "7fd36a4a-2b4e-4cb0-910e-70f4d0820fd6", Type: plan.TaskBlockType,
					Text: "Prepare the input.", Attributes: map[string]string{"role": "implementer"},
				},
				dispatch.DocumentBlock{
					ID: "work", BlockID: "54471dd0-900d-47c9-8d1b-ce4b9233a9cc", Type: plan.TaskBlockType,
					Text: "Do the work.", Attributes: map[string]string{"role": "implementer", tc.attribute: tc.value},
				},
			)
			answer := registerPlan(h, grant, issue, planDoc, version)
			if tc.refuse {
				requireTaskPlanRefusal(t, answer)
				requireNoTaskPlanWrite(t, writes)
				return
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("register the authored plan: HTTP %d %s", answer.Code, answer.Body)
			}
			got := requireTaskPlanWrite(t, writes)
			if len(got.Tasks) != 2 || got.Tasks[1].ID != "work" {
				t.Fatalf("Dispatch got %+v, want prepare and work", got.Tasks)
			}
			task := got.Tasks[1]
			if !slices.Equal(task.Needs, tc.needs) || task.ChildIssue != tc.child {
				t.Fatalf("Dispatch got needs %q and child %q, want needs %q and child %q", task.Needs, task.ChildIssue, tc.needs, tc.child)
			}
		})
	}
}

func TestRegisterTaskPlanOnOriginalIssueRequiresHeldOutsidePlan(t *testing.T) {
	t.Parallel()
	const team = "LEGION-208"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	const attempt = "86e7a510-52ae-4016-aef3-9779bbbf02b6"
	const teamRun = "03ca1101-5964-4b87-8973-9393106aea81"
	const losesCustody = "ORIG-8"
	const positional = "ORIG-9"
	closed := time.Now()
	cases := []struct {
		name, issue, project string
		change               func(*dispatch.WorkflowSnapshot)
		planID               string
		generation           uint64
		group                string
		status               int
		code                 string
	}{
		{name: "selected foreign source", issue: "ORIG-1", project: "ORIG", planID: selected, generation: 7, group: "owner-alone", status: http.StatusOK},
		{
			name: "unplanned foreign source", issue: "ORIG-2", project: "ORIG",
			change: func(s *dispatch.WorkflowSnapshot) { s.Plan = nil },
			planID: "31e9a977-34f4-515e-94da-326764a3c9eb", generation: 1, group: "owner", status: http.StatusOK,
		},
		{
			name: "unheld", issue: "ORIG-3", project: "ORIG",
			change: func(s *dispatch.WorkflowSnapshot) { s.PlanTask.Attempt, s.PlanTask.TeamRun, s.Attempts = "", "", nil },
			status: http.StatusForbidden, code: "ISSUE_OUTSIDE_TREE",
		},
		{
			name: "stale attempt", issue: "ORIG-4", project: "ORIG",
			change: func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Current = false },
			status: http.StatusForbidden, code: "ISSUE_OUTSIDE_TREE",
		},
		{
			name: "closing custody", issue: "ORIG-5", project: "ORIG",
			change: func(s *dispatch.WorkflowSnapshot) { s.PlanTask.ClosedAt = &closed },
			status: http.StatusForbidden, code: "ISSUE_OUTSIDE_TREE",
		},
		{
			name: "different team issue", issue: "ORIG-6", project: "ORIG",
			change: func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].TeamIssue = "LEGION-209" },
			status: http.StatusForbidden, code: "ISSUE_OUTSIDE_TREE",
		},
		{
			name: "different team project", issue: "ORIG-7", project: "ORIG",
			change: func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].TeamProject = "OTHER" },
			status: http.StatusForbidden, code: "ISSUE_OUTSIDE_TREE",
		},
		{
			name: "Dispatch refuses custody that changed after the read", issue: losesCustody, project: "ORIG",
			planID: selected, generation: 7, group: "owner-alone", status: http.StatusConflict, code: "PLAN_REFUSED",
		},
		{
			name: "outside custody cannot use the positional reader", issue: positional, project: "ORIG",
			change: func(s *dispatch.WorkflowSnapshot) {
				id, version := planDoc, 1
				s.Plan.ArtifactID, s.Plan.Version = &id, &version
			},
			status: http.StatusForbidden, code: "ISSUE_OUTSIDE_TREE",
		},
		{name: "another tree in the same project", issue: "LEGION-209", project: "LEGION", planID: selected, generation: 7, group: "owner-alone", status: http.StatusOK},
	}
	snapshots := make(map[string]dispatch.WorkflowSnapshot, len(cases))
	for _, tc := range cases {
		snapshot := dispatch.WorkflowSnapshot{
			Issue: tc.issue, Project: tc.project, Open: true, Status: "backlog", Revision: 42,
			Plan:     &dispatch.WorkflowPlan{ID: selected, Generation: 7, Group: "owner-alone"},
			PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: attempt, TeamRun: teamRun},
			Attempts: []dispatch.WorkflowAttempt{{
				ID: attempt, Task: "@plan", TaskKey: "@plan", Current: true, TeamIssue: team, TeamProject: "LEGION", TeamRun: teamRun,
			}},
		}
		if tc.change != nil {
			tc.change(&snapshot)
		}
		snapshots[tc.issue] = snapshot
	}
	h, documents, writes := newPlanWireHarness(t, snapshots, losesCustody)
	seedTree(t, h, team)
	seedTree(t, h, "LEGION-209")
	architect := newLiveClaim(t, h, team, claim.RoleArchitect)
	grant := architect.grant(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			documents.issues[tc.issue] = dispatch.Issue{Key: tc.issue, Status: "backlog"}
			documents.documents[planDoc] = tc.issue
			attributes := map[string]string{"role": "implementer"}
			if tc.issue == positional {
				attributes = map[string]string{"steps": "implementer"}
			}
			documents.givePlan(planDoc, 1, dispatch.DocumentBlock{
				ID: "work", BlockID: "54471dd0-900d-47c9-8d1b-ce4b9233a9cc", Type: plan.TaskBlockType,
				Text: "Do the work.", Attributes: attributes,
			})
			answer := registerPlan(h, grant, tc.issue, planDoc, 1)
			if tc.code == "PLAN_REFUSED" {
				requireTaskPlanRefusal(t, answer)
			} else if tc.code != "" {
				refused(t, answer, tc.status, tc.code)
			} else if answer.Code != tc.status {
				t.Fatalf("register the original issue's plan: HTTP %d %s", answer.Code, answer.Body)
			}
			if tc.planID == "" {
				requireNoTaskPlanWrite(t, writes)
				return
			}
			got := requireTaskPlanWrite(t, writes)
			if path := "/api/v2/issues/" + tc.issue + "/plans/" + tc.planID; got.path != path {
				t.Errorf("Dispatch got path %q, want %q", got.path, path)
			}
			if got.Generation != tc.generation || got.Group != tc.group || got.Source != "owner" ||
				got.PlanDocument == nil || got.ArtifactID != planDoc || got.Version != 1 {
				t.Error("Dispatch did not get the source plan's generation, group and document version")
			}
			if got.PlanAttempt != attempt || got.ArchitectSession != architect.session {
				t.Error("Dispatch did not get the original issue's plan attempt and the current team's redeemed session")
			}
			if got.Actor.ID != "legion-daemon:LEGION" {
				t.Error("Dispatch did not get the executing project's daemon as the relay actor")
			}
			if tc.project == "LEGION" {
				refused(t, stopTask(h, grant, tc.issue, "work"), http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
			}
		})
	}
}

func TestRegisterPlanRelaysDispositionOnlyForTaskForm(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	const archivedCommit = "a0123456789abcdef0123456789abcdef0123456"
	artifact := planDoc
	positionalVersion := 1
	h, documents, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
		issue: {
			Issue: issue, Project: "LEGION", Open: true,
			Plan: &dispatch.WorkflowPlan{ID: selected, Generation: 1, Group: "owner",
				Source: "owner", ArtifactID: &artifact, Version: &positionalVersion},
		},
	}, "")
	seedTree(t, h, issue)
	documents.documents[planDoc] = issue
	documents.approvals[planDoc] = dispatch.Approval{LatestVersion: 2}
	block := dispatch.DocumentBlock{ID: "continued", BlockID: "54471dd0-900d-47c9-8d1b-ce4b9233a9cc",
		Type: plan.TaskBlockType, Text: "Continue the work.", Attributes: map[string]string{"steps": "implementer"}}
	documents.givePlan(planDoc, positionalVersion, block)
	block.Attributes = map[string]string{"role": "implementer"}
	documents.givePlan(planDoc, 2, block)
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	disposition := map[string][]map[string]string{
		"cancellations": {{"task": "duplicate", "reason": "Keep its previous work."}},
		"transfers":     {{"task": "obsolete", "binding": "continued"}},
		"archives":      {{"task": "duplicate", "repository": "example/source", "tag": "retained/v2", "commit": archivedCommit}},
	}
	register := func(version int, fields map[string][]map[string]string) *httptest.ResponseRecorder {
		body := map[string]any{"grantId": grant, "issue": issue, "artifactId": planDoc, "version": version}
		for field, value := range fields {
			body[field] = value
		}
		return h.request(http.MethodPost, "/legion/v1/plans/register", body, nil)
	}

	t.Run("native relay and replay", func(t *testing.T) {
		for range 2 {
			if answer := register(2, disposition); answer.Code != http.StatusOK {
				t.Fatalf("register task-form disposition: HTTP %d %s", answer.Code, answer.Body)
			}
			got := requireTaskPlanWrite(t, writes)
			if got.path != "/api/v2/issues/"+issue+"/plans/"+selected ||
				got.PlanDocument == nil || got.ArtifactID != planDoc || got.Version != 2 || got.Generation != 1 {
				t.Fatalf("Dispatch got the wrong selected plan or document version: %s %s", got.path, got.body)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(got.body, &wire); err != nil {
				t.Fatal(err)
			}
			for field, want := range disposition {
				var actual []map[string]string
				if err := json.Unmarshal(wire[field], &actual); err != nil || !reflect.DeepEqual(actual, want) {
					t.Errorf("Dispatch got %s=%s, want %v", field, wire[field], want)
				}
			}
		}
	})
	t.Run("positional registration refuses each field", func(t *testing.T) {
		if answer := register(positionalVersion, nil); answer.Code != http.StatusOK {
			t.Fatalf("read the selected positional plan: HTTP %d %s", answer.Code, answer.Body)
		}
		for _, field := range []string{"transfers", "archives"} {
			t.Run(field, func(t *testing.T) {
				for _, value := range [][]map[string]string{disposition[field], {}} {
					answer := register(positionalVersion, map[string][]map[string]string{field: value})
					body := answer.Body.String()
					requireTaskPlanRefusal(t, answer)
					if !strings.Contains(body, field) {
						t.Errorf("expected the refusal to name %s, got %s", field, body)
					}
					requireNoTaskPlanWrite(t, writes)
				}
			})
		}
	})
	t.Run("null is not a disposition list", func(t *testing.T) {
		for _, field := range []string{"transfers", "archives"} {
			answer := register(positionalVersion, map[string][]map[string]string{field: nil})
			if answer.Code != http.StatusBadRequest {
				t.Errorf("positional registration with null %s: HTTP %d %s", field, answer.Code, answer.Body)
			}
			requireNoTaskPlanWrite(t, writes)
		}
	})
}

type taskPlanWireWrite struct {
	dispatch.TaskPlanWrite
	Actor struct{ ID string } `json:"actor"`
	path  string
	body  json.RawMessage
}

func newPlanWireHarness(t *testing.T, snapshots map[string]dispatch.WorkflowSnapshot, rejectIssue string, selectedAttempts ...dispatch.PlanAttemptSummary) (*harness, *statusRecorder, <-chan taskPlanWireWrite) {
	t.Helper()
	writes := make(chan taskPlanWireWrite, 1)
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, _ := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		issue, tail, _ := strings.Cut(path, "/")
		snapshot, found := snapshots[issue]
		id, planPath := strings.CutPrefix(tail, "plans/")
		switch {
		case found && r.Method == http.MethodGet && tail == "workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case found && r.Method == http.MethodPut && planPath:
			var got taskPlanWireWrite
			got.path = r.URL.Path
			if err := json.NewDecoder(r.Body).Decode(&got.body); err != nil {
				t.Errorf("read the plan relay: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if err := json.Unmarshal(got.body, &got); err != nil {
				t.Errorf("decode the plan relay: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			select {
			case writes <- got:
			default:
				t.Error("unexpected additional plan write")
			}
			if issue == rejectIssue {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(Failure{Code: "RUN_REPORT_CONFLICT", Error: "the run or launch is not current"})
				return
			}
			if got.PlanDocument == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(dispatch.WorkflowPlan{
				ID: id, Generation: int64(got.Generation), Group: got.Group, ArtifactID: &got.ArtifactID, Version: &got.Version, Tasks: got.Tasks,
				Attempts: selectedAttempts,
			})
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(board.Close)
	client := dispatch.New(board.URL, DaemonAPIVersion(), board.Client().Transport,
		dispatch.WritesAs(dispatch.DaemonSession(testDispatchProject)))
	h, _, documents := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.Dispatch = taskPlanRelayFixture{Client: opts.Dispatch, TaskPlanClient: client}
	})
	documents.documents = make(map[string]string)
	documents.approvals = make(map[string]dispatch.Approval)
	documents.plans = make(map[string]dispatch.DocumentVersion)
	return h, documents, writes
}

func requireTaskPlanRefusal(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusConflict {
		t.Fatalf("expected a plan refusal, got HTTP %d %s", answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	if refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) == 0 {
		t.Fatalf("expected a plan refusal with reasons, got %+v", refusal)
	}
}

func requireTaskPlanWrite(t *testing.T, writes <-chan taskPlanWireWrite) taskPlanWireWrite {
	t.Helper()
	select {
	case got := <-writes:
		return got
	default:
		t.Fatal("the daemon sent no plan write to Dispatch")
		return taskPlanWireWrite{}
	}
}

func requireNoTaskPlanWrite(t *testing.T, writes <-chan taskPlanWireWrite) {
	t.Helper()
	select {
	case got := <-writes:
		t.Errorf("the refused registration wrote a plan to %s", got.path)
	default:
	}
}

type taskPlanRelayFixture struct {
	dispatch.Client
	dispatch.TaskPlanClient
}
