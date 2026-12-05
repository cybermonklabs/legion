package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A version whose text is the text of the version a person approved holds nothing he has not
// agreed to: an accidental edit undone, or a version written over a document that changed
// nothing. Dispatch carries the document's newest approval to that version in the transaction
// that writes it (docs.carryApproval), so the approval reads approved there, the write reports no
// approval it superseded, and a request for approval finds nothing to ask. A person's answer is
// held on the ask's node. When the answer is the whole change of the one version it writes (docs'
// changesAskAttributesAlone: text a person was editing in the browser can settle into the same
// version), that version changes only the server-owned attributes of the ask's block (R3), which
// R10's case carries an approval across, so text restored around a block answered since still
// carries the approval. Text one character away from the approved text
// is a change, and a version holding the approved text around a changed ask block is judged by the
// carry's cases (docs.carryVerdict), which carry no question's words.

// restoreSpec is the approved text the restore tests edit and restore.
const restoreSpec = "# Plan\n\nThe service ships behind a flag.\n\n- Announce the dates.\n- Pick the regions.\n"

// restoreSentence is the reason a review carried to a version restoring the approved text records.
func restoreSentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: this version's text is that version's, unchanged.", from)
}

// restoreCarriedSentence is restoreSentence where the approval restored is itself a carry: it names
// the version the person approved, then the version whose text is restored, the one that approval
// was carried to (docs' restoreCarriedReason).
func restoreCarriedSentence(approved, restored int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: this version's text is version %d's, unchanged, which that approval was carried to.", approved, restored)
}

// agentEdit applies ops through the edits route as the asking agent, in one batch that versions
// the document in the route's own transaction, waits until that version, number, reads, and
// answers the advice the write came back with.
func agentEdit(t *testing.T, handler http.Handler, artifactID string, number int, ops ...map[string]string) *testWriteAdvice {
	t.Helper()
	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops":   ops,
	})
	advice := adviceFromResponse(t, edited.Code, edited.Body.String())
	waitForArtifactVersion(t, handler, artifactID, number)
	return advice
}

// replaceOp is one edit operation replacing find with with.
func replaceOp(find, with string) map[string]string {
	return map[string]string{"op": "replace", "find": find, "with": with}
}

// approvedDocument is a document approveThenChange approved and then changed: its issue, its id and
// the ask of each ask block it was written with, by block id.
type approvedDocument struct {
	issueKey, artifactID string
	asks                 map[string]string
}

// approveThenChange writes restoreSpec followed by extra into a new issue's notes.md, a document no
// query covers (uncoveredDocument), waits for settlement to index each ask block blocks names (id
// to question), approves version 1 from the header as alice, then has the agent change its
// paragraph at version 2, which stales that approval. On the issue's spec R14 carries the approval
// across that edit by the record carry, since the Spec query takes memo callouts, criteria and
// requirements alone, so no restore test there would meet a stale approval to restore.
func approveThenChange(t *testing.T, handler http.Handler, title, extra string, blocks map[string]string) approvedDocument {
	t.Helper()
	issue := createInteractionIssue(t, handler, "TEST", title, "A spec")
	notes := uncoveredDocument(t, handler, issue.Key, restoreSpec+extra)
	asks := indexedDecisionBlocks(t, handler, issue.Key, notes, blocks)
	if review := reviewDocument(t, handler, notes, "alice", "approved", ""); review.Version != 1 {
		t.Fatalf("review = %#v, want an approval of version 1", review)
	}
	agentEdit(t, handler, notes, 2, replaceOp("behind a flag.", "behind a flag and a canary."))
	requireNoCarry(t, handler, notes, 1, "stale")
	return approvedDocument{issueKey: issue.Key, artifactID: notes, asks: asks}
}

// waveBlock is the one ask block of the restore tests that hold one, waveAsk, by its id.
var waveBlock = map[string]string{"wave": "How many regions take the first wave?"}

// (a) The agent edits the approved document by accident and undoes the edit: version 3's text is
// version 1's, byte for byte, so version 3 carries alice's approval of version 1 - one approved
// review in her name at version 3 with the restore's reason and no ask, and its artifact.approved
// before version 3's own artifact.version. The undo supersedes no approval, so its advice names
// none, and a request for approval returns the approval and opens nothing. The document is one no
// query covers (approveThenChange): on the spec R14's record carry carries the approval to version
// 2 already, and version 3 restores no stale approval.
func TestAVersionRestoringTheApprovedTextCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
	document := approveThenChange(t, handler, "Restore the approved text", "", nil)
	artifactID := document.artifactID

	advice := agentEdit(t, handler, artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
	if restored, approved := versionMarkdown(t, handler, artifactID, 3), versionMarkdown(t, handler, artifactID, 1); restored != approved {
		t.Fatalf("version 3 = %q, want version 1's text %q", restored, approved)
	}
	requireReviewCarriedWith(t, handler, artifactID, 3, 1, restoreSentence(1), nil)
	if reviews := documentReviews(t, handler, artifactID); len(reviews) != 2 {
		t.Fatalf("reviews = %+v, want the approval and its carry", reviews)
	}
	if advice.SupersededApproval != nil {
		t.Fatalf("the undo's superseded_approval = %#v, want none: its version carries the approval", advice.SupersededApproval)
	}

	approvedSeq, versionSeq := 0, 0
	for _, event := range carryEvents(t, handler, document.issueKey) {
		switch event.Type {
		case "artifact.approved":
			payload := decodePayload[struct {
				Version int     `json:"version"`
				Reason  *string `json:"reason"`
				AskID   *string `json:"ask_id"`
			}](t, event)
			if payload.Version == 3 {
				if event.Actor != (model.Actor{Kind: "user", ID: "alice", Proven: true}) || payload.Reason == nil || *payload.Reason != restoreSentence(1) || payload.AskID != nil {
					t.Fatalf("restored artifact.approved = actor %#v payload %s", event.Actor, event.Payload)
				}
				approvedSeq = event.Seq
			}
		case "artifact.version":
			if decodePayload[struct {
				Version model.Version `json:"version"`
			}](t, event).Version.Number == 3 {
				versionSeq = event.Seq
			}
		}
	}
	if approvedSeq == 0 || versionSeq == 0 || approvedSeq >= versionSeq {
		t.Fatalf("artifact.approved seq %d, artifact.version seq %d, want both for version 3 with the approval first", approvedSeq, versionSeq)
	}

	requested := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests", map[string]any{"actor": sessionActor()})
	if requested.Code != http.StatusOK || !strings.Contains(requested.Body.String(), `"ask":null`) || !strings.Contains(requested.Body.String(), `"state":"approved"`) {
		t.Fatalf("request after the undo: status=%d body=%s, want the approval at version 3 and no ask", requested.Code, requested.Body.String())
	}
}

// An approval request the agent opened on the accidental version follows the document to the
// undo's version, and the restore then answers it Approve in alice's name with the restore's
// reason, so the review names it and she is asked nothing. The document is one no query covers
// (approveThenChange): on the spec R14's record carry carries the approval to version 2, and the
// request opens no ask for the restore to answer.
func TestAnOpenApprovalRequestIsAnsweredByTheVersionRestoringTheApprovedText(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
	artifactID := approveThenChange(t, handler, "Request open at the undo", "", nil).artifactID
	request := requestApproval(t, handler, artifactID)
	if request.Approval.Version != 2 || request.Approval.Approved == nil || request.Approval.Approved.Version != 1 {
		t.Fatalf("request = %#v, want one at version 2 following the approval of version 1", request.Approval)
	}

	agentEdit(t, handler, artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
	requireReviewCarriedWith(t, handler, artifactID, 3, 1, restoreSentence(1), &request.ID)
	answered := readBlockAsk(t, handler, request.ID)
	if answered.State != "answered" || answered.Answer == nil || answered.Answer.User != "alice" ||
		!reflect.DeepEqual(answered.Answer.Selected, []string{"Approve"}) || answered.Answer.Text == nil || *answered.Answer.Text != restoreSentence(1) {
		t.Fatalf("request after the undo = state %q answer %#v, want Approve by alice with the restore's reason", answered.State, answered.Answer)
	}
	if answered.Approval == nil || answered.Approval.Version != 3 {
		t.Fatalf("request after the undo names version %#v, want 3", answered.Approval)
	}
}

// A version written over an approved document that changed nothing - a named version, which the
// versions route writes whatever changed - holds the approved text, so the approval stays current.
func TestANamedVersionThatChangesNothingKeepsTheApprovalCurrent(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	holdIssuesUnconverted(t, database)
	issue := createInteractionIssue(t, handler, "TEST", "Name an unchanged version", restoreSpec)
	reviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")

	named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions",
		map[string]string{"summary": "nothing changed"}, "alice")
	if named.Code != http.StatusCreated {
		t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
	}
	waitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 2)
	requireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 2, 1, restoreSentence(1), nil)
}

// The upload route writes its version itself, outside the document service's version write, and
// restores an approval as the edit route does: an agent that undoes its edit by uploading the
// approved text again gets version 3 approved in alice's name, and the upload supersedes nothing.
// The document is one no query covers (approveThenChange): on the spec R14's record carry carries
// the approval to version 2 already, and the upload restores no stale approval.
func TestAnUploadOfTheApprovedTextCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
	document := approveThenChange(t, handler, "Upload the approved text again", "", nil)

	uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+document.issueKey+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "notes.md", "content": versionMarkdown(t, handler, document.artifactID, 1),
		"precondition": uploadBase(t, handler, document.artifactID),
	})
	advice := adviceFromResponse(t, uploaded.Code, uploaded.Body.String())
	waitForArtifactVersion(t, handler, document.artifactID, 3)
	if restored, approved := versionMarkdown(t, handler, document.artifactID, 3), versionMarkdown(t, handler, document.artifactID, 1); restored != approved {
		t.Fatalf("version 3 = %q, want version 1's text %q", restored, approved)
	}
	requireReviewCarriedWith(t, handler, document.artifactID, 3, 1, restoreSentence(1), nil)
	if advice.SupersededApproval != nil {
		t.Fatalf("the upload's superseded_approval = %#v, want none: its version carries the approval", advice.SupersededApproval)
	}
}

// respellSpec is the approved text of the restore tests whose approved version another renderer
// version stored: restoreSpec's heading and paragraph, then a loose list, which the tests respell
// as another renderer version's build could have stored it (respellVersion).
const respellSpec = "# Plan\n\nThe service ships behind a flag.\n\n- first\n\n- second\n\n- third\n"

// respellList is text with the blank line between the items "- first" and "- second" of its loose
// list taken out, which leaves the list loose and its tree as it was, in a spelling no renderer
// version writes: another spelling of the same tree, as a build of another renderer version could
// have stored one of its own.
func respellList(text string) string {
	return strings.Replace(text, "- first\n\n- second", "- first\n- second", 1)
}

// respellVersion stores version number of artifactID in another spelling of its tree, one no
// renderer version writes (respellList), stamped stamp (renderer_version, nil for none), as a
// build of another renderer version could have stored its own. It fails t unless this build reads
// that text and renders it again as the version held it, and that text is not the version's own
// (storeRespelled), and returns the text it stored.
func respellVersion(t *testing.T, database *store.Store, artifactID string, number int, stamp *int) string {
	t.Helper()
	written := versionText(t, database, artifactID, number)
	respelled := respellList(written)
	storeRespelled(t, database, artifactID, number, written, respelled, stamp)
	return respelled
}

// storeVersionAs stores markdown as version number of artifactID, stamped stamp
// (renderer_version, nil for none), as a build of that renderer version could have stored it.
func storeVersionAs(t *testing.T, database *store.Store, artifactID string, number int, markdown string, stamp *int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $3, renderer_version = $4 where artifact_id = $1 and number = $2
	`, artifactID, number, markdown, stamp); err != nil {
		t.Fatalf("store version %d's markdown and renderer version: %v", number, err)
	}
}

// storeRespelled stores respelled as version number of artifactID, stamped stamp (storeVersionAs),
// where written is the markdown that version holds and respelled another spelling of its tree, as
// a build of another renderer version could have stored it. It fails t unless this build reads
// respelled and renders it again as written, and respelled is not written itself.
func storeRespelled(t *testing.T, database *store.Store, artifactID string, number int, written, respelled string, stamp *int) {
	t.Helper()
	if again, _, err := pmdoc.RenderingOf(respelled); err != nil || again != written || respelled == written {
		t.Fatalf("the respelled version %d %q renders %q (%v), want another spelling of %q", number, respelled, again, err, written)
	}
	storeVersionAs(t, database, artifactID, number, respelled, stamp)
}

// A renderer change (pmdoc.RendererVersion) leaves every version stored before it in its
// renderer's spelling of the document, so the restore compares an approved version that another
// renderer version stored as this build renders it (docs.restoresApprovedText). alice approves
// version 1, stored in such a spelling of its loose list, and the agent changes the paragraph at
// version 2 and opens an approval request there. The agent's upload of version 1's stored text
// with one item changed is a change, version 3, and carries nothing; its upload of version 1's
// stored text itself writes version 4 in this build's spelling, which is not version 1's bytes,
// and carries her approval to it, answering the request Approve in her name. The document is one
// no query covers (uncoveredDocument): R14 carries a spec's approval across the paragraph's edit
// by the record carry, since the Spec query takes memo callouts, criteria and requirements alone.
func TestAnUploadOfAnApprovedTextAnotherRendererVersionStoredCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	issue := createInteractionIssue(t, handler, "TEST", "Upload a text another renderer version stored", "A spec")
	artifactID := uncoveredDocument(t, handler, issue.Key, respellSpec)
	awaitSettled(t, database, artifactID)
	written := versionMarkdown(t, handler, artifactID, 1)
	another := pmdoc.RendererVersion - 1
	approved := respellVersion(t, database, artifactID, 1, &another)
	if review := reviewDocument(t, handler, artifactID, "alice", "approved", ""); review.Version != 1 {
		t.Fatalf("review = %#v, want an approval of version 1", review)
	}
	agentEdit(t, handler, artifactID, 2, replaceOp("behind a flag.", "behind a flag and a canary."))
	requireNoCarry(t, handler, artifactID, 1, "stale")
	request := requestApproval(t, handler, artifactID)
	if request.Approval.Version != 2 || request.Approval.Approved == nil || request.Approval.Approved.Version != 1 {
		t.Fatalf("request = %#v, want one at version 2 following the approval of version 1", request.Approval)
	}

	upload := func(number int, content string) {
		t.Helper()
		uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"actor": sessionActor(), "name": "notes.md", "content": content,
			"precondition": uploadBase(t, handler, artifactID),
		})
		adviceFromResponse(t, uploaded.Code, uploaded.Body.String())
		waitForArtifactVersion(t, handler, artifactID, number)
	}
	upload(3, strings.Replace(approved, "- third\n", "- fourth\n", 1))
	// The open request makes the document read awaiting rather than stale.
	requireNoCarry(t, handler, artifactID, 1, "awaiting")
	if ask := readBlockAsk(t, handler, request.ID); ask.State != "open" {
		t.Fatalf("approval request after version 3 = state %q answer %#v, want it still open", ask.State, ask.Answer)
	}

	upload(4, approved)
	if restored := versionMarkdown(t, handler, artifactID, 4); restored != written || restored == approved {
		t.Fatalf("version 4 = %q, want this build's spelling %q of version 1's stored text %q", restored, written, approved)
	}
	requireReviewCarriedWith(t, handler, artifactID, 4, 1, restoreSentence(1), &request.ID)
	answered := readBlockAsk(t, handler, request.ID)
	if answered.State != "answered" || answered.Answer == nil || answered.Answer.User != "alice" ||
		!reflect.DeepEqual(answered.Answer.Selected, []string{"Approve"}) {
		t.Fatalf("request after version 4 = state %q answer %#v, want Approve by alice", answered.State, answered.Answer)
	}
}

// A named version over an approved document that changed nothing holds the approved text when
// another renderer version stored that text, or none stamped it, as this build renders it: the
// approval stays current, carried to the named version, though its bytes are not the approved
// version's.
func TestANamedVersionKeepsCurrentAnApprovalOfATextAnotherRendererVersionStored(t *testing.T) {
	t.Parallel()
	another := pmdoc.RendererVersion - 1
	for _, test := range []struct {
		name  string
		stamp *int
	}{
		{"stamped with another renderer version", &another},
		{"stamped with none", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
			holdIssuesUnconverted(t, database)
			issue := createInteractionIssue(t, handler, "TEST", "Name a version of a text another renderer version stored", respellSpec)
			artifactID := issue.PrimaryArtifactID
			awaitSettled(t, database, artifactID)
			written := versionMarkdown(t, handler, artifactID, 1)
			approved := respellVersion(t, database, artifactID, 1, test.stamp)
			if review := reviewDocument(t, handler, artifactID, "alice", "approved", ""); review.Version != 1 {
				t.Fatalf("review = %#v, want an approval of version 1", review)
			}

			named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/versions",
				map[string]string{"summary": "nothing changed"}, "alice")
			if named.Code != http.StatusCreated {
				t.Fatalf("name a version: status=%d body=%s", named.Code, named.Body.String())
			}
			waitForArtifactVersion(t, handler, artifactID, 2)
			if version := versionMarkdown(t, handler, artifactID, 2); version != written || version == approved {
				t.Fatalf("version 2 = %q, want this build's spelling %q of version 1's stored text %q", version, written, approved)
			}
			requireReviewCarriedWith(t, handler, artifactID, 2, 1, restoreSentence(1), nil)
		})
	}
}

// approveThenOthersAnswer writes restoreSpec and waveAsk into a new issue's notes.md, a document no
// query covers (uncoveredDocument), has alice approve version 1 while the block is open, and has
// bob answer the block, which writes version 2, its block's kept state alone (R3): the block's row
// now holds bob's decision, and R5's case carries alice's approval to version 2. The agent cannot
// delete the block bob answered (R6): its delete is refused and writes no version. Bob then
// deletes the block, which writes version 3 and stales the approval. On the issue's spec R14
// carries the approval across that delete by the record carry, since the Spec query takes no ask
// block, so no restore test there would meet a stale approval to restore.
func approveThenOthersAnswer(t *testing.T, handler http.Handler, database *store.Store, title string) approvedDocument {
	t.Helper()
	issue := createInteractionIssue(t, handler, "TEST", title, "A spec")
	notes := uncoveredDocument(t, handler, issue.Key, restoreSpec+"\n"+waveAsk)
	asks := indexedDecisionBlocks(t, handler, issue.Key, notes, waveBlock)
	approveVersion(t, handler, notes, "alice", 1)
	answerDecisionBlock(t, handler, asks["wave"], "bob", []string{"Two"}, "", nil)
	requireStateVersionsPast(t, handler, database, notes, 1, 1)
	requireCarriedByTheAttributeCase(t, handler, notes, "alice", 1, 2)
	deleteWave := map[string]any{"actor": sessionActor(), "ops": []map[string]string{{"op": "delete", "block": "wave"}}}
	if refused := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/edits", deleteWave); refused.Code != http.StatusConflict ||
		decodeBody[errorBody](t, refused).Code != apicode.AnsweredAskKept.V1Name() {
		t.Fatalf("the agent deletes the block bob answered: status=%d body=%s, want 409 %s", refused.Code, refused.Body.String(), apicode.AnsweredAskKept.V1Name())
	}
	requireNoVersionPast(t, handler, database, notes, 2)
	if deleted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/edits", deleteWave, "bob"); deleted.Code != http.StatusOK {
		t.Fatalf("bob deletes the block he answered: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	waitForArtifactVersion(t, handler, notes, 3)
	requireNoCarry(t, handler, notes, 2, "stale")
	return approvedDocument{issueKey: issue.Key, artifactID: notes, asks: asks}
}

// requireApprovedTextRestored fails t unless the write the test made since bob's delete wrote
// version 4, version 1's text byte for byte - the block as an agent writes it, with none of the
// server-owned attributes - and the settlement after it wrote version 5, version 2's text byte for
// byte, with the block's kept state from its ask's node, which bob answered (docs.keptAskState),
// and R5's case carried alice's approval to both.
func requireApprovedTextRestored(t *testing.T, handler http.Handler, database *store.Store, document approvedDocument) {
	t.Helper()
	waitForArtifactVersion(t, handler, document.artifactID, 4)
	if restored, approved := versionMarkdown(t, handler, document.artifactID, 4), versionMarkdown(t, handler, document.artifactID, 1); restored != approved {
		t.Fatalf("version 4 = %q, want version 1's text %q", restored, approved)
	}
	latest := requireStateVersionsPast(t, handler, database, document.artifactID, 4, 1)
	if kept, answered := versionMarkdown(t, handler, document.artifactID, latest), versionMarkdown(t, handler, document.artifactID, 2); kept != answered {
		t.Fatalf("version %d = %q, want version 2's text %q, the block showing bob's answer's kept state", latest, kept, answered)
	}
	requireCarriedByTheAttributeCase(t, handler, document.artifactID, "alice", 1, latest)
	if ask := readBlockAsk(t, handler, document.asks["wave"]); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "bob" {
		t.Fatalf("the restored block's ask = state %q answer %#v, want bob's answer kept", ask.State, ask.Answer)
	}
}

// The approved text over a block decided since is still the approved text: bob answered the block
// alice approved open, whose state that writes into the block (R3), which R5's case carries her
// approval across; bob deleted the block, and the agent inserts its approved markdown again.
// Version 4 is version 1 byte for byte, and its block agrees with its row and its node - it shows
// no answer state, and asks the wording the row was decided on - so R5's case carries alice's
// approval to it, and answers the approval request the agent opened at version 3; the settlement
// after it writes the block's kept state back, and her approval is carried to that version too.
// The document is one no query covers (approveThenOthersAnswer): on the spec R14's record carry
// carries the approval across bob's delete, and the request opens no ask for the restore to answer.
func TestTheApprovedTextOverABlockDecidedSinceCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	document := approveThenOthersAnswer(t, handler, database, "Approved text over a decided block")
	request := requestApproval(t, handler, document.artifactID)

	agentEdit(t, handler, document.artifactID, 4, map[string]string{"op": "insert", "after": "end", "markdown": waveAsk})
	requireApprovedTextRestored(t, handler, database, document)
	if ask := readBlockAsk(t, handler, request.ID); ask.State != "answered" {
		t.Fatalf("approval request after version 4 = state %q answer %#v, want it answered by the carry", ask.State, ask.Answer)
	}
}

// The upload route holds the blocks to their rows as the edit route does, and so carries alike: an
// upload of version 1's text over the block bob decided since restores the approved text, and
// carries alice's approval. The document is one no query covers (approveThenOthersAnswer): on the
// spec R14's record carry carries the approval across bob's delete, and the upload restores no
// stale approval.
func TestAnUploadOfTheApprovedTextOverABlockDecidedSinceCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	document := approveThenOthersAnswer(t, handler, database, "Uploaded approved text over a decided block")

	uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+document.issueKey+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "notes.md", "content": versionMarkdown(t, handler, document.artifactID, 1),
		"precondition": uploadBase(t, handler, document.artifactID),
	})
	if advice := adviceFromResponse(t, uploaded.Code, uploaded.Body.String()); advice.SupersededApproval != nil {
		t.Fatalf("the upload's superseded_approval = %#v, want none: the approval was already stale", advice.SupersededApproval)
	}
	requireApprovedTextRestored(t, handler, database, document)
}

// (b) The undo misses by one character: version 3 is version 1 with its period an exclamation
// mark, which is a change, so the approval stays stale, the undo supersedes nothing (the approval
// was already stale) and a request for approval opens one. The document is one no query covers
// (approveThenChange): on the spec R14's record carry carries the approval across both edits,
// since the Spec query takes no paragraph.
func TestAVersionOneCharacterFromTheApprovedTextLeavesTheApprovalStale(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
	artifactID := approveThenChange(t, handler, "Nearly restore the approved text", "", nil).artifactID

	advice := agentEdit(t, handler, artifactID, 3, replaceOp("behind a flag and a canary.", "behind a flag!"))
	approved, nearly := versionMarkdown(t, handler, artifactID, 1), versionMarkdown(t, handler, artifactID, 3)
	if want := strings.Replace(approved, "behind a flag.", "behind a flag!", 1); nearly != want || len(nearly) != len(approved) {
		t.Fatalf("version 3 = %q, want version 1 with one character changed, %q", nearly, want)
	}
	requireNoCarry(t, handler, artifactID, 1, "stale")
	if advice.SupersededApproval != nil {
		t.Fatalf("the near undo's superseded_approval = %#v, want none: the approval was already stale", advice.SupersededApproval)
	}
	request := requestApproval(t, handler, artifactID)
	if request.Approval.Version != 3 || request.Approval.Approved == nil || request.Approval.Approved.Version != 1 {
		t.Fatalf("request = %#v, want one at version 3 following the approval of version 1", request.Approval)
	}
}

// (c) Version 3 holds version 1's text outside its ask block, restored, and an ask block
// changed since. Such a version is judged by the carry's cases (docs.carryVerdict), which carry
// the server-owned attributes of an ask block and no word of its question: an agent's reword of
// the open block is a change, so the approval stays stale. The document is one no query covers
// (approveThenChange): on the spec R14's record carry carries the approval across the reword too,
// since the Spec query takes no ask block.
func TestARestoredTextAroundADecisionBlockTheAgentRewordedLeavesTheApprovalStale(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
	artifactID := approveThenChange(t, handler, "Restore around a reworded block", "\n"+waveAsk, waveBlock).artifactID

	agentEdit(t, handler, artifactID, 3,
		replaceOp("behind a flag and a canary.", "behind a flag."),
		replaceOp("How many regions take the first wave?", "How many regions go in the first wave?"))
	requireRestoredAroundAChangedBlock(t, handler, artifactID, 3)
	requireNoCarry(t, handler, artifactID, 1, "stale")
}

// (c) Text restored around the approver's own answer: alice answers the open block while the
// paragraph is still changed, which writes version 3, the block's kept state alone (R3), and the
// agent then restores the paragraph. Version 4 is version 1's text but for what a version keeps of
// her answer - the block's state, answerer and time - so R5's case carries her approval to it.
// The document is one no query covers (approveThenChange): on the spec R14's record carry carries
// the approval across the paragraph's edit and her answer, since the Spec query takes neither a
// paragraph nor an ask block.
func TestARestoredTextAroundTheApproversOwnAnswerIsTheApprovedText(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	document := approveThenChange(t, handler, "Restore around her answer", "\n"+waveAsk, waveBlock)
	artifactID := document.artifactID

	answerDecisionBlock(t, handler, document.asks["wave"], "alice", []string{"Two"}, "", nil)
	requireStateVersionsPast(t, handler, database, artifactID, 2, 1)
	requireNoCarry(t, handler, artifactID, 1, "stale")

	agentEdit(t, handler, artifactID, 4, replaceOp("behind a flag and a canary.", "behind a flag."))
	restored, approved := versionMarkdown(t, handler, artifactID, 4), versionMarkdown(t, handler, artifactID, 1)
	if askServerAttribute.ReplaceAllString(restored, "") != approved || !strings.Contains(restored, ` state="answered" answered_by="alice" answered_at="`) {
		t.Fatalf("version 4 = %q, want version 1's text %q but for the block's kept state of her answer", restored, approved)
	}
	requireReviewCarriedWith(t, handler, artifactID, 4, 1, attributeRemovalSentence(1), nil)
	if ask := readBlockAsk(t, handler, document.asks["wave"]); ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" {
		t.Fatalf("the block's ask = state %q answer %#v, want alice's answer on it", ask.State, ask.Answer)
	}
}

// requireRestoredAroundAChangedBlock fails t unless version number of the document holds version
// 1's text outside its ask blocks and is not version 1's text.
func requireRestoredAroundAChangedBlock(t *testing.T, handler http.Handler, artifactID string, number int) {
	t.Helper()
	approved, restored := versionMarkdown(t, handler, artifactID, 1), versionMarkdown(t, handler, artifactID, number)
	if cutAskBlocks(t, restored) != cutAskBlocks(t, approved) || restored == approved {
		t.Fatalf("version %d = %q, want version 1's text %q outside a changed ask block", number, restored, approved)
	}
}

// cutAskBlocks is markdown rendered again with every top-level ask block left out.
func cutAskBlocks(t *testing.T, markdown string) string {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	kept := tree.Children[:0]
	for _, child := range tree.Children {
		if child.Type != "ask" {
			kept = append(kept, child)
		}
	}
	tree.Children = kept
	cut, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render %q without its ask blocks: %v", markdown, err)
	}
	return cut
}
