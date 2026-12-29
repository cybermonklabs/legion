package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func markChange(t *testing.T, tool string, arguments map[string]any) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: tool, Arguments: commandJSON(t, arguments)}
}

func markPriorityHeld(t *testing.T, w commandWitness, id string) bool {
	t.Helper()
	var held bool
	if err := w.db.Pool.QueryRow(t.Context(),
		`select exists (select 1 from priority_nodes where kind = 'priority' and id = $1 and state = 'live')`, id).
		Scan(&held); err != nil {
		t.Fatalf("read the priority %s: %v", id, err)
	}
	return held
}

func commandMessageOf(t *testing.T, w commandWitness, issue, body string) string {
	t.Helper()
	var id string
	if err := w.db.Pool.QueryRow(t.Context(),
		`insert into messages (issue_key, author, body) values ($1, $2, $3) returning id::text`,
		issue, commandJSON(t, map[string]any{"kind": "user", "id": commandWitnessBob}), body).Scan(&id); err != nil {
		t.Fatalf("write a message on %s: %v", issue, err)
	}
	return id
}

func commandMessageDeleted(t *testing.T, w commandWitness, id string) bool {
	t.Helper()
	var deleted bool
	if err := w.db.Pool.QueryRow(t.Context(),
		`select deleted_at is not null from messages where id = $1::uuid`, id).Scan(&deleted); err != nil {
		t.Fatalf("read the message %s: %v", id, err)
	}
	return deleted
}

// TestACommandBarMarkRowWritesThroughItsOwnRoute plans a record beside the work, approves it,
// and reads the record back from the store the route writes. Without the handler's own record
// of the row the approved row is refused, so this walk fails where the landing is missing.
func TestACommandBarMarkRowWritesThroughItsOwnRoute(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
	const priority = "ferry-ramp"
	if markPriorityHeld(t, w, priority) {
		t.Fatalf("the priority %s stands before the plan: the case decides nothing", priority)
	}

	path, client := w.propose(t, "open a priority", markChange(t, "dispatch_priority",
		map[string]any{"priority": priority, "title": "The ferry ramp"}))
	plan := w.readPlan(t, path)
	row := plan.Rows[0]
	if row.Item != priority || row.Issue != "" {
		t.Fatalf("the row acts on %q of issue %q, want the priority alone", row.Item, row.Issue)
	}
	if row.Class != "mark" {
		t.Errorf("the row is of class %q, want mark", row.Class)
	}

	requireCommandStatus(t, "approve the mark row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	if !markPriorityHeld(t, w, priority) {
		t.Fatalf("the approved row did not open the priority %s", priority)
	}
	done := w.readPlan(t, path)
	if done.Rows[0].State != "done" {
		t.Errorf("the row stands at %q after the call, want done: the handler recorded no landing", done.Rows[0].State)
	}
}

// TestAMarkRowOfAPersonWhoMayNotWriteItFails is the refusal: the route's own rule decides, and
// a person who did not write the message is refused by it, with the message left as it stands.
func TestAMarkRowOfAPersonWhoMayNotWriteItFails(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
	message := commandMessageOf(t, w, issue, "The ramp is bent.")

	path, client := w.propose(t, "delete that message",
		markChange(t, "dispatch_delete_message", map[string]any{"message": message}))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the mark row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)

	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if err != nil {
		t.Fatalf("call the approved row: %v", err)
	}
	if answer.Status != http.StatusForbidden {
		t.Fatalf("the row answered HTTP %d %s, want 403 for a person who did not write the message", answer.Status, answer.Body)
	}
	if commandMessageDeleted(t, w, message) {
		t.Errorf("the refused row deleted the message %s", message)
	}
}
