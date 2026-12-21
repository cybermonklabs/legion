# Rolling back below the release that answers for a stopped agent

The release with daemon API contract entry `20261221064404` (`questions-for-controller`) answers for a stopped agent; `legion version --contracts` lists a build's entries.
Before you start an older image without the answer loop, stop the listener from handing it questions and remove the outbox rows that the older daemon cannot decode.
Use the connection procedure in [Reaching the daemon's database by hand](../../kubernetes.md#reaching-the-daemons-database-by-hand) for the SQL of steps 2 and 3.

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

2. Run the ways back of the migrations that the database records and the target release does not hold, in the order that [The ways back a rollback runs](../../kubernetes.md#the-ways-back-a-rollback-runs) gives.
   Run each project-scoped block once for each project, and each database-wide block once.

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
