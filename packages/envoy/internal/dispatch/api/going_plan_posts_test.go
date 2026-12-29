package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func TestCommandBarCommentsAndMessagesAnAgent(t *testing.T) {
	t.Parallel()
	comment := func(t *testing.T, issue, body string) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: "dispatch_comment", Arguments: commandJSON(t, map[string]string{"issue": issue, "body": body})}
	}
	send := func(t *testing.T, issue, session, body string) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: "dispatch_send_to_agent", Arguments: commandJSON(t, map[string]string{
			"issue": issue, "session": session, "delivery": "aside", "body": body,
		})}
	}
	posted := func(t *testing.T, w commandWitness, table, issue string) (live, deleted int) {
		t.Helper()
		if err := w.db.Pool.QueryRow(t.Context(), `select count(*) filter (where deleted_at is null), count(*) filter (where deleted_at is not null)
			from `+table+` where issue_key = $1`, issue).Scan(&live, &deleted); err != nil {
			t.Fatal(err)
		}
		return live, deleted
	}
	type undone struct {
		Lines []struct {
			Row    int
			Fields []struct {
				Field string
				OK    bool
			}
		}
	}

	t.Run("a_comment_lands_after_approval_and_undo_deletes_it", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
		path, client := w.propose(t, "comment that the ramp stays shut", comment(t, issue, "The ramp stays shut until Friday."))
		plan := w.readPlan(t, path)
		row := plan.Rows[0]
		var after struct{ Body string }
		if row.Class != "text" || row.Item != issue || row.Issue != issue || json.Unmarshal(row.After, &after) != nil ||
			after.Body != "The ramp stays shut until Friday." {
			t.Fatalf("the plan row does not show the comment on %s: %+v", issue, row)
		}
		if live, _ := posted(t, w, "comments", issue); live != 0 {
			t.Fatalf("the plan wrote %d comments before approval", live)
		}
		res := dispatchRequest(t, w.bob, http.MethodPut, path+"/plan-review", map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version}, "")
		if res.Code < 400 {
			t.Fatalf("another person approved the plan: HTTP %d %s", res.Code, res.Body)
		}
		const edited = "The ramp stays shut until Monday."
		requireCommandStatus(t, "approve the comment with new words",
			w.review(t, path, plan, commandTick{Row: 0, Tick: true, Values: map[string]string{"body": edited}}), http.StatusOK)
		applyCommandRows(t, client, plan.Run, []int{0})
		var body, author string
		if err := w.db.Pool.QueryRow(t.Context(), `select body, author->>'id' from comments where issue_key = $1 and deleted_at is null`,
			issue).Scan(&body, &author); err != nil || body != edited || author != commandWitnessAlice {
			t.Fatalf("after the run the comment is %q by %q (%v); want %q by %s", body, author, err, edited, commandWitnessAlice)
		}
		if done := w.readPlan(t, path).Rows[0]; done.State != "done" || done.Result != "" {
			t.Fatalf("the run's row reads %+v; want done and not yet undone", done)
		}

		res = reverseCommand(w.alice, path)
		requireCommandStatus(t, "Undo", res, http.StatusOK)
		reversal := decodeBody[undone](t, res)
		if len(reversal.Lines) != 1 || len(reversal.Lines[0].Fields) != 1 || reversal.Lines[0].Fields[0].Field != "comment" || !reversal.Lines[0].Fields[0].OK {
			t.Fatalf("Undo did not report the comment deleted: %s", res.Body)
		}
		if live, deleted := posted(t, w, "comments", issue); live != 0 || deleted != 1 {
			t.Fatalf("after Undo: %d live and %d deleted comments; want 0 and 1", live, deleted)
		}
		if result := w.readPlan(t, path).Rows[0].Result; result != "undone" {
			t.Fatalf("the plan row result is %q, want undone", result)
		}
		again := reverseCommand(w.alice, path)
		requireCommandStatus(t, "Undo again", again, http.StatusOK)
		if again.Body.String() != res.Body.String() {
			t.Fatalf("a second Undo changed its receipt: %s then %s", res.Body, again.Body)
		}
	})

	t.Run("a_message_to_the_agent_on_the_issue_is_sent_and_stays_sent", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable")
		const session = "session-ferry-01"
		path, client := w.propose(t, "tell the agent on it to keep the old times", send(t, issue, session, "Keep the winter times for now."))
		plan := w.readPlan(t, path)
		row := plan.Rows[0]
		var after struct{ To, Session, Delivery, Body string }
		if row.Class != "send" || row.Item != issue || json.Unmarshal(row.After, &after) != nil ||
			after.Session != session || after.Delivery != "aside" || after.Body != "Keep the winter times for now." {
			t.Fatalf("the plan row does not show the message to %s: %+v", session, row)
		}
		if live, _ := posted(t, w, "messages", issue); live != 0 {
			t.Fatalf("the plan sent %d messages before approval", live)
		}
		requireCommandStatus(t, "approve the message", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		applyCommandRows(t, client, plan.Run, []int{0})
		var target, author string
		if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(target, ''), author->>'id' from messages where issue_key = $1 and deleted_at is null`,
			issue).Scan(&target, &author); err != nil || target != "session:"+session || author != commandWitnessAlice {
			t.Fatalf("after the run the message targets %q by %q (%v)", target, author, err)
		}
		if done := w.readPlan(t, path).Rows[0]; done.State != "done" || done.Result != "sent_not_undone" {
			t.Fatalf("the sent row reads %+v; want done and sent_not_undone", done)
		}
		res := reverseCommand(w.alice, path)
		requireCommandStatus(t, "Undo", res, http.StatusOK)
		if reversal := decodeBody[undone](t, res); len(reversal.Lines) != 0 {
			t.Fatalf("Undo claims to reverse a sent message: %s", res.Body)
		}
		if live, _ := posted(t, w, "messages", issue); live != 1 {
			t.Fatalf("Undo removed the sent message: %d live", live)
		}
	})

	t.Run("a_person_who_cannot_see_the_issue_cannot_plan_either", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.bob, "VAULT", "Vault audit")
		seedExec(t, w.db, "make the project private", `update projects set owner=$1, visibility='private' where key=$2`, commandWitnessBob, "VAULT")
		for _, change := range []agentwire.PlanChange{comment(t, issue, "Audit is late."), send(t, issue, "session-vault-01", "Hurry up.")} {
			created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "post on the vault audit"}, "")
			requireCommandStatus(t, "start command run", created, http.StatusCreated)
			client, request := e4Lease(t, w.server, decodeBody[struct{ ID string }](t, created).ID)
			request.Proposal = &agentwire.PlanProposal{Summary: "post on the vault audit", Changes: []agentwire.PlanChange{change}}
			reply, err := client.Call(t.Context(), request)
			e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
		}
		for _, table := range []string{"comments", "messages"} {
			if live, _ := posted(t, w, table, issue); live != 0 {
				t.Fatalf("a refused plan wrote %d %s", live, table)
			}
		}
	})
}
