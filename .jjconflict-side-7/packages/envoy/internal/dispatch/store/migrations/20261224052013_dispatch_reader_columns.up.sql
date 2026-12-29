-- The read role dispatch_reader reads by column, and only the columns a migration grants it by
-- name. A column or a table that a later migration adds is unreadable to the role until that
-- migration grants it. Never grant a credential, a key, a token or its hash; store's
-- dispatch_reader_test.go names those columns in dispatchReaderNeverRead.
--
-- This migration grants every column of schema public that the read login read before, but the
-- token hashes, the GitHub and refresh tokens, the nonce of an unfinished GitHub link, the Web
-- Push endpoints and device keys, and merge_bot_stagings.first_failure, which 20261224115352
-- drops. schema_migrations is the runner's table, and the runner grants
-- its columns after each run (read_role.go). It ends each table grant and default privilege a
-- deployment gave the role. A deployment whose migration login cannot make roles makes the role
-- first, as the AWS bootstrap does.
--
-- A grant takes no lock that a read or a write of the table waits on. Rollback is an image
-- rollback: no build reads the role's grants.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    create role dispatch_reader nologin;
  end if;
exception when duplicate_object or unique_violation then
  null;
end
$$;

revoke all on all tables in schema public from dispatch_reader;
revoke all on all sequences in schema public from dispatch_reader;
alter default privileges revoke all on tables from dispatch_reader;
alter default privileges revoke all on sequences from dispatch_reader;
alter default privileges revoke all on functions from dispatch_reader;
alter default privileges revoke all on types from dispatch_reader;
alter default privileges revoke all on schemas from dispatch_reader;
grant usage on schema public to dispatch_reader;

-- A deployed database can run this migration after one with a higher number that drops a column or
-- a table named here, and before one with a lower number that makes one. A grant that names an
-- absent table or column fails and stops the release. So each table is granted only where it
-- stands, and each column that can be absent from a standing table only where the column does. What
-- comes later is unreadable until a later migration grants it.
-- projects.rank_order and messages.send_request_key stand only in a database that ran the first text
-- of 20261201141645 or of 20261204090404, which keeps the column that the carry of each copied out.
do $$
declare
  present text[];
begin
  if to_regclass('public.access_events_scrubbed') is not null then
    grant select (scrubbed_at) on public.access_events_scrubbed to dispatch_reader;
  end if;
  if to_regclass('public.access_group_members') is not null then
    grant select (group_name, person) on public.access_group_members to dispatch_reader;
  end if;
  if to_regclass('public.access_groups') is not null then
    grant select (created_at, name, owner) on public.access_groups to dispatch_reader;
  end if;
  if to_regclass('public.agent_read_tokens') is not null then
    grant select (created_at, expires_at, id, last_used_at, name, owner, prefix, revoked_at,
      scopes) on public.agent_read_tokens to dispatch_reader;
  end if;
  if to_regclass('public.agent_tokens') is not null then
    grant select (created_at, expires_at, id, last_used_at, name, owner, prefix, projects,
      revoked_at, scopes) on public.agent_tokens to dispatch_reader;
  end if;
  if to_regclass('public.answer_agreements') is not null then
    grant select (agreed_at, answer_at, answer_event_id, ask_id, login, session, token_id)
      on public.answer_agreements to dispatch_reader;
  end if;
  if to_regclass('public.applied_deliveries') is not null then
    grant select (applied_at, delivery_id, effect) on public.applied_deliveries to dispatch_reader;
  end if;
  if to_regclass('public.architecture_snapshots') is not null then
    grant select (commit, files, id, imported_at, project_key)
      on public.architecture_snapshots to dispatch_reader;
  end if;
  if to_regclass('public.architecture_sources') is not null then
    grant select (branch, created_at, created_by, enabled, id, installation_id, last_commit,
      last_error, last_sync_at, last_tree_sha, project_key, repo, succeeded_at)
      on public.architecture_sources to dispatch_reader;
  end if;
  if to_regclass('public.artifact_deletions') is not null then
    grant select (artifact_id, delete_count, deleted_at, deleted_by)
      on public.artifact_deletions to dispatch_reader;
  end if;
  if to_regclass('public.artifact_retirements') is not null then
    grant select (artifact_id, last_retired_at, retired_at, updates_through, versions_through)
      on public.artifact_retirements to dispatch_reader;
  end if;
  if to_regclass('public.artifact_reviews') is not null then
    grant select (actor, artifact_id, ask_id, carries_version, content_sha256,
      content_sha256_source, created_at, event_seq, id, kind, parent_issue_key, reason, state,
      version) on public.artifact_reviews to dispatch_reader;
  end if;
  if to_regclass('public.artifact_version_counts') is not null then
    grant select (artifact_id, version_count) on public.artifact_version_counts to dispatch_reader;
  end if;
  if to_regclass('public.artifact_version_forms') is not null then
    grant select (delta, delta_base, schema_version, text_form, text_length, text_sha256,
      version_id) on public.artifact_version_forms to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.artifact_version_forms') and attnum > 0 and not attisdropped);
  if 'task_run_starts' = any (present) then
    grant select (task_run_starts) on public.artifact_version_forms to dispatch_reader;
  end if;
  if to_regclass('public.artifact_versions') is not null then
    grant select (accepted_from, artifact_id, authors, content, created_at, doc_update_row,
      doc_update_version, document_token, head_version, id, markdown, mime, named, number,
      renamed_by_delete, renderer_version, search, sha256, size, summary)
      on public.artifact_versions to dispatch_reader;
  end if;
  if to_regclass('public.artifacts') is not null then
    grant select (created_at, created_by, id, is_primary, issue_key, kind, last_seq, name,
      project_key, ref_key, role, session_id, slug) on public.artifacts to dispatch_reader;
  end if;
  if to_regclass('public.ask_block_refs') is not null then
    grant select (ask_id, block_id, created_at, from_node, kind, source_seq, to_id, to_kind)
      on public.ask_block_refs to dispatch_reader;
  end if;
  if to_regclass('public.ask_block_state') is not null then
    grant select (ask_id, body_sha256, next_block, owed_at, revision, windows_owed_at)
      on public.ask_block_state to dispatch_reader;
  end if;
  if to_regclass('public.ask_block_texts') is not null then
    grant select (ask_id, block_id, revision, text) on public.ask_block_texts to dispatch_reader;
  end if;
  if to_regclass('public.ask_blocks') is not null then
    grant select ("position", ask_id, block_id, changed_at, changed_revision, created_at,
      excerpt, made_at, made_by, node_id, removed_at, text_sha256, type)
      on public.ask_blocks to dispatch_reader;
  end if;
  if to_regclass('public.ask_followers') is not null then
    grant select (ask_id, node_address, node_kind, session_id, since)
      on public.ask_followers to dispatch_reader;
  end if;
  if to_regclass('public.ask_rewrites') is not null then
    grant select (ask_id, asked_by, calls, draft, finished_at, first_text_at, heartbeat_at,
      instructions, original, question_message, reason, refined_at, run, started_at, state)
      on public.ask_rewrites to dispatch_reader;
  end if;
  if to_regclass('public.asks') is not null then
    grant select (anchor, answer, approval, artifact_id, asked_of, asked_of_at, asked_of_by,
      author, block_artifact_id, block_id, created_at, edited_at, handed_back_reply_id, id,
      issue_key, kind, multiple, node_address, node_kind, options, question, resolution, search,
      state, urgency, written_version) on public.asks to dispatch_reader;
  end if;
  if to_regclass('public.backlink_count_epochs') is not null then
    grant select (epoch, id) on public.backlink_count_epochs to dispatch_reader;
  end if;
  if to_regclass('public.backlink_counts') is not null then
    grant select (count, counted_at, definition, deltas, keys, storage, target_id, target_kind)
      on public.backlink_counts to dispatch_reader;
  end if;
  if to_regclass('public.backlink_marks') is not null then
    grant select (id, target_id, target_kind) on public.backlink_marks to dispatch_reader;
  end if;
  if to_regclass('public.backlink_pending') is not null then
    grant select (id, key, kind) on public.backlink_pending to dispatch_reader;
  end if;
  if to_regclass('public.block_grammar_owed') is not null then
    grant select (enqueued_at, id, kind) on public.block_grammar_owed to dispatch_reader;
  end if;
  if to_regclass('public.block_index_event_cursors') is not null then
    grant select (another_build_seen, build_commit, event_at, event_id, marking_rule,
      object_nodes_owed_at) on public.block_index_event_cursors to dispatch_reader;
  end if;
  if to_regclass('public.block_refs') is not null then
    grant select (artifact_id, block_id, created_at, created_version, from_node, kind,
      node_address, node_kind, source_seq, to_id, to_kind, to_types)
      on public.block_refs to dispatch_reader;
  end if;
  if to_regclass('public.branch_commits') is not null then
    grant select (branch, checked_at, on_branch, repo, sha)
      on public.branch_commits to dispatch_reader;
  end if;
  if to_regclass('public.broadcasts') is not null then
    grant select (author, body, created_at, delivery, id) on public.broadcasts to dispatch_reader;
  end if;
  if to_regclass('public.broker_revocations') is not null then
    grant select (done_at, email, generation, holder_subject, issuer, recorded_at, subject,
      tried_at) on public.broker_revocations to dispatch_reader;
  end if;
  if to_regclass('public.browser_principals') is not null then
    grant select (bound_at, email, issuer, run, signin_epoch, subject)
      on public.browser_principals to dispatch_reader;
  end if;
  if to_regclass('public.check_result_retractions') is not null then
    grant select (actor, created_at, event_seq, reason, result_id, session)
      on public.check_result_retractions to dispatch_reader;
  end if;
  if to_regclass('public.check_results') is not null then
    grant select (actor, carried_from, check_artifact_id, check_block_id, check_issue_key,
      check_program, check_sha256, check_subject, check_version, ci_absent, ci_superseded,
      ci_superseding_run_id, commit_repo, commit_sha, created_at, event_seq, excluded, failed,
      id, issue_key, negative_control, observed, role, run, screenshots, session, skipped,
      surface, verdict) on public.check_results to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.check_results') and attnum > 0 and not attisdropped);
  if 'attempt_id' = any (present) then
    grant select (attempt_id) on public.check_results to dispatch_reader;
  end if;
  if 'ran' = any (present) then
    grant select (ran) on public.check_results to dispatch_reader;
  end if;
  if 'request_id' = any (present) then
    grant select (request_id) on public.check_results to dispatch_reader;
  end if;
  if to_regclass('public.check_run_post_attempts') is not null then
    grant select (attempted_at, check_name, creates_run, head_sha, id, installation,
      observe_after, received_run_id, repo, success_held_until, unresolved)
      on public.check_run_post_attempts to dispatch_reader;
  end if;
  if to_regclass('public.check_run_verdicts') is not null then
    grant select (app_id, check_name, check_run_id, conclusion, confirmed, decision_revision,
      head_sha, posted_at, repo, summary_sha256, title)
      on public.check_run_verdicts to dispatch_reader;
  end if;
  if to_regclass('public.check_state_serials') is not null then
    grant select (basis_owed, issue_key, parent_verification_owed, serial, verification_serial)
      on public.check_state_serials to dispatch_reader;
  end if;
  if to_regclass('public.check_state_sets') is not null then
    grant select (check_artifact_id, checks, event_seq, head_sha, issue_key, pull_requests,
      repo, verification_serial) on public.check_state_sets to dispatch_reader;
  end if;
  if to_regclass('public.check_states') is not null then
    grant select (check_artifact_id, check_block_id, check_version, ci_case, event_seq,
      head_sha, issue_key, reason, repo, roles, state) on public.check_states to dispatch_reader;
  end if;
  if to_regclass('public.check_states_owed') is not null then
    grant select (due_at, failures, id, issue_key) on public.check_states_owed to dispatch_reader;
  end if;
  if to_regclass('public.ci_check_map_heads') is not null then
    grant select (commit_sha, map_id, read_seq, repo, updated_at)
      on public.ci_check_map_heads to dispatch_reader;
  end if;
  if to_regclass('public.ci_check_maps') is not null then
    grant select (app_id, apps, blob_sha, commit_sha, entries, id, imported_at, repo,
      status_creator_id, status_creator_login, workflows)
      on public.ci_check_maps to dispatch_reader;
  end if;
  if to_regclass('public.ci_check_runs') is not null then
    grant select (app_id, app_slug, body_omitted, check_run_id, check_suite_created_at,
      check_suite_id, completed_at, conclusion, delivery, first_delivery_at, first_stored_at,
      gone, head_sha, html_url, last_delivery_at, last_message_at, listed_attempt, name,
      output_summary, output_title, read_at, read_boundary, read_boundary_at,
      read_boundary_epoch, read_phase, read_status, repo, repository_id, started_at, status,
      stream_epoch, stream_seq, stub, unresolved, unresolved_at)
      on public.ci_check_runs to dispatch_reader;
  end if;
  if to_regclass('public.ci_check_suites') is not null then
    grant select (app_id, app_slug, body_omitted, check_suite_id, completed_attempt, conclusion,
      created_at, delivery, first_delivery_at, first_stored_at, gone, head_branch, head_sha,
      last_delivery_at, last_message_at, latest_check_runs_count, lists_pull_request,
      ok_read_at, read_at, read_phase, read_status, repo, repository_id, status, stream_epoch,
      stream_seq, stub, updated_at) on public.ci_check_suites to dispatch_reader;
  end if;
  if to_regclass('public.ci_commit_statuses') is not null then
    grant select (body_omitted, context, created_at, delivery, description, first_stored_at,
      head_sha, last_delivery_at, last_message_at, read_at, read_phase, read_status, repo,
      repository_id, state, status_id, stream_epoch, stream_seq, target_url)
      on public.ci_commit_statuses to dispatch_reader;
  end if;
  if to_regclass('public.ci_event_gaps') is not null then
    grant select (closed_at, counted_at, detected_at, first_seq, gap_from, gap_to, id, last_seq,
      operator_purge, stream_epoch) on public.ci_event_gaps to dispatch_reader;
  end if;
  if to_regclass('public.ci_event_held') is not null then
    grant select (delivery_id, effect, held_at) on public.ci_event_held to dispatch_reader;
  end if;
  if to_regclass('public.ci_event_parked') is not null then
    grant select (attempts, delivery, error, kind, not_before, parked_at, payload, published_at,
      reason, stream_epoch, stream_seq, subject) on public.ci_event_parked to dispatch_reader;
  end if;
  if to_regclass('public.ci_event_positions') is not null then
    grant select (behind_since, consumer_created, durable, fetched_published_at, fetched_seq,
      last_applied_published_at, last_applied_seq, last_commit_at, oldest_open_published_at,
      stream_epoch, worker) on public.ci_event_positions to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.ci_event_positions') and attnum > 0 and not attisdropped);
  if 'receipt_coverage_alarmed' = any (present) then
    grant select (receipt_coverage_alarmed) on public.ci_event_positions to dispatch_reader;
  end if;
  if to_regclass('public.ci_event_projections') is not null then
    grant select (applied_at, kind, version) on public.ci_event_projections to dispatch_reader;
  end if;
  if to_regclass('public.ci_head_evidence') is not null then
    grant select (generation, head_sha, repo) on public.ci_head_evidence to dispatch_reader;
  end if;
  if to_regclass('public.ci_lane_controls') is not null then
    grant select (backfill_completed_at, control, delivery, digest, generation, id, op,
      recorded_at, serving, stream_epoch, stream_seq) on public.ci_lane_controls to dispatch_reader;
  end if;
  if to_regclass('public.ci_lane_covers') is not null then
    grant select (covered_at, covered_delivery, generation, head_sha, repo)
      on public.ci_lane_covers to dispatch_reader;
  end if;
  if to_regclass('public.ci_lane_head_holds') is not null then
    grant select (cause_delivery, cause_kind, generation, head_sha, held_at, repo)
      on public.ci_lane_head_holds to dispatch_reader;
  end if;
  if to_regclass('public.ci_lane_serving') is not null then
    grant select (serving) on public.ci_lane_serving to dispatch_reader;
  end if;
  if to_regclass('public.ci_loss_interior_scan') is not null then
    grant select (after_guid, after_raw, after_receipt, stream_epoch, through_seq)
      on public.ci_loss_interior_scan to dispatch_reader;
  end if;
  if to_regclass('public.ci_loss_recovery') is not null then
    grant select (after_guid, after_raw, after_receipt, checked_at, earliest_at, first_seq, id,
      last_seq, observed_at, phase, receipt_covered_at, receipt_covered_epoch, retained_through,
      stream_epoch, unknown_reason) on public.ci_loss_recovery to dispatch_reader;
  end if;
  if to_regclass('public.ci_merged_head_runs') is not null then
    grant select (app_id, check_key, check_run_id, conclusion, head_sha, name, observed_at,
      pull_request, repo, source, status, url, written_at)
      on public.ci_merged_head_runs to dispatch_reader;
  end if;
  if to_regclass('public.ci_receipt_debts') is not null then
    grant select (answered_through, attempt, claimed_through, context, delivery_guid, head_sha,
      kind, object_id, raw_seq, raw_stream, receipt_seq, received_at, recovery_checked, repo,
      repository_id, stream_epoch) on public.ci_receipt_debts to dispatch_reader;
  end if;
  if to_regclass('public.ci_receipt_uncovered') is not null then
    grant select (answered_through, attempt, claimed_through, context, delivery_guid, head_sha,
      kind, object_id, raw_seq, raw_stream, receipt_seq, received_at, recovery_checked, repo,
      repository_id, stream_epoch) on public.ci_receipt_uncovered to dispatch_reader;
  end if;
  if to_regclass('public.ci_reconcile_passes') is not null then
    grant select (cursor_counted, cursor_from, cursor_number, cursor_repository, cursor_rest,
      ended_at, graphql_points, graphql_queries, heads, heads_known, heads_over_rest, id,
      instance, outcome, records, rest_not_modified, rest_requests, started_at)
      on public.ci_reconcile_passes to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.ci_reconcile_passes') and attnum > 0 and not attisdropped);
  if 'oldest_owed_event_at' = any (present) then
    grant select (oldest_owed_event_at) on public.ci_reconcile_passes to dispatch_reader;
  end if;
  if 'owed_read_at' = any (present) then
    grant select (owed_read_at) on public.ci_reconcile_passes to dispatch_reader;
  end if;
  if 'owed_undated' = any (present) then
    grant select (owed_undated) on public.ci_reconcile_passes to dispatch_reader;
  end if;
  if to_regclass('public.ci_repair_needs') is not null then
    grant select (attempt, can_hold, gave_up_at, head_last_delivery_at, head_sha, kind, need,
      object_id, object_name, origin, read_at, read_status, repo, requests, suite_id)
      on public.ci_repair_needs to dispatch_reader;
  end if;
  if to_regclass('public.ci_workflow_jobs') is not null then
    grant select (completed_at, conclusion, delivery, first_delivery_at, first_stored_at,
      head_sha, job_id, last_delivery_at, last_message_at, repo, run_attempt, run_id,
      started_at, status, stream_epoch, stream_seq) on public.ci_workflow_jobs to dispatch_reader;
  end if;
  if to_regclass('public.ci_workflow_runs') is not null then
    grant select (check_suite_id, conclusion, delivery, event, first_delivery_at,
      first_stored_at, gone, head_branch, head_sha, last_delivery_at, last_message_at,
      ok_read_at, on_default_branch, path, read_at, read_phase, read_status, repo, run_attempt,
      run_id, run_started_at, status, stream_epoch, stream_seq, stub, updated_at)
      on public.ci_workflow_runs to dispatch_reader;
  end if;
  if to_regclass('public.comment_block_refs') is not null then
    grant select (block_id, comment_id, created_at, from_node, kind, source_seq, to_id, to_kind)
      on public.comment_block_refs to dispatch_reader;
  end if;
  if to_regclass('public.comment_block_state') is not null then
    grant select (body_sha256, comment_id, next_block, owed_at, revision, windows_owed_at)
      on public.comment_block_state to dispatch_reader;
  end if;
  if to_regclass('public.comment_block_texts') is not null then
    grant select (block_id, comment_id, revision, text)
      on public.comment_block_texts to dispatch_reader;
  end if;
  if to_regclass('public.comment_blocks') is not null then
    grant select ("position", block_id, changed_at, changed_revision, comment_id, created_at,
      excerpt, made_at, node_id, removed_at, text_sha256, type)
      on public.comment_blocks to dispatch_reader;
  end if;
  if to_regclass('public.comment_deliveries') is not null then
    grant select (attempt, claimed_at, comment_id, created_at, delivery, duplicate, envelope_id,
      error, reply_id, requested_by, resolve_error, session_id, state, target)
      on public.comment_deliveries to dispatch_reader;
  end if;
  if to_regclass('public.comment_fallback_copies') is not null then
    grant select (attempt_count, comment_id, created_at, destination, event_id, next_attempt_at,
      published, session_id, settled_at, target)
      on public.comment_fallback_copies to dispatch_reader;
  end if;
  if to_regclass('public.comment_list_marks') is not null then
    grant select (artifact_id, comment_id, issue_key, seq)
      on public.comment_list_marks to dispatch_reader;
  end if;
  if to_regclass('public.comment_mentions') is not null then
    grant select (added_at, comment_id, delivery, resolved_session_id, target)
      on public.comment_mentions to dispatch_reader;
  end if;
  if to_regclass('public.comment_thread_follows') is not null then
    grant select (comment_id, follows, session_id, since)
      on public.comment_thread_follows to dispatch_reader;
  end if;
  if to_regclass('public.comment_watermarks') is not null then
    grant select (artifact_id, issue_key, seq) on public.comment_watermarks to dispatch_reader;
  end if;
  if to_regclass('public.comments') is not null then
    grant select (anchor, answers, artifact_id, ask_id, author, body, created_at, deleted_at,
      deleted_by, edited_at, id, issue_key, node_address, node_kind, replies_to_block,
      replies_to_occurrence, replies_to_quote, reply_to, resolved, resolved_at, resolved_by,
      search, suggestion, turn, written_version) on public.comments to dispatch_reader;
  end if;
  if to_regclass('public.commit_holds') is not null then
    grant select (checked_at, commit_sha, holds, merge_sha, repo)
      on public.commit_holds to dispatch_reader;
  end if;
  if to_regclass('public.commit_pull_reads') is not null then
    grant select (answered, not_before, repo, sha) on public.commit_pull_reads to dispatch_reader;
  end if;
  if to_regclass('public.component_depends') is not null then
    grant select (from_id, kind, project_key, to_id) on public.component_depends to dispatch_reader;
  end if;
  if to_regclass('public.component_facts') is not null then
    grant select (changed_at, digest, id, made_at, project_key)
      on public.component_facts to dispatch_reader;
  end if;
  if to_regclass('public.components') is not null then
    grant select (external, id, parent, paths, project_key, prose, snapshot_id, source_id,
      title) on public.components to dispatch_reader;
  end if;
  if to_regclass('public.core_outage_effects') is not null then
    grant select (applied_at, effect, episode, item, kind, last_error, operation, project,
      subject) on public.core_outage_effects to dispatch_reader;
  end if;
  if to_regclass('public.core_outage_items') is not null then
    grant select (assignee, closed_at, dispatch_issue, ended, item, opened_at, project)
      on public.core_outage_items to dispatch_reader;
  end if;
  if to_regclass('public.dashboard_assets') is not null then
    grant select (content, created_at, path, sha256, size)
      on public.dashboard_assets to dispatch_reader;
  end if;
  if to_regclass('public.dashboard_build_assets') is not null then
    grant select (build, path) on public.dashboard_build_assets to dispatch_reader;
  end if;
  if to_regclass('public.dashboard_builds') is not null then
    grant select (build, commit, entry, first_started_at, last_live_at, last_started_at,
      owner_lock_protocol) on public.dashboard_builds to dispatch_reader;
  end if;
  if to_regclass('public.decision_keeps') is not null then
    grant select (artifact_id, block_id, changed_version, kept_at, kept_by, text_sha256)
      on public.decision_keeps to dispatch_reader;
  end if;
  if to_regclass('public.definitions') is not null then
    grant select (agent_answer, agent_answered_at, agent_question, artifact_id, ask_id,
      attempts, calls, created_at, definitions, draft, failure, finished_at, first_text_at,
      heartbeat_at, id, inputs, person, project, question_owed, side_question_claimed_at,
      started_at, version, words, writer) on public.definitions to dispatch_reader;
  end if;
  if to_regclass('public.delivery_changes') is not null then
    grant select (at, kind, ref, repo, run_kind, seq, t_new, t_old)
      on public.delivery_changes to dispatch_reader;
  end if;
  if to_regclass('public.delivery_changes_pending') is not null then
    grant select (at, id, kind, ref, repo, run_kind, t_new, t_old)
      on public.delivery_changes_pending to dispatch_reader;
  end if;
  if to_regclass('public.delivery_intents') is not null then
    grant select (addressee, attempt, attempt_count, claimed_at, connected_only, created_at,
      dedupe_id, delivery, event_id, event_owner, event_seq, first_tried_at, id, last_error,
      next_attempt_at, post_id, post_kind, reason, receipt_event_id, settled_at, state, target)
      on public.delivery_intents to dispatch_reader;
  end if;
  if to_regclass('public.delivery_owed_envelopes') is not null then
    grant select (action, attempts, delivery_guid, kind, last_error, next_attempt_at,
      owed_since, payload, received_at, subject)
      on public.delivery_owed_envelopes to dispatch_reader;
  end if;
  if to_regclass('public.delivery_pull_requests') is not null then
    grant select (additions, attribution_body_trailer_keys, attribution_branch_keys,
      attribution_checked_at, attribution_cited_issues, attribution_commit_keys,
      attribution_commit_trailer_keys, attribution_gone_since, attribution_head_repo,
      attribution_inputs_stale, attribution_retry_after, attribution_title_keys,
      attribution_title_only_keys, attribution_tried_at, author, created_at, deletions,
      deployed_event_at, facts_refused_at, first_commit_at, issue_key, merge_commit_sha,
      merge_event_at, merged_at, number, partial, repo, rework, sessions, title, unfetchable_at,
      unfetchable_reason, updated_at, url) on public.delivery_pull_requests to dispatch_reader;
  end if;
  if to_regclass('public.delivery_rank_issue_revisions') is not null then
    grant select (issue_key, revision) on public.delivery_rank_issue_revisions to dispatch_reader;
  end if;
  if to_regclass('public.delivery_rank_project_revisions') is not null then
    grant select (project_key, revision)
      on public.delivery_rank_project_revisions to dispatch_reader;
  end if;
  if to_regclass('public.delivery_reconcile_progress') is not null then
    grant select (began_at, scope, step, through, updated_at)
      on public.delivery_reconcile_progress to dispatch_reader;
  end if;
  if to_regclass('public.delivery_run_jobs') is not null then
    grant select (apply_step, apply_step_conclusion, completed_at, conclusion, name, repo,
      run_id, started_at) on public.delivery_run_jobs to dispatch_reader;
  end if;
  if to_regclass('public.delivery_run_warnings') is not null then
    grant select (apply_step, job_names, repo, run_id)
      on public.delivery_run_warnings to dispatch_reader;
  end if;
  if to_regclass('public.delivery_runs') is not null then
    grant select (completed_at, conclusion, created_at, event, head_branch, head_commit_at,
      head_sha, jobs_complete, jobs_complete_attempt, jobs_final_attempt, jobs_final_digest,
      jobs_unfetchable_at, jobs_unfetchable_reason, kind, pr_number, repo, run_attempt, run_id,
      started_at, url) on public.delivery_runs to dispatch_reader;
  end if;
  if to_regclass('public.delivery_session_group_members') is not null then
    grant select (group_id, session_id) on public.delivery_session_group_members to dispatch_reader;
  end if;
  if to_regclass('public.delivery_session_groups') is not null then
    grant select (created_at, created_by, id, name, updated_at, updated_by)
      on public.delivery_session_groups to dispatch_reader;
  end if;
  if to_regclass('public.delivery_settings') is not null then
    grant select (deploy_repo, deploy_workflow_path, excluded_repos, last_error, last_event_at,
      last_reconcile_at, population_authors, pr_checks_rollup_job_name, pr_checks_workflow_path,
      production_apply_step_name, production_job_names, singleton, staging_apply_job_name,
      staging_e2e_job_name, updated_at, updated_by) on public.delivery_settings to dispatch_reader;
  end if;
  if to_regclass('public.deploys') is not null then
    grant select (commit_sha, config_fingerprint, deployed_at, fan_out_cursor, fanned_out_at,
      generation, id, image_digest, program, recorded_at, recorded_by, repo, run_attempt,
      run_completed_at, run_id, source, url) on public.deploys to dispatch_reader;
  end if;
  if to_regclass('public.design_gate_changes') is not null then
    grant select (changed_at, id, issue) on public.design_gate_changes to dispatch_reader;
  end if;
  if to_regclass('public.design_gate_publications') is not null then
    grant select (issue, open, open_present, published_at, published_by)
      on public.design_gate_publications to dispatch_reader;
  end if;
  if to_regclass('public.design_gates') is not null then
    grant select (artifact_id, holds, issue, step) on public.design_gates to dispatch_reader;
  end if;
  if to_regclass('public.doc_ask_block_authors') is not null then
    grant select (actor, artifact_id, block_id, recorded_at)
      on public.doc_ask_block_authors to dispatch_reader;
  end if;
  if to_regclass('public.doc_checkpoints') is not null then
    grant select (artifact_id, ceiling, state) on public.doc_checkpoints to dispatch_reader;
  end if;
  if to_regclass('public.doc_closed_edit_sources') is not null then
    grant select (artifact_id, last_actor) on public.doc_closed_edit_sources to dispatch_reader;
  end if;
  if to_regclass('public.doc_compaction_owed') is not null then
    grant select (artifact_id) on public.doc_compaction_owed to dispatch_reader;
  end if;
  if to_regclass('public.doc_conditional_edit_queue') is not null then
    grant select (artifact_id, process_id, queued)
      on public.doc_conditional_edit_queue to dispatch_reader;
  end if;
  if to_regclass('public.doc_guarded_ranges') is not null then
    grant select (artifact_id, client, clock, length, version)
      on public.doc_guarded_ranges to dispatch_reader;
  end if;
  if to_regclass('public.doc_pending_authors') is not null then
    grant select (actor, actor_id, actor_kind, artifact_id, written_through)
      on public.doc_pending_authors to dispatch_reader;
  end if;
  if to_regclass('public.doc_refused_clients') is not null then
    grant select (artifact_id, cause, client, from_clock, refused_at)
      on public.doc_refused_clients to dispatch_reader;
  end if;
  if to_regclass('public.doc_retired_clients') is not null then
    grant select (artifact_id, client) on public.doc_retired_clients to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.doc_room_state') and attnum > 0 and not attisdropped);
  if 'artifact_id' = any (present) then
    grant select (artifact_id) on public.doc_room_state to dispatch_reader;
  end if;
  if 'generation' = any (present) then
    grant select (generation) on public.doc_room_state to dispatch_reader;
  end if;
  if 'head' = any (present) then
    grant select (head) on public.doc_room_state to dispatch_reader;
  end if;
  if 'removed' = any (present) then
    grant select (removed) on public.doc_room_state to dispatch_reader;
  end if;
  if 'removed_at' = any (present) then
    grant select (removed_at) on public.doc_room_state to dispatch_reader;
  end if;
  if to_regclass('public.doc_settlements_pending') is not null then
    grant select (artifact_id, last_actor, last_person, marked_at, tried_at)
      on public.doc_settlements_pending to dispatch_reader;
  end if;
  if to_regclass('public.doc_snapshots') is not null then
    grant select (artifact_id, created_at, name, state, version)
      on public.doc_snapshots to dispatch_reader;
  end if;
  if to_regclass('public.doc_updates') is not null then
    grant select (artifact_id, content_changed, created_at, update, version)
      on public.doc_updates to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.document_block_history') and attnum > 0 and not attisdropped);
  if 'artifact_id' = any (present) then
    grant select (artifact_id) on public.document_block_history to dispatch_reader;
  end if;
  if 'block_id' = any (present) then
    grant select (block_id) on public.document_block_history to dispatch_reader;
  end if;
  if 'opening' = any (present) then
    grant select (opening) on public.document_block_history to dispatch_reader;
  end if;
  if 'present' = any (present) then
    grant select (present) on public.document_block_history to dispatch_reader;
  end if;
  if 'text' = any (present) then
    grant select (text) on public.document_block_history to dispatch_reader;
  end if;
  if 'text_sha256' = any (present) then
    grant select (text_sha256) on public.document_block_history to dispatch_reader;
  end if;
  if 'version' = any (present) then
    grant select (version) on public.document_block_history to dispatch_reader;
  end if;
  if to_regclass('public.document_block_texts') is not null then
    grant select (artifact_id, block_id, text, version)
      on public.document_block_texts to dispatch_reader;
  end if;
  if to_regclass('public.document_block_versions') is not null then
    grant select (artifact_id, store_owed_at, store_owed_rule, store_version, version,
      windows_owed_at) on public.document_block_versions to dispatch_reader;
  end if;
  if to_regclass('public.document_blocks') is not null then
    grant select ("position", artifact_id, block_id, changed_at, changed_version, created_at,
      excerpt, node_address, node_id, node_kind, parent_block_id, text_sha256, type)
      on public.document_blocks to dispatch_reader;
  end if;
  if to_regclass('public.document_edit_notices') is not null then
    grant select (artifact_id, due_at, editors, from_version, last_editor, to_version)
      on public.document_edit_notices to dispatch_reader;
  end if;
  if to_regclass('public.document_indexed_versions') is not null then
    grant select (artifact_id, version) on public.document_indexed_versions to dispatch_reader;
  end if;
  if to_regclass('public.document_search') is not null then
    grant select (artifact_id, created_at, number, search)
      on public.document_search to dispatch_reader;
  end if;
  if to_regclass('public.document_search_backfill') is not null then
    grant select (artifact_id, done, singleton)
      on public.document_search_backfill to dispatch_reader;
  end if;
  if to_regclass('public.dpop_proofs') is not null then
    grant select (expires_at, htu, jti) on public.dpop_proofs to dispatch_reader;
  end if;
  if to_regclass('public.duty_holds') is not null then
    grant select (expires_at, holder, name, token, token_write)
      on public.duty_holds to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.duty_holds') and attnum > 0 and not attisdropped);
  if 'build_holder' = any (present) then
    grant select (build_holder) on public.duty_holds to dispatch_reader;
  end if;
  if to_regclass('public.duty_passes') is not null then
    grant select (boundary, lease, period_ns) on public.duty_passes to dispatch_reader;
  end if;
  if to_regclass('public.embedder_active') is not null then
    grant select (identity, one, since) on public.embedder_active to dispatch_reader;
  end if;
  if to_regclass('public.embedding_issue_sources') is not null then
    grant select (key, source) on public.embedding_issue_sources to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.embedding_queue') and attnum > 0 and not attisdropped);
  if 'attempt_count' = any (present) then
    grant select (attempt_count) on public.embedding_queue to dispatch_reader;
  end if;
  if 'confirmed_failures' = any (present) then
    grant select (confirmed_failures) on public.embedding_queue to dispatch_reader;
  end if;
  if 'content_hash' = any (present) then
    grant select (content_hash) on public.embedding_queue to dispatch_reader;
  end if;
  if 'covers' = any (present) then
    grant select (covers) on public.embedding_queue to dispatch_reader;
  end if;
  if 'dead' = any (present) then
    grant select (dead) on public.embedding_queue to dispatch_reader;
  end if;
  if 'dead_model' = any (present) then
    grant select (dead_model) on public.embedding_queue to dispatch_reader;
  end if;
  if 'id' = any (present) then
    grant select (id) on public.embedding_queue to dispatch_reader;
  end if;
  if 'kind' = any (present) then
    grant select (kind) on public.embedding_queue to dispatch_reader;
  end if;
  if 'next_attempt_at' = any (present) then
    grant select (next_attempt_at) on public.embedding_queue to dispatch_reader;
  end if;
  if 'pending_since' = any (present) then
    grant select (pending_since) on public.embedding_queue to dispatch_reader;
  end if;
  if 'project_key' = any (present) then
    grant select (project_key) on public.embedding_queue to dispatch_reader;
  end if;
  if 'text_snapshot' = any (present) then
    grant select (text_snapshot) on public.embedding_queue to dispatch_reader;
  end if;
  if to_regclass('public.embedding_window_states') is not null then
    grant select (block_state, kind, owner_key, written_at)
      on public.embedding_window_states to dispatch_reader;
  end if;
  if to_regclass('public.embeddings') is not null then
    grant select (attempt_count, confirmed_failures, content_hash, covers, created_at, dead,
      dead_model, embedded_at, embedded_hash, embedding, id, kind, model, next_attempt_at,
      pending_since, project_key, text_snapshot) on public.embeddings to dispatch_reader;
  end if;
  if to_regclass('public.embeddings_project_key_backfill') is not null then
    grant select (done, id, kind, singleton)
      on public.embeddings_project_key_backfill to dispatch_reader;
  end if;
  if to_regclass('public.embeddings_rate_limit') is not null then
    grant select (id, last_refill_at, tokens_available)
      on public.embeddings_rate_limit to dispatch_reader;
  end if;
  if to_regclass('public.embeddings_write_counts') is not null then
    grant select (at, class, n) on public.embeddings_write_counts to dispatch_reader;
  end if;
  if to_regclass('public.event_horizon') is not null then
    grant select (id, safe, safe_at, updated_at) on public.event_horizon to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.event_message_ids') and attnum > 0 and not attisdropped);
  if 'event_id' = any (present) then
    grant select (event_id) on public.event_message_ids to dispatch_reader;
  end if;
  if 'message_id_form' = any (present) then
    grant select (message_id_form) on public.event_message_ids to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.event_recipients') and attnum > 0 and not attisdropped);
  if 'addressee' = any (present) then
    grant select (addressee) on public.event_recipients to dispatch_reader;
  end if;
  if 'addressee_kind' = any (present) then
    grant select (addressee_kind) on public.event_recipients to dispatch_reader;
  end if;
  if 'at_commit' = any (present) then
    grant select (at_commit) on public.event_recipients to dispatch_reader;
  end if;
  if 'event_at' = any (present) then
    grant select (event_at) on public.event_recipients to dispatch_reader;
  end if;
  if 'event_id' = any (present) then
    grant select (event_id) on public.event_recipients to dispatch_reader;
  end if;
  if 'follows_thread' = any (present) then
    grant select (follows_thread) on public.event_recipients to dispatch_reader;
  end if;
  if 'person_words' = any (present) then
    grant select (person_words) on public.event_recipients to dispatch_reader;
  end if;
  if 'place' = any (present) then
    grant select (place) on public.event_recipients to dispatch_reader;
  end if;
  if 'reason' = any (present) then
    grant select (reason) on public.event_recipients to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.event_recipients_catch_up') and attnum > 0 and not attisdropped);
  if 'event_id' = any (present) then
    grant select (event_id) on public.event_recipients_catch_up to dispatch_reader;
  end if;
  if 'one' = any (present) then
    grant select (one) on public.event_recipients_catch_up to dispatch_reader;
  end if;
  if 'published_at' = any (present) then
    grant select (published_at) on public.event_recipients_catch_up to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.event_recipients_written') and attnum > 0 and not attisdropped);
  if 'event_id' = any (present) then
    grant select (event_id) on public.event_recipients_written to dispatch_reader;
  end if;
  if to_regclass('public.event_write_ids') is not null then
    grant select (created_at, event_id, issue_key, write_id)
      on public.event_write_ids to dispatch_reader;
  end if;
  if to_regclass('public.events') is not null then
    grant select (actor, artifact_id, attempt_count, created_at, id, issue_key, next_attempt_at,
      notify, owed_keys, owed_seq, payload, project_key, publish_error, published_at,
      published_destinations, refused_destinations, seq, type) on public.events to dispatch_reader;
  end if;
  if to_regclass('public.file_text') is not null then
    grant select (artifact_id, claimed_at, failures, number, owed_at, state, text)
      on public.file_text to dispatch_reader;
  end if;
  if to_regclass('public.github_connections') is not null then
    grant select (access_expires_at, connection_generation, github_login, github_user_id,
      issuer, refresh_claim_until, refresh_claimant, refresh_expires_at, state, subject,
      token_generation, updated_at) on public.github_connections to dispatch_reader;
  end if;
  if to_regclass('public.github_pending_links') is not null then
    grant select (connection_generation, consumed_at, created_at, issuer, person, subject)
      on public.github_pending_links to dispatch_reader;
  end if;
  if to_regclass('public.github_rate_limits') is not null then
    grant select (cause, revision, scope, set_by, shared_started_at, shared_until,
      shared_until_writes, started_at, strikes, struck_at, until, updated_at)
      on public.github_rate_limits to dispatch_reader;
  end if;
  if to_regclass('public.github_read_attempts') is not null then
    grant select (at, cause, read, succeeded) on public.github_read_attempts to dispatch_reader;
  end if;
  if to_regclass('public.github_read_claims') is not null then
    grant select (claimant, lease_until, read_key, repository)
      on public.github_read_claims to dispatch_reader;
  end if;
  if to_regclass('public.github_reader_proofs') is not null then
    grant select (connection_generation, github_user_id, granted, issuer, repository,
      repository_generation, subject, token_generation, validated_at)
      on public.github_reader_proofs to dispatch_reader;
  end if;
  if to_regclass('public.github_repository_generations') is not null then
    grant select (generation, repository, repository_id)
      on public.github_repository_generations to dispatch_reader;
  end if;
  if to_regclass('public.github_repository_visibility') is not null then
    grant select (generation, repository, repository_id, validated_at, visibility)
      on public.github_repository_visibility to dispatch_reader;
  end if;
  if to_regclass('public.github_snippet_files') is not null then
    grant select (cache_key, charge, commit_sha, content, path, repository, undrawable, used_at)
      on public.github_snippet_files to dispatch_reader;
  end if;
  if to_regclass('public.github_snippet_refs') is not null then
    grant select (blob, cache_key, commit_sha, path, repository, resolved_at)
      on public.github_snippet_refs to dispatch_reader;
  end if;
  if to_regclass('public.going_events') is not null then
    grant select (created_at, data, name, request_id, sequence)
      on public.going_events to dispatch_reader;
  end if;
  if to_regclass('public.going_plan_landings') is not null then
    grant select ("row", answer, call, effect, plan, reversal, run_id, step)
      on public.going_plan_landings to dispatch_reader;
  end if;
  if to_regclass('public.going_plan_rows') is not null then
    grant select ("row", change, needs, plan, run_id, shown, state)
      on public.going_plan_rows to dispatch_reader;
  end if;
  if to_regclass('public.going_plans') is not null then
    grant select (approver_expires_at, approver_generation, approver_kind, plan, proposal,
      run_id, state, step, summary, version) on public.going_plans to dispatch_reader;
  end if;
  if to_regclass('public.going_request_posts') is not null then
    grant select (comment_id, message_id, request_id)
      on public.going_request_posts to dispatch_reader;
  end if;
  if to_regclass('public.going_request_sources') is not null then
    grant select (item_id, kind, request_id) on public.going_request_sources to dispatch_reader;
  end if;
  if to_regclass('public.going_requests') is not null then
    grant select (author, cancelled_at, card_person, created_at, ends_at, id, project, words)
      on public.going_requests to dispatch_reader;
  end if;
  if to_regclass('public.going_run_events') is not null then
    grant select (created_at, data, name, run_id, sequence)
      on public.going_run_events to dispatch_reader;
  end if;
  if to_regclass('public.going_run_grants') is not null then
    grant select (expires_at, generation, granted_at, kind, login, run_id, token_id)
      on public.going_run_grants to dispatch_reader;
  end if;
  if to_regclass('public.going_run_steps') is not null then
    grant select (body, created_at, kind, note, run_id, step, whole)
      on public.going_run_steps to dispatch_reader;
  end if;
  if to_regclass('public.going_runs') is not null then
    grant select (author_login, budget_used, caller_id, caller_kind, client, context, continues,
      conversation_id, created_at, finished_at, first_step_at, first_text_at, id, issues, kills,
      kind, lease_ends_at, lease_owner, lease_token, level, line, mode, shape, state,
      stop_reason, words) on public.going_runs to dispatch_reader;
  end if;
  if to_regclass('public.graph_backfill_horizon') is not null then
    grant select (event_id, marking_rule, recorded_at)
      on public.graph_backfill_horizon to dispatch_reader;
  end if;
  if to_regclass('public.graph_edges') is not null then
    grant select (created_at, dependency_kind, from_id, from_kind, kind, source_seq, to_id,
      to_kind) on public.graph_edges to dispatch_reader;
  end if;
  if to_regclass('public.graph_nodes') is not null then
    grant select (attributes, id, kind, made_at, made_by, parties, project_key, source_event,
      state, supertag, visibility) on public.graph_nodes to dispatch_reader;
  end if;
  if to_regclass('public.graph_tuples') is not null then
    grant select (asserted, at, from_id, from_kind, kind, legacy_source_seq, seq, source_event,
      to_id, to_kind, who) on public.graph_tuples to dispatch_reader;
  end if;
  if to_regclass('public.handoffs') is not null then
    grant select (author, body, check_states_serial, created_at, id, issue_key, phase,
      step_session, version) on public.handoffs to dispatch_reader;
  end if;
  if to_regclass('public.issue_component_members') is not null then
    grant select (component_id, issue_key, project_key)
      on public.issue_component_members to dispatch_reader;
  end if;
  if to_regclass('public.issue_components') is not null then
    grant select (created_at, issue_key, mode, reason, updated_at)
      on public.issue_components to dispatch_reader;
  end if;
  if to_regclass('public.issue_external_links') is not null then
    grant select (issue_key, kind, url) on public.issue_external_links to dispatch_reader;
  end if;
  if to_regclass('public.issue_facts') is not null then
    grant select (as_of, backlog_or_icebox_hours, bars, children, closed_at, growth,
      hours_by_phase, idle_by_role, implementing_after_first_review, issue_key, merged_at,
      opened_at, plan_tuples, project_key, queued_hours, repo, review_rounds, root_key,
      run_tuples, sent_back, slot_hours, slot_wait_hours, started_at,
      testing_after_first_review, tree_depth, updated_at, waiting_reason, work_first_at,
      work_hours, work_last_at, written_build) on public.issue_facts to dispatch_reader;
  end if;
  if to_regclass('public.issue_facts_computed') is not null then
    grant select (computed_at, computed_build, computed_rows, project_key)
      on public.issue_facts_computed to dispatch_reader;
  end if;
  if to_regclass('public.issue_facts_cursor') is not null then
    grant select ("position", at, name, updated_at) on public.issue_facts_cursor to dispatch_reader;
  end if;
  if to_regclass('public.issue_filings') is not null then
    grant select (class, filed_at, filer_issue, filer_phase, filer_role, issue_key, project_key,
      root_key, written_build) on public.issue_filings to dispatch_reader;
  end if;
  if to_regclass('public.issue_last_event') is not null then
    grant select (key, last_event_id, project_key) on public.issue_last_event to dispatch_reader;
  end if;
  if to_regclass('public.issue_links') is not null then
    grant select (created_at, issue_key, kind, target_key) on public.issue_links to dispatch_reader;
  end if;
  if to_regclass('public.issue_resolved') is not null then
    grant select (component_owner, issue_key, priority, priority_source, repo, repo_too_deep)
      on public.issue_resolved to dispatch_reader;
  end if;
  if to_regclass('public.issue_resolved_fill') is not null then
    grant select (completed_at, cursor, done, migration_xid, singleton)
      on public.issue_resolved_fill to dispatch_reader;
  end if;
  if to_regclass('public.issue_role_holders') is not null then
    grant select (daemon_proven, issue_key, recorded_at, role, session)
      on public.issue_role_holders to dispatch_reader;
  end if;
  if to_regclass('public.issue_role_session_holders') is not null then
    grant select (claim, daemon_proven, issue_key, recorded_at, role, session, works_step)
      on public.issue_role_session_holders to dispatch_reader;
  end if;
  if to_regclass('public.issue_sessions') is not null then
    grant select (first_at, issue_key, session_id) on public.issue_sessions to dispatch_reader;
  end if;
  if to_regclass('public.issue_sessions_fill') is not null then
    grant select (issue_key, seq, singleton) on public.issue_sessions_fill to dispatch_reader;
  end if;
  if to_regclass('public.issue_task_progress_rules') is not null then
    grant select (counted_version, issue_key, rule)
      on public.issue_task_progress_rules to dispatch_reader;
  end if;
  if to_regclass('public.issues') is not null then
    grant select (assignee, claimed_at, claimed_by, closed_at, created_at, created_by, due_date,
      key, labels, last_event_at, last_event_at_seq, last_seq, number, parent_key, priority,
      project_key, rank, repo, route, search, status, tasks_done, tasks_total, tasks_version,
      title, title_lexemes, updated_at) on public.issues to dispatch_reader;
  end if;
  if to_regclass('public.item_person_mentions') is not null then
    grant select (ask_id, comment_id, login, message_id, writer)
      on public.item_person_mentions to dispatch_reader;
  end if;
  if to_regclass('public.kept_delivery_expiries') is not null then
    grant select (envelope_id, forward_unconfirmed, post_id, post_kind, recorded_at, role)
      on public.kept_delivery_expiries to dispatch_reader;
  end if;
  if to_regclass('public.legion_current') is not null then
    grant select (changed_at, field, issue_key, observed_at, project, value)
      on public.legion_current to dispatch_reader;
  end if;
  if to_regclass('public.legion_event_cursors') is not null then
    grant select (foreign_state_ids, last_read_started_at, last_seq, previous_state_id,
      previous_state_url, project, read_holder, read_holds, read_owed, read_reasons,
      released_holders, run, schema_version, skipped_seqs, skipped_state_ids, state_id,
      state_url) on public.legion_event_cursors to dispatch_reader;
  end if;
  if to_regclass('public.legion_event_parts') is not null then
    grant select (at, bytes, events, first_seq, last_seq, project, run, state_id)
      on public.legion_event_parts to dispatch_reader;
  end if;
  if to_regclass('public.legion_observations') is not null then
    grant select (changed_at, field, id, issue_key, observed_at, project, value)
      on public.legion_observations to dispatch_reader;
  end if;
  if to_regclass('public.legion_reads') is not null then
    grant select (bytes, error, id, kind, ok, project, read_at, reason, recorded_at)
      on public.legion_reads to dispatch_reader;
  end if;
  if to_regclass('public.legion_settings') is not null then
    grant select (created_by, project, state_url, updated_at)
      on public.legion_settings to dispatch_reader;
  end if;
  if to_regclass('public.machine_login_revocations') is not null then
    grant select (done_at, email, generation, recorded_at, tried_at)
      on public.machine_login_revocations to dispatch_reader;
  end if;
  if to_regclass('public.meaning_vectors') is not null then
    grant select (author_kind, embedding, embedding_prefix, id, kind, model, owner_id,
      project_key) on public.meaning_vectors to dispatch_reader;
  end if;
  if to_regclass('public.meaning_vectors_fill') is not null then
    grant select (backup_ref, done, id, kind, paused, progress_at, requires_backup, singleton)
      on public.meaning_vectors_fill to dispatch_reader;
  end if;
  if to_regclass('public.meaning_vectors_owner_repairs') is not null then
    grant select (id, kind, owner_id, queued_at, seen_at)
      on public.meaning_vectors_owner_repairs to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_groups') is not null then
    grant select (base_sha, id, judgement, left_out, members, mode, pass_at, repo, size,
      verdicts, waits) on public.merge_bot_groups to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_judgements') is not null then
    grant select (judgement, repo) on public.merge_bot_judgements to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_merges') is not null then
    grant select (action, confirmed_at, failure_posted_at, id, intended_at, layers, main_before,
      posted_at, refused_at, refused_kind, refused_reason, repo, stack_request, staging)
      on public.merge_bot_merges to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_outcome_claims') is not null then
    grant select (claimed_at, repo) on public.merge_bot_outcome_claims to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_outcomes') is not null then
    grant select (ended_at, group_id, group_sha, head, kind, number, repo, run, test)
      on public.merge_bot_outcomes to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_pull_request_claims') is not null then
    grant select (body_issue_key, head_in_repo, head_sha, number, repo, updated_at)
      on public.merge_bot_pull_request_claims to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_queue_reads') is not null then
    grant select (groups, read_at, repo) on public.merge_bot_queue_reads to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_run_causes') is not null then
    grant select (at, attempt, base_runs, cancelled, group_sha, named, repo, run, tests,
      verdict) on public.merge_bot_run_causes to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_runner_event_failures') is not null then
    grant select (durable, failures, stream_id, stream_sequence)
      on public.merge_bot_runner_event_failures to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_runner_event_positions') is not null then
    grant select (durable, stream_id, stream_sequence)
      on public.merge_bot_runner_event_positions to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_runner_events') is not null then
    grant select (event, run_id) on public.merge_bot_runner_events to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_runner_events_parked') is not null then
    grant select (deliveries, last_error, parked_at, payload, stream_id, stream_sequence,
      subject) on public.merge_bot_runner_events_parked to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_staging_cancels') is not null then
    grant select (n, observed_at, repo, run, staging, work)
      on public.merge_bot_staging_cancels to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_staging_claims') is not null then
    grant select (claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal, repo)
      on public.merge_bot_staging_claims to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_staging_left') is not null then
    grant select (head, issue_key, log, number, reason, repo, run, staging, test, told_at)
      on public.merge_bot_staging_left to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_staging_prefixes') is not null then
    grant select (is_whole, prefix_key, prefix_length, repo, staging)
      on public.merge_bot_staging_prefixes to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_staging_pushes') is not null then
    grant select (completed_at, dispatch_intent, dispatch_refusal, dispatch_refusals,
      dispatch_started_at, intended_at, n, reason, ref, repo, retry, run, sent_at, staging)
      on public.merge_bot_staging_pushes to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_stagings') is not null then
    grant select (base_sha, commits, consumed_half_reasons, consumed_halves, cooldown_count,
      discard_reason, discarded_at, ended_at, ended_mode, group_id, half_of, halves, hold_count,
      id, landing_failure, members, refs_deleted_at, repo, retried, sha, started_at,
      started_mode, tested_at, told_members, tree, tree_heads_recorded_at, unit_count,
      unknown_reason, verdict) on public.merge_bot_stagings to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_tells') is not null then
    grant select (comment_id, head, number, repo, staging, told_at)
      on public.merge_bot_tells to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_tree_checks') is not null then
    grant select (base_sha, check_run, check_runs, ci_run, ci_sends, claimant, conclusion,
      done_at, head_ref, head_sha, id, intended_at, kind, members, number, reconcile_active,
      reconciled_at, repo, revoked_at, revoked_reason, sending_at, staging, state, verdict)
      on public.merge_bot_tree_checks to dispatch_reader;
  end if;
  if to_regclass('public.merge_bot_tree_claims') is not null then
    grant select (claimed_at, repo) on public.merge_bot_tree_claims to dispatch_reader;
  end if;
  if to_regclass('public.merge_group_cancel_calls') is not null then
    grant select (answered_at, attempt_owner, attempted_at, delivery_guid, http_status, repo,
      run_id, state) on public.merge_group_cancel_calls to dispatch_reader;
  end if;
  if to_regclass('public.merge_group_cancel_events') is not null then
    grant select (action, base_ref, base_sha, claim_expires_at, decided_at, delivery_key,
      first_base_sha, first_branch_sha, first_snapshot_at, head_ref, head_sha, id, issued_at,
      next_due_at, outcome, owner_token, reason, received_at, repo, request_deadline,
      second_base_sha, second_branch_sha, second_snapshot_at, source_guid, waiting_worker,
      workflow) on public.merge_group_cancel_events to dispatch_reader;
  end if;
  if to_regclass('public.merge_group_cancel_runs') is not null then
    grant select (event, head_branch, head_sha, received_at, repo, run_attempt, run_id, status,
      updated_at, workflow) on public.merge_group_cancel_runs to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_base_force_pushes') is not null then
    grant select (base_ref, bootstrap_at, invalidated_at, pushed_at, repo, uncertain)
      on public.merge_window_base_force_pushes to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_base_moves_owed') is not null then
    grant select (base_ref, owed_at, repo)
      on public.merge_window_base_moves_owed to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_code_owners') is not null then
    grant select (base_sha, content, path, read_at, repo, unread)
      on public.merge_window_code_owners to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_current_file_lists') is not null then
    grant select (base_ref, files, head_sha, number, repo, unread)
      on public.merge_window_current_file_lists to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_decision_inputs') is not null then
    grant select (decided_at, input, judgement, repo)
      on public.merge_window_decision_inputs to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_decisions') is not null then
    grant select (head, holders, mergeable, number, peer_read_until, repo, verdict)
      on public.merge_window_decisions to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_dispatch_changes') is not null then
    grant select (changed_at, id, issue, kind, number, repo, source_id)
      on public.merge_window_dispatch_changes to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_event_gaps') is not null then
    grant select (id, reason, recorded_at, repo)
      on public.merge_window_event_gaps to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_event_positions') is not null then
    grant select (applied_at, repo, stream_seq)
      on public.merge_window_event_positions to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_event_stream') is not null then
    grant select (caught_up_at, stream, stream_id)
      on public.merge_window_event_stream to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_events') is not null then
    grant select (changed, decided_at, event_at, head, holders, id, kind, mergeable, number,
      peer_read_until, recorded_at, repo, source, source_id, verdict)
      on public.merge_window_events to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_file_bootstrap_budget') is not null then
    grant select (last_admitted_at, singleton, used)
      on public.merge_window_file_bootstrap_budget to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_file_failures') is not null then
    grant select (base_ref, failed_at, head_sha, number, repo)
      on public.merge_window_file_failures to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_label_writes') is not null then
    grant select (action, head, id, number, outcome, repo, written_at)
      on public.merge_window_label_writes to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_merge_groups') is not null then
    grant select (base_sha, destroyed_at, head_ref, head_sha, received_at, repo)
      on public.merge_window_merge_groups to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_mergeable_attempts') is not null then
    grant select (attempted_at, head_sha, number, repo)
      on public.merge_window_mergeable_attempts to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_passes') is not null then
    grant select (completed, failures, mint_give_way_since, mint_retry_at, pending, repo,
      retry_at, watched_at) on public.merge_window_passes to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_post_attempts') is not null then
    grant select (attempted_at, creates_run, head_sha, id, installation, observe_after,
      received_run_id, repo, success_held_until, unresolved)
      on public.merge_window_post_attempts to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_queues') is not null then
    grant select (entries, read_at, repo) on public.merge_window_queues to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.merge_window_readiness_check_runs') and attnum > 0 and not attisdropped);
  if 'app' = any (present) then
    grant select (app) on public.merge_window_readiness_check_runs to dispatch_reader;
  end if;
  if 'name' = any (present) then
    grant select (name) on public.merge_window_readiness_check_runs to dispatch_reader;
  end if;
  if 'recorded_at' = any (present) then
    grant select (recorded_at) on public.merge_window_readiness_check_runs to dispatch_reader;
  end if;
  if 'repo' = any (present) then
    grant select (repo) on public.merge_window_readiness_check_runs to dispatch_reader;
  end if;
  if 'sha' = any (present) then
    grant select (sha) on public.merge_window_readiness_check_runs to dispatch_reader;
  end if;
  if 'witness' = any (present) then
    grant select (witness) on public.merge_window_readiness_check_runs to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.merge_window_readiness_policy_fences') and attnum > 0 and not attisdropped);
  if 'recorded_at' = any (present) then
    grant select (recorded_at) on public.merge_window_readiness_policy_fences to dispatch_reader;
  end if;
  if 'repo' = any (present) then
    grant select (repo) on public.merge_window_readiness_policy_fences to dispatch_reader;
  end if;
  if 'ruleset_id' = any (present) then
    grant select (ruleset_id) on public.merge_window_readiness_policy_fences to dispatch_reader;
  end if;
  if 'witness' = any (present) then
    grant select (witness) on public.merge_window_readiness_policy_fences to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_reconcile_attempts') is not null then
    grant select (attempted_at, first_at, repo)
      on public.merge_window_reconcile_attempts to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_repairs') is not null then
    grant select (number, owed_at, reason, repo) on public.merge_window_repairs to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_repositories') is not null then
    grant select (base_moved_at, base_sha, code_owners_owed, complete_read_at, default_branch,
      merge_queue, mergeable_unknown_base, mergeable_unknown_reads, private, read_at,
      repair_passes, repo, require_code_owner_review, require_last_push_approval,
      required_approving_review_count, required_check_apps, required_checks,
      required_review_thread_resolution, required_reviewers, reviews_read)
      on public.merge_window_repositories to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.merge_window_repositories') and attnum > 0 and not attisdropped);
  if 'github_readiness_complete_at' = any (present) then
    grant select (github_readiness_complete_at) on public.merge_window_repositories to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_stack_lending') is not null then
    grant select (lender_issue, lender_pr, lower_issue, lower_pr, pass_at, repo, stack_number,
      stack_trunk) on public.merge_window_stack_lending to dispatch_reader;
  end if;
  if to_regclass('public.merge_window_verdicts') is not null then
    grant select (check_run_id, conclusion, confirmed, head_sha, posted_at, repo,
      summary_sha256, title) on public.merge_window_verdicts to dispatch_reader;
  end if;
  if to_regclass('public.message_block_refs') is not null then
    grant select (block_id, created_at, from_node, kind, message_id, source_seq, to_id, to_kind)
      on public.message_block_refs to dispatch_reader;
  end if;
  if to_regclass('public.message_block_state') is not null then
    grant select (body_sha256, message_id, owed_at, windows_owed_at)
      on public.message_block_state to dispatch_reader;
  end if;
  if to_regclass('public.message_blocks') is not null then
    grant select ("position", block_id, changed_at, created_at, excerpt, made_at, message_id,
      node_id, removed_at, text_sha256, type) on public.message_blocks to dispatch_reader;
  end if;
  if to_regclass('public.message_deliveries') is not null then
    grant select (accepted_as, accepted_at, attempt, claimed_at, command_outcome,
      command_outcome_at, connected_only, created_at, delivery, duplicate, envelope_id, error,
      message_id, reply_id, requested_by, session_id, state, urgency, withdrawn_at)
      on public.message_deliveries to dispatch_reader;
  end if;
  if to_regclass('public.message_send_request_keys') is not null then
    grant select (message_id, send_request_key)
      on public.message_send_request_keys to dispatch_reader;
  end if;
  if to_regclass('public.messages') is not null then
    grant select (author, body, broadcast_id, broadcast_position, created_at, deleted_at,
      deleted_by, edited_at, id, in_reply_to, issue_key, replies_to_block,
      replies_to_occurrence, replies_to_quote, search, target)
      on public.messages to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.messages') and attnum > 0 and not attisdropped);
  if 'send_request_key' = any (present) then
    grant select (send_request_key) on public.messages to dispatch_reader;
  end if;
  if to_regclass('public.near_copy_checks') is not null then
    grant select (actor_id, actor_kind, build_commit, candidates, created_at, force, id,
      issue_key, nudge_score, outcome, parent_key, project_key, read_ms, read_stage, reason,
      refuse_score, spec, spec_sha256, title) on public.near_copy_checks to dispatch_reader;
  end if;
  if to_regclass('public.new_issue_settings') is not null then
    grant select (label, session, singleton, updated_at, updated_by)
      on public.new_issue_settings to dispatch_reader;
  end if;
  if to_regclass('public.outbox_kept_expiry_cursor') is not null then
    grant select (id, sequence, stream_id) on public.outbox_kept_expiry_cursor to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.outbox_message_id_state') and attnum > 0 and not attisdropped);
  if 'cutoff_at' = any (present) then
    grant select (cutoff_at) on public.outbox_message_id_state to dispatch_reader;
  end if;
  if 'event_cutoff' = any (present) then
    grant select (event_cutoff) on public.outbox_message_id_state to dispatch_reader;
  end if;
  if 'id' = any (present) then
    grant select (id) on public.outbox_message_id_state to dispatch_reader;
  end if;
  if to_regclass('public.outbox_role_copy_expiries') is not null then
    grant select (attempt_count, copy_sequence, dedupe_key, dropped_at, event_id, keep_attempt,
      kept_at, next_attempt_at, outcome, received_at, role, settled_at)
      on public.outbox_role_copy_expiries to dispatch_reader;
  end if;
  if to_regclass('public.outbox_role_undelivered_notes') is not null then
    grant select (artifact_id, attempt_count, event_id, event_type, issue_key, item_ref, keeps,
      message_id, next_attempt_at, noted_at, posted_at, reason, role, window_opened_at)
      on public.outbox_role_undelivered_notes to dispatch_reader;
  end if;
  if to_regclass('public.owner_lock_legacy_mark') is not null then
    grant select (seen_at, singleton) on public.owner_lock_legacy_mark to dispatch_reader;
  end if;
  if to_regclass('public.parent_status_fix') is not null then
    grant select (id, moved, ran_at, unlinked) on public.parent_status_fix to dispatch_reader;
  end if;
  if to_regclass('public.people') is not null then
    grant select (confirmed_at, email, last_request_at, member_kind, name, signed_in_at,
      signin_epoch, sub) on public.people to dispatch_reader;
  end if;
  if to_regclass('public.podview_metric_cache') is not null then
    grant select (asked_at, last_turn_at, metric, read_at, session_id, source, spend_usd)
      on public.podview_metric_cache to dispatch_reader;
  end if;
  if to_regclass('public.podview_metric_refreshes') is not null then
    grant select (attempted_at, held_until, metric)
      on public.podview_metric_refreshes to dispatch_reader;
  end if;
  if to_regclass('public.post_body_history') is not null then
    grant select (body, comment_id, edited_at, edited_by, id, message_id)
      on public.post_body_history to dispatch_reader;
  end if;
  if to_regclass('public.priority_members') is not null then
    grant select (claimed, closed_at, created_at, inherited, issue_key, last_event_at,
      last_event_at_seq, last_seq, own, priority_id, project_key, rank, status)
      on public.priority_members to dispatch_reader;
  end if;
  if to_regclass('public.priority_members_fields_fill') is not null then
    grant select (completed_at, cursor, done, migration_xid, singleton)
      on public.priority_members_fields_fill to dispatch_reader;
  end if;
  if to_regclass('public.priority_members_fill') is not null then
    grant select (completed_at, cursor, done, migration_xid, singleton)
      on public.priority_members_fill to dispatch_reader;
  end if;
  if to_regclass('public.priority_members_order_fill') is not null then
    grant select (completed_at, cursor, done, migration_xid, singleton)
      on public.priority_members_order_fill to dispatch_reader;
  end if;
  if to_regclass('public.priority_nodes') is not null then
    grant select (attributes, id, kind, made_at, made_by, source_event, state, supertag,
      visibility) on public.priority_nodes to dispatch_reader;
  end if;
  if to_regclass('public.priority_tuples') is not null then
    grant select (asserted, at, from_id, from_kind, kind, seq, source_event, to_id, to_kind,
      who) on public.priority_tuples to dispatch_reader;
  end if;
  if to_regclass('public.project_access') is not null then
    grant select (added_at, added_by, principal, principal_kind, project_key)
      on public.project_access to dispatch_reader;
  end if;
  if to_regclass('public.project_access_changes') is not null then
    grant select (event_id, owner, principal, visibility)
      on public.project_access_changes to dispatch_reader;
  end if;
  if to_regclass('public.project_controllers') is not null then
    grant select (project_key, publication_revision, published_session,
      published_status_session, session, status_session, written_at)
      on public.project_controllers to dispatch_reader;
  end if;
  if to_regclass('public.project_privacy_acks') is not null then
    grant select (acked_at, held, project_key, revision, store)
      on public.project_privacy_acks to dispatch_reader;
  end if;
  if to_regclass('public.project_privacy_preparations') is not null then
    grant select (asked_at, asked_by, project_key, revision, state)
      on public.project_privacy_preparations to dispatch_reader;
  end if;
  if to_regclass('public.project_rank_orders') is not null then
    grant select (project_key, rank_order) on public.project_rank_orders to dispatch_reader;
  end if;
  if to_regclass('public.project_role_holder_marks') is not null then
    grant select (marked_at, project_key) on public.project_role_holder_marks to dispatch_reader;
  end if;
  if to_regclass('public.projects') is not null then
    grant select (created_at, default_assignee, default_repo, gated_steps, key, last_seq, name,
      next_number, owner, proven_sessions, slack_channels, slack_channels_changed_at,
      visibility) on public.projects to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.projects') and attnum > 0 and not attisdropped);
  if 'rank_order' = any (present) then
    grant select (rank_order) on public.projects to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_attribution_moves') is not null then
    grant select (from_key, number, queued_at, repo, source, to_key)
      on public.pull_request_attribution_moves to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_closes') is not null then
    grant select (attempted_at, close_sent_at, closed_at, comment_id, commented_at, dropped_at,
      entered_at, entry_event, id, idle_since, issue_key, number, refused_at, repo, rule,
      status) on public.pull_request_closes to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_deploys') is not null then
    grant select (attributed_at, deploy_id, merge_sha, number, repo)
      on public.pull_request_deploys to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_event_window_checks') is not null then
    grant select (failed_checks, head_sha, number, repo, settlement, unread, updated_at,
      version) on public.pull_request_event_window_checks to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_former_heads') is not null then
    grant select (event_at, head_sha, left_at, number, repo)
      on public.pull_request_former_heads to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_heads') is not null then
    grant select (attribution_absent_at, attribution_complete, attribution_refused_at,
      attribution_rule, attribution_source, base_ref, checked_at, ci_gave_up_sha,
      ci_head_version, ci_read_sha, ci_read_version, ci_record_expires_at, closed_at, event_at,
      facts_at, github_read_at, github_read_order, head_before_sha, head_ref, head_sha,
      issue_key, merge_commit_sha, merged_at, number, opened_at, read_via, reopen_event_at,
      repo, state, title, url) on public.pull_request_heads to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.pull_request_heads') and attnum > 0 and not attisdropped);
  if 'commit_keys' = any (present) then
    grant select (commit_keys) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'commit_keys_base' = any (present) then
    grant select (commit_keys_base) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'commit_keys_head' = any (present) then
    grant select (commit_keys_head) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'commit_keys_version' = any (present) then
    grant select (commit_keys_version) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'commit_trailer_keys' = any (present) then
    grant select (commit_trailer_keys) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'read_inputs_digest' = any (present) then
    grant select (read_inputs_digest) on public.pull_request_heads to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_link_reads') is not null then
    grant select (due_at, generation, number, repo)
      on public.pull_request_link_reads to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_moves_owed') is not null then
    grant select (number, repo, revision) on public.pull_request_moves_owed to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_reads_owed') is not null then
    grant select (linked_revision, number, owed_at, reads, reason, refused_as, refused_since,
      repo, revision, unreadable_revision) on public.pull_request_reads_owed to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_reviews') is not null then
    grant select (commit_sha, number, repo, review_id, reviewer, state, submitted_at,
      write_access) on public.pull_request_reviews to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_serving_window_checks') is not null then
    grant select (failed_checks, head_sha, number, repo, settlement, unread, updated_at)
      on public.pull_request_serving_window_checks to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_texts') is not null then
    grant select (base_ref, base_repo_id, body, body_trailer_keys, branch_keys, cited_issues,
      commit_keys, commit_messages, commit_trailer_keys, head_ref, head_repo, head_repo_id,
      head_sha, number, read_at, reading, repo, title, title_keys, updated_at)
      on public.pull_request_texts to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_window_checks') is not null then
    grant select (failed_checks, head_sha, number, repo, settlement, unread, updated_at,
      version) on public.pull_request_window_checks to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_window_facts') is not null then
    grant select (additions, approval_check_answered, approval_check_app_id,
      approval_check_asked, approval_check_asked_at, approval_check_completed_at,
      approval_check_conclusion, approval_check_head, approval_check_name,
      approval_check_run_id, approval_history, approval_history_at, changed_files, closed_head,
      conflicting_base_ref, conflicting_head, cross_repository, deletions, draft, event_at,
      head_sha, labels, mergeable_base_ref, mergeable_head, mergeable_read_at, number,
      queue_head, queue_request, queue_retry_at, queued, repo, review_decision,
      review_decision_head, stack_base, stack_base_ref, stack_head, stack_number, unread,
      unread_causes, updated_at) on public.pull_request_window_facts to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.pull_request_window_facts') and attnum > 0 and not attisdropped);
  if 'github_readiness' = any (present) then
    grant select (github_readiness) on public.pull_request_window_facts to dispatch_reader;
  end if;
  if 'github_readiness_fence' = any (present) then
    grant select (github_readiness_fence) on public.pull_request_window_facts to dispatch_reader;
  end if;
  if 'github_readiness_invalidated_at' = any (present) then
    grant select (github_readiness_invalidated_at) on public.pull_request_window_facts to dispatch_reader;
  end if;
  if to_regclass('public.pull_request_window_files') is not null then
    grant select (additions, base_ref, changed_files, deletions, files, head_sha, number,
      read_at, repo, unread) on public.pull_request_window_files to dispatch_reader;
  end if;
  if to_regclass('public.push_deliveries') is not null then
    grant select (ask_id, attempts, found_at, login, next_attempt_at, sent_at)
      on public.push_deliveries to dispatch_reader;
  end if;
  if to_regclass('public.push_subscriptions') is not null then
    grant select (created_at, device_label, last_failure_at, last_success_at, login, origin,
      session_generation) on public.push_subscriptions to dispatch_reader;
  end if;
  if to_regclass('public.push_waits') is not null then
    grant select (ask_id, found_at, login) on public.push_waits to dispatch_reader;
  end if;
  if to_regclass('public.question_document_revisions') is not null then
    grant select (artifact_id, weight, xid)
      on public.question_document_revisions to dispatch_reader;
  end if;
  if to_regclass('public.question_owner_revisions') is not null then
    grant select (artifact_id, issue_key, weight, xid)
      on public.question_owner_revisions to dispatch_reader;
  end if;
  if to_regclass('public.question_project_revisions') is not null then
    grant select (project_key, weight, xid) on public.question_project_revisions to dispatch_reader;
  end if;
  if to_regclass('public.question_version_revisions') is not null then
    grant select (artifact_id, number, weight, xid)
      on public.question_version_revisions to dispatch_reader;
  end if;
  if to_regclass('public.reference_excerpt_backoff') is not null then
    grant select (artifact_id, attempts, next_attempt_at, version)
      on public.reference_excerpt_backoff to dispatch_reader;
  end if;
  if to_regclass('public.reference_excerpt_freshness') is not null then
    grant select (artifact_id, version) on public.reference_excerpt_freshness to dispatch_reader;
  end if;
  if to_regclass('public.reference_excerpt_owed') is not null then
    grant select (artifact_id, version) on public.reference_excerpt_owed to dispatch_reader;
  end if;
  if to_regclass('public.refs') is not null then
    grant select (created_at, excerpt_block_id, excerpt_text, excerpt_version, from_id,
      from_kind, kind, source_seq, to_id, to_kind) on public.refs to dispatch_reader;
  end if;
  if to_regclass('public.refs_decisions_forms_owed') is not null then
    grant select (enqueued_at, id, kind) on public.refs_decisions_forms_owed to dispatch_reader;
  end if;
  if to_regclass('public.refs_decisions_forms_seed_owed') is not null then
    grant select (enqueued_at, id, kind)
      on public.refs_decisions_forms_seed_owed to dispatch_reader;
  end if;
  if to_regclass('public.refs_forms_owed') is not null then
    grant select (enqueued_at, id, kind) on public.refs_forms_owed to dispatch_reader;
  end if;
  if to_regclass('public.refs_grammar_owed') is not null then
    grant select (enqueued_at, id, kind) on public.refs_grammar_owed to dispatch_reader;
  end if;
  if to_regclass('public.refs_one_source_owed') is not null then
    grant select (enqueued_at, id, kind) on public.refs_one_source_owed to dispatch_reader;
  end if;
  if to_regclass('public.refs_one_source_seed_cursor') is not null then
    grant select ("position", after_id, done_at, kind)
      on public.refs_one_source_seed_cursor to dispatch_reader;
  end if;
  if to_regclass('public.refs_one_source_seed_owed') is not null then
    grant select (enqueued_at, id, kind) on public.refs_one_source_seed_owed to dispatch_reader;
  end if;
  if to_regclass('public.refs_result_forms_owed') is not null then
    grant select (enqueued_at, id, kind) on public.refs_result_forms_owed to dispatch_reader;
  end if;
  if to_regclass('public.refs_store_forms_owed') is not null then
    grant select (enqueued_at, id, kind) on public.refs_store_forms_owed to dispatch_reader;
  end if;
  if to_regclass('public.related_checks') is not null then
    grant select (actor_id, actor_kind, created_at, id, keyword_ms, meaning_ms, outcome,
      project_key, reason, related_count, search, source_artifact_id, source_ask_id,
      source_block_id, source_issue_key, source_kind, terms, total_ms)
      on public.related_checks to dispatch_reader;
  end if;
  if to_regclass('public.release_pass_receipts') is not null then
    grant select (build, completed_at, pass) on public.release_pass_receipts to dispatch_reader;
  end if;
  if to_regclass('public.repo_projects') is not null then
    grant select (created_at, created_by, is_default, project, renamed_to, repo)
      on public.repo_projects to dispatch_reader;
  end if;
  if to_regclass('public.request_key_steps') is not null then
    grant select (entry, id, idempotency_key, login, moved)
      on public.request_key_steps to dispatch_reader;
  end if;
  if to_regclass('public.request_keys') is not null then
    grant select (attempt, committed_at, created_at, headers, idempotency_key, leased_at, login,
      method, path, recovery, request_digest, response, status)
      on public.request_keys to dispatch_reader;
  end if;
  if to_regclass('public.route_roster') is not null then
    grant select (answered, expires_at, id, reason, reason_sent_at, retry_after, sent_at,
      sessions) on public.route_roster to dispatch_reader;
  end if;
  if to_regclass('public.route_roster_session_projects') is not null then
    grant select (id, projects) on public.route_roster_session_projects to dispatch_reader;
  end if;
  if to_regclass('public.search_coverage_counts') is not null then
    grant select (dead, items, kind, matched, model)
      on public.search_coverage_counts to dispatch_reader;
  end if;
  if to_regclass('public.search_coverage_deltas') is not null then
    grant select (dead, id, items, kind, matched, model)
      on public.search_coverage_deltas to dispatch_reader;
  end if;
  if to_regclass('public.search_coverage_filled') is not null then
    grant select (done_at, id) on public.search_coverage_filled to dispatch_reader;
  end if;
  if to_regclass('public.search_coverage_issues') is not null then
    grant select (dead, has_text, inputs, key, matched, model, waited_since)
      on public.search_coverage_issues to dispatch_reader;
  end if;
  if to_regclass('public.search_items') is not null then
    grant select (author, id, issue_key, kind, name, node_id, node_kind, project_key, search,
      text, written_at) on public.search_items to dispatch_reader;
  end if;
  if to_regclass('public.search_items_bm25_terms') is not null then
    grant select (counts, id, kind, length, lexemes, stamp)
      on public.search_items_bm25_terms to dispatch_reader;
  end if;
  if to_regclass('public.search_items_bm25_terms_fill') is not null then
    grant select (completed_at, done, force, id, kind, singleton)
      on public.search_items_bm25_terms_fill to dispatch_reader;
  end if;
  if to_regclass('public.search_items_fill') is not null then
    grant select (completed_at, done, id, kind, singleton)
      on public.search_items_fill to dispatch_reader;
  end if;
  if to_regclass('public.search_items_queue') is not null then
    grant select (id, item_id, kind) on public.search_items_queue to dispatch_reader;
  end if;
  if to_regclass('public.search_opened_hits') is not null then
    grant select (id, item_id, kind, opened_at, rank, search_id)
      on public.search_opened_hits to dispatch_reader;
  end if;
  if to_regclass('public.search_records') is not null then
    grant select (broadened, caller_id, caller_kind, client, embed_us, embedder,
      fallback_reason, filters, http_status, id, keywords_only, page_limit, page_offset,
      pipeline_version, result_ids, result_kinds, searched_at, shape, source, status, steps,
      text_version, total, total_us, words, words_cut) on public.search_records to dispatch_reader;
  end if;
  if to_regclass('public.search_term_queue') is not null then
    grant select (artifact_id, id, issue_key, item_id, kind, old_search, xid)
      on public.search_term_queue to dispatch_reader;
  end if;
  if to_regclass('public.search_term_stats') is not null then
    grant select (lexeme, ndoc, project_key) on public.search_term_stats to dispatch_reader;
  end if;
  if to_regclass('public.search_term_totals') is not null then
    grant select (items, project_key, refreshed_at, snapshot, snapshot_at)
      on public.search_term_totals to dispatch_reader;
  end if;
  if to_regclass('public.search_text_versions') is not null then
    grant select (body, body_from, event_id, event_seq, id, issue_key, kind, project_key,
      search, spec_artifact_id, spec_version, started_at)
      on public.search_text_versions to dispatch_reader;
  end if;
  if to_regclass('public.search_text_versions_fill') is not null then
    grant select (event_at, event_id, holder, id, reach, rules, token, updated_at)
      on public.search_text_versions_fill to dispatch_reader;
  end if;
  if to_regclass('public.search_text_versions_spec') is not null then
    grant select (event_seq, fill_token, id, spec_vector, spec_vector_bytes)
      on public.search_text_versions_spec to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_upkeep_counts') and attnum > 0 and not attisdropped);
  if 'dead' = any (present) then
    grant select (dead) on public.search_upkeep_counts to dispatch_reader;
  end if;
  if 'items' = any (present) then
    grant select (items) on public.search_upkeep_counts to dispatch_reader;
  end if;
  if 'kind' = any (present) then
    grant select (kind) on public.search_upkeep_counts to dispatch_reader;
  end if;
  if 'matched' = any (present) then
    grant select (matched) on public.search_upkeep_counts to dispatch_reader;
  end if;
  if 'model' = any (present) then
    grant select (model) on public.search_upkeep_counts to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_upkeep_enqueues') and attnum > 0 and not attisdropped);
  if 'content_hash' = any (present) then
    grant select (content_hash) on public.search_upkeep_enqueues to dispatch_reader;
  end if;
  if 'id' = any (present) then
    grant select (id) on public.search_upkeep_enqueues to dispatch_reader;
  end if;
  if 'kind' = any (present) then
    grant select (kind) on public.search_upkeep_enqueues to dispatch_reader;
  end if;
  if 'outcome' = any (present) then
    grant select (outcome) on public.search_upkeep_enqueues to dispatch_reader;
  end if;
  if 'write_xid' = any (present) then
    grant select (write_xid) on public.search_upkeep_enqueues to dispatch_reader;
  end if;
  if 'written_at' = any (present) then
    grant select (written_at) on public.search_upkeep_enqueues to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_upkeep_issues') and attnum > 0 and not attisdropped);
  if 'dead' = any (present) then
    grant select (dead) on public.search_upkeep_issues to dispatch_reader;
  end if;
  if 'has_text' = any (present) then
    grant select (has_text) on public.search_upkeep_issues to dispatch_reader;
  end if;
  if 'key' = any (present) then
    grant select (key) on public.search_upkeep_issues to dispatch_reader;
  end if;
  if 'matched' = any (present) then
    grant select (matched) on public.search_upkeep_issues to dispatch_reader;
  end if;
  if 'model' = any (present) then
    grant select (model) on public.search_upkeep_issues to dispatch_reader;
  end if;
  if 'waited_since' = any (present) then
    grant select (waited_since) on public.search_upkeep_issues to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_upkeep_mark_texts') and attnum > 0 and not attisdropped);
  if 'mark_id' = any (present) then
    grant select (mark_id) on public.search_upkeep_mark_texts to dispatch_reader;
  end if;
  if 'markdown' = any (present) then
    grant select (markdown) on public.search_upkeep_mark_texts to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_upkeep_marks') and attnum > 0 and not attisdropped);
  if 'id' = any (present) then
    grant select (id) on public.search_upkeep_marks to dispatch_reader;
  end if;
  if 'items' = any (present) then
    grant select (items) on public.search_upkeep_marks to dispatch_reader;
  end if;
  if 'key' = any (present) then
    grant select (key) on public.search_upkeep_marks to dispatch_reader;
  end if;
  if 'kind' = any (present) then
    grant select (kind) on public.search_upkeep_marks to dispatch_reader;
  end if;
  if 'source' = any (present) then
    grant select (source) on public.search_upkeep_marks to dispatch_reader;
  end if;
  if 'spec_version' = any (present) then
    grant select (spec_version) on public.search_upkeep_marks to dispatch_reader;
  end if;
  if 'title' = any (present) then
    grant select (title) on public.search_upkeep_marks to dispatch_reader;
  end if;
  if 'version_id' = any (present) then
    grant select (version_id) on public.search_upkeep_marks to dispatch_reader;
  end if;
  if 'written_at' = any (present) then
    grant select (written_at) on public.search_upkeep_marks to dispatch_reader;
  end if;
  if 'xid' = any (present) then
    grant select (xid) on public.search_upkeep_marks to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_upkeep_state') and attnum > 0 and not attisdropped);
  if 'activated_at' = any (present) then
    grant select (activated_at) on public.search_upkeep_state to dispatch_reader;
  end if;
  if 'ages_cursor' = any (present) then
    grant select (ages_cursor) on public.search_upkeep_state to dispatch_reader;
  end if;
  if 'ages_filled_at' = any (present) then
    grant select (ages_filled_at) on public.search_upkeep_state to dispatch_reader;
  end if;
  if 'holder' = any (present) then
    grant select (holder) on public.search_upkeep_state to dispatch_reader;
  end if;
  if 'id' = any (present) then
    grant select (id) on public.search_upkeep_state to dispatch_reader;
  end if;
  if 'marking' = any (present) then
    grant select (marking) on public.search_upkeep_state to dispatch_reader;
  end if;
  if 'older_seen_at' = any (present) then
    grant select (older_seen_at) on public.search_upkeep_state to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_upkeep_window_ages') and attnum > 0 and not attisdropped);
  if 'id' = any (present) then
    grant select (id) on public.search_upkeep_window_ages to dispatch_reader;
  end if;
  if 'kind' = any (present) then
    grant select (kind) on public.search_upkeep_window_ages to dispatch_reader;
  end if;
  if 'model' = any (present) then
    grant select (model) on public.search_upkeep_window_ages to dispatch_reader;
  end if;
  if 'written_at' = any (present) then
    grant select (written_at) on public.search_upkeep_window_ages to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_upkeep_window_slots') and attnum > 0 and not attisdropped);
  if 'slot' = any (present) then
    grant select (slot) on public.search_upkeep_window_slots to dispatch_reader;
  end if;
  if 'touched' = any (present) then
    grant select (touched) on public.search_upkeep_window_slots to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_word_counts') and attnum > 0 and not attisdropped);
  if 'items' = any (present) then
    grant select (items) on public.search_word_counts to dispatch_reader;
  end if;
  if 'project_key' = any (present) then
    grant select (project_key) on public.search_word_counts to dispatch_reader;
  end if;
  if 'word' = any (present) then
    grant select (word) on public.search_word_counts to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.search_word_projects') and attnum > 0 and not attisdropped);
  if 'cursor_id' = any (present) then
    grant select (cursor_id) on public.search_word_projects to dispatch_reader;
  end if;
  if 'cursor_kind' = any (present) then
    grant select (cursor_kind) on public.search_word_projects to dispatch_reader;
  end if;
  if 'items' = any (present) then
    grant select (items) on public.search_word_projects to dispatch_reader;
  end if;
  if 'listed' = any (present) then
    grant select (listed) on public.search_word_projects to dispatch_reader;
  end if;
  if 'project_key' = any (present) then
    grant select (project_key) on public.search_word_projects to dispatch_reader;
  end if;
  if 'relisted_word' = any (present) then
    grant select (relisted_word) on public.search_word_projects to dispatch_reader;
  end if;
  if 'relists' = any (present) then
    grant select (relists) on public.search_word_projects to dispatch_reader;
  end if;
  if to_regclass('public.server_build_announcements') is not null then
    grant select (announced_at, commit, emits, emits_fields, published_at, seq, tuple_kinds)
      on public.server_build_announcements to dispatch_reader;
  end if;
  if to_regclass('public.server_process_excerpts_owed_by_document') is not null then
    grant select (instance) on public.server_process_excerpts_owed_by_document to dispatch_reader;
  end if;
  if to_regclass('public.server_process_keyword_spec_vectors') is not null then
    grant select (instance, keyword_spec_vectors)
      on public.server_process_keyword_spec_vectors to dispatch_reader;
  end if;
  if to_regclass('public.server_process_mergeable_barriers') is not null then
    grant select (instance, read_since)
      on public.server_process_mergeable_barriers to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.server_process_message_id_forms') and attnum > 0 and not attisdropped);
  if 'instance' = any (present) then
    grant select (instance) on public.server_process_message_id_forms to dispatch_reader;
  end if;
  if to_regclass('public.server_process_rank_lock_order') is not null then
    grant select (instance, rank_lock_order)
      on public.server_process_rank_lock_order to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.server_process_search_upkeep') and attnum > 0 and not attisdropped);
  if 'instance' = any (present) then
    grant select (instance) on public.server_process_search_upkeep to dispatch_reader;
  end if;
  if to_regclass('public.server_process_version_forms') is not null then
    grant select (instance, version_forms)
      on public.server_process_version_forms to dispatch_reader;
  end if;
  if to_regclass('public.server_processes') is not null then
    grant select (commit, dashboard_build, embedder_identity, file_store, going_run_shape,
      heartbeat_at, instance, legion_state_intake, owner_lock_protocol, schema_creatable,
      schema_version, signing_keys, started_at) on public.server_processes to dispatch_reader;
  end if;
  if to_regclass('public.session_moves') is not null then
    grant select (consumed_at, created_at, expires_at, generation, generation_submicro, person,
      sandbox_uid, session_id, source_machine) on public.session_moves to dispatch_reader;
  end if;
  if to_regclass('public.session_owners') is not null then
    grant select (first_at, login, session_id) on public.session_owners to dispatch_reader;
  end if;
  if to_regclass('public.session_projects') is not null then
    grant select (first_at, project_key, session_id) on public.session_projects to dispatch_reader;
  end if;
  if to_regclass('public.session_projects_filled') is not null then
    grant select (filled_at) on public.session_projects_filled to dispatch_reader;
  end if;
  if to_regclass('public.session_reached_projects') is not null then
    grant select (first_at, project_key, session_id)
      on public.session_reached_projects to dispatch_reader;
  end if;
  if to_regclass('public.session_titles') is not null then
    grant select (session_id, title, titled_at) on public.session_titles to dispatch_reader;
  end if;
  if to_regclass('public.session_titles_backfill') is not null then
    grant select (session_id, singleton) on public.session_titles_backfill to dispatch_reader;
  end if;
  if to_regclass('public.spec_check_results') is not null then
    grant select (attempt, attestation, check_id, check_run_id, commit_sha, id, job, leg,
      procedure_digest, project_key, recorded_at, repository, run_id, seq, session, verdict)
      on public.spec_check_results to dispatch_reader;
  end if;
  if to_regclass('public.spec_check_run_reads') is not null then
    grant select (attempt, event, head_sha, outcome, project_key, read_at, reason, reason_code,
      repository, results, run_id, workflow_path) on public.spec_check_run_reads to dispatch_reader;
  end if;
  if to_regclass('public.spec_sources') is not null then
    grant select (branch, created_at, created_by, enabled, project_key, repo, updated_at)
      on public.spec_sources to dispatch_reader;
  end if;
  if to_regclass('public.suggestion_outcome_cursor') is not null then
    grant select (event_id, singleton) on public.suggestion_outcome_cursor to dispatch_reader;
  end if;
  if to_regclass('public.task_progress_owed') is not null then
    grant select (id, issue_key, owed_at) on public.task_progress_owed to dispatch_reader;
  end if;
  if to_regclass('public.text_tree_builds') is not null then
    grant select (build_commit, last_started, version)
      on public.text_tree_builds to dispatch_reader;
  end if;
  if to_regclass('public.text_tree_rebuild') is not null then
    grant select (after_id, after_owner, done, kind, through, version)
      on public.text_tree_rebuild to dispatch_reader;
  end if;
  if to_regclass('public.text_trees') is not null then
    grant select (created_at, mode, sum, tree, version) on public.text_trees to dispatch_reader;
  end if;
  if to_regclass('public.user_agent_pin') is not null then
    grant select (login, pinned_at, session_id) on public.user_agent_pin to dispatch_reader;
  end if;
  if to_regclass('public.user_agent_read') is not null then
    grant select (login, read_through, session_id) on public.user_agent_read to dispatch_reader;
  end if;
  if to_regclass('public.user_agent_reply_read') is not null then
    grant select (login, reply_id, session_id) on public.user_agent_reply_read to dispatch_reader;
  end if;
  if to_regclass('public.user_agent_state') is not null then
    grant select (cleared_before, login, session_id) on public.user_agent_state to dispatch_reader;
  end if;
  if to_regclass('public.user_agent_thread_dismissed') is not null then
    grant select (dismissed_at, login, message_id)
      on public.user_agent_thread_dismissed to dispatch_reader;
  end if;
  if to_regclass('public.user_ask_snooze') is not null then
    grant select (ask_id, login, snoozed_until) on public.user_ask_snooze to dispatch_reader;
  end if;
  if to_regclass('public.user_document_reads') is not null then
    grant select (artifact_id, login, read_at, version)
      on public.user_document_reads to dispatch_reader;
  end if;
  if to_regclass('public.user_issue_state') is not null then
    grant select (dismissed, issue_key, last_read_seq, login, pinned, seq)
      on public.user_issue_state to dispatch_reader;
  end if;
  if to_regclass('public.user_sessions') is not null then
    grant select (generation, login) on public.user_sessions to dispatch_reader;
  end if;
  if to_regclass('public.user_threads') is not null then
    grant select (artifact_id, dismissed_at, issue_key, kind, last_reply_id, login, project_key,
      read_through, replied_at, thread_id, unread, version)
      on public.user_threads to dispatch_reader;
  end if;
  if to_regclass('public.word_questions') is not null then
    grant select (about_words, answers, attempts, created_at, day, event_id, id, kind,
      last_error, model, next_attempt_at, person, project, source, state, text_key, verdict,
      words, written_at) on public.word_questions to dispatch_reader;
  end if;
  if to_regclass('public.word_records_cursor') is not null then
    grant select (event_id, singleton) on public.word_records_cursor to dispatch_reader;
  end if;
  if to_regclass('public.workflow_nodes') is not null then
    grant select (attributes, id, kind, made_at, made_by, source_event, state, supertag,
      visibility) on public.workflow_nodes to dispatch_reader;
  end if;
  if to_regclass('public.workflow_tuples') is not null then
    grant select (asserted, at, from_id, from_kind, kind, seq, source_event, to_id, to_kind,
      who) on public.workflow_tuples to dispatch_reader;
  end if;
  if to_regclass('public.write_suggestions') is not null then
    grant select (actor_id, actor_kind, created_at, id, outcome, outcome_at, outcome_detail,
      rank, role, source_artifact_id, source_ask_id, source_issue_key, source_kind,
      suggested_id, suggested_issue_key, suggested_kind, swept)
      on public.write_suggestions to dispatch_reader;
  end if;
  if to_regclass('public.writing_check_events') is not null then
    grant select (act_session, actor_id, actor_kind, created_at, detail, fields, id, method,
      outcome, project, reader, route, rules, token_id, write_id)
      on public.writing_check_events to dispatch_reader;
  end if;
end
$$;
