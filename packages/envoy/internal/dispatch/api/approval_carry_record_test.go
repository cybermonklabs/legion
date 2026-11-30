package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Dispatch records its own carry of an approval as a carry (R2 of dispatch://INFRA-6844): the
// review a carry writes in a person's name at a later version holds carries_version, the version of
// the review it carries, and every other review holds the key at null, whatever its reason says.
// Each read of a review serves the key, null included, so a reader tells a Dispatch that records
// the carry from one released before it: the v1 and v2 reviews reads, the approval of the document
// read, and the payload of the artifact.approved or artifact.changes_requested the review appended,
// beside the review's kind. These tests read each answer as the JSON Dispatch wrote, member by
// member, so a key that is missing fails where a decoded null would pass.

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
// a plan: (1) alice's approval of version 1 is no carry; (2) her answer to the decision block of
// version 1 writes version 2, and Dispatch carries her approval to it, carries_version 1; (3) her
// own approval of version 3, whose reason opens with the carry's words, and (4) of version 4,
// whose reason is a carry's sentence whole and names version 3, which she approved, are no carry:
// no reason's words set the field; (5) her request for changes is no carry, on the
// artifact.changes_requested payload too; (6) a plan review's approval is no carry; and (7) the
// approval read at a cut taken after (2) names the carry.
func TestACarriedApprovalIsRecordedAsACarry(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	issue := createInteractionIssue(t, handler, "TEST", "A carry recorded as a carry", "Context\n\n"+regionAsk)
	spec := issue.PrimaryArtifactID
	asks := indexedDecisionBlocks(t, handler, issue.Key, spec, map[string]string{"region": "Which region goes first?"})

	if review := reviewDocument(t, handler, spec, "alice", "approved", ""); review.Version != 1 {
		t.Fatalf("review = %#v, want alice's approval of version 1", review)
	}
	requireRecordedCarry(t, handler, issue.Key, spec, 1, "artifact.approved", "person", "null")

	answerDecisionBlock(t, handler, asks["region"], "alice", []string{"East"}, "", nil)
	waitForArtifactVersion(t, handler, spec, 2)
	requireCarriedReview(t, handler, spec, 2, 1, nil)
	requireRecordedCarry(t, handler, issue.Key, spec, 2, "artifact.approved", "person", "1")
	cut := databaseCut(t, database)
	time.Sleep(5 * time.Millisecond)

	reviseDocument(t, handler, spec, "Context", "Context, revised once", 3)
	reviewDocument(t, handler, spec, "alice", "approved", "Carried forward from the approval of version 2")
	requireRecordedCarry(t, handler, issue.Key, spec, 3, "artifact.approved", "person", "null")

	reviseDocument(t, handler, spec, "revised once", "revised twice", 4)
	reviewDocument(t, handler, spec, "alice", "approved", restoreSentence(3))
	requireRecordedCarry(t, handler, issue.Key, spec, 4, "artifact.approved", "person", "null")

	reviseDocument(t, handler, spec, "revised twice", "revised three times", 5)
	reviewDocument(t, handler, spec, "alice", "changes_requested", "Name the rollback path.")
	requireRecordedCarry(t, handler, issue.Key, spec, 5, "artifact.changes_requested", "person", "null")

	plan := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n")
	if recorded := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews",
		map[string]any{"actor": sessionActor(), "version": 1}); recorded.Code != http.StatusCreated {
		t.Fatalf("record the plan review: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	requireRecordedCarry(t, handler, issue.Key, plan.Artifact.ID, 1, "artifact.approved", "plan_review", "null")

	atCut := approvalMembers(t, handler, withAsOf(t, "/api/v1/artifacts/"+spec, cut))
	if string(atCut["version"]) != "2" {
		t.Fatalf("the approval at the cut after the carry names the review of version %s, want 2", atCut["version"])
	}
	if got := carriesVersionOf(t, "the approval at the cut after the carry", atCut); got != "1" {
		t.Fatalf("the approval at the cut after the carry holds carries_version %s, want 1", got)
	}
}

// reopenSentence is the reason a review carried to a version holding the approved text with the
// questions it showed resolved open again records (docs' reopenReason).
func reopenSentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: this version's text is that version's, with the questions it showed resolved open again.", from)
}

// carriedPath is what one carry path left: the document on its issue, the version the carry wrote
// and the version of the approval it carried, and the reason the carry recorded.
type carriedPath struct {
	handler              http.Handler
	issueKey, artifactID string
	version, from        int
	reason               string
}

// Every path that carries an approval records the carry: each writes, through writeCarriedReview,
// a review whose carries_version is the version of the approval it follows, on the reviews reads
// and in its artifact.approved payload. The inventory is writeCarriedReview's callers: the answer
// carry and the restore of a version write (carryApproval), the restore of an upload
// (CarryRestoredApproval), the reopen carry of a version write (reopenedApproval), and the follow
// of a closed issue's versions at its reopen (FollowClosedIssueVersions).
func TestACarriedApprovalIsRecordedAsACarryOnEachCarryPath(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name  string
		carry func(t *testing.T) carriedPath
	}{
		{name: "the answer to a decision block (carryApproval, carryReason)", carry: func(t *testing.T) carriedPath {
			handler := approvalCarryHandler(t)
			issue := createInteractionIssue(t, handler, "TEST", "Carried by an answer", "Context\n\n"+regionAsk)
			asks := indexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})
			reviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
			answerDecisionBlock(t, handler, asks["region"], "alice", []string{"East"}, "", nil)
			waitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 2)
			return carriedPath{handler: handler, issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, version: 2, from: 1, reason: carrySentence(1)}
		}},
		{name: "an edit whose text is the approved text (carryApproval, restoreReason)", carry: func(t *testing.T) carriedPath {
			handler := approvalCarryHandler(t)
			document := approveThenChange(t, handler, "Carried by an edit", "", nil)
			agentEdit(t, handler, document.artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
			return carriedPath{handler: handler, issueKey: document.issueKey, artifactID: document.artifactID, version: 3, from: 1, reason: restoreSentence(1)}
		}},
		{name: "an upload that restores the text (CarryRestoredApproval)", carry: func(t *testing.T) carriedPath {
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
			return carriedPath{handler: handler, issueKey: document.issueKey, artifactID: document.artifactID, version: 3, from: 1, reason: restoreSentence(1)}
		}},
		{name: "a reopen (reopenedApproval, reopenReason)", carry: func(t *testing.T) carriedPath {
			// As in TestAnApprovalGivenBetweenTheReopenAndItsSettlementStaysApproved: the close
			// withdraws the decision, the closed issue's settlement writes it resolved, alice
			// approves that version between the reopen and its settlement, and the settlement's
			// version, the decision open again, carries her approval.
			handler, database, documents := settlingCarryDocuments(t, time.Hour)
			issue := createInteractionIssue(t, handler, "TEST", "Carried by a reopen", reopenDecisionSpec)
			c := reopenCarryCase{handler: handler, database: database, documents: documents, issue: issue.Key, spec: issue.PrimaryArtifactID}
			c.settle(t, "the spec")
			awaitIndexedAskBlock(t, handler, c.spec, "reopen-decision", "Ship it?")
			closeArtifactIssue(t, handler, c.issue)
			c.settle(t, "the closed issue's spec")
			closed := latestVersion(t, database, c.spec).Number
			if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
				t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
			}
			if review := reviewDocument(t, handler, c.spec, "alice", "approved", ""); review.Version != closed {
				t.Fatalf("alice's approval reviews version %d, want %d, the latest while the reopen's settlement is owed", review.Version, closed)
			}
			c.settle(t, "the reopened issue's spec")
			return carriedPath{handler: handler, issueKey: c.issue, artifactID: c.spec, version: closed + 1, from: closed, reason: reopenSentence(closed)}
		}},
		{name: "the follow of a closed issue's versions (followVersion)", carry: func(t *testing.T) carriedPath {
			// As in TestAReopenCarriesAnApprovalToTheApprovedTextAClosedSettlementWroteBack: a
			// browser edit on the open issue stales alice's approval, one inside the close margin
			// writes the approved text back in a settlement that carries nothing, and the reopen
			// carries her approval to that version.
			handler, database, documentService := newClosedSettlementHandler(t)
			issue := createInteractionIssue(t, handler, "TEST", "Carried by a reopen's follow", "Context\n")
			f := closedEditFixture{handler: handler, database: database, documents: documentService, spec: issue.PrimaryArtifactID}
			awaitSettled(t, database, f.spec)
			approved := reviewDocument(t, handler, f.spec, "alice", "approved", "")
			f.peer = connectBrowserPeer(t, documentService, f.spec)
			stored := storedUpdateCount(t, database, f.spec)
			f.peer.edit(t, replaceFirstParagraph("Context", "Context, changed while open"))
			f.peer.barrier(t)
			awaitStoredUpdates(t, database, f.spec, stored+1)
			awaitSettledVersionHolding(t, handler, database, f.spec, "changed while open")
			closeIssueThroughPatch(t, handler, database, issue.Key)
			awaitSettled(t, database, f.spec)
			closed := settleClosedEdit(t, f, replaceFirstParagraph("Context, changed while open", "Context"))
			if read := readApproval(t, handler, f.spec); read.Approval == nil || read.Approval.State != "stale" || read.Approval.LatestVersion != closed {
				t.Fatalf("approval after the closed issue's settlement = %s, want stale at version %d: such a settlement carries nothing", describeApproval(read), closed)
			}
			reopenAndSettle(t, f, issue.Key)
			return carriedPath{handler: handler, issueKey: issue.Key, artifactID: f.spec, version: closed, from: approved.Version, reason: restoreSentence(approved.Version)}
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			carried := path.carry(t)
			requireReviewCarriedWith(t, carried.handler, carried.artifactID, carried.version, carried.from, carried.reason, nil)
			requireRecordedCarry(t, carried.handler, carried.issueKey, carried.artifactID, carried.version, "artifact.approved", "person", strconv.Itoa(carried.from))
		})
	}
}
