package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
				Field   string
				OK      bool
				Message string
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
		var body, author, agent, run string
		if err := w.db.Pool.QueryRow(t.Context(), `select body, author->>'id', author->'act'->>'agent', author->'act'->>'run'
			from comments where issue_key = $1 and deleted_at is null`, issue).Scan(&body, &author, &agent, &run); err != nil ||
			body != edited || author != commandWitnessAlice || agent != model.ActAgentCommandBar || run != plan.Run {
			t.Fatalf("after the run the comment is %q by %q through %q in run %q (%v); want %q by %s through the command bar in %s",
				body, author, agent, run, err, edited, commandWitnessAlice, plan.Run)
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

	t.Run("undo_keeps_a_comment_edited_after_the_run", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
		path, client := w.propose(t, "comment that the ramp stays shut", comment(t, issue, "The ramp stays shut."))
		plan := w.readPlan(t, path)
		requireCommandStatus(t, "approve the comment", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		applyCommandRows(t, client, plan.Run, []int{0})
		var id string
		if err := w.db.Pool.QueryRow(t.Context(), `select id::text from comments where issue_key = $1 and deleted_at is null`, issue).Scan(&id); err != nil {
			t.Fatal(err)
		}
		const edited = "The ramp stays shut until Monday, says the harbour master."
		wantStatus(t, "alice edits the comment", dispatchRequest(t, w.alice, http.MethodPatch, "/api/v2/comments/"+id, map[string]any{"body": edited}, ""), http.StatusOK)
		res := reverseCommand(w.alice, path)
		requireCommandStatus(t, "Undo", res, http.StatusOK)
		reversal := decodeBody[undone](t, res)
		if len(reversal.Lines) != 1 || len(reversal.Lines[0].Fields) != 1 || reversal.Lines[0].Fields[0].OK ||
			!strings.Contains(reversal.Lines[0].Fields[0].Message, "edited") {
			t.Fatalf("Undo did not keep the edited comment and say why: %s", res.Body)
		}
		var body string
		if err := w.db.Pool.QueryRow(t.Context(), `select body from comments where id = $1 and deleted_at is null`, id).Scan(&body); err != nil || body != edited {
			t.Fatalf("after Undo the comment is %q (%v); want it kept with the edit", body, err)
		}
	})

	t.Run("a_review_may_not_redirect_a_post_but_may_change_its_words", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
		filed := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues", map[string]string{"project": commandWitnessProject, "title": "Ferry timetable"}, "")
		requireCommandStatus(t, "file a second issue", filed, http.StatusCreated)
		other := decodeBody[struct{ Key string }](t, filed).Key
		path, client := w.propose(t, "comment and tell the agent", comment(t, issue, "The ramp stays shut."), send(t, issue, "session-ferry-01", "Look."))
		plan := w.readPlan(t, path)
		for _, tick := range []commandTick{
			{Row: 0, Tick: true, Values: map[string]string{"issue": other}},
			{Row: 1, Tick: true, Values: map[string]string{"issue": other}},
			{Row: 1, Tick: true, Values: map[string]string{"session": "session-other-01"}},
		} {
			var name string
			for name = range tick.Values {
			}
			res := w.review(t, path, plan, tick)
			if res.Code < 400 || !strings.Contains(res.Body.String(), `\"`+name+`\" cannot be changed in a review`) {
				t.Fatalf("a review moved row %d's %s: HTTP %d %s", tick.Row, name, res.Code, res.Body)
			}
		}
		requireCommandStatus(t, "approve the words \"$20\"", w.review(t, path, plan,
			commandTick{Row: 0, Tick: true, Values: map[string]string{"body": "$20"}}, commandTick{Row: 1, Tick: false}), http.StatusOK)
		applyCommandRows(t, client, plan.Run, []int{0})
		var body string
		if err := w.db.Pool.QueryRow(t.Context(), `select body from comments where issue_key = $1 and deleted_at is null`, issue).Scan(&body); err != nil || body != "$20" {
			t.Fatalf("the comment is %q (%v); want the person's words $20", body, err)
		}
	})

	t.Run("a_text_too_long_for_its_route_is_refused_before_approval", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
		long := strings.Repeat("The ramp stays shut. ", 2000)
		for name, change := range map[string]agentwire.PlanChange{"dispatch_comment": comment(t, issue, long), "dispatch_send_to_agent": send(t, issue, "session-ferry-01", long)} {
			created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "post on the ramp"}, "")
			requireCommandStatus(t, "start command run", created, http.StatusCreated)
			client, request := e4Lease(t, w.server, decodeBody[struct{ ID string }](t, created).ID)
			request.Proposal = &agentwire.PlanProposal{Summary: "post on the ramp", Changes: []agentwire.PlanChange{change}}
			reply, err := client.Call(t.Context(), request)
			e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
			if err == nil || !strings.Contains(err.Error(), "change 0 ("+name+"): body block 1 (paragraph) is") {
				t.Errorf("%s: a text over the block limit was refused with %v; want the route's limit", name, err)
			}
		}
		path, _ := w.propose(t, "comment that the ramp stays shut", comment(t, issue, "The ramp stays shut."))
		plan := w.readPlan(t, path)
		res := w.review(t, path, plan, commandTick{Row: 0, Tick: true, Values: map[string]string{"body": long}})
		if res.Code < 400 || !strings.Contains(res.Body.String(), "block limit") {
			t.Fatalf("a review that makes the comment too long was not refused: HTTP %d %s", res.Code, res.Body)
		}
		if live, _ := posted(t, w, "comments", issue); live != 0 {
			t.Fatalf("%d comments were posted", live)
		}
	})

	t.Run("a_comment_that_links_a_role_names_it_and_undo_says_it_was_sent", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
		const said = "[reviewer](dispatch://role/reviewer) please check the ramp."
		path, client := w.propose(t, "ask the reviewer in a comment to check the ramp", comment(t, issue, said))
		plan := w.readPlan(t, path)
		var after struct {
			Body, Delivery string
			Reaches        []string
		}
		if json.Unmarshal(plan.Rows[0].After, &after) != nil || after.Body != said || after.Delivery != "steer" ||
			len(after.Reaches) != 1 || after.Reaches[0] != "role:reviewer" {
			t.Fatalf("the comment row does not say whom its link reaches: %s", plan.Rows[0].After)
		}
		requireCommandStatus(t, "approve the comment", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		applyCommandRows(t, client, plan.Run, []int{0})
		var target, delivery string
		if err := w.db.Pool.QueryRow(t.Context(), `select m.target, m.delivery from comment_mentions m join comments c on c.id = m.comment_id
			where c.issue_key = $1`, issue).Scan(&target, &delivery); err != nil || target != "role:reviewer" || delivery != "steer" {
			t.Fatalf("the comment's delivery is %q %q (%v); want the reviewer role by steer", target, delivery, err)
		}
		res := reverseCommand(w.alice, path)
		requireCommandStatus(t, "Undo", res, http.StatusOK)
		reversal := decodeBody[undone](t, res)
		if len(reversal.Lines) != 1 || len(reversal.Lines[0].Fields) != 1 || !reversal.Lines[0].Fields[0].OK ||
			!strings.Contains(reversal.Lines[0].Fields[0].Message, "role:reviewer had already been sent it") {
			t.Fatalf("Undo does not say the reviewer already had the comment: %s", res.Body)
		}
		if result := w.readPlan(t, path).Rows[0].Result; result != "undone_delivered" {
			t.Fatalf("after Undo the row reads %q, want undone_delivered", result)
		}
	})

	t.Run("arguments_the_bar_does_not_send_are_refused", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
		for name, change := range map[string]agentwire.PlanChange{
			"mentions": {Tool: "dispatch_comment", Arguments: commandJSON(t, map[string]any{
				"issue": issue, "body": "Look.", "mentions": []string{"role:reviewer"}})},
			"in_reply_to": {Tool: "dispatch_send_to_agent", Arguments: commandJSON(t, map[string]any{
				"issue": issue, "session": "session-ferry-01", "delivery": "aside", "body": "Look.", "in_reply_to": "4b1d6c0e-6f43-4f9e-9a7f-0c2a1b3c4d5e"})},
		} {
			created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "post on the ramp"}, "")
			requireCommandStatus(t, "start command run", created, http.StatusCreated)
			client, request := e4Lease(t, w.server, decodeBody[struct{ ID string }](t, created).ID)
			request.Proposal = &agentwire.PlanProposal{Summary: "post on the ramp", Changes: []agentwire.PlanChange{change}}
			reply, err := client.Call(t.Context(), request)
			e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
			if want := "CALL_REFUSED: change 0 (" + change.Tool + `): the command bar does not send "` + name + `" with this change yet`; err == nil || err.Error() != want {
				t.Errorf("%s: refused with %v, want %s", name, err, want)
			}
		}
	})

	t.Run("a_restricted_member_messages_an_agent_only_on_an_issue", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
		seedExec(t, w.db, "alice owns the ferry project", `update projects set owner = $1 where key = $2`, commandWitnessAlice, commandWitnessProject)
		seedExec(t, w.db, "a restricted member", `update people set member_kind = 'restricted' where email = $1`, commandWitnessAlice)
		direct := agentwire.PlanChange{Tool: "dispatch_send_to_agent", Arguments: commandJSON(t, map[string]string{
			"session": "session-ferry-01", "delivery": "aside", "body": "Look."})}
		created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "message the agent"}, "")
		requireCommandStatus(t, "start command run", created, http.StatusCreated)
		client, request := e4Lease(t, w.server, decodeBody[struct{ ID string }](t, created).ID)
		request.Proposal = &agentwire.PlanProposal{Summary: "message the agent", Changes: []agentwire.PlanChange{direct}}
		reply, err := client.Call(t.Context(), request)
		e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
		if want := "CALL_REFUSED: change 0 (dispatch_send_to_agent): a restricted member sends a message to an agent only on an issue"; err == nil || err.Error() != want {
			t.Fatalf("refused with %v, want %s", err, want)
		}
		path, _ := w.propose(t, "tell the agent on the ramp", send(t, issue, "session-ferry-01", "Look."))
		if row := w.readPlan(t, path).Rows[0]; row.Class != "send" || row.Issue != issue {
			t.Fatalf("a restricted member cannot plan a message on their own issue: %+v", row)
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

func TestAMessageLandsOnlyForTheTargetItsRowNamed(t *testing.T) {
	t.Parallel()
	issue, other := "FERRY-1", "FERRY-2"
	for name, tc := range map[string]struct {
		post, item, target string
		issue              *string
		sentTo             string
		lands              bool
	}{
		"its agent on its issue":        {"dispatch_send_to_agent", issue, "session:s1", &issue, "session:s1", true},
		"another agent on its issue":    {"dispatch_send_to_agent", issue, "session:s1", &issue, "session:s2", false},
		"its agent on another issue":    {"dispatch_send_to_agent", issue, "session:s1", &other, "session:s1", false},
		"its agent with no issue":       {"dispatch_send_to_agent", "s1", "session:s1", nil, "session:s1", true},
		"another agent with no issue":   {"dispatch_send_to_agent", "s1", "session:s1", nil, "session:s2", false},
		"a message under a comment row": {"dispatch_comment", issue, "session:s1", &issue, "session:s1", false},
	} {
		kept := false
		m := &goingRouteMutation{post: tc.post, item: tc.item, target: tc.target,
			keep: func(context.Context, pgx.Tx, *goingplan.Effect, int) error { kept = true; return nil }}
		err := m.keepMessage(t.Context(), nil, tc.issue, &tc.sentTo, "message-1")
		if tc.lands != (err == nil) || kept != tc.lands || tc.lands != (m.answerBody != nil) {
			t.Errorf("%s: err = %v, kept = %v; want it to land: %v", name, err, kept, tc.lands)
		}
	}
}

func TestAnUndoDeletesOnlyItsOwnUneditedComment(t *testing.T) {
	t.Parallel()
	edited := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	var none *goingRouteMutation
	if keep, err := none.deletePost(t.Context(), nil, model.Comment{ID: "c1"}); keep != nil || err != nil {
		t.Fatalf("a delete outside the bar is held: %v", err)
	}
	m := &goingRouteMutation{deletes: "c1"}
	if _, err := m.deletePost(t.Context(), nil, model.Comment{ID: "c2"}); !errors.Is(err, errGoingMutation) {
		t.Errorf("an Undo deletes another comment: %v", err)
	}
	var changed *apiError
	if _, err := m.deletePost(t.Context(), nil, model.Comment{ID: "c1", EditedAt: &edited}); !errors.As(err, &changed) || changed.code != apicode.IssueChanged {
		t.Errorf("an Undo deletes a comment edited under its lock: %v", err)
	}
}
