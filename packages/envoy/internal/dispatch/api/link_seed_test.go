package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// linkSeed is the two readers of the seed writeLinkSeed writes around a linkSeedIssues, which
// holds the issue and the asks it counts. This package's tests count the seed with refs's
// statement and with main's at 16d6d3e2 (refstest.Main16d6d3e2BacklinkCountSQL) and hold the two
// to one answer: the count itself (TestBacklinkCountEqualsTodaysStatement) and the issue read that
// sends it (TestIssueReadAnswerUnchangedInEveryForm).
type linkSeed struct {
	// Author wrote the sources that only their author sees, and Reader is another person, who
	// does not see them: the two count the issue differently.
	Author, Reader model.Actor
}

// linkSeedIssues are the issues and asks a link seed is written around, which the caller makes:
// Issue is the counted one, which has a child and blocks another issue, and Host, of the same
// project Project, holds the documents, comments and the message that cite it; CitedAsk and
// CitingAsk are two open asks of Issue. The count's test writes them as SQL
// (writeLinkSeedIssues); the issue read's test makes them through the API, which writes the
// events an issue read and a read at a past time find them by.
type linkSeedIssues struct {
	Project, Issue, Host string
	CitedAsk, CitingAsk  string
}

// linkSeedAuthor is the person who wrote every source of the seed, and the one person who sees
// the sources only their author sees.
const linkSeedAuthor = `{"kind":"user","id":"alice"}`

// linkSeedPointer is the pointer attribute the seed's block states a link under, beside its
// mentions: a block[] attribute of the block schema, whose kind the store writes as a tuple.
const linkSeedPointer = "serves"

// writeLinkSeedIssues writes, into tx, the project project and four issues of it: <project>-1,
// the counted issue; <project>-2, its child; <project>-3, which it blocks; and <project>-4, the
// host of the sources that cite it; and two open asks of <project>-1. The block is stated in the
// store before the blocked_by row that projects it (writeNeedsTwins): the nodes of <project>-3 and
// <project>-1, and the needs tuple between them.
func writeLinkSeedIssues(t testing.TB, tx pgx.Tx, project string) linkSeedIssues {
	t.Helper()
	ctx := context.Background()
	issue := project + "-1"
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
		t.Fatalf("link seed: create the project: %v", err)
	}
	for number, parent := range []*string{nil, &issue, nil, nil} {
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1 || '-' || $2::int, $1, $2::int, 'Link seed', $3, $4::jsonb, 'U')
		`, project, number+1, parent, linkSeedAuthor); err != nil {
			t.Fatalf("link seed: create issue %d: %v", number+1, err)
		}
	}
	// What the store states of the block is signed by the seed's author, who wrote the issues'
	// rows, at the transaction's start, which the rows take as their created_at.
	var at time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&at); err != nil {
		t.Fatalf("link seed: read the seed's time: %v", err)
	}
	author, blocked := model.Actor{Kind: "user", ID: "alice"}, project+"-3"
	if err := writeNeedsTwins(ctx, tx, []graphstore.Node{
		graphstore.IssueNode(blocked, project, author, at), graphstore.IssueNode(issue, project, author, at),
	}, [][2]string{{blocked, issue}}, author, at); err != nil {
		t.Fatalf("link seed: state the needs of %s: %v", blocked, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into issue_links (issue_key, kind, target_key) values ($1 || '-3', 'blocked_by', $2)
	`, project, issue); err != nil {
		t.Fatalf("link seed: block an issue on the counted one: %v", err)
	}
	issues := linkSeedIssues{Project: project, Issue: issue, Host: project + "-4"}
	for _, ask := range []*string{&issues.CitedAsk, &issues.CitingAsk} {
		if err := tx.QueryRow(ctx, `
			insert into asks (issue_key, author, question) values ($1, $2::jsonb, 'Link seed?') returning id::text
		`, issue, linkSeedAuthor).Scan(ask); err != nil {
			t.Fatalf("link seed: create an ask: %v", err)
		}
	}
	return issues
}

// writeLinkSeed writes, into tx, the links that every arm of the count follows to issues.Issue, and
// the open asks of that issue, whose read counts each:
//
//   - a document attached to the issue;
//   - a document whose blocks state their links in the store as tuples, each carried by a
//     block_refs row that names the block's node: a block stating its mention once, one stating
//     it twice, one that retracted it, one that retracted it and stated it again, one whose
//     tuple no block_refs row carries, one whose node is gone, one only its author sees, and one
//     whose link is a pointer rather than a mention; and a block_refs row that names no node, as
//     a build before the store wrote one;
//   - that document's own mention of the issue, which its blocks hold, and a document with no
//     blocks whose mention stands;
//   - a comment whose current block cites the issue and whose removed block does too, with the
//     comment's own mention, which the current block holds; a comment with no blocks that only its
//     author sees; a message and an ask held by their current blocks the same way; and a mention
//     from a source kind this build cannot read;
//   - the links of the issue's two open asks: CitedAsk cited by a comment, by a block of the
//     document and by a comment's mention of its current part, replied to, and with a removed
//     part also cited; and CitingAsk citing the issue from its current part and cited by nothing.
//
// The rows are written as SQL, as refs's own fixture writes them, because the count is held to
// what the tables hold, not to what a writer of today writes. They are a test file's, as that
// fixture is, so the source censuses of the writers of the store and of its projections, which
// read the module's non-test files alone, hold none of them to the server's writers.
func writeLinkSeed(t testing.TB, tx pgx.Tx, issues linkSeedIssues) linkSeed {
	t.Helper()
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("link seed: %s: %v", what, err)
		}
	}
	scan := func(what, statement string, args ...any) string {
		t.Helper()
		var value string
		if err := tx.QueryRow(ctx, statement, args...).Scan(&value); err != nil {
			t.Fatalf("link seed: %s: %v", what, err)
		}
		return value
	}
	project, issue, host := issues.Project, issues.Issue, issues.Host
	author := linkSeedAuthor

	document := func(issueKey, slug string) (string, string) {
		t.Helper()
		var id, refKey string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, $2, $3, $3, 'doc', $4::jsonb)
			returning id::text, ref_key
		`, issueKey, project, slug, author).Scan(&id, &refKey); err != nil {
			t.Fatalf("link seed: create document %s: %v", slug, err)
		}
		return id, refKey
	}
	document(issue, "attached")
	citing, citingRef := document(host, "notes")
	plain, _ := document(host, "plain")

	// Each ask gets a current part and a removed one of the seed's own, so a block can point at a
	// part of the cited ask and the citing ask's part can hold its link. The ids are the seed's, so
	// an ask made through the API, which indexes its question as a part of its own, keeps it.
	cited, citingAsk := issues.CitedAsk, issues.CitingAsk
	for _, ask := range []string{cited, citingAsk} {
		for _, part := range []struct {
			id       string
			position *int
		}{{id: "seed-1", position: new(100)}, {id: "seed-2"}} {
			exec("index an ask part", `
				insert into ask_blocks (ask_id, block_id, node_id, position, type, text_sha256, excerpt,
				                        made_at, changed_revision, changed_at, removed_at)
				values ($1::uuid, $2, 'ask/' || $1 || '#' || $2, $3, 'paragraph', 'sha', 'excerpt',
				        now(), 1, now(), case when $3::int is null then now() end)
			`, ask, part.id, part.position)
		}
	}
	citedPart := "ask/" + cited + "#seed-1"
	removedCitedPart := "ask/" + cited + "#seed-2"

	// The citing document's blocks, each a node of the store. visibility and state are the node's.
	type block struct {
		id, visibility, state string
	}
	blocks := []block{
		{id: "once", visibility: "project", state: "live"},
		{id: "twice", visibility: "project", state: "live"},
		{id: "retracted", visibility: "project", state: "live"},
		{id: "restated", visibility: "project", state: "live"},
		{id: "uncarried", visibility: "project", state: "live"},
		{id: "gone", visibility: "project", state: "gone"},
		{id: "private", visibility: "author", state: "live"},
		{id: "pointer", visibility: "project", state: "live"},
		{id: "legacy", visibility: "project", state: "live"},
	}
	node := func(id string) string { return citingRef + "#" + id }
	for _, b := range blocks {
		exec("index block "+b.id, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, 'paragraph', 'sha', 'excerpt', 1, now())
		`, citing, b.id, node(b.id))
		exec("store block "+b.id+"'s node", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('block', $1, 'paragraph', $2, $3, now(), $4::jsonb, 0)
		`, node(b.id), b.visibility, b.state, author)
	}
	// tuple states (asserted) or retracts (not asserted) the block's link of kind to the target, in
	// the order called, which is the order of the tuples' seq. carry writes the block_refs row that
	// names the block's node, which is what lets the store's tuple count.
	tuple := func(blockID, kind, toKind, toID string, asserted bool) {
		t.Helper()
		exec("state a tuple of "+blockID, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, $2, $3, $4, now(), $5::jsonb, 0, $6)
		`, node(blockID), kind, toKind, toID, author, asserted)
	}
	carry := func(blockID, kind, toKind, toID string, named bool) {
		t.Helper()
		nodeKind, nodeAddress := any(nil), any(nil)
		if named {
			nodeKind, nodeAddress = "block", node(blockID)
		}
		exec("carry "+blockID+"'s link", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			values ($1::uuid, $2, $3, $4, $5, $6, 1, $7, $8)
		`, citing, blockID, node(blockID), toKind, toID, kind, nodeKind, nodeAddress)
	}
	tuple("once", "mentions", "issue", issue, true)
	carry("once", "mentions", "issue", issue, true)
	tuple("once", "mentions", "ask_block", citedPart, true)
	carry("once", "mentions", "ask_block", citedPart, true)
	tuple("once", "mentions", "ask_block", removedCitedPart, true)
	carry("once", "mentions", "ask_block", removedCitedPart, true)
	tuple("twice", "mentions", "issue", issue, true)
	tuple("twice", "mentions", "issue", issue, true)
	carry("twice", "mentions", "issue", issue, true)
	tuple("retracted", "mentions", "issue", issue, true)
	tuple("retracted", "mentions", "issue", issue, false)
	carry("retracted", "mentions", "issue", issue, true)
	tuple("restated", "mentions", "issue", issue, true)
	tuple("restated", "mentions", "issue", issue, false)
	tuple("restated", "mentions", "issue", issue, true)
	carry("restated", "mentions", "issue", issue, true)
	tuple("uncarried", "mentions", "issue", issue, true)
	tuple("gone", "mentions", "issue", issue, true)
	carry("gone", "mentions", "issue", issue, true)
	tuple("private", "mentions", "issue", issue, true)
	carry("private", "mentions", "issue", issue, true)
	tuple("pointer", linkSeedPointer, "issue", issue, true)
	carry("pointer", linkSeedPointer, "issue", issue, true)
	carry("legacy", "mentions", "issue", issue, false)

	mention := func(fromKind, fromID, toKind, toID string) {
		t.Helper()
		exec("mention "+toID+" from "+fromKind, `
			insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, $3, $4)
		`, fromKind, fromID, toKind, toID)
	}
	// The documents' own mentions: the citing document's, which its blocks hold, and the plain
	// document's, which no block holds.
	mention("artifact", citing, "issue", issue)
	mention("artifact", plain, "issue", issue)

	// A comment whose current block and removed block both cite the issue, and its own mention.
	heldComment := scan("create the comment that holds blocks", `
		insert into comments (issue_key, author, body) values ($1, $2::jsonb, 'two paragraphs') returning id::text
	`, host, author)
	for _, b := range []struct {
		id       string
		position *int
	}{{id: "b1", position: new(0)}, {id: "b2"}} {
		exec("index comment block "+b.id, `
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt,
			                            made_at, changed_revision, changed_at, removed_at)
			values ($1::uuid, $2, 'comment/' || $1 || '#' || $2, $3, 'paragraph', 'sha', 'excerpt',
			        now(), 1, now(), case when $3::int is null then now() end)
		`, heldComment, b.id, b.position)
		exec("cite the issue from comment block "+b.id, `
			insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
			values ($1::uuid, $2, 'comment/' || $1 || '#' || $2, 'issue', $3, 'mentions')
		`, heldComment, b.id, issue)
	}
	mention("comment", heldComment, "issue", issue)

	// A comment with no blocks that only its author sees: its own mention stands, for its author.
	privateComment := scan("create the private comment", `
		insert into comments (issue_key, author, body) values ($1, $2::jsonb, 'only alice sees this') returning id::text
	`, host, author)
	exec("store the private comment's node", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('comment', $1, 'comment', 'author', 'live', now(), $2::jsonb, 0)
	`, privateComment, author)
	mention("comment", privateComment, "issue", issue)

	// A message held by its current block the same way.
	message := scan("create the message", `
		insert into messages (issue_key, author, body) values ($1, $2::jsonb, 'a message') returning id::text
	`, host, author)
	exec("index the message's block", `
		insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
		values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 0, 'paragraph', 'sha', 'excerpt', now(), now())
	`, message)
	exec("cite the issue from the message's block", `
		insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
		values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 'issue', $2, 'mentions')
	`, message, issue)
	mention("message", message, "issue", issue)

	// The citing ask cites the issue from its current part, which holds the ask's own mention.
	exec("cite the issue from the citing ask's part", `
		insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind)
		values ($1::uuid, 'seed-1', 'ask/' || $1 || '#seed-1', 'issue', $2, 'mentions')
	`, citingAsk, issue)
	mention("ask", citingAsk, "issue", issue)

	// The cited ask: a comment's mention of it, a comment's mention of its current part and of its
	// removed one, and a reply, which an ask's count leaves out.
	citer := scan("create the comment citing the ask", `
		insert into comments (issue_key, author, body) values ($1, $2::jsonb, 'about that ask') returning id::text
	`, host, author)
	mention("comment", citer, "ask", cited)
	mention("comment", citer, "ask_block", citedPart)
	mention("comment", citer, "ask_block", removedCitedPart)
	exec("reply to the cited ask", `
		insert into comments (issue_key, author, body, ask_id) values ($1, $2::jsonb, 'an answer', $3::uuid)
	`, issue, author, cited)

	// A source kind this build cannot read, as a newer build would leave it.
	mention("future", "x#y", "issue", issue)

	return linkSeed{
		Author: model.Actor{Kind: "user", ID: "alice"},
		Reader: model.Actor{Kind: "user", ID: "bob"},
	}
}
