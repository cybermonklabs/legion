20261202073000_answer_tool_calls, of dispatch://INFRA-204 ([Rolling back below the release that answers for a stopped agent](#rolling-back-below-the-release-that-answers-for-a-stopped-agent)), adds the table `answer_tool_calls`, empty, one row for each tool call that an answer to a stopped agent's question makes, keyed by the question and the call's place among that answer's calls, and touches none of the six, so the block holds over it and leaves the table standing, which the earlier release names in no statement; it carries no way back.

#### Rolling back below the release that answers for a stopped agent

Use `legion version --contracts` to identify the build that has the `questions-for-controller` entry `20261201073238`.
Before you start an older image without the answer loop, stop the listener from handing it questions and remove the incompatible outbox rows.

1. Stop every daemon that uses the database, for every project.
   The listener keeps the last `answering` flag without an expiry.
   An older daemon does not clear it or consume messages that the listener hands off.
   Run this command once for each project before you start the older image.
   Set `LISTENER_URL` to the internal listener's base URL and `LISTENER_BEARER` to its API bearer, not a session token.
   Set `LEGION_PROJECT` to the lowercase Legion project token.
   Set `LEGION_ROLE_TOKEN` to a role token of that project (`legion-<project>-<issue in lowercase>-<role>`).

   ```bash
   # Disable this project's answer hand-offs before rollback.
   (
     set -eo pipefail
     put_url="${LISTENER_URL%/}/v1/legion/projects/${LEGION_PROJECT:?}"
     read_url="${LISTENER_URL%/}/v1/legion/agents/roles/${LEGION_ROLE_TOKEN:?}"
     updated_at=$(date -u +%FT%T.%3NZ)
     body=$(jq -cn --arg time "$updated_at" '{answering: false, updated_at: $time}')
     printf 'PUT %s\n%s\n' "$put_url" "$body"
     printf 'Authorization: Bearer %s\n' "${LISTENER_BEARER:?}" |
       curl -sS --fail-with-body --max-time 30 --header @- --header 'Content-Type: application/json' \
         --request PUT --data "$body" "$put_url"
     printf '\nGET %s\n' "$read_url"
     printf 'Authorization: Bearer %s\n' "$LISTENER_BEARER" |
       curl -sS --fail-with-body --max-time 30 --header @- "$read_url" |
       jq -er 'select(.answering == false) | "answering: false"'
   )
   ```

   The final read prints `answering: false`.
   If the command fails or does not print that line, do not start the older image.

2. Run the ways back in descending version order for the versions the database recorded and the rollback goes past.
   If the older image predates stacked merge records and the database recorded `20261203030000`, first run the [stacked merges rollback transaction](20261203030000_merged_into_issue_base.md#rolling-back-the-release-that-records-stacked-merges).
   If the older image predates branch refusals and the database recorded `20261202160500`, run the [branch refusals rollback transaction](20261202160500_branch_refusals.md#rolling-back-the-release-that-ends-a-branch-row-github-refuses-for-good) next.
   If the database recorded `20261202074000`, run the following transaction next, before you start the older image.
   Use the connection procedure in [Reaching the daemon's database by hand](../kubernetes.md#reaching-the-daemons-database-by-hand).
   This is the rollback transaction in the header of `20261202074000_outbox_kinds_with_the_agent_message.up.sql`.

   ```sql
   begin;
   delete from outbox where kind = 'agent_message';
   alter table outbox drop constraint if exists outbox_kind_check;
   alter table outbox add constraint outbox_kind_check check (kind in (
     'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
     'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
     'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
     'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
     'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
     'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
     'state_change', 'state_admission', 'state_boot', 'retro_bound', 'project_controller_publish',
     'close_read', 'close_wait_publish', 'merge_read', 'task_branch'));
   delete from schema_version where version = 20261202074000;
   commit;
   ```

   The delete removes queued messages to released agents, including their wakes.
   The transaction restores the 41-kind list from `20261202072600_task_copies` and keeps queued `task_branch` and `project_controller_publish` rows.
   Removing the version row makes roll-forward restore `agent_message` after the older kind lists.
   If the older image predates pull requests by task and the database recorded `20261202072700`, run the way back in the last paragraph of the header of `20261202072700_pull_requests_by_task.up.sql` before the task copies' way back.
   It reads `plan_tasks.branch`, which the task copies' way back drops.
   If the older image also predates task copies and the database recorded `20261202072600`, run the way back in the last paragraph of the header of `20261202072600_task_copies.up.sql` next.
   If the older image also predates [merged new work](../kubernetes.md#rolling-back-the-release-that-adds-the-request-kind-the-merge-read-kind-and-the-never-merged-column) or [done by checks](../kubernetes.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass), run their ways back next for the versions the database recorded, in descending version order.

3. If the older image predates the answer notices, remove queued `agent-question` and `agent-decision` notices while all daemons are still stopped.
   The older outbox decoder does not know their payload fields.
   This removes the notices, not their question records.

   ```sql
   delete from outbox
   where kind in ('notice', 'controller_notice')
     and payload->>'kind' in ('agent-question', 'agent-decision');
   ```

4. If the older image predates tmux session stores, remove `runtime.tmux.session_store` and `runtime.tmux.session_dsn_file`.
   The older daemon cannot resume a tmux session from the database.
   Before that rollback, finish or stop work whose next launch must resume one of those sessions.

Leave the answer tables and the other answer migration records in place.
Migrations `20261202073000` through `20261202073007` create the answer records and add their fields, including `claims.cyber_policy_sessions`.
In version order they follow `20261202072700_pull_requests_by_task` and precede `20261202074000`, the only answer migration that changes the outbox kind list.
`20261203030000_merged_into_issue_base` and `20261202160500_branch_refusals` both sort after all nine, yet a database can record either before any answer migration.
After step 2, the database reports the newest version it still records: `20261203030000` if its row remains, otherwise `20261202160500` if its row remains, otherwise `20261202073007` if the store recorded it.
