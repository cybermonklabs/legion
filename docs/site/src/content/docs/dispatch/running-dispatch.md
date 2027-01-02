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

To start from `latest`, read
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

To enable reranking for full searches of the present, set `DISPATCH_RERANKER=azure` with
`DISPATCH_AZURE_RERANK_ENDPOINT` and `DISPATCH_AZURE_RERANK_DEPLOYMENT` for the separate reranking
account. Use the existing federated Azure sign-in; the embedding key cannot authenticate the
reranker. Set `DISPATCH_RERANK_TIMEOUT` to the measured latency budget. The server then reranks only
a full search whose request asks for it ([Search](/legion/dispatch/server/search/#ranking-and-paging)),
and every full search with `DISPATCH_RERANK_EVERY_SEARCH=on`, but never a search whose every word is
a key such as `SAIL-1` of a project its caller can read, or a search of a bare run ID, one number of
10 or more digits with no kind named. It can reorder the first 50 hits, but keeps
the fused order if the reranker fails or misses the deadline. Each page makes its own reranker call,
so when one call fails or orders the hits otherwise, an item can appear on two pages or on none.

To turn reranking off, remove all of its settings: `DISPATCH_RERANKER`,
`DISPATCH_AZURE_RERANK_ENDPOINT`, `DISPATCH_AZURE_RERANK_DEPLOYMENT`, `DISPATCH_RERANK_TIMEOUT` and
`DISPATCH_RERANK_EVERY_SEARCH`.
Dispatch refuses to start with a part of the set. Remove the Azure sign-in too when nothing else
reads it, because Dispatch also refuses a sign-in that has no reader.

To rotate the shared agent token without locking agents out, set `DISPATCH_AGENT_TOKEN` to the
new value followed by the old one, separated by a space, until every agent has moved, then set
the new value alone.

`DISPATCH_ROLES` is a comma-separated list of distinct roles, with `all` as the default.
The `api` role serves the dashboard, API and live dashboard socket; `rooms` serves the document socket; and `worker` runs background jobs without application routes.
Every role serves `/healthz`, `/livez` and `/metrics`.
The `worker` role runs both the merge window reconcile and the evaluator when `DISPATCH_MERGE_WINDOW_REPOS` names repositories and the GitHub App's private key is configured.
The `DISPATCH_POOL_SIZE_*` settings are optional, and only for pools the process's roles open.
[Roles](#roles), under Running more than one copy, says what each role serves and which pools it opens, with each pool's default and floor.

When neither `NATS_URLS` nor `DISPATCH_NATS_DISABLED=1` is set, Dispatch reads the NATS address
from `envoy.natsUrls` in `${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json`, the file agents use,
whatever that file's `envoy.enabled` says, so set one of them explicitly.
With NATS on, set `ENVOY_MACHINE_ID` to the machine id Dispatch's NATS grant is built for: the hub's `dispatchMachineId` user or the broker's `dispatch/<machine id>` entry, which is its listener's machine id, and envoy-infra's `gcp:Dispatch` and `aws:Dispatch` set it only with `ownReplyInbox`.
`gcp:Dispatch` sets it to its `hostname`, and `aws:Dispatch` to its component name.
Unset, Dispatch starts and sends each event by a single publish, with no fast batch, and takes the answers under `_INBOX.`; it logs one WARNING line, and `/healthz` reports `outbox_one_at_a_time` `true`.
Against a NATS server that grants nothing, any id serves that holds no wildcard, space, percent sign, double quote or character that does not print, such as a control character or U+200B, and no byte that is not UTF-8, and whose durable name `listener-<machine id>` is within NATS's 255-byte limit and is not `listener-ci-repairs`, which Envoy keeps for its reader of CI repairs.
Dispatch refuses any other id at startup, `ci-repairs` among them, and `envoy-dispatch config check` and `migrate` refuse it too.
A grant made by hand must admit `_INBOX_envoy.dispatch.<machine id>.>` as one subscribe entry and hold no subscribe deny that overlaps it: nats-server 2.15.4 refuses a subscription only for a deny that covers all of it, so a deny of a part passes both probes and can still drop the stream's answers.
In that entry, write each `.`, `/` or `\` of the machine id as `%2E`, `%2F` or `%5C`: the id `host.example` needs `_INBOX_envoy.dispatch.host%2Eexample.>`.
With `ENVOY_MACHINE_ID` unset, give a grant made by hand `_INBOX.>` as one subscribe entry.
If `noAuthUser` names Dispatch's user, every client that connects without a NATS credential shares Dispatch's grant, its inbox included.
A Dispatch that reaches NATS only through a SOCKS5 proxy, such as a tailnet sidecar's, sets
`ENVOY_NATS_SOCKS5_PROXY` to the proxy's `host:port` (for example `127.0.0.1:1055`) with
`ENVOY_ALLOW_REMOTE_NATS=1`, and every NATS connection then goes through the proxy, which is
handed each server's host name unresolved.
When some agents connect to a second set of NATS servers, name those servers in `DISPATCH_NATIVE_NATS_URLS`, in the form of `NATS_URLS`.
Dispatch then also reads that set for the live view of an agent: its frames, its history, and a stop of its turn.
Nothing else in Dispatch uses the second set, and the events of the bus stay on `NATS_URLS`.
Dispatch logs in to the second set as it does to the first, through the same proxy, and the second set must grant Dispatch what the first grants it.
A list that Dispatch cannot read stops it at startup, but servers that are down, or that refuse its login, do not: the live view of the agents on the other set goes on, and Dispatch keeps trying.
Set `DISPATCH_NATS_DISABLED=1` only where one Dispatch process uses the database ([Running more than one copy](#running-more-than-one-copy)).

Dispatch never creates or changes `ENVOY_NOTIFICATIONS` and runs no stream keeper.
Before starting Dispatch on a new bus, start a [shared Envoy listener](/legion/dispatch/envoy/#running-the-listener) and wait for it to provision the stream.
Dispatch first tries each server of its NATS address list for up to five seconds, and begins no new try once 12 seconds have passed.
With `NATS_SERVICE_GOOGLE_AUDIENCE`, reading the Google credential can add up to ten seconds to a try.
It then waits up to five more seconds for the connection and a read of the stream together.
If the stream exists, Dispatch starts.
If NATS confirms it is missing, Dispatch exits with an error before binding a port, naming a restart of the hub's session listener (`envoy-nats-listener`), whose start makes the stream.
If Dispatch cannot connect or cannot read the stream, it logs the problem and starts serving.
It checks again after connecting and while connected, and the outbox retries unpublished events once the stream is available.
These startup and read rules hold whatever `ENVOY_STREAMS_OPERATOR_MADE` says.

Dispatch uses `ENVOY_NATS_REPLICAS` only for its webhook redelivery bucket.
With `ENVOY_STREAMS_OPERATOR_MADE` unset or `0` (the default), it creates the bucket or raises its replica count when the first connected sweep opens it, not during boot.
Set `ENVOY_STREAM_MAX_BYTES` on the listener alone.
Dispatch ignores the setting and warns at startup if it is set.

With `ENVOY_STREAMS_OPERATOR_MADE=1`, Dispatch makes no stream or bucket: it opens the existing redelivery bucket without creating it or raising its replicas.
The topology Job (`envoy-infra topology apply`) makes that bucket from its table, and the hub's session listener makes the notification stream at its start.
A missing redelivery bucket does not end Dispatch's boot.
It fails the sweep's open, and the next sweep tries again.
The error names the bucket's stream and the topology Job; Dispatch creates nothing while it waits.

Set the broker's `BROKER_NATS_STREAMS_OPERATOR_MADE=true` only after every program beside the NATS auth service starts with `ENVOY_STREAMS_OPERATOR_MADE=1`.
The auth service then removes stream create, update, delete and restore permissions from every client's grant but the operator's and the topology Job's, the session listener's among them.
The topology Job keeps the create and update of the streams in its table, by name.
The two audit drills, `audit-drill` and `audit-drill-control`, keep the delete of `audit/drill`, a stream that cannot exist.
From then on the topology Job still makes the redelivery bucket, but no program's start makes a missing notification stream, whichever step an error names.
So the hub must hold every store that a running program needs before you turn the setting on.
The [hub guide](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/nats-hub.md#the-auth-service) says how to make such a store later ("The stores that the Job does not make").

`DISPATCH_ROLE_DELIVERY` says how Dispatch sends a comment, a message or an event to a role: `listener`, the default, through the Envoy listener and the notification stream, or `service`, through Envoy's role service.
At `service` Dispatch needs a running role service, and `ENVOY_MACHINE_ID` as the broker's `dispatch/<machine id>` entry writes it, with no dot in it: the outbox takes an id with a dot, the role service does not.
Without the id, with a dot in it, or with `DISPATCH_NATS_DISABLED=1`, the server, `config check` and `migrate` stop and name the setting.
Give each process of the server the same value: the one with the `worker` role sends, and the one with the `api` role takes the replies and records whom they came from.
Update the listeners first: each one that the role service hands messages to needs the release of this Dispatch or a later one. An earlier listener can hand a kept message to a role's holder twice.
While nobody serves, messages to roles wait, and they go out once the role service answers. None goes to the listener instead.
A comment, a direct message or an event that is too large for one message arrives without its long parts, such as the replacement text of a suggestion, at either value, and the agent reads the item in Dispatch.
An agent that was away can read a message that the role service kept, give the role up and only then reply. Dispatch refuses that reply with 403, since nothing tells it who took the message; the agent can comment on the issue. At `listener` the reply is taken.
While the role service keeps a mention, an agent that holds both the mentioned role and the issue's role sees the comment twice, once for each role.
The role service takes no message for a role until its stores hold the record that says who serves that role (`packages/envoy/cmd/role-service/README.md`, "Which side serves a role").
Meanwhile Dispatch logs a warning, `dispatch outbox: role sends wait`.
It logs an error, `dispatch outbox: role sends are not taken`, when somebody has to act. Its `reason` says why:

- `right_refused`: NATS refuses the request or the subscription for its answer. The auth service has no entry for `machine_id`, or its release gives no such right.
- `forbidden_caller`: the role service does not accept what Dispatch states about itself, so the two run releases that do not match.
- `topic_not_in_project`: Dispatch's rights do not cover the role's project.
- `outage`: a message has waited since `since`, at least five minutes, and the role service has taken no message in that time.

Dispatch writes each of these lines once a minute at most.
`count` is how many sends the line stands for: its own, and those since the line before it with the same reason. Sends that no later line follows are not counted anywhere.
To go back, set `listener`: the waiting messages then go out that way.

`DISPATCH_SESSION_DELIVERY` says how Dispatch reads sessions and their follows, and sends each message to one session: `listener`, the default, through the Envoy listener's routes, or `envoy`, through Envoy's public interfaces.
At `envoy` Dispatch reads the presence records, asks the endpoints that a listener serves for Dispatch, and stores each message on the notification stream itself.
By its presence records a session is `live` for 5 minutes and `gone` after 1 hour. `ENVOY_SESSION_LIVE_WINDOW` and `ENVOY_SESSION_GONE_HORIZON` do not move those two limits. They still count in what the listener answers about one session, so at other values than their defaults a list and a message can judge the same session differently.
It needs `ENVOY_MACHINE_ID` by the rule of `DISPATCH_ROLE_DELIVERY=service`, and it stops beside `DISPATCH_NATS_DISABLED=1`. Each of the two settings works at either value of the other.
At `DISPATCH_ROLE_DELIVERY=listener` a message to a role still goes through the listener's send route, and who holds a role comes from the listener at either value, so keep `ENVOY_URL` set.
At `envoy` Dispatch stores what it sends to one session, such as a direct message or a mention, on `notifications.dispatch.agent.<project>.<session>`, also while `DISPATCH_SESSION_COPY_FORM` is unset.
Before you set `envoy`:

- Update each listener that serves sessions to `legion-envoy` 95.0.0 or later, so that it writes presence records. A session whose listener writes none is missing from every page and mention.
- Update the listener beside Dispatch, which serves the endpoints, to the release of this Dispatch or a later one.
- Make sure that the listener release that you would go back to also reads `notifications.dispatch.agent.<project>.<session>`. An older one leaves the messages there unread.
- Make sure that the bucket `envoy_known_sessions` exists. A listener serves without it, but only its records name a session that runs with no registration, so without them Dispatch cannot list every session.
- Set `ENVOY_DISPATCH_ENDPOINTS=on` on the listener beside Dispatch, and wait until `dispatch_endpoints` on its `/healthz` says that it serves them.
- Give Dispatch its machine id, and let NATS grant the three rights that go with it: the presence records, the answers of the endpoints and the acknowledgements of the stream.

Then give each process of the server the same value.
The change is done once `/readyz` of each new process names nothing in `missing` and a message to a running session has arrived once.
While nobody serves the endpoints, messages to sessions wait and go out once they are served. None goes to the listener instead.
At `envoy` a comment in a private project, and a follower's copy of an event there, goes to no session that lacks the project: Dispatch asks Envoy before it stores the copy, and a refused mention says so on its delivery line. Envoy has no list of projects for a session that runs without a registration, so that session gets its copy, as at `listener`.
To go back, set `listener`: what waits goes out that way. Dispatch gives a message the same id at both values, so the stream keeps one copy for the session of a message that was tried at each. The Legion daemon of a stopped agent can be handed such a message a second time, and takes it once.

People sign in through a Cognito sign-in pool or with Google directly by default, and Dispatch
names each person by their lowercase email. `DISPATCH_IDENTITY=iap` names people from the
assertion Google Cloud's Identity-Aware Proxy signs instead
([Behind Identity-Aware Proxy](#behind-identity-aware-proxy)).
`DISPATCH_IDENTITY=header:X-Dispatch-User` names people by the `X-Dispatch-User` header; it is for
tests and local harnesses only, needs `DISPATCH_IDENTITY_HEADER_TRUSTED=1`, and refuses the
sign-in settings `DISPATCH_SIGNIN_ISSUER`, `DISPATCH_SIGNIN_CLIENT_ID`,
`DISPATCH_SIGNIN_CLIENT_SECRET`, `DISPATCH_SIGNIN_GROUP` and `DISPATCH_SIGNIN_DOMAIN`. Serve
Dispatch over HTTPS. `DISPATCH_INSECURE_COOKIE=1` is only for trying it over plain HTTP on your own
machine.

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
does anyone whose refresh token the issuer refuses as expired or revoked, unless they have signed
in again since. A refresh the issuer
does not answer, as in an outage at the issuer, signs nobody out: that request is refused with
`503 SIGNIN_UNAVAILABLE`, and the person's first request after the issuer answers again refreshes
and goes through. Logout ends Dispatch's session only, not the issuer's.

If the pool's app client rotates refresh tokens, give the rotation a grace period
(`RetryGracePeriodSeconds`). Two Dispatch processes can refresh one sign-in at the same moment,
and without a grace period the issuer refuses the token of the second one, which can sign the
person out.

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
their cookie expires, 30 days after it was issued.
Before the new holder can sign in, end the old holder's sessions ([Identity](/legion/dispatch/server/identity/)).

Moving a deployment from the Cognito pool to a domain needs no session-generation bump: the first
sign-in under the domain records a subject the address's row did not hold before, which ends
every session of the address by itself (the same check that ends a reassigned address's sessions,
above). It still needs the refresh-token step: revoke everyone's refresh tokens at the pool (a
global sign-out, or disabling the app client), then clear any still stored in plain text —
`update people set refresh_token = null, confirmed_at = null where refresh_token not like 'v1:%'`
— before the cutover: domain mode's own retirement sends such a row's token to Google's
revocation endpoint instead, which cannot revoke a token Google never issued. The leased startup
repair logs an error on each attempt until the row is cleared or its person signs in again. A
person's own next sign-in under the domain overwrites their sealed pool token anyway, but someone
who never signs in again can keep theirs in `people`, redeemable at
the pool until it expires or is revoked there.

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
Dispatch compares the `Origin` that a browser sends with an entry as written, so it refuses to start on any other spelling in `DISPATCH_SERVED_ORIGINS`.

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
  So does such a `POST` to `/api/v2/rum/forward`, `/api/internal/rum/forward`, `/auth/github/start` or `/auth/github/complete` that carries an `Authorization` header, since those routes read only a person's identity.

- A document socket (`GET /ws/doc/<id>`) opened with a session cookie or an Identity-Aware Proxy assertion answers the same `403`, because it carries edits as the person.

- A signed agent request that names the address is refused.

- A read, and an agent's write that carries an `Authorization` header, are answered as at the canonical address.

So a former address passes no cookie check, no sign-in and no proof check.

No two addresses of Dispatch share a host name: the canonical address, the served addresses and the former addresses, compared by name at any port.
Dispatch refuses to start on two addresses with one host name, on an entry spelt otherwise, on either list without a canonical address, and on either list with `DISPATCH_DEV_SIGNIN=1`.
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
   On `gcp:Dispatch`, unset the tailnet inputs and list the tailnet name in `formerOrigins`.
   The component builds no front door, so this apply deletes the front door's objects.
   With `deletionProtection` true, its default, the Tailscale Service `svc:<hostname>` is protected, and Pulumi refuses to delete a protected resource: unprotect that one resource first, with `pulumi state unprotect` and its URN.

A server has 30 seconds from its stop signal to answer the requests it holds and stop.
During that drain, `/metrics` remains available on the original address; new application requests receive `503 NOT_READY` and their connections close.
On `gcp:Dispatch`, two inputs set how the server's pod stops:

- `preStopSeconds`, 5 by default, is how long the pod waits before the signal.
  The server keeps answering during the wait, while the pod's removal from routing reaches every proxy and load balancer that sends to it.

- `terminationGracePeriodSeconds`, 35 by default, is the pod's grace period.
  It holds the wait and then the server's 30 seconds, so `gcp:Dispatch` refuses one under `preStopSeconds` plus 30.

A load balancer that takes longer than 5 seconds to stop sending requests to a stopping pod needs a longer wait, and a grace period raised with it.

## Frames and the page policy

Every page Dispatch serves carries `Strict-Transport-Security: max-age=31536000; includeSubDomains`, `X-Content-Type-Options: nosniff` and enforced Content-Security-Policy headers, and every file it serves carries `nosniff`.
The policy allows Dispatch's own scripts alone: the files of the web app's build, below `/assets/`, `/push-label.js`, which push notifications load, and each inline script of the page served by that script's SHA-256, the browser RUM configuration element among them when RUM is on, which Dispatch reads from the page it serves, so a new build of the web app needs no change to the server.
A worker starts from a file below `/assets/` or from `/sw.js`, the service worker of push notifications, and from no other.
A file that somebody uploads to Dispatch runs neither as a script nor as a worker, even from a copy that a browser stored.
A form may lead only to Dispatch, also through a redirect, so Dispatch answers Connect GitHub in Settings with a page that goes on to GitHub.
Images come from Dispatch's own origin and from `data:` addresses alone: the browser requests no image that Markdown names on another site, and shows it as a broken image.

A worker follows the policy that its own script came with, so every file below `/assets/` and `/sw.js` carries the policy too.
Below `/assets/` it also lets WebAssembly compile (`'wasm-unsafe-eval'`), which colours Go, C++ and Markdown code; no page's policy allows that.

The policy names the build's files at the address that the browser asked, its `Host`, so a page works at an address that no setting names.
A proxy in front of Dispatch must pass the browser's `Host` on unchanged; if it substitutes another host that a policy can name, the browser refuses the page's own scripts and the page stays empty.
At an IP address other than `127.0.0.1`, a host name with an underscore, a final-dot name or another address that the policy cannot name, Dispatch sends two enforced policies.
One admits its own origin alone, and the other admits only the build's script and worker paths at any HTTP or HTTPS host and port; a request must satisfy both.
Both policies carry the page's inline-script hashes and, where applicable, the assets' WebAssembly permission; both report to `/api/csp-reports`.
Chromium, Firefox and WebKit match wildcard sources to IP addresses, which [CSP's host-matching rule](https://w3c.github.io/webappsec-csp/#match-hosts) does not promise.
A browser that follows the standard's IP restriction refuses the build at that address rather than allowing an upload.

A browser sends each thing that the policy refused to `POST /api/csp-reports`, and Dispatch logs the report's directive, the blocked origin and the page path, never a whole address, and counts it ([Metrics](#metrics)).

Every page refuses to be shown in a frame of any site, with `frame-ancestors 'none'` in its policy and `X-Frame-Options: DENY`, but one: an issue's conversation page, `/issues/<key>/conversation`, which another site can show in a panel.
Dispatch matches that page on the path as the browser sent it, so a path that only cleans to it, with a trailing slash, an encoded slash, or dot segments behind an encoded slash, is another page and refuses every frame.
`DISPATCH_CONVERSATION_FRAME_ORIGINS` names the sites that may frame it, comma-separated, such as `https://evals.example,https://dashboards.example`.
That page's `frame-ancestors` then names those origins alone, and it carries no `X-Frame-Options`, which can name no site.
Unset or empty, the conversation page refuses every frame, as every other page does.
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
domain and it names a Google account, named by the assertion's `email`, lowercased.
`DISPATCH_SIGNIN_ISSUER`, `DISPATCH_SIGNIN_CLIENT_ID`, `DISPATCH_SIGNIN_CLIENT_SECRET` and
`DISPATCH_SIGNIN_GROUP` are refused: Dispatch runs no sign-in of its own, so `/auth/start`
answers `503 SIGNIN_UNCONFIGURED`. Grant IAP access to the people who should reach Dispatch as
well; Dispatch's own check stands behind IAP's.

IAP signs a fresh assertion for every request, so Dispatch keeps no session for it, and Dispatch's logout signs nobody
out of IAP. A person whom IAP or the domain stops admitting keeps their personal tokens and machine logins until those expire or are revoked. A person's API request with no token and no valid assertion, or one for a person the domain does not admit, is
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
you first change the key in: a server of the release before reads both keys as one, and signs everyone out. Removing a key
revokes no refresh token at the issuer: whoever holds a database backup and the old key can still
use the tokens sealed under it, and until step 3 the key's holder can sign a cookie. After a key
leaks, do step 3 as soon as step 2 has rolled, and follow [Identity](/legion/dispatch/server/identity/).

Separate the keys with one space or one line feed. Every whitespace character separates two keys,
so a key itself holds none, and two in a row, a CR LF among them, enclose an empty key, which
Dispatch refuses to start with.

On a deployment built by `envoy-infra`'s `gcp:Dispatch`, you write no key and edit no Secret:
each step above is one `pulumi up` of the component's `signingKeyGenerations`, the ordered list
of key generations `DISPATCH_SIGNING_KEY` holds. A deployment running one key is at `[0]`; step 1
is `[0, 1]`, step 2 is `[1, 0]`, and step 3 is `[1]`. The component generates each generation's
key, renders them in the list's order and replaces the app's pods on each apply, which is the
restart each step needs. Where you keep the keys in Kubernetes Secrets of your own, the component's
`signingKeys` holds the same ordered list by the Secrets' names, and each step is one `pulumi up`
of it. Its README (`packages/envoy/infra/README.md`) holds the rest of the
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
   Keyword search ranks with BM25 where the database holds the extension `pg_textsearch`, and with PostgreSQL's built-in text search where it does not; the boot creates the extension itself where the server loads it in `shared_preload_libraries` and Dispatch's login may create it, and logs which ranking it took ([Ranking without pg_textsearch](/legion/dispatch/server/search/#ranking-without-pg_textsearch)).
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
needs an AWS region and AWS credentials for Bedrock, or the Azure settings ([What it needs](#what-it-needs)); without
either, the server serves everything else.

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
  together. Saving checks that the GitHub App can read the repository and starts the source's
  import; after that, a push of the branch imports it again.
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

[Configuration](/legion/dispatch/reference/configuration/) holds the quota, per-call charge and boot-refusal rules for Rewrite, Define and the command bar's card.

The full list of settings is in [Configuration](/legion/dispatch/reference/configuration/).

## Comparing a new question with earlier answers

Before `dispatch ask` creates a question, Dispatch can compare it with the questions that a person already answered, and refuse a likely repeat ([Comparing a new question with earlier answers](/legion/dispatch/server/ask-comparison/)).
It is off until you set its model group, `DISPATCH_ASK_COMPARE_MODEL_*`, and on whenever it is set.
The group takes the same settings as the one of [Rewrite and Define](#rewrite-and-define), and a group set in part stops Dispatch from starting.
To switch the comparison off, unset the group and restart Dispatch.
Where only this group uses the keyless Azure sign-in, unset the sign-in too, because Dispatch does not start with one that nothing uses.

## Command-bar runs

Dispatch stores command-bar runs separately from short answers.
The creator reads a run with `GET /api/v2/going-runs/{id}` and stops it with `PUT /api/v2/going-runs/{id}/state` and the JSON body `{"state":"stopped"}`.
The stop releases the worker's lease before returning.
While every project is public, each credential of the creator that holds the person scope can do so.
Once a project is private, only the creator at their own sign-in and the personal token that asked the run can, and only while they see each project that the run, or a run that it continues, names or was given something of.
The token also loses its runs while its own list names a private project that the creator does not see, whatever each run names, because a reply can hold that project's words.
A limited member is held to this while every project is public too.
They get no run that does not say what it was given, as a run of an earlier version of Dispatch does not, and none that continues one.
Everybody else gets the answer for a missing run, because a run answers with all that the credential which started it may read, whichever project it was asked in.
To reconnect to a run's events, send `Last-Event-ID` on `GET /api/v2/going-runs/{id}/events`.

The maintenance sweep removes a conversation seven days after its newest run starts.
It stops a run whose worker lease and remaining working time have expired.
The server logs each terminal transition committed by the run store with `aid` set to `bar-run`.

A server in the `api` role takes each queued run.
For a run whose `line` is `do` or not set, it plans the change, waits for the person's approval, makes the approved changes and reverses them on request.
A run whose `line` is `ask` or `file` gets one reply, which says that this service only makes changes.
The server needs both the decision model below and the model group of [the command bar's card](#the-command-bars-card), which writes the titles of new issues.
Without either one, new runs stay queued.
`GET /api/v2/settings/text-model` answers `model_configured: true` when the model group is set.
It says nothing of the decision model: a server that starts without a usable one logs a warning that the command bar decides nothing.
One server works on at most four runs at a time and three minutes on each, and a server that stops leaves its runs for another to finish.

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
Whoever may read the run can read the saved plan, either at `GET /api/v2/going-runs/{id}/plan` or with the run itself.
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
store. A liveness probe on `/healthz` or `/readyz` would restart servers during a database outage,
and each new server while Dispatch's NATS grant lacks the outbox's inbox.

Use `GET /readyz` to decide when to send traffic. Ask the new server itself, not a proxy that can
answer from the previous version. While a step-on server starts, `/readyz` answers `503` with
`{"ready":false,"missing":[...]}`, and `missing` names what the release still lacks, in this
order:

- `migration <version>_<name>` for each migration of the image the database has not recorded.
- `migration <version>` for each migration that the newest baseline names, of which the image holds no file, where the database records other migrations but not this one.
  No run of this version applies it: `envoy-dispatch migrate` refuses such a database and names the release to run first ([Migrations](#migrations)).
- `pass <name>` for each required release pass not yet finished ([Migrations](#migrations)):
  `pass moved-post-writers-copy` (while this build's receipt is missing and the pass has left nothing open),
  `pass workflow-step-order-fill` (until the fill is done),
  `pass workflow-task-attempt-keys-fill` (until the fill is done and its triggers are `ENABLE ALWAYS`),
  `pass person-nodes-fill` (while this build's receipt is missing),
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

Until one read finds nothing missing, a server with the step off answers `/readyz` from a read of
the release prerequisites on its shared pool, within one second: `503` naming what is missing as
the list above does, or `database` when that read fails, with `outbox_inbox` beside either while the
outbox's reply path is not ready.
After the gate opens, or once that read of a server with the step off finds nothing missing,
`/readyz` answers `200` with `{"ready":true,"missing":[]}` when Postgres answers a ping on a
dedicated health connection within one second and the outbox's reply path is ready, and `503`
otherwise, with `missing` naming each part that is not: `database`, `outbox_inbox` or both. It
does not check the release prerequisites again, and the file store does not decide readiness.

### The outbox's inbox and readiness

NATS decides readiness only through the outbox's reply path, at `DISPATCH_ROLE_DELIVERY=service`
through the role service's answers, and at `DISPATCH_SESSION_DELIVERY=envoy` through what reads sessions
(both below). The reply path is the outbox's own connection, its inbox and
the subscription under that inbox that hears the stream's answers, which Dispatch's grant for
`ENVOY_MACHINE_ID` admits. With that setting unset, the inbox is under `_INBOX.`, which the grant
admits too, and the outbox sends no fast batch. `/readyz` reads the reply path's state directly, with
no cache, so it answers without waiting on NATS. Once the NATS server has confirmed the
subscription, the server stays ready for the life of its process, whatever the subscription does
later. Until then, a refusal makes the server not ready, also after its connection ends, and
`missing` names `outbox_inbox`. With no refusal, a subscription sent and not yet confirmed is not
ready, and one not yet sent, as while NATS is down, is ready. While the inbox is refused, the outbox sends nothing. After a refusal, the outbox's
connection asks for the inbox again every 2 seconds, and reconnects by itself once the grant admits
it. It also reconnects about every 30 seconds while the refusal lasts, because a connection that
signed in through the secrets broker keeps the rights of that sign-in: an inbox that the broker
grants later is admitted at the next reconnect, so after up to about 30 seconds. The outbox sends
again once the subscription is confirmed after a reconnect. Each reconnect that is refused again
writes the `ERROR` line below again.

So a release whose grant lacks the inbox never becomes ready, while a grant withdrawn from running
servers stops their outboxes and leaves them serving: their events wait in Postgres.
Neither probe's status shows that second case. `/healthz` names the refusal in `outbox_inbox_refused`, and each server
writes one line at `ERROR` the first time the NATS server refuses the inbox after each connect:

```json
{"time":"<RFC 3339 time>","severity":"ERROR","message":"dispatch outbox: the server refused the outbox's inbox","inbox":"<subscription>","reason":"<the NATS server's refusal>"}
```

Alert on the `message` of that line.

By that rule, a NATS that is down, unreachable or reconnecting, or a connection
that NATS closed, takes no confirmed server out of service.
During an outage the deploy order is the only guard against a release whose grant lacks the
outbox's inbox: a server started during the outage has sent no subscription, so it serves until NATS
returns and it sends one, and from then on that rule decides.
For `gcp:Dispatch` at one replica or with `replaceUnderHold`, and a single-task `aws:Dispatch` on a tailnet, the old process stops before the new one starts, so no check can keep the earlier release serving: the NATS server must grant the outbox's inbox before a release that uses it rolls out.

At `DISPATCH_ROLE_DELIVERY=service`, `/readyz` of a process with the `worker` role also answers `503`, with `role_service_replies` in `missing`, while NATS has not yet admitted the subscription that the role service's answers arrive on, or refuses it.
The process waits up to five seconds for that answer at its start.
Before the process first reaches NATS it has asked for no subscription, so `/readyz` does not name it, and the server serves.
Once NATS has admitted the subscription, `/readyz` does not name it again: a right that goes away later takes no server out.

At `DISPATCH_SESSION_DELIVERY=envoy` the same holds for a process with the `api` or the `worker` role, under two names:

- `session_endpoint_replies`: NATS has not admitted the subscription that the answers of the listener's endpoints arrive on.
- `session_presence`: NATS refuses the read of the presence records, or their bucket does not exist. Dispatch asks again every 30 seconds until one read succeeds.

Whenever NATS refuses one of the three, Dispatch logs the error `dispatch: NATS access is missing` once a minute, with the name in `access` and NATS's words in `error`, and `refused` on `/healthz` holds the name.
Give that line an alert: a right that goes away from a running server shows nowhere else, since `/readyz` and the status of `/healthz` stay as they are.

### Dependencies and build

Use `GET /healthz` for dependency and build diagnostics. Before a step-on server opens
application routes, `/healthz` and those routes answer `503 NOT_READY`, a body with none of the
fields below; `/readyz` says why. After that, `/healthz` answers `200` when Postgres answers and
the outbox's reply path is ready, as `/readyz` reads it:

```json
{"ok":true,"db":true,"nats":null,"outbox_nats":null,"outbox_inbox":null,"outbox_inbox_refused":null,"outbox_one_at_a_time":null,"missing_streams":null,"role_delivery":"listener","role_service_replies":null,"session_delivery":"listener","refused":[],"files":null,"signin":null,"service_tokens":null,"github":null,"commit":null,"fleet_commit":null,"schema_version":20261221120305,"outbox_publisher":false,"idempotency_keys":true}
```

- `ok` is whether this server can serve requests: `db` is true and the outbox's reply path is
  ready, as `/readyz` reads it. `envoy-infra`'s `gcp:Dispatch` readiness probe without
  `migrateStep`, `aws:Dispatch`'s load balancer target group, the Compose health check and its
  auto-deployer read this status, so while NATS is up a release whose grant lacks the outbox's
  inbox does not pass them.
- `db` is whether Postgres answered within two seconds. When it does not, the answer is `503` with
  `db: false`.
- `nats` is whether NATS is connected, or `null` when NATS is turned off. A server serves while NATS
  is down, so it never decides `ok` or the status, and a NATS that stops answering without closing
  the connection reads `false` after about two to three seconds.
  It does not cover the server's separate connection for open documents.
- `missing_streams` is `[]` if the last stream read found `ENVOY_NOTIFICATIONS` and `["ENVOY_NOTIFICATIONS"]` if it confirmed the stream was missing.
  It is `null` when presence is unknown or NATS is turned off.
  It reports a cached result and does not decide `ok` or the status.
- `outbox_nats` is whether the outbox's own NATS connection is connected, or `null` when NATS is
  turned off. It never decides `ok`, the status or readiness. A process that does not run the
  [`worker` role](#roles) opens no such connection: this field and the three below are
  `null` there, and neither of its probes depends on the outbox's inbox.
- `outbox_inbox` is the state of the subscription under the outbox connection's inbox since that
  connection last connected: `not_subscribed` (no connection, or a subscription not yet sent),
  `pending` (sent and not yet confirmed), `confirmed` or `refused`, or `null` when NATS is turned
  off. [The outbox's inbox and readiness](#the-outboxs-inbox-and-readiness) says when this state makes
  a server not ready.
- `outbox_inbox_refused` is the server's refusal of that subscription while a refusal is the last
  settled outcome, or `null` otherwise and when NATS is turned off. While it is set, the outbox
  sends nothing, and [the same rule](#the-outboxs-inbox-and-readiness) says when `/readyz`, and
  `/healthz` with `ok: false`, answer `503` for it. A connection that is lost, reconnecting or closed neither sets
  nor clears it: only a confirmation after the connection has connected again clears it.
- `outbox_one_at_a_time` is `true` while the outbox sends one publish at a time, with no fast batch, by
  its own settings: `ENVOY_MACHINE_ID` is unset, or `DISPATCH_OUTBOX_LANE_WINDOW` is `1` or `2`. It is `null`
  when NATS is turned off.
- `role_delivery` is the value of `DISPATCH_ROLE_DELIVERY`, in every role.
- `role_service_replies` is whether NATS admits the subscription that the role service's answers arrive on: `not_connected`, `pending`, `confirmed` or `refused`.
  It is `null` in a process that asks the role service nothing: at `listener`, without the `worker` role, or with NATS turned off.
  It never decides `ok` or the status.
- `session_delivery` is the value of `DISPATCH_SESSION_DELIVERY`, in every role.
- `refused` names what NATS refuses this process now: `role_service_replies`, `session_endpoint_replies` and `session_presence`, as [readiness](#the-outboxs-inbox-and-readiness) says.
  It is `[]` when NATS refuses nothing. It never decides `ok` or the status.
- `files` is whether the file store's bucket (`DISPATCH_FILE_STORE_BUCKET`) answered within two
  seconds, or `null` when no bucket is set. It never decides `ok` or the status: a bucket that
  stops answering is `200` with `files: false`, so an outage of the bucket fails uploads and
  downloads and nothing else.
- `signin` and `service_tokens` are whether the sign-in issuer and the service-account token issuer
  have been reached, or `null` when the issuer is not set or the process has no `api` role.
  Neither decides `ok` or the status.
- `github` names each GitHub read the server makes in the background, with how its newest attempt
  went, or is `null` when no GitHub App is configured or the process has no `worker` role.
  It never decides `ok` or the status.
  [GitHub reads](#github-reads), below, says what it holds.
- `commit` is the source commit this server's image was built from, or `null` in a build that was
  not stamped.
- `fleet_commit` is the commit every running server was last found serving, the latest announced
  build, or `null` before any was found. It is read from the database, so it is reported while NATS
  is down too. It can trail by a few seconds.
- `schema_version` is the newest database migration applied.
- `outbox_publisher` is whether this server is the one publishing notifications to NATS now.
  One server publishes at a time, so a healthy server can say `false`, and it always does when NATS is turned off or the process has no `worker` role.
  It never decides `ok` or the status.

A check that needs the notification stream asserts both `nats: true` and `missing_streams: []`.
A check that needs the bucket or sign-in asserts `files: true` or `signin: true` itself.

The bounds of the database and file-store checks leave time for the three-second probes of Compose
and the auto-deployer, and for the five-second default of an Application Load Balancer.

### GitHub reads

`github` reports four background reads, in the order below. Each runs under a lease, so one server makes the read in each period; the architecture import instead reads under a claim of each source.

- `webhook_redelivery`: the sweep that asks GitHub to redeliver the webhook deliveries that
  failed, every 2 minutes.
- `architecture_import`: the reads of the architecture sources whose rows say a read is owed. No
  timer reads a source: an event marks it owed, and each `worker` server marks, as it starts and
  each hour, a source no answer of GitHub reached for 24 hours (below).
- `delivery_reconcile`: the read of pull-request check runs, missing details of stored pull requests,
  and pull request heads, every 5 minutes. Each hour it also reads the open pull requests of a fork's
  parent that Dispatch learned from the fork's commits, of a repository its App is installed on
  nowhere, which no event reaches.
  The webhook redelivery sweep recovers missed merge and deploy-run deliveries.
- `ci_reconcile`: the [legacy CI reconcile](/legion/dispatch/server/ci-reconcile/) reads from GitHub, in passes every 5 minutes, checks of open heads whose CI record may be behind. It stops when [CI lane controls](/legion/dispatch/server/ci-lane/) switch serving to the event-fed record and resumes on `ci-lane legacy` or `ci-lane suspend`.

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
  RFC 3339 UTC. It is `null` unless the state is `succeeded` or `failed`. Judge by it how old the
  attempt is, rather than treating a stored success as a check made now.
- `cause` is one fixed sentence for the kind of the attempt's first failure. It is `null` unless the
  state is `failed`. The kinds are:
  - `not_found`: GitHub did not find what the read asked for.
  - `refused`: GitHub refused a request, or the App lacks the access that the read needs.
  - `rate_limited`: a GitHub rate limit stopped the read.
  - `no_answer`: GitHub gave no usable answer: none, one of a server error, or one cut short or too
    large.
  - `database`: Dispatch's database refused a statement of the read, or was out of reach.
  - Any other failure says only that the read failed, as does one that a server of an earlier release
    recorded.

`github` never decides `ok` or the status: a server serves everything but these reads while GitHub fails.
Each `worker` process with a GitHub App configured keeps a copy of the record of attempts in memory (`githubreads.Copy`), reads it again each time any server records an attempt, and answers from that copy, so `github` sends the database nothing and waits on nothing.

`/healthz` never gives the words of the failure, because they can name an issue, a branch or a file
of a private project, and it needs no credential. The server that made the read logs them, in the
line `dispatch: a GitHub read failed`. Its `read` is the entry's name, its `kind` is one of the words
above, or empty for any other failure, and its `cause` is the text, at most 1,024 bytes. A longer
text is cut, and ends with `… (cut from <n> bytes)`.

A failed write of the record logs at ERROR and leaves the preceding attempt in `github`.

The delivery intake has no entry of its own.
With a GitHub App, `delivery_reconcile` checks its access and does the work of the events [the intake kept for it](/legion/dispatch/server/background-loops/#the-github-intake).
A worker with NATS and a database but no GitHub reader still stores pull request events and replays any pull request events it kept.
Without the App, the reconcile pass records no GitHub read attempt.
A failed read by a worker using the broker reader appears in the ERROR line `dispatch delivery: replay owed deliveries`.

An attempt is one pass of a loop, on the server that holds the loop's lease. It is recorded when
the pass ends, in place of the attempt before it. A pass records nothing when it sent GitHub
nothing and met no failure: for example, the sweep before NATS connects, an architecture import
with no source to read, or a delivery reconcile with no delivery settings, no pull request to read
again and no repository a project defaults to.

The architecture import reads a source only when the source's row says a read is owed. A push
of the source's branch or a Settings save that needs a new import marks it owed in the transaction
that records the event. A **Refresh** (`dispatch architecture-sync`) marks it owed before trying
to claim the read. A save can keep a successful import of an enabled source when its access check
confirms the same installation and commit on the default branch, the CI checks map is at that commit,
all projected dependencies have types, and the source has no active read, owed read or pending grant.
A push makes the source due at once, also during the wait after a read GitHub did not answer.
When a save marks a new source, a source owed no read, or a source with a read in progress, it
makes the source due 5 minutes later. A later save keeps that time, so saves within those 5
minutes share one read. A save keeps a source due at once after a push or a **Refresh** and
shortens the wait after a read GitHub did not answer to at most 5 minutes. A grant of the App's
access (an installation's creation or unsuspension, new permissions accepted on it, or
repositories added to it) leaves a separate mark on every source of that installation or account,
or only on the repositories added, for the next read already owed. A source whose last read GitHub
answered by refusing the App's access is read on that mark alone,
once that answer is 5 minutes old: a grant that restores the access is found within minutes. A
source whose access stays refused is read on such a grant, on an event that marks it, or when the
hourly mark below finds no answer for 24 hours. An end of the App's access (an installation
deleted or suspended, repositories removed from it, or a change to the repository) marks nothing
and asks GitHub nothing: it invalidates the stored authority, and the source's next read records
GitHub's refusal.
Each `worker` server also marks, as it starts and each hour, each source no answer of GitHub
reached for 24 hours, by the database's clock, and each source the release before marked by
clearing `succeeded_at`; the mark asks GitHub nothing, and every server may make it, since it
marks only a source not owed already. While the push intake's hold is live (its row in
`duty_holds`), it leaves out a source whose last read refused its notes at the tree it read (a note
that does not parse, or a note or the set over its size limit), however old that read is: the
release before reads such a source then only on a push, a save in Settings or a **Refresh**, and
this release reads it on the same events. With no live hold (no NATS client, or an intake that
stopped) no push reaches the server, and the mark reads such a source once its last answer is 24
hours old, where the release before reads it at each pass.
A **Refresh** marks and reads a source turned off in Settings too; no other mark reaches such a
source, and no server's claims below take it.
A **Refresh** on a server that runs a read of the source waits for that read, and answers with it
when that read looked the branch head up after the Refresh began. On any server, a **Refresh**
never takes the source from a read that may still ask GitHub: it writes its mark and waits until
that read ends or may ask GitHub nothing more, 2 minutes after its claim. It answers with the
answer of a read that looked the branch head up after its mark, a refusal included, with the error
code the server of that read answers (`SOURCE_ACCESS` for a missing installation, permission or
branch); with no such answer, it then
claims the source and reads the branch head again. A read still writing at that time, which its
claim allows until the claim's 5 minutes end, loses its claim to the **Refresh** and writes
nothing, and the **Refresh**'s own read writes the answer. A save in Settings during a read ends
that cover, so the Refresh then answers with the read the save owes.
Each server claims owed sources, oldest mark first, with up to four reads at once: after a mark it
wrote commits, and each minute. A source whose row another transaction holds locked is skipped
until the next claim. A claim holds the source for 5 minutes by the database's clock, and its read
ends 2 minutes after the claim. Before its first request to GitHub the read checks that the claim
is still its own and has 3 minutes or more left; its requests end by 2 minutes after the claim and
its writes, a failure's included, by the claim's end, both counted from a reading of the clock
taken before that check. Every write of the read checks that the claim is still its own and has
not ended, so a read whose claim another server took (after a server stopped or paused) or whose
claim ended writes nothing, not even a failure. A save in Settings during a read leaves the read's
claim in place, so the read writes nothing, and one read follows it 5 minutes after the save. One
read of a source runs at a time.
A read GitHub answered, with the notes stored, the notes refused or the App's access refused,
clears the owed read unless an event marked the source again after the read counted its marks, just
before it asked GitHub for the branch head. A read GitHub did not answer (a 5xx, a rate limit, a
network failure or the 2-minute deadline, anywhere in the read) records the failure and leaves the
source owed until its retry time: 15 minutes after the first such read, then 30 minutes, then each
hour. A push during such a read waits for that retry time, with no extra GitHub request; after a
push that came once the read looked up the branch head, the retry starts from the branch head. A
**Refresh** reads at once. Such a read keeps the listings and
blobs it got and the part it failed on (`read_parts`), and the next read, on any server and of any
build, asks GitHub for none of them again: a tree and a blob never change. It keeps the `.dispatch`
listing of one commit, the listing of one architecture folder and only the blobs those listings
name, so a branch that moves during an outage leaves at most one set of notes and one CI checks map
behind. Of a folder with more than 1,000 entries it keeps only the entries that the reads of every
build can use (files named `*.md`, the `architecture` folder and the CI checks map). If no push,
save in Settings, grant or **Refresh** marked the source since, and no other
server read it since, one retry asks first for the part that failed and looks up the branch head
only after that part answers. Each retry after it starts from the branch head, so a part GitHub
keeps refusing, such as a blob that is gone, cannot hide a branch that moved.
When GitHub does not answer the repository metadata request, the import can store the notes and leave the existing CI checks map in place.
After the notes import succeeds, an enabled source stays owed for a map retry in one hour.
A read that a database error stopped records no failure and no retry time on the source's row,
and does not give its claim back; it keeps the listings and blobs it got as a read GitHub did not
answer does, under its claim, so the next read asks GitHub for none of them again. The source stays
owed, and the first claim after the
claim's 5 minutes reads it, with no **Refresh**. A claim given back would let the same server claim
the source and ask GitHub again at once, so a database error that repeats would cost GitHub requests
with no bound. A **Refresh** on the server whose read the database error stopped knows that read
ended, and takes its claim at once. A **Refresh** on another server cannot know it: it waits until
2 minutes after that read's claim, within its own 2-minute call. A read that a **Refresh** claims,
at once or after such a wait, runs until 2 minutes after its own claim, even when the
**Refresh**'s call ends first, so the end of the call cuts no request of the read: a **Refresh**
that began just after the stopped read's claim can fail with its timeout while its read goes on
and writes the answer. If its call ends before it claims, it fails with the timeout, and the
first claim after the stopped read's claim ends reads the source.
So a source is read when an event marks it (a push, a save that needs a new import, a **Refresh**),
when a grant reaches it 5 minutes or more after GitHub refused the App's access to it, when the
hourly mark finds no answer of GitHub for 24 hours (and, while the push intake's hold is live, no
refusal of its notes), when GitHub failed to answer a read and its retry is due, and when the claim
ends for a read stopped by a database error.
A read of an unchanged branch head makes an installation lookup and a head lookup, mints a token
or reads the repository only when the server holds none of them cached (a token lasts an hour, and
the default branch is read again after an hour). It lists the `.dispatch` folder too when the last
read recorded a failure, or when the branch is the repository's default branch and the CI checks
map's head is not at that commit.
A sync refuses the notes when one does not parse or a note or the set is over its size limit;
while the architecture folder keeps its tree, a later sync by a server of the same version records
the same failure without reading the notes again.
The mark and the push's or grant's delivery are written in one transaction, so a delivery the
intake receives again, after an acknowledgement NATS never got or on another server, marks nothing.
GitHub's own failures to deliver a webhook are asked for again by the webhook redelivery sweep, for
up to the 72 hours GitHub keeps a delivery; a push or grant whose mark failed is handed back to NATS
up to its delivery bound.
A push, a grant or an end of access that never reaches the import leaves a source as it is for
24 hours after GitHub's last answer for it, plus the hour to the next mark, the minute to the next
claim and the read's 2 minutes, once GitHub answers; or until its next event or **Refresh**. While
the push intake's hold is live, a source whose last read refused its notes stays as it is until its
next event or **Refresh**, as on the release before; with no live hold it waits 24 hours after its
last answer, as any other source does.
A pass that the server's shutdown cut short records nothing either. The same reads made by a route
or a command record nothing, except those of `redeliver-webhooks --continuous`, which makes the
background passes.

An attempt is `failed` when it meets a failure of one of two kinds. The first kind is an answer
that the GitHub client counts on every request a pass sends, except the [CI repair](/legion/dispatch/server/ci-repair/)'s:

- GitHub gave no answer: a network error, the client's own 20-second timeout, or a body the client
  could not read or that was past its size limit.
- GitHub answered with a 408, a 5xx status or 401.
- A rate limit: a 429, a 403 that carries a limit, a GraphQL answer that reports a limit (also
  with status 200), or a limit already recorded that held the request before it was sent.

The second kind is a part of its read that a loop gives up:

- The webhook redelivery sweep: the list of the App webhook's deliveries fails, GitHub refuses a
  redelivery request, or a rate limit stops the sweep.
- The legacy CI reconcile: a project's default repository without a live App installation (looked for about once an hour, so an attempt between two looks can read `succeeded`), an unreadable head, workflow-run or commit-status read, or a rate limit that ends the pass.
- The architecture import: the sync of a source fails at a step that reads GitHub, which is its
  installation token, its branch head, its directory listing or its files. That includes the App
  not installed on the source's repository, a missing Contents permission, and a branch that
  GitHub does not have.
- The delivery reconcile: the App's permission check of the deploy repository fails; a step that
  reads GitHub fails (partial pull requests, pull request heads, the pull requests of a fork's
  parent, the close of stale pull requests, the PR-checks workflow runs, the attribution inputs of
  stored pull requests, the replay of owed deliveries, or the attribution of merged pull requests to
  deploys); or the pass
  gives up one row of such a step: a pull request head it cannot read again, a head it attributes
  without its commit messages, a partial pull request it cannot complete, or a stored pull request
  whose attribution inputs it cannot read.
  The hourly App coverage check also reports default repositories with a missing or suspended installation.
  Its warnings name missing repositories in `repositories_without_app` and defaults on suspended accounts in `defaults_unchecked`.

A database error that ends a step can count too. The architecture import's refusal of a
source's files for their size does not: a note too large, or more notes or bytes than a source may hold
(`notes.CheckSize`, `notes.CheckSet`), which the source's own error records instead. The cause is
of the first error that the attempt recorded.

These answers are not failures. The loop takes each one as data and goes on, so the attempt stays
`succeeded`:

- a delivery that GitHub no longer has (the sweep marks it expired);
- a pull request or a workflow run that GitHub says is gone, or whose repository the App is no
  longer installed on (the delivery reconcile marks it as one it cannot fetch);
- a pull request head that GitHub no longer has, or of a repository the App cannot read (the
  reconcile marks it as read);
- a directory of an architecture source that GitHub answers `404 Not Found` for at the commit
  (the import reads it as an empty model);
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
It serves counters, gauges and histograms in the Prometheus text format.
No deployment configuration in this repository scrapes it.
[Server metrics](/legion/dispatch/server/metrics/) says how to combine a series across processes and when a series has no sample.
`envoy_dispatch_outbox_publish_failures_total` counts each destination of an event publish that
was not reached, labelled `reason`. `denied` is a publish NATS refused under the server's own
grant, `refused` one NATS refuses however often it is retried,
`unanswered` a forward NATS took whose stored copy the stream did not acknowledge (which is the
whole of a forward's answer, for every holder alike), `role_service` a copy that the role service
did not take, which waits and logs at INFO (`dispatch outbox: event waits for the role service`),
`send_window` a post whose send limit passed before its request started, which logs at INFO (`dispatch outbox: event waits for its post's send window`), and `failed` any other failure.
A denied publish also logs at ERROR, naming the subject:
`dispatch outbox: publish event` for an event, and
`dispatch outbox: publish expired copy` for an expired copy.

`envoy_dispatch_outbox_publish_round_trip_seconds` is a histogram of the seconds from each acknowledged send of the outbox to its answer, by the label `destination`: `owner_topic`, `session`, `task_dependency`, `role_forward`, `role_kept` or `delivery_intent`.
The stream answers every kind but the last by storing the message, a role forward among them, whose answer is not the holder's; a `delivery_intent` is answered by the listener, or by the stream where Dispatch queues the message itself.
A one-at-a-time send counts once, and a fast batch counts twice, its first message and its commit.
Its buckets run from 1 ms to 50 ms, each at most 1.25 times the one below, and are coarser above, so the median of `owner_topic` reads the round trip to NATS.
`envoy_dispatch_outbox_windows_total` counts each run of one owner's publishes to one destination (its topics, a session or a dependent issue) the outbox handed to a JetStream fast batch, labelled `outcome`: `batch` where the batch covered the run whole, `stopped` where it stopped or went unanswered part-way with some of it sent, and `one_at_a_time` where none of it was sent.
`DISPATCH_OUTBOX_LANE_WINDOW` sets how many publishes a run holds: a whole number from 1 to 1000, default 200. While `ENVOY_MACHINE_ID` is unset, every publish goes alone, whatever this setting says.
`1` sends one publish at a time and hands nothing to a batch; a window of `2` also never batches because a batch requires at least three sends; a value outside the permitted range refuses startup.
Before you roll the image back on a stream that allows fast batches, set it to `1` on each running server that runs the `worker` role, and wait until `/healthz` reports `outbox_one_at_a_time` `true` on each, so that no fast batch goes while two builds take turns at the outbox.
A stopped run's rest goes again at once, one publish at a time.
So does every event that may have been sent before, which is each one numbered no higher than the last event the server read once it had taken the publisher hold and each one it sent and has not marked published: on a stream with more than one copy a fast batch counts as stored a message the stream has not committed yet, where a single publish answers that it is still in process and the outbox backs it off.
In a run that went unanswered on a live connection, the first event the stream did not confirm backs off with one attempt counted, and the events behind it wait for it.
Only a lost connection or a stopped pass releases a run's unconfirmed events to go again on the next scan with no attempt counted.
After a take of the publisher hold, the events up to that last one go one publish at a time, and higher-numbered events go in runs again.
`one_at_a_time` means none of the run was sent, whether a gate or a pre-send refusal stopped it.
When the stream or its server disallows fast batches, the outbox logs `dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time` at WARNING once, then `dispatch outbox: the stream takes fast batches again` once a batch goes whole.

`envoy_dispatch_outbox_role_forwards_held_total` counts a role-routed event the outbox held
rather than sent, labelled `holder_state` with the state its holder was in: `unresponsive` for a
holder that stopped answering, `undated` for one nothing dates, `unresolved` for a claim or
session read that did not answer, and `unclaimed-controller` for a controller-feed event while no live
session holds the controller role. An event's hold is a wait and not a failure - nothing was sent,
and the event is retried - so it is counted
here rather than with the failures above. An event whose every failure is such a hold logs its
back-off at INFO (`dispatch outbox: event waits for its role's holder`). An expired copy held in these states is
counted here too, and logged at INFO (`dispatch outbox: an expired copy waits for its role's
holder`). An event that reaches the dead-letter threshold logs at ERROR however it was held.

A comment's mention waits until every earlier event of its issue or document that its recipient may
take first has been published, so the recipient takes them in order. The recipient is the mentioned session,
or, for a mention of a role, that role: such a mention waits behind an earlier event the outbox
still owes the issue's topics, any session, or the role itself, and, where the listener keeps the
mention for a role no live session holds, the first session that holds the role live takes the
role's kept copies in the order they were kept. The wait ends at the mention's send limit at the
latest, and the mention then ends `failed`. The limit is 72 hours after the commit of its delivery
intent or the creation of its delivery attempt, whichever is earlier. If a process first tries to
send the mention within 24 hours of that commit, the limit is the end of those 24 hours instead,
unless the 72 hours end sooner (`model.DeliveryIntent.RetryDeadline`).
The cause of a long wait is what keeps the earlier
event unpublished: a failed publish, which logs `dispatch outbox: publish event` at ERROR at each
attempt and counts in `envoy_dispatch_outbox_publish_failures_total`, a post's send limit that passed
before its request started, which logs at INFO and counts under `send_window` (above), a wait for its
role's holder, which logs at INFO (above), a mention of the earlier comment that is still being sent,
which no log line shows, or a NATS server that refuses the outbox's inbox, while which the outbox
sends nothing and `/healthz` names the refusal in `outbox_inbox_refused`.

A server process with the role `worker` looks at its start for copies of comments that a build
without delivery intents still owes. Where it finds any, it logs one ERROR with two counts and goes
on. `fallback_copies` counts the copies of a mention that such a build held back, which are never
sent. `comment_events` counts the unpublished events of new comments that go out as ordinary copies,
so a session that already has the mention can see the comment twice. Nothing settles a held copy any
more, so each such start logs the ERROR again until this statement gives those copies up:

```sql
update comment_fallback_copies set settled_at = now() where settled_at is null;
```

Two counters count writes that met another write in Postgres, labelled `route`, the method and the pattern.
`envoy_dispatch_write_attempts_retried_total` counts each time that Dispatch ran such a write again by itself, which its caller does not see.
`envoy_dispatch_write_conflicts_total` counts the writes that Dispatch answered `503 WRITE_CONFLICT`, because the third run met another write too, or because no new run could start: an earlier step of the write was already stored, a document that the last run failed did not come back, the request's body could not be kept, the caller had left or the time for the request had ended.
A route whose second counter rises has writes that keep each other from finishing.
`envoy_dispatch_tree_lock_conflicts_total`, which has no label, counts the writes that got the same answer for another reason: the parents or dependencies that they lock changed in each of three rounds, or an issue was created that they had looked for and not found.

`envoy_dispatch_event_wake_read_failures_total` counts the reads of how far the event log has come that failed. Each process makes one every 125 ms, and it is [what wakes the process's readers of the log](/legion/dispatch/server/background-loops/#notifications-and-timers), so while this counter rises, every one of them can lag: the outbox, live pages, push messages, the merge window, the search worker, the file text extractor, the keyword fill, the suggestion outcomes, the private-projects list and the event store's projects. The first failure logs at WARN and the read that ends them at INFO.

`envoy_dispatch_search_queue_wake_read_failures_total` counts the reads of whether the search queue holds a row that failed or ran past 400 ms. Each process makes one every 500 ms, after it has read the event log, unless an event has woken the readers of that queue meanwhile. While this counter rises, look for a session that locks `search_items_queue`, or for dead rows in it that no vacuum could remove. After each failed read the process wakes the search worker and the file text extractor, which then look for themselves. It logs as the counter above does.

Two more counters count events worth watching.
`envoy_dispatch_file_replacements_unguarded_total` counts the uploads that replaced a file or a
picture without naming the version they replace, which Dispatch takes unchecked until every client
names one, the dashboard's own uploads included.
`envoy_dispatch_search_record_failures_total` counts the search records that could not be
stored; the loss changes no search's answer. The first logs the artifact's id, not the
caller: match the upload's path and the line's time with the access log, which names the caller.

Dispatch refuses an upload that replaces a document and names no version of it, and no counter counts those.
Each logs at INFO as `dispatch: refused an upload that names no version of the document it replaces`, with the document's id as `artifact`, and the caller as `caller_kind` and `caller`.

Dispatch returns `400 RESULT_INPUT` for a result request with a top-level `role` field.
Each such refusal logs `dispatch: refused a result write that named its role` with the issue or project, session or actor, and route.
To roll back the refusal, deploy the previous Dispatch build.
That build accepts the field and stores the role that the recording session holds.
The rollback needs no data migration.

`envoy_dispatch_search_degraded_total` counts each search answer that carries a `degraded` mark once.
Its labels `reason` and `cause` are the `degraded` and `degraded_cause` of the search's [record](/legion/dispatch/server/search/#search-records), and `cause` is empty where the reason has none.
A search that its caller gave up during the embedding has no answer, so it is not counted.

`dispatch_delivery_start_past_end_total` counts take-over attempts that moved a delivery durable's
start back to the stream's first retained message because the stream lost messages the durable was
handed. The labels are the durable's `name` and `moved_to="first"`. Each takeover attempt reads the
stream's bounds once. When the planned start lies past the stream's end, the takeover moves it only
after it knows the stream lost those messages: at once for a stream kept in one copy, and for a
stream kept in more copies only when a later read shows a message stored after the first answer.
Until then it changes nothing and asks again (INFRA-7368). The start can come from the saved start
of a missing durable or from an existing durable's acknowledgement floor. The ERROR log gives the
original start in `start_seq` and the new start in `created_at`. An attempt whose create fails and
is retried counts again.

`dispatch_delivery_ack_floor_age_seconds` gives the age in seconds of the first retained message
after the held durable's acknowledgement floor under its filters. The process measures the age
from the stream's stored time at each hold check. The gauge reports zero if no message waits and
resets to zero when the process releases the hold. A check that cannot read the durable or the
message, or finds it delivering to another subscription, drops the series until a check succeeds.
The durable and the message are read separately, so an acknowledgement or purge between the two
reads can move the sample to a later message.

Three series count this server's calls to GitHub, from every part of Dispatch but the
account link (`githuboauth`) and the start's probe of the broker's profiles, the calls signed with the App's own credential included.
`envoy_dispatch_github_requests_total` counts each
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

The `github_api_rate_limit_*` series show the budgets of GitHub's installations as one process saw them:

- A `window_slot` is local to its process and is used again for a later reset, so read it together with `github_api_rate_limit_reset_timestamp_seconds` and the scrape target.

- An absent `github_api_rate_limit_refusals_total` series is no zero, and a refusal before the first scrape opens it above 0.
  A check for zero refusals must therefore also read `github_api_rate_limit_last_refusal_timestamp_seconds` or the `github_quota_refusal` log lines.

- The first counted answer in each clock hour for a credential and resource logs `github_quota_seen`; a `304` does not count.
  Without that line, the hour says nothing about refusals there.

`envoy_dispatch_auth_duration_seconds` is a histogram, labelled `credential` (`cookie`, `iap`,
`header`, `personal_token`, `broker_token`, `shared_token`, `service_token` or `none`), of the time
each request and each socket upgrade spends resolving its credential and deciding what its caller
sees and what its credential covers. Reads that run side by side count once, for the time they took
together. It leaves out the handler's other work, rules on who may make one change to a record (its
assignee, a role that approves), waits on GitHub (the refresh of a linked account's token and the
authority recheck of what GitHub lets a snippet's reader see, including both calls' database
statements), reads and writes inside an agent's run, an open socket's later checks, a stream's
polls, and access conditions inside a statement that reads content, with the grants that such a
statement resolves itself.
For example, `GET /api/v1/inbox` and `GET /api/v1/asks/open` have such a statement, and so do `GET /api/v2/asks`
when it names no `source` and `POST /api/v2/me/push-subscriptions` when it enrolls a first device.
It counts a socket upgrade once its admission ends, and an event stream once it is admitted and
before it is served. It counts no request that resolves no credential and runs no access gate.
Three things that a gate does once the credential is resolved are not always counted: a read of
only whether its target exists, the decoding of the body, and a check in memory.
The buckets are `0.0025`, `0.005`, `0.01`, `0.025`, `0.05`, `0.1`, `0.25`, `0.5` and `1` second.

`envoy_dispatch_http_request_duration_seconds` is a histogram of the server's time for each
request it writes a request line for, labelled `method`, `route` and `code`: from the route taking
the request to the end of its answer's last write, or, for an answer that streams (a websocket's
upgrade, an event stream, a file download), to its first byte. `method` is a method a route is
mounted under, with `HEAD` beside `GET`, or `other` for any other method. `route` is the route
pattern the request line names, or `unmatched` or `refused`. A comparison of a question, which is a
dry run of its create, is counted under that pattern with `?dry_run=true` at its end, where
the request line has `dry_run` set to true instead. `code` is the status class, `1xx` to
`5xx` (a status of 600 or more counts as `5xx`), where a request its client closed counts as `4xx`
and one whose handler panicked as `5xx`. Those two read the request as its handler left it, so
they reach a reply; an answer that streams keeps the class it was counted under at its first byte.
Its 26 buckets run from 5 milliseconds to 60 seconds and hold each response-time limit Dispatch is
judged by (0.3, 0.5, 1, 2 and 2.5 seconds), so the count of requests at or under a limit is exact.
A series appears at the first request it counts. `/healthz`, `/livez`, `/metrics`, the web app's
pages and the files of this build's web app write no request line, so they are not timed. A request
under `/assets/` for a file that this build does not have writes one, under the route `/assets/`,
when Dispatch looks for the file among those of other builds.
A read of a script's source map writes one under the route `/assets/{chunk}.js.map`.

`envoy_dispatch_http_server_errors_total` counts the answers that this histogram holds under `5xx`, with the same `method` and `route`.
Read this counter to see which routes answer with a server error.
Each route starts at 0 when the server opens its routes, before its first error.
A monitoring system does not show the first value of a series that did not start at 0, so a series that appears only at its first event reads at least one too low.
It also misses an error that a server answers between the moment it opens its routes and the next reading of its metrics, so after a release look in the server's log for the errors of that time.

`envoy_dispatch_priorities_request_duration_seconds` times each priorities read in the same way,
labelled `api` (`v1` or `v2`), `form` (`summary` or `full`, the read that the handler chose) and
`code`. A read that fails counts under the form that it tried, and one refused before a form was
chosen is not counted.

`envoy_dispatch_db_pool_acquire_seconds` is a histogram of how long each statement or transaction waited for a Postgres connection, labelled `pool`.
A wait that grows on `requests` while `dispatch_db_pool_in_use_conns` stands at `dispatch_db_pool_max_conns` means that requests queue for the shared pool.

`envoy_dispatch_live_delivery_seconds` is a histogram of the time from an event's commit to its live delivery, labelled `path`: `socket`, a new event written to the live socket of a page that was subscribed when it was committed, or `bus`, an event that Envoy's bus took.
It compares the clock of the server that committed the event with the clock of the server that delivered it, so keep the servers' clocks in step.
A delivery counts above every bucket when the event's commit time did not arrive within 60 seconds, or before the server stopped, and `envoy_dispatch_live_delivery_unstamped_total` counts it too.
A server can count such a delivery up to two minutes after it was made, so read both counts two minutes after the last delivery that you want to judge.
A project's controller feed waits in Dispatch while no session holds the controller's role, and its delivery counts with that whole wait: after such an absence the 99th percentile of `bus` can read 60 seconds with no fault in the server.
Commit times are lost while a server's Postgres listener reconnects, so when that counter grows, the slow deliveries can have been fast.
The commands `project-owner`, `migrate`, `backfill-block-ids`, `backfill-anchor-blocks`, `restore-answered-asks` and `convert-decisions` send no commit times, so deliveries of the events that they write can raise that counter too.
`envoy_dispatch_live_delivery_untimed_total` counts the deliveries that the histogram lacks, labelled `path` and `reason`: `replay`, an event that committed before its page subscribed; `no_bus_answer`, an event whose last acknowledgement by the bus has no known time, because the bus refused its sends, an earlier attempt had made them, one of its deliveries settled with nothing sent, another was made or still to be made apart from it, as a person's Retry is, or a copy of it went through Envoy's role service, which does not say when the bus acknowledged it; or `before_commit`, a delivery that the clocks put before its commit.
No live-delivery series counts an event that a page got no frame for because its subscription ended too far behind.
During a rolling update from a version without this series, the old servers send no commit times, so read the series after the last old server has stopped.
`envoy_dispatch_live_delivery_before_start_total` counts the deliveries of events older than the server's start whose commit time did not arrive, which are timed from the event's creation.
Such an event counts as a `replay` instead when it was created before its page subscribed, so the events that a page missed during a restart do not count as slow deliveries.
`envoy_dispatch_live_delivery_commit_stamps_abandoned_total` counts the commit times that a server could not send, labelled `reason`: `backlog_full` or `shutdown`.
A scrape can miss a `shutdown` count, because the server counts it just before it exits: the log line `dispatch: stopped with commit times unsent` always reports it.
A server that exits because its database stopped answering reports nothing.

`envoy_dispatch_overload_refusals_total` counts each `EDIT_QUEUE_FULL` and each `REQUEST_BODIES_BUSY` that the web server answers, labelled `method`, `route` and `code` as the histogram above, and `error`, the refusal's code.
An answer counts once, however many of its parts were refused.
`EDIT_QUEUE_FULL` is a write that found too many others waiting for its issue, document or project, and the server sets no limit on them.
A write of an approved Going row that waited 10 seconds for other writes of its issue, document or project gets the same code from the listener of its agent, which counts nothing here: `envoy_dispatch_owner_turn_wait_seconds` has it as `expired`, and the row then tries again.
`REQUEST_BODIES_BUSY` is a write whose large body found no room beside the others, or whose body stopped arriving.
A series appears at the first refusal.

Four series show how writes wait for their turn on an issue, a document or a project, labelled `writer`: `request` for a request that has committed nothing yet, `committed` for one that has, and `server` for the server's own writes and a person's Inbox marks, which are not refused with `EDIT_QUEUE_FULL` and count in no queue's limit.
`envoy_dispatch_owner_turn_wait_seconds` is a histogram of the time from a write's start to its turn, without the time in which an edit loads its document, also labelled `outcome`: `granted`, `expired` for a wait past its limit, `full` for too many waiting, or `failed`.
No request has a limit, in time or in number, but the write of an approved Going row, so `full` stays at 0 and `expired` counts such rows alone.
`envoy_dispatch_owner_turn_held_seconds` is a histogram of the time that a write kept its turn, and `envoy_dispatch_owner_turn_longest_wait_seconds` is the longest wait since the server started.
`envoy_dispatch_owner_turn_places_in_use`, which has no label, is how many writes of this server stand at a lock that another process holds, each with a connection: at most eight, or, in a pool of two to eight connections, one less than the pool has.

Two series show how document writes leave their block index to the background pass.
`envoy_dispatch_block_index_left_total` counts each version whose write left it, labelled `write` (`edit`, `upload` or `settlement`), `reason` and `actor`, the kind of actor that wrote.
The reasons are `large_document` for a version of over 2,000 blocks, `many_changes` for one that changes or moves more blocks and links than its write indexes itself, `already_owed` for an edit of a large document whose index was owed, and `unrendered` for a text that Dispatch could not read as a document.
`envoy_dispatch_block_index_owed_seconds` is a histogram, with no label, of the time from the first version that no pass had indexed to the commit that completed the index.

Four series count the steps that the server starts by itself, such as the fan-out of a deploy, labelled `step`.
`envoy_dispatch_background_holds_passed_total` counts each step that kept its locks for longer than 5 s, and `envoy_dispatch_background_holds_ended_total` each that was stopped because it kept them for as long as it may; a stopped step stores nothing, and its loop tries again.
The first count has the step `settlement` for the settlement of a document, which has limits of its own: for one that is stopped three times in a row, the server's log names the document in an error.
`envoy_dispatch_background_holds_ended_again_total` counts the third such stop in a row for one item, such as an issue, a pull request or an event, and each one after it: that step gets nothing done, so read the server's log for its name.
The steps `deploy-fan-out` and `stored-attribution` work on a batch, so all their stops count as those of one item.
`envoy_dispatch_background_long_waits_total` counts the third time in a row that a step began again because it did not get its locks, and each time after it.

`envoy_dispatch_csp_reports_total` counts each Content-Security-Policy report that `POST /api/csp-reports` took, labelled `directive`, the directive the report names, or `other` for a name the CSP standard does not have, so that a caller, who needs no credential, adds no label of its own, and `format`, `csp-report` or `reports+json`, the form the browser sent it in.
`envoy_dispatch_csp_reports_refused_total` counts each request the route refused, labelled `reason`: `too_large` for a body over 64 KiB or of more than 100 reports, `not_a_report`, `content_type`, and `rate` past the route's limit of 10 reports a second with a burst of 100, for each server process.
A refused request writes no report line, so the two together say whether the count of reports is whole.
Both labels take a fixed set of values, though anyone who reaches the route writes them.

## GitHub rate reading

A server with `api` or `worker` and the GitHub App's private key reads the App's rate counters: at
start, every 10 minutes, and in the last minute before each counter reset of any installation.
A reading is due 45 seconds before a reset, or at once when the reading before it ended inside that last minute. Each
reading lists the App's installations, reads first the ones in a counter's last minute, and logs
one `github_rate_reading` line for each live one to stderr. An installation GitHub lists as
suspended has no line, since GitHub mints no token of it; the server logs `dispatch: skipped a
suspended GitHub App installation` once for it. The line is one JSON object, as each line that the
server logs is, so a log store such as Cloud Logging keeps its fields. A reading sends each live installation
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
  its old slug until the server restarts. The reading asks GitHub's `GET /app` only when, after
  reading the list, it still holds no App id or no slug, and a failure there fails no reading.
- `permissions`: each permission the installation grants the App, with its access, as the
  installation list named them. It is `{}` when the list named none, and it is on the line of a
  reading that failed too. A permission the list names with a value that is not text is left out.
- `before_reset`, true when the line was written in the last minute before a reset of one of this
  installation's counters, including on a regular pass. A reading that failed there is a
  `before_reset` line too, with its `error`: that minute was tried and read nothing. Once a line of
  an installation is written in a counter's last minute, that reset schedules no further reading,
  even when GitHub's next answer names the reset a second later, and even when that line failed. A
  reading that another reset or the 10-minute timer schedules inside that minute still reads the
  installation and writes another line.
- For the REST core counter and the GraphQL counter: `core_used`, `core_limit` and `core_reset`,
  and `graphql_used`, `graphql_limit` and `graphql_reset`, with each reset in RFC 3339 UTC. The
  used count is the largest that the server's answers named for the line's own exact reset, not
  necessarily the latest answer, and never a count of another reset, however near: GitHub can name
  one counter's reset a second apart across answers, and each such reset keeps its own count.
- `core_own` and `graphql_own`: the calls this server made on that counter since its last reset,
  by the part of Dispatch that made them. Those are `architecture_import` and `delivery_reconcile`
  (the import a push of a source's branch starts counts as `architecture_import` too),
  `ci_reconcile` (the legacy CI reconcile, in legacy serving only), `ci_verify` (the answers to the
  webhook listener's verify and read requests, in both serving modes), `app_coverage` (the delivery reconcile's App coverage check),
  `ci_repair` (the [CI repair](/legion/dispatch/server/ci-repair/) the delivery reconcile's pass
  runs), `parent_pull_requests` (the delivery reconcile's hourly read of the pull requests of a
  fork's parent, with the fork's token), `merge_window` (the
  merge window's reconcile and its evaluator, including the reads that confirm the conflict
  worker's token mints), `merge_group_cancel` (the cancel worker), `merge_bot` (the merge bot's reads, and in the metrics its writes too), `merge_state` (the merge-state reader: its queries of pull requests' `mergeable`, and
  for a topic record its reads of an installation's repositories), `webhook_intake` (the delivery
  intake), `results` (results reads, including check-run listings only in legacy serving),
  `proxy` (the GitHub proxy), `api` (every other route of the API) and `rate_reading` (the reading itself).
  `ci_compare` (the [comparison](/legion/dispatch/server/ci-backfill/#comparing-the-record-with-github) an operator runs) is 0 on a server.
  A call without an explicit caller is grouped under `source:<function>` when Dispatch can identify the initiating function, or `UNKNOWN` otherwise.
  `webhook_redelivery` appears only if the sweep calls GitHub with an installation's token; today
  it calls with the App's own credential alone. The merge-group cancel calls with the cancel
  App's tokens, so its calls count under the cancel App's installations, which the reading never
  prints, since it lists the primary App's installations alone; the cancel's `dispatch: merge
  group cancel request` lines carry those calls and their rate headers instead.
  Its calls with the cancel App's JWT appear in `app_jwt_own` under `merge_group_cancel`.
  The account link's calls (`githuboauth`) count in neither own count: GitHub charges none of them
  to an installation, since its `/user` read spends the person's own limit and its token requests
  and revocation the App's OAuth client's.
  The counter logs `github_call_untagged` warnings for up to 64 call paths without an explicit caller.
  Each warning names the request's method, path, installation and caller stack.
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
`error` in place of the counters: when the installation's token cannot be minted (a limit that
GitHub's refusal of the mint names is still recorded in `github_rate_limits`, under the App's
scope), the core read gets no answer or an answer without the counter, `GET /rate_limit` gets no
answer, is refused or names no GraphQL counter it can read, or a counter resets before the server
reads its own-call counts. A zero-used answer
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
`error`. Neither own count, nor `app_jwt_own`, nor a count on `/metrics` holds a call to GitHub's `GET /rate_limit` endpoint, nor an answer of
`304 Not Modified`, which GitHub does not charge. A read of a repository that is named
`rate_limit` is counted.

### Actions job-log refusal collector

Run `scripts/actions-refusal-reader/actions_refusal_collector.py watch` from a pinned Legion checkout, with `event-jobs` built from the same checkout (`bazel build //packages/envoy/cmd/event-jobs`).
The host needs Python 3, and on the supervisor's `PATH`: `tq` with access to the public event-store views, `curl` and `agent-secrets`.
The optional exception report delivery uses `gcloud` and `envoy`, also from `PATH`.

```sh
python3 -B scripts/actions-refusal-reader/actions_refusal_collector.py watch "$hour_end_utc" \
  --state-dir "$collector_state_dir" --scanner "$event_jobs" \
  --broker-profile "$collector_profile" --broker-reason "$collector_reason" \
  --paced-owner "$paced_owner" --paced-installation "$paced_installation" \
  --hourly-request-cap "$hourly_request_cap" \
  --observed-owner "$owner" \
  --recipient "$recipient" --evidence-prefix "$evidence_prefix"
```

Use the current collector's broker profile, approval reason, paced owner, installation and hourly request cap.
Pass each recognized owner name with its own `--observed-owner` flag: a line that names none of them can be classed as a fixture.
The collector refuses a blank owner name, which would match every line.
Preserve check publisher display names with `--publisher-app ID=NAME`.
Keep the current `--recipient` and `--evidence-prefix` together where the supervisor sends exception notices.
Replace only the collector process.
The Dispatch report writer is a separate process that writes each hour's `report.json` and shares the collector's ledger.
Keep it running: the collector merges its Actions section into that file, and only then sends the exception notice and clears the hour's deferred record.
Until the file exists, the collector logs that consolidation is pending.
`--state-dir` is the running collector's directory: the Dispatch report writer writes `hourly/<hour>/report.json` there, and the lock `actions-collector.lock` and the ledger `actions-log-requests.sqlite3` are there.
The collector stops when that directory lacks the lock file or the ledger.
Stop the old collector before replacing it, and keep that directory on the same filesystem through replacement and rollback.
Start `watch` at the hour after the last hour whose `actions-report.json` has `phase: final`; an earlier hour sends no request for a log that the ledger already holds.
The lock excludes a concurrent collector on that state, and an interrupted request keeps its reservation and remains unread.
To roll back, stop this collector and start the previous script's command on the same directory.

Each hour's `report.json` receives the Actions section from `actions-report.json`.
Under `actions_job_tokens.repositories`, `job_log_scans` contains each selected job's identifier, original report hour, and structured refusal records.
The original report hour lets census readers count a reused result once.
`records: null` means the scan is unavailable, and `scan_complete: false` means the records may be incomplete.
The collector refuses to start when `--scanner` names no executable.
A log read in the report's hour without a complete scan counts in `job_log_scans_unavailable`, including a scan that timed out or was killed.
It makes the hour's `observed_result` UNKNOWN, unless a refusal was observed, and makes the hour an exception.
Each structured record of a log read in the report's hour counts in `job_log_scan_refusals`, makes `observed_result` OBSERVED and makes the hour an exception, also where no line matched the refusal wording.
After a notice, the collector sends another for that hour only when its refusal lines, structured records or unavailable scans rise above the highest count already sent.
A reused log counts in its original hour only, so a log read before the replacement adds to no later hour.
The ledger keeps that result, so the collector does not download the log again.
A complete scan describes the downloaded log after the collector blanks the fixture lines its classifier excludes, and does not establish coverage for an entire repository hour.
Jobs outside the two intake sources use their producer's in-job records.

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
and reading-only historical inputs remain `UNKNOWN`.

## GitHub API use

Each server connected to NATS publishes its GitHub API use on Envoy's notification stream every minute, at each
whole minute: one `github_rate` message for each scope of its set, also in a minute with no call.
The set is each live installation the rate reading last listed (none until its first list; a list
GitHub refuses keeps the installations listed before it), any that a repository-scoped mint or a
broker write grant of this process used within 7 days, the App (its numeric id, `DISPATCH_APP_ID`;
a server without it publishes no App message), the merge-group cancel's App
where the cancel runs, and the server's none scope, which holds the calls under no installation and
no App. The last message of an installation that leaves the set carries `leaving` true. The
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
(one for each reset of core and of GraphQL that the server's answers named, with its limit,
remaining, reset and the largest used count those answers gave for that reset), the calls since
the scope's last message by caller kind, rate resource and status class (`2xx`, `304`, `3xx`,
`4xx`, `5xx`, `error` for a call GitHub did not answer, or `refused` for a call the server refused
before sending because a hold of its own was in force, under the resource it would have spent),
every caller kind of the server listed with no calls where it made none, and the holds the server
set or extended since then with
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
numbers as gaps, which a reader reads as minutes not collected. It logs one WARNING when it starts
dropping (`github rate message buffer full; dropped messages leave gaps in their seq`), and one
WARNING with the count once the buffer is empty again or the server stops (`github rate messages
dropped from a full buffer; each is a gap in its seq`).
On a normal stop the server keeps publishing until it has stopped serving: the HTTP drain and the
intakes' stop come first, so the GitHub calls they make are in its last messages. It then waits up
to five seconds for the durable, and no later than its exit deadline, 25 seconds after the signal,
and publishes the buffered messages and a final `leaving` message for each live scope, sending
again once a second what the stream does not take. If the durable is still not ready at that bound,
it logs how many buffered and `leaving` messages it did not send and exits without publishing; a
message the stream still has not taken at that bound is counted in one WARNING (`github rate shutdown
could not deliver all messages`).
The server logs one WARNING when it starts waiting (`github rate messages buffered until their reader
reads them`) and one INFO when it publishes (`github rate messages published: their reader reads them`).
It logs one WARNING when its
messages start failing (`github rate messages not published; they stay buffered and are sent
again`), as each does while the hub's `ENVOY_NOTIFICATIONS` does not carry
`notifications.envoy.github_rate.>`, and
one INFO when they are taken again (`github rate messages published again`). Calls counted under a
scope outside the set, or an App counted under its client ID where `DISPATCH_APP_ID` is unset, are
in no message: each pass lets them go, and the server names each such scope once at WARNING (`github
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
instead: a closed issue's document, and also a page on an open issue whose document schema the running servers do not admit, such as a tab left open across an upgrade. A proxy whose idle timeout
is longer than about 20 seconds therefore closes neither while these messages come on time.

`DISPATCH_TRUSTED_PROXY_RANGES` lists the proxies whose `X-Forwarded-For` Dispatch trusts: comma-separated CIDR ranges, each written as its network, such as `10.129.0.0/23`.
It is empty by default, so Dispatch trusts no proxy, and a range of length 0, such as `0.0.0.0/0`, refuses the start.
So does an IPv4-mapped IPv6 range, such as `::ffff:10.129.0.0/119`, which no peer is ever inside, since Dispatch reads each peer's address as the IPv4 address it holds: write it as an IPv4 range.
Do not list a range that covers a peer that is no proxy: that peer could then choose the address that Dispatch logs and limits.
The setting decides the caller address of each request, which the access log names in `address` and the broker token check's per-address limit counts.
From a listed proxy, the caller address is the entry second from the right of the one `X-Forwarded-For` line: the client address that a proxy such as Google's internal Application Load Balancer appends before the address of its forwarding rule.
From a listed proxy, an IPv6 client's caller address is the /64 that holds its address, since one host or one site holds a whole /64.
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

Dispatch runs as more than one server against one database, so a new version rolls out without taking Dispatch away from everyone.
Run the new image's `migrate` step while the old version serves, then start the new version with `DISPATCH_MIGRATE_STEP=on`.
With the step off, the new version does the release work at boot.
Wait for `/readyz` to return `200` on the new processes before sending them traffic or stopping the old version.
Four things have to be true first; Dispatch checks the first for you.

- **Give every server the same `DISPATCH_SIGNING_KEY`.** A sign-in made on one server is checked by
  whichever server answers next, so each server must accept the key the others sign with. Left
  unset, each server makes a key of its own in its own data directory. Each server records the
  servers that are running in the database, with a fingerprint of each key that reveals nothing of
  it, and a server refuses to start beside a running server when either lacks the key the other signs with: it logs why,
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

- **Connect every server to the same NATS, and set `DISPATCH_NATS_DISABLED=1` on none of them.**
  The servers tell each other about open documents over NATS.
  A server with that setting takes every other server for gone, so it must be the only one on its database: stop it before you start its replacement.

- **Give every server the same embedder settings.** Each stored vector records the embedder that
  made it, and the servers work for one embedder at a time. It stays the active one for as long as
  any live server carries it, one without the `worker` role included. A `worker` with other settings
  drops no vector and embeds nothing, so after a change of the settings the embedding queue can wait
  until the last server with the old settings stops. Then the new embedder becomes active and, once it has
  answered, drops the vectors of the old one and embeds their texts again. For the same reason, a new model on Azure goes
  under a new deployment name: the name, not the model, tells the vectors apart.
- **Every migration but those that [Migrations](#migrations) calls out leaves the version before it able to read and write the database**
  ([Migrations](#migrations)), because a rolling update runs both versions against the one
  database while it lasts. The exceptions are the three stop-the-world migrations that the
  Migrations section names.

Leased timer loops, including the [HNSW freeze](#hnsw-heap-freezing), the legacy CI reconcile and the delivery resume, record each pass in `duty_passes` under a named session-level advisory lease.
Each loop runs once per period across the servers.
A server whose roles run the legacy CI reconcile also reserves the CI verify loop's own lease, and it uses that lease in both serving modes.
Each server reserves a connection by name at boot for each lease caller of its roles, a caller of a loop its configuration leaves idle included, and Dispatch refuses to serve unless the reservations match the callers its roles declare.
The [lease pool](/legion/dispatch/reference/limits/) holds those connections, and [Roles](#roles) says which callers there are.

A second server also costs connections: each server opens its own, under Postgres's one limit.
Each server opens connections up to the [pool limits](/legion/dispatch/reference/limits/) for requests,
for the work it runs once across the servers (the one-shot boot repairs share one connection), the intakes' holds, and the keyword fill, search upkeep and embedding queue holds,
for saving what people type in documents, for loading documents, for checking documents, for compacting documents,
for the background fill of display trees, for the health check, for publishing notifications, for delivering messages, for the slots of its reads from GitHub's GraphQL API,
for reading where the event log is safe to stream from (the event horizon) and how far it has come (the event wakes), for building indexes in the background,
and for its entry in the list of running servers,
which it renews at the [registry heartbeat interval](/legion/dispatch/reference/limits/).
It also holds [listener connections](/legion/dispatch/reference/limits/) open while it runs.
The [connections that wait on Postgres notifications](/legion/dispatch/reference/limits/) are for publishing notifications,
and one that the server shares for everything else, including the waking of background work when its rows change and awareness during a room bus outage.
While its NATS connection for open documents is down, or while it answers another server's marked outage, a server sends cursors and presence through Postgres, one message at a time through its shared pool.
Each server, whatever its roles, also holds a NATS connection for open documents, beside its main one.
A server opens only the pools and listeners of its roles, at the sizes its pool-size settings give; [Roles](#roles), below, gives each role set's connections at the default sizes.
The [connection budgets for one server and for two servers](/legion/dispatch/reference/limits/) show why two servers at their ceiling exceed the default Postgres limit of 100.
Check the database's connection limit before you start the second server: a limit sized for one server, with whatever else uses that database counted in, is the thing that runs
out.

A server process that runs `all` at the default pool sizes has a ceiling of `ConnectionsPerProcess` connections, which include its `LeasePoolSize` lease connections, its `IndexBuildConnections` connections for the background index builds and its `HNSWFreezeConnections` direct work connections for the HNSW freeze; the [operating limits](/legion/dispatch/reference/limits/) page gives each value.
The HNSW freeze runs in `worker`, and uses one lease reservation and those direct work connections.
Those direct connections and the background index builds' pool remain unscaled even in a budgeted test process, and the lease pool's test minimum is four.
Count serving, surge and terminating Dispatch processes together when sizing a roll, and with `DISPATCH_MIGRATE_STEP=on` the `envoy-dispatch migrate` processes beside them.
Five kinds of connection are outside `ConnectionsPerProcess` ([Connection budget](/legion/dispatch/server/database-limits/#connection-budget)).
Three of them can last for minutes or hours: five connections at most across the deployment at the default `DISPATCH_MEANING_GRAPH_BUILD_CPUS`, and one more for each migration run.
While a process migrates a pending version, the migration runner's lock watch dials one of them beside the migration's own connection; one process migrates at a time.
A concurrent index build that a stopping process leaves running keeps its backend past the process: at most one for each of the search and owed index builds, and two for each CPU of `DISPATCH_MEANING_GRAPH_BUILD_CPUS` (1 by default) for the meaning graphs.
Each concurrent migration run also holds a dedicated session through its retry pauses, with a 60-second idle timeout renewed every 20 seconds, so another `bm25` build does not start between its attempts.
Count one such session for each migrate Job that can overlap, or, with the migrate step off, each new pod that can migrate during a roll.
For `N` such runs, a PostgreSQL instance permits as many Dispatch processes at this ceiling as `ConnectionsPerProcess` fits whole into `max_connections` less `superuser_reserved_connections`, those five and `N`: `floor((max_connections - superuser_reserved_connections - 5 - N) / ConnectionsPerProcess)`.

What a reader sees while two servers are serving:

- Nothing they write is lost, whichever server takes it. Every edit of a document is appended
  under that document's lock, edits made at the same time merge rather than overwrite, and the
  stored history holds all of them.
- Notifications are published by one worker at a time, so a second worker does not reorder an issue's notifications.
  When the publisher stops, is killed or loses its connection to NATS, another worker takes over within ten seconds; the health check's `outbox_publisher` says which worker publishes.

- Two people on one document see each other's typing, cursors and presence, whichever server each one is on.
  The servers tell each other over NATS.
  While a server has no NATS connection, cursors and presence cross through Postgres, and each server reads the others' edits from the stored text, within 15 seconds.
  A read never returns text older than what is stored.

- When another server owns the document, an agent's edit is also checked against what people on that server have typed and it has not stored yet.
  The check asks over NATS and waits at most half a second; without an answer it covers the stored text alone.

- While NATS is down, saving goes on.
  A rebuild of a document that another server owns is refused, and a document whose server was killed is not compacted until NATS is back.

- A document session stays open while the other servers write. The server closes it, and its
  browsers reconnect, in cases such as these:
  - The document's stored history is replaced, for example by a rebuild.
  - Its issue closes or reopens. The editors on every server reconnect read-only or editable to
    match.
  - The session fails on its server, which then reloads it.
  - Its server shuts down while an editor is connected.
  - The running servers no longer admit the page's document schema, for a session that can edit.
    Each server checks this every [registry live window](/legion/dispatch/reference/limits/) and
    closes such a socket with code 4412; the reconnect is read-only unless a server that admits
    the page serves it.
  - The running servers admit the page's document schema again, for a session that only the schema
    held read-only.
    The same check closes its socket with the same code, and the reconnect can edit.
  - Its document is retired or deleted. A reconnect is refused.
- A server keeps an edit that it took before an issue's close was saved, or up to 2 seconds after
  that, even when the edit reaches the database after the close. An edit typed while the close is
  still being saved is kept too, however long the close takes. The server refuses an edit that it
  took later than that, and the session reconnects read-only.
- When a server's listener connection to the database drops, the server reconnects. Its first
  wait is 1 second, plus up to half again. Each next wait doubles, up to 30 seconds plus up to half
  again, so one wait can last 45 seconds.
  Edits and cursors that cross over NATS keep arriving in that time.
  The editors open on that server do not receive the cursors of a server that has lost NATS until the connection is back.
  Nothing anyone writes is lost
  unless Dispatch refuses it, as for a document whose issue closed more than 2 seconds before (above) or whose
  project the writer can no longer reach.

- A page of either version keeps loading.
  With `DISPATCH_MIGRATE_STEP=on`, `envoy-dispatch migrate` stores the new version's dashboard files in the database, and the server waits for them before taking traffic.
  With the step off, each server stores its version's files at startup and does not start if it cannot store them.
  A database that refuses the write, or a file over 8 MiB, fails `migrate` or that start, and the earlier version keeps serving.
  Storing a version already stored writes no file again.
  Publication includes the `.br` and `.gz` copies and each chunk's source map.
  Dispatch never serves source maps from the dist: `/source-maps` and every path below it answer `404`.
  A signed-in caller reads the map of the script `/assets/<chunk>.js` at `/assets/<chunk>.js.map`, with a browser's sign-in or a bearer token, whichever stored version the script is from.
  A person gives that address to the browser's developer tools as the script's source map.
  A caller that is not signed in gets `401` there, while the script itself needs no sign-in.
  A name that no stored version has a map for answers `404 SOURCE_MAP_NOT_FOUND`.
  A server reads at most 4 maps at once: a read that cannot start within 3 seconds, or whose read of the database does not end within 3 seconds, answers `503 SOURCE_MAPS_BUSY` with `Retry-After: 1`.
  The answer carries `Cache-Control: private, no-cache`, and the scripts beside it `public`.
  So a cache in front of Dispatch must keep to that header: a rule that stores everything below `/assets/` would give the maps to callers that are not signed in.
  After storing them, Dispatch deletes the files no version still needs: it keeps every version a running server serves and the 20 versions most recently stored or started.
  A failed deletion fails `migrate`; a start with the step off logs it and goes on.
  A server registers only once its version's files are all stored. When an older server's deletion removes them first, the server waits for them to be stored again, and, with the step on, `/readyz` names `assets` meanwhile.
  Registration checks the build row and its asset links under the registry lock.
  If an older build's prune removes the row before registration updates its serving-start time,
  registration rolls back and waits for publication again.
  Asset pruning takes the asset lock and then the registry lock before reading live builds.
  Publication records no serving commit; the process registry records that commit, and the
  build's first serving registration starts its page-retirement clock.
  Each server serves both versions' files under `/assets`, so a page one server sent finds them whichever server answers next.
  A version older than the first that stores files stores nothing, so a roll away from one of those versions can still leave a page asking for files no server has.

- A document that a server of the earlier version removes or makes again during the rollout can
  leave this version's record of it out of step: `envoy-dispatch census --store` then names it
  `orphaned` or `gone`. An `orphaned` line says `no in-band cure, unless an older build's removal made it during a two-build roll: this build's object pass then states that node gone`.
- Once the rollout is done, run `envoy-dispatch backfill-graph-store`. It gives each run of the
  command bar recorded before this version its interaction node, and it clears each `gone` line.
- A comment that a server of the earlier version writes during the rollout, and a document block
  it indexes then, can keep a record that names no project: `envoy-dispatch census --store` then
  names it `unscoped`. Once every server runs this version, run
  `envoy-dispatch backfill-graph-store` again, which gives it its project.
- During the rollout, a server of the earlier version can still let a personal token that lists
  projects make a writing token that lists none, or give more scopes to a token that lists none.
  This version refuses both, but it accepts a token that was made or changed that way. Once every
  server runs this version, look at each administrator's (`DISPATCH_ADMINS`) tokens that list no
  project, and revoke each one that its owner does not know:
  `select id, name, scopes, created_at from agent_tokens where owner = '<administrator>' and projects = '{}' and revoked_at is null and expires_at > now()`.
- The dashboard's build check offers **A new version is available** only once every server runs
  one version, so while two versions are serving it tells nobody to reload. A page that receives
  an event it cannot read offers the same notice at once, even during the rollout; a Reload then
  can load the earlier version again, which offers it again at the next such event, and nothing
  is lost. A page that fails to load one of its files reloads itself, at most three times in five
  minutes.
- Older tagged dashboard builds can pass while two builds serve and for ten minutes after the fleet settles on one build.
  The ten minutes start at the later of the remaining build's first serving registration and the last registry evidence that another build served.
  Publishing assets does not restart that clock.
  An attempt to open a live connection from a retired page closes with code `4002`.
  An unmarked `POST /api/v1/issues/{key}/messages` or a `POST /api/v2/issues/{key}/search-intake` from a retired tagged build receives `410 BUILD_RETIRED` before Dispatch claims an idempotency key.
  When Dispatch cannot verify the serving build for a request subject to retirement, it returns a retryable `503 DATABASE_UNAVAILABLE`.
  The build check and the live socket can offer **Reload** while an older page can still send directly to an agent or broadcast from Inbox Compose.
  If **Send this to the agent** in Search reads a retirement refusal from another API, reload to recover the exact draft and press **Send** again.
  If storage keeps the full request but refuses every write that records the refusal, the current dashboard can try that person's request once after reload with the original key and bytes. An older compatible dashboard keeps it for **Retry**.
  A reload before Search reads the refusal can also resume the saved deliberate request once in the current dashboard.
  A failed save keeps the leave warning. A request the dashboard cannot replay stays in Pending Changes until **Retry**.
  A page in a background tab can reload itself within the budget of three reloads in five minutes when it has no change still being sent, open dialog, or unsaved text.
- On `POST /api/v1/issues/{key}/messages`, an explicitly marked issue composer Send goes through normal authorization and idempotency checks after retirement.
  Requests without one usable `Dispatch-Web-Build` also go through normal admission, including browser builds that predate the header and command-line requests.
  If a tagged legacy Threads tab reloads before it reads the refusal, the saved Send can resume with the original recipient.
  If the tab reads the refusal first, reload restores its text. Choose the recipient again and press **Send** once.
  If a rollout interrupts an epic merge while it records the reason, reload and choose **Finish** in the interrupted table action.
- Signing in works whichever server each step reaches, and a sign-in made on one server is good on
  the other.

Dispatch announces a new version on NATS (`server.started`) once every running server serves it,
not as each one starts: a rollout announces once its last old server has stopped, restarting
servers on the version already announced announces nothing, and rolling back announces the
earlier version again.

### Retiring Search's automatic issue messages

The Search offer can assign its configured session only while the controller claim authority is available. The issue write checks the configured session and its controller claim under the same transaction locks. A controller claim or a pending change for that session returns HTTP 409, and the offer sends no intake message.

1. Match each API backend's image digest to the verified release, switch every served address and proxy, and wait for the earlier API's connections to drain and the ten-minute build grace to expire. Send a superseded tab's automatic Search POST to `/api/v1/issues/{key}/messages` through each backend. Record its idempotency key and build header. Require HTTP `410 BUILD_RETIRED`, zero rows for the key in `request_keys`, and zero matching messages in the receiving session's inbox. Reload the stale tab while its refusal is held and check that it sends no automatic message after reload. Stop the cutover if a backend digest, response, key, or receipt differs.
2. After the last pre-fix API can no longer accept or finish writes, open `psql "$DATABASE_URL" -X -v ON_ERROR_STOP=1` with the read-only database identity. Read the pending population and possible legacy Search sends in one snapshot.

   ```sql
   BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
   SET LOCAL statement_timeout = '10s';
   SELECT transaction_timestamp() AS sampled_at,
          row_security_active('public.delivery_intents') AS intents_filtered,
          row_security_active('public.messages') AS messages_filtered,
          row_security_active('public.message_deliveries') AS deliveries_filtered;

   SELECT count(*) AS all_intents,
          count(*) FILTER (WHERE state = 'pending') AS pending_intents
   FROM public.delivery_intents;

   SELECT count(*) AS possible_legacy_search_rows, min(i.created_at) AS oldest_candidate_at
   FROM public.delivery_intents AS i
   JOIN public.messages AS m ON m.id = i.post_id
   JOIN public.message_deliveries AS d ON d.message_id = i.post_id AND d.attempt = i.attempt
   WHERE i.state = 'pending'
     AND d.state = 'pending'
     AND i.post_kind = 'message'
     AND i.reason = 'direct'
     AND i.delivery = 'aside'
     AND i.attempt = 1
     AND i.target LIKE 'session:%'
     AND m.issue_key IS NOT NULL
     AND m.broadcast_id IS NULL
     AND m.deleted_at IS NULL
     AND m.author->>'kind' = 'user'
     AND m.author->>'act' IS NULL;
   ROLLBACK;
   ```

   Run the database count from a read-only repeatable-read transaction after every earlier API backend has stopped and its in-flight writes have finished, with the worker outbox held.
   Record the total number of pending intents and verify that the role can read all three tables without row-level restrictions.
   The stored rows cannot distinguish an automatic Search message from a deliberate Send.
   In the same hold, after old listener handovers and in-flight publishes are fenced, run `envoy-listener inventory-historical-controller-mail` with the full session-serving listener grant.
   Retain its non-consuming receipt for the current controller's mailbox, previous holders' unread mail, and the stored role copies it enumerates.
   Require a successful inventory and zero ambiguous copies as well as zero possible legacy database rows before admitting the listener or releasing the worker outbox.
   Keep both releases held if either count is positive or unreadable. Send positive counts with their receipts for the release decision.
   After release, use the issue composer's **Send** and require one matching model turn in the receiving session.
   Use `nats consumer info ENVOY_NOTIFICATIONS "$consumer" --json` to check that each affected controller consumer reaches the final sequence in the drain receipts.
3. Keep an API that contains the retirement gate serving during a rollback. Before switching production traffic, qualify the browser pair on an issue with a live agent. Require one 410 and zero automatic inbox receipts from a superseded tab. Require a matching model turn in the named receiving session for each deliberate Send. For a definitive Search refusal, check that a separate draft or compact label reopens with the original text in Search and waits for **Send**. A full saved request must show its original label in Pending Changes and wait for **Retry** with the original key and request bytes. If a check fails, keep the verified API and dashboard serving while you test another pair. Before starting the rolled-back workers, repeat the serving digest and both drain checks. Record the browser build, signed-in identity, issue, receiving session, HTTP results, broker receipts, and matching model turns.

   An older dashboard can drop the press time when it saves a compact Search refusal again. If the clock moved backward before that Send, Search can show an earlier draft first when you return to the current dashboard. Pending Changes still holds the exact newer text.

   In the rollback test, check that a saved Stop produces zero automatic POSTs in both dashboards.
   For a Search request saved before the refusal writes fail, check that the current dashboard can send the exact request once after reload and offers manual Retry after that.
   Check that the compatible rollback dashboard waits for **Retry** immediately and uses the original key and bytes when pressed.

### Roles

`DISPATCH_ROLES` splits a server's work among processes of one build: `api`, `rooms`, `worker`, or a comma-separated list of distinct roles, such as `api,rooms`.
An unset or empty value, or `all` on its own, selects all three, so a deployment that sets nothing runs every role in every process.
Names are case-sensitive, and whitespace is not ignored.
Dispatch refuses to start with any other word, naming it, with a pool size below that pool's floor, or with a size for a pool its roles do not open; `config check` and `migrate` refuse the same settings, naming each.
`DISPATCH_POOL_SIZE_LEASES=0` is accepted for every set of roles without `worker`.
On `envoy-infra`'s `gcp:Dispatch`, the input `roles` renders one Deployment for each entry, with its roles and pool sizes.

| Role | HTTP routes |
| --- | --- |
| `api` | The dashboard and its files, `/auth/`, the GitHub proxy, `/api/v1`, `/api/v2` and `GET /ws/live`. |
| `rooms` | `GET /ws/doc/{room}`. |
| `worker` | No application routes. |

Every role serves `GET /healthz`, `GET /livez` and `GET /metrics`.
Send document socket requests to processes that include `rooms`, and every other application request to processes that include `api`.
Both search fills, the keyword fill and the BM25 counts fill, run only in processes whose roles include `worker`: `DISPATCH_SEARCH_FILL`, `DISPATCH_TEXT_FILL_PAUSE_BACKENDS` and `DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND` act only there, and only their logs hold the lines of a pause.
[Moving the search fills to `worker`](#moving-the-search-fills-to-worker) says what to do for a deploy or a rollback that crosses the release which moved them there.
The `search counts` job runs the search word counts' walk and the BM25 counts fill, on one lease caller, each under a lease of its own: `search-word-counts-fill` and `search-items-fill`.
The keyword fill and the BM25 counts fill pause while at least `DISPATCH_TEXT_FILL_PAUSE_BACKENDS` other clients of the whole database are in a transaction, or while that number cannot be read.
Where their logs show a pause most of the time and no failed read of that number, the setting is too low for the ordinary load of your database: its description says how to choose the number.
A running build of the meaning graphs, a running step of the search index compaction and a running write-out of a keyword index do not count.
The walk does not pause, and it goes first: while the fill works or pauses, the job looks about once a minute for a project whose counts are owed, and where it finds one the fill stops until the walk is done.
The job table in `packages/envoy/cmd/dispatch/roles.go` says which roles start each job, and configuration can still leave a job idle: a merge window job with no repository named, or a GitHub job with no App key.
At boot, `dispatch: roles` logs the selected roles, the setting of each configurable pool (its `DISPATCH_POOL_SIZE_*` value, or its default), the two parts of the shared pool (`shared_requests` and `shared_system`), the total `connections`, the declared `lease_callers` and the `process` ID; in a process whose roles include `worker`, the shared setting it logs includes the background index builds' six, so a setting of 16 there is a shared pool of 10.
Once the registry admits the process, `dispatch: jobs` lists the jobs that started, without those its configuration leaves idle.
The legacy CI reconcile counts as started in a process that watches the CI serving mode, also while the event-fed CI record serves and only the CI verify runs.

The recipients' catch-up runs in `api`, once before the process serves and then on its tick, because the agents' answers view alone needs the rows it writes, and `api` serves that view, also while no `worker` of the same build runs.

A process counts each pool and listener once if any of its roles opens it.
The floor is the smallest size Dispatch accepts; a dash means the size is fixed.
A server divides its shared pool into a request pool and a system pool.
The request pool runs callers' statements: what an open page shows in its events and in its live views of Legion, to every full member while a project is private, and to a limited member at any time; a project's labels; an agent's stream history; the list of past searches; and the search coverage report, which reads its counts there as the tables' owner.
It has four connections in a process whose roles include `api` or `rooms`, fewer in a shared pool of less than seven, and two in any other process.
The system pool has the rest, at least three, and runs every other statement, those of the searches too.
Once row security is on or a person is limited, the statements of the request pool run in the database role of requests, which the row policies hold.
In a process whose roles include `worker`, the background index builds have a pool of six connections of their own: the owed and search index builds take their sessions and lock watches from it, and the meaning graph pass takes its one session from it, while the graph builds that the pass starts run on the system pool and leave two of its connections to all other callers.
`DISPATCH_POOL_SIZE_SHARED` counts those six, whether it is set or left at its default: the shared pool is the size less six, so the two pools together hold the size the shared pool alone holds in any other process, and the size's floor there is 11: 5 for the shared pool and those six.
A process whose roles leave out `worker`, such as `envoy-dispatch migrate` run with `DISPATCH_ROLES=api`, builds the search indexes on the shared pool.

A server opens no request pool where the database role `dispatch_app` or `dispatch_open` is missing, may not be taken by the server's login, or can pass the row policies.
While row security is off and nobody is limited, it logs `dispatch: requests run as the tables' owner until this server starts again` with what to repair, and serves.
Repair what the line names, and restart the server.
While row security is on or a person is limited, the server refuses to start instead.

| Pool or listener | Roles | Default connections | Floor | Setting | PostgreSQL `application_name` before prefixing |
| --- | --- | ---: | ---: | --- | --- |
| Shared, the request pool and the system pool together | Every role | 48, or 42 with `worker`, beside the background index builds' 6 | 5, or 11 with `worker` | `DISPATCH_POOL_SIZE_SHARED` | The configured name, if any |
| Health | Every role | 1 | — | — | `dispatch-health` |
| Health retirement | Every role | 1 | — | — | The `dispatch-health` backend of a failed health connection, still closing beside its replacement |
| Registry | Every role | 1 | — | — | `dispatch-registry` |
| Event horizon | `api`, `worker` | 2 | 1 | `DISPATCH_POOL_SIZE_EVENT_HORIZON` | `dispatch-horizon` |
| Event wakes | Every role | 1 | — | — | `dispatch-event-wakes` |
| Rooms | Every role | 4 | 1 | `DISPATCH_POOL_SIZE_ROOMS` | `dispatch-rooms` |
| Room appends | Every role | 8 | 1 | `DISPATCH_POOL_SIZE_ROOM_APPENDS` | `dispatch-room-appends` |
| Compaction | Every role | 2 | 1 | `DISPATCH_POOL_SIZE_COMPACTION` | `dispatch-compaction` |
| Lease | `worker` | Declared callers | Declared callers | `DISPATCH_POOL_SIZE_LEASES` | `dispatch-leases` |
| Outbox | `worker` | 2 | 2 | `DISPATCH_POOL_SIZE_OUTBOX` | `dispatch-outbox` |
| Delivery relay | `worker` | 4 | — | — | `dispatch-relay` |
| Display tree fill | `worker` | 2 | 1 | `DISPATCH_POOL_SIZE_TEXT_TREES` | `dispatch-text-trees` |
| GitHub bulk GraphQL | `worker` | 4 | — | — | `dispatch-github-graphql-bulk` |
| GitHub targeted GraphQL | `api`, `worker` | 4 | — | — | `dispatch-github-graphql-targeted` |
| Document checks | Every role | 3 | — | — | `dispatch-document-checks` |
| HNSW freeze work connection | `worker` | 1 | — | — | `dispatch-hnsw-freeze`, with no prefix |
| Background index builds | `worker` | 6 | — | — | `dispatch-background-builds`; each index build's session sets `dispatch-index-build`, or `dispatch-search-bm25-build` for a `bm25` build, with no prefix |
| Shared listener hub | Every role | 1 | — | — | `dispatch-listener <process id>`, with no prefix |
| Outbox listener | `worker` | 1 | — | — | `dispatch-outbox-listen` |

Both parts of the shared pool start with the `application_name` that `DATABASE_URL` gives.
Each other pool, and the outbox and test hooks listeners, put that name, if any, before their own, joined by `/`: `application_name=X` gives `X/dispatch-rooms`, and no name gives `dispatch-rooms`.
The shared listener hub always uses `dispatch-listener <process id>`, and the HNSW freeze `dispatch-hnsw-freeze`, with no prefix.

Each of these names then ends with a space and the `process` ID that `dispatch: roles` logs, so `right(application_name, 36)` in `pg_stat_activity` names the process of a session.
A shared pool with no configured name shows the ID alone.
PostgreSQL keeps 63 bytes of a name, so only the last 26 bytes before the space remain: `X/dispatch-github-graphql-targeted` shows as `ch-github-graphql-targeted <process id>`.
Five kinds of maintenance work show a name of their own without the ID while they run, because other processes compare it:

- a step of the search index compaction: `dispatch-search-index-compaction`

- the write-out of a keyword index: `dispatch-search-index-write-out`

- a session that builds indexes: `dispatch-index-build`, or `dispatch-search-bm25-build` for a `bm25` build

- the HNSW freeze's session during each `VACUUM`: `dispatch-index-build`, so that a migration run cancels it

- a reading transaction of the meaning vector prewarm pass: `dispatch-maintenance:meaning-vector-pass`

When a `worker` process takes the events outbox from a process whose hold lapsed, because that process froze, died or could not renew it, it first finds that process's sessions in its own database and under its own login.
It ends only the sessions that wait for their client inside a transaction begun before the lapse.
Work in progress, such as an index build or a VACUUM, goes on.
Because a freed lock can pass to another transaction of the replaced process, the new publisher looks again while one of them is still at work, until about half a second brings no further ending, and for at most 2 seconds in all.
A process that lost its hold without freezing can lose such a transaction too, and that operation fails.
The new publisher logs `dispatch outbox: ended the replaced holder's database sessions` with the number that it ended (`sessions`) and the number of that process's transactions still at work (`at_work`).
When it could not finish within 2 seconds, it logs a warning instead, and publishes all the same.
A statement still at work at the last look can keep its locks until it ends, and [the idle limits](/legion/dispatch/server/idle-transactions/) then apply to its transaction.

| Role set | Connections at the default sizes | Lease callers |
| --- | ---: | ---: |
| `api` or `api,rooms` | 76 | 0 |
| `rooms` | 70 | 0 |
| `worker` or `rooms,worker` | 141 | 51 |
| `api,worker` or `all` | 141 | 51 |

All 51 lease callers run in `worker`.
They include the key fill, the anchor artifact spelling fill, the keyword fill and its hold renewal, one for the search word counts' walk and the BM25 counts fill after it, one for the search coverage report, and one for the object pass.
The merge window reconcile, its GitHub readiness repair, its GitHub readiness sweep and the merge window's evaluator each have a caller.
The CI intake's three holds and renewals use six callers.
The two take-over intakes use four for their holds and renewals, and the standalone CI record watch uses two for its hold and renewal when the delivery intake has no GitHub reader.
The push sender, the embedding queue and the search upkeep each use two for their hold and renewal.

## HNSW heap freezing

Dispatch freezes HNSW-indexed heaps before wraparound autovacuum is due, with index cleanup disabled except on the partitions of `meaning_vectors`.
The HNSW freeze (`packages/envoy/internal/dispatch/hnswfreeze`) runs independently of NATS and the embedder.

Its fixed hourly ticker starts at boot in a process with `worker`, under the normal `hnsw-freeze` duty lease.
Each pass rediscovers every distinct heap with an HNSW index from `pg_index`, the index's `pg_class` row and `pg_am`, in every schema: each table, partition or materialized view, never a partitioned parent or a temporary table.
A partitioned parent holds no rows and has no frozen transaction ID of its own, and VACUUM skips another session's temporary table.
It freezes only heaps with a transaction-ID age strictly greater than `autovacuum_freeze_max_age - 50000000`.
It runs `VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE)` outside an explicit transaction, except on the partitions of `meaning_vectors`, which it freezes together with their indexes (below).
The login must own the table or have `MAINTAIN` on it.

The direct per-pass connection comes from a copy of the store's connection configuration, names itself `dispatch-hnsw-freeze <process id>` and holds no shared request connection.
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

Each qualifying heap that is no partition of `meaning_vectors` gets a `dispatch: HNSW freeze` line with `table`, `age_before`, `outcome` (`done`, `lock_not_taken`, `gave_way` or `error`), `duration`, `lock_timeout` and `verbose` with the raw heap VERBOSE summary.
`gave_way` is a `VACUUM` that another session cancelled, as a migration run does where it waits for the heap's lock: the next pass takes the heap again if it is still due.
`lock_timeout` is the value the pass's own session reported for its `lock_timeout` when it set it for the VACUUM (`set_config`'s own result), in the server's own rendering: `30s` in a deployment.
It is empty only where the pass failed before or at the statement that sets that timeout.
A completed line also has `age_after`, the actual catalog `relfrozenxid`, `cutoff`, `cutoff_age` and `index_scans`.
`reported_new_relfrozenxid` is present only when PostgreSQL reports a new value.
A successful unchanged freeze under an old snapshot can omit that report.
The actual catalog value is still read and logged.
The notice handler matches the exact heap, never its separate TOAST summary.
When the server's shutdown cuts a pass short, each remaining qualifying heap still gets its line, with `outcome` set to `error` and the shutdown's `context canceled`, and the inventory below still follows them.

The first successfully read pass also logs one INFO `dispatch: HNSW freeze inventory` after these table attempts.
It includes `threshold` and `tables`.
`tables` is a JSON string of `{"table":"schema.table","age":N}` entries sampled before vacuum.
That inventory includes below-threshold heaps and the partitions of `meaning_vectors`, deduplicates multiple indexes and is `[]` when empty.
Below-threshold heaps get no run line.

After the freezes, the same pass vacuums partitions of `meaning_vectors` with their indexes, on the same connection and one after the other.
It takes each partition that holds 150 dead rows or more and on which no VACUUM has ended for 20 hours.
It also takes each partition for which the statistics hold no VACUUM at all, because a crash of the database takes the count of dead rows away with them.
It freezes each of these partitions whose age is above the threshold, by adding `FREEZE` to the command below.
A freeze without the indexes would leave the dead entries in the graphs, and PostgreSQL's statistics would no longer count them.
It begins with the partition that PostgreSQL's catalog (`pg_class.relpages`) holds as the smallest, so a deploy that cuts a long vacuum off costs no other partition its own.
The largest partition does not depend on this step, because its `autovacuum_vacuum_scale_factor` of 5% starts PostgreSQL's own autovacuum.
The command is `VACUUM (INDEX_CLEANUP ON, SKIP_LOCKED, PARALLEL 0, PROCESS_TOAST FALSE, VERBOSE)`, with the cost settings of an autovacuum.
A partition that another session holds locked waits for a later pass.
Each vacuum gets a `dispatch: meaning graph vacuum` line with `table`, `dead_rows`, `freeze`, `outcome` (`done`, `lock_not_taken`, `gave_way` or `error`), `duration`, `verbose` and, when it is done, `index_scans`.

`DISPATCH_TEST_HNSW_FREEZE_THRESHOLD` sets a positive absolute int64 age.
`DISPATCH_TEST_HNSW_FREEZE_INTERVAL` sets a positive interval no longer than one hour.
`DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT` sets the VACUUM's `lock_timeout` in whole milliseconds, at most `30s`, in place of the 30 seconds above.
Only `dispatchd-test`, the build with `-tags testhooks`, takes them; the production build refuses each by name.
None belongs in a deployment.
The scenario and seed proof driver independently requires a loopback PostgreSQL address.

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
The maintenance sweep ([`maintenance.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/usecases/maintenance.go)) installs the triggers: each pass, while they are not all there, it makes one attempt (`store.InstallEmbeddingsWriteCountsTriggers`), one transaction that takes `SHARE ROW EXCLUSIVE` on `embeddings` under a `lock_timeout` of 500 ms, reads `pg_trigger` again under that lock, creates each trigger missing, and records the coverage start as each trigger's comment.
That lock holds the table's writes, never its reads, for the catalog writes.
A vacuum to prevent wraparound, a manual `VACUUM`, the HNSW freeze's among them, or an index build on `embeddings` holds a lock Postgres does not cancel for it, and a routine autovacuum holds it too, since Postgres cancels one only after `deadlock_timeout` (1 s by default): the attempt gives up within its 500 ms and the next pass tries again, so such a holder delays the counts and never the boot.
A migration run ends the server's own vacuums and index builds, and one behind another such holder for longer than the runner's three minutes would fail the boot.
Until the install succeeds, each attempt that waits holds the writes of `embeddings` queued behind its lock request for up to 500 ms, once a minute.
An attempt that fails at any statement rolls back whole, leaving none of its own changes, and two attempts that race converge through that transaction, the second finding the first's triggers under the lock; the sweep's lease runs one process's attempt at a time anyway.
The coverage start is the database's `clock_timestamp()` read once the lock is held, so every write of a transaction that starts at or after it waits for the triggers and is counted; a missing or disagreeing comment on any of the three makes the install incomplete, and the next attempt records one new start on all three.
The server logs each attempt that a lock turned away at INFO and one that failed at WARNING, and once in each process that runs the maintenance pass `dispatch: the write counts' triggers are on embeddings; the counts hold every committed write from their coverage start` with `coverage_start` and `installed_here`.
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

## Migrations

**Before this version first runs on a database of an older release, a restored backup included, run the older releases that the database still needs.**
A database that a release before `legion-envoy-v79.6.0` created takes the steps below that start at "To upgrade an existing database", in their order.
Step 5 of them runs `legion-envoy-v91.0.0`, and step 6 runs `legion-envoy-v102.0.0`.
Any other database that `legion-envoy-v102.0.0` or a later release does not serve yet takes those steps without steps 3 and 4, and so does one that `legion-envoy-v102.0.0` serves while a query of step 5 still shows work.
An empty database needs no older release.

`legion-envoy-v79.6.0` finishes one-time work that this version does not do.
Its own migrations drop the tables of the older one-time fills, which only an earlier release can finish, so those fills come first.
This version holds no file of the migrations that its newest baseline names.
`envoy-dispatch migrate`, and a start with the migrate step off, refuse a database that records some migrations but lacks one of those, or that still owes the index build of one.
They refuse it before they change anything, and the message names the version or the index.
This version first runs on a database in `envoy-dispatch migrate` (step 2 below), or, with the step off, in the first start of a server of this version.

To run migrations separately from serving, use the new image and the same database, dashboard
files and configuration that its servers will use:

1. Run `envoy-dispatch config check` to check the configuration without contacting the database
   or other services. It names each unknown or removed `DISPATCH_` setting, an unknown `_FILE`
   form among them, and the configuration errors it can find, by the setting's name and never its value.
   For a merge bot in stage, land or drain mode it names the GitHub App settings and the broker settings that are missing.
   For `DISPATCH_MERGE_WINDOW_CI_GATE` beside a GitHub App key it names the missing broker settings.
   It names the broker settings whatever `DISPATCH_ROLES` says, although a server whose roles leave out `worker` starts without them.
   It passes a missing `DISPATCH_BROKER_SERVICE_ACCOUNT`, which `gcp:Dispatch` sets on the serving pods and not on the migrate Job.
   A server that runs the merge window with the GitHub App key and a broker does not start without it.
   It passes a retired setting, which the server's start warns of.
   As the server does at startup, it reads a removed setting set to an empty value as unset.
2. Run `envoy-dispatch migrate` before rolling out the new servers. It checks the configuration
   again, as `config check` does, with one difference: it names each `DISPATCH_` setting it does
   not know in a `WARNING` line, by its name alone, and goes on, so a deployment can set a name before
   the release that reads it. Every other problem, a removed or invalid setting among them, still
   stops it before it opens the database, and `config check` still exits nonzero on an unknown
   setting.
   So with no broker settings, a merge bot in stage, land or drain mode, or a CI gate beside the GitHub App key, also stops the migrate Job of a split deployment (`roles` on `envoy-infra`'s `gcp:Dispatch`), which runs with the settings of the entry that has `api`.
   Then it applies pending migrations.
   It refuses a `text_trees` that a rollback left a plain
   table under its recorded partitioning migrations, naming the release that gives the recovery, and makes this build's
   display-tree partition of `text_trees`, logging a failure without failing. It then runs the
   release passes in this order: the copy of what messages say about their writers,
   the workflow step order fill, the workflow task attempt keys fill,
   the `person_nodes` fill,
   the parent status repair (with a project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`), the
   project owners pass, and the dashboard assets' publication and pruning. It logs how many asks
   are outside the anchor artifact index, zero included. After the release passes, it builds the
   search indexes where any is missing and the search table holds at most 64 MiB, and otherwise
   leaves them to the new worker processes, which build them in the background once they are ready; a
   failed build is logged and does not fail `migrate`. A failed migration, pass, count,
   publication or prune exits nonzero, so do not roll out the image if it fails. It registers no
   serving process and announces no build.
3. Start the new servers with `DISPATCH_MIGRATE_STEP=on` and use `/readyz` for traffic admission
   ([Health check](#health-check)). A step-on server runs no migration and no release pass, and no
   `text_trees` partition ensure at boot: where `migrate`'s ensure failed, the first store at its
   version makes a missing partition whenever that store comes, which for a row-writing background
   loop can be before the server is ready, and the display tree fill, which it starts once it is
   ready, repairs a pending one. Once its readiness gate opens, a server whose roles include `worker`
   runs the parent status repair again, beside the boot repairs, so it reopens a listed issue that a
   server of the earlier list closed over an open one before that run; one closed after it, such as
   by an `api` server that stops after the workers rolled, waits for the next start of a server
   whose roles include `worker` or the next `migrate` run.
   It waits for every prerequisite before it builds the application.
   To check the database prerequisites without starting a server, run
   `envoy-dispatch migrate wait` with the same image and configuration. It reads the
   prerequisites without running them, and again two seconds after each read that finds one missing. It
   exits 0 once they are complete, and exits nonzero listing what is still missing on timeout
   (30 minutes by default; set `--timeout` to change it). It does not wait for server registration.
   When `ENVOY_MESSAGE_ID_KEY_FILE` is configured, mount that file for `migrate wait` too: its configuration check refuses an unreadable or malformed key even with NATS disabled.

On a database that already holds rows, the [key fill](/legion/dispatch/server/backfills/#filling-the-keys-of-stored-rows) that follows these migrations starts paused, and an operator starts it.

With the step off or unset, a server runs migrations and release passes before it listens.
A migration baseline takes the place of the files it covers on an empty database only.
A database that records no version runs the newest baseline and then each file the baseline does not cover; a database that records any version applies each file it lacks and never runs a baseline.
Concurrent migration runners take turns so a migration applies once.
Each attempt waits for a lock up to the [default migration lock timeout](/legion/dispatch/reference/limits/), or up to the bound that the migration sets for itself.
A concurrent index build or drop of a migration run waits up to five minutes for each lock.
A build within the run's 30-second budget (below) waits no longer than what is left of it, and is then recorded as owed.
The `owed index build` job below waits for its builds' locks with the longest bound that Postgres takes, almost 25 days.
If a lock holder outlasts the attempts of any other migration, the run fails and names the migration and what it waited on; let the holder finish and try again.
A failed release pass fails `migrate` or that start in the same way, and during a roll the earlier version keeps serving.

**To upgrade an existing database** that a release before `legion-envoy-v79.6.0` created, take these steps in order.
A database that `legion-envoy-v79.6.0` or a later release created needs none of steps 3 and 4.
This version does none of the work that they finish, and reads what that work wrote as complete.

1. Stop the auto-deployer's service, where one runs ([its steps](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/README.md#auto-deployer)), and keep it stopped until step 7.
   Its next pass replaces an older release with the newest image, even while the work is unfinished.

2. Take a backup of the database.

3. Finish the ten one-time fills of older releases, by the release that last migrated the database:

   - **Before `legion-envoy-v51.1.1`:** run `legion-envoy-v51.1.1` on the database, and go on only when the query below answers `0`.
     That release also gives the asks and followers of older releases their nodes before it serves, which `legion-envoy-v79.6.0` does not.

   - **From `legion-envoy-v51.1.1` up to, but not including, `legion-envoy-v59.0.0`:** run the query.
     If it does not answer `0`, run `legion-envoy-v51.1.1` on the database until it does.

   - **`legion-envoy-v59.0.0` or later:** go to step 4.
     The tables of the fills are gone, so the query fails, and `schema_migrations` holds the version `20261228100954`, which dropped them.

   A database that `legion-envoy-v51.5.9` or a later release created has no older rows and needs no fill, whatever the query answers.

   ```sql
   select (select count(*) from session_titles_backfill)
        + (select count(*) from issue_sessions_fill)
        + case when exists (select from document_search_backfill where done) then 0 else 1 end
        + case when exists (select from embeddings_project_key_backfill where done) then 0 else 1 end
        + case when exists (select from search_items_fill where done) then 0 else 1 end
        + case when exists (select from issue_resolved_fill where done) then 0 else 1 end
        + case when exists (select from priority_members_fill where done) then 0 else 1 end
        + case when exists (select from priority_members_fields_fill where done) then 0 else 1 end
        + case when exists (select from priority_members_order_fill where done) then 0 else 1 end
        + case when exists (select from search_coverage_filled) then 0 else 1 end as unfinished;
   ```

   A failed query does not confirm completion: before `legion-envoy-v51.1.1`, some of the tables may not exist yet.
   `legion-envoy-v51.1.1` starts with or without `pg_textsearch`.
   Give it only settings that it knows: its `migrate` stops at an unknown `DISPATCH_` setting, such as `DISPATCH_ROLES`, before it opens the database.

   The migration that drops the tables does not check the fills.
   If it has already run on unfinished fills, no release can finish them there: go back to the backup from before that upgrade, with the restore steps below.
   Without the fills, searches, issue lists, priorities, session names and the Legion board leave out or misreport the rows a fill had not reached.
   `GET /api/v1/issues` answers `500` where an issue it lists has no row in `issue_resolved`, or, once it has written, ends its body before the run of up to 40,000 issues that holds the issue.
   With `priority=` it leaves that issue out.

4. Run `legion-envoy-v79.6.0` on every server until its one-time work is done.

   If a later release last served the database, run the query below first: where it answers `0`, this work is done, so go on with step 5.

   Before `legion-envoy-v79.6.0` migrates the database, stop every server of a release before `legion-envoy-v64.4.0`.
   Those servers learn from a trigger that an issue closed or reopened, and `legion-envoy-v79.6.0` drops that trigger.

   The work is this:

   - its `envoy-dispatch migrate`, or with the step off its start, writes the newest event of each issue, the version count of each document, and the rows of each person's answers and replies;
   - its servers queue the search words of each title, document name and slug that holds a `/`, once every running server serves that release;
   - its servers pin the content hash of each review, and send the event of each check state that no event carried;
   - a server whose roles include `worker` stores, for each document version without it, where each plan task's run began, and then logs `dispatch: no stored document version owes its task run starts`.

   It is done once each server answers `/readyz` with `200`, `/healthz` names the commit of the release that serves as `fleet_commit`, and this query answers `0`:

   ```sql
   select (select count(*) from artifact_reviews
            where content_sha256 is null and artifact_version_text_sha256(artifact_id, version) is not null)
        + (select count(*) from check_states where event_seq = 0)
        + (select count(*) from check_state_sets where event_seq = 0)
        + (select count(*) from artifact_versions v
             left join artifact_version_forms f on f.version_id = v.id
            where f.task_run_starts is null
              and (v.markdown is not null or f.text_form is not null)
              and (not exists (select from task_run_starts_fill_unreadable u where u.version_id = v.id)
                or v.artifact_id not in (select artifact_id from artifact_retirements union select artifact_id from artifact_deletions where deleted_at is not null)
                   and not exists (select from artifact_versions n where n.artifact_id = v.artifact_id and n.number > v.number)))
        + case when exists (select from release_pass_receipts where pass = 'search-names-split-at-slash') then 0 else 1 end as unfinished;
   ```

   A document version that no release can read keeps no task run starts, and the query counts it only where it is the newest version of a document that is neither retired nor deleted.
   If the log has the line above and the query still does not answer `0`, look for such a document:

   ```sql
   select v.artifact_id, v.number
   from artifact_versions v
   join task_run_starts_fill_unreadable u on u.version_id = v.id
   left join artifact_version_forms f on f.version_id = v.id
   where f.task_run_starts is null
     and v.artifact_id not in (select artifact_id from artifact_retirements union select artifact_id from artifact_deletions where deleted_at is not null)
     and not exists (select from artifact_versions n where n.artifact_id = v.artifact_id and n.number > v.number);
   ```

   Change each document that it names and save it, so that it has a newer version; if its issue is closed, reopen the issue first.
   Then start a server whose roles include `worker` again, and run the first query again.

   Without this work, `changed_after=`, `GET /api/v1/me/answers` and `GET /api/v2/me/answers` leave out issues, answers and replies that older releases stored, and a search by one word of a name with a `/` can miss its item.
   A read of a plan's task identities can also answer `409` with the code `DOC_SCHEMA`, and then Legion cannot register that plan.

5. Run `legion-envoy-v91.0.0` on every server until search upkeep is active, the database owes no index build, and the delivery state of the older events is copied.

   A server of that release whose roles include `worker` does all three.
   Go on once `/healthz` of every server names a commit that begins with `9e0815693078`, `select activated_at from search_upkeep_state` answers a time, `select seeded from event_delivery_rollout` answers true, and this query answers no row:

   ```sql
   select d.version, d.schema, d.index_name from index_build_declarations d
    where d.version > 0 and not exists (
      select from pg_index i join pg_class c on c.oid = i.indexrelid
       where i.indrelid = to_regclass(format('%I.%I', d.schema, d.table_name)) and c.relname = d.index_name
         and i.indisvalid and i.indisready and i.indislive and (i.indisunique or not d.unique_build));
   ```

   Where a release after that one and before `legion-envoy-v102.0.0` already runs on every server, keep it, and go on once the three queries answer so.
   No release from `legion-envoy-v100.0.0` on moves the text that waits in the tables of the older search upkeep ([The switch to search upkeep](/legion/dispatch/server/search/#the-switch-to-search-upkeep)), and none from `legion-envoy-v102.0.0` on copies the delivery of older events.
   So where such a release runs and the first two queries do not come to answer so, go back to `legion-envoy-v91.0.0` for this step.

6. Upgrade every Dispatch process to `legion-envoy-v102.0.0`.
   Where the copy of step 5 has not ended, the migration `20270101185000_event_delivery_state_only` fails with `event <id> has no row in event_delivery_state` and changes nothing: take step 5 again.

7. Upgrade to this version, or start the auto-deployer's service again, which does it for you.
   This version removes the columns of `events` that held how far the delivery of an event is.
   A process of a release before `legion-envoy-v102.0.0` cannot write an event beside it, even where that process starts.
   Where text of the older search upkeep still waits, the migration `20270101230811_older_search_work_refused` fails with `search work of <kind> <id> waits in the tables of the older search upkeep alone` and changes nothing: take step 5 again.

This version goes back to `legion-envoy-v102.0.0` with no step, and to nothing older: that needs the backup from before the upgrade.

A server's own backup or point-in-time recovery brings back its roles with the database; a dump does not.

A backup made with Dispatch's backup command restores with Dispatch's restore command.
The restore removes everything that Dispatch's login owns in the target database first, so a backup must hold all it needs.
Both commands are tasks that the AWS component makes; the `pg_restore` and `psql` commands below restore a dump by hand.

Before you restore a dump of a Dispatch database, look for the four roles that its migrations make on the target server:

```sql
SELECT role, pg_catalog.to_regrole(role) FROM unnest(ARRAY['dispatch_reader', 'dispatch_app', 'dispatch_open', 'dispatch_row_limited']) AS role;
```

Make each role that it shows without a second value, as a login that may make roles:

```sql
CREATE ROLE dispatch_reader NOLOGIN;
CREATE ROLE dispatch_app NOLOGIN NOBYPASSRLS NOINHERIT;
CREATE ROLE dispatch_open NOLOGIN NOBYPASSRLS NOINHERIT;
CREATE ROLE dispatch_row_limited NOLOGIN;
```

No migration makes a fifth role, `dispatch_dump_reader`, which an administrator gives to [a login that dumps the database](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/gcp-dispatch-inputs.md#database-roles-on-an-instance-of-your-own).
Where the dumped database's server had it, make it on the target server too, because the dump holds a grant to it: `CREATE ROLE dispatch_dump_reader NOLOGIN`.

Then let Dispatch's login act as `dispatch_app` and as `dispatch_open`, the two roles of its requests: `GRANT dispatch_app, dispatch_open TO <service login> WITH SET TRUE, INHERIT FALSE`.
No dump holds the roles or these grants, because both belong to the server.
The dump holds the database's grants and row policies for the roles, so without a role each statement that names it fails, for example with `role "dispatch_reader" does not exist`.
Restore a dump with its grants into an existing database and in one transaction, so that the first such error stops the restore and leaves the database as it was: `pg_restore --single-transaction --dbname=<database> <archive>` for an archive, `psql -X --dbname=<database> --single-transaction --set=ON_ERROR_STOP=1 --file=<dump>` for plain SQL, where `-X` keeps a `psqlrc` file from changing the restore's settings.
Neither command can make the database inside its transaction, so make the database first, owned by Dispatch's login as the AWS bootstrap makes it (`CREATE DATABASE <database> OWNER <service login>`, as a login that may make databases and is a member of Dispatch's login, such as an administrator), and do not use `pg_restore --create` or a plain dump that `pg_dump --create` wrote.
The owner holds every privilege on its database, the `TEMPORARY` that a migration uses included.
A restore into a database you made brings back none of the source database's own settings, which only `--create` restores, so set three of them yourself.

Before the restore, as the database's owner or an administrator, let only this Dispatch's own logins connect to the database, its read and export logins included:

```sql
REVOKE CONNECT, TEMPORARY ON DATABASE <database> FROM PUBLIC;
GRANT CONNECT ON DATABASE <database> TO <service login>, <read login>, <export login>;
```

Name the logins as SQL identifiers, and list each read and export login this Dispatch has.
A login without the right to grant on the database gets only a warning from these statements, such as `no privileges could be revoked`, and they change nothing, so check that `select has_database_privilege('public', '<database>', 'CONNECT')` then answers false.
PostgreSQL lets every login of the server connect to a database that you make.
The restored grants to `dispatch_reader` hold in this database, and that role belongs to the whole server, so without the `REVOKE` a read login of another Dispatch database on the same server could connect to this one and read it, comment bodies included.
`REVOKE` stops new connections only, so before the restore, as an administrator, end each session that another login already holds to the database: `pg_stat_activity` lists them, and `select pg_terminate_backend(<pid>, 5000)` ends one and answers true once it has ended.

After the restore and before Dispatch starts, connect to the database as Dispatch's login, give that login back its statement timeout, and give the database back its maintenance in one process:

```sql
ALTER ROLE CURRENT_USER IN DATABASE <database> SET statement_timeout = '30s';
ALTER DATABASE <database> SET max_parallel_maintenance_workers = 0;
```

The migrations `20261224031500_role_statement_timeout` and `20261230125920_one_process_maintenance` set them in the source database, and the restored database records both, so no later run sets them again.
Without the first, Dispatch's sessions in the database start with no statement timeout of their own.
Without the second, an index build that sets nothing itself can run in several processes, and a keyword index built so can lack rows.

With their default error handling, `pg_restore` reports each failed grant and exits `1`, `psql` reports them and exits `0`, and both leave the data restored without the grants.
A restore that leaves the grants out loses the grants of every migration the database already records.
Where `dispatch_reader` is absent when migrations next run on a database that records `20261224052013_dispatch_reader_columns`, the migration runner makes it before it applies a migration.
A login that may not make roles, such as the one the AWS bootstrap makes, stops there with `permission denied to create role` before it applies a migration, and Dispatch's error says that the deployment must make the role first: make it as a login that may, then start Dispatch again.

**After you restore a backup and before Dispatch starts, make each project private again that was private before the restore, and take off each project's list again whom somebody took off since the backup.**
The backup holds each project's visibility, its list and its owner as they were when it was taken, so a project that turned private since then can be public again, and a person who lost a private project since then would see it again.
Stop the auto-deployer's service, which starts Dispatch as soon as a newer image is published, then every Dispatch process, and start none of them before step 7.
The release that you start next is the first one that the upgrade steps above have you run on the restored database, or this version where they have you run none.
An email can hold a `'`: write it twice in the SQL statements below, and as `'\''` in the command of step 5.

A backup from before the migration `20261201141645_project_rank_order` lacks a table that these steps use, and an older one lacks more.
On such a backup, take step 4 first, run `envoy-dispatch migrate` from the release that you start next, and then begin with step 1.

1. Where you can still read the database that the backup replaces, run this query there and on the restored database, and compare the answers:

   ```sql
   select p.key, p.visibility, p.owner,
     array(select a.principal from project_access a
           where a.project_key = p.key and a.principal_kind = 'person' order by 1) as people
   from projects p order by p.key;
   ```

   - A project is private in the replaced database, and public or missing in the restored one: make it private in step 2.

   - A person is on the list in the restored database, and not in the replaced one: take them off in step 3.

   - A project has another owner in the replaced database: give it to that owner in step 5.

   Every other difference lets nobody see more than before the restore, and a project's owner can set it again once Dispatch runs.

   Then copy which agent sessions could reach which private project.
   Without that, the earlier sessions of a person who got a project after the backup, for a time or until now, are open to people who do not see the project:

   ```sh
   psql '<replaced database>' -c "\copy (select session_id, project_key from session_reached_projects union select o.session_id, p.key from session_owners o join projects p on p.visibility = 'private' and (p.owner = o.login or exists (select from project_access a where a.project_key = p.key and a.principal_kind = 'person' and a.principal = o.login))) to 'reached.csv' csv"
   psql '<restored database>' -c "\copy session_reached_projects (session_id, project_key) from 'reached.csv' csv"
   ```

   Where you cannot read the replaced database, run `nats kv ls envoy_private_projects` on the NATS hub, which the restore does not touch.
   It prints the key of each project that was private or was turning private, and `synced`, which is no project.
   That list can lack a project, so then also ask the projects' owners which project was private, which project changed its owner, and whom they added to a list or took off since the backup.
   Take step 3 for each person whom they name, an added one too: the owner can add them again once Dispatch runs.

2. For each project to make private, run this on the restored database as Dispatch's login:

   ```sql
   update projects set visibility = 'private' where key = '<KEY>';
   ```

   Where that prints `UPDATE 0`, the restored database does not have the project, because it was made after the backup.
   Then make it again, private, with its owner's email in lower case, so that nobody else can take its key:

   ```sql
   begin;
   insert into projects (key, name, default_assignee, visibility) values ('<KEY>', '<KEY>', '<email>', 'private');
   insert into project_rank_orders (project_key) values ('<KEY>') on conflict do nothing;
   commit;
   ```

3. For each person to take off, run this on the restored database as Dispatch's login, with the email in lower case:

   ```sql
   begin;
   delete from project_access
   where project_key = '<KEY>' and principal_kind = 'person' and principal = '<email>';
   insert into session_reached_projects (session_id, project_key)
   select owned.session_id, '<KEY>' from session_owners owned
   where owned.login = '<email>' and not exists (
     select from session_reached_projects known
     where known.session_id = owned.session_id and known.project_key = '<KEY>');
   commit;
   ```

   The second statement keeps the person's earlier agent sessions from everybody who does not see the project: without it, they are judged by what the person sees now.
   These statements record no event, so write down whom you took off.

4. If the release that you start next is older than `legion-envoy-v56.0.0`, such as `legion-envoy-v51.1.1` on an old backup, now raise the event ids by hand, as a role with `SELECT` and `UPDATE` on the sequence:

   ```sql
   select setval('public.events_id_seq',
     greatest(last_value, (extract(epoch from clock_timestamp()) * 1000)::bigint))
   from public.events_id_seq;
   ```

   A later release raises them itself at each start.
   Without this, new events get ids that were in use after the backup, and Envoy drops such an event as a repeat for up to 72 hours, with no error.
   The event of the next step can be the first.

5. For each project that changed its owner, run `envoy-dispatch project-owner <KEY> '<email>'` with the new owner, from the release that you start next.
   The command migrates the database as that release does, and a newer release drops the tables of fills that only an older one can finish.
   It needs no running Dispatch, and it records the change and the former owner's sessions itself.
   It refuses an owner who has not signed in as far as the restored database knows: then give the project first to a full member on its list in the replaced database, or to an administrator (`DISPATCH_ADMINS`) where you know of none, and to its owner once they have signed in again.

6. Run the query of step 1 on the restored database again, and check that nobody sees more than before the restore.
   Do not wait for a warning in Dispatch's log instead: it does not name each project that these steps missed.

7. Start Dispatch from the release that you start next.
   Where that is a release before this version, go on with [the upgrade steps](#migrations) from there: the auto-deployer's service starts only in their last step.
   Otherwise start that service now.

After you restore a backup, or upgrade a database that an earlier release created, compare the two tables that issue lists read with the issues themselves:

```sh
DATABASE_URL='<your database URL>' envoy-dispatch census --issue-lists
```

It exits `0` when both tables are right, `1` when a row is not, and `2` when it could not compare them.
For `issue_resolved` and `priority_members` it prints how many rows are `missing`, `differing` and `unexpected`, and names up to 20 on each side.
For `priority_members` it also prints `fields_differing`, the rows whose copy of an issue's status, rank or dates is out of date, and `issue_gone`, the rows whose issue does not exist.
A row that differs is named on both sides, so one such row prints `differing=1` and ends in `REFUSED (2 difference(s))`.

A list mostly reports no error for such a row, so this command is what finds it. What a list does:

- **A row that differs:** the list shows its old value, leaves the issue out (with `priority=`) or puts it in the wrong place. A wrong `repo_too_deep` makes the list answer an error.
- **A row of `priority_members` that is missing:** the list of that priority (`GET /api/v2/issues?advances=<id>`) leaves the issue out.
- **A row of `priority_members` whose issue is gone:** the list of its priority under `/api/v1` answers `500`, or, once it has written, ends its body early.
  The list under `/api/v2` shows the priority's other issues and no error.

The command changes nothing and takes no lock that holds up a write.
It reads both tables whole: about half a second at 30,000 issues, and 5 seconds at 163,710, where it also writes about 300 MB of temporary files on the database's disk.

If the command exits `1`, delete the rows whose issue is gone and write every row again, in this order, then run the command once more:

```sql
delete from issue_resolved r where not exists (select from issues i where i.key = r.issue_key);
delete from priority_members m where not exists (select from issues i where i.key = m.issue_key);
select issue_resolved_recompute(array(select key from issues), false);
select priority_members_recompute(array(select key from issues), null, false);
```

While each of the last two runs, writes of issues, of their components and of the priorities they advance wait: about half a second at 30,000 issues, and 4 seconds at 163,710.

**Before a release older than `legion-envoy-v56.0.0`, such as `legion-envoy-v51.1.1` or `legion-envoy-v51.5.9`, starts on a restored database, raise its event ids by hand,** as step 4 after a restore says.
The upgrade steps above say which release to start first on it.

`migrate` also fails when it cannot count the asks outside `asks_anchor_artifact_id`; a start with
the step off only logs a warning for that count.

What most of the release passes leave, and how some of them fail:

- The copy of what messages say about their writers gives each comment that was made from a message, and each delivery attempt of one,
  what the message says about who wrote it.
  It commits up to 50 rows at a time, looks again at each release, and records a receipt in `release_pass_receipts` for this build.
  It does not wait for the key fill.
  The row `moved_post_writers` in `key_fills` has its `done_at` once the comments and attempts that stand lack nothing,
  and the last step of the key fill waits for it.
  A batch that meets the statement's time limit is tried again at half its size.
  Where one post alone meets it, `migrate` logs that post as `stopped_at` and goes on, the row stays open,
  and there is no receipt until a later release has brought the rest.
  With the receipt, `migrate` logs "the pass has its receipt" and `"pass":"moved-post-writers-copy"`.
- The workflow step order fill indexes runs stored before the triggers were installed. It commits
  each batch of up to 128 runs with the cursor. If `migrate` stops before the fill is done, run it
  again with the same database. The triggers index writes from serving versions while the fill runs.
  With the migrate step off, the server runs the fill before it listens.
  With the step on, the starting server serves only `/livez`, `/readyz`, and `/metrics` while it
  waits for prerequisites. `/readyz` names `pass workflow-step-order-fill` while the fill is incomplete.

  If a logical replication subscriber receives both source and projection rows, disable the
  workflow step order triggers on the subscriber before applying rows. The triggers also fire in
  replica sessions and would recreate the projection rows the publisher sends. For a data-only
  restore that includes the projection, restore the source, projection and `workflow_step_fill`
  singleton from the same snapshot with the triggers disabled. Restore their `ENABLE ALWAYS`
  mode before letting the restored database accept writes.

  The step count and first-run views are derived from `workflow_step_order`.
  When migrating a logical replication setup that still publishes the old step count and
  first-run tables, migrate the publisher first. Wait for each subscriber to apply past the
  publisher migration's commit log sequence number before migrating that subscriber. PostgreSQL
  cannot apply table changes to a view. Restore a data-only backup that contains the old tables
  at the schema version it was taken from, then migrate the restored database.
- The workflow task attempt keys fill prepares the metadata that issue lists use for steps.
  The triggers update the metadata as earlier server versions continue serving.
  The pass locks up to 256 source rows at a time and commits each batch with its cursor.
  If `migrate` stops during the fill, run it again with the same database.
  A step-on server names `pass workflow-task-attempt-keys-fill` in `/readyz` until the fill is done and its triggers are `ENABLE ALWAYS`.
  A step-off server completes the pass before it listens.

  On a logical replication publisher, include `workflow_task_attempts` and exclude `workflow_task_attempt_keys` and `workflow_task_attempt_keys_fill`.
  The subscriber's source triggers maintain its own projection, and `migrate` fills any older attempts on that database.

  For a data-only restore, stop all Dispatch processes, release passes, and replication apply on the target before restoring.
  Exclude `workflow_task_attempt_keys` and `workflow_task_attempt_keys_fill` from the data dump with `pg_dump --exclude-table-data` for each table.
  After restoring the authoritative source, run the following as the schema owner.
  It also clears any derived rows or completion marker loaded from an existing dump.

  ```sql
  begin;
  set local lock_timeout = '500ms';
  alter table public.workflow_task_attempts enable always trigger workflow_task_attempt_keys_insert;
  alter table public.workflow_task_attempts enable always trigger workflow_task_attempt_keys_update;
  alter table public.workflow_task_attempts enable always trigger workflow_task_attempt_keys_delete;
  truncate public.workflow_task_attempt_keys, public.workflow_task_attempt_keys_fill;
  insert into public.workflow_task_attempt_keys_fill default values;
  commit;
  ```

  Run `envoy-dispatch migrate` successfully before resuming replication apply and serving.

- The `person_nodes` fill writes the row of each node that a person wrote or received before the
  table's triggers, and counts each comment among them in its hour of the person's list.
  `GET /api/v1/people/{login}/nodes` and `GET /api/v2/nodes?person=` would leave such a node out
  without its row. It commits 250 rows at a time, and a run that stops halfway goes on from what is
  missing. It logs how many rows it wrote, if it wrote any, ends with a vacuum of the tables, and
  records a receipt in `release_pass_receipts` for this build. Where an earlier build has a receipt,
  the pass writes no row and records this build's receipt alone.
- The [key fill](/legion/dispatch/server/backfills/#filling-the-keys-of-stored-rows) is no release pass, but a data-only restore with the triggers on needs it once more.
  Such a restore can store a row before the item whose project the row takes.
  Most such rows stay closed, and the fill repairs them.
  A stored text of a message keeps a project of its own instead and misses those of its message, and the fill passes over it, so write these once more by hand.
  After the restore and before Dispatch starts, run as the tables' owner:

  ```sql
  update search_text_versions set subject_project = subject_project where kind = 'message';
  update key_fills set next_block = 0, stale = 0, done_at = null;
  ```

  The started server then walks every table again, unless `paused` is true or `watched_until` has passed in `key_fill_control`.

- Each receipt in `release_pass_receipts` is keyed by the pass and the build. The build is the
  name the build claims for itself: the stamped commit; in a build
  that was not stamped, its Go build ID, when the first note of the executable's ELF
  `.note.go.buildid` section and the first Go build ID note behind its `PT_NOTE` program headers
  (the note `go tool buildid` reads) hold the same ID, that ID has the four 20-character chunks a
  default `go build` or Bazel link derives from the linked bytes, and it is not rules_go's all-zero
  placeholder; and otherwise the executable's SHA-256. The reader walks the `PT_NOTE` headers
  with the arithmetic of `go tool buildid` over the same first 32 KiB of the file, and it keeps the
  SHA-256 wherever that tool would panic, fail or never advance. So when an unstamped build is
  named by a build ID, `go tool buildid` prints that ID for the same file. The rule holds in that
  direction only: the reader is not a copy of the tool, and more files keep the SHA-256 than
  `go tool buildid` leaves without an ID. An executable keeps its SHA-256 when it is not ELF,
  keeps its build ID elsewhere, holds the ID in only one of those two notes or two different IDs
  in them, holds that placeholder, was linked with `-buildid=redacted`, has a `PT_NOTE` program
  header with more than 4,096 bytes of notes that the walk reaches before the Go note, holds a
  note that makes `go tool buildid` panic, or keeps its program header table past the first
  32 KiB of the file.
  Two builds stamped with one commit share their receipts, and so do two unstamped builds that are
  each named by one build ID: two links with one hand-set `-buildid` of that shape, and a binary
  and its `strip`ped copy, which keep one build ID.
  An image rollback leaves the receipts in place, and the table's down migration refuses to drop it
  once it holds a receipt.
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
of the text it counts as applied. For an edited file that is the first text its `-- replaces:` lines
name, whichever text ran, also where the edit changed a statement, so that a release before the
edit starts on a database that this one created from empty. A few older files record a later text,
their own or one that they name. Before applying anything, the migration runner compares each recorded
migration with the file of the same version in the release it runs. A migration recorded before
this check, with no name, takes the identity the release records of the file and is never
refused, so the first start of the release that brings the check refuses nothing; its applied text
stays empty, since the runner cannot know which text ran. When the
database records another file under a version, or a text of it the release's file does not name,
as a database that ran another branch's edit does, the start fails before it applies any
migration, and the log names the version, what the database records and what the release's file
is. Dispatch judges every recorded migration again before each one it applies, so a start that
finds such a row only then, because another server recorded it meanwhile, stops before that
migration and keeps the ones it applied. A refused database that ran another branch's or an earlier
commit's migration, or an edit of one, and need not keep its data, such as a test or preview database, is reset: drop it,
create it empty, install the `vector` extension and create the roles `dispatch_reader`, `dispatch_app`, `dispatch_open` and `dispatch_row_limited` where the server's login may not, let that login take `dispatch_app` and `dispatch_open` (`GRANT dispatch_app, dispatch_open TO <login> WITH SET TRUE, INHERIT FALSE`), and migrate it from the release's newest baseline, with `envoy-dispatch migrate`
or a start with the step off. This includes a
fresh preview or development database that a newer build created, where that build recorded as
applied a text that the older build's file neither is nor names: the older build refuses it, and you
reset it. It includes too a development or preview database
whose rows recorded no name when a branch's build first started on it under this check, where that
branch edits a migration in place and its file does not yet declare the main branch's identity of
it in a replaces line: that start recorded the branch's own identity, not the main branch's, and
the main branch's release refuses it. A branch whose edited file already declares the main
branch's identity, as the pre-merge check requires, records that identity, and the main branch's
release starts on it. A migration edited or renamed on purpose takes the
`-- replaces: <name> sha256:<hex>` line the refusal gives, after the replaces lines it has, and the
next start accepts the recorded row as it is. A release cannot accept a text it has never seen, so
it refuses a database where a later release recorded as applied a text the release's file neither
is nor names. On a production
database, created once, that happens
only on a rollback by hand to a release the database never ran: roll back only to a release it
ran. An edited text a
database ran before this check is not detected: the first start records its own file. To see
what a start would do, without changing the database, run
`DATABASE_URL='<your database URL>' envoy-dispatch versions` with the image you mean to roll
out, where the server would run. On the Kubernetes component, it runs in a one-off pod of that image under the
app's account, with the app's Cloud SQL Auth Proxy sidecar and its `DATABASE_URL`.
The command reaches the database
as the app does, so run it in a one-off pod built from the app's own pod template: its account,
its Cloud SQL Auth Proxy sidecar, the init container `cloud-sql-proxy`, and `DATABASE_URL` as the
app's container reads it. The one-off pod mounts none of the app's volumes, so it takes that init
container alone and not the seeded app's `seed-stat`, which mounts the seed. Run it with a login
that may create pods in `<namespace>`, `IMG` the image by
its digest, and `RUN` the subcommand. The pod gets a name of its own (`generateName`), so a pod
an earlier run left is never read as this one; nothing runs after a failed create; and once the
pod exists, its logs and its exit code are printed and it is deleted:

```sh
IMG=<envoyImage> RUN=versions
P=$(kubectl -n <namespace> get deployment <hostname> -o json | jq --arg img "$IMG" --arg run "$RUN" '
  .spec.template.spec as $app
  | {apiVersion: "v1", kind: "Pod",
     metadata: {generateName: ("dispatch-" + $run + "-"), namespace: .metadata.namespace},
     spec: {serviceAccountName: $app.serviceAccountName, restartPolicy: "Never",
       activeDeadlineSeconds: 600, securityContext: $app.securityContext,
       initContainers: [$app.initContainers[] | select(.name == "cloud-sql-proxy")],
       containers: [$app.containers[] | select(.name == "envoy-dispatch")
         | {name: $run, image: $img, command: ["/usr/local/bin/envoy-dispatch", $run],
            securityContext, env: [.env[] | select(.name == "DATABASE_URL")]}]}}' |
  kubectl create -o name -f -) && P=${P#pod/} && {
  until phase=$(kubectl -n <namespace> get pod "$P" -o jsonpath='{.status.phase}') &&
    { [ "$phase" = Succeeded ] || [ "$phase" = Failed ]; }; do sleep 5; done
  kubectl -n <namespace> logs "$P" -c "$RUN"
  kubectl -n <namespace> get pod "$P" \
    -o jsonpath='{.status.containerStatuses[?(@.name=="'"$RUN"'")].state.terminated.exitCode}{"\n"}'
  kubectl -n <namespace> delete pod "$P"
}
```

Dispatch has no pre-deploy migration census: `envoy-dispatch census` with no flag exits 2. CI
lints each migration a change adds with Squawk, a maintained PostgreSQL migration linter.
Dispatch applies each migration, in `envoy-dispatch migrate` or at a start with the step off, under a lock timeout, with retries.
Each transactional migration also runs under a five-minute statement timeout, which it can change
with `SET LOCAL statement_timeout`.
A migration that declares a statement timeout for a concurrent index build is refused; a migration
that itself drops an index concurrently runs under its declared bound (`-- pgmigrate:statement-timeout`),
or under [`IndexBuildStatementTimeout`](/legion/dispatch/reference/limits/) where it declares none.
A migration with a statement that exceeds its timeout fails that run, except an index build within the run's 30-second budget (below).
A migrate run or a start runs no marked index build, a migration marked `-- pgmigrate:non-transactional`
whose statement is `CREATE INDEX CONCURRENTLY`, on a table larger than 64 MiB: it records the build as
owed and goes on, and the `owed index build` job of the processes whose roles include `worker` builds the index, with no statement
timeout and without holding a release (`packages/envoy/internal/dispatch/store/background-index-builds.md`).
A run builds an index on a smaller table within one 30-second budget that the run's builds share, and
records a build that the budget ends, and each later one, as owed too.
Every server reads the owed index builds at its start and then each hour, and logs
`dispatch: an index build is overdue` for each index owed for more than 6 hours.
With the migrate step on, the first read comes as soon as the server's database is open, also while the server waits for its release prerequisites.
With the step off, it comes once the server's migrations have run.
The search task also records each missing index at its first try, before checking advisory keys or other builds, and the meaning-vector task records each missing graph at its first turn to be built.
The overdue check counts six hours from that first try, across later tries and process restarts.
An overdue line for `public.meaning_vectors_*_hnsw` names no single index: graphs of the meaning vectors have waited that long and none has had a turn, for example because no `worker` process runs.
A first-try row goes once its index is valid.
A migration's declaration stays until the index retires, or until a release without the migration's file migrates a database that has the index.
A release that writes no first tries deletes none of them.
After a rollback to one, delete them all with the statement in `packages/envoy/internal/dispatch/store/background-index-builds.md`: a graph's row holds its project's key, which `dispatch_reader` could otherwise still read after the project turns private there, and the overdue line can go on for others.
A search build other than `bm25`, a meaning-vector build and an index retirement give way to a migration that needs their table and retry at a later pass.
A `bm25` scan cannot be cancelled before its table scan ends, so a migration that uses up its tries fails naming that build and the other `bm25` builds still owed; the running version keeps serving.
Start the release again after the named builds finish, or immediately if the running build can finish within the next run's approximately three minutes of tries.
While that run tries, no next `bm25` build starts.

Migration `20261224031500_role_statement_timeout` gives the server's database role a default `statement_timeout` of 30 seconds.
To undo it, run `alter role <role> in database <database> reset statement_timeout` as that role.

Migration `20261230125920_one_process_maintenance` gives Dispatch's database the default `max_parallel_maintenance_workers = 0` for every login, so an index build, a REINDEX, a CLUSTER or a VACUUM FULL there runs in one process unless its session sets another value.
To undo it, run `alter database <database> reset max_parallel_maintenance_workers` as the same role.

Leave the row of either migration in `schema_migrations`: no later run sets the default again while it stands, and this version refuses a database without it.

Every server whose roles include `worker` starts two background repairs, and a step-on one a third; none of them holds up serving.
The leased repairs wait until a step-on server's gate opens; with the step off, they start once the listener is bound and the server is registered.
The overdue check starts earlier, while a step-on server waits for release prerequisites.
`retire-plain-refresh-tokens` runs on a lease-pool reservation, under a lease of its own.
On a step-on server, the parent status repair runs first on the same reservation, under the lease
`parent-status-repair-once-ready`, with a project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`.
Each attempt stops after 30 seconds. A repair that fails, or finds its
lease held by another server, is tried again: the first wait is one minute, each next wait
doubles up to 64 minutes, and each adds up to a tenth more at random.
What a repair committed stays written (tokens in batches of 500), so a server that takes over after another dies starts from what is left.

- The token repair revokes each refresh token still stored in plain text at the sign-in issuer,
  then clears it, and logs `dispatch: retired the refresh tokens stored in plain text` with the
  counts `retired` and `failed` after each attempt that no database error ends. A token it cannot revoke stays for the next
  attempt. With no sign-in issuer set, it reports the tokens it could not revoke and stops. A
  server that dies between the revoke and the clear leaves the next server to revoke the token
  again, which OAuth token revocation (RFC 7009) accepts.
  After the last earlier process stops, start a fresh server and check that the leased repair
  logs `failed` as `0` and that
  `select count(*) from people where refresh_token is not null and refresh_token not like 'v1:%'`
  returns `0`.
  A nonzero count with no failure line can be a token the earlier process wrote after the last
  completed pass; the fresh server runs the repair again.
  Each `a sign-in replaced a refresh token the pool did not revoke` line names a person whose
  old token must be revoked at the issuer.
  The repair cannot revoke a token that a sign-in or logout already removed from `people`.
- The third, `issue-ask-repair`, first sweeps every closed and reopened issue with no time window,
  tries again when another server holds its lease at startup, and then runs every 10 minutes.
  Each of its passes stops after 5 minutes.
- A step-on server's fourth, the parent status repair, reopens each listed issue that a server of
  the earlier list closed over an open one after `migrate` repaired them and before this run, as
  the release pass does
  ([The parent status repair](/legion/dispatch/server/processes/#parent-status-repair)); one
  closed after this run waits for the next start of a server whose roles include `worker` or the
  next `migrate` run.

An upgrade can remove or rename a table or column.
Saved SQL, your own database tools and a secrets broker that uses Dispatch's tables are not checked and can break.

With a replica count, or an autoscaler minimum, above one, and without `replaceUnderHold` on
`gcp:Dispatch`, a new version rolls into the running one: a migration is written to leave the
version before it able to read and write the database, so both can run against it while the roll
lasts ([Running more than one copy](#running-more-than-one-copy)). A change that cannot be
written that way is split across releases that can. At one, the default on
`gcp:Dispatch`, the Deployment stops every old pod before a new one starts
(`strategy: Recreate`). The stop-the-world migrations `0113`, `0117` and `20261111210103` break
the rule, and each is crossed only with every server of the earlier version stopped.
On `gcp:Dispatch` with `migrateStep` on, or with `roles`, one replica is not enough for that: the
migrate Job, or the first Deployment to change, runs the new version while old pods serve. So first
scale every Deployment that runs `envoy-dispatch` to zero and wait until its pods are gone. After the
release, scale each one that has an autoscaler to its minimum by hand, because Kubernetes stops an
autoscaler whose target is at zero.

Once a new version has migrated, an image rollback runs against the migrated database: go back only
to a version that [Two builds at once](/legion/dispatch/server/processes/#two-builds-at-once)
allows, and otherwise fix the new version forward.
Do not roll Dispatch back past `legion-envoy-v102.0.0` (`328134a6d864`), the rollback floor: an older build reads or writes columns of `events` that this version has removed.

Dispatch can start against a
schema newer than its own, so an older server that starts is no proof that it is allowed. Some
releases depend on no older server running at all: the one that adds each issue's repository (migration `0113`) holds every issue to
32 links below its root in its API alone, and an issue an older server puts deeper fails to load
until you clear parents from the top down, each time of an ancestor that still loads, and the last at most 32 links above it. That release was deployed with the
running server stopped first, and no server older than it has run against the database since.

The release that moves live updates onto one WebSocket per tab and adds keyed writes (INFRA-258)
is one of those changes: deploy it with no server of the earlier version running. An earlier
server ignores a write's `Idempotency-Key`, so while both run a write whose answer was lost can be
run once by each: the page and the `dispatch` command both retry such a write, and its retry can
reach the other version. At one replica and without `roles`, the Deployment's `Recreate` already
stops the old pod first; otherwise, scale to zero before the new version starts. Releases after it roll
again.
A tab opened before the deploy needs a reload: its event route is gone and it shows
**Live updates unavailable**, and its broadcast body still carries a field the new server refuses.

From that release on, every page write that could otherwise happen twice carries an `Idempotency-Key`.
Dispatch keeps each key's answer for 24 hours, so a change tried again after a lost answer, a timeout or an outage is made once.
A `PUT` or `DELETE` to `/api/v2` carries one where its route reads it, and one to `/api/v1` carries none.
The sign-out (`POST /auth/logout`) carries no key, since it cannot create content twice.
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

Migration `20261208135834_merge_window_stack_lending` creates `merge_window_stack_lending`, the
stack lending each completed merge-window pass stores for each repository it judges: one row for
each eligible ready upper layer that lends its delivery rank to an open lower pull request. Its
index on `lower_issue` serves `POST /api/v2/delivery-rank`, which reads the lending of the issues
it ranks. The table declares no foreign key, so a pass's write takes no lock on `issues` or
`projects`, and the read answers a row only where the caller may read both of its issues. The
earlier release neither reads nor writes the table, so the two roll side by side.

Migration `20261207062052_project_rank_orders_one_board_order` widens the check on
`project_rank_orders.rank_order` to take `one_board_order` beside `priority_first` and
`board_rank_alone`. This release reads and writes `project_rank_orders` only in a project create,
whose row names only the key and so holds the column's default, so the table's drop ships no
earlier than the release after the one that stops reading and writing it. The migration drops the check without `cascade` and adds the
wider one back `not valid`, so neither operation scans or rewrites a stored row, each of which the
narrower check took. It names no table but `project_rank_orders`, so it takes no lock on
`projects`, and it holds ACCESS EXCLUSIVE on that small table for its catalog write alone, under
the [default migration lock timeout](/legion/dispatch/reference/limits/). The check widens what
the table takes and narrows nothing, so the earlier release serves beside this one while it
rolls: that release writes no value, since its create's row holds the column's default, null, and
reads the two values it knows, which the check still takes.

### Moving the search fills to `worker`

`legion-envoy-v66.0.0` and each later release run both search fills in processes whose roles include `worker`; an earlier one runs them in `api`.
Take these steps for each deploy and each rollback that crosses `legion-envoy-v66.0.0`.

- Before the deploy, take `DISPATCH_POOL_SIZE_LEASES`, or `poolSizes.leases` in an entry of `roles`, out of every process, and leave it out for a rollback.
  The new release refuses to start with it above 0 in a process without `worker`, and below the number of its lease callers, which is 52 in `legion-envoy-v66.0.0`, in a process with it.

- Where you set a [connection budget](/legion/dispatch/server/database-limits/#connection-budget), count for each process the larger number of connections that the two releases open, both before the deploy and before a rollback.
  At the default pool sizes that is at most 81 for a process with `api` and without `worker`, at most 142 for one with `worker` and without `api`, and at most 145 for one with both.
  Those are the numbers of `legion-envoy-v66.0.0` and the release before it; a later release can need fewer.

- Where you set each process's environment by hand, set `DISPATCH_SEARCH_FILL`, `DISPATCH_TEXT_FILL_PAUSE_BACKENDS` and `DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND` on the processes with `worker`.
  Keep them on those with `api` until you no longer plan a rollback, since an earlier release reads them there.

- Where you deploy each process by hand, start a new `worker` and wait until it answers `200` on `/readyz` before you stop the last old `api`.
  For a rollback, do the same with an earlier `api` before you stop the last new `worker`.

- With `roles`, roll back the Deployments that run `api` first, by hand, and then the others, since `gcp:Dispatch` updates the Deployments that run `api` last.

In the other order, it can happen that no process runs the fills for a while.
Meanwhile, a search at a past time that the keyword fill has not reached answers `409 AS_OF_SEARCH_NOT_FILLED`.

## The HTTP API

Dispatch serves two versions of its API side by side. `/api/v2`, from the first `legion-envoy`
release that carries pull request #4274, is the one to call: every list answers
`{items, total, limit, offset}`, a query key a route does not
declare is refused `400 QUERY_KEY_UNKNOWN`, and its `POST`, `PATCH`, `PUT` and `DELETE` routes support keyed writes with an optional `Idempotency-Key`, unless declared with `NoRequestKey`.
`GET` and `PUT /api/v2/settings/delivery`, `GET /api/v2/projects/{key}/legion/board`,
`GET /api/v2/projects/{key}/legion/observations`, and `GET`, `PUT` and
`DELETE /api/v2/projects/{key}/legion/daemon` keep their `/api/v1` shape, so a query key they do
not declare is not refused, except `as_of` (`400 AS_OF_NOT_SERVED`), and their `PUT` and `DELETE`
take no `Idempotency-Key`.
The observation-history route validates its own windows and paging.
Invalid windows or repeated window/filter keys return `400 INVALID_QUERY`; invalid or repeated paging values return `400 INVALID_LIMIT` or `400 INVALID_OFFSET`.
The test hooks under `/api/v2/_test/`, which only `dispatchd-test`, the server built
with the Go tag `testhooks`, serves, keep their `/api/v1` rules the same way.
`GET /api/v2` lists every route with its method, who may call it, what it serves and a
description, with no credential, and the [HTTP API reference](/legion/dispatch/reference/api/) is
the same list.

`/api/internal` holds the calls that only Dispatch's own programs make, such as the Legion daemon's.
`GET /api/v2` and the references leave them out, and `GET /api/internal/openapi` describes them.

`/api/v1` is deprecated. `GET /api/v1` and the
[HTTP API v1 reference](/legion/dispatch/reference/api-v1/) list its routes. An answer of theirs
carries a `Deprecation` header and a `Link` header (`rel="successor-version"`)
naming the `/api/v2` route that answers for it, or `GET /api/v2`. The web app sets no `User-Agent` of its own: its requests carry its
browser's, so the access log names the web app by the fields that its page gives:
[`web_build`, `web_browser`, `web_tab` and `web_read`](/legion/dispatch/server/access-log/).

The routes of `/api/v1` go one by one. A request under `/api/v1` that no route serves answers
`410 API_V1_ENDED`. Its `error` names the request and, where the server knows it, the call to make in
its place, points to `GET /api/v2` and says how to update the `dispatch` command. For a request of the web app these words are in `hint`, and `error` tells
the person to reload the page.

A route of `/api/v2` that goes leaves a file in `packages/envoy/internal/dispatch/routes/v2/ended/`, and a
request at it answers `410 API_ROUTE_ENDED`. Its `error` names the route that took its place, or says
that none did, and the web app's requests get their words as above.

The access log writes a line for each of the two under the route `unmatched`, whose
`address` and `user_agent` show what still sends it.
