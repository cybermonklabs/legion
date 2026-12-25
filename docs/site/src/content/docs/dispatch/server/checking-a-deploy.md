---
title: Checking a deploy
---
## Checking a deploy

After a deploy, check through the front proxy that the live socket, the keyed write path and the two keyed sends work.
Run the commands from a checkout of this repository with `bun install` run, each against `https://<dispatch>`, the deployment's dashboard origin, and the two sends from a browser signed in to it.
`<token file>` holds an agent token (the shared one, or a personal `dsp_` token from Settings → Agent tokens), and `<scratch issue>` is the key of an issue the checks may leave comments on.

1. `bun scripts/e2e/lib/h2-settings.ts https://<dispatch>/` exits 0: the proxy does not advertise [extended CONNECT](/legion/dispatch/server/live-socket-behind-a-proxy/).

2. `curl -s https://<dispatch>/healthz` prints a body with `"idempotency_keys":true`: this build [judges `Idempotency-Key`](/legion/dispatch/server/keyed-writes/).
   The field is a fact of the build, so a `503` for a database that is down carries it too;
   a body without it is a Dispatch that would make a retried write twice, and the `dispatch` command sends a failed write again under its key and asks nothing first, so that build must not serve.

3. `bun scripts/e2e/lib/dispatch-keyed-comment.ts --url https://<dispatch> --bearer-file <token file> --issue <scratch issue>` posts one comment twice under one `Idempotency-Key`, as a page whose first answer was lost asks again.
   It passes when the repeat is Dispatch's stored answer and the issue holds the comment once:
   it prints `{"post":2,…,"replayed":"?1","status":201}`, `{"comments_with_body":1}` and `{"ok":true}`, and exits 0 (`scripts/e2e/docs/lib/dispatch-keyed-comment.md` lists every line and failure).

4. The same command with `--cli` has this checkout's `dispatch comment` post it, through a proxy on `127.0.0.1` that hands the command a gateway's `502` page in place of Dispatch's answer to its first POST, so the command asks again under its own key.
   It passes when it prints two `proxy` lines for that POST under one `key`, the first `"answered":502` and the second `"replayed":"?1"`, then `{"cli":{"code":0,…,"stdout":"Posted comment <id>"}}`, `{"comments_with_body":1}` and `{"ok":true}`, and exits 0.

5. A page opened while a write commits shows it (INFRA-292).
   Save the `Cookie` request header a browser signed in to the deployment sends (the developer tools' Network panel, any request to `https://<dispatch>`) to `<cookie file>`, and run `bun scripts/e2e/lib/dispatch-live-events.ts --url https://<dispatch> --cookie-file <cookie file> --web-build dev --from-whoami --subscribe-after 30 --until <marker> --timeout 120`.
   It reads `GET /auth/whoami` as you, prints `{"whoami":{"event_head":"<id>","login":"<you>"}}` and `{"subscribing_in":30}`, and only then opens `/ws/live` with `web_build=dev` from that `event_head`, as a page resumes its first subscription.
   Inside those 30 seconds, comment on `<scratch issue>` with `<marker>` in the body: the comment commits after whoami answered and before the socket opens.
   It passes when it prints the comment's `{"event": …}` line and exits 0; it exits 1 when the 120 seconds end first.
   Delete `<cookie file>` afterwards: it signs in as you.

6. `bun scripts/e2e/lib/dispatch-live-events.ts --url https://<dispatch> --bearer-file <token file> --until <marker> --timeout 4200` holds one `events` subscription on `GET /ws/live` for up to 70 minutes, longer than the 30 to 60 minutes a socket lives, under the bearer the file holds.
   It prints one JSON line per frame: `{"event": …}` for each event, `{"close": <code>, "reason": "…"}` when the socket closes, `{"resubscribed": "<id>"}` when it opens the next socket and resumes after the newest event it holds, and `{"duplicate": "<id>"}` for an event it already printed.
   Once a `{"close":4001,"reason":"max age"}` line and the `resubscribed` line after it have printed, comment on any issue with `<marker>` in the body:
   the probe exits 0 when that event arrives on the new socket, and 1 when the 70 minutes end first (2 is a usage error).

7. A send across a reload: on the Agents page, open a live agent's row, set the browser offline (the developer tools' Network panel), send a message, and reload the tab, confirming the browser's prompt to leave.
   Within five minutes set the browser online and open the Agents page again in the same tab.
   The message lands: the row shows it once and the agent receives it once.

8. A broadcast across an outage: tick two live agents, set the browser offline and press Send.
   After 30 seconds the send's row reads `Still sending to 2 agents — Dispatch has not confirmed it yet. It keeps trying, and the broadcast is made once.` with **Stop trying**.
   Set the browser online: the page opens the broadcast, which lists each agent once with one delivery.

## Checking open pull requests for daemon proof

Set `DISPATCH_DAEMON_PROOF_CENSUS` to a distinct request identifier for this deployment. An unset or empty value disables the census. An opted-in process runs it once at startup without delaying service. It reads Dispatch's existing database and uses the configured conflict worker to check whether acceptance still counts after a merge of the base branch. It does not write workflow records.

In the restricted Dispatch application logs, match `census_request` and `release` to the deployment, and use one report rather than summing reports from replicas. The summary gives the database `snapshot` time, repository scope, `examined` count, each repository's reconciliation `pass_id` and coverage, and the overall `status`. Each affected or unread pull request has an entry keyed by repository, number and head. Losses include the issue and task, place and run identifiers, labeled `current_gate`, `cutover_gate` or `per_pull_request`. A classification loss can occur even where no acceptance step is required. A pull request on its issue's Legion branch keeps its classification without a run.

Only a `complete` report with a nonempty examined set and no loss entries shows zero impact. Each repository needs an inventory of every open pull request, including drafts. Where the merge bot runs, the census takes the inventory from a reconciliation that reads the repository whole. While GitHub's events keep the merge window, such a read comes only at a cold start and once an hour, so where none completes within one reconciliation period the census reads the open list directly, as below, and still attributes each pull request by its merge bot claim. Where the merge bot is off, the census reads the open list and the default branch head directly from GitHub without writing any window facts. It uses that branch head to check whether an earlier acceptance still counts.

A missing or incomplete inventory, a missing or mismatched stored head, unread attribution, unavailable carry evidence, or a database failure leaves the reading incomplete. A head that Dispatch checked and found has no issue is not unread. An empty enumeration cannot establish zero impact. For a missing stored head, wait for the next webhook or use Dispatch's existing webhook redelivery. The census does not fill in the head itself. Deploy with a fresh request identifier to repeat the read, and remove the setting when the census is no longer needed.
