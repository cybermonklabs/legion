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
from that workflow (images published before attestation began carry none), and a tag does not say
which run pushed it (a branch's run gets one too, pushed by `.github/workflows/image-candidate.yaml`
with no attestation), so accept a digest only when a run on `main` built it:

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

| Need | Setting | Notes |
| --- | --- | --- |
| Postgres | `DATABASE_URL` | Required. Dispatch keeps everything here and applies its own migrations at start. Leave `pool_max_conns` out of the URL; Dispatch refuses it. Dispatch also refuses a URL holding an `@` after its user name and password, naming the variable alone: write each `@` in a password, a user name or a query value as `%40`, and a `/` in a password as `%2F`. A database name holding an `@` is refused however it is written. |
| A shared agent token | `DISPATCH_AGENT_TOKEN` | Optional. Unset or empty, Dispatch accepts no shared agent token, and every caller presents a credential of its own. A fallback credential for agents; agents normally sign in through the secrets broker, as a person's sign-in on a box (`agent-secrets login`) or a Dispatch sign-in its person approves for chosen scopes (`dispatch login --device --scope`), and otherwise use personal tokens made in Settings. To change it without locking agents out, set the new value followed by the old one, separated by a space, until every agent has moved, then the new one alone. |
| Google sign-in | `DISPATCH_SIGNIN_ISSUER`, `DISPATCH_SIGNIN_CLIENT_ID`, `DISPATCH_SIGNIN_CLIENT_SECRET`, and `DISPATCH_SIGNIN_GROUP` or `DISPATCH_SIGNIN_DOMAIN` | The OpenID Connect issuer people sign in through, Dispatch's client there and that client's secret, and exactly one of: the group a person must be in, through a Cognito sign-in pool; or the Google Workspace domain whose people may sign in, with Google itself as the issuer. Required for the default cookie sign-in. [Signing people in](#signing-people-in) covers both. |
| The browser address | `DISPATCH_SERVER_URL` | Dispatch's canonical address: the exact address people type, such as `https://dispatch.internal.example`. Dispatch's client at the issuer lists this address followed by `/auth/callback` as a callback URL, and does the same for each served address. Dispatch answers a request whose `Host` names none of its other addresses as this one. |
| More addresses | `DISPATCH_SERVED_ORIGINS`, `DISPATCH_FORMER_ORIGINS` | The other addresses Dispatch serves, and the addresses it served before and serves no more, each a comma-separated list of origins ([More than one address](#more-than-one-address)). |
| Sites that may frame the conversation page | `DISPATCH_CONVERSATION_FRAME_ORIGINS` | The `https` origins that may show an issue's conversation page in a frame, comma-separated, none by default; every other page refuses every frame ([Frames and the page policy](#frames-and-the-page-policy)). |
| A proxy in front | `DISPATCH_TRUSTED_PROXY_RANGES` | The proxies whose `X-Forwarded-For` Dispatch trusts, as comma-separated CIDR ranges, none by default ([Behind a proxy](#behind-a-proxy)). |
| The GitHub App | `DISPATCH_APP_CLIENT_ID`, `DISPATCH_APP_PEM_B64` | `DISPATCH_APP_PEM_B64` holds the App's private key as the PEM GitHub gives or the base64 of that PEM; a key that does not parse stops boot. Without the App the server starts, but the web app's GitHub reads answer `503` and architecture sources cannot be saved. |
| A stable session key | `DISPATCH_SIGNING_KEY` | Signs sign-in cookies and seals the issuer's refresh tokens Dispatch stores. It holds one key, or several separated by spaces: the first signs and seals, and every one is accepted, which is how the key is changed without signing anyone out ([Changing the session key](#changing-the-session-key)). When unset, Dispatch creates one under `~/.local/share/dispatch`; keep that directory on a volume, or every restart signs everyone out. Give every server the same keys when you run more than one: a server whose keys another running server does not share refuses to start ([Running more than one copy](#running-more-than-one-copy)). |
| An Envoy listener | `ENVOY_URL` | Where the Agents page finds live agent sessions. Defaults to `http://127.0.0.1:9020`. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone, as for each model endpoint, `DISPATCH_AGENT_SECRETS_URL` and `DISPATCH_GITHUB_API_BASE`. |
| NATS | `NATS_URLS`, `NATS_NKEY_SEED_FILE` | Where Dispatch publishes its events for agents. The Agents page's live view also needs it. Dispatch refuses a NATS server on another machine unless `ENVOY_ALLOW_REMOTE_NATS=1`. Dispatch starts if it cannot reach NATS, but refuses to start if NATS confirms that the notification stream is missing. Set `DISPATCH_NATS_DISABLED=1` to run without NATS. |
| An address to listen on | `DISPATCH_LISTEN_HOST`, `DISPATCH_PORT` | Port `8766` by default. |
| Meaning search | `DISPATCH_EMBEDDER`, and for Azure the `DISPATCH_AZURE_*` settings | Search by meaning embeds text with Cohere Embed v4 on AWS Bedrock (the default, with the AWS SDK's region and credentials) or on Azure AI Foundry (`DISPATCH_EMBEDDER=azure`: the endpoint, the deployment's tokens-per-minute quota, and either the deployment's key or a keyless sign-in through a federated token). Without it, search answers by words alone and says so. The server embeds everything it already holds by itself, at start and every ten minutes; `GET /api/v2/search-coverage` shows how far it has got. |

These are the settings most deployments need, not all of them. The full list, generated from the
server, is in [Configuration](/legion/dispatch/reference/configuration/).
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
revocation endpoint instead, which cannot revoke a token Google never issued, and logs an ERROR
every boot until the row is cleared or its person signs in again. A person's own next sign-in
under the domain overwrites their sealed pool token anyway, but someone who never signs in again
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
   Dispatch's migrations need `vector`, `btree_gin` (a contrib extension that PostgreSQL includes) and `pg_textsearch`.
   A migration creates each of the three extensions.
   A server must load `pg_textsearch` in `shared_preload_libraries`, or its migration fails and the boot says so.
   On Cloud SQL, the database flag `cloudsql.enable_pg_textsearch` loads it, which restarts the instance.
   The server also starts with `-c max_prepared_transactions=10`, since Dispatch's event horizon tests prepare transactions.
   A `dispatch-pg` made from another image or PostgreSQL major is refused, with the commands that dump its databases, restore them into a new container on the right one, and mark every issue's backlink count in each restored database for counting again ([The backlink count](#the-backlink-count)).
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
  Three job names are optional and feed the [Pipeline](/legion/dispatch/delivery/#pipeline) page:
  the deploy workflow's staging end-to-end job and staging deploy job (each left empty when the
  pipeline has no such step, and the page then omits its card), and the PR-checks workflow's
  roll-up job, which only reports the other jobs' result and which the failing-jobs table leaves
  out. Saving checks that the GitHub App can read the repository. Until it is set, the
  [Delivery](/legion/dispatch/delivery/) page shows the same form. Every save, of any field,
  starts the delivery import over: what is already stored stays on both pages, the freshness line
  reads "never checked" until the next five-minute pass, that pass lists the last 28 days from
  GitHub again, and two re-listings walk those 28 days a day per pass, about 28 passes in all:
  one of each run's branch and event, and one of each deploy run's creation time, which decides
  the deploy a pull request is credited to.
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

## The command bar's card

The command bar's card answers a question from what Dispatch holds ([Answering a question](/legion/dispatch/server/answering-a-question/)).
It is off until you set its model group, `DISPATCH_COMMAND_BAR_MODEL_*`, and on whenever it is set.
Its `_KIND` is `anthropic` alone, and it takes `_ENDPOINT`, `_DEPLOYMENT`, `_KEY_FILE` and `_TOKENS_PER_MINUTE`.
Its `_ENDPOINT` is https, or http to a host inside the cluster (localhost, a loopback address, or a Service name ending `.svc` or `.cluster.local`), since each call carries the group's key.
The group is unset by default.
A group set in part, a kind other than `anthropic`, an http endpoint outside the cluster, and a `_TOKENS_PER_MINUTE` at or below the least charge of one call stop Dispatch from starting, naming the setting.

## Health check

`GET /healthz` needs no credential. It answers `200` while the server can serve requests, which is
while Postgres answers:

```json
{"ok":true,"db":true,"nats":null,"missing_streams":null,"files":null,"signin":null,"service_tokens":null,"github":null,"commit":null,"fleet_commit":null,"schema_version":121,"outbox_publisher":false}
```

It is a readiness check, not a liveness check: it fails while the database cannot be reached, so a
liveness probe on it would restart every server at once during a database failover. Point a load
balancer's or Kubernetes' readiness probe at it.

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

Four background loops read GitHub. Each runs under a lease, so one server makes each read in each
period. `github` holds one entry for each loop, in this order:

- `webhook_redelivery`: the sweep that asks GitHub to redeliver the webhook deliveries that
  failed, every 2 minutes.
- `architecture_import`: the import of the enabled architecture sources, every 5 minutes. While a
  server runs the delivery intake, a pass leaves out a source whose latest sync succeeded within
  the hour (below).
- `delivery_reconcile`: the read of the pull requests and workflow runs that the
  [Delivery](/legion/dispatch/delivery/) page shows, and of the pull request heads that results
  are compared with, every 5 minutes.
- `ci_reconcile`: the read of each open pull request's checks, and of its head's commit statuses
  where the App's token for the repository holds Commit statuses, every 5 minutes.

Each entry is `{"state": …, "at": …, "cause": …}`:

- `state` is one of five words:
  - `succeeded`: the newest attempt sent requests to GitHub and met no failure.
  - `failed`: the newest attempt met a failure. The lists below say which failures count.
  - `no_attempt`: no attempt is recorded yet.
  - `unknown`: this server has not read the record of attempts yet.
  - `off`: this server does not run the read. All four are `off` without the App's private key,
    and `webhook_redelivery` and `ci_reconcile` are `off` without NATS too.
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
nothing and met no failure: for example, the sweep before NATS connects, a CI reconcile with no
repository to read, an architecture import with no source to read, or a delivery reconcile with
no delivery settings and no pull request to read again. While a server runs the delivery intake,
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
- The CI reconcile: a repository it reads that it cannot read (it gets no token for it, GitHub does
  not answer for it or gives it a name that is not `owner/name`, or its open pull requests cannot
  be listed), a project's default repository that the App is not installed on, a pull request head it
  cannot read (an answer too large included), a failed read of a head's commit statuses, or a
  rate limit that ends the pass, also one already in force when the pass starts. A read that the
  pass's own time limit cut short is not one of these.
- The architecture import: the sync of a source fails at a step that reads GitHub, which is its
  installation token, its branch head, its directory listing or its files. That includes the App
  not installed on the source's repository, a missing Contents permission, and a branch that
  GitHub does not have.
- The delivery reconcile: the App's permission check of the deploy repository fails; a step that
  reads GitHub fails (merged pull requests, partial pull requests, pull request heads, the deploy
  and PR-checks workflow runs, or the attribution inputs of stored pull requests); or the pass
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
- a repository that only an issue names, which the App is not installed on (the CI reconcile
  passes over it);
- a `304 Not Modified`;
- a page that the delivery reconcile asks for again after a 502, a 504 or a timeout, and then
  reads;
- a CI reconcile query that fails when the reconcile then reads the same repository over REST;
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
it shows. `envoy_dispatch_mention_sends_held` counts the mention sends that wait, and
`envoy_dispatch_mention_send_held_oldest_seconds` is how long the oldest of them has waited.
When NATS is configured, `envoy_dispatch_outbox_fallback_copies_held` and
`envoy_dispatch_outbox_fallback_copy_held_oldest_seconds` are the same for the copies the outbox
holds for a mention whose send did not settle. These gauges carry no label: an issue key is private,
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

`envoy_dispatch_backlink_mark_oldest_seconds`, with no label, is how long the oldest mark of the server's backlink count definition had waited for its count at the server's last report, in whole seconds, 0 when none waited; the report runs once a minute (The backlink count, below).
A server reports only its own definition, so during a roll two servers can read two definitions.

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
text, so a log store such as Cloud Logging keeps its fields. A reading costs each live installation
one REST core call, and one more when the server lists the installation's repositories again: at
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
  by the part of Dispatch that made them. Those are `architecture_import`, `delivery_reconcile`
  and `ci_reconcile` (three of the loops above; the import a push of a source's branch starts
  counts as `architecture_import` too), `ci_verify` (the CI verify loop), `merge_window` (the
  merge window's reconcile and its evaluator, including the reads that confirm the conflict
  worker's token mints), `merge_group_cancel` (the cancel worker), `merge_bot` (the merge bot's
  reads), `webhook_intake` (the delivery intakes), `results` (the results read, whichever route
  reads it), `proxy` (the GitHub proxy), `api` (every other route of the API), `rate_reading`
  (the reading itself) and `other` (a call no part of Dispatch names, which none makes).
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
are sent even while the server holds back its other reads of that installation, and GitHub names
the counter in a refusal too: about 6 + 2N core calls an hour of each such installation from each
server, N being the App's installations. A secondary limit is different: GitHub asks a client to
send nothing while one holds, and may ban an integration that goes on. So once GitHub answers one
of this server's calls with an installation's token with a secondary limit, the server sends that
installation's reading nothing for the full wait GitHub names: `Retry-After`, else until
`x-ratelimit-reset` when the answer has no requests remaining, else one minute. The line carries
the hold as its `error`. A reading that fails carries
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

## The backlink count

Each server keeps the number of things that reference each issue, the count the issue pages show
beside "Referenced by", in the background. Every write to what that count reads leaves a mark in
its own transaction, and each server counts the issues the marks name again after the write and
stores the counts. These loops run in every server, and all but the daily sweep take no lease:
two servers never count one issue at once, since each count takes that issue's own claim row.

- **The definition.** The stored counts belong to a count definition: a hash of what the server's
  build counts with (the count's statement, the tables, columns and functions it reads, and the
  code that decides which reader may see what) and of how the database reads those objects now.
  Each server registers its definition when it starts, before it serves. A new version whose
  count differs, or a migration that changes something the count reads, makes a new definition,
  and the counts of the old one are no longer read.
  The build hashes the counted node kinds, relations and columns, views and SQL functions, the visibility predicate, the credentials its author rule binds, and the whole source files of that rule (`graphstore/author.go`, `model/canonical_login.go`, and `internal/fold/fold.go`).
  An edit to one of those files, a comment included, makes a new definition and refill.
  Registration takes the advisory lock distribution takes, refreshes `seen_at` and `catalog_rows` for an existing definition, and logs `dispatch: backlink count definition registered`.
  A failed registration is logged and tried again on the next identity tick.
- **The definition timer.** Every second each server reads the objects its count reads, in one
  statement, and registers its definition again when a migration changed them, whichever server
  ran that migration. If a function the count calls is no longer the one the server's own
  migrations made, the server cannot tell what that function reads now: it counts nothing and
  reads no stored count, and logs `dispatch: backlink count definition unverifiable` once, naming
  the function, until the server that made the change replaces it in the roll.
  The timer reads the full fingerprint, a catalog-row stamp (G2), and the md5 of each listed function's and view's installed definition together.
  G2 hashes database-local oids and `xmin` values for the counted columns, view rewrite rules, listed functions, the public `issue_backlink_mark_*` triggers and their functions, and the fingerprint function; it omits `pg_class.xmin`, which also changes for unrelated work, but reads `pg_class.relnamespace` to scope the triggers.
  Registration reads G2 and the fingerprint in one statement, so a catalog change cannot pair a new stamp with an old fingerprint.
  If only G2 moves, the timer refreshes the stamp without refilling, waking a worker, or changing stored parts or generations; an unchanged stamp writes nothing.
  The refresh before serving also repairs a stale persisted stamp after a restore without recounting.
  A stored read first checks G2 and checks the full fingerprint only when G2 differs, without writing or reading worker state.
  A change to both makes stored reads miss immediately, before the next tick: the `stored_or_live` form, which the issue page (`IssuePage`) sends, answers the live count, and the `stored` form, which the outline page (`IssueOutlinePage`) sends, answers null.
  Recreating a counted function with the same text moves only G2, so the fingerprint still admits its stored counts until the timer refreshes the stamp.
  An unrelated table or unread column changes neither value and leaves counts available.
  A name outside the stamped rows is checked by the full fingerprint on the next tick, not by G2 before it.
  An unverifiable function or view logs its `process` and `object` once for each change observed until every md5 matches again; during a roll, the build whose migrations made that definition fills, and the older build counts nothing until replaced.
- **The mark loop.** It counts the issues the marks name, woken by each write's commit and every 5
  seconds besides.
  Marks notify `dispatch_issue_backlink_marks` at commit.
  Registration of a definition the process did not hold wakes the mark loop and fill immediately.
  After a pass skips an issue whose claim another worker holds, it also wakes at the next count notice on `dispatch_issue_backlink_counts` or the end of a round of its own fill that counted an issue; if still claimed, it waits for another such commit or the fallback tick.
  It counts an issue only once the oldest mark it owes the issue is 250 ms old, so the writer's page reads the issue again before the count runs and a burst of writes to one issue is counted once; after a pass leaves such issues, it wakes when the first of them reaches that age, so each is counted at its own 250 ms.
  The count takes the issue's `issue_backlink_count_claims` row with `for update skip locked`, checks the full fingerprint in its own transaction, and acknowledges the marks it read at the count's commit.
  Changed parts, including a first stored count, take the next generation, notify `dispatch_issue_backlink_counts`, and log `dispatch: backlink count stored` with `process`, `definition`, `issue`, `generation`, `oldest_mark_at`, `claimed_at`, and `committed_at`.
  Unchanged parts keep their generation and `counted_at`, send no notice, and log `dispatch: backlink count unchanged` with the same fields.
- **The fill.** After a deploy whose definition has no stored counts, the first deploy of this
  count among them, each server counts every issue that has none, the issues with the most links
  first, beside the mark loop. Until the fill reaches an issue, there is no stored count of it to
  read. `issue_backlink_count_definitions` records when the fill started and ended.
  The first round records `fill_started_at`; a round whose REPEATABLE READ snapshot finds no missing count records `fill_ended_at`.
  A new issue made during the fill is counted by a later round or the mark loop before the fill ends, and an issue whose claim is held is left for a later round.
  Each count of the fill runs with `max_parallel_workers_per_gather = 0`, so the fill takes no parallel worker, and less CPU, from the reads it runs beside.
  The fill counts up to N issues at once across every server of a definition, each count holding one of the definition's N slots (transaction advisory locks), except at the start of its order: the issues of at least 20,000 links, up to the last that keeps the running sum of links within 228,000, are counted one at a time, so no other count of the fill runs on any server beside one of them. Such a count first reserves the fill, one reservation at a time; while it waits no new count takes a slot, so it starts as soon as the counts running when it reserved have ended, and it then holds all N slots. That stretch is computed over every issue, stored or not, so a server that starts mid-fill finds the same one. The mark loop and the sweep take no slot.
  After the fill ends, the process checks every five seconds whether it holds a definition that still needs filling, and at once when registration wakes it.
- **The report.** Once a minute each server reports how long the oldest mark of its definition
  has waited for its count, whether or not a mark waits: as the gauge
  `envoy_dispatch_backlink_mark_oldest_seconds` (Metrics, above), as a row of
  `issue_backlink_count_reports`, and as one INFO line of this form, which a queue-age alert reads:
  `msg="dispatch: backlink count queue" definition=<id> oldest_mark_age_ms=<n> issue_marks=<n> marks_untaken=<n>`.
  `definition` is the definition's 64 lower-case hex digits and `oldest_mark_age_ms` the age in
  whole milliseconds, 0 when no mark waits. `marks_untaken` counts the marks of writes the server
  has not yet read, and `issue_marks` the marks it made of them, one for each issue a write
  touched, that wait for that issue's count. Two servers write two lines a minute. As it starts,
  each server logs once `dispatch: backlink count reporter started` with its `process` and its
  `definition`, which names the server of each row. A row holds the server's `process`, the time
  of the report, the age twice, as the server computes it (`worker_age_ms`) and as a fixed SQL
  query of the marks reads it in the same snapshot (`query_age_ms`), which agree within a
  millisecond, and the two counts. A report deletes its definition's rows that are more than two
  hours old. It also moves the definition's `seen_at` to now, so Distribution, below, never
  removes a definition while a server of it runs, even with its worker stopped or with nothing to
  count.
  The report's REPEATABLE READ snapshot takes its time T from `select clock_timestamp()` before reading the ages, so no mark it sees is younger than T.
  A serialization failure or deadlock is retried immediately in a new transaction, up to five tries; exhausted tries write no row or queue line and log each error.
  Deleting old report rows and refreshing `seen_at` happen afterward in a READ COMMITTED transaction.
- **Distribution.** Each pass of the mark loop first moves each new mark into a queue of every
  registered definition, and each definition's server then takes only its own queue, so a
  definition no server runs costs the others nothing. A definition that no server has reported
  for seven days, such as an older version's after a roll, is removed with its counts and its
  queue. A server of that version that starts again within those days counts the marks its queue
  kept; one that starts later registers it again and fills it.
  Distribution moves at most 500 committed raw marks per transaction under registration's advisory lock: one statement deletes them from `issue_backlink_marks` and inserts each into every registered definition's `issue_backlink_mark_queue`.
  No mark id is compared with another, so an earlier id committed after a later mark was taken is still distributed on the next pass.
  A definition registered after distribution needs none of the moved marks, because its fill counts after them.
  Each definition reads only its own queue and `issue_backlink_issue_marks`; the migration's queue-reading functions force index reads led by `definition_id` for their calls alone, under custom or generic plans, without changing the count's connection settings.
- **The sweep.** Once each day (UTC), under one lease across the servers, with the first attempt
  at server start. Only a completed sweep serves the day.
  After a failed sweep, a missing definition, a held lease, or a failure to acquire the lease or
  read its record, the server retries after one minute and doubles the wait up to one hour,
  capped at the UTC day's end.
  After an attempt finds the day served, its next attempt is scheduled 24 hours after that attempt began.
  The sweep starts only once its definition's fill has ended: an attempt before that records no start, ranks nothing, leaves the day unserved and logs `dispatch: backlink count sweep held: the fill has not ended`, and the fill's end starts the day's sweep at once, without waiting for the retry.
  The sweep finds a mark that was lost after its write committed.
  It compares every stored count of every issue,
  the issues with the most links first, with the count made now under that issue's claim, each
  author's and each credential's part included, and marks each issue a part of which differs, so the mark loop counts it
  again; it stores nothing itself. Each part that differs is
  logged, at WARN, as
  `msg="dispatch: backlink count differs" definition=<id> issue=<key> part=<part> stored=<n> counted=<n>`,
  `none` for a part that is not there. It leaves an issue the server already owes a count.
  `issue_backlink_count_definitions` records when
  the last sweep started and ended, and when the first one that ended started and ended; each
  sweep logs `dispatch: backlink count sweep started` and `dispatch: backlink count sweep ended`,
  the second with its `length`.
  The sweep holds a lease-pool connection named `backlink-count-sweep` for its whole pass and records served periods in `duty_passes`.
  Its ranking of the issues and each comparison run with `max_parallel_workers_per_gather = 0`, as the fill's counts do, so the sweep takes no parallel worker, and less CPU, from the reads it runs beside.
  After the issues, it compares keys with stored parts that no longer name an issue; it also leaves any issue whose claim another worker holds.
  Its record fields are `last_sweep_started_at` and `last_sweep_ended_at`, and `first_sweep_started_at` and `first_sweep_ended_at` for the first completed sweep.

So while two versions with two definitions serve one database, each keeps its own counts and
marks, and neither deletes a mark the other still needs. A rollback to a version without this
count leaves the marks in place; the next version with it counts them.

A write that fires no trigger leaves no mark, so the counts it changed are not counted again:

- **A restore.** `pg_restore` and a plain dump's SQL load every table's rows before they make its
  triggers. The restores this repository runs end by marking every issue, and fail when that mark
  fails: the operator-run restore task of `envoy-infra:aws:Dispatch`, the move of
  `packages/envoy/scripts/dev-postgres.sh` to a new container (the commands it prints mark each
  restored database), and the load test's restores of its seed (`stack.sh replay-get` and
  `cluster.sh replay-prepare` under `packages/envoy/loadtest`). A dump made before the backlink
  count existed holds no stored count and no such function, and is restored as before, its counts
  filled once a server migrates it. After any other restore, Cloud SQL's restore of a backup and
  its point-in-time recovery among them, run
  `psql "$DATABASE_URL" -c "select issue_backlink_mark_every_issue('restore')"` on the restored database.
- **A bulk load with the triggers off**, under `session_replication_role = replica` or with
  `alter table … disable trigger`: end it by running
  `DATABASE_URL='<your database URL>' envoy-dispatch mark-backlink-counts`.
  `packages/envoy/scripts/corpus-copy.sh`, the copy run's restore of the evaluation export, loads
  its rows so, and ends its load with the same mark.
- **A migration that replaces or rewrites a table the count reads**, rather than writing its rows:
  such a migration marks every issue twice in its own transaction, before its first change and as
  its last statement, and a test of the build fails on one that does not.

Each mark names every issue and every key with a stored count, so every server counts every issue
again, and an issue the write removed loses its stored count. Logical replication into the tables
the count reads is not supported: its apply fires no statement trigger, so it leaves no mark.

The issue read supports `?referenced_by_count=stored` (the stored count, or null without sending a count statement) and `?referenced_by_count=stored_or_live` (the stored count, or the live count if none is stored).
A read with no form answers the stored count too, or the live count where none is stored; `?referenced_by_count=none` reads no count and answers null.
At a cut the answer leaves the count out in every form.
The access-log field `count_source` on a successful issue read names `stored`, `live`, or `none`; it applies to both API versions.
On `/api/v2`, `include=referenced_by_count` answers what the read with no form answers, and omitting it reads no count.

The page subscribes to `{kind: "backlink_count", issue}` on its existing `/ws/live` socket, with no resume or other view fields.
An invalid view is `INVALID_FRAME`; a missing issue and one the caller cannot read are both `NOT_FOUND`.
The relay registers first, then sends `{type: "backlink_count", sub, issue, count}` with the caller's stored count: its public part plus that caller's author part and credential part, never another author's or another credential's, or null if none is stored or no definition is held.
The page reads the issue again only if that first count is null or differs from the number shown.
Each later `{type: "backlink_count", sub, issue}` has no count and makes the page read the issue again.
It follows a changed count stored by any build, after a fresh check of the caller's access; unchanged counts send no notice, and neither frame appends an event or changes the issue's history.
A count stored between registration and the first reads appears in the first count; one stored after the generations were read also sends a later frame.
After every `LISTEN`, the relay reads subscribed issues' stored generations to recover changes committed while disconnected, retrying failed reads with backoff.
The first frame logs `dispatch: backlink count subscribed` with `process`, `issue`, `count` (`none` for null), and `generation` (0 for none); later notices log `dispatch: backlink count notice` with `process`, `issue`, `sockets`, and `at`.
Its Postgres listener, held only while subscribed, has `application_name=dispatch-backlink-relay <process>`.

`DISPATCH_TEST_BACKLINK_WORKER=0` disables the mark loop, fill, and sweep in a test process, but not definition registration or reporting.
`DISPATCH_TEST_BACKLINK_HOLD_ISSUES` names issues those loops leave uncounted, keeping their marks, until `DELETE /api/v1/_test/backlink-hold`.
A deployment sets neither test setting.

## Running more than one copy

Dispatch runs as more than one server against one database, so a new version rolls out without
taking Dispatch away from everyone: start the new version, let it take traffic, then stop the old
one. Three things have to be true first; Dispatch checks the first for you.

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

Fourteen timer loops, including the [HNSW freeze](#hnsw-heap-freezing), record each pass in `duty_passes` under a named session-level advisory lease.
Each loop runs once per period across the servers.
Together with three leased woken loops, they make seventeen leased loops among twenty-seven leased names.
Each lease caller reserves a connection by name at boot, and Dispatch refuses to serve unless the reservations match the lease pool's size.
The [lease pool](/legion/dispatch/reference/limits/) also reserves connections for the six callers of the three intakes' holds and the two callers of the keyword fill's hold.

A second server also costs connections, and Postgres counts them per server.
Each server opens connections up to the [pool limits](/legion/dispatch/reference/limits/) for requests,
for the work it runs once across the servers, the intakes' holds and the keyword fill's hold,
for saving what people type in documents, for loading documents, for compacting documents,
for the background fill of documents' display trees, for the health check, for publishing notifications,
for reading where the event log is safe to stream from (the event horizon), and for its entry in the list of running servers,
which it renews at the [registry heartbeat interval](/legion/dispatch/reference/limits/).
It also holds [listener connections](/legion/dispatch/reference/limits/) open while it runs.
The [connections that wait on Postgres notifications](/legion/dispatch/reference/limits/) are for delivery, the live socket's event-feed relay, the live socket's notices that an issue's count of what references it moved, publishing notifications,
and one that the server shares for everything else, its document sessions and the waking of its background work when the rows that work reads change included.
The other servers on the same database find each server by the name of that shared connection.
A separate connection sends the cursors of the server's document sessions and its questions and answers to the other servers about a document.
It opens the first time the server has one to send.
A document edit's own notification goes out in the transaction that writes the edit, and needs no connection of its own.
The [connection budgets for one server and for two servers](/legion/dispatch/reference/limits/) show why two servers at their ceiling exceed the default Postgres limit of 100.
Check the database's connection limit before you start the second server: a limit sized for one server, with whatever else uses that database counted in, is the thing that runs
out.

Each Dispatch server process has a ceiling of `ConnectionsPerProcess` connections, which include its `LeasePoolSize` lease connections and its `HNSWFreezeConnections` direct work connections for the HNSW freeze; the [operating limits](/legion/dispatch/reference/limits/) page gives each value.
The HNSW freeze uses one lease reservation and those direct work connections.
Those direct connections remain unscaled even in a budgeted test process, and the lease pool's test minimum is four.
Count serving, surge and terminating Dispatch processes together when sizing a roll.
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
- A page of either version keeps loading. Each server stores its version of the dashboard's files
  in the database when it starts, before it takes traffic, and serves the other version's files
  from there, so a page one server sent finds its files whichever server answers next. A server
  that cannot store them does not start, and the roll keeps the servers it would have replaced. A
  version older than the first that stores them stores nothing, so a roll away from one of those
  versions can still leave a page asking for files no server has.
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
  is closed for its version.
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

Dispatch freezes HNSW-indexed heaps before wraparound autovacuum is due, with index cleanup disabled.
The HNSW freeze (`packages/envoy/internal/dispatch/hnswfreeze`) runs independently of NATS and the embedder.

Its fixed hourly ticker starts at boot, under the normal `hnsw-freeze` duty lease.
Each pass rediscovers every distinct heap with an HNSW index from `pg_index`, the index's `pg_class` row and `pg_am`, in every schema: each table, partition or materialized view, never a partitioned parent or a temporary table.
A partitioned parent holds no rows and has no frozen transaction ID of its own, and VACUUM skips another session's temporary table.
It freezes only heaps with a transaction-ID age strictly greater than `autovacuum_freeze_max_age - 50000000`.
It runs `VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE)` outside an explicit transaction.
The login must own the table or have `MAINTAIN` on it.

The direct per-pass connection comes from a copy of the store's connection configuration, names itself `dispatch-hnsw-freeze` and holds no shared request connection.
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

Each qualifying heap gets `msg="dispatch: HNSW freeze"`, `table`, `age_before`, `outcome=done|lock_not_taken|error`, `duration` and `verbose` with the raw heap VERBOSE summary.
A completed line also has `age_after`, the actual catalog `relfrozenxid`, `cutoff`, `cutoff_age` and `index_scans`.
`reported_new_relfrozenxid` is present only when PostgreSQL reports a new value.
A successful unchanged freeze under an old snapshot can omit that report.
The actual catalog value is still read and logged.
The notice handler matches the exact heap, never its separate TOAST summary.
When the server's shutdown cuts a pass short, each remaining qualifying heap still gets its line, with `outcome=error` and the shutdown's `context canceled`, and the inventory below still follows them.

The first successfully read pass also logs one INFO `dispatch: HNSW freeze inventory` after its table attempts.
It includes `threshold` and `tables`.
`tables` is a JSON string of `{"table":"schema.table","age":N}` entries sampled before vacuum.
That inventory includes below-threshold heaps, deduplicates multiple indexes and is `[]` when empty.
Below-threshold heaps get no run line.

`DISPATCH_TEST_HNSW_FREEZE_THRESHOLD` sets a positive absolute int64 age.
`DISPATCH_TEST_HNSW_FREEZE_INTERVAL` sets a positive interval no longer than one hour.
Both settings are refused unless `DISPATCH_TEST_HOOKS=1`.
Neither belongs in a deployment.
The scenario and seed proof driver independently requires a loopback PostgreSQL address.
The actual-server proofs and their controls are documented in the [scenario proof guide](https://github.com/cybermonklabs/legion/blob/main/scripts/e2e/docs/hnsw-freeze-scenarios.md) and the [seed proof guide](https://github.com/cybermonklabs/legion/blob/main/scripts/e2e/docs/hnsw-freeze-seed.md).

## Migrations

Dispatch applies its database migrations every time it starts, before it serves anything.
Servers starting together take turns, so a migration runs once.
Each migration waits for a lock up to the [default migration lock timeout](/legion/dispatch/reference/limits/).
When something holds the table longer, the start fails and names the migration and
what it waited on; end the holder, or let it finish, and start again.

Dispatch records each migration it applies: the name and sha256 of the file the version first
shipped with, which a later edit of the file names in its first `-- replaces:` line, and the sha256
of the text it applied. At every start, before it applies anything, it compares each recorded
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
create it empty, and start Dispatch, which migrates it from the first file. This includes a fresh
preview or development database that a newer build created and an older build then starts on:
the older build refuses it, and you reset it. It includes too a development or preview database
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
Dispatch applies each migration at start under a lock timeout, with retries.
Each transactional migration also runs under a five-minute statement timeout, which it can change
with `SET LOCAL statement_timeout`. A concurrent index build or drop gets no runner-set statement
timeout. A migration that exceeds its timeout fails that start.
Dispatch repairs rows it already holds in code, at start, rather than in a migration.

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
`GET /api/v2/delivery/measures`,
`GET /api/v2/delivery/pipeline`, `GET /api/v2/delivery/timeline`, `GET` and
`PUT /api/v2/settings/delivery`, `GET /api/v2/projects/{key}/legion/board`,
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
