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
- `compose/single-node.compose.yml` — Envoy on one machine: a JetStream NATS of its own, a
  one-shot `buckets` service that makes the key-value buckets the listener copies
  (`envoy-infra buckets create`, built from this checkout by `compose/buckets.Dockerfile`), and
  the listener, all on loopback, for sessions that need to reach only each other. The site's Envoy
  page ("Running Envoy on one machine") walks through it.
- `compose/dispatch.compose.yml` — the production Dispatch server against an external database
  (`DATABASE_URL`).
- `compose/dispatch.acceptance.compose.yml` — isolated Postgres and Dispatch services for an
  acceptance run of the server with its test hooks, building the image itself from the `dispatchd-test` stage of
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
Except for Slack's `url_verification`, POST requests to `/webhook/github` and `/webhook/slack` return 2xx only after storage acknowledges them.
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

Two releases of Dispatch never serve the database together in this compose deployment:
`docker compose up -d --no-deps dispatch` stops and removes the old container before it starts the
new one, which boots and migrates. That order is this deployer's own, not a rule every deployment
keeps: a deployment that rolls Dispatch instead, running two processes against one database while
it rolls, is supported under the preconditions the server's own guidance names — the same keys
in every process (`DISPATCH_SIGNING_KEY`, or one shared data directory), which the server checks
itself (a process whose keys a live process does not share refuses to start), and every
migration written to leave the release before it able to read and write the schema
([Running more than one process](../../../docs/site/src/content/docs/dispatch/server/processes.md) and the [Dispatch store README](../internal/dispatch/store/README.md)). Migrations `0113`,
`0117` and `20261111210103` are each deployed with no earlier release running, and none is started over any of them again.

Run it continuously in its supervised host service, or use one pass for a
smoke check:

```bash
cd packages/envoy/deploy
scripts/autodeploy.sh --once
```
The health check waits 90 to 180 s, boot migrations and release fills included, for `/healthz` on `127.0.0.1` to answer `200` (so every deploy fails where Dispatch listens on another address alone) with
NATS connected: `"nats": false` fails it, and `"nats": null` (NATS turned off)
passes. Dispatch serves while NATS is down or refuses its credential, so a
`200` alone would keep an image whose NATS connection fails; such an image is
rolled back instead, as it was when Dispatch exited at boot without NATS. A
NATS outage fails the check for the previous image too, so its rollback then
reports that it did not become healthy. After health succeeds, the deployer checks that `/auth/start`
emits exactly `$DISPATCH_SERVER_URL/auth/callback`. It persists the new
`ENVOY_IMAGE_TAG` only after both checks. A pull that fails changes no container.
A deploy that fails after the new image starts restores the previous reference and restarts
only `dispatch`, unless the set of migrations the database has applied changed since the deployer recorded it,
whichever image changed it. The next pass deploys the same image again, with another outage,
until `latest` moves or you stop the deployer.
Before each deploy the deployer reads every version in `schema_migrations` and records, as
`ENVOY_IMAGE_SCHEMA=<ENVOY_IMAGE_TAG>:<max>-<count>-<digest>` in `compose/.env`, the set the
deployed image runs against: the highest version applied, how many are applied,
and the SHA-256 of the versions, ascending, one per line. The last colon separates the image
selector from the schema record, so a selector that includes `@sha256:…` works too. It is the set and not
`max(version)` alone because a migration whose version is below one already
applied, a numbered migration merged after a timestamped one deployed, leaves
the max where it was. The deployer keeps that record until the image reference changes, so a
retry of a failed image compares against the set the previous image ran against,
not the one the failed attempt left. Each retry writes a dump, so copy the first one elsewhere
before ten more attempts. When a deploy fails, it first stops the
failed image and confirms that no `dispatch` container still runs. Then it reads
the versions again, waiting on the advisory lock Dispatch's migration runner
holds, so a migration the failed image left in flight ends before the read. If
the stop or the read fails, or the value differs from the record, it starts
nothing, logs `refusing to roll back to <previous>`, and exits 1. Recovery is then forward: deploy an image
that fixes the failure, or start the failed one by hand once its failure is
understood. Stop the deployer first, or its next pass deploys the failed image again and can stop
it. `compose/.env` still names the previous image: set `ENVOY_IMAGE_TAG` there to the failed one
before any `docker compose up`. Then start it from `packages/envoy/deploy` with
`docker compose -p envoy-dispatch -f compose/dispatch.compose.yml up -d --no-deps dispatch`.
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

The provisioning Job's `envoy-infra topology apply` creates `envoy_private_projects`, and Dispatch binds it and writes the project keys, then the completion marker `synced`.
The services may roll out in any order, but the topology service gets its grant from the auth service, so `envoy-infra topology apply` can create the private-projects row only after the auth service runs this release.
Rerun an apply that failed on that row before the auth service update.
The topology apply must succeed before Dispatch can write the list; if it lags, listeners act as before until their first synced listing, but for one with `ENVOY_STREAMS_OPERATOR_MADE=1`, which is unknown until then.

A listener that is not an edge listener is in one of three states:

- **Absent**: the bucket is missing or has no `synced` key, the listener has never seen a synced listing, and `ENVOY_STREAMS_OPERATOR_MADE` is not `1`.
  The listener acts as before the private projects: no project is private, and no request gets a `503` for want of the list.
  It reports `envoy_private_projects_absent 1` and logs `listener finds no synced list of private projects` at WARN, once at start and once on each change into this state.

- **Unknown**: a read is refused, or a previously synced bucket is missing or unsynced, or another failure leaves no fresh list.
  With `ENVOY_STREAMS_OPERATOR_MADE=1` a missing or unsynced bucket is unknown from the listener's first read.
  The listener answers each broker token's act for a project the token does not name `503 private_projects_unknown`, holds frames that need the list, logs `listener holds no list of private projects it may act on` at WARN every 30 seconds, and reports `envoy_private_projects_unknown 1`.
  A refused read is unknown even before the first synced listing, since the refusal does not say whether the bucket exists.

- **Enforcing**: a read lists the bucket holding `synced`, and the listener holds each broker token to the private projects it names; both gauges read 0.

Before Dispatch writes a complete list there is no list to enforce, so an absent listener exposes what it did before.
A listener that has seen a synced listing treats a later missing or unsynced bucket as unknown, not absent.
That memory is the process's own: a listener that restarts while the bucket is missing starts absent again, but for one with `ENVOY_STREAMS_OPERATOR_MADE=1`.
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
A listener with `ENVOY_NO_SESSION_CONSUMER_GRANT=true`, the one beside Dispatch, reads no bucket either: it takes no broker token, which the setting refuses beside `ENVOY_AGENT_SECRETS_URL`, and relays no session.

### Stored privacy answer

`envoy-infra topology apply` also creates `envoy_privacy_answer`, a bucket with no expiry.
It holds `answer` (`open` while nothing in Dispatch is private and `restricted` otherwise) and reserves the key `session_use_floor` (`bus.SessionUseFloorKey`), which the grants let Dispatch's user alone write.
Every listener reads `answer` from the stream leader every two seconds, edge, static-user and webhook listeners among them, and no Dispatch of this release writes it.
While no answer was ever stored, or it is `open`, a listener delivers Dispatch's items without asking Dispatch.
A missing bucket counts as no stored answer, except with `ENVOY_STREAMS_OPERATOR_MADE=1`: there the listener cannot tell the answer until the topology Job has made the bucket.
While it is `restricted`, Dispatch authorizes each item, and an item waits while no Dispatch answers.
Such an item does not run out where a listener can move it into the [waiting-items store](#waiting-items-store).
Elsewhere it stays where it is and ends at the notification stream's age of 72 hours, also where it is kept for a role.
A listener holds Dispatch's items and answers `503` to a request that needs the answer while the hub refuses the read, while the stored value is no valid answer, once an answer it has read is gone, and once its last read is 30 seconds old.
The `503`'s code is `private_projects_unknown` where it is not known what the request may do, and `authorization_answer_missing` where it is not known who may receive the request's message.
`envoy_privacy_answer_unknown` then reads 1, and the log line `listener holds no privacy answer it may act on` gives the reason, with the name of a bucket that is missing and the step that makes it.
So give every hub the bucket and the grants before you deploy a listener of this release:

1. Update every hub configuration and the NATS auth service to a build with the grants of the [session-access service](../ARCHITECTURE.md#session-access).
   A listener that connects as a static NATS user reads the answer too, and its grant comes from the hub configuration.

2. Run `envoy-infra topology apply`, and check that `envoy_privacy_answer` exists.
   With `ENVOY_STREAMS_OPERATOR_MADE=1` a listener of this release that starts before it holds Dispatch's items and answers `503`, also while every project is public.

3. Reconnect each listener whose grant comes from the auth service, since a connection keeps the grant it opened with.
   Then read each deployed listener's grant and check that it holds the read of the bucket and, unless it is an edge listener or a host's, the subscription of `_INBOX_envoy._privacy_answer.>`.

4. Deploy the listeners, and check that each reports `envoy_privacy_answer_unknown 0`.
   Before any Dispatch process stores `restricted`, every Dispatch process that answers session-access questions must support payload-free issue and event authorization for expired mail.
   An older responder cannot judge those questions, so a mixed deployment leaves identified loss notices waiting.

To go back, follow [Rolling a listener back](#rolling-a-listener-back): no listener goes back while the stored answer is `restricted`.

Until the hub is split into accounts ([The account layout](../infra/docs/nats-hub.md#the-account-layout)), a listener or a host user can have the server store a value of its choice under the key ([Who can change the stored answer](../ARCHITECTURE.md#session-access)).
Each of them already reads every message of Dispatch on the stream.
A host user is shared by the sessions of its host, so split a hub that has one into accounts before you make a project private.
Keep no project private while a listener of the hub runs under a host's user: give each listener a user of its own first.
Before you make a project private, check that the hub's users hold the grants of `natsgrant` and no wider ones: `TestOnlyTheNamedLoginsCanMakeAListenerReadOpen` judges those alone.

#### Rolling a listener back

A listener of this release reads whether anything in Dispatch is private from the key `answer` of the bucket `envoy_privacy_answer`.
While the answer is `open`, or none was ever stored, it delivers Dispatch's items as an earlier listener does.
While it is `restricted`, it asks Dispatch about each item before it gives the item to a session.
An earlier listener reads no answer and asks nobody: it can give a session the text of an issue that the session's credential may not read.

**While the stored answer is `restricted`, roll no listener back below this release.**

1. Read the stored answer on the hub: `nats kv get envoy_privacy_answer answer`.
   Where it is `open`, go to step 3.
   Where there is no bucket or no key, the hub alone does not show that nothing is private, since a key that was lost reads the same as one that was never stored.
   Go to step 3 only where Dispatch shows that every project is public, no person is limited and its row rules are switched off, or where no Dispatch of this deployment ever wrote the answer.

2. Where it is `restricted`, make every project public, lift the limit of every limited person, switch Dispatch's row rules off, and wait until the answer reads `open`.
   Only Dispatch writes the answer, and it keeps `restricted` as long as one of the three stands, so the row rules alone keep it there while everything is public.
   Never write it by hand: Dispatch's items would then reach every session that follows their topic.

3. Let the store of waiting items empty: read `nats stream info KV_envoy_waiting_items` until it holds no message.
   A listener of an earlier release gives none of them back, and they have no expiry, so what is left there stays until a listener of this release runs again.

4. Wait until no message is left that a role's kept lane passed over while its holder could not be given it.
   Do this after step 3, because the store gives a role's message back to that role's lane.
   A lane's cursor lists those messages (`passed`), and an earlier listener drops the list at its first write of the cursor: they then leave the stream with no delivery and no notice.
   While the answer is `open`, a listener of this release delivers or ends each of them within an hour, or within the keep time that its sender asked for.

5. Roll back the listeners, in any order.
   A listener that stays on this release and one that went back can serve one hub at the same time while the answer is `open`.

6. Leave the buckets and the grants of the [session-access service](../ARCHITECTURE.md#session-access) and of the [waiting-items store](#waiting-items-store) in place.
   A listener of this release that runs without the session-access grants holds Dispatch's items, and one without the waiting-items grants stores none of them.

The listeners change no database, so their rollback has no migration to undo.
A rollback of Dispatch leaves the columns of migration `20261229093000_delivery_intents_unanswered` in place.
An earlier Dispatch reads none of them and counts every hour since a post's write toward the 24 or 72 hours of its delivery, so a post that waited longer for a missing answer settles `failed` at once.

On this release an item whose answer is missing does not run out.
A listener moves an item to a session into `envoy_waiting_items` an hour before the 72-hour age of `ENVOY_NOTIFICATIONS`, and a role's copy ten minutes before its window ends: one hour by default for a comment or message, and the third of three one-hour windows for an event.
Within about 30 seconds of the answer's return, the cluster listener that holds its machine id's delivery lease gives the item back, with no new registration or role claim.
An item that no listener could store, because its hub lacks the bucket or the grant, ends at the 72-hour age.
An item that still waits on the stream or a role's lane when the listeners go back stays there, and an earlier listener delivers it if that age or its window has not passed.
Dispatch marks a comment or message that ended so as failed and does not send it again by itself: it needs its normal explicit retry.

### Waiting-items store

`envoy-infra topology apply` also creates `envoy_waiting_items`, which keeps the items whose receivers a listener cannot judge while Dispatch's session-access answer is missing.
A cluster listener with a NATS user of its own moves such an item there before the item's limit, and also stores it for an edge listener that asks.
The one that holds its machine id's delivery lease gives the item back within about 30 seconds of the answer's return.
Where the bucket or a listener's grant is missing, such an item stays where it is and ends at the notification stream's age of 72 hours, also where it is kept for a role.
A listener that runs as its host's NATS user (`ENVOY_LISTENER_ROLE=host`) stores none, and logs one ERROR once the stored privacy answer is `restricted`.
It has three file-backed replicas and no expiry, and at its limit of 4 GiB it refuses new items and drops none.
At 16,823 bytes a second, the rate measured on the notification stream, 4 GiB is about three days of that stream's whole traffic.
The limit bounds disk use, not how long an item may wait.
[Envoy's invariants](../ARCHITECTURE.md#invariants) say how a listener stores, reads and deletes an item, and who else can read one.

A full store is a delivery incident, since a listener cannot acknowledge the source of an item that the store refused.
Restore the session-access answers and let the listener drain the store.
Never purge or delete the store to end an alert ([Waiting-items monitoring](../infra/docs/nats-hub.md#waiting-items-monitoring)).
Alert also when a listener's `envoy_waiting_items_unreachable` stays at 1: it then could not read every item of the store, so an item can wait on after its answer returned.
Alert too when `envoy_session_access_answers_missing_total` keeps rising with the reason `no_answer`: Dispatch then does not answer the listener's questions, and the items wait.
The listener beside Dispatch (`ENVOY_NO_SESSION_CONSUMER_GRANT=true`) does not use the store, since Dispatch's user has no grant on it, and its gauge stays at 0.

The logins of hosts, sessions and daemons must stand in another account than the store before the first project of the hub turns private.
In the store's account, a host's login cannot read, replace or delete an item, but it can have the server store text of its choice under a key that holds no item.
The store then refuses the real item as already stored, and a listener that takes this refusal for "stored" acknowledges the item's source and loses the item.
Such a login can also fill the 4 GiB, and then the store refuses every item.
So neither a message in the store nor its create header shows that a listener wrote it.
A session can do this only where it connects as its host's user: with a login of its own it can neither write a bucket nor ask for a direct get.

Before you deploy a listener of this release, take these steps in this order:

1. Update every hub configuration and the NATS auth service to a build with the waiting-items grants.
   The topology user may create the store only with these grants, so without this step the hub refuses step 2.
   Give each cluster listener a user of its own, since a listener that connects as its host's or Dispatch's user gets none of them.
   An edge listener gets only its own machine's handoff subjects, which need no new route between accounts.
   On a hub without the auth service, the topology identity is a static user whose `permissions` are a copy of `natsgrant.Topology()`: take that copy again.
   The rules of every other static user with `permissions` are the deployment's own, so check that none of them reaches the store.
   Reconnect each listener whose grant comes from the auth service, since a connection keeps the grant it opened with.

2. Make room in the file store of each server, of which the store needs three.
   `fileStore` in the output of `envoy-infra topology list --json` is what the declared stores with a byte limit need on each server.
   This store is 4 GiB of it, plus the tenth that the sum adds for Raft.
   The `maxFileStoreGb` that a clustered hub derives from `streamMaxBytes` covers only the notification stream and 1 GiB of buckets, so set it to hold the declared stores too.
   Set `diskSizeGb` to the size that the disks have: with `streamMaxBytes` and no `diskSizeGb`, the disk size follows `maxFileStoreGb`, so Pulumi would plan to replace the protected StatefulSet and fail.
   Where the disks are too small for that limit, [grow them](#growing-a-clustered-hubs-disks) first.
   Then run `envoy-infra topology apply`.
   It stops at the first stream that the server refuses, and neither makes nor checks the streams after it, so after an error remove the cause and run it again.
   Then run `envoy-infra topology check`, which must report no difference.
   Both commands reach the store while the hub's `accountLayout` is not `containment`, so also at `first-hold`, where the topology user and the store stand in different accounts.
   At `containment` the topology user can neither create nor update the stream, and both commands stop at the first store that they cannot read, so the store must exist before then.
   To check its live configuration there, read `$JS.API.STREAM.INFO.KV_envoy_waiting_items` as `Measure` or as the cluster listener.

3. Set the clustered hub's `waitingItemsMetricsImage` to a digest-pinned Envoy image that contains the metadata collector.
   Install the near-full, old-item and unreadable-metadata rules of `packages/envoy/alerts/delivery.rules.yaml`.
   The deployment supplies the alert policies, their notification destinations and any other thresholds.
   Check that the [waiting-items metrics](../infra/docs/nats-hub.md#waiting-items-monitoring) are scraped, that `envoy_waiting_items_metadata_present` is `1` on exactly one server, and that this server reports an empty store.

4. Deploy the listener only once the grants, the stream and the alerts are live.
   Where the hub sets `accountLayout`, first run `envoy-infra step-read` with the hub's `auth.conf` as its `--expected-render`: it must pass.

The waiting-items, `session_use_floor` and edge-handoff grants change the cloud-config of a VM hub that has a dedicated listener user or a Dispatch user.
Updating such a hub replaces its VM and causes the [documented NATS outage](../infra/docs/nats-hub.md#updating-a-hub).
A host's user gains nothing.
A clustered hub reloads the new grants without a server restart.
Adding or changing the metadata collector, or changing `maxFileStoreGb`, changes the pod template and rolls the pods one at a time.

### Growing a clustered hub's disks

A running pod's volume does not follow `diskSizeGb`, and Kubernetes refuses a change of the volume claim template of a StatefulSet that exists.
So a changed `diskSizeGb` makes Pulumi plan to replace the StatefulSet, and the update fails, since the component protects it.
Expand the volume claims first, and then have Pulumi create the StatefulSet again around the running pods.
In these commands `<n>` is the hub's name.
A volume claim can grow and can never shrink.

1. Read the storage class of the claims, and check that it can expand a volume: the second command must print `true`.

   ```sh
   kubectl -n <namespace> get pvc <n>-js-<n>-0 -o jsonpath='{.spec.storageClassName}'
   kubectl get storageclass <class> -o jsonpath='{.allowVolumeExpansion}'
   ```

2. Expand the three claims, and wait until each one shows the new capacity.

   ```sh
   for i in 0 1 2; do
     kubectl -n <namespace> patch pvc <n>-js-<n>-$i --type merge \
       -p '{"spec":{"resources":{"requests":{"storage":"<size>Gi"}}}}'
   done
   kubectl -n <namespace> get pvc <n>-js-<n>-0 <n>-js-<n>-1 <n>-js-<n>-2
   ```

3. Delete the StatefulSet alone.
   `--cascade=orphan` keeps its pods and claims, and without it the three servers stop.

   ```sh
   kubectl -n <namespace> delete statefulset <n> --cascade=orphan
   ```

   Until step 5 has created the StatefulSet again, no pod that is lost comes back, so take steps 3 to 5 without a pause.

4. Take the StatefulSet out of the stack's state.
   Its URN is the one of type `kubernetes:apps/v1:StatefulSet` that ends in `<namespace>/<n>`.

   ```sh
   pulumi stack --show-urns
   pulumi state unprotect '<urn>'
   pulumi state delete '<urn>'
   ```

5. Set `diskSizeGb` to the new size and `maxFileStoreGb` to the limit that the pods run with, which this command prints.
   Change nothing else, since another limit changes the pod template and restarts the pods in this step.

   ```sh
   kubectl -n <namespace> get pod <n>-0 \
     -o jsonpath='{.metadata.annotations.envoy-infra\.sjawhar\.dev/max-file-store}'
   ```

   `pulumi preview` must plan to create the StatefulSet `<n>` and to change nothing else.
   Then run `pulumi up`: the new StatefulSet is protected again, and it takes over the running pods and their claims.

6. In a later update raise `maxFileStoreGb`, which must stay below `diskSizeGb`, and leave `diskSizeGb` set.
   This update restarts the pods one at a time.

### Restoring Dispatch's database

`envoy_private_projects` and Dispatch's Postgres have separate backups, so a restored database can call a project public that a person has made private since the backup.
The first comparison after the restore makes each such project private again.
A Dispatch that starts on the restored database makes it before it serves a request, unless it logs the third line below.
One that ran through the restore makes it within 10 seconds while NATS answers, or, where another write holds the project locked for longer, as soon as that write has ended.
Keep the bucket as it is during a restore of the database: it is the only record of those projects.

Alert on these three WARN lines, and after a restore read each one:

- `dispatch: restored a private project in the database` names a project that is private again, with `found`, what the restored database said of it: `public`, `no project`, or `private, without its switch`.
  Its owner or an administrator decides whether it stays private.
  Check its people: somebody removed after the backup may be a member again.
  A project found as `no project` was made again empty, and an administrator owns it.

- `dispatch: a private project is missing from the database, and no administrator who has signed in can own it` names a key that Dispatch keeps for a project it could not make again.
  Until an administrator in `DISPATCH_ADMINS` signs in, any full member can create a project under that key, and then sees what Envoy still holds for the old one.

- `dispatch: serving without having compared the list of private projects with the database` gives the `reason`.
  Until the next comparison, that process shows a project as the restored database does.

If the bucket was restored too, from before a project turned private, no store knows of that project: add its key to the bucket by hand with the value `private`, and Dispatch does the rest.
Until a comparison has taken that key up, it also reverses a person who makes the project public.

An SQL statement alone cannot make a project public: the next comparison makes it private again.
Make it public through Dispatch (`PUT /api/v2/projects/{key}/access`), or write its newer `cancelled` row in `project_privacy_preparations` in the same transaction.

### Listener settings

| Var | Required | Notes |
| --- | --- | --- |
| `ENVOY_MACHINE_ID` | yes | Logical machine name used in published metadata and the fixed durable consumer name (`listener-<machine id>`). Pods for the same machine share that consumer; in a leased deployment only the holder receives from it. A space in the ID becomes a hyphen in the name, and a tab, carriage return, line feed, form feed, `.`, `*`, `>`, `/` or `\` is `%` and two hex digits. The listener refuses IDs containing `%`, producing the reserved durable name `listener-ci-repairs`, or producing a durable name longer than the NATS limit of 255 bytes. The fresh naming mode appends `~` and 22 characters to the durable name, so an unescaped ID may be at most 223 bytes. |
| `NATS_URLS` | yes | Comma-separated NATS URLs. A URL after the first that carries a user name or password names its scheme (`nats://`, `tls://`, `ws://` or `wss://`), and a comma in a credential is written `%2C`; otherwise the start refuses the list, naming the URL by its position. |
| `ENVOY_ALLOW_REMOTE_NATS` | yes, for a shared NATS | Set to `1` to reach NATS on another host. Otherwise the listener refuses a non-loopback entry in `NATS_URLS` and names its position. `compose/listener.compose.yml` sets it. Point it only at the intended deployment, because a stream-owning listener can reconcile shared topology. |
| `NATS_NKEY_SEED_FILE` | no | Path to a file holding the NATS user seed. The listener trims its contents and uses it instead of `NATS_NKEY_SEED`. An empty path, an unreadable file or contents that are not a user seed refuses startup. An unreadable file is reported without its path; the listener never logs the seed. With `NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE` set, the listener uses that identity instead, and it refuses startup when a seed setting stands beside it. With none of the four set, it connects without a credential. Startup waits up to 180 seconds for NATS to accept a refused credential, measured from the first attempt. A credential still refused at the end of that wait stops the listener. A connection that gets in but lacks a required grant is a separate case; see [listener startup](../cmd/listener/README.md#start-what-ends-it-and-what-it-waits-out). |
| `NATS_NKEY_SEED` | no | The NATS nkey user seed itself, when `NATS_NKEY_SEED_FILE` is unset. |
| `ENVOY_NATS_SOCKS5_PROXY` | no | A SOCKS5 proxy, as `host:port`, every NATS connection goes through (reconnects included), each server's host name handed to it unresolved. A value that is not `host:port`, or that holds an nkey seed, refuses startup naming the variable, without printing the value; a set proxy also needs `ENVOY_ALLOW_REMOTE_NATS=1`. Unset dials NATS directly. |
| `ENVOY_NATS_REPLICAS` | no | The deployment's replica count, a whole number from 1 to 5; defaults to `1`. A listener that is no host or edge listener creates the `ENVOY_NOTIFICATIONS` stream with this many copies, and raises the stream, unless a newer build last set it, and each key-value bucket it opens but `envoy_private_projects` and `envoy_session_consumers` when it finds fewer, at start (`envoy_known_sessions` excepted) and every 30 seconds after (WARN `envoy nats keeper restored the stream` or `envoy nats keeper raised a bucket`); `envoy-infra buckets` creates the buckets a listener copies, with the count of its `--replicas` or of `ENVOY_NATS_REPLICAS` in its own shell. With `ENVOY_STREAMS_OPERATOR_MADE=1` a listener creates and raises none of these, and Dispatch raises no bucket. A listener also leaves as it is an interest stream that an older build set, until it has created its own retention durable; the listener beside Dispatch never creates one. A single NATS server cannot place more than one copy. If the cluster cannot place the copies, the start logs `ENVOY_NATS_REPLICAS=<n>` and what was refused, stays not ready and tries again. If the grant refuses a raise, it names the stream or bucket and does the same. `legion_agents` and `envoy_merge_state` are exceptions: they open in the background and hold up no readiness. An account with no limits tier for that many copies ends the start ([what ends it](../cmd/listener/README.md#start-what-ends-it-and-what-it-waits-out)). The listener state bucket `envoy_listener` is an exception too: where the grant refuses its raise, the listener delivers without a lease and becomes ready. Then run one pod for the machine id, repair the grant, and restart that pod before you add another ([no-lease mode](../cmd/listener/README.md#without-the-grant-no-lease-mode)). Any other value refuses startup naming the variable. Set the same value for every listener of the deployment, and for Dispatch, which uses it for its webhook redelivery bucket alone: JetStream's stream update has no compare-and-swap, so a listener's start with a lower or unset value can put the old copies back until the next 30-second pass. Lowering is `nats stream edit <stream> --replicas=<n>` after every program's value is lowered, or the next pass raises it back. The compose files do not pass it: add it to the `listener` and `dispatch` services' environment in an override. |
| `ENVOY_STREAM_MAX_BYTES` | no | The `ENVOY_NOTIFICATIONS` stream's byte limit, a positive whole number of bytes. A full stream refuses new publishes rather than evicting older messages to make room. The sender gets an error it can retry, `stream ENVOY_NOTIFICATIONS is full: nats: maximum bytes exceeded`: a GitHub webhook is answered 503 and logged `github publish failed`, and Dispatch's redelivery sweep has GitHub send it again, where it came from the App's own webhook, on a doubling backoff, until GitHub records an OK attempt for it, 72 hours have passed since the first failed attempt the sweep saw, or GitHub answers 404 ([Webhook redelivery](../../../docs/site/src/content/docs/dispatch/server/webhook-redelivery.md)); Dispatch's outbox retries its event; `/v1/messages/send` and `/v1/messages/publish` answer `503` with `Retry-After: 1` and the body `envoy: the message bus refused the message because its stream is full: stream ENVOY_NOTIFICATIONS is full: …`, recorded with the outcome `stream_full` (not `bus_unavailable`, since the bus answered), except for a message to a role, whose answer depends on the role's holder. nats-server v2.15.1 keeps no id of a message the full stream refused, so a retry under that id is refused the same way while the stream is full and stored once it has room, with no operator step. Size the limit above the peak retained bytes, with headroom, and leave the NATS server's `max_file_store` room for it. Unset creates the stream with no limit and keeps a deployed one; set, each listener that raises the stream's copies (`ENVOY_NATS_REPLICAS`, with its exceptions) also raises a smaller limit, or none, to it at start and every 30 seconds, and never lowers a deployed one, so a raise of a full stream (`nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>`) stands. With `ENVOY_STREAMS_OPERATOR_MADE=1` a listener sets and raises no limit. Any other value refuses startup naming the variable. A limit that the server has no room for keeps the start waiting, not ready. A limit above the account's own, or none where the account requires one, ends the start ([what ends it](../cmd/listener/README.md#start-what-ends-it-and-what-it-waits-out)). Set the same value for every listener of the deployment: listeners with different limits do not fight, and the largest stands. Lowering or removing one is `nats stream edit ENVOY_NOTIFICATIONS --max-bytes=<n>` (`-1` for none) after every program's value is lowered or removed. |
| `ENVOY_NOTIFICATIONS_RETENTION` | no | `limits` (default) leaves deployed retention unchanged. `interest` switches only after the retention durable covers every notification subject, including CI references and session receipts. The session listener creates its build's `keep-to-max-age-g<stream generation>` durable, creates it before raising an older generation, and checks its coverage before later stream updates. It refuses to switch if any subject is not covered. With `ENVOY_STREAMS_OPERATOR_MADE=1` the switch sends no stream update: the listener still creates the retention durable and deletes the lower generations' durables its own covers, and the stream keeps the retention its maker gave it. It removes a lower-generation durable only when the new durable covers all its filters. Enable `interest` only after every consumer supports it and the pinned NATS build passes the production-shaped publish, delete, restart, leadership-change, and switch checks (`packages/envoy/scripts/interest-load.sh`). Compare builds by the git commit reported by `/varz`, not the version string alone. On NATS 2.15.4, consumer deletion blocked publishers for up to 16 seconds in the production-shaped test; restarts and leadership changes could stay unhealthy for more than 30 minutes. To roll back, remove `interest` from all listeners, set stream retention to limits, then roll back the binary. Keep the retention durable. |
| `ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL` | no | `true` lets a shared stream-owning listener enable `Nats-TTL` headers on `ENVOY_NOTIFICATIONS` only. The stream must use Limits retention. Unset or `false` leaves the broker's capability unchanged. With `ENVOY_STREAMS_OPERATOR_MADE=1` the listener enables and checks nothing: the stream keeps the capability its maker, the hub's session listener, gave it. See [per-message expiry](#per-message-expiry). |
| `ENVOY_STREAMS_OPERATOR_MADE` | no | `1` where steps outside this listener make the hub's streams and buckets: the listener's start then reads `ENVOY_NOTIFICATIONS` and each bucket it opens and makes, raises or reconciles none, runs no keeper, leaves the session and merge-state buckets' ages as their maker set them, and sends no stream update for `ENVOY_NOTIFICATIONS_RETENTION=interest` or `ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true`, though for the first it still makes the retention durable, a consumer. A missing store stops the start, or the open that needs it, naming the store and the step that makes it: the topology Job (`envoy-infra topology apply`) for a store of the topology table, such as `ENVOY_CI_EVENTS` and the merge-state bucket `envoy_merge_state`; `envoy-infra buckets create` for a bucket the listener copies, which the listener waits for as it does with the setting unset; and for every other store, `ENVOY_NOTIFICATIONS` among them, a restart of the hub's session listener (`envoy-nats-listener`), whose start makes it, or, where this listener makes that store with the setting unset, the setting's removal. The delivery lease's bucket `envoy_listener` is of that table too, but its absence does not end the start: the pod stays up and not ready, names the Job at ERROR at each try, and tries again after 1 to 30 seconds. A listener that serves while it waits for a store other than a copied bucket logs that line when the wait starts and again at least every minute until the store is there. `0` or unset makes and reconciles them; any other value refuses startup naming the variable. Leave it unset on the hub's session listener. |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | no | How many messages one agent session may send through this listener in a minute, `/v1/messages/send` and `/v1/messages/publish` together: a whole number from 0 to 60000. Unset, blank or `0` sets no limit. [The sender limit](../../../docs/site/src/content/docs/dispatch/envoy.md#the-sender-limit) says who is counted, what a message costs, how a refusal reads and what the start log says. Any other value refuses startup naming the variable and the value. |
| `ENVOY_SENDER_MESSAGE_BURST` | no | How many of those messages one session may send at once: a whole number of 1 or more. Unset, it equals the rate. Set with no `ENVOY_SENDER_MESSAGES_PER_MINUTE`, or with a rate of `0`, it refuses startup naming the variable, and so does any other value. |
| `ENVOY_CONSUMER_NAMES` | no | `fixed` (the default) uses `s-<session id>` and `listener-<machine id>`. `fresh` gives each creation a new `<prefix>~<random>` name with 22 random characters and keeps its selection record in `envoy_session_consumers`. Fresh mode refuses consumer calls (`503 consumer_error`) until that bucket, its sentinel and the completed cutover marker exist. While starting over missing or invalid selection state, `/healthz` answers `503 not_ready` with `bucket`, `reason` and, when applicable, `key`; once serving it reports lost selection state as `degraded`. The startup log records changes to the sentinel and logs the selected mode in `consumer_names` and the raw `ENVOY_STREAMS_OPERATOR_MADE` setting in `streams_operator_made`. `/healthz` also reports `consumer_names`, or `UNKNOWN` with `consumer_names_unknown` if the active pod cannot read the durable. In fixed mode, the listener checks the cutover marker before consumer calls or durable creation or subscription, at startup and again after reconnect; with `ENVOY_NO_SESSION_CONSUMER_GRANT=true` or `ENVOY_LISTENER_ROLE=host` it reads no marker. A converted bucket stops a fixed listener. At startup, a failed read keeps the start waiting and registrations get `503 service starting`; after a reconnect, they get `503 consumer_error` until a read succeeds, except that a missing bucket or a read refused by the grant counts as no marker. The listener beside Dispatch stays `fixed` until its user's grant reads the bucket: with `ENVOY_NO_SESSION_CONSUMER_GRANT=true` the settings refuse `fresh`, and without it a refused read of the durable keeps the start not ready. Before converting, ensure that the listener beside Dispatch can read the bucket and runs without `ENVOY_NO_SESSION_CONSUMER_GRANT`; otherwise it can recreate the fixed durable. See [consumer naming modes](../consumernames/README.md#the-two-modes). |
| `ENVOY_LISTENER_ROLE` | no | `host` for the listener of a host, which connects as the NATS user that host's sessions share (`HostPermissions`); unset otherwise. A host's listener runs fixed names for good and reads no cutover marker, which its user may not read; `ENVOY_CONSUMER_NAMES=fresh` beside it refuses startup naming both, and any other value, a padded one among them, refuses startup naming the variable. Its user holds no stream's create or update, so it owns no stream: its start reads `ENVOY_NOTIFICATIONS` and ends naming it when the server holds none, and it opens only the buckets it finds at `ENVOY_NATS_REPLICAS` copies, so a listener of a user of its own must have made them. For the same reason `ENVOY_SESSION_MAX_AGE` beside it refuses startup naming both: the host's listener adopts the age the session bucket carries. `host:Listener` renders it only under its `hostUser: true` input. |
| `ENVOY_NO_SESSION_CONSUMER_GRANT` | no | `true` for a listener whose NATS user holds none of the session consumers' calls and no read of their selection bucket, as Dispatch's user (`natsgrant.Dispatch`) holds none; `false`, empty or unset otherwise, and any other value refuses startup naming the variable. Such a listener sends none of those calls, each of which its hub would refuse and both sides would log at ERROR: it answers every registration `503 no_grant` with no call, runs no takeover pass, holds no copy for a session's consumer, sends no request for ClickHouse's durable, deletes no consumer of a session its reaper takes (it still deletes the session's record), relays no session and lists no consumers when it gains its durable binding, writes no session's consumer filter after an unsubscribe or a role takeover (answering as a refused write answers), and reads no cutover marker at its start or at a reconnect, running fixed names as a refused read would have it. A role claim through it keeps the machine the session's record names and writes that machine on its interest row too, so the session's own listener goes on relaying it and holding its messages. It reads no list of private projects either, so it may take no broker token. `ENVOY_CONSUMER_NAMES=fresh`, `ENVOY_EDGE_PROJECTS` and `ENVOY_AGENT_SECRETS_URL` beside it each refuse startup naming both variables. Set it only while the user's grant holds none of those calls: a grant that gains the bucket's read, as Dispatch's fresh-names change gives Dispatch's user, needs the marker read, so that change unsets it. `gcp:Dispatch` renders it on the dispatch-listener. A listener build older than the variable ignores it. |
| `ENVOY_LISTENER_PORT` | no | Defaults to `9020`. |
| `ENVOY_LISTEN_HOST` | no | Defaults to `127.0.0.1`. |
| `ENVOY_LISTEN_FD` | no | An inherited listening TCP socket, by descriptor number, the listener serves on instead of binding, for a process a test harness starts: the harness opens the socket on port 0 and holds the port the kernel chose until the listener serves on it. Not for a container, since Docker cannot pass a host descriptor into one. `ENVOY_LISTEN_HOST` and the listener's `PORT` (which the compose files set from `ENVOY_LISTENER_PORT`), when set, must name the socket's address (`PORT=0` never does); a descriptor that is not a listening TCP socket, or a setting that names another address, refuses startup naming the variable, with nothing bound in its place. The API auth rule below judges the socket's own address. |
| `ENVOY_PROXY_PORT` | no | A second port on the same listen address, with the same IPv6-only or dual-stack mode as the primary socket. Unset, the listener opens no second port. The second port requires a PROXY protocol v1 or v2 TCP header with a peer address. It serves the same routes and applies the same authentication as the main port. Restrict network access to trusted proxies before you enable it. |
| `ENVOY_PROFILE_PORT` | no | The port of the listener's profile server: `net/http/pprof`'s `/debug/pprof/` routes (the index, with `heap` and the other named profiles, `cmdline`, `profile` for a CPU profile, `symbol` and `trace`) on a mux of their own, bound on `ENVOY_LISTEN_HOST`. Unset, no profile server starts. `0` binds a port the kernel chooses, and the start logs the address it bound, for a test. A value outside 0 to 65535 refuses startup naming the variable. Neither the API port nor `ENVOY_PROXY_PORT` serves a profile route. The in-cluster listener's profile port is `6060`: a deployment that serves the listener's profiles sets `ENVOY_PROFILE_PORT=6060`; the listener's Deployment in `infra/gcp` (`dispatch_kube.go`) sets no profile port. The profile server checks no credential, so a deployment must restrict its port to trusted callers with a NetworkPolicy or an equivalent network rule before enabling it. The compose files do not pass it: add it to the `listener` service's environment in an override. `docs/architecture.md` ("Profile server") describes it. |
| `ENVOY_RELAY_LOG` | no | `1` makes the listener write its relay log records: one INFO line `session relay record` at each relay start, run replacement, consumer recreation, raise of a relay's boundary, forget of frames and relay end, and at each bind of the machine's binding, which a load harness reads (`docs/architecture.md`, "Relay log records"). Unset or `0`, the default, writes none, and the relay's lifecycle logs the lines it logs without the records. Any other value refuses startup naming the variable. The compose files do not pass it: add it to the `listener` service's environment in an override. |
| `ENVOY_TRUSTED_PROXY_RANGES` | no | Comma-separated CIDRs of the proxies whose `X-Forwarded-For` the listener reads its caller from, such as an internal Application Load Balancer's proxy-only subnet; each is written as the network it names, none is `/0` and none is an IPv4-mapped IPv6 prefix, or the listener refuses to start, naming the entry's position. From a peer in them, the caller is the second-to-last entry of the one `X-Forwarded-For` line, the client the proxy appended, an IPv6 client by its /64; entries left of it choose nothing. That address is the caller record's `peer` and the broker-token check's per-address bucket. A `/v1` request from such a peer without that line gets `400`, logged as `listener: request from a forwarding proxy without the address it forwards`. A `/v1` request from such a peer without a broker token that verifies (no credential, the `ENVOY_API_TOKEN` bearer, an identity token, or a broker token the broker refuses) gets `401`, counted in `envoy_listener_proxy_refusals_total{path}` and logged as `listener: request through a trusted proxy without a broker token` with its forwarded `caller`, the class it `presented` and the `reason`, since every machine that reaches the proxy reaches the listener through it; a peer outside the ranges is served as before. A body-less request from such a peer that a route answers `503` gets its DPoP proof back, so the balancer's one retry of it is served. Unset, a listener that is no edge trusts no proxy, and every caller is its connection's address or, on `ENVOY_PROXY_PORT`, the one that the PROXY header names; an edge listener (`ENVOY_EDGE_PROJECTS`) trusts Google's front ends whether this is set or not. The boot line `listener API forwarding proxies:` names the ranges read. Every listener keeps an idle client connection open for 650 seconds, above the 600 seconds such a balancer keeps one to a backend. |
| `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION` | no | Set to `1` for older daemons that publish without `source_session`. If there is no live holder or successful handoff, an otherwise eligible publish without a `dispatch_post` or a `keep_for` can be kept for one hour and answered `202`. The listener skips the stopped-agent handoff for such a publish unless it explicitly requests one. Unset, an otherwise eligible publish with no live holder, successful handoff, source session, Dispatch post or keep time (`keep_for`) gets `404` with nothing kept. A publish with a `dispatch_post`, or one of Dispatch's with a `keep_for`, is kept either way. |
| `ENVOY_LEGION_KEY_POLICY` | no | `observe` (the default, also when empty) or `enforce`; any other value stops the listener at startup. It decides a publish whose `dedupe_key` begins `legion-`, the Legion daemon's key family: only the daemon's own broker token is allowed to publish under one. `observe` publishes as before and writes `legion_key_policy` and `legion_key_verdict` on the `listener publish` record line; `enforce` refuses every other caller `403` naming `dedupe_key`, which the daemon's outbox retries under the same key. Turn on `enforce` only once an inventory of every deployed daemon and of every listener that writes the stream shows each daemon's publishes recording `legion_key_verdict` `allow`. The compose files do not pass it: add it to the `listener` service's environment in an override. |
| `ENVOY_API_TOKEN` | conditional | Required when the listen address (`ENVOY_LISTEN_HOST`, or the `ENVOY_LISTEN_FD` socket's) is not loopback and neither the OIDC pair, the Google pair nor the broker-token settings (`ENVOY_AGENT_SECRETS_URL` and the settings beside it) are set; matching bearer token for Listener API requests. Empty no longer opens `/v1` while the OIDC pair or the Google pair is set. Each request it admits is counted as `credential="shared_token"` in `envoy_listener_requests_total` and logs `listener: request admitted on the shared token` at most once a minute for each caller address, naming the route, the address and the caller's `user_agent` and how many admissions from that address it `held` since its last line. |
| `ENVOY_PROOF_ORIGINS` | no | Comma-separated origins the listener is reached at beside `ENVOY_PUBLIC_URL`, such as a second name while its callers move to it. A broker token's DPoP proof may name any of them, or `ENVOY_PUBLIC_URL`'s origin, in its `htu`, and is spent once whichever it names. Each entry is an absolute http(s) URL with no path, query, fragment or user; any other entry refuses startup, naming its position. It belongs to the broker-token settings, so set without `ENVOY_AGENT_SECRETS_URL` it refuses startup naming that variable. |
| `ENVOY_OIDC_ISSUER` | conditional | OIDC issuer whose projected service-account tokens authenticate to `/v1` beside `ENVOY_API_TOKEN`. Set with `ENVOY_OIDC_AUDIENCE` or not at all; half the pair refuses to boot naming the missing one. An issuer that does not answer discovery refuses no boot: the listener starts and serves, reads the issuer's discovery document in the background (at once, then again 5 to 30 seconds after each failure, logging `oidc: discover the issuer` at ERROR at most once a minute) and when a token needs it, and until it has read it answers a projected token `503` with `Retry-After: 1`, never `401`, while the shared token, `/healthz`, `/metrics` and the webhooks are served. A request waits for the discovery document and then the key set at most 4 seconds together, inside its 10-second write deadline and below Dispatch's 5-second call window; past that, a token with sound claims gets the same `503` (one its own claims refuse, such as for another audience or expired, still gets `401`), and a read it started carries on and is kept for the next request. That `503` carries the code `identity_unchecked`, and Dispatch's client makes the call again on its identity token after the `Retry-After` while that wait fits in what is left of its 5-second window. When the cached key set is older than 15 minutes, by less than a minute, a token whose key it holds is answered from it at once while the set is read again in the background; an older set is read again first. So for a request that waits, while the issuer answers within its wait, a key the issuer has withdrawn is accepted for at most 16 minutes after the last good read. A request whose 4-second wait ends before the read of an older set lands is answered from the cached set until that read lands, at most 10 seconds later. A request whose client has hung up or half-closed, other than a session's stop or unsubscribe, is not answered from a set older than 16 minutes; younger sets answer it as they answer any request. While the issuer fails, the cached set answers the keys it holds. After a failed read of the key set, no other read is made for 5 seconds: tokens whose key the cached set holds are answered from it meanwhile. During a key rotation, a token signed by a key the listener has not yet read waits for the read under way, or gets the `503` for 5 seconds after that read failed and is then looked for again. When a read that a key id missing from the cached set prompted succeeded without that key less than a minute ago, the token is a `401` until the next such read, at most a minute after that one. So a roll completes while the issuer cannot be read (a wrong value, an issuer that is down, a pod with no egress to it), and every projected-token caller then gets that `503`: `/healthz`'s `oidc` field reads `false` and `envoy_listener_oidc_issuer_discovered{issuer="cluster"}` reads `0` until the listener has read it, `true` and `1` after, and neither decides `/healthz`'s status. Nothing this repository renders scrapes the listener's `/metrics`, so the deployment that runs the listener adds that scrape and an alert on the gauge reading `0`; without them nothing shows this state. |
| `ENVOY_OIDC_AUDIENCE` | conditional | Audience those tokens must carry (`envoy`). Set with `ENVOY_OIDC_ISSUER` or not at all. |
| `ENVOY_OIDC_ACCOUNTS` | no | `system:serviceaccount:<namespace>:<name>` subjects separated by commas or spaces: the only accounts whose projected tokens the OIDC pair admits. Unset or empty admits every account the issuer signs for, which is any pod of the cluster. A value that names no account (only blanks or commas) refuses startup naming the setting, and so does a comma that leaves an entry empty (a leading or trailing comma, or two in a row), naming which entry. Set without `ENVOY_OIDC_ISSUER` it refuses startup naming the pair it needs, and with an entry of another shape it refuses startup naming the entry; an unlisted account is answered 401 and logged `listener: service-account token rejected` with `reason` `not_listed` and the subject. |
| `ENVOY_OIDC_GOOGLE_AUDIENCE` | conditional | Audience a caller's Google identity token must carry, for a caller on Google Cloud that holds no Kubernetes token (a Cloud Run service). The issuer is Google's, read as `ENVOY_OIDC_ISSUER`'s is: an issuer that does not answer discovery refuses no boot, a roll completes, and a Google identity token is answered `503` until it is read; `/healthz`'s `google` field and `envoy_listener_oidc_issuer_discovered{issuer="google"}` report it as `oidc` and `issuer="cluster"` report the cluster's. Set with `ENVOY_OIDC_GOOGLE_ACCOUNTS` or not at all; half the pair refuses to boot naming the missing one. |
| `ENVOY_OIDC_GOOGLE_ACCOUNTS` | conditional | Service account addresses the Google pair admits, separated by commas or spaces and compared in lower case; the token must name one in its `email` claim with `email_verified` true, so the caller fetches it with `format=full`. An entry that is not an address refuses startup naming it, and so does a comma that leaves an entry empty. A refused token is logged `listener: Google identity token rejected` with its `reason` and, for a token that verifies, the account it names. |
| `ENVOY_DISPATCH_PRINCIPAL` | no | Dispatch's verified service account: a `system:serviceaccount:<namespace>:<name>` subject the OIDC pair admits, or a service account address the Google pair admits. A listener Dispatch sends through must name it, and Dispatch must present its own identity (`ENVOY_ACCOUNT_TOKEN_FILE`, or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` on Google Cloud), or Dispatch sends no direct message through the listener's send route; a message to a session that no store of the listener knows still goes, since Dispatch publishes it on the session's subject itself (`queueForUnknownSession`). Only that principal may send the source `dispatch`, which every Dispatch send carries, or `role` on `/v1/messages/send`, `dispatch_post` on `/v1/messages/publish`, or `keep_for` on either; a Legion daemon's own broker token may also send `keep_for`, of at most one hour, on a role publish to a role of its own project on `/v1/messages/publish`, which makes no publish Dispatch's own. On `/v1/messages/send` a daemon's `keep_for` with no `role` is refused `400` naming `keep_for`; one whose `role` is another project's, or whose keep time is past the hour, is refused naming `keep_for` (`403`, `400`), since the keep time is read first; and one within both is refused `403` naming `role`. Other callers receive `403` naming the field. If this value is unset, all callers but a Legion daemon's token for `keep_for` receive that refusal for each of them. Source `github` is refused `400` naming `source` from every caller, on `/v1/messages/send` and `/v1/messages/publish` alike, and `/v1/messages/publish` refuses source `dispatch` with `400` naming `source` on every topic but for this principal's publish that carries `dispatch_post` or `keep_for`. A refused send's `listener send` line records its source. A role-marked send follows the [Listener API's send contract](../docs/architecture.md#listener-api). Dispatch retries the same pending message or comment mention after `404 role_not_kept`, within an hour of the attempt's creation. A value of neither shape, or one no configured identity pair admits, prevents startup. The start-up log's `listener role marks:` line names this principal as the one caller whose send may carry `role` and source `dispatch`, or no caller while this value is unset. |
| `ENVOY_ALLOWED_HOSTS` | conditional | Comma-separated host names or addresses (no port) an unauthenticated listener serves `/v1` to beside loopback; required for each name clients reach it by when the listener requires no credential (no `ENVOY_API_TOKEN`, no OIDC or Google pair, and no broker-token settings, or a loopback address or `ENVOY_API_ALLOW_UNAUTHENTICATED=1` beside them) and they do not dial loopback. Any other `Host` gets a JSON 421. Unused when a credential is required. Each request such a listener admits with no broker token is counted as `credential="none"` in `envoy_listener_requests_total` and logs `listener: request admitted with no credential` at most once a minute for each caller address, naming the route, the address (`remote`), the caller's `user_agent` (its first 256 bytes) and how many admissions from that address it `held` since its last line. The admissions an address held after its last line are reported in one more line, marked `idle: true`, which is no admission itself, and the address is then forgotten. That line is written only when a new warning line from any caller arrives at least two minutes after the address's last line and at least a minute after the listener last looked for quiet addresses: two to three minutes after the address's last line while other callers' lines keep arriving, and not before the next new line while none does. So the lines without `idle` and the `held` counts of every line add up to each caller's admissions, once that line is written. Such a listener with no broker settings serves a request that presents a broker token unverified, counted as `credential="none_broker_token"`, and logs `listener: request admitted with a broker token this listener does not verify` in the same way. |
| `ENVOY_API_ALLOW_UNAUTHENTICATED` | conditional | Set to `1` to serve `/v1` to a caller that presents no credential on a listener whose address is not loopback and that takes no `ENVOY_API_TOKEN`, OIDC pair or Google pair. Without it such a listener refuses to start, unless its only credential is the broker token (`ENVOY_AGENT_SECRETS_URL` and the settings beside it): then it starts and serves no `/v1` request that presents no broker token it verifies. Such a request gets `401` (or `415` first, where it carries a body that is not JSON), whatever its `Authorization` header or `Host`, as a request through a trusted proxy does, and the boot line reads `listener API hosts: any (a credential is required…)`. Each such `401` from a peer outside `ENVOY_TRUSTED_PROXY_RANGES` for a request that presents no DPoP token is counted in `envoy_listener_direct_refusals_total{path}` and logged as `listener: request refused without a broker token`, at most once a minute for each caller address, as the admissions above are, naming the route, the class of what the request `presented` (in the trusted proxy's line's words), the address and the `user_agent`; a DPoP token the broker refuses logs `listener: broker token rejected` instead. With the flag, a listener that takes broker tokens verifies each one presented and serves every other request as `credential="none"`. Set it only where something else fences the listener's port, because the flag itself admits every caller that reaches the port. The clustered hub's tailnet-only session listener (`envoy-infra:gcp:ClusteredNatsHub`'s `tailnet.listener` with no `clientNamespaces`) is the deployment that runs this way: it binds `0.0.0.0` in a pod of its own, and its NetworkPolicy admits TCP 9020 from the tailnet entry's pods alone. There that NetworkPolicy is what decides who may call `/v1`: the `Host` check admits a loopback name or address beside the names `ENVOY_ALLOWED_HOSTS` holds, so it stops a page that rebinds its own name and not a caller the policy already admits. On a listener without the broker-token settings the flag decides nothing more; on one with them it decides whether a caller that presents no broker token is served. A hub listener that pods of the cluster reach sets the OIDC pair with `ENVOY_OIDC_ACCOUNTS` instead. Before removing the flag from a listener that takes broker tokens, read `envoy_listener_requests_total{credential="none"}` and the `listener: request admitted with no credential` lines: every caller they name gets `401` once it is gone. After, `envoy_listener_direct_refusals_total` and the `listener: request refused without a broker token` lines name each caller still refused. |
| `ENVOY_EDGE_PROJECTS` | no | Project keys, separated by commas or white space, that make this listener the edge listener of those projects: it needs a NATS user with the edge listener's grant for them (`natsgrant.Edge`; the infra README's "Permission sets"), names every inbox under its machine's prefix, opens no role lane, keeps no role message for a role's next holder and publishes no Legion wake report, and its `/v1` admits only a broker token of those projects. That grant denies Dispatch's lane and GitHub's lane, as every listener's grant does but Dispatch's and the webhook listener's. A key that is not a project key, a key named twice or more than 16 keys refuses startup naming the variable. In edge mode `ENVOY_MACHINE_ID` may hold no wildcard, white space or control character: any other refuses startup with `edge listener grant refused`, naming both variables. A dotted id, such as a fully qualified host name, is taken: the edge's inbox prefix and relay receipts spell each dot as `%2E`, as its durable does. The interest, role, session and spent-proof buckets must exist at the deployment's copy count before the edge starts, since its grant creates and raises none. No edge pod serves a session until the relay's check of each frame's topic is in its build; the same check holds each frame its relay sockets forward ([`relay_socket.go`](../cmd/listener/relay_socket.go)). Unset or empty, the listener is no edge listener; a set value that names no project, such as a lone comma, refuses the start, naming the variable. [`project_scope.go`](../cmd/listener/project_scope.go) holds what it admits and refuses, and the settings it refuses to start beside; [the edge listener's deployment](../README.md#the-edge-listeners-deployment) says what its deployment must hold. |
| `ENVOY_WEBHOOKS` | no | Comma-separated enabled webhook providers. Without `github` the listener opens no CI store and publishes no CI settlements. With `github` the listener publishes GitHub's lane (`notifications.github.>`). Besides Dispatch's user and a `permissions` user whose rules allow it, two kinds of NATS user may publish on it directly: on a NATS whose users envoy-infra renders, a `listenerMachineId` user with `githubWebhook: true`; on a hub whose NATS auth service admits the listener, a `webhook-listener` entry of `BROKER_NATS_SERVICES`. On such a NATS, those publishes are refused under any other user (`packages/envoy/infra/docs/nats-hub.md`). |
| `ENVOY_GITHUB_WEBHOOK_SECRET` | conditional | Required when GitHub webhooks are enabled. |
| `ENVOY_GITHUB_MENTION_TRIGGER` | no | Defaults to `@legion`. |
| `ENVOY_REVIEWER_APP_ID` | no | Former name of `ENVOY_VERDICT_APP_ID`. The listener reads it only when the current name is unset or blank. A malformed legacy value matches no App and produces a warning. |
| `ENVOY_VERDICT_APP_ID` | with GitHub webhooks | Required unless the former name is set. The listener accepts `tester` and `architect` runs only from this App, excludes its check suites, and excludes `legion-verdict` runs from every App. The value must be a positive whole number with no leading zero. Set Dispatch's `DISPATCH_VERDICT_APP_ID` to the same id. Regardless of this setting, the listener and Dispatch's CI reconcile record suites only from GitHub Actions (App 15368) or suites with no App id. The listener uses the suite's `app.id` from the signed body, not the delivery headers. Check runs from other Apps still enter the record. |
| `ENVOY_MERGE_WINDOW_APP_ID` | no | Dispatch's `DISPATCH_APP_ID`, the GitHub App that posts the merge window's runs and whose webhook the listener serves. The listener records a `status` delivery only from this App's webhook and, with `ENVOY_GITHUB_CI_COPIES=on`, publishes its copy on `envoy.ci.copies.<owner>.<repo>.status.<state>`. A status from any other webhook is answered 200, recorded nowhere and published nowhere. Only this App's `merge-window` runs can be marked, and only the listener marks them; Dispatch's CI reconcile marks no run and keeps this App's `merge-window` runs out of a record's runs by App (`checks_by_app`). A marked run is left out of the verification snapshot, takes no claim away and re-arms a settled head. A record's newest run of the name keeps the mark it holds when the same run is written again, including an absent mark, so a run Dispatch found first stays ordinary while it is the newest. An otherwise unchanged webhook does not re-arm the record merely to restore an absent mark. A changed timestamp, status, conclusion or URL still re-arms the record as an ordinary observation. An older run the record keeps beside the newest takes the mark from any copy that carries one. An older writer drops the mark, after which the same run stays ordinary while it is the newest run of its name. Unset or blank, the listener marks no run, records no commit status and publishes no status copy. Any other value must be a positive whole number with no leading zero, or startup refuses it. |
| `ENVOY_MERGE_BOT_APP_ID` | no | Read when GitHub webhooks are enabled. Give it the id of the GitHub App that posts the merge bot's `merge-bot` runs (App 5341240 for cybermonklabs/legion). Only the listener may mark a run as the merge bot's own: its name must be `merge-bot`, and this App must have posted it; a run of that name from another App is ordinary. Dispatch's CI reconcile marks no run and keeps App 5341240's `merge-bot` runs out of a record's runs by App (`checks_by_app`). The record keeps the mark as `merge_bot`, and the listener logs `merge bot run marked` with the head and the run id when a delivery that names the pull request marks its newest run of that name. The run passes only after the head's group passed, so a marked run is left out of the snapshot and re-arms nothing unless the record's newest run of its name is unmarked: it takes no claim away and settles no settled head again (`internal/cistore`, `applyCheckRun`). A record's newest run of the name keeps the stored mark at every write of the same `CheckRunID`, including an absent mark; an older run the record keeps beside it takes the mark from any copy that carries one. Unset or blank, the listener marks no run. Any other value must be a positive whole number with no leading zero, or startup refuses it. A listener or Dispatch replica of an earlier release drops `merge_bot` at its next write, after which the run counts as ordinary while it is the newest run of its name and re-arms a settled head, which is published again naming the run. So set it in an apply of its own, after every listener and Dispatch replica runs this release, and unset it before rolling the listener below this release; the marks already stored stay, so those heads can still be published again. |
| `ENVOY_CI_LANE` | no | `on` or unset. Read when GitHub webhooks are enabled. With `on`, the listener stores each `workflow_job` delivery, of every action, on the CI lane, `notifications.ci.<owner>.<repo>.workflow_job`, and each `workflow_run` delivery, of every action and whether or not it names a pull request, on `notifications.ci.<owner>.<repo>.workflow_run`, after the run's GitHub-lane envelopes, in `ENVOY_CI_EVENTS`, and creates that stream and ClickHouse's durable `clickhouse-ci` at its start, exactly as their topology row declares them, when the hub lacks them; it never updates a held stream or durable, and logs each way one differs from its row. With `ENVOY_STREAMS_OPERATOR_MADE=1` it creates no stream: it reads the one the topology Job (`envoy-infra topology apply`) made, and a hub that lacks it ends the start, naming that Job; on that stream it still creates `clickhouse-ci` when the hub lacks it. Of the listener users, only the webhook listener's (`WebhookListenerHostPermissions`, the auth service's `webhook-listener` kind) holds the lane, and only it holds the stream's info and create and the durable's. The start makes this one of its steps: under any other user the grant refuses the call, which the pod logs at ERROR at each try while it stays live but not ready, since an exit would only crash-loop; a read or create that draws no answer is tried again for as long as NATS takes, and the answer "temporarily unavailable" or "no suitable peers", as while the stream has no leader or a hub server restarts, takes the cluster-state backoff. The row has three replicas, so set it only on a hub of three or more servers. An envelope past the hub's maximum payload is stored as a marker whose payload holds `body_omitted`; a reader skips it or reads that job or run from GitHub. Any other value refuses startup. |
| `ENVOY_GITHUB_CI_COPIES` | no | `on` or unset, default unset. `ENVOY_CI_COPIES` keeps raw bodies and oversize markers for 12 hours; `ENVOY_CI_RECEIPTS` keeps body-free Dispatch receipts for 72 hours. Neither stream needs per-message expiry. A registered explicit `ci` follower receives the available copy and its receipt on the existing notification topics. A refused store fails the webhook; the listener does not publish to another stream instead. Before enabling, provision both streams with `envoy-infra topology`, deploy their grants and Dispatch readers, and upgrade every session-serving listener, including edges, to resolve copy references. |
| `ENVOY_GITHUB_REPOSITORY_RENAMES` | no | Comma-separated `<former owner>/<name>=<current owner>/<name>` pairs. Set the same pairs on webhook and session-serving listeners, including edges. The webhook listener also publishes under the former name; a session listener uses the configured pair to resolve the canonical copy for a former-name subscriber. Spell both repository names as GitHub does. A malformed value refuses startup. Keep the setting in step with the daemon's `repository_renames` in `legion.yaml`. |
| `ENVOY_SLACK_SIGNING_SECRET` | conditional | Required when Slack webhooks are enabled. |
| `ENVOY_WEBHOOK_BODY_BUDGET` | no | The bytes of webhook body the listener holds at once across every webhook route, a positive whole number; defaults to `67108864` (64 MiB). Each listener pod holds a budget of its own. A body is charged as its bytes arrive and held until its handler returns; a delivery that finds no room within its route's wait (Slack 1 s, GitHub 5 s) is answered `503` with `Retry-After: 1`. The start logs the value (`listener webhook body budget: ...`), and any other value refuses startup naming the variable. |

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

### Recreating `ENVOY_CI_COPIES`

A CI receipt names its copy by sequence and by the epoch of `ENVOY_CI_COPIES`, the stream's creation time. After the stream is deleted and created again, a server that still holds the deleted stream and counts itself its leader can answer the webhook listener's epoch read with the old epoch, and a receipt can then name the old epoch with the new stream's sequence ([envoy.md](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/envoy.md) describes the check and its limit). Dispatch still applies the copy when it reads it from the new stream. If the copy is lost first, the receipt's debt stays open, since Dispatch repairs a receipt only of the epoch its copy reader holds. While a head has an open debt, its window evidence is not current, so the merge window reads that head's checks as unread and does not merge it; it does not fall back to GitHub reads. The head stays unmerged until a new push or until you clear the debt.

To recreate the stream without this race:

1. Unset `ENVOY_GITHUB_CI_COPIES` on every webhook listener and restart them, so that no delivery stores a receipt.
2. Delete the stream and make it again with `envoy-infra topology apply`.
3. From the system account, send the request `$SYS.REQ.SERVER.PING.JSZ` with the body `{"accounts":true,"streams":true}` and collect every server's reply. Each reply lists the streams its server holds under `data.account_details[].stream_detail[]`, each with its `name` and `created`.
4. Wait until every server of the cluster has replied and each one that lists `ENVOY_CI_COPIES` shows the new stream's `created`. Then set `ENVOY_GITHUB_CI_COPIES=on` again and restart the webhook listeners.

A webhook listener logs the WARN line `CI copy stream identity: a read answered the epoch of a replaced stream` and counts `envoy_listener_ci_copy_stale_epoch_answers_total` when a read answered the epoch of a stream that a newer one had replaced before the read was sent. It sees such an answer only when a read also answers the newer epoch. After a recreation that skipped the steps above, or after that line, wait until the `ENVOY_CI_COPIES.dispatch-ci` consumer has no pending messages, then list the open debts that name an earlier epoch than the one Dispatch's copy reader holds:

```sql
select u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.delivery_guid,
       u.stream_epoch, u.raw_seq, u.received_at
from ci_receipt_uncovered u
where u.raw_stream = 'ENVOY_CI_COPIES'
  and u.stream_epoch <> (select stream_epoch from ci_event_positions
                         where durable = 'dispatch-ci-copies' and worker = 0);
```

No stream holds the copy of a listed delivery. Clearing a debt tells Dispatch that nothing is owed for that delivery: it does not restore the copy, and Dispatch's record of that check can stay behind GitHub until the check's next delivery or a new push. So compare each listed check (`kind`, `object_id`, `context`) with GitHub first, then clear the debts:

```sql
update ci_receipt_debts d set answered_through = d.raw_seq
from ci_receipt_uncovered u
where (u.repo, u.head_sha, u.kind, u.object_id, u.context, u.attempt, u.stream_epoch, u.delivery_guid)
    = (d.repo, d.head_sha, d.kind, d.object_id, d.context, d.attempt, d.stream_epoch, d.delivery_guid)
  and u.raw_stream = 'ENVOY_CI_COPIES'
  and u.stream_epoch <> (select stream_epoch from ci_event_positions
                         where durable = 'dispatch-ci-copies' and worker = 0);
```

When Dispatch holds no position for `dispatch-ci-copies`, or its `stream_epoch` is null, both statements match no row: check that row first. A stale receipt can also start covered, when an earlier receipt of the same check and epoch has already been answered past its sequence. It leaves no row to list, and that delivery's state reaches Dispatch only through the check's later deliveries.

### Per-message expiry

GitHub CI copies and receipts use their own stream age limits. Leave per-message expiry off for that rollout.

Enable this only on a hub that uses Limits retention. Set `ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL=true` on the shared listener that owns the stream, not on a host or edge listener. A shared listener refuses startup when the setting requests expiry and the stream does not use Limits retention, or the listener also requests `ENVOY_NOTIFICATIONS_RETENTION=interest`. With `ENVOY_STREAMS_OPERATOR_MADE=1` it does not read the stream for this, and refuses only the two settings together.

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

## Raising the role claims' holder epochs after a restore

Each role claim in `envoy_roles` carries a holder epoch, which a change of holder raises and which
never goes down or repeats for its role. A restore of the role bucket from an older copy can bring
back a claim at an epoch below one the
listeners have already answered. After such a restore, and before any listener starts on the
restored store, raise every standing claim with the listener's image and its own NATS settings
(`NATS_URLS`, `ENVOY_MACHINE_ID`, the listener's NATS credential, and `ENVOY_EDGE_PROJECTS` at an
edge). It opens `envoy_roles` alone and creates no bucket or stream:

```bash
envoy-listener raise-holder-epochs
```

It prints one line on standard output, `raised <n>; left <m> that a write changed first; left <k>
unreadable; failed <f>`, names each raise that failed with its error on standard error, and exits 0
only when `m`, `k` and `f` are 0. Run it while no listener serves the bucket, as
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
| `ENVOY_ACCOUNT_TOKEN_FILE` | If you set this instead of `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`, Compose mounts the specified host file read-only at `/run/envoy-listener/token`; left unset or empty, Compose passes an empty value that the container's entrypoint unsets before Dispatch starts, since Dispatch refuses to start on a file setting set to nothing but whitespace (`ENVOY_ACCOUNT_TOKEN_FILE is set but empty`). |
| `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` | On Google Cloud, set this instead of `ENVOY_ACCOUNT_TOKEN_FILE` because the container refuses to start if both are empty. |
| `DISPATCH_NATS_TOKEN_DIR` | If you set this, Compose binds that host directory read-only at `/run/dispatch-nats` and sets Dispatch's `NATS_SERVICE_TOKEN_FILE` to `/run/dispatch-nats/token`; unset or empty, Dispatch's process gets no `NATS_SERVICE_TOKEN_FILE` and connects with no NATS credential ([Dispatch's NATS credential](#dispatchs-nats-credential)). |
| `DISPATCH_APP_CLIENT_ID` | Compose passes the value from `compose/.env` or the shell, but leave it unset to use the App key in `app.json` on the named data volume. |
| `DISPATCH_VERDICT_APP_ID` | Compose uses this value first, else `ENVOY_VERDICT_APP_ID`, else `ENVOY_REVIEWER_APP_ID`, as the listener reads its two names, so use the same App ID for Dispatch and the listener without leading zeros. |
| `DISPATCH_INSECURE_COOKIE` | The tailnet example sets `1` for plain HTTP, but leave it unset if browsers use HTTPS. |

With a nonempty `DISPATCH_APP_CLIENT_ID`, Dispatch ignores `app.json` and runs without an App key because Compose does not pass `DISPATCH_APP_PEM_B64`.

Compose passes `DISPATCH_SIGNIN_*`, `DISPATCH_IDENTITY_HEADER_TRUSTED`, `DISPATCH_NATS_DISABLED` and `ENVOY_TOKEN` without requiring a value or setting a nonempty default.
See the configuration reference for what Dispatch does with these settings.

[Running Dispatch](../../../docs/site/src/content/docs/dispatch/running-dispatch.md) describes Dispatch's NATS stream modes, the stores' makers and the missing-stream behavior.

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
each start. Until then the durable also takes the CI copies and the `body` copies, which Dispatch acknowledges unread.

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
