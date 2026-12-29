package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type approvalCorrectionFixture struct {
	handler http.Handler
	issue   string
	ask     model.Ask
	path    string
	body    map[string]any
}

func closedApprovalForCorrection(t *testing.T, handler http.Handler, both bool) approvalCorrectionFixture {
	t.Helper()
	issue := createInteractionIssue(t, handler, "VER", "Correct a closed approval", "A spec\n")
	if both {
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
	}
	requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor(), "include_verification": both})
	requireTaken(t, "open approval request", requested, http.StatusCreated)
	request := decodeBody[approvalRequestAsk](t, requested)
	want := 1
	if both {
		want = 2
	}
	if request.Ask == nil || len(request.Ask.Approval.Documents) != want {
		t.Fatalf("approval request = %+v, want %d documents", request, want)
	}
	ask := answerAskForChange(t, handler, request.Ask.ID, "alice", "Approve", nil)
	if ask.Answer == nil {
		t.Fatal("approval has no answer")
	}
	documents := make([]map[string]any, 0, want)
	for _, document := range request.Ask.Approval.Documents {
		reviews := listReviews(t, handler, document.ArtifactID)
		if len(reviews) != 1 || reviews[0].AskID == nil || *reviews[0].AskID != ask.ID || reviews[0].Version != document.Version {
			t.Fatalf("reviews for %s = %+v, want one review of the answered request and version", document.ArtifactID, reviews)
		}
		documents = append(documents, map[string]any{
			"artifact_id": document.ArtifactID, "version": document.Version, "expected_review_id": reviews[0].ID,
		})
	}
	return approvalCorrectionFixture{
		handler: handler, issue: issue.Key, ask: ask, path: "/api/v2/asks/" + ask.ID + "/approval-review-corrections",
		body: map[string]any{
			"expected_answer_at": ask.Answer.At, "expected_edited_at": ask.EditedAt, "documents": documents,
			"state": "changes_requested", "reason": "Please clarify the condition.", "actor": sessionActor(),
		},
	}
}

func TestClosedApprovalCorrectionWritesAnswerAndAllNamedReviews(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		both bool
	}{
		{name: "one document"},
		{name: "complete document set", both: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler := newTestHandler(t)
			f := closedApprovalForCorrection(t, handler, tc.both)
			token := mintPersonalToken(t, handler, "alice", "correct-approval", nil)
			f.body["actor"] = map[string]string{"kind": "session", "id": actingSession}
			documents := f.body["documents"].([]map[string]any)
			slices.Reverse(documents)
			corrected := agentRequest(t, handler, http.MethodPost, f.path, f.body, token.Token)
			requireTaken(t, "correct the closed approval", corrected, http.StatusCreated)
			result := decodeBody[struct {
				Ask     model.Ask              `json:"ask"`
				Reviews []model.ArtifactReview `json:"reviews"`
			}](t, corrected)
			answer := result.Ask.Answer
			if result.Ask.ID != f.ask.ID || result.Ask.State != "answered" || answer == nil || answer.User != "alice" ||
				!answer.At.After(f.ask.Answer.At) || !slices.Equal(answer.Selected, []string{"Request changes"}) ||
				answer.Text == nil || *answer.Text != f.body["reason"] {
				t.Fatalf("corrected ask = %+v, answer = %+v", result.Ask, answer)
			}
			requireActingToken(t, "the corrected answer", answer.Act, actingSession, token, model.ScopePerson, model.ScopeApprove)
			if len(result.Reviews) != len(documents) {
				t.Fatalf("returned reviews = %+v, want %d", result.Reviews, len(documents))
			}
			for _, document := range documents {
				id := document["artifact_id"].(string)
				returned := slices.IndexFunc(result.Reviews, func(r model.ArtifactReview) bool { return r.ArtifactID == id })
				reviews := listReviews(t, handler, id)
				if returned < 0 || len(reviews) != 2 || reviews[0].ID != result.Reviews[returned].ID ||
					reviews[1].ID != document["expected_review_id"] || reviews[0].AskID == nil || *reviews[0].AskID != f.ask.ID ||
					reviews[0].Version != document["version"] || reviews[0].State != "changes_requested" || reviews[0].Actor.ID != "alice" ||
					reviews[0].Reason == nil || *reviews[0].Reason != f.body["reason"] {
					t.Fatalf("reviews for %s = %+v, response = %+v", id, reviews, result.Reviews)
				}
				requireActingToken(t, "the corrected review", reviews[0].Actor.Act, actingSession, token, model.ScopePerson, model.ScopeApprove)
			}
			read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+f.issue+"/events", nil, "alice")
			requireTaken(t, "read the closed approval events", read, http.StatusOK)
			var answers []model.AskAnsweredEventPayload
			changed := 0
			for _, event := range decodeBody[[]answerEventRead](t, read) {
				switch event.Type {
				case "ask.answered":
					var payload model.AskAnsweredEventPayload
					if err := json.Unmarshal(event.Payload, &payload); err != nil {
						t.Fatal(err)
					}
					answers = append(answers, payload)
				case "artifact.changes_requested":
					changed++
				}
			}
			if len(answers) != 2 || answers[1].PreviousAnswer == nil || !answers[1].PreviousAnswer.At.Equal(f.ask.Answer.At) || changed != len(documents) {
				t.Fatalf("answer history = %+v, changes-requested events = %d", answers, changed)
			}
		})
	}
}

func TestClosedApprovalCorrectionRejectsStaleReceipts(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	f := closedApprovalForCorrection(t, handler, true)
	documents := f.body["documents"].([]map[string]any)
	for _, tc := range []struct {
		name   string
		login  string
		status int
		code   string
		change func(map[string]any)
	}{
		{"answer moved", "alice", http.StatusConflict, "ASK_ANSWER_CHANGED", func(body map[string]any) {
			body["expected_answer_at"] = f.ask.Answer.At.Add(-time.Second)
		}},
		{"ask reworded", "alice", http.StatusConflict, "ASK_EDITED", func(body map[string]any) {
			body["expected_edited_at"] = f.ask.Answer.At
		}},
		{"missing member", "alice", http.StatusConflict, "REVIEW_VERSION_MOVED", func(body map[string]any) {
			body["documents"] = documents[:1]
		}},
		{"repeated member", "alice", http.StatusBadRequest, "INVALID_REVIEW", func(body map[string]any) {
			body["documents"] = []map[string]any{documents[0], documents[0]}
		}},
		{"stale sibling receipt", "alice", http.StatusConflict, "REVIEW_VERSION_MOVED", func(body map[string]any) {
			second := maps.Clone(documents[1])
			second["expected_review_id"] = uuid.NewString()
			body["documents"] = []map[string]any{documents[0], second}
		}},
		{"different person", "bob", http.StatusForbidden, "NOT_ANSWERER", func(map[string]any) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := maps.Clone(f.body)
			tc.change(body)
			f.requireUnwritten(t, body, tc.login, tc.status, tc.code)
		})
	}
}

func TestClosedApprovalCorrectionRefusesASecondReviewOfTheSameVersion(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	f := closedApprovalForCorrection(t, handler, false)
	document := f.body["documents"].([]map[string]any)[0]
	review := reviewDocument(t, handler, document["artifact_id"].(string), "alice", "approved", "Human review")
	if review.Version != document["version"] || review.ID == document["expected_review_id"] {
		t.Fatalf("superseding review = %+v, original = %+v", review, document)
	}
	f.requireUnwritten(t, f.body, "alice", http.StatusConflict, "REVIEW_VERSION_MOVED")
	wrongAsk := maps.Clone(f.body)
	wrongReview := maps.Clone(document)
	wrongReview["expected_review_id"] = review.ID
	wrongAsk["documents"] = []map[string]any{wrongReview}
	f.requireUnwritten(t, wrongAsk, "alice", http.StatusConflict, "REVIEW_VERSION_MOVED")
}

func (f approvalCorrectionFixture) requireUnwritten(t *testing.T, body map[string]any, login string, status int, code string) {
	t.Helper()
	before := f.reviewEvents(t)
	documents := f.body["documents"].([]map[string]any)
	reviews := map[string][]string{}
	for _, document := range documents {
		id := document["artifact_id"].(string)
		for _, review := range listReviews(t, f.handler, id) {
			reviews[id] = append(reviews[id], review.ID)
		}
		if len(reviews[id]) == 0 {
			t.Fatalf("no original reviews for %s", id)
		}
	}
	response := dispatchRequest(t, f.handler, http.MethodPost, f.path, body, login)
	got, _ := refusalOf(t, response)
	if response.Code != status || got != code {
		t.Fatalf("correction = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	after := f.reviewEvents(t)
	if !slices.Equal(before, after) {
		t.Fatalf("correction wrote events: before %v, after %v", before, after)
	}
	still := readBlockAsk(t, f.handler, f.ask.ID)
	if still.Answer == nil || !still.Answer.At.Equal(f.ask.Answer.At) || !slices.Equal(still.Answer.Selected, []string{"Approve"}) {
		t.Fatalf("correction changed the answer to %+v", still.Answer)
	}
	for id, want := range reviews {
		var have []string
		for _, review := range listReviews(t, f.handler, id) {
			have = append(have, review.ID)
		}
		if !slices.Equal(have, want) {
			t.Fatalf("correction wrote reviews to %s: before %v, after %v", id, want, have)
		}
	}
}

func (f approvalCorrectionFixture) reviewEvents(t *testing.T) []string {
	t.Helper()
	var payloads []string
	for _, event := range issueEvents(t, f.handler, f.issue) {
		switch event.Type {
		case "ask.answered", "artifact.approved", "artifact.changes_requested":
			payloads = append(payloads, string(event.Payload))
		}
	}
	if len(payloads) < 2 {
		t.Fatalf("no original answer and review events: %v", payloads)
	}
	return payloads
}

func TestClosedApprovalCorrectionRefusesAChangedSibling(t *testing.T) {
	t.Parallel()
	for _, settled := range []bool{false, true} {
		name := "unsettled edit"
		if settled {
			name = "new settled version"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options := testServerOptions{}
			if !settled {
				options.documentClock = clocktest.Held()
				options.browserPeers = true
			}
			handler, database, deps := newTestServer(t, options)
			f := closedApprovalForCorrection(t, handler, true)
			document := f.body["documents"].([]map[string]any)[1]
			id := document["artifact_id"].(string)
			version := document["version"].(int)
			if settled {
				reviseDocument(t, handler, id, "One.", "Two.", version+1)
			} else {
				peer := connectBrowserPeer(t, deps.Docs.(*docs.Service), id)
				stored := storedUpdateCount(t, database, id)
				peer.appendParagraph(t, "Two.")
				peer.barrier(t)
				awaitStoredUpdates(t, database, id, stored+1)
				if approval := readApproval(t, handler, id).Approval; approval == nil || approval.LatestVersion != version {
					t.Fatalf("latest approval = %+v, want the original settled version %d", approval, version)
				}
			}
			f.requireUnwritten(t, f.body, "alice", http.StatusConflict, "REVIEW_VERSION_MOVED")
		})
	}
}

func TestClosedApprovalCorrectionCommitsOnlyOneConcurrentChange(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	f := closedApprovalForCorrection(t, handler, true)
	before := len(f.reviewEvents(t))
	start := make(chan struct{})
	answers := make(chan *httptest.ResponseRecorder, 2)
	for _, reason := range []string{"Check the input.", "Check the output."} {
		body := maps.Clone(f.body)
		body["reason"] = reason
		req := newDispatchRequest(t, http.MethodPost, f.path, body, "alice")
		go func() {
			<-start
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			answers <- rec
		}()
	}
	close(start)
	var statuses []int
	for range 2 {
		response := <-answers
		statuses = append(statuses, response.Code)
		if response.Code == http.StatusConflict {
			code, _ := refusalOf(t, response)
			if code != "ASK_ANSWER_CHANGED" {
				t.Fatalf("lost race with %s, want ASK_ANSWER_CHANGED", response.Body.String())
			}
		}
	}
	slices.Sort(statuses)
	if !slices.Equal(statuses, []int{http.StatusCreated, http.StatusConflict}) {
		t.Fatalf("concurrent correction statuses = %v, want one write and one stale answer", statuses)
	}
	if after := len(f.reviewEvents(t)); after != before+3 {
		t.Fatalf("correction events before = %d, after = %d, want one answer and two reviews written", before, after)
	}
	for _, doc := range f.body["documents"].([]map[string]any) {
		if reviews := listReviews(t, handler, doc["artifact_id"].(string)); len(reviews) != 2 {
			t.Fatalf("reviews = %+v, want only the original and one correction", reviews)
		}
	}
}
