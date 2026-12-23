---
title: Credentials and scopes
---

## Bearer credentials

Agents normally authenticate with a personal `dsp_` token minted in Settings, sent as `Authorization: Bearer <token>`.
`DISPATCH_AGENT_TOKEN` remains the shared devbox fallback and does not attribute callers to an owner.

With `DISPATCH_OIDC_ISSUER` and `DISPATCH_OIDC_AUDIENCE` set, Dispatch also accepts a Kubernetes pod's projected service-account token as a bearer credential.
`DISPATCH_OIDC_ISSUER` names one issuer, or one named issuer for each Kubernetes cluster Dispatch trusts; the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) gives its form.
At boot the server starts fetching each issuer's discovery document in the background.
It retries discovery with backoff and rate-limits failure logs.
Once discovery succeeds, Dispatch verifies a JWT-shaped bearer against the keys of the issuer its `iss` names, the configured audience and the token's expiry.
Until that issuer's discovery succeeds, Dispatch answers its JWT-shaped bearer with `503 OIDC_ISSUER_UNAVAILABLE` and continues to serve other credentials.
Startup rejects either setting without the other and names the missing variable.
With neither setting, the server does not enable this credential.
A verified caller acts as the `session` it names in the request body, and every actor it writes carries `service`, the token's verified subject (`system:serviceaccount:<namespace>:<name>`)
— set from the token, never from the body.
A JWT the verifier rejects, one whose `iss` names no configured issuer among them, is `401 OIDC_TOKEN_INVALID` naming the reason class; it is never retried as a personal token.
`DISPATCH_PROJECT_REPOSITORY_READERS` and `DISPATCH_ACCESS_ACCOUNTS` together decide the routes on which Dispatch admits a verified service-account token, and whether it admits a named issuer's token at all: their rows in the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) give their entries and the answer to a listed or unlisted token (`servesServiceToken`, `errServiceTokenOffItsRoute`).
The access log names a named issuer's caller `<issuer name>/<subject>` (`accesslog.KindService`).

With `DISPATCH_AGENT_SECRETS_URL` set, Dispatch accepts a secrets-broker access token, the only credential that proves its own session.
It is presented under RFC 9449's DPoP scheme
— `Authorization: DPoP <token>` with a `DPoP:` proof header signed by the key the token is bound to
— because that RFC refuses a DPoP-bound token presented under any other scheme;
the server decides a request by its scheme before it reads any token, so such a presentation is never retried as a bearer, and a bearer is never sent to this check.
The server asks the broker what the token is (RFC 7662 introspection on `/v1/oauth/introspect`, presenting the same projected ServiceAccount token `DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE` names as the approval relays do, one affirmative answer reused for five seconds from the broker's answer) and checks the proof against the `jkt` that answer carries.
A revoked token therefore stops resolving within five seconds of the introspection that last called it live, not of the revocation:
an introspection already in flight when the token is revoked is remembered from the moment it completes, and it may take up to five seconds to complete.
The proof's `htu` must name one of the origins Dispatch is reached at, plus the request's path:
`DISPATCH_SERVER_URL`'s origin, a served address (`DISPATCH_SERVED_ORIGINS` in the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), or one `DISPATCH_PROOF_ORIGINS` adds, a comma-separated list of origins such as the in-cluster address pods and daemons call, since a client signs the URL it calls.
A proof may name any of them at any `Host`, so an agent whose Dispatch URL is a served address signs for that address.
With neither `DISPATCH_PROOF_ORIGINS` nor `DISPATCH_SERVED_ORIGINS` set, `DISPATCH_SERVER_URL`'s origin is the only one.
An entry that is not an absolute http(s) URL with no path, query, fragment or user refuses the start, naming it, and an entry equal to `DISPATCH_SERVER_URL`'s origin, to a served address or to another entry is taken once.
A proof naming an origin that none of these settings names, a former address included, is refused as any wrong target is, and a proof is spent once whichever origin it names.
That list is the one setting of its own this credential takes.
A verified caller acts as the session the token names, for the person it names or, where the broker names none, for the service it names (the comment on `brokerTokenActor`, linked below, says which service each kind of token names), and `actor` in the body does not decide that session:
absent is accepted, one naming the same session is accepted and its `origin` kept, and one naming any other writer is `403 ACTOR_SESSION_MISMATCH`, which names no session and points the caller at `GET /api/v1/whoami` for the one the token carries.
A token scoped to one project carries that project on every actor it writes, set from the token and never from the body;
a token scoped to its person names no single project and carries none.
A read-only token names no project, unless it narrows a token scoped to one project, and then it names that project as the one it reads as and writes none.
A [job token](#job-tokens) with `public` scope names no single project either.
Every actor such a write records carries `proven: true`, as a browser's person does, while a session a body names under any other credential carries no `proven`:
a reader that trusts only a session the server saw proved reads that mark, and a document version's author keeps it only when every write merged into that author carried it.
An owned session's ordinary write records `act.session` as that same session, with `act.session_proven: true`.
A delegated write records the subject session as the proven actor and its authenticated owner or service, and `act.session` as the daemon that acted, also proven.
The body's owner, service, project, act and proof marks cannot replace these credential facts.
Authorship remains the subject's: graph ownership aliases that subject to its owner, never the daemon, and reviewer records do not group different subjects' words under their shared daemon.
Each refusal is its own code, so a rejected token reads apart from a failed introspection, and none repeats the token.
The comment on [`brokerTokenActor`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/broker_token.go) lists each code, its status and when Dispatch answers it.
[`ciphertoken.ErrNotASession`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/ciphertoken) lists every case of a live token that is no session's credential.
The live socket (`GET /ws/live`) and the document socket (`GET /ws/doc/{room}`) each ask, while they are open, whether the credential that opened them still resolves (`api.whileCallerResolves`), and for this credential both ask one check, the broker's introspection answer alone (`api.brokerTokenStillLive`):
the upgrade's proof authenticated it and cannot be presented a second time.
That check spends nothing of the source address's introspection bucket, so a stranger who empties the bucket of an address that every client behind one load balancer shares closes no socket opened from it.
Without `DISPATCH_AGENT_SECRETS_URL` there is no such credential, and a `DPoP` presentation is the `401 UNAUTHORIZED` `invalid bearer token` any Authorization header that is not a bearer has always been.

The document socket (`GET /ws/doc/{room}`) takes two credentials: a person's sign-in, and an access token the secrets broker issued, presented under DPoP as on the API (`internal/dispatch/api/document_socket.go`).
A broker token is decided there as the API decides it, with the same refusals (above).
Before the upgrade, the socket refuses a read-only, results, approve-only or delegated broker token with a `403`, as `GET /ws/live` does (`refuseLimitedToken` in `internal/dispatch/api/server.go`).
The sections on [read-only tokens](#read-only-tokens), [results tokens](#results-tokens), [approve-only tokens](#approve-only-tokens) and [delegated tokens](#delegated-tokens) name each kind's code.
A cookie beside a broker token is not read.
The socket reads no bearer: it looks up no personal token, verifies no Kubernetes service-account token and compares no shared token, with or without `X-Dispatch-Actor`.
A request whose sign-in resolves is admitted as that person, whatever bearer it carries beside it.
A request that presents no broker token and whose sign-in does not resolve is `401 DOC_SOCKET_CREDENTIAL_REFUSED` when it carries an `Authorization` header that is not blank.
With no such header, it is answered as the API answers a request whose sign-in does not resolve; the comment on `refuseDocumentSocketCredential` in `document_socket.go` names each code.
Each refusal is JSON, names nothing of the credential, and carries `X-Dispatch-Process` ([Which process served a socket](/legion/dispatch/server/processes/#running-more-than-one-process)).
A broker token's socket reads the room's project as `GET /api/v1/artifacts/{id}` reads it for the same token, with the token's own list and never as the browser of the token's person.
So a room of a project the token does not see answers as a room no document has: a `404` with the plain-text body `document not found` and the same `X-Dispatch-Process` header (`docs.Service.RefuseHiddenDocument`).
A broker token's socket is read-only for its whole life, whatever the token may write: the room registers it as the session the token names, answers its token message `readonly`, and takes no update it sends (`docs.SocketCaller`).
Its presence and cursors (awareness) still reach the document's other readers, as a writable socket's do, and theirs reach it.
A read-only socket, a token's or a browser's, is never credited with an edit, since the room takes no update it sends.
A program writes a document through the API instead: through the edits route, `POST /api/v1/artifacts/{id}/edits` or its successor `POST /api/v2/artifacts/{id}/edits`, or through an upload that replaces the document's text (`storeArtifact` in `internal/dispatch/api/artifacts.go`), and both keep the document rules, `409 ANSWERED_ASK_KEPT` among them (`docs.SocketCaller`).
A sign-in's socket is writable where the document service's own conditions let it: an open issue and a fleet that admits the page ([Two builds at once](/legion/dispatch/server/processes/#two-builds-at-once)).

A broker-issued token acting for its person holds `person` alone, except a confirmed box sign-in, an approve-only token and a Dispatch sign-in (`brokerTokenActor`).
A confirmed box sign-in and an [approve-only token](#approve-only-tokens) hold `person` and `approve`.
A Dispatch sign-in holds the scopes its person approved: `person`, `p0` and `issue-create`, each only if requested and approved, possibly none.
Of the broker-issued tokens, only a Dispatch sign-in's may hold `p0`; it may also hold `issue-create`, and may request either without `person`.
A [Legion daemon token](#legion-status-scope) holds `legion-status` alone.
With it, and only for its own project, the daemon opens and ends that project's one outage issue through `POST /api/v2/projects/{key}/legion-outages`.
Opening that issue is an issue creation: with `DISPATCH_ISSUE_CREATE_SCOPE` on, it needs the project in `DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS`, the deployment's grant for that one route, since the daemon's token never holds `issue-create`.
Without the grant the join answers `403 ISSUE_CREATE_SCOPE_REQUIRED` and releases its request key, so the daemon's retry opens the issue once the project is granted.
The grant allows no other create, and the daemon's create on either issue API is refused.
The pod the broker's `BROKER_EXCHANGE_ISSUE_CREATE_PODS` names for its account, such as a project's controller pod, gets `issue-create` alone when its trade proves the key bound to its live registration and does not ask for `read`.
With `DISPATCH_ISSUE_CREATE_SCOPE` on, it creates issues only in the one project it names.
See [read-only tokens](#read-only-tokens), [results tokens](#results-tokens), [approve-only tokens](#approve-only-tokens) and [delegated tokens](#delegated-tokens) for credentials limited to specific operations.

On a broker that serves no approve capability, a box sign-in approves only after its person confirms it as Dispatch's human caller.
Only that caller decides whether to give a box sign-in `approve`.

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
The broker spends the approve-only token through its proxy and never releases it to the box.

The scope gate (`gateRouteScopes`) runs before the handler and before Dispatch relays anything to the broker.
For a route that needs both `person` and `approve`, it refuses a token holding only `person` with `403 OAUTH_SCOPE_REQUIRED` naming `approve`.
It names `person` instead when the token lacks that scope, for example a Dispatch sign-in's token holding `p0` alone.
The [read-only token gate](#read-only-tokens) runs first and can refuse the request with `403 READ_ONLY_TOKEN`.
The initial gate on `POST /api/v1/asks/{id}/answer` and `PUT /api/v2/asks/{id}/state` with `answered` needs only `person`.
The transaction (`recordAnswer`) reads the ask's kind before it checks `approve`.
On an approval ask, it refuses a token that lacks `approve` with `403 OAUTH_SCOPE_REQUIRED` and leaves the request open.
A person can make these calls from a browser session or with a personal token they gave `approve`.
A decision's Keep (`POST /api/v1/artifacts/{id}/blocks/{block_id}/keep`, and `PUT /api/v2/issues/{key}/decisions/{block_id}/state` with `kept`) needs `approve` because it records that the person agreed with the decision and takes it out of what waits on their review, so a personal token holding `person` alone is refused it too.

Routes that declare `CreatesCredential` or `CreatesCredentialStates` in [`packages/envoy/internal/dispatch/api`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/api) refuse a confirmed box sign-in's token with `403 BROWSER_SIGN_IN_REQUIRED`.
For `CreatesCredentialStates`, the refusal applies only to the declared states.
[`apicode.BrowserSignInRequired`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go) documents the refusal, and the v2 OpenAPI document reports it in `x-refusal-codes` for those operations.

Only Dispatch's human caller can look up or decide a box sign-in's `approve` request.
This refusal also applies to a token that could look up or decide a machine login.

## P0 priority scope

The OAuth scope `p0` opens no route: it lets a write make work P0, and the write checks it itself.
A priority of `0` on `POST /api/v1/issues` and `PATCH /api/v1/issues/{key}` needs `p0` or the project's registered Legion controller when it changes the issue's own priority to `0`.
An issue with no priority of its own takes the priority of the nearest issue above it that has one (`resolved_priority`, `GET /api/v1/issues` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
A move under another parent or a clear of the issue's own priority needs the same authority when it changes work's resolved priority to P0.
A new child with no priority of its own under a P0 parent needs the same authority, unless the writer qualifies as the parent's architect.
The controller must use its own broker credential, and the project's daemon must publish its session.
The shared agent token never qualifies for the controller exception, even if the project does not require proven sessions for other writes.
A move that sets no parent, and the `unlink_children` of a status change, need no scope: a detach makes no issue P0.
Keeping P0, lowering it, priorities `1` to `3` and a move that leaves each resolved priority as it was need no scope.
If no exception applies, Dispatch refuses a credential without `p0` with `403 OAUTH_SCOPE_REQUIRED` and `WWW-Authenticate: Bearer error="insufficient_scope", scope="p0"`.
This refusal precedes the refusals that read the stored issue, such as `409 ISSUE_CLOSED`, and changes no issue field or event.
A close whose priorities move between the `PATCH`'s first read and its owner's lock can settle the issue's documents and is then refused (`PATCH /api/v1/issues/{key}` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
A person's browser sign-in holds every scope of `model.Scopes`, the OAuth scopes a person's own credential can hold.
A personal token holds a scope that a mint must name (`contracts.DispatchExplicitOnlyScopes`) only where its maker gave it, at the mint or at a later change of its scopes, and may hold any one of them alone.
A mint that names no scopes gives every scope its maker holds except the ones a mint must name, for a browser and for a token alike, so a browser's default is `["person", "approve"]` (`defaultTokenScopes`).
A caller can grant only scopes it holds, even when editing a token that already holds them.
A Dispatch sign-in's broker-issued token holds `p0` only where its person ticked it on the machine-login page, which starts it unticked.
The machine-login page starts a requested `issue-create` ticked.
Dispatch sign-ins and personal tokens can receive `issue-create` with `DISPATCH_ISSUE_CREATE_SCOPE` on or off.
That setting controls enforcement, not grants, and is off by default.
With it on, issue creation requires `person` or `issue-create` within existing project access, or, for a Legion daemon's own outage issue, its project's outage grant; with it off, existing create behavior remains (`refuseIssueCreateWithoutScope`).
Neither scope bypasses P0 or parent rules.
Apart from Dispatch sign-ins and the token of the pod `BROKER_EXCHANGE_ISSUE_CREATE_PODS` names, no broker-issued token holds `issue-create`; only a Dispatch sign-in's may hold `p0`.
No shared token or service-account token holds either.
A personal token that holds `read` holds no other scope but `person` (`model.ReadTokenScopes`); both token API versions refuse any other scope beside `read` with `400 TOKEN_SCOPES_INPUT` before storage.

## Read-only tokens

A read-only token is any token that holds `read`, and it may only read.
The broker mints it from a read entry (`BROKER_EXCHANGE_READ_ACCOUNTS`):
that token holds the OAuth scope `read` alone and the project scope `none`, names a service and a fixed session, and names no person and no project.
The broker refuses a result entry's request for `read` with `invalid_scope`; it never narrows a [results token](#results-tokens).
It refuses `read` with `invalid_request` on an exchange for a job entry's token, which it mints whole, with no scope, and on one for a Dispatch sign-in's token, which it mints whole with its approved scopes (`Provider.decide` in `internal/cipher/oauth/exchange.go`).
It refuses `read` with `invalid_request` on a trade for the approve capability's proxy placeholder too, since a trade narrowed to reading approves nothing (`Provider.exchangeGrant`, `placeholderReadRefused`).
A trade for a registered session's [delegated token](#delegated-tokens) takes no `scope` and no `as_of`.
The exchange hands such a trade to the delegation grant before it decides anything else (`Provider.exchangeGrant`).
The delegation grant reads the actor token and then refuses any form field but that trade's own with `400 invalid_request`, `DELEGATION_REQUEST_INVALID` (`delegationGrant` and `delegationProfile` in `internal/cipher/oauth/delegation.go`).
Where that actor token is live and the request's DPoP proof fails, the broker answers the proof's refusal, `invalid_dpop_proof`, instead of `DELEGATION_REQUEST_INVALID` (`writeDelegationError`).
For every other exchange requesting `read`, the broker keeps the session, person or service, and projects the original exchange would have named.
It uses the narrowed project scope `read-named`, `read-person` or `read-none` and can include a cut (`as_of`), the past time the token reads at.
`brokerTokenVerifier` builds the verifier with `ciphertoken.Options.ServesReadOnly` set, so Dispatch accepts such a token and marks its credential read-only (`model.Credential.ReadOnly`), with its cut (`model.Credential.Cut`).
Dispatch gives a `read-person` token that names its person the `person` scope alone, never `approve` or `p0`, and every other read-only broker token no scope (`brokerTokenActor` in `internal/dispatch/api/broker_token.go`).
The broker grants every read-only token the OAuth scope `read`, and a `read-person` token that names its person `person` beside it; Dispatch carries `read` as the credential's read-only mark, never as a scope a route could require.
A personal token minted with `read` is read-only too (`POST /api/v1/me/agent-tokens` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
Dispatch serves a read-only token on the reads of its read class that do not set `RefuseReadOnly` (`readEntry.RefuseReadOnly` in `internal/dispatch/api/read_classes.go`) and on the [caller-introspection routes](#caller-introspection), and on no other route.
Every GET route of the table declares a read class (`routeDecl.Read` in `internal/dispatch/api/routes_table.go`, or `routeRow.Read` in `internal/dispatch/api/routes_versions.go`): a read or a GET that writes.
`GET /ws/live` and `GET /ws/doc/{room}`, mounted beside the table, declare none.
A read can still record token use, rebuild caches from stored data, or store a [search record](/legion/dispatch/server/search/).
`register` refuses to mount a table with a GET row that has no class.
Every other route of the table but a caller-introspection route, a read that sets `RefuseReadOnly` among them, `GET /ws/live` and, for a broker-issued token, `GET /ws/doc/{room}`, answers a read-only token `403 READ_ONLY_TOKEN` (`contracts.DispatchReadOnlyToken`, generated from `packages/contracts`) with no `WWW-Authenticate` challenge (`refuseLimitedToken`).
A read-only token that carries a cut [reads at that past time](/legion/dispatch/server/reads-at-a-past-time/#read-only-tokens-with-a-cut).
A read that answers `as_of` answers it as of its cut, and `GET /api/v1/whoami` and its `/api/v2` successor `GET /api/v2/me` name the cut.
Caller-introspection routes answer it with no cut.
Every other read but the read of several records answers it `403 AS_OF_TOKEN_NOT_SERVED` (`contracts.DispatchAsOfTokenNotServed`) instead, naming the cut, rather than answer it with the present, and so do `GET /ws/live` and `GET /ws/doc/{room}`.
The two mounts of the read of several records (`GET /api/v1/reference-reads` and `GET /api/v2/reference-reads`) admit the token, and each single read they run answers it as its own route does: at the cut where that route answers `as_of`, and otherwise with `403 AS_OF_TOKEN_NOT_SERVED` in that member's body.
`GET /api/v2/me/inbox` is the one `/api/v2` route that answers `as_of`.
Both refusals come before the route's scopes, the sign-in check, the `Idempotency-Key` and the handler, so a refused request claims no key and writes nothing but the record of the token's use:
for a broker token, its spent DPoP proof and, wherever the process holds no memory of the tie (on its session's first request in the process, when the token names another person than the one the process last tied the session to, or when its memory of 4096 sessions dropped the session), the session's tie to the token's person ([The person a session acts for](/legion/dispatch/server/project-ownership/#the-person-a-session-acts-for)), both of which the token's verification records before the refusal; for a personal token, its last use.
`GET /api/v1/issues/{key}/results` is a read:
a read-only token's read of it asks GitHub exactly what a writer's read made at the same moment asks, answers what that read answers on the rows stored then, and stores no pull request head, no branch commit and no event.
It keeps no answer after its request: it reads the writer's claims and settles of a commit's pull requests, the unseen holds and the default-branch cache and adds to none of them, and each of its reads of the stored heads runs the writer's own statement over the stored rows with that request's own answers laid on.
As in a writer's read, `githubapp.Client.RepositoryToken` fills the installation and token caches, and the read deletes the entries of the unseen holds that a writer's read deletes: a lapsed hold (`delivery.Branches.unseenHeld`) and the entry of a branch it recognises as the repository's default branch (`delivery.Branches.isDefaultBranch`).
The REST transport records a limit GitHub answers in `github_rate_limits` for every process (`githubapp.Client.recordRESTLimit`).
So every read at the present time asks GitHub what a writer's read at that moment asks.
For each result commit of a `before_merge` check whose plan finds no stored head, claim, settlement or hold, the request makes one pulls read (`GET /repos/{owner}/{repo}/commits/{sha}/pulls`); a result of an `after_merge` or `default_branch` check makes none (`comparisonReader.prefetchCommitPulls`).
It follows each next page GitHub names, up to 10 pages of 30 results (`delivery.commitPullPages`), each page read within 16 MiB (`githubapp.CommitPullRequestsResponseLimit`).
A page past that bound fails the pulls read, so its commit reads as unknown, never as a commit no pull request heads.
For each pull request that read names, it reads commit messages when the head is in the pull request's own repository, no link names an issue, no body `Dispatch:` trailer names a key, and no eligible cited GitHub issue or branch names an issue of the pull request's repository, whatever its title or body mentions (`delivery.attributeHead`).
It reads those messages once within the results read, however many of that read's pulls reads name the same pull request (`delivery.CommitMessageReads`).
[`fetchCommitMessagesWithToken`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/intake.go) defines the paging bounds.
A pulls read planned before an earlier application of the same read learns a head at that commit is discarded when applied and still counts.
It makes one compare read for each step of an `after_merge` or `default_branch` walk that no stored branch row that still stands, no merge the request learned and no unseen hold answers.
Where the newest read of the repository failed or was refused, a step at the default branch this process last resolved for it makes none (`delivery.Branches.ApplyCommitOnBranch`); where no read ever named a default branch, a step at a branch named from the database, such as the one an issue merged into, is read as any other branch and makes its compare read.
Where no read ever named that branch, the step answers unknown; otherwise a stored branch row that still stands or a merge the request learned answers it, and it answers unknown where neither does.
For a check CI proves, a results read at the present time without `?at=` reads the check runs at each open pull request head in scope, or, where none is open, at the final head of the pull request in scope that merged last.
It follows each next page GitHub names, up to 100 pages of 100 runs.
A run of ci-ok's (`ci-ok`, or `ci-ok (<why>)`) whose `started_at` is at or after 2026-12-19T02:00:00Z, or that carries none, derives no result and reads `absent` (`CIOKEvidenceEnd`, `internal/contracts/ci_ok.go`):
ci-ok is a roll-up of every job, so from then a check names the job or target that proves it, never ci-ok.
Of a head's runs of ci-ok's, the newest that started before then decides, whatever later run of the name the head holds, such as the plain `ci-ok` a label event's run posts at a head it tested before.
It reads the default branch where the process's cached answer is older than five minutes or the newest read of the repository failed, however fresh that failure is (`delivery.Branches.DefaultBranchOf`).
A read of results [at a cut](/legion/dispatch/server/reads-at-a-past-time/) asks GitHub nothing.
It answers the results as they stood at the cut and refuses `?at=` with `400 AS_OF_NOT_SERVED`.
A read at the present time that names a commit with `?at=` asks GitHub only what a check CI proves needs:
its check runs, and, where no pull request in scope is open, a refresh of each merged one that Dispatch holds no time of merge for and whose row an attribution rule older than this build's judged, so that the read can order the merged heads (`fillMergeTimes`): a read of the pull request and, where its attribution needs it, of its commit list.
Those reads spend the GitHub App installation's rate limit, the one the writers' reads and both reconciles spend.
GitHub gives an installation at least 5,000 REST requests an hour and reports the budget in `X-RateLimit-Limit`.
A poll every N seconds of an issue whose read makes R of those reads costs R × 3600 / N of them an hour.
An issue with two uncovered result commits where the first learns the pull request heading the second (row 2 of `TestAReadOnlyResultsReadAnswersAsAWriterInEveryState`) makes four: two pulls reads, one read of that pull request's commit messages, and the default-branch read.
So a poll of it every 10 seconds spends 1,440 an hour.
A read whose issue has 300 uncovered result commits of `before_merge` checks makes at least 300 pulls reads, one for each, so 17 such reads spend 5,000.
A writer that finds no pull request headed at the commit holds the answer until Dispatch stores that head or the 12-to-24-hour deadline expires.
This long hold requires an applied pull request delivery in the last day, a repository that is not a fork and kept its name, and no pull request from a different repository in the answer.
Otherwise a nonempty answer holds for an hour and an empty answer holds for five minutes.
After a rename, the writer records a new answer under those short deadlines unless the old hold is already in its final hour.
When GitHub answers with a rate limit, the client records the wait from `Retry-After` in seconds or as an HTTP date, then `X-RateLimit-Reset` when the answer has no requests remaining, then a default of one minute.
The client does not cut GitHub's wait to one hour (`githubrate.LimitWait`).
While the hold lasts, the REST transport refuses calls with that installation's token in every process, except a call whose read of the recorded limit failed, which it sends (`githubapp.Client.heldLimit`), and the rate reading's `ReadPastHold`, which is sent while the hold is a REST call's primary limit alone.
The App's own installation lookups and token mints use the separate `app` scope.
While it holds, a results read cannot read the repository or a commit's pull requests, which is a failed discovery:
each check it could change reads `unknown` for `read_failed`, never another commit (`GET /api/v1/issues/{key}/results`, described in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
A failed read of the repository holds no later read off GitHub, so the next read asks again, while a writer's failed ask of a commit's pull requests ends its claim failed, and until the claim's five minutes end (`delivery.CommitPullReadStaleAfter`) a read of that commit asks GitHub nothing and reads its discovery as failed;
a check CI proves answers `unread` (`github_unreadable`); the CI reconcile's pass ends at the limit; and each step of the delivery reconcile is refused.
No cap bounds how many reads a read-only caller makes.
One Dispatch process runs at most `resultsComputationConcurrency` results reads that can ask GitHub at once, every caller's together, and a further read waits for one of them to end (`takeResultsRead`).
That bound limits how many reads run at once, not how many a caller makes.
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

The revocation bound for resolving a read-only broker token is documented at `ciphertoken.AffirmativeCacheTTL` (`internal/ciphertoken/brokertoken.go`).

The document socket answers a read-only broker token as `GET /ws/live` does: `403 READ_ONLY_TOKEN`, or `403 AS_OF_TOKEN_NOT_SERVED` naming the socket for one that carries a cut.
It reads no personal token, so a read-only personal token with no sign-in beside it is `401 DOC_SOCKET_CREDENTIAL_REFUSED`, as every personal token is there (above).
The other mounts outside the table take no broker token at all: those that `internal/dispatch/routes/mounted_paths.go` declares, such as `/auth/*`, `/api/github/rest/*` and the dashboard's `/`, and the probes `/healthz`, `/readyz`, `/livez` and `/metrics` (`cmd/dispatch/mounted_paths.go`).
The probes take no credential (`dispatchHandler`), so they answer a request that carries a read-only token as they answer any other caller, and none of these mounts makes a write for it.
The document socket's check, once a second, asks again only of the credential that opened it (`api.documentSocketStillResolves`).
A socket that a broker token opened asks the broker, as the live socket does, within the same bound (`ciphertoken.AffirmativeCacheTTL`), and a socket that a sign-in opened checks only that sign-in again, the sign-in cookie or, under `DISPATCH_IDENTITY=iap`, the IAP assertion its upgrade carried ([browser credentials](/legion/dispatch/server/identity/)), and nothing the request carries beside it.
So a bearer sent beside a cookie, a read-only personal token among them, cannot keep that socket open once the cookie ends.
Every 15 seconds, beside those checks, the socket also reads whether that credential still sees the project of its room (`api.documentSocketStillReadsRoom`, `404 ARTIFACT_NOT_FOUND`, [API errors](/legion/dispatch/server/api-errors/)): for a socket that a broker token opened, the token's caller as the upgrade decided it; for a socket that a sign-in opened, the person that sign-in names, as that person's browser.
A check or a project read that has no answer within three seconds closes the socket with the code on which its client reopens it.
A service whose verifier does not set the switch, the Envoy listener among them, answers a read-only broker token `401`, and the NATS auth service, which reads the broker's answer through `ciphertoken.SessionCaller` with the switch off, refuses a connection that presents one as `not_a_session`.

## Delegated tokens

A delegated token is the short-lived token the broker trades for a session registered by its project's Legion daemon.
Its project scope is `delegated`, its subject and session name that registered session, its `act.sub` names `legion-daemon:<PROJECT>`, and it holds no OAuth scope.
Dispatch opts in with `ciphertoken.Options.ServesDelegation` and carries the decision on `model.Credential.Delegated`; its read visibility is the subject's ordinary named-project visibility.
A verifier that has not opted in refuses it whole.

It may call every semantic session read under the route's ordinary scopes, visibility and handler checks.
That includes the computations that store nothing which a session's token calls: the markdown and file round trips, the related search, a result's dry run (`POST /api/v1/issues/{key}/results/dry-run`, `POST /api/v2/issues/{key}/results/dry-run`), the delivery rank (`POST /api/v1/projects/{key}/delivery-rank`, `POST /api/v2/projects/{key}/delivery-rank`) and the delivery rank across projects (`POST /api/v1/delivery-rank`, `POST /api/v2/delivery-rank`).
A dry run records no result and appends no event.
The delivery rank of one project answers only for the token's own project: any other key, a public project's included, is `403 PROJECT_SCOPE` (`postDeliveryRank`).
The delivery rank across projects reads only the issues of the projects the subject may see, as it does for any caller.
The write restriction does not narrow those reads to the delegated project: they read as the subject's token scoped to that project would, which reaches no other private project.
State-writing GETs remain closed, because each writes a row a read may not: the going-request stream (`GET /api/v1/going/requests/{id}/stream`, `GET /api/v2/going-requests/{id}/stream`) and `GET /api/v1/delivery/{timeline,measures,pipeline}` with their `/api/v2` twins.
The live socket and document-editing sockets remain closed too.
It may make only the writes below: the text answer writes and the resolve of a comment thread.

| Operation | API v1 | API v2 |
| --- | --- | --- |
| Issue comment, comment reply or ask-thread discussion | `POST /api/v1/issues/{key}/comments` | `POST /api/v2/issues/{key}/comments` |
| Document comment or reply | `POST /api/v1/artifacts/{id}/comments` | `POST /api/v2/artifacts/{id}/comments` |
| Mention-delivery reply | `POST /api/v1/comments/{id}/reply` | `POST /api/v2/comments/{id}/replies` |
| Issue message or threaded reply, text and threading only, no delivery target | `POST /api/v1/issues/{key}/messages` | `POST /api/v2/issues/{key}/messages` |
| Message-delivery reply or follow-up | `POST /api/v1/messages/{id}/reply` | `POST /api/v2/messages/{id}/replies` |
| Resolve a comment thread | `POST /api/v1/comments/{id}/resolve` | `PUT /api/v2/comments/{id}/state` with `state: resolved` |

The v1 declarations state those operations and the resolution's state, and mark four computation reads with `DelegationRead`: the two round trips, the related search and the dry run.
The two delivery-rank rows, which no v1 declaration answers for, state `DelegationRead` themselves, so both mounts of each carry it.
`applyDelegationPolicy` compiles those declarations onto their successors.
At start it refuses an invalid mapping, a computation read on a route that is no POST computation, and a row's own mark where a v1 declaration answers for the row.
The limited-token gate refuses other routes `403 DELEGATION_ONLY_TOKEN`, before scopes, login checks or keys.
The body gate admits text and the operation's placement and threading fields only.
A comment accepts no `mentions` or `delivery`, and its body may name no session or role outside code, because Dispatch would deliver to that party; an address in a code span or block, or a person, stays served.
An issue message accepts no `target`, `delivery` or `urgency`; its threading and quote placement remain available.
A reply to the token's own delivery attempt or thread delivers as any reply does.
Suggestions, delivery errors, command outcomes, other states and upload or form bodies receive the same refusal, including mixed-case and duplicate forbidden members.
It reads a v1 body within the route's bound and restores it; v2 reuses the decoder's bounded body and members.
These checks precede key lookup, claim and replay, including the run-header layer's lookup.
No result record (`POST /api/v1/issues/{key}/results`, `POST /api/v2/issues/{key}/results`), machine-login lookup, Legion outage (`POST /api/v2/projects/{key}/legion-outages`), ask answer, approval, credential mint, artifact upload or send-to-agent route is granted.

Every write must belong to the delegated project, including a referenced comment parent, ask thread, message parent or anchor document.
A target outside that project, public or private, is `403 DELEGATION_ONLY_TOKEN`.
The message-delivery callback checks the message's issue project before replay even though that route is session-scoped.
Only that callback may write a projectless conversation, and only after the existing delivery authorization admits this subject's reply or follow-up.
An unauthorized session cannot use this exception to reply to another conversation.
Delegated request keys use a separate namespace that unambiguously encodes both the subject and acting daemon, so an ordinary token or another subject of the same owner cannot replay the recorded actor.

## Results tokens

A results token is the token the broker mints from a result entry's grant (`BROKER_EXCHANGE_RESULT_WORKFLOWS`) for one GitHub Actions run.
The run itself holds only the broker's proxy placeholder: the broker's airlock proxy puts the token, with a DPoP proof of the broker's own key, into each write the proxy block of the profile `DISPATCH_RESULTS_TOKEN` allows, so the job holds no Dispatch credential.
The token holds the OAuth scope `results` alone and the project scope `results`, and names a person, one project, the session of its workflow and the run (`ci`).
That person stays inside Dispatch: the result such a token writes names the run's session and principal as its recorder and no person, and the access log names the run's session as the caller.
`brokerTokenVerifier` builds the verifier with `ciphertoken.Options.ServesResults` set too, so Dispatch accepts such a token and marks its credential results-only with the run (`model.Credential.ResultsOnly`, `model.Credential.CI`), with no OAuth scope.
Dispatch serves it on the routes whose declaration states `ResultsScope` (`routeDecl.ResultsScope`, `internal/dispatch/api/routes_table.go`), so a route added later stays closed to it until its declaration admits it.
No `routeRow`, the declaration of a `/api/v2` route, states it: of the two kinds of declaration only `routeDecl` has the field, which `v1Route` copies to the mounted route (`apiRoute.ResultsScope`, `internal/dispatch/api/routes_versions.go`).
[`resultsOnlyRefusal` and `refuseLimitedToken`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/server.go) read that permission from the mounted declarations; it does not follow an assumed successor.
It may also call the [caller-introspection routes](#caller-introspection).
Every other route of the table, every other `/api/v2` route among them, `GET /ws/live` and `GET /ws/doc/{room}`, answers it `403 RESULTS_ONLY_TOKEN` with no `WWW-Authenticate` challenge (`refuseLimitedToken`), before the route's scopes, the sign-in check, the `Idempotency-Key` and the handler.
The refusal's message names the routes of the results list and the caller-introspection routes the server mounts, one text on every route that gives it, `/api/v1` and both sockets included.
A service whose verifier does not set that switch, the Envoy listener among them, answers a results token `401`.

## Approve-only tokens

An approve-only token is the token the secrets broker mints for a person's approve grant.
Where the broker serves the approve capability, a box session trades its sign-in for a placeholder of that grant.
The broker's proxy replaces the placeholder with the token, which is bound to the broker pod's own key.
The proxy never releases the token to the box.
It holds the OAuth scope `approve` alone and the project scope `person`, and names a person and a session and no service and no project.
`brokerTokenVerifier` builds the verifier with `ciphertoken.Options.ServesApproveOnly` set, so Dispatch accepts such a token as its person with the scopes `person` and `approve`, never `p0`, and marks its credential approve-only (`model.Credential.ApproveOnly`).
Dispatch serves it on routes whose declarations state `ApproveOnly` (`routeDecl.ApproveOnly` in each route's file under `internal/dispatch/api`).
`approveList` in `approve_policy.go` reads those declarations, not the `approve` scope alone, and includes approval-request answers.
Personal-token mint and update (`POST /api/v1/me/agent-tokens`, `PATCH /api/v1/me/agent-tokens/{id}`) are excluded because they could write an approve credential to the box.
Each route on the list is an `/api/v1` route.
On `/api/v2`, the token may call the [caller-introspection routes](#caller-introspection) and the successor of each listed route, so the list is written once and the two versions cannot drift.
If a successor route uses the body's `state` to choose the operation, it admits that token only for the states mapped by [`applyApprovePolicy`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/approve_policy.go).
Any other state such a route declares is `403 APPROVE_ONLY_TOKEN` once the decoder has read the body within the route's bound: after the route's scope, login, project and session checks, and before the authority gate's rules, the keyed layer and the handler (`gateApproveOnlyStates`).
A state the route does not declare is the decoder's `400 STATE_INVALID`.
The `/api/v2` document lists the `403` on the operations the token may not call whole but those of the delivery and Legion rows of the INFRA-979 tree and of the test hooks, which list no refusal codes.
The list is compiled against the route table once, as the table is built (`applyApprovePolicy`), and the table's rows carry what it admits.
A table the list does not map onto is refused when it is built, so Dispatch does not start: an entry that names a route the table does not mount or names a route twice, a successor that is missing, deleted or not mounted, a state the successor does not declare or a state for a successor that takes none, a state for a successor the decoder does not read, where no state check holds the token, and no state for a successor that takes several operations by state.
Every other route of the table, `GET /ws/live` and `GET /ws/doc/{room}`, answers it `403 APPROVE_ONLY_TOKEN` (`contracts.DispatchApproveOnlyToken`, generated from `packages/contracts`) with no `WWW-Authenticate` challenge (`refuseLimitedToken`), before the route's scopes and everything else it does.
The refusal's message names both versions' routes of the approve list and the caller-introspection routes the server mounts, one text on every route that gives it, `/api/v1` and both sockets included.
The answer route serves every kind of ask, so `recordAnswer`, which both versions' answers call, refuses such a token the answer of any ask that is not an approval request with the same `403 APPROVE_ONLY_TOKEN`, once the ask's kind is read inside the answer's transaction and before anything is written (`approveOnlyAnswerRefusal`): a question's answer, its free text among it, is no approval.
The same refusal comes first for a keyed answer: a request that carries an `Idempotency-Key` has the ask's kind read alone, after the route's id is resolved and, on `/api/v2`, after the body is read within its bound and its state is checked, and before the keyed layer looks the key up, claims it or replays what it holds (`gateApproveOnlyAskAnswer`).
So the token is never handed an answer that another request of its person stored under that key, a saved answer included, and an ask it may not answer claims no key.
An id that names no ask gets the route's own `404`: `404 ASK_NOT_FOUND` on `/api/v2`, and `404 NOT_FOUND` on `/api/v1`.
A kind that Dispatch cannot read refuses the request, and the request does not reach the keyed layer.
`gateApproveOnlyAskAnswer` in [`approve_policy.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/approve_policy.go) routes a read failure through `writeHandlerError` in [`handler_errors.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/handler_errors.go), and answers `503 DATABASE_UNAVAILABLE` when Dispatch has no database.
A request with no key does no keyed lookup, so it keeps the refusals the engine gave it.
On `/api/v2`, `PUT /api/v2/asks/{id}/state` holds a body that repeats the answer the person gave, which is a genuine no-op that answers `200` and writes nothing for the person's own credential, to the same `403`.
On `/api/v1`, an answer that names no `expected_answer_at` to an answered ask is never a no-op: the engine's existing-answer conflict (`409 ASK_CLOSED`) comes before its check of the ask's kind (`approveOnlyAnswerRefusal`).
Both refuse the write, but not the same way.
A service whose verifier does not set the switch answers such a token `401`, and the NATS auth service refuses it as `not_a_session`.

## Caller introspection

A caller-introspection route tells a caller what its own credential may do, so every credential class reaches it: its row states `CallerIntrospection` (`routeRow.CallerIntrospection`, in its file under `internal/dispatch/api`).
`refuseLimitedToken` resolves a personal token as on every route and then runs the route for every caller, so a delegated token, a results token, an approve-only token, a read-only token and one that carries a cut each reach its handler, which applies the credential's own limits inside its answer.
Such a route answers a token that carries a cut with no cut, and refuses an `as_of` key `400 QUERY_KEY_UNKNOWN`, as every route whose query the decoder reads does (`apiRoute.decoded`).
A `/api/v2` route whose query the decoder does not read refuses `as_of` with `400 AS_OF_NOT_SERVED` instead (`apicode.AsOfNotServed`).
The mark changes neither the route's authentication requirement nor its resource kind, so such a route that is not public still answers a request with no credential `401`.
[`callerIntrospectionRoutes`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/read_classes.go) defines which routes may state it, and `readClassRefusals` refuses any such route that also declares `CreatesCredential` or `CreatesCredentialStates`.
The mounted routes are generated in the [HTTP API reference](/legion/dispatch/reference/api/).
The refusal codes of each `/api/v2` operation are in its `x-refusal-codes` member in the OpenAPI document (`GET /api/v2/openapi`), not in that reference.
The `/api/v2` document lists none of the limited-token codes on such a route's operation (`openAPIOperationCodes`).

## Job tokens

A job's token is the token the broker mints from a job entry: `BROKER_EXCHANGE_JOB_ACCOUNTS` for a pod, `BROKER_EXCHANGE_JOB_WORKFLOWS` for a GitHub Actions workflow, and `BROKER_VM_EXCHANGE_JOB_ACCOUNTS` for a machine.
The entry names an identity, its projects and, where it fixes one, a session, and it names no person.
The token names that identity as its service (a pod's `system:serviceaccount:<namespace>:<name>`, a workflow's `<repository>/<workflow path>@<ref>`, or a Google account's address), names no person and holds no OAuth scope.
Its project scope is one of two:
`named` with the one project its entry names, or `public` with the private projects its entry lists, 0 to 16 of them, beside which it reaches every public project.
`brokerTokenActor` resolves it to the session it names, with `Service` set to that identity, no `Owner` and no scope, and carries its project scope and its list on the credential (`model.Credential.ProjectScope` and `Projects`).
A `named` job token sets `Actor.Project` and follows the same [project check](#project-scope) as a person's token scoped to that project.
A `public` job's token names no one project, so the project check holds it to none: it writes wherever Dispatch's own rules let a token that names no project write, a write that belongs to the deployment included.
The private projects of its list limit no write at this release.
It holds no OAuth scope, so every route whose `scopes` name `person` or `approve` refuses it `403 OAUTH_SCOPE_REQUIRED` at its scope gate.
The [sign-in check](#sign-in-required) lets it write, and Dispatch records each write under the token's session, for its service and under no person.
`GET /api/v1/whoami` answers it with `owner` null, `service` its identity, `session` its session, `scopes` `[]`, `project` its one project for a `named` token and null for a `public` one, and `project_scope` `named` or `public`, which tells it from a machine's token, whose `project_scope` is `person` and whose every write the sign-in check refuses.
`GET /api/v2/me` answers `person` null where whoami answers `owner` null.
The [access log](/legion/dispatch/server/access-log/) identifies the credential as `broker-token:service:<identity>`.
The Envoy listener and the NATS auth service take both shapes too, through the same verifier (`internal/ciphertoken`).

## Legion status scope

A Legion daemon's own broker token holds the OAuth scope `legion-status` and no other.
The broker grants that scope only to the token of an account entry whose fixed session is `legion-daemon:<PROJECT>` of the entry's own project, and Dispatch reads it only on a token scoped to one project.
No other credential holds it: a personal token cannot (`400 TOKEN_SCOPES_INPUT`), and no credential holds it beside `person`.
Dispatch reads it as the proof of the daemon's own token on each write of an issue's records that asks [`isIssueDaemon`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/issue_role_holders.go), itself or through `requireIssueDaemon`, such as its step records, their ratings and experiments, its plans, its attestation records, its role holders and its handoffs' `step_session`.
A handoff's `step_session` takes only the issue's own daemon on its own broker token, which proves its session (`handoffStepSession` in `internal/dispatch/api/handoffs.go`, `403 HANDOFF_FORBIDDEN`).
Where the project's `proven_sessions` is on, a write of role holders takes only a proven session (`403 ROLE_HOLDER_NOT_PROVEN`, `internal/dispatch/api/issue_role_holders.go`).
A step record and its commits, for a run of role `acceptance` alone, may also be written by the issue's assignee on a credential that holds the `person` scope (`requireStepWriter`, `refuseAllButTheAssignee` in `internal/dispatch/api/steps.go`).
A broker token that proves the daemon's session but holds no `legion-status` writes none of those records as the daemon.
A Legion issue's status, its `legion` label and its parent are written as any other issue's are, with two exceptions.
Removing the `legion` label from an issue needs a person's own credential (not a person's pod token) or the project's controller on a credential that proves its session, and Dispatch refuses any other such write with `403 LEGION_LABEL_NOT_PERMITTED`.
In a project the parent-status rule lists, a status change on a child Legion runs, or a move of a Legion root to backlog, needs the same, apart from the moves the rule leaves to the project's daemon and to the child's managing architect; Dispatch refuses any other with `403 STATUS_WRITE_NOT_PERMITTED`.
[Statuses](/legion/dispatch/issues-and-projects/#statuses) says which moves those are, and `childStatusRightsText` and `legionLabelRightsText` (`internal/dispatch/api/issue_status_rights.go`) hold the text of both rules that the issue-write routes publish in the [HTTP API reference](/legion/dispatch/reference/api/).

## Project scope

Under the general access test, an ordinary credential that names one project may write every project's objects that a credential naming no project may write, except the objects of a private project that the credential does not name.
Results and delegated tokens are narrower: their writes stay in their own project, with the delegated message-delivery exception described [above](#delegated-tokens).
One function holds that test: `access.CredentialCovers` (`internal/dispatch/access/credential.go`).
Each write check passes it the visibility of the target's project (`projects.visibility`), which it reads in the statement or the transaction that reads that project, before the route writes anything.
The project's delivery rank (`POST /api/v2/projects/{key}/delivery-rank` and its `/api/v1` mount), which is a read, passes `true` instead: it asks whether the credential's list covers its own project as if that project were private, the strictest case (`postDeliveryRank`).
A write to a private project that the credential does not name writes nothing.
The caller gets exactly the answer, in status, code and message, that it gets at the same check for a target that does not exist, so it cannot tell the two apart.
Issue creation adds a check that the general access test does not make (`refuseIssueCreateWithoutScope` in [`issue_create_scope.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/issue_create_scope.go)).
With `DISPATCH_ISSUE_CREATE_SCOPE` on, a credential that holds `issue-create` without `person` and names one project creates issues only in that project.
A create in any other project, a public one that `access.CredentialCovers` covers included, gets `403 ISSUE_CREATE_SCOPE_REQUIRED`.
Every mutating route declares what its write belongs to (the `WriteClass` of its `routeDecl` or the `Scope` of its `routeRow`, in its file under `internal/dispatch/api`;
a `GET` route declares nothing), in one of the classes of `writeScope`, whose comments in `internal/dispatch/api/routes_table.go` say what each covers:
*a project's* — a write to an object that the request's path names and that belongs to one project;
*a project the body names* — a write to one project that the request's body names rather than its path, so its handler makes the same check once it has read that project;
*the calling session's* — a write that belongs to the calling session rather than to any project, which the [session check](#session-scope) or the route itself holds to its caller (a reply to a delivery is the reply of the session it went to, of the live holder the listener's role lookup names for a delivery sent for a `role:` route, or of a successor the listener names for one sent to a `session:` route);
*the deployment's* — a write that belongs to the deployment rather than to any project, such as a project's creation or a change to a deployment-wide setting;
and *none* — a route that writes nothing and reads no row, whose answer it computes from its body alone (`scopeNoWrite`).
`Register` wraps every mutating route in three checks (`internal/dispatch/api/project_scope.go`), which run after the caller is resolved and before the handler.
The sign-in check holds every such route, the project check the routes classed *a project's* and *the deployment's*, and the session check the routes classed *the calling session's* whose path names a session.
A project or a session that a request's body names is checked further in, by the handler or by the `/api/v2` authority gate (`gateV2Authorities`), and a route classed *none* has no write to check.

The project check resolves, by one read, the project of the object that the request's path names (`resolverOf` holds the resolver of each kind of object), and lets through a target of every project that `access.CredentialCovers` covers, except in the cases that follow.
It refuses an ask that the path names by its id, and the issue of a comment's create, where its caller does not see it (`withinSeenTarget`).
It refuses a document that the path names by its id where its caller does not read the document's private project (below).
For a retraction of a result, it reads, in a second read, the project of the result's check's issue, and refuses the retraction where the credential does not cover that project (`secondProjectResolverFor`, below).
It fails closed, so a target that resolves to no project at all (an object belonging to none) or to nothing at all (no such row, or an id Postgres will not read as a uuid) is still refused: `403 PROJECT_SCOPE`, or, for a [delegated token](#delegated-tokens)'s write on a route not marked `DelegationRead`, `403 DELEGATION_ONLY_TOKEN` (`projectScopeRefusal` in `internal/dispatch/api/delegation_policy.go`).
The project check's `403 PROJECT_SCOPE` names the project the credential names, and nothing of the credential.
An object of a private project that the credential does not name gets the same refusal, with the same message.
A write whose path names a document by its id is held to the caller's own projects too: when the person that the credential acts for is not on the access list of a private project that the credential names, a document of that project gets the refusal of a target that resolves to nothing (above) from every credential that names one project and reaches the check (`callerProject`), a delegated token's included.
So each such credential gets the same answer for such a document as for an id no document has.
Apart from those three writes, of a document or an ask named by its id and of a comment's create on an issue, every write that the credential's list covers passes the project check, whatever its person reads.
A document that such a write names by its issue's or its project's key is then answered by the document check with the `404` of a document, an issue or a project that does not exist, while a key nobody holds is refused by the project check.
So a scoped caller can tell an object that it may write from an id nobody holds: a write to the one reaches its handler, and a write to the other is refused.
It cannot tell an id nobody holds from an object of a private project that it does not name.
Failing closed does not close that existence oracle and does not claim to.
Nothing is read out that way: no GET route is project-scoped.
Each resolver sends Postgres the path value as the prefix layer left it (`resolveIDPrefixes`), the value the handler behind it sends too, so the check reads a path exactly as the handler then addresses its row by it.
That layer rewrites an id written as a unique prefix to the whole id, and an `{id}` that Go's `uuid.Parse` reads to its canonical spelling, and leaves any other value as written.
Postgres's uuid parser also takes spellings that `uuid.Parse` refuses, such as a hyphen after any group of four digits, so a check that parsed ids in Go would resolve nothing where the handler resolves a row.
A deployment-wide write is `403 PROJECT_SCOPE_DEPLOYMENT`, naming the credential's project and the route:
a credential that names one project may not create another or change a setting that is not any project's.
`POST /api/v1/issues` takes its project from the body rather than from its address, so its handler makes the same check the moment that project is settled
— before the ref is resolved to an issue already imported, and before anything is written.
The checks before it read no project, so a credential that names one project gets one answer for a private project that it does not name and for a project that does not exist, whatever else the body holds: at that check, `404 NOT_FOUND`, and a create with no title gets it too.
A project key that is empty or is not a project key keeps its `400`, and a credential that names no project is answered as before.
`POST /api/v1/going/requests` takes its project from the body too, and its handler makes the same check before it records the question.
A credential that names one project may ask of every project that `access.CredentialCovers` covers, and of every project at once.
Such a credential gets `404 PROJECT_NOT_FOUND` for a private project that it does not name and for a project that does not exist, with one body for both.
A credential that names no project is answered as before: its question of a project that does not exist is recorded.
A dependency target (`needs` or `blocked_by`) and a parent may each be an issue of any project.
The issue create and `PATCH /api/v1/issues/{key}` make the same check for the parent and for each dependency target, before any lock is taken (`foreignDependencyTargets`) and again under the locks (`writeBlockedBy` for a target, and `validateIssueParent` or the create's own read of its parent for the parent).
For a credential that names one project, the first check reads every key in one statement and refuses the first key that no issue holds or that is of a private project the credential does not name, in the order that the reads under the locks ask: the parent, then the targets in key order.
Such a parent is `400 PARENT_INPUT` and such a target uses the selected dependency member's refusal, each with the message of a key that does not exist.
The check comes before a create's near-copy gate and before a `PATCH` settles the documents of an issue it closes.
No check that comes before it reads an issue those keys name, so a key that does not exist and a private key get one answer whatever else the body holds.
Issue creates and patches accept `needs` and `blocked_by` as names for the same dependency list.
A non-null `needs` takes precedence unless both members carry identical JSON bytes.
Identical bytes select `blocked_by`, retaining its input and JSON-decoder refusals; equal decoded lists with different whitespace or escape bytes select `needs`.
The `dispatch issue` command sends identical bytes under both names, so its writes keep the `blocked_by` refusals.
A null under either name is absent: a null `needs` leaves `blocked_by` to decide, and a patch with both null or absent leaves the dependencies unchanged.
Either null is allowed beside the status-change options of a v2 issue patch; `[]` under either name clears the list.
[`issue_relations.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/issue_relations.go) owns the member selection and refusals.
Answers and state events carry both members with equal arrays over current `issue_links` storage, retaining `blocked_by` in the event index and as the graph edge kind.
This write path adds no `graph_tuples` rows or projection columns.
`PATCH /api/v1/issues/{key}` and `PATCH /api/v2/issues/{key}` also take `needs_add` and `needs_remove`, which add and remove the blocked-by links they name and keep every other link the issue holds.
Each route's entry in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) and the [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/) gives how many keys each member takes, their refusals, the cycle code and the `needs_change` the answer carries.
Only a key of `needs_add` is a target: the check before any lock and the check under the locks read those keys alone (`writeNeedsChange` under the locks).
A key of `needs_remove` gets no check, since removing a link closes no cycle.
The write takes the dependency locks that a replacement write takes (`lockIssueDependencyWrite`), reads the issue's links under them and merges the change into that read (`mergeNeeds`), so two such writes of one issue run one after the other and each keeps the change of the other.
A result and its retraction are appended to the check's issue, which a parent of another project can put in another project, and which the path does not name.
The two results routes, `POST /api/v1/issues/{key}/results` and its dry run (`POST /api/v1/issues/{key}/results/dry-run`), leave out each check of a private project that the credential does not name when they resolve the body's `check`.
So such a check alone is `400 UNKNOWN_CHECK`, the answer for a check that does not exist, and a `409 CHECK_AMBIGUOUS` names no issue of that project.
Then they make the same check for the check's issue once, before anything is written.
`POST /api/v1/results/{id}/retract` makes it in the project check, beside the check of the result's own issue, before the request's `Idempotency-Key` is read and before the body is read, and again before it takes that issue's owner lock.
For a check of a private project that the credential does not name, it answers `403 PROJECT_SCOPE` with the message of a result that does not exist, whatever the request holds.
A status change's cascade can write a descendant of another project: `include_children` moves it or `unlink_children` unlinks it.
`POST /api/v1/issues/{key}/status-change` and its dry run make the same check for each issue a step of the call writes, under the issues' owner locks and before the first step (`planStatusChangeUnderLocks`).
The cascade leaves out each issue of a private project that the credential does not name, and each descendant that it reaches only through such an issue.
It does not move or unlink those issues, and neither its answer nor its dry run names them.
The parent status rule still judges an issue of such a project, and the `issues` of a `409 PARENT_STATUS_CONFLICT` leave it out.
An acceptance write of `PATCH /api/v1/issues/{key}` (`refuse_open_foreign_children`) is still refused while such an issue is an open child of the issue, and the `issues` and `error` of its `409 FOREIGN_CHILD_OPEN` leave that child out.

The sight gate (`internal/dispatch/api/sight.go`) holds each route to the sight class the route states, except a write of a project's row by a broker token that names a project, which the project check holds (below).
Under `sightUntilPrivate`, `sightOwn` and `sightDeployment`, the gate holds no row to what its caller sees; the list below says what each class holds.
Every route states a sight class, and the server refuses to start with a route that states none.
It resolves the caller's viewer in front of the handler (`access.Resolve`, `requestViewerOf`) and carries that read to the prefix layer, the gate and the handler.
A handler that reads in a snapshot of its own resolves the viewer again inside that snapshot, as the asks list (`GET /api/v2/asks`) and an agent's conversations (`conversationVisibility`) do.
Every class but `sightOwn` and `sightDeployment` reads that viewer, but for a browser's request on a `sightPath` route that admits a bearer alone, which that route refuses whatever row its path names (below).
The gate refuses a caller whose credential does not resolve or whose lookup fails, such as `503 SIGNIN_UNAVAILABLE` while the identity service cannot answer, with that refusal, so no request whose viewer read failed reaches a handler.
`GET /ws/doc/{room}` with no Authorization header, or a blank one, refuses a sign-in it could not read as the API refuses one: `401 NO_IDENTITY`, `503 SIGNIN_UNAVAILABLE` where the sign-in issuer cannot be reached, or `500 IDENTITY_ERROR` with no identity configured.
Beside any other Authorization header that is not a DPoP presentation, it reads the sign-in alone and answers every failure `401 DOC_SOCKET_CREDENTIAL_REFUSED` (`refuseDocumentSocketCredential` in `internal/dispatch/api/document_socket.go`).
A broker token that names a project writes a project's row under the project check, not the gate: its list decides the write, a write that names a private project's document by its id is held to what its person reads too, and a restricted member's token writes the projects it lists alone, so a public project it does not list answers `403 PROJECT_SCOPE`.
The gate still reads what such a write's person sees, once, in front of the project check, and refuses a caller it could not read, a store error or a timeout among the causes, with that failure, never falling back to the list.
The project check and every hold of its handler that names another row take that one read, the holds seeing the project the token lists beside it, so such a write is told no more of another project's row its person does not see than of a row nobody holds.
The gate holds every read by that token, and every write by a credential that names no project, as it holds any other request.
A deployment that holds no private project and no restricted member answers every request as before: an open viewer sees every row while no project is private, and the gate reads no row for it.

- `sightPath`: the path names one row, an issue, a project, a document, an ask, a comment, a message or a check result, or, for the upload into an agent's conversation, the session, held to the rule that reads that conversation's files.
  For a caller that does not see every row, a row it does not see and a row nobody holds get one answer from the gate, before the project check, the body's decoder, the idempotency key or the route read anything: a 404 with the code the route answers for a missing row of that kind, or, on a write by a credential that names one project, the project check's `403 PROJECT_SCOPE`.
  So the upload's `400 INVALID_SESSION_ID` for a malformed session id reaches only a caller that sees every row.
  An ask its path names by its id, and the issue a comment's create names, are judged instead by the hidden-target check in front of the gate, the one check of that row: it hands a request for a row its caller does not see on, marked, so the route answers it exactly as it answers a missing row, the decoder's refusal included, and the gate reads no second check of it.
  A check result is also held to the project of the issue its check belongs to.
  A route that admits a bearer alone answers a browser its own refusal, whatever row its path names.

- `sightFiltered`: the handler's own statements hold what the route reads to the caller's viewer, or each member of a batch read runs its own route's gate.
  The routes of the class, search among them, are those whose declaration states `Sight: sightFiltered` in its file under `internal/dispatch/api`.

- `sightUntilPrivate`: no statement holds the route's rows to the viewer yet.
  The gate admits every full member, whatever is private, and answers a restricted member `403 RESTRICTED_MEMBER`, so the class refuses no caller this deployment serves today and the route answers a full member as it did before the gate; what the route's own reads hold they still hold, such as the prefix layer's document clause.
  The class does not hold its rows to the projects a caller sees, which an outside collaborator needs.
  `GET /ws/live` and `GET /ws/doc/{room}` apply the same rule when the socket opens only, and refuse a restricted member there alone.
  After that, each socket's check (`whileCallerResolves`) asks again, every `CredentialCheck`, whether the credential that opened the socket still resolves: for the live socket, whichever credential opened it (`callerStillResolves`), and for the document socket, the broker-issued token or the browser's sign-in that opened it (`documentSocketStillResolves`).
  Every `roomReadInterval`, the document socket's check also reads whether that credential still reads the project of the room's document (`documentSocketStillReadsRoom`).
  Neither re-checks the viewer the gate read.

- `sightOpenOnly`: `403 RESTRICTED_MEMBER` to a restricted member: the merge bot, the forward-merge read, GitHub's reads, the credential decisions but a personal token's mint and change, the revoke of a credential grant and the deployment's own writes.
  The GitHub proxy (`/api/github/rest/`) refuses a restricted member the same way.
  So do the creates whose path names no row: an issue and a project.
  Issue create also holds the project its body names to the caller: a project it does not see gets the 404 a project no row holds gets.
  The answerer request holds its body's project to no viewer: a question about a project the caller does not see is recorded and answered as one about a project no row holds, and the run reads only what the caller sees.

- `sightOwn` and `sightDeployment`: the caller's own rows, and rows of no project or conversation.

An id written short (the prefix layer) names only rows the caller sees, so a prefix of a row it does not see matches nothing.
A kept comment list or event feed is keyed by the projects its caller sees.

## Session scope

The session check holds the rows classed *the calling session's* whose path names a session and that declare no OAuth scope, such as `POST /api/v1/agents/{session_id}/artifacts`, to the session the caller's credential proved (`withinSessionScope`):
addressing another session's conversation there is `403 SESSION_SCOPE`, naming the route and the session addressed and pointing at `GET /api/v1/whoami` for the session the credential acts for.
A row of that class that declares an OAuth scope, such as `PUT /api/v1/me/agents/{session_id}/state`, passes whatever session the credential proved: a person writing there writes into a session that is not their own.
Only a broker-issued token proves a session;
a cookie, a personal token, a Kubernetes service-account token and the shared token prove none and are untouched, so a person still uploads into the conversation they name.

## Sign-in required

The sign-in check refuses writes by broker tokens that name a service but no person, unless their project scope is `named` or `public`.
This exception admits both kinds of [job token](#job-tokens), the `named` exchange account token that names no person, and a [delegated token](#delegated-tokens) whose subject names a service and no person, since Dispatch reads every broker project scope as its base (`oauthwire.BaseProjectScope`), `delegated` and `read-named` as `named`.
So it refuses an access token the broker issued to a machine nobody has signed in on, whose project scope is `person`, with `403 SIGN_IN_REQUIRED`, naming that service and `agent-secrets login`, the command that signs a person in on the machine.
The rule names the project scopes that write (`writingServiceScopes` in `internal/dispatch/api/project_scope.go`) and refuses every other, so it fails closed: a project scope the broker answers later is refused until this rule names it or `oauthwire.BaseProjectScope` reads it as one this rule names.
It never refuses a read-only token, whatever its project scope (`signInRequired`): the limited-token gate refuses such a token's writes before this check (below).
It stands in front of every mutating route whatever its class, and outermost of the three, so such a caller is told it may make no write at all rather than which session the write it tried belongs to.
Such a caller's token is held to no one project, so the project check has nothing to tell it.
Its `GET` reads are untouched: the machine reads through every `GET` route its session may read.
A read sent as a `POST`, such as the delivery rank across projects (`POST /api/v2/delivery-rank`), is refused as a write is, since the check stands in front of every route that is not a `GET`.
What it may not do is write, because nobody signed in on that machine and no job entry lists it, so nobody stands behind the write.
A broker token that names a person, a job's token and every other credential pass this check.
The broker can mint a `named` token without a person or project from a `BROKER_EXCHANGE_ACCOUNTS` entry of the form `<service account>==`.
That token passes the sign-in check, and each write records the token's session acting for its service account rather than a person.
Every verifier admits that shape only when its service is a Kubernetes account (`system:serviceaccount:<namespace>:<name>`) and it holds no OAuth scope, as the broker mints it.
The token has no OAuth scope, so Dispatch refuses a call that requires `person`, `approve` or [`p0`](#p0-priority-scope) with `403 OAUTH_SCOPE_REQUIRED`.
`GET /api/v1/whoami` answers `sign_in_required` from the same decision this check makes: true for a machine nobody has signed in on whose token may write, and false for every other credential, a job's token and this account token and every read-only token among them.
A read-only token may name a service and no person, as an account entry's token narrowed to reading does.
The limited-token gate refuses it with `403 READ_ONLY_TOKEN` before the write layers except on a caller-introspection `POST`, where the token can reach those layers and `signInRequired` returns false.
Signing a person in does not change what that token can do.

The project check is a no-op for a credential that carries no project
— a browser cookie, a personal agent token, a Kubernetes service-account token, the shared token, an access token the broker scoped to a person rather than to one project, and a `named` token of an account entry that names no project.
The session check is a no-op for a credential that proves no session
— a browser cookie, a personal agent token, a Kubernetes service-account token and the shared token — and on a row that declares an OAuth scope.
Every broker-issued token proves its session, and the session check holds it to that session on every row it covers that declares no OAuth scope ([session scope](#session-scope)).
That is the rule and not a transitional measure: every caller that exists today writes exactly what it wrote before.
A read-only token may carry a project, as a token narrowed from one scoped to a project does.
Only a caller-introspection `POST` can take it past the limited-token gate to the write layers.
A job's `public` token names no one project either, so the project check is a no-op for it: the private projects of its list limit no write.
It holds no OAuth scope, so it reaches no row that declares one, and the session check holds it to the session it proved on each row it reaches whose path names a session.
A job's `named` token carries its one project, and the project check judges it as it judges a person's named token for that project.

