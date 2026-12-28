package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

type outsideApprovalAnswer struct {
	Ask        *outsideAsk `json:"ask"`
	ArtifactID string      `json:"artifact_id"`
	Version    int         `json:"version"`
	Approval   struct {
		State         string        `json:"state"`
		LatestVersion int           `json:"latest_version"`
		AskID         string        `json:"ask_id"`
		WaitingOn     string        `json:"waiting_on"`
		RequestedBy   *outsideActor `json:"requested_by"`
	} `json:"approval"`
	Coverage []string `json:"coverage"`
}

var outsideApprovalOptions = []outsideOption{
	{Label: "Approve", Description: "Approve this version of the document."},
	{Label: "Request changes", Description: "Say what must change before it can be approved."},
}

func approvalRequestsAt(version, document string) string {
	return "/api/" + version + "/artifacts/" + document + "/approval-requests"
}

func uploadOutsideDocument(t testing.TB, handler http.Handler, issue, name, content string) string {
	t.Helper()
	target := "/api/v1/issues/" + issue + "/artifacts"
	body := map[string]any{"name": name, "content": content}
	for _, held := range outsideRead[[]struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}](t, handler, target) {
		if held.Name == name {
			body["precondition"] = map[string]string{"document": outsideRead[struct {
				Token string `json:"token"`
			}](t, handler, "/api/v1/artifacts/"+held.ID+"/text").Token}
		}
	}
	return decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, outsidePerson("alice").must(t, handler, http.MethodPost, target, body, http.StatusCreated)).Artifact.ID
}

func TestFirstApprovalRequestsSentAtOnceOpenOneRequest(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	const documents = 8
	sessions := outsideNames("session-approval-at-once", 4)
	var issues []outsideIssue
	var sends []func() *httptest.ResponseRecorder
	for index := range documents {
		issue := createOutsideIssue(t, rig.handler, "ONCE", fmt.Sprintf("Approve at once %d", index), "A spec.\n")
		issues = append(issues, issue)
		for turn, session := range sessions {
			version := []string{"v1", "v2"}[turn%2]
			sends = append(sends, func() *httptest.ResponseRecorder {
				return outsideSession(session).send(t, rig.handler, http.MethodPost, approvalRequestsAt(version, issue.Spec), map[string]any{})
			})
		}
	}

	answers := outsideAtOnce(t, "every approval request sent at once to answer", sends...)

	for index, issue := range issues {
		asks := outsideAsksOf(t, rig.handler, issue.Key, "all")
		if len(asks) != 1 || asks[0].Kind != "approval" || asks[0].State != "open" {
			t.Fatalf("%s, asked for approval %d times at once, has the asks %s, want one open request", issue.Key, len(sessions), outsideJSON(t, asks))
		}
		if followers := asks[0].followers(); !slices.Equal(followers, sessions) {
			t.Errorf("the sessions that follow the request of %s = %v, want each that asked, %v", issue.Key, followers, sessions)
		}
		opened := 0
		for _, answer := range answers[index*len(sessions) : (index+1)*len(sessions)] {
			if answer.Code == http.StatusCreated {
				opened++
			} else if answer.Code != http.StatusOK {
				t.Fatalf("an approval request of %s: status=%d body=%s, want 201 or 200", issue.Key, answer.Code, answer.Body.String())
			}
			if read := decodeBody[outsideApprovalAnswer](t, answer); read.Ask == nil || read.Ask.ID != asks[0].ID {
				t.Fatalf("an approval request of %s answers %s, want the one request %s", issue.Key, answer.Body.String(), asks[0].ID)
			}
		}
		if events := outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "ask.opened"); opened != 1 || len(events) != 1 {
			t.Fatalf("%s: %d requests answered 201 and the log holds %d ask.opened, want one of each", issue.Key, opened, len(events))
		}
	}
}

func TestApprovalOfAnImageOrAFileIsRefusedAndOpensNoRequest(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := createOutsideIssue(t, rig.handler, "FILES", "Files beside the spec", "A spec.\n")
	image := uploadImage(t, rig.handler, issue.Key, "shot.png", "pixels").Artifact
	stored := multipartRequest(t, rig.handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "notes.txt"},
		"notes.txt", "text/plain", []byte("Plain notes.\n"), "alice")
	if stored.Code != http.StatusCreated {
		t.Fatalf("upload the file: status=%d body=%s", stored.Code, stored.Body.String())
	}
	file := decodeBody[uploadedArtifact](t, stored).Artifact
	events := len(outsideEventsOf(t, rig.handler, issue.Key))

	for _, artifact := range []struct{ kind, id string }{{"image", image.ID}, {"file", file.ID}} {
		for _, version := range []string{"v1", "v2"} {
			for _, caller := range []outsideCaller{outsidePerson("alice"), outsideSession("session-approves-a-file")} {
				requireOutsideRefusal(t, version+" approval request of the "+artifact.kind,
					caller.send(t, rig.handler, http.MethodPost, approvalRequestsAt(version, artifact.id), map[string]any{}),
					http.StatusBadRequest, "NOT_DOCUMENT")
			}
		}
	}

	if asks := outsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
		t.Fatalf("the refused requests left the asks %s, want none", outsideJSON(t, asks))
	}
	if after := len(outsideEventsOf(t, rig.handler, issue.Key)); after != events {
		t.Fatalf("the refused requests appended %d events, want none", after-events)
	}
}

func TestIncludeVerificationOnAProjectDocumentIsRefused(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	createOutsideIssue(t, rig.handler, "PDOC", "An issue of the project", "A spec.\n")
	document := createProjectDocument(t, rig.handler, "PDOC", "Design notes", "# Design notes\n").ID

	for _, version := range []string{"v1", "v2"} {
		requireOutsideRefusal(t, version+" request that includes the Verification document of a project document",
			outsideSession("session-asks-for-both").send(t, rig.handler, http.MethodPost, approvalRequestsAt(version, document),
				map[string]any{"include_verification": true}),
			http.StatusConflict, "NOT_SPEC_DOCUMENT")
	}
	if asks := outsideRead[outsideAskPage](t, rig.handler, "/api/v2/artifacts/"+document+"/asks?state=all"); asks.Total != 0 {
		t.Fatalf("the refused requests left the asks %s, want none", outsideJSON(t, asks))
	}
	alone := decodeBody[outsideApprovalAnswer](t, outsideSession("session-asks-for-both").must(t, rig.handler, http.MethodPost,
		approvalRequestsAt("v2", document), map[string]any{}, http.StatusCreated))
	if alone.Ask == nil || len(alone.Ask.Approval.Documents) != 1 || alone.Ask.Approval.Documents[0].ArtifactID != document {
		t.Fatalf("the request without the flag answers %s, want one that names the document alone", outsideJSON(t, alone))
	}
}

func TestAJointApprovalRequestJoinsTheNewerOfTwoOpenRequests(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := createOutsideIssue(t, rig.handler, "JOINT", "Two requests", "A spec.\n")
	verification := uploadOutsideDocument(t, rig.handler, issue.Key, "verification.md", "# Verification\n\nOne.\n")
	session := outsideSession("session-asks-jointly")
	request := func(document string, body map[string]any) outsideAsk {
		t.Helper()
		answer := decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", document), body, http.StatusCreated))
		if answer.Ask == nil {
			t.Fatalf("the approval request of %s answers no ask", document)
		}
		return *answer.Ask
	}
	older := request(issue.Spec, map[string]any{})
	newer := request(verification, map[string]any{})
	uploadOutsideDocument(t, rig.handler, issue.Key, "spec.md", "A spec, revised.\n")
	uploadOutsideDocument(t, rig.handler, issue.Key, "verification.md", "# Verification\n\nTwo.\n")
	rig.settle(t, issue.Spec)
	rig.settle(t, verification)
	for _, ask := range []outsideAsk{older, newer} {
		if waits := outsideAskAt(t, rig.handler, ask.ID); waits.State != "open" || waits.WaitingOn != "agent" {
			t.Fatalf("after a new version the request %s is %s and waits on %q, want it open and waiting on the agent", waits.Question, waits.State, waits.WaitingOn)
		}
	}

	joint := request(issue.Spec, map[string]any{"include_verification": true})

	named := func(ask outsideAsk) string {
		var documents []string
		for _, document := range ask.Approval.Documents {
			documents = append(documents, fmt.Sprintf("%s version %d", document.Name, document.Version))
		}
		return fmt.Sprint(documents)
	}
	if joint.ID != newer.ID || joint.WaitingOn != "human" || named(joint) != "[verification.md version 2 spec.md version 2]" {
		t.Fatalf("the joint request answers %s, want the newer request %s with the spec added, waiting on the human", outsideJSON(t, joint), newer.ID)
	}
	left := outsideAskAt(t, rig.handler, older.ID)
	if left.State != "open" || left.WaitingOn != "agent" || named(left) != "[spec.md version 2]" {
		t.Fatalf("the joint request leaves the older one as %s, want it open on the spec alone, waiting on the agent", outsideJSON(t, left))
	}
	if asks := outsideAsksOf(t, rig.handler, issue.Key, "open"); len(asks) != 2 {
		t.Fatalf("the open asks after the joint request: %s, want the two", outsideJSON(t, asks))
	}
}

func TestAV2ApprovalRequestAnswersItsAskItsApprovalAndItsCoverage(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := createOutsideIssue(t, rig.handler, "V2APPROVE", "Approve on v2", twoRequirements)
	uploadOutsideDocument(t, rig.handler, issue.Key, "verification.md", checkServing("k1", "dispatch://"+issue.Key+"/spec#b-r1"))
	session := outsideSession("session-asks-on-v2")

	first := decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", issue.Spec),
		map[string]any{"summary": "  A live sync replaces the export.\r\n"}, http.StatusCreated))

	if first.Ask == nil {
		t.Fatal("the v2 approval request answers no ask")
	}
	stored := outsideAskAt(t, rig.handler, first.Ask.ID)
	for where, ask := range map[string]outsideAsk{"the answer": *first.Ask, "the stored ask": stored} {
		if ask.Kind != "approval" || ask.State != "open" || ask.WaitingOn != "human" || ask.Urgency != "high" || ask.Multiple || ask.Anchor != nil ||
			ask.Author != session.actor() || ask.Question != "Approve spec.md (version 1)? A live sync replaces the export." ||
			outsideJSON(t, ask.Options) != outsideJSON(t, outsideApprovalOptions) ||
			outsideJSON(t, ask.Approval.Documents) != outsideJSON(t, []outsideApprovalDocument{{ArtifactID: issue.Spec, Name: "spec.md", Version: 1, RequestedVersion: 1}}) {
			t.Errorf("%s of the v2 approval request = %s, want the open request of version 1", where, outsideJSON(t, ask))
		}
	}
	if opened := outsideEventsOfType(outsideEventsOf(t, rig.handler, issue.Key), "ask.opened"); len(opened) != 1 || first.Ask.OpenedEventID != opened[0].ID {
		t.Errorf("opened_event_id = %d, want the id of the one ask.opened, %+v", first.Ask.OpenedEventID, opened)
	}
	if first.ArtifactID != issue.Spec || first.Version != 1 || !slices.Equal(first.Coverage, []string{"r2 has no check"}) {
		t.Errorf("the v2 approval request answers artifact %s version %d coverage %q, want %s, 1 and r2's missing check",
			first.ArtifactID, first.Version, first.Coverage, issue.Spec)
	}
	approval := first.Approval
	if approval.State != "awaiting" || approval.LatestVersion != 1 || approval.AskID != first.Ask.ID || approval.WaitingOn != "human" ||
		approval.RequestedBy == nil || *approval.RequestedBy != session.actor() {
		t.Errorf("the v2 approval request answers the approval %s, want one awaiting the human on %s, requested by the session", outsideJSON(t, approval), first.Ask.ID)
	}

	uploadOutsideDocument(t, rig.handler, issue.Key, "verification.md",
		checkServing("k1", "dispatch://"+issue.Key+"/spec#b-r1")+"\n"+checkServing("k2", "dispatch://"+issue.Key+"/spec#b-r2"))
	again := decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", issue.Spec), nil, http.StatusOK))
	if again.Ask == nil || again.Ask.ID != first.Ask.ID || again.Coverage == nil || len(again.Coverage) != 0 {
		t.Errorf("a repeat, once each requirement has a check, answers %s, want the same request and an empty coverage", outsideJSON(t, again))
	}

	outsidePerson("alice").must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+first.Ask.ID+"/state",
		map[string]any{"state": "answered", "selected": []string{"Approve"}, "expected_edited_at": stored.EditedAt}, http.StatusOK)
	approved := decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", issue.Spec), nil, http.StatusOK))
	if approved.Ask != nil || approved.Approval.State != "approved" {
		t.Errorf("a request of an approved version answers %s, want no ask and the approval that stands", outsideJSON(t, approved))
	}
}

func TestAV2ApprovalRequestIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	type refused struct {
		name     string
		prepare  func(t *testing.T, rig outsideRig, issue outsideIssue) string
		body     map[string]any
		code     string
		openAsks int
	}
	session := outsideSession("session-refused-on-v2")
	spec := func(_ *testing.T, _ outsideRig, issue outsideIssue) string { return issue.Spec }
	upload := func(name string) func(*testing.T, outsideRig, outsideIssue) string {
		return func(t *testing.T, rig outsideRig, issue outsideIssue) string {
			return uploadOutsideDocument(t, rig.handler, issue.Key, name, "# A document\n\nIts text.\n")
		}
	}
	rig := newOutsideRig(t)
	for index, row := range []refused{
		{name: "both, of a document that is not the spec", prepare: upload("notes.md"), body: map[string]any{"include_verification": true}, code: "NOT_SPEC_DOCUMENT"},
		{name: "both, of an issue with no Verification document", prepare: spec, body: map[string]any{"include_verification": true}, code: "NO_VERIFICATION_DOCUMENT"},
		{name: "a plan", prepare: upload("plan.md"), code: "PLAN_APPROVED_BY_REVIEW"},
		{name: "another summary while the human has the request", prepare: func(t *testing.T, rig outsideRig, issue outsideIssue) string {
			session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", issue.Spec), map[string]any{"summary": "As it stands."}, http.StatusCreated)
			return issue.Spec
		}, body: map[string]any{"summary": "As it stands now."}, code: "APPROVAL_WAITS_ON_HUMAN", openAsks: 1},
		{name: "a closed issue's spec", prepare: func(t *testing.T, rig outsideRig, issue outsideIssue) string {
			outsidePerson("alice").must(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+issue.Key, map[string]any{"status": "done"}, http.StatusOK)
			return issue.Spec
		}, code: "ISSUE_CLOSED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := createOutsideIssue(t, rig.handler, "REFUSED", fmt.Sprintf("Refusal %d", index), "A spec.\n")
			document := row.prepare(t, rig, issue)
			requireV2ApprovalRefusal(t, rig.handler, session, issue.Key, document, row.body, row.code, row.openAsks)
		})
	}
	t.Run("a spec that breaks the form", func(t *testing.T) {
		tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
		fault := formFaults[0]
		issue := createFormIssue(t, tree.handler, tree.root, "A spec of three sentences", fault.document(fault.broken))
		requireV2ApprovalRefusal(t, tree.handler, session, issue.Key, issue.PrimaryArtifactID, nil, "SPEC_FORM", 0)
	})
}

func requireV2ApprovalRefusal(
	t *testing.T, handler http.Handler, session outsideCaller, issue, document string, body map[string]any, code string, openAsks int,
) {
	t.Helper()
	asks, events := outsideJSON(t, outsideAsksOf(t, handler, issue, "all")), len(outsideEventsOf(t, handler, issue))
	requireOutsideRefusal(t, "the v2 approval request", session.send(t, handler, http.MethodPost, approvalRequestsAt("v2", document), body), http.StatusConflict, code)
	after := outsideAsksOf(t, handler, issue, "all")
	if outsideJSON(t, after) != asks || len(after) != openAsks {
		t.Fatalf("the refusal leaves the asks %s, want the %d of before it: %s", outsideJSON(t, after), openAsks, asks)
	}
	if appended := len(outsideEventsOf(t, handler, issue)) - events; appended != 0 {
		t.Fatalf("the refusal appended %d events, want none", appended)
	}
}
