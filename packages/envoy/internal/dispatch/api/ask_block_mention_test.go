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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func citingAskBlockMarkdown(question, option string) string {
	return "Context for the decision.\n\n" +
		":::ask{#q1}\n" +
		"Which way for " + question + "?\n\n" +
		"* Follow " + option + ": the way it points\n" +
		"* Hold: wait here\n" +
		":::\n"
}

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

func requireNoBacklinks(t *testing.T, handler http.Handler, database *store.Store, base map[string]int, stage, key string) {
	t.Helper()
	if edges := graphEdges(t, handler, url.Values{"to": {"dispatch://" + key}, "kind": {"mentions"}}).Edges; len(edges) != 0 {
		t.Fatalf("after %s, %s has the backlinks %#v, want none; its stored edges are %s",
			stage, key, edges, edgeRowsTo(t, database, key))
	}
	requireBacklinkCount(t, handler, database, base, key, 0)
}

func awaitAskQuestion(t *testing.T, handler http.Handler, askID, question string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("ask %s to hold the question %q", askID, question), func() (string, bool) {
		read := readBlockAsk(t, handler, askID)
		return read.Question, read.Question == question
	})
}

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
	createReferenceAPIProject(t, handler, "AIM")
	question := mentionTargetIssue(t, handler, "AIM", "The way the question names")
	option := mentionTargetIssue(t, handler, "AIM", "The way an option names")
	answer := mentionTargetIssue(t, handler, "AIM", "The way the answer names")
	alone := mentionTargetIssue(t, handler, "AIM", "The way a stand-alone ask names")
	reworded := mentionTargetIssue(t, handler, "AIM", "The way a reworded ask names")
	base := backlinkBaselines(t, handler, question.Key, option.Key, answer.Key, alone.Key, reworded.Key)

	issue := createInteractionIssue(t, handler, "TEST", "A decision in a document",
		citingAskBlockMarkdown(question.Key, option.Key))
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "q1", "Which way for "+question.Key+"?")
	ask := blockAskID(t, handler, issue.Key, "q1")
	requireOneBacklink(t, handler, database, base, "the settlement of the new ask block", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the settlement of the new ask block", option.Key, "/spec#b-")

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

	answered := answerPartAsk(t, handler, readBlockAsk(t, handler, ask), "alice", nil, "Take "+answer.Key+" instead.")
	awaitSettled(t, database, issue.PrimaryArtifactID)
	requireOneBacklink(t, handler, database, base, "the answer", question.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the answer", option.Key, "/spec#b-")
	requireOneBacklink(t, handler, database, base, "the answer", answer.Key, "/ask/")

	rewordAsAnEarlierRelease(t, database, issue.Key, answered, "Which lane for "+question.Key+"?", answered.Options)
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

func storedAnswerMarkdown(key string) string {
	return "Context for the decision.\n\n" +
		`:::ask{#q1 urgency="med" multiple="false" state="answered" answered_by="alice" ` +
		`answered_at="2026-09-12T13:20:00Z" selected="[]" answer="Take ` + key + ` instead."}` + "\n" +
		"Which way now?\n\n" +
		"* Go: move along\n" +
		"* Hold: wait here\n" +
		":::\n"
}
