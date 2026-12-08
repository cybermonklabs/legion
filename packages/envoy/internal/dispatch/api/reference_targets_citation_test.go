package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// referenceTargetsRoute is one route of the batched reference read: its path, and the key its
// answer holds the members under.
type referenceTargetsRoute struct {
	path, members string
}

// referenceTargetsRoutes are the two routes that answer what referenceTargets reads: GET
// /api/v1/reference-targets, whose answer holds its members as targets, and GET
// /api/v2/reference-targets, whose one page holds them as items.
var referenceTargetsRoutes = []referenceTargetsRoute{
	{path: "/api/v1/reference-targets", members: "targets"},
	{path: "/api/v2/reference-targets", members: "items"},
}

// target is the address of one read of references over the route, each as its own ref, in order.
func (route referenceTargetsRoute) target(references ...string) string {
	query := url.Values{}
	for _, reference := range references {
		query.Add("ref", reference)
	}
	return route.path + "?" + query.Encode()
}

// read is one read of references over the route, as alice under options: the response, and for
// a 200 its members, each decoded and each as the keys the answer wrote, so a row can tell a
// key left out from one written empty. It fails t on a 200 that holds another count of members
// than references.
func (route referenceTargetsRoute) read(t *testing.T, handler http.Handler, references []string, options listReadOptions) (*httptest.ResponseRecorder, []displaymodel.ReferenceTarget, []map[string]json.RawMessage) {
	t.Helper()
	response := listRead(t, handler, route.target(references...), options)
	if response.Code != http.StatusOK {
		return response, nil, nil
	}
	held, present := decodeBody[map[string]json.RawMessage](t, response)[route.members]
	if !present {
		t.Fatalf("GET %s answered no %s: %s", route.path, route.members, response.Body.String())
	}
	var members []displaymodel.ReferenceTarget
	var keys []map[string]json.RawMessage
	if err := json.Unmarshal(held, &members); err != nil {
		t.Fatalf("decode the %s of GET %s: %v: %s", route.members, route.path, err, held)
	}
	if err := json.Unmarshal(held, &keys); err != nil {
		t.Fatalf("decode the keys of the %s of GET %s: %v: %s", route.members, route.path, err, held)
	}
	if len(members) != len(references) {
		t.Fatalf("GET %s answered %d members for %d references: %s", route.path, len(members), len(references), held)
	}
	return response, members, keys
}

// actorName is actor as a row of this file names one, its kind and its id, and "" for none.
func actorName(actor *model.Actor) string {
	if actor == nil {
		return ""
	}
	return actor.Kind + "/" + actor.ID
}

// commentAs writes body as a comment of owner, an issue's or a document's path, as login, and
// answers the comment.
func commentAs(t *testing.T, handler http.Handler, owner, body, login string) model.Comment {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, owner+"/comments", map[string]any{"body": body}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("comment on %s as %s: status=%d body=%s", owner, login, response.Code, response.Body.String())
	}
	return decodeBody[model.Comment](t, response)
}

// askPartIDs is the id of each current part of the ask, in the parts' order, under its type: one
// question, each option and, once the ask is answered, one answer.
func askPartIDs(t *testing.T, database *store.Store, askID string) map[string][]string {
	t.Helper()
	ids := map[string][]string{}
	for _, part := range askPartRows(t, database, askID) {
		ids[part.kind] = append(ids[part.kind], part.id)
	}
	if len(ids[refs.AskQuestionPart]) != 1 {
		t.Fatalf("ask %s holds the parts %v, want one question among them", askID, ids)
	}
	return ids
}

// Each member of the batched reference read that names a post says who made it, on both routes:
// a comment and a message their author, an ask its asker, a block of a comment or a message its
// post's author, and a part of an ask the one that made that part, so the asker for the question
// and an option and the answerer for the answer. The author is the first maker the target's own
// node carries (GET /api/v1/references?to=), which is the actor a hover card of that node names.
// A member naming a part of an ask carries the part's type, and a member naming an ask or a
// comment of a project document, or a block of one, carries that document's name.
//
// An issue, a document and a block of a document carry none of the three, a project document
// and its block included, and neither does a gone member: a block of a deleted comment, and a
// comment nothing holds. A deleted comment keeps its place, so its member carries its author
// still. A comment anchored to an issue's own document is an item of the issue, so it carries
// its author and no document's name. A field a member does not carry is no key of that member
// at all.
func TestReferenceTargetsNameTheAuthorThePartAndTheDocumentOfAPost(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CITE")
	issue := createSpecIssue(t, handler, "CITE", "First paragraph.\n")
	issueRef := "dispatch://" + issue.Key
	specBlock := blockIDsByText(t, handler, issue.PrimaryArtifactID)["First paragraph."]
	if specBlock == "" {
		t.Fatalf("the spec lists no block for its paragraph")
	}

	comment := commentAs(t, handler, "/api/v1/issues/"+issue.Key, "Bob's comment on the issue.", "bob")
	specComment := decodeBody[model.Comment](t, created(t, "comment on the issue's spec as bob",
		dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Bob's comment on the spec.", "anchor": map[string]any{"artifact": "spec", "quote": "First"},
		}, "bob")))
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "Alice's message on the issue."}, "alice")
	ask := createPartAsk(t, handler, issue.Key, "Which day do we ship?",
		map[string]string{"label": "Monday"}, map[string]string{"label": "Tuesday"})
	answerPartAsk(t, handler, ask, "bob", []string{"Monday"}, "Ship it then.")
	parts := askPartIDs(t, database, ask.ID)
	if len(parts[refs.AskOptionPart]) != 2 || len(parts[refs.AskAnswerPart]) != 1 {
		t.Fatalf("the answered ask holds the parts %v, want two options and one answer", parts)
	}
	removed := commentAs(t, handler, "/api/v1/issues/"+issue.Key, "Alice's comment, which she deletes.", "alice")
	deleteThreadComment(t, handler, removed.ID, "alice")

	const runbookName = "runbook.md"
	runbook := createProjectDocument(t, handler, "CITE", runbookName, "# Runbook\n\nStep one.\n")
	runbookRef := "dispatch://CITE/artifact/" + runbook.Slug
	runbookBlock := blockIDsByText(t, handler, runbook.ID)["Step one."]
	if runbook.Name != runbookName || runbookBlock == "" {
		t.Fatalf("the project document is named %q and lists the block %q for its step, want %q and a block", runbook.Name, runbookBlock, runbookName)
	}
	documentComment := commentAs(t, handler, "/api/v1/artifacts/"+runbook.ID, "Bob's comment on the runbook.", "bob")
	asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+runbook.ID+"/asks", map[string]any{
		"actor": sessionActor(), "question": "Is step one right?", "options": []map[string]string{{"label": "Yes"}},
	})
	if asked.Code != http.StatusCreated {
		t.Fatalf("ask on the runbook: status=%d body=%s", asked.Code, asked.Body.String())
	}
	documentAsk := decodeBody[model.Ask](t, asked)
	documentParts := askPartIDs(t, database, documentAsk.ID)
	if len(documentParts[refs.AskOptionPart]) != 1 {
		t.Fatalf("the runbook's ask holds the parts %v, want one option", documentParts)
	}

	const bob, alice = "user/bob", "user/alice"
	session := "session/" + sessionActor()["id"].(string)
	commentRef := issueRef + "/comment/" + comment.ID
	messageRef := issueRef + "/message/" + message.ID
	removedRef := issueRef + "/comment/" + removed.ID
	documentCommentRef := runbookRef + "/comment/" + documentComment.ID
	documentAskRef := runbookRef + "/ask/" + documentAsk.ID
	rows := []struct {
		what, ref, kind        string
		gone                   bool
		author, part, document string
	}{
		{what: "an issue", ref: issueRef, kind: "issue"},
		{what: "a document", ref: issueRef + "/spec", kind: "artifact"},
		{what: "a block of a document", ref: issueRef + "/spec#b-" + text.EncodeBlockID(specBlock), kind: "block"},
		{what: "a comment", ref: commentRef, kind: "comment", author: bob},
		{what: "a block of a comment", ref: commentRef + "#b-b1", kind: "block", author: bob},
		{what: "a comment anchored to an issue's document", ref: issueRef + "/comment/" + specComment.ID, kind: "comment", author: bob},
		{what: "a message", ref: messageRef, kind: "message", author: alice},
		{what: "a block of a message", ref: messageRef + "#b-b1", kind: "block", author: alice},
		{what: "an ask", ref: issueRef + "/ask/" + ask.ID, kind: "ask", author: session},
		{what: "the question part of an ask", ref: askPartRef(issue.Key, ask.ID, parts[refs.AskQuestionPart][0]), kind: "block", author: session, part: "question"},
		{what: "an option part of an ask", ref: askPartRef(issue.Key, ask.ID, parts[refs.AskOptionPart][1]), kind: "block", author: session, part: "option"},
		{what: "the answer part of an ask", ref: askPartRef(issue.Key, ask.ID, parts[refs.AskAnswerPart][0]), kind: "block", author: bob, part: "answer"},
		{what: "a deleted comment", ref: removedRef, kind: "comment", author: alice},
		{what: "a block of a deleted comment", ref: removedRef + "#b-b1", kind: "block", gone: true},
		{what: "a comment nothing holds", ref: issueRef + "/comment/00000000-0000-4000-8000-000000000000", kind: "comment", gone: true},
		{what: "a project document", ref: runbookRef, kind: "artifact"},
		{what: "a block of a project document", ref: runbookRef + "#b-" + text.EncodeBlockID(runbookBlock), kind: "block"},
		{what: "a comment of a project document", ref: documentCommentRef, kind: "comment", author: bob, document: runbookName},
		{what: "a block of a comment of a project document", ref: documentCommentRef + "#b-b1", kind: "block", author: bob, document: runbookName},
		{what: "an ask of a project document", ref: documentAskRef, kind: "ask", author: session, document: runbookName},
		{what: "an option part of an ask of a project document", ref: documentAskRef + "#b-" + documentParts[refs.AskOptionPart][0], kind: "block", author: session, part: "option", document: runbookName},
	}
	references := make([]string, len(rows))
	for index, row := range rows {
		references[index] = row.ref
	}

	for _, route := range referenceTargetsRoutes {
		response, members, keys := route.read(t, handler, references, listReadOptions{})
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", route.path, response.Code, response.Body.String())
		}
		for index, row := range rows {
			member := members[index]
			if member.Ref != row.ref || member.Kind != row.kind || member.Gone != row.gone {
				t.Errorf("GET %s answered %s as %#v, want the kind %s and gone %t", route.path, row.what, member, row.kind, row.gone)
				continue
			}
			if got := actorName(member.Author); got != row.author {
				t.Errorf("GET %s answered %s the author %q, want %q", route.path, row.what, got, row.author)
			} else if row.author != "" {
				// The hover card of a reference names the first maker of the node it reads.
				if node := readNode(t, handler, row.ref); len(node.MadeBy) == 0 || !reflect.DeepEqual(*member.Author, node.MadeBy[0]) {
					t.Errorf("GET %s answered %s the author %#v, want the first maker of its node, of %#v", route.path, row.what, *member.Author, node.MadeBy)
				}
			}
			if member.AskPart != row.part {
				t.Errorf("GET %s answered %s the ask_part %q, want %q", route.path, row.what, member.AskPart, row.part)
			}
			if member.DocumentName != row.document {
				t.Errorf("GET %s answered %s the document_name %q, want %q", route.path, row.what, member.DocumentName, row.document)
			}
			for key, carried := range map[string]bool{"author": row.author != "", "ask_part": row.part != "", "document_name": row.document != ""} {
				if _, present := keys[index][key]; present != carried {
					t.Errorf("GET %s answered %s with the key %s present %t, want %t", route.path, row.what, key, present, carried)
				}
			}
		}
	}
}

// The ETag of each route of the batched reference read covers a member's author, its part type
// and its document's name: a holder of the tag is answered 304 while the member stands as it
// did, and the new answer under a new tag once one of the three differs, never a 304 that hides
// it. A project document is renamed by its own route. No route moves a post to another author
// or a part to another type, since a part of another type or another answerer is another part,
// so those two are written into the rows the read reads them from.
func TestTheReferenceTargetsETagCoversTheAuthorThePartAndTheDocumentsName(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CITE")
	issue := createReferenceAPIIssue(t, handler, "CITE")
	comment := commentAs(t, handler, "/api/v1/issues/"+issue.Key, "Bob's comment on the issue.", "bob")
	ask := createPartAsk(t, handler, issue.Key, "Which day do we ship?", map[string]string{"label": "Monday"})
	option := askPartIDs(t, database, ask.ID)[refs.AskOptionPart]
	if len(option) != 1 {
		t.Fatalf("the ask holds the option parts %v, want one", option)
	}
	runbook := createProjectDocument(t, handler, "CITE", "runbook.md", "# Runbook\n\nStep one.\n")
	documentComment := commentAs(t, handler, "/api/v1/artifacts/"+runbook.ID, "Bob's comment on the runbook.", "bob")

	// write runs one statement that must change one row of the read's own tables.
	write := func(what, statement string, arguments ...any) {
		t.Helper()
		written, err := database.Pool.Exec(context.Background(), statement, arguments...)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if written.RowsAffected() != 1 {
			t.Fatalf("%s changed %d rows, want 1", what, written.RowsAffected())
		}
	}
	for _, row := range []struct {
		field, ref string
		of         func(displaymodel.ReferenceTarget) string
		was, now   string
		change     func()
	}{
		{
			field: "author", ref: "dispatch://" + issue.Key + "/comment/" + comment.ID,
			of:  func(member displaymodel.ReferenceTarget) string { return actorName(member.Author) },
			was: "user/bob", now: "user/carol",
			change: func() {
				write("store the comment under another author",
					`update comments set author = jsonb_set(author, '{id}', '"carol"') where id = $1`, comment.ID)
			},
		},
		{
			field: "ask_part", ref: askPartRef(issue.Key, ask.ID, option[0]),
			of:  func(member displaymodel.ReferenceTarget) string { return member.AskPart },
			was: "option", now: "question",
			change: func() {
				write("store the option part under another type",
					`update ask_blocks set type = $1 where ask_id = $2::uuid and block_id = $3`, refs.AskQuestionPart, ask.ID, option[0])
			},
		},
		{
			field: "document_name", ref: "dispatch://CITE/artifact/" + runbook.Slug + "/comment/" + documentComment.ID,
			of:  func(member displaymodel.ReferenceTarget) string { return member.DocumentName },
			was: "runbook.md", now: "handbook.md",
			change: func() { correctedTitle(t, handler, runbook.ID, "handbook.md") },
		},
	} {
		set := []string{row.ref}
		tags := make([]string, len(referenceTargetsRoutes))
		for index, route := range referenceTargetsRoutes {
			response, members, _ := route.read(t, handler, set, listReadOptions{})
			tags[index] = response.Header().Get("ETag")
			if response.Code != http.StatusOK || tags[index] == "" {
				t.Fatalf("GET %s of %s: status=%d etag=%q body=%s, want 200 under a tag", route.path, row.ref, response.Code, tags[index], response.Body.String())
			}
			if got := row.of(members[0]); got != row.was {
				t.Fatalf("GET %s answered %s the %s %q, want %q before it changes", route.path, row.ref, row.field, got, row.was)
			}
			if unchanged, _, _ := route.read(t, handler, set, listReadOptions{etag: tags[index]}); unchanged.Code != http.StatusNotModified {
				t.Errorf("GET %s of %s, unchanged and read holding its tag, answered status=%d body=%s, want 304",
					route.path, row.ref, unchanged.Code, unchanged.Body.String())
			}
		}
		row.change()
		for index, route := range referenceTargetsRoutes {
			response, members, _ := route.read(t, handler, set, listReadOptions{etag: tags[index]})
			if response.Code != http.StatusOK || response.Header().Get("ETag") == tags[index] {
				t.Errorf("GET %s of %s, read holding the tag from before its %s changed, answered status=%d etag=%q (was %q), want the new answer under a new tag",
					route.path, row.ref, row.field, response.Code, response.Header().Get("ETag"), tags[index])
				continue
			}
			if got := row.of(members[0]); got != row.now {
				t.Errorf("GET %s answered %s the %s %q once it changed, want %q", route.path, row.ref, row.field, got, row.now)
			}
		}
	}
}

// The author, the part type and the document's name cost the batched reference read no
// statement: each is read by the statement that reads the member's name, one per kind of node.
// A set naming a comment of a project document, its first block, an ask of that document and a
// part of that ask makes as many statements on each route as a set naming two of each, on two
// documents, and every member of the larger set carries its author and its document's name.
func TestTheReferenceTargetsReadCostsNoStatementForAnAuthorOrADocumentsName(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := newTestServer(t, testServerOptions{
		store: traced,
		// The caller's identity is resolved on the untraced pool, so a count is the read's own
		// statements and not the sign-in lookup every request makes.
		identity: headerIdentity(database),
		// As blockIndexHandler's: no document settles during the test, so no settlement runs on
		// the traced pool.
		settle: time.Hour,
	})
	createReferenceAPIProject(t, handler, "CITE")
	names := []string{"runbook.md", "handbook.md"}
	var references, documents []string
	for _, name := range names {
		document := createProjectDocument(t, handler, "CITE", name, "# A document\n\nStep one.\n")
		documentRef := "dispatch://CITE/artifact/" + document.Slug
		comment := commentAs(t, handler, "/api/v1/artifacts/"+document.ID, "Bob's comment on "+name+".", "bob")
		asked := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
			"actor": sessionActor(), "question": "Is " + name + " right?", "options": []map[string]string{{"label": "Yes"}},
		})
		if asked.Code != http.StatusCreated {
			t.Fatalf("ask on %s: status=%d body=%s", name, asked.Code, asked.Body.String())
		}
		ask := decodeBody[model.Ask](t, asked)
		option := askPartIDs(t, database, ask.ID)[refs.AskOptionPart]
		if len(option) != 1 {
			t.Fatalf("the ask on %s holds the option parts %v, want one", name, option)
		}
		commentRef, askRef := documentRef+"/comment/"+comment.ID, documentRef+"/ask/"+ask.ID
		references = append(references, commentRef, commentRef+"#b-b1", askRef, askRef+"#b-"+option[0])
		documents = append(documents, name, name, name, name)
	}

	for _, route := range referenceTargetsRoutes {
		// Each set is read once before it is counted, as a page reads it again.
		statementsOf := func(set []string) []string {
			t.Helper()
			route.read(t, handler, set, listReadOptions{})
			counter.take()
			response, members, _ := route.read(t, handler, set, listReadOptions{counted: true})
			counted := counter.take()
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s of %d references: status=%d body=%s", route.path, len(set), response.Code, response.Body.String())
			}
			for index, member := range members {
				if member.Gone || member.Author == nil || member.DocumentName != documents[index] {
					t.Errorf("GET %s answered %s as %#v, want its author and the document name %q", route.path, member.Ref, member, documents[index])
				}
			}
			return counted
		}
		one, both := statementsOf(references[:len(references)/2]), statementsOf(references)
		if len(one) == 0 || len(one) != len(both) {
			t.Errorf("GET %s made %d statements for the items of one project document and %d for those of two, want as many and at least one:\n%s\n\n%s",
				route.path, len(one), len(both), strings.Join(roundTripLines(one), "\n"), strings.Join(roundTripLines(both), "\n"))
		}
	}
}
