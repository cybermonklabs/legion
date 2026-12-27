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
   The listener keeps the same 650 seconds for the same reason: a backend that closes first can make the balancer answer `502`.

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
- `compose/single-node.compose.yml` — Envoy on one machine: a JetStream NATS of its own, a
  one-shot `buckets` service that makes the key-value buckets the listener copies
  (`envoy-infra buckets create`, built from this checkout by `compose/buckets.Dockerfile`), and
  the listener, all on loopback, for sessions that need to reach only each other. The site's Envoy
  page ("Running Envoy on one machine") walks through it.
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

## Run a standalone hub with NATS keys

Stock NATS Server can authenticate the Envoy listener and sessions directly, without Cipher or a
NATS auth callout. This example runs both servers on loopback and admits no anonymous NATS client.

1. Generate a NATS user key pair for the listener and one for each session with `nk -gen user -pubout`.
   Save each private seed in its own owner-only file. In the [tested configuration](../../envoy-client/test/fixtures/standalone-nkey.conf),
   replace the placeholders with the public keys, not the seeds, and save the result as `nats.conf`.
   Replace `ses_a` and `ses_b` in the grants with the actual session IDs, one NATS subject token each
   (no dots, wildcards, spaces or control characters). Update the grant if a session's ID changes.
2. Start NATS with `nats-server -a 127.0.0.1 -c nats.conf -sd ./nats-data` and leave it running.
3. Before starting the listener, create the [buckets it reads](#listener-configuration):

   ```sh
   NATS_NKEY_SEED_FILE=listener.seed envoy-infra buckets create --nats nats://127.0.0.1:4222 --replicas 1
   ```

4. After the bucket command succeeds, start the listener with its seed:

   ```sh
   ENVOY_MACHINE_ID=standalone NATS_URLS=nats://127.0.0.1:4222 \
     NATS_NKEY_SEED_FILE=listener.seed envoy-listener
   ```

   The listener uses a NATS administrator key in this example. Do not share it with sessions.
   Check that `curl -fsS http://127.0.0.1:9020/healthz` reports `healthy`.
5. Set each session's `envoy.url` to `http://127.0.0.1:9020` and `envoy.natsUrls` to
   `["nats://127.0.0.1:4222"]`. Set `NATS_NKEY_SEED_FILE` in each session's environment to its own
   seed file, or supply its seed as `envoy.natsSeed`. Leave `envoy.natsAuth` and `NATS_AUTH` unset.
   If the listener has `ENVOY_API_TOKEN`, give each session the matching `envoy.token`; that is
   separate from the NATS key.

The NATS grants limit direct reads of the delivery subjects. They do not bind a listener HTTP
request to a session ID or enforce Dispatch private-project membership. The Envoy infrastructure's
`privateProjects` mode requires an auth callout and does not allow static session users.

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
Requests are bounded by 7 seconds/25 MiB for GitHub and 2 seconds/1 MiB for Slack.
No-room refusals return 503 with `Retry-After: 1`; full, failed or timed-out storage returns 503 too.
Signed Slack bodies that are malformed JSON or not top-level objects return 400 `bad_request` and store nothing.
All other signed Slack objects except `url_verification` are stored, including `app_rate_limited`.
Only an exact-case nonempty string `event_id` supplies an ID.
Otherwise `SenderID` stays empty and the receipt token is `body` plus the first 28 lowercase-hex characters of sha256 of the complete raw body.
Verified GitHub `status` requests from an integration with a valid App ID store that ID. Their `stat` token scopes the receipt to both its delivery ID and App ID.
Other supplied IDs keep their existing 32-byte hex tokens and serialized receipts. All three token forms are 32 bytes, and storage limits are unchanged.
Refusal logs use the body token in `sender_id` for missing-ID objects and signed invalid JSON, never the raw body.
Before any receiver can emit body-token or App-scoped status receipts, every processor eligible to consume them must be ready and support both forms.
Remove incompatible processor instances from the eligible consumers first; starting both rollouts together or comparing image source age does not establish compatibility.
Before enabling traffic that can produce App-scoped status receipts, verify that no old receiver can serve new requests or finish in-flight requests, and that no old-format GitHub status receipt is pending, in flight, or held.

Configure Cloud Run's startup probe to use HTTP/1.1 `GET /readyz` on the public port. Liveness (`GET /healthz`) stays up while the receiver waits for its first NATS connection.
Scrape `/metrics` only on the separate observation port, which also serves both probes.
The receiver logs JSON lines `intake refused`, `intake stored`, `intake receiver started`, `intake receiver stopped`, and a heartbeat every five seconds.
Its README gives each log field and the delivery, refusal, answer-time and store-difference metrics.
On the first stop signal readiness becomes 503 and HTTP shutdown begins without a delay. HTTP and NATS drain within a total of eight seconds.
The Slack app manifest is `packages/envoy/internal/intake/receiver/legion-app-manifest.yaml`; its steps point Slack at the listener, because a delivery the receiver stores reaches no session until the intake processor runs.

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

Both the deployer and `scripts/up-dispatch.sh` need a running Docker daemon, the Compose plugin
(`docker compose version` must succeed), and `python3`. The deployer also needs `docker buildx`
to read `latest`'s digest and revision with `imagetools inspect`.

The tests need no Docker daemon. Bazel supplies standalone Compose 2.12.2 and 2.40.3. Both
resolve the real Compose file; the harnesses record rather than execute container operations.

```sh
bazel test //packages/envoy/deploy/scripts:autodeploy_test //packages/envoy/deploy/scripts:up_dispatch_test //packages/envoy/deploy/scripts:compose_nats_token_test
```

Both scripts read `compose/.env` through `docker compose config --format json`. Compose resolves
quotes, `${...}` and an `export` prefix before either script reads a value. The scripts do not
use `config --environment`, which is unavailable in Compose 2.12.2. A configuration Compose refuses is
refused with no text of Compose's, which can quote a setting's value: the log names a required
variable missing a value, or else gives Compose's exit status and the `docker compose config`
command that shows its message. A failed read of the deployed tag is refused by name, never taken
for an env file that names no tag. Every line the deployer logs, those refusals included, is on
its standard output. Its Compose reads give up after 60 s, by name; `scripts/up-dispatch.sh` is run
by a person at a terminal, nothing unattended calls it, and its Compose calls have no time limit.

`compose/.env` owns `ENVOY_IMAGE_TAG` for the deployer. It saves a healthy deployment as
`<revision>@sha256:<digest>` in that setting. Later Compose starts use the same image even if the
commit tag or `latest` moves, unless `ENVOY_IMAGE_TAG` from the shell overrides the file. If the
file names just the promoted revision, the deployer leaves it in place: that tag stays mutable
until the next successful auto-deploy saves a pin. The deployer itself ignores an inherited
`ENVOY_IMAGE_TAG`. It writes that setting and its schema record
`ENVOY_IMAGE_SCHEMA` through a staging file beside the env file, `compose/.env.stage.XXXXXX`
(mode 0600), renamed over it; the deployer removes that file when it exits, and a deployer killed
by SIGKILL, which it cannot see, leaves it, under a name git ignores. The deployer sweeps such files
only when it starts, and only those more than a minute old, so a start sooner than that leaves one
for a later start. A `compose/.env` that is a symlink is replaced, at the deployer's first write, by
a regular file with the mode of the link's target; edits after that go to `compose/.env` itself,
since the link's old target no longer reaches Compose.

This Compose deployment never runs two Dispatch releases together, because Compose removes the old container before it starts the new one.
For a rolling deployment, share the signing keys across Dispatch processes and keep migrations compatible with the previous release, because both builds can serve one database.
Use `DISPATCH_SIGNING_KEY` or one shared data directory for those keys.
The [Dispatch store README](../internal/dispatch/store/README.md) holds the migration constraints.

Run it continuously in its supervised host service, or use one pass for a
smoke check:

```bash
cd packages/envoy/deploy
scripts/autodeploy.sh --once
```
Check NATS connectivity as well as HTTP health when deploying, because Dispatch can serve HTTP while its NATS credential is refused.
A NATS outage can fail both the new image's health check and its rollback's check.
Set `DISPATCH_SERVER_URL` in `compose/.env` before deploying; an empty resolved value prevents the deployer's backup and deployment.
The sign-in check needs `/auth/start` to point to `$DISPATCH_SERVER_URL/auth/callback`, or the deploy fails.
A deploy that fails after the new image starts restores the previous reference and restarts
only `dispatch`, unless the failed image changed the set of migrations the database has applied.
Before each deploy the deployer reads every version in `schema_migrations` and records, as
`ENVOY_IMAGE_SCHEMA=<ENVOY_IMAGE_TAG>:<max>-<count>-<digest>` in `compose/.env`, the set the
deployed image runs against: the highest version applied, how many are applied,
and the SHA-256 of the versions, ascending, one per line. The last colon separates the image
selector from the schema record, so a selector that includes `@sha256:…` works too. It is the set and not
`max(version)` alone because a migration whose version is below one already
applied, a numbered migration merged after a timestamped one deployed, leaves
the max where it was. The deployer keeps that record until the image reference changes, so a
retry of a failed image compares against the set the previous image ran against,
not the one the failed attempt left. When a deploy fails, it first stops the
failed image and confirms that no `dispatch` container still runs.
Then it reads the versions again, waiting on the advisory lock that Dispatch's migration runner holds, so a migration that the failed image left in flight ends before the read.
A deferred index build holds a lock of its own and can outlast that read, but its version is recorded only when the build ends, so the comparison stays right.
If the failed image cannot be stopped, the schema cannot be read, or the applied migration set differs from the saved set, recover forward with a corrected image, or start the failed one by hand once you understand its failure.
Never start the previous tag against the newer schema.

A record the deployer before this one wrote is `<tag>:<version>`, a bare
`max(version)`. While the tag that wrote it is still deployed it is compared the
old way, refusing the rollback once the max has moved past it, so a retry in
flight across the upgrade keeps the safety it started with; it sees an
out-of-order migration only through the max. The first deploy under a new tag
records the set.

The deployer's database clients (`pg_dump` for the backup, `psql` for the schema
version) run in the `PG_DUMP_IMAGE` image, `postgres:18.7-alpine` unless it is
set, under `docker run --init`, so the bound `timeout` puts on the schema read
also ends a hung connection. `pg_dump` reads a server of its own major or an older
one and refuses a newer one, so only a server newer than PostgreSQL 18 needs
`PG_DUMP_IMAGE` set. Each gets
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
deployment's operator makes them with `envoy-infra buckets create`
([`../infra/README.md`](../infra/README.md#envoy-infra-buckets)). A start that finds one missing
waits, every route answering 503 and `/healthz` 503 `waiting` (its health check fails), and logs
the ERROR `listener KV bucket is missing` until the bucket exists, but for `envoy_known_sessions`:
a listener starts and serves without it, `/healthz` 200 `degraded` naming it, and logs it once at
WARN. `compose/single-node.compose.yml`
runs that command itself, as its `buckets` one-shot, since its NATS is its own.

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

### Commit statuses from the App's webhook

The listener records a `status` delivery only from the webhook of the GitHub App `ENVOY_MERGE_WINDOW_APP_ID` names, Dispatch's App, whose deliveries carry `X-GitHub-Hook-Installation-Target-Type: integration` and that App's id as `X-GitHub-Hook-Installation-Target-ID`.
A `status` delivery from a repository's webhook or another App's webhook is answered `200` and ignored, and with `ENVOY_MERGE_WINDOW_APP_ID` unset or blank no status is recorded.
GitHub sends `status` deliveries only once the operator adds `status` to that App's webhook events.
A recorded status goes onto every CI record the listener already holds of its commit, in `success`, `failure` or `error` alone, and the listener makes no record for it.
A `pending` status changes no record, and neither does a delivery whose `branches` list names one to nine branches, none of them at the commit, since no pull request from a branch of the repository was at that commit when GitHub made the status.
A delivery that changed a record logs `github recorded` with the status's state, and its outcome `ci-recorded` with `records`, the number of records it changed.

### Private projects rollout

The provisioning Job's `envoy-infra topology apply` creates `envoy_private_projects`, and Dispatch binds it and writes project keys and the completion marker `synced` after its writes land.
The services may roll out in any order, but the topology service gets its grant from the auth service, so `envoy-infra topology apply` can create the private-projects row only after the auth service runs this release.
Rerun an apply that failed on that row before the auth service update.
The topology apply must succeed before Dispatch can write the list; if it lags, listeners act as before until their first synced listing.

A listener that is not an edge listener is in one of three states:

- **Absent**: the bucket is missing or has no `synced` key, and the listener has never seen a synced listing.
  The listener acts as before the private projects: no project is private, and no request gets a `503` for want of the list.
  It reports `envoy_private_projects_absent 1` and logs `listener finds no synced list of private projects` at WARN, once at start and once on each change into this state.

- **Unknown**: a read is refused, or a previously synced bucket is missing or unsynced, or another failure leaves no fresh list.
  The listener answers each broker token's act for a project the token does not name `503 private_projects_unknown`, holds frames that need the list, logs `listener holds no list of private projects it may act on` at WARN every 30 seconds, and reports `envoy_private_projects_unknown 1`.
  A refused read is unknown even before the first synced listing, since the refusal does not say whether the bucket exists.

- **Enforcing**: a read lists the bucket holding `synced`, and the listener holds each broker token to the private projects it names; both gauges read 0.

Before Dispatch writes a complete list there is no list to enforce, so an absent listener exposes what it did before.
A listener that has seen a synced listing treats a later missing or unsynced bucket as unknown, not absent.
That memory is the process's own: a listener that restarts while the bucket is missing starts absent again.
The NATS auth service grants Dispatch's key writes and the listeners' reads (`natsgrant.PrivateProjectsWrite`, `natsgrant.PrivateProjectsRead`).
To see a hub enforce:

1. Deploy the NATS auth service with a build that grants the bucket's read to listeners and its key writes to Dispatch.

2. Run the provisioning Job and deploy Dispatch, in either order, then wait until `nats kv get envoy_private_projects synced` answers the time of a completed pass.

3. Check that each listener reports `envoy_private_projects_absent 0` and `envoy_private_projects_unknown 0`.

No Pulumi program here deploys the provisioner, Dispatch, auth service and listeners together.
If the auth service does not yet grant a listener's read, the listener fails closed until it does, even before the first synced listing.
Once the bucket exists, a rolling update of a listener reads it at once, and listener releases keep the order "Contract discipline" in `docs/kubernetes/contract-discipline.md` sets for envelope changes.
A listener that connects as a static NATS user (`NATS_NKEY_SEED` or `NATS_NKEY_SEED_FILE`) reads no bucket, treats no project as private, and needs none of the steps.
A Dispatch that connects as one writes no bucket and logs `dispatch: the private-projects bucket is not written` once at start.

### Listener settings

| Var | Required | Notes |
| --- | --- | --- |
| `ENVOY_MACHINE_ID` | yes | Logical machine name used in published metadata, and the name of the listener's durable consumer (`listener-<machine id>`). A space in the id is a hyphen in that name, and a tab, carriage return, line feed, form feed, `.`, `*`, `>`, `/` or `\` is `%` and two hex digits. The listener refuses to start with an id that holds `%`, since that id can name another machine's durable, and with an id whose durable name is over NATS's 255-byte limit. In the fresh naming mode (`ENVOY_CONSUMER_NAMES=fresh`) the durable is `listener-<machine id>~` and 22 characters, so the start refuses an id whose fresh name is over that limit, a plain id over 223 bytes, naming the mode. |
| `NATS_URLS` | yes | Comma-separated NATS URLs. A URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`; otherwise the start refuses the list, naming the URL by its position. |
| `ENVOY_ALLOW_REMOTE_NATS` | yes, for a shared NATS | Set to `1` for a non-loopback NATS server or `ENVOY_NATS_SOCKS5_PROXY`, and point it only at the intended deployment because a stream-owning listener can reconcile shared topology. |
| `NATS_NKEY_SEED_FILE` | no | A file holding the NATS nkey user seed this process connects as (trimmed); wins over `NATS_NKEY_SEED`. A set but empty, missing, unreadable, blank or non-user-seed value refuses startup naming the variable; a file that could not be read is named by the variable and the system's reason, never its path, and one that was read by its path too. Neither set connects without a credential. A NATS server that refuses the seed's user at start, as a hub does until its servers reload a new nkey, or whose grant refuses the `ENVOY_NOTIFICATIONS` stream's reconcile, is waited out for up to 180 seconds from the start's first try (each wait doubling from 1 to 10 seconds), at the main connect and at the role lane's and the session consumers' connects that follow it, while `/healthz` answers `503` naming the refusal and `/livez` `204`, until that connect gets in. A try in progress at 180 seconds may still succeed, and none begins after it on a refusal; when the last try begun by then is refused, the listener exits `1`, its last line naming the user's public key and the last refusal. A dial that fails for another reason still gets ten tries a second apart, however near the 180 seconds it starts. A reconcile that fails for another reason, or a step after a connect that got in, ends the start at once, and its last line names the step, and the user only when a server refused it. An edge listener (`ENVOY_EDGE_PROJECTS`) only reads the stream: it waits out a refused user, and a grant that refuses that read, the same way, and a stream the server does not hold, a read that times out or any other failure of the read ends its start at once. |
| `NATS_NKEY_SEED` | no | The NATS nkey user seed itself, when `NATS_NKEY_SEED_FILE` is unset. |
| `ENVOY_NATS_SOCKS5_PROXY` | no | A SOCKS5 proxy, as `host:port`, every NATS connection goes through (reconnects included), each server's host name handed to it unresolved. A value that is not `host:port`, or that holds an nkey seed, refuses startup naming the variable, without printing the value; a set proxy also needs `ENVOY_ALLOW_REMOTE_NATS=1`. Unset dials NATS directly. |
| `ENVOY_NATS_REPLICAS` | no | Use a clustered NATS for more than one replica; provision copied buckets with `envoy-infra buckets create` at the same count as the deployment's programs. |
| `ENVOY_STREAM_MAX_BYTES` | no | Size the limit above peak retained bytes, with headroom in NATS's `max_file_store`, because a full stream refuses new messages rather than evicting earlier ones. |
| `ENVOY_NOTIFICATIONS_RETENTION` | no | `limits` (default) leaves deployed retention unchanged. `interest` switches only after the retention durable covers every notification subject, including CI references and session receipts. The session listener creates its build's `keep-to-max-age-g<stream generation>` durable, creates it before raising an older generation, and checks its coverage before later stream updates. It refuses to switch if any subject is not covered. It removes a lower-generation durable only when the new durable covers all its filters. Enable `interest` only after every consumer supports it and the pinned NATS build passes the production-shaped publish, delete, restart, leadership-change, and switch checks (`packages/envoy/scripts/interest-load.sh`). Compare builds by the git commit reported by `/varz`, not the version string alone. On NATS 2.15.4, consumer deletion blocked publishers for up to 16 seconds in the production-shaped test; restarts and leadership changes could stay unhealthy for more than 30 minutes. To roll back, remove `interest` from all listeners, set stream retention to limits, then roll back the binary. Keep the retention durable. |
| `ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL` | no | `true` lets a shared stream-owning listener enable `Nats-TTL` headers on `ENVOY_NOTIFICATIONS` only. The stream must use Limits retention. Unset or `false` leaves the broker's capability unchanged. See [per-message expiry](#per-message-expiry). |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | no | Use with `ENVOY_SENDER_MESSAGE_BURST` as a per-process operational ceiling, not a security boundary, because a caller that writes its own request can choose an uncounted source. |
| `ENVOY_SENDER_MESSAGE_BURST` | no | How many of those messages one session may send at once: a whole number of 1 or more. Unset, it equals the rate. Set with no `ENVOY_SENDER_MESSAGES_PER_MINUTE`, or with a rate of `0`, it refuses startup naming the variable, and so does any other value. |
| `ENVOY_CONSUMER_NAMES` | no | Before enabling `fresh`, provision `envoy_session_consumers`, its sentinel and the completed cutover marker; keep host listeners on `fixed` and check every other listener's grant before converting. |
| `ENVOY_LISTENER_ROLE` | no | `host` for the listener of a host, which connects as the NATS user that host's sessions share (`HostPermissions`); unset otherwise. A host's listener runs fixed names for good and reads no cutover marker, which its user may not read; `ENVOY_CONSUMER_NAMES=fresh` beside it refuses startup naming both, and any other value, a padded one among them, refuses startup naming the variable. Its user holds no stream's create or update, so it owns no stream: its start reads `ENVOY_NOTIFICATIONS` and ends naming it when the server holds none, and it opens only the buckets it finds at `ENVOY_NATS_REPLICAS` copies, so a listener of a user of its own must have made them. For the same reason `ENVOY_SESSION_MAX_AGE` beside it refuses startup naming both: the host's listener adopts the age the session bucket carries. `host:Listener` renders it only under its `hostUser: true` input. |
| `ENVOY_LISTENER_PORT` | no | Defaults to `9020`. |
| `ENVOY_LISTEN_HOST` | no | Defaults to `127.0.0.1`. |
| `ENVOY_LISTEN_FD` | no | An inherited listening TCP socket, by descriptor number, the listener serves on instead of binding, for a process a test harness starts: the harness opens the socket on port 0 and holds the port the kernel chose until the listener serves on it. Not for a container, since Docker cannot pass a host descriptor into one. `ENVOY_LISTEN_HOST` and the listener's `PORT` (which the compose files set from `ENVOY_LISTENER_PORT`), when set, must name the socket's address (`PORT=0` never does); a descriptor that is not a listening TCP socket, or a setting that names another address, refuses startup naming the variable, with nothing bound in its place. The API auth rule below judges the socket's own address. |
| `ENVOY_PROXY_PORT` | no | A second port on the same listen address, with the same IPv6-only or dual-stack mode as the primary socket. Unset, the listener opens no second port. The second port requires a PROXY protocol v1 or v2 TCP header with a peer address. It serves the same routes and applies the same authentication as the main port. Restrict network access to trusted proxies before you enable it. |
| `ENVOY_PROFILE_PORT` | no | The port of the listener's profile server: `net/http/pprof`'s `/debug/pprof/` routes (the index, with `heap` and the other named profiles, `cmdline`, `profile` for a CPU profile, `symbol` and `trace`) on a mux of their own, bound on `ENVOY_LISTEN_HOST`. Unset, no profile server starts. `0` binds a port the kernel chooses, and the start logs the address it bound, for a test. A value outside 0 to 65535 refuses startup naming the variable. Neither the API port nor `ENVOY_PROXY_PORT` serves a profile route. The in-cluster listener's profile port is `6060`: a deployment that serves the listener's profiles sets `ENVOY_PROFILE_PORT=6060`; the listener's Deployment in `infra/gcp` (`dispatch_kube.go`) sets no profile port. The profile server checks no credential, so a deployment must restrict its port to trusted callers with a NetworkPolicy or an equivalent network rule before enabling it. The compose files do not pass it: add it to the `listener` service's environment in an override. `docs/architecture.md` ("Profile server") describes it. |
| `ENVOY_RELAY_LOG` | no | `1` makes the listener write its relay log records: one INFO line `session relay record` at each relay start, run replacement, consumer recreation, forget of frames and relay end, and at each bind of the machine's binding, which a load harness reads (`docs/architecture.md`, "Relay log records"). Unset or `0`, the default, writes none, and the relay's lifecycle logs the lines it logs without the records. Any other value refuses startup naming the variable. The compose files do not pass it: add it to the `listener` service's environment in an override. |
| `ENVOY_TRUSTED_PROXY_RANGES` | no | Trust only proxies that append `<client>,<balancer>` to one `X-Forwarded-For` line, or a caller can choose the address used for its limits. |
| `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION` | no | Enable only where every sender accepts expiry with no dead letter: the listener then keeps a role publish that names no `source_session` where it asks for a keep and no live session holds the role, and such a copy has nobody to notify. |
| `ENVOY_LEGION_KEY_POLICY` | no | `observe` (the default, also when empty) or `enforce`; any other value stops the listener at startup. It decides a publish whose `dedupe_key` begins `legion-`, the Legion daemon's key family: only the daemon's own broker token is allowed to publish under one. `observe` publishes as before and writes `legion_key_policy` and `legion_key_verdict` on the `listener publish` record line; `enforce` refuses every other caller `403` naming `dedupe_key`, which the daemon's outbox retries under the same key. Turn on `enforce` only once an inventory of every deployed daemon and of every listener that writes the stream shows each daemon's publishes recording `legion_key_verdict` `allow`. The compose files do not pass it: add it to the `listener` service's environment in an override. |
| `ENVOY_API_TOKEN` | conditional | Configure a credential for a non-loopback listener unless another boundary protects its port and `ENVOY_API_ALLOW_UNAUTHENTICATED=1` is intentional. |
| `ENVOY_PROOF_ORIGINS` | no | Comma-separated origins the listener is reached at beside `ENVOY_PUBLIC_URL`, such as a second name while its callers move to it. A broker token's DPoP proof may name any of them, or `ENVOY_PUBLIC_URL`'s origin, in its `htu`, and is spent once whichever it names. Each entry is an absolute http(s) URL with no path, query, fragment or user; any other entry refuses startup, naming its position. It belongs to the broker-token settings, so set without `ENVOY_AGENT_SECRETS_URL` it refuses startup naming that variable. |
| `ENVOY_OIDC_ISSUER` | conditional | Set with `ENVOY_OIDC_AUDIENCE` and monitor issuer discovery separately from readiness, because an issuer outage does not prevent readiness. |
| `ENVOY_OIDC_AUDIENCE` | conditional | Audience those tokens must carry (`envoy`). Set with `ENVOY_OIDC_ISSUER` or not at all. |
| `ENVOY_OIDC_ACCOUNTS` | no | `system:serviceaccount:<namespace>:<name>` subjects separated by commas or spaces: the only accounts whose projected tokens the OIDC pair admits. Unset or empty admits every account the issuer signs for, which is any pod of the cluster. A value that names no account (only blanks or commas) refuses startup naming the setting, and so does a comma that leaves an entry empty (a leading or trailing comma, or two in a row), naming which entry. Set without `ENVOY_OIDC_ISSUER` it refuses startup naming the pair it needs, and with an entry of another shape it refuses startup naming the entry; an unlisted account is answered 401 and logged `listener: service-account token rejected` with `reason` `not_listed` and the subject. |
| `ENVOY_OIDC_GOOGLE_AUDIENCE` | conditional | Audience a caller's Google identity token must carry, for a caller on Google Cloud that holds no Kubernetes token (a Cloud Run service). The issuer is Google's, read as `ENVOY_OIDC_ISSUER`'s is: an issuer that does not answer discovery refuses no boot, a roll completes, and a Google identity token is answered `503` until it is read; `/healthz`'s `google` field and `envoy_listener_oidc_issuer_discovered{issuer="google"}` report it as `oidc` and `issuer="cluster"` report the cluster's. Set with `ENVOY_OIDC_GOOGLE_ACCOUNTS` or not at all; half the pair refuses to boot naming the missing one. |
| `ENVOY_OIDC_GOOGLE_ACCOUNTS` | conditional | Service account addresses the Google pair admits, separated by commas or spaces and compared in lower case; the token must name one in its `email` claim with `email_verified` true, so the caller fetches it with `format=full`. An entry that is not an address refuses startup naming it, and so does a comma that leaves an entry empty. A refused token is logged `listener: Google identity token rejected` with its `reason` and, for a token that verifies, the account it names. |
| `ENVOY_DISPATCH_PRINCIPAL` | no | Configure Dispatch's verified service-account identity with its matching `ENVOY_ACCOUNT_TOKEN_FILE` or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`, because a shared bearer does not authorize Dispatch's source or role marks. |
| `ENVOY_ALLOWED_HOSTS` | conditional | List the non-loopback names clients use for an unauthenticated listener; this DNS-rebinding check does not authenticate callers already allowed through the network boundary. |
| `ENVOY_API_ALLOW_UNAUTHENTICATED` | conditional | Set only where another boundary protects the listener's port, because it authenticates no caller and bypasses no trusted-proxy restriction. |
| `ENVOY_EDGE_PROJECTS` | no | Start a full listener first to create the spent-proof bucket, which the edge grant cannot create, and keep the [edge deployment constraints](../README.md#the-edge-listeners-deployment). |
| `ENVOY_WEBHOOKS` | no | Enable a provider with its secret and a NATS credential allowed to publish its lane; custom hub `permissions` are outside the built-in user grants. |
| `ENVOY_GITHUB_WEBHOOK_SECRET` | conditional | Required when GitHub webhooks are enabled. |
| `ENVOY_GITHUB_MENTION_TRIGGER` | no | Defaults to `@legion`. |
| `ENVOY_REVIEWER_APP_ID` | no | Former name of `ENVOY_VERDICT_APP_ID`. The listener reads it only when the current name is unset or blank. A malformed legacy value matches no App and produces a warning. |
| `ENVOY_VERDICT_APP_ID` | with GitHub webhooks | Use the same App id as Dispatch's `DISPATCH_VERDICT_APP_ID`, so both accept `tester` and `architect` runs from the same App. |
| `ENVOY_MERGE_WINDOW_APP_ID` | no | Set to Dispatch's `DISPATCH_APP_ID` and serve that App's webhook to record its commit statuses, and to copy them when `ENVOY_GITHUB_CI_COPIES=on`. |
| `ENVOY_MERGE_BOT_APP_ID` | no | The id of the GitHub App that posts the `merge-bot` runs. Enable only after every listener and Dispatch replica preserves `merge_bot`, and disable before rolling either to a build that drops it, because losing the mark makes a run ordinary and can re-arm a settled head. |
| `ENVOY_CI_LANE` | no | `on` or unset. Read when GitHub webhooks are enabled. With `on`, the listener stores each `workflow_job` delivery, of every action, on the CI lane, `notifications.ci.<owner>.<repo>.workflow_job`, and each `workflow_run` delivery, of every action and whether or not it names a pull request, on `notifications.ci.<owner>.<repo>.workflow_run`, after the run's GitHub-lane envelopes, in `ENVOY_CI_EVENTS`, and creates that stream and ClickHouse's durable `clickhouse-ci` at its start, exactly as their topology row declares them, when the hub lacks them; it never updates a held stream or durable, and logs each way one differs from its row. Of the listener users, only the webhook listener's (`WebhookListenerHostPermissions`, the auth service's `webhook-listener` kind) holds the lane, and only it holds the stream's info and create and the durable's, so under any other user the start ends naming the refused call; a read or create that draws no answer, or the answer "temporarily unavailable" or "no suitable peers", as while the stream has no leader or a hub server restarts, is tried again until the start's 36 s hang guard passes. The row has three replicas, so set it only on a hub of three or more servers. An envelope past the hub's maximum payload is stored as a marker whose payload holds `body_omitted`; a reader skips it or reads that job or run from GitHub. Any other value refuses startup. |
| `ENVOY_GITHUB_CI_COPIES` | no | Before setting `on`, provision both CI streams with `envoy-infra topology`, deploy their grants and Dispatch readers, and upgrade every session-serving listener, including edges, to resolve copy references. |
| `ENVOY_GITHUB_REPOSITORY_RENAMES` | no | Comma-separated `<former owner>/<name>=<current owner>/<name>` pairs. Set the same pairs on webhook and session-serving listeners, including edges. The webhook listener also publishes under the former name; a session listener uses the configured pair to resolve the canonical copy for a former-name subscriber. Spell both repository names as GitHub does. A malformed value refuses startup. Keep the setting in step with the daemon's `repository_renames` in `legion.yaml`. |
| `ENVOY_SLACK_SIGNING_SECRET` | conditional | Required when Slack webhooks are enabled. |
| `ENVOY_WEBHOOK_BODY_BUDGET` | no | The bytes of webhook body the listener holds at once across every webhook route, a positive whole number; defaults to `67108864` (64 MiB). A body is charged as its bytes arrive and held until its handler returns; a delivery that finds no room within its route's wait (Slack 1 s, GitHub 5 s) is answered `503` with `Retry-After: 1`. The start logs the value (`listener webhook body budget: ...`), and any other value refuses startup naming the variable. |
| `ENVOY_ABSENCE_CENSUS` | no | `off`, the default, or exactly `gke,envoy-hub` (either order). Enabled, one listener holds the `census.clock` lease in `envoy_known_sessions` and writes session state under `census.s.<SHA-256 of its id>`, with every write conditional on the clock's last sequence. Only a fresh owner exports the aggregate gauges on `/metrics`; disabled and nonowner processes export only `envoy_absence_census_owner 0` and their per-process refusal counters, `envoy_absence_census_write_refused_total` and `envoy_absence_census_records_refused_total`. Other machine ids keep the window incomplete, and a registry write with `written_at` absent or different from `updated_at` restarts it. Any other setting refuses startup naming the variable. See "Capturing the absence census" below before enabling or using a report. |

For a sender-limit `429`, wait the answer's `Retry-After` before retrying.
Task subagents share their parent's sender count, so size the burst for their combined activity.
Do not assume a role retry is free because its answer says `duplicate`: a stored role forward is charged before that flag is read.
Do not infer a charge from a wake report alone: a failed role keep can return the reservation after reporting a wake.
Each replica keeps its own sender count and a restart refills it, so a configured rate is not a deployment-wide ceiling.
Give the deployment's programs the same replica setting, because concurrent JetStream updates can overwrite a raise.
To lower replicas, lower every program's setting before `nats stream edit <stream> --replicas=<n>`, or a keeper raises them again.
To lower or remove a byte limit, lower or remove every listener's setting before `nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>` (`-1` for none), or a keeper raises it again.
A missing known-session or Legion agent store does not prevent edge startup, so readiness does not establish that those stores are available.
Add a scrape and alert for `envoy_listener_oidc_issuer_discovered{issuer="cluster"} == 0`, because readiness alone does not expose discovery failure.
During signing-key rotation, allow overlap while cached keys can still be used after a failed refresh.
Do not convert session consumers while a non-host listener that cannot read the cutover marker still runs: it can recreate a converted fixed consumer name.
To copy commit statuses, also set `ENVOY_MERGE_WINDOW_APP_ID` and serve that App's webhook.
Before removing unauthenticated access from a broker-only non-loopback listener, inspect `envoy_listener_requests_total{credential="none"}` and `listener: request admitted with no credential` for callers that will be refused.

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

### Rolling out dedicated GitHub CI streams

1. Keep GitHub copying and the existing polling settings unchanged. Expand the hub claims and apply the topology that creates `ENVOY_CI_COPIES` and `ENVOY_CI_RECEIPTS` with their Dispatch consumers. Install the matching broker grants.
2. Roll Dispatch only after both streams and their consumers exist. Check that Dispatch has separate copy and receipt checkpoints and that its `ENVOY_NOTIFICATIONS.dispatch-ci-notifications` consumer can process repair answers. Roll the webhook and session-serving listeners, including edges, with copying still off.
3. Before allowing new copies, check that no old Dispatch pod is pulling `ENVOY_NOTIFICATIONS.dispatch-ci` and that its pending records are no longer needed. The hub operator can then retire that old consumer under the normal hold procedure. Do not delete `ENVOY_CI_COPIES.dispatch-ci`.
4. Run the activation gate. Enable copying only after it passes, then check that a real GitHub delivery advances the copy consumer's acknowledgement floor and Dispatch's applied counter. Keep polling on if either observation is missing.

### Per-message expiry

GitHub CI copies and receipts use their own stream age limits. Leave per-message expiry off for that rollout.

Enable this only on a hub that uses Limits retention. Set `ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true` on the shared listener that owns the stream, not on a host or edge listener. A shared listener refuses startup when the setting requests expiry and the stream does not use Limits retention, or the listener also requests `ENVOY_NOTIFICATIONS_RETENTION=interest`.

Before enabling the capability, review which clients can publish directly. Verify in staging that all stream owners preserve `allow_msg_ttl: true` when they change another field. Keep every stream owner on Limits retention, including after enablement. Deploy compatible owners with publisher stamping off. On the target hub, enable the setting. Read the live stream configuration and confirm `retention: limits` and `allow_msg_ttl: true` before publishers stamp messages.

The broker capability applies to the whole stream. An existing direct publisher can request a lifetime beyond the stream's maximum age (`MaxAge`). On a stream that refuses new messages when full, this can exhaust the byte limit.

To roll back, stop publishers from stamping new messages. Set the listener's flag to `false` or unset it. Keep stream owners that preserve the live capability. NATS 2.15.4 refuses to turn off `allow_msg_ttl` in place. Stopping stamps or rolling back does not shorten the lifetime of messages already stored. They can remain until their own expiry or an authorized operator action. Do not recreate the stream or apply an old full configuration to reverse the setting.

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

## Broker-token validity

Deploy the broker's `valid_for` producer before strict Dispatch and listener readers.
For each introspection flight, a reader uses one deadline: its own monotonic send time plus
`valid_for`, at most eight seconds. The opener, every waiter and every cached use share it.
Proof validation and replay-storage waits consume that duration too.
An answer exhausted during proof work admits nobody: the reader asks the broker once more and
decides the request on that answer, held to its own deadline and to the key the proof verified
against, without checking the proof again. A token revoked meanwhile is refused.
A missing or invalid duration, or an answer exhausted in flight, the one asked for again included,
admits nobody.
The listener answers it `503` whose JSON body names no code and the error `the secrets broker cannot be reached; try again in a minute`, with `Retry-After` the wait the broker's own `503` named, rounded up to whole seconds, or `1` where it named none.
Zero is expired, without a one-request grace.
A passed not-held deadline produces `503 BROKER_UNAVAILABLE` with `Retry-After: 60`.
A live held token still produces `401 MEMBERSHIP_HELD`.
Wire `exp` and `not_held_until` remain descriptive fields, not the listener's local admission clocks.
This does not change the relay socket's separate recheck interval.

The answer cache retains 44,000 answers. The listener's `/metrics` exports
`envoy_listener_broker_token_live_peak` and `envoy_listener_broker_token_cache_capacity`.
The peak counts distinct live-token digests even when the cache has no room for their answers.
Neither gauge has a sample before the spent-proof bucket opens.
Keep capacity at least twice the measured peak. Neither gauge exposes token labels.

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

## Raising the role claims' holder epochs after a restore

Each role claim in `envoy_roles` carries a holder epoch, which only a change of holder raises. A
restore of the role bucket from an older copy can bring back a claim at an epoch below one the
listeners have already answered. After such a restore, and before any listener starts on the
restored store, raise every standing claim with the listener's image and its own NATS settings
(`NATS_URLS`, `ENVOY_MACHINE_ID`, the listener's NATS credential, and `ENVOY_EDGE_PROJECTS` at an
edge). It opens `envoy_roles` alone and creates no bucket or stream:

```bash
envoy-listener raise-holder-epochs
```

It prints one line, `raised <n>; left <m> that a write changed first; left <k> unreadable; failed
<f>`, and exits 0 only when `m`, `k` and `f` are 0. Run it while no listener serves the bucket, as
a restore of the role bucket runs it, after the restore and before any listener starts on the
restored store. A second run raises every claim again, which is safe.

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
| `DISPATCH_NATS_TOKEN_DIR` | Set in `compose/.env` for a file-backed NATS identity and follow [Dispatch's NATS credential](#dispatchs-nats-credential) to preserve rotation through the directory bind. |
| `DISPATCH_APP_CLIENT_ID` | Compose passes the value from `compose/.env` or the shell, but leave it unset to use the App key in `app.json` on the named data volume. |
| `DISPATCH_VERDICT_APP_ID` | Compose uses this value first, else `ENVOY_VERDICT_APP_ID`, else `ENVOY_REVIEWER_APP_ID`, as the listener reads its two names, so use the same App ID for Dispatch and the listener without leading zeros. |
| `DISPATCH_INSECURE_COOKIE` | The tailnet example sets `1` for plain HTTP, but leave it unset if browsers use HTTPS. |

With a nonempty `DISPATCH_APP_CLIENT_ID`, Dispatch ignores `app.json` and runs without an App key because Compose does not pass `DISPATCH_APP_PEM_B64`.

Compose passes `DISPATCH_SIGNIN_*`, `DISPATCH_IDENTITY_HEADER_TRUSTED`, `DISPATCH_NATS_DISABLED` and `ENVOY_TOKEN` without requiring a value or setting a nonempty default.
See the configuration reference for what Dispatch does with these settings.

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

## Dispatch's NATS credential

Set `DISPATCH_NATS_TOKEN_DIR` in `compose/.env` when Dispatch's hub admits its clients through the auth service.
Leave credentials out of `NATS_URLS` when using the token file, so the connection uses the file-backed identity.
Use a token issuer the hub trusts and register Dispatch's principal in the broker's `BROKER_NATS_SERVICES`.

- `DISPATCH_NATS_TOKEN_DIR` is the host directory that holds the token, as the file `token`.
  Compose binds the directory read-only at `/run/dispatch-nats` and sets Dispatch's `NATS_SERVICE_TOKEN_FILE` to `/run/dispatch-nats/token`.
  The directory is Dispatch's alone: it holds only `token` and the writer's temporary files.
  A relative value is resolved from the compose file's directory, `compose/`, as Compose resolves it, in whichever directory the command runs.

- The writer replaces `token` by renaming a fully written new file over it inside that directory, never by writing it in place, which Dispatch could read half-written.
  Compose binds the directory, not the file, since a bind of the file itself would keep the file it found at start.
  For the same reason the directory exists before Dispatch starts, and the writer never removes or recreates it: a bind keeps the directory it found at start.

- The directory sits on a file system that keeps it across reboots and logouts, not a tmpfs such as `/run`, and not `/run/user/<uid>`, which goes at the user's last logout unless lingering is on; or the writer makes it before Docker starts at boot, since Docker's restart policy (`restart: unless-stopped`) also starts Dispatch at boot.
  `DISPATCH_NATS_TOKEN_DIR` names the directory itself, not a symlink that is repointed later: Docker resolves a symlink once, at start.

- Have the writer replace the token more than `natscred.ServiceRenewBefore` before expiry, leaving time for a later-expiring replacement to pass its probe and reconnect.

- The image's `envoy` user has no fixed uid, so use mode 0644 for the token and 0755 for its directory and directories below it.
  A directory above the token's directory is closed to other users of the host, since that directory is what keeps them from the token; the container sees only the directory it binds.
  `scripts/up-dispatch.sh` and the auto-deployer check that some directory above the token's directory, on its real path, has no search (`x`) bit for other users.
  They read mode bits only, so a group or ACL grant is not seen: when the writer and the user who starts Dispatch differ, open that directory to them through a group that holds only those two users.
  The host-side validation cannot establish container access through a remote Docker daemon, another mount namespace, SELinux, ACLs or a conflicting owner or group.
  Check access in the actual container in those cases, because a token the container cannot read prevents a NATS-enabled Dispatch from starting.
  Every link under the token's directory has a relative target with no `..` component, as kubelet's `token -> ..data/token` and `..data -> ..<timestamp>` do.
  In the container the directory sits at another path, so a link with an absolute target, even one into the directory on the host, or with a `..` component can resolve there to nothing or to something else; with no such link, the host resolves `token` as the container does.

- With NATS enabled, check `/healthz` for `"nats": true` after startup and inspect the token writer's replacements before the first token expires.
  Read `/healthz` again after that expiry, to check that the replacements reach Dispatch.

- Run `scripts/up-dispatch.sh` or the auto-deployer instead of a raw Compose start to validate the token directory without printing its value.
  Protect the setting's value even on failure: a pasted token must not reach Docker's bind error.
  A direct `docker compose -f compose/dispatch.compose.yml up -d` runs no such check: a value pasted in place of the directory then appears in Docker's "bind source path does not exist" error and in `docker compose config`.
  `ENVOY_ACCOUNT_TOKEN_FILE` has the same exposure.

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
for such a host: its `buckets` image builds from the whole checkout.
