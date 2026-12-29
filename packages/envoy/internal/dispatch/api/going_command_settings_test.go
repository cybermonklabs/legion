package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func settingChange(t *testing.T, tool string, arguments map[string]any) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: tool, Arguments: commandJSON(t, arguments)}
}

func projectAccessOf(t *testing.T, w commandWitness, project string) model.ProjectAccess {
	t.Helper()
	res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/projects/"+project+"/access", nil, "")
	requireCommandStatus(t, "read the project's access", res, http.StatusOK)
	return decodeBody[model.ProjectAccess](t, res)
}

func projectDefaultAssigneeOf(t *testing.T, w commandWitness, project string) string {
	t.Helper()
	var assignee string
	if err := w.db.Pool.QueryRow(t.Context(), `select default_assignee from projects where key = $1`, project).Scan(&assignee); err != nil {
		t.Fatalf("read %s's default assignee: %v", project, err)
	}
	return assignee
}

// TestACommandBarSettingRowWritesThroughItsOwnRouteAndUndoesIt plans a change to how Dispatch
// is set up, approves it, reads the effect back from the route a person reads, and reverses
// it. Each case also proves the person reads what the row would change before approving.
func TestACommandBarSettingRowWritesThroughItsOwnRouteAndUndoesIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change  func(t *testing.T) agentwire.PlanChange
		field   string
		before  string
		after   string
		reached func(t *testing.T, w commandWitness) string
	}{
		"a person named on the project's list": {
			change: func(t *testing.T) agentwire.PlanChange {
				return settingChange(t, "dispatch_project_member",
					map[string]any{"project": commandWitnessProject, "person": commandWitnessBob})
			},
			field: "listed", before: "false", after: "true",
			reached: func(t *testing.T, w commandWitness) string {
				if slices.Contains(projectAccessOf(t, w, commandWitnessProject).People, commandWitnessBob) {
					return "true"
				}
				return "false"
			},
		},
		"the project's default assignee": {
			change: func(t *testing.T) agentwire.PlanChange {
				return settingChange(t, "dispatch_project_update",
					map[string]any{"project": commandWitnessProject, "default_assignee": commandWitnessBob})
			},
			field: "default_assignee", before: `"` + commandWitnessAlice + `"`, after: `"` + commandWitnessBob + `"`,
			reached: func(t *testing.T, w commandWitness) string {
				return `"` + projectDefaultAssigneeOf(t, w, commandWitnessProject) + `"`
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
			seedExec(t, w.db, "alice owns the ferry project",
				`update projects set owner = $1 where key = $2`, commandWitnessAlice, commandWitnessProject)
			if got := tc.reached(t, w); got != tc.before {
				t.Fatalf("%s stands at %s before the plan, want %s: the case decides nothing", tc.field, got, tc.before)
			}

			path, client := w.propose(t, "change how Dispatch is set up", tc.change(t))
			plan := w.readPlan(t, path)
			row := plan.Rows[0]
			if row.Item != commandWitnessProject || row.Issue != "" {
				t.Fatalf("the row acts on %q of issue %q, want the project alone", row.Item, row.Issue)
			}
			if !slices.Equal(row.Fields, []string{tc.field}) {
				t.Fatalf("the row says it changes %v, want %s", row.Fields, tc.field)
			}
			if got := commandFieldValue(t, row.Before, tc.field); got != tc.before {
				t.Errorf("the row reads %s as %s before approval, want %s", tc.field, got, tc.before)
			}
			if got := commandFieldValue(t, row.After, tc.field); got != tc.after {
				t.Errorf("the row says it would leave %s as %s, want %s", tc.field, got, tc.after)
			}

			requireCommandStatus(t, "approve the setting row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0})
			if got := tc.reached(t, w); got != tc.after {
				t.Fatalf("after the approved row %s stands at %s, want %s", tc.field, got, tc.after)
			}
			requireCommandStatus(t, "undo the setting row", reverseCommand(w.alice, path), http.StatusOK)
			if got := tc.reached(t, w); got != tc.before {
				t.Errorf("after the Undo %s stands at %s, want %s", tc.field, got, tc.before)
			}
		})
	}
}

func commandFieldValue(t *testing.T, raw json.RawMessage, field string) string {
	t.Helper()
	var read map[string]json.RawMessage
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("read %s: %v", raw, err)
	}
	return string(read[field])
}

// TestASettingRowOfAPersonWhoMayNotWriteItFails is the refusal: the route's own rule decides,
// and a person who does not own the project is refused by it, with nothing written.
func TestASettingRowOfAPersonWhoMayNotWriteItFails(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
	seedExec(t, w.db, "bob owns the ferry project",
		`update projects set owner = $1 where key = $2`, commandWitnessBob, commandWitnessProject)
	path, client := w.propose(t, "let bob see the project", settingChange(t, "dispatch_project_member",
		map[string]any{"project": commandWitnessProject, "person": commandWitnessBob}))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the setting row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)

	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if err != nil {
		t.Fatalf("call the approved row: %v", err)
	}
	if answer.Status != http.StatusForbidden {
		t.Fatalf("the row answered HTTP %d %s, want 403 for a person who does not own the project", answer.Status, answer.Body)
	}
	if listed := projectAccessOf(t, w, commandWitnessProject).People; slices.Contains(listed, commandWitnessBob) {
		t.Errorf("the refused row still named %s on the list %v", commandWitnessBob, listed)
	}
}
