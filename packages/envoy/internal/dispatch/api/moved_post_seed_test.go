package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// baseIssueMessage writes body as a message of issueKey by login as a build before release 1
// writes one, and answers its id. This build writes no message, so a test of what search finds of
// a moved post writes the base's own write by SQL: the message row, which the mirror carries to
// the comment with its id and marks moved; its message.created, from which this build's keyword
// fill starts the comment's versions; and its block index and windows (storetest.IndexBaseMessage,
// storetest.WindowBaseMessage), whose message_block rows the mirror carries to the comment's
// marked comment_block windows. The windows wait to be embedded, as a base write leaves them: the
// queue embeds the comment side, the mirror carries each vector back, and the copies triggers copy
// it into moved_comment_vectors, the table the moved posts' arm reads (requireMovedPostCopied).
func baseIssueMessage(t *testing.T, database *store.Store, issueKey, login, body string) string {
	t.Helper()
	ctx := context.Background()
	author := model.Actor{Kind: "user", ID: login}
	actor, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode the base message's author: %v", err)
	}
	message := model.Message{IssueKey: &issueKey, Author: author, Body: body, Deliveries: []model.MessageDelivery{}}
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ($1, $2::jsonb, $3) returning id::text, created_at`,
		issueKey, string(actor), body).Scan(&message.ID, &message.CreatedAt); err != nil {
		t.Fatalf("write the base's message on %s: %v", issueKey, err)
	}
	payload, err := json.Marshal(model.MessageEventPayload{Message: message})
	if err != nil {
		t.Fatalf("encode the base's message.created: %v", err)
	}
	seedExec(t, database, "the base's message.created", `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, (select last_seq from issues where key = $1) + 1, 'message.created', $2::jsonb, $3::jsonb, false)
			returning seq, created_at
		)
		update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
		from appended where issues.key = $1`, issueKey, string(actor), string(payload))
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the base's block index of message %s: %v", message.ID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := storetest.IndexBaseMessage(ctx, tx, message.ID, time.Now(), testOrigins); err != nil {
		t.Fatal(err)
	}
	if err := storetest.WindowBaseMessage(ctx, tx, message.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the base's block index of message %s: %v", message.ID, err)
	}
	var moved bool
	if err := database.Pool.QueryRow(ctx, `select moved from comments where id = $1::uuid`, message.ID).Scan(&moved); err != nil || !moved {
		t.Fatalf("the comment of base message %s: moved=%t err=%v, want the mirror's moved post", message.ID, moved, err)
	}
	return message.ID
}

// movedPost writes body as a message of the world's issue as alice, as the base writes one
// (baseIssueMessage), and answers its id.
func (w *searchAtCutWorld) movedPost(t *testing.T, body string) string {
	t.Helper()
	return baseIssueMessage(t, w.database, w.issue, "alice", body)
}

// reserveMovedPostForItsAuthor gives the comment node of moved post id author-only visibility
// (graphseedtest.SeedAuthorOnly): every read of a moved post tests its reader's sight of the post
// as the comment with its id (refs' loadMovedPostNodes), and the base wrote no comment node, so
// the seed makes it as this build's comment writer states one (graphstore.CommentFacts).
func reserveMovedPostForItsAuthor(t *testing.T, database *store.Store, id string) {
	t.Helper()
	ctx := t.Context()
	var encoded []byte
	var project string
	var at time.Time
	if err := database.Pool.QueryRow(ctx, `
		select c.author::text, i.project_key, c.created_at from comments c join issues i on i.key = c.issue_key where c.id = $1::uuid`,
		id).Scan(&encoded, &project, &at); err != nil {
		t.Fatalf("read moved post %s: %v", id, err)
	}
	var author model.Actor
	if err := json.Unmarshal(encoded, &author); err != nil {
		t.Fatalf("decode the author of moved post %s: %v", id, err)
	}
	node, _ := graphstore.CommentFacts(nil, id, author, at, graphstore.NoEvent, "", "", project, nil)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphseedtest.SeedAuthorOnly(ctx, tx, node)
	}); err != nil {
		t.Fatalf("reserve moved post %s for its author: %v", id, err)
	}
}

// requireMovedPostCopied fails t unless each moved post of ids holds a window, every window of it
// is embedded and marked moved, and moved_comment_vectors holds a copy of each, so a search that
// misses or finds the post reads a post the moved posts' arm can reach.
func requireMovedPostCopied(t *testing.T, database *store.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		var windows, embedded, marked, copies int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*), count(*) filter (where e.embedding is not null), count(*) filter (where e.moved),
			       (select count(*) from moved_comment_vectors v where v.comment_id = $1::uuid)
			  from embeddings e where e.kind = 'comment_block' and split_part(e.id, '#', 1) = 'comment/' || $1`, id).
			Scan(&windows, &embedded, &marked, &copies); err != nil {
			t.Fatalf("read the windows and copies of moved post %s: %v", id, err)
		}
		if windows == 0 || embedded != windows || marked != windows || copies != windows {
			t.Fatalf("moved post %s holds %d windows, %d embedded, %d marked and %d copies, want every window embedded, marked and copied",
				id, windows, embedded, marked, copies)
		}
	}
}

// embedMovedPostAs writes vector onto every window of moved post id, embedded now under identity
// as the queue's embed of a comment_block window writes it, without windowing or embedding any
// other owner as processAllPending would, and fails t unless every window is then copied
// (requireMovedPostCopied) under project, its issue's, the one project whose copies a search
// naming that project reads.
func embedMovedPostAs(t *testing.T, database *store.Store, id, identity, project string, vector []float32) {
	t.Helper()
	seedExec(t, database, "the embed of moved post "+id, `
		update embeddings set embedding = $2::vector, model = $3, embedded_hash = content_hash, embedded_at = now()
		 where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, id, embed.Literal(vector), identity)
	requireMovedPostCopied(t, database, id)
	var elsewhere int
	if err := database.Pool.QueryRow(t.Context(),
		`select count(*) from moved_comment_vectors where comment_id = $1::uuid and project_key <> $2`, id, project).Scan(&elsewhere); err != nil {
		t.Fatalf("read the projects of the copies of moved post %s: %v", id, err)
	}
	if elsewhere != 0 {
		t.Fatalf("moved post %s holds %d copies outside %s, its issue's project", id, elsewhere, project)
	}
}

// movedPostCopies is how many copies of the windows of moved post id moved_comment_vectors holds.
func movedPostCopies(t *testing.T, database *store.Store, id string) int {
	t.Helper()
	var copies int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from moved_comment_vectors where comment_id = $1::uuid`, id).Scan(&copies); err != nil {
		t.Fatalf("read the copies of moved post %s: %v", id, err)
	}
	return copies
}
