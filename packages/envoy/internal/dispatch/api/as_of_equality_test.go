// as_of_equality_test.go holds every route that answers as_of (readEntry.AsOf, asOfAnswers) to
// what it answered at that time. One world is written through the routes (seedAsOfWorld), so its
// events are the ones the writers write. Every answers route is read once for each caller, the cut
// is taken from the database's clock after those reads, the world is written again after the cut
// (writeAfterTheCut), and every route is read again with as_of at the cut. The second answer must
// be the first one, but for the exceptions the plan's decisions 5, 12 and 14 and the Verification
// document's negative control name (asOfComparison): the fields the answer names absent, the
// posts deleted after the cut, which read as deleted, the document removed after the cut, which is
// absent, and the clocks of a window, which count from the cut. A search route's two bodies are not
// held equal (asOfSearchRoutes says why), only the rest of the comparison.
//
// The rows are one per route of kind answers (asOfEqualityRows), and
// TestEveryAnswersRouteHasAnEqualityRow holds them to the routes' declarations (routeDecl.Read),
// so a /api/v1 route that joins the kind later fails there until it has a row here. The rows of
// the /api/v2 routes that answer at a cut are read the same
// way, and each answer of theirs at the cut is held to dispatch-openapi-v2.json too, each member
// it leaves out optional there, and to the /api/v1 answer the same caller is given at the same cut
// by the /api/v1 read it answers for (asOfRead.v1): each member the /api/v2 answer carries from
// it (asOfRow.carriedBy) is the member the /api/v1 answer gives.
package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// asOfProject is the world's project, and asOfOtherProject the second one, whose issue blocks
	// the world's child.
	asOfProject      = "ASOF"
	asOfOtherProject = "ASOG"
	// asOfListenerSession is the session the fake Envoy listener holds live: the world's targeted
	// messages are delivered to it, and it replies. Its answers (GET
	// /api/v1/agents/{session_id}/answers) are the targeted messages the listener took for it.
	asOfListenerSession = "asof-listener"
	// asOfExternalRef is the GitHub issue the parent links at the cut, and the child after it.
	asOfExternalRef = "example/widgets#7"
	asOfExternalURL = "https://github.com/example/widgets/issues/7"
	// asOfKeptPriority is the priority the parent advances at the cut and stops advancing after
	// it; asOfAddedPriority is the one it starts to advance after the cut.
	asOfKeptPriority  = "asof-keep-the-record"
	asOfAddedPriority = "asof-answer-the-past"
	// asOfSearchWord is a word the world's text holds at the cut. asOfTwoWordQuery is two words
	// that no item holds together at the cut, the first held at the cut and the second only by
	// text written after it.
	// asOfEditedMessageWord is a word only the text the edited message had at the cut holds: its
	// first body and its body after the cut hold others. asOfBlockAskWord is a word only the
	// blocker's typed ask holds (asOfBlockAsk): its question, and the blocker's spec that holds it.
	asOfSearchWord        = "lighthouse"
	asOfTwoWordQuery      = "lighthouse marmalade"
	asOfEditedMessageWord = "plover"
	asOfBlockAskWord      = "sextant"
	// asOfResolvedQuestionWord is a word only the question of the ask answered and then resolved
	// before the cut holds (asOfWorld.resolved), and asOfResolvedAnswerWord a word only its answer
	// holds, which the text a search hit's snippet is cut from (askSearchTextOf) holds no more
	// once the ask is resolved.
	asOfResolvedQuestionWord = "osprey"
	asOfResolvedAnswerWord   = "albatross"
	// asOfOtherPerson is the second person among the callers (asOfRig.callers), the other one
	// newTestServer seeds beside brokerTestPerson, and asOfOtherSession the session their machine
	// login's token acts for. The comment brokerTestPerson keeps to herself (asOfWorld.hidden) is
	// hidden from them.
	asOfOtherPerson  = "bob"
	asOfOtherSession = "ses_f6e5d4c3b2a1"
)

// asOfBlockAsk is the typed ask the blocker's spec holds, a question block of the document (an ask
// its document's settlement opens), whose block a search hit links while the block is a node of the
// reference graph.
const asOfBlockAsk = ":::ask{#bearing urgency=\"med\" multiple=\"false\"}\nWhich " + asOfBlockAskWord + " takes the bearing?\n:::\n"

// asOfAgentSession is the session that asks the world's questions and requests its approval, the
// one sessionActor names, and whose conversation holds the agent upload.
var asOfAgentSession = sessionActor()["id"].(string)

// asOfWorld is what seedAsOfWorld wrote: the keys and ids the rows read, and the posts deleted
// after the cut, each with a word only its own body holds.
type asOfWorld struct {
	parent, child, other string
	// The artifacts: the parent's spec, an issue document with versions, the Verification
	// document, the empty document removed after the cut and the project document, and the
	// slugs the rows read them by; and the blocker's spec, which holds its typed ask
	// (asOfBlockAsk) and changes after the cut.
	spec, notes, verification, removed, handbook, otherSpec string
	notesSlug, handbookSlug, uploadSlug                     string
	threadRoot, longComment                                 string
	delivered, editedMessage                                string
	approval                                                string
	// since is the start of the answers row's own window: a time before the world, within the
	// week the route reads back.
	since string
	// deleted is each post its author deletes after the cut, by id, with the word only its body
	// holds.
	deleted map[string]string
	// What writeAfterTheCut writes to: the asks it answers and closes, and the posts it deletes.
	openQuestion, handbookAsk, deletedComment, deletedMessage string
	// resolved is the ask answered and then resolved before the cut (seedAnsweredThenResolved).
	resolved string
	// hidden is the comment brokerTestPerson keeps to herself (seedHiddenComment): the world's
	// search word matches it at the cut, and its node is reserved for her, its author.
	hidden string
	// restored is the question answered before the cut whose wording a write with no event gives
	// back after it (restoreWordingAfterTheCut), so no record gives its wording at the cut.
	restored string
}

// asOfWrite sends one write of the world as login, by the test identity's header, and fails the
// test unless it is answered 2xx.
func asOfWrite(t *testing.T, handler http.Handler, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, method, target, body, login)
	if response.Code/100 != 2 {
		t.Fatalf("%s %s as %s: status=%d body=%s", method, target, login, response.Code, response.Body.String())
	}
	return response
}

// asOfSessionWrite is asOfWrite as the world's agent session, under the shared agent token with
// the session named in the body.
func asOfSessionWrite(t *testing.T, handler http.Handler, method, target string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = sessionActor()
	response := sessionRequest(t, handler, method, target, body)
	if response.Code/100 != 2 {
		t.Fatalf("%s %s as the agent session: status=%d body=%s", method, target, response.Code, response.Body.String())
	}
	return response
}

// asOfIssue creates an issue and answers its key and its spec's id.
func asOfIssue(t *testing.T, handler http.Handler, body map[string]any) model.Issue {
	t.Helper()
	body["force"] = true
	return decodeBody[model.Issue](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues", body, "alice"))
}

// asOfUpload writes a document of owner (an issue's or a project's path) with content, a first
// version for a new name and the next version for a name it holds, which names the token of the
// version it replaces, as every upload that replaces a document must (uploadBaseNamed).
func asOfUpload(t *testing.T, handler http.Handler, owner, name, content string) model.Artifact {
	t.Helper()
	body := map[string]any{"name": name}
	if content != "" {
		body["content"] = content
	}
	if base := uploadBaseNamed(t, handler, owner+"/artifacts", name); base != nil {
		body["precondition"] = base
	}
	return decodeBody[uploadedArtifact](t, asOfWrite(t, handler, http.MethodPost, owner+"/artifacts", body, "alice")).Artifact
}

// seedAsOfWorld writes the world the rows read at the cut, through the routes: two projects whose
// default assignees a settings event names, issues with a parent and a child, labels, a claim, a
// blocked_by link, an advance and an external link, the child's blocker in the other project with
// a typed ask in its spec (asOfBlockAsk); a comment thread with a reply, a comment
// edited before the cut, a comment longer than 32,000 UTF-16 units and one deleted after the cut;
// an issue message delivered to a live session that replies, one edited before the cut and again
// after it, and one deleted after the cut whose reply froze a preview of it; a question answered
// and one left open and snoozed, and an approval request answered with a reply and handed back;
// the spec with two versions, an issue document with two versions, a Verification document with
// a check and a result, and an empty document removed after the cut; a project document with a
// comment and an ask; and an agent upload. The answers row's since and the snooze's end are taken
// from the database's clock, which stamps the world's writes and ends a snooze.
func seedAsOfWorld(t *testing.T, handler http.Handler, database *store.Store) *asOfWorld {
	t.Helper()
	w := &asOfWorld{deleted: map[string]string{}, since: databaseClock(t, database).Add(-time.Hour).Format(time.RFC3339)}

	for key, name := range map[string]string{asOfProject: "The as-of world", asOfOtherProject: "The other project"} {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": name}, "alice")
	}
	asOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+asOfProject+"/default-assignee", map[string]any{"assignee": "alice"}, "alice")
	asOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+asOfOtherProject+"/default-assignee", map[string]any{"assignee": "bob"}, "alice")
	publishGatedSteps(t, handler, asOfProject, []string{model.GatedStepCriteria, model.GatedStepSpec})
	asOfWrite(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": asOfKeptPriority, "title": "Keep the record"}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": asOfAddedPriority, "title": "Answer the past"}, "alice")
	blocker := asOfIssue(t, handler, map[string]any{
		"project": asOfOtherProject, "title": "The other project's blocker", "spec": "The blocker's spec.\n\n" + asOfBlockAsk,
	})
	w.other, w.otherSpec = blocker.Key, blocker.PrimaryArtifactID
	parent := asOfIssue(t, handler, map[string]any{
		"project": asOfProject, "title": "Read the past as it was", "labels": []string{"history"},
		"spec": "# Spec\n\nThe parent's spec, as first written.\n", "advances": []string{asOfKeptPriority},
	})
	w.parent, w.spec = parent.Key, parent.PrimaryArtifactID
	w.child = asOfIssue(t, handler, map[string]any{
		"project": asOfProject, "title": "A child that waits on the blocker", "parent": w.parent,
		"blocked_by": []string{w.other}, "labels": []string{"child"},
	}).Key
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.parent,
		map[string]any{"external_links": []map[string]string{{"url": asOfExternalURL}}}, "alice")
	asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.child+"/claim", map[string]any{})

	// The spec's second version, and an issue document with two.
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "The spec's second paragraph.\n"}},
		"summary": "The second version of the spec",
	}, "alice")
	notes := asOfUpload(t, handler, "/api/v1/issues/"+w.parent, "notes.md", "# Notes\n\nThe notes as first written.\n")
	asOfUpload(t, handler, "/api/v1/issues/"+w.parent, "notes.md", "# Notes\n\nThe notes as written again before the cut.\n")
	w.notes, w.notesSlug = notes.ID, notes.Slug
	w.verification = asOfUpload(t, handler, "/api/v1/issues/"+w.parent, "verification.md", twoChecks).ID
	recordedResult := recordResult(t, handler, w.parent, resultBody("k1", "pass", headCommit, map[string]any{
		"surface": "cli", "run": "go test ./...", "observed": "ok",
	}))
	if recordedResult.Code != http.StatusCreated {
		t.Fatalf("record the check's result: status=%d body=%s", recordedResult.Code, recordedResult.Body.String())
	}
	w.removed = asOfUpload(t, handler, "/api/v1/issues/"+w.parent, "Scratch", "").ID

	// The parent's comments: a thread with a reply, an edit, a long body and a deleted one.
	w.threadRoot = decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "The " + asOfSearchWord + " keeps its first log."}, "alice")).ID
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "Bob answers the first log.", "reply_to": w.threadRoot}, "bob")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+w.threadRoot,
		map[string]any{"body": "The " + asOfSearchWord + " keeps its first log, corrected before the cut."}, "alice")
	paragraph := strings.Repeat("ledger ", 3000)
	w.longComment = decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "A long comment.\n\n" + paragraph + "\n\n" + paragraph}, "alice")).ID
	w.deletedComment = decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "A note its author withdraws later: zebrafinch."}, "alice")).ID
	w.deleted[w.deletedComment] = "zebrafinch"

	// The parent's messages: one delivered to a live session that replies, one edited before the
	// cut, and one deleted after the cut that a reply quoted first.
	delivered := decodeBody[model.Message](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/messages", map[string]any{
		"body": "Please check the past reads.", "target": "session:" + asOfListenerSession, "delivery": "btw",
	}, "alice"))
	if len(delivered.Deliveries) != 1 || delivered.Deliveries[0].State != "sent" {
		t.Fatalf("the targeted message's deliveries = %+v, want one sent attempt", delivered.Deliveries)
	}
	w.delivered = delivered.ID
	if reply := bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+w.delivered+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": asOfListenerSession}, "attempt": 1, "body": "Checked: the past reads hold.",
	}); reply.Code != http.StatusCreated {
		t.Fatalf("the session's reply: status=%d body=%s", reply.Code, reply.Body.String())
	}
	w.editedMessage = decodeBody[model.Message](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/messages",
		map[string]any{"body": "The draft as first written: a sandpiper."}, "alice")).ID
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+w.editedMessage,
		map[string]any{"body": "The draft as edited before the cut: a " + asOfEditedMessageWord + "."}, "alice")
	w.deletedMessage = decodeBody[model.Message](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/messages",
		map[string]any{"body": "A message its author withdraws later: kingfisher."}, "alice")).ID
	w.deleted[w.deletedMessage] = "kingfisher"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/messages",
		map[string]any{"body": "Bob quotes it before it goes.", "in_reply_to": w.deletedMessage}, "bob")

	// The asks: a question answered, one left open and snoozed, and an approval request the person
	// replies to and the session hands back.
	options := []map[string]string{{"label": "Yes"}, {"label": "No"}}
	w.restored = decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/asks",
		map[string]any{"question": "Read the issue first?", "options": options})).ID
	asOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.restored+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice")
	w.openQuestion = decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/asks",
		map[string]any{"question": "Which cut do the reads test against?"})).ID
	asOfWrite(t, handler, http.MethodPut, "/api/v1/me/asks/"+w.openQuestion+"/snooze",
		map[string]any{"snoozed_until": databaseClock(t, database).Add(48 * time.Hour).Format(time.RFC3339)}, "alice")
	summary := map[string]any{"summary": "Reads the past as it was."}
	requested := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/approval-requests", maps.Clone(summary)))
	w.approval = requested.Ask.ID
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "Say which cut the reads answer.", "ask_id": w.approval}, "alice")
	asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/approval-requests", maps.Clone(summary))

	// The project document, its comment and its ask, and the agent upload.
	handbook := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/projects/"+asOfProject+"/artifacts", map[string]string{
		"name": "handbook.md", "content": "# Handbook\n\nThe " + asOfSearchWord + " handbook.\n",
	}, "alice")).Artifact
	w.handbook, w.handbookSlug = handbook.ID, handbook.Slug
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.handbook+"/comments",
		map[string]any{"body": "The handbook's first remark."}, "alice")
	w.handbookAsk = decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.handbook+"/asks",
		map[string]any{"question": "Does the handbook name the cut?"})).ID
	upload := multipartRequest(t, handler, "/api/v1/agents/"+asOfAgentSession+"/artifacts", map[string]string{"name": "brief.txt"},
		"brief.txt", "text/plain", []byte("The brief as first sent."), "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload the agent's brief: status=%d body=%s", upload.Code, upload.Body.String())
	}
	w.uploadSlug = decodeBody[uploadedArtifact](t, upload).Artifact.Slug
	return w
}

// seedHiddenComment writes the comment brokerTestPerson keeps to herself (asOfWorld.hidden): a
// comment of hers on the parent that holds the world's search word, written through the route,
// whose node is then reserved for her, as a later release's author-private write marks one. The
// store's writers take no comment reserved for its author (graphstore.ErrVisibilityNotAdmitted),
// so the move of the comment's node to visibility author, with that attribute stated beside it,
// is seeded straight into the store as such a write would store it
// (graphseedtest.SeedAuthorOnly), as TestAPersonPageDecidesAndListsInOneSnapshot reserves one.
// Written through the route, the comment has the event the keyword table's fill reads, so a
// search at the cut matches it as a search at the present does. Reserved, it is seen by its
// author alone: the read-only token that holds person names her and sees it, and the one that
// names asOfOtherPerson does not.
//
// It is a comment, and no block of a document, because a keyword search answers a comment as a
// hit of its own, and binds the visibility predicate over it: the search's kinds
// (searchKindsCTE, refs.VisibleEnd) at the present and at the cut, and each post kind's boundary
// at the cut (searchAsOfBoundedPosts, refs.VisibleKind). So the comment is in an answer whole or
// not at all. A block reserved for its author in a document every caller may see would change
// only which block the document's hit names (searchPageAndTailReading).
func (w *asOfWorld) seedHiddenComment(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	w.hidden = decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "The " + asOfSearchWord + " notes its author keeps to herself."}, brokerTestPerson)).ID
	reserveForItsAuthor(t, database, graphstore.KindComment, w.hidden)
}

// reserveForItsAuthor uses the graph store's writer to give a node author-only visibility.
// No route writes that visibility yet, so the read tests set it through graphstore.Write.
func reserveForItsAuthor(t *testing.T, database *store.Store, kind, id string) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		node, found, err := graphstore.ReadAnyNode(ctx, tx, kind, id)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("the store holds no node of it")
		}
		return graphseedtest.SeedAuthorOnly(ctx, tx, node)
	}); err != nil {
		t.Fatalf("reserve the %s %s for its author: %v", kind, id, err)
	}
}

// attachComponents gives the child an explicit component attachment, of a component of the
// world's project, through the route. Only a sync from GitHub writes a component model, so the
// test writes the project's itself, as TestAComponentAttachmentChangedAfterTheCutReadsAsItStoodThen
// writes one. The present component model splits such an attachment's members and keeps no
// history of them (reason M), so each read of the child at a cut leaves them out and names them.
func (w *asOfWorld) attachComponents(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('` + asOfProject + `', 1, 'example/architecture', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (901, '` + asOfProject + `', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
			values ('` + asOfProject + `', 'platform', 'The platform', '', null, 901, 1)`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("write the world's component model: %v", err)
		}
	}
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.child,
		map[string]any{"components": map[string]any{"mode": "explicit", "ids": []string{"platform"}}}, "alice")
}

// restoreWordingAfterTheCut writes, after the cut, the answered question's row
// (asOfWorld.restored) as the restore of a decided ask's wording writes one (docs'
// decidedWordingRestore): its wording changed, and no event appended, so the present row's
// wording is not that of the ask's newest state event at the cut and no record dates the change
// (asof.AsksWordingUnknownStatement). No route of this release rewrites a decided ask's wording,
// so the test writes the row itself, as seedHiddenComment writes the graph store. It changes
// whether the ask takes several options and its urgency, which no trigger on asks reads, so no
// other table moves with it.
func (w *asOfWorld) restoreWordingAfterTheCut(t *testing.T, database *store.Store) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `update asks
		set multiple = not multiple, urgency = case when urgency = 'high' then 'low' else 'high' end
		where id = $1 and state = 'answered'`, w.restored)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give the answered question %s a wording no event records: %s %v", w.restored, tag, err)
	}
}

// seedAnsweredThenResolved writes the ask answered and then resolved before the cut
// (asOfWorld.resolved): the agent session's question on the parent, whose question alone holds
// asOfResolvedQuestionWord, answered through the route in words that alone hold
// asOfResolvedAnswerWord, then resolved as a process of the release before resolves it, which no
// route of this build writes for an answered ask: the parent's log gains that process's
// ask.resolved, the answer's payload resolved with no answer (appendAskEventAsAnEarlierRelease),
// and the resolution is stated on the ask's node and its row as the decisions step's catch-up
// states it (asks.Recorded, settleAskAsTheCatchUp). A resolution writes no version of the ask into
// the keyword table (textversions' unchangingTypes), so at the cut the table holds the answer's
// version of the ask, its answer's words among it. A search at the cut finds the ask there by its
// question, and must show it as the present does: a snippet that holds no word of its answer.
func (w *asOfWorld) seedAnsweredThenResolved(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	w.resolved = decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/asks", map[string]any{
		"question": "Does the " + asOfResolvedQuestionWord + " survey go first?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})).ID
	asOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.resolved+"/answer",
		map[string]any{"selected": []string{"Yes"}, "text": "Yes, with the " + asOfResolvedAnswerWord + " count beside it."}, "alice")

	var answered []byte
	if err := database.Pool.QueryRow(t.Context(), `
		select payload from events where type = 'ask.answered' and payload->>'id' = $1 order by id desc limit 1
	`, w.resolved).Scan(&answered); err != nil {
		t.Fatalf("read the answer's payload of the ask %s: %v", w.resolved, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(answered))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		t.Fatalf("decode the answer's payload of the ask %s: %v", w.resolved, err)
	}
	resolution := model.AskResolution{Kind: "resolved", Reason: "Settled by the release before.",
		Actor: model.Actor{Kind: "user", ID: "alice"}, At: databaseClock(t, database)}
	payload["state"], payload["answer"], payload["resolution"] = asks.StateResolved, nil, resolution
	appendAskEventAsAnEarlierRelease(t, database, w.parent, "ask.resolved", payload)
	change := asks.Recorded(asks.StateResolved, nil, &resolution)
	change.Who, change.At, change.Event = resolution.Actor, resolution.At, graphstore.NoEvent
	settleAskAsTheCatchUp(t, database, w.resolved, change)
}

// writeAfterTheCut makes every later write of the check t-routes' run text and the two the plan
// adds: edits, new comments, messages, asks and answers, a closed ask, an issue status change, a
// new document version, a new check result, a document removed, a comment and an issue message
// deleted by their author, the issue message edited before the cut edited again, text that
// matches the search queries, an advance asserted and one retracted, a project's default assignee
// moved, and a version of the blocker's spec, whose typed ask a search hit links while its
// document's newest version is the one the graph indexed (searchAsksAtTheCut).
func (w *asOfWorld) writeAfterTheCut(t *testing.T, handler http.Handler) {
	t.Helper()
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+w.threadRoot,
		map[string]any{"body": "The " + asOfSearchWord + " keeps its log, corrected after the cut."}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+w.longComment, map[string]any{"body": "The long comment, cut short after the cut."}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "A " + asOfTwoWordQuery + " note written after the cut."}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "Bob adds to the thread after the cut.", "reply_to": w.threadRoot}, "bob")
	asOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+w.deletedComment, nil, "alice")

	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/messages",
		map[string]any{"body": "A message written after the cut."}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/messages", map[string]any{
		"body": "Please check the reads again after the cut.", "target": "session:" + asOfListenerSession, "delivery": "btw",
	}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/messages",
		map[string]any{"body": "Bob follows the checked reads up after the cut.", "in_reply_to": w.delivered}, "bob")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+w.editedMessage, map[string]any{"body": "The draft as edited after the cut: a ptarmigan."}, "alice")
	asOfWrite(t, handler, http.MethodDelete, "/api/v1/messages/"+w.deletedMessage, nil, "alice")

	later := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/asks", map[string]any{
		"question": "Is an ask made after the cut seen at it?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})).ID
	asOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+later+"/answer", map[string]any{"selected": []string{"No"}}, "alice")
	asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.openQuestion+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Settled after the cut."})
	asOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.approval+"/answer", map[string]any{"selected": []string{"Approve"}}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.handbookAsk+"/answer", map[string]any{"text": "It does now."}, "alice")

	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.child, map[string]any{"status": "in_progress"}, "alice")
	// A move between two unfinished statuses advances no rank revision, so the child's priority
	// changes after the cut too: the child's rank_revision differs at the cut and now, and a read at
	// the cut must answer the one it held then (deliveryRankIssueRevisionsShadow).
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.child, map[string]any{"priority": 2}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.parent, map[string]any{"title": "Read the past as it was, retitled after the cut"}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.parent, map[string]any{"advances": []string{asOfKeptPriority, asOfAddedPriority}}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.parent, map[string]any{"advances": []string{asOfAddedPriority}}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.parent, map[string]any{"external_links": []map[string]string{}}, "alice")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.child,
		map[string]any{"external_links": []map[string]string{{"url": asOfExternalURL}}}, "alice")
	asOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+asOfProject+"/default-assignee", map[string]any{"assignee": "bob"}, "alice")
	publishGatedSteps(t, handler, asOfProject, []string{model.GatedStepSpec})

	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A paragraph the spec gained after the cut.\n"}},
		"summary": "The spec after the cut",
	}, "alice")
	asOfUpload(t, handler, "/api/v1/issues/"+w.parent, "notes.md", "# Notes\n\nThe notes as written after the cut.\n")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.handbook+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "The handbook after the cut.\n"}},
		"summary": "The handbook after the cut",
	}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.otherSpec+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "The blocker's spec after the cut.\n"}},
		"summary": "The blocker's spec after the cut",
	}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.handbook+"/comments", map[string]any{"body": "A remark after the cut."}, "alice")
	if again := multipartRequest(t, handler, "/api/v1/agents/"+asOfAgentSession+"/artifacts", map[string]string{"name": "brief.txt"},
		"brief.txt", "text/plain", []byte("The brief as sent again after the cut."), "alice"); again.Code != http.StatusCreated {
		t.Fatalf("upload the agent's brief again: status=%d body=%s", again.Code, again.Body.String())
	}
	if recorded := recordResult(t, handler, w.parent, resultBody("k1", "fail", newHeadCommit, map[string]any{"failed": 1})); recorded.Code != http.StatusCreated {
		t.Fatalf("record a result after the cut: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	if removed := removeDocument(t, handler, w.removed); removed.Code != http.StatusNoContent {
		t.Fatalf("remove the empty document: status=%d body=%s", removed.Code, removed.Body.String())
	}
}

// asOfRead is one request of a row: its target, path and query; whether it names the document
// removed after the cut, which answers 404 as of the cut; whether it names what the world holds
// only after the cut, which answers 404 at the cut and so as of it; whether it is a search whose
// query matches the comment reserved for its author (asOfWorld.hidden) at the cut, which must
// show that comment to its author and hide it from asOfOtherPerson (hiddenShown); whether it is a
// search whose query matches the question of the ask answered and then resolved before the cut
// (asOfWorld.resolved), which must show that ask with a snippet that holds no word of its answer
// (resolvedAnswerShown); and, on a row of a /api/v2 route, v1, the target of the /api/v1 read
// it answers for, whose answer at the same cut each member the read carries (asOfRow.carriedBy)
// is held to. carried, where it is set, is the members the read carries in place of its row's: a
// /api/v2 route that answers for two /api/v1 reads of two shapes carries each one's members from
// its own answer. absent, on a read that seeds a case a cut leaves a member out of, is the
// members its answer at the cut must leave out and name in Dispatch-As-Of-Absent, as
// asof.AbsentFields writes them (absentUnnamed), so the read cannot pass because its world held
// no such case.
type asOfRead struct {
	target   string
	removed  bool
	missing  bool
	hidden   bool
	resolved bool
	v1       string
	absent   []string
	carried  map[string]string
}

// asOfRow is one route of kind answers and the reads the harness makes of it. window, where it
// is set, holds the members of the answer that count from the time of the read: it checks them
// against the cut in the as_of answer and takes them out of both answers before they are
// compared. carried, on a row of a /api/v2 route, maps each member its answer carries from the
// answer of its /api/v1 read (asOfRead.v1), by its pointer into the /api/v2 answer, to that
// member's pointer into the /api/v1 answer, * standing for each element of an array in both and
// the elements of the two pointers' arrays paired in order (carriedProblems).
type asOfRow struct {
	route   string
	reads   func(w *asOfWorld) []asOfRead
	window  func(cut asof.Cut, then, asOf any) []string
	carried map[string]string
}

// carriedBy is the members read, a read of the row, carries from the answer of its /api/v1 read:
// the read's own where it sets them, else the row's.
func (row asOfRow) carriedBy(read asOfRead) map[string]string {
	if read.carried != nil {
		return read.carried
	}
	return row.carried
}

// asOfOne is a row's one read of target.
func asOfOne(target func(w *asOfWorld) string) func(w *asOfWorld) []asOfRead {
	return func(w *asOfWorld) []asOfRead { return []asOfRead{{target: target(w)}} }
}

// asOfBeside is a /api/v2 row's reads, each of the pairs of targets: the /api/v2 target, and the
// target of the /api/v1 read it answers for (asOfRead.v1).
func asOfBeside(targets func(w *asOfWorld) [][2]string) func(w *asOfWorld) []asOfRead {
	return func(w *asOfWorld) []asOfRead {
		var reads []asOfRead
		for _, pair := range targets(w) {
			reads = append(reads, asOfRead{target: pair[0], v1: pair[1]})
		}
		return reads
	}
}

// The members of a /api/v2 answer carried from a /api/v1 answer (asOfRow.carried): the /api/v2
// list whose items are the /api/v1 answer's array (asOfCarriedItems), the /api/v2 answer that is
// the /api/v1 answer (asOfCarriedWhole), and a post's corrections, the /api/v1 history's entries
// the items, with their own ids beside them, which no /api/v1 entry names (asOfCarriedCorrections).
var (
	asOfCarriedItems       = map[string]string{"/items": ""}
	asOfCarriedWhole       = map[string]string{"": ""}
	asOfCarriedCorrections = map[string]string{
		"/deleted_at": "/deleted_at", "/deleted_by": "/deleted_by",
		"/items/*/body": "/entries/*/body", "/items/*/edited_by": "/entries/*/edited_by", "/items/*/edited_at": "/entries/*/edited_at",
	}
)

// asOfCarriedPost is the members a /api/v2 read of a post of kind (comment, message) carries from
// the /api/v1 read: the post's own members, at the top of the /api/v2 answer and under kind in
// the /api/v1 answer, and its replies beside them in both.
func asOfCarriedPost(kind string) map[string]string {
	return map[string]string{"": "/" + kind, "/replies": "/replies"}
}

// asOfAskMembers are the members of an ask that a /api/v2 row of asks carries from an ask row of
// the /api/v1 read it answers for: the ask's own members as both versions shape it (shapedAsk),
// which a /api/v2 row holds beside the members only it holds (its ref, its issue and document,
// its priority and the one its issue resolves to, and what include= adds).
var asOfAskMembers = []string{
	"id", "issue_key", "artifact_id", "block_id", "anchor_artifact", "block_artifact", "author", "kind",
	"question", "question_tree", "options", "multiple", "urgency", "anchor", "anchor_block", "anchor_block_error",
	"state", "answer", "resolution", "opened_event_id", "created_at", "referenced_by_count", "revision", "edited_at",
	"approval", "approval_artifact", "asked_of", "asked_of_by", "asked_of_at", "waiting_on", "waiting_on_person",
}

// asOfCarry puts into carried each of members, at v2 in the /api/v2 answer, carried from the same
// member at v1 in the /api/v1 answer, and answers carried.
func asOfCarry(carried map[string]string, v2, v1 string, members ...string) map[string]string {
	for _, member := range members {
		carried[v2+"/"+member] = v1 + "/" + member
	}
	return carried
}

// asOfCarriedAsks is the members a /api/v2 read of asks carries from its /api/v1 read: of each ask
// at v2 in the /api/v2 answer, its own members (asOfAskMembers) and more, the members both rows
// hold beside them, each from the ask at v1 in the /api/v1 answer.
func asOfCarriedAsks(v2, v1 string, more ...string) map[string]string {
	return asOfCarry(map[string]string{}, v2, v1, slices.Concat(asOfAskMembers, more)...)
}

// asOfCarriedAskThread is what GET /api/v2/asks/{id}?include=thread carries from GET
// /api/v1/asks/{id}: the ask's own members, at the top of the /api/v2 answer and under ask in the
// /api/v1 one, and its thread's, under thread in the /api/v2 answer and at the top of the /api/v1
// one.
var asOfCarriedAskThread = asOfCarry(asOfCarriedAsks("", "/ask"), "/thread", "",
	"replies", "edits", "answers", "followers", "claimant", "route", "route_status", "route_holder", "route_status_reason")

// asOfCarriedOpenAsks is what GET /api/v2/asks carries from GET /api/v1/asks/open: its as_of and
// its counts, and of each ask the members an open ask holds as a /api/v2 row holds them. Its ref
// is the dashboard's path of the ask, and its age_seconds and human_replied members of its own. Its
// last_reply writes the time of the reply as PostgreSQL wrote it (+00:00), where a /api/v2 row
// writes the same time in UTC (Z), so the Inbox's read carries the last reply instead.
var asOfCarriedOpenAsks = asOfCarry(
	map[string]string{"/as_of": "/as_of", "/count": "/count", "/waiting_on_human": "/waiting_on_human", "/waiting_on_agent": "/waiting_on_agent"},
	"/items/*", "/asks/*",
	"id", "question", "kind", "urgency", "created_at", "priority", "resolved_priority", "priority_from", "waiting_on", "waiting_on_person")

// asOfArtifactMembers are the members of an artifact that a /api/v2 row of artifacts carries from
// the artifact the /api/v1 read answers: its own members as both versions shape them, which a
// /api/v2 row holds beside the facts of its newest version and its count of versions, in place of
// the versions themselves (artifactV2), and what include= adds.
var asOfArtifactMembers = []string{
	"id", "issue_key", "project", "session_id", "ref_key", "slug", "name", "kind", "primary", "role", "created_by", "created_at", "approval",
}

// asOfCarriedArtifacts is the members a /api/v2 read of artifacts carries from its /api/v1 read:
// of each artifact at v2 in the /api/v2 answer, its own members (asOfArtifactMembers), each from
// the artifact at v1 in the /api/v1 answer.
func asOfCarriedArtifacts(v2, v1 string) map[string]string {
	return asOfCarry(map[string]string{}, v2, v1, asOfArtifactMembers...)
}

// asOfCarriedText is what GET /api/v2/artifacts/{id} carries from GET /api/v1/artifacts/{id}/text
// with include=text: the text's members, at the top of both answers, its asks among them, and its
// blocks with include=text,blocks, as ?blocks=true answers them. asOfCarriedBlocks is what
// include=blocks alone carries from ?blocks=true: the blocks.
var (
	asOfCarriedText = map[string]string{
		"/markdown": "/markdown", "/token": "/token", "/version": "/version", "/unsettled": "/unsettled", "/asks": "/asks", "/blocks": "/blocks",
	}
	asOfCarriedBlocks = map[string]string{"/blocks": "/blocks"}
)

// asOfIssueMembers are the members of an issue that GET /api/v2/issues/{key} carries from GET
// /api/v1/issues/{key}: the issue's own (model.Issue), its component attachment among them, which
// /api/v2 shapes with the same members (componentsV2). asOfIssueIncludes are the members include=
// adds to it that a read at a cut answers: include=legion is refused at a cut.
var (
	asOfIssueMembers = []string{
		"key", "project", "number", "title", "status", "priority", "resolved_priority", "priority_from", "rank", "labels",
		"parent", "blocked_by", "advances", "advances_revision", "assignee", "claim", "components", "external_links", "route",
		"repo", "resolved_repo", "created_by", "created_at", "updated_at", "closed_at", "primary_artifact_id",
		"verification_artifact_id", "plan_artifact_id", "decisions_artifact_id", "last_seq",
	}
	asOfIssueIncludes = []string{"blocks", "comment_count", "open_asks", "children", "progress", "design_gates", "reach", "referenced_by_count"}
)

// asOfCarriedIssue is what GET /api/v2/issues/{key} with include= naming include carries from GET
// /api/v1/issues/{key}: the issue's own members (asOfIssueMembers), its documents' own members
// (asOfArtifactMembers), and each member include names, at the top of both answers but for two:
// reach, whose members /api/v1 answers at its top, and open_asks, of each ask the members an ask
// row holds (asOfCarriedAsks) and its newest reply.
func asOfCarriedIssue(include ...string) map[string]string {
	carried := asOfCarry(asOfCarriedArtifacts("/artifacts/*", "/artifacts/*"), "", "", asOfIssueMembers...)
	for _, member := range include {
		switch member {
		case "reach":
			asOfCarry(carried, "/reach", "", "route_status", "route_holder", "route_status_reason", "holder_state", "last_seen", "takeable_at")
		case "open_asks":
			maps.Copy(carried, asOfCarriedAsks("/open_asks/*", "/open_asks/*", "last_reply"))
		default:
			carried["/"+member] = "/" + member
		}
	}
	return carried
}

// The members of the other /api/v2 answers of this file carried from their /api/v1 reads: a page
// of issues, whose items are the issues of GET /api/v1/issues's page and whose total is its total
// (asOfCarriedIssuePage); an issue's checks, the items of the one and the checks of the other,
// beside the issue and its Verification document (asOfCarriedChecks); and a search's hits, the
// items of GET /api/v2/search-results and the results of GET /api/v1/search/results, each hit
// with the members of a hit in both, beside its counts and its reading of the query
// (asOfCarriedSearch).
var (
	asOfCarriedIssuePage = map[string]string{"/items": "/issues", "/total": "/total"}
	asOfCarriedChecks    = map[string]string{"/items": "/checks", "/issue": "/issue", "/verification_artifact_id": "/verification_artifact_id"}
	asOfCarriedSearch    = map[string]string{"/items": "/results", "/total": "/total", "/reachable": "/reachable", "/query": "/query"}
)

// asOfSearchReads is a search route's five reads: a query the world's text matched at the cut,
// the comment reserved for its author among it (asOfWorld.hidden); two words that matched nothing
// together at the cut; a word only the edited message's text at the cut holds, which the fill
// reads from its edit (message.edited); a word only the blocker's typed ask holds
// (asOfBlockAskWord), whose hit links the ask's block, in a document that changed after the cut,
// so the answer at the cut leaves its href out (searchAsksAtTheCut); and a word only the question
// of the ask answered and then resolved before the cut holds (asOfWorld.resolved), whose keyword
// table version at the cut, the answer's, holds its answer's words. On a /api/v2 route, v1 is the
// path of the /api/v1 search each read answers for (asOfRead.v1), sent the same query, and the
// hits are the page's items, where they are the results of a /api/v1 search.
func asOfSearchReads(path, v1 string) func(w *asOfWorld) []asOfRead {
	hits := "/results"
	if v1 != "" {
		hits = "/items"
	}
	return func(*asOfWorld) []asOfRead {
		reads := []asOfRead{
			{target: url.Values{"q": {asOfSearchWord}, "keywords_only": {"true"}}.Encode(), hidden: true},
			{target: url.Values{"q": {asOfTwoWordQuery}, "keywords_only": {"true"}}.Encode()},
			{target: url.Values{"q": {asOfEditedMessageWord}, "keywords_only": {"true"}}.Encode()},
			{target: url.Values{"q": {asOfBlockAskWord}, "keywords_only": {"true"}}.Encode(), absent: []string{hits + "/*/href"}},
			{target: url.Values{"q": {asOfResolvedQuestionWord}, "keywords_only": {"true"}}.Encode(), resolved: true},
		}
		for index, read := range reads {
			reads[index].target = path + "?" + read.target
			if v1 != "" {
				reads[index].v1 = v1 + "?" + read.target
			}
		}
		return reads
	}
}

// asOfEqualityRows is one row per route of kind answers, each with the request's path and query:
// each /api/v1 route, and then each /api/v2 route whose handler reads at the cut, read beside the
// /api/v1 read it answers for. A /api/v2 row's reads seed each case a cut leaves a member out of
// that its answer can hold: a post edited after the cut, whose body is the one the records give,
// a post deleted after the cut, which reads as deleted with its body left out and named, an ask
// whose wording a write with no event gave back after the cut (asOfWorld.restored), whose wording
// is left out and named, a document's blocks, whose tokens, embedding states and anchored
// counts no version records and which are left out and named, an issue whose component
// attachment is explicit (attachComponents), whose members are left out and named, and a search
// hit of an ask whose block's document changed after the cut (asOfBlockAsk), whose href is left
// out and named.
var asOfEqualityRows = []asOfRow{
	{route: "GET /api/v1/issues/{key}", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent })},
	{route: "GET /api/v1/issues", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/issues?project=" + asOfProject })},
	{route: "GET /api/v1/issues/resolve", reads: asOfOne(func(*asOfWorld) string {
		return "/api/v1/issues/resolve?" + url.Values{"ref": {asOfExternalRef}}.Encode()
	})},
	{route: "GET /api/v1/issues/{key}/events", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/events" })},
	{route: "GET /api/v1/artifacts/{id}/events", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/artifacts/" + w.handbook + "/events" })},
	{route: "GET /api/v1/events/log", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/events/log?after=0" })},
	{route: "GET /api/v1/issues/{key}/comments", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/comments" })},
	{route: "GET /api/v1/artifacts/{id}/comments", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/artifacts/" + w.handbook + "/comments" })},
	{route: "GET /api/v1/comments/{id}", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/comments/" + w.threadRoot })},
	{route: "GET /api/v1/issues/{key}/messages", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/messages" })},
	{route: "GET /api/v1/comments/{id}/history", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/comments/" + w.threadRoot + "/history" })},
	{route: "GET /api/v1/messages/{id}/history", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/messages/" + w.editedMessage + "/history" })},
	{route: "GET /api/v1/issues/{key}/messages/{id}", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/issues/" + w.parent + "/messages/" + w.editedMessage
	})},
	{route: "GET /api/v1/messages/{id}", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/messages/" + w.delivered })},
	{route: "GET /api/v1/issues/{key}/asks", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/issues/" + w.parent + "/asks?state=all&thread=1"
	})},
	{route: "GET /api/v1/artifacts/{id}/asks", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/artifacts/" + w.handbook + "/asks?state=all" })},
	{route: "GET /api/v1/asks/{id}", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/asks/" + w.approval })},
	{route: "GET /api/v1/issues/{key}/artifacts", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/artifacts" })},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/issues/" + w.parent + "/artifacts/" + w.notesSlug
	})},
	{route: "GET /api/v1/projects/{key}/artifacts", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/projects/" + asOfProject + "/artifacts" })},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/projects/" + asOfProject + "/artifacts/" + w.handbookSlug
	})},
	{route: "GET /api/v1/agents/{session_id}/artifacts/{slug}", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/agents/" + asOfAgentSession + "/artifacts/" + w.uploadSlug
	})},
	{route: "GET /api/v1/artifacts/{id}", reads: func(w *asOfWorld) []asOfRead {
		return []asOfRead{{target: "/api/v1/artifacts/" + w.notes}, {target: "/api/v1/artifacts/" + w.removed, removed: true}}
	}},
	{route: "GET /api/v1/artifacts/{id}/text", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/artifacts/" + w.spec + "/text?blocks=true" })},
	{route: "GET /api/v1/artifacts/{id}/versions/{number}", reads: func(w *asOfWorld) []asOfRead {
		return []asOfRead{{target: "/api/v1/artifacts/" + w.notes + "/versions/2"}, {target: "/api/v1/artifacts/" + w.notes + "/versions/3", missing: true}}
	}},
	{route: "GET /api/v1/issues/{key}/artifacts/{slug}/blocks", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/issues/" + w.parent + "/artifacts/" + w.notesSlug + "/blocks"
	})},
	{route: "GET /api/v1/projects/{key}/artifacts/{slug}/blocks", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/projects/" + asOfProject + "/artifacts/" + w.handbookSlug + "/blocks"
	})},
	{route: "GET /api/v1/issues/{key}/results", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent + "/results" })},
	{route: "GET /api/v1/search", reads: asOfSearchReads("/api/v1/search", "")},
	{route: "GET /api/v1/search/results", reads: asOfSearchReads("/api/v1/search/results", "")},
	{route: "GET /api/v1/agents/{session_id}/answers", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/agents/" + asOfListenerSession + "/answers?" + url.Values{"since": {w.since}}.Encode()
	})},
	{route: "GET /api/v1/asks/open", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/asks/open?project=" + asOfProject }), window: openAsksWindow},
	{route: "GET /api/v1/inbox", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/inbox?assignee=me" })},

	{route: "GET /api/v2/issues/{key}/comments", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/issues/" + w.parent + "/comments", "/api/v1/issues/" + w.parent + "/comments"}}
	}), carried: asOfCarriedItems},
	{route: "GET /api/v2/artifacts/{id}/comments", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/artifacts/" + w.handbook + "/comments", "/api/v1/artifacts/" + w.handbook + "/comments"}}
	}), carried: asOfCarriedItems},
	{route: "GET /api/v2/comments/{id}", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{
			{"/api/v2/comments/" + w.threadRoot, "/api/v1/comments/" + w.threadRoot},
			{"/api/v2/comments/" + w.longComment, "/api/v1/comments/" + w.longComment},
			{"/api/v2/comments/" + w.deletedComment, "/api/v1/comments/" + w.deletedComment},
		}
	}), carried: asOfCarriedPost("comment")},
	{route: "GET /api/v2/comments/{id}/corrections", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/comments/" + w.threadRoot + "/corrections", "/api/v1/comments/" + w.threadRoot + "/history"}}
	}), carried: asOfCarriedCorrections},
	{route: "GET /api/v2/issues/{key}/messages", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/issues/" + w.parent + "/messages", "/api/v1/issues/" + w.parent + "/messages"}}
	}), carried: map[string]string{"/items/*": "/*/message", "/items/*/replies": "/*/replies"}},
	{route: "GET /api/v2/messages/{id}", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{
			{"/api/v2/messages/" + w.delivered, "/api/v1/messages/" + w.delivered},
			{"/api/v2/messages/" + w.editedMessage, "/api/v1/issues/" + w.parent + "/messages/" + w.editedMessage},
			{"/api/v2/messages/" + w.deletedMessage, "/api/v1/messages/" + w.deletedMessage},
		}
	}), carried: asOfCarriedPost("message")},
	{route: "GET /api/v2/messages/{id}/corrections", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/messages/" + w.editedMessage + "/corrections", "/api/v1/messages/" + w.editedMessage + "/history"}}
	}), carried: asOfCarriedCorrections},
	{route: "GET /api/v2/issues/{key}/events", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/issues/" + w.parent + "/events", "/api/v1/issues/" + w.parent + "/events"}}
	}), carried: asOfCarriedItems},
	{route: "GET /api/v2/artifacts/{id}/events", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/artifacts/" + w.handbook + "/events", "/api/v1/artifacts/" + w.handbook + "/events"}}
	}), carried: asOfCarriedItems},
	{route: "GET /api/v2/events", reads: asOfBeside(func(*asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/events?after=0", "/api/v1/events/log?after=0"}}
	}), carried: asOfCarriedItems},
	{route: "GET /api/v2/artifacts/{id}/versions/{number}", reads: func(w *asOfWorld) []asOfRead {
		return []asOfRead{
			{target: "/api/v2/artifacts/" + w.notes + "/versions/2", v1: "/api/v1/artifacts/" + w.notes + "/versions/2"},
			{target: "/api/v2/artifacts/" + w.notes + "/versions/3", v1: "/api/v1/artifacts/" + w.notes + "/versions/3", missing: true},
		}
	}, carried: asOfCarriedWhole},
	{route: "GET /api/v2/asks", reads: func(*asOfWorld) []asOfRead {
		return []asOfRead{
			{target: "/api/v2/asks?waiting_on=me&include=thread", v1: "/api/v1/inbox?assignee=me",
				carried: asOfCarriedAsks("/items/*", "/*", "priority", "resolved_priority", "priority_from", "last_reply", "thread")},
			{target: "/api/v2/asks?project=" + asOfProject + "&sort=created_at", v1: "/api/v1/asks/open?project=" + asOfProject,
				carried: asOfCarriedOpenAsks},
			{target: "/api/v2/asks?" + url.Values{"author_session": {asOfAgentSession}, "sort": {"created_at"}}.Encode(),
				v1: "/api/v1/asks/open?" + url.Values{"author_session": {asOfAgentSession}}.Encode(), carried: asOfCarriedOpenAsks},
		}
	}, window: openAsksWindow},
	{route: "GET /api/v2/asks/{id}", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{
			{"/api/v2/asks/" + w.approval + "?include=thread", "/api/v1/asks/" + w.approval},
			{"/api/v2/asks/" + w.restored + "?include=thread", "/api/v1/asks/" + w.restored},
		}
	}), carried: asOfCarriedAskThread},
	{route: "GET /api/v2/issues/{key}/asks", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/issues/" + w.parent + "/asks?state=all&include=thread", "/api/v1/issues/" + w.parent + "/asks?state=all&thread=1"}}
	}), carried: asOfCarriedAsks("/items/*", "/*", "last_reply", "thread")},
	{route: "GET /api/v2/artifacts/{id}/asks", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{"/api/v2/artifacts/" + w.handbook + "/asks?state=all", "/api/v1/artifacts/" + w.handbook + "/asks?state=all"}}
	}), carried: asOfCarriedAsks("/items/*", "/*")},
	{route: "GET /api/v2/agents/{session_id}/answers", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{
			"/api/v2/agents/" + asOfListenerSession + "/answers?" + url.Values{"from": {w.since}}.Encode(),
			"/api/v1/agents/" + asOfListenerSession + "/answers?" + url.Values{"since": {w.since}}.Encode(),
		}}
	}), carried: map[string]string{"/session_id": "/session_id", "/from": "/since", "/items": "/items", "/total": "/total"}},
	{route: "GET /api/v2/artifacts/{id}", reads: func(w *asOfWorld) []asOfRead {
		spec := "/api/v2/artifacts/" + w.spec
		return []asOfRead{
			{target: "/api/v2/artifacts/" + w.notes, v1: "/api/v1/artifacts/" + w.notes},
			{target: "/api/v2/artifacts/" + w.removed, removed: true, v1: "/api/v1/artifacts/" + w.removed},
			{target: spec + "?include=text", v1: "/api/v1/artifacts/" + w.spec + "/text", carried: asOfCarriedText},
			{target: spec + "?include=blocks", v1: "/api/v1/artifacts/" + w.spec + "/text?blocks=true", carried: asOfCarriedBlocks},
			{target: spec + "?include=text,blocks", v1: "/api/v1/artifacts/" + w.spec + "/text?blocks=true", carried: asOfCarriedText},
		}
	}, carried: asOfCarriedArtifacts("", "")},
	{route: "GET /api/v2/issues/{key}/artifacts", reads: func(w *asOfWorld) []asOfRead {
		list, v1 := "/api/v2/issues/"+w.parent+"/artifacts", "/api/v1/issues/"+w.parent+"/artifacts"
		return []asOfRead{
			{target: list, v1: v1, carried: asOfCarriedArtifacts("/items/*", "/*")},
			{target: list + "?" + url.Values{"slug": {w.notesSlug}}.Encode(), v1: v1 + "/" + w.notesSlug, carried: asOfCarriedArtifacts("/items/0", "")},
			{target: list + "?" + url.Values{"slug": {w.notesSlug}, "include": {"blocks"}}.Encode(), v1: v1 + "/" + w.notesSlug + "/blocks",
				carried: map[string]string{"/items/0/blocks": ""}},
		}
	}},
	{route: "GET /api/v2/projects/{key}/artifacts", reads: func(w *asOfWorld) []asOfRead {
		list, v1 := "/api/v2/projects/"+asOfProject+"/artifacts", "/api/v1/projects/"+asOfProject+"/artifacts"
		return []asOfRead{
			{target: list, v1: v1, carried: asOfCarriedArtifacts("/items/*", "/*")},
			{target: list + "?issue=none", v1: v1 + "?unlinked=true", carried: asOfCarriedArtifacts("/items/*", "/*")},
			{target: list + "?" + url.Values{"issue": {"none"}, "slug": {w.handbookSlug}}.Encode(), v1: v1 + "/" + w.handbookSlug,
				carried: asOfCarriedArtifacts("/items/0", "")},
			{target: list + "?" + url.Values{"issue": {"none"}, "slug": {w.handbookSlug}, "include": {"blocks"}}.Encode(), v1: v1 + "/" + w.handbookSlug + "/blocks",
				carried: map[string]string{"/items/0/blocks": ""}},
		}
	}},
	{route: "GET /api/v2/agents/{session_id}/artifacts", reads: asOfBeside(func(w *asOfWorld) [][2]string {
		return [][2]string{{
			"/api/v2/agents/" + asOfAgentSession + "/artifacts?" + url.Values{"slug": {w.uploadSlug}}.Encode(),
			"/api/v1/agents/" + asOfAgentSession + "/artifacts/" + w.uploadSlug,
		}}
	}), carried: asOfCarriedArtifacts("/items/0", "")},
	{route: "GET /api/v2/issues/{key}", reads: func(w *asOfWorld) []asOfRead {
		return []asOfRead{
			{target: "/api/v2/issues/" + w.parent + "?include=" + strings.Join(asOfIssueIncludes, ","), v1: "/api/v1/issues/" + w.parent,
				carried: asOfCarriedIssue(asOfIssueIncludes...), absent: []string{"/design_gates", "/referenced_by_count"}},
			{target: "/api/v2/issues/" + w.child + "?include=reach", v1: "/api/v1/issues/" + w.child, carried: asOfCarriedIssue("reach"),
				absent: []string{"/components/ids", "/components/unknown", "/reach/holder_state", "/reach/last_seen", "/reach/takeable_at"}},
		}
	}},
	{route: "GET /api/v2/issues", reads: func(*asOfWorld) []asOfRead {
		listing := func(filters url.Values) (string, string) {
			filters.Set("project", asOfProject)
			filters.Set("limit", "50")
			return "/api/v2/issues?" + filters.Encode(), "/api/v1/issues?" + filters.Encode()
		}
		every, everyV1 := listing(url.Values{})
		advancing, advancingV1 := listing(url.Values{"advances": {asOfKeptPriority}})
		return []asOfRead{
			{target: every, v1: everyV1, carried: asOfCarriedIssuePage, absent: []string{"/items/*/components/ids", "/items/*/components/unknown"}},
			{target: advancing, v1: advancingV1, carried: asOfCarriedIssuePage},
			{target: "/api/v2/issues?" + url.Values{"ref": {asOfExternalRef}}.Encode(),
				v1: "/api/v1/issues/resolve?" + url.Values{"ref": {asOfExternalRef}}.Encode(), carried: map[string]string{"/items/0/key": "/key"}},
		}
	}},
	{route: "GET /api/v2/issues/{key}/checks", reads: func(w *asOfWorld) []asOfRead {
		return []asOfRead{{target: "/api/v2/issues/" + w.parent + "/checks", v1: "/api/v1/issues/" + w.parent + "/results", absent: []string{
			"/items/*/version", "/items/*/sha256", "/items/*/compared_with", "/items/*/compared_nothing", "/items/*/pass_stands",
			"/items/*/results/*/commit_stands",
		}}}
	}, carried: asOfCarriedChecks},
	{route: "GET /api/v2/search-results", reads: asOfSearchReads("/api/v2/search-results", "/api/v1/search/results"), carried: asOfCarriedSearch},
}

// asOfReader is one credential the rows are read with: what a failure calls it, the token the
// stub broker answers for, whether its credential holds the person scope, and the person it
// names, empty for a credential that names none.
type asOfReader struct {
	name   string
	token  string
	person bool
	login  string
}

// asOfRig is the server under test with the broker that answers its callers' tokens, the key
// that proves them, and, on the harness's own rig (newAsOfRig), the statements each as_of read
// sends (markedStatements: every statement of a request whose context the harness marked,
// countedRead).
type asOfRig struct {
	*brokerTokenRig
	key        *brokerCaller
	statements *markedStatements
}

// newAsOfListener is the Envoy listener the world's targeted message reaches: it holds one live
// session, asOfListenerSession, and takes every send to it.
func newAsOfListener(t *testing.T) string {
	t.Helper()
	const sessions = `[{"session_id":"` + asOfListenerSession + `","title":"reader","capabilities":["aside","btw","steer"]}]`
	var mu sync.Mutex
	sent := 0
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+asOfListenerSession:
			writeSessionRecord(t, w, sessions, asOfListenerSession)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			mu.Lock()
			sent++
			envelope := sent
			mu.Unlock()
			_, _ = fmt.Fprintf(w, `{"event_id":"asof-envelope-%d","recipient":%q}`, envelope, asOfListenerSession)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

// newAsOfRig is the package's broker-token rig on a traced store (newAsOfRigOn), whose tracer
// records the statements of each read the harness marks.
func newAsOfRig(t *testing.T) *asOfRig {
	t.Helper()
	return newAsOfRigLoggingTo(t, nil)
}

// newAsOfRigLoggingTo is newAsOfRig on a server that writes its lines to logger
// (testServerOptions.logger; nil is the default logger), for a test that reads them.
func newAsOfRigLoggingTo(t *testing.T, logger *slog.Logger) *asOfRig {
	t.Helper()
	statements := &markedStatements{}
	rig := newAsOfRigOnLoggingTo(t, storetest.TracedStore(t, storetest.Open(t), statements), logger)
	rig.statements = statements
	return rig
}

// newAsOfRigOn is the package's broker-token rig on database, with the test hooks in (the harness
// settles every document before it reads) and the listener above. It sets database's
// TextVersionsReachMargin to asOfReachMargin before it builds the server, which reads it.
func newAsOfRigOn(t *testing.T, database *store.Store) *asOfRig {
	t.Helper()
	return newAsOfRigOnLoggingTo(t, database, nil)
}

// newAsOfRigOnLoggingTo is newAsOfRigOn on a server that writes its lines to logger
// (testServerOptions.logger; nil is the default logger).
func newAsOfRigOnLoggingTo(t *testing.T, database *store.Store, logger *slog.Logger) *asOfRig {
	t.Helper()
	database.TextVersionsReachMargin = asOfReachMargin
	listener := newAsOfListener(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		store:     database,
		envoyURL:  listener,
		testHooks: true,
		logger:    logger,
	})
	return &asOfRig{brokerTokenRig: rig, key: newBrokerCaller(t)}
}

// callers are the four credentials every row is read with, each said to the stub broker: a
// read-only token, INFRA-4619's read entry's token (readOnlyToken); a read-only token that holds
// person, the token narrowed from a machine login's (ciphertokentest.NarrowedAnswers), here
// alice's (brokerTestPerson), who wrote the comment the world reserves for its author
// (asOfWorld.hidden); the same token of a second person's machine login, asOfOtherPerson's, from
// whom INFRA-1149's visibility hides that comment; and a caller the read filter at this head
// holds, a session token that names a service and no person, so the person scope refuses it on
// each person route. Each is held to be the credential it is said to be, the person it names
// included, so a row cannot pass for want of one.
func (r *asOfRig) callers(t *testing.T) []asOfReader {
	t.Helper()
	expires := time.Now().Add(time.Hour).Unix()
	person := ciphertokentest.NarrowedAnswers(t, r.key.jkt, brokerTestSession, expires)["machine-login"]
	person.Person = brokerTestPerson
	other := ciphertokentest.NarrowedAnswers(t, r.key.jkt, asOfOtherSession, expires)["machine-login"]
	other.Person = asOfOtherPerson
	answers := []struct {
		caller   asOfReader
		answer   ciphertoken.Introspection
		readOnly bool
	}{
		{asOfReader{name: "a read-only token", token: "asof-read-only"}, readOnlyToken(r.key.jkt), true},
		{asOfReader{name: "a read-only token that holds person", token: "asof-read-only-person", person: true, login: brokerTestPerson}, person, true},
		{asOfReader{name: "a token without person", token: "asof-no-person"}, serviceOnlyToken(r.key.jkt), false},
		{asOfReader{name: "a read-only token that holds person and names " + asOfOtherPerson, token: "asof-read-only-other-person",
			person: true, login: asOfOtherPerson}, other, true},
	}
	callers := make([]asOfReader, 0, len(answers))
	for _, said := range answers {
		r.broker.Says(said.caller.token, said.answer)
		actor, _, err := r.served.brokerTokenActor(r.key.presenting(t, http.MethodGet, "/api/v1/whoami", said.caller.token, nil))
		if err != nil || actor.Credential == nil || actor.Credential.ReadOnly != said.readOnly ||
			actor.Credential.Holds(model.ScopePerson) != said.caller.person || deref(actor.Owner) != said.caller.login || !actor.Credential.Cut.IsZero() {
			t.Fatalf("%s: Dispatch's actor is %+v (%v), want a credential read-only %t, holding person %t, naming the person %q, with no cut",
				said.caller.name, actor, err, said.readOnly, said.caller.person, said.caller.login)
		}
		callers = append(callers, said.caller)
	}
	return callers
}

// cutCaller is a read-only token that holds person and carries cut, said to the stub broker: the
// token narrowed from a machine login's trade with a cut (ciphertokentest.NarrowedAnswers,
// machine-login-with-a-cut), cut at cut and here alice's, so it is alice's read-only token that
// holds person among callers but for its cut (cutTokenAnswer). Dispatch's credential of it is held
// to be read-only, to hold person and to carry cut (sayCutToken).
func (r *asOfRig) cutCaller(t *testing.T, cut asof.Cut) asOfReader {
	t.Helper()
	caller := asOfReader{name: "a read-only token that holds person, cut at the cut", token: "asof-cut", person: true, login: brokerTestPerson}
	sayCutToken(t, r.brokerTokenRig, r.key, caller.token, cut)
	return caller
}

// read sends target as caller, with a fresh proof, and keeps the answer. A counted read's
// statements are the ones markedStatements records.
func (r *asOfRig) read(t *testing.T, caller asOfReader, target string, counted bool) asOfAnswer {
	t.Helper()
	request := r.key.presenting(t, http.MethodGet, target, caller.token, nil)
	if counted {
		request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
	}
	response := r.serve(request)
	return asOfAnswer{status: response.Code, header: response.Header().Clone(), body: bytes.Clone(response.Body.Bytes())}
}

// settle finishes everything the writes so far left running before a read: the documents'
// settlements (the quiesce hook), the server's detached work and the term statistics' refresh
// (awaitBackgroundWrites), and the event horizon, at or below which every event is final.
func (r *asOfRig) settle(t *testing.T) {
	t.Helper()
	asOfWrite(t, r.handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
	awaitBackgroundWrites(t, r.served)
	safeHorizon(t, r.served)
}

// cut is the database's clock_timestamp() as a cut.
func (r *asOfRig) cut(t *testing.T) asof.Cut {
	t.Helper()
	return databaseCut(t, r.database)
}

// databaseCut is the cut at the database's clock_timestamp(), rounded down to the microsecond as
// the gate rounds an as_of (asof.CutAt).
func databaseCut(t *testing.T, database *store.Store) asof.Cut {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return asof.CutAt(now)
}

// databaseClock is the database's clock_timestamp(), read once, rounded down to the microsecond as
// a cut is (databaseCut).
func databaseClock(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	return databaseCut(t, database).Time()
}

// awaitDatabasePast waits until the database's clock_timestamp() is past at, so every write that
// starts once it returns is stamped later than at: a write the test sends after a cut is stamped
// after the cut.
func awaitDatabasePast(t *testing.T, database *store.Store, at time.Time) {
	t.Helper()
	testwait.Until(t, "the database's clock to pass "+at.Format(time.RFC3339Nano)+" (the clock it read)", func() (time.Time, bool) {
		var clock time.Time
		var past bool
		if err := database.Pool.QueryRow(t.Context(), `select clock, clock > $1 from clock_timestamp() as database_clock(clock)`, at).Scan(&clock, &past); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return clock, past
	})
}

// awaitGoClockPast waits until Go's clock is past at, so reader, a read that takes its now from
// Go's clock, takes a now later than at once it returns. Its failure names reader.
func awaitGoClockPast(t *testing.T, reader string, at time.Time) {
	t.Helper()
	testwait.Until(t, "Go's clock, which "+reader+" takes its now from, to pass "+at.Format(time.RFC3339Nano)+" (the clock it read)", func() (time.Time, bool) {
		now := time.Now()
		return now, now.After(at)
	})
}

// withAsOf is target with as_of set to cut.
func withAsOf(t *testing.T, target string, cut asof.Cut) string {
	t.Helper()
	return withAsOfValue(t, target, cut.String())
}

// withAsOfValue is target with as_of set to value as it is written, a time or not.
func withAsOfValue(t *testing.T, target, value string) string {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse %s: %v", target, err)
	}
	query := parsed.Query()
	query.Set(asOfParameter, value)
	parsed.RawQuery = query.Encode()
	return parsed.RequestURI()
}

// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen is the check t-routes: each route of
// kind answers, read with as_of at the cut, answers exactly what it answered at the cut, and
// nothing written after it, for each of four callers. Every read at the cut is made first, once
// the world has settled and the event horizon has reached it; the cut is the database's clock
// after the last of them; once that clock has passed the cut (awaitDatabasePast) the world is
// written again; and once that has settled, and the keyword table's fill has read every event
// past the cut (fillTextVersionsPast), each route is read with as_of at the cut. The as_of read
// is held to the read at the cut by asOfComparison, and every statement it sends is held to the
// writes a read may make: the DPoP proof's replay row, a personal token's last_used_at and the
// caches Dispatch rebuilds.
//
// Each route is then read once more, with no as_of, by a fifth caller: a read-only token whose
// cut is the harness's cut and that is otherwise alice's read-only token that holds person
// (asOfRig.cutCaller). Its answer is held to that token's read at the cut, as an as_of read is.
//
// Each read at the cut must reach the row's own route (the mux names its pattern) and be served:
// 200 for a caller its scopes admit, 403 OAUTH_SCOPE_REQUIRED for a caller without person on a
// person route, which the as_of read must then be refused alike, and 404 for a read of what only
// the writes after the cut made. And the writes after the cut must change what each row reads at
// the present, for one caller at least, so no row passes because nothing it reads moved.
//
// Each answer of a /api/v2 row at the cut, the as_of read's and the cut token's, is held to the
// committed /api/v2 document beside that (v2AtTheCutProblems): it holds to the schema the document
// declares for the route's 200, the document declares each member the answer names absent and
// requires none of them, and each member the read carries from the /api/v1 read it answers for
// (asOfRow.carriedBy) is the member the same caller's /api/v1 answer at the same cut gives
// (carriedProblems). A read that seeds a case a cut leaves a member out of names that member in
// Dispatch-As-Of-Absent in each answer at the cut, the as_of read's and the cut token's
// (asOfRead.absent, absentUnnamed).
//
// Before the cut, the world gains a comment of alice's that its search word matches and whose
// node is reserved for her (seedHiddenComment), so INFRA-1149's visibility hides it from one of
// the callers, bob's (asOfOtherPerson). Each search read whose query matches it (asOfRead.hidden)
// must show it to alice's caller and not to bob's, at the cut and as of it (hiddenShown), so a
// search row cannot pass because the comment matched nothing or because no caller had it hidden.
// The child gains an explicit component attachment (attachComponents), whose members each read of
// the child at a cut leaves out and names. After the cut, an answered question's wording is given
// back with no event, as the restore of a decided ask's wording gives it back
// (restoreWordingAfterTheCut), so no record gives that ask's wording at the cut, and each read of
// it leaves the wording out and names it.
//
// Before the cut, the world also gains an ask answered and then resolved
// (seedAnsweredThenResolved), whose answer's words the keyword table's version of it at the cut
// holds. Each search read whose query matches its question (asOfRead.resolved) must show that ask
// with a snippet that holds no word of its answer, at the cut and as of it (resolvedAnswerShown),
// so the row cannot pass because the ask matched nothing.
func TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T) {
	t.Parallel()
	rig := newAsOfRig(t)
	world := seedAsOfWorld(t, rig.handler, rig.database)
	world.seedHiddenComment(t, rig.handler, rig.database)
	world.attachComponents(t, rig.handler, rig.database)
	world.seedAnsweredThenResolved(t, rig.handler, rig.database)
	callers := rig.callers(t)
	author := slices.IndexFunc(callers, func(caller asOfReader) bool { return caller.login == brokerTestPerson })
	if author < 0 || !slices.ContainsFunc(callers, func(caller asOfReader) bool { return caller.login == asOfOtherPerson }) {
		t.Fatalf("the callers name no %s or no %s, so the comment %s keeps to herself is shown to none of them or hidden from none, and the cut token's reads have no read at the cut to be held to",
			brokerTestPerson, asOfOtherPerson, brokerTestPerson)
	}
	mux, ok := rig.handler.(*http.ServeMux)
	if !ok {
		t.Fatalf("the rig's handler is %T, want the *http.ServeMux register mounted", rig.handler)
	}
	contract := newTourContract(t)
	rig.settle(t)

	type readKey struct{ row, read, caller int }
	then := map[readKey]asOfAnswer{}
	for rowIndex, row := range asOfEqualityRows {
		for readIndex, read := range row.reads(world) {
			if _, pattern := mux.Handler(httptest.NewRequest(http.MethodGet, read.target, nil)); pattern != row.route {
				t.Fatalf("%s: the read %s reaches %q, not the row's route", row.route, read.target, pattern)
			}
			for callerIndex, caller := range callers {
				answer := rig.read(t, caller, read.target, false)
				if problem := servedAtTheCut(row.route, read, caller, answer); problem != "" {
					t.Fatalf("%s as %s, %s: %s", row.route, caller.name, read.target, problem)
				}
				if problem := world.hiddenShown(read, caller, answer); problem != "" {
					t.Fatalf("%s as %s, %s: at the cut, %s", row.route, caller.name, read.target, problem)
				}
				if problem := world.resolvedAnswerShown(read, answer); problem != "" {
					t.Fatalf("%s as %s, %s: at the cut, %s", row.route, caller.name, read.target, problem)
				}
				then[readKey{rowIndex, readIndex, callerIndex}] = answer
			}
		}
	}
	cut := rig.cut(t)
	awaitDatabasePast(t, rig.database, cut.Time())
	world.writeAfterTheCut(t, rig.handler)
	world.restoreWordingAfterTheCut(t, rig.database)
	rig.settle(t)
	fillTextVersionsPast(t, rig.database, cut)
	// Every read at the cut below must run more than a second after the cut so openAsksWindow
	// fails an age_seconds counted from statement_timestamp() rather than from the cut;
	// asOfReachMargin (50 ms) no longer gives that second.
	awaitDatabasePast(t, rig.database, cut.Time().Add(time.Second))
	cutCaller := rig.cutCaller(t, cut)
	t.Logf("the cut is %s; %d rows, %d callers and the token cut at the cut; the comment %s reserved for %s",
		cut, len(asOfEqualityRows), len(callers), world.hidden, brokerTestPerson)

	for rowIndex, row := range asOfEqualityRows {
		t.Run(row.route, func(t *testing.T) {
			moved := false
			for readIndex, read := range row.reads(world) {
				for callerIndex, caller := range callers {
					atTheCut := then[readKey{rowIndex, readIndex, callerIndex}]
					moved = moved || movedSinceTheCut(atTheCut, rig.read(t, caller, read.target, false))
					rig.statements.take()
					answer := rig.read(t, caller, withAsOf(t, read.target, cut), true)
					comparison := asOfComparison{route: row.route, cut: cut, world: world, window: row.window, removed: read.removed}
					problems := comparison.problems(atTheCut, answer)
					problems = append(problems, asOfReadWrites(rig.statements.take())...)
					problems = append(problems, absentUnnamed(read, answer)...)
					if problem := world.hiddenShown(read, caller, answer); problem != "" {
						problems = append(problems, "as of the cut, "+problem)
					}
					if problem := world.resolvedAnswerShown(read, answer); problem != "" {
						problems = append(problems, "as of the cut, "+problem)
					}
					if read.v1 != "" {
						v1 := rig.read(t, caller, withAsOf(t, read.v1, cut), false)
						problems = append(problems, v2AtTheCutProblems(t, contract, row, read, answer, v1)...)
					}
					if len(problems) > 0 {
						t.Errorf("%s as %s, %s:\n  %s", row.route, caller.name, read.target, strings.Join(problems, "\n  "))
					}
				}
				rig.statements.take()
				answer := rig.read(t, cutCaller, read.target, true)
				comparison := asOfComparison{route: row.route, cut: cut, world: world, window: row.window, removed: read.removed}
				problems := comparison.problems(then[readKey{rowIndex, readIndex, author}], answer)
				problems = append(problems, asOfReadWrites(rig.statements.take())...)
				problems = append(problems, absentUnnamed(read, answer)...)
				if problem := world.resolvedAnswerShown(read, answer); problem != "" {
					problems = append(problems, "with the token cut at the cut, "+problem)
				}
				if read.v1 != "" {
					problems = append(problems, v2AtTheCutProblems(t, contract, row, read, answer, rig.read(t, cutCaller, read.v1, false))...)
				}
				if len(problems) > 0 {
					t.Errorf("%s as %s, %s:\n  %s", row.route, cutCaller.name, read.target, strings.Join(problems, "\n  "))
				}
			}
			if !moved {
				t.Errorf("%s: the writes after the cut changed nothing this row reads at the present, so it cannot tell an answer at the cut from the present's", row.route)
			}
		})
	}
}

// absentUnnamed names each member of read.absent that answer, a 200 to read at the cut, does not
// name in Dispatch-As-Of-Absent: each is a member the records at the cut do not give in the case
// the read's world seeds (asOfRead.absent). An answer that is no 200, such as a caller's refusal,
// holds no member.
func absentUnnamed(read asOfRead, answer asOfAnswer) []string {
	if answer.status != http.StatusOK {
		return nil
	}
	named := absentPointers(answer.header.Get(contracts.DispatchAsOfAbsentHeader))
	var problems []string
	for _, pointer := range read.absent {
		if !slices.Contains(named, pointer) {
			problems = append(problems, fmt.Sprintf("it does not name %s absent, which the records at the cut do not give in the case the read seeds; it names %v",
				pointer, named))
		}
	}
	return problems
}

// hiddenShown says how answer, caller's answer to read at the cut or as of it, fails to show the
// comment reserved for its author (asOfWorld.hidden) to that author, brokerTestPerson, or fails to
// hide it from asOfOtherPerson, and is empty when it does both. It holds nothing of a read whose
// query does not match the comment (asOfRead.hidden) or of a caller that names neither person.
// The comment is shown when the search's page holds a comment hit of its id, among the results of
// a /api/v1 search or the items of a /api/v2 one.
func (w *asOfWorld) hiddenShown(read asOfRead, caller asOfReader, answer asOfAnswer) string {
	if !read.hidden || (caller.login != brokerTestPerson && caller.login != asOfOtherPerson) {
		return ""
	}
	var page struct {
		Results []displaymodel.SearchResult `json:"results"`
		Items   []displaymodel.SearchResult `json:"items"`
	}
	if err := json.Unmarshal(answer.body, &page); answer.status != http.StatusOK || err != nil {
		return fmt.Sprintf("the search answered %d %s (%v), want 200 with a page of hits", answer.status, abbreviateAnswer(answer.body), err)
	}
	isHidden := func(hit displaymodel.SearchResult) bool { return hit.Kind == "comment" && hit.ID == w.hidden }
	shown := slices.ContainsFunc(page.Results, isHidden) || slices.ContainsFunc(page.Items, isHidden)
	switch author := caller.login == brokerTestPerson; {
	case author && !shown:
		return fmt.Sprintf("the answer lacks the comment %s, which %s keeps to herself and this caller, %s, may see: %s",
			w.hidden, brokerTestPerson, caller.login, abbreviateAnswer(answer.body))
	case !author && shown:
		return fmt.Sprintf("the answer holds the comment %s, which %s keeps to herself and this caller, %s, may not see",
			w.hidden, brokerTestPerson, caller.login)
	}
	return ""
}

// searchAnswerFreshMembers are the members of a search answer that each read makes afresh: the
// request's own time (took_ms) and the id of the search's own record (search_id). Two reads of
// one search compare only once each document has neither (dropFreshSearchMembers).
var searchAnswerFreshMembers = []string{"took_ms", "search_id"}

// dropFreshSearchMembers drops each of searchAnswerFreshMembers from each of docs.
func dropFreshSearchMembers(docs ...any) {
	for _, member := range searchAnswerFreshMembers {
		for _, doc := range docs {
			dropMember(doc, []string{member})
		}
	}
}

// resolvedAnswerShown says how answer, an answer to read at the cut or as of it, fails to show
// the ask answered and then resolved before the cut (asOfWorld.resolved) with a snippet that
// holds no word of its answer (asOfResolvedAnswerWord), and is empty when it shows it so. It holds
// nothing of a read whose query does not match the ask's question (asOfRead.resolved), or of a
// read the caller's scopes refused. Only the snippet is held to it: the hit's ask carries the
// answer the ask held before it was resolved, as every read of a resolved ask's answers does
// (attachAskStates). The hits are the results of a /api/v1 search or the items of a /api/v2 one.
func (w *asOfWorld) resolvedAnswerShown(read asOfRead, answer asOfAnswer) string {
	if !read.resolved || answer.status != http.StatusOK {
		return ""
	}
	var page struct {
		Results []displaymodel.SearchResult `json:"results"`
		Items   []displaymodel.SearchResult `json:"items"`
	}
	if err := json.Unmarshal(answer.body, &page); err != nil {
		return fmt.Sprintf("the search answered %s (%v), want a page of hits", abbreviateAnswer(answer.body), err)
	}
	isResolved := func(hit displaymodel.SearchResult) bool { return hit.Kind == "ask" && hit.ID == w.resolved }
	hits := page.Results
	index := slices.IndexFunc(hits, isResolved)
	if index < 0 {
		hits = page.Items
		index = slices.IndexFunc(hits, isResolved)
	}
	if index < 0 {
		return fmt.Sprintf("the answer lacks the ask %s, whose question holds %q: %s", w.resolved, asOfResolvedQuestionWord, abbreviateAnswer(answer.body))
	}
	if snippet := hits[index].Snippet; strings.Contains(strings.ToLower(snippet), asOfResolvedAnswerWord) {
		return fmt.Sprintf("the snippet of the ask %s, which was resolved after it was answered, shows %q, a word of its answer: %q",
			w.resolved, asOfResolvedAnswerWord, snippet)
	}
	return ""
}

// movedSinceTheCut reports whether present, a read after the writes that followed the cut, is not
// then, the same read at the cut, but for the request's own time (took_ms) and a search's record
// id (search_id), which each search makes afresh.
func movedSinceTheCut(then, present asOfAnswer) bool {
	if then.status != present.status {
		return true
	}
	thenDoc, thenErr := decodeAsOfBody(then.body)
	presentDoc, presentErr := decodeAsOfBody(present.body)
	if thenErr != nil || presentErr != nil {
		return !bytes.Equal(then.body, present.body)
	}
	dropFreshSearchMembers(thenDoc, presentDoc)
	return !reflect.DeepEqual(thenDoc, presentDoc)
}

// servedAtTheCut says how a read at the cut fails to be one a row can compare against, and is
// empty when it is one: 200 for a caller the route's scopes admit, 403 OAUTH_SCOPE_REQUIRED for a
// caller without person on a route that needs it (readNeedsPerson), and 404 for a read of what
// only the writes after the cut made.
func servedAtTheCut(route string, read asOfRead, caller asOfReader, answer asOfAnswer) string {
	needsPerson := readNeedsPerson(route, read)
	if needsPerson && !caller.person {
		var refusal refusalAnswer
		_ = json.Unmarshal(answer.body, &refusal)
		if answer.status != http.StatusForbidden || refusal.Code != readWalkScopeCode {
			return fmt.Sprintf("a caller without person answered %d %s, want 403 %s", answer.status, abbreviateAnswer(answer.body), readWalkScopeCode)
		}
		return ""
	}
	want := http.StatusOK
	if read.missing {
		want = http.StatusNotFound
	}
	if answer.status != want {
		return fmt.Sprintf("answered %d %s at the cut, want %d", answer.status, abbreviateAnswer(answer.body), want)
	}
	return ""
}

// mountedReads is every GET route the server mounts, of both versions, by its mounted name ("GET
// /api/v2/issues/{key}/comments"), as routes() builds the table the gates read: the routes the
// harness reads.
var mountedReads = sync.OnceValue(func() map[string]apiRoute {
	routes := map[string]apiRoute{}
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	return routes
})

// readNeedsPerson reports whether read, a read of the mounted route named route, needs the person
// scope: the route's own scopes hold it, or those of an authority rule that holds for the read's
// query, as gateV2Authorities reads it, a comma list split into its members.
func readNeedsPerson(route string, read asOfRead) bool {
	mounted := mountedReads()[route]
	if slices.Contains(mounted.OAuthScopes, model.ScopePerson) {
		return true
	}
	parsed, err := url.Parse(read.target)
	if err != nil {
		return false
	}
	values := map[string][]string{}
	for key, given := range parsed.Query() {
		for _, value := range given {
			values[key] = append(values[key], strings.Split(value, ",")...)
		}
	}
	probe := &v2Request{values: values}
	return slices.ContainsFunc(mounted.Authorities, func(rule authorityRule) bool {
		return rule.holdsFor(probe) && slices.Contains(rule.Scopes, model.ScopePerson)
	})
}

// v2AtTheCutProblems says how asOf, a /api/v2 row's answer to read at the cut, fails the committed
// /api/v2 document or the /api/v1 answer at the same cut, v1, the same caller's answer to the
// /api/v1 read it answers for (asOfRead.v1), and is empty when it holds to both. A 200 holds to the
// schema the document declares for the route's 200 answer, and each member it names absent is
// one the document declares there and requires nowhere (openAPIMemberPlaces), so the answer leaves
// out only what the document lets it. And each member the row carries from the /api/v1 answer is
// the member that answer gives (carriedProblems).
func v2AtTheCutProblems(t *testing.T, contract *tourContract, row asOfRow, read asOfRead, asOf, v1 asOfAnswer) []string {
	t.Helper()
	var problems []string
	if asOf.status == http.StatusOK {
		_, pattern, _ := strings.Cut(row.route, " ")
		schema := contract.schemaAt(t, "paths", pattern, "get", "responses", "200", "content", "application/json", "schema")
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(asOf.body))
		if err == nil {
			err = schema.Validate(value)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("its answer at the cut holds to no schema dispatch-openapi-v2.json declares for its 200:\n%v", err))
		}
		declared := v2AnswerSchema(contract.document, row.route)
		for _, pointer := range absentPointers(asOf.header.Get(contracts.DispatchAsOfAbsentHeader)) {
			if slices.Contains(absentListMembers, pointer) {
				problems = append(problems, fmt.Sprintf("it names %s absent, which a list always holds", pointer))
				continue
			}
			places := openAPIMemberPlaces(contract.document, declared, row.route, strings.Split(strings.TrimPrefix(pointer, "/"), "/"))
			if len(places) == 0 {
				problems = append(problems, fmt.Sprintf("it names %s absent, which dispatch-openapi-v2.json does not declare in its answer", pointer))
			}
			for _, place := range places {
				if place.required {
					problems = append(problems, fmt.Sprintf("it names %s absent, which dispatch-openapi-v2.json requires at %s", pointer, place.at))
				}
			}
		}
	}
	return append(problems, carriedProblems(row.carriedBy(read), read.v1, asOf, v1)...)
}

// carriedProblems says how asOf, a /api/v2 answer at the cut, fails to carry each member carried
// maps from v1, the answer of the /api/v1 read target at the same cut, and is empty when it
// carries each: both answers have one status, and for a 200, each member a /api/v2 pointer of
// carried reaches is the member its /api/v1 pointer reaches, each element of an array that a * of
// one pointer reaches paired with the element at the same place in the array of the other's. A
// member that one answer gives and the other does not, as one answer leaving out a member the
// other gives, is a difference. A member compared is compared without the members that a longer
// pointer of carried names beneath it, in each answer, which are compared there: a post's replies,
// beside its own members in both answers, are no member of the post.
func carriedProblems(carried map[string]string, target string, asOf, v1 asOfAnswer) []string {
	if asOf.status != v1.status {
		return []string{fmt.Sprintf("answers %d as of the cut, and %s answered %d %s at the same cut",
			asOf.status, target, v1.status, abbreviateAnswer(v1.body))}
	}
	if asOf.status != http.StatusOK {
		return nil
	}
	v2Doc, v2Err := decodeAsOfBody(asOf.body)
	v1Doc, v1Err := decodeAsOfBody(v1.body)
	if v2Err != nil || v1Err != nil {
		return []string{fmt.Sprintf("its answer (%v) or that of %s (%v) at the cut is no JSON", v2Err, target, v1Err)}
	}
	var problems []string
	// at names a pointer of either answer in a problem, the root as the answer's root.
	at := func(pointer string) string { return cmp.Or(pointer, "the root") }
	for _, v2Pointer := range slices.Sorted(maps.Keys(carried)) {
		v1Pointer := carried[v2Pointer]
		var v2Beneath, v1Beneath []string
		for other, otherV1 := range carried {
			if beneath, held := strings.CutPrefix(other, v2Pointer+"/"); held {
				v2Beneath = append(v2Beneath, "/"+beneath)
				if beneath, held := strings.CutPrefix(otherV1, v1Pointer+"/"); held {
					v1Beneath = append(v1Beneath, "/"+beneath)
				}
			}
		}
		v2Values, v1Values := pointedValues(v2Doc, v2Pointer), pointedValues(v1Doc, v1Pointer)
		places := slices.Sorted(maps.Keys(v2Values))
		for place := range v1Values {
			if _, held := v2Values[place]; !held {
				places = append(places, place)
			}
		}
		slices.Sort(places)
		for _, place := range places {
			v2Value, v2Held := v2Values[place]
			v1Value, v1Held := v1Values[place]
			switch {
			case !v2Held:
				problems = append(problems, fmt.Sprintf("it gives nothing at %s, and %s gives %s at %s",
					at(v2Pointer), target, abbreviateValue(v1Value.value), at(v1Value.path)))
			case !v1Held:
				problems = append(problems, fmt.Sprintf("it gives %s at %s, and %s gives nothing at %s",
					abbreviateValue(v2Value.value), at(v2Value.path), target, at(v1Pointer)))
			default:
				if difference, found := differenceBetween(carriedWords, v2Value.path, without(v1Value.value, v1Beneath), without(v2Value.value, v2Beneath)); found {
					problems = append(problems, fmt.Sprintf("it does not carry %s of the answer of %s: %s", at(v1Value.path), target, difference))
				}
			}
		}
	}
	return problems
}

// pointedValue is one member a pointer reaches: its concrete pointer, and its value.
type pointedValue struct {
	path  string
	value any
}

// pointedValues is each member of doc that pointer reaches, a * reaching each element of an
// array, keyed by the indices its *s took, in order and comma-joined: "" for a pointer with none.
func pointedValues(doc any, pointer string) map[string]pointedValue {
	values := map[string]pointedValue{}
	var walk func(value any, tokens []string, path string, indices []string)
	walk = func(value any, tokens []string, path string, indices []string) {
		if len(tokens) == 0 {
			values[strings.Join(indices, ",")] = pointedValue{path: path, value: value}
			return
		}
		token, rest := tokens[0], tokens[1:]
		switch node := value.(type) {
		case map[string]any:
			if member, held := node[token]; held {
				walk(member, rest, pointerJoin(path, token), indices)
			}
		case []any:
			if token == "*" {
				for index, element := range node {
					walk(element, rest, pointerJoin(path, strconv.Itoa(index)), append(slices.Clone(indices), strconv.Itoa(index)))
				}
				return
			}
			if index, err := strconv.Atoi(token); err == nil && index >= 0 && index < len(node) {
				walk(node[index], rest, pointerJoin(path, token), indices)
			}
		}
	}
	walk(doc, pointerTokens(pointer), "", nil)
	return values
}

// without is a copy of value, a decoded JSON value, with each member a pointer of pointers
// reaches taken out of it.
func without(value any, pointers []string) any {
	if len(pointers) == 0 {
		return value
	}
	var clone func(value any) any
	clone = func(value any) any {
		switch node := value.(type) {
		case map[string]any:
			copied := make(map[string]any, len(node))
			for key, member := range node {
				copied[key] = clone(member)
			}
			return copied
		case []any:
			copied := make([]any, len(node))
			for index, element := range node {
				copied[index] = clone(element)
			}
			return copied
		}
		return value
	}
	copied := clone(value)
	for _, pointer := range pointers {
		tokens := pointerTokens(pointer)
		eachParent(copied, tokens[:len(tokens)-1], "", func(_ string, parent map[string]any) {
			delete(parent, tokens[len(tokens)-1])
		})
	}
	return copied
}

// asOfAnswer is one answer as the harness keeps it.
type asOfAnswer struct {
	status int
	header http.Header
	body   []byte
}

var (
	// asOfWriteTable is one write of a statement and the table it writes: an insert (the copy
	// markedStatements records as one among them), a delete, a merge, a truncate, or an update,
	// which is read only with its set clause, so that a column named update, as doc_updates
	// holds, is no write, and an upsert's do update is its insert's.
	asOfWriteTable = regexp.MustCompile(`(?is)\b(?:insert\s+into|delete\s+from|merge\s+into|truncate(?:\s+table)?)\s+"?([a-z_][a-z0-9_."]*)` +
		`|\bupdate\s+(?:only\s+)?"?([a-z_][a-z0-9_."]*)"?(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)?\s+set\b`)
	// lastUsedAtOnly is personalTokenActor's one write, the token's last_used_at.
	lastUsedAtOnly = regexp.MustCompile(`(?is)^\s*update\s+agent_tokens\s+set\s+last_used_at\s*=\s*now\(\)\s+where\b`)
)

// asOfReadWrites names each write of statements that an as_of read may not make: every write but
// the DPoP proof's replay row, a personal token's last_used_at, the caches Dispatch rebuilds
// (text_trees, route_roster) and a search's record (search_records), which a search at a cut
// stores at the present, outside the cut (storeSearchRecord), since each search runSearch handles
// stores one. Every read spends a proof, so a trace that holds no insert into
// dpop_proofs did not see the read, and says so.
func asOfReadWrites(statements []string) []string {
	allowed := map[string]bool{"dpop_proofs": true, "text_trees": true, "route_roster": true, "search_records": true}
	var problems []string
	proofSpent := false
	for _, statement := range statements {
		for _, match := range asOfWriteTable.FindAllStringSubmatch(statement, -1) {
			table := strings.ToLower(strings.ReplaceAll(match[1]+match[2], `"`, ""))
			if dot := strings.LastIndexByte(table, '.'); dot >= 0 {
				table = table[dot+1:]
			}
			proofSpent = proofSpent || table == "dpop_proofs"
			if allowed[table] || (table == "agent_tokens" && lastUsedAtOnly.MatchString(statement)) {
				continue
			}
			problems = append(problems, "the read wrote "+table+", which a read at a past time may not: "+abbreviateAnswer([]byte(statement)))
		}
	}
	if !proofSpent {
		problems = append(problems, fmt.Sprintf("the trace holds no insert into dpop_proofs among the read's %d statements: it did not see the read", len(statements)))
	}
	return problems
}

// asOfComparison is what one as_of answer of route is held to beside the answer read at the cut.
type asOfComparison struct {
	route   string
	cut     asof.Cut
	world   *asOfWorld
	window  func(cut asof.Cut, then, asOf any) []string
	removed bool
}

// problems says each way asOf, the answer read with as_of at the cut, is not then, the answer
// read at the cut, and is empty when it is. The answer must carry Dispatch-As-Of naming the cut,
// and may name in Dispatch-As-Of-Absent only pointers asof.AbsentFields holds for the route, each
// a member it leaves out. Then the two bodies are compared, once each has been brought to what
// the plan says the as_of answer gives in their place:
//
//   - took_ms, the request's own time, and search_id, the id of a search's own record, are in
//     neither;
//   - the document removed after the cut is in neither list, and the as_of answer must not hold
//     it (its removal deleted its versions);
//   - a post deleted after the cut must read as deleted, with its deleted_at and no body, and is
//     compared without its body and its marks; its own events in the event logs carry no body;
//   - the row's window, where it has one, counts from the cut;
//   - each member the answer names absent, where it leaves it out, is in neither.
//
// Everything else must be equal, and the first member that differs is named, but for a search
// route (asOfSearchRoutes), whose answer as of the cut is held to the rest alone. No string of the
// as_of answer may hold the word of a post deleted after the cut, but for the previews frozen in
// another post's events (reply_body, reply_block.text).
func (c asOfComparison) problems(then, asOf asOfAnswer) []string {
	if c.removed {
		var refusal refusalAnswer
		_ = json.Unmarshal(asOf.body, &refusal)
		if asOf.status != http.StatusNotFound || refusal.Code != "ARTIFACT_NOT_FOUND" {
			return []string{fmt.Sprintf("the document removed after the cut answers %d %s as of the cut, want 404 ARTIFACT_NOT_FOUND: its removal deleted its versions",
				asOf.status, abbreviateAnswer(asOf.body))}
		}
		return nil
	}
	if asOf.status != then.status {
		return []string{fmt.Sprintf("answers %d %s as of the cut, and answered %d at the cut", asOf.status, abbreviateAnswer(asOf.body), then.status)}
	}
	if then.status != http.StatusOK {
		var thenRefusal, asOfRefusal refusalAnswer
		_ = json.Unmarshal(then.body, &thenRefusal)
		_ = json.Unmarshal(asOf.body, &asOfRefusal)
		if asOfRefusal.Code != thenRefusal.Code {
			return []string{fmt.Sprintf("refuses %s as of the cut, and refused %s at the cut", abbreviateAnswer(asOf.body), abbreviateAnswer(then.body))}
		}
		return nil
	}
	var problems []string
	switch named := asOf.header.Get(contracts.DispatchAsOfHeader); named {
	case c.cut.String():
	case "":
		problems = append(problems, "route answers the present: its answer carries no "+contracts.DispatchAsOfHeader+" header")
	default:
		problems = append(problems, fmt.Sprintf("its %s header is %q, want the cut %s", contracts.DispatchAsOfHeader, named, c.cut))
	}
	absent := absentPointers(asOf.header.Get(contracts.DispatchAsOfAbsentHeader))
	if err := asof.ValidAbsent(c.route, absent); err != nil {
		problems = append(problems, "it names a field absent that the plan's list does not hold: "+err.Error())
	}
	thenDoc, thenErr := decodeAsOfBody(then.body)
	asOfDoc, asOfErr := decodeAsOfBody(asOf.body)
	if thenErr != nil || asOfErr != nil {
		if !bytes.Equal(then.body, asOf.body) {
			problems = append(problems, fmt.Sprintf("its body is %s as of the cut, and was %s at the cut", abbreviateAnswer(asOf.body), abbreviateAnswer(then.body)))
		}
		return problems
	}
	problems = append(problems, c.deletedBodies(asOfDoc)...)
	problems = append(problems, absentButGiven(asOfDoc, absent)...)

	dropFreshSearchMembers(thenDoc, asOfDoc)
	if c.world.removed != "" {
		var held int
		thenDoc, _ = withoutElement(thenDoc, c.world.removed)
		if asOfDoc, held = withoutElement(asOfDoc, c.world.removed); held > 0 {
			problems = append(problems, fmt.Sprintf("it lists the document %s, removed after the cut, %d times: a document removed after the cut is absent", c.world.removed, held))
		}
	}
	problems = append(problems, c.deletedPosts(thenDoc, asOfDoc, absent)...)
	if c.window != nil {
		problems = append(problems, c.window(c.cut, thenDoc, asOfDoc)...)
	}
	dropAbsent(thenDoc, asOfDoc, absent)
	if difference, found := firstDifference("", thenDoc, asOfDoc); found && !asOfSearchRoutes[c.route] {
		problems = append(problems, difference)
	}
	return problems
}

// decodeAsOfBody is body as JSON, its numbers kept as written.
func decodeAsOfBody(body []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return value, nil
}

// absentPointers is a Dispatch-As-Of-Absent header's pointers, none for an empty header.
func absentPointers(header string) []string {
	var pointers []string
	for _, pointer := range strings.Split(header, ",") {
		if pointer = strings.TrimSpace(pointer); pointer != "" {
			pointers = append(pointers, pointer)
		}
	}
	return pointers
}

// pointerTokens is an RFC 6901 pointer's reference tokens, unescaped.
func pointerTokens(pointer string) []string {
	if pointer == "" {
		return nil
	}
	tokens := strings.Split(strings.TrimPrefix(pointer, "/"), "/")
	for index, token := range tokens {
		tokens[index] = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
	}
	return tokens
}

// pointerJoin is path with key appended as one escaped reference token.
func pointerJoin(path, key string) string {
	return path + "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

// eachParent calls visit with each object of value the tokens reach, and the concrete pointer to
// it. A token * reaches every member of an array; every other token reaches the member of an
// object it names, or the element of an array its number names.
func eachParent(value any, tokens []string, path string, visit func(path string, parent map[string]any)) {
	if len(tokens) == 0 {
		if object, ok := value.(map[string]any); ok {
			visit(path, object)
		}
		return
	}
	token, rest := tokens[0], tokens[1:]
	switch node := value.(type) {
	case map[string]any:
		if member, ok := node[token]; ok {
			eachParent(member, rest, pointerJoin(path, token), visit)
		}
	case []any:
		if token == "*" {
			for index, element := range node {
				eachParent(element, rest, pointerJoin(path, strconv.Itoa(index)), visit)
			}
			return
		}
		if index, err := strconv.Atoi(token); err == nil && index >= 0 && index < len(node) {
			eachParent(node[index], rest, pointerJoin(path, token), visit)
		}
	}
}

// pointerMatches reports whether pointer, whose * stands for every member of an array, names the
// concrete pointer path.
func pointerMatches(pointer, path string) bool {
	want, got := pointerTokens(pointer), pointerTokens(path)
	if len(want) != len(got) {
		return false
	}
	for index := range want {
		if want[index] == "*" {
			if _, err := strconv.Atoi(got[index]); err == nil {
				continue
			}
			return false
		}
		if want[index] != got[index] {
			return false
		}
	}
	return true
}

// absentButGiven names each pointer the answer names absent and gives at every place it reaches:
// an answer names a field absent only where it leaves it out (decision 5).
func absentButGiven(doc any, pointers []string) []string {
	var problems []string
	for _, pointer := range pointers {
		tokens := pointerTokens(pointer)
		if len(tokens) == 0 {
			continue
		}
		reached, given := 0, 0
		eachParent(doc, tokens[:len(tokens)-1], "", func(_ string, parent map[string]any) {
			reached++
			if _, ok := parent[tokens[len(tokens)-1]]; ok {
				given++
			}
		})
		if reached > 0 && given == reached {
			problems = append(problems, fmt.Sprintf("it names %s absent, and gives it at each of the %d places it reaches", pointer, reached))
		}
	}
	return problems
}

// dropAbsent takes each member a pointer of pointers reaches out of then at each place where asOf
// leaves it out. A member the as_of answer gives at a place a pointer reaches is compared there as
// every other member is.
func dropAbsent(then, asOf any, pointers []string) {
	for _, pointer := range pointers {
		tokens := pointerTokens(pointer)
		if len(tokens) == 0 {
			continue
		}
		key := tokens[len(tokens)-1]
		given := map[string]bool{}
		eachParent(asOf, tokens[:len(tokens)-1], "", func(path string, parent map[string]any) {
			_, given[path] = parent[key]
		})
		eachParent(then, tokens[:len(tokens)-1], "", func(path string, parent map[string]any) {
			if !given[path] {
				delete(parent, key)
			}
		})
	}
}

// asOfSearchRoutes are the search routes, whose answer as of the cut is not what they answered at
// the cut: a search of the present ranks its keyword half by BM25, any word of the query
// matching, and fuses its lists by reciprocal rank, while a search at a cut runs its own
// statements, the AND of the words ranked by weighted ts_rank_cd. So the equality
// of the two bodies is not held for them (asOfComparison.problems); everything else is: the
// header, the members named absent, the posts deleted after the cut, the comment reserved for its
// author and the ask resolved before the cut. A search at a cut is held to its own contract, main's
// rows, order, total and reachable, by TestASearchAtACutAnswersMainsRowsOrderTotalAndReachable.
var asOfSearchRoutes = map[string]bool{
	"GET /api/v1/search":         true,
	"GET /api/v1/search/results": true,
	"GET /api/v2/search-results": true,
}

// withoutElement is value with every element of every array that is an object whose id is id
// left out, and how many it left out.
func withoutElement(value any, id string) (any, int) {
	switch node := value.(type) {
	case map[string]any:
		count := 0
		for key, member := range node {
			var dropped int
			node[key], dropped = withoutElement(member, id)
			count += dropped
		}
		return node, count
	case []any:
		kept := make([]any, 0, len(node))
		count := 0
		for _, element := range node {
			if object, ok := element.(map[string]any); ok && object["id"] == id {
				count++
				continue
			}
			element, dropped := withoutElement(element, id)
			count += dropped
			kept = append(kept, element)
		}
		return kept, count
	}
	return value, 0
}

// eachPost calls post with each comment or message object of value, and event with each event of
// a kind that carries a post's body (refs.EventPostKinds) with its payload and the post it names,
// each with its concrete pointer. An event's payload is the event's copy of the post as it was
// written: it is read as the event, never as a post.
func eachPost(value any, path string, post func(path string, object map[string]any), event func(path string, payload map[string]any, id string)) {
	switch node := value.(type) {
	case map[string]any:
		if payload, id := eventPayload(node); payload != nil {
			event(path, payload, id)
			for _, key := range slices.Sorted(maps.Keys(payload)) {
				eachPost(payload[key], pointerJoin(pointerJoin(path, "payload"), key), post, event)
			}
			return
		}
		if isPostObject(node) {
			post(path, node)
		}
		for _, key := range slices.Sorted(maps.Keys(node)) {
			eachPost(node[key], pointerJoin(path, key), post, event)
		}
	case []any:
		for index, element := range node {
			eachPost(element, pointerJoin(path, strconv.Itoa(index)), post, event)
		}
	}
}

// eventPayload is object's payload and the post it names when object is an event of a kind that
// carries a post's body (refs.EventPostKinds), and nil otherwise.
func eventPayload(object map[string]any) (map[string]any, string) {
	kind, _ := object["type"].(string)
	if _, carries := refs.EventPostKinds[kind]; !carries {
		return nil, ""
	}
	payload, _ := object["payload"].(map[string]any)
	id, _ := payload["id"].(string)
	return payload, id
}

// deletedPosts holds each post deleted after the cut to reading as deleted in asOf, and takes its
// body and its marks out of both answers, which compares the rest of it. As of the cut the post
// must carry a deleted_at and no body but an empty one; so must each event of the post's own (its
// creation, an edit), whose payload carries no body at all. A body the answer leaves out is named
// absent (decision 14, the reason T of the plan's list). Another post's event is no event of the
// post, and keeps the preview it froze.
func (c asOfComparison) deletedPosts(then, asOf any, absent []string) []string {
	var problems []string
	named := func(path string) bool {
		return slices.ContainsFunc(absent, func(pointer string) bool { return pointerMatches(pointer, pointerJoin(path, "body")) })
	}
	eachPost(asOf, "", func(path string, object map[string]any) {
		id, _ := object["id"].(string)
		if c.world.deleted[id] == "" {
			return
		}
		body, holdsBody := object["body"]
		switch {
		case object["deleted_at"] == nil:
			problems = append(problems, fmt.Sprintf("%s is post %s, deleted after the cut, and reads as standing as of the cut (no deleted_at)", orRoot(path), id))
		case holdsBody && body != "":
			problems = append(problems, fmt.Sprintf("%s is post %s, deleted after the cut, and gives a body as of the cut", orRoot(path), id))
		case !holdsBody && !named(path):
			problems = append(problems, fmt.Sprintf("%s is post %s, deleted after the cut, and leaves out its body without naming %s in %s",
				orRoot(path), id, pointerJoin(path, "body"), contracts.DispatchAsOfAbsentHeader))
		}
	}, func(path string, payload map[string]any, id string) {
		if c.world.deleted[id] == "" {
			return
		}
		_, holdsBody := payload["body"]
		switch {
		case payload["deleted_at"] == nil || holdsBody:
			problems = append(problems, fmt.Sprintf("%s is an event of post %s, deleted after the cut, and reads as of the cut with its body or without its deleted_at", orRoot(path), id))
		case !named(pointerJoin(path, "payload")):
			problems = append(problems, fmt.Sprintf("%s is an event of post %s, deleted after the cut, and leaves out its body without naming %s in %s",
				orRoot(path), id, pointerJoin(pointerJoin(path, "payload"), "body"), contracts.DispatchAsOfAbsentHeader))
		}
	})
	for _, doc := range []any{then, asOf} {
		eachPost(doc, "", func(_ string, object map[string]any) {
			if id, _ := object["id"].(string); c.world.deleted[id] != "" {
				for _, key := range []string{"body", "deleted_at", "deleted_by"} {
					delete(object, key)
				}
			}
		}, func(_ string, payload map[string]any, id string) {
			if c.world.deleted[id] != "" {
				for _, key := range []string{"body", "body_truncated", "suggestion", "deleted_at", "deleted_by"} {
					delete(payload, key)
				}
			}
		})
	}
	return problems
}

// isPostObject reports whether object is a comment or a message as a read gives it: it names its
// author and carries a body or a deleted_at.
func isPostObject(object map[string]any) bool {
	_, author := object["author"]
	_, body := object["body"]
	_, deletedAt := object["deleted_at"]
	return author && (body || deletedAt)
}

// deletedBodies names each string of doc that holds the word of a post deleted after the cut,
// but for a preview frozen in another post's event: the reply_body and the reply_block.text of
// its payload, which the delete leaves as written.
func (c asOfComparison) deletedBodies(doc any) []string {
	var problems []string
	var walk func(value any, path string, event map[string]any, relative []string)
	walk = func(value any, path string, event map[string]any, relative []string) {
		switch node := value.(type) {
		case map[string]any:
			if _, ok := node["payload"].(map[string]any); ok {
				if _, ok := node["type"].(string); ok {
					event, relative = node, nil
				}
			}
			for _, key := range slices.Sorted(maps.Keys(node)) {
				walk(node[key], pointerJoin(path, key), event, append(slices.Clone(relative), key))
			}
		case []any:
			for index, element := range node {
				walk(element, pointerJoin(path, strconv.Itoa(index)), event, append(slices.Clone(relative), strconv.Itoa(index)))
			}
		case string:
			for id, word := range c.world.deleted {
				if !strings.Contains(node, word) {
					continue
				}
				if event != nil && frozenPreview(relative) {
					if payload, owner := event["payload"].(map[string]any); owner && payload["id"] != id {
						continue
					}
				}
				problems = append(problems, fmt.Sprintf("%s gives part of the body of post %s, deleted after the cut", orRoot(path), id))
			}
		}
	}
	walk(doc, "", nil, nil)
	return problems
}

// frozenPreview reports whether relative, a path inside an event, is a preview of another post
// that the event froze.
func frozenPreview(relative []string) bool {
	return slices.Equal(relative, []string{"payload", "reply_body"}) || slices.Equal(relative, []string{"payload", "reply_block", "text"})
}

// openAsksWindow holds GET /api/v1/asks/open, and GET /api/v2/asks that answers for it, to its
// clocks at the cut: its as_of is the cut, and each open ask's age_seconds counts from the cut
// (decision 12). Both are then taken out of both answers, whose reads at the cut counted from their
// own time.
func openAsksWindow(cut asof.Cut, then, asOf any) []string {
	var problems []string
	root, _ := asOf.(map[string]any)
	if named, _ := root["as_of"].(string); !namesInstant(named, cut.Time()) {
		problems = append(problems, fmt.Sprintf("/as_of is %v as of the cut, want the cut %s: open asks count from the cut", root["as_of"], cut))
	}
	asks, _ := root["asks"].([]any)
	for index, element := range asks {
		ask, _ := element.(map[string]any)
		created, err := time.Parse(time.RFC3339Nano, fmt.Sprint(ask["created_at"]))
		if err != nil {
			problems = append(problems, fmt.Sprintf("/asks/%d/created_at is %v, which is no time", index, ask["created_at"]))
			continue
		}
		want := max(0, (cut.Time().UnixMicro()-created.UnixMicro())/int64(time.Second/time.Microsecond))
		if fmt.Sprint(ask["age_seconds"]) != strconv.FormatInt(want, 10) {
			problems = append(problems, fmt.Sprintf("/asks/%d/age_seconds is %v as of the cut, want %d: an ask's age counts from the cut", index, ask["age_seconds"], want))
		}
	}
	for _, doc := range []any{then, asOf} {
		dropMember(doc, []string{asOfParameter})
		eachParent(doc, []string{"asks", "*"}, "", func(_ string, ask map[string]any) { delete(ask, "age_seconds") })
	}
	return problems
}

// namesInstant reports whether raw is an RFC 3339 time at instant.
func namesInstant(raw string, instant time.Time) bool {
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	return err == nil && parsed.Equal(instant)
}

// firstDifference names the first member of got, the as_of answer, that is not want's, the answer
// at the cut, in key order, and whether there is one.
func firstDifference(path string, want, got any) (string, bool) {
	return differenceBetween(asOfThenWords, path, want, got)
}

// differenceWords are the sentences that name a difference of got from want, each with the
// member's pointer first: got lacks a member (and want's value), want lacks it (and got's value),
// the two arrays' lengths (got's and then want's), and the two values (got's and then want's).
type differenceWords struct {
	gotLacks, wantLacks, lengths, values string
}

var (
	// asOfThenWords are firstDifference's: an answer as of the cut against the answer at the cut.
	asOfThenWords = differenceWords{
		gotLacks:  "%s is not in the answer as of the cut, and was %s at the cut",
		wantLacks: "%s is %s as of the cut, and was not in the answer at the cut",
		lengths:   "%s holds %d elements as of the cut, and held %d at the cut",
		values:    "%s is %s as of the cut, and was %s at the cut",
	}
	// carriedWords are carriedProblems': a /api/v2 answer against the /api/v1 answer at the same cut.
	carriedWords = differenceWords{
		gotLacks:  "%s is not in the /api/v2 answer, and the /api/v1 answer gives %s",
		wantLacks: "%s is %s in the /api/v2 answer, and the /api/v1 answer gives nothing there",
		lengths:   "%s holds %d elements in the /api/v2 answer, and %d in the /api/v1 answer",
		values:    "%s is %s in the /api/v2 answer, and %s in the /api/v1 answer",
	}
)

// differenceBetween names the first member of got that is not want's, in key order, in words, and
// whether there is one.
func differenceBetween(words differenceWords, path string, want, got any) (string, bool) {
	switch wanted := want.(type) {
	case map[string]any:
		gotObject, ok := got.(map[string]any)
		if !ok {
			break
		}
		keys := slices.Sorted(maps.Keys(wanted))
		for key := range gotObject {
			if _, ok := wanted[key]; !ok {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			wantMember, wantHeld := wanted[key]
			gotMember, gotHeld := gotObject[key]
			member := pointerJoin(path, key)
			switch {
			case !gotHeld:
				return fmt.Sprintf(words.gotLacks, member, abbreviateValue(wantMember)), true
			case !wantHeld:
				return fmt.Sprintf(words.wantLacks, member, abbreviateValue(gotMember)), true
			}
			if difference, found := differenceBetween(words, member, wantMember, gotMember); found {
				return difference, true
			}
		}
		return "", false
	case []any:
		gotArray, ok := got.([]any)
		if !ok {
			break
		}
		for index := range min(len(wanted), len(gotArray)) {
			if difference, found := differenceBetween(words, pointerJoin(path, strconv.Itoa(index)), wanted[index], gotArray[index]); found {
				return difference, true
			}
		}
		if len(wanted) != len(gotArray) {
			return fmt.Sprintf(words.lengths, orRoot(path), len(gotArray), len(wanted)), true
		}
		return "", false
	}
	if reflect.DeepEqual(want, got) {
		return "", false
	}
	return fmt.Sprintf(words.values, orRoot(path), abbreviateValue(got), abbreviateValue(want)), true
}

// orRoot is path, or "the answer" for the pointer to the whole answer.
func orRoot(path string) string {
	if path == "" {
		return "the answer"
	}
	return path
}

// abbreviateValue is value as JSON, cut to a length a failure line can hold.
func abbreviateValue(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return abbreviateAnswer(encoded)
}

// abbreviateAnswer is body cut to a length a failure line can hold.
func abbreviateAnswer(body []byte) string {
	const most = 240
	text := strings.TrimSpace(string(body))
	if len(text) <= most {
		return text
	}
	return text[:most] + fmt.Sprintf("… (%d bytes)", len(text))
}

// TestEveryAnswersRouteHasAnEqualityRow holds the harness's rows to the routes of kind answers
// their declarations state (declaredReads), both ways and each once: a route that answers as_of
// with no row, and a row whose route does not answer as_of, each fail by name. A /api/v2 row is
// held to the mounted /api/v2 routes (mountedReads), both ways too: each mounted /api/v2 route of
// kind answers with no row fails by name, a row's route must be one of kind answers, and each
// read of a /api/v2 route carries members from the /api/v1 read it answers for
// (asOfRow.carriedBy, asOfRead.v1), which no read of a /api/v1 row does.
func TestEveryAnswersRouteHasAnEqualityRow(t *testing.T) {
	t.Parallel()
	rows := map[string]bool{}
	var problems []string
	for _, row := range asOfEqualityRows {
		if rows[row.route] {
			problems = append(problems, row.route+": the harness holds two equality rows for it")
		}
		rows[row.route] = true
	}
	answers := map[string]bool{}
	for name, entry := range declaredReads() {
		if entry.AsOf == asOfAnswers {
			answers[name] = true
		}
	}
	if len(answers) == 0 {
		t.Fatal("no route's declaration states kind asOfAnswers, so the rows are held to nothing")
	}
	for name := range answers {
		if !rows[name] {
			problems = append(problems, name+": it answers as_of, and the harness holds no equality row for it")
		}
	}
	v2 := http.MethodGet + " " + versionPrefix(apiV2) + "/"
	answersV2 := 0
	for name, mounted := range mountedReads() {
		if !strings.HasPrefix(name, v2) || mounted.Read.AsOf != asOfAnswers {
			continue
		}
		answersV2++
		if !rows[name] {
			problems = append(problems, name+": the server mounts it with kind asOfAnswers, and the harness holds no equality row for it")
		}
	}
	if answersV2 == 0 {
		t.Fatal("the server mounts no /api/v2 route of kind asOfAnswers, so the /api/v2 rows are held to nothing")
	}
	for _, row := range asOfEqualityRows {
		if !strings.HasPrefix(row.route, v2) {
			if !answers[row.route] {
				problems = append(problems, row.route+": the harness holds an equality row for it, and its read class's AsOf is "+asOfKindName(declared(row.route).Read.AsOf))
			}
			if row.carried != nil || slices.ContainsFunc(row.reads(&asOfWorld{}), func(read asOfRead) bool { return read.carried != nil }) {
				problems = append(problems, row.route+": its row carries members from a /api/v1 answer, which only a /api/v2 row does")
			}
			continue
		}
		mounted, held := mountedReads()[row.route]
		switch {
		case !held:
			problems = append(problems, row.route+": the harness holds an equality row for it, and the server mounts no such /api/v2 route")
		case mounted.Read.AsOf != asOfAnswers:
			problems = append(problems, row.route+": the harness holds an equality row for it, and the mounted /api/v2 route's AsOf is "+asOfKindName(mounted.Read.AsOf))
		}
		for _, read := range row.reads(&asOfWorld{}) {
			if read.v1 == "" {
				problems = append(problems, row.route+": its read "+read.target+" names no /api/v1 read it answers for")
			}
			if len(row.carriedBy(read)) == 0 {
				problems = append(problems, row.route+": its read "+read.target+" carries no member from the /api/v1 answer it answers for")
			}
		}
	}
	slices.Sort(problems)
	t.Logf("%d equality rows; the declarations state %d routes of kind asOfAnswers, and the server mounts %d /api/v2 routes of that kind",
		len(rows), len(answers), answersV2)
	if len(problems) > 0 {
		t.Errorf("the equality rows differ from the routes of kind answers in %d ways:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

// TestAWindowCountsFromTheCut: a window a route counts back from now counts back from the cut
// (decision 12). The cut is taken after an open ask and a message the listener took for its
// session. The test then waits until the database's clock, which counts an ask's age at the
// present, and Go's clock, which the answers read takes its now from, are both more than a second
// past the cut, and sends a second such message, so a window counted from now differs from one
// counted from the cut. GET /api/v1/asks/open answers as_of the cut and each ask's age_seconds
// from the cut. GET /api/v1/agents/{session_id}/answers takes since as the cut less 72 hours when
// the request names none and lists the message sent before the cut and not the one after; it
// takes a since a second less than seven days before the cut, which is more than seven days
// before now, and refuses one a second more than seven days before the cut 400; and it answers no
// items for a since after the cut, where the present read lists the later message, since nothing
// after the cut exists at it.
func TestAWindowCountsFromTheCut(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: newAsOfListener(t)})
	const project = "ASOW"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "The window"}, "alice")
	issue := asOfIssue(t, handler, map[string]any{"project": project, "title": "Windows count from the cut"}).Key
	send := func(body string) string {
		t.Helper()
		sent := decodeBody[model.Message](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
			"body": body, "target": "session:" + asOfListenerSession, "delivery": "btw",
		}, "alice"))
		if len(sent.Deliveries) != 1 || sent.Deliveries[0].State != "sent" {
			t.Fatalf("the message %q's deliveries = %+v, want one sent attempt", body, sent.Deliveries)
		}
		return sent.ID
	}
	open := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Is the window counted from the cut?"})).ID
	before := send("Sent before the cut.")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	// More than a second past the cut, an ask's age counted from the database's clock and a window
	// counted from Go's clock each differ from the one counted from the cut, and the message sent
	// next is stamped at or after the since a second after the cut, which the present read takes.
	past := cut.Time().Add(time.Second)
	awaitDatabasePast(t, database, past)
	awaitGoClockPast(t, "the answers read", past)
	after := send("Sent after the cut.")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)

	read := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, target, cut), nil, "alice")
		if response.Code == http.StatusOK && response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
			t.Errorf("GET %s answered 200 with %s %q, want the cut %s: the route answers the present",
				target, contracts.DispatchAsOfHeader, response.Header().Get(contracts.DispatchAsOfHeader), cut)
		}
		return response
	}
	answers := "/api/v1/agents/" + asOfListenerSession + "/answers"
	listed := func(t *testing.T, response *httptest.ResponseRecorder) (time.Time, []string) {
		t.Helper()
		answer := decodeBody[struct {
			Since time.Time `json:"since"`
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}](t, response)
		ids := []string{}
		for _, item := range answer.Items {
			ids = append(ids, item.ID)
		}
		return answer.Since, ids
	}

	t.Run("open asks", func(t *testing.T) {
		response := read(t, "/api/v1/asks/open?project="+project)
		if response.Code != http.StatusOK {
			t.Fatalf("open asks as of the cut: status=%d body=%s", response.Code, response.Body.String())
		}
		answer := decodeBody[struct {
			AsOf string `json:"as_of"`
			Asks []struct {
				ID         string    `json:"id"`
				CreatedAt  time.Time `json:"created_at"`
				AgeSeconds int64     `json:"age_seconds"`
			} `json:"asks"`
		}](t, response)
		if !namesInstant(answer.AsOf, cut.Time()) {
			t.Errorf("as_of = %s, want the cut %s", answer.AsOf, cut)
		}
		var ids []string
		for _, ask := range answer.Asks {
			want := max(0, (cut.Time().UnixMicro()-ask.CreatedAt.UnixMicro())/int64(time.Second/time.Microsecond))
			if ask.AgeSeconds != want {
				t.Errorf("ask %s: age_seconds = %d, want %d, its age at the cut", ask.ID, ask.AgeSeconds, want)
			}
			ids = append(ids, ask.ID)
		}
		if !slices.Equal(ids, []string{open}) {
			t.Errorf("open asks as of the cut = %v, want the one ask open then, %s", ids, open)
		}
	})
	t.Run("the answers' default since", func(t *testing.T) {
		response := read(t, answers)
		if response.Code != http.StatusOK {
			t.Fatalf("answers as of the cut: status=%d body=%s", response.Code, response.Body.String())
		}
		since, ids := listed(t, response)
		if want := cut.Time().Add(-sessionAnswersWindow); !since.Equal(want) {
			t.Errorf("since = %s, want the cut less 72 hours, %s", since.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
		}
		if !slices.Equal(ids, []string{before}) {
			t.Errorf("answers as of the cut = %v, want the one message sent before it, %s", ids, before)
		}
	})
	t.Run("a since a week before the cut", func(t *testing.T) {
		week := cut.Time().Add(-sessionAnswersOldest)
		taken := read(t, answers+"?"+url.Values{"since": {week.Add(time.Second).Format(time.RFC3339Nano)}}.Encode())
		if taken.Code != http.StatusOK {
			t.Errorf("a since a second inside the week before the cut: status=%d body=%s, want 200: the week counts back from the cut",
				taken.Code, taken.Body.String())
		}
		refused := read(t, answers+"?"+url.Values{"since": {week.Add(-time.Second).Format(time.RFC3339Nano)}}.Encode())
		if refused.Code != http.StatusBadRequest {
			t.Errorf("a since a second before the week before the cut: status=%d body=%s, want 400", refused.Code, refused.Body.String())
		}
	})
	t.Run("a since after the cut answers no items", func(t *testing.T) {
		target := answers + "?" + url.Values{"since": {cut.Time().Add(time.Second).Format(time.RFC3339Nano)}}.Encode()
		present := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if present.Code != http.StatusOK {
			t.Fatalf("a since after the cut at the present: status=%d body=%s", present.Code, present.Body.String())
		}
		if _, ids := listed(t, present); !slices.Equal(ids, []string{after}) {
			t.Fatalf("a since after the cut lists %v at the present, want the message sent after the cut, %s", ids, after)
		}
		response := read(t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("a since after the cut: status=%d body=%s, want 200 with no items", response.Code, response.Body.String())
		}
		if _, ids := listed(t, response); len(ids) != 0 {
			t.Errorf("a since after the cut answers %v as of the cut, want no items: nothing after the cut exists at it", ids)
		}
	})
}

// TestThePastTimeIssueListingRefusesAFilterWithNoHistory: the issue listing serves route_status
// and pinned at the present, and refuses each with a cut 400 AS_OF_NOT_SERVED naming the
// parameter, since the route roster and a person's pins keep no history (decision 5).
func TestThePastTimeIssueListingRefusesAFilterWithNoHistory(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const project = "ASOL"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "The listing"}, "alice")
	asOfIssue(t, handler, map[string]any{"project": project, "title": "An issue the listing lists"})
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	for _, filter := range []struct{ parameter, value string }{
		{"route_status", model.RouteNoHolder},
		{"pinned", "true"},
	} {
		t.Run(filter.parameter, func(t *testing.T) {
			target := "/api/v1/issues?" + url.Values{"project": {project}, filter.parameter: {filter.value}}.Encode()
			if present := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); present.Code != http.StatusOK {
				t.Fatalf("%s at the present: status=%d body=%s, want 200: the listing serves the filter", target, present.Code, present.Body.String())
			}
			past := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, target, cut), nil, "alice")
			var refusal refusalAnswer
			_ = json.Unmarshal(past.Body.Bytes(), &refusal)
			if past.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.Contains(refusal.Error, filter.parameter) {
				t.Errorf("%s as of the cut: status=%d body=%s, want 400 %s naming %s",
					target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed, filter.parameter)
			}
		})
	}
}

// TestAPastTimeThreadListRefusesAPageOfThreads: the three issue thread lists answer a page of
// threads (?order=activity) at the present, and refuse it at a cut 400 AS_OF_NOT_SERVED naming
// order (refuseThreadPageAtCut), before the list parses the page or reads anything. A page whose
// limit the present refuses 400 INVALID_QUERY is refused at the cut for its order all the same,
// and neither request at the cut runs a statement but the as_of gate's read of the database's
// clock, so the list's handler read nothing. The same list at the cut with no order answers 200.
func TestAPastTimeThreadListRefusesAPageOfThreads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: traced,
		// The caller's identity is resolved on the untraced pool, so the count is the request's
		// own statements and not the sign-in lookup every request makes.
		identity: headerIdentity(database),
	})
	const project = "ASOP"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "The thread pages"}, "alice")
	issue := asOfIssue(t, handler, map[string]any{"project": project, "title": "An issue whose threads are paged"})
	// The writes above owe their documents' settlements. Each commits here, before the first read
	// the test counts, so none is left on the settle timer to run among those reads.
	settlePendingDocuments(t, database, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	for _, list := range []string{"asks", "comments", "messages"} {
		t.Run(list, func(t *testing.T) {
			base := "/api/v1/issues/" + issue.Key + "/" + list
			page := base + "?" + url.Values{"order": {"activity"}}.Encode()
			if present := listRead(t, handler, page, listReadOptions{}); present.Code != http.StatusOK || !strings.Contains(present.Body.String(), `"threads"`) {
				t.Fatalf("%s at the present: status=%d body=%s, want 200 with a page of threads", page, present.Code, present.Body.String())
			}
			unparsed := base + "?" + url.Values{"order": {"activity"}, "limit": {"0"}}.Encode()
			if present := listRead(t, handler, unparsed, listReadOptions{}); present.Code != http.StatusBadRequest {
				t.Fatalf("%s at the present: status=%d body=%s, want 400: the page's limit is out of range", unparsed, present.Code, present.Body.String())
			}
			for _, target := range []string{page, unparsed} {
				counter.take()
				past := listRead(t, handler, withAsOf(t, target, cut), listReadOptions{counted: true})
				counted := counter.take()
				var refusal refusalAnswer
				_ = json.Unmarshal(past.Body.Bytes(), &refusal)
				if past.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, "order: ") {
					t.Errorf("%s as of the cut: status=%d body=%s, want 400 %s naming order",
						target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed)
				}
				ran := slices.DeleteFunc(counted, func(statement string) bool { return strings.TrimSpace(statement) == "select now()" })
				if len(ran) > 0 {
					t.Errorf("%s as of the cut ran %d statements besides the as_of gate's clock read, want none: the list read before it refused the page:\n%s",
						target, len(ran), strings.Join(roundTripLines(ran), "\n"))
				}
			}
			if past := listRead(t, handler, withAsOf(t, base, cut), listReadOptions{}); past.Code != http.StatusOK {
				t.Errorf("%s as of the cut: status=%d body=%s, want 200: the list with no order answers at a cut", base, past.Code, past.Body.String())
			}
		})
	}
}
