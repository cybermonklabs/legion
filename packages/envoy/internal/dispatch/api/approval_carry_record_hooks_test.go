//go:build testhooks

package api

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Every path that carries an approval records the carry: each writes, through writeCarriedReview,
// a review whose carries_version is the version the person approved, on the reviews reads and in
// its artifact.approved payload. The inventory is the callers of carryNewestApproval, which hands
// writeCarriedReview the reason and the version it names: a version write (carryApproval), whose
// text is the approved text, or that of a version an approval was carried to, or whose every
// difference is one of the carry cases; an upload (CarryUploadedApproval); and the follow of a
// closed issue's versions at its reopen (FollowClosedIssueVersions, followVersion).
func TestACarriedApprovalIsRecordedAsACarryOnEachCarryPath(t *testing.T) {
	t.Parallel()
	for _, path := range approvalCarryPaths() {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			carried := path.carry(t)
			requireReviewCarriedWith(t, carried.handler, carried.artifactID, carried.version, carried.from, carried.reason, nil)
			requireRecordedCarry(t, carried.handler, carried.issueKey, carried.artifactID, carried.version, "artifact.approved", "person", strconv.Itoa(carried.carries))
		})
	}
}

type approvalCarryPath struct {
	name  string
	carry func(t *testing.T) carriedPath
}

func approvalCarryPaths() []approvalCarryPath {
	return []approvalCarryPath{
		{name: "an edit whose text is the approved text (carryApproval, restoreReason)", carry: func(t *testing.T) carriedPath {
			handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
			document := approveThenChange(t, handler, "Carried by an edit", "", nil)
			agentEdit(t, handler, document.artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
			return carriedPath{handler: handler, database: database, issueKey: document.issueKey, artifactID: document.artifactID, version: 3, from: 1, reason: restoreSentence(1), carries: 1}
		}},
		{name: "an edit whose text is that of a version an approval was carried to (carryApproval, restoreCarriedReason)", carry: func(t *testing.T) carriedPath {
			handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
			document := approveThenChange(t, handler, "Carried twice by edits", "", nil)
			agentEdit(t, handler, document.artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
			requireReviewCarriedWith(t, handler, document.artifactID, 3, 1, restoreSentence(1), nil)
			agentEdit(t, handler, document.artifactID, 4, replaceOp("behind a flag.", "behind a flag and a canary."))
			agentEdit(t, handler, document.artifactID, 5, replaceOp("behind a flag and a canary.", "behind a flag."))
			return carriedPath{handler: handler, database: database, issueKey: document.issueKey, artifactID: document.artifactID, version: 5, from: 3, reason: restoreCarriedSentence(1, 3), carries: 1}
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
			return carriedPath{handler: handler, database: database, issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, version: approved + 1, from: approved, reason: attributeRemovalSentence(approved), carries: approved}
		}},
		{name: "an upload that restores the text (CarryUploadedApproval)", carry: func(t *testing.T) carriedPath {
			handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
			document := approveThenChange(t, handler, "Carried by an upload", "", nil)
			uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+document.issueKey+"/artifacts", map[string]any{
				"actor": sessionActor(), "name": "spec.md", "content": versionMarkdown(t, handler, document.artifactID, 1),
				"precondition": uploadBase(t, handler, document.artifactID),
			})
			if uploaded.Code != http.StatusOK && uploaded.Code != http.StatusCreated {
				t.Fatalf("upload the approved text again: status=%d body=%s", uploaded.Code, uploaded.Body.String())
			}
			waitForArtifactVersion(t, handler, document.artifactID, 3)
			return carriedPath{handler: handler, database: database, issueKey: document.issueKey, artifactID: document.artifactID, version: 3, from: 1, reason: restoreSentence(1), carries: 1}
		}},
		{name: "the follow of a closed issue's versions (followVersion)", carry: func(t *testing.T) carriedPath {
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
			return carriedPath{handler: handler, database: database, issueKey: issue.Key, artifactID: f.spec, version: closed, from: approved.Version, reason: restoreSentence(approved.Version), carries: approved.Version}
		}},
	}
}

type carriedPath struct {
	handler              http.Handler
	database             *store.Store
	issueKey, artifactID string
	version, from        int
	reason               string
	carries              int
}
