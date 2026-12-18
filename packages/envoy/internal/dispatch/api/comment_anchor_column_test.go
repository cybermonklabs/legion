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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// comment_anchor_column_test.go holds comments.anchor_artifact_id, the kept value the /api/v2
// artifact= comment page reads (dispatch://INFRA-7293, the architect's D6, plan task 6), to what
// it keeps: after each writer of a comment's anchor, and after the boot's fill, every comment's
// anchor_artifact_id is its anchor->>'artifact_id', null where it has no anchor or its anchor
// names no document.
//
// Each writer is run the way it writes: through its route, or its Go function where no route
// reaches it (docs.Service.BackfillAnchorBlocks), and again in the statement text the base build
// (5273c550) sends, as a pod of the older build writes while a roll runs, frozen below; a writer
// no Go code of this module is, the end-to-end harness's straight SQL, is run in its own text with
// its literals bound. Every row first checks that its write wrote the anchors it names, so a row
// whose write silently did nothing fails as that rather than passing, and then compares every
// comment of its database, not only the ones it wrote. Each row runs on a database of its own with
// an issue, a project document and three comments of its own (newAnchorColumnRig), and the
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
)

// The rig's documents: the issue's spec and the project document, each with the passages the
// rows anchor in.
const (
	anchorColumnSpec  = "The quick brown fox jumps.\n\nA second paragraph names the lazy dog.\n"
	anchorColumnNotes = "# Anchor notes\n\nThe notes hold a passage to anchor.\n"
)

// anchorColumnRig is one row's server and database: an issue (TEST-1, whose spec is spec) and a
// project document of TEST, each holding one comment anchored in it, and a reply, which carries no
// anchor, so every comparison reads comments the row's write must leave alone.
type anchorColumnRig struct {
	documents *docs.Service
	handler   http.Handler
	database  *store.Store
	issue     string
	spec      string
	document  string
	// issueComment is anchored in the spec, documentComment in the project document.
	issueComment, documentComment, reply string
}

// newAnchorColumnRig builds one row's rig. Its document service settles no version by itself (its
// Settle is an hour), and admits the browser peer a row writes the spec through.
func newAnchorColumnRig(t *testing.T) *anchorColumnRig {
	t.Helper()
	documents, handler, database := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "The anchor column's issue", anchorColumnSpec)
	document := createProjectDocument(t, handler, "TEST", "Anchor notes", anchorColumnNotes)
	rig := &anchorColumnRig{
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
func (rig *anchorColumnRig) documentAnchoredComment(t *testing.T, quote string) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.document+"/comments", map[string]any{
		"body": "On the notes.", "anchor": map[string]any{"artifact": rig.document, "quote": quote},
	}, "alice")
	return decodeBody[model.Comment](t, wantStatus(t, "comment on the project document", response, http.StatusCreated)).ID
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
	id := uuid.NewString()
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

// commentAnchors is every comment's anchor, as text, by id: "" for a comment with none.
func commentAnchors(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select id::text, coalesce(anchor::text, '') from comments`)
	if err != nil {
		t.Fatalf("read every comment's anchor: %v", err)
	}
	anchors := map[string]string{}
	for rows.Next() {
		var id, anchor string
		if err := rows.Scan(&id, &anchor); err != nil {
			t.Fatalf("read a comment's anchor: %v", err)
		}
		anchors[id] = anchor
	}
	if rows.Close(); rows.Err() != nil {
		t.Fatalf("read every comment's anchor: %v", rows.Err())
	}
	return anchors
}

// requireAnchorsWritten holds a row's write to what the row says it writes, on every comment's
// anchor read before and after it: each comment of written is new after the write or holds
// another anchor, and where written names none, no comment is new and none holds another anchor.
func requireAnchorsWritten(t *testing.T, before, after map[string]string, written []string) {
	t.Helper()
	for _, id := range written {
		now, held := after[id]
		if !held {
			t.Fatalf("the row's write names comment %s, which the database does not hold after it", id)
		}
		if was, existed := before[id]; existed && was == now {
			t.Fatalf("the row's write left comment %s's anchor at %s: the write did not do what the row names", id, now)
		}
	}
	if len(written) > 0 {
		return
	}
	for _, id := range keyUnion(before, after) {
		if before[id] != after[id] {
			t.Fatalf("the row's write, which writes no anchor, moved comment %s's from %q to %q", id, before[id], after[id])
		}
	}
}

// requireAnchorColumnKept fails t naming every comment whose anchor_artifact_id is not its
// anchor->>'artifact_id', and every check that would pass with nothing to compare: what names the
// row.
func requireAnchorColumnKept(t *testing.T, database *store.Store, what string) {
	t.Helper()
	var comments, anchored int
	var differ []string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), count(anchor->>'artifact_id'),
		       coalesce(array_agg(id::text || ': anchor_artifact_id ' || coalesce(anchor_artifact_id, 'null') ||
		                          ', the anchor names ' || coalesce(anchor->>'artifact_id', 'none') order by id)
		                filter (where anchor_artifact_id is distinct from anchor->>'artifact_id'), '{}')
		from comments
	`).Scan(&comments, &anchored, &differ); err != nil {
		t.Fatalf("after %s, read every comment's anchor_artifact_id: %v", what, err)
	}
	if anchored == 0 {
		t.Fatalf("after %s, none of the %d comments has an anchor naming a document: the row compares nothing", what, comments)
	}
	if len(differ) > 0 {
		t.Fatalf("after %s, anchor_artifact_id is not the anchor's artifact_id for %d of %d comments: %s",
			what, len(differ), comments, strings.Join(differ[:min(len(differ), 10)], "; "))
	}
	t.Logf("after %s, anchor_artifact_id is the anchor's artifact_id for every one of the %d comments, %d of them anchored in a document", what, comments, anchored)
}

// oweTheAnchorFill makes the rig's database what the column's migration finds on a database that
// holds comments: no comment holds the column, and the fill's cursor row stands where the migration
// inserts it. It sets the column alone, so the trigger, which runs on writes of anchor, keeps it
// null, and it fails t unless the fill then owes a comment.
func oweTheAnchorFill(t *testing.T, database *store.Store) {
	t.Helper()
	execAll(t, database.Pool, "owe the fill every comment",
		`update comments set anchor_artifact_id = null`,
		`delete from comments_anchor_artifact_fill`,
		`insert into comments_anchor_artifact_fill default values`)
	var owed int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from comments where anchor_artifact_id is distinct from anchor->>'artifact_id'`).Scan(&owed); err != nil {
		t.Fatalf("count the comments the fill owes: %v", err)
	}
	if owed == 0 {
		t.Fatalf("the fill owes no comment: the row fills nothing")
	}
	t.Logf("the fill owes %d comments", owed)
}

// fillAnchorColumn runs the boot's fill (store.FillCommentAnchorArtifacts) and fails t unless it
// ended done, its cursor row deleted.
func fillAnchorColumn(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.FillCommentAnchorArtifacts(context.Background()); err != nil {
		t.Fatalf("fill comments.anchor_artifact_id as the boot does: %v", err)
	}
	var cursors int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments_anchor_artifact_fill`).Scan(&cursors); err != nil {
		t.Fatalf("read the fill's cursor: %v", err)
	}
	if cursors != 0 {
		t.Fatalf("the fill ended with %d cursor rows, want none: its last batch deletes the row", cursors)
	}
}

// commentVersions is every comment's row version (xmin) by id, which a write of the row moves.
func commentVersions(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select id::text, xmin::text from comments`)
	if err != nil {
		t.Fatalf("read every comment's row version: %v", err)
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var read [2]string
		return read, row.Scan(&read[0], &read[1])
	})
	if err != nil {
		t.Fatalf("read every comment's row version: %v", err)
	}
	byID := make(map[string]string, len(versions))
	for _, version := range versions {
		byID[version[0]] = version[1]
	}
	return byID
}

// anchorColumnRow is one writer of a comment's anchor: its name, and its write, which answers the
// comments whose anchor it wrote (each new or holding another anchor after it), none where it
// writes no anchor.
type anchorColumnRow struct {
	name  string
	write func(t *testing.T, rig *anchorColumnRig) []string
}

// anchorWriterRows are the rows of each writer of a comment's anchor (plan task 6's "Shared data
// shapes"), through its route or Go function and in the base build's statement text.
func anchorWriterRows() []anchorColumnRow {
	ctx := context.Background()
	return []anchorColumnRow{
		{
			name: "the comment create, anchored in an issue's spec (POST /api/v1/issues/{key}/comments)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				return []string{createThreadComment(t, rig.handler, rig.issue, map[string]any{
					"body": "On the fox.", "anchor": map[string]any{"artifact": "spec", "quote": "brown fox"},
				}, "alice").ID}
			},
		},
		{
			name: "the comment create, anchored in a project document (POST /api/v1/artifacts/{id}/comments)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				return []string{rig.documentAnchoredComment(t, "The notes hold")}
			},
		},
		{
			name: "the comment create of a reply, which carries no anchor (POST /api/v1/issues/{key}/comments)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				return []string{createThreadComment(t, rig.handler, rig.issue, map[string]any{
					"body": "Another reply.", "reply_to": rig.issueComment,
				}, "alice").ID}
			},
		},
		{
			name: "the comment create in the base build's statement text (frozen comment_create.go insert)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				return []string{
					insertCommentAsBase(t, rig.database.Pool, rig.issue, storedAnchor(t, rig.spec, "quick", "")),
					insertCommentAsBase(t, rig.database.Pool, rig.issue, nil),
				}
			},
		},
		{
			name: "a session's reply to a delivery in the base build's statement text (frozen comment_delivery.go insert), which writes no anchor",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				id := uuid.NewString()
				execNamed(t, rig.database.Pool, "insert a delivery reply in the base build's statement text", frozenInsertDeliveryReply, id, rig.issue, nil,
					sessionActorJSON(projectionQuiet), "The session's reply.", rig.issueComment, nil, nil, nil, nil, nil, nil, nil, nil,
					time.Now().UTC())
				return []string{id}
			},
		},
		{
			name: "the orphan mark of a suggestion whose mark is gone, on its delete (DELETE /api/v1/comments/{id}), with its redaction",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				suggestion := createThreadComment(t, rig.handler, rig.issue, map[string]any{
					"body": "Use red.", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
					"suggestion": map[string]string{"replace_with": "red"},
				}, "alice")
				// A browser edit takes the marked text out of the live document, so the delete finds
				// the suggestion's mark gone and records it on the anchor (recordOrphanedCommentAnchor),
				// as TestDeleteCommentWithAnOrphanedSuggestionStands does.
				writeBrowserDocument(t, rig.documents, rig.spec, "The quick fox jumps.\n\nA second paragraph names the lazy dog.\n")
				before := commentAnchors(t, rig.database)
				if deleted := deleteThreadComment(t, rig.handler, suggestion.ID, "alice"); deleted.Anchor == nil || !deleted.Anchor.Orphaned {
					t.Fatalf("the delete answered %#v, want an orphaned anchor", deleted.Anchor)
				}
				if after := commentAnchors(t, rig.database); after[suggestion.ID] == before[suggestion.ID] {
					t.Fatalf("the delete left the suggestion's anchor at %s, want it orphaned", after[suggestion.ID])
				}
				return []string{suggestion.ID}
			},
		},
		{
			name: "the orphan mark in the base build's statement text (frozen comment_actions.go update)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				execNamed(t, rig.database.Pool, "orphan an anchor as the base build does", frozenOrphanAnchor, rig.issueComment)
				return []string{rig.issueComment}
			},
		},
		{
			name: "the delete of an anchored comment (DELETE /api/v1/comments/{id}), which writes its body and not its anchor",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				deleteThreadComment(t, rig.handler, rig.documentComment, "alice")
				return nil
			},
		},
		{
			name: "the redaction of a comment whose quote is its body, in the base build's statement text (frozen post_history.go update)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				execNamed(t, rig.database.Pool, "redact a comment as the base build does", frozenRedactComment,
					rig.issueComment, []byte(`{"kind":"user","id":"alice"}`), time.Now().UTC())
				return []string{rig.issueComment}
			},
		},
		{
			name: "the anchor block backfill (docs.Service.BackfillAnchorBlocks)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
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
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				legacy := insertCommentAsBase(t, rig.database.Pool, rig.issue, storedAnchor(t, rig.spec, "the lazy dog", ""))
				before := commentAnchors(t, rig.database)[legacy]
				execNamed(t, rig.database.Pool, "write an anchor's block as the base build does", frozenAnchorBlockID, legacy, "b-paragraph")
				if commentAnchors(t, rig.database)[legacy] == before {
					t.Fatalf("the frozen block write left comment %s's anchor at %s", legacy, before)
				}
				return []string{legacy}
			},
		},
		{
			name: "the anchor refresh of a document edit that replaces an anchored quote (POST /api/v1/artifacts/{id}/edits)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				anchored := createThreadComment(t, rig.handler, rig.issue, map[string]any{
					"body": "On the fox alone.", "anchor": map[string]any{"artifact": "spec", "quote": "fox"},
				}, "alice")
				before := commentAnchors(t, rig.database)[anchored.ID]
				wantStatus(t, "replace the anchored quote", editDocument(t, rig.handler, rig.spec, map[string]any{
					"ops": []map[string]any{{"op": "replace", "find": "fox", "with": "cat"}},
				}), http.StatusOK)
				if commentAnchors(t, rig.database)[anchored.ID] == before {
					t.Fatalf("the edit left the anchored comment's anchor at %s: no refresh wrote it", before)
				}
				return []string{anchored.ID}
			},
		},
		{
			name: "the anchor refresh in the base build's statement text (frozen anchor_refresh.go update)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				execNamed(t, rig.database.Pool, "refresh two anchors as the base build does", frozenAnchorRefresh,
					[]string{rig.issueComment, rig.documentComment}, []string{"second", ""}, []bool{false, true})
				return []string{rig.issueComment, rig.documentComment}
			},
		},
		{
			name: "dispatch-seed's insert (frozen cmd/dispatch-seed/write_items.go statement)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				id := uuid.NewString()
				execNamed(t, rig.database.Pool, "insert a comment as dispatch-seed does", frozenSeedComment, id, rig.issue, nil,
					`{"kind":"user","id":"alice"}`, "Seeded.", string(storedAnchor(t, rig.spec, "jumps", "")), nil, false,
					time.Now().UTC(), nil, nil, nil, nil, nil, nil)
				return []string{id}
			},
		},
		{
			name: "an update that sets anchor to null",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				execNamed(t, rig.database.Pool, "take the anchor away", `update comments set anchor = null where id = $1`, rig.issueComment)
				return []string{rig.issueComment}
			},
		},
		{
			name: "an update that changes the anchor's artifact id",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				execNamed(t, rig.database.Pool, "move the anchor to another document",
					`update comments set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1`, rig.issueComment, rig.document)
				return []string{rig.issueComment}
			},
		},
		{
			name: "a copy of a row by insert into comments select * (the end-to-end twin of parse-count.e2e.ts and prefix-links.e2e.ts), its copied column stale",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				twin := rig.issueComment[:8] + "-1111-4111-8111-111111111111"
				tx := beginRowTx(t, rig.database)
				execNamed(t, tx, "copy the comment into a temporary table", `create temporary table twin_comment as select * from comments where id = '`+rig.issueComment+`'`)
				execNamed(t, tx, "give the twin its own id and body", `update twin_comment set id = '`+twin+`', body = 'The **twin** of that comment.', created_at = now()`)
				// The copy carries the column as it stood, which the insert names as select * does:
				// the trigger recomputes it from the anchor all the same.
				execNamed(t, tx, "make the copied column stale", `update twin_comment set anchor_artifact_id = 'not the anchor''s document'`)
				execNamed(t, tx, "insert the twin", "insert into comments select * from twin_comment")
				execNamed(t, tx, "drop the temporary table", "drop table twin_comment")
				commitTx(t, tx, "the twin")
				return []string{twin}
			},
		},
		{
			name: "the end-to-end decision comments' insert (frozen decision-bodies.ts statement)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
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
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				before := commentAnchors(t, rig.database)
				execNamed(t, rig.database.Pool, "insert threads as inbox-threads.ts does", frozenInboxThreads, rig.issue,
					[]byte(`{"kind":"user","id":"alice"}`), "Inbox", 3, 10, sessionActorJSON(projectionQuiet))
				return newComments(t, before, commentAnchors(t, rig.database), 6)
			},
		},
		{
			name: "the end-to-end scale seed's comment inserts (frozen scale-seed.ts statement)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				before := commentAnchors(t, rig.database)
				var written int
				if err := rig.database.Pool.QueryRow(ctx, frozenScaleSeedComments, rig.issue, []byte(`{"kind":"user","id":"alice"}`),
					"Comment ", " on the copy.", 3, 2).Scan(&written); err != nil || written != 5 {
					t.Fatalf("insert comments as scale-seed.ts does: %d, %v", written, err)
				}
				return newComments(t, before, commentAnchors(t, rig.database), 5)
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

// anchorFillRows are the rows of the boot's fill: over comments stored before the column existed,
// a rerun, and a write racing a batch.
func anchorFillRows() []anchorColumnRow {
	ctx := context.Background()
	return []anchorColumnRow{
		{
			name: "the fill over comments stored before the column existed (store.FillCommentAnchorArtifacts)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				// A row the base build wrote just before the migration, beside the rig's own.
				legacy := insertCommentAsBase(t, rig.database.Pool, rig.issue, storedAnchor(t, rig.spec, "quick", ""))
				oweTheAnchorFill(t, rig.database)
				fillAnchorColumn(t, rig.database)
				return []string{legacy}
			},
		},
		{
			name: "a rerun of the fill, which writes no comment again (comments_anchor_artifact_fill_batch)",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				oweTheAnchorFill(t, rig.database)
				// A fill that ended after its first batch, as a pod that exited mid-fill leaves it,
				// then the next boot's.
				var taken int
				if err := rig.database.Pool.QueryRow(ctx, `select comments_anchor_artifact_fill_batch(1)`).Scan(&taken); err != nil || taken != 1 {
					t.Fatalf("run the fill's first batch of one comment: %d, %v", taken, err)
				}
				fillAnchorColumn(t, rig.database)
				filled := commentVersions(t, rig.database)
				// The cursor row back where the migration inserts it: a rerun from the first comment.
				execAll(t, rig.database.Pool, "owe the fill again", `insert into comments_anchor_artifact_fill default values`)
				fillAnchorColumn(t, rig.database)
				if rerun := commentVersions(t, rig.database); !maps.Equal(rerun, filled) {
					t.Fatalf("the rerun of the fill wrote comments again: row versions %v, want %v", rerun, filled)
				}
				return nil
			},
		},
		{
			name: "a write of an anchor racing a batch of the fill",
			write: func(t *testing.T, rig *anchorColumnRig) []string {
				oweTheAnchorFill(t, rig.database)
				// The anchored comment the fill reaches last, so the batch below meets it.
				var last string
				if err := rig.database.Pool.QueryRow(ctx,
					`select id::text from comments where anchor->>'artifact_id' is not null order by id desc limit 1`).Scan(&last); err != nil {
					t.Fatalf("read the last anchored comment: %v", err)
				}
				// A pod of the older build moves its anchor to another document and holds the row,
				// while a batch that read the row from before the write waits to write it.
				holder := beginRowTx(t, rig.database)
				execNamed(t, holder, "move the anchor as a pod of the older build writes it",
					`update comments set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1`, last, uuid.NewString())
				answered := raceBehind(t, rig.database, holder, "a batch of the fill", func(ctx context.Context, conn *pgx.Conn) error {
					var taken int
					return conn.QueryRow(ctx, `select comments_anchor_artifact_fill_batch(100000)`).Scan(&taken)
				})
				commitTx(t, holder, "the write racing the fill")
				if err := testwait.Receive(t, "the batch of the fill that raced the write", answered); err != nil {
					t.Fatalf("the batch of the fill that raced the write: %v", err)
				}
				fillAnchorColumn(t, rig.database)
				return []string{last}
			},
		},
	}
}

// TestTheAnchorArtifactColumnEqualsTheAnchorAfterEachWrite: after each writer of a comment's
// anchor, of this build and of the build before it, an update that takes the anchor away or moves
// it, a copy of a row, and the boot's fill, its rerun and a write racing it, every comment's
// anchor_artifact_id is its anchor->>'artifact_id' (plan task 6, D6).
func TestTheAnchorArtifactColumnEqualsTheAnchorAfterEachWrite(t *testing.T) {
	t.Parallel()
	t.Run("listseed's inserts (the list pages' corpus)", func(t *testing.T) {
		t.Parallel()
		database, _ := rosterTemplate.open(t)
		requireAnchorColumnKept(t, database, "listseed's inserts")
	})
	t.Run(asOfCorpusDeriveRowName, func(t *testing.T) {
		t.Parallel()
		database := deriveSmallAsOfCorpus(t)
		requireAnchorColumnKept(t, database, asOfCorpusDeriveRowName)
		requireFillCursorEmpty(t, database, "comments_anchor_artifact_fill")
	})
	for _, row := range slices.Concat(anchorWriterRows(), anchorFillRows()) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAnchorColumnRig(t)
			before := commentAnchors(t, rig.database)
			written := row.write(t, rig)
			requireAnchorsWritten(t, before, commentAnchors(t, rig.database), written)
			requireAnchorColumnKept(t, rig.database, row.name)
		})
	}
}
