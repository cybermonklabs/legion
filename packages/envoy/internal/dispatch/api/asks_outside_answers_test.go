package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func outsideAnswer(t *testing.T, version, login, ask string, body map[string]any) func(http.Handler) *httptest.ResponseRecorder {
	body["expected_edited_at"] = nil
	if version == "v1" {
		return func(handler http.Handler) *httptest.ResponseRecorder {
			return outsidePerson(login).send(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", body)
		}
	}
	body["state"] = "answered"
	return func(handler http.Handler) *httptest.ResponseRecorder {
		return outsidePerson(login).send(t, handler, http.MethodPut, "/api/v2/asks/"+ask+"/state", body)
	}
}

func requireOutsideWinner(t *testing.T, answers []*httptest.ResponseRecorder, loser string) {
	t.Helper()
	if answers[0].Code != http.StatusOK {
		t.Fatalf("the first answer: status=%d body=%s, want 200", answers[0].Code, answers[0].Body.String())
	}
	requireAgreementRefusal(t, "the second answer, on "+loser, answers[1], http.StatusConflict,
		map[string]string{"v1": "ASK_CLOSED", "v2": "ASK_ANSWERED"}[loser])
}

func TestOfTwoAnswersSentAtOnceTheFirstStandsAndTheOtherIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	first, second := rig.backends(t)
	session := outsideSession("session-asks-two-people")
	for _, question := range []struct {
		name string
		open func(t *testing.T, issue outsideIssue) string
	}{
		{"asked by a route", func(t *testing.T, issue outsideIssue) string {
			return decodeBody[outsideAsk](t, session.must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks",
				map[string]any{"question": "Which way?"}, http.StatusCreated)).ID
		}},
		{"written in the document", func(t *testing.T, issue outsideIssue) string {
			session.must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits", outsideInsert(outsideAskBlock("way", "Which way?")), http.StatusOK)
			rig.settle(t, issue.Spec)
			return outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "open"), "way").ID
		}},
	} {
		for _, versions := range [][2]string{{"v1", "v2"}, {"v2", "v1"}} {
			t.Run(question.name+", "+versions[0]+" then "+versions[1], func(t *testing.T) {
				issue := createOutsideIssue(t, rig.handler, "TWO", "Two answers "+question.name+" "+versions[0], "A spec.\n")
				ask := question.open(t, issue)

				requireOutsideWinner(t, rig.queue(t, issue.Key,
					outsideWriter{backend: first, send: outsideAnswer(t, versions[0], "alice", ask, map[string]any{"text": "Left, says alice."})},
					outsideWriter{backend: second, send: outsideAnswer(t, versions[1], "bob", ask, map[string]any{"text": "Right, says bob."})},
				), versions[1])

				rig.settle(t, issue.Spec)
				read := outsideAskAt(t, rig.handler, ask)
				if read.State != "answered" || read.Answer == nil || read.Answer.User != "alice" || read.Answer.Text != "Left, says alice." ||
					len(read.Thread.Answers) != 1 || read.Thread.Answers[0].Text != "Left, says alice." {
					t.Errorf("the question reads %s, want alice's answer alone", asJSON(t, read))
				}
				if events := outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "ask.answered"); len(events) != 1 || events[0].Actor != outsidePerson("alice").actor() {
					t.Errorf("the question has the ask.answered %+v, want one by alice", events)
				}
			})
		}
	}
}

func TestOfTwoDecisionsOfOneApprovalSentAtOnceTheFirstIsRecorded(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	first, second := rig.backends(t)
	type decision struct{ selected, text, state, event string }
	approve := decision{selected: "Approve", state: "approved", event: "artifact.approved"}
	changes := decision{selected: "Request changes", text: "One more round.", state: "changes_requested", event: "artifact.changes_requested"}
	for _, decisions := range [][2]decision{{approve, changes}, {changes, approve}} {
		for _, versions := range [][2]string{{"v1", "v2"}, {"v2", "v1"}} {
			wins := decisions[0]
			t.Run(wins.selected+" on "+versions[0]+", then "+decisions[1].selected+" on "+versions[1], func(t *testing.T) {
				issue := createOutsideIssue(t, rig.handler, "DECIDE", "Two decisions "+wins.selected+" "+versions[0], "A spec.\n")
				ask := decodeBody[outsideApprovalAnswer](t, outsideSession("session-asks-for-approval").must(t, rig.handler, http.MethodPost,
					approvalRequestsAt("v2", issue.Spec), nil, http.StatusCreated)).Ask.ID
				before := len(outsideEventsOf(t, rig.handler, issue.Key))
				decide := func(turn int, login string) func(http.Handler) *httptest.ResponseRecorder {
					body := map[string]any{"selected": []string{decisions[turn].selected}}
					if decisions[turn].text != "" {
						body["text"] = decisions[turn].text
					}
					return outsideAnswer(t, versions[turn], login, ask, body)
				}

				requireOutsideWinner(t, rig.queue(t, issue.Key,
					outsideWriter{backend: first, send: decide(0, "alice")}, outsideWriter{backend: second, send: decide(1, "bob")}), versions[1])

				if reviews := listReviews(t, rig.handler, issue.Spec); len(reviews) != 1 || reviews[0].State != wins.state {
					t.Errorf("the request recorded the reviews %+v, want one, %s", reviews, wins.state)
				}
				if approval := readApproval(t, rig.handler, issue.Spec).Approval; approval == nil || approval.State != wins.state {
					t.Errorf("the request leaves the approval %+v, want %s", approval, wins.state)
				}
				if read := outsideAskAt(t, rig.handler, ask); read.State != "answered" || read.Answer == nil || !slices.Equal(read.Answer.Selected, []string{wins.selected}) {
					t.Errorf("the request reads %s, want it answered with %s", asJSON(t, read), wins.selected)
				}
				if lines, want := outsideEventLines(outsideEventsOf(t, rig.handler, issue.Key)[before:]), []string{"ask.answered", wins.event}; !slices.Equal(lines, want) {
					t.Errorf("the decisions append %q, want %q", lines, want)
				}
			})
		}
	}
}

func TestAnAnswerGivenWhileItsDocumentIsSavedKeepsBoth(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	first, second := rig.backends(t)
	session := outsideSession("session-saves-the-document")
	for _, row := range []struct {
		name                  string
		settlement, saveLeads bool
		events                []string
	}{
		{name: "the answer, then an edit", events: []string{"ask.answered way", "artifact.version", "ask.opened next"}},
		{name: "an edit, then the answer", saveLeads: true, events: []string{"artifact.version", "ask.answered way", "artifact.version", "ask.opened next"}},
		{name: "the answer, then the settlement of an edit", settlement: true, events: []string{"artifact.version", "ask.answered way", "artifact.version", "ask.opened next"}},
		{name: "the settlement of an edit, then the answer", settlement: true, saveLeads: true, events: []string{"artifact.version", "ask.opened next", "ask.answered way", "artifact.version"}},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(row.name+", on "+version, func(t *testing.T) {
				issue := createOutsideIssue(t, rig.handler, "SAVED", "Answered while saved: "+row.name+", on "+version,
					"A spec.\n\n"+outsideAskBlock("way", "Which way?\n\n- Left: West.\n- Right: East."))
				rig.settle(t, issue.Spec)
				ask := outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "open"), "way").ID
				edit := func(handler http.Handler) *httptest.ResponseRecorder {
					return session.send(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits",
						outsideInsert("Saved beside the answer.\n\n"+outsideAskBlock("next", "And then?")))
				}
				save := outsideWriter{backend: second, send: edit}
				if row.settlement {
					if edited := edit(rig.handler); edited.Code != http.StatusOK {
						t.Fatalf("the edit: status=%d body=%s", edited.Code, edited.Body.String())
					}
					save = outsideWriter{settles: issue.Spec}
				}
				writers := []outsideWriter{
					{backend: first, send: outsideAnswer(t, version, "alice", ask, map[string]any{"selected": []string{"Left"}, "text": "West it is."})}, save,
				}
				if row.saveLeads {
					slices.Reverse(writers)
				}

				for index, answer := range rig.queue(t, issue.Key, writers...) {
					if answer != nil && answer.Code != http.StatusOK {
						t.Fatalf("writer %d: status=%d body=%s", index+1, answer.Code, answer.Body.String())
					}
				}

				rig.settle(t, issue.Spec)
				listed := outsideAsksOf(t, rig.handler, issue.Key, "all")
				way, next := outsideAskOfBlock(t, listed, "way"), outsideAskOfBlock(t, listed, "next")
				if len(listed) != 2 || way.ID != ask || way.State != "answered" || way.Answer == nil || way.Answer.Text != "West it is." ||
					!slices.Equal(way.Answer.Selected, []string{"Left"}) || next.State != "open" || next.Author != session.actor() {
					t.Errorf("the document holds the asks %s, want the one answered West and the session's new one", asJSON(t, listed))
				}
				text := outsideTextOf(t, rig.handler, issue.Spec)
				if want := []outsideTextAsk{{BlockID: "way", State: "answered", AnsweredBy: "alice", Answer: "West it is."}, {BlockID: "next", State: "open"}}; !strings.Contains(text.Markdown, "Saved beside the answer.") || !slices.Equal(text.Asks, want) {
					t.Errorf("the document reads %s, want the saved text and the questions %s", asJSON(t, text), asJSON(t, want))
				}
				if lines, want := outsideEventLines(outsideEventsOf(t, rig.handler, issue.Key)), slices.Concat([]string{"issue.created", "ask.opened way"}, row.events); !slices.Equal(lines, want) {
					t.Errorf("the issue holds the events %q, want %q", lines, want)
				}
			})
		}
	}
}

func TestAnAnswerQueuedBehindASaveThatRewordsItsQuestionIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	backend, _ := rig.backends(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			issue := createOutsideIssue(t, rig.handler, "REWORDED", "Reworded under the answer "+version, "A spec.\n\n"+outsideAskBlock("way", "Which way?"))
			rig.settle(t, issue.Spec)
			ask := outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "open"), "way").ID
			before := len(outsideEventsOf(t, rig.handler, issue.Key))
			outsideSession("session-rewords-the-question").must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits",
				map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Which way?", "with": "Which way back?"}}}, http.StatusOK)

			answers := rig.queue(t, issue.Key, outsideWriter{settles: issue.Spec},
				outsideWriter{backend: backend, send: outsideAnswer(t, version, "alice", ask, map[string]any{"text": "West it is."})})

			requireAgreementRefusal(t, "the answer to the old words", answers[1], http.StatusConflict, "ASK_EDITED")
			rig.settle(t, issue.Spec)
			if read := outsideAskAt(t, rig.handler, ask); read.State != "open" || read.Question != "Which way back?" || read.Answer != nil {
				t.Errorf("the refused answer leaves %s, want the open question in its new words", asJSON(t, read))
			}
			if lines, want := outsideEventLines(outsideEventsOf(t, rig.handler, issue.Key)[before:]), []string{"artifact.version", "ask.edited way"}; !slices.Equal(lines, want) {
				t.Errorf("the save and the refused answer append %q, want %q", lines, want)
			}
		})
	}
}
