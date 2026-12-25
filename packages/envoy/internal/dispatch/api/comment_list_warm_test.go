package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type commentWarmReads struct {
	roundTrips
	treeKeys atomic.Int64
}

func (r *commentWarmReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRead{}) != nil && data.SQL == texttrees.ReadStatement {
		r.treeKeys.Add(int64(len(data.Args[1].([][]byte))))
	}
	return r.roundTrips.TraceQueryStart(ctx, conn, data)
}

func TestAStartingServerWarmsTheCommentListsOfActiveLargeIssues(t *testing.T) {
	t.Parallel()
	reads := &commentWarmReads{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: reads})
	large := createInteractionIssue(t, handler, "WARMC", "Three comments", "A spec").Key
	small := asOfIssue(t, handler, map[string]any{"project": "WARMC", "title": "One comment"}).Key
	quiet := asOfIssue(t, handler, map[string]any{"project": "WARMC", "title": "No recent event"}).Key
	comment := func(key, body string) {
		asOfWrite(t, handler, http.MethodPost, commentListOf(key), map[string]any{"body": unshownText(strings.Repeat(body+" ", 45))}, "alice")
	}
	for _, body := range []string{"First.", "Second.", "Third, with <markup> & an ampersand."} {
		comment(large, body)
		comment(quiet, body)
	}
	comment(small, "Only.")
	awaitBackgroundWrites(t, served)
	seedExec(t, database, "age the quiet issue's newest event",
		`update issues set last_event_at = now() - interval '2 hours' where key = $1`, quiet)

	served.warmCommentLists(t.Context(), commentListWarmPlan{active: time.Hour, minComments: 2, lists: 10})
	for key, want := range map[string]bool{large: true, small: false, quiet: false} {
		kept := served.commentLists.get(commentListKey{owner: key}) != nil
		if kept != want {
			t.Errorf("after startup, the tree-free list of %s is kept: %t, want %t", key, kept, want)
		}
	}
	options := browserListRead
	options.counted = true
	target := commentListOf(large)
	answered := served.listAnswers.answered()
	outline := commentListBody(t, listRead(t, handler, target, options), "first outline read after startup")
	if keys, hits := reads.treeKeys.Load(), served.listAnswers.answered()-answered; keys != 0 || hits != 1 {
		t.Errorf("first outline read requested %d tree keys and had %d answer-cache hits, want 0 keys and 1 hit", keys, hits)
	}
	if whole := wholeCommentList(t, served, issueOwner(large), "", true); !bytes.Equal(outline, whole) {
		t.Fatalf("first outline read differs from the full list build:\n\toutline: %s\n\twhole: %s", abbreviate(outline), abbreviate(whole))
	}
}

func TestACommentListWithTreesBuildsOnKeptPlainRows(t *testing.T) {
	t.Parallel()
	reads := &commentWarmReads{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: reads})
	issue := createInteractionIssue(t, handler, "KEPTR", "Reply blocks in the outline", "A spec").Key
	world := &asOfThreadWorld{handler: handler, served: served, issue: issue}
	parent := world.comment(t, map[string]any{"body": "Alpha & <omega>.\n\nBeta."})
	world.comment(t, map[string]any{"body": unshownText("A **reply** to the second block."), "reply_to": parent, "reply_to_block": "b2"})
	world.settle(t)
	target := commentListOf(issue)
	commentListBody(t, listRead(t, handler, target, listReadOptions{}), "plain read before the edit")
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+parent, map[string]any{"body": "Alpha & <omega>.\n\nBeta, rewritten."}, "alice")
	world.settle(t)

	options := browserListRead
	options.counted = true
	outline := commentListBody(t, listRead(t, handler, target, options), "first outline read after the edit")
	requireCommentOutlineRowsFromKept(t, reads.take())
	if whole := wholeCommentList(t, served, issueOwner(issue), "", true); !bytes.Equal(outline, whole) {
		t.Fatalf("first outline read after the edit differs from the full list build:\n\toutline: %s\n\twhole: %s", abbreviate(outline), abbreviate(whole))
	}
}

func requireCommentOutlineRowsFromKept(t *testing.T, statements []string) {
	t.Helper()
	var marks, whole int
	for _, statement := range statements {
		if strings.Contains(statement, "from comment_list_marks m") {
			marks++
		}
		if strings.Contains(statement, "anchor->>'artifact_id' = $2") && !strings.Contains(statement, "id = any($3::uuid[])") {
			whole++
		}
	}
	if marks != 1 || whole != 0 {
		t.Errorf("outline did not build from kept rows: %d marked-row scans and %d whole-list reads, want 1 and 0", marks, whole)
	}
}

func TestStartupWarmingBoundsTreeReadsOnALargeCommentList(t *testing.T) {
	t.Parallel()
	reads := &commentWarmReads{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: reads})
	issue := createInteractionIssue(t, handler, "WARM", "A large issue", "A spec").Key
	seedLargeWarmCommentList(t, database, issue)
	awaitBackgroundWrites(t, served)

	warmContext := context.WithValue(t.Context(), countedRead{}, true)
	served.warmCommentLists(warmContext, commentListWarmPlan{active: time.Hour, minComments: 10, lists: 1})
	startupKeys := reads.treeKeys.Swap(0)
	if startupKeys != 80+200-20 {
		t.Errorf("startup requested %d tree keys for 4000 comments, want 260 distinct keys for the page and outline", startupKeys)
	}

	options := browserListRead
	options.counted = true
	target := commentListOf(issue) + "?order=activity&person=in&limit=20"
	answered := served.listAnswers.answered()
	first := listRead(t, handler, target, options)
	etag := listETagOf(t, first, "first Threads page")
	var page commentThreadPage
	if err := json.Unmarshal(commentListBody(t, first, "first Threads page"), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Threads) != 20 {
		t.Fatalf("first Threads page has %d threads, want 20", len(page.Threads))
	}
	var pageTrees int
	for _, thread := range page.Threads {
		if len(thread.Comment.BodyTree) > 0 {
			pageTrees++
		}
		for _, reply := range thread.Replies {
			if len(reply.BodyTree) > 0 {
				pageTrees++
			}
		}
	}
	if keys, hits := reads.treeKeys.Swap(0), served.listAnswers.answered()-answered; keys != 0 || pageTrees != 80 || hits != 1 {
		t.Errorf("first Threads page requested %d tree keys, answered %d trees and had %d cache hits, want 0, 80 and 1", keys, pageTrees, hits)
	}
	outline := commentListBody(t, listRead(t, handler, commentListOf(issue), options), "first outline after startup")
	if keys, hits := reads.treeKeys.Swap(0), served.listAnswers.answered()-answered; keys != 0 || hits != 2 {
		t.Errorf("first outline requested %d tree keys with %d cache hits across both requests, want 0 and 2", keys, hits)
	}
	requireOutlineBodyTrees(t, outline, 4000, 200, 0)
	second := listRead(t, handler, target, options)
	if keys, hits := reads.treeKeys.Load(), served.listAnswers.answered()-answered; keys != 0 || hits != 3 {
		t.Errorf("second Threads page requested %d tree keys with %d cache hits across all requests, want 0 and 3", keys, hits)
	}
	if listETagOf(t, second, "second Threads page") != etag || !bytes.Equal(first.Body.Bytes(), second.Body.Bytes()) {
		t.Error("the two Threads reads answered different bytes or ETags")
	}
	t.Logf("startup requested %d tree keys for 4000 comments and the browser's page held %d trees", startupKeys, pageTrees)
}

func TestAnIssueCommentListOnlyIncludesBodyTreesOnItsNewestRows(t *testing.T) {
	t.Parallel()
	reads := &commentWarmReads{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: reads})
	issue := createInteractionIssue(t, handler, "COLDW", "A large issue with cold trees", "A spec").Key
	seedLargeWarmCommentList(t, database, issue)
	awaitBackgroundWrites(t, served)

	options := browserListRead
	options.counted = true
	outline := commentListBody(t, listRead(t, handler, commentListOf(issue), options), "cold outline")
	if keys := reads.treeKeys.Load(); keys != 200 {
		t.Errorf("cold outline requested %d tree keys, want 200", keys)
	}
	requireOutlineBodyTrees(t, outline, 4000, 200, 0)
}

func TestAnOutlineKeepsTheQuotedTreeWhenAReplyLosesItsBodyTree(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "OUTW", "An outline crosses its tree limit", "A spec").Key
	world := &asOfThreadWorld{handler: handler, served: served, issue: issue}
	const piece = "\ufeff# x"
	parent := world.comment(t, map[string]any{"body": "The first block.\n\n" + piece})
	replyID := world.comment(t, map[string]any{"body": "On the second block.", "reply_to": parent, "reply_to_block": "b2"})
	world.settle(t)
	seedExec(t, database, "rows younger than the reply", `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', 'Later comment ' || n
		from generate_series(1, 199) n
	`, issue)
	target := commentListOf(issue)
	before := commentListBody(t, listRead(t, handler, target, browserListRead), "outline before the new comment")
	rows := requireOutlineBodyTrees(t, before, 201, 200, 1)
	reply := rows[1]
	if reply.ID != replyID || reply.ReplyBlock == nil || !strings.HasPrefix(reply.ReplyBlock.Text, piece) {
		t.Fatalf("the reply at the tree boundary did not carry the marked excerpt: %#v", reply.ReplyBlock)
	}
	want := pmdoc.DisplayJSON(pmdoc.PieceMarkdown(reply.ReplyBlock.Text), pmdoc.DisplayBody)
	if !bytes.Equal(sameShape(t, json.RawMessage(reply.ReplyBlock.TextTree)), sameShape(t, want)) {
		t.Fatal("the quoted block was not parsed as a piece")
	}
	if bytes.Equal(sameShape(t, want), sameShape(t, pmdoc.DisplayJSON(reply.ReplyBlock.Text, pmdoc.DisplayBody))) {
		t.Fatal("the marked excerpt does not distinguish piece and whole-text parsing")
	}

	world.comment(t, map[string]any{"body": "This comment pushes the reply out of the body-tree window."})
	world.settle(t)
	after := commentListBody(t, listRead(t, handler, target, browserListRead), "outline after the new comment")
	rows = requireOutlineBodyTrees(t, after, 202, 200, 1)
	oldReply := rows[1]
	if oldReply.ID != replyID || oldReply.ReplyBlock == nil || oldReply.ReplyBlock.Text != reply.ReplyBlock.Text ||
		!bytes.Equal(oldReply.ReplyBlock.TextTree, reply.ReplyBlock.TextTree) {
		t.Fatalf("the older row lost its quoted text or tree: %#v", oldReply.ReplyBlock)
	}
}

func requireOutlineBodyTrees(t *testing.T, body []byte, rowCount, newest, quoteCount int) []shapedComment {
	t.Helper()
	var outline []shapedComment
	if err := json.Unmarshal(body, &outline); err != nil {
		t.Fatal(err)
	}
	if len(outline) != rowCount {
		t.Fatalf("outline has %d rows, want %d", len(outline), rowCount)
	}
	var bodyTrees, olderBodyTrees, quoteTrees int
	for index, comment := range outline {
		if len(comment.BodyTree) > 0 {
			bodyTrees++
			if index < rowCount-newest {
				olderBodyTrees++
			}
		}
		if comment.ReplyBlock != nil && len(comment.ReplyBlock.TextTree) > 0 {
			quoteTrees++
		}
	}
	if bodyTrees != newest || olderBodyTrees != 0 || quoteTrees != quoteCount {
		t.Errorf("outline carried %d body trees, %d older body trees and %d quote trees, want %d, 0 and %d",
			bodyTrees, olderBodyTrees, quoteTrees, newest, quoteCount)
	}
	return outline
}

func seedLargeWarmCommentList(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	const author = `{"kind":"user","id":"alice"}`
	const threads = 1100
	const replies = 2900
	bodies := make([]string, threads+replies)
	label := unshownText("Update")
	for i := range bodies {
		var body strings.Builder
		fmt.Fprintf(&body, "%s %d on the release checks.\n\n", label, i+1)
		for block := range 2 + i%3 {
			fmt.Fprintf(&body, "The **review** of step %d records the command `check --case %d` and the result. See [the run](https://example.test/runs/%d) for the output.\n\n", block+1, i+1, i+block+1)
		}
		bodies[i] = body.String()
	}
	seedExec(t, database, "comment roots and their replies", `
		with roots as (
			insert into comments (id, issue_key, author, body, created_at)
			select lpad(to_hex(n), 32, '0')::uuid, $1, $2::jsonb, body,
			       now() - interval '1 hour' + n * interval '1 second'
			from unnest($3::text[]) with ordinality items(body, n)
			returning id
		)
		insert into comments (issue_key, author, body, reply_to, created_at)
		select $1, $2::jsonb, body, roots.id, now() - interval '20 minutes' + n * interval '1 millisecond'
		from unnest($4::text[]) with ordinality items(body, n)
		join roots on roots.id = lpad(to_hex((n - 1) % $5 + 1), 32, '0')::uuid
	`, issue, author, bodies[:threads], bodies[threads:], threads)
	var comments, roots int
	if err := database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where reply_to is null) from comments where issue_key=$1`, issue).Scan(&comments, &roots); err != nil {
		t.Fatal(err)
	}
	if comments != threads+replies || roots != threads {
		t.Fatalf("seeded %d comments and %d threads, want %d and %d", comments, roots, threads+replies, threads)
	}
	if err := texttrees.For(database).Store(t.Context(), pmdoc.DisplayBody, bodies...); err != nil {
		t.Fatal(err)
	}
}
