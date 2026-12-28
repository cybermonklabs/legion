package api

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestParentApprovalDoesNotSatisfyAPersonsApprovalRequest(t *testing.T) {
	for _, tc := range []struct {
		name                string
		verificationOnly    bool
		combined            bool
		personApprovedSpec  bool
		personApprovedCheck bool
		wantAsk             bool
	}{
		{name: "spec alone", wantAsk: true},
		{name: "Verification alone", verificationOnly: true, wantAsk: true},
		{name: "both parent-approved", combined: true, wantAsk: true},
		{name: "only Verification person-approved", combined: true, personApprovedCheck: true, wantAsk: true},
		{name: "only spec person-approved", combined: true, personApprovedSpec: true, wantAsk: true},
		{name: "both person-approved", combined: true, personApprovedSpec: true, personApprovedCheck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newParentApprovalFixture(t)
			handler := f.rig.handler
			child, verification := f.childWithParentApprovals(t)

			specDoc := model.AskApprovalDocument{ArtifactID: child.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1}
			checkDoc := model.AskApprovalDocument{ArtifactID: verification.Artifact.ID, Name: "verification.md", Version: 2, RequestedVersion: 2}
			if tc.personApprovedSpec {
				reviewDocument(t, handler, specDoc.ArtifactID, "alice", "approved", "")
			}
			if tc.personApprovedCheck {
				reviewDocument(t, handler, checkDoc.ArtifactID, "alice", "approved", "")
			}
			documents := []model.AskApprovalDocument{specDoc}
			switch {
			case tc.verificationOnly:
				documents[0] = checkDoc
			case tc.combined:
				documents = append(documents, checkDoc)
			}
			path := "/api/v1/artifacts/" + documents[0].ArtifactID + "/approval-requests"
			input := map[string]any{"actor": sessionActor(), "include_verification": tc.combined}
			response := sessionRequest(t, handler, http.MethodPost, path, input)
			if tc.wantAsk {
				requireTaken(t, "request a person's approval despite the parent's review", response, http.StatusCreated)
				ask := decodeBody[approvalRequestAsk](t, response).Ask
				if ask == nil || ask.ID == "" {
					t.Fatalf("approval request opened no ask: %s", response.Body)
				}
				open := requireOpenChildApprovalRequest(t, handler, ask.ID, documents...)
				if open.WaitingOn != "human" || open.WaitingOnPerson != "alice" {
					t.Fatalf("approval request waits on %q (%q), want Alice", open.WaitingOn, open.WaitingOnPerson)
				}
				answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
					map[string]any{"selected": []string{"Approve"}, "expected_edited_at": open.EditedAt}, "alice")
				requireTaken(t, "Alice approves the requested versions", answered, http.StatusOK)
				requireAliceAnsweredChildApproval(t, readBlockAsk(t, handler, ask.ID))
				response = sessionRequest(t, handler, http.MethodPost, path, input)
			} else {
				f.requireNoAsk(t, child.Key)
			}
			requireTaken(t, "the standing person approvals need no request", response, http.StatusOK)
			settled := decodeBody[approvalRequestAsk](t, response)
			if settled.Ask != nil || settled.Version != documents[0].Version {
				t.Fatalf("request after person approval = %+v, want no ask at version %d", settled, documents[0].Version)
			}
		})
	}
}

func TestDocumentShowsOpenPersonRequestAlongsideParentApproval(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	handler := f.rig.handler
	child, verification := f.childWithParentApprovals(t)
	documents := []model.AskApprovalDocument{
		{ArtifactID: child.PrimaryArtifactID, Name: "spec.md", Version: 1, RequestedVersion: 1},
		{ArtifactID: verification.Artifact.ID, Name: "verification.md", Version: 2, RequestedVersion: 2},
	}

	currentApproval := func(doc model.AskApprovalDocument) *model.ArtifactApproval {
		t.Helper()
		read := readDocument(t, handler, doc.ArtifactID)
		if read.ID != doc.ArtifactID || read.Approval == nil {
			t.Fatalf("GET /api/v1/artifacts/%s answered %s with approval %+v", doc.ArtifactID, read.ID, read.Approval)
		}
		return read.Approval
	}
	checkParentReview := func(where string, approval *model.ArtifactApproval, review model.ArtifactReview) {
		t.Helper()
		if approval.Kind != "parent_owner" || approval.LatestVersion != review.Version ||
			approval.Version == nil || *approval.Version != review.Version ||
			!reflect.DeepEqual(approval.By, &review.Actor) ||
			approval.At == nil || *approval.At != review.CreatedAt.UTC().Format(time.RFC3339Nano) ||
			!reflect.DeepEqual(approval.ContentSHA256, review.ContentSHA256) {
			t.Errorf("%s for %s = %+v, want the version, kind, actor, time and checksum of the parent review %+v", where, review.ArtifactID, approval, review)
		}
	}
	parentReviews := make([]model.ArtifactReview, len(documents))
	for i, doc := range documents {
		reviews := listReviews(t, handler, doc.ArtifactID)
		if len(reviews) != 1 || reviews[0].State != "approved" || reviews[0].Kind != "parent_owner" ||
			reviews[0].Version != doc.Version || reviews[0].Actor.Kind != "session" || reviews[0].Actor.ID != brokerTestSession ||
			!reviews[0].Actor.Proven || reviews[0].CreatedAt.IsZero() || deref(reviews[0].ContentSHA256) == "" {
			t.Fatalf("reviews of %s = %+v, want the parent architect's approval of v%d", doc.Name, reviews, doc.Version)
		}
		parentReviews[i] = reviews[0]
		if approval := currentApproval(doc); approval.State != "approved" || approval.AskID != nil {
			t.Fatalf("GET %s before the request = %+v, want approved without an ask", doc.Name, approval)
		}
	}

	requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+child.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor(), "include_verification": true})
	requireTaken(t, "open a person approval request for both documents", requested, http.StatusCreated)
	reply := decodeBody[approvalRequestResponse](t, requested)
	if reply.Ask == nil || reply.Ask.ID == "" {
		t.Fatalf("approval request opened no ask: %s", requested.Body)
	}
	open := requireOpenChildApprovalRequest(t, handler, reply.Ask.ID, documents...)
	if open.WaitingOn != "human" || open.WaitingOnPerson != "alice" {
		t.Fatalf("approval request waits on %q (%q), want Alice", open.WaitingOn, open.WaitingOnPerson)
	}
	if reply.Approval.State != "awaiting" || deref(reply.Approval.AskID) != open.ID || reply.Approval.WaitingOn != "human" {
		t.Fatalf("request reply approval = %+v, want awaiting Alice on ask %s", reply.Approval, open.ID)
	}
	checkParentReview("request reply approval", &reply.Approval.ArtifactApproval, parentReviews[0])
	for i, doc := range documents {
		approval := currentApproval(doc)
		if approval.State != "awaiting" || deref(approval.AskID) != open.ID || approval.WaitingOn != "human" ||
			!slices.Equal(approval.Documents, documents) {
			t.Errorf("GET /api/v1/artifacts/%s (%s) with the open request: state=%q ask_id=%q waiting_on=%q documents=%+v, want awaiting on ask %s for %+v",
				doc.ArtifactID, doc.Name, approval.State, deref(approval.AskID), approval.WaitingOn, approval.Documents, open.ID, documents)
		}
		checkParentReview("GET approval with the open request", approval, parentReviews[i])
	}

	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+open.ID+"/answer",
		map[string]any{"selected": []string{"Approve"}, "expected_edited_at": open.EditedAt}, "alice")
	requireTaken(t, "Alice approves both requested versions", answered, http.StatusOK)
	requireAliceAnsweredChildApproval(t, readBlockAsk(t, handler, open.ID))
	for _, doc := range documents {
		approval := currentApproval(doc)
		if approval.State != "approved" || approval.Kind != "person" || approval.Version == nil || *approval.Version != doc.Version ||
			approval.By == nil || approval.By.Kind != "user" || approval.By.ID != "alice" ||
			approval.WaitingOn != "" || approval.RequestedBy != nil || len(approval.Documents) != 0 {
			t.Errorf("GET %s after the answer = %+v, want Alice's approval of v%d with no open request", doc.Name, approval, doc.Version)
		}
	}
}

func TestCarriedPersonApprovalDoesNotSettleACombinedRequestWithParentApproval(t *testing.T) {
	for _, tc := range []struct {
		name           string
		personApproved bool
	}{
		{name: "parent-approved Verification"},
		{name: "person-approved Verification", personApproved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newParentApprovalFixture(t)
			handler := f.rig.handler
			child := f.child(t, f.parentRequirementRef())
			specID := child.PrimaryArtifactID
			verification := f.verification(t, child.Key, f.check("read-check", parentApprovalReadCheck))
			checkID := verification.Artifact.ID
			original := reviewDocument(t, handler, specID, "alice", "approved", "")
			if original.Version != 1 || original.Kind != "person" || original.Actor.Kind != "user" || original.Actor.ID != "alice" {
				t.Fatalf("original spec approval = %+v, want Alice's approval of spec v1", original)
			}
			approvedText := versionMarkdown(t, handler, specID, 1)
			uploadSpec := func(version int, text string) {
				t.Helper()
				response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/artifacts", map[string]any{
					"actor": sessionActor(), "name": "spec.md", "content": text, "precondition": uploadBase(t, handler, specID),
				})
				requireTaken(t, "upload a new spec version", response, http.StatusCreated)
				uploaded := decodeBody[uploadedArtifact](t, response)
				if uploaded.Artifact.ID != specID || uploaded.Version.Number != version {
					t.Fatalf("uploaded spec = %s v%d, want %s v%d", uploaded.Artifact.ID, uploaded.Version.Number, specID, version)
				}
			}
			uploadSpec(2, approvedText+"\nThe title is read once.\n")
			requireNoCarry(t, handler, specID, 1, "stale")
			if tc.personApproved {
				// A person reviewing Verification after the request opens would answer the whole request.
				reviewDocument(t, handler, checkID, "alice", "approved", "")
			}
			request := requestApprovalWithVerification(t, handler, specID)
			specDoc := model.AskApprovalDocument{ArtifactID: specID, Name: "spec.md", Version: 2, RequestedVersion: 2}
			checkDoc := model.AskApprovalDocument{ArtifactID: checkID, Name: "verification.md", Version: 1, RequestedVersion: 1}
			requireOpenChildApprovalRequest(t, handler, request.ID, specDoc, checkDoc)
			if !tc.personApproved {
				requireTaken(t, "parent approves only Verification", f.approve(t, child.Key, parentApprovalOwnerToken,
					map[string]any{"verification_version": 1}), http.StatusCreated)
				f.requireReview(t, checkID, 1)
				requireOpenChildApprovalRequest(t, handler, request.ID, specDoc, checkDoc)
			}

			uploadSpec(3, approvedText)
			if restored := versionMarkdown(t, handler, specID, 3); restored != approvedText {
				t.Fatalf("restored spec v3 = %q, want the approved v1 text %q", restored, approvedText)
			}
			requireReviewCarriedWith(t, handler, specID, 3, 1, restoreSentence(1), &request.ID)
			if reviews := listReviews(t, handler, specID); len(reviews) != 2 || reviews[0].Kind != "person" || reviews[1].ID != original.ID {
				t.Fatalf("spec reviews = %+v, want Alice's original approval and its person carry", reviews)
			}
			if tc.personApproved {
				requireAliceAnsweredChildApproval(t, readBlockAsk(t, handler, request.ID))
				return
			}

			specDoc.Version = 3
			requireOpenChildApprovalRequest(t, handler, request.ID, specDoc, checkDoc)
			f.requireReview(t, checkID, 1)
			reviewDocument(t, handler, checkID, "alice", "approved", "")
			requireAliceAnsweredChildApproval(t, readBlockAsk(t, handler, request.ID))
			for _, doc := range []model.AskApprovalDocument{specDoc, checkDoc} {
				reviews := listReviews(t, handler, doc.ArtifactID)
				if len(reviews) == 0 || reviews[0].Version != doc.Version || reviews[0].Kind != "person" ||
					reviews[0].State != "approved" || reviews[0].Actor.Kind != "user" || reviews[0].Actor.ID != "alice" ||
					reviews[0].CarriesVersion != nil || reviews[0].AskID == nil || *reviews[0].AskID != request.ID {
					t.Fatalf("reviews = %+v, want Alice's direct approval of %s v%d on the combined request", reviews, doc.Name, doc.Version)
				}
			}
		})
	}
}

func TestParentApprovalDoesNotReplaceThePersonsApprovalCardBaseline(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	handler := f.rig.handler
	child := f.child(t, f.parentRequirementRef())
	specID := child.PrimaryArtifactID
	person := reviewDocument(t, handler, specID, "alice", "approved", "")
	if person.Version != 1 || person.Kind != "person" || person.Actor.Kind != "user" || person.Actor.ID != "alice" {
		t.Fatalf("original spec approval = %+v, want Alice's approval of spec v1", person)
	}
	approvedText := versionMarkdown(t, handler, specID, 1)

	additional := fmt.Sprintf("\n:::requirement{#read-date}\nRead the date of an archive entry. [Parent requirement](%s)\n:::\n", f.parentRequirementRef())
	agentUploadAs(t, handler, child.Key, "spec.md", approvedText+additional, nil)
	requireNoCarry(t, handler, specID, 1, "stale")
	requireTaken(t, "parent approves the additional part of the archive read", f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
		"spec_version": 2,
		"divides":      map[string]string{"read-date": f.parentRequirementRef()},
	}), http.StatusCreated)
	reviews := listReviews(t, handler, specID)
	if len(reviews) != 2 || reviews[0].Version != 2 || reviews[0].State != "approved" || reviews[0].Kind != "parent_owner" ||
		reviews[0].Actor.Kind != "session" || reviews[0].Actor.ID != brokerTestSession || !reviews[0].Actor.Proven || reviews[1].ID != person.ID {
		t.Fatalf("spec reviews = %+v, want the parent's v2 approval and Alice's v1 approval", reviews)
	}

	request := requestApproval(t, handler, specID)
	open := requireOpenChildApprovalRequest(t, handler, request.ID,
		model.AskApprovalDocument{ArtifactID: specID, Name: "spec.md", Version: 2, RequestedVersion: 2})
	if open.WaitingOn != "human" || open.WaitingOnPerson != "alice" {
		t.Fatalf("approval request waits on %q (%q), want Alice", open.WaitingOn, open.WaitingOnPerson)
	}
	baseline := open.Approval.Approved
	if baseline == nil || baseline.Version != 1 || baseline.By.Kind != "user" || baseline.By.ID != "alice" ||
		!baseline.By.Proven || baseline.CarriesVersion != nil || baseline.At != person.CreatedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("approval card baseline = %+v, want Alice's direct approval of spec v1", baseline)
	}
	baselineText := versionMarkdown(t, handler, open.Approval.ArtifactID, baseline.Version)
	if baselineText != approvedText || person.ContentSHA256 == nil || *person.ContentSHA256 != contentHash(baselineText) {
		t.Fatalf("approval card baseline text = %q, want the text and hash Alice approved in spec v1 (%q)", baselineText, approvedText)
	}
}

func requireOpenChildApprovalRequest(t *testing.T, handler http.Handler, id string, documents ...model.AskApprovalDocument) model.Ask {
	t.Helper()
	ask := readBlockAsk(t, handler, id)
	if ask.ID != id || ask.Kind != "approval" || ask.State != "open" || ask.Answer != nil || ask.Resolution != nil ||
		ask.Approval == nil || !slices.Equal(ask.Approval.Documents, documents) {
		t.Fatalf("approval request %s = %+v, approval = %+v, want it open and unanswered for %+v", id, ask, ask.Approval, documents)
	}
	return ask
}

func requireAliceAnsweredChildApproval(t *testing.T, ask model.Ask) {
	t.Helper()
	if ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" || !slices.Equal(ask.Answer.Selected, []string{"Approve"}) {
		t.Fatalf("approval request %s = %q, answer = %+v, want Approve by Alice", ask.ID, ask.State, ask.Answer)
	}
}
