---
title: Checking a deploy
---
## Checking a deploy

After a deploy, check through the front proxy that the live socket, the keyed write path and the two keyed sends work.
Run the commands from a checkout of this repository with `bun install` run, each against `https://<dispatch>`, the deployment's dashboard origin, and the two sends from a browser signed in to it.
Behind IAP, steps 2, 3, 4 and 6 never reach Dispatch, because they carry no Google credential.
On `gcp:Dispatch`, run them from a pod of an `allowedNamespaces` namespace against `http://<hostname>.<namespace>.svc.cluster.local:8766`, which does not pass IAP or the front proxy.
`<token file>` holds an agent token (the shared one, or a full member's personal `dsp_` token from Settings → Agent tokens that is not read-only), and `<scratch issue>` is the key of an issue the checks may leave comments on.

1. `bun scripts/e2e/lib/h2-settings.ts https://<dispatch>/` exits 0: the proxy does not advertise [extended CONNECT](/legion/dispatch/server/live-socket-behind-a-proxy/).

2. Once the rollout has ended, run `curl -s https://<dispatch>/healthz` and require `"idempotency_keys":true`: clients retry writes under their keys without asking first, so a build without it can apply a retried write twice.
   A database outage can produce `503` with that field still true; it does not mean the build lacks keyed writes.

3. Run `bun scripts/e2e/lib/dispatch-keyed-comment.ts --url https://<dispatch> --bearer-file <token file> --issue <scratch issue>` while `/api/v1` is enabled.
   Require exit 0, a replayed `201`, `{"comments_with_body":1}` and `{"ok":true}`.

4. Repeat the command with `--cli` to check the CLI through a proxy that replaces the first POST's answer with `502`.
   Require exit 0, the same key on the repeated POST, a replayed `201`, `{"comments_with_body":1}` and `{"ok":true}`.

5. Check that a write between the identity read and subscription reaches the live feed.
   Save the `Cookie` request header from a signed-in browser's request to this deployment in `<cookie file>`.
   Run `bun scripts/e2e/lib/dispatch-live-events.ts --url https://<dispatch> --cookie-file <cookie file> --web-build dev --from-whoami --subscribe-after 30 --until <marker> --timeout 120`.
   After `{"subscribing_in":30}` prints, comment on `<scratch issue>` with `<marker>` in the body within those 30 seconds.
   Require the comment's `{"event": …}` line and exit 0.
   Delete `<cookie file>` afterwards: it signs in as you.

6. Run `bun scripts/e2e/lib/dispatch-live-events.ts --url https://<dispatch> --bearer-file <token file> --until <marker> --timeout 4200` to check reconnection when the socket reaches its random age between `LiveSocketMinAge` and `LiveSocketMaxAge`; the 70-minute timeout outlasts `LiveSocketMaxAge`.
   After `{"close":4001,"reason":"max age"}` and the next `resubscribed` line print, comment on `<scratch issue>` with `<marker>` in the body.
   Require its event and exit 0; exit 1 means the probe failed or timed out, and 2 means a usage error.

7. A send across a reload: on the Agents page, open a live agent's row, set the browser offline (the developer tools' Network panel), send a message, and reload the tab, confirming the browser's prompt to leave.
   Within five minutes of the send, set the browser online and open the Agents page again in the same tab.
   The message lands: the row shows it once and the agent receives it once.

8. A broadcast across an outage: tick two live agents, set the browser offline and press Send.
   After 30 seconds the send's row reads `Still sending to 2 agents — Dispatch has not confirmed it yet. It keeps trying, and the broadcast is made once.` with **Stop trying**.
   Set the browser online, and check that the broadcast's page lists each agent once with one delivery; if the page does not open by itself, open it from the send's row.

## Checking open pull requests for daemon proof

Set `DISPATCH_DAEMON_PROOF_CENSUS` to a distinct request identifier for this deployment.
An unset or empty value disables the census.
An opted-in process runs it once at startup without delaying service.
It reads Dispatch's existing database and uses the configured conflict worker to check whether acceptance still counts after a merge of the base branch.
It does not write workflow records.

In the restricted Dispatch application logs, match `census_request` and `release` to the deployment, and use one report rather than summing reports from replicas.
The summary gives the database `snapshot` time, repository scope, `examined` count, each repository's reconciliation `pass_id` and coverage, and the overall `status`.
Each affected or unread pull request has an entry keyed by repository, number and head.
Losses include the issue and task, place and run identifiers, labeled `current_gate`, `cutover_gate` or `per_pull_request`.
A classification loss can occur even where no acceptance step is required.
A pull request on its issue's Legion branch keeps its classification without a run.

Only a `complete` report with a nonempty examined set and no loss entries shows zero impact.
Each repository needs an inventory of every open pull request, including drafts.
Where the merge bot runs, the census takes the inventory from a reconciliation that reads the repository whole.
While GitHub's events keep the merge window, such a read comes only at a cold start and once an hour, so where none completes within one reconciliation period the census reads the open list directly, as below, and still attributes each pull request by its merge bot claim.
Where the merge bot is off, the census reads the open list and the default branch head directly from GitHub without writing any window facts.
It uses that branch head to check whether an earlier acceptance still counts.

A missing or incomplete inventory, a missing or mismatched stored head, unread attribution, unavailable carry evidence, or a database failure leaves the reading incomplete.
A head that Dispatch checked and found has no issue is not unread.
An empty enumeration cannot establish zero impact.
For a missing stored head, wait for the next webhook or use Dispatch's existing webhook redelivery.
The census does not fill in the head itself.
Deploy with a fresh request identifier to repeat the read, and remove the setting when the census is no longer needed.
