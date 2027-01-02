//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type parentApprovalFixture struct {
	Rig    *BrokerTokenRig
	caller *BrokerCaller
	Parent model.Issue
}

func NewParentApprovalFixture(t *testing.T) parentApprovalFixture {
	t.Helper()
	return NewParentApprovalFixtureOn(t, TestServerOptions{})
}

func NewParentApprovalFixtureOn(t *testing.T, options TestServerOptions) parentApprovalFixture {
	t.Helper()
	options.DocumentClock = clocktest.Held()
	rig := NewBrokerTokenRigOn(t, options)
	caller := NewBrokerCaller(t)
	rig.Broker.Says(apitest.ParentApprovalOwnerToken, apitest.LiveNamedToken(caller.Jkt))
	child := apitest.LiveNamedToken(caller.Jkt)
	child.Session = apitest.ParentApprovalChildSession
	rig.Broker.Says(apitest.ParentApprovalChildToken, child)
	rig.Broker.Says(apitest.ParentApprovalDaemonToken, LiveDaemonToken(caller.Jkt))

	apitest.CreateTestProject(t, rig.Handler, apitest.BrokerTestProject)
	apitest.PublishGatedSteps(t, rig.Handler, apitest.BrokerTestProject, []string{"spec", "criteria"})
	parent := apitest.AsOfIssue(t, rig.Handler, map[string]any{
		"project": apitest.BrokerTestProject, "title": "Serve archive entries",
		"spec": ":::requirement{#read-entry}\nRead every archive entry.\n:::\n",
	})
	f := parentApprovalFixture{Rig: rig, caller: caller, Parent: parent}
	verification := f.Verification(t, parent.Key, f.Check("carried", apitest.ParentApprovalReadCheck))
	for _, artifactID := range []string{parent.PrimaryArtifactID, verification.Artifact.ID} {
		review := apitest.ReviewDocument(t, rig.Handler, artifactID, "alice", "approved", "")
		if review.Version != 1 || review.State != "approved" || review.Kind != "person" || review.Actor.Kind != "user" || review.Actor.ID != "alice" {
			t.Fatalf("parent fixture review = %+v, want Alice's approval of %s v1", review, artifactID)
		}
	}
	f.PublishArchitect(t, parent.Key, apitest.BrokerTestSession)
	return f
}

func (f parentApprovalFixture) PublishArchitect(t *testing.T, issue, session string) {
	t.Helper()
	holders := ParentApprovalArchitectHolder(issue, session)
	bind := f.Rig.Serve(f.caller.Presenting(t, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", apitest.ParentApprovalDaemonToken,
		map[string]any{"holders": holders}))
	apitest.RequireTaken(t, "bind the architect of "+issue+" with the daemon's credential", bind, http.StatusOK)
}

func (f parentApprovalFixture) SelectPlan(t *testing.T, issue, artifactID, task string) {
	t.Helper()
	selected := f.Rig.Serve(f.caller.Presenting(t, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+uuid.NewString(), apitest.ParentApprovalDaemonToken,
		map[string]any{
			"source": "owner", "generation": 1, "artifact_id": artifactID, "version": 1,
			"tasks": []map[string]any{{"id": task, "role": "implementer"}},
		}))
	apitest.RequireTaken(t, "select the plan of "+issue+" with the daemon's credential", selected, http.StatusOK)
}

func ParentApprovalArchitectHolder(issue, session string) []legionkit.IssueRoleHolderSetEntryForTest {
	return []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: session, Claim: ClaimTokenOf(issue, "architect"), WorksStep: true}}
}

func (f parentApprovalFixture) Child(t *testing.T, serves string) model.Issue {
	t.Helper()
	spec := fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n", serves)
	return apitest.AsOfIssue(t, f.Rig.Handler, map[string]any{
		"project": apitest.BrokerTestProject, "title": "Read the archive title", "spec": spec,
		"parent": f.Parent.Key, "assignee": "alice",
	})
}

func (f parentApprovalFixture) ChildWithAQuestion(t *testing.T, question string) (child model.Issue, askID string) {
	t.Helper()
	child = f.Child(t, f.ParentRequirementRef())
	requirement := fmt.Sprintf(":::requirement{#read-title}\nRead the title of an archive entry. [Parent requirement](%s)\n:::\n", f.ParentRequirementRef())
	apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+child.Key, "spec.md", requirement+"\n"+question)
	AwaitSettled(t, f.Rig.Database, child.PrimaryArtifactID)
	opened := apitest.DecodeBody[[]model.Ask](t, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/issues/"+child.Key+"/asks", nil, "alice"))
	if len(opened) != 1 {
		t.Fatalf("the asks of %s are %+v, want the one that its spec holds", child.Key, opened)
	}
	return child, opened[0].ID
}

func (f parentApprovalFixture) ApproveSpec(t *testing.T, child string, version int) {
	t.Helper()
	apitest.RequireTaken(t, "parent approves the spec", f.Approve(t, child, apitest.ParentApprovalOwnerToken, map[string]any{
		"spec_version": version, "divides": map[string]string{"read-title": f.ParentRequirementRef()},
	}), http.StatusCreated)
}

func (f parentApprovalFixture) ChildWithParentApprovals(t *testing.T) (model.Issue, apitest.UploadedArtifact) {
	t.Helper()
	child := f.Child(t, f.ParentRequirementRef())
	f.Verification(t, child.Key, f.Check("carried", "The read returns a response."))
	verification := f.Verification(t, child.Key, f.Check("carried", apitest.ParentApprovalReadCheck))
	apitest.RequireTaken(t, "parent approves the child's spec and Verification", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken, map[string]any{
		"spec_version":         1,
		"verification_version": 2,
		"divides":              map[string]string{"read-title": f.ParentRequirementRef()},
		"carries":              map[string]string{"carried": f.ParentCheckRef()},
	}), http.StatusCreated)
	return child, verification
}

func (f parentApprovalFixture) ParentRequirementRef() string {
	return "dispatch://" + f.Parent.Key + "/spec#b-read-entry"
}

func (f parentApprovalFixture) ParentCheckRef() string {
	return "dispatch://" + f.Parent.Key + "/artifact/verification-md#b-carried"
}

func (f parentApprovalFixture) Check(id, text string) string {
	return fmt.Sprintf(":::check{#%s serves=\"%s\" surface=\"api\" run=\"Read the archive entry.\"}\n%s\n:::\n", id, f.ParentRequirementRef(), text)
}

func (f parentApprovalFixture) Verification(t *testing.T, issue, text string) apitest.UploadedArtifact {
	t.Helper()
	return apitest.UploadDocument(t, f.Rig.Handler, "/api/v1/issues/"+issue, "verification.md", text)
}

func (f parentApprovalFixture) Approve(t *testing.T, issue, token string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return f.Rig.Serve(f.caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/parent-approvals", token, input))
}

func (f parentApprovalFixture) RequireReview(t *testing.T, artifactID string, version int) {
	t.Helper()
	listed := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/reviews", nil, "alice")
	apitest.RequireTaken(t, "list the reviews of "+artifactID, listed, http.StatusOK)
	reviews := apitest.DecodeBody[[]documentkit.ArtifactReviewRead](t, listed)
	if len(reviews) != 1 {
		t.Fatalf("reviews of %s = %+v, want exactly one", artifactID, reviews)
	}
	review := reviews[0]
	if review.ArtifactID != artifactID || review.Version != version || review.State != "approved" || review.Kind != "parent_owner" ||
		review.Actor.Kind != "session" || review.Actor.ID != apitest.BrokerTestSession || !review.Actor.Proven || review.AskID != nil ||
		review.ParentIssueKey == nil || *review.ParentIssueKey != f.Parent.Key {
		t.Fatalf("review of %s = %+v, want v%d approved by the proven parent architect without an ask", artifactID, review, version)
	}
	path := fmt.Sprintf("/api/v2/artifacts/%s/versions/%d", artifactID, version)
	read := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, "alice")
	apitest.RequireTaken(t, "read the reviewed version", read, http.StatusOK)
	stored := apitest.DecodeBody[documents.ArtifactVersionText](t, read)
	if stored.Number != version || stored.SHA256 == nil || review.ContentSHA256 == nil || *review.ContentSHA256 != *stored.SHA256 {
		t.Fatalf("review of %s v%d does not pin the stored version's content hash: review=%+v, version=%+v", artifactID, version, review, stored)
	}
}

func (f parentApprovalFixture) RequireReviewHistory(t *testing.T, child string, wantVersions map[string]int) {
	t.Helper()
	read := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/me/reviews?root="+child+"&through_token=true", nil, "alice")
	apitest.RequireTaken(t, "read Alice's delegated reviews on the child", read, http.StatusOK)
	NewTourContract(t).Hold(t, TableRoute(t, "GET /api/v2/me/reviews"), read)
	page := apitest.DecodeBody[core.PageForTest[documents.MyReviewRead]](t, read)
	if len(page.Items) != len(wantVersions) || page.Total != len(wantVersions) {
		t.Fatalf("delegated history = %s, want one review of each child document", read.Body)
	}
	seen := make(map[string]bool, len(wantVersions))
	for _, row := range page.Items {
		version, want := wantVersions[row.ArtifactID]
		if !want || seen[row.ArtifactID] || row.Document.ID != row.ArtifactID || row.Version != version ||
			row.Kind != "parent_owner" || row.State != "approved" || row.Actor.Kind != "session" ||
			row.Actor.ID != apitest.BrokerTestSession || !row.Actor.Proven || row.AskID != nil ||
			row.ParentIssueKey == nil || *row.ParentIssueKey != f.Parent.Key {
			t.Fatalf("unexpected delegated review: %+v", row)
		}
		seen[row.ArtifactID] = true
	}
}

func (f parentApprovalFixture) RequireNoAsk(t *testing.T, child string) {
	t.Helper()
	path := "/api/v1/issues/" + child + "/asks?state=open"
	read := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, "alice")
	apitest.RequireTaken(t, "read the child's open asks", read, http.StatusOK)
	asks := apitest.DecodeBody[[]displaymodel.IssueAskRow](t, read)
	waiting := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/inbox?project="+apitest.BrokerTestProject, nil, "alice")
	apitest.RequireTaken(t, "read Alice's Inbox", waiting, http.StatusOK)
	inbox := apitest.DecodeBody[[]inbox.InboxAsk](t, waiting)
	if len(asks) != 0 || len(inbox) != 0 {
		t.Fatalf("unexpected open asks on %s or cards in Alice's Inbox: asks=%+v inbox=%+v", child, asks, inbox)
	}
	events := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v1/issues/"+child+"/events", nil, "alice")
	apitest.RequireTaken(t, "read the child's events", events, http.StatusOK)
	for _, event := range apitest.DecodeBody[[]core.ScopedEvent](t, events) {
		if event.Type == "ask.opened" {
			t.Fatalf("unexpected ask.opened event on %s: %v", child, event.Payload)
		}
	}
}
