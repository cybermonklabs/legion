import { createHash } from "node:crypto";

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
  type KeptClass,
  readSnapshotCatalog,
  restampedKeys,
  restampTouch,
  restoreNotices,
  restoreStatements,
  snapshotBlock,
} from "./harness-postgres";
import { dispatchProcesses, harnessProcessCount, serversHaveTestHooks } from "./harness-processes";
import { measured } from "./measure";
import { recordedMigrationRegclassSql, scanMigrationTableCreators } from "./migration-tables";
import { controlPort, restoreProcesses, startProcess, stopProcess } from "./process-control";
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
  "workflow_merge_inclusions",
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
  "ci_repair_outbox",
  "ci_repair_looks",
  "ci_repair_passes",
  "ci_repair_turns",
  "ci_loss_recovery",
  "ci_loss_interior_scan",
  "ci_head_evidence",
  "pull_request_event_window_checks",
  "pull_request_window_check_first_reads",
  "check_states_owed",
  "check_state_pull_scope_owed",
  "task_progress_owed",
  "user_issue_state",
  "user_agent_state",
  "podview_metric_cache",
  "user_agent_pin",
  "user_agent_read",
  "user_agent_reply_read",
  "user_agent_thread_dismissed",
  "user_agent_comment_thread_dismissed",
  "user_threads",
  "events",
  "session_titles",
  "issue_sessions",
  "issue_facts",
  "issue_facts_cursor",
  "issue_facts_computed",
  "issue_filings",
  "refs",
  "text_links",
  "messages",
  "message_send_request_keys",
  "broadcasts",
  "comment_fallback_copies",
  "comments",
  "kept_delivery_expiries",
  "delivery_intents",
  "asks",
  "text_editions",
  "doc_checkpoints",
  "doc_snapshots",
  "doc_updates",
  "doc_room_state",
  "artifact_versions",
  "artifact_version_forms",
  "artifact_version_pass_owed",
  "artifacts",
  "issue_external_links",
  "issues",
  "issue_continuations",
  "issue_folds",
  "issues_never_appended",
  "projects",
  "project_rank_orders",
  "project_repository_ids",
  "core_outage_items",
  "delivery_rank_issue_revisions",
  "delivery_rank_project_revisions",
  "delivery_rank_order_wakes",
  "people",
  "person_nodes",
  "person_node_hours",
  "person_node_notes",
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
  "search_items_unwritten",
  "search_item_lengths",
  "file_text_search_owed",
  "search_term_queue",
  "document_search",
  "search_records",
  "embeddings",
  "embedding_window_states",
  "embedding_window_membership_owed",
  "embeddings_write_counts",
  "meaning_vectors_owner_repairs",
  "meaning_vectors_repeat_queue",
  "embedding_queue",
  "search_upkeep_marks",
  "search_upkeep_mark_texts",
  "search_upkeep_enqueues",
  "search_upkeep_counts",
  "search_upkeep_issues",
  "search_upkeep_window_ages",
  "reference_excerpt_backoff",
  "reference_excerpt_freshness",
  "reference_excerpt_owed",
  "refs_forms_owed",
  "table_copy_open",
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
  "request_invocations",
  "session_moves",
  "session_owners",
  "session_projects",
  "session_reached_projects",
  "route_roster",
  "access_groups",
  "access_losses",
  "machine_login_revocations",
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
  "github_send_allowances",
  "github_connections",
  "github_pending_links",
  "github_repository_generations",
  "github_repository_visibility",
  "github_reader_proofs",
  "github_snippet_files",
  "github_snippet_refs",
  "github_read_claims",
  "pull_request_commit_read_heads",
  "pull_request_link_reads",
  "pull_request_moves_owed",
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
  "repository_default_branches",
  "repository_default_branch_read_retries",
  "workflow_task_pending_ci_failures",
  "workflow_task_readiness_base_tips",
  "workflow_task_return_refusals",
  "merge_window_stack_lending",
  "merge_window_verdicts",
  "merge_window_readiness_check_runs",
  "merge_window_readiness_policy_fences",
  "check_run_verdicts",
  "merge_group_cancel_calls",
  "merge_group_cancel_events",
  "merge_group_cancel_runs",
  "outbox_role_copy_expiries",
  "event_recipients",
  "event_recipients_written",
  "event_recipients_catch_up",
  "event_delivery_state",
  "event_delivery_queue",
  "event_delivery_publications",
  "delivery_intents",
  "outbox_role_undelivered_notes",
  "event_horizon",
  "graph_backfill_horizon",
];

const tablesIfPresent = [
  "search_coverage_issues",
  "embedding_issue_sources",
  "agent_activity",
  "agent_roster",
  "agent_roster_state",
  "user_agent_unread",
  "question_document_removals",
  "session_tuple_marks",
  "graph_copies_run",
  "github_repository_observations",
  "pull_request_item_claim_marks",
  "pull_request_item_heads",
  "pull_request_items",
  "live_undelivered_marks_owed",
  "session_use_restore_jobs",
  "session_use_waiting",
  "session_use_propagation",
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
  "merge_bot_build_journal",
  "merge_bot_first_readiness",
  "merge_bot_groups",
  "merge_bot_judgements",
  "merge_bot_marks",
  "merge_bot_outcome_claims",
  "merge_bot_outcomes",
  "merge_bot_queue_reads",
  "merge_bot_run_causes",
  "merge_bot_staging_prefixes",
  "merge_bot_staging_pushes",
  "merge_bot_staging_cancels",
  "merge_bot_staging_left",
  "merge_bot_target_report_chunks",
  "merge_bot_tells",
  "merge_bot_staging_claims",
  "merge_bot_tree_claims",
  "merge_bot_tree_checks",
  "merge_bot_stagings",
  "merge_bot_runner_event_failures",
  "merge_bot_runner_events_parked",
  "merge_bot_runner_events",
  "merge_bot_runner_event_positions",
  "pull_request_commit_read_heads",
];

let migrationCreators: ReadonlyMap<string, bigint> | undefined;

function recordedTables(names: readonly string[]): string {
  migrationCreators ??= scanMigrationTableCreators();
  return recordedMigrationRegclassSql(names, migrationCreators);
}

function presentTables(names: readonly string[]): string {
  return `ARRAY(
            SELECT to_regclass(present.table_name)
              FROM unnest(ARRAY[${names.map(sqlLiteral).join(", ")}]::text[]) AS present(table_name)
              WHERE to_regclass(present.table_name) IS NOT NULL)`;
}

function truncated(): string {
  return `WITH RECURSIVE truncated(rel) AS (
          SELECT unnest(${recordedTables(tables)} || ${presentTables(tablesIfPresent)})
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
    table: "comment_parties_cursor",
    set: "direct_session_id = DEFAULT, created_at = DEFAULT, id = DEFAULT",
  },
  {
    table: "podview_metric_refreshes",
    set: "attempted_at = '-infinity', held_until = '-infinity'",
  },
  { table: "search_upkeep_state", set: "marking = true, activated_at = NULL" },
  {
    table: "artifact_version_pass_sweep",
    set: "after_artifact = NULL, marked = 0, finished_at = now(), left_rows = NULL, left_at = NULL",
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
  "the record that a one-time fill is done or still owed, which its migration inserts: without it the fill stops for good and its readers stay on their slow path (internal/dispatch/api/search/leased_fill.go)";
const keptFillOwed = "holds a fill still owed, which the fill deletes when it ends";
const keptCoverageCounts =
  "the search coverage counts (migration 20261124011834): until the database switches to search upkeep, the reset's own deletes fire their triggers, which write the minus deltas the next fold adds to the counts, so the counts come out equal to the emptied tables; a delete of either would leave the counts holding the rows this reset removed. Once it has switched (search_upkeep_switched), those triggers write nothing, and no server folds or reads either table";
const keptWordCounts =
  "the search word counts and their list (migration 20261219040000_search_word_counts): the reset's own delete of search_items fires the counts' three statement triggers, which take each project's counts down by the rows it removed, so search_word_counts comes out empty and each project's row of search_word_projects holds no item and its place on the list as before, which the triggers and the walk split by its cursor (search_word_counts_hold); a delete of either in the same statement would meet the triggers' changes as counts below zero, and the triggers would list every such project again and log a warning for it";
const keptQuestionRevisions =
  "a key's kept question-map revision (migration 20261203165018_question_map_revisions): the sum of the key's rows, which rises with each write of what the key names and keeps rising from where it stood when the key is deleted and taken again, as the next scenario takes an issue key or a project key again, since no row is deleted but by a fold. A reader holding a question-map tag, as a page an earlier scenario left open can, is answered unchanged while the revisions the tag holds stand (internal/dispatch/api/graph/question_map_etag.go): emptied, a key taken again would count up from 0 through the revisions an earlier scenario's tag holds";
const keptAskCounts =
  "the kept ask counts and the marks and pending rows that say which of them no longer hold (migration 20261221015400_backlink_counts): the reset empties each of the twelve tables the count reads by DELETE, never TRUNCATE (the closure's deletes, and storeDeletes for graph_nodes and graph_tuples), and each DELETE fires that table's statement or row marking trigger (ENABLE ALWAYS), which marks each ask the deleted rows name or leaves a pending row that reaches it, so each count the reset changes is marked, a read answers it live, and the server's worker counts it again; a delete here would take the marks the reset wrote and leave a count of the rows it removed standing as exact, and the guards refuse any delete but the worker's (internal/dispatch/refs/kept_counts.go)";
const keptWorkflowStepOrder =
  "the projection of step runs and their counts: the reset deletes the workflow nodes and tuples, and their triggers empty the projection. Deleting it in that same statement would interfere with those triggers";
/**
 * A table the reset keeps, why, and what a block's restore does with it (e2e/harness-postgres.ts,
 * restoreStatements), which follows from the triggers that write it:
 * - `restored`: an ordinary trigger of a table the restore puts back writes it. The restore runs
 *   under session_replication_role = replica, where no ordinary trigger fires, so the snapshot
 *   holds this table too and the restore puts it back with the rest.
 * - `fires`: only ENABLE ALWAYS (or REPLICA) triggers write it, and they fire under the restore's
 *   role too, so the restore's own deletes and loads keep it as the reset's do. An ordinary
 *   trigger that only touches its keys (restampedKeys, e2e/harness-postgres.ts) gives it no class:
 *   the restore makes that touch itself.
 * - `server`: no trigger of a table the restore puts back writes it: the server or a migration
 *   writes it, never a scenario, and the restore leaves it as it stands.
 * block-state.e2e.ts's first row reads each class from the catalog of the migrated schema
 * (snapshotCatalogFaults, below) and fails on one that differs.
 */
interface Kept {
  readonly class: KeptClass;
  readonly reason: string;
}

const kept: Readonly<Record<string, Kept>> = {
  row_security_switch: {
    class: "server",
    reason:
      "whether an operator has turned the row policies on (migration 20261229080402), one row that its migration inserts and a trigger keeps: without it every request would run under the policies (dispatch_role_for_build)",
  },
  dashboard_builds: { class: "server", reason: keptBuildAssets },
  dashboard_assets: { class: "server", reason: keptBuildAssets },
  dashboard_build_assets: { class: "server", reason: keptBuildAssets },
  server_processes: {
    class: "server",
    reason:
      "the registry of live server processes (migration 0135): a process registers once, at boot, and GET /api/v2/dashboard-builds reads the builds the live ones serve from it",
  },
  server_process_excerpts_owed_by_document: {
    class: "server",
    reason:
      "each live server process's registration that it reads the excerpts a document owes from reference_excerpt_owed (migration 20261205112557), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, and each version that owes its document would also set every mention row null (internal/dispatch/processes)",
  },
  server_process_fence_protocols: {
    class: "server",
    reason:
      "each live server process's registration that it checks the Legion fence (migration 20261202165325), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before the fence, and every raise of a fence would answer 503 FENCE_NOT_CHECKED (internal/dispatch/processes)",
  },
  server_process_keyword_spec_vectors: {
    class: "server",
    reason:
      "each live server process's registration of how it reads the keyword table's issue versions (migration 20261202072449), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, and the keyword table's pass would narrow nothing (internal/dispatch/processes)",
  },
  server_process_rank_lock_order: {
    class: "server",
    reason:
      "each live server process's registration that it takes the owner locks of a board move between equal neighbours before it tries the rank keys (migration 20261217112819), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, and each move between equal neighbours would answer 409 RANK_CONTENDED (internal/dispatch/processes)",
  },
  server_process_search_upkeep: {
    class: "server",
    reason:
      "each live server process's registration that it does search upkeep after the writer's commit (migration 20261224030139), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, and the fleet gate would hold search upkeep's queue and counts off (internal/dispatch/upkeep, gate.go)",
  },
  search_upkeep_window_slots: {
    class: "restored",
    reason:
      "one row for each slot that a writer of an issue or a window owner has taken, which it writes to hold the slot until it commits (search_upkeep_touch_slots): the rows name nothing a scenario wrote, and the reset's own deletes take slots again, so emptying them would only add a delete pass",
  },
  search_upkeep_switched: {
    class: "restored",
    reason:
      "the permanent record that search upkeep was activated here, which a trigger writes with search_upkeep_state's activation (search_upkeep_has_switched): it says that an embedding or a coverage count of the older shape can lack later writes, which stays true after a reset, and a trigger writes it once",
  },
  embedding_window_membership_repair: {
    class: "server",
    reason:
      "the one progress row of the repair of inherited windows, which its migration inserts: the reset deletes each owner and its debt together, so a finished repair stays finished, and emptied, the repair would find no row to read",
  },
  server_process_mergeable_barriers: {
    class: "server",
    reason:
      "each live print server process's mergeability cutoff (migration 20261210080924), written with its server_processes row at boot and kept with it (internal/dispatch/processes)",
  },
  server_process_version_forms: {
    class: "server",
    reason:
      "each live server process's registration that it reads delta rows (migration 20261222010750), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, which reads a delta row as a file version (internal/dispatch/processes)",
  },
  workflow_task_readiness_repositories: {
    class: "server",
    reason:
      "the repositories each live server process's GitHub readiness reader watches, which it writes at boot from DISPATCH_MERGE_WINDOW_REPOS (cmd/dispatch/startup_database.go), keyed by no row a scenario writes: emptied, no readiness would be owed and no base tip advanced for a watched repository until a process restarted",
  },
  server_build_announcements: {
    class: "server",
    reason:
      "the one announcement of each build the whole fleet serves, a row each time the commit every live server process serves changes (internal/dispatch/startup/started.go): the fleet's, not a scenario's",
  },
  duty_holds: {
    class: "server",
    reason:
      "a live process's leases: a renewal that finds no row drops the hold (internal/dispatch/duty/hold.go), and the claim on a read of GitHub, which the read deletes when it ends, and which lapses after 35 seconds if its process dies first",
  },
  duty_lease_generations: {
    class: "server",
    reason:
      "a live holder's generation of its lease, keyed by no row a scenario writes: with its row gone, every fenced write of that holder is refused (internal/dispatch/duty/fence.go)",
  },
  duty_passes: {
    class: "server",
    reason:
      "the period each leased loop of a live process last served, keyed by no row a scenario writes",
  },
  ci_reconcile_passes: {
    class: "server",
    reason:
      "the deleted CI reconcile's past passes, which no process writes now and the ci-reconcile passes routes read, keyed by no row a scenario writes",
  },
  ci_event_positions: {
    class: "server",
    reason:
      "a live process's position on its CI-lane durable (migration 20261222141718_ci_check_runs), keyed by no row a scenario writes: emptied, the intake's next gap check would read the stream it already read as one it never read",
  },
  ci_event_projections: {
    class: "server",
    reason:
      "the highest handler version of each CI-lane kind that a live process recorded (migration 20261222141718_ci_check_runs), keyed by no row a scenario writes: emptied, the next bind would record each one again",
  },
  embedder_active: {
    class: "server",
    reason: "a live process's embedder, keyed by no row a scenario writes",
  },
  embeddings_rate_limit: {
    class: "server",
    reason:
      "the embedder's token bucket, which the migration seeds and the server only updates (internal/dispatch/embedqueue/queue.go, reserveTokens)",
  },
  search_items_bm25_terms_fill: { class: "server", reason: keptFillRecord },
  workflow_step_order: { class: "fires", reason: keptWorkflowStepOrder },
  workflow_step_groups: { class: "server", reason: keptWorkflowStepOrder },
  workflow_step_counts: { class: "server", reason: keptWorkflowStepOrder },
  workflow_step_fill: {
    class: "server",
    reason:
      "the singleton that migration inserts to track the step order fill. Readiness requires this row to say the fill is done",
  },
  workflow_task_attempt_keys_fill: {
    class: "server",
    reason:
      "the singleton that migration inserts to track the attempt key fill. Readiness requires this row to say the fill is done",
  },
  anchor_artifact_spelling_fill: {
    class: "server",
    reason:
      "the anchor spelling fill's one row (migration 20261228205500), its counts and its done state, which its migration inserts: without it the fill stops for good (docs.ErrAnchorArtifactSpellingFillGone), and an anchor whose document id is spelled in a legacy form stays outside every reader of that document's anchors",
  },
  file_text_backlog_turn: {
    class: "server",
    reason:
      "the one turn the file text extractor's backlog lanes share, which its migration inserts and the server only updates: without it no lane takes a turn, so no file of the backlog is read (internal/dispatch/store/file_text.go)",
  },
  meaning_vectors_fill: {
    class: "server",
    reason:
      "the meaning-vector fill's one row (migration 20261212052520), its cursor and its done and paused state, which its migration inserts: without it the fill stops for good (store.ErrMeaningVectorsFillProgressGone) and no partition gets its index, since the index build reads it first (internal/dispatch/store/meaning_vectors_indexes.go)",
  },
  meaning_vectors_residency: {
    class: "server",
    reason:
      "which meaning graphs a prewarm pass read into shared buffers, one row for each graph, and the epoch of the server start it read them in (migrations 20261221080933 and 20261223070100): a reset leaves shared buffers as they are, and an emptied record would make every search leave out each large document or comment slice, marked meaning_partial, and walk each large issue, ask or message slice cold, until the next pass reads every graph again (internal/dispatch/api/search/searchkit/meaning_vectors_residency.go)",
  },
  meaning_vectors_stale_sweep: {
    class: "server",
    reason:
      "the one row of the sweep of vector copies an earlier release left unreadable (migration 20261222230009), its cursor and whether it is done, which its migration inserts: without it each maintenance pass's sweep fails on its first read (internal/dispatch/store/meaning_vectors_stale_sweep.go)",
  },
  meaning_vectors_residency_epochs: {
    class: "server",
    reason:
      "the epoch of the server start meaning_vectors_residency's rows were read in (migration 20261221080933), kept with them for the same reason",
  },
  moved_posts_copy: {
    class: "server",
    reason:
      "the one row of the moved posts' copy (migration 20261230200110), which its migration inserts and a release pass moves: without it readiness finds no copy that is done, and a process started later serves nothing (internal/dispatch/readiness)",
  },
  session_projects_filled: { class: "server", reason: "marks a fill done" },
  table_copies: {
    class: "server",
    reason:
      "one row for each one-time copy of an old table into a new one, which the copy's migration inserts (migrations 20270101055100, 20270102062000 and 20270102062100): without it the copy's job has nothing to do, and the foreign key of table_copy_open refuses a save that marks an item there",
  },
  task_run_starts_fill_unreadable: {
    class: "server",
    reason:
      "the versions an earlier release's task run starts fill could not read, which this release neither reads nor writes; a reset empties the versions they name, so they name nothing a scenario writes",
  },
  text_tree_rebuild: {
    class: "server",
    reason: "records the hourly display-tree fill of each version",
  },
  text_tree_builds: {
    class: "server",
    reason:
      "each serving build records its display-tree version and latest start at boot; retention needs those records across resets",
  },
  schema_migrations: {
    class: "server",
    reason: "the schema's own rows: boot applies every version it does not hold",
  },
  release_pass_receipts: {
    class: "server",
    reason:
      "written only by release passes, at a step-off boot or by `migrate`, never by a scenario, as schema_migrations is written only by migrations: a reset empties the rows the passes work on, so nothing is owed after it, and emptied it would hold `migrate wait`, and a step-on process started without a migrate run, at not ready where DISPATCH_PARENT_STATUS_RULE_PROJECTS lists a project (internal/dispatch/readiness)",
  },
  search_word_counts: { class: "restored", reason: keptWordCounts },
  search_word_projects: { class: "restored", reason: keptWordCounts },
  text_trees: {
    class: "server",
    reason:
      "a cache keyed by the text's own SHA-256, which answers the same text with the same tree whoever wrote it (internal/dispatch/pmdoc/display_json.go)",
  },
  comment_watermarks: {
    class: "fires",
    reason:
      "its deferred triggers on comments write a list's row again at the reset's commit, so a delete here would not hold; the comment list's validator hashes the issue's created_at for that reason (internal/dispatch/api/core/conversationkit/comment_queries.go)",
  },
  comment_list_marks: {
    class: "fires",
    reason:
      "its deferred triggers on comments write a comment's mark again at the reset's commit, as they write comment_watermarks, so a delete here would not hold; a list a server kept is built whole again for an issue under a key taken again, since its created_at differs (internal/dispatch/api/core/conversationkit/comment_list_rows.go)",
  },
  backlink_counts: { class: "server", reason: keptAskCounts },
  backlink_marks: { class: "fires", reason: keptAskCounts },
  backlink_pending: { class: "fires", reason: keptAskCounts },
  backlink_count_epochs: {
    class: "server",
    reason:
      "the kept ask counts' one epoch row, which its migration inserts and the storage identity hashes (migration 20261221015400_backlink_counts): emptied, the identity would be empty and every ask read would count live from then on, and its guard refuses any write but the worker's rise",
  },
  question_document_revisions: { class: "restored", reason: keptQuestionRevisions },
  question_owner_revisions: { class: "restored", reason: keptQuestionRevisions },
  question_project_revisions: { class: "restored", reason: keptQuestionRevisions },
  question_version_revisions: {
    class: "restored",
    reason:
      "a document version's kept markdown stamp (migration 20261203165018_question_map_revisions), which rises with each write of the version and keeps rising from where it stood when the version's number is written again after its delete, since no row is deleted but by a fold. The server's process-wide parsed-blocks cache keeps each version it parsed beside its stamp and answers that version from the cache at an equal stamp (internal/dispatch/refs/question_blocks_cache.go), and it outlives the reset: emptied, a version written again would count up from 0 to the stamp the cache holds for the blocks of the version deleted",
  },
  outbox_kept_expiry_cursor: {
    class: "server",
    reason:
      "a cursor over the NATS stream, which a bus run keeps across every reset (e2e/harness-bus.ts): emptied, the next read would start at the stream's first notice and record it against the restarted event ids",
  },
  block_index_event_cursors: {
    class: "server",
    reason:
      "keeps this build's cursor row across resets. Without that row, cursor initialization starts at a proven horizon and can skip events written after the reset (internal/dispatch/docs/block_index_roll.go)",
  },
  // kept for one release: one-source-ref-repair
  refs_one_source_seed_cursor: {
    class: "server",
    reason: "the forms duty owns this cursor. Resetting it would restart the stored-edge repair.",
  },
  qualified_need_legacy_instances: {
    class: "server",
    reason:
      "each live process below block schema 25, written by the trigger on its server_processes registration (migration 20261228190652_qualified_need_activation) and kept with that row: the deployer's fence compares its own inventory with this list, and no row of it is a scenario's",
  },
  qualified_need_activation: {
    class: "server",
    reason:
      "the one rollout row of the qualified-need floor, which its migration inserts (20261228190652): emptied, begin_qualified_need_activation would update no row and answer null for every fence, and qualified_need_fleet_shares_graph would read the fleet as never activated",
  },
};

const keptIfPresent: Readonly<Record<string, Kept>> = {
  search_coverage_counts: { class: "restored", reason: keptCoverageCounts },
  search_coverage_deltas: { class: "restored", reason: keptCoverageCounts },
  index_build_declarations: {
    class: "server",
    reason:
      "the runner's declaration of each marked build it recorded, built or owed, which the step writes in the transaction that records the build's version (internal/dispatch/store/index_builds.go), and the version-zero row of a search or meaning-vector build's first try or of the meaning graphs' queue (internal/dispatch/store/background_first_try.go): rows of the schema, as schema_migrations' are; emptied, the database would keep each version and lose the declarations every server's overdue check reads, and no boot writes a step's row again, since it applies no version it holds, while a first try's row would come back with a later time",
  },
  agent_activity_fill: { class: "server", reason: keptFillOwed },
  user_agent_unread_fill: { class: "server", reason: keptFillOwed },
  agent_sessions: {
    class: "server",
    reason:
      "each session's project and users (migration 20261229080001): a live server remembers in memory that it recorded a use, so a session whose row is deleted and that repeats the same use gets no row again (internal/dispatch/api/core/sightkit/session_use.go)",
  },
  key_fills: {
    class: "server",
    reason:
      "how far the key fill has come in each table (migration 20261229080201): without a table's row, triggers leave rows without keys for a fill that has already ended",
  },
  key_fill_control: {
    class: "server",
    reason:
      "the key fill's one row, its pause and pace, which its migration inserts (migration 20261229080302): without it the fill stops (store.ErrKeyFillsGone)",
  },
  session_history_complete: {
    class: "server",
    reason:
      "from when the record of session uses is complete (migration 20261229080204): an operator sets it by hand, and no scenario writes it",
  },
  server_process_session_recording: {
    class: "server",
    reason:
      "each live server process's registration that it records session uses (migration 20261229080304), written with its server_processes row at boot and kept with it: emptied, every live process would read as a build before it, and the key fill could not start (internal/dispatch/processes)",
  },
  session_use_state: {
    class: "server",
    reason:
      "the session-use record's one row, which its migration inserts: without it every read of the record fails and no use gets a number",
  },
  session_use_census: {
    class: "server",
    reason:
      "the session census's one row, which its migration inserts: without it the census never ends, and ReadSessionUseState, which joins it to session_use_state, finds no row",
  },
  session_use_broker_records: {
    class: "server",
    reason:
      "the broker's numbered rows: session_use_state keeps the newest number held, and the broker sends only later rows, so an emptied row does not come back",
  },
  session_use_historical_accounts: {
    class: "server",
    reason:
      "the projects of each account that a kept broker row names, gathered over time: the broker sends only those of now, so an emptied row loses the earlier ones",
  },
  session_use_own_records: {
    class: "server",
    reason:
      "Dispatch's own numbered rows: the hub's list names those the broker has not confirmed, so an emptied row reads as lost in a restore and can close its session",
  },
  session_use_floor_losses: {
    class: "server",
    reason:
      "the rows asked of the broker: it repeats its answer until Dispatch accepts it, and Dispatch refuses an answer to a row that is not here",
  },
  session_use_closures: {
    class: "server",
    reason:
      "the sessions closed for good: agent_sessions keeps restore_closed, and a replayed closing is not applied again",
  },
  session_use_sessions: {
    class: "server",
    reason:
      "the sessions that the census, a use, a broker batch or the waiting job entered, with their seals: session_use_census keeps that it is complete, so an emptied list reads as every session sealed",
  },
  github_repository_identity_cursor: {
    class: "server",
    reason:
      "the repository identity resolver's one cursor row, which its migration inserts: without it every later page of names stops",
  },
};

export const keptTables: readonly string[] = Object.keys(kept);

export const keptIfPresentTables: readonly string[] = Object.keys(keptIfPresent);

export const keptClasses: Readonly<Record<string, KeptClass>> = Object.fromEntries(
  [...Object.entries(kept), ...Object.entries(keptIfPresent)].map(([table, entry]) => [
    table,
    entry.class,
  ])
);

export const restoredKeptTables: readonly string[] = keptTables.filter(
  (table) => kept[table]?.class === "restored"
);

const restoredIfPresent = keptIfPresentTables.filter(
  (table) => keptIfPresent[table]?.class === "restored"
);

// Tables of the reset's closure that the snapshot leaves out: ENABLE ALWAYS triggers on a table the
// restore puts back write every row of each, under the restore's replica role too, so the
// restore's own delete and load of that table rebuild it as the snapshot's rows say. A snapshot
// copy of one would meet the rows those triggers wrote, as a duplicate key.
const rebuiltByTriggers: Readonly<Record<string, string>> = {
  issue_folds:
    "each issue's key and title folded as q= reads them (migration 20261224090108_issue_folds), written by the ALWAYS triggers issue_folds_insert, _update, _delete and _truncate on issues",
  issues_never_appended:
    "the keys of the issues whose last_seq is 0 (migration 20261224163837_issues_never_appended), written by the ALWAYS triggers issues_never_appended_insert, _update, _delete and _truncate on issues",
  table_copy_open:
    "the texts that text_links and text_editions do not have right yet (migrations 20270102062000_text_links and 20270102062100_text_editions): the ALWAYS triggers text_links_follow_insert, _update and _delete on refs, block_refs, comment_block_refs and ask_block_refs, and text_editions_follow on comment_block_state, ask_block_state, post_body_history and comment_block_texts, mark a text whose copy fails, whose copy could take too long for a save, or whose commit had used its half second for other texts, and take the mark away when a copy succeeds. The jobs text links copy and text editions copy mark texts and take marks away too",
  text_editions:
    "each wording of a comment or a question (migration 20270102062100_text_editions), written at the commit by the ALWAYS triggers text_editions_follow on comment_block_state, ask_block_state, post_body_history and comment_block_texts; a text that the restore takes back to an earlier edition stands in table_copy_open until the copy's job has built it",
  text_links:
    "each link of a document, a comment or a question (migration 20270102062000_text_links), written by the ALWAYS triggers text_links_follow_insert, _update and _delete on refs, block_refs, comment_block_refs and ask_block_refs, which read the whole text again at the commit, and by the job text links copy for each text that the triggers leave to it",
  workflow_task_attempt_keys:
    "each workflow task attempt's keys, which issue lists count and pick before they fetch the bodies (migration 20261229120045_workflow_task_attempt_keys), written by the ALWAYS triggers workflow_task_attempt_keys_insert, _update and _delete on workflow_task_attempts",
};

export const rebuiltTables: readonly string[] = Object.keys(rebuiltByTriggers);

export function snapshotSetQuery(): string {
  return `${truncated()},
      members(rel, row_locked, scenario) AS (
        SELECT rel, false, NULL::text FROM truncated
        UNION SELECT unnest(${recordedTables(rewrites.map((entry) => entry.table))}), false, NULL
${storeDeletes.map((entry) => `        UNION SELECT ${sqlLiteral(entry.table)}::regclass, false, ${sqlLiteral(entry.scenario)}`).join("\n")}
        UNION SELECT unnest(${recordedTables(rowLocked)}), true, NULL
        UNION SELECT unnest(${recordedTables(restoredKeptTables)}), false, NULL
        UNION SELECT unnest(${presentTables(restoredIfPresent)}), false, NULL)
      SELECT rel, row_locked, scenario FROM members
        WHERE rel <> ALL (${presentTables(rebuiltTables)})`;
}

/**
 * The catalog's reading of the snapshot set, a line for each kept, kept-if-present and rebuilt
 * table, each touch of keys the restore makes again, and each notice, and a fault for each way the
 * lists above differ from it: a kept table whose declared class is not the one its writers give
 * it, a table both ordinary and ALWAYS triggers write, a member of the set an ALWAYS or REPLICA
 * trigger writes during the restore, a rebuilt table that is a member or that no ALWAYS trigger
 * alone writes, an ordinary trigger's touch of the keys of a table outside the set that
 * restampedKeys (e2e/harness-postgres.ts) misses or names no trigger making, and a notice
 * restoreNotices (e2e/harness-postgres.ts) misses, holds with no trigger sending it, or sends for
 * other tables than those whose ordinary triggers send it.
 */
export async function readSnapshotClasses(): Promise<{
  readonly lines: readonly string[];
  readonly faults: readonly string[];
}> {
  const reading = await readSnapshotCatalog(snapshotSetQuery());
  const present = new Set(
    (await sql(`SELECT name::text FROM unnest(${presentTables(keptIfPresentTables)}) name`))
      .split("\n")
      .filter((name) => name !== "")
  );
  const lines: string[] = [];
  const faults: string[] = [];
  for (const [label, entries] of [
    ["KEPT", kept],
    ["KEPT-IF-PRESENT", keptIfPresent],
  ] as const) {
    for (const [table, entry] of Object.entries(entries)) {
      if (label === "KEPT-IF-PRESENT" && !present.has(table)) {
        lines.push(`${label} ${table}: absent from this schema, declared ${entry.class}`);
        continue;
      }
      const writers = reading.written.get(table);
      const enabled = writers?.enabled ?? "";
      const read: KeptClass = enabled.includes("O")
        ? "restored"
        : /[AR]/u.test(enabled)
          ? "fires"
          : "server";
      const by = writers?.by ?? "no trigger of the set writes it";
      lines.push(`${label} ${table}: catalog ${read}, declared ${entry.class} (${by})`);
      if (read !== entry.class) {
        faults.push(`${table} is declared ${entry.class}, the catalog's class is ${read} (${by})`);
      }
      if (enabled.includes("O") && /[AR]/u.test(enabled)) {
        faults.push(`${table} is written by ordinary and by ALWAYS or REPLICA triggers (${by})`);
      }
    }
  }
  for (const [table, writers] of reading.written) {
    if (reading.members.has(table) && /[AR]/u.test(writers.enabled)) {
      faults.push(
        `MEMBER-WRITTEN ${table}, a table of the snapshot set, is written by ${writers.by}`
      );
    }
  }
  for (const table of rebuiltTables) {
    const writers = reading.written.get(table);
    lines.push(`REBUILT ${table}: ${writers?.by ?? "no trigger of the set writes it"}`);
    if (reading.members.has(table)) faults.push(`${table} is rebuilt by triggers, yet a member`);
    if (!writers?.enabled.includes("A")) {
      faults.push(`${table} is rebuilt by triggers, yet no ALWAYS trigger of the set writes it`);
    }
    if (writers?.enabled.includes("O")) {
      faults.push(
        `${table} is rebuilt by triggers, yet an ordinary trigger writes it (${writers.by})`
      );
    }
  }
  // A member's keys come back with its rows; the keys of any other table an ordinary trigger
  // touches come back only where the restore makes the same touch again: the same source, column
  // and join (restampTouch).
  const makes = (entry: (typeof restampedKeys)[number], writer: string): boolean =>
    writer.startsWith(`${entry.source}.`) && writer.endsWith(restampTouch(entry));
  for (const [table, writers] of reading.written) {
    if (reading.members.has(table)) continue;
    for (const by of writers.by.split(" ").filter((writer) => writer.includes(":K("))) {
      if (!restampedKeys.some((entry) => entry.table === table && makes(entry, by))) {
        faults.push(
          `${by} touches the keys of ${table}, and restampedKeys makes no such touch of them`
        );
      }
    }
  }
  for (const entry of restampedKeys) {
    const by = (reading.written.get(entry.table)?.by ?? "")
      .split(" ")
      .filter((writer) => makes(entry, writer));
    lines.push(
      `KEYS ${entry.table}${restampTouch(entry)} for ${entry.source}: ${by.join(" ") || "no touch"}`
    );
    if (by.length === 0) {
      faults.push(
        `restampedKeys touches the keys of ${entry.table} for ${entry.source}${restampTouch(entry)}, and no ordinary trigger of ${entry.source} makes that touch`
      );
    }
  }
  // Each notice's tables, as restoreNotices names them: the restore sends a notice only where its
  // snapshot holds one of them.
  const declared = new Map(
    restoreNotices.map((notice) => [
      `${notice.channel} ${notice.payload}`,
      ("from" in notice ? [notice.from] : [...notice.tables]).sort().join(" "),
    ])
  );
  const sent = new Set<string>();
  for (const notice of reading.notices) {
    if (notice.channel === undefined) {
      faults.push(
        `pg_notify(${notice.call}) names its channel by no string literal (${notice.by})`
      );
      continue;
    }
    const key = `${notice.channel} ${notice.payload}`;
    sent.add(key);
    lines.push(`NOTICE ${key} (${notice.by})`);
    const named = declared.get(key);
    // notice.by names each trigger that sends it as <table>.<trigger>.
    const tables = [...new Set(notice.by.split(" ").map((by) => by.split(".")[0] ?? ""))]
      .sort()
      .join(" ");
    if (named === undefined) {
      faults.push(`restoreNotices misses pg_notify(${notice.call}), which ${notice.by} send`);
    } else if (named !== tables) {
      faults.push(
        `restoreNotices sends ${key} for the tables ${named}, and the ordinary triggers that ` +
          `send it are on ${tables}`
      );
    }
  }
  for (const key of declared.keys()) {
    if (!sent.has(key)) {
      faults.push(`restoreNotices holds ${key}, which no ordinary trigger of the set sends`);
    }
  }
  return { faults, lines };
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
        -- No copy of this block after each line it raises: the server writes the statement after
        -- each message it ranks at log_min_error_statement (ERROR by default) or above, and in
        -- the server log's ranking LOG is above ERROR, so each LOG line below would be followed
        -- by the whole block. set_config's third argument makes the setting this transaction's
        -- alone, and the block is one transaction, so the next statement on the session logs as
        -- it did before. Only a superuser may set it (the harness's own Postgres signs in as
        -- one); a login that may not keeps the copies.
        BEGIN
          PERFORM set_config('log_min_error_statement', 'panic', true);
        EXCEPTION WHEN insufficient_privilege THEN
          NULL;
        END;
        -- No wait of this block has a bound of its own, whatever the session set: a table that is
        -- never let go ends the row at the row's own deadline, after the line naming its holders.
        PERFORM set_config('lock_timeout', '0', true);
        -- The foreign-key checks below are planned for the tables as they are now. A session
        -- keeps one generic plan for a query it ran five times, such as a foreign-key check of a
        -- delete, until something invalidates it, and a worker's psql is one session for the
        -- whole run: a plan kept from an earlier block, made when the tables held a few rows and
        -- a sequential scan was cheaper, would scan a table once for each row a delete after a
        -- large copy takes.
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
        -- The backends an earlier row left running: a row that met its deadline can leave its
        -- block running on the server, holding its table locks. Each harness psql opens its
        -- session under harnessApplicationName (e2e/psql.ts), and a worker runs one row at a time,
        -- whose first statement is this block, so every other backend under that name is one
        -- such. A terminate returns once its signal is sent; the lock loop below waits for the
        -- backend to let go of its locks as it ends.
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
        -- A server that removes the older search upkeep's tables takes search_upkeep_switched in
        -- EXCLUSIVE mode before any other table, so under this lock no table listed below goes.
        IF to_regclass('public.search_upkeep_switched') IS NOT NULL THEN
          LOCK TABLE public.search_upkeep_switched IN ROW SHARE MODE;
        END IF;
        ${parts.prelude}
        LOOP
          tries := tries + 1;
          -- A failed try rolls back this block, releasing every lock it took.
          BEGIN
            IF contended IS NOT NULL THEN
              -- PostgreSQL checks a wait for a deadlock after deadlock_timeout (1 s by default);
              -- this wait holds none of the tables' locks, since the failed try before it let go
              -- of every one, so no cycle can run through it.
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
        -- tables of rowLocked, which the deletes below empty too, take ROW EXCLUSIVE instead: the
        -- server builds each meaning_vectors partition's index with CREATE INDEX CONCURRENTLY,
        -- which waits for every older snapshot, and ACCESS EXCLUSIVE on the parent locks every
        -- partition, so the block and the build would each wait for the other.
        locked := targets || ${scopedTables()};`,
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

async function resetQuietDatabase(): Promise<void> {
  if (serversHaveTestHooks) {
    await quiesceDocuments();
    await resetDatabaseOnce();
    await quiesceDocuments();
    return;
  }
  const servers = dispatchProcesses.slice(0, harnessProcessCount);
  for (const server of servers) await stopProcess(server);
  try {
    await resetDatabaseOnce();
  } finally {
    for (const server of servers) await startProcess(server);
  }
}

export async function resetDatabase(): Promise<void> {
  if (
    serversHaveTestHooks &&
    harnessProcessCount === 2 &&
    !(process.env.DISPATCH_E2E_REUSE_SERVERS === "1" && controlPort() === undefined)
  ) {
    await restoreProcesses();
  }
  const resets = await Promise.allSettled([
    measured("reset-sql", resetQuietDatabase),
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

/**
 * Where `value` holds a value that JSON would not give back as it is - an instant, a Map or a Set,
 * a class instance or an array of a subclass, a function, a bigint, a symbol or a symbol key,
 * undefined, NaN, an infinity or -0, an array's hole or a property beside its elements, a property
 * that is not enumerable or is a getter, or a value that holds itself - the path to the first such
 * value; undefined where it is plain JSON throughout.
 */
function notPlainJson(
  value: unknown,
  path: string,
  within: Set<object> = new Set()
): string | undefined {
  if (value === null || typeof value === "string" || typeof value === "boolean") return undefined;
  if (typeof value === "number") {
    if (!Number.isFinite(value)) return `${path} is ${value}`;
    return Object.is(value, -0) ? `${path} is -0` : undefined;
  }
  if (typeof value !== "object") return `${path} is of type ${typeof value}`;
  if (within.has(value)) return `${path} holds itself`;
  const array = Array.isArray(value);
  const prototype: unknown = Object.getPrototypeOf(value);
  if (
    array ? prototype !== Array.prototype : prototype !== Object.prototype && prototype !== null
  ) {
    const made = typeof value.constructor === "function" ? value.constructor.name : "";
    return `${path} is ${made === "" ? "no plain object" : `a ${made}`}`;
  }
  within.add(value);
  try {
    // JSON writes an array's elements alone and an object's enumerable string keys alone, and it
    // calls a getter each time it writes: any other own property would give two values one text.
    // An element's key is a canonical index below the length; a key such as "4294967295" reads as
    // a number but is no index, so it is a property beside the elements.
    for (const key of Reflect.ownKeys(value)) {
      if (typeof key === "symbol") return `${path} has a symbol key`;
      if (array && key === "length") continue;
      if (array && !(/^(?:0|[1-9][0-9]*)$/u.test(key) && Number(key) < value.length)) {
        return `${path} has the property ${JSON.stringify(key)} beside its elements`;
      }
      const at = array ? `${path}[${key}]` : `${path}.${key}`;
      const property = Object.getOwnPropertyDescriptor(value, key);
      if (property === undefined || !("value" in property)) return `${at} is a getter`;
      if (!property.enumerable) return `${at} is not enumerable`;
      const fault = notPlainJson(property.value, at, within);
      if (fault !== undefined) return fault;
    }
  } finally {
    within.delete(value);
  }
  if (array) {
    for (let index = 0; index < value.length; index++) {
      if (!(index in value)) return `${path}[${index}] is a hole`;
    }
  }
  return undefined;
}

export function blockKey(seed: Pick<BlockSeed, "name" | "params">): {
  schema: string;
  title: string;
} {
  const fault = notPlainJson(seed.params, "params");
  if (fault !== undefined) {
    throw new Error(
      `The block ${JSON.stringify(seed.name)} has parameters that are not plain JSON (${fault}): ` +
        "its key is their JSON text, which would give two different values one key."
    );
  }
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
  const fault =
    ids === null || typeof ids !== "object" || Array.isArray(ids)
      ? "ids is no plain object"
      : notPlainJson(ids, "ids");
  if (fault !== undefined) {
    throw new Error(
      `The seed ${JSON.stringify(seed.name)} returned ids that are not plain JSON (${fault}): ` +
        "a plain object of strings, finite numbers, booleans, nulls, arrays and plain objects, " +
        "so no row can be given a copy."
    );
  }
  return JSON.parse(JSON.stringify(ids)) as Ids;
}

export function blockStates(harness: BlockStateHarness): BlockStates {
  const seeded = new Map<string, SeededIds>();
  const made = new Set<string>();
  return {
    async state<Ids extends SeededIds>(seed: BlockSeed<Ids>): Promise<Ids> {
      const { schema, title } = blockKey(seed);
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

export async function tablesTheResetMisses(): Promise<string[]> {
  const emptiedParents = recordedTables(rowLocked);
  const keptTables = `(${recordedTables(Object.keys(kept))} || array_remove(ARRAY[${Object.keys(
    keptIfPresent
  )
    .map((name) => `to_regclass(${sqlLiteral(name)})`)
    .join(", ")}]::regclass[], NULL))`;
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
