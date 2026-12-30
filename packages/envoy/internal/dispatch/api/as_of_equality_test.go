package api

import (
	"bytes"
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
	asOfProject              = "ASOF"
	asOfOtherProject         = "ASOG"
	asOfListenerSession      = "asof-listener"
	asOfExternalRef          = "example/widgets#7"
	asOfExternalURL          = "https://github.com/example/widgets/issues/7"
	asOfKeptPriority         = "asof-keep-the-record"
	asOfAddedPriority        = "asof-answer-the-past"
	asOfSearchWord           = "lighthouse"
	asOfTwoWordQuery         = "lighthouse marmalade"
	asOfEditedMessageWord    = "plover"
	asOfResolvedQuestionWord = "osprey"
	asOfResolvedAnswerWord   = "albatross"
	asOfOtherPerson          = "bob"
	asOfOtherSession         = "ses_f6e5d4c3b2a1"
	asOfUntiedSession        = "ses_7b3e9d1a5c2f"
)

var asOfAgentSession = sessionActor()["id"].(string)

type asOfWorld struct {
	parent, child, other                                      string
	spec, notes, verification, removed, handbook              string
	notesSlug, handbookSlug, uploadSlug                       string
	threadRoot, longComment                                   string
	delivered, editedMessage                                  string
	approval                                                  string
	since                                                     string
	deleted                                                   map[string]string
	openQuestion, handbookAsk, deletedComment, deletedMessage string
	resolved                                                  string
	hidden                                                    string
	parentOwner                                               model.SearchOwner
}

func asOfWrite(t testing.TB, handler http.Handler, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, method, target, body, login)
	if response.Code/100 != 2 {
		t.Fatalf("%s %s as %s: status=%d body=%s", method, target, login, response.Code, response.Body.String())
	}
	return response
}

func asOfSessionWrite(t *testing.T, handler http.Handler, method, target string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = sessionActor()
	response := sessionRequest(t, handler, method, target, body)
	if response.Code/100 != 2 {
		t.Fatalf("%s %s as the agent session: status=%d body=%s", method, target, response.Code, response.Body.String())
	}
	return response
}

func asOfIssue(t *testing.T, handler http.Handler, body map[string]any) model.Issue {
	t.Helper()
	body["force"] = true
	return decodeBody[model.Issue](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues", body, "alice"))
}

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

	w.other = asOfIssue(t, handler, map[string]any{
		"project": asOfOtherProject, "title": "The other project's blocker", "spec": "The blocker's spec.\n",
	}).Key
	parent := asOfIssue(t, handler, map[string]any{
		"project": asOfProject, "title": "Read the past as it was", "labels": []string{"history"},
		"spec": "# Spec\n\nThe parent's spec, as first written.\n", "advances": []string{asOfKeptPriority},
	})
	w.parent, w.spec = parent.Key, parent.PrimaryArtifactID
	w.parentOwner = model.SearchOwner{Kind: "issue", Key: parent.Key, Title: "Read the past as it was", Status: "triage"}
	w.child = asOfIssue(t, handler, map[string]any{
		"project": asOfProject, "title": "A child that waits on the blocker", "parent": w.parent,
		"blocked_by": []string{w.other}, "labels": []string{"child"},
	}).Key
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.parent,
		map[string]any{"external_links": []map[string]string{{"url": asOfExternalURL}}}, "alice")
	asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.child+"/claim", map[string]any{})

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

	delivered := decodeBody[model.Message](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/messages", map[string]any{
		"body": "Please check the past reads.", "target": "session:" + asOfListenerSession, "delivery": "btw",
	}, "alice"))
	if len(delivered.Deliveries) != 1 {
		t.Fatalf("the targeted message's deliveries = %+v, want one attempt", delivered.Deliveries)
	}
	if attempt := settledMessageDelivery(t, database, delivered.ID, 1); attempt.State != "sent" {
		t.Fatalf("the targeted message's attempt = %+v, want sent", attempt)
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

	options := []map[string]string{{"label": "Yes"}, {"label": "No"}}
	question := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/asks",
		map[string]any{"question": "Read the issue first?", "options": options})).ID
	asOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+question+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice")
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

func (w *asOfWorld) seedHiddenComment(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	w.hidden = decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.parent+"/comments",
		map[string]any{"body": "The " + asOfSearchWord + " notes its author keeps to herself."}, brokerTestPerson)).ID
	reserveForItsAuthor(t, database, graphstore.KindComment, w.hidden)
}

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

type asOfRead struct {
	target       string
	removed      bool
	missing      bool
	hidden       bool
	resolved     bool
	emptySearch  bool
	fixedSearch  func(caller asOfReader) []asOfFixedSearchHit
	knownMatches func(caller asOfReader) []asOfKnownMatch
}

type asOfFixedSearchHit struct {
	kind    string
	id      string
	rank    float64
	snippet string
	owner   model.SearchOwner
	href    string
}

func (w *asOfWorld) hitOfTheParent(kind, id, snippet string) asOfFixedSearchHit {
	return asOfFixedSearchHit{
		kind: kind, id: id, rank: 0.0014903130101375892, snippet: snippet,
		owner: w.parentOwner, href: "/issues/" + w.parent + "/" + kind + "s/" + id,
	}
}

type asOfKnownMatch struct {
	field string
	kind  string
	id    string
}

type asOfRow struct {
	route  string
	reads  func(w *asOfWorld) []asOfRead
	window func(cut asof.Cut, then, asOf any) []string
}

func asOfOne(target func(w *asOfWorld) string) func(w *asOfWorld) []asOfRead {
	return func(w *asOfWorld) []asOfRead { return []asOfRead{{target: target(w)}} }
}

func asOfSearchReads(path string) func(w *asOfWorld) []asOfRead {
	return func(w *asOfWorld) []asOfRead {
		return []asOfRead{
			{
				target: path + "?" + url.Values{"q": {asOfSearchWord}, "keywords_only": {"true"}}.Encode(),
				hidden: true,
				fixedSearch: func(caller asOfReader) []asOfFixedSearchHit {
					comments := []asOfFixedSearchHit{w.hitOfTheParent("comment", w.threadRoot,
						"The <mark>lighthouse</mark> keeps its first log, corrected before the cut.")}
					if caller.login == brokerTestPerson {
						comments = append(comments, w.hitOfTheParent("comment", w.hidden,
							"The <mark>lighthouse</mark> notes its author keeps to herself."))
					}
					slices.SortFunc(comments, func(a, b asOfFixedSearchHit) int { return strings.Compare(a.id, b.id) })
					return append(comments, asOfFixedSearchHit{
						kind: "document", id: w.handbook, rank: 0.0014903130101375892,
						snippet: "# Handbook\n\nThe <mark>lighthouse</mark> handbook.\n",
						owner: model.SearchOwner{
							Kind: "document", Project: asOfProject, Slug: w.handbookSlug, ArtifactID: w.handbook, Name: "handbook.md",
						},
						href: "/projects/" + asOfProject + "/documents/" + w.handbookSlug + "?q=" + asOfSearchWord,
					})
				},
				knownMatches: func(caller asOfReader) []asOfKnownMatch {
					matches := []asOfKnownMatch{
						{field: "world.threadRoot", kind: "comment", id: w.threadRoot},
						{field: "world.handbook", kind: "document", id: w.handbook},
					}
					if caller.login == brokerTestPerson {
						matches = append(matches, asOfKnownMatch{field: "world.hidden", kind: "comment", id: w.hidden})
					}
					return matches
				},
			},
			{
				target:      path + "?" + url.Values{"q": {asOfTwoWordQuery}, "keywords_only": {"true"}}.Encode(),
				emptySearch: true,
				fixedSearch: func(asOfReader) []asOfFixedSearchHit { return nil },
			},
			{
				target: path + "?" + url.Values{"q": {asOfEditedMessageWord}, "keywords_only": {"true"}}.Encode(),
				fixedSearch: func(asOfReader) []asOfFixedSearchHit {
					return []asOfFixedSearchHit{w.hitOfTheParent("message", w.editedMessage,
						"The draft as edited before the cut: a <mark>plover</mark>.")}
				},
				knownMatches: func(asOfReader) []asOfKnownMatch {
					return []asOfKnownMatch{{field: "world.editedMessage", kind: "message", id: w.editedMessage}}
				},
			},
			{
				target:   path + "?" + url.Values{"q": {asOfResolvedQuestionWord}, "keywords_only": {"true"}}.Encode(),
				resolved: true,
				fixedSearch: func(asOfReader) []asOfFixedSearchHit {
					return []asOfFixedSearchHit{w.hitOfTheParent("ask", w.resolved,
						"Does the <mark>osprey</mark> survey go first? Yes No  ")}
				},
				knownMatches: func(asOfReader) []asOfKnownMatch {
					return []asOfKnownMatch{{field: "world.resolved", kind: "ask", id: w.resolved}}
				},
			},
		}
	}
}

var asOfEqualityRows = []asOfRow{
	{route: "GET /api/v1/issues/{key}", reads: asOfOne(func(w *asOfWorld) string { return "/api/v1/issues/" + w.parent })},
	{route: "GET /api/v1/issues", reads: func(*asOfWorld) []asOfRead {
		return []asOfRead{
			{target: "/api/v1/issues?project=" + asOfProject},
			{target: "/api/v1/issues?advances=" + asOfKeptPriority},
		}
	}},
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
	{route: "GET /api/v1/search", reads: asOfSearchReads("/api/v1/search")},
	{route: "GET /api/v1/search/results", reads: asOfSearchReads("/api/v1/search/results")},
	{route: "GET /api/v1/agents/{session_id}/answers", reads: asOfOne(func(w *asOfWorld) string {
		return "/api/v1/agents/" + asOfListenerSession + "/answers?" + url.Values{"since": {w.since}}.Encode()
	}), window: answersCursorWindow},
	{route: "GET /api/v1/asks/open", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/asks/open?project=" + asOfProject }), window: openAsksWindow},
	{route: "GET /api/v1/inbox", reads: asOfOne(func(*asOfWorld) string { return "/api/v1/inbox?assignee=me" })},
	{route: "GET /api/v2/me/inbox", reads: asOfOne(func(*asOfWorld) string { return "/api/v2/me/inbox" }), window: meInboxWindow},
}

type asOfReader struct {
	name   string
	token  string
	person bool
	login  string
}

type asOfRig struct {
	*brokerTokenRig
	key        *brokerCaller
	statements *markedStatements
}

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

func newAsOfRig(t *testing.T) *asOfRig {
	t.Helper()
	return newTracedAsOfRig(t, testServerOptions{})
}

func newAsOfRigLoggingTo(t *testing.T, logger *slog.Logger) *asOfRig {
	t.Helper()
	return newTracedAsOfRig(t, testServerOptions{logger: logger})
}

func newTracedAsOfRig(t *testing.T, serving testServerOptions) *asOfRig {
	t.Helper()
	statements := &markedStatements{}
	rig := newAsOfRigOn(t, storetest.TracedStore(t, storetest.Open(t), &perRowStatements{shared: statements}), serving)
	rig.statements = statements
	return rig
}

func newAsOfRigOn(t *testing.T, database *store.Store, serving testServerOptions) *asOfRig {
	t.Helper()
	database.TextVersionsReachMargin = asOfReachMargin
	serving.store = database
	serving.envoyURL = newAsOfListener(t)
	serving.testHooks = true
	rig := newBrokerTokenRigOn(t, serving)
	return &asOfRig{brokerTokenRig: rig, key: newBrokerCaller(t)}
}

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

func (r *asOfRig) cutCaller(t *testing.T, cut asof.Cut) asOfReader {
	t.Helper()
	caller := asOfReader{name: "a read-only token that holds person, cut at the cut", token: "asof-cut", person: true, login: brokerTestPerson}
	sayCutToken(t, r.brokerTokenRig, r.key, caller.token, cut)
	return caller
}

func (r *asOfRig) untiedCaller(t *testing.T) asOfReader {
	t.Helper()
	answer := ciphertokentest.NarrowedAnswers(t, r.key.jkt, asOfUntiedSession, time.Now().Add(time.Hour).Unix())["machine-login"]
	answer.Person = brokerTestPerson
	caller := asOfReader{name: "a read-only token of a session no request has tied", token: "asof-untied", person: true, login: brokerTestPerson}
	r.broker.Says(caller.token, answer)
	return caller
}

func (r *asOfRig) read(t *testing.T, caller asOfReader, target string, counted bool) asOfAnswer {
	t.Helper()
	request := r.key.presenting(t, http.MethodGet, target, caller.token, nil)
	if counted {
		request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
	}
	response := r.serve(request)
	if counted {
		awaitBackgroundWrites(t, r.served)
	}
	return asOfAnswer{status: response.Code, header: response.Header().Clone(), body: bytes.Clone(response.Body.Bytes())}
}

type asOfRowStatementsKey struct{}

type perRowStatements struct{ shared *markedStatements }

func (p *perRowStatements) of(ctx context.Context) *markedStatements {
	if row, ok := ctx.Value(asOfRowStatementsKey{}).(*markedStatements); ok {
		return row
	}
	return p.shared
}

func (p *perRowStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return p.of(ctx).TraceQueryStart(ctx, conn, data)
}

func (p *perRowStatements) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	p.of(ctx).TraceQueryEnd(ctx, conn, data)
}

func (p *perRowStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return p.of(ctx).TraceBatchStart(ctx, conn, data)
}

func (p *perRowStatements) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	p.of(ctx).TraceBatchQuery(ctx, conn, data)
}

func (p *perRowStatements) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	p.of(ctx).TraceBatchEnd(ctx, conn, data)
}

func (p *perRowStatements) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return p.of(ctx).TraceCopyFromStart(ctx, conn, data)
}

func (p *perRowStatements) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	p.of(ctx).TraceCopyFromEnd(ctx, conn, data)
}

type asOfRowRig struct {
	*asOfRig
	statements *markedStatements
}

func (r *asOfRig) row() *asOfRowRig {
	return &asOfRowRig{asOfRig: r, statements: &markedStatements{}}
}

func (r *asOfRowRig) read(t *testing.T, caller asOfReader, target string, counted bool) asOfAnswer {
	t.Helper()
	request := r.key.presenting(t, http.MethodGet, target, caller.token, nil)
	if counted {
		request = request.WithContext(context.WithValue(context.WithValue(request.Context(), countedRead{}, true), asOfRowStatementsKey{}, r.statements))
	}
	response := r.serve(request)
	if counted {
		awaitBackgroundWrites(t, r.served)
	}
	return asOfAnswer{status: response.Code, header: response.Header().Clone(), body: bytes.Clone(response.Body.Bytes())}
}

func (r *asOfRig) readAtOnce(t *testing.T, callers []asOfReader, target string) []asOfAnswer {
	t.Helper()
	requests := make([]*http.Request, len(callers))
	for index, caller := range callers {
		requests[index] = r.key.presenting(t, http.MethodGet, target, caller.token, nil)
	}
	answers := make([]asOfAnswer, len(callers))
	var served sync.WaitGroup
	for index, request := range requests {
		served.Go(func() {
			response := r.serve(request)
			answers[index] = asOfAnswer{status: response.Code, header: response.Header().Clone(), body: bytes.Clone(response.Body.Bytes())}
		})
	}
	served.Wait()
	return answers
}

func (r *asOfRig) settle(t *testing.T) {
	t.Helper()
	asOfWrite(t, r.handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
	awaitBackgroundWrites(t, r.served)
	safeHorizon(t, r.served)
}

func (r *asOfRig) cut(t *testing.T) asof.Cut {
	t.Helper()
	return databaseCut(t, r.database)
}

func databaseCut(t *testing.T, database *store.Store) asof.Cut {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return asof.CutAt(now)
}

func databaseClock(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	return databaseCut(t, database).Time()
}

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

func awaitGoClockPast(t *testing.T, reader string, at time.Time) {
	t.Helper()
	testwait.Until(t, "Go's clock, which "+reader+" takes its now from, to pass "+at.Format(time.RFC3339Nano)+" (the clock it read)", func() (time.Time, bool) {
		now := time.Now()
		return now, now.After(at)
	})
}

func withAsOf(t *testing.T, target string, cut asof.Cut) string {
	t.Helper()
	return withAsOfValue(t, target, cut.String())
}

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

func everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T, table []apiRoute) {
	rig := newAsOfRig(t)
	world := seedAsOfWorld(t, rig.handler, rig.database)
	world.seedHiddenComment(t, rig.handler, rig.database)
	world.seedAnsweredThenResolved(t, rig.handler, rig.database)
	callers := rig.callers(t)
	author := slices.IndexFunc(callers, func(caller asOfReader) bool { return caller.login == brokerTestPerson })
	if author < 0 || !slices.ContainsFunc(callers, func(caller asOfReader) bool { return caller.login == asOfOtherPerson }) {
		t.Fatalf("the callers name no %s or no %s, so the comment %s keeps to herself is shown to none of them or hidden from none, and the cut token's reads have no read at the cut to be held to",
			brokerTestPerson, asOfOtherPerson, brokerTestPerson)
	}
	rows := getRowsOf(table)
	rig.settle(t)

	type readKey struct{ row, read, caller int }
	then := map[readKey]asOfAnswer{}
	for rowIndex, row := range asOfEqualityRows {
		for readIndex, read := range row.reads(world) {
			if _, pattern := rows.Handler(httptest.NewRequest(http.MethodGet, read.target, nil)); pattern != row.route {
				t.Fatalf("%s: the read %s reaches %q, not the row's route", row.route, read.target, pattern)
			}
			answers := rig.readAtOnce(t, callers, read.target)
			for callerIndex, caller := range callers {
				answer := answers[callerIndex]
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
	cutCaller := rig.cutCaller(t, cut)
	fillTextVersionsPast(t, rig.database, cut)
	type recordedRead struct {
		answer     asOfAnswer
		statements []string
	}
	searchBeforeWrites := map[readKey]recordedRead{}
	searchCallers := append(slices.Clone(callers), cutCaller)
	for rowIndex, row := range asOfEqualityRows {
		if !asOfSearchRoutes[row.route] {
			continue
		}
		for readIndex, read := range row.reads(world) {
			for callerIndex, caller := range searchCallers {
				rig.statements.take()
				target := read.target
				if callerIndex < len(callers) {
					target = withAsOf(t, target, cut)
				}
				answer := rig.read(t, caller, target, true)
				searchBeforeWrites[readKey{rowIndex, readIndex, callerIndex}] = recordedRead{
					answer: answer, statements: rig.statements.take(),
				}
			}
		}
	}
	awaitDatabasePast(t, rig.database, cut.Time())
	world.writeAfterTheCut(t, rig.handler)
	rig.settle(t)
	fillTextVersionsPast(t, rig.database, cut)
	awaitDatabasePast(t, rig.database, cut.Time().Add(time.Second))
	untied := rig.untiedCaller(t)
	first := asOfEqualityRows[0].reads(world)[0]
	rig.statements.take()
	if answer := rig.read(t, untied, withAsOf(t, first.target, cut), true); answer.status != http.StatusOK {
		t.Fatalf("%s as %s, %s: status %d, want 200: %s", asOfEqualityRows[0].route, untied.name, first.target, answer.status, abbreviateAnswer(answer.body))
	}
	statements := rig.statements.take()
	if !slices.ContainsFunc(statements, func(statement string) bool {
		return strings.Contains(strings.ToLower(statement), "insert into session_owners")
	}) {
		t.Fatalf("%s as %s: the as_of read sent no insert into session_owners among its %d statements, want its session's tie", asOfEqualityRows[0].route, untied.name, len(statements))
	}
	scanAll := func(string) bool { return true }
	if probe := append(slices.Clone(statements), asOfWriteProbes...); !slices.Equal(asOfReadWrites(probe), asOfReadWritesOf(probe, scanAll)) {
		t.Fatalf("the scan that skips the statements asOfMayWrite rules out found\n  %s\nand the scan of every statement\n  %s",
			strings.Join(asOfReadWrites(probe), "\n  "), strings.Join(asOfReadWritesOf(probe, scanAll), "\n  "))
	}
	if problems := asOfReadWrites(statements); len(problems) > 0 {
		t.Errorf("%s as %s, %s:\n  %s", asOfEqualityRows[0].route, untied.name, first.target, strings.Join(problems, "\n  "))
	}
	t.Logf("the cut is %s; %d rows, %d callers and the token cut at the cut; the comment %s reserved for %s",
		cut, len(asOfEqualityRows), len(callers), world.hidden, brokerTestPerson)

	reading := make(chan struct{}, asOfRouteReaders)
	for rowIndex, row := range asOfEqualityRows {
		t.Run(row.route, func(t *testing.T) {
			t.Parallel()
			reading <- struct{}{}
			defer func() { <-reading }()
			rig := rig.row()
			moved := false
			for readIndex, read := range row.reads(world) {
				for callerIndex, caller := range callers {
					atTheCut := then[readKey{rowIndex, readIndex, callerIndex}]
					moved = moved || movedSinceTheCut(atTheCut, rig.read(t, caller, read.target, false))
					rig.statements.take()
					answer := rig.read(t, caller, withAsOf(t, read.target, cut), true)
					statements := rig.statements.take()
					if asOfSearchRoutes[row.route] {
						before := searchBeforeWrites[readKey{rowIndex, readIndex, callerIndex}]
						checkSearchAtCut(t, row.route, cut, world, read, caller, "before the later writes", before.answer, before.statements)
						checkSearchAtCut(t, row.route, cut, world, read, caller, "after the later writes", answer, statements)
						continue
					}
					comparison := asOfComparison{route: row.route, cut: cut, world: world, window: row.window, removed: read.removed}
					problems := comparison.problems(atTheCut, answer)
					problems = append(problems, asOfReadWrites(statements)...)
					if problem := world.hiddenShown(read, caller, answer); problem != "" {
						problems = append(problems, "as of the cut, "+problem)
					}
					if problem := world.resolvedAnswerShown(read, answer); problem != "" {
						problems = append(problems, "as of the cut, "+problem)
					}
					if len(problems) > 0 {
						t.Errorf("%s as %s, %s:\n  %s", row.route, caller.name, read.target, strings.Join(problems, "\n  "))
					}
				}
				rig.statements.take()
				answer := rig.read(t, cutCaller, read.target, true)
				statements := rig.statements.take()
				if asOfSearchRoutes[row.route] {
					before := searchBeforeWrites[readKey{rowIndex, readIndex, len(callers)}]
					checkSearchAtCut(t, row.route, cut, world, read, cutCaller, "before the later writes with a cut token", before.answer, before.statements)
					checkSearchAtCut(t, row.route, cut, world, read, cutCaller, "after the later writes with a cut token", answer, statements)
					continue
				}
				comparison := asOfComparison{route: row.route, cut: cut, world: world, window: row.window, removed: read.removed}
				problems := comparison.problems(then[readKey{rowIndex, readIndex, author}], answer)
				problems = append(problems, asOfReadWrites(statements)...)
				if problem := world.resolvedAnswerShown(read, answer); problem != "" {
					problems = append(problems, "with the token cut at the cut, "+problem)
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

const asOfRouteReaders = 4

func (w *asOfWorld) hiddenShown(read asOfRead, caller asOfReader, answer asOfAnswer) string {
	if !read.hidden || (caller.login != brokerTestPerson && caller.login != asOfOtherPerson) {
		return ""
	}
	var page displaymodel.SearchResponse
	if err := json.Unmarshal(answer.body, &page); answer.status != http.StatusOK || err != nil {
		return fmt.Sprintf("the search answered %d %s (%v), want 200 with a page of hits", answer.status, abbreviateAnswer(answer.body), err)
	}
	shown := slices.ContainsFunc(page.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "comment" && hit.ID == w.hidden })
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

var searchAnswerFreshMembers = []string{"took_ms", "search_id"}

func dropFreshSearchMembers(docs ...any) {
	for _, member := range searchAnswerFreshMembers {
		for _, doc := range docs {
			dropMember(doc, []string{member})
		}
	}
}

func (w *asOfWorld) resolvedAnswerShown(read asOfRead, answer asOfAnswer) string {
	if !read.resolved || answer.status != http.StatusOK {
		return ""
	}
	var page displaymodel.SearchResponse
	if err := json.Unmarshal(answer.body, &page); err != nil {
		return fmt.Sprintf("the search answered %s (%v), want a page of hits", abbreviateAnswer(answer.body), err)
	}
	index := slices.IndexFunc(page.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "ask" && hit.ID == w.resolved })
	if index < 0 {
		return fmt.Sprintf("the answer lacks the ask %s, whose question holds %q: %s", w.resolved, asOfResolvedQuestionWord, abbreviateAnswer(answer.body))
	}
	if snippet := page.Results[index].Snippet; strings.Contains(strings.ToLower(snippet), asOfResolvedAnswerWord) {
		return fmt.Sprintf("the snippet of the ask %s, which was resolved after it was answered, shows %q, a word of its answer: %q",
			w.resolved, asOfResolvedAnswerWord, snippet)
	}
	return ""
}

func checkSearchAtCut(t *testing.T, route string, cut asof.Cut, world *asOfWorld, read asOfRead, caller asOfReader, phase string, answer asOfAnswer, statements []string) {
	t.Helper()
	problems := fixedSearchProblems(route, cut, world, read, caller, answer)
	problems = append(problems, asOfReadWrites(statements)...)
	if problem := world.hiddenShown(read, caller, answer); problem != "" {
		problems = append(problems, problem)
	}
	if problem := world.resolvedAnswerShown(read, answer); problem != "" {
		problems = append(problems, problem)
	}
	if len(problems) > 0 {
		t.Errorf("%s as %s, %s (%s):\n  %s", route, caller.name, read.target, phase, strings.Join(problems, "\n  "))
	}
}

func checkFixedSearchKnownMatches(read asOfRead, caller asOfReader, fixed []asOfFixedSearchHit) []string {
	if read.emptySearch {
		return nil
	}
	var known []asOfKnownMatch
	if read.knownMatches != nil {
		known = read.knownMatches(caller)
	}
	if len(known) == 0 {
		return []string{fmt.Sprintf("the fixed answer for %s names no known match to hold", read.target)}
	}
	var problems []string
	for _, match := range known {
		if match.id == "" {
			problems = append(problems, fmt.Sprintf("the known match %s for %s has an empty id", match.field, read.target))
			continue
		}
		if !slices.ContainsFunc(fixed, func(hit asOfFixedSearchHit) bool { return hit.kind == match.kind && hit.id == match.id }) {
			problems = append(problems, fmt.Sprintf("the fixed answer for %s holds no hit of %s (%s %s): a fixed answer for a read that matches at the cut must hold its known match",
				read.target, match.field, match.kind, match.id))
		}
	}
	return problems
}

func fixedSearchProblems(route string, cut asof.Cut, world *asOfWorld, read asOfRead, caller asOfReader, answer asOfAnswer) []string {
	if read.fixedSearch == nil {
		return []string{fmt.Sprintf("the search read %s has no fixed answer", read.target)}
	}
	fixed := read.fixedSearch(caller)
	problems := checkFixedSearchKnownMatches(read, caller, fixed)
	if answer.status != http.StatusOK {
		return append(problems, fmt.Sprintf("answers %d %s as of the cut, want 200", answer.status, abbreviateAnswer(answer.body)))
	}
	if named := answer.header.Get(contracts.DispatchAsOfHeader); named != cut.String() {
		problems = append(problems, fmt.Sprintf("its %s header is %q, want the cut %s", contracts.DispatchAsOfHeader, named, cut))
	}
	absent := absentPointers(answer.header.Get(contracts.DispatchAsOfAbsentHeader))
	if err := asof.ValidAbsent(route, declaredAbsent(route), absent); err != nil {
		problems = append(problems, "it names a field absent that the plan's list does not hold: "+err.Error())
	}
	doc, err := decodeAsOfBody(answer.body)
	if err != nil {
		return append(problems, fmt.Sprintf("its body is not JSON (%v): %s", err, abbreviateAnswer(answer.body)))
	}
	problems = append(problems, (asOfComparison{world: world}).deletedBodies(doc)...)
	problems = append(problems, absentButGiven(doc, absent)...)
	root, ok := doc.(map[string]any)
	if !ok {
		return append(problems, "its body is not a search response object")
	}
	for _, member := range []string{"total", "reachable"} {
		if want := json.Number(strconv.Itoa(len(fixed))); root[member] != want {
			problems = append(problems, fmt.Sprintf("/%s is %v as of the cut, want %s", member, root[member], want))
		}
	}
	var page displaymodel.SearchResponse
	if err := json.Unmarshal(answer.body, &page); err != nil {
		return append(problems, fmt.Sprintf("decode search answer (%v): %s", err, abbreviateAnswer(answer.body)))
	}
	if page.TotalCapped {
		problems = append(problems, "/total_capped is true as of the cut, want false")
	}
	if page.Query.Broadened {
		problems = append(problems, "/query/broadened is true as of the cut, want false")
	}
	if len(page.Results) != len(fixed) {
		return append(problems, fmt.Sprintf("/results holds %d hits as of the cut, want %d: %s", len(page.Results), len(fixed), abbreviateAnswer(answer.body)))
	}
	for index, want := range fixed {
		got := page.Results[index]
		if got.Kind != want.kind || got.ID != want.id {
			problems = append(problems, fmt.Sprintf("/results/%d is %s %s as of the cut, want %s %s", index, got.Kind, got.ID, want.kind, want.id))
		}
		if got.Rank != want.rank {
			problems = append(problems, fmt.Sprintf("/results/%d/rank is %s as of the cut, want %s",
				index, strconv.FormatFloat(got.Rank, 'g', -1, 64), strconv.FormatFloat(want.rank, 'g', -1, 64)))
		}
		if got.Snippet != want.snippet {
			problems = append(problems, fmt.Sprintf("/results/%d/snippet is %q as of the cut, want %q", index, got.Snippet, want.snippet))
		}
		if got.Owner != want.owner {
			problems = append(problems, fmt.Sprintf("/results/%d/owner is %+v as of the cut, want %+v", index, got.Owner, want.owner))
		}
		if got.Href != want.href {
			problems = append(problems, fmt.Sprintf("/results/%d/href is %q as of the cut, want %q", index, got.Href, want.href))
		}
	}
	return problems
}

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

func servedAtTheCut(route string, read asOfRead, caller asOfReader, answer asOfAnswer) string {
	needsPerson := slices.Contains(callerRuleScopes(declared(route).Caller), model.ScopePerson)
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

type asOfAnswer struct {
	status int
	header http.Header
	body   []byte
}

var (
	asOfWriteTable = regexp.MustCompile(`(?is)\b(?:insert\s+into|delete\s+from|merge\s+into|truncate(?:\s+table)?)\s+"?([a-z_][a-z0-9_."]*)` +
		`|\bupdate\s+(?:only\s+)?"?([a-z_][a-z0-9_."]*)"?(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)?\s+set\b`)
	lastUsedAtOnly = regexp.MustCompile(`(?is)^\s*update\s+agent_tokens\s+set\s+last_used_at\s*=\s*now\(\)\s+where\b`)
)

var asOfWriteWords = []string{"insert", "delete", "merge", "truncate", "update"}

var asOfWriteProbes = []string{
	`INSERT INTO "public"."events" (id) values (1)`, "with x as (delete from comments where true) select 1",
	"merge into Issues using y on true when matched then do nothing", "truncate table asks", "TRUNCATE artifacts",
	"update only projects as p set name = 'x'", "UPDATE agent_tokens set last_used_at = now() where id = 1",
	"inſert into ſessions (id) values (1)", "select 'an update of the inserts' from issues", "select 1",
}

func asOfMayWrite(statement string) bool {
	lower := strings.ToLower(statement)
	return strings.Contains(lower, "ſ") || slices.ContainsFunc(asOfWriteWords, func(word string) bool { return strings.Contains(lower, word) })
}

func asOfReadWrites(statements []string) []string {
	return asOfReadWritesOf(statements, asOfMayWrite)
}

func asOfReadWritesOf(statements []string, scanned func(string) bool) []string {
	allowed := map[string]bool{"dpop_proofs": true, "text_trees": true, "route_roster": true, "search_records": true}
	var problems []string
	proofSpent := false
	for _, statement := range statements {
		if !scanned(statement) {
			continue
		}
		for _, match := range asOfWriteTable.FindAllStringSubmatch(statement, -1) {
			table := strings.ToLower(strings.ReplaceAll(match[1]+match[2], `"`, ""))
			if dot := strings.LastIndexByte(table, '.'); dot >= 0 {
				table = table[dot+1:]
			}
			proofSpent = proofSpent || table == "dpop_proofs"
			tie := table == "session_owners" && strings.HasPrefix(strings.ToLower(match[0]), "insert")
			if allowed[table] || tie || (table == "agent_tokens" && lastUsedAtOnly.MatchString(statement)) {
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

type asOfComparison struct {
	route   string
	cut     asof.Cut
	world   *asOfWorld
	window  func(cut asof.Cut, then, asOf any) []string
	removed bool
}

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
	if err := asof.ValidAbsent(c.route, declaredAbsent(c.route), absent); err != nil {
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
	if difference, found := firstDifference("", thenDoc, asOfDoc); found {
		problems = append(problems, difference)
	}
	return problems
}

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

func absentPointers(header string) []string {
	var pointers []string
	for _, pointer := range strings.Split(header, ",") {
		if pointer = strings.TrimSpace(pointer); pointer != "" {
			pointers = append(pointers, pointer)
		}
	}
	return pointers
}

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

func pointerJoin(path, key string) string {
	return path + "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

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

var asOfSearchRoutes = map[string]bool{"GET /api/v1/search": true, "GET /api/v1/search/results": true}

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

func eventPayload(object map[string]any) (map[string]any, string) {
	kind, _ := object["type"].(string)
	if _, carries := refs.EventPostKinds[kind]; !carries {
		return nil, ""
	}
	payload, _ := object["payload"].(map[string]any)
	id, _ := payload["id"].(string)
	return payload, id
}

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

func isPostObject(object map[string]any) bool {
	_, author := object["author"]
	_, body := object["body"]
	_, deletedAt := object["deleted_at"]
	return author && (body || deletedAt)
}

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

func frozenPreview(relative []string) bool {
	return slices.Equal(relative, []string{"payload", "reply_body"}) || slices.Equal(relative, []string{"payload", "reply_block", "text"})
}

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

func answersCursorWindow(_ asof.Cut, then, asOf any) []string {
	var problems []string
	asOfRoot, _ := asOf.(map[string]any)
	if cursor, held := asOfRoot["cursor"]; held {
		problems = append(problems, fmt.Sprintf("/cursor is %s as of the cut, want none: a read at a cut answers no cursor", abbreviateValue(cursor)))
	}
	thenRoot, _ := then.(map[string]any)
	if _, held := thenRoot["cursor"]; !held {
		problems = append(problems, "/cursor is not in the answer at the cut, a read of the present that names no max_chars, which carries one")
	}
	dropMember(then, []string{"cursor"})
	return problems
}

func meInboxWindow(_ asof.Cut, then, asOf any) []string {
	var problems []string
	if root, _ := asOf.(map[string]any); root != nil {
		items, _ := root["items"].([]any)
		for index, element := range items {
			if entry, _ := element.(map[string]any); entry["kind"] != "ask" {
				problems = append(problems, fmt.Sprintf("/items/%d is a %v entry as of the cut, want ask entries alone: no record gives a thread at the cut", index, entry["kind"]))
			}
		}
	}
	if root, _ := then.(map[string]any); root != nil {
		items, _ := root["items"].([]any)
		asks := make([]any, 0, len(items))
		for _, element := range items {
			if entry, _ := element.(map[string]any); entry["kind"] == "ask" {
				asks = append(asks, element)
			}
		}
		root["items"] = asks
	}
	return problems
}

func namesInstant(raw string, instant time.Time) bool {
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	return err == nil && parsed.Equal(instant)
}

func firstDifference(path string, want, got any) (string, bool) {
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
				return fmt.Sprintf("%s is not in the answer as of the cut, and was %s at the cut", member, abbreviateValue(wantMember)), true
			case !wantHeld:
				return fmt.Sprintf("%s is %s as of the cut, and was not in the answer at the cut", member, abbreviateValue(gotMember)), true
			}
			if difference, found := firstDifference(member, wantMember, gotMember); found {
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
			if difference, found := firstDifference(pointerJoin(path, strconv.Itoa(index)), wanted[index], gotArray[index]); found {
				return difference, true
			}
		}
		if len(wanted) != len(gotArray) {
			return fmt.Sprintf("%s holds %d elements as of the cut, and held %d at the cut", orRoot(path), len(gotArray), len(wanted)), true
		}
		return "", false
	}
	if reflect.DeepEqual(want, got) {
		return "", false
	}
	return fmt.Sprintf("%s is %s as of the cut, and was %s at the cut", orRoot(path), abbreviateValue(got), abbreviateValue(want)), true
}

func orRoot(path string) string {
	if path == "" {
		return "the answer"
	}
	return path
}

func abbreviateValue(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return abbreviateAnswer(encoded)
}

func abbreviateAnswer(body []byte) string {
	const most = 240
	text := strings.TrimSpace(string(body))
	if len(text) <= most {
		return text
	}
	return text[:most] + fmt.Sprintf("… (%d bytes)", len(text))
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
// before now, and refuses one a second more than seven days before the cut 400.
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
		if len(sent.Deliveries) != 1 {
			t.Fatalf("the message %q's deliveries = %+v, want one attempt", body, sent.Deliveries)
		}
		if attempt := settledMessageDelivery(t, database, sent.ID, 1); attempt.State != "sent" {
			t.Fatalf("the message %q's attempt = %+v, want sent", body, attempt)
		}
		return sent.ID
	}
	open := decodeBody[model.Ask](t, asOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Is the window counted from the cut?"})).ID
	before := send("Sent before the cut.")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	past := cut.Time().Add(time.Second)
	awaitDatabasePast(t, database, past)
	awaitGoClockPast(t, "the answers read", past)
	send("Sent after the cut.")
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
// order (refuseThreadPageAtCut), before the list parses the page. A page whose
// limit the present refuses 400 INVALID_QUERY is refused at the cut for its order all the same.
// The same list at the cut with no order answers
// 200.
func TestAPastTimeThreadListRefusesAPageOfThreads(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const project = "ASOP"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "The thread pages"}, "alice")
	issue := asOfIssue(t, handler, map[string]any{"project": project, "title": "An issue whose threads are paged"})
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
				past := listRead(t, handler, withAsOf(t, target, cut), listReadOptions{})
				var refusal refusalAnswer
				_ = json.Unmarshal(past.Body.Bytes(), &refusal)
				if past.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, "order: ") {
					t.Errorf("%s as of the cut: status=%d body=%s, want 400 %s naming order",
						target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed)
				}
			}
			if past := listRead(t, handler, withAsOf(t, base, cut), listReadOptions{}); past.Code != http.StatusOK {
				t.Errorf("%s as of the cut: status=%d body=%s, want 200: the list with no order answers at a cut", base, past.Code, past.Body.String())
			}
		})
	}
}
