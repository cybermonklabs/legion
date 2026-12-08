package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A write whose markdown spells a carriage return as a character reference, &#13;, holds that CR
// in the document's tree, which pmdoc.LineFeeds, a rewrite of raw bytes, leaves there. pmdoc's
// readers of stored text read a raw lone CR as a line ending, so no such write stores one: a list
// item's and a quote's paragraph, a link's title and an image's alt and title keep the CR as a
// character reference, which every reader of stored text decodes to the CR the write meant, as a
// spec seeding the document, an upload making a new document or a new version, an insert and a
// replace in text store it. An ask block's question and option, which settlement copies out of the
// tree into the ask's row and never through the renderer, store no raw lone CR either: the row
// holds a line feed, or the reference, where the block holds the CR.
func TestDocumentEntityWritesDoNotStoreLoneCR(t *testing.T) {
	t.Parallel()
	handler, database := blockAskHandler(t)
	projects := 0
	issue := func(t *testing.T, spec string) (key, artifactID string) {
		t.Helper()
		projects++
		created := createInteractionIssue(t, handler, fmt.Sprintf("CR%c%c", 'A'+projects/26, 'A'+projects%26), "a carriage return as a reference", spec)
		return created.Key, created.PrimaryArtifactID
	}
	ok := func(t *testing.T, response *httptest.ResponseRecorder, what string) {
		t.Helper()
		if response.Code != http.StatusOK && response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
	}
	upload := func(t *testing.T, key, content string) string {
		t.Helper()
		path := "/api/v1/issues/" + key + "/artifacts"
		response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"name": "notes.md", "content": content, "precondition": uploadBaseNamed(t, handler, path, "notes.md"),
		}, "alice")
		ok(t, response, "upload")
		return decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, response).Artifact.ID
	}
	latestText := func(t *testing.T, artifactID string) string {
		t.Helper()
		return versionText(t, database, artifactID, latestVersion(t, database, artifactID).Number)
	}
	const document = "- a&#13;b\n\n> c&#13;d\n\n[e](u \"f&#13;g\") and ![h&#13;i](u \"j&#13;k\")\n"
	for _, entry := range []struct {
		name  string
		write func(t *testing.T) (artifactID, want string)
	}{
		{"a spec seeding the document", func(t *testing.T) (string, string) {
			_, artifactID := issue(t, document)
			return artifactID, document
		}},
		{"an upload making a new document", func(t *testing.T) (string, string) {
			key, _ := issue(t, "Intro.\n")
			return upload(t, key, document), document
		}},
		{"an upload making a new version", func(t *testing.T) (string, string) {
			key, _ := issue(t, "Intro.\n")
			upload(t, key, "First.\n")
			return upload(t, key, document), document
		}},
		{"an insert", func(t *testing.T) (string, string) {
			_, artifactID := issue(t, "Intro.\n")
			ok(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": document}},
			}, "alice"), "insert")
			return artifactID, "Intro.\n\n" + document
		}},
		{"a replace in text", func(t *testing.T) (string, string) {
			_, artifactID := issue(t, "Intro.\n\nBody.\n")
			ok(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": "x&#13;y"}},
			}, "alice"), "replace")
			return artifactID, "Intro.\n\nx&#13;y\n"
		}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			artifactID, want := entry.write(t)
			pmdoctest.RequireStoredWithoutLoneCR(t, latestText(t, artifactID), want)
		})
	}
	t.Run("an ask block's question and option", func(t *testing.T) {
		key, artifactID := issue(t, "Context\n")
		blockID := "carriage-" + strings.ToLower(key)
		block := ":::ask{#" + blockID + " urgency=\"high\" multiple=\"false\"}\nWhich a&#13;b?\n\n" +
			"- REST: c&#13;d\n- gRPC: Adds streaming\n:::\n"
		ok(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
			"actor": sessionActor(),
			"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": block}},
		}), "write the ask block")
		t.Run("the document", func(t *testing.T) {
			pmdoctest.RequireStoredWithoutLoneCR(t, latestText(t, artifactID), "Context\n\n"+block)
		})
		t.Run("the ask's row", func(t *testing.T) {
			ask := testwait.Until(t, fmt.Sprintf("settlement to write the row of ask block %q", blockID), func() (model.Ask, bool) {
				listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/asks?state=all", nil, "alice")
				if listed.Code != http.StatusOK {
					t.Fatalf("list asks: status=%d body=%s", listed.Code, listed.Body.String())
				}
				for _, ask := range decodeBody[[]model.Ask](t, listed) {
					if ask.BlockID != nil && *ask.BlockID == blockID {
						return ask, true
					}
				}
				return model.Ask{}, false
			})
			requireCRKept(t, "the ask's question", ask.Question, "Which a\rb?")
			if len(ask.Options) != 2 {
				t.Fatalf("the ask's row holds the options %#v, want the block's two", ask.Options)
			}
			requireCRKept(t, "the REST option's description", ask.Options[0].Description, "c\rd")
		})
	})
}

// A text a caller writes with a lone carriage return is stored with a line feed there, as a
// message's and a comment's body are (TestAMessageAndACommentBodyAreStoredWithLineFeeds), on the
// writes that store a caller's text through neither of those: a free-standing ask's question and
// an option's description (openAsk), a broadcast's body and each recipient's copy of it
// (sendBroadcast), and a session's reply to a message's delivery (answerMessageDelivery) and to a
// comment's mention (answerCommentDelivery). Each is written through /api/v1 and through /api/v2,
// whose routes hand the text to that one writer.
func TestBodyWritesStoreLineFeeds(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	key := createInteractionIssue(t, handler, "CRBODY", "Line feeds of a body", "Intro.\n").Key
	const body = "One\rtwo."
	session := map[string]any{"kind": "session", "id": "s1"}
	created := func(t *testing.T, response *httptest.ResponseRecorder, what string) string {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	storedBody := func(t *testing.T, query, id string) string {
		t.Helper()
		var stored string
		if err := database.Pool.QueryRow(t.Context(), query, id).Scan(&stored); err != nil {
			t.Fatalf("read the stored body of %s: %v", id, err)
		}
		return stored
	}
	for _, routes := range []struct{ prefix, replies string }{{"/api/v1", "reply"}, {"/api/v2", "replies"}} {
		t.Run("a free-standing ask through "+routes.prefix, func(t *testing.T) {
			id := created(t, dispatchRequest(t, handler, http.MethodPost, routes.prefix+"/issues/"+key+"/asks", map[string]any{
				"question": "Which one\rships first?",
				"options":  []map[string]string{{"label": "One", "description": "Ship\rnow"}, {"label": "Two"}},
			}, "alice"), "open the ask")
			ask := readBlockAsk(t, handler, id)
			requireLineFeeds(t, "the ask's question", ask.Question, "Which one\rships first?")
			if len(ask.Options) != 2 {
				t.Fatalf("the ask's row holds the options %#v, want the two written", ask.Options)
			}
			requireLineFeeds(t, "option One's description", ask.Options[0].Description, "Ship\rnow")
		})
		t.Run("a broadcast through "+routes.prefix, func(t *testing.T) {
			id := created(t, keyedRequest(t, handler, http.MethodPost, routes.prefix+"/broadcasts", map[string]any{
				"body": body, "delivery": "btw", "session_ids": []string{"s1"},
			}, "alice", uuid.NewString()), "send the broadcast")
			broadcast := awaitBroadcastDeliveries(t, handler, id)
			requireLineFeeds(t, "the broadcast's body", broadcast.Body, body)
			if len(broadcast.Recipients) != 1 {
				t.Fatalf("the broadcast's recipients = %#v, want s1", broadcast.Recipients)
			}
			requireLineFeeds(t, "s1's copy of the broadcast", broadcast.Recipients[0].Message.Body, body)
		})
		t.Run("a reply to a message's delivery through "+routes.prefix, func(t *testing.T) {
			message := createIssueMessage(t, handler, key, map[string]any{
				"body": "Ship tonight?", "target": "session:s1", "delivery": "btw",
			}, "alice")
			id := created(t, bearerRequest(t, handler, http.MethodPost, routes.prefix+"/messages/"+message.ID+"/"+routes.replies, map[string]any{
				"actor": session, "attempt": 1, "body": body,
			}), "the session's reply")
			requireLineFeeds(t, "the reply's body", storedBody(t, `select body from messages where id = $1`, id), body)
		})
		t.Run("a reply to a comment's mention through "+routes.prefix, func(t *testing.T) {
			comment := decodeMentionedComment(t, postMentionedComment(t, handler, key, map[string]any{
				"body": "Can this ship?", "delivery": "btw", "mentions": []map[string]any{{"target": "session:s1"}},
			}))
			settledCommentDeliveries(t, database, comment.ID)
			id := created(t, bearerRequest(t, handler, http.MethodPost, routes.prefix+"/comments/"+comment.ID+"/"+routes.replies, map[string]any{
				"actor": session, "attempt": 1, "body": body,
			}), "the session's reply")
			requireLineFeeds(t, "the reply's body", storedBody(t, `select body from comments where id = $1`, id), body)
		})
	}
}

// A text a caller writes with a lone carriage return into a field that a reader of stored text
// reads as markdown is stored with a line feed there, as a body is (TestBodyWritesStoreLineFeeds):
// a priority's description, written and edited, the description an edit names in expected read
// the same way; a result's reading; a review's reason, in the review's row and in the answer of
// the approval request it answers; the reason of the review an approval request's answer writes;
// an approval request's summary, in the request's question, the same summary sent again still a
// retry; a resolution's reason and a decline's note, the same state written again through /api/v2
// changing nothing, over a reason an earlier write stored with its carriage returns too; the
// reason an issue is not architectural, written and edited; a lens's verdict and findings, a
// finding added to a lens, a risk's heading and a constraint's standard and measurement; and a
// question's words. Each is written through /api/v1, and through /api/v2 where both serve it, whose
// routes hand the text to one handler body.
func TestMarkdownFieldWritesStoreLineFeeds(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	handler, database := rig.handler, rig.database
	const sent, again = "One\rtwo.", "Three\rfour."
	projects := 0
	issue := func(t *testing.T) (key, artifactID string) {
		t.Helper()
		projects++
		created := createInteractionIssue(t, handler, fmt.Sprintf("CR%c%c", 'A'+projects/26, 'A'+projects%26), "Line feeds of a field", "A spec\n")
		return created.Key, created.PrimaryArtifactID
	}
	answered := func(t *testing.T, response *httptest.ResponseRecorder, status int, what string) *httptest.ResponseRecorder {
		t.Helper()
		if response.Code != status {
			t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
		}
		return response
	}
	post := func(t *testing.T, path string, body map[string]any, what string) *httptest.ResponseRecorder {
		t.Helper()
		return answered(t, dispatchRequest(t, handler, http.MethodPost, path, body, "alice"), http.StatusCreated, what)
	}
	idOf := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	stored := func(t *testing.T, what, query string, args ...any) string {
		t.Helper()
		var text string
		if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&text); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return text
	}
	attribute := func(t *testing.T, kind, id, name string) string {
		t.Helper()
		node, held, err := graphstore.ReadNode(t.Context(), database.Pool, kind, id)
		if err != nil || !held {
			t.Fatalf("read the %s %s: held %t, %v", kind, id, held, err)
		}
		text, _ := node.Attributes[name].(string)
		return text
	}
	lens := func(t *testing.T, body map[string]any) lensInvoked {
		t.Helper()
		body["on"] = rig.spec
		return decodeBody[lensInvoked](t, post(t, "/api/v1/issues/"+rig.issue+"/lenses", body, "invoke a lens"))
	}
	findingText := func(t *testing.T, id string) string {
		t.Helper()
		return stored(t, "the finding's text", `
			select to_id from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4
			order by seq desc limit 1`, refs.BlockNodeKind, id, graphstore.AttributeText, graphstore.KindValue)
	}

	writePriority := func(t *testing.T, prefix string) {
		id := idOf(t, post(t, prefix+"/priorities", map[string]any{
			"title": "Line feeds of a description, " + strings.TrimPrefix(prefix, "/api/"), "description": sent,
		}, "create the priority"))
		requireLineFeeds(t, "the written description", readTestPriority(t, handler, id).Description, sent)
		answered(t, dispatchRequest(t, handler, http.MethodPatch, prefix+"/priorities/"+id, map[string]any{
			"description": again,
		}, "alice"), http.StatusOK, "edit the description")
		requireLineFeeds(t, "the edited description", readTestPriority(t, handler, id).Description, again)
		// The writer's own write, named as the writer sent it, is the description an edit goes over.
		answered(t, dispatchRequest(t, handler, http.MethodPatch, prefix+"/priorities/"+id, map[string]any{
			"description": sent, "expected": map[string]any{"description": again},
		}, "alice"), http.StatusOK, "edit the description over the writer's own")
		requireLineFeeds(t, "the description edited over the writer's own", readTestPriority(t, handler, id).Description, sent)
	}
	recordReading := func(t *testing.T, prefix string) {
		key, _ := issue(t)
		uploadDocument(t, handler, "/api/v1/issues/"+key, "verification.md", twoChecks)
		body := resultBody("k1", "pass", headCommit, map[string]any{"observed": sent})
		delete(body, "role")
		recorded := decodeBody[recordedResult](t, post(t, prefix+"/issues/"+key+"/results", body, "record the result"))
		requireLineFeeds(t, "the result's reading", stored(t, "the result's reading",
			`select observed from check_results where id = $1::uuid`, recorded.Result.ID), sent)
	}
	reviewReason := func(t *testing.T, prefix string) {
		_, artifactID := issue(t)
		askID := openApprovalAsk(t, handler, artifactID)
		review := idOf(t, post(t, prefix+"/artifacts/"+artifactID+"/reviews", map[string]any{
			"state": "changes_requested", "reason": sent,
		}, "review the spec"))
		requireLineFeeds(t, "the review's reason", stored(t, "the review's reason",
			`select reason from artifact_reviews where id = $1::uuid`, review), sent)
		answer := readBlockAsk(t, handler, askID).Answer
		if answer == nil || answer.Text == nil {
			t.Fatalf("the approval request the review answers holds the answer %+v, want the review's reason", answer)
		}
		requireLineFeeds(t, "the approval request's answer", *answer.Text, sent)
	}
	answerApproval := func(t *testing.T, prefix string) {
		_, artifactID := issue(t)
		askID := openApprovalAsk(t, handler, artifactID)
		body := map[string]any{
			"selected": []string{docs.ApprovalOptionRequestChanges}, "text": sent,
			"expected_edited_at": readBlockAsk(t, handler, askID).EditedAt,
		}
		method, path := http.MethodPost, prefix+"/asks/"+askID+"/answer"
		if prefix == "/api/v2" {
			method, path, body["state"] = http.MethodPut, prefix+"/asks/"+askID+"/state", "answered"
		}
		answered(t, dispatchRequest(t, handler, method, path, body, "alice"), http.StatusOK, "answer the approval request")
		requireLineFeeds(t, "the reason of the review the answer wrote", stored(t, "the review's reason",
			`select reason from artifact_reviews where ask_id = $1::uuid`, askID), sent)
	}
	requestSummary := func(t *testing.T, prefix string) {
		_, artifactID := issue(t)
		request := func(status int, what string) *httptest.ResponseRecorder {
			t.Helper()
			return answered(t, sessionRequest(t, handler, http.MethodPost, prefix+"/artifacts/"+artifactID+"/approval-requests", map[string]any{
				"actor": sessionActor(), "summary": sent,
			}), status, what)
		}
		askID := decodeBody[struct {
			Ask struct {
				ID string `json:"id"`
			} `json:"ask"`
		}](t, request(http.StatusCreated, "request approval")).Ask.ID
		summary, err := docs.ApprovalAskSummary(readBlockAsk(t, handler, askID))
		if err != nil {
			t.Fatalf("read the summary of approval request %s: %v", askID, err)
		}
		requireLineFeeds(t, "the approval request's summary", summary, sent)
		// The same summary sent again over the open request is a retry, which changes it in nothing.
		request(http.StatusOK, "request approval again with the same summary")
	}
	resolveReason := func(t *testing.T, prefix string) {
		key, _ := issue(t)
		askID := openAskAs(t, handler, key, "session-asking", "Which transport ships first?")
		resolve := func() *httptest.ResponseRecorder {
			if prefix == "/api/v2" {
				return dispatchRequest(t, handler, http.MethodPut, prefix+"/asks/"+askID+"/state", map[string]any{
					"state": "resolved", "reason": sent,
				}, "alice")
			}
			return dispatchRequest(t, handler, http.MethodPost, prefix+"/asks/"+askID+"/resolve", map[string]any{
				"kind": "resolved", "reason": sent,
			}, "alice")
		}
		answered(t, resolve(), http.StatusOK, "resolve the ask")
		requireLineFeeds(t, "the resolution's reason", storedAskResolution(t, database, askID).Reason, sent)
		if prefix == "/api/v2" {
			// The same state from the writer who set it changes nothing: the reason is compared
			// as it is stored.
			answered(t, resolve(), http.StatusOK, "resolve the ask again with the same reason")
		}
	}
	declineNote := func(t *testing.T, prefix string) {
		key, _ := issue(t)
		askID := openAskAs(t, handler, key, "session-asking", "Which transport ships last?")
		decline := func() *httptest.ResponseRecorder {
			if prefix == "/api/v2" {
				return dispatchRequest(t, handler, http.MethodPut, prefix+"/asks/"+askID+"/state", map[string]any{
					"state": "declined", "reason": sent,
				}, "alice")
			}
			return dispatchRequest(t, handler, http.MethodPost, prefix+"/asks/"+askID+"/decline", map[string]any{
				"note": sent,
			}, "alice")
		}
		answered(t, decline(), http.StatusOK, "decline the ask")
		requireLineFeeds(t, "the decline's note", storedAskResolution(t, database, askID).Reason, sent)
		if prefix == "/api/v2" {
			// The same state from the writer who set it changes nothing: the note is compared as
			// it is stored.
			answered(t, decline(), http.StatusOK, "decline the ask again with the same note")
		}
	}
	// Seed the row and its authoritative node with the reason as an older write stored it.
	// An identical retry must return 200 without another resolution event or a reason rewrite.
	storedRawReason := func(t *testing.T, state string) {
		key, _ := issue(t)
		askID := openAskAs(t, handler, key, "session-asking", "Which transport ships next?")
		put := func(what string) {
			t.Helper()
			answered(t, dispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
				"state": state, "reason": sent,
			}, "alice"), http.StatusOK, what)
		}
		resolutions := func() int {
			t.Helper()
			var count int
			if err := database.Pool.QueryRow(t.Context(),
				`select count(*) from events where issue_key = $1 and type = 'ask.resolved'`, key).Scan(&count); err != nil {
				t.Fatalf("count the ask.resolved events of %s: %v", key, err)
			}
			return count
		}
		reasonRead := func() string {
			t.Helper()
			var reason string
			if err := database.Pool.QueryRow(t.Context(),
				`select (`+asks.NodeResolutionOf("a")+`)->>'reason' from asks a where a.id = $1`, askID).Scan(&reason); err != nil {
				t.Fatalf("read the reason of ask %s's resolution: %v", askID, err)
			}
			return reason
		}
		put("close the ask " + state)
		resolution := storedAskResolution(t, database, askID)
		resolution.Reason = sent
		value, err := asks.ResolutionValue(resolution)
		if err != nil {
			t.Fatal(err)
		}
		seedExec(t, database, "the ask's row with a raw CR in its resolution's reason",
			`update asks set resolution = $2::jsonb where id = $1`, askID, value)
		seedExec(t, database, "the ask's node with a raw CR in its resolution's reason", `
			update graph_tuples set to_id = $2
			where seq = (
				select max(seq) from graph_tuples
				where from_kind = $3 and from_id = $1 and kind = $4 and to_kind = $5)`,
			askID, value, graphstore.KindAsk, graphstore.TupleResolution, graphstore.KindValue)
		if reason := reasonRead(); reason != sent {
			t.Fatalf("the ask's resolution reads the reason %q, want the raw %q the seed stored", reason, sent)
		}
		if count := resolutions(); count != 1 {
			t.Fatalf("the issue holds %d ask.resolved events once the ask is %s, want 1", count, state)
		}
		put("close the ask " + state + " again with the same reason, over the one stored with a raw CR")
		if count := resolutions(); count != 1 {
			t.Errorf("the same state sent again left %d ask.resolved events, want the 1 that closed the ask", count)
		}
		if reason := reasonRead(); reason != sent {
			t.Errorf("the same state sent again left the reason %q, want the stored %q as it stood", reason, sent)
		}
	}
	componentsReason := func(t *testing.T, prefix string) {
		key, _ := issue(t)
		notArchitectural := func(reason string) map[string]any {
			return map[string]any{"mode": "none", "reason": reason}
		}
		reasonOf := func(key string) string {
			return stored(t, "the reason "+key+" is not architectural", `select reason from issue_components where issue_key = $1`, key)
		}
		created := decodeBody[model.Issue](t, post(t, prefix+"/issues", map[string]any{
			"project": strings.Split(key, "-")[0], "title": "Not architectural", "force": true, "components": notArchitectural(sent),
		}, "create the issue"))
		requireLineFeeds(t, "the written reason", reasonOf(created.Key), sent)
		answered(t, dispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+key, map[string]any{
			"components": notArchitectural(again),
		}, "alice"), http.StatusOK, "edit the issue's components")
		requireLineFeeds(t, "the edited reason", reasonOf(key), again)
	}
	lensTexts := func(t *testing.T, _ string) {
		invoked := lens(t, map[string]any{"kind": "trade-off", "verdict": sent, "findings": []string{again}})
		requireLineFeeds(t, "the lens's verdict", attribute(t, graphstore.KindLens, invoked.ID, graphstore.AttributeVerdict), sent)
		if len(invoked.Findings) != 1 {
			t.Fatalf("the lens answers the findings %+v, want the one written", invoked.Findings)
		}
		requireLineFeeds(t, "the lens's finding", findingText(t, invoked.Findings[0].ID), again)
	}
	addFinding := func(t *testing.T, _ string) {
		invoked := lens(t, map[string]any{"kind": "trade-off"})
		added := decodeBody[lensFinding](t, post(t, "/api/v1/issues/"+rig.issue+nodePath("lens/"+invoked.ID, "findings"),
			map[string]any{"text": sent}, "add a finding"))
		requireLineFeeds(t, "the added finding", findingText(t, added.ID), sent)
	}
	riskHeading := func(t *testing.T, _ string) {
		premortem := lens(t, map[string]any{"kind": graphstore.LensKindPreMortem})
		risk := decodeBody[riskWritten](t, post(t, "/api/v1/issues/"+rig.issue+"/risks", map[string]any{
			"lens": premortem.Address, "heading": sent, "early_warning": "Writes queue.", "prevention": "Build it concurrently.",
		}, "write the risk"))
		requireLineFeeds(t, "the risk's heading", attribute(t, graphstore.KindRisk, risk.ID, graphstore.AttributeHeading), sent)
	}
	constraintStandard := func(t *testing.T, _ string) {
		constraint := decodeBody[constraintRead](t, post(t, "/api/v1/issues/"+rig.issue+"/constraints", map[string]any{
			"standard": sent, "reference": "section 1",
		}, "write the standard"))
		requireLineFeeds(t, "the constraint's standard", attribute(t, graphstore.KindConstraint, constraint.ID, graphstore.AttributeStandard), sent)
	}
	constraintMeasurement := func(t *testing.T, _ string) {
		constraint := decodeBody[constraintRead](t, post(t, "/api/v1/issues/"+rig.issue+"/constraints", map[string]any{
			"measurement": sent, "value": "41 ms", "taken_where": "the staging pod",
		}, "write the measurement"))
		requireLineFeeds(t, "the constraint's measurement", attribute(t, graphstore.KindConstraint, constraint.ID, graphstore.AttributeMeasurement), sent)
	}
	goingWords := func(t *testing.T, path string) {
		asked := post(t, path, map[string]any{"words": sent}, "ask the question")
		requireLineFeeds(t, "the question's words", stored(t, "the question's words",
			`select words from going_requests where id = $1::uuid`, idOf(t, asked)), sent)
	}

	for _, entry := range []struct {
		name, at string
		write    func(t *testing.T, at string)
	}{
		{"POST /api/v1/priorities and PATCH /api/v1/priorities/{id}: description and expected.description", "/api/v1", writePriority},
		{"POST /api/v2/priorities and PATCH /api/v2/priorities/{id}: description and expected.description", "/api/v2", writePriority},
		{"POST /api/v1/issues/{key}/results: observed", "/api/v1", recordReading},
		{"POST /api/v2/issues/{key}/results: observed", "/api/v2", recordReading},
		{"POST /api/v1/artifacts/{id}/reviews: reason, in the review and the approval request's answer", "/api/v1", reviewReason},
		{"POST /api/v2/artifacts/{id}/reviews: reason, in the review and the approval request's answer", "/api/v2", reviewReason},
		{"POST /api/v1/asks/{id}/answer on an approval request: the review's reason", "/api/v1", answerApproval},
		{"PUT /api/v2/asks/{id}/state answered on an approval request: the review's reason", "/api/v2", answerApproval},
		{"POST /api/v1/artifacts/{id}/approval-requests: summary", "/api/v1", requestSummary},
		{"POST /api/v2/artifacts/{id}/approval-requests: summary", "/api/v2", requestSummary},
		{"POST /api/v1/asks/{id}/resolve: reason", "/api/v1", resolveReason},
		{"PUT /api/v2/asks/{id}/state resolved: reason", "/api/v2", resolveReason},
		{"POST /api/v1/asks/{id}/decline: note", "/api/v1", declineNote},
		{"PUT /api/v2/asks/{id}/state declined: reason", "/api/v2", declineNote},
		{"PUT /api/v2/asks/{id}/state resolved again over a reason stored with a raw CR: no change", "resolved", storedRawReason},
		{"PUT /api/v2/asks/{id}/state declined again over a note stored with a raw CR: no change", "declined", storedRawReason},
		{"POST /api/v1/issues and PATCH /api/v1/issues/{key}: components.reason", "/api/v1", componentsReason},
		{"POST /api/v2/issues and PATCH /api/v2/issues/{key}: components.reason", "/api/v2", componentsReason},
		{"POST /api/v1/issues/{key}/lenses: verdict and findings", "/api/v1", lensTexts},
		{"POST /api/v1/issues/{key}/nodes/{id}/findings: text", "/api/v1", addFinding},
		{"POST /api/v1/issues/{key}/risks: heading", "/api/v1", riskHeading},
		{"POST /api/v1/issues/{key}/constraints: standard", "/api/v1", constraintStandard},
		{"POST /api/v1/issues/{key}/constraints: measurement", "/api/v1", constraintMeasurement},
		{"POST /api/v1/going/requests: words", "/api/v1/going/requests", goingWords},
		{"POST /api/v2/going-requests: words", "/api/v2/going-requests", goingWords},
	} {
		t.Run(entry.name, func(t *testing.T) { entry.write(t, entry.at) })
	}
}

// requireCRKept fails unless stored, a text a write copied out of a tree that holds withCR, holds
// each CR of withCR as a line feed or as the character reference &#13;.
func requireCRKept(t *testing.T, what, stored, withCR string) {
	t.Helper()
	if stored != strings.ReplaceAll(withCR, "\r", "\n") && stored != strings.ReplaceAll(withCR, "\r", "&#13;") {
		t.Errorf("%s is stored as %q, want %q with each CR a line feed or &#13;", what, stored, withCR)
	}
}

// requireLineFeeds fails unless stored, a text a write stored from sent, is sent with each lone
// carriage return written as a line feed.
func requireLineFeeds(t *testing.T, what, stored, sent string) {
	t.Helper()
	if want := strings.ReplaceAll(sent, "\r", "\n"); stored != want {
		t.Errorf("%s is stored as %q, want %q, each lone carriage return a line feed", what, stored, want)
	}
}
