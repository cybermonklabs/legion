package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func TestCommandBarRepliesAsksAnswersAndResolves(t *testing.T) {
	t.Parallel()
	change := func(t *testing.T, tool string, args map[string]any) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: tool, Arguments: commandJSON(t, args)}
	}
	commentBy := func(t *testing.T, w commandWitness, issue, body string) string {
		t.Helper()
		res := dispatchRequest(t, w.bob, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": body}, "")
		requireCommandStatus(t, "bob comments", res, http.StatusCreated)
		return decodeBody[struct{ ID string }](t, res).ID
	}
	askBy := func(t *testing.T, w commandWitness, issue, question string, options ...string) string {
		t.Helper()
		labels := make([]map[string]string, 0, len(options))
		for _, label := range options {
			labels = append(labels, map[string]string{"label": label})
		}
		res := dispatchRequest(t, w.bob, http.MethodPost, "/api/v2/issues/"+issue+"/asks", map[string]any{"question": question, "options": labels}, "")
		requireCommandStatus(t, "bob asks", res, http.StatusCreated)
		return decodeBody[struct{ ID string }](t, res).ID
	}
	approve := func(t *testing.T, w commandWitness, path string, client agentwire.Client) {
		t.Helper()
		plan := w.readPlan(t, path)
		res := dispatchRequest(t, w.bob, http.MethodPut, path+"/plan-review", map[string]any{"decision": "approve", "plan": plan.Number, "version": plan.Version}, "")
		if res.Code < 400 {
			t.Fatalf("another person approved the plan: HTTP %d %s", res.Code, res.Body)
		}
		requireCommandStatus(t, "approve", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
		applyCommandRows(t, client, plan.Run, []int{0})
	}
	type undone struct {
		Lines []struct {
			Fields []struct {
				Field string
				OK    bool
			}
		}
	}
	undo := func(t *testing.T, w commandWitness, path, field string) {
		t.Helper()
		res := reverseCommand(w.alice, path)
		requireCommandStatus(t, "Undo", res, http.StatusOK)
		reversal := decodeBody[undone](t, res)
		if field == "" {
			if len(reversal.Lines) != 0 {
				t.Fatalf("Undo claims to reverse a row it cannot: %s", res.Body)
			}
			return
		}
		if len(reversal.Lines) != 1 || len(reversal.Lines[0].Fields) != 1 || reversal.Lines[0].Fields[0].Field != field || !reversal.Lines[0].Fields[0].OK {
			t.Fatalf("Undo did not report %s reversed: %s", field, res.Body)
		}
	}
	query := func(t *testing.T, w commandWitness, sql string, args []any, into ...any) {
		t.Helper()
		if err := w.db.Pool.QueryRow(t.Context(), sql, args...).Scan(into...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	kept := func(t *testing.T, w commandWitness, path string, want bool) goingplan.Row {
		t.Helper()
		row := w.readPlan(t, path).Rows[0]
		if row.State != "waiting" || row.Kept != want {
			t.Fatalf("before approval the %s row reads %s and kept=%v; want waiting and kept=%v", row.Tool, row.State, row.Kept, want)
		}
		return row
	}

	t.Run("a_reply_lands_in_its_thread_and_undo_deletes_it", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp repair")
		root := commentBy(t, w, issue, "The ramp log is attached.")
		path, client := w.propose(t, "reply to bob that the log helped",
			change(t, "dispatch_comment", map[string]any{"issue": issue, "body": "Thanks, the log helped.", "reply_to": root}))
		if row := kept(t, w, path, false); row.Class != "text" || len(row.Fields) != 1 || row.Fields[0] != "reply" {
			t.Fatalf("the plan row does not show a reply: %+v", row)
		}
		approve(t, w, path, client)
		var replyTo, author string
		query(t, w, `select reply_to::text, author->>'id' from comments where issue_key = $1 and id <> $2::uuid and deleted_at is null`,
			[]any{issue, root}, &replyTo, &author)
		if replyTo != root || author != commandWitnessAlice {
			t.Fatalf("the reply goes to %s by %s; want %s by %s", replyTo, author, root, commandWitnessAlice)
		}
		undo(t, w, path, "reply")
		var live int
		query(t, w, `select count(*) from comments where issue_key = $1 and deleted_at is null`, []any{issue}, &live)
		if live != 1 || w.readPlan(t, path).Rows[0].Result != "undone" {
			t.Fatalf("after Undo %d comments stay and the row reads %q; want only bob's and undone", live, w.readPlan(t, path).Rows[0].Result)
		}
	})

	t.Run("a_question_to_a_person_is_asked_and_undo_withdraws_it", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry winter times")
		path, client := w.propose(t, "ask bob whether the winter times stay", change(t, "dispatch_ask", map[string]any{
			"issue": issue, "question": "Do the winter times stay?", "asked_of": commandWitnessBob,
			"options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}))
		kept(t, w, path, false)
		approve(t, w, path, client)
		var id, askedOf, author, state string
		var options int
		query(t, w, `select id::text, coalesce(asked_of, ''), author->>'id', state, jsonb_array_length(options) from asks where issue_key = $1`,
			[]any{issue}, &id, &askedOf, &author, &state, &options)
		if askedOf != commandWitnessBob || author != commandWitnessAlice || state != "open" || options != 2 {
			t.Fatalf("the ask is asked of %q by %q, %s, with %d options", askedOf, author, state, options)
		}
		undo(t, w, path, "ask")
		var kind string
		query(t, w, `select state, coalesce(resolution->>'kind', '') from asks where id = $1::uuid`, []any{id}, &state, &kind)
		if state != "resolved" || kind != "retracted" {
			t.Fatalf("after Undo the ask is %s (%s); want resolved and retracted", state, kind)
		}
	})

	t.Run("an_answer_is_given_and_stays_given", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry night service")
		ask := askBy(t, w, issue, "May the night ferry start at 22:00?", "Yes", "No")
		path, client := w.propose(t, "answer bob's ask: no, the crew ends at 21:00", change(t, "dispatch_answer", map[string]any{
			"ask": ask, "options": []string{"No"}, "text": "The crew ends at 21:00.", "edited_at": "null",
		}))
		row := kept(t, w, path, true)
		var before struct{ Question string }
		var after struct {
			Selected []string
			Text     string
		}
		if json.Unmarshal(row.Before, &before) != nil || json.Unmarshal(row.After, &after) != nil ||
			before.Question != "May the night ferry start at 22:00?" || !slices.Equal(after.Selected, []string{"No"}) || after.Text != "The crew ends at 21:00." {
			t.Fatalf("the answer row does not show the question, the option and the words: before %s after %s", row.Before, row.After)
		}
		approve(t, w, path, client)
		var state, by, selected string
		query(t, w, `select state, answer->>'user', answer->'selected'->>0 from asks where id = $1::uuid`, []any{ask}, &state, &by, &selected)
		if state != "answered" || by != commandWitnessAlice || selected != "No" {
			t.Fatalf("the ask is %s by %q with %q; want answered by alice with No", state, by, selected)
		}
		if row := w.readPlan(t, path).Rows[0]; row.State != "done" || row.Result != "not_undone" {
			t.Fatalf("the answer row reads %+v; want done and not_undone", row)
		}
		undo(t, w, path, "")
		query(t, w, `select state from asks where id = $1::uuid`, []any{ask}, &state)
		if state != "answered" {
			t.Fatalf("Undo changed the answered ask to %s", state)
		}
	})

	t.Run("a_resolved_comment_is_reopened_by_undo", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry upload limit")
		root := commentBy(t, w, issue, "Show the size limit beside the button.")
		path, client := w.propose(t, "resolve bob's comment", change(t, "dispatch_resolve_comment", map[string]any{"comment": root}))
		kept(t, w, path, false)
		approve(t, w, path, client)
		var resolved bool
		query(t, w, `select resolved from comments where id = $1::uuid`, []any{root}, &resolved)
		if !resolved {
			t.Fatal("the run did not resolve the comment")
		}
		undo(t, w, path, "resolved")
		query(t, w, `select resolved from comments where id = $1::uuid`, []any{root}, &resolved)
		if resolved || w.readPlan(t, path).Rows[0].Result != "undone" {
			t.Fatal("Undo did not reopen the comment")
		}
	})

	t.Run("a_closed_ask_stays_closed", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry rota")
		ask := askBy(t, w, issue, "Should the rota name a second contact?", "Yes", "No")
		path, client := w.propose(t, "withdraw the rota ask", change(t, "dispatch_resolve_ask", map[string]any{
			"ask": ask, "kind": "retracted", "reason": "We settled it in the meeting.",
		}))
		kept(t, w, path, true)
		approve(t, w, path, client)
		var state, kind string
		query(t, w, `select state, resolution->>'kind' from asks where id = $1::uuid`, []any{ask}, &state, &kind)
		if state != "resolved" || kind != "retracted" || w.readPlan(t, path).Rows[0].Result != "not_undone" {
			t.Fatalf("the ask is %s (%s); want resolved, retracted and not undone", state, kind)
		}
		undo(t, w, path, "")
	})

	t.Run("a_person_who_cannot_see_the_issue_cannot_plan_either", func(t *testing.T) {
		changes := map[string]func(issue, root, ask string) agentwire.PlanChange{
			"reply": func(issue, root, _ string) agentwire.PlanChange {
				return change(t, "dispatch_comment", map[string]any{"issue": issue, "body": "Why?", "reply_to": root})
			},
			"ask": func(issue, _, _ string) agentwire.PlanChange {
				return change(t, "dispatch_ask", map[string]any{"issue": issue, "question": "Why is it late?"})
			},
			"answer": func(_, _, ask string) agentwire.PlanChange {
				return change(t, "dispatch_answer", map[string]any{"ask": ask, "options": []string{"Yes"}, "edited_at": "null"})
			},
			"resolve_comment": func(_, root, _ string) agentwire.PlanChange {
				return change(t, "dispatch_resolve_comment", map[string]any{"comment": root})
			},
			"resolve_ask": func(_, _, ask string) agentwire.PlanChange {
				return change(t, "dispatch_resolve_ask", map[string]any{"ask": ask, "kind": "resolved", "reason": "Done."})
			},
		}
		plan := func(t *testing.T, w commandWitness, as http.Handler, proposed agentwire.PlanChange) (string, agentwire.CallAnswer, error) {
			t.Helper()
			created := dispatchRequest(t, as, http.MethodPost, commandBarRuns, goingRunInput{Words: "act on the vault audit"}, "")
			requireCommandStatus(t, "start command run", created, http.StatusCreated)
			run := decodeBody[struct{ ID string }](t, created).ID
			client, request := e4Lease(t, w.server, run)
			request.Proposal = &agentwire.PlanProposal{Summary: "act on the vault audit", Changes: []agentwire.PlanChange{proposed}}
			reply, err := client.Call(t.Context(), request)
			return run, reply, err
		}
		for name, proposed := range changes {
			t.Run(name, func(t *testing.T) {
				w := newCommandWitness(t)
				issue := createTestIssue(t, w.bob, "VAULT", "Vault audit")
				root := commentBy(t, w, issue, "The audit is late.")
				ask := askBy(t, w, issue, "May the audit move to May?", "Yes", "No")
				seedExec(t, w.db, "make the project private", `update projects set owner=$1, visibility='private' where key=$2`, commandWitnessBob, "VAULT")
				run, reply, err := plan(t, w, w.alice, proposed(issue, root, ask))
				e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
				var plans, comments, open int
				query(t, w, `select (select count(*) from going_plans where run_id = $1::uuid),
					(select count(*) from comments where issue_key = $2 and deleted_at is null and not resolved),
					(select count(*) from asks where issue_key = $2 and state = 'open')`, []any{run, issue}, &plans, &comments, &open)
				if plans != 0 || comments != 1 || open != 1 {
					t.Fatalf("alice's refused %s left %d plans, %d open comments and %d open asks; want 0, 1 and 1", name, plans, comments, open)
				}
				owner, _, err := plan(t, w, w.bob, proposed(issue, root, ask))
				query(t, w, `select count(*) from going_plans where run_id = $1::uuid`, []any{owner}, &plans)
				if err != nil || plans != 1 {
					t.Fatalf("bob, who sees the issue, got no plan for the same %s: %d plans, %v", name, plans, err)
				}
			})
		}
	})
}
