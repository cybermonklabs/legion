package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func listReviews(t *testing.T, handler http.Handler, artifactID string) []model.ArtifactReview {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/reviews", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list reviews of %s: status=%d body=%s", artifactID, response.Code, response.Body.String())
	}
	return decodeBody[[]model.ArtifactReview](t, response)
}

type approvalRequestAsk struct {
	Ask *struct {
		ID       string `json:"id"`
		Question string `json:"question"`
		Approval struct {
			ArtifactID string                      `json:"artifact_id"`
			Version    int                         `json:"version"`
			Documents  []model.AskApprovalDocument `json:"documents"`
		} `json:"approval"`
	} `json:"ask"`
	Version int `json:"version"`
}

func requireTheApprovalListsTheAsksDocuments(t *testing.T, answer *httptest.ResponseRecorder, listed int) {
	t.Helper()
	answered := decodeBody[struct {
		Ask struct {
			Approval map[string]any `json:"approval"`
		} `json:"ask"`
		Approval map[string]any `json:"approval"`
	}](t, answer)
	documents, lists := answered.Approval["documents"]
	if listed == 0 {
		if lists {
			t.Errorf("the request for one document answers the approval %s, want no list of documents", asJSON(t, answered.Approval))
		}
		return
	}
	asked, _ := answered.Ask.Approval["documents"].([]any)
	if len(asked) != listed || !reflect.DeepEqual(documents, any(asked)) {
		t.Fatalf("the request answers the approval %s beside the ask's %s, want the same %d documents in both", asJSON(t, answered.Approval), asJSON(t, answered.Ask.Approval), listed)
	}
}

func TestApprovalRequestWithTheVerificationDocumentReviewsBoth(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "VER", "Approve both", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	verification := uploadDocument(t, handler, owner, "verification.md", "# Verification\n\nOne.\n")

	requested := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor(), "summary": "A live sync replaces the export.", "include_verification": true})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval of both: status=%d body=%s", requested.Code, requested.Body.String())
	}
	request := decodeBody[approvalRequestAsk](t, requested)
	if request.Ask == nil || len(request.Ask.Approval.Documents) != 2 {
		t.Fatalf("approval ask = %#v, want one ask naming two documents", request.Ask)
	}
	want := "Approve spec.md (version 1) and verification.md (version 1)? A live sync replaces the export."
	if request.Ask.Question != want {
		t.Fatalf("question = %q, want %q", request.Ask.Question, want)
	}
	if request.Ask.Approval.Documents[0].ArtifactID != issue.PrimaryArtifactID ||
		request.Ask.Approval.Documents[1].ArtifactID != verification.Artifact.ID {
		t.Fatalf("documents = %#v, want the spec then the Verification document", request.Ask.Approval.Documents)
	}
	requireTheApprovalListsTheAsksDocuments(t, requested, 2)
	for _, artifactID := range []string{issue.PrimaryArtifactID, verification.Artifact.ID} {
		read := readApproval(t, handler, artifactID)
		if read.Approval == nil || read.Approval.State != "awaiting" || read.Approval.AskID == nil || *read.Approval.AskID != request.Ask.ID {
			t.Fatalf("approval of %s = %#v, want awaiting on the one request", artifactID, read.Approval)
		}
	}

	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+request.Ask.ID+"/answer",
		map[string]any{"selected": []string{"Approve"}}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("approve both: status=%d body=%s", answered.Code, answered.Body.String())
	}
	for _, artifactID := range []string{issue.PrimaryArtifactID, verification.Artifact.ID} {
		reviews := listReviews(t, handler, artifactID)
		if len(reviews) != 1 || reviews[0].State != "approved" || reviews[0].Version != 1 || reviews[0].Kind != "person" {
			t.Fatalf("reviews of %s = %#v, want one person's approval of version 1", artifactID, reviews)
		}
		if read := readApproval(t, handler, artifactID); read.Approval.State != "approved" {
			t.Fatalf("approval of %s after the answer = %#v, want approved", artifactID, read.Approval)
		}
	}
	approvals := 0
	for _, event := range issueEvents(t, handler, issue.Key) {
		if event.Type == "artifact.approved" {
			approvals++
		}
	}
	if approvals != 2 {
		t.Fatalf("artifact.approved events = %d, want one per document", approvals)
	}
}

func TestApprovalRequestWithoutTheFlagLeavesTheVerificationDocumentAlone(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "VER", "Approve the spec", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")

	requested := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": sessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	request := decodeBody[approvalRequestAsk](t, requested)
	if request.Ask == nil || len(request.Ask.Approval.Documents) != 1 || request.Ask.Question != "Approve spec.md (version 1)?" {
		t.Fatalf("approval ask = %#v, want the spec alone", request.Ask)
	}
	requireTheApprovalListsTheAsksDocuments(t, requested, 0)
	if read := readApproval(t, handler, verification.Artifact.ID); read.Approval == nil || read.Approval.State != "draft" {
		t.Fatalf("Verification document while the spec's request is open = %#v, want draft", read.Approval)
	}

	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+request.Ask.ID+"/answer",
		map[string]any{"selected": []string{"Approve"}}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("approve the spec: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if reviews := listReviews(t, handler, verification.Artifact.ID); len(reviews) != 0 {
		t.Fatalf("reviews of the Verification document = %#v, want none", reviews)
	}
}

func TestAskingAgainWithTheVerificationDocumentAnswersBoth(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "VER", "Add the second", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", "# Verification\n\nOne.\n")
	request := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = sessionActor()
		requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", body)
		if requested.Code != http.StatusCreated {
			t.Fatalf("request approval with %v: status=%d body=%s", body, requested.Code, requested.Body.String())
		}
		return requested
	}
	first := decodeBody[approvalRequestAsk](t, request(map[string]any{})).Ask.ID
	uploadDocument(t, handler, owner, "spec.md", "A spec\n\nMore of it.\n")

	both := request(map[string]any{"include_verification": true})
	if joint := decodeBody[approvalRequestAsk](t, both).Ask; joint.ID != first || len(joint.Approval.Documents) != 2 {
		t.Fatalf("asking again with both = %#v, want the open request %s with two documents", joint, first)
	}
	requireTheApprovalListsTheAsksDocuments(t, both, 2)

	uploadDocument(t, handler, owner, "spec.md", "A spec\n\nMore of it, and an end.\n")
	again := request(map[string]any{"summary": "The spec has an end."})
	requireTheApprovalListsTheAsksDocuments(t, again, 2)
	if asked := decodeBody[approvalRequestAsk](t, again).Ask.Approval.Documents; asked[0].RequestedVersion != 3 || asked[1].RequestedVersion != 1 {
		t.Errorf("asking again about a newer spec asks about %s, want its version 3 and version 1 of the Verification document", asJSON(t, asked))
	}
}

func TestARequestBesideAnApprovedSpecListsBothDocumentsEachTime(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "VER", "The spec stands approved", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	verification := uploadDocument(t, handler, owner, "verification.md", "# Verification\n\nOne.\n")
	for _, document := range []string{issue.PrimaryArtifactID, verification.Artifact.ID} {
		reviewDocument(t, handler, document, "alice", "approved", "")
	}
	uploadDocument(t, handler, owner, "verification.md", "# Verification\n\nTwo.\n")

	for _, status := range []int{http.StatusCreated, http.StatusOK} {
		requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
			map[string]any{"actor": sessionActor(), "include_verification": true})
		if requested.Code != status {
			t.Fatalf("request approval of both beside an approved spec: status=%d body=%s, want %d", requested.Code, requested.Body.String(), status)
		}
		requireTheApprovalListsTheAsksDocuments(t, requested, 2)
		if asked := decodeBody[approvalRequestAsk](t, requested).Ask.Approval.Documents; asked[0].Version != 1 || asked[0].RequestedVersion != 1 ||
			asked[1].Version != 2 || asked[1].RequestedVersion != 2 {
			t.Errorf("the request that answered %d asks about %s, want version 1 of the spec and version 2 of the Verification document", status, asJSON(t, asked))
		}
	}
}

func TestApprovalRequestWithTheVerificationDocumentRefusesAnIssueThatHasNone(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "VER", "No verification", "A spec\n")

	refused := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor(), "include_verification": true})
	code, _ := refusalOf(t, refused)
	if refused.Code != http.StatusConflict || code != "NO_VERIFICATION_DOCUMENT" {
		t.Fatalf("request with no Verification document: status=%d code=%s body=%s", refused.Code, code, refused.Body.String())
	}
	if read := readApproval(t, handler, issue.PrimaryArtifactID); read.Approval.State != "draft" {
		t.Fatalf("spec after the refusal = %#v, want draft with nothing opened", read.Approval)
	}
}

func TestApprovalRequestWithTheVerificationDocumentRefusesEveryDocumentButTheSpec(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "VER", "Only the spec", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	verification := uploadDocument(t, handler, owner, "verification.md", "# Verification\n\nOne.\n")
	notes := uploadDocument(t, handler, owner, "notes.md", "# Notes\n\nOne.\n")

	for _, artifactID := range []string{verification.Artifact.ID, notes.Artifact.ID} {
		refused := sessionRequest(t, handler, http.MethodPost,
			"/api/v1/artifacts/"+artifactID+"/approval-requests",
			map[string]any{"actor": sessionActor(), "include_verification": true})
		code, _ := refusalOf(t, refused)
		if refused.Code != http.StatusConflict || code != "NOT_SPEC_DOCUMENT" {
			t.Fatalf("request with include_verification on %s: status=%d code=%s body=%s",
				artifactID, refused.Code, code, refused.Body.String())
		}
		if read := readApproval(t, handler, artifactID); read.Approval.State != "draft" {
			t.Fatalf("%s after the refusal = %#v, want draft with nothing opened", artifactID, read.Approval)
		}
	}

	requested := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+verification.Artifact.ID+"/approval-requests", map[string]any{"actor": sessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval of the Verification document alone: status=%d body=%s", requested.Code, requested.Body.String())
	}
	request := decodeBody[approvalRequestAsk](t, requested)
	if request.Ask == nil || len(request.Ask.Approval.Documents) != 1 ||
		request.Ask.Approval.Documents[0].ArtifactID != verification.Artifact.ID {
		t.Fatalf("approval ask = %#v, want the Verification document alone", request.Ask)
	}
}

func TestANewVerificationVersionMovesTheRequestThatNamesBoth(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "VER", "Move both", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	verification := uploadDocument(t, handler, owner, "verification.md", "# Verification\n\nOne.\n")

	requested := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor(), "include_verification": true})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval of both: status=%d body=%s", requested.Code, requested.Body.String())
	}
	askID := decodeBody[approvalRequestAsk](t, requested).Ask.ID

	uploadDocument(t, handler, owner, "verification.md", "# Verification\n\nTwo.\n")
	moved := readAskDetail(t, handler, askID)
	want := "Approve spec.md (version 1) and verification.md (version 2)?"
	if moved.Question != want || moved.WaitingOn != "agent" {
		t.Fatalf("ask after a new Verification version = %q waiting on %q, want %q waiting on the agent", moved.Question, moved.WaitingOn, want)
	}
	if read := readApproval(t, handler, verification.Artifact.ID); read.Approval.State != "awaiting" || read.Approval.WaitingOn != "agent" {
		t.Fatalf("Verification document after its new version = %#v, want awaiting on the agent", read.Approval)
	}

	returned := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor(), "summary": "Adds the second check."})
	if returned.Code != http.StatusCreated {
		t.Fatalf("hand the request of both back: status=%d body=%s", returned.Code, returned.Body.String())
	}
	requireTheApprovalListsTheAsksDocuments(t, returned, 2)
	stated := requestedVersions(t, handler, issue.Key, askID)
	if want := []string{"ask.opened 1 [1] [1]", "ask.edited 1 [1] [1]", "ask.edited 1 [1] [2]", "ask.handed_back 1 [1] [2]"}; !slices.Equal(stated, want) {
		t.Fatalf("the request's events ask about %q, want %q", stated, want)
	}
}
