import { createHash } from "node:crypto";
import { connect } from "node:net";

import { resetFakeEnvoy } from "./agents";
import type * as ApiModule from "./api";
import { forgetDatabase, forgetSessions, quiesceDocuments, resetLogins } from "./api";
import { restoreRetiredBuildsBlock } from "./build-retirement";
import { resetFakeBroker } from "./fake-broker-helpers";
import { resetFakeEmbedder } from "./fake-embedder-helpers";
import { resetFakeGithub } from "./fake-github-helpers";
import { resetFakeModel } from "./fake-model-helpers";
import { stackIndex } from "./harness-ports";
import {
  dropSnapshots,
  restoredKeptTables,
  restoredVacuum,
  restoreStatements,
  snapshotBlock,
} from "./harness-postgres";
import { harnessProcessCount } from "./harness-processes";
import { measured } from "./measure";
import { recordedMigrationRegclassSql, scanMigrationTableCreators } from "./migration-tables";
import { controlPort, restoreProcesses } from "./process-control";
import { harnessApplicationName, sql, sqlHeard } from "./psql";
import { sqlLiteral } from "./seed";

// The reset accounts for every table of the schema in one of five groups: it empties each table
// on the list below and each table the closure below reaches from one on it through a foreign
// key (`truncated`); it empties each partitioned table of `rowLocked` with every partition it
// holds, under a lock that lets the server's index builds run on; it deletes the rows a scenario
// wrote from the store's own two tables (`storeDeletes`); it writes back the rows of `rewrites`;
// and it leaves each table of `kept`, for the reason written beside the table's name. A table in
// none of the five, a partition of a table the reset empties aside, is one whose rows a scenario
// would leave to the next, whether or not it holds any now: e2e/reset.e2e.ts reads the schema the
// server migrated and fails naming each such table (`tablesTheResetMisses`).
const tables = [
  "agent_tokens",
  // The read-only personal tokens (migration 20261120023712), a table of their own beside
  // agent_tokens that no foreign key reaches.
  "agent_read_tokens",
  "architecture_sources",
  "legion_current",
  "legion_observations",
  "legion_reads",
  "legion_settings",
  "delivery_settings",
  "delivery_changes",
  // The change log's outbox (migration 20261117100001), whose pending rows a drain moves into
  // delivery_changes: a row a scenario left pending would land in the next scenario's log.
  "delivery_changes_pending",
  "delivery_session_group_members",
  "delivery_session_groups",
  "delivery_run_jobs",
  "delivery_runs",
  "delivery_pull_requests",
  // The deploys a fixture records and each pull request's attribution to one
  // (pull_request_deploys, which references deploys), and the effects of each GitHub delivery the
  // intake applied (applied_deliveries): no foreign key reaches them from the tables above, and a
  // row a scenario left would ship the next scenario's pull request of the same number, or skip a
  // delivery the next scenario sends again.
  "pull_request_deploys",
  "deploys",
  "applied_deliveries",
  // pull_request_heads and check_results are reached by the cascade below (both carry a
  // foreign key into issues); branch_commits and ci_merged_head_runs carry none, so they are
  // named here.
  "branch_commits",
  "ci_merged_head_runs",
  // The issues whose check states are due to settle (migration 20261206090012_check_states). No
  // foreign key reaches it, since a mark takes no lock on its issue's row, so the closure below
  // does not find it: a mark a row left would settle the next row's issue that takes the same key.
  "check_states_owed",
  "user_issue_state",
  "user_agent_state",
  // The agents a person pinned (migration 20261106215223), a table of its own that no foreign
  // key reaches: a pin a row leaves behind would order the next row's Agents list and put its
  // sessions in the next row's sidebar.
  "user_agent_pin",
  "user_agent_read",
  "user_agent_reply_read",
  "user_agent_thread_dismissed",
  "user_threads",
  "events",
  // Each session's stored title (migration 20261117100008), which a trigger on events writes. No
  // foreign key reaches it, so the closure below does not find it: a title a row stored would
  // otherwise name a session of the same id in the next row's Delivery and Pipeline pages.
  "session_titles",
  // Each (issue, session) pair a session event names, with the first time of the session's
  // events on the issue (migration 20261204124950), which triggers on events keep, as they keep
  // session_titles. The reset below is a DELETE FROM, which fires events_issue_sessions_deleted,
  // so issue_sessions is emptied with events whatever this list says; the entry is a second guard
  // beside that trigger.
  "issue_sessions",
  // Each issue's stored Legion facts, the facts consumer's cursors, the build that last read each
  // project whole (migrations 20261117100000 and 20261117100003), which no foreign key reaches, so
  // the closure below does not find them: a row a scenario stored would show its issue's facts on
  // the board of a later scenario whose issue takes the same key. Each Legion filing
  // (20261117100007) goes with its project too; it is named here beside them.
  "issue_facts",
  "issue_facts_cursor",
  "issue_facts_computed",
  "issue_filings",
  "refs",
  "messages",
  // The request key of each direct Send (migration 20261204090404), a table of its own that no
  // foreign key reaches, so the closure below does not find it: a key a row stored would answer
  // the next row's Send of the same message id.
  "message_send_request_keys",
  "broadcasts",
  "comment_fallback_copies",
  "comments",
  // The ends of the copies the listener kept for a role, which the outbox records (migration
  // 20261127073000_kept_delivery_expiries). Its post_id names a comment or a message without a
  // foreign key, so the closure below does not reach it from comments or messages: a row a
  // scenario left would outlive the post it names.
  "kept_delivery_expiries",
  "asks",
  "doc_checkpoints",
  "doc_snapshots",
  "doc_updates",
  "artifact_versions",
  "artifacts",
  "issue_external_links",
  "issues",
  "projects",
  // Each project's delivery-rank setting (migration 20261201141645_project_rank_order), a row of
  // which every project create writes. No foreign key reaches it, so the closure below does not
  // find it: a row a scenario left would refuse the next scenario's create of the same project key
  // with 409 PROJECT_EXISTS.
  "project_rank_orders",
  // The delivery-rank revisions of each issue and each project (migrations
  // 20261212070412_delivery_rank_revisions and 20261212070437_delivery_rank_project_revisions),
  // which triggers write when a rank input changes. No foreign key reaches either, so the closure
  // below does not find them: a row a scenario left would start the next scenario's issue or
  // project of the same key at that scenario's revision, and every issue and project read
  // answers it (rank_revision). The reset's own deletes of issue_links and project_rank_orders
  // fire their delivery-rank triggers, which write revision rows again after this delete; since
  // those two tables carry a delete trigger, the loop below runs another pass, which empties them.
  "delivery_rank_issue_revisions",
  "delivery_rank_project_revisions",
  "people",
  // The cross-project priority and its tuple log (migration 20261112024320_priority_nodes).
  // No foreign key reaches either table, so the closure below does not find them. A priority a
  // row wrote would otherwise stand in the next row's rail count, and its id would already be
  // taken, since a priority is ended by its state and its node row stays.
  "priority_tuples",
  "priority_nodes",
  // The step records Legion's daemon writes of an issue, and their tuple log (the
  // `workflow_nodes` migration). No foreign key reaches either table, so the closure below does
  // not find them: a step a row wrote would otherwise stand in the next row's Steps tab, under
  // the issue key the next row's issue takes again.
  "workflow_tuples",
  "workflow_nodes",
  // The keyword table of each past version of the searchable text, the marks of its background
  // pass, and its fill's cursor row (the `search_text_versions` and `search_text_versions_spec`
  // migrations). No foreign key reaches any of them, so the closure below does not find them: a
  // row's versions would otherwise answer the next row's search at a past time, under the issue
  // keys the next row's issues take again, a mark would name an issue version of the next row by
  // its key and seq, and the fill's cursor would name a position in the log this reset emptied.
  "search_text_versions",
  "search_text_versions_spec",
  "search_text_versions_fill",
  "user_sessions",
  // The stored projections, queues and memos of the rows above, keyed by an issue key, a
  // priority id, a document's or a text's uuid, a session id, a person or a pull request the fake
  // GitHub seeds again. No foreign key ties them to a table on this list, so the closure below does
  // not find them, and a row one scenario left would stand in a later one's answer under the key
  // that scenario's seed takes again.
  // The `advances` membership of each priority (migration 20261203101732_priority_members), whose
  // recompute runs on an issue's insert under a parent and on a move of its parent, never on a
  // delete: a member one scenario placed under a parent would draw in the next one's work table of
  // the same priority, under the same issue key.
  "priority_members",
  // The search copies and their queues. The reset's own deletes of issues, texts and documents
  // queue rows here, and the second pass below empties them, so search_items and its queue go
  // together: the queue alone would leave the copies its rows were to delete.
  "search_items",
  "search_items_queue",
  "search_term_queue",
  "search_coverage_issues",
  "document_search",
  // Each search a person made, with its opened hits (`on delete cascade`).
  "search_records",
  "embeddings",
  "embedding_issue_sources",
  "embedding_window_states",
  // The meaning-vector owners queued for repair (migration 20261212052520), which carries no
  // foreign key. The triggers of issues, artifacts, comments, messages and asks queue a row here
  // on each delete, the reset's own included, and the delete pass that follows empties them: a
  // row a scenario left would have the next scenario's maintenance pass repair an owner it never
  // wrote.
  "meaning_vectors_owner_repairs",
  // What each document's references and blocks are owed, and its excerpts' state.
  "reference_excerpt_backoff",
  "reference_excerpt_freshness",
  "reference_excerpt_owed",
  "refs_forms_owed",
  // The Decisions read's live and bootstrap queues carry no foreign key either. The delete of
  // refs_forms_owed relays a source that still exists into the live queue, and the reset's repeat
  // delete pass empties what the relay wrote.
  // kept for one release: decisions-ref-repair
  "refs_decisions_forms_owed",
  // kept for one release: decisions-ref-repair
  "refs_decisions_forms_seed_owed",
  // The queue of the reference forms only this build reads carries no foreign key either, and the
  // delete of refs_forms_owed relays into it as it does into the Decisions read's live queue.
  // kept for one release: store-forms-ref-repair
  "refs_store_forms_owed",
  "refs_grammar_owed",
  "block_grammar_owed",
  "doc_compaction_owed",
  // The kept answers of keyed writes under the logins every scenario reuses, with their steps
  // (`on delete cascade`), which name event ids and last_seq values the reset restarts.
  "request_keys",
  // Who a session is and what it reaches, under the session ids the fake Envoy lists again; the
  // roster's projection goes with it (`on delete cascade`).
  "session_owners",
  "session_projects",
  "session_reached_projects",
  "route_roster",
  // Groups with their members (`on delete cascade`), and the debts and proofs of the people the
  // reset signs in again.
  "access_groups",
  "machine_login_revocations",
  "broker_revocations",
  "dpop_proofs",
  // A question's runs, with their frames and posts (`on delete cascade`).
  "going_requests",
  // What the fake GitHub's repositories, runs and pull requests answered, which the next
  // scenario's fake answers again under the same names.
  "spec_check_results",
  "spec_check_run_reads",
  "commit_holds",
  "commit_pull_reads",
  "deploys",
  "delivery_reconcile_progress",
  "delivery_run_warnings",
  "github_rate_limits",
  "github_read_attempts",
  // Reader-linked GitHub state and the shared snippet cache carry no project foreign keys.
  "github_connections",
  "github_pending_links",
  "github_repository_generations",
  "github_repository_visibility",
  "github_reader_proofs",
  "github_snippet_files",
  "github_snippet_refs",
  "github_read_claims",
  "pull_request_attribution_moves",
  "pull_request_link_reads",
  "pull_request_reads_owed",
  "pull_request_reviews",
  "pull_request_window_checks",
  "pull_request_window_facts",
  "merge_window_merge_groups",
  "merge_window_passes",
  "merge_window_post_attempts",
  "merge_window_queues",
  "merge_window_repositories",
  "merge_window_verdicts",
  // The merge-group cancel's calls and events (migration 20261206044103_merge_group_cancel): no
  // foreign key reaches them, and a row a scenario left would make the next scenario's merge-group
  // delivery of the same key a repeat, or a run of the same id one already called.
  "merge_group_cancel_calls",
  "merge_group_cancel_events",
  // Keyed by an event id, which the reset restarts.
  "outbox_role_copy_expiries",
  "outbox_role_undelivered_notes",
  "event_horizon",
  "graph_backfill_horizon",
];

// Rewrite's and Define's tables (migrations 20261119050001, 20261119050003 and
// 20261119050006). No foreign key ties writing_check_events or word_questions
// to an issue, and the reader's words route adds up word_questions, so a row that reads it would
// count every earlier row's Define. ask_rewrites and definitions carry a foreign key into asks and
// artifacts, which the closure below follows, and are named beside the other two so this list
// holds every table of the two features. A table the schema lacks is skipped rather than refused:
// the harness also runs against a server of the commit before these tables, whose browser runs
// are the controls of the checks the ask card's specs run (e2e/ask-card-*.e2e.ts). The records
// job's cursor (word_records_cursor) stays, as `kept` says.
const tablesIfPresent = [
  "writing_check_events",
  "word_questions",
  "ask_rewrites",
  "definitions",
  // The task counts' rule stamps (migration 20261209152803_issue_task_progress_rules), one row per
  // counted issue keyed by the issue's key, with no foreign key, so the closure below does not find
  // it: a stamp a scenario left would vouch for the count of the next scenario's issue that takes the
  // same key at the same version, which the server would then never count again. It is skipped where
  // the schema lacks it, as the four above are, for a harness run against a server of a commit before
  // the table.
  "issue_task_progress_rules",
  // The result forms queue (migration 20261211023000) carries no foreign key, and the delete of
  // refs_forms_owed relays into it (migration 20261211023100) as it does into the store forms queue.
  // Its migration keeps it for one release, so a schema on either side of that release lacks it:
  // the schema of a server from before the migration, which the harness also runs against, and the
  // schema of the release that drops it. Where the schema holds it, the closure below takes it as
  // it takes a table of `tables`, so the reset locks it, empties it in each delete pass and the
  // schema check counts it; where the schema lacks it, there is no queue to empty.
  // kept for one release: result-forms-ref-repair
  "refs_result_forms_owed",
  // No foreign key reaches the merge-bot's repository-keyed state from the roots above.
  // It is optional here too, since an older server schema has none of these tables.
  "merge_bot_groups",
  "merge_bot_judgements",
  "merge_bot_outcome_claims",
  "merge_bot_outcomes",
  "merge_bot_queue_reads",
  "merge_bot_run_causes",
  // Staging state is optional for older schemas; list dependent rows before stagings.
  "merge_bot_staging_prefixes",
  "merge_bot_staging_pushes",
  "merge_bot_staging_cancels",
  "merge_bot_staging_left",
  "merge_bot_tells",
  "merge_bot_staging_claims",
  "merge_bot_tree_claims",
  "merge_bot_tree_checks",
  "merge_bot_stagings",
];

// `tables`, `rowLocked` and `kept` also cover older server builds. A version in
// public.schema_migrations promises its table; a later version alone does not, since migrations
// can merge out of order. Without a unique creator, a missing table remains mandatory rather than
// hiding a scan's gap.
// test.ts loads this module at discovery; stub rows import it only in record mode. Scan files
// only when a reset or schema census needs them.
let migrationCreators: ReadonlyMap<string, bigint> | undefined;

function recordedTables(names: readonly string[]): string {
  migrationCreators ??= scanMigrationTableCreators();
  return recordedMigrationRegclassSql(names, migrationCreators);
}

/** The closure a TRUNCATE ... CASCADE of the selected roots would empty, which the deletes reach
 *  too. A `tablesIfPresent` entry can be absent before its introduction or after its removal, so
 *  it joins only where `to_regclass` finds it. The closure follows each foreign key into the
 *  tables that reference one already in it, as the CTE `truncated` of `regclass` rows.
 *  packages/envoy/internal/pgmigrate/touched.go (reachedByForeignKeys) walks the same closure for
 *  a migration's truncate. The reset and its schema check both read this one text. */
function truncated(): string {
  return `WITH RECURSIVE truncated(rel) AS (
          SELECT unnest(${recordedTables(tables)} || ARRAY(
            SELECT to_regclass(present.table_name)
              FROM unnest(ARRAY[${tablesIfPresent.map(sqlLiteral).join(", ")}]::text[]) AS present(table_name)
              WHERE to_regclass(present.table_name) IS NOT NULL))
          UNION
          SELECT c.conrelid::regclass
            FROM pg_constraint c JOIN truncated ON c.confrelid = truncated.rel
            WHERE c.contype = 'f'
        )`;
}

// The node and tuple store (migration 20261109013400), which the closure above never reaches:
// it walks foreign keys from a named table to the tables that reference it, and the key runs the
// other way - `comments`, `document_blocks` and `block_refs` carry it into `graph_nodes` - so
// naming them empties the rows and leaves the nodes those rows project. A reseeded database then
// holds nodes whose rows are gone, which `envoy-dispatch census --store` reads as "a live node no
// row projects". `graph_tuples` carries no foreign key at all. So the two are emptied here
// instead, by a delete of their own, and locked beside the closure's tables so the reset still
// holds every table it empties. After the block commits, the reset vacuums these two tables so
// their deleted row versions do not accumulate between scenarios.
//
// The schema's own nodes stay: migration 20261109051232 seeds one `supertag` node per block type
// and one `attribute` node per attribute, with their base-attribute and `attribute_of` tuples,
// and nothing writes them again until a migration runs. They are the block schema the server
// installs (pmdoc/schemanodes) and the targets `block_pointer_targets` reads for `graph_edges`,
// so a reset that took them would leave the instance with no block type at all. `source_event`
// tells them apart for nothing: the kind does, and that is what these predicates keep.
//
// The lens catalogue stays too (migrations 20261123174710 and 20261123174720): each `lens_kind`
// node with its tuples, its `constrained_by` to its source among them, and each `constraint` node
// at the far end of one of those with its own tuples, so a driver finds the seeded kinds after a
// reset. A constraint under an issue, and a lens's `has_kind` into a kind, go with everything else.
//
// Each entry's `rows` is the one text of the rows the reset takes from its table, which the probe
// counts and the delete takes, so "rows at the start" counts exactly what the delete removes.
const catalogueSources =
  "(SELECT source.to_id FROM graph_tuples source WHERE source.from_kind = 'lens_kind'" +
  " AND source.kind = 'constrained_by' AND source.to_kind = 'constraint')";

const storeDeletes = [
  {
    table: "graph_tuples",
    keep: `from_kind IN ('supertag', 'attribute', 'lens_kind') OR (from_kind = 'constraint' AND from_id IN ${catalogueSources})`,
  },
  {
    table: "graph_nodes",
    keep: `kind IN ('supertag', 'attribute', 'lens_kind') OR (kind = 'constraint' AND id IN ${catalogueSources})`,
  },
].map(({ table, keep }) => ({
  scenario: `NOT (${keep})`,
  table,
  rows: `${table} WHERE NOT (${keep})`,
}));

// The singleton rows the reset keeps and writes back to the value their migration seeded, because
// that value names a place in the event log this reset restarts. The suggestion outcome sweep's
// cursor (migration 0154) is the highest event id a pass judged, and a pass reads only the events
// above it (internal/dispatch/api/suggestion_outcomes.go): left where an earlier scenario moved it,
// it would pass over every event of the next one below that id. Its pass needs the row, so it is
// written back rather than deleted, and it is locked beside the tables the reset empties, so a pass
// holding it waits for the reset rather than meeting it in a cycle.
const rewrites = [{ table: "suggestion_outcome_cursor", set: "event_id = NULL" }];

// The tables the reset touches beside the closure: the store's two and the write-backs. The reset
// locks them (`resetDatabaseOnce`), and the schema check counts them as covered
// (`tablesTheResetMisses`).
const scopedTables = [...storeDeletes, ...rewrites].map((entry) => entry.table);

// The partitioned tables the reset empties under ROW EXCLUSIVE rather than ACCESS EXCLUSIVE, each
// with every partition it holds: meaning_vectors (migration 20261212052520), whose DELETE empties
// meaning_vectors_default and each meaning_vectors_p_<project> the server attaches at run time.
// The server builds each partition's index with CREATE INDEX CONCURRENTLY in the background
// (internal/dispatch/store/meaning_vectors_indexes.go), which holds SHARE UPDATE EXCLUSIVE on the
// partition and then waits for every transaction with an older snapshot. ACCESS EXCLUSIVE on the
// parent locks every partition, and the reset's DO block keeps its snapshot while it waits, so the
// reset would wait for the build while the build waits for the reset: PostgreSQL ends that cycle
// with "deadlock detected", failing the reset or the build. ROW EXCLUSIVE does not conflict with
// the build. It still holds off every writer of a vector: the embeddings triggers, the fill and the
// owner repair each read embeddings, which the closure holds in ACCESS EXCLUSIVE, and the attach of
// a new project's partition moves rows out of meaning_vectors_default under ACCESS EXCLUSIVE on it,
// which conflicts with this lock. e2e/reset.e2e.ts runs a reset beside such a build, and the
// ACCESS EXCLUSIVE form beside another as its control.
const rowLocked = ["meaning_vectors"];

// The tables the reset keeps, each with the reason it stays, which is why none of them is on the
// lists above.
const keptBuildAssets =
  "every server process publishes its build's assets here once, at boot (migration 0136), and in two-process mode each answers the other build's chunks from here: a reset must not delete what the processes published when they started";
const keptFillRecord =
  "the record that a one-time fill is done or still owed, which its migration inserts: without it the fill stops for good and its readers stay on their slow path (internal/dispatch/api/leased_fill.go)";
const keptFillOwed = "holds a fill still owed, which the fill deletes when it ends";
const keptCoverageCounts =
  "the search coverage counts (migration 20261124011834): the reset's own deletes fire their triggers, which write the minus deltas the next fold adds to the counts, so the counts come out equal to the emptied tables; a delete of either would leave the counts holding the rows this reset removed";
const keptQuestionRevisions =
  "a key's kept question-map revision (migration 20261203165018_question_map_revisions): the sum of the key's rows, which rises with each write of what the key names and keeps rising from where it stood when the key is deleted and taken again, as the next scenario takes an issue key or a project key again, since no row is deleted but by a fold. A reader holding a question-map tag, as a page an earlier scenario left open can, is answered unchanged while the revisions the tag holds stand (internal/dispatch/api/question_map_etag.go): emptied, a key taken again would count up from 0 through the revisions an earlier scenario's tag holds";
const kept: Readonly<Record<string, string>> = {
  dashboard_builds: keptBuildAssets,
  dashboard_assets: keptBuildAssets,
  dashboard_build_assets: keptBuildAssets,
  server_processes:
    "the registry of live server processes (migration 0135): a process registers once, at boot, and GET /api/v1/dashboard/builds reads the builds the live ones serve from it",
  server_process_excerpts_owed_by_document:
    "each live server process's registration that it reads the excerpts a document owes from reference_excerpt_owed (migration 20261205112557), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, and each version that owes its document would also set every mention row null (internal/dispatch/processes)",
  server_process_keyword_spec_vectors:
    "each live server process's registration of how it reads the keyword table's issue versions (migration 20261202072449), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, and the keyword table's pass would narrow nothing (internal/dispatch/processes)",
  server_process_mergeable_barriers:
    "each live print server process's mergeability cutoff (migration 20261210080924), written with its server_processes row at boot and kept with it (internal/dispatch/processes)",
  server_build_announcements:
    "the one announcement of each build the whole fleet serves, a row each time the commit every live server process serves changes (internal/dispatch/startup/started.go): the fleet's, not a scenario's",
  owner_lock_legacy_mark:
    "written by the boot triggers of dashboard_builds and server_processes, both kept (migration 20261115200014_owner_lock_legacy_gate)",
  duty_holds:
    "a live process's leases, keyed by no row a scenario writes: a renewal that finds no row drops the hold (internal/dispatch/duty/hold.go)",
  duty_passes:
    "the period each leased loop of a live process last served, keyed by no row a scenario writes",
  ci_reconcile_passes:
    "a live process's CI reconcile passes, keyed by no row a scenario writes, whose identity a restart would hand to a pass still running (internal/dispatch/cireconcile/passes.go)",
  embedder_active: "a live process's embedder, keyed by no row a scenario writes",
  embeddings_rate_limit:
    "the embedder's token bucket, which the migration seeds and the server only updates (internal/dispatch/embedqueue/claim.go)",
  embeddings_project_key_backfill: keptFillRecord,
  search_items_fill: keptFillRecord,
  priority_members_fill: keptFillRecord,
  priority_members_fields_fill: keptFillRecord,
  priority_members_order_fill: keptFillRecord,
  issue_resolved_fill: keptFillRecord,
  meaning_vectors_fill:
    "the meaning-vector fill's one row (migration 20261212052520), its cursor and its done and paused state, which its migration inserts: without it the fill stops for good (store.ErrMeaningVectorsFillProgressGone) and no partition gets its index, since the index build reads it first (internal/dispatch/store/meaning_vectors_indexes.go)",
  document_search_backfill:
    "the record of the document search fill, which its migration inserts: without it no process starts (internal/dispatch/store/document_search_fill.go)",
  issue_sessions_fill: keptFillOwed,
  session_titles_backfill: keptFillOwed,
  session_projects_filled: "marks a fill done",
  search_coverage_filled:
    "marks a fill done, without which GET /api/v1/search/coverage answers 503",
  parent_status_fix: "records a boot fix",
  text_tree_rebuild: "records the hourly display-tree fill of each version",
  text_tree_builds:
    "each serving build records its display-tree version and latest start at boot; retention needs those records across resets",
  access_events_scrubbed:
    "a marker no code reads yet (migration 20261116085957_project_access_changes)",
  schema_migrations: "the schema's own rows: boot applies every version it does not hold",
  search_coverage_counts: keptCoverageCounts,
  search_coverage_deltas: keptCoverageCounts,
  text_trees:
    "a cache keyed by the text's own SHA-256, which answers the same text with the same tree whoever wrote it (internal/dispatch/pmdoc/display_json.go)",
  comment_watermarks:
    "its deferred triggers on comments write a list's row again at the reset's commit, so a delete here would not hold; the comment list's validator hashes the issue's created_at for that reason (internal/dispatch/api/comment_queries.go)",
  comment_list_marks:
    "its deferred triggers on comments write a comment's mark again at the reset's commit, as they write comment_watermarks, so a delete here would not hold; a list a server kept is built whole again for an issue under a key taken again, since its created_at differs (internal/dispatch/api/comment_list_rows.go)",
  question_document_revisions: keptQuestionRevisions,
  question_owner_revisions: keptQuestionRevisions,
  question_project_revisions: keptQuestionRevisions,
  question_version_revisions:
    "a document version's kept markdown stamp (migration 20261203165018_question_map_revisions), which rises with each write of the version and keeps rising from where it stood when the version's number is written again after its delete, since no row is deleted but by a fold. The server's process-wide parsed-blocks cache keeps each version it parsed beside its stamp and answers that version from the cache at an equal stamp (internal/dispatch/refs/question_blocks_cache.go), and it outlives the reset: emptied, a version written again would count up from 0 to the stamp the cache holds for the blocks of the version deleted",
  outbox_kept_expiry_cursor:
    "a cursor over the NATS stream, which a bus run keeps across every reset (e2e/harness-bus.ts): emptied, the next read would start at the stream's first notice and record it against the restarted event ids",
  block_index_event_cursors:
    "keeps this build's cursor row across resets. Without that row, cursor initialization starts at a proven horizon and can skip events written after the reset (internal/dispatch/docs/block_index_roll.go)",
  word_records_cursor:
    "the reader's words job's cursor (migration 20261119050003_word_questions): its one row is the migration's own, and no server of this harness runs the job",
};

/** The tables of `kept`, which e2e/block-state.e2e.ts's first row holds to the classes
 *  `keptClasses` (e2e/harness-postgres.ts) declares for them. */
export const keptTables: readonly string[] = Object.keys(kept);

/** The tables a block's snapshot holds (`snapshotBlock`, e2e/harness-postgres.ts), as a query of
 *  one row each, `rel regclass`, `row_locked boolean` and `scenario text`: every table this reset
 *  empties, deletes rows from or writes back - its closure (`truncated`), the partitioned tables of
 *  `rowLocked` (with `row_locked` true, which the restore locks as the reset does), the store's two
 *  tables and the write-backs (`scopedTables`) - and the tables of `kept` named in `restored`, the
 *  derived tables whose ordinary triggers do not fire for the restore (`keptClasses`). `scenario`
 *  is null for a table the snapshot holds whole, and for the store's two tables the rows the reset
 *  deletes (`storeDeletes`): the rows the migration seeded, which no scenario writes and the reset
 *  keeps, stay out of the snapshot and the restore, as they stay out of the reset. They were the
 *  largest table of every restore when the restore wrote them: `graph_tuples`' 925 seeded rows
 *  took 14 of a 29 ms reload in block-state.e2e.ts (INFRA-8839 B0's run
 *  bj-20261219t043854-6b48b18f-67d9, each worker's `postgres.log`). */
export function snapshotSetQuery(restored: readonly string[] = restoredKeptTables): string {
  return `${truncated()}
        SELECT rel, false AS row_locked, NULL::text AS scenario FROM truncated
        UNION SELECT unnest(ARRAY[${rewrites.map((entry) => sqlLiteral(entry.table)).join(", ")}]::regclass[]), false, NULL
${storeDeletes.map((entry) => `        UNION SELECT ${sqlLiteral(entry.table)}::regclass, false, ${sqlLiteral(entry.scenario)}`).join("\n")}
        UNION SELECT unnest(${recordedTables(rowLocked)}), true, NULL
        UNION SELECT unnest(${recordedTables(restored)}), false, NULL`;
}

// The reset's delete locks its tables one at a time, in its own order, waiting for each while it
// holds the ones before it. A transaction that reads two of those tables in another order can
// close a cycle with it (the Inbox reads asks before comments, the sidebar issues before
// user_issue_state), and PostgreSQL breaks the cycle by aborting one side: the reset, or a server
// request or sweep. Such a transaction can start at any moment: a page an earlier scenario left
// open refetches whenever the live stream tells it to, and the server runs its own sweeps on
// timers. So before the delete, the reset takes ACCESS EXCLUSIVE on every table it can empty: the
// tables it names, and every table whose foreign keys reach them, which a cascading delete empties
// too. It never waits while it holds one of those locks. Each try takes them all with NOWAIT; when
// one is held, the try lets go of every lock it took and names that table's holders, and the next
// try first waits for that one table while it holds none, so the wait cannot close a cycle. Once
// it holds them all, nothing else touches those tables until the block commits; the reset's other
// locks are on the tables' own sequences, which only an insert into one of those tables advances.
// The wait has no bound of its own (`lock_timeout` 0 for the block): a table that is never let go
// ends the row at the row's own deadline, and the line naming its holders is the reset's last.
//
// A reset its row gave up on can still be running. At the row's deadline Playwright ends the
// worker and psql goes with it (the exit handler in e2e/psql.ts). PostgreSQL need not notice the
// lost client while a statement runs, so the reset's DO block or its later VACUUM can run on,
// holding its table locks, and the next row's reset meets those locks. So each reset first ends
// every other backend of its database that a harness psql opened (`harnessApplicationName`,
// e2e/psql.ts): a worker runs one row at a time and the reset is its row's first statement, so each
// such backend is one an earlier row left
// running. A backend under any other name - the Dispatch server's, a person's session - is not
// the reset's to end. A terminate returns once its signal is sent, before the backend has ended.
// The lock loop after it is what waits for it: a backend lets go of its locks only as it ends, so
// a try that meets one of them waits for that table, and holds none while it does. This is the
// one account of the abandoned reset; e2e/psql.ts, e2e/no-browser-rows.ts and the row that stands
// one up, e2e/reset.e2e.ts, point here.
//
// The deletes check foreign keys one row at a time: each row the graph_nodes delete takes is
// looked up in document_blocks, block_refs and comments, one query per row and key. A session
// plans such a query and, from its sixth run, keeps one generic plan for it until something
// invalidates that plan, such as an ANALYZE of the table the query reads. A worker's psql is one
// session for the whole run, so the plan it keeps was made at an earlier reset, when those tables
// held a few rows and a sequential scan was the cheaper plan. The reset after a large copy (the
// seeds that write by SQL, `e2e/scale-seed.ts`'s head lists them) then reads all of
// document_blocks once for each of the copy's nodes, unless autovacuum has analyzed the table
// since the copy was written. So the
// block first discards the plans the session keeps (DISCARD PLANS), and each check is planned
// again for the tables as the reset finds them.
//
// The store deletes leave dead row versions until VACUUM can reclaim them. The block's ACCESS
// EXCLUSIVE locks exclude autovacuum, so the reset vacuums the two store tables after committing.
// VACUUM cannot run inside a transaction block, so it has its own SQL statement.
// It waits for ShareUpdateExclusiveLock rather than using SKIP_LOCKED: autovacuum takes that same
// conflicting lock, and skipping a table leaves its deleted row versions for the next reset.
//
// The block keeps a record of itself, which nothing but the shard record reads back
// (.github/scripts/dispatch-browser-shard-record.sh). Each phase ends with a line of its own,
// `reset: <phase> …`, with the phase's time, and the first names how many rows each table it
// empties held at its start; a login that may not load auto_explain (below) adds one more, `reset:
// no statement plans: …`. Those lines are raised at LOG, which the server writes to its log (a
// stack's `postgres.log`, which the shard record keeps) at the default `log_min_messages` and does
// not send to psql at the default `client_min_messages`, so the job's log stays lean. The server
// would also write the whole block after each of them, as the `STATEMENT:` of a message it ranks
// at `log_min_error_statement` (ERROR, by default) or above, which LOG is in its log's ranking; the
// block sets that to PANIC for its own transaction where the login may (the harness's own Postgres
// signs in as its superuser), and a login that may not keeps the copies. The lines a reader of a
// row that hangs in its reset needs - the backends it ended or may not end, the table it waits for
// and who holds it - are raised at WARNING, which the server writes to its log and sends to psql as
// it is raised, and e2e/psql.ts copies to the worker's stderr. Where the login may load
// auto_explain, the block loads it, and a statement of the block that runs longer than
// `slowStatementMs` writes its plan, with each trigger's time and calls, into the server's log.

/** How long a statement of the reset runs before auto_explain writes its plan into the server's
 *  log: well past what the statements of a reset after an ordinary row take, which is tens of
 *  milliseconds for the whole block, so only a slow statement is written. A record's threshold,
 *  not a wait: nothing waits for it and no verdict reads it. */
const slowStatementMs = 1000;

/** The elapsed milliseconds since `phase_start`, in the block's own SQL. */
const elapsedMs = "round(1000 * extract(epoch FROM clock_timestamp() - phase_start))";

/** A DO block that writes the reset's tables: the reset's own (`resetDatabaseOnce`) and the
 *  restore of a block's seeded state (`restoreBlock`), which share this start so each part of it
 *  exists once. It keeps the block's statements out of the server's log after its LOG lines, sets
 *  `lock_timeout` to 0, discards the session's plans, loads auto_explain where the login may, ends
 *  each harness backend an earlier row left running, and then takes its locks in the loop the
 *  comment above `slowStatementMs` tells of: ACCESS EXCLUSIVE with NOWAIT on each table of
 *  `locked`, ROW EXCLUSIVE on the tables of `rowLocked`, and, when one is held, it lets go of every
 *  lock, raises a warning that names the table and its holders' pids, and waits for that one table
 *  alone. `name` begins each line it raises (`reset: …`, `restore: …`). `parts.declare` adds its
 *  variables; `parts.prelude` runs before the locks and must set `locked`; `parts.body` runs once
 *  every lock is held, with `phase_start` reset. */
export function exclusiveBlock(
  name: "reset" | "restore",
  parts: { readonly declare: string; readonly prelude: string; readonly body: string }
): string {
  return `DO $$
      DECLARE
        locked regclass[];
        target regclass;
        contended regclass;
        contended_mode text;
        lock_mode text;
        holders text;
        others int[];
        other int;
        ended int[] := '{}';
        tries int := 0;
        reset_start timestamptz := clock_timestamp();
        phase_start timestamptz := clock_timestamp();
        ${parts.declare}
      BEGIN
        -- No copy of this block after each of its LOG lines (the comment above this function).
        -- set_config's third argument makes the setting this transaction's alone, and the block
        -- is one transaction, so the next statement on the session logs as it did before.
        BEGIN
          PERFORM set_config('log_min_error_statement', 'panic', true);
        EXCEPTION WHEN insufficient_privilege THEN
          NULL;
        END;
        -- No wait of this block has a bound of its own, whatever the session set.
        PERFORM set_config('lock_timeout', '0', true);
        -- The foreign-key checks below are planned for the tables as they are now, not run on a
        -- plan an earlier reset left in this session (the comment above this function).
        EXECUTE 'DISCARD PLANS';
        BEGIN
          EXECUTE 'LOAD ''auto_explain''';
          PERFORM set_config('auto_explain.log_min_duration', '${slowStatementMs}', true);
          PERFORM set_config('auto_explain.log_nested_statements', 'on', true);
          PERFORM set_config('auto_explain.log_analyze', 'on', true);
          PERFORM set_config('auto_explain.log_triggers', 'on', true);
        EXCEPTION WHEN insufficient_privilege OR undefined_file THEN
          RAISE LOG '${name}: no statement plans: %', SQLERRM;
        END;
        -- The backends an earlier row left running (the comment above this function).
        SELECT coalesce(array_agg(pid), '{}') INTO others FROM pg_stat_activity
          WHERE datname = current_database() AND pid <> pg_backend_pid()
            AND application_name = ${sqlLiteral(harnessApplicationName)};
        FOREACH other IN ARRAY others LOOP
          BEGIN
            -- False for a pid that ended on its own before the terminate reached it.
            IF pg_terminate_backend(other) THEN
              ended := ended || other;
            END IF;
          EXCEPTION WHEN insufficient_privilege THEN
            -- Another login's backend under this name: the lock loop names it if it holds a table.
            RAISE WARNING '${name}: may not end the backend %: %', other, SQLERRM;
          END;
        END LOOP;
        IF cardinality(ended) > 0 THEN
          RAISE WARNING '${name}: ended the backends % an earlier row left running', ended;
        END IF;
        ${parts.prelude}
        LOOP
          tries := tries + 1;
          -- A failed try rolls back this block, releasing every lock it took.
          BEGIN
            IF contended IS NOT NULL THEN
              -- PostgreSQL checks a wait for a deadlock after deadlock_timeout (1 s by default);
              -- this wait holds none of the tables' locks, so no cycle can run through it.
              EXECUTE format('LOCK TABLE %s IN %s MODE', contended, contended_mode);
            END IF;
            lock_mode := 'ACCESS EXCLUSIVE';
            FOREACH target IN ARRAY locked LOOP
              EXECUTE format('LOCK TABLE %s IN ACCESS EXCLUSIVE MODE NOWAIT', target);
            END LOOP;
            lock_mode := 'ROW EXCLUSIVE';
            FOREACH target IN ARRAY ${recordedTables(rowLocked)} LOOP
              EXECUTE format('LOCK TABLE %s IN ROW EXCLUSIVE MODE NOWAIT', target);
            END LOOP;
            EXIT;
          EXCEPTION WHEN lock_not_available THEN
            contended := target;
            contended_mode := lock_mode;
          END;
          -- Every lock mode conflicts with ACCESS EXCLUSIVE, so each granted lock on the table this
          -- try met is one that blocked it; on a table of rowLocked the list can also name a lock
          -- that ROW EXCLUSIVE does not conflict with. A relation's oid names it within its
          -- database alone.
          SELECT string_agg(DISTINCT format('%s (%s, %s, pid %s, %s)',
                   left(regexp_replace(a.query, '\\s+', ' ', 'g'), 120), l.mode, a.state, a.pid,
                   coalesce(nullif(a.application_name, ''), 'no application name')), '; ')
            INTO holders
            FROM pg_locks l JOIN pg_stat_activity a ON a.pid = l.pid
            WHERE l.granted AND l.pid <> pg_backend_pid() AND l.relation = contended
              AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database());
          RAISE WARNING '${name}: waiting for % to lock it; held by: %', contended,
            coalesce(holders, 'a transaction that ended before this read');
        END LOOP;
        RAISE LOG '${name}: lock % ms, % tries', ${elapsedMs}, tries;
        phase_start := clock_timestamp();
${parts.body}
      END
    $$`;
}

// The deletes and inserts share one DO block, so they commit together in one psql request.
// The vacuum is a separate request after that transaction commits (sql, e2e/psql.ts).
async function resetDatabaseOnce(): Promise<void> {
  await sql(
    exclusiveBlock("reset", {
      declare: `targets regclass[];
        logging regclass[];
        refilled boolean;
        emptied regclass[] := '{}';
        passes int := 0;
        deletes text[];
        sequence_name text;
        holds_rows boolean;
        held bigint;
        counts text[] := '{}';
        restarted int := 0;`,
      prelude: `-- The closure the deletes below reach (truncated, above this function).
        ${truncated()}
        SELECT array_agg(rel ORDER BY rel::text) INTO targets FROM truncated;
        -- Every table this block empties, which is the closure plus the store's own two, and every
        -- row it writes back: the locks cover what the scoped deletes and the write-backs below
        -- touch as well, so nothing writes a node or a tuple between the projection's delete and
        -- theirs, and no pass reads a cursor between the log's delete and its write-back. The
        -- tables of rowLocked, which the deletes below empty too, take ROW EXCLUSIVE instead
        -- (rowLocked, above this function, says why).
        locked := targets || ARRAY[${scopedTables.map(sqlLiteral).join(", ")}]::regclass[];`,
      body: `        -- The deletes below empty the tables of rowLocked as they empty the closure's.
        targets := targets || ${recordedTables(rowLocked)};
        -- Unlike TRUNCATE, a DELETE fires the row triggers, and some write another table: the
        -- delivery tables log their own deletions into delivery_changes, a delete of a text's
        -- references or blocks owes refs_forms_owed its source, and a delete of an issue, a
        -- text or a document queues search_items_queue and search_term_queue. So a pass that
        -- emptied a table whose deletion fires one (pg_trigger's tgtype bit 8) probes again.
        -- refs_forms_owed is such a table too (refs_forms_owed_decisions_relay, migration
        -- 20261126040100, refs_forms_owed_store_relay, migration 20261206140100, and
        -- refs_forms_owed_result_relay, migration 20261211023100): each relay writes its queue
        -- only for a source that still exists, so once the sources are gone a later pass empties
        -- what it wrote.
        SELECT coalesce(array_agg(DISTINCT t.tgrelid::regclass), '{}') INTO logging
          FROM pg_trigger t
          WHERE t.tgrelid = ANY (targets::oid[]) AND NOT t.tgisinternal AND (t.tgtype & 8) <> 0;
        LOOP
          -- Almost every row dirties a handful of the closure's tables, and emptying the ones that
          -- hold no rows is most of what a TRUNCATE of all of them cost. Each table is probed
          -- instead, and only the ones holding rows are emptied; on the first pass each of those
          -- is counted as well, for the record.
          deletes := '{}';
          refilled := false;
          FOREACH target IN ARRAY targets LOOP
            EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s)', target) INTO holds_rows;
            IF holds_rows THEN
              IF passes = 0 THEN
                EXECUTE format('SELECT count(*) FROM %s', target) INTO held;
                counts := counts || format('%s=%s', target, held);
              END IF;
              emptied := emptied || target;
              deletes := deletes || format('d%s AS (DELETE FROM %s)', cardinality(deletes), target);
              refilled := refilled OR target = ANY (logging);
            END IF;
          END LOOP;
          IF passes = 0 THEN
${storeDeletes
  .map(
    (entry) =>
      `            SELECT count(*) INTO held FROM ${entry.rows};\n            counts := counts || format('%s=%s', ${sqlLiteral(entry.table)}, held);`
  )
  .join("\n")}
            RAISE LOG 'reset: probe % ms; rows at the start: %', ${elapsedMs},
              coalesce(nullif(array_to_string(counts, ' '), ''), 'none');
            phase_start := clock_timestamp();
          END IF;
          EXIT WHEN cardinality(deletes) = 0;
          -- One statement, because this schema's foreign keys that are neither CASCADE nor SET
          -- NULL are NO ACTION (none is RESTRICT), and a NO ACTION reference is checked at the
          -- end of the statement: every delete is done by then, so no order among them is needed
          -- and a referenced row emptied after its referrers is still fine. Every CTE of a
          -- data-modifying WITH runs, whether the main query reads it or not.
          EXECUTE 'WITH ' || array_to_string(deletes, ', ') || ' SELECT 1';
          RAISE LOG 'reset: delete pass % % ms, % tables', passes + 1, ${elapsedMs},
            cardinality(deletes);
          phase_start := clock_timestamp();
          EXIT WHEN NOT refilled;
          passes := passes + 1;
          IF passes > 3 THEN
            RAISE EXCEPTION 'tables still held rows after % delete passes: %', passes, deletes;
          END IF;
        END LOOP;
        -- The store, after the projections it holds: a node may go only once the rows whose
        -- foreign key names it are gone, which the loop above did. Each delete keeps the rows
        -- the schema migration seeded and takes every row a scenario wrote.
${storeDeletes
  .map(
    (entry) =>
      `        DELETE FROM ${entry.rows};\n        RAISE LOG 'reset: ${entry.table} % ms', ${elapsedMs};\n        phase_start := clock_timestamp();`
  )
  .join("\n")}
${rewrites
  .map(
    (entry) =>
      `        UPDATE ${entry.table} SET ${entry.set};\n        RAISE LOG 'reset: ${entry.table} % ms', ${elapsedMs};\n        phase_start := clock_timestamp();`
  )
  .join("\n")}
        -- What RESTART IDENTITY did, for the tables that were emptied: the sequences their own
        -- columns own (pg_depend's 'a' for a serial, 'i' for an identity column). A DELETE leaves
        -- them where they stood, and the next insert would then collide with a row a trigger
        -- logged under a seq this reset gave back (delivery_changes), so this is not optional.
        FOR sequence_name IN
          SELECT DISTINCT s.oid::regclass::text
            FROM pg_class s
            JOIN pg_depend d ON d.classid = 'pg_class'::regclass AND d.objid = s.oid
              AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
            WHERE s.relkind = 'S' AND d.refobjid = ANY (emptied::oid[])
        LOOP
          EXECUTE format('ALTER SEQUENCE %s RESTART', sequence_name);
          restarted := restarted + 1;
        END LOOP;
        RAISE LOG 'reset: sequences % ms, % restarted', ${elapsedMs}, restarted;
        phase_start := clock_timestamp();
        -- The people the scenarios act as, as if each had signed in: the only assignable names.
        INSERT INTO people (email) VALUES ${resetLogins.map((login) => `(${sqlLiteral(login)})`).join(", ")};
        -- And the session a sign-in of each would have created (PgSessionStore.EnsureSession
        -- inserts the row, whose generation column defaults to 0, and only RevokeSessions
        -- advances it), at that same generation 0. The delete above took every \`user_sessions\`
        -- row with it, and the server admits a cookie only at its login's current generation
        -- (identity.CookieIdentity.Login), so without this row a cookie minted before the reset
        -- would meet none and be refused; with it, the cookie e2e/api.ts kept for alice or bob
        -- authenticates again and this scenario pays no sign-in for them (forgetSessions).
        INSERT INTO user_sessions (login, generation) VALUES ${resetLogins
          .map((login) => `(${sqlLiteral(login)}, 0)`)
          .join(", ")};
        -- The builds, as they were before a row retired one (retireTheServedBuild,
        -- retireTheStoppedBuild): this is what puts them back after a row that never reached its
        -- own finally.
        ${restoreRetiredBuildsBlock}
        -- The reset's last line, one per reset that ended, which
        -- .github/scripts/dispatch-browser-shard-record.sh reads: it counts the server's own LOG
        -- lines of these words as the resets and orders them by the block's time, so a change of
        -- the words is a change of that script. (This comment does not spell the line the script
        -- matches, so a copy of the block the server writes cannot match it either.)
        RAISE LOG 'reset: people and sessions % ms; the block % ms', ${elapsedMs},
          round(1000 * extract(epoch FROM clock_timestamp() - reset_start));`,
    }),
    `VACUUM ${storeDeletes.map((entry) => entry.table).join(", ")}`
  );
}

/**
 * Empties every table, after the server has closed every live document and finished the
 * settlements in flight, so the documents the previous scenario had open finish writing before
 * the delete rather than failing against the emptied tables after it. The delete cannot
 * deadlock with whatever else still reaches the database (the comment above resetDatabaseOnce).
 * It also clears the fake Envoy, whose
 * process-local subscriptions outlive an emptied database and otherwise match recycled issue keys,
 * the fake broker, whose seeded credential requests would otherwise reach every later row's
 * Inbox, the fake GitHub, whose installations would otherwise let a later row's reconcile
 * succeed against repositories it never seeded, and the fake embedder, whose counted calls and
 * seeded markers belong to the row that made them; those resets wait on nothing in the database,
 * so they run beside the quiesce and delete, which keep their order. All settle before this
 * returns, a failed one included, so a reset that fails never leaves another running into the
 * next test's.
 * The delete takes `user_sessions` with it and the inserts above put alice's and bob's rows back
 * at generation 0, so their cookies authenticate again and e2e/api.ts keeps those two
 * (`forgetSessions`, which also forgets every other login's and every browser sign-in since the
 * last reset); a context signing in as one of them carries the kept cookie instead of minting
 * (e2e/users.ts).
 *
 * The two sides are the timing fixture's parts `reset-sql` and `reset-fakes` (e2e/measure.ts):
 * the fakes are one part, settled together so one failing still lets the others finish.
 */
export async function resetDatabase(): Promise<void> {
  // In two-process mode a failed row or killed worker can leave one Dispatch process stopped or
  // running on an override web dist, binary or settle delay, so restore both before quiescing
  // documents across them.
  if (
    harnessProcessCount === 2 &&
    !(process.env.DISPATCH_E2E_REUSE_SERVERS === "1" && controlPort() === undefined)
  ) {
    await restoreProcesses();
  }
  const resets = await Promise.allSettled([
    measured("reset-sql", () => quiesceDocuments().then(resetDatabaseOnce)),
    measured("reset-fakes", resetFakes),
  ]);
  for (const reset of resets) if (reset.status === "rejected") throw reset.reason;
  forgetSessions();
}

/** Clears every fake service a row can write to: the fake Envoy, the fake broker, the fake
 *  GitHub, the fake embedder and the fake model (`resetDatabase` says why each). They settle
 *  together, so one failing still lets the others finish. */
async function resetFakes(): Promise<void> {
  const fakes = await Promise.allSettled([
    resetFakeEnvoy(),
    resetFakeBroker(),
    resetFakeGithub(),
    resetFakeEmbedder(),
    resetFakeModel(),
  ]);
  for (const fake of fakes) if (fake.status === "rejected") throw fake.reason;
}

/** The harness's product API, which a block's seed writes through: e2e/api.ts. */
export type Api = typeof ApiModule;

/** The ids a block's seed made, which each row of the block reads: a plain object, copied for each
 *  row, so a row that changes its copy changes no other row's. */
export type SeededIds = Readonly<Record<string, unknown>>;

/** One state a describe block's rows share. `name` and `params` are its key: two seeds with the
 *  same name and parameters are one state, and the same name with other parameters another. The
 *  key is never the source text of `run`, which can change while the state it makes does not and
 *  stay while that state changes.
 *
 *  `run` writes the state through the product API and returns the ids the rows read. What it
 *  writes to the database is what each row gets a copy of; what it writes to a fake service is
 *  cleared before each row, as the reset clears it, so `fakes` writes that again, after each
 *  row's reset of the fake services, from the ids `run` returned. */
export interface BlockSeed<Ids extends SeededIds = SeededIds> {
  readonly name: string;
  readonly params: Readonly<Record<string, unknown>>;
  readonly run: (api: Api, params: Readonly<Record<string, unknown>>) => Promise<Ids>;
  fakes?(ids: Ids): Promise<void>;
}

/** What a block's seeded state needs of the harness: the steps `blockStates` takes, named so a
 *  test can stand each one up without a stack (e2e/__tests__/block-state.test.ts). */
export interface BlockStateHarness {
  /** The states the run seeded once, each a snapshot schema of the stack's database by the ids its
   *  seed returned (e2e/run-block-states.ts), which the run gives once its stack holds each
   *  (`runBlockStates`); undefined where the run seeds none. */
  readonly adopted?: () => Promise<ReadonlyMap<string, SeededIds>>;
  readonly api: Api;
  /** Empties the database and the fake services before a seed: `resetDatabase`. */
  readonly reset: () => Promise<void>;
  /** Closes every live document and finishes the settlements in flight, so none writes the tables
   *  while the snapshot is copied or the restore puts them back. */
  readonly quiesce: () => Promise<unknown>;
  /** Copies the snapshot set into the schema (`snapshotBlock`, e2e/harness-postgres.ts). */
  readonly snapshot: (schema: string) => Promise<void>;
  /** Puts the snapshot set back from the schema, in place (`restoreBlock`). */
  readonly restore: (schema: string) => Promise<void>;
  /** Every server process forgets what it kept from the database (`forgetDatabase`, e2e/api.ts). */
  readonly forget: () => Promise<unknown>;
  /** Clears the fake services and the logins the harness holds after a restore. */
  readonly afterRestore: () => Promise<void>;
  /** Drops the snapshot schemas the worker made (`dropSnapshots`, e2e/harness-postgres.ts). */
  readonly drop: (schemas: readonly string[]) => Promise<void>;
  /** Runs `body` as a step of the row's report (Playwright's `test.step`): `lane-cost.ts` counts
   *  the requests of the step titled `blockState seed …` once, as the block's seed, and those of a
   *  step titled `blockState restore …` as the block's restore cost. Each part of a restore is a
   *  step of its own inside that step (`quiesce`, `restore`, `forget`, `fakes`), so the report
   *  times each; the restore's own parts (locks, delete, reload, sequences) are its LOG lines in
   *  the stack's `postgres.log` (`restoreStatements`, e2e/harness-postgres.ts). */
  readonly step: <T>(title: string, body: () => Promise<T>) => Promise<T>;
}

/** The worker's seeded states: `state(seed)` gives a row its block's state, seeding it first in
 *  the worker's first row of the block; `dispose()` drops every snapshot the worker made. */
export interface BlockStates {
  state<Ids extends SeededIds>(seed: BlockSeed<Ids>): Promise<Ids>;
  dispose(): Promise<void>;
}

/** A seed's key: the schema of its snapshot, from a hash of the name and the parameters with their
 *  keys in order, and the words a step's title names it by. */
export function blockKey(seed: Pick<BlockSeed, "name" | "params">): {
  schema: string;
  title: string;
} {
  const ordered = (value: unknown): unknown =>
    Array.isArray(value)
      ? value.map(ordered)
      : value !== null && typeof value === "object"
        ? Object.fromEntries(
            Object.entries(value)
              .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
              .map(([key, entry]) => [key, ordered(entry)])
          )
        : value;
  const hash = createHash("sha256")
    .update(JSON.stringify([seed.name, ordered(seed.params)]))
    .digest("hex")
    .slice(0, 16);
  return { schema: `e2e_block_${hash}`, title: `${seed.name} ${hash}` };
}

/** `ids` as a plain object of its own, refused where it is not one: a row's copy of what its seed
 *  returned. */
function plainCopy<Ids extends SeededIds>(seed: BlockSeed<Ids>, ids: Ids): Ids {
  const copy = JSON.parse(JSON.stringify(ids)) as Ids;
  if (JSON.stringify(copy) !== JSON.stringify(ids) || Array.isArray(copy) || copy === null) {
    throw new Error(
      `The seed ${JSON.stringify(seed.name)} returned ids that are not a plain object of ` +
        "strings, numbers, booleans, arrays and plain objects, so no row can be given a copy."
    );
  }
  return copy;
}

/**
 * One seeded state for each describe block, restored in place for each row. For the worker's first
 * row of a block: the reset, as every row has today; the seed, through the product API; the ids
 * recorded; then the documents quiesced and the snapshot set copied into the block's schema of the
 * worker's own database (`snapshotBlock`, e2e/harness-postgres.ts). That row takes the database as
 * the seed left it, with the fake services as the seed wrote them. For each later row of the block:
 * the documents quiesced, as the reset quiesces them; the snapshot set put back in place
 * (`restoreBlock`); every server process told to forget what it kept from the database
 * (`forgetDatabase`), since the restore puts back the same ids, timestamps and sequence values;
 * then the fake services and the harness's logins cleared, as the reset clears them, the seed's own
 * writes to them put back (`BlockSeed.fakes`), and the row given a copy of the recorded ids. No
 * database is swapped under the server, so it keeps its pools and their connections.
 *
 * A state the run seeded (`adopted`, e2e/run-block-states.ts) is already a snapshot schema of the
 * worker's database, so every row of its block, the first included, restores it, and the worker
 * drops none of those schemas: a worker that replaces one a failed row ended restores them too.
 *
 * Each row still opens its own browser contexts and pages: what the block shares is the seeded
 * data in the database, never a page.
 */
export function blockStates(harness: BlockStateHarness): BlockStates {
  const seeded = new Map<string, SeededIds>();
  // The schemas this worker made, which it drops when it ends.
  const made = new Set<string>();
  // The states the run seeded, once the worker's first row of a block has waited for them.
  let run: ReadonlyMap<string, SeededIds> | undefined;
  return {
    async state<Ids extends SeededIds>(seed: BlockSeed<Ids>): Promise<Ids> {
      const { schema, title } = blockKey(seed);
      // The worker's first row of a block waits here, in its seed phase, for the run to leave its
      // stack with each state it seeds: the workers start beside the seeds.
      if (run === undefined && harness.adopted !== undefined) {
        run = await harness.step("blockState wait for the run's states", harness.adopted);
      }
      const adopted = run?.get(schema);
      if (!seeded.has(schema) && adopted !== undefined) seeded.set(schema, adopted);
      if (!seeded.has(schema)) {
        await harness.step(`blockState seed ${title}`, async () => {
          await harness.reset();
          const ids = plainCopy(seed, await seed.run(harness.api, seed.params));
          await harness.step("quiesce", harness.quiesce);
          await harness.step("snapshot", () => harness.snapshot(schema));
          made.add(schema);
          seeded.set(schema, ids);
          // The fakes as every row of the block reads them, after the snapshot as after a restore.
          await harness.step("fakes", async () => seed.fakes?.(ids));
        });
        return plainCopy(seed, seeded.get(schema) as Ids);
      }
      const ids = seeded.get(schema) as Ids;
      await harness.step(`blockState restore ${title}`, async () => {
        await harness.step("quiesce", harness.quiesce);
        await harness.step("restore", () => harness.restore(schema));
        await harness.step("forget", harness.forget);
        await harness.step("fakes", async () => {
          await harness.afterRestore();
          await seed.fakes?.(ids);
        });
      });
      return plainCopy(seed, ids);
    },
    async dispose(): Promise<void> {
      seeded.clear();
      const schemas = [...made];
      made.clear();
      await harness.drop(schemas);
    },
  };
}

/** Puts the snapshot set back from the snapshot schema `schema` in place (`snapshotBlock`,
 *  e2e/harness-postgres.ts), in one transaction of this process's psql session: the reset's own
 *  start (`exclusiveBlock`), which ends the harness backends an earlier row left running, sets
 *  `lock_timeout` to 0, discards the session's plans and takes the locks of every table it writes,
 *  waiting for each holder with a warning that names the table and the holder's pid; then the
 *  restore's own steps (`restoreStatements`). Each server transaction that holds a lock on one of
 *  those tables, to read or to write, ends before the restore goes on, and none gets one until the
 *  restore commits, so each is wholly before it or wholly after it. The restore records nothing
 *  after its commit, so no write that commits after it becomes the next restore's starting point.
 *  `heard` is given each warning as it is raised (`sqlHeard`, e2e/psql.ts). */
export async function restoreBlock(schema: string, heard?: (line: string) => void): Promise<void> {
  const parts = restoreStatements(schema, elapsedMs);
  const vacuum = await restoredVacuum(schema);
  await sqlHeard(
    heard,
    exclusiveBlock("restore", {
      ...parts,
      body: `${parts.body}
        RAISE LOG 'restore: the block % ms',
          round(1000 * extract(epoch FROM clock_timestamp() - reset_start));`,
    }),
    ...vacuum
  );
}

/** The worker's real harness for `blockStates`: its stack's database and server, `step` being
 *  the row's `test.step`. */
export function stackBlockStates(api: Api, step: BlockStateHarness["step"]): BlockStates {
  return blockStates({
    adopted: process.env[blockStatesVariable] ? runBlockStates : undefined,
    afterRestore: async () => {
      await measured("reset-fakes", resetFakes);
      forgetSessions();
    },
    api,
    drop: dropSnapshots,
    forget: forgetDatabase,
    quiesce: quiesceDocuments,
    reset: resetDatabase,
    restore: (schema) => restoreBlock(schema),
    snapshot: (schema) => snapshotBlock(schema, snapshotSetQuery()),
    step,
  });
}

/** Where `e2e/run-block-states.ts` answers the workers, `<host>:<port>`: it answers a worker that
 *  writes its stack's index and a line break with one line of JSON, `RunStatesAnswer`, once that
 *  stack holds a copy of each state the run seeds. Unset, or empty, where the run seeds none, as in
 *  a run whose stacks' Postgres binaries this side lacks, and in a stack's seeding process. */
export const blockStatesVariable = "DISPATCH_E2E_BLOCK_STATES";

/** The run's answer to a worker (`blockStatesVariable`): each state it seeded, by its template's
 *  name, with the ids its seed returned; or why the worker's stack holds none of them. */
export type RunStatesAnswer =
  | { readonly states: Readonly<Record<string, SeededIds>> }
  | { readonly error: string };

let runStates: Promise<ReadonlyMap<string, SeededIds>> | undefined;

/** The states the run seeded once (`blockStatesVariable`), asked for once in this worker: it waits
 *  until the run has left the worker's stack, with a copy of each state, and refuses with the run's
 *  own failure where the seeding failed. None where the run seeds none. */
export function runBlockStates(): Promise<ReadonlyMap<string, SeededIds>> {
  const address = process.env[blockStatesVariable] ?? "";
  if (address === "") return Promise.resolve(new Map());
  runStates ??= askRunStates(address, stackIndex());
  return runStates;
}

/** Asks the run at `address` (`blockStatesVariable`) for the states of stack `stack`, and waits for
 *  its answer. */
export async function askRunStates(
  address: string,
  stack: number
): Promise<ReadonlyMap<string, SeededIds>> {
  const at = /^(.+):([0-9]+)$/u.exec(address);
  if (at === null) throw new Error(`${blockStatesVariable} must be <host>:<port>, not ${address}`);
  const refusal = `The run's block states could not be asked for at ${address} for stack ${stack}`;
  let text = "";
  try {
    const socket = connect({ host: at[1], port: Number(at[2]) });
    socket.setEncoding("utf8");
    socket.write(`${stack}\n`);
    for await (const chunk of socket) text += chunk;
  } catch (error) {
    throw new Error(`${refusal}: ${error instanceof Error ? error.message : String(error)}`);
  }
  if (text.trim() === "") throw new Error(`${refusal}: the run closed the connection unanswered`);
  const answer = JSON.parse(text) as RunStatesAnswer;
  if ("error" in answer) throw new Error(`The run's block states failed: ${answer.error}`);
  return new Map(Object.entries(answer.states));
}

/**
 * The tables of the schema the server migrated that are in none of the reset's five groups (the
 * comment above `tables`), sorted by name: each base or partitioned table of `public` that is not
 * in the closure the reset empties (`truncated`, walked from `tables` and the `tablesIfPresent`
 * entries the schema holds, as the reset walks it), not a partitioned table it empties under ROW
 * EXCLUSIVE (`rowLocked`), not a store table it deletes a scenario's rows from (`storeDeletes`),
 * not written back (`rewrites`), not kept with its reason (`kept`), and not a partition of a table
 * the reset empties, the closure's or rowLocked's: a DELETE of a partitioned table empties each of
 * its partitions, which the server attaches under names it makes at run time
 * (meaning_vectors_p_<project>), so no list can name them. Whether a table holds rows now does not
 * matter: an empty table is one the next scenario can write. Direct store and write-back targets
 * stay mandatory even on an older server, since the reset touches them without a migration guard.
 * e2e/reset.e2e.ts holds the reset to an empty answer.
 */
export async function tablesTheResetMisses(): Promise<string[]> {
  const emptiedParents = recordedTables(rowLocked);
  const missed = await sql(
    `${truncated()}
        SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
          WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
            AND c.oid NOT IN (SELECT rel::oid FROM truncated)
            AND c.oid <> ALL ((ARRAY[${scopedTables.map(sqlLiteral).join(", ")}]::regclass[]
              || ${emptiedParents} || ${recordedTables(Object.keys(kept))})::oid[])
            AND NOT EXISTS (SELECT 1 FROM pg_partition_ancestors(c.oid::regclass) ancestor
              WHERE ancestor.relid <> c.oid::regclass
                AND (ancestor.relid IN (SELECT rel FROM truncated) OR ancestor.relid = ANY (${emptiedParents})))
          ORDER BY c.relname`
  );
  return missed === "" ? [] : missed.split("\n");
}
