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

Dispatch uses `ENVOY_NATS_REPLICAS` for its webhook redelivery and project-privacy buckets.
It creates the webhook redelivery bucket or raises its replica count when the sweep opens it.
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

## Configuring member administration and access answers

Set `DISPATCH_ADMINS` to a comma-separated list of lowercase emails to enable the member API for those people.
The credential must hold both `person` and `approve`.
An invalid administrator email refuses startup.
When the list is unset, an otherwise eligible member-API caller receives `403 ADMIN_REQUIRED`.
A database operator can run `envoy-dispatch member-kind <email> <full|limited>` even when `DISPATCH_ADMINS` is unset.
Either interface can register an email before its first sign-in.
The member list shows that email as not yet signed in, and the assignee picker omits it until it signs in.

Set `DISPATCH_ACCESS_ACCOUNTS` to a comma-separated list of verified service-account subjects to let them ask whether a person can see a project or what kind of member they are.
When the setting is unset, the two [access-answer routes](/legion/dispatch/reference/api/) admit no caller.
Existing routes are unchanged by leaving it unset.
This setting grants no access to other routes.

`DISPATCH_CLOSING_CONFIRMERS` declares comma-separated `stopper=subject` pairs.
Configure only `session-watch` and `store-fence`; `daemon` and `broker` cannot be configured there.
Malformed names, empty subjects and repeated stopper names refuse startup.
Only a projected service-account token verified by the configured issuer and audience can confirm a declared stopper.
A broker-issued token whose service happens to name that subject cannot confirm it.
The declaration also lets that subject read whole privacy answers.

Every switch needs `broker`, `session-watch` and `store-fence` confirmations.
It also needs the daemon's confirmation when the broker's fence reports `daemon_listed: true`.
A missing declaration for `session-watch` or `store-fence` keeps the project closing.

### Giving a project to another owner

Every project has one owner, who can change its access list, transfer ownership, or set visibility to `public` (`projects.owner`).
The HTTP API refuses a change to `private` until the private-project switch ships.
An operator gives any project to another full member with the database credential alone, with no server running if need be:

```sh
envoy-dispatch project-owner <KEY> <email>
```

It reads `DATABASE_URL`, as every other subcommand does, and makes the change in one transaction that appends `project.access_changed` with change `owner`, written by the actor `{"kind": "system", "id": "envoy-dispatch project-owner"}` (`access.SetOwner`).
Who owned the project before, and whether that person is still a member, makes no difference.
It exits 0 once the change commits, or when there is nothing to change;
2 for a key no project holds, for an email that is not a signed-in full member's, and for arguments that are not exactly a key and an email, writing nothing;
and 1 when the database or the bucket of closing and private projects cannot be opened or written.
A change of a closing or private project, or one whose former or new owner is a limited member, also writes that bucket before it commits ("The bucket of closing and private projects", below).
For it the command reads the server's own bus settings (`NATS_URLS` or `envoy.natsUrls`, the NATS credential, the reach settings and `ENVOY_NATS_REPLICAS`) and connects only once a write needs the bucket; a client connecting by an nkey seed asks the hub for no bucket and refuses the write.
With no NATS server configured such a write is refused, naming the bus, and with `DISPATCH_NATS_DISABLED=1` the command writes no bucket, as the server does.
No write clears an owner: an update that would is refused with `check_violation` (`23514`, the trigger `projects_owner_kept`), and so is an owner that is empty or not lowercase (the column's check).
Giving a project to the person who owns it already writes nothing, and the command says so.

Migration `20261116015736_project_access` gives each project its default assignee as owner where that person has signed in.
An insert that names no owner, every project create included, takes its default assignee as owner (`projects_owner_from_default`).
A project whose default assignee had never signed in when the migration ran keeps no owner, and the boot then refuses to serve (below).
Repair them before the deploy, on the release still serving: give each a default assignee who has signed in with `PUT /api/v1/projects/{key}/default-assignee`, then deploy again.
This query lists them:

```sql
select key, default_assignee from projects p
where not exists (select 1 from people where email = p.default_assignee);
```

Should a project still have no owner at boot, the boot refuses to serve while any project has none, naming each one by its key, and both repairs, and no person's email, since it writes the refusal to its log (`store.EnsureProjectOwners`, run at boot, before the server serves):
set `DISPATCH_PROJECT_OWNER_FALLBACK` to the lowercase email of a full member who has signed in, and the next boot makes that person the owner of every such project, each grant recorded as the command's is (`project.access_changed`, written by the actor `{"kind": "system", "id": "DISPATCH_PROJECT_OWNER_FALLBACK"}`);
or give each one an owner with the command above.
The boot may run before its bus connects: when the bucket does not take a closing or private project's grant, the boot leaves the project with no owner, logs `dispatch: project <KEY> is closing or private and the bucket envoy_private_projects did not take its owner, so it is left with none for the next boot` at ERROR, and refuses to serve, naming it, as above.
Give such a project an owner with the command, which connects to the bus itself.

### Registering a member or changing their kind

An operator can set a member's kind with the database credential alone, even when no server is running:

```sh
envoy-dispatch member-kind <email> <full|limited>
```

The command uses `DATABASE_URL` and the same transaction as `PUT /api/v1/members/{email}`.
It exits 0 after a successful change or if the member already has that kind, 2 for invalid arguments or a refused owner downgrade, and 1 on a database, bucket or write failure.
A change of a member's kind, and an email registered limited, also writes the limited members to the bucket of closing and private projects before it commits, so the command reads and needs the server's bus settings as `project-owner` does, and with `DISPATCH_NATS_DISABLED=1` writes no bucket.
To make an owner limited, first give each project and group the command names to another full member.
An email that has never signed in can be pre-registered as either kind.
Migration `20261128210545_people_pre_registration` lets that `people` row keep `signed_in_at` null until the first sign-in records the time without replacing the member kind.
Pre-registration neither grants a sign-in nor puts the person in the assignee picker.
The admin member list includes pre-registered rows and answers `signed_in: false` for them.
Rolled back to an image before this change, a person registered but never signed in shows in that image's assignee picker and spec form until the release runs again.

A full member can see public projects.
A limited member can see only projects they own or whose access list names them directly or through a group.
For either kind, a personal or broker token also needs each private project on its own list.

### The bucket of closing and private projects

Every Envoy listener reads which projects are closing or private, who sees each, and who is a limited member from the NATS key-value bucket `envoy_private_projects`, and holds a closing or private project's messages to the people who see it (`packages/envoy/deploy/README.md`, "Closing and private projects").
Dispatch is its only writer (`internal/dispatch/access`).
Dispatch uses the public `privatebucket.Client`, `Connection` and bounded `Handle` operations, which expose no NATS connection, JetStream context or bus handle.
A project is closing or private while its `visibility` is `private` or its `closing_since` is set.
The bucket holds one key for each such project, which names its Slack channels and the people who see it, and `limited-members`, which names each limited member with every project the person sees.
The `key-list` record names those data keys: each closing or private project's key, and `limited-members` while the bucket holds it or a member is limited.
The list names neither itself nor the generation-completeness marker `reconciled`.
A listener answers unknown for an absent key the list names.
An absent project or limitation also remains unknown while the listener lacks a required valid list or a complete current generation ([Closing and private projects](/legion/dispatch/envoy/#closing-and-private-projects)).
A valid present project or `limited-members` value still decides its own rows.
A project's key also names `private_since`, the time of the key's first put, from which the project's messages are stored in the private form: Dispatch keeps it in `projects.private_since` and writes it unchanged at each later put of the key, a put into a recreated bucket among them.

An access write that reaches a closing or private project, names a limited member directly or through a group, changes a member's kind or registers a limited member reads and writes the bucket before its transaction commits, and fails when that fails: the start of a switch to private, its end, a switch back to public, an owner change, an access list change or a group write that reaches one, a change of a member's kind and a limited member's registration.
It writes each closing or private project's key it reaches even when the value does not change, the end of a switch to private among them, and `limited-members` and the key list only when their values change.
Before the commit the key list only adds: it names each key of the committed tables and each key the write adds, and still the key of a project the write takes out of the closing or private state.
Any other access write reads and writes nothing of the bucket and needs no bus.
Dispatch's reconcile creates the bucket at `ENVOY_NATS_REPLICAS` copies even when no project is closing or private and nobody is limited.
A delete-only write, such as a switch to public, also creates a missing bucket.
A write that needs the bucket while the hub refuses it, the server connects by an nkey seed, the hub does not answer within 5 seconds, or the server's bus is not connected is answered `503 PRIVATE_BUCKET_UNAVAILABLE`, and one whose value is larger than the hub's max payload `422 PRIVATE_BUCKET_VALUE_TOO_LARGE`.
Each answers a fixed message that names no project, since a write can reach the key of a private project its caller does not see (a group's owner changes a group that another owner's private project lists), and the server logs the whole error, which names the key and, for a value too large, both sizes, at WARN (`dispatch: the bucket envoy_private_projects did not take an access write`).
A `SLACK_CHANNEL_SHARED` refusal names another project's channel only when its caller sees that project.
These refused access writes store nothing.
A switch to private's closing state refuses a Slack channel that another closing or private project lists, one its caller does not see among them, `409 SLACK_CHANNEL_SHARED`.
A switch to public deletes the project's key only after its commit, and then writes the key list without it, and a write that did not commit after it wrote the bucket writes back what the committed tables hold, the key list among them, retrying in the background until it succeeds or the process stops.
Every write takes one Postgres advisory lock and computes each value from the tables under it, so two processes, two builds of a rolling update among them, never leave a value that misses either's commit.

At its start, once its bus connects, the server makes the bucket equal to its tables while the rest of the start goes on, and then again every 15 seconds until it stops.
A run writes the key list first, repairs each missing or changed data value, and deletes stale keys other than `reconciled`.
After every successful full reconcile it writes `reconciled` last, even when the project, member and key-list values did not change.
That key holds exactly `{"reconciled_at":"<RFC 3339 UTC time>","generation":"<RFC 3339 UTC time>"}`, retaining nanoseconds.
The first time is the reconcile transaction's database time.
The second is the `Created` time of the bucket's stream.
A failed write or stale delete writes no fresh marker.
Immediately before publishing the marker, Dispatch checks the stream generation again and sends `Nats-Expected-Last-Sequence`.
That sequence check cannot distinguish a recreated stream at the same sequence, so every reader also compares the marker's generation with the current stream's `Created`.
A missing bucket returns within 15 seconds, even in a process that never saw one and in an all-public deployment.
The reconcile also repairs data and the key list after a stream purge.
A reader treats absent projects as public, and an absent `limited-members` key as nobody limited, only in a complete generation whose key-list and held-key rules permit that absence.
A one-shot reader also bounds the marker's age with `privatebucket.Complete`.
A watch following that generation uses no age bound.
Deploy the broker's bucket-reading service grants first, this release's Dispatch second, and its session and webhook listeners last.
Dispatch's own listener rolls with Dispatch and waits for that first complete reconcile.
A run the bucket does not take is logged at ERROR, naming each project and limited member it did not write, once for each run of failures, and the first run that succeeds after one is logged at INFO.
A Dispatch that connects by an nkey seed (`NATS_NKEY_SEED_FILE` or `NATS_NKEY_SEED`) makes no request for the bucket, logging `dispatch: NATS connects by an nkey seed, so the hub holds no private project and Dispatch asks for no bucket envoy_private_projects` once at start: its reconcile reads the bucket as refused, writes nothing and makes no NATS request, and every write that must put or delete a key fails `503 PRIVATE_BUCKET_UNAVAILABLE`.
A Dispatch that connects with a service token, or with no credential, keeps asking for the bucket as above.
With `DISPATCH_NATS_DISABLED=1` no listener reads a bus of the process, so no write writes the bucket (`access.NoBucket`), and the start logs `dispatch: NATS disabled, so no access write writes the bucket envoy_private_projects` once.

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

- Every write that carries a session cookie or an Identity-Aware Proxy assertion, and no `Authorization` header, answers `403` "invalid request origin", whatever its `Origin`.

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
assertion ages: they re-check the assertion they opened with every 15 seconds, and IAP gives an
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
   A `dispatch-pg` made from another image or PostgreSQL major is refused, with the commands that dump its databases and restore them into a new container on the right one.
   So is one whose server does not preload both `pg_stat_statements` and `pg_textsearch`, a stopped one created without `-c pg_textsearch.compress_segments=off`, which the script does not start, and a running one whose server reports `pg_textsearch.compress_segments` as anything but `off`: pg_textsearch 1.5.1 cannot read a compressed posting block near a segment's end.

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

Every caller of one model deployment in a Dispatch process shares one quota, which `DISPATCH_MODEL_DEPLOYMENT_QUOTAS` sets as `name=tokens_per_minute,…`.
Each call holds its prompt's estimated tokens and its whole reply bound, 32,768 tokens, before it is sent.
Dispatch does not start when the group's `_TOKENS_PER_MINUTE`, or its deployment's quota, is not more than the least a call is charged: that bound and the shortest system prompt of a rewrite or a definition.
So set well more: the group makes at most about ceiling / (bound + prompt) calls a minute.
Nor does Dispatch start when `DISPATCH_AZURE_CHAT_TOKENS_PER_MINUTE`, or the quota of the answerer's deployment, is not more than the least an answerer call is charged: its rules and its search tool, which every call sends.

The full list of settings is in [Configuration](/legion/dispatch/reference/configuration/), and the server's guide (`packages/envoy/cmd/dispatch/README.md`, "Rewrite and Define") says what each part does.

Definitions remain the requesting person's records, within their visible source ask or document.
The separately authorized writer reply and its keyed replay use reviewed owner sections, then check the source under the caller's own viewer.
The reply's update repeats source admission.
A replay also reauthorizes the intended writer through the original actor rule, because one person's key can be used by several sessions.
A failed side-question send clears its question and public writer, so definition reads name no session for an unsent question.
Exact repeats of earlier error reports still authorize the original writer from the source ask's actor (`replayDefinitionAnswer`).

A Rewrite's conversation-only side question stores internal `messages.source_project` metadata.
Replies inherit it, and every send, Retry or queued attempt checks current recipient admission and the project's current private transport.
A person's reply reads the inherited source before its transaction, so an expired listener list can refresh before transaction admission is rechecked.
Define's side-question frame follows the same admission and transport rules without storing a message or event.
Ordinary direct messages retain null source metadata and unchanged wire bytes.
Source membership does not grant conversation access: the graph node keeps its conversation parties and no project owner.
The message source condition also governs message-owned blocks, history, references, embeddings, graph tuples and events, including reads at a past time.
Ownerless message events form no outbox chain and publish no issue or project card.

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
- `architecture_import`: the import of every enabled architecture source, every 5 minutes.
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
repository to read, an architecture import with no enabled source, or a delivery reconcile with no
delivery settings and no pull request to read again. A pass that the server's shutdown cut short
records nothing either. The same reads made by a route or a command record nothing.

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
It answers in the Prometheus text format.
`envoy_dispatch_outbox_publish_failures_total` counts each destination of an event publish that
was not reached, labelled `reason`. `denied` is a publish NATS refused under the server's own
grant, `refused` one NATS refuses however often it is retried, `unanswered` a forward NATS took
whose stored copy the stream did not acknowledge - which is the whole of a forward's answer, for
every holder alike - and `failed` any other failure. A denied publish
also logs `dispatch outbox: publish event` at ERROR, naming the subject.

`envoy_dispatch_outbox_role_forwards_held_total` counts a role-routed event the outbox held
rather than sent, labelled `holder_state` with the state its holder was in: `unresponsive` for a
holder that stopped answering, `undated` for one nothing dates, `unresolved` for a claim or
session read that did not answer. A hold is a wait and not a failure - nothing was sent, the
holder keeps its claim, and the event is retried until the session answers - so it is counted
here rather than with the failures above, and its event's back-off is logged at INFO
(`dispatch outbox: event waits for its role's holder`). An event that reaches the dead-letter
threshold logs at ERROR however it was held.

A copy of a comment's mention waits until every earlier event of its issue that its recipient may
take first has been published, so the recipient takes them in order. The recipient is the
mentioned session, or, for a mention Dispatch publishes for a role no live session holds, that
role: such a copy waits behind an earlier event the outbox still owes the issue's topics, any
session, or the role itself, and, where the listener keeps the copy, the first session that holds
the role live takes the role's kept copies in the order they were kept. The wait has no limit, so
it shows. `envoy_dispatch_mention_sends_held` counts the mention sends that wait, and
`envoy_dispatch_mention_send_held_oldest_seconds` is how long the oldest of them has waited.
`envoy_dispatch_outbox_fallback_copies_held` and
`envoy_dispatch_outbox_fallback_copy_held_oldest_seconds` are the same for the copies the outbox
holds for a mention whose send did not settle. The four carry no label: an issue key is private,
and anyone who reaches the port reads this endpoint. A copy that waits a minute logs one WARN
that names the owner, the earlier event and that event's last publish error. The cause is the
earlier event's failed publish, which logs `dispatch outbox: publish event` at ERROR at each
attempt and counts in `envoy_dispatch_outbox_publish_failures_total`.

`envoy_dispatch_csp_reports_total` counts each Content-Security-Policy report that `POST /api/csp-reports` took, labelled `directive`, the directive the report names, or `other` for a name the CSP standard does not have, and `format`, `csp-report` or `reports+json`, the form the browser sent it in.
`envoy_dispatch_csp_reports_refused_total` counts each request the route refused, labelled `reason`: `too_large` for a body over 64 KiB or of more than 100 reports, `not_a_report`, `content_type`, and `rate` past the route's limit of 10 reports a second with a burst of 100, for each server process.
A refused request writes no report line, so the two together say whether the count of reports is whole.
Both labels take a fixed set of values, though anyone who reaches the route writes them.

## GitHub rate reading

Each server with the GitHub App's private key reads the App's rate counters: at start, every 10
minutes, and in the last minute before each counter reset of any installation. A reading is due 45
seconds before a reset, or at once when the reading before it ended inside that last minute. Each
reading lists the App's installations, reads first the ones in a counter's last minute, and logs
one `github_rate_reading` line for each of them to stderr. The line is JSON, though the rest of the
log is text, so a log store such as Cloud Logging keeps its fields. A reading costs each
installation one REST core call, and one more when the server lists the installation's
repositories again: at its first reading, and after GitHub no longer has the repository it read
before. It holds:

- `program` (`dispatch`), `process` (the server's host name) and `project` (empty).
- `app_id`, `app_slug`, `owner` and `installation_id`, which name the installation, and
  `installations`, how many installations the list held. The App's id and slug come from the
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
  and `ci_reconcile` (three of the loops above), `webhook_intake` (the delivery intakes), `api`
  (the API and the GitHub proxy), `rate_reading` (the reading itself) and `other` (anything
  else). `webhook_redelivery` appears only if the sweep calls GitHub with an installation's token;
  today it calls with the App's own credential alone.

A reading of an installation that has used its whole budget still carries the counters. Its reads
are sent even while the server holds back its other reads of that installation, and GitHub names
the counter in a refusal too: about 6 + 2N core calls an hour of each such installation from each
server, N being the App's installations. A secondary limit is different: GitHub asks a client to
send nothing while one holds, and may ban an integration that goes on. So once GitHub answers one
of this server's calls with an installation's token with a secondary limit, the server sends that
installation's reading nothing until the end GitHub asked for (its `Retry-After`, else a minute,
at most an hour), and the line carries the hold as its `error`. A reading that fails carries
`error` in place of the counters: for example, when GitHub refuses the installation's token, does
not answer, or a counter resets before the server reads its own-call counts. A zero-used answer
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
from. So a reading logs a line for each installation listed. A list that fails, or that holds no
installation, logs one line with its `error` and no `permissions`. A reading that fails keeps the
resets the server read before, so the reading before those resets is still taken.

GitHub counts every caller of an installation together. Its used counts are REST requests or
GraphQL points, while the server's own counts are answered calls. A GraphQL query can cost several
points, and a refused REST call can cost nothing, so subtracting the own counts does not measure
the use of the other servers or programs. A call that only the App's own credential makes, such as
the webhook redelivery sweep's, is charged to no installation and is in no count. Neither is a
call to GitHub's `GET /rate_limit` endpoint, nor an answer of `304 Not Modified`, which GitHub
does not charge. A read of a repository that is named `rate_limit` is counted.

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

A second server also costs connections, and Postgres counts them per server.
Each server opens connections up to the [pool limits](/legion/dispatch/reference/limits/) for requests and system work,
for the work it runs once across the servers, the intakes' holds and the keyword fill's hold,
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

The request pool runs every request's statements as `dispatch_app` under the caller's viewer (`store.OpenRequestPool`), sending that viewer's settings before each statement or batch in a transaction of its own and before each transaction the request opens.
It keeps connections open while idle (`requestPoolMinConns`), within its limit, so a hedged search can start its keyword read beside its meaning read.
The system pool runs migrations, background loops, settlements, the document service and its room-lock writers as the login that owns the tables.
It also serves credential resolution and `access.Resolve`, before the request has a viewer, and the API's own work marked by `store.WithSystemWork`.

Both pools have fixed sizes, declared by `store.requestPoolSize` and `store.systemPoolSize`.
The two statements of a hedged search use separate request connections under the searcher's viewer (`runHedgedMeaningSearch`).
A meaning statement that exceeds `DISPATCH_SEARCH_HEDGE_AFTER` holds two request connections until the search answers.
Only a test process with `DISPATCH_TEST_HOOKS=1` can set `DISPATCH_TEST_POOL_BUDGET`.
That budget counts request and system connections separately (`store.PoolSizes.Request` and `System`).
Opening the request pool after migration uses the same scaled plan (`store.ScaledPoolSizes`).
At the smallest budget, each of those pools has two connections, and the lease pool has five for four concurrent durable take-overs.
Only a test process with those hooks can also set `DISPATCH_TEST_POOL_IDLE` (`store.WithMaxConnIdleTime`).
It changes idle retirement and the health-check period on the system pool and every copied pool, the request pool included, without changing their sizes.
The request pool still keeps its idle floor for the two hedged reads.

There are twenty-six leased names: sixteen periodic loops, including CI reconcile, and `ci-verify`, taken only by a pass with a request to answer.
The remaining names are four durable take-overs, two fills, `parent-status-fix`, `merge-window-reconcile` and `merge-window`.
The four durables are the two delivery durables, `legion-state-events` and `legion-state-private-events`.
The lease pool reserves a connection for each name, eight more for the four durables' holds, and two for the keyword fill's hold.
`store.LeasePoolSize` lists these callers, and `store.LeaseCallers.Complete` refuses startup unless the reservations equal the pool's size.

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

### The Legion state intake

The Legion state intake reads public state events from `legion-state-events` on `notifications.legion.*.state`.
It runs whenever the process has NATS, with or without the GitHub App.

It also takes them from a second durable, `legion-state-private-events` (`bus.DispatchLegionStatePrivateDurable`), whose one filter is `private.*.notifications.legion.*.state`, the private form a closing or private project's state message is stored in.
A message of either form is keyed, counted and recorded for the project its payload names, on the project's runner of the durable it arrived on (`durableOf`).
A project's starting point runs on the durable of its form as the database holds it (`configuredForms`, `durableOfForm`): the private durable for a project that is private or closing, the public durable for every other, the same in every process.
The private durable is a durable of its own because a second filter on `legion-state-events` would change that durable's create subject, which the NATS grant of an earlier Dispatch does not hold.
Each durable keeps its own counts in the intake (`formDurable`) and has its own bus client (`dispatch-legion-intake`, `dispatch-legion-private-intake`), NATS connection, hold and three lease callers (`ReserveLeases`), so the intake reserves six connections of the lease pool and the pool holds 36 (`store.LeasePoolSize`).
A grant that refuses a take-over call of the private durable (`bus.ErrPublishDenied`) is logged `dispatch delivery: the NATS user may not use this durable; its next attempt waits a minute` at WARN, at once and then at most once a minute (`delivery.RefusedDurableLine`), and the durable tries again a minute later (`delivery.WithRefusalWait`), while `legion-state-events` keeps delivering and the start goes on.
Around a switch of the project's form, or on two processes holding one durable each, a project can have a runner on each durable for a moment, so a whole read whose snapshot is older than what the cursor already holds records nothing (`cursor.holdsPast`): no observation, no `legion_reads` row and no move of the cursor but its `last_read_started_at`, every reason the cursor owes stays owed, and the intake logs `legion intake: a whole read's snapshot is older than what the project's cursor already holds, so it is not recorded` at INFO.
The read rule takes such a read as one not made.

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
Once your sessions run such a command, do not roll Dispatch back past `b1c42d1d7d` (the first
build whose keyed layer answers that caller itself, cybermonklabs/legion#4350); fix forward instead.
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
Its delivery-rank read uses an unkeyed `POST`.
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

### Request-role row security

The migrating login needs `CREATEROLE`.
The GCP component creates `dispatch` as a Cloud SQL built-in user with `sql.NewUser` and no user type (`packages/envoy/infra/gcp/dispatch_cloud.go`).
Cloud SQL creates that login with the `CREATEROLE` attribute, as a member of `cloudsqlsuperuser`.
On PostgreSQL 16 and later, a role's creator holds `ADMIN` on it and can grant it to itself.
Migration `20261211150005_dispatch_app_role` grants the request role its table, sequence and reviewed function privileges.
Its `alter default privileges` grants SELECT, INSERT, UPDATE and DELETE on later tables, and USAGE, SELECT and UPDATE on later sequences.
Each later migration revokes those grants where its table's class requires none, including the table's owned sequences.
`TestTheRequestRoleHoldsExactlyTheGrantsOfEachClass` checks the fully migrated catalog against `RowSecurityClasses` and the reviewed function inventories, including PUBLIC's EXECUTE and a later table's default grants.
The role and policy migration headers describe their grants, locks and rollback behavior.

**Requests run as `dispatch_app`, under Postgres row security.**
A server opens two pools on its one login (`DATABASE_URL`).
The system pool (`store.Open`) runs as the login, which owns every table, so no policy applies to it.
The migrations, every separate pool, every background loop, the `/auth` routes, and each request's credential and viewer (`access.Resolve`) run on it.
The request pool (`store.OpenRequestPool`) opens after the migrations, since on a fresh database they make its role, and each of its connections runs `set role dispatch_app` when it connects.
Its open is the boot check: on one of its connections it reads the role, whether the role is a superuser or `BYPASSRLS`, and whether it owns any relation of schema `public` (`checkRequestRole`).
Unless the role is `dispatch_app`, is neither, and owns nothing, the boot stops and names the fact; otherwise it logs `dispatch: requests run under row security as the verified role`.
Every statement a request makes for its caller runs on the request pool (`api.Deps.Store`), and the system pool is `api.Deps.System`.
The request pool hands out no connection, copy or separate pool (`store.ErrRequestPoolRefuses`), since a statement sent on one would run outside the viewer's settings.
The [pool limits](/legion/dispatch/reference/limits/) give each pool's size.

**Each transaction of the request pool begins with the viewer's settings.**
A request's viewer is what `access.Resolve` answers for its caller (`model.Viewer`), and `store.WithViewer` puts it on the request's context ([Request visibility](#request-visibility)).
The first statement of each transaction sets the role and six settings, each local to the transaction:
`dispatch.viewer_sees`, the projects the viewer sees, joined with commas;
`dispatch.viewer_person`;
`dispatch.viewer_open`, false for a limited member;
`dispatch.viewer_session`;
`dispatch.viewer_private`, whether the deployment holds a private project;
and `dispatch.viewer_credential`, the request's caller, which only the going rule reads.
A statement of `Query`, `QueryRow` or `Exec`, or a batch of `SendBatch`, runs in a transaction of its own: its begin, the settings, the statement and the commit go as one pipelined round trip.
A transaction that `Begin` or `BeginTx` opens sends the settings in the round trip of its begin, and so does the read-only transaction of a read at a past time.
A context that carries no viewer is refused before any SQL (`store.ErrNoViewer`), unless it carries the mark of the server's own work (`store.WithSystemWork`), which sends the statement to the system pool as the owner.
The server marks its lifetime and the contexts of the API's background loops, and clears the mark on every request's context, so a request that lost its viewer fails rather than reading as the owner.
A read that must run under a viewer on a context taken from the lifetime, such as a live subscription's start, calls `store.RequireViewer` first.
So does a hedged search, whose meaning read and keyword read run on connections of their own beside the request that made it, so neither runs as the server's own work (`runHedgedMeaningSearch`).
One function of schema `public` reads each setting: `dispatch_viewer_sees()`, `dispatch_viewer_person()`, `dispatch_viewer_open()`, `dispatch_viewer_session()`, `dispatch_viewer_private()` and `dispatch_viewer_credential()`, with `dispatch_viewer()` for the viewer as one object and `dispatch_request_role()` for whether the statement runs as `dispatch_app` (migration `20261128165628_row_security_functions`).
The policies and the functions below read the viewer through these alone.
Each reads an unset or empty setting as its fail-closed default: no project, not open, no person, no session, a deployment that holds a private project, and no caller.
So a statement sent past the settings, on a bare connection of the request pool, reads no row of a table with a policy.
The viewer's six setting names and their reader functions are shared by the two builds of a rolling release.
Both builds' requests meet the database's same policies.
An unset setting uses its fail-closed default, which hides every project's rows.
To rename a setting or reader, add the new name first and keep the old name working.
Remove the old name only in a later release, after no running build sends or reads it.
During the rollout that introduces row security, the previous build still runs as the table owner and meets no policy.

**Each table is in one class.**
`store.RowSecurityClasses` names the class of every table of schema `public` with its reason, and `TestEveryTableIsClassedForRowSecurity` holds it to the catalog, so a table a later migration makes fails that test until it is classed.
A table of a class with a policy has row security enabled, not forced, and one policy named `viewer`, for all commands and to `public`, whose `using` and `with check` are the same three arms:
the statement does not run as `dispatch_app` (`dispatch_request_role()`);
or the viewer is open while no project is private, the fast path, which Postgres decides once per statement;
or the class's rule.
A table's owner meets no policy that is not forced, so the migrations, the system pool and the release before this one read and write every row as before.
Every other role, the read login among them, passes the first arm.
A policy names no role, so the policies are made before the role is.
`projects` reads its own key and visibility, and a rule that reaches a project asks `dispatch_sees_project(key)`: the viewer's list names the project, or the viewer is open and the project is public.
A row that belongs to another row (an issue's, a document's, a comment's, an ask's, a message's, an event's) reaches its project through that row, not through a copied project column, so no table needed a backfill, and a row the release before this one writes while both builds run passes the same rule as any other.
A session's rows, a message on no issue and a graph node of no project pass by the access package's rules for people, sessions, roles and parties instead.
A table of class N holds machinery or identity and no content of a project (`people`, `agent_tokens`, `request_keys`, `text_trees` and the loops' cursors among them): it has no policy, and row security stays off.

**Each rule runs as its owner.**
A rule past the fast path is one `security definer` function with `search_path` pinned to `pg_catalog, public`, which the policy of each table under a parent calls (`dispatch_issue_visible`, `dispatch_artifact_visible`, `dispatch_comment_visible` and the others of `20261128165628_row_security_functions`, `dispatch_pull_request_visible` of `20261201042846_row_security_commit_pull_reads`, and `dispatch_search_record_id_visible` of `20261202081226_row_security_project_controllers`).
Each id-keyed rule function looks up its parent row by key first and evaluates its visibility rule only on the row the key matches (`20261203163628_row_security_keyed_lookups`): a scalar subquery wrapped in `coalesce(..., false)` where the key is unique, and an `offset 0` barrier where the key is not unique (`document_blocks.node_id` in `dispatch_ref_visible`), so a sequential scan does not evaluate the rule on every unmatched parent row.
Postgres never inlines such a function, so a policy that reads a parent does not pull the parent's policy, and its parents', into the statement.
Written inline, a statement on a document's child table carried every policy of the issue, the document, the session rules and the item above it: about 550 KiB of cached plan a statement, 30 times the owner's, and 10 to 130 ms of planning for a read the owner plans in 0.4 ms.
The graph node rule, `dispatch_node_visible`, is plpgsql and runs only the branch of its node's kind: written as one SQL statement, each call started the subplans of every kind, about 80 µs a call where its branch costs under 10 µs.
A trigger function that writes rows of another scope runs as its owner too, the search coverage counters' among them.
`TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole` holds each function of schema `public` to a reviewed map: run as its owner, with its reason, or as its invoker.

**A policy reads only what every reader of its table may read.**
Postgres checks the privilege of each table a policy reads, even where the first arm decides.
So a role that reads a table with a policy needs `SELECT` on every table that policy reads, directly or through the policies of those tables.
Dispatch's login and the read login hold it.
But the read login holds no table `SELECT` on `people` or `agent_tokens`, only `SELECT` on each of their columns but `people.refresh_token` and `agent_tokens.token_hash`.
So a policy's condition, outside a `security definer` function, names no withheld column, no whole row of `people` or `agent_tokens`, and no table its release makes, and reaches such a table only through a function that runs as its owner.
The owner's default privileges give the read login `SELECT` on every column of a new table as soon as the owner makes it.
The next grants-maintenance run's T0 removes grants on withheld columns.
The clause about tables this release makes is deliberately stricter than production requires.
`TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed/a_reader_with_the_read_logins_grants_reads_every_policied_table_with_no_viewer` uses a deliberately stricter fixture that withholds grants on every table this release makes.
With no viewer setting, its role reads a row of every other table with a policy, and is refused on none.

**A rule that must see what the caller cannot reads as the owner.**
`store.AsOwner(ctx, tx, fn)` runs `fn` as the table owner inside a request's own transaction, so it sees the transaction's own writes and takes no second connection.
It sets the role to `none`, which falls back to the login, runs `fn`, sets `dispatch_app` back whatever `fn` answered, and rolls the transaction back unless it runs as `dispatch_app` again.
It switches nothing on a transaction that does not run as `dispatch_app`, or whose viewer is open while no project is private, where the owner reads what the request role reads.
Its callers are the rules that decide on rows of every project: the walks over parents, blockers and descendants, the refusals over open children and a parent's status, the project check of a write and its priority rules, the session ties and reached projects a request records, the events a permitted write appends on an issue its caller does not see, the citations that refuse a document's removal, the delete of a removed document's references, and the existence read of bare issue keys (`refs.Reader.Issues`).
Each answers from such a read only what the viewer sees: a hidden target answers as a missing one, and a refusal lists only the keys the viewer sees.

**A write's citations are written as the owner, inside its own write phase.**
`refs`' policy passes a reference only where the viewer sees both ends, and `graph_tuples`' a tuple only where it sees both nodes, so under the request role a write whose text cites a key nobody holds or an object its writer does not see would be refused, and an edit that drops such a citation would leave its row behind for that object's viewers.
`store.QueueAsOwner(b, queue)` queues `queue`'s statements on a write phase's batch between a switch to the owner, `set_config('role', 'none', true)`, and a switch back to `dispatch_app` that reads `current_user`, in the same pipelined batch.
`Send` decides as `AsOwner` does whether the transaction needs the switch (`switchesToOwner`), and sends neither switch where it does not.
A failure between a switch to the owner it sent and the switch back it read rolls the transaction back, so no later statement of the caller's runs as the owner.
Its callers write the rows a write derives from its own text or from the party it is made in the name of: a source's references, their stamp and their excerpts (`refs.Replacement.Queue` and `QueueWithExcerpts`, through `Replacement.queue`; `queueStamp`, `QueueRecordExcerpts`, `OweExcerpts`, `ClearExcerpts`), a block's mention and pointer tuples (`graphstore.UncausedTuple.Cited`), and the facts of the write's actor (`graphstore.UncausedTuple.ToActor`), in statements of their own while the write's other facts stay under the request role.
The facts of the write's actor are the answerer of an ask the write settles, the node of the person who answered and the `answered_by` and `decided_by` tuples to them, and the session the route's actor check accepted, its node and the `authored_by`, `alias_of` and `followed_by` its write states of it (`graphstore.PlanAuthored`, `graphstore.QueueAuthored`, the follow of an ask by its own writer).
An answer may name a person its writer does not see: the approval carry answers an open approval request in its approver's name, inside the request of whoever uploads the approved text again.
A session that a shared-token request names only in its body is seen by no viewer but its own while a project is private (`access.SessionClause`), so without the owner's section `graph_nodes`' policy refused its own node and its comment on a public issue answered 404.
On a write phase built for an open viewer while no project is private (`store.WriteBatch.ReadsEveryRow`), where `Send` sends no switch, `graphstore.QueueNodes` and `graphstore.QueueCaused` part none of those graph facts and nodes from the rest: the write's one node write and its append carry them, since a statement of their own would run as the rest run and only add a statement.
A session group's membership of that same session, which puts itself in a group or takes itself out, is written as the owner too (`delivery`'s `insertMembers` and `deleteMembers`, through `store.QueueAsOwner`); every other member a request names stays under the request role, and a member its caller does not see is refused.
Where a group write decides on that membership, it reads it as the owner too (`delivery`'s `holdsActor` and `refuseHeldSessions`), so the session takes itself out, renames a group that holds only itself, and is refused `409 SESSION_IN_GROUP` where another group holds it.
The title rule reads that session's own title as the owner too, by its id alone (`delivery`'s `actorTitle`), so a write that would leave the session outside a group named its title is refused `409 SESSION_GROUP_NAME_IS_SESSION_TITLE` while a project is private, as with every project public.
The node of the session a delivery attempt's stored row names is written the same way, once a settle of the write's own send reached it or its answer flips the attempt to sent, with that answer's `delivered_to` (`graphstore.QueueSessionRecorded`, `api`'s `queueAnsweredDelivery`).
Before each owner section keyed on a session that the request only claims, which a shared-token or personal-token request names in its body, the write asks one test as the owner (`store.ClaimedSessionHidden`, over `store.ClaimedSessionHiddenSQL`), which holds in the three cases below.
A session that the request's broker token proved is the viewer's own and is never hidden, and no session is hidden from an open viewer while no project is private.
Past those guards, the test holds in three cases: a project is private and `session_projects_filled` has no row; a `session_projects` pair of that session names a project the viewer does not see (`dispatch_sees_project`); or the session has no pair and its listener record (`route_roster_session_projects.projects`, under its id) lists such a project.
A session tied only to projects the viewer sees, or that nothing ties to a project (no pair, and no listener record or an empty list), passes.
For a viewer that is not open, the second case also hides a session whose pairs name a project she sees and a public project she does not see, which the session rule shows her: the test fails safe there.
Where the test holds, a group write that adds, removes or tests that session as a member, or whose title rule reads its title, answers `404 NOT_FOUND`, as for a hidden object, and changes nothing (`delivery.ErrSessionHidden`).
A write that only records that session as its actor answers as for a session that no row holds: it writes the session's node with `do nothing` and the facts of what it makes, such as `authored_by`, and leaves the session's title as it is (`events_session_title`).
A stale document's links that its version no longer holds are retracted by one statement that reads them itself (`graphstore.UnheldLinks`).
None of those statements returns a row, and the writer reads its references through the policies, which name nothing it does not see.
A project's create appends its `project.created` event as the owner (`api`'s `createProjectFrom`): the viewer's list is read before the project exists, so events' policy refused a limited member the event of her own new project, whose row `projects`' policy admits by its owner (`20261202234015_limited_member_own_writes`).
The merge window's reads that a request owes, rows of `pull_request_link_reads` that hold only a pull request's repository and number, are written as the owner too: an issue write's read of each pull request whose link it changes (`delivery.Attributor.QueueLinkedReads`), and a results read's head write's unpark of a parked read, its read owed for an overtaken attribution and its read owed for a refused read of GitHub (`delivery`'s `writeHeadAttributionAndLinkRead`, `oweWindowReads` and `stampRefusedWindowHead`), so the table's policy, which passes a row by its repository or by its pull request, refuses and hides none of them; none returns a row the request reads.
One caller of `store.QueueAsOwner` reads rather than writes: an issue write's read of its own issue as the owner (`api`'s `ownerIssueRead`), which goes into the write's `issue.created`, `issue.updated` or `issue.closed` record and never into its answer.
It is queued after the write's own read of that issue under its viewer, so while a project is private the two reads take one round trip of the write's transaction, where the switch to the owner, the switch back and the two reads were six statements.
`TestOwnerReadsAreTheListedRules` fails on a caller of `AsOwner`, `AsOwnerIn` or `QueueAsOwner` that its list does not name.

**An index whose condition is not leakproof keeps it through a rewrite or a function that runs as its owner.**
Under row security Postgres uses no index for a condition that calls a function that is not leakproof on a table with a policy, and only a superuser may mark a function leakproof.
In the recorded PostgreSQL 18.7 measurement, `->>`, `lower`, the cast of a uuid to text, `||`, `split_part`, `coalesce`, `@@`, `@>` and `?|` were not leakproof.
The leakproof operations were `=` of uuids and texts, `<` of integers and times, `starts_with` and `md5`.
There a GIN `@@` read of 200,000 rows took 109 ms as `dispatch_app` against 0.9 ms as the owner, and a btree index on `(payload->>'id')` or on `(lower(author->>'id'))` gave way to a parallel sequential scan, with the fast path true.
A probe of `graph_tuples` keyed by `refKey || '#' || block.id` tested the key after the policy, so an issue's create read every block tuple of the deployment: 830.9 ms against 0.31 ms as the owner, and 0.30 ms once a subquery of its own built the address.
So each request read through such an index takes one of three forms:

- A leakproof rewrite: the table's own typed column compared with the key (`c.reply_to = $1::uuid`, not `c.reply_to::text = $1`; `project_key` and `id` one by one, not joined by `||`), or the value built in a subquery behind `offset 0`.

- An owner lookup: a function that runs as its owner reads the index, keyed by values of rows the statement read under row security, and answers keys or rows that the statement reads again by key under row security ([Search under row security](#search-under-row-security)).

- Owner candidates: a function that runs as its owner reads the index, applies its table's policy itself in the policy's order, and answers keys, which the statement reads under row security ([Search under row security](#search-under-row-security)).

A lookup keeps one rule: it answers keys, or rows that the statement reads again under the caller's row security, and never hands the caller a row the caller's policy refuses; its arguments come from rows the caller read under row security; it is on the reviewed list of functions; and each of its readers is a row of `TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole`.
That test reads every index of a table with a policy whose expression, predicate or operator calls a function that is not leakproof, and holds each to the reads that use it, each with its form and an `EXPLAIN` as `dispatch_app` that must use the index, or to no request read, with the reason.
A later index of that kind fails it until it is listed.

**Two tables with content have no policy.**
`request_keys` holds a keyed write's answer: a replay needs the same `(login, idempotency_key)` primary key and the same `request_digest`, so only the login that sent that exact request gets that answer back, within 24 hours.
`text_trees` holds the display tree of a stored text: a row is found only by the sha256 of a text its reader has already read under row security.
Row security also leaves these as they were:
a unique key that clashes with a hidden row's, a project's or an issue's key;
ids and issue numbers that rise across projects;
a key written in text a viewer reads;
and an `on conflict do nothing` that meets a hidden row, which writes nothing.
It guards against a query that forgets a rule, not against SQL injection.

### Read-only database grants

A column holding a credential or its hash must be on the deployment's read-login exclusion list before production receives that column.
The owner's default privileges give the read login `SELECT` on every column of a new table from the moment the owner makes it.
The next grants-maintenance run's T0 removes grants on withheld columns.
A column not on the exclusion list is readable through that login from the first deploy of the release that adds it.

### Priority fills and restricted readers

`priority_members_fill` holds no project content (class N).
The fill runs as the server's own work on the system pool, as do the priorities read and issue listings when they check its progress record (`priorityMembersFilled`).
Each membership-fill batch is one short transaction on the system pool.
It takes `priority_members_lock`, locks the progress row `for update`, and recomputes the next 500 issues in key order (`store.PriorityMembersBatch`).
It advances the cursor and commits.
The last batch sets `done`, so concurrent processes share batches and stop once the record reads done.
Before completion, at a cut (`as_of`), and for every viewer off the fast path (`readsPriorityMembers`), priority reads use the visible walk.
For a reader that sees every row of `priority_members`, the stored and walking paths answer the same bytes (`TestThePrioritiesReadAnswersAsTheMergeBaseAnswers`).
The fields-fill record, `priority_members_fields_fill`, is class X, read only on the system pool by the boot fill and `priorityMembersFieldsFilled`.
The role migration revokes all its privileges from `dispatch_app`.
Stored membership and fields require `model.Viewer.ReadsEveryRow` through `readsPriorityMembers`, even after both fills finish.
Both the priorities read (`readPriorities`) and issue listings (`listingSource`) use stored membership only when `readsPriorityMembers` admits the viewer.
Otherwise both walk visible issues and tuples.
The visible walk counts no membership inherited only through a hidden ancestor.
It lists a visible issue under no priority only if the issue is in flight and the walk reaches no live priority.
If the walk reaches another visible live priority, the issue counts under that priority instead.

### Document indexing across versions

`refs.BlockIndexMarkingRule` is 2 and increases whenever the work a block-index pass owes changes.
`TestTheMarkingRuleNamesTheStatementsItMarksWith` pins the deciding statements' digest for each rule, so changing a statement without changing its rule fails.

## The HTTP API

Dispatch serves two versions of its API side by side. `/api/v2`, from the first `legion-envoy`
release that carries pull request #4274, is the one to call: every list answers
`{items, total, limit, offset}`, a query key a route does not
declare is refused `400 QUERY_KEY_UNKNOWN`, and every write takes an `Idempotency-Key`.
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

### Privacy generations and confirmations

Both API versions serve the privacy read and confirmation routes.
The [HTTP API reference](/legion/dispatch/reference/api/) lists their request and answer shapes.

- `GET /api/v2/projects/{key}/privacy` answers `{project, state, closing_since, confirmations, public_since, return_confirmations}`.
  Every reader of the project sees both confirmation lists whole, and declared projected-token confirmer subjects can read the answer on the system pool.
  Only proofs of the current generation appear.
  A hidden or missing project is `404 PROJECT_NOT_FOUND`.

- `PUT /api/v2/projects/{key}/privacy/confirmations/{stopper}` takes `{closing_since}`.
  Only the declared projected-token subject may confirm its stopper; the project's daemon instead uses its own proven broker session with `legion-status`.
  Every caller is refused on `broker`, which only Dispatch's successful fence call records.
  Wrong callers receive `403 CLOSING_CONFIRMER_REQUIRED`, malformed proof input `400 CLOSING_CONFIRMATION_INPUT`, and a different generation `409 CLOSING_STATE_CHANGED`.
  Accepted proofs are durable before Dispatch tries completion.

- `PUT /api/v2/projects/{key}/privacy/return-confirmations/{stopper}` takes `{public_since}`.
  Only `daemon` and `store-fence` confirm a return, with the same identities as their closing proofs.
  A stale return or a project that closed again is `409 RETURN_STATE_CHANGED`.
  A project that never closed has no public generation to confirm.

### Approve-only credentials

An approve-only token is the broker's token for a person's approve grant, spent through its proxy and never released to the box.
Dispatch serves it only on the routes named by the approve list.
`approveList` in `internal/dispatch/api/approve_policy.go` reads that list from each route's `routeDecl.ApproveOnly`.
It admits approval-request answers, document reviews and Keep, credential-request approve, deny and machine lookup, and revocations of credential grants, sign-ins, machine logins and personal tokens.
Other routes needing `approve` do not accept this token.
Those include personal-token mint and update, the member list, and writes to project access, access groups, member kind and project tokens.

### Request visibility

The [HTTP API](/legion/dispatch/reference/api/) and [HTTP API v1](/legion/dispatch/reference/api-v1/) references are generated from the route table.
They give each route's method, authentication, scopes, inputs, answers and refusals, including the access, member and personal-token routes.

**Every route runs under its caller's viewer.**
`routeHandler` mounts one layer on every row of the table, `withViewer`, inside `decideBrokerToken` and outside the prefix layer, the scope checks, the keyed layer and the handler.
It resolves the request's own caller once, reads what that caller sees on the system store (`access.Resolve`), and serves the request with that viewer on its context (`store.WithViewer`), so every statement the request makes runs as `dispatch_app` under it ([Request-role row security](#request-role-row-security)).
A caller that resolves to nobody, an anonymous request or a refused credential, is served under a viewer that sees no project, and the layer that needs a caller refuses as before.
No route opts out: `TestEveryRouteResolvesItsViewer` serves one request to every route and counts one resolution each.
A row that row security hides gets the answer a missing row gets from the same caller.
A read that finds no row takes the route's answer for a missing object, and a write whose row a policy refuses, PostgreSQL's `42501` naming a row-level security policy, answers as a missing object too.
Any other `42501` is a privilege `dispatch_app` lacks, a broken deployment rather than a missing object, so it answers `500 INTERNAL` and the log names its table (`dispatch: API handler met a privilege the request role lacks`).
A write's project check answers a target the caller does not see as a target that resolves to nothing, and `409 FOREIGN_CHILD_OPEN` and `409 PARENT_STATUS_CONFLICT` list only the keys the caller sees.
`SeesEveryProject()` selects the unchanged fast path for an open viewer while no project is private, or for an explicit full-system viewer.
Once any project is private, every HTTP viewer uses the restricted projection, including owners and people listed on every private project.
For a reader that does not see every project, each Legion board, issue or observation read collects its named issue keys into one `hiddenReferences` batch, and the issue and observation reads add their wait targets; a board card shows no wait target.
Cards, facts, admission lists, observation subjects, places and counts use that same visible population; a missing key is hidden too.
On the current board, a tree chain ends before its first hidden ancestor: no tree root, tree depth or unstarted-child count crosses that boundary.
On every restricted read, waiting reasons use the newest filtered line, and the header counts visible holders and trees; `queue_length` remains the number of Queue cards.
`p0_holders` counts visible active issues whose current resolved priority is 0, without a cap at the daemon's number, and can differ from that number until the daemon's next read.
It is 0 rather than null when a recorded admission block has no visible P0 holder, and stays null with no block.
The current wait and historical `waiting_on` use the same reference filter: a hidden or missing ask id is omitted, and a hidden or missing gate document's id and version are omitted together.
For a restricted reader, observation history rebuilds declared field kinds from their declared members, omits unknown kinds and members, and filters the lists in `admission`, including `rank.order`.
A historical `p0Holders` is always null for that reader, because no recorded input gives its historical visible count; a hidden historical tree root is null, never a replacement from the current tree.
History omits a row whose filtered value equals its filtered predecessor in the full history of the same issue and field, even before or between the requested windows.
Before the first row that value is null; null still ends a previously recorded value, including a deployment-defined `claim.<role>` string.
Restricted history reads distinct reference keys, judges them in one batch, then streams the indexed windows and keyed predecessors, counting kept rows and retaining only the requested page.
Those reads share one repeatable-read, read-only request-store transaction and its viewer; a reference the batch did not judge is hidden.
Current and historical settings use declared paths from the daemon's typed settings shape, with unknown members omitted.
`runtime.kubernetes.sandbox.canary_issues` uses the same issue sight batch, and the `projects` map keeps only entries the request's existing project-sight rule permits.
Declared maps keyed by role, GitHub owner or other names keep their entries; they are not Dispatch object references.
A reader that sees every project skips the population check and keeps the daemon's values and stored facts unchanged, including their nulls.
The daemon's snapshot and the stored facts are never rewritten for a reader.
`/auth/*` and the dashboard's files read no project's row.

### Live views

`GET /ws/live` resolves its caller's viewer at the upgrade, and its events and agent subscriptions read under it.
Its delivery and Legion views (`timeline`, `measures`, `pipeline`, `legion`, `legion_issue`) are each shared only by subscribers whose viewers have the same `deliverySightKey`.
A view's snapshot and deltas are read under that viewer.
A viewer that sees every project, as every viewer does while no project is private and no member is limited, adds nothing to the key, so all such subscribers share one view read as the server's own work.
When what the socket's caller sees moves, or only its `deliverySightKey` changes (`refreshSight`), the hub ends every delivery and Legion view the socket holds (`behind`).
The page subscribes each again, and the hub keys the new view by the sight the socket holds then.
`GET /ws/doc/{room}` reads its room under the viewer of the person its browser signed in as, so a room that person does not see answers `404` as a room nobody holds.

Each subscription is sent only what the socket's caller sees.
The socket resolves its viewer at upgrade, on every heartbeat and subscription start, and on access notifications.
It uses the process's one shared listener connection for `dispatch_access_changed` and `dispatch_session_access_changed`, not a connection per socket.
It also refreshes on relayed `project.access_changed`, `access_group.changed` and `project.created` events.
An access change keeps the socket open; when what the caller sees moves, every subscription of the socket ends with an `ended` frame, reason `behind`.
The page subscribes again on that same connection.
An events subscription is sent each relayed event the caller may read: a caller who sees every project (a full member while no project is private) is sent every event with no further read, and any other caller's batches are each read once more under its viewer (`select id from events where id = any($1)`), as is every replay.
An agent view of a session whose conversation the caller may not read answers as a session nobody holds (`{"v":1,"responding":false}`, and nothing after it), and the session is never told the caller watches it.
The session content rule (`access.SessionContentClause`), since the view relays the session's transcript, which holds whatever the session read, hides a session that acted in or reached a project the caller does not see, and one whose listener names no list unless every person tied to it sees every project.
The rule is asked again before the session's replay, before each batch of its frames and before each re-arm, and a session that turned hidden ends the view (`behind`).
A delivery view is shared only by subscribers who see the same projects, and is read under their viewer, so a pull request or an issue of a project the caller does not see is in none of its frames, and a view naming such a project or issue is refused as one naming a missing one (`PROJECT_NOT_FOUND`, `NOT_FOUND`).
Once what the caller sees moves (open, person, the projects it sees, or whether any project is private; a full member's sight of a public project as it is made does not move it), every subscription of the socket ends (`behind`), events, agent and delivery views alike, and the page subscribes each again under the new sight.
While any project is private, a delivery view ends so too when its caller comes to see a public project as it is made, since its key then names every project its caller sees.
The socket closes with 1012 on restart, 1008 when its caller stops resolving, 1013 when the hub queue fills, and 1011 when a read of what its caller sees fails, on which the page reconnects.

A read that fails before an events feed starts, or while the feed reads what a caller who does not see every project may read of a live batch, warns `dispatch: an events subscription could not …; it ends, and its page subscribes again` before the retry's wait that comes ahead of its `ended` frame.
That warning carries only the read's `error`, and the `ended` line logged after it carries the rest.
An `ended` line's reason includes `what the caller sees moved`.
For a caller who does not see every project, catch-up reads run under its viewer and count only the events it may read.
`unknown`, with no number, is a count nothing took: at the drop, at a reset or a shutdown, where what the caller sees moved, where the socket or the subscription ended before the catch-up's read, or where a read failed before it counted.
No read runs or goes on only to fill a line.

### Document sockets

The document socket's heartbeat checks only the browser credential admitted at upgrade: its sign-in cookie or IAP assertion (`api.signInStillResolves`).
A read-only token presented beside it cannot keep the socket open after that browser credential ends.
The same heartbeat checks room access with `docs.Service.StillReads`, as each access change the process hears does.
An upgrade to an unreadable room receives `404` `document not found`, just like an unknown room.
An unreadable viewer receives `503`.
On each heartbeat or `dispatch_access_changed` or `dispatch_session_access_changed` notification, the open socket checks the person's room access again.
These notifications use the process's shared listener connection.
A person who loses access receives close code `4412`.
The page reconnects, and the upgrade is refused as above.
A failed access recheck sends no close frame, so the page reads `1006` and reconnects.
A person who sees every project, a full member while none is private, reads every room, so no room re-read is needed.

### Validators and stored records

The comment lists of an issue and of a document and an issue's events take their validator of metadata, and the answer the server kept under it, only for a reader that sees every project: an open viewer while no project is private (`model.Viewer.SeesEveryProject`).
Any other reader's list masks each delivery to a session it does not see and counts an ask's backlinks only from what it sees, and that sight moves with no write the validator reads, so its list is read whole on every request and tagged as every other answer is (`sightBound`, `writeSightBoundListAnswer` in `internal/dispatch/api/list_answers.go`).
For such a reader, the `ETag` of `/api/v1`'s comment lists and of an issue's events is the quoted hex SHA-256 of the answer's own bytes and the trees, parser and build lines every list `ETag` carries (`listETag`), and the server keeps no answer for that reader.
`GET /api/v2/access/person` carries no `ETag` (`routeShape.NoETag`).

The request's transaction reads the issue and its reference changes as the table owner, regardless of the writer (`api/issue_event_fields.go`, `ownerIssueRead`).
These reads form its `issue.created`, `issue.updated` or `issue.closed` record, not its answer.
`changed` compares the owner's reads before and after the write.
The record keeps parents, blockers and priority sources that the writer cannot see.
Event feeds and the live socket mask each reader's copy, while the write's answer keeps the writer's read.

A viewer who does not read every row receives project-naming CI run-read refusal reasons rebuilt from the code and the projects visible to that viewer, never from stored prose.
For `REPOSITORY_NOT_THE_PROJECTS`, the reason says the run was not accepted for the project's unique default repository and explicitly lists only the visible projects that currently default to the recorded repository.
That rule covers refusals recorded before the viewer's read; it does not claim that the visible list names every project sharing the repository.
An open viewer with no private project receives the exact stored reason, and reasons that name no project stay unchanged for every viewer.

An issue write that adds or removes a link to a pull request leaves its head row unread after commit (`Attributor.LeaveLinkedHeadsUnread`), for the delivery reconcile.
That mark runs as the owner in a separate transaction, so it marks a head row the writer cannot see too.

### Stops and sessions

A stop's answer names only the messages the caller sees: it leaves out a message the caller does not see as one that does not exist, and nothing in it counts such a message.
The session is the authority on its own queue, so its withdrawal of such a message is recorded too, a late answer's included.
The stop's own transaction takes the locks of the named messages that have an attempt to the session and of their issues, reads and marks the latest attempt of each such message to the session and appends its `message.withdrawn`, in its own project with the caller as actor, as the table owner, keyed only by the IDs the session named and the session the caller may stop.
That receipt's actor names no session of the caller's, even when the caller's credential proved one, so it records no session of the caller's as one that acted in a project the caller does not see: such a session stays in the caller's agents list, and the receipt shows it to none of that project's limited members.
The events policy judges every read of that receipt.
A session the caller does not see answers as no responder does, and Dispatch sends it no stop request ([Session access and withheld sends](#session-access-and-withheld-sends)).
Session message reads answer only the sessions the caller sees (`access.SessionClause`): a session the caller cannot see gets no row, as one with no record gets none.
The `dispatch: agent stop` log's `withdrawn_recorded` counts every recorded withdrawal, including messages the caller cannot see.
`withdrawn_skipped` counts IDs for which no withdrawal was recorded.

### Session model switches

A person's own Send or Aside on no issue and no broadcast copy, with no agent acting for them, is a switch if its entire body is one `/model <value>` or `/effort <value>` line.
`model.IsSessionSwitch` in `internal/dispatch/model/session_switch.go` decides this shape.
Every send of that shape requests `connected_only`, whatever the request or stored attempt says (`deliverMessageWith`).
This includes Retry, Use Aside instead, resume and a switch an earlier release stored without the flag.
A stopped session refuses the switch, recording `the session is stopped`, rather than applying it at an unknown later time.
Issue messages, mentions, broadcast copies, BTW, session-authored messages and messages an agent wrote for a person are cards and change no model.
Other messages, including BTW and messages an agent wrote for a person, use the stored flag to decide whether a stopped session may queue them.
Tabs opened before the rollout need no reload: the server enforces this rule even when the tab omits `connected_only`.

### Personal tokens and members

Personal-token metadata lists the caller's tokens, including revoked and read-only tokens, with their scopes and visible project keys.
The owner's browser also receives `projects_hidden: true` if the response omits any project keys.
A mint returns its plaintext only once.
The `projects` list defaults to `[]`.
Dispatch sorts and deduplicates the list and refuses more than 16 distinct keys or any key the minting credential cannot see (`400 TOKEN_PROJECTS_INPUT`).
The same rule applies to read-only tokens.
The list limits private-project access, not access to public projects the token's person can see.
An update may replace the scopes, the project list, or both; an omitted field stays the same, and `projects: []` clears the project list.
If both fields are absent, the response is `400 TOKEN_SCOPES_INPUT`.
A read-only token can change its projects but not its scopes, and a token that writes cannot add `read` (`400 TOKEN_SCOPES_INPUT`).
A personal token cannot edit a token whose current list includes a project the caller cannot see, even to replace or clear that list.
Dispatch refuses with `400 TOKEN_PROJECTS_INPUT` without naming any project in the current list.
A supplied key that the caller cannot see gets the same refusal as a nonexistent key.
Only a key supplied in the request can appear in a project refusal.
A browser can edit its own token's scopes without naming hidden projects, and the response omits those keys and sets `projects_hidden: true`.
Revocation revokes the whole token, a token that writes or a read-only one, and a repeat on the caller's already revoked token still returns `204`.
The `BROWSER_SIGN_IN_REQUIRED` refusal applies to mint and update, not revocation.

Dispatch stores only personal tokens in these token tables.
The broker checks a person's requested projects against the project access answer before minting.
Its tokens live 15 minutes by default.
Removing the person's access stops the broker from minting new tokens for that project once it sees the change.
Dispatch checks the person's current access when the token is used.
For a broker token acting for no person, its project selection comes from the broker's exchange settings, not a person's access answer.
A personless entry in `BROKER_EXCHANGE_ACCOUNTS` names no project, while a job entry in `BROKER_EXCHANGE_JOB_ACCOUNTS` can supply one.
The source type is `AccountEntry` in `packages/envoy/internal/cipher/exchange/exchange.go`.

The default assignee of a new project becomes its owner, so a limited default assignee is `400 OWNER_NOT_ALLOWED`.
A request to make a project or group owner limited is `409 MEMBER_OWNS`.
The refusal names visible projects and counts projects the caller cannot see.
It names groups for callers who can list them and counts the groups for other callers.
Give each project and group to another full member before changing the member to limited.
An administrator can pre-register an email without signing that person in; the assignee picker's signed-in users list excludes these people.
The access answer reports a login with no member row as `none` and evaluates it as full.
The person access answer returns `{person, member_kind, as_of, held}`, always with `held: false`, and no project list.
The browser's caller-introspection answer includes `admin` and `member_kind`; the agent's includes its credential's `project_scope`.
The route declarations document these shapes and their refusals in the generated API references.
A personal token's project list is not part of the single-project write check.
Its current access is its viewer's (`access.Resolve`), enforced by row security on every request.

### GitHub repository visibility

Without GitHub App credentials, the server starts, every repository proxy read answers `503 GITHUB_TOKEN_UNAVAILABLE`, and saving an architecture source answers `409 SOURCE_ACCESS` naming the missing key.

The proxy reads a repository only for a person who may see it (`dispatch_repo_visible` of the name in lower case, asked under the person's viewer): an issue of a project the person sees resolves to it (the issue's own repository, an ancestor's in the same project, or the project's default repository), or no issue of any project resolves to it and the person is a full member.
Any other repository answers exactly as one the App is not installed on, `503 GITHUB_TOKEN_UNAVAILABLE`, or `503 GITHUB_RATE_LIMITED` while a limit is in force on the App, and GitHub is sent nothing for it: no installation lookup, no token mint, no read.
While a project is private, or for a limited member, a read is held to the repository its path names: a GitHub redirect anywhere else (GitHub answers an old name of a renamed or transferred repository with one) is not followed, and answers as a repository the App is not installed on.
With no private project and no limited member, every repository is read, and every redirect followed, as before a project could be private.
A read held to its repository shares kept answers, shared requests and the remembered repositories with no installation only with other held reads, so a held read is never answered with what a read that followed a redirect got.
The method, path, repository gate and repository token checks run before any kept answer is served.

### Session access and withheld sends

Each item below names an answer a write or a read about a session can get, then its meaning.

- `403 SESSION_OUTSIDE_PROJECT`

  A write would give a session work of a project, or send it one of the project's items, and that session does not see the project (`internal/dispatch/api/session_sight.go`):
  a `route` of `session:<id>` on an issue (`PATCH /api/v1/issues/{key}`, `PATCH /api/v2/issues/{key}`);
  a session put on an ask's followers (`PUT /api/v1/asks/{id}/followers/{session_id}`, `PUT /api/v2/asks/{id}/followers/{session_id}`);
  a claim in a session's name (`POST /api/v1/issues/{key}/claim`, `PUT /api/v2/issues/{key}/claim`);
  a comment's mention of a session, or of a role whose holder the listener names, on an issue or a document (`POST /api/v1/issues/{key}/comments`, `POST /api/v1/artifacts/{id}/comments` and their `/api/v2` successors);
  and an issue message whose `target` is a session or a role whose holder is a session, or a person's reply that inherits its thread root's session (`POST /api/v1/issues/{key}/messages`, `POST /api/v2/issues/{key}/messages`).
  A session sees a project when every person it is tied to sees the project and, while the project is private, its token's project list names it (`access.SessionSeesProjectClause`): the list the listener records for the session, else the list of the latest-expiring broker-issued token that proved the session, expired since or not, which Dispatch records for every such token whose introspection answer names an expiry (`session_token_projects`), one that names a service and no person included.
  A session with neither list, such as one that never presented a broker-issued token and that the listener does not list, sees only the public projects.
  The message names the session, the project and what proves a session's sight of it; nothing of the write is stored and nothing is sent.
  Each such write is on an issue, an ask or a document the writer reads, read as the writer reads it, so the project it names is one the writer sees; one the writer does not see gets the route's answer for one that does not exist.
  Only a session the writer sees (`access.SessionClause`, the rule `GET /api/v1/agents` keeps) is refused: a session the writer cannot see is refused nothing, since a refusal would show the writer that it exists, and the write is made and its sends are judged when they are made, as below.
  Where the verdict rests on the session's token list and the stored listener record has expired, Dispatch asks the listener again first; when the listener does not answer, the write is `503 ENVOY_UNAVAILABLE`, naming the session and the project, and nothing is written.
  With no private project and no limited member every session sees every project, so no write is refused and the listener is not asked.
  A mention's or a message's later send, by its sender's lane, a Retry or the delivery sweep, the send to a role's holder the send's resolution names (a reply that takes its thread's role target, a message to a role nobody held when it was written), and the copy Dispatch queues for a session no listener knows, go only to a session that sees the project:
  any other attempt settles failed with a reason that starts `withheld: `, which no later try outlasts;
  a send whose session's sight Dispatch could not read sends nothing and is tried again, and settles under `sight unread: `, or under `envoy listener: ` when the listener did not answer a read of the expired record, only once its tries have run out.
  A mention of or a message to a role no live session holds, which Dispatch publishes for the role's next holder where the role's lookup says its project answers ([Topics and subscriptions](/legion/dispatch/envoy/#topics-and-subscriptions)), names no session whose sight a send could judge.
  A closing or private project (the post's issue's or document's, or, for a message on no issue, the project whose text it carries) requires private transport, which a role publish cannot select.
  For a post of a project, private visibility or a person's limited membership can also cause a session-sight refusal.
  Either reason withholds the publish: the attempt stays pending until a session holds the role, and the delivery sweep then sends it to that session, judged as above, or fails it with the listener's no-holder answer once an hour passes with none.
  A post with no project is published as before.

  The outbox applies this same rule to every event copy bound for a session, including role-holder forwards and held fallback copies.
  It records nothing for a copy it withholds.

- `no live session` for a session the reader does not see

  A delivery to a session the reader does not see (`access.SessionClause`, the rule `GET /api/v1/agents` keeps) reads as one to a session id that does not exist (`internal/dispatch/api/delivery_sight.go`):
  on every route that reads a mention's or a message's delivery, in every event read and live-event frame, and on `GET /api/v1/agents/{session_id}/answers` and `GET /api/v2/agents/{session_id}/answers`.
  Such a mention or message fails `no live session <id>`, or reads queued, as a send to such an id does, and names no title, mode or pin of the session, while the send and the stored attempt keep their true state.
  Nothing accepts or withdraws such a message: neither its `message.accepted` nor its `message.withdrawn` is read, nor the `withdrawn_at` of its attempt.
  A stop of such a session's turn (`POST /api/v1/agents/{session_id}/interrupts`, `POST /api/v2/agents/{session_id}/interrupts`) answers `409 AGENT_NO_ANSWER`, as a stop of such an id does, and Dispatch sends the session no stop request.
  A mention of or a message to a role whose holder the reader does not see reads as one to a role nobody holds.
  A broadcast (`POST /api/v1/broadcasts`, `POST /api/v2/broadcasts`) lists a session its writer does not see under `excluded`, with the reason `no live session` and no title, as it lists an id no session store holds, and sends it nothing.
  `GET /api/v1/comments/{id}/followers` and `GET /api/v2/comments/{id}/followers` leave such a session out of a comment thread's followers, whichever way it follows the thread: as one of its writers, through a document's or the issue spec's credit, or by its own follow.

- `no live session` for a session the reader does not see, as an actor, an act, a role holder or a claim's holder

  An actor of a session the reader does not see reads as one of a session id that does not exist (`internal/dispatch/api/session_actor_sight.go`), in every answer of both API versions, in every event feed and live-event frame, and in the frames Dispatch sends a session itself:
  it is exactly `{"kind":"session","id":"<id>"}`, with no `origin` (`session_title`, `host`, `machine`, `cwd`, `tmux`, `pane`), `owner`, `service`, `project`, `act` or `proven`, and an `act` that names such a session is exactly `{"session":"<id>"}`.
  The object, event or claim that carries it stays readable, and so does every field of an actor or act of a session the reader sees.
  This covers an event's `actor` and each actor, act and role holder its payload holds where the event contracts place one (`packages/contracts/fixtures/dispatch-event-actors.json`), a reply's quote of a deleted post among them.
  `GET /api/v1/issues/{key}/role-holders`, `GET /api/v2/issues/{key}/role-holder-set` and each `issue.role_holders_changed` event leave such a session out of their holder lists, while the stored set and every role-holder write answer stay whole.
  A `409 ISSUE_CLAIMED`, a `409 CLAIM_CONTENDED` and an unconfigured-listener `503 ENVOY_UNAVAILABLE` whose holder is such a session name it by kind and id alone, with no title.
  Fresh refusals use typed `holderWords`; a keyed replay rebuilds its wording from the kept claim with `unseenKeptRefusal`, without cutting text out of the kept words.
  A fresh or replayed hidden `ISSUE_CLAIMED` keeps the claim time and the caller's available action, but no listener liveness, last-seen time or takeable-at time.
  Visible and all-public wording, the stored claim and the key's stored bytes stay unchanged.

- `no live session` for a session the reader does not see, in subscriber pages, keyed writes, tags and delivery frames

  `GET /api/v1/issues/{key}/subscribers`, `GET /api/v1/artifacts/{id}/subscribers` and their `/api/v2` pages keep every matching persisted interest.
  A hidden session reads as an id that neither the listener's registry nor its heartbeat cache knows.
  Its `last_seen` is the interest's `updated_at`, used before sorting.
  Its `title` is empty, `live` is false and `state` is absent.
  Its `topics`, `removable`, `via` and stored interest remain unchanged.
  A keyed write keeps the unreduced answer and sends a reduced copy only when the reader's sight changes it.
  The 1 MiB keep limit applies to the unreduced answer; above it, the reduced bytes pass through and the key keeps only the status.
  The unreduced encoding enters only a bounded retention writer, never the client.
  The reduced encoding writes through once the limit is crossed, without another whole-response buffer.
  A replay reduces the answer for its own reader without changing the key's row, including the stored advice kept beside a fresh resource.
  A restricted reader's `GET /api/v1/reference-targets` and `GET /api/v2/reference-targets` go out under a tag of the reduced bytes, and an issue's references hash the reduced answer, so a held tag answers `304` only while the reader's answer is unchanged.
  With no private project and no limited member every reader sees every session: every answer, tag and `304` is as before.
  API delivery frames add no statement: each try's existing claim statement reads both global facts through the read-only owner-run `dispatch_delivery_frame_limits` function, with `search_path` pinned, and passes that pair only to its own frame (`deliverymask.NewReadersWithLimits`).
  This includes a session-authored issue mention and a direct message to another session.
  A retry, and each try of the unknown-session queue, reads a fresh pair in its own claim; no sender, broadcast worker or process shares one with another try.
  A failed fact read sends nothing and follows the existing `sight unread: ` retry, rather than recording a lost claim or allowing an unjudged frame.
  Stored events, attempts and unmasked frame bytes stay unchanged.

### Search under row security

**A keyword match is an owner-run candidate function's.**
A request runs as `dispatch_app` under row security ([Request-role row security](#request-role-row-security)).
PostgreSQL uses no index for a condition that is not leakproof on a table with a policy: `@@`, `?|` and `@>` are none, so testing the match as the request role would read the whole table.
The GIN-matched reads of migration `20261129015910_search_candidates` take their matches from functions that run as their owner, read the index, apply the table's policy themselves (the fast path of an open viewer while no project is private first, then the rule function the policy calls: `dispatch_sees_project` for issues and the keyword table, `dispatch_issue_or_document_visible` for comments and asks, `dispatch_message_row_visible` for messages, `dispatch_artifact_row_visible` for documents and `dispatch_event_row_visible` for events), and answer keys alone:
`dispatch_issue_matches`, `dispatch_comment_matches`, `dispatch_ask_matches`, `dispatch_issue_message_matches` and `dispatch_document_matches` for the related-item check's keyword arms and its probe of unknown words, `dispatch_document_matches` for the document arm of a search at a past time, and `dispatch_issue_matches` and `dispatch_document_matches` for the near-copy gate's scoring, each narrowed by the project the read narrows by (`''` for every project; a read of several projects passes `''` and narrows the keys it gets back);
`dispatch_text_version_matches` for the keyword table at a past time, the versions begun by the cut;
`dispatch_open_approval_asks` for the open approval requests a document's read shows;
and `dispatch_person_words_to` for the events a session's answers read takes from its topic, with `dispatch_person_words_to_at_cut` for that read at a past time, which bounds the index read by the cut as the events shadow bounds the statement's own read, since the function reads `public.events`, which no shadow replaces.
The statement then reads each row by its key under row security and ranks, filters and shows that row, so a row it answers passes both rules.
Because the function's rule is the policy's own, a limit or a page over the keys counts no row the viewer cannot read and loses none it can, and the read under row security is what hides.

A search of the present reads `search_items`, a class-X projection on which `dispatch_app` has no table privilege, through the owner-run `dispatch_bm25_candidates`, `dispatch_bm25_matches` and `dispatch_bm25_item_matches` of migration `20261211145959_bm25_candidates`.
They apply each kind's item visibility function and the caller's transaction viewer; the candidate and count bodies apply visibility before every limit and count, including the few-name threshold and its CTID selection.
The candidate function returns only keys, list/rank and cached `written_at`, never cached text or names.
The statement reads each original item by primary key under row security, calls `dispatch_bm25_matches` for its capped count, and uses `dispatch_bm25_item_matches` for keyed match tests of meaning candidates and unmatched fused hits.
The owner-only, invoker `dispatch_bm25_sql` renders quoted typed inputs for the candidate and count functions; it accepts no SQL, executes no statement and cannot be called by the request role.

A caller that is not `dispatch_app` - the system pool, the release before this one and the read login - reads every match, as every policy passes it; a function runs as its owner, so it reads its caller's role from the `role` setting, which `set role`, the request pool's settings statement and `store.AsOwner` write.
`TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole` holds each read to its index, the statement's plan to the function and the function's body to the index, and search's plan tests read their statements as the request role runs them.
The meaning leg's order by distance keeps `embeddings_cosine` under row security as it stands.
The joins around the matches keep their keys under row security as well, where PostgreSQL proves none of `split_part`, the cast to uuid, `||` or `coalesce` leakproof: a meaning arm joins its window's item on the uuid read out of the window's id as a column of its own, the page reads each item's text and its covered block's node through a subquery that takes the cast once, and the ask arms join an ask's document by a `case` over its two document columns; at a past time, where the asks shadow reads the block's document out of the ask's events, the ask arms and the page join it on that `case` taken in a subquery of its own, and the related-item check's document frequencies join it by the `case` too.
Each candidate function is declared at 10 rows, except the keyed `dispatch_bm25_item_matches` at one row, so the statement over it is costed for the few matches a word has, rather than the thousand a set-returning function is taken to answer.
The related-item check's keyword arms and search's keyword table at a past time (`text_matched`) take each function's matches in a `materialized` CTE of their own, run once for the statement, and join the arm's table to those keys; the near-copy gate's scoring takes each term's the same way (`matchedOnce`, `matchedOnceWith`, `duplicateScoreQuery`).
Called in an arm's `from` list beside its tables, the function's place among the joins is the planner's, and on a misjudged count of the table's rows the planner puts the table outside a nested loop and calls the function once for each row; a `materialized` CTE runs once, whatever order the joins take.
While a project is private, `TestTheNearCopyGatesDocumentMatchesStayNearTheFastPathWhileAProjectIsPrivate` bounds near-copy scoring to four times fast-path buffers.
It checks that bound at 100 and 400 identical specs.
The session answers read takes one more function of that migration, a lookup by keys it read rather than a candidate step: `dispatch_ask_answered_events` answers the `ask.answered` events of the asks the read's own events name, by the ask's id in their payload (`events_ask_payload_id`, whose `->>` is not leakproof).
It applies no rule, since it is given only ids of events the read took under row security, and the statement reads each event it answers by key under row security.
That read joins each item on its primary key through the uuid its source's id names, taken in a subquery of its own, not on the item's id cast to text.

**A lookup by a key the caller read runs as its owner too.**
Some reads key an index by a value they took from a row they read: the events of an ask by the id in their payload, the asks and comments anchored to a document, a document's block links to a target, a session's asks, the meaning search windows of an item, a pull request head by its repository without case.
Such an index's condition is not leakproof either (`->>`, `lower`, the cast of a uuid to text), so each such read takes an owner lookup: a function that runs as its owner reads the index, given only values of rows the statement read under row security, and answers keys or rows that the statement reads again by key under row security.
A lookup applies no rule of its own where its key gives the rows, since an event of an ask the viewer reads is that ask's own, and a row it answers that the viewer may not read is no row of the statement.
Where no row gives the key, as for a person's own words by their login, a session's newest event or the failed message deliveries a session reported, the lookup applies its table's policy itself, as a candidate function does.
Migrations `20261129182417_owner_lookups`, `20261203222830_owner_lookups_item_index`, `20261129170856_ask_edit_events`, `20261129165558_block_refs_by_source`, `20261129152640_graph_edges_leakproof_arms` and `20261207104620_owner_candidates_session_failed_deliveries` make them.
Their headers state each lookup's rule, and [Request-role row security](#request-role-row-security) preserves the recorded PostgreSQL measurements.
The search-record read uses owner reads of `search_records` and `search_opened_hits` under its own `searchRecordSeenSQL` rule.
The sweep deletes those records on the system pool.

### Search coverage

The coverage report reads kept counts, not the rows counted, so a call's work does not grow with the corpus (`embedqueue`'s `coverageRead`).
Migrations `20261124011834_search_coverage_counts` and `20261128230939_search_coverage_project_counts` define them.
Each count's class is its kind, model, matched status and dead status, narrowed by project.
An item with no project uses `project_key = ''`.
`search_coverage_project_counts` holds the base.
Each write statement on `embeddings`, `issues`, `artifacts`, `artifact_versions`, `components`, `check_results` or `handoffs` writes one delta per changed class and project through its triggers, in its own transaction.
These go to `search_coverage_project_deltas`, not a counter row contended by every writer.
The report uses the request store and sums only projects its viewer sees.
Counts for items with no project pass only an open viewer.
Its session count comes from `route_roster` rows visible to the caller, counting only session entries the caller may read (`access.SessionClause`).
When `search_coverage_project_filled` has no row, the counts loop's first run fills the new tables.
Until completion, the route answers `503 SEARCH_COVERAGE_NOT_FILLED`.
The migration header records the original tables' two-build and rollback behavior.

### Reads at a past time

**A read at a cut takes the caller's viewer.**
On the request pool each read-only transaction of a read at a cut begins with the viewer's settings ([Request-role row security](#request-role-row-security)), so it sees only what the viewer sees now.
Each shadow reads its table's present rows under row security, and finds each row's events at the cut through a function that runs as its owner, given that row's key alone (migrations `20261129182417_owner_lookups` and `20261203222830_owner_lookups_item_index`): the events of a row the viewer reads are that row's own, and a read of `events` by an id in its payload keeps its index only as the owner.
`TestEveryShadowKeepsTheViewer` fails on a shadow that reads rows of another scope with no key the viewer read.
A meaning search at a cut reads an item that did not change after the cut from its present row, and an item that did from its shadow, each under the viewer's row security on the request pool, and tests the change through an owner lookup given the present row's id (`asof.AskUnchangedAfter`, `asof.CommentUnchangedAfter`, `asof.MessageUnchangedAfter`); its walk reads the windows under row security too, so a search at a cut naming a private project the viewer does not see walks none of its windows, and answers as a search naming a project nobody holds.

Each bound statement must be a read: `asof.Bind` refuses others, and the pool refuses handed-out connections and copies at a cut (`RefusedAtCutError`).
The pool uses read-only transactions, so PostgreSQL also refuses a read that calls a writer such as `nextval`.
Present visibility still governs graph nodes, which keep no history (`refs.VisibleKind`, `refs.VisibleKindKeyed`, `refs.VisibleEnd`).
The cut's comment search uses `VisibleKindKeyed`.
It preserves the author and missing-node rules, with `(kind, id)` as `Index Cond` on `graph_nodes_pkey`.
The author rule runs after the node's row-security policy, so keyed lookup changes no viewer's answer.
The search reads the keyword fill's reach on the system store, without a cut.
That reach is machinery, not project content: a viewer unable to see the newest event must not be refused a cut already filled.
Rows still pass the caller's viewer, and keyword matches use the policy-applying `dispatch_text_version_matches` candidate function.

### Answer streams

While any project is private, every non-empty project key meets the request-role project rule, including keys with no project.
A person's missing-project and hidden-project questions both answer `404 NOT_FOUND`.
Only an empty-project question uses the author-only rule.
The all-public fast path keeps its previous answers.
Before every emitted frame, including an ending, the detached answerer resolves its original caller's viewer on the system pool.
That adds one resolution read per frame, while the frame remains a request-role transaction.
A run recorded for a missing key while all projects were public becomes unreadable after a private turn.
Its stream and writes under its run header answer `404 GOING_REQUEST_NOT_FOUND`, like a run never recorded, and the answerer stores no later frame.

### Route test stores

Every test server of `internal/dispatch/api` runs on the stores production runs on: `testDeps(t, database)` answers the request store of the test's database as `Store` (`storetest.Request`, whose statements run as `dispatch_app` under the viewer each context carries) and the database itself as `System`.
So each existing test of a route runs every statement under its caller's viewer, writes included, and the other packages whose tests build the API's dependencies take their request store from `storetest.Request` the same way.
A test that serves a handler with no route table wraps it in `viewed`, the `withViewer` that production mounts, and one that calls a method with a bare context gives it the viewer its caller has (`store.WithViewer`, with `personViewer` or `asPerson` for a signed-in person) or, for a background loop, the mark of the server's own work (`store.WithSystemWork`).
`storetest.RequestAsOwner` is the same request store run as the owner, for the baseline server of `TestAllPublicDeploymentUnchanged` alone.
