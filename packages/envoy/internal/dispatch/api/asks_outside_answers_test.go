package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func outsideAnswer(t *testing.T, rig outsideRig, version, login, ask string, body map[string]any) func() *httptest.ResponseRecorder {
	body["expected_edited_at"] = nil
	if version == "v1" {
		return func() *httptest.ResponseRecorder {
			return outsidePerson(login).send(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", body)
		}
	}
	body["state"] = "answered"
	return func() *httptest.ResponseRecorder {
		return outsidePerson(login).send(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/state", body)
	}
}

func TestOfTwoAnswersSentAtOnceOneStandsAndTheOtherIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	session := outsideSession("session-asks-two-people")
	type answered struct {
		issue outsideIssue
		ask   string
		texts [2]string
	}
	var questions []answered
	var sends []func() *httptest.ResponseRecorder
	for index := range 8 {
		issue := createOutsideIssue(t, rig.handler, "TWO", fmt.Sprintf("Two answers %d", index), "A spec.\n")
		var ask string
		if index%2 == 0 {
			ask = decodeBody[outsideAsk](t, session.must(t, rig.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks",
				map[string]any{"question": "Which way?"}, http.StatusCreated)).ID
		} else {
			session.must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits", outsideInsert(outsideAskBlock("way", "Which way?")), http.StatusOK)
			rig.settle(t, issue.Spec)
			ask = outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "open"), "way").ID
		}
		question := answered{issue: issue, ask: ask, texts: [2]string{"Left, says alice.", "Right, says bob."}}
		versions := []string{"v1", "v2"}
		if index >= 4 {
			slices.Reverse(versions)
		}
		sends = append(sends,
			outsideAnswer(t, rig, versions[0], "alice", ask, map[string]any{"text": question.texts[0]}),
			outsideAnswer(t, rig, versions[1], "bob", ask, map[string]any{"text": question.texts[1]}))
		questions = append(questions, question)
	}

	answers := outsideAtOnce(t, "both answers of each question to answer", sends...)

	for index, question := range questions {
		pair, stands := answers[index*2:index*2+2], -1
		for turn, answer := range pair {
			switch {
			case answer.Code == http.StatusOK && stands < 0:
				stands = turn
			case answer.Code == http.StatusOK:
				t.Fatalf("question %d took both answers", index)
			default:
				if code, _ := refusalOf(t, answer); answer.Code != http.StatusConflict || code != "ASK_CLOSED" && code != "ASK_ANSWERED" {
					t.Fatalf("question %d refused an answer with status=%d body=%s, want 409 for an answered question", index, answer.Code, answer.Body.String())
				}
			}
		}
		if stands < 0 {
			t.Fatalf("question %d took neither answer: %s and %s", index, pair[0].Body.String(), pair[1].Body.String())
		}
		rig.settle(t, question.issue.Spec)
		who, text := []string{"alice", "bob"}[stands], question.texts[stands]
		read := outsideAskAt(t, rig.handler, question.ask)
		if read.State != "answered" || read.Answer == nil || read.Answer.User != who || read.Answer.Text != text ||
			len(read.Thread.Answers) != 1 || read.Thread.Answers[0].Text != text {
			t.Errorf("question %d reads %s, want %s's answer %q alone", index, outsideJSON(t, read), who, text)
		}
		events := outsideEventsOfType(outsideEventsOf(t, rig.handler, question.issue.Key), "ask.answered")
		if len(events) != 1 || events[0].Actor != outsidePerson(who).actor() {
			t.Errorf("question %d has the ask.answered %+v, want one by %s", index, events, who)
		}
	}
}

func TestOfTwoDecisionsOfOneApprovalSentAtOnceOneIsRecorded(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	const requests = 6
	var issues []outsideIssue
	var asks []string
	var sends []func() *httptest.ResponseRecorder
	for index := range requests {
		issue := createOutsideIssue(t, rig.handler, "DECIDE", fmt.Sprintf("Two decisions %d", index), "A spec.\n")
		ask := decodeBody[outsideApprovalAnswer](t, outsideSession("session-asks-for-approval").must(t, rig.handler, http.MethodPost,
			approvalRequestsAt("v2", issue.Spec), nil, http.StatusCreated)).Ask.ID
		issues, asks = append(issues, issue), append(asks, ask)
		sends = append(sends,
			outsideAnswer(t, rig, "v2", "alice", ask, map[string]any{"selected": []string{"Approve"}}),
			outsideAnswer(t, rig, "v1", "bob", ask, map[string]any{"selected": []string{"Request changes"}, "text": "One more round."}))
	}

	answers := outsideAtOnce(t, "both decisions of each request to answer", sends...)

	for index, issue := range issues {
		approved, changes := answers[index*2].Code == http.StatusOK, answers[index*2+1].Code == http.StatusOK
		if approved == changes {
			t.Fatalf("request %d: Approve answered %d %s and Request changes %d %s, want one of them taken", index,
				answers[index*2].Code, answers[index*2].Body.String(), answers[index*2+1].Code, answers[index*2+1].Body.String())
		}
		state, event, selected := "approved", "artifact.approved", "Approve"
		if changes {
			state, event, selected = "changes_requested", "artifact.changes_requested", "Request changes"
		}
		if reviews := listReviews(t, rig.handler, issue.Spec); len(reviews) != 1 || reviews[0].State != state {
			t.Errorf("request %d recorded the reviews %+v, want one, %s", index, reviews, state)
		}
		if approval := readApproval(t, rig.handler, issue.Spec).Approval; approval == nil || approval.State != state {
			t.Errorf("request %d leaves the approval %+v, want %s", index, approval, state)
		}
		if ask := outsideAskAt(t, rig.handler, asks[index]); ask.State != "answered" || ask.Answer == nil || !slices.Equal(ask.Answer.Selected, []string{selected}) {
			t.Errorf("request %d reads %s, want it answered with %s", index, outsideJSON(t, ask), selected)
		}
		events := slices.DeleteFunc(outsideEventLines(outsideEventsOf(t, rig.handler, issue.Key)), func(line string) bool {
			return line != "ask.answered" && !strings.HasPrefix(line, "artifact.approved") && !strings.HasPrefix(line, "artifact.changes_requested")
		})
		slices.Sort(events)
		if want := []string{event, "ask.answered"}; !slices.Equal(events, want) {
			t.Errorf("request %d appended %q, want %q", index, events, want)
		}
	}
}

func queueOutsideWriters(t *testing.T, rig outsideRig, issue string, writers ...func()) {
	t.Helper()
	holder, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds %s: %v", issue, err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(t.Context(), holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the owner lock of %s: %v", issue, err)
	}
	for index, start := range writers {
		start()
		storetest.WaitForLockWaiters(t, holder, index+1)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatalf("release the owner lock of %s: %v", issue, err)
	}
}

func TestAnAnswerGivenWhileItsDocumentIsSavedKeepsBoth(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	session := outsideSession("session-saves-the-document")
	for index, row := range []struct {
		name                  string
		settlement, saveLeads bool
	}{
		{name: "the answer, then an edit"},
		{name: "an edit, then the answer", saveLeads: true},
		{name: "the answer, then the settlement of an edit", settlement: true},
		{name: "the settlement of an edit, then the answer", settlement: true, saveLeads: true},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(row.name+", on "+version, func(t *testing.T) {
				issue := createOutsideIssue(t, rig.handler, "SAVED", fmt.Sprintf("Answered while saved %d %s", index, version),
					"A spec.\n\n"+outsideAskBlock("way", "Which way?\n\n- Left: West.\n- Right: East."))
				rig.settle(t, issue.Spec)
				ask := outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "open"), "way").ID
				answered, saved := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
				send := outsideAnswer(t, rig, version, "alice", ask, map[string]any{"selected": []string{"Left"}, "text": "West it is."})
				edit := func() {
					saved <- session.send(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits",
						outsideInsert("Saved beside the answer.\n\n"+outsideAskBlock("next", "And then?")))
				}
				writers := []func(){func() { go func() { answered <- send() }() }, func() { go edit() }}
				if row.settlement {
					edit()
					writers[1] = func() { rig.documents.SettleNow(issue.Spec) }
				}
				if row.saveLeads {
					slices.Reverse(writers)
				}

				queueOutsideWriters(t, rig, issue.Key, writers...)

				for what, answers := range map[string]chan *httptest.ResponseRecorder{"the answer": answered, "the edit": saved} {
					if answer := testwait.Receive(t, what+" to answer", answers); answer.Code != http.StatusOK {
						t.Fatalf("%s: status=%d body=%s", what, answer.Code, answer.Body.String())
					}
				}
				rig.settle(t, issue.Spec)
				listed := outsideAsksOf(t, rig.handler, issue.Key, "all")
				way, next := outsideAskOfBlock(t, listed, "way"), outsideAskOfBlock(t, listed, "next")
				if len(listed) != 2 || way.ID != ask || way.State != "answered" || way.Answer == nil || way.Answer.Text != "West it is." ||
					!slices.Equal(way.Answer.Selected, []string{"Left"}) || next.State != "open" || next.Author != session.actor() {
					t.Errorf("the document holds the asks %s, want the one answered West and the session's new one", outsideJSON(t, listed))
				}
				text := outsideTextOf(t, rig.handler, issue.Spec)
				if want := []outsideTextAsk{{BlockID: "way", State: "answered", AnsweredBy: "alice", Answer: "West it is."}, {BlockID: "next", State: "open"}}; !strings.Contains(text.Markdown, "Saved beside the answer.") || !slices.Equal(text.Asks, want) {
					t.Errorf("the document reads %s, want the saved text and the questions %s", outsideJSON(t, text), outsideJSON(t, want))
				}
				counts := map[string]int{}
				for _, line := range outsideEventLines(outsideEventsOf(t, rig.handler, issue.Key)) {
					if strings.HasPrefix(line, "ask.") {
						counts[line]++
					}
				}
				if want := map[string]int{"ask.opened way": 1, "ask.answered way": 1, "ask.opened next": 1}; fmt.Sprint(counts) != fmt.Sprint(want) {
					t.Errorf("the document's events are %v, want %v", counts, want)
				}
			})
		}
	}
}

func TestAnAnswerQueuedBehindASaveThatRewordsItsQuestionIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			issue := createOutsideIssue(t, rig.handler, "REWORDED", "Reworded under the answer "+version, "A spec.\n\n"+outsideAskBlock("way", "Which way?"))
			rig.settle(t, issue.Spec)
			ask := outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "open"), "way").ID
			outsideSession("session-rewords-the-question").must(t, rig.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits",
				map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Which way?", "with": "Which way back?"}}}, http.StatusOK)
			answered, send := make(chan *httptest.ResponseRecorder, 1), outsideAnswer(t, rig, version, "alice", ask, map[string]any{"text": "West it is."})

			queueOutsideWriters(t, rig, issue.Key,
				func() { rig.documents.SettleNow(issue.Spec) },
				func() { go func() { answered <- send() }() })

			requireOutsideRefusal(t, "the answer to the old words", testwait.Receive(t, "the answer to the old words", answered), http.StatusConflict, "ASK_EDITED")
			rig.settle(t, issue.Spec)
			if read := outsideAskAt(t, rig.handler, ask); read.State != "open" || read.Question != "Which way back?" || read.Answer != nil {
				t.Errorf("the refused answer leaves %s, want the open question in its new words", outsideJSON(t, read))
			}
			if events := outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "ask.answered"); len(events) != 0 {
				t.Errorf("the refused answer appended %d ask.answered, want none", len(events))
			}
		})
	}
}
