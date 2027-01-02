# Deploy

Compose definitions run the on-prem Envoy listener, the Dispatch server against an external
database, and a single-node Envoy with its own NATS. All services use host networking. The
listener serves `127.0.0.1:9020` for local session registration and webhook ingress; Dispatch
serves `127.0.0.1:8766` by default for the SPA, Google sign-in through a Cognito sign-in pool or
with Google directly, and the native Dispatch API.

[Session mail](session-mail.md) gives the operator's report, give-again and set-place commands, the response to each session-mail alarm and the steps after a restore.

[Session move](session-move.md) gives the operator's command that moves a session to the native path and back, each way it can end and what to do then.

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

The newest image does none of the one-time work that earlier releases did, and the deployer starts it without asking.
Where the upgrade steps of [the upgrade guide](../../../docs/site/src/content/docs/dispatch/running-dispatch.md#migrations) have you run an earlier release first, such as `legion-envoy-v51.1.1`, `legion-envoy-v79.6.0`, `legion-envoy-v91.0.0` or `legion-envoy-v102.0.0`, for a late upgrade or on an old backup, take these steps from `packages/envoy/deploy`, with your own `COMPOSE_PROJECT` in place of `envoy-dispatch` if you set one:

1. Stop the deployer's service, and keep it from starting with the host.

2. Set `ENVOY_IMAGE_TAG` in `compose/.env` to the release that the guide has you run first, such as `51.1.1`, `79.6.0`, `91.0.0` or `102.0.0`, and unset it in the shell, which overrides the file.
   A release's image has the version alone as its tag, not `legion-envoy-v79.6.0`.

3. On an old backup, now restore the database, then take the steps of the upgrade guide that begin at **After you restore a backup and before Dispatch starts**, its last one apart.

4. Start that release with `docker compose -p envoy-dispatch -f compose/dispatch.compose.yml pull dispatch` and then `docker compose -p envoy-dispatch -f compose/dispatch.compose.yml up -d --no-deps dispatch`.

5. If you started `legion-envoy-v51.1.1`, wait until the guide's query on the one-time fills answers `0`.
   Then stop it with `docker compose -p envoy-dispatch -f compose/dispatch.compose.yml stop dispatch`, set `ENVOY_IMAGE_TAG=79.6.0` in `compose/.env`, and take step 4 again.

6. If you started `legion-envoy-v79.6.0`, wait until its work is done, as step 4 of the guide's upgrade steps says.
   Then stop it with the command of step 5, set `ENVOY_IMAGE_TAG=91.0.0` in `compose/.env`, and take step 4 again.

7. If you started `legion-envoy-v91.0.0`, wait until its work is done, as step 5 of the guide's upgrade steps says.
   Then stop it with the command of step 5, set `ENVOY_IMAGE_TAG=102.0.0` in `compose/.env`, and take step 4 again.

8. Once step 6 of the guide's upgrade steps is done, start the deployer's service again, and let it start with the host.
   `compose/.env` names another image than the newest one, so the deployer takes a dump, replaces the earlier release and records the new image.

The deployer compares the newest image with `compose/.env`, never with the container that runs.
While that file names the newest image, a pass starts nothing, but once a newer one is published, a pass starts Dispatch.
So after a restore for which the guide has you run no earlier release, stop the deployer's service, take the same steps of the upgrade guide, and start Dispatch yourself with the second command of step 4, with `ENVOY_IMAGE_TAG` unset in the shell, before the deployer's service.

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

The operator provisions `envoy_interests`, `envoy_roles`, `envoy_sessions`, and `envoy_known_sessions`.
A deployment with the GitHub route also needs the operator to provision `envoy_ci_state`.
Replacing a bucket while a listener runs loses the writes the deleted bucket acknowledged.
Run [`envoy-infra buckets create`](../infra/README.md#envoy-infra-buckets) before `scripts/up-listener.sh` first starts the listener on a NATS server.
If a required bucket is missing at startup, every route answers 503 and `/healthz` answers 503 `waiting`, so the health check fails.
The listener logs `listener KV bucket is missing` at ERROR until the bucket exists.
If only `envoy_known_sessions` is missing, the listener starts, names it under `/healthz` 200 `degraded`, and logs it once at WARN.
`compose/single-node.compose.yml` runs the same command in its one-shot `buckets` service for its own NATS server.

Once the bucket exists, a rolling update of a listener reads it at once, and a release that changes what a producer writes into an envelope keeps one order: roll the listener Deployment, then the plugin pair, then the Dispatch Deployment, and expect the loss the middle step leaves.
A plugin pair from before the change keeps every live delivery, because its card renderer drops a value it does not know, and loses from its 72-hour replay window every message the new value marks, so the window between the listener and the plugin pair is the window to keep short.

### Fan-out's stores

Fan-out keeps two stores and has 24 readers, and `--set` says which of them a run of `envoy-infra topology apply` makes:

- `--set native` creates `envoy_fanout`, which keeps fan-out's rows, places, owners and behind marks, its eight readers, and `envoy_fanout_liveness`, whose keys end 7 seconds after their last write.
- `--set today`, which is the default, makes the sixteen readers of `ENVOY_NOTIFICATIONS` and leaves that stream's configuration as it is, but for [the lanes that `ENVOY_TOPOLOGY_ADD_LANES` names](../infra/docs/nats-hub.md#the-auth-service).
- `--set one` makes all of these, for a deployment with one set of servers.

A run with `--stores` makes the sixteen readers only where `--set` is given too.
`envoy-infra topology check` looks for the same readers as `apply` with the same flags.
`envoy-infra topology list --json`, which takes `--set` too, names the readers of a declared store in its entry of `stores`, under `consumers`.
It names the others under the top-level key `readers`, one entry `{"stream": …, "consumers": […]}` for each stream that the table does not declare and on which `apply` makes readers.
A login that runs `apply` needs the create of each of these consumers, and no create of a stream that only `readers` names.
It needs the update of `ENVOY_NOTIFICATIONS` where `ENVOY_TOPOLOGY_ADD_LANES` is set.
No program of this release uses the two stores or the readers, so making them changes no delivery.

`envoy_fanout` has a limit of 16,563 MiB on each of three servers.
At the limit it refuses new writes and drops nothing.
Update the hub configuration and the NATS auth service first, since the hub refuses the new stores and readers without their grants.
Then make room on three servers: `fileStore` in the output of `envoy-infra topology list --json --set one` is what the declared stores need on each.
For the native servers of a deployment with two sets, pass `--set native` instead.
On a clustered hub, set `maxFileStoreGb` to hold it and expect the pods to roll one at a time; if the disks are too small, follow the [disk-growth order](../infra/docs/nats-hub.md#a-reload-not-a-replacement).

### Listener settings

| Var | Required | Notes |
| --- | --- | --- |
| `ENVOY_MACHINE_ID` | yes | Logical machine name used in published metadata and the fixed durable consumer name (`listener-<machine id>`). Pods for the same machine share that consumer; in a leased deployment only the holder receives from it. A space in the ID becomes a hyphen in the name, and a tab, carriage return, line feed, form feed, `.`, `*`, `>`, `/` or `\` is `%` and two hex digits. The listener refuses IDs containing `%`, producing the reserved durable name `listener-ci-repairs`, or producing a durable name longer than the NATS limit of 255 bytes. An unescaped ID may be at most 246 bytes, whatever the session naming mode. |
| `NATS_URLS` | yes | Comma-separated NATS URLs. A URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`; otherwise the start refuses the list, naming the URL by its position. |
| `ENVOY_ALLOW_REMOTE_NATS` | yes, for a shared NATS | Set to `1` to reach NATS on another host. Otherwise the listener refuses a non-loopback entry in `NATS_URLS` and names its position. `compose/listener.compose.yml` sets it. Point it only at the intended deployment, because a stream-owning listener can reconcile shared topology. |
| `NATS_NKEY_SEED_FILE` | no | Path to a file holding the NATS user seed. The listener trims its contents and uses it instead of `NATS_NKEY_SEED`. An empty path, an unreadable file or contents that are not a user seed refuses startup. An unreadable file is reported without its path; the listener never logs the seed. With `NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE` set, the listener uses that identity instead, and it refuses startup when a seed setting stands beside it. With none of the four set, it connects without a credential. Startup waits up to 180 seconds for NATS to accept a refused credential, measured from the first attempt. A credential still refused at the end of that wait stops the listener. A connection that gets in but lacks a required grant is a separate case; see [listener startup](../cmd/listener/README.md#start-what-ends-it-and-what-it-waits-out). |
| `NATS_NKEY_SEED` | no | The NATS nkey user seed itself, when `NATS_NKEY_SEED_FILE` is unset. |
| `ENVOY_MESSAGE_ID_KEY_FILE` | no | Path to the shared message id key file, containing exactly 64 lowercase hexadecimal characters and no newline. An empty path or a malformed key ends the start before anything is published. While the file cannot be read, the listener does not connect to NATS and publishes nothing: it logs `NATS connect failed; retrying` with this setting's name every 2 s, and starts once it can read the file. Dispatch refuses to start in each of these cases. Each NATS client reads it once and logs availability and the first 12 hexadecimal digits of SHA-256 over the file bytes, never the contents or path. Unset, derived storage ids keep their existing form. See [Keyed message ids](#keyed-message-ids) for the reader-first rollout. |
| `ENVOY_NO_SESSION_CONSUMER_GRANT` | no | `true` for a listener whose NATS user holds none of the session consumers' calls and no read of their selection bucket, as Dispatch's user (`natsgrant.Dispatch`) and a `dispatch-listener` entry of `BROKER_NATS_SERVICES` (`natsgrant.DispatchListener`) hold none; `false`, empty or unset otherwise, and any other value refuses startup naming the variable. Such a listener sends none of those calls, each of which its hub would refuse and both sides would log at ERROR: it answers every registration `503 no_grant` with no call, runs no takeover pass, never takes the expiry walk (it may not read where a session's consumer stands, so mail that the session has read would count as unread), and its place age (`envoy_expiry_walk_place_age_seconds`) stays 0, holds no copy for a session's consumer, sends no request for ClickHouse's durable, deletes no consumer of a session its reaper takes (it still deletes the session's record), relays no session and lists no consumers when it gains its durable binding, writes no session's consumer filter after an unsubscribe or a role takeover (answering as a refused write answers), and reads no cutover marker at its start or at a reconnect, running fixed names as a refused read would have it. A role claim through it keeps the machine the session's record names and writes that machine on its interest row too, so the session's own listener goes on relaying it and holding its messages. It holds no broker token to the private projects, so it may take none. It reads their list, unless it connects as a static NATS user, to keep what is private from a Legion daemon. Its lists, role and session reads, claims, publishes and sends require `ENVOY_DISPATCH_PRINCIPAL`'s verified identity; the shared bearer is no fallback. It raises no followed-topic wake. `ENVOY_CONSUMER_NAMES=fresh`, `ENVOY_EDGE_PROJECTS` and `ENVOY_AGENT_SECRETS_URL` beside it each refuse startup naming both variables. Set it only while the user's grant holds none of those calls: a grant that gains the bucket's read, as Dispatch's fresh-names change gives Dispatch's user, needs the marker read, so that change unsets it. `gcp:Dispatch` renders it on the dispatch-listener. A listener build older than the variable ignores it. |
| `ENVOY_LISTENER_PORT` | no | Defaults to `9020`. |
| `ENVOY_LISTEN_HOST` | no | Defaults to `127.0.0.1`. |
| `ENVOY_TRUSTED_PROXY_RANGES` | no | Comma-separated CIDRs of the proxies whose `X-Forwarded-For` the listener reads its caller from, such as an internal Application Load Balancer's proxy-only subnet; each is written as the network it names, none is `/0` and none is an IPv4-mapped IPv6 prefix, or the listener refuses to start, naming the entry's position. From a peer in them, the caller is the second-to-last entry of the one `X-Forwarded-For` line, the client the proxy appended, an IPv6 client by its /64; entries left of it choose nothing. That address is the caller record's `peer` and the broker-token check's per-address bucket. A `/v1` request from such a peer without that line gets `400`, logged as `listener: request from a forwarding proxy without the address it forwards`. A `/v1` request from such a peer without a broker token that verifies (no credential, the `ENVOY_API_TOKEN` bearer, an identity token, or a broker token the broker refuses) gets `401`, counted in `envoy_listener_proxy_refusals_total{path}` and logged as `listener: request through a trusted proxy without a broker token` with its forwarded `caller`, the class it `presented` and the `reason`, since every machine that reaches the proxy reaches the listener through it; a peer outside the ranges is served as before. A body-less request from such a peer that a route answers `503` gets its DPoP proof back, so the balancer's one retry of it is served. Unset, a listener that is no edge trusts no proxy, and every caller is its connection's address or, on `ENVOY_PROXY_PORT`, the one that the PROXY header names; an edge listener (`ENVOY_EDGE_PROJECTS`) trusts Google's front ends whether this is set or not. The boot line `listener API forwarding proxies:` names the ranges read. Every listener keeps an idle client connection open for 650 seconds, above the 600 seconds such a balancer keeps one to a backend. |
| `ENVOY_API_TOKEN` | conditional | Required when the listen address (`ENVOY_LISTEN_HOST`, or the `ENVOY_LISTEN_FD` socket's) is not loopback and neither the OIDC pair, the Google pair nor the broker-token settings (`ENVOY_AGENT_SECRETS_URL` and the settings beside it) are set; matching bearer token for Listener API requests. Empty no longer opens `/v1` while the OIDC pair or the Google pair is set. Each request it admits is counted as `credential="shared_token"` in `envoy_listener_requests_total` and logs `listener: request admitted on the shared token` at most once a minute for each caller address, naming the route, the address and the caller's `user_agent` and how many admissions from that address it `held` since its last line. |
| `ENVOY_OIDC_ISSUER` | conditional | OIDC issuer whose projected service-account tokens authenticate to `/v1` beside `ENVOY_API_TOKEN`. Set with `ENVOY_OIDC_AUDIENCE` or not at all; half the pair refuses to boot naming the missing one. An issuer that does not answer discovery refuses no boot: the listener starts and serves, reads the issuer's discovery document in the background (at once, then again 5 to 30 seconds after each failure, logging `oidc: discover the issuer` at ERROR at most once a minute) and when a token needs it, and until it has read it answers a projected token `503` with `Retry-After: 1`, never `401`, while the shared token, `/healthz`, `/metrics` and the webhooks are served. A request waits for the discovery document and then the key set at most 4 seconds together, inside its 10-second write deadline and below Dispatch's 5-second call window; past that, a token with sound claims gets the same `503` (one its own claims refuse, such as for another audience or expired, still gets `401`), and a read it started carries on and is kept for the next request. That `503` carries the code `identity_unchecked`, and Dispatch's client makes the call again on its identity token after the `Retry-After` while that wait fits in what is left of its 5-second window. When the cached key set is older than 15 minutes, by less than a minute, a token whose key it holds is answered from it at once while the set is read again in the background; an older set is read again first. So for a request that waits, while the issuer answers within its wait, a key the issuer has withdrawn is accepted for at most 16 minutes after the last good read. A request whose 4-second wait ends before the read of an older set lands is answered from the cached set until that read lands, at most 10 seconds later. A request whose client has hung up or half-closed, other than a session's stop or unsubscribe, is not answered from a set older than 16 minutes; younger sets answer it as they answer any request. While the issuer fails, the cached set answers the keys it holds. After a failed read of the key set, no other read is made for 5 seconds: tokens whose key the cached set holds are answered from it meanwhile. During a key rotation, a token signed by a key the listener has not yet read waits for the read under way, or gets the `503` for 5 seconds after that read failed and is then looked for again. When a read that a key id missing from the cached set prompted succeeded without that key less than a minute ago, the token is a `401` until the next such read, at most a minute after that one. So a roll completes while the issuer cannot be read (a wrong value, an issuer that is down, a pod with no egress to it), and every projected-token caller then gets that `503`: `/healthz`'s `oidc` field reads `false` and `envoy_listener_oidc_issuer_discovered{issuer="cluster"}` reads `0` until the listener has read it, `true` and `1` after, and neither decides `/healthz`'s status. Nothing this repository renders scrapes the listener's `/metrics`, so the deployment that runs the listener adds that scrape and an alert on the gauge reading `0`; without them nothing shows this state. |
| `ENVOY_OIDC_AUDIENCE` | conditional | Audience those tokens must carry (`envoy`). Set with `ENVOY_OIDC_ISSUER` or not at all. |
| `ENVOY_OIDC_ACCOUNTS` | no | `system:serviceaccount:<namespace>:<name>` subjects separated by commas or spaces: the only accounts whose projected tokens the OIDC pair admits. Unset or empty admits every account the issuer signs for, which is any pod of the cluster. A value that names no account (only blanks or commas) refuses startup naming the setting, and so does a comma that leaves an entry empty (a leading or trailing comma, or two in a row), naming which entry. Set without `ENVOY_OIDC_ISSUER` it refuses startup naming the pair it needs, and with an entry of another shape it refuses startup naming the entry; an unlisted account is answered 401 and logged `listener: service-account token rejected` with `reason` `not_listed` and the subject. |
| `ENVOY_OIDC_GOOGLE_AUDIENCE` | conditional | Audience a caller's Google identity token must carry, for a caller on Google Cloud that holds no Kubernetes token (a Cloud Run service). The issuer is Google's, read as `ENVOY_OIDC_ISSUER`'s is: an issuer that does not answer discovery refuses no boot, a roll completes, and a Google identity token is answered `503` until it is read; `/healthz`'s `google` field and `envoy_listener_oidc_issuer_discovered{issuer="google"}` report it as `oidc` and `issuer="cluster"` report the cluster's. Set with `ENVOY_OIDC_GOOGLE_ACCOUNTS` or not at all; half the pair refuses to boot naming the missing one. |
| `ENVOY_OIDC_GOOGLE_ACCOUNTS` | conditional | Service account addresses the Google pair admits, separated by commas or spaces and compared in lower case; the token must name one in its `email` claim with `email_verified` true, so the caller fetches it with `format=full`. An entry that is not an address refuses startup naming it, and so does a comma that leaves an entry empty. A refused token is logged `listener: Google identity token rejected` with its `reason` and, for a token that verifies, the account it names. |
| `ENVOY_DISPATCH_PRINCIPAL` | no | Dispatch's verified service account: a `system:serviceaccount:<namespace>:<name>` subject the OIDC pair admits, or a service account address the Google pair admits. A listener Dispatch sends through must name it, and Dispatch must present its own identity (`ENVOY_ACCOUNT_TOKEN_FILE`, or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` on Google Cloud), or Dispatch sends no direct message through the listener's send route; a message to a session that no store of the listener knows still goes where Dispatch has NATS, unless it is `connected_only`, since Dispatch publishes it on the session's subject itself (`QueueForUnknownSession`). Only that principal may send the source `dispatch`, which every Dispatch send carries, or `role` on `/v1/messages/send`, `dispatch_post` on `/v1/messages/publish`, or `keep_for` on either; a Legion daemon's own broker token may also send `keep_for`, of at most one hour, on a role publish to a role of its own project on `/v1/messages/publish`, which makes no publish Dispatch's own. On `/v1/messages/send` a daemon's `keep_for` with no `role` is refused `400` naming `keep_for`; one whose `role` is another project's, or whose keep time is past the hour, is refused naming `keep_for` (`403`, `400`), since the keep time is read first; and one within both is refused `403` naming `role`. Other callers receive `403` naming the field. If this value is unset, all callers but a Legion daemon's token for `keep_for` receive that refusal for each of them. Source `github` is refused `400` naming `source` from every caller, on `/v1/messages/send` and `/v1/messages/publish` alike, and `/v1/messages/publish` refuses source `dispatch` with `400` naming `source` on every topic but for this principal's publish that carries `dispatch_post` or `keep_for`. A refused send's `listener send` line records its source. Dispatch retries the same pending message or comment mention after `404 role_not_kept`, within an hour of the attempt's creation. A value of neither shape, or one no configured identity pair admits, prevents startup. The start-up log's `listener role marks:` line names this principal as the one caller whose send may carry `role` and source `dispatch`, or no caller while this value is unset. |
| `ENVOY_DISPATCH_ENDPOINTS` | no | `off` (the default, also when empty) or `on`; any other value stops the listener at startup. `on` makes the listener answer the five request subjects that `native.DispatchEndpointSubject` makes (`listenerwire/native/subjects.go`). Set it only on the listener beside `envoy-dispatch`, which connects as Dispatch's NATS user or under a `dispatch-listener` entry for the same machine id: any other NATS user is refused the subscriptions, and `/healthz` then answers `dispatch_endpoints` `false`. On a hub with a NATS auth service, `on` needs the login through it (`NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE`), which alone gives that user the read of the private projects. Beside `NATS_NKEY_SEED` or `NATS_NKEY_SEED_FILE` it stops the listener at startup, naming both. The start checks no other login: with none, or with a user and a password in `NATS_URLS`, the listener starts, and on a hub without logins anybody who reaches the hub can send these requests. With `on`, `envoy_private_projects_unknown` reads 1 until Dispatch has finished the list of private projects, also where its bucket is missing. No Dispatch build uses these subjects yet. |
| `ENVOY_WEBHOOKS` | no | Comma-separated enabled webhook providers. Without `github` the listener opens no CI store and publishes no CI settlements. With `github` the listener publishes GitHub's lane (`notifications.github.>`). Besides Dispatch's user and a `permissions` user whose rules allow it, two kinds of NATS user may publish on it directly: on a NATS whose users envoy-infra renders, a `listenerMachineId` user with `githubWebhook: true`; on a hub whose NATS auth service admits the listener, a `webhook-listener` entry of `BROKER_NATS_SERVICES`. On such a NATS, those publishes are refused under any other user. |
| `ENVOY_GITHUB_WEBHOOK_SECRET` | conditional | Required when GitHub webhooks are enabled. |
| `ENVOY_SLACK_SIGNING_SECRET` | conditional | Required when Slack webhooks are enabled. |

### Cloud webhook intake

Run `envoy-intake-receiver` at the public webhook address on Google Cloud or Amazon Web Services.
The receiver checks each signature and waits for the cloud queue to confirm storage before it returns success.
The listener takes events from separate queues for continuous integration (CI) events and all other events, then runs the same webhook handlers that answer direct HTTP requests.
Keep the listener's webhook secrets set for the providers it handles so it can sign stored requests again after a secret change.

| Program | Setting | Value |
| --- | --- | --- |
| Receiver and resend command | `ENVOY_INTAKE_QUEUE_CI`, `ENVOY_INTAKE_QUEUE_OTHER` | The two publish addresses. |
| Listener | `ENVOY_INTAKE_READ_CI`, `ENVOY_INTAKE_READ_OTHER` | The two read addresses. |
| Listener | `ENVOY_INTAKE_PUBSUB_REGION` | Google region for both work subscriptions, for example `us-west1`. |
| Listener and resend command | `ENVOY_INTAKE_FAILED` | The failed queue's publish address for the listener and read address for the resend command. |
| Listener | `ENVOY_INTAKE_IN_HAND_CI`, `ENVOY_INTAKE_IN_HAND_OTHER` | Positive limits on deliveries in hand, including active handlers and deliveries awaiting acknowledgment, on either provider. CI defaults to 8 and the other lane to 4. |
| Listener | `ENVOY_INTAKE_FAILURE_LIMIT` | Positive duration such as `90m`. Defaults to `12h` when unset. Empty, zero, negative and malformed values stop startup. |
| Listener | `ENVOY_INTAKE_SET_ASIDE` | Delivery IDs separated by commas or whitespace. The listener moves those events into the failed queue without trying them. |

The two lanes share a memory budget for decoded bodies. While a delivery waits for room, the reader renews its lease.

On Google Cloud, use `pubsub://<project>/<topic>` for a publish address and `pubsub://<project>/<subscription>` for a read address.
Create the continuous integration, other-event, and failed-event subscriptions before starting any writer to their topics.
Set message retention to 31 days on all three subscriptions and set their expiration policy to never expire, including the failed-event subscription that operators read only when resending.
A publish to a topic with no subscription can succeed without preserving the message.
Enable exactly-once delivery on both Pub/Sub work subscriptions and set `ENVOY_INTAKE_PUBSUB_REGION` to their serving region. This selects the same locational endpoint for every listener's pulls, lease changes, and acknowledgments.
Envoy publishes up to 9.5 MB of compressed data per Pub/Sub delivery. At 128 CI deliveries in hand, those compressed bodies can retain about 1.2 GB before the other lane, transport buffers, and the listener's other work.
Both queue lanes share a 64 MiB limit for decoded bodies. The listener keeps a waiting delivery leased until there is room to decode it.
Include memory for decoded headers and handler allocations when sizing the listener.
When Pub/Sub refuses a stale acknowledgment ID, the reader leaves the delivery with its current holder.
On Amazon Web Services, use the HTTPS URL of each Simple Queue Service (SQS) queue.
Set message retention to 14 days on all three queues before starting the receiver and listener.
Give the receiver publish access to the two work queues, the listener read access to the two work queues and publish access to the failed queue, and the operator read access to the failed queue and publish access to the work queues.
For SQS, publish access is `sqs:SendMessage`. Read access includes `sqs:ReceiveMessage`, `sqs:DeleteMessage` and `sqs:ChangeMessageVisibility`.
Protect work-queue publish access like the webhook signing secrets, because the listener signs and handles the events it reads from these queues.

The listener warns after an hour of retryable failures, including when no other delivery passes.
For a delivery queued more than three days ago, one hour of failures in the current listener is enough once another delivery in the same lane succeeds and the failing delivery has had another try.
After seven days in a work queue, a delivery that still fails a retry moves to the failed queue even if no other delivery passes.
Resending publishes a new work item with a new queue timestamp. The separate seven-day cutoff for continuous integration events uses their original receipt time and applies before the handler runs.

To serve webhooks directly over HTTP, leave `ENVOY_INTAKE_READ_CI`, `ENVOY_INTAKE_READ_OTHER` and `ENVOY_INTAKE_FAILED` unset on the listener.
Before enabling the reader, deploy the webhook-listener grant and provision `envoy_webhook_handled` with `envoy-infra topology apply --webhook-intake`.
The listener requires 72-hour retention, room for 25 GiB per JetStream replica, and a bucket that refuses new writes at capacity while preserving the records it already holds.
Use `fileStore` from `envoy-infra topology list --json --webhook-intake` to size each server before applying, with `--set one` too where the deployment has one set of servers. The bucket adds 27.5 GiB per server including Raft headroom.
On a Google clustered hub, set `maxFileStoreGb` explicitly for the intake capacity. Keep the existing claim template size and use the [disk-growth order](../infra/docs/nats-hub.md#a-reload-not-a-replacement) if the retained claims need more room. Check that the preview preserves the StatefulSet and volumes.
Amazon's `aws:NatsService` uses elastic file storage. If your server configuration sets a separate `max_file_store` limit, give it the capacity from the topology list before applying.
Use `envoy-infra topology check --webhook-intake` to check the bucket configuration after provisioning.

If a prerelease created the bucket without a byte limit, pause the webhook writers and inspect `KV_envoy_webhook_handled` in the account that owns it.
Once retained bytes are below 25 GiB and the servers have room, update the existing stream's byte limit to `26843545600` in place. Keep its retention, history, replica count, and discard policy.
Read the stream back and check that it kept its stored records before resuming the writers. `topology apply` refuses to lower an unlimited stream's byte limit.

For a delivery queued for up to three days, the configured failure limit counts retry time while other deliveries in the same lane succeed.
At the limit, the listener moves the delivery to the failed queue with reason `retry_time_exceeded`.

Run `envoy-infra intake resend --limit 10` with the operator's queue settings to send up to ten failed deliveries again.
The command prints IDs and reasons, and warns before sending a delivery older than 72 hours because an agent may receive it again.
The original arrival time still applies to the seven-day limit for CI events.

See the [infrastructure guide](../infra/README.md#webhook-intake) for the Pub/Sub and SQS backlog alarms and their notification destinations.

### Rolling out the exact-copy absence proof

Before a session-serving listener uses the exact-copy absence proof, install `$JS.API.STREAM.INFO.ENVOY_CI_COPIES` beside its existing copy GET.
For static users, apply a hub render from the updated infrastructure plugin; add the same exact allow to an explicit `permissions` user whose configuration copies an edge grant.
For callout users, deploy the updated auth service to every answering replica and reconnect the listeners afterward so their issued grants include it.
A reload does not rewrite issued claims; a reconnecting client receives the grant its answering auth replica issues.
At `first-hold`, `CLIENTS` reaches the copy stream through the whole JetStream API import from `JETSTREAM`; at `containment`, the exact INFO and GET are already imported from `STORE`.
No new bridge, advisory, body-read or write permission is required.
Check the INFO response through the listener's real credential and account, including its copy-stream name, epoch and detailed deletion metadata.
Then observe one retained copy delivered, one genuinely expired reference settled, and an unknown or denied proof left pending with its stored copy intact.
Grant arrays and local rendered fixtures do not establish that these rights reached a deployed connection.

### Recreating `ENVOY_CI_COPIES`

A CI receipt names its copy by sequence and by the epoch of `ENVOY_CI_COPIES`, the stream's creation time. After the stream is deleted and created again, a server that still holds the deleted stream and counts itself its leader can answer the webhook listener's epoch read with the old epoch, and a receipt can then name the old epoch with the new stream's sequence ([envoy.md](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/envoy.md) describes the check and its limit). Dispatch still applies the copy when it reads it from the new stream. If the copy is lost first, the receipt's debt stays open, since Dispatch repairs a receipt only of the epoch its copy reader holds. While a head has an open debt, its window evidence is not current, so the merge window reads that head's checks as unread and does not merge it; it does not fall back to GitHub reads. The head stays unmerged until a new push or until you clear the debt.

To recreate the stream without this race:

1. Unset `ENVOY_GITHUB_CI_COPIES` on every webhook listener and restart them, so that no delivery stores a receipt.
2. Delete the stream and make it again with `envoy-infra topology apply`.
3. From the system account, send the request `$SYS.REQ.SERVER.PING.JSZ` with the body `{"accounts":true,"streams":true}` and collect every server's reply. Each reply lists the streams its server holds under `data.account_details[].stream_detail[]`, each with its `name` and `created`.
4. Wait until every server of the cluster has replied and each one that lists `ENVOY_CI_COPIES` shows the new stream's `created`. Then set `ENVOY_GITHUB_CI_COPIES=on` again and restart the webhook listeners.

A webhook listener logs the WARN line `CI copy stream identity: a read answered the epoch of a replaced stream` and counts `envoy_listener_ci_copy_stale_epoch_answers_total` when a read sent more than 200 ms after a newer stream was created answered the epoch of the stream that the newer one replaced. It sees such an answer only when a read also answers the newer epoch. The line names the smaller of the two epochs `stale_epoch`, and a replacement's `created` can be earlier than that of the stream it replaced, so take stream identities from the servers, as below. After a recreation that skipped the steps above, or after that line, clear the open debts of each retired stream with these steps. They keep the copies on: [ci-lane.md](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/server/ci-lane.md#a-planned-shutdown-of-the-copies) says what turning them off needs. Do not delete or create `ENVOY_CI_COPIES` or `ENVOY_CI_RECEIPTS` from step 1 until step 7 ends.

1. From the system account, send `$SYS.REQ.SERVER.PING.JSZ` with the body `{"accounts":true,"streams":true}`, as in the recreation steps above. Step 1 passes when every server of the cluster has replied, at least one server lists `ENVOY_CI_COPIES` and all that list it show the same `created`, and at least one server lists `ENVOY_CI_RECEIPTS` and all that list it show the same `created`. These are the live streams. Until step 1 passes, wait and read again: a server that does not reply can come back still holding a retired stream. A receipt names a retired epoch only when a server that still holds the retired stream answers the listener's epoch read after the copy is stored (`internal/webhook/ci_copy.go`). So once no server holds it, only a request that read the epoch before this step can still publish such a receipt.
2. List the epochs of the open copy debts. An epoch is a stream's `created` in Unix microseconds.

   ```sql
   select stream_epoch, count(*) as debts, min(received_at) as first_received
   from ci_receipt_uncovered
   where raw_stream = 'ENVOY_CI_COPIES'
   group by stream_epoch
   order by stream_epoch;
   ```

   Each epoch other than that of the live `ENVOY_CI_COPIES` is retired: after step 1, no server holds its stream, so its copies are gone. Do not pick retired epochs by their order. Clear one retired epoch at a time with steps 3 to 7, each time in a new `psql` session. Stop when this list holds no retired epoch, or when, for each retired epoch that it still holds, step 5 lists no debt except those that you keep open in step 6. Step 5 leaves out a debt whose delivery Dispatch holds or will try again, until Dispatch applies that delivery, which settles the debt, or marks it poison, after which step 5 lists it. So when only such debts are left, check again later with steps 1 to 5. Dispatch tries such a delivery again, waiting at most an hour between tries, once its release handles that kind, and marks it poison after 24 tries that end in a retry (`internal/dispatch/cievents/handlers.go`).
3. Start step 3 at least one minute after step 1 passes. A webhook request reads the epoch and publishes its receipt within one 15-second deadline (`githubHandleDeadline` in `internal/webhook/github.go`), so after that minute every receipt that names a retired epoch is stored, and the sequence that you read next includes it. Read `state.last_seq` from the stream info of `ENVOY_CI_RECEIPTS`, and then from that of `ENVOY_CI_COPIES`, in that order. A listener stores a copy before its receipt. Wait until the consumer `dispatch-ci` of `ENVOY_CI_COPIES` shows an `ack_floor.stream_seq` at or past the copy sequence. Dispatch keeps a copy that it holds in progress and hands back a copy that it must try again, so neither is acknowledged yet (`internal/dispatch/delivery/ci_event_intake.go`).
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

6. Clearing a debt tells Dispatch that nothing is owed for that delivery: it does not apply the delivery, and Dispatch's record of that check can stay behind GitHub until the check's next delivery or a new push. So compare each listed check (`kind`, `object_id`, `context`) with GitHub first. To keep a debt open, delete its row from `listed`. If `listed` is then empty, end this pass here. The clear does not touch a debt of the live stream: Dispatch settles such a debt from an applied copy of the same delivery when it has one, and otherwise repairs it as usual.
7. Do step 1 again. If it does not pass with the same two live `created` values, start again at step 1 in a new session. Otherwise clear the debts that are still in `listed`. The update clears the listed debts that are still open and not held or set aside, only while the fence still prints the retired epoch, and prints each debt that it cleared. If you do not see its result, for example because the connection dropped, start again at step 4 in a new session: step 5 does not list a debt that the update cleared.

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

The fence, the list and the clear match no row when Dispatch holds no position for `dispatch-ci-copies` or `dispatch-ci-receipts`, or when a position's `stream_epoch` is not the live epoch that you set. The clear changes only debts that step 5 listed, that are still open and that name the retired epoch, never a debt of the live stream. A stale receipt can also start covered, when an earlier receipt of the same check and epoch has already been answered past its sequence. It leaves no row to list, and that delivery's state reaches Dispatch only through the check's later deliveries.

### Keyed message ids

The listener and Dispatch use the same `ENVOY_MESSAGE_ID_KEY_FILE` to derive storage ids.
Keep the key away from sessions, agent pods and programs that run beside sessions; those programs retain their own stable random publication ids.
The file contains exactly 64 lowercase hexadecimal characters representing 32 random bytes, without whitespace or a trailing newline.
The deployment supplies the file and its read-only mount; the Compose examples do not mount it or pass the setting automatically.

Deploy a reader-capable listener and Dispatch everywhere before mounting the file, including each machine listener until its login ends.
The reader-capable release reads both clear and keyed storage ids without needing the key.
Mount the file with the first listener release that looks up a keyed hand-off before it sends one, once every listener runs it.
You can mount it earlier, once every listener and Dispatch run a reader-capable release.
The price is small: an earlier release stores a keyed hand-off under an id that the later one does not look up, so a send that is retried around that upgrade can store a second hand-off.
The daemon records a question once for its project, identity and role token, so it delivers the two once.
Once the file is mounted, removing it returns to clear writes but does not permit a release older than that reader-capable floor.
Compare the startup fingerprint across the writers without printing the key.
Replacing the file does not change an existing client's key; a new client reads it at startup.
An invalid configured file refuses Dispatch startup, `config check`, `migrate` and `migrate wait`, even with `DISPATCH_NATS_DISABLED=1`.
Give migration containers the same configuration and file mount as the server.

Only keyed writes add compatibility metadata on role kept lanes; clear writes retain their size boundary and their existing headers, except that a withdrawal mark carries no receipt headers.
Keep and receipt headers are read only on listener-owned lanes, unqualified agent subjects and Dispatch's own form for a session.
The listener reserves predictable future-copy room only at keyed listener admission, while the original sender awaits acceptance, including when no live session holds the role.
Delivery of accepted mail checks the actual copy's complete headers and body against `max_payload`, and its headers against JetStream's 65,535-byte header-block limit.
Required kept-copy metadata that alone exceeds either bound gets the typed metadata size refusal; a body already too large keeps its ordinary size refusal.
Terminal-report paths send a sender notice or finish with a log-only disposition; a failed required report leaves the copy pending for retry.

During mixed modes and for 72 hours afterward, a message can be stored twice.
A host drops the second copy when both carry the same event id, but an HTTP resend can carry a fresh event id and reach the session twice.
A clear and keyed role keep can each use one of the three tries, so an unclaimed role message can end after two hours rather than three.
Dispatch tells the sender when the tries are used up.
A copy with no sender produces no sender notice.
While listeners with and without the key run together, two more things can happen:

- A listener with the key can accept a kept role message whose caller key has tens of thousands of characters, and a listener without the key cannot copy it for the role's next holder.
  The message ends, and its sender is told.

- A role message that the stream stores 55 minutes or more after its holder was looked up, and whose role changes hands at that moment, can be delivered although its sender was told that it was not.
  The listener's log line `listener role send's forward was stored past its fence` names each message that this can concern.

## Recreating a listener's durable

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
durable can still decide the message. Each other listener whose user holds the session consumers'
calls decides such a message, whichever listener the session's interest row names. While the
session has a record, another listener leaves its messages to this one where the row names this one
(`session.AgentOwnedElsewhere`). With no other listener to decide the message, its wake is lost,
and the released pod that it would wake stays released.

To keep the durable's cursor, recreate it from its own config at the start that "Where the new
durable starts" gives. Do it while no listener runs for that machine. A listener that holds the machine's delivery lease, or runs without one, and
reads the durable between the delete and the add creates it again at deliver policy `new` before
the add can recreate it at its cursor.

For a `listener`, `webhook-listener` or `edge-listener` machine, use that machine's own listener credential.
It keeps the create and delete of its own durable; another machine's credential and the operator's credential are denied both.
For an edge machine, pass `--inbox-prefix` to every `nats` command with the value returned by `natsgrant.EdgeInboxPrefix(<machine id>)`: `_INBOX_envoy_edge_` followed by the machine id in the listener's spelling, including `%2E` for each dot.
The listener beside Dispatch cannot use this procedure yet: its credential, of kind `dispatch` or `dispatch-listener`, holds no delete of its durable, and no other grant authorizes that delete.
That delete is refused until a later release gives one of the two grants the delete of that listener's durable.

```bash
d='listener-<machine id>'
nats consumer info ENVOY_NOTIFICATIONS "$d" --json > old.json
```

Set `start` from `old.json` as the next section says, and then:

```bash
jq -e --argjson start "$start" '.config | del(.idle_heartbeat, .flow_control, .opt_start_seq, .opt_start_time, .filter_subject, .filter_subjects) + $start | .ack_policy = "explicit"' old.json > new.json &&
  nats consumer add ENVOY_NOTIFICATIONS --config new.json --validate &&
  nats consumer rm ENVOY_NOTIFICATIONS "$d" -f &&
  nats consumer add ENVOY_NOTIFICATIONS --config new.json
```

The new config leaves out the old filters, and the listener sets its own when it starts. With several
filters, NATS moves a start by time forward to the first stored message of another one, and so skips
messages.

If the `rm` worked and the last line did not, keep `old.json` and `new.json`, and run that last
line alone again before any listener of the machine starts. A listener that has started has made the
durable at new messages: stop it, delete that durable, and then run the last line.

The next holder of the machine's delivery lease, or the next listener that runs without one, applies the rest of its consumer policy to the
recreated durable (its filter, the full wildcard `>`, ack wait, max ack pending, max deliver and
inactive threshold) and subscribes to its deliver subject. It keeps the durable's start. The
durable then delivers again each message past its start that the old durable had acknowledged.

### Where the new durable starts

Start one past the old durable's ack floor, the position up to which it had acknowledged every
message. That skips no message, and delivers again each one past the floor that was acknowledged
already:

```bash
start=$(jq -c '{deliver_policy: "by_start_sequence", opt_start_seq: (.ack_floor.stream_seq + 1)}' old.json)
```

But the floor that `nats consumer info` shows can stand still for days while the durable goes on:
after a message that NATS stopped delivering without an acknowledgement, it moves only once no
message waits for one. A start there delivers again everything that the stream still holds. So look
first:

```bash
nats stream info ENVOY_NOTIFICATIONS --json > stream.json
jq --slurpfile stream stream.json '{next: (.ack_floor.stream_seq + 1), first: $stream[0].state.first_seq, delivered: .delivered.stream_seq, waiting: .num_ack_pending, to_deliver: .num_pending}' old.json
```

The floor stands still where `next` lies below `first`, or where `delivered` is far past `next`
while only a few messages are `waiting`. There, and nowhere else, you can start by time instead: two
hours before the listener last ran normally, in UTC. It ran normally while it was up and had nearly
nothing `to_deliver`. This leaves `start` empty for a time that is not a past one in this form, and
the recipes then stop before they change anything:

```bash
start=$(jq -cn --arg at '<YYYY-MM-DDThh:mm:ssZ>' 'if ($at | fromdate | todate) == $at and ($at | fromdate) < now then {deliver_policy: "by_start_time", opt_start_time: $at} else error("not a past time as YYYY-MM-DDThh:mm:ssZ") end')
```

Two hours, because the listener can keep giving a message back for about 88 minutes before it gives
it up, and a restart begins that anew. With `ENVOY_UNPLACEABLE_RETRY_WINDOW` above 5 minutes (it is
60 seconds by default), go back 20 times that window and half an hour more. A start by time delivers
every message stored since then again, and skips an older one that the old durable still owes. In
doubt, start at the floor.

### Moving a listener off a fresh durable name

A listener of an earlier build that ran with `ENVOY_CONSUMER_NAMES=fresh` read the stream through
a durable named `listener-<machine id>~` and 22 random characters. This build reads through
`listener-<machine id>` alone. Where that consumer does not exist, the listener creates it at
deliver policy `new`, and skips each message that the old one had not acknowledged.

So before such a listener gets this build, look for the old consumer. List the names with the
operator's login: its grant reads them in every phase of the writer hold, and an edge machine's
grant does not.

```bash
names=$(nats --inbox-prefix _INBOX_envoy._operator consumer ls ENVOY_NOTIFICATIONS --names) &&
  { grep -E '^listener-.*~[0-9A-Za-z]{22}$' <<< "$names" || echo 'no old consumer'; }
```

An error of `nats` is no answer: go on only after a name or `no old consumer`.
This list only says whether there is one: take the name that you paste below from the machine's record.
Any listener's login can create a consumer, and one with a `'` in its name would run as a command there.

A machine can have two such consumers: the one that its listener reads through, and one that the
listener gave up while its create was still under way. Take the first. The second can stand at a
later place, and a copy of that place skips messages that the old listener still owes. The machine's
record in `envoy_session_consumers` names the first as `current`. Read it with the operator's login,
whose grant holds this one read of the bucket and not the direct read that `nats kv get` sends.

```bash
d='listener-<machine id>'
key="durable.$(jq -rn --arg d "$d" '$d | @uri | gsub("%"; "=") | gsub("~"; "=7E")')"
nats --inbox-prefix _INBOX_envoy._operator req --raw '$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers' \
  "$(jq -cn --arg key "$key" '{last_by_subj: ("$KV.envoy_session_consumers." + $key)}')" |
  jq -er --arg d "$d" '.message.data // empty | @base64d | fromjson | .current // empty
    | select(startswith($d + "~") and (ltrimstr($d + "~") | length == 22 and (test("[^0-9A-Za-z]") | not)))'
```

While the old listener runs, `nats consumer info` of that consumer also shows `push_bound: true`.
The command prints only a name of this machine's durable, `~` and 22 letters or digits.
Stop if it prints none, or if another one is the bound one, and find out why first.

If there is an old consumer, and `listener-<machine id>` does not exist, make the fixed durable first, with
that machine's own listener credential, as above. The old listener can run meanwhile, and nothing
is deleted. The new consumer takes one thing from the old one, its position. Copy no other setting: another listener can have changed one, such as `headers_only`,
and the new listener's start corrects only its own consumer policy. The deliver subject is a new
one too, since the old listener holds the old one and would get the new consumer's messages.
For an edge machine, `inbox` starts with the prefix that `--inbox-prefix` takes, not `_INBOX`.

```bash
old='listener-<machine id>~<22 characters>'
d="${old%~*}"
inbox="_INBOX.$RANDOM$RANDOM$RANDOM"
nats consumer info ENVOY_NOTIFICATIONS "$old" --json > old.json
```

Set `start` from `old.json` as "Where the new durable starts" says. For a start by time, count back
from now if the old listener runs and has nearly nothing `to_deliver`. Then:

```bash
jq -n --arg d "$d" --arg inbox "$inbox" --argjson start "$start" '{name: $d, durable_name: $d, deliver_subject: $inbox, ack_policy: "explicit", replay_policy: "instant"} + $start' > new.json &&
  nats consumer add ENVOY_NOTIFICATIONS --config new.json --validate &&
  nats consumer add ENVOY_NOTIFICATIONS --config new.json
```

Then stop the old listener, and start the first listener of this build only once the old one has ended.
The two read through different consumers, so this build does not wait for the old one, as it does for an old build that is bound to `listener-<machine id>`.
Beside an old build without the delivery lease, or without the grant for it, both deliver each message and both relay each session.
An old build that holds the lease shares it with this one, so only one of the two receives, each from its own consumer.
A Deployment that starts its new pod before it stops the old one goes to zero replicas first.

The new listener delivers again each message that the old one acknowledged after the `info`. With a
start at the floor, none is skipped. Once the new listener has bound `listener-<machine id>`, delete the old consumer
by hand, or leave it: NATS removes it after 7 days with no listener bound to it.

If `listener-<machine id>` exists too, the new listener goes on at that consumer's own place.
That skips nothing, and delivers again what the old listener has acknowledged since the change to fresh names.
To start at the old listener's place instead, go through the same two blocks with that machine's own listener credential, and put this line before the last line of the second:

```bash
  nats consumer rm ENVOY_NOTIFICATIONS "$d" -f &&
```

Where that `rm` worked and the last line did not, go on as "Recreating a listener's durable" says.
The delete gives up each message that `listener-<machine id>` still owes from before the change to fresh names: the fresh-named consumer was made at new messages then, so no other consumer owes them.

A listener that goes back to an earlier build with `ENVOY_CONSUMER_NAMES=fresh` reads through its old consumer again, and delivers again what this build acknowledged meanwhile.
Where that consumer is gone, it makes one at new messages, and skips what this build had not acknowledged.
Before an edge listener goes back, bring back the hub and the broker to the release that they ran with that build:
a later one can refuse the edge listener the record of its own consumer, and then it makes no consumer.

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

Compose passes `DISPATCH_SERVER_URL`, `NATS_URLS` and `DISPATCH_MACHINE_ID` (as `ENVOY_MACHINE_ID`) from `compose/.env` to Dispatch, but not `DISPATCH_SERVED_ORIGINS` or `DISPATCH_FORMER_ORIGINS`.
It also passes `DISPATCH_NATIVE_NATS_URLS`, a second set of NATS servers for the live view of an agent, and unsets it where it is empty.
The service does not mount an agent's `envoy.json`.
Set `DISPATCH_NATS_DISABLED=1` when no NATS connection is available.
When NATS is enabled, provision `ENVOY_NOTIFICATIONS` on the bus before starting Dispatch.
A shared Envoy listener creates it.
If NATS confirms the stream is missing, Dispatch exits before serving.
If NATS is unreachable or the stream read fails, Dispatch starts and checks again in the background.
The service's health check reads `/healthz`, which answers `503` while Postgres does not answer, and, until the NATS server has once confirmed the outbox's inbox, while a subscription to it is sent and unanswered or was refused, so `docker compose ps` shows Dispatch unhealthy then.
Docker restarts a container only when it exits, never for a failed health check, and no service here waits on Dispatch's health; the auto-deployer reads `/healthz` itself and stops a release that fails it ([Auto-deployer](#auto-deployer)).

`DISPATCH_MACHINE_ID` is optional: the machine id of Dispatch's NATS grant, which Dispatch reads as `ENVOY_MACHINE_ID`.
The outbox's NATS connection takes its replies under the inbox that it keys, and the outbox sends a lane's events in fast batches where the stream allows them (`allow_batched`), which the listener does not turn on.
Missing or empty, the outbox takes its replies under `_INBOX.` and sends one publish at a time.
It is a line of its own beside the listener's `ENVOY_MACHINE_ID` in the same `compose/.env`, so the listener's id does not set it before the hub's grant holds the inbox.
Grant the row on the NATS hub before you set `DISPATCH_MACHINE_ID`: without it a new Dispatch fails the health check, and the auto-deployer stops it and restores the previous image, unless the failed image changed the applied migrations.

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
the listener's send route. A message to a session that no store of the listener knows still goes
where Dispatch has NATS, unless it is `connected_only`, since Dispatch publishes it on the
session's subject itself (`QueueForUnknownSession`).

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

- Dispatch reads the file at each connect and at each login that it renews.
  It uses a token for another login only while that has more than 10 minutes left, so the writer replaces the token more than 10 minutes before it expires.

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

## A hub with an auth service

The NATS server in `compose/single-node.compose.yml` has no auth service, and it listens on this machine alone.
A hub for clients on other machines lets each of them in through an auth service, which reads the client's token.
On GKE the components [`gcp:ClusteredNatsHub`](../infra/README.md#gcpclusterednatshub) and [`gcp:EnvoyLogin`](../infra/README.md#deploy-the-login) write all settings of this section.
Without them, write the hub's file and the programs' environments yourself.

The auth service runs in one of two ways, inside Cipher or as the program `envoy-login`.
[Two ways to run the auth service](../infra/docs/nats-hub.md#two-ways-to-run-the-auth-service) says what each one is for, and how a hub changes from one to the other.
[The broker's guide](../../../docs/site/src/content/docs/broker/operate.md) describes each setting.
In the blocks below each `<…>` is a value of your own.

### The keys and the hub's file

Both ways take the same three keys and the same file.
[`nk`](https://github.com/nats-io/nkeys) makes a key and prints its seed, then its public key:

```sh
nk -gen user -pubout
nk -gen account -pubout
nk -gen curve -pubout
```

Put each seed into a file that the program which answers can read, and nobody else.
The hub's file holds the public keys alone:

```text
server_name: "<name of this server>"
listen: "0.0.0.0:4222"
jetstream {
  store_dir: "<directory>"
}
authorization {
  users: [
    {"nkey": "<U…, the user's public key>", "permissions": {"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}}
  ]
  auth_callout {
    issuer: "<A…, the account's public key>"
    auth_users: ["<U…, the user's public key>"]
    xkey: "<X…, the curve key's public key>"
  }
  timeout: 2
}
ping_interval: "20s"
ping_max: 2
```

Port 4222 has no TLS here, and clients send their tokens over it.
So let clients reach it over a private network alone, or add a `tls` block.

### Cipher answers the sign-ins

Add these settings to Cipher's own:

```text
BROKER_NATS_URLS=nats://<the hub's address>:4222
BROKER_NATS_SEED_FILE=<file with the user's seed>
BROKER_NATS_ISSUER_SEED_FILE=<file with the account's seed>
BROKER_NATS_XKEY_SEED_FILE=<file with the curve key's seed>
BROKER_NATS_LOGIN_DATABASE_URL=postgres://<user>:<password>@<host>:5432/<the login's database>
BROKER_K8S_OIDC_ISSUER=<issuer of the cluster whose accounts sign in>
BROKER_K8S_OIDC_AUDIENCE=<audience of a token for Cipher>
BROKER_NATS_K8S_AUDIENCE=<audience of a token for the hub>
BROKER_NATS_SERVICES=listener/<machine id>/*=system:serviceaccount:<namespace>:<the listener's account> connection-cut/-/*=system:serviceaccount:<namespace>:<Cipher's account>
BROKER_NATS_LEGION_PROJECTS=<KEY>
BROKER_NATS_LISTENER_MACHINE_IDS=<machine id>
BROKER_NATS_SERVER_NAMES=<name of this server>
NATS_SERVICE_TOKEN_FILE=<file with a token of Cipher's account for the hub>
```

The last two settings and the entry `connection-cut` go together.
With them Cipher cuts a connection once its right has ended.
Leave out all three, and a connection stays until its login ends, 15 minutes at most.

### `envoy-login` answers the sign-ins

Cipher then has no seed of the login and no address of the hub.
Add these settings to Cipher's own:

```text
BROKER_NATS_LOGIN_ACCOUNT=system:serviceaccount:<namespace>:<the program's account>
BROKER_NATS_LOGIN_URL=http://<the program's address>:13390
BROKER_NATS_LOGIN_TOKEN_FILE=<file with a token of Cipher's account for the program>
BROKER_NATS_LOGIN_PUBLIC_URL=https://<the program's address for an operator>
BROKER_NATS_LOGIN_DATABASE_URL=postgres://<user>:<password>@<host>:5432/<the login's database>
BROKER_K8S_OIDC_ISSUER=<issuer of the cluster whose accounts sign in>
BROKER_K8S_OIDC_AUDIENCE=<audience of a token for Cipher>
BROKER_EXCHANGE_K8S_AUDIENCE=<audience of a token that is traded at Cipher>
BROKER_EXCHANGE_JOB_ACCOUNTS=system:serviceaccount:<namespace>:<the program's account>=public=envoy-login-look
BROKER_NATS_K8S_AUDIENCE=<audience of a token for the hub>
BROKER_NATS_SERVICES=listener/<machine id>/*=system:serviceaccount:<namespace>:<the listener's account> connection-cut/-/*=system:serviceaccount:<namespace>:<the program's account>
BROKER_NATS_SERVER_NAMES=<name of this server>
```

Start Cipher first.
It makes the login's tables, and writes the id of that database into its log.
Then start `envoy-login`, a command of Envoy's image, with this environment:

```text
ENVOY_LOGIN_MODE=answer
ENVOY_LOGIN_LISTEN_ADDR=0.0.0.0:13390
ENVOY_LOGIN_METRICS_LISTEN_ADDR=0.0.0.0:13392
ENVOY_LOGIN_HUB_KEYS=user=<U…>,issuer=<A…>,xkey=<X…>
ENVOY_LOGIN_DATABASE_ID=<id from Cipher's log>
ENVOY_LOGIN_CIPHER_URL=http://<Cipher's address>:<port>
ENVOY_LOGIN_CIPHER_PUBLIC_URL=<Cipher's BROKER_PUBLIC_URL, letter for letter>
ENVOY_LOGIN_CIPHER_ACCOUNTS=system:serviceaccount:<namespace>:<Cipher's account>
ENVOY_LOGIN_CIPHER_TOKEN_FILE=<file with a token of the program's account for Cipher>
ENVOY_LOGIN_EXCHANGE_TOKEN_FILE=<file with a token of the program's account that is traded at Cipher>
BROKER_NATS_URLS=nats://<the hub's address>:4222
BROKER_NATS_SEED_FILE=<file with the user's seed>
BROKER_NATS_ISSUER_SEED_FILE=<file with the account's seed>
BROKER_NATS_XKEY_SEED_FILE=<file with the curve key's seed>
BROKER_NATS_LOGIN_DATABASE_URL=postgres://<user>:<password>@<host>:5432/<the login's database>
BROKER_K8S_OIDC_ISSUER=<as at Cipher>
BROKER_K8S_OIDC_AUDIENCE=<audience of a token for the program>
BROKER_NATS_K8S_AUDIENCE=<as at Cipher>
BROKER_NATS_SERVICES=<as at Cipher>
BROKER_NATS_LEGION_PROJECTS=<KEY>
BROKER_NATS_LISTENER_MACHINE_IDS=<machine id>
BROKER_NATS_SERVER_NAMES=<as at Cipher>
NATS_SERVICE_TOKEN_FILE=<file with a token of the program's account for the hub>
```

The program reads each token's file anew, so whatever writes the files replaces a token before it expires.
Port 13390 is for Cipher and for an operator, and port 13392 for the health checks `/livez` and `/readyz` and for `/metrics`.
Neither has TLS, so let nobody else reach them.
If `BROKER_NATS_SERVICES` also has a `dispatch` entry, give the program Cipher's file of program records in `BROKER_NATS_PROGRAM_RECORDS_FILE`.
Without a cut, leave `BROKER_NATS_SERVER_NAMES` and the entry `connection-cut` out at both, and give the program `ENVOY_LOGIN_WITHOUT_CUT=true`.

**Without Cipher,** a sign-in service of your own answers about the sessions' tokens:

1. Run `envoy-login migrate` with `BROKER_NATS_LOGIN_DATABASE_URL`.
   It makes the tables and prints the database's id.
2. Start the program with the environment above and these changes:
   - `ENVOY_LOGIN_WITHOUT_CIPHER=true` is added.
   - `ENVOY_LOGIN_CIPHER_URL` and `ENVOY_LOGIN_CIPHER_TOKEN_FILE` name the sign-in service and the token for it.
   - `ENVOY_LOGIN_CIPHER_PUBLIC_URL`, `ENVOY_LOGIN_CIPHER_ACCOUNTS` and `ENVOY_LOGIN_EXCHANGE_TOKEN_FILE` are left out.
   - `ENVOY_LOGIN_DATABASE_ID` is the id of step 1.

## Sync to a remote host

```bash
./packages/envoy/deploy/scripts/sync-host.sh user@hostname
```

This ships only `deploy/`; the remote runs a pinned image and does not build
the listener or Dispatch image locally. `compose/single-node.compose.yml` is not
for such a host: its `buckets` image builds from the whole checkout.
