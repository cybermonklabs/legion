package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachWriteTakesAnAskAsItsRowHoldsItWhereItsNodeDisagrees(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	seedPeople(t, rig.database, mentionBob)
	alice, session, another := outsidePerson("alice"), outsideSession(outsideOddsSession), outsideSession("session-asks-again")
	ask := func(t *testing.T, issue outsideIssue, body map[string]any) string {
		t.Helper()
		return decodeBody[outsideAsk](t, session.must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", body, http.StatusCreated)).ID
	}
	question := func(t *testing.T, issue outsideIssue) string {
		t.Helper()
		return ask(t, issue, map[string]any{"question": "Which way?"})
	}
	block := func(t *testing.T, issue outsideIssue) string {
		t.Helper()
		return outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "all"), "way").ID
	}
	request := func(t *testing.T, issue outsideIssue) string {
		t.Helper()
		return decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", issue.Spec), nil, http.StatusCreated)).Ask.ID
	}
	move := func(t *testing.T, issue outsideIssue, status string) *httptest.ResponseRecorder {
		t.Helper()
		return alice.must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": status}, http.StatusOK)
	}
	west := map[string]any{"state": "answered", "text": "West.", "expected_edited_at": nil}
	declined := map[string]any{"state": "declined", "reason": "Not now."}
	retracted := map[string]any{"state": "retracted", "reason": "No longer needed."}
	put := func(caller outsideCaller, state map[string]any) func(*testing.T, outsideIssue, string) {
		return func(t *testing.T, _ outsideIssue, ask string) {
			t.Helper()
			caller.must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/state", state, http.StatusOK)
		}
	}
	type write func(t *testing.T, issue outsideIssue, ask string) *httptest.ResponseRecorder
	send := func(caller outsideCaller, method, target string, body map[string]any) write {
		return func(t *testing.T, issue outsideIssue, ask string) *httptest.ResponseRecorder {
			t.Helper()
			answered := caller.send(t, rig.handler, method, strings.NewReplacer("{ask}", ask, "{spec}", issue.Spec, "{issue}", issue.Key).Replace(target), body)
			if strings.HasSuffix(target, "/edits") && answered.Code == http.StatusOK {
				rig.settle(t, issue.Spec)
			}
			return answered
		}
	}
	upload := func(spec string) write {
		return func(t *testing.T, issue outsideIssue, _ string) *httptest.ResponseRecorder {
			t.Helper()
			uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "spec.md", spec)
			rig.settle(t, issue.Spec)
			return nil
		}
	}
	facts := func(t *testing.T, ask string, kinds ...string) string {
		t.Helper()
		var held []string
		for _, relation := range outsideRelationsOf(t, rig.database, ask) {
			if slices.Contains(kinds, relation.Kind) {
				held = append(held, relation.Kind+" "+relation.To)
			}
		}
		return strings.Join(held, ", ")
	}
	answer := func(t *testing.T, ask string) (string, string) {
		t.Helper()
		return cmp.Or(facts(t, ask, "answer", "answered_by", "decided_by", "selected"), "none"), facts(t, ask, "answered_at")
	}
	state := func(t *testing.T, ask string) string {
		t.Helper()
		var held []string
		for _, relation := range outsideRelationsOf(t, rig.database, ask) {
			switch relation.Kind {
			case "answer_state":
				held = append(held, relation.To)
			case "resolution":
				var resolution struct{ Kind string }
				if err := json.Unmarshal([]byte(relation.To), &resolution); err != nil {
					t.Fatalf("decode the resolution %s: %v", relation.To, err)
				}
				held = append(held, resolution.Kind)
			}
		}
		return strings.Join(held, " ")
	}
	bob := outsidePerson(mentionBob)
	takeOut := map[string]any{"ops": []map[string]string{{"op": "delete", "block": "way"}}}
	withBlock := "A spec.\n\n" + outsideAskBlock("way", "Which way?")
	beside := createOutsideIssue(t, rig.handler, "ODDWRITES", "The asks that give or take a node's answer", "A spec.\n")

	for _, row := range []struct {
		name    string
		spec    string
		ask     func(*testing.T, outsideIssue) string
		node    func(*testing.T, outsideIssue, string)
		decide  func(*testing.T, outsideIssue, string)
		write   write
		status  int
		code    string
		events  []string
		answer  string
		state   string
		removed string
	}{
		{
			name: "an answer", ask: question, node: put(bob, west), answer: "answer East., answered_by alice, decided_by alice, selected []", status: http.StatusOK, events: []string{"ask.answered of the ask"},
			write: send(alice, http.MethodPut, "/api/v2/asks/{ask}/state", map[string]any{"state": "answered", "text": "East.", "expected_edited_at": nil}),
		},
		{
			name: "an answer over the person's own", ask: question, answer: "answer East., answered_by alice, decided_by alice, selected []", status: http.StatusOK, events: []string{"ask.answered of the ask"},
			write: send(alice, http.MethodPut, "/api/v2/asks/{ask}/state", map[string]any{"state": "answered", "text": "East.", "expected_edited_at": nil}),
		},
		{
			name: "an answer to an ask that its node holds declined", ask: question, node: put(bob, declined), answer: "answer East., answered_by alice, decided_by alice, selected []", state: "answered declined", status: http.StatusOK, events: []string{"ask.answered of the ask"},
			write: send(alice, http.MethodPut, "/api/v2/asks/{ask}/state", map[string]any{"state": "answered", "text": "East.", "expected_edited_at": nil}),
		},
		{
			name: "a decline", ask: question, state: "resolved declined", status: http.StatusOK, events: []string{"ask.resolved of the ask"},
			write: send(alice, http.MethodPut, "/api/v2/asks/{ask}/state", declined),
		},
		{
			name: "a retraction", ask: question, state: "resolved retracted", status: http.StatusOK, events: []string{"ask.resolved of the ask"},
			write: send(session, http.MethodPut, "/api/v2/asks/{ask}/state", retracted),
		},
		{
			name: "the answer that its node holds", ask: question, status: http.StatusOK,
			write: send(alice, http.MethodPut, "/api/v2/asks/{ask}/state", west),
		},
		{
			name: "the decline that its node holds", ask: question, node: put(alice, declined), status: http.StatusOK,
			write: send(alice, http.MethodPut, "/api/v2/asks/{ask}/state", declined),
		},
		{
			name: "the retraction that its node holds", ask: question, node: put(session, retracted), status: http.StatusOK,
			write: send(session, http.MethodPut, "/api/v2/asks/{ask}/state", retracted),
		},
		{
			name: "a reword", ask: question, status: http.StatusOK, events: []string{"ask.edited of the ask"},
			write: send(session, http.MethodPatch, "/api/v2/asks/{ask}", map[string]any{"question": "Which way now?"}),
		},
		{
			name: "a hand-on to another person", ask: question, status: http.StatusOK, events: []string{"ask.asked_of of the ask"},
			write: send(alice, http.MethodPatch, "/api/v2/asks/{ask}", map[string]any{"asked_of": mentionBob}),
		},
		{
			name: "a second request for the same approval", ask: request, status: http.StatusOK, events: []string{"ask.follower_added of the ask"},
			write: send(another, http.MethodPost, "/api/v2/artifacts/{spec}/approval-requests", nil),
		},
		{
			name: "a review of the document", ask: request, node: put(bob, west), answer: `answered_by alice, decided_by alice, selected ["Approve"]`, status: http.StatusCreated, events: []string{"ask.answered of the ask", "artifact.approved of the ask"},
			write: send(alice, http.MethodPost, "/api/v2/artifacts/{spec}/reviews", map[string]any{"state": "approved"}),
		},
		{
			name: "a new version of the document under approval", ask: request, events: []string{"ask.edited of the ask", "artifact.version"},
			write: upload("A spec, revised.\n"),
		},
		{
			name: "a new version without the question's quote", spec: "The quick brown fox.\n", events: []string{"ask.anchor_refreshed of the ask", "artifact.version"},
			ask: func(t *testing.T, issue outsideIssue) string {
				t.Helper()
				return ask(t, issue, map[string]any{"question": "Why brown?", "anchor": map[string]any{"artifact": "spec", "quote": "brown"}})
			},
			write: upload("The quick fox.\n"),
		},
		{
			name: "an edit that rewords the question's block", spec: withBlock, ask: block, status: http.StatusOK, events: []string{"artifact.version", "ask.edited of the ask"},
			write: send(alice, http.MethodPost, "/api/v2/artifacts/{spec}/edits", map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Which way?", "with": "Which way now?"}}}),
		},
		{
			name: "an edit that takes out the question's block", spec: withBlock, ask: block, status: http.StatusBadRequest, code: "INVALID_ASK_BLOCK",
			write: send(alice, http.MethodPost, "/api/v2/artifacts/{spec}/edits", takeOut),
		},
		{
			name: "a browser that takes out the question's block", spec: withBlock, ask: block, state: "resolved retracted", events: []string{"artifact.version", "ask.resolved of the ask"},
			write: func(t *testing.T, issue outsideIssue, _ string) *httptest.ResponseRecorder {
				t.Helper()
				removeBlockAsABrowserDoes(t, rig.documents, issue.Spec, "way")
				rig.settle(t, issue.Spec)
				return nil
			},
		},
		{
			name: "a repair of the closed issue that still holds it", state: "resolved withdrawn", events: []string{"ask.resolved of the ask"},
			ask: func(t *testing.T, issue outsideIssue) string {
				t.Helper()
				move(t, issue, "done")
				move(t, issue, "todo")
				return question(t, issue)
			},
			write: func(t *testing.T, issue outsideIssue, _ string) *httptest.ResponseRecorder {
				t.Helper()
				seedExec(t, rig.database, "the issue closed under its open ask", `update issues set status = 'done', closed_at = now() where key = $1`, issue.Key)
				if _, err := RepairIssueAsks(t.Context(), rig.deps, nil); err != nil {
					t.Fatalf("repair the asks of the closed issues: %v", err)
				}
				return nil
			},
		},
		{
			name: "a session's edit that takes out an answered block", spec: withBlock, ask: block, decide: put(alice, west), status: http.StatusConflict, code: "ANSWERED_ASK_KEPT",
			write: send(session, http.MethodPost, "/api/v2/artifacts/{spec}/edits", takeOut),
		},
		{
			name: "a person's edit that takes out an answered block", spec: withBlock, ask: block, decide: put(alice, west), status: http.StatusOK, events: []string{"artifact.version"},
			write: send(alice, http.MethodPost, "/api/v2/artifacts/{spec}/edits", takeOut), removed: "removed_by alice",
		},
		{
			name: "an edit that puts back the block that a browser took out", spec: withBlock, ask: block, state: "open", status: http.StatusOK, events: []string{"artifact.version", "ask.opened of the ask"},
			decide: func(t *testing.T, issue outsideIssue, _ string) {
				t.Helper()
				removeBlockAsABrowserDoes(t, rig.documents, issue.Spec, "way")
				rig.settle(t, issue.Spec)
			},
			write: send(alice, http.MethodPost, "/api/v2/artifacts/{spec}/edits", outsideInsert(outsideAskBlock("way", "Which way?"))),
		},
		{
			name: "a copy of the question's block in its first wording", spec: withBlock, events: []string{"artifact.created", "artifact.version"},
			ask: func(t *testing.T, issue outsideIssue) string {
				t.Helper()
				alice.must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits",
					map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Which way?", "with": "Which way now?"}}}, http.StatusOK)
				rig.settle(t, issue.Spec)
				return block(t, issue)
			},
			write: func(t *testing.T, issue outsideIssue, _ string) *httptest.ResponseRecorder {
				t.Helper()
				rig.settle(t, uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "copy.md", "A copy.\n\n"+outsideAskBlock("way", "Which way?")).Artifact.ID)
				return nil
			},
		},
		{
			name: "a reopening of the issue whose close withdrew it", ask: question, state: "open", status: http.StatusOK, events: []string{"ask.opened of the ask", "issue.updated"},
			decide: func(t *testing.T, issue outsideIssue, _ string) { t.Helper(); move(t, issue, "done") },
			write:  send(alice, http.MethodPatch, "/api/v2/issues/{issue}", map[string]any{"status": "todo"}),
		},
		{
			name: "a close of the issue and its reopening", ask: question, answer: "none", state: "open", status: http.StatusOK,
			events: []string{"ask.resolved of the ask", "issue.closed", "ask.opened of the ask", "issue.updated"},
			write: func(t *testing.T, issue outsideIssue, _ string) *httptest.ResponseRecorder {
				t.Helper()
				move(t, issue, "done")
				return move(t, issue, "todo")
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := createOutsideIssue(t, rig.handler, "ODDWRITES", row.name, cmp.Or(row.spec, "A spec.\n"))
			rig.settle(t, issue.Spec)
			odd, other := row.ask(t, issue), question(t, beside)
			if row.decide != nil {
				row.decide(t, issue, odd)
				putAsksAtOdds(t, rig.database, odd, other)
			} else {
				if row.node == nil {
					row.node = put(alice, west)
				}
				row.node(t, beside, other)
				putAsksAtOdds(t, rig.database, other, odd)
			}
			before := len(outsideEventsOf(t, rig.handler, issue.Key))
			held, heldAt := answer(t, odd)
			heldState, resolution := state(t, odd), facts(t, odd, "resolution")

			answered := row.write(t, issue, odd)

			if row.code != "" {
				requireAgreementRefusal(t, row.name, answered, row.status, row.code)
			} else if answered != nil && answered.Code != row.status {
				t.Fatalf("status=%d body=%s, want %d", answered.Code, answered.Body.String(), row.status)
			}
			var events []string
			for _, event := range outsideEventsOf(t, rig.handler, issue.Key)[before:] {
				line := event.Type
				if event.Payload.ID == odd || event.Payload.AskID == odd {
					line += " of the ask"
				}
				events = append(events, line)
			}
			if !slices.Equal(events, row.events) {
				t.Errorf("the write appends %q, want %q", events, row.events)
			}
			holds, holdsAt := answer(t, odd)
			if want := cmp.Or(row.answer, held); holds != want {
				t.Errorf("the node held %q and holds %q, want %q", held, holds, want)
			}
			if row.answer == "none" && holdsAt != "" {
				t.Errorf("the node holds no answer, and %q of one", holdsAt)
			}
			if (holdsAt != heldAt) != (row.answer != "") {
				t.Errorf("the node held %q and holds %q, want a new time only of a new answer", heldAt, holdsAt)
			}
			if stands, want := state(t, odd), cmp.Or(row.state, heldState); stands != want {
				t.Errorf("the node held the state %q and holds %q, want %q", heldState, stands, want)
			}
			if stands := facts(t, odd, "resolution"); row.state == "" && stands != resolution {
				t.Errorf("the write left the state, and changed its %q to %q", resolution, stands)
			}
			if removed := facts(t, odd, "removed_by"); removed != row.removed {
				t.Errorf("the graph states %q of who removed the block, want %q", removed, row.removed)
			}
		})
	}
}

func TestARewriteTestsOpenByTheRowAndItsRefineByTheNodeAndThenTheRow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		calls int
		first func(*testing.T, *rewriteRig, string, string)
		then  func(*testing.T, *rewriteRig, string, string)
	}{
		{name: "open in its row alone from the start", calls: 1, first: func(t *testing.T, rig *rewriteRig, odd, other string) {
			outsidePerson("alice").must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+other+"/state",
				map[string]any{"state": "answered", "text": "This one.", "expected_edited_at": nil}, http.StatusOK)
			putAsksAtOdds(t, rig.database, other, odd)
		}},
		{name: "open in its node alone once rewritten", calls: 2, then: func(t *testing.T, rig *rewriteRig, odd, other string) {
			outsidePerson("alice").must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+odd+"/state",
				map[string]any{"state": "answered", "text": "Ship it.", "expected_edited_at": outsideAskAt(t, rig.handler, odd).EditedAt}, http.StatusOK)
			putAsksAtOdds(t, rig.database, odd, other)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged, logger := serverLog()
			rig := newRewriteRigWith(t, []string{"btw", "steer"}, rewriteRigOptions{logger: logger, rules: []modeltest.Rule{refineRule(t)}})
			odd, other := rig.ask(rewriteQuestion), rig.ask("Which store?")
			if row.first != nil {
				row.first(t, rig, odd, other)
			}

			rig.rewrite(odd)
			testwait.Until(t, "the rewrite of the ask", func() (string, bool) {
				asked := outsideAskAt(t, rig.handler, odd).Question
				return asked, asked == rewriteBody
			})
			question := rig.sideQuestionOf(odd)
			if row.then != nil {
				row.then(t, rig, odd, other)
			}
			rig.answerSideQuestion(question, agentAnswer)

			records := testwait.Until(t, "the run's record", func() ([]map[string]string, bool) {
				ended := runRecords(t, logged, "")
				return ended, len(ended) > 0
			})
			if len(records) != 1 || records[0]["outcome"] != "rewritten" || records[0]["refined_ms"] != "0" {
				t.Errorf("the runs' records are %v, want one with its rewrite and no refine", records)
			}
			if rewrite := rewriteOf(t, rig.handler, "/api/v1/asks/"+odd, "alice", odd); rewrite == nil || rewrite.State != model.RewriteRewritten {
				t.Errorf("the ask's rewrite reads %+v, want it rewritten", rewrite)
			}
			if calls := len(rig.rewriteRequests()); calls != row.calls {
				t.Errorf("the model got %d calls, want %d", calls, row.calls)
			}
			if asked := outsideAskAt(t, rig.handler, odd).Question; asked != rewriteBody {
				t.Errorf("the ask asks %q, want its rewrite %q", asked, rewriteBody)
			}
		})
	}
}

// A read of an ask tells of its last rewording by a model. The answer to a write that ends the ask
// does not.
func TestTheAnswerToTheEndOfAnAskTellsOfNoRewording(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw", "aside", "steer"}, modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t)}})
	writer := outsideSession(askWriter)
	for _, write := range []struct {
		method, target string
		body           map[string]any
	}{
		{http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "resolved", "reason": "Settled in the call."}},
		{http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "resolved", "reason": "Settled in the call."}},
	} {
		id := rig.ask(rewriteQuestion)
		rig.rewrite(id)
		rig.waitRewrite(id, model.RewriteRewritten)
		answered := writer.must(t, rig.handler, write.method, fmt.Sprintf(write.target, id), write.body, http.StatusOK)
		if strings.Contains(answered.Body.String(), `"rewrite"`) {
			t.Errorf("%s %s answers with the rewording: %s", write.method, write.target, answered.Body.String())
		}
		if rewriteOf(t, rig.handler, "/api/v1/asks/"+id, "alice", id) == nil {
			t.Errorf("the read of the ask after %s %s tells of no rewording", write.method, write.target)
		}
	}
}
