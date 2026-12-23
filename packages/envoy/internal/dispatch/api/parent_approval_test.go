package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	child := f.child(t, f.parentRequirementRef())
	f.verification(t, child.Key, f.check("carried", "The read returns a response."))
	verification := f.verification(t, child.Key, f.check("carried", parentApprovalReadCheck))
	requireTaken(t, "parent approves the child's spec and Verification", f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
		"spec_version":         1,
		"verification_version": 2,
		"divides":              map[string]string{"read-title": f.parentRequirementRef()},
		"carries":              map[string]string{"carried": f.parentCheckRef()},
	}), http.StatusCreated)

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
	request := sessionRequest(t, f.rig.handler, http.MethodPost, "/api/v1/artifacts/"+child.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor(), "include_verification": true})
	requireTaken(t, "the ordinary approval request sees both parent approvals", request, http.StatusOK)
	if ask := decodeBody[approvalRequestAsk](t, request).Ask; ask != nil {
		t.Fatalf("the approval request opened an ask despite both approvals: %+v", ask)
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

func TestParentApprovalUsesTheStandardDocumentInputError(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	links := map[string]string{"read-title": f.parentRequirementRef()}
	bad := f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{"divides": links})
	requireTaken(t, "a map without the child spec version", bad, http.StatusBadRequest)
	if code, _ := refusalOf(t, bad); code != "ARTIFACT_INPUT" {
		t.Fatalf("invalid document input returned %q, want ARTIFACT_INPUT", code)
	}
	if reviews := listReviews(t, f.rig.handler, child.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("the rejected input wrote reviews: %+v", reviews)
	}
	requireTaken(t, "the same map with the child spec version", f.approve(t, child.Key, parentApprovalOwnerToken,
		map[string]any{"spec_version": 1, "divides": links}), http.StatusCreated)
	f.requireReview(t, child.PrimaryArtifactID, 1)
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
			if name == "no approved serves link" {
				artifactID, version = child.PrimaryArtifactID, 1
			}
			f.requireNoAsk(t, child.Key)
			if body := response.Body.String(); !strings.Contains(body, artifactID) ||
				!strings.Contains(body, fmt.Sprintf("v%d", version)) || !strings.Contains(body, "A person must approve") {
				t.Fatalf("refusal did not name the document, exact version, and reason: %s", body)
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

func TestParentApprovalSettlesBothSeparateCurrentRequests(t *testing.T) {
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

	requireTaken(t, "approve both documents with separate requests", f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
		"spec_version": 1, "verification_version": 1,
		"divides": map[string]string{"read-title": f.parentRequirementRef()},
	}), http.StatusCreated)
	path := "/api/v1/issues/" + child.Key + "/asks?state=open"
	read := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, "alice")
	requireTaken(t, "read open requests after parent approval", read, http.StatusOK)
	if asks := decodeBody[[]model.Ask](t, read); len(asks) != 0 {
		t.Fatalf("open requests = %+v, want both %s and %s answered", asks, specAsk.ID, checkAsk.ID)
	}
	path = "/api/v1/issues/" + child.Key + "/asks?state=all"
	read = dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, "alice")
	requireTaken(t, "read the parent's settlements", read, http.StatusOK)
	resolved := decodeBody[[]model.Ask](t, read)
	if len(resolved) != 2 {
		t.Fatalf("resolved asks = %+v, want both requests settled by a session", resolved)
	}
	for _, ask := range resolved {
		if ask.Answer != nil || ask.Resolution == nil || ask.Resolution.Actor.Kind != "session" ||
			ask.Resolution.Actor.ID != brokerTestSession {
			t.Fatalf("request %s settlement = %+v, want the parent architect's real session and no person's answer", ask.ID, ask.Resolution)
		}
		requireNoOwnDismissal(t, inbox, ownWrite{person: "alice", rootID: ask.ID})
		requireNoOwnDismissal(t, inbox, ownWrite{person: "bob", rootID: ask.ID})
	}
}

func TestAWithdrawnPersonApprovalNeedsALink(t *testing.T) {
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
	requireTaken(t, "an unlinked requirement whose only person approval was withdrawn",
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

type parentApprovalFixture struct {
	rig    *brokerTokenRig
	caller *brokerCaller
	parent model.Issue
}

func newParentApprovalFixture(t *testing.T) parentApprovalFixture {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{documentClock: clocktest.Held()})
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
	return f.rig.serve(f.caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/parent-approval", token, input))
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
