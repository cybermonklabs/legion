---
title: Operating the broker
description: Running the Secrets Broker - its configuration, its Postgres and secret-store dependencies, Dispatch's connection to it, health, logs, metrics and the audit record.
sidebar:
  order: 3
---

The broker is a stateless HTTP process, and a deployment may run more than one of them behind one
address ([Running more than one pod](#running-more-than-one-pod)). Everything it knows lives in
Postgres; it reads who may have which secret, and the secrets' values, from its secret store, AWS
Secrets Manager or Google Cloud Secret Manager, and it starts nothing else.

## What to run

The broker ships as `envoy-broker` in `ghcr.io/cybermonklabs/legion/envoy:<commit>`. Run it with
`--entrypoint envoy-broker`; the image's default entrypoint starts the Envoy listener.
`.github/workflows/release.yaml` releases from a push to `main`.
`.github/workflows/release-envoy-listener.yaml` publishes and attests the image.
A newer push can replace a pending release before it builds, so a commit on `main` may have no image tag.
Pin by digest and verify the Listener's attestation as [Running Dispatch](/legion/dispatch/running-dispatch/)
shows. To build it yourself:

```sh
cd packages/envoy
go build -o envoy-broker ./cmd/cipherd
```

It takes no flags (it refuses any flag it is given) and reads all of its configuration from the
environment. The [configuration reference](/legion/broker/reference/config/), generated from the
loader, lists every variable with its default and accepted values. A minimal production
configuration is:

```sh
BROKER_LISTEN_ADDR=0.0.0.0:13380
BROKER_PUBLIC_URL=https://secrets.internal.example
BROKER_MACHINE_LOGIN_URL=https://dispatch.internal.example/credentials/machine
BROKER_DATABASE_URL='postgres://broker:<password>@db.internal.example:5432/broker'
BROKER_K8S_OIDC_ISSUER=first=https://<first cluster's issuer>,second=https://<second cluster's issuer>
BROKER_K8S_OIDC_AUDIENCE=legion-broker
BROKER_API_ACCOUNTS=dispatch=system:serviceaccount:example-ns:example-dispatch=first
BROKER_SIGNIN_ISSUER=https://accounts.google.com
BROKER_SIGNIN_CLIENT_ID=<client id>.apps.googleusercontent.com
BROKER_SIGNIN_CLIENT_SECRET_FILE=/var/run/secrets/broker-signin/client-secret
BROKER_SIGNIN_DOMAIN=example.com
BROKER_SECRETS_PREFIX=production/agent-secrets/
BROKER_SECRETS_KMS_KEY_ARN=arn:aws:kms:<region>:<account>:key/<key id>
AWS_REGION=<region>
```

`BROKER_MACHINE_LOGIN_URL` is the page where a person types a machine login's code, Dispatch's
`/credentials/machine`. It is optional. With it, the device authorization grant's
`verification_uri` names that page, so a machine shows its person where to go. Without it there is
no device grant at all: `POST /v1/oauth/device_authorization` is not mounted and answers `404`,
and the broker's authorization server metadata leaves the device code out of
`grant_types_supported`, which is how Dispatch knows to serve no machine-code page. Everything
else the OAuth provider serves — the token endpoint, the RFC 8693 token exchange, introspection
and revocation — is served either way. Leave it unset in a deployment where every machine holds a
cloud identity and nobody ever types a code. The boot line says which of the two this broker is:
`machine login device grant state=on verification_uri=…`, or `state=off` naming the unset
variable.

`BROKER_DISPATCH_SIGNIN=on` lets a device login name the OAuth scope `dispatch`: a Dispatch
sign-in, which a person approves on Dispatch's machine-login page with the Dispatch scopes they
tick, and which enrolls no session and reads no secret. The broker's metadata then names
`dispatch` in `scopes_supported`, which is how Dispatch knows to offer a sign-in's guidance.
Unset or blank, it is off: every step of a Dispatch sign-in is refused `DISPATCH_SIGNIN_OFF`,
"this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off" — its device
authorization, its approval, its device code grant, its refresh and its trade — so turning it off
stops every sign-in until it is turned on again. A denial is still decided, since it grants
nothing, and every machine login is served as before. Any other value refuses the start, and so
does `on` without `BROKER_MACHINE_LOGIN_URL`. The boot line says which this broker is: `Dispatch
sign-in state=on`, or `state=off`.

Each Dispatch sign-in is a principal of its own, `consented:<person>:<sign-in>`, where the sign-in
is the launcher credential its approval minted. The broker holds a session name to one principal,
so a sign-in is refused, `invalid_grant`, any session name its person's machine login, dev box
session or other sign-in has written under in the last 90 days. The Envoy listener passes no
handover between two sign-ins' sessions: a session of one that names a session of another as the
one it replaces takes none of its unread messages. A role goes to whichever session claims it
last, with the unread messages sent for that role, as for any session. A refresh keeps the
credential, so a sign-in keeps its names for as long as it lives.

A sign-in's scopes never change, so any new sign-in is a new principal: one made after a revoke
or a lapse, and one made to hold other scopes, alike. The old sign-in holds every session name it
wrote under until 90 days after its last token's expiry, and every hosted session trades under its
own session id. So after any new sign-in, a scope change included, the session starts as a new
session, with a new session id, and does not continue the session before it.

Turn it on only once every broker replica runs a build that reads it: a replica from before it
would decide and trade a Dispatch sign-in as a machine login, which reads its person's secrets.
Rolling back below that build is four steps, in this order:

1. Unset `BROKER_DISPATCH_SIGNIN` on every replica and let that roll finish. From then no replica
   approves, refreshes or trades a Dispatch sign-in.
2. Let the sign-ins still pending expire — the pending lifetime, 15 minutes — which step 1 makes
   final, since no replica can approve one.
3. Run `envoy-broker revoke-dispatch-signins` ([Running a subcommand](#running-a-subcommand) says
   where). The broker revokes every launcher credential whose `dispatch_scopes` is not null itself
   — every Dispatch sign-in, the expired ones among them — under its own actor
   `broker:revoke-dispatch-signins`, which ends the tokens each issued, and prints how many it
   revoked:

   ```text
   revoke-dispatch-signins: revoked 2 Dispatch sign-ins
   ```

   It exits 0 when it revoked every live sign-in, none included, and 1 after a failure. A failure
   once the database is open prints that line first, with how many it revoked before the failure,
   and then the error; one before it opens the database, such as a `BROKER_DATABASE_URL` it cannot
   load or a database it cannot reach, prints only the error (`revokeDispatchSignIns` in
   `packages/envoy/cmd/cipherd/revoke_dispatch_signins.go`).
4. Roll the build back only after a run of step 3 exits 0. An exit of 1 can leave Dispatch sign-ins
   live, and the earlier build would decide and trade each of them as a machine login, which reads
   its person's secrets. After an exit of 1, run step 3 again until it exits 0. A second run is
   safe: it selects only the sign-ins that no revoke has ended, ends each in a transaction of its
   own, and exits 0 when it ends all of them, none included (`enroll.Service.RevokeDispatchSignIns`
   in `packages/envoy/internal/cipher/enroll/dispatch_signin.go`). After an exit of 0, no Dispatch
   sign-in is left for the earlier build to read as a machine login.

`GET /.well-known/oauth-authorization-server` is that metadata, RFC 8414. It needs no credential,
since it is what a client reads before it holds one, and nothing in it is a fact a caller could
not learn by calling the endpoints it names. It names this broker's issuer
(`BROKER_PUBLIC_URL`), its token, introspection and revocation endpoints, the grants it serves,
the device scopes a device login may ask it for (`scopes_supported`: `machine`, and `dispatch`
beside it only with `BROKER_DISPATCH_SIGNIN=on`), the DPoP signing algorithms it takes, and the
subject token types its exchange is configured with, so a client reads off one document what this
deployment turned on rather than being configured with it twice.

`BROKER_K8S_OIDC_ISSUER` names the issuer of each Kubernetes cluster whose ServiceAccount tokens
the broker takes: comma-separated `<name>=<issuer URL>` entries, each name lowercase letters,
digits and hyphens, at most 64 characters. Each GKE cluster signs its tokens as an issuer of its
own, so a deployment whose pods run in two clusters names both, as above. One bare issuer URL is
also taken, as the one issuer of a deployment of one cluster, with no name. The broker reads a
token's `iss` claim before it trusts the token, and checks the token against the keys of that
issuer alone. It refuses a token whose issuer the list does not name. The tokens of every issuer
may carry any audience `BROKER_K8S_OIDC_AUDIENCE` lists: one list serves every issuer
([Moving callers to another pod-token audience](#moving-callers-to-another-pod-token-audience)). The
broker refuses to start on a malformed entry, on two entries of one name or of one URL, on a
bare URL beside named entries, and on an issuer URL that holds a user name or a password, an `@`
after its host, or a query or a fragment. Each refusal names the setting and the entry by its
place in the list, and never any URL of the value, where a credential could have been pasted; a
bare URL is refused by the setting alone.

At its start the broker tries to read every issuer once, all at the same time and each for at most
10 seconds, and then reads in the background each one it could not, so it starts and serves while
one of them cannot be read. Until it reads an issuer, it answers the tokens of that issuer
`503 ISSUER_UNAVAILABLE` with `Retry-After`. After that, it answers the same to a token whose key it
cannot read: the token names a key that the broker does not hold from its last good read of the
issuer's key set, and the key set cannot be read now. A token whose key the broker holds still
verifies. It reads a discovery document or a key set that failed again at most once in 5 seconds,
however many tokens arrive. A 503 decides nothing about the token, so the Legion daemon and a
pod's renewer try again. At its start the broker logs one line for each issuer, saying whether it
read it. After that it logs one line when it first answers a token of an issuer it had read
`503 ISSUER_UNAVAILABLE`, and one line when an issuer it could not read, at its start or since,
can be read again ([Health and logs](#health-and-logs)).

On AWS, keep the named Kubernetes and other OpenID Connect issuers in `BROKER_K8S_OIDC_ISSUER`.
Set `BROKER_AWS_OIDC_ISSUER` and `BROKER_AWS_OIDC_AUDIENCE` for Security Token Service role tokens.
Add the exact IAM role ARN to `BROKER_API_ACCOUNTS` for an HTTP caller or bind it to a service
in `BROKER_AWS_MACHINE_ROLES` for a machine exchange. A role that connects to NATS needs its own
`BROKER_NATS_SERVICES` entry and a separate `BROKER_NATS_AWS_AUDIENCE`.
For a broker that takes roles at the hub alone, leave `BROKER_AWS_OIDC_AUDIENCE` out.
Follow the [AWS broker installation guide](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/aws-secrets-broker.md).

The token exchange takes the tokens of the issuers that `BROKER_EXCHANGE_K8S_ISSUER` names, by
their names in `BROKER_K8S_OIDC_ISSUER` and separated by commas (`first,second`), for
`BROKER_EXCHANGE_K8S_AUDIENCE`. It refuses a token of any other issuer with `400 invalid_request`.
It reads each of its issuers through the same background read, so an issuer it cannot read stops
no start, and it answers that issuer's tokens `503 ISSUER_UNAVAILABLE` with `Retry-After`, beside
OAuth's `temporarily_unavailable`, until it can. With one issuer the setting may be left out. With
two or more, a broker that sets `BROKER_EXCHANGE_K8S_AUDIENCE` and leaves the setting out refuses
to start, naming it. It refuses to start as well when the setting names an issuer the list does
not hold, names one twice or an empty one, names any while the list is one bare URL, or is set
without `BROKER_EXCHANGE_K8S_AUDIENCE`.

Beside one bare issuer URL in `BROKER_K8S_OIDC_ISSUER`, each entry of `BROKER_EXCHANGE_ACCOUNTS`
is read as `<service account>=<project>=<person>[=<session>]`, with the session everything after
the third `=`, so a fixed session may hold `=`, the entry gives no issuer field, and it takes the
list's one issuer. Where `BROKER_K8S_OIDC_ISSUER` holds named `<name>=<issuer URL>` entries, an
entry may name its issuers in a fifth `=`-separated field, after its session field (empty for
none), as `<service account>=<project>=<person>=[<session>]=<issuer name>[,<issuer name>…]`, and
the exchange takes that account's token only from those issuers. A pod of that account names the
entry's project, for a private project's secrets, only while the issuer whose token enrolled it is
one of them. An entry that names none takes the first issuer of `BROKER_K8S_OIDC_ISSUER` alone, so
an entry written for one cluster keeps its meaning while that cluster stays first in the list.
Beside named issuers, a session may hold `=` and the broker reads the issuer field after the
entry's last `=`: everything after the third `=` is the session when it holds no `=`, and
otherwise the session up to its last `=` and the issuer field after it, so a fixed session that
holds `=` is written with the issuer field after it (`=<name>`). The broker refuses to start,
naming `BROKER_EXCHANGE_K8S_ISSUER`, for an entry that names an issuer that setting does not name,
names one issuer twice, or names none while that setting leaves out the first issuer of
`BROKER_K8S_OIDC_ISSUER`. Beside named issuers, it refuses to start, too, for an entry with an
empty issuer field, or an entry with no issuer field whose session is only issuer names of
`BROKER_K8S_OIDC_ISSUER`, such as
`<service account>=<project>=<person>=first,second`, which would write under the session
`first,second`: write the names after an empty session,
`<service account>=<project>=<person>==first,second`. An entry may leave its project empty,
`<service account>==<person>`, which is the shared public-session account's entry: its tokens act
for that person and name no project. Beside named issuers, such an entry names its issuers the same
way, so `<service account>==<person>==first,second` names no project, no session and the issuers
`first` and `second`.

`BROKER_API_ACCOUNTS` lists the callers of the broker's named-caller routes, here Dispatch's
server as the caller `dispatch`, each by its own account. Use a Kubernetes ServiceAccount
subject, `google:` followed by a Google service account's address
(`listener=google:example-listener@example-project.iam.gserviceaccount.com`), or the full AWS IAM
role ARN (`listener=arn:aws:iam::123456789012:role/workloads/listener`). A Kubernetes caller
presents its projected token of an audience `BROKER_K8S_OIDC_AUDIENCE` lists, verified against
the issuer of `BROKER_K8S_OIDC_ISSUER` that the token names, and is looked up by the token's
`sub`, so such an entry needs that pair. A ServiceAccount of one name can exist in two clusters,
so a Kubernetes entry may end with the names of the issuers its token is taken from,
`=<issuer name>[,<issuer name>…]`, as `=first` does above. An entry that names none takes the
first issuer of the list alone, so an entry written for one cluster keeps its meaning while that
cluster stays first in the list. When you change `BROKER_K8S_OIDC_ISSUER` from one URL to named
entries, list the cluster the broker trusted before first: an entry that names no issuer takes
the first issuer, and a token login's credential or a pod's enrollment that records no issuer
reads as the first issuer's. A broker of a release before migration 0058 writes such rows. At each
start the broker writes the first issuer's URL into each credential and enrollment of a Kubernetes
account that records no issuer, and logs how many it wrote
([Health and logs](#health-and-logs)), so a later change of the list's order does not change the
issuer those rows read as. Keep the cluster the broker trusted before first until every broker pod
runs a release with migration 0058: a pod of an earlier release still writes rows that record no
issuer, and a broker writes the first issuer into them only at its next start. So once the last pod
of an earlier release has stopped, restart the broker once more with that cluster still first, and
change the order of `BROKER_K8S_OIDC_ISSUER` only after that restart. A listed account's
token from an issuer its entry does not name is answered `403 ACCOUNT_NOT_LISTED`, as an account
the list does not name is.
A Google caller presents its machine's own Google identity token for `BROKER_GOOGLE_OIDC_AUDIENCE`
— the audience every machine of the deployment already holds a token for, so the Envoy listener on
a machine presents what its metadata server already hands it and mints no second token — verified
against `BROKER_GOOGLE_OIDC_ISSUER`, and is looked up by the token's `email`, so such an entry
needs that audience and no cluster or VM service. Leave `BROKER_VM_SERVICES` unset when only API
callers use the Google audience: listing an API caller does not give it a machine login, but listing
its account as a VM service does. A project's default Google accounts and Google-managed service
agents are refused here as they are in `BROKER_VM_SERVICES`. No secret is shared between the
broker and its callers. A token that lives longer than an hour from its issue is refused, and
an account the list does not name is answered `403 ACCOUNT_NOT_LISTED`. Through those routes
Dispatch lists what waits on a person and relays a person's machine-login decisions, their
machine-login revokes and their sign-in revokes; it decides no secret request
([Network and trust](#network-and-trust)).

The four `BROKER_SIGNIN_*` settings are required, and a broker started without one of them exits
naming the missing ones. They are the page where a person approves a secret request, signed in to
the broker itself ([Approval sign-in](#approval-sign-in)). A deployment that has not settled how
its people sign in sets `BROKER_SIGNIN=off` instead, and that broker approves nothing
([A broker that signs nobody in](#a-broker-that-signs-nobody-in)).

A caller's **name** decides which of those routes its account reaches, so listing an account is
not one authority but a choice between them. The broker knows six names: `dispatch`, which
reaches every route Dispatch's server calls — the approval, denial, revocation and listing
routes, `POST /v1/oauth/revoke`, `POST /v1/oauth/introspect`, `POST /v1/oauth/introspect/batch`,
and every operation of `POST /v1/github/app-operations`; `listener`, the Envoy listener, which
reaches the two introspection routes alone and may say there which session it is about to serve
([A session's mail path](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/nats-hub.md#a-sessions-mail-path));
`token-reader`, which reaches the same two routes, for any other resource server that reads the
broker's access tokens; `access-review`, which
reaches `GET /v1/grant-log` alone, for the quarterly review that reads the broker's record of
who asked for what and who said yes, and changes nothing in it; `legion-daemond`, the Legion
daemons' service, which reaches the App operations that read the App and its installations alone
([GitHub App operations](/legion/broker/concepts/#github-app-operations)); and `group-sync`,
which reaches `PUT /v1/groups` alone, for the sync that tells the broker every group's members
([A group's secret](/legion/broker/concepts/#a-groups-secret)). One name may be
listed for several accounts, as each project's daemon is. The grant log is no part of what any
name but `access-review` carries. A listed caller on a route its
name does not carry is answered `403 ACCOUNT_LACKS_POWER`, naming the caller and the route, and an
entry naming a caller the broker does not know refuses the start, naming that name and the names
it knows, so a typo cannot quietly produce a caller that reaches nothing.

Every active scalar introspection answer includes `valid_for`, a nonnegative whole number of
seconds, after the token and hold checks.
It is at most six seconds, ends at least one second before the token's `exp`, and ends no later
than a `not_held_until` deadline.
The broker floors the remaining duration, using those serialized timestamps.
Zero means no validity remains, including an unknown expiry or a deadline the hold gate judged passed.
A held token stays active and held, with validity calculated by the same rule.
An inactive answer remains `{"active":false}`, and an unavailable hold check remains `503 HOLD_UNCHECKABLE`.
The old response members and token lifetimes do not change, so deployed readers can still read the answer.
Deploy a producer that writes validity before strict Dispatch and listener readers.
After that, either side can deploy first, and mixed broker copies and a broker rollback work:
readers accept whole numbers from 0 to 8, then use `min(valid_for, 6 seconds)`.
Strict readers, including NATS session admission, reject missing or invalid validity as broker unavailable.
Each holder adds that usable duration to its own monotonic send time, not receipt time or a difference between hosts' clocks.
The opener, every resumed waiter and every cached use share that flight's deadline.
The holder checks it again after proof or replay-storage work, Dispatch again after it records a session's tie to its person, and NATS after its final hold-row read.
An exhausted answer admits nobody. Dispatch and the listener ask the broker once more for an answer that ran out during proof or replay-storage work, and Dispatch for one that ran out while it recorded the session's tie, at most once a request; each decides the request on that answer, held to its own deadline, without checking the proof again; every other exhausted answer gets no same-request retry. Zero is expired.
A passed not-held deadline keeps its separate unavailable outcome, and a live held token stays held.
The absolute `exp` and `not_held_until` fields remain readable.
They set no local admission timer, but still bound a NATS user's protocol expiry.
The NATS auth service also ends each user it admits at most 900 seconds after the hub asked for its admission, by the hub's clock, whatever those fields say ([What it depends on](#what-it-depends-on)).
Each service login draws its own length evenly between 70 and 100 percent of the smaller of its maximum, 900 seconds or the 600 of `natsgrant.MailLoginLife`, and the rest of its token.
With less than two minutes left it gets all that is left, without a draw, and the auth service warns of a token that needs renewal.
`operator` and `topology`, sessions and ClickHouse get no draw, and waits for an old grant to end count from the maximum.

For many tokens, the same callers can use `POST /v1/oauth/introspect/batch` with `{"tokens":[...]}`.
The route streams at most 50,000 strings under a 32 MiB body bound.
This fits 50,000 current 87-character opaque tokens even when every character uses a six-byte JSON escape.
Invalid input, an oversized body or token 50,001 returns `400 INVALID_REQUEST`.
The broker refuses the first excess token without reading the remainder.
Each request spends the introspection address bucket once, before caller verification.
The route runs under the existing 45-second request deadline.

The HTTP 200 body contains `results` in input order, with duplicates preserved.
Each position contains exactly one of `answer` or `error`.
An answer is the full scalar body, including its computed `valid_for`.
An error contains `status`, `code` and the scalar refusal's safe `message`.
An uncheckable hold is `503 HOLD_UNCHECKABLE`.
A malformed stored claim is `500 STORED_CLAIM_MALFORMED`, except a binding claim (`introspectors`) that does not read, which is `{"active":false}` as a token bound to other callers is.
A row that cannot decode or names an unregistered client is `503 DATABASE_UNAVAILABLE`.
Other positions retain their own results.
An empty input array returns an empty results array.
A renewer clamps each position's `valid_for` to six seconds and counts it from its own send of the call, as a scalar holder does, so the call's duration is spent from every answer.
It drops a token whose position answers not live, and keeps a token whose position answers an `error` only until that token's earlier answer ends.

The configured `listener` account can request current project access with the scalar form field `envoy_projects=current`.
On `POST /v1/oauth/introspect/batch`, put `envoy_projects=current` in the URL query and keep the JSON body as `{"tokens":[...]}`.
Both the account and that exact value are required; other readers and older listeners receive the issued-project answer.
The opted-in answer adds `issued_projects` for verified token identity and `projects_checked_at` for private mail.
Its `projects` is the effective subset, including an explicit `[]` when Dispatch has refused the last project.
`issued_projects` grants no access; the listener uses it to keep an agent hidden with the projects its token names.
`projects_checked_at` is the oldest original Dispatch asking time among all issued projects, including refused ones, in Unix milliseconds.
Only a token with no issued project or no person uses the current time without a project check.
A live Dispatch answer takes priority.
A stored or remembered refusal removes a project only when it is surely later than the token (`packages/envoy/ARCHITECTURE.md`, "Delegated credentials"); an earlier refusal leaves the project in the list without a usable check time.
Other saved verdicts retain their original time, and an unanswered project with no verdict has no usable check time.
Stored reads share 250 milliseconds inside the one-second projection budget before live Dispatch reads, with at most four readers in each phase.
Duplicate batch positions share those lookups.
A listener stores that time only with projects from a token check, on registration or a landed broker role claim.
Its private mail waits without acknowledgement when the check is missing or no longer counts (`packages/envoy/ARCHITECTURE.md`, "Invariants"); its public mail, role claims and topics remain.
After 1,024 waiting frames fill the acknowledgement window, later public mail waits too until registration recovers or the entry expires.
Deploy Cipher and all listeners with this contract before enabling private-project switching.
Rolling Cipher back makes new listeners wait on private mail because the old answer supplies no check time.

One primary statement reads ordinary and narrowed access-token state using an array parameter with ordinality.
The existing gate then decides once per distinct canonical person, including each machine operator.
Four concurrent workers bound the gate calls, which inherit the request deadline and the gate's read reserve.
If the shared statement fails, the whole request returns `503 DATABASE_UNAVAILABLE` without partial results.
Authentication and rate refusals remain whole-request refusals.
The broker echoes no token and performs no refresh-token fallback lookup.

The verifier retains 44,000 answers through an expiry index.
Its distinct-live-token peak is independent of retained occupancy, counting digests even when the cache is full.
Dispatch exports `envoy_dispatch_broker_token_live_peak` and `envoy_dispatch_broker_token_cache_capacity`.
The listener exports `envoy_listener_broker_token_live_peak` and `envoy_listener_broker_token_cache_capacity`.
These gauges have no token labels. Keep capacity at least twice the measured peak.

`BROKER_EXCHANGE_INTROSPECTORS` binds an exchange entry's tokens to the listed callers that alone
read them back, as whitespace-separated `<account>=<API account>[,<API account>…]` entries, each
account written as `BROKER_API_ACCOUNTS` writes one: first the account of a
`BROKER_EXCHANGE_ACCOUNTS`, `BROKER_EXCHANGE_READ_ACCOUNTS`, `BROKER_EXCHANGE_JOB_ACCOUNTS`,
`BROKER_VM_EXCHANGE_ACCOUNTS` or `BROKER_VM_EXCHANGE_JOB_ACCOUNTS` entry, then the listed accounts,
for example:

```sh
BROKER_API_ACCOUNTS=dispatch=system:serviceaccount:example-ns:example-dispatch listener=system:serviceaccount:example-ns:example-listener token-reader=system:serviceaccount:test-ns:test-dispatch listener=system:serviceaccount:test-ns:test-listener
BROKER_EXCHANGE_INTROSPECTORS=system:serviceaccount:test-ns:test-worker=system:serviceaccount:test-ns:test-dispatch,system:serviceaccount:test-ns:test-listener
```

A token of a bound entry reads back live to the accounts its entry names alone. To every other
listed caller its introspection answers `{"active":false}`, at its position on the batch route as
on the scalar one, as a token the broker never issued does, and so does a token whose binding claim
does not read. The broker logs `broker: introspection answered a token bound to other accounts as
not live` at WARN once for each call, never naming the token: it names the caller's account, the
accounts the token is bound to, its session and, in `positions`, how many of the call's positions
it answered so; a batch call names its first such position's. Where that position's binding claim
did not read, the accounts are empty and `malformed` says why, naming the type the claim holds and
never its value. That is how two Dispatches that share one broker each read back only their own
deployment's tokens: nothing else in a token names which Dispatch may take it, and its holder signs
the URL its DPoP proof names. Name every resource server that reads the entry's tokens, since a
Dispatch and the Envoy listener its sessions call each introspect them.

The word `nats` among an entry's accounts names the NATS auth service of this broker's hub, whichever
copy runs it. So every copy takes the word, one without `BROKER_NATS_URLS` too, and each copy that
gives out tokens needs the same entries. The auth service reads a session's token as the reader
`nats:auth`. A session whose token's entry leaves `nats` out, or
whose token's binding claim does not read, is refused at the hub, and the broker logs the same WARN
line with `nats:auth` as the account; one whose entry names `nats` is admitted as before. So a
deployment whose sessions connect to this broker's hub lists `nats` in its entries, and one whose
sessions must not, a test deployment beside production's hub, leaves it out. The sessions of such an
entry keep the old mail path, over the listener that the entry names, until the entry names `nats` and
someone moves them:

```sh
BROKER_EXCHANGE_INTROSPECTORS=system:serviceaccount:example-ns:example-worker=system:serviceaccount:example-ns:example-dispatch,system:serviceaccount:example-ns:example-listener,nats system:serviceaccount:test-ns:test-worker=system:serviceaccount:test-ns:test-dispatch,system:serviceaccount:test-ns:test-listener
```

An entry the setting does not name mints tokens every listed caller and the NATS auth service read
back, as before. A token records its binding when it is minted, so a change reaches the tokens
minted after it, and a broker of an earlier build neither records nor checks one: the binding holds
once every replica runs this release. The boot logs `introspection bindings` with the number of
bound entries, and one `introspection binding` line for each, `nats` spelled as written. It refuses
to start, naming the entry, on an entry of another form, an account no exchange entry lists, an API
account `BROKER_API_ACCOUNTS` does not list or lists as `access-review`, which reads no token back,
an account bound twice, and an API account, or `nats`, named twice for one account.

While `BROKER_NATS_URLS` enables the auth service, also set `BROKER_NATS_LEGION_PROJECTS` and
`BROKER_NATS_LISTENER_MACHINE_IDS`, each a nonempty list.
Project keys are separated by whitespace or commas.
Machine ids use that form for service ids, or `json=` followed by a JSON string array such as `json=["example-machine", "example host"]`
for static ids with interior spaces or characters a service entry cannot carry.
List every distinct uppercase project key on the hub in the first and every configured listener
machine id in the second, including static listener users and every listener, webhook-listener,
dispatch, dispatch-listener and edge-listener service entry.
Each proof-frontier entry's project must occur in the project list.
The broker refuses missing, empty, malformed or repeated entries, two ids that spell one durable,
an id that spells the reserved `listener-ci-repairs` durable, and a service machine id absent from the list.
With the auth service off, the broker reads neither list.
The lists build literal denies on protected consumers that a grant's owner does not keep.
Each project and each machine id adds denies to a sign-in's answer, and NATS encodes no token over 1 MiB.
So the auth service does not start when its largest answer would be over 838,860 bytes, 80% of that.
The refusal names the size, the client's kind, and the number of projects and of machine ids.
The start line names both as `legion_projects` and `listener_machine_ids`.
Render both variables before deploying the broker release that requires them.
An already admitted NATS connection keeps its earlier grant until that user expires.

Connect a wake-advisories subscriber to the hub in `BROKER_NATS_URLS`.
A `wake-advisories/-/*=<account>` entry of `BROKER_NATS_SERVICES` needs `BROKER_NATS_WAKE_READERS`: the
wake readers that the subscriber's grant enrolls, parted by spaces. Each is a wake reader of a project
of `BROKER_NATS_LEGION_PROJECTS` (`legion-go-<KEY>-wake`, `legion-go-<KEY>-private-wake`,
`legion-go-<KEY>-wake-project` or `legion-go-<KEY>-wake-project%2`) or the session watch's
`theorem-session-watch-wake`. The broker refuses another name, a name listed twice, and the entry while
the variable is unset or empty. The grant hears the acknowledgements and the `MSG_TERMINATED` and
`MAX_DELIVERIES` advisories of those readers alone, and makes only the consumers of its own pool.

**The cut of a connection whose right has ended** needs `BROKER_NATS_SERVER_NAMES` and a
`connection-cut` entry in `BROKER_NATS_SERVICES`. The broker refuses to start with one of them alone.
`BROKER_NATS_SERVER_NAMES` names every server of the hub and no other, parted by commas, each as the
server reports its `server_name`, such as `example-hub-0,example-hub-1,example-hub-2`. The entry is
`connection-cut/-/*=system:serviceaccount:<namespace>:<name>`, one for each service account that a
deployment of the broker runs under. It admits the broker's own login in the hub's system account,
which may list connections and end them, and nothing else. With both, the broker also refuses to start
without `NATS_SERVICE_TOKEN_FILE`, the file with its pod's own token for the audience of
`BROKER_NATS_K8S_AUDIENCE`, by which it signs in there. The start then logs
`NATS connection cut state=on`. Without both settings it logs `NATS connection cut state=off`, a
connection whose right has ended stays until its login ends, and the end of a pod or an account counts
on the broker's routes alone.

To take both settings away again is the way back if the broker refuses too many sign-ins because it
cannot read who has ended. From then on, a service that shows an ended pod's own token gets in at the
hub again. Every other route still refuses that token, and a session whose token came from the ended
pod stays out at the hub too.

With both, each broker looks every 2 seconds for rights that have ended and has the hub's servers end
their connections, within 10 seconds of the end. A connection on [servers where the broker does not
look](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/nats-hub.md#two-sets-of-servers)
stays until its login ends, 15 minutes at most. Such an end is a change of a session's mail path, a
new link of it, the operator's end of a pod or an account (below), the loss of a project, of which
Dispatch tells the broker, the revocation of a token, a machine login or a person's sign-in, or the
move of a registered session to another instance ("Accept an OIDC workload issuer", below). A
machine login that a new one replaces ends in the same way: its sessions lose their
connections at once and come back with a new token. When an attested person's pod takes a legacy
session name (`BROKER_LEGACY_SESSION_MOVE_ACCOUNT`), the take ends each token the legacy account holds
under that name, and the brokers cut the connections those tokens opened. The cut is in force once every broker process of the
stack runs with both settings. An end that was stored before that is not lost: the first look finds it.
A new link that an older broker gave is not among them, so the answer to a move within 12 minutes of it
can say too early that the old path has ended. A right that an older broker revoked is not among them
either: its connections stay until their logins end, 10 minutes at most.

- **A server that gives no answer** keeps each end open, however long that is, since nobody knows which
  connections it holds. The connections there end within 10 seconds once it goes on. Until then a server
  that stood still can pass on what it already had. For a server that does not come back, take its name
  out of the setting that names it and start every broker again: it then holds no end open.
- **A second set of servers** (`BROKER_NATIVE_NATS_URLS`) has its names in `BROKER_NATIVE_NATS_SERVER_NAMES`,
  written as those of the first. The broker then asks both sets at the same time, cuts on both within 10
  seconds, and counts an end as done once every server of both has answered. So a set that is away holds up
  no cut on the other one, and keeps every end open until it is back. The broker refuses to start with these
  names where `BROKER_NATIVE_NATS_URLS` or `BROKER_NATS_SERVER_NAMES` is unset, and with a name that stands
  in both lists. Without them it cuts nothing on the second set, logs
  `broker: the login that cuts NATS connections asks today's servers alone, …`, and leaves each end open for
  16 minutes, until no login from before it can be left there. So for a second set that does not come back,
  empty the setting and start every broker again. Once you set the names, the brokers ask both sets about
  each end that is still open.
- **One log line for each cut**, `broker: cut a NATS connection`, names the `server`, the number of the
  `connection` there, its `user`, the `cause` (`path_changed`, `pod_ended`,
  `account_ended`, `access_lost`, `token_revoked`, `credential_revoked`, `credential_retired` or
  `session_moved`, and with a comma between them where more than one right ended at once, such as
  `credential_retired,account_ended`), the `pending_bytes` that the server had not sent it yet, and the `outcome`. Two
  brokers can find the same connection, and then one of them logs `outcome=not_cut`, since the server no longer had it. The line
  `broker: the login that cuts NATS connections signed in` comes each time a broker has a new connection of
  its own to a server: once for each server at a start, and again every few minutes, since that login ends too.
- **A name that is missing from `BROKER_NATS_SERVER_NAMES` or `BROKER_NATIVE_NATS_SERVER_NAMES`** is told by
  the WARN line `broker: the login that cuts NATS connections signed in at a server that the setting does not name, …`,
  with the `setting` and the `server` as it names itself. It comes when a sign-in of this login lands on that
  server, once for each such name from each broker process. A broker that reaches all the named servers
  first makes no more sign-ins, so it can stay silent until the first end: the WARN line of an end that is
  overdue has the name too, in `unnamed`. No connection is cut at that server, and every end stays open.
  Where a setting names none of its set's servers, nothing is cut on that set, and each end counts as
  overdue for `server_silent`. Put the right names in and start every broker again.
- **The same login looks for a session that asks for another list of projects.** It then ends no
  connection, writes no such line and counts nothing as overdue. An agent that is started again with
  another list is let in once no server holds a connection of its session, and else at the end of the
  first list ("One list of projects" in `packages/envoy/infra/docs/nats-hub.md`). While there are
  [servers where the broker does not look](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/nats-hub.md#two-sets-of-servers),
  it always waits for that end, 12 minutes at most. When these looks fail,
  one line says so,
  `broker: the looks for sessions that ask for another list of projects failed, …`, and one that they
  work again; meanwhile each such session waits for that end.
- **The tokens that a lost project ends and the rights that are revoked stand in the broker's own
  database.** While that database does not answer, their connections stay, the other ends are cut as
  before, and the look does not count as done, so the alert on a cut that does not look fires ([What to alert on](#what-to-alert-on)). One line says so,
  `broker: the tokens, credentials and bindings that ended could not be read or written down for the cut of their NATS connections, …`,
  and one that they are cut again,
  `broker: the NATS connections of tokens, credentials and bindings that end are cut again`.

**To end one pod or an account's tokens**, the operator's entry of
`BROKER_NATS_SERVICES` sends `POST /v1/nats/ends` with its platform token and a `reason`:

| Body | What ends |
| --- | --- |
| `{"pod_uid": "<metadata.uid>", "reason": "<why>"}` | The one pod, for ever. The broker's routes and the hub refuse each token of that pod, also a new one. The other pods of its account go on |
| `{"account": "google:<email>", "reason": "<why>"}` | Each token of the account that was made up to now. A token that is made later is let in, so take the leaked key away first |
| `{"account": "<IAM role ARN>", "reason": "<why>"}` | Each token of the role that was made up to now. The broker can end a role when its AWS audience is set for either HTTP or the hub. Give the whole role ARN including any path |

To stop one agent, end that agent, and not its pod.

Within 10 seconds, this ends too:

- **The broker's tokens** that were traded for such a token, and those that a daemon got with it for a
  session.
- **The machine logins** that were made with such a token.
- **Each enrollment that runs in the ended pod**, with its approved secrets. That pod cannot enroll again.
- **Each session that a machine of the ended account enrolled** with such a machine login. Once the same
  session enrolls again under a newer login of the account, it has its approved secrets back.
- **The airlock's passwords** that such a session was given. They stay refused after it has enrolled again,
  so start each command again that still runs with one: its next release gets new ones.
- **The open connections** at the hub, and each stream, WebSocket, tunnel and forward through the
  airlock.

A request that the broker is already answering runs on, for 60 seconds at most. It gets no secret, no
token and no new right. What another service has received stays done.

**In the first 15 minutes after each copy of the broker runs the release that brought this**, the end of a
pod can miss two things, since an older copy did not store their pod: a token that a daemon got for a
session, which runs out after 15 minutes at most, and a connection at the hub, which ends after 10.

This goes on:

- another pod of the same account;
- a pod that the ended pod or account started, with its own enrollment;
- a machine login that a person approved, and a person's sign-in on a machine, each with its sessions;
- a pane's registration, until 24 hours after its last renewal.

The answer comes once both the broker's database and the login's have stored the end:

| Field | What it holds |
| --- | --- |
| `pod_uid` or `account` | What ended |
| `ended_at` | The time from which the end counts |
| `cut` | The number that the log names under `ends` |
| `machine_logins_ended`, `enrollments_ended` | How many machine logins and enrollments this call ended. A call that is sent again counts only what was left |
| `panes_that_go_on` | For an account: the session of each pane that it registered and whose registration goes on, and an empty list where there is none |

**To release a pane that you do not trust**, send `{"session": "<name>", "generation": <number>}` to
`POST /v1/oauth/exchange/pane-sessions/release`, with a token of the account that was made after the end
as the bearer and its type in `X-Subject-Token-Type`. The number is the `generation` in the log line
`broker: registered a pane to trade under a session name`, or any higher one. The answer has
`"released": 1`. A token that the pane already has lives on, for `BROKER_ACCESS_TOKEN_SECONDS` at most.

**A 409 `cut_off` means that the end counts on the routes alone.** The broker cuts no connection, so the
hub goes on letting the ended one in. Switch the cut on, as above, and send the call again, for an account
only within two hours of its end.

**A 503 `DATABASE_UNAVAILABLE` means: send the call again**, until it answers 200. Its text says what is
not confirmed: the routes, the hub, or neither of the two. Where the routes are not confirmed, they can
refuse the ended one and its sessions already, while some of its machine logins and sessions are not
cleaned up yet: one call goes on with that for 2 seconds, and the same call again goes on from there. If the
call for a pod or an account never gets to 200, another pod that the ended one started may be keeping its
machine login busy. Nobody ended gets anything from that. End that other pod by its uid, and send the first
call again. While one of the two
databases cannot be read, no end is stored, and the text names neither the routes nor the hub. Before you
end the last good pod of the broker, start another one: an ended one cuts nothing.

**A refused caller** gets 403 `service_ended` from the routes, `invalid_grant` from the token endpoint
and `service_ended` at the hub, which `broker_nats_callout_decisions_total` counts. An ended pod that
still runs goes on getting tokens from Kubernetes. End a pod first and delete it afterwards, since an ended
pod hands nothing on. The one that replaces it has another uid. Look for it after the 200, since
a replacement that began just before the end can finish just after it. If there is one, the secrets and
airlock passwords of the ended pod can belong to it, so end that one too.
There is no request that lets an ended pod in again.
Where the ended one is Dispatch itself, its pages and routes for approvals, grants and sign-ins answer
`SERVICE_ENDED`: 502 on `/api/v2`, and 403 on `/api/v1`.

**After the end of an account**, its machines log in again with a newer token. A machine login with a
token that was made in the first `BROKER_PROOF_SKEW_SECONDS` after the end is refused too, 60 seconds
unless you set it otherwise, and so is a trade of such a token that makes a machine login. Any other trade
goes by the time at which the token was made. A connection that signs in at the hub in the first seconds
after the end can be cut once, and the same token gets in again at once.

A Kubernetes account is refused with `kubernetes_account`: its good pods would stay out with the bad
one until each has a new token, which takes most of an hour, so end the one pod.

**While a database cannot be read**, nobody is let in on a guess:

- **The broker's own:** each route answers 503. An open stream, WebSocket, tunnel or forward through the
  airlock goes on for 10 minutes at most after its last good check.
- **The login's:** the hub refuses, as `login_database_unread`, every service and every session whose
  token came from a pod or a Google service account. It lets in the operator and the broker's own login
  that cuts connections. Each login of those two then lasts one minute at most, and the next one asks
  again, so a long command of the operator can lose its connection. The routes of the operator answer
  503 `DATABASE_UNAVAILABLE`, and those of the move tool 503 `try_again` with `Retry-After`. All other
  routes go on, and an ended pod or account stays out of them.

**Ends from an earlier release.** A release whose answer has no `machine_logins_ended` stored an end for
the hub alone. Once every copy runs a release that answers it, send the end of each pod again, and that of
an account only if it is at most two hours old. An account's end counts from the newest call, so a later
one would end the sessions that its machines have enrolled since. It would also gain nothing: the tokens
and machine logins from before the first end run out within an hour.

**What stays, and what a restore must keep.** The ends of pods, accounts, credentials and
bindings stay for ever, in the login's own tables. The ends of pods and accounts stand in the broker's
own table `service_ends` too. The end of a path or a token is deleted a day after its connections were cut. A restore of the
broker's database must not take the login's tables back, or an ended pod is let in again. Where
`BROKER_NATS_LOGIN_DATABASE_URL` names a database of its own, a restore of the broker's leaves them
alone. While they stand in the broker's database, restore the backup beside it and copy the broker's
tables alone from there. Do not roll the shared database back. Either way, follow
[After a restore of the broker's database](#after-a-restore-of-the-brokers-database) before a broker
process starts on it. After a restore of the login's own
database, send each request again that ended a pod since the backup, and each that ended an account at most
two hours ago: the log has them, `login: an operator's act was stored` with `act`, `pod_uid` or `account`,
and `at`. The end of an account then counts from the new request, so each of its machines needs a token
from after it.

An **edge listener**, an Envoy listener that serves the sessions of named projects to agents
outside the deployment's network, calls one route with the same kind of identity token, and the
broker knows it by its `BROKER_NATS_SERVICES` entry of kind `edge-listener`, not by
`BROKER_API_ACCOUNTS`:
`edge-listener/<machine id>/<KEY>[,<KEY>…]=<account>[=<issuer name>[,<issuer name>…]]`, which
lists the projects it serves, at most 16, each once. A machine id stands in one such entry: a
second one refuses the start, naming both. The account is written as
`BROKER_API_ACCOUNTS` writes one and needs the same issuer: a Kubernetes service account needs
`BROKER_K8S_OIDC_ISSUER`, one URL or named entries, and a `google:` account needs
`BROKER_GOOGLE_OIDC_AUDIENCE`, for which it counts as a Google caller. An entry whose issuer
setting is unset refuses the start, naming the entry. A Kubernetes account's token is taken only
from the issuers of `BROKER_K8S_OIDC_ISSUER` the entry names, or the first issuer alone where it
names none; its token from another issuer is answered `403 NOT_AN_EDGE_LISTENER`, as an account
no edge-listener entry names is. It reaches
`GET /v1/project-repositories` alone, and only about the projects its entry lists: the
repositories the issues of that project resolve to,
which the broker reads from Dispatch on every call and never keeps. Any other account, the Envoy
listener's included, is answered `403 NOT_AN_EDGE_LISTENER`, and a project the entry does not
list `403 PROJECT_NOT_LISTED`, before Dispatch is asked. Whenever the broker cannot get
Dispatch's whole answer within 2 seconds, or has no `BROKER_PROJECT_REPOSITORIES_URL`, it answers
`503 REPOSITORIES_UNKNOWN` and never a list. Past 16 calls of one edge listener waiting on
Dispatch at once on one broker process it answers `503 REPOSITORIES_BUSY`. That bound is counted
in each process, so a fleet of N replicas lets one edge listener hold 16 × N calls on Dispatch
(32 on two replicas). It is a guard on Dispatch's load, not a security bound: the entry's
projects are what hold an edge listener to its own answers. The broker reads the edge-listener
entries of `BROKER_NATS_SERVICES` whether or not it runs the NATS auth service. Set alone, with
every entry an edge listener's, `BROKER_NATS_SERVICES` starts no auth service and needs no NATS
audience: the auth service starts only with `BROKER_NATS_URLS` and its three seed files, and any
other kind of entry without them refuses the start. The boot's `NATS auth service state=on` or
`state=off` line says which, with the number of edge listeners read. The auth service, where it
runs, answers an edge listener's own connection with the edge listener's NATS grant for the
projects its entry lists, so there an edge listener's entry needs its NATS audience as every
other entry does: `BROKER_NATS_K8S_AUDIENCE` for a Kubernetes account and
`BROKER_NATS_GOOGLE_AUDIENCE` for a Google one. It takes a Kubernetes account's token there only
from the issuers its entry names, as it does every other entry's, and refuses its token of another
issuer as an account no entry lists. Every entry is read once, at the start: an entry of no form
refuses the start for its form,
before any other check reads its kind or its account.

Three settings turn the model judge on, which decides one narrow class of the requests that would
otherwise wait for a person ([Concepts](/legion/broker/concepts/#the-model-judge)): the endpoint
and the id of the model it asks, and the audience of the Google identity token the broker presents
to that endpoint. The judge also needs the Dispatch reader, `BROKER_JUDGE_DISPATCH_URL` and
`BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE` ([see the dependency table](#what-it-depends-on)), and the broker refuses to start
with the three set and the reader unset. The three are all-or-none: with none of them set there is no
judge, and every human-tier request waits for the person who decides it today, except on a broker
with `BROKER_SIGNIN=off`, which denies every such request at once and takes no judge
([A broker that signs nobody in](#a-broker-that-signs-nobody-in)); its `model judge state=off`
boot line says so. A fourth setting names the protocol that endpoint speaks and has a default. A
fifth, `BROKER_JUDGE_MODEL_ACCOUNT`, is optional: it names the Google service account whose
identity token the judge presents, which the broker mints for that audience at IAM Service Account
Credentials' `generateIdToken`, spending the access token the metadata server answers for the
pod. It is for a pod that runs as a bare Workload Identity principal, whose metadata server
answers an access token and no identity token. Unset, the judge presents the metadata server's
identity token as before. The `model judge state=on` boot line names which: `identity=metadata`,
or `identity=` and the account's email. The
[configuration reference](/legion/broker/reference/config/) names each and gives its accepted
values. `BROKER_JUDGE_TEST_SKIP_CHECKS` turns the judge's checks before the model off, as the
local stack's negative control of them, and a production start — one whose store is no
development store — is refused naming it. The Dispatch reader serves
one more thing, with or without a model: the assignee of the issue a Legion worker pod's claim names, whose Inbox alone lists
that pod's request for a shared human-tier secret
([Concepts](/legion/broker/concepts/#approvals)). With `BROKER_JUDGE_DISPATCH_URL` unset it reads no
assignee, and such a request waits in every person's Inbox.

`BROKER_SECRETS_STORE` picks the secret store, by its name in the store registry: each store is one
package built into the broker, and the four this release holds are `aws-secrets-manager`, the
default when it is unset, as above, `gcp-secret-manager`, which takes the Google Cloud forms of the
namespace and the key and reads nothing from AWS, `onepassword`, a 1Password vault (below), and
`memory`, the development store below:

```sh
BROKER_SECRETS_STORE=gcp-secret-manager
BROKER_SECRETS_PREFIX=projects/<project number>/secrets/agent-secrets-
BROKER_SECRETS_KMS_KEY_NAME=projects/<project>/locations/global/keyRings/<ring>/cryptoKeys/<key>
```

The prefix names the project by its number, not its id, because Secret Manager answers every
resource name with the number and the broker matches what the API answers (`gcloud projects
describe <id> --format='value(projectNumber)'` finds it); the id after `secrets/` ends in `-`, so
the secret a session asks for as `DEEL_API_KEY` is `projects/<number>/secrets/agent-secrets-deel-api-key`.
The key is in the `global` location, the only one a secret with automatic replication can be
encrypted with. Each store refuses the other's key variable, so a deployment moved between stores
cannot keep the old key set and silently mean nothing by it. A deployment on Secret Manager that
moves its secrets to another prefix sets `BROKER_SECRETS_SECOND_PREFIX` while the move runs, so
that no live grant ends
([Moving the store to another prefix](#moving-the-store-to-another-prefix)).

`AWS_REGION` is the AWS SDK's own setting, not the broker's, read by the AWS store alone: the SDK
takes the region of Secrets Manager and KMS only from `AWS_REGION`, `AWS_DEFAULT_REGION` or the
shared AWS config file, never from the instance it runs on. Without one, the broker's first read of
the namespace fails and it exits at startup with `broker: fatal error="list secrets under
production/agent-secrets/: operation error Secrets Manager: ListSecrets, failed to resolve service
endpoint, endpoint rule error, Invalid Configuration: Missing Region"`.

With `onepassword` the agent secrets are the items of one 1Password vault:

```sh
BROKER_SECRETS_STORE=onepassword
BROKER_SECRETS_PREFIX=cipher-
BROKER_ONEPASSWORD_VAULT=<vault id, as op vault list prints it>
BROKER_ONEPASSWORD_TOKEN_FILE=<file holding a service account token>
BROKER_ONEPASSWORD_DAILY_REQUESTS=<requests a day>
```

Each secret is an API Credential item titled with the prefix and its slug, so the secret a session
asks for as `DEEL_API_KEY` is the item `cipher-deel-api-key`. Its value is the item's credential
field, and its tags are the text fields of the item's section titled `cipher`, one field a tag,
labelled with the tag's name. The prefix is lowercase letters, digits and hyphens ending in `-`,
at most 64 bytes, and matches titles byte for byte. Every item of the vault is on the vault's own
key, so no item is refused as off the agent-secrets key. 1Password lets two items share a title:
while two active items hold one, the broker serves neither and refuses the name `name-duplicated`,
naming both items, until all but one are archived in the 1Password app. `secret list` and
`secret show` still print the metadata, with the duplicate mark and every item's source;
their JSON includes those sources in `duplicates`. Neither command chooses an item to write.

The broker only reads, so the service account whose token `BROKER_ONEPASSWORD_TOKEN_FILE` holds
needs `read_items` on that vault alone (`op service-account create <name> --vault
<vault>:read_items`); a service account cannot be given a Personal or Private vault. The broker
reads the token file once at start, and calls 1Password through the 1Password Go SDK, which runs
its core as WebAssembly inside the broker.

A 1Password account limits the requests its service accounts make in a day, all of them together
(an Individual or Families account: 1,000), so `BROKER_ONEPASSWORD_DAILY_REQUESTS` is the
deployment's own budget of them, every replica together, counted by the hour in the broker's
Postgres; it has no default, since the account's type and its other service accounts decide it.
The count holds the current hour and the 24 before it, so a request is counted for up to an hour longer than a day and never dropped before a day: set the budget for that, not for exactly 24 hours of requests.
The broker counts each call of 1Password as one request. A reload lists the vault and reads in
full only the items that changed since the replica last read them, and a value read answers the
item the replica keeps for up to six minutes after its last list, one reload and a minute: an item
changed or archived in that time is released as it was until the next reload, which drops or
refreshes its grants. A session's request for a name the broker does not serve rereads the
replica's last list with no call, whatever that list's age. A secret made since is served from
the next successful reload, not its first request. Failed reloads keep the last good policy
and report `agent secret policy load failed; previous policy kept`. Failed List refreshes back off
for one minute, then two, four and at most five minutes on consecutive service failures. Each
delay starts when the refresh starts, before its Postgres budget transaction and service
calls, so neither can push the retry past the next five-minute reload tick. At the cap, a
reload may retry up to 30 seconds early so that small differences in scheduling or policy work
do not skip a whole tick. Value reads keep the full delay. A successful refresh resets the
delay to one minute for the next failure. Value reads past six minutes fail during that
backoff rather than serve an older
kept value. A Postgres count failure does not start that service backoff. The reread
`agent-secrets secret` asks for after a write asks the vault, subject to the reread budget below.
Revoking a leaked secret on this store, by archiving or deleting its item, works like this.

- Its value stops flowing within six minutes, held budget or not. Once the replica's kept copy expires, the read asks the vault and sees the archive if its budget has room, or returns the budget error at the ceiling. It never extends the old value's life.
- Its grants end at the first reload while the budget is not held, as on any store.
- While a List hold persists, reloads answer the replica's last list, so grants can last longer. After six minutes, value reads either ask the vault again or fail at the whole-budget ceiling. A successful read refreshes the listing too, and a held reload whose listing then lacks the archived item describes it again: a Describe the budget does not hold commits its removal, but while Describe is held as well its answer is no evidence of a change, so the item keeps its committed entry and stays served, with its grants, until a List or a Describe that the budget does not hold reads the vault. The hold ends when the moving count has room under the List allowance below. Value reads spend from the reserve during a hold, so an undersized allowance can remain held if they spend requests as quickly as old requests age out. To end every grant at once, above all while both List and Describe are held, use the restart below.

A held List answers the replica's last list, not what the vault lists now, so a reload that gets one is no full validation of the policy.
While the hold lasts, approvals and releases refuse with `503 POLICY_STALE` once the last List the budget did not hold began 600 seconds ago, and `broker_policy_age_seconds` keeps rising.
A held reload can still commit a change that a fresh Describe found, and so can a write's reread; that revision has no full validation, and a catch-up load whose List is held validates nothing, so approvals and releases refuse from the moment it commits, and `broker_policy_age_seconds` reads `NaN`.
Both last until a List the budget does not hold reads the vault again: when the hold ends, or once `BROKER_ONEPASSWORD_DAILY_REQUESTS` is raised and the broker restarted.
Creates, the reuse of a live grant and denials go on.
This is the cost of the 600-second validation fence on a store the broker cannot read.

To end the grants at once under a hold, raise `BROKER_ONEPASSWORD_DAILY_REQUESTS` above the count and restart the broker: a restarted replica holds no earlier list, so it reads the vault afresh.
Weigh the new number against the account's own daily limit, which 1Password enforces whatever the broker counts.
Deleting the 1Password service account does not end either sooner: a read inside the six minutes answers the replica's kept copy without a call, a held list answers its last result without a call, and a broker started afterwards cannot read the vault at all.
The one step that stops every read at once is to stop every broker replica: the kept copies live in each replica's memory, and go with it.
List and Describe have separate allowances in the same conservative window of up to 25 hourly
rows. List ignores Describe spending and holds before other spending would pass four fifths of
`BROKER_ONEPASSWORD_DAILY_REQUESTS`, keeping a fifth for value reads in normal operation.
Describe has a cap of one tenth, included in the shared total but not taken from List's
allowance. A saturated reread cap therefore cannot reduce reload headroom, but can use half
the normal value-read reserve. Describe also holds before total spending would exceed nine
tenths of the budget.
This applies to signed and unsigned `/reread` calls and their peer rereads. A held reread changes
nothing: it answers the entry the replica serves, after its one catch-up load where the committed
head has moved past the replica. A normal post-write reread still reads the write while its cap has room;
under a hold, the CLI can report that its write is not served until the next reload.
A replica with no earlier result may spend up to the whole budget to load, then returns the
budget error on further calls. Value reads may spend the reserve, but no request may take the
deployment's shared count past the configured ceiling. This includes Describe requests made
under a larger earlier allowance or by another replica with a different limit. At the ceiling,
even a warm replica's reload returns a budget error before calling 1Password; the policy keeps
its last good result and logs `agent secret policy load failed; previous policy kept` once
at the first failed reload. An uncached value read also returns that budget error. A read
the existing cache can serve still
answers without a request, under the same six-minute freshness rule; the ceiling never
extends that rule. Reads can call 1Password again once the moving window has room.

At a budget of 900, the normal reserve is 180, the Describe cap is 90 and the List
allowance for non-Describe spending is 720. With the cap full, metadata can spend 810, leaving
90 for value reads. Two replicas can spend 600 Lists in a 25-row window, leaving 120 for
changed-item Gets and other non-Describe reads. After warm-up, each changed item normally costs
one Get per replica: at most 60 such changes per 25-hour window if nothing else spends that
allowance. Starts, restarts and other value reads need room too. The 50-hour test with an item
change every hour peaked at 650 without rereads and 740 with continuous fresh-name rereads on
both replicas; neither held a reload. Size the budget for the deployment's actual change rate
and calls, within the account's own quota.
[Health and logs](#health-and-logs) names the lines a hold writes.

#### Google service account bindings

`BROKER_SERVICE_ACCOUNT_SECRETS` binds each `google-service-account`, `anthropic-federation` and
`userdata` secret to the one Google service account the broker may mint a token for, whitespace-separated
`<SECRET NAME>=<account email>` entries:

```sh
BROKER_SERVICE_ACCOUNT_SECRETS="GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com DEV_ADA=dev-ada@example-project.iam.gserviceaccount.com"
```

In `BROKER_SERVICE_ACCOUNT_SECRETS` the name is the stored secret's name, uppercase or dotted, as a session asks for it, not its store id or its
slug, and not a profile's: a profile of a bound secret mints under its source's binding, whatever
its own name, and `BROKER_AZURE_LOGIN_SECRET` names the stored `azure-login` secret in the same way.
A profile has an entry of its own here only where `BROKER_SERVICE_ACCOUNT_MINT_SOURCES` (below) also names that profile, and
that entry must name the same account as the entry of the profile's `source`, the stored secret it mints from (not its minting source).
The account is a user-managed service account, `<account id>@<project id>.iam.gserviceaccount.com`
in lowercase. The broker refuses to start, naming the entry, on a name no agent secret can carry,
an address that is not a user-managed account, a Google-managed service agent (Google's own
services run as those accounts, and the broker must not be able to impersonate one), or a secret
named twice. One account may back two secrets, since only the secret's name is the key.

This setting, and not a secret's stored value, chooses the account: the broker holds a role that
mints an access token (`roles/iam.serviceAccountTokenCreator`, or `roles/iam.workloadIdentityUser`
for its own Workload Identity principal) on every account bound here, so a mint happens only where
the binding and the stored value name the same account. A secret the setting does not name, and a
stored value naming any other account, release nothing: the session is answered
`502 MINT_FAILED` and the broker logs `class=binding`, before any call reaches Google. Unset, no
secret is bound and every release of those types is refused, which is where a
deployment stands between this build and the apply that writes its bindings; the broker still
boots and still serves every other type. The policy loader reads the setting as well, for two
rules: a secret bound to a `dev-<name>` account is one person's own, so it may list no registered
service among its `requesters`; and a secret bound to an account that a `one-live-token` secret is
bound to must carry the tag too (below).

Set the secret store tag or annotation `one-live-token` to `true` on a `google-service-account` secret to allow one live token across all broker replicas that share the database.
Upgrade every serving replica before enabling the tag. For an existing account, stop token issuance and wait for all outstanding tokens to expire before enabling the tag and resuming issuance.
Upgrade every serving replica to a build that supports the requested tier before enabling an agent-tier secret with this tag.
Do the same for the new account before you move a tagged secret's `BROKER_SERVICE_ACCOUNT_SECRETS` entry to another account: the broker has no record of the tokens that account issued before.
Before rolling back to a build that ignores the tag, stop issuance and drain outstanding tokens. Keep issuance stopped through the rollback.
Once the broker has loaded a change of a secret's tag, adding it included, each grant of that secret or of a profile over it that was decided before the change ends at its next release, or when a new request would reuse it, also when the tag has been put back by then. The session asks again.
The broker refuses an untagged binding of a tagged account with `one-live-token-account`.
Where two active 1Password items have one title, the tag on either of them protects the account.
The broker refuses a proxied tagged secret or profile with `one-live-token-proxy`.
`profiles check --secrets-json` checks the tag's value, type and proxy use.
When `--config` and `--against-config` supply policy descriptors, it also checks the candidate configuration's account bindings and aliases.
Without descriptors it reports those checks as `UNKNOWN` for tagged secrets.
The broker refuses `one-live-token-mint-source` for each name whose `BROKER_SERVICE_ACCOUNT_MINT_SOURCES` entry names a tagged secret's account as its minting source, since each release of that name would mint a token of the protected account outside the limit.
The refusal names the name, the account and the tagged secret.
The policy load holds it at the first load and at every reload and reread, so it also holds when a policy update adds the tag to an account that a minting source names already.
`BROKER_SERVICE_ACCOUNT_MINT_SOURCES` is a member of the policy descriptor from `descriptor_version` 3, so `profiles check --secrets-json` reads it from the `--config` descriptor and refuses the same names.
Without `--config`, or with a descriptor of version 1 or 2, it writes, for each tagged secret, a line saying the minting sources were not checked; that line does not change its exit status.
Adding the member changes every deployment's configuration digest, with or without minting sources: deploy this release, and any rollback below it, at a greater profile generation ([Ordering a profiles change](#ordering-a-profiles-change)).
A release of a name with a minting source reads the source account's live token record before it mints, as a release of an untagged secret bound to that account does: while a token of the source account lives, the release gets `409 ACCOUNT_TOKEN_LIVE` and its grant ends; while a mint of it is reserved, the release gets `409 ACCOUNT_TOKEN_PENDING`.
That read does not depend on the tag, so it also holds when the account's last tag is removed while its token lives.
`BROKER_DIRECTORY_ACCOUNT` and `BROKER_PERSON_POD_ACCOUNT` also have the broker mint a token of a configured account.
The broker refuses to start when `BROKER_SERVICE_ACCOUNT_SECRETS` binds any secret to either account, tagged or not, so no `one-live-token` secret can be bound to one, and the tag needs no policy-load refusal for them.

A release of a tagged secret reserves its account for one minute while it mints.
Another release of the account in that minute gets `409 ACCOUNT_TOKEN_PENDING` with the reservation's expiry, and its grant stays live.
The broker holds the account from the moment it hands the token to its HTTP response until Google's expiry, whether or not the client receives it.
The hold persists through a tag change, secret deletion or grant revocation, for every name bound to the account and every name whose minting source it is.
If the response writer returns an error to the values handler, the broker logs the grant, account and token expiry.
A client that loses the response waits for the token to expire and makes a new request that an owner must approve.
The one-hour token lifetime runs from minting.
The broker allows one minute of clock skew when it validates Google's expiry.

Set `BROKER_SERVICE_ACCOUNT_MINT_SOURCES` only for Google access-token names that must call IAM as another service account. It takes whitespace-separated `NAME=account` entries. In this setting, unlike in `BROKER_SERVICE_ACCOUNT_SECRETS`, the name is the stored secret's or the profile's, whichever a session asks for. Each name must also have an entry of its own in `BROKER_SERVICE_ACCOUNT_SECRETS`, and the source must differ from the account that entry names. The broker needs permission to get the source's token, and the source needs permission to get the target's token. If Google refuses the source token, the broker stops. Other names still use the broker's default Google credentials. The broker never returns the source token. Do not name an account that a `one-live-token` secret is bound to as a source: the broker refuses the name with `one-live-token-mint-source` (above).

`BROKER_KMS_APP_SECRETS` binds each `github-app-kms` secret to the one Cloud KMS key version the
broker may sign that App's JSON Web Token with, whitespace-separated
`<SECRET NAME>=<key version>` entries:

```sh
BROKER_KMS_APP_SECRETS="LEGION_IMPLEMENT_APP=projects/example-project/locations/us-central1/keyRings/github-apps/cryptoKeys/legion/cryptoKeyVersions/1"
```

The name is the stored secret's, as for `BROKER_SERVICE_ACCOUNT_SECRETS`, and the version is the
key version's full resource name. The broker refuses to start, naming the entry, on a name no agent
secret can carry, a version that is no key version's full name, or a secret named twice.

This setting, and not a secret's stored value, chooses what Cloud KMS signs: neither the App id nor
the key version in a `github-app-kms` value is secret, so anyone who may write a secret could copy
the App's value into a secret of their own, and the broker would sign as the App for it. A secret
the setting does not name, and a stored value naming another key version than the bound one, are
refused `value-malformed` at the pod's first read of them, and a release of one is answered
`502 MINT_FAILED` and logged `class=binding`, before anything is signed. Unset, no `github-app-kms`
secret is bound and none is served. What the bound secret's own tags still decide is who may ask
for the App's tokens (`owner`, `requesters`) and on which accounts (`github-owners`), so the write
access to a bound secret is an administrator's, as it is for a `BROKER_SERVICE_ACCOUNT_SECRETS`
binding ([People who manage secrets](#people-who-manage-secrets)).

`BROKER_GOOGLE_SESSION_SECRETS` binds each `google-session` secret to the one Cloud KMS key
version the broker may sign its assertions with, in the same `<SECRET NAME>=<key version>` form and
with the same refusals to start. A secret the setting does not name, and a stored value naming
another key version than the bound one, are answered `502 MINT_FAILED` and logged `class=binding`
before anything is signed: when a session asks for the secret, before a grant exists, and again at
each release. Unset, no `google-session` secret is bound and no assertion is signed, whatever grant
is still live.

`BROKER_TAILSCALE_FEDERATION_SECRET` binds the one `tailscale-federation` secret the broker mints
for to the one client id its value may name, and `BROKER_TAILSCALE_TOKEN_FILE` names the projected
ServiceAccount token of the broker's pod that it trades at Tailscale:

```sh
BROKER_TAILSCALE_FEDERATION_SECRET="TAILNET_READ_TOKEN=exampleCNTRL-exampleCNTRL"
BROKER_TAILSCALE_TOKEN_FILE="/var/run/secrets/tailscale/tokens/tailscale-identity-token"
```

The name is the stored secret's, as for `BROKER_SERVICE_ACCOUNT_SECRETS`, and each profile of that
secret mints under it. Set both settings or neither: with one alone the broker refuses to start and
names the other. It also refuses to start on more than one pair, on a name no agent secret can
carry, and on a client id that is none, such as a `tskey-` key, which the refusal does not quote.
The store need not hold the secret yet. With neither setting the broker starts and refuses each mint
of the type.

A client id is no secret, so this setting, and not a secret's stored value, chooses it. Another
secret that names the same client id, and the bound secret when it names another one, mint nothing:
the release is answered `502 MINT_FAILED` and logged `class=binding`, before the broker reads the
token file or asks Tailscale.

The broker reads the file anew at each mint and does not check the token's age, so an operator
checks that the projected token is fresh. The kubelet replaces it before the projection's
`expirationSeconds` end, and Tailscale refuses an expired one (`class=refused`).

An agent-tier secret is granted at once, with no person asked, to every session its tags allow. With
the owner `shared` and no `requesters` tag, that is every session. So give the secret an explicit
`requesters` list and keep it. A profile that writes no list of its own takes the secret's.

Switch the type on in this order:

1. Release the broker image that has the type and both settings.
2. Set both settings, and mount the projected token, in one change. From this step until the secret
   exists, whoever may create a secret in the namespace could create it under the bound name, so
   first take that name out of people's write ([People who manage secrets](#people-who-manage-secrets)).
3. Create the secret with its `requesters`, and then the profile of it.

Switch it off in the reverse order: remove the profile and then the secret, then both settings in one
change, and the image last. An image from before the type refuses the secret as `type-unknown`.

A `userdata` secret's mint makes two calls: IAM's `generateAccessToken` for the bound account, and
a token exchange at Google's Security Token Service (`https://sts.googleapis.com/v1/token`), so the
broker needs outbound HTTPS to both. The bound account needs a role on the bucket the secret's
value names, such as `roles/storage.objectUser`, for every person's prefix (`users/`), and on
nothing else: the access boundary each release writes narrows that role to one person's prefix,
and never widens it ([A person's user data](/legion/broker/concepts/#a-persons-user-data)).

A secret whose `owner`, or an entry of whose `requesters`, names a Google group (`group:` and the
group's lowercase email) needs the broker to read that group's members
([A group's secret](/legion/broker/concepts/#a-groups-secret)). It reads them with the Directory
API's `members.list`, as a reader account that `BROKER_DIRECTORY_ACCOUNT` names:

```sh
BROKER_DIRECTORY_ACCOUNT=group-reader@example-project.iam.gserviceaccount.com
```

The reader account is a user-managed service account, held to the rule
`BROKER_SERVICE_ACCOUNT_SECRETS`' accounts are held to. It holds Workspace's Groups Reader admin
role and no other role, and the broker's own Google identity holds
`roles/iam.serviceAccountTokenCreator` on it. The broker mints the account's access token at IAM
Service Account Credentials' `generateAccessToken`, with the one scope
`https://www.googleapis.com/auth/admin.directory.group.member.readonly`, and sends that token to
the Directory API alone, since the Admin SDK refuses the pod's own token. The broker refuses to
start on an account that `BROKER_SERVICE_ACCOUNT_SECRETS` binds to a secret, since a grant of that
secret would release the token the group read uses, and on a Google-managed service agent. Unset,
it reads no group and every group admits nobody: each read logs
`group members read … result="no directory account"`. `BROKER_DIRECTORY_URL` names the Directory
API's base URL, `https://admin.googleapis.com` when unset; a test sets it to a stand-in. It must be
an https URL, or http to a loopback host for a run on one machine, since the reader account's token
goes to it; the broker refuses to start on any other. The Directory and IAM calls follow no
redirect. At start, the pod waits up to 15 seconds for its first group reads before it serves, and
a group whose first read failed is read again at the next five-minute read of the namespace.
Whoever may change a group's members in Workspace decides who decides that group's secrets, so an
owner group moves that power from the secret's tags to the group.

A sync outside the broker may also send the broker every group's members, the whole set at once,
at `PUT /v1/groups`, with its own ServiceAccount token, as the caller `BROKER_API_ACCOUNTS` names
`group-sync`, which may do nothing else:

```sh
BROKER_API_ACCOUNTS='group-sync=system:serviceaccount:example-ns:example-group-sync'
```

```json
{"as_of": "2026-12-30T03:00:00Z", "groups": {"engineering@example.com": ["ada@example.com"]}}
```

`as_of` is when the sync read the set, and `groups` is every group's members, nested groups'
members included. The body is the whole set: a group it leaves out is dropped from the set, and
`"groups": {}` empties it. The broker keeps the set in its database, in one transaction, and
answers `200 {"revision", "changed"}`. It refuses a body with these codes, and writes nothing:

- `409 GROUPS_OUTDATED`: the set was not read after the one the broker holds. The body's
  `held_as_of` is the `as_of` of the held set, to the microsecond. A sync that sends the same set
  again after a write that committed, as a retry after a lost answer does, gets this refusal. When
  `held_as_of` equals its own `as_of` to the microsecond, the sync reads the refusal as success.
- `400 GROUPS_AS_OF_AHEAD`: `as_of` is more than a minute past the broker's clock.
- `400 GROUP_NAMED_TWICE`: the body names one group twice, in the same spelling or in two
  spellings that differ only in case.
- `400 GROUPS_BODY`: the body is not one JSON object whose keys are `as_of` and `groups`, each
  given once; a body that gives either of them twice gets this refusal, even where the two values
  are the same.
- `400 GROUP_ADDRESS_INVALID`: a group or a member is not an address.
- `400 GROUP_MEMBERS_NULL`: a group's members are `null`; a group with no member is `[]`.
- `413 REQUEST_TOO_LARGE`: the body is larger than 8 MiB.

Each accepted write logs `group members set`. Only a `409` logs `group members refused`, with the
age of the set; a `400` or `413` refusal logs nothing. Each broker process loads the set at start,
follows every write that another process makes, and exports the set's age as
`broker_group_members_age_seconds` ([Metrics](#metrics)). No decision reads that set yet: who is
a member of a group is still what the reader account above reads from Workspace, and a deployment
that sends the set changes nobody's access.

The broker refuses to start, naming the variable, when one is missing, malformed or out of range,
and also while a variable it no longer reads is still set. `BROKER_DATABASE_URL` is the only
database variable: a password goes in the URL itself, URL-escaped, and on Amazon RDS the broker
needs none ([Signing in to RDS by IAM token](#signing-in-to-rds-by-iam-token)).
A URL holding an `@` after its user name and password is refused by the variable's name alone,
since Postgres would read the rest of a password as the host, the database or a query and print it:
write each `@` in a password, a user name or a query value as `%40`, and a `/` in a password as
`%2F`.
A URL whose first `@` follows a password in its query is refused for the same reason: write a `?` in
a user name or password as `%3F`.
A database name holding an `@` is refused however it is written, and so is a host holding a `:`
that is neither a socket directory nor an IP address (`host=db:5432`; give the port as `port=`).

A secret owned by a service rather than a person needs that service registered.
`BROKER_SERVICES` lists each service with the Kubernetes service accounts its pods run as,
whitespace-separated `name=<service account>` entries, for example
`BROKER_SERVICES=legion-daemon=system:serviceaccount:legion:legion-worker` for the Legion daemon's
worker pods. A service whose pods run as several accounts gets one entry for each, for example
`legion-daemon=system:serviceaccount:legion:legion-worker legion-daemon=system:serviceaccount:legion:legion-controller`.
An entry names no issuer: a pod of a listed account enrolls with a token of any issuer
`BROKER_K8S_OIDC_ISSUER` names, so one entry serves the account's pods in every cluster.

A pod gets the service's agent-tier secrets at once when two things hold: a machine login for the
listed service, or for a service `BROKER_SERVICE_ENROLLERS` lists it for (below), enrolled it, and
its projected token proved one of that service's accounts. Every other session is denied them. For
the same reason each account is bound to one service: the broker refuses to start, naming both
services, if `BROKER_SERVICES` binds one account to two of them. It also refuses, naming the
account, an account given twice for the same service.

The account must be one the service's pods name. The broker refuses to start, naming the entry,
if `BROKER_SERVICES` binds a namespace's `default` account
(`system:serviceaccount:<namespace>:default`). Every pod in a namespace whose spec names no account
runs as `default`, and any of those pods can get a token of an audience `BROKER_K8S_OIDC_AUDIENCE`
lists. A `default` binding would therefore prove nothing about which pods are the service's.
Create a dedicated account, such as `legion-worker`, set it as the pods' `serviceAccountName`, and
bind that account.

While a secret's owner tag names a service the list leaves out, the broker refuses the secret as
`owner-tag-malformed` ([Concepts](/legion/broker/concepts/#owner-and-tier-who-may-have-which-secret)).

A deployment that moves a service's pods from one Kubernetes service account to another pairs the
two accounts in `BROKER_SESSION_ACCOUNT_PAIRS`, whitespace-separated `<account>=<account>` entries,
for example
`BROKER_SESSION_ACCOUNT_PAIRS=system:serviceaccount:legion:legion-worker=system:serviceaccount:legion:<project>-worker`.
A session name belongs to the principal that claimed it, and a pod's principal is the account its
projected token proves, so without the pair each role's next pod, on the new account, is refused
its own session name (`403 SESSION_HELD`), and the session's grants, pending requests and withheld
names stay behind. Either account of a pair takes a session name the other holds, by an enrollment
or by a token exchange, and an enrollment under that name takes what the other account's
enrollments of it hold that a login of the same account enrolled, so move the pods' account and
keep the launcher's login account ([Concepts](/legion/broker/concepts/#requests-and-grants)). A
pair works both ways, so moving the pods back needs no change here, and it does not chain: with
`A=B` and `B=C`, `C` does not take a name `A` holds. No pair takes a name an entry of
`BROKER_EXCHANGE_ACCOUNTS`, `BROKER_EXCHANGE_READ_ACCOUNTS`, `BROKER_EXCHANGE_JOB_ACCOUNTS`,
`BROKER_EXCHANGE_WORKFLOWS`, `BROKER_EXCHANGE_JOB_WORKFLOWS`, `BROKER_VM_EXCHANGE_ACCOUNTS` or
`BROKER_VM_EXCHANGE_JOB_ACCOUNTS` fixes. The broker refuses to start, naming the entry, on an entry
not of that form, a namespace's `default` account, an account paired with itself, and a pair given
twice, in either order. Set the pairs, bind the new account in `BROKER_SERVICES` beside the old
one, and, where the pods trade their projected tokens at the exchange, list the new account in
`BROKER_EXCHANGE_ACCOUNTS`, or in `BROKER_EXCHANGE_JOB_ACCOUNTS` for a job's pods, before the
deployment moves its pods: a pair added after a role's enrollment was refused takes effect at
that role's next enrollment, and the grants and pending requests of the old enrollment come across
only while the broker still keeps them,
`BROKER_SESSION_CARRY_SECONDS` after that enrollment ended. While a pair stands, a pod of either
account can claim any session name the other holds, not only its own role's, so remove the pairs
with the old account once no live pod runs as it. The start line `session account pairs` names
the pairs the broker read ([Health and logs](#health-and-logs)). A pair names no issuer, as a
session name's holder is the account alone, whichever cluster's issuer signed its pod's token: it
reaches a pod only with a token the broker took where the token came in, from an issuer
`BROKER_K8S_OIDC_ISSUER` names at an enrollment and from one the account's own
`BROKER_EXCHANGE_ACCOUNTS` or `BROKER_EXCHANGE_JOB_ACCOUNTS` entry names at the exchange, so on a
broker of several clusters a pod of the new account enrolls under the paired name with a token of
any issuer `BROKER_K8S_OIDC_ISSUER` names, while its exchange of a token its entry does not take is
refused and takes no name. Moving a service's pods to another cluster while they keep their account
needs no pair: they hold the same session names there.

`BROKER_SESSION_HANDOVERS` declares a separate, one-way handover of one retained session name,
not an account pair. It is a JSON list with one object per session and these case-sensitive
string fields:

- `session`: the exact retained session name.
- `from`: the exact principal that must hold the name, such as `person:ada@example.com` or
  `google:example-box@example-project.iam.gserviceaccount.com`.
- `to`: the destination: a pod account's principal,
  `account:system:serviceaccount:<namespace>:<name>`, or a person, `person:<login>` with the
  login lowercased.
- `registrar`: for a pod account alone, the registrar's ServiceAccount subject,
  `system:serviceaccount:<namespace>:<name>`, without the `account:` prefix. An entry to a person
  names none.

For example:

```sh
BROKER_SESSION_HANDOVERS='[
  {
    "session": "example-session",
    "from": "person:ada@example.com",
    "to": "account:system:serviceaccount:example-ns:example-worker",
    "registrar": "system:serviceaccount:example-ns:example-daemon"
  }
]'
```

The exchange runs its existing pod registration and key checks first. The destination principal
must equal `to`, and the registrar proved by those checks must equal `registrar`. The claim then
compares the holder read under the session name's row lock with `from`. Only that exact holder
can be replaced by the declaration, even if another claim committed while this one waited.
A handover takes no fixed or reserved name, including a name beginning `legion-daemon:`.

An entry to a person hands the name to any claim by exactly that principal: the person's
enrollment through a machine login they approved, or their token trade, including a sign-in's
trade through the machine that holds the name, which with no entry admits the person and keeps
the name for the machine. It is the one way a
person takes back a name that a machine's own identity, a pod's account or another holder
keeps for 90 days, since no rule lets a person take a machine's name (a machine principal is a
whole service account's). The holder read under the row lock must again be exactly `from`. For
example, a session that ran in a box, which traded as its machine, and now runs on that box's host:

```sh
BROKER_SESSION_HANDOVERS='[
  {
    "session": "example-session",
    "from": "google:dev-box@example-project.iam.gserviceaccount.com",
    "to": "person:ada@example.com"
  }
]'
```

The enrollment's `403 SESSION_HELD` line, `broker: answer refused`, names the holder to put in
`from`, and the token exchange's `invalid_grant` line names it too. A person takes a name their
own Dispatch sign-in (`consented:<login>:<credential>`) holds with no entry.

The broker refuses to start, naming `BROKER_SESSION_HANDOVERS`, on:

- malformed JSON, trailing text, a value other than a JSON list, or an element other than an object.
- an unknown, wrong-case or missing field, or a field whose value is not a string or is empty or blank.
- a `to` outside the two forms above, a pod account's `to` with no `registrar` or a `registrar`
  outside the ServiceAccount subject form, a person's `to` beside a `registrar`, or an entry from a
  person to that same person. Neither `to` nor `registrar` may name a namespace's `default` account.
- an invalid session name: it must be printable UTF-8, contain no whitespace, `*` or `>`, and fit in 200 bytes.
- a session name that the exchange configuration fixes, or one beginning `legion-daemon:`.
- two entries naming the same session.
- a pod account in `to` or `from` that `BROKER_POD_OPERATORS` maps to a person (below).

Unset, blank and `[]` declare no handover. Configuration review is the protection:
whoever can change and deploy this setting can declare a handover of another principal's name.
The declaration is not the holder's consent.

A handover changes the name claim alone. It moves no grants, pending requests, logins or
withheld secret names. It is never enrollment consent: an enrollment takes a name by an entry to
its own person alone, and by no entry to a pod account. It does not widen enrollment grant adoption
([Concepts](/legion/broker/concepts/#requests-and-grants)).

After the swap, a later pod of the same account trades under the name normally after its own
registration and key checks. Removing the declaration after the swap does not return the name
to its former holder. Startup logs list the declared sessions, a committed handover logs at INFO,
and a refused declaration with a mismatched holder logs at WARN
([Health and logs](#health-and-logs)). That holder stays in the operator log, not the caller's
`invalid_grant` response.

A service's launcher, such as the Legion daemon, logs in with its own projected ServiceAccount
token, and no person approves it. `BROKER_SERVICE_LOGINS` lists which ServiceAccounts may log in
as which service, whitespace-separated `<service>=<service account>[=<issuer name>[,<issuer
name>…]]` entries, for example
`BROKER_SERVICE_LOGINS=legion-daemon=system:serviceaccount:legion-system:legion-daemon-legion=first`,
one entry per daemon. Each account is named exactly, with no wildcard, and logs in as the one
service its entry names. Its token is taken only from the issuers its entry names, by their names
in `BROKER_K8S_OIDC_ISSUER`, and an entry that names none takes the first issuer of that list
alone. So a daemon logs in with a token of its own cluster, whichever cluster its pods run in. A
listed account's token from an issuer its entry does not name is refused `403 ACCOUNT_NOT_LISTED`,
and the broker refuses to start on an entry that names an issuer the list does not hold, names one
twice, or names any while `BROKER_K8S_OIDC_ISSUER` is one bare URL or unset.
The broker refuses to start on an entry naming a namespace's `default` account, which every pod in
that namespace whose spec names no account runs as, so any pod there could log in as the daemon.
An account `BROKER_SERVICES` binds for a service's pods may be listed here as well, which is a pod
of that account logging the service in to enrol itself (`agent-secrets enroll --pod`).
Every pod of such an account holds a token for it and so logs the service in, and each login
enrols the one pod whose token made it: any other pod UID is refused `403 POD_SELF_ENROLL_ONLY`.
A pod enrolling itself states no session name either, `403 POD_SELF_ENROLL_NO_SESSION`: the pods
of one account enrol under one principal, so a name such a pod picked would be a sibling pod's,
and the enrolment would take that sibling's grants. `agent-secrets enroll --pod` sends none.
The broker verifies the token as it verifies a pod's, against the issuer of `BROKER_K8S_OIDC_ISSUER`
that the token names and an audience `BROKER_K8S_OIDC_AUDIENCE` lists, so the setting needs both,
and refuses a token that lives longer than an hour from its issue (`exp` minus `iat`, beside a
minute of skew) as `TOKEN_TOO_LONG_LIVED`: give the daemon's projected token an `expirationSeconds`
of at most 3600, and `kubectl create token` a `--duration` of at most `1h`. Each account holds one
launcher credential: every login moves it to the login's key and to the token's expiry, at most an
hour away. A running daemon proves the same key at each login, so nothing about it changes but its
expiry; a restart's login brings a new key, so the daemon's earlier key stops working at once and
the pods it enrolled before the restart stay its own. A device-code login that names a service is
refused `SERVICE_LOGS_IN_WITH_TOKEN`. Dispatch's machine-login page lists a daemon's token login for
everyone signed in, naming its account and no approver, and anyone may revoke it, which ends every
pod it enrolled at once; the daemon then logs in again with its token under a new credential, which
enrolls the pods it launches next, while a pod already running stays without secrets until it is
replaced. To stop a daemon logging in, remove its entry and redeploy the broker: its credential
stops authenticating at its next call, and its next login is refused. A credential also stops
authenticating once the account's entry no longer names the issuer whose token made it, since the
credential records that issuer.

`BROKER_SERVICE_ENROLLERS` lets the login of one service enrol the pods of another,
whitespace-separated `<enroller service>=<pod service>` entries, for example
`BROKER_SERVICE_ENROLLERS=legion-daemon=legion-worker`. Without it, a service's token login enrols
its own pod and the pods of an account `BROKER_SERVICES` binds to its own service, and a pod of any
other account is refused `403 POD_NOT_LAUNCHED`. With `E=S` listed, a login of service `E` also
enrols the pods of every account `BROKER_SERVICES` binds to `S`. The login that made such an
enrolment ends it while its credential authenticates, whatever `BROKER_SERVICES` and
`BROKER_SERVICE_ENROLLERS` say. A credential authenticates only while `BROKER_SERVICE_LOGINS` names
its account. Each pod's login holds a credential of its own: each later login from the same pod,
after a restart of the daemon's process, is that login, and the login of a replaced daemon pod,
another token login of the same ServiceAccount and service `E`, ends the enrolment only while
`BROKER_SERVICES` binds the pod's account to `S` and the setting lists `E=S`, so the setting
decides that end as it decides the enrolment. A login of another account or service is refused
`403 NOT_ENROLLING_CREDENTIAL`, and a person's login `403 OPERATOR_MISMATCH`. Such a pod asks for
secrets as `S` and never as `E`: it gets `S`'s secrets and none of `E`'s. The broker refuses to
start, naming the entry, on an entry not of that form, an `E` that no `BROKER_SERVICE_LOGINS` entry
logs in as, and an `S` that no `BROKER_SERVICES` entry binds an account to. `E` is read from the
logins and not from `BROKER_SERVICES`, since a launcher's service need own no pod account: a
deployment may bind its workers' account to `legion-worker` and no account to `legion-daemon`, the
service its daemon logs in as, and list `legion-daemon=legion-worker`. A person's pod login
(`BROKER_POD_OPERATORS`, below) enrols its own pod alone, whatever the setting lists. The broker
reads the setting when it starts, so a change is an edit and a redeploy of the broker; a pod whose
pair the change takes out asks as no service from its next call, and loses `S`'s secrets, and the
login that made its enrolment can still end it as long as its credential authenticates.

An account on the `BROKER_SERVICE_LOGINS` list that `BROKER_POD_OPERATORS` does not map (below)
may also call `POST /v1/oauth/exchange/pod-sessions`, the route that registers which pod may write
under which session name. It is how a deployment's daemon tells the
broker that a pod it has just started owns an issue's session. The login lets an account call the
route and does not let it register a pod: `BROKER_POD_REGISTRARS`, not `BROKER_SERVICE_LOGINS`, is
the registration's authority. A session pod logs in as a service too, and with the login alone it
could register a pod whose token it holds for a session name of its choice.

`BROKER_POD_REGISTRARS` lists which registrar may register the pods of which account,
whitespace-separated `<registrar account>=<pod account>` entries, one entry per pair, for example
`BROKER_POD_REGISTRARS=system:serviceaccount:legion-system:legion-daemon-legion=system:serviceaccount:legion:legion-worker`.
The registrar is the account the caller logs in as, and the pod account is the subject of the pod
token in the request's body. The registrar is a ServiceAccount subject,
`system:serviceaccount:<namespace>:<name>`, named exactly, as `BROKER_SERVICE_LOGINS` names its
accounts. The pod account is one too, or the account of an OIDC issuer's workload,
`oidc:<issuer name>:<account claim value>`, which a `BROKER_OIDC_ACCOUNTS` entry must list
([Accept an OIDC workload issuer](#accept-an-oidc-workload-issuer)). An entry names no issuer: the
registrar's own token is held to the issuers its `BROKER_SERVICE_LOGINS` entry names, a pod token
may come from any issuer `BROKER_K8S_OIDC_ISSUER` names, so a daemon registers the pods it starts
in each cluster the broker trusts, and an OIDC workload's token comes from the issuer its account
names. The route admits a registration only where an entry pairs the two accounts, and
refuses every other one `403 POD_REGISTRAR_NOT_LISTED`, naming both accounts. A registrar may
have several pod accounts, a pod account may have several registrars, and an entry may pair an
account with itself, for a daemon that registers the sibling pods of its own account.

The broker refuses to start, naming the setting and the entry, on an entry without exactly one `=`,
an account of any other form (a `google:` one included), a namespace's `default` account, and a pair
given twice. It also refuses the list set without `BROKER_K8S_OIDC_ISSUER`, and a registrar that
`BROKER_POD_OPERATORS` maps to a person (below). It does not refuse a registrar that
`BROKER_SERVICE_LOGINS` does not list, since the list may come from another source than the logins:
such a registrar cannot call the route, so it registers nothing, and the boot logs
`pod-session registrar cannot log in` at WARN, naming it. The boot also logs one
`pod-session registrars` line, with the number of `entries` and whether a `registration_audience` is
set.

The broker refuses an unlisted pair with `403 POD_REGISTRAR_NOT_LISTED`, which the Legion
daemon retries. Configure either a legacy pair or a restricted entry before setting a daemon's
`exchange_audience`.

Use `BROKER_RESTRICTED_POD_SERVICES` when a worker account must enroll and register only through
one daemon and one cluster issuer. Its entries are whitespace-separated `service=pod account=registrar
account` triples. The service must already be registered by an independent `BROKER_SERVICES`
entry or a service binding from an identity provider. `BROKER_SERVICE_LOGINS` alone does not
register a service. For example, if `legion-daemon` already serves an existing worker account:

```text
BROKER_SERVICES=legion-daemon=system:serviceaccount:work:existing-worker
BROKER_SERVICE_LOGINS=legion-daemon=system:serviceaccount:launch:daemon=first
BROKER_RESTRICTED_POD_SERVICES=legion-daemon=system:serviceaccount:work:worker=system:serviceaccount:launch:daemon
BROKER_EXCHANGE_K8S_ISSUER=first,second
BROKER_EXCHANGE_ACCOUNTS=system:serviceaccount:work:worker=EXAMPLE=ada@example.com==second
```

This example assumes `BROKER_K8S_OIDC_ISSUER` names `first` and `second`, with the pod and exchange
audiences configured. The registrar's token is subject to `BROKER_SERVICE_LOGINS`. When a worker's
exchange entry omits its issuer field, it takes the first `BROKER_K8S_OIDC_ISSUER` entry, which must
also be in `BROKER_EXCHANGE_K8S_ISSUER`. A missing exchange entry or multiple resolved issuers
stops broker startup. The broker checks
the verified worker issuer and both accounts before enrollment or session registration.
Keep the restricted worker out of `BROKER_SERVICES` and `BROKER_POD_REGISTRARS`. Older brokers
ignore this setting. It does not remove any independently authorized rule on an older broker.

`BROKER_PANE_REGISTRARS` (optional) lists the machine identities whose box's daemon may register
its tmux panes' sessions at `POST /v1/oauth/exchange/pane-sessions`, whitespace-separated
accounts, each as `BROKER_API_ACCOUNTS` names one: a Kubernetes ServiceAccount subject,
`system:serviceaccount:<namespace>:<name>`, or a Google service account's address, for example
`BROKER_PANE_REGISTRARS=system:serviceaccount:legion-system:legion-daemon-legion`. The broker
refuses to start, naming the setting and the entry, if the account is invalid or its exchange entry cannot name a person. An account
given twice is listed once. The broker logs one `pane-session registrars` line at boot with the
number of `entries`. Unset, the broker starts and the route admits no registration: it refuses
every one `403 PANE_REGISTRAR_NOT_LISTED`. A Legion daemon under `runtime: tmux` and
`dispatch_token_broker: true` fails the start of each Oh My Pi pane whose registration the broker
refuses, so a deployment lists a box's machine identity here before that box's daemon runs a
release that registers its panes.

A tmux pane has no identity of its own and never holds the box's machine token, which also trades
for the daemon's own fixed session. The box's daemon registers each Oh My Pi pane it starts,
before the pane opens. It presents the box's machine subject token, the token its own trade
presents, as its bearer, with that token's `subject_token_type` in `X-Subject-Token-Type` and no
DPoP proof, and the broker verifies it exactly as the token exchange verifies a subject token. The
body is exactly `{"session", "thumbprint", "generation"}`: the Oh My Pi session the pane runs
(required, a name a trade could carry), the RFC 7638 thumbprint of the pane's own key (required,
43 base64url characters), and the daemon's order of its writes for that session, the pane's
launch generation (0 or more, 0 when absent). The answer is the registration as it stands after
the write, `{"machine", "session", "thumbprint", "generation", "expires_at"}`. `machine` is the
principal the exchange spells for the identity the token proved
(`account:<subject>` for a ServiceAccount, `google:<address>` for a Google service account): the
registrar, which keys the registration, and what the setting's entries are compared by.

The route refuses, in this order: a source address over its request rate `429 RATE_LIMITED` with
`Retry-After`; an expired token `401 MACHINE_TOKEN_EXPIRED`, which the daemon retries with a fresh
one, and every other token that does not verify, a missing or unknown `X-Subject-Token-Type`
included, `401 MACHINE_TOKEN_INVALID`; a token whose issuer's discovery document or key set cannot
be read `503 ISSUER_UNAVAILABLE` with `Retry-After`; an identity no exchange entry lists
`403 MACHINE_REFUSED`; a body of any other shape `400 INVALID_REQUEST`, a missing or malformed
session or thumbprint and a negative generation among them; a machine the list does not name
`403 PANE_REGISTRAR_NOT_LISTED`, naming it, the one `403` of the route that the Legion daemon's
renewal tries again; a machine whose exchange entry names no person or gives a job list
`403 MACHINE_REFUSED`, since a pane's token acts for that entry's person; and a session that is
another caller's own, a `legion-daemon:` name, a person's pod's name or a session any exchange
entry fixes (the machine's own or another machine's), `400 SESSION_INVALID`,
since a pane that traded under it would act as that caller. The route reads who holds a name, for
the `409` below, only after these checks, so a name an exchange entry fixes is refused `400` and
never `409`.

A session name belongs, for good, to the person the machine that first registered it acted for: the
person its exchange entry named then (the table `pane_session_registrars`, migrations 0070 and 0073,
which keeps that machine and that person). Past the checks above, any machine whose exchange entry
names that person registers it unless the name's live session binding refuses it (below), so each
machine of one person registers that person's session names, and each machine keeps a registration
of its own. A machine whose entry names another person is refused `409
SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR`, naming the name and not the person, whether the name's
registrations are live, lapsed, released or swept, and writes nothing; the broker logs `broker: a
pane's session registration was refused: the machine's person does not hold the session name` at
WARN, naming the machine, the session, the machine that registered it first (`holder`) and the
person it belongs to (`holder_person`). Persons compare without regard to ASCII case. A name
registered by a broker before migration 0073 is bound to a machine and no person: it belongs to the
person that machine's entry names now, and the first registration it lets through records that
person on it. Where two brokers whose settings name different persons for that machine each let a
registration through before either records a person, the first to record its person keeps the
name, and the other is refused that `409` and writes nothing. Where no exchange entry lists that
machine now or its entry names no person now, no other machine registers the name, and the `409`
names that machine, unless the name's live session binding refuses the registration first (below).
A machine is also refused that `409`, and writes
nothing, when the
name's live session binding (the table `oauth_session_bindings`) is held by an identity acting for
another person: one whose exchange entry names that person, a pod's account among them, or that
person's own principal or Dispatch sign-in. A holder that last claimed the name through a pane's
trade counts as acting for the person the name's registration records now or, where it records none,
the one its first machine's entry names now, whatever the holder's own entry names now. The WARN
line then names that identity as `holder`, with `binding` true. A binding that has lapsed refuses
nothing. A pod whose account no `BROKER_EXCHANGE_ACCOUNTS` entry lists acts for no person the broker
knows, so its binding refuses no registration: another person's machine can still register a pane
for that pod's name, and that registration then binds the name to that other person, refusing the
pod's person's own machines. The pod's binding was not claimed through a pane's trade, so the take
below, from another machine of the pane's person, does not apply to it: a pane's trade takes the
name from the pod only as every trade can, once the binding has lapsed or through an account
`BROKER_SESSION_ACCOUNT_PAIRS` pairs with the pane's machine. A write of a lower generation than the
machine's live registration of the name leaves that registration as it stands, is answered it and is
logged `broker: a pane's session registration was not written: the registration holds a later
generation` at WARN, so a write an old launch sent that lands after the new launch's leaves the new
key in place; on a name registered before migration 0073 that records no person yet, it still
records the machine's person. Every other write sets the registration whole, its key, its generation
and an expiry 24 hours on, never earlier than the one it had, and clears a release. A release moves
no expiry, so a write after a release keeps the released registration's expiry where it is the later
one; nothing else of a lapsed or released registration stays. An applied write is logged `broker:
registered a pane to trade under a session name` at INFO, naming the machine, the session, the
thumbprint and generation sent and stored, and the thumbprint it replaced where it put another key
on a live registration.

The pane trades with `subject_token_type` `urn:envoy:params:oauth:token-type:pane-session`, the
registration's `machine` as its `subject_token`, its `session` and a DPoP proof of the registered
key. The exchange admits that trade only under a live, unreleased registration of that machine and
session bound to that key, only while an exchange entry lists the machine, names a person and gives
no job list, and only when no exchange entry fixes the pane's session. Where the name records the
person it belongs to, the trade is admitted only while the entry names that person, so a
registration a machine wrote while its entry named that person admits nothing once the entry names
another; a name registered before migration 0073 that records no person yet is admitted without that
check. The trade then claims the name as every trade does, under the machine's principal; where
another machine holds the name and last claimed it through a pane's trade (the column `pane` of
`oauth_session_bindings`, migration 0074, which each trade that makes or keeps its own principal the
holder sets), the trade takes it from that machine when the name belongs to the pane's person (the
person its registration records or, where it records none, the one its first machine's entry names
now), whatever the holding machine's entry names now, and logs `broker: the token exchange took a
session name for a pane from another machine of the pane's person` at INFO, so the panes of two
machines of one person trade under one name in turn, and a machine whose entry an operator moves to
another person leaves each name its panes held that records a person to that person's other
machines. This take moves no name that machine holds through any other trade, its pods' among them,
until it trades under the name through a pane again, and no name another person's identity holds;
the trade is then refused with the held-name `invalid_grant`, unless the claim takes the name as
every trade can: a binding that has lapsed, or one held by an account `BROKER_SESSION_ACCOUNT_PAIRS`
pairs with the pane's machine. A binding written before migration 0074 counts as held through a
pane's trade where its holder is the machine that first registered the name's panes and no
pod-session registration names it. The token is that session's own, built from the entry as a
registered pod's trade is: the entry's person and project under the named scope, and never
`legion-status`, the `issue-create` scope or a launcher credential. So a pane holds neither the
machine's token nor any way to mint the daemon's own session's token. A pane trade is refused `400
invalid_grant`, with the same description, for an unregistered session, a released one, a
registration bound to another key, an entry that no longer qualifies or names another person than
the name's, a session an exchange entry fixes or a `legion-daemon:` name. A trade proved with a key
other than the registration's also logs `broker: the token exchange refused a pane's trade proved
with a key other than the one its registration is bound to` at WARN, naming the machine, the session
and both thumbprints. A pane trade that asks for `read` narrows as every other trade does, and one
that asks for projects the entry does not give is refused as the entry's own trade refuses it.

The daemon releases a pane's registration as the pane ends, at
`POST /v1/oauth/exchange/pane-sessions/release`, authenticated as at the registration. The body is
exactly `{"session", "generation"}`, the generation 0 or more, and `400 INVALID_REQUEST`
otherwise. The broker marks released the caller machine's live registration of the
name when its generation is at most the one named, and answers `200 {"session", "released"}`:
`released` is 1 for a registration released after the call, by this call or an earlier one, and 0
otherwise. A registration of a higher generation, which a later launch wrote, stays live and
counts 0, so an old launch's release never ends its successor's trades. A repeat answers the
same. Nothing is deleted, no expiry moves, the name stays bound to its person, and only the
machine's next registration of the name makes the machine's registration live again. Any string
is a name: one no registration could have taken is released with nothing to release.
`BROKER_PANE_REGISTRARS` does not gate a release, so a machine taken off the list still releases
what it registered. Each release is logged `broker: released a pane's session registration` at
INFO. A release revokes no access token: one minted before the release commits lives to its own
expiry, at most `BROKER_ACCESS_TOKEN_SECONDS` later.

The Legion daemon writes each pane's registration again every 6 hours while the pane runs, and a
registration it does not write again lapses 24 hours after its last write. The token exchange
does not read `BROKER_PANE_REGISTRARS`: it honours a registration written while its entry stood
until the registration lapses or its machine releases it. So taking an entry out and redeploying
the broker stops that machine's new registrations at once and its old ones within 24 hours, and
the names it bound stay bound to their person. A broker of a build without the route answers
the daemon's registration `404`, and that daemon then starts no Oh My Pi pane.

`BROKER_POD_REGISTRATION_AUDIENCE` (optional) is an audience the pod-session route accepts for the
pod token in the body, beside the audiences `BROKER_K8S_OIDC_AUDIENCE` lists, one of which the pod
token a daemon sends today carries. The broker verifies a token of any of these audiences against the
issuer of `BROKER_K8S_OIDC_ISSUER` that the token names, and the setting needs that list. It
refuses an expired token of any of them `401 POD_TOKEN_EXPIRED`, and every other token that does
not verify, a token of none of these audiences included, `401 POD_TOKEN_INVALID`. A token it
cannot check, because the discovery document or the key set of the token's issuer cannot be read,
is no refusal: the broker answers it `503 ISSUER_UNAVAILABLE` with `Retry-After`
([What it depends on](#what-it-depends-on)). No other route accepts a token of this audience:
enrolment and every ServiceAccount login verify the audiences `BROKER_K8S_OIDC_AUDIENCE` lists
([Moving callers to another pod-token audience](#moving-callers-to-another-pod-token-audience)),
the token exchange `BROKER_EXCHANGE_K8S_AUDIENCE`, and the NATS auth service
`BROKER_NATS_K8S_AUDIENCE`. So a daemon can be handed a pod's token that registers that pod and
that no other route takes.

The broker refuses to start, naming `BROKER_POD_REGISTRATION_AUDIENCE` and the other setting, when
the audience equals an audience `BROKER_K8S_OIDC_AUDIENCE` lists, `BROKER_EXCHANGE_K8S_AUDIENCE` or
`BROKER_NATS_K8S_AUDIENCE`, since a token of it would then be spendable on that setting's routes
too. It also refuses the audience equal to the URL of an issuer `BROKER_K8S_OIDC_ISSUER` names, a
trailing `/` on either aside, naming both settings and that issuer's name, since the Kubernetes API
server takes a token whose audience is its issuer. It refuses the audience set without
`BROKER_K8S_OIDC_ISSUER` too. Unset, the route accepts the audiences `BROKER_K8S_OIDC_AUDIENCE`
lists, and no other.

The request carries the pod's own projected ServiceAccount token, which the broker verifies
against the issuer that the token names as it verifies an enrolling pod's, bar the one check it
does not make here, that the token names a pod: such a token verifies and the exchange then
refuses the registration `400 POD_NOT_BOUND`. So a registrar registers a pod whose token it holds
and no other.
A caller whose own token names a pod may not register that pod, `403 POD_CALLER_IS_THE_POD` — a
pod that wrote its own row would pick the session name it writes under, including a name a sibling
pod holds. The refusal reads the caller's own token, so it never holds a caller whose token names
no pod, such as one `kubectl create token` mints: whoever mints one for a registrar's account
registers every pod whose token they hold, of each account an entry pairs with it, the pod they
run in included.

The route checks the list before the caller's own pod, so listing a session account in
`BROKER_SERVICE_LOGINS` for `agent-secrets enroll --pod` (above) gives its pods no authority to
register a pod: a login no entry names is refused `403 POD_REGISTRAR_NOT_LISTED` for every pod,
its own included. An entry that pairs such an account with itself lets its pods register one
another, and only by token: a pod registers another only while it holds that pod's own token, and
a pod holding its own alone registers no pod, since its own is the one `POD_CALLER_IS_THE_POD`
takes away. A pod that does hold a sibling's registers it, which is how one generation of a rollout
registers the next. The authority goes no wider than the cluster's own rights to mint or read a
pod's token — the same kind of access over that pod's account as the paragraph that opens "Whoever
can get a token" (below) names over a listed one — and it stops short of them: the caller needs a
`BROKER_SERVICE_LOGINS` token of its own and a `BROKER_POD_REGISTRARS` entry that pairs its
account with the pod's, and the pod's account must be one `BROKER_EXCHANGE_ACCOUNTS` or
`BROKER_EXCHANGE_JOB_ACCOUNTS` lists, `403 POD_ACCOUNT_NOT_LISTED`. A deployment that does not
want that pairs no such account with itself.

A release (below) belongs to the account the caller logs in as, not to the caller's pod. Every pod
of an account paired with itself can log in as that account: the pair registers nothing unless
`BROKER_SERVICE_LOGINS` lists it. So each such pod can release every registration that account
wrote, a sibling's included, by session name alone. It needs no token of that sibling. The token
exchange then refuses the sibling's trade under that name until the account registers that pod
and name again. Every pod that runs as any registrar's account can log in as that account in the
same way and release every registration that account wrote. So list as a registrar only an
account whose pods may end the trades of every pod that account registers. An account paired with
itself is the common case of an account whose pods may not.

An account `BROKER_EXCHANGE_READ_ACCOUNTS` lists (below) is refused `409 SESSION_FIXED`, as is an
account whose `BROKER_EXCHANGE_ACCOUNTS` or `BROKER_EXCHANGE_JOB_ACCOUNTS` entry fixes a session, or
a list of them: such an entry fixes the names its tokens carry, so its pods need no registration.
A daemon that stops registering costs its pods their writes within the registration's own retention
(24 hours past the last write). Do not list such an account in `BROKER_API_ACCOUNTS` as well: that
is the separate list of the callers that relay a person's decisions and read tokens back.

A registration may also name the thumbprint of the key that session's own role proves
(`thumbprint`, 43 base64url characters, else `400 THUMBPRINT_INVALID`). The broker then admits a
trade for that session only with a DPoP proof of that key, and refuses one proved with another
`invalid_grant`, naming the session. The roles of one Legion issue pod read one exchange token and
are registered for one pod, so this is what keeps one role from trading for another role's
session; the Legion daemon names each role's key. A later write by the same registrar that names
no key keeps the one the registration names, unless that registrar released the registration
(below), and a registration that names none, as a session pod's is, admits any key of that pod.
A Legion daemon's `exchange_audience` waits for three changes of plan E, and this release holds all
three. In the daemon and its worker image, t-e-53 makes a role trade with its own key, and t-e-39
has the daemon choose each Oh My Pi role's session id rather than take its agent's report. Before
t-e-53, a role's own trade is refused. In this broker, t-e-41 (dispatch://INFRA-4424) is the
registrar list above, and the session-name binding and the release below. Before t-e-41, any
`BROKER_SERVICE_LOGINS` account can register a pod, its own daemon's among them, for another
claim's session. So a deployment sets `exchange_audience` only once its daemon, the daemon's worker
image and this broker run this release or a later one, and only once `BROKER_POD_REGISTRARS` is
set. The daemon already holds each session id to the claim of its project that first recorded it
(t-e-54) and registers no session another of its claims holds.

A registration may also name its `generation` (0 or more, 0 when absent; a negative one is
`400 GENERATION_INVALID`), the registrar's own order of its writes for that pod and session. The
broker applies a registrar's write to a registration of its own that it has not released only when
its generation is at least the registration's, and answers the registration as it stands after the
write, its generation included when it is not 0. The Legion daemon sends a role's launch
generation, so a write its old incarnation sent, which the broker commits only after the new
incarnation's, changes nothing and cannot put the old key back. A registrar that sends none, as a
session watch does, writes 0 as before and is answered no generation, exactly as before. A write
that takes a registration whole (below) is applied whatever its generation.

A session name belongs, for good, to the registrar that first registered it. Each registration
records the login account of the caller that wrote it, and the name's first registration binds the
name to that account in the table `pod_session_registrars` (migration 0039). A registration of a
bound name by another registrar, for any pod, is refused
`409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR`, naming the session and the registrar that holds it,
and the broker writes nothing, whether the holder's registrations of the name are live, lapsed,
released or swept. The registrar that holds a name registers any number of pods for it, as a
relaunch does. No sweep and no route moves or removes a binding, so a daemon that stops using a
name keeps it. The broker logs the refusal at WARN, `broker: a pod's session registration was
refused: another registrar holds the session name`, naming the registrar, the holder, the pod and
the session.

An applied registration also records the pod token's verified account in the nullable `verified_account` column of that permanent binding, and the URL of the issuer that signed the token in its nullable `verified_issuer` column (migration 0066).
The URL is the one `BROKER_K8S_OIDC_ISSUER` gives that issuer, as a launcher credential and an enrollment record their issuer.
A delegation reads it back as that issuer's current name, so renaming an issuer, or moving from one bare issuer URL to named issuers, keeps the stored evidence's meaning, and a name moved to another URL takes none of it.
The broker writes both columns in one statement of the same read-committed transaction, after the generation/key write applies.
A token whose issuer the broker cannot name as a URL is still registered, since the pod's own trade needs the registration, but that applied write clears both columns, so no earlier pod's evidence stays with the new pod.
Ignored lower generations and refused or failed registrations preserve the previous evidence.
There is no guessed account or issuer backfill.
Older broker writers omit the columns and do not erase evidence a newer writer stored.

So two daemons listed for one pod account register no pod, their own or each other's, under a name
the other holds, and the exchange admits a pod under a name only when the registrar that holds the
name registered that pod. Of two daemons' first writes of one name at the same moment, exactly one
is applied, since the second write's binding of the name waits for the first's to commit and then
finds the first registrar.

The token exchange refuses a pod's trade under a live registration that another registrar wrote,
or under a name bound to no registrar, `invalid_grant`, with a description that begins
`session_name_not_this_registrars:` and names the session, never the registrar that holds it. The
route writes no such registration: such a row was written by something other than this release's
route.
Like the refusal of a released registration (below), that refusal is final: both clients stop on
it rather than trade again, since only the holding registrar's registration of that pod admits it,
or, under a name bound to no registrar, a registration that binds the name to the pod's registrar.
A pod that no registration names keeps the `pod_session_not_registered:` refusal. The broker logs
each case at WARN on a line of its own. For a name another registrar holds, the line is `broker:
the token exchange refused a pod's trade under a session name another daemon holds`, naming the
principal, the pod, the session, the registrar that wrote the registration and the holder. For a
name bound to no registrar, the line is `broker: the token exchange refused a pod's trade under a
session name bound to no daemon`, naming the principal, the pod, the session and the registrar
that wrote the registration.

The registrar is the daemon's login account, never its service, which every Legion daemon shares,
nor its pod, which a restart changes. So a daemon whose login ServiceAccount changes is a new
registrar, and it cannot register the names its old account bound: the broker refuses it
`409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR` for each of them, for good, after the old account's
registrations lapse or are released too. No route moves a binding to another account yet. Today's
Legion daemon reads that `409` as permanent: it logs it and does not write that registration again
for that role's process.

A daemon releases the session names it registered at `POST /v1/oauth/exchange/pod-sessions/release`,
with the same login as the registration route, which answers `401` for a token that does not verify,
`403 ACCOUNT_NOT_LISTED` for an account `BROKER_SERVICE_LOGINS` does not list or lists without the
issuer that signed its token and that is no person's pod's, `403 PERSON_ACCOUNT` for an account
`BROKER_POD_OPERATORS` maps to a person or a person's pod's account (below), `429` with
`Retry-After`, and `503 ISSUER_UNAVAILABLE` with `Retry-After` for a token it
cannot check because the discovery document or the key set of the token's issuer cannot be read.
`BROKER_POD_REGISTRARS` does not gate a release, since a release touches only the registrations of
the account the caller logs in as. A registrar whose entry was taken out therefore still releases
what it registered, unless `BROKER_POD_OPERATORS` then maps its account to a person: the route
refuses that account `403 PERSON_ACCOUNT`, so a registrar that is to be mapped releases its
registrations before it is mapped. A release is that account's, not the caller's pod's. So every pod
of an account paired with itself can release every registration that account wrote, by session name
alone (above). The Legion daemon calls this route from an operator's `legion claims release-names`
when its `exchange_audience` is set: before it frees any of a claim's names, it sends the session
ids among them in one call, tries it up to three times, a second and then two apart, and frees them
only after a `200` whose `sessions` counts the distinct names it sent. Any other answer frees
nothing: the daemon refuses the release `503`, which a run again can change, or `502` for a `4xx`
other than `404`, `405` and `429`, which a run again answers the same. No try goes before the wait a
`503`'s `Retry-After` asks for, read as at most a minute, has passed, and a try the release's bound
leaves no room for is not sent. A daemon with no
`exchange_audience` registers no pod session and makes no release call.

The body is `{"sessions": ["<name>", ...]}`. A list that is missing, `null` or empty, or that holds
more than 4096 entries counted as sent, is `400 SESSIONS_INVALID`, and a body over 1 MiB is
`413 REQUEST_TOO_LARGE`. An unknown field, a body that is not JSON, and an entry that is not a
string are `400 INVALID_REQUEST`. A `null` entry is not a string, so the broker refuses it
`400 INVALID_REQUEST` too, naming its index.

Any string is a name, the empty string included: one the registration route could never have
taken matches no registration, so it is released with nothing to release. The broker drops such a
name before it queries its store. That also keeps a NUL byte (JSON's `\u0000`) out of the query:
Postgres refuses a NUL byte in text, so without the drop the release would fail with a `500`.

In one transaction, the broker marks released every live registration of each named session that
the caller's account registered, whichever of its pods wrote it. It deletes nothing, moves no
expiry, and neither touches nor reveals a registration of another registrar. The answer is `200`
with `sessions`, the number of distinct names asked, and `released`, the number of that account's
live registrations of those names that are released after the call. A repeat of the call answers
the same and changes nothing, so a retry after a lost answer is safe.

Every other answer releases nothing, a `404` or `405` from a broker of an older build included.
The broker logs each release at INFO, `broker: released a registrar's pod-session registrations`,
naming the registrar, the number of names and the number of registrations released.

From the release's commit, the token exchange refuses a pod's trade under a released registration
`invalid_grant`, with a hint that names the session. That refusal is not the
`pod_session_not_registered:` one that both clients trade again on: no later trade cures it, and
only the registrar's next registration of that pod and name makes it live again. The broker logs
it at WARN, `broker: the token exchange refused a pod's trade under a registration its registrar
released`, naming the principal, the pod, the session and the registrar.

A released registration stays until it expires, at most 24 hours after its last write. The name
stays bound to its registrar after that too, as every name stays bound to the registrar that first
registered it (above), so a release hands no name to another daemon. The registrar's next write of
that pod and name takes the registration whole: its key, its generation and its expiry become that
write's, so a later claim may count its generations from lower. A registrar stops every write of
the names it releases before it releases them, its renewal and any write in flight included, since
a registration write after the release makes that registration live again.
Release ends pod exchanges only.
It does not remove the permanent verified account or end the daemon's registered-session
delegation authority.
Transient expiry and sweep preserve that evidence too.

A release revokes no access token. A token minted before the release commits, or by an exchange
that read the registration just before, lives to its own expiry, at most
`BROKER_ACCESS_TOKEN_SECONDS` (900 seconds by default) after the release.

The token exchange does not read `BROKER_POD_REGISTRARS`: it honours a registration written while
its entry stood until the registration lapses or its registrar releases it. So removing an entry
and redeploying the broker stops that registrar's new registrations at once and its old ones
within 24 hours. The names that registrar bound stay bound to it: no other registrar registers
them once the entry is gone, and no route moves them yet.

A registration that a broker of a build before migration 0038 wrote names no registrar. It holds
no name, and no exchange honours it: the exchange answers it as it answers no registration at all,
with the `pod_session_not_registered:` refusal. The next admitted write of its pod and name takes
it whole. Such a registration comes from before the migration, from a replica of an older build
while the broker rolls, or from a rollback.

Rolling the broker back past the release that brought migration 0032 drops the binding without a
word: an older broker reads no key or generation, so it admits a trade for a bound session proved
with any key of that pod, and its route refuses a body naming `thumbprint` or `generation` with
`400`, so the daemon's registrations fail. Unset `exchange_audience` in every Legion daemon before
you roll the broker back past this release.

Rolling the broker back past the release that brought migrations 0038 and 0039 drops the
session-name binding and the release without a word: an older broker reads neither the binding,
the registrar nor the release mark, so its exchange honours a released registration and a
registration of any registrar, and its route takes a registration from every account
`BROKER_SERVICE_LOGINS` lists. The table
`pod_session_registrars` stays, and an older broker neither reads nor writes it, so a roll forward
finds each binding as it stood before the rollback. Unset `exchange_audience` in every Legion
daemon before you roll the broker back past this release. In a roll either way, the binding holds
only once no broker replica of an older build takes registrations, because such a replica's write
neither checks the binding nor sets the registrar, and another daemon's write through it can
extend a lapsed registration that the daemon a name is bound to wrote, which the newer replicas'
exchange then honours.
Rolling the broker back past the release in which each key says who decides its requests leaves
the column `requests.judge_until` in place, which an older broker never reads, so a request the
newer broker held for the judge is an ordinary card on the older one. An older broker also refuses
a rules file that gives an entry `guidance` or no `hosts` (`unknown field "guidance"`, or the
entry's `no host`) and does not start with one. Put the rules file back to one without either
before you roll the broker back past this release.

Rolling the broker back past the release in which a key's judge and guidance became its own tags
gives the judge nothing: an older broker reads them from the profiles file's `proxy` blocks, and
ignores the `judge` and `guidance` tags, so every request goes to its person until the file sets
them again. A broker of this release refuses a profiles file that still sets `judge` or
`guidance` on a profile, naming the tag to write instead, and does not start with one: tag the
keys (`agent-secrets secret retag <NAME> --judge <seconds> --guidance '<text>'`) and take the two
fields out of the file before you roll this release out. A profile behind a kind is served with
its source's `judge` seconds in its fingerprint, where its block held them, so tagging the source
with the seconds its block held and then taking the two fields out ends no grant. Tag it with
other seconds, or leave it untagged, and each live grant of that profile ends at the first broker
of this release.

Whoever can get a token for a listed account logs in as its service. Kubernetes access control on
the daemon's namespace is that boundary: anyone who may create pods there naming the account,
create `serviceaccounts/token` for it, or exec into the daemon's pod and read its token file can
get one. Deleting the daemon's ServiceAccount stops new tokens, but a token already issued keeps
verifying until it expires, at most an hour after it was minted, because the broker checks tokens
against the published keys of the token's issuer rather than asking the API server. A token login
spends its source address's rate-limit bucket before its token is verified and its account's own
after, so a daemon behind an address other callers share is held to that address's bucket. A login
whose token verified and that the broker then could not complete (a 5xx, such as while its database
is away) spends neither bucket, and one answered `503 ISSUER_UNAVAILABLE`, a token the broker could
not check because the discovery document or the key set of the token's issuer could not be read,
spends no address request, the one bucket it reached; any other failure before the token verifies
keeps its address request. So the daemon's retries through either outage leave it free to log in
once the outage ends. Set `BROKER_TRUSTED_PROXY_HEADER` behind a proxy, so each caller is keyed on
its own address, and keep the daemon's and its pods' traffic to the broker on their own pod
addresses rather than translated to a node's or a gateway's. The daemon renews halfway through its
credential's life, which carries it through brief contention for its address's bucket; a caller
that keeps that bucket drained for the rest of the credential's life stops it logging in.

A service login a person approved through a device code before this broker keeps working until
it expires, at most `BROKER_LAUNCHER_CREDENTIAL_SECONDS` (30 days by default) after its approval:
nothing refreshes it.

`BROKER_POD_OPERATORS` maps a Kubernetes ServiceAccount to a person, so that a pod running as that
account acts as the person on the terms of the person's dev box
([Concepts](/legion/broker/concepts/#a-persons-pod)). It takes whitespace-separated
`<email>=<service account>` entries, for example
`BROKER_POD_OPERATORS=ada@example.com=system:serviceaccount:example-ns:ada`. The email is the
person as they sign in, in lower case. A person may have several accounts, and each account maps
to one person. Unset, the setting maps no account. Each mapped account logs in with its own token
under a login service of its own, so it needs a `BROKER_SERVICE_LOGINS` entry, such as
`person-ada=system:serviceaccount:example-ns:ada`. An entry here names no issuer, as a
`BROKER_POD_REGISTRARS` entry names none: the pod's token is taken only from the issuers the
account's `BROKER_SERVICE_LOGINS` entry names, so a token of another issuer is refused
`403 ACCOUNT_NOT_LISTED`, as every account's is, and a token whose issuer the broker cannot read is
answered `503 ISSUER_UNAVAILABLE` with `Retry-After`. No `BROKER_SERVICES` or `BROKER_VM_SERVICES`
entry may name that login service, and no `BROKER_SERVICES` entry may bind the account. The broker
refuses to start, naming the entry or the account, on:

- an entry that is not `<email>=system:serviceaccount:<namespace>:<name>`, or whose person is not a
  lower-case email;
- a namespace's `default` account, which every pod there that names no account runs as;
- an account given twice;
- a mapped account that `BROKER_SERVICE_LOGINS` does not name;
- a mapped account whose login service a `BROKER_SERVICES` entry names, since a secret could then
  name that service as its owner;
- a mapped account that a `BROKER_SERVICES` entry binds, since a launcher logged in as that service
  could then enrol the person's pods as its own workers;
- a mapped account whose login service a `BROKER_VM_SERVICES` entry names, since the broker
  registers those services as owners a secret may name too;
- a mapped account that `BROKER_EXCHANGE_ACCOUNTS` maps to another person or lists with no person;
- a mapped account that a `BROKER_POD_REGISTRARS` entry names as its registrar, since the person's
  pod would then choose the session names other pods exchange under (a mapped account on the pod
  side of an entry is not refused);
- a mapped account that a `BROKER_EXCHANGE_READ_ACCOUNTS` entry names, since the exchange would
  then mint the person's pod a read-only token that names a service and no person;
- a mapped account that a `BROKER_EXCHANGE_JOB_ACCOUNTS` entry names, since the exchange would
  then mint the person's pod a job's token that names the account as its service and no person
  and reaches the entry's projects;
- a mapped account that a `BROKER_API_ACCOUNTS` entry names, since that caller's routes relay
  approvals in the name the caller gives;
- a mapped account that a `BROKER_NATS_SERVICES` entry names, since the person's pod would then be
  answered as that service: by the NATS auth service with that service's NATS grant, and, for an
  edge-listener entry, also by `GET /v1/project-repositories`;
- a mapped account that either side of a `BROKER_SESSION_ACCOUNT_PAIRS` pair names, since a pair
  lets each account take the session names the other holds.
- a mapped account that a `BROKER_SESSION_HANDOVERS` entry names in `to` or, as a pod principal,
  in `from`, since a person's account shares no session name with another principal.

A mapped account on the pod side of a `BROKER_POD_REGISTRARS` entry is not refused, so a daemon may
register a person's pod under a session name. The registration's body carries that pod's token, and
unless `BROKER_POD_REGISTRATION_AUDIENCE` is set it is a token of an audience
`BROKER_K8S_OIDC_AUDIENCE` lists, which the broker also takes when the person's pod logs in, so the
daemon then holds a token that acts as the person. For such an entry, set
`BROKER_POD_REGISTRATION_AUDIENCE` and hand the daemon the pod's token of that audience, which no
other route accepts.

The pod enrols itself with `agent-secrets enroll --pod --service <its login service>`, which names
no session. It names its Dispatch projects as the person's session does, with
`AGENT_SECRETS_PROJECTS` or `--projects`; a restricted member's pod enrols nothing, whatever it
names (`403 RESTRICTED_MEMBER_ENROLLS_NOTHING`, [Concepts](/legion/broker/concepts/#a-persons-pod)).
Its login, made with its own projected token, carries the person, and so does its
enrollment: the person's agent-tier secrets go to it at once, the person's human-tier secrets wait
for the person's approval, and another person's secret waits for its owner's. A token of the
account that is bound to no pod, such as one `kubectl create token` mints, logs in for no person
and enrols nothing. The login enrols its own pod alone: another pod of the account and a pod of any
other account are each refused `403 POD_SELF_ENROLL_ONLY`, and a session name is refused
`403 POD_SELF_ENROLL_NO_SESSION`. The pod lists and revokes none of the person's machine logins
and grants, and stores nothing in the person's containers: `GET /v1/operator/machines`,
`POST /v1/operator/machines/{id}/revoke`, `GET /v1/operator/grants`,
`POST /v1/operator/grants/{id}/revoke` and `PUT /v1/operator/containers/{name}` refuse its login
`403 PERSON_POD_LOGIN`. The person does those from a box or from Dispatch. The routes
a service calls as itself refuse the mapped account `403 PERSON_ACCOUNT`, whether or not its token
is bound to a pod, so it registers no pod's session. Whoever can run a pod as a mapped account, or
get a token bound to such a pod, acts as its person: Kubernetes access control on that account's
namespace is the boundary, as it is for a service's account above.

Dispatch's machine-login page lists that login to its person alone, and only that person may
revoke it, whichever of the account's pods or tokens made it. A revoke ends every enrollment the
login made, with their grants, and does not last: the pod logs in again with its token, under a
new credential, the next time it enrols. To stop the pod logging in, take the account out of both
`BROKER_POD_OPERATORS` and `BROKER_SERVICE_LOGINS` and redeploy the broker. Taking it out of
`BROKER_SERVICE_LOGINS` alone refuses the start. The enrollment the pod already holds keeps
renewing until its login is revoked or the pod stops renewing it, as the list below says.

The broker reads the setting when it starts, so a change is an edit and a redeploy of the broker.
Every decision of what a pod may do reads the setting as it is then, while the stored records keep
the person each enrollment was made for. After the deployment removes an entry, or moves it to
another person:

- the enrollment the pod holds keeps renewing, and the broker answers each of its calls as its
  account's own, for no person, also after a move: the first person's agent-tier secrets wait for
  that person's approval, and a shared agent-tier secret is still granted. A broker with
  `BROKER_PROJECT_ACCESS_URL` still asks Dispatch about the first person, the one the pod was
  enrolled for: when Dispatch calls that person a restricted member, the pod is denied every secret
  `restricted-member`, a shared agent-tier secret included, and each grant it holds ends at its
  next use, whatever the items below say; while Dispatch cannot say what kind of member that
  person is, each secret request, release and new airlock call of the pod is refused
  `503 MEMBER_KIND_UNCHECKABLE`;
- the pod and the person's other sessions can no longer read or cancel each other's requests.
  The broker answers `403 NOT_YOURS`, or `404 NOT_FOUND` if the caller cannot see the request's
  private project. The pod can still read and cancel its own requests. Restoring the entry
  restores their shared ownership of requests;
- a request for a shared secret keeps the Inbox it was listed in when it was made, since the broker
  records the person responsible for a request once, as it makes the request. So a request the pod
  made before the change still waits in the first person's Inbox alone, also after a move, until
  someone decides it, the pod cancels it or it expires. Anyone signed in may still decide it from
  its page. A request the pod makes after the change waits in every person's Inbox;
- an automatic grant of the person's own agent-tier secret, which the pod got because it acted as
  the person, stops releasing (`GRANT_NOT_LIVE`) and is not given back to a new request, so the
  pod's next request for that secret waits for the person. It is not revoked, and putting the entry
  back makes it release again;
- a grant a person approved stands on that approval. It keeps releasing, whoever approved it, until
  it expires, its approver revokes it, the policy refuses it to the account, or the enrollment ends,
  unless Dispatch calls the first person a restricted member or cannot say, as the first item says;
- a grant of a secret whose `requesters` tag names the person ends for good
  (`requester-not-listed`), and putting the entry back does not revive it;
- the pod's login keeps the first person until the pod logs in again, and lives at most an hour.
  Meanwhile it enrols nothing and revokes nothing (`403 OPERATOR_MISMATCH`), and the operator
  routes still refuse it `403 PERSON_POD_LOGIN`. The pod's next login carries no person after a
  removal, and the second person after a move;
- the pod's own login cannot end the enrollment it holds. That enrollment ends at a revoke of the
  pod's login: after a removal anyone signed in may revoke it, since the login is a service's
  again, and after a move only the second person may. It also ends once the pod stops renewing it,
  when its lease lapses, as `BROKER_LEASE_SECONDS` and `BROKER_SWEEP_SECONDS` say in the
  [configuration reference](/legion/broker/reference/config/)
  ([when no broker is serving](/legion/broker/concepts/#when-no-broker-is-serving));
- after a move, the pod enrolling again in the same slot with the same key gets that old
  enrollment back, and another key in that slot is refused `409 ALREADY_ENROLLED`. So in that slot
  the second person's access starts only once the old enrollment ends, and a new slot is a new
  enrollment, the second person's. `agent-secrets whoami` reads the enrollment's record, so for the
  old enrollment it still names the first person;
- the grant log (`GET /v1/grant-log`) and the record of each request's approval keep naming the
  first person, since they read the enrollment's record.
  Their **Live grants** (`GET /v1/grants`) lists only the pod's grants whose recorded approver is that person or a group the broker lists them in, and names no operator on them, since the pod no longer acts for them.
  They end such a grant as its approver or as a member of its approver group, and a grant of the pod whose approver is `anyone` as any full member who may see it may, withholding nothing from the pod.
  A grant the policy gave the pod without asking names no approver, and the pod acts for no person, so that grant is on no person's list, as a service's pod's grant is: revoking the pod's login ends it, as its expiry does.
  A grant of a private project the first person is not on, which the pod may get through its exchange entry, is hidden from them as from anyone outside the project, unless it names them as its approver.
  Each new request's `request.created` row records, in its own detail, the person the broker decided for: none.

After a move, have the second person revoke the pod's login on Dispatch's machine-login page, which
ends the old enrollment, or replace the pod.

A broker of an earlier release reads a person's pod login as that person's own machine login, since
it holds an operator. Such a broker lets the login enrol a session under the name of one of the
person's box sessions and take that session's grants, end the person's box sessions, and call the
four operator routes above. It also answers the pod's enrollment as the person whatever this
setting says. A roll serves the previous release beside this one against one database
([running more than one pod](#running-more-than-one-pod)), so:

- set `BROKER_POD_OPERATORS` only in a deploy after every broker replica runs this release;
- before you roll the broker back to an earlier release, remove every entry and redeploy, then
  revoke on Dispatch's machine-login page each login that a mapped account made, which anyone
  signed in may do once its entry is gone and which ends the enrollments that login made. Roll
  back only after that. The pods log in again with no person, so no login or enrollment that
  carries a person is left for the earlier release to read.

`BROKER_PERSON_ROSTER_GROUPS` serves people's pods with no setting that names any person or any
person's account ([Concepts](/legion/broker/concepts/#a-persons-pod)). Such pods run in role
namespaces of one cluster, each pod as its namespace's one ServiceAccount, `agent-session`
(`system:serviceaccount:engineering:agent-session`), and each names its person on the pod label
`agent-session/owner`: the part of the person's email before its @, which the broker joins with
`BROKER_PERSON_DOMAIN` and lowercases. The setting takes whitespace-separated
`<namespace>=<group address>` entries, each a role namespace and the Google group of that role's
people, whose members the broker reads as it reads a secret's group: as the reader account
`BROKER_DIRECTORY_ACCOUNT` names, nested groups included, once an hour. Four settings go with it:

```sh
BROKER_PERSON_ROSTER_GROUPS='engineering=engineering@example.com research=research@example.com'
BROKER_PERSON_POD_ISSUER=first
BROKER_PERSON_POD_API=https://k8s-api.internal.example
BROKER_PERSON_POD_ACCOUNT=pod-reader@example-project.iam.gserviceaccount.com
BROKER_PERSON_DOMAIN=example.com
```

`BROKER_PERSON_POD_ISSUER` is the name, in `BROKER_K8S_OIDC_ISSUER`, of the issuer of the cluster
those pods run on: an account of a roster namespace is a person's pod's only in a token of that
issuer, since the same namespace in another cluster is another namespace. `BROKER_PERSON_POD_API` is
the base URL of that cluster's API server, https with no path, or http to a loopback host for a run
on one machine, since the reader account's token goes to it. `BROKER_PERSON_POD_ACCOUNT` is the
user-managed Google service account the broker reads that cluster as. The broker mints its access
token, with the scopes `https://www.googleapis.com/auth/cloud-platform` and
`https://www.googleapis.com/auth/userinfo.email`, at IAM Service Account Credentials'
`generateAccessToken` with its own credential, as it mints the directory reader's, and sends it to
that API server alone. GKE names a Google service account by its email only for a token that
carries `userinfo.email`, and by its numeric id otherwise, so RBAC bound to the account's email
admits it only with both. The account is held to the rule `BROKER_DIRECTORY_ACCOUNT` is
held to: no `BROKER_SERVICE_ACCOUNT_SECRETS` entry may bind it, since a grant of that secret would
release the token the broker reads every person's pod with, and it is no Google-managed service
agent. The deployment must grant:

- the broker's own Google identity `roles/iam.serviceAccountTokenCreator` on that account;
- that account, on the cluster, `create` on `tokenreviews.authentication.k8s.io`, which is
  cluster-scoped, `get` on `pods` in each roster namespace, and `get` on
  `sandboxes.agents.x-k8s.io` in each namespace `BROKER_PERSON_POD_ATTESTED_AFTER` names, and
  nothing else;
- that account whatever the cluster's provider needs before a Google account reaches the API
  server at all: on GKE, `container.clusters.get`, which `roles/container.clusterViewer` holds,
  for example.

A pod of a roster namespace that runs as that namespace's `agent-session` account is a person's
pod, unless a `BROKER_SERVICE_LOGINS`, `BROKER_SERVICES` or `BROKER_POD_OPERATORS` entry names that
account: an account one of those settings names is that setting's, whatever its namespace. Every
other account of a roster namespace is no person's pod's. A person's pod logs in with its own
projected token, with no `BROKER_SERVICE_LOGINS` entry, under the one login service `person`, which
no setting may name, and enrols with `agent-secrets enroll --pod` and no `--service`. At the login
the broker verifies the
token and asks the cluster about it: it creates a TokenReview of the token, for each audience it
takes a pod's token for (`BROKER_K8S_OIDC_AUDIENCE` and `BROKER_EXCHANGE_K8S_AUDIENCE`), so the
token of a deleted pod stops working at once, and it gets the pod the review names, whose UID must
be the token's. That pod's owner label must name a person whom the roster group of the pod's
namespace lists in a read two hours old or newer. The login records that person as its operator.
The enrolment asks the cluster again, and the label must still name the login's person. The pod's
session is named for the pod's UID, `pod/<UID>`, from the pod's own token, and never for the pod's
name, which whoever creates the pod chooses: every person's pod of a namespace runs as one account,
and no other pod, of any person, can take that session. Its grants are bound to the UID: a
replacement pod, a StatefulSet's included, is a new session and asks the person again for each
human-tier secret, and the same pod enrolling again names the same session and takes its grants
back. A session name the pod states is refused `403 POD_SELF_ENROLL_NO_SESSION`.

In a namespace `BROKER_PERSON_POD_ATTESTED_AFTER` names, the enrolment also reads the pod's
controller Sandbox, as the token exchange does: a pod created after the namespace's cutoff, whose one
controller is a live Sandbox of the UID the pod names, on which the session watch recorded an Oh My
Pi session id in `agent-session/recorded-omp-session`, enrols under that session id, and its grants
follow its person, as the person's own session's grants do. The watch writes a moved session's id
on its Sandbox only after Dispatch consumed that session's own move reservation, and admission lets
only the watch write it. So a session moved from the person's dev box into a pod takes the live
grants the box session held, and a replacement pod of the same Sandbox takes the live grants of the
pod before it, each with no second approval. A Sandbox the cluster does not answer for refuses the
enrolment `503 CLUSTER_UNAVAILABLE`, as a pod read does, so an outage never enrols a recorded pod
under `pod/<UID>`. The broker reads the record at the enrolment alone and never renames an
enrollment: a pod that enrolled before the watch wrote the record keeps `pod/<UID>` until a new
enrollment of it is made, after the earlier one has ended. A dev box or sign-in session that names
the session takes nothing from a pod of it whose enrollment is still live: only another pod of the
session does, and a box takes the pod's grants only once the pod's enrollment has ended. Another
person's pod recorded under that session takes none of its grants, since its grants follow its own
person, and while the first person holds the session's name its enrolment is refused
`403 SESSION_HELD`.

Each renewal must carry the pod's token and asks the cluster again, so a deleted pod's enrollment
lapses one lease later at most. A cluster that does not answer refuses the login, the enrolment or
the renewal `503 CLUSTER_UNAVAILABLE` with `Retry-After`, deciding nothing; the pod asks again, and
its enrollment lapses only if the cluster stays silent for a whole lease (`BROKER_LEASE_SECONDS`).
Every signed call of the enrolled pod, and every decision about its requests, asks the roster again,
and not the cluster. Each such decision reads the roster group once, and that one reading decides
it whole, so a reading whose age crosses the two hours while the decision runs never reads as the
group dropping the person. Once a fresh read of the roster group drops the person, the pod acts for
nobody, and each of its calls is refused as an enrollment that is not live (`PROOF_INVALID`, or
`ENROLLMENT_NOT_LIVE` on a renewal), which is final: `agent-secrets renew` stops on it. While the
group has no read two hours old or newer, it admits nobody, and its answer says nothing about the
person: each call, the login, the enrolment and the renewal are refused
`503 ROSTER_UNAVAILABLE` with `Retry-After`, and the airlock carries none of the pod's grants,
which stay live. `agent-secrets renew` retries a 503, so a read that lands before the lease ends
keeps the same enrollment; a stale window longer than the lease lets it lapse, and the pod then
enrols again with its own token. Before answering a roster refusal, the broker compares the proof
key with the enrollment's key, so a caller holding only an enrollment id gets `PROOF_INVALID`
and draws neither refusal nor its warning.
[Troubleshooting](/legion/broker/guides/troubleshooting/#a-persons-pod) gives each refusal of a
person's pod. The routes a service calls as itself refuse a person's pod's account
`403 PERSON_ACCOUNT`, whatever the cluster or the roster says of it.

Dispatch's machine-login page lists the pod's login to the person the login recorded, the owner its
label named when it logged in, alone, and names them as its person. Only that person may revoke it,
also while the roster refuses them. A revoke ends every enrollment the login made, with their
grants, and does not last: the pod logs in again with its token, under a new credential, the next
time it enrols. Once the pod's namespace leaves `BROKER_PERSON_ROSTER_GROUPS`, or
`BROKER_SERVICE_LOGINS` or `BROKER_SERVICES` names its account, the login is no person's: it
authenticates nothing, and the page lists it as a service's login, which anyone signed in may
revoke. Once `BROKER_POD_OPERATORS` maps the account, the login is that entry's person's to list
and revoke, as every login of a mapped account is. To keep a person's pods out, take the person out
of the roster group, which the broker reads within the hour, or the namespace out of the setting.

A person's pod also trades its projected token, of an audience `BROKER_EXCHANGE_K8S_AUDIENCE`
names, at the token exchange (`POST /v1/oauth/token`) for a Dispatch token that acts as its
person, when no `BROKER_EXCHANGE_ACCOUNTS`, `BROKER_EXCHANGE_READ_ACCOUNTS` or
`BROKER_EXCHANGE_JOB_ACCOUNTS` entry lists its account. The exchange asks the decision the login
asks: no setting names the account, the cluster accepts the token for a live pod of that UID, the
owner label names a person and the namespace's roster group lists them now. The token carries the
project scope `person`, the projects the trade names (`projects`), each of which Dispatch must say
the person sees (with `BROKER_PROJECT_ACCESS_URL` unset, a trade naming a project is refused naming
the setting), and the session the trade names, held for the person as the names of the person's
machine logins are, so the trade needs no `BROKER_POD_REGISTRARS` registration. Envoy reads it as
the person's own, `person:<email>`, as it reads the person's dev box token. A trade naming no
session or a `legion-daemon:` session is refused, as a machine login's is. With
`BROKER_PROJECT_ACCESS_URL` set, the trade of a person Dispatch calls a restricted member is
refused, whatever it names, and while Dispatch cannot say what kind of member the person is, the
trade is refused `temporarily_unavailable` and mints nothing, as a machine login's trade is. A
cluster that cannot be asked is refused `temporarily_unavailable` too. The token records no
credential creation time (`credential_created_at`).

Dispatch marks such a token as a person's pod's and refuses it the person's decisions on their
asks, `403 PERSON_POD_TOKEN`: an answer or an approval (`POST /api/v1/asks/{id}/answer`, `PUT
/api/v2/asks/{id}/state` with state `answered`), a decline (`POST /api/v1/asks/{id}/decline`,
state `declined`), a hand-on to another person (`PUT /api/v1/asks/{id}/asked-of`, `PATCH
/api/v2/asks/{id}` with `asked_of`), and the close without an answer of an approval request
another session asked for (`POST /api/v1/asks/{id}/resolve`, state `resolved` or `retracted`),
which only the asking session or the person may make. An agent in the pod acts for its person, and
each of these is the person's own decision. Nothing is recorded, and the person makes the same
decision from their own box. Every other write the pod's token makes stands: its session's resolve
or retract of an ask it asked itself, its close of a question another session asked, and its reword
of another session's ask, each recorded as the pod's session and never as the person, where the
person's own token's close or reword of another session's ask is recorded as the person; and an
agreement mark on an answer, which records the agent that made it as any of the person's agents'
marks do. The routes that settle a review, a decision's Keep or a credential need the scope
`approve`, which no person's pod's token holds.

Whoever may create a pod in a role namespace chooses its owner label, so within a role each member
can run a pod that acts for another member: the role's members trust each other as they do on the
role's shared boxes, and the roster keeps out the people of other roles. Kubernetes access control
on the role namespaces, and who may change the roster groups' members in Workspace, are the
boundary.

The broker refuses to start, naming the setting and the entry, on an entry not of the form, a
namespace that is no Kubernetes namespace name, a group that is no lowercase email, a namespace
named twice, and the namespace `trial`: a trial ends at a date its membership carries, which the
group reader does not read, so it could not end a trial person's access when the trial ends. With
the rosters it refuses to start without `BROKER_PERSON_POD_ISSUER`, `BROKER_PERSON_POD_API`,
`BROKER_PERSON_POD_ACCOUNT`, `BROKER_PERSON_DOMAIN` or `BROKER_DIRECTORY_ACCOUNT`, since a roster
group the broker cannot read admits nobody; on an issuer name `BROKER_K8S_OIDC_ISSUER` does not
hold, more than one name, or a name while that setting is one bare issuer URL; on an API URL of
another form; and on an account of another form, a service agent or an account
`BROKER_SERVICE_ACCOUNT_SECRETS` binds. It refuses each of the three cluster settings without the
rosters, and a `BROKER_SERVICE_LOGINS`, `BROKER_SERVICES` or `BROKER_VM_SERVICES` entry that names
the service `person`. It also refuses to start, naming the setting and the account, on a
`BROKER_API_ACCOUNTS`, `BROKER_EXCHANGE_ACCOUNTS`, `BROKER_EXCHANGE_READ_ACCOUNTS`,
`BROKER_EXCHANGE_JOB_ACCOUNTS`, `BROKER_NATS_SERVICES`, `BROKER_POD_REGISTRARS` (either side),
`BROKER_SESSION_ACCOUNT_PAIRS` (either side) or `BROKER_SESSION_HANDOVERS` (to or from) entry that
names a roster namespace's `agent-session` account: every member of that role can run a pod as that
account, so the entry would give every member's pod its rights. A `BROKER_POD_OPERATORS`,
`BROKER_SERVICE_LOGINS` or `BROKER_SERVICES` entry may name that account, which makes it that
setting's account and no person's pod's.

`BROKER_PERSON_CONTAINERS` and `BROKER_PERSON_DOMAIN` let each person store their own credentials
in their own containers through the broker, with no grant on the store
([Concepts](/legion/broker/concepts/#a-persons-container)). `BROKER_PERSON_CONTAINERS` is a JSON
list of the kinds of container, each an object with exactly the fields `kind`, `type`, `tiers`,
`scopes` and `github_owners`, for example
`[{"kind":"githubtoken","type":"","tiers":["agent","human"]},{"kind":"gcloudread","type":"google-login","tiers":["agent"],"scopes":"cloud-platform.read-only userinfo.email"}]`.
`kind` is one word of the letters a to z and must be a kind the profiles file declares; `type` is
`""` for a stored value, `github-app` (which needs `github_owners`) or `google-login` (which needs
`scopes`); `tiers` lists the tiers a person may choose, the first the default.
`BROKER_PERSON_DOMAIN` is the one lowercase domain whose people own containers, and whose people a
person's pod acts for, such as `example.com`. The broker refuses to start on containers or rosters
without the domain, on the domain with neither, on a kind it
cannot read, on a container kind the profiles file does not declare, and on a store it does not
write: it writes Google Secret Manager and the memory store. On Google Secret Manager the broker's
own identity then needs `secretmanager.secrets.create`, `secretmanager.secrets.update`,
`secretmanager.secrets.delete` and `secretmanager.versions.add`, beside the
`secretmanager.secrets.get`, `secretmanager.versions.get` and `secretmanager.versions.list` that it
reads the store with. Without `secretmanager.secrets.delete`, an empty container whose value the
broker failed to store stays, and the person's next `container set` fills it. Each container is
created with the agent-secrets key as its customer-managed key.

A pod trades its own projected ServiceAccount token, minted for `BROKER_EXCHANGE_K8S_AUDIENCE`, at
the token exchange for a Dispatch access token. `BROKER_EXCHANGE_ACCOUNTS` lists the accounts whose
tokens write as one person. A token of an entry that names a project names that project, and
writes each object of another project that a token naming no project may write, except in a private
project it does not name; a write that belongs to the deployment is refused it
(`403 PROJECT_SCOPE_DEPLOYMENT`). A token of an entry that names no project
(`<service account>==<person>`) writes wherever Dispatch's own rules let that person write. An
entry may name neither a person nor a project (`<service account>==`, or
`<service account>===<session>` to fix its session): its tokens name no person and no project and
name the account as their service, so they act as the account itself, write wherever Dispatch's own
rules let a credential naming no project write, and are recorded under that account. That includes
the writes that belong to the deployment rather than to one project and need no OAuth scope:
priorities (`POST /api/v2/priorities`, `PATCH` and `DELETE /api/v2/priorities/{id}`, and under
`/api/v1` the `POST` and the `PATCH`), and a new project with its default
assignee (`POST /api/v1/projects`). These tokens do not hold the scope `settings`, so Dispatch refuses
them (`403 OAUTH_SCOPE_REQUIRED`) the delivery settings (`PUT /api/v2/settings/delivery`), a
project's Legion daemon URL (`PUT` and `DELETE /api/v1/projects/{key}/legion/daemon`), and its default
repository (`PATCH /api/v2/projects/{key}` with `default_repository`). The broker refuses to start on an
entry that names a project and no person: an entry that names a project names its person, so no
account entry's token that names a project is personless. A broker of a build older than the entry
naming no person refuses to start on one, and an Envoy listener or a Dispatch of a build older than
it answers such a token `401`, so deploy the broker, Dispatch and every Envoy listener before you
write one. For the same reason, before you roll the broker or an Envoy listener back to a
build older than this release, remove every entry that names no person and redeploy the broker: an
older broker refuses to start on such an entry and restarts in a loop, and an older listener
answers the account's tokens `401`. Bring the session images' pi-envoy and claude-envoy
builds that carry the same release's `dispatch` command there first too: an older `dispatch whoami`
ignores Dispatch's `sign_in_required` and tells such a session that its writes are refused, though
they succeed.
An entry whose fixed session is `legion-daemon:<its own project>` is a Legion daemon's own, for
example `system:serviceaccount:example-ns:example-daemon=EXAMPLE=ada@example.com=legion-daemon:EXAMPLE`.
The token of such an entry holds the OAuth scope `legion-status` alone, which Dispatch reads as
the proof of the daemon's own token for its step records, its plans, its role-holder
publications and its project's one outage issue. The broker reads the session the entry fixes, letter case
included, and never a session a request names. No other token the exchange mints holds
`legion-status`, whatever session it carries, and a request that names that scope is refused
`invalid_scope` under every entry.
`BROKER_EXCHANGE_READ_ACCOUNTS` lists the accounts whose tokens only read, as whitespace-separated
`<service account>=<service>=<session>` entries, for example
`BROKER_EXCHANGE_READ_ACCOUNTS=system:serviceaccount:example-ns:example-reader=example-reader=example-reader-session`.
The token of such an entry, traded with no scope, holds the OAuth scope `read` alone and the project
scope `none`, names that service and that session, and names no person and no project.
The [HTTP API reference](/legion/dispatch/reference/api/#the-scopes-a-route-or-field-value-needs) says by what rule a route of Dispatch serves a read-only token and how the others refuse it.
That token reads every read of Dispatch that needs no OAuth scope, for every project: each
issue, closed and iceboxed ones included, with its documents, comments and asks, and each project's
architecture at `GET /api/v2/projects/{key}/architecture` or its deprecated `/api/v1` path. No setting
holds a read entry to some projects. The Envoy listener answers it `401`. Beside one bare issuer URL
in `BROKER_K8S_OIDC_ISSUER`, each read entry is read as `<service account>=<service>=<session>`,
with the session everything after the second `=`, so a session may hold `=`, the entry gives no
issuer field, and it takes the list's one issuer. Where `BROKER_K8S_OIDC_ISSUER` holds named
`<name>=<issuer URL>` entries, a read entry may name its issuers as an entry of
`BROKER_EXCHANGE_ACCOUNTS` does, in a fourth `=`-separated field after its session, as
`<service account>=<service>=<session>=<issuer name>[,<issuer name>…]`, and the exchange mints its
account's read-only token only for a token of those issuers. A read entry that names none takes the
first issuer of `BROKER_K8S_OIDC_ISSUER` alone, so an entry written for one cluster keeps its
meaning while that cluster stays first in the list. The exchange refuses a token of an issuer the
entry does not name with `400 invalid_request`, so a read account's pods exchange only on the
clusters of the issuers its entry names. Beside named issuers, the broker reads the issuer field
after the entry's last `=`, so a session that holds `=` is written with the issuer field after it
(`=<name>`). The broker refuses to start, naming `BROKER_EXCHANGE_READ_ACCOUNTS`, the entry and
`BROKER_EXCHANGE_K8S_ISSUER`, for a read entry that names an issuer that setting does not name,
names one issuer twice, or names none while that setting leaves out the first issuer of
`BROKER_K8S_OIDC_ISSUER`. Both settings need `BROKER_K8S_OIDC_ISSUER` and
`BROKER_EXCHANGE_K8S_AUDIENCE`, and the broker refuses to start on a read entry without the
audience. It also refuses an entry with a missing field or, beside named issuers, an empty issuer
field, a namespace's `default` account, a service that is not lowercase letters, digits and hyphens
of at most 64 or is `shared`, and an account that one setting lists twice or that both settings
list. A broker of a build older than this setting does not read it, so it mints those accounts no
token. The boot line `token exchange state=on` counts the read entries as `read_accounts`.

A job that writes to Dispatch for no person, such as a sweeper or a release workflow, gets a job
entry in place of an entry that names a person. `BROKER_EXCHANGE_JOB_ACCOUNTS` lists a pod's
service account, as whitespace-separated `<service account>=<projects>[=<session>]` entries, and
`BROKER_EXCHANGE_JOB_WORKFLOWS` lists a GitHub Actions workflow of one repository on one ref, as
`<repository>=<workflow path>=<ref>=<projects>[=<session>]` entries, for example:

```sh
BROKER_EXCHANGE_JOB_ACCOUNTS=system:serviceaccount:example-ns:example-job=EXAMPLE
BROKER_EXCHANGE_JOB_WORKFLOWS=example-org/example-repo=.github/workflows/sweep.yaml=refs/heads/main=public,PRIVA=example-sweep
```

`<projects>` is one project key, or `public` followed by `,<key>` for each of at most 16 private
projects. The token the exchange mints for a job entry names the entry's identity as its service
(the account, or `<repository>/<workflow path>@<ref>` for a workflow) and no person, holds no OAuth
scope, so a route that needs `person` or `approve` refuses it `403 OAUTH_SCOPE_REQUIRED` before
Dispatch's project check runs, and carries the entry's projects whatever the request names: under
the project scope `named` its one project, or under the project scope `public` its private
projects, beside which it reaches every public project. A request may name no project or only
projects of the entry, and the broker refuses one that names any other, a public project's key
under `public` included, since it cannot tell a public project's key from a key no project holds.
The broker asks Dispatch nothing for such a token: the entry chose its projects. Dispatch records
each write of the token under its session, for its service and under no person. Dispatch's
project check judges a `named` token as it judges a person's `named` token for the same project:
it writes another project's objects as a token that names no project does, and an object of a
private project that the entry does not name gets the answer of an object that does not exist. A
write that belongs to the deployment, such as a project create, is `403 PROJECT_SCOPE_DEPLOYMENT`
for both. A `public` token writes wherever a token that names no project may, and in the private
projects its entry lists. A private project that the entry does not list gives it the answer of a
project that does not exist. An entry that fixes no session takes the session the
trade names, and the broker refuses a trade that names none; a daemon may register a pod of a job
account whose entry fixes none (above).

An entry of `BROKER_EXCHANGE_JOB_ACCOUNTS` may fix several sessions, for an account whose pod works
under more than one name. Its session field then lists them, joined by `>`, a character no session
name may hold:

```sh
BROKER_EXCHANGE_JOB_ACCOUNTS='system:serviceaccount:example-ns:example-probe=public=example-probe>example-probe-sender'
```

Each trade of the account names one session of the list, and its token names that session alone. The
broker refuses `400 invalid_request` a trade that names any other session or none, while an entry
that fixes one session takes a trade that names none. The broker holds each listed name for the
account, as it holds an entry's one name. A broker of a build older than the list refuses to start
on such an entry, so move the broker's build first, and take the list out before you move back to
an older build. An entry of any other setting fixes at most one session.

Beside one bare issuer URL in `BROKER_K8S_OIDC_ISSUER`, each entry of
`BROKER_EXCHANGE_JOB_ACCOUNTS` is read as `<service account>=<projects>[=<session>]`, with the
session everything after the second `=`, so a fixed session may hold `=`, the entry gives no issuer
field, and it takes the list's one issuer. Where `BROKER_K8S_OIDC_ISSUER` holds named
`<name>=<issuer URL>` entries, an entry may name its issuers as an entry of
`BROKER_EXCHANGE_ACCOUNTS` does, in a fourth `=`-separated field after its session field (empty for
none), as `<service account>=<projects>=[<session>]=<issuer name>[,<issuer name>…]`, for example
`system:serviceaccount:example-ns:example-job=EXAMPLE==first,second`, and the exchange takes that
account's token only from those issuers. An entry that names none takes the first issuer of
`BROKER_K8S_OIDC_ISSUER` alone, and the exchange refuses a token of an issuer the entry does not
name with `400 invalid_request`. Beside named issuers, the broker reads the issuer field after the
entry's last `=`, so a fixed session that holds `=` is written with the issuer field after it
(`=<name>`). The broker refuses to start on the issuer field for what it refuses of a
`BROKER_EXCHANGE_ACCOUNTS` entry's: naming `BROKER_EXCHANGE_K8S_ISSUER`, an issuer that setting
does not name, one issuer named twice, or none while that setting leaves out the first issuer of
`BROKER_K8S_OIDC_ISSUER`; and an entry with no issuer field whose session is only issuer names, such
as `<service account>=<projects>=first,second`, whose names go after an empty session,
`<service account>=<projects>==first,second`. `BROKER_EXCHANGE_JOB_WORKFLOWS` and
`BROKER_VM_EXCHANGE_JOB_ACCOUNTS` name no issuer: their tokens come from GitHub's issuer and from
Google.

The broker refuses to start, naming the entry, on an entry of either setting not of its form or
with a blank field or, beside named issuers, an empty issuer field, a pod account that is not
`system:serviceaccount:<namespace>:<name>` or is a namespace's `default` account, an identity
listed twice, a list of sessions with an empty name or one name twice, a session that another
exchange entry fixes too, and projects of any other spelling. It also refuses an account that
`BROKER_EXCHANGE_JOB_ACCOUNTS` and `BROKER_EXCHANGE_ACCOUNTS` or `BROKER_EXCHANGE_READ_ACCOUNTS`
both list, and a workflow that `BROKER_EXCHANGE_JOB_WORKFLOWS` and `BROKER_EXCHANGE_WORKFLOWS` both
list, since one identity has one answer, and an account `BROKER_POD_OPERATORS` maps to a person
(above). `BROKER_EXCHANGE_JOB_ACCOUNTS` needs `BROKER_K8S_OIDC_ISSUER` and
`BROKER_EXCHANGE_K8S_AUDIENCE`, and `BROKER_EXCHANGE_JOB_WORKFLOWS` needs
`BROKER_EXCHANGE_GITHUB_ISSUER` and `BROKER_EXCHANGE_GITHUB_AUDIENCE`. A broker of a build older
than these settings does not read them, so it mints those identities no token. The boot line
`token exchange state=on` counts their entries as `job_accounts` and `job_workflows`.

A GitHub Actions job trades its run's own token, with no stored secret. Give the job the
permission `id-token: write`, so that GitHub sets `ACTIONS_ID_TOKEN_REQUEST_URL` and
`ACTIONS_ID_TOKEN_REQUEST_TOKEN` in it, and set `AGENT_SECRETS_URL`,
`AGENT_SECRETS_MACHINE_IDENTITY=github-actions` and `AGENT_SECRETS_MACHINE_AUDIENCE`, which must
equal the broker's `BROKER_EXCHANGE_GITHUB_AUDIENCE`: the client asks GitHub for a token of that
audience, and the broker refuses a token of any other. Each trade asks GitHub for a new token,
since the broker takes each GitHub token once. `dispatch api --path <route>`, the `bin/dispatch`
of `@sjawhar/codex-envoy` or `@sjawhar/pi-envoy`, then sends the job's requests to Dispatch under
the traded token: a `GET`, or with `--method POST`, `PUT`, `PATCH` or `DELETE` a write, whose body
`--body-file` reads from a file or, as `--body-file -`, from standard input. `agent-secrets`
refuses `github-actions` (exit 2), as it refuses `kubernetes`, since the broker mints no launcher
credential for a workflow run.

No setting turns on a read trade. An ordinary exchange may ask for the scope `read` (`scope=read`), but for the trades that [Read-only trades](/legion/broker/concepts/#read-only-trades) names.
Its token keeps the identity the same trade would have had
and writes nothing ([Concepts](/legion/broker/concepts/#sessions-and-enrollment)). Such a trade may name a cut
(`as_of`), an RFC 3339 time with at most six fractional digits, no later than the trade. The broker
refuses each of these with `400 invalid_request`, naming what is wrong:

- A cut on a trade that does not ask for `read`, a cut later than the trade, a cut at the zero
  time (`0001-01-01T00:00:00Z`, under any offset), which would read as no cut, and a cut in any
  other form.
- `launcher_credential=true` on a read trade, which makes, moves and extends no credential.
- A read trade of a job entry's identity: a job's token is minted whole, with no OAuth scope.
- A `DPoP-Holder` header on a trade that does not ask for `read`, a holder proof that does not
  verify, and a holder proof signed with the DPoP proof's own key.
- A person's read trade with no `DPoP-Holder` proof.
- A read token that would be bound to a key that a live launcher credential is bound to, a read
  entry's token traded with no scope included. The answer names the cure.

A person's read trade whose sign-in holds no launcher credential yet is refused
`400 invalid_grant`, naming `agent-secrets login`. One whose credential has lapsed is refused
`400 invalid_grant` too, naming the cure: one ordinary trade of the sign-in, which `agent-secrets`
makes and which renews the credential. A driver that renews a read token for a copy elsewhere
keeps the sign-in trading ordinarily as well. The other side of the key rule is refused where a
key another live credential holds is refused, with a code or a hint of its own that names the read
token and the cure, a new key: a device login's approval and a token login whose key a live read
token is bound to are `409 KEY_BINDS_READ_TOKEN`, beside the `409 KEY_HOLDS_LIVE_CREDENTIAL` of a
key another live credential holds, and a Google machine's or a person's trade is
`400 invalid_grant`.

The broker keeps a token narrowed to reading in a table of its own, which migration 0042 adds
(`oauth_narrowed_access_tokens`), and decides at each introspection whether it is still live: its
own row, the launcher credential it names and, for a machine login's trade, that login's access
token must all be live. A broker of an older build reads nothing of that table, so while the
broker rolls, an older replica answers a narrowed token's introspection inactive and refuses it as
a subject token, and a revoke or a retire that replica makes still ends the token. A Dispatch or a
listener of an older build refuses a narrowed token's project scope, so it answers the token `401`.

A machine holding a Google identity token — a Compute Engine VM, a pod on Google Kubernetes
Engine, or anything a workload identity pool mints one for — trades that token at the broker's
token exchange for a Dispatch access token and the machine login that trade mints. It holds no
stored credential and no person approves it. Set the Google audience and list each exchanging
account as a VM service. The remaining fleet settings are optional, subject to these checks:

- `BROKER_GOOGLE_OIDC_AUDIENCE`: the audience the machines ask their metadata server for. The
  issuer is Google's, `https://accounts.google.com`, unless `BROKER_GOOGLE_OIDC_ISSUER` names a
  stand-in for a dev stack; the broker reads its keys at startup only when the audience is set,
  and then logs one `google machine identity` line naming the issuer, the audience and the machine
  services. Unset, the broker reads and logs nothing about Google and takes no such token. Set, it
  needs a Google caller, or the broker refuses to start: a `google:` entry in
  `BROKER_API_ACCOUNTS` or `BROKER_NATS_HOLD_READERS`, a VM service in `BROKER_VM_SERVICES` or a
  `google:` edge-listener entry in `BROKER_NATS_SERVICES`.
- `BROKER_NATS_HOLD_READERS`: comma-separated `google:<service account email>` entries. Each one
  may read the NATS writer hold's row with its Google identity token for
  `BROKER_GOOGLE_OIDC_AUDIENCE` on `GET /v1/nats-hold` alone, and is answered only a row the
  hold's signing keys verify. It gets no other broker route, no write and no NATS grant.
- `BROKER_VM_SERVICES`: whitespace-separated `<service>=<service account email>` entries. Use a
  dedicated user-managed account for each fleet: the broker refuses a project's default Compute
  Engine or App Engine account, which every workload in the project runs as by default. Without a
  listed VM service, no Google identity token can be exchanged for a machine login. An API caller
  alone needs no VM service, but `BROKER_SIGNIN_DEVICE_AUDIENCE` does: the person's device sign-in
  presents a machine's identity token as its actor.
- `BROKER_VM_PROJECTS` and `BROKER_VM_INSTANCES`: `<service account email>=<project id>` and
  `<service account email>=<instance-name glob>`, in Go's `path.Match` syntax. They pin a fleet to
  one Compute Engine project and the instance names its machines have. The two go together: set
  both for an account, or neither. An account pinned in neither takes its machines wherever they
  run, a token carrying no `google.compute_engine` claims included, which is what a workload
  identity pool and a pod's metadata server mint.
- `BROKER_VM_EXCHANGE_ACCOUNTS`: `<service account email>=<project>=<person>[=<session>]`, the
  person and the Dispatch project a fleet writes for. An account `BROKER_VM_SERVICES` lists and
  this setting does not gets a token that names its service and no person, which Dispatch and the
  Envoy listener read. Either way it reaches the fleet's Dispatch token and never its
  secrets: the machine login the exchange mints names no person, so a machine reads what its
  service owns and the shared agent-tier secrets, and a person reaches their own on that machine
  only by signing in on it. The person an entry names is also whose Inbox lists a request one of
  the fleet's machines makes for a shared human-tier secret; an account with no person leaves such
  a request in every person's Inbox.
- `BROKER_VM_EXCHANGE_JOB_ACCOUNTS`: `<service account email>=<projects>[=<session>]`, a job's
  projects in place of a person, spelled as `BROKER_EXCHANGE_JOB_ACCOUNTS` spells them, for an
  account `BROKER_VM_SERVICES` lists. A machine of that account trades for a job's token, which
  names the account's address as its service and no person; the machine login that trade mints
  still names the fleet's service. Every machine that runs as the account then writes to Dispatch
  as the job, for no person, so list an account here only when every machine that runs as it is
  that job's. The broker refuses to start on an account this setting and
  `BROKER_VM_EXCHANGE_ACCOUNTS` both name, an account `BROKER_VM_SERVICES` does not list, and
  projects of any other spelling. The boot line counts these entries as `job_machines`.

One fleet's entry, `example-fleet`, whose machines run as one account in `example-project`, are
named `example-vm-...`, and write for one person:

```sh
BROKER_GOOGLE_OIDC_AUDIENCE=example-vm-audience
BROKER_VM_SERVICES=example-fleet=example-fleet@example-project.iam.gserviceaccount.com
BROKER_VM_PROJECTS=example-fleet@example-project.iam.gserviceaccount.com=example-project
BROKER_VM_INSTANCES=example-fleet@example-project.iam.gserviceaccount.com=example-vm-*
BROKER_VM_EXCHANGE_ACCOUNTS=example-fleet@example-project.iam.gserviceaccount.com=EXAMPLE=ada@example.com
```

A machine of that fleet then reads the secrets `example-fleet` owns and the shared agent-tier
ones, and asks for the rest. `ada@example.com` is on the Dispatch token it trades for, not on its
machine login: her own secrets stay hers until she signs in on that machine.

When she does — `agent-secrets login`, which needs `BROKER_SIGNIN_DEVICE_AUDIENCE` set — that
sign-in's trade mints a machine login of its own on that box, carrying her rather than the fleet,
and a session enrolled under it reads her secrets and the shared agent-tier ones and nobody else's.
It is bound to the box key the command makes there, so her sign-in on one machine is not her
sign-in on another. Revoking that sign-in (`POST /v1/person-signins/{id}/revoke`, which Dispatch
relays from her page, and which [the broker's operator](#end-a-persons-access-while-dispatch-is-away) can
send) ends the access tokens it minted and the machine login with them, so every session it
enrolled ends at once; the fleet's own machine login, and her sign-ins on other machines, are
untouched.
That revoke ends the box key, not her grant at Google: `agent-secrets login` keeps Google's
refresh token on the machine beside the key, and whoever can read that machine's files can copy
both and sign in again from elsewhere, as a sign-in of its own that this revoke does not reach.
To cut off a box you believe is compromised, have her revoke the grant at Google — her Google
Account's third-party connections page, the entry for the deployment's `agent-secrets login`
client — which ends every copy of that refresh token at once; the broker's own revoke is for a
box she has finished with.
A sign-in belongs to the machine it was made on: the same box key presented with another
machine's identity token is refused `invalid_grant` naming `agent-secrets login`, since the
machine login it holds is keyed by the person, the machine and the key together.

When the person runs `agent-secrets login --approve`, the broker records the sign-in with `person` alone and opens an `approve` request.
The command prints Dispatch's `/credentials/machine` page, a code and the short thumbprint of the box key.
Only the person as Dispatch's human caller can confirm the request.
They enter the code and confirm `approve` only if the box key on the page matches the terminal.
After confirmation, the sign-in trades for a `person approve` token, and Dispatch's **Settings → Sign-ins** marks it `approve`.

The broker refuses an exchange whose token is for another audience or does not verify, whose email
Google does not hold verified, whose account no entry lists, or whose Compute Engine project or
instance name the entry's pins do not allow, each `400 invalid_request` naming what did not match.
An exchange whose token it cannot check, because Google's key set cannot be read, is no refusal:
the broker answers it `503 temporarily_unavailable` with the code `ISSUER_UNAVAILABLE` and
`Retry-After`, an expired token among them, since the exchange checks a token's signature before
its expiry, and the client trades again once the wait has passed.
The exception is a token whose `exp` is null, becomes 0 in whole seconds (as 0.5 does) or is
read as a time after the year 9999. The exchange refuses it `400 invalid_request` before it looks
for a key. A number such as `1e19` can overflow to a negative time on amd64, and the exchange then
handles that token as it does an expired one. In a person's sign-in the machine's token is checked
first, so a key set that cannot be read can still give a `503` there.

Two settings turn a person's sign-in on. `BROKER_SIGNIN_DEVICE_AUDIENCE` is the OAuth client id of
the device-flow client `agent-secrets login` runs Google's device authorization grant as, which is
the audience a person's own Google identity token must carry, since Google puts a client's id in
the `aud` of the ID tokens it mints for it; set it to the same client id the machines are given as
`AGENT_SECRETS_SIGNIN_CLIENT_ID`. `BROKER_SIGNIN_DOMAIN`, which the approval sign-in already
needs, is the Workspace domain the person's `hd` claim must name, so a person outside it signs in
nowhere. The issuer of both the person's token and the machine's is `BROKER_GOOGLE_OIDC_ISSUER`,
`https://accounts.google.com` unless a dev stack names a stand-in, and the audience setting needs
`BROKER_GOOGLE_OIDC_AUDIENCE` and a VM service in `BROKER_VM_SERVICES`, whose machines are the
boxes a person may sign in on. Unset, the broker accepts no person's sign-in and refuses either
token type by name.

Each machine holds a launcher credential of its own, keyed by the machine and the key its proof
presented: `<account>@<project>/<zone>/<instance id>#<key thumbprint>` for a token minted on a
Compute Engine instance, and `<account>#<key thumbprint>` for one minted anywhere else. The key is
part of the name because the identity token is a bearer: a copy of it presented with a key of the
copier's asks for a credential of its own and moves nothing of the machine's. So one machine's
trade never moves another's credential, and ending one machine's enrollment leaves the others.
`agent-secrets-helper` keeps that key in `~/.config/agent-secrets/identity-key.pem`, mode 0600,
beside the machine login a machine that proves no identity keeps, and makes one only at this
machine's first trade. A restart therefore trades the same subject and moves the one credential
the machine already holds, so the sessions enrolled under it keep renewing. A machine that makes
a new key — one whose key file was removed, or a machine rebuilt — leaves its old credential
behind until that credential's own expiry, and starts a new one at its next trade; the sessions
enrolled under the old one stop renewing when it lapses, and a box enrolled with
`agent-secrets enroll --helper` is enrolled again by running that command again.

Only a trade that asks for a credential holds one, and a trade asks unless it says otherwise, so
`agent-secrets` and the helper hold theirs by doing nothing. A trade that asks for the scope `read`
is the exception: it never asks, makes, moves or extends a credential, and it is refused
`400 invalid_request` when it sends `launcher_credential=true`. A person's ordinary trade cannot
decline: a sign-in holds its credential, so a trade of a person's that declined one is refused
`400 invalid_request`. The clients that
want a Dispatch token and read no secret — the `dispatch` command, the Oh My Pi and Claude Code
plugins, `envoy-send` — decline it, since each of them proves a key of one process, or a pod
role's own agent-secrets key,
and a machine-logins list with a row per command run is a list nobody can read. So the machines
on that list are the boxes that enrol sessions, not every process that ever traded.

The credential expires with the token it was minted from, an hour after that token was minted, and
a machine's session renews only while that credential is live: not revoked, not past its expiry,
and its account still listed for its service. A machine that stops being able to prove its
identity therefore stops renewing within the hour, and its sessions lapse one
`BROKER_LEASE_SECONDS` later; a copy of a session's key and enrollment id taken off the box renews
nothing once the box's login has ended. The broker answers such a renewal `401
ENROLLMENT_NOT_LIVE` and logs `broker: machine session renewal refused: its machine login has
ended`. A person's sign-in session on that box is held the same way, to the credential its
sign-in holds there, and logs `broker: sign-in session renewal refused: its sign-in credential has
ended` when refused ([Holding a sign-in's sessions to its credential](#holding-a-sign-ins-sessions-to-its-credential)).
A pod's renewal is not: it proves the pod's own projected token.

Dispatch's machine-login page lists each machine's login, its host and no
approver, and anyone signed in may revoke it, which ends that machine's enrollment; the machine
trades again at its next call. A revoke ends the enrollment, not the Google identity token: someone
who copied that token off the machine trades it again within its hour, under a machine login of
their own key, and reads what that fleet's service may read. To end a copied token for certain, take
the machine out of its fleet and wait out the hour, as [a copied machine
token](#a-copied-machine-token) says. To stop a fleet trading, remove its entries and redeploy the
broker: each machine's credential stops authenticating at its next call, its next trade is
refused, and its sessions stop renewing.

A revoke alone does not cut off a machine whose key may have been copied. The credential is
keyed by the machine and the key it proved, and `agent-secrets-helper` keeps that key at
`~/.config/agent-secrets/identity-key.pem` across restarts, so the box's next trade — within the
hour, since the credential lives only as long as the identity token it was minted from — mints a
new live credential bound to that same key, and whoever holds a copy of the file signs launcher
proofs under the new credential's id. Three steps, in this order, end that:

1. remove `~/.config/agent-secrets/identity-key.pem` on the machine;
2. restart the helper (`systemctl --user restart agent-secrets-helper.service`, or
   `agent-secrets-helper install --restart-with-sessions`, which also ends the grants of the
   sessions registered with it), so it makes a new key and its next trade holds a credential of a
   subject of its own;
3. then revoke the old login on the machine-login page, by the credential id the old key held,
   which ends it and every session it enrolled.

In the other order the revoke is undone: the helper still holds the key, and its next trade
inserts a live credential on it again, since a revoked row is no longer the one a trade of that
subject moves. None of this reaches the machine's Google identity token, which is what the trade
itself proves: a box you believe is compromised comes out of its fleet, as [a copied machine
token](#a-copied-machine-token) says.

Whoever can get an identity token for the fleet's account logs in as its machines. Google Cloud IAM
is that boundary: who may run a workload as the account (`iam.serviceAccounts.actAs` on it), and
who may run code on a machine of the fleet, which can fetch that machine's token.

On the machine itself there is no enrollment command to run and no key to place: `agent-secrets`,
`agent-secrets-helper` and the Legion controller trade the identity the machine already holds
whenever they find no key directory, no sign-in and no helper session. `agent-secrets` needs no
setting for it beyond `AGENT_SECRETS_URL`, the broker's public URL: it reads the broker's Google
exchange audience from `GET /v1/settings` and finds the identity that can carry it, an
`external_account` credential file or the metadata server
([where a command takes its identity](/legion/broker/concepts/#where-a-command-takes-its-identity)).
The helper and the Legion controller detect nothing; they read `AGENT_SECRETS_MACHINE_IDENTITY`,
which also makes `agent-secrets` trade that one identity and no other, and which says
which identity this machine proves: `metadata` with `AGENT_SECRETS_MACHINE_AUDIENCE`, a Compute
Engine machine's own token from its metadata server, which is the fleet above; `kubernetes` with
`AGENT_SECRETS_MACHINE_TOKEN_FILE`, a pod's projected service-account token, which `agent-secrets`
refuses (exit 2) since the broker mints no launcher credential for it, so no session could be
registered under it; `oidc` with `AGENT_SECRETS_MACHINE_TOKEN_FILE`, a JWT that one of the
broker's configured OIDC issuers signs, such as an Agent Substrate actor's token, which a
refresher keeps fresh in that file: the client reads the file again at every trade, presents the
token as RFC 8693's `urn:ietf:params:oauth:token-type:jwt`, and, where `AGENT_SECRETS_KEY_DIR` is
set, proves the role's own `key.pem` in that directory as a `kubernetes` role does, so its trade
meets a registration bound to that key; `agent-secrets` refuses it in the same way, since the
broker mints no launcher credential for it either; `github-actions` with
`ACTIONS_ID_TOKEN_REQUEST_URL`,
`ACTIONS_ID_TOKEN_REQUEST_TOKEN` and `AGENT_SECRETS_MACHINE_AUDIENCE`, a GitHub Actions run's
token (above), which `agent-secrets` refuses in the same way; or `pool`, a token
minted through a workload identity pool, which takes all four of
`AGENT_SECRETS_MACHINE_TOKEN_FILE`, the projected service-account token the pool federates as the
external credential; `AGENT_SECRETS_POOL_AUDIENCE`, the pool provider that credential is
presented to, Google's full
`//iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>`
resource name; `AGENT_SECRETS_POOL_ACCOUNT`, the service account the pool lets that credential
act as, by email address or unique id, which `generateIdToken` is called on; and
`AGENT_SECRETS_MACHINE_AUDIENCE`, here the `aud` of the token that mint returns, the client id the
broker checks against `BROKER_GOOGLE_OIDC_AUDIENCE`. A `pool` machine missing any of the four
trades nothing and its helper restart-loops, as Azure dev boxes did for want of the token file
(example-org/deployment#2200). `github-actions` is a GitHub Actions job's own OIDC token: the
client asks the runner's endpoint (`ACTIONS_ID_TOKEN_REQUEST_URL`, with the bearer
`ACTIONS_ID_TOKEN_REQUEST_TOKEN`, both of which the runner sets in a job granted
`id-token: write`) for a token of `AGENT_SECRETS_MACHINE_AUDIENCE` at every trade, and presents
it as a workflow run's token. A job with no runner endpoint reads that token from
`AGENT_SECRETS_MACHINE_TOKEN_FILE`. `AGENT_SECRETS_SESSION` names the session a trade writes under
for a caller that acts as no session of its own — `agent-secrets`, the helper, a daemon — and is
the only name such a caller has. A caller that is a session writes under its own session id and
reads that variable for nothing: an agent session's id is minted when the session starts, and its
token must name it, since the Envoy listener refuses a subscribe, an unsubscribe, a role claim or a
send from a session whose token names another. So a fleet whose entry fixes a session, or whose
pods write under registered names, is a fleet no agent session can trade at: the broker refuses
the trade, naming the session the entry's tokens carry. For a person to sign in there, give the
machine the device-flow client as `AGENT_SECRETS_SIGNIN_CLIENT_ID` and
`AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE`, the client whose
id is `BROKER_SIGNIN_DEVICE_AUDIENCE`; `agent-secrets login` finds the machine's identity the way
a command does, so it needs no `AGENT_SECRETS_MACHINE_IDENTITY` either. With
`AGENT_SECRETS_MACHINE_IDENTITY` unset the helper and the controller trade nothing and work as they
did, through a machine login a person approves, and `agent-secrets` trades only once the broker
names a Google exchange audience, which a broker with no `BROKER_GOOGLE_OIDC_AUDIENCE` never does.
The broker names its Google audience only where
`BROKER_VM_SERVICES` lists a machine: a Google audience set for API callers alone
(`BROKER_API_ACCOUNTS`' `google:` entries) is not published, since its exchange takes no machine.
`agent-secrets` reads those settings only from an `https` broker, or an `http` one on loopback,
and keeps the first Google audience it finds an identity for, refusing a later one that differs.
That file is per user: change `BROKER_GOOGLE_OIDC_AUDIENCE` on a deployed broker only together
with removing `agent-secrets/machine/google-exchange-audience` from each user's state directory
(`$XDG_STATE_HOME`, else `~/.local/state`) on each machine whose `agent-secrets` has used its own
identity.

### End a person's access while Dispatch is away

The operator's entry of `BROKER_NATS_SERVICES` may list and end a person's sign-ins and machine logins, as Dispatch does for the person.
It presents its platform token for the audience of `BROKER_NATS_K8S_AUDIENCE` or `BROKER_NATS_GOOGLE_AUDIENCE`, which may live an hour at most.
For a Kubernetes account, make the token first:

```sh
TOKEN=$(kubectl create token example-operator --namespace example-ns --audience example-nats --duration 10m)
```

1. Block the person's sign-in with Google: suspend their account in your Google Workspace.
   Otherwise they can sign in again at once with `agent-secrets login`, also while Dispatch is away.
   A Google token from before the block still signs them in until it expires, which is an hour at most, so do step 2 again after an hour, with a new token for the operator.
2. End their sign-ins with Google.
   List them, and end each one by its `signin_id`:

   ```sh
   printf 'Authorization: Bearer %s' "$TOKEN" | curl -s -G -H @- --data-urlencode "person=ada@example.com" "$AGENT_SECRETS_URL/v1/person-signins"
   printf 'Authorization: Bearer %s' "$TOKEN" | curl -s -X POST -H @- -d '{"person":"ada@example.com"}' "$AGENT_SECRETS_URL/v1/person-signins/<signin_id>/revoke"
   ```

3. Delete their pods, since a pod logs in again with its own token.
   Then list their machine logins, and end each one by its `credential_id`:

   ```sh
   printf 'Authorization: Bearer %s' "$TOKEN" | curl -s -G -H @- --data-urlencode "approver=ada@example.com" "$AGENT_SECRETS_URL/v1/launcher-credentials"
   printf 'Authorization: Bearer %s' "$TOKEN" | curl -s -X POST -H @- -d '{"approver":"ada@example.com"}' "$AGENT_SECRETS_URL/v1/launcher-credentials/<credential_id>/revoke-by-approver"
   ```

   The operator gets the logins of the person's own machines and pods alone.
   The id of a service's login, or of another person's, is `404 NOT_FOUND` to it.

   List the machine logins once more after an hour, with a new token for the operator, and end each one that is new.
   For an account in `BROKER_POD_OPERATORS`, the broker does not ask the cluster whether the pod is still there, so whoever copied the pod's token can log in with it until it expires, which is an hour at most.
4. End their browser sessions on the broker's approval page with [`end-sessions`](#ending-a-persons-sessions), which does not need Dispatch.
   Until then they can approve requests for secrets there, for up to 24 hours after they signed in.

What ends with a sign-in or a machine login is the same as when the person clicks **Revoke** in Dispatch.
The audit record names `operator:<account>` as the one who ended it, and not the person.
Give the operator another account than Dispatch: one Google account for both, with the same audience in `BROKER_GOOGLE_OIDC_AUDIENCE` and `BROKER_NATS_GOOGLE_AUDIENCE`, would record what a person ends in Dispatch as the operator's, and Dispatch would no longer list any service's login or be able to end one.
The refusal of an operator whose own pod or account was ended carries its name, `service_ended`, in the field `error`; each other refusal of these routes carries its name in `code`.

If you cannot block the person's sign-in with Google, only the last answer that the broker keeps from Dispatch about them can stop a new sign-in: one that says that they are held, or one that is too old to use.
With `BROKER_HOLD_REQUIRES_DEADLINE=true`, a missing answer and one without a deadline stop it too.

These steps leave open:

- a pod, a machine or a workflow run that trades its own identity under an entry that names the person, such as one of `BROKER_EXCHANGE_ACCOUNTS`, `BROKER_VM_EXCHANGE_ACCOUNTS` or `BROKER_EXCHANGE_WORKFLOWS`: stop it, or take the entry out;
- the person's browser sessions and personal agent tokens in Dispatch, which count again when Dispatch is back: end them there;
- each secret value that a session of theirs has already read: change the secret.

## Accept an OIDC workload issuer

`BROKER_OIDC_ISSUERS` (optional) lists the OIDC issuers whose workload tokens the broker takes, at
the token exchange and at `POST /v1/oauth/exchange/pod-sessions`. Its entries are
whitespace-separated, each five fields joined by `=`:

```text
BROKER_OIDC_ISSUERS=actors=https://actors.example=https://broker.example=/actor.example/space=/actor.example/uid
BROKER_OIDC_ACCOUNTS=oidc:actors:team-a=EXAMPLE=ada@example.com
BROKER_POD_REGISTRARS=system:serviceaccount:legion-system:legion-daemon-legion=oidc:actors:team-a
```

- The name is a DNS label: lowercase letters, digits and hyphens, at most 63. An account of the
  issuer is written `oidc:<name>:<account claim value>`.
- The issuer URL is an `https` origin, `https://<host>[:<port>]`, with no path. A token's `iss`
  must equal it exactly, and its discovery document names the keys the token is checked against.
  The broker also takes `http` on the literal addresses `127.0.0.1` and `[::1]`, for a test's local
  issuer only: no deployed issuer listens there.
- The audience is an `https` origin with no path, query or fragment. A token of the issuer carries
  it in `aud`, at the exchange and at the registration route alike.
- The account claim and the instance claim are RFC 6901 JSON Pointers into the token's verified
  claims. Each must point at a string of 1 to 256 printable bytes with no white space. They differ:
  the instance tells apart the workloads of one account.

`BROKER_OIDC_ACCOUNTS` maps those accounts, whitespace-separated
`<oidc account>=<project>=<person>[=<session>]` entries, read as a Kubernetes account's
`BROKER_EXCHANGE_ACCOUNTS` entry is, with no issuer field, since the account names its issuer.

The broker refuses to start, naming the setting and the entry's place but never its URL, on an
entry of another form, a name or an issuer URL two entries give, `BROKER_OIDC_ACCOUNTS` set with
no issuer, an account of an issuer `BROKER_OIDC_ISSUERS` does not name, an account listed twice, a
project with no person, and a fixed `legion-daemon:` session. It also refuses to start, naming the
two kinds of issuer, on an issuer URL that `BROKER_K8S_OIDC_ISSUER` names too. At startup it logs
one `broker: oidc issuer` line for each issuer ([Health and logs](#health-and-logs)), and
`token exchange state=on` counts `oidc_issuers` and `oidc_accounts`.

A workload trades its token with `subject_token_type` `urn:ietf:params:oauth:token-type:jwt`, which
the exchange permits only while `BROKER_OIDC_ISSUERS` names an issuer. Its token must name an
instance: one that names none is refused at the exchange and at the route (`400 POD_NOT_BOUND`),
since it proves only that its account exists. The instance stands where a pod's uid stands. Its
registrar registers it at `POST /v1/oauth/exchange/pod-sessions` with the workload's token as
`pod_token`, and the route holds the registration to the rules of a pod's: the
`BROKER_POD_REGISTRARS` pair, an account an entry lists (`403 POD_ACCOUNT_NOT_LISTED`), an entry
that fixes no session (`409 SESSION_FIXED`), and a session name a pod may be registered for
(`400 SESSION_INVALID` for a `legion-daemon:` or `pod/` name). Unlike a pod's, the registration
must name `thumbprint`, the key the session proves, else `400 THUMBPRINT_REQUIRED`: the workload's
token names no session, so only that key tells two sessions of one instance apart. The exchange of
an entry that fixes no session mints a token only for a session a registration names for that
instance, and refuses every other `invalid_grant` with `pod_session_not_registered:`. Every
instance of one account is one holder of a session name, so the registration is what keeps each
instance to its own sessions.

A registration moves its session when the workload's account, or the account that the session's
last registration verified, is an OIDC workload's: from one instance to another, and between a
Kubernetes pod and a workload in either direction. Every registration of a session, and its
release, first takes the session name's binding, so the writes of one session take turns. A move is
refused `409 GENERATION_SUPERSEDED`, and writes nothing, while the registrar's live registration of
the session for another instance has a higher `generation`, so a late registration of the instance
the session left does not bring the session back. An equal generation is not refused. An applied
move releases in the same transaction the session's registrations for every other instance whose
`generation` is not above its own. It also ends every access token that a registration of the
session for another instance admitted, a pod's or a workload's, whoever released that registration
and when, and writes an `ended_rights` row for each, so their connections at the hub end within 10
seconds (cause `session_moved`). A trade of the old instance that is still open at the move holds
its registration, so the move waits for that trade and then ends its token. So the instance that the
session left is refused before the new one can trade. The first trade of the new instance takes the
session name from the account of the instance that it replaced, when one of the two is a Kubernetes
account and the other an OIDC workload's account, and both map to the same person and projects. A
registration of one Kubernetes pod after another, as a relaunch is, releases nothing.

Where the trade or the registration is an OIDC workload's, the exchange also holds the trade to the
registration's account: the registration must have verified the trade's own account, a workload's
registration also the `iss` of its token and the key that it proves. The exchange refuses every
other such trade `invalid_grant` with `pod_session_not_registered:`. An instance claim is its
issuer's to sign, so this keeps a workload whose instance names a pod's uid from that pod's
registration, and a pod from a workload's.

Introspection of such a token names `instance`, and Dispatch holds the token to the session's
current move as it holds a person's pod's token, with the instance in place of the Sandbox uid.
Dispatch also refuses an instance's token while no move assigns its session
(`401 BROKER_TOKEN_NOT_A_SESSION`). The broker takes any printable instance, but Dispatch compares
it with the workload of the session's move, which it keeps in a `uuid` column, so Dispatch admits
only an instance that is a UUID in its lowercase hyphenated form. Set `BROKER_OIDC_ISSUERS` only once every copy of the
broker runs this release: a copy of an earlier release answers introspection without `instance`,
and Dispatch then does not check the session's move. An entry that fixes a session needs no
registration and its tokens name no instance. A workload's account and instance come from its
verified token alone; the broker asks Google Workspace nothing about them.

## Registered-session delegation

On the in-cluster `POST /v1/oauth/token`, a daemon may request this RFC 8693 profile:

| Field | Value |
| --- | --- |
| `grant_type` | `urn:ietf:params:oauth:grant-type:token-exchange` |
| `client_id` | `dispatch-token-exchange` (`oauthwire.ExchangeClientID`) |
| `subject_token` | The registered session name |
| `subject_token_type` | `urn:envoy:params:oauth:token-type:registered-session` |
| `actor_token` | The daemon's own live ordinary broker access token |
| `actor_token_type` | `urn:ietf:params:oauth:token-type:access_token` |
| `requested_token_type` | Omit, or `urn:ietf:params:oauth:token-type:access_token` |
| `session` | Omit, or the same name as `subject_token` |

Use the exchange client id `oauthwire.ExchangeClientID` from the broker's wire contract.
The request needs a DPoP proof from the key bound to `actor_token`.
Send each form field at most once.
No `scope`, `projects`, `as_of`, `approve`, `launcher_credential`, audience, resource or other
profile fields are accepted, and no `DPoP-Holder` header is accepted.
The response contains a DPoP-bound access token, not a refresh token or launcher credential.
Its lifetime is at most the configured access-token lifetime and at most 15 minutes.

The actor's current entry must still fix `legion-daemon:<PROJECT>` for its own account and
project.
The permanent registration must belong to that account, and its verified pod account must have
a current exchange entry for the same project.
That entry must name the issuer that verified the registered pod token, as the pod's own trade requires of its token: the same account name in another cluster is another ServiceAccount.
For an OIDC workload, the verified account is its `oidc:` account and the issuer is the URL `BROKER_OIDC_ISSUERS` gave its issuer when it registered; a URL that the setting no longer gives that issuer is `DELEGATION_SUBJECT_ISSUER_NOT_NAMED`.
As for the subject pod's own trade, Dispatch must not hold the subject's person, that person must
see the project, and a current entry that fixes a session must fix the subject's name.
The broker claims the session name for that subject account under the ordinary reservation,
account-pair and declared-handover rules, in the same transaction that stores the token.
No transient registration or live pod is required.

| Cause | OAuth error | Code |
| --- | --- | --- |
| Missing, inactive or non-daemon actor token | `invalid_grant` | `DELEGATION_ACTOR_NOT_A_DAEMON` |
| No permanent registration by the actor's account | `invalid_grant` | `DELEGATION_SUBJECT_NOT_REGISTERED` |
| Permanent binding has no verified pod account or no verified issuer | `invalid_grant` | `DELEGATION_SUBJECT_EVIDENCE_MISSING` |
| Subject's current entry does not name the issuer that verified its registered pod token, or the broker no longer trusts that issuer | `invalid_grant` | `DELEGATION_SUBJECT_ISSUER_NOT_NAMED` |
| Verified account has no current entry | `invalid_grant` | `DELEGATION_SUBJECT_ACCOUNT_UNLISTED` |
| Subject's current project differs | `invalid_grant` | `DELEGATION_SUBJECT_PROJECT_MISMATCH` |
| Ordinary claim refuses a held or reserved name | `invalid_grant` | `DELEGATION_SUBJECT_NAME_HELD` |
| Dispatch holds the subject's person | `invalid_grant` | `DELEGATION_SUBJECT_HELD` |
| Subject's person cannot see its current project | `invalid_grant` | `DELEGATION_SUBJECT_PROJECT_UNSEEN` |
| Subject's current entry fixes another session name | `invalid_grant` | `DELEGATION_SUBJECT_SESSION_MISMATCH` |
| Unsupported, duplicate or conflicting profile field | `invalid_request` | `DELEGATION_REQUEST_INVALID` |
| Any grant carrying an actor token, actor token type or registered-session subject type through the edge | `unsupported_grant_type` | `EDGE_GRANT_REFUSED` |

Each refusal's `error_description` names the same cause as its `code`.
Proof/key failures retain their OAuth cause, and infrastructure failures are not recast as
delegation authorization failures.
The provider writes `broker: registered-session delegation refused` at WARN for each delegation it refuses.
The line names `code`, the authenticated actor session or `unverified`, and the requested subject only when it is a valid non-daemon session name; otherwise it records `invalid`, or `unavailable` when the form names no registered-session subject.
It never records token, proof or key bytes.

The edge's gate refusals write no line ([Health and logs](#health-and-logs)), with one exception for delegation.
A token request whose parsed form carries an actor token, an actor token type or the registered-session subject token type, on any grant, writes `broker: registered-session delegation refused at the edge` at WARN, with `code=EDGE_GRANT_REFUSED`, `actor=unverified` and the subject as above.
Anyone on the internet can send such a request at any rate, so this line can be written at any rate.
An edge request refused before its form parses, for its caller's address, its body's type or a form that does not parse, writes no line, whatever its body holds, and neither does a grant the edge does not take whose form carries no delegation field.

On the broker's own address, the token route spends its address's bucket before it reads the body, so its `429 RATE_LIMITED` cannot tell a delegation from any other token request and writes no delegation line.
Neither does its `400 REQUEST_INVALID` for a form that does not parse.
Each refusal the provider makes once it has read the form writes the line above.

A permanent binding written before migration 0066 has a NULL verified account and issuer.
A binding whose account is set and whose issuer is NULL, and one whose last applied registration's issuer the broker could not name, hold no evidence either.
`DELEGATION_SUBJECT_EVIDENCE_MISSING` tells the daemon to register the session again with a pod
token the existing offline verifier verifies; that registration fills both columns.
Only a successful applied registration fills that evidence; an ignored lower-generation renewal
does not.
Do not infer the account or the issuer from a session name, claim holder, registrar project or cluster lookup.
A stored issuer URL that `BROKER_K8S_OIDC_ISSUER` no longer holds, or whose issuer the account's current entry does not name, is `DELEGATION_SUBJECT_ISSUER_NOT_NAMED`, not missing evidence: the evidence exists, and its issuer is not accepted, as the subject pod's own trade from that issuer is not.
A registration that changes the stored account or issuer between the delegation's checks and its issuance makes issuance answer `503 temporarily_unavailable`, and the next trade is judged on the new evidence.

The columns are additive and older writers leave them intact.
During a mixed-version rollout an older broker can refuse the new subject type or omit the new
introspection fields; verifiers refuse an incomplete delegation.
An older Dispatch or listener also refuses the unknown `delegated` project scope instead of
serving the token as ordinary authority.
This feature requires no deployment credential or project-configuration change.

## Earlier clients' github_app field

An `agent-secrets` of a release before `--target` narrows a stored `github-app` secret with
`--github-owner`, `--github-repo`, `--github-read-only` and `--github-token`, and sends that
narrowing in the `github_app` field of its request and of its release. The broker answers it, so
those clients go on running while the deployment moves to a client with `--target`.

**Which Apps leave the airlock.** `BROKER_GITHUB_APP_FIELD_SECRETS` names the stored
`github-app` secrets whose release this answer hands over outside the airlock, separated by
commas or spaces; unset, it names none and the field is answered for no secret. The answer is
outside the airlock: it hands over the minted token, not a placeholder, whatever kind the secret
is behind. The broker this field comes from refused a narrowed release of a name its airlock
held, so a deployment names the Apps that broker handed over raw and no others. Each entry is an
agent-secret name, and the start is refused for anything else. A secret tagged
`proxy-narrowed=true` is never handed over through the field, even where
`BROKER_GITHUB_APP_FIELD_SECRETS` names it: the request is refused `400 GITHUB_APP_FIELD_REMOVED`,
and so is each release of a grant made from the field while the secret carries the tag. The tag
is read at each policy load and changes the profile's digest, so each release of a grant made from
the field before the secret was tagged is refused `403 GRANT_NOT_LIVE` instead. Neither release
hands anything over.

**Who it is answered for.** `BROKER_GITHUB_APP_FIELD_REQUESTERS` names them: registered services
and people, separated by commas or spaces, such as
`BROKER_GITHUB_APP_FIELD_REQUESTERS=example-service,ada@example.com`. A person asking for their
own App, which the stored secret's `owner` tag names, is answered besides. **Unset, the broker
answers no service at all**, so a deployment's own value is what turns the answer on for its
pods. This list, and not the profiles file alone, decides: a profile with no `requesters` list is
granted to every agent-tier caller, and this answer hands over a real token outside the airlock,
which such a caller's own `--target` request never gets.

**What it answers.**

- The request is served as one profile of the stored secret it names: of that secret's own profile
  and the profiles whose `source` it is, in the profiles file's order, one the file grants the
  caller at once and whose scope holds the narrowing's account and repositories. Of those, the one
  whose permissions hold the most at `write`, then the greatest sum of its permissions' levels;
  the stored secret's own name wins a tie before the profiles of it, and each profile before the
  ones after it in the file. Where none is, the request is refused
  `400 GITHUB_APP_FIELD_REMOVED`: there is no wider path. One check decides for the request and
  for its release alike, and neither admits what the other refuses. A request that would wait for
  a person is refused too.
- The request records that profile, the narrowing as its target, and that it was made this way,
  with the field's `read_only`. A live grant of one form is never handed to the other: a
  `--target` request takes no such grant, and a narrowed request takes no `--target` grant.
- The release hands over the token in the `installations` form under the stored secret's name,
  narrowed to the account and repositories, **outside the airlock**, and echoes `github_app`, as
  legion-envoy-v33.7.0 answered. A read-only body gets each of that broker's read set —
  `actions`, `checks`, `contents`, `metadata`, `pull_requests` and `statuses` — at read where the
  profile holds it, and none it does not; any other gets the profile's permissions. Each is cut
  to what the installation holds.
- Such a grant releases only through that field, with the same `read_only`: a release that drops
  it, or that asks for another `read_only`, is refused and hands over nothing, so neither widens
  the token the request was granted. A `--target` grant, including one a person approved, is
  refused the field, so no grant of a client with `--target` is released past the airlock.

**Rolling it out and back.** A broker of the release before this one reads a narrowed grant's row
without the two columns the answer records, so it releases that grant without the field, as the
profile's own value, and the recorded `read_only` has no effect there; that release gives no
permission the policy does not grant the caller at once. So set `BROKER_GITHUB_APP_FIELD_REQUESTERS` and
`BROKER_GITHUB_APP_FIELD_SECRETS` only once no replica of an earlier broker serves releases, and before you roll the broker back, take
`BROKER_GITHUB_APP_FIELD_SECRETS` out, redeploy, and wait until every grant made from the field
has ended.

Each answer logs `broker: answered the github_app field of an earlier agent-secrets` (below), so
you can count the clients that still send the field. Once none does, set
`BROKER_GITHUB_APP_FIELD=off` and roll the broker: the field is then refused
`400 GITHUB_APP_FIELD_REMOVED`, whoever sends it, as before this answer. The setting takes `off`
or nothing; any other value refuses the start.

## Ordinary Linux grades

The broker leaves ordinary Linux grade admission and reads unavailable by default.
Until it is set, each ordinary grade route answers `503 install_unverified`, "ordinary grade evidence is unavailable".
Each `503` of these routes, that one included, writes `broker: <operation> failed error=…` at ERROR with the cause that the answer leaves out ([Health and logs](#health-and-logs)).
Set `BROKER_ORDINARY_GRADE_CONFIG_FILE` to a private JSON file on each broker replica.
The file names each of these deployment values, and no other field: the broker refuses to start with a file that lacks one of them or has any other field.

| Field | Value |
| --- | --- |
| `writer` | The read workload's exact `service`, `issuer` URL and `subject`. Register the service and Kubernetes account in `BROKER_SERVICES`. |
| `github_installation_id`, `github_owner` | The positive numerical ID of the broker's own GitHub App installation and its lowercase repository owner. |
| `github_app_secret` | The agent secret name of that App, as a session asks for a secret: uppercase, such as `EXAMPLE_GRADE_APP`, or dotted. The store holds it under `BROKER_SECRETS_PREFIX` and the name's slug (`example-grade-app`). Set its type to `github-app` or `github-app-kms` and leave its `owner` and `tier` tags absent. For Cloud Key Management Service signing, bind the same name in `BROKER_KMS_APP_SECRETS`. |
| `protected_workflow`, `protected_workflow_ref` | The approved `owner/repository/.github/workflows/file.yml` and its full `refs/tags/…` ref. |
| `publication_bucket` | The Cloud Storage bucket of the protected publication's retained results, which every roster row names. |
| `shared_layout_repository` | The one repository, as `owner/name`, whose retained results use the shared layout; GitHub's names are compared without regard to case. |
| `installers` | The people who may admit an installation: one or more objects, each `{"operator": "<email>"}`, the person's email in lower case, as they sign in and as `BROKER_POD_OPERATORS` names them (such as `operator@example.com`), each named once. |

For example:

```json
{
  "writer": {"service": "linux-grade-writer", "issuer": "https://issuer.example", "subject": "system:serviceaccount:example:grade-writer"},
  "github_installation_id": 12345678,
  "github_owner": "example",
  "github_app_secret": "EXAMPLE_GRADE_APP",
  "protected_workflow": "example/grader/.github/workflows/grade.yml",
  "protected_workflow_ref": "refs/tags/reviewed",
  "publication_bucket": "example-grade-copies",
  "shared_layout_repository": "example/shared-grades",
  "installers": [{"operator": "operator@example.com"}]
}
```

Keep the App secret under administrator write control and grant its installation Actions, Contents and Metadata read.
The broker reads every fact it needs from GitHub through that installation, with a token it mints for one numerical repository at a time, or from its own PostgreSQL records and this file.
It reads no Cloud Storage object and needs no Google credential for ordinary grades.
Its App secret is the broker's own credential, which the policy never serves to a session.
`broker_unservable_secrets` leaves it out while it has the shape the broker reads it in, so that expected refusal does not page: no `owner` tag and no `tier` tag, which together keep the policy from serving it, a `type` of `github-app` or `github-app-kms`, and a current value, with no other secret of its name.
Its missing `owner` tag is then the first reason the policy refuses it, and the broker's own read of it accepts it.
With a `tier` tag, another type or no value, it shows on the gauge under `owner-tag-missing`, and the broker's read refuses it, so ordinary grades are unavailable until it is fixed.
The gauge cannot see two faults of it: a secret off the agent-secrets key, since the policy asks about the key only after the owner check, and a value that does not decode, since the policy reads the values of served secrets alone; the broker's read of it refuses both, so admissions answer `503 install_unverified` and rosters list no row until it is fixed.
Any other refusal of it, such as for a malformed `owner` tag or for a name that two secrets hold, shows on the gauge as any secret's does.
The policy load still logs `agent secret policy refused` for it once at start.

**Admission.** `POST /v1/linux/ordinary/installs` takes the installer's authenticated request.
The request is the authority for the operation: no clearance, lock, maker or launch record is read.
The broker checks the installer's scope (a configured installer, for a repository of `github_owner`) and then reads, per admission:

- an installation token for the request's numerical repository ID, `POST /app/installations/{github_installation_id}/access_tokens`, whose answer names that repository: the request's `repository` must be that name, ignoring case, because an installation token can also read any public repository. The broker asks for one token before the activity read and another before the caller reads;
- the ref's activity, `GET /repos/{owner}/{repo}/activity?ref=…&per_page=100`, at most three pages through the answer's next link, for the request's activity ID with the same `before`, `after` and `timestamp`, of type `branch_creation` for a dedicated launch and `push` for a migration;
- the caller file at the pushed commit, `GET /repos/{owner}/{repo}/contents/{caller path}?ref={after}`, whose path and blob must be the request's;
- the caller workflow's ID, `GET /repos/{owner}/{repo}/actions/workflows/{file}`, at the same path.

That is five to seven GitHub requests per admission: the two token requests, one to three activity pages, the caller file and the workflow, and two more, up to nine, when the broker first reads the rate limit (below).
The token requests are signed with the App's key, not the installation token, so they do not spend the installation's allowance.
The three to five reads spend it, and each takes a lease of the durable budget, as a roster read does (below): it spends the installation allowance (`remaining`) under the same reserve floor of 5,000 calls and in-flight limit as a forward, and not the writer's hourly forward limit (`writer_remaining`).
So, by the budget's count, the 5,000 calls of the reserve floor stay for the installation's other users whatever ordinary grades do: admissions, rosters and forwards.
When the stored budget has no current rate window, the broker first reads GitHub's rate limit, with one more installation token and `GET /rate_limit`, which spend none of the allowance, and opens the window.
When the in-flight limit refuses a read's lease, the read waits for a free slot, trying again every 50 milliseconds, as a roster read does, until the request's own 45-second bound ([Request bounds](#request-bounds)) ends.
When the budget refuses the lease for another reason, the reserve floor or a rate it cannot verify, or the wait for a slot runs out, the broker sends nothing more for the admission, and the admission is `503 install_unverified`, which the installer retries.
A request that GitHub's decoded answers contradict is `403 install_unverified`: asking again gives the same answer.
That is the case when the token request answers `422` (the repository ID is not in the installation) or names another repository for the ID, when GitHub answers `404` for the activity or the caller file, when the activity is not in the newest 300 events of the ref, when the caller path holds a directory or any other entry that is not a file, when the workflow is at another path, and when any other fact differs from the request.
Any other failure is `503 install_unverified`, "ordinary grade evidence is unavailable", and the installer retries it by running the same `experiment.py ci <id> --ordinary` again: a network error, a `5xx`, a rate limit, an answer the broker cannot decode, or any other failed token request.
A `404` to the token request is one of these: GitHub gives it for an installation ID that the App cannot see, so check `github_installation_id` in the deployment file, not the run's repository.
A `404` for the workflow is one too: the broker reads the workflow only after GitHub showed the caller file at the pushed commit, so the `404` means that GitHub has not registered the workflow yet.
The store admits at most one operation of a run at a time: it locks the run's binding row, answers an exact replay of a stored operation with the stored admission, refuses the same operation with other facts, and admits a new operation only when its push is strictly later than every stored admission of the run.
An equal or earlier push is `403 install_unverified`.

**Who may admit, and what binds.** Only a session that acts for a configured installer may admit. The installer's `experiment.py ci <id> --ordinary` is the approval of the operation.

- The broker compares the person the session acts for now with each entry's `operator`, exactly. For the person's own session, that is the person who approved its login. For a person's pod, it is the person whom `BROKER_POD_OPERATORS` maps its account to, or whom its role namespace's roster group lists, and only while that is still so ([Concepts](/legion/broker/concepts/#a-persons-pod)). `agent-secrets whoami` prints the operator that the session's enrollment recorded: a pod whose account no setting maps to that person any more still prints the person there, but acts for no one now and is refused.
- Any other session is `403 install_unverified` before the broker reads GitHub, and nothing is stored. A session that acts for no person never admits: the writer and every other service's pod, a pod whose account no setting maps to its person any more, and a machine's session, as an experiment pod's session is, whatever account or subject it carries.
- The admission records the operator it acted for. The roster and every read ignore a stored admission whose operator `installers` does not name now.
- The request's pins (release, wrapper, release commit, grading image, workflow commit, caller path and blob) are the installer's statement. The broker binds them to GitHub only through the caller file's blob at the pushed commit, and it compares that blob with no approved caller.
- So the broker does not stop a grade that the caller made itself. A caller file can call the protected workflow under any job ID and define a job of its own named `grade / merge`, and the broker picks the producer by the job's name alone (**Roster**, below) and reads no result object. The writer stops such a grade: a grade counts only when the protected results bucket holds the grading job's own copy of the result, byte for byte equal to the bound artifact's result. Keep the writer's `LINUX_ORDINARY_GRADE_WRITER` switch off until a writer release with that check is deployed.
- A dedicated launch's `maker_request_id` and `maker_run_id` are also the installer's statement, and the broker checks neither: the maker request ID is only the operation's key.
- The first admission of a run binds its run UUID to the repository ID and ref, and no other run can then bind that repository and ref (`unique (repository_id, ref)` on `ordinary_grade_install_bindings`).
- A later push admitted as a new operation of the same run replaces the current admission.

To undo a wrong binding, first retire each of its admissions through the retire route so that the writer stops at once. Then remove the run's records in one transaction, in this order of foreign keys:

```sql
\set run '0123456789abcdef0123456789abcdef'
begin;
select * from ordinary_grade_install_bindings where run_uuid = :'run' for update;
create temporary table wrong_admissions on commit drop as
    select admission_id from ordinary_grade_installs where run_uuid = :'run';
delete from ordinary_grade_install_retirements where admission_id in (select admission_id from wrong_admissions);
delete from ordinary_grade_producers where admission_id in (select admission_id from wrong_admissions);
delete from ordinary_grade_imports where admission_id in (select admission_id from wrong_admissions);
delete from ordinary_grade_observations where admission_id in (select admission_id from wrong_admissions);
delete from ordinary_grade_installs where run_uuid = :'run';
delete from ordinary_grade_install_bindings where run_uuid = :'run';
commit;
```

The writer's journal keeps the grades it imported for that run. After the delete, the broker answers `403 install_unverified` for the old admissions, and the right run can be admitted.

**Roster.** `GET /v1/linux/ordinary/installs` lists each current admission in scope with an observation ticket.
An admission is current while it is the latest of its run and not retired.
A store read with no current admission is a verified empty population: `200` with `"rows": []`, `"unavailable": []` and `pending_evidence_unavailable` false.
The broker answers `503 population_unknown` only when it cannot read its own store.
Every row of one roster has the same `cutoff`: the broker's clock at the start of the roster, in whole seconds.
`caller_blobs` holds the installation push, the pending producer's commit, and the ref's current revision when the caller file exists there.
The broker reads that tip for each listed row, `GET /repos/{owner}/{repo}/git/ref/heads/{branch}`, and the caller file at the tip when the tip is a revision it has not verified: one or two GitHub requests per row.
It asks for one installation token per repository for the whole roster, and reads up to four rows at a time.
GitHub's answer to that token request names the repository it holds for the ID, and the roster reads a repository by the name its admission stored only while the two names are the same, compared without regard to case, as an admission compares them.
A repository renamed since its admission is not read under its old name, which another repository can hold now: its admissions get no row, are listed in `unavailable` as `unreadable`, and set `pending_evidence_unavailable`.
A forward checks the name the same way, with the token it takes for the read: a ticket the roster issued before the rename reads nothing under the old name, and its read is `503 install_unverified`.
Each read takes a roster lease of the durable budget: it spends the installation allowance (`remaining`) under the same reserve floor and in-flight limit as a forward, and not the writer's hourly forward limit (`writer_remaining`), which stays for the writer's own reads.
When the in-flight limit refuses that lease, the read waits for a free slot.
When the budget refuses it for another reason, such as the reserve floor, the admission waits for a later roster: it has no row, is not listed in `unavailable`, and does not set `pending_evidence_unavailable`.
Every lease of the durable budget, a forward's, a roster read's or an admission read's, ends with its request, at most 30 seconds after the broker took it.
A broker that dies during the request never settles its lease: 30 seconds past that deadline the lease counts as spent, without refund, and as finished then, so it no longer holds an in-flight slot or keeps the next hour's rate window from opening, and nobody has to clear it.
The roster's row reads (the tip and caller-file reads above) stop 15 seconds after the roster starts (or after two thirds of the time left, when the request's deadline is nearer than 22.5 seconds), and each row read by then still gets its ticket.
When the stored budget is unverified, the roster first reads GitHub's rate limit through the repository of its first selected admission: an installation token for that repository, then `GET /rate_limit`.
When GitHub answers that token request `422`, because the installation can no longer read that repository, the roster reads the rate limit through the next repository of its admissions, so one such repository does not stop the rows of the others.
Any other failure of the rate read does not depend on the repository, such as a secret that cannot be read, a key GitHub refuses, a network error or a failed `/rate_limit` read: the roster reads through no other repository, and has no forwarding budget (below).
The 15 seconds do not cut the first rate read; its own bounds are 8 seconds for the token and 8 seconds for `/rate_limit`, so it can take up to about 16 seconds.
A rate read through a later repository starts only inside the 15 seconds and ends with them.
The rate reads count against the row reads' 15 seconds, so a slow rate read leaves less time, or none, for the row reads, and the answer still arrives inside the writer's 25-second timeout ([Request bounds](#request-bounds)).
A row whose read was cut or never started is unreached: it has no row, it is listed in `unavailable` as `unreached`, it sets `pending_evidence_unavailable`, and the roster still answers `200`.
The rows are read in turn: first each admission with no observation ticket, then the others by their newest ticket, oldest first, so the next roster reads first the rows that the last one did not reach.
`remaining` and `writer_remaining` are read after the tip reads whenever the roster selected an admission, also when none got a row, and are `0` when it selected none.
`publication_bucket` is the configured bucket, and `publication_layout` is `shared-v1` for the configured `shared_layout_repository` and `ordinary-v1` for any other repository.

`pending_grade` is the newest grading producer a broker observation verified for the admission. It is absent when that newest producer already has an import receipt: an older producer without a receipt never comes back.
An observation verifies a producer when its successor holds the completed `grade / merge` job of the selected completed run, at a revision with the admitted caller, or, for a publication-only retry, the merge job of the origin attempt; the broker records it in `ordinary_grade_producers` in the transaction that saves the successor.
Two fresh `grade / merge` jobs of one attempt make the producer ambiguous: the jobs page that holds both is unknown evidence, so the broker records no producer from it and permits no read of either job's log.
The broker picks the producer by the job's name alone and reads no result object; the writer's check of the protected results bucket is what makes a grade count (**Who may admit, and what binds**, above).
A fresh admission has no `pending_grade` and is not an unavailable-evidence case.
The roster flags `pending_evidence_unavailable` when an admission in scope has no row because the broker could not read its tip or caller from GitHub, its repository was renamed, the roster's time ran out before that read, its producer or scope failed the check, or the forwarding check denied its ticket.
`unavailable` lists each such admission once, oldest pending producer first, as `{"run_uuid": …, "admission_id": …, "reason": …}`, and the writer reads each listed run as unknown.
`reason` is `unreached` when the roster's time ran out before that read, or the request ended before its ticket, `unreadable` when its token, tip or caller read failed or did not verify, its repository was renamed, or the forwarding check denied its ticket, and `unverified` when its producer or scope failed the check before any read.
`unavailable` is `[]` when there is no such admission, and `pending_evidence_unavailable` is true exactly when `unavailable` is not empty; an admission the budget deferred or the 1,000-admission limit left out is not listed.
A roster that answers `200` although it could not read some rows from GitHub, or its ticket check refused them, writes one line for them at WARN, `broker: an ordinary grade roster could not read some rows from GitHub error=… rows=…`, with the cause of the first and the count ([Health and logs](#health-and-logs)); a roster that then fails answers `503` and writes only that `503`'s line.
It keeps the other admissions eligible.
The broker selects at most 1,000 admissions for a roster, in the order of its reads: first each admission with no observation ticket, then the others by their newest ticket, oldest first, so with more than 1,000 admissions in scope each one gets its ticket in turn, unless 1,000 or more of them never get one. An admission whose row is never read, because its repository was renamed or its token is refused, gets no ticket and so stays first: 1,000 or more such admissions leave every other admission without a ticket until they are retired.
Each of them is listed in `unavailable` and sets `pending_evidence_unavailable`, so the writer exits nonzero and its CronJob monitor alerts: retire those admissions, or undo their binding as above.
The rows are listed oldest pending producer first.
`oldest_deferred` names the oldest admission with a pending grade that has no row: the one the budget deferred, the roster's time left unreached or the 1,000-admission limit left out.
If the broker cannot establish a forwarding budget, it reports any known pending producer without an observation ticket and reads no tip or caller file; it may already have made the rate reads above.
If there is no known pending producer to report, it returns `503 install_unverified`.
`retire_requested` is present on a row when a configured installer stored a retire request for its admission (see **Retire request** below), as `{"push": …, "requested_at": …}`, and absent otherwise.

A push to the ref between a roster's `cutoff` and its read of the tip is a known limit: that commit stays unverified until the next roster, and its grade is unknown, not zero, until then.

**Runs.** The runs route has no feed besides GitHub: for an observation with a target activity, it records an empty feed and the activity as missing, so the observation discovers that activity's runs from GitHub itself.

**Jobs.** A forwarded jobs page holds the `grade / merge`, `grade / publish` and `check-inputs` jobs as GitHub gave them: the writer reads a grade, its publication, or a refusal for changed graded inputs from those three.
Every other job keeps only its `id`, `run_id`, `run_attempt`, `head_sha`, `name`, `status`, `conclusion` and `completed_at`, with an empty `steps`, so that the page's `total_count`, its rows and its next link stay GitHub's.

**Cutoff.** A ticket reads a run as it stood at the ticket's `cutoff`.
An attempt that started after the cutoff refuses the run's read, and a completed attempt with a job that completed after the cutoff refuses its jobs page, so the ticket reads no grade of that attempt, and the grade is unknown, not zero, until a later roster's ticket reads it.
A job that completed after the cutoff in a run that is still active is read, since its attempt has not ended.

**Downloads.** A forwarded artifact or log read follows GitHub's redirect only to `https://productionresultssa<N>.blob.core.windows.net/actions-results/…` with a query, no port and no user, where `<N>` is 0-19, 30-49 or 100-199 with no leading zero: the results storage accounts that GitHub lists under `actions` at `https://api.github.com/meta`. A redirect to any other host leaves the read unknown, so its grade is unknown, never zero; when GitHub lists a new account there, add it to the pattern in `forward_download.go`.

**Reads.** A forwarded read answers GitHub's status in three cases only, with the header `Cipher-Upstream: github`.
GitHub's `200`, when the answer passes the broker's checks of its kind, is `200` with GitHub's body (a jobs page and an activity page as the broker trims them).
GitHub's `404` of a ref is `404` with no body, only when the observation's activity shows that ref deleted.
GitHub's `404` or `410` of an artifact ZIP, a missing or expired artifact, is that status with no body.
Every other answer of GitHub is unknown evidence, answered `503 install_unverified` without that header: another status, a redirect the broker does not follow, an empty or oversized body, or a `200` that fails its check.
Its grade is unknown, never zero.
A `404` or `410` that passes through is GitHub's answer and no refusal of the broker: `broker_answers_total` counts it `served` under `HTTP_<status>`, and it writes no `broker: answer refused` line, so it raises no alert on refusals.
Only the broker's own refusal of a read, such as `403 install_unverified`, counts as `refused`.

**Import.** `POST …/observations/{observation}/import` records the writer's receipt after it commits the journal decision and tracking publication.
The same receipt again is `204`.
A receipt with another journal sequence, generation or digest for a producer that already has one is `409 import_conflict` and changes nothing.

**Retirement.** `POST /v1/linux/ordinary/installs/{admission}/retire`, with no query and no body, retires a stored admission once its run has ended.
Only the writer may call it.
It answers `204` for a stored admission, also when it is already retired, and `403 install_unverified` for an unknown one.
A retired admission is recorded in `ordinary_grade_install_retirements` and is never current again: it gets no roster row, ticket, resume, import or read.
A newer admission of the same run is current and listed.

**Retire request.** `POST /v1/linux/ordinary/installs/retire-request` stores a configured installer's request that the writer retire an admission. Only an installer can make it, so an experiment cannot change the state of its own grade.
Its body is `{"run_uuid": "<32 lower-case hex digits>", "push": "<the install push's after revision, 40 lower-case hex digits>"}`, and it takes no query.

- Only a session that acts for a configured installer may ask, as for an admission. Any other session, the writer and an experiment pod among them, is `403 install_unverified` before the broker reads the body, and nothing is stored.
- The broker finds the run's stored admission whose install push has that `after`. Exactly one match stores the request with the operator the session acts for and the time in whole seconds, on that admission's row of `ordinary_grade_installs`.
- The answer is `200` with `{"admission_id": …, "retire_requested": {"push": …, "requested_at": "<RFC 3339, UTC>"}}`. The same request again is `200` with the stored request unchanged. A stored request is never changed or withdrawn, whoever asks.
- No match is `404 install_unknown`. A broker without this route answers `404` with no `code`, so the installer can tell the two apart.
- More than one match, such as the same commit pushed again after a force-push, is `409 install_ambiguous`, and nothing is stored.
- A match that a later push of the run superseded is `409 install_superseded`, and nothing is stored: no roster lists a superseded admission, so the writer would never see the request. Name the run's newest install push. A request that was stored before the later push is still answered `200` with the stored request.
- A body that is not exactly those two members, or a value that is not lower-case hex of that length, is `400 invalid_install_request`. A store that cannot be read is `503 install_unverified`.

The roster shows the stored request on the admission's row as `retire_requested`. The request retires nothing: the writer retires the admission through the retire route above once it has published the admission's block.

**Retention.** At each run, every `BROKER_SWEEP_SECONDS`, the broker's sweeper deletes up to 100 expired observations that no route can use any more, oldest first.
A superseded or retired admission is never current again, so each of its expired observations goes.
An expired observation of a current admission goes unless one of these holds:

- It is the admission's newest ticket, which orders the roster.
- It holds a closure, and no later closure of the admission has been resumed from. The writer resumes only from its journal's newest closure, and a resume names that closure as the new ticket's `resumed_from`.
- It holds a pending grade that has no import receipt, and no later observation of the admission holds the same producer. The writer acknowledges an import only through its roster's current ticket.

So a current admission keeps its newest ticket, the newest closure that was resumed from and any later ones (every closure while none was resumed from), and the newest observation of each producer without a receipt.
A resume from a deleted closure, and an import receipt sent through a deleted ticket, are refused as for an unknown observation. The writer sends neither: it resumes from its journal's newest closure and acknowledges through its current ticket.
A ticket that has not expired always stays.

## Approval sign-in

A person approves or denies a secret request on the broker's own page,
`<BROKER_PUBLIC_URL>/approve/<record>`, signed in to the broker with OpenID Connect through an
OAuth client of the broker's own; Dispatch's Inbox only links there, and no route a service calls
decides a secret request ([Concepts](/legion/broker/concepts/#approvals)). Four settings are the
sign-in, and every one of them is required unless `BROKER_SIGNIN=off`:

| Setting | What it is |
| --- | --- |
| `BROKER_SIGNIN_ISSUER` | The provider's issuer, whose discovery document the broker reads at startup and every hour after, in a check of its own ([What the sign-in is doing](#what-the-sign-in-is-doing)), and for the page at the first sign-in each process serves, which it keeps once a read succeeds; until then a sign-in reads it again at most every 5 seconds. A read that fails stops neither the boot nor the machines the broker serves, so a provider outage never stops it serving them. `https://accounts.google.com` for Google. An absolute `https` URL, or `http` only to a loopback host, for a run on one machine. |
| `BROKER_SIGNIN_CLIENT_ID` | The broker's own OAuth client at that provider. Not Dispatch's: a token or code made for Dispatch's client signs no one in to the broker. |
| `BROKER_SIGNIN_CLIENT_SECRET_FILE` | A file holding that client's secret, read at startup and trimmed; mount it from a Kubernetes Secret. The broker refuses to start while `BROKER_SIGNIN_CLIENT_SECRET` is set, so the secret is never in its environment. |
| `BROKER_SIGNIN_DOMAIN` | The Google Workspace domain a person must belong to: the ID token's `hd` claim must name it, and its email must be verified. A person's login is their lowercased email, the form a secret's `owner` tag names. |
| `BROKER_SIGNIN_SESSION_SECONDS` | Optional. How long a sign-in lasts, counted from the moment it is made and never extended: 86400 (24 hours), the default, at most. Signing out ends it at once. A person whose Workspace account is suspended keeps approving until their session's expiry, which `broker end-sessions` ends sooner ([Ending a person's sessions](#ending-a-persons-sessions)). |

A broker missing any of the four refuses to start, naming the ones it is missing: `broker: fatal
error="the broker's approval page needs BROKER_SIGNIN_ISSUER, BROKER_SIGNIN_CLIENT_ID,
BROKER_SIGNIN_CLIENT_SECRET_FILE, BROKER_SIGNIN_DOMAIN; missing BROKER_SIGNIN_DOMAIN"`. The one
broker that starts without them is one told outright to sign nobody in, `BROKER_SIGNIN=off`
([A broker that signs nobody in](#a-broker-that-signs-nobody-in)): a deployment either signs
people in, says it signs nobody in, or does not run.

On Google, create the client once, in the Google Cloud project whose OAuth consent screen is the
Workspace's **Internal** one (APIs & Services → Credentials → Create credentials → OAuth client ID,
application type **Web application**), with one authorized redirect URI:
`<BROKER_PUBLIC_URL>/signin/callback`, for example `https://secrets.internal.example/signin/callback`.
Its client id is `BROKER_SIGNIN_CLIENT_ID`, and its secret goes in the file
`BROKER_SIGNIN_CLIENT_SECRET_FILE` names. The broker asks for `openid email profile` with PKCE,
and asks for no offline access and keeps no refresh token. A browser with no session is sent to
sign in with no `login_hint`: the page reads no record before a person signs in, so the redirect
is the same for every record id and says nothing of whether the record exists or whose it is. A
person signed in to one Google account is asked nothing; one signed in to several is shown
Google's account chooser. The page's **Sign in as someone else** link, which a person already
signed in follows, opens that account chooser (`prompt=select_account`) with the record's
approver named in it as `login_hint`. It names none for a request Dispatch could not answer for,
and a request the person may not see answers as an id no record has.

Deploy the broker with these settings before the Dispatch release whose Inbox links the page. In
between, an open Dispatch tab's **Approve** on a secret request gets the broker's
`403 DECIDE_ON_BROKER_PAGE` naming the page, and nothing is approved on Dispatch's word.

### What the sign-in is doing

`GET /signin/status` answers what this deployment's sign-in has done, read from Postgres on every
call, so every pod answers the same thing. It takes no credential, and every word in it is one of
two sets the broker itself chose: no provider's message, no login and no secret reaches it.

```json
{
  "client_check": "ready",
  "client_checked_at": "2026-03-04T09:00:11Z",
  "last_sign_in_at": "2026-03-04T08:41:02Z",
  "last_failed_sign_in_at": null,
  "last_failed_sign_in_reason": null,
  "last_decision_at": "2026-03-04T08:41:40Z"
}
```

A fact that has never happened is `null`, so a deployment nobody has signed in to yet is not a
deployment whose sign-in broke. What an operator reads from each field:

- `client_check` and `client_checked_at`: what the broker's own client was found to be at the
  provider, and when. Each pod checks it at startup and every hour after, by asking the token
  endpoint to redeem an invalid code with the broker's client credentials. The status of the
  answer alone decides. `ready` is the provider refusing that code (`invalid_grant` at a refusal's
  status, a `4xx` that is no `408` or `429`), which it does only for a client it accepts.
  `client_rejected` is the provider refusing the check's request (a random code, no redirect URI,
  no verifier) at a refusal's status for any other reason or none (`invalid_client`, another OAuth
  error, or no error at all); a wrong client id or secret is the usual cause, and the log line
  names the status and the error. `issuer_unreachable` is a check with no verdict on the client:
  an outage (`408`, `429` or a `5xx`, whatever OAuth error its body named, an answer cut off before
  its body arrived whole, or no answer), or an answer that is no refusal (a `2xx` naming an error,
  or a `3xx`). The check's log line says which. A check neither answers a person nor stops
  the broker: it writes this row, and it logs only a change. When it finds `client_rejected` or
  `issuer_unreachable` and its pod did not log that state last, it logs `broker: the sign-in client
  check`. When it finds `ready` after such a line, it logs `broker: the sign-in client check finds
  the client ready again` ([Health and logs](#health-and-logs)). So a provider that stays away for
  a day is one line, not one each hour.
- `last_sign_in_at`: when a person last finished signing in. Long silence on a deployment people
  use is the signal, read beside `last_decision_at`.
- `last_failed_sign_in_at` and `last_failed_sign_in_reason`: when a sign-in last failed at the code
  exchange or at the ID-token check, and why, as one of `invalid_client`, `unauthorized_client`,
  `redirect_uri_mismatch`, `invalid_grant`, `issuer_unreachable`, `bad_issuer`, `bad_audience`,
  `bad_signature`, `bad_nonce`, `not_in_domain` and `email_not_verified`. The status of the token
  endpoint's answer alone decides whether it answered, once the answer arrived whole: a code
  exchange it answers `408`, `429` or `5xx`, whatever error its body names, answers with a body cut
  off before it arrives whole, or does not answer, is `issuer_unreachable`, as are a discovery
  document and a key set to check the ID token against that could not be read; every other
  answer is the endpoint answering, a failed sign-in refused `403`. The first four are that
  answer's own error, written only from a `4xx`; a `4xx`
  naming no error or another, and a `2xx` naming one, write nothing. The first three
  are the client's registration, `not_in_domain` and `email_not_verified` are the person rather
  than the deployment, and a failure none of the eleven names leaves the row alone and is logged
  instead.
- `last_decision_at`: when a person last approved or denied a request on the page.

### Ending a person's sessions

A broker session lasts `BROKER_SIGNIN_SESSION_SECONDS` from the moment it was made and is never
extended, so a person whose Workspace account is suspended can still approve until it expires. To
end every browser session one login holds, wherever and whenever it was made, run the subcommand
`end-sessions` with that login ([Running a subcommand](#running-a-subcommand) says where):

```text
end-sessions: ended 2 sessions of ada@example.com
```

It writes: it deletes that login's rows of `browser_sessions`, and nothing else. It reads the same
settings the serving process does, so it reaches the same database and signs in to it with the
same login, binds no listener and applies no migration: an image older than the servers cannot
migrate the database behind them on its way to ending a session. The person's next visit to a
request's page signs them in again, if the provider still lets them; to stop that, take them out
of the Workspace or out of `BROKER_SIGNIN_DOMAIN` first.

### Counting old agent sessions

`envoy-broker old-sessions` reads `sessions_before_token_facts`, the sessions the broker knew before it recorded what each session's tokens were issued for.
It prints `old sessions`, `no principal` and `several principals, each counted below`, then the count for each kind of principal and each service account.
A session with several principals counts under each of them; no line names a session.
It reads only `BROKER_DATABASE_URL`, binds no listener and applies no migration.
It exits 0 after printing the counts, 2 for a usage error or a database setting that `config.LoadDatabase` refuses, and 3 for a failure to open or read the database.
[Running a subcommand](#running-a-subcommand) says where to run it.

### Running a subcommand

The broker takes the subcommands `end-sessions`, `versions` ([A migration recorded under
another file](#a-migration-recorded-under-another-file)), `revoke-dispatch-signins` (step 3 of
rolling `BROKER_DISPATCH_SIGNIN` back, above), `old-sessions`, which counts the sessions the broker
knew before it kept what each session's tokens were issued for, by kind of principal and by service
account, and names none, `after-restore` ([After a restore of the broker's
database](#after-a-restore-of-the-brokers-database)), `issuer-keys` ([Rotating the token-signing
key](#rotating-the-token-signing-key)), `profiles check`, which reads the
file `BROKER_PROFILES_FILE` names and needs no setting, `program-records check`, which judges a
file of program records and needs no setting, `approvals count`, which reads a file of
log entries, `policy-config`, which reads a settings file and no setting
([Ordering a profiles change](#ordering-a-profiles-change)), `judge-dispatch-check`, which checks
the model judge's Dispatch settings, `policy-head`, which prints the
committed policy head's identity ([The committed policy head](#the-committed-policy-head)),
`policy-addresses`, which lists the addresses an activation must cover with the processes at each,
answers whether they hold its candidate or serve it, and retires an address with no process, and
`policy-activation`, which prints the receipt an activation left ([The revision
fence](#the-revision-fence) has both); the removed `airlock-check` is refused naming `profiles
check`, anything else is refused with a usage line, and `envoy-broker` with no argument serves.
`end-sessions`, `versions`, `revoke-dispatch-signins`, `old-sessions`, `after-restore`,
`issuer-keys`, `policy-head`, `policy-addresses` and `policy-activation` sign in to the broker's
database as the server does and bind no listener. `end-sessions` and `versions` need all three
items below. The other listed commands read only `BROKER_DATABASE_URL` (`config.LoadDatabase`)
and need the first item, including the credentials for RDS IAM or password sign-in.

- a route to the broker's database, such as any proxy the broker's pods reach it through, and the
  serving broker's `BROKER_DATABASE_URL`, with whatever else it signs in to the database with:
  where that URL is an RDS IAM one, the AWS identity the broker mints its tokens from, through the
  AWS SDK's default credential chain; where it signs in by password and the URL holds none, the
  password from `PGPASSWORD` or a passfile. `versions` needs the same for
  `BROKER_NATS_LOGIN_DATABASE_URL`, where the serving broker has it;
- `BROKER_PUBLIC_URL` and the secret store's settings, as the serving broker has them
  (`BROKER_SECRETS_STORE`, `BROKER_SECRETS_PREFIX` and that store's key setting), which every
  process of the image that reads the broker's settings requires;
- `BROKER_SIGNIN=off`, in place of the serving broker's sign-in: no subcommand signs anyone
  in. `BROKER_SIGNIN=off` refuses to start beside any sign-in or judge setting, so leave unset the
  four of the sign-in client, `BROKER_SIGNIN_SESSION_SECONDS` and `BROKER_SIGNIN_DEVICE_AUDIENCE`,
  and the model settings (`BROKER_JUDGE_MODEL_URL`, `BROKER_JUDGE_MODEL`,
  `BROKER_JUDGE_MODEL_PROTOCOL`, `BROKER_JUDGE_MODEL_AUDIENCE` and `BROKER_JUDGE_MODEL_ACCOUNT`),
  since a broker that signs no one in runs no judge. The Dispatch reader can still serve the assignee lookup.

Take those from wherever your deployment keeps them, and run the subcommand wherever it lets you
run a one-off process of the image: an exec into a broker pod,
`kubectl -n <namespace> exec <broker pod> -- envoy-broker end-sessions ada@example.com`, or a
one-off pod, job or container of the image with those settings in its environment. `end-sessions`
writes through that login, and `revoke-dispatch-signins`, `after-restore` and `issuer-keys` through the
broker itself; `versions` and `policy-head` write nothing. Run `end-sessions`, `revoke-dispatch-signins`
and `issuer-keys` with the image that serves now, `versions` with the image you mean to roll out,
`after-restore` with the image that serves after the restore, and `policy-head` with a released image,
never a build of a branch.

### A broker that signs nobody in

A deployment whose way of signing people in is not settled yet runs the broker with
`BROKER_SIGNIN=off` and none of the `BROKER_SIGNIN_*` settings. It serves machines and pods as any
broker does and approves nothing.

In a Kubernetes manifest, quote the value. YAML 1.1 reads a bare `off` as the boolean `false`, so
the API server refuses the manifest, or a template renders it as `"false"`, which the broker
refuses (`BROKER_SIGNIN must be off or unset, got "false"`):

```yaml
env:
  - name: BROKER_SIGNIN
    value: "off"
```

Such a broker:

- It serves no approval page: every route under `/approve` and `/signin/`, `GET /signin/status`
  among them, answers 404, and no sign-in client check runs.
- A request naming a secret whose answer would be a person's approval — a human-tier secret,
  another person's `tier=agent` secret, a secret the session's operator withheld from it — is
  denied at once, whatever its reason says, and nothing waits in anyone's Inbox. The session reads
  `<NAME>: a person must approve it, and this broker signs nobody in (BROKER_SIGNIN=off)` after
  `was denied: `, and the command exits 77.
- What the policy grants at once is granted as on any broker: a person's own and a shared
  `tier=agent` secret for their sessions, and a service's own secret for its pods. A machine
  login, which a person decides on Dispatch's machine-login page, is unchanged.
- A request still pending from a broker with sign-in on — one an earlier run left, or one a pod
  still on sign-in queues during a roll — is denied by the next sweep of a pod at the committed
  policy head, within `BROKER_SWEEP_SECONDS`, and leaves the approver's Inbox: the session reads
  `was denied: a person must approve it, and this broker signs nobody in (BROKER_SIGNIN=off)`, and
  the request records
  `broker:signin-off` as having decided it. That denial is a decision of the policy's, made under
  the committed policy head ([The revision fence](#the-revision-fence)) and recording its
  `policy_revision`: a pod behind the head, or whose profile generation or configuration cannot
  reach it, denies nothing at that sweep and takes no policy load for it, and the request is left
  to the pods at the head. The sweep expires overdue requests first, as on any
  broker, so one whose deadline has passed is normally expired instead; if that expiry fails,
  a pod at the committed policy head still denies it. No clock bounds the selection, so the
  database's `created_at` cannot
  hide a request from it. A grant approved before stays until it ends as any grant does, and a
  request signed for another broker sharing the database, at another `BROKER_PUBLIC_URL`, is
  left to that broker.
- `BROKER_PUBLIC_URL` is held to an `http` or `https` URL whether sign-in is on or off, by the
  broker's last configuration check: `BROKER_PUBLIC_URL must be an http or https URL, got the
  scheme "ftp"`.

`off` is the one value it takes: any other, `OFF` or `disabled` among them, refuses to start
naming it, `broker: fatal error="BROKER_SIGNIN must be off or unset, got \"disabled\""`. `off`
beside any `BROKER_SIGNIN_*` setting refuses to start naming the ones set, since the deployment
has asked for both: `BROKER_SIGNIN=off turns the broker's person sign-in off, and
BROKER_SIGNIN_DOMAIN is set: set BROKER_SIGNIN=off or the sign-in settings, not both`. `off`
beside the [model judge](/legion/broker/concepts/#the-model-judge)'s settings refuses too, since
the judge decides only a request that waits for a person. With `BROKER_SIGNIN` unset, a broker
missing a sign-in setting refuses exactly as above, so a deployment that lost its sign-in settings
never starts without its approval page.

`BROKER_SIGNIN` is part of the policy configuration, so the new setting comes at a greater profile
generation and takes effect at its activation, not as a pod starts
([Ordering a profiles change](#ordering-a-profiles-change)). Give the pods the new setting as their
candidate, in `BROKER_CANDIDATE_POLICY_SETTINGS_FILE` beside `BROKER_CANDIDATE_PROFILES_FILE`, while
they serve the old one. Every pod then switches in place at the commit, and none denies a request
under a setting that is not in force. Do not stop the pods of the old setting first: a pod that starts
with the new one alone waits for the activation and serves nothing, and an activation needs a serving
pod at each address, so nothing could activate it.

- **Turning sign-in on.** Set the four `BROKER_SIGNIN_*` settings in the pods' environment, leave
  `BROKER_SIGNIN` as it is there, name the new value in the candidate's settings file, roll the pods
  and activate. A session denied before the commit reads `BROKER_SIGNIN=off` in its denial and asks
  again after it. Unset `BROKER_SIGNIN` in the next apply, which makes the policy the pods' own.
- **Turning sign-in off.** Name `BROKER_SIGNIN=off` in the candidate's settings file, leave the
  `BROKER_SIGNIN_*` settings and the model judge's in the environment, which the old setting still
  uses, roll the pods and activate. Every request still pending when a pod's sweep reaches it after the
  commit, within `BROKER_SWEEP_SECONDS`, is denied, and a grant approved before it stays. Unset those
  settings in the next apply.

## Signing in to RDS by IAM token

On Amazon RDS or Aurora the broker can sign in to its database with an
[IAM auth token](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/UsingWithRDS.IAMDBAuth.html)
instead of a password, so no database password exists for it to hold or for RDS to rotate under
it. It does so when `BROKER_DATABASE_URL` names a user and no password and its host is an RDS
endpoint, one ending in `.rds.amazonaws.com`:

```sh
BROKER_DATABASE_URL='postgres://broker@<cluster endpoint>:5432/broker?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem'
AWS_REGION=<region>
```

Each new connection signs in with a token the broker mints for that user and host, signed with
the AWS SDK's default credentials in the region `AWS_REGION`, `AWS_DEFAULT_REGION` or the shared AWS
config names; with none, the broker refuses to start. A token is good for 15 minutes from its mint and
is checked only when a connection signs in, so a connection the broker holds longer keeps working,
and the next connection it opens brings a fresh token. The broker's AWS identity needs
`rds-db:connect` on the database user,
`arn:aws:rds-db:<region>:<account>:dbuser:<cluster resource id>/<user>`, and the database user
must be a member of `rds_iam`. The cluster needs IAM database authentication turned on. Give the
broker a database user of its own, and never grant `rds_iam` to the RDS master user, directly or
through a role it belongs to: once a user holds it, IAM authentication takes precedence over that
user's password
([AWS's limitations of IAM database authentication](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraUserGuide/UsingWithRDS.IAMDBAuth.html#UsingWithRDS.IAMDBAuth.Limitations)),
so the master could no longer sign in with its password.

A token is a password to the database until it expires, so the broker sends one only to a server
it has verified. The URL must name that one host, with `sslmode=verify-full` and an `sslrootcert`
file (the Envoy image ships the RDS CA bundle at `/etc/ssl/rds/global-bundle.pem`); otherwise the
broker refuses to start, naming the host: `sslmode=require` encrypts but verifies nothing, and
`sslrootcert=system` (in the URL or `PGSSLROOTCERT`) names the system trust store, which holds no RDS
CA, so every sign-in would fail. The bundle sits outside the system trust store, so nothing else in
the image trusts it. It is the
[global bundle](https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem) AWS publishes,
vendored as `packages/envoy/docker/rds-global-bundle.pem` with the date it was fetched and its
checksum.

A URL with a password, a passwordless URL whose password libpq supplies (`PGPASSWORD` or a
passfile), or a host that is not an RDS endpoint (a local Postgres that trusts its clients, say)
connects as given and mints nothing. The broker substitutes no password into the URL: it refuses
to start while the removed `BROKER_DATABASE_PASSWORD` is set or the URL names its
`${BROKER_DATABASE_PASSWORD}` placeholder.

## What it depends on

| Dependency | What the broker needs from it |
| --- | --- |
| Postgres | A database the broker owns (`BROKER_DATABASE_URL`). The broker applies its own migrations at startup; they only move forward, so never run an older broker against a database a newer one has migrated. Each process also holds one connection outside its pool, for as long as it runs, to hear what the other processes reread ([Running more than one pod](#running-more-than-one-pod)). On Amazon RDS it can sign in by IAM token instead of a password ([Signing in to RDS by IAM token](#signing-in-to-rds-by-iam-token)). |
| Rolling back | Once any secret carries `type`, never roll the broker back past the first release that reads it, the first whose `GET /v1/settings` answers `secret_type_tag: true`: that release is the rollback floor. Every broker from legion-envoy-v16.0.0 to the release before the floor reads only the old `kind` tag, and serves a secret that carries `type` alone as a stored secret, releasing its stored GitHub App key or refresh token to every grant as its value. The `mint-service-account: type-secret` tag `agent-secrets secret` writes beside every type does not stop such a broker: only the brokers from legion-envoy-v13.19.0 to the release before v16.0.0 read it, and refuse the secret as `mint-target-malformed`, while every broker from v16.0.0 to the release before the floor ignores it and one older than legion-envoy-v13.19.0 reads no such tag. A rolling deploy to the floor leaves the same hole while a pod of an earlier release still serves, so write no type until every pod runs the floor or later. To go back past the floor anyway, first disable every type secret's versions. |
| Rolling back past the project tags | Never roll back past the release that reads `dispatch-project` and `project-channels` while any secret carries either tag without its rollback guard ([Rolling back past the project tags](#rolling-back-past-the-project-tags)). |
| The secret store | The agent secrets: every secret whose name starts with `BROKER_SECRETS_PREFIX`, carrying `owner` and `tier` (AWS tags, Secret Manager annotations, or the fields of a 1Password item's `cipher` section), encrypted with the agent-secrets key (on 1Password, the vault's own), and holding a current value. A `type` tag makes the broker mint a release from that value. [Concepts](/legion/broker/concepts/#owner-and-tier-who-may-have-which-secret) describes the tags, the name each secret is asked for by, and how often the broker rereads them. `BROKER_SECRETS_STORE` names which store, and the rows below say what each needs. |
| AWS Secrets Manager (`aws-secrets-manager`) | The broker calls AWS with the SDK's default credential chain (environment, shared config, or the workload's role), in a region (`AWS_REGION`, `AWS_DEFAULT_REGION` or the shared config). It needs `secretsmanager:ListSecrets` (which takes no resource, so on `*`), `secretsmanager:DescribeSecret` (to reread one secret) and `secretsmanager:GetSecretValue` on the namespace's secrets, `kms:Decrypt` on the agent-secrets key (`BROKER_SECRETS_KMS_KEY_ARN`), `kms:ListAliases` (on `*`, called only when a secret names its key by an alias), and, when it signs in to RDS by IAM token, `rds-db:connect` on its database user; nothing else. |
| Google Cloud Secret Manager (`gcp-secret-manager`) | The broker calls Secret Manager under [Application Default Credentials](https://cloud.google.com/docs/authentication/application-default-credentials): on GKE, Workload Identity Federation for the pod's Kubernetes ServiceAccount, with no key file and no Google service account; the boot log's `secret store … credentials=application-default` line says so. Its principal needs `secretmanager.secrets.list` on the project (the listing takes the project as its parent) and `secretmanager.secrets.get`, `secretmanager.versions.get` and `secretmanager.versions.access` on the namespace's secrets: `roles/secretmanager.viewer` on the project and `roles/secretmanager.secretAccessor` with an IAM condition `resource.name.startsWith("projects/<number>/secrets/<id prefix>")` cover them. The condition narrows only the accessor binding, so the broker reads values from the namespace alone; the viewer role reaches every secret's metadata in the project (its annotations, its versions' state and its IAM policy), never a value. A secret is served while its `versions/latest` is `ENABLED`, encrypted with the key `BROKER_SECRETS_KMS_KEY_NAME` names (`replication.automatic.customerManagedEncryption`; a secret on Google's default encryption is refused `not-on-agent-secrets-key`); one with an `expire_time` is scheduled for deletion and left out, as a Secrets Manager secret in its recovery window is, and a grant made before it no longer reads its value, though Secret Manager still would until that time. Every Secret Manager call but reading a value counts against the project's read quota, [600 a minute, shared by everything in the project](https://docs.cloud.google.com/secret-manager/quotas) (reading a value has its own 90,000). The broker's worst case against it is the sum of: a reload every five minutes, one listing plus one call per secret (a 200-secret namespace, about 40 a minute); the public reread route, two each, bounded across all callers of **each process** at one reread every `N² × 1 second`, where `N` is the pods that process counted at its last beat and never fewer than two — one every 4 seconds at two pods, one every 9 at three, one every 16 at four — which holds the whole fleet at the same 120 metadata reads a minute whatever `N` is (see [Running more than one pod](#running-more-than-one-pod)); each session's rereads for names it was not served, two each, at most one per session every ten seconds; and value releases, a type secret's among them, one per distinct secret per 30 seconds (two for a secret whose latest version is disabled), since the broker trusts its last check of a secret, readable or not, for that long (so a delete made outside `agent-secrets secret` stops releases at most 30 seconds after Secret Manager's own metadata shows it, which Google documents as eventually consistent; `agent-secrets secret delete` rereads the name, and the broker then releases nothing more). A busy fleet of sessions requesting unknown names can still spend the quota, and other workloads in the same project draw on it too, so give the agent secrets a project of their own. On the metadata calls the broker retries an `UNAVAILABLE` answer and never a `RESOURCE_EXHAUSTED` one, which would only spend more of that quota; reading a value keeps the client library's own retry of both, against its separate quota. On Secret Manager the agent-secrets key gates no caller: Secret Manager's service agent makes the KMS calls, so writing a secret onto the key and reading it need no KMS permission, and being on the key is the namespace's convention, not a second permission check as it is on AWS. Secret Manager makes the KMS calls itself, so the broker needs no KMS permission; the Secret Manager service agent needs `roles/cloudkms.cryptoKeyEncrypterDecrypter` on the key. |
| 1Password (`onepassword`) | The broker calls 1Password over outbound HTTPS through the 1Password Go SDK, signed in with the service account token `BROKER_ONEPASSWORD_TOKEN_FILE` holds, which needs `read_items` on the vault `BROKER_ONEPASSWORD_VAULT` names and no other access; the boot log's `secret store … credentials=service account token file` line says so. Its requests come out of the account's daily limit, which the account's other service accounts share, and the broker holds itself under `BROKER_ONEPASSWORD_DAILY_REQUESTS` of them with an hourly count in its Postgres ([What to run](#what-to-run)). |
| Type secrets | A `google-session` secret needs an entry in `BROKER_GOOGLE_SESSION_SECRETS`, outbound HTTPS access to `cloudkms.googleapis.com`, and `roles/cloudkms.signer` on the bound key for the broker's own Google identity; a signature Cloud KMS refuses, fails or does not give within 10 seconds answers the session `502 MINT_FAILED` naming Cloud KMS (`class=upstream`). A `github-app` secret needs outbound HTTPS access to `api.github.com`, and a `github-owners` tag naming the GitHub accounts it mints for, which the deployment sets when it creates the secret. A `github-app-kms` secret needs the same access and tag, an entry in `BROKER_KMS_APP_SECRETS` binding it to the key version its value names (a secret the setting binds to no version, or to another, is refused and signs nothing: `class=binding`), outbound HTTPS access to `cloudkms.googleapis.com`, and the broker's own Google identity holding `roles/cloudkms.signer` on the Cloud KMS key its value names, since the broker has Cloud KMS sign each App JSON Web Token with that key version and holds no key itself, and `roles/cloudkms.publicKeyViewer` on it, without which each check logs a WARN line and no fingerprint (below); the broker reaches Cloud KMS at its first signature, a signature Cloud KMS refuses, fails or does not give within 10 seconds answers a session's release `502 MINT_FAILED` naming Cloud KMS, and a call through the airlock's proxy `503 GRANT_UNREADABLE`, which does not name it (`class=upstream`), and each pod checks a binding, an App and a key version, with one signature and GitHub's `GET /app` when it becomes the App's current one in that pod, refusing a key version GitHub answers another App for ([A GitHub App key in Cloud KMS](/legion/broker/concepts/#a-github-app-key-in-cloud-kms)). A `github-installations` secret needs no outbound access and no setting: it needs the same `github-owners` tag and a minter outside the broker that stores new installation tokens in it more often than every 40 minutes (every ten minutes leaves three runs in a row to fail), since the broker hands a stored token over only while more than 20 minutes of it are left ([Requests and grants](/legion/broker/concepts/#requests-and-grants)). A `google-login` secret needs outbound HTTPS access to `oauth2.googleapis.com`. An `azure-login` secret other than the one `BROKER_AZURE_LOGIN_SECRET` names needs `BROKER_AZURE_ISSUER`, the issuer of the cluster's ServiceAccount tokens, and the broker's own ServiceAccount holding a Role in the namespace `cipher-azure` that grants `get` and `create` on `serviceaccounts` and `create` on `serviceaccounts/token`, and nothing more, since the broker mints each such secret's token as a ServiceAccount of that namespace named after the secret, which it makes at the first release; the broker reaches the cluster's API as its pod does, with the pod's mounted ServiceAccount token and CA. The secret `BROKER_AZURE_LOGIN_SECRET` names needs instead the projected token `BROKER_AZURE_TOKEN_FILE` names. A `google-service-account` secret needs outbound HTTPS access to `iamcredentials.googleapis.com`, an entry in `BROKER_SERVICE_ACCOUNT_SECRETS` binding it to one account, and the broker's own Google identity holding `roles/iam.serviceAccountTokenCreator` on each bound account, on the reader account `BROKER_DIRECTORY_ACCOUNT` names where the deployment reads groups (Google Workspace groups, below), on the account `BROKER_PERSON_POD_ACCOUNT` names where it serves people's pods (below), and on no other, since the broker mints the token by impersonating that account; without the role Google refuses the mint and the session is answered `502 MINT_FAILED`. An `anthropic-federation` secret needs outbound HTTPS access to `iamcredentials.googleapis.com` and `api.anthropic.com`, an entry in `BROKER_SERVICE_ACCOUNT_SECRETS` binding it to one account, the broker's own Google identity holding `iam.serviceAccounts.getOpenIdToken` on that account (`roles/iam.serviceAccountOpenIdTokenCreator`, or Token Creator, which holds it too), since the broker mints that account's identity token for the audience `https://api.anthropic.com`, and an Anthropic federation rule that admits that account's token for the organization and service account its value names, with a `token_lifetime_seconds` of 3600 or less ([Anthropic's reference](https://platform.claude.com/docs/en/manage-claude/wif-reference)). A `tailscale-federation` secret needs outbound HTTPS access to `api.tailscale.com`, `BROKER_TAILSCALE_FEDERATION_SECRET` binding it to the client id its value names ([Google service account bindings](#google-service-account-bindings) describes both settings), `BROKER_TAILSCALE_TOKEN_FILE` naming a projected ServiceAccount token of the broker's pod, whose audience is `api.tailscale.com/<client id>` unless the federated identity sets another, and a [Tailscale federated identity](https://tailscale.com/docs/features/workload-identity-federation) of that client id that admits the token's issuer and subject. The broker reads the file at each mint, so it uses a rotated token without a restart. No default path exists: while both settings are unset, each such mint is refused and the broker runs as before. A `userdata` secret needs outbound HTTPS access to `iamcredentials.googleapis.com` and `sts.googleapis.com`, an entry in `BROKER_SERVICE_ACCOUNT_SECRETS` binding it to one account, the broker's own Google identity holding `iam.serviceAccounts.getAccessToken` on that account (`roles/iam.workloadIdentityUser` for its Workload Identity principal, or Token Creator), and the account holding a role on the objects under `users/` in the bucket its value names ([A person's user data](/legion/broker/concepts/#a-persons-user-data)). **The deployment's binding, not the secret's stored value, chooses which account the broker impersonates.** A secret bound to no account, and a stored value naming an account other than the bound one, release nothing and are logged `class=binding`, so a secret someone writes with another person's account in it mints no token, and a secret the deployment never bound mints none either. What the secret's own tags still decide is who may ask for it (`requesters`) and what the token can do (`scopes`, on a `google-service-account` secret), so the write access to a bound secret is an administrator's ([People who manage secrets](#people-who-manage-secrets)). The broker reads the stored value for each release, as it reads any secret, and returns only the minted token. It also reads each type secret's value once for each version and type a pod lists, to check it, and refuses a secret whose value its type's minter could not mint from ([the value read](#the-value-read)). It needs no IAM permission to mint a `github-app` or a Google login value, and `BROKER_SERVICE_ACCOUNT_SECRETS`, `BROKER_KMS_APP_SECRETS` and `BROKER_GOOGLE_SESSION_SECRETS` are the settings that bind a secret of these types to its account or its key version. A mint GitHub, Google, Anthropic or Tailscale refuses answers the session `502 MINT_FAILED`, naming their reason, and logs `broker: mint failed` (below); so does a `github-installations` token with 20 minutes or less left (`class=upstream`). A call to GitHub, Google or the cluster's Kubernetes API, but not one to Cloud KMS, that answered a 5xx or a rate limit, or got no answer, is attempted up to three times before that ([the mint retry](#the-mint-retry)); an Anthropic federation exchange and a Tailscale one are each sent once. A GitHub profile the installation cannot serve, because its permissions cut to what the installation holds leave none or because GitHub refuses a repository it names, answers `422 PROFILE_MINT_REFUSED` instead and logs `broker: narrowing refused`; so does a `github-installations` profile whose stored token holds a permission past the profile's, holds none of its permissions but `metadata`, or reaches other repositories than the profile names. Behind the airlock GitHub is asked for the token at the grant's first call, so a repository it refuses is that call's `403 PROFILE_MINT_REFUSED`. A target outside the profile answers `400 TARGET_REFUSED`, naming the profile's accounts and repositories, and a target naming repositories of a `github-installations` profile other than exactly the profile's repositories of its account answers `400 TARGET_REPOSITORIES_REFUSED`. |
| Google Workspace groups (optional) | To serve a secret whose `owner` or `requesters` names a group, outbound HTTPS access to `admin.googleapis.com` (or the base URL `BROKER_DIRECTORY_URL` names) and to `iamcredentials.googleapis.com`, and the reader account `BROKER_DIRECTORY_ACCOUNT` names, with Workspace's Groups Reader admin role assigned to it, `roles/iam.serviceAccountTokenCreator` on it for the broker's own Google identity, and the IAM Service Account Credentials API turned on in its project. The broker reads each group a served secret names when a five-minute read of the namespace first names it and once an hour after that, and a group it has not read for 2 hours admits nobody. So a Directory or IAM outage, a missing grant or a missing role leaves every group's requests with nobody to decide them, and every grant that rests on a group without a release, within 2 hours; each read's `group members read` line names the cause ([Health and logs](#health-and-logs)). |
| People's pods (optional) | To serve people's pods of role namespaces (`BROKER_PERSON_ROSTER_GROUPS`), outbound HTTPS access to the person pods' cluster's API server (`BROKER_PERSON_POD_API`) and to `iamcredentials.googleapis.com`; the account `BROKER_PERSON_POD_ACCOUNT` names, with `create` on `tokenreviews.authentication.k8s.io`, `get` on `pods` in each roster namespace, `get` on `sandboxes.agents.x-k8s.io` in each namespace that `BROKER_PERSON_POD_ATTESTED_AFTER` names, and whatever the cluster's provider needs before it reaches the API server (on GKE, `container.clusters.get`), and `roles/iam.serviceAccountTokenCreator` on it for the broker's own Google identity; and the Google Workspace groups of the row above, for the roster groups. Each call to the cluster waits at most 10 seconds. A cluster or IAM outage, or a missing grant, refuses each such pod's login, enrolment and renewal `503 CLUSTER_UNAVAILABLE` (a missing Sandbox grant refuses only the enrolment, and only of a pod that a Sandbox controls and that was created after the cutoff), and a pod whose cluster stays silent for a whole lease loses its enrollment; a roster group the broker has not read for 2 hours admits nobody, which stops every person's pod of its namespace ([What to run](#what-to-run)). |
| The memory store (`memory`, development only) | `BROKER_SECRETS_STORE=memory` holds the agent secrets in the process, read from the JSON file `BROKER_MEMORY_SECRETS_FILE` names: each secret's `name`, `tags` and `value`, with `off_key: true` for one the policy must refuse as off the agent-secrets key, and no key of its own, since nothing here calls a cloud. The broker reads the file again on every call it makes of the store, so an edit is a write. It is the one development store: a start that sets a local-only setting (a port-0 `BROKER_PUBLIC_URL`, an `http` edge URL, the airlock's test settings) is refused with any other store. The [configuration reference](/legion/broker/reference/config/#variables-the-broker-reads) gives the file's format. |
| Dispatch | Dispatch's server calls the broker's account routes as its own ServiceAccount: it lists the requests and machine logins waiting on the signed-in person, each secret request with its page on the broker (`approve_url`), which its Inbox links to, and relays a person's machine-login decisions and revokes. Set Dispatch's `DISPATCH_AGENT_SECRETS_URL` to the broker's URL and `DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE` to the path of its projected token of an audience `BROKER_K8S_OIDC_AUDIENCE` lists, and list that account in the broker's `BROKER_API_ACCOUNTS`. Without the URL, Dispatch hides its credential pages. Deploy a broker with the approval page before a Dispatch whose Inbox links it ([Approval sign-in](#approval-sign-in)). |
| GitHub App operations (optional) | To let a service make the App operations that take the App's own JSON Web Token ([GitHub App operations](/legion/broker/concepts/#github-app-operations)), list its account in `BROKER_API_ACCOUNTS` under `dispatch` or `legion-daemond`, one entry for each account, so each project's daemon is its own entry, and bind each of those names in `BROKER_GITHUB_APP_OPERATIONS` to the stored `github-app` or `github-app-kms` secret its operations are signed as and the App id it must name, such as `dispatch=WIDGETS_APP:123456`. Hold each project's daemon account to its own project's repositories in `BROKER_GITHUB_APP_REPOSITORIES`, such as `system:serviceaccount:legion-acme:legion-daemon=acme/widgets,acme/*`; an account it lists no repositories for may name any. The broker reaches `api.github.com` for them as it does for a release, each attempt bounded to 5 seconds, and Cloud KMS for a `github-app-kms` secret. A caller with no binding is refused every operation `503 APP_OPERATIONS_UNBOUND`, and a binding whose secret the first policy serves as no GitHub App is named at boot (below). |
| The sign-in provider | A person's browser signs in to the broker at the provider (Google, under the Workspace's internal consent screen), and the broker reaches its token endpoint and keys over HTTPS at a sign-in, and its discovery document at the first sign-in each process serves (kept once a read succeeds) and at the client check it takes at startup and every hour after. A discovery that could not be read, a code exchange the token endpoint answers `408`, `429` or `5xx`, answers with a body cut off before it arrives whole, or does not answer, or a key set to check the ID token against that could not be read, answers the page `503` with `Retry-After: 5`, naming the issuer, and logs `approval sign-in: reach the provider`; machines are served as before, and `GET /signin/status` reports `issuer_unreachable`: in `last_failed_sign_in_reason` for a failure at the sign-in's callback, and in `client_check` once a client check finds the provider down, which is the only field that shows a failure at the sign-in's start ([What the sign-in is doing](#what-the-sign-in-is-doing)). |
| Kubernetes (optional) | To enroll pods, and to let a service log in with its token (`BROKER_SERVICE_LOGINS`), `BROKER_K8S_OIDC_ISSUER` names the ServiceAccount token issuer of each cluster whose pods or services present a token, and `BROKER_K8S_OIDC_AUDIENCE` lists the audiences their projected tokens carry, one list that serves every issuer `BROKER_K8S_OIDC_ISSUER` names ([Moving callers to another pod-token audience](#moving-callers-to-another-pod-token-audience)). At its start the broker tries to read each issuer's discovery document once, for at most 10 seconds, then reads in the background each one it could not, and starts whether or not it can; the token exchange reads the issuers `BROKER_EXCHANGE_K8S_ISSUER` names the same way. An issuer whose discovery document or key set cannot be read refuses no token: each route that checks a token of that issuer answers `503` with `Retry-After: 5`, the 5 seconds before the broker reads a discovery document or a key set that failed again, and the code `ISSUER_UNAVAILABLE` (beside OAuth's `temporarily_unavailable` on the token exchange, and as `issuer_unavailable` on the NATS writer hold's routes), and logs `broker: <operation> failed` ([Health and logs](#health-and-logs)). The broker's clients wait that out and ask again. Meanwhile the broker serves every other issuer's tokens, and a token whose key it holds from its last good read of the issuer's key set still verifies. Every route but the token exchange still refuses a token of an issuer it does not take, since it reads the issuer from the token itself, and a token of another audience, or an expired one, the same way. A token exchange of two or more issuers also reads the issuer from the token first, and refuses a token of an issuer it does not take with `400 invalid_request`; a token exchange of one issuer checks every token's signature against that issuer's keys before it compares the token's issuer, so while that issuer cannot be read it answers a token of another issuer `503` too. The token exchange checks the signature of a token of an issuer it takes before its audience and its expiry, so it answers a token of another audience, or an expired one, `503` too. The exception is a token whose `exp` is null, becomes 0 in whole seconds (as 0.5 does) or is read as a time after the year 9999. The exchange refuses it `400 invalid_request` before it looks for that token's key. A number such as `1e19` can overflow to a negative time on amd64, and the exchange then handles that token as it does an expired one. |
| Google Cloud (optional) | To let machines trade their Google identity tokens, `BROKER_GOOGLE_OIDC_AUDIENCE` names the audience of those tokens, and `BROKER_VM_SERVICES`, `BROKER_VM_PROJECTS`, `BROKER_VM_INSTANCES`, `BROKER_VM_EXCHANGE_ACCOUNTS` and `BROKER_VM_EXCHANGE_JOB_ACCOUNTS` describe each fleet. The broker fetches Google's discovery document at startup and refuses to start if it cannot. A key set of Google's that cannot be read once the broker serves is answered as the row above says. |
| Envoy (optional) | With `BROKER_ENVOY_URL`, the broker tells a waiting agent session, best effort, when its pending request expires, or is denied by a broker with `BROKER_SIGNIN=off`. The notice goes to the session the requesting enrollment records or, for an enrollment that records none, to the session the request named, unless another principal holds that name when the sweep runs: a live binding of the name to another principal, or, where the name has none, an enrollment of another principal that records it and still carries it: a live one, a dormant one, or one whose lease lapsed while it still holds a grant or a pending request. A binding of a sign-in a person approved is that person's. A pod's principal is its account's, even under a person's login, unless the pod is a person's pod named for the session its Sandbox recorded. It calls the listener with its own projected ServiceAccount token, which `BROKER_ENVOY_ACCOUNT_TOKEN_FILE` names and which it reads again once the copy it holds is 30 seconds old or within 10 seconds of its expiry, or the listener answered `401`, so the listener must admit that account; each notice sent this way writes `broker: a wake went out on its session's agent subject, through the listener event_id=… session=… request=…` at INFO. With `BROKER_ENVOY_WAKE_LANE=brokerwake`, the broker publishes each notice to the hub itself instead, on `notifications.envoy.brokerwake.<session>`: it connects to the hub at `BROKER_ENVOY_WAKE_NATS_URLS`, or at `BROKER_NATS_URLS` where that is unset, as the user `service` with the token in `BROKER_ENVOY_WAKE_TOKEN_FILE`, and needs the right to publish on that lane and to subscribe under `_INBOX_envoy._broker_wake.>`. A broker that does not answer the hub's logins sets `BROKER_ENVOY_WAKE_NATS_URLS` and no `BROKER_NATS_*` setting for the lane; the broker that does answer them gives the right by a `broker-wake` entry in its `BROKER_NATS_SERVICES`, and the token has that broker's `BROKER_NATS_K8S_AUDIENCE`. Set the lane only where three things hold, and clear it before one of them ends: every listener of the stack runs a build that puts `notifications.envoy.brokerwake.<session>` in the filter of each session's consumer, the hub's notification stream stores the lane, and the hub lets the broker's account publish there. Under an older listener a notice counts as sent, but no session gets it and nothing logs that. A notice stands in the broker's database before it is first sent, and one whose send failed is sent again the same way it was first sent, whatever the setting names by then, for up to 72 hours. So when you set the lane setting, leave `BROKER_ENVOY_URL` and `BROKER_ENVOY_ACCOUNT_TOKEN_FILE` in place for that long, and when you clear it, leave `BROKER_ENVOY_WAKE_TOKEN_FILE`, and `BROKER_ENVOY_WAKE_NATS_URLS` where it is set, in place for that long. The listener's `401` and `403` judge the broker's token and not the notice, so each is a failed send, as a `408` and a `429` are. A notice that the listener refused with any other `4xx`, or of which no confirmed send was confirmed in that time, writes one WARN naming its session and request, as does a stored notice through the listener whose session the listener refuses as a target, which is never sent. The shared bearer `BROKER_ENVOY_TOKEN` is removed, and a broker started with it refuses to start. |
| The Envoy hub's NATS auth service (optional) | With `BROKER_NATS_URLS`, the broker answers the authorization of each connection the Envoy hub sends it: a session presenting its broker access token and a proof of its key gets its own delivery channel, and a service presenting a platform token for `BROKER_NATS_K8S_AUDIENCE` or `BROKER_NATS_GOOGLE_AUDIENCE`, from an account `BROKER_NATS_SERVICES` lists, gets its kind's grant; an `edge-listener` entry's connection gets the edge listener's grant for the projects its entry lists. A session's user expires with its token, or ten minutes after the hub asked where that comes first: the hub then closes the connection, and the session's client connects again and is decided again, so a token the broker no longer holds live keeps an open connection for ten minutes at most. The event store's NATS reader, Redpanda Connect, presents ClickHouse's credential, the CONNECT user `clickhouse` and, as its password, a NATS user JWT that the account key `BROKER_NATS_CLICKHOUSE_ISSUER` names signed, with an issue time and an expiry at most 30 days after it and after the broker's clock, and gets ClickHouse's grant (the info, pull and acknowledgements of its two durables, and `_INBOX.>`) until the JWT's expiry or 900 seconds after the hub asked, whichever comes first; the deployment holds that key's seed and the broker only its public key, and a value that is not an account public key, or is the public key of `BROKER_NATS_ISSUER_SEED_FILE`'s seed, refuses the start, naming the setting and never the value. Changing `BROKER_NATS_CLICKHOUSE_ISSUER` ends no connection already admitted, and from then every JWT the old key signed is refused, the reader's included: once the reader connects again or restarts, it is refused until a JWT the new key signed is in its Secret. To revoke a leaked JWT or the old key, take both steps. First, set the new key: give the deployment's job that mints the reader's JWTs the new account key's seed, set `BROKER_NATS_CLICKHOUSE_ISSUER` to its public key and roll out the broker, then have that job write a JWT the new key signed to the reader's Secret at once and restart the reader; where the job is a Kubernetes CronJob, `kubectl -n <namespace> create job --from=cronjob/<minter> <minter>-now` runs it at once. Second, end the old JWT's live connections: each stays open until its user expires, at most 900 seconds after the hub asked and no later than the JWT's expiry, unless the hub's servers restart in turn or the connection is kicked. Restart the hub's servers one at a time (`kubectl -n <namespace> rollout restart statefulset/<n>`), or kick each connection of the user `clickhouse` that started before the broker's rollout (the hub's `/connz?auth=1` lists each with its id, its start and its user `clickhouse/<user key>`) with nats-server's kick request, `$SYS.REQ.SERVER.<server id>.KICK` with `{"cid":<id>}`, sent from a system-account user. A connection ended either way connects again, and is refused unless it presents a JWT the new key signed. `BROKER_NATS_SERVICES` lists whitespace-separated `<kind>/<machine id or ->/<* or ->=<account>[=<issuer name>[,<issuer name>…]]` entries, an `edge-listener` entry's projects in place of `*` or `-`. A Kubernetes account's token is verified against the issuer of `BROKER_K8S_OIDC_ISSUER` that it names, with the keys the broker reads for that issuer in the background, so an issuer it cannot read stops no start and its tokens are refused until it can. The token is taken only from the issuers the account's entry names, an `edge-listener` entry's and the `operator` entry's as any other's, by their names in `BROKER_K8S_OIDC_ISSUER`, and an entry that names none takes the first issuer of that list alone, so an entry written for one cluster keeps its meaning while that cluster stays first in the list. A listed account's token from an issuer its entry does not name is refused as an account no entry lists, and the broker refuses to start on an entry that names an issuer the list does not hold, names one twice, names one on a `google:` account, or names any while `BROKER_K8S_OIDC_ISSUER` is one bare URL or unset. Every user it admits expires at most 900 seconds after the hub's own time of its request, whatever the credential. Each service login draws its length anew, evenly between 70 and 100 percent of the smaller of that maximum and the rest of its token: an hour-long token gets a login of 630 to 900 seconds. With less than two minutes left it gets the whole rest, without a draw, and the auth service warns that the token needs renewal. The `operator` and `topology` kinds, sessions and ClickHouse get no draw, and every wait for an old grant to end keeps the maximum. A user expires sooner where its credential does, at a session's `not_held_until`, or at a session's or the operator's ten-minute limit. No setting changes the 900 seconds, a longer `BROKER_ACCESS_TOKEN_SECONDS` included. The hub closes a connection when its user expires, and a client that connects again is decided again. It connects to the hub as the user `BROKER_NATS_SEED_FILE` holds, signs with the account seed in `BROKER_NATS_ISSUER_SEED_FILE` and opens each request with the curve seed in `BROKER_NATS_XKEY_SEED_FILE`; each file is refused at startup unless it holds a seed of its kind. It places every client it admits, the operator and the hold's probe included, in the hub account `BROKER_NATS_ACCOUNT` names, `$G`, the global account, when unset; a hub that keeps JetStream in an account of its own names the account its clients sit in, never the account JetStream sits in (`JETSTREAM`, which refuses the start), and must declare that account before the broker names it, since the hub refuses every client placed in an account it does not have. A value that is neither `$G` nor one subject token of at most 64 letters, digits, `_` and `-`, or one that holds an nkey seed in any spelling (in either case, behind a prefix, or split by `-` or `_`), refuses the start, naming the setting and never the value. A hub server whose render names a layout step writes the server tag `envoy-layout-<step>`, which reaches the broker in each authorization request: the broker then places each client of that server where the step's declaration places it, whatever `BROKER_NATS_ACCOUNT` names, so during a roll each server's connections follow its own step, and it refuses `layout_unknown` a request whose tags name a step this broker does not carry, or two steps. A hub writes the tag only while its `accountLayout` input names a step, and a server with no tag has every client placed as above. No grant the broker answers but the held operator's admits either stream barrier, `notifications.envoy.hold.barrier` or `notifications.envoy.mailbox.hold.barrier`, and each grant whose publish allow overlaps a flow-control form of the retired store `envoy_context_records` or one of the three role-lease keys, `$KV.envoy_role_leases.dropped.rebuilt.>`, `$KV.envoy_role_leases.hold.barrier` and `$KV.envoy_role_leases.accounts.moved`, denies it, but the held operator's own held rows on a key. Every replica answers in one queue group, so a stopped replica delays no connection. With none of these set the broker runs no auth service. `BROKER_NATS_SERVICES` may list one `operator` entry, the deployment's one operator identity, whose grant follows the NATS writer hold's phase (in `released` and `prepare` it may also delete each of the role service's nine stores), and one `probe` entry, the hold's probe. The operator entry's account also connects as two more kinds of CONNECT user, each admitted only while the hold row reads `held` and refused `operator_user_not_held` otherwise: `hold-census`, the hold's census reader, placed in the system account `$SYS` with only the `CONNZ`, `ACCOUNTZ` and `JSZ` requests to every server and a connection's `KICK`, whatever the server's step; and `operator-<account word>`, one for each store account of a layout step, placed in that account with the held rows of its streams, and admitted only from a server whose step declares that account. Under a layout step the operator's user `service` sits in `CLIENTS`, which holds no stream, and gets the `prepare` phase's grant, without the deletes of those nine stores, while the row reads `held`. The broker answers no grant in `$SYS` but the hold census's and the `connection-cut` login's. Rolling the broker back reaches a callout connection already open only when it reconnects, since the hub's servers keep the grant each was given: end a rollback with a rollout restart of the hub's pods, which is no proof that a restart occurred. Never roll the broker back below the release that reads the step tag and carries the stream barriers' deny, while any hub's render carries a step tag: an earlier broker reads no tag and places every client in the account `BROKER_NATS_ACCOUNT` names, which has lost JetStream under a layout step. Once a stack's `ENVOY_NOTIFICATIONS` captures a barrier subject, roll neither the broker nor the hub's pin back below that release until the capture is removed, since the deny is what keeps every identity but the held operator off the barriers (`packages/envoy/infra/docs/nats-hub.md`, "The stream barriers' release", has the hub's side). The hold's row, the sessions' mail paths, their lists of projects and the key of the connections' labels live in the Postgres database that `BROKER_NATS_LOGIN_DATABASE_URL` names, or in this broker's own while that is unset (`packages/envoy/infra/docs/nats-hub.md`, "The login's own database"). The broker signs in to it as it does to `BROKER_DATABASE_URL`, and starts also while it is away: until it has read it once, it admits the operator alone, and refuses a service `login_database_unread` and a session `path_try_again`, or `hold_unknown` with `BROKER_NATS_HOLD_READ=true`. It reads the paths, and stores the lists of projects, on a pool of its own (`BROKER_NATS_PATH_POOL_SIZE`, default 8, at most 64). Raise this pool and the hold's (below) where the login's database stands far from the broker, since a connection then carries fewer reads a second. A broker that serves a hub opens this pool whole at its start and keeps its connections, and with `BROKER_NATS_HOLD_READ=true` the hold's too. A statement that such a connection has prepared fails once a migration has changed the type of a column that it reads: start each copy again after a release that says so. A sign-in on a connection that gives no answer is refused, and so is one that has to wait for a connection of a full pool for longer than the read may take (500 ms for the hold, 200 ms for a path). A sign-in that waits until the database has stored its path or its list is not one of them: up to 1,024 more wait like that, each for what is left of its 1.5 s, so a disk that stands still for half a second refuses no sign-in that comes alone and holds up no service. So while connections are dead, a pool with fewer connections than sign-ins at once refuses more than one for each. One copy decides at most 64 sign-ins at once. Each copy of the broker also opens an ordinary pool to that database, of as many connections as `pool_max_conns` in `BROKER_NATS_LOGIN_DATABASE_URL` says (unset: 4, or the number of processors if that is more). A copy without `BROKER_NATS_URLS` opens this pool alone and reads the paths of its token requests on it, so `pool_max_conns` has to be large enough for them. The database has to allow the sum of the three pools for every copy, and twice that during a rollout. The hold's row is signed by the operator's Ed25519 key, whose public halves are `BROKER_NATS_HOLD_SIGNING_KEYS`, and only the operator writes it, through `/v1/nats-hold`, whose routes take the operator's token, as the auth service does, only from an issuer the `operator` entry names. With `BROKER_NATS_HOLD_READ=true` (default `false`) the auth service reads the row at each decision on a pool of its own (`BROKER_NATS_HOLD_POOL_SIZE`, default 2, at most 64) and, while no row that verifies can be read, refuses every client but the operator, which may then delete none of those nine stores, and the `connection-cut` login; the broker then needs the `operator` entry and the signing keys to start, and starts with no row, so the operator writes the first row (`POST /v1/nats-hold/restore`) before the setting is turned on. With `BROKER_NATS_STREAMS_OPERATOR_MADE=true` (default `false`) the auth service answers every client but the operator and the `topology` entry's without a stream create, update, delete or restore, so of the clients that it answers only the operator and the topology Job make or change a JetStream stream, the Job only the streams of its table, and only the operator removes one; the two audit drills, `audit-drill` and `audit-drill-control`, keep the delete of `audit/drill`, a stream that cannot exist; turn it on only once every other Envoy program beside the auth service starts with `ENVOY_STREAMS_OPERATOR_MADE=1` and reads its streams, since a program that makes its own streams is then refused the creates its start sends, and only once the hub holds every store that a running program needs, since the operator's grant holds those calls only while the hold row reads `held` (`packages/envoy/infra/docs/nats-hub.md`, "The stores that the Job does not make"). Each of the two settings is `true`, `false` or unset, and any other value refuses the start, naming the setting. |
| The model judge (optional) | Set `BROKER_JUDGE_MODEL_URL`, `BROKER_JUDGE_MODEL` and `BROKER_JUDGE_MODEL_AUDIENCE` together. The broker reaches the model over HTTPS with a Google identity token for that audience. With `BROKER_JUDGE_MODEL_ACCOUNT`, it mints the named service account's identity token through `iamcredentials.googleapis.com` on port 443, using the metadata server's access token and `roles/iam.serviceAccountOpenIdTokenCreator` on that account. If that mint fails, the request goes to a person; the broker does not fall back to its own identity token. The judge also requires the Dispatch reader below. |
| The judge and assignee lookup's Dispatch reader (optional) | Set `BROKER_JUDGE_DISPATCH_URL` to Dispatch's origin and `BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE` to the pod token projected for `BROKER_EXCHANGE_K8S_AUDIENCE`. List this account in `BROKER_EXCHANGE_READ_ACCOUNTS` with both service and session `dispatch-judge`. The broker trades the projection at its own token endpoint and sends Dispatch only the issued token and a proof of the key it holds. The broker reads `GET /api/v2/issues/{key}`, the text of the issue's spec and `GET /api/v2/asks/{id}`, so start it only against a Dispatch that admits the judge to those three reads. Dispatch accepts it only for `GET /api/v1/issues/{key}`, `GET /api/v1/issues/{key}/artifacts/spec/text`, `GET /api/v1/asks/{id}`, `GET /api/v2/issues/{key}` with no query or `exclude=artifacts`, whose answer leaves out `eligible` and `unmet_blockers`, `GET /api/v2/issues/{key}/artifacts?slug=spec&include=text`, which answers it only the document whose slug is `spec`, `GET /api/v2/asks/{id}` with no query, whose `document` is always null, and the [caller-introspection routes](/legion/dispatch/reference/api/#the-scopes-a-route-or-field-value-needs). Any other query on those `/api/v2` reads answers `401 UNAUTHORIZED`. On all of them, the token must be read-only, under project scope `none`, with no named project. Private rows answer as missing. Dispatch logs the caller as `service:dispatch-judge` and the user agent as `envoy-broker-judge/<commit>`. The assignee lookup uses the same client even when no model is configured. |
| Dispatch's project access (optional) | `BROKER_PROJECT_ACCESS_URL` names the Dispatch the broker asks about projects and people, through Dispatch's `GET /api/v2/projects/{key}/membership` and `GET /api/v2/access/person` routes, and `BROKER_PROJECT_ACCESS_TOKEN_FILE` names the broker's own projected ServiceAccount token for Dispatch's audience, read at call time and never at boot. Dispatch serves those routes from the release that reads `DISPATCH_ACCESS_ACCOUNTS`: leave both unset until the broker can reach such a Dispatch, since against an older one, every trade naming a project, and every trade of a machine login's token, is refused `temporarily_unavailable`, every enrollment under a person's machine login or pod login, and every secret request, release and new airlock call of a person's session, is refused `503 MEMBER_KIND_UNCHECKABLE`, and every approval of one decides nothing (the approval page says it could not decide the request). Dispatch must list that account in `DISPATCH_ACCESS_ACCOUNTS`, as its subject, or as `<subject>=<issuer name>` where Dispatch trusts several clusters' issuers: until it does, Dispatch refuses the account on both routes, `401 UNAUTHORIZED` while Dispatch's `DISPATCH_PROJECT_REPOSITORY_READERS` or `DISPATCH_ACCESS_ACCOUNTS` lists any entry and `403 ACCESS_ACCOUNT_REQUIRED` while neither does, and the broker reads the two alike: every trade that asks it is refused `server_error`, saying Dispatch refused the broker's account, an enrollment under a person's machine login or pod login is refused `503 MEMBER_KIND_UNCHECKABLE` saying the same, a person's session enrollment under a sign-in is refused `503 PROJECTS_UNCHECKED` whether it names projects or not (where an outage enrolls one naming none, unless Dispatch last answered that the person is a restricted member), and every other question below is answered as Dispatch being unreachable; the trade and the enrollments are refused the same way while the broker cannot read the token file. While Dispatch answers a member kind the broker does not know, a trade naming no project is refused, so is a person's session enrollment under a sign-in naming none, and every enrollment under that person's machine login or pod login and every secret request and release of their sessions is refused `503 MEMBER_KIND_UNCHECKABLE`; a sign-in's enrollment naming projects asks only whether its person may see each. The two are set together or not at all. The same two settings build the hold of refused people: the broker asks Dispatch's person route whether Dispatch holds the person a credential names, and refuses a held person `403 MEMBERSHIP_HELD` on its session and machine-credential routes, its airlock and its approval page, and `membership_held` at its token endpoint, while it still serves a held person's refresh grant, lease renewal and the calls that only end access. It keeps each answer, so while Dispatch cannot be asked a person it last answered held stays held and everyone else is served, with one WARN line a minute per person and `broker_hold_unchecked_total{last_answer}`; a broker that cannot tell is `503 HOLD_UNCHECKABLE`, or `server_error` at its token endpoint. A Dispatch that answers no `held` field is handled as an older Dispatch: the broker serves each person on their last answer, logs one WARN line a minute for the deployment and counts none; a kept held answer stays held, a kept not-held answer is served, and a person of whom no answer is kept is served unless the deadline rule below requires one. `BROKER_HOLD_REQUIRES_DEADLINE` is `true` on the broker of a deployment whose Dispatch runs behind Identity-Aware Proxy (`DISPATCH_IDENTITY=iap`), and unset or `false` everywhere else. With it `true`, the hold serves Dispatch's answer that a person is not held only until the deadline Dispatch put on it (`not_held_until`), refuses an answer naming no deadline as one it cannot tell, refuses a person of whom it keeps no answer while Dispatch cannot be asked, and says in each refusal of a held person that the Workspace Directory, not a sign-in, ends the hold. The broker refuses to start with it `true` and `BROKER_PROJECT_ACCESS_URL` unset, since that broker holds nobody, and with a value strconv.ParseBool does not accept (`BROKER_HOLD_REQUIRES_DEADLINE must be true or false`); it accepts `1` and `t` as true and `0` and `f` as false. The broker asks: at the token exchange, whether a person may see a project a token names and what kind of member a person is; at every enrollment under a person's machine login or pod login, every secret request, every approval and every release of a person's session, and every airlock connection of its grants, what kind of member that person is; at a person's session enrollment, whether its person may see each project its `--projects` list names, and, for a session under a sign-in naming none, what kind of member its person is (a service's pod and a machine's own session ask nothing; a person's pod whose account `BROKER_POD_OPERATORS` no longer maps to that person, or maps to another, is still asked about as the person it was made for); at each release of a secret carrying a `dispatch-project` tag, and at each airlock connection of a grant holding one, whether that project is private and whether the credential's person may still see it; for a `project-channels` secret asked for by a credential that names a private project, which Slack channels that project's owner named; for the approval page, the pending lists and each decision, whether the signed-in person may see the projects a request touches (its secrets' tags, the projects of the credential that asked and of the one the request hangs off now, and the project of each issue key its reason names: at most 16 projects for a new request, which `400 REQUEST_INVALID` enforces when it is made, and every project, at most 80 in a reason of 400 characters, for a request made before that rule or by a broker with neither setting; the broker keeps at most 4,096 answers, and keeps no new one past that); and, for the model judge, what kind of member the session's person is and whether a request is a private project's, which the judge then leaves to a person: before the model, inside the 5 seconds its policy, project and issue reads share, and again, afresh, when its approval is written. A pending list or a grant list gives its questions at most 3 seconds from the moment it reads its rows, inside the 5 seconds Dispatch waits for it, and leaves out, with a log line naming it, a request or grant whose answers have not come by then; it reads up to 64 of the rows waiting on its reader at once and asks Dispatch at most 16 questions at once, a row waiting on another row's question taking none of them, so one project Dispatch does not answer costs the list only the rows that name it, unless they are the first 64 rows waiting on its reader that it reads: a row waiting on such a project keeps its place until the 3 seconds have run out, so the rows after those 64 start only then, and each is listed only where it asks Dispatch nothing or the broker already holds every answer it needs. While the pending list reads the requests that name someone else as responsible, for at most 2 seconds, those reads take one of the 64 places between them, so for that long 63 rows waiting on its reader are read at once, and a row behind 63 such rows starts when those reads end, inside the 3 seconds. The broker can reuse live project answers for less than 30 seconds. A private secret grant uses membership asked at or after the project status. The broker asks Dispatch for project visibility when an approval requires project facts and for the judge’s final project check. It asks these questions before a database transaction begins. A decision that needs live answers refreshes them if they reach 30 seconds: the questions are asked in turn, a request's projects 16 at a time and each once for a whole list, so when the later ones take long enough for an earlier answer to pass 30 seconds before the decision, the broker asks every question again, and refuses as though Dispatch could not be asked if the answers pass 30 seconds a second time. While Dispatch does not answer, the reads of one person's member kind in flight together share one call, and a read that failed is the answer to that person's next reads for 2 seconds after it came back. What that leaves is one call at a time for each person: a caller in the first 2 seconds of a call waits for it up to its own bound; a later one is answered at once from what the broker kept, as when Dispatch does not answer, so a Dispatch that answers in 2 to 10 seconds is read as down for that person's other reads; and the first caller after the failure's 2 seconds starts the next call. While Dispatch cannot be asked, a person's token request that asks for the word `member` (`envoy_member=true`) is refused `temporarily_unavailable`, unless the broker keeps Dispatch's last answer that the person is a full member. A token naming no project whose request does not ask for the word is minted as before, but for a machine login's: a machine login's trade asks what kind of member the login's approver is, since a restricted member's machine login is held to one project, and it is refused `temporarily_unavailable`, a list naming no project included, unless the broker keeps Dispatch's last answer that the approver is a full member. A person's own sign-in trade that names no project asks what kind of member the person is: for a restricted member, also one that Dispatch last answered so, it answers a good launcher credential with a token that has already ended, or `invalid_request` where the trade asks for a read token or a placeholder; with any other answer, or none, it mints as before. An operator entry's token naming no project whose entry names a person asks that person's member kind afresh, never answered by a failure the broker kept, and each such mint logs a warning naming the account, the session and the person, so such mints stop as soon as Dispatch answers again; where the broker keeps Dispatch's last answer that the person is a full member, it logs instead, at most once a minute per person, that it serves them as one, and where it keeps the answer that the person is a restricted member, the trade is refused `temporarily_unavailable`. Every trade naming a project, an operator entry's included, is refused `temporarily_unavailable`, with one exception: a token exchange whose person the hold above serves is minted where the broker keeps Dispatch's last answer that each project the trade names is public and visible to that person, whatever its age, and keeps Dispatch's last answer that the person is a full member, which serves as a kept full member kind does below. The broker reads both answers from its store at each such trade, so a later answer another copy of the broker kept, that a project is private or hidden or that the person is not a full member, refuses the next trade. A registered-session delegation and an actor binding's renewal take no such exception. Each trade naming a person is held to the hold above as well. The same setting holds a restricted member's agents to no secret at all: an enrollment under a machine login or a pod login whose person Dispatch calls a restricted member is refused `403 RESTRICTED_MEMBER_ENROLLS_NOTHING`, and each secret request, each approval, each release and each call the airlock proxy carries asks again of the session's person, so a session such a person already had, enrolled while the setting was unset, is denied every secret `restricted-member`, an approval of a request it left pending is recorded as the policy's denial `restricted-member`, and its grants end at their next use, the airlock proxy refusing its next call `407 GRANT_NOT_LIVE` though it already holds the grant's values. While Dispatch cannot be asked, a kept full member kind serves at these checks, with one WARN line a minute and `broker_member_kind_unchecked_total{kept="full"}`. A restricted, missing, unreadable or undated kept kind refuses. A check with no serving full kind refuses: while the broker cannot learn from Dispatch whether a person is a restricted member, every enrollment under that person's machine login or pod login, every secret request of their sessions, every release of their grants and every new call the airlock proxy would carry for them is refused `503 MEMBER_KIND_UNCHECKABLE` naming the person and why, and every approval of one is refused (the approval page says it could not decide the request), with nothing written and nothing released; the caller asks again. What is logged depends on the path. The API port (enrollments, secret requests, releases) logs an error naming the person and the failure, and writes no line when the caller hung up first, which it counts as an answer the caller cancelled. The airlock proxy logs an error, or an INFO line when the caller hung up. The approval page writes no error, only its usual decision line, whose outcome says the request was unavailable. The model judge logs a warning that the request waits for its person, and hands it to that person. A person's sign-in on a machine is not held to the member-kind check at enrollment, since the broker checked its domain itself; its session is held to the list rule alone. With neither set the broker asks Dispatch nothing: it refuses every secret carrying a `dispatch-project` tag as `project-unchecked` and serves every other secret as before; a token naming no project and an operator entry's token are minted as before; the word `member` (`envoy_member=true`) goes by the person's address, `full` on `BROKER_SIGNIN_DOMAIN` or a `BROKER_SIGNIN_WORKSPACE_DOMAINS` domain and `limited` on another, and a broker that names no domain gives no word; a person's trade naming a project is refused, and so is a session enrollment naming projects (`503 PROJECTS_UNCHECKED`); every other enrollment and request is decided as before, a restricted member's included; and a new request or machine login whose reason names the issue keys of more than 16 projects is taken as before, since only a broker that asks Dispatch about a reason's projects refuses one (`400 REQUEST_INVALID`). The boot log's `project access check state=on` or `state=off` line says which. Each question above is its own call to that Dispatch, and every one of those calls goes through the same code (`internal/cipher/dispatchread`) with the same account token, so a token Dispatch refuses, or a token file the broker cannot read, is the broker's own credential failing for each of them alike: each question above is then answered as its sentence above says, with an error log line saying the broker's own account token was refused or could not be read. Every one of those calls names the broker in its `User-Agent` as `envoy-broker-project-access/<commit>`, the commit its image was built from. Name the address that answers itself: the broker follows no redirect, and a redirect counts as an answer that it cannot use. |
| Dispatch's project repositories (optional) | `BROKER_PROJECT_REPOSITORIES_URL` names the Dispatch the broker asks which repositories a project's issues resolve to through `GET /api/v2/access/projects/{key}/repositories`. `BROKER_PROJECT_REPOSITORIES_TOKEN_FILE` names the broker's projected ServiceAccount token for Dispatch's audience, read at call time. Set both or neither. Dispatch admits the subjects listed in `DISPATCH_PROJECT_REPOSITORY_READERS`. The edge-listener API uses this read to decide which repository events to relay. With both unset, or when Dispatch cannot answer within two seconds, the edge-listener route answers `503 REPOSITORIES_UNKNOWN`. Name the address that answers itself: the broker follows no redirect, and a redirect counts as an answer that it cannot use. |
| A second set of hub servers (optional) | `BROKER_NATIVE_NATS_URLS` names the hub servers that render `accountLayout: native`, and the broker then answers them beside those of `BROKER_NATS_URLS`, with the same seed files, entries and audiences. Each set answers only servers of its own layout: a server of `BROKER_NATIVE_NATS_URLS` that does not name the step `native`, and one of `BROKER_NATS_URLS` that does, has each client refused `layout_unknown`. On the second set the broker places each program in the account that the layout names for it, refuses `no_account` a program that has none there, and lets in sessions on the mail path `native` alone. `BROKER_NATS_PATHS_LET_IN` says which paths the servers of `BROKER_NATS_URLS` let in: `legacy,native`, the default, or `legacy`. A session whose token was told a path that its servers do not let in is refused `path_not_here`. The broker does not start with a list that leaves out `legacy`, or with `native` offered where no server lets it in. The writer hold is that of the servers of `BROKER_NATS_URLS` alone, and refuses nobody on the second set, so the user `operator-<account word>` always gets in there. An account with a `jsread` entry connects there as `jsread-<account word>`, one for each account that holds stores, since one login sees the streams of one account alone. A fault of one set stops no sign-in on the other, and nothing of the second set holds up a start, `/healthz` or a rollout. The start is refused where `BROKER_NATS_URLS` is unset and where both lists name one address, but the broker cannot see that a second name leads to a server of the other list: it then refuses a part of that server's sign-ins. `packages/envoy/infra/docs/nats-hub.md`, "Two sets of servers", has the order of a rollout and the way back. |

To verify the Dispatch reader, run `envoy-broker judge-dispatch-check --issue KEY --ask UUID` inside a running broker pod.
Use a public issue with a `spec` document and an answered ask on that issue.
The command reports the three HTTP statuses and exits nonzero if any read does not return the expected data.
It does not run the model, open a secret request, or notify anyone.
Leave `BROKER_TEST_GIVE_UP` unset for this normal diagnostic use.
An unset give-up imposes no store declaration or cluster admission, including when the pod sets `KUBERNETES_SERVICE_HOST`; the command opens no store.

For a deployment check, set `BROKER_JUDGE_DISPATCH_CHECK=KEY,UUID` for one rollout.
The broker refuses a malformed issue key or ask UUID, and refuses this configuration if
`BROKER_JUDGE_DISPATCH_URL` and `BROKER_PROJECT_ACCESS_URL` do not name the same URL. Once it starts, the broker runs
the judge's check, then sends `BROKER_PROJECT_ACCESS_TOKEN_FILE` only to the configured
project-access URL for the same three content paths and the project's membership route.
Expect three `200` responses for the judge, three `401 UNAUTHORIZED` responses for the
access account, and `200` for membership. The startup log names the credential used;
Dispatch's access log confirms the judge's authenticated caller. A failed read does not
stop the broker. The check does not print response content. Remove the setting after
collecting the result.

Deploy Dispatch's route restriction before adding the `dispatch-judge` exchange entry.
Before removing the route restriction, wait for any issued judge tokens to expire or revoke them.

## Moving the store to another prefix

A deployment on Google Cloud Secret Manager may move its agent secrets to another prefix, in
another project or in the same one, in rolling updates, with no grant ending and no time without
a pod serving. Each request freezes, for each name, the source the policy served it from: the
secret's resource name, or `mint:<type>:` and that name for a type secret. After the policy's
version changes, and after each read of a stored value, a release compares that frozen source
with the source the broker serves the name from, and ends the grant for good when the two are not
the same secret. During a rolling update that changes `BROKER_SECRETS_PREFIX`, pods of the old
prefix and of the new one serve at once, so with nothing more each pod would end the grants the
other pods froze.

`BROKER_SECRETS_SECOND_PREFIX` names the other prefix of the move. With it set, a frozen source
counts as the policy's when it is the policy's source with `BROKER_SECRETS_PREFIX` replaced by the
second prefix: the same secret id after the prefix and, for a type secret, the same type. Such a
grant is released, handed back to a session that asks for the same names again, and served on an
airlock connection, and the release reads the value from the secret under `BROKER_SECRETS_PREFIX`
alone, the one the broker listed and checked for its key, never from the frozen source. Nothing
else in the broker reads the second prefix: it lists, rereads, serves and freezes under
`BROKER_SECRETS_PREFIX` alone, `GET /v1/settings` names that one alone, and it writes no
`request_secrets` row because of the setting. Every other moved source still ends its grant, with
`GRANT_NOT_LIVE` and the log line `… is now served from another source than this grant's`: another
type, another secret id, or a prefix that is neither of the two.

The broker refuses to start, naming the setting, on a value under `aws-secrets-manager` (an AWS
Secrets Manager source is an ARN whose random suffix a move to another name always changes), on a
value under `gcp-secret-manager` that is no Secret Manager prefix
(`projects/<project number>/secrets/<secret-id prefix>-`), on `BROKER_SECRETS_PREFIX` itself, and
on a prefix that starts with `BROKER_SECRETS_PREFIX` or that `BROKER_SECRETS_PREFIX` starts with.
Empty, its default, the broker counts a frozen source only when it is the one served. Each store
says whether it reads the setting: the memory store, the development store, reads it too, so a
local run or a test can rehearse a move before a deployment makes one.

The move takes four steps:

1. Copy every secret to the new prefix, with its annotations and on the key the new store's
   `BROKER_SECRETS_KMS_KEY_NAME` will name. Then roll the broker to a release that reads the
   setting, with `BROKER_SECRETS_PREFIX` still the old prefix and `BROKER_SECRETS_SECOND_PREFIX`
   the new one. Every frozen source is under the old prefix, so every grant matches exactly.
2. Roll out the swap: `BROKER_SECRETS_PREFIX` the new prefix, with the new store's key, and
   `BROKER_SECRETS_SECOND_PREFIX` the old prefix. Pods of both settings accept sources of both
   forms. Each pod releases the value its own `BROKER_SECRETS_PREFIX` holds, so while both serve,
   write a changed value to both stores.
3. Once no pod of the earlier setting serves, rewrite the frozen source of each `request_secrets`
   row of a live grant or of a pending request: `<old prefix><id>` becomes `<new prefix><id>`, and
   `mint:<type>:<old prefix><id>` becomes `mint:<type>:<new prefix><id>`. A request's signed record
   names each secret by the name the broker serves it under and never by its source, so the
   rewrite leaves every approval chain verifying.
4. Once a read of the database finds no `request_secrets` row of a live grant or of a pending
   request under the old prefix, remove `BROKER_SECRETS_SECOND_PREFIX`.

## Moving callers to another pod-token audience

`BROKER_K8S_OIDC_AUDIENCE` takes one or more audiences, separated by white space (spaces, tabs or
line feeds), for example `example-pod-new example-pod-old`. A token of any listed audience may come
from any issuer `BROKER_K8S_OIDC_ISSUER` names: one list serves every issuer. Each route below
takes it from the issuers that route's entry takes. A value of one audience is read as before.

The broker takes a token of any listed audience, each where it took a token of the one audience
before:

- for a pod's enrolment and its renewals
- for a service's token login of `BROKER_SERVICE_LOGINS`, and for the registration and release
  routes (`POST /v1/oauth/exchange/pod-sessions` and its `/release`) that the service calls with
  its token
- for a caller of `BROKER_API_ACCOUNTS`
- for an edge listener's `GET /v1/project-repositories`
- as the pod token a registration's body carries, beside `BROKER_POD_REGISTRATION_AUDIENCE`

The token exchange (`BROKER_EXCHANGE_K8S_AUDIENCE`), the pane-session routes
(`POST /v1/oauth/exchange/pane-sessions` and its `/release`, which verify their caller's token as
the exchange does), the NATS auth service and the NATS writer hold (`BROKER_NATS_K8S_AUDIENCE`)
take a token of none of the listed audiences. Each of them keeps its one audience.

The broker checks a token against the listed audience the token carries. It checks the token's
issuer, signature, expiry and pod UID as before. So an expired token of a listed audience is
refused as expired. Each route gives it the code it gives an expired token, such as
`403 POD_TOKEN_EXPIRED` at enrolment. A token of an audience the setting does not list is refused
as before, expired or not: `403 POD_IDENTITY_MISMATCH` at enrolment, for example. A token login's
`401 TOKEN_INVALID` for such a token names every listed audience. A token of a listed audience
that the broker cannot check, because the discovery document or the key set of the token's issuer
cannot be read, is refused by none of these routes: each answers it `503 ISSUER_UNAVAILABLE` with
`Retry-After` ([What it depends on](#what-it-depends-on)). The broker reads a token's audience and
expiry from the token itself, so the refusals above stand while the discovery document or the key
set cannot be read.

With `BROKER_K8S_OIDC_ISSUER` set, the broker refuses to start:

- on a value of white space alone, naming `BROKER_K8S_OIDC_AUDIENCE`
- on an audience listed twice, naming the setting and the audience
- on a listed audience that `BROKER_EXCHANGE_K8S_AUDIENCE`, `BROKER_POD_REGISTRATION_AUDIENCE` or
  `BROKER_NATS_K8S_AUDIENCE` names too, naming both settings. A token of that audience would be
  spendable on the routes of both settings. This holds for one listed audience too.
- on a listed audience equal to the URL of an issuer `BROKER_K8S_OIDC_ISSUER` names, a trailing
  `/` on either aside, naming both settings and that issuer's name, and never its URL. The
  Kubernetes API server takes a ServiceAccount token whose audience is its issuer, since its
  `--api-audiences` defaults to its `--service-account-issuer`, so a token of that audience would
  be a Kubernetes API token of its account too. The broker refuses `BROKER_EXCHANGE_K8S_AUDIENCE`,
  `BROKER_NATS_K8S_AUDIENCE` and `BROKER_POD_REGISTRATION_AUDIENCE` equal to an issuer's URL the
  same way.

A deployment lists a second audience only while it moves its callers from one audience to another.
The move takes three steps:

1. Add the new audience beside the old one, and deploy the broker with it. Do not deploy a broker
   release from before the setting took a list while the setting lists two audiences. Such a
   broker reads the whole value as one audience and refuses every token of either.
2. Move the callers: set the new audience on each projected token that a route above takes, and
   deploy the workloads whose pods mount those tokens.
3. Once no pod projects a token of the old audience, remove the old audience from the setting and
   deploy the broker again.

## Rolling back past the project tags

A broker from before the `dispatch-project` and `project-channels` tags reads neither, so it serves
a secret carrying one by owner and tier alone: a private project's secret goes to the sessions of
every project, and the Slack bot token goes out with no channel limit. **No rollback past this
release while any secret carries either tag without its guard, and no rollback past
legion-envoy-v29.23.0 while any secret carries either tag at all.**

The guard is the entry `rollback-guard:project-tags` in the secret's `requesters` tag.
`agent-secrets secret create` and `retag` write it beside either project tag, after the people and
services the `requesters` tag lists, keep it while either tag remains (`--requesters none` then
removes the list and keeps the guard), and take it out with the last of the two. A broker from
legion-envoy-v29.23.0, the first release that reads `requesters`, up to the release before the
project tags reads every `requesters` entry as a person's email or a registered service, and no
service name holds a colon, so it refuses a guarded secret as `requesters-malformed`. A broker
older than legion-envoy-v29.23.0 reads no `requesters` tag, so the guard does not stop it: it serves
a guarded secret by owner and tier as well. This broker takes the entry out before it reads the
list, so the guard changes nothing here, and `secret show` and `secret list --json` print the list
without it, with a `rollback_guard` field saying whether the secret carries it.

The guard covers the tags the CLI writes. A `dispatch-project` or `project-channels` tag written
by a console or an infra-applier without the guard is served by every earlier broker. Before a
rollback, read the store with `agent-secrets` built from this release:

```sh
agent-secrets secret list --json > secrets.json
jq 'length' secrets.json
jq '[.[] | select((.project != null or .project_channels != null) and (.rollback_guard | not))] | length' secrets.json
```

The first count must be more than 0, or the list read nothing. The second must be 0. For each secret
the second count finds, run `agent-secrets secret retag NAME --project <KEY>` (or
`--project-channels slack`) to write the guard, or remove the tag. After the rollback, every guarded
secret is refused, so no session gets one until the broker is rolled forward again.

## Rolling back past the kinds

A broker from before the kinds reads neither a `kinds` list nor the `proxy` and `proxy-narrowed`
tags. It refuses to start on a profiles file in the kinds form, so a rollback also puts the file
back to its proxy-block form. And it serves a secret that is behind the airlock by its `proxy` tag
alone, with no proxy block in that older file, as its value: an agent-tier secret then goes out
with no approval. **No rollback past this release while any secret carries `proxy` or
`proxy-narrowed` without its guard, and no rollback past legion-envoy-v29.23.0 while any secret
carries either at all.**

The guard is the entry `rollback-guard:kinds` in the secret's `requesters` tag
(`policy.KindsRollbackGuard`). `agent-secrets secret create` and `retag` write it beside a
`proxy` or a `proxy-narrowed` tag, after the people and services the `requesters` tag lists and
after a project tags' guard, keep it while either tag remains, and take it out with the last of
the two. A broker from legion-envoy-v29.23.0, the first release that reads `requesters`, up to
the release before the kinds reads every `requesters` entry as a person's email, a registered
service or the project tags' guard, and no service name holds a colon, so it refuses a secret that
carries this guard as `requesters-malformed`. A broker older than legion-envoy-v29.23.0 reads no
`requesters` tag, so the guard does not stop it. This broker takes the entry out before it reads
the list, so the guard changes nothing here, and `secret show` and `secret list --json` print the
list without it, with a `kinds_rollback_guard` field saying whether the secret carries it.

The guard covers the tags the CLI writes. A `proxy` or `proxy-narrowed` tag written by a console
or an infra-applier without the guard is served as its value by every earlier broker. Before a
rollback, read the stored `requesters` tag as the older broker will. On Google Secret Manager,
with the project the broker reads:

```sh
gcloud secrets list --project <project> --filter='name~agent-secrets-' --format='json(name,annotations)' > secrets.json
jq 'length' secrets.json
jq '[.[] | select((.annotations.proxy != null or .annotations["proxy-narrowed"] != null) and ((.annotations.requesters // "") | split(" ") | index("rollback-guard:kinds") | not)) | .name]' secrets.json
```

On AWS Secrets Manager, list the same tags with
`aws secretsmanager list-secrets --filters Key=name,Values=<prefix>` and select each secret whose
`Tags` hold `proxy` or `proxy-narrowed` and whose `requesters` tag holds no `rollback-guard:kinds`.
On either store, `agent-secrets` built from this release gives the same answer from its own read
of the tags:

```sh
agent-secrets secret list --json > secrets.json
jq 'length' secrets.json
jq '[.[] | select((.proxy != "" or .proxy_narrowed != "") and (.kinds_rollback_guard | not)) | .name]' secrets.json
```

In each read, the first count must be more than 0, or the list read nothing. The second list must
be empty. For each secret it names, run `agent-secrets secret retag NAME --proxy <kind>` to write
the guard, or remove the tag. After the rollback, every guarded secret is refused, so no session
gets one until the broker is rolled forward again.

## Network and trust

- Agents, their helpers and launchers, and Dispatch's server reach the broker at
  `BROKER_PUBLIC_URL`. Every signed proof names that URL plus the request's path, so clients'
  `AGENT_SECRETS_URL` must be exactly it, and a proxy in front of the broker must not change the
  path. The broker checks each proof against `BROKER_PUBLIC_URL`, never against the `Host`,
  `X-Forwarded-Proto` or `X-Forwarded-Host` a request arrives with: a proxy may rewrite `Host` or
  terminate TLS without setting `X-Forwarded-Proto`, and a client that sends those headers itself
  changes nothing. That holds for the machine login's token endpoint (`POST /v1/oauth/token`)
  too, whose DPoP proofs name `BROKER_PUBLIC_URL/v1/oauth/token`; at the broker's edge they name
  `BROKER_EDGE_URL/v1/oauth/token` instead ([The edge](#the-edge-device-login-from-outside-the-private-network)).
- The model judge adds two outbound calls. The broker reads one Dispatch issue, that issue's spec
  document and the ask the reason cites at `BROKER_JUDGE_DISPATCH_URL`, with the
  `dispatch-judge` token it trades in process at its own token endpoint, and writes nothing there: no ask, no comment, no status. At the same
  address and with the same token it reads the issue a Legion worker pod's claim names, for its
  assignee alone, when that pod asks for a shared human-tier secret. It calls the model at
  `BROKER_JUDGE_MODEL_URL`, presenting its machine's own Google identity token for
  `BROKER_JUDGE_MODEL_AUDIENCE`. Each call carries the broker's own identity and no session's,
  and neither carries a secret value: what reaches the model is the secret's name and rules, the
  request's reason and the issue, as data to judge. With `BROKER_JUDGE_MODEL_ACCOUNT` set, the
  token it presents to the model is that service account's, and minting it adds two calls: the
  metadata server's token path (`/computeMetadata/v1/instance/service-accounts/default/token`)
  for the access token of the broker's own principal, and `generateIdToken` at
  `iamcredentials.googleapis.com` on 443, which spends that token. That principal holds
  `roles/iam.serviceAccountOpenIdTokenCreator` on the account, and the account's project has the
  IAM Service Account Credentials API turned on. A mint that fails hands the request to its
  person: the broker never falls back to the metadata server's identity token.
- A person approves a secret request in a browser at `BROKER_PUBLIC_URL`, which must therefore be
  an `https` address people's browsers reach: the page's two cookies, `__Host-broker-session` and
  `__Host-broker-signin`, are `Secure` and host-only. A decision is accepted only from a form on
  the broker's own origin (`Origin`, or `Sec-Fetch-Site: same-origin`), bound to that browser's
  sign-in and to the requests its page printed, so a page on another origin, Dispatch's included,
  cannot make one even when both are under one parent domain. The page runs no script and cannot be
  framed.
- A caller listed as `dispatch` holds an approval credential: its ServiceAccount token can approve
  a machine login and revoke grants and machine logins in any person's name, the broker recording
  whichever approver that caller names, so whoever holds that account's token can decide those as
  anyone. It cannot decide a secret request. List Dispatch's own account under that name and
  nothing else, never one an agent's pod runs as. An account listed as `token-reader` reads tokens
  back and decides nothing, which is the whole of what that name carries. One listed as `listener`
  can also store the old mail path for a session that has none, so list the Envoy listeners alone
  under it. Give another service `token-reader` once every auth pod, and every copy that gives out
  tokens, runs a release that knows the name: an older one refuses to start with it.
- On a broker that serves no approve capability, a box sign-in approves only after its person confirms it as Dispatch's human caller.
  No process grants itself `approve`: only the person, as Dispatch's human caller, decides.

  On a broker that serves the approve capability, every person's box sign-in can approve, whatever its `approve` column holds.
  A sign-in whose person confirmed `approve` sends its reviews and answers straight to Dispatch.
  Every other sign-in approves through Cipher's proxy (`grantApprove`), as before.
  A broker serves the capability when its profiles file holds a `dpop` block named `DISPATCH_APPROVE_TOKEN` (`approveCapabilityOf` in `packages/envoy/cmd/cipherd/approve.go`).

  A process that copies a sign-in's file holds that sign-in's `approve` where the person granted it.
  With it, the process reviews documents, answers approval asks, settles decision blocks, and keeps blocks.
  It also revokes the person's credential grants, machine logins, sign-ins and personal tokens.
  On a broker that serves no approve capability, such a process creates or approves no credential, since such a credential would outlive the sign-in's revoke.

  The exception: on a broker that serves the approve capability, `grantApprove`'s approve-only token reaches the machine-login and `dispatch login` decision routes, as before.
  There, such a process can approve a machine login or a `dispatch login` sign-in.

  Under `DISPATCH_IDENTITY=iap`, Identity-Aware Proxy admits a request as the person if the request carries a Google ID token for an OAuth client in its programmatic-access list.
  See [Google: programmatic authentication](https://docs.cloud.google.com/iap/docs/authentication-howto).
  A box keeps the Google refresh token of the OAuth client of `agent-secrets login` (`cipherclient.DeviceFlow`).
  If the list includes that client, a process on the box can act as Dispatch's human caller and decide its own box-approve request.
  A deployment that runs Dispatch under IAP lists no OAuth client whose tokens a box keeps.

  A copy of a machine's file (`AGENT_SECRETS_MACHINE_FILE`) still reaches this broker's
  own operator routes, which take a launcher proof signed with that file's key. It can revoke the
  person's grants (`POST /v1/operator/grants/{id}/revoke`), end their other machine logins
  (`POST /v1/operator/machines/{id}/revoke`), and, where the deployment declares container kinds,
  create or replace any of the person's own containers at a tier its kind offers
  (`PUT /v1/operator/containers/{name}`). It reads no container's value and writes no other
  person's container, and a `google-login` container still serves only tokens of its declared
  scopes and its owner's account. The helper's refusal of `sign-launcher` inside a session does not
  stop a process that reads the file, and every process of the helper's user can read it.
- Behind a reverse proxy, set `BROKER_TRUSTED_PROXY_HEADER` so the machine-login, token-endpoint
  and secret-reread rate limiters see each caller's address rather than the proxy's. The broker
  reads the last entry of the header's last line: a proxy that folds the lines into one, appends
  to the last line or adds a line of its own leaves its entry there, after any line a caller sent,
  so a line a caller adds picks it no bucket. A proxy that appends to the first line and passes a
  later line the caller sent would leave the caller's text last; the setting assumes the proxy is
  not of that kind, and one that sends a single line, folding or overwriting the header, never
  is. The token
  endpoint (`POST /v1/oauth/token`) has its own per-address bucket in each process, a burst of 60
  refilled at two a second, far above a machine's poll every five seconds and refresh about once a
  day; a refused request is `429` `invalid_request` (`RATE_LIMITED: …`) with `Retry-After`.
- The settings route takes no credential, and the reread route needs none. `GET /v1/settings`
  stays open because two of its callers hold no credential of the broker's when they read it: a
  machine's `agent-secrets` reads `google_exchange_audience` there to mint the identity token it
  trades for its first credential, and the secret forms read the store, the prefix and the key
  under a cloud credential alone. It answers the store, the
  namespace prefix and, per store, the agent-secrets key's ARN with its AWS account and region, or
  the Cloud KMS key's name with the project number; and, on either store,
  `google_exchange_audience` (`BROKER_GOOGLE_OIDC_AUDIENCE`, absent unless `BROKER_VM_SERVICES`
  lists a machine), from which `agent-secrets` finds the machine's own identity with no setting;
  and `secret_type_tag: true`, which says the broker reads a secret's type from the `type` tag,
  without which `agent-secrets` writes no typed secret
  ([People who manage secrets](#people-who-manage-secrets)).
  `secret_version_readback: true` says the store can report the exact version returned with a fresh value read.
  The field is absent when the store lacks that capability.
  It names no Kubernetes exchange audience: a pod's trade mints no launcher credential, so no
  machine could register a session under it. When a key's `judge` tag gives the model judge
  seconds of it it also answers `judge_keys`: each such name with its judge seconds and its
  `guidance` tag — the key owner's own words, never a value — and, for a profile made from a
  stored secret of another name, that secret as `source`. It is the live policy's answer, the
  same on a broker that runs no judge, and `agent-secrets secret show` reads it to say who decides a
  request for a secret and what the judge looks for: for a source the broker serves only through
  its profiles, it names the judged profiles made from it. An administrator's secret is listed there when
  its `judge` tag gives it seconds, and its person decides it all the same; `secret show` reads its tag and
  says so. The route answers any caller, so it tells anyone who can reach the broker which secrets
  the judge may take and on what guidance. Guidance is no secret: write nothing in it that a
  caller of the broker may not read.
  `POST /v1/secrets/{name}/reread` makes the broker read one secret from the store, on this pod
  and then on every other. Whether it says what the broker serves depends on the caller, never on
  the name:
  - A call with no `Proof` header is answered `202`
    `{"accepted":true,"reason":"the reread was taken; this broker says what it serves only to a signed session, so upgrade agent-secrets to the broker's release (the write stands)"}`
    at once, the same for a name the store holds as for one it does not, and the reread runs after
    that answer: 45 seconds at most, and 5 more for its notice to the other pods. The notice goes
    out once the metadata merge has run, including when the value read after it is cut; a timeout
    before that merge sends none. So neither the answer nor how long it takes tells a caller which
    names exist, though the store takes one call to say it holds no secret by a name and more to
    describe one it holds. The `reason` is the same for every name; it is there for an
    `agent-secrets` of an earlier release, which reads this answer as a refusal and prints its
    reason. A pod that stops waits for such rereads after its shutdown, out of the shutdown's own
    budget, before it ends its reread listener and closes its database pools, so a reread it
    answered `202` for still reaches the other pods. The reread run after a `202` writes these
    lines:
    - `broker: reread secret failed`, at ERROR, when the store or the writer lock fails it: the
      line that reports that failure to whoever reads the broker's ERROR lines;
    - `broker: reread panicked` and `broker: peer notice panicked`, at ERROR with the panic and
      its stack, when the reread or its notice to the other pods panics, which the broker
      recovers;
    - `broker: reread after its answer was not run because the pod is stopping`, at WARN, for a
      reread answered after the pod began to wait for them, which it neither counts nor runs;
    - `broker: a reread run after its answer was still running when the shutdown's budget ran out`,
      at WARN, from the stop sequence.
  - A call an enrolled session signs is answered once the reread is done: whether the broker now
    serves the secret, as which type (`type`: `github-app`, `github-app-kms`, `github-installations`,
    `google-login`, `azure-login`, `google-service-account`, `google-session`,
    `anthropic-federation`, `tailscale-federation`, `slack-login` or `userdata`,
    absent for a stored secret) and, if not, why (`absent`, or a
    refusal such as `owner-tag-missing` or `not-on-agent-secrets-key`). That is more than a
    request for the secret tells a session, whose `UNKNOWN_SECRET` never separates a secret that
    does not exist from one the broker refuses; it is what anyone allowed to list the namespace
    reads from the secrets' own names and tags (or annotations). A proof the broker does not
    accept is `401` `PROOF_INVALID`, whatever the name.
  - A signed reread with `?confirm_version=true` asks for the full `version` resource of a served typed secret.
    The answering pod checks that a fresh value read agrees with the version its live policy validated.
    It returns the resource to a session allowed automatic access, or whose operator may approve its own request with sign-in enabled.
    Withheld names, and names for which the session meets neither condition, yield the ordinary reread response.
    For a source served only through profiles of other names, at least one profile at the validated version must meet those conditions.
    The broker logs failed confirmation reads at `WARN`, except a read that ends because the caller ended its request, and leaves the version out of the response.
    The field is omitted when the policy, the store or the read does not permit confirmation.
    The reread answer carries no secret value.
  A name no secret can carry is `400` `SECRET_NAME_INVALID` to every caller, a check of its shape
  alone. Neither route releases a value.
  Rereads are limited twice, by limits each pod derives rather than by settings
  (`RereadOverallFor` and `RereadLimitFor` in
  `packages/envoy/internal/cipher/api/limits.go`): the broker as a whole takes one reread every
  `N² × 250 ms` on the default store, burst 10, however many addresses the rereads come from —
  each one takes the policy's writer lock while it reads the secret, so that lock, not the
  caller, is what this limit bounds — and each source address gets a burst of 30, refilled one
  every twice that. `N` is how many broker pods the pod serving the call counted at its last
  beat, never fewer than two, so a two-pod fleet allows one reread a second and an address one
  every 2 seconds, a three-pod fleet one every 2.25 seconds and an address one every 4.5, and a
  four-pod fleet one every 4 seconds and an address one every 8. On Google Secret Manager,
  where a reread spends two reads of the project's shared metadata quota, the same arithmetic
  runs over a budget four times smaller: one reread every `N² × 1 second` broker-wide, burst
  10, and an address's own one every twice that — 4 and 8 seconds at two pods, 16 and 32 at
  four. A reread counts against either limit
  only when both let it run, so one address flooding past its own limit leaves the broker-wide
  one to everyone else. Past either, the broker answers `429 RATE_LIMITED` with a `Retry-After`
  header naming the limit that refused, at the rate that limit runs at now: at two pods, 1
  second for the broker-wide limit, 4 seconds for Secret Manager's, and for an address's own
  twice whichever of those this process mounted — 2 seconds on the default store, 8 under
  Secret Manager.
  Each of these buckets is one process's, and the broker-wide pair is derived from what the
  whole fleet spends of the secret store, which is not the same as what it spends in HTTP
  rereads: one reread the broker accepts costs the store **one read per pod**, because the pod
  that served it rereads the secret and then tells every other pod to reread it too. So the
  fleet reads the store `replicas × this rate × replicas` times a second, and each bucket is
  the fleet's whole budget divided by the replica count **squared**. At two pods: `2 pods × 1
  reread/s × 2 store reads = 4 store reads a second`, which is what one pod alone was allowed,
  and on Secret Manager `2 pods × 0.25 reread/s × 2 store reads × 2 metadata reads = 2 a
  second`, the same 120 metadata reads a minute as before. Read those as the arithmetic rather
  than as the number two: a third replica divides the fleet's budget by nine, not by four, and
  the pod does that division itself.
  Their **burst** is not divided at all: it stays at the budget's ten. A burst is a depth and
  what it has to admit is one person's write burst, a hard floor that the replica count does not
  change, while what it guards — each pod's own transient, its own burst plus every peer's — is a
  soft cost, latency rather than quota, spent once and re-bounded immediately by the rate.
  Dividing it by the replica count put the depth at 3 for a three-pod fleet, under the floor of
  four that `agent-secrets`' own end-to-end test measures, so ten now carries six tokens of
  headroom at any fleet size. The **per-address** bucket is
  derived from the bucket this process mounts rather than chosen: it refills at half that
  bucket's rate, so it always takes at least two addresses to hold the fleet's budget at zero,
  on either store and without tightening a deployment for a bucket it does not mount. That
  ordering matters because the route takes no credential and a refusal costs a caller nothing,
  so a caller that merely keeps succeeding at the shared refill rate would otherwise starve the
  fan-out for everyone. Each pod re-derives all three whenever the number of pods it counts
  changes, and logs the rate it moved to (`broker reread rate`,
  [Health and logs](#health-and-logs)).
  A reread one pod's notification drives on another spends nothing from either bucket, since the
  pod that served the original call already paid for it — which is what makes the figures above
  the whole of the fleet's store traffic rather than a floor under it
  ([Running more than one pod](#running-more-than-one-pod)). Every other limiter is per process
  and unchanged, so a fleet of N pods allows N times each: this per-address reread bucket, the
  two machine-login buckets, the token endpoint's, and each enrollment's budget of rereads for
  names it was not served.
  `agent-secrets secret` sends one reread after each write it makes, from the person's own
  address, so writing more than ten secrets at once meets the broker-wide burst.
  When a limit refuses it, the write stands in the secret store and the CLI exits 1 saying
  so ([manage a secret](/legion/broker/guides/manage-a-secret/#what-the-broker-answers-after-a-write));
  only the narrowing of who may read that secret waits for the next token.
- Agents never see the broker's database or the secret store; whoever can write the database can
  forge a record, so its access control is part of the broker's. Whoever can tag (or annotate) a
  secret under the namespace decides who gets it, so that write access is part of the broker's too.

## The airlock's TLS port

An Agent Substrate actor reaches the airlock's proxy through its egress gateway, which passes the
broker only as TLS with a matching server name. For it, the broker binds a second proxy port that
takes proxy requests inside TLS (TLS 1.2 or later, HTTP/1.1 only), beside the cleartext port that
`BROKER_AIRLOCK_PROXY_URL` names, which stays as it is.

| Setting | What it is |
| --- | --- |
| `BROKER_AIRLOCK_TLS_LISTEN_ADDR` | The TLS port's `host:port`. It may not share a port with the edge ([The edge](#the-edge-device-login-from-outside-the-private-network)). |
| `BROKER_AIRLOCK_TLS_CERT_FILE` | The PEM certificate chain the port presents, for the name the actors' clients dial and verify. |
| `BROKER_AIRLOCK_TLS_KEY_FILE` | The PEM private key of that certificate. |

The three are set together or not at all, and only on a broker whose profiles file gives the
airlock a proxy port; otherwise the boot is refused. A certificate or key that cannot be read
refuses the boot too. The broker reads the pair once, at start, so it serves a renewed certificate
only after a restart: renew it, then roll the pods, before the old one ends.

The port serves the same grants as the cleartext port but carries only bound hosts, and only as
tunnels: a `CONNECT` to a host no grant of the enrollment binds, and every plain-HTTP request, is
refused 403 (`HOST_NOT_BOUND`, or `MINTED_GRANT_HOST_ONLY` for a minted capability's request to any host
and port other than the ones its grant binds), before anything is dialled. So the actor's egress policy
stays its only allowlist, and a client that proxies through this port reaches through it only
grant-bound hosts over HTTPS ([Concepts](/legion/broker/concepts/)). An actor names the port to
`agent-secrets` in `CIPHER_AIRLOCK_TLS_URL`: `https://`, the name the certificate carries, and the
port. A command released behind the airlock then proxies through it directly. curl verifies its
certificate by the airlock's roots alone, the ones the release carries. git verifies it by those and
by libcurl's built-in CA directory (the machine's roots, `/etc/ssl/certs` on Debian), since git has
no proxy CA directory setting; a Go program by those, its own trusted roots and its CA directories
(`/etc/ssl/certs`, or `SSL_CERT_DIR`), since Go has one root set for the proxy and the origin. So
sign the certificate with the airlock's authority. A client that cannot use a TLS proxy, such as
Python's `urllib` or GNU Wget, cannot use the port.

## The edge: device login from outside the private network

A person outside the deployment's private network, with no way onto it, logs a machine in through
the broker's edge: a fourth port of the same process, which a public load balancer reaches and
nothing else does. It serves three routes; every other path answers `404`, and any method but
`POST` on the two login paths answers `405`:

- `POST /v1/oauth/device_authorization`, the start of a machine login;
- `POST /v1/oauth/token`, the machine's poll, its refreshes and the trade of its access token;
- `GET /healthz`, the load balancer's health check, which answers as the API's does and fails
  from the signal that stops the broker, through the drain.

Each is served by the handler the API's port serves it with. The person decides the login where
every machine login is decided, on the routes Dispatch relays to on `BROKER_PUBLIC_URL`, and the
launcher credential the approval mints works as any other.

| Setting | What it is |
| --- | --- |
| `BROKER_EDGE_LISTEN_ADDR` | The edge's `host:port`, such as `0.0.0.0:13383`, with its port written as a number. That number may not be the port of `BROKER_LISTEN_ADDR`, `BROKER_METRICS_LISTEN_ADDR`, `BROKER_AIRLOCK_LISTEN_ADDR` or `BROKER_AIRLOCK_TLS_LISTEN_ADDR`, each read as the bind reads it, so `013382` is `13382`: the boot is refused naming both settings. Unset, the broker has no edge and binds nothing for one. |
| `BROKER_EDGE_URL` | The broker's address as the edge's callers reach it, an absolute URL with no path, whose origin is not `BROKER_PUBLIC_URL`'s. The two are compared as a DPoP proof's `htu` is, the scheme and the host in any case and the scheme's default port the same as none, so `https://secrets.example:443` is refused beside `https://secrets.example`. A login made at the edge signs its request object for this audience, and every DPoP proof sent there names this URL and the path, so a proof or request object made for one port is refused at the other. |
| `BROKER_EDGE_MACHINE_LOGIN_URL` | The page the person types the code into, which a device authorization at the edge answers as its `verification_uri` in place of `BROKER_MACHINE_LOGIN_URL`: a page the person can reach from outside. |
| `BROKER_SIGNIN_WORKSPACE_DOMAINS` | Optional: the other domains the Workspace owns beside `BROKER_SIGNIN_DOMAIN`, separated by commas. The broker reads it without an edge too: where Dispatch names no member kind for a person, an address on one of these domains, or on `BROKER_SIGNIN_DOMAIN`, makes the word `member` of their token `full`. So each copy of the broker that gives out tokens needs the same `BROKER_PROJECT_ACCESS_URL` and the same domains. |

The first three are set together or not at all. The edge also needs `BROKER_MACHINE_LOGIN_URL`,
since the device grant is what it serves, and `BROKER_SIGNIN_DOMAIN`, so `BROKER_SIGNIN=off`
refuses it. Unless the store is a development store, which makes this a local run, a `BROKER_EDGE_URL` or
`BROKER_EDGE_MACHINE_LOGIN_URL` that is not `https` refuses the start, naming the setting: both
are on the path of a person on the internet, and over plain http anyone on that path could rewrite
the device authorization or serve a page of their own where the person types the user code.

What the edge does that the API's port does not:

- **The caller's address is the second-to-last entry of the one `X-Forwarded-For` line.**
  Google's external Application Load Balancer writes the header as `[<what the client
  sent>,]<client address>,<load balancer address>`, so the last entry is the balancer's own, the
  same for every caller, and anything before the second-to-last is the caller's own text. A login
  request that carries the header as more than one line is refused `400 invalid_request`
  `REQUEST_INVALID`: Google documents the header as one line and not which of several lines it
  appends to, and a balancer that appended to the first line would leave the client's own line
  last. So is one whose line holds fewer than two entries, or whose entry is no IP address: it did
  not come through the balancer as it writes the header. `GET /healthz` reads no address: the
  balancer's own probe calls it. `BROKER_TRUSTED_PROXY_HEADER` is not read at the edge.
- **The operator puts one proxy in front of the edge: Google's load balancer, and nothing between
  it and the broker.** The rule above takes the second-to-last entry because that balancer is the
  one hop that appends to the header. A second proxy that appends its own entry, such as a
  sidecar or an ingress behind the balancer, would make the second-to-last entry the balancer's
  for every caller and put the whole internet in one bucket. The broker cannot see that at boot,
  so the deployment must not add one.
- **Only Google's load balancer may reach the edge's port.** The broker does not check the address
  of the peer that connects to the edge: it reads `X-Forwarded-For` from whatever reaches that
  port, and holds no list of trusted proxies. A caller that reached the port without the balancer
  could write the header itself and pick its own buckets, and would pass no Cloud Armor rule. So
  the deployment's ingress firewall must allow the edge's port from Google's front-end proxy
  ranges alone, the ranges a global external Application Load Balancer connects from
  ([Google's load balancer firewall rules](https://docs.cloud.google.com/load-balancing/docs/firewall-rules)):
  `35.191.0.0/16` and `130.211.0.0/22` for IPv4, and `2600:2d00:1:1::/64` for IPv6. The
  balancer's health checks come from `35.191.0.0/16` for IPv4, inside the first range, and from
  `2600:2d00:1:b029::/64` for IPv6, which the rule must allow too when the backends are IPv6.
- **Its rate-limit buckets are its own.** The edge spends the address, login and token buckets of
  [Network and trust](#network-and-trust) at the same limits, in buckets the API's port never
  reads, and its per-login keys open with `edge:`. A flood at the edge spends nothing a caller of
  the API's port is held to, and naming a person there cannot lock that person's machine logins
  out on the private network. Three of its buckets differ from the API's port:
  - A person's bucket is that person's at the caller's address
    (`edge:person:<length of login>:<login>:<address>`, the length first because a login and an
    IPv6 address can both hold `:`), and only a login the broker opened spends it, so anyone on the
    internet naming a person can spend their own address's bucket for that person and never the
    one the person uses.
  - An IPv6 caller is keyed on the `/64` that holds its address, since one host or one site holds
    a whole `/64`.
  - Every login the edge opens spends one token of one more bucket that all callers share: a
    burst of 30 and one every two seconds, per pod. A request the device login would refuse
    (another client's id, an object that does not verify, a service's login, a missing
    `login_hint`, a `dpop_jkt` that is not the object's key) spends nothing of it; one that passes
    those checks and opens no login, a replay among them, spends one. It caps
    the pending edge logins a pod holds, about 480 at the 15-minute pending time, three rows each,
    however many addresses send them. Its cost:
    a caller who sends valid device authorizations from about 15 addresses, each within its own
    address bucket, holds it empty on every pod, and every outside person's new device login at
    the edge is refused `429` until the flood stops; the burst refills in a minute after that.
    Refresh, device-code polls and trades at the edge, and the broker's own address, do not spend
    it. It is a constant of the release, with no setting. Per-address rules at the load balancer
    (Cloud Armor), once the deployment's edge security policy applies them, refuse one address's
    flood before it reaches a pod; the deployment must apply them, since the broker cannot.
- **Its health check pings Postgres at most once a second.** `GET /healthz` at the edge answers
  from one ping for a second, so a caller on the internet who asks at any rate costs the database
  at most one ping a second per pod. The ping runs on a context of its own for at most two
  seconds, so a caller who leaves neither cancels it, which would close the pool's connection,
  nor keeps its result from the next check. A check that asks while a ping runs waits for it and
  leaves when its own request ends. Each failing ping, one that hangs past its two seconds
  included, writes one `broker: ping Postgres failed` line at ERROR, naming `port=edge`, and no
  caller writes one, so the edge logs a failing database at most once a second per pod. A
  draining pod still fails it at once.
- **A person of the Workspace cannot be named there.** A device authorization whose `login_hint`
  is an address on `BROKER_SIGNIN_DOMAIN` or a `BROKER_SIGNIN_WORKSPACE_DOMAINS` domain, or on a
  subdomain of one, in any case, with a trailing dot or written in characters IDNA maps onto one,
  or a login that is no address at all, is refused `400 invalid_request` `EDGE_WORKSPACE_LOGIN`
  before it spends any bucket or writes any row. The edge reads the `login_hint` as the verifier
  of the request object reads it. A person of the Workspace logs machines in on
  `BROKER_PUBLIC_URL`. The answer to a login the edge takes is the same whether or not the broker
  knows the person it names.
- **A person of the Workspace cannot use a machine login there either.** A machine login of a
  person of the Workspace is opened on `BROKER_PUBLIC_URL`, and the edge serves none of its
  tokens, so a machine-login file copied off a developer's machine is no use from the internet:
  at the edge its refresh and the poll of its device code are refused `400 invalid_grant`
  `EDGE_WORKSPACE_LOGIN`, before the refresh moves the credential's expiry, and the trade of its
  access token is refused `400 invalid_request` `EDGE_WORKSPACE_LOGIN`. The login refreshes and
  trades on `BROKER_PUBLIC_URL` as before.
- **The token route takes three grants.** The device code, a refresh token, and the RFC 8693
  trade of one of the broker's own access tokens (`subject_token_type`
  `urn:ietf:params:oauth:token-type:access_token`) with no actor token. Every other grant, a pod's,
  a workflow run's and a Google trade among them, is `400 unsupported_grant_type`
  `EDGE_GRANT_REFUSED`, before any bucket is spent. The trade takes only a device login's own
  access token. A token another trade minted, a Google machine's, a person sign-in's and a
  session's among them, is the exchange client's own, which the exchange never trades again (`400
  invalid_grant`), and the edge refuses any other token but a device login's `400 invalid_request`
  `EDGE_GRANT_REFUSED`.
- **Both login routes take a form and nothing else.** A body of any type but
  `application/x-www-form-urlencoded`, `multipart/form-data` included, is refused `400
  invalid_request` `REQUEST_INVALID` before it is read.
- **The method is the edge's to hold.** The load balancer's route to the edge can match a path
  and not a method, so the edge answers `405` with `Allow: POST` to any other method on
  `/v1/oauth/device_authorization` and `/v1/oauth/token`.
- **Every request writes an access-log line.** No proxy of the deployment's own stands between
  the edge and its load balancer to keep an access log, so the broker writes one
  `broker: edge request` line at INFO for each request the edge answers, the health check, a `404`
  or `405` of its router and a refusal before any bucket among them
  ([Health and logs](#health-and-logs)). It names the method, the path without its query string,
  the protocol, the status, the `User-Agent` and `X-Forwarded-For`, and never the query string,
  the `Referer`, the body, the `Authorization` header, the DPoP proof or a cookie.
- **It keeps an idle connection open for 620 seconds.** Google's external Application Load
  Balancer keeps its own connection to a backend idle for 600 seconds, a fixed value, and asks
  that a backend's keepalive be longer
  ([Backend HTTP keepalive timeout](https://docs.cloud.google.com/load-balancing/docs/https/request-distribution#timeout-keepalive-backends)).
  It sends no `POST` again, so a connection the edge closed first would answer a login `502`. The
  API's port keeps its two minutes.

A machine login the edge opened is signed for `BROKER_EDGE_URL`, and the broker reads its record
back on `BROKER_PUBLIC_URL`'s routes. Every reader of a stored record (the pending lists, the
lookup, the decision and the launcher credential's chain) takes a machine login signed for either
address, and a session's request signed for `BROKER_PUBLIC_URL` alone, since the edge never opens
one. Each compares origins as a DPoP proof's `htu` is compared, so a record signed for
`https://secrets.example:443` is read back by a broker whose setting is `https://secrets.example`.

The load balancer's health check reads `GET /healthz` on the edge's port; route nothing else of
the broker through it, and admit to the port only the balancer's own source ranges.

## People who manage secrets

The broker writes no secret. A person or an agent creates, changes and deletes agent secrets with
`agent-secrets secret` ([manage a secret](/legion/broker/guides/manage-a-secret/)), which calls
the store itself under the credential of the first source its environment gives it - AWS, the
AWS SDK's own order: access keys in the environment, then `AWS_WEB_IDENTITY_TOKEN_FILE`, then
the profile `AWS_PROFILE` or `AWS_DEFAULT_PROFILE` names, then the rest of the SDK's default
chain; GCP, an access token in `CLOUDSDK_AUTH_ACCESS_TOKEN`, else the credentials file
`GOOGLE_APPLICATION_CREDENTIALS` names, else the gcloud configuration or login
`CLOUDSDK_ACTIVE_CONFIG_NAME` or `CLOUDSDK_CORE_ACCOUNT` names, else the well-known credentials
file, else the active gcloud account, else the metadata server; 1Password, a service account's
token in `OP_SERVICE_ACCOUNT_TOKEN` through the 1Password SDK, else the person's own `op`, which
signs in as op does (`OP_ACCOUNT` chooses among its accounts); a source present but broken stops
the command, and every form names the source it used - so that the store's own permissions decide
who may change which secret, and with the tags (AWS), annotations (GCP) or cipher fields
(1Password), who gets it. The CLI asks the broker only for its settings
(`GET /v1/settings`) and, after each write, for a reread. Before anything else it refuses, on AWS,
a sign-in in another account than the agent-secrets key's (GCP needs no equivalent: every GCP call
already names the project explicitly, so the API itself refuses one in another project). It
refuses no credential for the kind of identity it is, a person's or a machine's: the cloud's IAM
is the boundary, so grant the namespace's write permissions to no machine identity that should
not write the agent secrets. Whoever holds a credential needs each form's permissions on the
namespace's secrets, and the tables below say what each request carries that a policy's
conditions can match.

The CLI writes a type, and stores a value in a secret that holds one, only through a broker whose
`GET /v1/settings` answers `secret_type_tag: true`, which every broker from the first release that
reads the `type` tag answers. Against an earlier broker, which reads no `type` tag and, from
legion-envoy-v16.0.0 on, would serve a secret that carries `type` alone as a stored secret,
`secret create --type`, `secret set` on a type secret and a `secret retag` that leaves the secret
a type each exit 1 before they read a value or write anything, naming the release the CLI is
from; a write that leaves no type goes ahead. After the write, `create`, `set` and `retag` each
read the secret's type tag back from the store, under the sign-in they wrote with, and exit 1
when it is not the type they wrote, when it is gone, or when the read back fails, naming the
secret and both types; they ask the broker to reread the secret in every case, even one whose
reread the broker refused. The CLI signs that reread only with a broker identity the process
already holds: a key directory holding its key and enrollment, a person's sign-in, a helper that
answers, or the machine's cached session. It waits on no launcher still enrolling and on no
machine registration in progress, and trades no machine identity. A person's sign-in is the one
that registers again. When its lease has lapsed because no renewer ran or the renewer stopped,
the broker answers its proof `401` "not live". The CLI registers the sign-in's session again
once, under the same box key — one trade of that person's sign-in, with the machine's identity as
its actor, and one enrollment — and sends the reread again, signed, at a second token of both
reread limits. Signed, the reread is answered with the type the broker serves, and a form exits 1
when it names another type than the secret holds, saying the retag that asks the broker to read
it again. Where the proof itself fails — no identity, an identity that cannot sign, a sign-in that
cannot register again, or a broker that does not accept the proof or cannot check it (`503
DATABASE_UNAVAILABLE`) — the CLI sends the reread again with no proof, which the broker answers
`202` and says no more of. The form then prints one line saying the broker's view was not checked
and why, and exits on the type tag alone: 0 when the store holds the type. That exit 0 says only
that the store holds the tag, not that the broker serves the secret as that type, so store no App
key or login in the secret until a retag run where the CLI has a broker identity exits 0 with
`broker: serving NAME from … (type …)`. A signed reread that ran and failed (`500`, `503
REQUEST_ENDED`), a spent reread limit (`429`) and a name no secret can carry (`400`) are not sent
again: the form exits 1 saying the broker could not be asked to reread, and the broker serves the
write from its next reload.

The CLI and the broker ship in one legion-envoy release, so move the broker's pin to that release
before people use its CLI. An `agent-secrets` from an earlier release still writes `kind`, which
this broker reads where `type` is absent, but it reads the reread's old `kind` field, which this
broker does not answer: every `secret retag` it makes that leaves a kind exits 1 saying the broker
still sees the old tags and to store no value until a retag exits 0, whatever the broker serves;
and its `--kind none` removes only `kind` and the guard and exits 0, so a secret that also carries
`type` keeps minting as that type. An `agent-secrets` from before the release whose broker
answers a reread with no proof `202` sends every reread with no proof and reads that answer as a
refusal: its `create`, `set`, `retag` and `restore` print
`broker: refusing NAME from … (reason=the reread was taken; … upgrade agent-secrets to the broker's release (the write stands))`
and exit 1, and its `delete` prints the same line and exits 0. Every one of those writes stands.
Use the CLI of the broker's own release.

Five types are not a person's to write. A `google-service-account`, `anthropic-federation` or
`userdata` secret the deployment binds to an account (`BROKER_SERVICE_ACCOUNT_SECRETS`) releases a
token that acts as that account, as the Anthropic service account its value names, or as the bound
account limited to the asking person's prefix of the bucket its value names, respectively.
The secret's tags and value control who can get a token and, for `google-service-account`, what
scopes it carries. A
`github-app-kms` secret the deployment binds to a Cloud KMS key version (`BROKER_KMS_APP_SECRETS`)
releases installation tokens of that App, and its own tags (`owner`, `requesters`,
`github-owners`) say who may ask for them and on which accounts, so whoever may write those tags
decides who can get the App's tokens. A `google-session` secret the deployment binds to a Cloud KMS
key version (`BROKER_GOOGLE_SESSION_SECRETS`) releases assertions signed with that key: its own tags
(`owner`, `requesters`) say who may ask for one, and its value says which issuer, audience and
accounts they name. The `tailscale-federation` secret the deployment binds to a
client id (`BROKER_TAILSCALE_FEDERATION_SECRET`) releases access tokens of that Tailscale federated
identity, and its own tags say who may ask for them. A
deployment that binds names adds one
term for each bound name to the grant it gives its
people, rather than withholding the grant: on GCP a
`!resource.name.startsWith("projects/<number>/secrets/<bound name>")` term for each, so the
people's write stops at the namespace's bound names; on AWS a `Deny` on those secrets' ARNs for
`CreateSecret`, `PutSecretValue`, `TagResource` and `UntagResource`. Name those secrets in the
term, since the setting names them, rather than testing the `type` tag.

The binding names a secret by its name alone, so a bound name with no secret behind it is open to
whoever may create a secret in the namespace: they create it under that name, own it, list
themselves, store the bound account, key version or client id as its value, and the broker mints that
account's, that App's or that identity's token, or signs assertions with that key version, for them. So keep every bound name held by the administrator's own
secret, which is what the term
above leaves to the administrator. Create the secret before
its binding is written, and remove the binding before the secret is deleted, since a deleted
secret's name is free again once its recovery window ends. The `tailscale-federation` binding is
written before its secret exists and removed after it, so for that name the term above comes before
the binding and goes after it.

A `google-service-account`, `anthropic-federation`, `userdata` or `google-session` secret under a name the deployment binds to nothing mints nothing, so
a person who creates one of their own under such a name, with any account or key version in its
value, is answered `MINT_FAILED` rather than a token. The `requesters` tag bounds who may *ask* for a
secret; the binding is what bounds which account it mints for, or which key version signs.

### AWS Secrets Manager

| Form | Permissions | What a condition can match |
| --- | --- | --- |
| every form | `sts:GetCallerIdentity`, which needs no permission; a sign-in with a profile's `role_arn` needs `sts:AssumeRole` on that role, and one with a web identity token file the role's trust of it (`sts:AssumeRoleWithWebIdentity`) | |
| `list` | `secretsmanager:ListSecrets` (on `*`: it takes no resource) | |
| `show` | `secretsmanager:DescribeSecret` | The secret's own tags (`aws:ResourceTag/owner`, `aws:ResourceTag/tier`) |
| `create` | `secretsmanager:CreateSecret` and `secretsmanager:TagResource`, since it tags the secret as it creates it; `kms:GenerateDataKey` and `kms:Decrypt` on the agent-secrets key | The new secret's name under the namespace (its ARN, and `secretsmanager:Name`); the request tags: `aws:RequestTag/owner` (a person's email, from `--owner me` or `--owner <email>`, or `shared`) and `aws:RequestTag/tier` always; `aws:RequestTag/type` and `aws:RequestTag/mint-service-account` (the rollback guard, `type-secret`, written beside every type) with `--type`; `aws:RequestTag/github-owners` (GitHub logins separated by spaces) with `--type github-app`, which needs it; `aws:RequestTag/requesters` (emails and service names separated by spaces) with `--requesters`, and with `--project` or `--project-channels`, which write the project tags' rollback guard `rollback-guard:project-tags` after the list ([Rolling back past the project tags](#rolling-back-past-the-project-tags)); `aws:RequestTag/scopes` (OAuth scope names separated by spaces) with `--scopes`; `aws:RequestTag/admin` (`true`) with `--admin`; `aws:RequestTag/dispatch-project` (one Dispatch project key) with `--project`; `aws:RequestTag/project-channels` (`slack`) with `--project-channels`; `aws:RequestTag/max-grant` with `--max-grant`; and `aws:RequestTag/default-grant` with `--default-grant` (`aws:TagKeys` is the tags sent, so a policy that limits it must allow `owner`, `tier`, `type`, `mint-service-account`, `github-owners`, `requesters`, `scopes`, `admin`, `dispatch-project`, `project-channels`, `max-grant` and `default-grant`, the whole set a create carries, to which a retag's untag adds `kind` (`retag` below); unproved: no check runs this policy); the key, named by its ARN (`secretsmanager:KmsKeyArn`); the `TagResource` check made on the new secret sees the requested tags as its own (`aws:ResourceTag/owner`, `aws:ResourceTag/tier`), so a policy that reserves a shared secret's tags for administrators still needs a statement that admits a shared create (request and resource owner both `shared`, the same tier). A secret created with `--owner shared` and `--tier agent` is served to every agent session without approval, so only a person whose access allows a shared create can create one. |
| `set` | `secretsmanager:DescribeSecret`, since a set reads the secret's tags for the type it checks the value as before it writes, and a refused read names that permission; `secretsmanager:PutSecretValue`; `kms:GenerateDataKey` on the agent-secrets key, and `kms:Decrypt` where the value is one a version already holds, which Secrets Manager decrypts to compare | The secret's own tags (`aws:ResourceTag/owner`) |
| `retag` | `secretsmanager:DescribeSecret`, and `secretsmanager:TagResource`, or `secretsmanager:UntagResource` for `--type none`, `--github-owners none`, `--requesters none`, `--scopes none`, `--admin none`, `--project none`, `--project-channels none`, `--max-grant none` or `--default-grant none`. Three kinds of removal send a tag request too, because of the project tags' rollback guard ([Rolling back past the project tags](#rolling-back-past-the-project-tags)): `--requesters none` on a secret that keeps a `dispatch-project` or `project-channels` tag sends a tag request alone, writing `requesters` as the guard alone; a `--project none` or `--project-channels none` that removes the last of those two tags from a secret whose `requesters` tag holds a list beside the guard sends its untag request and then a tag request writing that list without the guard; and any other removal on a secret that keeps a project tag whose `requesters` tag lacks the guard (a tag a console wrote) sends its untag request and then a tag request writing `requesters` with the guard. A retag that changes the secret's type also reads the secret's value to check it as that type's minter reads it, before it writes: `secretsmanager:GetSecretValue` on the secret and `kms:Decrypt` on the agent-secrets key. The check needs that read and the retag does not: where Secrets Manager refuses the read with `AccessDeniedException`, the retag writes its tags and prints one line on standard error that says the value was not checked, and the broker then reads the value itself and refuses the secret `value-malformed` when its minter could not mint from it. Any other failure of the read refuses the retag, which then writes nothing. A retag never prints the value | A retag reads the secret's tags, sends one request (two for the removals the first column names that then write the guard), then reads them back. A tag request carries owner and tier, the unchanged one re-sent as the secret holds it, plus `type` and `mint-service-account` (the rollback guard) when the command sets a type, `github-owners` when it names owners, `requesters` when it names who may ask or when it leaves the secret with a project tag whose rollback guard the `requesters` tag lacks, `scopes` when it names scopes, `admin` when it marks the secret an administrator's, `dispatch-project` when it names a project, `project-channels` when it sets that tag, `max-grant` when it sets one, and `default-grant` when it sets that; those twelve keys — `owner`, `tier`, `type`, `mint-service-account`, `github-owners`, `requesters`, `scopes`, `admin`, `dispatch-project`, `project-channels`, `max-grant` and `default-grant` — are the whole set a tag request carries. An untag request's `aws:TagKeys` is the tags `none` removes, whether or not the secret holds them: `--type none` removes `type`, the old classifier `kind` and `mint-service-account` together, and `--github-owners none`, `--requesters none`, `--scopes none`, `--admin none`, `--project none`, `--project-channels none`, `--max-grant none` and `--default-grant none` each remove the tag they name, and a removal of the last project tag also removes `requesters` where it held the rollback guard alone; a retag that removes a tag changes nothing else, so a refused call leaves the secret as it was. So a policy that limits `aws:TagKeys` with `ForAllValues:StringEquals` lists exactly those twelve keys and `kind` (unproved: no check runs this policy), and one written for a release before the `type` tag, which lists `kind` in place of `type`, refuses every `--type` create and retag until it adds `type`. A retag that would leave a `github-app` secret without `github-owners`, or an `admin` or `google-service-account` secret without a `max-grant` of an hour or less, is refused before any write. When the read-back finds another writer's change left a `github-app` secret without `github-owners`, the retag writes nothing more: it names the tags it read, the tags it found and the retag that sets the secret right, and exits 1, so the other writer's change stands. The secret's own tags let a policy allow a person to tag their own secret (`aws:ResourceTag/owner` their email) to themselves or `shared`, and reserve a shared secret's tags for administrators |
| `delete` | `secretsmanager:DeleteSecret` | The secret's own tags; `secretsmanager:RecoveryWindowInDays` is 30, and `secretsmanager:ForceDeleteWithoutRecovery` is never set |
| `restore` | `secretsmanager:RestoreSecret` | The secret's own tags |

Secrets Manager makes the KMS calls itself, on the caller's behalf, so the agent-secrets key's
policy can allow them only through Secrets Manager (`kms:ViaService` of
`secretsmanager.<region>.amazonaws.com`, with `kms:CallerAccount`). The email in
`aws:RequestTag/owner` is lowercase: `--owner me` writes the Identity Center session name in
lowercase, and `--owner <email>` lowercases the email it names, so a condition that compares it
with a principal tag holding the caller's email matches only where that tag is lowercase too.
No form prints a value. One form reads one: a `retag` that changes the type calls
`GetSecretValue` to check the value and then drops it (the row
above). `delete` and `restore` are permissions of their own: an access that grants a person every
other form on their own secret but not these refuses those two with `AccessDeniedException`.

### GCP Secret Manager

| Form | Permissions |
| --- | --- |
| `list` | `secretmanager.secrets.list` on the project and `secretmanager.versions.get` on each secret (to tell whether its `versions/latest` is `ENABLED`) |
| `show` | `secretmanager.secrets.get` and `secretmanager.versions.list`, `secretmanager.versions.get` (for its versions and whether `versions/latest` is `ENABLED`) |
| `create` | `secretmanager.secrets.create` and `secretmanager.versions.add`. Automatic replication encrypts with the CMEK key through Secret Manager's own service agent, not the person's identity: that service agent (`service-<project number>@gcp-sa-secretmanager.iam.gserviceaccount.com`) needs `roles/cloudkms.cryptoKeyEncrypterDecrypter` on the key, granted once at setup, not per person. The create labels the secret `agent-secrets-create` with a random value of its own, which stays on the secret, so a create needs no `secretmanager.secrets.update`; the broker reads only whether a secret carries that label, never its value. Before it asks for the value, the create asks IAM, through `TestIamPermissions` on the new secret, which needs no permission of its own, whether the sign-in holds `secretmanager.versions.add`, and deletes the empty secret and stops where it does not. A create also uses, without needing them to store a value: `secretmanager.secrets.get`, to read the secret back before any delete, or after a create whose answer was lost, touching it only where that label holds its value; and `secretmanager.versions.list` and `secretmanager.secrets.delete`, to delete again the empty secret a create that stores no value made. Without them a create that succeeds is unchanged, and one that fails leaves the empty secret and names the `gcloud secrets delete` command that clears it |
| `set` | `secretmanager.secrets.get`, since a set reads the secret's annotations for the type it checks the value as before it writes, and a refused read names that permission, and `secretmanager.versions.add` |
| `retag` | `secretmanager.secrets.get` and `secretmanager.secrets.update`: owner and tier annotations in one call, plus `type` and `mint-service-account` (the rollback guard) when the command sets a type, `github-owners` when it names owners, `requesters` when it names who may ask or when it leaves the secret with a project tag whose rollback guard the `requesters` annotation lacks ([Rolling back past the project tags](#rolling-back-past-the-project-tags)), `scopes` when it names scopes, `admin` when it marks the secret an administrator's, `dispatch-project` when it names a project, `project-channels` when it sets that annotation, `max-grant` when it sets one, and `default-grant` when it sets that; or, for `none`, the annotations it removes (`--type none` removes `type`, the old classifier `kind` and `mint-service-account` together, and a removal of the last project tag removes `requesters` too where it held the rollback guard alone), and nothing else. `--requesters none` on a secret that keeps a project tag writes `requesters` as the guard alone, and a removal of the last project tag from a secret whose `requesters` holds a list beside the guard is followed by a second update writing that list without it. A retag that changes the secret's type also reads the value of `versions/latest` to check it as that type's minter reads it, before it writes: `secretmanager.versions.access` on the secret. The check needs that read and the retag does not, and people who add versions and change annotations often hold no accessor role: where Secret Manager refuses the read with `PermissionDenied`, the retag writes its annotations and prints one line on standard error that says the value was not checked, and the broker then reads the value itself and refuses the secret `value-malformed` when its minter could not mint from it. Any other failure of the read refuses the retag, which then writes nothing. A retag never prints the value |
| `delete` | `secretmanager.secrets.update` (sets `expire_time` to 30 days out) |
| `restore` | `secretmanager.secrets.update` (clears `expire_time`) |

Unlike AWS's tags, a GCP IAM condition cannot test an annotation's value, so GCP has no per-secret
counterpart to AWS's "a person may tag only their own secret" conditions above, and nothing stops
a write from reaching another person's secret: whoever is granted `secretmanager.secrets.update`
on the namespace can retag any secret under it to any owner, tier or type, shared secrets included,
and whoever is granted `secretmanager.versions.add` can replace any secret's value under it. A
deployment may grant its people every write under the namespace (`secrets.create`, `.get`,
`.update`, `.delete`, `versions.add`, `.get`, `.list`) with one condition,
`resource.name.startsWith("projects/<number>/secrets/<prefix>")`, and no project-wide list and no
`versions.access`. Whoever holds it can then retag any secret under the namespace to any owner
and tier, and the broker serves by those tags, so the owner tag records whose secret it is, and
the grant reaches every secret under the namespace. A deployment that wants fewer writers grants
it to fewer people. The AWS counterpart is a policy of `secretsmanager:CreateSecret`,
`TagResource`, `UntagResource`, `PutSecretValue`, `DescribeSecret`, `DeleteSecret` and
`RestoreSecret` on `arn:aws:secretsmanager:<region>:<account>:secret:<prefix>*`, with
`kms:GenerateDataKey` and `kms:Decrypt` through Secrets Manager on the agent-secrets key, and no
name or owner condition, so both backends behave alike (unproved: no check runs this policy).

### 1Password

Every form reads the vault the broker's settings name (`onepassword_vault`), under a service
account's token in `OP_SERVICE_ACCOUNT_TOKEN`, or else under whatever `op` is signed in as (`op
whoami`). A service account's permissions on the vault are `read_items` and `write_items`; a
person's are the vault's permissions in the 1Password app.

| Form | What it does on the vault | Service account | Person |
| --- | --- | --- | --- |
| `list`, `show` | Lists the vault and reads in full the active items under the prefix; an item is read with its value, and no form prints one. A deleted secret, an archived item, is known from the vault's list alone, since the 1Password SDK refuses a read of an archived item, the store reads none: it prints with no tags, no value, no created time and no versions, and its DELETED time is its last change before the archive, since 1Password records no time of the archive | `read_items` | View Items, View and Copy Passwords |
| `create` | Refuses a title an active or an archived item holds, before it reads the value; then makes an API Credential item with the value as its credential and the tags as its `cipher` section, beside a `create` field holding a random token of the create's own, which is no tag. A create whose answer was lost reads the title again and finishes with the item its token marks, so it makes no second one | `write_items` | Create Items |
| `set` | Writes the item's credential field | `write_items` | Edit Items |
| `retag` | Refuses, writing nothing, when the item changed since its tags were read; writes the `cipher` section's fields, keeping every other field of the item; then reads the tags back | `write_items` | Edit Items |
| `delete` | Moves the item to the vault's Archive, which keeps it with no end date | `write_items` | Archive Items |
| `restore` | Refuses: neither the 1Password SDK nor `op` has a call that restores an archived item, so restore it from the 1Password app's Archive | — | — |

As on GCP, a vault permission reaches every item of the vault: whoever may edit the vault's items
may retag any secret in it to any owner or tier, and the broker serves by those tags. Give the agent
secrets a vault of their own, and grant writes to it to the people who manage them alone.

## Ordering a profiles change

A profiles file carries a top-level `generation`, an integer literal from 0 through
9223372036854775807, PostgreSQL's bigint maximum. A file that writes none is generation 0, the
legacy baseline, so the file a deployment runs today keeps its meaning unchanged. One generation
names one file and one policy configuration: a changed file, a changed configuration, and earlier
content restored all take a greater generation, and a generation never moves back. `null`, a
negative number, a string, a fraction, an exponent and a number past the maximum are refused naming
the field.

The pull-request gate runs `profiles check` with both files and both configurations:

```sh
envoy-broker policy-config descriptor --settings-json new-settings.json >new-descriptor.json  # the image to deploy
envoy-broker policy-config descriptor --settings-json old-settings.json >old-descriptor.json  # the image that runs
envoy-broker profiles check profiles.json --against old-profiles.json \
  --config new-descriptor.json --against-config old-descriptor.json --secrets-json secrets.json
```

`envoy-broker policy-config settings` prints the settings the image's policy parse reads, one a
line: the secret store, its prefixes and key (on 1Password, the vault, `BROKER_ONEPASSWORD_VAULT`),
the memory store's file (`BROKER_MEMORY_SECRETS_FILE`), the services, the service-account
bindings, minting sources (`BROKER_SERVICE_ACCOUNT_MINT_SOURCES`), logins and enrollers, the
azure-login secret (`BROKER_AZURE_LOGIN_SECRET`), the project
check's URL, the sign-in, uppercase-names and GitHub-field switches and lists, and
`BROKER_VM_SERVICES`. The 1Password token file and daily request count are no policy settings: the
broker reads them at boot, after the parse, and the list does not name them. A settings file is
one JSON object naming each listed setting, with its value as a string and `""` for a setting the
deployment leaves unset. It holds the deployment's private configuration, so the deployment
repository builds it for each run, for that image's own list, and commits it nowhere public; it
holds no credential, since the list names none. The
descriptor command reads that file alone, never its environment, and refuses with exit 2, naming
the key and never its value, a key outside the list, a listed setting the file leaves out and a
value that is not a string; a value the broker's parser refuses, a required setting given `""`
among them, exits 1. It prints one line: `descriptor_version`, `digest`, `inputs`, the policy
configuration with each default resolved, and `defaulted`, the settings given `""` that took the
image's defaults. The inputs are names, prefixes and switches: the memory store's file path and
which account proves a service are not among them. Since a default is resolved before the digest,
a new default in an image changes the digest of an unchanged settings file and needs a greater
generation, as an edited setting does. The digest also covers `descriptor_version`, so an image
that raises it changes every deployment's digest, whatever its settings. Descriptor version 3,
which adds `service_account_mint_sources`, is such a change: deploy the first image of version 3
at a greater profile generation, and any rollback to an image of version 2 or 1 at a greater
generation again. At an equal generation a pod of the other version fails its start with the
configuration conflict, and the pods already serving keep serving, so the roll stalls.

`profiles check` recomputes each descriptor's digest and exits 1 for one that does not match. It
reads every descriptor version up to its own and refuses a newer one, so run it with the image
whose descriptor version is the higher of the two: the new image on a roll forward, the running
image on a rollback. It reports the generation (`profiles check: generation <old> → <new>`), the
configuration's digest, the descriptor version where it changed, and each input that changed, old →
new, an input that one version does not hold written as `absent`. At an equal generation a file whose
bytes differ, or a configuration that changed, exits 1 naming it; a lower generation exits 1
whatever changed; a greater generation passes with the changes listed. Without `--config` and
`--against-config` it writes that the configuration was not compared, and at an equal generation,
where it cannot know, it writes an `UNKNOWN` line and exits 3, never 0, so a gate that must know
fails on it. One of the two flags without the other, or both without `--against`, exits 2.

A broker that has no `policy-config descriptor` command exports no descriptor: for the first
rollout of a broker that has it, compute the old descriptor with the new image on the old settings
file.

### The committed policy head

`envoy-broker policy-head` reads the head the brokers committed and its revision in one read-only
transaction and prints the head's identity on one RFC 8785 line, the object each
`broker: policy revision` line holds as its `identity` field: `identity_version` 1, `revision`,
`snapshot_digest`, `profile_generation`, `profile_file_digest`, `configuration_digest`,
`descriptor_version`, and `validated_revision` and `validated_at`, the shared full-validation
observation, an RFC 3339 UTC time, both null when no observation matches the head. `revision`,
`profile_generation` and `validated_revision` are base-10 strings, so the whole bigint range stays
exact. It reads no setting but `BROKER_DATABASE_URL` and signs in as `revoke-dispatch-signins` does
([Running a subcommand](#running-a-subcommand)), so it needs no new grant.

```sh
envoy-broker policy-head >head.json
envoy-broker policy-head --against head.json
```

`--against <identity file>` compares the content members `snapshot_digest`, `profile_generation`,
`profile_file_digest`, `configuration_digest` and `descriptor_version`, and exits 0 when they are
equal and 1 naming each one that differs; exit 1 means only that. `revision` and the validation
pair are local to a database and to time, so it prints them beside the result and does not compare
them: a database holding the same snapshot under another revision number passes. Before it reads
the database it holds the file to exactly the nine members with their types, and a missing, extra
or mistyped member, an `identity_version` newer than the image's own, or a file that is not JSON
exits 2 naming the fault; so does a `BROKER_DATABASE_URL` the broker refuses. A database error, or a
database with no head, exits 3, saying which, in words that name the URL only as `redact.URL`
prints it. For exits 0 and 1 it prints one RFC 8785 line holding `comparison` (`full`), `result`
(`equal` or `differs`), `differs` (the sorted names of the content members that differ, empty when
equal), `reference` (the identity from the file, byte for byte) and `head` (the database's
identity); exits 2 and 3 print an error and no such line. A consumer decides by the exit status,
or by `result` and `differs`, and defines no digest or canonicalizer of its own. Run it, as
`policy-config`, from the released image the broker ships, never from a build of a branch.

### The revision fence

Each pod serves the policy of the revision it last adopted, and every person, judge and automatic
decision, the sweep's denial on a broker with `BROKER_SIGNIN=off`
([A broker that signs nobody in](#a-broker-that-signs-nobody-in)), every reuse of a live grant and
every release (`Values`, `ValuesNarrowed` and the airlock's) runs only under the committed head.
Its transaction reads the policy head for share before it decides or writes, compares its
revision, profile generation, file digest and configuration digest with the set the operation
captured when it started, and holds that lock through its writes, so a revision commit waits for
it and it never decides under a policy the head
has moved past. A grant end that the
policy calls for, such as a judge tag that no longer admits the judge's approval, commits under the
same lock or not at all. The approval-chain check and the Dispatch reads run before that
transaction, as they always did, and hold no lock across a network call; Dispatch's project
answers are checked again for their own age at their use, and an answer older than its bound
refuses the operation as an unreachable Dispatch does.
The model judge's own checks (who may request the names, whether the judge may decide them, and
for how long) are made again under the fenced set, from that set and the group memberships the
process holds, with no network call under the lock. A judge approval commits only when they pass.
A judge denial commits when they deny the request by that set's policy, with that set's reason, or
when they pass and the denial is the model's verdict, which the scope digest binds; a denial that
only the run's own checks made, under a set the head has moved past, writes nothing, and the
request waits for its person. A revision that changes none of these outcomes refuses nothing. A
judge refusal of its own checks fences first, so a pod behind the head takes its catch-up load
before it hands the request on.

A pod that finds the head moved runs the operation again under the new set: with no load where the
operation is neither an approval nor a release and the pod already serves the head's revision, as
it does once a peer's reread has reached it, and otherwise after it loads the policy once. An
operation that an activation overtakes on a pod that holds the new policy ready starts again under
that policy, with one load of its own there, so an activation refuses none. A pod
still behind after that load, or whose profile generation or configuration cannot reach
the head, refuses and commits nothing. It answers `503 POLICY_STALE` to `POST /v1/requests`, a
grant's values, `POST /v1/secrets/{name}/reread`, on the approval page (which names the records it
decided and the ones it did not) and at the airlock's proxy, and `500 INTERNAL` on every other route
of the API. The sweep's denial takes no load and answers no caller: a pod
behind the head, or one that cannot reach it, denies nothing at that sweep, logs
`broker sweeper: denied no pending request, since this pod is behind the committed policy head; they are left to the pods at the head`
at INFO, and leaves the requests pending for the pods at the head. A proxy call served from a value
the proxy already holds is no release and is held to no revision, but the proxy holds each call to
the head's profile generation, profile file and configuration: it reads the head before it decides
the call, and again once the connection the call leaves on is open, and decides the call again under
the new policy where an activation has committed between the two. A call whose second read came before
the activation goes on as it was decided. The proxy adds no resend of its own. Where a first copy of a
call may have reached its service, a second one goes out only where Go's HTTP transport repeats the
call anyway, and only with the same credential. Otherwise nothing more is sent, and the answer says
`Cipher-Proxy-Forwarded: unknown`: it is `502` for the copy that failed, the refusal of the new policy or
of an ended grant where that ended the call first, or `503` where the committed policy could not be read.
An enrollment, a machine login and a GitHub App operation are held to the committed head.
Each App operation is held to that head's revision.
Pane registration checks the registrar under the committed policy and holds the head through the write.
A NATS daemon whose login grant is scoped to exchange projects receives projects from the committed generation.
A pod that cannot reach that generation refuses the scoped login.
Each request's creation, decision (the sweep's denial among them), `grant.used` row and
`broker: released a grant` line carries `policy_revision`, the revision it ran under; a reuse keeps
the revision of the grant's own decision.

Approvals, by a person or the judge, and the three releases also need a current shared full
validation of the head. When this pod holds the head's revision and the head's last full
validation began 600 seconds ago or more, they refuse with `503 POLICY_STALE` at once, with no
load. A pod that has switched since that validation began takes a load in place of the refusal: an
activation carries the time its candidate was loaded, which can be close to the bound, and a switch
to one two minutes old or older starts a full load at once. A pod behind the head takes its one
catch-up load first, as above, and that full load
validates the head anew where the store did not hold its List, so its operation usually goes
through; a catch-up whose List the 1Password store answered from its last result, during a budget
hold, validates nothing. When no full load validated the head's revision, as after a reread
committed a new one, they take the one catch-up load, which validates it where the store did not
hold its List, and refuse only if the head is still unvalidated or moved again after that load. A
request's creation, a reuse and a denial take no part in that bound and keep every other check.

A profile generation above the head's activates only in one explicit transaction, which a serving
pod runs for the activation request the deployment mounts (`BROKER_POLICY_ACTIVATION_FILE`); no
start, refresh or reread raises the generation, and only a database that holds no head takes its
first generation from a start's complete full load. The request names the candidate by its
generation, profile-file digest and configuration digest, and every address that must hold it,
envoy-broker's and cipherd's. The activation commits only when those are exactly the addresses the
database records, every pod registered at them holds that very candidate, a draining one included,
one of them at each address serves, all of them hold one snapshot of it, and the candidate's full
validation began under 600 seconds ago; otherwise it commits nothing, and the active generation does
not move. The database refuses a head of a higher generation without a receipt, so a pod of an
earlier release that starts at one fails its start and raises nothing. An activation leaves a receipt,
which `envoy-broker policy-activation --request <request id>` prints: what the request named, the
revision, and each process it counted, with its pod, its address, and the digests of its snapshot and of
its access settings.

`policy_addresses` records the scheme and host of each `BROKER_PUBLIC_URL` a pod has served at, until
`envoy-broker policy-addresses --retire <address>` takes it off: retire an address whose Deployment
is gone for good, or every later activation is refused for it. It refuses an address with a pod still
registered there, a silent one included. A pod records its
row in `policy_replicas`, with the policy it serves and the candidate
it holds, each by its generation, both digests and its snapshot, as the last step before it serves,
after everything of its start that can fail (its binds, the NATS auth service's keys and connection, its
proxy's intermediate), and answers the Envoy hub only after it; it beats the row every five seconds,
and the row is live for fifteen seconds after
its last beat. A row that is not live refuses an activation, since its age does not prove that its
process cannot still answer, and neither age nor a command takes it off. A row leaves when its
process stops cleanly, once every handler of it has returned, or when the process is proved to have
exited. A pod whose row is gone while it runs, as after a restore of the database, finds that out at its
next beat. It then takes no request, no proxied call and answers no hub until it has registered again
with the checks of a start. It exits if one refuses it, or if the database does not answer for five
seconds, and leaves the row that a try may have written to the next process of its pod. It logs
`broker: this process's policy_replicas row is gone while it runs; it takes no request until it has registered again`.

**Proof that a process has exited.** Mount an `emptyDir` in the broker's container, in no other
container of the pod, and set `BROKER_PROCESS_LOCK_DIR` to its path. Each process locks a file of its
own there until the kernel ends it. When a container crashes and restarts, the new process finds the
old one's lock free, takes its row off once it has been silent for fifteen seconds, and logs
`broker: a process of this pod left its policy_replicas row and has exited; the row is taken off`.
Where the lock is held, missing or replaced, the row stays, and it logs
`broker: a process of this pod left its policy_replicas row, and nothing proves that it has exited;
the row blocks an activation`. Nothing else may write or delete in that directory. A broker that
cannot use it does not start.

These rows cannot be proved, and each blocks every later activation while the broker serves the
active policy: a pod lost with its node, evicted, or killed before its clean stop ended, because no
process of that pod comes back; and a process that ran without the setting. So give the pod its whole
stop budget (below), and set the directory in the same roll as this release.

**Which processes have ended.** A row leaves with its process, so the database also records each end, in
the transaction that takes the row off, whoever does. `envoy-broker policy-addresses --json` lists them:

- `ended` names each ended process with its address, its pod, when it registered and ended, and `proved`:
  whether its own clean stop or its free lock proved that it answers nothing any more. The stop of an
  earlier release and a delete by hand prove nothing.
- `covered` is the time, on the database's clock, in which `ended` misses no end. Its `from` is when
  migration 0093 ran, and moves up as proved ends older than 48 hours leave the list. An end that is not
  proved stays. `from` is empty where a trigger that writes the record is off, or on a standby.
- An empty `pod` or `registered_at` means a process of an earlier release, or one from before 0093.

Two things it cannot show. A process of an earlier release can answer with no row, before it writes one
or after it lost it: only the removal of its pod by its own node shows that it has gone. And a restore, or
a failover that loses commits, takes ends with it.

**The first roll of this release.** Migration 0093 does not run while a recorded process is silent,
because a process of an earlier release holds no lock. The new pod then fails its start, naming the
process, and the running pods go on unchanged. Do not retry past that: find out whether the process
has exited. An earlier release also deletes a silent row an hour after its last beat, so a table with
no silent row does not prove that every old process has exited. Account for each old container
before the roll.

A pod serves the active generation and holds the candidate beside it, a second complete policy that it
publishes nowhere and decides nothing by. A candidate on the same secret store is prepared from what
the pod has listed for the active policy, at its start and at each later validation of the head, and
costs no listing; one on another store is listed at the start, and again only while an activation
request waits for it or two pods hold different listings of it. When the
head moves to the candidate, each pod switches to it with no restart and no refusal. An activation
notifies every pod in its own transaction, and a pod that misses the notification switches at its
next beat or its next decision, whichever is first. Where the head is already a later revision of
that generation, the pod takes the sources that changed from the head's own record and asks the secret
store nothing for them, so it switches while the store is down too, and a person can still end a grant,
a login or an enrollment there. A changed secret whose value it has to check holds that first operation
for at most two seconds. Only where the record does not give the head's own digest does the pod describe
those sources in the store. A pod whose candidate cannot be read or loaded serves the active generation, offers no
candidate, and keeps the activation waiting. So a rollout stages no pod
and makes none answer `POLICY_STALE`: a pod that does not hold the candidate keeps the activation
from committing, and every pod goes on deciding under the head. A pod that cannot hold the committed
head all the same, as when the load that would take it there fails, refuses each decision
([The revision fence](#the-revision-fence)), and its `GET /healthz` answers `503 POLICY_STALE` once a pod
of that head at its own address has answered its own `GET /healthz` 200 and is not draining;
readiness then hands that address's traffic to the pods that can serve. A Deployment rolled alone
activates nothing until the other's pods hold the candidate too.
An activation also waits while two pods of one address, a draining one included, were started with
different access settings: those that say which account, service or workflow may do what, who is in a
group, who decides for a person, whose tokens the broker takes and what it may reach for a caller, such
as `BROKER_SERVICES`, `BROKER_API_ACCOUNTS`, `BROKER_PERSON_ROSTER_GROUPS`, `BROKER_JUDGE_MODEL` and
`BROKER_SIGNIN_DOMAIN`. No digest of the policy covers them, and a pod keeps what it was started with.
So after a roll that takes an entry away, activate once every pod of the roll before has stopped;
`--prepared-for` names two pods that differ. The pods of two addresses are not compared: make such a
roll on each Deployment that has the entry.

**Between the activation and the apply after it.** The Deployment still gives its pods the activated
policy as the candidate. A pod that starts then must have the access settings that the activation
recorded for its address, whatever secrets have changed since. A pod of an earlier roll, which a
rollback of the Deployment brings back, has others, so it does not start and names the generation and
the address. So change no access setting in that time: the new pods would not start, and the running
ones would go on as they are. An address that was not in the request takes no pod until then either.
The next apply makes the policy the Deployment's own (`BROKER_PROFILES_FILE`, with no candidate), and
from there access settings change without a new generation. Two limits stay. The last roll before the
activation has the settings that were recorded, so a rollback to it brings back an entry that a later
apply took away. And a pod whose row is gone is found at its next beat, up to five seconds later while
the database answers.

`envoy-broker policy-addresses` prints each address with every pod registered there, the silent ones
included, `--json` the same as one object, `--prepared-for <request file>` whether they hold the request's candidate and which do not, and
`--served <request file>` whether every one of them serves it after the activation. This needs every
serving pod on a release that records its row: roll such a release with the
profiles file and the configuration unchanged before a change that takes a greater generation, since
a pod of an earlier release records nothing. Roll the fence out in two steps: first the build that carries it,
with the profiles file unchanged at generation 0, on every pod; only once no older image runs, a
profiles file at generation 1. A new pod checks its generation and its first complete load against
the head before it serves, and an equal generation with other bytes fails its start; recover by
deploying the corrected content, or the earlier content, at a greater generation. No pod ever
lowers the head.

When a broker answers `503 POLICY_STALE` to a grant request or release, `agent-secrets` and
Dispatch retry that operation. Dispatch's Go GitHub client also retries a replayable HTTPS
request if the airlock proxy says it did not forward the request. The clients log each retry
and increase the delay between attempts with random variation. They wait at least as long as
`Retry-After` asks.

The retry budget is `5m` per operation. Set `CIPHER_POLICY_STALE_RETRY_BUDGET` in the client
process's environment to a Go duration from `3m` to `1h`. An unset or invalid value uses `5m`.
`0` turns the retry off, for a probe that must see each such refusal: the operation then fails on
the first one, and `agent-secrets request` and `agent-secrets NAME -- <command>` exit 79.
A shorter caller deadline still applies. This budget is separate from `agent-secrets --wait`,
which is the wait for approval. A tool that `agent-secrets` launches owns its own HTTP requests,
and so does the `git` that Dispatch's merge bot runs to fetch and push through the airlock proxy.
Neither is retried: each can still receive `503 POLICY_STALE` when the airlock proxy has not
cached the grant's value.

## Changing the proxy's hosts

Every intermediate Cipher's proxy signs with carries name constraints, marked critical, of two
parts ([the proxy's chain](/legion/broker/concepts/#the-proxys-chain)): its permitted DNS names are
exactly the names of the hosts the profiles file binds, and it excludes every IPv4 and every IPv6
address (`0.0.0.0/0` and `::/0`) and permits no IP range. The exclusion is there because a name
constraint applies only to names of its own kind (RFC 5280, section 4.2.1.10): permitted DNS
names alone constrain no IP address, so the intermediate's key would sign a trusted leaf for any
address. URI and email names are left unconstrained, since no TLS client takes either as the
server's identity.

What the constraints bound depends on the client, measured on an intermediate of this shape with
leaves signed by its own key:

- Go's `crypto/tls` never takes a subject's common name as the server's name, so it refuses every
  leaf that names a host only there. GnuTLS (which git uses) refused every such leaf too.
- Clients built on OpenSSL (`openssl verify`, curl, Python's `ssl`, Node) read the subject's
  common name when the leaf has no DNS alternative name. They accept a name outside the allowed
  ones when that common name is one label, such as `localhost`, or a wildcard over two or more
  labels, such as `*.evil.example` for `a.evil.example`. They refuse a plain name, such as
  `evil.example`, and a wildcard over one label, such as `*.example`. So for them the key reaches
  names of one label, and names of three or more labels through a wildcard, but no name of two
  labels.
- Bun refuses a leaf with no subject alternative name under a constrained issuer. Once the leaf
  also carries a URI, email or registered-ID alternative name, Bun accepts any name through its
  common name.

So against OpenSSL-based clients and Bun, a leaked pod key is bounded by the intermediate's life,
at most 7 days and 5 minutes, and not by its names.

The pool and its issuance policy hold to five settings, each of which a pod checks in every answer
or relies on:

- **One certificate authority in the pool.** A pod's request names no authority, so the service
  picks one of the pool's, and the pod refuses any answer under another root than its first
  answer's, since every release it made names that root. With two authorities enabled, pods pin
  different roots, and a command whose release came from one pod fails at another. To rotate, put
  the new root into `BROKER_PROXY_RELEASE_ROOTS_FILE` and roll the pods first, then add the new
  authority, disable the old one, and roll the pods again.
- **`critical: true` on the policy's name constraints.** The service's `critical` field is a plain
  boolean, so a policy that leaves it out issues constraints that are not critical, and every pod
  refuses them (`its name constraints are not marked critical`).
- **`serverAuth` as the policy's one extended key usage.** The pod refuses an intermediate whose
  extended key usage is anything else (`its extended key usage is […], not serverAuth alone`).
- **`backdateDuration: 300s`.** An intermediate the service issues starts at the second of its
  issue unless the policy backdates it, and a command whose clock runs behind would find it not
  yet valid. The pod covers a minute of that itself, signing with its previous intermediate until
  a minute after the new one's start, but a backdated intermediate never needs it. The service
  keeps the requested lifetime, so a backdated intermediate still lasts 7 days, within the bound.
- **`maximumLifetime: 604800s`, 7 days, the life a pod asks for.** A pod renews when less than 2
  days remain, so a pool that answers 7 days is asked once every 5 days for each pod. A pool whose
  policy answers 2 days or less leaves less than 2 days the moment an answer arrives, so the pod
  asks again 5 minutes after each take: about 288 certificates a day for each pod, about $144 a
  day at $0.50 a certificate. Only the `proxy intermediate` line, once for each answer, and the
  `proxy intermediate renewal` line after it, whose `at` is 5 minutes after the take, show it. An
  answer shorter than about 10 minutes, the 5-minute floor plus the 300-second backdate, ends
  before that floor, so the pod holds an ended intermediate and is not ready
  (`503 NO_INTERMEDIATE`) from the answer's end until the request at the floor brings the next.

A pod refuses an intermediate with a DNS name more or a name less, or one without the exclusion.
So a change that adds a bound host to the profiles file, or removes one, changes the names every
intermediate must carry, and it follows these rules.

While a candidate is mounted, a pod signs for each of its two generations apart: each has a
certificate of its own that carries its own generation's hosts and no other's, all under one root, so
a command that was given the root before the activation verifies every certificate after it. A
candidate that has no certificate yet is not offered to an activation, and takes no serving pod out of
readiness.

- **On a pool (`BROKER_PROXY_CA_POOL`), give a candidate that changes the hosts a pool of its own
  (`BROKER_CANDIDATE_PROXY_CA_POOL`), under the same root, and leave the serving generation's pool as
  it is.** A pool's name constraints overwrite the request's, so one pool names one generation's hosts.
  Set the candidate's pool to the new hosts' names, the exclusion included
  (`excludedIpRanges: ["0.0.0.0/0", "::/0"]`): a policy without it gives every pod an answer it refuses
  (`its name constraints exclude the IP ranges []; …`), and one with other names is refused too
  (`its name constraints permit […]; want exactly the bound hosts' names […]`), and the candidate then
  keeps the activation waiting. Once the activation has committed and the candidate's files are the
  deployment's own, name its pool in `BROKER_PROXY_CA_POOL`. Do not change the policy of the pool a
  serving generation uses: a pod of it that restarts then has no certificate and is not ready, and one
  that renews keeps signing only until its intermediate ends. With `BROKER_CANDIDATE_PROXY_CA_POOL`
  unset, both generations use one pool, which serves a candidate that binds the same hosts.
- **On a mounted intermediate (`BROKER_AIRLOCK_CA_CERT_FILE`), issue a new intermediate for the new
  names at every host change, and mount it as the candidate's
  (`BROKER_CANDIDATE_AIRLOCK_CA_CERT_FILE`, `BROKER_CANDIDATE_AIRLOCK_CA_KEY_FILE`).** It carries the
  same constraints, the IP exclusion included, and chains to the same root. A candidate given an
  intermediate for other names cannot be used, and the pod serves without it. Today's self-signed root
  is not an intermediate, carries no name constraints, and is exempt from this rule: it signs for both
  generations, and the pod itself refuses each generation a host that is not its own.
- **A mounted intermediate is never renewed by the running broker.** Issue the next one and restart
  the pods before it ends, at most 7 days and 5 minutes after its start, the longest life a broker
  takes. Once it has ended, each pod answers `GET /healthz` with `503 NO_INTERMEDIATE`, signs no
  leaf, and a restart on it refuses to start.

The pod compares the names after it renders the profiles file's hosts as the certificate request
asks for them (`requestedNames`): each host as written, with a `*.` pattern's `*.` removed, so
`*.googleapis.com` is `googleapis.com`, never `.googleapis.com`. Case is ignored, and a name two
hosts give appears once. Write the policy's names, or a mounted intermediate's name constraints,
in that form, with no leading dot.

## Health and logs

`GET /healthz` answers `200 {"status":"ok"}` while the broker can reach Postgres, and
`503 DATABASE_UNAVAILABLE` when it cannot. A broker that runs Cipher's proxy answers
`503 NO_INTERMEDIATE` while its proxy holds no certificate it may sign with: before the first
answer of the pool `BROKER_PROXY_CA_POOL` names, or once its intermediate has ended with no new
one ([the proxy's chain](/legion/broker/concepts/#the-proxys-chain)), so a rolling update keeps
the old pods until a new pod has its intermediate. That reach is the whole broker: the process
goes on serving every other route, but Kubernetes takes a pod that fails its readiness probe out
of every Service that selects it, and the edge's `GET /healthz` answers from the same check. So a
pool outage longer than the 2 days a pod renews ahead, a lost `privateca` IAM grant, or a policy
whose every answer the pods refuse takes down the whole broker once each pod's intermediate ends,
releases of names no kind binds included. Alert on the `proxy intermediate request failed`
log line, which a pod writes for each failed request from the first one, well before its
intermediate ends. A pod answers `503 POLICY_STALE` once a beat of its `policy_replicas` row, at
most five seconds apart, has read a committed head of a profile generation, profile file or
configuration its own cannot reach and, at its own address, a pod of that head whose API has
answered its own `GET /healthz` 200 and that is not draining: it would refuse every decision, so
its readiness hands its address's traffic to that pod. Until then it stays ready and answers each
decision `503 POLICY_STALE`, which clients retry. A pod that runs the NATS auth service and has not
been ready before answers `503 LOGIN_LEVEL_PENDING` until the hub gives its first answer, for 10
seconds at most, and `503 LOGIN_LEVEL_REFUSED` while the hub refuses each login level that the release
offers, or the service's key. Only the servers of `BROKER_NATS_URLS` count for this, never those of
`BROKER_NATIVE_NATS_URLS`. So the rollout of a release that the hub does not accept stops at its
first pod. A pod that was ready once stays ready when the hub refuses it later, or answers only
after those 10 seconds, because the same pod serves tokens; `broker_nats_callout_login_refused` then shows
the refusal ([Metrics](#metrics)). From the signal that stops it, it answers
`503 SHUTTING_DOWN` instead, for the
whole drain, while every other route goes on being served exactly as before. Use it as a
readiness probe and never as a liveness probe: a liveness probe reads a draining pod as a dead
one, so the kubelet would kill the container in the middle of the drain and drop the requests the
drain exists to finish ([Running more than one pod](#running-more-than-one-pod)).

The broker writes its log to stderr as one JSON object per line, in the shape Cloud Logging reads
as a structured entry with a severity of its own. Each object carries `time` (RFC 3339 with
nanoseconds, in UTC), `severity` (`INFO`, `WARNING` or `ERROR`: the broker writes nothing below
`INFO`), `message`, and each field of the line as a member of its own. A duration is written as
Go writes one, such as `"every":"1m30s"`. This is the line a broker writes once it serves, here on
the [local stack](/legion/broker/guides/run-locally/):

```json
{"time":"2026-11-14T02:26:30.105447105Z","severity":"INFO","message":"broker listening","addr":"127.0.0.1:46052"}
```

A line records a change of state, not a pass of a loop. The five-minute policy reload, each of
the request sweeper's sweeps, the hourly sign-in client check and the read of a type secret's
value each write one line when they start to fail and one when they succeed again. The policy
writes a line when a secret's state changes, not at each load. A standing state is what the
metrics hold ([Metrics](#metrics)).

The table names each line by its `message`, then its fields as `field=<value>`, and says the
severity it is written at (WARN is written `WARNING`). These are the lines worth searching on; an
alert reads a metric where one holds the condition ([What to alert on](#what-to-alert-on)).

| Log line | Meaning |
| --- | --- |
| `broker stop budget mark_draining=10s callout=0s drain=5s shutdown=60s unregister=15s cleanup=5s total=95s` | At startup, before the database or secret store is reached. `total` is the budget after the stop signal. The NATS callout adds 20 seconds. Add platform margin and any pre-stop hook time to the deployment's grace period. |
| `database sign-in method=<method>` | At startup, before the broker reaches for AWS or its database: `rds-iam` when each connection signs in with an RDS IAM token the broker mints, `password` when it signs in as `BROKER_DATABASE_URL` and libpq's defaults say (a password in the URL, `PGPASSWORD`, a passfile, or none for a server that trusts it). |
| `secret store store=<store> credentials=<source>` | At startup, once the store is built: the store's registry name with the credentials its package signs in with — `aws-secrets-manager` under the AWS SDK's credential chain (`aws-sdk`), `gcp-secret-manager` under Application Default Credentials (`application-default`), `onepassword` under the token `BROKER_ONEPASSWORD_TOKEN_FILE` holds (`service account token file`), or `memory` over its file (`memory secrets file`). |
| `onepassword requests held call=<call> spent=<n> budget=<n> reserve=<n> describes=<n> describe_cap=<n>` | At WARN, once for each kind of hold on each pod. `spent` counts the conservative window of up to 25 hourly rows. `call=list` holds when non-Describe spending would exceed the budget minus the normal `reserve`. `call=describe` holds when its own `describe_cap`, or the budget minus the reserve plus that cap, would be exceeded. `describes` reports that subset's spending; saturating the cap can use half the normal reserve. A cold load can log `call=first` against the List allowance. A Describe-cap hold never suppresses a List hold line ([What to run](#what-to-run)). |
| `onepassword requests resumed call=<call> spent=<n> budget=<n>` | At INFO, once when that pod's List or Describe hold ends and that kind of call spends again. Each kind has its own held/resumed record. |
| `approval sign-in on issuer=<issuer> client_id=<client id> domain=<domain>` | At startup: the approval page signs people in through that client, holding each person to that Workspace domain ([Approval sign-in](#approval-sign-in)). The client's secret is never logged. |
| `approval sign-in off detail=…` | At startup, in place of the line above: `BROKER_SIGNIN=off`, so the broker serves no approval page and denies at once a request a person would approve ([A broker that signs nobody in](#a-broker-that-signs-nobody-in)). No sign-in client check runs. |
| `broker: the sign-in client check state=<state> issuer=<issuer> error=…` | At WARN, from the check each pod takes at startup and every hour after, when it finds a state other than `ready` that the pod did not log last: the provider refused the check's request (`state=client_rejected`; a wrong client id or secret is the usual cause, and `error` names the status and the OAuth error), or the check got no verdict (`state=issuer_unreachable`: an outage, a `5xx`, `408`, `429`, an answer cut off before its body arrived whole, or no answer, or an answer that is no refusal, a `2xx` or `3xx`). A check that finds the state the pod logged last, or finds the client ready with no such line before it, logs nothing, so a provider that stays away for a day is one line. Every check writes its answer to `GET /signin/status`. |
| `broker: the sign-in client check finds the client ready again issuer=<issuer> was=<state>` | At INFO: the first check that finds the client ready after the line above. `was` is the state that line named. |
| `broker: the sign-in client check was not written state=<state> error=…` | At WARN: a check could not write its answer to Postgres after the check before it wrote, so `GET /signin/status` answers the last answer written. The checks after it log nothing more until one writes. |
| `broker: the sign-in client check is written again state=<state>` | At INFO: the first check that writes its answer after the line above. |
| `approval sign-in login=<email>` / `approval sign-out login=<email>` | A person signed in to, or out of, the approval page. |
| `approval sign-in refused …` | At WARN: a sign-in made no session, the line saying why: the provider refused it, its state or return path was not the sign-in's, the code exchange or ID token failed, or the person is outside `BROKER_SIGNIN_DOMAIN` or unverified. |
| `approval page decision login=<email> record=<record id> decision=<approve or deny> outcome=<outcome>` | A person decided a secret request on the page; `outcome` is what became of it (`granted`, for one). |
| `approval sign-in: reach the provider issuer=<issuer> error=…` | At ERROR, and the page answered `503` with `Retry-After: 5`, naming the issuer: at the start of a sign-in, the provider's discovery document could not be read; at its callback, the discovery document could not be read, the token endpoint answered the code exchange `408`, `429` or a `5xx`, answered with a body cut off before it arrived whole, or did not answer, or the provider's key set could not be read to check the ID token. That closed set is the provider down; every other answer of the token endpoint is the provider answering, which this line never logs: the sign-in is refused `403` and logs `approval sign-in refused`. A failure at the callback writes `issuer_unreachable` to `last_failed_sign_in_reason` in `GET /signin/status`; one at the start writes no status, and `client_check` says `issuer_unreachable` once a client check, at startup or on the hour, finds the provider down ([What the sign-in is doing](#what-the-sign-in-is-doing)). A callback whose browser left during the exchange is not this line: it logs `approval sign-in refused`, and writes no status. |
| `broker: kubernetes issuer name=<name> url=<issuer URL> read=<true or false>` | At startup, one line for each issuer of `BROKER_K8S_OIDC_ISSUER` (with no `name` for one bare URL), after one try to read each, all at once: `read=true` when its discovery document was read, `read=false` when it was not, and the broker then reads it in the background and answers its tokens `503 ISSUER_UNAVAILABLE` with `Retry-After` until it can. No issuer refuses the start. Each of those 503 answers also logs `broker: <operation> failed`, as every `ISSUER_UNAVAILABLE` does. |
| `broker: kubernetes issuer recorded on rows that recorded none name=<name> url=<issuer URL> credentials=<n> enrollments=<n>` | At INFO, at startup, after the `broker: kubernetes issuer` lines, on a broker with `BROKER_K8S_OIDC_ISSUER` set: the broker wrote the URL of the list's first issuer (with no `name` for one bare URL) into `credentials` token logins' credentials of Kubernetes accounts and `enrollments` pods' enrollments that recorded no issuer, which a broker of a release before migration 0058 writes. Such a row reads as the first issuer's, so once it records that issuer's URL, a change of the list's order does not change the issuer it reads as. Both counts are `0` while every such row records an issuer. A write that fails refuses the start. |
| `oidc: discover the issuer; retrying in the background, and what needs it answers 503 meanwhile issuer=<issuer URL> error=…` | At ERROR, at most once a minute for each issuer: the background read of a cluster's issuer failed. The broker tries again with a wait that doubles from 1 second to 30 seconds, and reads the issuer at most once in 5 seconds. Check the broker's route to that issuer. |
| `broker: kubernetes issuer cannot be read name=<name> url=<issuer URL> error=…` | At WARN: the broker answered a token of an issuer it had read `503 ISSUER_UNAVAILABLE` with `Retry-After`, because the token names a key that the broker does not hold and the issuer's key set cannot be read. `error` names the key set it could not read. The broker writes this line once, not once for each token, until the issuer can be read again. Check the broker's route to that issuer. |
| `broker: kubernetes issuer can be read again name=<name> url=<issuer URL>` | At INFO, once for each issuer that could not be read, as the startup's `read=false` line or the line above said, when it can be read again: a token of it verifies, the token exchange reads a key of it, or the background read of an issuer the startup could not read succeeds, whichever comes first. From then the broker checks that issuer's tokens. |
| `broker: oidc issuer name=<name> url=<issuer URL> read=<true or false>` | At startup, one line for each issuer of `BROKER_OIDC_ISSUERS`, after one try to read each, all at once: `read=true` when its discovery document was read, `read=false` when it was not, and the broker then reads it in the background. No issuer refuses the start. A broker with no issuer writes no such line. |
| `broker: oidc issuer can be read again name=<name> url=<issuer URL>` | At INFO, once for each issuer of `BROKER_OIDC_ISSUERS` that could not be read, when it can be read again. |
| `broker listening addr=<host:port>` | Startup finished: configuration, migrations and the first read of the namespace all succeeded, and every port is bound: the API's, at this address; the airlock's proxy port, where the deployment has one (`airlock proxy listening addr=<host:port>`, just after), and its TLS port, where the deployment has one (`airlock TLS proxy listening addr=<host:port>`, after that); the edge, where the deployment has one (the line below); and the metrics port. |
| `proxy certificate authority source=pool pool=<pool> generation=<n> renew_before=<duration> release_roots=<n>` / `proxy certificate authority source=mounted release_roots=<n>` | At INFO, at startup, on a broker with the airlock: where the proxy's certificate authority comes from, the pool `BROKER_PROXY_CA_POOL` names or the mounted pair, how long before its intermediate's end a pod on a pool asks for the next (2 days, unless the local stack's `BROKER_PROXY_TEST_RENEWAL_MARGIN` says otherwise), and how many roots of `BROKER_PROXY_RELEASE_ROOTS_FILE` each release carries beside the chain's own. On a pool, once for each profile generation the pod can serve: the served one, and the candidate it was given. The lines below carry `generation` too, the one whose certificate they are about. |
| `proxy intermediate serial=<hex> names=<names> not_before=<time> not_after=<time> self_signed=<bool>` | At INFO, once for each certificate the proxy signs with: the mounted one at startup, and each intermediate a pod on a pool takes, the first and each renewal. `names` are its name constraints, the names it may sign a leaf for and the names under them, space-separated, and empty for a certificate that has none. The pool also lists each intermediate it issued, by this serial. |
| `proxy intermediate renewal serial=<hex> at=<time>` | At INFO, on a pod on a pool, right after each `proxy intermediate` line of an intermediate it takes: the moment it will ask for the next, while it holds the intermediate of this serial. That is `renew_before` before that intermediate's end (2 days), or 5 minutes after the pod took it where that is later. `at` is in UTC, RFC 3339, with a fraction of a second where the moment has one. |
| `proxy intermediate request failed pool=<pool> error=… retry_in=<duration>` | At WARN, once for each request for an intermediate that got none: the pool did not answer or refused, or its answer is refused because it certifies another key, reaches no root, chains to another root than the pod's first intermediate, is past a bound every intermediate is held to (`its path length is …, not 0`, `its key usage does not name signing certificates`, `its extended key usage is […], not serverAuth alone`, `its life is …, past the 168h0m0s a pod asks for and 5m0s of slack`, `its name constraints permit […]; want exactly the bound hosts' names […]`, the line a roll writes when the pool's policy does not yet name a host the profiles file added, `its name constraints permit IP ranges …`, `its name constraints exclude the IP ranges …; want them to say what a pod's CSR does, that excludes 0.0.0.0/0 and ::/0`, `… do not exclude 0.0.0.0/0` or `… do not exclude ::/0`, the line of a policy without the exclusion, or `its name constraints are not marked critical`), or could sign no trusted leaf for a bound host (`it signs no leaf a command trusts for <host>`). The pod asks again after `retry_in`, which starts at 1 second and doubles to 5 minutes. A pod that has no intermediate is not ready meanwhile; one that holds one goes on signing with it until its end. A pool that did not answer or refused issued nothing, but each refused answer is a 7-day certificate the pool issued and bills, for a new key each time. While the cause lasts, as on a roll before the policy apply, a second authority in the pool whose root is not the pod's first, or a policy past a bound, each pod asks about ten times in its first 9 minutes and then once every 5 minutes: about 288 certificates a day for each pod, 576 for two pods, about $288 a day at $0.50 a certificate, where the authority and the intermediates a deployment takes cost about $206 to $320 a month. This line reports each one, so alert on it. The pod does not stop asking on its own: apply the policy, or fix the pool's authorities, to stop it. |
| `broker edge listening addr=<host:port> url=<BROKER_EDGE_URL> verification_uri=<BROKER_EDGE_MACHINE_LOGIN_URL> workspace_domains=<domains>` | After `broker listening`, and after `airlock proxy listening` where the deployment has an airlock, on a broker with `BROKER_EDGE_LISTEN_ADDR` set: the edge is bound at this address, takes request objects and proofs naming `url`, sends a person to `verification_uri`, and refuses a login on any of `workspace_domains` ([The edge](#the-edge-device-login-from-outside-the-private-network)). A broker with no edge writes no such line. |
| `broker metrics listening addr=<host:port>` | After `broker listening`, after `airlock proxy listening` where the deployment has an airlock, and after `broker edge listening` where it has an edge: the metrics port is bound at this address ([Metrics](#metrics)). A pod that cannot bind it does not start, and logs `broker: fatal` naming the address. |
| `session account pairs state=on pairs=<pairs>` / `session account pairs state=off detail=…` | At INFO, at startup, after `broker metrics listening` and before the broker serves its first request: `state=on` names each pair `BROKER_SESSION_ACCOUNT_PAIRS` gives, as `<account>=<account>` in the setting's order, joined by one space, and `state=off` says the setting is unset, so an account is refused a session name another account holds. |
| `session handovers state=on sessions=<sessions>` / `session handovers state=off detail=…` | At INFO, at startup, beside `session account pairs` and before the broker serves its first request. `state=on` lists the session names from `BROKER_SESSION_HANDOVERS` in declaration order, joined by one space. With no declarations, `state=off` has `detail="BROKER_SESSION_HANDOVERS declares no handover. Fixed-name and account-pair rules are unchanged"`. |
| `broker: stored session names the session rule refuses count=<number>` / `broker: the stored session names the session rule refuses could not be counted error=…` | At INFO, once for each broker process, soon after start, and where the database of the NATS login's own tables is away then, once for the broker's own tables and once more for all of them when it is there: how many distinct stored session names, counted once for each column a name is stored in (`enrollments.session_id`, `requests.session_id`, `oauth_session_bindings.session`, `oauth_pod_sessions.session`, `pod_session_registrars.session_name`, `result_grants.session`, `approve_grants.session` and, of the login's tables, `session_paths.session`, `session_path_changes.session`, `session_path_refusals.session`, `session_lists.session`), the session rule refuses: not printable, whitespace, `*` or `>`, or more than 200 bytes, and not a person's pod's `pod/<UID>`. Every writer refuses such a name, so each one counted was stored before those refusals; the line names the count alone, never a name. `broker_unusable_stored_session_names` ([Metrics](#metrics)) serves the same count once it is read, and no sample before then or when the count failed, which the second line says, at WARN, with the read's error. A count above 0 is rows to clean up or names to show escaped. |
| `broker: a stored session name the session rule refuses table=… column=… reason=… bytes=… runes=… sha256=… rows=… examples=[…]` / `broker: a stored session name the session rule refuses could not be described table=… column=… sha256=… error=…` | At INFO, after the count line and the gauge, one line for each name it counted, for at most 50 names: the table and column the name is stored in; `reason`, the part of the session rule it fails (`more than 200 bytes`, `not UTF-8`, `holds * or >`, `holds white space`, `holds a character that does not print`, `a person's pod prefix alone`); its length in `bytes` and in `runes`; `sha256`, the first 12 hex digits of its SHA-256, which shows the same name in two columns; `rows`, how many rows of that column hold it; and `examples`, up to 10 of those rows, each with its key where the key is not the name and the stored facts a cleanup reads, not a judgment of liveness: an enrollment's `id=`, `revoked=`, `lease_expires=` and `created=`; a request's `id=`, `state=` and `created=`; a binding's `expires=`; a pod session's `pod_uid=` and `expires=`; a registration's `registered=`; a result grant's `id=`, `expires=` and `created=`; an approve grant's `id=`, `credential=`, `expires=` and `created=`. A time is UTC, `infinity` for one that never ends, and `-` for none. The census finds a name's rows by its SHA-256, so no query sends the name to the database either. The line never carries the name. A name whose rows could not be read gets the second line, at WARN, and the count stands. Read these lines to find the rows a cleanup must change. |
| `broker: fatal error=…` | Startup refused; the error names the variable or dependency. The process exits 1. |
| `agent secret policy refused name=<secret's name in the store> reason=<reason> owner=<owner tag> first_load=<true or false>` | At ERROR, when a secret becomes one the broker refuses to serve, and when it is refused for another reason than before, with `was=<the reason before>`: one line at the change, not one for each read of the store. A pod's first load writes one for each secret it refuses, each with `first_load=true`. A load or a reread that finds a secret refused for the reason it had writes nothing, and `broker_unservable_secrets` ([Metrics](#metrics)) holds every secret refused now. `name` is the secret's whole name in the store, such as `production/agent-secrets/deel-api-key`, or `profile:<NAME>` for a profile of the profiles file that the broker refuses against its source. `owner` is its owner tag (a profile's is its source's), and empty for `owner-tag-missing` and `owner-tag-malformed`. A refusal of the profiles file's ends with `detail=<what fails>`: the source and its own reason, the account or scope a block names that the source does not, the looser tier, requester or `maxGrant`. Reasons include `owner-tag-missing`, `owner-tag-malformed` (among others, a `group:` owner whose address is no lowercase email), `tier-tag-missing`, `tier-tag-malformed`, `name-malformed` (a store id that gives no name, or an uppercase name with `BROKER_UPPERCASE_NAMES=off`), `name-duplicated` (two active items of the 1Password vault hold the name as their title; its `detail=items <source>, <source> hold this name` names each, and archiving all but one in the 1Password app serves the one left), `name-kind-mismatch` (a dotted secret whose first label is not the kind its `proxy` tag names, or a dotted profile whose first label is not the kind its source's `proxy` tag or its own `proxy` string names), `namespace-owner-mismatch` (a secret or profile in an undeclared namespace whose owner is a person whose email's local part is not that namespace), `namespace-undeclared` (the same, with an owner that is no person: `shared`, a service or a `group:` owner), `name-is-access-word` (a stored secret or a file profile whose dotted name has `github` as its first label, three or more labels and one of the five access words as its last), `service-owner-human-tier`, `not-on-agent-secrets-key`, `no-current-value`, `type-unknown`, `github-owners-missing`, `github-owners-malformed`, `requesters-malformed` (a `requesters` list holding a comma, naming nobody, carrying an email with a capital letter, holding a `group:` entry whose address is no lowercase email, or naming a service the deployment does not register), `type-human-tier` (an `anthropic-federation` secret that is not human tier), `max-grant-required` (an `admin` secret, or a `google-service-account`, `google-session` or `anthropic-federation` one, with no `max-grant` or one longer than an hour), `type-agent-tier` (a `google-session` secret that is not agent tier), `requesters-not-owner` (a `google-service-account` or `anthropic-federation` secret whose `requesters` do not name its owner once, a person or a group, and no other person or group, or that lists a service it may not: any service at agent tier, and any service at all on a secret `BROKER_SERVICE_ACCOUNT_SECRETS` binds to a `dev-<name>` account; or a `userdata` secret with no `requesters` list, or whose list names a service), `admin-malformed` (an `admin` tag set to anything but `true`), `admin-tier` (an `admin` secret that is not human tier), `admin-requesters` (an `admin` secret with no `requesters` list), `scopes-malformed` (a `scopes` list holding a comma, naming no scope, naming one twice, or holding an entry that is no scope name, a whole `https://www.googleapis.com/auth/…` URL among them), `scopes-type` (a `scopes` tag on a secret that is not a `google-service-account` one), `project-tag-misspelled` (a tag key that differs from `dispatch-project` or `project-channels` only in case or in its separators, such as `Dispatch-Project`, `dispatch_project` or `PROJECT-CHANNELS`, which the broker would otherwise read as no project tag at all), `project-malformed` (a `dispatch-project` tag that is not one Dispatch project key), `project-unchecked` (a `dispatch-project` tag on a broker with no `BROKER_PROJECT_ACCESS_URL`), `project-channels-malformed` (a `project-channels` tag set to anything but `slack`), `max-grant-malformed`, `default-grant-malformed` and `value-malformed` (a `github-app`, `github-app-kms`, `github-installations`, `google-login`, `google-service-account`, `google-session`, `azure-login`, `anthropic-federation`, `tailscale-federation`, `slack-login` or `userdata` secret whose stored value that type's minter could not mint from, among them a `github-installations` value of a `shapeVersion` other than 1 or of none, and a `github-app-kms` value whose Cloud KMS key version GitHub's `GET /app` answers another App for: [the value read](#the-value-read)); of the airlock's kinds, `proxy-kind-unknown` (a `proxy` tag that names no kind of the profiles file; the detail names the tag's value), `proxy-way-not-in-kind` (the way the secret's type takes, `swap`, `mint`, `sign` or `exchange`, is not one of its kind's `ways`; the detail names both), `proxy-max-grant-above-kind` (a secret of a kind with a `max_grant` that sets no `max-grant`, or one above the kind's; the detail names both), `proxy-kind-conflict` (a profile whose `proxy` string names another kind than its source's `proxy` tag), `proxy-narrowed-malformed` (a `proxy-narrowed` tag set to anything but `true`), `proxy-narrowed-profiles` (a secret tagged `proxy-narrowed=true` that no profile names, whose one profile has no `allow`, or that more than one profile names; the secret and each such profile are refused); and, of the profiles file, `profile-source-missing` (the profile's source is no secret the broker serves: absent, refused, waiting for its value, or itself a profile), `profile-name-taken` (the profile's name is a stored secret's other than its source, and that stored secret carries no `superseded-by` tag whose value is exactly the profile's source; that stored secret is refused by its own name too. With such a tag the profile is served by the name and the stored secret is not), `profile-block-mismatch` (a `github` or `google` block that does not fit the source's type, `github-owners` or `scopes`, a `github` or `google` block behind a kind whose `ways` hold no `mint`, a `github.value` of `app` on a source that is no `github-app` secret, a `github-app-kms` one among them, or a `github-app`, `github-app-kms` or `github-installations` source's profile with no `github` block), `profile-looser` (agent tier on a human-tier source, a requester the source's `requesters` does not name, or a `maxGrant` above the source's `max-grant`), `profile-source-not-proxied` (a profile whose source is a stored token, a `google-login`, an `azure-login` or an `anthropic-federation` secret with no `proxy` tag and no `proxy` string; the source is refused by its own name too. A profile whose `github.value` is `app` and that is behind no kind is refused the same, and its source is not, since only the proxy puts the App's JSON Web Token into a call. So is a profile with an `allow` whose source is a `tailscale-federation` secret, and its source is not: no kind takes that type, so remove the `allow` and add no `proxy`), `profile-allow-not-narrowed` (a profile with an `allow` of its own whose source carries no `proxy-narrowed=true` tag), `profile-allow-outside-kind` (a row of a profile's `allow` that no row of its kind's `allow` covers; the detail names the row), `profile-allow-host` (a row of a profile's `allow` naming a host its kind does not bind), `github-app-by-name` (a `github-app` or `github-app-kms` secret that no profile names and that has no access words, which the broker refuses by its own name, or a file profile named as a dotted App's own name) and `github-installations-no-profile` (the same of a `github-installations` secret). A dotted App that serves its access words is refused by its own name only when someone asks for it: the request answers `PROFILE_REFUSED` with `github-app-by-name`, and the broker writes no `agent secret policy refused` line for it and counts it in no `broker_unservable_secrets` series. A profile is held to the tag rules on its own tags over its source's, so a profile of an `admin` source can be refused `admin-tier`, and an agent-tier profile of an `anthropic-federation` source `type-human-tier`. Every secret behind a kind whose `max_grant` is set needs a `max-grant` tag no longer than it, or it is refused `proxy-max-grant-above-kind`: before a deployment adds a `max_grant` to a kind, it gives each secret of that kind such a tag (`agent-secrets secret retag NAME --max-grant <duration>`). |
| `broker: profiles applied served=<count> refused=<count> file_digest=<SHA-256 of the file>` | At INFO, once for each broker process, at its first load: how many of the profiles file's entries the broker serves and how many it refuses, each refused one beside it as an `agent secret policy refused` line named `profile:<NAME>`, and the SHA-256 of the file it read (empty when `BROKER_PROFILES_FILE` names none). A pod that wrote it read its profiles; one that did not has not loaded its policy. |
| `broker: GitHub answers the App a github-app-kms secret names for the JSON Web Token its Cloud KMS key version signs name=<secret> app=<App id> kms_key_version=<key version>` | At INFO, at each passing check of a binding, an App and a key version, of a `github-app-kms` secret: when the binding becomes the App's current one in that broker process, at the first read of a value that names it (at the first load or at a later version of the secret), or at the first release of a binding that read's check could not reach. While the binding stays current, a later version that names it reuses the check and writes nothing; a value naming another key version starts a new binding, checked and logged again, and two releases that start a binding at once can each write one. GitHub's `GET /app` answered the App the value names for a token that Cloud KMS signed with that key version ([A GitHub App key in Cloud KMS](/legion/broker/concepts/#a-github-app-key-in-cloud-kms)). One of the two lines below follows it. A check that GitHub answers another App for writes `agent secret policy refused … reason=value-malformed` instead, and one that could not reach Cloud KMS or GitHub writes `agent secret value read failed; its state kept`, and is made again at the next load, up to three failed checks in a row of one App and key version ([the value read](#the-value-read)). None of its keys is a credential. |
| `github app kms binding name=<secret> app=<App id> kms_key_version=<key version> public_key_fingerprint=<SHA256:…>` | At INFO, after the line above: at a pod's boot and at each binding change, once the broker has read the checked key version's public key, which it reads beside the release so that no release waits on it. `public_key_fingerprint` is that key in the form the App's settings page shows its keys in, so the key version can be matched to one of them. It carries no key material. |
| `broker: the public key of a github-app-kms secret's Cloud KMS key version could not be read, so no fingerprint names it name=<secret> app=<App id> kms_key_version=<key version> error=…` | At WARN, in place of the line above, when Cloud KMS refused, failed or did not give the checked key version's public key within 10 seconds, or gave one its CRC32C or name does not match. The secret is served all the same. The usual cause is a broker identity without `roles/cloudkms.publicKeyViewer` on the key (`error=` then ends `PermissionDenied`). |
| `broker: GitHub answered a GitHub App operation caller=<caller> operation=<operation> app=<App id> source=<secret> status=<GitHub's status>` | At INFO, once for each App operation GitHub answered whole, whatever its status: the caller's name, the operation, the App and secret its binding names, and the status the caller is answered. An operation the broker refused with a `502` or `503` of its own writes `broker: GitHub App operation failed error=… caller=… operation=…` at ERROR instead; one refused for the caller's own body, name or operation (`400`, `403`) is recorded by its `broker: answer refused` line alone, and one whose caller left first (`503 REQUEST_ENDED`) writes no line. Where GitHub answers `401` to a token Cloud KMS signed earlier and Cloud KMS signs no new one, GitHub's `401` is the answer, beside `broker: GitHub refused a reused App JSON Web Token and no new one could be signed, so its refusal is the App operation's answer app=… method=… path=… error=…` at WARN. |
| `broker: a caller of the GitHub App operations would be refused every operation caller=<caller>[=<secret>:<App id>]: …` | At WARN, once soon after startup, beside serving, for each caller the route would refuse every operation, while `BROKER_GITHUB_APP_OPERATIONS` binds at least one caller: a name `BROKER_API_ACCOUNTS` lists that may make App operations and that `BROKER_GITHUB_APP_OPERATIONS` binds to no App (`503 APP_OPERATIONS_UNBOUND`), or a binding whose secret the first policy serves as no `github-app` or `github-app-kms` secret (absent, refused, of another type, or with every profile of it refused: `503 APP_SOURCE_UNSERVED`), whose value the store did not answer (`503 APP_SOURCE_UNREADABLE`) or whose value names another App (`503 APP_BINDING_MISMATCH`). The check reads the bindings' values one after another within one minute in all; a read it cut off names its binding as unanswered. With the setting unset, or once the broker has stopped serving (its shutdown has returned: its last request answered, or its 60 seconds spent), it writes no line. The broker serves all the same, and each operation reads the binding again. |
| `broker: an account may name any repository in its GitHub App operations, since BROKER_GITHUB_APP_REPOSITORIES gives it no list account=<account>` | At WARN, once at startup for each account `BROKER_API_ACCOUNTS` lists whose caller `BROKER_GITHUB_APP_OPERATIONS` binds and may make `getRepositoryInstallation` (`dispatch` or `legion-daemond`), and to which `BROKER_GITHUB_APP_REPOSITORIES` gives no repositories. The repository scope is opt-in, so such an account may ask about any repository; give each project's daemon account its project's repositories. |
| `broker: answered the github_app field of an earlier agent-secrets at=<request or release> name=<stored secret> profile=<profile served> request=… state=… grant=… enrollment=… kind=… person=… service=… claimed_service=… owner=… repositories=[…] read_only=<true or false>` | At INFO, once for each request and each release that answered the `github_app` field of an `agent-secrets` of a release before `--target` ([Earlier clients' github_app field](#earlier-clients-github_app-field)). A release line names the grant and no request or state. `service` is the service the requester asked as, which the policy decided under, and `claimed_service` the service its launcher's login claims; the two differ for a pod a login enrolled under a `BROKER_SERVICE_ENROLLERS` pair, and `service` is empty where the account proves no service. When none has been written for long enough that no released client still runs, set `BROKER_GITHUB_APP_FIELD=off`. |
| `agent secret policy no longer refused name=<secret's name in the store> reason=<the reason it had> owner=<owner tag> now=<servable, pending or absent>` | At INFO, when a secret the broker refused is refused no longer: `now=servable` when the broker serves it, `now=pending` when it is a new secret of that name waiting for its value (the line below), and `now=absent` when the store no longer holds it (deleted, or scheduled for deletion). |
| `agent secret policy waiting for a value name=<secret's name in the store> reason=pending-value owner=<owner tag> first_load=<true or false>` | At INFO, once, when the broker first finds a secret that `agent-secrets secret create` made and has not yet filled: it carries the `agent-secrets-create` label the create gives a Google Secret Manager secret it makes before the value, holds no version at all, and the store created it less than ten minutes ago, while the person types or pipes the value. On AWS Secrets Manager the create makes the secret with its value and writes no such tag, so a secret there waits only where another writer gave it a tag of that name and no value. The broker serves it to nobody, a request for it is refused `PENDING_VALUE`, with no request recorded and no approver asked, and a reread answers `reason=pending-value`, but it is no refusal: `broker_unservable_secrets` holds no series for it, and the loads that find it still waiting write nothing. Its value landing serves it and writes no line, as does its leaving the store. Ten minutes after its creation the create that made it gives up and deletes it, or, where the person was still typing or pasting then, deletes it when that entry ends: at Enter, or at a signal that ends the process, such as a hang-up, or Ctrl-C typed outside a paste where it still sends SIGINT. One still there without a value past the ten minutes is refused `no-current-value` (the `agent secret policy refused` line, and a `broker_unservable_secrets` series until the create deletes it). The broker itself deletes nothing: a create that was killed leaves its secret in the store with no version, refused from then on, until its owner frees the name with `gcloud secrets delete <id> --project <project number>` or stores its value; `agent-secrets secret delete NAME` only schedules the deletion 30 days out, and the name stays taken until then. A secret without that label, one holding any version, and one whose listing names no creation time are never waiting: one without a value is refused `no-current-value` at once. |
| `agent secret policy load failed; previous policy kept error=…` | At ERROR, in two cases. The five-minute reload of the namespace failed (the secret store out of reach, or refusing the broker; a Secret Manager failure names its gRPC status code alone, never the status message), and the broker keeps serving the policy from its last good read: the first failed reload of a run writes the line, and the reloads after it write nothing until one succeeds, which writes `agent secret policy load succeeded again`. Or, with `name=<NAME>` (the name a request asked for), the request named a secret the broker did not serve and the broker's reread of that one secret failed: one line for each such failed name reread, which can be several for one request. A read in flight when the broker shuts down, and a request's reread its own caller abandoned, are not one of these and log nothing. |
| `agent secret policy load succeeded again` | At INFO: the first reload that succeeds after the line above began a run of failed ones. |
| `agent secret value read failed; its state kept name=<secret's name in the store> version=<version> error=…` | At WARN: the broker could not read the value it needed to validate ([the value read](#the-value-read)). The error names the failure, including `the payload version differs from the listed version` on Google Secret Manager, without including any of the value. A non-text value is refused as `value-malformed`. After a failed read the broker keeps the secret's prior state, except that a failed read of a newer version clears an older `value-malformed` refusal. Each load retries the value read and writes no further failure line until a read succeeds. |
| `agent secret value read succeeded again name=<secret's name in the store> version=<version>` | At INFO: the first read of that secret's value that succeeds after the line above. |
| `broker: a github-app-kms secret's App check failed 3 times in a row and is parked: it is tried hourly from next_try and at each new policy version until hourly_until, then on a staged load, a new policy version or a reread, at activation, and once another check of its App and key version passes name=<secret's name in the store> app=<App id> kms_key_version=<key version> error=… next_try=<time> hourly_until=<time>` | At WARN, once, when the check of a `github-app-kms` binding (an App and a Cloud KMS key version) could not reach Cloud KMS or GitHub three times in a row in one broker process ([the value read](#the-value-read)). `error` is the last check's failure, `next_try` the first moment a load or reread checks it again (a load under a new policy version checks it sooner), and `hourly_until` 24 hours after the park. Later tries that fail write no line; the check that passes writes `agent secret value read succeeded again`, and a new process starts with no park. None of its keys is a credential. |
| `agent secret uses legacy classifier tag; retag it with --type name=<secret's name in the store> old_tag=kind tag=type` | At WARN, once per secret for as long as the broker process runs, the first time a load or a reread reads a secret's type from the old `kind` tag because the secret carries no `type` tag. The broker serves the secret as that type. `agent-secrets secret retag NAME --type <type>` writes `type`, after which the line is not written again for that secret. |
| `broker: answer refused answer_id=<id> status=<status> code=<code> method=<method> route=<route> caller_class=<class> caller=<caller> secrets=[<names>] secrets_count=<n>` | At WARN, once for each refusal of the API port, of the edge and of the airlock's proxy port: every answer from 400 to 499 but a `429` and the two answers a machine gets while it polls a device login, `slow_down` and `authorization_pending`, which are counted and not logged. It is written before the answer is sent, and it names the answer id the refused caller was given ([Refusals and the answer id](#refusals-and-the-answer-id)). It lists the first secret names the request named, up to 32 KiB of names as the line writes them (JSON-escaped, each with its two quotes), counts them all in `secrets_count`, and adds `secrets_omitted=<n>` when it left names out, since Cloud Logging refuses an entry over 256 KiB. An answer Go's HTTP server writes itself before any of the broker's code runs, such as a `400` for a malformed request line, has no answer id and writes no line. The edge's lines add `port=edge`. The airlock's proxy port's lines add fields of their own ([Refusals and the answer id](#refusals-and-the-answer-id)), among them `client_address`, the address the request's connection came from, so a refusal there that names no caller still names its client. The edge writes no refusal line, and only counts, for the `404` and `405` its router answers to a path or a method it serves no route for, the `400` its router answers to a request for `*` (such as `GET * HTTP/1.1`), and the refusals its two login routes make before any bucket: a request with no one `X-Forwarded-For` line or with a body that is not a form (`REQUEST_INVALID`), a grant it does not take (`EDGE_GRANT_REFUSED`) and a device authorization naming a person of the Workspace (`EDGE_WORKSPACE_LOGIN`). Anyone on the internet can send those at any rate; `broker_answers_total` still counts each with its `code` and `port="edge"`, and each writes its `broker: edge request` line (below). A search of this line for the private ports leaves the edge out with `NOT jsonPayload.port="edge"` in Cloud Logging; the API port's and the proxy port's lines carry no `port`. |
| `broker: registered-session delegation refused code=<code> actor=<actor session or unverified> subject=<session, invalid or unavailable>` | At WARN, once for each registered-session delegation the token exchange refuses after it has read the request's form, whatever the cause ([Registered-session delegation](#registered-session-delegation)). The token route's `429` and its refusal of a form that does not parse come before the form is read and write none. It never names token, proof or key bytes. |
| `broker: registered-session delegation refused at the edge code=EDGE_GRANT_REFUSED actor=unverified subject=<session, invalid or unavailable>` | At WARN, once for each token request the edge refuses whose parsed form carries an actor token, an actor token type or the registered-session subject token type, on any grant: the one refusal of the edge's gate that writes a line, so that every refused delegation is logged. Anyone on the internet can send one at any rate. A request the gate refuses before its form parses, and a grant it does not take that carries no such field, write none. |
| `broker: edge request method=<method> path=<path> protocol=<protocol> status=<status> user_agent=<User-Agent> x_forwarded_for=<X-Forwarded-For>` | At INFO, once for each request the edge answers, once its handler has returned: the edge's access log ([The edge](#the-edge-device-login-from-outside-the-private-network)). Every request writes one, the health check, a `404` or `405` of the edge's router and a refusal before any bucket among them. It names the method, the path without its query string, the protocol, the status the broker answered with, the `User-Agent` and `X-Forwarded-For`, its lines joined by `, `, and nothing else of the request: never the query string, the `Referer`, the body, the `Authorization` header, the DPoP proof or a cookie. The status is the handler's: a client the load balancer's 30-second backend timeout or the server's write timeout cut off first gets an error instead. The method, the path and the `User-Agent` keep their first 256 bytes and `X-Forwarded-For` its last 256, which hold the entries the load balancer appends after what the caller sent. A handler that panics writes it as a `500` with `aborted=true`. An answer Go's HTTP server writes itself before any of the broker's code runs writes none, and the API port and the airlock's proxy port write no such line. |
| `broker: <operation> failed error=…` | A request failed with a 500 or 503; the line carries the cause the response does not. A token whose check reached no verdict, because the discovery document or the key set of its issuer could not be read, is one of these: the line names the check, such as `broker: verify the caller's identity token failed`, or `broker: OAuth request failed` on the token endpoint, and the route answers `503 ISSUER_UNAVAILABLE` with `Retry-After` ([What it depends on](#what-it-depends-on)). A reread whose caller went away before it finished is not one of these: it answers `503 REQUEST_ENDED`, logs nothing and is counted `cancelled`, since anyone can end a request. A reread that reached its route's 25-second bound first is one, `reread secret failed` with a `500`: the store did not answer in time ([Request bounds](#request-bounds)). One reread whose request ended only while it read the value of a `github-app`, `github-app-kms`, `github-installations`, `google-login`, `google-service-account`, `google-session`, `azure-login`, `anthropic-federation` or `userdata` secret has already put the secret's new tags in force on that pod, so it still tells the other pods to reread the secret, as a `200` does, whichever way its request ended. A held read of a request (`GET /v1/requests/{id}?wait=`) whose caller went away before its wait ran out or in the half second after it, by a Ctrl-C, a timeout of its own or a front door that cut the call, is not one of these either: it answers `503 REQUEST_ENDED`, logs nothing, and is counted `cancelled`, not `failed` ([Metrics](#metrics)). Nor is a session's request for secrets (`POST /v1/requests`), its release of a grant's values (`POST /v1/grants/{id}/values`), a read of the pending list (`GET /v1/pending`), a grant's revoke Dispatch relays (`POST /v1/grants/{id}/revoke-by-approver`) or an OAuth request, a token revocation (`POST /v1/oauth/revoke`) among them, whose caller went away before it finished, so that a read of the store, a mint or a token exchange's wait for its issuer's key set failed on that end: the request, the release, the list and the revoke answer `503 REQUEST_ENDED`, an OAuth request gets the library's own answer, or `503 ISSUER_UNAVAILABLE` where its key-set wait ended, and each logs nothing, not `create request failed`, `read grant values failed`, `list pending requests failed`, `revoke grant failed`, `OAuth request failed`, `OAuth revocation failed` or `mint failed`, and is counted `cancelled`. A release whose minter refused the stored value still writes its `mint failed` line, of class `stored-value`, whoever waits (below). One that reached its route's bound first, 25 seconds for a release, 4 for the list and the revoke and 8 for an OAuth request ([Request bounds](#request-bounds)), waited on a store or an upstream too slow to answer, which is a failure: it writes its line and is counted `failed`, so a store that stalls on every request leaves a line for each request whose caller waits out that bound. Every other read of a request that ends early is one of these, `read request failed` with a failed `503 DATABASE_UNAVAILABLE`: a read with no wait, which owes its answer at once, and a held read the database stalled until its caller gave up or the 45-second bound ended it. A held read's wait counts from when the request arrived, before its proof is checked, so a caller that goes away while its proof is still being checked leaves inside its wait; one that goes away while the broker looks its enrollment up or records its proof's jti ends that check instead, which is `verify proof failed`, a failed `503 DATABASE_UNAVAILABLE`. |
| `broker: an ordinary grade roster could not read some rows from GitHub error=… rows=…` | At WARN, once for a roster of [ordinary Linux grades](#ordinary-linux-grades), and only when that roster answers `200`, although the broker could not read some of its rows, or GitHub's rate for them, from GitHub, or the ticket check refused them: `error` is the cause of the first failure, such as the class of the secret store's failure (never its message), the App secret's fault, GitHub's status for the App's key or for a read, or a transport failure. `rows` counts the rows whose read or ticket failed, not the rows the roster returned; when the rate read failed, it counts the rows the roster selected, which it returns with no ticket. A roster that fails as a whole, also after such failures, writes only `broker: <operation> failed`. |
| `broker: mint failed name=<NAME> type=<type> class=<class> attempts=<attempts> error=…` | At ERROR, for each release of a type secret its minter could not make, but one whose caller went away first and whose stored value the minter did not refuse. A `google-session` secret writes it at grant creation too, where the check runs its minter without signing, so one of these lines can name a request that reached no release. `class` says whose fix it is: `stored-value`, the secret's value is not a key or login the type takes, so its owner stores a new one; `binding`, a `google-service-account`, `anthropic-federation` or `userdata` secret the deployment binds to no account, or to an account its stored value does not name, a `github-app-kms` secret it binds to no Cloud KMS key version, or to another than its stored value names, or a `tailscale-federation` secret it does not bind, or binds to another client id than its stored value names, so the operator fixes `BROKER_SERVICE_ACCOUNT_SECRETS`, `BROKER_KMS_APP_SECRETS` or `BROKER_TAILSCALE_FEDERATION_SECRET`, or a `google-session` secret the deployment binds to no Cloud KMS key version, or to another than its stored `kms_key_version` names, so the operator fixes `BROKER_GOOGLE_SESSION_SECRETS` — this one is not the secret's owner to fix by storing a new value, and the mint is refused before any call reaches Google or Tailscale; `refused`, GitHub, Google, Anthropic or the cluster's Kubernetes API answered and refused, such as a Google login that needs a new sign-in, a GitHub App with no installation on a listed account, or Anthropic's `401 authentication_error` when no federation rule admits the account's token (its Console's authentication history names why). For GitHub, Google or Anthropic, the secret's owner signs in again, fixes the App or fixes the rule. For a Kubernetes `401` or `403`, the operator checks the broker pod's ServiceAccount token and its Role in `cipher-azure`; `upstream`, GitHub, Google, Anthropic or the cluster's Kubernetes API could not be asked, did not answer before the release reached the broker's bound on it ([Request bounds](#request-bounds)), answered no usable reply or rate limited the call, or answered a narrowed GitHub token holding more than the narrowing asked, which the broker revokes at GitHub, so check the broker's egress and the upstream's status. A signature Cloud KMS refuses, fails or does not give within 10 seconds is `upstream` too, so check `roles/cloudkms.signer` on the key as well. For an `azure-login` mint, `refused` also means that the configured secret is below human tier, the stored name is no ServiceAccount name, the issuer is unset or no Kubernetes caller is configured. Check the secret's name and tier and the broker's Azure settings. An unreadable, malformed or expired projected token, an unavailable cluster address, pod token or CA, or an unusable or wrong-issuer TokenRequest token is `upstream`: check the broker's mounted files, cluster access and `BROKER_AZURE_ISSUER`. For a `tailscale-federation` mint, `refused` means that Tailscale refused the exchange, so check that the projected token is fresh and check the federated identity's issuer, subject and audience, or that `BROKER_TAILSCALE_TOKEN_FILE` and `BROKER_TAILSCALE_FEDERATION_SECRET` are unset (`attempts=0`). A token file that the broker cannot read or that holds no JSON Web Token is `upstream`, and so is an answer from Tailscale with no access token, one with white space around it, the broker's own projected token in its place, no lifetime, or a lifetime past 9223372036 seconds. For an `anthropic-federation` mint, a failure to mint the identity token at Google is `upstream`, with Google's own reason in the error, and so is an answer from Anthropic whose token does not start `sk-ant-oat01-` or names no lifetime. For a `google-session` mint, `refused` also means that the enrolled session has no name, or one that holds anything but ASCII letters, digits and hyphens, that the person's or the service's name in the assertion's subject holds anything but lowercase letters, digits, `.`, `_` and `-`, that the whole subject is longer than 127 bytes, that the enrolled session proved no runtime account, that the stored policy lists no account for the service its runtime proved, or not the account of that runtime, that its person is outside the broker's sign-in domain, or that its grant has no time left or names no end; each of those is the request's own and not the secret's. For a `userdata` mint, `refused` also means that the releasing session acts for no person, or that its person's address is not of the value's domain or holds a character a prefix cannot name; neither is a fault of the secret, and the session's person, or a session that acts for one, asks instead. For a `github-installations` secret, a token its minter stored with 20 minutes or less left is `upstream`, naming the token's `expires_at`: check the minter, whose next write serves again. `attempts` is how many times the broker sent the call the mint failed at, `1` to `3` ([the mint retry](#the-mint-retry)), and `0` for any other failure, such as a stored value the minter could not read or a signature Cloud KMS did not give. An `upstream` failure of a call that could be retried names fewer than `3` when the time left before the release's bound did not hold the next wait and a whole 5-second attempt after it, so the broker made no further attempt. An `anthropic-federation` exchange is sent once and never again (`attempts=1`): the identity token it carries may be good for one exchange only, so the next release mints a new one and asks again. A `tailscale-federation` exchange is sent once too (`attempts=1`), since Tailscale does not document whether it takes one projected token twice; the next release asks again with the token the file holds then. A `stored-value` failure also refuses the secret as `value-malformed`, so its grants release nothing until a value that decodes is stored. The minter refuses the value before any call, so a `stored-value` failure writes this line and refuses the secret whoever waits: a release whose caller went away meanwhile does both. A narrowing the caller got wrong is never this line: see `broker: narrowing refused`. A mint of any other class whose caller went away first, at a release or at a `google-session` grant's creation, is never this line either: a retried call it cut short is counted `cancelled` in `broker_mint_attempts_total` (a `google-session` mint makes none), the route answers `503 REQUEST_ENDED` (the line above), and nothing of the secret changes. The error never holds the stored value, a token or a value from GitHub's answer. A session's release is answered `502 MINT_FAILED` with the same error. A call through the airlock's proxy is answered `403 MINT_FAILED` with the same error, or, for the class `upstream`, `503 GRANT_UNREADABLE`, which names nothing of it. |
| `github_quota_refusal resource=… class=… observed_timestamp_seconds=… installation=… app=… request_id=…` | At WARN, once for each answer GitHub gives that refuses for a rate limit, to a call the broker makes itself or to an App operation it relays, each attempt of a retried call its own line: an App's installations listing, a mint's and a metadata read's alike, a token request, a revoke, a give-back's among them, the read of the App a Cloud KMS key version signs for, a scope token's check, and each App operation. `installation` is `app-<id>` for a call the App's JSON Web Token signs, the installation's id for one an installation's token signs, and `unknown` where the broker knows neither, as for the give-back of a value token. `app` is the id of the GitHub App whose mint the call is part of, or that an App operation runs as, and is absent where the call is part of no App's mint, as for a scope token's check. `class` follows the refusal rule Dispatch and the airlock follow too. A `429` is always a refusal, and a `403` is one unless its body's message is `Resource not accessible by integration` or `Must have admin rights`, whatever its headers say. The class is `primary` for `X-RateLimit-Remaining: 0`, else `secondary` for any `Retry-After`, else the limit the body's message names (`API rate limit exceeded` or `API rate limit already exceeded` is `primary`; `You have exceeded a secondary rate limit` or `You have triggered an abuse detection mechanism` is `secondary`), else `unclassified`, which a reader of the refusals counts as unknown. `request_id` is GitHub's, where it sent one. A body cut off, past what the broker reads of it, or longer than 64 KiB is not read, so that answer is classed from its headers alone and writes `github_quota_inspection_gap` as well; an App operation's answer cut off or past the relay limit is classed the same way. These two lines count each such answer: `broker_mint_attempts_total` counts no attempt of a metadata read's listing or of a scope token's check, and a series of it can start above 0 ([Metrics](#metrics)). |
| `airlock proxy: a grant could not be read read=<connection, enrollment, release, values or azure access placeholder> error=…` | At ERROR, for each grant read of the airlock's proxy port that did not happen: the store did not answer, or a mint's upstream did not answer or answered a `5xx`, a `408` or a rate limit. `read` names the read: `connection`, the grant behind the proxy password, read at each `CONNECT`, each plain-HTTP request, each request on a bound connection and each watch read of a grant that carried calls depend on, once for all of them ([The watch of carried calls](#the-watch-of-carried-calls)); `enrollment`, the other live grants of its enrollment that bind the host; `release`, whether the activated policy still permits release, without reading a value; `values`, the grant's values, which is the release itself; and `azure access placeholder`, the placeholder of an access token the proxy exchanged for. The command is answered `503 GRANT_UNREADABLE`, in words that name nothing of the failure, and counted `failed` ([Metrics](#metrics)), and a call the proxy carries is left alone. The proxy's grant reads of one request end 25 seconds after its handler starts, but for the read of an access token's placeholder, which comes after the exchange at the token endpoint and ends 25 seconds after that read starts; a watch's read of the grant ends 3 seconds after it starts, and its read of the values 25 seconds after it starts ([Request bounds](#request-bounds)). So a store that stalls writes this line, once for each read and not once for each carried call. A read whose command went away first writes the line below instead. |
| `airlock proxy: the caller ended before a grant could be read read=… error=…` | At INFO, in place of the line above, for a grant read whose command went away before it answered: the command closed its connection or ended its request, the last call the proxy carried for the grant ended before the watch's read answered, or the watch ended the call that the read was for. It says nothing of the store. Where the command still reads, it is answered `503 GRANT_UNREADABLE`; that answer is counted `cancelled`, not `failed` ([Metrics](#metrics)), and a carried call is left alone. A call that the watch ended is answered with why. |
| `airlock proxy: whether Dispatch holds a person could not be read person=<email> error=…` | At ERROR, for each check of the hold on the airlock's proxy port that decided nothing: Dispatch refused the broker's own account, Dispatch could not be asked and its last answer could not be read from the broker's store, the person's last not-held answer has passed its deadline, or, on a new connection or request, Dispatch holds the person by an answer the broker could not keep. A new connection or request is answered `503 HOLD_UNCHECKABLE`, counted `failed` ([Metrics](#metrics)); a carried call is ended for a passed deadline and otherwise left alone. A request's check runs under the proxy's 25-second bound on its grant reads, and a watch's check has 3 seconds ([Request bounds](#request-bounds)). A check whose command went away first writes the line below instead. |
| `airlock proxy: the caller ended before whether Dispatch holds a person could be read person=<email> error=…` | At INFO, in place of the line above, for a check of the hold whose command went away before it answered, or whose grant's last carried call ended first. It says nothing of Dispatch or of the store. The answer, and a carried call's end, are the line above's, but the answer is counted `cancelled`, not `failed` ([Metrics](#metrics)). |
| `proxy: the grant of a placeholder left after the swap could not be read error=…` | At ERROR, for a request on a bound connection that still carried a whole placeholder after the swap, whose refusal, `403 PLACEHOLDER_NOT_SWAPPED`, would name the grant that placeholder was minted for, when that read of the grant did not happen: the store did not answer, or did not answer within the read's 25 seconds. The read takes them from its own start, not the request's, since it comes after the proxy may have read the command's body, a Limited name's Slack post or an AWS call's ([Request bounds](#request-bounds)). The request is refused all the same, and its refusal line names no `placeholder_grant`. A read whose command went away first writes the line below instead. |
| `proxy: the caller ended before the grant of a placeholder left after the swap could be read error=…` | At INFO, in place of the line above, for that read when the command went away, or the watch ended the call, before it answered. It says nothing of the store. The request is refused all the same, and its refusal line names no `placeholder_grant`. |
| `broker: a stored value's trailing line ending was removed name=<NAME>` | At INFO, once for each value of a release the line-ending rule changed, so twice for one release that changed two values: both the value a session is handed and the input a minter reads pass that rule. The line carries the secret's name and no part of any value. The rule removes the trailing run of carriage returns and line feeds only where what is left is not empty and holds no line ending inside it, so a value whose last line ending is part of it is released as it is. |
| `broker: GitHub did not revoke a narrowed token it minted wider than asked; it lapses at its expiry app=… installation=… expires_at=… error=…` | At WARN, beside a `mint failed … class=upstream` line: GitHub answered a narrowed token holding more than asked, the broker refused it, and GitHub did not confirm the revoke the broker then sent. A `401` or `404` to the revoke's first attempt is GitHub refusing it and writes this line, since nothing in the revoke can have revoked a token minted moments before. A `401` or `404` to a retried attempt counts as confirmed and writes no line, since an earlier attempt may have revoked the token and lost its answer; an earlier attempt GitHub rate-limited, which revoked nothing, cannot be told apart from that. No caller got the token; GitHub honours it until `expires_at`, at most an hour. Check the broker's route to GitHub, as for the line it follows. |
| `broker: GitHub did not revoke a token minted for a check; it lapses at its expiry app=… installation=… expires_at=… error=…` | At WARN, during the check the broker makes of a GitHub profile before it opens the approval request: the check mints the token the release would mint and revokes it at once, and GitHub did not confirm that revoke, most often because the check's own time ran out first. Nobody got the token; GitHub honours it until `expires_at`, at most an hour. Check the broker's route to GitHub. |
| `broker: GitHub did not revoke a token it minted whose answer the broker could not use; it lapses at its expiry app=… installation=… error=…` | At WARN, once for each token request whose answer GitHub sent `201`, so it minted the token, and the broker could not use: cut off, larger than the broker reads, undecodable or without an expiry. The broker sent GitHub the revoke of the token the part that arrived names, under a bound of its own (10 seconds) that the caller's own deadline does not end, for a release and for a check alike, and GitHub did not confirm it. The line comes before whatever the mint does next: a release may send the request again and hand over the next token, or fail with a `mint failed … class=upstream` line, and a check is skipped. Nobody got this token; GitHub honours it for at most an hour. Check the broker's route to GitHub. |
| `broker: GitHub minted a token the broker cannot revoke, since the answer it holds does not name it; that token stays live until it lapses at its expiry app=… installation=… error=…` | At WARN, once for each token request GitHub answered `201`, so it minted a token, whose answer the broker holds does not name that token: a whole answer with no `token` member, or the part of a cut-off answer that arrived before the token. Nothing can revoke the token, and GitHub honours it, held by nobody, for at most an hour. Like the line above, it comes before a resend that may succeed, a `mint failed` line or a skipped check. An answer lost before any of it arrived writes no line, since nothing says GitHub minted. A check does not send again a token request that was sent and got no answer the broker could read whole, so it leaves at most one such token; a release sends it again, as for any failed call. A token request GitHub answered with a `5xx`, a `408` or a rate limit names no token, and a check sends it again as a release does ([the mint retry](#the-mint-retry)). |
| `broker: GitHub did not revoke a token a release minted and handed to nobody; it lapses at its expiry app=… installation=… expires_at=… error=…`, or `name=…` in place of `app=…` | At WARN: a release minted a token that it hands to nobody, so it revoked that token, and GitHub did not confirm the revoke. With `app=`, beside a `mint failed` or a `narrowing refused` line, the release of several installations failed at a later installation. With `name=`, the secret the token was minted for: the release failed after that name, at a later name of the grant (its value no longer in the store, a split the airlock refused, a stored source the policy no longer serves), at the airlock's placeholders, at its `grant.used` row, or because the grant ended (revoked, expired, its session ended or moved) while the release read its values. Nobody got the token; GitHub honours it until `expires_at`, at most an hour. Check the broker's route to GitHub. A `"value": "token"` profile of a `github-app` secret behind the airlock writes such a line only for a mint of its scope that a reread dropped while it ran and that no other release took: every other token of such a profile is the scope's, which other releases are served, and is not revoked. |
| `airlock: GitHub ended a scope's token, which the broker dropped names=…` | At INFO: GitHub answered 401 to a call the proxy carried with a scope's token of a `"value": "token"` profile, and to the broker's one check of that token (`GET /installation/repositories?per_page=1`), as after the App was uninstalled and installed again. The broker dropped the token and this pod dropped the values of the names listed, so the next call of each grant of that scope reads its grant again and is served a token minted anew. A token minted in the last ten seconds is not checked, and one a check did not drop (GitHub answered 200, or nothing that says the token ended) is not checked again for a minute. |
| `broker: narrowing refused grant=… enrollment=… name=<NAME> error=…` | At WARN, for each release whose GitHub profile names what the installation cannot serve, which the session is answered `422 PROFILE_MINT_REFUSED`: the profile's permissions, cut to what the installation holds, leave none but `metadata` of a profile that asks for more, which is refused before any token request, or GitHub answered the profile's token request 422, such as for a repository the installation does not reach; a 422 that says it is a rate limit is an upstream `mint failed` instead. Behind the airlock, the first token request is the one for the grant's first call, so GitHub's 422 comes then: the release succeeds, that call is answered `403 PROFILE_MINT_REFUSED`, and each later call that carries a placeholder of the grant in a header asks GitHub again and writes the line again. For a profile of a `github-installations` secret it is the token its minter stored: one holding a permission the profile does not name or a level above the profile's, one holding none of the profile's permissions but `metadata`, or one reaching other repositories than the profile names; the minter's permissions or repositories, or the profile, fixes it, and the other profiles of the secret are served as before. `name` is the profile's name. No value of that name was released. The caller's target or the profiles file fixes it, and so, for a cut that leaves none but `metadata`, does granting the App those permissions on the account. The secret is not at fault, so this line needs no action unless one session repeats it. |
| `broker: narrowing refused enrollment=… name=<NAME> error=…`, with no `grant=` key | The same line for a refusal the broker made before the approval request: a request that names a GitHub profile and that a person would decide is checked first, and this is what that check refused. The keys are the enrollment, the profile the refusal is about and the error. There is no `grant=` key because no grant exists: no request row was written, no record was made and nobody was asked to approve anything. The check answers `422 PROFILE_MINT_REFUSED` for three causes: the profile's permissions, cut to what the installation holds, leave none but `metadata` of a profile that asks for more; GitHub answered the profile's token request 422, such as for a repository the installation does not reach; or the App has no installation on the accounts in effect, which a release answers `502 MINT_FAILED` instead, its own answer for every refused mint. The check makes the release's own calls: it reads the App's list of installations, cuts the profile's permissions to what each installation holds, and mints the token the release would mint and revokes it at once. Where GitHub refused a scope of one account and more than one repository, the check asks again with each repository alone, to name the one GitHub refused. The caller fixes its target or the profile, as above. |
| `broker: the narrowing check was skipped enrollment=… name=… reason=… error=…` | At INFO, each time trouble, never a refusal, ended that check. `reason=` is one of ten, and each is the whole reason it ended: `the requester could not be read`; `this broker has no <type> minter` (`github-app`, `github-app-kms` or `github-installations`, the profile's source's type); `this enrollment has made more checks than its bound allows` (five at once, one more every twelve seconds, counting checks of every type, though a `github-installations` check reads the secret store and not GitHub); `the stored value could not be read` (the secret store out of reach, or refusing the broker); `the stored value is not an App id and private key the minter can read`, or, for a `github-app-kms` secret, `the stored value is not an App id and Cloud KMS key version of that App the minter can sign with`, or, for a `github-installations` secret, `the stored value is not installation tokens the minter can read`, which the secret's owner fixes by storing a new value, as they do for a release's `mint failed … class=stored-value`; `the stored installation token is within the margin of its expiry` (a `github-installations` token with 20 minutes or less left, which the minter's next write mends, so the person is asked); `the check's time ran out, or its caller went away, before GitHub answered` (the check's budget is ten seconds for the whole check and five for one mint, and a caller that goes away ends it too); `GitHub refused the App rather than the narrowing` (a 401 to the App's own token, a 403, or a 404 — the App's key, its clock or its installation, and nothing a caller mends by narrowing differently); or `GitHub's answer decided nothing about the narrowing` (a transport failure, a 5xx, a rate limit, or a signature Cloud KMS did not give). `error=` is there only where something failed, so the two reasons that need no failure carry none. `name=` is the secret the check had reached, and empty where it had reached none. The request then takes the path it took before this check existed: the person is asked, and the release makes the refusal, or, for a repository out of reach behind the airlock, the grant's first call. A request that also names a `google-session` secret and whose requester could not be read is refused instead. Nothing is wrong with the request, so one line needs no action; a run of them says GitHub, the secret store or the bounds are leaving the verdict unreached. |
| `broker: a profile's permission was left out, since the installation does not hold it name=<NAME> account=<account> permission=<entry>` | At WARN, from a release of a GitHub profile, once in each broker process when an entry starts being left out: the cut of the profile's permissions to what the installation on that account holds leaves out an entry the process has not logged for that profile and account. `permission` is the permission alone, such as `issues`, where the installation holds none of it, or the permission and the level the profile asks for, such as `contents:write`, where the installation holds a lower level, which the token holds in its place. The releases after it that leave the same entry out write nothing, until the line below ends it, and a broker process that starts writes it again at its first release that leaves the entry out. The token was released without what the line names. Every release's answer names the entries its cut left out in `github_left_out`, by profile and then by account, `{"<NAME>": {"<account>": ["<entry>", …]}}`, a field present only where a cut left something out, whether or not that release wrote this line. The App's owner grants the permission on that account, or the profiles file stops asking for it. |
| `broker: a profile's permission is no longer left out name=<NAME> account=<account> permission=<entry>` | At INFO, once, when an entry the line above named stops being left out: the cut of a release or of the airlock proxy's mint for that account no longer leaves the entry out, since the installation holds it now or the profile no longer asks for it. A release behind the airlock mints nothing and makes the same cut from the App's installations listing. A release that selects no installation of the account changes nothing of its entries, and a release that asks for less than the profile, as a read-only `github_app` field does ([Earlier clients' github_app field](#earlier-clients-github_app-field)), says nothing of an entry it did not ask for. A release that leaves the entry out again writes the line above again. |
| `broker: grant log …` | At INFO, once for each request decision, each `request.judged` row and each grant end. Every line carries the event's `kind`, its `actor`, whichever of the enrollment, request and grant ids the row names, and `raw`, the audit row's own detail; it carries no audit id and no timestamp, since the line is written once the row has committed and the log keeps its own time. The rest is what the writer of that line had in hand, which differs by line: a `request.created` line adds the session and its person, the service the broker verified (`service`), for a request that names a `google-session` secret the service its runtime proved (`google_session_service`, by which the secret's list can admit a person who acts for no service), the service the session's credential claims (`claimed_service`), the secrets and how each was decided, the state, the approver, the lifetime, the reason and the detail, whose `raw` holds the request's target (`target`, empty for none), its GitHub narrowing (`github_narrowing`, null for none) and, for a request that waits for a decision, its deadline (`pending_expires_at`); a `request.granted` or `request.denied` line adds the session and its person, the claimed service, the state, the approver, who decided, the lifetime, the reason and the detail, and neither the verified service nor the secrets; a `request.created`, `request.granted` or `request.denied` line written under a committed policy revision also carries that revision (`policy_revision`, an exact decimal string, in the line and in its `raw`); a `request.cancelled` or `request.expired` line adds the state, the detail and, for a cancel, who decided; a `request.judged` line, written for every judge run that reached a verdict, its hand-overs to a person and its failed checks included, adds the session and its person, the claimed service, and the grant where the verdict granted one; a `grant.revoked` or `grant.withheld` line adds nothing more, except the session's person when a person's revoke ended it. A reader joins a line to its request's own `request.created` line by `request_id` for the rest, or reads that row from `GET /v1/grant-log`, which joins the tables and holds every field. The line lets a deployment read a closed period's decisions without the database ([the audit record](/legion/broker/concepts/#the-audit-record)). The line shows a stored session name that fails the session rule as a Go-quoted ASCII string; `GET /v1/grant-log` still shows the name as stored. A release (`grant.used`) writes the line below instead, and an enrollment row writes none. |
| `broker: a pending request's record is signed for another broker address; it is ended, and its session's new request replaces it request=… record_id=… new_request=… enrollment=…` | At INFO after the broker commits the cancellation of a pending request signed for another broker address. The same session asked this broker for an overlapping name. `request` and `record_id` name the cancelled request and its record. `new_request` names the request that answered the new ask, including a reused grant's request. It is empty if the enrollment cap prevented a new request. `enrollment` names the caller's enrollment. |
| `broker: a grant's approval chain does not verify; it releases nothing grant=… record_id=… enrollment=… at=<values, airlock or reuse> reason=…` | At WARN, each time a release finds that a grant's whole approval chain no longer verifies. `at` says where: `values`, the session's own release, answered `403 GRANT_CHAIN_INVALID`; `airlock`, the airlock proxy's read of the values it swaps in, which the proxy answers the same; or `reuse`, the broker's check of a live grant it would hand back to a new request for the same names, which passes that grant over for the next newest and, with none left, asks afresh. `grant` is the grant, `record_id` the record its chain rests on, `enrollment` the enrollment that holds it, and `reason` the refusal's text, which names the link that failed. Most often that is `aud does not match`: the grant's record was signed for another `BROKER_PUBLIC_URL`, by a broker at another address that shares this database or by this broker before its public URL changed, and the grant's session, which asks here now, still holds it. A database failure during the check writes no such line, and the line holds no secret value, no token and no request object. |
| `group members read group=<address> members=<n> result=<result>` | At INFO with `result=ok`, and at WARN otherwise: one line for each read of a group a served secret names, when a five-minute read of the namespace first names the group and once an hour after that ([A group's secret](/legion/broker/concepts/#a-groups-secret)). `members` is how many members the broker holds for the group after the read, since a failed read keeps the last good read's members. `result` names what refused a read: `no directory account` (`BROKER_DIRECTORY_ACCOUNT` is unset), `the token mint for <account> answered <code> …` with IAM's status and reason (`IAM_PERMISSION_DENIED` where the broker's identity holds no Token Creator on the reader account), or `the Directory answered <code> …` with Google's status and reason (where the reader account holds no Groups Reader role, among other causes). A group whose last `result=ok` line is more than 2 hours old admits nobody. |
| `group members set by=group-sync revision=<n> changed=<bool> groups=<n> members=<n> added=<n> removed=<n> as_of=<time>` | At INFO: one line for each set a sync wrote at `PUT /v1/groups` ([What to run](#what-to-run)). `revision` moves only where the set changed; `added` and `removed` count the memberships the write added and took away. No decision reads that set yet, so the line says nothing about who a group admits. |
| `group members refused by=group-sync as_of=<time> held_as_of=<time> age=<duration>` | At WARN: a set no newer than the one the broker holds, refused `409 GROUPS_OUTDATED`, with how old it was. A `400` or `413` refusal logs no line. |
| `group members: listening for every process's writes channel=broker_group_members revision=<n>` | At INFO, each time a broker process's listen connection is made and its catch-up has read the stored set: from then on, a write that another process makes reaches this one by its notification. `revision` is the revision this process holds. |
| `group members: the stored set could not be read at start; the listener reads it again error=…` | At WARN, once at start, when the first read of the stored set fails. The broker starts all the same, since no decision reads the set; the listener's catch-up reads it again, and until then `broker_group_members_age_seconds` is `NaN`. |
| `group members: a catch-up with the store failed error=…` | At WARN, when a catch-up after a listen connection or a notification cannot read the stored set. The process keeps the set it held, and the next connection or notification reads it again. |
| `group approval lapsed grant=… record_id=… secret=<NAME>,… decider=<login> group=<address> reason="decider is not a member now" at=<values, airlock or reuse>` | At WARN, each time a release or a reuse refuses a grant that a member of a group approver decided, because the group does not admit that member now. Where the group is stale or was never read, it is a lapsed grant: the session is answered `GRANT_NOT_LIVE`, and no other line is written. Where the group was read in the last 2 hours and does not list the member, the approval chain is broken: `broker: a grant's approval chain does not verify` is written beside this line, and the session is answered `403 GRANT_CHAIN_INVALID`. `at` says where, as on that line. |
| `broker: released a grant grant=… request=… enrollment=… names=[<NAME> …] reason=<reason> call_reason=<reason> command=[<argument> …]` | At INFO, once for each release of a grant, after its `grant.used` audit row is written: what each grant was spent on, and why. `reason` is the reason the grant's request gave. A session's release adds `call_reason`, the `--reason` its own call gave, where that differs from the grant's: a session that asks again for secrets it holds a live grant of gets that grant back, and its new reason is in no request. The broker drops the characters a request's reason may not hold and cuts it to 400 characters. A session's release also adds `command`, the argument vector the `agent-secrets NAME -- <command>` form said the release starts: its first 32 arguments, each cut to 256 bytes. What the cut of a GitHub profile's permissions left out is not in this line: each entry has a line of its own (`broker: a profile's permission was left out …`, above). In the cut command the broker replaces with `[redacted]` each secret it can name: each value of eight bytes or more that the release handed out, each string of eight bytes or more inside a stored JSON value, each token inside a document a minter made, each placeholder of a name the airlock holds back, and every GitHub token, AWS access key id, Google OAuth access token, Slack token of any `xox` prefix, Tailscale or Anthropic key or token, Dispatch agent token (`dsp_`), PEM private key and signed JWT that starts with `eyJ`, wherever it came from; an argument the cut ended loses any end that starts one of them, and with it other base64 text that starts with `eyJ` and runs to the cut. **A secret of no such kind — a value from another store, a password typed in, a value shorter than eight bytes — is logged as the session typed it, so pass secrets in the command's environment, as the exec form does, and never on its command line.** `call_reason` and `command` are the session's own word, which the broker records and does not check, and a client from before the fields names neither, which logs an empty `command`. The airlock proxy's release of a grant writes `airlock=true` in their place, since it starts no command. The `grant.used` row's `detail` holds the same fields, and `GET /v1/grant-log` answers that detail to every account with the power to read the grant log. While a client of this version meets a broker from before these fields, that broker refuses each release once with `400 INVALID_NARROWING` naming the unknown field, and the client sends it again without them: the older broker writes a `broker: answer refused … code=INVALID_NARROWING` line and counts `broker_answers_total{outcome="refused",code="INVALID_NARROWING"}` for each, which is expected until the broker is rolled. |
| `broker: an enrollment took a session name from the account paired with its own session=<session> from=<principal> to=<principal> enrollment=<id>` | At WARN, once the enrollment has committed: a pod of an account `BROKER_SESSION_ACCOUNT_PAIRS` pairs with the name's holder enrolled under that name while the holder's claim on it had not run out (90 days past its last lease or token), and took the name. `from` is the holder and `to` the enrolling pod's account, each a principal, `account:` and the service account. Where a login of the same account enrolled both pods, the enrollment also took what the holder's enrollments of that name held: their grants, pending requests and withheld names ([Concepts](/legion/broker/concepts/#requests-and-grants)). The line alone does not say that anything moved: where another daemon's login enrolled the new pod, the line is written and nothing moves, and the old enrollment keeps what it holds, dormant, until `BROKER_SESSION_CARRY_SECONDS` runs out or a pod its own daemon's login enrols takes it. It is expected while a deployment moves its pods to another account; outside such a move it is a pod of one account of a pair taking a session of the other's. |
| `broker: the token exchange took a session name from the account paired with its own session=<session> from=<principal> to=<principal>` | At WARN, once the exchange has committed: the same take, made by a token exchange rather than an enrollment, a pod's or a pane's whose machine the pair names. A pod's next enrollment under the name takes what the holder's enrollments of it hold that a login of the same account enrolled, and nothing where another daemon's login enrols it. |
| `broker: the token exchange took a session name for a pane from another machine of the pane's person session=<session> from=<principal> to=<principal>` | At INFO, once the exchange has committed: a pane's trade (`urn:envoy:params:oauth:token-type:pane-session`) took the name from `from`, another machine that last claimed the name through a pane's trade, since the name belongs to the person the pane's machine `to` acts for (the person the name's registration records or, where it records none, the one its first machine's entry names now, whatever `from`'s entry names now) and `to`'s live registration of the name admitted the trade (`BROKER_PANE_REGISTRARS` under [What to run](#what-to-run)). Only the name claim changes. The panes of two machines of one person that trade under one name in turn write this line at each turn. A name `from` holds through any other trade, its pods' among them, is never taken this way. |
| `broker: the token exchange handed a session name over as BROKER_SESSION_HANDOVERS declares session=<session> from=<principal> to=<principal> registrar=<account>` | At INFO, only after the exchange commits a declared handover of a retained name. `from` is the replaced holder, `to` is the destination principal, and `registrar` is the ServiceAccount subject whose registration the exchange proved. Only the name claim changes. No grant, request, login or withheld name moves, and later trades by the same account write no second handover line. |
| `broker: the token exchange refused a declared session handover: the name's holder is not the one BROKER_SESSION_HANDOVERS declares session=<session> declared_from=<principal> holder=<principal> to=<principal> registrar=<account>` | At WARN, when the destination and proved registrar match a declaration but the locked name claim refuses the take because its holder is not `from`. `declared_from` is the configured holder and `holder` is the actual holder read under the row lock. These principals stay in the operator log. The caller gets the held-name `invalid_grant` response, which names the holder by its kind alone (a pod's holder as a Kubernetes service account's pods), and no name or token changes. |
| `broker: the token exchange wrote under a session name with the key of its holder's own enrollment of it session=<session> holder=<principal> principal=<principal> enrollment=<id>` | At INFO, once for each such trade after it commits: a machine's own trade whose token names no person and no project, with a DPoP proof signed with the key of `holder`'s own live session enrollment `enrollment` of the name, was answered a token under it, though `holder` holds the name and the trade decided `principal`. A person's agent box trading its machine's identity under its session's name writes this line at each renewal of its token. The name stays `holder`'s, and the token names `principal` and its fleet, and is held at every introspection to the Dispatch hold of `holder` or, where `holder` is a machine, of the person it acts for ([Concepts](/legion/broker/concepts/#requests-and-grants)). The key alone is the credential: `principal` may be any listed machine whose entry names no person, so a line whose `principal` is not the box's own machine names a key used from elsewhere. |
| `broker: the token exchange offered no enrolled key's write under a session name whose holder Dispatch holds session=<session> holder=<principal> person=<email> principal=<principal> enrollment=<id>` | At WARN: a machine's trade proved with the key of `holder`'s live session enrollment `enrollment` of the name asked to write under it while Dispatch holds `person`: the person who is `holder`, or the one that `holder`, a machine, acts for. The rule was not offered, so the trade met the ordinary claim, which refuses a live name with the held-name `invalid_grant` naming the holder by its kind alone. A trade without that key asks Dispatch nothing and writes no line. It stops once Dispatch serves the person again, or once the box stops trading. |
| `broker: a token request asked for the word member and gets none, so its session counts as limited session=<session> reason=<reason>` | At INFO, once for each such trade: the token request carried `envoy_member=true`, and the broker cannot say whether the session's person is a full or a limited member. So the token's rights are without the word, and the session gets what a limited member's gets. `reason` is one of three: the token is an actor's, whose renewal cannot ask for the word; the name of the session belongs to a machine that no exchange entry lists, so nobody can tell whom it acts for; or the broker has neither `BROKER_PROJECT_ACCESS_URL` nor a Workspace domain (`BROKER_SIGNIN_DOMAIN`). For the second, list that machine again in `BROKER_VM_SERVICES`, and in `BROKER_VM_EXCHANGE_ACCOUNTS` where it acts for a person. |
| `broker: the assignee of a Legion pod's issue could not be read; its request is listed for everyone issue=… enrollment=… error=… bound_reached=…` | At WARN, once for a Legion worker pod's request for a shared secret whose issue's assignee the broker could not read. A read can fail because the issue is private, the broker could not read the requester, or Dispatch refused the request or took longer than three seconds (`bound_reached=true`). Use `envoy-broker judge-dispatch-check` with a public fixture to check the credential and Dispatch connection. |
| `an approver's list leaves out a row whose project Dispatch could not be asked about; it is listed again once Dispatch answers list=<pending or grants> record=… grant=… error=…` | At WARN: a reader's own Inbox or Settings list left out a row of a private project, or one whose reason names an issue, because Dispatch did not answer whether the reader may see it (`grant` appears on the grants list only), or because the broker's own read of it panicked (the ERROR line below). The row is listed again once Dispatch answers. Written at most once every 30 seconds for each row, however often the list is read. |
| `requests: a read of whose request this is panicked, and the row it was read for fails closed error=… stack=…` | At ERROR: a read of whether a person may see a request or a grant panicked, a defect in the broker. The read's row fails closed: a list leaves it out, with the WARN line above, or the one below for a request whose responsible person is someone else, and goes on; a decision or a record's page answers as though Dispatch could not be asked. `stack` is the stack of the goroutine that panicked; report the line with it. |
| `an approver's list leaves out a row whose responsible person is someone else, since Dispatch could not be asked whether the row belongs there too; it belongs there only where that person may not see it list=pending record=… responsible=<email> error=…` | At WARN: a pending request whose responsible person is someone else, read to see whether it waits on this list because that person may not see it, could not be read, since Dispatch did not answer. `responsible` names that person. While Dispatch does not answer, a request that person may not see waits on no list, so these lines name the requests to look up. Written at most once every 30 seconds for each request. |
| `an approver's list leaves out, unread, rows whose responsible person is someone else, since its time for reading them ran out; each belongs there only where that person may not see it list=pending reader=<email> rows=<n> bound=2s error=…` | At WARN, once for a list: its two seconds for other people's requests ran out before it read `rows` of them, so it left them out unread. Each belongs on it only where its responsible person may not see it. The reader's own rows are never cut by this clock. Written at most once every 30 seconds for each reader. |
| `an approver's list leaves out every row it holds the person as an approver of, a secret request, a grant or a service's machine login, since Dispatch could not say whether the person is a restricted member; they are listed again once Dispatch answers list=<pending or grants> person=<email> error=…` | At WARN: a person's Inbox or Live grants left out every row it holds them as an approver of, every grant of a session that does not act for them, and every service's machine login an older broker opened, because Dispatch did not answer what kind of member the person is, refused the broker's own account, or answered a kind this broker does not know (`error` says which). A restricted member is no approver of any of them, so the list fails closed for that read alone; the person's own machine logins and own sessions' grants stay on it. Written at most once every 30 seconds for each person, however often the list is read. |
| `broker: a revoke as the grant's approver goes ahead though Dispatch could not say whether the person is a restricted member; a revoke only takes access away person=<email> error=…` | At WARN: a person ended a grant that names them as its approver while Dispatch did not answer what kind of member they are (a timeout, the 2 seconds the broker waits for it included, a failed connection, a `408` or a `429` whatever its body names, a gateway's `502`, `503` or `504`, Dispatch's own `DATABASE_UNAVAILABLE`, `DATABASE_BUSY` or `OIDC_ISSUER_UNAVAILABLE`, or a `500` that names no code or names `INTERNAL`, which is how Dispatch answers while its database fails). On no answer only the grant's named approver ends it through the broker as an approver: a revoke only takes access away, so it goes ahead. The revoke's `grant.revoked` audit row carries `member_kind_unchecked: true`, which no other revoke's row carries, so an access review reads the same from `GET /v1/grant-log`. Every revoke through a group or as anyone then, whatever session holds the grant, and every revoke while Dispatch answers what the broker cannot read (a refused account, a kind this broker does not know, a `500` naming another code, another status or code, a body that does not decode, a certificate that does not verify, a name that does not resolve), is refused `503 MEMBER_KIND_UNCHECKABLE` instead and writes no line; so is a revoke whose caller hung up while the broker asked, and one whose caller hung up after it is `503 REQUEST_ENDED`, also with no line. A grant on a person's session is still ended by that person as its operator, asking Dispatch nothing. A grant on a session that acts for no person (a service's pod, a person's pod `BROKER_POD_OPERATORS` no longer maps, or a machine's own session) nobody but its named approver ends through the broker until Dispatch answers; what remains meanwhile is cluster access: delete the pod. A run of these lines for a person Dispatch calls a restricted member means they ended grants that name them, which they would be refused once Dispatch answers. |
| `broker: a machine-login route holds the person to their own logins, since Dispatch could not say whether the person is a restricted member route=<list or revoke> person=<email> error=…` | At WARN, at most once a minute for each person: Dispatch's machine-login page listed, or revoked, a machine login while Dispatch did not answer what kind of member the person is, or answered what the broker cannot read. The broker then holds the person to their own machines' and pods' logins, as it holds a restricted member: they still list and end those, and a service's login is off their list and `404 NOT_FOUND` to their revoke until Dispatch answers. What remains meanwhile for a service's login is cluster access: delete the service's pods, or remove its account from `BROKER_SERVICE_LOGINS` and redeploy the broker. |
| `approval page: Dispatch could not say whether the person may decide secret requests login=<email> error=…` | At WARN: the broker's approval page answered `503`, showing no request, because Dispatch did not say what kind of member the signed-in person is within the 2 seconds the page waits for it. It shows requests again once Dispatch answers. |
| `broker sweeper: ended an enrollment whose lease lapsed enrollment_id=… kind=… runtime_id=… slot=… lease_expired_at=… grants_revoked=… requests_cancelled=… left_dormant=… handed_to=…` | A session stopped renewing (a pod that is gone, a box whose `agent-secrets renew` stopped) while a broker was serving; the sweep ended it, revoking its grants and cancelling its pending requests. `left_dormant=true` says it left them for the session's next enrollment instead, and a non-empty `handed_to` that it handed them to that enrollment, a running pod of the same Legion claim ([Concepts](/legion/broker/concepts/#requests-and-grants)). A lease that ran out while no broker was serving is not ended ([when no broker is serving](/legion/broker/concepts/#when-no-broker-is-serving)). |
| `broker sweeper: end lapsed enrollments sweep=lapsed-enrollments error=…`, and the failure lines of the ten other sweeps | At WARN, when one of the eleven sweeps the sweeper runs every `BROKER_SWEEP_SECONDS` fails after its run before did not. That sweep logs nothing more until it succeeds, which writes `broker sweeper: a sweep that failed succeeded again`, so a database that stays away for an hour is two lines for each sweep and not one for each run. Each sweep's line has its own message and `sweep`: `broker sweeper: end lapsed enrollments` (`lapsed-enrollments`), `broker sweeper: end dormant enrollments` (`dormant-enrollments`), `broker sweeper: expire or deny pending requests` (`pending-requests`: the expiry of overdue requests and, with `BROKER_SIGNIN=off` and at the committed policy head, the denial of the rest), `broker sweeper: expire pending machine logins` (`pending-machine-logins`), `broker sweeper: delete spent OAuth state` (`spent-oauth-state`: also when the database cannot keep what an expired token was issued for, an error that names `oauth_token_facts`; no such token is deleted until it can), `broker sweeper: retire unused issuer keys` (`retire-issuer-keys`), `broker sweeper: delete expired browser sessions` (`expired-browser-sessions`), `broker sweeper: delete the placeholders of grants that have ended` (`ended-grant-placeholders`), `broker sweeper: delete expired Google service account token records` (`expired-google-tokens`), `broker sweeper: delete the ordinary grade observations that no reader can use` (`ordinary-grade-observations`) and `broker sweeper: send the wakes that sessions are owed` (`owed-wakes`: the notices of expired and denied requests, whose failure names the first session and request it could not tell). A sweep the broker's shutdown cuts short logs nothing. |
| `broker sweeper: a sweep that failed succeeded again sweep=<sweep>` | At INFO: the first run of that sweep that succeeds after its failure line. `sweep` names it as that line did. After a send that failed, `owed-wakes` writes it once a later notice is stored: a run with no notice due shows nothing about the path, and writes nothing. |
| `broker sweeper: denied no pending request, since this pod is behind the committed policy head; they are left to the pods at the head requests=<n> detail=…` | At INFO, from a pod with `BROKER_SIGNIN=off`, once for each sweep that found `requests` pending requests to deny while this pod's policy is behind the committed head, or of a profile generation or configuration that cannot reach it ([The revision fence](#the-revision-fence)); `detail` is the head check's answer. That sweep's denial wrote nothing, took no policy load and added no failure of `pending-requests`. The requests stay pending: a pod at the head with `BROKER_SIGNIN=off` denies them at its sweep, and one with sign-in on lists them for their approvers. Through a roll to sign-in on, a pod of the old setting logs it at each sweep that finds a pending request to deny, until it stops ([A broker that signs nobody in](#a-broker-that-signs-nobody-in)). |
| `broker: gave back the time no broker was serving to every lease still running when the last broker served gap=… last_serving_at=… enrollments=…` | At INFO, on the first beat after more than three sweeps in which no broker beat: every broker process was down, or none could reach the database. Each enrollment not revoked whose lease was still running at `last_serving_at` had its lease moved on by `gap`, but no further than `BROKER_LEASE_SECONDS` from now; `enrollments` counts them. Their sessions renew as before. |
| `broker: the serving clock could not beat; it retries every interval and logs again once it beats error=… timed_out=…` | At WARN: this process could not record its beat, usually because the database is out of reach. A beat may take at most one `BROKER_SWEEP_SECONDS`; `timed_out=true` says it ran out of that (its deadline, or a lock or statement past it), as when another transaction holds this process's row, while the other brokers go on beating. It retries every `BROKER_SWEEP_SECONDS` and logs `broker: the serving clock beats again` once it does. |
| `broker reread rate replicas=<n> every=<interval> burst=10` | At INFO, at this pod's first beat of the serving clock and then each time the number of pods it counts changes: the limits it now serves `POST /v1/secrets/{name}/reread` at. `every` is how often the broker-wide bucket takes one reread back, and an address's own bucket takes one back every twice that. A pod that has not beaten yet serves at the two-pod rate ([Running more than one pod](#running-more-than-one-pod)). |
| `broker reread rate above the replica count this sizing supports replicas=<n> every=<interval> store_reads_at_burst=<reads>` | At WARN, beside the line above when a pod counts more than four: the rate is derived the same way, but the burst of 10 is not divided, so a burst at that count reads the secret store `store_reads_at_burst` times at once, which this sizing was not chosen for. A pod logs it once, when its own count first goes above four, and again only if that count changes while it stays above four. A fleet that stays larger has outgrown the budget `limits.go` divides, which is where to change it. |
| `broker: pod enrollment renewed without its projected token enrollment=… pod_uid=… slot=…` | At WARN: a pod enrollment renewed without its token, and no enrollment naming its pod UID has ever renewed with one, so the broker accepted it; for that pod a token copied out of it still keeps an enrollment alive. It is expected from a pod on a worker image whose `agent-secrets renew` predates `--pod-token-file`. A pod on the current image sends its token from its first renewal, so a line naming such a pod means a holder of an enrollment key for it is renewing outside the cluster before the pod's own first token renewal. List pod images below and replace an older-image pod. If its pod UID is absent or every image is current, end the login that made the line's enrollment, which ends every enrollment it made, once its `subject` shows whether it is a Legion daemon's ([the renew token check](#the-renew-token-check) gives the query and both ways to end it); never pick a machine-login row by its machine name. |
| `broker: pod enrollment renewal refused: projected token required enrollment=…` | At WARN: a pod enrollment renewed without its token after an enrollment naming the same pod UID, this one or another, had renewed with one, and was refused. One cause is someone holding its key, possibly enrolled under another machine login with a token copied out of the pod, renewing outside the cluster. The other is an old-image pod refused because someone else marked its UID first: whoever holds an unexpired copy of an old-image pod's token and a launcher credential that enrolls pods can enroll a key of their own on that UID and renew it with the copy, which marks the UID, and from then on the real old-image pod, whose renewer sends no token, is refused here until its lease lapses. That is weaker than what the copy already allowed, which was to enroll and renew as the pod. The refused enrollment's pod UID names the pod: list pod images (below). If that pod runs an older image, the copy's rows are the marked rows of that pod UID: end each one's login once its `subject` shows whether it is a Legion daemon's ([the renew token check](#the-renew-token-check)), never picking a machine-login row by its machine name, and replace the pod with a current image. Otherwise the copy is the line's own enrollment, as that section says. A current-image renewer that cannot read its token file sends nothing at all, so the broker logs nothing for it; `agent-secrets renew` prints `ERROR: enrollment <id> cannot read its pod token` instead, which the worker shim relays into the pod's log. Its lease and grants end one `BROKER_LEASE_SECONDS` after its last valid renewal. |
| `broker: machine session renewal refused: its machine login has ended enrollment=…` | At WARN: a machine's own session asked to renew while the launcher credential its Google identity token minted was no longer live — revoked, past the hour's expiry that token gave it, or its account no longer listed for its service in `BROKER_VM_SERVICES`. The renewal is answered `401 ENROLLMENT_NOT_LIVE` and the session lapses within one `BROKER_LEASE_SECONDS`. It is expected after a fleet is taken out of the settings and after a machine stops trading. A line for a machine that is still running and still listed means something holding that session's key is renewing after its box's login has ended, which is what this refusal is for: see [a copied machine token](#a-copied-machine-token). |
| `broker: sign-in session renewal refused: its sign-in credential has ended enrollment=…` | At WARN: a session enrolled under a person's sign-in on a machine asked to renew while the launcher credential that sign-in holds there was no longer live — revoked, past the expiry the person's last traded Google identity token gave it, or the machine's account no longer listed for its service in `BROKER_VM_SERVICES`. The renewal is answered `401 ENROLLMENT_NOT_LIVE` ("the sign-in that enrolled this session has ended") and the session lapses within one `BROKER_LEASE_SECONDS`. It is expected for a person who can no longer be traded (a suspended or deleted Google account, a grant revoked at Google), after a fleet is taken out of the settings, and on a machine whose sign-in client is not set. For a person still employed on a machine still listed, it means that machine stopped trading the sign-in. An `agent-secrets-helper` from before this rule trades only when it enrols. A plain `agent-secrets renew` (without `--sign-in` or `--pod-token-file`) renews the enrollment and never trades when the sign-in is the first source of its chain, in every release before the first one that holds its refusal; from that release on, it refuses the sign-in. A client that cannot reach the broker or Google also cannot trade ([Holding a sign-in's sessions to its credential](#holding-a-sign-ins-sessions-to-its-credential)). |
| `broker: a person's pod acts for nobody now; its calls are refused as not live enrollment=… person=… namespace=… reason=…` | At WARN, at each signed call of a person's pod of a role namespace whose proof key matched and that a fresh read of its namespace's roster group no longer admits: its renewal is answered `401 ENROLLMENT_NOT_LIVE` and any other call `PROOF_INVALID`, both of which say only that the enrollment is not live, and both final: `agent-secrets renew` stops. `reason` names the group, the namespace and the person. The pod's grants are not ended, and the airlock carries none of them. A group with no read two hours old or newer writes no such line: its calls are answered `503 ROSTER_UNAVAILABLE` with `Retry-After`, logged as an unavailable answer, and the renewer retries. |
| `broker draining drain=<drain>` | SIGTERM or SIGINT: from here on `GET /healthz` answers `503 SHUTTING_DOWN` while every other route is served and the listener stays open, for `BROKER_DRAIN_SECONDS`. A second signal ends the wait at once, logged as `broker: a second signal ended the drain early`. |
| `broker shutting down` | The drain is over: the broker stops accepting, and the requests still in flight get 60 seconds to finish. That is the server's own `WriteTimeout` — the 45-second request deadline plus the 15 seconds a handler needs to write its answer — because it is the longest exchange the broker allows a request past its headers: one admitted in the drain's last instant still gets its whole deadline. Shutdown closes idle connections at once, and one that has gone five seconds without sending its headers counts as idle, so the budget covers the requests in flight rather than every connection open. |
| `broker: listening for the other pods' secret rereads channel=…` | The reread fan-out's receiving half has its `LISTEN` connection. The boot waits up to five seconds for this line before it binds, so on a healthy pod it comes just before `broker listening`; after that it reappears on every redial. |
| `broker: a Postgres listener has no connection; redialing channels=… error=… attempt=… wait_ms=…` | At WARN, from `pglisten`: this pod has lost its `LISTEN` connection and is redialing with a backoff that reaches thirty seconds. **A pod logging this is outside the fan-out for every name** — losing the `LISTEN` does not by itself fail readiness, so the pod can go on passing `/healthz` and serving the whole time while a retag another pod rereads does not reach it until its own five-minute reload. It often does fail readiness at the same time, since `/healthz` pings Postgres and a database the pod cannot reach is the commonest reason the `LISTEN` went: a 200 beside this line is the case to worry about, not the normal one. It is not the only way a pod falls outside: the three rows below leave one behind for at least one name, and of the four only `the other pods were not told to reread a secret` and `a notification's reread of a secret did not run` can be matched to a secret. Repeating lines mean the database is not carrying `LISTEN` sessions for this pod; one or two around a failover are expected. |
| `broker: binding before the reread listener has had an answer waited=5s` | At WARN: the boot's five-second wait for that `LISTEN` ran out, so this pod began serving before it could hear its peers. It serves normally and the listener keeps redialing; what it loses is the notifications sent in the gap, with its own five-minute reload as the backstop. A pod that logs this takes no catch-up load either, there being no subscription to order a read after. |
| `broker: serving without the boot's catch-up policy load, so a retag another pod served while this one was starting may not be in force here until its five-minute reload error=…` | At WARN: once its `LISTEN` is in place a booting pod reads the namespace a second time, so that a retag a peer served while it was still loading is in force before it binds. That read failed. The pod serves what its first load gave it and catches up at its five-minute reload; the first load succeeded, so this is never a pod with no policy at all. |
| `broker: the other pods were not told to reread a secret secret=… error=…` | At WARN, **not a failed request**: the reread this pod was asked for read the secret's tags and answered a session 200, or `503 REQUEST_ENDED` when its request ended during the value read alone, or ran after the `202` a call with no proof is answered, and only the Postgres `NOTIFY` that tells the other pods failed. The retag is in force here and reaches the others at their own next reload. |
| `broker: a notification's reread of a secret did not run secret=… sender=… error=…` | At WARN, on no request at all: another pod told this one to reread a secret and the reread failed. This pod goes on serving the tags it last read until its own five-minute reload. |
| `broker: reread a secret a peer fanned out secret=… sender=… cause=fan-out` | At INFO, on no request at all: another pod told this one to reread a secret, and the reread ran. It is written for a name the policy refuses, or that the store does not hold, as well, since the reread ran all the same. A reread asked of this pod through `POST /v1/secrets/{name}/reread`, and its own five-minute reload, write no line when they run, so this line is how to tell the reads a peer fanned out to this pod from its own; each reread counts as a `describe` in `broker_policy_store_reads_total` ([Metrics](#metrics)). It says the reread ran, not which tags it read: on Secret Manager a reread can succeed while still reading the old tags. |
| `broker: policy revision identity=<RFC 8785 object>` | At INFO, when a pod first adopts a committed policy revision and each time its revision changes, never for a later validation of the same revision. `identity` is the head identity of [The committed policy head](#the-committed-policy-head) as one string, its validation pair the one in force at the adoption; copy it whole into the file `envoy-broker policy-head --against` reads. `broker_policy_revision` holds the same revision ([Metrics](#metrics)). |
| `broker: policy head moved during load error=…` | At INFO, from the five-minute reload: the committed head moved after this load began listing, so this load committed nothing and the pod adopts the head at its catch-up or next load. It is no store failure, and the reload writes no `agent secret policy load failed; previous policy kept` line for it. |
| `broker: reread secret deferred until the policy catches up name=… error=…` | At WARN, after `POST /v1/secrets/{name}/reread` answered `202`: the reread found this pod behind the committed head and could not adopt the head in this call, because its profile generation or configuration cannot reach the head or the head moved again during its catch-up load, so it changed nothing. The pod adopts the head at its next load that can reach it. |
| `broker: <operation>: the policy is behind the committed revision error=…` | At WARN, with each `503 POLICY_STALE` the API answers, and each `500 INTERNAL` it answers for the same reason on a route that does not name that code, and each `503 temporarily_unavailable` of an OAuth route for it, whose operation is `OAuth request` ([The revision fence](#the-revision-fence)): the pod was still behind the head after its one catch-up load. The judge writes its own lines for an approval or a refusal it did not apply for this reason, and the request then waits for its person. |
| `broker: policy request completed route=<route> outcome=<answered or refused> code=<code> policy_revision=<n> generation=<n> process=<id> pod=<pod> started_at=<time> started_policy_revision=<n> number=<n>`, with `request_id=<id>` where the answer has one and `cut=<code>` where the broker ended the call | At INFO, once for each answer a policy decision, a reuse, a grant's end or a release can change, on the API port, the edge (its token requests) and the airlock's ports: the line to count completed requests and `POLICY_STALE` refusals by during an activation ([The revision fence](#the-revision-fence)). `code` is the code of the answer, but for one case: a refusal made because the pod could not use the committed policy names `POLICY_STALE` here also where the route answered `INTERNAL` or `temporarily_unavailable`. `policy_revision` is empty for a refusal made before the policy was read, for a `POLICY_STALE` refusal, and where the pod's policy moved while the answer was being decided, which includes the request that switches a pod; `started_policy_revision` is the revision the pod published when the request started. `number` counts the lines of one process from 1, over all its ports, with no gap, so a missing number is a line that was lost; two lines can appear out of order. The count includes each `airlock proxy: a tunnel or plain request the policy no longer carries` line. `cut` is the code of the refusal for which the broker ended a call it was already carrying, and `outcome` is then of the answer that call had begun with. A tunnel's line is written as the tunnel opens, so it never has a `cut`: the line of the tunnel's end says it. It carries no secret value. |
| `broker: policy requests ended process=<id> pod=<pod> last_number=<n> all_ended=<bool>` | At INFO, once at a clean stop, after the pod's ports have closed. `last_number` is the last `number` that a line of the process has, 0 where none has one. `all_ended=false` says a handler still ran, or the line of a tunnel's end was still to be written, when the stop's time was up, so a later line can follow and what that handler answered is unknown. A process that was killed writes no such line. |
| `broker: a process of this pod left its policy_replicas row and has exited; the row is taken off process=<id> pod=<pod>` | At INFO, from a pod whose container restarted after a crash: the file lock of the process before it is free, so that process has exited, and its row no longer blocks an activation ([The revision fence](#the-revision-fence)). |
| `broker: a process of this pod left its policy_replicas row, and nothing proves that it has exited; the row blocks an activation process=<id> pod=<pod> lock_held=<bool> error=…` | At WARN, once for each such row. With `lock_held=true` that process still runs. Otherwise `error` says why its lock proves nothing: it recorded none, or its file is missing or is another file. |
| `broker: this process stops while a handler of it still runs, so it leaves its policy_replicas row; the row blocks an activation until the next process of this pod finds this one's lock free process=<id> pod=<pod>` | At ERROR, at a stop whose time ran out. A pod that is being deleted has no next process, so its row then blocks every later activation. |
| `broker: this process no longer holds its lock in BROKER_PROCESS_LOCK_DIR; its policy_replicas row names none from here on, so nothing can prove its exit process=<id> lock=<path>` | At ERROR: the process's lock file was deleted or replaced. Find what writes in that directory. The process goes on serving, and must stop cleanly for its row to leave. |
| `broker: this process's policy_replicas row is gone while it runs; it takes no request until it has registered again process=<id> pod=<pod>` | At ERROR, at the first beat that finds the row gone. No broker deletes the row of a running process, so find what did: a hand on the table, or a restore of the database. Requests wait until one of the next two lines. |
| `broker: this process has registered its policy_replicas row again, and takes requests process=<id> pod=<pod>` | At INFO: it passed the checks of a start, and the requests that waited go on. |
| `broker: fatal error="broker: this process's policy_replicas row was gone, and it did not register again: <why>"` | At ERROR, and the process exits non-zero. `<why>` is the check that refused it, or the database's last error where none did within five seconds. A database restored to before the last activation is one such refusal: its committed policy is not the one this process serves. The container's restart is an ordinary start. |
| `broker: this process committed a policy activation request_id=<id> generation=<n> profile_file=<digest> configuration=<digest> snapshot=<digest> revision=<n> addresses=[…] processes=[…] apply_repository=… apply_commit=… apply_workflow_run=… apply_attempt=…` | At INFO, from the one pod whose own transaction committed the activation request. `processes` are the pods the activation counted, as its receipt holds them. |
| `broker: this activation request had already committed request_id=<id> …`, with the fields of the line above | At INFO, once from each other pod that finds the request's receipt, and again from a pod that starts while the request is still mounted. An activation is one pair of `request_id` and `revision` across this line and the one above, however many lines carry it. |
| `broker: this process now serves the profile generation it had prepared revision=<n> generation=<n> profile_file=<digest> configuration=<digest> snapshot=<digest>` | At INFO, once from each pod that switches in place to the candidate it held. |
| `broker: this process has not seen the activation request commit; each beat tries again request_id=<id> error=…` | The activation has not committed yet. `error` names each address and process it waits for and why; `envoy-broker policy-addresses --prepared-for <request file>` answers the same. |
| `broker: loading this process's candidate policy failed; it serves the committed policy and tries the candidate again error=…` | At WARN, at the first failure of a run: the pod goes on serving, and offers an activation the candidate it last loaded, or none. An activation waits for it until a load succeeds. |
| `broker: the candidate policy cannot be used; this process serves the committed policy, holds no candidate, and keeps an activation waiting until it restarts error=…` | At ERROR, at startup: a file or setting of the candidate is wrong, or its secret store does not open. The pod serves. Correct the candidate and roll it again. |
| `broker: the candidate policy did not load; this process serves the committed policy, holds no candidate yet, and tries again error=…`, then `broker: the candidate policy has loaded, and this process holds it ready` | At ERROR and INFO: the first load of the candidate failed, and a later one succeeded. The pod serves throughout, and an activation waits for it between the two. |
| `broker: the candidate policy changes settings that this process also reads once at its start; what the policy decides follows the switch, and the login of a machine listed here follows at the next restart settings=[…]` | At WARN, at startup, where the candidate adds a machine account to `BROKER_VM_SERVICES` whose exchange entry fixes the session name that the entry of an account it drops fixes. Such an account, listed as `BROKER_VM_SERVICES=<account>`, logs in once the pod has restarted. Every other machine account follows the switch: one the new policy adds logs in from then on, one it moves logs in as its new service, and one it drops is refused. |
| `broker: runtime settings that only one of the two mounted policy generations uses are left out of the other active_without=[…] candidate_without=[…]` | At INFO, at startup, during a rollout that turns sign-in or the project checks on or off, or moves the secrets to another store: the settings each generation runs without. |
| `broker: the candidate policy could not be read, so runtime settings the active policy turns off are left out of it, whether or not the candidate uses them …` | At INFO, at startup, beside the ERROR line of a candidate that cannot be used: the settings the committed policy runs without. |
| `broker: entries of an account or secret that only one of the two mounted policy generations lists are left out of the other active=[…] candidate=[…]` | At INFO, at startup, during a rollout that changes which accounts or secrets the policy lists: the settings whose entries of an account or secret only the other generation lists, which each generation runs without. |
| `broker: the committed policy is the one the activation request names, and the database holds no receipt of that request request_id=<id>` | At WARN: the policy is active and another request, or none, activated it. Read the receipt of the request that did. |
| `broker: a second signal arrived while the broker was still starting up, so it is stopping without a drain: it had not begun serving when that signal was read` | At ERROR: two signals reached a process that had not finished booting, so it exited non-zero without draining. The line says what was true when the second signal was read, which is what the process can observe; a boot that bound its socket in the two statements after that read logs it too. The lines above it say how far the boot got. Expected only when someone or something stopped a pod twice during startup. |
| `broker: signalled while starting up, before it had bound anything stage=…` | One signal reached the process before it bound its socket, so it finished the stage it was in and stopped cleanly, serving nothing and running no drain. `stage` is `the first policy load` or `the catch-up policy load`. |
| `natscallout: decided a sign-in sign_in={…}` | At INFO, once for each connection at the NATS hub that the broker's auth service answered, up to about a second after the answer. Its fields stand in the object `sign_in`, which holds no token, proof or password. Of every connection: `at_ms`, when the service took the hub's request, in milliseconds; `took_ms`, how long the answer took; `program`, `cipher`; `release`, the commit the broker was built from; `hub`, `native` at the servers of `BROKER_NATIVE_NATS_URLS` and absent at the others; `connection`, the hub's public key for this connection alone; `server`, the id of the hub's server; `kind`, as in `broker_nats_callout_decisions_total`; `level`, the newest login level the service can answer at; and `answer`, `yes` or the reason of the refusal as that metric has it. `undecided` is `true` where the service could not read, ask or send something in time: `answer` is `not_sent` where the answer did not go out. Of a connection that was let in also: `name`, its name; `user`, the user it asked for; `account`, its NATS account; `rights`, a hash of what it may do, which nobody without the key of the labels can try out, and absent where that key could not be read; `labels`, a hash of its labels but those in `link` and `list`; `path`, its session's path; `link` and `list`, the labels of the stored path and of the session's list of projects; `lasts_s`, the longest its login can last, in seconds; and `unread`, where it was let in although something could not be read: `ends` for the ended pods, `labels` for the key of the labels and `hold` for the writer hold, with a space between. 2,000 sessions that sign in again every ten minutes write about 4 of these lines a second, of some 700 bytes each. At each set of servers a pod writes at most 32,768 lines of connections let in and 100 of refused ones each second. |
| `natscallout: sign-ins without a line program=cipher let_in=<n> refused=<n>` | At WARN: how many of the connections answered since the last report have no line of the form above, because more came than a pod writes each second. At a stop a pod waits at most five seconds for its last lines, and what is lost then is not counted. The line of the servers of `BROKER_NATIVE_NATS_URLS` has `hub=native` too. |

### Request bounds

Each request is bounded to 45 seconds. Eight routes end sooner, below the timeout of every client
that calls them, so that a store or an upstream that does not answer ends the request as the
broker's own failure while its caller still waits: the route writes its
`broker: <operation> failed` line ([Health and logs](#health-and-logs)) and its answer is counted
`failed` ([Metrics](#metrics)). A caller that gives up first ends the request as its leaving,
which writes no line and is counted `cancelled`, so without these bounds a store that stalled on
every request would leave no line at all. The roster of ordinary grades bounds its GitHub reads
below its caller's timeout too (the last row).

| Routes | Bound | Their callers' timeouts |
| --- | --- | --- |
| `POST /v1/grants/{id}/values`, `POST /v1/secrets/{name}/reread` | 25 seconds | 30 seconds: `agent-secrets`, `agent-secrets-helper` and the broker's other Go clients |
| `GET /v1/pending`, `GET /v1/pending/count`, `POST /v1/grants/{id}/revoke-by-approver` | 4 seconds | 5 seconds: Dispatch, their one caller |
| `POST /v1/access-losses` | 15 seconds | 20 seconds: Dispatch, its one caller |
| `POST /v1/oauth/device_authorization`, `POST /v1/oauth/token`, `POST /v1/oauth/revoke` | 8 seconds | 10 seconds for Dispatch's sign-in to a broker that is its issuer, the shortest; 15 seconds and more for the TypeScript client; 30 seconds for the Go clients |
| The airlock's grant reads and hold check: those of each request on its proxy port, and a watch's read of a grant's values ([The watch of carried calls](#the-watch-of-carried-calls)), whose read of the grant and hold check have 3 seconds | 25 seconds | The commands an agent runs through the airlock, whose timeouts are their own, or none |
| `GET /v1/linux/ordinary/installs` with no query, the roster of [ordinary Linux grades](#ordinary-linux-grades): its row reads, and its rate reads when the stored budget is unverified | Row reads: 15 seconds after the roster starts; the tickets of the rows read by then and the answer follow. First rate read: 8 seconds for its installation token and 8 seconds for `/rate_limit`, about 16 seconds at most, counted in the row reads' 15 seconds, so a first rate read of 15 seconds or more leaves no time for row reads. A rate read through a later repository, after GitHub refused the first one's repository, starts only inside the 15 seconds and ends with them | 25 seconds: the ordinary grade writer, its one caller |

A route's bound covers its authentication, its hold check and its handler, on the edge as on the
API port. The reread a call with no proof is answered `202` for runs after that answer, under its
own 45 seconds. A caller whose own timeout is shorter than its route's bound still gives up
first: its request ends as its leaving, writes no line and is counted `cancelled`, as every
request whose caller went away is.

The roster's 15-second bound is on its row reads, not on the whole request: a roster whose row
reads run out of time stops reading and answers `200`, and each admission it did not reach has no
row and sets `pending_evidence_unavailable`. Its first rate read ends by its own bounds above, a
later one with the row reads' 15 seconds, and its store reads and tickets still end at the
request's 45 seconds.

Each read of Dispatch a route makes under its bound ends at a limit of its own, or early enough to
leave the rest of the request its reserve, whichever comes first. A read cut short is one Dispatch
did not answer, decided as during an outage of Dispatch: by the answer the broker kept, where it
keeps one (a person last answered a full member is served as one), and otherwise
as that check decides while Dispatch is down. The request then goes on with its reserve left, and
answers within its bound rather than failing at it. On
`POST /v1/oauth/token` the token exchange's reads, the approver's member kind, the projects check
and, for a request with `envoy_member=true`, the member kind of the token's person, end 3 seconds
after they start or 2 seconds before the route's 8, and so does its wait on the issuer's key set
for a subject token, which a set the broker cached answers when the issuer does not. With the hold
check's own ask of at most 3 seconds between them, every read has ended 6 seconds into the
request, and the last 2 are left for the kept answers and the transaction. On
`POST /v1/grants/{id}/revoke-by-approver` a revoke's two reads, whether a person the grant does
not name may see its projects and the approver's member kind, end 2.5 seconds before the route's
4, the member kind 2 seconds after it starts if that comes first, so neither waits on Dispatch
past 1.5 seconds into the request and the rest is left for the kept answers and the transaction.
On the four bounded routes that check a caller's identity token, `GET /v1/pending`,
`GET /v1/pending/count`, `POST /v1/grants/{id}/revoke-by-approver` and `POST /v1/oauth/revoke`, the
check's wait on the issuer's key set ends about 2 seconds before the route's bound, and leaves the request after it no
more than half of the time the request had left at the check: on the 4-second routes, whose bound
starts before the check, it ends halfway to the bound, a little less than 2 seconds before it, and
on the 8-second `POST /v1/oauth/revoke` it ends 2 seconds before it. A set the broker cached
answers then where it holds the token's key, and otherwise the route answers
`503 ISSUER_UNAVAILABLE` with `Retry-After` within its bound, never the `401` of a check whose
request the bound ended.
On `POST /v1/grants/{id}/values` the reads of whether a session that does not hold the grant may
see its projects end 3 seconds before the route's 25, so that session gets its refusal,
`403 NOT_YOURS` where the kept answers show it the projects, rather than a failure at the bound.
While Dispatch does not answer which channels a private project's credential may post to, the airlock's proxy answers a new request `503 GRANT_UNREADABLE`, and an open call goes on until its grant could not be read for ten minutes ([The watch of carried calls](#the-watch-of-carried-calls)).

The airlock's proxy port has no request bound of its own, since a call it carries to a service, a
streamed answer or a tunnel, runs for as long as the service answers. Its grant reads and its hold
check take the release route's bound, since what the proxy reads is that same release: those of
one request end 25 seconds after its handler starts, those that it makes once more directly before it
leaves 25 seconds after they start, and a watch's read of a grant's values 25 seconds after that read
starts. A watch's read of the grant itself and its hold check have 3 seconds
([The watch of carried calls](#the-watch-of-carried-calls)). Two reads of a request take 25 seconds of their own from their
own start, since each comes after the proxy has read the command's body or called an upstream,
which takes as long as the command or the upstream does: the read of the grant a leftover
placeholder was minted for, and the read of an access token's placeholder after an Azure
exchange. A read the bound ends writes `airlock proxy: a grant could not be read`,
`airlock proxy: whether Dispatch holds a person could not be read` or
`proxy: the grant of a placeholder left after the swap could not be read` at ERROR, and the `503`
it answers, where it answers one, is counted `failed`; a read whose command went away first
writes the INFO line beside each instead, and that `503` is counted `cancelled`. The refusal of a
leftover placeholder is a `403` in both cases, counted `refused`. A read that the watch ends with
its call writes the INFO line too, and the answer is the watch's own, such as a `407`
([Health and logs](#health-and-logs), [Metrics](#metrics)). The bound covers no call the proxy
carries to a service, and no tunnel.

Request bodies are JSON of at most 1 MiB.

### Refusals and the answer id

Every answer of the API port, of the edge and of the airlock's proxy port carries an answer id, 32
hexadecimal characters, in its `X-Broker-Answer-Id` header, and the edge's refusals write the same
refusal line and counts as the API port's. An answer from 400 to 499 carries it in its body
too: a JSON one as its `answer_id` member, a refusal of the airlock's proxy port at the end of its
text as `(answer <id>)`, and a refusal page of the approval page as an id to quote. A `429` is no
refusal, so two bodies carry no id: the text of a `429` that the Azure token endpoint answered and
the airlock's proxy port forwards, and the approval page's `429` page. The header of each still
carries it. The exception on every port is the answers Go's HTTP server writes itself before any
of the broker's code runs, such as a `400` for a malformed request line, an invalid header name
or value, or a missing, repeated or malformed `Host` header, a `431` for headers over its limit,
a `417` for an `Expect` header it does not know, the `400`
`Client sent an HTTP request to an HTTPS server` on the airlock's bound connections, and the
`200` to `OPTIONS *`. They carry no answer id and write no refusal line. `agent-secrets` ends
each error the broker answers with the id, a refusal or a failure, so whoever was refused has a
thing to quote to whoever runs the broker:

```console
$ agent-secrets NO_SUCH_SECRET -- true
agent-secrets: NO_SUCH_SECRET: the broker does not serve a secret by this name to this session (UNKNOWN_SECRET) (answer ed22ee417e5933b629d7182fc52ce9e6); asked the broker AGENT_SECRETS_URL names (AWS Secrets Manager)
```

For a refusal, the broker writes its line, `broker: answer refused`, before it sends the answer,
so that id finds the line:

```json
{"time":"2026-11-14T02:28:40.768728789Z","severity":"WARNING","message":"broker: answer refused","answer_id":"ed22ee417e5933b629d7182fc52ce9e6","status":400,"code":"UNKNOWN_SECRET","method":"POST","route":"POST /v1/requests","caller_class":"session","caller":"be3624bc-7b88-4e9c-8657-ebbf4b2651d7","secrets":["NO_SUCH_SECRET"],"secrets_count":1}
```

Its fields:

- `answer_id`: the id the answer carries.
- `status`: the answer's HTTP status, from 400 to 499.
- `code`: the code the answer names. The broker reads it from the answer: its JSON body's `code`,
  else the body's OAuth `error`, else the code the approval page or the airlock's proxy port names
  for that refusal, else `HTTP_<status>`, which is what a path no route serves (`404`) and a
  method a route does not take (`405`) are written as. A code is a letter and then at most 63
  letters, digits and underscores, and anything else is written as `HTTP_<status>`.
- `method` and `route`: the request's method, at most its first 256 bytes, and the API route
  that took it, such as `POST /v1/requests`. The route is empty where no route took the request,
  and on the airlock's proxy port.
- `caller_class` and `caller`: how the broker learnt who sent the request, and who that is.
  - `public`: a route that takes no credential, or a path no route serves. `caller` is empty, but
    on the OAuth token route, where it is the OAuth client the token request named.
  - `unauthenticated`: a route that takes a credential, refused before the broker knew who sent
    the request: a missing or bad credential, a listed caller on a route its name does not
    carry, a reread whose proof the broker did not accept, and a refusal of the approval page or
    its sign-in to a browser with no live sign-in. `caller` is empty.
  - `launcher`: a machine's launcher, by the id of its launcher credential.
  - `session`: an agent session or a pod, by its enrollment id.
  - `account`: a caller `BROKER_API_ACCOUNTS` lists, by the name it gives that caller.
  - `service`: a service logged in with its own token, as `<service>@<namespace>/<name>`, the
    ServiceAccount it presented.
  - `edge-listener`: an edge listener, by the account its `BROKER_NATS_SERVICES` entry names.
  - `sign-in`: a person signed in to the approval page, by their login.
  - `airlock`: a call through the airlock's proxy port, as `<grant>@<enrollment>` once its proxy
    password proved a grant, and empty before.
- `secrets`: the secret names the request named, as a list, in the request's order.
  It is empty when the broker refused the request before it read a name.
  It lists the first of them up to 32 KiB of names as the line writes them, JSON-escaped and each
  with its two quotes, each name cut to at most its first 256 bytes, and leaves the rest out, since
  Cloud Logging refuses an entry over 256 KiB.
- `secrets_count`: how many secret names the request named, the ones `secrets` left out included.
- `secrets_omitted`: how many names `secrets` left out, and only when it left any out.
- `hint`: on `POST /v1/oauth/device_authorization` and `POST /v1/oauth/token`, why the request
  was refused, as the OAuth hint the caller's `error_description` ends with, at most its first
  256 bytes, and only when the refusal has one.
  The OAuth library answers `invalid_request` to every malformed request and to every token
  exchange the broker refuses on policy, so the code alone does not say which: a missing form
  parameter (`Mandatory parameter 'subject_token_type' is missing.`), a session name the exchange
  does not give, a project the person cannot see and dozens more each have their own hint.
- `correlation_id`: the request's `X-Correlation-Id`, at most 256 bytes of its printable ASCII,
  and only when the request sent one. On the airlock's proxy port a placeholder in it is written
  as `[placeholder]`, as it is in every other field of that port's lines (below).

An `invalid_grant` refusal of the token route (`POST /v1/oauth/token`) has more fields, each
only where the broker knows it. `invalid_grant` is the code of every refusal of a sound token that
the broker's own state refuses, so the code alone does not say which state:

- `reason`: the cause, in fixed words of the broker's that name no value of the request, such as
  `the session name belongs to another identity`, `the machine login ended`, `the sign-in of the
  machine was revoked` or `the registration of the pod for the session was released`, and `the
  OAuth library refused the grant` for an `invalid_grant` the broker's OAuth library made itself.
  The answer's `error_description` names the session or the person; this field does not, so a
  reader can hand it to an agent.
- `session`: the session name the trade was decided under; before a decision, the session of the
  broker's own token the trade presented, or else the one the trade's form names. A name the form
  names is the session the request says asked; the broker does not check that it is the caller's
  own session, so read it beside `subject` and confirm it before you act on that session.
- `subject`: who the trade was decided for: an exchange's principal, or the subject of a refresh
  or device grant.
- `holder`: for a session name another identity holds, the principal that holds it, as the broker
  records it (`person:`, `consented:`, `google:`, `account:`, `workflow:` or `workflow-results:`
  and the identity). The answer names that holder by its kind alone, and by its person only to
  that same person, so this field is the operator's one record of whose the name is.

`GET /v1/requests/{id}` includes `session_id_escaped: true` only when it displays an invalid stored session ID as Go-quoted ASCII.
Clients retain that representation for display and decode it only for exact comparisons.

A `REQUEST_PENDING` refusal of `POST /v1/requests` names `session` too: the `session_id` the refused
request reported, where it reported a well-formed one, at most its first 256 bytes, as every text
field of the line is cut. It names the session the request says asked; the broker does not check
that it is the caller's own session, so read it beside `caller` and confirm it before you act on
that session. Every session of one sign-in on a machine signs with that sign-in's one enrollment
key, which proves the sign-in, named by `caller`, and no session of it, so any process of the
sign-in can send any name. An honest client, such as `agent-secrets`, reports its own session.

No other refusal of the API port names these fields.

A refusal of the airlock's proxy port has more fields:

- `host`: the host the call was for, at most its first 256 bytes.
- `reason`: the proxy's own words for the refusal, such as `not allowed by rule`, at most its
  first 256 bytes, since some of them name the host the caller asked for.
- `path`: the request's path, without its query, at most its first 256 bytes.
- `client_address`: the address of the connection the request came on, as `ip:port`, which the
  broker reads from the connection and never from the request. It is the command's own address
  where nothing between the command and the broker rewrote the connection's source: a pod's
  address, for a pod inside the cluster or behind a load balancer whose Service keeps the
  client's source (`externalTrafficPolicy: Local`). Otherwise it is the address of whatever
  opened the connection to the broker in the command's place. A command that reaches the broker
  through a front door, such as a proxy that carries a tailnet's traffic into the cluster, shows
  the front door's address and not its own, so its refusals name the front door and not the
  command behind it; a node or a load balancer that rewrites the source shows its own address
  the same way. Every refusal of the port names it, so a refusal that names no caller, such as
  `PROXY_CREDENTIAL_INVALID` or `GRANT_NOT_LIVE`, still names where it came from.
- `issue`: the issue key the grant's reason named, once a grant is proved.
- `session` and `runtime`: the session and the runtime the grant's enrollment names, once a grant
  is proved and only where the enrollment names one, as the `airlock proxy: a tunnel` line names
  them. A pod's enrollment's runtime is the pod's uid. A minted capability's grant names its
  session alone. A `GRANT_NOT_LIVE` of a password whose row the broker still holds names the
  session and the runtime of the ended grant's enrollment too. Where the proxy credential's user
  names a caller (`agent-secrets+<session>+<machine>+<invocation>`), `session` is that caller's
  session instead, beside `machine` and `invocation`: a grant's enrollment names every session of
  its box alike.
- `slot`: which of the secret's values the call used, where the line names one.
- `placeholder_grant`: the grant a placeholder was minted for. It is on the refusal of a request
  that still carried a whole placeholder after the swap (`PLACEHOLDER_NOT_SWAPPED`): a release's
  only while the broker still holds that placeholder's row, and a minted capability's only while
  its grant lives, as `<kind word>:<id>`. It is on a `GRANT_NOT_LIVE` of a proxy password whose
  row the broker still holds, too, naming the ended grant the password was minted for. It is a
  grant id, never the placeholder.
- `placeholder_sha256_prefix`: the first 16 hexadecimal characters of the SHA-256 of the proxy
  password, on the refusal of a password that opened no grant (`GRANT_NOT_LIVE`, and every other
  refusal of that read), and only when the password is one whole placeholder. The password is the
  credential, so the line never writes it. A placeholder holds 32 random characters of 62, so the
  start of its hash cannot be turned back into it, and it tells the refusals of one password from
  those of another. The broker's store keys each placeholder by its whole SHA-256, so the prefix
  also finds the placeholder's row while the store holds one; the sweep deletes a release's rows
  a day after its grant ends. A password that is not a placeholder may be text short enough to
  guess from its hash, so the line names it by nothing.
- `not_live`, `ended_at` and `revoked_by`: on a `GRANT_NOT_LIVE` whose grant's row the broker
  still holds, why the grant is not live, when that came, and who revoked the grant. `not_live`
  is the first end that came to the grant: `revoked`, `expired`, `enrollment-ended` (its session's
  enrollment ended, which revokes its grants at the same moment) or `lease-lapsed` (the
  enrollment's lease ran out with no renewal). `revoked_by` is the grant's revoker, such as
  `session:<enrollment>` for a session that revoked its own grant or `broker:release-recheck` for
  a grant the release checks ended, and only for a grant someone revoked. The refusal of a password
  whose grant ended after its connection opened names the grant as `caller` and these three
  beside it. The broker keeps an ended grant's placeholders a day, so a command that keeps sending
  one is named by its grant's session for that long, even where `client_address` names a front
  door, unless its proxy user names a session of its own, which the line names instead as the
  caller's claim; `placeholder_grant` and `runtime` still name the grant's. After the sweep
  deletes them, the refusal names the password by `placeholder_sha256_prefix` alone.

The proxy port's `method`, `path`, `host`, `reason` and `correlation_id` are the command's own
text, and each has a placeholder in it written as `[placeholder]` (below). Its `client_address`,
`runtime`, `placeholder_grant`, `placeholder_sha256_prefix`, `not_live`, `ended_at` and
`revoked_by` are the broker's own reading of the connection, of the grant and its enrollment, and
of the password; its `session` is too, except where the proxy credential's user names a caller,
whose `session`, `machine` and `invocation` are that caller's own claim.

The proxy answers `403 APP_TOKEN_REFUSED` when a request spends an App token placeholder
outside the allowed host, methods or paths. The rule allows only `GET` and `HEAD` at or under
`/app` on `api.github.com`. A refused call does not reach GitHub.

A call the proxy carried, or could not carry, writes `airlock proxy: a call to a bound host` at
INFO, with `answer_id`, `enrollment`, `grant`, `secret`, `issue`, `host`, `method`, `path`
(without its query), `status` and `allowed`; `slot` where the secret has more than one value;
`way`, how its credential went in or would have (`swap`, `mint`, `sign`, `exchange` or `dpop`),
for each call the proxy chose a name for; and `reason` for a call that was not carried. A refused
call to a bound host writes its refusal line in place of that call line, so each such call still
writes one line
([Run the broker locally](/legion/broker/guides/run-locally/#reach-a-secret-behind-the-airlock)
shows both). A `429` that the Azure token endpoint answers and the proxy forwards is no refusal:
it keeps its call line at INFO, which names its answer id and its status, and writes no refusal
line.

A GitHub request bound to an App installation slot also logs `account`, the account of that slot,
and `account_source`, where the account came from: `header`, `path`, `graphql`, `search`,
`node-id`, `resource_url`, `subscription` or `only-installation`.

A request to a GitHub host that carries no placeholder of its grant is still decided under the
grant's first name that binds the host, and the proxy forwards it with nothing swapped into it.
The proxy reads none of the grant's values for such a call, so it asks GitHub for no token, and a
token that GitHub refuses the grant refuses this call nothing. The kind's and the profile's `allow`
decide the call when it starts. The end of the grant, and a withheld name, end it while it runs.
Its call line names no `slot` and no `installation`, and `broker_airlock_github_calls_total`
counts it under no installation. The line names `credential`: `none` when the proxy saw no
`Authorization` value, or `command` when the request carried an `Authorization` value of its own,
which the proxy left as the command wrote it (each value of a repeated header counts). `none`
means only that no `Authorization` value was observed. It is not proof that GitHub read the call
as unauthenticated. The line also names `user_agent_family`, a hint at the client that sent the
request, because the grant does not name it: any process of the session reaches the host under a
live grant that binds it. The hint is read from the `User-Agent` header, which the caller writes:
any caller can send another client's header, `gh`'s included, and a `)` escaped inside a comment
can make the parenthesis count misread it. So it never identifies a process, and no decision
reads it. The family is one of a fixed list, never the request's own `User-Agent` text: `gh`, `git`, `curl`, `mise`, `go-http-client`, `python-requests`, `python-urllib`,
`aiohttp`, `node`, `node-fetch`, `undici`, `axios`, `bun`, `octokit`, `github-actions-toolkit`,
`omp`, or `unknown` for any other.

`agent-secrets NAME -- command` sets the proxy username to
`agent-secrets+<session>+<machine>+<invocation>`.
The call log records the available session ID, hostname and an invocation ID shared by the command's requests.
Clients can still use the bare `agent-secrets` username and omit all three fields.
A grant’s enrollment can cover several sessions of a box, so it cannot identify an individual caller.
The proxy username is the caller’s own claim and grants no access.
A refusal line uses a supplied caller `session` in place of the enrollment’s. This includes a refusal of
`CONNECT` or of a plain request as well as one on a decrypted connection. A call to the GitHub API
host also names its `route`: the path with the owner and the repository, each number, each
full commit id, and what follows `contents`, `compare`, `branches`, `git/refs`, `git/ref`,
`git/matching-refs` and `releases/tags` made placeholders
(`/repos/{owner}/{repo}/actions/runs/{id}/jobs`); any other segment, a branch after `commits` or a
label's name, stays as the path writes it. A GraphQL call's route is `graphql <operation> <field>`
(`graphql mutation addComment`), the operation the body's `operationName` names, or the
document's one operation where it names none. If neither App binding nor an operation rule reads
the GraphQL body, it streams to GitHub and the proxy names its route from the bytes it forwards.
If the body has not ended when GitHub answers or exceeds 1 MiB, its route is `graphql` alone. A
call to the GitHub API host whose answer carried GitHub's rate headers names `ratelimit_resource`,
`ratelimit_remaining` and `ratelimit_used`. A call GitHub refused for a rate limit names `class`
by the rule of the broker's own `github_quota_refusal` line ([Health and logs](#health-and-logs)):
`primary`, `secondary` or `unclassified` for a `403` or a `429`, and for a GraphQL query's `200`
whose errors name a limit, by the type `RATE_LIMITED` or by a rate message. The rule reads the
body as the command reads it, which the command gets unchanged: up to 64 KiB of a `403`'s or a
`429`'s body, and a query's error envelope. A body cut off, past that limit, or one the command
stops reading leaves the class to the headers alone, and the line names `inspection_gap` `true`.
A `429` from `github.com`, the host git fetches and pushes over, names `class` `git_transport`.
Any other call to `github.com` names the rate headers its answer carried, and a `403` there names
`class` only where its answer names a rate limit: `primary` for `X-RateLimit-Remaining: 0`, else
`secondary` for a `Retry-After`, else the limit a documented rate message of its body names, in
GitHub's JSON or as a line of its text. A `403` there whose body is a documented permission
message, or whose answer names no limit, names no `class`. Its line names `inspection_gap` `true`
where the body the rule needed, read up to 64 KiB, was not read whole. A call to any other host
names no `class`. An owner lookup's line (`owner_lookup`)
names the caller of the call it was sent for, the route `/repositories/{id}`, the rate headers
GitHub answered the lookup with, and its `class` and `inspection_gap`. Like every text field of
the line, `route` is cut to its first 256 bytes.

A carried call whose answer stopped before its end still writes its one call line, with
`aborted` `true`: the command went away, the service broke off its answer, or the grant stopped
carrying the call while its answer streamed. Its `status` is the status the command was sent and
`upstream_status` the one the service answered, and its `cache` is as below. A call whose grant
stopped carrying it also writes
`airlock proxy: a carried call its grant no longer carries`, which says why it was ended; that line
is no second call line. A call whose answer reached its end names no `aborted`.

Each forwarded call also records `upstream_status`, the status that the service answered.
A call that the proxy handled for a GitHub installation token also records `installation`, the id
of the GitHub App installation whose token the proxy swapped in, where its release names that
installation.
A transport failure has no upstream status.
The existing `status` field remains the status given to the caller.
Each GET to `api.github.com` also records `cache`:

- `stored`: no entry matched, and the proxy stored the answer.
- `revalidated`: the proxy sent its stored validator, and GitHub answered `304`.
- `changed`: the proxy sent its stored validator, and GitHub answered another status.
- `none`: the request bypassed the cache, its answer could not be stored, or its transport failed, even after sending a stored validator.

POSTs and calls to other hosts have no `cache` field.
To count charged GitHub GETs, count calls where `upstream_status` exists and is not `304`, excluding `/rate_limit`.
A transport failure counts nothing. A call marked `aborted` counts like any other: the service answered it.

Each credential the broker mints for a grant writes `broker: a token was minted for a call` at
INFO: each token a minter makes on a release, one for each slot of its value (so one for each
account of a GitHub App's installations), each GitHub scope's token a release is served, and each
access token the proxy gets at an exchange.
Its fields are `enrollment`, `grant`, `secret`, `way` (`mint` or `exchange`), on a release's line
`reason` (`release-minted` for a token that release minted, `release-cache` for the scope's token
another release minted), `type` (the secret's type), `slot`, and, where the broker knows them,
`app` (the GitHub App's id), `account` (the GitHub account of the slot, the service account the
token was minted as, or the account a `google-session` assertion names), `client_id` (the Tailscale federated identity's), `repositories` and
`permissions` (what the GitHub mint asked for), and
`sha256`, the hex SHA-256 of the credential. No field holds the credential or any part of it: a
scan compares the hash against a token found somewhere, to tell which grant's mint it came from;
a scope's token names one hash on the line of every grant it was served. A session's own release
of a minted name behind the airlock mints nothing and writes no line: the proxy's read for the
grant's first call writes it. A `"value": "token"` profile of a `github-app` secret behind the
airlock is served the token its
scope already holds, so of all the lines of one scope's token only the first says
`release-minted` ([The broker's concepts](/legion/broker/concepts/)).

A profile whose `proxy` string names the kind its source's `proxy` tag names too writes
`profile's proxy string names its source's proxy kind; drop the string` at WARN, with `profile`,
`source` and `kind`, once at each full policy load and never at a reread. The profile is served
behind that kind; the line stays until the profiles file drops the string, which then changes
nothing a grant was decided under.

Beside those, the proxy writes one line for each socket it opens for a tunnel or a plain-HTTP
request and one for each dial it does not make, which is the whole of what the broker records
about where a command went: a tunnel carries bytes the proxy never reads, and a plain-HTTP
request is forwarded with nothing decided and nothing put into it, so no call line is written for
either.

- `airlock proxy: a tunnel`, at INFO, as soon as the socket is open and before the command is
  answered, so a command that goes away before its `200` still leaves the line. A `CONNECT`
  tunnel writes it, and so does each plain-HTTP request the proxy forwards, an upgrade and an
  absolute `https` URL sent to the proxy as it is among them: the proxy keeps no connection for
  such a request and speaks HTTP/1.1 to its service, even one that offers HTTP/2, so each request
  opens a socket of its own, carries nothing of another caller's, and writes its own line. It
  names the caller — `enrollment`, `grant`, and `session` and `runtime`, the session the grant
  belongs to and the runtime it runs as, which is the enrollment's runtime id — the `issue` the
  grant's reason named, the `host` and `port` asked for, and the `address` the broker opened the
  socket to, as `ip:port`, which is the address its own check read rather than a second lookup's.
- `airlock proxy: a dial that did not happen`, at WARNING, for a dial the proxy refused or could
  not make, on a `CONNECT`, a bound host's request and a plain-HTTP request alike. It names the
  same fields and three more. `resolved` is how many addresses the host resolved to. `failure`
  is `refused` (an address this proxy never dials, a private one or one inside
  `BROKER_AIRLOCK_CLUSTER_RANGES`, or an IPv6 address that carries such an IPv4 address in its
  NAT64, 6to4, Teredo, IPv4-compatible, IPv4-translated or ISATAP form), `unresolved` (a host
  the resolver answered no address or an error for), `unreachable` (every address was dialled
  and none answered), or `cancelled` (the command closed its connection while the proxy looked
  its host up or dialled it, and every attempt was given up for that, so its error says nothing
  about the service; a dial one of whose addresses failed on its own before the command left
  keeps that failure's class).
  The one exception to `refused` is the private destinations
  (`BROKER_PROXY_PRIVATE_UPSTREAM`): an allowed request of a host they name is dialled at that host's
  destination's address only when every address that address resolves to is one this list refuses,
  and never a loopback, link-local, unspecified, multicast or cloud metadata address, or any
  tunnelled or translated address (its NAT64, 6to4, Teredo, IPv4-compatible, IPv4-translated or
  ISATAP form); a tunnel or a plain-HTTP request to those addresses stays `refused`.
  `reason` is the broker's own words. The `address` is the one refused, as `ip:port`, for
  `refused`; empty for `unresolved` and for a lookup that was `cancelled`; and for `unreachable`
  and a dial that was `cancelled`, the addresses dialled, as `ip:port` each, separated by spaces,
  in the order they were dialled, as many whole addresses as fit in the field — `resolved` says
  how many there were in all. A `CONNECT` or a plain-HTTP request the proxy's own check stops —
  a refused address, a host that resolved to nothing, a lookup given up — writes this line
  beside its refusal line, the first saying where the command asked to go and the second how it
  was answered. A bound host's request, and a plain-HTTP request whose check passed, are dialled
  by the proxy's transport, which checks the name again: when that check or that dial fails, the
  line beside this one is `airlock proxy: upstream`, the `502` the command was answered, and no
  refusal line.
- `airlock proxy: a tunnel or plain request the policy no longer carries`, at INFO, as a new policy
  ends an open tunnel or a plain-HTTP request ([The watch of carried calls](#the-watch-of-carried-calls)).
  It names the caller, the `issue` and the `host` as those lines do, with `port` and `address`
  empty, `code` and `reason` for why it ended, and `process` and `number`, its place among that
  process's `broker: policy request completed` lines. `code` is `HOST_NOW_BOUND` for a tunnel and
  `PLAIN_HTTP_TO_BOUND_HOST` for a plain-HTTP request where the new policy binds the host, the code
  of the refusal where the grant opens no connection any more, and `POLICY_STALE` where the pod
  could not decide the call in time.

The proxy reads the port a command asks for once, as the number it names, and writes it as that
number: a port written with leading zeros is dialled and logged as its number, a URL that names
no port is read with its scheme's (`80`, or `443` for `https`), and a port that is no number from
1 to 65535 is refused `400` before any lookup or dial. The proxy refuses `0` and a number past
16 bits itself: `CONNECT_TARGET_INVALID` on a `CONNECT` and `PROXY_TARGET_INVALID` on a
plain-HTTP request, with a reason that names the host and not the port. It refuses a service name
such as `https`, or a sign, the same way where one reaches it, which is only the Host header a
`CONNECT` with a path for its target is read by: in a `CONNECT`'s own authority or in a
plain-HTTP URL, Go's HTTP server refuses such a port before the proxy reads the request, with a
bare `400 Bad Request` that names no code and writes no line.

Each field whose text the caller chose is cut to its first 256 bytes, so whatever a caller sends,
each line stays within one Cloud Logging entry. On the refusal line those are the method, the
host, a reason that names the host, the path and the correlation id; on the call line, the
method, the host and the path, which is all of the caller's text it names; on a tunnel's line and
a failed dial's, the host, the port, the address and that dial's reason, which names the host.

Many fields of these lines are the command's own text. From its request's headers: a refusal's
`correlation_id`, which is the `X-Correlation-Id` header, and the host of a `CONNECT` whose target
is a path, which is its `Host` header. From the rest of its request: the method, the path, the
host and the port it asked for, the address that host resolved to, and a `reason` or `error` that
quotes them. A host is written as the command sent it, lowercased: a client that sends a Unicode
name as its punycode (`xn--…`) form, as Go's and curl's do, has the punycode written. A
plain-HTTP request whose URL names a Unicode host is the one place the proxy's side
converts it: net/http's transport dials the punycode form, so the line of the transport's dial —
the tunnel's, or a failed dial's when the transport's own check or dial fails — names
`xn--caf-dma.example.net`, while the line of the proxy's own check before it, the refusal line
and `airlock proxy: upstream` name `café.example.net`. A cut to 256 bytes keeps a line small,
and lowercasing a host keeps it one spelling; neither is redaction. What keeps a placeholder off
a line is the broker's mask, which reads each line its JSON handler writes, after the handler has
written it: it decodes each string of the line — each value, each key, each group's name — and
writes again each string whose decoded text holds a placeholder, with each placeholder replaced
by `[placeholder]`, and leaves every other byte as the handler wrote it. A placeholder is
`agent-secrets-placeholder-`, in any case, and the letters and digits after it, at most the 32
the broker mints and up to where another placeholder starts, so two placeholders written
together are two; or a kind's own `placeholder_prefix` and the 32 letters and digits after it,
where the character before the prefix is no ASCII letter or digit, so a word such as `html-`
that only holds a prefix like `tml-` is not one. The broker reads every kind's prefix at boot. A
line of one JSON object that holds no `\u` escape, no byte past ASCII and no
`agent-secrets-placeholder-` and no kind's `placeholder_prefix` in any ASCII case cannot hold a
placeholder, and is handed on as it came: every other escape JSON has decodes to a character no
placeholder holds. So a value is
masked in the one form the line holds it, and a name a command chose
changes no other field of its line, whatever bytes it holds. That holds for every line the
broker writes through slog or Go's `log`
package: every line of the airlock's proxy port, a refusal line and net/http's and httputil's own
`airlock proxy: net/http` lines among them, the API port's lines, the standard logger's, the AWS
SDK's, which the broker writes as `broker: aws sdk` at `WARNING`, grpc's, written as
`broker: grpc` (its errors at `ERROR`; its infos and warnings, which grpc drops by default, at
`DEBUG`, which the broker drops too), and OpenTelemetry's internal errors. grpc's own
`GRPC_GO_LOG_SEVERITY_LEVEL` and `GRPC_GO_LOG_VERBOSITY_LEVEL` therefore change nothing the broker
writes. net/http's transport has no error log of its own: when a service sends bytes after a
whole answer on a connection the proxy keeps, the transport writes them to the standard logger,
which the broker writes as one line for each write, its first line cut to 256 bytes and the rest
kept as `stack`. So no such line holds a placeholder as it was minted or lowercased: a command
that writes its placeholder into its request's path, its `X-Correlation-Id` or the host it asks
for has `[placeholder]` written there. A line the mask cannot read as one JSON object is written
as a fixed line in its place, and none of its text
is written. A value whose methods fail or panic is written as slog writes that failure —
`!ERROR:…` or `!PANIC: …`, with a placeholder in that text masked too; the mask calls no method
of a value and so cannot panic for one, though slog itself can panic for a value whose failure
it cannot print. Two kinds of text are not masked. A library that writes to stderr or stdout
itself writes past it — the Anthropic SDK's warnings, go-retryablehttp's default client, the
pg_query WebAssembly module's stdout and stderr, and the Google client libraries' own logger when
`GOOGLE_SDK_GO_LOGGING_LEVEL` is set and a client was given no logger (the broker's Secret
Manager client is given one that drops every line, since at debug it prints each response, and a
read's response holds the value) — as does the Go runtime's report of a fatal error or a panic no
handler recovered, and anything written before `main` runs. And a placeholder the line holds in
another spelling: a `[]byte`, which the JSON handler writes in base64 wherever it is in a line,
and a placeholder encoded on purpose — its characters percent-escaped, written in fullwidth
letters, a separator written after the prefix, an invisible character written inside it, or its
32 characters after the prefix written alone — is text the mask cannot tell from any other, and
is written as it came; that is out of the mask's scope, since a command that wants its
placeholder sent somewhere can send it through a tunnel, and the mask is for a placeholder
written as it is.

After that mask, the JSON handler masks each credential of a known form, with `[redacted]` in its
place: every GitHub, AWS, Google, Slack, Tailscale, Anthropic and Dispatch token or key, PEM
private key and signed JWT that the row of `broker: released a grant` (above) names. It reads each
string of the line, and the bytes that a base64 string holds. The placeholder mask reads the line
first, so it still finds an `agent-secrets-placeholder-` placeholder that stands directly behind a
token. A placeholder of a kind's own prefix directly behind a letter or a digit is no placeholder
to that mask. There it is written as it came, but where the letter or the digit ends a token, the
credential mask can take in its first letters, or all of it, with the token. Three kinds of
secret are written as they came: one with none of these forms, such as a password; a token that a
cut left shorter than its form; and the rest of a token whose first letters the placeholder mask
took in. The mask takes them in where the token stands directly behind a placeholder shorter than
the broker mints, and where a kind's `placeholder_prefix` is the prefix of the real token, such
as `ghp_`.

No field of a line is read from a request's body or from a header the swap puts a value in. A
bound service is sent the real value, though, and can send it back, and the token endpoint of an
Azure exchange is sent the real federated token; the placeholder mask can see neither. net/http,
net/textproto and httputil quote each run of bytes they repeat from a peer — an answer's bytes on
an idle connection, a header, trailer or status line they could not read, a client's ALPN list —
so a library's text from the first quotation mark of each of its lines to that line's end is
written as `"[service bytes not shown]"`: in the lines those libraries write (the standard
logger's and `airlock proxy: net/http`), in the `error` of `airlock proxy: upstream` and in the
`502` the proxy answers with it, and in the reason, line and answer of an Azure exchange the
endpoint's answer failed. The whole rest of the line goes, not only the quoted run, since a stray
quotation mark before a run would otherwise pair with the run's opening one and leave the run in
clear. A service's text a library writes without quotes is written as it came, but for the names
a certificate holds: crypto/x509's error for a certificate that names other hosts than the one
asked for lists every name in it, so the `error` of `airlock proxy: upstream`, the `502`, and the
reason, line and answer of an Azure exchange whose token endpoint's certificate names other hosts
write `tls: the service's certificate is not valid for this host; the names it holds are not shown`
in its place. The API port's refusal line takes its `correlation_id` from the caller's
`X-Correlation-Id` too; its line names the code, and holds no message text but the refusal's
OAuth hint (`hint`) on the two OAuth routes and the `reason` of a token route's `invalid_grant`. Each
answer, a refusal or not, also counts in `broker_answers_total` ([Metrics](#metrics)), which is
the one record of the API port's and the edge's `429` and of a device grant's poll answers.

On the API port and the edge, an answer that no refusal line records names its id in no line: a
`429`, the two answers of a device login's poll, and every answer of 500 and above.
`agent-secrets` prints the id of a `429` and of a failure as well. For a `502 MINT_FAILED`, read
the `broker: mint failed` line instead ([Health and logs](#health-and-logs)). It names the secret
as `name` and holds no answer id, so find it by that name and the time of the answer.

### GitHub conditional cache

The proxy checks each cached answer with GitHub before it uses that answer.
It sends `If-None-Match` with the stored `ETag`.
When no `ETag` exists, it sends `If-Modified-Since` with the stored `Last-Modified`.
On a `304`, the caller gets the stored `200` and body, with the headers updated from the `304`.
Thus a revalidated call records `status=200` and `upstream_status=304`.
A caller's own conditional headers pass through unchanged and bypass cache reads and writes.
A call that carries no placeholder of its grant bypasses them too: the proxy reads no token for it, so it could not tell whether an answer holds the grant's token.

A `Cache-Control: no-store` request still revalidates a matching entry.
On a `304`, it receives the updated headers, but the stored entry stays unchanged.
If that request gets another status, the proxy removes the old entry and stores no replacement.

Entries match the grant that the call is handled for, the exact token after the credential swap, the escaped path, the raw query, and representation headers.
The representation headers include `Accept`, `Accept-Encoding`, `X-GitHub-Api-Version`, and each header that the answer's `Vary` names.
The cache retains request data, the grant id among it, only as SHA-256 hashes, never plaintext credentials.
Two grants that hold the same token bytes share no entry.
A grant's first `GET` of a URL sends no validator that an answer to another grant stored.
A `304` replays a stored body only to a `GET` of the grant and the token that stored it.
A newly minted token cannot match the old token's entries.

Each broker process keeps its own in-memory cache, with no shared or persistent state.
One 64 MiB budget covers stored entries, unfinished response buffers, pinned snapshots, and temporary gzip inspection memory.
Charges include body capacity, stored headers, request and `Vary` digests, both ordering indices, and fixed entry overhead.
The cache removes the least recently used stored entry first when it needs room.
When in-flight allocations alone fill the budget, the response streams without being stored.

An entry expires 60 minutes after storage, even if later requests revalidate it.
Expiry follows storage order, independently of the access order used for eviction.
Only complete `200` answers with an `ETag` or `Last-Modified` and bodies of at most 2 MiB can be stored.
Answers with `Set-Cookie` or `Vary: *` are not stored.
Answers whose headers or as-received body bytes contain the current request's credential bytes are also not stored.
For gzip, the proxy checks both the received bytes and the decoded bytes for the current request's credentials.
The proxy does not decode application encodings such as base64 to search for credentials.
A `304` that changes the body's encoding requires the same inspection before the cache keeps the updated headers.
Decoded gzip content must also be at most 2 MiB.
Decode failures, unsupported encodings, and multiple content encodings prevent storage.
Inspection uses a bounded decoded window over the retained compressed bytes, not a second complete body.
The caller's status, headers, and streamed bytes do not change, even when inspection fails.
Explicit gzip stays compressed, including on a `304` replay.
The transport still decodes gzip automatically when it requested compression on the caller's behalf.
Requests and answers with `Cache-Control: no-store`, requests to `/rate_limit`, and requests to GitHub's GraphQL endpoint `/graphql` bypass storage.
A GraphQL call is a `POST`, which the cache never reads, and a `GET` of `/graphql` is not stored either.
Larger answers stream without being retained whole.
A changed answer that cannot be stored removes the old entry.

### GitHub calls and repeats

`broker_airlock_github_calls_total` ([Metrics](#metrics)) counts each call that the airlock's proxy sends to the GitHub API host and that GitHub answers: each call that it forwards, and each owner lookup that it sends to forward one.
An owner lookup is the proxy's `GET /repositories/{id}` that finds whose repository a call of a GitHub App names by its id alone.
A lookup counts under the installation whose token it carried and under the profile of the call that it was sent for, whatever GitHub answered it, a `404` among them.
A lookup that the owner cache answers sends nothing to GitHub and counts nothing.
A `304` that GitHub answers to the cache's validator counts as a call, though the caller gets the stored `200` and GitHub charges an authenticated `304` nothing against the primary rate limit.
A call that GitHub does not answer, such as one whose dial failed, does not count.
The proxy is the one producer of this series, and no log line is counted into it.

Each sample has three labels:

- `installation`: the id of the GitHub App installation whose token the proxy swapped in. The proxy reads it from the value generation that it selected for the call: the installation of the slot whose token it swapped in. On a name of the installations form, the account that the proxy binds the call to selects that slot: the account that the call names in its path, its `Cipher-Repository` header, its GraphQL document, a node id or a search qualifier, the repository a subscription's create names in `resource_url`, the account its Event Streams subscription was made under, or the name's only installation, as its call line's `account_source` says. A call that the proxy cannot bind to one account of the name is refused and is not counted, and the owner lookups sent for it are counted. An owner lookup's `installation` is that of the slot whose token the lookup carried, from the same value generation. A credential of no installation, such as a stored token or an App's JSON Web Token, has an empty `installation`. The proxy never reads an installation id from the call.
- `profile`: the configured profile or secret name that the call was handled for, and for an owner lookup that of the call it was sent for.
- `repeat`: `true` or `false`.

A call is a repeat when it is a `GET` handled for the profile `GITHUB_READ`, to a path that is neither `/graphql` nor under it, and one of these is true:

- GitHub answered it `304`, which revalidates a body the cache stored, in this hour or the one before.
- GitHub answered, on the same pod and earlier in the same UTC hour, a `GET` of the same grant to the exact same URL, with the escaped path and the raw query the same byte for byte. The hour is the one in which GitHub's answer arrives, not the one in which the call was sent.

So the first such `GET` of an hour has `repeat="false"` unless GitHub answers it `304`, and each later one has `repeat="true"`.
An owner lookup sent for a call of `GITHUB_READ` is such a `GET`, of `/repositories/{id}`, so it follows the same rule: it is a repeat after the grant's `GET` of that URL earlier in the hour, under whichever installation either was sent, and a later `GET` of that URL by the grant is a repeat after it.
Every other call has `repeat="false"`: a `POST`, a `HEAD`, a GraphQL call and a call of another profile among them.
Such a call also does not make a later `GET` a repeat.
A remint keeps the grant, so a `GET` after it can be a repeat, under the installation of the new token.
A `GET` of another grant, on another pod or after the end of the hour is a first `GET`, unless GitHub answers it `304`.
Each pod holds in memory only a SHA-256 hash of the grant and the URL of each such `GET` of the current hour, and discards the hashes at the end of that hour.
No label holds a credential, a placeholder, a grant id or a URL.
The series counts only the calls that the airlock sends, the calls that it forwards and their owner lookups, so it is not the count of every request that an installation's callers make.

### The airlock's value cache

Each broker pod keeps in memory the real values its airlock's proxy read for a grant, in one entry per grant.
The first request on a pod that uses a value of a grant reads the grant's values and makes its entry, and later such requests of that grant on that pod use the entry.
A call to GitHub that carries no placeholder of the grant uses none, so it neither makes nor uses an entry.
The gauge counts an entry only while it holds a value generation.
A failed first acquisition holds none, so it adds nothing to the gauge and a later `407` reports no removal for it.
An entry leaves the pod, its values cleared, at the first of these moments:

- the grant's end, for a grant that has one;
- one hour after a request, or a watch read for carried calls ([The watch of carried calls](#the-watch-of-carried-calls)), last used the entry;
- a read of the grant's connection, by a request or by a watch read for carried calls, that finds the grant revoked, expired, or of an enrollment that ended or whose lease lapsed.

An access token that the proxy exchanged for an `azure-login` name is part of its grant's entry.
The token leaves the entry at the token's own expiry, and the entry stays.
A reread of a secret drops that name's value from each entry and keeps each entry.
A request that makes an entry reads no other grant's entry.
Requests of a grant that arrive at a pod together, before its entry holds values, wait for one read of the grant, so together they cost one mint of each minted name.
That read, and each later read that replaces the entry's values, begins the entry's next value generation, and each generation mints once.
A read that fails keeps nothing, so the requests that waited for it read the grant again, one at a time, until a read succeeds, and the rest use what that read answered.
Each pod's cache is its own, in memory, and empty when the pod starts.

The proxy's `407` to a request whose read of its grant found the grant ended carries `Cipher-Proxy-Values-Removed`: the number of entries that read took out of this pod's cache.
The proxy sets the header after those entries are out, and before it writes the `407`.
The count is in the units of `broker_airlock_value_entries` ([Metrics](#metrics)), so that pod's gauge is lower by the same count.
A `407` that took no entry out carries no such header.
That is the case for a second request of the same ended grant, for a grant whose values the pod did not hold, and for a placeholder that no grant holds.
The header holds a count alone, and no value, token or grant id.
The proxy removes the header from each service answer it reads, its informational answers included: a bound host's answer, and a plain-HTTP answer of a host no grant binds.
The proxy does not read a tunnel's bytes, so a reader trusts the header only on the proxy's own answer, one with `Cipher-Proxy-Forwarded: false`.
A pod that shuts down its proxy takes every entry out and clears it, and its gauge then reads 0.

To observe a removal through the proxy, keep one proxy connection open for the whole check, since each connection reaches one pod.
Make one call of a test grant on that connection, revoke the grant, and make the same call on the same connection.
When that pod held the grant's values, the answer is `407 GRANT_NOT_LIVE` with `Cipher-Proxy-Values-Removed: 1`.
A metric sample shows that the gauge exists, but its arrival time is no evidence of when the entry left.

### The watch of carried calls

The airlock's proxy carries a call for as long as the service answers.
Some calls run for a long time: a WebSocket that the proxy joined, a streamed answer, a long poll, an upload, a tunnel, or a plain HTTP request to a host that no grant binds.
The proxy reads no later request on such a call, so a watch reads the call's grant again every 4 seconds.
The watch ends the call when the grant no longer carries it.
The watch holds a tunnel from before the proxy opens its connection to the service, and closes both of its ends together.
The proxy reads the body of some calls before it hands them on, such as a Slack post, a call signed for AWS or a GitHub GraphQL call.
The watch holds such a call from before the proxy reads its body.
The proxy answers an Azure token request itself, after it makes the exchange.
The watch holds that call too, from before the proxy reads its form.

Each pod keeps one watch for each grant that at least one of its carried calls depends on.
The first call of a grant on a pod starts the grant's watch, and the watch reads the grant 4 seconds after the check that let this call in began.
Later calls of that grant on that pod join the same watch.
A call can wait between its check and the watch, for its secret's value for example.
Where the watch has started a read in that time, its next read comes earlier: 4 seconds after the call's check began, and the watch goes on every 4 seconds from there.
If a read that started after the call's own check finds the grant ended or its name withheld, the call ends on joining or when that read answers.
Each time, the watch reads the grant once, whatever the number of its calls, and asks whether Dispatch holds the grant's person.
The two run beside each other, have 3 seconds, and each ends calls by itself as soon as it has its answer.
The watch reads the grant's values beside them, and only while one of those calls carries one: a call to GitHub that carries no placeholder of the grant carries none, and neither does a tunnel or a plain HTTP request.
Where the values the pod holds for the grant are spent by their time alone, a minted value within five minutes of its expiry or past it or a stored value ten minutes after its read, the watch runs the grant's release checks with no value read, and mints nothing.
It then reads on from the values it holds, and checks the grant that way again ten minutes later.
The next request that uses a value reads the grant's values, and that read mints the value's next token.
Where the policy version has moved, or one of the grant's names was reread, since the pod read the values, the watch reads them as a request does.
A values read or check that finds the grant has ended cuts every call that depends on the grant.
Another release refusal with `407` or `403` ends only calls that carry a value. An unread value leaves the call open.
A check that fails leaves the held values, so the watch's next read is a check again.
Then it checks each call against that one read, in memory, for the call's own name and slot.
A request can be handled for another live grant of its connection's session.
The call of such a request depends on both grants, joins the watch of each grant, and is checked against the reads of both.
No read waits for an earlier one, so a read that is slow or stuck delays no end that the next read finds.
When the last call of a grant on a pod ends, the watch of that grant stops.

So a call ends within 8 seconds of the commit that revokes its grant, while the database answers: at most 4 seconds until the next read begins, 3 seconds for that read and 1 second for the close.
A person who loses a project or becomes a limited member, and a project that turns private, end the calls within ten seconds of the change in Dispatch, which tells the broker of it.
A hold ends them within about 40 seconds: Dispatch sends the broker no note of a hold yet, and the broker goes by an answer about a person for up to 30 seconds.
With such a note, a hold will end them within ten seconds too.
The close does not wait for a command that reads nothing: the proxy closes the connection 1 second after it has ended the call.

A read that fails ends no call, so a database failover cuts no call that the proxy carries, and the next read decides.
A call ends ten minutes after the start of the last read of its grant that answered, with `503 GRANT_UNREADABLE` when its service has not answered yet.
A grant that is paused because a group of its `requesters` tag has no recent read has still been read.

An activated policy has a bound of its own, which a slow read does not move.
Every 3 seconds the proxy asks the committed head whether it still admits the policy that its open calls were decided under.
Once the head does not, the proxy decides each of those calls again under the new policy.
It reads the grant, asks whether Dispatch holds its person and checks that a release of the grant is still allowed.
It reads no value for that, so a slow secret store or mint does not delay the decision.
A call that the new policy allows goes on with no byte lost.
A call that it refuses, or that the pod cannot decide in time, carries no byte later than 13 seconds after the activation committed, and its connections are closed 1 second later.
A tunnel and a plain HTTP request that the proxy only forwards are decided again in the same way.
The decision reads each grant once for all of its calls, apart from the watch's own reads.
The watch's next read reads the grant's values again, and a name or a slot that the new values no longer hold ends its calls when that read answers.
While the pod cannot read the head at all, it ends no call, and the first read that answers decides.
A call whose time is over by then is closed within 6 seconds of the moment the head can be read again.
The proxy logs `airlock proxy: the policy changed, so its open calls are decided again` once for each policy that passed.

A watch read ends calls as follows:

- A grant that is revoked, expired or of an ended enrollment ends each of its calls with `407 GRANT_NOT_LIVE`. The read also takes the grant's values out of the pod's value cache ([The airlock's value cache](#the-airlocks-value-cache)).
- A release refusal with `407` or `403` ends calls that carry a value of that grant. A confirmed end of the grant also reaches calls that carry no value. A release refused with `409`, because a token of its Google account is live or being minted, ends no call at that read. For a live token the broker ends the grant, so the next read ends its calls.
- A person that Dispatch holds, or whose last not-held answer has passed its deadline, ends each call of the grant.
- A name that the grant no longer holds, or a slot that the broker no longer releases, ends only the calls of that name or slot.
- A limit to the Slack channels of a private project that the name did not have when the call began ends the calls of that name. A call whose request has not left is answered `503 GRANT_UNREADABLE`, and the command can send it again. A call whose request may have left ends with `403 CHANNEL_NOT_ALLOWED`.
- A Slack post whose channel the grant no longer allows ends with `403 CHANNEL_NOT_ALLOWED`.
- A read that did not happen ends no call. Examples are a store that did not answer and a mint whose upstream failed. The broker writes one `airlock proxy: a grant could not be read` line for that read, not one line for each call.

A call that the watch ends before its service answered gets the watch's status as its answer.
Over HTTP/1.1 that answer carries `Connection: close`, so the command's next request opens a new connection to the proxy.
The proxy closes a joined connection, a tunnel or a streamed answer that the watch ends.
An HTTP/2 connection to the proxy stays open for its other calls when one of them ends, unless the grant of the connection's own password has ended.

The proxy writes one line at INFO for each call that the watch ends, with the status and the reason: `airlock proxy: a carried call its grant no longer carries`, `airlock proxy: a joined connection its grant no longer carries`, `airlock proxy: a tunnel its grant no longer carries` or `airlock proxy: a plain forward its grant no longer carries`.
The line of a tunnel or a plain forward names the host and no path.

A request can wait before it leaves for its service, for its body or for its secret's value.
Directly before it leaves, the proxy reads its grant once more where the last read of it began more than 4 seconds ago, and asks Dispatch once more whether it holds the grant's person where the request asked that more than 5 seconds ago.
It refuses the request as it refuses a new one.

A watch read is no answer for a request.
Each request on a connection reads its grant for itself, so the proxy refuses a revoked grant's placeholder at the next request.
A watch read that did not happen does not refuse or serve a request either.

`broker_airlock_carried_calls` counts the calls that a pod carries now ([Metrics](#metrics)).
Each call to a bound host counts while it runs, so the gauge includes the requests in flight, and so do each tunnel and each plain HTTP request.
`broker_airlock_carried_grants` counts the grants that those calls depend on.
Each of those grants has one watch, which begins at most one read of the grant in each of its 4-second intervals.
A call handled for another grant of its session counts once in the calls gauge, and once for each of its two grants in the grants gauge.

### The value read

The broker reads the stored value of each `github-app`, `github-app-kms`, `github-installations`,
`google-login`, `google-service-account`, `google-session`, `azure-login`, `anthropic-federation`,
`tailscale-federation`, `slack-login` and `userdata`
secret once for each version and type of it that a pod lists and has not
checked, at the pod's first load too, and decodes the value as that type's minter does. It drops
the value at once: no value is written, logged, counted or kept. It reads no value of a secret
that has no type this way. Each read counts as `read="value"` in
`broker_policy_store_reads_total` ([Metrics](#metrics)). So a pod reads each such secret once
after it starts, and once more for each new version or type, and never at each reload.
A signed reread can make a fresh value read to confirm the version for a caller the policy permits.
That read counts as `read="value"`.
A `github-app-kms` value that decodes is checked against its upstream too, when its binding (an
App and a key version) becomes the App's current one in that pod, and not again while it stays
current: Cloud KMS signs one App JSON Web Token with the key version it names, and GitHub's
`GET /app` must answer the App it names
([A GitHub App key in Cloud KMS](/legion/broker/concepts/#a-github-app-key-in-cloud-kms)).
A key version GitHub answers another App for is refused as a value the decoder refuses is, below;
a check that could not reach Cloud KMS or GitHub is a read that fails, below, and its retries are capped.

A value the decoder refuses makes the secret unservable as `value-malformed` from that load,
before any mint: one `agent secret policy refused` line and one `broker_unservable_secrets`
series. So does a stored value that is not text, which no minter can read either: an empty value
or one stored as binary alone on Secrets Manager, and a payload that is not valid UTF-8 on Secret
Manager. That is a refusal of the value and no failed read, so it writes no
`agent secret value read failed` line and is not read again at each load. A live grant of the
secret releases nothing (`GRANT_NOT_LIVE`).

The refusal holds while the store lists that version, until a read under a new type
decodes the value. A new version, or a retag of the type, is read and decoded again,
so when `agent-secrets secret set` stores a value that decodes, the reread that follows the write
serves the secret again and writes one `agent secret policy no longer refused` line. A mint whose
minter cannot read the value refuses the secret in the same way, so a pod whose load could not
read the value still refuses the secret at its first mint. That refusal is of the version and
type the release read the value under. When a load or a reread has listed another one since,
a retag's among them, the mint refuses nothing, and the broker decodes the value under the new
one.

On Google Secret Manager, a typed value read also fails when the payload returned by `versions/latest` is from a different version than the metadata listed.
A failed read, including a permission error, timeout or version mismatch, leaves the broker to try the value again at the next load.
The secret keeps its state, but for a
`value-malformed` refusal of an older version: a failed read of a version the store listed since
ends that refusal, so the broker serves the secret again, and a mint whose minter cannot read the
new value refuses it again. The first failure writes
`agent secret value read failed; its state kept`, and the read that succeeds after it writes
`agent secret value read succeeded again`. The read needs no permission the broker lacks, since
a release reads the same value ([What it depends on](#what-it-depends-on)). The `version` these
lines name is the store's own: Secrets Manager's version id, Secret Manager's version number, and
`memory-<n>` over the memory store.

A check of a `github-app-kms` binding that could not reach Cloud KMS or GitHub is a failed read too, and is made again at each load until three checks in a row of that App and key version have failed in one broker process.
The pod then parks the check and writes one `broker: a github-app-kms secret's App check failed 3 times in a row and is parked` line at WARN, with the secret, the App, the key version, the last error, `next_try` and `hourly_until`.
A parked binding's value is still read at each load, and the check is made again only at these moments:

- for the 24 hours after the park, the first load or reread an hour or more after the last check, and the first load under each new policy version;
- after those 24 hours, a staged pod's own load, a load under a new policy version, or a reread of the secret, at most once an hour;
- at activation, once, before a staged pod serves;
- at the next load or reread after another check of the same App and key version passed in that process, such as a release's own check before its first call, which costs GitHub no second `GET /app`.

The check that passes, or that GitHub answers another App for, ends the park.
A new process starts with no park, so a restart checks each binding again.
Meanwhile a release still checks the binding itself before its first call.

### The mint retry

A minter's call to GitHub, Google or the cluster's Kubernetes API (an `azure-login` secret's
TokenRequest mint) is made again when another attempt can succeed: an answer of
500 or above, a `408` (the upstream timed the request out), a rate limit (a `429`, GitHub's
`X-RateLimit-Remaining: 0`, or a GitHub or Google body naming a rate limit), or a call or a read of
its answer that failed while the caller's request was still open. Kubernetes rate limits are
read from HTTP `429` alone; its diagnostic body can echo a ServiceAccount name.
A signature the broker asks of Cloud KMS is outside this retry: it has 10 seconds in all, and counts
in no `broker_mint_attempts_total` attempt.
The broker does not retry a `4xx` that is no
`408` and no rate limit, a call whose request its caller ended, an answer larger than the minter
reads, or a `2xx` or `3xx` answer other than the one the call asked for. The exchange of an
`anthropic-federation` or a `tailscale-federation` secret is not sent again, whatever the answer and also
when none comes. One more call is not
retried: the GitHub token request that the check of a GitHub profile before the approval request
makes, once it was sent and got no answer, since GitHub may have received it whole and minted a
token that the check will never hold, whatever the broker's own write reported. The same call
that GitHub answered, a `5xx`, a `408` or a rate limit, is retried as any other call is: its
answer names no token, and the check revokes the token a later attempt mints, as it revokes every
token it gets. The same call that failed before a connection, because its name did not resolve,
its connection or a proxy's tunnel could not be made, or the broker did not trust GitHub's
certificate, minted nothing and is retried too. A TLS record error or alert after the handshake
counts as a failure after the request went out; a TLS failure during the handshake comes before
a connection, so the call is retried.
The revokes of a give-back, which return to GitHub a token a release minted and, since it failed,
handed to nobody, are made once each and never retried, so they take nothing from the retry budget
below.
A token that a scope of a `"value": "token"` profile holds behind the airlock is never given back,
since the proxy's calls of every grant of the scope use it. A revoke GitHub does not confirm is
logged, and its token lapses within its hour.
The installations listing that a release behind the airlock reads in place of a mint is retried as
a mint's calls are, and counts in no `broker_mint_attempts_total` attempt, since it mints nothing.
Each broker process holds an App's listing for 10 minutes, and lists again at once for a release
that needs an account the held listing does not show.

- Each call gets at most 3 attempts, each under a 5-second timeout.
- Before the second attempt the broker waits a time drawn at random from 0 to 2 seconds, and
  before the third, from 0 to 4 seconds.
- A wait the upstream names takes the place of that draw: `Retry-After`, in seconds or as an HTTP
  date, or GitHub's `X-RateLimit-Reset` when `X-RateLimit-Remaining` is `0`. The broker waits it
  in full when it fits in what is left of the mint's 10 seconds (the next item) and the request's
  deadline leaves it and an attempt after it (the item after), and otherwise ends the mint with no
  further attempt. A rate limit that names no wait counts as 60 seconds, so it ends the mint. A
  wait longer than an hour counts as an hour, the longest GitHub asks for, since GitHub counts its
  primary rate limits per hour; that ends the mint too. A negative wait counts as none.
- One mint waits at most 10 seconds in all, over every call it makes. A GitHub mint makes several:
  a page of installations, a token for each owner, perhaps one more without `actions`, perhaps a
  revoke.
- The first attempt of each call is made whatever time is left before the request's deadline, and
  a deadline that ends it fails the mint as `upstream` with `attempts=1`. A retry, its wait and the
  attempt after it, is made only when more than the wait plus 5 seconds is left, since an attempt
  can take its whole 5 seconds; otherwise the call ends with its last attempt's failure, as a spent
  10 seconds ends it. The first attempt is not held to this rule because a caller whose whole
  bound is 5 seconds or less, as each mint of the check of a GitHub profile before the approval
  request is, could otherwise never mint at all.
- Every retry of the process takes one from a budget of 60, which gains one back each second. When
  the budget is spent, a call that fails ends its mint at once.

A release has 25 seconds in all ([Request bounds](#request-bounds)), so its mint may not have the
time for every attempt. With each attempt taking its whole 5 seconds and each wait at its ceiling
(2 seconds, then 4), a call's three attempts end 21 seconds after the call starts: all three fit
when the mint starts less than 4 seconds after the release starts. A mint that starts later, or a
later call of the same mint, gets fewer: one that starts 5 seconds in makes 2 attempts, and one
that starts 13 seconds in or later makes 1. A shorter wait or a quicker answer leaves more time.

Each attempt counts in `broker_mint_attempts_total` ([Metrics](#metrics)), and a mint that fails
logs `broker: mint failed` with the attempts its last call made. A caller that gives up closes its
request, and that stops the retry at once. The mint of a token that a scope of a `"value": "token"`
profile shares goes on, since other reads can wait for it.

## Metrics

The broker serves its metrics in the Prometheus text format at `GET /metrics`, on a port of its
own: `BROKER_METRICS_LISTEN_ADDR`, by default `127.0.0.1:13382`. The same port serves `GET /livez`,
the NATS auth service's liveness (below). The API's port serves neither, and the metrics port
serves nothing else: every other path answers `404`, and a method other than `GET` or `HEAD`
answers `405`. The boot binds it after the API's port, the airlock's proxy port and the edge and logs
`broker metrics listening addr=<host:port>`, and a pod that cannot bind it does not start. A
draining pod goes on answering scrapes through its drain, and the port closes with the others.

The default address answers on the pod itself alone, so a scraper in another pod needs an address
it can reach, such as `0.0.0.0:13382`. Let that scraper alone reach the port, and never route it
through the address callers reach the broker at: `broker_unservable_secrets` names the store id
and the owner of each secret the broker refuses, which tells whoever reads it whose secrets the
store holds and which of them are broken. No metric holds a value, a token or a name a caller
typed: each code is one the broker chose, a secret's name reaches a label only from the store's
own listing, and a profile's name only from the profiles file.

| Metric | Type | Labels | What it holds |
| --- | --- | --- | --- |
| `broker_answers_total` | counter | `outcome`, `code`, `caller_class`, and `port` on the edge's | Each answer the broker's code writes on the API port, on the edge and on the airlock's proxy port. The edge's samples carry `port="edge"`, and the API port's and the proxy port's carry no `port`, so `broker_answers_total{port!="edge"}` reads the private ports alone and an alert on refusals there is not fired by traffic from the internet. The answers Go's HTTP server writes itself before that code runs are not counted ([Refusals and the answer id](#refusals-and-the-answer-id)). `outcome` is `served` (below 400), `refused` (a refusal the `broker: answer refused` line records, and at the edge also the `404` and `405` its router answers, which write no refusal line), `rate_limited` (a `429`, and the device grant's `slow_down`), `pending` (the device grant's `authorization_pending`, a machine's poll while its person has not decided), `cancelled` (an answer to a request whose caller went away before the broker finished it, which writes no line: a held read of a request, `GET /v1/requests/{id}?wait=`, whose caller went away before its wait ran out or in the half second after it, and a session's reread, a release of a grant's values, a read of the pending list, an OAuth request (a token revocation, `POST /v1/oauth/revoke`, among them) and a grant's revoke whose caller went away; one that reached the broker's bound first, 45 seconds or its route's shorter bound ([Request bounds](#request-bounds)), is `failed`, with its line; a read of a request with no wait is never counted here, and one whose caller left while the broker looked its enrollment up or recorded its proof's jti is `failed`, under `caller_class` `unauthenticated`, with the `verify proof failed` line) or `failed` (500 and above, but a `cancelled` one). The airlock's proxy port counts a caller-ended answer as `cancelled` too: an answer of 500 and above that the proxy wrote itself, not one it carried, to a command that had closed its connection or ended its request first, such as the `503 GRANT_UNREADABLE` or `503 HOLD_UNCHECKABLE` of a read whose command went away, which writes the proxy's caller-ended line at INFO in place of its ERROR line ([Health and logs](#health-and-logs)); one whose read the proxy's 25-second bound ended is `failed`. `code` is a refusal's code, as its line names it, or the code the airlock's proxy port names for a failure of its own, such as `UPSTREAM_UNREACHABLE`. Every other answer's `code` is `HTTP_<status>`. `caller_class` is as the refusal line names it. A call the proxy carried to a service counts as `served`, with the service's own status as its `HTTP_<status>`. |
| `broker_mint_attempts_total` | counter | `type`, `app` on a GitHub App's mint, `outcome`, `attempt` | Each attempt of each call a minter makes to GitHub, Google, Tailscale or the cluster's Kubernetes API ([the mint retry](#the-mint-retry)). `type` is the secret's type. `app` is the GitHub App's id for a `github-app` or `github-app-kms` mint, and absent on every other attempt, a give-back's revoke among them. `outcome` is `ok`, `upstream` (an answer of 500 or above, a `408`, no answer, an answer it could not use, or no answer before the caller's deadline, such as the broker's bound on the request, [Request bounds](#request-bounds)), `rate_limited`, `refused` (a `4xx` that is no `408` and no rate limit) or `cancelled` (the caller went away). `attempt` is `1`, `2` or `3`. An App's `rate_limited` series are served at 0 from its first mint, so a rate-limited attempt counts in `increase()` once a scrape has read that 0; one before that scrape, such as an attempt of the first mint itself, starts its series above 0 and does not count. A rate limit GitHub answers with a `403` or a `429` also writes a `github_quota_refusal` line, which has no such gap, and also a `github_quota_inspection_gap` line where the broker could not read the body ([Health and logs](#health-and-logs)); a `422` naming a wait, and a rate limit of Google or of the Kubernetes API, count here and write neither line. |
| `broker_scope_token_releases_total` | counter | `profile`, `outcome` | Each read the airlock's proxy makes of a grant's GitHub `"value": "token"` profile. `outcome` is `hit` for a shared token or `miss` for a mint. A hit makes no attempt in `broker_mint_attempts_total`. A read whose mint failed is not counted, nor is a read of a `github-installations` profile, whose token is stored and not minted. |
| `broker_scope_token_checks_total` | counter | `result` | Each check of a scope's token after GitHub answered 401 to a call the proxy carried with it, one `GET /installation/repositories?per_page=1` to GitHub each, which no proxy call line records. `result` is `live` (GitHub honours the token), `ended` (GitHub refused it too, and the broker dropped it) or `error` (any other answer, or none). A check GitHub refuses for a rate limit is an `error` here and writes a `github_quota_refusal` line, and also a `github_quota_inspection_gap` line where the broker could not read the body ([Health and logs](#health-and-logs)). |
| `broker_unservable_secrets` | gauge | `secret`, `reason`, `owner` | One series of value 1 for each secret the broker refuses to serve now. `secret` is the secret's whole name in the store, or `profile:<NAME>` for a refused profile, as the `agent secret policy refused` line names it, `reason` is that line's reason, and `owner` its owner tag, empty for `owner-tag-missing` and `owner-tag-malformed`. A secret that becomes servable, or leaves the store, is gone from the next scrape, and a reread of a name nobody created adds no series. Nor does a secret waiting for its value in the ten minutes after its creation (`agent secret policy waiting for a value`), which is no refusal, nor a source served only through its profiles, nor the ordinary grades' GitHub App secret while it has the shape the broker reads it in: no `owner` tag, no `tier` tag, a GitHub App type and a current value ([Ordinary Linux grades](#ordinary-linux-grades)). |
| `broker_airlock_value_entries` | gauge | | The grant entries whose real values the airlock's proxy holds on this pod now ([The airlock's value cache](#the-airlocks-value-cache)). An access token the proxy exchanged for an `azure-login` name is part of its grant's entry and does not count on its own. It falls by the count each `Cipher-Proxy-Values-Removed` header of this pod reports, and it is 0 on a pod that holds no grant's values. A broker with no airlock proxy port exports no such gauge. |
| `broker_airlock_carried_calls` | gauge | | The calls that the airlock's proxy carries on this pod now ([The watch of carried calls](#the-watch-of-carried-calls)): each call to a bound host while it runs, a WebSocket the proxy joined, a streamed answer and a long poll among them, and each tunnel and plain HTTP request to a host no grant binds. It is 0 on a pod that carries no call. A broker with no airlock proxy port exports no such gauge. |
| `broker_airlock_carried_grants` | gauge | | The grants that the calls this pod carries now depend on, one watch for each, which begins at most one read of its grant in each of its 4-second intervals for all of its calls ([The watch of carried calls](#the-watch-of-carried-calls)). A call handled for another grant of its session depends on two grants and counts for each. It is 0 on a pod that carries no call. A broker with no airlock proxy port exports no such gauge. |
| `broker_airlock_github_calls_total` | counter | `installation`, `profile`, `repeat` | Each call that the airlock's proxy on this pod sent to the GitHub API host and that GitHub answered, a `304` among them: each call it forwarded, and each owner lookup (`GET /repositories/{id}`) it sent to forward one; a lookup the owner cache answered sent nothing and counts nothing ([GitHub calls and repeats](#github-calls-and-repeats)). `installation` is the id of the GitHub App installation whose token the call carried, from the value generation the proxy selected, and empty for a credential of no installation. `profile` is the configured profile or secret name the call was handled for, and for an owner lookup that of the call it was sent for. `repeat` is `true` for a `GITHUB_READ` REST `GET`, an owner lookup for a `GITHUB_READ` call among them, that GitHub answered `304`, or of a URL that GitHub already answered a `GITHUB_READ` REST `GET` of the same grant for on this pod in the same UTC hour, the hour each answer arrived in, and `false` for every other call. No label holds a credential, a placeholder, a grant id or a URL. A broker with no airlock proxy port exports no such counter. |
| `broker_unusable_stored_session_names` | gauge | | Distinct invalid session names counted at startup, once per storage column. While the database of the NATS login's own tables is away, it counts the broker's own tables alone. No sample before the count completes or if the read fails. |
| `broker_policy_store_reads_total` | counter | `read` | Each call the policy makes to the secret store, a failed one too: `list` for a load of the whole namespace, `describe` for one secret read on its own, by a reread or by a load, which describes each source whose listing differs from the committed head's and each name a reread or an earlier describe changed within the store's listing lag, and `value` for one type secret's value ([the value read](#the-value-read)). It is how to see that this pod read the store: a load, or a reread asked of this pod, whose secrets it serves, writes no line for the read itself; one that adopts a revision this pod did not hold writes `broker: policy revision` ([Health and logs](#health-and-logs)), and one that validates the revision it holds writes nothing. A reread another pod fanned out to this one writes `broker: reread a secret a peer fanned out` once it has run, whatever it found ([Health and logs](#health-and-logs)), and counts as a `describe` here as the pod's own rereads do. On Secret Manager each of them spends the project's read quota. A `list` is one `ListSecrets` for each page and one `GetSecretVersion` for each secret, and a `describe` is one `GetSecret` and one `GetSecretVersion`. A `value` is one `GetSecret`, or none when this pod read that secret in the 30 seconds before, and then the `AccessSecretVersion` that reads the value, which counts against Secret Manager's separate access quota. |
| `broker_policy_revision` | gauge | | The committed policy revision this pod last adopted, an exact integer; each adoption also writes `broker: policy revision` ([Health and logs](#health-and-logs)). Pods at different values serve different policies until the one behind adopts the head. |
| `broker_policy_age_seconds` | gauge | | The age, read from the database at each scrape with a two-second limit, of the shared full validation of the head, when that validation's revision is this pod's adopted revision; `NaN` when it is not, when no full load validated the head, or when the read fails. At 600 seconds or older, approvals and releases answer `503 POLICY_STALE` at once, with no load; at `NaN` because this pod is behind a head it can reach or no full load validated the head, each takes one catch-up load and refuses only if the head is still unvalidated or moved again after it ([The revision fence](#the-revision-fence)). |
| `broker_group_members_age_seconds` | gauge | | The seconds from the `as_of` of the set of group members this process holds ([`PUT /v1/groups`](#what-to-run)) to the pod's clock, at each scrape; `NaN` while the process holds no set a sync told. No decision reads the set yet. After 15 minutes no group in the set counts as fresh, so set an alert below that age. |
| `broker_nats_callout_decisions_total` | counter | `kind`, `outcome`, `reason` | Each NATS connection the auth service answered, where the broker runs it. `kind` is the credential the connection presented: `session`, `service`, `clickhouse` or `none`. `outcome` is `admitted` or `refused`, and `reason` is a refusal's one fixed word (empty when admitted), such as `waiting_bound` for one refused at once because the replica already held 1024 requests waiting for a decision, `service_ended` for a service whose pod or account the operator has ended, `hold_unknown` for a client other than the operator and the `connection-cut` login refused while the NATS writer hold's row cannot be read (`BROKER_NATS_HOLD_READ` true only), or `connection_cut_held` for the `connection-cut` login while that row reads `held`. With `BROKER_NATIVE_NATS_URLS` set, this counter, the next one and the two gauges below that name a login level have a second series for the new servers, with the label `hub="native"`, and the series of today's servers have no such label. On the new servers `no_account` is a program that has no account there, and on either set `path_not_here` is a session on a mail path that those servers do not let in (`BROKER_NATS_PATHS_LET_IN`): its host needs the address of the other set. |
| `broker_nats_callout_seconds` | histogram | | How long the auth service took to answer one connection, from the request reaching the replica. Its buckets straddle the decision's 1.5-second budget and the two seconds the hub waits for an answer. |
| `broker_nats_callout_dropped_total` | counter | `reason` | Each authorization request the auth service answered not at all; the hub refuses that client at its own timeout. `reason` is `past_bounds` (the replica already held 1024 requests waiting and 1024 being refused), `hub_gave_up` (the hub had stopped waiting for the answer, read from the hub's own clock, so no skew between the broker's clock and the hub's counts here), `unopened` (not sealed to the service's curve key), `not_a_request`, `pending_limit` (dropped by the NATS client on arrival, past the subscription's pending limits; one dropped while the auth service leaves a queue is not counted), or `too_large` (over 32 KiB as it arrived). The count moves every second whether or not the log takes writes. The broker logs the first drop in a minute, at WARN, `natscallout: dropped authorization requests unanswered` with each reason's count since the last such line and each reason's first drop (`<reason>_first`); a replica that stops logs what it counted since its last line. |
| `broker_nats_callout_hold_unknown` | gauge | | 1 while the auth service's last reading of the NATS writer hold's row was unknown: no row, a row no key of `BROKER_NATS_HOLD_SIGNING_KEYS` signed, a gen below the one this replica already read, a phase outside `released`, `prepare` and `held`, or a failed read. Every client but the operator and the `connection-cut` login is then refused `hold_unknown`, so it alerts. 0 otherwise, and 0 on a broker whose `BROKER_NATS_HOLD_READ` is false, which reads no row. |
| `broker_nats_callout_login_level` | gauge | | The login level at which this pod's NATS auth service answers its hub, or -1 while it answers at none: before the hub's first answer, while it has no connection to the hub, and while the hub refuses it. |
| `broker_nats_callout_login_refused` | gauge | | 1 from the hub's refusal of each login level the auth service offers, or of its key, until the hub accepts one. The pod answers no NATS client in that time, so it alerts. 0 otherwise. |
| `broker_nats_path_pool_connections` | gauge | `pool`, `state` | The connections of the database pool over which this pod reads the sessions' mail paths and their lists of projects. `pool` is `paths`, the pool of `BROKER_NATS_PATH_POOL_SIZE` connections, or `login` on a broker without `BROKER_NATS_URLS`, which reads them over the pool of the login's own tables. That pool serves other work too, and both metrics count it. `state` is `busy`, `idle` or `opening`. While `busy` equals the size of the pool, the next read waits. |
| `broker_nats_path_pool_waits_total` | counter | `pool`, `result` | Each request for a connection of that pool that did not get one at once. `result` is `served` (a connection came free or opened in time) or `gave_up` (the time ran out before, or was over when the request came, or the caller left). Where `gave_up` rises while connections are idle, the time of the requests went elsewhere or their callers left. Where a read of a path or a list ran out of time, the log says how much time it had ([The login's own database](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/nats-hub.md#the-logins-own-database)). Where the caller left, the log says nothing. |
| `broker_nats_callout_reads_total` | counter | `read`, `result` | Each database read that a sign-in at the hub, or the mail path of a session's token, needs. Sign-ins at the same moment share one read of `stop_record` and one of `end`, and each of them counts. `read` is `token` (the record of a session's token, in the broker's own database) or, in the database of the login's own tables, `stop_record` (the NATS writer hold's row), `path` (the session's mail path), `project_list` (the list of projects that the session's connections hold), `label_key` (the key of the connections' labels) or `end` (whether the operator has ended a service's pod or account, read only where the broker cuts connections). `result` is `ok` (the database answered, whatever follows for the sign-in), `no_answer` (it could not be reached, was not in time or answered with an error), `no_row` (the row that has to be there is missing) or `bad_row` (the row came, and it does not read or does not pass its check). `label_key` is read once, so it has one `ok`, and each sign-in refused because the key is not read yet counts with the result of the last try. A read whose caller left before it was over is not counted. Each pair that can happen stands at 0 from the start, so the first failure is an increase. |
| `broker_nats_cut_overdue_total` | counter | `reason` | Each ended right whose connections were not known to be gone 8 seconds after a look first found it, once in each pod. `reason` is `server_silent` (a server of `BROKER_NATS_SERVER_NAMES` or `BROKER_NATIVE_NATS_SERVER_NAMES` gave no whole list of its connections in time), `server_unnamed` (a server answered that its set's setting does not name), `connection_stays` (a server still listed a connection) or `kind_unknown` (a newer release wrote the end, and this one does not know what it ends). |
| `broker_nats_cut_looks_late_total` | counter | `part` | Each look that began more than 4 seconds after any pod was last done with one. `part` is `hub`: the ended rights are read and the hub's servers are asked. The first look after a time without any broker counts too. |
| `broker_nats_cut_last_look_timestamp_seconds` | gauge | `part` | When any pod was last done with a look, by the database's clock, as this pod last read it. 0 until it has read one. |
| `broker_nats_cut_unlabelled_total` | counter | | Each connection of a session or a service that a look found without a label. Nothing tells whose it is, so it was cut with the first right that ended. |

Each pod counts its own answers, attempts and reads, from zero at its start.
[Run the broker locally](/legion/broker/guides/run-locally/#read-the-log-and-the-metrics) shows a
scrape.

### What to alert on

Alert on a metric where one holds the condition, not on the text of a log line; none of the alerts
below reads one. A policy line is written when a secret's state changes, so a filter on it sees
the change but not how long the state stands. A refusal line is written for each refused answer
but those the edge only counts, and the answer counter counts each of them, those included,
without depending on the wording of a line. No metric counts a pod's failed request for its
proxy's intermediate, so [Health and logs](#health-and-logs) names its line,
`proxy intermediate request failed`, as the one to alert on. The window, the threshold, how long
a condition must hold and what happens when no series matches are settings of the alert, not of
the broker.

- **A secret or profile the broker cannot serve:** the managed components open one incident when any replica reports `broker_unservable_secrets` within a minute. The labels `secret`, `reason` and `owner` identify the affected entries. A pod drops its series when the entry becomes servable, waits for its first value, or leaves the store.
- **A rise in refusals:** `broker_answers_total{outcome="refused",port!="edge"}`, excluding
  `REQUEST_PENDING` and `PROXY_CREDENTIAL_INVALID`. An ordinary proxy authentication challenge
  counts as `PROXY_CREDENTIAL_INVALID`. Alert separately on private `REQUEST_PENDING` answers
  to see callers retrying requests that still await a decision. The edge's refusals come from
  anyone on the internet at any rate, so watch them, if at all, in an alert of their own.
  The managed components count across all replicas and alert at 21 general refusals or 21 answers reporting a pending approval in 15 minutes. Use `code` and `caller_class` to investigate the count. A pod that restarts counts from zero again. A caller that repeats one refusal can open a ticket.
  The `broker: answer refused` lines of the incident's code say whom to fix
  ([Refusals and the answer id](#refusals-and-the-answer-id)). On the Airlock proxy port,
  `client_address` names the client even when the refusal, such as `GRANT_NOT_LIVE`, has no caller.
- **Failed broker answers:** the managed components alert at six failures on the private API and Airlock in five minutes. The public edge and caller cancellations are excluded. An Amazon load balancer also reports target 5xx responses on its own alarm.
- **A NATS writer hold the broker does not know:** `broker_nats_callout_hold_unknown`, 1 while a
  pod's auth service last read the NATS writer hold's row as unknown ([Metrics](#metrics) lists
  the cases), and so refuses every client but the operator and the `connection-cut` login `hold_unknown`. Each pod reads the row
  for itself, so take the largest value across pods and alert while it is 1. A broker whose
  `BROKER_NATS_HOLD_READ` is false reads no row and reports 0. Every session and every other service is
  refused while it stands, so this alert is a page rather than a ticket.
- **A connection that is not cut in time:** `broker_nats_cut_overdue_total`, where the broker cuts NATS
  connections. A right has ended, and 10 seconds later its connections may still receive messages.
  Take the largest increase across pods over a few minutes and alert on any, since each pod counts the
  same end. `server_silent` says that a server of either set is down, stands still or is not in its set any
  more, or that the NATS writer hold is held: the broker then gets no new login at today's servers, and cuts nothing there once its last one has ended, `server_unnamed` that `BROKER_NATS_SERVER_NAMES` or `BROKER_NATIVE_NATS_SERVER_NAMES` lacks one, `connection_stays` that a server
  does not end a connection when it is asked to, and `kind_unknown` that an older release runs beside a
  newer one or after it: only the newer one can carry out such an end, so go forward to it. The WARN line `broker: the NATS connections of ended
  rights are not known to be gone 8 seconds after the find` names the servers. This alert is a page.
- **A cut that does not look:** alert on an increase of `broker_nats_cut_looks_late_total`, and when
  `time() - max(broker_nats_cut_last_look_timestamp_seconds)` is above a minute. The counter rises when a
  look comes late, and the gauge stands still when none gets through, as while the database of the
  login's own tables or the broker's own is away. One increase after a time without any broker is no fault.
- **Losses of access that do not arrive:** alert when `max(envoy_dispatch_access_loss_oldest_seconds)` is
  above 60. Dispatch serves this gauge: the age of the oldest loss of access that it has not told the broker yet, 0 while there is none.
  Until the broker is told, the tokens of a person who lost a project stay good and nothing is cut.
  The gauge is there from Dispatch's start, so alert too when it is missing.
- **Connections without a label:** an increase of `broker_nats_cut_unlabelled_total` by more than 10 in
  a minute. The auth service labels each connection that it admits, so one release or one server lets
  them in without it, and each cut then also ends good ones.
- **A hub that refuses the auth service:** `broker_nats_callout_login_refused`, 1 while the hub refuses
  each login level that the pod's auth service offers, or its key. That pod answers no NATS client.
  While each pod reports 1, no client that signs in through the auth service gets in anew, so alert as a page. Write that
  page for the series without the label `hub` (`{hub=""}`): the one with `hub="native"` is 1 while the new servers refuse the
  service, which keeps no one from today's. The log line
  `natscallout: the hub refused the NATS auth service, which answers no client until the hub accepts it`
  names the cause in `detail` and the offered levels in `levels`. The hub's page says how to go back:
  `packages/envoy/infra/docs/nats-hub.md`, "The login level".
- **A policy nobody validates:** `broker_policy_age_seconds`, the age of the head's last shared
  full validation as each pod sees it. At 600 seconds or more, that pod's approvals and releases
  refuse with `503 POLICY_STALE` at once, with no load; at `NaN`, because the pod is behind a head
  it can reach or no full load validated the head, each takes one catch-up load and refuses only if
  the head is still unvalidated or moved again after it. Take the smallest value across pods, since
  one pod's full load validates the head for every pod at that revision, and alert when it stays at
  or above 600 seconds, or `NaN` on every pod, for a few minutes. Approvals and releases stop while
  it stands at 600 seconds or more, so this alert is a page rather than a ticket.

## Running more than one pod

Nothing in a broker process is private to it but its cache of the policy and its rate-limit
buckets, so a deployment may run several identical pods behind one address. A sign-in to the
approval page is held in the browser's cookie until its callback and its session in Postgres, so
any pod finishes any sign-in and honours any session. What it has to set,
and what it gets:

**The stop budget its grace period must cover.** On SIGTERM `/healthz` answers `503 SHUTTING_DOWN`. The broker spends up to 10 seconds confirming the replica’s draining status. If it answers NATS logins, it allows up to 20 seconds for that callout to close.
The broker continues to serve during `BROKER_DRAIN_SECONDS`, five seconds by default, while routing removes the instance. A second signal ends this wait early.
It stops accepting and gives requests in flight up to 60 seconds. This covers the 45-second request deadline and the 15 seconds that a handler has to write its answer.
The broker allows up to 15 seconds for the replica loop to end and remove its `policy_replicas` row. If a request or callout may still be running, the row stays until a later process in the same task or pod proves its predecessor exited. [The revision fence](#the-revision-fence)
The broker allows five seconds for resource cleanup. The startup log reports `total=95s` with defaults, or `total=115s` with the NATS callout. Add platform margin and any pre-stop hook to that total.

**`/healthz` as the readiness probe, and as nothing else.** A liveness probe on it has the kubelet
kill the container in the middle of the drain, which is what the drain exists to prevent
([Health and logs](#health-and-logs)).

**`/livez` on the metrics port as the liveness probe, where the broker runs the NATS auth
service.** It answers `200` while the service's loop has turned in the last ten seconds, and `503`
with a line naming how long ago it last turned once it has not; a broker that runs no auth service
answers `200`. A stalled replica keeps its place in the hub's queue group and is sent requests it
never answers, so the probe must read the status: a probe that only checks the port answers passes
a `503`. Probe it on the metrics port, which a pod must make reachable to the kubelet (the default
address answers on the pod alone), every five seconds with three failures before a restart. Unlike
the `/livez` of `envoy-dispatch` and `envoy-listener`, which answer `204` reading nothing, this one
reads the service's own heartbeat, which a decision that never ends stops.

**More Postgres connections per pod than the pool's own, and two on a session-mode path.** The
fan-out below listens on a connection of its own, and so does each process's copy of the set of
group members (`PUT /v1/groups`), which follows every write on the channel `broker_group_members`.
Each is held for as long as the process runs and outside whatever `pool_max_conns` sizes, since a
`LISTEN` ends when a pooled connection is recycled. A third one opens when an operator ends a pod or an
account, so that requests of the ended one cannot keep the end out by holding the whole pool.
Count three extra connections per pod against
the database's connection limit. A broker with
`BROKER_NATS_URLS` keeps more open: a pool for the sessions' mail paths and lists of projects
(`BROKER_NATS_PATH_POOL_SIZE`, default 8), with `BROKER_NATS_HOLD_READ=true` one for the read
of the writer hold (`BROKER_NATS_HOLD_POOL_SIZE`, default 2), and with `BROKER_NATS_SERVER_NAMES` one of
3 for the ended pods and accounts and for the looks that cut connections. So count ten extra
connections per pod for it, two more with the hold and three more with the cut, and more where you raise
the settings. With `BROKER_NATS_LOGIN_DATABASE_URL` these pools stand in that database, and
the count here is three again. Give the broker a session-mode path to Postgres:
a transaction pooler (pgbouncer in transaction mode, RDS Proxy) hands each transaction whichever
backend is free and carries no long-lived `LISTEN`. A pod that cannot hold the two `LISTEN` connections still
boots and still serves; each listener redials for as long as the pod runs. Every connection the broker
opens sends `default_transaction_isolation = 'read committed'` and `jit = 'off'` in its startup message,
so a pooler on that path must pass both: PgBouncer refuses a startup parameter it does not track unless
`track_extra_parameters` names it, and a name in `ignore_startup_parameters` drops it. Without the first,
the broker runs at the database's default isolation. Without the second, PostgreSQL can compile the read
of a large batch of tokens again at each call, which takes longer than the read: switch `jit` off for the
database then. The two pools above also send `enable_seqscan = 'off'`.
PgBouncer refuses that one with `unsupported startup parameter: enable_seqscan`, and then no session
gets in at the hub, and with `BROKER_NATS_HOLD_READ=true` nobody but the operator. The log has the error
in the warning
`the NATS login's database: connections without the statements of a login`.
With the name in `ignore_startup_parameters` sessions get in, but a sign-in can read whole tables by a
plan from the time when they were nearly empty.

**A reread that reaches every pod, draining ones included.** `POST /v1/secrets/{name}/reread`
rereads the secret on the pod the load balancer picked and then, once that pod has put the tags it
read in force (a session's `200` answer, a `503 REQUEST_ENDED` whose request ended during the value
read alone, or the reread that runs after the `202` a call with no proof is answered), tells every
other pod serving the same database to reread the same name, over
Postgres `LISTEN`/`NOTIFY` on a channel of its own. So one call puts a retag in force across the
fleet within seconds rather than at each pod's own next five-minute reload, and it needs no
infrastructure beyond the database the broker already has. A pod that is draining is still one of
those pods: it goes on being sent requests for the whole drain, so its listener and its
five-minute reload both run until the shutdown has answered the last request or spent its 60
seconds, not until the signal. A pod waits for its first successful `LISTEN`
before it binds, up to five seconds, so an address the load balancer can reach is normally an
address a retag can reach; a pod whose `LISTEN` has not succeeded by then logs a warning and
serves anyway, its listener still redialing.
The exception, plainly: while a pod's listener is redialing it hears nothing, and nothing is
caught up when it reconnects, so that pod goes on serving what it last read until its own
five-minute reload. The promise is therefore "within seconds, except while a pod's listener is
redialing, where the next five-minute reload is the backstop". A reread a notification drives
spends no rate-limit token: the pod that served the original call already paid for it.

**The reread limits are three numbers each pod derives from one budget, not one number halved.**
One reread the broker accepts costs the secret store one read on every pod — the pod that served
it, and each peer the fan-out tells — so the fleet's store traffic is `replicas² × the per-pod
rate`, and the two broker-wide buckets' **rate** is the fleet's whole budget divided by that: at
two pods one reread a second, or one every 4 seconds against Google Secret Manager, which leaves
the store exactly the 4 reads a second, and Secret Manager the 120 metadata reads a minute, that
one pod alone was allowed. At three pods it is one every 2.25 seconds, or one every 9; at four,
one every 4 seconds, or one every 16. Each pod does that division itself: its serving clock
counts the pods beating in `broker_serving` at each beat, a count below two counts as two, and a
pod whose count changed logs `broker reread rate` and moves both of its buckets without
emptying or refilling either ([Health and logs](#health-and-logs)).
Their **burst** is not divided at all and stays at ten, because a burst is a
depth and what it admits is one person's write burst, which the replica count does not change,
while what it guards is a transient on each pod's own writer lock — latency, spent once, and
re-bounded by the rate. A burst momentarily lets the fleet accept `replicas × burst` rereads and
each costs a read on every pod, so the store sees `replicas² × burst`: 40, 90 and 160 reads at
two, three and four pods, twice that in metadata reads under Secret Manager (80, 180, 320), which
is 8, 18 and 32 seconds of its 600 a minute — transients, re-bounded immediately by the rate.
That cost grows with the square of the replica count while the rate is already divided by it, so
four pods is the largest count this sizing was chosen for. Above it the rates are derived the
same way and every pod logs a warning naming the count and the store reads a burst then costs,
because a fleet that stays that large wants its budget re-derived against the quota rather than
carrying ten forward unexamined. The **per-address** bucket is derived from them in turn — it
refills at half the rate of the bucket this process mounts, 2 seconds on the default store and 8
under Secret Manager at two pods — so no single address can hold the
fleet's budget at zero on a route that takes no credential. Every other limiter is per process, so
a fleet of N pods allows N times each ([Network and trust](#network-and-trust)).

**A rolling deploy counts one pod more than the Deployment runs.** The pod a surge adds beats
beside the pod it replaces, and a pod that has stopped goes on being counted until its row is
three sweeps old, so a roll of two pods holds the fleet at the three-pod rate for the length of
the roll and can reach the four-pod rate while a stopped pod's row is still live. Nothing has to
be set for that: each pod follows the count it sees and goes back to the two-pod rate within a
few sweeps of the roll finishing. A roll of a four-pod fleet counts five, which is past what this
sizing was chosen for, and each pod logs the warning above once, when its count first goes above
four.

**A roll serves two generations of the broker on one database, so a schema change that one of
them cannot read is staged over two releases.** The per-pod machine login, a launcher credential
for each pod of a ServiceAccount rather than one for the account, was staged so. Migration 0029
added the two indexes it needs and dropped none, and migration 0064 drops the index that held one
live credential for each account. Every broker from 0029 on reads at each token login which of
the two schemas it is on, so the broker before 0064 serves beside it during the roll, and rolling
the image back to it needs no change to the database. An image older than 0029 needs that index
again, and building it fails while an account holds two live credentials: revoke all but the
newest live credential of each account first, with the statements in migration 0064's header.

**Before you roll a broker, read the lease refusal.** A broker whose `BROKER_LEASE_SECONDS` is
too short for its `BROKER_SWEEP_SECONDS` exits at boot instead of serving, and that rule is
stricter than it was: it walks each renewer's own retry schedule rather than counting two thirds
of the lease, so the shortest lease it accepts is 91 s at a sweep of 1 or 5 seconds, 105 s at
10, 225 s at 30 and 360 s at 60.
A pair below that boots a broker of an earlier release and does not boot this one — a 60-second
lease at the default sweep, or anything from 271 s to 359 s at a sixty-second sweep — so raise
`BROKER_LEASE_SECONDS` to at least the figure for your sweep and roll that first.
The refusal prints the figure itself
([when no broker is serving](/legion/broker/concepts/#when-no-broker-is-serving)).

## The renew token check

A pod enrollment is not required to renew with its projected token yet. The broker ratchets each
pod UID instead: every enrollment starts unmarked, its first renewal carrying the pod's token marks
it, and once any enrollment naming a pod UID, live or ended, is marked, a renewal without the token
from every enrollment naming that pod, whichever machine login made it, is refused
`POD_TOKEN_REQUIRED`. A pod on a worker image whose `agent-secrets renew` sends the token
(`--pod-token-file`) marks its UID on its first renewal, so the copied-token gap closes for every
pod UID a current-image pod has renewed under. Until that first renewal a copied token is used
without refusal: seconds, since the Legion daemon logs in with its own token at every start and
enrolls a pod as soon as it is up. A pod that ends before it enrolls never renews with its token,
so its UID stays open as an old-image pod's does. A
pod on an older image never marks its UID: it renews as before, each renewal logged as the first
WARN line above, and the gap stays open for it until the release that requires the token. A pod
UID names one pod for ever, so a mark refuses nothing of another pod, and it keeps refusing a copy
between the pod's role generations and after the pod is gone.

Every deploy order keeps every pod renewing: an older broker ignores the token a newer renewer
sends, and this broker accepts a renewal without one from a pod no enrollment of which has sent
one. That is liveness, not exposure. A grant lasts until its session ends, so a copy renewing an
old-image pod's UID keeps the grant one approval gave it for as long as it renews. So, before or
right after the broker deploys, replace every old-image issue pod: a new worker image does not
replace a running issue pod, so list the pods' images to find them.

```sh
kubectl get pods -n <namespace> -l legion.dev/issue \
  -o custom-columns=POD:.metadata.name,UID:.metadata.uid,IMAGE:.spec.containers[*].image
```

Once that list shows no old-image pod, a token-less WARN line no longer names a pod of yours but a
copy, and for either line the copy is the line's own enrollment: a pod on the current image renews
with its token, so its own rows are the marked ones, and the line names the row that renewed
without it. (Marked rows are a copy's only when the refused pod runs an older image, as the
`projected token required` row above says.) List every enrollment of the line's pod UID with the
machine login that made it; `own` is the line's enrollment, and `subject` is the ServiceAccount a
token login logged in as (none for a login a person approved through a code):

```sql
select o.id = e.id as own, o.id as enrollment, o.pod_token_renewed_at is not null as marked,
       o.revoked_at is null and enrollment_lease_live(o.lease_expires_at) as live,
       c.id as credential_id, c.service, c.subject, c.host,
       to_char(c.created_at at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS') || ' UTC' as issued_at,
       (select ev.login from credential_request_events ev
        where ev.record_id = r.id and ev.event = 'approved') as approved_by
from enrollments e
join enrollments o on o.kind = 'pod' and o.runtime_id = e.runtime_id
join launcher_credentials c on c.id = o.launcher_credential_id
left join credential_requests r on r.id = c.record_id
where e.id = '<the line''s enrollment>'
order by o.created_at;
```

Whose login the line's enrollment came from is its `subject`. A Legion daemon logs in only with
its own ServiceAccount's token, so its login's `subject` is an account `BROKER_SERVICE_LOGINS`
names for its service; a login whose `subject` is none, or an account the setting does not name,
is never the daemon's. A login with no `subject` is one a person approved through a code: a
service login from before token logins (it lasts at most `BROKER_LAUNCHER_CREDENTIAL_SECONDS`
after its approval), since a person's own machine login enrolls no pod. Revoke it on Dispatch's
machine-login page (`/credentials/machine`), signed in: find the row whose **Credential** is the
query's `credential_id`, check that its **Approved by** is the query's `approved_by` and that its
**Issued** time, in the tooltip, is the query's `issued_at` (the tooltip shows that second in the
browser's time zone), then click **Revoke** and confirm. That ends every enrollment the login made
([end a machine's login](/legion/broker/guides/revoke-a-session/#end-a-machines-login)), and the
broker records the signed-in person as who revoked it. Never pick the row by its machine name: a
login's host is the name its machine reported.

A line whose own enrollment's `subject` is a daemon's account names an enrollment made under a
login of that daemon's account: by the daemon itself, renewed by someone holding the enrollment's
key in that pod (the role whose namespace holds it), or by someone holding a token for the
daemon's ServiceAccount. Each pod's login is a credential of its own, and each login of the
account is in the audit table, with the credential it moved and the pod the token was bound to;
the daemon's own token is bound to the daemon's own pod, so a login whose `pod_uid` is another
pod's, or none (a token `kubectl create token` minted), did not use the daemon's own token unless
you ran the daemon off the cluster with such a token:

```sql
select at, detail->>'credential_id' as credential_id, detail->>'pod_uid' as pod_uid,
       detail->>'key_thumbprint' as key, detail->>'expires_at' as expires_at,
       detail->>'token_expires_at' as token_expires_at
from audit
where kind = 'launcher_credential.token_login' and detail->>'subject' = '<the query''s subject>'
order by at;
```

and compare `pod_uid` with the daemon's pod (`kubectl get pods -n <daemon namespace> -l <the
daemon's labels> -o custom-columns=POD:.metadata.name,UID:.metadata.uid`). A login with a copy of
the daemon's own token moves the daemon's credential to the copy's key, so it also turns the
daemon's next call into a refusal and a fresh login of its own, logged by the daemon as
`agent-secrets: the token login failed; retrying` or `logged in with the daemon's ServiceAccount
token`; a run of those while nothing restarted the daemon is a copy fighting it. A copy of a token
bound to another pod, or to none, logs in under a credential of its own: a `credential_id` above
whose logins name a pod that is not the daemon's. Replacing the line's pod makes the daemon revoke
its enrollment as it lets the process go. If the pod is gone and the enrollment is still live (the
daemon logs `supervise: agent-secrets: enrollment not revoked after every attempt; the lease ends
it`, which a copy that keeps renewing never lets happen), or a copy holds a token for the
daemon's account, end the login that made the enrollment at once: revoke it on Dispatch's
machine-login page by its **Credential** (the first query's `credential_id`, **Approved by**
reading `No one:` and the daemon's account), which ends every pod it enrolled, and revoke each
copy's own credential the same way. While a copy holds such a token, also remove the account's
entry from `BROKER_SERVICE_LOGINS` and redeploy the broker so neither can log in again. Find and
remove what copied the token before you restore the entry: the broker refuses a token that lives
longer than an hour from its issue, so the copy's token ends at most an hour after it was minted,
and the latest `token_expires_at` above among the logins that are not the daemon's says when.
Pods the revoke ended stay without secrets until they are replaced.

To end a login you know by its code instead, such as a person's machine or a service login from
before token logins, find its row by that code:

```sql
select c.id as credential_id, c.service, c.host,
       to_char(c.created_at at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS') || ' UTC' as issued_at,
       (select ev.login from credential_request_events ev
        where ev.record_id = r.id and ev.event = 'approved') as approved_by,
       c.revoked_at is not null as revoked
from credential_requests r
join launcher_credentials c on c.record_id = r.id
where r.kind = 'launcher_credential' and r.code = '<the code>';
```

and revoke the row whose **Credential** is that `credential_id`, as above.

The release that requires the token from every pod is safe to deploy only when all three of these
hold:

- this query answers 0. A pod's row is unmarked until its first renewal, seconds after it enrolls,
  so the query leaves out rows made in the last minute, which a busy fleet always holds:

  ```sql
  select count(*) from enrollments
  where kind = 'pod' and revoked_at is null and pod_token_renewed_at is null
    and created_at < now() - interval '1 minute';
  ```

- the broker has logged no `broker: pod enrollment renewed without its projected token` line for
  one full `BROKER_LEASE_SECONDS`.
- the command above lists no issue pod on a worker image older than the one whose renewer sends
  the token. An old-image issue pod between role generations holds no enrollment, so it counts as
  0 and logs nothing, yet its next phase enrolls an unmarked row.

That release refuses every pod renewal without a token, so it also removes what only the ratchet
needs: the pod-UID lookup in `Renew` (`podTokenRatcheted`) and its partial index
`enrollments_pod_token_renewed`.

## Holding a sign-in's sessions to its credential

The rule and the clients that keep it came in `legion-envoy-v35.33.1`. In this section, "this
release" is that release and every later one, and "from before" is a release before it. The
refusal of a plain `agent-secrets renew` under a sign-in came later, in the first release that
holds it.

A broker of this release renews a session enrolled under a person's sign-in on a machine only
while the launcher credential that sign-in holds there is live: not revoked, not past the expiry
the person's last traded Google identity token gave it, about an hour after the trade, and the
machine's account still listed for its service in `BROKER_VM_SERVICES`
([A sign-in's renewal](/legion/broker/concepts/#a-sign-ins-renewal)). Otherwise it answers the
renewal `401 ENROLLMENT_NOT_LIVE` and logs `broker: sign-in session renewal refused: its sign-in
credential has ended`. A broker from before renewed such a session for as long as something renewed
it, so a person whose Google account was suspended kept the machine's access through it. The
clients of the same release keep the credential live by trading the person's identity again
before it expires; the clients from before do not:

| Client | What it does under this broker |
| --- | --- |
| `agent-secrets` of this release | The person's own commands start `agent-secrets renew --sign-in`. It trades for the same credential each time a third of the credential's life has passed, so the enrollment renews on. If the broker refuses the renewal for good, the renewer exits 76. The next command registers a new enrollment. A plain `agent-secrets renew` (without `--sign-in` or `--pod-token-file`) where the sign-in is the first source of its chain renews the sign-in's enrollment and never trades, as the `renew` of the row below does, up to the first release that holds its refusal. From that release on, it sends no renewal, exits 1 and writes one line to stderr naming `agent-secrets renew --sign-in`. |
| `agent-secrets` from before | Its commands other than `agent-secrets renew` renew no sign-in enrollment. As before, that enrollment lapses one `BROKER_LEASE_SECONDS` after the command. Its `agent-secrets renew`, run by hand where the sign-in is the first source of its chain, renews the sign-in's enrollment. It never trades the person's identity. This broker refuses that renewal about an hour after the last trade. `renew` exits 76. The enrollment's grants and requests waiting for a person end one `BROKER_LEASE_SECONDS` after the last renewal. To keep the enrollment, stop that process, or a plain `renew` of this release that renews a sign-in, by its pid. At once run one command of this release on that machine, such as `agent-secrets self`. Its renewer takes the same enrollment and trades. |
| `agent-secrets-helper` of this release | It trades the sign-in while a session or box it enrolled under it may need it, and keeps the boxes in a record beside its session records. A helper that finds no record it can read, as at its first start after a helper from before, which kept none, cannot tell which boxes stand under the sign-in on the machine: it trades that sign-in until it leaves the machine, and logs a WARN naming the person. So a box the helper from before enrolled renews on. A helper on a new machine, whose identity key it made at its start, holds nothing. Refused, it enrols the session again. |
| `agent-secrets-helper` from before | It trades the sign-in only when it enrols a session. Once it has enrolled nothing for the credential's hour, every session it holds under the sign-in is refused its next renewal; it enrols each again, trading then. A session that names itself takes its grants and pending requests with it to the new enrollment; one that names none loses them. A box it enrolled under the sign-in (`agent-secrets enroll --helper`) renews with its own `agent-secrets renew`, which exits 76 when refused, and the box is enrolled again only by running that command again. |
| Pods, machines' own sessions, machine logins a person approved | Not sign-in sessions: the rule changes nothing for them. |

So the clients go first. Release them, and make each machine run the new helper: a release does
not restart a helper that is running, and `agent-secrets-helper install` restarts one only while it
has no sessions. `--restart-with-sessions` restarts it anyway, and ends the grants of the sessions
it holds; install says so when it declines. The new helper's first start keeps the boxes the
helper before it enrolled under the sign-in that is on the machine then. It cannot keep a box
enrolled under a sign-in that has since left the machine (the person signed out, or signed in
again, which makes a new box key): nothing on the machine can trade that sign-in, so this broker
refuses the box within the hour. Enrol each such box again through the new helper
(`agent-secrets enroll --helper`), which records it.

Two checks come before the deploy, and only the first proves the build. The helper tells the
broker no version, and a helper from before that enrols a session at least once an hour trades
the sign-in at each enrolment, so its credential stays fresh and the broker's database cannot tell
it from a current one. That helper is refused at its first quiet hour after the deploy, and a box
it enrols after the deploy an hour after its enrolment.

**1. Every machine runs the new helper.** This query lists each machine where a sign-in that is not
revoked was traded in the last seven days (a credential's expiry is an hour after its last trade),
with its account, its person and its live sessions:

```sql
select c.host, split_part(split_part(c.subject, '|', 2), '#', 1) as machine_account,
       c.operator as person, max(c.expires_at) as credential_expires_at, count(e.id) as live_sessions
from launcher_credentials c
left join enrollments e on e.launcher_credential_id = c.id and e.kind = 'session'
  and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
where c.subject like 'signin:%' and c.revoked_at is null
  and c.expires_at > now() - interval '7 days'
group by 1, 2, 3
order by 1;
```

On each machine it lists where a helper runs, the running helper's release is the `version` of its
last start line. Each must be this release. A machine where no sign-in was traded for seven days is
not listed: check any such machine a person may come back to the same way.

```sh
journalctl --user -u agent-secrets-helper.service -g 'agent-secrets-helper listening' -n 1 -o cat
```

On every machine the query lists, even if no helper runs, list renewers with
`pgrep -u "$USER" -af 'agent-secrets renew'`. A pid with `--sign-in` is this release's sign-in
renewer. For each pid without it, of any release, run `agent-secrets identity --source` as the same
user with the process's `AGENT_SECRETS_KEY_DIR`, `AGENT_SECRETS_PERSON`, `AGENT_SECRETS_SIGNIN_DIR`,
`XDG_RUNTIME_DIR`, `XDG_STATE_HOME` and `HOME`: where the first and the third are unset, the key
directory and the sign-in store are found from the last three. Read only those settings from the
process's environment:

```sh
tr '\0' '\n' < /proc/<pid>/environ | grep -E '^(AGENT_SECRETS_(KEY_DIR|PERSON|SIGNIN_DIR)|XDG_RUNTIME_DIR|XDG_STATE_HOME|HOME)='
```

Leave each setting unset if the process does not set it. A first line starting with `key-dir:`
means the renewer renews the box's own enrollment. Leave it running. A first line starting with
`sign-in:` names a person's sign-in that the renewer renews with no trade, whatever its release:
a plain `renew` that holds the refusal exits at its start when a sign-in is the first source of
its chain, so one that still runs does not hold it. Use the remedy in the `agent-secrets` from
before row for that renewer. A command of this release keeps its own sign-in traded (the table
above). Check 2 lists each session that nothing trades for.

**2. No session is at risk now.** This query lists each live sign-in session whose credential is
revoked, has lapsed, or lapses within five minutes, with the person, the machine and its account:

```sql
select e.id as enrollment_id, c.operator as person, c.host,
       split_part(split_part(c.subject, '|', 2), '#', 1) as machine_account,
       e.session_id, c.expires_at as credential_expires_at,
       c.revoked_at is not null as credential_revoked
from enrollments e
join launcher_credentials c on c.id = e.launcher_credential_id
where e.kind = 'session' and e.revoked_at is null
  and enrollment_lease_live(e.lease_expires_at)
  and c.subject like 'signin:%'
  and (c.revoked_at is not null or c.expires_at < now() + interval '5 minutes')
order by c.expires_at;
```

The margin: a client of this release trades for the credential once it falls due, fifteen minutes
before its expiry. The helper asks every five minutes, so while its trades go through it holds at
least ten minutes of the credential, and the command-line renewer more. So such a client shows
here only when its trades fail, or when its clock and the database's differ by more than five
minutes, and the broker refuses a proof from a clock more than 60 seconds off anyway.

Run it twice, an hour apart. Some rows are sessions the rule is meant to end: a person who has
left or can no longer be traded, an account `BROKER_VM_SERVICES` no longer lists, and a machine
told of no sign-in client, whose command-line sign-in cannot trade at all. Deploy the broker once
every row of both runs is one of those. Each other row is a session nothing trades for. If a plain
`agent-secrets renew` renews that sign-in's enrollment (check 1 finds it), stop it by its pid and
at once run one command of this release, as the `agent-secrets` from before row says. Do this
whether or not a helper from before runs on the machine. For a session a helper from before holds,
the first check failed: start the new helper. On a machine whose helper is of this release, enrol
a box again through the running helper if the sign-in it enrolled under has left. Do the same for
a box a helper from before enrolled after the new helper had started its record (a helper rolled
back and then upgraded again). After the deploy, the WARN line above names each enrollment the rule
refused. The second query's `enrollment_id` finds its person and machine.

To roll back:

1. Move the broker's pin back to `legion-envoy-v35.33.0`, the release before the rule. That broker
   renews every sign-in session again whatever its credential. From `legion-envoy-v35.33.1` that is
   all: it adds no migration, so nothing in the database is undone, and v35.33.0 starts on the same
   database. A broker at a later release has applied migrations that v35.33.0 does not hold (`0052`
   to `0054` by `legion-envoy-v35.75.1`, more since), and v35.33.0's runner leaves each version it
   has no file for as it is, so it would run on a schema those migrations changed. Move such a
   broker back only after reading what each of them changes for v35.33.0; otherwise take the rule
   back with a fix in a new release, since no setting turns it off. A session the rule already ended
   stays ended: a helper enrols its sessions again itself, a command-line sign-in registers a new
   enrollment at its next command, and a box enrolled with `agent-secrets enroll --helper` is
   enrolled again by running that command.
2. Leave the clients: under the broker before, the clients of this release only trade the sign-in
   more often, which moves the credential's expiry and nothing else. Roll a client back only for a
   fault of its own, and only after step 1, since a helper from before under this broker is what
   the rule refuses.

## A copied machine token

A machine's Google identity token logs in as that machine for up to an hour after it was minted,
wherever it is presented. A copy's trades show in the audit record as
`launcher_credential.token_login` rows for that machine's subject from more than one key:

```sql
select at, detail->>'credential_id' as credential_id, detail->>'key_thumbprint' as key,
       detail->>'token_expires_at' as token_expires_at
from audit
where kind = 'launcher_credential.token_login'
  and detail->>'subject' like '<account>%'
order by at;
```

A copy's access token is bound to the copier's own key, so it cannot spend the machine's token, and
its credential and enrollment are its own: a credential is keyed by the key its proof presented,
so a copy's trade mints a credential beside the machine's rather than moving the machine's onto
the copier's key, and ending one ends nothing of the machine's. What it does get is whatever
the fleet's service may read. Revoking the machine's login on Dispatch's machine-login page ends
every enrollment that login made, but not the copied token: within its hour the copy trades again
under a login of its own. To end it for certain, take the machine out of the fleet's settings and
redeploy the broker: change `BROKER_VM_INSTANCES` so the glob no longer matches the machine's name,
or, for the whole fleet, remove the account's entries from `BROKER_VM_SERVICES`,
`BROKER_VM_PROJECTS`, `BROKER_VM_INSTANCES`, `BROKER_VM_EXCHANGE_ACCOUNTS` and
`BROKER_VM_EXCHANGE_JOB_ACCOUNTS`. From then every
trade and every call of that machine, the copy's included, is refused. Find and remove what copied
the token before you put the machine back: the latest `token_expires_at` above says when the last
copied token ends, at most an hour after it was minted. Rotate any secret the copy may have read;
the broker cannot take back a value it released.

## Rotating the token-signing key

The broker's access tokens, refresh tokens, device codes and user codes are opaque HMACs under a key of its issuer key ring (`oauth_issuer_keys`), never JSON Web Tokens, and the broker publishes no key set: a resource server reads each token back at `POST /v1/oauth/introspect`.
One key is active and signs everything the broker issues.
Every other key that is not retired verifies: a staged key that can be activated next, and each replaced key that still verifies the credentials it signed.
Each credential row names the key that signed it (`signer_key_id`).
Migration 0071 makes the broker's original secret the key `initial`, with the same bytes, and names it as the signer of every credential stored before it, so no token, code or stored claim changes.

Rotate a key in this order, with the image that serves now ([Running a subcommand](#running-a-subcommand)):

1. Roll every serving broker to a build that reads the ring, and wait until no pod of an earlier build serves.
   A broker of an earlier build verifies with the original key only, so it answers every token signed after an activation as not active.

2. Stage a key: `envoy-broker issuer-keys add`.
   It prints the new key's id.
   A request that finds its broker's copy of the ring 30 seconds old starts a new read of it, no request uses a copy 60 seconds old, and an idle broker reads nothing.
   Each serving broker verifies with the staged key from its next read.
   The key can be activated 2 minutes after it was added.

3. Activate it: `envoy-broker issuer-keys activate <id>`.
   The activation takes the generation fence, an exclusive lock on `oauth_issuer_generation`, and waits for each issuance in progress to commit.
   Then it reads, in a statement of its own, how long each credential the old key signed can still be presented, and makes the new key the signer.

4. Read the ring: `envoy-broker issuer-keys list`.
   It prints each key's id, state (`staged`, `active`, `verifying` or `retired`) and times, and never a byte of a key.

An activation that fails changes nothing, and exits 1 with the reason: a key that is not staged, a key that is not eligible yet, an id no key has, or a usage read that failed.
The old key is still the signer, so correct the cause and run `activate` again.
If the command stopped and you do not know whether it committed, run `list`.

**After the activation.**
A broker still holding the ring it read before the activation signs with the old key until its next read.
Each credential write checks its signer against the committed generation, in its own transaction, so such a write stores nothing and is answered `500 server_error`, and that broker reads the ring again at once.
A client sends a new request, with a new DPoP proof; the broker never sends a spent proof again for it.
A broker uses no ring snapshot 60 seconds or more after the start of the read that made it: it waits for a new read, for as long as the request's deadline lasts.
A broker that cannot read its ring answers `503`: `DATABASE_UNAVAILABLE` at both introspection routes and at a machine-login decision, and `temporarily_unavailable` at the token, device authorization and revocation endpoints, never an inactive token.
The 2 minutes of staging reduce disruption in an ordinary rollout; the fence, not that timer, keeps a paused broker from storing a credential under a replaced key.

**Retention and retirement.**
The replaced key verifies until the latest end among the credentials it signed that can still be presented, `verify_until` in `list`: each active access token and live narrowed token until its expiry, each pending device code and approved one not yet redeemed until its expiry, and each refresh token until it expires or, once it was rotated, until its grace ends.
There is no cap on that time.
A credential with no expiry keeps its key until that credential is revoked or ends, and `list` prints `verify_until=unbounded` while it does.
A reuse of a rotated refresh token is detected from its stored row, whatever key signed it, so retiring a key does not weaken reuse detection.
An expired launcher credential ends no count, since a renewal can move its expiry later, and a revoke of it ends its tokens at once.
Each broker's sweep reads that usage again on the primary.
It retires a key whose usage has ended only after it takes the exclusive fence and reads the usage again, and it deletes the key's secret, and for `initial` the original singleton secret (`oauth_provider_secret`) as well.
A failed read retires nothing.
A token under a retired key is refused.

**Rolling back.**
Roll back only to a build that reads the ring.
A build before the ring verifies with the original key only, so it answers tokens the new key signed as not active, and once `initial` is retired it finds no singleton secret, makes a new one and signs with a key that no broker of the ring verifies.

## A migration recorded under another file

The broker records each migration it applies in `broker_schema_migrations`: its version, the
name and sha256 of the file the version first shipped with (the file itself, or for one that
declares `-- replaces:` lines, the one its first line names), and the sha256 of the text it
applied. At every start, before it applies anything, it compares each recorded version with the
file of that version in its own image:

- A version recorded with no name, as every one a broker before this check wrote, takes the
  identity the broker records of the file, and the broker logs
  `pgmigrate: recorded the identity of a migration applied before the runners recorded identities`
  for each. It is never refused. The first start of the release that brings the check writes one
  such line for each migration, and refuses none.
- A version recorded under a name and sha256 that is neither the file's own nor one its
  `-- replaces: <name> sha256:<hex>` lines name stops the start.
- A version whose applied text is neither the file's own text nor one its replaces lines name
  stops the start too: the database ran an edit of the file this image does not hold, such as
  another branch's.
- A version no file of the image has is left as it is, as an image rolled back finds them.
- Any other version passes and is left as it is, so a pod of the release that recorded it still
  starts beside this one and after a rollback.

A start that stops applies nothing, logs `broker: fatal` and exits 1. On a database a broker
before this check created, the start first adds the identity columns in a transaction of its own,
and checks again in each batch in case an older broker created the table in between. That catalog change stands even when the rows are then refused: the columns are nullable and
the release before ignores them.

The refusal names the version, what the database records and what the image's file is:

```text
migrations refused, none applied: version 32 is recorded as 0032_another_branch.up.sql sha256:<recorded>, and this build's file of version 32 is 0032_oauth_pod_sessions_binding.up.sql sha256:<file>: if this database ran another branch's or an earlier commit's migration, or an edited schema migration, and need not keep its data, reset it (drop it, create it empty and let the server migrate it); otherwise start again the release that last ran on it, unless a migration was applied since; if the edit is intended (a replaces line is safe only when the edit changes no schema (a comment, say) or every later release supports both schema histories, as the edited file's tests show; otherwise put the landed file back, or reset a database that need not keep its data), add this line to 0032_oauth_pod_sessions_binding.up.sql, after the replaces lines it has (its first replaces line names the identity version 32 first shipped with): -- replaces: 0032_another_branch.up.sql sha256:<recorded>
```

A refusal of the applied text says so instead (`the text applied under it has sha256 …`), and
offers the lines that would accept that text. A lock timeout, or a failed read or write of the
table, reads `read or record what broker_schema_migrations records, none applied: …`, and is no
reason to reset anything.

What you do depends on how the database came to hold another file:

- **It ran another branch's or an earlier commit's migration, or an edit of one** (a development,
  test or preview database): its schema is not the one this image's files make. Reset it: drop
  the database, create it empty, and start the broker, which migrates it from the first file.
  This includes a fresh preview or development database that a newer image created and an older
  image then starts on: the older image refuses it, and you reset it. It includes too a
  development or preview database whose rows recorded no name when a branch's image first started
  on it under this check, where that branch edits a migration in place and its file does not yet
  declare the main branch's identity of it in a replaces line: that start recorded the branch's
  own identity, not the main branch's, and the main branch's image refuses it. A branch whose
  edited file already declares the main branch's identity, as the pre-merge check requires,
  records that identity, and the main branch's image starts on it. Never reset the production
  database this way; a refusal there is a release to stop and investigate.
- **The file was edited or renamed on purpose**, and the database already holds the schema it
  means: add the line the refusal names, alone on a line of its own and outside every quoted
  string or function body, to the file, after the replaces lines it has, and ship it. The next
  start accepts the row, unless the text applied under it is one that neither the file nor its
  replaces lines name. The first replaces line names the identity the version first
  shipped with; a later edit of the same file keeps every replaces line it has, in their order,
  and adds one after them naming the edit before it, its file name and checksum. The line names a
  file of the same version and 64 lower-case hex digits; a line that begins `-- replaces:` and is
  written any other way, or that sits inside a quoted string or a function body, stops every start,
  naming the file and the line. A pull request that edits a migration main already holds without
  such lines, or whose lines do not begin with main's file's lines, in their order, then the one
  naming main's file itself, fails CI's `//packages/envoy:edited_migrations` check before it
  merges.

An image cannot accept a text it has never seen, so it refuses a database whose migration a later
image applied from an edited text: one that an image with the edit created from empty, and a
production database rolled back by hand to an image it never ran, one older than the image that
first applied a migration it holds. Roll back only to an image the database ran, as a Deployment
rollout undo to the revision that was serving does. An image starts on a database a later image
only filled, and an edited text a database ran before this check is not detected: the first start
records its own file.

The tables of the NATS login have a list of migrations and a version table of their own,
`nats_login_schema_migrations`, in the database that `BROKER_NATS_LOGIN_DATABASE_URL` names or, while
that is unset, in the broker's own. The same rules hold for it.

A start fills the rows that record no name as it judges them. `envoy-broker versions` makes the
same judgment without changing the database, against the files of the image it runs: it reads the
broker's settings, signs in to each database with the broker's login, and reads both version tables,
each in a read-only transaction. Run the image you are about to roll out, before you roll it out, in a
one-off process of that image with the serving broker's settings
([Running a subcommand](#running-a-subcommand)). An exec into a broker pod,
`kubectl -n <namespace> exec <broker pod> -- envoy-broker versions`, judges the image already
serving.

It prints what the next start would do with each version, and exits 1 when a version would be
refused or has no file in that release, or when `broker_schema_migrations` records nothing, which it
prints as `NOTHING CHECKED`: a check of the wrong database must not read as a clean one. A version
table of the login that records nothing is no fault: the next start makes those tables. The last line
is the verdict over both.

## After a restore of the broker's database

Dispatch tells the broker once when a person loses a project or becomes a restricted member, or when a project turns private.
The broker then ends the tokens that this concerns.
A backup from before that still holds these tokens as good ones, and nothing in it says that they have to end.
It also brings back each token, machine login, sign-in and grant that was revoked since, and has lost each end of a pod or an account since.
So do this each time that you restore the broker's database:

1. Delete each pod that has been ended since the backup, if it still runs.
2. Stop every broker process, and start none before step 7.
3. Restore the database.
4. Run `envoy-broker after-restore` in a one-off pod, job or container of the image that serves after the restore, with the `BROKER_DATABASE_URL` of the restored database.
   Go on once the command has exited 0.
5. Run the statement below on the restored database. It ends every other right that the backup brought back.
6. Store each sign-in that was made and revoked after the backup, as below.
7. Start the broker.
8. Send each end of a pod since the backup again, with `POST /v1/nats/ends`, and each end of an account that is at most two hours old, until each one has its 200.
   The tokens from before an older end of an account have run out, and sent again it would end the sessions that its machines have enrolled since.
   The log has them: `login: an operator's act was stored` with the `act` `pod_ended` or `account_ended`, and `pod_uid` or `account`.
   An end that was answered with 503 or 409 has no such line, so whoever sent it sends it again.

The command of step 4 does this in one transaction:

- It ends every access token and every read token.
  A session gets its next token by a new trade, as when a token expires.
- It deletes the grants behind the placeholders of CI runs' results and of approve sessions, since each of them gives new tokens.
- It deletes the kept answers of Dispatch that let somebody in: that a person is a full member, that a person is not held, and every answer about a project.

It keeps the answers that refuse a person, since nothing else keeps that person out while Dispatch does not answer.
While Dispatch does not answer after the command, no token with a project is made for a person.

The command prints one line with a number for each kind of row, once all of it is stored.
It reads only `BROKER_DATABASE_URL`, binds no listener and applies no migration.
It exits 0 after it has printed the numbers, 2 for a usage error or a database setting that `config.LoadDatabase` refuses, and 3 when it cannot open or change the database, and then it has changed nothing.
You can run it again at any time.
[Running a subcommand](#running-a-subcommand) says where to run it.

The statement of step 5 ends every other right of the backup, in one transaction too:

```sql
begin;
update launcher_credentials set revoked_at = now() where revoked_at is null;
update person_signins set revoked_at = clock_timestamp() where revoked_at is null;
update oauth_refresh_tokens set active = false where active;
update grants set revoked_at = now(), revoked_by = 'restore' where revoked_at is null;
update enrollments set revoked_at = coalesce(revoked_at, now()), dormant_since = null
  where revoked_at is null or dormant_since is not null;
update oauth_pod_sessions set released_at = now() where released_at is null;
update oauth_pane_sessions set released_at = now() where released_at is null;
delete from browser_sessions;
delete from oauth_device_codes;
commit;
```

Afterwards each person signs in once more on each machine and on the approval page, agents in pods start anew, and people approve secrets again.
An open request for a secret stays in the list, and an approval gives it nothing.
The statement writes nothing into the audit record, so note when you ran it.

**A sign-in that was made and revoked after the backup** is not in the restored database, so nothing there refuses its machine.
Take these log lines since the backup:

- `person sign-in revoked`, with `person` and `thumbprint`;
- `person subject revocation relayed`, with `person` and the list `thumbprints`.

The `signin` in the first line does not find the machine again, since its next trade gets a new id.
For each thumbprint, store a sign-in that is already revoked:

```sql
insert into person_signins (person, thumbprint, machine_account, created_at, revoked_at)
values (lower('<person>'), '<thumbprint>', 'restored', now(), now())
on conflict (person, thumbprint) do nothing;
```

If a part of the log is missing, ask each person to look at their sign-ins under **Sign-ins** on Dispatch's **Settings** page once the broker serves, and to revoke each machine that they had revoked before.

### After a restore of Dispatch's database

A restored Dispatch answers by the lists of its own backup, so it lets in again whoever has lost access since.
The broker keeps each loss that Dispatch told it for 40 days, so read there who had lost what since the backup:

```sql
select received_at, person, project, limited from access_losses
where received_at > '<time of the backup>' order by received_at;
```

`received_at` is when the broker took the loss.
Do not filter by `recorded_at`: it is the start of Dispatch's transaction, so a removal that began before the backup can have been committed after it.

Somebody can have got the access back since the loss.
So let each project's owner confirm the rows of their project before you take anything away again.

- For a confirmed row with a person and a project, take the person off that project again in Dispatch.
- If the person of such a row owns the project in the restored Dispatch, the project had got a new owner since the backup, whom the row does not name.
  Do not leave the answer to the old owner alone: find out who the new owner is, and set them again with `envoy-dispatch project-owner <KEY> <email>`.
  A change of owner has no row where the old owner still saw the project.
- For a row with `limited`, make the person a restricted member again, unless they became a full member later.
- A row with a project alone is a project that had turned private.
  Dispatch makes it private again by itself, from its list of private projects.

A loss that Dispatch had not told the broker yet is not in the table.
If you restore both databases from a backup, neither knows the losses since then, so ask each project's owner to check who is on the project.

## The audit record

Requests, records, decisions and the audit trail live in the broker's Postgres database
([Concepts](/legion/broker/concepts/#the-audit-record) explains them). The `audit` table is only
appended to (migration `0054_audit_append_only`): the database refuses every `UPDATE`, `DELETE`
and `TRUNCATE` of it with SQLSTATE `23514` from every role that neither owns the table nor is a
superuser, and from the owner, the broker's own login, while the trigger stands. The trigger
stops row changes, not the table's owner or a superuser: either can still change or remove rows
by DDL (disable or drop the trigger, rewrite a column with `ALTER TABLE … ALTER COLUMN … TYPE …
USING`, rename or drop the table), and a superuser can skip the trigger with
`session_replication_role = replica`. No code of the broker does any of these. Every member of
the owner's role holds the same powers, so a deployment that grants the broker's login to another
login gives that login them too. To read the latest events:

```sql
select at, kind, actor, enrollment_id, request_id, grant_id, detail
from audit
order by at desc
limit 50;
```

and the decisions on credential requests:

```sql
select cr.id, cr.kind, cr.approver, r.state as request_state, e.event, e.actor, e.at
from credential_requests cr
left join requests r on r.record_id = cr.id
left join credential_request_events e on e.record_id = cr.id
order by cr.created_at desc
limit 50;
```

A secret request's state is its request's (`request_state`), which is what the broker goes by: a
request an older broker cancelled when its session ended carries no event on its record. A machine
login has no request, and its events alone say how it was decided.

A decision the model judge made names `judge:<model id>` in the event's `actor` and in the
request's `decided_by`, with no login beside it, and writes one `request.judged` row of its own.
That row is there for every judge run that reached a verdict, the hand-overs to a person and the
failed checks included, so it is where a request the judge did not take says why
([Concepts](/legion/broker/concepts/#the-model-judge)). Its `verdict` is what became of the
request (`granted`, `refused`, `handed to the person`, `not pending` or `unknown`), and its `calls`
say what each judge key's model call did (`granted`, `denied`, or `failed` with its error), so a
model that timed out reads `failed` beside a request handed to its person, never a deny:

```sql
select at, actor, request_id, detail
from audit
where kind = 'request.judged'
order by at desc
limit 50;
```

No row any of them answers holds a secret value.

## Running it locally

[Run the broker locally](/legion/broker/guides/run-locally/) starts a whole stack (Postgres, the
broker on the memory store, and its clients) with one script.
