package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The seed of TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader
// (display_trees_routes_test.go): the records the walk reads beside the read drive's own seed.

// newStoredTextWorld is the read drive's seeded world (newDriveWorld's rig and seed) with the
// records this walk needs beside it: the drive's seed writes an issue with its spec, documents in
// two versions, comments with a reply and a correction, messages with a correction, asks, a
// broadcast, a handoff, a priority, references and check results, and seedStoredTexts adds the
// texts no row of that seed holds. The fills of priority_members and issue_resolved run before
// the seed's first write, as a deployment's stand once they are done, so a page of one
// priority's issues is answered by its own handler (priorityPageSource, listPriorityPage) and
// the walk reads it (storedTextReads). The rig's server runs as one whose process runs the search
// items worker (searchItemsWorkerRuns), so a search writes nothing before it reads:
// search_items_queue is drained once after the seed instead, as newDriveWorld drains it, so a
// search reads the seed's texts and answers their snippets.
func newStoredTextWorld(t *testing.T) *driveWorld {
	t.Helper()
	world := newDriveRig(t)
	fillPriorityMembers(t, world.raw)
	fillIssueResolved(t, world.raw)
	world.seed(t)
	world.seedStoredTexts(t)
	awaitSettledDocuments(t, world.raw)
	drainSearchItems(t, t.Context(), world.raw)
	return world
}

// storedTextReadings counts the readings this walk has made over every world of the package, so
// a read served over POST carries an idempotency key of its own on each of them and is answered
// afresh rather than handed the recorded answer of the reading before it.
var storedTextReadings atomic.Int64

// cut is the database's own present time, the cut each route that answers at a cut is read at:
// after every write of the seed, and never later than the database's now(), which such a route
// refuses.
func (w *driveWorld) cut(t *testing.T) string {
	t.Helper()
	var now string
	if err := w.raw.Pool.QueryRow(t.Context(), `select to_char(now() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`).Scan(&now); err != nil {
		t.Fatalf("read the database's present time, the cut this walk reads at: %v", err)
	}
	return now
}

// seedStoredTexts writes the stored texts the read drive's own seed does not hold: the ask blocks
// a document's text read answers and the one the decisions read answers as an open question, the
// reasons a review and an approval give, an ask with two options answered with a text, an ask
// declined with a note, an ask resolved with a reason, the reason an issue's components give for
// touching none, a priority description edited once to cite a lens, a handoff body holding
// strings and a proof list, a check result with an observed text, the replies that answer a
// block, a comment on an ask's question that mentions the session, the mentions the reference
// reads answer, the spec's requirement at proposed, which the proposed read answers, the two
// questions the related reads find, the publication that carries a person's answer to a session,
// a person's Rewrite of four asks, whose original wording every ask read answers, and a review of
// the spec, whose reason the issue, Inbox and replies reads answer in its approval gate.
// Each write names its answer, so a seed that no longer writes what it wrote fails here rather
// than leaving a path with no text.
func (w *driveWorld) seedStoredTexts(t *testing.T) {
	t.Helper()
	issue, notes := w.values["issue"], w.values["notes"]
	write := func(what, method, target string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, w.rig.handler, method, target, body, "alice")
		if response.Code != want {
			t.Errorf("seed %s (%s %s): status=%d body=%s, want %d", what, method, target, response.Code, cutBody(response.Body.String()), want)
		}
		return response
	}

	// The ask blocks, written before the reviews below so that each review's approval stands on
	// its document's newest version: one in the notes and one in the guide, each answered with a
	// text and a chosen label, which every text read of a document answers (model.TextAsk); and
	// one in the issue's spec, left open, which the decisions reads answer as an open question
	// (specOpenQuestions, the issue's open asks whose block is in its spec).
	uploadDocument(t, w.rig.handler, "/api/v1/issues/"+issue, "notes.md", notesWithAnAskBlock)
	notesAsk := w.askBlock(t, "/api/v1/issues/"+issue+"/asks", "notes-ask")
	write("the answer the notes' ask block carries", http.MethodPost, "/api/v1/asks/"+notesAsk+"/answer",
		map[string]any{"selected": []string{"The first"}, "text": "The **first** note, as it was written.", "expected_edited_at": nil},
		http.StatusOK)
	uploadDocument(t, w.rig.handler, "/api/v1/projects/"+driveProject, "guide.md", guideWithAnAskBlock)
	guideBlockAsk := w.askBlock(t, "/api/v1/artifacts/"+w.values["guide"]+"/asks", "guide-ask")
	write("the answer the guide's ask block carries", http.MethodPost, "/api/v1/asks/"+guideBlockAsk+"/answer",
		map[string]any{"selected": []string{"This one"}, "text": "This **guide**, first of all.", "expected_edited_at": nil},
		http.StatusOK)
	// The spec also cites the project's guide, so the document references reads of the spec (which
	// the drive names) answer a cited row: a cited document is built from its artifact columns
	// alone (noTextOnACitedDocument), and a read that started filling its approval's reason, which
	// the guide's review below gives, would answer that text there.
	editSpec(t, w.rig.handler, issue, []map[string]any{{"op": "insert", "after": "end", "markdown": "The drive runs as the **guide** at dispatch://" +
		driveProject + "/artifact/" + w.values["guideSlug"] + " says.\n\n" + specAskBlock}})
	specAsk := w.askBlock(t, "/api/v1/issues/"+issue+"/asks", "spec-question")
	w.seedStoredTextRewrite(t, specAsk)

	// A document review that asks for changes, with its reason, and the approval that follows it
	// with a reason of its own.
	write("a review asking for changes, with its reason", http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "The **rollback** step is missing."}, http.StatusCreated)
	write("the approval that follows it, with its reason", http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "approved", "reason": "The rollback step is *written* now."}, http.StatusCreated)

	// The walk reads the `me` routes as drivePerson, and /api/v1/me/reviews answers only the
	// reviews a person gave with no approval ask: drivePerson's own approval of the notes, with
	// its reason. The drive seed's approval of the notes answered their approval ask, so no ask is
	// open for this review to answer.
	w.as(t, drivePerson, http.MethodPost, "/api/v1/artifacts/"+notes+"/reviews",
		map[string]any{"state": "approved", "reason": "The notes read **complete** to me."}, http.StatusCreated)

	// The anchored ask, reworded twice - first to carry two options with descriptions, then over
	// those options, so the content the second edit replaced holds options with their own
	// descriptions - and answered with a text and a chosen label.
	ask := w.values["ask"]
	write("the ask reworded to carry two options", http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
		"question": "Is the **cut** in the right place?",
		"options": []map[string]string{
			{"label": "Yes, `keep it`", "description": "The cut stands where the *plan* put it."},
			{"label": "No, move it", "description": "The cut moves to the **next** block."},
		},
	}, http.StatusOK)
	write("the ask reworded again, over its described options", http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
		"question": "Is the **cut** in the place the plan put it?",
		"options": []map[string]string{
			{"label": "Yes, `keep it`", "description": "The cut stands where the *plan* put it."},
			{"label": "No, move it", "description": "The cut moves to the **next** block."},
		},
	}, http.StatusOK)
	w.seedStoredTextRewrite(t, ask)
	answered := decodeBody[askRead](t, write("the ask read before it is answered", http.MethodGet, "/api/v1/asks/"+ask, nil, http.StatusOK))
	write("the answer with its text and its chosen label", http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"selected": []string{"Yes, `keep it`"}, "text": "Keeping it **here**.", "expected_edited_at": answered.Ask.EditedAt,
	}, http.StatusOK)

	// An open ask with two options carrying descriptions, which the inbox and the ask lists read,
	// and an ask declined with a reason.
	described := decodeBody[model.Ask](t, write("an open ask with two described options", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which **reading** does the page draw?",
			"options": []map[string]string{
				{"label": "The stored one", "description": "The tree the *write* stored."},
				{"label": "A fresh one", "description": "A tree read at the `moment` of the read."},
			},
		}, http.StatusCreated))
	declined := decodeBody[model.Ask](t, write("an ask to decline", http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Shall the drive **stop** here?"}, http.StatusCreated))
	write("the decline with its note, which is the resolution's reason", http.MethodPost, "/api/v1/asks/"+declined.ID+"/decline",
		map[string]any{"note": "The drive **goes on**; nobody need answer."}, http.StatusOK)

	// The reason the issue's components give for touching none.
	write("the reason the issue's components give", http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"components": map[string]any{"mode": "none", "reason": "It touches no **component**: it changes a read alone."}}, http.StatusOK)

	// A handoff whose body holds strings and a proof list, the latest of its phase.
	w.asSession(t, driveSession, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/"+w.values["phase"],
		map[string]any{"body": `{"summary":"Shipped the **parser**.","proof":["` + "`go test ./...`" + ` passes.","The *second* proof."]}`},
		http.StatusCreated)

	// A check result carrying an observed text.
	if recorded := recordResult(t, w.rig.handler, issue, resultBody("k1", "pass", headCommit,
		map[string]any{"observed": "The server **recorded** the result."})); recorded.Code != http.StatusCreated {
		t.Errorf("seed a check result with an observed text: status=%d body=%s", recorded.Code, cutBody(recorded.Body.String()))
	}

	// A comment on the project document the related reads name, and a reply answering the one
	// block it holds, so a document's comment list answers a reply and the text of the block it
	// names.
	guideComment := decodeBody[model.Comment](t, write("a comment whose head a reference excerpts", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "The guide names the **open ask** the issue page lists."}, http.StatusCreated))
	write("a reply answering the guide comment's block", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "Answering the guide comment's **block**.", "reply_to": guideComment.ID, "reply_to_block": "b1"},
		http.StatusCreated)

	// A reply to the comment the drive's reads name, answering the one block that comment holds,
	// so every read that carries a reply answers a body and the text of the block it names, and
	// the read of one comment is given that reply beside the thread's root, which names no block.
	blockReply := decodeBody[model.Comment](t, write("a reply answering the remark's block", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Answering the remark's **block**.", "reply_to": w.values["comment"], "reply_to_block": "b1",
		}, http.StatusCreated))
	w.values["blockReply"] = blockReply.ID
	// The same for the message the drive's reads name.
	blockReplyMessage := decodeBody[model.Message](t, write("a reply answering the message's block", http.MethodPost,
		"/api/v1/issues/"+issue+"/messages", map[string]any{
			"body": "Answering the message's **block**.", "in_reply_to": w.values["message"], "in_reply_to_block": "b1",
		}, http.StatusCreated))
	w.values["blockReplyMessage"] = blockReplyMessage.ID
	// A comment whose second block starts with a U+FEFF, and a reply answering that block, so the
	// blocks reads and the block a reply answers carry a piece of a body that starts with one
	// (pieceFields): read as the piece it is, the U+FEFF is text and the `_a_` after it no
	// emphasis; read as a whole text, it is the byte order mark the read drops and `_a_` is
	// emphasis. The block is found by its text, so the seed fails here if no block starts so.
	pieceComment := decodeBody[model.Comment](t, write("a comment with a block that starts with a U+FEFF", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A note on **pieces**.\n\n\uFEFF_a_ b"}, http.StatusCreated))
	w.values["pieceComment"] = pieceComment.ID
	pieceBlocks := decodeBody[displaymodel.ItemBlocks](t, write("the blocks of the comment with a U+FEFF block", http.MethodGet,
		"/api/v1/comments/"+pieceComment.ID+"/blocks", nil, http.StatusOK))
	pieceBlock := ""
	for _, block := range pieceBlocks.Blocks {
		if strings.HasPrefix(block.Text, "\uFEFF") {
			pieceBlock = block.ID
		}
	}
	if pieceBlock == "" {
		t.Fatalf("seed: no block of the comment %s starts with a U+FEFF: %+v", pieceComment.ID, pieceBlocks.Blocks)
	}
	pieceReply := decodeBody[model.Comment](t, write("a reply answering the block that starts with a U+FEFF", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Answering the **piece**.", "reply_to": pieceComment.ID, "reply_to_block": pieceBlock,
		}, http.StatusCreated))
	w.values["pieceReply"] = pieceReply.ID

	// The document's own asks, which the document ask reads answer: one with two described
	// options, reworded over them and answered with a text and a chosen label, with a comment in
	// its thread and a reply answering that comment's block; and one declined with a note.
	guideAsk := decodeBody[model.Ask](t, write("an ask on the guide with two described options", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/asks", map[string]any{
			"question": "Does the **guide** say how the drive runs?",
			"options": []map[string]string{
				{"label": "Yes, `it does`", "description": "The guide's *first* section says so."},
				{"label": "No, it does not", "description": "The **second** section is missing."},
			},
		}, http.StatusCreated))
	write("the guide's ask reworded over its described options", http.MethodPatch, "/api/v1/asks/"+guideAsk.ID, map[string]any{
		"question": "Does the **guide** say how the drive runs its rows?",
		"options": []map[string]string{
			{"label": "Yes, `it does`", "description": "The guide's *first* section says so."},
			{"label": "No, it does not", "description": "The **second** section is missing."},
		},
	}, http.StatusOK)
	w.seedStoredTextRewrite(t, guideAsk.ID)
	guideEdited := decodeBody[askRead](t, write("the guide's ask read before it is answered", http.MethodGet,
		"/api/v1/asks/"+guideAsk.ID, nil, http.StatusOK))
	write("the answer the guide's ask carries", http.MethodPost, "/api/v1/asks/"+guideAsk.ID+"/answer", map[string]any{
		"selected": []string{"Yes, `it does`"}, "text": "It says so **plainly**.", "expected_edited_at": guideEdited.Ask.EditedAt,
	}, http.StatusOK)
	guideThread := decodeBody[model.Comment](t, write("a comment in the guide ask's thread", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "A note in the **guide ask's** thread.", "ask_id": guideAsk.ID}, http.StatusCreated))
	write("a reply answering that comment's block", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "Answering the thread note's **block**.", "reply_to": guideThread.ID, "reply_to_block": "b1"},
		http.StatusCreated)
	guideDeclined := decodeBody[model.Ask](t, write("an ask on the guide to decline", http.MethodPost,
		"/api/v1/artifacts/"+w.values["guide"]+"/asks",
		map[string]any{"question": "Shall the **guide** be split?"}, http.StatusCreated))
	write("the decline of the guide's ask, with its note", http.MethodPost, "/api/v1/asks/"+guideDeclined.ID+"/decline",
		map[string]any{"note": "The guide stands as **one** document."}, http.StatusOK)

	// A comment written in the anchored ask's thread, which every read of that ask's thread
	// answers, and a reply of it that answers the comment's block.
	inThread := decodeBody[model.Comment](t, write("a comment in the ask's thread", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A reply in the **ask's** thread.", "ask_id": ask}, http.StatusCreated))
	write("a reply answering that comment's block", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Answering it.", "reply_to": inThread.ID, "reply_to_block": "b1",
	}, http.StatusCreated)

	// A comment in the anchored ask's thread that answers the ask's question, its part b1, and
	// mentions the session. A session's conversation lists read every comment that reaches it and
	// replies to no comment as a conversation's root (agentCommentRootsCTE), an ask's own thread
	// comments among them, so this root answers the text of the block it names.
	write("a comment on the anchored ask's question, mentioning the session", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "On the ask's **question** itself.", "ask_id": ask, "reply_to_block": "b1",
			"mentions": []map[string]any{{"target": "session:" + driveSession}},
		}, http.StatusCreated)

	// The open ask reworded over its described options, so the content that edit replaced holds a
	// question and options with their descriptions, which every read of that ask's history shows.
	// It is the open one: an ask that has been answered is no longer open and is not edited.
	write("the open ask reworded over its described options", http.MethodPatch, "/api/v1/asks/"+described.ID, map[string]any{
		"question": "Which **reading** does the page draw first?",
		"options": []map[string]string{
			{"label": "The stored one", "description": "The tree the *write* stored, read back."},
			{"label": "A fresh one", "description": "A tree read at the `moment` of the read."},
		},
	}, http.StatusOK)
	w.seedStoredTextRewrite(t, described.ID)

	// An ask resolved with a reason, which every read that answers a resolution shows and which
	// the read of one ask names beside the answered one: an ask is answered or resolved, never
	// both.
	resolved := decodeBody[model.Ask](t, write("an ask to resolve", http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Shall the drive **count** the rows twice?"}, http.StatusCreated))
	write("the resolution with its reason", http.MethodPost, "/api/v1/asks/"+resolved.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "The count stands in the **plan** already."}, http.StatusOK)
	w.values["resolvedAsk"] = resolved.ID

	// The person the reads are sent as answers an ask of her own with words, and writes in its
	// thread, which her answer history reads. The ask is hers to be written in again: a write of
	// somebody else's in its thread is the reply of her Inbox row for it (seedFooterBodies).
	hers := decodeBody[model.Ask](t, write("an ask the person answers with words", http.MethodPost,
		"/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which **row** does the page draw first?"}, http.StatusCreated))
	w.values["personsAsk"] = hers.ID
	w.as(t, drivePerson, http.MethodPost, "/api/v1/asks/"+hers.ID+"/answer",
		map[string]any{"text": "The **first** row of the page.", "expected_edited_at": nil}, http.StatusOK)
	w.as(t, drivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "Her **note** in the ask's thread.", "ask_id": hers.ID}, http.StatusCreated)

	// The guide's approval, with the reason its review gave, which every read of that document
	// answers. The references reads that cite the guide answer no approval (noTextOnACitedDocument).
	write("the guide's approval, with its reason", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/reviews",
		map[string]any{"state": "approved", "reason": "The guide reads **well** enough."}, http.StatusCreated)

	// A comment in the open ask's thread and a reply answering its block: the Inbox and every
	// list of open asks with their threads carry them, and an open ask's is the only thread
	// those lists hold.
	openThread := decodeBody[model.Comment](t, write("a comment in the open ask's thread", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A note in the **open ask's** thread.", "ask_id": described.ID}, http.StatusCreated))
	write("a reply answering the open thread's block", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Answering the open thread's **block**.", "reply_to": openThread.ID, "reply_to_block": "b1",
	}, http.StatusCreated)

	// The mentions the reference reads answer: a comment of the issue naming the project's guide,
	// so the issue's references answer a link and a member; a comment of the guide naming the
	// issue, so they answer a row that links in and the graph reads an edge whose excerpt is that
	// comment's head; and a comment naming the spec whole, so the document references read
	// answers a backlink with an excerpt. The issue and its own content are in neither list of
	// its references (refs.Closure, whose `own` leaves them out), so each of the first two
	// crosses from one owner to another.
	guideRef := "dispatch://" + driveProject + "/artifact/" + w.values["guideSlug"]
	write("a comment of the issue naming the project's guide", http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The **guide** at " + guideRef + " says how the drive runs."}, http.StatusCreated)
	write("a comment of the guide naming the issue", http.MethodPost, "/api/v1/artifacts/"+w.values["guide"]+"/comments",
		map[string]any{"body": "The **drive issue** at dispatch://" + issue + " reads every row."}, http.StatusCreated)
	write("a comment naming the spec whole, which the spec's backlinks answer", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The **spec** at dispatch://" + issue + "/spec names the cut."}, http.StatusCreated)

	// A reply to the message the broadcast sent the session, answering the one block that message
	// holds, so the broadcast reads answer a reply with its body and the text of the block it
	// names.
	sent := decodeBody[broadcastRead](t, write("the broadcast read, for the message it sent", http.MethodGet,
		"/api/v1/broadcasts/"+w.values["broadcast"], nil, http.StatusOK))
	if len(sent.Recipients) == 0 {
		t.Fatalf("seed a reply to the broadcast's message: the broadcast reached no session")
	}
	write("a reply to the message the broadcast sent", http.MethodPost, "/api/v1/agents/"+driveSession+"/messages",
		map[string]any{
			"body": "Answering the broadcast's **block**.", "delivery": "btw",
			"in_reply_to": sent.Recipients[0].Message.ID, "in_reply_to_block": "b1",
		}, http.StatusCreated)

	// The spec's requirement at proposed, so the issue's proposed read answers a node and the
	// excerpt an edge at it shows, the requirement's own text.
	write("the spec's requirement at proposed, which the proposed read answers", http.MethodPost,
		statePath(issue, refs.BlockRef("dispatch://"+issue+"/spec", w.values["block"]), "state"),
		map[string]any{"state": "proposed"}, http.StatusOK)

	w.seedFooterBodies(t, write)

	w.seedRelatedQuestions(t, write)
	w.publishPersonWords(t)

	// The node-model kinds, each holding markdown in every text it carries: a lens on the spec with
	// its verdict and a finding, a pre-mortem on it that the lens triggered, so the two stand in one
	// chain, with a risk under it, and the issue's two constraints, a standard with its reference
	// and a measurement with its value and where it was taken. The lens read, the constraints read
	// and the reference targets reads answer them.
	spec := "dispatch://" + issue + "/spec"
	lens := decodeBody[lensInvoked](t, write("a lens on the spec, with its verdict and a finding", http.MethodPost,
		"/api/v1/issues/"+issue+"/lenses", map[string]any{
			"on": spec, "kind": "trade-off", "verdict": "Keep **one** region.",
			"findings": []string{"A second region *doubles* the cost."},
		}, http.StatusCreated))
	premortem := decodeBody[lensInvoked](t, write("a pre-mortem on the spec", http.MethodPost,
		"/api/v1/issues/"+issue+"/lenses", map[string]any{
			"on": spec, "kind": graphstore.LensKindPreMortem, "verdict": "The *migration* is the risk.",
			"triggered_by": lens.Address,
		}, http.StatusCreated))
	risk := decodeBody[riskWritten](t, write("a risk under the pre-mortem", http.MethodPost,
		"/api/v1/issues/"+issue+"/risks", map[string]any{
			"lens": premortem.Address, "heading": "The **migration** locks the table.",
			"early_warning": "Writes *queue*.", "prevention": "Build the index *concurrently*.",
		}, http.StatusCreated))
	standard := decodeBody[constraintRead](t, write("a constraint that is a standard", http.MethodPost,
		"/api/v1/issues/"+issue+"/constraints",
		map[string]any{"standard": "RFC **9110**", "reference": "section *9.2.2*"}, http.StatusCreated))
	write("a constraint that is a measurement", http.MethodPost, "/api/v1/issues/"+issue+"/constraints",
		map[string]any{"measurement": "p99 *write* latency", "value": "**41** ms", "taken_where": "staging, in *one* run"},
		http.StatusCreated)
	w.values["lensRef"] = url.QueryEscape(lens.Address)
	w.values["premortemRef"] = url.QueryEscape(premortem.Address)
	w.values["riskRef"] = url.QueryEscape(risk.Address)
	w.values["constraintRef"] = url.QueryEscape(standard.Address)

	// The priority's description, edited once, so its history holds an act stating one. It cites
	// the lens, so the priorities listings answer the lens among the references the description
	// cites (description_references), a member whose name carries a tree (nameTreeKinds).
	write("the priority's description, edited once to cite the lens", http.MethodPatch, "/api/v1/priorities/"+w.values["priority"],
		map[string]any{"description": "Every read row is driven, and each **tree** read, as " + lens.Address + " decides."}, http.StatusOK)

	// The issue, Inbox and replies reads answer the primary document's gate approval.
	// Review after the rewrites, so its reason belongs to the latest spec version.
	write("the primary document's approval-gate reason", http.MethodPost,
		"/api/v1/artifacts/"+w.values["spec"]+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "Read the **original wording** before approval."},
		http.StatusCreated)
}

// seedStoredTextRewrite applies a person's Rewrite of ask id through the production writer, with
// the model's answer given here rather than asked of a model. The ask's running row holds the
// wording startAskRewrite keeps as the run's original (askWordingRead of the ask under its lock),
// and applyAskRewrite is handed the wording runAskRewrite reads (reviewer.AskSubject), so the edit,
// its original wording and their trees are the ones a Rewrite writes.
func (w *driveWorld) seedStoredTextRewrite(t *testing.T, id string) {
	t.Helper()
	ask, err := w.rig.served.loadAsk(t.Context(), w.raw.Pool, id)
	if err != nil {
		t.Fatalf("load the ask before its seeded rewrite: %v", err)
	}
	person := model.Actor{Kind: "user", ID: "alice"}
	run := askRewriteRun{askID: id, run: uuid.NewString(), person: person}
	original, err := encodeJSON(askWordingRead(ask))
	if err != nil {
		t.Fatal(err)
	}
	askedBy, err := encodeJSON(person)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.raw.Pool.Exec(t.Context(), `
		insert into ask_rewrites (ask_id, run, state, asked_by, original)
		values ($1, $2, 'rewriting', $3, $4)`, id, run.run, askedBy, original); err != nil {
		t.Fatalf("seed the ask's running rewrite: %v", err)
	}
	// Starting a rewrite appends this quiet event before the model answers. Include it in the
	// event logs the route walk reads, with the original wording the real start writer carries.
	tx, err := w.rig.served.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, err = w.rig.served.appendEvent(t.Context(), tx, ownerOf(ask.IssueKey, ask.ArtifactID).event(
		"ask.rewriting", person, model.AskRewriteEventPayload{
			ID: ask.ID, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID,
			Rewrite: model.TextRewrite{
				State: model.RewriteRewriting, By: model.RewriteByPerson,
				At: time.Now().UTC(), Original: askWordingRead(ask),
			},
		}))
	if err != nil {
		t.Fatalf("seed the rewriting event: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the rewriting event: %v", err)
	}
	subject, err := reviewer.AskSubject(t.Context(), w.raw, id)
	if err != nil {
		t.Fatalf("read the ask as a rewrite reads it: %v", err)
	}
	rewritten := subject.Text
	rewritten.Body += " Read the original wording."
	_, refusal, err := w.rig.served.applyAskRewrite(t.Context(), run, subject.Text, rewritten,
		model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: person})
	if err != nil || refusal != "" {
		t.Fatalf("seed the rewritten ask: refusal=%q error=%v", refusal, err)
	}
}

// agentFooter is the footer an agent appends to what it writes: an HTML comment, which a body
// draws as nothing (pmdoc.DisplayBody, bodyRawHTML) and which the latest mode keeps as the node
// it is. It closes the one line of each body below, so every cut of such a body that a read
// answers - a block of it, its first line, an excerpt of it - holds the footer too, and each of
// them is a different tree in the two modes.
const agentFooter = ` <!-- legion: {"session":"s","phase":"p"} -->`

// seedFooterBodies writes a comment, a message, a broadcast, a reply, a kept body, a session
// answer and an Inbox row's reply that end with that footer. Every other text this seed writes
// reads alike in both modes, so these are what hold the reads to the mode: a field read in the
// mode its text is not read in answers a tree the rule above does not match, and fails naming
// itself.
//
// The comment is P's, so her page's rows carry a title that holds the footer (personNode), and it
// is corrected, so the kept body its history and corrections reads answer holds one as well. The
// reply answers the remark's block, the message and the broadcast are read by the lists of each,
// and the comment naming the spec whole makes the spec's backlinks answer an excerpt holding the
// footer (model.ReferencedBy, and the v2 references read's own row). P's note in the thread of
// the ask S asked is delivered to S as a follower of that ask, so S's answers read answers an
// item of kind comment whose text holds the footer; and the note somebody else writes in the
// thread of the ask P answered is the reply of her Inbox row for that ask, an ask row whose
// reply is a comment and not the ask's answer (displaymodel.MyReplyReply).
func (w *driveWorld) seedFooterBodies(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
) {
	t.Helper()
	issue := w.values["issue"]
	signed := decodeBody[model.Comment](t, w.as(t, drivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "P signs a note on the drive." + agentFooter}, http.StatusCreated))
	w.values["footerComment"] = signed.ID
	w.as(t, drivePerson, http.MethodPatch, "/api/v1/comments/"+signed.ID,
		map[string]any{"body": "P signs a corrected note on the drive." + agentFooter}, http.StatusOK)
	write("a reply ending with the agent's footer", http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{
			"body":     "Answering the remark's block, signed." + agentFooter,
			"reply_to": w.values["comment"], "reply_to_block": "b1",
		}, http.StatusCreated)
	write("a message ending with the agent's footer", http.MethodPost, "/api/v1/issues/"+issue+"/messages",
		map[string]any{"body": "A message the agent signs." + agentFooter}, http.StatusCreated)
	w.as(t, drivePerson, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "Report your state, signed." + agentFooter, "delivery": "btw", "session_ids": []string{driveSession},
	}, http.StatusCreated)
	write("a comment naming the spec whole and ending with the agent's footer", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The spec at dispatch://" + issue + "/spec, signed." + agentFooter}, http.StatusCreated)
	w.as(t, drivePerson, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "P writes in the session's ask, signed." + agentFooter, "ask_id": w.values["followedAsk"],
	}, http.StatusCreated)
	write("a note in the thread of the ask P answered, ending with the agent's footer", http.MethodPost,
		"/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A note on her answered ask, signed." + agentFooter, "ask_id": w.values["personsAsk"]},
		http.StatusCreated)
}

// The three ask blocks this seed writes, each a question with two options carrying descriptions
// (`- <label>: <description>`, which docs' optionOfItem reads): the notes' and the guide's are
// answered, so a document's text read answers an ask with an answer and the labels it chose
// (model.TextAsk), and the spec's is left open, so the decisions reads answer it as an open
// question. Each carries the attributes an ask block must declare (docs' parseAskBlockLeniently:
// a block id and an urgency).
const (
	notesWithAnAskBlock = "# Notes\n\nThe second version.\n\n" +
		":::ask{#notes-ask urgency=\"med\" multiple=\"false\"}\n" +
		"Which **note** does the page draw first?\n\n" +
		"- The first: The note its writer wrote *first*.\n" +
		"- The newest: The note written **last**.\n" +
		":::\n"
	guideWithAnAskBlock = "# Guide\n\nHow the drive project works.\n\n" +
		":::ask{#guide-ask urgency=\"med\" multiple=\"false\"}\n" +
		"Which **guide** does a newcomer read first?\n\n" +
		"- This one: The *guide* of this project.\n" +
		"- The index: The **index** of every guide.\n" +
		":::\n"
	specAskBlock = ":::ask{#spec-question urgency=\"med\" multiple=\"false\"}\n" +
		"Which **store** does the drive read its rows from?\n\n" +
		"- The stored one: The tree the *write* stored.\n" +
		"- A fresh one: A tree read at the `moment` of the read.\n" +
		":::"
)

// askBlock is the id of the ask the document's settlement wrote for the block blockID, read
// through the ask list target names and waited for, since the settlement that indexes an ask
// block runs after the version that holds it. Its one bound is the test binary's deadline
// (testwait.UntilPolling), and its failure prints the blocks the asks of that list name.
func (w *driveWorld) askBlock(t *testing.T, target, blockID string) string {
	t.Helper()
	awaitSettledDocuments(t, w.raw)
	id := ""
	testwait.UntilPolling(t, 20*time.Millisecond,
		"the settlement to write the ask of block "+blockID+" (the blocks the asks of "+target+" name)",
		func() ([]string, bool) {
			blocks, found := []string{}, ""
			for _, ask := range decodeBody[[]model.Ask](t, dispatchRequest(t, w.rig.handler, http.MethodGet, target, nil, "alice")) {
				if ask.BlockID == nil {
					continue
				}
				blocks = append(blocks, *ask.BlockID)
				if *ask.BlockID == blockID {
					found = ask.ID
				}
			}
			id = found
			return blocks, found != ""
		})
	return id
}

// seedRelatedQuestions writes the two questions the related reads of this walk find
// (relatedAsked), each on an issue of its own, so that each is the one item of its owner the
// check can offer: one answered with a text and a chosen label, and one resolved with a reason.
// A related item's ask carries its state alone, so neither fills a text of those reads: they
// hold two of the check's three places, and the drive issue holds the third (relatedAsked).
func (w *driveWorld) seedRelatedQuestions(
	t *testing.T,
	write func(what, method, target string, body any, want int) *httptest.ResponseRecorder,
) {
	t.Helper()
	answered := decodeBody[model.Issue](t, write("the issue whose question the related reads answer", http.MethodPost,
		"/api/v1/issues", map[string]any{
			"project": driveProject, "title": "Work the walk asks nothing about",
			"spec": "# Nothing\n\nNothing here is asked about.\n",
		}, http.StatusCreated))
	asked := decodeBody[model.Ask](t, write("the answered question the related reads find", http.MethodPost,
		"/api/v1/issues/"+answered.Key+"/asks", map[string]any{
			"question": "Shall the **ledger** post each row of its page twice?",
			"options": []map[string]string{
				{"label": "Post once", "description": "Each row of the ledger posted **once**."},
				{"label": "Post twice", "description": "Each row of the ledger posted *twice*."},
			},
		}, http.StatusCreated))
	write("the answer that question carries", http.MethodPost, "/api/v1/asks/"+asked.ID+"/answer", map[string]any{
		"selected": []string{"Post once"}, "text": "The ledger posts each row **once**.", "expected_edited_at": nil,
	}, http.StatusOK)

	closed := decodeBody[model.Issue](t, write("the issue whose resolved question the related reads answer", http.MethodPost,
		"/api/v1/issues", map[string]any{
			"project": driveProject, "title": "Tidying up after the fixtures",
			"spec": "# Tidying\n\nA quiet corner of the project.\n",
		}, http.StatusCreated))
	resolved := decodeBody[model.Ask](t, write("the resolved question the related reads find", http.MethodPost,
		"/api/v1/issues/"+closed.Key+"/asks", map[string]any{
			"question": "Which **ledger** does the page draw its rows from?",
		}, http.StatusCreated))
	write("the resolution that question carries", http.MethodPost, "/api/v1/asks/"+resolved.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "The ledger the **plan** names draws them."}, http.StatusOK)
}

// publishPersonWords runs the real outbox over the seeded store until every event that can carry
// a person's words to a session is published, as the session answers fixture runs it
// (answersFixture.publishOutboxThrough): the session answers reads list a person's answer from an
// event whose published_destinations hold the session's topic (sessionanswers' S1 arm), and only
// the publisher writes that column, so without this run those reads hold the messages and the
// mentions a listener delivered and no answer at all. Its wait has one bound, the test binary's
// deadline (testwait.UntilPolling).
func (w *driveWorld) publishPersonWords(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		// The server's relay sends the delivery intents the seeded posts commit, as cmd/dispatch
		// wires Deps.Intents: the outbox publishes no event whose intents no relay sends.
		outbox.New(outbox.Deps{
			Store: w.raw, Publisher: acceptingPublisher{}, Broker: events.NewBroker(),
			Listen: w.raw.Pool.Listener, RoleClaims: unclaimedRoles{}, Sessions: unclaimedRoles{},
			Intents: w.rig.served.background().RelayIntent,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	testwait.UntilPolling(t, 10*time.Millisecond,
		"the outbox to publish every event that can carry a person's words to a session (those still unpublished)",
		func() (int, bool) {
			var unpublished int
			if err := w.raw.Pool.QueryRow(context.Background(), `
				select count(*) from events
				where published_at is null
				  and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
			`).Scan(&unpublished); err != nil {
				t.Fatalf("count the events that can carry a person's words to a session: %v", err)
			}
			return unpublished, unpublished == 0
		})
}
