# Deploy

Compose definitions run the on-prem Envoy listener, the Dispatch server against an external
database, and a single-node Envoy with its own NATS. All services use host networking. The
listener serves `127.0.0.1:9020` for local session registration and webhook ingress; Dispatch
serves `127.0.0.1:8766` by default for the SPA, Google sign-in through a Cognito sign-in pool or
with Google directly, and the native Dispatch API.

## Host configuration lives in `compose/.env`

Docker Compose reads `compose/.env` next to the compose files on every
`docker compose` invocation, so the host's Dispatch settings belong there — not
in a shell session. A `docker compose up` run by anyone (or any agent) then
reproduces the same deployment; exported variables only override it.
`compose/.env` holds secrets and is git-ignored; `compose/dispatch.env.example`
is the template for Dispatch:

```bash
cp compose/dispatch.env.example compose/.env
$EDITOR compose/.env
```

For browser access over the tailnet, bind Dispatch to the host's Tailscale
IPv4 address and allow the plain-HTTP session cookie. The tailnet link is
already encrypted; nothing else on the host can reach that address:

```
DISPATCH_LISTEN_HOST=100.x.y.z        # tailscale ip -4
DISPATCH_SERVER_URL=http://example-host-devbox:8766 # the exact browser URL and sign-in callback origin
DISPATCH_INSECURE_COOKIE=1            # cookies over the http:// tailnet URL
```

Never bind `0.0.0.0`: that exposes the sign-in endpoints and session cookies on
every interface.

## Image

The listener and Dispatch share the image built by `../docker/Dockerfile`. Its
build context is the repository root: a Bun stage builds the SPA and generates
the Go contracts, then a Go stage builds `envoy-listener` and `envoy-dispatch`.

`ENVOY_IMAGE_TAG` has no Compose default. `scripts/up-listener.sh` and
`scripts/up-dispatch.sh` set it to `local` for a checkout build. A host synced
without the Dockerfile must set a published image tag and pull it:

```bash
export ENVOY_IMAGE_TAG=<sha-or-release-tag>
docker compose -f compose/dispatch.compose.yml pull
docker compose -f compose/dispatch.compose.yml up -d
```

## Auto-deployer

`scripts/autodeploy.sh` reads the manifest digest and the `org.opencontainers.image.revision`
annotation from the same image index behind `latest`. It leaves the service unchanged if the
digest is missing or invalid, or the revision does not match one of the last 30 commits on `main`.
`release-envoy-listener.yaml` advances `latest` after its own release checks pass, without waiting for CI.
The deployer creates a `pg_dump`, then pulls and starts `dispatch` by that digest, not by resolving
the commit tag. It retains the ten newest pre-deploy dumps. Its
defaults target the devbox; set `REPO`, `COMPOSE_PROJECT`, or `BACKUPS` to run
against another checkout, Compose project, or dump directory.
It skips a deployment when fetching fails or origin's `main` bookmark is missing or conflicted.

The newest image drops the tables of the one-time fills, and the deployer starts it without asking.
Where [the upgrade guide](../../../docs/site/src/content/docs/dispatch/running-dispatch.md#migrations) asks for `legion-envoy-v51.1.1` first, for a late upgrade or on an old backup, take these steps from `packages/envoy/deploy`, with your own `COMPOSE_PROJECT` in place of `envoy-dispatch` if you set one:

1. Stop the deployer's service, and keep it from starting with the host.

2. Set `ENVOY_IMAGE_TAG=51.1.1` in `compose/.env`, and unset it in the shell, which overrides the file.
   A release's image has the version alone as its tag, not `legion-envoy-v51.1.1`.

3. On an old backup, now restore the database and raise its event ids, as the upgrade guide says.

4. Start `legion-envoy-v51.1.1` with `docker compose -p envoy-dispatch -f compose/dispatch.compose.yml pull dispatch` and then `docker compose -p envoy-dispatch -f compose/dispatch.compose.yml up -d --no-deps dispatch`.

5. Once the guide's query answers `0`, start the deployer's service again, and let it start with the host.
   `compose/.env` names another image than the newest one, so the deployer takes a dump, replaces `legion-envoy-v51.1.1` and records the new image.

The deployer compares the newest image with `compose/.env`, never with the container that runs.
While that file names the newest image, a pass starts nothing, so after a restore start Dispatch yourself with the second command of step 4, and with `ENVOY_IMAGE_TAG` unset in the shell.

Both the deployer and `scripts/up-dispatch.sh` need a running Docker daemon, the Compose plugin
(`docker compose version` must succeed), and `python3`. The deployer also needs `docker buildx`
to read `latest`'s digest and revision with `imagetools inspect`.

The tests need no Docker daemon. Bazel supplies standalone Compose 2.12.2 and 2.40.3. Both
resolve the real Compose file; the harnesses record rather than execute container operations.

```sh
bazel test //packages/envoy/deploy/scripts:autodeploy_test //packages/envoy/deploy/scripts:up_dispatch_test //packages/envoy/deploy/scripts:compose_nats_token_test
```

Run it continuously in its supervised host service, or use one pass for a
smoke check:

```bash
cd packages/envoy/deploy
scripts/autodeploy.sh --once
```

The deployer accepts `DATABASE_URL` in exactly one form, and refuses every other
before anything runs, with a log line that points here and never prints the URL:

```text
postgres[ql]://<user>[:<password>]@<host>[:<port>]/<database>[?<key>=<value>[&<key>=<value>]…]
```

- `<user>`, `<database>` and each `<value>` are ASCII letters, digits, `.`, `_` and `-`.
- `<password>` is ASCII letters, digits, `.`, `_`, `~` and `-`, and percent-escapes.
  So a password's `@ : / ? # [ ]`, `%`, a space and any other character, non-ASCII
  included, must be percent-encoded (`%40 %3A %2F %3F %23 %5B %5D %25 %20`).
  `%00` is refused, and the decoded password must be valid UTF-8: Docker rewrites
  other bytes on their way to the clients.
- `<host>` is dot-separated labels of ASCII letters, digits and hyphens, none empty
  and none starting or ending with a hyphen: a host name or an IPv4 address. No
  brackets or IPv6 literal, no second host, no socket path.
- `<port>` is 1 to 65535.
- `<key>` is `sslmode`, `connect_timeout` or `application_name`. A password in the
  query is refused, under any spelling.

The deployer checks the form with the ASCII ranges whatever the machine's locale.
In that form the deployer, libpq and Dispatch's driver (pgx) all read the same
password from the same place, so the deployer can be sure it hands that password
to its clients as `PGPASSWORD` alone. `compose/dispatch.env.example`'s URL is in it.

## Listener configuration

A listener creates none of the key-value buckets it keeps a copy of (`envoy_interests`,
`envoy_roles`, `envoy_sessions`, `envoy_known_sessions`, and `envoy_ci_state` with the GitHub
route): a bucket deleted and created again under a running listener loses every write the deleted
one acknowledged. So before `scripts/up-listener.sh` first starts one on a NATS server, the
deployment's operator makes them with `envoy-infra buckets create`
([`../infra/README.md`](../infra/README.md#envoy-infra-buckets)). A start that finds one missing
waits, every route answering 503 and `/healthz` 503 `waiting` (its health check fails), and logs
the ERROR `listener KV bucket is missing` until the bucket exists, but for `envoy_known_sessions`:
a listener starts and serves without it, `/healthz` 200 `degraded` naming it, and logs it once at
WARN. `compose/single-node.compose.yml`
runs that command itself, as its `buckets` one-shot, since its NATS is its own.

Once the bucket exists, a rolling update of a listener reads it at once, and a release that changes what a producer writes into an envelope keeps one order: roll the listener Deployment, then the plugin pair, then the Dispatch Deployment, and expect the loss the middle step leaves.
A plugin pair from before the change keeps every live delivery, because its card renderer drops a value it does not know, and loses from its 72-hour replay window every message the new value marks, so the window between the listener and the plugin pair is the window to keep short.

### Stored privacy answer

`envoy-infra topology apply` also creates `envoy_privacy_answer`, a bucket with no expiry whose one key, `answer`, says `open` while nothing in Dispatch is private and `restricted` otherwise.
No server of this release reads or writes it.
A listener that reads it must hold Dispatch's messages while the hub refuses that read, so give every hub the bucket and the grants before you deploy such a listener:

1. Update every hub configuration and the NATS auth service to a build with the grants of the [session-access service](../ARCHITECTURE.md#session-access).
   A listener that connects as a static NATS user reads the answer too, and its grant comes from the hub configuration.

2. Run `envoy-infra topology apply`.

3. Reconnect each listener whose grant comes from the auth service, since a connection keeps the grant it opened with.

Rely on the answer for a private project only once the hub is split into accounts ([The account layout](../infra/docs/nats-hub.md#the-account-layout)).
Before that split, a listener or a host user can have the server store a value of its choice under the key ([Who can change the stored answer](../ARCHITECTURE.md#session-access)).
Keep no project private while a listener of the hub runs under a host's user: give each listener a user of its own first.

### Listener settings

| Var | Required | Notes |
| --- | --- | --- |
| `ENVOY_MACHINE_ID` | yes | Logical machine name used in published metadata and the fixed durable consumer name (`listener-<machine id>`). Pods for the same machine share that consumer; in a leased deployment only the holder receives from it. A space in the ID becomes a hyphen in the name, and a tab, carriage return, line feed, form feed, `.`, `*`, `>`, `/` or `\` is `%` and two hex digits. The listener refuses IDs containing `%`, producing the reserved durable name `listener-ci-repairs`, or producing a durable name longer than the NATS limit of 255 bytes. The fresh naming mode appends `~` and 22 characters to the durable name, so an unescaped ID may be at most 223 bytes. |
| `NATS_URLS` | yes | Comma-separated NATS URLs. A URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`; otherwise the start refuses the list, naming the URL by its position. |
| `ENVOY_ALLOW_REMOTE_NATS` | yes, for a shared NATS | Set to `1` to reach NATS on another host. Otherwise the listener refuses a non-loopback entry in `NATS_URLS` and names its position. `compose/listener.compose.yml` sets it. Point it only at the intended deployment, because a stream-owning listener can reconcile shared topology. |
| `NATS_NKEY_SEED_FILE` | no | Path to a file holding the NATS user seed. The listener trims its contents and uses it instead of `NATS_NKEY_SEED`. An empty path, an unreadable file or contents that are not a user seed refuses startup. An unreadable file is reported without its path; the listener never logs the seed. With `NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE` set, the listener uses that identity instead, and it refuses startup when a seed setting stands beside it. With none of the four set, it connects without a credential. Startup waits up to 180 seconds for NATS to accept a refused credential, measured from the first attempt. A credential still refused at the end of that wait stops the listener. A connection that gets in but lacks a required grant is a separate case; see [listener startup](../cmd/listener/README.md#start-what-ends-it-and-what-it-waits-out). |
| `NATS_NKEY_SEED` | no | The NATS nkey user seed itself, when `NATS_NKEY_SEED_FILE` is unset. |
| `ENVOY_NO_SESSION_CONSUMER_GRANT` | no | `true` for a listener whose NATS user holds none of the session consumers' calls and no read of their selection bucket, as Dispatch's user (`natsgrant.Dispatch`) holds none; `false`, empty or unset otherwise, and any other value refuses startup naming the variable. Such a listener sends none of those calls, each of which its hub would refuse and both sides would log at ERROR: it answers every registration `503 no_grant` with no call, runs no takeover pass, holds no copy for a session's consumer, sends no request for ClickHouse's durable, deletes no consumer of a session its reaper takes (it still deletes the session's record), relays no session and lists no consumers when it gains its durable binding, writes no session's consumer filter after an unsubscribe or a role takeover (answering as a refused write answers), and reads no cutover marker at its start or at a reconnect, running fixed names as a refused read would have it. A role claim through it keeps the machine the session's record names and writes that machine on its interest row too, so the session's own listener goes on relaying it and holding its messages. It reads no list of private projects either, so it may take no broker token. `ENVOY_CONSUMER_NAMES=fresh`, `ENVOY_EDGE_PROJECTS` and `ENVOY_AGENT_SECRETS_URL` beside it each refuse startup naming both variables. Set it only while the user's grant holds none of those calls: a grant that gains the bucket's read, as Dispatch's fresh-names change gives Dispatch's user, needs the marker read, so that change unsets it. `gcp:Dispatch` renders it on the dispatch-listener. A listener build older than the variable ignores it. |
| `ENVOY_LISTENER_PORT` | no | Defaults to `9020`. |
| `ENVOY_LISTEN_HOST` | no | Defaults to `127.0.0.1`. |
| `ENVOY_TRUSTED_PROXY_RANGES` | no | Comma-separated CIDRs of the proxies whose `X-Forwarded-For` the listener reads its caller from, such as an internal Application Load Balancer's proxy-only subnet; each is written as the network it names, none is `/0` and none is an IPv4-mapped IPv6 prefix, or the listener refuses to start, naming the entry's position. From a peer in them, the caller is the second-to-last entry of the one `X-Forwarded-For` line, the client the proxy appended, an IPv6 client by its /64; entries left of it choose nothing. That address is the caller record's `peer` and the broker-token check's per-address bucket. A `/v1` request from such a peer without that line gets `400`, logged as `listener: request from a forwarding proxy without the address it forwards`. A `/v1` request from such a peer without a broker token that verifies (no credential, the `ENVOY_API_TOKEN` bearer, an identity token, or a broker token the broker refuses) gets `401`, counted in `envoy_listener_proxy_refusals_total{path}` and logged as `listener: request through a trusted proxy without a broker token` with its forwarded `caller`, the class it `presented` and the `reason`, since every machine that reaches the proxy reaches the listener through it; a peer outside the ranges is served as before. A body-less request from such a peer that a route answers `503` gets its DPoP proof back, so the balancer's one retry of it is served. Unset, a listener that is no edge trusts no proxy, and every caller is its connection's address or, on `ENVOY_PROXY_PORT`, the one that the PROXY header names; an edge listener (`ENVOY_EDGE_PROJECTS`) trusts Google's front ends whether this is set or not. The boot line `listener API forwarding proxies:` names the ranges read. Every listener keeps an idle client connection open for 650 seconds, above the 600 seconds such a balancer keeps one to a backend. |
| `ENVOY_API_TOKEN` | conditional | Required when the listen address (`ENVOY_LISTEN_HOST`, or the `ENVOY_LISTEN_FD` socket's) is not loopback and neither the OIDC pair, the Google pair nor the broker-token settings (`ENVOY_AGENT_SECRETS_URL` and the settings beside it) are set; matching bearer token for Listener API requests. Empty no longer opens `/v1` while the OIDC pair or the Google pair is set. Each request it admits is counted as `credential="shared_token"` in `envoy_listener_requests_total` and logs `listener: request admitted on the shared token` at most once a minute for each caller address, naming the route, the address and the caller's `user_agent` and how many admissions from that address it `held` since its last line. |
| `ENVOY_OIDC_ISSUER` | conditional | OIDC issuer whose projected service-account tokens authenticate to `/v1` beside `ENVOY_API_TOKEN`. Set with `ENVOY_OIDC_AUDIENCE` or not at all; half the pair refuses to boot naming the missing one. An issuer that does not answer discovery refuses no boot: the listener starts and serves, reads the issuer's discovery document in the background (at once, then again 5 to 30 seconds after each failure, logging `oidc: discover the issuer` at ERROR at most once a minute) and when a token needs it, and until it has read it answers a projected token `503` with `Retry-After: 1`, never `401`, while the shared token, `/healthz`, `/metrics` and the webhooks are served. A request waits for the discovery document and then the key set at most 4 seconds together, inside its 10-second write deadline and below Dispatch's 5-second call window; past that, a token with sound claims gets the same `503` (one its own claims refuse, such as for another audience or expired, still gets `401`), and a read it started carries on and is kept for the next request. That `503` carries the code `identity_unchecked`, and Dispatch's client makes the call again on its identity token after the `Retry-After` while that wait fits in what is left of its 5-second window. When the cached key set is older than 15 minutes, by less than a minute, a token whose key it holds is answered from it at once while the set is read again in the background; an older set is read again first. So for a request that waits, while the issuer answers within its wait, a key the issuer has withdrawn is accepted for at most 16 minutes after the last good read. A request whose 4-second wait ends before the read of an older set lands is answered from the cached set until that read lands, at most 10 seconds later. A request whose client has hung up or half-closed, other than a session's stop or unsubscribe, is not answered from a set older than 16 minutes; younger sets answer it as they answer any request. While the issuer fails, the cached set answers the keys it holds. After a failed read of the key set, no other read is made for 5 seconds: tokens whose key the cached set holds are answered from it meanwhile. During a key rotation, a token signed by a key the listener has not yet read waits for the read under way, or gets the `503` for 5 seconds after that read failed and is then looked for again. When a read that a key id missing from the cached set prompted succeeded without that key less than a minute ago, the token is a `401` until the next such read, at most a minute after that one. So a roll completes while the issuer cannot be read (a wrong value, an issuer that is down, a pod with no egress to it), and every projected-token caller then gets that `503`: `/healthz`'s `oidc` field reads `false` and `envoy_listener_oidc_issuer_discovered{issuer="cluster"}` reads `0` until the listener has read it, `true` and `1` after, and neither decides `/healthz`'s status. Nothing this repository renders scrapes the listener's `/metrics`, so the deployment that runs the listener adds that scrape and an alert on the gauge reading `0`; without them nothing shows this state. |
| `ENVOY_OIDC_AUDIENCE` | conditional | Audience those tokens must carry (`envoy`). Set with `ENVOY_OIDC_ISSUER` or not at all. |
| `ENVOY_OIDC_ACCOUNTS` | no | `system:serviceaccount:<namespace>:<name>` subjects separated by commas or spaces: the only accounts whose projected tokens the OIDC pair admits. Unset or empty admits every account the issuer signs for, which is any pod of the cluster. A value that names no account (only blanks or commas) refuses startup naming the setting, and so does a comma that leaves an entry empty (a leading or trailing comma, or two in a row), naming which entry. Set without `ENVOY_OIDC_ISSUER` it refuses startup naming the pair it needs, and with an entry of another shape it refuses startup naming the entry; an unlisted account is answered 401 and logged `listener: service-account token rejected` with `reason` `not_listed` and the subject. |
| `ENVOY_OIDC_GOOGLE_AUDIENCE` | conditional | Audience a caller's Google identity token must carry, for a caller on Google Cloud that holds no Kubernetes token (a Cloud Run service). The issuer is Google's, read as `ENVOY_OIDC_ISSUER`'s is: an issuer that does not answer discovery refuses no boot, a roll completes, and a Google identity token is answered `503` until it is read; `/healthz`'s `google` field and `envoy_listener_oidc_issuer_discovered{issuer="google"}` report it as `oidc` and `issuer="cluster"` report the cluster's. Set with `ENVOY_OIDC_GOOGLE_ACCOUNTS` or not at all; half the pair refuses to boot naming the missing one. |
| `ENVOY_OIDC_GOOGLE_ACCOUNTS` | conditional | Service account addresses the Google pair admits, separated by commas or spaces and compared in lower case; the token must name one in its `email` claim with `email_verified` true, so the caller fetches it with `format=full`. An entry that is not an address refuses startup naming it, and so does a comma that leaves an entry empty. A refused token is logged `listener: Google identity token rejected` with its `reason` and, for a token that verifies, the account it names. |
| `ENVOY_DISPATCH_PRINCIPAL` | no | Dispatch's verified service account: a `system:serviceaccount:<namespace>:<name>` subject the OIDC pair admits, or a service account address the Google pair admits. A listener Dispatch sends through must name it, and Dispatch must present its own identity (`ENVOY_ACCOUNT_TOKEN_FILE`, or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` on Google Cloud), or Dispatch sends no direct message through the listener's send route; a message to a session that no store of the listener knows still goes, since Dispatch publishes it on the session's subject itself (`queueForUnknownSession`). Only that principal may send the source `dispatch`, which every Dispatch send carries, or `role` on `/v1/messages/send`, `dispatch_post` on `/v1/messages/publish`, or `keep_for` on either; a Legion daemon's own broker token may also send `keep_for`, of at most one hour, on a role publish to a role of its own project on `/v1/messages/publish`, which makes no publish Dispatch's own. On `/v1/messages/send` a daemon's `keep_for` with no `role` is refused `400` naming `keep_for`; one whose `role` is another project's, or whose keep time is past the hour, is refused naming `keep_for` (`403`, `400`), since the keep time is read first; and one within both is refused `403` naming `role`. Other callers receive `403` naming the field. If this value is unset, all callers but a Legion daemon's token for `keep_for` receive that refusal for each of them. Source `github` is refused `400` naming `source` from every caller, on `/v1/messages/send` and `/v1/messages/publish` alike, and `/v1/messages/publish` refuses source `dispatch` with `400` naming `source` on every topic but for this principal's publish that carries `dispatch_post` or `keep_for`. A refused send's `listener send` line records its source. Dispatch retries the same pending message or comment mention after `404 role_not_kept`, within an hour of the attempt's creation. A value of neither shape, or one no configured identity pair admits, prevents startup. The start-up log's `listener role marks:` line names this principal as the one caller whose send may carry `role` and source `dispatch`, or no caller while this value is unset. |
| `ENVOY_WEBHOOKS` | no | Comma-separated enabled webhook providers. Without `github` the listener opens no CI store and publishes no CI settlements. With `github` the listener publishes GitHub's lane (`notifications.github.>`). Besides Dispatch's user and a `permissions` user whose rules allow it, two kinds of NATS user may publish on it directly: on a NATS whose users envoy-infra renders, a `listenerMachineId` user with `githubWebhook: true`; on a hub whose NATS auth service admits the listener, a `webhook-listener` entry of `BROKER_NATS_SERVICES`. On such a NATS, those publishes are refused under any other user. |
| `ENVOY_GITHUB_WEBHOOK_SECRET` | conditional | Required when GitHub webhooks are enabled. |
| `ENVOY_SLACK_SIGNING_SECRET` | conditional | Required when Slack webhooks are enabled. |

### Recreating `ENVOY_CI_COPIES`

A CI receipt names its copy by sequence and by the epoch of `ENVOY_CI_COPIES`, the stream's creation time. After the stream is deleted and created again, a server that still holds the deleted stream and counts itself its leader can answer the webhook listener's epoch read with the old epoch, and a receipt can then name the old epoch with the new stream's sequence ([envoy.md](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/envoy.md) describes the check and its limit). Dispatch still applies the copy when it reads it from the new stream. If the copy is lost first, the receipt's debt stays open, since Dispatch repairs a receipt only of the epoch its copy reader holds. While a head has an open debt, its window evidence is not current, so the merge window reads that head's checks as unread and does not merge it; it does not fall back to GitHub reads. Dispatch's GitHub proxy does: in serving mode (`envoy-dispatch ci-lane serve`), while someone views such a head, the proxy answers the dashboard's reads of its check runs and workflow runs from GitHub every 30 seconds, conditional on the ETag (`internal/dispatch/githubapi/facts.go`). The head stays unmerged until a new push or until you clear the debt.

To recreate the stream without this race:

1. Unset `ENVOY_GITHUB_CI_COPIES` on every webhook listener and restart them, so that no delivery stores a receipt.
2. Delete the stream and make it again with `envoy-infra topology apply`.
3. From the system account, send the request `$SYS.REQ.SERVER.PING.JSZ` with the body `{"accounts":true,"streams":true}` and collect every server's reply. Each reply lists the streams its server holds under `data.account_details[].stream_detail[]`, each with its `name` and `created`.
4. Wait until every server of the cluster has replied and each one that lists `ENVOY_CI_COPIES` shows the new stream's `created`. Then set `ENVOY_GITHUB_CI_COPIES=on` again and restart the webhook listeners.

A webhook listener logs the WARN line `CI copy stream identity: a read answered the epoch of a replaced stream` and counts `envoy_listener_ci_copy_stale_epoch_answers_total` when a read sent more than 200 ms after a newer stream was created answered the epoch of the stream that the newer one replaced. It sees such an answer only when a read also answers the newer epoch. The line names the smaller of the two epochs `stale_epoch`, and a replacement's `created` can be earlier than that of the stream it replaced, so take stream identities from the servers, as below. After a recreation that skipped the steps above, or after that line, clear the open debts of each retired stream with these steps. They keep the copies on: [ci-lane.md](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/server/ci-lane.md#a-planned-shutdown-of-the-copies) says what turning them off needs. Do not delete or create `ENVOY_CI_COPIES` or `ENVOY_CI_RECEIPTS` from step 1 until step 8 ends.

1. From the system account, send `$SYS.REQ.SERVER.PING.JSZ` with the body `{"accounts":true,"streams":true}`, as in the recreation steps above. Step 1 passes when every server of the cluster has replied, at least one server lists `ENVOY_CI_COPIES` and all that list it show the same `created`, and at least one server lists `ENVOY_CI_RECEIPTS` and all that list it show the same `created`. These are the live streams. Until step 1 passes, wait and read again: a server that does not reply can come back still holding a retired stream. A receipt names a retired epoch only when a server that still holds the retired stream answers the listener's epoch read after the copy is stored (`internal/webhook/ci_copy.go`). So once no server holds it, only a request that read the epoch before this step can still publish such a receipt.
2. List the epochs of the open copy debts. An epoch is a stream's `created` in Unix microseconds.

   ```sql
   select stream_epoch, count(*) as debts, min(received_at) as first_received
   from ci_receipt_uncovered
   where raw_stream = 'ENVOY_CI_COPIES'
   group by stream_epoch
   order by stream_epoch;
   ```

   Each epoch other than that of the live `ENVOY_CI_COPIES` is retired: after step 1, no server holds its stream, so its copies are gone. Do not pick retired epochs by their order. Clear one retired epoch at a time with steps 3 to 8, each time in a new `psql` session. Run the passes of an epoch one after another, with no pause between them, for the reason that step 8 gives. Stop when this list holds no retired epoch, or when, for each retired epoch that it still holds, step 5 lists no debt except those that you keep open in step 6. Step 5 leaves out a debt whose delivery Dispatch holds or will try again, until Dispatch applies that delivery, which settles the debt, or marks it poison, after which step 5 lists it. So when only such debts are left, check again later with steps 1 to 5. Dispatch tries such a delivery again, waiting at most an hour between tries, once its release handles that kind, and marks it poison after 24 tries that end in a retry (`internal/dispatch/cievents/handlers.go`).
3. Read `state.last_seq` from the stream info of `ENVOY_CI_RECEIPTS`, and then from that of `ENVOY_CI_COPIES`, in that order. A listener stores a copy before its receipt. Wait until the consumer `dispatch-ci` of `ENVOY_CI_COPIES` shows an `ack_floor.stream_seq` at or past the copy sequence. Dispatch keeps a copy that it holds in progress and hands back a copy that it must try again, so neither is acknowledged yet (`internal/dispatch/delivery/ci_event_intake.go`).
4. Start a new `psql` session for this epoch. Until step 7's update commits, if a statement fails, start again at step 4 in a new session. Set the retired epoch from step 2, the two live `created` values from step 1, and the two sequences from step 3, then make the fence. The fence prints the retired epoch only while Dispatch's copy reader reads the live `ENVOY_CI_COPIES`, its receipt reader reads the live `ENVOY_CI_RECEIPTS`, both have passed the sequences of step 3, and the retired epoch is not the live one. It drops the digits of `created` past the microsecond, as the epoch does. Continue only when it prints the retired epoch. While it prints no row, wait, and run its last line again. To see which condition fails, compare the values you set with `select durable, stream_epoch, last_applied_seq from ci_event_positions where worker = 0 and durable in ('dispatch-ci-copies', 'dispatch-ci-receipts');`.

   ```sql
   \set retired_epoch 1798495804517302
   \set copies_created '2026-12-29T05:33:19.123456789Z'
   \set receipts_created '2026-12-20T09:14:52.004211Z'
   \set receipts_last 81
   \set copies_last 640
   create temp view receipt_clear_fence as
   with expected as (
     select :'retired_epoch'::bigint as retired_epoch,
            extract(epoch from regexp_replace(:'copies_created', '(\.[0-9]{6})[0-9]+', '\1')::timestamptz) * 1000000 as live_epoch,
            extract(epoch from regexp_replace(:'receipts_created', '(\.[0-9]{6})[0-9]+', '\1')::timestamptz) * 1000000 as receipt_epoch
   )
   select e.retired_epoch
   from expected e
   join ci_event_positions c on c.durable = 'dispatch-ci-copies' and c.worker = 0 and c.stream_epoch = e.live_epoch
   join ci_event_positions r on r.durable = 'dispatch-ci-receipts' and r.worker = 0 and r.stream_epoch = e.receipt_epoch
   where e.retired_epoch <> e.live_epoch
     and c.last_applied_seq >= :'copies_last'::bigint
     and r.last_applied_seq >= :'receipts_last'::bigint;
   select retired_epoch from receipt_clear_fence;
   ```

5. In the same session, keep the open debts of the retired epoch in the table `listed`, and list them. The list leaves out a debt whose delivery Dispatch has set aside to try again (`ci_event_parked` with the reason `no_handler` or `lock_conflict`), as its own repair does, and a debt whose delivery Dispatch holds (`ci_event_held`): that copy can still apply.

   ```sql
   create temp table listed as
   select u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.delivery_guid,
          u.stream_epoch, u.raw_seq, u.received_at
   from ci_receipt_uncovered u
   join receipt_clear_fence f on f.retired_epoch = u.stream_epoch
   where u.raw_stream = 'ENVOY_CI_COPIES'
     and not exists (select 1 from ci_event_held h where h.delivery_id = u.delivery_guid and h.effect = 'ci_' || u.kind)
     and not exists (select 1 from ci_event_parked k where k.delivery = u.delivery_guid and k.kind = u.kind
                       and k.reason in ('no_handler', 'lock_conflict'));
   select * from listed order by received_at;
   ```

6. Clearing a debt tells Dispatch that nothing is owed for that delivery: it does not apply the delivery, and Dispatch's record of that check can stay behind GitHub until the check's next delivery or a new push. So compare each listed check (`kind`, `object_id`, `context`) with GitHub first. Compare each check once in a run of these steps, also when a later pass lists it again after step 8 opened one of its debts again. To keep a debt open, delete its row from `listed`. If `listed` is then empty, end this pass here and save no file. The clear does not touch a debt of the live stream: Dispatch settles such a debt from an applied copy of the same delivery when it has one, and otherwise repairs it as usual.
7. Do step 1 again. If it does not pass with the same two live `created` values, start again at step 1 in a new session. Otherwise save the marks before the clear. The first statement keeps, in the table `marks_before`, each debt of the same check and epoch as a listed debt, with its mark. The second prints how many debts it keeps: write that count down with the file's name, for the check in step 8. `\copy` saves the table to a file for step 8. Name the file after the retired epoch and the current UTC time, and never reuse a name: step 8 needs the snapshot of this attempt.

   ```sql
   create temp table marks_before as
   select d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.raw_stream,
          d.delivery_guid, d.answered_through, now() as taken_at
   from ci_receipt_debts d
   where d.raw_stream = 'ENVOY_CI_COPIES'
     and exists (
       select 1 from listed l
       where (l.repo, l.head_sha, l.kind, l.object_id, l.context, l.attempt, l.stream_epoch)
           = (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch));
   select count(*) as kept from marks_before;
   \copy marks_before to 'receipt-clear-1798495804517302-20261230T171500Z.csv' with (format csv, header)
   ```

   Continue only when `\copy` printed `COPY n` with the count above: psql runs the next statement also after a failed one. Then, as a separate paste, clear the debts that are still in `listed`. The update clears the listed debts that are still open and not held or set aside, only while the fence still prints the retired epoch, and prints each debt that it cleared. If you do not see its result, for example because the connection dropped, start a new session, load the file of this attempt with the block in step 8, and run `select d.delivery_guid from marks_before m join ci_receipt_debts d using (repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_stream, delivery_guid) where m.answered_through < d.raw_seq and d.answered_through = d.raw_seq;`. Nothing but the clear gives a debt of a retired epoch that mark. If it prints a row, the update committed: go on to step 8 in this session, not to step 4. If it prints no row, the update changed nothing: start again at step 4 in a new session.

   ```sql
   update ci_receipt_debts d set answered_through = d.raw_seq
   from listed l
   join receipt_clear_fence f on f.retired_epoch = l.stream_epoch
   join ci_receipt_uncovered u
     on (u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid)
      = (l.repo, l.head_sha, l.kind, l.object_id, l.context, l.attempt, l.stream_epoch, l.delivery_guid)
   where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid)
       = (l.repo, l.head_sha, l.kind, l.object_id, l.context, l.attempt, l.stream_epoch, l.delivery_guid)
     and d.raw_stream = 'ENVOY_CI_COPIES' and d.answered_through < d.raw_seq
     and not exists (select 1 from ci_event_held h where h.delivery_id = d.delivery_guid and h.effect = 'ci_' || d.kind)
     and not exists (select 1 from ci_event_parked k where k.delivery = d.delivery_guid and k.kind = d.kind
                       and k.reason in ('no_handler', 'lock_conflict'))
   returning d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid, d.stream_epoch, d.raw_seq;
   ```

8. A receipt that Dispatch stores takes the highest mark of the earlier debts of its check and epoch (`internal/dispatch/cievents/repair_receipts.go`). So a receipt of the retired epoch stored after the clear takes the mark of step 7, and starts covered when that mark reaches its sequence. Read `state.last_seq` of `ENVOY_CI_RECEIPTS` again, and wait until `select last_applied_seq from ci_event_positions where durable = 'dispatch-ci-receipts' and worker = 0;` shows that sequence or a later one. Then wait until step 1 passes with the same two live `created` values. A later pass of the same epoch takes its snapshot after an earlier clear, so its own snapshot holds that clear's marks. So before the statement below, load into `marks_before` every earlier snapshot of this epoch with the block after it, and check the load. Then take back each mark that such a receipt took. For each check, the statement takes the highest mark in each snapshot, and goes back to the lowest of those: the highest mark that the check held before its first clear. It leaves out a debt that a snapshot holds with a mark below its sequence, or with that mark or a lower one: after the snapshot, only a clear raises the mark of such a debt. It prints each debt whose mark it lowers. A debt whose mark it lowers below its sequence is open again, and step 2 counts it, unless Dispatch has applied its delivery. You can run this statement again at any time with every snapshot of that epoch loaded. Finish step 8 without delay, and when it opens a debt again, start the next pass at once: while a debt stays open, Dispatch's GitHub proxy answers a viewed head that holds it from GitHub, as the start of this section says.

   ```sql
   update ci_receipt_debts d set answered_through = b.answered
   from (select repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_stream, min(answered) as answered
         from (select repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_stream, taken_at,
                      max(answered_through) as answered
               from marks_before
               group by repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_stream, taken_at) s
         group by repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_stream) b
   where (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.raw_stream)
       = (b.repo, b.head_sha, b.kind, b.object_id, b.context, b.attempt, b.stream_epoch, b.raw_stream)
     and d.answered_through > b.answered
     and not exists (
       select 1 from marks_before x
       where (x.repo, x.head_sha, x.kind, x.object_id, x.context, x.attempt, x.stream_epoch, x.delivery_guid)
           = (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid)
       and (x.answered_through <= b.answered or x.answered_through < d.raw_seq))
   returning d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.delivery_guid, d.stream_epoch, d.raw_seq;
   ```

   After step 7's update, finish this pass at step 8, and do not run steps 4 to 7 of this pass again: a new snapshot would hold the marks of the clear. A later pass of the same epoch, which step 2 starts when step 8 opens a debt again, takes its own snapshot in its step 7. To load a snapshot, run the block below once for each file. Load every earlier snapshot of this epoch, and in a new session after step 7 also the snapshot that this pass saved, unless you loaded it already. After the last load, the block's last statement must show one row for each file, with the count that its step 7 printed. If a file is missing or did not load, do not run the statement above: without the first snapshot of the epoch, it goes back to a higher mark, and a late receipt stays hidden. psql reads and writes these files in its working directory, on the machine where it runs. Keep every file of the epoch, on a disk that a restart does not clear, until you stop clearing that epoch.

   ```sql
   create temp table if not exists marks_before as
   select repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_stream, delivery_guid, answered_through,
          now() as taken_at
   from ci_receipt_debts where false;
   \copy marks_before from 'receipt-clear-1798495804517302-20261230T171500Z.csv' with (format csv, header)
   select taken_at, count(*) as kept from marks_before group by taken_at order by taken_at;
   ```

The fence, the list and the clear match no row when Dispatch holds no position for `dispatch-ci-copies` or `dispatch-ci-receipts`, or when a position's `stream_epoch` is not the live epoch that you set. The clear changes only debts that step 5 listed, that are still open and that name the retired epoch, never a debt of the live stream. Step 8 changes only debts that took a mark higher than their check held before its first clear, and that no loaded snapshot holds with a mark below its sequence or with that mark or a lower one. A stale receipt can also start covered, when an earlier receipt of the same check and epoch has already been answered past its sequence. It leaves no row to list, and that delivery's state reaches Dispatch only through the check's later deliveries. Step 8 does not see a receipt that Dispatch stores after it: by step 1, only a request that read the epoch before step 1 and was still running at step 8 can publish one. A later run of step 8 takes back the mark of such a receipt, also when a later snapshot holds it.

## Recreating a listener's durable

This procedure holds in the fixed naming mode alone: `ENVOY_CONSUMER_NAMES` unset or `fixed`. In
the fresh mode the durable is `listener-<machine id>~<random>`, and its record in the KV bucket
`envoy_session_consumers` names it ([the consumer names' record](../consumernames/README.md#the-record)).
No consumer named `listener-<machine id>` exists there, and a consumer added under that name is
one the listener never reads. In the fresh mode the durable changes only through its record, by
the operator's recovery inside a writer hold
([`consumernames/README.md`](../consumernames/README.md#recovery)).

Each listener reads the `ENVOY_NOTIFICATIONS` stream through one durable consumer of its machine,
`listener-<machine id>` (`bus.ListenerDurable`). A space in the machine id becomes `-`. Each other
character that NATS refuses in a consumer name is escaped as `%` and its byte in two upper-case hex
digits: `host.example.internal` names `listener-host%2Eexample%2Einternal`. Use the name that the
listener's error gives.

The listener refuses to bind a durable that has an idle heartbeat, or an ack policy other than
`explicit`, because NATS cannot change either in place. The start logs
`subscribe refused, shutting down` and exits 1. The line's `error` names the durable and each such
setting.

What a delete costs: a listener that finds no durable creates one at deliver policy `new`
(`createListenerDurable` in `cmd/listener/durable.go`). That durable reads only the messages
the stream stores after the create. It never reads a message stored before the create, and that
includes each message the old durable had not acknowledged. Each session's own consumer still
delivers such a message to its session. But this listener's own decision on the message goes with
the old durable. For a message on a session's agent subject, that decision is the wake report of
a session with no record, which brings a released Legion pod back. Only another listener's
durable can still decide the message. Another listener leaves a message to a session whose
interest row names this listener (`session.AgentOwnedElsewhere`). With no other listener to
decide the message, its wake is lost, and the released pod that it would wake stays released.

To keep the durable's cursor, recreate it from its own config at one past its ack floor. Do it
while no listener runs for that machine. A listener that holds the machine's delivery lease, or runs without one, and
reads the durable between the delete and the add creates it again at deliver policy `new` before
the add can recreate it at its cursor.

For a `listener`, `webhook-listener` or `edge-listener` machine, use that machine's own listener credential.
It keeps the create and delete of its own durable; another machine's credential and the operator's credential are denied both.
For an edge machine, pass `--inbox-prefix` to every `nats` command with the value returned by `natsgrant.EdgeInboxPrefix(<machine id>)`: `_INBOX_envoy_edge_` followed by the machine id in the listener's spelling, including `%2E` for each dot.
The listener beside Dispatch cannot use this procedure yet: its Dispatch credential holds no delete of its durable, and no other grant authorizes that delete.
That delete is refused until a later release gives Dispatch's grant the delete of its own listener's durable.

```bash
d='listener-<machine id>'
nats consumer info ENVOY_NOTIFICATIONS "$d" --json > "$d.json"
jq '(.ack_floor.stream_seq + 1) as $next | .config | del(.idle_heartbeat, .flow_control) | .ack_policy = "explicit" | .deliver_policy = "by_start_sequence" | .opt_start_seq = $next' "$d.json" > "$d.recreate.json"
nats consumer rm ENVOY_NOTIFICATIONS "$d" -f
nats consumer add ENVOY_NOTIFICATIONS --config "$d.recreate.json"
```

The next holder of the machine's delivery lease, or the next listener that runs without one, applies the rest of its consumer policy to the
recreated durable (its filter, the full wildcard `>`, ack wait, max ack pending, max deliver and
inactive threshold) and subscribes to its deliver subject. It keeps the durable's start. The
durable then delivers again each message past the ack floor that the old durable had acknowledged
out of order.

## Dispatch configuration

Generate the agent token once and record it, with the external database URL, in
`compose/.env`:

```bash
cd packages/envoy/deploy
cp compose/dispatch.env.example compose/.env
sed -i "s|^DISPATCH_AGENT_TOKEN=.*|DISPATCH_AGENT_TOKEN=$(openssl rand -hex 32)|" compose/.env
$EDITOR compose/.env          # DATABASE_URL, logins, listen host
scripts/up-dispatch.sh
curl "http://$(tailscale ip -4):8766/healthz"
```

Compose passes `DISPATCH_SERVER_URL` and `NATS_URLS` from `compose/.env` to Dispatch, but not `DISPATCH_SERVED_ORIGINS` or `DISPATCH_FORMER_ORIGINS`.
The service does not mount an agent's `envoy.json`.
Set `DISPATCH_NATS_DISABLED=1` when no NATS connection is available.
When NATS is enabled, provision `ENVOY_NOTIFICATIONS` on the bus before starting Dispatch.
A shared Envoy listener creates it.
If NATS confirms the stream is missing, Dispatch exits before serving.
If NATS is unreachable or the stream read fails, Dispatch starts and checks again in the background.

## Dispatch's identity at the Envoy listener

The listener takes the source `dispatch`, which every Dispatch send carries, and the role a send is
for (its role mark) from Dispatch's own verified identity alone, and refuses them from the shared
`ENVOY_TOKEN` and from every caller of a listener that names no `ENVOY_DISPATCH_PRINCIPAL`
(`403` naming `source` or `role`). A session shows a message under source `dispatch` as
Dispatch's own delivery, and a send marked with its role reaches the session that takes the role
from the one Dispatch sent to. So Dispatch makes every send on its identity alone, a message or
mention to a `session:` route, one to a `role:` route and a broadcast alike, and with none it
refuses the send: the attempt fails at once, and its recorded error names these settings. A
Dispatch with no identity, or whose listener names no principal, sends no direct message through
the listener's send route. A message to a session that no store of the listener knows still goes,
since Dispatch publishes it on the session's subject itself (`queueForUnknownSession`).

- **On Google Cloud:** set Dispatch's `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` to the listener's
  `ENVOY_OIDC_GOOGLE_AUDIENCE`, put the address of Dispatch's VM service account in the listener's
  `ENVOY_OIDC_GOOGLE_ACCOUNTS`, and set the listener's `ENVOY_DISPATCH_PRINCIPAL` to that address.
- **Elsewhere:** give Dispatch a service-account token from an issuer the listener verifies
  (`ENVOY_OIDC_ISSUER` and `ENVOY_OIDC_AUDIENCE`), in the file `ENVOY_ACCOUNT_TOKEN_FILE` names,
  rewritten in place before it expires (the compose file binds that one file, which keeps the file
  it found at start, so a writer that replaces it by rename needs the container restarted), and set
  the listener's `ENVOY_DISPATCH_PRINCIPAL` to its subject (`system:serviceaccount:<namespace>:<name>`
  for a Kubernetes token).

Every one of Dispatch's direct messages needs both, `session:` routes included. The listener's
start log names whom its send route takes source `dispatch` from on its `listener role marks:`
line: Dispatch's principal alone, or no caller while `ENVOY_DISPATCH_PRINCIPAL` is unset.

**Setting a verifier closes the listener to every caller with no bearer.** A listener with the
OIDC pair or the Google pair set answers `401` to a request that presents no token, so the host's
own agent sessions, which reach an open loopback listener with none, stop working unless they
present the listener's shared token. Set `ENVOY_API_TOKEN` with the verifier, and give each host
session that token: `ENVOY_TOKEN` in its environment, or `envoy.token` in its `envoy.json`.

With the compose files, the Dispatch container's start is refused (exit 78), naming both of
Dispatch's two settings, until one is set in `compose/.env`; under `restart: unless-stopped` the
container then restart-loops rather than stays down, while `docker compose up -d` itself exits 0.
So `scripts/up-dispatch.sh` refuses to run, and the auto-deployer refuses a deploy before its
backup and leaves the image that serves in place, when Compose resolves neither setting (both read
the settings from `docker compose config`, so `NAME=""` and `NAME="${UNSET:-}"` count as unset, as
the container would get them); started by hand,
the refusal shows only in `docker compose ps` and `logs`. `listener.compose.yml` (or
`single-node.compose.yml`) passes the listener's verifier, principal and shared token from the
same file. On a Google Cloud VM, whose service account is Dispatch's identity:

```bash
cd packages/envoy/deploy
account=$(curl -s -H 'Metadata-Flavor: Google' \
  http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/email)
token=$(openssl rand -hex 32)
cat >>compose/.env <<EOF
ENVOY_ACCOUNT_GOOGLE_AUDIENCE=envoy-listener
ENVOY_OIDC_GOOGLE_AUDIENCE=envoy-listener
ENVOY_OIDC_GOOGLE_ACCOUNTS=$account
ENVOY_DISPATCH_PRINCIPAL=$account
ENVOY_API_TOKEN=$token
ENVOY_TOKEN=$token
EOF
scripts/up-listener.sh
scripts/up-dispatch.sh
```

Then give the host's sessions the same token (`ENVOY_TOKEN=$token`, or `"token"` under `envoy` in
their `envoy.json`) before they next connect.

Elsewhere, set `ENVOY_ACCOUNT_TOKEN_FILE` to the host path of Dispatch's token file (the compose
file mounts it into the container, and refuses `up` when the path does not exist), and the
listener's `ENVOY_OIDC_ISSUER`, `ENVOY_OIDC_AUDIENCE`, `ENVOY_DISPATCH_PRINCIPAL` and
`ENVOY_API_TOKEN` instead.

## Dispatch's NATS credential

Set `DISPATCH_NATS_TOKEN_DIR` in `compose/.env` when Dispatch's hub admits its clients through the auth service.
Where `NATS_URLS` names no user, Dispatch then connects as the user `service` and presents a platform identity token, which the auth service verifies as it verifies every service's token.
An issuer that the hub's auth service trusts writes the token, and the broker's `BROKER_NATS_SERVICES` names Dispatch's principal.

For a remote hub, use `tls://` or a link already encrypted end-to-end, such as the tailnet described above.
Dispatch sends the identity token as the NATS password.
`ENVOY_ALLOW_REMOTE_NATS=1` permits a remote connection; it does not encrypt it.
A user name or password in any `NATS_URLS` entry overrides the file credential, so leave credentials out of those URLs.

- `DISPATCH_NATS_TOKEN_DIR` is the host directory that holds the token, as the file `token`.
  Compose binds the directory read-only at `/run/dispatch-nats` and sets Dispatch's `NATS_SERVICE_TOKEN_FILE` to `/run/dispatch-nats/token`.
  The directory is Dispatch's alone: it holds only `token` and the writer's temporary files.
  A relative value is resolved from the compose file's directory, `compose/`, as Compose resolves it, in whichever directory the command runs.

- The writer replaces `token` by renaming a new file over it inside that directory, never by writing it in place, which Dispatch could read half-written.
  Compose binds the directory, not the file, since a bind of the file itself would keep the file it found at start.
  For the same reason the directory exists before Dispatch starts, and the writer never removes or recreates it: a bind keeps the directory it found at start.

- The directory sits on a file system that keeps it across reboots and logouts, not a tmpfs such as `/run`, and not `/run/user/<uid>`, which goes at the user's last logout unless lingering is on; or the writer makes it before Docker starts at boot, since Docker's restart policy (`restart: unless-stopped`) also starts Dispatch at boot.
  `DISPATCH_NATS_TOKEN_DIR` names the directory itself, not a symlink that is repointed later: Docker resolves a symlink once, at start.

- Dispatch reads the file at each connect and reconnects with a later token 10 minutes before the one it holds expires, so the writer replaces the token more than 10 minutes before it expires.

- The image's user `envoy` has no fixed uid, and its uid can change with the image's base, so the token's directory and the file are readable by every user: the file at mode 0644, as Kubernetes projects a token, and the directory, with every directory under it, at mode 0755, since the bind's target takes its permissions.
  A directory above the token's directory is closed to other users of the host, since that directory is what keeps them from the token; the container sees only the directory it binds.
  `scripts/up-dispatch.sh` and the auto-deployer check that some directory above the token's directory, on its real path, has no search (`x`) bit for other users.
  They read mode bits only, so a group or ACL grant is not seen: when the writer and the user who starts Dispatch differ, open that directory to them through a group that holds only those two users.
  They judge this host's mode bits only: not the file system of a Docker daemon elsewhere (a remote `DOCKER_HOST`, a context in a VM, a deployer in a mount namespace of its own), not SELinux labels or ACL entries that deny what the mode bits allow, and not an `envoy` uid or gid that is also the token's owner or group on the host; in those cases Dispatch refuses at start only a token it cannot read or finds empty.
  Every link under the token's directory has a relative target with no `..` component, as kubelet's `token -> ..data/token` and `..data -> ..<timestamp>` do.
  In the container the directory sits at another path, so a link with an absolute target, even one into the directory on the host, or with a `..` component can resolve there to nothing or to something else; with no such link, the host resolves `token` as the container does.

- With `DISPATCH_NATS_TOKEN_DIR` unset or empty, Compose binds `/dev/null` at `/run/dispatch-nats`, and Dispatch's process gets no `NATS_SERVICE_TOKEN_FILE` and connects with no NATS credential.

- Once it is set, Dispatch's `/healthz` answers `"nats": true`; read it again after the first token's expiry, which shows that the writer's replacements reach Dispatch.

- `scripts/up-dispatch.sh` and the auto-deployer refuse, before they start or back up anything, a `DISPATCH_NATS_TOKEN_DIR` that names no existing directory, that has no directory above it closed to other users, that holds a link whose target is absolute or has a `..` component or a directory another user cannot list or enter, whose `token`, as the host resolves it, is missing, empty or not readable by every user, or that the user who runs the script cannot list, stat or read in full.
  They read no file but `token`, so a writer's temporary file at mode 0600 does not stop a start.
  An error the check does not expect, or a check that takes more than 30 seconds, as on a hung network mount, refuses too.
  They name the setting and print no value of it: a pasted token would otherwise appear in Docker's bind error, and a Dispatch that cannot read its token refuses to start, as does the image a deploy would roll back to.
  A direct `docker compose -f compose/dispatch.compose.yml up -d` runs no such check: a value pasted in place of the directory then appears in Docker's "bind source path does not exist" error and in `docker compose config`.
  `ENVOY_ACCOUNT_TOKEN_FILE` has the same exposure.

## Sync to a remote host

```bash
./packages/envoy/deploy/scripts/sync-host.sh user@hostname
```

This ships only `deploy/`; the remote runs a pinned image and does not build
the listener or Dispatch image locally. `compose/single-node.compose.yml` is not
for such a host: its `buckets` image builds from the whole checkout.
