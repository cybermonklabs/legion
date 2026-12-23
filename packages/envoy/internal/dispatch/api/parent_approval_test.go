package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	parentApprovalOwnerToken   = "the-parent-architect"
	parentApprovalChildToken   = "the-child-architect"
	parentApprovalChildSession = "ses_b1c2d3e4f5a7"
	parentApprovalDaemonToken  = "daemon-publishes-the-architect"
	parentApprovalDraftCheck   = "The read returns 204."
	parentApprovalReadCheck    = "The read returns 200."
)

func TestParentApprovalPinsTheChildVersionsWithoutAnAsk(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child, verification := f.childWithParentApprovals(t)

	wantVersions := map[string]int{child.PrimaryArtifactID: 1, verification.Artifact.ID: 2}
	for artifactID, version := range wantVersions {
		f.requireReview(t, artifactID, version)
	}
	f.requireReviewHistory(t, child.Key, wantVersions)
	for _, event := range issueEvents(t, f.rig.handler, child.Key) {
		if event.Type != "artifact.approved" {
			continue
		}
		var payload model.ArtifactReviewEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("read approval event: %v", err)
		}
		if want, ok := wantVersions[payload.ArtifactID]; !ok || payload.Version != want ||
			payload.Kind != "parent_owner" || payload.Actor.Kind != "session" || payload.Actor.ID != brokerTestSession ||
			payload.ContentSHA256 == nil || payload.ParentIssueKey == nil || *payload.ParentIssueKey != f.parent.Key {
			t.Fatalf("unexpected approval event: %s", event.Payload)
		}
		delete(wantVersions, payload.ArtifactID)
	}
	if len(wantVersions) != 0 {
		t.Fatalf("reviews emitted no artifact.approved event for %v", wantVersions)
	}
	f.requireNoAsk(t, child.Key)

	draft := f.verification(t, child.Key, f.check("carried", parentApprovalDraftCheck))
	if draft.Artifact.ID != verification.Artifact.ID || draft.Version.Number != 3 {
		t.Fatalf("later draft = %s v%d, want %s v3", draft.Artifact.ID, draft.Version.Number, verification.Artifact.ID)
	}
	approval := readApproval(t, f.rig.handler, draft.Artifact.ID).Approval
	if approval == nil || approval.State != "stale" || approval.LatestVersion != 3 || approval.Version == nil || *approval.Version != 2 {
		t.Fatalf("approval after the draft = %+v, want approved v2 beneath draft v3", approval)
	}
	f.requireReview(t, draft.Artifact.ID, 2)
	f.requireNoAsk(t, child.Key)

	// A checks reader must see the approved assertion, not the draft's weaker text.
	read := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/issues/"+child.Key+"/results", nil, "alice")
	requireTaken(t, "read the child's checks", read, http.StatusOK)
	checks := decodeBody[issueCheckResults](t, read).Checks
	if len(checks) != 1 || checks[0].BlockID != "carried" || checks[0].Version != 2 || checks[0].Text != parentApprovalReadCheck {
		t.Fatalf("checks after the draft = %+v, want only the approved v2 check", checks)
	}
}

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
					map[string]any{"selected": []string{"Approve"}}, "alice")
				requireTaken(t, "Alice approves the requested versions", answered, http.StatusOK)
				requireAliceAnsweredChildApproval(t, readBlockAsk(t, handler, ask.ID))
				response = sessionRequest(t, handler, http.MethodPost, path, input)
			}
			requireTaken(t, "the standing person approvals need no request", response, http.StatusOK)
			settled := decodeBody[approvalRequestAsk](t, response)
			if settled.Ask != nil || settled.Version != documents[0].Version {
				t.Fatalf("request after person approval = %+v, want no ask at version %d", settled, documents[0].Version)
			}
		})
	}
}

func TestTheFormerParentApprovalDoesNotAuthorizeTheChild(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	f.verification(t, child.Key, f.check("new-check", parentApprovalReadCheck))
	input := map[string]any{
		"spec_version": 1, "verification_version": 1,
		"divides": map[string]string{"read-title": f.parentRequirementRef()},
	}
	requireTaken(t, "the original parent approves the child",
		f.approve(t, child.Key, parentApprovalOwnerToken, input), http.StatusCreated)
	f.verification(t, child.Key, f.check("new-check", parentApprovalDraftCheck))

	newParent := asOfIssue(t, f.rig.handler, map[string]any{"project": brokerTestProject, "title": "Report the archive location"})
	changed := dispatchRequest(t, f.rig.handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"parent": newParent.Key}, "alice")
	requireTaken(t, "move the approved child under a different parent", changed, http.StatusOK)
	read := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/issues/"+child.Key+"/results", nil, "alice")
	requireTaken(t, "read checks after changing the parent", read, http.StatusOK)
	checks := decodeBody[issueCheckResults](t, read).Checks
	if len(checks) != 1 || checks[0].Version != 2 || checks[0].Text != parentApprovalDraftCheck {
		t.Fatalf("checks after changing the parent = %+v, want latest v2, not the former parent's v1", checks)
	}
	ask := requestApproval(t, f.rig.handler, child.PrimaryArtifactID)
	if ask.Approval.Version != 1 || ask.Approval.RequestedVersion != 1 {
		t.Fatalf("approval request after changing the parent = %+v, want a person to review spec v1", ask)
	}
}

func TestParentApprovalTakesNewChecksWithoutCarries(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	verification := f.verification(t, child.Key, f.check("new-check", "The read gives the entry's title."))
	requireTaken(t, "parent approves the child's new check without carries", f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
		"spec_version":         1,
		"verification_version": 1,
		"divides":              map[string]string{"read-title": f.parentRequirementRef()},
	}), http.StatusCreated)
	f.requireReview(t, child.PrimaryArtifactID, 1)
	f.requireReview(t, verification.Artifact.ID, 1)
	f.requireNoAsk(t, child.Key)
}

func TestTheParentCannotReplaceThePersonsReview(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	input := map[string]any{
		"spec_version": 1,
		"divides":      map[string]string{"read-title": f.parentRequirementRef()},
	}
	approve := func(status int) {
		t.Helper()
		requireTaken(t, "review the child's first spec", f.approve(t, child.Key, parentApprovalOwnerToken, input), status)
	}
	approve(http.StatusCreated)
	approve(http.StatusOK)
	f.requireReview(t, child.PrimaryArtifactID, 1)

	person := reviewDocument(t, f.rig.handler, child.PrimaryArtifactID, "alice", "approved", "")
	approve(http.StatusOK)
	reviews := listReviews(t, f.rig.handler, child.PrimaryArtifactID)
	if len(reviews) != 2 || reviews[0].ID != person.ID {
		t.Fatalf("parent retry replaced the person's approval: %+v", reviews)
	}
	request := reviewDocument(t, f.rig.handler, child.PrimaryArtifactID, "alice", "changes_requested", "The title must be available in every supported locale.")
	approve(http.StatusConflict)
	reviews = listReviews(t, f.rig.handler, child.PrimaryArtifactID)
	if len(reviews) != 3 || reviews[0].ID != request.ID {
		t.Fatalf("parent retry replaced the person's request for changes: %+v", reviews)
	}
	f.requireNoAsk(t, child.Key)
}

func TestTheParentCannotApprovePastAPersonsRequestForChanges(t *testing.T) {
	for _, document := range []string{"spec", "verification"} {
		t.Run(document, func(t *testing.T) {
			t.Parallel()
			f := newParentApprovalFixture(t)
			child := f.child(t, f.parentRequirementRef())
			slug, field, artifactID := "spec.md", "spec_version", child.PrimaryArtifactID
			text := fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n", f.parentRequirementRef())
			if document == "verification" {
				slug, field = "verification.md", "verification_version"
				text = f.check("new-check", parentApprovalReadCheck)
				artifactID = f.verification(t, child.Key, text).Artifact.ID
			}
			rejected := reviewDocument(t, f.rig.handler, artifactID, "alice", "changes_requested", "Keep this change for a person to review.")
			upload := func(text string, want int) {
				t.Helper()
				next := uploadDocument(t, f.rig.handler, "/api/v1/issues/"+child.Key, slug, text)
				if next.Artifact.ID != artifactID || next.Version.Number != want {
					t.Fatalf("uploaded %s v%d, want %s v%d", next.Artifact.ID, next.Version.Number, artifactID, want)
				}
			}
			upload(text+"\nThe second version changes only this sentence.\n", 2)
			input := map[string]any{field: 2}
			if document == "spec" {
				input["divides"] = map[string]string{"read-title": f.parentRequirementRef()}
			}
			response := f.approve(t, child.Key, parentApprovalOwnerToken, input)
			requireTaken(t, "a prose-only edit cannot bypass the person's verdict", response, http.StatusConflict)
			if code, reason := refusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" ||
				!strings.Contains(reason, artifactID) || !strings.Contains(reason, "version 1") {
				t.Fatalf("refusal = %s: %s, want the submitted document and person's v1 verdict", code, reason)
			}
			if reviews := listReviews(t, f.rig.handler, artifactID); len(reviews) != 1 || reviews[0].ID != rejected.ID {
				t.Fatalf("parent refusal changed reviews: %+v", reviews)
			}
			f.requireNoAsk(t, child.Key)

			person := reviewDocument(t, f.rig.handler, artifactID, "alice", "approved", "")
			if person.Version != 2 {
				t.Fatalf("person approved v%d, want v2", person.Version)
			}
			upload(text+"\nThe third version changes only this sentence.\n", 3)
			input[field] = 3
			requireTaken(t, "the parent can approve after a person's approval",
				f.approve(t, child.Key, parentApprovalOwnerToken, input), http.StatusCreated)
			if reviews := listReviews(t, f.rig.handler, artifactID); len(reviews) != 3 ||
				reviews[0].Version != 3 || reviews[0].Kind != "parent_owner" {
				t.Fatalf("expected the parent to approve v3 after the person's approval of v2: %+v", reviews)
			}
		})
	}
}

func TestParentApprovalDoesNotApproveAnotherProjectsRoot(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	createTestProject(t, f.rig.handler, "OTHER")
	child := asOfIssue(t, f.rig.handler, map[string]any{
		"project": "OTHER", "title": "Read the archive title", "parent": f.parent.Key,
		"spec": ":::requirement{#read-title}\nRead the archive title.\n:::\n",
	})
	response := f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
		"spec_version": 1, "divides": map[string]string{"read-title": f.parentRequirementRef()},
	})
	requireTaken(t, "a parent cannot approve a root of another project", response, http.StatusConflict)
	if code, _ := refusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" {
		t.Fatalf("cross-project root refusal = %q", code)
	}
	if reviews := listReviews(t, f.rig.handler, child.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("the cross-project refusal wrote reviews: %+v", reviews)
	}
	f.requireNoAsk(t, child.Key)
	person := reviewDocument(t, f.rig.handler, child.PrimaryArtifactID, "alice", "approved", "")
	if person.Kind != "person" || person.Version != 1 || person.State != "approved" {
		t.Fatalf("a person could not approve the other project's root: %+v", person)
	}
}

func TestParentApprovalReportsAnOldVersionAndTakesTheCurrentOne(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	first := f.verification(t, child.Key, f.check("check", parentApprovalReadCheck))
	next := f.verification(t, child.Key, f.check("check", parentApprovalDraftCheck))
	if next.Artifact.ID != first.Artifact.ID || next.Version.Number != 2 {
		t.Fatalf("second upload = %+v, want v2 of %s", next, first.Artifact.ID)
	}
	old := f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{"verification_version": 1})
	requireParentApprovalNotice(t, old, first.Artifact.ID, "version 2")
	if reviews := listReviews(t, f.rig.handler, first.Artifact.ID); len(reviews) != 0 {
		t.Fatalf("the old version received a review: %+v", reviews)
	}
	requireTaken(t, "approve the current version", f.approve(t, child.Key, parentApprovalOwnerToken,
		map[string]any{"verification_version": 2}), http.StatusCreated)
	f.requireReview(t, first.Artifact.ID, 2)
}

func TestParentApprovalReportsAMissingDocumentAndTakesItWhenPublished(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	input := map[string]any{
		"spec_version": 1, "verification_version": 1,
		"divides": map[string]string{"read-title": f.parentRequirementRef()},
	}
	requireParentApprovalNotice(t, f.approve(t, child.Key, parentApprovalOwnerToken, input), child.Key, "Verification")
	if reviews := listReviews(t, f.rig.handler, child.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("the missing Verification left a partial spec approval: %+v", reviews)
	}
	verification := f.verification(t, child.Key, f.check("new-check", parentApprovalReadCheck))
	requireTaken(t, "approve the same versions once Verification exists",
		f.approve(t, child.Key, parentApprovalOwnerToken, input), http.StatusCreated)
	f.requireReview(t, child.PrimaryArtifactID, 1)
	f.requireReview(t, verification.Artifact.ID, 1)
}

func TestParentApproveASpecWithNoPriorOrNewRequirements(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := asOfIssue(t, f.rig.handler, map[string]any{
		"project": brokerTestProject, "title": "Describe archive terminology", "parent": f.parent.Key,
		"spec": "This document provides context. It adds no requirements.\n",
	})
	requireTaken(t, "approve context that adds and removes no requirements",
		f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{"spec_version": 1}), http.StatusCreated)
	f.requireReview(t, child.PrimaryArtifactID, 1)

	required := f.child(t, f.parentRequirementRef())
	person := reviewDocument(t, f.rig.handler, required.PrimaryArtifactID, "alice", "approved", "")
	next := uploadDocument(t, f.rig.handler, "/api/v1/issues/"+required.Key, "spec.md", "# Context\n\nThe requirement was removed.\n")
	refused := f.approve(t, required.Key, parentApprovalOwnerToken, map[string]any{"spec_version": next.Version.Number})
	requireTaken(t, "a version with no requirements still cannot remove approved work", refused, http.StatusConflict)
	if code, reason := refusalOf(t, refused); code != "PARENT_APPROVAL_NEEDS_PERSON" || !strings.Contains(reason, "read-title") {
		t.Fatalf("requirement removal = %s: %s", code, reason)
	}
	if reviews := listReviews(t, f.rig.handler, required.PrimaryArtifactID); len(reviews) != 1 || reviews[0].ID != person.ID {
		t.Fatalf("the refusal changed the person's review: %+v", reviews)
	}
}

func TestParentApprovalTakesANewCheckWithTheSameLocalID(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	verification := f.verification(t, child.Key, f.check("carried", "The response includes the archive title."))
	requireTaken(t, "approve a new check whose ID coincides with one in another document",
		f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{"verification_version": 1}), http.StatusCreated)
	f.requireReview(t, verification.Artifact.ID, 1)
}

func TestParentApprovalTakesNonWeakerChangesToExistingChecks(t *testing.T) {
	withMarks := func(text string) string {
		return strings.Replace(text, "}\n", ` subject="production" program="dispatch"}`+"\n", 1)
	}
	t.Run("child check", func(t *testing.T) {
		t.Parallel()
		f := newParentApprovalFixture(t)
		child := f.child(t, f.parentRequirementRef())
		text := f.check("read-check", parentApprovalReadCheck)
		first := f.verification(t, child.Key, text)
		requireTaken(t, "parent approves the initial check",
			f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{"verification_version": 1}), http.StatusCreated)
		next := f.verification(t, child.Key, withMarks(text))
		requireTaken(t, "adding proof marks leaves the child's approved assertion unchanged",
			f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{"verification_version": next.Version.Number}), http.StatusCreated)
		reviews := listReviews(t, f.rig.handler, first.Artifact.ID)
		if len(reviews) != 2 || reviews[0].Version != 2 || reviews[0].Kind != "parent_owner" {
			t.Fatalf("the marked check should have one new parent review: %+v", reviews)
		}
	})
	t.Run("carried parent check", func(t *testing.T) {
		t.Parallel()
		f := newParentApprovalFixture(t)
		child := f.child(t, f.parentRequirementRef())
		verification := f.verification(t, child.Key, withMarks(f.check("read-check", parentApprovalReadCheck)))
		requireTaken(t, "the child keeps the parent assertion and adds proof marks",
			f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
				"verification_version": 1, "carries": map[string]string{"read-check": f.parentCheckRef()},
			}), http.StatusCreated)
		f.requireReview(t, verification.Artifact.ID, 1)
	})
}

func requireParentApprovalNotice(t *testing.T, response *httptest.ResponseRecorder, parts ...string) {
	t.Helper()
	requireTaken(t, "report why no approval was recorded", response, http.StatusOK)
	answer := decodeBody[struct {
		Reviews []model.ArtifactReview `json:"reviews"`
		Notice  string                 `json:"notice"`
	}](t, response)
	if len(answer.Reviews) != 0 || answer.Notice == "" {
		t.Fatalf("expected a notice with no review: %+v", answer)
	}
	for _, part := range parts {
		if !strings.Contains(answer.Notice, part) {
			t.Fatalf("expected the notice to name %q: %s", part, answer.Notice)
		}
	}
}

func TestRestoringApprovedTextDoesNotCarryAParentReview(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	approved := f.check("check", parentApprovalReadCheck)
	first := f.verification(t, child.Key, approved)
	requireTaken(t, "approve the original Verification text", f.approve(t, child.Key, parentApprovalOwnerToken,
		map[string]any{"verification_version": 1}), http.StatusCreated)
	f.verification(t, child.Key, f.check("check", parentApprovalDraftCheck))
	restored := f.verification(t, child.Key, approved)
	if restored.Artifact.ID != first.Artifact.ID || restored.Version.Number != 3 {
		t.Fatalf("restored text = %s v%d, want a new version v3 of %s", restored.Artifact.ID, restored.Version.Number, first.Artifact.ID)
	}
	f.requireReview(t, first.Artifact.ID, 1)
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

func TestParentApprovalJSONRequiresAValidShape(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	review := f.verification(t, child.Key, f.check("check", parentApprovalReadCheck))
	links := map[string]string{"read-title": f.parentRequirementRef()}
	for _, input := range []map[string]any{
		{},
		{"spec_version": 0, "verification_version": 1},
		{"spec_version": -1},
		{"spec_version": nil, "verification_version": 1},
		{"spec_version": 1, "divides": nil},
		{"spec_version": 1, "divides": map[string]any{"read-title": nil}},
		{"verification_version": "1"},
		{"verification_version": 1, "divides": map[string]string{}},
		{"spec_version": 1, "divides": links, "carries": map[string]string{}},
		{"verification_version": 1, "divides": links},
	} {
		bad := f.approve(t, child.Key, parentApprovalOwnerToken, input)
		requireTaken(t, "the request shape does not describe document versions and maps", bad, http.StatusBadRequest)
		if code, _ := refusalOf(t, bad); code != "INVALID_JSON" {
			t.Fatalf("invalid document input %v returned %q, want INVALID_JSON", input, code)
		}
	}
	for _, artifactID := range []string{child.PrimaryArtifactID, review.Artifact.ID} {
		if reviews := listReviews(t, f.rig.handler, artifactID); len(reviews) != 0 {
			t.Fatalf("the rejected input wrote reviews: %+v", reviews)
		}
	}
	requireTaken(t, "the same map with the child spec version", f.approve(t, child.Key, parentApprovalOwnerToken,
		map[string]any{"spec_version": 1, "divides": links, "verification_version": 1,
			"carries": map[string]string{}}), http.StatusCreated)
	f.requireReview(t, child.PrimaryArtifactID, 1)
	f.requireReview(t, review.Artifact.ID, 1)
}

func TestParentApprovalOpenAPIDescribesItsRequiredShape(t *testing.T) {
	t.Parallel()
	schema := newTourContract(t).schemaAt(t, "components", "schemas", "ParentApprovalInput")
	for _, test := range []struct {
		body string
		want bool
	}{
		{`{}`, false},
		{`{"spec_version":0,"verification_version":1}`, false},
		{`{"verification_version":1,"divides":{}}`, false},
		{`{"spec_version":1,"carries":{}}`, false},
		{`{"spec_version":1,"divides":null}`, false},
		{`{"spec_version":1,"divides":{"requirement":null}}`, false},
		{`{"spec_version":1}`, true},
		{`{"verification_version":1}`, true},
		{`{"spec_version":1,"verification_version":2,"divides":{},"carries":{}}`, true},
	} {
		var body any
		if err := json.Unmarshal([]byte(test.body), &body); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(body); (err == nil) != test.want {
			t.Errorf("schema validates %s with %v; want accepted=%t", test.body, err, test.want)
		}
	}
}

func TestParentApprovalRefusesANonOwnerWithoutWriting(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	verification := f.verification(t, child.Key, f.check("new-check", "The read gives the entry's title."))
	f.publishArchitect(t, child.Key, parentApprovalChildSession)
	before := len(issueEvents(t, f.rig.handler, child.Key))
	wrong := f.approve(t, child.Key, parentApprovalChildToken, map[string]any{
		"spec_version":         1,
		"verification_version": 1,
		"divides":              map[string]string{"read-title": f.parentRequirementRef()},
	})
	requireTaken(t, "the child's architect tries to approve its own issue", wrong, http.StatusForbidden)
	if code, _ := refusalOf(t, wrong); code != "PARENT_APPROVER_REQUIRED" {
		t.Fatalf("approval from a different architect returned %q", code)
	}
	for _, artifactID := range []string{child.PrimaryArtifactID, verification.Artifact.ID} {
		if reviews := listReviews(t, f.rig.handler, artifactID); len(reviews) != 0 {
			t.Errorf("non-owner left reviews of %s: %+v", artifactID, reviews)
		}
	}
	if after := len(issueEvents(t, f.rig.handler, child.Key)); after != before {
		t.Errorf("non-owner changed the child's event count from %d to %d", before, after)
	}
	f.requireNoAsk(t, child.Key)
	requireTaken(t, "the parent architect approves the same child", f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
		"spec_version": 1, "verification_version": 1,
		"divides": map[string]string{"read-title": f.parentRequirementRef()},
	}), http.StatusCreated)
	f.requireReview(t, child.PrimaryArtifactID, 1)
}

func TestParentApprovalRequiresAProvenPublicationOfTheOwner(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	if listedProvenSessions(t, f.rig.handler, brokerTestProject) {
		t.Fatal("the fixture project must allow the shared credential to publish role holders")
	}
	child := f.child(t, f.parentRequirementRef())
	verification := f.verification(t, child.Key, f.check("new-check", "The read gives the entry's title."))
	path := "/api/v2/issues/" + f.parent.Key + "/role-holder-session-set"
	holders := parentApprovalArchitectHolder(f.parent.Key, brokerTestSession)
	republished := bearerRequest(t, f.rig.handler, http.MethodPut, path, map[string]any{
		"holders": holders,
		"actor":   daemonSessionOf(brokerTestProject),
	})
	requireTaken(t, "republish the same parent architect using the shared credential", republished, http.StatusOK)
	stored := readRoleHolderSessionSet(t, f.rig.handler, f.parent.Key).Holders
	if len(stored) != 1 || stored[0].Role != "architect" || stored[0].Session != brokerTestSession || stored[0].Claim != holders[0].Claim || !stored[0].WorksStep {
		t.Fatalf("shared publication changed the architect binding: %+v", stored)
	}

	input := map[string]any{
		"spec_version":         1,
		"verification_version": 1,
		"divides":              map[string]string{"read-title": f.parentRequirementRef()},
	}
	before := len(issueEvents(t, f.rig.handler, child.Key))
	requireTaken(t, "the same proven session cannot approve after an unproven publication",
		f.approve(t, child.Key, parentApprovalOwnerToken, input), http.StatusForbidden)
	for _, artifactID := range []string{child.PrimaryArtifactID, verification.Artifact.ID} {
		if reviews := listReviews(t, f.rig.handler, artifactID); len(reviews) != 0 {
			t.Errorf("unproven binding let the architect review %s: %+v", artifactID, reviews)
		}
	}
	if after := len(issueEvents(t, f.rig.handler, child.Key)); after != before {
		t.Errorf("refused approval changed the child's event count from %d to %d", before, after)
	}
	f.requireNoAsk(t, child.Key)

	f.publishArchitect(t, f.parent.Key, brokerTestSession)
	requireTaken(t, "publishing the same binding with the daemon's proven credential restores approval authority",
		f.approve(t, child.Key, parentApprovalOwnerToken, input), http.StatusCreated)
	f.requireReview(t, child.PrimaryArtifactID, 1)
	f.requireReview(t, verification.Artifact.ID, 1)
	f.requireNoAsk(t, child.Key)
}

func TestParentApprovalReportsScopeOrWeakerChecksWithoutAsking(t *testing.T) {
	for _, name := range []string{
		"no approved serves link",
		"changed parent-carried check",
		"removed parent-carried check",
		"changed previous child check",
		"removed previous child check",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newParentApprovalFixture(t)
			serves := f.parentRequirementRef()
			if name == "no approved serves link" {
				uploadDocument(t, f.rig.handler, "/api/v1/issues/"+f.parent.Key, "spec.md",
					":::requirement{#read-entry}\nRead every archive entry.\n:::\n\n:::requirement{#unapproved}\nRead archived invoices.\n:::\n")
				serves = "dispatch://" + f.parent.Key + "/spec#b-unapproved"
			}
			child := f.child(t, serves)
			kept := f.check("new-check", "The read gives the entry's title.")
			var text string
			input := map[string]any{
				"spec_version":         1,
				"verification_version": 1,
				"divides":              map[string]string{"read-title": serves},
			}
			var previousReview string
			switch name {
			case "no approved serves link":
				text = kept
			case "changed parent-carried check", "removed parent-carried check":
				text = kept
				if name == "changed parent-carried check" {
					text += "\n" + f.check("carried", parentApprovalDraftCheck)
				}
				input["carries"] = map[string]string{"carried": f.parentCheckRef()}
			case "changed previous child check", "removed previous child check":
				old := f.verification(t, child.Key, kept+"\n"+f.check("own-check", parentApprovalReadCheck))
				previousReview = reviewDocument(t, f.rig.handler, old.Artifact.ID, "alice", "approved", "").ID
				text = kept
				if name == "changed previous child check" {
					text += "\n" + f.check("own-check", parentApprovalDraftCheck)
				}
				input["verification_version"] = 2
			}
			verification := f.verification(t, child.Key, text)
			if verification.Version.Number != input["verification_version"].(int) {
				t.Fatalf("fixture Verification version = %d, request pins %v", verification.Version.Number, input["verification_version"])
			}
			response := f.approve(t, child.Key, parentApprovalOwnerToken, input)
			requireTaken(t, "report that a person must approve without asking them", response, http.StatusConflict)
			if code, _ := refusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" {
				t.Fatalf("approval needing a person returned %q", code)
			}
			if reviews := listReviews(t, f.rig.handler, child.PrimaryArtifactID); len(reviews) != 0 {
				t.Errorf("refusal left spec reviews: %+v", reviews)
			}
			reviews := listReviews(t, f.rig.handler, verification.Artifact.ID)
			if previousReview == "" && len(reviews) != 0 || previousReview != "" && (len(reviews) != 1 || reviews[0].ID != previousReview) {
				t.Errorf("refusal changed Verification reviews: %+v (previous review %q)", reviews, previousReview)
			}
			artifactID, version := verification.Artifact.ID, verification.Version.Number
			blockID := "own-check"
			if name == "no approved serves link" {
				artifactID, version = child.PrimaryArtifactID, 1
				blockID = "read-title"
			} else if strings.Contains(name, "parent-carried") {
				blockID = "carried"
			}
			f.requireNoAsk(t, child.Key)
			if body := response.Body.String(); !strings.Contains(body, artifactID) ||
				!strings.Contains(body, fmt.Sprintf("v%d", version)) || !strings.Contains(body, blockID) ||
				!strings.Contains(body, "A person must approve") {
				t.Fatalf("refusal did not name the document, exact version, and block %s: %s", blockID, body)
			}
		})
	}
}

func TestParentApprovalRefusalLeavesTheExistingSpecRequestAlone(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	specAsk := requestApproval(t, f.rig.handler, child.PrimaryArtifactID)
	original := f.verification(t, child.Key, f.check("own-check", parentApprovalReadCheck))
	reviewDocument(t, f.rig.handler, original.Artifact.ID, "alice", "approved", "")
	draft := f.verification(t, child.Key, f.check("own-check", parentApprovalDraftCheck))
	if draft.Version.Number != 2 || draft.Artifact.ID != original.Artifact.ID {
		t.Fatalf("Verification draft = %+v, want v2 of %s", draft, original.Artifact.ID)
	}

	input := map[string]any{
		"spec_version": 1, "verification_version": 2,
		"divides": map[string]string{"read-title": f.parentRequirementRef()},
	}
	before := len(issueEvents(t, f.rig.handler, child.Key))
	for range 2 {
		requireTaken(t, "report weaker Verification after a spec-only request",
			f.approve(t, child.Key, parentApprovalOwnerToken, input), http.StatusConflict)
	}
	if after := len(issueEvents(t, f.rig.handler, child.Key)); after != before {
		t.Fatalf("refused parent approval changed the child's event count from %d to %d", before, after)
	}
	path := "/api/v1/issues/" + child.Key + "/asks?state=open"
	read := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, "alice")
	requireTaken(t, "read pending design requests", read, http.StatusOK)
	asks := decodeBody[[]model.Ask](t, read)
	if len(asks) != 1 || asks[0].ID != specAsk.ID ||
		asks[0].Approval == nil || len(asks[0].Approval.Documents) != 1 {
		t.Fatalf("open requests = %+v, want only the original spec request", asks)
	}
	doc := asks[0].Approval.Documents[0]
	if doc.ArtifactID != child.PrimaryArtifactID || doc.Version != 1 || doc.RequestedVersion != 1 {
		t.Fatalf("existing spec request changed: %+v", doc)
	}
}

func TestParentApprovalLeavesBothPersonsApprovalRequestsOpen(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	assignIssue(t, f.rig.handler, child.Key, "bob")
	verification := f.verification(t, child.Key, f.check("new-check", "The read gives the entry's title."))
	specAsk := requestApproval(t, f.rig.handler, child.PrimaryArtifactID)
	checkAsk := requestApproval(t, f.rig.handler, verification.Artifact.ID)
	inbox := &ownDismissFixture{handler: f.rig.handler, database: f.rig.database}
	for _, id := range []string{specAsk.ID, checkAsk.ID} {
		inbox.seedAskWithReaderThread(t, child.Key, id)
	}

	response := f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
		"spec_version": 1, "verification_version": 1,
		"divides": map[string]string{"read-title": f.parentRequirementRef()},
	})
	requireTaken(t, "record reviews without resolving either person's request", response, http.StatusCreated)
	recorded := decodeBody[parentApprovalResponse](t, response).Reviews
	if len(recorded) != 2 || recorded[0].ArtifactID != child.PrimaryArtifactID ||
		recorded[1].ArtifactID != verification.Artifact.ID {
		t.Fatalf("response reviews = %+v, want one review of each submitted document", recorded)
	}
	path := "/api/v1/issues/" + child.Key + "/asks?state=open"
	read := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, "alice")
	requireTaken(t, "read open requests after parent approval", read, http.StatusOK)
	asks := decodeBody[[]model.Ask](t, read)
	if len(asks) != 2 {
		t.Fatalf("open requests = %+v, want both %s and %s still open", asks, specAsk.ID, checkAsk.ID)
	}
	want := map[string]bool{specAsk.ID: true, checkAsk.ID: true}
	for _, ask := range asks {
		if !want[ask.ID] || ask.Answer != nil || ask.Resolution != nil {
			t.Fatalf("parent approval changed the person's request: %+v", ask)
		}
		delete(want, ask.ID)
		requireNoOwnDismissal(t, inbox, ownWrite{person: "alice", rootID: ask.ID})
		requireNoOwnDismissal(t, inbox, ownWrite{person: "bob", rootID: ask.ID})
	}
}

func TestAParentCannotBypassAWithdrawnPersonApproval(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	reviewDocument(t, f.rig.handler, child.PrimaryArtifactID, "alice", "approved", "")
	reviewDocument(t, f.rig.handler, child.PrimaryArtifactID, "alice", "changes_requested", "Reading the title is outside the agreed scope.")
	spec := fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n\nThe title is read once.\n", f.parentRequirementRef())
	next := uploadDocument(t, f.rig.handler, "/api/v1/issues/"+child.Key, "spec.md", spec)
	if next.Artifact.ID != child.PrimaryArtifactID || next.Version.Number != 2 {
		t.Fatalf("child spec upload = %s v%d, want %s v2", next.Artifact.ID, next.Version.Number, child.PrimaryArtifactID)
	}
	requireTaken(t, "a prose edit cannot bypass a person's withdrawal of approval",
		f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{"spec_version": 2}), http.StatusConflict)
	f.requireNoAsk(t, child.Key)
}

func TestAnUnlinkedNewRequirementNeedsAPerson(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	requireTaken(t, "a new requirement with no divides link",
		f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{"spec_version": 1}), http.StatusConflict)
	f.requireNoAsk(t, child.Key)
}

func TestParentApprovalNamesAnUnreadableStoredVersion(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	input := map[string]any{"spec_version": 1, "divides": map[string]string{"read-title": f.parentRequirementRef()}}
	storeDeclaredVersion(t, f.rig.database, f.parent.PrimaryArtifactID, 1, declaredVariant{
		name: "stored spec from a newer build", unknown: true,
	})
	response := f.approve(t, child.Key, parentApprovalOwnerToken, input)
	requireParentApprovalNotice(t, response, f.parent.PrimaryArtifactID, "version 1")
	if reviews := listReviews(t, f.rig.handler, child.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("the unreadable parent document left a review: %+v", reviews)
	}
}

func TestParentApprovalFormRefusalTellsTheArchitectWhatToFix(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixtureOn(t, testServerOptions{specRoots: brokerTestProject + "-1"})
	child := f.child(t, f.parentRequirementRef())
	doc := f.verification(t, child.Key, f.check("check", "The check passes when pull request #12 merges."))
	response := f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{"verification_version": doc.Version.Number})
	requireTaken(t, "refuse a check that breaks the form", response, http.StatusConflict)
	form := decodeBody[specFormError](t, response)
	if form.Code != "SPEC_FORM" || len(form.Findings) == 0 || form.ChangesReason != "" ||
		strings.Contains(form.NextStep, "Request changes") || !strings.Contains(form.NextStep, "fix") && !strings.Contains(form.NextStep, "Fix") {
		t.Fatalf("the form refusal did not tell the architect to fix the text: %+v", form)
	}
	fixed := f.verification(t, child.Key, f.check("check", "The read returns a response."))
	requireTaken(t, "approve the check after it fits the form",
		f.approve(t, child.Key, parentApprovalOwnerToken,
			map[string]any{"verification_version": fixed.Version.Number}), http.StatusCreated)
	f.requireReview(t, fixed.Artifact.ID, fixed.Version.Number)
}

type parentApprovalFixture struct {
	rig    *brokerTokenRig
	caller *brokerCaller
	parent model.Issue
}

func newParentApprovalFixture(t *testing.T) parentApprovalFixture {
	t.Helper()
	return newParentApprovalFixtureOn(t, testServerOptions{})
}

func newParentApprovalFixtureOn(t *testing.T, options testServerOptions) parentApprovalFixture {
	t.Helper()
	options.documentClock = clocktest.Held()
	rig := newBrokerTokenRigOn(t, options)
	caller := newBrokerCaller(t)
	rig.broker.Says(parentApprovalOwnerToken, liveNamedToken(caller.jkt))
	child := liveNamedToken(caller.jkt)
	child.Session = parentApprovalChildSession
	rig.broker.Says(parentApprovalChildToken, child)
	rig.broker.Says(parentApprovalDaemonToken, liveDaemonToken(caller.jkt))

	createTestProject(t, rig.handler, brokerTestProject)
	publishGatedSteps(t, rig.handler, brokerTestProject, []string{"spec", "criteria"})
	parent := asOfIssue(t, rig.handler, map[string]any{
		"project": brokerTestProject, "title": "Serve archive entries",
		"spec": ":::requirement{#read-entry}\nRead every archive entry.\n:::\n",
	})
	f := parentApprovalFixture{rig: rig, caller: caller, parent: parent}
	verification := f.verification(t, parent.Key, f.check("carried", parentApprovalReadCheck))
	for _, artifactID := range []string{parent.PrimaryArtifactID, verification.Artifact.ID} {
		review := reviewDocument(t, rig.handler, artifactID, "alice", "approved", "")
		if review.Version != 1 || review.State != "approved" || review.Kind != "person" || review.Actor.Kind != "user" || review.Actor.ID != "alice" {
			t.Fatalf("parent fixture review = %+v, want Alice's approval of %s v1", review, artifactID)
		}
	}
	f.publishArchitect(t, parent.Key, brokerTestSession)
	return f
}

func (f parentApprovalFixture) publishArchitect(t *testing.T, issue, session string) {
	t.Helper()
	holders := parentApprovalArchitectHolder(issue, session)
	bind := f.rig.serve(f.caller.presenting(t, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", parentApprovalDaemonToken,
		map[string]any{"holders": holders}))
	requireTaken(t, "bind the architect of "+issue+" with the daemon's credential", bind, http.StatusOK)
}

func parentApprovalArchitectHolder(issue, session string) []issueRoleHolderSetEntry {
	return []issueRoleHolderSetEntry{{Role: "architect", Session: session, Claim: claimTokenOf(issue, "architect"), WorksStep: true}}
}

func (f parentApprovalFixture) child(t *testing.T, serves string) model.Issue {
	t.Helper()
	spec := fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n", serves)
	return asOfIssue(t, f.rig.handler, map[string]any{
		"project": brokerTestProject, "title": "Read the archive title", "spec": spec,
		"parent": f.parent.Key, "assignee": "alice",
	})
}

func (f parentApprovalFixture) childWithParentApprovals(t *testing.T) (model.Issue, uploadedArtifact) {
	t.Helper()
	child := f.child(t, f.parentRequirementRef())
	f.verification(t, child.Key, f.check("carried", "The read returns a response."))
	verification := f.verification(t, child.Key, f.check("carried", parentApprovalReadCheck))
	requireTaken(t, "parent approves the child's spec and Verification", f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
		"spec_version":         1,
		"verification_version": 2,
		"divides":              map[string]string{"read-title": f.parentRequirementRef()},
		"carries":              map[string]string{"carried": f.parentCheckRef()},
	}), http.StatusCreated)
	return child, verification
}

func (f parentApprovalFixture) parentRequirementRef() string {
	return "dispatch://" + f.parent.Key + "/spec#b-read-entry"
}

func (f parentApprovalFixture) parentCheckRef() string {
	return "dispatch://" + f.parent.Key + "/artifact/verification-md#b-carried"
}

func (f parentApprovalFixture) check(id, text string) string {
	return fmt.Sprintf(":::check{#%s serves=\"%s\" surface=\"api\" run=\"Read the archive entry.\"}\n%s\n:::\n", id, f.parentRequirementRef(), text)
}

func (f parentApprovalFixture) verification(t *testing.T, issue, text string) uploadedArtifact {
	t.Helper()
	return uploadDocument(t, f.rig.handler, "/api/v1/issues/"+issue, "verification.md", text)
}

func (f parentApprovalFixture) approve(t *testing.T, issue, token string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return f.rig.serve(f.caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/parent-approvals", token, input))
}

func (f parentApprovalFixture) requireReview(t *testing.T, artifactID string, version int) {
	t.Helper()
	reviews := listReviews(t, f.rig.handler, artifactID)
	if len(reviews) != 1 {
		t.Fatalf("reviews of %s = %+v, want exactly one", artifactID, reviews)
	}
	review := reviews[0]
	if review.ArtifactID != artifactID || review.Version != version || review.State != "approved" || review.Kind != "parent_owner" ||
		review.Actor.Kind != "session" || review.Actor.ID != brokerTestSession || !review.Actor.Proven || review.AskID != nil ||
		review.ParentIssueKey == nil || *review.ParentIssueKey != f.parent.Key {
		t.Fatalf("review of %s = %+v, want v%d approved by the proven parent architect without an ask", artifactID, review, version)
	}
	path := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", artifactID, version)
	read := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, "alice")
	requireTaken(t, "read the reviewed version", read, http.StatusOK)
	stored := decodeBody[model.Version](t, read)
	if stored.Number != version || stored.SHA256 == nil || review.ContentSHA256 == nil || *review.ContentSHA256 != *stored.SHA256 {
		t.Fatalf("review of %s v%d does not pin the stored version's content hash: review=%+v, version=%+v", artifactID, version, review, stored)
	}
}

func (f parentApprovalFixture) requireReviewHistory(t *testing.T, child string, wantVersions map[string]int) {
	t.Helper()
	read := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/me/reviews?root="+child+"&through_token=yes", nil, "alice")
	requireTaken(t, "read Alice's delegated reviews on the child", read, http.StatusOK)
	page := decodeBody[myReviewsRead](t, read)
	if len(page.Rows) != len(wantVersions) || page.Total != len(wantVersions) {
		t.Fatalf("delegated history = %s, want one review of each child document", read.Body)
	}
	seen := make(map[string]bool, len(wantVersions))
	for _, row := range page.Rows {
		version, want := wantVersions[row.ArtifactID]
		if !want || seen[row.ArtifactID] || row.Document.ID != row.ArtifactID || row.Version != version ||
			row.Kind != "parent_owner" || row.State != "approved" || row.Actor.Kind != "session" ||
			row.Actor.ID != brokerTestSession || !row.Actor.Proven || row.AskID != nil ||
			row.ParentIssueKey == nil || *row.ParentIssueKey != f.parent.Key {
			t.Fatalf("unexpected delegated review: %+v", row)
		}
		seen[row.ArtifactID] = true
	}
}

func (f parentApprovalFixture) requireNoAsk(t *testing.T, child string) {
	t.Helper()
	path := "/api/v1/issues/" + child + "/asks?state=open"
	read := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, "alice")
	requireTaken(t, "read the child's open asks", read, http.StatusOK)
	asks := decodeBody[[]model.Ask](t, read)
	inboxPath := "/api/v1/inbox?project=" + brokerTestProject
	inbox := gateRows(t, dispatchRequest(t, f.rig.handler, http.MethodGet, inboxPath, nil, "alice"), inboxPath)
	if len(asks) != 0 || len(inbox) != 0 {
		t.Fatalf("unexpected open asks on %s or cards in Alice's Inbox: asks=%+v inbox=%+v", child, asks, inbox)
	}
	for _, event := range issueEvents(t, f.rig.handler, child) {
		if event.Type == "ask.opened" {
			t.Fatalf("unexpected ask.opened event on %s: %s", child, event.Payload)
		}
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
