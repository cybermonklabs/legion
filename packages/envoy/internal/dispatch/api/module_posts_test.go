package api

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The routes module dispatch-posts holds, by "<method> <pattern>" as the composed server serves
// them. A route of the module states its key here and adds its entries of the route inventory
// lists below, so it edits no other file's list (TestEachEntryIsInItsModulesFile).
var _ = moduleRoutes("dispatch-posts",
	"DELETE /api/v2/comments/{id}",
	"DELETE /api/v2/messages/{id}",
	"GET /api/v1/comments/{id}/followers",
	"GET /api/v1/messages/_test/queued",
	"GET /api/v2/_test/messages/queued",
	"GET /api/v2/agents/{session_id}/messages",
	"GET /api/v2/artifacts/{id}/comments",
	"GET /api/v2/broadcasts",
	"GET /api/v2/broadcasts/{id}",
	"GET /api/v2/comments/{id}",
	"GET /api/v2/comments/{id}/body",
	"GET /api/v2/comments/{id}/corrections",
	"GET /api/v2/comments/{id}/followers",
	"GET /api/v2/issues/{key}/comments",
	"GET /api/v2/issues/{key}/messages",
	"GET /api/v2/messages/{id}",
	"GET /api/v2/messages/{id}/corrections",
	"PATCH /api/v2/comments/{id}",
	"PATCH /api/v2/messages/{id}",
	"POST /api/v2/agents/{session_id}/messages",
	"POST /api/v2/artifacts/{id}/comments",
	"POST /api/v2/broadcasts",
	"POST /api/v2/comments/{id}/deliveries",
	"POST /api/v2/comments/{id}/replies",
	"POST /api/v2/issues/{key}/comments",
	"POST /api/v2/issues/{key}/messages",
	"POST /api/v2/messages/{id}/deliveries",
	"POST /api/v2/messages/{id}/replies",
	"PUT /api/v2/comments/{id}/body",
	"PUT /api/v2/comments/{id}/state",
	"PUT /api/v2/messages/{id}/deliveries/{attempt}/state",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	// The thread's explicit follows, in the outbox's recipient read (threadreach.RecipientsQuery).
	"GET /api/v1/comments/{id}/followers": {target: "/api/v1/comments/$comment/followers",
		statement: statementOf(`\bjoin\s+comment_thread_follows\s+f\s+on\s+f\.comment_id\s*=\s*r\.id\s+and\s+f\.follows\b`)},
	"GET /api/v1/messages/_test/queued": {target: "/api/v1/messages/_test/queued", fromMemory: testHookRead},
	// Even when the first reader populated the response cache, the handler reads its watermark.
	"GET /api/v2/issues/{key}/comments": {target: "/api/v2/issues/$issue/comments", statement: statementOf(`\bfrom\s+comment_watermarks\b`)},
	"GET /api/v2/issues/{key}/messages": {target: "/api/v2/issues/$issue/messages", statement: statementOf(`\bfrom\s+messages\b`)},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/agents/{session_id}/messages": {from: "GET /api/v1/agents/{session_id}/messages"},
	"GET /api/v2/broadcasts":                   {from: "GET /api/v1/broadcasts"},
	"GET /api/v2/broadcasts/{id}":              {from: "GET /api/v1/broadcasts/{id}"},
	"GET /api/v2/artifacts/{id}/comments":      {from: "GET /api/v1/artifacts/{id}/comments"},
	"GET /api/v2/comments/{id}":                {from: "GET /api/v1/comments/{id}", target: "/api/v2/comments/$comment?include=blocks"},
	"GET /api/v2/comments/{id}/followers":      {from: "GET /api/v1/comments/{id}/followers"},
	// The body read sends the blocks read's one statement (itemBlockRowsQueries), which joins
	// comment_block_state.
	"GET /api/v2/comments/{id}/body":        {from: "GET /api/v1/comments/{id}/blocks", target: "/api/v2/comments/$comment/body"},
	"GET /api/v2/comments/{id}/corrections": {from: "GET /api/v1/comments/{id}/history", target: "/api/v2/comments/$correctedComment/corrections"},
	"GET /api/v2/messages/{id}":             {from: "GET /api/v1/messages/{id}", target: "/api/v2/messages/$message?include=blocks"},
	"GET /api/v2/messages/{id}/corrections": {from: "GET /api/v1/messages/{id}/history", target: "/api/v2/messages/$correctedMessage/corrections"},
	"GET /api/v2/_test/messages/queued":     {from: "GET /api/v1/messages/_test/queued", target: "/api/v2/_test/messages/queued"},
})

var _ = AddV2CreateCalls(map[string]v2CreateCall{
	"POST /api/v2/issues/{key}/comments":        {from: "POST /api/v1/issues/{key}/comments"},
	"POST /api/v2/artifacts/{id}/comments":      {from: "POST /api/v1/artifacts/{id}/comments"},
	"POST /api/v2/issues/{key}/messages":        {from: "POST /api/v1/issues/{key}/messages"},
	"POST /api/v2/agents/{session_id}/messages": {from: "POST /api/v1/agents/{session_id}/messages"},
	"POST /api/v2/broadcasts":                   {from: "POST /api/v1/broadcasts"},
	"POST /api/v2/comments/{id}/replies":        {from: "POST /api/v1/comments/{id}/reply"},
	"POST /api/v2/messages/{id}/replies":        {from: "POST /api/v1/messages/{id}/reply"},
	"PUT /api/v2/comments/{id}/state": {
		postCall: postCall{succeeds: true, askBlock: acceptedAskBlock, body: map[string]any{"state": "accepted"}},
		id:       func(f everyKindFixture) string { return f.suggestion },
	},
})

var _ = AddTestHookNames([]string{
	"GET /api/v1/messages/_test/queued",
})

var _ = AddDeletedRoutes(map[string]deletedRoute{
	"GET /api/v2/artifacts/{id}/comments":  byID("v2", "/comments", nil),
	"POST /api/v2/artifacts/{id}/comments": byID("v2", "/comments", fixed(walkComment)),
	"PUT /api/v2/comments/{id}/state": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/comments/" + s.suggestion + "/state"
	}, fixed(map[string]any{"state": "accepted"})),
	"GET /api/v2/issues/{key}/comments":  sentAt(issueDocument, issueTarget("v2", "/comments"), nil),
	"POST /api/v2/issues/{key}/comments": sentAt(issueDocument, issueTarget("v2", "/comments"), anchored(map[string]any{"body": "A comment the walk anchors."})),
})

var _ = AddDeletedDocumentAnswers(map[string]deletedDocumentAnswer{
	"GET /api/v2/artifacts/{id}/comments":  answerLive,
	"POST /api/v2/artifacts/{id}/comments": answer410,
	"PUT /api/v2/comments/{id}/state":      answer410,
	"GET /api/v2/issues/{key}/comments":    answerLive,
	"POST /api/v2/issues/{key}/comments":   answer410,
})

var _ = AddDocumentReachingRoutes([]string{
	"PUT /api/v2/comments/{id}/state",
	"GET /api/v2/issues/{key}/comments",
	"POST /api/v2/issues/{key}/comments",
})

var _ = AddRoutesWithTheirOwnValidator(map[string]bool{
	"GET /api/v2/artifacts/{id}/comments": true,
	"GET /api/v2/comments/{id}/body":      true,
	"GET /api/v2/issues/{key}/comments":   true,
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v2/broadcasts/{id}": "a broadcast",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"POST /api/v2/artifacts/{id}/comments": {
		{Name: "a quote the document does not hold", Change: refusalDocumentAnchor("quote", "words the tour never wrote"), Code: apicode.TargetNotFound},
		{Name: "a quote the document holds in several places", Change: refusalDocumentAnchor("quote", "a"), Code: apicode.TargetAmbiguous},
		{Name: "a mark_id the document does not hold", Change: refusalDocumentAnchor("mark_id", "mark-the-tour-never-made"), Code: apicode.AnchorMissing},
	},
	"POST /api/v2/issues/{key}/comments": {
		{Name: "a quote the spec does not hold", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "words the tour never wrote"}), Code: apicode.TargetNotFound},
		{Name: "a quote the spec holds in several places", Change: refusalBody("anchor", map[string]any{"artifact": "spec", "quote": "a"}), Code: apicode.TargetAmbiguous},
		{Name: "an anchor naming no document of the issue", Change: refusalBody("anchor", map[string]any{"artifact": "no-such-document", "quote": "a"}), Code: apicode.NotFound},
	},
	"PUT /api/v2/comments/{id}/body": {
		{Name: "no If-Match", Change: refusalWithoutHeader("If-Match"), Code: apicode.PreconditionRequired},
		{Name: "If-Match: *", Change: refusalHeader("If-Match", "*"), Code: apicode.PreconditionRequired},
		{Name: "an If-Match naming a body another save replaced", Change: refusalCommentSavedSince, Code: apicode.PreconditionFailed},
		{Name: "another person's comment", Change: refusalAsBob, Code: apicode.NotAuthor},
	},
})

var _ = AddStoredTextReads(map[string]storedTextRead{
	// A read of one post answers the block its post replies to, and the drive names a thread's
	// root, which replies to none; the reply beside it is the post that names a block. GET
	// /api/v2/messages/{id} is not here: it answers the thread's root whatever message its path
	// names (readableThreadAs), so no target of it answers a reply.
	"GET /api/v2/comments/{id}": {also: []string{
		"/api/v2/comments/$blockReply?include=blocks", "/api/v2/comments/$footerComment?include=blocks",
		"/api/v2/comments/$pieceComment?include=blocks", "/api/v2/comments/$pieceReply",
	}, why: "the drive names a thread root, which answers no reply_block, and a comment that carries no footer"},
	// The kept bodies of the comment whose body ends with an agent's footer (agentFooter), which a
	// body draws as nothing and a document keeps: the drive names a corrected comment holding none,
	// whose every kept body reads the same in either mode.
	"GET /api/v2/comments/{id}/corrections": {also: []string{"/api/v2/comments/$footerComment/corrections"},
		why: "the drive names a corrected comment whose kept body holds no HTML, which reads alike in both modes"},
})

var _ = AddNoTextAtPath(map[string]map[string]string{
	"GET /api/v2/agents/{session_id}/messages": {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v2/issues/{key}/messages":        {"items.[].reply_block.text": noBlockAboveARoot},
	"GET /api/v2/messages/{id}":                {"reply_block.text": noBlockAboveAThreadRead},
	"GET /api/v2/broadcasts/{id}":              {"recipients.[].message.reply_block.text": noBlockAboveABroadcastCopy},
})

var _ = AddVersionTextRoutes([]versionTextRoute{
	// Calls readCommentThreadFollowers -> threadreach.RecipientsQuery and specCredits -> threadreach.PrimaryDocumentAuthorsQuery, both over threadreach.DocumentCreditsSQL (v.number, v.authors).
	{route: "GET /api/v1/comments/{id}/followers", class: versionMetadata, handler: "(*server).listCommentThreadFollowers"},
	{route: "GET /api/v2/agents/{session_id}/messages", class: noVersion, handler: "(*server).listAgentMessagesV2"},
	// Calls documentOwnerFromRequest -> loadArtifact (discards artifact.Versions).
	{route: "GET /api/v2/artifacts/{id}/comments", class: versionMetadata, handler: "(*server).listArtifactCommentsV2"},
	{route: "GET /api/v2/broadcasts", class: noVersion, handler: "(*server).listBroadcastsV2"},
	{route: "GET /api/v2/broadcasts/{id}", class: noVersion, handler: "(*server).getBroadcast"},
	{route: "GET /api/v2/comments/{id}", class: noVersion, handler: "(*server).getCommentV2"},
	{route: "GET /api/v2/comments/{id}/body", class: noVersion, handler: "(*server).getCommentBodyV2"},
	{route: "GET /api/v2/comments/{id}/corrections", class: noVersion, handler: "(*server).listCommentCorrectionsV2"},
	// Calls readCommentThreadFollowers -> threadreach.RecipientsQuery and specCredits -> threadreach.PrimaryDocumentAuthorsQuery, both over threadreach.DocumentCreditsSQL (v.number, v.authors).
	{route: "GET /api/v2/comments/{id}/followers", class: versionMetadata, handler: "(*server).listCommentThreadFollowers"},
	{route: "GET /api/v2/issues/{key}/comments", class: noVersion, handler: "(*server).listIssueCommentsV2"},
	{route: "GET /api/v2/issues/{key}/messages", class: noVersion, handler: "(*server).listIssueMessagesV2"},
	{route: "GET /api/v2/messages/{id}", class: noVersion, handler: "(*server).getMessageV2"},
	{route: "GET /api/v2/messages/{id}/corrections", class: noVersion, handler: "(*server).listMessageCorrectionsV2"},
})

var _ = AddTourSteps("documents-posts", documentsPostsTourSteps)

// documentsPostsTourSteps are the route tour's steps of a document's comments: the read, and a
// comment written on it.
func documentsPostsTourSteps() []tourStep {
	alice := tourPerson("alice")
	documentMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	onProjectDocument := func(query url.Values, body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.document(t)}, Query: query, Body: body, As: alice}
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/artifacts/{id}/comments", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				document := tour.document(t)
				tour.documentComment(t, document)
				return tourRequest{Path: map[string]string{"id": document}, As: alice}
			},
			Missing: documentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/comments", Status: http.StatusCreated,
			Setup:   onProjectDocument(nil, map[string]any{"body": "A comment the tour leaves on a document."}),
			Missing: documentMissing,
		},
	}
}

var _ = AddTourSteps("threads", threadsTourSteps)

// threadsTourSteps are the route tour's steps of the comments, messages and broadcasts: the
// routes, the states of PUT /api/v2/comments/{id}/state, a follow-up reply, and the reads with
// what include= and the filters add.
func threadsTourSteps() []tourStep {
	alice := tourPerson("alice")
	// The session the tour's listener delivers to, writing under the shared agent token as an
	// agent's session does, naming itself in actor.
	recipient := tourBearer("agent-token")
	asRecipient := map[string]any{"kind": "session", "id": tourRecipient}
	commentMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.CommentNotFound}}
	messageMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.MessageNotFound}}
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	// on is a setup that makes the object param names with object and sends query, body and as.
	on := func(param string, object func(*testing.T, *routeTour) string, query url.Values, body any, as tourCaller) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{param: object(t, tour)}, Query: query, Body: body, As: as}
		}
	}
	comment := func(t *testing.T, tour *routeTour) string { return tour.comment(t, tour.issue(t)) }
	mentioned := func(t *testing.T, tour *routeTour) string { return tour.mentionedComment(t, tour.issue(t)) }
	targeted := func(t *testing.T, tour *routeTour) string { return tour.targetedMessage(t, tour.issue(t)) }
	issueKey := func(t *testing.T, tour *routeTour) string { return tour.issue(t).Key }
	commentState := func(name string, object func(*testing.T, *routeTour) string, body map[string]any) tourStep {
		return tourStep{
			Method: http.MethodPut, Pattern: "/comments/{id}/state", Name: name, Status: http.StatusOK,
			Setup: on("id", object, nil, body, alice), Missing: commentMissing,
		}
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/comments/{id}", Status: http.StatusOK,
			Setup: on("id", comment, nil, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}", Name: "with its blocks", Status: http.StatusOK,
			Setup: on("id", comment, url.Values{"include": {"blocks"}}, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/comments/{id}", Status: http.StatusOK,
			Setup: on("id", comment, nil, map[string]any{"body": "A toured comment, edited."}, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/comments/{id}", Status: http.StatusOK,
			Setup: on("id", comment, nil, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/corrections", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *routeTour) string { return tour.editedComment(t, tour.issue(t)) }, nil, nil, alice),
			Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/corrections", Name: "a deleted comment's, from an after", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				id := tour.editedComment(t, tour.issue(t))
				if deleted := dispatchRequest(t, tour.handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice"); deleted.Code != http.StatusOK {
					t.Fatalf("delete comment: %d %s", deleted.Code, deleted.Body.String())
				}
				after := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano) + ",1"
				return tourRequest{Path: map[string]string{"id": id}, Query: url.Values{"after": {after}, "limit": {"1"}}, As: alice}
			},
			Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/body", Status: http.StatusOK,
			Setup: on("id", comment, nil, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/followers", Status: http.StatusOK,
			Setup: on("id", comment, nil, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/comments/{id}/body", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				id := comment(t, tour)
				_, etag := commentBodyRead(t, tour.handler, id)
				return tourRequest{
					Path: map[string]string{"id": id}, Body: map[string]any{"body": "A toured comment, saved over the body it read."},
					As: alice, Header: http.Header{"If-Match": {etag}},
				}
			},
			Missing: commentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/comments/{id}/deliveries", Status: http.StatusCreated,
			Setup: on("id", mentioned, nil, map[string]any{"delivery": "btw"}, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/comments/{id}/replies", Status: http.StatusCreated,
			Setup: on("id", mentioned, nil, map[string]any{
				"actor": asRecipient, "attempt": 1, "body": "The tour can ship.",
			}, recipient),
			Missing: commentMissing,
		},
		commentState("resolved", comment, map[string]any{"state": "resolved"}),
		commentState("open", func(t *testing.T, tour *routeTour) string { return tour.resolvedComment(t, tour.issue(t)) },
			map[string]any{"state": "open"}),
		commentState("accepted", func(t *testing.T, tour *routeTour) string { return tour.suggestion(t, tour.issue(t), true) },
			map[string]any{"state": "accepted"}),
		commentState("rejected", func(t *testing.T, tour *routeTour) string { return tour.suggestion(t, tour.issue(t), false) },
			map[string]any{"state": "rejected"}),
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comments", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.comment(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comments", Name: "one document's, a page of one", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.suggestion(t, issue, true)
				return tourRequest{
					Path: map[string]string{"key": issue.Key}, Query: url.Values{"artifact": {issue.Document}, "limit": {"1"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/comments", Status: http.StatusCreated,
			Setup: on("key", issueKey, nil, map[string]any{"body": "A comment the tour leaves on an issue."}, alice), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/messages/{id}", Status: http.StatusOK,
			Setup: on("id", targeted, nil, nil, alice), Missing: messageMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/messages/{id}", Status: http.StatusOK,
			Setup: on("id", targeted, nil, map[string]any{"body": "Is the tour green yet?"}, alice), Missing: messageMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/messages/{id}", Status: http.StatusOK,
			Setup: on("id", targeted, nil, nil, alice), Missing: messageMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/messages/{id}/corrections", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *routeTour) string { return tour.editedMessage(t, tour.issue(t)) }, nil, nil, alice),
			Missing: messageMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/messages/{id}", Name: "a direct conversation read as its session, with the blocks",
			Status: http.StatusOK,
			Setup: on("id", func(t *testing.T, tour *routeTour) string { return tour.directMessage(t) },
				url.Values{"session": {tourRecipient}, "include": {"blocks"}}, nil, recipient),
			Missing: messageMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/messages/{id}/deliveries", Status: http.StatusCreated,
			Setup: on("id", targeted, nil, map[string]any{"delivery": "btw"}, alice), Missing: messageMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/messages/{id}/deliveries/{attempt}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"id": tour.directMessage(t), "attempt": "1"},
					Body: map[string]any{"state": "accepted", "actor": asRecipient}, As: recipient,
				}
			},
			Missing: []tourMissing{
				{Param: "id", Value: uuid.NewString(), Code: apicode.MessageNotFound},
				{Param: "attempt", Value: "9", Code: apicode.DeliveryNotFound},
			},
		},
		{
			Method: http.MethodPost, Pattern: "/messages/{id}/replies", Status: http.StatusCreated,
			Setup:   on("id", targeted, nil, map[string]any{"actor": asRecipient, "attempt": 1, "body": "Green."}, recipient),
			Missing: messageMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/messages/{id}/replies", Name: "a follow-up", Status: http.StatusCreated,
			Setup: on("id", func(t *testing.T, tour *routeTour) string { return tour.answeredMessage(t, tour.issue(t)) },
				url.Values{"follow_up": {"true"}}, map[string]any{"actor": asRecipient, "attempt": 1, "body": "Still green."}, recipient),
			Missing: messageMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/messages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.targetedMessage(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/messages", Status: http.StatusCreated,
			Setup: on("key", issueKey, nil, map[string]any{
				"body": "A message the tour posts.", "target": "session:" + tourRecipient, "delivery": "btw",
			}, alice),
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/messages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.directMessage(t)
				return tourRequest{Path: map[string]string{"session_id": tourRecipient}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/messages", Name: "the unread ones", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"session_id": tourRecipient}, Query: url.Values{"unread": {"true"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/messages", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"session_id": tourRecipient},
					Body: map[string]any{"body": "A BTW the tour sends.", "delivery": "btw"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/broadcasts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.broadcast(t)
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/broadcasts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Body: map[string]any{"body": "The tour passes through.", "delivery": "btw", "session_ids": []string{tourRecipient}},
					As:   alice,
				}
			},
			// Each recipient's delivery runs behind the first answer, and a repeat answers its
			// attempts as they stand (replayBroadcast), the attempt the first answer showed pending
			// sent by then.
			ReplayMoves: []string{"recipients.*.message.deliveries"},
		},
		{
			Method: http.MethodGet, Pattern: "/broadcasts/{id}", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *routeTour) string { return tour.broadcast(t) }, nil, nil, alice),
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.BroadcastNotFound}},
		},
	}
}

var _ = AddDelegationOperationRows(map[string]bool{
	"POST /api/v2/issues/{key}/comments":   true,
	"POST /api/v2/artifacts/{id}/comments": true,
	"POST /api/v2/comments/{id}/replies":   true,
	"POST /api/v2/issues/{key}/messages":   true,
	"POST /api/v2/messages/{id}/replies":   true,
	"PUT /api/v2/comments/{id}/state":      true,
})
