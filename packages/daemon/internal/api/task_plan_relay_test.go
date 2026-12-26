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
)

func TestRegisterTaskPlanRelaysTheRedeemedArchitectSession(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const attempt = "86e7a510-52ae-4016-aef3-9779bbbf02b6"
	const blockID = "54471dd0-900d-47c9-8d1b-ce4b9233a9cc"
	type write struct {
		dispatch.PlanDocument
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
				Plan: &dispatch.WorkflowPlan{ID: "authored", Generation: 1, Group: "owner",
					Tasks: []dispatch.WorkflowTask{{ID: "work", BlockID: blockID, Role: "implementer"}}},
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
			select {
			case writes <- got:
			default:
				t.Error("unexpected additional plan write")
			}
			id, version := planDoc, 1
			_ = json.NewEncoder(w).Encode(dispatch.WorkflowPlan{ID: "authored", Generation: 1, ArtifactID: &id, Version: &version,
				Tasks: []dispatch.WorkflowTask{{ID: "work", BlockID: blockID, Role: "implementer", Needs: []string{}}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(board.Close)
	client := dispatch.New(board.URL, DaemonAPIVersion(), board.Client().Transport)
	h, _, _ := newArchitectHarnessWith(t, nil, nil, func(opts *Options) {
		opts.Dispatch = taskPlanRelayFixture{Client: opts.Dispatch, TaskPlanClient: client}
	})
	seedTree(t, h, issue)
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	result := h.request(http.MethodPost, "/legion/v1/plans/register", PlanRegisterRequest{
		GrantID: architect.grant(t), Issue: issue, ArtifactID: planDoc, Version: 1,
		Tasks: []PlanTaskRequest{{ID: "work", Role: "implementer", Needs: []string{}}},
	}, nil)
	if result.Code != http.StatusOK {
		t.Fatalf("register the authored plan: HTTP %d %s", result.Code, result.Body)
	}
	select {
	case got := <-writes:
		if got.ArchitectSession != architect.session || got.PlanAttempt != attempt || got.Actor.ID != dispatch.DaemonSession(issue) {
			t.Fatalf("Dispatch received session %q, attempt %q and actor %q, want redeemed session %q, attempt %s and daemon actor", got.ArchitectSession, got.PlanAttempt, got.Actor.ID, architect.session, attempt)
		}
		if got.ArtifactID != planDoc || got.Version != 1 {
			t.Fatalf("Dispatch received document %+v, want %s version 1", got.PlanDocument, planDoc)
		}
		if len(got.Tasks) != 1 || got.Tasks[0].ID != "work" || got.Tasks[0].Role != "implementer" || got.Tasks[0].BlockID != "" {
			t.Fatalf("Dispatch received tasks %+v, want work with its role and no block identity before binding", got.Tasks)
		}
	default:
		t.Fatal("registration answered without sending the claimed plan to Dispatch")
	}
	var registered PlanRegisterResponse
	decodeInto(t, result, &registered)
	if registered.Plan.Version != 1 || len(registered.Plan.Tasks) != 1 || registered.Plan.Tasks[0].ID != "work" ||
		registered.Plan.Added == nil || len(*registered.Plan.Added) != 0 {
		t.Fatalf("registration returned %+v, want version 1 of the selected work with its existing block identity", registered.Plan)
	}
}

func TestRegisterTaskPlanRelaysDocumentReferences(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	h, _, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
		issue: {Issue: issue, Project: "LEGION", Open: true, Plan: &dispatch.WorkflowPlan{ID: selected, Generation: 1, Group: "owner"}},
	}, "")
	seedTree(t, h, issue, "LEGION-209")
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	for i, tc := range []struct {
		name     string
		needs    []string
		childRef string
		child    string
	}{
		{
			name:  "qualified task and whole issue without a child issue",
			needs: []string{"prepare", "dispatch://OTHER-27/artifact/plan-md#b-build@v2", "dispatch://WAIT-19"},
		},
		{name: "child issue key", childRef: "dispatch://LEGION-209", child: "LEGION-209"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := h.request(http.MethodPost, "/legion/v1/plans/register", PlanRegisterRequest{
				GrantID: grant, Issue: issue, ArtifactID: planDoc, Version: i + 1,
				Tasks: []PlanTaskRequest{
					{ID: "prepare", Role: "implementer", Needs: []string{}},
					{ID: "work", Role: "implementer", Needs: tc.needs, Issue: tc.childRef},
				},
			}, nil)
			if answer.Code != http.StatusOK {
				t.Fatalf("register the authored plan: HTTP %d %s", answer.Code, answer.Body)
			}
			got := requireTaskPlanWrite(t, writes)
			if len(got.Tasks) != 2 || got.Tasks[0].ID != "prepare" || got.Tasks[1].ID != "work" {
				t.Fatalf("Dispatch got %+v, want prepare and work", got.Tasks)
			}
			task := got.Tasks[1]
			if !slices.Equal(task.Needs, tc.needs) || task.ChildIssue != tc.child {
				t.Fatalf("Dispatch got needs %q and child %q, want needs %q and child %q", task.Needs, task.ChildIssue, tc.needs, tc.child)
			}
			if tc.childRef == "" && strings.Contains(string(got.body), `"child_issue"`) {
				t.Fatalf("a task without issue wrote a child issue to Dispatch: %s", got.body)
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
		withoutTasks         bool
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
			name: "outside custody still requires a task form", issue: positional, project: "ORIG",
			change: func(s *dispatch.WorkflowSnapshot) {
				id, version := planDoc, 1
				s.Plan.ArtifactID, s.Plan.Version = &id, &version
			},
			withoutTasks: true, status: http.StatusBadRequest, code: "INVALID_TASKS",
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
			body := map[string]any{"grantId": grant, "issue": tc.issue, "artifactId": planDoc, "version": 1}
			if !tc.withoutTasks {
				body["tasks"] = []PlanTaskRequest{{ID: "work", Role: "implementer", Needs: []string{}}}
			}
			answer := h.request(http.MethodPost, "/legion/v1/plans/register", body, nil)
			if tc.code == "PLAN_REFUSED" {
				requireTaskPlanRefusal(t, answer, "the run or launch is not current")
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
	t.Run("no visible workflow", func(t *testing.T) {
		const hidden = "LEGION-210"
		seedTree(t, h, hidden)
		answer := h.request(http.MethodPost, "/legion/v1/plans/register", PlanRegisterRequest{
			GrantID: grant, Issue: hidden, ArtifactID: planDoc, Version: 1,
			Tasks: []PlanTaskRequest{{ID: "work", Role: "implementer", Needs: []string{}}},
		}, nil)
		refused(t, answer, http.StatusForbidden, "ISSUE_OUTSIDE_TREE")
		requireNoTaskPlanWrite(t, writes)
	})
}

func TestRegisterPlanRelaysDispositionOnlyForTaskForm(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const selected = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
	const archivedCommit = "a0123456789abcdef0123456789abcdef0123456"
	artifact := planDoc
	priorVersion := 1
	h, _, writes := newPlanWireHarness(t, map[string]dispatch.WorkflowSnapshot{
		issue: {
			Issue: issue, Project: "LEGION", Open: true,
			Plan: &dispatch.WorkflowPlan{ID: selected, Generation: 1, Group: "owner",
				Source: "owner", ArtifactID: &artifact, Version: &priorVersion},
		},
	}, "")
	seedTree(t, h, issue)
	grant := newLiveClaim(t, h, issue, claim.RoleArchitect).grant(t)
	disposition := map[string][]map[string]string{
		"cancellations": {{"task": "duplicate", "reason": "Keep its previous work."}},
		"transfers":     {{"task": "obsolete", "binding": "continued"}},
		"archives":      {{"task": "duplicate", "repository": "example/source", "tag": "retained/v2", "commit": archivedCommit}},
	}
	tasks := []PlanTaskRequest{{ID: "continued", Role: "implementer", Needs: []string{}}}
	register := func(version int, tasks []PlanTaskRequest, fields map[string][]map[string]string) *httptest.ResponseRecorder {
		body := map[string]any{"grantId": grant, "issue": issue, "artifactId": planDoc, "version": version}
		if tasks != nil {
			body["tasks"] = tasks
		}
		for field, value := range fields {
			body[field] = value
		}
		return h.request(http.MethodPost, "/legion/v1/plans/register", body, nil)
	}

	t.Run("native relay and replay", func(t *testing.T) {
		var first string
		for i := range 2 {
			answer := register(2, tasks, disposition)
			if answer.Code != http.StatusOK {
				t.Fatalf("register task-form disposition: HTTP %d %s", answer.Code, answer.Body)
			}
			if i == 0 {
				first = answer.Body.String()
			} else if answer.Body.String() != first {
				t.Fatalf("replaying the disposition returned %s, want %s", answer.Body, first)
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
	t.Run("requests without tasks are refused", func(t *testing.T) {
		refused(t, register(priorVersion, nil, nil), http.StatusBadRequest, "INVALID_TASKS")
		requireNoTaskPlanWrite(t, writes)
		for _, field := range []string{"transfers", "archives"} {
			t.Run(field, func(t *testing.T) {
				for _, value := range [][]map[string]string{disposition[field], {}} {
					answer := register(priorVersion, nil, map[string][]map[string]string{field: value})
					refused(t, answer, http.StatusBadRequest, "INVALID_TASKS")
					requireNoTaskPlanWrite(t, writes)
				}
			})
		}
	})
	t.Run("null is not a disposition list", func(t *testing.T) {
		for _, field := range []string{"transfers", "archives"} {
			answer := register(2, tasks, map[string][]map[string]string{field: nil})
			if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), "plan disposition must be an array") {
				t.Errorf("task-form registration with null %s: HTTP %d %s, want an invalid disposition list refusal", field, answer.Code, answer.Body)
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

func newPlanWireHarness(t *testing.T, snapshots map[string]dispatch.WorkflowSnapshot, rejectIssue string) (*harness, *statusRecorder, <-chan taskPlanWireWrite) {
	t.Helper()
	writes := make(chan taskPlanWireWrite, 1)
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, _ := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		issue, tail, _ := strings.Cut(path, "/")
		snapshot, found := snapshots[issue]
		id, planPath := strings.CutPrefix(tail, "plans/")
		switch {
		case r.Method == http.MethodGet && tail == "workflow":
			if !found {
				http.NotFound(w, r)
				return
			}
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
			})
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(board.Close)
	client := dispatch.New(board.URL, DaemonAPIVersion(), board.Client().Transport,
		dispatch.WritesAs(dispatch.DaemonSession(testDispatchProject)))
	h, _, documents := newArchitectHarnessWith(t, nil, nil, func(opts *Options) {
		opts.Dispatch = taskPlanRelayFixture{Client: opts.Dispatch, TaskPlanClient: client}
	})
	return h, documents, writes
}

func requireTaskPlanRefusal(t *testing.T, answer *httptest.ResponseRecorder, reason string) {
	t.Helper()
	if answer.Code != http.StatusConflict {
		t.Fatalf("expected a plan refusal, got HTTP %d %s", answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	if refusal.Code != "PLAN_REFUSED" || !slices.Equal(refusal.Reasons, []PlanReason{{Reason: reason}}) ||
		!strings.Contains(refusal.Error, reason) {
		t.Fatalf("expected a plan refusal with reason %q, got %+v", reason, refusal)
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
