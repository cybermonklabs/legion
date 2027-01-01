//go:build multiprocess && testhooks

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func (r workerAloneRig) forRow(t *testing.T, wait time.Duration) workerAloneRig {
	r.t = t
	r.ctx, r.cancel = context.WithTimeout(testwait.Context(t), wait+30*time.Second)
	return r
}

func (r *workerAloneRig) waitFor(what string, holds func() bool) {
	r.t.Helper()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if holds() {
			return
		}
		select {
		case <-r.ctx.Done():
			r.t.Fatalf("waiting for %s: %v", what, r.ctx.Err())
		case <-r.p.Exited:
			r.t.Fatalf("worker exited while waiting for %s: %v", what, r.p.Cmd.ProcessState)
		case <-tick.C:
		}
	}
}

func (r *workerAloneRig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Pool.Exec(r.ctx, query, args...); err != nil {
		r.t.Fatalf("seed worker input: %v\n%s", err, query)
	}
}

func (r *workerAloneRig) scan(query string, args []any, dest ...any) {
	r.t.Helper()
	if err := r.db.Pool.QueryRow(r.ctx, query, args...).Scan(dest...); err != nil {
		r.t.Fatalf("read worker fixture or result: %v\n%s", err, query)
	}
}

func (r *workerAloneRig) sqlBool(query string, args ...any) bool {
	r.t.Helper()
	var held bool
	r.scan(query, args, &held)
	return held
}

func (r *workerAloneRig) waitSQL(query string, args ...any) {
	r.t.Helper()
	r.waitFor(query, func() bool { return r.sqlBool(query, args...) })
}

func workerAloneSQL(query string) func(*workerAloneRig) {
	return func(r *workerAloneRig) { r.waitSQL(query) }
}

const workerAloneActor = `'{"kind":"user","id":"alice"}'`

func (r *workerAloneRig) seedIssues() {
	textversionstest.SeedIssue(r.t, r.db)
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		textversionstest.InsertIssue(r.t, tx, 2, "Uncounted tasks", "- [x] a\n- [ ] b")
		textversionstest.InsertIssue(r.t, tx, 3, "Open ask to withdraw")
	})
	r.exec(`insert into comments (issue_key, author, body) values ('ACME-1', ` + workerAloneActor + `, 'Term statistics input zqxpl.')`)
}

func (r *workerAloneRig) seedKeywordFill() {
	writeKeywordFillComments(r.t, r.db, 2)
}

func (r *workerAloneRig) seedLegacyReview() {
	r.t.Helper()
	tx, err := r.db.Pool.Begin(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(r.ctx) }()
	if _, err := tx.Exec(r.ctx, `
		with document as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('ACME-1', 'ACME', 'legacy-review', 'legacy-review.md', 'doc', false, `+workerAloneActor+`)
			returning id
		)
		insert into artifact_versions (artifact_id, number, markdown) select id, 1, 'The reviewed document.' from document`); err != nil {
		r.t.Fatalf("seed the reviewed document: %v", err)
	}
	if _, err := tx.Exec(r.ctx, `alter table artifact_reviews disable trigger artifact_reviews_content_sha256_insert`); err != nil {
		r.t.Fatal(err)
	}
	if _, err := tx.Exec(r.ctx, `
		insert into artifact_reviews (artifact_id, version, state, actor)
		select id, 1, 'approved', `+workerAloneActor+` from artifacts where slug = 'legacy-review'`); err != nil {
		r.t.Fatalf("seed the legacy review: %v", err)
	}
	if _, err := tx.Exec(r.ctx, `
		set constraints all immediate;
		alter table artifact_reviews enable trigger artifact_reviews_content_sha256_insert`); err != nil {
		r.t.Fatal(err)
	}
	if err := tx.Commit(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

func (r *workerAloneRig) checkTableSizes() {
	r.waitFor("/metrics to serve the size of a table and of an index", func() bool {
		served := scrapeSizes(r.t, r.ctx, r.p)
		return served.tables["issues"] > 0 && len(served.indexes) > 0
	})
}

func (r *workerAloneRig) seedSearchCounts() {
	owesBM25Counts(r.t, r.db)
	listSearchWordCounts(r.t, r.db, "ACME")
}

func (r *workerAloneRig) seedRetiredIndexes() {
	for _, statement := range store.RetiredIndexRebuildsForTest() {
		r.exec(statement)
	}
}

func (r *workerAloneRig) seedSearchSegments() {
	r.exec(`alter index search_items_bm25_message set (compaction = 'manual')`)
	for n := range 9 {
		r.exec(`insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('message', $1, now(), 'message', $1, 'a segment', to_tsvector('english', 'a segment'))`, fmt.Sprintf("segment-%d", n))
		r.exec(`select bm25_spill_index('search_items_bm25_message')`)
	}
	if !r.sqlBool(`select (bm25_level_counts('search_items_bm25_message'))[1] = 9`) {
		r.t.Fatal("nine spills left another number of segments than nine")
	}
	r.exec(`alter index search_items_bm25_message reset (compaction)`)
}

func (r *workerAloneRig) seedOwedIndex() {
	r.exec(`drop index issue_task_progress_rules_rule`)
}

func (r *workerAloneRig) seedKeyFill() {
	r.exec(`update key_fill_control set duty = 1, paused = false`)
}

func (r *workerAloneRig) seedSessionTuples() {
	r.exec(`insert into key_fills (table_name, started_at, done_at) values ('graph_tuples', now(), now())`)
	r.exec(`insert into session_tuple_marks (session_id) values ('alone-session')`)
}

func (r *workerAloneRig) seedMeaningVectorsFill() {
	r.exec(`update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`)
}

func (r *workerAloneRig) seedAnchorArtifactSpellingFill() {
	r.exec(`update anchor_artifact_spelling_fill set done = false, started_at = null`)
}

func (r *workerAloneRig) seedCheckStates() {
	r.exec(`insert into check_states_owed (issue_key) values ('ACME-2')`)
}

func (r *workerAloneRig) checkHNSWFreeze() {
	r.waitFor("the worker's leased HNSW freeze pass", func() bool { return countLease(r.p, leaseRan, hnswfreeze.Lease) > 0 })
}

func (r *workerAloneRig) seedLiveSearch() {
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		textversionstest.InsertIssue(r.t, tx, 4, "Live search queue issue")
		if _, err := tx.Exec(r.ctx, `insert into comments (issue_key, author, body)
			values ('ACME-4', `+workerAloneActor+`, 'Live search queue comment.')`); err != nil {
			r.t.Fatal(err)
		}
	})
}

func (r *workerAloneRig) checkLiveSearch() {
	r.waitSQL(`select exists (select from search_items where kind = 'issue' and id = 'ACME-4')
		and exists (select from search_items s join comments c on s.kind = 'comment' and s.id = c.id::text
			where c.issue_key = 'ACME-4' and c.body = 'Live search queue comment.')`)
}

func (r *workerAloneRig) seedFileText() {
	var id string
	r.scan(`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ACME-1', 'ACME', 'alone.txt', 'alone.txt', 'file', `+workerAloneActor+`) returning id::text`, nil, &id)
	r.exec(`insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 1, $2::bytea, 'text/plain', length($2::bytea), encode(sha256($2::bytea), 'hex'), '[]')`, id, []byte("A file the worker reads."))
}

func (r *workerAloneRig) seedDocument(slug, markdown string) string {
	r.t.Helper()
	var id string
	r.scan(`insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ACME-1', 'ACME', $1, $1 || '.md', 'doc', `+workerAloneActor+`) returning id::text`, []any{slug}, &id)
	r.exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[]')`, id, markdown)
	return id
}

func (r *workerAloneRig) seedUpdates(id string, texts ...string) int64 {
	r.t.Helper()
	var head int64
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		ctx := poolguard.WithTransactionTracking(testwait.Context(r.t))
		head = appendDocUpdates(r.t, ctx, r.db, tx, id, texts...)
	})
	return head
}

func (r *workerAloneRig) seedSettlement() {
	r.settlement = r.seedDocument("settlement", "Before settlement.")
	r.seedUpdates(r.settlement, "Owed settlement.")
	r.exec(`update doc_settlements_pending set marked_at = now() - interval '2 minutes' where artifact_id = $1`, r.settlement)
}

func (r *workerAloneRig) checkSettlement() {
	r.waitFor("the worker's resumed document settlements line", func() bool {
		return r.p.loggedLine(logLine("dispatch: resumed owed document settlements"))
	})
	r.waitSQL(`select not exists (select from doc_settlements_pending where artifact_id = $1)
		and exists (select from artifact_versions where artifact_id = $1 and markdown like '%Owed settlement.%')`, r.settlement)
}

func (r *workerAloneRig) seedExcerpt() {
	const text = "# Worker excerpt\n\nSee dispatch://ACME-2 here.\n"
	r.excerpt = r.seedDocument("excerpt", text)
	r.seedUpdates(r.excerpt, text)
	r.exec(`delete from doc_settlements_pending where artifact_id = $1`, r.excerpt)
	r.exec(`insert into refs (from_kind, from_id, to_kind, to_id)
		values ('artifact', $1, 'issue', 'ACME-2')`, r.excerpt)
}

func (r *workerAloneRig) checkExcerpt() {
	r.waitSQL(`select exists (select from refs where from_kind = 'artifact' and from_id = $1
		and to_kind = 'issue' and to_id = 'ACME-2' and excerpt_version is not null)`, r.excerpt)
}

func (r *workerAloneRig) seedCompaction() {
	r.compaction = r.seedDocument("compact", "Before compaction.")
	r.compactionHead = r.seedUpdates(r.compaction, "Fold one.", "Fold two.", "Fold three.")
	r.exec(`update doc_updates set created_at = now() - interval '1 hour' where artifact_id = $1`, r.compaction)
	r.exec(`delete from doc_settlements_pending where artifact_id = $1`, r.compaction)
}

func (r *workerAloneRig) checkCompaction() {
	r.waitSQL(`select count(*) = 1 and coalesce(max(version) = $2, false) from doc_updates where artifact_id = $1`, r.compaction, r.compactionHead)
}

func (r *workerAloneRig) seedVersionPass() {
	id := r.seedDocument("version-pass", "The older version.")
	r.exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'The newest version.', '[]')`, id)
}

func (r *workerAloneRig) seedEditNotice() {
	r.editNotice = r.seedDocument("notice", "Before the human edit.")
	r.exec(`insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, 'After the human edit.', '[]')`, r.editNotice)
	r.exec(`insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
		values ($1, 1, 2, '["alice"]', `+workerAloneActor+`, now() - interval '1 second')`, r.editNotice)
}

func (r *workerAloneRig) checkEditNotice() {
	r.waitSQL(`select not exists (select from document_edit_notices where artifact_id = $1) and
		exists (select from events where issue_key = 'ACME-1' and type = 'artifact.human_edited'
			and payload->>'artifact_id' = $1::text)`, r.editNotice)
}

func (r *workerAloneRig) seedBlockIndex() {
	r.blockIndex = r.seedDocument("block-index", "# An unindexed block")
	r.exec(`insert into document_block_versions (artifact_id) values ($1)
		on conflict (artifact_id) do update set version = null, store_owed_at = now()`, r.blockIndex)
}

func (r *workerAloneRig) checkBlockIndex() {
	r.waitSQL(`select exists (select from document_block_versions
		where artifact_id = $1 and version = 1 and store_owed_at is null)`, r.blockIndex)
}

func (r *workerAloneRig) seedDecisionStep() {
	const spec = "# Spec\n\nThe corpus is written once.\n"
	const block = ":::ask{#q-alone urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n"
	const decisions = "# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database.\n"
	var issue textversionstest.WrittenIssue
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(r.t, tx, 8, "Decisions to convert", spec+"\n"+block, spec)
	})
	var document string
	r.scan(`insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
		values ('ACME-8', 'ACME', 'decisions-md', 'decisions.md', 'doc', 'decisions', `+workerAloneActor+`)
		returning id::text`, nil, &document)
	r.exec(`insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[]')`, document, decisions)
	r.seedUpdates(issue.Artifact, spec)
	r.seedUpdates(document, decisions)
	r.exec(`delete from doc_settlements_pending where artifact_id in ($1, $2)`, issue.Artifact, document)
	var ask string
	r.scan(`insert into asks (issue_key, author, question, block_id, block_artifact_id, created_at)
		values ('ACME-8', `+workerAloneActor+`, 'Which build writes the corpus?', 'q-alone', $1, '2026-11-01T00:00:00Z')
		returning id::text`, []any{issue.Artifact}, &ask)
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		at, words := time.Date(2026, 11, 1, 1, 0, 0, 0, time.UTC), "The base release."
		answered := asks.Answered(model.AskAnswer{User: "alice", Selected: []string{}, Text: &words, At: at})
		answered.Who, answered.At = model.Actor{Kind: "user", ID: "alice"}, at
		if _, err := asks.SettleAtOnce(r.ctx, tx, ask, answered); err != nil {
			r.t.Fatalf("answer the ask that the step restores: %v", err)
		}
	})
	if !r.sqlBool(`select exists (select from graph_tuples where from_kind = 'ask' and from_id = $1
		and kind = 'answer_state' and to_id = 'answered' and asserted)`, ask) {
		r.t.Fatal("the node of the ask that the step restores holds no answer")
	}
}

func (r *workerAloneRig) checkDecisionStep() {
	r.waitSQL(`select exists (select from artifacts a join artifact_retirements r on r.artifact_id = a.id
			where a.issue_key = 'ACME-8' and a.slug = 'decisions-md')
		and exists (select from artifacts a join graph_tuples t on starts_with(t.from_id, a.ref_key || '#')
			where a.issue_key = 'ACME-8' and a.slug = 'decisions-md'
				and t.from_kind = 'block' and t.kind = 'moved_to' and t.asserted)
		and exists (select from artifacts spec join document_blocks d on d.artifact_id = spec.id
			where spec.issue_key = 'ACME-8' and spec.is_primary and d.type = 'decision')`)
	r.waitSQL(`select exists (select from artifacts spec join document_blocks d on d.artifact_id = spec.id
		where spec.issue_key = 'ACME-8' and spec.is_primary and d.type = 'ask' and d.block_id = 'q-alone')`)
}

func (r *workerAloneRig) seedRefsForms() {
	const text = "Read dispatch://ACME-2/plan for more."
	r.refsForms = r.seedDocument("refs-forms", text)
	r.seedUpdates(r.refsForms, text)
	r.exec(`delete from doc_settlements_pending where artifact_id = $1`, r.refsForms)
	r.exec(`insert into refs_forms_owed (kind, id) values ('artifact', $1)
		on conflict (kind, id) do update set enqueued_at = now()`, r.refsForms)
}

func (r *workerAloneRig) checkRefsForms() {
	r.waitSQL(`select not exists (select from refs_forms_owed where kind = 'artifact' and id = $1)`, r.refsForms)
}

func (r *workerAloneRig) seedKeptCount() {
	r.scan(`insert into asks (issue_key, author, question) values ('ACME-2', $1, 'Is this ask counted?')
		returning id::text`, []any{model.Actor{Kind: "session", ID: "worker-alone-asker"}}, &r.keptAsk)
}

func (r *workerAloneRig) checkKeptCount() {
	r.waitSQL(`select exists (select from backlink_counts where target_kind = 'ask' and target_id = $1)`, r.keptAsk)
}

func (r *workerAloneRig) seedAsk() {
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		issue := "ACME-3"
		asker := model.Actor{Kind: "session", ID: "worker-alone-asker"}
		const question = "What happened?"
		var id string
		if err := tx.QueryRow(r.ctx, `insert into asks (issue_key, author, question)
			values ($1, $2, $3) returning id::text`, issue, asker, question).Scan(&id); err != nil {
			r.t.Fatal(err)
		}
		if _, err := tx.Exec(r.ctx, `update issues set status = 'done', closed_at = now(), updated_at = now() where key = $1`, issue); err != nil {
			r.t.Fatal(err)
		}
		textversionstest.AppendEvents(r.t, tx, events.NewBroker(),
			model.Event{IssueKey: &issue, Type: "ask.opened", Actor: asker,
				Payload: model.NewAskEventPayload(model.Ask{ID: id, IssueKey: &issue, Author: asker,
					Kind: "question", Question: question, State: "open"}, model.ReferenceChanges{}, "")},
			model.Event{IssueKey: &issue, Type: "issue.closed", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.IssueEventPayload{Issue: model.Issue{Key: issue, Status: "done", Title: "Open ask to withdraw"}}})
	})
}

const (
	workerAloneTesterWaitIssue     = "ACME-40"
	workerAloneTesterWaitAttempt   = "4a0b5c7e-1d2f-4e3a-9b8c-7d6e5f4a3b20"
	workerAloneTesterWaitReceipt   = "4a0b5c7e-1d2f-4e3a-9b8c-7d6e5f4a3b21"
	workerAloneTesterWaitArchitect = "worker-alone-architect"
)

// seedTesterWait stores a tester report that has waited eleven minutes for its decision, under a
// task plan, with a proven architect: the tester wait notices owe that architect one notice.
func (r *workerAloneRig) seedTesterWait() {
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		textversionstest.InsertIssue(r.t, tx, 40, "Tester report waits for its checks")
	})
	const daemon = `'{"kind":"session","id":"legion-daemon:ACME"}'`
	r.exec(`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('plan', 'worker-alone-tester-wait', 'plan', 'project', 'live',
			jsonb_build_object('issue', $1::text, 'generation', 1, 'source', 'default', 'tasks', '[{"id":"test","role":"tester"}]'::jsonb),
			now(), `+daemon+`, 0)`, workerAloneTesterWaitIssue)
	r.exec(`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('plan', 'worker-alone-tester-wait', 'part_of', 'issue', $1, now(), `+daemon+`, 0, true)`, workerAloneTesterWaitIssue)
	r.exec(`insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, 'default/test', 'test')`, workerAloneTesterWaitIssue)
	r.exec(`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		values ($1, $2, 'default/test', 'test', gen_random_uuid(), 'ACME', 'worker-alone-tester-wait', 1, '{"id":"test","role":"tester"}')`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitAttempt)
	r.exec(`insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		values ($1, $2, 1, $2::uuid::text, 'task', 0, 1, 'worker-alone-tester', gen_random_uuid(),
			jsonb_build_object('workspace', 'worktree', 'place_key', 'test', 'repository', 'acme/widgets', 'revision', repeat('a', 40)))`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitAttempt)
	r.exec(`insert into workflow_run_reports (id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, received_at)
		values ($3, $1, $2, 1, 'Test recorded', '', repeat('a', 40), '{}', 'waiting', now() - interval '11 minutes')`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitAttempt, workerAloneTesterWaitReceipt)
	r.exec(`update workflow_task_slots set attempt = $2 where issue_key = $1 and task_key = 'default/test'`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitAttempt)
	r.exec(`insert into issue_role_session_holders (issue_key, role, session, daemon_proven) values ($1, 'architect', $2, true)`,
		workerAloneTesterWaitIssue, workerAloneTesterWaitArchitect)
}

func (r *workerAloneRig) checkTesterWait() {
	r.waitSQL(`select exists (select from delivery_intents where dedupe_id = 'task-tester-wait:' || $1)
		and exists (select from messages where issue_key = $2 and target = 'session:' || $3 and body like '%' || $1 || '%')`,
		workerAloneTesterWaitReceipt, workerAloneTesterWaitIssue, workerAloneTesterWaitArchitect)
}

func (r *workerAloneRig) seedMaintenance() {
	r.exec(`insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
		values ('alice', 'worker-alone-expired', 'digest', 'POST', '/api/v1/issues', now() - interval '2 days')`)
	r.exec(`insert into dpop_proofs values ('worker-alone-expired', 'https://dispatch.test/', now() - interval '1 hour')`)
}

func (r *workerAloneRig) seedRegistry() {
	r.exec(`with stale as (
			insert into server_processes (instance, commit, heartbeat_at, signing_keys, owner_lock_protocol)
			values (gen_random_uuid(), 'worker-alone-stale', now() - interval '11 minutes', '{stale}', $1)
			returning instance
		)
		insert into server_process_search_upkeep (instance) select instance from stale`, store.OwnerLockProtocol)
}

func (r *workerAloneRig) checkRegistry() {
	r.waitSQL(`select not exists (select from server_processes where commit = 'worker-alone-stale')`)
	r.waitFor("one pruned registry row", func() bool {
		return r.p.loggedLine(logLine("dispatch: pruned server processes gone without deregistering", "rows", "1"))
	})
}

func (r *workerAloneRig) seedResume() {
	var message string
	r.scan(`with message as (
		insert into messages (issue_key, author, body, target)
		values ('ACME-1', `+workerAloneActor+`, 'Owed to a session before the worker starts.', 'session:' || $1)
		returning id, author
	)
	insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
	select id, 1, 'steer', $1, 'pending', author from message returning message_id::text`,
		[]any{resumeSession.SessionID}, &message)
	backDatePendingAttempts(r.t, r.db)
	r.owed = messageDelivery("the worker's owed delivery", message+":steer")
	r.scan(`with comment as (
		insert into comments (issue_key, author, body)
		values ('ACME-1', `+workerAloneActor+`, 'A mention its comment no longer holds.')
		returning id
	)
	insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
	select id, 'session:' || $1, 1, 'steer', $1, 'pending', now() - interval '10 minutes', now() - interval '10 minutes'
	from comment returning comment_id::text`, []any{resumeSession.SessionID}, &r.unsendable)
}

func (r *workerAloneRig) checkResume() {
	r.waitSQL(`select exists (select from message_deliveries where message_id = $1 and attempt = 1 and state = 'sent')`,
		strings.TrimSuffix(r.owed.key, ":steer"))
	requireDeliveredOnce(r.t, &dispatchPair{database: r.db, a: r.p, b: r.p}, r.listener, 0, r.owed)
	r.waitSQL(`select exists (select from comment_deliveries where comment_id = $1::uuid and attempt = 1
		and state = 'failed' and error = 'not sent: the comment no longer mentions this target')`, r.unsendable)
	var receipts int
	r.scan(`select count(*) from events where type = 'comment.delivery' and payload->>'comment_id' = $1`,
		[]any{r.unsendable}, &receipts)
	if receipts != 1 {
		r.t.Errorf("the settled attempt of comment %s has %d receipts, want one", r.unsendable, receipts)
	}
}

func (r *workerAloneRig) seedCoverage() {
	r.activation = takeUpkeepLaneHold(r.t, r.db)
	for _, stmt := range []string{
		`delete from search_coverage_counts`,
		`select embeddings_enqueue_window('document_block', 'document_block/alone#b1', 'A window for the coverage census.', array['b1'])`,
		`insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
			values ('ACME', 'acme/coverage', 'main', false, 1, ` + workerAloneActor + `)`,
		`insert into architecture_snapshots (project_key, commit, files) values ('ACME', 'deadbeef', '{}')`,
		`insert into components (project_key, id, title, prose, snapshot_id, source_id)
			select 'ACME', 'coverage', 'Coverage', 'The coverage component prose.', snapshot.id, source.id
			from architecture_snapshots snapshot, architecture_sources source
			where snapshot.project_key = 'ACME' and source.repo = 'acme/coverage'`,
	} {
		r.exec(stmt)
	}
}

func (r *workerAloneRig) awaitCoverageRecount() {
	r.waitFor(coverageRecountedLine.String(), func() bool { return r.p.loggedLine(coverageRecountedLine) })
	if err := r.activation.Release(r.ctx); err != nil {
		r.t.Fatalf("let the search upkeep activate: %v", err)
	}
}

func (r *workerAloneRig) checkCoverageReport() {
	r.waitFor("the worker's whole search coverage report", func() bool {
		return r.p.loggedLine(logLine("dispatch embedqueue: search coverage of a kind", "kind", "document_block")) &&
			r.p.loggedLine(logLine("dispatch embedqueue: search coverage reported"))
	})
}

func (r *workerAloneRig) seedDisplayTrees() {
	doc := r.seedDocument("display-tree", "Display tree document.")
	for _, stmt := range []string{
		`insert into messages (issue_key, author, body) values ('ACME-1', ` + workerAloneActor + `, 'Display tree message.')`,
		`insert into broadcasts (author, body, delivery) values (` + workerAloneActor + `, 'Display tree broadcast.', 'all')`,
		`insert into asks (issue_key, author, question, options, state, answer) values ('ACME-1', ` + workerAloneActor + `,
			'Display tree question?', '[{"id":"o1","label":"Display tree option","description":"Display tree option detail."}]',
			'answered', '{"user":"alice","selected":["o1"],"text":"Display tree answer.","at":"2026-11-01T00:00:00Z"}')`,
		`insert into asks (issue_key, author, question, state, resolution) values ('ACME-1', ` + workerAloneActor + `,
			'Display tree withdrawn question?', 'resolved',
			'{"kind":"withdrawn","reason":"Display tree resolution.","actor":{"kind":"user","id":"alice"},"at":"2026-11-01T00:00:00Z"}')`,
	} {
		r.exec(stmt)
	}
	r.exec(`insert into artifact_reviews (artifact_id, version, state, actor, reason)
		values ($1, 1, 'changes_requested', `+workerAloneActor+`, 'Display tree review.')`, doc)
	r.exec(`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, observed, commit_sha, verdict, actor)
		values ('ACME-1', 'ACME-1', $1, 'k1', 1, 'sum', 'tester', 'Display tree result.',
			$2, 'pass', `+workerAloneActor+`)`, doc, strings.Repeat("a", 40))
	r.exec(`insert into text_tree_rebuild (version, through, done) values ($1, now(), false)
		on conflict (version) do update set through = excluded.through, done = false`, pmdoc.DisplayTreeVersion)
}

func (r *workerAloneRig) checkDisplayTrees() {
	r.waitSQL(`select done from text_tree_rebuild where version = $1`, pmdoc.DisplayTreeVersion)
	for _, group := range []struct {
		mode  pmdoc.DisplayMode
		texts []string
	}{
		{pmdoc.DisplayBody, []string{"Term statistics input zqxpl.", "Display tree message.", "Display tree broadcast."}},
		{pmdoc.DisplayLatest, []string{
			"Display tree question?", "Display tree option", "Display tree option detail.", "Display tree answer.",
			"Display tree withdrawn question?", "Display tree resolution.",
			"Display tree review.", "Display tree result.", "The coverage component prose.",
		}},
	} {
		for _, text := range group.texts {
			sum := pmdoc.TextSum(text)
			if !r.sqlBool(`select exists (select from text_trees where sum = $1 and mode = $2 and version = $3)`,
				sum[:], int(group.mode), pmdoc.DisplayTreeVersion) {
				r.t.Errorf("no display tree for %q in mode %d", text, group.mode)
			}
		}
	}
	document := pmdoc.TextSum("Display tree document.")
	if r.sqlBool(`select exists (select from text_trees where sum = $1 and version = $2)`, document[:], pmdoc.DisplayTreeVersion) {
		r.t.Error("the fill stored a display tree of a document version")
	}
}
