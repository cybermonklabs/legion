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

2. Compare the target release's migrations with the database's recorded versions.
   Use `git ls-tree -r --name-only <tag> packages/daemon/internal/store/migrations` for the target release's tag.
   Use `select version from schema_version order by version desc` for the recorded versions.
   Run the ways back of only the recorded versions that the target release lacks, in this order:

   - `20261205174728_release_cyber_policy_holds`: run the [cyber-policy holds rollback](20261205174728_release_cyber_policy_holds.md).

   - `20261205154717_claim_starting_since`: run the way back in the header of `20261205154717_claim_starting_since.up.sql` ([claim starting time rollback](20261205154717_claim_starting_since.md)).

   - `20261204085751_cap_prompt`: run the [cap prompt rollback](20261204085751_cap_prompt.md#rolling-back-the-release-that-keeps-the-caps-prompt-for-its-agent).
     Run it once, in the first project's session.

   - `20261204000500_stacked_merge_snapshots`: run the [stacked merge snapshots rollback](20261204000500_stacked_merge_snapshots.md#rolling-back-the-release-that-clears-stacked-merge-snapshots).

   - `20261204000400_tree_run`: run the [tree run rollback](20261204000400_tree_run.md#rolling-back-the-release-that-reads-the-trees-run).

   - `20261204000300_delivery_branch`: run the [delivery branch rollback](20261204000300_delivery_branch.md).

   - `20261204000201_waited_starts`: run the [waited starts rollback](20261204000201_waited_starts.md).

   - `20261204000200_step_wait`: run the [step wait rollback](20261204000200_step_wait.md).

   - `20261204000100_task_held`: run the [held task rollback](20261204000100_task_held.md).

   - `20261203110224_claim_session_agent`: run the [claim session agent rollback](20261203110224_claim_session_agent.md#rolling-back-the-release-that-records-the-agent-of-a-claims-session).

   - `20261203093000_outbox_kind_agent_message`: run the [agent-message outbox kind rollback transaction](20261203093000_outbox_kind_agent_message.md#rolling-back-the-release-that-adds-the-agent-message-outbox-kind).
     It is also in `20261203093000_outbox_kind_agent_message.up.sql`'s header.
     It deletes queued `agent_message` rows, including their wakes, and the kind from `outbox_kinds` if that table exists.
     It deletes its version row so the roll-forward inserts the kind again.

   - `20261203085337_phase_step_key`: run the [phase step key rollback](20261203085337_phase_step_key.md).
     Run it once, in the first project's session.

   - `20261203030347_outbox_kinds`: run the [outbox kinds rollback transaction](20261203030347_outbox_kinds.md#rolling-back-the-release-that-keeps-the-outboxs-kinds-in-a-table).

   - `20261203030000_merged_into_issue_base`: run the [stacked merges rollback transaction](20261203030000_merged_into_issue_base.md#rolling-back-the-release-that-records-stacked-merges).

   - `20261202160500_branch_refusals`: run the [branch refusals rollback transaction](20261202160500_branch_refusals.md#rolling-back-the-release-that-ends-a-branch-row-github-refuses-for-good).

   - `20261202072700_pull_requests_by_task`: run the way back in the last paragraph of `20261202072700_pull_requests_by_task.up.sql`'s header.
     Run it before the task copies' way back, which drops `plan_tasks.branch` that it reads.

   - `20261202072600_task_copies`: run the way back in the last paragraph of `20261202072600_task_copies.up.sql`'s header.

   - `20261201223438_merged_new_work`: run the [merged new work rollback](../kubernetes.md#rolling-back-the-release-that-adds-the-request-kind-the-merge-read-kind-and-the-never-merged-column).

   If the target release predates the release that closes an issue when its checks pass, next follow the [done by checks rollback](../kubernetes.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass).
   Run its block A once for each project.
   Run its block B only if the target release also lacks `20261201223437`.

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
Migrations `20261202073000` through `20261202073007` create the answer records and add their fields, and carry no way back.
Migration `20261203093000` adds the answer loop's outbox kind.
`20261203030347_outbox_kinds`, `20261203030000_merged_into_issue_base` and `20261202160500_branch_refusals` sort after the answer table migrations, yet a database can record them before any of those answer migrations.
After step 2, the database reports the newest version it still records.
