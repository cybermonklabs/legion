package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Dispatch records its own carry of an approval as a carry: the review a carry writes in a
// person's name at a later version holds carries_version, the version the person approved,
// however many carries stand between, and every other review holds the key at null, whatever its
// reason says. Each read of a review serves the key, null included, so a reader tells a Dispatch
// that records the carry from one released before it: the v1 and v2 reviews reads,
// GET /api/v1/me/reviews, the approval of the document read, and the payload of the
// artifact.approved or artifact.changes_requested the review appended, beside the review's kind.
// These tests read each answer as the JSON Dispatch wrote, member by member, so a key that is
// missing fails where a decoded null would pass.

// carriesVersionOf is the carries_version member of object as the JSON text Dispatch wrote it,
// "null" for a review that is no carry; it fails t when object holds no such key.
func carriesVersionOf(t *testing.T, where string, object map[string]json.RawMessage) string {
	t.Helper()
	raw, present := object["carries_version"]
	if !present {
		written, _ := json.Marshal(object)
		t.Fatalf("%s holds no carries_version key: %s", where, written)
	}
	return string(raw)
}

// reviewOfVersion is the one review of version that the reviews route answers, each member as the
// JSON Dispatch wrote it: route is GET /api/v1/artifacts/{id}/reviews, a list, or
// GET /api/v2/artifacts/{id}/reviews, a page of one.
func reviewOfVersion(t *testing.T, handler http.Handler, route string, version int) map[string]json.RawMessage {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", route, listed.Code, listed.Body.String())
	}
	var reviews []map[string]json.RawMessage
	if strings.HasPrefix(route, "/api/v2/") {
		reviews = decodeBody[struct {
			Items []map[string]json.RawMessage `json:"items"`
		}](t, listed).Items
	} else {
		reviews = decodeBody[[]map[string]json.RawMessage](t, listed)
	}
	var found []map[string]json.RawMessage
	for _, review := range reviews {
		if string(review["version"]) == strconv.Itoa(version) {
			found = append(found, review)
		}
	}
	if len(found) != 1 {
		t.Fatalf("GET %s lists %d reviews of version %d, want one: %s", route, len(found), version, listed.Body.String())
	}
	return found[0]
}

// approvalMembers is the approval of the document read at target, each member as the JSON
// Dispatch wrote it.
func approvalMembers(t *testing.T, handler http.Handler, target string) map[string]json.RawMessage {
	t.Helper()
	read := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, read.Code, read.Body.String())
	}
	approval := decodeBody[struct {
		Approval map[string]json.RawMessage `json:"approval"`
	}](t, read).Approval
	if approval == nil {
		t.Fatalf("GET %s answers no approval: %s", target, read.Body.String())
	}
	return approval
}

// reviewEventPayload is the payload of the one eventType event of the issue that names the
// document at version, each member as the JSON Dispatch wrote it.
func reviewEventPayload(t *testing.T, handler http.Handler, issueKey, artifactID, eventType string, version int) map[string]json.RawMessage {
	t.Helper()
	var found []map[string]json.RawMessage
	for _, event := range carryEvents(t, handler, issueKey) {
		if event.Type != eventType {
			continue
		}
		payload := decodePayload[map[string]json.RawMessage](t, event)
		if string(payload["artifact_id"]) == strconv.Quote(artifactID) && string(payload["version"]) == strconv.Itoa(version) {
			found = append(found, payload)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the issue's event feed holds %d %s events of document %s at version %d, want one", len(found), eventType, artifactID, version)
	}
	return found[0]
}

// requireRecordedCarry fails t unless the review of version of the document, its latest review,
// holds carries_version carries, the JSON text ("null", or the version it carries): on the v1 and
// the v2 reviews reads, on the approval of GET /api/v1/artifacts/{id}, and in the payload of its
// eventType event on the issue, which names its kind too.
func requireRecordedCarry(t *testing.T, handler http.Handler, issueKey, artifactID string, version int, eventType, kind, carries string) {
	t.Helper()
	for _, route := range []string{"/api/v1/artifacts/" + artifactID + "/reviews", "/api/v2/artifacts/" + artifactID + "/reviews"} {
		where := fmt.Sprintf("the review of version %d on GET %s", version, route)
		if got := carriesVersionOf(t, where, reviewOfVersion(t, handler, route, version)); got != carries {
			t.Fatalf("%s holds carries_version %s, want %s", where, got, carries)
		}
	}
	approval := approvalMembers(t, handler, "/api/v1/artifacts/"+artifactID)
	if string(approval["version"]) != strconv.Itoa(version) {
		t.Fatalf("the approval names the review of version %s, want %d, the latest", approval["version"], version)
	}
	if got := carriesVersionOf(t, "the approval of GET /api/v1/artifacts/{id}", approval); got != carries {
		t.Fatalf("the approval of the review of version %d holds carries_version %s, want %s", version, got, carries)
	}
	payload := reviewEventPayload(t, handler, issueKey, artifactID, eventType, version)
	where := fmt.Sprintf("the %s payload of version %d", eventType, version)
	if got := carriesVersionOf(t, where, payload); got != carries {
		t.Fatalf("%s holds carries_version %s, want %s", where, got, carries)
	}
	if string(payload["kind"]) != strconv.Quote(kind) {
		t.Fatalf("%s holds kind %s, want %q", where, payload["kind"], kind)
	}
}

// A person's review and Dispatch's carry, version by version on one spec, then a plan review of
// a plan: (1) alice's approval of version 1 is no carry; (2) the agent changes the spec and undoes
// the change, and Dispatch carries her approval to version 3, carries_version 1; (3) the agent does
// it again, and Dispatch carries that carry to version 5, carries_version 1 still, the version
// alice approved, though the review it carries is version 3's; (4) her own approval of version 6,
// whose reason opens with the carry's words, and (5) of version 7, whose reason is a carry's
// sentence whole and names version 6, which she approved, are no carry: no reason's words set the
// field; (6) her request for changes is no carry, on the artifact.changes_requested payload too;
// (7) a plan review's approval is no carry; and (8) the approval read at a cut taken after (2)
// names the carry.
// If this test fails because it is brittle, delete it.
func TestACarriedApprovalIsRecordedAsACarry(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	issue := createInteractionIssue(t, handler, "TEST", "A carry recorded as a carry", restoreSpec)
	spec := issue.PrimaryArtifactID

	if review := reviewDocument(t, handler, spec, "alice", "approved", ""); review.Version != 1 {
		t.Fatalf("review = %#v, want alice's approval of version 1", review)
	}
	requireRecordedCarry(t, handler, issue.Key, spec, 1, "artifact.approved", "person", "null")

	agentEdit(t, handler, spec, 2, replaceOp("behind a flag.", "behind a flag and a canary."))
	agentEdit(t, handler, spec, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
	requireReviewCarriedWith(t, handler, spec, 3, 1, restoreSentence(1), nil)
	requireRecordedCarry(t, handler, issue.Key, spec, 3, "artifact.approved", "person", "1")
	cut := databaseCut(t, database)
	time.Sleep(5 * time.Millisecond)

	agentEdit(t, handler, spec, 4, replaceOp("behind a flag.", "behind a flag and a canary."))
	agentEdit(t, handler, spec, 5, replaceOp("behind a flag and a canary.", "behind a flag."))
	requireReviewCarriedWith(t, handler, spec, 5, 3, restoreCarriedSentence(1, 3), nil)
	requireRecordedCarry(t, handler, issue.Key, spec, 5, "artifact.approved", "person", "1")

	reviseDocument(t, handler, spec, "behind a flag.", "behind a flag, revised once.", 6)
	reviewDocument(t, handler, spec, "alice", "approved", "Carried forward from the approval of version 5")
	requireRecordedCarry(t, handler, issue.Key, spec, 6, "artifact.approved", "person", "null")

	reviseDocument(t, handler, spec, "revised once", "revised twice", 7)
	reviewDocument(t, handler, spec, "alice", "approved", restoreSentence(6))
	requireRecordedCarry(t, handler, issue.Key, spec, 7, "artifact.approved", "person", "null")

	reviseDocument(t, handler, spec, "revised twice", "revised three times", 8)
	reviewDocument(t, handler, spec, "alice", "changes_requested", "Name the rollback path.")
	requireRecordedCarry(t, handler, issue.Key, spec, 8, "artifact.changes_requested", "person", "null")

	// Every review of the spec is alice's and answers no ask, so each is a row of her
	// /me/reviews; the plan review recorded later is not hers.
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/reviews", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/me/reviews: status=%d body=%s", listed.Code, listed.Body.String())
	}
	rows := decodeBody[struct {
		Rows []map[string]json.RawMessage `json:"rows"`
	}](t, listed).Rows
	byVersion := make(map[string]map[string]json.RawMessage, len(rows))
	for _, row := range rows {
		byVersion[string(row["version"])] = row
	}
	wants := []struct{ version, carries string }{{"1", "null"}, {"3", "1"}, {"5", "1"}, {"6", "null"}, {"7", "null"}, {"8", "null"}}
	if len(rows) != len(wants) || len(byVersion) != len(wants) {
		t.Fatalf("GET /api/v1/me/reviews lists %d reviews of %d versions, want one of each of versions 1, 3, 5, 6, 7 and 8: %s", len(rows), len(byVersion), listed.Body.String())
	}
	for _, want := range wants {
		row, present := byVersion[want.version]
		if !present {
			t.Fatalf("GET /api/v1/me/reviews lists no review of version %s: %s", want.version, listed.Body.String())
		}
		where := "the review of version " + want.version + " on GET /api/v1/me/reviews"
		if got := carriesVersionOf(t, where, row); got != want.carries {
			t.Fatalf("%s holds carries_version %s, want %s", where, got, want.carries)
		}
	}

	plan := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n")
	if recorded := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews",
		map[string]any{"actor": sessionActor(), "version": 1}); recorded.Code != http.StatusCreated {
		t.Fatalf("record the plan review: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	requireRecordedCarry(t, handler, issue.Key, plan.Artifact.ID, 1, "artifact.approved", "plan_review", "null")

	atCut := approvalMembers(t, handler, withAsOf(t, "/api/v1/artifacts/"+spec, cut))
	if string(atCut["version"]) != "3" {
		t.Fatalf("the approval at the cut after the carry names the review of version %s, want 3", atCut["version"])
	}
	if got := carriesVersionOf(t, "the approval at the cut after the carry", atCut); got != "1" {
		t.Fatalf("the approval at the cut after the carry holds carries_version %s, want 1", got)
	}
}

// carriedPath is what one carry path left: the document on its issue, the version the carry wrote
// and the version of the approval it carried, the reason the carry recorded, and the version the
// carried review records, the one the person approved.
type carriedPath struct {
	handler              http.Handler
	issueKey, artifactID string
	version, from        int
	reason               string
	carries              int
}

// Every path that carries an approval records the carry: each writes, through writeCarriedReview,
// a review whose carries_version is the version the person approved, on the reviews reads and in
// its artifact.approved payload. The inventory is the callers of carryNewestApproval, which hands
// writeCarriedReview the reason and the version it names: a version write (carryApproval), whose
// text is the approved text, or that of a version an approval was carried to, or whose every
// difference is one of the carry cases; an upload (CarryUploadedApproval); and the follow of a
// closed issue's versions at its reopen (FollowClosedIssueVersions, followVersion).
func TestACarriedApprovalIsRecordedAsACarryOnEachCarryPath(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name  string
		carry func(t *testing.T) carriedPath
	}{
		{name: "an edit whose text is the approved text (carryApproval, restoreReason)", carry: func(t *testing.T) carriedPath {
			handler := approvalCarryHandler(t)
			document := approveThenChange(t, handler, "Carried by an edit", "", nil)
			agentEdit(t, handler, document.artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
			return carriedPath{handler: handler, issueKey: document.issueKey, artifactID: document.artifactID, version: 3, from: 1, reason: restoreSentence(1), carries: 1}
		}},
		{name: "an edit whose text is that of a version an approval was carried to (carryApproval, restoreCarriedReason)", carry: func(t *testing.T) carriedPath {
			handler := approvalCarryHandler(t)
			document := approveThenChange(t, handler, "Carried twice by edits", "", nil)
			agentEdit(t, handler, document.artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
			requireReviewCarriedWith(t, handler, document.artifactID, 3, 1, restoreSentence(1), nil)
			agentEdit(t, handler, document.artifactID, 4, replaceOp("behind a flag.", "behind a flag and a canary."))
			agentEdit(t, handler, document.artifactID, 5, replaceOp("behind a flag and a canary.", "behind a flag."))
			return carriedPath{handler: handler, issueKey: document.issueKey, artifactID: document.artifactID, version: 5, from: 3, reason: restoreCarriedSentence(1, 3), carries: 1}
		}},
		{name: "an answer while two builds serve, whose version differs in the server-owned ask attributes alone (carryApproval, the carry cases)", carry: func(t *testing.T) carriedPath {
			handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
			registerTwoBuilds(t, database)
			issue := createInteractionIssue(t, handler, "TEST", "Carried by the attributes' case", "Context\n\n"+waveAsk)
			asks := indexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, waveBlock)
			awaitVersionText(t, handler, issue.PrimaryArtifactID, "the block written in step with its open ask",
				contains(`:::ask{#wave urgency="med" multiple="false" state="open"}`))
			awaitSettled(t, database, issue.PrimaryArtifactID)
			approved := latestVersion(t, database, issue.PrimaryArtifactID).Number
			approveVersion(t, handler, issue.PrimaryArtifactID, "alice", approved)
			answerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "Two regions first.", nil)
			waitForArtifactVersion(t, handler, issue.PrimaryArtifactID, approved+1)
			return carriedPath{handler: handler, issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, version: approved + 1, from: approved, reason: attributeRemovalSentence(approved), carries: approved}
		}},
		{name: "an upload that restores the text (CarryUploadedApproval)", carry: func(t *testing.T) carriedPath {
			handler := approvalCarryHandler(t)
			document := approveThenChange(t, handler, "Carried by an upload", "", nil)
			uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+document.issueKey+"/artifacts", map[string]any{
				"actor": sessionActor(), "name": "spec.md", "content": versionMarkdown(t, handler, document.artifactID, 1),
				"precondition": uploadBase(t, handler, document.artifactID),
			})
			if uploaded.Code != http.StatusOK && uploaded.Code != http.StatusCreated {
				t.Fatalf("upload the approved text again: status=%d body=%s", uploaded.Code, uploaded.Body.String())
			}
			waitForArtifactVersion(t, handler, document.artifactID, 3)
			return carriedPath{handler: handler, issueKey: document.issueKey, artifactID: document.artifactID, version: 3, from: 1, reason: restoreSentence(1), carries: 1}
		}},
		{name: "the follow of a closed issue's versions (followVersion)", carry: func(t *testing.T) carriedPath {
			// As in TestAReopenCarriesAnApprovalToTheApprovedTextAClosedSettlementWroteBack: a
			// browser edit on the open issue stales alice's approval, one inside the close margin
			// writes the approved text back in a settlement that carries nothing, and the reopen
			// carries her approval to that version.
			handler, database, documentService, settles := newClosedSettlementHandler(t)
			issue := createInteractionIssue(t, handler, "TEST", "Carried by a reopen's follow", "Context\n")
			f := closedEditFixture{handler: handler, database: database, documents: documentService, spec: issue.PrimaryArtifactID, clocks: []*clocktest.Fake{settles}}
			settleNow(t, documentService, database, f.spec, settles)
			approved := reviewDocument(t, handler, f.spec, "alice", "approved", "")
			f.peer = connectBrowserPeer(t, documentService, f.spec)
			stored := storedUpdateCount(t, database, f.spec)
			f.peer.edit(t, replaceFirstParagraph("Context", "Context, changed while open"))
			f.peer.barrier(t)
			awaitStoredUpdates(t, database, f.spec, stored+1)
			awaitSettledVersionHolding(t, handler, database, f.spec, "changed while open", settles)
			closeArtifactIssue(t, handler, issue.Key)
			settleNow(t, documentService, database, f.spec, settles)
			closed := settleClosedEdit(t, f, replaceFirstParagraph("Context, changed while open", "Context"))
			if read := readApproval(t, handler, f.spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != closed {
				t.Fatalf("approval after the closed issue's settlement = %s, want stale at version %d: such a settlement carries nothing", describeApproval(read), closed)
			}
			reopenAndSettle(t, f, issue.Key)
			return carriedPath{handler: handler, issueKey: issue.Key, artifactID: f.spec, version: closed, from: approved.Version, reason: restoreSentence(approved.Version), carries: approved.Version}
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			carried := path.carry(t)
			requireReviewCarriedWith(t, carried.handler, carried.artifactID, carried.version, carried.from, carried.reason, nil)
			requireRecordedCarry(t, carried.handler, carried.issueKey, carried.artifactID, carried.version, "artifact.approved", "person", strconv.Itoa(carried.carries))
		})
	}
}

// Each copy of an approval keeps the review's carries_version, including an explicit null
// for an approval that Dispatch did not carry. Read JSON members so absence is not mistaken
// for null, on the stored ask, its opening event, write advice and the retirement event.
func TestEveryApprovalShapeAnswersTheVersionItsApprovalCarries(t *testing.T) {
	t.Parallel()
	for _, carried := range []bool{false, true} {
		for _, shape := range []string{"ask", "upload", "retirement"} {
			t.Run(fmt.Sprintf("carried=%t/%s", carried, shape), func(t *testing.T) {
				t.Parallel()
				handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
				issue := createInteractionIssue(t, handler, "TEST", "Copies of an approval", restoreSpec)
				spec := issue.PrimaryArtifactID
				review := reviewDocument(t, handler, spec, "alice", "approved", "")
				version, want := 1, "null"
				if carried {
					agentEdit(t, handler, spec, 2, replaceOp("behind a flag.", "behind a flag and a canary."))
					agentEdit(t, handler, spec, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
					requireReviewCarriedWith(t, handler, spec, 3, 1, restoreSentence(1), nil)
					version, want = 3, strconv.Itoa(review.Version)
				}
				requireRecordedCarry(t, handler, issue.Key, spec, version, "artifact.approved", "person", want)

				switch shape {
				case "ask":
					reviseDocument(t, handler, spec, "behind a flag.", "behind a flag and a canary.", version+1)
					ask := requestApproval(t, handler, spec)
					type followedApproval struct {
						Approval struct {
							Approved map[string]json.RawMessage `json:"approved"`
						} `json:"approval"`
					}
					read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask.ID, nil, "alice")
					if read.Code != http.StatusOK {
						t.Fatalf("read the approval request: status=%d body=%s", read.Code, read.Body.String())
					}
					members := decodeBody[struct {
						Ask followedApproval `json:"ask"`
					}](t, read).Ask.Approval.Approved
					if got := carriesVersionOf(t, "the approval request read", members); got != want {
						t.Errorf("the approval request read holds carries_version %s, want %s", got, want)
					}
					found := 0
					for _, event := range carryEvents(t, handler, issue.Key) {
						if event.Type != "ask.opened" {
							continue
						}
						payload := decodePayload[struct {
							ID string `json:"id"`
							followedApproval
						}](t, event)
						if payload.ID != ask.ID {
							continue
						}
						found++
						if got := carriesVersionOf(t, "the ask.opened payload", payload.Approval.Approved); got != want {
							t.Errorf("the ask.opened payload holds carries_version %s, want %s", got, want)
						}
					}
					if found != 1 {
						t.Fatalf("found %d ask.opened events for %s, want one", found, ask.ID)
					}
				case "upload":
					uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
						"actor": sessionActor(), "name": "spec.md", "content": restoreSpec + "\nA different requirement.\n",
						"precondition": uploadBase(t, handler, spec),
					})
					if uploaded.Code != http.StatusOK && uploaded.Code != http.StatusCreated {
						t.Fatalf("upload the superseding version: status=%d body=%s", uploaded.Code, uploaded.Body.String())
					}
					superseded := decodeBody[struct {
						Advice struct {
							Superseded map[string]json.RawMessage `json:"superseded_approval"`
						} `json:"advice"`
					}](t, uploaded).Advice.Superseded
					if got := carriesVersionOf(t, "the upload's superseded_approval", superseded); got != want {
						t.Errorf("the upload's superseded_approval holds carries_version %s, want %s", got, want)
					}
				case "retirement":
					retirement := retireTestDocument(t, database, spec)
					found := 0
					for _, event := range carryEvents(t, handler, issue.Key) {
						if event.Type != model.DocumentRetiredEventType || event.Seq != retirement.Event.Seq {
							continue
						}
						found++
						payload := decodePayload[struct {
							Superseded map[string]json.RawMessage `json:"superseded_approval"`
						}](t, event)
						if got := carriesVersionOf(t, "the document.retired payload's superseded_approval", payload.Superseded); got != want {
							t.Errorf("the document.retired payload's superseded_approval holds carries_version %s, want %s", got, want)
						}
					}
					if found != 1 {
						t.Fatalf("found %d document.retired events at seq %d, want the retirement's one", found, retirement.Event.Seq)
					}
				}
			})
		}
	}
}

// An older build encodes approval without carries_version on both its insert and its
// hand-back update. The database fills it from the named review, not from the previous
// request's value. An explicit key is never overwritten, and an unmatched approval stays
// absent in storage while the ask read answers null.
func TestAnOlderBuildsApprovalRequestTakesTheVersionItsApprovalCarries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	issue := createInteractionIssue(t, handler, "TEST", "An older build's approval requests", restoreSpec)
	spec := issue.PrimaryArtifactID
	original := reviewDocument(t, handler, spec, "alice", "approved", "")
	agentEdit(t, handler, spec, 2, replaceOp("behind a flag.", "behind a flag and a canary."))
	agentEdit(t, handler, spec, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
	requireReviewCarriedWith(t, handler, spec, 3, 1, restoreSentence(1), nil)
	reviseDocument(t, handler, spec, "behind a flag.", "behind a flag and a canary.", 4)
	request := requestApproval(t, handler, spec)
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+request.ID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the request to copy: status=%d body=%s", read.Code, read.Body.String())
	}
	template := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, read).Ask
	author, err := encodeJSON(template.Author)
	if err != nil {
		t.Fatal(err)
	}
	options, err := encodeJSON(template.Options)
	if err != nil {
		t.Fatal(err)
	}
	encodedApproval, err := json.Marshal(*template.Approval)
	if err != nil {
		t.Fatal(err)
	}
	// Copy the real approval's encoding, then remove the one member the older build
	// does not know, rather than spelling another approval shape in the test.
	olderApproval := func(t *testing.T) map[string]any {
		t.Helper()
		var approval map[string]any
		if err := json.Unmarshal(encodedApproval, &approval); err != nil {
			t.Fatal(err)
		}
		delete(approval["approved"].(map[string]any), "carries_version")
		return approval
	}
	insert := func(t *testing.T, id string, approval []byte) {
		t.Helper()
		// The insert in openApprovalAsk, including its node columns. These older
		// writes have no node; the compatibility projection accepts that.
		if _, err := database.Pool.Exec(ctx, `
			insert into asks (id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, kind, approval, created_at, node_kind, node_address)
			values ($1, $2, $3, $4, $5, $6, false, 'high', null, 'approval', $7, $8, $9, $10)
		`, id, template.IssueKey, template.ArtifactID, author, template.Question, options, approval, template.CreatedAt, nil, nil); err != nil {
			t.Fatalf("the older build's insert: %v", err)
		}
		// Ask reads require the opening event's identity even for an older row.
		appendAskEventAsAnEarlierRelease(t, database, issue.Key, "ask.opened", map[string]any{"id": id})
	}
	for _, tc := range []struct {
		name   string
		insert bool
		change func(map[string]any)
		stored string
		read   string
	}{
		{name: "insert", insert: true, stored: "1", read: "1"},
		{name: "rewrite", stored: "1", read: "1"},
		{name: "explicit integer", change: func(approved map[string]any) { approved["carries_version"] = 42 }, stored: "42", read: "42"},
		{name: "explicit null", change: func(approved map[string]any) { approved["carries_version"] = nil }, stored: "null", read: "null"},
		{name: "another review", change: func(approved map[string]any) {
			approved["version"], approved["at"], approved["by"] = original.Version, timestampValue(original.CreatedAt), original.Actor
		}, stored: "null", read: "null"},
		{name: "unmatched", change: func(approved map[string]any) { approved["at"] = "2000-01-01T00:00:00Z" }, read: "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approval := olderApproval(t)
			approved := approval["approved"].(map[string]any)
			if tc.change != nil {
				tc.change(approved)
			}
			encoded, err := json.Marshal(approval)
			if err != nil {
				t.Fatal(err)
			}
			id := uuid.NewString()
			if tc.insert {
				insert(t, id, encoded)
			} else {
				previous := olderApproval(t)
				previous["approved"].(map[string]any)["carries_version"] = 99
				initial, err := json.Marshal(previous)
				if err != nil {
					t.Fatal(err)
				}
				insert(t, id, initial)
				// The hand-back update in handBackApprovalAsk, word for word.
				if _, err := database.Pool.Exec(ctx, `
					update asks a
					set approval = $2, handed_back_reply_id = (select lr.id from (`+inboxsql.NewestReply+`) lr)
					where a.id = $1
				`, id, encoded); err != nil {
					t.Fatalf("the older build's hand-back update: %v", err)
				}
			}
			var stored []byte
			if err := database.Pool.QueryRow(ctx, `select approval -> 'approved' from asks where id = $1`, id).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			var members map[string]json.RawMessage
			if err := json.Unmarshal(stored, &members); err != nil {
				t.Fatal(err)
			}
			if tc.stored == "" {
				if _, present := members["carries_version"]; present {
					t.Errorf("the unmatchable approval stores a carries_version key: %s", stored)
				}
			} else if got := carriesVersionOf(t, "the older build's stored approval", members); got != tc.stored {
				t.Errorf("the older build's stored approval holds carries_version %s, want %s", got, tc.stored)
			}
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+id, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read the older build's request: status=%d body=%s", response.Code, response.Body.String())
			}
			var answer struct {
				Ask struct {
					Approval struct {
						Approved map[string]json.RawMessage `json:"approved"`
					} `json:"approval"`
				} `json:"ask"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			if got := carriesVersionOf(t, "the older build's request read", answer.Ask.Approval.Approved); got != tc.read {
				t.Errorf("the older build's request read holds carries_version %s, want %s", got, tc.read)
			}
		})
	}
}
