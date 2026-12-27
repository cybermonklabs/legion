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
import {
  dropSnapshots,
  restoredKeptTables,
  restoreStatements,
  snapshotBlock,
} from "./harness-postgres";
import { harnessProcessCount } from "./harness-processes";
import { measured } from "./measure";
import { recordedMigrationRegclassSql, scanMigrationTableCreators } from "./migration-tables";
import { controlPort, restoreProcesses } from "./process-control";
import { harnessApplicationName, sql, sqlHeard } from "./psql";
import { sqlLiteral } from "./seed";

const tables = [
  "agent_tokens",
  "agent_read_tokens",
  "going_runs",
  "architecture_sources",
  "legion_current",
  "legion_observations",
  "legion_reads",
  "legion_settings",
  "delivery_settings",
  "new_issue_settings",
  "delivery_changes",
  "delivery_changes_pending",
  "delivery_session_group_members",
  "delivery_session_groups",
  "delivery_run_jobs",
  "delivery_runs",
  "delivery_pull_requests",
  "pull_request_deploys",
  "deploys",
  "applied_deliveries",
  "delivery_owed_envelopes",
  "branch_commits",
  "ci_merged_head_runs",
  "ci_check_runs",
  "ci_event_parked",
  "ci_event_gaps",
  "ci_event_held",
  "ci_check_suites",
  "ci_workflow_runs",
  "ci_workflow_jobs",
  "ci_commit_statuses",
  "ci_check_maps",
  "ci_lane_controls",
  "ci_receipt_debts",
  "ci_loss_recovery",
  "ci_loss_interior_scan",
  "ci_head_evidence",
  "pull_request_event_window_checks",
  "check_states_owed",
  "task_progress_owed",
  "user_issue_state",
  "user_agent_state",
  "podview_metric_cache",
  "user_agent_pin",
  "user_agent_read",
  "user_agent_reply_read",
  "user_agent_thread_dismissed",
  "user_threads",
  "events",
  "session_titles",
  "issue_sessions",
  "issue_facts",
  "issue_facts_cursor",
  "issue_facts_computed",
  "issue_filings",
  "refs",
  "messages",
  "message_send_request_keys",
  "broadcasts",
  "comment_fallback_copies",
  "comments",
  "kept_delivery_expiries",
  "delivery_intents",
  "asks",
  "doc_checkpoints",
  "doc_snapshots",
  "doc_updates",
  "artifact_versions",
  "artifact_version_forms",
  "artifacts",
  "issue_external_links",
  "issues",
  "projects",
  "project_rank_orders",
  "core_outage_items",
  "delivery_rank_issue_revisions",
  "delivery_rank_project_revisions",
  "people",
  "priority_tuples",
  "priority_nodes",
  "workflow_tuples",
  "workflow_nodes",
  "search_text_versions",
  "search_text_versions_spec",
  "search_text_versions_fill",
  "user_sessions",
  "priority_members",
  "search_items",
  "search_items_queue",
  "search_term_queue",
  "search_coverage_issues",
  "document_search",
  "search_records",
  "embeddings",
  "embedding_issue_sources",
  "embedding_window_states",
  // Deleting embeddings can append write counts; the next reset pass empties this table.
  "embeddings_write_counts",
  "meaning_vectors_owner_repairs",
  "reference_excerpt_backoff",
  "reference_excerpt_freshness",
  "reference_excerpt_owed",
  "refs_forms_owed",
  // kept for one release: decisions-ref-repair
  "refs_decisions_forms_owed",
  // kept for one release: decisions-ref-repair
  "refs_decisions_forms_seed_owed",
  // kept for one release: store-forms-ref-repair
  "refs_store_forms_owed",
  "refs_grammar_owed",
  "block_grammar_owed",
  "doc_compaction_owed",
  "request_keys",
  "session_moves",
  "session_owners",
  "session_projects",
  "session_reached_projects",
  "route_roster",
  "access_groups",
  "machine_login_revocations",
  "broker_revocations",
  "dpop_proofs",
  "going_requests",
  "spec_check_results",
  "spec_check_run_reads",
  "commit_holds",
  "commit_pull_reads",
  "deploys",
  "delivery_reconcile_progress",
  "delivery_run_warnings",
  "github_rate_limits",
  "github_read_attempts",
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
  "pull_request_moves_owed",
  "pull_request_reads_owed",
  "pull_request_reviews",
  "pull_request_window_checks",
  "pull_request_window_facts",
  "pull_request_window_files",
  "merge_window_merge_groups",
  "merge_window_base_force_pushes",
  "merge_window_base_moves_owed",
  "merge_window_file_bootstrap_budget",
  "merge_window_code_owners",
  "merge_window_decision_inputs",
  "merge_window_decisions",
  "merge_window_dispatch_changes",
  "merge_window_event_gaps",
  "merge_window_event_positions",
  "merge_window_event_stream",
  "merge_window_events",
  "merge_window_file_failures",
  "merge_window_label_writes",
  "merge_window_mergeable_attempts",
  "merge_window_passes",
  "merge_window_post_attempts",
  "check_run_post_attempts",
  "merge_window_queues",
  "merge_window_readiness_check_runs",
  "merge_window_readiness_policy_fences",
  "merge_window_reconcile_attempts",
  "merge_window_repairs",
  "merge_window_repositories",
  "merge_window_stack_lending",
  "merge_window_verdicts",
  "check_run_verdicts",
  "merge_group_cancel_calls",
  "merge_group_cancel_events",
  "merge_group_cancel_runs",
  "outbox_role_copy_expiries",
  "outbox_role_undelivered_notes",
  "event_horizon",
  "graph_backfill_horizon",
];

const tablesIfPresent = [
  "writing_check_events",
  "word_questions",
  "ask_rewrites",
  "definitions",
  "issue_task_progress_rules",
  // kept for one release: result-forms-ref-repair
  "refs_result_forms_owed",
  // kept for one release: one-source-ref-repair
  "refs_one_source_owed",
  // kept for one release: one-source-ref-repair
  "refs_one_source_seed_owed",
  // No foreign key reaches the merge-bot's repository-keyed state from the roots above.
  // It is optional here too, since an older server schema has none of these tables.
  "merge_bot_groups",
  "merge_bot_judgements",
  "merge_bot_outcome_claims",
  "merge_bot_outcomes",
  "merge_bot_queue_reads",
  "merge_bot_run_causes",
  "merge_bot_staging_prefixes",
  "merge_bot_staging_pushes",
  "merge_bot_staging_cancels",
  "merge_bot_staging_left",
  "merge_bot_tells",
  "merge_bot_staging_claims",
  "merge_bot_tree_claims",
  "merge_bot_tree_checks",
  "merge_bot_stagings",
  "merge_bot_runner_event_failures",
  "merge_bot_runner_events_parked",
  "merge_bot_runner_events",
  "merge_bot_runner_event_positions",
];

let migrationCreators: ReadonlyMap<string, bigint> | undefined;

function recordedTables(names: readonly string[]): string {
  migrationCreators ??= scanMigrationTableCreators();
  return recordedMigrationRegclassSql(names, migrationCreators);
}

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

const rewrites = [
  { table: "suggestion_outcome_cursor", set: "event_id = NULL" },
  {
    table: "podview_metric_refreshes",
    set: "attempted_at = '-infinity', held_until = '-infinity'",
  },
];

function scopedTables(): string {
  const store = storeDeletes.map((entry) => sqlLiteral(entry.table)).join(", ");
  return `(ARRAY[${store}]::regclass[] || ${recordedTables(rewrites.map((entry) => entry.table))})`;
}

const rowLocked = ["meaning_vectors"];

const keptBuildAssets =
  "every server process publishes its build's assets here once, at boot (migration 0136), and in two-process mode each answers the other build's chunks from here: a reset must not delete what the processes published when they started";
const keptFillRecord =
  "the record that a one-time fill is done or still owed, which its migration inserts: without it the fill stops for good and its readers stay on their slow path (internal/dispatch/api/leased_fill.go)";
const keptFillOwed = "holds a fill still owed, which the fill deletes when it ends";
const keptCoverageCounts =
  "the search coverage counts (migration 20261124011834): the reset's own deletes fire their triggers, which write the minus deltas the next fold adds to the counts, so the counts come out equal to the emptied tables; a delete of either would leave the counts holding the rows this reset removed";
const keptQuestionRevisions =
  "a key's kept question-map revision (migration 20261203165018_question_map_revisions): the sum of the key's rows, which rises with each write of what the key names and keeps rising from where it stood when the key is deleted and taken again, as the next scenario takes an issue key or a project key again, since no row is deleted but by a fold. A reader holding a question-map tag, as a page an earlier scenario left open can, is answered unchanged while the revisions the tag holds stand (internal/dispatch/api/question_map_etag.go): emptied, a key taken again would count up from 0 through the revisions an earlier scenario's tag holds";
const keptAskCounts =
  "the kept ask counts and the marks and pending rows that say which of them no longer hold (migration 20261221015400_backlink_counts): the reset empties each of the twelve tables the count reads by DELETE, never TRUNCATE (the closure's deletes, and storeDeletes for graph_nodes and graph_tuples), and each DELETE fires that table's statement or row marking trigger (ENABLE ALWAYS), which marks each ask the deleted rows name or leaves a pending row that reaches it, so each count the reset changes is marked, a read answers it live, and the server's worker counts it again; a delete here would take the marks the reset wrote and leave a count of the rows it removed standing as exact, and the guards refuse any delete but the worker's (internal/dispatch/refs/kept_counts.go)";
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
  server_process_rank_lock_order:
    "each live server process's registration that it takes the owner locks of a board move between equal neighbours before it tries the rank keys (migration 20261217112819), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, and each move between equal neighbours would answer 409 RANK_CONTENDED (internal/dispatch/processes)",
  server_process_mergeable_barriers:
    "each live print server process's mergeability cutoff (migration 20261210080924), written with its server_processes row at boot and kept with it (internal/dispatch/processes)",
  server_process_version_forms:
    "each live server process's registration that it reads delta rows (migration 20261222010750), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, which reads a delta row as a file version (internal/dispatch/processes)",
  server_build_announcements:
    "the one announcement of each build the whole fleet serves, a row each time the commit every live server process serves changes (internal/dispatch/startup/started.go): the fleet's, not a scenario's",
  owner_lock_legacy_mark:
    "kept for one release by migration 20261221082654_owner_lock_gate_retired for in-flight last-release owner_lock calls; after retirement, the server's owner-lock statements and protocol-0 refusal functions do not use this marker",
  duty_holds:
    "a live process's leases, keyed by no row a scenario writes: a renewal that finds no row drops the hold (internal/dispatch/duty/hold.go)",
  duty_passes:
    "the period each leased loop of a live process last served, keyed by no row a scenario writes",
  ci_reconcile_passes:
    "the deleted CI reconcile's past passes, which no process writes now and the ci-reconcile passes routes read, keyed by no row a scenario writes",
  ci_event_positions:
    "a live process's position on its CI-lane durable (migration 20261222141718_ci_check_runs), keyed by no row a scenario writes: emptied, the intake's next gap check would read the stream it already read as one it never read",
  ci_event_projections:
    "the version of each CI-lane kind's handler whose rederive a live process ran (migration 20261222141718_ci_check_runs), keyed by no row a scenario writes: emptied, the next bind would run each one again",
  embedder_active: "a live process's embedder, keyed by no row a scenario writes",
  embeddings_rate_limit:
    "the embedder's token bucket, which the migration seeds and the server only updates (internal/dispatch/embedqueue/claim.go)",
  embeddings_project_key_backfill: keptFillRecord,
  search_items_fill: keptFillRecord,
  search_items_bm25_terms_fill: keptFillRecord,
  search_builtin_ranking:
    "the record of a boot that ranked with Postgres's built-in text search, written at boot and keyed by no row a scenario writes (internal/dispatch/store/search_ranking.go)",
  priority_members_fill: keptFillRecord,
  priority_members_fields_fill: keptFillRecord,
  priority_members_order_fill: keptFillRecord,
  issue_folds:
    "the folded keys and titles: the ENABLE ALWAYS triggers on issues delete and rebuild them even when a restore runs as replica",
  issues_never_appended:
    "the issues whose last_seq is zero: the ENABLE ALWAYS triggers on issues maintain that set during both reset and restore",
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
  release_pass_receipts:
    "written only by release passes, at a step-off boot or by `migrate`, never by a scenario, as schema_migrations is written only by migrations: a reset empties the rows the passes work on, so nothing is owed after it, and emptied it would hold `migrate wait`, and a step-on process started without a migrate run, at not ready (internal/dispatch/readiness)",
  search_coverage_counts: keptCoverageCounts,
  search_coverage_deltas: keptCoverageCounts,
  text_trees:
    "a cache keyed by the text's own SHA-256, which answers the same text with the same tree whoever wrote it (internal/dispatch/pmdoc/display_json.go)",
  comment_watermarks:
    "its deferred triggers on comments write a list's row again at the reset's commit, so a delete here would not hold; the comment list's validator hashes the issue's created_at for that reason (internal/dispatch/api/comment_queries.go)",
  comment_list_marks:
    "its deferred triggers on comments write a comment's mark again at the reset's commit, as they write comment_watermarks, so a delete here would not hold; a list a server kept is built whole again for an issue under a key taken again, since its created_at differs (internal/dispatch/api/comment_list_rows.go)",
  backlink_counts: keptAskCounts,
  backlink_marks: keptAskCounts,
  backlink_pending: keptAskCounts,
  backlink_count_epochs:
    "the kept ask counts' one epoch row, which its migration inserts and the storage identity hashes (migration 20261221015400_backlink_counts): emptied, the identity would be empty and every ask read would count live from then on, and its guard refuses any write but the worker's rise",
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
  // kept for one release: one-source-ref-repair
  refs_one_source_seed_cursor:
    "the forms duty owns this cursor. Resetting it would restart the stored-edge repair.",
};

export const keptTables: readonly string[] = Object.keys(kept);

export function snapshotSetQuery(restored: readonly string[] = restoredKeptTables): string {
  return `${truncated()}
        SELECT rel, false AS row_locked, NULL::text AS scenario FROM truncated
        UNION SELECT unnest(${recordedTables(rewrites.map((entry) => entry.table))}), false, NULL
${storeDeletes.map((entry) => `        UNION SELECT ${sqlLiteral(entry.table)}::regclass, false, ${sqlLiteral(entry.scenario)}`).join("\n")}
        UNION SELECT unnest(${recordedTables(rowLocked)}), true, NULL
        UNION SELECT unnest(${recordedTables(restored)}), false, NULL`;
}

const slowStatementMs = 1000;

const elapsedMs = "round(1000 * extract(epoch FROM clock_timestamp() - phase_start))";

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
        BEGIN
          PERFORM set_config('log_min_error_statement', 'panic', true);
        EXCEPTION WHEN insufficient_privilege THEN
          NULL;
        END;
        PERFORM set_config('lock_timeout', '0', true);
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
        SELECT coalesce(array_agg(pid), '{}') INTO others FROM pg_stat_activity
          WHERE datname = current_database() AND pid <> pg_backend_pid()
            AND application_name = ${sqlLiteral(harnessApplicationName)};
        FOREACH other IN ARRAY others LOOP
          BEGIN
            IF pg_terminate_backend(other) THEN
              ended := ended || other;
            END IF;
          EXCEPTION WHEN insufficient_privilege THEN
            RAISE WARNING '${name}: may not end the backend %: %', other, SQLERRM;
          END;
        END LOOP;
        IF cardinality(ended) > 0 THEN
          RAISE WARNING '${name}: ended the backends % an earlier row left running', ended;
        END IF;
        ${parts.prelude}
        LOOP
          tries := tries + 1;
          BEGIN
            IF contended IS NOT NULL THEN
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
      prelude: `${truncated()}
        SELECT array_agg(rel ORDER BY rel::text) INTO targets FROM truncated;
        locked := targets || ${scopedTables()};`,
      body: `        targets := targets || ${recordedTables(rowLocked)};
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
    (entry) => `        IF to_regclass(${sqlLiteral(entry.table)}) = ANY (locked) THEN
          UPDATE ${entry.table} SET ${entry.set};
          RAISE LOG 'reset: ${entry.table} % ms', ${elapsedMs};
          phase_start := clock_timestamp();
        END IF;`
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
        -- packages/dispatch/e2e/tools/dispatch-browser-shard-record.sh reads: it counts the server's own LOG
        -- lines of these words as the resets and orders them by the block's time, so a change of
        -- the words is a change of that script. (This comment does not spell the line the script
        -- matches, so a copy of the block the server writes cannot match it either.)
        RAISE LOG 'reset: people and sessions % ms; the block % ms', ${elapsedMs},
          round(1000 * extract(epoch FROM clock_timestamp() - reset_start));`,
    }),
    `VACUUM ${storeDeletes.map((entry) => entry.table).join(", ")}`
  );
}

export async function resetDatabase(): Promise<void> {
  if (
    harnessProcessCount === 2 &&
    !(process.env.DISPATCH_E2E_REUSE_SERVERS === "1" && controlPort() === undefined)
  ) {
    await restoreProcesses();
  }
  const resets = await Promise.allSettled([
    measured("reset-sql", () =>
      quiesceDocuments()
        .then(resetDatabaseOnce)
        .then(() => quiesceDocuments())
    ),
    measured("reset-fakes", resetFakes),
  ]);
  for (const reset of resets) if (reset.status === "rejected") throw reset.reason;
  forgetSessions();
}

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

export type Api = typeof ApiModule;

export type SeededIds = Readonly<Record<string, unknown>>;

export interface BlockSeed<Ids extends SeededIds = SeededIds> {
  readonly name: string;
  readonly params: Readonly<Record<string, unknown>>;
  readonly run: (api: Api, params: Readonly<Record<string, unknown>>) => Promise<Ids>;
  fakes?(ids: Ids): Promise<void>;
}

export interface BlockStateHarness {
  readonly adopted?: () => Promise<ReadonlyMap<string, SeededIds>>;
  readonly api: Api;
  readonly reset: () => Promise<void>;
  readonly quiesce: () => Promise<unknown>;
  readonly snapshot: (schema: string) => Promise<void>;
  readonly restore: (schema: string) => Promise<void>;
  readonly forget: () => Promise<unknown>;
  readonly afterRestore: () => Promise<void>;
  readonly drop: (schemas: readonly string[]) => Promise<void>;
  readonly step: <T>(title: string, body: () => Promise<T>) => Promise<T>;
}

export interface BlockStates {
  state<Ids extends SeededIds>(seed: BlockSeed<Ids>): Promise<Ids>;
  dispose(): Promise<void>;
}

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

export function blockStates(harness: BlockStateHarness): BlockStates {
  const seeded = new Map<string, SeededIds>();
  const made = new Set<string>();
  let run: ReadonlyMap<string, SeededIds> | undefined;
  return {
    async state<Ids extends SeededIds>(seed: BlockSeed<Ids>): Promise<Ids> {
      const { schema, title } = blockKey(seed);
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

export async function restoreBlock(schema: string, heard?: (line: string) => void): Promise<void> {
  const parts = restoreStatements(schema, elapsedMs);
  await sqlHeard(
    heard,
    exclusiveBlock("restore", {
      ...parts,
      body: `${parts.body}
        RAISE LOG 'restore: the block % ms',
          round(1000 * extract(epoch FROM clock_timestamp() - reset_start));`,
    })
  );
}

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

export const blockStatesVariable = "DISPATCH_E2E_BLOCK_STATES";

export type RunStatesAnswer =
  | { readonly states: Readonly<Record<string, SeededIds>> }
  | { readonly error: string };

let runStates: Promise<ReadonlyMap<string, SeededIds>> | undefined;

export function runBlockStates(): Promise<ReadonlyMap<string, SeededIds>> {
  const address = process.env[blockStatesVariable] ?? "";
  if (address === "") return Promise.resolve(new Map());
  runStates ??= askRunStates(address, Number(process.env.TEST_PARALLEL_INDEX ?? "0"));
  return runStates;
}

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

export async function tablesTheResetMisses(): Promise<string[]> {
  const emptiedParents = recordedTables(rowLocked);
  const keptTables = recordedTables(Object.keys(kept));
  const missed = await sql(
    `${truncated()}
        SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
          WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
            AND c.oid NOT IN (SELECT rel::oid FROM truncated)
            AND c.oid <> ALL ((${scopedTables()} || ${emptiedParents} || ${keptTables})::oid[])
            AND NOT EXISTS (SELECT 1 FROM pg_partition_ancestors(c.oid::regclass) ancestor
              WHERE ancestor.relid <> c.oid::regclass
                AND (ancestor.relid IN (SELECT rel FROM truncated) OR ancestor.relid = ANY (${emptiedParents})
                  OR ancestor.relid = ANY (${keptTables})))
          ORDER BY c.relname`
  );
  return missed === "" ? [] : missed.split("\n");
}
