-- These grants let the read role read the task workflow's columns. Each column is named, so a
-- column that a later migration adds stays unreadable until a migration names it.
-- These columns stay unreadable. dispatch_reader_test.go names them in dispatchReaderNeverRead:
-- - qualified_need_activation.fence: the deployer's activation token. The finish and cancel
--   functions of 20261228190652_qualified_need_activation act on the row that holds it.
-- - request_key and request_digest of workflow_run_report_acceptances and of
--   workflow_run_report_refusals: hashes of a report request whose body holds the launch's
--   binding_id. A replay of the report presents the same key and digest.
-- - workflow_run_report_acceptances.original_reply: the stored answer that a replay of the report
--   returns to the bound submitter.
-- - contents of workflow_task_imports and of workflow_task_import_continuations: the imported
--   documents. They hold the binding_id of each launch, and a report's binding is checked
--   against them.
-- - workflow_task_slots.release_id: the fence that a request to open a closed task presents.
-- workflow_run_launches.binding_id stays unreadable, as before.
-- Revoke the older grants on request_keys.idempotency_key, request_digest and recovery.
-- Report replay retains copies of its key, digest and reply in these columns.
do $$
declare
  present text[];
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.artifact_reviews') and attnum > 0 and not attisdropped);
  if 'recorded_at' = any (present) then
    grant select (recorded_at) on public.artifact_reviews to dispatch_reader;
  end if;
  if to_regclass('public.check_result_supersessions') is not null then
    grant select (created_at, earlier_context, earlier_result_id, later_context, later_result_id,
      reason, recorded_by) on public.check_result_supersessions to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.check_result_supersessions') and attnum > 0 and not attisdropped);
  if 'legacy_branches_attested' = any (present) then
    grant select (legacy_branches_attested) on public.check_result_supersessions to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.check_results') and attnum > 0 and not attisdropped);
  if 'recorded_at' = any (present) then
    grant select (recorded_at) on public.check_results to dispatch_reader;
  end if;
  if 'run_branch' = any (present) then
    grant select (run_branch) on public.check_results to dispatch_reader;
  end if;
  if to_regclass('public.check_state_pull_scope_owed') is not null then
    grant select (generation, issue_key) on public.check_state_pull_scope_owed to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.check_state_sets') and attnum > 0 and not attisdropped);
  if 'pull_checks' = any (present) then
    grant select (pull_checks) on public.check_state_sets to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.check_states') and attnum > 0 and not attisdropped);
  if 'ci_job_name' = any (present) then
    grant select (ci_job_name) on public.check_states to dispatch_reader;
  end if;
  if 'ci_log_url' = any (present) then
    grant select (ci_log_url) on public.check_states to dispatch_reader;
  end if;
  if 'ci_result_id' = any (present) then
    grant select (ci_result_id) on public.check_states to dispatch_reader;
  end if;
  if to_regclass('public.delivery_rank_order_wakes') is not null then
    grant select (advanced, project_key, writer)
      on public.delivery_rank_order_wakes to dispatch_reader;
  end if;
  if to_regclass('public.issue_close_requests') is not null then
    grant select (actor, answered_at, children, code, expected_revision, issue_key, outcome, reason,
      request_id, revision) on public.issue_close_requests to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.issue_close_requests') and attnum > 0 and not attisdropped);
  if 'request_reason' = any (present) then
    grant select (request_reason) on public.issue_close_requests to dispatch_reader;
  end if;
  if to_regclass('public.project_repository_ids') is not null then
    grant select (project, recorded_at, repo, repository_id)
      on public.project_repository_ids to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.pull_request_heads') and attnum > 0 and not attisdropped);
  if 'base_sha' = any (present) then
    grant select (base_sha) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'base_sha_event_at' = any (present) then
    grant select (base_sha_event_at) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'base_sha_head' = any (present) then
    grant select (base_sha_head) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'base_sha_ref' = any (present) then
    grant select (base_sha_ref) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'base_sha_unordered' = any (present) then
    grant select (base_sha_unordered) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'held_repository_id' = any (present) then
    grant select (held_repository_id) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'pull_repository_id' = any (present) then
    grant select (pull_repository_id) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'pull_request_author' = any (present) then
    grant select (pull_request_author) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'pull_request_id' = any (present) then
    grant select (pull_request_id) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'verified_head_repository' = any (present) then
    grant select (verified_head_repository) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'verified_repository_event_at' = any (present) then
    grant select (verified_repository_event_at) on public.pull_request_heads to dispatch_reader;
  end if;
  if 'verified_repository_head_sha' = any (present) then
    grant select (verified_repository_head_sha) on public.pull_request_heads to dispatch_reader;
  end if;
  if to_regclass('public.qualified_need_activation') is not null then
    grant select (activated_at, singleton) on public.qualified_need_activation to dispatch_reader;
  end if;
  if to_regclass('public.qualified_need_legacy_instances') is not null then
    grant select (instance) on public.qualified_need_legacy_instances to dispatch_reader;
  end if;
  if to_regclass('public.repository_default_branch_read_retries') is not null then
    grant select (repo, retry_at)
      on public.repository_default_branch_read_retries to dispatch_reader;
  end if;
  if to_regclass('public.repository_default_branches') is not null then
    grant select (default_branch, read_at, repo)
      on public.repository_default_branches to dispatch_reader;
  end if;
  if to_regclass('public.request_keys') is not null then
    revoke select (idempotency_key, recovery, request_digest)
      on public.request_keys from dispatch_reader;
  end if;
  if to_regclass('public.workflow_merge_inclusions') is not null then
    grant select (head_sha, included, merge_sha, repo, reported_sha)
      on public.workflow_merge_inclusions to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.workflow_merge_inclusions') and attnum > 0 and not attisdropped);
  if 'accepted_attempt' = any (present) then
    grant select (accepted_attempt) on public.workflow_merge_inclusions to dispatch_reader;
  end if;
  if 'accepted_report' = any (present) then
    grant select (accepted_report) on public.workflow_merge_inclusions to dispatch_reader;
  end if;
  if 'pull_number' = any (present) then
    grant select (pull_number) on public.workflow_merge_inclusions to dispatch_reader;
  end if;
  if 'pull_request_id' = any (present) then
    grant select (pull_request_id) on public.workflow_merge_inclusions to dispatch_reader;
  end if;
  if 'repository_id' = any (present) then
    grant select (repository_id) on public.workflow_merge_inclusions to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.workflow_nodes') and attnum > 0 and not attisdropped);
  if 'plan_cancellation_answers' = any (present) then
    grant select (plan_cancellation_answers) on public.workflow_nodes to dispatch_reader;
  end if;
  if to_regclass('public.workflow_people_waits') is not null then
    grant select (acknowledged_event, ask_id, ask_revision, declaration_event, id, issue_key)
      on public.workflow_people_waits to dispatch_reader;
  end if;
  if to_regclass('public.workflow_plan_cancellation_answers') is not null then
    grant select (answer, event_id, plan_id, plan_kind, plan_version, request_body)
      on public.workflow_plan_cancellation_answers to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.workflow_plan_cancellation_answers') and attnum > 0 and not attisdropped);
  if 'event_ids' = any (present) then
    grant select (event_ids) on public.workflow_plan_cancellation_answers to dispatch_reader;
  end if;
  if to_regclass('public.workflow_review_checks_owed') is not null then
    grant select (generation, issue_key, receipt)
      on public.workflow_review_checks_owed to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.workflow_run_launches') and attnum > 0 and not attisdropped);
  if 'agent_key' = any (present) then
    grant select (agent_key) on public.workflow_run_launches to dispatch_reader;
  end if;
  if 'durable_reports' = any (present) then
    grant select (durable_reports) on public.workflow_run_launches to dispatch_reader;
  end if;
  if 'end_result' = any (present) then
    grant select (end_result) on public.workflow_run_launches to dispatch_reader;
  end if;
  if 'placement' = any (present) then
    grant select (placement) on public.workflow_run_launches to dispatch_reader;
  end if;
  if 'readiness_revision' = any (present) then
    grant select (readiness_revision) on public.workflow_run_launches to dispatch_reader;
  end if;
  if 'review_base' = any (present) then
    grant select (review_base) on public.workflow_run_launches to dispatch_reader;
  end if;
  if 'review_comparison' = any (present) then
    grant select (review_comparison) on public.workflow_run_launches to dispatch_reader;
  end if;
  if 'scope_end' = any (present) then
    grant select (scope_end) on public.workflow_run_launches to dispatch_reader;
  end if;
  if 'team_lifecycle_event_id' = any (present) then
    grant select (team_lifecycle_event_id) on public.workflow_run_launches to dispatch_reader;
  end if;
  if to_regclass('public.workflow_run_report_acceptances') is not null then
    grant select (key_owner, receipt_id, submitter_session)
      on public.workflow_run_report_acceptances to dispatch_reader;
  end if;
  if to_regclass('public.workflow_run_report_refusals') is not null then
    grant select (code, issue_key, key_owner, launch, reason, run_id, status, submitter_session)
      on public.workflow_run_report_refusals to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.workflow_run_reports') and attnum > 0 and not attisdropped);
  if 'check_serial' = any (present) then
    grant select (check_serial) on public.workflow_run_reports to dispatch_reader;
  end if;
  if 'historical_body' = any (present) then
    grant select (historical_body) on public.workflow_run_reports to dispatch_reader;
  end if;
  if 'protected_test_evidence' = any (present) then
    grant select (protected_test_evidence) on public.workflow_run_reports to dispatch_reader;
  end if;
  if 'pull_identity_checked' = any (present) then
    grant select (pull_identity_checked) on public.workflow_run_reports to dispatch_reader;
  end if;
  if 'pull_repository_id' = any (present) then
    grant select (pull_repository_id) on public.workflow_run_reports to dispatch_reader;
  end if;
  if 'pull_request_id' = any (present) then
    grant select (pull_request_id) on public.workflow_run_reports to dispatch_reader;
  end if;
  if 'result_pull_request' = any (present) then
    grant select (result_pull_request) on public.workflow_run_reports to dispatch_reader;
  end if;
  if 'review_check_generation' = any (present) then
    grant select (review_check_generation) on public.workflow_run_reports to dispatch_reader;
  end if;
  if 'task_decision' = any (present) then
    grant select (task_decision) on public.workflow_run_reports to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_attempt_inputs') is not null then
    grant select (attempt, attests, input_attempt, issue_key)
      on public.workflow_task_attempt_inputs to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_attempts') is not null then
    grant select (failure_round, fix_check, id, issue_key, plan_id, plan_version, previous_attempt,
      started_at, task, task_id, task_key, team_project, team_run)
      on public.workflow_task_attempts to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_carried_heads') is not null then
    grant select (base_ref, base_sha, head_sha, issue_key, pull_request, receipt_id, repository)
      on public.workflow_task_carried_heads to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.workflow_task_carried_heads') and attnum > 0 and not attisdropped);
  if 'joined_approvals' = any (present) then
    grant select (joined_approvals) on public.workflow_task_carried_heads to dispatch_reader;
  end if;
  if 'joined_scopes' = any (present) then
    grant select (joined_scopes) on public.workflow_task_carried_heads to dispatch_reader;
  end if;
  if 'joined_withdrawn' = any (present) then
    grant select (joined_withdrawn) on public.workflow_task_carried_heads to dispatch_reader;
  end if;
  if 'landed_sha' = any (present) then
    grant select (landed_sha) on public.workflow_task_carried_heads to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_ci_failures') is not null then
    grant select (check_id, fix, head, issue_key, repo, round, serial, source)
      on public.workflow_task_ci_failures to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.workflow_task_ci_failures') and attnum > 0 and not attisdropped);
  if 'ci_result_id' = any (present) then
    grant select (ci_result_id) on public.workflow_task_ci_failures to dispatch_reader;
  end if;
  if 'job_name' = any (present) then
    grant select (job_name) on public.workflow_task_ci_failures to dispatch_reader;
  end if;
  if 'log_url' = any (present) then
    grant select (log_url) on public.workflow_task_ci_failures to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_defects') is not null then
    grant select (attempt, issue_key, receipt) on public.workflow_task_defects to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_failure_rounds') is not null then
    grant select (failed, finished_at, id, inputs, issue_key, members, merged_into, released,
      reports) on public.workflow_task_failure_rounds to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_github_readiness_owed') is not null then
    grant select (basis, head, issue_key, number, pending, repository)
      on public.workflow_task_github_readiness_owed to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_import_continuations') is not null then
    grant select (issue_key, run_id)
      on public.workflow_task_import_continuations to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_imports') is not null then
    grant select (import_id, imported_at, issue_key, plan_id)
      on public.workflow_task_imports to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_issue_lifecycle') is not null then
    grant select (id, issue_key, seq, stops_work)
      on public.workflow_task_issue_lifecycle to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_pull_requests') is not null then
    grant select (issue_key, number, original_author, original_branch, repo, task_key)
      on public.workflow_task_pull_requests to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_readiness_base_tips') is not null then
    grant select (base_ref, observed_at, repo, sha)
      on public.workflow_task_readiness_base_tips to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_readiness_repositories') is not null then
    grant select (repo) on public.workflow_task_readiness_repositories to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_slots') is not null then
    grant select (archive, attempt, cancelled, closed_at, issue_key, readiness_revision, task_id,
      task_key) on public.workflow_task_slots to dispatch_reader;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.workflow_task_slots') and attnum > 0 and not attisdropped);
  if 'cancel_reason' = any (present) then
    grant select (cancel_reason) on public.workflow_task_slots to dispatch_reader;
  end if;
  if 'fixes_defect' = any (present) then
    grant select (fixes_defect) on public.workflow_task_slots to dispatch_reader;
  end if;
  if 'merges' = any (present) then
    grant select (merges) on public.workflow_task_slots to dispatch_reader;
  end if;
  if 'result_attempt' = any (present) then
    grant select (result_attempt) on public.workflow_task_slots to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_take_requests') is not null then
    grant select (attempt, issue_key, readiness_revision, request_id, task_key, team_project,
      team_run) on public.workflow_task_take_requests to dispatch_reader;
  end if;
  if to_regclass('public.workflow_task_waits') is not null then
    grant select (attempt, declared_at, ended_at, id, issue_key, launch, session, waiting_on,
      wake_at) on public.workflow_task_waits to dispatch_reader;
  end if;
end
$$;
