20261202073000_answer_tool_calls, of dispatch://INFRA-204 ([Rolling back below the release that answers for a stopped agent](#rolling-back-below-the-release-that-answers-for-a-stopped-agent)), adds the table `answer_tool_calls`, empty, one row for each tool call that an answer to a stopped agent's question makes, keyed by the question and the call's place among that answer's calls, and touches none of the six, so the block holds over it and leaves the table standing, which the earlier release names in no statement; it carries no way back.

#### Rolling back below the release that answers for a stopped agent

Use `legion version --contracts` to identify the build that has the `questions-for-controller` entry `20261201073238`.
Before you start an older image without the answer loop, stop the listener from handing it questions and remove the incompatible outbox rows.
Use the connection procedure in [Reaching the daemon's database by hand](../kubernetes.md#reaching-the-daemons-database-by-hand) for the SQL of steps 2 and 3.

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

2. Run the ways back of the versions the database recorded and the rollback goes past, newest first.
   If the database recorded `20261204000300`, `20261204000201`, `20261204000200` or `20261204000100`, first run the [delivery branch](20261204000300_delivery_branch.md), [waited starts](20261204000201_waited_starts.md), [step wait](20261204000200_step_wait.md) and [held task](20261204000100_task_held.md) rollbacks in that order, each where recorded.
   If the database recorded `20261203110224`, next run the [claim session agent rollback](20261203110224_claim_session_agent.md#rolling-back-the-release-that-records-the-agent-of-a-claims-session).
   If the database recorded `20261203093000`, next run this [agent-message outbox kind rollback transaction](20261203093000_outbox_kind_agent_message.md#rolling-back-the-release-that-adds-the-agent-message-outbox-kind), before you start the older image.
   This is the rollback transaction of `20261203093000_outbox_kind_agent_message.up.sql`'s header.

   ```sql
   begin;
   delete from outbox where kind = 'agent_message';
   do $$ begin
     if to_regclass('outbox_kinds') is not null then
       delete from outbox_kinds where kind = 'agent_message';
     end if;
   end $$;
   delete from schema_version where version = 20261203093000;
   commit;
   ```

   It deletes queued `agent_message` rows, including their wakes, and deletes the `agent_message` row from `outbox_kinds` if the table exists.
   It deletes its own version row so the roll-forward inserts the kind again.
   If the older image predates the phase step key and the database recorded `20261203085337`, next run the [phase step key rollback](20261203085337_phase_step_key.md) once, in the first project's session.
   If the older image predates the outbox kinds table and the database recorded `20261203030347`, next run the [outbox kinds rollback transaction](20261203030347_outbox_kinds.md#rolling-back-the-release-that-keeps-the-outboxs-kinds-in-a-table).
   If the older image predates stacked merge records and the database recorded `20261203030000`, next run the [stacked merges rollback transaction](20261203030000_merged_into_issue_base.md#rolling-back-the-release-that-records-stacked-merges).
   If the older image predates branch refusals and the database recorded `20261202160500`, next run the [branch refusals rollback transaction](20261202160500_branch_refusals.md#rolling-back-the-release-that-ends-a-branch-row-github-refuses-for-good).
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
Migrations `20261202073000` through `20261202073007` create the answer records and add their fields, including `claims.cyber_policy_sessions`, and carry no way back.
Migration `20261203093000` adds the answer loop's outbox kind.
`20261203030347_outbox_kinds`, `20261203030000_merged_into_issue_base` and `20261202160500_branch_refusals` sort after all nine original answer migrations, yet a database can record them before any of those answer migrations.
After step 2, the database reports the newest version it still records.
