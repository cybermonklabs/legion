---
title: Credentials and scopes
---

## Bearer credentials

With `DISPATCH_AGENT_SECRETS_URL` set, Dispatch accepts a secrets-broker access token, the only credential that proves its own session.
It is presented under RFC 9449's DPoP scheme
— `Authorization: DPoP <token>` with a `DPoP:` proof header signed by the key the token is bound to
— because that RFC refuses a DPoP-bound token presented under any other scheme;
the server decides a request by its scheme before it reads any token, so such a presentation is never retried as a bearer, and a bearer is never sent to this check.
The proof's `htu` must name one of the origins Dispatch is reached at, plus the request's path:
`DISPATCH_SERVER_URL`'s origin, a served address (`DISPATCH_SERVED_ORIGINS` in the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), or one `DISPATCH_PROOF_ORIGINS` adds, a comma-separated list of origins such as the in-cluster address pods and daemons call, since a client signs the URL it calls.
The live socket (`GET /ws/live`) and the document socket (`GET /ws/doc/{room}`) each ask, while they are open, whether the credential that opened them still resolves (`api.whileCallerResolves`), and for this credential both ask one check, the broker's introspection answer alone (`api.brokerTokenStillLive`):
the upgrade's proof authenticated it and cannot be presented a second time.
That check spends nothing of the source address's introspection bucket, so a stranger who empties the bucket of an address that every client behind one load balancer shares closes no socket opened from it.

A process that copies a sign-in's file holds that sign-in's `approve` where the person granted it.
With it, the process reviews documents, answers approval asks, settles decision blocks, and keeps blocks.
It also revokes the person's credential grants, machine logins, sign-ins and personal tokens.
On a broker that serves no approve capability, such a process creates or approves no credential, since such a credential would outlive the sign-in's revoke.

A decision's Keep (`POST /api/v1/artifacts/{id}/blocks/{block_id}/keep`, and `PUT /api/v2/issues/{key}/decisions/{block_id}/state` with `kept`) needs `approve` because it records that the person agreed with the decision and takes it out of what waits on their review, so a personal token holding `person` alone is refused it too.

## Read-only tokens

The GitHub reads of a read-only token's results read (`GET /api/v1/issues/{key}/results`) spend the GitHub App installation's rate limit, the one the writers' reads, the delivery reconcile and, in legacy serving, the CI reconcile spend.
GitHub gives an installation at least 5,000 REST requests an hour and reports the budget in `X-RateLimit-Limit`.
A poll every N seconds of an issue whose read makes R of those reads costs R × 3600 / N of them an hour.
An issue with two uncovered result commits where the first learns the pull request heading the second (row 2 of `TestAReadOnlyResultsReadAnswersAsAWriterInEveryState`) makes three installation requests when the default-branch metadata is uncached: two commit-to-pulls listings and one repository/default-branch read.
The single issue key in the pull request's title decides attribution without reading commit messages.
If each poll makes those three requests, polling every 10 seconds spends 1,080 installation requests an hour.
Use the measured per-poll request count when caches or issue state change it.
A read whose issue has 300 uncovered result commits of `before_merge` checks makes at least 300 pulls reads, one for each, so 17 such reads spend 5,000.
The undo is to end the poll, or to end the read-only token, by its kind:

- A personal token: `DELETE /api/v1/me/agent-tokens/{id}`, after which the server answers `401 TOKEN_REVOKED` (`revokeAgentToken` and `personalTokenActor`, `internal/dispatch/api/agent_tokens.go`).

- One the broker narrowed from a person's sign-in: the sign-in's revoke (`POST /api/v1/signins/{id}/revoke`).

- One narrowed from a dev box's machine login: that login's revoke (`POST /api/v1/machine-logins/{id}/revoke`), which ends its launcher credential and with it every read token traded from the login's access token (`oauthstore.NarrowedLive`).

- A read entry's token, or one narrowed from a pod's, a GitHub workflow's or a Google machine's identity token, which no person's revoke ends: taking its entry out of the broker's settings, which the broker reads when it starts, so a restart refuses its next trade, and waiting for the token to expire.
  For a read entry's token, take its entry out of `BROKER_EXCHANGE_READ_ACCOUNTS`.
  For one narrowed from a pod's, take the pod's entry out of `BROKER_EXCHANGE_ACCOUNTS`, or out of `BROKER_EXCHANGE_READ_ACCOUNTS` for a read entry's pod.
  For an entry taken out of `BROKER_EXCHANGE_ACCOUNTS`, take its account's pair out of `BROKER_EXCHANGE_ISSUE_CREATE_PODS` too where that setting names it: the broker does not start when that setting names an account that no `BROKER_EXCHANGE_ACCOUNTS` entry lists (`markIssueCreatePods` in `internal/cipher/identity/kubernetes/settings.go`).
  For one narrowed from a GitHub workflow's, take the workflow's entry out of `BROKER_EXCHANGE_WORKFLOWS`.
  For one narrowed from a Google machine's, take the machine's account out of `BROKER_VM_SERVICES`, since the broker mints a token for every account that setting lists, whether or not `BROKER_VM_EXCHANGE_ACCOUNTS` names it.
  Take that account out of `BROKER_VM_EXCHANGE_ACCOUNTS`, `BROKER_VM_PROJECTS` and `BROKER_VM_INSTANCES` too, wherever they name it: the broker does not start when one of them names an account `BROKER_VM_SERVICES` does not list.
  Where it is the last account `BROKER_VM_SERVICES` lists, take out `BROKER_SIGNIN_DEVICE_AUDIENCE` too, and `BROKER_GOOGLE_OIDC_AUDIENCE` where nothing else takes a Google identity token, or the broker does not start (`config.Load`).
  A service that no other listed account names is then no owner whose secrets the broker serves (`serviceNames` in `cmd/cipherd`).
  Taking the account out also ends, at their next call, the launcher credential of every machine of that account and of every person's sign-in on one of those boxes (`enroll.tokenLoginListed`).
  The broker's access tokens live at most `BROKER_ACCESS_TOKEN_SECONDS` (900 by default), and a narrowed token no longer than the token it was traded from.

A rate limit GitHub already answered still ends at its own time, whichever undo is taken.

## Deploy tokens

For a deployment recorder, configure `BROKER_EXCHANGE_DEPLOY_WORKFLOWS` for the reusable recorder, not a direct job in the caller workflow.
The [broker configuration reference](/legion/broker/reference/config/) gives the entry's required identity fields.
Grant its verified caller service and fixed session the repository and program pairs it records through `DISPATCH_DEPLOY_RECORDER_ROWS` in the [Dispatch configuration reference](/legion/dispatch/reference/configuration/).
For the permitted routes, read the `DeploysScope` declarations under [`internal/dispatch/api`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/api); the generated [HTTP API reference](/legion/dispatch/reference/api/) and [HTTP API v1 reference](/legion/dispatch/reference/api-v1/) give their contracts and refusals.

## Approve-only tokens

Personal-token mint and update (`POST /api/v1/me/agent-tokens`, `PATCH /api/v1/me/agent-tokens/{id}`) are excluded from the routes that admit an approve-only token because they could write an approve credential to the box.

For command-plan review and reversal, use your own current sign-in, including when retrying a keyed request.
An agent token is not a substitute, whatever scopes it holds; see the current-sign-in routes in the [HTTP API reference](/legion/dispatch/reference/api/).

## Project scope

Apart from three writes, of a document or an ask named by its id and of a comment's create on an issue, every write that the credential's list covers passes the project check, whatever its person reads.
A project-scoped write to a document addressed through an issue or project key resolves that key's project first.
If the key is absent or the credential does not cover the project, the project check returns the same scope refusal.
Once the project check admits the request, later checks and the handler decide the missing-document answer.
So a scoped caller can tell an object that it may write from an id nobody holds: a write to the one reaches its handler, and a write to the other is refused.
It cannot tell an id nobody holds from an object of a private project that it does not name.
Failing closed does not close that existence oracle and does not claim to.
Nothing is read out that way: no GET route is project-scoped.
Each resolver of the project check sends Postgres the path value as the prefix layer left it (`resolveIDPrefixes`), the value the handler behind it sends too, so the check reads a path exactly as the handler then addresses its row by it.
That layer rewrites an id written as a unique prefix to the whole id, and an `{id}` that Go's `uuid.Parse` reads to its canonical spelling, and leaves any other value as written.
Postgres's uuid parser also takes spellings that `uuid.Parse` refuses, such as a hyphen after any group of four digits, so a check that parsed ids in Go would resolve nothing where the handler resolves a row.

