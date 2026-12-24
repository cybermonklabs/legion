# Deploy

Compose definitions run the on-prem Envoy listener, the Dispatch server against an external
database, and a single-node Envoy with its own NATS. All services use host networking. The
listener serves `127.0.0.1:9020` for local session registration and webhook ingress; Dispatch
serves `127.0.0.1:8766` by default for the SPA, Google sign-in through a Cognito sign-in pool or
with Google directly, and the native Dispatch API.

**Every Dispatch send needs Dispatch's identity and a listener that names it.** Dispatch sends
every direct message, a message or mention to a `session:` or a `role:` route and a broadcast
alike, under the source `dispatch`, which the listener takes only from Dispatch's own verified
identity (`ENVOY_DISPATCH_PRINCIPAL` on the listener). Off Google Cloud, set
`ENVOY_ACCOUNT_TOKEN_FILE` to its service-account token for the listener's audience; on Google
Cloud, set `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` to the listener's `ENVOY_OIDC_GOOGLE_AUDIENCE`. Without
either, or with a listener that names no `ENVOY_DISPATCH_PRINCIPAL`, Dispatch sends no direct
message through the listener's send route: every send is refused, and its attempt records why. A
message to a session that no store of the listener knows still goes, since Dispatch publishes it
on the session's subject itself (`queueForUnknownSession`). See
[Dispatch's identity at the Envoy listener](#dispatchs-identity-at-the-envoy-listener).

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

`compose/single-node.env.example` is the template for `single-node.compose.yml`;
the site's Envoy page ("Running Envoy on one machine") uses it.

For browser access over the tailnet, bind Dispatch to the host's Tailscale
IPv4 address and allow the plain-HTTP session cookie. The tailnet link is
already encrypted; nothing else on the host can reach that address:

```
DISPATCH_LISTEN_HOST=100.x.y.z        # tailscale ip -4
DISPATCH_SERVER_URL=http://example-host-devbox:8766 # the exact browser URL and sign-in callback origin
DISPATCH_INSECURE_COOKIE=1            # cookies over the http:// tailnet URL
```

The canonical address, `DISPATCH_SERVER_URL`, is a sign-in callback origin:
the server builds `<DISPATCH_SERVER_URL>/auth/callback` from `DISPATCH_SERVER_URL` in `compose/.env`, and Dispatch's client at the sign-in issuer — the sign-in pool's app client, or the Google web client — must list exactly that URL, and the callback of each served address ([A second address](#a-second-address)).
On Sami's devbox the canonical address is `http://example-host-devbox:8766` (recorded as `DISPATCH_PUBLIC_ORIGIN` in `compose/.env`).
A deploy whose `/auth/start` redirect stops matching it breaks sign-in for everyone, so the auto-deployer checks the redirect after every deploy and rolls back on a mismatch.

Never bind `0.0.0.0`: that exposes the sign-in endpoints and session cookies on
every interface.

## A second address

Dispatch serves a list of addresses.
`DISPATCH_SERVER_URL` is the canonical address, and `DISPATCH_SERVED_ORIGINS` lists the others.
A request whose `Host` names a served address is answered as that address, and a request whose `Host` names none of them is answered as the canonical address.
A deployment that moves from its tailnet address to a load balancer's address serves both addresses for a while, and then the load balancer's address alone.
`compose/dispatch.compose.yml` passes the container only the variables it names, and it names neither list and no `DISPATCH_TRUSTED_PROXY_RANGES`.
Add `DISPATCH_SERVED_ORIGINS`, `DISPATCH_FORMER_ORIGINS` and `DISPATCH_TRUSTED_PROXY_RANGES` to the `dispatch` service's `environment` before you set them in `compose/.env`.

1. Serve both addresses.
   Set `DISPATCH_SERVER_URL` to the load balancer's address, and `DISPATCH_SERVED_ORIGINS` to the tailnet address, so the tailnet address stays served:

   ```
   DISPATCH_SERVER_URL=https://a.example.test
   DISPATCH_SERVED_ORIGINS=http://example-host-devbox:8766
   ```

   List the callback of each address, `https://a.example.test/auth/callback` and `http://example-host-devbox:8766/auth/callback`, in Dispatch's client at the sign-in issuer before you deploy.
   Write each entry as a browser writes an origin, with no path, and give each address a host name of its own: Dispatch refuses to start otherwise.
   `DISPATCH_INSECURE_COOKIE` is one setting for every address, so with it set the cookie at an `https` address is not `Secure` either.
   Behind an internal Application Load Balancer, set `DISPATCH_TRUSTED_PROXY_RANGES` to its proxy-only subnet, so that Dispatch reads the client address the balancer appends.
   Dispatch keeps an idle client connection open for 650 seconds, above the 600 seconds an internal Application Load Balancer keeps an idle connection to a backend.

   `envoy-dispatch` closes its listener when its SIGTERM arrives, and then has 30 seconds to answer the requests in flight and stop (`stopGrace` in `cmd/dispatch/shutdown.go`).
   The `stop_grace_period` of `compose/dispatch.compose.yml` gives it those 30 seconds.
   That file sets no wait before the signal, so a connection that the load balancer opens after the signal is refused.
   Under `envoy-infra`'s `gcp:Dispatch`, two inputs set the drain of the app pod: `preStopSeconds`, a wait before the signal, 5 seconds by default, and `terminationGracePeriodSeconds`, the pod's grace period, 35 seconds by default (`infra/README.md`, "gcp:Dispatch").

2. Read the access log.
   Each `dispatch: request` line in the [access log](https://cybermonklabs.github.io/legion/dispatch/server/access-log/) names the `Host` the request was sent to in its `host` field, so the lines show which callers still use the tailnet address.

3. Serve the load balancer's address alone.
   When no caller that matters uses the tailnet address, move it from `DISPATCH_SERVED_ORIGINS` to `DISPATCH_FORMER_ORIGINS`:

   ```
   DISPATCH_SERVER_URL=https://a.example.test
   DISPATCH_FORMER_ORIGINS=http://example-host-devbox:8766
   ```

   A link written at a former address is still a reference, so it keeps its target.
   A request at a former address is not served: `/auth/start` and `/auth/callback` answer `404`, a write that carries a session cookie answers `403`, and a proof that names the address is refused.

## Layout

- `compose/listener.compose.yml` — host-network listener container, on a shared NATS whose
  key-value buckets the deployment's operator makes (Listener configuration, below).
- `compose/single-node.compose.yml` — Envoy on one machine: a JetStream NATS of its own, configured
  by `compose/single-node.nats.conf` with a file store that holds the topology table's byte limits,
  a one-shot `topology` service that applies the table to it at one copy, the key-value buckets the
  listener copies among its stores (`envoy-infra topology apply --no-credential`, built from this
  checkout by `compose/buckets.Dockerfile`), and the listener, all on loopback, for sessions that
  need to reach only each other. The site's Envoy page ("Running Envoy on one machine") walks
  through it.
- `compose/dispatch.compose.yml` — the production Dispatch server against an external database
  (`DATABASE_URL`).
- `compose/dispatch.acceptance.compose.yml` — isolated Postgres and Dispatch services for a
  deployed-image acceptance run, building the image itself from the `dispatchd-test` stage of
  `docker/Dockerfile` (the server with `-tags testhooks`, under the local name
  `legion-dispatchd-test`); it is separate so production Compose commands need no
  acceptance-only harness variables, and the acceptance recipe none of production's.
- `scripts/up-listener.sh` — starts the listener with `docker compose`.
- `scripts/up-dispatch.sh` — starts Dispatch with `docker compose`.
- `scripts/sync-host.sh` — rsyncs `deploy/` to a remote host.
- `scripts/install-docker-debian.sh` — Docker install helper for fresh hosts.
- `scripts/read-secret.sh` — reads a secret from local SOPS-encrypted state.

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

## Webhook intake receiver

The separate image `ghcr.io/<repository>/envoy-intake-receiver` runs `envoy-intake-receiver`.
It has no listener, Dispatch server, GitHub client or admin API.
Its Dockerfile is `packages/envoy/docker/intake-receiver.Dockerfile`, with the repository root as context.
The listener's existing webhook configuration is unchanged until its ingress is moved.

The receiver's complete settings are listed in `packages/envoy/cmd/intake-receiver/README.md`.
Supply `ENVOY_GITHUB_WEBHOOK_SECRET` and `ENVOY_SLACK_SIGNING_SECRET`, or their authoritative `_FILE` forms, and `NATS_URLS`.
Use one NATS credential: `NATS_NKEY_SEED` (or `NATS_NKEY_SEED_FILE`), `NATS_SERVICE_TOKEN_FILE`, or `NATS_SERVICE_GOOGLE_AUDIENCE`.
The auth callout entry is `intake-receiver/-/*=<service account>`, answered with `natsgrant.IntakeReceiver()`.
No GitHub App credential, CI store credential or other program's setting belongs in this container; startup refuses them by name.
`ENVOY_INTAKE_LISTEN` defaults to the Cloud Run `PORT`, or `:8080` when `PORT` is absent. `ENVOY_INTAKE_METRICS_LISTEN` defaults to `:9090`, and `ENVOY_INTAKE_BODY_BUDGET` to `67108864` bytes.
Listen ports must be 1 to 65535; the memory budget must be a positive decimal integer.

Provision `ENVOY_INTAKE_DELIVERIES`, `envoy_intake_bodies` and the `envoy-intake-github` and `envoy-intake-slack` durables before starting it.
Production uses `envoy-infra topology apply`, which reads the canonical intake rows in `topology.Intake`. For proof and load-harness clusters, run the provisioning driver from `packages/envoy` with a separate provisioning credential:
`go run ./internal/intake/stores/testdata/provision -url nats://127.0.0.1:4222 -creds provision.seed -copies 3`.
Startup reads and checks their configuration, logs differences at ERROR and counts them, and refuses missing stores or durables.
It never creates or updates topology.
POST requests to `/webhook/github` and `/webhook/slack` return 2xx only after storage acknowledges them.
Requests are bounded by 7 seconds/25 MiB for GitHub and 2 seconds/1 MiB for Slack.
No-room refusals return 503 with `Retry-After: 1`; full, failed or timed-out storage returns 503 too.
Signed Slack bodies that are malformed JSON or not top-level objects return 400 `bad_request` and store nothing.
All other signed Slack objects except `url_verification` are stored, including `app_rate_limited`.
Only an exact-case nonempty string `event_id` supplies an ID.
Otherwise `SenderID` stays empty and the receipt token is `body` plus the first 28 lowercase-hex characters of sha256 of the complete raw body.
Supplied IDs keep their existing 32-byte hex tokens and serialized receipts.
Both token forms remain 32 bytes, with unchanged storage limits.
Refusal logs use the body token in `sender_id` for missing-ID objects and signed invalid JSON, never the raw body.
Before the receiver rollout starts or any receiver emits body-token receipts, every processor instance eligible to consume intake receipts must support this identity grammar and be ready.
Remove incompatible processor instances from the eligible consumers first; starting both rollouts together or comparing image source age does not establish compatibility.

Configure Cloud Run's startup probe to use HTTP/1.1 `GET /readyz` on the public port. Liveness (`GET /healthz`) stays up while the receiver waits for its first NATS connection.
Scrape `/metrics` only on the separate observation port, which also serves both probes.
The receiver logs JSON lines `intake refused`, `intake stored`, `intake receiver started`, `intake receiver stopped`, and a heartbeat every five seconds.
Its README gives each log field and the delivery, refusal, answer-time and store-difference metrics.
On the first stop signal readiness becomes 503 and HTTP shutdown begins without a delay. HTTP and NATS drain within a total of eight seconds.
The Slack app manifest is `packages/envoy/internal/intake/receiver/legion-app-manifest.yaml`; its steps point Slack at the listener, because a delivery the receiver stores reaches no session until the intake processor runs.

## Auto-deployer

`scripts/autodeploy.sh` polls `main`, selects the newest published Dispatch
image among its last 30 commits, creates a `pg_dump`, then pulls and starts
only the `dispatch` service. It retains the ten newest pre-deploy dumps. Its
defaults target the devbox; set `REPO`, `COMPOSE_PROJECT`, or `BACKUPS` to run
against another checkout, Compose project, or dump directory.
It skips a deployment when fetching fails or origin's `main` bookmark is missing or conflicted.

It needs, on the host it runs on, a running Docker daemon, Docker with the Compose plugin (`docker
compose version` must succeed), and `python3`, as does `scripts/up-dispatch.sh`. The tests need the
same daemon and an anonymous pull from `ghcr.io/cybermonklabs/legion/ci`, where they take Compose
2.12.2 from the repository's digest-pinned copy. `deploy/scripts/autodeploy_test.sh` runs one group
of its cases per run, `autodeploy_test.sh <group>`, and `--groups` lists the groups; each group runs
from a fresh fixture, as CI runs each in a process of its own (bazel/sh/harness.sh). Every group runs, from
`packages/envoy`, with `bash -c 'gs=$(bash deploy/scripts/autodeploy_test.sh --groups) || exit 1; for g in $gs; do bash deploy/scripts/autodeploy_test.sh "$g" || exit 1; done'`,
which runs the loop under bash whatever shell reads it, and exits 1 at the first group that fails
or when `--groups` fails.
`autodeploy_test.sh` runs its Compose reads on the Compose plugin straight, with `DOCKER_HOST` on a
socket nothing listens on, while the scripts themselves call `docker compose`. It takes the first
`docker-compose` in the docker CLI's default plugin directories (its config directory's
`cli-plugins`, then the four system directories), which must answer the version `docker compose`
answers, or the fixture fails by name. Both scripts read `compose/.env` only through
Compose's own resolution, and only through `docker compose config --format json`, so a setting
counts as Compose gives it to the container, quotes, `${...}` and an `export` prefix included; they
run on Compose 2.12.2, the oldest release their tests run (`autodeploy_test.sh` and
`up-dispatch_test.sh` take that release's binary by digest out of this repository's copy of the
`docker:20.10.20-cli` image, a row of `.github/ci-images.yaml`), and later ones, where
`config --environment`, which they do not use, needs 2.28. A configuration Compose refuses is
refused with no text of Compose's, which can quote a setting's value: the log names a required
variable missing a value, or else gives Compose's exit status and the `docker compose config`
command that shows its message. A failed read of the deployed tag is refused by name, never taken
for an env file that names no tag. Every line the deployer logs, those refusals included, is on
its standard output. Its Compose reads give up after 60 s, by name; `scripts/up-dispatch.sh` is run
by a person at a terminal, nothing unattended calls it, and its Compose calls have no time limit.

`compose/.env` owns `ENVOY_IMAGE_TAG` for the deployer: it writes the tag it deployed there and reads
the deployed tag back from it, so an `ENVOY_IMAGE_TAG` in the deployer's own environment (the
`export` of the "Image" steps above, say) is ignored by design. It writes `compose/.env` (the tag, and
its schema record `ENVOY_IMAGE_SCHEMA`) through a staging file beside it, `compose/.env.stage.XXXXXX`
(mode 0600), renamed over it; the deployer removes that file when it exits, and a deployer killed
by SIGKILL, which it cannot see, leaves it, under a name git ignores. The deployer sweeps such files
only when it starts, and only those more than a minute old, so a start sooner than that leaves one
for a later start. A `compose/.env` that is a symlink is replaced, at the deployer's first write, by
a regular file with the mode of the link's target; edits after that go to `compose/.env` itself,
since the link's old target no longer reaches Compose.

Two releases of Dispatch never serve the database together in this compose deployment:
`docker compose up -d --no-deps dispatch` stops and removes the old container before it starts the
new one, which boots and migrates. That order is this deployer's own, not a rule every deployment
keeps: a deployment that rolls Dispatch instead, running two processes against one database while
it rolls, is supported under the preconditions the server's own guidance names — the same keys
in every process (`DISPATCH_SIGNING_KEY`, or one shared data directory), which the server checks
itself (a process whose keys a live process does not share refuses to start), and every
migration written to leave the release before it able to read and write the schema
([Running more than one process](../../../docs/site/src/content/docs/dispatch/server/processes.md) and the [Dispatch store README](../internal/dispatch/store/README.md)). What
no deployment does is start an image older than its database's schema: migrations `0113` and
`0117` are each deployed with no earlier release running, and none is started over either again.

Run it continuously in its supervised host service, or use one pass for a
smoke check:

```bash
cd packages/envoy/deploy
scripts/autodeploy.sh --once
```
The health check waits, up to 90 seconds, for `/healthz` to answer `200` with
NATS connected: `"nats": false` fails it, and `"nats": null` (NATS turned off)
passes. Dispatch serves while NATS is down or refuses its credential, so a
`200` alone would keep an image whose NATS connection fails; such an image is
rolled back instead, as it was when Dispatch exited at boot without NATS. A
NATS outage fails the check for the previous image too, so its rollback then
reports that it did not become healthy. After health succeeds, the deployer
reads `DISPATCH_SERVER_URL` from `compose/.env` and checks that `/auth/start`
emits exactly `$DISPATCH_SERVER_URL/auth/callback`. It persists the new
`ENVOY_IMAGE_TAG` only after both checks. A pull that fails changes nothing; the previous image
keeps serving. A deploy that fails after the new image started restores the
previous tag and restarts only `dispatch`, unless the failed image changed the
set of migrations the database has applied. Before each deploy the deployer
reads every version in `schema_migrations` and records, as
`ENVOY_IMAGE_SCHEMA=<tag>:<max>-<count>-<digest>` in `compose/.env`, the set the
deployed tag runs against: the highest version applied, how many are applied,
and the SHA-256 of the versions, ascending, one per line. It is the set and not
`max(version)` alone because a migration whose version is below one already
applied, a numbered migration merged after a timestamped one deployed, leaves
the max where it was. The deployer keeps that record until the tag changes, so a
retry of a failed image compares against the set the previous tag runs against,
not the one the failed attempt left. When a deploy fails, it first stops the
failed image and confirms that no `dispatch` container still runs. Then it reads
the versions again, waiting on the advisory lock Dispatch's migration runner
holds, so a migration the failed image left in flight ends before the read. If
the stop or the read fails, or the value differs from the record, it starts
nothing, logs `refusing to roll back to <previous>` with both values, each as
`<max> (<count> applied)`, and exits 1. Recovery is then forward: deploy an image
that fixes the failure, or start the failed one by hand once its failure is
understood. Never start the previous tag against the newer schema.

A record the deployer before this one wrote is `<tag>:<version>`, a bare
`max(version)`. While the tag that wrote it is still deployed it is compared the
old way, refusing the rollback once the max has moved past it, so a retry in
flight across the upgrade keeps the safety it started with; it sees an
out-of-order migration only through the max. The first deploy under a new tag
records the set.

The deployer's database clients (`pg_dump` for the backup, `psql` for the schema
version) run in the `pg_dump` image under `docker run --init`, so the bound
`timeout` puts on the schema read also ends a hung connection. Each gets
`DATABASE_URL` with its password removed as its argument, and the password as
`PGPASSWORD`; docker reads both from the deployer's environment by name. So no
process's arguments carry the password, the containers' included, which are host
processes too. `psql`'s stderr is dropped, since its diagnostics can quote the
connection, and a failed read is reported by its exit status alone.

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
deployment's operator makes them, by the route of the hub's kind
([`../infra/README.md`](../infra/README.md#a-missing-bucket-on-each-hub-kind)): `envoy-infra
topology apply` on a hub that runs no hold, `envoy-infra buckets create` inside a buckets-create
hold on one that does. A start that finds one missing
waits, every route answering 503 and `/healthz` 503 `waiting` (its health check fails), and logs
the ERROR `listener KV bucket is missing` until the bucket exists, but for `envoy_known_sessions`:
a listener starts and serves without it, `/healthz` 200 `degraded` naming it (its `topology`
report lists `KV_envoy_known_sessions` as `missing`, and
`envoy_topology_store_missing{store="KV_envoy_known_sessions"}` reads 1 until a read finds it),
and logs it once at WARN. `compose/single-node.compose.yml` applies the topology table itself,
as its `topology` one-shot (`envoy-infra topology apply --no-credential`), since its NATS is its
own.

The base Compose files do not pass `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION` or
`ENVOY_PROXY_PORT` to the container. Setting either value only in `.env` does not enable it.
To enable old-daemon compatibility, add a `compose/listener.compat.yml` override:

```yaml
services:
  listener:
    environment:
      ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION: "1"
```

From `packages/envoy/deploy`, run Compose with the base file first and the override second.
Use the same image tag and other settings as for the base deployment.

```bash
docker compose --env-file compose/.env -f compose/listener.compose.yml \
  -f compose/listener.compat.yml up -d listener
```

To restore the default refusal, run the same command without the override.
To enable the PROXY port, add `ENVOY_PROXY_PORT` to the `listener` service's environment in an override.
Restrict access to that port to trusted proxies before starting the listener.

### CI listener rollout

Deploy Dispatch before this listener release.
Keep the claim-ID fence enabled throughout the rollout.

1. Merge a separate record-writer PR from `main`.
   Every record writer must preserve `Check.AppID`, `Check.MergeWindow`, `SettlementClaim.ID` and `State.SettledHash`.
   Every write of the same `CheckRunID` must preserve the stored mark.
   Dispatch must never first mark a run.
   Ordinary CI changes must clear verified provenance.

2. Merge `main` forward into the listener PR after the record-writer PR merges.

3. Deploy Dispatch with that change.
   The architect accepts the listener PR only after Dispatch's `/healthz` reports a commit that includes the record-writer PR's merge.
   Only then may this listener deploy.

With an older Dispatch that drops claim IDs, this listener settles no head with `ENVOY_CI_VERIFY=on`.
Before a Dispatch rollback below the record-writer release, roll the listener back first.
A first-release replica can still hold a claim during a rolling listener update.
After a newer replica writes a marked run, that holder can wait up to `verifyClaimWindow` (4 minutes).

### Listener settings

| Var | Required | Notes |
| --- | --- | --- |
| `ENVOY_MACHINE_ID` | yes | Logical machine name used in published metadata, and the name of the listener's durable consumer (`listener-<machine id>`). A space in the id is a hyphen in that name, and a tab, carriage return, line feed, form feed, `.`, `*`, `>`, `/` or `\` is `%` and two hex digits. The listener refuses to start with an id that holds `%`, since that id can name another machine's durable, and with an id whose durable name is over NATS's 255-byte limit. In the fresh naming mode (`ENVOY_CONSUMER_NAMES=fresh`) the durable is `listener-<machine id>~` and 22 characters, so the start refuses an id whose fresh name is over that limit, a plain id over 223 bytes, naming the mode. |
| `NATS_URLS` | yes | Comma-separated NATS URLs. A URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`; otherwise the start refuses the list, naming the URL by its position. |
| `ENVOY_ALLOW_REMOTE_NATS` | yes, for a shared NATS | Set to `1` to reach a NATS that is not this host's own. The listener owns the `ENVOY_NOTIFICATIONS` stream, so every start reconciles it; without this the start refuses a non-loopback `NATS_URLS`, naming the URL by its position (`NATS server URL 1 of 2 names another machine`). `compose/listener.compose.yml` sets it. |
| `NATS_NKEY_SEED_FILE` | no | A file holding the NATS nkey user seed this process connects as (trimmed); wins over `NATS_NKEY_SEED`. A set but empty, missing, unreadable, blank or non-user-seed value refuses startup naming the variable; a file that could not be read is named by the variable and the system's reason, never its path, and one that was read by its path too. Neither set connects without a credential. A NATS server that refuses the seed's user at start, as a hub does until its servers reload a new nkey, or whose grant refuses the `ENVOY_NOTIFICATIONS` stream's reconcile, is waited out for up to 180 seconds from the start's first try (each wait doubling from 1 to 10 seconds), at the main connect and at the role lane's and the session consumers' connects that follow it, while `/healthz` answers `503` naming the refusal and `/livez` `204`, until that connect gets in. A try in progress at 180 seconds may still succeed, and none begins after it on a refusal; when the last try begun by then is refused, the listener exits `1`, its last line naming the user's public key and the last refusal. A dial that fails for another reason still gets ten tries a second apart, however near the 180 seconds it starts. A reconcile that fails for another reason, or a step after a connect that got in, ends the start at once, and its last line names the step, and the user only when a server refused it. An edge listener (`ENVOY_EDGE_PROJECTS`) only reads the stream: it waits out a refused user, and a grant that refuses that read, the same way, and a stream the server does not hold, a read that times out or any other failure of the read ends its start at once. |
| `NATS_NKEY_SEED` | no | The NATS nkey user seed itself, when `NATS_NKEY_SEED_FILE` is unset. |
| `ENVOY_NATS_SOCKS5_PROXY` | no | A SOCKS5 proxy, as `host:port`, every NATS connection goes through (reconnects included), each server's host name handed to it unresolved. A value that is not `host:port`, or that holds an nkey seed, refuses startup naming the variable, without printing the value; a set proxy also needs `ENVOY_ALLOW_REMOTE_NATS=1`. Unset dials NATS directly. |
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
| `ENVOY_NATS_REPLICAS` | no | The deployment's replica count, a whole number from 1 to 5; defaults to `1`. The listener creates the `ENVOY_NOTIFICATIONS` stream with this many copies, and raises the stream and each key-value bucket it opens when it finds fewer, at start and every 30 seconds after (WARN `envoy nats keeper restored the stream` or `envoy nats keeper raised a bucket`); `envoy-infra buckets` creates the buckets a listener copies with the same count. More than 1 needs a clustered NATS: a single server refuses it, and the start exits naming `ENVOY_NATS_REPLICAS=<n>`; a refused bucket raise also names the bucket (`raise KV_envoy_interests: ENVOY_NATS_REPLICAS=3: context deadline exceeded`, after 10 s when the grant lacks `$JS.API.STREAM.UPDATE.KV_<bucket>`). Any other value refuses startup naming the variable. Set the same value for every Envoy program of the deployment, every listener and Dispatch included: JetStream's stream update has no compare-and-swap, so a start with a lower or unset value can put the old copies back until the next 30-second pass. Lowering is `nats stream edit <stream> --replicas=<n>` after every program's value is lowered, or the next pass raises it back. |
| `ENVOY_STREAM_MAX_BYTES` | no | The `ENVOY_NOTIFICATIONS` stream's byte limit, a positive whole number of bytes. A full stream refuses every new publish and keeps every message it holds: under limits retention a message leaves only by age, after 72 hours; under interest retention (`ENVOY_NOTIFICATIONS_RETENTION`) a GitHub CI copy, `notifications.github.*.*.ci.>`, also leaves once every consumer whose filter covers it has acknowledged it. The sender gets an error it can retry, `stream ENVOY_NOTIFICATIONS is full: nats: maximum bytes exceeded`: a GitHub webhook is answered 503 and logged `github publish failed`, and Dispatch's redelivery sweep has GitHub send it again, on a doubling backoff, until GitHub records an OK attempt for it, 72 hours have passed since the first failed attempt the sweep saw, or GitHub answers 404 ([Webhook redelivery](../../../docs/site/src/content/docs/dispatch/server/webhook-redelivery.md) gives the schedule); Dispatch's outbox retries its event; `/v1/messages/send` and `/v1/messages/publish` answer `503` with `Retry-After: 1` and the body `envoy: the message bus refused the message because its stream is full: stream ENVOY_NOTIFICATIONS is full: …`, recorded with the outcome `stream_full` (not `bus_unavailable`, since the bus answered). nats-server v2.15.1 keeps no id of a message the full stream refused, so a retry under that id is refused the same way while the stream is full and stored once it has room, with no operator step. Size the limit above what the stream takes in 72 hours at its busiest, with headroom, and leave the NATS server's `max_file_store` room for it. Unset creates the stream with no limit and keeps a deployed one; set, the listener raises a smaller limit, or none, to it at start and every 30 seconds and never lowers a deployed one, so a raise of a full stream (`nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>`) stands. Any other value refuses startup naming the variable, and a limit the NATS server cannot reserve stops the start naming `ENVOY_STREAM_MAX_BYTES=<n>`. Set the same value for every Envoy program of the deployment, every listener and Dispatch included: programs with different limits do not fight, and the largest stands. Lowering or removing one is `nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>` (`-1` for none) after every program's value is lowered or removed. |
| `ENVOY_NOTIFICATIONS_RETENTION` | no | `limits` (the default) leaves the deployed retention unchanged; `interest` also switches the stream to interest retention, once the retention durable exists. Any other value refuses startup naming the variable. The session listener, the one whose NATS user holds the session consumers' calls (not the listener beside Dispatch, an edge's or a host's), creates its build's retention durable whatever this setting, as it creates `clickhouse-notifications`, and so does a listener that owns the stream but could not read that grant at start: `keep-to-max-age-g<stream generation>` (for example `keep-to-max-age-g6`), a durable nothing reads, over every subject the stream carries except `notifications.github.*.*.ci` and `notifications.github.*.*.ci.>`, so under interest retention every other message stays its 72 hours. It takes the durable on right after its start, creates it before it raises an interest stream of a lower generation, and from then on reads it before each reconnect's or keeper pass's write of the stream and creates it again when it is missing; it never changes it: a build with other filters has a new stream generation and so a new name, and a durable of this name with other settings is left as it is with one ERROR and blocks the switch. When it takes the durable on, it deletes each lower generation's retention durable whose filters all lie inside its own, and leaves one that keeps more, logged at WARN with its name. It switches the stream only when every subject the stream carries, GitHub's `ci` kind aside, lies inside a filter of its own durable or of a lower generation's that still exists; otherwise it leaves the retention as it is and logs one WARN naming the uncovered subjects. A listener that has not created this generation's durable leaves an interest stream that a lower generation stamped as it is, so no subject arrives before a durable covers it. A refusal of the durable by the listener's grant is logged and asked again after ten minutes. Under interest retention a GitHub CI copy is stored only while a consumer covers it, and a consumer that is deleted, reaped or taken over takes with it every CI copy only it still wanted; `clickhouse-notifications` covers `notifications.github.>`, so while nothing reads it every CI copy stays its 72 hours. Set `interest` only after every consumer of the stream runs a build that supports interest retention: an earlier build's count of the messages a session passed over asks for a one-copy consumer, which nats-server refuses on a three-copy interest stream. Set it in production only once the hub runs, pinned by digest, a nats-server build in which a consumer delete on an interest stream checks only the deleted consumer's messages, and a server start, a leader change and the switch to interest each read the stream once for all consumers, and the production-shaped load test passes at that build against limits retention: with consumers deleted, interest retention keeps limits retention's publish rate (`packages/envoy/scripts/interest-load.sh -servers <the build's cluster> -monitors <its monitoring URLs>`), a server restart and a leader change recover within production's grace, and the switch itself completes. The load test prints each server's git commit from its `/varz`: the git commit, not the version, identifies the build, since a fork's release can keep upstream's version string. On nats-server 2.15.4 interest retention walks the stream three ways. Each consumer delete checks every message from that consumer's ack floor to the stream's last message against every other consumer, under the stream's write lock, when that range is under 100,000 messages: on a three-server test cluster shaped like the hub (2,500,000 stored messages, 873 session consumers, a session consumer deleted every 3.1 seconds) that held publishes for up to 16 seconds per delete and cut 11.8 publishes a second to 8.2. Each server restart or leader change checks every stored message against every consumer: on a production-shaped rig, a restart of the stream's leader under interest retention was not healthy 30 minutes after a clean stop nor 28 minutes after a kill at 120 seconds, and one took 49 minutes, while the same restart under limits retention was healthy at 173 seconds. The switch to interest retention itself checks the stream against every consumer. To stop keeping a subject, remove it from every running build, set the stream's retention to limits, and only then delete the retention durables that keep it: under interest retention a deleted durable takes every message only it kept. To roll back, remove `interest` from every listener, then set the stream's retention to limits (nats-server allows that change), then roll back the binary; keep the durable. |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | no | How many messages one agent session may send through this listener in a minute, `/v1/messages/send` and `/v1/messages/publish` together: a whole number from 0 to 60000. Unset, blank or `0` sets no limit, and the routes answer as they do without the setting. The listener keeps one count for each sending session. The count starts at the burst and gains one message every 60 seconds divided by the rate, up to the burst. The counts are this process's own: each listener, and each replica of one, keeps its own, and a restart fills each count again. A message that finds its sender's count at 0 is answered `429` before the listener reads a session, finds a role's holder, reports a wake or stores it. `Retry-After` gives the whole seconds, rounded up and at least 1, until the count holds one message again. The JSON body holds `reason: "sender_rate_limited"`, `retry_after_seconds` (the same seconds), `messages_per_minute`, `burst` and an `error` that is this sentence with the values filled in: `Your sending is rate limited. This message was not sent. This listener lets one session send <rate> messages a minute and <burst> at once. You can send it again after <seconds> seconds.` Where a value in the sentence is 1, its noun is singular: `1 message a minute`, `after 1 second`. The request's log line has the outcome `sender_rate_limited` and the field `sender`, the session the limit counted. The sender is the session a secrets-broker token proves, else the request's `source_session`. A caller that presents a token and names another session in the body gets `403`. A caller that the listener admits on a bearer, or with no credential where `/v1` is open, names the sender itself in `source_session`. Such a caller can send under another session's id and spend that session's count, which then takes up to `burst × 60 ÷ rate` seconds to fill again. That caller can already send messages as that session. A message with another `source`, such as `dispatch` or `envoy`, is not counted, with a token or without one, and neither is a message with no sender, which is how the Legion daemon sends its notices. The agents' own Envoy tools send the source `agent` and give the agent no argument for it, so the limit counts each of their messages that has a sender. A caller that writes its own request can give another source, so the limit is not a security boundary. A counted message costs one when the listener stores it, may have stored it (any answer after an earlier forward of the same role send, or a `503` after the listener sent the message to the stream and no acknowledgement came: the write's did not arrive in time, or the connection's loss took it and no resend answered) or reports a wake for it. When the connection's loss takes a publish's acknowledgement, the bus sends the publish again under the same `Nats-Msg-Id` once the connection is back, within the request's budget, so the stream keeps one copy. A write under an expected sequence and a write with no `Nats-Msg-Id` are sent once and answer the loss. Under a held lock, or on the session consumers' client, whose callers all hold one, the caller sends the publish again itself once the connection is back; a send there that went to a connection the client had already replaced sent nothing, and is made at once on the current connection when it is up, or answers the loss, unsent, when it is down. `/v1/messages/send` and `/v1/messages/publish` answer that `503` with `code: "maybe_stored"` and `Retry-After: 1`. A retry under the same event-naming key answers the stored copy with `duplicate: true` and costs nothing if the first send landed; otherwise it stores the first copy and costs one. A role send's `504` costs one whether or not a forward went out, also when the window ended before the first forward. The listener does not tell a `504` that forwarded nothing from one whose forward the stream may hold. A refusal before any store or wake report, such as a `400`, `403`, `413` or a `503` before the listener sent anything (one while it waits for NATS to reconnect), costs nothing. A repeat the listener recognises costs nothing too: the stream's `duplicate` answer, a repeat of a role message kept for the role's next holder, and a repeat of a role forward the route made in the last 10 minutes. So does an echo, a role message from the session that holds the role. A `duplicate` that answers the listener's own second send, the bus's resend after the connection's loss took the first send's answer or a publish made again after an unanswered send was refused as still in process, costs one, since the first may have stored the message. A role send's echo, repeat or `403` costs nothing only while the send has made no forward, since an earlier forward may have stored the message. A repeat that finds the count at 0 is refused as a new message is. The clients show the sentence and do not send the message again by themselves, except the Legion stall notice, which waits the seconds and sends it again at most 3 times. The start log has one line: `listener sender limit: <rate> messages a minute, <burst> at once, for each agent session in this process`, or `listener sender limit: none`. Where the rate is 1, the line reads `1 message a minute`. Any other value refuses startup naming the variable and the value. |
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
| `ENVOY_NATS_REPLICAS` | no | The deployment's replica count, a whole number from 1 to 5; defaults to `1`. The listener creates the `ENVOY_NOTIFICATIONS` stream with this many copies, and raises the stream and each key-value bucket it opens when it finds fewer, at start and every 30 seconds after (WARN `envoy nats keeper restored the stream` or `envoy nats keeper raised a bucket`); `envoy-infra buckets` creates the buckets a listener copies with the same count. More than 1 needs a clustered NATS: a single server refuses it, and the start exits naming `ENVOY_NATS_REPLICAS=<n>`; a refused bucket raise also names the bucket (`raise KV_envoy_interests: ENVOY_NATS_REPLICAS=3: context deadline exceeded`, after 10 s when the grant lacks `$JS.API.STREAM.UPDATE.KV_<bucket>`). Any other value refuses startup naming the variable. Set the same value for every Envoy program of the deployment, every listener and Dispatch included: JetStream's stream update has no compare-and-swap, so a start with a lower or unset value can put the old copies back until the next 30-second pass. Lowering is `nats stream edit <stream> --replicas=<n>` after every program's value is lowered, or the next pass raises it back. |
| `ENVOY_STREAM_MAX_BYTES` | no | The `ENVOY_NOTIFICATIONS` stream's byte limit, a positive whole number of bytes. A full stream refuses every new publish and keeps every message it holds, which leaves only by age, after 72 hours. The sender gets an error it can retry, `stream ENVOY_NOTIFICATIONS is full: nats: maximum bytes exceeded`: a GitHub webhook is answered 503 and logged `github publish failed`, and Dispatch's redelivery sweep has GitHub send it again (five times, over about half an hour); Dispatch's outbox retries its event; `/v1/messages/send` and `/v1/messages/publish` answer `503` with `Retry-After: 1` and the body `envoy: the message bus refused the message because its stream is full: stream ENVOY_NOTIFICATIONS is full: …`, recorded with the outcome `stream_full` (not `bus_unavailable`, since the bus answered). nats-server v2.15.1 keeps no id of a message the full stream refused, so a retry under that id is refused the same way while the stream is full and stored once it has room, with no operator step. Size the limit above what the stream takes in 72 hours at its busiest, with headroom, and leave the NATS server's `max_file_store` room for it. Unset creates the stream with no limit and keeps a deployed one; set, the listener raises a smaller limit, or none, to it at start and every 30 seconds and never lowers a deployed one, so a raise of a full stream (`nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>`) stands. Any other value refuses startup naming the variable, and a limit the NATS server cannot reserve stops the start naming `ENVOY_STREAM_MAX_BYTES=<n>`. Set the same value for every Envoy program of the deployment, every listener and Dispatch included: programs with different limits do not fight, and the largest stands. Lowering or removing one is `nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>` (`-1` for none) after every program's value is lowered or removed. |
| `ENVOY_STREAMS_OPERATOR_MADE` | no | `1` where the hub's connections are admitted by the NATS auth service, which, once its broker's `BROKER_NATS_STREAMS_OPERATOR_MADE` is `true`, answers no client but the operator with a stream create or update: the listener's start then reads `ENVOY_NOTIFICATIONS` and each bucket it opens and makes, raises or reconciles none, runs no keeper, and leaves the session bucket's age as the operator set it. A missing stream stops the start, naming it and `envoy-infra streams update`, the operator's command that makes every stream at deploy time. `0` or unset makes and reconciles them as before; any other value refuses startup naming the variable. Set it for every Envoy program of a hub behind the auth service, before that broker setting is turned on. |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | no | How many messages one agent session may send through this listener in a minute, `/v1/messages/send` and `/v1/messages/publish` together: a whole number from 0 to 60000. Unset, blank or `0` sets no limit, and the routes answer as they do without the setting. The listener keeps one count for each sending session. The count starts at the burst and gains one message every 60 seconds divided by the rate, up to the burst. The counts are this process's own: each listener, and each replica of one, keeps its own, and a restart fills each count again. A message that finds its sender's count at 0 is answered `429` before the listener reads a session, finds a role's holder, reports a wake or stores it. `Retry-After` gives the whole seconds, rounded up and at least 1, until the count holds one message again. The JSON body holds `reason: "sender_rate_limited"`, `retry_after_seconds` (the same seconds), `messages_per_minute`, `burst` and an `error` that is this sentence with the values filled in: `Your sending is rate limited. This message was not sent. This listener lets one session send <rate> messages a minute and <burst> at once. You can send it again after <seconds> seconds.` Where a value in the sentence is 1, its noun is singular: `1 message a minute`, `after 1 second`. The request's log line has the outcome `sender_rate_limited` and the field `sender`, the session the limit counted. The sender is the session a secrets-broker token proves, else the request's `source_session`. A caller that presents a token and names another session in the body gets `403`. A caller that the listener admits on a bearer, or with no credential where `/v1` is open, names the sender itself in `source_session`. Such a caller can send under another session's id and spend that session's count, which then takes up to `burst × 60 ÷ rate` seconds to fill again. That caller can already send messages as that session. A message with another `source`, such as `dispatch` or `envoy`, is not counted, with a token or without one, and neither is a message with no sender, which is how the Legion daemon sends its notices. The agents' own Envoy tools send the source `agent` and give the agent no argument for it, so the limit counts each of their messages that has a sender. A caller that writes its own request can give another source, so the limit is not a security boundary. A counted message costs one when the listener stores it, may have stored it (any answer after an earlier forward of the same role send, or a `503` after the listener sent the message to the stream and the write's acknowledgement did not arrive in time) or reports a wake for it. A role send's `504` costs one whether or not a forward went out, also when the window ended before the first forward. The listener does not tell a `504` that forwarded nothing from one whose forward the stream may hold. A refusal before any store or wake report, such as a `400`, `403`, `413` or a `503` before the listener sent anything (one while it waits for NATS to reconnect), costs nothing. A repeat the listener recognises costs nothing too: the stream's `duplicate` answer, a repeat of a role message kept for the role's next holder, and a repeat of a role forward the route made in the last 10 minutes. So does an echo, a role message from the session that holds the role. A `duplicate` that answers the listener's own second send, made after its connection to NATS closed under the first, costs one, since the first may have stored the message. A role send's echo, repeat or `403` costs nothing only while the send has made no forward, since an earlier forward may have stored the message. A repeat that finds the count at 0 is refused as a new message is. The clients show the sentence and do not send the message again by themselves, except the Legion stall notice, which waits the seconds and sends it again at most 3 times. The start log has one line: `listener sender limit: <rate> messages a minute, <burst> at once, for each agent session in this process`, or `listener sender limit: none`. Where the rate is 1, the line reads `1 message a minute`. Any other value refuses startup naming the variable and the value. |
=======
| `ENVOY_NATS_REPLICAS` | no | Retired. A set value, whatever it is, is logged once at start as retired (WARN `ENVOY_NATS_REPLICAS is set and ignored: ...; remove it from the deployment`) and changes nothing: no serving program makes or changes a stream or a bucket: the provisioning step (`envoy-infra topology apply`) holds every store's copies, byte limit and age. Remove it from the deployment. |
| `ENVOY_STREAM_MAX_BYTES` | no | Retired. A set value, whatever it is, is logged once at start as retired (WARN `ENVOY_STREAM_MAX_BYTES is set and ignored: ...`) and changes nothing: no serving program makes or changes a stream or a bucket: the provisioning step (`envoy-infra topology apply`) holds every store's copies, byte limit and age. Remove it from the deployment. |
| `ENVOY_SESSION_MAX_AGE` | no | Retired. A set value, whatever it is, is logged once at start as retired (WARN `ENVOY_SESSION_MAX_AGE is set and ignored: ...`) and changes nothing: no serving program makes or changes a stream or a bucket: the provisioning step (`envoy-infra topology apply`) holds every store's copies, byte limit and age (`envoy-infra topology apply --session-max-age`). `/healthz` reports the age the bucket carries as `session_max_age`. Remove it from the deployment. |
| `ENVOY_STREAMS_OPERATOR_MADE` | no | Retired. `1`, or unset, is the one mode there is: the listener makes and changes no stream or bucket, and its start ends, naming the stream, on a server that holds no `ENVOY_NOTIFICATIONS`. `1` is logged once at start as retired; remove it from the deployment. `0`, which asked the listener to make its streams, and any other value refuse startup, naming the variable. |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | no | How many messages one agent session may send through this listener in a minute, `/v1/messages/send` and `/v1/messages/publish` together: a whole number from 0 to 60000. Unset, blank or `0` sets no limit, and the routes answer as they do without the setting. The listener keeps one count for each sending session. The count starts at the burst and gains one message every 60 seconds divided by the rate, up to the burst. The counts are this process's own: each listener, and each replica of one, keeps its own, and a restart fills each count again. A message that finds its sender's count at 0 is answered `429` before the listener reads a session, finds a role's holder, reports a wake or stores it. `Retry-After` gives the whole seconds, rounded up and at least 1, until the count holds one message again. The JSON body holds `reason: "sender_rate_limited"`, `retry_after_seconds` (the same seconds), `messages_per_minute`, `burst` and an `error` that is this sentence with the values filled in: `Your sending is rate limited. This message was not sent. This listener lets one session send <rate> messages a minute and <burst> at once. You can send it again after <seconds> seconds.` Where a value in the sentence is 1, its noun is singular: `1 message a minute`, `after 1 second`. The request's log line has the outcome `sender_rate_limited` and the field `sender`, the session the limit counted. The sender is the session a secrets-broker token proves, else the request's `source_session`. A caller that presents a token and names another session in the body gets `403`. A caller that the listener admits on a bearer, or with no credential where `/v1` is open, names the sender itself in `source_session`. Such a caller can send under another session's id and spend that session's count, which then takes up to `burst × 60 ÷ rate` seconds to fill again. That caller can already send messages as that session. A message with another `source`, such as `dispatch` or `envoy`, is not counted, with a token or without one, and neither is a message with no sender, which is how the Legion daemon sends its notices. The agents' own Envoy tools send the source `agent` and give the agent no argument for it, so the limit counts each of their messages that has a sender. A caller that writes its own request can give another source, so the limit is not a security boundary. A counted message costs one when the listener stores it, may have stored it (any answer after an earlier forward of the same role send, or a `503` after the listener sent the message to the stream and the write's acknowledgement did not arrive in time) or reports a wake for it. A role send's `504` costs one whether or not a forward went out, also when the window ended before the first forward. The listener does not tell a `504` that forwarded nothing from one whose forward the stream may hold. A refusal before any store or wake report, such as a `400`, `403`, `413` or a `503` before the listener sent anything (one while it waits for NATS to reconnect), costs nothing. A repeat the listener recognises costs nothing too: the stream's `duplicate` answer, a repeat of a role message kept for the role's next holder, and a repeat of a role forward the route made in the last 10 minutes. So does an echo, a role message from the session that holds the role. A `duplicate` that answers the listener's own second send, made after its connection to NATS closed under the first, costs one, since the first may have stored the message. A role send's echo, repeat or `403` costs nothing only while the send has made no forward, since an earlier forward may have stored the message. A repeat that finds the count at 0 is refused as a new message is. The clients show the sentence and do not send the message again by themselves, except the Legion stall notice, which waits the seconds and sends it again at most 3 times. The start log has one line: `listener sender limit: <rate> messages a minute, <burst> at once, for each agent session in this process`, or `listener sender limit: none`. Where the rate is 1, the line reads `1 message a minute`. Any other value refuses startup naming the variable and the value. |
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
| `ENVOY_SENDER_MESSAGE_BURST` | no | How many of those messages one session may send at once: a whole number of 1 or more. Unset, it equals the rate. Set with no `ENVOY_SENDER_MESSAGES_PER_MINUTE`, or with a rate of `0`, it refuses startup naming the variable, and so does any other value. |
| `ENVOY_CONSUMER_NAMES` | no | How the listener names its session consumers and its own durable: `fixed` (the default, and the value when unset) keeps today's names, `s-<session id>` and `listener-<machine id>`; `fresh` gives each creation a new name, `<prefix>~<random>` (22 characters drawn from `crypto/rand`), which a selection record in the `envoy_session_consumers` bucket names, and refuses every consumer call (`503 consumer_error`, `/healthz` `degraded` naming what is missing) until that bucket, its sentinel and the cutover's `done` marker exist. While a fresh listener has not bound its durable because the bucket is missing, its cutover is not done, or its sentinel `envoy.bucket` is absent, malformed or of another family, `/healthz` answers `503` with `status` `not_ready`, `bucket` and `reason` (and `key` for each but the missing bucket), and the start logs a sentinel's state once each time it changes. Read once at start and reported by `/healthz` as `consumer_names`, which reads `UNKNOWN`, with `consumer_names_unknown` saying why, when the durable's read fails; any other value refuses startup naming the variable and the value. The start logs it before its first NATS connect, in the line `session consumer naming mode` (`consumer_names`), which also carries `ENVOY_STREAMS_OPERATOR_MADE` as set (`streams_operator_made`, `null` when unset). In the fixed mode the start reads the bucket's marker and refuses to run over a bucket the cutover converted, naming this variable; after each reconnect the listener reads the marker again before it makes any session-consumer call or creates or binds its durable, answering registrations `503 consumer_error` naming the marker until that read says the bucket is not converted, and stops on a converted one. The listener beside Dispatch, which connects as Dispatch's NATS user, stays `fixed` until that user's grant reads the bucket (Dispatch's fresh-names change adds the read): run `fresh` before that and its start's durable check is refused and it exits; and run the session consumers' convert before that, and its refused read of the marker counts as no marker, so it creates its converted `listener-<machine id>` again, a create of the same name. |
| `ENVOY_LISTENER_ROLE` | no | `host` for the listener of a host, which connects as the NATS user that host's sessions share (`HostPermissions`); unset otherwise. A host's listener runs fixed names for good and reads no cutover marker, which its user may not read; `ENVOY_CONSUMER_NAMES=fresh` beside it refuses startup naming both, and any other value, a padded one among them, refuses startup naming the variable. Its user holds no stream's create or update, so it owns no stream: its start reads `ENVOY_NOTIFICATIONS` and ends naming it when the server holds none, and it opens only the buckets it finds at `ENVOY_NATS_REPLICAS` copies, so a listener of a user of its own must have made them. For the same reason `ENVOY_SESSION_MAX_AGE` beside it refuses startup naming both: the host's listener adopts the age the session bucket carries. `host:Listener` renders it only under its `hostUser: true` input. |
| `ENVOY_LISTENER_PORT` | no | Defaults to `9020`. |
| `ENVOY_LISTEN_HOST` | no | Defaults to `127.0.0.1`. |
| `ENVOY_LISTEN_FD` | no | An inherited listening TCP socket, by descriptor number, the listener serves on instead of binding, for a process a test harness starts: the harness opens the socket on port 0 and holds the port the kernel chose until the listener serves on it. Not for a container, since Docker cannot pass a host descriptor into one. `ENVOY_LISTEN_HOST` and the listener's `PORT` (which the compose files set from `ENVOY_LISTENER_PORT`), when set, must name the socket's address (`PORT=0` never does); a descriptor that is not a listening TCP socket, or a setting that names another address, refuses startup naming the variable, with nothing bound in its place. The API auth rule below judges the socket's own address. |
| `ENVOY_PROXY_PORT` | no | A second port on the same listen address, with the same IPv6-only or dual-stack mode as the primary socket. Unset, the listener opens no second port. The second port requires a PROXY protocol v1 or v2 TCP header with a peer address. It serves the same routes and applies the same authentication as the main port. Restrict network access to trusted proxies before you enable it. |
| `ENVOY_TRUSTED_PROXY_RANGES` | no | Comma-separated CIDRs of the proxies whose `X-Forwarded-For` the listener reads its caller from, such as an internal Application Load Balancer's proxy-only subnet; each is written as the network it names, none is `/0` and none is an IPv4-mapped IPv6 prefix, or the listener refuses to start, naming the entry's position. From a peer in them, the caller is the second-to-last entry of the one `X-Forwarded-For` line, the client the proxy appended, an IPv6 client by its /64; entries left of it choose nothing. That address is the caller record's `peer` and the broker-token check's per-address bucket. A request from such a peer without that line gets `400`, logged as `listener: request from a forwarding proxy without the address it forwards`. A request from such a peer without a broker token that verifies (no credential, the `ENVOY_API_TOKEN` bearer, an identity token, or a broker token the broker refuses) gets `401`, counted in `envoy_listener_proxy_refusals_total{path}` and logged as `listener: request through a trusted proxy without a broker token` with its forwarded `caller`, the class it `presented` and the `reason`, since every machine that reaches the proxy reaches the listener through it; a peer outside the ranges is served as before. A body-less request from such a peer that a route answers `503` gets its DPoP proof back, so the balancer's one retry of it is served. Unset, a listener that is no edge trusts no proxy, and every caller is its connection's address; an edge listener (`ENVOY_EDGE_PROJECTS`) trusts Google's front ends whether this is set or not. The boot line `listener API forwarding proxies:` names the ranges read. Every listener keeps an idle client connection open for 650 seconds, above the 600 seconds such a balancer keeps one to a backend, so the balancer never sends a request on a connection the listener has closed. |
| `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION` | no | Set to `1` for older daemons that publish without `source_session`. If there is no live holder or successful handoff, an otherwise eligible publish without a `dispatch_post` or a `keep_for` can be kept for one hour and answered `202`. The listener skips the stopped-agent handoff for such a publish unless it explicitly requests one. Unset, an otherwise eligible publish with no live holder, successful handoff, source session, Dispatch post or keep time (`keep_for`) gets `404` with nothing kept. A publish with a `dispatch_post` or a `keep_for` is kept either way. |
| `ENVOY_API_TOKEN` | conditional | Required when the listen address (`ENVOY_LISTEN_HOST`, or the `ENVOY_LISTEN_FD` socket's) is not loopback and neither the OIDC pair, the Google pair nor the broker-token settings (`ENVOY_AGENT_SECRETS_URL` and the settings beside it) are set; matching bearer token for Listener API requests. Empty no longer opens `/v1` while a verifier is configured. Each request it admits is counted as `credential="shared_token"` in `envoy_listener_requests_total` and logs `listener: request admitted on the shared token` at most once a minute for each caller address, naming the route, the address and the caller's `user_agent` and how many admissions from that address it `held` since its last line. |
| `ENVOY_PROOF_ORIGINS` | no | Comma-separated origins the listener is reached at beside `ENVOY_PUBLIC_URL`, such as a second name while its callers move to it. A broker token's DPoP proof may name any of them, or `ENVOY_PUBLIC_URL`'s origin, in its `htu`, and is spent once whichever it names. Each entry is an absolute http(s) URL with no path, query, fragment or user; any other entry refuses startup, naming its position. It belongs to the broker-token settings, so set without `ENVOY_AGENT_SECRETS_URL` it refuses startup naming that variable. |
| `ENVOY_OIDC_ISSUER` | conditional | OIDC issuer whose projected service-account tokens authenticate to `/v1` beside `ENVOY_API_TOKEN`. Set with `ENVOY_OIDC_AUDIENCE` or not at all; half the pair refuses to boot naming the missing one. An issuer that does not answer discovery refuses no boot: the listener starts and serves, reads the issuer's discovery document in the background (at once, then again 5 to 30 seconds after each failure, logging `oidc: discover the issuer` at ERROR at most once a minute) and when a token needs it, and until it has read it answers a projected token `503` with `Retry-After: 1`, never `401`, while the shared token, `/healthz`, `/metrics` and the webhooks are served. A request waits for the discovery document and then the key set at most 4 seconds together, inside its 10-second write deadline and below Dispatch's 5-second call window; past that, a token with sound claims gets the same `503` (one its own claims refuse, such as for another audience or expired, still gets `401`), and a read it started carries on and is kept for the next request. That `503` carries the code `identity_unchecked`, and Dispatch's client makes the call again on its identity token after the `Retry-After` while that wait fits in what is left of its 5-second window. When the cached key set is older than 15 minutes, by less than a minute, a token whose key it holds is answered from it at once while the set is read again in the background; an older set is read again first. So for a request that waits, while the issuer answers within its wait, a key the issuer has withdrawn is accepted for at most 16 minutes after the last good read. A request whose 4-second wait ends before the read of an older set lands is answered from the cached set until that read lands, at most 10 seconds later. A request whose client has hung up or half-closed is not answered from a set older than 16 minutes; younger sets answer it as they answer any request. While the issuer fails, the cached set answers the keys it holds. After a failed read of the key set, no other read is made for 5 seconds: tokens whose key the cached set holds are answered from it meanwhile. During a key rotation, a token signed by a key the listener has not yet read waits for the read under way, or gets the `503` for 5 seconds after that read failed and is then looked for again. When a read that a key id missing from the cached set prompted succeeded without that key less than a minute ago, the token is a `401` until the next such read, at most a minute after that one. So a roll completes while the issuer cannot be read (a wrong value, an issuer that is down, a pod with no egress to it), and every projected-token caller then gets that `503`: `/healthz`'s `oidc` field reads `false` and `envoy_listener_oidc_issuer_discovered{issuer="cluster"}` reads `0` until the listener has read it, `true` and `1` after, and neither decides `/healthz`'s status. Nothing this repository renders scrapes the listener's `/metrics`, so the deployment that runs the listener adds that scrape and an alert on the gauge reading `0`; without them nothing shows this state. |
| `ENVOY_OIDC_AUDIENCE` | conditional | Audience those tokens must carry (`envoy`). Set with `ENVOY_OIDC_ISSUER` or not at all. |
| `ENVOY_OIDC_ACCOUNTS` | no | `system:serviceaccount:<namespace>:<name>` subjects separated by commas or spaces: the only accounts whose projected tokens the OIDC pair admits. Unset or empty admits every account the issuer signs for, which is any pod of the cluster. A value that names no account (only blanks or commas) refuses startup naming the setting, and so does a comma that leaves an entry empty (a leading or trailing comma, or two in a row), naming which entry. Set without `ENVOY_OIDC_ISSUER` it refuses startup naming the pair it needs, and with an entry of another shape it refuses startup naming the entry; an unlisted account is answered 401 and logged `listener: service-account token rejected` with `reason` `not_listed` and the subject. |
| `ENVOY_OIDC_GOOGLE_AUDIENCE` | conditional | Audience a caller's Google identity token must carry, for a caller on Google Cloud that holds no Kubernetes token (a Cloud Run service). The issuer is Google's, read as `ENVOY_OIDC_ISSUER`'s is: an issuer that does not answer discovery refuses no boot, a roll completes, and a Google identity token is answered `503` until it is read; `/healthz`'s `google` field and `envoy_listener_oidc_issuer_discovered{issuer="google"}` report it as `oidc` and `issuer="cluster"` report the cluster's. Set with `ENVOY_OIDC_GOOGLE_ACCOUNTS` or not at all; half the pair refuses to boot naming the missing one. |
| `ENVOY_OIDC_GOOGLE_ACCOUNTS` | conditional | Service account addresses the Google pair admits, separated by commas or spaces and compared in lower case; the token must name one in its `email` claim with `email_verified` true, so the caller fetches it with `format=full`. An entry that is not an address refuses startup naming it, and so does a comma that leaves an entry empty. A refused token is logged `listener: Google identity token rejected` with its `reason` and, for a token that verifies, the account it names. |
| `ENVOY_DISPATCH_PRINCIPAL` | no | Dispatch's verified service account: a `system:serviceaccount:<namespace>:<name>` subject the OIDC pair admits, or a service account address the Google pair admits. A listener Dispatch sends through must name it, and Dispatch must present its own identity (`ENVOY_ACCOUNT_TOKEN_FILE`, or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` on Google Cloud), or Dispatch sends no direct message through the listener's send route; a message to a session that no store of the listener knows still goes, since Dispatch publishes it on the session's subject itself (`queueForUnknownSession`). Only that principal may send the source `dispatch`, which every Dispatch send carries, or `role` on `/v1/messages/send`, `dispatch_post` on `/v1/messages/publish`, or `keep_for` on either; a Legion daemon's own broker token may also send `keep_for`, of at most one hour, on a role publish to a role of its own project on `/v1/messages/publish`, which makes no publish Dispatch's own. On `/v1/messages/send` a daemon's `keep_for` with no `role` is refused `400` naming `keep_for`; one whose `role` is another project's, or whose keep time is past the hour, is refused naming `keep_for` (`403`, `400`), since the keep time is read first; and one within both is refused `403` naming `role`. Other callers receive `403` naming the field. If this value is unset, all callers but a Legion daemon's token for `keep_for` receive that refusal for each of them. Source `github` is refused `400` naming `source` from every caller, on `/v1/messages/send` and `/v1/messages/publish` alike, and `/v1/messages/publish` refuses source `dispatch` with `400` naming `source` on every topic but for this principal's publish that carries `dispatch_post` or `keep_for`. A refused send's `listener send` line records its source. A role-marked send follows the [Listener API's send contract](../docs/architecture.md#listener-api). Dispatch retries the same pending message or comment mention after `404 role_not_kept`, within an hour of the attempt's creation. A value of neither shape, or one no configured identity pair admits, prevents startup. The start-up log's `listener role marks:` line names this principal as the one caller whose send may carry `role` and source `dispatch`, or no caller while this value is unset. |
| `ENVOY_ALLOWED_HOSTS` | conditional | Comma-separated host names or addresses (no port) an unauthenticated listener serves `/v1` to beside loopback; required for each name clients reach it by when the listener requires no credential (no `ENVOY_API_TOKEN`, no OIDC or Google pair, and no broker-token settings or `ENVOY_API_ALLOW_UNAUTHENTICATED=1` beside them) and they do not dial loopback. Any other `Host` gets a JSON 421. Unused when a credential is required. Each request such a listener admits with no broker token is counted as `credential="none"` in `envoy_listener_requests_total` and logs `listener: request admitted with no credential` at most once a minute for each caller address, naming the route, the address (`remote`), the caller's `user_agent` (its first 256 bytes) and how many admissions from that address it `held` since its last line. The admissions an address held after its last line are reported in one more line, marked `idle: true`, which is no admission itself, and the address is then forgotten. That line is written only when a new warning line from any caller arrives at least two minutes after the address's last line and at least a minute after the listener last looked for quiet addresses: two to three minutes after the address's last line while other callers' lines keep arriving, and not before the next new line while none does. So the lines without `idle` and the `held` counts of every line add up to each caller's admissions, once that line is written. Such a listener with no broker settings serves a request that presents a broker token unverified, counted as `credential="none_broker_token"`, and logs `listener: request admitted with a broker token this listener does not verify` in the same way. |
| `ENVOY_API_ALLOW_UNAUTHENTICATED` | conditional | Set to `1` to serve `/v1` to a caller that presents no credential on a listener whose address is not loopback and that takes no `ENVOY_API_TOKEN`, OIDC pair or Google pair. Without it such a listener refuses to start, unless its only credential is the broker token (`ENVOY_AGENT_SECRETS_URL` and the settings beside it): then it starts and serves no `/v1` request that presents no broker token it verifies. Such a request gets `401` (or `415` first, where it carries a body that is not JSON), whatever its `Authorization` header or `Host`, as a request through a trusted proxy does, and the boot line reads `listener API hosts: any (a credential is required…)`. Each such `401` from a peer outside `ENVOY_TRUSTED_PROXY_RANGES` for a request that presents no DPoP token is counted in `envoy_listener_direct_refusals_total{path}` and logged as `listener: request refused without a broker token`, at most once a minute for each caller address, as the admissions above are, naming the route, the class of what the request `presented` (in the trusted proxy's line's words), the address and the `user_agent`; a DPoP token the broker refuses logs `listener: broker token rejected` instead. With the flag, a listener that takes broker tokens verifies each one presented and serves every other request as `credential="none"`. Set it only where something else fences the listener's port, because the flag itself admits every caller that reaches the port. The clustered hub's tailnet-only session listener (`envoy-infra:gcp:ClusteredNatsHub`'s `tailnet.listener` with no `clientNamespaces`) is the deployment that runs this way: it binds `0.0.0.0` in a pod of its own, and its NetworkPolicy admits TCP 9020 from the tailnet entry's pods alone. There that NetworkPolicy is what decides who may call `/v1`: the `Host` check admits a loopback name or address beside the names `ENVOY_ALLOWED_HOSTS` holds, so it stops a page that rebinds its own name and not a caller the policy already admits. On a listener without the broker-token settings the flag decides nothing more; on one with them it decides whether a caller that presents no broker token is served. A hub listener that pods of the cluster reach sets the OIDC pair with `ENVOY_OIDC_ACCOUNTS` instead. Before removing the flag from a listener that takes broker tokens, read `envoy_listener_requests_total{credential="none"}` and the `listener: request admitted with no credential` lines: every caller they name gets `401` once it is gone. After, `envoy_listener_direct_refusals_total` and the `listener: request refused without a broker token` lines name each caller still refused. |
| `ENVOY_EDGE_PROJECTS` | no | Project keys, separated by commas or white space, that make this listener the edge listener of those projects: it runs under the edge listener's NATS grant for them (`natsgrant.Edge`; the infra README's "Permission sets"), names every inbox under its machine's prefix, opens no role lane, keeps no role message for a role's next holder and publishes no Legion wake report, and its `/v1` admits only a broker token of those projects. That grant denies Dispatch's lane and GitHub's lane, as every listener's grant does but Dispatch's and the webhook listener's. A key that is not a project key, a key named twice or more than 16 keys refuses startup naming the variable. In edge mode `ENVOY_MACHINE_ID` may hold no wildcard, white space or control character: any other refuses startup with `edge listener grant refused`, naming both variables. A dotted id, such as a fully qualified host name, is taken: the edge's inbox prefix and relay receipts spell each dot as `%2E`, as its durable does. Each bucket must exist at the deployment's copy count before the edge starts, since its grant creates and raises none. No edge pod serves a session until the relay's check of each frame's topic is in its build; the same check holds each frame its relay sockets forward ([The relay socket](../README.md#the-relay-socket), "Rollout"). Unset or empty, the listener is no edge listener; a set value that names no project, such as a lone comma, refuses the start, naming the variable. [The edge listener](../README.md#the-edge-listener) says what it admits and refuses, and the settings it refuses to start beside. |
| `ENVOY_WEBHOOKS` | no | Comma-separated enabled webhook providers. Without `github` the listener opens no CI store and publishes no CI settlements. With `github` the listener publishes GitHub's lane (`notifications.github.>`). Two kinds of NATS user may publish on it directly: on a NATS whose users envoy-infra renders, a `listenerMachineId` user with `githubWebhook: true`; on a hub whose NATS auth service admits the listener, a `webhook-listener` entry of `BROKER_NATS_SERVICES`. Under any other user those publishes are refused (`packages/envoy/infra/docs/nats-hub.md`). No session can have a message stored under that lane by a stream's subject transform either: neither a host user that it shares with the host's listener (a `machineId` user) nor a session the auth service admits holds a stream's create or update. |
| `ENVOY_GITHUB_WEBHOOK_SECRET` | conditional | Required when GitHub webhooks are enabled. |
| `ENVOY_GITHUB_MENTION_TRIGGER` | no | Defaults to `@legion`. |
| `ENVOY_REVIEWER_APP_ID` | no | Former name of `ENVOY_VERDICT_APP_ID`. The listener reads it only when the current name is unset or blank. A malformed legacy value matches no App and produces a warning. |
| `ENVOY_VERDICT_APP_ID` | with GitHub webhooks | Required unless the former name is set. The listener accepts `tester` and `architect` runs only from this App, excludes its check suites, and excludes `legion-verdict` runs from every App. The value must be a positive whole number with no leading zero. Set Dispatch's `DISPATCH_VERDICT_APP_ID` to the same id. Regardless of this setting, the listener and Dispatch record suites only from GitHub Actions (App 15368) or suites with no App id. The listener uses the suite's `app.id` from the signed body, not the delivery headers. Check runs from other Apps still enter the record. |
| `ENVOY_MERGE_WINDOW_APP_ID` | no | Read when GitHub webhooks are enabled. Give it Dispatch's `DISPATCH_APP_ID`, the GitHub App that posts the merge window's runs. Only the listener may first mark a run. Its name must be `merge-window`, and this App must have posted it. A run of that name from another App is ordinary. While a head's claim waits on its verify answer, a marked run takes no claim away and starts no request (`internal/cistore`, `applyCheckRun`). On a settled head it re-arms the record. If that snapshot was verified, the listener settles again without a request. A settlement published with verify off establishes no verified snapshot. Every write of the same `CheckRunID` keeps the stored mark, including an absent mark. A window run first found by Dispatch after a lost webhook is ordinary and can re-arm once. An otherwise unchanged observation of that run from a later webhook preserves the absent mark and does not re-arm the record merely to restore it. Changes to its timestamp, status, conclusion or URL still re-arm the record as ordinary observations. An earlier-release writer drops a mark, after which the same run remains ordinary. This costs at most one more verify round per run that loses its mark. With `ENVOY_GITHUB_CI_COPIES=on`, it is also the one App whose webhook may deliver a `status` the listener publishes a copy of on GitHub's lane (`notifications.github.<owner>.<repo>.ci.status.<state>`): a status from any other webhook is answered 200 and published nowhere. Unset or blank, the listener marks no run and publishes no status's copy. Any other value must be a positive whole number with no leading zero, or startup refuses it. Follow "CI listener rollout" above. |
| `ENVOY_MERGE_BOT_APP_ID` | no | Read when GitHub webhooks are enabled. Give it the id of the GitHub App that posts the merge bot's `merge-bot` runs (App 5341240 for cybermonklabs/legion). Only the listener may first mark a run as the merge bot's own: its name must be `merge-bot`, and this App must have posted it; a run of that name from another App is ordinary. The record keeps the mark as `merge_bot`, and the listener logs `merge bot run marked` with the head and the run id. The run passes only after the head's group passed, so a marked run is left out of the snapshot and re-arms nothing: it takes no claim away, starts no request, and settles no settled head again (`internal/cistore`, `applyCheckRun`). Every write of the same `CheckRunID` keeps the stored mark, including an absent mark. Unset or blank, the listener marks no run. Any other value must be a positive whole number with no leading zero, or startup refuses it. A listener or Dispatch replica of an earlier release drops `merge_bot` at its next write, after which the run counts as ordinary and re-arms a settled head, which is published again naming the run. So set it in an apply of its own, after every listener and Dispatch replica runs this release, and unset it before rolling Dispatch or the listener below this release. |
| `ENVOY_CI_VERIFY` | no | `on` or `off`, default `off`. Read when GitHub webhooks are enabled. With `on`, the listener waits for Dispatch's GitHub read before publishing (`internal/cistore/verify.go`). A verified snapshot can settle again without a request after a marked merge-window run re-arms it. Use `on` only with a Dispatch server that holds the GitHub App key and serves the CI bucket. Deploy Dispatch first, as "CI listener rollout" above requires. With an older Dispatch that drops claim IDs, this listener settles no head with verify on. The listener writes one request per verify claim ID and generation. It keeps that claim until Dispatch answers, a record change invalidates it, or its last observation reaches the bucket's 7-day TTL. At that TTL it waits for a new observation. An identified claim survives a listener stall or restart with its ID, generation and request unchanged. Refresh and takeover preserve that ID. An absent or dropped ID requires reclaim, which moves Generation before a fresh claim writes a fresh request. A listener-marked merge-window run leaves a waiting claim and its episode unchanged. On a settled head it starts another settlement. An unanswered request logs `checks verify request unanswered` at WARN every 2 minutes, and `checks verify still unanswered` at ERROR after each 10 minutes in a row with neither an answer nor a hold. A request Dispatch holds because GitHub still runs a check suite of the head logs `checks verify request held` at INFO in place of the WARN, and no ERROR. When Dispatch deletes the request unanswered, the listener logs `checks verify gave up` once at ERROR. It asks again after 5 minutes, doubling after each give-up to at most 30 minutes, or at once on a new observation. The listener records no `status` webhook in its CI record; with `ENVOY_GITHUB_CI_COPIES=on`, it only publishes a status's copy on GitHub's lane (`ENVOY_MERGE_WINDOW_APP_ID`). With `off`, only a recovery read can record commit statuses. Use `on` wherever the settlement must include required commit statuses. Any other value refuses startup naming the variable. The start-up log says which value it uses. |
| `ENVOY_CI_LANE` | no | `on` or unset. Read when GitHub webhooks are enabled. With `on`, the listener stores each `workflow_job` delivery, of every action, on the CI lane, `notifications.ci.<owner>.<repo>.workflow_job`, and each `workflow_run` delivery, of every action and whether or not it names a pull request, on `notifications.ci.<owner>.<repo>.workflow_run`, after the run's GitHub-lane envelopes, in `ENVOY_CI_EVENTS`, and creates that stream and ClickHouse's durable `clickhouse-ci` at its start, exactly as their topology row declares them, when the hub lacks them; it never updates a held stream or durable, and logs each way one differs from its row. Of the listener users, only the webhook listener's (`WebhookListenerHostPermissions`, the auth service's `webhook-listener` kind) holds the lane, and only it holds the stream's info and create and the durable's, so under any other user the start ends naming the refused call; a read or create that draws no answer, or the answer "temporarily unavailable" or "no suitable peers", as while the stream has no leader or a hub server restarts, is tried again until the start's 36 s hang guard passes. The row has three replicas, so set it only on a hub of three or more servers. An envelope past the hub's maximum payload is stored as a marker whose payload holds `body_omitted`; a reader skips it or reads that job or run from GitHub. Any other value refuses startup. |
| `ENVOY_GITHUB_CI_COPIES` | no | `on` or unset, default unset. With `on`, publish each CI delivery on `notifications.github.<owner>.<repo>.ci.<event>.<action>` alongside its existing envelopes. Enable it only after every consumer whose filter covers those subjects has a running reader. Any other value refuses startup. |
| `ENVOY_GITHUB_REPOSITORY_RENAMES` | no | Comma-separated `<former owner>/<name>=<current owner>/<name>` pairs, read when GitHub webhooks are enabled: each GitHub envelope of a pair's current repository is published a second time under its former name, the copy differing only in its topic, so a session that subscribed before the rename keeps hearing about the repository. One-way. Spell the former name as GitHub spelled it, capitals included: a NATS subject is compared with case, so another spelling addresses every copy to a subject nothing subscribes to, and the start-up line names each pair's copy subject prefix. A value it cannot read refuses startup naming the variable (`internal/ghrename`). Keep it in step with the daemon's `repository_renames` in `legion.yaml`. |
| `ENVOY_SLACK_SIGNING_SECRET` | conditional | Required when Slack webhooks are enabled. |
| `ENVOY_WEBHOOK_BODY_BUDGET` | no | The bytes of webhook body the listener holds at once across every webhook route, a positive whole number; defaults to `67108864` (64 MiB). A body is charged as its bytes arrive and held until its handler returns; a delivery that finds no room within its route's wait (Slack 1 s, GitHub 5 s) is answered `503` with `Retry-After: 1`. The start logs the value (`listener webhook body budget: ...`), and any other value refuses startup naming the variable. |
| `ENVOY_ABSENCE_CENSUS` | no | `off`, the default, or exactly `gke,envoy-hub` (either order). Enabled, one listener holds the `census.clock` lease in `envoy_known_sessions` and writes session state under `census.s.<SHA-256 of its id>`, with every write conditional on the clock's last sequence. Only a fresh owner exports the aggregate gauges on `/metrics`; disabled and nonowner processes export only `envoy_absence_census_owner 0` and their per-process refusal counters, `envoy_absence_census_write_refused_total` and `envoy_absence_census_records_refused_total`. Other machine ids keep the window incomplete, and a registry write with `written_at` absent or different from `updated_at` restarts it. Any other setting refuses startup naming the variable. See "Capturing the absence census" below before enabling or using a report. |

Once it serves, the listener logs one JSON line `"msg":"envoy-listener listening"` whose `addr` is
the address it is bound to, in either mode: the port the kernel chose for `PORT=0` or for an
inherited socket, and `[::]:<port>` for a listener on every interface (`ENVOY_LISTEN_HOST=0.0.0.0`).
A harness reads its port there, with `jq -r 'select(.msg == "envoy-listener listening") | .addr'`.

Each registration reaching its final HTTP 200 boundary emits one structured INFO event, on both of the route's paths: `answerRegistration`'s on the full path, and the route's own on the unchanged path, which answers a heartbeat that changed nothing with one session-entry write:
`msg="listener registration accepted"`, `outcome="accepted"`, and numeric `status=200`.
Repeated successful requests, including heartbeats, each emit an event, so these events count completed registrations, not distinct sessions or new consumers.
An admitted registration with warnings emits the event too, including when the known-session bucket is not open or a refused record write leaves the same principal recorded.
Refusals emit no success event, including a principal admission refusal, an unanswered final known-session write, a late principal-record conflict and the store's own refusal.
The `listener subscribe` message is emitted at the same successful boundary and includes the registration's host and client-instance fields, at INFO on the full path and at DEBUG on the unchanged path.
The success event adds no credential, private payload, subject or session identifier; the logger's existing machine and process fields identify its emitter.
This observation changes no registration response, side-effect order, storage or delivery behavior and does not prevent timeouts.

A process is given a NATS nkey seed only after its NATS server has nkey users (the server's stage 1,
which keeps a `no_auth_user` fallback): a server with no users sends no nonce, and the Go client
refuses the nkey (`nats: nkeys not supported by the server`) instead of connecting without it.

### Delegated broker tokens

A listener configured to verify broker access tokens accepts a registered-session delegation only for `POST /v1/messages/send`.
The send must name the token's subject session exactly in a nonempty `source_session`, supply a nonempty `target_session`, and carry no `role` target or mark.
The listener refuses every other authenticated `/v1` request with that delegation, including reads, publishes, role lookups, registrations, subscriptions, deletes, relay WebSockets and other methods on the send path.
These narrowing refusals are `403` with `code: "DELEGATION_ONLY_TOKEN"` and an error naming delegation.
Authentication failures keep their existing responses.

An admitted direct send keeps the ordinary source validation, target visibility, project checks and delivery options.
Ordinary tokens may still omit `source_session` and use their existing role operations.
Read-only and results tokens remain refused by the listener's verifier.
An older verifying listener refuses the delegated token rather than treating it as ordinary, and the new verifier refuses delegated introspection that omits its subject or acting daemon.

## Capturing the absence census

Before enabling the setting, make and record the census's fit read in production, and verify that both listener Deployments run a token-writing build.
These are operator prerequisites; the listener checks neither the fit nor the deployed images.
The fit read takes these readings against production, each with its time, all within 60 seconds:

- for each NATS server that holds a replica of `envoy_known_sessions` or `envoy_sessions`: its JetStream `max_storage`, used storage and reserved storage, and the capacity and filesystem free bytes of the volume that holds its JetStream store;

- for `envoy_known_sessions`: its 7-day maximum and current stored bytes, its applied limits, and its count of `census.` keys;

- for `envoy_sessions`: its 7-day maximum stored bytes; its count bound, which is its 7-day maximum stored-subject count, or, where the retained metrics keep no such count, that stored-bytes maximum as a labelled loose count bound; its applied limits and `max_msg_size`; the hub's `max_payload`; and its largest stored record, headers included, or a labelled bound on it, such as its current stored bytes or the largest record the listener's encoder writes, with the read or source that gives it.

The census fits only when all of the following hold:

- the census's derived bound, 307,385,195 bytes, plus ten times the larger of `envoy_known_sessions`' 7-day maximum and current stored bytes (its measured term), plus 86 bytes for each of ten times `envoy_sessions`' count bound, is at most each such server's `max_storage` less its used and reserved storage, and at most each such server's filesystem free bytes;

- each bucket's applied byte limit is unlimited or holds its part: for `envoy_known_sessions` the derived bound plus its measured term, and for `envoy_sessions` ten times its 7-day maximum stored bytes plus ten times its count bound times 86 bytes;

- each bucket's message-count limit is unlimited, and its per-subject limit is 1;

- `envoy_known_sessions`' `max_msg_size` is unlimited or at least 434 bytes, and `envoy_sessions`' per-message limit, the smaller of its `max_msg_size` where set and the hub's `max_payload`, is at least its largest record or that record's bound, headers included, plus 86 bytes;

- `envoy_known_sessions` holds no `census.` key at the read.

The derived bound is twice the ten-times known-session subject count of the 2026-12-10 reading (2 × 354,130), times the 434-byte encoded maximum of a census state record, plus the 355-byte clock record.
The 86 bytes are the registry growth described below, which every token-writing build adds even with the census off.
The per-subject limit of 1 keeps one stored record for each key, so the producer's count of keys is a count of records.
Record the read: its command, each reading, its time and each number, with measured inputs, derived bounds and limits kept apart, and each unlimited limit recorded as unlimited, never as -1 bytes.
Read the fit again just before the change that sets the variable deploys, and record that read too.
A read that does not fit leaves the census off until a later sizing gives the buckets room.
The producer refuses a state record past 708,260 records (2 × 354,130) before it writes it, and counts each refusal in `envoy_absence_census_records_refused_total`; a refusal keeps the capture incomplete.

The session registry's added fields grow each JSON value by at most 86 bytes: 53 for the 32-character lowercase-hex `admission_token`, and 33 for `written_at` at the largest positive int64.
The census keeps its clock and session-state records in the existing known-session bucket without changing its retention, grants or topology.

A usable capture needs all of the following:

- Exactly one fresh owner's aggregate with `envoy_absence_census_complete 1`, including its capture timestamp, window start, observed time, paused time, known-session population and absence count.
  Absence counts sessions, not contexts, and is an upper bound because no registry field distinguishes a clean end from a silent stop.

- Both `envoy-listener` and `envoy-nats-listener` ran token-writing builds for the whole window.
  Verify their ReplicaSets, images and creation times, and that every registering MachineID belongs to these two Deployments (`gke` and `envoy-hub`).
  A token build's renewal can mask an older build's registry write before the census's next 18-second pass; the whole-window ReplicaSet and MachineID checks reject that window even if the census did not detect the write.

- The writer-hold journal shows no hold that restored the hub or `envoy_known_sessions` during the window.
  Read the durable hold records and their `hub-restore` path (`internal/holdrecord`); an unreadable journal leaves the capture incomplete.
  A live owner detects a replaced clock, but a restore while no owner holds the lease can leave a contender continuing the restored window, so the journal check is required even when the metric reads complete.

The `method` label states that no program but the census writes a `census.` key, and names the users allowed to write one: the listener users, the host users, Dispatch's user, the rendered edge listener user and the held operator.
This is a measurement trust assumption, not a security boundary.
It also depends on the writers of `KV_envoy_sessions`: their existing write access lets them fake admissions, writer stamps or MachineIDs.
Existing raw readers of that registry can read both new fields.
The listener API's `SessionInfo`, `SessionRegistration`, `StoppedSessionInfo` and `NoLiveSessionRefusal` are built field by field and expose neither `admission_token` nor `written_at`.
Older builds often preserve both fields as unknown keys while changing `updated_at`, leaving the stale `written_at` mismatch that restarts the window; builds that drop the stamp are detected too.

This build drops every census key at the prefix when the setting is off.
An older known-session watcher instead decodes census values as records with `last_seen` zero and keeps their unknown JSON fields until the hourly sweep drops them locally.
That sweep keeps the revision fence until a completed read finds the key absent; it never deletes the census key from the bucket.

## Recreating a listener's durable

This procedure holds in the fixed naming mode alone: `ENVOY_CONSUMER_NAMES` unset or `fixed`. In
the fresh mode the durable is `listener-<machine id>~<random>`, and its record in the KV bucket
`envoy_session_consumers` names it ([the listener's session consumers](../README.md#the-listeners-session-consumers)).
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
setting. The check runs immediately after the NATS connect, before the start waits for any
missing copied bucket or opens a store.

What a delete costs: a listener that finds no durable creates one at deliver policy `new`
(`startListenerSubscription` in `cmd/listener/durable.go`). That durable reads only the messages
the stream stores after the create. It never reads a message stored before the create, and that
includes each message the old durable had not acknowledged. Each session's own consumer still
delivers such a message to its session. But this listener's own decision on the message goes with
the old durable. For a message on a session's agent subject, that decision is the wake report of
a session with no record, which brings a released Legion pod back. Only another listener's
durable can still decide the message. Another listener leaves a message to a session whose
interest row names this listener (`session.AgentOwnedElsewhere`). With no other listener to
decide the message, its wake is lost, and the released pod that it would wake stays released.

To keep the durable's cursor, recreate it from its own config at one past its ack floor. Do it
while no listener runs for that machine. A listener that reads the durable between the delete and
the add, at its start or in its self-health rebuild, creates it again at deliver policy `new`
before the add can recreate it at its cursor.

```bash
d='listener-<machine id>'
nats consumer info ENVOY_NOTIFICATIONS "$d" --json > "$d.json"
jq '(.ack_floor.stream_seq + 1) as $next | .config | del(.idle_heartbeat, .flow_control) | .ack_policy = "explicit" | .deliver_policy = "by_start_sequence" | .opt_start_seq = $next' "$d.json" > "$d.recreate.json"
nats consumer rm ENVOY_NOTIFICATIONS "$d" -f
nats consumer add ENVOY_NOTIFICATIONS --config "$d.recreate.json"
```

The listener's next start applies the rest of its consumer policy to the recreated durable (its
filter subjects, ack wait, max ack pending, max deliver and inactive threshold) and binds it. It
keeps the durable's start. The durable then delivers again each message past the ack floor that
the old durable had acknowledged out of order.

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

See the [Dispatch configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) for server settings.
This table lists what this Compose deployment requires or sets.

| Variable | Compose behavior |
| --- | --- |
| `DATABASE_URL` | Compose requires the URL of an external PostgreSQL server because it does not run PostgreSQL. |
| `DISPATCH_SERVER_URL` | Compose requires a value. |
| `NATS_URLS` | Compose requires a value even when `DISPATCH_NATS_DISABLED=1`. |
| `ENVOY_ALLOW_REMOTE_NATS` | Compose sets `1`. |
| `DISPATCH_AGENT_TOKEN` | Compose requires a value. |
| `DISPATCH_LISTEN_HOST` | Compose defaults to `127.0.0.1` and direct tailnet access needs the host's Tailscale IPv4 address (`tailscale ip -4`), never `0.0.0.0`. |
| `DISPATCH_PORT` | Compose defaults to `8766` and uses the set port for the health check. |
| `DISPATCH_IDENTITY` | Compose defaults to `cookie`. |
| `ENVOY_URL` | Compose defaults to `http://127.0.0.1:9020`, so set this URL to match if you change `ENVOY_LISTENER_PORT`. |
| `ENVOY_ACCOUNT_TOKEN_FILE` | If you set this instead of `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`, Compose mounts the specified host file read-only at `/run/envoy-listener/token`. |
| `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` | On Google Cloud, set this instead of `ENVOY_ACCOUNT_TOKEN_FILE` because the container refuses to start if both are empty. |
| `DISPATCH_APP_CLIENT_ID` | Compose passes the value from `compose/.env` or the shell, but leave it unset to use the App key in `app.json` on the named data volume. |
| `DISPATCH_VERDICT_APP_ID` | Compose uses this value first or `ENVOY_VERDICT_APP_ID` if it is empty, so use the same App ID for Dispatch and the listener without leading zeros. |
| `DISPATCH_REVIEWER_APP_ID` | Compose sets this from `ENVOY_REVIEWER_APP_ID`. |
| `DISPATCH_INSECURE_COOKIE` | The tailnet example sets `1` for plain HTTP, but leave it unset if browsers use HTTPS. |

With a nonempty `DISPATCH_APP_CLIENT_ID`, Dispatch ignores `app.json` and runs without an App key because Compose does not pass `DISPATCH_APP_PEM_B64`.

Compose passes `DISPATCH_SIGNIN_*`, `DISPATCH_IDENTITY_HEADER_TRUSTED`, `DISPATCH_NATS_DISABLED` and `ENVOY_TOKEN` without requiring a value or setting a nonempty default.
See the configuration reference for what Dispatch does with these settings.

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
[Running Dispatch](../../../docs/site/src/content/docs/dispatch/running-dispatch.md) describes Dispatch's NATS stream modes, provisioning order and missing-stream behavior.

=======
No serving process makes or changes a stream or bucket.
Provision the topology before startup with `envoy-infra topology apply`.
The settings `ENVOY_NATS_REPLICAS`, `ENVOY_STREAM_MAX_BYTES` and `ENVOY_SESSION_MAX_AGE` are retired:
a set value is logged once and changes nothing.
`ENVOY_STREAMS_OPERATOR_MADE=1`, or unset, selects the only serving mode; `0` or any other value refuses startup.
A missing notification stream ends startup once NATS answers its absence, and a missing redelivery bucket fails the sweep's open.
`/healthz` names them in `missing_streams` or `missing_buckets`.

[Running Dispatch](../../../docs/site/src/content/docs/dispatch/running-dispatch.md) describes Dispatch's provisioning order and missing-stream behavior.

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
The Dispatch signing material is a named volume; the database is external.

### Dispatch's grant for its delivery durable comes first

Dispatch from consumer generation 3 on, the first `legion-envoy` release after v40.32.3 that holds
the CI copies on GitHub's lane, creates its delivery durable `delivery-events` with several filter
subjects, on `$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events`. Grant Dispatch that
subject before Dispatch runs that release, to get the narrowed filter: move the hub's
`envoy-infra` pin (the static `dispatch` user) and the NATS auth service's image to a release that
holds the grant, and apply both, before Dispatch's image moves. Under an older grant, the create
is refused: Dispatch logs one WARN per refused try, naming the refused subject, and the NATS
client's error handler logs one ERROR line naming the denied subject too. Dispatch then creates
`delivery-events` with generation 2's config (one filter, `notifications.github.>`) at the start
it read, so it misses no event, and tries generation 3's config again every 15 minutes and at
each start. Until then the durable also takes the CI copies, which Dispatch acknowledges unread. A
Dispatch rollback below that release keeps the generation-3 durable, so keep the grant.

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

## Backups and restore

The database's nightly logical backup is not this compose's job: the production
deployment's own scheduled backup task `pg_dump`s the `dispatch` database to object
storage and alerts when a day has no dump; restores go through that deployment's own
restore tooling. `scripts/autodeploy.sh` still takes its own pre-deploy dump of
`DATABASE_URL` before every image roll, kept locally; it never restores one itself.

## Sync to a remote host

```bash
./packages/envoy/deploy/scripts/sync-host.sh user@hostname
```

This ships only `deploy/`; the remote runs a pinned image and does not build
the listener or Dispatch image locally. `compose/single-node.compose.yml` is not
for such a host: its `topology` image builds from the whole checkout.
