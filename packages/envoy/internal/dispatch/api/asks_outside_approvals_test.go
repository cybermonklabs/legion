package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

var outsideApprovalOptions = []outsideOption{
	{Label: "Approve", Description: "Approve this version of the document."},
	{Label: "Request changes", Description: "Say what must change before it can be approved."},
}

func TestFirstApprovalRequestsSentAtOnceOpenOneRequest(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	first, second := rig.backends(t)
	sessions := []string{"session-asks-first", "session-asks-second", "session-asks-third"}
	for index, versions := range [][3]string{{"v1", "v2", "v1"}, {"v2", "v1", "v2"}} {
		t.Run(versions[0]+", then "+versions[1], func(t *testing.T) {
			issue := createOutsideIssue(t, rig.handler, "ONCE", fmt.Sprintf("Approve at once %d", index), "A spec.\n")
			request := func(turn int) func(http.Handler) *httptest.ResponseRecorder {
				return func(handler http.Handler) *httptest.ResponseRecorder {
					return outsideSession(sessions[turn]).send(t, handler, http.MethodPost, approvalRequestsAt(versions[turn], issue.Spec), nil)
				}
			}

			answers := rig.queue(t, issue.Key, outsideWriter{backend: first, send: request(0)}, outsideWriter{backend: second, send: request(1)})
			answers = append(answers, request(2)(rig.handler))

			asks := outsideAsksOf(t, rig.handler, issue.Key, "all")
			if len(asks) != 1 || asks[0].Kind != "approval" || asks[0].State != "open" {
				t.Fatalf("two first requests and a later one leave the asks %s, want one open request", asJSON(t, asks))
			}
			if followers := asks[0].followers(); !slices.Equal(followers, sessions) {
				t.Errorf("the sessions that follow the request = %v, want each that asked, %v", followers, sessions)
			}
			stated := make([]string, len(sessions))
			for index, session := range sessions {
				stated[index] = "followed_by session " + session
			}
			if edges := outsideReferences(t, rig.handler, asks[0], "followed_by"); !slices.Equal(edges, stated) {
				t.Errorf("the graph states the followers %q, want each session that asked, %q", edges, stated)
			}
			for turn, status := range []int{http.StatusCreated, http.StatusOK, http.StatusOK} {
				if answers[turn].Code != status {
					t.Fatalf("request %d: status=%d body=%s, want %d", turn+1, answers[turn].Code, answers[turn].Body.String(), status)
				}
				if read := decodeBody[outsideApprovalAnswer](t, answers[turn]); read.Ask == nil || read.Ask.ID != asks[0].ID {
					t.Errorf("request %d answers %s, want the one request %s", turn+1, answers[turn].Body.String(), asks[0].ID)
				}
			}
			line := func(event, actor, id, ask, session, by string) string {
				return fmt.Sprintf("%s: actor %q, id %q, ask_id %q, session_id %q, by %q", event, actor, id, ask, session, by)
			}
			var events []string
			for _, event := range outsideEventsOf(t, rig.handler, issue.Key) {
				events = append(events, line(event.Type, event.Actor.ID, event.Payload.ID, event.Payload.AskID, event.Payload.SessionID, event.Payload.By.ID))
			}
			if want := []string{
				line("issue.created", "alice", "", "", "", ""),
				line("ask.opened", sessions[0], asks[0].ID, "", "", ""),
				line("ask.follower_added", sessions[1], "", asks[0].ID, sessions[1], sessions[1]),
				line("ask.follower_added", sessions[2], "", asks[0].ID, sessions[2], sessions[2]),
			}; !slices.Equal(events, want) {
				t.Errorf("two first requests and a later one leave the events %q, want %q", events, want)
			}
		})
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
				requireAgreementRefusal(t, version+" approval request of the "+artifact.kind,
					caller.send(t, rig.handler, http.MethodPost, approvalRequestsAt(version, artifact.id), map[string]any{}),
					http.StatusBadRequest, "NOT_DOCUMENT")
			}
		}
	}

	if asks := outsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
		t.Fatalf("the refused requests left the asks %s, want none", asJSON(t, asks))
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
		requireAgreementRefusal(t, version+" request that includes the Verification document of a project document",
			outsideSession("session-asks-for-both").send(t, rig.handler, http.MethodPost, approvalRequestsAt(version, document),
				map[string]any{"include_verification": true}),
			http.StatusConflict, "NOT_SPEC_DOCUMENT")
	}
	if asks := outsideRead[outsideAskPage](t, rig.handler, "/api/v2/artifacts/"+document+"/asks?state=all"); asks.Total != 0 {
		t.Fatalf("the refused requests left the asks %s, want none", asJSON(t, asks))
	}
	alone := decodeBody[outsideApprovalAnswer](t, outsideSession("session-asks-for-both").must(t, rig.handler, http.MethodPost,
		approvalRequestsAt("v2", document), map[string]any{}, http.StatusCreated))
	if alone.Ask == nil || len(alone.Ask.Approval.Documents) != 1 || alone.Ask.Approval.Documents[0].ArtifactID != document {
		t.Fatalf("the request without the flag answers %s, want one that names the document alone", asJSON(t, alone))
	}
}

func TestAJointApprovalRequestJoinsTheNewerOfTwoOpenRequests(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	session := outsideSession("session-asks-jointly")
	for index, order := range [][2]string{{"spec.md", "verification.md"}, {"verification.md", "spec.md"}} {
		t.Run("the newer on "+order[1], func(t *testing.T) {
			issue := createOutsideIssue(t, rig.handler, "JOINT", fmt.Sprintf("Two requests %d", index), "A spec.\n")
			documents := map[string]string{
				"spec.md":         issue.Spec,
				"verification.md": uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID,
			}
			request := func(document string, body map[string]any) outsideAsk {
				t.Helper()
				answer := decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", documents[document]), body, http.StatusCreated))
				if answer.Ask == nil {
					t.Fatalf("the approval request of %s answers no ask", document)
				}
				return *answer.Ask
			}
			older, newer := request(order[0], nil), request(order[1], nil)
			for _, name := range []string{order[1], order[0]} {
				uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, name, "# Revised\n\nTwo.\n")
				rig.settle(t, documents[name])
			}
			for _, ask := range []outsideAsk{older, newer} {
				if waits := outsideAskAt(t, rig.handler, ask.ID); waits.State != "open" || waits.WaitingOn != "agent" {
					t.Fatalf("after a new version the request %s is %s and waits on %q, want it open and waiting on the agent", waits.Question, waits.State, waits.WaitingOn)
				}
			}

			joint := request("spec.md", map[string]any{"include_verification": true})

			named := func(ask outsideAsk) string {
				var documents []string
				for _, document := range ask.Approval.Documents {
					documents = append(documents, fmt.Sprintf("%s version %d", document.Name, document.Version))
				}
				return fmt.Sprint(documents)
			}
			if joint.ID != newer.ID || joint.WaitingOn != "human" || named(joint) != fmt.Sprintf("[%s version 2 %s version 2]", order[1], order[0]) {
				t.Fatalf("the joint request answers %s, want the newer request %s with %s added, waiting on the human", asJSON(t, joint), newer.ID, order[0])
			}
			left := outsideAskAt(t, rig.handler, older.ID)
			if left.State != "open" || left.WaitingOn != "agent" || named(left) != fmt.Sprintf("[%s version 2]", order[0]) {
				t.Fatalf("the joint request leaves the older one as %s, want it open on %s alone, waiting on the agent", asJSON(t, left), order[0])
			}
			if asks := outsideAsksOf(t, rig.handler, issue.Key, "open"); len(asks) != 2 {
				t.Fatalf("the open asks after the joint request: %s, want the two", asJSON(t, asks))
			}
		})
	}
}

func TestAnApprovalRequestedAgainStatesWhatItAsksAboutAndTellsItsFollowers(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	session, follower := outsideSession("session-asks-again"), outsideSession("session-follows-the-request")
	for _, names := range [][]string{{"spec.md"}, {"spec.md", "verification.md"}} {
		t.Run(fmt.Sprint(names), func(t *testing.T) {
			cited := createOutsideIssue(t, rig.handler, "AGAIN", fmt.Sprintf("Cited with %d", len(names)), "Cited.\n")
			issue := createOutsideIssue(t, rig.handler, "AGAIN", fmt.Sprintf("Asks about %d", len(names)), "A spec.\n")
			documents := map[string]string{"spec.md": issue.Spec}
			body := map[string]any{}
			if len(names) > 1 {
				documents["verification.md"] = uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n").Artifact.ID
				body["include_verification"] = true
			}
			request := func() string {
				t.Helper()
				return decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", issue.Spec), body, http.StatusCreated)).Ask.ID
			}
			ask := request()
			follower.must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/followers/"+follower.session, nil, http.StatusOK)
			for _, name := range names {
				uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, name, "# Revised\n\nTwo.\n")
				rig.settle(t, documents[name])
			}

			body["summary"] = "It now follows dispatch://" + cited.Key + "."
			if again := request(); again != ask {
				t.Fatalf("the second request opened the ask %s, want the open one, %s, asked again", again, ask)
			}

			type editedEvent struct {
				ID      int64  `json:"id"`
				Type    string `json:"type"`
				Payload struct {
					Quiet    bool `json:"quiet"`
					Approval struct {
						RequestedVersion int                       `json:"requested_version"`
						Documents        []outsideApprovalDocument `json:"documents"`
					} `json:"approval"`
				} `json:"payload"`
			}
			events := outsideRead[[]editedEvent](t, rig.handler, "/api/v1/issues/"+issue.Key+"/events?limit=200")
			events = slices.DeleteFunc(events, func(event editedEvent) bool {
				return event.Type != "ask.edited"
			})
			edited := events[len(events)-1]
			if edited.Payload.Quiet {
				t.Errorf("the ask.edited of the second request is quiet, so nobody is told of its new summary")
			}
<<<<<<< aa5df19a5e82e892113e12687acc173ba523a9e2
			told := destinationsOf(t, outbox.Deps{Store: rig.database}, edited.ID)
=======
			told, err := outbox.SelectWriteDestinations(t.Context(), t.Context, outbox.Deps{Store: rig.database}, []int64{edited.ID})
			if err != nil {
				t.Fatalf("read whom the ask.edited goes to: %v", err)
			}
>>>>>>> b0a558679ac
			if !slices.ContainsFunc(told[0].Items, func(item model.WriteRecipient) bool {
				return item.Kind == "session" && item.ID == follower.session
			}) {
				t.Errorf("the ask.edited of the second request goes to %+v, want the follower %s among them", told[0].Items, follower.session)
			}
			if edited.Payload.Approval.RequestedVersion != 2 || len(edited.Payload.Approval.Documents) != len(names) {
				t.Errorf("the ask.edited of the second request states %s, want version 2 of %v", asJSON(t, edited.Payload.Approval), names)
			}
			for _, document := range edited.Payload.Approval.Documents {
				if document.Version != 2 || document.RequestedVersion != 2 {
					t.Errorf("the ask.edited of the second request asks about version %d of %s, which is at %d, want 2 and 2", document.RequestedVersion, document.Name, document.Version)
				}
			}
			var mentions []string
			for _, edge := range graphEdges(t, rig.handler, url.Values{"to": {"dispatch://" + cited.Key}}).Edges {
				if edge.Node.Kind == "block" && strings.HasPrefix(edge.Node.ID, "ask/"+ask+"#") {
					mentions = append(mentions, fmt.Sprintf("%s at %s", edge.Kind, asJSON(t, edge.SourceSeq)))
				}
			}
			if want := []string{fmt.Sprintf("mentions at %d", edited.ID)}; !slices.Equal(mentions, want) {
				t.Errorf("the issue that the new summary names is linked from the ask by %q, want %q, the ask.edited", mentions, want)
			}
		})
	}
}

func TestAV2ApprovalRequestAnswersItsAskItsApprovalAndItsCoverage(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := createOutsideIssue(t, rig.handler, "V2APPROVE", "Approve on v2", twoRequirements)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", checkServing("k1", "dispatch://"+issue.Key+"/spec#b-r1"))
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
			asJSON(t, ask.Options) != asJSON(t, outsideApprovalOptions) ||
			asJSON(t, ask.Approval.Documents) != asJSON(t, []outsideApprovalDocument{{ArtifactID: issue.Spec, Name: "spec.md", Version: 1, RequestedVersion: 1}}) {
			t.Errorf("%s of the v2 approval request = %s, want the open request of version 1", where, asJSON(t, ask))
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
		t.Errorf("the v2 approval request answers the approval %s, want one awaiting the human on %s, requested by the session", asJSON(t, approval), first.Ask.ID)
	}

	uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md",
		checkServing("k1", "dispatch://"+issue.Key+"/spec#b-r1")+"\n"+checkServing("k2", "dispatch://"+issue.Key+"/spec#b-r2"))
	again := decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", issue.Spec), nil, http.StatusOK))
	if again.Ask == nil || again.Ask.ID != first.Ask.ID || again.Coverage == nil || len(again.Coverage) != 0 {
		t.Errorf("a repeat, once each requirement has a check, answers %s, want the same request and an empty coverage", asJSON(t, again))
	}

	outsidePerson("alice").must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+first.Ask.ID+"/state",
		map[string]any{"state": "answered", "selected": []string{"Approve"}, "expected_edited_at": stored.EditedAt}, http.StatusOK)
	approved := decodeBody[outsideApprovalAnswer](t, session.must(t, rig.handler, http.MethodPost, approvalRequestsAt("v2", issue.Spec), nil, http.StatusOK))
	if approved.Ask != nil || approved.Approval.State != "approved" {
		t.Errorf("a request of an approved version answers %s, want no ask and the approval that stands", asJSON(t, approved))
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
			return uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, name, "# A document\n\nIts text.\n").Artifact.ID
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
	asks, events := asJSON(t, outsideAsksOf(t, handler, issue, "all")), len(outsideEventsOf(t, handler, issue))
	requireAgreementRefusal(t, "the v2 approval request", session.send(t, handler, http.MethodPost, approvalRequestsAt("v2", document), body), http.StatusConflict, code)
	after := outsideAsksOf(t, handler, issue, "all")
	if asJSON(t, after) != asks || len(after) != openAsks {
		t.Fatalf("the refusal leaves the asks %s, want the %d of before it: %s", asJSON(t, after), openAsks, asks)
	}
	if appended := len(outsideEventsOf(t, handler, issue)) - events; appended != 0 {
		t.Fatalf("the refusal appended %d events, want none", appended)
	}
}

func TestAnApprovalIsCarriedToTextThatShowsTheAnswerOfTheGraphAlone(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	alice := outsidePerson("alice")
	issue := createOutsideIssue(t, rig.handler, "SHOWN", "An answered question", "A spec.\n\n"+outsideAskBlock("way", "Which way?"))
	rig.settle(t, issue.Spec)
	ask := outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "open"), "way").ID
	copied := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "copy.md", documentMarkdown(t, rig.handler, issue.Spec)).Artifact.ID
	alice.must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
		map[string]any{"state": "answered", "text": "West.", "expected_edited_at": nil}, http.StatusOK)
	documents := map[string]string{"the document of the question": issue.Spec, "a copy of it": copied}
	approved := map[string]int{}
	for name, document := range documents {
		rig.settle(t, document)
		approved[name] = reviewDocument(t, rig.handler, document, "alice", "approved", "").Version
	}
	seedExec(t, rig.database, "the question open in its row alone", `update asks set state = 'open', answer = null where id = $1`, ask)

	for name, document := range documents {
		t.Run(name, func(t *testing.T) {
			before := approved[name]
			reviseDocument(t, rig.handler, document, "A spec.", "Another spec.", before+1)
			reviseDocument(t, rig.handler, document, "Another spec.", "A spec.", before+2)

			if text := versionMarkdown(t, rig.handler, document, before+2); !strings.Contains(text, `answered_by="alice"`) {
				t.Fatalf("version %d reads\n%s\nwant it to show alice's answer, which the graph alone still holds", before+2, text)
			}
			requireCarriedTo(t, rig.handler, document, before, before+2, "with the approved text back")
		})
	}
}

func TestACarryOverACopiedQuestionIsJudgedForWhoAnsweredItInTheGraph(t *testing.T) {
	t.Parallel()
	const statement = "Dispatch reads UNSEEN-1."
	rig := newOutsideRig(t, func(options *testServerOptions) { options.specRoots = "ACME-1" })
	tree := seedSpecFormTree(t, rig.handler, rig.database, rig.deps)
	seedMember(t, rig.database, rig.deps, accessRestricted, "restricted", "ACME")
	alice := outsidePerson("alice")
	alice.must(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "UNSEEN", "name": "Unseen"}, http.StatusCreated)
	seedExec(t, rig.database, "the project only its members see", `update projects set visibility = 'private' where key = 'UNSEEN'`)

	for _, answer := range []struct{ node, row, state string }{
		{node: accessRestricted, row: "alice", state: "approved"},
		{node: "alice", row: accessRestricted, state: "stale"},
	} {
		t.Run("answered by "+answer.node, func(t *testing.T) {
			issue := createFormIssue(t, rig.handler, tree.outside, "A question for "+answer.node, carrySpec("Dispatch keeps each message.")+"\n"+carryBlock(statement))
			rig.settle(t, issue.PrimaryArtifactID)
			ask := outsideAskOfBlock(t, outsideAsksOf(t, rig.handler, issue.Key, "open"), "which").ID
			copied := uploadFormDocument(t, rig.handler, issue.Key, "verification.md",
				"# Verification\n\n:::check{#person}\n"+statement+"\n:::\n\n"+documentMarkdown(t, rig.handler, issue.PrimaryArtifactID)).ID
			rig.settle(t, copied)
			reviewDocument(t, rig.handler, copied, "alice", "approved", "")
			reparentFormIssue(t, rig.handler, issue.Key, tree.root)
			outsidePerson(answer.node).must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
				map[string]any{"state": "answered", "selected": []string{"Keep it"}, "expected_edited_at": nil}, http.StatusOK)
			seedExec(t, rig.database, "another person's answer in the row", `update asks set answer = jsonb_set(answer, '{user}', to_jsonb($2::text)) where id = $1`, ask, answer.row)

			rig.settle(t, copied)

			if approval := readApproval(t, rig.handler, copied).Approval; approval == nil || approval.State != answer.state {
				t.Errorf("the approval of the copy is %+v, want %s: the graph says that %s answered", approval, answer.state, answer.node)
			}
		})
	}
}

func destinationsOf(t *testing.T, deps outbox.Deps, event int64) []model.WriteEventDestinations {
	t.Helper()
	var told []model.WriteEventDestinations
	var err error
	switch read := any(outbox.SelectWriteDestinations).(type) {
	case func(context.Context, outbox.Deps, []int64) ([]model.WriteEventDestinations, error):
		told, err = read(t.Context(), deps, []int64{event})
	case func(context.Context, func() context.Context, outbox.Deps, []int64) ([]model.WriteEventDestinations, error):
		told, err = read(t.Context(), t.Context, deps, []int64{event})
	default:
		t.Fatalf("outbox.SelectWriteDestinations is a %T, which this test does not know how to call", read)
	}
	if err != nil {
		t.Fatalf("read whom the event %d goes to: %v", event, err)
	}
	return told
}
