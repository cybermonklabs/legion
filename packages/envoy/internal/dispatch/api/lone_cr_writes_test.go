package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
			requireStoredWithoutLoneCR(t, latestText(t, artifactID), want)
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
			requireStoredWithoutLoneCR(t, latestText(t, artifactID), "Context\n\n"+block)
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

// storedTextReaders are pmdoc's exported readers of stored text that answer a tree.
var storedTextReaders = []struct {
	name string
	read func(markdown string) (*pmdoc.Node, error)
}{
	{"Parse", pmdoc.Parse},
	{"ParseRendering", pmdoc.ParseRendering},
	{"ParseRenderingWithBlockIDs", func(markdown string) (*pmdoc.Node, error) {
		minted := 0
		return pmdoc.ParseRenderingWithBlockIDs(markdown, func() string {
			minted++
			return "minted-" + strconv.Itoa(minted)
		})
	}},
	{"ParseWithSourceStarts", func(markdown string) (*pmdoc.Node, error) {
		tree, _, err := pmdoc.ParseWithSourceStarts(markdown)
		return tree, err
	}},
}

// requireStoredWithoutLoneCR fails unless stored, the markdown a version stores, holds no carriage
// return that no line feed follows, and each of storedTextReaders reads it as the tree want reads
// as, block ids and the server's own attributes of a typed block aside: settlement writes an ask
// block's state into the version it writes after the write's own.
func requireStoredWithoutLoneCR(t *testing.T, stored, want string) {
	t.Helper()
	if strings.Contains(strings.ReplaceAll(stored, "\r\n", ""), "\r") {
		t.Errorf("the version stores a raw lone CR: %q", stored)
	}
	wanted, err := pmdoc.Parse(want)
	if err != nil {
		t.Fatalf("parse the wanted text %q: %v", want, err)
	}
	withoutBlockIDs(wanted)
	wantedJSON, _ := wanted.JSON()
	for _, reader := range storedTextReaders {
		tree, err := reader.read(stored)
		if err != nil {
			t.Errorf("%s refuses the stored %q: %v", reader.name, stored, err)
			continue
		}
		withoutBlockIDs(tree)
		if !tree.EqualOutsideServerState(wanted) {
			treeJSON, _ := tree.JSON()
			t.Errorf("%s reads the stored %q as %s, want %s, the reading of %q", reader.name, stored, treeJSON, wantedJSON, want)
		}
	}
}

// withoutBlockIDs takes every block id off node and the nodes under it.
func withoutBlockIDs(node *pmdoc.Node) {
	node.Attrs.BlockID = pmdoc.Attr[string]{}
	for _, child := range node.Children {
		withoutBlockIDs(child)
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
