package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// comment_anchor_artifacts_test.go holds comment_anchor_artifacts, the kept table the /api/v2
// artifact= comment page reads (dispatch://INFRA-7293, the architect's D6 and D11, plan task 6), to
// what it keeps: after each writer of a comment, and after the boot's fill, the table holds one row
// for each comment on an issue whose anchor names a document, with the comment's issue_key, its
// anchor->>'artifact_id' and its created_at, and no other row.
//
// Each writer is run the way it writes: through its route, or its Go function where no route
// reaches it (docs.Service.BackfillAnchorBlocks), and again in the statement text the base build
// (5273c550) sends, as a pod of the older build writes while a roll runs, frozen below; a writer
// no Go code of this module is, the end-to-end harness's straight SQL, is run in its own text with
// its literals bound. Every row first checks that its write wrote the comments it names, so a row
// whose write silently did nothing fails as that rather than passing, and then compares every
// comment of its database, not only the ones it wrote. Each row runs on a database of its own with
// an issue, a project document and three comments of its own (newAnchorArtifactsRig), and the
// listseed corpus's comments are compared on a clone of rosterTemplate.

// The base build's statements of the writes of a comment's anchor (5273c550), word for word, each
// literal of a composed text bound instead.
const (
	// frozenInsertComment is the comment create's insert (storeComment,
	// internal/dispatch/api/comment_create.go).
	frozenInsertComment = `
		insert into comments (id, issue_key, artifact_id, author, body, anchor, reply_to, ask_id, turn, suggestion, replies_to_block,
		                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
	`
	// frozenInsertDeliveryReply is a session's reply to a delivery attempt
	// (internal/dispatch/api/comment_delivery.go), which writes no anchor. Its returning list is
	// the base's commentColumns pasted as the base wrote it, not the live constant, which a later
	// change to the comments select list would move under this frozen text.
	frozenInsertDeliveryReply = `
			insert into comments (id, issue_key, artifact_id, author, body, reply_to, ask_id, turn, replies_to_block,
			                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			returning id::text, issue_key, artifact_id::text, author, body, anchor, reply_to::text, ask_id::text, turn, resolved, resolved_by, resolved_at, edited_at, suggestion, created_at, replies_to_block, answers::text, deleted_at, deleted_by
		`
	// frozenOrphanAnchor is recordOrphanedCommentAnchor's write (internal/dispatch/api/
	// comment_actions.go): the anchor's mark is gone from the document.
	frozenOrphanAnchor = `
		update comments set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1
	`
	// frozenRedactComment is the delete's redaction of a comment whose quote is its body
	// (internal/dispatch/api/post_history.go).
	frozenRedactComment = `update comments set body = '', suggestion = null, anchor = jsonb_set(anchor, '{quote}', to_jsonb(''::text)),
				deleted_at = $3, deleted_by = $2 where id = $1`
	// frozenAnchorBlockID is the anchor block backfill's write of one comment
	// (internal/dispatch/docs/anchor_blocks.go), its table named.
	frozenAnchorBlockID = `
		update comments
		set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true)
		where id = $1 and nullif(anchor->>'block_id', '') is null
	`
	// frozenAnchorRefresh is a document write's refresh of its comments' anchors
	// (internal/dispatch/docs/anchor_refresh.go), its table named.
	frozenAnchorRefresh = `
				update comments as target
				set anchor = jsonb_set(
					jsonb_set(target.anchor, '{quote}', to_jsonb(refreshed.quote)),
					'{orphaned}', to_jsonb(refreshed.orphaned))
				from unnest($1::uuid[], $2::text[], $3::boolean[]) as refreshed(id, quote, orphaned)
				where target.id = refreshed.id
			`
	// frozenSeedComment is cmd/dispatch-seed's insert (writeComments, cmd/dispatch-seed/
	// write_items.go) as it composes it for a database whose comments carry answers.
	frozenSeedComment = "insert into comments (id, issue_key, artifact_id, author, body, anchor, reply_to, resolved, created_at, ask_id, replies_to_block, edited_at, answers, node_kind, node_address) values ($1, $2, $3, $4::jsonb, $5, $6::jsonb, $7, $8, $9, $10, $11, $12, $13, $14, $15)"
)

// The end-to-end harness's writes of comments (packages/dispatch/e2e at 5273c550), none of which
// writes an anchor, each literal it interpolates bound instead.
const (
	// frozenDecisionComment is decision-bodies.ts' seedComment.
	frozenDecisionComment = `
    with seeded as (
      insert into comments (issue_key, author, body, ask_id, reply_to, turn)
      values ($1, $2, $3,
              $4, $5, $6)
      returning id
    )
    select id from seeded
  `
	// frozenInboxThreads is inbox-threads.ts' seedDirectThreads: $4 roots and a reply to each.
	frozenInboxThreads = `
    with roots as (
      insert into comments (issue_key, author, body, created_at)
      select $1, $2,
             $3 || ' root ' || g,
             now() - (($5 + 2 * g + 1) || ' minutes')::interval
      from generate_series(1, $4::int) g
      returning id, body, created_at
    )
    insert into comments (issue_key, author, body, reply_to, created_at)
    select $1, $6,
           replace(roots.body, ' root ', ' reply '), roots.id,
           roots.created_at + interval '1 minute'
    from roots
  `
	// frozenScaleSeedComments is scale-seed.ts' comment inserts: $5 roots and $6 replies to the
	// first of them, each answering it.
	frozenScaleSeedComments = `with roots as (
       insert into comments (issue_key, author, body, created_at)
       select $1, $2,
              $3 || g || $4,
              now() - interval '1 day' + g * interval '1 second'
       from generate_series(1, $5::int) g
       returning id, author, body, reply_to, answers, created_at
     ),
     head as (select id from roots order by created_at limit 1),
     replies as (
       insert into comments (issue_key, author, body, reply_to, answers, created_at)
       select $1, $2,
              'Reply ' || g || ' to the first comment.',
              head.id, head.id, now() - interval '1 day' + ($5 + g) * interval '1 second'
       from head cross join generate_series(1, $6::int) g
       returning id, author, body, reply_to, answers, created_at
     )
     select count(*) from (select * from roots union all select * from replies) written`
	// frozenDateCommentBack is going-operators.e2e.ts' dating of a comment ten days back.
	frozenDateCommentBack = `update comments set created_at = now() - interval '10 days' where id = $1`
)

// The rig's documents: the issue's spec and the project document, each with the passages the
// rows anchor in.
const (
	anchorArtifactsSpec  = "The quick brown fox jumps.\n\nA second paragraph names the lazy dog.\n"
	anchorArtifactsNotes = "# Anchor notes\n\nThe notes hold a passage to anchor.\n"
)

// anchorArtifactsRig is one row's server and database: an issue (TEST-1, whose spec is spec) and a
// project document of TEST, each holding one comment anchored in it, and a reply, which carries no
// anchor, so every comparison reads comments the row's write must leave alone.
type anchorArtifactsRig struct {
	documents *docs.Service
	handler   http.Handler
	database  *store.Store
	issue     string
	spec      string
	document  string
	// issueComment is anchored in the spec, documentComment in the project document.
	issueComment, documentComment, reply string
	// extra is a comment a row's setup writes for its write to act on.
	extra string
}

// newAnchorArtifactsRig builds one row's rig. Its document service settles no version by itself
// (its Settle is an hour), and admits the browser peer a row writes the spec through.
func newAnchorArtifactsRig(t *testing.T) *anchorArtifactsRig {
	t.Helper()
	documents, handler, database := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "The anchored comments' issue", anchorArtifactsSpec)
	document := createProjectDocument(t, handler, "TEST", "Anchor notes", anchorArtifactsNotes)
	rig := &anchorArtifactsRig{
		documents: documents, handler: handler, database: database,
		issue: issue.Key, spec: issue.PrimaryArtifactID, document: document.ID,
	}
	rig.issueComment = createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On the second paragraph.", "anchor": map[string]any{"artifact": "spec", "quote": "second paragraph"},
	}, "alice").ID
	rig.documentComment = rig.documentAnchoredComment(t, "a passage")
	rig.reply = createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "A reply carries no anchor.", "reply_to": rig.issueComment,
	}, "bob").ID
	return rig
}

// documentAnchoredComment comments on the project document through its route, anchored on quote,
// and answers the comment's id.
func (rig *anchorArtifactsRig) documentAnchoredComment(t *testing.T, quote string) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.document+"/comments", map[string]any{
		"body": "On the notes.", "anchor": map[string]any{"artifact": rig.document, "quote": quote},
	}, "alice")
	return decodeBody[model.Comment](t, wantStatus(t, "comment on the project document", response, http.StatusCreated)).ID
}

// secondIssue creates another issue of TEST through its route and answers its key.
func (rig *anchorArtifactsRig) secondIssue(t *testing.T) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Another issue", "spec": "Another spec.",
	}, "alice")
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, wantStatus(t, "create a second issue", response, http.StatusCreated)).Key
}

// storedAnchor is an anchor as a row of the base build stores it: the document, the quote, and a
// version and mark id, with no block id where blockID is empty.
func storedAnchor(t *testing.T, artifactID, quote, blockID string) []byte {
	t.Helper()
	anchor := map[string]any{"artifact_id": artifactID, "quote": quote, "mark_id": uuid.NewString(), "version": 1, "orphaned": false}
	if blockID != "" {
		anchor["block_id"] = blockID
	}
	encoded, err := json.Marshal(anchor)
	if err != nil {
		t.Fatalf("encode an anchor: %v", err)
	}
	return encoded
}

// insertCommentAsBase writes one comment on the rig's issue as the base build's comment create
// does (frozenInsertComment), anchored as anchor says (nil for none), in runner, and answers its
// id. It names no node, as a row of the release before the store's nodes does.
func insertCommentAsBase(t *testing.T, runner frozenRunner, issue string, anchor []byte) string {
	t.Helper()
	return insertCommentAsBaseWithID(t, runner, uuid.NewString(), issue, anchor)
}

// insertCommentAsBaseWithID is insertCommentAsBase writing the comment under id.
func insertCommentAsBaseWithID(t *testing.T, runner frozenRunner, id, issue string, anchor []byte) string {
	t.Helper()
	var stored any
	if anchor != nil {
		stored = anchor
	}
	if _, err := runner.Exec(context.Background(), frozenInsertComment, id, issue, nil, []byte(`{"kind":"user","id":"alice"}`),
		"Written as the base build writes it.", stored, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, time.Now().UTC()); err != nil {
		t.Fatalf("insert a comment in the base build's statement text: %v", err)
	}
	return id
}

// commentKeys is, by id, every comment's columns a row of comment_anchor_artifacts is made from
// and its deleted_at, as one text: its anchor, issue_key, created_at and deleted_at.
func commentKeys(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id::text, concat_ws(' | ', coalesce(anchor::text, 'no anchor'), coalesce(issue_key, 'no issue'),
		                           created_at::text, coalesce(deleted_at::text, 'not deleted'))
		from comments`)
	if err != nil {
		t.Fatalf("read every comment's anchor, issue and times: %v", err)
	}
	keys := map[string]string{}
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			t.Fatalf("read a comment's anchor, issue and times: %v", err)
		}
		keys[id] = key
	}
	if rows.Close(); rows.Err() != nil {
		t.Fatalf("read every comment's anchor, issue and times: %v", rows.Err())
	}
	return keys
}

// requireCommentsWritten holds a row's write to what the row says it writes, on every comment's
// keys (commentKeys) read before and after it: each comment of written is new after the write,
// gone, or holds other keys, and where written names none, no comment is new, gone or changed.
func requireCommentsWritten(t *testing.T, before, after map[string]string, written []string) {
	t.Helper()
	for _, id := range written {
		was, existed := before[id]
		now, held := after[id]
		if !existed && !held {
			t.Fatalf("the row's write names comment %s, which the database holds neither before nor after it", id)
		}
		if existed && held && was == now {
			t.Fatalf("the row's write left comment %s at %s: the write did not do what the row names", id, now)
		}
	}
	if len(written) > 0 {
		return
	}
	for _, id := range keyUnion(before, after) {
		if before[id] != after[id] {
			t.Fatalf("the row's write, which names no comment, moved comment %s from %q to %q", id, before[id], after[id])
		}
	}
}

// requireAnchorArtifactsKept fails t naming every comment whose row of comment_anchor_artifacts is
// missing or not its issue_key, anchor->>'artifact_id' and created_at, every row of the table that
// names no such comment, and every check that would pass with nothing to compare, where no comment
// at all has an anchor naming a document: what names the row.
func requireAnchorArtifactsKept(t *testing.T, database *store.Store, what string) {
	t.Helper()
	var comments, anchored, owedRows int
	var differ []string
	if err := database.Pool.QueryRow(context.Background(), `
		with owed as (
			select id as comment_id, issue_key, anchor->>'artifact_id' as artifact_id, created_at
			from comments
			where issue_key is not null and anchor->>'artifact_id' is not null
		),
		kept as (
			select comment_id, issue_key, artifact_id, created_at from comment_anchor_artifacts
		),
		differences as (
			select 'missing' as how, * from (select * from owed except select * from kept) missing
			union all
			select 'not owed', * from (select * from kept except select * from owed) extra
		)
		select (select count(*) from comments), (select count(anchor->>'artifact_id') from comments), (select count(*) from owed),
		       coalesce((select array_agg(format('%s: %s (%s, %s, %s)', d.how, d.comment_id, d.issue_key, d.artifact_id, d.created_at)
		                                 order by d.comment_id) from differences d), '{}')
	`).Scan(&comments, &anchored, &owedRows, &differ); err != nil {
		t.Fatalf("after %s, read comment_anchor_artifacts beside every comment: %v", what, err)
	}
	if anchored == 0 {
		t.Fatalf("after %s, none of the %d comments has an anchor naming a document: the row compares nothing", what, comments)
	}
	if len(differ) > 0 {
		t.Fatalf("after %s, comment_anchor_artifacts differs from the comments for %d rows (of %d comments, %d owed a row): %s",
			what, len(differ), comments, owedRows, strings.Join(differ[:min(len(differ), 10)], "; "))
	}
	t.Logf("after %s, comment_anchor_artifacts holds the row of each of the %d comments owed one and no other, of %d comments, %d of them anchored in a document",
		what, owedRows, comments, anchored)
}

// oweTheAnchorFill makes the rig's database what the table's migration finds on a database that
// holds comments: the table holds no row, and the fill's cursor row stands where the migration
// inserts it. It fails t unless the fill then owes a comment.
func oweTheAnchorFill(t *testing.T, database *store.Store) {
	t.Helper()
	execAll(t, database.Pool, "owe the fill every comment",
		`delete from comment_anchor_artifacts`,
		`delete from comment_anchor_artifacts_fill`,
		`insert into comment_anchor_artifacts_fill default values`)
	var owed int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from comments where issue_key is not null and anchor->>'artifact_id' is not null`).Scan(&owed); err != nil {
		t.Fatalf("count the comments the fill owes: %v", err)
	}
	if owed == 0 {
		t.Fatalf("the fill owes no comment: the row fills nothing")
	}
	t.Logf("the fill owes %d comments", owed)
}

// fillAnchorArtifacts runs the boot's fill (store.FillCommentAnchorArtifacts) and fails t unless
// it ended done, its cursor row deleted.
func fillAnchorArtifacts(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.FillCommentAnchorArtifacts(context.Background()); err != nil {
		t.Fatalf("fill comment_anchor_artifacts as the boot does: %v", err)
	}
	var cursors int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comment_anchor_artifacts_fill`).Scan(&cursors); err != nil {
		t.Fatalf("read the fill's cursor: %v", err)
	}
	if cursors != 0 {
		t.Fatalf("the fill ended with %d cursor rows, want none: its last batch deletes the row", cursors)
	}
}

// rowVersions is every row's version (xmin) of table, by the text of its key column key, which a
// write of the row moves.
func rowVersions(t *testing.T, database *store.Store, table, key string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select `+key+`::text, xmin::text from `+table)
	if err != nil {
		t.Fatalf("read every row version of %s: %v", table, err)
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var read [2]string
		return read, row.Scan(&read[0], &read[1])
	})
	if err != nil {
		t.Fatalf("read every row version of %s: %v", table, err)
	}
	byKey := make(map[string]string, len(versions))
	for _, version := range versions {
		byKey[version[0]] = version[1]
	}
	return byKey
}

// anchorArtifactsRow is one writer of a comment: its name, what the row's rig needs first, and its
// write, which answers the comments it wrote (each new, gone or holding other keys after it), none
// where it writes no comment's keys.
type anchorArtifactsRow struct {
	name  string
	setup func(t *testing.T, rig *anchorArtifactsRig)
	write func(t *testing.T, rig *anchorArtifactsRig) []string
}

// anchorWriterRows are the rows of each writer of a comment's anchor (plan task 6's "Shared data
// shapes"), through its route or Go function and in the base build's statement text, and of each
// other write of a column a row of comment_anchor_artifacts is made from: an update of issue_key
// or created_at, a delete, and an update of deleted_at, which the lists show the comment through.
func anchorWriterRows() []anchorArtifactsRow {
	ctx := context.Background()
	return []anchorArtifactsRow{
		{
			name: "the comment create, anchored in an issue's spec (POST /api/v1/issues/{key}/comments)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				return []string{createThreadComment(t, rig.handler, rig.issue, map[string]any{
					"body": "On the fox.", "anchor": map[string]any{"artifact": "spec", "quote": "brown fox"},
				}, "alice").ID}
			},
		},
		{
			name: "the comment create, anchored in a project document (POST /api/v1/artifacts/{id}/comments)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				return []string{rig.documentAnchoredComment(t, "The notes hold")}
			},
		},
		{
			name: "the comment create of a reply, which carries no anchor (POST /api/v1/issues/{key}/comments)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				return []string{createThreadComment(t, rig.handler, rig.issue, map[string]any{
					"body": "Another reply.", "reply_to": rig.issueComment,
				}, "alice").ID}
			},
		},
		{
			name: "the comment create in the base build's statement text (frozen comment_create.go insert)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				return []string{
					insertCommentAsBase(t, rig.database.Pool, rig.issue, storedAnchor(t, rig.spec, "quick", "")),
					insertCommentAsBase(t, rig.database.Pool, rig.issue, nil),
				}
			},
		},
		{
			name: "a session's reply to a delivery in the base build's statement text (frozen comment_delivery.go insert), which writes no anchor",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				id := uuid.NewString()
				execNamed(t, rig.database.Pool, "insert a delivery reply in the base build's statement text", frozenInsertDeliveryReply, id, rig.issue, nil,
					sessionActorJSON(projectionQuiet), "The session's reply.", rig.issueComment, nil, nil, nil, nil, nil, nil, nil, nil,
					time.Now().UTC())
				return []string{id}
			},
		},
		{
			name: "the orphan mark of a suggestion whose mark is gone, on its delete (DELETE /api/v1/comments/{id}), with its redaction",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				suggestion := createThreadComment(t, rig.handler, rig.issue, map[string]any{
					"body": "Use red.", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
					"suggestion": map[string]string{"replace_with": "red"},
				}, "alice")
				// A browser edit takes the marked text out of the live document, so the delete finds
				// the suggestion's mark gone and records it on the anchor (recordOrphanedCommentAnchor),
				// as TestDeleteCommentWithAnOrphanedSuggestionStands does.
				writeBrowserDocument(t, rig.documents, rig.spec, "The quick fox jumps.\n\nA second paragraph names the lazy dog.\n")
				before := commentKeys(t, rig.database)
				if deleted := deleteThreadComment(t, rig.handler, suggestion.ID, "alice"); deleted.Anchor == nil || !deleted.Anchor.Orphaned {
					t.Fatalf("the delete answered %#v, want an orphaned anchor", deleted.Anchor)
				}
				if after := commentKeys(t, rig.database); after[suggestion.ID] == before[suggestion.ID] {
					t.Fatalf("the delete left the suggestion at %s, want its anchor orphaned", after[suggestion.ID])
				}
				return []string{suggestion.ID}
			},
		},
		{
			name: "the orphan mark in the base build's statement text (frozen comment_actions.go update)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "orphan an anchor as the base build does", frozenOrphanAnchor, rig.issueComment)
				return []string{rig.issueComment}
			},
		},
		{
			name: "the delete of an anchored comment (DELETE /api/v1/comments/{id}), which writes its body and deleted_at and not its anchor's document",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				deleteThreadComment(t, rig.handler, rig.issueComment, "alice")
				return []string{rig.issueComment}
			},
		},
		{
			name: "the redaction of a comment whose quote is its body, in the base build's statement text (frozen post_history.go update)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "redact a comment as the base build does", frozenRedactComment,
					rig.issueComment, []byte(`{"kind":"user","id":"alice"}`), time.Now().UTC())
				return []string{rig.issueComment}
			},
		},
		{
			name: "an update of deleted_at alone",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "stamp an anchored comment deleted",
					`update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb where id = $1`, rig.issueComment)
				return []string{rig.issueComment}
			},
		},
		{
			name: "the anchor block backfill (docs.Service.BackfillAnchorBlocks)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				legacy := insertCommentAsBase(t, rig.database.Pool, rig.issue, storedAnchor(t, rig.spec, "the lazy dog", ""))
				backfilled, err := rig.documents.BackfillAnchorBlocks(ctx)
				if err != nil {
					t.Fatalf("backfill the anchors' blocks: %v", err)
				}
				if backfilled.Comments == 0 {
					t.Fatalf("the backfill wrote no comment's block (%+v)", backfilled)
				}
				return []string{legacy}
			},
		},
		{
			name: "the anchor block backfill in the base build's statement text (frozen anchor_blocks.go update)",
			setup: func(t *testing.T, rig *anchorArtifactsRig) {
				rig.extra = insertCommentAsBase(t, rig.database.Pool, rig.issue, storedAnchor(t, rig.spec, "the lazy dog", ""))
			},
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "write an anchor's block as the base build does", frozenAnchorBlockID, rig.extra, "b-paragraph")
				return []string{rig.extra}
			},
		},
		{
			name: "the anchor refresh of a document edit that replaces an anchored quote (POST /api/v1/artifacts/{id}/edits)",
			setup: func(t *testing.T, rig *anchorArtifactsRig) {
				rig.extra = createThreadComment(t, rig.handler, rig.issue, map[string]any{
					"body": "On the fox alone.", "anchor": map[string]any{"artifact": "spec", "quote": "fox"},
				}, "alice").ID
			},
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				wantStatus(t, "replace the anchored quote", editDocument(t, rig.handler, rig.spec, map[string]any{
					"ops": []map[string]any{{"op": "replace", "find": "fox", "with": "cat"}},
				}), http.StatusOK)
				return []string{rig.extra}
			},
		},
		{
			name: "the anchor refresh in the base build's statement text (frozen anchor_refresh.go update)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "refresh two anchors as the base build does", frozenAnchorRefresh,
					[]string{rig.issueComment, rig.documentComment}, []string{"second", ""}, []bool{false, true})
				return []string{rig.issueComment, rig.documentComment}
			},
		},
		{
			name: "dispatch-seed's insert (frozen cmd/dispatch-seed/write_items.go statement)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				id := uuid.NewString()
				execNamed(t, rig.database.Pool, "insert a comment as dispatch-seed does", frozenSeedComment, id, rig.issue, nil,
					`{"kind":"user","id":"alice"}`, "Seeded.", string(storedAnchor(t, rig.spec, "jumps", "")), nil, false,
					time.Now().UTC(), nil, nil, nil, nil, nil, nil)
				return []string{id}
			},
		},
		{
			name: "an update that sets anchor to null",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "take the anchor away", `update comments set anchor = null where id = $1`, rig.issueComment)
				return []string{rig.issueComment}
			},
		},
		{
			name: "an update that changes the anchor's artifact id",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "move the anchor to another document",
					`update comments set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1`, rig.issueComment, rig.document)
				return []string{rig.issueComment}
			},
		},
		{
			name: "an update that gives an unanchored comment of an issue an anchor",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "anchor the reply", `update comments set anchor = $2::jsonb where id = $1`,
					rig.reply, string(storedAnchor(t, rig.spec, "lazy dog", "")))
				return []string{rig.reply}
			},
		},
		{
			name:  "an update of issue_key, moving an anchored comment to another issue",
			setup: func(t *testing.T, rig *anchorArtifactsRig) { rig.extra = rig.secondIssue(t) },
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "move the comment to another issue",
					`update comments set issue_key = $2 where id = $1`, rig.issueComment, rig.extra)
				return []string{rig.issueComment}
			},
		},
		{
			name: "an update of issue_key to null, moving an anchored comment of an issue onto a project document",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "move the comment onto the project document",
					`update comments set issue_key = null, artifact_id = $2::uuid where id = $1`, rig.issueComment, rig.document)
				return []string{rig.issueComment}
			},
		},
		{
			name: "an update of issue_key from null, moving an anchored comment of a project document onto an issue",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "move the comment onto the issue",
					`update comments set issue_key = $2, artifact_id = null where id = $1`, rig.documentComment, rig.issue)
				return []string{rig.documentComment}
			},
		},
		{
			name: "the end-to-end harness's dating of a comment ten days back (frozen going-operators.e2e.ts statement)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "date the comment back as going-operators.e2e.ts does", frozenDateCommentBack, rig.issueComment)
				return []string{rig.issueComment}
			},
		},
		{
			name: "a delete of an anchored comment's row",
			setup: func(t *testing.T, rig *anchorArtifactsRig) {
				rig.extra = insertCommentAsBase(t, rig.database.Pool, rig.issue, storedAnchor(t, rig.spec, "jumps", ""))
			},
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				execNamed(t, rig.database.Pool, "delete the comment's row", `delete from comments where id = $1`, rig.extra)
				return []string{rig.extra}
			},
		},
		{
			name: "a copy of a row by insert into comments select * (the end-to-end twin of parse-count.e2e.ts and prefix-links.e2e.ts)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				twin := rig.issueComment[:8] + "-1111-4111-8111-111111111111"
				tx := beginRowTx(t, rig.database)
				execNamed(t, tx, "copy the comment into a temporary table", `create temporary table twin_comment as select * from comments where id = '`+rig.issueComment+`'`)
				execNamed(t, tx, "give the twin its own id and body", `update twin_comment set id = '`+twin+`', body = 'The **twin** of that comment.', created_at = now()`)
				execNamed(t, tx, "insert the twin", "insert into comments select * from twin_comment")
				execNamed(t, tx, "drop the temporary table", "drop table twin_comment")
				commitTx(t, tx, "the twin")
				return []string{twin}
			},
		},
		{
			name: "the end-to-end decision comments' insert (frozen decision-bodies.ts statement)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				var id string
				if err := rig.database.Pool.QueryRow(ctx, frozenDecisionComment, rig.issue, []byte(`{"kind":"user","id":"alice"}`),
					"Decided.", nil, rig.issueComment, nil).Scan(&id); err != nil {
					t.Fatalf("insert a comment as decision-bodies.ts does: %v", err)
				}
				return []string{id}
			},
		},
		{
			name: "the end-to-end inbox threads' insert (frozen inbox-threads.ts statement)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				before := commentKeys(t, rig.database)
				execNamed(t, rig.database.Pool, "insert threads as inbox-threads.ts does", frozenInboxThreads, rig.issue,
					[]byte(`{"kind":"user","id":"alice"}`), "Inbox", 3, 10, sessionActorJSON(projectionQuiet))
				return newComments(t, before, commentKeys(t, rig.database), 6)
			},
		},
		{
			name: "the end-to-end scale seed's comment inserts (frozen scale-seed.ts statement)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				before := commentKeys(t, rig.database)
				var written int
				if err := rig.database.Pool.QueryRow(ctx, frozenScaleSeedComments, rig.issue, []byte(`{"kind":"user","id":"alice"}`),
					"Comment ", " on the copy.", 3, 2).Scan(&written); err != nil || written != 5 {
					t.Fatalf("insert comments as scale-seed.ts does: %d, %v", written, err)
				}
				return newComments(t, before, commentKeys(t, rig.database), 5)
			},
		},
	}
}

// newComments is the ids after holds and before does not, failing t unless there are want of
// them.
func newComments(t *testing.T, before, after map[string]string, want int) []string {
	t.Helper()
	var added []string
	for id := range after {
		if _, held := before[id]; !held {
			added = append(added, id)
		}
	}
	slices.Sort(added)
	if len(added) != want {
		t.Fatalf("the write added %d comments, want %d", len(added), want)
	}
	return added
}

// execNamed runs statement with arguments in runner, failing t naming what.
func execNamed(t *testing.T, runner frozenRunner, what, statement string, arguments ...any) {
	t.Helper()
	if _, err := runner.Exec(context.Background(), statement, arguments...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// lastAnchoredComment is the id of the comment on an issue anchored in a document that the fill
// reaches last, which a batch of the whole fill meets.
func lastAnchoredComment(t *testing.T, database *store.Store) string {
	t.Helper()
	var last string
	if err := database.Pool.QueryRow(context.Background(), `
		select id::text from comments where issue_key is not null and anchor->>'artifact_id' is not null
		order by id desc limit 1`).Scan(&last); err != nil {
		t.Fatalf("read the last anchored comment: %v", err)
	}
	return last
}

// raceTheFill holds statement, a write of comment by a pod of the older build, open while a batch
// of the whole fill that read the comment from before it waits on the comment's row, commits the
// write, and then lets the fill end (fillAnchorArtifacts).
func raceTheFill(t *testing.T, rig *anchorArtifactsRig, what, statement string, arguments ...any) {
	t.Helper()
	holder := beginRowTx(t, rig.database)
	execNamed(t, holder, what, statement, arguments...)
	answered := raceBehind(t, rig.database, holder, "a batch of the fill", func(ctx context.Context, conn *pgx.Conn) error {
		var taken int
		return conn.QueryRow(ctx, `select comment_anchor_artifacts_fill_batch(100000)`).Scan(&taken)
	})
	commitTx(t, holder, "the write racing the fill")
	if err := testwait.Receive(t, "the batch of the fill that raced the write", answered); err != nil {
		t.Fatalf("the batch of the fill that raced the write: %v", err)
	}
	fillAnchorArtifacts(t, rig.database)
}

// anchorFillRows are the rows of the boot's fill: over comments stored before the table existed,
// a rerun, and writes racing a batch.
func anchorFillRows() []anchorArtifactsRow {
	ctx := context.Background()
	return []anchorArtifactsRow{
		{
			name: "the fill over comments stored before the table existed (store.FillCommentAnchorArtifacts)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				// A row the base build wrote just before the migration, beside the rig's own.
				legacy := insertCommentAsBase(t, rig.database.Pool, rig.issue, storedAnchor(t, rig.spec, "quick", ""))
				oweTheAnchorFill(t, rig.database)
				fillAnchorArtifacts(t, rig.database)
				return []string{legacy}
			},
		},
		{
			name: "a rerun of the fill, which writes no row and no comment again (comment_anchor_artifacts_fill_batch)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				oweTheAnchorFill(t, rig.database)
				// A fill that ended after its first batch, as a pod that exited mid-fill leaves it,
				// then the next boot's.
				var taken int
				if err := rig.database.Pool.QueryRow(ctx, `select comment_anchor_artifacts_fill_batch(1)`).Scan(&taken); err != nil || taken != 1 {
					t.Fatalf("run the fill's first batch of one comment: %d, %v", taken, err)
				}
				comments := rowVersions(t, rig.database, "comments", "id")
				fillAnchorArtifacts(t, rig.database)
				filled := rowVersions(t, rig.database, "comment_anchor_artifacts", "comment_id")
				// The cursor row back where the migration inserts it: a rerun from the first comment.
				execAll(t, rig.database.Pool, "owe the fill again", `insert into comment_anchor_artifacts_fill default values`)
				fillAnchorArtifacts(t, rig.database)
				if rerun := rowVersions(t, rig.database, "comment_anchor_artifacts", "comment_id"); !maps.Equal(rerun, filled) {
					t.Fatalf("the rerun of the fill wrote rows again: row versions %v, want %v", rerun, filled)
				}
				if after := rowVersions(t, rig.database, "comments", "id"); !maps.Equal(after, comments) {
					t.Fatalf("the fill wrote comments: row versions %v, want %v", after, comments)
				}
				return nil
			},
		},
		{
			name: "a write moving an anchor to another document, racing a batch of the fill",
			setup: func(t *testing.T, rig *anchorArtifactsRig) {
				oweTheAnchorFill(t, rig.database)
				rig.extra = lastAnchoredComment(t, rig.database)
			},
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				raceTheFill(t, rig, "move the anchor as a pod of the older build writes it",
					`update comments set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1`, rig.extra, uuid.NewString())
				return []string{rig.extra}
			},
		},
		{
			name: "a write taking an anchor away, racing a batch of the fill",
			setup: func(t *testing.T, rig *anchorArtifactsRig) {
				oweTheAnchorFill(t, rig.database)
				rig.extra = lastAnchoredComment(t, rig.database)
			},
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
				raceTheFill(t, rig, "take the anchor away as a pod of the older build writes it",
					`update comments set anchor = null where id = $1`, rig.extra)
				return []string{rig.extra}
			},
		},
	}
}

// TestTheAnchorArtifactsTableEqualsTheCommentsAfterEachWrite: after each writer of a comment's
// anchor, of this build and of the build before it, each update that takes the anchor away, moves
// it, moves the comment to another owner, dates it or stamps it deleted, a delete, a copy of a
// row, the as-of corpus derivation, and the boot's fill, its rerun and writes racing it,
// comment_anchor_artifacts holds one row for each comment on an issue whose anchor names a
// document, with its issue_key, its anchor->>'artifact_id' and its created_at, and no other row
// (plan task 6, D6, D11).
func TestTheAnchorArtifactsTableEqualsTheCommentsAfterEachWrite(t *testing.T) {
	t.Parallel()
	t.Run("listseed's inserts (the list pages' corpus)", func(t *testing.T) {
		t.Parallel()
		database, _ := rosterTemplate.open(t)
		requireAnchorArtifactsKept(t, database, "listseed's inserts")
	})
	t.Run(asOfCorpusDeriveRowName, func(t *testing.T) {
		t.Parallel()
		database := deriveSmallAsOfCorpus(t)
		requireAnchorArtifactsKept(t, database, asOfCorpusDeriveRowName)
		requireFillCursorEmpty(t, database, "comment_anchor_artifacts_fill")
	})
	for _, row := range slices.Concat(anchorWriterRows(), anchorFillRows()) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAnchorArtifactsRig(t)
			if row.setup != nil {
				row.setup(t, rig)
			}
			before := commentKeys(t, rig.database)
			written := row.write(t, rig)
			requireCommentsWritten(t, before, commentKeys(t, rig.database), written)
			requireAnchorArtifactsKept(t, rig.database, row.name)
		})
	}
}

// TestAFillBatchThatADeadlockWithACommentNodesWriteEndsRunsAgain holds the boot's fill of
// comment_anchor_artifacts (store.FillCommentAnchorArtifacts) beside refs.CommentWrite, which the
// block-index tick and the graph backfill run in serving processes while a booting process fills,
// and which updates many comments' rows in one statement. A batch of the fill takes its comments'
// rows `for share` in id order; the write takes them in its update's plan order, which need not be
// id order. Here the write's transaction holds the later of two comments first, as its update does
// where its plan takes that row first, the batch takes the earlier and queues behind the later, and
// the write's update then asks for the earlier: Postgres ends the batch, which began to wait first,
// with SQLSTATE 40P01. The fill runs the batch again once the write commits and ends done, the
// write names both comments' nodes, and comment_anchor_artifacts equals the comments' anchors.
//
// Negative control: fillInBatches returning a deadlocked batch's error rather than running the
// batch again: the fill fails with SQLSTATE 40P01.
func TestAFillBatchThatADeadlockWithACommentNodesWriteEndsRunsAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newAnchorArtifactsRig(t)
	const earlier, later = "00000000-0000-4000-8000-000000000001", "ffffffff-ffff-4fff-bfff-ffffffffffff"
	for _, id := range []string{later, earlier} {
		insertCommentAsBaseWithID(t, rig.database.Pool, id, rig.issue, storedAnchor(t, rig.spec, "quick", ""))
	}
	oweTheAnchorFill(t, rig.database)
	var cause int64
	if err := rig.database.Pool.QueryRow(ctx, `select max(id) from events where issue_key = $1`, rig.issue).Scan(&cause); err != nil {
		t.Fatalf("read an event of the issue to name as the write's cause: %v", err)
	}
	deadlocks := databaseDeadlocks(t, rig.database)

	write := beginRowTx(t, rig.database)
	execNamed(t, write, "hold the later comment's row, as the write's update holds it where its plan takes it first",
		`select 1 from comments where id = $1 for update`, later)
	filled := make(chan error, 1)
	go func() {
		_, err := rig.database.FillCommentAnchorArtifacts(ctx)
		filled <- err
	}()
	storetest.WaitForLockWaiters(t, write, 1)
	nodes, err := refs.CommentsNamingNoNode(ctx, write, []string{earlier, later}, []int64{cause, cause})
	if err != nil {
		t.Fatalf("read the comments that name no node: %v", err)
	}
	if err := store.RunWrite(ctx, write, func(b *store.WriteBatch) error {
		nodes.Queue(b)
		return nil
	}); err != nil {
		t.Fatalf("the comment nodes' write, which asks for the earlier comment's row the batch holds: %v", err)
	}
	commitTx(t, write, "the comment nodes' write")
	if err := testwait.Receive(t, "the fill beside the comment nodes' write", filled); err != nil {
		t.Fatalf("the fill beside the comment nodes' write: %v", err)
	}
	testwait.Until(t, "Postgres to count the deadlock that ended the batch", func() (int64, bool) {
		counted := databaseDeadlocks(t, rig.database)
		return counted, counted > deadlocks
	})
	var named int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from comments where id = any($1::uuid[]) and node_kind is not null`,
		[]string{earlier, later}).Scan(&named); err != nil {
		t.Fatalf("read the comments' nodes: %v", err)
	}
	if named != 2 {
		t.Fatalf("%d of the two comments name their node after the write, want 2", named)
	}
	requireAnchorArtifactsKept(t, rig.database, "the fill and the comment nodes' write")
}

// databaseDeadlocks is how many deadlocks Postgres has ended in the test's database
// (pg_stat_database.deadlocks).
func databaseDeadlocks(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var counted int64
	if err := database.Pool.QueryRow(context.Background(),
		`select deadlocks from pg_stat_database where datname = current_database()`).Scan(&counted); err != nil {
		t.Fatalf("read the database's deadlock count: %v", err)
	}
	return counted
}
