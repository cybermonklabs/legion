package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	frozenInsertComment = `
		insert into comments (id, issue_key, artifact_id, author, body, anchor, reply_to, ask_id, turn, suggestion, replies_to_block,
		                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
	`
	frozenInsertDeliveryReply = `
			insert into comments (id, issue_key, artifact_id, author, body, reply_to, ask_id, turn, replies_to_block,
			                      replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			returning id::text, issue_key, artifact_id::text, author, body, anchor, reply_to::text, ask_id::text, turn, resolved, resolved_by, resolved_at, edited_at, suggestion, created_at, replies_to_block, answers::text, deleted_at, deleted_by
		`
	frozenOrphanAnchor = `
		update comments set anchor = jsonb_set(anchor, '{orphaned}', to_jsonb(true)) where id = $1
	`
	frozenRedactComment = `update comments set body = '', suggestion = null, anchor = jsonb_set(anchor, '{quote}', to_jsonb(''::text)),
				deleted_at = $3, deleted_by = $2 where id = $1`
	frozenAnchorBlockID = `
		update comments
		set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text), true)
		where id = $1 and nullif(anchor->>'block_id', '') is null
	`
	frozenAnchorRefresh = `
				update comments as target
				set anchor = jsonb_set(
					jsonb_set(target.anchor, '{quote}', to_jsonb(refreshed.quote)),
					'{orphaned}', to_jsonb(refreshed.orphaned))
				from unnest($1::uuid[], $2::text[], $3::boolean[]) as refreshed(id, quote, orphaned)
				where target.id = refreshed.id
			`
	frozenSeedComment = "insert into comments (id, issue_key, artifact_id, author, body, anchor, reply_to, resolved, created_at, ask_id, replies_to_block, edited_at, answers, node_kind, node_address) values ($1, $2, $3, $4::jsonb, $5, $6::jsonb, $7, $8, $9, $10, $11, $12, $13, $14, $15)"
)

const (
	frozenDecisionComment = `
    with seeded as (
      insert into comments (issue_key, author, body, ask_id, reply_to, turn)
      values ($1, $2, $3,
              $4, $5, $6)
      returning id
    )
    select id from seeded
  `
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
	frozenDateCommentBack = `update comments set created_at = now() - interval '10 days' where id = $1`
)

const (
	anchorArtifactsSpec  = "The quick brown fox jumps.\n\nA second paragraph names the lazy dog.\n"
	anchorArtifactsNotes = "# Anchor notes\n\nThe notes hold a passage to anchor.\n"
)

type anchorArtifactsRig struct {
	documents                            *docs.Service
	handler                              http.Handler
	database                             *store.Store
	deps                                 Deps
	issue                                string
	spec                                 string
	document                             string
	issueComment, documentComment, reply string
	extra                                string
}

func newAnchorArtifactsRig(t *testing.T) *anchorArtifactsRig {
	t.Helper()
	documents, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "TEST", "The anchored comments' issue", anchorArtifactsSpec)
	document := createProjectDocument(t, handler, "TEST", "Anchor notes", anchorArtifactsNotes)
	rig := &anchorArtifactsRig{
		documents: documents, handler: handler, database: database, deps: served.deps,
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

func (rig *anchorArtifactsRig) documentAnchoredComment(t *testing.T, quote string) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.document+"/comments", map[string]any{
		"body": "On the notes.", "anchor": map[string]any{"artifact": rig.document, "quote": quote},
	}, "alice")
	return decodeBody[model.Comment](t, wantStatus(t, "comment on the project document", response, http.StatusCreated)).ID
}

func (rig *anchorArtifactsRig) secondIssue(t *testing.T) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Another issue", "spec": "Another spec.",
	}, "alice")
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, wantStatus(t, "create a second issue", response, http.StatusCreated)).Key
}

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

func insertCommentAsBase(t *testing.T, runner frozenRunner, issue string, anchor []byte) string {
	t.Helper()
	return insertCommentAsBaseWithID(t, runner, uuid.NewString(), issue, anchor)
}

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

type anchorArtifactsRow struct {
	name  string
	setup func(t *testing.T, rig *anchorArtifactsRig)
	write func(t *testing.T, rig *anchorArtifactsRig) []string
}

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

func execNamed(t *testing.T, runner frozenRunner, what, statement string, arguments ...any) {
	t.Helper()
	if _, err := runner.Exec(context.Background(), statement, arguments...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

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

func raceTheFill(t *testing.T, rig *anchorArtifactsRig, what, statement string, arguments ...any) {
	t.Helper()
	holder := beginRowTx(t, rig.database)
	execNamed(t, holder, what, statement, arguments...)
	var taken int
	err := rig.database.Pool.QueryRow(testwait.Context(t), `select comment_anchor_artifacts_fill_batch(100000)`).Scan(&taken)
	if !store.ReadSQLState(err).Is("55P03") {
		t.Fatalf("the fill batch beside an uncommitted writer returned (%d, %v), want NOWAIT 55P03", taken, err)
	}
	commitTx(t, holder, "the write racing the fill")
	fillAnchorArtifacts(t, rig.database)
}

func anchorFillRows() []anchorArtifactsRow {
	ctx := context.Background()
	return []anchorArtifactsRow{
		{
			name: "the fill over comments stored before the table existed (store.FillCommentAnchorArtifacts)",
			write: func(t *testing.T, rig *anchorArtifactsRig) []string {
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
				var taken int
				if err := rig.database.Pool.QueryRow(ctx, `select comment_anchor_artifacts_fill_batch(1)`).Scan(&taken); err != nil || taken != 1 {
					t.Fatalf("run the fill's first batch of one comment: %d, %v", taken, err)
				}
				comments := rowVersions(t, rig.database, "comments", "id")
				fillAnchorArtifacts(t, rig.database)
				filled := rowVersions(t, rig.database, "comment_anchor_artifacts", "comment_id")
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
// document, with its issue_key, its anchor->>'artifact_id' and its created_at, and no other row.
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
	execNamed(t, write, "hold the later comment's row before the fill", `select 1 from comments where id = $1 for update`, later)
	var taken int
	if err := rig.database.Pool.QueryRow(ctx, `select comment_anchor_artifacts_fill_batch(100000)`).Scan(&taken); !store.ReadSQLState(err).Is("55P03") {
		t.Fatalf("busy fill batch = (%d, %v), want NOWAIT 55P03 without queuing", taken, err)
	}
	nodes, err := refs.CommentsNamingNoNode(ctx, write, []string{earlier, later}, []int64{cause, cause})
	if err != nil {
		t.Fatalf("read the comments that name no node: %v", err)
	}
	if err := store.RunWrite(ctx, write, func(b *store.WriteBatch) error {
		nodes.Queue(b)
		return nil
	}); err != nil {
		t.Fatalf("the comment nodes' write after the fill backed off: %v", err)
	}
	commitTx(t, write, "the comment nodes' write")
	fillAnchorArtifacts(t, rig.database)
	if counted := databaseDeadlocks(t, rig.database); counted != deadlocks {
		t.Fatalf("deadlocks grew from %d to %d under nonblocking fill", deadlocks, counted)
	}
	var named int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from comments where id = any($1::uuid[]) and node_kind is not null`,
		[]string{earlier, later}).Scan(&named); err != nil {
		t.Fatalf("read the comments' nodes: %v", err)
	}
	if named != 2 {
		t.Fatalf("%d of the two comments name their node after the write, want 2", named)
	}
	requireAnchorArtifactsKept(t, rig.database, "the nonblocking fill and the comment nodes' write")
}

func databaseDeadlocks(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var counted int64
	if err := database.Pool.QueryRow(context.Background(),
		`select deadlocks from pg_stat_database where datname = current_database()`).Scan(&counted); err != nil {
		t.Fatalf("read the database's deadlock count: %v", err)
	}
	return counted
}

type commentFill struct {
	function    string
	owe         func(*testing.T, *store.Store)
	state       string
	finish      func(*testing.T, *store.Store)
	requireKept func(*testing.T, *store.Store, string)
}

func commentFills() []commentFill {
	return []commentFill{
		{
			function:    "comment_anchor_artifacts_fill_batch",
			owe:         oweTheAnchorFill,
			state:       `select id::text, (select count(*) from comment_anchor_artifacts) from comment_anchor_artifacts_fill`,
			finish:      fillAnchorArtifacts,
			requireKept: requireAnchorArtifactsKept,
		},
		{
			function: "comment_scope_facts_fill_batch",
			owe:      oweTheScopeFill,
			state:    `select id::text, (select count(*) from comment_scope_facts) + (select count(*) from comment_scope_dependencies) from comment_scope_facts_fill`,
			finish:   fillScopeFacts,
			requireKept: func(t *testing.T, database *store.Store, _ string) {
				t.Helper()
				requireCommentHydrationRowsMatchWalk(t, database.Pool, true)
			},
		},
	}
}

func oweTheScopeFill(t *testing.T, database *store.Store) {
	t.Helper()
	execAll(t, database.Pool, "owe the scope fill every comment",
		`delete from comment_scope_facts`,
		`delete from comment_scope_dependencies`,
		`delete from comment_scope_facts_fill`,
		`insert into comment_scope_facts_fill default values`)
}

func fillScopeFacts(t *testing.T, database *store.Store) {
	t.Helper()
	var owed int64
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select count(*) from comments
		where id > coalesce((select id from comment_scope_facts_fill), '00000000-0000-0000-0000-000000000000'::uuid)`).Scan(&owed); err != nil {
		t.Fatalf("count the comments above the scope fill's cursor: %v", err)
	}
	if passed, err := database.FillCommentScopeFacts(testwait.Context(t)); err != nil || passed != owed {
		t.Fatalf("fill comment_scope_facts as the boot does: passed %d comments, %v, want the %d above the cursor", passed, err, owed)
	}
	requireFillCursorEmpty(t, database, "comment_scope_facts_fill")
}

func TestTheCommentAnchorFillNeverQueuesBehindAnOverlappingSuggestionWrite(t *testing.T) {
	t.Parallel()
	for _, fill := range commentFills() {
		t.Run(fill.function, func(t *testing.T) {
			t.Parallel()
			rig := newAnchorArtifactsRig(t)
			earlier := createThreadComment(t, rig.handler, rig.issue, map[string]any{
				"body": "The narrower replacement.", "anchor": map[string]any{"artifact": "spec", "quote": "fox"},
				"suggestion": map[string]string{"replace_with": "cat"},
			}, "alice")
			later := createThreadComment(t, rig.handler, rig.issue, map[string]any{
				"body": "The overlapping replacement.", "anchor": map[string]any{"artifact": "spec", "quote": "brown fox"},
				"suggestion": map[string]string{"replace_with": "brown dog"},
			}, "alice")
			const first = "00000000-0000-4000-8000-000000000001"
			insertCommentAsBaseWithID(t, rig.database.Pool, first, rig.issue, storedAnchor(t, rig.spec, "quick", ""))
			fill.owe(t, rig.database)
			reached, release := make(chan struct{}), make(chan struct{})
			var reachedOnce sync.Once
			let := sync.OnceFunc(func() { close(release) })
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/comments/"+later.ID+"/accept", nil, "alice")
			request = request.WithContext(store.WithBeforeCommit(request.Context(), func(ctx context.Context, tx pgx.Tx) error {
				var orphaned bool
				if err := tx.QueryRow(ctx, `select coalesce((anchor->>'orphaned')::boolean, false) from comments where id = $1`, earlier.ID).Scan(&orphaned); err != nil {
					return err
				}
				if !orphaned {
					return nil
				}
				reachedOnce.Do(func() { close(reached) })
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}))
			written := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				defer close(written)
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)
				written <- response
			}()
			testcleanup.Add(t, func() {
				let()
				testwait.ReceiveInCleanup(t, "the overlapping suggestion writer to return", written)
			})
			testwait.Receive(t, "the actual overlapping suggestion writer before its commit", reached)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			conn, err := rig.database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			filled := make(chan error, 1)
			go func() {
				defer close(filled)
				var taken int
				filled <- conn.QueryRow(ctx, `select `+fill.function+`(100000)`).Scan(&taken)
			}()
			testcleanup.Add(t, func() {
				cancel()
				testwait.ReceiveInCleanup(t, "the fill batch to return before its connection goes back", filled)
				conn.Release()
			})
			var fillErr error
			testwait.Until(t, "the fill to refuse the busy source batch without queuing", func() (bool, bool) {
				select {
				case fillErr = <-filled:
					return true, true
				default:
				}
				var queued bool
				if err := rig.database.Pool.QueryRow(testwait.Context(t),
					`select cardinality(pg_blocking_pids($1)) > 0`, conn.Conn().PgConn().PID()).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				if queued {
					t.Error("the comment-source fill queued a blocking row lock behind the overlapping suggestion writer")
					cancel()
					fillErr = testwait.Receive(t, "the cancelled queued fill batch", filled)
					return false, true
				}
				return false, false
			})
			var refused *pgconn.PgError
			if !errors.As(fillErr, &refused) || refused.Code != "55P03" {
				t.Errorf("busy fill batch returned %v, want NOWAIT refusal 55P03", fillErr)
			}
			var cursor *string
			var kept int
			if err := rig.database.Pool.QueryRow(testwait.Context(t), fill.state).Scan(&cursor, &kept); err != nil {
				t.Fatal(err)
			}
			if cursor != nil || kept != 0 {
				t.Errorf("an aborted batch advanced its cursor to %v or wrote %d rows, want an unchanged empty projection and null cursor", cursor, kept)
			}
			let()
			wantStatus(t, "accept the overlapping suggestion beside the refused fill", testwait.Receive(t, "the overlapping suggestion's answer", written), http.StatusOK)
			fill.finish(t, rig.database)
			fill.requireKept(t, rig.database, "the refused batch's retry after the overlapping suggestion committed")
		})
	}
}

func TestAnOverlappingSuggestionWaitsForOneCompleteCommentAnchorFillBatch(t *testing.T) {
	t.Parallel()
	for _, fill := range commentFills() {
		t.Run(fill.function, func(t *testing.T) {
			t.Parallel()
			rig := newAnchorArtifactsRig(t)
			earlier := createThreadComment(t, rig.handler, rig.issue, map[string]any{
				"body": "The narrower replacement.", "anchor": map[string]any{"artifact": "spec", "quote": "fox"},
				"suggestion": map[string]string{"replace_with": "cat"},
			}, "alice")
			later := createThreadComment(t, rig.handler, rig.issue, map[string]any{
				"body": "The overlapping replacement.", "anchor": map[string]any{"artifact": "spec", "quote": "brown fox"},
				"suggestion": map[string]string{"replace_with": "brown dog"},
			}, "alice")
			acceptHandler, acceptPID := oneConnectionHandler(t, rig.deps)
			fill.owe(t, rig.database)
			batch := beginRowTx(t, rig.database)
			var taken int
			if err := batch.QueryRow(testwait.Context(t), `select `+fill.function+`(100000)`).Scan(&taken); err != nil || taken < 2 {
				t.Fatalf("take the fill's complete source batch: %d, %v", taken, err)
			}
			written := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				defer close(written)
				written <- dispatchRequest(t, acceptHandler, http.MethodPost, "/api/v1/comments/"+later.ID+"/accept", nil, "alice")
			}()
			testcleanup.Add(t, func() {
				_ = batch.Rollback(context.Background())
				testwait.ReceiveInCleanup(t, "the overlapping suggestion writer to return", written)
			})
			if response, early := storetest.WaitForQueuedBehind(t, batch, acceptPID, written); early {
				t.Fatalf("the serving suggestion answered %d before waiting for the fill: %s", response.Code, response.Body.String())
			}
			var onSourceRow bool
			if err := batch.QueryRow(testwait.Context(t), `select exists (
				select 1 from pg_locks
				where pid = $1 and not granted and locktype = 'transactionid' and pg_backend_pid() = any(pg_blocking_pids(pid))
			)`, acceptPID).Scan(&onSourceRow); err != nil || !onSourceRow {
				t.Fatalf("the overlapping suggestion waits for a source row the batch holds = %t, %v, want true, not an advisory guard alone", onSourceRow, err)
			}
			commitTx(t, batch, "the complete fill batch that the serving suggestion writer waits behind")
			wantStatus(t, "accept the overlapping suggestion after the fill's one batch",
				testwait.Receive(t, "the overlapping suggestion's answer after the fill committed", written), http.StatusOK)
			read := readThreadComment(t, rig.handler, earlier.ID)
			if read.Anchor == nil || !read.Anchor.Orphaned {
				t.Fatalf("the overlapping suggestion left the narrower anchor %#v, want it orphaned", read.Anchor)
			}
			fill.finish(t, rig.database)
			fill.requireKept(t, rig.database, "the fill-first lock order with the actual overlapping suggestion writer")
		})
	}
}

func TestTheCommentAnchorFillCannotMakeAnOverlappingSuggestionTheDeadlockVictim(t *testing.T) {
	t.Parallel()
	rig := newAnchorArtifactsRig(t)
	one := createThreadComment(t, rig.handler, rig.issue, map[string]any{
		"body": "The narrower replacement.", "anchor": map[string]any{"artifact": "spec", "quote": "fox"},
		"suggestion": map[string]string{"replace_with": "cat"},
	}, "alice")
	two := createThreadComment(t, rig.handler, rig.issue, map[string]any{
		"body": "The overlapping replacement.", "anchor": map[string]any{"artifact": "spec", "quote": "brown fox"},
		"suggestion": map[string]string{"replace_with": "brown dog"},
	}, "alice")
	accepted, refreshed := one, two
	if accepted.ID > refreshed.ID {
		accepted, refreshed = refreshed, accepted
	}
	low, high := uuid.MustParse(accepted.ID), uuid.MustParse(refreshed.ID)
	middle := new(big.Int).Add(new(big.Int).SetBytes(low[:]), new(big.Int).SetBytes(high[:]))
	middle.Rsh(middle, 1)
	gateID := uuid.UUID(middle.FillBytes(make([]byte, 16))).String()
	if gateID <= accepted.ID || gateID >= refreshed.ID {
		t.Fatal("the two suggestions' UUIDs leave no row between them")
	}
	insertCommentAsBaseWithID(t, rig.database.Pool, gateID, rig.issue, storedAnchor(t, rig.spec, "quick", ""))
	execNamed(t, rig.database.Pool, "keep the gate comment outside the open-anchor refresh", `update comments set resolved = true where id = $1`, gateID)
	oweTheAnchorFill(t, rig.database)
	acceptHandler, acceptPID := oneConnectionHandler(t, rig.deps)
	gate := beginRowTx(t, rig.database)
	execNamed(t, gate, "hold the row between the two suggestions", `select 1 from comments where id = $1 for update`, gateID)
	ctx := testwait.Context(t)
	connection, err := rig.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	fillPID := connection.Conn().PgConn().PID()
	filled := make(chan error, 1)
	go func() {
		var taken int
		filled <- connection.QueryRow(ctx, `select comment_anchor_artifacts_fill_batch(100000)`).Scan(&taken)
	}()
	finished := false
	var fillErr error
	testwait.Until(t, "the fill to refuse the whole batch or reach the middle row after locking the accepted suggestion", func() (bool, bool) {
		select {
		case fillErr = <-filled:
			finished = true
			return true, true
		default:
		}
		var queued bool
		if err := rig.database.Pool.QueryRow(ctx, `select cardinality(pg_blocking_pids($1)) > 0`, fillPID).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return queued, queued
	})
	written := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		written <- dispatchRequest(t, acceptHandler, http.MethodPost, "/api/v1/comments/"+accepted.ID+"/accept", nil, "alice")
	}()
	var response *httptest.ResponseRecorder
	if finished {
		var refused *pgconn.PgError
		if !errors.As(fillErr, &refused) || refused.Code != "55P03" {
			t.Fatalf("the fill's refusal before the writer returned %v, want 55P03", fillErr)
		}
		response = testwait.Receive(t, "the overlapping suggestion while the middle row remains held", written)
	} else {
		if answer, early := storetest.WaitForQueuedBehindBackend(t, rig.database, fillPID, acceptPID, written); early {
			t.Fatalf("the serving suggestion answered %d before waiting for the fill: %s", answer.Code, answer.Body.String())
		}
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !finished {
		fillErr = testwait.Receive(t, "the source batch after its middle row was released", filled)
		response = testwait.Receive(t, "the serving suggestion after the fill requested the refreshed comment", written)
		if fillErr != nil {
			t.Logf("the old blocking fill's batch ended with %v", fillErr)
		}
	}
	wantStatus(t, "the overlapping suggestion when its wait began before the fill's conflicting wait", response, http.StatusOK)
	fillAnchorArtifacts(t, rig.database)
	requireAnchorArtifactsKept(t, rig.database, "the serving-writer-victim wait order")
}
