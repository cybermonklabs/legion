package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type legacyMessageQuoteRig struct {
	handler http.Handler
	db      *store.Store
	served  *server
	issue   struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	scope   model.Message
	display model.Message
	comment model.Comment
}

func newLegacyMessageQuoteRig(t *testing.T) legacyMessageQuoteRig {
	t.Helper()
	_, handler, db, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "LEGACYC", "A SQL compatibility collision", "The comment's document.\n")
	scopeIssue := createInteractionIssue(t, handler, "LEGACYA", "Original scope source", "The original scope document.\n")
	displayIssue := createInteractionIssue(t, handler, "LEGACYB", "Displayed source", "The displayed source's document.\n")
	scope := createIssueMessage(t, handler, scopeIssue.Key, map[string]any{"body": "Scope alpha."}, "alice")
	display := createIssueMessage(t, handler, displayIssue.Key, map[string]any{"body": "Displayed beta."}, "alice")
	for _, id := range []string{scope.ID, display.ID} {
		if _, err := refs.IndexOwedItemBlocks(testwait.Context(t), db.Pool, refs.OwedItemBlock{Kind: refs.ItemMessage, ID: id}, testOrigins); err != nil {
			t.Fatal(err)
		}
	}
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The selected comment stays unchanged."}, "bob")
	return legacyMessageQuoteRig{handler: handler, db: db, served: served, issue: issue, scope: scope, display: display, comment: comment}
}

func (r legacyMessageQuoteRig) pointComment(t *testing.T) {
	t.Helper()
	execNamed(t, r.db.Pool, "write a SQL-only legacy message pointer, not an HTTP comment shape", `
		update comments set replies_to_block = 'message/' || $2::uuid::text || '#b1',
		       replies_to_quote = 'alpha', replies_to_occurrence = 0 where id = $1`, r.comment.ID, r.scope.ID)
}

func (r legacyMessageQuoteRig) insertReply(ctx context.Context, tx pgx.Tx, display string) error {
	_, err := tx.Exec(ctx, `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence)
		values ($1, $2, '{"kind":"user","id":"bob"}', 'A SQL-only coincident message reply.',
		        $3, 'message/' || $3::uuid::text || '#b1', 'beta', 0)`, r.comment.ID, *r.display.IssueKey, display)
	return err
}

func (r legacyMessageQuoteRig) requireWarmLive(t *testing.T, previous string, what string) string {
	t.Helper()
	target := "/api/v2/issues/" + r.issue.Key + "/comments?limit=1&offset=0"
	response := listRead(t, r.handler, target, listReadOptions{login: "bob", etag: previous})
	wantStatus(t, what, response, http.StatusOK)
	tag := listETagOf(t, response, what)
	if previous != "" && tag == previous {
		t.Fatalf("%s kept the prior validator %s", what, tag)
	}
	var got struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	live, err := r.served.loadOwnerComments(testwait.Context(t), r.db.Pool, everyReader, privateNodeReader(), issueOwner(r.issue.Key), "")
	if err != nil || len(live) != 1 || len(got.Items) != 1 {
		t.Fatalf("%s: live=%+v page=%s err=%v", what, live, response.Body.Bytes(), err)
	}
	encoded, err := json.Marshal(newShapedComment(live[0], false))
	if err != nil {
		t.Fatal(err)
	}
	var actual, expected any
	if err := json.Unmarshal(got.Items[0], &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("%s: warm page differs from unchanged live hydration:\npage: %s\nlive: %s", what, got.Items[0], encoded)
	}
	requirePagedCommentHydrationLive(t, r.served, issueOwner(r.issue.Key), what)
	return tag
}

func TestLegacySQLMessageQuoteRolesSettleConcurrentWritesInBothOrders(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"reply-publication", "display-block-write", "display-visibility", "scope-spec"} {
		for _, sourceFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/source-first=%t", scenario, sourceFirst), func(t *testing.T) {
				t.Parallel()
				rig := newLegacyMessageQuoteRig(t)
				var dependency, source lockOrderWrite
				focus := "message/" + rig.comment.ID
				switch scenario {
				case "reply-publication":
					dependency = func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `update comments set replies_to_block = 'message/' || $2::uuid::text || '#b1' where id = $1`, rig.comment.ID, rig.scope.ID)
						return err
					}
					source = func(ctx context.Context, tx pgx.Tx) error { return rig.insertReply(ctx, tx, rig.display.ID) }
				case "display-block-write", "display-visibility":
					rig.pointComment(t)
					tx := beginRowTx(t, rig.db)
					if err := rig.insertReply(testwait.Context(t), tx, rig.scope.ID); err != nil {
						t.Fatal(err)
					}
					commitTx(t, tx, "seed the SQL-only coincident reply")
					dependency = func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `update messages set replies_to_block = 'message/' || $2::uuid::text || '#b1' where id = $1`, rig.comment.ID, rig.display.ID)
						return err
					}
					focus = "message/" + rig.display.ID
					if scenario == "display-block-write" {
						source = func(ctx context.Context, tx pgx.Tx) error {
							_, err := tx.Exec(ctx, `update message_blocks set excerpt = 'A block-only SQL rewrite.', position = null, removed_at = now() where message_id = $1 and block_id = 'b1'`, rig.display.ID)
							return err
						}
					} else {
						source = func(ctx context.Context, tx pgx.Tx) error {
							_, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
								values ('message', $1, 'message', 'author', 'live', now(), '{"kind":"user","id":"alice"}', 0)
								on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by`, rig.display.ID)
							return err
						}
					}
				case "scope-spec":
					rig.pointComment(t)
					tx := beginRowTx(t, rig.db)
					if err := rig.insertReply(testwait.Context(t), tx, rig.display.ID); err != nil {
						t.Fatal(err)
					}
					commitTx(t, tx, "seed the SQL-only coincident reply")
					other := createInteractionIssue(t, rig.handler, "LEGACYS", "A later scope owner", "The first spec.\n")
					notes := uploadDocument(t, rig.handler, "/api/v1/issues/"+other.Key, "notes.md", "The replacement spec.\n").Artifact
					dependency = func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `update messages set issue_key = $2 where id = $1`, rig.scope.ID, other.Key)
						return err
					}
					focus = "spec/" + other.Key
					source = func(ctx context.Context, tx pgx.Tx) error {
						if _, err := tx.Exec(ctx, `update artifacts set is_primary = false where issue_key = $1 and is_primary`, other.Key); err != nil {
							return err
						}
						_, err := tx.Exec(ctx, `update artifacts set is_primary = true where id = $1`, notes.ID)
						return err
					}
				}
				before := rig.requireWarmLive(t, "", "before concurrent SQL-only legacy writes")
				lastSeq := issueLastSeq(t, rig.db, rig.issue.Key)
				beforeWM, beforeMark := markReading(t, rig.db.Pool, rig.issue.Key, rig.comment.ID)
				first, second := dependency, source
				if sourceFirst {
					first, second = source, dependency
				}
				holder := holdKeptRow(t, rig.db, focus+"'s hydration guard", `select 1 from pg_advisory_xact_lock(hashtext('dispatch-comment-hydration'), (hashtextextended($1, 0) & 255)::integer)`, focus)
				firstDone := commitBehind(t, rig.db, holder, "the first legacy message-role settlement", first)
				secondReached, releaseSecond, secondDone := gateCommentHydrationCommit(t, rig.db, holder, second)
				testwait.Receive(t, "the other legacy source write before settlement", secondReached)
				if err := holder.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the first legacy source commit", firstDone); err != nil {
					t.Fatalf("first commit, including any 40P01: %v", err)
				}
				middleWM, middleMark := markReading(t, rig.db.Pool, rig.issue.Key, rig.comment.ID)
				middle := before
				if sourceFirst {
					if middleWM != beforeWM || middleMark != beforeMark {
						t.Fatalf("an as-yet unconsumed source changed C's marks: (%d,%d) -> (%d,%d)", beforeWM, beforeMark, middleWM, middleMark)
					}
					requirePagedCommentHydrationLive(t, rig.served, issueOwner(rig.issue.Key), "only the not-yet-consumed source committed")
				} else {
					if middleWM <= beforeWM || middleMark <= beforeWM {
						t.Fatalf("dependency publication did not mark C: (%d,%d) -> (%d,%d)", beforeWM, beforeMark, middleWM, middleMark)
					}
					middle = rig.requireWarmLive(t, before, "only the dependency publication committed")
				}
				releaseSecond()
				if err := testwait.Receive(t, "the second legacy source commit", secondDone); err != nil {
					t.Fatalf("second commit, including any 40P01: %v", err)
				}
				afterWM, afterMark := markReading(t, rig.db.Pool, rig.issue.Key, rig.comment.ID)
				if afterWM <= middleWM || afterMark <= middleWM || afterMark <= middleMark {
					t.Fatalf("second commit did not re-mark C: (%d,%d) -> (%d,%d)", middleWM, middleMark, afterWM, afterMark)
				}
				if got := issueLastSeq(t, rig.db, rig.issue.Key); got != lastSeq {
					t.Fatalf("dependency-only writers moved C's owner's last_seq: %d -> %d", lastSeq, got)
				}
				rig.requireWarmLive(t, middle, "both legacy source commits, independently observed")
			})
		}
	}
}

func TestLegacySQLMessageQuoteRolesReuseFillRollbackImmediateAndTruncateProtocols(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"release fill", "savepoint rollback", "immediate", "truncate messages", "truncate message_blocks"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			rig := newLegacyMessageQuoteRig(t)
			rig.pointComment(t)
			if mode != "release fill" {
				tx := beginRowTx(t, rig.db)
				if err := rig.insertReply(testwait.Context(t), tx, rig.display.ID); err != nil {
					t.Fatal(err)
				}
				commitTx(t, tx, "seed the SQL-only coincident reply")
			}
			before := rig.requireWarmLive(t, "", "before "+mode)
			beforeWM, beforeMark := markReading(t, rig.db.Pool, rig.issue.Key, rig.comment.ID)
			if mode == "release fill" {
				execAll(t, rig.db.Pool, "owe the legacy dependency fill", `delete from comment_scope_facts`,
					`delete from comment_scope_dependencies`, `delete from comment_scope_facts_fill`,
					`insert into comment_scope_facts_fill default values`)
				if count, err := rig.db.FillCommentScopeFacts(testwait.Context(t)); err != nil || count != 1 {
					t.Fatalf("fill of the unchanged SQL-only comment: count=%d err=%v", count, err)
				}
				var missingReplyDependency bool
				if err := rig.db.Pool.QueryRow(testwait.Context(t), `select exists (
					select 1 from comment_scope_dependencies where comment_id = $1 and dependency = 'message/' || $1::uuid::text
				)`, rig.comment.ID).Scan(&missingReplyDependency); err != nil || !missingReplyDependency {
					t.Fatalf("release fill lost the absent coincident reply identity: present=%t err=%v", missingReplyDependency, err)
				}
				tx := beginRowTx(t, rig.db)
				if err := rig.insertReply(testwait.Context(t), tx, rig.display.ID); err != nil {
					t.Fatal(err)
				}
				commitTx(t, tx, "publish R after the release fill")
			} else if mode == "savepoint rollback" {
				tx := beginRowTx(t, rig.db)
				execNamed(t, tx, "save the legacy source state", `savepoint legacy_source`)
				execNamed(t, tx, "move only the coincident reply inside a savepoint",
					`update messages set replies_to_block = 'message/' || $2::uuid::text || '#b1' where id = $1`, rig.comment.ID, rig.scope.ID)
				execNamed(t, tx, "restore the source and its transaction-local debt", `rollback to legacy_source`)
				commitTx(t, tx, "rolled-back legacy dependency change")
				rolledBack := beginRowTx(t, rig.db)
				execNamed(t, rolledBack, "change only R before full rollback", `update messages set replies_to_quote = 'discarded' where id = $1`, rig.comment.ID)
				if err := rolledBack.Rollback(testwait.Context(t)); err != nil {
					t.Fatal(err)
				}
				if watermark, mark := markReading(t, rig.db.Pool, rig.issue.Key, rig.comment.ID); watermark != beforeWM || mark != beforeMark {
					t.Fatalf("rolled-back legacy sources published marks: (%d,%d) -> (%d,%d)", beforeWM, beforeMark, watermark, mark)
				}
				response := listRead(t, rig.handler, "/api/v2/issues/"+rig.issue.Key+"/comments?limit=1&offset=0", listReadOptions{login: "bob", etag: before})
				wantStatus(t, "unchanged list after both legacy rollbacks", response, http.StatusNotModified)
				execNamed(t, rig.db.Pool, "commit a quote change after rolled-back debt", `update messages set replies_to_quote = 'Displayed' where id = $1`, rig.comment.ID)
			} else if mode == "immediate" {
				tx := beginRowTx(t, rig.db)
				immediately(t, tx)
				for _, quote := range []string{"Displayed", "beta."} {
					execNamed(t, tx, "change R under immediate constraints", `update messages set replies_to_quote = $2 where id = $1`, rig.comment.ID, quote)
					var mark int64
					if err := tx.QueryRow(testwait.Context(t), `select seq from comment_list_marks where issue_key = $1 and comment_id = $2`, rig.issue.Key, rig.comment.ID).Scan(&mark); err != nil || mark <= beforeWM {
						t.Fatalf("immediate legacy quote write left C unmarked: mark=%d before=%d err=%v", mark, beforeWM, err)
					}
					beforeWM = mark
				}
				commitTx(t, tx, "repeated immediate legacy quote changes")
			} else {
				execNamed(t, rig.db.Pool, mode, mode+` cascade`)
			}
			afterWM, afterMark := markReading(t, rig.db.Pool, rig.issue.Key, rig.comment.ID)
			if afterWM <= beforeMark || afterMark <= beforeMark {
				t.Fatalf("%s did not re-mark the unchanged comment: (%d,%d) -> (%d,%d)", mode, beforeWM, beforeMark, afterWM, afterMark)
			}
			rig.requireWarmLive(t, before, mode)
		})
	}
}
