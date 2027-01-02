//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
)

// TestATaskSlotNamesTheEventThatClosedItsChild reads the child_closed_seq of a task slot bound to a
// child through the workflow route. It is the seq of the issue.closed event that closed the child,
// while the child is done, so a reader can tell one closure from the next: a write the closed child
// takes after its close keeps it, and a reopen and a second close give a new one. The write after
// the close is a comment, which a closed issue takes and which appends an event of the child: a
// child_closed_seq read as the child's latest event would move with it, and the test fails if the
// comment appends none, since then the step shows nothing. The field is read off the response body
// by its wire name, as the Legion daemon decodes it, not through the type the handler encodes, so a
// rename here fails the test; and the served OpenAPI document must list it on the task slot of the
// workflow snapshot. It is on the slot, not on the child: the child stays the issue's own facts,
// which the parent's view and the child's own view share.
func TestATaskSlotNamesTheEventThatClosedItsChild(t *testing.T) {
	tour := testserver.NewRouteTour(t)
	parentIssue := tour.Issue(t)
	parent := testserver.TaskWorkflowRig{RouteTour: tour, Issue: parentIssue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(parentIssue.Key), nil).As}
	child := testserver.TaskWorkflowRig{RouteTour: tour, Issue: tour.Issue(t), Daemon: parent.Daemon}
	apitest.WantStatus(t, "attach the child", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	parent.SetPlan(t, delegate)
	wantClosedSeqDocumented(t, parent)

	closedSeq := func(stage string) *int64 {
		t.Helper()
		var body struct {
			Tasks []struct {
				ID        string                     `json:"id"`
				Child     map[string]json.RawMessage `json:"child"`
				ClosedSeq json.RawMessage            `json:"child_closed_seq"`
			} `json:"tasks"`
		}
		response := apitest.WantStatus(t, stage+": read the parent's workflow", parent.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s the workflow body does not decode: %v", stage, err)
		}
		for _, slot := range body.Tasks {
			if slot.ID != "delegate" {
				continue
			}
			var issue string
			if err := json.Unmarshal(slot.Child["issue"], &issue); err != nil || issue != child.Issue.Key {
				t.Fatalf("%s the delegate slot names the child %s (%v), want %s", stage, slot.Child["issue"], err, child.Issue.Key)
			}
			if _, named := slot.Child["closed_seq"]; named {
				t.Fatalf("%s the delegate slot's child names closed_seq, want the slot alone to name it: %s", stage, slot.Child["closed_seq"])
			}
			if len(slot.ClosedSeq) == 0 {
				return nil
			}
			var seq int64
			if err := json.Unmarshal(slot.ClosedSeq, &seq); err != nil {
				t.Fatalf("%s the slot's child_closed_seq is %s, want a sequence: %v", stage, slot.ClosedSeq, err)
			}
			return &seq
		}
		t.Fatalf("%s the workflow of %s has no delegate slot", stage, parentIssue.Key)
		return nil
	}
	// lastClose reads the child's newest issue.closed event and its newest event of any type.
	lastClose := func(stage string) (closed, last int64) {
		t.Helper()
		if err := tour.Database.Pool.QueryRow(t.Context(), `
			select coalesce((select max(seq)::bigint from events where issue_key = $1 and type = 'issue.closed'), 0), last_seq
			from issues where key = $1`, child.Issue.Key).Scan(&closed, &last); err != nil {
			t.Fatalf("%s read the child's last issue.closed event and last_seq: %v", stage, err)
		}
		return closed, last
	}
	setStatus := func(status string) {
		t.Helper()
		apitest.WantStatus(t, "set the child "+status, child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
			map[string]string{"status": status}), http.StatusOK)
	}
	wantSeq := func(stage string, want int64) {
		t.Helper()
		if got := closedSeq(stage); got == nil || *got != want {
			shown := "none"
			if got != nil {
				shown = strconv.FormatInt(*got, 10)
			}
			t.Fatalf("%s the slot's child_closed_seq is %s, want %d", stage, shown, want)
		}
	}

	if got := closedSeq("while the child is open"); got != nil {
		t.Fatalf("while the child is open the slot's child_closed_seq is %d, want none", *got)
	}
	setStatus("done")
	first, _ := lastClose("at the first close")
	if first == 0 {
		t.Fatal("the first close recorded no issue.closed event of the child")
	}
	wantSeq("at the first close", first)

	apitest.CreateThreadComment(t, tour.Handler, child.Issue.Key, map[string]any{"body": "A comment after the close."}, "alice")
	again, last := lastClose("after a comment on the closed child")
	if last <= first {
		t.Fatalf("control: the comment left the child's last_seq at %d, not past its close %d, so it shows nothing about a child_closed_seq read as the latest event", last, first)
	}
	if again != first {
		t.Fatalf("the comment recorded an issue.closed event %d after %d, want none", again, first)
	}
	wantSeq("after a comment on the closed child", first)

	setStatus("todo")
	if got := closedSeq("after the child is reopened"); got != nil {
		t.Fatalf("after the child is reopened the slot's child_closed_seq is %d, want none", *got)
	}
	setStatus("done")
	second, _ := lastClose("at the second close")
	if second <= first {
		t.Fatalf("the second close recorded issue.closed %d, want one after the first, %d", second, first)
	}
	wantSeq("at the second close", second)
}

// wantClosedSeqDocumented fails the test unless the OpenAPI document the server serves lists an
// optional integer child_closed_seq on a task of the workflow snapshot: the schema the snapshot's
// tasks name.
func wantClosedSeqDocumented(t *testing.T, rig testserver.TaskWorkflowRig) {
	t.Helper()
	response := apitest.WantStatus(t, "read the served OpenAPI document", rig.Serve(rig.Request(t,
		*core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: requestkit.OpenAPIV2Path}}),
		testserver.TourRequest{As: testserver.TourPerson("alice")}, "")), http.StatusOK)
	var document struct {
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatalf("the served OpenAPI document does not decode: %v", err)
	}
	schemas := document.Components.Schemas
	property := func(schema, name string) map[string]any {
		t.Helper()
		properties, _ := schemas[schema]["properties"].(map[string]any)
		found, _ := properties[name].(map[string]any)
		if found == nil {
			t.Fatalf("the served schema %s has no property %s: %v", schema, name, schemas[schema])
		}
		return found
	}
	// named is the schema a property names, directly or as the one schema of a nullable choice.
	named := func(at string, node map[string]any) string {
		t.Helper()
		if ref, ok := node["$ref"].(string); ok {
			return strings.TrimPrefix(ref, "#/components/schemas/")
		}
		for _, choice := range []string{"anyOf", "oneOf"} {
			options, _ := node[choice].([]any)
			for _, option := range options {
				if ref, ok := option.(map[string]any)["$ref"].(string); ok {
					return strings.TrimPrefix(ref, "#/components/schemas/")
				}
			}
		}
		t.Fatalf("the served %s names no schema: %v", at, node)
		return ""
	}
	tasks := property("IssueWorkflowSnapshot", "tasks")
	items, _ := tasks["items"].(map[string]any)
	slot := named("IssueWorkflowSnapshot.tasks items", items)
	if closed := property(slot, "child_closed_seq"); closed["type"] != "integer" {
		t.Fatalf("the served %s.child_closed_seq is %v, want an integer", slot, closed)
	}
	required, _ := schemas[slot]["required"].([]any)
	for _, name := range required {
		if name == "child_closed_seq" {
			t.Fatalf("the served %s requires child_closed_seq, want it optional: it is absent while the child is not done", slot)
		}
	}
}
