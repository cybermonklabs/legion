// ask_block_mention_test.go holds the one source of a mention written inside an ask block: the
// document. An ask a document block holds indexes only its answer - its question and its options
// are the block's text, which the document's version scan and its block index own - so a key the
// block writes makes one edge and one backlink however many writers of that ask's edges run over
// it (refs.AskIndexedText). An ask no block holds is unchanged: its own question is its own edge.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// citingAskBlockMarkdown is a document holding one ask block `#q1`: its question names question,
// and the label of its first option names option.
func citingAskBlockMarkdown(question, option string) string {
	return "Context for the decision.\n\n" +
		":::ask{#q1}\n" +
		"Which way for " + question + "?\n\n" +
		"* Follow " + option + ": the way it points\n" +
		"* Hold: wait here\n" +
		":::\n"
}

// requireOneBacklink fails unless the issue key carries exactly one backlink, whose node's
// reference holds within - `/spec#b-` for a block of the document, `/ask/` for a part of the
// ask - and the issue read counts one above the key's baseline. stage names the write the test
// had just made, so a failure says which writer of the ask's edges wrote a second edge.
func requireOneBacklink(t *testing.T, handler http.Handler, database *store.Store, base map[string]int, stage, key, within string) {
	t.Helper()
	edges := graphEdges(t, handler, url.Values{"to": {"dispatch://" + key}, "kind": {"mentions"}}).Edges
	if len(edges) != 1 || !strings.Contains(edges[0].Node.Ref, within) {
		listed := make([]string, 0, len(edges))
		for _, edge := range edges {
			listed = append(listed, edge.Node.Kind+" "+edge.Node.Ref)
		}
		t.Fatalf("after %s, %s has %d backlinks (%s), want one whose node holds %q; its stored edges are %s",
			stage, key, len(edges), strings.Join(listed, ", "), within, edgeRowsTo(t, database, key))
	}
	requireBacklinkCount(t, handler, database, base, key, 1)
}

// requireNoBacklinks fails unless nothing cites the issue key at all.
func requireNoBacklinks(t *testing.T, handler http.Handler, database *store.Store, base map[string]int, stage, key string) {
	t.Helper()
	if edges := graphEdges(t, handler, url.Values{"to": {"dispatch://" + key}, "kind": {"mentions"}}).Edges; len(edges) != 0 {
		t.Fatalf("after %s, %s has the backlinks %#v, want none; its stored edges are %s",
			stage, key, edges, edgeRowsTo(t, database, key))
	}
	requireBacklinkCount(t, handler, database, base, key, 0)
}

// awaitAskQuestion waits until the ask's row holds question, which is how a test sees the
// settlement that took an edit of the block into the ask.
func awaitAskQuestion(t *testing.T, handler http.Handler, askID, question string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("ask %s to hold the question %q", askID, question), func() (string, bool) {
		read := readBlockAsk(t, handler, askID)
		return read.Question, read.Question == question
	})
}

// drainBlockIndexes runs the block-index reconciliation until it owes nothing: no `scope` row of
// the whole grammar's queue, which owes a re-index of the sources around a document and owes the
// document its own index where its text writes a `#id` (docs' reindexScope), and no document and
// no item owed a block index. That is the pass the server runs on its own tick: a test that marked
// them owed (refs.RebuildAll), or whose settlement opened an ask block, waits for that drain
// rather than for a clock. The drain runs the woken loop
// (docs.Service.RunBlockIndexReconciliationOnWake), which reads and records no period, and wakes
// it at each poll that finds something owed, so no pass waits out
// docs.BlockIndexReconcileInterval behind a period an earlier pass served.
func drainBlockIndexes(t *testing.T, database *store.Store, service *docs.Service) {
	t.Helper()
	leases := storetest.Leases(t, database.Pool)
	ctx, stop := context.WithCancel(context.Background())
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunBlockIndexReconciliationOnWake(ctx, leases, wake)
	}()
	defer func() {
		stop()
		<-done
	}()
	testwait.UntilPolling(t, 20*time.Millisecond, "the block index to owe nothing (scopes, documents and items owed)", func() (string, bool) {
		var scopes, documents, items int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from refs_grammar_owed where kind = 'scope'),
			       (select count(*) from document_block_versions where version is null),
			       (select count(*) from ask_block_state where owed_at is not null)
			       + (select count(*) from comment_block_state where owed_at is not null)
			       + (select count(*) from message_block_state where owed_at is not null)
		`).Scan(&scopes, &documents, &items); err != nil {
			t.Fatalf("read what the block index owes: %v", err)
		}
		drained := scopes == 0 && documents == 0 && items == 0
		if !drained {
			select {
			case wake <- struct{}{}:
			default:
			}
		}
		return fmt.Sprintf("%d scopes, %d documents and %d items owed", scopes, documents, items), drained
	})
}

// A drain runs its pass at once in a period a pass of the block index's lease has served already,
// as the drain before it serves one when its pass ends before it stops the loop: a drain that read
// that period would wait out docs.BlockIndexReconcileInterval with its document owed. The served
// period is the current one and the next, so the wait it would make is whole whenever it starts.
func TestADrainRunsTheBlockIndexAtOnceInAPeriodAnotherPassServed(t *testing.T) {
	t.Parallel()
	handler, database, documentService := blockAskHandlerWithDocuments(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "TEST", "A spec the drain indexes again", "Context for the drain.\n")
	drainBlockIndexes(t, database, documentService)
	if !duty.Exclusive(ctx, nil, storetest.Leases(t, database.Pool), docs.BlockIndexLease,
		time.Now().Add(docs.BlockIndexReconcileInterval), docs.BlockIndexReconcileInterval, func(context.Context) {}) {
		t.Fatal("no pass of the block index's lease ran to serve the period")
	}
	if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = null where artifact_id = $1::uuid`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("owe the spec a block index: %v", err)
	}
	began := time.Now()
	drainBlockIndexes(t, database, documentService)
	if waited := time.Since(began); waited >= docs.BlockIndexReconcileInterval {
		t.Fatalf("the drain indexed the owed spec after %s, at least the block index's interval of %s: it waited out the served period",
			waited.Round(time.Millisecond), docs.BlockIndexReconcileInterval)
	}
}

// documentRefsTo is how many rows of refs the document writes to the issue key: the document's
// own edges, which refs.RebuildAll reconciles from its stored latest version.
func documentRefsTo(t *testing.T, database *store.Store, artifactID, key string) int {
	t.Helper()
	var edges int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*)::int from refs
		where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2
	`, artifactID, key).Scan(&edges); err != nil {
		t.Fatalf("count the edges of document %s to %s: %v", artifactID, key, err)
	}
	return edges
}

// askBlockIssue creates another issue of the TEST project whose spec is markdown, forced past
// the duplicate check, and answers its key and the id of its spec. createInteractionIssue makes
// the project it is given, so a test that already created one issue of TEST takes this instead.
func askBlockIssue(t *testing.T, handler http.Handler, title, markdown string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	response := createIssueRequest(t, handler, map[string]any{
		"project": "TEST", "title": title, "spec": markdown, "force": true,
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create the issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, response)
}

// A mention inside an ask block has one source, the document, so it makes one edge and one
// backlink after every writer of that ask's edges: the settlement of the new block, an edit of
// the block in the document, a reword through PATCH /api/v1/asks/{id}, the answer, the restore
// of a decided wording, the drain of the ask's owed index, refs.RebuildAll and the drain after
// it. An ask no block holds keeps its own question's edge, which the stand-alone ask at the end
// shows. The answer is the ask's own, so a key its text names is the ask's one edge, a label it
// selects adds none (the block's option line holds it already), and a key in the `answer`
// attribute of a version stored before one build served alone is no edge of the document.
func TestAMentionInsideAnAskBlockMakesOneEdgeAndOneBacklink(t *testing.T) {
	t.Parallel()
	handler, database, documentService := blockAskHandlerWithDocuments(t)
	ctx := context.Background()
	// The targets stand in a project of their own, created before the issue whose document
	// cites them: createInteractionIssue makes the project it is given.
	createReferenceAPIProject(t, handler, "AIM")
	question := mentionTargetIssue(t, handler, "AIM", "The way the question names")
	option := mentionTargetIssue(t, handler, "AIM", "The way an option names")
	answer := mentionTargetIssue(t, handler, "AIM", "The way the answer names")
	alone := mentionTargetIssue(t, handler, "AIM", "The way a stand-alone ask names")
	reworded := mentionTargetIssue(t, handler, "AIM", "The way a reworded ask names")
	base := backlinkBaselines(t, handler, question.Key, option.Key, answer.Key, alone.Key, reworded.Key)

	// The settlement of a new ask block.
	issue := createInteractionIssue(t, handler, "TEST", "A decision in a document",
		citingAskBlockMarkdown(question.Key, option.Key))
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "q1", "Which way for "+question.Key+"?")
	ask := blockAskID(t, handler, issue.Key, "q1")
	requireOneBacklink(t, handler, database, base, "the settlement of the new ask block", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the settlement of the new ask block", option.Key, "/spec#b-")

	// The block's edit in the document, which settlement takes into the ask's row
	// (planEditedAskReferences).
	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops":   []map[string]string{{"op": "replace", "find": "Which way for", "with": "Which path for"}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the ask block in the document: status=%d body=%s", edited.Code, edited.Body.String())
	}
	awaitAskQuestion(t, handler, ask, "Which path for "+question.Key+"?")
	awaitSettled(t, database, issue.PrimaryArtifactID)
	requireOneBacklink(t, handler, database, base, "the edit of the block in the document", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the edit of the block in the document", option.Key, "/spec#b-")

	// A reword through the ask route, which writes the text into the document itself
	// (docs.SetAskBlockText) and reconciles the ask's own references beside it.
	read := readBlockAsk(t, handler, ask)
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
		"question": "Which road for " + question.Key + "?", "expected_edited_at": read.EditedAt,
	}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("reword the block ask: status=%d body=%s", patched.Code, patched.Body.String())
	}
	awaitSettled(t, database, issue.PrimaryArtifactID)
	requireOneBacklink(t, handler, database, base, "a reword through PATCH /api/v1/asks/{id}", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "a reword through PATCH /api/v1/asks/{id}", option.Key, "/spec#b-")

	// The answer, whose own words are the ask's one text: its key is the ask's edge.
	answered := answerPartAsk(t, handler, readBlockAsk(t, handler, ask), "alice", nil, "Take "+answer.Key+" instead.")
	awaitSettled(t, database, issue.PrimaryArtifactID)
	requireOneBacklink(t, handler, database, base, "the answer", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the answer", option.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the answer", answer.Key, "/ask/")

	// The restore of a decided wording: a task of an earlier release reworded the decided ask's
	// row, and the boot's restoration writes the decided wording back and indexes it again.
	rewordAsAnEarlierRelease(t, database, issue.Key, answered, "Which lane for "+question.Key+"?", answered.Options)
	// That helper appends its ask.edited with max(seq) + 1 and leaves the issue's own counter
	// where it was, which every later append of the server reads (events' nextOwnerSeq), so the
	// counter is moved here: the rest of this test writes more events on this issue.
	if _, err := database.Pool.Exec(ctx, `
		update issues set last_seq = (select max(seq) from events where issue_key = $1) where key = $1
	`, issue.Key); err != nil {
		t.Fatalf("move the issue's event counter past the earlier release's event: %v", err)
	}
	if restored, _, err := documentService.RestoreDecidedWordings(ctx); err != nil || restored != 1 {
		t.Fatalf("the restoration restored %d asks (%v), want the one block ask", restored, err)
	}
	awaitSettled(t, database, issue.PrimaryArtifactID)
	requireOneBacklink(t, handler, database, base, "the restore of the decided wording", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the restore of the decided wording", option.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the restore of the decided wording", answer.Key, "/ask/")

	// The drain of the ask's owed index (planAskIfOwed).
	if _, err := database.Pool.Exec(ctx, `update ask_block_state set owed_at = now() where ask_id = $1::uuid`, ask); err != nil {
		t.Fatalf("mark the ask's part index owed: %v", err)
	}
	if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool,
		refs.OwedItemBlock{Kind: refs.ItemAsk, ID: ask}, testOrigins); err != nil || !indexed {
		t.Fatalf("the drain indexed the owed ask = %v (%v), want it indexed", indexed, err)
	}
	requireOneBacklink(t, handler, database, base, "the drain of the ask's owed index", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the drain of the ask's owed index", option.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the drain of the ask's owed index", answer.Key, "/ask/")

	// refs.RebuildAll and the drain of what it marks owed.
	if _, err := refs.RebuildAll(ctx, database.Pool, testOrigins); err != nil {
		t.Fatalf("rebuild every source's references: %v", err)
	}
	requireOneBacklink(t, handler, database, base, "refs.RebuildAll", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "refs.RebuildAll", option.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "refs.RebuildAll", answer.Key, "/ask/")
	drainBlockIndexes(t, database, documentService)
	requireOneBacklink(t, handler, database, base, "the drain after refs.RebuildAll", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the drain after refs.RebuildAll", option.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the drain after refs.RebuildAll", answer.Key, "/ask/")

	// An ask answered by selecting the option whose label names an issue: the labels an answer
	// selects are option labels, which the block's own option line holds, so the answer pairs no
	// link of them. An answered ask takes no second answer (ASK_CLOSED), so this is a block of
	// its own, written into the same document.
	chosen := mentionTargetIssue(t, handler, "AIM", "The way a selected option names")
	base[chosen.Key] = issueBacklinkCount(t, handler, chosen.Key)
	appended := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#q2}\n" +
			"Which way next?\n\n* Follow " + chosen.Key + ": the way it points\n* Hold: wait here\n:::\n"}},
	})
	if appended.Code != http.StatusOK {
		t.Fatalf("write the second ask block: status=%d body=%s", appended.Code, appended.Body.String())
	}
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "q2", "Which way next?")
	choosing := blockAskID(t, handler, issue.Key, "q2")
	requireOneBacklink(t, handler, database, base, "the settlement of the second ask block", chosen.Key, "/spec#b-")
	answerPartAsk(t, handler, readBlockAsk(t, handler, choosing), "alice", []string{"Follow " + chosen.Key}, "")
	awaitSettled(t, database, issue.PrimaryArtifactID)
	requireOneBacklink(t, handler, database, base, "an answer selecting the option naming it", chosen.Key, "/spec#b-")

	// For contrast, an ask no document block holds: its question is its own text, so its key is
	// the ask's edge, and a reword moves that edge to the key the new question names.
	standalone := createPartAsk(t, handler, issue.Key, "Should we take "+alone.Key+"?")
	requireOneBacklink(t, handler, database, base, "a stand-alone ask's create", alone.Key, "/ask/")
	if patched := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+standalone.ID, map[string]any{
		"actor": sessionActor(), "question": "Should we take " + reworded.Key + "?",
		"expected_edited_at": standalone.EditedAt,
	}); patched.Code != http.StatusOK {
		t.Fatalf("reword the stand-alone ask: status=%d body=%s", patched.Code, patched.Body.String())
	}
	requireOneBacklink(t, handler, database, base, "a stand-alone ask's reword", reworded.Key, "/ask/")
	requireNoBacklinks(t, handler, database, base, "a stand-alone ask's reword", alone.Key)

	// A document whose latest version is stored in the shape of pmdoc's ask-answered.md, its
	// opener carrying the answer's own words: the ask is that answer's one source, so the
	// document's index reads no key in them (refs.DocumentIndexed). The version is written here
	// because this build takes those attributes off every version it writes
	// (docs' withoutUnkeptAskAttributes); only a build that kept an answered ask's words in its
	// opener leaves them, and the latest version of a document nobody has written since holds
	// them still.
	stored := mentionTargetIssue(t, handler, "AIM", "The way a stored answer names")
	base[stored.Key] = issueBacklinkCount(t, handler, stored.Key)
	holding := askBlockIssue(t, handler, "A stored answer in the opener",
		citingAskBlockMarkdown(question.Key, option.Key))
	awaitIndexedAskBlock(t, handler, holding.PrimaryArtifactID, "q1", "Which way for "+question.Key+"?")
	holdingAsk := blockAskID(t, handler, holding.Key, "q1")
	answerPartAsk(t, handler, readBlockAsk(t, handler, holdingAsk), "alice", nil, "Take "+stored.Key+" instead.")
	awaitSettled(t, database, holding.PrimaryArtifactID)
	if _, err := database.Pool.Exec(ctx, `
		update artifact_versions set markdown = $2
		where artifact_id = $1::uuid and number = (
			select max(number) from artifact_versions where artifact_id = $1::uuid and markdown is not null)
	`, holding.PrimaryArtifactID, storedAnswerMarkdown(stored.Key)); err != nil {
		t.Fatalf("store the latest version in the shape of ask-answered.md: %v", err)
	}
	if _, err := refs.RebuildAll(ctx, database.Pool, testOrigins); err != nil {
		t.Fatalf("rebuild every source's references over the stored answer: %v", err)
	}
	if edges := documentRefsTo(t, database, holding.PrimaryArtifactID, stored.Key); edges != 0 {
		t.Fatalf("the document holding the answer's words in its opener writes %d edges to %s, want none: the ask is the answer's one source",
			edges, stored.Key)
	}
	requireOneBacklink(t, handler, database, base, "the rebuild over a version holding the answer's words", stored.Key, "/ask/")
}

// storedAnswerMarkdown is a document whose ask block's opening line carries the answer's own
// words, as a version written while a build that kept them in the opener served holds them
// (pmdoc/testdata/corpus/ask-answered.md): `selected` and `answer` beside the server's other
// attributes, the answer naming key.
func storedAnswerMarkdown(key string) string {
	return "Context for the decision.\n\n" +
		`:::ask{#q1 urgency="med" multiple="false" state="answered" answered_by="alice" ` +
		`answered_at="2026-09-12T13:20:00Z" selected="[]" answer="Take ` + key + ` instead."}` + "\n" +
		"Which way now?\n\n" +
		"* Go: move along\n" +
		"* Hold: wait here\n" +
		":::\n"
}
