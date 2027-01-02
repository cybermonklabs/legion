//go:build testhooks

package going_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/going"
	"github.com/cybermonklabs/legion/dispatch/internal/goingplan"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
)

const goalOfTheFerry = "goal-of-the-ferry"

type planAdvances struct {
	IDs      []string `json:"ids"`
	Revision int64    `json:"revision"`
}

func requirePlanAdvances(t *testing.T, place string, value json.RawMessage, want planAdvances) {
	t.Helper()
	var body struct {
		Advances *planAdvances `json:"advances"`
	}
	if err := json.Unmarshal(value, &body); err != nil || body.Advances == nil {
		t.Fatalf("%s holds no member for the priorities: %s, %v", place, value, err)
	}
	if !slices.Equal(body.Advances.IDs, want.IDs) || body.Advances.Revision != want.Revision {
		t.Errorf("%s holds the priorities %+v, want %+v", place, *body.Advances, want)
	}
}

func issueUnderTheGoal(t *testing.T, w testserver.CommandWitness) model.Issue {
	t.Helper()
	apitest.CreateTestPriority(t, w.Bob, map[string]any{"id": goalOfTheFerry, "title": "Run the ferry on time"}, "")
	key := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	apitest.RequireCommandStatus(t, "put the issue under the goal", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
		"/api/v2/issues/"+key, map[string]any{"advances": []string{goalOfTheFerry}}, ""), http.StatusOK)
	issue := requireIssueUnder(t, w, "at the start", key, "Ferry timetable", goalOfTheFerry)
	if issue.AdvancesRevision == 0 {
		t.Fatal("the issue under a goal has no revision of its priorities")
	}
	return issue
}

func requireIssueUnder(t *testing.T, w testserver.CommandWitness, stage, key, title string, goals ...string) model.Issue {
	t.Helper()
	response := apitest.DispatchRequest(t, w.Bob, http.MethodGet, "/api/v2/issues/"+key, nil, "")
	apitest.RequireCommandStatus(t, "read the issue "+stage, response, http.StatusOK)
	issue := apitest.DecodeBody[model.Issue](t, response)
	var held []string
	for _, advance := range issue.Advances {
		held = append(held, advance.ID)
	}
	if issue.Title != title || !slices.Equal(held, goals) {
		t.Errorf("%s the issue is %q under %v, want %q under %v", stage, issue.Title, held, title, goals)
	}
	return issue
}

func leaveTheGoal(t *testing.T, issue string) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: "dispatch_issue_update",
		Arguments: apitest.CommandJSON(t, map[string]any{"issue": issue, "title": "Summer timetable", "advances": []string{}})}
}

func seedAliceOnEveryProject(t *testing.T, w testserver.CommandWitness, kind string) {
	t.Helper()
	var projects []string
	if err := w.Db.Pool.QueryRow(t.Context(), `select array_agg(key) from projects`).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	for _, project := range projects {
		testserver.SeedMember(t, w.Db, *api.ServerDepsForTest(w.Server), apitest.CommandWitnessAlice, kind, project)
	}
}

func approveThePlan(t *testing.T, w testserver.CommandWitness, path string) goingplan.Plan {
	t.Helper()
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the plan", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	return plan
}

func TestACommandPlanReplacesAnIssuesPrioritiesAndItsUndoGivesThemBack(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := issueUnderTheGoal(t, w)
	path, client := w.Propose(t, "Rename the ferry work", leaveTheGoal(t, issue.Key))
	plan := approveThePlan(t, w, path)
	requirePlanAdvances(t, "the plan before the change", plan.Rows[0].Before, planAdvances{[]string{goalOfTheFerry}, issue.AdvancesRevision})
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	requireIssueUnder(t, w, "after the change", issue.Key, "Summer timetable")
	apitest.RequireCommandStatus(t, "undo the plan", apitest.ReverseCommand(w.Alice, path), http.StatusOK)
	requireIssueUnder(t, w, "after the undo", issue.Key, "Ferry timetable", goalOfTheFerry)
}

func TestACommandPlanHoldsThePrioritiesThatItsPersonReads(t *testing.T) {
	t.Parallel()
	for kind, reads := range map[string]bool{"restricted": false, "full": true} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := issueUnderTheGoal(t, w)
			seedAliceOnEveryProject(t, w, kind)
			created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, going.GoingRunInputForTest{Words: "Rename the ferry work"}, "")
			apitest.RequireCommandStatus(t, "start command run", created, http.StatusCreated)
			run := apitest.DecodeBody[struct{ ID string }](t, created).ID
			client, request := testserver.E4Lease(t, w.Server, run)
			request.Proposal = &agentwire.PlanProposal{Summary: "Rename the ferry work", Changes: []agentwire.PlanChange{leaveTheGoal(t, issue.Key)}}
			answer, err := client.Call(t.Context(), request)
			if err != nil || answer.Status != http.StatusOK {
				t.Fatalf("propose the plan: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			var plan agentwire.PlanAnswer
			if err := json.Unmarshal(answer.Body, &plan); err != nil || len(plan.Rows) != 1 {
				t.Fatalf("the plan has not one row: %s, %v", answer.Body, err)
			}
			var stored json.RawMessage
			if err := w.Db.Pool.QueryRow(t.Context(), `select shown->'before' from going_plan_rows where run_id = $1::uuid`, run).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			var want planAdvances
			if reads {
				want = planAdvances{[]string{goalOfTheFerry}, issue.AdvancesRevision}
			}
			requirePlanAdvances(t, "the answer to the planner", plan.Rows[0].Now, want)
			requirePlanAdvances(t, "the stored plan", stored, want)
		})
	}
}

func TestALimitedMembersCommandPlanLeavesThePrioritiesAsTheyAre(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := issueUnderTheGoal(t, w)
	seedAliceOnEveryProject(t, w, "restricted")
	path, client := w.Propose(t, "Rename the ferry work", leaveTheGoal(t, issue.Key))
	apitest.ApplyCommandRows(t, client, approveThePlan(t, w, path).Run, []int{0})
	requireIssueUnder(t, w, "after the change", issue.Key, "Summer timetable", goalOfTheFerry)
	apitest.RequireCommandStatus(t, "undo the plan", apitest.ReverseCommand(w.Alice, path), http.StatusOK)
	requireIssueUnder(t, w, "after the undo", issue.Key, "Ferry timetable", goalOfTheFerry)
}

func TestALimitedMembersCommandPlanTakesALabelOffAClosedIssue(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := issueUnderTheGoal(t, w)
	for _, fields := range []map[string]any{{"labels": []string{"ferry"}}, {"status": "done"}} {
		apitest.RequireCommandStatus(t, "label the issue and close it", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
			"/api/v2/issues/"+issue.Key, fields, ""), http.StatusOK)
	}
	seedAliceOnEveryProject(t, w, "restricted")
	path, client := w.Propose(t, "Take the label off the ferry work", agentwire.PlanChange{Tool: "dispatch_issue_update",
		Arguments: apitest.CommandJSON(t, map[string]any{"issue": issue.Key, "labels": []string{}, "advances": []string{}})})
	apitest.ApplyCommandRows(t, client, approveThePlan(t, w, path).Run, []int{0})
	if left := requireIssueUnder(t, w, "after the change", issue.Key, "Ferry timetable", goalOfTheFerry).Labels; len(left) != 0 {
		t.Errorf("the plan leaves the labels %v, want none", left)
	}
}

func TestACommandPlanOfAMemberWhoBecameLimitedShowsNoPriorityAndItsUndoWritesNone(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := issueUnderTheGoal(t, w)
	path, client := w.Propose(t, "Rename the ferry work", leaveTheGoal(t, issue.Key))
	apitest.ApplyCommandRows(t, client, approveThePlan(t, w, path).Run, []int{0})
	seedAliceOnEveryProject(t, w, "restricted")

	row := w.ReadPlan(t, path).Rows[0]
	requirePlanAdvances(t, "the plan before the change", row.Before, planAdvances{})
	requirePlanAdvances(t, "the plan after the change", row.After, planAdvances{})
	response := apitest.ReverseCommand(w.Alice, path)
	apitest.RequireCommandStatus(t, "undo the plan", response, http.StatusOK)
	undone := map[string]bool{}
	for _, line := range apitest.DecodeBody[goingplan.Undo](t, response).Lines {
		for _, field := range line.Fields {
			undone[field.Field] = field.OK
		}
	}
	if want := map[string]bool{"title": true, "advances": false}; !maps.Equal(undone, want) {
		t.Errorf("the undo of a limited member reverses %v, want %v", undone, want)
	}
	requireIssueUnder(t, w, "after the undo", issue.Key, "Ferry timetable")
}

func TestARepeatedReviewNamesNoPriorityToAMemberWhoBecameLimited(t *testing.T) {
	t.Parallel()
	const refusal = "advances revision 1 is not the issue's revision, 3"
	w := testserver.NewCommandWitness(t)
	issue := issueUnderTheGoal(t, w)
	quay := w.NewChild(t, "Quay timetable", issue.Key)
	path, client := w.Propose(t, "Rename the ferry work and the quay work", leaveTheGoal(t, issue.Key), apitest.E4Rename(t, quay, "Summer quay timetable"))
	apitest.RequireCommandStatus(t, "approve both changes", w.Review(t, path, w.ReadPlan(t, path),
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	w.AnswerWritesTo(issue.Key, apicode.AdvancesRevision, refusal)
	apitest.RequireCommandStatus(t, "Bob renames the quay work", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
		"/api/v2/issues/"+quay, map[string]string{"title": "Bob's quay timetable"}, ""), http.StatusOK)
	shown := w.ReadPlan(t, path)
	run, step := apitest.ClaimCommandRows(t, client, shown.Run, []int{0, 1})
	call := func(index int) (agentwire.CallAnswer, error) {
		return client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: index + 1,
			Kind: agentwire.KindRoute, Row: &run.Rows[index].PlanRow, Tool: run.Rows[index].Tool, Arguments: run.Rows[index].Arguments})
	}
	if answer, err := call(0); err != nil || answer.Status != http.StatusConflict {
		t.Fatalf("the change of the priorities gets HTTP %d %s, %v, want it refused", answer.Status, answer.Body, err)
	}
	_, err := call(1)
	apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
	shown = w.ReadPlan(t, path)
	review := func(stage string, kept bool) goingplan.Row {
		t.Helper()
		request := apitest.JsonRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
			"decision": "approve", "plan": shown.Number, "version": shown.Version, "rows": []apitest.CommandTick{{Row: 1, Tick: true}},
		}, nil)
		request.Header.Set(contracts.IdempotencyKeyHeader, "ferry-review")
		response := httptest.NewRecorder()
		w.Alice.ServeHTTP(response, request)
		apitest.RequireCommandStatus(t, stage, response, http.StatusOK)
		if apitest.Replayed(response) != kept {
			t.Fatalf("%s is answered from the kept answer: %t, want %t", stage, !kept, kept)
		}
		return apitest.DecodeBody[goingplan.Plan](t, response).Rows[0]
	}
	first := review("the review", false)
	if first.Reason != refusal {
		t.Fatalf("the review tells a full member that the change was refused with %q, want %q", first.Reason, refusal)
	}
	requirePlanAdvances(t, "the review before the change", first.Before, planAdvances{[]string{goalOfTheFerry}, issue.AdvancesRevision})
	seedAliceOnEveryProject(t, w, "restricted")
	repeated := review("the repeated review", true)
	requirePlanAdvances(t, "the repeated review before the change", repeated.Before, planAdvances{})
	requirePlanAdvances(t, "the repeated review after the change", repeated.After, planAdvances{})
	if repeated.Reason != going.GoingRowRefusedWordsForTest {
		t.Errorf("the repeated review tells a limited member that the change was refused with %q, want %q", repeated.Reason, going.GoingRowRefusedWordsForTest)
	}
	if _, err := w.Db.Pool.Exec(t.Context(), `delete from going_plan_landings where run_id = $1::uuid`, shown.Run); err != nil {
		t.Fatal(err)
	}
	if row := review("the review repeated without its landings", true); row.Reason != going.GoingRowRefusedWordsForTest {
		t.Errorf("the review repeated without its landings tells a limited member that the change was refused with %q, want %q", row.Reason, going.GoingRowRefusedWordsForTest)
	}
}

func TestARefusedChangeTellsNoPriorityToAMemberWhoBecameLimited(t *testing.T) {
	t.Parallel()
	const refusal = "advances revision 1 is not the issue's revision, 3"
	w := testserver.NewCommandWitness(t)
	issue := issueUnderTheGoal(t, w)
	path, client := w.Propose(t, "Rename the ferry work", leaveTheGoal(t, issue.Key))
	plan := approveThePlan(t, w, path)
	w.AnswerWritesTo(issue.Key, apicode.AdvancesRevision, refusal)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	requireTold := func(reader, want string) {
		t.Helper()
		answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
			Kind: agentwire.KindRoute, Row: &run.Rows[0].PlanRow, Tool: run.Rows[0].Tool, Arguments: run.Rows[0].Arguments})
		if err != nil || answer.Status != http.StatusConflict || !strings.Contains(string(answer.Body), want) {
			t.Fatalf("the agent of a %s member gets HTTP %d %s, %v, want %q", reader, answer.Status, answer.Body, err, want)
		}
		if row := w.ReadPlan(t, path).Rows[0]; row.State != "failed" || row.Reason != want {
			t.Errorf("a %s member reads the change as %s %q, want it failed with %q", reader, row.State, row.Reason, want)
		}
	}
	requireTold("full", refusal)
	seedAliceOnEveryProject(t, w, "restricted")
	requireTold("limited", going.GoingRowRefusedWordsForTest)
}
