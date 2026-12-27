---
title: Credentials and scopes
---

## Bearer credentials

Present a DPoP-bound token as `Authorization: DPoP <token>` with its signed `DPoP` proof, as RFC 9449 requires, not as a bearer.
Include the origin a client calls in `DISPATCH_SERVER_URL`, `DISPATCH_SERVED_ORIGINS` or `DISPATCH_PROOF_ORIGINS`, since the client signs that URL.
A socket's repeated credential check cannot replay the upgrade's single-use proof.
That check spends none of the source address's introspection bucket, so a stranger who empties a shared proxy's bucket cannot close open sockets.
A session named only in a request body is not proof of its author, so record broker-token writes under the credential's proved session.

Do not copy a sign-in's file unless you intend to give its holder that sign-in's `approve` authority.
On a broker that serves no approve capability, a process holding the file creates or approves no credential, since such a credential would outlive the sign-in's revoke.
On a broker that serves the approve capability, its approve-only proxy can instead approve a machine login or a `dispatch login` sign-in without releasing the approve token to the box.
A machine token with no signed-in person and no job, deploy or personless-account grant cannot write, because nobody stands behind the write.

A decision's Keep (`POST /api/v1/artifacts/{id}/blocks/{block_id}/keep`, and `PUT /api/v2/issues/{key}/decisions/{block_id}/state` with `kept`) needs `approve` because it records that the person agreed with the decision and takes it out of what waits on their review, so a personal token holding `person` alone is refused it too.

GitHub adds `metadata: read` to a narrowed installation token, so Dispatch accepts that one permission beyond its request.

## Read-only tokens

The GitHub reads of a read-only token's results read (`GET /api/v1/issues/{key}/results`) spend the GitHub App installation's rate limit, the one the writers' reads, the delivery reconcile and, in legacy serving, the CI reconcile spend; with `DISPATCH_GITHUB_READ_BROKER_PROFILE` set, they spend the budget of the token that the broker releases instead.
GitHub gives an installation at least 5,000 REST requests an hour and reports the budget in `X-RateLimit-Limit`.
A poll every N seconds of an issue whose read makes R of those reads costs R × 3600 / N of them an hour.
Use the measured per-poll request count when caches or issue state change it.
Repeated results reads can exhaust that budget and hold its other callers off GitHub.
The undo is to end the poll, or to end the read-only token, by its kind:

- Revoke a personal token with `DELETE /api/v2/me/agent-tokens/{id}`.

- One the broker narrowed from a person's sign-in: the sign-in's revoke (`POST /api/v1/signins/{id}/revoke`).

- One narrowed from a dev box's machine login: that login's revoke (`POST /api/v1/machine-logins/{id}/revoke`), which ends its launcher credential and with it every read token traded from the login's access token (`oauthstore.NarrowedLive`).

- A read entry's token, or one narrowed from a pod's, a GitHub workflow's or a Google machine's identity token, which no person's revoke ends: taking its entry out of the broker's settings, which the broker reads when it starts, so a restart refuses its next trade, and waiting for the token to expire.
  For a read entry's token, take its entry out of `BROKER_EXCHANGE_READ_ACCOUNTS`, and out of `BROKER_EXCHANGE_INTROSPECTORS` wherever that setting names the account.
  For one narrowed from the token of a pod that an exchange entry lists, take that entry out of `BROKER_EXCHANGE_ACCOUNTS` or `BROKER_EXCHANGE_READ_ACCOUNTS`, and out of `BROKER_EXCHANGE_INTROSPECTORS` wherever that setting names the account.
  For an entry taken out of `BROKER_EXCHANGE_ACCOUNTS`, take its account's pair out of `BROKER_EXCHANGE_ISSUE_CREATE_PODS` too where that setting names it: the broker does not start when that setting names an account that no `BROKER_EXCHANGE_ACCOUNTS` entry lists (`markIssueCreatePods` in `internal/cipher/identity/kubernetes/settings.go`).
  For one narrowed from a GitHub workflow's, take the workflow's entry out of `BROKER_EXCHANGE_WORKFLOWS`.
  For one narrowed from a Google machine's, take the machine's account out of `BROKER_VM_SERVICES`, since the broker mints a token for every account that setting lists, whether or not `BROKER_VM_EXCHANGE_ACCOUNTS` names it.
  Take that account out of `BROKER_VM_EXCHANGE_ACCOUNTS`, `BROKER_VM_EXCHANGE_JOB_ACCOUNTS`, `BROKER_VM_PROJECTS`, `BROKER_VM_INSTANCES` and `BROKER_EXCHANGE_INTROSPECTORS` too, wherever they name it: the broker does not start when one of them names an account `BROKER_VM_SERVICES` or the exchange entries do not list.
  Taking the account out also ends, at their next call, the launcher credential of every machine of that account and of every person's sign-in on those boxes; already-issued access tokens stay valid until they expire (at most `BROKER_ACCESS_TOKEN_SECONDS`).
  Where it is the last account of its service, and `BROKER_SERVICES` names no other, the broker no longer knows that service: it serves no secret that the service owns, and it does not start while a profile in `BROKER_PROFILES_FILE` lists the service as a requester.
  Where it is the last account `BROKER_VM_SERVICES` lists, take out `BROKER_SIGNIN_DEVICE_AUDIENCE` too, and `BROKER_GOOGLE_OIDC_AUDIENCE` where nothing else takes a Google identity token, or the broker does not start (`config.Load`).
  Wait for the issued tokens to expire: removing an identity's exchange entry prevents new trades but does not revoke tokens already issued.

A rate limit GitHub already answered still ends at its own time, whichever undo is taken.

Keep a results job behind the broker's proxy placeholder, because the job must not hold a reusable Dispatch credential.

## Deploy tokens

For a deployment recorder, configure `BROKER_EXCHANGE_DEPLOY_WORKFLOWS` for the reusable recorder, not a direct job in the caller workflow.
The [broker configuration reference](/legion/broker/reference/config/) gives the entry's required identity fields.
Grant its verified caller service and fixed session the repository and program pairs it records through `DISPATCH_DEPLOY_RECORDER_ROWS` in the [Dispatch configuration reference](/legion/dispatch/reference/configuration/).
For the permitted routes, read the `DeploysScope` declarations under [`internal/dispatch/api`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/api); the generated [HTTP API reference](/legion/dispatch/reference/api/) and [HTTP API v1 reference](/legion/dispatch/reference/api-v1/) give their contracts and refusals.

## Approve-only tokens

Approve-only tokens cannot mint or update personal tokens because that would put an approve credential on the box.
Keep the approve-only ask-kind check outside keyed replay, so a token cannot receive a stored answer to a non-approval ask or claim its key.

Keep delegated request keys separate by subject session and acting session, so neither an ordinary token nor another delegated subject of the same owner can replay the recorded actor.
Refuse a delegated comment whose body names a session or role outside code, because Dispatch would deliver the comment to that party.
Keep each GET that writes closed to a delegated token, because what it writes is none of the text answers that the token may write.

For command-plan review and reversal, use your own current sign-in, including when retrying a keyed request.
An agent token is not a substitute, whatever scopes it holds; see the current-sign-in routes in the [HTTP API reference](/legion/dispatch/reference/api/).

## Project scope

The project check uses the same scope refusal for a missing target and an out-of-list private target, so the refusal itself does not disclose that private object.
Check the body's project before resolving an imported issue or running a near-copy check, so a rejected private target neither exposes an existing issue nor leaves a check record.
Do not treat that as a general existence guarantee: an admitted target can still reach later checks that answer differently from a missing target.
Use PostgreSQL-compatible UUID handling in project resolvers: PostgreSQL also accepts hyphens after groups of four digits, so a stricter Go parser can miss a row the handler addresses.
For an ask that the caller cannot see, or a comment's create on an issue that they cannot see, the route runs with the row marked missing rather than answering `404` at the gate: a refusal that the route makes before it reads the row, and the answer that its `Idempotency-Key` keeps, must be the missing row's, or the difference would show that the row exists.
`GET /api/v2/me/marks` does not hold a full member to the projects that they can read now: it still names their own marks on an item of a project that they no longer see.

