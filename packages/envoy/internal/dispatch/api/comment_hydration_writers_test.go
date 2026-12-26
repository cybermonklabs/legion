package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func holdCommentHydrationIdentity(t *testing.T, db *store.Store, id string) pgx.Tx {
	t.Helper()
	return holdKeptRow(t, db, "comment/"+id+"'s hydration guard",
		`select 1 from pg_advisory_xact_lock(hashtext('dispatch-comment-hydration'), (hashtextextended('comment/' || $1::text, 0) & 255)::integer)`, id)
}

func gateCommentHydrationCommit(t *testing.T, db *store.Store, holder pgx.Tx, write lockOrderWrite) (<-chan struct{}, func(), <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	reached, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	ctx = store.WithBeforeCommit(ctx, func(ctx context.Context, _ pgx.Tx) error {
		close(reached)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	done := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		done <- pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error { return write(ctx, tx) })
	}()
	t.Cleanup(func() {
		_ = holder.Rollback(context.Background())
		resume()
		cancel()
		testwait.Receive(t, "the gated hydration writer to return its connection", returned)
	})
	return reached, resume, done
}

func TestCommentScopeFactsFollowConcurrentParentAndChildCommitsInBothOrders(t *testing.T) {
	t.Parallel()
	for _, parentFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "parent first", false: "child first"}[parentFirst], func(t *testing.T) {
			t.Parallel()
			_, handler, db, served := browserDocumentServer(t)
			issue := createInteractionIssue(t, handler, "SCOPEW", "Concurrent scope writers", "A spec.\n")
			notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "Notes.\n").Artifact
			root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The root."}, "alice")
			target := commentListOf(issue.Key)
			beforeETag := commentListValidator(t, handler, target, "GET "+target)
			beforeWM, beforeRootMark := markReading(t, db.Pool, issue.Key, root.ID)
			childID := uuid.NewString()
			writeParent := func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update comments set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, root.ID, notes.ID)
				return err
			}
			writeChild := func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `insert into comments(id,issue_key,author,body,reply_to) values($1,$2,'{"kind":"user","id":"alice"}','The child.',$3)`, childID, issue.Key, root.ID)
				return err
			}
			first, second := writeParent, writeChild
			if !parentFirst {
				first, second = writeChild, writeParent
			}
			holder := holdKeptRow(t, db, issue.Key+"'s watermark", `select 1 from comment_watermarks where issue_key=$1 for update`, issue.Key)
			firstDone := commitBehind(t, db, holder, "the first parent/child settlement", first)
			secondReached, releaseSecond, secondDone := gateCommentHydrationCommit(t, db, holder, second)
			testwait.Receive(t, "the second parent/child source write to reach its pre-settlement gate", secondReached)
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the first parent/child settlement to commit while the second remains gated", firstDone); err != nil {
				t.Fatalf("first parent/child commit, including any 40P01: %v", err)
			}
			middleWM, middleRootMark := markReading(t, db.Pool, issue.Key, root.ID)
			_, middleChildMark := markReading(t, db.Pool, issue.Key, childID)
			if middleWM <= beforeWM {
				t.Fatalf("first writer did not advance watermark %d: %d", beforeWM, middleWM)
			}
			if parentFirst {
				if middleRootMark <= beforeRootMark || middleChildMark != 0 {
					t.Fatalf("parent-only commit left root/child marks %d/%d, want root >%d and no child", middleRootMark, middleChildMark, beforeRootMark)
				}
			} else if middleChildMark <= beforeWM || middleRootMark != beforeRootMark {
				t.Fatalf("child-only commit left root/child marks %d/%d, want unchanged root %d and child >%d", middleRootMark, middleChildMark, beforeRootMark, beforeWM)
			}
			middleETag := requireMovedValidator(t, handler, target, beforeETag, "only the first parent/child commit")
			requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), "first parent/child commit while second is gated")
			releaseSecond()
			if err := testwait.Receive(t, "the second parent/child settlement after its gate is released", secondDone); err != nil {
				t.Fatalf("second parent/child commit, including any 40P01: %v", err)
			}
			requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), "both individually observed parent/child commits")
			var document string
			if err := db.Pool.QueryRow(testwait.Context(t), `select document_id::text from comment_scope_facts where comment_id=$1`, childID).Scan(&document); err != nil || document != notes.ID {
				t.Fatalf("child fact = %q, %v; want %s", document, err, notes.ID)
			}
			afterWM, afterRootMark := markReading(t, db.Pool, issue.Key, root.ID)
			_, afterChildMark := markReading(t, db.Pool, issue.Key, childID)
			if afterWM <= middleWM || afterChildMark <= middleWM || afterChildMark <= middleChildMark {
				t.Fatalf("second writer did not re-mark the child: intermediate wm/child=%d/%d, final=%d/%d", middleWM, middleChildMark, afterWM, afterChildMark)
			}
			if !parentFirst && afterRootMark <= middleRootMark {
				t.Fatalf("later parent commit did not re-mark root: %d -> %d", middleRootMark, afterRootMark)
			}
			requireMovedValidator(t, handler, target, middleETag, "the second parent/child commit alone")
		})
	}
}

func TestCommentVisibilityAndPublicationSettleTogetherInBothOrders(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"visibility-vs-descendant", "uncommitted-comment-vs-graph-insert", "uncommitted-comment-vs-graph-update"} {
		for _, commentFirst := range []bool{true, false} {
			t.Run(scenario+"/"+map[bool]string{true: "comment-first", false: "graph-first"}[commentFirst], func(t *testing.T) {
				t.Parallel()
				_, handler, db, served := browserDocumentServer(t)
				issue := createInteractionIssue(t, handler, "VISRACE", "Visibility race", "A spec.\n")
				root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The root."}, "alice")
				target := commentListOf(issue.Key)
				childID := uuid.NewString()
				var focusID string
				var writeA, writeB lockOrderWrite
				switch scenario {
				case "visibility-vs-descendant":
					focusID = root.ID
					execNamed(t, db.Pool, "seed project-visible root node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
						values ('comment', $1, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0) on conflict do nothing`, root.ID)
					writeA = func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `insert into comments (id, issue_key, author, body, reply_to) values ($1, $2, '{"kind":"user","id":"bob"}', 'Descendant.', $3)`, childID, issue.Key, root.ID)
						return err
					}
					writeB = func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `update graph_nodes set visibility = 'author' where kind = 'comment' and id = $1`, root.ID)
						return err
					}
				case "uncommitted-comment-vs-graph-insert":
					focusID = childID
					writeA = func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `insert into comments (id, issue_key, author, body, reply_to) values ($1, $2, '{"kind":"user","id":"alice"}', 'Published beside graph insert.', $3)`, childID, issue.Key, root.ID)
						return err
					}
					writeB = func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
							values ('comment', $1, 'comment', 'author', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, childID)
						return err
					}
				case "uncommitted-comment-vs-graph-update":
					focusID = childID
					execNamed(t, db.Pool, "seed pre-existing project node for future comment", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
						values ('comment', $1, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, childID)
					writeA = func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `insert into comments (id, issue_key, author, body, reply_to) values ($1, $2, '{"kind":"user","id":"alice"}', 'Published beside graph update.', $3)`, childID, issue.Key, root.ID)
						return err
					}
					writeB = func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, `update graph_nodes set visibility = 'author', made_by = '{"kind":"user","id":"bob"}' where kind = 'comment' and id = $1`, childID)
						return err
					}
				}
				beforeETag := commentListValidator(t, handler, target, "GET "+target)
				beforeWM, beforeRootMark := markReading(t, db.Pool, issue.Key, root.ID)
				first, second := writeA, writeB
				if !commentFirst {
					first, second = writeB, writeA
				}
				holder := holdCommentHydrationIdentity(t, db, focusID)
				firstDone := commitBehind(t, db, holder, "the first visibility/publication settlement", first)
				secondReached, releaseSecond, secondDone := gateCommentHydrationCommit(t, db, holder, second)
				testwait.Receive(t, "the second visibility/publication source write to reach its pre-settlement gate", secondReached)
				if err := holder.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the first visibility/publication settlement while the second remains gated", firstDone); err != nil {
					t.Fatalf("%s first commit, including any 40P01: %v", scenario, err)
				}
				middleWM, middleRootMark := markReading(t, db.Pool, issue.Key, root.ID)
				_, middleChildMark := markReading(t, db.Pool, issue.Key, childID)
				var middleETag string
				if commentFirst {
					if middleWM <= beforeWM || middleChildMark <= beforeWM || middleRootMark != beforeRootMark {
						t.Fatalf("first publication left wm/root/child=%d/%d/%d; before=%d/%d", middleWM, middleRootMark, middleChildMark, beforeWM, beforeRootMark)
					}
					middleETag = requireMovedValidator(t, handler, target, beforeETag, "only the comment publication")
				} else if scenario == "visibility-vs-descendant" {
					if middleWM <= beforeWM || middleRootMark <= beforeRootMark || middleChildMark != 0 {
						t.Fatalf("first parent visibility change left wm/root/child=%d/%d/%d; before=%d/%d", middleWM, middleRootMark, middleChildMark, beforeWM, beforeRootMark)
					}
					middleETag = requireMovedValidator(t, handler, target, beforeETag, "only the parent visibility change")
				} else {
					if middleWM != beforeWM || middleRootMark != beforeRootMark || middleChildMark != 0 {
						t.Fatalf("graph write for an unpublished comment changed marks: wm/root/child=%d/%d/%d; before=%d/%d", middleWM, middleRootMark, middleChildMark, beforeWM, beforeRootMark)
					}
					middleETag = commentListValidator(t, handler, target, "validator while the comment remains unpublished")
				}
				requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), scenario+" after only the first commit")
				releaseSecond()
				if err := testwait.Receive(t, "the second visibility/publication settlement after releasing its gate", secondDone); err != nil {
					t.Fatalf("%s second commit, including any 40P01: %v", scenario, err)
				}
				requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), scenario+" after the second commit")
				var private bool
				if err := db.Pool.QueryRow(testwait.Context(t), `select author_key is not null from comment_scope_facts where comment_id=$1`, childID).Scan(&private); err != nil || !private {
					t.Fatalf("publication lost the graph restriction: private=%t, %v", private, err)
				}
				afterWM, afterRootMark := markReading(t, db.Pool, issue.Key, root.ID)
				_, afterChildMark := markReading(t, db.Pool, issue.Key, childID)
				if afterWM <= middleWM || afterChildMark <= middleWM || afterChildMark <= middleChildMark {
					t.Fatalf("later commit did not advance the child mark: middle wm/child=%d/%d; final=%d/%d", middleWM, middleChildMark, afterWM, afterChildMark)
				}
				if scenario == "visibility-vs-descendant" && commentFirst {
					if afterRootMark <= middleRootMark {
						t.Fatalf("later root visibility change failed to re-mark root: %d -> %d", middleRootMark, afterRootMark)
					}
				} else if afterRootMark != middleRootMark {
					t.Fatalf("second writer changed an unaffected root mark: %d -> %d", middleRootMark, afterRootMark)
				}
				requireMovedValidator(t, handler, target, middleETag, scenario+" second commit alone")
			})
		}
	}
}

func TestCommentHydrationRefusesNonReadCommittedIsolation(t *testing.T) {
	t.Parallel()
	for _, level := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(level), func(t *testing.T) {
			t.Parallel()
			handler, db := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "ISOLATE", "Isolation guard", "A spec.")
			root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Before."}, "alice")
			tx, err := db.Pool.BeginTx(testwait.Context(t), pgx.TxOptions{IsoLevel: level})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(testwait.Context(t), `update comments set body = 'Edited.' where id = $1`, root.ID); err != nil {
				t.Fatalf("source update failed before commit: %v", err)
			}
			err = tx.Commit(testwait.Context(t))
			if !store.ReadSQLState(err).Is("55000") {
				t.Fatalf("commit under %s = %v, want SQLSTATE 55000", level, err)
			}
		})
	}
}

func TestTruncatingAnyCommentHydrationSourceMaintainsFactsDependenciesAndLiveParity(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		table     string
		immediate bool
	}{
		{table: "comments"},
		{table: "comments", immediate: true},
		{table: "asks"},
		{table: "artifacts"},
		{table: "graph_nodes"},
	} {
		t.Run(fmt.Sprintf("%s/immediate=%t", scenario.table, scenario.immediate), func(t *testing.T) {
			t.Parallel()
			table := scenario.table
			_, handler, db, served := browserDocumentServer(t)
			issue := createInteractionIssue(t, handler, "TRUNCM", "Truncate source", "A spec.\n")
			notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "Notes.\n").Artifact
			ask := createPartAsk(t, handler, issue.Key, "Which scope?", map[string]string{"label": "A"})
			execNamed(t, db.Pool, "anchor ask to notes", `update asks set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, ask.ID, notes.ID)
			root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "On ask.", "ask_id": ask.ID}, "alice")
			reply := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Reply.", "reply_to": root.ID}, "bob")
			plain := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Plain spec root."}, "alice")
			execNamed(t, db.Pool, "reserve root for alice", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('comment', $1, 'comment', 'author', 'live', now(), '{"kind":"user","id":"alice"}', 0) on conflict (kind, id) do update set visibility = 'author'`, root.ID)
			target := commentListOf(issue.Key)
			beforeETag := commentListValidator(t, handler, target, "GET "+target)
			beforeWM, beforeReplyMark := markReading(t, db.Pool, issue.Key, reply.ID)
			if table == "comments" {
				tx := beginRowTx(t, db)
				if scenario.immediate {
					immediately(t, tx)
				}
				execNamed(t, tx, "truncate comments", `truncate public.comments cascade`)
				if scenario.immediate {
					var comments, facts, dependencies int
					if err := tx.QueryRow(testwait.Context(t), `select
						(select count(*) from comments), (select count(*) from comment_scope_facts),
						(select count(*) from comment_scope_dependencies)`).Scan(&comments, &facts, &dependencies); err != nil {
						t.Fatal(err)
					}
					if comments != 0 || facts != 0 || dependencies != 0 {
						t.Fatalf("immediate truncate left comments/facts/dependencies=%d/%d/%d before commit", comments, facts, dependencies)
					}
				}
				commitTx(t, tx, "truncate comments")
			} else {
				execNamed(t, db.Pool, "drop inbound foreign keys to "+table+" so comments survive", fmt.Sprintf(`do $$
					declare fk record;
					begin
						for fk in select conrelid::regclass as rel, conname from pg_constraint
						           where contype = 'f' and confrelid = 'public.%s'::regclass loop
							execute format('alter table %%s drop constraint %%I', fk.rel, fk.conname);
						end loop;
					end $$`, table))
				execNamed(t, db.Pool, "truncate "+table, `truncate public.`+table)
			}
			var factsCount, depsCount, commentsCount int
			if err := db.Pool.QueryRow(testwait.Context(t), `select (select count(*) from comment_scope_facts), (select count(*) from comment_scope_dependencies), (select count(*) from comments)`).Scan(&factsCount, &depsCount, &commentsCount); err != nil {
				t.Fatal(err)
			}
			if factsCount != commentsCount {
				t.Fatalf("after truncate %s: %d facts for %d comments", table, factsCount, commentsCount)
			}
			switch table {
			case "comments":
				if factsCount != 0 || depsCount != 0 {
					t.Fatalf("after truncate comments: left %d facts and %d deps", factsCount, depsCount)
				}
			case "asks":
				var doc *string
				var keptAskDep bool
				if err := db.Pool.QueryRow(testwait.Context(t), `select document_id::text, exists(select 1 from comment_scope_dependencies where comment_id=$1 and dependency='ask/'||$2)
					from comment_scope_facts where comment_id=$1`, reply.ID, ask.ID).Scan(&doc, &keptAskDep); err != nil || doc == nil || *doc != issue.PrimaryArtifactID || !keptAskDep {
					t.Fatalf("after truncate asks: reply doc=%v keptAskDep=%t err=%v, want spec %s and kept ask dep", doc, keptAskDep, err, issue.PrimaryArtifactID)
				}
			case "artifacts":
				var doc *string
				if err := db.Pool.QueryRow(testwait.Context(t), `select document_id::text from comment_scope_facts where comment_id=$1`, plain.ID).Scan(&doc); err != nil || doc != nil {
					t.Fatalf("after truncate artifacts: plain root doc=%v err=%v, want nil", doc, err)
				}
			case "graph_nodes":
				var restricted bool
				if err := db.Pool.QueryRow(testwait.Context(t), `select author_key is not null from comment_scope_facts where comment_id=$1`, reply.ID).Scan(&restricted); err != nil || restricted {
					t.Fatalf("after truncate graph_nodes: reply still restricted=%t err=%v", restricted, err)
				}
			}
			if table != "comments" {
				requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), "truncate "+table)
			}
			afterWM, afterReplyMark := markReading(t, db.Pool, issue.Key, reply.ID)
			if afterWM <= beforeWM || afterReplyMark <= beforeReplyMark {
				t.Fatalf("after truncate %s: watermark/mark (%d,%d) did not advance past (%d,%d)", table, afterWM, afterReplyMark, beforeWM, beforeReplyMark)
			}
			requireMovedValidator(t, handler, target, beforeETag, "truncate "+table)
		})
	}
}

func TestCommentScopeFillResumesWithoutChangingTheSourceAndKeepsConcurrentWrites(t *testing.T) {
	t.Parallel()
	_, handler, db, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "SCOPEFILL", "A resumable fact fill", "The spec.\n")
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The root."}, "alice")
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "The child.", "reply_to": root.ID}, "bob")
	before := rowVersions(t, db, "comments", "id")
	execAll(t, db.Pool, "owe the comment fact fill", `delete from comment_scope_facts`, `delete from comment_scope_dependencies`,
		`delete from comment_scope_facts_fill`, `insert into comment_scope_facts_fill default values`)
	var passed int
	if err := db.Pool.QueryRow(testwait.Context(t), `select comment_scope_facts_fill_batch(1)`).Scan(&passed); err != nil || passed != 1 {
		t.Fatalf("the first fill batch = %d,%v, want1,nil", passed, err)
	}
	notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "The notes.\n").Artifact
	execNamed(t, db.Pool, "a writer re-anchors a row while the fill is incomplete", `update comments set anchor=jsonb_build_object('artifact_id',$2::text) where id=$1`, root.ID, notes.ID)
	if _, err := db.FillCommentScopeFacts(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), "fill resumed after a source writer")
	filled := rowVersions(t, db, "comment_scope_facts", "comment_id")
	if count, err := db.FillCommentScopeFacts(testwait.Context(t)); count != 0 || err != nil {
		t.Fatalf("finished fill rerun = %d,%v", count, err)
	}
	after := rowVersions(t, db, "comments", "id")
	for id, version := range before {
		if id != root.ID && after[id] != version {
			t.Errorf("the fill rewrote unchanged comment %s", id)
		}
	}
	for id, version := range filled {
		if rowVersions(t, db, "comment_scope_facts", "comment_id")[id] != version {
			t.Errorf("finished fill rewrote fact %s", id)
		}
	}
}

func TestCommentScopeFactsRemainExactUnderRepeatedImmediateStatementsAndRollback(t *testing.T) {
	t.Parallel()
	_, handler, db, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "SCOPEIMM", "Each statement settles", "The spec.\n")
	notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "The notes.\n").Artifact
	root := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The root."}, "alice")
	child := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The child.", "reply_to": root.ID}, "bob")
	tx := beginRowTx(t, db)
	immediately(t, tx)
	for _, document := range []string{notes.ID, issue.PrimaryArtifactID, notes.ID} {
		execNamed(t, tx, "change the parent in immediate mode", `update comments set anchor=jsonb_build_object('artifact_id',$2::text) where id=$1`, root.ID, document)
		var actual string
		if err := tx.QueryRow(testwait.Context(t), `select document_id::text from comment_scope_facts where comment_id=$1`, child.ID).Scan(&actual); err != nil || actual != document {
			t.Fatalf("immediate child fact %q,%v, want %s", actual, err, document)
		}
	}
	execNamed(t, tx, "save settled facts", `savepoint settled`)
	execNamed(t, tx, "change inside the savepoint", `update comments set anchor=null where id=$1`, root.ID)
	execNamed(t, tx, "restore settled facts", `rollback to settled`)
	commitTx(t, tx, "repeated immediate scope writes")
	requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), "immediate writes and savepoint rollback")
}

func TestACommentMarkCannotCommitWithADisabledOrMissingTemporaryDrain(t *testing.T) {
	t.Parallel()
	for _, remove := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "missing"}[remove], func(t *testing.T) {
			t.Parallel()
			handler, db := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "MARKDRAIN", "A protected temp drain", "A spec.")
			comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "Marked."}, "alice")
			before, beforeMark := markReading(t, db.Pool, issue.Key, comment.ID)
			tx := beginRowTx(t, db)
			execNamed(t, tx, "make this session's debt tables", `select comment_hydration_tables_ready()`)
			statement := `alter table pg_temp.comment_hydration_due disable trigger comment_hydration_due`
			if remove {
				statement = `drop trigger comment_hydration_due on pg_temp.comment_hydration_due`
			}
			execNamed(t, tx, "damage only the session-local drain", statement)
			_, err := tx.Exec(testwait.Context(t), frozenCommentListMark, issue.Key, nil, comment.ID)
			if !store.ReadSQLState(err).Is("55000") {
				t.Fatalf("mark with damaged drain returned %v, want55000", err)
			}
			if err := tx.Commit(testwait.Context(t)); err == nil {
				t.Fatal("damaged drain transaction committed")
			}
			if after, mark := markReading(t, db.Pool, issue.Key, comment.ID); after != before || mark != beforeMark {
				t.Fatal("aborted damaged drain published a mark")
			}
		})
	}
}

func TestAnEarlyDeferredEventAndLaterScopeEventNeverReverseOwnersAfterFirstRaise(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(map[bool]string{false: "event-and-scope first", true: "reverse-owner first"}[reverse], func(t *testing.T) {
			t.Parallel()
			_, handler, db, served := browserDocumentServer(t)
			one := createInteractionIssue(t, handler, "MARKLATE", "First owner", "One spec.\n")
			two := createInteractionIssue(t, handler, "MARKLATB", "Second owner", "Two spec.\n")
			notes := uploadDocument(t, handler, "/api/v1/issues/"+one.Key, "notes.md", "Notes.\n").Artifact
			root := createThreadComment(t, handler, one.Key, map[string]any{"body": "The source."}, "alice")
			other := createThreadComment(t, handler, two.Key, map[string]any{"body": "The other owner."}, "bob")
			crossID := uuid.NewString()
			execNamed(t, db.Pool, "historical cross-owner reply", `insert into comments(id,issue_key,author,body,reply_to) values($1,$2,'{"kind":"user","id":"alice"}','Cross owner.',$3)`, crossID, two.Key, root.ID)
			targetOne, targetTwo := commentListOf(one.Key), commentListOf(two.Key)
			etagOne := commentListValidator(t, handler, targetOne, "GET "+targetOne)
			etagTwo := commentListValidator(t, handler, targetTwo, "GET "+targetTwo)
			wmOneBefore, markRootBefore := markReading(t, db.Pool, one.Key, root.ID)
			wmTwoBefore, markCrossBefore := markReading(t, db.Pool, two.Key, crossID)
			_, markOtherBefore := markReading(t, db.Pool, two.Key, other.ID)
			eventAndScope := func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify)
					select $1, coalesce(max(seq), 0) + 1, 'comment.resolved', '{"kind":"session","id":"ses-early-deferred"}', '{}'::jsonb, false from events where issue_key = $1`, one.Key); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into asks (issue_key, author, question) values ($1, '{"kind":"session","id":"ses-early-deferred"}', 'Mixed ask beside comment?')`, one.Key); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, frozenCommentListMark, one.Key, nil, root.ID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `update comments set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, root.ID, notes.ID)
				return err
			}
			reverseMarks := func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, frozenCommentListMark, one.Key, nil, root.ID); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, frozenCommentListMark, two.Key, nil, other.ID)
				return err
			}
			first, second := eventAndScope, reverseMarks
			if reverse {
				first, second = reverseMarks, eventAndScope
			}
			holder := holdKeptRow(t, db, two.Key+"'s watermark (lowest owner)", `select 1 from comment_watermarks where issue_key = $1 for update`, two.Key)
			if deadlocks := commitInOppositeOrders(t, db, holder, 0, first, second, nil); deadlocks != 0 {
				t.Fatalf("early deferred event + ask + later scope write deadlocked %d times", deadlocks)
			}
			var crossDoc string
			if err := db.Pool.QueryRow(testwait.Context(t), `select document_id::text from comment_scope_facts where comment_id=$1`, crossID).Scan(&crossDoc); err != nil || crossDoc != notes.ID {
				t.Fatalf("cross-owner reply fact = %q, %v; want %s", crossDoc, err, notes.ID)
			}
			requirePagedCommentHydrationLive(t, served, issueOwner(one.Key), "early event + ask + later scope on owner one")
			requirePagedCommentHydrationLive(t, served, issueOwner(two.Key), "early event + ask + later scope on owner two")
			wmOneAfter, markRootAfter := markReading(t, db.Pool, one.Key, root.ID)
			wmTwoAfter, markCrossAfter := markReading(t, db.Pool, two.Key, crossID)
			_, markOtherAfter := markReading(t, db.Pool, two.Key, other.ID)
			if wmOneAfter <= wmOneBefore || markRootAfter <= markRootBefore || wmTwoAfter <= wmTwoBefore || markCrossAfter <= markCrossBefore || markOtherAfter <= markOtherBefore {
				t.Fatalf("marks did not advance: one (%d,%d)->(%d,%d), two (%d,%d,%d)->(%d,%d,%d)",
					wmOneBefore, markRootBefore, wmOneAfter, markRootAfter, wmTwoBefore, markCrossBefore, markOtherBefore, wmTwoAfter, markCrossAfter, markOtherAfter)
			}
			requireMovedValidator(t, handler, targetOne, etagOne, "early deferred event + later scope on one")
			requireMovedValidator(t, handler, targetTwo, etagTwo, "early deferred event + later scope on two")
			wantStatus(t, "read final cold list", dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+two.Key+"/comments?limit=1&offset=1", nil, "alice"), http.StatusOK)
		})
	}
}

func commentHydrationRaceIDs(t *testing.T, db *store.Store, count int, excluded ...string) []string {
	t.Helper()
	var ids []string
	if err := db.Pool.QueryRow(testwait.Context(t), `
		with candidates as (
			select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid as id
			from generate_series(1, 2048) n
		), striped as (
			select id, (hashtextextended('comment/' || id::text, 0) & 255)::integer as stripe from candidates
		), distinct_stripes as (
			select distinct on (stripe) id, stripe from striped
			where stripe <> all(array(select (hashtextextended(named.identity, 0) & 255)::integer from unnest($2::text[]) named(identity)))
			order by stripe, id
		)
		select array(select id::text from distinct_stripes order by stripe limit $1)`, count, excluded).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if len(ids) != count {
		t.Fatalf("found %d distinct comment guard stripes, want %d", len(ids), count)
	}
	return ids
}

func waitForCommentHydrationGuard(t *testing.T, holder, waiter pgx.Tx, identity string, call func(context.Context) error) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	answered := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		answered <- call(ctx)
	}()
	testcleanup.Add(t, func() {
		_ = holder.Rollback(context.Background())
		cancel()
		testwait.Receive(t, "the waiting comment hydration call to return before its transaction ends", returned)
	})
	pid := waiter.Conn().PgConn().PID()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("comment hydration returned %v without waiting for %s", answer, identity)
	}
	var advisory bool
	if err := holder.QueryRow(ctx, `select exists (
		select 1 from pg_locks
		where pid = $1 and not granted and locktype = 'advisory' and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())
			and classid = hashtext('dispatch-comment-hydration')::oid
			and objid = ((hashtextextended($2::text, 0) & 255)::integer)::oid
			and pg_backend_pid() = any(pg_blocking_pids(pid))
	)`, pid, identity).Scan(&advisory); err != nil {
		t.Fatal(err)
	}
	if !advisory {
		waits, err := storetest.LockWaitsOf(ctx, holder, pid)
		t.Fatalf("comment hydration waits for %s (%v), not the advisory guard of %s", waits, err, identity)
	}
	return answered
}

func requireCommentHydrationScope(t *testing.T, q store.Queryer, id, document, author string, dependencies ...string) {
	t.Helper()
	var actualDocument string
	var ordinary, sameAuthor bool
	var actualDependencies []string
	if err := q.QueryRow(testwait.Context(t), `select coalesce(document_id::text, ''),
		coalesce(author_key, 'null'::jsonb) = $2::jsonb,
		not blocked and edited_at is null and deleted_at is null and deleted_by is null and status_projects = '{}'::text[],
		array(select dependency from comment_scope_dependencies where comment_id = $1::uuid order by dependency)
		from comment_scope_facts where comment_id = $1::uuid`, id, author).Scan(
		&actualDocument, &sameAuthor, &ordinary, &actualDependencies); err != nil {
		t.Fatal(err)
	}
	slices.Sort(dependencies)
	if actualDocument != document || !sameAuthor || !ordinary || !slices.Equal(actualDependencies, dependencies) {
		t.Fatalf("comment %s: document=%s, author matches %s=%t, ordinary fields=%t, dependencies=%q; want document=%s, dependencies=%q",
			id, actualDocument, author, sameAuthor, ordinary, actualDependencies, document, dependencies)
	}
}

func requireCommentHydrationRowsMatchWalk(t *testing.T, q store.Queryer, match bool) {
	t.Helper()
	var facts, dependencies []string
	if err := q.QueryRow(testwait.Context(t), `
		with walked as materialized (
			select distinct on (w.start_id) w.* from comment_scope_walk(array(select id from comments)) w
			order by w.start_id, w.depth desc
		), live_facts as (
			select c.id as comment_id, w.document_id, w.author_key, w.blocked, c.edited_at, c.deleted_at, c.deleted_by,
				case when c.author->>'kind' = 'system' and c.author->>'id' = 'parent-status-rule'
					then comment_scope_status_projects(c.body) else '{}'::text[] end as status_projects
			from comments c join walked w on w.start_id = c.id
		), live_dependencies as (
			select distinct w.start_id as comment_id, d.dependency from walked w
			cross join lateral unnest(w.dependencies || comment_hydration_quote_dependencies(w.start_id)) d(dependency)
		), fact_differences as (
			(select * from live_facts except select * from comment_scope_facts)
			union all
			(select * from comment_scope_facts except select * from live_facts)
		), dependency_differences as (
			(select * from live_dependencies except select * from comment_scope_dependencies)
			union all
			(select * from comment_scope_dependencies except select * from live_dependencies)
		)
		select array(select row_to_json(f)::text from fact_differences f),
			array(select row_to_json(d)::text from dependency_differences d)`).Scan(&facts, &dependencies); err != nil {
		t.Fatal(err)
	}
	if (len(facts) == 0) != match || (len(dependencies) == 0) != match {
		t.Fatalf("stored rows match the live walk: facts=%t, dependencies=%t, want both=%t\nfact differences: %q\ndependency differences: %q",
			len(facts) == 0, len(dependencies) == 0, match, facts, dependencies)
	}
}

func TestCommentHydrationRediscoversMovedRootAndNewReplyAfterAdvisoryWaitInBothOrders(t *testing.T) {
	t.Parallel()
	for _, moveFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "move-first", false: "reply-first"}[moveFirst], func(t *testing.T) {
			t.Parallel()
			_, handler, db, served := browserDocumentServer(t)
			issue := createInteractionIssue(t, handler, "GUARDGROW", "A root gains an ancestor", "The spec.\n")
			notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "The new root's document.\n").Artifact
			ids := commentHydrationRaceIDs(t, db, 3, "spec/"+issue.Key, "artifact/"+issue.PrimaryArtifactID, "artifact/"+notes.ID)
			root, ancestor, child := ids[0], ids[1], ids[2]
			execNamed(t, db.Pool, "seed two separate roots", `insert into comments(id, issue_key, author, body, anchor) values
				($1, $3, '{"kind":"user","id":"alice"}', 'R.', null),
				($2, $3, '{"kind":"user","id":"alice"}', 'G.', jsonb_build_object('artifact_id', $4::text))`,
				root, ancestor, issue.Key, notes.ID)
			move := func(tx pgx.Tx) {
				execNamed(t, tx, "move R below G", `update comments set reply_to = $2 where id = $1`, root, ancestor)
			}
			reply := func(tx pgx.Tx) {
				execNamed(t, tx, "insert a reply below R", `insert into comments(id, issue_key, author, body, reply_to)
					values($1, $2, '{"kind":"user","id":"alice"}', 'The new reply.', $3)`, child, issue.Key, root)
			}
			first, second := beginRowTx(t, db), beginRowTx(t, db)
			if moveFirst {
				move(first)
				immediately(t, first)
				reply(second)
			} else {
				reply(first)
				immediately(t, first)
				move(second)
			}
			answered := waitForCommentHydrationGuard(t, first, second, "comment/"+root, func(ctx context.Context) error {
				_, err := second.Exec(ctx, `set constraints all immediate`)
				return err
			})
			commitTx(t, first, "the already-settled first root/reply writer")
			if err := testwait.Receive(t, "the root/reply settlement after its advisory wait", answered); err != nil {
				t.Fatal(err)
			}
			var parent string
			var discoveredAncestor, discoveredChild bool
			if err := second.QueryRow(testwait.Context(t), `select reply_to::text,
				exists(select 1 from pg_temp.comment_hydration_identities where identity = 'comment/' || $2::text),
				exists(select 1 from pg_temp.comment_hydration_affected where id = $3::uuid)
				from comments where id = $1::uuid`, root, ancestor, child).Scan(
				&parent, &discoveredAncestor, &discoveredChild); err != nil {
				t.Fatal(err)
			}
			if parent != ancestor || !discoveredAncestor || !discoveredChild {
				t.Fatalf("fresh discovery: R parent=%s, G guarded=%t, child affected=%t; want parent=%s and both true",
					parent, discoveredAncestor, discoveredChild, ancestor)
			}
			requireCommentHydrationScope(t, second, ancestor, notes.ID, "null", "comment/"+ancestor)
			requireCommentHydrationScope(t, second, root, notes.ID, "null", "comment/"+root, "comment/"+ancestor)
			requireCommentHydrationScope(t, second, child, notes.ID, "null", "comment/"+child, "comment/"+root, "comment/"+ancestor)
			requireCommentHydrationRowsMatchWalk(t, second, true)
			commitTx(t, second, "the root/reply writer that rediscovered after waiting")
			requireCommentHydrationRowsMatchWalk(t, db.Pool, true)
			requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), "overlapping root move and reply")
		})
	}
}

func TestCommentHydrationRediscoversAnAskDependentPublishedDuringAdvisoryWait(t *testing.T) {
	t.Parallel()
	for _, firstDiscoveryOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "rediscover", true: "first-discovery-only-control"}[firstDiscoveryOnly], func(t *testing.T) {
			t.Parallel()
			_, handler, db, served := browserDocumentServer(t)
			issue := createInteractionIssue(t, handler, "ASKGROW", "An ask gains a dependent", "The old document.\n")
			notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "The new document.\n").Artifact
			ask := uuid.NewString()
			child := commentHydrationRaceIDs(t, db, 1, "ask/"+ask, "spec/"+issue.Key, "artifact/"+notes.ID)[0]
			execNamed(t, db.Pool, "seed an unanchored ask", `insert into asks(id, issue_key, author, question)
				values($1, $2, '{"kind":"user","id":"alice"}', 'Which document?')`, ask, issue.Key)
			if firstDiscoveryOnly {
				execNamed(t, db.Pool, "accept the first discovery only in this isolated database", `
					do $$
					declare
						definition text;
					begin
						select replace(pg_get_functiondef('public.comment_hydration_acquire(boolean)'::regprocedure),
							'perform public.comment_hydration_discover(exclusive_facts);',
							'if cardinality(held_stripes) = 0 then perform public.comment_hydration_discover(exclusive_facts); end if;')
							into definition;
						execute definition;
					end $$`)
			}
			publisher, anchorWriter := beginRowTx(t, db), beginRowTx(t, db)
			execNamed(t, publisher, "publish Y on K without committing", `insert into comments(id, issue_key, author, body, ask_id)
				values($1, $2, '{"kind":"user","id":"alice"}', 'Y on K.', $3)`, child, issue.Key, ask)
			immediately(t, publisher)
			requireCommentHydrationScope(t, publisher, child, issue.PrimaryArtifactID, "null", "comment/"+child, "ask/"+ask, "spec/"+issue.Key)
			execNamed(t, anchorWriter, "anchor K while Y remains unpublished", `update asks
				set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, ask, notes.ID)
			answered := waitForCommentHydrationGuard(t, publisher, anchorWriter, "ask/"+ask, func(ctx context.Context) error {
				_, err := anchorWriter.Exec(ctx, `set constraints all immediate`)
				return err
			})
			commitTx(t, publisher, "Y, whose dependency was invisible to the anchor writer's first discovery")
			if err := testwait.Receive(t, "the ask anchor settlement after Y commits", answered); err != nil {
				t.Fatal(err)
			}
			var discovered bool
			if err := anchorWriter.QueryRow(testwait.Context(t), `select exists(
				select 1 from pg_temp.comment_hydration_affected where id = $1::uuid)`, child).Scan(&discovered); err != nil {
				t.Fatal(err)
			}
			if discovered == firstDiscoveryOnly {
				t.Fatalf("Y affected after the advisory wait=%t, first-discovery-only control=%t", discovered, firstDiscoveryOnly)
			}
			commitTx(t, anchorWriter, "the ask anchor writer")
			var liveDocument string
			var liveDependencies []string
			if err := db.Pool.QueryRow(testwait.Context(t), `select document_id::text, dependencies
				from comment_scope_walk(array[$1::uuid]) order by depth desc limit 1`, child).Scan(&liveDocument, &liveDependencies); err != nil {
				t.Fatal(err)
			}
			wantDependencies := []string{"ask/" + ask, "comment/" + child}
			slices.Sort(liveDependencies)
			if liveDocument != notes.ID || !slices.Equal(liveDependencies, wantDependencies) {
				t.Fatalf("fresh Y scope=%s %q, want document=%s dependencies=%q", liveDocument, liveDependencies, notes.ID, wantDependencies)
			}
			if firstDiscoveryOnly {
				requireCommentHydrationScope(t, db.Pool, child, issue.PrimaryArtifactID, "null", "comment/"+child, "ask/"+ask, "spec/"+issue.Key)
			} else {
				requireCommentHydrationScope(t, db.Pool, child, notes.ID, "null", "comment/"+child, "ask/"+ask)
				requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), "an ask dependent published during the guard wait")
			}
			requireCommentHydrationRowsMatchWalk(t, db.Pool, !firstDiscoveryOnly)
		})
	}
}

func TestCommentHydrationIntermediateAncestorChangesOverlapDescendantSettlementInBothOrders(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"anchor", "visibility"} {
		for _, ancestorFirst := range []bool{true, false} {
			t.Run(change+"/"+map[bool]string{true: "ancestor-first", false: "descendant-first"}[ancestorFirst], func(t *testing.T) {
				t.Parallel()
				_, handler, db, served := browserDocumentServer(t)
				issue := createInteractionIssue(t, handler, "MIDRACE", "An intermediate ancestor changes", "The root's spec.\n")
				notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "M's document.\n").Artifact
				ids := commentHydrationRaceIDs(t, db, 3, "spec/"+issue.Key, "artifact/"+issue.PrimaryArtifactID, "artifact/"+notes.ID)
				root, middle, child := ids[0], ids[1], ids[2]
				execNamed(t, db.Pool, "seed R and its distinct child M", `insert into comments(id, issue_key, author, body, reply_to) values
					($1, $3, '{"kind":"user","id":"alice"}', 'R.', null),
					($2, $3, '{"kind":"user","id":"alice"}', 'M.', $1)`, root, middle, issue.Key)
				execNamed(t, db.Pool, "seed M's project visibility", `insert into graph_nodes(kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values('comment', $1, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, middle)
				ancestorWrite := func(tx pgx.Tx) {
					if change == "anchor" {
						execNamed(t, tx, "anchor M, not R", `update comments set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, middle, notes.ID)
					} else {
						execNamed(t, tx, "reserve M, not R", `update graph_nodes set visibility = 'author' where kind = 'comment' and id = $1`, middle)
					}
				}
				descendantWrite := func(tx pgx.Tx) {
					execNamed(t, tx, "insert a descendant below M", `insert into comments(id, issue_key, author, body, reply_to)
						values($1, $2, '{"kind":"user","id":"bob"}', 'Below M.', $3)`, child, issue.Key, middle)
				}
				first, second := beginRowTx(t, db), beginRowTx(t, db)
				if ancestorFirst {
					ancestorWrite(first)
					immediately(t, first)
					descendantWrite(second)
				} else {
					descendantWrite(first)
					immediately(t, first)
					ancestorWrite(second)
				}
				answered := waitForCommentHydrationGuard(t, first, second, "comment/"+middle, func(ctx context.Context) error {
					_, err := second.Exec(ctx, `set constraints all immediate`)
					return err
				})
				commitTx(t, first, "the settled first intermediate/descendant writer")
				if err := testwait.Receive(t, "the intermediate/descendant settlement after its guard wait", answered); err != nil {
					t.Fatal(err)
				}
				commitTx(t, second, "the second intermediate/descendant writer")
				requireCommentHydrationScope(t, db.Pool, root, issue.PrimaryArtifactID, "null", "comment/"+root, "spec/"+issue.Key)
				if change == "anchor" {
					requireCommentHydrationScope(t, db.Pool, middle, notes.ID, "null", "comment/"+middle)
					requireCommentHydrationScope(t, db.Pool, child, notes.ID, "null", "comment/"+child, "comment/"+middle)
				} else {
					const alice = `{"kind":"person","id":"alice"}`
					requireCommentHydrationScope(t, db.Pool, middle, issue.PrimaryArtifactID, alice, "comment/"+middle, "comment/"+root, "spec/"+issue.Key)
					requireCommentHydrationScope(t, db.Pool, child, issue.PrimaryArtifactID, alice, "comment/"+child, "comment/"+middle, "comment/"+root, "spec/"+issue.Key)
				}
				requireCommentHydrationRowsMatchWalk(t, db.Pool, true)
				requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), "overlapping intermediate "+change+" and descendant insertion")
			})
		}
	}
}

func TestNonemptyCommentScopeFillAndRelatedAncestorWriterWaitOnAdvisoryGuardsInBothOrders(t *testing.T) {
	t.Parallel()
	for _, fillFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "fill-first", false: "writer-first"}[fillFirst], func(t *testing.T) {
			t.Parallel()
			_, handler, db, served := browserDocumentServer(t)
			issue := createInteractionIssue(t, handler, "FILLRACE", "A nonempty scope fill overlaps a writer", "The old spec.\n")
			notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "The new document.\n").Artifact
			ids := commentHydrationRaceIDs(t, db, 2, "spec/"+issue.Key, "artifact/"+issue.PrimaryArtifactID, "artifact/"+notes.ID)
			slices.Sort(ids)
			child, middle := ids[0], ids[1]
			execNamed(t, db.Pool, "seed a child that sorts before its ancestor", `insert into comments(id, issue_key, author, body, reply_to) values
				($2, $3, '{"kind":"user","id":"alice"}', 'M outside the first batch.', null),
				($1, $3, '{"kind":"user","id":"bob"}', 'C in the first batch.', $2)`, child, middle, issue.Key)
			execAll(t, db.Pool, "owe a fresh scope fact fill", `delete from comment_scope_facts`, `delete from comment_scope_dependencies`,
				`delete from comment_scope_facts_fill`, `insert into comment_scope_facts_fill default values`)
			fill := func(ctx context.Context, tx pgx.Tx) error {
				var taken int
				if err := tx.QueryRow(ctx, `select comment_scope_facts_fill_batch(1)`).Scan(&taken); err != nil {
					return err
				}
				if taken != 1 {
					return fmt.Errorf("first nonempty scope fill took %d comments, want 1", taken)
				}
				var cursor string
				if err := tx.QueryRow(ctx, `select id::text from comment_scope_facts_fill`).Scan(&cursor); err != nil {
					return err
				}
				if cursor != child {
					return fmt.Errorf("first scope fill cursor=%s, want child %s, not ancestor %s", cursor, child, middle)
				}
				return nil
			}
			first, second := beginRowTx(t, db), beginRowTx(t, db)
			var answered <-chan error
			if fillFirst {
				if err := fill(testwait.Context(t), first); err != nil {
					t.Fatal(err)
				}
				immediately(t, first)
				execNamed(t, second, "change only the ancestor outside the fill batch", `update comments
					set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, middle, notes.ID)
				answered = waitForCommentHydrationGuard(t, first, second, "comment/"+middle, func(ctx context.Context) error {
					_, err := second.Exec(ctx, `set constraints all immediate`)
					return err
				})
			} else {
				execNamed(t, first, "change only the ancestor outside the fill batch", `update comments
					set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, middle, notes.ID)
				immediately(t, first)
				answered = waitForCommentHydrationGuard(t, first, second, "comment/"+middle, func(ctx context.Context) error {
					return fill(ctx, second)
				})
			}
			commitTx(t, first, "the first settled scope fill/ancestor writer")
			if err := testwait.Receive(t, "the nonempty scope fill/ancestor writer after its advisory wait", answered); err != nil {
				t.Fatal(err)
			}
			commitTx(t, second, "the second scope fill/ancestor writer")
			requireCommentHydrationScope(t, db.Pool, middle, notes.ID, "null", "comment/"+middle)
			requireCommentHydrationScope(t, db.Pool, child, notes.ID, "null", "comment/"+child, "comment/"+middle)
			requireCommentHydrationRowsMatchWalk(t, db.Pool, true)
			var taken int
			var cursor string
			if err := db.Pool.QueryRow(testwait.Context(t), `select comment_scope_facts_fill_batch(1)`).Scan(&taken); err != nil || taken != 1 {
				t.Fatalf("remaining ancestor fill batch=%d, %v, want 1, nil", taken, err)
			}
			if err := db.Pool.QueryRow(testwait.Context(t), `select id::text from comment_scope_facts_fill`).Scan(&cursor); err != nil || cursor != middle {
				t.Fatalf("remaining fill cursor=%s, %v, want ancestor %s", cursor, err, middle)
			}
			if err := db.Pool.QueryRow(testwait.Context(t), `select comment_scope_facts_fill_batch(1)`).Scan(&taken); err != nil || taken != 0 {
				t.Fatalf("completed scope fill=%d, %v, want 0, nil", taken, err)
			}
			var owed bool
			if err := db.Pool.QueryRow(testwait.Context(t), `select exists(select 1 from comment_scope_facts_fill)`).Scan(&owed); err != nil || owed {
				t.Fatalf("scope fill remains owed=%t, %v", owed, err)
			}
			requireCommentHydrationRowsMatchWalk(t, db.Pool, true)
			requirePagedCommentHydrationLive(t, served, issueOwner(issue.Key), "nonempty scope fill overlapping an outside-batch ancestor writer")
		})
	}
}
