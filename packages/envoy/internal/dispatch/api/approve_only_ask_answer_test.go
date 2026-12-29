package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

type approveOnlyAsks struct {
	question, approval string
}

func openApproveOnlyAsks(t *testing.T, rig *approveOnlyRig, version approveOnlyVersion) approveOnlyAsks {
	t.Helper()
	issue := createInteractionIssue(t, rig.handler, version.project, "Asks under the approve-only token", "A document to approve.\n")
	opened := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "A plain question for the person?",
		"options":  []map[string]any{{"label": "Yes"}, {"label": "No"}},
		"actor":    sessionActor(),
	})
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the question = %d %s; want 201", opened.Code, opened.Body.String())
	}
	question := decodeBody[struct {
		ID string `json:"id"`
	}](t, opened)
	requested := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{
		"summary": "Approve this document?", "actor": sessionActor(),
	})
	if requested.Code != http.StatusCreated {
		t.Fatalf("open the approval request = %d %s; want 201", requested.Code, requested.Body.String())
	}
	approval := decodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	if question.ID == "" || approval == "" {
		t.Fatalf("the issue's asks are question %q and approval request %q: %s %s", question.ID, approval, opened.Body.String(), requested.Body.String())
	}
	return approveOnlyAsks{question: question.ID, approval: approval}
}

func (version approveOnlyVersion) answering(t *testing.T, rig *approveOnlyRig, token, ask string, selected []string, text string) *http.Request {
	t.Helper()
	body := map[string]any{"selected": selected, "expected_edited_at": nil}
	if text != "" {
		body["text"] = text
	}
	if version.prefix == approveV1.prefix {
		return rig.caller.presenting(t, http.MethodPost, version.prefix+"/asks/"+ask+"/answer", token, body)
	}
	body["state"] = "answered"
	return rig.caller.presenting(t, http.MethodPut, version.prefix+"/asks/"+ask+"/state", token, body)
}

func readAskAsPerson(t *testing.T, rig *approveOnlyRig, ask string) *httptest.ResponseRecorder {
	t.Helper()
	return sessionRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+ask, nil)
}

func TestAnApproveOnlyTokenAnswersAnApprovalAskAndNoOtherAsk(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	for _, version := range approveOnlyVersions {
		t.Run(version.prefix, func(t *testing.T) {
			asks := openApproveOnlyAsks(t, rig, version)

			const written = "free text written by the approve-only token"
			answered := rig.serve(version.answering(t, rig, rig.approveOnly, asks.question, []string{"Yes"}, written))
			if !refusedAsApproveOnly(answered) {
				t.Errorf("the approve-only token's answer of a question ask = %d %s; want 403 %s", answered.Code, answered.Body.String(), contracts.DispatchApproveOnlyToken)
			}
			read := readAskAsPerson(t, rig, asks.question)
			if read.Code != http.StatusOK || strings.Contains(read.Body.String(), written) {
				t.Errorf("the question after the approve-only token's answer = %d %s; want 200 with no answer of that token", read.Code, read.Body.String())
			}

			approved := rig.serve(version.answering(t, rig, rig.approveOnly, asks.approval, []string{"Approve"}, ""))
			if approved.Code != http.StatusOK {
				t.Fatalf("the approve-only token's answer of the approval ask = %d %s; want 200", approved.Code, approved.Body.String())
			}
		})
	}
}

func TestAnApproveOnlyTokenIsRefusedARepeatOfTheAnswerThePersonGaveOnV2(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	asks := openApproveOnlyAsks(t, rig, approveV2)
	answer := func(token string) *httptest.ResponseRecorder {
		return rig.serve(approveV2.answering(t, rig, token, asks.question, []string{"No"}, ""))
	}
	if own := answer(rig.person); own.Code != http.StatusOK {
		t.Fatalf("the person-scoped token's answer of the question = %d %s; want 200", own.Code, own.Body.String())
	}
	if again := answer(rig.person); again.Code != http.StatusOK {
		t.Fatalf("the person-scoped token's repeat of its answer = %d %s; want 200, the answer as it stands", again.Code, again.Body.String())
	}
	if repeat := answer(rig.approveOnly); !refusedAsApproveOnly(repeat) {
		t.Errorf("the approve-only token's repeat of the person's answer of a question ask = %d %s; want 403 %s", repeat.Code, repeat.Body.String(), contracts.DispatchApproveOnlyToken)
	}
}

func TestAnApproveOnlyTokenSendsNoStateOfAnAskButAnswered(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	asks := openApproveOnlyAsks(t, rig, approveV2)
	for _, ask := range []string{asks.approval, asks.question} {
		for _, body := range []map[string]any{
			{"state": "resolved", "reason": "closed by the approve-only token", "actor": sessionActor()},
			{"state": "retracted", "reason": "closed by the approve-only token", "actor": sessionActor()},
			{"state": "declined", "reason": "declined by the approve-only token"},
		} {
			refused := rig.send(t, rig.approveOnly, http.MethodPut, approveV2.prefix+"/asks/"+ask+"/state", body)
			if !refusedAsApproveOnly(refused) {
				t.Errorf("the approve-only token's state %v of ask %s = %d %s; want 403 %s", body["state"], ask, refused.Code, refused.Body.String(), contracts.DispatchApproveOnlyToken)
			}
		}
	}
	for _, ask := range []string{asks.approval, asks.question} {
		read := readAskAsPerson(t, rig, ask)
		if strings.Contains(read.Body.String(), `"state":"resolved"`) || strings.Contains(read.Body.String(), "by the approve-only token") {
			t.Errorf("ask %s after the approve-only token's refused states = %s; want it unmoved", ask, read.Body.String())
		}
	}
}

func TestAnApproveOnlyTokenIsRefusedAKeyedAnswerOfAnAskThatIsNoApprovalRequest(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	for _, version := range approveOnlyVersions {
		t.Run(version.prefix, func(t *testing.T) {
			asks := openApproveOnlyAsks(t, rig, version)
			keyed := func(token, ask, key string, selected []string) *httptest.ResponseRecorder {
				request := version.answering(t, rig, token, ask, selected, "")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.serve(request)
			}
			claims := func(key string) int {
				var held int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&held); err != nil {
					t.Fatal(err)
				}
				return held
			}
			saved, fresh, control := "saved-answer-"+version.project, "unused-key-"+version.project, "approval-answer-"+version.project

			if own := keyed(rig.person, asks.question, saved, []string{"No"}); own.Code != http.StatusOK || replayed(own) {
				t.Fatalf("the person-scoped token's keyed answer of the question = %d %s (replayed %v); want 200, run", own.Code, own.Body.String(), replayed(own))
			}
			if again := keyed(rig.person, asks.question, saved, []string{"No"}); again.Code != http.StatusOK || !replayed(again) {
				t.Fatalf("the person-scoped token's repeat under its key = %d %s (replayed %v); want 200, replayed", again.Code, again.Body.String(), replayed(again))
			}

			stolen := keyed(rig.approveOnly, asks.question, saved, []string{"No"})
			if !refusedAsApproveOnly(stolen) || replayed(stolen) {
				t.Errorf("the approve-only token's request under the person's saved key = %d %s (replayed %v); want 403 %s, not replayed",
					stolen.Code, stolen.Body.String(), replayed(stolen), contracts.DispatchApproveOnlyToken)
			}
			claimed := keyed(rig.approveOnly, asks.question, fresh, []string{"Yes"})
			if !refusedAsApproveOnly(claimed) || replayed(claimed) {
				t.Errorf("the approve-only token's keyed answer of the question = %d %s (replayed %v); want 403 %s, not replayed",
					claimed.Code, claimed.Body.String(), replayed(claimed), contracts.DispatchApproveOnlyToken)
			}
			if held := claims(fresh); held != 0 {
				t.Errorf("the refused keyed answer claimed %d keys; want none", held)
			}

			if first := keyed(rig.approveOnly, asks.approval, control, []string{"Approve"}); first.Code != http.StatusOK || replayed(first) {
				t.Fatalf("the approve-only token's keyed answer of the approval ask = %d %s (replayed %v); want 200, run", first.Code, first.Body.String(), replayed(first))
			}
			if again := keyed(rig.approveOnly, asks.approval, control, []string{"Approve"}); again.Code != http.StatusOK || !replayed(again) {
				t.Fatalf("the approve-only token's repeat under its key = %d %s (replayed %v); want 200, replayed", again.Code, again.Body.String(), replayed(again))
			}
			if held := claims(control); held != 1 {
				t.Errorf("the approval ask's keyed answer holds %d keys; want one", held)
			}
		})
	}
}

func TestAnApproveOnlyTokensKeyedAnswerKeepsVersionSpecificMalformedAskIDRefusals(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	for _, test := range []struct {
		version approveOnlyVersion
		status  int
		code    string
		message string
	}{
		{version: approveV1, status: http.StatusBadRequest, code: "ASK_ID_INPUT",
			message: "ask id must be a whole uuid or a unique prefix of 8 characters or more"},
		{version: approveV2, status: http.StatusNotFound, code: "ASK_NOT_FOUND",
			message: "no ask has the id not-a-uuid"},
	} {
		t.Run(test.version.prefix, func(t *testing.T) {
			key := "malformed-ask-answer-" + test.version.project
			request := test.version.answering(t, rig, rig.approveOnly, "not-a-uuid", []string{"Approve"}, "")
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			answer := rig.serve(request)
			requireRefused(t, answer, test.status, test.code)
			if refusal := decodeBody[refusalAnswer](t, answer); refusal.Error != test.message {
				t.Errorf("the malformed ask id refusal = %q, want %q", refusal.Error, test.message)
			}
			if held, replayed := answer.Header().Get(contracts.IdempotencyKeyHeader), answer.Header().Get(contracts.IdempotencyReplayedHeader); held != "" || replayed != "" {
				t.Errorf("the malformed ask id refusal carries Idempotency-Key %q and Idempotency-Replayed %q, want neither", held, replayed)
			}
		})
	}
	var kept int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 0 {
		t.Errorf("the malformed ask id refusals retained %d request keys, want none", kept)
	}
}
