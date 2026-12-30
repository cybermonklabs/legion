package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

type commandCallRun struct {
	w      commandWitness
	issue  string
	id     string
	path   string
	client agentwire.Client
	run    *agentwire.ClaimedRun
	step   int
}

func startCommandCall(t *testing.T, words string) commandCallRun {
	t.Helper()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
	change := agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: commandJSON(t, map[string]any{
		"method": http.MethodPost, "path": "/api/v2/issues/" + issue + "/comments", "body": map[string]any{"body": words},
	})}
	path, client := w.propose(t, "Comment on the issue", change)
	plan := w.readPlan(t, path)
	if row := plan.Rows[0]; row.Class != "call" || !row.Undoable || strings.Join(row.Editable, ",") != "body" {
		t.Fatalf("the call row shows class %q, undoable %t, editable %v; want its route's declaration", row.Class, row.Undoable, row.Editable)
	}
	if row := plan.Rows[0]; row.Says != "Comment on an issue: key "+issue+"; body "+words || len(row.Values) != 2 ||
		row.Values[0].In != "path" || row.Values[0].Editable || row.Values[1].Type != "string" || !row.Values[1].Editable {
		t.Fatalf("the call row says %q with values %+v; want its route's words, the issue fixed and the comment editable", row.Says, row.Values)
	}
	requireCommandStatus(t, "approve the call row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	id := strings.TrimPrefix(path, commandBarRuns+"/")
	run, step := claimCommandRows(t, client, id, []int{0})
	return commandCallRun{w: w, issue: issue, id: id, path: path, client: client, run: run, step: step}
}

func (c commandCallRun) carryOut(t *testing.T, step int) agentwire.CallAnswer {
	t.Helper()
	row := c.run.Rows[0]
	answer, err := c.client.Call(t.Context(), agentwire.CallRequest{Run: c.run.ID, LeaseToken: c.run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if err != nil {
		t.Fatalf("carry out the call row at step %d: %v", step, err)
	}
	return answer
}

func (c commandCallRun) comments(t *testing.T, words string) int {
	t.Helper()
	var count int
	if err := c.w.db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1 and body = $2`,
		c.issue, words).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (c commandCallRun) loseLanding(t *testing.T, state string) {
	t.Helper()
	for _, statement := range []string{
		`delete from going_plan_landings where run_id = $1::uuid`,
		`update going_plan_rows set state = $2 where run_id = $1::uuid`,
		`update going_plans set state = 'approved' where run_id = $1::uuid`,
	} {
		args := []any{c.id}
		if strings.Contains(statement, "$2") {
			args = append(args, state)
		}
		if _, err := c.w.db.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("put the run as a crash would leave it: %v", err)
		}
	}
}

func TestADispatchCallRowLandsOnceUnderItsRequestKey(t *testing.T) {
	t.Parallel()
	const words = "The ferry leaves at nine."
	c := startCommandCall(t, words)
	first := c.carryOut(t, c.step)
	if first.Status != http.StatusCreated || c.comments(t, words) != 1 {
		t.Fatalf("the approved call answered %d %s and made %d comments, want one comment", first.Status, first.Body, c.comments(t, words))
	}
	landings, err := goingplan.Landings(t.Context(), c.w.db.Pool, c.id)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil {
		t.Fatalf("the call kept %+v (%v), want one landing with its effect", landings, err)
	}
	effect := landings[0].Effect
	if effect.Kind != "made" || effect.Undo == nil || effect.Undo.Method != http.MethodDelete ||
		effect.Undo.Path != "/api/v2/comments/"+effect.Item {
		t.Fatalf("the landing records %+v, want the made comment and the call that deletes it", *effect)
	}
	c.loseLanding(t, "approved")
	again := c.carryOut(t, c.step+1)
	if again.Status != http.StatusCreated {
		t.Fatalf("the call sent again after its landing was lost answered %d %s", again.Status, again.Body)
	}
	if made := c.comments(t, words); made != 1 {
		t.Fatalf("the call sent again under its request key made %d comments, want the first one replayed", made)
	}
}

func TestALostCallRowIsReportedPossiblyDoneAndNotSentAgain(t *testing.T) {
	t.Parallel()
	const words = "The ferry is late."
	c := startCommandCall(t, words)
	if answer := c.carryOut(t, c.step); answer.Status != http.StatusCreated {
		t.Fatalf("the approved call answered %d %s", answer.Status, answer.Body)
	}
	c.loseLanding(t, "unknown")
	answer := c.carryOut(t, c.step+1)
	var told struct{ Code, Message string }
	if err := json.Unmarshal(answer.Body, &told); err != nil || answer.Status != http.StatusAccepted || told.Code != agentwire.CodeCallUnknown {
		t.Fatalf("a row whose outcome was lost answered %d %s, want it reported as possibly done", answer.Status, answer.Body)
	}
	if made := c.comments(t, words); made != 1 {
		t.Fatalf("a row whose outcome was lost was sent again: %d comments", made)
	}
	plan := c.w.readPlan(t, c.path)
	if row := plan.Rows[0]; row.State != "unknown" || row.Reason != goingRowUnknownWords || plan.State != "done" {
		t.Fatalf("the plan reads %s with row %s (%q), want the row possibly done and the plan finished", plan.State, row.State, row.Reason)
	}
}

func TestADispatchCallRowIsUndoneByTheCallItsRouteDeclares(t *testing.T) {
	t.Parallel()
	c := startCommandCall(t, "The ferry is cancelled.")
	if answer := c.carryOut(t, c.step); answer.Status != http.StatusCreated {
		t.Fatalf("the approved call answered %d %s", answer.Status, answer.Body)
	}
	landings, err := goingplan.Landings(t.Context(), c.w.db.Pool, c.id)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil {
		t.Fatalf("the call kept %+v (%v), want one landing with its effect", landings, err)
	}
	if err := c.client.End(t.Context(), agentwire.EndRequest{Run: c.run.ID, LeaseToken: c.run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	res := reverseCommand(c.w.alice, c.path)
	requireCommandStatus(t, "Undo the run", res, http.StatusOK)
	outcome := decodeBody[goingplan.Undo](t, res)
	if len(outcome.Lines) != 1 || len(outcome.Lines[0].Fields) != 1 || !outcome.Lines[0].Fields[0].OK {
		t.Fatalf("the Undo answered %s, want the comment's one line reversed", res.Body)
	}
	var deleted bool
	if err := c.w.db.Pool.QueryRow(t.Context(), `select deleted_at is not null from comments where id = $1::uuid`,
		landings[0].Effect.Item).Scan(&deleted); err != nil || !deleted {
		t.Fatalf("the Undo left the comment the run made in place (deleted %t, %v)", deleted, err)
	}
}

func startCommentEdit(t *testing.T) (commandCallRun, string) {
	t.Helper()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
	posted := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "Old words."}, "")
	requireCommandStatus(t, "post the comment the run edits", posted, http.StatusCreated)
	comment := decodeBody[struct{ ID string }](t, posted).ID
	change := agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: commandJSON(t, map[string]any{
		"method": http.MethodPut, "path": "/api/v2/comments/" + comment + "/body", "body": map[string]any{"body": "New words."},
	})}
	path, client := w.propose(t, "Edit the comment", change)
	plan := w.readPlan(t, path)
	if row := plan.Rows[0]; row.Class != "call" || !row.Undoable || !strings.Contains(row.Says, "New words.") {
		t.Fatalf("the comment edit row shows class %q, undoable %t, says %q; want its route's declaration", row.Class, row.Undoable, row.Says)
	}
	requireCommandStatus(t, "approve the comment edit", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	id := strings.TrimPrefix(path, commandBarRuns+"/")
	run, step := claimCommandRows(t, client, id, []int{0})
	return commandCallRun{w: w, issue: issue, id: id, path: path, client: client, run: run, step: step}, comment
}

func (c commandCallRun) commentBody(t *testing.T, comment string) string {
	t.Helper()
	res := dispatchRequest(t, c.w.alice, http.MethodGet, "/api/v2/comments/"+comment+"/body", nil, "")
	requireCommandStatus(t, "read the comment body", res, http.StatusOK)
	return decodeBody[struct{ Body string }](t, res).Body
}

func (c commandCallRun) editBeforeTheWrite(t *testing.T, comment, words string) *atomic.Int32 {
	t.Helper()
	canonical, edits, edited := c.w.server.goingWrites, new(atomic.Int32), http.NewServeMux()
	edited.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		if edits.Add(1) == 1 {
			requireCommandStatus(t, "Alice edits the comment after the bar checked it", dispatchRequest(t, c.w.alice, http.MethodPatch,
				"/api/v2/comments/"+comment, map[string]any{"body": words}, ""), http.StatusOK)
		}
		canonical.ServeHTTP(rw, r)
	})
	c.w.server.goingWrites = edited
	return edits
}

func (c commandCallRun) undo(t *testing.T) goingplan.UndoLine {
	t.Helper()
	if err := c.client.End(t.Context(), agentwire.EndRequest{Run: c.run.ID, LeaseToken: c.run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	res := reverseCommand(c.w.alice, c.path)
	requireCommandStatus(t, "Undo the run", res, http.StatusOK)
	outcome := decodeBody[goingplan.Undo](t, res)
	if len(outcome.Lines) != 1 || len(outcome.Lines[0].Fields) != 1 {
		t.Fatalf("the Undo answered %s, want one line with one field", res.Body)
	}
	return outcome.Lines[0]
}

func TestACommentEditRowWritesOverTheBodyItCheckedAndItsUndoPutsTheBodyBack(t *testing.T) {
	t.Parallel()
	c, comment := startCommentEdit(t)
	if answer := c.carryOut(t, c.step); answer.Status != http.StatusOK {
		t.Fatalf("the approved comment edit answered %d %s", answer.Status, answer.Body)
	}
	if body := c.commentBody(t, comment); body != "New words." {
		t.Fatalf("the comment holds %q after the approved edit, want the row's words", body)
	}
	if line := c.undo(t); !line.Fields[0].OK {
		t.Fatalf("the Undo kept the edit: %+v", line)
	}
	if body := c.commentBody(t, comment); body != "Old words." {
		t.Fatalf("the comment holds %q after the Undo, want its words from before the run", body)
	}
}

func TestAnEditMadeBetweenTheCheckAndTheWriteIsNotWrittenOver(t *testing.T) {
	t.Parallel()
	c, comment := startCommentEdit(t)
	edits := c.editBeforeTheWrite(t, comment, "Alice's later words.")
	c.carryOut(t, c.step)
	if body := c.commentBody(t, comment); edits.Load() != 1 || body != "Alice's later words." {
		t.Fatalf("after %d edits the comment holds %q, want the words written after the check kept", edits.Load(), body)
	}
	plan := c.w.readPlan(t, c.path)
	if row := plan.Rows[0]; row.State != "failed" || row.Reason != goingRowMovedWords {
		t.Fatalf("the row reads %s (%q), want it failed because the comment changed after the approval", row.State, row.Reason)
	}

	undone, comment := startCommentEdit(t)
	if answer := undone.carryOut(t, undone.step); answer.Status != http.StatusOK {
		t.Fatalf("the approved comment edit answered %d %s", answer.Status, answer.Body)
	}
	edits = undone.editBeforeTheWrite(t, comment, "Bob's words, which Alice copied in.")
	if line := undone.undo(t); line.Fields[0].OK || line.Fields[0].Message != keptGoingField("", nil).Message {
		t.Fatalf("an Undo whose comment changed after its check answered %+v, want the field kept", line)
	}
	if body := undone.commentBody(t, comment); edits.Load() != 1 || body != "Bob's words, which Alice copied in." {
		t.Fatalf("after %d edits the Undo left the comment holding %q, want the later words kept", edits.Load(), body)
	}
}
