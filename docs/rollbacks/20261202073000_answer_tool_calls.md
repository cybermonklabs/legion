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
   Select every recorded migration absent from the target with the [general rollback selection rule](20261201223437_done_by_checks.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass).
   Follow each migration's own rollback procedure and dependency order, newest release first, not migration stamp order.
   Run each project-scoped procedure or block once for each project.
   Run each database-wide procedure or block once.
   Leave migrations with no way back recorded.

   If the target release predates the release that closes an issue when its checks pass, follow the [done by checks rollback](../kubernetes.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass) at the position its procedure specifies in the release order.
   Run its block A once for each project.
   Run its block B once, after block A ran for every project.
   Run block B only if the target release also lacks `20261201223437`.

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
