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

const restoreSpec = "# Plan\n\nThe service ships behind a flag.\n\n- Announce the dates.\n- Pick the regions.\n"

func restoreSentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: this version's text is that version's, unchanged.", from)
}

func restoreCarriedSentence(approved, restored int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: this version's text is version %d's, unchanged, which that approval was carried to.", approved, restored)
}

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

func replaceOp(find, with string) map[string]string {
	return map[string]string{"op": "replace", "find": find, "with": with}
}

type approvedDocument struct {
	issueKey, artifactID string
	asks                 map[string]string
}

func approveThenChange(t *testing.T, handler http.Handler, title, extra string, blocks map[string]string) approvedDocument {
	t.Helper()
	issue := createInteractionIssue(t, handler, "TEST", title, restoreSpec+extra)
	asks := indexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, blocks)
	if review := reviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", ""); review.Version != 1 {
		t.Fatalf("review = %#v, want an approval of version 1", review)
	}
	agentEdit(t, handler, issue.PrimaryArtifactID, 2, replaceOp("behind a flag.", "behind a flag and a canary."))
	requireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "stale")
	return approvedDocument{issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, asks: asks}
}

var waveBlock = map[string]string{"wave": "How many regions take the first wave?"}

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

func TestANamedVersionThatChangesNothingKeepsTheApprovalCurrent(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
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

func TestAnUploadOfTheApprovedTextCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
	document := approveThenChange(t, handler, "Upload the approved text again", "", nil)

	uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+document.issueKey+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "spec.md", "content": versionMarkdown(t, handler, document.artifactID, 1),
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

func answerCarriedSentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: the approver's answers to its ask blocks, "+
		"given after the approval, were the whole change since it.", from)
}

func TestTheApprovedTextUnderACarriedApprovalCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	issue := createInteractionIssue(t, handler, "TEST", "The approved text under a carried approval", restoreSpec)
	artifactID := issue.PrimaryArtifactID
	approveVersion(t, handler, artifactID, "alice", 1)

	asks := insertDecisionBlocks(t, handler, issue.Key, artifactID, "\n"+waveAsk, 2, waveBlock)
	answerDecisionBlock(t, handler, asks["wave"], "alice", []string{"Two"}, "", nil)
	answered := requireStateVersionsPast(t, handler, database, artifactID, 2, 1)
	requireReviewCarriedWith(t, handler, artifactID, answered, 1, answerCarriedSentence(1), nil)

	deleted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": sessionActor(), "ops": []map[string]string{{"op": "delete", "block": "wave"}},
	}, "alice")
	if deleted.Code != http.StatusOK {
		t.Fatalf("alice takes her answered block out again: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	back := answered + 1
	waitForArtifactVersion(t, handler, artifactID, back)
	if restored, approved := versionMarkdown(t, handler, artifactID, back), versionMarkdown(t, handler, artifactID, 1); restored != approved {
		t.Fatalf("version %d = %q, want version 1's text %q", back, restored, approved)
	}
	requireReviewCarriedWith(t, handler, artifactID, back, 1, restoreSentence(1), nil)
}

const respellSpec = "# Plan\n\nThe service ships behind a flag.\n\n- first\n\n- second\n\n- third\n"

func respellList(text string) string {
	return strings.Replace(text, "- first\n\n- second", "- first\n- second", 1)
}

func respellVersion(t *testing.T, database *store.Store, artifactID string, number int, stamp *int) string {
	t.Helper()
	written := versionText(t, database, artifactID, number)
	respelled := respellList(written)
	storeRespelled(t, database, artifactID, number, written, respelled, stamp)
	return respelled
}

func storeVersionAs(t *testing.T, database *store.Store, artifactID string, number int, markdown string, stamp *int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $3, renderer_version = $4 where artifact_id = $1 and number = $2
	`, artifactID, number, markdown, stamp); err != nil {
		t.Fatalf("store version %d's markdown and renderer version: %v", number, err)
	}
}

func storeRespelled(t *testing.T, database *store.Store, artifactID string, number int, written, respelled string, stamp *int) {
	t.Helper()
	if again, _, err := pmdoc.RenderingOf(respelled); err != nil || again != written || respelled == written {
		t.Fatalf("the respelled version %d %q renders %q (%v), want another spelling of %q", number, respelled, again, err, written)
	}
	storeVersionAs(t, database, artifactID, number, respelled, stamp)
}

func TestAnUploadOfAnApprovedTextAnotherRendererVersionStoredCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	issue := createInteractionIssue(t, handler, "TEST", "Upload a text another renderer version stored", respellSpec)
	artifactID := issue.PrimaryArtifactID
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
			"actor": sessionActor(), "name": "spec.md", "content": content,
			"precondition": uploadBase(t, handler, artifactID),
		})
		adviceFromResponse(t, uploaded.Code, uploaded.Body.String())
		waitForArtifactVersion(t, handler, artifactID, number)
	}
	upload(3, strings.Replace(approved, "- third\n", "- fourth\n", 1))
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

func approveThenOthersAnswer(t *testing.T, handler http.Handler, database *store.Store, title string) approvedDocument {
	t.Helper()
	issue := createInteractionIssue(t, handler, "TEST", title, restoreSpec+"\n"+waveAsk)
	asks := indexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, waveBlock)
	approveVersion(t, handler, issue.PrimaryArtifactID, "alice", 1)
	answerDecisionBlock(t, handler, asks["wave"], "bob", []string{"Two"}, "", nil)
	requireStateVersionsPast(t, handler, database, issue.PrimaryArtifactID, 1, 1)
	requireCarriedByTheAttributeCase(t, handler, issue.PrimaryArtifactID, "alice", 1, 2)
	deleteWave := map[string]any{"actor": sessionActor(), "ops": []map[string]string{{"op": "delete", "block": "wave"}}}
	if refused := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", deleteWave); refused.Code != http.StatusConflict ||
		decodeBody[errorBody](t, refused).Code != apicode.AnsweredAskKept.V1Name() {
		t.Fatalf("the agent deletes the block bob answered: status=%d body=%s, want 409 %s", refused.Code, refused.Body.String(), apicode.AnsweredAskKept.V1Name())
	}
	requireNoVersionPast(t, handler, database, issue.PrimaryArtifactID, 2)
	if deleted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", deleteWave, "bob"); deleted.Code != http.StatusOK {
		t.Fatalf("bob deletes the block he answered: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	waitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 3)
	requireNoCarry(t, handler, issue.PrimaryArtifactID, 2, "stale")
	return approvedDocument{issueKey: issue.Key, artifactID: issue.PrimaryArtifactID, asks: asks}
}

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

func TestAnUploadOfTheApprovedTextOverABlockDecidedSinceCarriesTheApproval(t *testing.T) {
	t.Parallel()
	handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
	document := approveThenOthersAnswer(t, handler, database, "Uploaded approved text over a decided block")

	uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+document.issueKey+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "spec.md", "content": versionMarkdown(t, handler, document.artifactID, 1),
		"precondition": uploadBase(t, handler, document.artifactID),
	})
	if advice := adviceFromResponse(t, uploaded.Code, uploaded.Body.String()); advice.SupersededApproval != nil {
		t.Fatalf("the upload's superseded_approval = %#v, want none: the approval was already stale", advice.SupersededApproval)
	}
	requireApprovedTextRestored(t, handler, database, document)
}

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

func requireRestoredAroundAChangedBlock(t *testing.T, handler http.Handler, artifactID string, number int) {
	t.Helper()
	approved, restored := versionMarkdown(t, handler, artifactID, 1), versionMarkdown(t, handler, artifactID, number)
	if cutAskBlocks(t, restored) != cutAskBlocks(t, approved) || restored == approved {
		t.Fatalf("version %d = %q, want version 1's text %q outside a changed ask block", number, restored, approved)
	}
}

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
