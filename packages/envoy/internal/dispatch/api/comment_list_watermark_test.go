package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func commentListOf(key string) string {
	return "/api/v1/issues/" + key + "/comments"
}

func commentListValidator(t *testing.T, handler http.Handler, target, what string) string {
	t.Helper()
	return listETagOf(t, listRead(t, handler, target, listReadOptions{trees: true}), what)
}

func requireMovedValidator(t *testing.T, handler http.Handler, target, before, write string) string {
	t.Helper()
	response := listRead(t, handler, target, listReadOptions{trees: true, etag: before})
	if response.Code == http.StatusNotModified {
		t.Fatalf("after %s, GET %s answers 304 to the validator %s it gave before: its reader is told nothing changed",
			write, target, before)
	}
	moved := listETagOf(t, response, "GET "+target+" after "+write)
	if moved == before {
		t.Fatalf("after %s, GET %s answers the validator %s it gave before it", write, target, before)
	}
	return moved
}

func commentWatermark(t *testing.T, database *store.Store, key string) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce((select seq from comment_watermarks where issue_key = $1), 0)`, key).Scan(&seq); err != nil {
		t.Fatalf("read %s's comment watermark: %v", key, err)
	}
	return seq
}

// A delivery claim moves the comment list's validator although it appends no event and leaves the
// issue's last_seq where it was. The claim is the insert openCommentDeliveryAttempt makes in the
// server's own first delivery transaction, and it is one of the two writes that rule out the
// feed's validator for this list: a reader holding an ETag over last_seq would be answered 304
// while the list now shows an attempt it has never seen.
func TestADeliveryClaimMovesTheCommentListsValidator(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "CLAIMW", "A delivery claim", "A spec")
	comment := createReferenceAPIComment(t, handler, issue.Key, "A comment a session is to be told about.")
	target := commentListOf(issue.Key)
	before := commentListValidator(t, handler, target, "GET "+target)
	lastSeq := issueLastSeq(t, database, issue.Key)

	ctx := context.Background()
	tx, err := served.begin(ctx)
	if err != nil {
		t.Fatalf("open the claim's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := openCommentDeliveryAttempt(ctx, tx, comment, ResolvedMention{Target: "session:s1", Delivery: "steer"}, nil); err != nil {
		t.Fatalf("claim the delivery attempt: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the claim: %v", err)
	}

	if moved := issueLastSeq(t, database, issue.Key); moved != lastSeq {
		t.Fatalf("the issue's last_seq moved from %d to %d; this case needs a write that appends no event", lastSeq, moved)
	}
	requireMovedValidator(t, handler, target, before, "the delivery claim")
	answered := listRead(t, handler, target, listReadOptions{trees: true})
	if _, held := valueAt(t, answered, "0.deliveries.0"); !held {
		t.Errorf("the answer carries no delivery attempt:\n\t%s", answered.Body.String())
	}
}

// The resolution the relay records on its claimed attempt before it sends moves the validator too,
// on the same terms: recordCommentIntentResolution writes the session the frame is going to onto
// the pending row in a transaction of its own and appends no event, and the list shows that
// session.
func TestADeliveryResolutionMovesTheCommentListsValidator(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "RESOLVEW", "A delivery resolution", "A spec")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "A comment whose delivery is about to be resolved.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	target := commentListOf(issue.Key)

	ctx := context.Background()
	intent := model.DeliveryIntent{PostKind: model.IntentPostComment, PostID: comment.ID, Target: "session:s1", Attempt: 1}
	claim := attemptClaim{attempt: 1}
	if err := database.Pool.QueryRow(ctx, `
		select i.id::text, d.claimed_at from delivery_intents i
		join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		where i.post_kind = 'comment' and i.post_id = $1 and i.target = 'session:s1' and i.attempt = 1
	`, comment.ID).Scan(&intent.ID, &claim.claimedAt); err != nil {
		t.Fatalf("read the mention's intent and the claim its write committed: %v", err)
	}
	stored, err := served.loadComment(ctx, database.Pool, comment.ID)
	if err != nil {
		t.Fatalf("load comment %s: %v", comment.ID, err)
	}

	before := commentListValidator(t, handler, target, "GET "+target+" after the write")
	lastSeq := issueLastSeq(t, database, issue.Key)
	resolved := ResolvedMention{Target: "session:s1", Delivery: "steer", SessionID: new("s1")}
	recorded, _, _, held, err := served.recordCommentIntentResolution(ctx, intent, stored, resolved, claim, nil)
	if err != nil {
		t.Fatalf("record the delivery's resolution: %v", err)
	}
	if !held || recorded.SessionID == nil || *recorded.SessionID != "s1" {
		t.Fatalf("the resolution was not written onto the claimed attempt: held=%t row=%#v", held, recorded)
	}

	if moved := issueLastSeq(t, database, issue.Key); moved != lastSeq {
		t.Fatalf("the issue's last_seq moved from %d to %d; this case needs a write that appends no event", lastSeq, moved)
	}
	requireMovedValidator(t, handler, target, before, "the delivery's resolution")
}

// Every write of a comment moves the validator of the list it is on: the create, the edit, the
// resolve, the reopen, and the delete, which no route makes and a repair or a test makes straight
// through SQL. The triggers carry no column list for exactly this reason - whatever a write
// writes, the list that shows it moves.
func TestEveryCommentWriteMovesTheCommentListsValidator(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "WRITEW", "Every comment write", "A spec")
	target := commentListOf(issue.Key)
	etag := commentListValidator(t, handler, target, "GET "+target+" before any comment")

	comment := createReferenceAPIComment(t, handler, issue.Key, "The **first** wording of this comment.")
	etag = requireMovedValidator(t, handler, target, etag, "the comment was created")

	requireEdit(t, "edit the comment", editCommentAs(t, handler, comment.ID, "The second wording of this comment.", nil, nil))
	etag = requireMovedValidator(t, handler, target, etag, "the comment was edited")

	for _, action := range []string{"resolve", "reopen"} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/"+action, map[string]any{}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s the comment: status=%d body=%s", action, response.Code, response.Body.String())
		}
		etag = requireMovedValidator(t, handler, target, etag, "the comment was "+action+"d")
	}

	if _, err := database.Pool.Exec(context.Background(), `delete from comments where id = $1`, comment.ID); err != nil {
		t.Fatalf("delete the comment: %v", err)
	}
	requireMovedValidator(t, handler, target, etag, "the comment was deleted")
}

// A mention row written and a mention row removed each move the validator, though neither touches
// the comment and neither appends an event: the list carries every comment's mentions
// (hydrateCommentSideTables), so a reader answered 304 across either would hold a list that is no
// longer the one Dispatch would answer.
func TestAMentionWrittenAndRemovedEachMoveTheCommentListsValidator(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "MENTIONW", "A mention row", "A spec")
	comment := createReferenceAPIComment(t, handler, issue.Key, "A comment a mention is about to be written on.")
	target := commentListOf(issue.Key)
	etag := commentListValidator(t, handler, target, "GET "+target)
	lastSeq := issueLastSeq(t, database, issue.Key)

	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, 'session:s1', 'steer', 's1')
	`, comment.ID); err != nil {
		t.Fatalf("write the mention: %v", err)
	}
	etag = requireMovedValidator(t, handler, target, etag, "the mention was written")

	if _, err := database.Pool.Exec(ctx, `delete from comment_mentions where comment_id = $1`, comment.ID); err != nil {
		t.Fatalf("remove the mention: %v", err)
	}
	requireMovedValidator(t, handler, target, etag, "the mention was removed")

	if moved := issueLastSeq(t, database, issue.Key); moved != lastSeq {
		t.Fatalf("the issue's last_seq moved from %d to %d; neither mention write appends an event", lastSeq, moved)
	}
}

// The block index's re-index of an owed post moves the validator of the comment list showing a
// reply that names one of its blocks, though it writes no row of comments, comment_mentions or
// comment_deliveries and appends no event (refs.IndexOwedItemBlocks). A reply carries
// the text of the block it answers, read from the post's block rows (refs.ReplyBlocks):
// a block of the comment it answers, or a part of the ask it was asked under. Each post's stored
// excerpt and body checksum differ from the current index output, so the index rewrites the
// excerpt. Nothing else writes between the two reads; the list's validator must change with
// the reply's text.
func TestTheBlockIndexOfAnOwedPostMovesTheCommentListsValidator(t *testing.T) {
	t.Parallel()
	for _, post := range []struct {
		name, project, blocks, state, item, text string
		kind                                     refs.ItemKind
		write                                    func(t *testing.T, handler http.Handler, key string) (string, map[string]any)
	}{
		{
			name: "a block of the comment the reply answers", project: "REINDEXC",
			blocks: "comment_blocks", state: "comment_block_state", item: "comment_id", kind: refs.ItemComment,
			text: "Beta.",
			write: func(t *testing.T, handler http.Handler, key string) (string, map[string]any) {
				parent := createReferenceAPIComment(t, handler, key, "Alpha.\n\nBeta.")
				return parent.ID, map[string]any{"body": "On beta.", "reply_to": parent.ID, "reply_to_block": "b2"}
			},
		},
		{
			name: "a part of the ask the reply was asked under", project: "REINDEXA",
			blocks: "ask_blocks", state: "ask_block_state", item: "ask_id", kind: refs.ItemAsk,
			text: "Monday — Ship at the start of the week.",
			write: func(t *testing.T, handler http.Handler, key string) (string, map[string]any) {
				ask := createPartAsk(t, handler, key, "Which day do we ship?",
					map[string]string{"label": "Monday", "description": "Ship at the start of the week."},
					map[string]string{"label": "Tuesday"})
				return ask.ID, map[string]any{"body": "Monday works for us.", "ask_id": ask.ID, "reply_to_block": "b2"}
			},
		},
	} {
		t.Run(post.name, func(t *testing.T) {
			t.Parallel()
			const older = "As an older build cut it."
			handler, database := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, post.project, "A re-indexed post", "A spec")
			id, input := post.write(t, handler, issue.Key)
			reply := createThreadComment(t, handler, issue.Key, input, "alice")
			ctx := context.Background()
			if tag, err := database.Pool.Exec(ctx, `update `+post.blocks+` set excerpt = $2 where `+post.item+` = $1::uuid and block_id = 'b2'`,
				id, older); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("write b2 of %s %s as an older build cut it: %s, %v", post.kind, id, tag, err)
			}
			if tag, err := database.Pool.Exec(ctx, `update `+post.state+` set body_sha256 = 'an older build''s sum', owed_at = now() where `+post.item+` = $1::uuid`,
				id); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("owe %s %s its block index, with the sum an older build wrote: %s, %v", post.kind, id, tag, err)
			}
			target := commentListOf(issue.Key)
			first := listRead(t, handler, target, listReadOptions{trees: true})
			before := listETagOf(t, first, "GET "+target+" before the block index")
			requireReplyBlockText(t, first, reply.ID, older, "before the block index")
			lastSeq, seq := issueLastSeq(t, database, issue.Key), commentWatermark(t, database, issue.Key)

			if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool, refs.OwedItemBlock{Kind: post.kind, ID: id}, testOrigins); err != nil || !indexed {
				t.Fatalf("the block index indexed %s %s = %v (%v), want it indexed", post.kind, id, indexed, err)
			}
			if moved := issueLastSeq(t, database, issue.Key); moved != lastSeq {
				t.Fatalf("the issue's last_seq moved from %d to %d; this case needs a write that appends no event", lastSeq, moved)
			}
			if raised := commentWatermark(t, database, issue.Key); raised <= seq {
				t.Errorf("the block index left the watermark of %s at %d, was %d; want it raised, since an index no comment owes moves nothing else", issue.Key, raised, seq)
			}
			requireMovedValidator(t, handler, target, before, "the block index rewrote the block the reply names")
			requireReplyBlockText(t, listRead(t, handler, target, listReadOptions{trees: true}), reply.ID, post.text, "after the block index")
		})
	}
}

// The first index of a comment's blocks moves no watermark, in this build and in the one before it,
// and each list holding a reply to one of those blocks answers a new validator and the reply's
// quote all the same: the validator names the comments owed that index and when each was owed it,
// whether few posts of the database owe one or more than the statement reads whole
// (owedIndexesReadWhole). A quote whose block is written by nothing keeps the list's validator.
func TestAQuoteThatComesWithItsPostsFirstIndexMovesEachCommentListsValidator(t *testing.T) {
	t.Parallel()
	for _, list := range []struct {
		name, project, target string
		document              bool
		owing                 int
	}{
		{name: "an issue's list", project: "LATEA", target: "/api/v1/issues/%s/comments"},
		{name: "an issue's thread page", project: "LATEB", target: "/api/v1/issues/%s/comments?order=activity"},
		{name: "an issue's v2 page", project: "LATEC", target: "/api/v2/issues/%s/comments"},
		{name: "a document's list", project: "LATED", target: "/api/v1/artifacts/%s/comments", document: true},
		{name: "a document's v2 page", project: "LATEF", target: "/api/v2/artifacts/%s/comments", document: true},
		{name: "an issue's list while the most posts read whole owe an index", project: "LATEG", target: "/api/v1/issues/%s/comments", owing: owedIndexesReadWhole - 1},
		{name: "an issue's list while one post more owes an index", project: "LATEH", target: "/api/v1/issues/%s/comments", owing: owedIndexesReadWhole},
		{name: "a document's list while many posts owe an index", project: "LATEI", target: "/api/v1/artifacts/%s/comments", document: true, owing: 2 * owedIndexesReadWhole},
	} {
		t.Run(list.name, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			ctx := context.Background()
			issue := createInteractionIssue(t, handler, list.project, "A late quote", "A spec")
			owner, posts := issue.Key, commentListOf(issue.Key)
			if list.document {
				owner = createProjectDocument(t, handler, list.project, "Design notes", "# Design notes\n").ID
				posts = "/api/v1/artifacts/" + owner + "/comments"
			}
			target := fmt.Sprintf(list.target, owner)
			write := func(input map[string]any) string {
				t.Helper()
				response := dispatchRequest(t, handler, http.MethodPost, posts, input, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("POST %s: status=%d body=%s", posts, response.Code, response.Body.String())
				}
				return decodeBody[model.Comment](t, response).ID
			}
			post := write(map[string]any{"body": "Alpha.\n\nBeta."})
			reply := write(map[string]any{"body": "On beta.", "reply_to": post, "reply_to_block": "b2"})
			if _, err := database.Pool.Exec(ctx, `
				insert into comments (issue_key, author, body)
				select $1, '{"kind":"user","id":"alice"}', 'A post that owes its index.' from generate_series(1, $2)
			`, issue.Key, list.owing); err != nil {
				t.Fatalf("write %d posts that owe an index: %v", list.owing, err)
			}
			unindex := func(owed string) {
				t.Helper()
				if tag, err := database.Pool.Exec(ctx, `delete from comment_blocks where comment_id = $1::uuid`, post); err != nil || tag.RowsAffected() != 2 {
					t.Fatalf("delete the block rows of comment %s: %s, %v", post, tag, err)
				}
				if tag, err := database.Pool.Exec(ctx, `update comment_block_state set revision = 0, next_block = 1, body_sha256 = null, owed_at = `+owed+` where comment_id = $1::uuid`,
					post); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("leave comment %s without its index: %s, %v", post, tag, err)
				}
			}
			watermark := func() (seq int64) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `select seq from comment_watermarks where coalesce(issue_key, artifact_id::text) = $1`, owner).Scan(&seq); err != nil {
					t.Fatalf("read the watermark of %s: %v", owner, err)
				}
				return seq
			}

			index := func() {
				t.Helper()
				if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool, refs.OwedItemBlock{Kind: refs.ItemComment, ID: post}, testOrigins); err != nil || !indexed {
					t.Fatalf("the block index indexed comment %s = %v (%v), want it indexed", post, indexed, err)
				}
			}

			unindex("now()")
			var owing int
			if err := database.Pool.QueryRow(ctx, `select count(*) from comment_block_state where owed_at is not null`).Scan(&owing); err != nil || owing != list.owing+1 {
				t.Fatalf("%d posts owe an index (%v), want %d", owing, err, list.owing+1)
			}
			first := listRead(t, handler, target, listReadOptions{trees: true})
			before := listETagOf(t, first, "GET "+target+" before the index")
			if quote := listedQuote(t, first, reply); quote != nil {
				t.Fatalf("before the index, GET %s quotes %q, want no quote", target, *quote)
			}
			seq := watermark()
			index()
			if after := watermark(); after != seq {
				t.Fatalf("the first index moved the watermark from %d to %d; this case needs an index that moves none", seq, after)
			}
			requireMovedValidator(t, handler, target, before, "the first index wrote the block the reply names")
			quoted := listRead(t, handler, target, listReadOptions{trees: true})
			if quote := listedQuote(t, quoted, reply); quote == nil || *quote != "Beta." {
				t.Fatalf("after the index, GET %s quotes %v, want %q: %s", target, quote, "Beta.", quoted.Body.String())
			}

			unindex("now()")
			if after := watermark(); after != seq {
				t.Fatalf("owing the index again moved the watermark from %d to %d; this case needs a mark that moves none", seq, after)
			}
			if again := listETagOf(t, listRead(t, handler, target, listReadOptions{trees: true}), "GET "+target+" with the index owed again"); again == before {
				t.Fatalf("GET %s answers the validator %s for an index owed again, and gave it for the index owed before", target, again)
			}

			index()
			unindex("null")
			if err := database.Pool.QueryRow(ctx, `update comments set edited_at = now() where id = $1::uuid returning 1`, post).Scan(new(int)); err != nil {
				t.Fatalf("write comment %s again: %v", post, err)
			}
			never := listRead(t, handler, target, listReadOptions{trees: true})
			etag := listETagOf(t, never, "GET "+target+" with a block no index is owed")
			if quote := listedQuote(t, never, reply); quote != nil {
				t.Fatalf("with no block row, GET %s quotes %q, want no quote", target, *quote)
			}
			requireNotModified(t, listRead(t, handler, target, listReadOptions{trees: true, etag: etag}), etag,
				"GET "+target+" while a reply names a block no index is owed")
		})
	}
}

// While many posts of other owners owe their first index, a list's validator reads no more of them
// than it needs to know that they are too many to read whole.
func TestACommentListsValidatorReadsFewOfTheManyPostsThatOweAnIndex(t *testing.T) {
	t.Parallel()
	const owing = 4000
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "LATEK", "A short list", "A spec")
	other := createInteractionIssue(t, handler, "LATEK", "A long list", "A spec")
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', 'A post that owes its index.' from generate_series(1, $2)
	`, other.Key, owing); err != nil {
		t.Fatalf("write %d posts that owe an index: %v", owing, err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze comments, comment_block_state`); err != nil {
		t.Fatalf("analyze the posts: %v", err)
	}
	limit := fmt.Sprintf(" limit %d", owedIndexesReadWhole+1)
	if !strings.Contains(issueCommentListBasisQuery, limit) {
		t.Fatalf("the validator's statement holds no %q, which the control takes out", limit)
	}
	handled := func(statement string) (json.RawMessage, float64) {
		plan, _ := explaintest.AnalyzedPlan(t, ctx, database.Pool, statement, issue.Key)
		return plan, explaintest.RowsHandled(explaintest.Nodes(t, plan))
	}
	bounded := func(rows float64) func(testing.TB) {
		return func(tb testing.TB) {
			if rows > 4*owedIndexesReadWhole {
				tb.Errorf("the validator of a list of no post handles %.0f rows while %d posts of another issue owe an index, want at most %d", rows, owing, 4*owedIndexesReadWhole)
			}
		}
	}
	plan, rows := handled(issueCommentListBasisQuery)
	bounded(rows)(t)
	if t.Failed() {
		t.Log(explaintest.Outline(t, plan))
	}
	whole, all := handled(strings.ReplaceAll(issueCommentListBasisQuery, limit, ""))
	explaintest.RequireControlFails(t, "the statement with no limit", "which reads every owed post", "a bounded read from a whole one", whole, bounded(all))
}

func listedQuote(t *testing.T, response *httptest.ResponseRecorder, reply string) *string {
	t.Helper()
	var read func(any) (*string, bool)
	read = func(value any) (*string, bool) {
		switch value := value.(type) {
		case []any:
			for _, entry := range value {
				if quote, found := read(entry); found {
					return quote, true
				}
			}
		case map[string]any:
			if value["id"] == reply {
				if block, ok := value["reply_block"].(map[string]any); ok {
					text, _ := block["text"].(string)
					return &text, true
				}
				return nil, true
			}
			for _, entry := range value {
				if quote, found := read(entry); found {
					return quote, true
				}
			}
		}
		return nil, false
	}
	quote, found := read(decodeBody[any](t, response))
	if !found {
		t.Fatalf("the list omits the reply %s: %s", reply, response.Body.String())
	}
	return quote
}

// The boot's restoration of a decided ask's wording writes the ask's parts again with no event and
// no row of comments, comment_mentions or comment_deliveries, and it indexes the asks of many
// owners in one batch with no owner lock over them all, so the batch raises the comment lists
// replying to those parts once, after every other statement it sends
// (docs.Service.RestoreDecidedWordings, store.WriteBatch.QueueLast).
// The ask is reworded after its answer, and the reconciled question part shows that rewording
// before restoration.
func TestARestoredDecidedWordingMovesTheCommentListsValidator(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Origins: testOrigins, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = documentService.Shutdown(context.Background()) })
		return documentService
	})
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "RESTOREW", "A restored wording", "A spec")
	ask := createPartAsk(t, handler, issue.Key, "Ship on Monday?",
		map[string]string{"label": "Yes", "description": "Monday."},
		map[string]string{"label": "No", "description": "Later."})
	reply := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On the question.", "ask_id": ask.ID, "reply_to_block": "b1",
	}, "alice")
	answerPartAsk(t, handler, ask, "alice", []string{"Yes"}, "")
	rewordAsAnEarlierRelease(t, database, issue.Key, ask, "Ship on Tuesday?",
		[]model.AskOption{{Label: "Tuesday", Description: "Ship it."}, {Label: "No", Description: "Later."}})
	if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool, refs.OwedItemBlock{Kind: refs.ItemAsk, ID: ask.ID}, testOrigins); err != nil || !indexed {
		t.Fatalf("the reconciliation indexed the reworded ask = %v (%v), want it indexed", indexed, err)
	}
	target := commentListOf(issue.Key)
	first := listRead(t, handler, target, listReadOptions{trees: true})
	before := listETagOf(t, first, "GET "+target+" before the restoration")
	requireReplyBlockText(t, first, reply.ID, "Ship on Tuesday?", "before the restoration")
	lastSeq := issueLastSeq(t, database, issue.Key)

	if restored, _, err := documentService.RestoreDecidedWordings(ctx); err != nil || restored != 1 {
		t.Fatalf("the boot's restoration restored %d asks (%v), want the one ask", restored, err)
	}
	if moved := issueLastSeq(t, database, issue.Key); moved != lastSeq {
		t.Fatalf("the issue's last_seq moved from %d to %d; the restoration appends no event", lastSeq, moved)
	}
	requireMovedValidator(t, handler, target, before, "the restoration wrote the question part the reply names")
	requireReplyBlockText(t, listRead(t, handler, target, listReadOptions{trees: true}), reply.ID, "Ship on Monday?", "after the restoration")
}

// A batch that indexes two items raises the comment lists replying to their blocks after every
// lock its other statements take (store.WriteBatch.QueueLast, refs.ItemIndexing.Queue).
// The held transaction takes ask 2's ask_block_state row and writes a comment on ask 1's
// issue, whose commit raises that list's counter. One batch then indexes ask 1's changed parts,
// then ask 2's, and waits on ask 2's state row. Had the batch raised ask 1's list between the two
// indexes, the held transaction's commit would wait on that counter row while the batch waits on
// the held one, a deadlock Postgres ends by aborting one of them (40P01). Raised last, the batch
// takes no counter row before the held transaction commits, and both commit.
func TestARaiseRunsAfterEveryLockItsBatchTakes(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	type side struct {
		issue string
		ask   model.Ask
	}
	sides := make([]side, 2)
	for index, project := range []string{"RAISEA", "RAISEB"} {
		issue := createInteractionIssue(t, handler, project, "A list a batch raises", "A spec")
		ask := createPartAsk(t, handler, issue.Key, "Which day do we ship?",
			map[string]string{"label": "Monday", "description": "Ship at the start of the week."},
			map[string]string{"label": "Tuesday"})
		createThreadComment(t, handler, issue.Key, map[string]any{
			"body": "Monday works for us.", "ask_id": ask.ID, "reply_to_block": "b2",
		}, "alice")
		sides[index] = side{issue: issue.Key, ask: ask}
	}
	before := make([]string, len(sides))
	for index, side := range sides {
		target := commentListOf(side.issue)
		before[index] = commentListValidator(t, handler, target, "GET "+target)
	}

	batch, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the batch's transaction: %v", err)
	}
	defer func() { _ = batch.Rollback(ctx) }()
	indexings := make([]refs.ItemIndexing, len(sides))
	for index, side := range sides {
		held, err := refs.ReadItemIndex(ctx, batch, refs.ItemAsk, side.ask.ID)
		if err != nil {
			t.Fatalf("read the parts of ask %s: %v", side.ask.ID, err)
		}
		reworded := side.ask
		reworded.Options = []model.AskOption{{Label: "Monday", Description: "Ship on Monday morning."}, {Label: "Tuesday"}}
		reader := refs.NewReader(ctx, batch, side.ask.Author, "ask", side.ask.ID, testOrigins)
		if indexings[index], err = refs.PlanAskParts(held, reader, reworded, refs.AskIndexedText(reworded, false), time.Now()); err != nil {
			t.Fatalf("plan the reworded parts of ask %s: %v", side.ask.ID, err)
		}
	}

	held, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the held transaction: %v", err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	if _, err := held.Exec(ctx, `select 1 from ask_block_state where ask_id = $1::uuid for no key update`, sides[1].ask.ID); err != nil {
		t.Fatalf("take ask 2's state row: %v", err)
	}
	if _, err := held.Exec(ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'A comment the held transaction writes.')
	`, sides[0].issue); err != nil {
		t.Fatalf("write a comment on ask 1's issue: %v", err)
	}
	sent := make(chan error, 1)
	go func() {
		sent <- func() error {
			if err := store.RunWrite(ctx, batch, func(b *store.WriteBatch) error {
				for _, indexing := range indexings {
					indexing.Queue(b)
				}
				return nil
			}); err != nil {
				return err
			}
			return batch.Commit(ctx)
		}()
	}()
	const atAsk2 = "%from ask_block_state where ask_id%for no key update%"
	testwait.Until(t, "the batch to wait on a lock at ask 2's state row (the sessions waiting there)", func() (int, bool) {
		select {
		case err := <-sent:
			t.Fatalf("the batch ended (%v) before it waited on ask 2's state row, so this test proves nothing", err)
		default:
		}
		waiting, err := storetest.CountLockWaits(ctx, database, atAsk2)
		if err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		return waiting, waiting > 0
	})
	if err := held.Commit(ctx); err != nil {
		t.Fatalf("commit the held transaction: %v", err)
	}
	if err := <-sent; err != nil {
		t.Fatalf("the batch that indexes both asks: %v", err)
	}
	for index, side := range sides {
		requireMovedValidator(t, handler, commentListOf(side.issue), before[index], "the batch indexed the parts of ask "+side.ask.ID)
	}
}

func requireReplyBlockText(t *testing.T, response *httptest.ResponseRecorder, reply, text, when string) {
	t.Helper()
	comments := decodeBody[[]struct {
		ID         string            `json:"id"`
		ReplyBlock *model.ReplyBlock `json:"reply_block"`
	}](t, response)
	found := 0
	for _, comment := range comments {
		if comment.ID != reply {
			continue
		}
		found++
		if comment.ReplyBlock == nil || comment.ReplyBlock.Text != text {
			t.Errorf("%s, the list's reply %s names the block %+v, want the text %q", when, reply, comment.ReplyBlock, text)
		}
	}
	if found != 1 {
		t.Fatalf("%s, the list holds the reply %s %d times, want once: %s", when, reply, found, response.Body.String())
	}
}

// The second read of an unchanged comment list builds nothing. It costs the one statement its
// validator is read with and nothing else: no comment row, no mention, no delivery attempt, and
// so no shape, no encode and no compression either. This is the whole point of the watermark -
// the validator over the answer's own bytes could only be known by building the answer - and the
// count below is the number that says the build is gone. The sight gate's resolve of the
// caller's viewer, which every request of the route sends before the handler, is left out
// (withoutViewerResolve), as the sign-in lookup is.
// If this test fails because it is brittle, delete it.
func TestAWarmCommentListReadRunsOnlyItsValidatorsStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:    traced,
		identity: headerIdentity(database),
		settle:   time.Hour,
	})
	key := issueWithComments(t, handler, "WARMW", 5)
	target := commentListOf(key)

	first := listRead(t, handler, target, listReadOptions{trees: true})
	etag := listETagOf(t, first, "the first read of "+target)
	answered := served.listAnswers.answered()
	counter.take()
	second := listRead(t, handler, target, listReadOptions{trees: true, counted: true})
	counted := withoutViewerResolve(t, counter.take())

	if got := listETagOf(t, second, "the second read of "+target); got != etag {
		t.Fatalf("the second read of %s answers %s, want the %s the first gave", target, got, etag)
	}
	if written := served.listAnswers.answered() - answered; written != 1 {
		t.Errorf("the cache wrote %d answers over the second read of %s, want the one it kept", written, target)
	}
	if len(counted) != 1 || !strings.Contains(counted[0], "comment_watermarks") {
		t.Fatalf("the warm read ran %d statements, want the one its validator is read with:\n%s",
			len(counted), strings.Join(roundTripLines(counted), "\n"))
	}
	t.Logf("a warm comment-list read costs %d round trip: %s", len(counted), strings.Join(roundTripLines(counted), "\n"))
}

// No two comment lists of one deploy share a validator: not two issues standing at the same
// counts, and not an issue's whole list and the same list scoped to one of its documents. The
// owner and the ?artifact= scope are hashed in beside the watermark for this, and a validator
// crossed between them is answered the whole list rather than a 304.
func TestNoTwoCommentListsShareAValidator(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	first := createInteractionIssue(t, handler, "SCOPEW", "The first issue", "A spec")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "SCOPEW", "title": "The second issue", "spec": "A spec",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the second issue: status=%d body=%s", created.Code, created.Body.String())
	}
	second := decodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	createReferenceAPIComment(t, handler, first.Key, "A comment on the first issue.")
	createReferenceAPIComment(t, handler, second.Key, "A comment on the second issue.")

	lists := map[string]string{
		commentListOf(first.Key):  "",
		commentListOf(second.Key): "",
		commentListOf(first.Key) + "?artifact=" + first.PrimaryArtifactID: "",
	}
	for target := range lists {
		lists[target] = commentListValidator(t, handler, target, "GET "+target)
	}
	seen := map[string]string{}
	for target, etag := range lists {
		if other, held := seen[etag]; held {
			t.Errorf("GET %s and GET %s answer one validator %s", target, other, etag)
		}
		seen[etag] = target
	}
	crossed := listRead(t, handler, commentListOf(second.Key),
		listReadOptions{trees: true, etag: lists[commentListOf(first.Key)]})
	if crossed.Code != http.StatusOK {
		t.Errorf("GET %s holding the other issue's validator: status=%d, want 200", commentListOf(second.Key), crossed.Code)
	}
}

// A project document's comment list answers under a validator of its own, moves it for a comment
// written on that document, and answers its own 304 with the two Vary lines every list carries:
// it is the same list as an issue's, through the same handler (answerCommentList).
func TestADocumentsCommentListAnswersItsOwnNotModified(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "DOCW", "name": "Documents",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	document := createProjectDocument(t, handler, "DOCW", "Design notes", "# Design notes\n")
	target := "/api/v1/artifacts/" + document.ID + "/comments"

	etag := commentListValidator(t, handler, target, "GET "+target)
	requireListVary(t, listRead(t, handler, target, listReadOptions{trees: true}), "the 200 of GET "+target)
	notModified := listRead(t, handler, target, listReadOptions{trees: true, etag: etag})
	requireNotModified(t, notModified, etag, "GET "+target+" holding its own validator")
	requireListVary(t, notModified, "the 304 of GET "+target)

	written := dispatchRequest(t, handler, http.MethodPost, target, map[string]any{
		"body": "A comment on the document itself.",
	}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("comment on the document: status=%d body=%s", written.Code, written.Body.String())
	}
	requireMovedValidator(t, handler, target, etag, "the document was commented on")
}

// A comment write held open blocks no other write on the same issue. This is what the triggers
// are deferred for: an immediate trigger would take the issue's counter row where the write
// happens and hold it until that transaction ended, so one long-running comment transaction would
// serialise every comment write of its issue for its whole life. The second writer sets a lock
// timeout, so an immediate trigger fails this test in seconds instead of hanging the suite.
func TestACommentWriteHeldOpenBlocksNoOtherWriteOnTheSameIssue(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "HELDW", "A write held open", "A spec")
	ctx := context.Background()

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the held transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'The write that stays open.')
	`, issue.Key); err != nil {
		t.Fatalf("write the uncommitted comment: %v", err)
	}

	other, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the second writer's transaction: %v", err)
	}
	defer func() { _ = other.Rollback(ctx) }()
	if _, err := other.Exec(ctx, `set local lock_timeout = '5s'`); err != nil {
		t.Fatalf("set the second writer's lock timeout: %v", err)
	}
	if _, err := other.Exec(ctx, `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'The write that must not wait.')
	`, issue.Key); err != nil {
		t.Fatalf("the second write on %s waited on the held one: %v", issue.Key, err)
	}
	if err := other.Commit(ctx); err != nil {
		t.Fatalf("the second write on %s could not commit while the first was held open: %v", issue.Key, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the held write: %v", err)
	}

	target := commentListOf(issue.Key)
	if listed := decodeBody[[]map[string]any](t, listRead(t, handler, target, listReadOptions{})); len(listed) != 2 {
		t.Fatalf("the list carries %d comments, want the two both writers committed", len(listed))
	}
}

// Two transactions whose commits overlap each add to the counter. Both write a row the triggers
// watch and both are committed from goroutines of their own, so the second commit's bump waits on
// the first's row lock and is applied to what that commit left, never to what it read before it.
func TestOverlappingCommitsEachAddToTheWatermark(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "RACEW", "Overlapping commits", "A spec")
	ctx := context.Background()
	start := commentWatermark(t, database, issue.Key)

	const writers = 8
	open := make([]pgx.Tx, 0, writers)
	for writer := range writers {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("open writer %d's transaction: %v", writer, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `
			insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'A comment.')
		`, issue.Key); err != nil {
			t.Fatalf("writer %d's comment: %v", writer, err)
		}
		open = append(open, tx)
	}

	var wait sync.WaitGroup
	failures := make([]error, writers)
	for writer, tx := range open {
		wait.Add(1)
		go func() {
			defer wait.Done()
			failures[writer] = tx.Commit(ctx)
		}()
	}
	wait.Wait()
	for writer, err := range failures {
		if err != nil {
			t.Fatalf("writer %d's commit: %v", writer, err)
		}
	}

	if moved := commentWatermark(t, database, issue.Key); moved != start+writers {
		t.Fatalf("the watermark moved from %d to %d over %d committed writes, want %d: bumps were lost",
			start, moved, writers, start+writers)
	}
}
