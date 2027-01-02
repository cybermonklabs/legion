package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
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

func TestRegisterTaskPlanRelaysTheRedeemedArchitectWithoutAnAttempt(t *testing.T) {
	t.Parallel()
	const issue, child = "LEGION-208", "LEGION-209"
	h, documents, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
		issue: {Issue: issue, Project: "LEGION", Open: true},
		child: {Issue: child, Project: "LEGION", Open: true},
	}, "")
	seedTree(t, h, issue)
	parent := issue
	documents.issues[child] = dispatch.Issue{Key: child, Status: "triage", Parent: &parent}
	const childDoc = "0b6e4d2a-7c51-4f3e-8a9d-2e1f0c4b5a67"
	for doc, owner := range map[string]string{planDoc: issue, childDoc: child} {
		documents.documents[doc] = owner
		documents.approvals[doc] = dispatch.Approval{LatestVersion: 1}
		documents.givePlan(doc, 1, dispatch.DocumentBlock{
			ID: "work", BlockID: "54471dd0-900d-47c9-8d1b-ce4b9233a9cc", Type: plan.TaskBlockType, Text: "Do the work.",
			Attributes: map[string]string{"role": "implementer"},
		})
	}
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	if answer := registerPlan(h, "unissued-grant", issue, planDoc, 1); answer.Code != http.StatusForbidden {
		t.Fatalf("registration without a redeemed grant = %d %s", answer.Code, answer.Body)
	}
	select {
	case <-writes:
		t.Fatal("a request without a grant reached Dispatch")
	default:
	}
	for _, target := range []struct{ issue, doc string }{{issue, planDoc}, {child, childDoc}} {
		if answer := registerPlan(h, architect.grant(t), target.issue, target.doc, 1); answer.Code != http.StatusOK {
			t.Fatalf("register the supplied plan for %s = %d %s", target.issue, answer.Code, answer.Body)
		}
		got := requireTaskPlanWrite(t, writes)
		if !strings.HasPrefix(got.path, "/api/v2/issues/"+target.issue+"/plans/") || got.relayArchitect != architect.session ||
			bytes.Contains(got.body, []byte(`"architect_session"`)) || got.PlanAttempt != "" ||
			got.PlanDocument == nil || got.ArtifactID != target.doc || got.Version != 1 {
			t.Fatalf("the no-attempt relay lost the redeemed selector or exact plan document: %+v", got)
		}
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
				response := h.request(http.MethodPost, "/legion/v1/tasks/stop", TaskStopRequest{
					GrantID: grant, Issue: tc.issue, Task: "work",
				}, nil)
				refused(t, response, http.StatusGone, "ROUTE_REMOVED")
				requireNoTaskPlanWrite(t, writes)
			}
		})
	}
}

func TestAnArchitectChangesNoTaskOfAnIssueThatRunsItsOwnArchitect(t *testing.T) {
	t.Parallel()
	const parent, child = "LEGION-208", "LEGION-210"
	const unheldParent, unheldChild, quietChild = "LEGION-211", "LEGION-212", "LEGION-213"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	const teamRun = "03ca1101-5964-4b87-8973-9393106aea81"
	attempts := map[string]string{
		parent: "86e7a510-52ae-4016-aef3-9779bbbf02b6",
		child:  "5d0f3b0e-8a52-4f5e-9d39-6a1d8c1f7b20",
	}
	// The document of each case gives one task, work, as an implementer. Against it, the parent's
	// selected plan loses h, the child's changes work and loses f1, the unheld child's changes work,
	// and the unheld parent's plan has no task to change.
	selectedTasks := map[string][]dispatch.WorkflowTask{
		parent:      {{ID: "h", Role: "implementer", Needs: []string{"work"}}},
		child:       {{ID: "work", Role: "reviewer"}, {ID: "f1", Role: "implementer"}},
		unheldChild: {{ID: "work", Role: "reviewer"}},
	}
	snapshots := make(map[string]dispatch.WorkflowSnapshot)
	for _, issue := range []string{parent, child, unheldParent, unheldChild, quietChild} {
		snapshot := dispatch.WorkflowSnapshot{
			Issue: issue, Project: "LEGION", Open: true, Status: "in_progress", Revision: 42,
			Plan: &dispatch.WorkflowPlan{ID: selected, Generation: treeGeneration, Group: "owner", Tasks: selectedTasks[issue]},
		}
		if attempt := attempts[issue]; attempt != "" {
			snapshot.PlanTask = &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: attempt, TeamRun: teamRun}
			snapshot.Attempts = []dispatch.WorkflowAttempt{{
				ID: attempt, Task: "@plan", TaskKey: "@plan", Current: true, TeamIssue: issue, TeamProject: "LEGION", TeamRun: teamRun,
			}}
		}
		snapshots[issue] = snapshot
	}
	faults := &workflowReadFaults{}
	h, documents, writes := newPlanWireHarnessFailing(t, snapshots, "", faults)
	seedTree(t, h, parent, child)
	seedTree(t, h, unheldParent, unheldChild, quietChild)
	architects := map[string]liveClaim{
		parent: newLiveClaim(t, h, parent, claim.RoleArchitect), child: newLiveClaimIn(t, h, parent, child, claim.RoleArchitect),
		unheldParent: newLiveClaim(t, h, unheldParent, claim.RoleArchitect), unheldChild: newLiveClaimIn(t, h, unheldParent, unheldChild, claim.RoleArchitect),
	}
	for _, tc := range []struct {
		name, architect, issue, changes string
		failRead, writes                bool
	}{
		{name: "the child's architect removes task h of the parent's held plan", architect: child, issue: parent, changes: "task h of "},
		{name: "the parent's architect changes task work and removes task f1 of the child's held plan", architect: parent, issue: child, changes: "tasks work, f1 of "},
		{name: "the child's architect adds a task to the parent's plan that no team holds", architect: unheldChild, issue: unheldParent},
		{name: "the parent's architect changes task work of the child's plan that no team holds", architect: unheldParent, issue: unheldChild, changes: "task work of "},
		{name: "a failed read of the parent's workflow names the parent's held plan alone", architect: child, issue: parent, failRead: true},
		{name: "the parent's architect changes its own plan", architect: parent, issue: parent, writes: true},
		{name: "the child's architect removes a task of its own plan", architect: child, issue: child, writes: true},
		{name: "the parent's architect plans a child that runs no architect", architect: unheldParent, issue: quietChild, writes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			documents.issues[tc.issue] = dispatch.Issue{Key: tc.issue, Status: "in_progress"}
			documents.documents[planDoc] = tc.issue
			documents.givePlan(planDoc, 1, dispatch.DocumentBlock{
				ID: "work", BlockID: "54471dd0-900d-47c9-8d1b-ce4b9233a9cc", Type: plan.TaskBlockType,
				Text: "Do the work.", Attributes: map[string]string{"role": "implementer"},
			})
			architect := architects[tc.architect]
			if tc.failRead {
				faults.failNext(tc.issue)
			}
			answer := registerPlan(h, architect.grant(t), tc.issue, planDoc, 1)
			if tc.failRead && faults.pending(tc.issue) {
				t.Fatalf("the daemon did not read the workflow of %s, so its failed read was never tried", tc.issue)
			}
			if !tc.writes {
				refusedSaying(t, answer, http.StatusForbidden, "ISSUE_NOT_OWNED", "plan registration of "+tc.changes+tc.issue+" belongs to the architect of "+tc.issue+
					", not the architect of "+tc.architect+", so nothing changed: an architect changes the tasks of its own issue and of a child that runs no architect of its own.")
				requireNoTaskPlanWrite(t, writes)
				return
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("register the architect's own plan: HTTP %d %s", answer.Code, answer.Body)
			}
			got := requireTaskPlanWrite(t, writes)
			var session string
			if attempts[tc.issue] != "" {
				session = architect.session
			}
			if got.path != "/api/v2/issues/"+tc.issue+"/plans/"+selected || got.PlanAttempt != attempts[tc.issue] || got.ArchitectSession != session {
				t.Fatalf("Dispatch got %s with plan attempt %q and session %q, want the issue's own plan attempt %q and session %q",
					got.path, got.PlanAttempt, got.ArchitectSession, attempts[tc.issue], session)
			}
		})
	}
}

func TestDispatchsRefusalOfTheRelayedArchitectAnswersAsA403(t *testing.T) {
	t.Parallel()
	const root, refused, scoped = "LEGION-208", "LEGION-209", "LEGION-210"
	const heldDoc, scopedDoc = "7d2c9b14-5e3a-4f80-b1c6-9a0e8d4f2b35", "0b6e4d2a-7c51-4f3e-8a9d-2e1f0c4b5a67"
	const attempt = "86e7a510-52ae-4016-aef3-9779bbbf02b6"
	forbidden := Failure{Code: "RUN_REPORT_FORBIDDEN", Error: "only the plan holder's current architect can write the plan"}
	type refusalCase struct {
		issue, doc, attempt string
		refusal             Failure
		status              int
		code, message       string
	}
	cases := []refusalCase{
		{issue: root, doc: heldDoc, attempt: attempt, refusal: forbidden, status: http.StatusForbidden, code: forbidden.Code, message: forbidden.Error},
		{issue: refused, doc: planDoc, refusal: forbidden, status: http.StatusForbidden, code: forbidden.Code, message: forbidden.Error},
		{issue: scoped, doc: scopedDoc, status: http.StatusBadGateway, code: "DISPATCH_UNAVAILABLE", message: "Dispatch did not confirm the task plan selection",
			refusal: Failure{Code: "PROJECT_SCOPE", Error: "this request's credential names LEGION, and this write resolves to no project that it may write"}},
	}
	writes := make(chan taskPlanWireWrite, len(cases))
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, _ := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		issue, tail, _ := strings.Cut(path, "/")
		at := slices.IndexFunc(cases, func(tc refusalCase) bool { return tc.issue == issue })
		switch {
		case at >= 0 && r.Method == http.MethodGet && tail == "workflow":
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true}
			if held := cases[at].attempt; held != "" {
				snapshot.Plan = &dispatch.WorkflowPlan{ID: "authored", Generation: 1, Group: "owner"}
				snapshot.PlanTask = &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: held}
				snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: held, Task: "@plan", TaskKey: "@plan", Current: true, TeamIssue: issue}}
			}
			_ = json.NewEncoder(w).Encode(snapshot)
		case at >= 0 && r.Method == http.MethodPut && strings.HasPrefix(tail, "plans/"):
			got := taskPlanWireWrite{path: r.URL.Path, relayArchitect: r.Header.Get("Legion-Plan-Relay-Architect")}
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("decode the plan relay: %v", err)
			}
			writes <- got
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(cases[at].refusal)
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
	seedTree(t, h, root)
	parent := root
	documents.documents = map[string]string{}
	documents.approvals = map[string]dispatch.Approval{}
	documents.plans = map[string]dispatch.DocumentVersion{}
	for _, tc := range cases {
		documents.documents[tc.doc] = tc.issue
		documents.approvals[tc.doc] = dispatch.Approval{LatestVersion: 1}
		if tc.issue != root {
			documents.issues[tc.issue] = dispatch.Issue{Key: tc.issue, Status: "backlog", Parent: &parent}
		}
		documents.givePlan(tc.doc, 1, dispatch.DocumentBlock{
			ID: "work", BlockID: "54471dd0-900d-47c9-8d1b-ce4b9233a9cc", Type: plan.TaskBlockType, Text: "Do the work.",
			Attributes: map[string]string{"role": "implementer"},
		})
	}
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	recordedPlans := func() int {
		t.Helper()
		var plans int
		if err := h.store.Pool().QueryRow(t.Context(), "select count(*) from issue_plans").Scan(&plans); err != nil {
			t.Fatalf("count the recorded plans: %v", err)
		}
		return plans
	}
	before := recordedPlans()
	for _, tc := range cases {
		refusedSaying(t, registerPlan(h, architect.grant(t), tc.issue, tc.doc, 1), tc.status, tc.code, tc.message)
		got := requireTaskPlanWrite(t, writes)
		relayed := got.relayArchitect
		if tc.attempt != "" {
			relayed = got.ArchitectSession
		}
		if !strings.HasPrefix(got.path, "/api/v2/issues/"+tc.issue+"/plans/") || got.PlanAttempt != tc.attempt || relayed != architect.session {
			t.Fatalf("Dispatch got %s under attempt %q relaying %q, want the plan of %s under attempt %q relaying %s",
				got.path, got.PlanAttempt, relayed, tc.issue, tc.attempt, architect.session)
		}
	}
	if after := recordedPlans(); after != before {
		t.Fatalf("the refused registrations recorded %d plans", after-before)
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

func TestRegisterPlanRelaysCancellationOfItsLastTask(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	const key = "54471dd0-900d-47c9-8d1b-ce4b9233a9cc"
	snapshot := dispatch.WorkflowSnapshot{
		Issue: issue, Project: "LEGION", Open: true,
		Plan: &dispatch.WorkflowPlan{
			ID: selected, Generation: 1, Group: "owner", Source: "owner", ArtifactID: new(planDoc), Version: new(1),
			Tasks: []dispatch.WorkflowTask{{ID: "obsolete", BlockID: key, Role: "implementer"}},
		},
	}
	h, documents, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{issue: snapshot}, "")
	seedTree(t, h, issue)
	documents.documents[planDoc] = issue
	documents.approvals[planDoc] = dispatch.Approval{LatestVersion: 2}
	documents.givePlan(planDoc, 1, dispatch.DocumentBlock{ID: "obsolete", BlockID: key, Type: plan.TaskBlockType,
		Text: "Implement the obsolete guard.", Attributes: map[string]string{"role": "implementer"}})
	documents.givePlan(planDoc, 2, dispatch.DocumentBlock{ID: "intro", Type: "paragraph", Text: "The original work is preserved."})
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	requireTaskPlanRefusal(t, registerPlan(h, grant, issue, planDoc, 2))
	requireNoTaskPlanWrite(t, writes)

	cancellations := []report.PlanTaskCancellation{{Task: "obsolete", Reason: "Keep the last task's original work."}}
	reply := h.request(http.MethodPost, "/legion/v1/plans/register", PlanRegisterRequest{
		GrantID: grant, Issue: issue, ArtifactID: planDoc, Version: 2, Cancellations: cancellations,
	}, nil)
	if reply.Code != http.StatusOK {
		t.Fatalf("register explicit cancellation of the only task: HTTP %d %s", reply.Code, reply.Body)
	}
	got := requireTaskPlanWrite(t, writes)
	if got.path != "/api/v2/issues/"+issue+"/plans/"+selected || got.ArtifactID != planDoc || got.Version != 2 ||
		got.Tasks == nil || len(got.Tasks) != 0 || !reflect.DeepEqual(got.Cancellations, cancellations) {
		t.Fatalf("Dispatch received %s %s, want empty version 2 of the selected plan and its cancellation", got.path, got.body)
	}
}

func TestRegisterPlanRelaysLastCancellationReplayAfterAnotherSelection(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	const otherDocument = "57c771fc-747c-4577-b83b-41c0c8def364"
	h, documents, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
		issue: {Issue: issue, Project: "LEGION", Open: true, Plan: &dispatch.WorkflowPlan{
			ID: selected, Generation: 1, Group: "owner", Source: "owner", ArtifactID: new(otherDocument), Version: new(3),
			Tasks: []dispatch.WorkflowTask{{ID: "new-work", Role: "implementer"}},
		}},
	}, "")
	seedTree(t, h, issue)
	documents.documents[planDoc] = issue
	documents.approvals[planDoc] = dispatch.Approval{LatestVersion: 2}
	documents.givePlan(planDoc, 2, dispatch.DocumentBlock{ID: "intro", Type: "paragraph", Text: "The original work is preserved."})
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	cancellations := []report.PlanTaskCancellation{{Task: "obsolete", Reason: "Keep the last task's original work."}}
	response := h.request(http.MethodPost, "/legion/v1/plans/register", PlanRegisterRequest{
		GrantID: grant, Issue: issue, ArtifactID: planDoc, Version: 2, Cancellations: cancellations,
	}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("relay the earlier exact cancellation to the saved-answer reader: HTTP %d %s", response.Code, response.Body)
	}
	got := requireTaskPlanWrite(t, writes)
	if got.path != "/api/v2/issues/"+issue+"/plans/"+selected || got.ArtifactID != planDoc || got.Version != 2 ||
		got.Tasks == nil || len(got.Tasks) != 0 || !reflect.DeepEqual(got.Cancellations, cancellations) {
		t.Fatalf("Dispatch received %s %s, want the original empty cancellation request", got.path, got.body)
	}
}

func TestRegisterPlanRefusesCancellationWithoutASelectedAuthoredTask(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	cases := []struct {
		name string
		plan *dispatch.WorkflowPlan
	}{
		{name: "no selection"},
		{name: "empty selection", plan: &dispatch.WorkflowPlan{
			ID: selected, Generation: 1, Group: "owner", Source: "owner", ArtifactID: new(planDoc), Version: new(1),
			Tasks: []dispatch.WorkflowTask{},
		}},
		{name: "positional selection", plan: &dispatch.WorkflowPlan{
			ID: selected, Generation: 1, Group: "owner", Source: "owner", ArtifactID: new(planDoc), Version: new(1),
			Tasks: []dispatch.WorkflowTask{{ID: "obsolete"}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, documents, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
				issue: {Issue: issue, Project: "LEGION", Open: true, Plan: tc.plan},
			}, "")
			seedTree(t, h, issue)
			documents.documents[planDoc] = issue
			documents.approvals[planDoc] = dispatch.Approval{LatestVersion: 1}
			documents.givePlan(planDoc, 1, dispatch.DocumentBlock{ID: "intro", Type: "paragraph", Text: "No authored work exists."})
			grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
			reply := h.request(http.MethodPost, "/legion/v1/plans/register", PlanRegisterRequest{
				GrantID: grant, Issue: issue, ArtifactID: planDoc, Version: 1,
				Cancellations: []report.PlanTaskCancellation{{Task: "obsolete", Reason: "Retire the work."}},
			}, nil)
			requireTaskPlanRefusal(t, reply)
			requireNoTaskPlanWrite(t, writes)
		})
	}
}

type taskPlanWireWrite struct {
	dispatch.TaskPlanWrite
	Actor          struct{ ID string } `json:"actor"`
	path           string
	body           json.RawMessage
	relayArchitect string
}

func newPlanWireHarness(t *testing.T, snapshots map[string]dispatch.WorkflowSnapshot, rejectIssue string) (*harness, *statusRecorder, <-chan taskPlanWireWrite) {
	t.Helper()
	return newPlanWireHarnessFailing(t, snapshots, rejectIssue, &workflowReadFaults{})
}

// workflowReadFaults holds the issues whose next workflow read the board fails.
type workflowReadFaults struct {
	mu    sync.Mutex
	fails map[string]bool
}

func (f *workflowReadFaults) failNext(issue string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails == nil {
		f.fails = make(map[string]bool)
	}
	f.fails[issue] = true
}

// take reports whether the read of issue fails, and makes the read after it succeed.
func (f *workflowReadFaults) take(issue string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	failed := f.fails[issue]
	delete(f.fails, issue)
	return failed
}

func (f *workflowReadFaults) pending(issue string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fails[issue]
}

func newPlanWireHarnessFailing(t *testing.T, snapshots map[string]dispatch.WorkflowSnapshot, rejectIssue string, faults *workflowReadFaults) (*harness, *statusRecorder, <-chan taskPlanWireWrite) {
	t.Helper()
	writes := make(chan taskPlanWireWrite, 1)
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, _ := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		issue, tail, _ := strings.Cut(path, "/")
		snapshot, found := snapshots[issue]
		id, planPath := strings.CutPrefix(tail, "plans/")
		switch {
		case found && r.Method == http.MethodGet && tail == "workflow" && faults.take(issue):
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(Failure{Code: "DISPATCH_UNAVAILABLE", Error: "Dispatch is unavailable"})
		case found && r.Method == http.MethodGet && tail == "workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case found && r.Method == http.MethodPut && planPath:
			var got taskPlanWireWrite
			got.path = r.URL.Path
			got.relayArchitect = r.Header.Get("Legion-Plan-Relay-Architect")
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
