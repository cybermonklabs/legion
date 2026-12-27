---
title: Running Dispatch
description: What the Dispatch server needs, how to run it, its health check, running more than one copy, and its migrations.
sidebar:
  order: 8
---

Dispatch is one Go program. It serves the web app, the HTTP API, live documents, and Google
sign-in. Its source is `packages/envoy/cmd/dispatch`, and the web app it serves is built from
`packages/dispatch`. The container image `ghcr.io/cybermonklabs/legion/envoy` carries it as
`/usr/local/bin/envoy-dispatch`.

Pin the image by digest. Each `ghcr.io/cybermonklabs/legion/envoy:<commit>` image that
`.github/workflows/release-envoy-listener.yaml` publishes carries a GitHub artifact attestation
from that workflow (images published before attestation began carry none).
A tag alone does not identify the run that pushed it, so verify the digest against a run on `main`:

```bash
gh attestation verify oci://ghcr.io/cybermonklabs/legion/envoy@sha256:… --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-listener.yaml@refs/heads/main \
  --source-ref refs/heads/main --deny-self-hosted-runners
```

`latest` is a separate image index with its own digest and no attestation. To start from it, read
the commit it names and pin that commit's image instead:

```bash
docker buildx imagetools inspect --raw ghcr.io/cybermonklabs/legion/envoy:latest \
  | jq -r '.annotations["org.opencontainers.image.revision"]'
docker buildx imagetools inspect ghcr.io/cybermonklabs/legion/envoy:<that commit>   # its Digest is the one to pin
```

## What it needs

The [Configuration](/legion/dispatch/reference/configuration/) reference lists each setting,
its `_FILE` form, default, whether it is required, and its description.
It is generated from `envoy-dispatch settings`, whose rows are declared in
`packages/envoy/cmd/dispatch/settings_<feature>.go`.
For a separate release step with `DISPATCH_MIGRATE_STEP=on`, follow [Migrations](#migrations).

To rotate the shared agent token without locking agents out, set `DISPATCH_AGENT_TOKEN` to the
new value followed by the old one, separated by a space, until every agent has moved, then set
the new value alone.

When neither `NATS_URLS` nor `DISPATCH_NATS_DISABLED=1` is set, Dispatch reads the NATS address
from `envoy.natsUrls` in `${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json`, the file agents use,
whatever that file's `envoy.enabled` says, so set one of them explicitly.
A Dispatch that reaches NATS only through a SOCKS5 proxy, such as a tailnet sidecar's, sets
`ENVOY_NATS_SOCKS5_PROXY` to the proxy's `host:port` (for example `127.0.0.1:1055`) with
`ENVOY_ALLOW_REMOTE_NATS=1`, and every NATS connection then goes through the proxy, which is
handed each server's host name unresolved.
Dispatch never creates or changes `ENVOY_NOTIFICATIONS`.
Before starting Dispatch on a new bus, start a [shared Envoy listener](/legion/dispatch/envoy/#running-the-listener) and wait for it to provision the stream.
Dispatch waits up to five seconds to connect, then up to five seconds for a stream read.
If the stream exists, Dispatch starts.
If NATS confirms it is missing, Dispatch exits with an error before binding a port.
If Dispatch cannot connect or cannot read the stream, it logs the problem and starts serving.
It checks again after connecting and while connected, and the outbox retries unpublished events once the stream is available.

Dispatch uses `ENVOY_NATS_REPLICAS` only for its webhook redelivery bucket.
It creates the bucket or raises its replica count when the sweep opens it.
Set `ENVOY_STREAM_MAX_BYTES` on the listener alone.
Dispatch ignores the setting and warns at startup if it is set.

People sign in through a Cognito sign-in pool or with Google directly by default, and Dispatch
names each person by their lowercase email. `DISPATCH_IDENTITY=iap` names people from the
assertion Google Cloud's Identity-Aware Proxy signs instead
([Behind Identity-Aware Proxy](#behind-identity-aware-proxy)).
`DISPATCH_IDENTITY=header:X-Dispatch-User` names people by the `X-Dispatch-User` header; it is for
tests and local harnesses only, needs `DISPATCH_IDENTITY_HEADER_TRUSTED=1`, and refuses every
`DISPATCH_SIGNIN_*` setting. Serve Dispatch over HTTPS. `DISPATCH_INSECURE_COOKIE=1` is only for
trying it over plain HTTP on your own machine.

## Signing people in

Dispatch signs people in with OpenID Connect's authorization code flow, in one of two ways, chosen
by which of `DISPATCH_SIGNIN_GROUP` and `DISPATCH_SIGNIN_DOMAIN` is set beside the issuer, the client
ID and the client secret. Setting both, or some of the settings without the others, refuses the
start, naming what is wrong.

- **Through a Cognito sign-in pool**, federating whatever identity provider the deployment
  chooses: `DISPATCH_SIGNIN_ISSUER` is
  the pool's issuer, the client is Dispatch's confidential app client in the pool, and
  `DISPATCH_SIGNIN_GROUP` names the pool group (`cognito:groups`) a person must be in. Dispatch
  names the person by the email in their pool username, never by the `email` claim, which a
  person can write.
- **With Google directly**, for one Workspace domain: `DISPATCH_SIGNIN_ISSUER` is
  `https://accounts.google.com`, the client is a Google OAuth client, and
  `DISPATCH_SIGNIN_DOMAIN` is the domain, a lowercase name such as `example.com`. A domain under
  any other issuer, and a group under Google's, refuse the start: only Google's ID tokens carry
  `hd`, and they carry no group. A person signs in when their ID token's `hd` (the account's
  Workspace domain) is the domain and Google has verified their `email`; Dispatch names them by
  that email, lowercased. Anyone else reaches a page saying why: not in the domain, email not
  verified, or no email. No AWS account is involved.

  Set `DISPATCH_SIGNIN_DOMAIN` to the organization's **primary** domain: Google puts the primary
  domain in `hd` for every account of the organization, whichever domain its address is on. A
  secondary domain in the setting admits nobody, and a member whose address is on a secondary
  domain signs in, named by that address.

The Google client to create, in the Google Cloud console of the organization whose Workspace it
is, is a **web application** OAuth client with `<DISPATCH_SERVER_URL>/auth/callback` as an
authorized redirect URI, and `<address>/auth/callback` for each served address ([More than one address](#more-than-one-address)).
Set its OAuth consent screen's user type to **Internal**, so that only the
organization's own accounts can complete the sign-in at Google. Google accepts an `https` redirect
whose host ends in a public suffix, or plain `http` to a loopback address such as
`http://127.0.0.1:8766/auth/callback` for a server on your own machine. Its client ID and secret
are `DISPATCH_SIGNIN_CLIENT_ID` and `DISPATCH_SIGNIN_CLIENT_SECRET`. Dispatch asks Google for
offline access, with consent on every sign-in, so each sign-in returns the refresh token Dispatch
confirms the person with, and names the domain to Google's account chooser as a hint; the check
that admits a person is Dispatch's own.

Either way, Dispatch keeps the issuer's refresh token, sealed, and confirms the person with it at
least hourly: the first request after the hour refreshes the sign-in and applies the same rule to
the refreshed ID token. A person the rule no longer admits loses every browser session, and so
does anyone whose refresh token the issuer refuses as expired or revoked. A refresh the issuer
does not answer, as in an outage at the issuer, signs nobody out: that request is refused with
`503 SIGNIN_UNAVAILABLE`, and the person's first request after the issuer answers again refreshes
and goes through. Logout ends Dispatch's session only, not the issuer's.

Dispatch does not need the issuer to start. It reads the issuer's settings in the background,
retrying until the issuer answers, and until then a sign-in answers `503 SIGNIN_UNAVAILABLE` while
agents, and people whose hour has not lapsed, are served. A sign-in whose ID token Dispatch cannot
check, because the issuer's key set cannot be read, answers `503 SIGNIN_UNAVAILABLE` too, never a
refusal, and the person's next sign-in after the keys can be read again goes through. A sign-in
started on one server completes on whichever server the issuer sends the browser back to, since
what it needs travels in a signed cookie, as long as every server has the same
`DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS`.

A person is their email address, so an address that passes from one account to another is one
person to Dispatch. With Google directly, Dispatch also records the Google account (its `sub`,
which Google never reuses) that signed in to each address: when another account signs in to the
same address, as when a Workspace admin gives a deleted account's address to a new one, Dispatch
ends every session of the address before it signs the new account in, and the hourly confirmation
ends them should the refreshed sign-in name another account. Through a Cognito pool there is no
such record: the old holder of a reassigned address keeps the sessions they already have until
their cookie expires, 30 days after it was issued, unless the pool user is removed from
`DISPATCH_SIGNIN_GROUP` or disabled.

Moving a deployment from the Cognito pool to a domain needs no session-generation bump: the first
sign-in under the domain records a subject the address's row did not hold before, which ends
every session of the address by itself (the same check that ends a reassigned address's sessions,
above). It still needs the refresh-token step: revoke everyone's refresh tokens at the pool (a
global sign-out, or disabling the app client), then clear any still stored in plain text —
`update people set refresh_token = null, confirmed_at = null where refresh_token not like 'v1:%'`
— before the cutover: domain mode's own retirement sends such a row's token to Google's
revocation endpoint instead, which cannot revoke a token Google never issued. The leased startup
repair logs an error on each attempt until the row is cleared or its person signs in again. A
person's own next sign-in under the domain overwrites their sealed pool token anyway, but someone who never signs in again
keeps theirs in `people` indefinitely, still redeemable at the pool until it is revoked there.

Moving the other way, from a domain back to the Cognito pool, needs both steps: the group sign-in
path never records or compares a subject, so nothing ends the domain sessions on its own, and it
never clears the recorded subject either. Revoke the refresh tokens at Google (remove the
client's access), then clear them in Dispatch's database, clear the recorded subject along with
them, and end every browser session,
`update people set refresh_token = null, confirmed_at = null, sub = null; update user_sessions set generation = generation + 1`,
and start Dispatch with the new settings. Skipping the session step there leaves a cookie issued
before the switch valid: the first sign-in under the pool records a fresh confirmation for the
address, and that cookie's generation still matches. Skipping the `sub` clear leaves a later
return to domain mode unprotected: the same Google account signing in again finds its own
`sub` still on the row, so nothing ends sessions a pool-era cookie still held. Everyone then signs
in again under the new issuer; a refresh token left from the old one would be refused at the
first hourly confirmation, and is still redeemable at the old issuer until it is revoked there.

## More than one address

Dispatch serves a list of addresses.
`DISPATCH_SERVER_URL` is the first one, the canonical address.
`DISPATCH_SERVED_ORIGINS` lists the others, comma-separated, such as `https://a.example.test,https://b.example.test`.
Each entry is an `http` or `https` address with no path, written as a browser writes it: a lowercase scheme and host, and no default port.
Dispatch compares the `Origin` that a browser sends with an entry as written, so it refuses to start on any other spelling.

Dispatch picks the address a request came to by the request's `Host` alone.
It compares the host name without regard to case or a trailing dot, and the port as a number, where the scheme's default port (443 for `https`, 80 for `http`) is equal to no port.
A forwarded header, such as `X-Forwarded-Host`, picks nothing.
A request to a served address is answered as that address:

- A write from a page there must come from that address.

- Google sign-in starts there and ends at that address's `/auth/callback`, so the Google client lists the callback of the canonical address and the callback of each served address.

- A signed agent request may name that address.

- The session cookie is the canonical address's cookie, host-only on the served host, so a person signed in at one address is not signed in at another.

A request to the same host at another port, or to a host that no setting names, is answered as the canonical address.

`DISPATCH_FORMER_ORIGINS` lists, in the same way, the addresses Dispatch served before.
A link to a Dispatch page written at a served or a former address is a reference to that page, in the server and in the web app, and the web app opens it at the address the reader is on.
A former address takes no sign-in and no write made as a person.
At a former address, at any port:

- `/auth/start` and `/auth/callback` answer `404`.

- Every write that carries a session cookie or an Identity-Aware Proxy assertion, and no `Authorization` header, other than a browser's CSP report (`POST /api/csp-reports`), answers `403` "invalid request origin", whatever its `Origin`.
  So does such a `POST` to `/api/v2/rum/forward`, `/auth/github/start` or `/auth/github/complete` that carries an `Authorization` header, since those routes read only a person's identity.

- A document socket (`GET /ws/doc/<id>`) opened with a session cookie or an Identity-Aware Proxy assertion answers the same `403`, because it carries edits as the person.

- A signed agent request that names the address is refused.

- A read, and an agent's write that carries an `Authorization` header, are answered as at the canonical address.

So a former address passes no cookie check, no sign-in and no proof check.

No two addresses of Dispatch share a host name: the canonical address, the served addresses and the former addresses, compared by name at any port.
Dispatch refuses to start on two addresses with one host name, on an entry spelt otherwise, on either list without `DISPATCH_SERVER_URL`, and on either list with `DISPATCH_DEV_SIGNIN=1`.
It also refuses a former address on the host name of a `DISPATCH_PROOF_ORIGINS` entry.
The web app reads the list from `GET /auth/whoami`, which names the canonical address, each served address and each former address, in that order.
The `dispatch` command reads the same list from `GET /api/v1/whoami`, so a link at any of them is the same reference.
Each line of the access log names the `Host` of its request in `host`, so you see which addresses callers still use before you remove one.

To move from one address to another, such as from a tailnet address to a load balancer's, serve both for a while and then the new one alone:

1. Serve both addresses.
   Set `DISPATCH_SERVER_URL` to the load balancer's address, which makes it the canonical address.
   Set `DISPATCH_SERVED_ORIGINS` to the tailnet address, which keeps it served.
   On `envoy-infra`'s `gcp:Dispatch`, set `publicOrigin` to the load balancer's address and keep the tailnet inputs: the tailnet name is then a served address.
   List the callback of each address in the Google client first.

2. Read the access log's `host` until no caller that matters uses the tailnet address.

3. Serve the load balancer's address alone.
   Move the tailnet address from `DISPATCH_SERVED_ORIGINS` to `DISPATCH_FORMER_ORIGINS`.
   On `gcp:Dispatch`, unset the tailnet inputs and list the tailnet name in `formerOrigins` (`packages/envoy/infra/README.md`, "Moving from the tailnet address to a load balancer's address").

A server closes its listener when its stop signal arrives, and then has 30 seconds to answer the requests it holds and stop.
So a connection that a load balancer opens after the signal is refused.
On `gcp:Dispatch`, two inputs set how the server's pod stops:

- `preStopSeconds`, 5 by default, is how long the pod waits before the signal.
  The server keeps answering during the wait, while the pod's removal from routing reaches every proxy and load balancer that sends to it.

- `terminationGracePeriodSeconds`, 35 by default, is the pod's grace period.
  It holds the wait and then the server's 30 seconds, so `gcp:Dispatch` refuses one under `preStopSeconds` plus 30.

A load balancer that takes longer than 5 seconds to stop sending requests to a stopping pod needs a longer wait, and a grace period raised with it.

## Frames and the page policy

Every page Dispatch serves carries `Strict-Transport-Security: max-age=31536000; includeSubDomains`, `X-Content-Type-Options: nosniff` and a Content-Security-Policy in report-only mode, and every file it serves carries `nosniff`.
The report-only policy allows Dispatch's own scripts alone: `'self'`, and each inline script of the page served by that script's SHA-256, the browser RUM configuration element among them when RUM is on, which Dispatch reads from the page it serves, so a new build of the web app needs no change to the server.
It blocks nothing: a browser sends each thing the policy would refuse to `POST /api/csp-reports`, and Dispatch logs the report's directive, the blocked origin and the page path, never a whole address, and counts it ([Metrics](#metrics)).
A later change enforces the policy once the reports show what Dispatch's own pages need.

Every page refuses to be shown in a frame of any site, with `Content-Security-Policy: frame-ancestors 'none'` and `X-Frame-Options: DENY`, but one: an issue's conversation page, `/issues/<key>/conversation`, which another site can show in a panel.
Dispatch matches that page on the path as the browser sent it, so a path that only cleans to it, with a trailing slash, an encoded slash, or dot segments behind an encoded slash, is another page and refuses every frame.
`DISPATCH_CONVERSATION_FRAME_ORIGINS` names the sites that may frame it, comma-separated, such as `https://evals.example,https://dashboards.example`.
That page then carries `frame-ancestors` with those origins alone and no `X-Frame-Options`, which can name no site.
Unset or empty, the conversation page carries no frame protection, as it did before any page carried one, and every other page still refuses every frame.
Dispatch refuses to start on an entry that is not an `https` origin written as a browser writes it, or that is on the host name, at any port, of one of its own addresses (`DISPATCH_SERVER_URL`, a served or a former address, a `DISPATCH_PROOF_ORIGINS` entry).
On `gcp:Dispatch`, the input `conversationFrameOrigins` sets it (`packages/envoy/infra/README.md`).

## Behind Identity-Aware Proxy

A Dispatch served behind a Google Cloud load balancer with Identity-Aware Proxy (IAP) turned on
lets IAP sign people in: `DISPATCH_IDENTITY=iap`. On each request it lets through, IAP adds an
assertion it signs, the `X-Goog-IAP-JWT-Assertion` header, and Dispatch names the person from that
assertion alone. It never reads IAP's unsigned `X-Goog-Authenticated-User-Email` or
`X-Goog-Authenticated-User-Id`, which a request that reached Dispatch around IAP can carry.

Dispatch checks each assertion as Google documents
([Securing your app with signed headers](https://cloud.google.com/iap/docs/signed-headers-howto)):
an ES256 signature by one of IAP's keys, which it reads from
`https://www.gstatic.com/iap/verify/public_key-jwk` on the first request and caches; the issuer
`https://cloud.google.com/iap`; the audience `DISPATCH_IAP_AUDIENCE`; and the expiry and issue
times, each with 30 seconds of clock skew. Set `DISPATCH_IAP_AUDIENCE` to the audience IAP shows as
the **Signed Header JWT Audience** of the load balancer's backend service,
`/projects/<project number>/global/backendServices/<backend service id>`.

Who may use Dispatch is the same rule as Google sign-in's: set `DISPATCH_SIGNIN_DOMAIN` to the
organization's primary Workspace domain, and a person is admitted when the assertion's `hd` is that
domain and it names a Google account, named by the assertion's `email`, lowercased. The other
`DISPATCH_SIGNIN_*` settings are refused: Dispatch runs no sign-in of its own, so `/auth/start`
answers `503 SIGNIN_UNCONFIGURED`. Grant IAP access to the people who should reach Dispatch as
well; Dispatch's own check stands behind IAP's, so a request that bypasses IAP, or carries an
assertion for another backend service, is refused.

IAP signs a fresh assertion for every request, so Dispatch keeps no session for it: a person IAP or
the domain stops admitting is refused from their next request, and Dispatch's logout signs nobody
out of IAP. A request with no valid assertion, or whose person the domain does not admit, is
answered `401 NO_IDENTITY`; one that finds IAP's key set unreadable is answered
`503 SIGNIN_UNAVAILABLE`, and the next one after the keys can be read goes through. A write from a
page of another origin is refused, as it is for a session cookie, since a browser sends IAP's own
cookie with it.

A page's live connections, its live socket and each open document's socket, are the one place an
assertion ages: they re-check the assertion they opened with every second, and IAP gives an
assertion about ten minutes. When it expires, Dispatch closes the socket with a code on which the
page reopens it at once (`4001` for the live socket, `4412` for a document's), and the reopened
socket carries IAP's next assertion, which is checked again. So each of an IAP user's sockets
reopens about every ten minutes: the live socket shows nothing of it, and a document reconnects
as it does after any close the server makes, its sync restoring whatever was in flight. Only an
assertion IAP signed counts as expired: one IAP's keys no longer verify, or whose person the domain
no longer admits, is refused, and the socket closes as it does when its person signs out.

## Changing the session key

`DISPATCH_SIGNING_KEY` takes the new key beside the old one, so the key changes without signing
anyone out. Make the change in three steps, and restart every server after each before the next:

1. Add the new key second, after the current one: `<old key> <new key>`. Every server still signs
   with the old key and now accepts the new one.
2. Move the new key first: `<new key> <old key>`. Every server signs with the new key and still
   accepts the old one, so the sign-ins made under it keep working.
3. Remove the old key, no sooner than 30 days after step 2: a sign-in cookie lasts 30 days, and each
   stored refresh token is sealed again under the new key by its person's next hourly confirmation.

Each step keeps every server's keys shared with the step before, so a rolling restart passes the
check that refuses a server whose keys another running server does not share. Replacing the key in
one step fails that check beside a server still on the old key, and on a single server signs
everyone out.

Two rules come with it. The first release of Dispatch that takes several keys is never the release
you first change the key in, and while the setting holds two keys, never roll back to a release
older than that: such a release reads both keys as one, and signs everyone out. Removing a key
revokes no refresh token at the issuer: whoever holds a database backup and the old key can still
use the tokens sealed under it until they expire, so after a key leaks, sign people out at the
issuer too.

Separate the keys with one space or one line feed. Every whitespace character separates two keys,
so a key itself holds none, and two in a row, a CR LF among them, enclose an empty key, which
Dispatch refuses to start with.

On a deployment built by `envoy-infra`'s `gcp:Dispatch`, you write no key and edit no Secret:
each step above is one `pulumi up` of the component's `signingKeyGenerations`, the ordered list
of key generations `DISPATCH_SIGNING_KEY` holds. A deployment running one key is at `[0]`; step 1
is `[0, 1]`, step 2 is `[1, 0]`, and step 3 is `[1]`. The component generates each generation's
key, renders them in the list's order and replaces the app's pods on each apply, which is the
restart each step needs. Its README (`packages/envoy/infra/README.md`) holds the rest of the
procedure: which pods roll, what a dropped generation costs, and the two lists the component
refuses.

## Running it on your machine

To see Dispatch working, seeded with example issues, asks, agents and a broadcast and opened
already signed in, run `bun run dispatch:local` at the repository root. It starts Dispatch beside
stand-ins for an Envoy listener and GitHub, empties and reseeds its database every time it starts,
and prints the address to open; `packages/dispatch/README.md` ("Local instance") covers it.

To run Dispatch on a database that keeps what you put in it, from a checkout of this repository,
with Docker, Bun, and Go installed:

1. Start a Postgres:

   ```sh
   packages/envoy/scripts/dev-postgres.sh
   ```

   It runs a container named `dispatch-pg` on `127.0.0.1:55432` from a pinned image, pgvector on PostgreSQL 18 with `pg_textsearch` 1.5.1 preloaded.
   PostgreSQL 18 is the version Dispatch's tests and dev databases run.
   It starts or reuses that container when it is already there.
   Dispatch needs PostgreSQL 17 or later, with `vector` and `btree_gin` (a contrib extension that PostgreSQL includes), which its migrations create.
   Keyword search ranks with BM25 where the database holds the extension `pg_textsearch`, and with PostgreSQL's built-in text search where it does not, or is still moving to BM25; the boot creates the extension itself where the server loads it in `shared_preload_libraries` and Dispatch's login may create it, and logs which ranking it took ([Ranking without pg_textsearch](/legion/dispatch/server/search/#ranking-without-pg_textsearch)).
   On Cloud SQL, the database flag `cloudsql.enable_pg_textsearch` loads it, which restarts the instance.
   With `pg_textsearch` below 1.6.0, also set `pg_textsearch.compress_segments` to `off` before starting Dispatch.
   The server also starts with `-c max_prepared_transactions=10`, since Dispatch's event horizon tests prepare transactions.
   A `dispatch-pg` made from another image or PostgreSQL major is refused, with the commands that dump its databases and restore them into a new container on the right one.
   So is one whose server does not preload both `pg_stat_statements` and `pg_textsearch` or reports `max_prepared_transactions` below 10, a stopped one created without `-c pg_textsearch.compress_segments=off`, which the script does not start, and a running one whose server reports `pg_textsearch.compress_segments` as anything but `off`: pg_textsearch 1.5.1 cannot read a compressed posting block near a segment's end.

2. Build the web app:

   ```sh
   bun install
   (cd packages/dispatch && bun run build:web)
   ```

3. Start the server, still from the repository root:

   ```sh
   DATABASE_URL='postgres://postgres:dispatch@127.0.0.1:55432/dispatch?sslmode=disable' \
   DISPATCH_AGENT_TOKEN='<a long random string>' \
   DISPATCH_DEV_SIGNIN=1 \
   DISPATCH_SERVER_URL=http://127.0.0.1:8766 \
   DISPATCH_LISTEN_HOST=127.0.0.1 \
   DISPATCH_INSECURE_COOKIE=1 \
   DISPATCH_NATS_DISABLED=1 \
   DISPATCH_WEB_DIST="$PWD/packages/dispatch/web/dist" \
   go -C packages/envoy run ./cmd/dispatch
   ```

   `DISPATCH_WEB_DIST` is where the web app was built. `DISPATCH_NATS_DISABLED=1` keeps this run off
   any message bus. `DISPATCH_DEV_SIGNIN=1` lets you sign in without an issuer.

4. Open `http://127.0.0.1:8766/auth/_dev/signin?login=<your email>`. It signs in anyone by the email
   it names, with no issuer. Dispatch accepts it only on your own machine, with every address in the
   setup on that machine, and that server needs a database of its own.

To sign in for real instead, replace `DISPATCH_DEV_SIGNIN=1` in step 3 with the issuer, client ID,
client secret and group or domain settings, and list `http://127.0.0.1:8766/auth/callback` as a
callback URL of Dispatch's client: the sign-in pool's app client, or a Google web client, with
`DISPATCH_SIGNIN_ISSUER=https://accounts.google.com` and `DISPATCH_SIGNIN_DOMAIN=example.com` for
your domain. With Google directly, the server needs no AWS account or credentials. Search by meaning
needs AWS credentials for Bedrock, or the Azure settings ([What it needs](#what-it-needs)); without
either, the server logs that meaning search is unavailable and serves everything else.

## First steps after it starts

Sign in, then open **Settings**:

- **Projects**: create your first project, with a key such as `CORE` and a name.
- **Projects → Default assignee**: name the person each project's unowned work lands on, in the
  projects table's own column. An issue created without `unassigned: true` or an assignee, by an
  agent on the shared token and under no parent that names one, goes to that person. A question
  without an explicit recipient on an unassigned issue also reaches that person. Every project
  names one, so the page moves a default from one person to another
  and clears none. A person moves it here, and an agent names a project's first one in the call
  that creates the project.
- **Projects → Default repository**: name the repository each project's work is done in, in the
  projects table's own column, as `owner/name`. An issue that names no repository, under no parent
  that names one, takes it. **Save** sets it, **Clear** removes it, and a project with none reads
  **None**. An import of a GitHub issue names its project, since Dispatch chooses no project from
  a repository.
- **Architecture sources**: add each repository branch holding part of a project's architecture
  model. A project can have several, one per repository, and its model is all of their components
  together. Saving checks that the GitHub App can read the repository.
- **Delivery timeline**: name the repository that deploys, its deploy and pull-request-check
  workflows, the job whose success is a production deploy, and whose merged pull requests count.
  Three job names are optional: the deploy workflow's staging end-to-end job and staging deploy job
  (each left empty when the pipeline has no such step), and the PR-checks workflow's roll-up job,
  which only reports the other jobs' result. Saving checks that the GitHub App can read the
  repository. [Delivery](/legion/dispatch/delivery/) says what Dispatch records from it.
  Each workflow can be entered as a file name such as `deploy.yml` or as a path such as `.github/workflows/deploy.yml`.
  Saving looks up both workflows in the deploy repository, which needs the App's Actions read permission, and stores the paths GitHub returns; a workflow GitHub cannot find refuses the save and keeps the stored settings.
  Saving keeps the stored rows and resets the freshness line until the next five-minute pass.
  The pass lists the separate pull-request checks workflow and fills gaps in its last 28 days.
  Merges and deploy runs come from GitHub deliveries, not from a history import when settings change.
- **Agent tokens**: make a token for each agent you run.
  [Dispatch for agents](/legion/dispatch/for-agents/#connecting-an-agent) covers the rest.

## Rewrite and Define

Rewrite lets a person have an open question rewritten for them, and Define has the words they select defined ([Rewrite](/legion/dispatch/inbox-and-asks/#rewrite), [Define](/legion/dispatch/inbox-and-asks/#define)).
Both are off until you set their model group, and on whenever it is set.

| Setting | Values | Default |
| --- | --- | --- |
| `DISPATCH_REVIEWER_RULES`: the rule sets a rewrite and a definition apply | a comma list of `noslop`, `phrases`, `reader_words` and `ask_parts` | `noslop,phrases,reader_words,ask_parts` |

Their model group is `DISPATCH_REWRITE_DEFINE_MODEL_*`.
It takes `_KIND` (`azure` or `anthropic`), `_ENDPOINT`, `_DEPLOYMENT` and `_TOKENS_PER_MINUTE`, and `_API_VERSION` and `_SCOPE` for `azure` or `_KEY_FILE` for `anthropic`.
An `azure` group signs in with the same keyless Azure settings as the embedder.
An `anthropic` group's `_ENDPOINT` is https, or http to a host inside the cluster (localhost, a loopback address, or a Service name ending `.svc` or `.cluster.local`), since each call carries the group's key.
The group is unset by default.
A group set in part, a setting its kind does not read, and an http endpoint outside the cluster stop Dispatch from starting, naming the setting.

The [shared pacer](/legion/dispatch/server/rewrite-and-define/#one-pacer-per-deployment) owns the quota, per-call charge and boot-refusal rules for Rewrite, Define and the command bar's card.

The full list of settings is in [Configuration](/legion/dispatch/reference/configuration/), and [Rewrite and Define](/legion/dispatch/server/rewrite-and-define/) says what each part does.

## Command-bar runs

Dispatch stores command-bar runs separately from short answers.
The creator reads a run with `GET /api/v2/going-runs/{id}` and stops it with `PUT /api/v2/going-runs/{id}/state` and the JSON body `{"state":"stopped"}`.
The stop releases the worker's lease before returning.
To reconnect to a run's events, send `Last-Event-ID` on `GET /api/v2/going-runs/{id}/events`.

The maintenance sweep removes a conversation seven days after its newest run starts.
It stops a run whose worker lease and remaining working time have expired.
The server logs each terminal transition committed by the run store with `aid=bar-run`.
A build with no command-bar worker leaves new runs queued; the short-answer model does not take them.

For typed worker decisions, set `DISPATCH_DECISION_MODEL` to a measured System One model, `DISPATCH_DECISION_MODEL_ENDPOINT` to its HTTPS base URL, and `DISPATCH_DECISION_MODEL_TOKEN_FILE` to the file mounted for Dispatch.
Keep this file out of the worker's environment.
Dispatch reads it on each call, so replacing its contents affects the next call.
A missing file does not prevent startup.
The server checks the run's grant and lease before contacting the provider.
Each batch of typed questions counts as one model call against the run's budget.
Stopping a run cancels its pending decision and prevents the worker from saving a late answer.

The worker socket accepts a plan proposal only under the run's live lease and the person's grant.
Dispatch saves the ordered waiting rows and their event in the same transaction.
Replaying the same proposal for a run step adds neither a plan nor an event.
Only the run's owner can read the saved plan, either at `GET /api/v2/going-runs/{id}/plan` or with the run itself.
These reads recheck visibility without refreshing the saved rows or approving changes.

Plan rows look up the items they name using the person's access.
Translation builds a request for a declared route without sending it, and refuses an unresolved reference to a new issue.
For a row that depends on a new issue, the caller must supply the returned issue key only after the approved creation succeeds.
Observation reads the current value for the plan and takes the value written by a route from that route's response, not from a later read.

## The command bar's card

The command bar's card answers a question from what Dispatch holds ([Answering a question](/legion/dispatch/server/answering-a-question/)).
It is off until you set its model group, `DISPATCH_COMMAND_BAR_MODEL_*`, and on whenever it is set.
Its `_KIND` is `anthropic` alone, and it takes `_ENDPOINT`, `_DEPLOYMENT`, `_KEY_FILE` and `_TOKENS_PER_MINUTE`.
Its `_ENDPOINT` is https, or http to a host inside the cluster (localhost, a loopback address, or a Service name ending `.svc` or `.cluster.local`), since each call carries the group's key.
The group is unset by default.
A group set in part, a kind other than `anthropic`, an http endpoint outside the cluster, and a `_TOKENS_PER_MINUTE` at or below the least charge of one call stop Dispatch from starting, naming the setting.

## Health check

`/healthz`, `/livez`, `/readyz` and `/metrics` need no credential and answer ahead of the rest of
the server: they read no caller address, so a bad `X-Forwarded-For` never makes them answer
`400 FORWARDED_FOR_INVALID`.

Use `GET /livez` for liveness and startup probes: it answers `204` with no body as soon as the
server listens, also while a step-on server waits to serve, and reads no Postgres, NATS or file
store.

Use `GET /readyz` to decide when to send traffic. Ask the new server itself, not a proxy that can
answer from the previous version. While a step-on server starts, `/readyz` answers `503` with
`{"ready":false,"missing":[...]}`, and `missing` names what the release still lacks, in this
order:

- `migration <version>_<name>` for each migration of the image the database has not recorded.
- `pass <name>` for each required release pass not yet finished ([Migrations](#migrations)):
  `pass document-search-fill`, `pass session-titles-fill`, `pass issue-last-event-fill` and
  `pass version-counts-fill` (these two while this build's receipt is missing),
  `pass issue-sessions-fill` (while its progress row remains or its table is missing, with or
  without a dashboard build), `pass decisions-phase-1` (while this build's receipt is missing),
  `pass parent-status-repair` (with a project in
  `DISPATCH_PARENT_STATUS_RULE_PROJECTS`, while this build's receipt is missing) and
  `pass project-owners`.
- `assets` when this version's dashboard build or its asset links are not stored.
- `database` when Postgres cannot be read.

Once those pass, `missing` is `registry` while the server waits to register, with `assets` added
if its assets disappear during that wait and `database` if its last read failed.
While it registers, a step-on server treats these as Postgres being unreachable: a connect that
fails, a connection lost with no server code (a failed dial or startup, a closed connection, an
end of stream or another network error), a server code of SQLSTATE class `08`, `53300` (too many
connections), `57P01` to `57P03` (shutdown or startup), or a database probe that reaches its
30-second bound. It then keeps the gate closed, reports `database` beside `registry` until a read
succeeds, waits two seconds and tries to register again on a new connection. Every other server
code ends the start, also one that refuses the connect itself: among them `28P01` (invalid
password), `28000` (invalid authorization), `3D000` (missing database), `42501` (missing
privilege) and the rest of class `53`, such as `53200` (out of memory). Any other registration
error ends a step-on start too. A server with the step off exits on a connection error during
registration and does not try again.

A server with the step off serves before it builds six optional indexes
([Migrations](#migrations)), so until one read finds nothing missing its `/readyz` reads the
release prerequisites on the server's shared pool, within one second, and answers `503` naming
what is missing as the list above does (`migration <version>_<name>` for each optional index not
yet built), or naming only `database` when that read fails.
After the gate opens, or after that first `200` of a server with the step off, `/readyz` answers
`200` with `{"ready":true,"missing":[]}` when Postgres answers a ping on a dedicated health
connection within one second, and `503` with `"missing":["database"]` otherwise. It does not
check the release prerequisites again, and neither NATS nor the file store decides readiness.

Use `GET /healthz` for dependency and build diagnostics. Before a step-on server opens
application routes, `/healthz` and those routes answer `503 NOT_READY`, a body with none of the
fields below; `/readyz` says why. After that, `/healthz` answers `200` when Postgres answers:

```json
{"ok":true,"db":true,"nats":null,"missing_streams":null,"files":null,"signin":null,"service_tokens":null,"github":null,"commit":null,"fleet_commit":null,"schema_version":121,"outbox_publisher":false}
```

- `ok` is whether this server can serve requests, the same as `db`.
- `db` is whether Postgres answered within two seconds. When it does not, the answer is `503` with
  `db: false`.
- `nats` is whether NATS is connected, or `null` when NATS is turned off. A server serves while NATS
  is down, so it never decides `ok` or the status, and a NATS that stops answering without closing
  the connection reads `false` within three seconds.
- `missing_streams` is `[]` if the last stream read found `ENVOY_NOTIFICATIONS` and `["ENVOY_NOTIFICATIONS"]` if it confirmed the stream was missing.
  It is `null` when presence is unknown or NATS is turned off.
  It reports a cached result and does not decide `ok` or the status.
- `files` is whether the file store's bucket (`DISPATCH_FILE_STORE_BUCKET`) answered within two
  seconds, or `null` when no bucket is set. It never decides `ok` or the status: a bucket that
  stops answering is `200` with `files: false`, so an outage of the bucket fails uploads and
  downloads and nothing else.
- `signin` and `service_tokens` are whether the sign-in issuer and the service-account token issuer
  have been reached, or `null` when that issuer is not set. Neither decides `ok` or the status.
- `github` names each GitHub read the server makes in the background, with how its newest attempt
  went, or is `null` when no GitHub App is configured. It never decides `ok` or the status.
  [GitHub reads](#github-reads), below, says what it holds.
- `commit` is the source commit this server's image was built from, or `null` in a build that was
  not stamped.
- `fleet_commit` is the commit every running server was last found serving, the latest announced
  build, or `null` before any was found. It is read from the database, so it is reported while NATS
  is down too. It can trail by a few seconds.
- `schema_version` is the newest database migration applied.
- `outbox_publisher` is whether this server is the one publishing notifications to NATS now. One
  server publishes at a time, so a healthy server can say `false`, and it always does when NATS is
  turned off. It never decides `ok` or the status.

A check that needs the notification stream asserts both `nats: true` and `missing_streams: []`.
A check that needs the bucket or sign-in asserts `files: true` or `signin: true` itself.

### GitHub reads

`github` reports four background reads, in the order below. Each runs under a lease, so one server makes the read in each period.

- `webhook_redelivery`: the sweep that asks GitHub to redeliver the webhook deliveries that
  failed, every 2 minutes.
- `architecture_import`: the import of the enabled architecture sources, every 5 minutes. While a
  server runs the delivery intake, a pass leaves out a source whose latest sync succeeded within
  the hour (below).
- `delivery_reconcile`: the read of pull-request check runs, missing details of stored pull requests,
  and pull request heads, every 5 minutes. Each hour it also reads the open pull requests of a fork's
  parent that Dispatch learned from the fork's commits, of a repository its App is installed on
  nowhere, which no event reaches. The webhook redelivery sweep recovers missed merge and
  deploy-run deliveries instead of this pass searching or listing them. Each pass also runs the
  [CI-results repair](/legion/dispatch/server/ci-results-repair/), which reads the CI-results runs
  no event brought.
- `ci_reconcile`: the [legacy CI reconcile](/legion/dispatch/server/ci-reconcile/) reads open heads whose checks the listener did not carry, every 5 minutes. It stops when [CI lane controls](/legion/dispatch/server/ci-lane/) switch serving to the event-fed record and resumes on `ci-lane legacy`.

Each entry is `{"state": …, "at": …, "cause": …}`:

- `state` is one of five words:
  - `succeeded`: the newest attempt sent requests to GitHub and met no failure.
  - `failed`: the newest attempt met a failure. The lists below say which failures count.
  - `no_attempt`: no attempt is recorded yet.
  - `unknown`: this server has not read the record of attempts yet.
  - `off`: this server does not run the read. All four are `off` without the App's private key;
    `webhook_redelivery` and `ci_reconcile` are also `off` without NATS. In event serving,
    `ci_reconcile` is `off` even when both are configured.
- `at` is when the newest attempt was recorded, as its pass ended, by the database's clock, in
  RFC 3339 UTC. It is `null` unless the state is `succeeded` or `failed`.
- `cause` is the text of the first failure of that attempt, at most 1,024 bytes. A longer text is
  cut, and ends with `… (cut from <n> bytes)`. It is `null` unless the state is `failed`.

`github` never decides `ok` or the status: a server serves everything but these reads while
GitHub fails. Each server keeps a copy of the record of attempts in memory, reads it again each
time any server records an attempt, and answers from that copy, so `github` sends the database
nothing and waits on nothing.

A cause can name a repository, because a GitHub error carries the address it asked. `/healthz`
needs no credential, so whoever reaches the server's HTTP port can read the cause. Serve Dispatch
on a private network.

The delivery intakes also read GitHub, for each webhook event, and have no entry of their own.
They report through `delivery_reconcile`: the reconcile reads the same pull requests and runs with
the same App every 5 minutes, so a GitHub failure of those reads shows there within one pass.

An attempt is one pass of a loop, on the server that holds the loop's lease. It is recorded when
the pass ends, in place of the attempt before it. A pass records nothing when it sent GitHub
nothing and met no failure: for example, the sweep before NATS connects, an architecture import
with no source to read, or a delivery reconcile with no delivery settings, no pull request to read
again and no repository a project defaults to. While a server runs the delivery intake,
a push of a source's branch imports that source at once, and the architecture import reads a
source only once an hour has passed since its last successful sync, so while pushes keep every
source synced its newest attempt can be any age on a healthy server. The intake counts as running
from its start, before it reaches NATS, so while NATS is out of reach a source is read once its
hour has passed. Where no server runs the intake, as without NATS, each pass reads every enabled
source. A pass that the server's shutdown cut short records nothing either. The same reads made
by a route or a command record nothing.

An attempt is `failed` when it meets a failure of one of two kinds. The first kind is an answer
that the GitHub client counts on every request a pass sends:

- GitHub gave no answer: a network error, the client's own 20-second timeout, or a body the client
  could not read or that was past its size limit.
- GitHub answered with a 408, a 5xx status or 401.
- A rate limit: a 429, a 403 that carries a limit, a GraphQL answer that reports a limit (also
  with status 200), or a limit already recorded that held the request before it was sent.

The second kind is a part of its read that a loop gives up:

- The webhook redelivery sweep: the list of the App webhook's deliveries fails, GitHub refuses a
  redelivery request, or a rate limit stops the sweep.
- The legacy CI reconcile: an unreadable head or commit-status read, or a rate limit that ends the pass.
  Its [diagnostics](/legion/dispatch/server/ci-reconcile/) distinguish a failed read from a pass that ran out of time.
- The CI-results repair, in the delivery reconcile's pass: a listing of a repository's CI-results
  runs fails, a read of one of those runs fails, a listing of the jobs of a run GitHub holds queued
  fails, a project's default repository is one the App is not installed on or whose App
  installation is suspended, or a rate limit ends the repair, also one already in force when it
  starts. A request that the repair's own time limit cut short is not one of these.
- The architecture import: the sync of a source fails at a step that reads GitHub, which is its
  installation token, its branch head, its directory listing or its files. That includes the App
  not installed on the source's repository, a missing Contents permission, and a branch that
  GitHub does not have.
- The delivery reconcile: the App's permission check of the deploy repository fails; a step that
  reads GitHub fails (partial pull requests, pull request heads, the PR-checks workflow runs, or
  the attribution inputs of stored pull requests); or the pass
  gives up one row of such a step: a pull request head it cannot read again, a head it attributes
  without its commit messages, a partial pull request it cannot complete, or a stored pull request
  whose attribution inputs it cannot read.

At those points a failure counts whatever caused it, a database error inside the step included,
because that error also ends that part of the read. The cause is the loop's own error, which
names what failed and where.

These answers are not failures. The loop takes each one as data and goes on, so the attempt stays
`succeeded`:

- a delivery that GitHub no longer has (the sweep marks it expired);
- a pull request or a workflow run that GitHub says is gone, or whose repository the App is no
  longer installed on (the delivery reconcile marks it as one it cannot fetch);
- a pull request head that GitHub no longer has, or of a repository the App cannot read (the
  reconcile marks it as read);
- a directory of an architecture source that GitHub answers `404 Not Found` for at the commit
  (the import reads it as an empty model);
- a repository that only an issue names, which the App is not installed on (the CI-results
  repair passes over it);
- a repository that holds no CI-results workflow file, which GitHub answers `404 Not Found` for
  its listing of that workflow's runs (the CI-results repair lists nothing there);
- a `304 Not Modified`;
- a page that the delivery reconcile asks for again after a 502, a 504 or a timeout, and then
  reads;
- a sync of an architecture source that fails and finds that another sync or a settings save
  changed the source first, once the import syncs the source again and that sync reaches GitHub:
  it sends a request, or meets a failure such as a rate limit already recorded. When the import
  stops before a later sync reaches GitHub, because the time for the sync ran out or the database
  failed, the failure of the last sync that reached GitHub counts.

The GitHub client counts no other 403, and no 404, 409 or 422, because the same answer is data at
one point and a failure at another. It does not count a request that was cut off because its
caller's time ran out or the server shut down. A failure of the database or NATS outside the
points above is not a failure here: `db` and `nats` report those. What the files of an
architecture source say is not a GitHub read either: the source's own error records a note larger
than 1 MiB, a note that Dispatch cannot parse, or a model it refuses. The delivery reconcile's
re-listings of older runs never fail its pass, but a failure of the first kind that they meet still
counts.

## Metrics

`GET /metrics` needs no credential either, so whoever reaches the server's HTTP port can read it.
It serves counters and gauges in the Prometheus text format.
`envoy_dispatch_outbox_publish_failures_total` counts each destination of an event publish that
was not reached, labelled `reason`. `denied` is a publish NATS refused under the server's own
grant, `refused` one NATS refuses however often it is retried, `holder` a copy the outbox holds
for a mention whose send did not settle, unsent because of the state of its role's holder,
`unanswered` a forward NATS took whose stored copy the stream did not acknowledge - which is the
whole of a forward's answer, for every holder alike - and `failed` any other failure. A denied
publish also logs at ERROR, naming the subject: `dispatch outbox: publish event` for an event,
`dispatch outbox: publish fallback copy` for a mention's fallback copy, and
`dispatch outbox: publish expired copy` for an expired copy.

`envoy_dispatch_outbox_role_forwards_held_total` counts a role-routed event the outbox held
rather than sent, labelled `holder_state` with the state its holder was in: `unresponsive` for a
holder that stopped answering, `undated` for one nothing dates, `unresolved` for a claim or
session read that did not answer. An event's hold is a wait and not a failure - nothing was sent,
the holder keeps its claim, and the event is retried until the session answers - so it is counted
here rather than with the failures above, and its event's back-off is logged at INFO
(`dispatch outbox: event waits for its role's holder`). An expired copy held in these states is
counted here too, and logged at INFO (`dispatch outbox: an expired copy waits for its role's
holder`); a mention's fallback copy held in them counts with the failures above, as `holder`. An
event that reaches the dead-letter threshold logs at ERROR however it was held.

A copy of a comment's mention waits until every earlier event of its issue that its recipient may
take first has been published, so the recipient takes them in order. The recipient is the
mentioned session, or, for a mention Dispatch publishes for a role no live session holds, that
role: such a copy waits behind an earlier event the outbox still owes the issue's topics, any
session, or the role itself, and, where the listener keeps the copy, the first session that holds
the role live takes the role's kept copies in the order they were kept. The wait has no limit, so
it shows. When NATS is configured, `envoy_dispatch_outbox_fallback_copies_held` counts the copies
the outbox holds for a mention whose send did not settle, and
`envoy_dispatch_outbox_fallback_copy_held_oldest_seconds` is how long the oldest has waited.
These gauges carry no label: an issue key is private,
and anyone who reaches the port reads this endpoint. A copy that waits a minute logs one WARN
that names the owner, the earlier event and that event's last publish error. The cause is the
earlier event's failed publish, which logs `dispatch outbox: publish event` at ERROR at each
attempt and counts in `envoy_dispatch_outbox_publish_failures_total`.

Four more counters count events worth watching.
`envoy_dispatch_document_replacements_unguarded_total` counts the whole-document uploads that
replaced a document without naming the version they replace, which Dispatch takes unchecked until
every client names one, and `envoy_dispatch_file_replacements_unguarded_total` counts the same for
files and pictures. `envoy_dispatch_result_roles_named_total` counts the result writes whose body
named a role, labelled `held`: `yes` where that role is the one Dispatch recorded, `no` where it is
not. `envoy_dispatch_search_record_failures_total` counts the search records that could not be
stored; each of those searches still answered. What each of the four logs is in
[`cmd/dispatch/doc.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/doc.go).

The other three series count this server's calls to GitHub, from every part of Dispatch, the calls
signed with the App's own credential included. `envoy_dispatch_github_requests_total` counts each
call, labelled `installation`, `resource`, `caller` and `status_class`. `installation` is the
installation whose token the call carried, `app-<id>` for a call the App's own credential signed
(the App's id, else its client ID), or `none`. `resource` is the budget GitHub named for the call
(`core`, `graphql`, `search` or another), or `none` where the answer named none or there was no
answer. `caller` is the part of Dispatch that made the call, one of the kinds the
[rate reading](#github-rate-reading) lists. `status_class` is `2xx`, `3xx`, `4xx`, `5xx`, or
`error` for a call that got no answer. `envoy_dispatch_github_request_seconds` is a histogram of the
seconds each call took to its answer's headers or to its error, labelled `resource` and `caller`,
in buckets up to 20 seconds, the client's own limit on a call.
`envoy_dispatch_github_graphql_points_total` counts the GraphQL points that the calls with an
installation's token cost, labelled `installation` and `caller`: how far each answer raised
GitHub's used count over the largest that this server's earlier answers had named in that hour,
none for an answer with none before it, such as the first of an hour. GitHub's used count covers
the whole installation, so a rise can include points another server or program spent. An answer
of `304 Not Modified` and a call to `GET /rate_limit` cost nothing and are in none of the three.
No label holds a repository, a path or a token.

`envoy_dispatch_auth_duration_seconds` is a histogram, labelled `credential` (`cookie`, `iap`,
`header`, `personal_token`, `broker_token`, `shared_token`, `service_token` or `none`), of the time
each request and each socket upgrade spends resolving its credential and in the limited-token and
scope gates, summed over every place it does so without counting handler work between them, with
buckets `0.0025`, `0.005`, `0.01`, `0.025`, `0.05`, `0.1`, `0.25`, `0.5` and `1` second.

`envoy_dispatch_http_request_duration_seconds` is a histogram of the server's time for each
request it writes a request line for, labelled `method`, `route` and `code`: from the route taking
the request to the end of its answer's last write, or, for an answer that streams (a websocket's
upgrade, an event stream, a file download), to its first byte. `method` is a method a route is
mounted under, with `HEAD` beside `GET`, or `other` for any other method. `route` is the route
pattern the request line names, or `unmatched` or `refused`. `code` is the status class, `1xx` to
`5xx` (a status of 600 or more counts as `5xx`), where a request its client closed counts as `4xx`
and one whose handler panicked as `5xx`. Those two read the request as its handler left it, so
they reach a reply; an answer that streams keeps the class it was counted under at its first byte.
Its 26 buckets run from 5 milliseconds to 60 seconds and hold each response-time limit Dispatch is
judged by (0.3, 0.5, 1, 2 and 2.5 seconds), so the count of requests at or under a limit is exact.
A series appears at the first request it counts. `/healthz`, `/livez`, `/metrics` and the web
app's pages and files write no request line, so they are not timed.

`envoy_dispatch_csp_reports_total` counts each Content-Security-Policy report that `POST /api/csp-reports` took, labelled `directive`, the directive the report names, or `other` for a name the CSP standard does not have, and `format`, `csp-report` or `reports+json`, the form the browser sent it in.
`envoy_dispatch_csp_reports_refused_total` counts each request the route refused, labelled `reason`: `too_large` for a body over 64 KiB or of more than 100 reports, `not_a_report`, `content_type`, and `rate` past the route's limit of 10 reports a second with a burst of 100, for each server process.
A refused request writes no report line, so the two together say whether the count of reports is whole.
Both labels take a fixed set of values, though anyone who reaches the route writes them.

## GitHub rate reading

Each server with the GitHub App's private key reads the App's rate counters: at start, every 10
minutes, and in the last minute before each counter reset of any installation. A reading is due 45
seconds before a reset, or at once when the reading before it ended inside that last minute. Each
reading lists the App's installations, reads first the ones in a counter's last minute, and logs
one `github_rate_reading` line for each live one to stderr. An installation GitHub lists as
suspended has no line, since GitHub mints no token of it; the server logs `dispatch: skipped a
suspended GitHub App installation` once for it. The line is JSON, though the rest of the log is
text, so a log store such as Cloud Logging keeps its fields. A reading sends each live installation
one REST core request; an unchanged answer returned as `304` costs no rate-limit point.
It sends one more request when the server lists the installation's repositories again: at
its first reading, and after GitHub no longer has the repository it read before. It holds:

- `program` (`dispatch`), `process` (the server's host name), `process_started_at` (when the
  server's process started, in RFC 3339 with nanoseconds) and `project` (empty). A restarted
  server keeps its host name and counts its own calls from zero again, so `process` and
  `process_started_at` together name one run; a `github_rate_conflict` line carries both too.
- `app_id`, `app_slug`, `owner` and `installation_id`, which name the installation, and
  `installations`, how many installations the list held, suspended ones included. The App's id and
  slug come from the
  fresh installation list, which names both for each installation, so a renamed App does not keep
  its old slug until the server restarts. The server asks GitHub's `GET /app` only when the list
  names neither, and a failure there fails no reading.
- `permissions`: each permission the installation grants the App, with its access, as the
  installation list named them. It is `{}` when the list named none, and it is on the line of a
  reading that failed too. A permission the list names with a value that is not text is left out.
- `before_reset`, true when the line was written in the last minute before a reset of one of this
  installation's counters, including on a regular pass. A reading that failed there is a
  `before_reset` line too, with its `error`: that minute was tried and read nothing. Once a line of
  an installation is written in a counter's last minute, the server takes no other reading for
  that reset, even when GitHub's next answer names the reset a second later. If that line failed,
  the hour has no last-minute reading of that counter: the server does not ask GitHub again until
  the reset.
- For the REST core counter and the GraphQL counter: `core_used`, `core_limit` and `core_reset`,
  and `graphql_used`, `graphql_limit` and `graphql_reset`, with each reset in RFC 3339 UTC. The
  used count is the largest observed in the established window, not necessarily the latest answer.
- `core_own` and `graphql_own`: the calls this server made on that counter since its last reset,
  by the part of Dispatch that made them. Those are `architecture_import` and `delivery_reconcile`
  (the import a push of a source's branch starts counts as `architecture_import` too),
  `ci_reconcile` and `ci_verify` (the legacy polling loops), `ci_results_repair` (the delivery reconcile's CI-results repair),
  `ci_repair` (the [CI repair](/legion/dispatch/server/ci-repair/) the delivery reconcile's pass
  runs), `parent_pull_requests` (the delivery reconcile's hourly read of the pull requests of a
  fork's parent, with the fork's token), `merge_window` (the
  merge window's reconcile and its evaluator, including the reads that confirm the conflict
  worker's token mints), `merge_group_cancel` (the cancel worker), `merge_bot` (the merge bot's
  reads), `merge_state` (the merge-state reader: its queries of pull requests' `mergeable`, and
  for a topic record its reads of an installation's repositories), `webhook_intake` (the delivery
  intakes), `results` (results reads, including check-run listings only in legacy serving),
  `proxy` (the GitHub proxy), `api` (every other route of the API), `rate_reading` (the reading
  itself) and `other` (a call no part of Dispatch names, which none makes).
  `webhook_redelivery` appears only if the sweep calls GitHub with an installation's token; today
  it calls with the App's own credential alone. The merge-group cancel calls with the cancel
  App's tokens, so its calls count under the cancel App's installations, which the reading never
  prints, since it lists the primary App's installations alone; the cancel's `dispatch: merge
  group cancel request` lines carry those calls and their rate headers instead.
  Its calls with the cancel App's JWT appear in `app_jwt_own` under `merge_group_cancel`.
  The account link's calls (`githuboauth`) count in neither own count: GitHub charges none of them
  to an installation, since its `/user` read spends the person's own limit and its token requests
  and revocation the App's OAuth client's.
  The first counted call from each code path that names no kind logs a JSON `github_call_untagged`
  warning with the request's method, path, installation and caller stack.
- `graphql_points_own` and `graphql_points_bound`: the GraphQL points of this server's own calls
  since the counter's last reset, by the part of Dispatch that made them. `graphql_points_own`
  holds the measured points: how far each answer raised GitHub's used count over the largest that
  this server's earlier answers had named in that hour. `graphql_points_bound` holds, for each
  answer that had no such count before it, such as the first of an hour, the whole used count it
  named, which includes its own cost. Both can include points other servers or programs spent, so
  each is an upper bound of the points of the answers it counts. Their sum is the largest used count
  this server's answers named in that hour, so it bounds the points of every call of this server's
  that GitHub charged up to that answer.

A reading of an installation that has used its whole budget still carries the counters. Its reads
are sent even while every server holds back its other REST calls of that installation for that
primary limit, and GitHub names the counter in a refusal too: about 6 + 2N core calls an hour of
each such installation from each server, N being the App's installations. A secondary limit is
different: GitHub asks a client to send nothing while one holds, and may ban an integration that
goes on. So once GitHub answers one of this server's calls with an installation's token with a
secondary limit, the server sends that installation's reading nothing for the full wait GitHub
names: `Retry-After`, else until `x-ratelimit-reset` when the answer has no requests remaining,
else one minute. The line carries the hold as its `error`. While `github_rate_limits` keeps a hold
on every transport of the installation, the reading sends nothing with the installation's token
either, and its line carries that hold as its `error`: a secondary limit another server met, or a
limit a release before migration `20261222194400` recorded, whose kind no server can tell. A
reading that fails carries
`error` in place of the counters: when GitHub refuses the installation's token mint (a limit that
refusal names is still recorded in `github_rate_limits`, under the App's scope), the core read
gets no answer or an answer without the counter, `GET /rate_limit` is refused, or a counter resets
before the server reads its own-call counts. A zero-used answer
is an idle counter: it starts no window and moves none. While a window is live, a non-idle reset
more than five minutes from its first reset produces a separate `github_rate_conflict` diagnostic.
For the reading's own conflicting answer, it carries `counter`, raw `core_used`, `core_limit`
and `core_reset` (or the `graphql_` fields), and the reading's `program`, `process`, `app_id`,
`owner` and `installation_id`. Its reason is in `conflict`; the diagnostic has no `error` field.
Include those raw used counts when measuring an owner's hourly peak: they can exceed the held
counters on the normal reading, which also has no error.
Accepted resets cannot extend the window beyond five minutes after its first reset. Each
accepted answer's own reset schedules its last-minute reading. A new window starts only after
the stored reset passes. An `error` holds at
most 1,024 bytes: a longer one is cut at a whole character and ends with the length it was cut
from. So a reading logs a line for each live installation listed. A list that holds no live
installation logs one line with its `error` and no installation: `GET /app/installations listed no
installation of the App`, or `listed only suspended installations` with the list's count. A list
that fails logs one line with its `error` for each installation the server holds from its last
answered list, with that list's `owner`, `permissions` and `installations` and `before_reset` from
the resets the server knows, or one line with no installation where it holds none. A reading that
fails keeps the resets the server read before, so the reading before those resets is still taken.

GitHub counts every caller of an installation together. Its used counts are REST requests or
GraphQL points, while the server's own counts are answered calls. A GraphQL query can cost several
points, and a refused REST call can cost nothing, so subtracting the own counts does not measure
the use of the other servers or programs. A call that only the App's own credential makes, such as
the webhook redelivery sweep's, the installation list, an installation lookup or a token mint, is
charged to no installation, so neither own count holds it: the line's `app_jwt_own` counts those
calls instead, every one GitHub answered since the server started, by the part of Dispatch that
made them. `/metrics` counts them with every other call (`envoy_dispatch_github_requests_total`,
under the installation `app-<id>`), a call GitHub did not answer among them, with the status class
`error`. No count holds a call to GitHub's `GET /rate_limit` endpoint, nor an answer of
`304 Not Modified`, which GitHub does not charge. A read of a repository that is named
`rate_limit` is counted.

### Native cost receipts

Dispatch also emits `github-native-cost-receipt/v1` JSON records to stderr from its one shared
GitHub counter. The stream starts before its installation-sending clients, keeps one immutable
execution ID across the interval, checkpoints every minute even without requests, and closes at
orderly shutdown. Keep each participant's full stream from its opening receipt through its close
or its first checkpoint after the approved interval, including requests that span a boundary. A
restart is a new participant, even on the same host.

The legacy own-call fields above remain counts. Native receipts keep HTTP-attempt counts,
answered REST request units and received GraphQL primary points separate, by caller and
installation. REST request units include answered 304 and `/rate_limit` requests; they do not
claim charged REST points. A GraphQL price, including zero, is retained before pacing or an
early error return and is not discarded by a reset change.

Use the shared reader, built from its pinned checkout root, with an approved
`github-native-cost-manifest/v1` manifest:

```sh
BIN=/absolute/owned/scratch/github-native-cost
MANIFEST=/absolute/path/manifest.json
go -C packages/envoy build -o "$BIN" ./cmd/github-native-cost
"$BIN" --manifest "$MANIFEST"
```

Run the binary directly, not with `go run`, to preserve `PASS`/exit 0, `FAIL`/exit 3 and
`UNKNOWN`/exit 4. The manifest fixes the prospective half-open interval, deployed revision, App,
caller, repositories, sending installations and separate native budgets before outcomes. Supply
independent deployment/process membership for every eligible execution, including quiet senders,
joins and leaves; do not derive that population from cost logs. The reader checks the supplied
population against stream sequences, attempt pairing and start/closing coverage, but cannot
authenticate the census or its approval. Missing membership or receipts, unknown installations,
unfinished or unpriced judged-caller attempts and unbounded timeout penalties leave the result
`UNKNOWN`, without a passing budget verdict. Boundary uncertainty is reported as lower/upper
amounts: PASS requires every upper amount within budget; FAIL requires a lower amount above
budget with complete evidence. Sampled installation usage is never a caller charge or budget,
and reading-only historical inputs remain `UNKNOWN`. `packages/envoy/githubrate/native-cost.md`
publishes the complete schemas, membership rules, JSON result fields and reusable
PASS/FAIL/UNKNOWN fixtures.

## GitHub API use

Each server connected to NATS publishes its GitHub API use on Envoy's notification stream every minute, at each
whole minute: one `github_rate` message for each scope of its set, also in a minute with no call.
The set is each live installation the rate reading last listed (none until its first list; a list
GitHub refuses keeps the installations listed before it), the App (its numeric id, `DISPATCH_APP_ID`;
a server without it publishes no App message), the merge-group cancel's App
where the cancel runs, and the server's none scope, which holds the calls under no installation and
no App. An installation the next list leaves out gets one last message with `leaving` true. The
messages make no call to GitHub: the windows and calls are the server's own count, from GitHub's
answers.

The subjects are `notifications.envoy.github_rate.<account>._` for an installation,
`notifications.envoy.github_rate._app.<app id>` for an App and
`notifications.envoy.github_rate._none.dispatch`; the stream `ENVOY_NOTIFICATIONS` stores them, for
ClickHouse's durable and for no session, under the
message id `github-rate.dispatch.<deployment>.<process>.<process start, Unix ns>.<scope kind>.<scope id>.<seq>`,
which is the envelope's `source_event_id` and `dedupe_key`, so a message stored twice is one row in
ClickHouse. Each message carries the scope, the server's deployment (its pod name less the
ReplicaSet's suffixes), process (`<host>/<pid>`) and start, a `seq` from 1 for each scope since the
start, `read_at` and `previous_read_at` (null on `seq` 1), the installation's live rate windows
(limit, remaining, used and reset of core and GraphQL), the calls since the scope's last message by
caller kind, rate resource and status class (`2xx`, `304`, `3xx`, `4xx`, `5xx`, `error` for a call
GitHub did not answer, or `refused` for a call the server refused before sending because a hold of
its own was in force, under the resource it would have spent), every caller kind of the server
listed with no calls where it made none, and the holds the server set or extended since then with
their cause. A refused call is counted in the messages alone, not on `/metrics`. A hold's id is
`<scope>@<start in Unix milliseconds>` for a hold that stops every call of its scope or one
caller's calls, and `<scope>/<resource>@<start in Unix milliseconds>` for a hold that stops one
REST resource, so an installation's REST-only limit is three holds, of `core`, `search` and
`code_search`, and an App's or a user's one, of `core`: the start is the hold's row's `started_at` in
`github_rate_limits`, which every write of the same cause keeps while the hold lasts, so two
servers that write one live hold name one hold. One continuous hold is one `hold_id`: holds of one
scope that stop the same calls for the same cause and overlap are merged, and a hold extended after
an earlier message carried it comes again under the same id with the later end. Every time is RFC
3339 in UTC. A message takes at most 65,536 bytes in the stream, its subject, headers and checksum
included: a minute whose one message would take more goes as parts, each a message of its own under
the next `seq`, the first with the windows, then whole callers, then whole holds, every part with
the minute's `read_at` and `leaving`. Each message stays in an in-memory buffer until the stream
acknowledges it. Each pass first reads ClickHouse's durable `clickhouse-notifications`, and buffers
each minute's messages while none of its filters covers `notifications.envoy.github_rate.>`. Once
the durable reads the
lane, the buffered messages are published in order with their original read times and sequence
numbers. A message the stream does not take stays buffered with every message after it, and the
next pass sends it again under the same message id, so the stream keeps one copy even where it
stored the first send and its acknowledgement was lost. The buffer holds at most 1,024 messages and
16 MiB of accounted data; if it fills, it drops the oldest messages and leaves their sequence
numbers as gaps, which a reader reads as minutes not collected. It logs one WARN when it starts
dropping (`github rate message buffer full; dropped messages leave gaps in their seq`), and one
WARN with the count once the buffer is empty again or the server stops (`github rate messages
dropped from a full buffer; each is a gap in its seq`).
On a normal stop the server keeps publishing until it has stopped serving: the HTTP drain and the
intakes' stop come first, so the GitHub calls they make are in its last messages. It then waits up
to five seconds for the durable, and no later than its exit deadline, 25 seconds after the signal,
and publishes the buffered messages and a final `leaving` message for each live scope, sending
again once a second what the stream does not take. If the durable is still not ready at that bound,
it logs how many buffered and `leaving` messages it did not send and exits without publishing; a
message the stream still has not taken at that bound is counted in one WARN (`github rate shutdown
could not deliver all messages`).
The server logs one WARN when it starts waiting (`github rate messages buffered until their reader
reads them`) and one INFO when it publishes (`github rate messages published: their reader reads them`).
It logs one WARN when its
messages start failing (`github rate messages not published; they stay buffered and are sent
again`), as each does while the hub's `ENVOY_NOTIFICATIONS` does not carry
`notifications.envoy.github_rate.>`, and
one INFO when they are taken again (`github rate messages published again`). Calls counted under a
scope outside the set, or an App counted under its client ID where `DISPATCH_APP_ID` is unset, are
in no message: each pass lets them go, and the server names each such scope once at WARN (`github
rate calls of a scope outside
the process's set are not published`). They still count in the GitHub series on `/metrics`.
`envoy_dispatch_github_rate_publications_total{result}` counts each publish by its result:
`stored`, `duplicate` or `failed`.

## Behind a proxy

A page's live updates ride one WebSocket per tab, `GET /ws/live`. A browser keeps WebSockets apart
from the six connections it opens to a host for ordinary requests, so a socket that stays open
never takes one of them. That holds only while the load balancer or proxy in front of Dispatch
does not advertise HTTP/2 extended CONNECT (`SETTINGS_ENABLE_CONNECT_PROTOCOL`): a browser that
sees it runs the socket inside its HTTP/2 connection instead, and pages can hang until the tab is
reloaded. From a checkout of this repository with `bun install` run,
`bun scripts/e2e/lib/h2-settings.ts https://<dispatch>` prints the settings the proxy sends and
exits 1 when it advertises extended CONNECT, 0 when it does not or speaks no HTTP/2, and 2 when it
gets no answer. Run it after any change to the proxy.

An open document keeps a second WebSocket, `GET /ws/doc/<id>`, for as long as it is open. Each
socket carries a message while the page is quiet: Dispatch writes a heartbeat to `/ws/live` every
15 seconds, and on `/ws/doc` the page's document provider renews its presence every 15 to 18
seconds, which ygo sends back to it. A page connected read-only gets an empty presence reply
instead: a closed issue's document, and also a page on an open issue whose `schema_version` no
longer matches the server's, such as a tab left open across an upgrade. A proxy whose idle timeout
is longer than about 20 seconds therefore never closes either one.

`DISPATCH_TRUSTED_PROXY_RANGES` lists the proxies whose `X-Forwarded-For` Dispatch trusts: comma-separated CIDR ranges, each written as its network, such as `10.129.0.0/23`.
It is empty by default, so Dispatch trusts no proxy, and a range of length 0, such as `0.0.0.0/0`, refuses the start.
So does an IPv4-mapped IPv6 range, such as `::ffff:10.129.0.0/119`, which no peer is ever inside, since Dispatch reads each peer's address as the IPv4 address it holds: write it as an IPv4 range.
The setting decides the caller address of each request, which the access log names in `address` and the broker token check's per-address limit counts.
From a listed proxy, the caller address is the entry second from the right of the one `X-Forwarded-For` line: the client address that a proxy such as Google's internal Application Load Balancer appends before the address of its forwarding rule.
An IPv6 client is keyed by the /64 that holds its address, since one host or one site holds a whole /64.
Dispatch never reads an entry to the left of it, because the caller wrote it.
A request from a listed proxy whose header that proxy could not have written is answered `400` with the code `FORWARDED_FOR_INVALID`, before any credential is read.
Such a header is not one line, holds fewer than two entries, or has a second entry from the right that is no IP address.
So a proxy that appends the client alone cannot be listed.
A request from any other peer keeps the rightmost `X-Forwarded-For` entry as its caller address, or the connection's own address when there is none.
On `envoy-infra`'s `gcp:Dispatch`, `trustedProxyRanges` renders the setting.

Dispatch keeps an idle client connection open for 650 seconds.
An internal Application Load Balancer keeps an idle connection to a backend for 600 seconds, a value Google fixes, and asks for a backend idle timeout above it.
A server that closed an idle connection first could close it at the instant the balancer sent a request on it, and that request would fail with a `502`.

## Running more than one copy

Dispatch runs as more than one server against one database, so a new version rolls out without
taking Dispatch away from everyone. Run the new image's `migrate` step while the old version
serves, then start the new version with `DISPATCH_MIGRATE_STEP=on`. With the step off, the
new version does the release work at boot, and its `/readyz` also waits for the optional indexes
it builds after it starts serving. An optional index's migration that `/readyz` still names after
the server logged `dispatch: apply deferred index migrations` as an error means its build failed;
`envoy-dispatch migrate` or a restart builds it. Wait for `/readyz` to return `200` on the new
processes before sending them traffic or stopping the old version. Three things have to be true
first; Dispatch checks the first for you.

- **Give every server the same `DISPATCH_SIGNING_KEY`.** A sign-in made on one server is checked by
  whichever server answers next, so each server must accept the key the others sign with. Left
  unset, each server makes a key of its own in its own data directory. Each server records the
  servers that are running in the database, with a fingerprint of each key that reveals nothing of
  it, and a server whose keys a running server does not share refuses to start: it logs why,
  naming the other server and the steps of [changing the session key](#changing-the-session-key),
  and exits before it serves anything.
  Before it exits it waits up to the [registry's live window](/legion/dispatch/reference/limits/) and one more
  [heartbeat interval](/legion/dispatch/reference/limits/) for the other server to stop reporting in,
  so a server started right after another was killed, which never removed itself from the database, starts once the killed server's record lapses.
  A server that is running keeps reporting in and keeps it refused.
  A rolling update to a changed key stalls the same way on the first new server while the old ones keep serving.
  A server that stopped reporting in for longer than the [registry's live window](/legion/dispatch/reference/limits/) (frozen, or cut off
  from the database) is not counted meanwhile, so it checks its keys again before it counts once
  more: beside a running server whose keys it does not share, it logs why, finishes the requests
  it is answering, and exits 1.
- **Give every server the same embedder settings.** Each stored vector records the embedder that
  made it, and each server drops the vectors another embedder made and embeds that text again, so
  two servers set up differently keep replacing each other's work. A rollout that changes the
  settings settles once the last old server stops. For the same reason, a new model on Azure goes
  under a new deployment name: the name, not the model, tells the vectors apart.
- **Every migration leaves the version before it able to read and write the database**
  ([Migrations](#migrations)), because a rolling update runs both versions against the one
  database while it lasts.

Timer loops, including the [HNSW freeze](#hnsw-heap-freezing), the [index upkeep](#index-upkeep) and the legacy CI reconcile, record each pass in `duty_passes` under a named session-level advisory lease.
Each loop runs once per period across the servers.
The lease pool also reserves the legacy CI verify loop's own lease, even when the server is serving the event-fed CI record and runs neither legacy loop.
Each lease caller reserves a connection by name at boot, and Dispatch refuses to serve unless the reservations match the lease pool's size.
The [lease pool](/legion/dispatch/reference/limits/) also reserves connections for the six callers of the three take-over intakes' holds, the two callers of the CI intake's hold and the two callers of the keyword fill's hold.

A second server also costs connections, and Postgres counts them per server.
Each server opens connections up to the [pool limits](/legion/dispatch/reference/limits/) for requests,
for the work it runs once across the servers (the one-shot boot repairs share one connection), the intakes' holds and the keyword fill's hold,
for saving what people type in documents, for loading documents, for compacting documents,
for the background fill of documents' display trees, for the health check, for publishing notifications,
for reading where the event log is safe to stream from (the event horizon), and for its entry in the list of running servers,
which it renews at the [registry heartbeat interval](/legion/dispatch/reference/limits/).
It also holds [listener connections](/legion/dispatch/reference/limits/) open while it runs.
The [connections that wait on Postgres notifications](/legion/dispatch/reference/limits/) are for delivery, the live socket's event-feed relay, publishing notifications,
and one that the server shares for everything else, its document sessions and the waking of its background work when the rows that work reads change included.
The other servers on the same database find each server by the name of that shared connection.
A separate connection sends the cursors of the server's document sessions and its questions and answers to the other servers about a document.
It opens the first time the server has one to send.
A document edit's own notification goes out in the transaction that writes the edit, and needs no connection of its own.
The [connection budgets for one server and for two servers](/legion/dispatch/reference/limits/) show why two servers at their ceiling exceed the default Postgres limit of 100.
Check the database's connection limit before you start the second server: a limit sized for one server, with whatever else uses that database counted in, is the thing that runs
out.

Each Dispatch server process has a ceiling of `ConnectionsPerProcess` connections, which include its `LeasePoolSize` lease connections, its `HNSWFreezeConnections` direct work connections for the HNSW freeze and its `IndexUpkeepConnections` direct connections for the index upkeep; the [operating limits](/legion/dispatch/reference/limits/) page gives each value.
The HNSW freeze and the index upkeep each use one lease reservation and those direct connections.
Those direct connections remain unscaled even in a budgeted test process, and the lease pool's test minimum is four.
Count serving, surge and terminating Dispatch processes together when sizing a roll, and with `DISPATCH_MIGRATE_STEP=on` the `envoy-dispatch migrate` process beside them.
A PostgreSQL instance permits as many Dispatch processes at this ceiling as `ConnectionsPerProcess` fits whole into `max_connections` less `superuser_reserved_connections`: `floor((max_connections - superuser_reserved_connections) / ConnectionsPerProcess)`.

What a reader sees while two servers are serving:

- Nothing they write is lost, whichever server takes it. Every edit of a document is appended
  under that document's lock, edits made at the same time merge rather than overwrite, and the
  stored history holds all of them.
- Notifications are published by one server at a time, so a second server does not reorder an
  issue's notifications. When the publishing server stops, is killed or loses its connection to
  NATS, the other takes over within ten seconds; the health check's `outbox_publisher` says which
  server publishes. A publishing server whose NATS goes silent without the connection dropping,
  while it has nothing to send, is found out only by its next send, which waits five seconds for
  NATS to answer and then two for a probe of the connection: the other server then takes over
  within ten seconds of the next notification, not of the moment NATS went silent.
- Two people on one document see each other's typing, cursors and presence, whichever server each
  one is on. Each server tells the others through Postgres, so this works while the message bus
  is down. A read never returns text older than what is stored. An agent's edit sees what a
  person on another server just typed, when that server answers within half a second.
- A document session stays open while the other servers write. The server closes it, and its
  browsers reconnect, in these cases only:
  - The document's stored history is replaced, for example by a rebuild.
  - Its issue closes or reopens. The editors on every server reconnect read-only or editable to
    match.
  - The session fails on its server, which then reloads it.
  - Its server shuts down while an editor is connected.
- A server keeps an edit that it took before an issue's close was saved, or up to 2 seconds after
  that, even when the edit reaches the database after the close. An edit typed while the close is
  still being saved is kept too, however long the close takes. The server refuses an edit that it
  took later than that, and the session reconnects read-only.
- When a server's listener connection to the database drops, the server reconnects. Its first
  wait is 1 second, plus up to half again. Each next wait doubles, up to 30 seconds plus up to half
  again, so one wait can last 45 seconds. Until it reconnects, the editors open on that server do
  not receive the other servers' edits and cursors. They catch up when the connection is back. In
  that time a read through the API still returns the stored text. Nothing anyone writes is lost,
  except an edit to a document whose issue closed more than 2 seconds before (above).
- During the rollout that brings this version, a server of the earlier version behaves as before.
  It still closes a session that falls behind, and its browsers reconnect. It sends no cursors to
  the other servers and shows none of theirs. It does not act when an issue is closed or reopened
  through a server of this version, so its open sessions of that issue keep the access they had.
  A document that the close or reopen writes is the exception. A close writes the issue's open
  asks into their documents as resolved, and a reopen writes them open again. The earlier server's
  session of such a document falls behind, so it closes, and its browsers reconnect with the
  access the issue now allows.

- A page of either version keeps loading.
  With `DISPATCH_MIGRATE_STEP=on`, `envoy-dispatch migrate` stores the new version's dashboard files in the database, and the server waits for them before taking traffic.
  With the step off, each server stores its version's files at startup and does not start if it cannot store them.
  A database that refuses the write, or a file over 8 MiB, fails `migrate` or that start, and the earlier version keeps serving.
  Storing a version already stored writes no file again.
  Publication includes the `.br` and `.gz` copies and each chunk's source map.
  Dispatch never serves source maps from the dist: `/source-maps` and every path below it answer `404`;
  a signed-in caller reads one at `GET /api/v2/source-maps/{file}`
  ([HTTP API](/legion/dispatch/reference/api/)).
  After storing them, Dispatch deletes the files no version still needs: it keeps every version a running server serves and the 20 versions most recently stored or started.
  A failed deletion fails `migrate`; a start with the step off logs it and goes on.
  A server registers only once its version's files are all stored. When an older server's deletion removes them first, the server waits for them to be stored again, and `/readyz` names `assets` meanwhile.
  Registration checks the build row and its asset links under the registry lock.
  If an older build's prune removes the row before registration updates its serving-start time,
  registration rolls back and waits for publication again.
  Asset pruning takes the asset lock and then the registry lock before reading live builds.
  Publication records no serving commit; the process registry records that commit, and the
  build's first serving registration starts its page-retirement clock.
  Each server serves both versions' files from the database, so a page one server sent finds its files whichever server answers next.
  A version older than the first that stores files stores nothing, so a roll away from one of those versions can still leave a page asking for files no server has.

- A document that a server of the earlier version removes or makes again during the rollout can
  leave this version's record of it out of step: `envoy-dispatch census --store` then names it
  `orphaned` or `gone`. An `orphaned` line says `no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone`.
- Once the rollout is done, run `envoy-dispatch backfill-graph-store`. It gives each run of the
  command bar recorded before this version its interaction node, and it clears each `gone` line.
- A comment that a server of the earlier version writes during the rollout, and a document block
  it indexes then, can keep a record that names no project: `envoy-dispatch census --store` then
  names it `unscoped`. Once every server runs this version, run
  `envoy-dispatch backfill-graph-store` again, which gives it its project.
- The dashboard's build check offers **A new version is available** only once every server runs
  one version, so while two versions are serving it tells nobody to reload. A page that receives
  an event it cannot read offers the same notice at once, even during the rollout; a Reload then
  can load the earlier version again, which offers it again at the next such event, and nothing
  is lost. A page that fails to load one of its files reloads itself, at most three times in five
  minutes.
- Every page names its version to Dispatch. Once every server has run one version for an hour,
  and no server of another version has run in that hour, Dispatch closes the live connection of a
  page of another version, which then offers the same notice, even if its reader dismissed it,
  and receives no live updates until it reloads. The hour counts from when the last server of
  another version stopped, so a rollout that took longer, a rollback, and a rollout stopped
  halfway and undone each give open pages their hour. A page in a background tab reloads itself
  instead, within the same budget of three reloads in five minutes, unless it has a change still
  being sent, an open dialog or a field with text in it. While two versions are serving, no page
  is closed for its version. A version's hour starts when its first server registers to serve, not
  when `migrate` stored its files.
- Signing in works whichever server each step reaches, and a sign-in made on one server is good on
  the other.

Dispatch announces a new version on NATS (`server.started`) once every running server serves it,
not as each one starts: a rollout announces once its last old server has stopped, restarting
servers on the version already announced announces nothing, and rolling back announces the
earlier version again.

### Delivery-rank cutover

The release that ranks the issues of every project by one board order across projects reads no
project's delivery-rank setting: `deliveryrank`, the merge window and
`POST /api/v2/delivery-rank` (the [HTTP API reference](/legion/dispatch/reference/api/)) all
follow that one order. The release before it ranks each project by its row of
`project_rank_orders` and refuses to rank a project whose value it does not know. While the
release rolls, a server of each release answers by its own rule until the delivery-rank cutover
(`api.DeliveryRankCutover`); from the cutover on, a server of the earlier release answers no
rank.

The startup announcer makes the cutover in the transaction of the pass that holds the announcer's
lock and finds every live server process serving this release's own stamped commit
(`startup.Deps.Agreed`), whether or not that pass inserts a `server.started` row, so the cutover
waits for the last live server of the earlier release and commits with that agreement or not at
all. Every later pass that finds the fleet agreeing on such a build reads that the cutover is made
and writes nothing, and a process of an unstamped build, which serves no commit, never agrees and
never makes it.

The cutover stores `one_board_order` in every row of `project_rank_orders`, inserts a row holding
it for each project that has none, and makes it the column's default, which the row of every
project created after it takes, whichever release creates the project. It appends one
`project.updated` to every project, with the project row as every `project.updated` carries it,
whether or not the project has a Legion setting (`legion_settings`), as Dispatch's system actor
`delivery-rank-cutover`, and the outbox publishes each under the summary `project updated:
delivery rank: one board order across projects`. It reads the projects under the table lock its
default takes, which waits for every project create in flight and holds the next one back until
the cutover commits, so it
sees every project created before the cutover, and it takes their owner locks then, before its
first append. Those events move every project's `last_seq`, the cutover's one write of `projects`,
so a Legion daemon that read a decision before the cutover discards it once it hears its project's
event, since that decision read an earlier sequence of the project. The cutover waits for two
kinds of lock, the table lock its default takes and then the owner lock of every project, and each
wait is bounded at 500 ms, below Postgres's one-second `deadlock_timeout`, so in a lock cycle with
a request the cutover gives up first and the announcer's next pass, five seconds later, tries it
again.

A server of the earlier release that serves after the cutover still answers its project reads,
whose answers list `rank_order` as `one_board_order`. It answers
`POST /api/v1|v2/projects/{key}/delivery-rank` with no decision, since it refuses a value it does
not know, and its merge window evaluator stands down on every pass and posts nothing, so only this
release posts verdicts. Like every decision over the fleet, the agreement counts a process silent
past the [registry's live window](/legion/dispatch/reference/limits/) as gone, so a server of the
earlier release that falls silent and serves again after the cutover answers no rank either.

A rollback to the earlier release runs migration
`20261207062052_project_rank_orders_one_board_order`'s rollback script first, which puts every
project on `board_rank_alone` and narrows the check ([Migrations](#migrations)).

## HNSW heap freezing

Dispatch freezes every table it may vacuum before wraparound autovacuum is due, with index cleanup disabled.
The HNSW freeze (`packages/envoy/internal/dispatch/hnswfreeze`) runs independently of NATS and the embedder.

Its fixed hourly ticker starts at boot, under the normal `hnsw-freeze` duty lease.
Each pass reads from `pg_class`, in every schema, each relation the login may vacuum: each table, partition or materialized view, the application's tables and the database's own catalog tables alike.
It never reads a partitioned parent, a temporary table or a catalog that every database of the instance shares.
A partitioned parent holds no rows and has no frozen transaction ID of its own, VACUUM skips another session's temporary table, and a database may vacuum a shared catalog only with `MAINTAIN` on it.
The login may vacuum each relation it holds `MAINTAIN` on; when it owns the database, or is a member of the role that does, it may vacuum every relation that is not shared.
A relation it may not vacuum is in no pass and no line.
A relation's age is the older of its own transaction-ID age and its TOAST table's.
It freezes only relations with an age strictly greater than `autovacuum_freeze_max_age - 50000000`.
It runs `VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE)` outside an explicit transaction.

The direct per-pass connection comes from a copy of the store's connection configuration, names itself `dispatch-maintenance:freeze` and holds no shared request connection.
Only the VACUUM has `lock_timeout=30s`, `statement_timeout=0` and `transaction_timeout=0`, so a role or database default cannot end a long freeze.
Following catalog reads use the connection's original settings.
An ordinary autovacuum yields when PostgreSQL cancels it for the lock request.
A wraparound autovacuum does not, and the job logs `lock_not_taken` and leaves the table to a later pass.
No session is cancelled or terminated by the job.

The VACUUM backend also takes a nonblocking session advisory work lock in the two-int namespace `FRZE` (`0x46525A45`), key zero, for the whole pass.
This guard remains with a busy backend if a process dies before that backend ends, even if the idle backend holding the normal duty lease has exited.
A successor that finds this guard held skips and retries only at a later normal pass.

Cleanup unlocks on ordinary successful completion, then closes the connection.
Cancellation and errors close it without sending an unlock.
The dial and cleanup each have a five-second bound.
A running VACUUM has no statement deadline.

Each qualifying relation gets `msg="dispatch: HNSW freeze"`, `table`, `age_before`, `outcome=done|lock_not_taken|error`, `duration` and `verbose` with the raw heap VERBOSE summary.
A completed line also has `age_after`, read after the VACUUM as `age_before` was read, the older of the relation's own age and its TOAST table's, the relation's actual catalog `relfrozenxid`, `cutoff`, `cutoff_age` and `index_scans`.
`reported_new_relfrozenxid` is present only when PostgreSQL reports a new value.
A successful unchanged freeze under an old snapshot can omit that report.
The actual catalog value is still read and logged.
The notice handler matches the exact heap, never its separate TOAST summary.
PostgreSQL 18 sends one notice for each relation, the heap's and then its TOAST table's, and writes a double quote inside a relation's name unescaped, so `vacuumreport` reads the name up to the last `": index scans` of its line, not up to the next double quote.
When the server's shutdown cuts a pass short, each remaining qualifying relation still gets its line, with `outcome=error` and the shutdown's `context canceled`, and the lines below still follow them.

After its last VACUUM, each pass that read the catalog logs one INFO `dispatch: freeze oldest relation`: `relation`, the relation with the greatest age that the job may freeze, its `age`, and `read_at`, when that age was read.
A read that fails logs the same message with `error`.
The [index upkeep](#index-upkeep) reads the same relation: it starts no rebuild while that relation is past the threshold above, and cancels a running rebuild once its age reaches `autovacuum_freeze_max_age - 25000000`.

The first successfully read pass also logs one INFO `dispatch: HNSW freeze inventory` after its table attempts and its oldest-relation line.
It includes `threshold` and `tables`.
`tables` is a JSON string of `{"table":"schema.table","age":N}` entries sampled before vacuum, one for each table with an HNSW index, and for no other table.
That inventory includes below-threshold tables, deduplicates multiple indexes and is `[]` when empty.
A relation below the threshold gets no run line.

`DISPATCH_TEST_HNSW_FREEZE_THRESHOLD` sets a positive absolute int64 age.
`DISPATCH_TEST_HNSW_FREEZE_INTERVAL` sets a positive interval no longer than one hour.
Both settings are refused unless `DISPATCH_TEST_HOOKS=1`.
Neither belongs in a deployment.
The scenario and seed proof driver independently requires a loopback PostgreSQL address.
The actual-server proofs and their controls are documented in the [every-relation proof guide](https://github.com/cybermonklabs/legion/blob/main/scripts/e2e/docs/hnsw-freeze-all.md), the [scenario proof guide](https://github.com/cybermonklabs/legion/blob/main/scripts/e2e/docs/hnsw-freeze-scenarios.md) and the [seed proof guide](https://github.com/cybermonklabs/legion/blob/main/scripts/e2e/docs/hnsw-freeze-seed.md).

## Index upkeep

Dispatch keeps up the HNSW indexes of each table that `DISPATCH_INDEX_UPKEEP_TABLES` names (`packages/envoy/internal/dispatch/indexupkeep`).
On each such table it runs cycles: it rebuilds the table's HNSW indexes one after another with `REINDEX INDEX CONCURRENTLY`, then, as its next statement, runs one `VACUUM (INDEX_CLEANUP ON, PARALLEL 0)` of the table.
A vacuum's index pass repairs an HNSW graph around each dead element, which costs far more than building the graph again; the rebuilt graph holds no entry for a row version that died before the rebuild started, and the cleanup vacuum then removes the heap's dead line pointers and the dead entries of every other index of the table.
The server is the only owner of maintenance on a named table, and of the table's `vacuum_index_cleanup` option.

The loop runs in every serving process, at its start and every minute after, under the session advisory lease `index-upkeep` that the server's leased loops take ([Running more than one copy](#running-more-than-one-copy)), so one process makes each pass.
A server with `DISPATCH_MIGRATE_STEP=on` starts the loop only once its readiness gate has opened, since its rebuilds, its changes of a table's `vacuum_index_cleanup` and its drops of leftovers are DDL.
A pass starts at most one maintenance statement, on a goroutine of its own, and returns; the statement runs as long as it needs, past the pass and past its server's stop.
Each rebuild, cleanup vacuum and leftover drop holds the session advisory key `UPKP` (two-int namespace `0x55504B50`, 1431325520 in `pg_locks.classid`, key zero) on the connection that runs it, from before its statement until its backend ends.
While a backend holds that key, no pass starts another statement, in any server process of any release, so at most one maintenance statement runs at a time on the database.
Each statement runs on a connection of its own that closes when the statement ends; a process holds at most one at a time, which the [connection ceiling](#running-more-than-one-copy) counts.
The server keeps what it decides in the record, four tables that [Pausing, listing and cancelling](#pausing-listing-and-cancelling) lists; a statement it started is undecided until a pass records how it ended.
With no table named, a pass reads its record and starts nothing.

### Naming a table

`DISPATCH_INDEX_UPKEEP_TABLES` takes a comma-separated list of `<schema>.<table>` or `<schema>.<prefix>*` entries, spelled as the catalog spells them, with `*` only at the end and a prefix of at least one character: `public.meaning_vectors_p_*,public.embeddings` names every project partition of `meaning_vectors` and `embeddings`.
An entry of another shape refuses startup, naming the setting.
A server reads the setting at boot, so a change takes effect as each server restarts.
[Configuration](/legion/dispatch/reference/configuration/) lists it with the other settings this section names.
A deployment where the meaning arm, the part of search that answers by meaning from the `meaning_vectors` graphs, hides rows of a partition (deletes them, or gives them new vectors, which leaves dead entries in the graph) must name the partitions, because a table the setting does not name gets no clean horizon ([Wants and the clean horizon](#wants-and-the-clean-horizon)).

The first pass that finds a named table with an HNSW index records the table and each of its HNSW indexes, with each index's size and population, the planner's estimate of the rows its predicate matches.
A named table with no HNSW index yet is recorded at the first pass after its first graph is built.
An index that is not valid, or that the server's retired-index list names (the indexes a release stops using and drops), is never rebuilt and holds back no cycle.

The server alone sets `vacuum_index_cleanup` on a named table, and never sets it on another table.
Once a cycle has rebuilt each of the table's HNSW indexes, the server owns the table's option: it sets the option off where it is not off, and keeps it off while the table stays named, setting it off again at the next pass when anything else resets it.
Until then, a table whose option is not off keeps autovacuum's ordinary index pass, and a table whose option was already off keeps it off.
The server records that it owns the option in `index_upkeep_tables.option_owned`; taking an option that is already off changes nothing and logs no line.
Each change waits at most 30 seconds for the table's lock, is tried again at the next pass when the lock does not come, and logs `dispatch: index upkeep option` with `table`, `action` (`off` or `reset`), `outcome` (`done`, `lock_not_taken` or `error`) and, for an error, `error`.

To remove a table, take it out of the setting and restart the servers.
Every serving process, whether or not it makes the passes, stamps `index_upkeep_tables.named_at` once a minute for each table its own setting names, and records a named table the record does not hold yet with whether its option is off, as a pass records a table it first sees.
A pass takes a recorded table as named by no server only once no process has stamped it for 10 minutes, so while a roll that changes the setting runs servers of the old setting beside servers of the new, no server resets the option of a table, or forgets it, while another server names it.
Once no server has stamped the table for 10 minutes, the first pass on which no rebuild or cleanup of the table is undecided resets the table's option to its default, whether or not the server set it.
The record keeps the table's rows until a pass finds no start of it undecided, its option reset and no [leftover](#leftovers) of its indexes; that pass deletes them.

A release before the first one that runs the upkeep rebuilds no graph and runs no cleanup vacuum, so a table whose option the server owns keeps `vacuum_index_cleanup` off under it with nothing to repair its graphs or clean up its heap.
Before you roll back past that release, reset the option of each table the server owns, which this query lists:

```sql
select table_name from public.index_upkeep_tables where option_owned;
```

Reset each with `alter table <table> reset (vacuum_index_cleanup);`, which waits for the table's `SHARE UPDATE EXCLUSIVE` lock, so give it a `lock_timeout` and run it again when that ends it.

### The cycle

An index is due, and its table's cycle with it, by the first of these rules that holds:

- Its table's option was already off when the server first recorded it: nothing has repaired the graph, so it is due at once.

- Its size has passed 2 × its recorded size × (its population now / its population then); a population of zero now counts as one.
  A recorded population of zero is no baseline: the first later positive estimate replaces it, with that moment's size, and makes nothing due.

- On a partition of `meaning_vectors`, the partition's updates and deletes since the counts recorded at the index's baseline (`n_tup_upd` and `n_tup_del` of `pg_stat_user_tables`) reach 10% of the index's population, or cannot be counted because the partition's counters were reset.

A new index is not due for being new.
The record keeps the time a table's cycle became due, across restarts.
The cycle rebuilds each HNSW index of the table that it has not rebuilt yet, smallest first, then starts the cleanup vacuum as its next statement.
The indexes are read from the catalog at each pass, so an index created during a cycle is rebuilt before the cleanup.
A btree index is never rebuilt: the cleanup vacuum removes its dead entries.
A completed rebuild in a cycle records the index's size, population and counts as its new baseline, and a completed cleanup completes the cycle.
The cleanup vacuum has no statement limit, and no cycle leaves it out for its cost.
When more than one cycle is due, the cycle due longest goes first; [Wants and the clean horizon](#wants-and-the-clean-horizon) gives the whole order of starts.

A cycle whose cleanup has not started within `DISPATCH_INDEX_UPKEEP_RESTART_WINDOW` (3 hours by default) starts again from its first rebuild, because the dead elements the cleanup must repair grow with that delay, and logs `dispatch: index upkeep cycle restarted` with `table`, `last_rebuild_at` and `restart_window`.
The window runs from the later of the cycle's last rebuild and the end of the last rebuild or cleanup of any other table, and no cycle starts again while a start on any table is undecided, so a long rebuild of another table restarts no cycle; the cycle's own failed or cancelled statements move no window.
A cycle that has not completed `DISPATCH_INDEX_UPKEEP_CYCLE_DEADLINE` (20 hours by default) after it became due logs the [overdue warning](#warnings) at each pass.
The server cancels nothing and stops no cycle for the deadline: the cycle runs on to its cleanup.

### Rebuilds and the build memory

Every rebuild, of a cycle or for a want, runs with one build memory, `DISPATCH_INDEX_UPKEEP_BUILD_MEMORY` (`maintenance_work_mem`, `44GB` by default), and one worker count, `DISPATCH_INDEX_UPKEEP_BUILD_WORKERS` (`max_parallel_maintenance_workers`, `4` by default, and `0`, `2`, `3` or `4`), set on the rebuild's own session.
On a production-shaped copy of `embeddings`, at 44 GiB with 4 workers, its largest graph, `embeddings_cosine`, of 6.4 million rows, was built in memory and the whole cycle took 97 minutes; with 2 workers it took 118 minutes.
That copy still held `embeddings_cosine`, the graph of every kind's vectors, which the retired-index list now names: a server drops it once it serves, and the cycle of `embeddings` rebuilds the three per-kind graphs alone.

While the worker count is above 0, a build memory above 44 GiB refuses startup.
Where the worker count itself is refused, startup judges the build memory at 0 workers (`indexUpkeepSettings`), so it refuses a memory only where no correction of the worker count would make it valid.
A parallel build asks for one shared-memory segment the size of the build memory, whatever the index's size.
On the production tier, `db-custom-32-212992`, Cloud SQL allocated a segment of 47 GiB at 2 and at 4 workers, and refused one of 47.25 GiB with SQLSTATE 53100, before any worker started and with no restart.
44 GiB keeps about 3 GiB for the instance's other users of shared memory at the same time.
With 0 workers a build takes no shared-memory segment, and only PostgreSQL's own largest `maintenance_work_mem`, `2147483647kB`, applies.
A rebuild that PostgreSQL refuses for its shared memory is a failure like any other: it is tried again at the next pass, and the leftover check drops the invalid index it left.
A graph that outgrows the build memory goes on building, partly on disk, and no line reports it: the rebuild's session runs at `client_min_messages` `error`, so pgvector's notice never reaches the server.
The rebuild line's `duration` and the overdue warning show a slow build.

A rebuild's session names itself `dispatch-maintenance:reindex`, waits at most one hour for each lock, and has no statement or transaction timeout.
Once sent, a rebuild outlives its server: a stop neither cancels it nor closes its connection under it, and a later pass decides how it ended.
Its session sets `client_connection_check_interval` to 0 whatever a role or database default says (`rebuildSessionSettings`), since with that check PostgreSQL ends a rebuild whose client has gone.
The cycle's cleanup runs on a session named `dispatch-maintenance:cleanup`, waits at most 30 seconds for the table's lock, has no statement or transaction timeout, and runs without `VERBOSE` at `client_min_messages` `error`, so it also outlives a roll of the servers.
Its process samples `pg_stat_progress_vacuum` every 5 seconds, and its index scans come from those samples.

### Guards

Each start reads its guards fresh.
A rebuild, of a cycle or for a want, starts only when each of these holds, checked in this order; the first that does not is the refusal's `guard`, logged with every reading taken up to it:

| `guard` | Holds when | The refusal's fields |
| --- | --- | --- |
| `pause` | The operator's [pause](#pausing-listing-and-cancelling) does not stand. | `paused=true` |
| `freezing` | No relation the [HNSW freeze](#hnsw-heap-freezing) may vacuum is past its threshold, `autovacuum_freeze_max_age - 50000000`. | `oldest_relation`, `oldest_age`, `freeze_threshold` |
| `other_builds` | No other index build runs in this database (`pg_stat_progress_create_index`); a build in another database of the instance does not count. | `other_builds`, the count |
| `gauge` | The [gauge](#the-gauge) gave a reading at this pass. | `error` |
| `load` | The reading's newest CPU sample is at most 6 minutes old, and its busy cores plus the rebuild's own (1, plus 1 for each build worker) stay below `DISPATCH_INDEX_UPKEEP_CPU_BAR` (`0.6` by default) times the instance's cores. | `oldest_relation`, `oldest_age`, `busy_cores`, `statement_cores`, `current_cores`, `bar`, `newest_sample`, `free_bytes`, `reserve_bytes`, `growable_bytes`, and `sample_age` for a sample too old |
| `disk` | The free disk, less the disk Cloud SQL keeps free, covers `DISPATCH_INDEX_UPKEEP_DISK_FACTOR` (`2` by default) times the index's present size. | the fields of `load`, and `index_bytes`, `disk_factor` and `need_bytes` |

The disk factor covers a rebuild's measured needs: the new index (1.0 times the old), the write-ahead log its build writes (0.87) and the table's growth meanwhile (0.1).
The free disk is the smaller of the instance's configured disk size and Cloud Monitoring's disk quota, less the disk in use.
The disk Cloud SQL keeps free is its automatic storage increase's threshold, `MIN(5 + provisioned GB / 25, 25)` GB, and the room that automatic storage increase could add later (`growable_bytes`) is reported and never counted.
The cycle's cleanup vacuum checks the pause alone and reads no gauge, since a vacuum writes no new relation and runs on one core.

A refusal logs `dispatch: index upkeep refused` with `table`, `statement` (`rebuild` or `cleanup`), `index` for a rebuild, `wanted_xid` for a rebuild a [want](#wants-and-the-clean-horizon) asked for, `guard` and the guard's fields, and records the guard and its reading as what held the cycle.
With no gauge configured, a rebuild's refusal is recorded but not logged: the no-gauge line of [The gauge](#the-gauge), logged once, says why.

### The gauge

`DISPATCH_DATABASE_GAUGE` names the Cloud SQL instance whose disk and load the rebuild guards judge, by its connection name, `<project>:<region>:<instance>`.
The server reads, as the Google identity it runs as (the metadata server's token: a pod's Workload Identity), Cloud Monitoring's `database/disk/bytes_used`, `database/disk/quota`, `database/cpu/utilization` and `database/cpu/reserved_cores` for the instance, and the Cloud SQL Admin API's instance for its tier and its disk size.
That identity needs `monitoring.timeSeries.list` on the instance's project, which `roles/monitoring.viewer` grants, and `cloudsql.instances.get`, which `roles/cloudsql.client` grants.
A reading the gauge cannot make whole is an error, never a zero, so a missing CPU series refuses the rebuild rather than reading as no load, and a disk quota that reads 0 refuses it rather than leaving the configured disk size alone.
Each pass reads the gauge once, and the record keeps its last good reading and its last error, from which the [telemetry warning](#warnings) follows.
With the setting unset, the server starts no rebuild and logs `dispatch: index upkeep has no gauge; it starts no rebuild` once per process.

`envoy-dispatch database-gauge` reads the gauge once, as the server's identity, and prints the reading the guards would judge as one JSON object: `provisioned_bytes`, `free_bytes`, `reserve_bytes`, `growable_bytes`, `current_cores`, `busy_cores`, `newest_sample` and `read_at`.
It exits 1 naming the read that failed, and refuses to run with the setting unset.
`--capture <dir>` also writes every answer it read, and `capture.json`, into an empty or absent directory.
On Kubernetes, run it in the server's container:

```bash
kubectl -n <namespace> exec deployment/<hostname> -c envoy-dispatch -- envoy-dispatch database-gauge
```

`envoy-infra`'s `gcp:Dispatch` names the Deployment after its hostname.

### Pausing, listing and cancelling

The operator pauses every start with one statement, run as Dispatch's login in its database:

```sql
update public.index_upkeep_state set paused = true;
```

`update public.index_upkeep_state set paused = false;` lifts the pause.
While the pause stands, each start is refused with `guard=pause`.
The pause stops no running statement, and the leftover check and the option changes go on under it.

Each maintenance backend of the server names itself in `application_name`: `dispatch-maintenance:freeze` (the HNSW freeze), `dispatch-maintenance:reindex` (a rebuild), `dispatch-maintenance:cleanup` (a cleanup vacuum), `dispatch-maintenance:index-build` (the search indexes and the partition graphs the server builds after boot) and `dispatch-maintenance:leftover-drop` (a leftover's drop).
To list them, run as Dispatch's login:

```sql
select pid, application_name, query from pg_stat_activity a
where a.datname = pg_catalog.current_database() and a.usename = current_user
  and a.application_name like 'dispatch-maintenance:%';
```

The statement that holds `UPKP` is the one whose backend holds the advisory lock:

```sql
select k.pid, a.application_name, a.backend_start, a.query
from pg_locks k join pg_stat_activity a on a.pid = k.pid
where k.locktype = 'advisory' and k.classid = 1431325520 and k.objid = 0 and k.objsubid = 2 and k.granted
  and k.database = (select oid from pg_database where datname = current_database());
```

To cancel it, pause first, so that no pass starts it again, then run:

```sql
select pg_cancel_backend(pid) from pg_locks
where locktype = 'advisory' and classid = 1431325520 and objid = 0 and objsubid = 2 and granted
  and database = (select oid from pg_database where datname = current_database());
```

An advisory key belongs to one database, and another database of the instance can hold its own `UPKP`, so both statements read the current database's alone.
The freeze and the server's index builds carry a maintenance name but not the key, so the cancel never reaches them.
A cancelled rebuild ends `cancelled`, not as a failure, and can leave an invalid `<index>_ccnew` or `<index>_ccold`, which the next pass's leftover check drops; a cancelled cleanup stays owed.
Each runs again at the next pass that admits it, once the pause is lifted.

To read why a table's cycle waits:

```sql
select table_name, cycle_due_at, held, rebuilt, last_rebuild_at, cleanup_started_at from public.index_upkeep_tables;
```

`held` is a JSON value that says what last held the cycle: its `reason` (`guard`, `failure`, `cancelled`, `give_way`, `freezing` or `want`), when, and what it read.
The record is four tables of `public`.
`index_upkeep` holds a row for each HNSW index of a named table, with its baseline, the horizon and file node of its last rebuild (`rebuild_horizon`, `rebuild_filenode`), the duration of its last completed rebuild (`rebuild_seconds`), and the start of a rebuild whose end is not yet decided.
`index_upkeep_tables` holds a row for each named table, with whether the server owns its option, its cycle, the start of a cleanup whose end is not yet decided, the duration of its last completed cleanup (`cleanup_seconds`), and when the end of its last statement was decided (`statement_ended_at`).
`index_upkeep_wants` holds the [wants](#wants-and-the-clean-horizon), and `index_upkeep_state` one row: the gauge's configuration and health, and the pause.

### How a statement ends

The process that sent a statement reads how it ended; when that process stopped first, a later pass decides it from the catalog and the record.
Each rebuild and cleanup line carries one `outcome`:

| `outcome` | Rebuild | Cleanup vacuum |
| --- | --- | --- |
| `completed` | It succeeded. | It succeeded, and the cycle is complete. |
| `completed_found` | Its process saw no response, and the index's name now names another OID: the rebuild swapped its new index in. | Its process saw no response, no backend holds `UPKP`, and the table's `vacuum_count` rose since the cleanup started. |
| `cancelled` | SQLSTATE 57014: a give-way, the freezing cancel of [Giving way](#giving-way) or an operator's cancel. | The same. |
| `terminated` | SQLSTATE class 57P, or a lost connection, on the same instance. | The same. |
| `restart` | The instance restarted since the start. | The same. |
| `failure` | Any other error, SQLSTATE 53100 included; logged at WARN. | The same. |
| `unfinished` | No response, and the pass finds no sign of its end; the index stays due. | none |
| `unknown` | none | No response, and the pass finds no sign of its end; the cleanup stays owed. |

Each end but `completed` and `completed_found` leaves the index due, or the cleanup owed, and it runs again at the next pass that admits it.
Only `failure` counts as a failure, and it records its SQLSTATE and error as what held the cycle; `cancelled`, `terminated` and `restart` record `cancelled`, unless a give-way recorded since says more.
An end that a later pass found has `duration=unknown`.

A cleanup's process can stop before its cleanup ends, as at a roll of the servers.
A later pass then finds the cleanup completed when its backend has ended, no backend holds `UPKP`, and the table's `vacuum_count` rose since the cleanup started.
Autovacuum counts its own runs apart, in `autovacuum_count`, and while the cleanup runs it holds the table's lock, so the freeze cannot vacuum the table then.
In two windows the count can rise for another reason, and a cleanup that died is still recorded `completed_found`, so the table's dead index entries wait for its next cycle:

- an operator's manual `VACUUM` of a named table;

- a freeze of the table, once the table is past the freeze threshold, between a dead cleanup's end and the next pass, by this release or, during a roll, by the release before it.
  While a server runs the loop, this lasts at most one pass interval, about a minute; while none runs it, as in an outage or the roll into the first release that runs this loop, it lasts until the next pass.

### Leftovers

A rebuild that did not complete, the server's own or an operator's, can leave an invalid index named for the rebuilt one with `_ccnew` or `_ccold` and an optional number.
At each pass, before it starts a statement, the server drops each such leftover of the HNSW indexes it records, with `DROP INDEX CONCURRENTLY` on a connection that holds `UPKP` and names itself `dispatch-maintenance:leftover-drop`.
It drops none while another backend holds the key or while an index build runs on the table, and touches no other index.
Each drop logs `dispatch: index upkeep leftover dropped` with `table`, `index`, `leftover`, `outcome` (`done` or `error`) and, for an error, `error`; a drop that failed is tried again at the next pass.

### Giving way

Neither a release's migration, nor one of the server's own index builds, nor its drop of a retired index waits for a rebuild or a cleanup vacuum.
Each migration, each search index the server builds after boot, each partition's first graph and each drop of a retired index (`store.RetireIndexes`) runs under a lock watch, which reads what blocks its statement every 25th of its lock timeout: 12 seconds for the server's own index builds and its drops of retired indexes.
At the first reading that names a backend of Dispatch's login in this database that holds `UPKP` and whose `application_name` begins with `dispatch-maintenance:`, it cancels that backend with `pg_cancel_backend`, also when the server that started it has stopped.
The server logs `dispatch: index upkeep gave way` with `pid`, `backend_start`, `application`, `statement`, `table`, `to` (the statement that waited) and `lock` (the lock it waited for), and records the give-way as what held the table's cycle.
The cancelled statement runs again at a later pass.

The drop of a retired index has one exception: it sends no drop while an index build of its table is in progress, which its last check before the drop reads, and tries again a minute later, so it cancels no rebuild of that table that it finds running.
A cleanup vacuum that holds the drop up is given way to as for the others, with `to="index retirement <index>"`.
A rebuild that starts in the one round trip between that check and the drop, or that waits for the table's lock behind another session, can still meet the drop: the watch cancels the rebuild, or Postgres's deadlock check ends the rebuild or the drop, and a drop it ends is tried again a minute later.

A running rebuild's snapshot holds back the freeze of every relation in the database.
When the oldest relation the freeze may vacuum reaches `autovacuum_freeze_max_age - 25000000`, a pass cancels the running rebuild, records `freezing` as what held its cycle, and logs the same line with `to="freezing <relation> age <age>"`.
No cleanup vacuum is cancelled for freezing: a vacuum's snapshot holds back no other table's freeze.

### Wants and the clean horizon

Another part of the server asks for a rebuild of a named table's HNSW indexes with a want, and reads the table's clean horizon to learn which dead entries those indexes can still hold.
The meaning arm does so for a `meaning_vectors` partition after a write that hides rows, and runs no vacuum of a partition itself.

`store.WantIndexUpkeep(ctx, tx, table)` records, in the caller's transaction, one row of `index_upkeep_wants` with that transaction's ID (`pg_current_xact_id()`) and time; a second want in the same transaction records nothing more.
It locks no row the upkeep writes, so a caller's open transaction holds back no pass.
A want of a table the upkeep does not hold records nothing and answers false: the record has no row of the table, or each valid HNSW index of the table is on the retired-index list.

A rebuild's horizon is `pg_snapshot_xmin(pg_current_snapshot())`, read on the rebuild's own connection after its start and before it sends its `REINDEX INDEX CONCURRENTLY`: the rebuilt index holds no entry for a row version whose delete committed before that read.
The record keeps a rebuild's horizon, with the OID and the file node (`pg_class.relfilenode`) of the index it produced, when the server sees the rebuild complete, or when a later pass finds it completed and the index of that name now has the OID and file node that a pass saw the rebuild build.
The `started` and `rebuild` lines carry it as `horizon`, which reads `unknown` where none was recorded.
`store.IndexUpkeepCleanHorizon(ctx, q, table)` answers the table's clean horizon: the least horizon of its valid HNSW indexes that the retired-index list does not name, each matched by its OID and file node.
A table has no clean horizon while it has no such index, or while one of them has no horizon, as after a plain `REINDEX`, a `VACUUM FULL` or a `CLUSTER`, which give the index another file node.
A caller keeps its want's transaction ID as its mark, reads the clean horizon until it is above that mark, and wants once for each mark.

At each pass that may start a statement, after the leftover check, the server deletes each want whose transaction ID is below its table's clean horizon, and each want of a table with no such index, and logs `dispatch: index upkeep want served` with `table`, the oldest deleted want's `wanted_xid` and `wanted_at`, `wants`, the count deleted, and `horizon`, the clean horizon.
A remaining want gives its table priority only while the pass's own snapshot xmin is above the want's transaction ID: while a transaction at least as old stays open, a rebuild would read a horizon at or below the want's ID and serve nothing.
The next start is the first of these that its guards admit:

1. the cleanup each due cycle owes, the cycle due longest first;

2. then two candidates, taking turns: the wanted rebuild, of the smallest HNSW index whose horizon is not above the want's ID, of the table wanted first by transaction ID; and the next rebuild of the cycle due longest that has one.
   The wanted rebuild goes first unless the last start was a wanted rebuild.

At a pass where a cut holds, the cycle goes ahead of a want whatever the turn: a wanted rebuild starts only when a guard refused the cycle's rebuild in the same pass.
The server judges the cuts again at each pass, and only for the cycle due longest that has a rebuild; every other due cycle waits behind that one.

- `half_deadline`: the cycle has been due for half the cycle deadline, 10 hours of the default 20.

- `unrecorded`: one of the cycle's remaining statements, each of its HNSW indexes not yet rebuilt and its cleanup, or the wanted rebuild has no recorded duration.

- `deadline_room`: the time left to the cycle's deadline is less than the cycle's remainder, the recorded durations of those remaining statements, plus the wanted rebuild's recorded duration.

A statement's recorded duration is that of its last completed run: the run its process saw, or the time from its start to the pass that found it complete.
A want of that cycle's own table, for an index the cycle has not rebuilt yet, meets no cut, because its rebuild is a step of the cycle.
When a cut passes a want over, the server logs `dispatch: index upkeep want held` once for that want, with `table` and `wanted_xid` of the want, `cycle` and `cycle_due_at` of the cycle, `cut`, `half_deadline`, and `room`, the time left to the cycle's deadline, then either `unrecorded`, the first statement with no recorded duration, or `remaining` and `want_took`, the remainder and the wanted rebuild's duration.
A refusal records the guard and goes on to the next candidate; the pause ends the pass.
A wanted rebuild takes every guard of a rebuild, starts no cleanup vacuum and interrupts no running statement, so a want whose transaction ends after a running rebuild read its horizon is served by a later rebuild.
A wanted rebuild of a table whose cycle is not due keeps the index's baseline and joins no cycle; while the table's cycle is due, it counts in that cycle.
A pass that starts a wanted rebuild records the want, with its table and transaction ID, as what held the cycle due longest, unless that cycle's own rebuild was refused in the same pass.

### Warnings

Two lines are logged at WARN at each pass while they hold, for a deployment's log-match alerts:

- `dispatch: index upkeep overdue`: a named table's cycle has been due longer than `DISPATCH_INDEX_UPKEEP_CYCLE_DEADLINE`, from the time it became due.
  It carries `table`, `due_at`, `deadline`, and what last held the cycle: `held`, the reason or `none`, `held_at`, and `held_reading`, the whole record as JSON.

- `dispatch: database gauge failing`: the gauge has had no good reading for longer than `DISPATCH_DATABASE_GAUGE_FAILING_AGE` (1 hour by default), from its last good reading or, for a gauge that never answered, from the first pass that read it with that configuration.
  It carries `gauge`, `last_error`, `last_good_at` or `never_answered=true`, `first_pass_at` and `failing_after`.

The server writes them through its text handler, so Cloud Logging holds each in `textPayload`, such as `level=WARN msg="dispatch: index upkeep overdue"`.

The other lines are INFO, except a failed statement's end, at WARN, and `dispatch: index upkeep pass`, at ERROR with `error`, from a pass, or from a process's stamp of the tables its setting names, that could not read or write what it needed; the next pass or stamp reads everything again.
Every process whose setting names a table stamps those tables once a minute, whether or not it holds the lease, so this line can come from any such process.

| Message | When | Fields |
| --- | --- | --- |
| `dispatch: index upkeep started` | A statement starts. | `table`, `statement`, for a rebuild `index`, `workers`, `memory` and `horizon`, for a wanted rebuild `wanted_xid`, the fields of the reading that admitted it, and `backend`, its pid |
| `dispatch: index upkeep rebuild` | A rebuild ended, as its process saw or a later pass found. | `table`, `index`, `oid_before`, `oid_after` (empty where nothing was swapped in), `outcome`, `size_before`, `size_after`, `population`, `horizon`, `workers`, `memory`, `readings` (the reading that admitted it, as JSON), `duration`, and for an error `sqlstate` and `error` |
| `dispatch: index upkeep cleanup` | A cycle's cleanup ended. | `table`, `outcome`, `index_scans` (`unknown` unless a sample followed the index phase), `phase` and `sampled_at` of the last sample, `duration`, `readings`, and for an error `sqlstate` and `error` |
| `dispatch: index upkeep refused` | A guard refused a start. | [Guards](#guards) |
| `dispatch: index upkeep option` | The option changed, or a change failed. | [Naming a table](#naming-a-table) |
| `dispatch: index upkeep cycle restarted` | A cycle started again. | `table`, `last_rebuild_at`, `restart_window` |
| `dispatch: index upkeep leftover dropped` | A leftover's drop ended. | [Leftovers](#leftovers) |
| `dispatch: index upkeep gave way` | A maintenance backend was cancelled for a waiter or the freeze. | [Giving way](#giving-way) |
| `dispatch: index upkeep want served` | Wants were deleted. | [Wants and the clean horizon](#wants-and-the-clean-horizon) |
| `dispatch: index upkeep want held` | A cycle took a turn a want would have had. | [Wants and the clean horizon](#wants-and-the-clean-horizon) |
| `dispatch: index upkeep pass` | At ERROR, a pass, or a process's stamp of the tables its setting names, could not read or write what it needed. | `error` |
| `dispatch: index upkeep has no gauge; it starts no rebuild` | Once per process with no gauge. | none |

`DISPATCH_TEST_DATABASE_GAUGE_FILE` (a fixed gauge read from a file), `DISPATCH_TEST_INDEX_UPKEEP_INTERVAL`, `DISPATCH_TEST_INDEX_UPKEEP_REBUILD_WAIT`, `DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT`, `DISPATCH_TEST_INDEX_UPKEEP_OPTION_WAIT`, `DISPATCH_TEST_INDEX_UPKEEP_RETIRED` and `DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES` are refused unless `DISPATCH_TEST_HOOKS=1`, and none belongs in a deployment.
The actual-server proofs and their controls are documented in the [rebuild proof guide](https://github.com/cybermonklabs/legion/blob/main/scripts/e2e/docs/index-upkeep-rebuild.md), the [cycle copy guide](https://github.com/cybermonklabs/legion/blob/main/scripts/e2e/docs/index-upkeep-cycle-copy.md) and the [gauge proof guide](https://github.com/cybermonklabs/legion/blob/main/scripts/e2e/docs/database-gauge.md).

## Embedding write counts

Migration `20261224022140_embeddings_write_counts` and the triggers the server installs after it count each committed write to `embeddings` by class and by the hour its transaction started.
`embeddings_write_counts` holds one row for each class a write statement wrote, at most five a statement: `class`, one of `insert`, `delete`, `update_embed` (an update that gives a row its first vector: the old `embedding` null, the new one not), `update_vector` (an update that replaces or removes a vector: the old `embedding` not null and distinct from the new one) and `update_keep` (an update that leaves it); `n`, how many rows of that class the statement wrote; and `at`, the writing transaction's `now()`, which `embeddings_write_counts_at` indexes.
A first vector adds an element to each HNSW graph of `embeddings` whose predicate the row meets and kills none, while a replaced or removed vector can leave a dead element in each graph that held the row, as a delete of a row that holds one can; `update_vector` and `delete` together are therefore a conservative count of the changes that can leave dead elements, since a delete of a row with no vector, or of a row no graph holds, counts too.
Three statement-level `AFTER` triggers on `embeddings` (`embeddings_write_counts_insert`, `embeddings_write_counts_update` and `embeddings_write_counts_delete`) share the function `embeddings_write_counts_append()`, which reads only the statement's transition tables and appends inside the writing transaction, so a write that rolls back counts nothing, whatever path or build wrote it.
An `INSERT ... ON CONFLICT DO UPDATE` counts the rows it inserted as inserts and the rows it updated as updates.
An updated row whose old and new rows name the same TOAST value of the vector (`pg_column_toast_chunk_id`) keeps its vector, and the function reads neither; every other updated row, one whose new vector the statement wrote or whose vector is null on either side, takes the explicit tests: a null old vector and a new one is `update_embed`, and otherwise `IS DISTINCT FROM` tells `update_vector` from `update_keep`.
The hourly counts are the rows summed by the UTC hour of `at` and by class:

```sql
select date_trunc('hour', at, 'UTC') as hour, class, sum(n) as writes
from embeddings_write_counts
group by 1, 2
order by 1, 2;
```

The migration creates the table, its index and the function, and locks no existing table.
The maintenance sweep ([Background loops](/legion/dispatch/server/background-loops/)) installs the triggers: each pass, while they are not all there, it makes one attempt (`store.InstallEmbeddingsWriteCountsTriggers`), one transaction that takes `SHARE ROW EXCLUSIVE` on `embeddings` under a `lock_timeout` of 500 ms, reads `pg_trigger` again under that lock, creates each trigger missing, and records the coverage start as each trigger's comment.
That lock holds the table's writes, never its reads, for the catalog writes.
A vacuum to prevent wraparound, a manual `VACUUM` such as the HNSW freeze's, or an index build on `embeddings` holds a lock Postgres does not cancel for it, and a routine autovacuum holds it too, since Postgres cancels one only after `deadlock_timeout` (1 s by default): the attempt gives up within its 500 ms and the next pass tries again, so such a holder delays the counts and never the boot, where a migration behind it for longer than the runner's three minutes would fail the boot.
Until the install succeeds, each attempt that waits holds the writes of `embeddings` queued behind its lock request for up to 500 ms, once a minute.
An attempt that fails at any statement rolls back whole, leaving none of its own changes, and two attempts that race converge through that transaction, the second finding the first's triggers under the lock; the sweep's lease runs one process's attempt at a time anyway.
The coverage start is the database's `clock_timestamp()` read once the lock is held, so every write of a transaction that starts at or after it waits for the triggers and is counted; a missing or disagreeing comment on any of the three makes the install incomplete, and the next attempt records one new start on all three.
The server logs each attempt that a lock turned away at INFO and one that failed at WARN, and once in each process that runs the maintenance pass `dispatch: the write counts' triggers are on embeddings; the counts hold every committed write from their coverage start` with `coverage_start` and `installed_here`.
The coverage start is read back as

```sql
select tgname, obj_description(oid, 'pg_trigger') as coverage_start
from pg_trigger
where tgrelid = 'public.embeddings'::regclass and tgname like 'embeddings_write_counts_%';
```

Each pass of the maintenance sweep also deletes the 10,000 oldest rows of the hours that ended more than 35 days ago, then folds the rows older than two hours of each UTC hour and class that holds two or more of them into one row stamped at the hour's start, holding their sum, taking the oldest hours first and consuming at most 10,000 rows (`store.SweepEmbeddingsWriteCounts`).
The fold reads only the 14,210 oldest of those rows, through `embeddings_write_counts_at`, with sequential and bitmap scans off for its statement: its 10,000 and 4,210 more, the most hours and classes 35 days hold (five classes in each of 840 hours, with an hour to spare at each end), so a backlog does not lengthen a pass, and a pass always finds a group to fold where there is one.
So the last two hours keep a row for each write statement and class, and once the sweep has caught up, each older hour holds one row for each class.
Only the sweep reads the table among the server's code; the hourly read above is an operator's.
It is a new-table migration: the release before it neither reads nor writes the table, and the triggers are the table's, so from the coverage start the release before's writes are counted too while it serves beside this one.
A rollback to a release before this one leaves the triggers, the function and the table in place and takes no lock on `embeddings`: that release's writes still succeed and are counted, and nothing folds or deletes the rows until this release serves again, when its sweep folds that backlog at most 10,000 rows a pass.
`20261224022140_embeddings_write_counts.down.sql` removes the counts altogether, by hand: it drops the triggers, the function and the table, and deletes the migration's row of `schema_migrations`, so the next boot of a build that holds the migration applies it again and its sweep installs the triggers.
Dropping a trigger takes `ACCESS EXCLUSIVE` on `embeddings`, so the script sets a `lock_timeout` of 500 ms and gives up with "canceling statement due to lock timeout" behind any lock, a vacuum to prevent wraparound among them, and the operator runs it again once that ends; it is no part of a rollback.

## Migrations

To run migrations separately from serving, use the new image and the same database, dashboard
files and configuration that its servers will use:

1. Run `envoy-dispatch config check` to check the configuration without contacting the database
   or other services. It names each unknown or removed `DISPATCH_` setting, an unknown `_FILE`
   form among them, and each configuration error, by the setting's name and never its value. As
   the server does at startup, it reads a removed setting set to an empty value as unset. It
   ignores every other environment variable.
2. Run `envoy-dispatch migrate` before rolling out the new servers. It checks the configuration
   again and applies pending migrations. It refuses a `text_trees` that a rollback left a plain
   table under its recorded partitioning migrations, printing the recovery, and makes this build's
   display-tree partition of `text_trees`, logging a failure without failing. It then runs the
   release passes in this order: the `document_search` fill, the `session_titles` fill, the
   `issue_last_event` fill, the `artifact_version_counts` fill, the `issue_sessions` fill, the
   decisions step's first phase, the
   parent status repair (with a project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`), the
   project owners pass, and the dashboard assets' publication and pruning. It logs how many asks are
   outside the anchor artifact index, zero included. After the release passes, it builds the
   search indexes where any is missing and the search table holds at most 64 MiB, and otherwise
   leaves them to the new servers, which build them in the background once they are ready; a
   failed build is logged and does not fail `migrate`. A failed migration, pass, count,
   publication or prune exits nonzero, so do not roll out the image if it fails. It registers no
   serving process and announces no build.
3. Start the new servers with `DISPATCH_MIGRATE_STEP=on` and use `/readyz` for traffic admission
   ([Health check](#health-check)). A step-on server runs no migration and no release pass, and no
   `text_trees` partition ensure at boot: where `migrate`'s ensure failed, the first store at its
   version makes a missing partition whenever that store comes, which for a row-writing background
   loop can be before the server is ready, and the display tree fill, which it starts once it is
   ready, repairs a pending one. Once its readiness gate opens it runs the parent status repair
   again, beside the boot repairs, so it reopens a listed issue that a server of the earlier list
   closed over an open one before that run; one closed after it waits for the next start or
   `migrate` run.
   It waits for every prerequisite, the finished `issue_sessions` fill included even when its web
   dist has no `index.html`, before it builds the application or starts the Legion facts
   consumer. To check the database prerequisites without starting a server, run
   `envoy-dispatch migrate wait` with the same image and configuration. It reads the
   prerequisites every two seconds without running them, exits 0 once they are complete, and
   exits nonzero listing what is still missing on timeout (30 minutes by default; set `--timeout`
   to change it). It does not wait for server registration.

With the step off or unset, a server runs migrations and release passes before it listens.
Concurrent migration runners take turns so a migration applies once.
Each attempt waits for a lock up to the [default migration lock timeout](/legion/dispatch/reference/limits/).
If a lock holder outlasts the migration's attempts, the run fails and names the migration and what it waited on; let the holder finish and try again.
A failed release pass fails `migrate` or that start in the same way, and during a roll the earlier version keeps serving.

With the step off or unset, a server starts serving before six optional indexes are built, for unread threads, dismissed threads, the Legion facts tree walk, the build announcer's unpublished announcements and heartbeats, and the task progress loop's stamps by rule, and builds them after it starts serving.
`envoy-dispatch migrate` builds them with the other migrations, each waiting for its locks with no lock timeout; a step-on server's readiness waits for them, and a step-on server builds none.
A step-off server's `/readyz` names each one's migration until it is built.
While one of those builds waits, Dispatch logs the blocking process, its redacted query and its transaction age.
A failed build in a step-off server leaves its migration pending and does not prevent the other builds.
Do not start a release that defers these indexes while an earlier release is still building them during startup.
Before rolling back to a release that builds them at startup, wait until all their migration versions are recorded.

What the release passes leave, and how each one fails:

- The `document_search` fill takes about 35 seconds on a production-shaped database, and a later
  run reads its one progress row and stops. `migrate` also fails when it cannot count the asks
  outside `asks_anchor_artifact_id`; a start with the step off only logs a warning for that count.
- The `issue_last_event` fill writes the row of each issue whose events were stored before the
  table's triggers; `changed_after=` would miss such an issue without its row. It reads the event
  log once, 20,000 events at a time, and locks at most 100 issues at a time, only to write their
  rows. A later run finds no such issue and stops, but telling that looks at every issue, so the
  pass records a receipt in `release_pass_receipts` for this build, as the
  `artifact_version_counts` fill does.
- The `artifact_version_counts` fill stores the version count of each document that has none, in
  batches of up to 1,000 documents. A document with no stored count is counted when it is read, so
  the fill changes no answer. No table can say when the fill is done, because a document made
  later with no version also has no stored count, so the pass records a receipt in
  `release_pass_receipts` for this build, as the decisions step's first phase does.
- The `issue_sessions` fill commits batches of up to 5,000 events, keeps its cursor in
  `issue_sessions_fill` and deletes that row after its last batch. The Legion facts consumer and
  the Legion board read the table, so neither starts before the fill ends.
- The decisions step's first phase records a receipt in `release_pass_receipts`, keyed by the pass
  and this build: the stamped commit, or the executable's hash in a build that was not stamped.
  It records the receipt even when nothing was owed. Readiness reads this build's receipt, not
  whether the earlier version has written more asks since; the serving server's decisions loop
  takes those asks once its gate opens. An image rollback leaves the receipts in place, and the
  table's down migration refuses to drop it once it holds a receipt.
- The parent status repair runs on every run with a project in
  `DISPATCH_PARENT_STATUS_RULE_PROJECTS`, also where this build's receipt is recorded already: it
  reopens each closed issue of a listed project with an open issue below it
  ([The parent status repair](/legion/dispatch/server/processes/#parent-status-repair)). Two runs
  at once take no lease; each reopen checks the issue again under its owner lock. A reopen that
  fails ends the run with exit 1 and writes no new receipt, so the rollout does not go on, and the
  next run repairs again from what stands.
  Once it finishes it records a receipt in `release_pass_receipts` for this build. With no project
  listed the pass reads and writes nothing, and readiness does not ask for the receipt.
- The project owners pass fails while any project has no owner, naming each project and both
  repairs: set `DISPATCH_PROJECT_OWNER_FALLBACK`
  ([Configuration](/legion/dispatch/reference/configuration/)) or give each project an owner,
  then run it again.

Dispatch records each migration it applies: the name and sha256 of the file the version first
shipped with, which a later edit of the file names in its first `-- replaces:` line, and the sha256
of the text it applied. Before applying anything, the migration runner compares each recorded
migration with the file of the same version in the release it runs. A migration recorded before
this check, with no name, takes the identity the release records of the file and is never
refused, so the first start of the release that brings the check refuses nothing. When the
database records another file under a version, or a text of it the release's file does not name,
as a database that ran another branch's edit does, the start fails before it applies any
migration, and the log names the version, what the database records and what the release's file
is. Dispatch judges every recorded migration again before each one it applies, so a start that
finds such a row only then, because another server recorded it meanwhile, stops before that
migration and keeps the ones it applied. A database that ran another branch's or an earlier
commit's migration, or an edit of one, such as a test or preview database, is reset: drop it,
create it empty, and migrate it from the release's newest baseline, with `envoy-dispatch migrate`
or a start with the step off. This includes a
fresh preview or development database that a newer build created and an older build then starts
on: the older build refuses it, and you reset it. It includes too a development or preview database
whose rows recorded no name when a branch's build first started on it under this check, where that
branch edits a migration in place and its file does not yet declare the main branch's identity of
it in a replaces line: that start recorded the branch's own identity, not the main branch's, and
the main branch's release refuses it. A branch whose edited file already declares the main
branch's identity, as the pre-merge check requires, records that identity, and the main branch's
release starts on it. A migration edited or renamed on purpose takes the
`-- replaces: <name> sha256:<hex>` line the refusal gives, after the replaces lines it has, and the
next start accepts the recorded row as it is. A release cannot accept a text it has never seen, so
it refuses a database whose migration a
later release applied from an edited text. On a production database, created once, that happens
only on a rollback by hand to a release the database never ran: roll back only to a release it
ran, as the auto-deployer does, which goes back to the image that was running. An edited text a
database ran before this check is not detected: the first start records its own file. To see
what a start would do, without changing the database, run
`DATABASE_URL='<your database URL>' envoy-dispatch versions` with the image you mean to roll
out, where the server would run. On the Kubernetes component
(`packages/envoy/infra/README.md`, "The pods"), it runs in a one-off pod of that image under the
app's account, with the app's Cloud SQL Auth Proxy sidecar and its `DATABASE_URL`; the README
gives the commands.

Dispatch has no pre-deploy migration census: `envoy-dispatch census` with no flag exits 2. CI
lints each migration a change adds with Squawk, a maintained PostgreSQL migration linter.
Dispatch applies each migration, in `envoy-dispatch migrate` or at a start with the step off,
under a lock timeout, with retries.
Each transactional migration also runs under a five-minute statement timeout, which it can change
with `SET LOCAL statement_timeout`. A concurrent index build runs with no statement timeout, and a
migration that declares one for a build is refused; a concurrent index drop runs under its declared
bound (`-- pgmigrate:statement-timeout`) or ten minutes. A migration that exceeds its timeout fails
that run.
Dispatch repairs rows it already holds in release passes or leased background jobs rather than
in a migration.

Every server starts four background repairs, and a step-on server a fifth; none of them holds up serving. With the step on, the
server registers before it starts background work, and the decisions loop and the leased repairs
wait until its gate opens; with the step off, they start once the listener is bound and the
server is registered. Three run in order on one lease-pool connection, each under a lease of its
own: `retire-plain-refresh-tokens`, `restore-decided-wordings` and `fill-review-content-hashes`.
On a step-on server, the parent status repair runs first on the same connection, under the lease
`parent-status-repair-once-ready`, with a project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`.
Each attempt stops after 30 seconds. A repair that fails, or finds its
lease held by another server, is tried again: the first wait is one minute, each next wait
doubles up to 64 minutes, and each adds up to a tenth more at random. What a repair committed
stays written (tokens, ask wordings, review hashes in batches of 500), so a
server that takes over after another dies starts from what is left.

- The token repair revokes each refresh token still stored in plain text at the sign-in issuer,
  then clears it, and logs `dispatch: retired the refresh tokens stored in plain text` with
  `retired=<n> failed=<n>` after each attempt. A token it cannot revoke stays for the next
  attempt. With no sign-in issuer set, it reports the tokens it could not revoke and stops. A
  server that dies between the revoke and the clear leaves the next server to revoke the token
  again, which OAuth token revocation (RFC 7009) accepts.
  After the last earlier process stops, start a fresh server and check that the leased repair
  logs `failed=0` and that
  `select count(*) from people where refresh_token is not null and refresh_token not like 'v1:%'`
  returns `0`.
  A nonzero count with no failure line can be a token the earlier process wrote after the last
  completed pass; the fresh server runs the repair again.
  Each `a sign-in replaced a refresh token the pool did not revoke` line names a person whose
  old token must be revoked at the issuer.
  The repair cannot revoke a token that a sign-in or logout already removed from `people`.
- The wording repair selects only still-reworded decided asks.
  It commits each ask's wording, references, parts and settlement marks together, then arms
  settlement of the ask's document and documents holding copies.
  A failed attempt leaves committed asks repaired and retries the rest.
- The review hash fill ends even when some reviews have no stored version text to hash.
- The fourth, `issue-ask-repair`, first sweeps every closed and reopened issue with no time window,
  tries again when another server holds its lease at startup, and then runs every 10 minutes.
  Each of its passes stops after 5 minutes.
- A step-on server's fifth, the parent status repair, reopens each listed issue that a server of
  the earlier list closed over an open one after `migrate` repaired them and before this run, as
  the release pass does
  ([The parent status repair](/legion/dispatch/server/processes/#parent-status-repair)); one
  closed after this run waits for the next start or `migrate` run.

A new version rolls into the running one: every migration Dispatch ships is written to leave the
version before it able to read and write the database, so both can run against it while the roll
lasts ([Running more than one copy](#running-more-than-one-copy)). A change that cannot be
written that way is called out in its pull request, and that deploy stops the running server
before the new version starts (on Kubernetes, `strategy: Recreate`).

Once a new version has migrated, don't start the older one again: if the new version fails, fix
it forward. Dispatch does not refuse to start against a schema newer than its own, so an older
server keeps writing to the migrated database as if nothing changed. Some releases depend on that
never happening: the one that adds each issue's repository (migration `0113`) holds every issue to
32 links below its root in its API alone, and an issue an older server puts deeper fails to load
until you clear the parent of an ancestor that still loads. That release was deployed with the
running server stopped first, and no server older than it has run against the database since.

The release that moves live updates onto one WebSocket per tab and adds keyed writes (INFRA-258)
is one of those changes: deploy it with no server of the earlier version running. An earlier
server ignores a write's `Idempotency-Key`, so while both run a write whose answer was lost can be
run once by each: the page and the `dispatch` command both retry such a write, and its retry can
reach the other version. At one replica the Deployment's `Recreate` already stops the old pod
first; above one replica, scale to zero before the new version starts. Releases after it roll
again. Rolling it back brings the hazard back the other way: a tab still open, and every
`dispatch` client, which sends a failed write again under its key and asks nothing first, retry a
write whose answer was lost against the earlier server, which runs it again. So fix it forward,
as above; if you must roll back, stop this version first, knowing a write in flight at that
moment may land twice. Rolling back to a build whose keyed layer passes a caller it cannot
resolve on to the handler, rather than answering that caller itself, brings the double write back
too, for as long as that build serves: a `dispatch` command that sends a failed write again
without reading `/healthz` can have that build run it once with no key and again under its key.
Do not roll Dispatch back past `91be99d7ce57`, the rollback floor and the first build with
`/api/v2`; it carries `b1c42d1d7d`, the first build whose keyed layer answers that caller itself
(cybermonklabs/legion#4350). The database refuses the dashboard publish and the registration of a
build before `dca0357eb`, which has no owner lock protocol. A build from `dca0357eb` up to the floor
is admitted, and only the floor keeps it out; fix forward instead.
Once a later release has dropped the broadcast send's old key table (migration `0141`),
rolling back past this version also stops broadcasts: the earlier version's broadcast send reads and
writes that table, so every broadcast send fails while the rest of that version keeps working. A tab opened
before the deploy needs a reload: its event route is gone and it shows
**Live updates unavailable**, and its broadcast body still carries a field the new server refuses.

From that release on, every page write that could otherwise happen twice carries an `Idempotency-Key`.
Dispatch keeps each key's answer for 24 hours, so a change tried again after a lost answer, a timeout or an outage is made once.
`PUT`, `DELETE`, and the sign-out (`POST /auth/logout`) carry no key.
The first two are already idempotent and sign-out cannot create content twice.
The `dispatch` command keys its `POST` and `PATCH` writes, except for raw `dispatch api` requests.
The read-only `dispatch delivery-rank` and `dispatch next-issue` commands send unkeyed `POST`s.
A page that has not heard back keeps trying and says so.
A script that calls the API itself can send a key of its own ([For agents](/legion/dispatch/for-agents/#the-http-api)).

The release that lets a project import its components from several repositories (migration
`0117`) is deployed the same way: stop every server of the earlier version, or scale it to zero,
before the new version starts, and never start a version older than it again. An older server
cannot work with the new database: saving an architecture source fails with a server error, an
import that changes a project's components fails, and an import of an empty architecture folder
deletes the components of every source of the project. That release's migration refuses while
any component belongs to a project with no architecture source, which only a change made
directly in the database leaves behind; delete those rows on the version still running, then
start the new version again:

```sql
delete from components c
where not exists (select 1 from architecture_sources s where s.project_key = c.project_key);
```

The first `legion-envoy` release that carries pull request #4274 serves `/api/v2` beside
`/api/v1`, while the web app and the `dispatch` command stay on `/api/v1`. It needs no migration
step of its own: the server serves both versions, so a page or a `dispatch` command of either
release works against either while the release rolls.

Migration `20261208135834_merge_window_stack_lending` creates `merge_window_stack_lending`, the
stack lending each completed merge-window pass stores for each repository it judges: one row for
each eligible ready upper layer that lends its delivery rank to an open lower pull request. Its
index on `lower_issue` serves `POST /api/v2/delivery-rank`, which reads the lending of the issues
it ranks. The table declares no foreign key, so a pass's write takes no lock on `issues` or
`projects`, and the read answers a row only where the caller may read both of its issues. The
earlier release neither reads nor writes the table, so the two roll side by side, and rolling
back past it is an image rollback alone.

Migration `20261207062052_project_rank_orders_one_board_order` widens the check on
`project_rank_orders.rank_order` to take `one_board_order` beside `priority_first` and
`board_rank_alone`: the value the delivery-rank cutover stores in every row
([Delivery-rank cutover](#delivery-rank-cutover)), and a value the earlier release does not know,
so from the cutover on that release answers no rank. This release reads `project_rank_orders` in
the cutover's check, at each announcer pass that finds the fleet agreeing on its build, and writes
the table in each project create, whose row names only the key and so holds the column's default,
and in the cutover itself, so the table's drop ships no earlier than the release after the one
that stops reading and writing it. The migration drops the check without `cascade` and adds the
wider one back `not valid`, so neither operation scans or rewrites a stored row, each of which the
narrower check took. It names no table but `project_rank_orders`, so it takes no lock on
`projects`, and it holds ACCESS EXCLUSIVE on that small table for its catalog write alone, under
the [default migration lock timeout](/legion/dispatch/reference/limits/). The check widens what
the table takes and narrows nothing, so the earlier release serves beside this one while it
rolls: that release writes no value, since its create's row holds the column's default, null, and
reads the two values it knows, which the check still takes.

Before rolling Dispatch back to the release before this one, run
`20261207062052_project_rank_orders_one_board_order.down.sql` by hand. It is one statement, so one
transaction, and it first takes ACCESS EXCLUSIVE on `project_rank_orders` under a five-second
`lock_timeout`, so no project create inserts its row between its steps; a wait past that fails it,
changing nothing, and it is run again. It drops the default the cutover set, so a project created
after it holds null, as the earlier release creates it; stores `board_rank_alone` wherever a row
holds `one_board_order`; inserts a row holding `board_rank_alone` for each project that has none,
reading `projects` with a reader's ACCESS SHARE alone; and narrows the check back to
`priority_first` and `board_rank_alone`. It keeps the version's row, so the narrowed check and that
row are the rollback's record. So the earlier release ranks every project that exists by board rank
alone, within each project. The script does not undo the cutover: a project that ranked
`priority_first` before the cutover ranks `board_rank_alone` after the rollback.

A server of this release that still serves tries the cutover again at the announcer's next pass,
every five seconds, and the narrowed check refuses it: the cutover reads the check from the
catalog once it holds its lock, and its whole transaction rolls back. A server of this release that
restarts after the script applies nothing at its boot, since the version is recorded, so its
cutover is refused too: the rollback holds across restarts of that build while the fleet's latest
announced agreement is on it. The earlier release boots on the version's row, a version it does
not hold, as on every database a later release migrated. Once the earlier release has served alone
and announced its build, the fleet's next agreement on a build of this release widens the check
again and makes the cutover again. Any other build's agreement ends the hold the same way, so
deploying another build of this release after the script, rather than the earlier release, rolls
forward.

Run the script only while one build serves, the build `/healthz` reports as `fleet_commit`. During
a roll between two builds of this release, the latest announced agreement is on the older build,
so once the newer build serves alone, its first agreement ends the hold: it widens the check and
makes the cutover again in the middle of the rollback.

If the build that served when the script ran keeps serving, or restarts, and no other build
follows it, the hold does not end on its own: every announcer pass that holds the announcer's lock
finds the fleet agreeing on that build, is refused and rolls back. So a server restarted on that
build records no fleet build, and its `/healthz` reports `fleet_commit` as `null` until one of its
passes finds another server holding the announcer's lock, which at one copy never happens. To end
the hold, deploy another build: the earlier release, which completes the rollback, or another build
of this release, which rolls forward. Or roll forward on the same build: from a checkout of this
release, run the migration's `.up.sql` by hand,

```sh
PGOPTIONS='-c lock_timeout=5s -c search_path=public' \
  psql '<the database URL, with no search_path parameter>' -v ON_ERROR_STOP=1 \
  -f packages/envoy/internal/dispatch/store/migrations/20261207062052_project_rank_orders_one_board_order.up.sql
```

which widens the check as the cutover's own widening does, so the announcer's next pass makes the
cutover again.

## The HTTP API

Dispatch serves two versions of its API side by side. `/api/v2`, from the first `legion-envoy`
release that carries pull request #4274, is the one to call: every list answers
`{items, total, limit, offset}`, a query key a route does not
declare is refused `400 QUERY_KEY_UNKNOWN`, and its `POST`, `PATCH`, `PUT` and `DELETE` routes support keyed writes with an optional `Idempotency-Key`, unless declared with `NoRequestKey`.
`GET` and `PUT /api/v2/settings/delivery`, `GET /api/v2/projects/{key}/legion/board`,
`GET /api/v2/projects/{key}/legion/observations`, and `GET`, `PUT` and
`DELETE /api/v2/projects/{key}/legion/daemon` keep their `/api/v1` shape, so the OpenAPI document
lists no refusal codes for them, a query key they do not declare is not refused, and their `PUT`
and `DELETE` take no `Idempotency-Key`.
The observation-history route validates its own windows and paging at both versions.
Invalid windows or repeated window/filter keys return `400 INVALID_QUERY`; invalid or repeated paging values return `400 INVALID_LIMIT` or `400 INVALID_OFFSET`.
The test hooks under `/api/v2/_test/`, which a server
serves only with `DISPATCH_TEST_HOOKS=1`, keep their `/api/v1` rules the same way.
`GET /api/v2` lists every route with its method, who may call it, what it serves and a
description, with no credential, and the [HTTP API reference](/legion/dispatch/reference/api/) is
the same list.

`/api/v1` is deprecated. `GET /api/v1` and the
[HTTP API v1 reference](/legion/dispatch/reference/api-v1/) list its routes, which keep the
answers they had but for a few fixes of this release (the `unsettled` member a document's text
read adds among them), and from that release on an answer
carries a `Deprecation` header and a `Link` header (`rel="successor-version"`)
naming the `/api/v2` route that answers for it, or `GET /api/v2`. The web app sets no `User-Agent` of its own: its requests carry its
browser's, so the access log does not name it.

`/api/v1` ends at the instant `DISPATCH_API_V1_END` names, an RFC 3339 time with its offset, such
as `2027-01-01T00:00:00Z`; `envoy-infra`'s `gcp:Dispatch` component sets it from its `apiV1End`
input. While the instant is ahead, an `/api/v1` answer carries a `Sunset` header naming it.
Once it has passed, a path under `/api/v1` answers `410 API_V1_ENDED`, pointing to
`GET /api/v2`. Dispatch reads the clock on each request, so the end needs no restart, and it
refuses to start on a value that is not an RFC 3339 time. Unset, `/api/v1` has no end: leave it so
until no client you run still calls `/api/v1`, since such a client fails every call once it ends.
