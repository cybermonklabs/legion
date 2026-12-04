# Dispatch HTTP server

Go binary serving the Dispatch dashboard and API.
People sign in through a Cognito sign-in pool or with Google directly, where the `DISPATCH_SIGNIN_*` settings configure one, and are named by lowercase email;
the web app's GitHub reads go to GitHub as the GitHub App.
Dispatch keeps application state in Postgres.
Its subcommands (`census`, `settings`, `routes`, `openapi`, `operating-limits`, `mounted-paths`, `rebuild-refs`, `backfill-files` and others) are the `subcommands` table in `cmd/dispatch/subcommands.go`, and an argument it does not know is refused with every one named.
See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts packages/envoy/cmd/dispatch/README.md` checks the layout, and `--write` fixes it.

## Required configuration

Each Dispatch setting has a row in `cmd/dispatch/settings.go`.
`envoy-dispatch settings` prints that table.
The site generates the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) from this output.

Agents normally authenticate with a personal `dsp_` token minted in Settings, sent as `Authorization: Bearer <token>`.
`DISPATCH_AGENT_TOKEN` remains the shared devbox fallback and does not attribute callers to an owner.

With `DISPATCH_OIDC_ISSUER` and `DISPATCH_OIDC_AUDIENCE` set, a Kubernetes pod's projected service-account token is a third bearer credential:
the server reads the issuer's discovery document in the background from boot, retrying after one second and doubling to thirty while it fails (each failure logged at ERROR at most once a minute), and an issuer that cannot be reached refuses nothing;
it verifies a JWT-shaped bearer against the issuer's published keys, the configured audience, and the token's expiry.
Until the document has been read, a JWT-shaped bearer is `503 OIDC_ISSUER_UNAVAILABLE`, never a 401, and every other credential is served.
Half the pair refuses to boot, naming the missing variable; neither leaves bearer handling exactly as it is without them.
A verified caller acts as the `session` it names in the request body, and every actor it writes carries `service`, the token's verified subject (`system:serviceaccount:<namespace>:<name>`)
— set from the token, never from the body.
A JWT the verifier rejects is `401 OIDC_TOKEN_INVALID` naming the reason class; it is never retried as a personal token.

With `DISPATCH_AGENT_SECRETS_URL` set, an access token the secrets broker issued is a fifth credential, and the only one that proves a session of its own.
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
A verified caller acts as the session the token names, for the person it names, or, where the broker names none, for the service it names (the fleet of the machine holding it, the service a read entry names, or the identity a job entry lists), and `actor` in the body does not decide that session:
absent is accepted, one naming the same session is accepted and its `origin` kept, and one naming any other writer is `403 ACTOR_SESSION_MISMATCH` naming the session the token carries.
A token scoped to one project carries that project on every actor it writes, set from the token and never from the body;
a token scoped to its person names no single project and carries none.
A read-only token names no project, unless it narrows a token scoped to one project, and then it names that project as the one it reads as and writes none.
A job's `public` token names no one project either (below).
Every actor such a write records carries `proven: true`, as a browser's person does, while a session a body names under any other credential carries no `proven`:
a reader that trusts only a session the server saw proved reads that mark, and a document version's author keeps it only when every write merged into that author carried it.
Each refusal is its own code and none repeats the token:
`401 BROKER_TOKEN_NOT_ACTIVE` (the broker does not hold the token live), `401 BROKER_TOKEN_PROOF_INVALID` (the proof did not meet RFC 9449 Section 4.3, a proof presented twice included
— a proof is single use by its `jti` and target URI), `401 BROKER_TOKEN_KEY_MISMATCH` (a sound proof signed by a key that is not the token's), `401 BROKER_TOKEN_NOT_A_SESSION` (the token is live but is no session's credential:
it names no session, it names neither a person nor a service, it was issued to a client other than the exchange a session's token comes from, which a machine login's own access token is, or its project scope and its OAuth scope are a shape no broker mints (the scope `read` or a cut beside the project scope `named` or `person`, the project scope `public` beside a person, without a service or beside any OAuth scope or a cut, the project scope `named` beside no person and any OAuth scope, the project scope `none` or a narrowed one in any shape but a read-only token's, or the scope `approve` outside the approve-only shape (`approve` alone) or confirmed box sign-in shape (`person approve`); `ciphertoken.ErrNotASession` holds the whole list)
— Dispatch records a write under the session its credential proved, so it acts on none of these rather than letting a body name a session for a credential that names none), `429 BROKER_TOKEN_RATE_LIMITED` (the introspection bucket of this caller address, `auth.ForwardedAddress` under `DISPATCH_TRUSTED_PROXY_RANGES` (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), is empty;
nothing was asked of the broker) and `503 BROKER_UNAVAILABLE` (the broker answered nothing, so the token was never judged
— a 503 for the reason `OIDC_ISSUER_UNAVAILABLE` is one).
The live socket (`GET /ws/live`) re-resolves its caller every heartbeat from the request that opened it, and for this credential that re-resolution is the broker's introspection answer alone:
the upgrade's proof authenticated it and cannot be presented a second time.
Without `DISPATCH_AGENT_SECRETS_URL` there is no such credential, and a `DPoP` presentation is the `401 UNAUTHORIZED` `invalid bearer token` any Authorization header that is not a bearer has always been.

A broker-issued token acting for its person holds `person`, plus `approve` for a confirmed box sign-in (`brokerTokenActor`).
A Dispatch sign-in holds the scopes its person approved: `person` and `p0`, each where its person ticked it, possibly neither.
Of the broker-issued tokens, only a Dispatch sign-in's may hold `p0`.
A Legion daemon's own token holds `legion-status` alone (below).
Every other broker token holds no OAuth scope except the limited tokens described below.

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
A read-only token is refused first with `403 READ_ONLY_TOKEN` (below).
The initial gate on `POST /api/v1/asks/{id}/answer` and `PUT /api/v2/asks/{id}/state` with `answered` needs only `person`.
The transaction (`recordAnswer`) reads the ask's kind before it checks `approve`.
On an approval ask, it refuses a token that lacks `approve` with `403 OAUTH_SCOPE_REQUIRED` and leaves the request open.
A person can make these calls from a browser session or with a personal token they gave `approve`.
A decision's Keep (`POST /api/v1/artifacts/{id}/blocks/{block_id}/keep`, and `PUT /api/v2/issues/{key}/decisions/{block_id}/state` with `kept`) needs `approve` because it records that the person agreed with the decision and takes it out of what waits on their review, so a personal token holding `person` alone is refused it too.

Dispatch answers a confirmed box sign-in's token `403 BROWSER_SIGN_IN_REQUIRED` on the following credential routes.

- `POST /api/v1/credential-requests/machine-lookup`: `403 BROWSER_SIGN_IN_REQUIRED`.

- `POST /api/v1/credential-requests/{id}/approve`: `403 BROWSER_SIGN_IN_REQUIRED`.

- `POST /api/v1/credential-requests/{id}/deny`: `403 BROWSER_SIGN_IN_REQUIRED`.

- `POST /api/v2/machine-login-lookups`: `403 BROWSER_SIGN_IN_REQUIRED`.

- `PUT /api/v2/credential-requests/{id}/state`: `403 BROWSER_SIGN_IN_REQUIRED` when `state` is `approved` or `denied`.

- `POST /api/v2/me/agent-tokens`: `403 BROWSER_SIGN_IN_REQUIRED`.

- `PATCH /api/v2/me/agent-tokens/{id}`: `403 BROWSER_SIGN_IN_REQUIRED`.

The v1 personal-token routes in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) report the same refusal for their `POST` and `PATCH`.
Only Dispatch's human caller can look up or decide a box sign-in's `approve` request.
This refusal also applies to a token that could look up or decide a machine login.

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
A person's browser sign-in holds `person`, `approve` and `p0`.
A personal token holds `p0` only where its maker gave it, at the mint or at a later change of its scopes, and may hold it alone.
A mint that names no scopes gives every scope its maker holds except `p0`, for a browser and for a token alike.
While the release that brings `p0` rolls, a server of the release before gives a mint that names no scopes its caller's whole set, so such a mint by a token that holds `p0` gives the new token `p0` too: no credential gets a scope its maker does not hold, and this ends when the last server of the release before stops.
A Dispatch sign-in's broker-issued token holds `p0` only where its person ticked it on the machine-login page, which starts it unticked.
No other broker-issued token, and no shared token or service-account token, holds `p0`.

A read-only token is any token that holds `read`, and it may only read.
The broker mints it from a read entry (`BROKER_EXCHANGE_READ_ACCOUNTS`): that token holds the OAuth scope `read` alone and the project scope `none`, names a service and a fixed session, and names no person and no project.
The broker also narrows any trade that asks for `read`, but a result entry's, which it refuses `invalid_scope` (a results token below is never narrowed): that token keeps the session, the person or the service, and the projects the same trade would have named, under the narrowed project scope `read-named`, `read-person` or `read-none`, and it may carry a cut (`as_of`), the past time it reads at.
`brokerTokenVerifier` builds the verifier with `ciphertoken.Options.ServesReadOnly` set, so Dispatch accepts such a token and marks its credential read-only (`model.Credential.ReadOnly`), with its cut (`model.Credential.Cut`).
A `read-person` token that names its person holds the `person` scope alone, never `approve` or `p0`, and every other read-only broker token holds no OAuth scope.
A personal token minted with `read` is read-only too (`POST /api/v1/me/agent-tokens` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
Dispatch serves a read-only token on the reads of its read class and on no other route.
Every GET route's declaration states one read class (`routeDecl.Read`, `internal/dispatch/api/read_classes.go` for what a class is): a read, which writes nothing but the record of the token's use, the caches Dispatch rebuilds from what it holds, and a search's own record ([Search](../../../../docs/site/src/content/docs/dispatch/server/search.md)), or a GET that writes.
`register` refuses to mount a table with a GET row that has no class.
Every other route of the table, and `GET /ws/live`, answers a read-only token `403 READ_ONLY_TOKEN` (`contracts.DispatchReadOnlyToken`, generated from `packages/contracts`) with no `WWW-Authenticate` challenge (`refuseLimitedToken`).
A read-only token that carries a cut reads at that cut (Reads at a past time, below).
A `/api/v1` read that answers `as_of` answers it as of its cut, and `GET /api/v1/whoami` and its `/api/v2` successor `GET /api/v2/me` name the cut.
Every other read, each `/api/v2` read but `GET /api/v2/me` among them, and `GET /ws/live` answer it `403 AS_OF_TOKEN_NOT_SERVED` (`contracts.DispatchAsOfTokenNotServed`) instead, naming the cut, rather than answer it with the present: no `/api/v2` route answers `as_of`.
Both refusals come before the route's scopes, the sign-in check, the `Idempotency-Key` and the handler, so a refused request claims no key and writes nothing but the record of the token's use: a broker token's spent DPoP proof, which the token's verification records before the refusal, or a personal token's last use.
`GET /api/v1/issues/{key}/results` is a read: a read-only token's read of it asks GitHub exactly what a writer's read made at the same moment asks, answers what that read answers on the rows stored then, and stores no pull request head, no branch commit and no event.
It keeps no answer after its request: it reads the writer's claims and settles of a commit's pull requests, the unseen holds and the default-branch cache without writing any of them, and each of its reads of the stored heads runs the writer's own statement over the stored rows with that request's own answers laid on.
What it changes in the process is what a writer's read changes there the same way: the GitHub client's installation and token caches fill (`githubapp.Client.RepositoryToken`), a lapsed unseen hold is deleted when it is read (`delivery.Branches.unseenHeld`), and a rate limit GitHub answers is recorded in `github_rate_limits` for every process (`githubapp.Client.request`).
So every read at the present time asks GitHub what a writer's read at that moment asks.
For each result commit that no stored head and no writer's claim or settle covers, it makes one pulls read (`GET /repos/{owner}/{repo}/commits/{sha}/pulls`), and for each pull request that read names whose title, body, branch and links name no issue Dispatch holds, it reads the commit messages, one to five pages of 100 (`GET /repos/{owner}/{repo}/pulls/{number}/commits`, `delivery.fetchCommitMessagesWithToken`).
It makes one compare read for each step of an `after_merge` or `default_branch` walk that no fresh stored branch row and no unseen hold answers, the check-runs read of a check CI proves at the issue's newest pull request head (one page of 100, and the next while a page comes full) on every read, and the repository's default-branch read wherever the process's cache entry is older than five minutes.
A read at a cut, by `as_of` or by a token that carries one, asks GitHub nothing: it answers the results as they stood at the cut and refuses `?at=` with `400 AS_OF_NOT_SERVED` (Reads at a past time, below).
A read at the present time that names a commit with `?at=` makes only the reads of GitHub for a check CI proves: its check runs, and, where the issue has no open pull request, the read of a merged one Dispatch holds no time of merge for (`fillMergeTimes`), which orders the merged heads.
Those reads spend the GitHub App installation's rate limit, the one the writers' reads and both reconciles spend; GitHub gives an installation at least 5,000 REST requests an hour (its `X-RateLimit-Limit`, which Dispatch does not read).
A poll every N seconds of an issue whose read makes R of those reads costs R × 3600 / N of them an hour: an issue with one uncovered result commit whose pull request's title names it (`TestAReadOnlyResultsReadAnswersAsAWriterInEveryState`, rows 2 and 3) makes two, the pulls read and the default-branch read, so a poll every 10 seconds spends 720 an hour, and a read whose issue has 300 uncovered result commits makes at least 300 pulls reads, one for each, so 17 such reads spend 5,000.
When GitHub answers a request as rate-limited, the client records the limit until `Retry-After`, else `X-RateLimit-Reset` where no request is left, else a minute, and at most an hour (`githubapp.Client.request`), and until then it sends no request on that installation's token for any caller in any process (`githubapp.Client.send`; the App's own installation lookups and token mints are not held).
While it holds, a writer's read-through finds the repository unreadable, an answer the process then keeps for five minutes, or, where the process's answer for the repository is fresh, is refused after its claim, which then holds the commit off for five minutes (`delivery.CommitPullReadStaleAfter`); a check CI proves answers `unread` (`github_unreadable`); the CI reconcile's pass ends at the limit; and each step of the delivery reconcile is refused.
No cap bounds a read-only caller's reads.
The undo is to end the poll, or to end the read-only token, by its kind:

- A personal token: `DELETE /api/v1/me/agent-tokens/{id}`, which answers `401 TOKEN_REVOKED` from the next request.

- One the broker narrowed from a person's sign-in: the sign-in's revoke (`POST /api/v1/signins/{id}/revoke`).

- One narrowed from a dev box's machine login: that login's revoke (`POST /api/v1/machine-logins/{id}/revoke`), which ends its launcher credential and with it every read token traded from the login's access token (`oauthstore.NarrowedLive`).

- A read entry's token, or one narrowed from a pod's, a GitHub workflow's or a Google machine's identity token, which no person's revoke ends: taking its entry out of the broker's settings, which the broker reads when it starts, so a restart refuses its next trade, and waiting for the token to expire.
  For a read entry's token, take its entry out of `BROKER_EXCHANGE_READ_ACCOUNTS`.
  For one narrowed from a pod's, take the pod's entry out of `BROKER_EXCHANGE_ACCOUNTS`, or out of `BROKER_EXCHANGE_READ_ACCOUNTS` for a read entry's pod.
  For one narrowed from a GitHub workflow's, take the workflow's entry out of `BROKER_EXCHANGE_WORKFLOWS`.
  For one narrowed from a Google machine's, take the machine's account out of `BROKER_VM_SERVICES`, since the broker mints a token for every account that setting lists, whether or not `BROKER_VM_EXCHANGE_ACCOUNTS` names it.
  Take that account out of `BROKER_VM_EXCHANGE_ACCOUNTS`, `BROKER_VM_PROJECTS` and `BROKER_VM_INSTANCES` too, wherever they name it: the broker does not start when one of them names an account `BROKER_VM_SERVICES` does not list.
  Where it is the last account `BROKER_VM_SERVICES` lists, take out `BROKER_SIGNIN_DEVICE_AUDIENCE` too, and `BROKER_GOOGLE_OIDC_AUDIENCE` where nothing else takes a Google identity token, or the broker does not start (`config.Load`).
  A service that no other listed account names is then no owner whose secrets the broker serves (`serviceNames` in `cmd/cipherd`).
  Taking the account out also ends, at their next call, the launcher credential of every machine of that account and of every person's sign-in on one of those boxes (`enroll.tokenLoginListed`).
  The broker's access tokens live at most `BROKER_ACCESS_TOKEN_SECONDS` (900 by default), and a narrowed token no longer than the token it was traded from.

A rate limit GitHub already answered still ends at its own time, whichever undo is taken.

Dispatch stops serving a read-only broker token at most ten seconds after the broker ends it: Dispatch reuses a live answer for `ciphertoken.AffirmativeCacheTTL`, five seconds, from the introspection that gave it, and an introspection already in flight when the token ends may take `introspectTimeout`, five seconds, to finish.

The other mounts outside the table read no broker token: `/ws/doc/{room}` answers a read-only broker token `401`, and `/auth/*`, `/api/github/rest/*`, `/healthz`, `/livez` and `/metrics` take no broker token at all.
`/healthz`, `/livez` and `/metrics` take no credential (`dispatchHandler`), so they answer a request that carries a read-only token as they answer any other caller, and none of the five makes a write for it.
The document socket's heartbeat re-checks the browser credential it was admitted with, the sign-in cookie or, under `DISPATCH_IDENTITY=iap`, the IAP assertion its upgrade carried ([Identity](../../../../docs/site/src/content/docs/dispatch/server/identity.md)), and nothing the request carries beside it (`api.signInStillResolves`), so a read-only token sent beside a cookie cannot keep that socket open once the cookie ends.
A service whose verifier does not set the switch, the Envoy listener among them, answers a read-only broker token `401`, and the NATS auth service, which reads the broker's answer through `ciphertoken.SessionCaller` with the switch off, refuses a connection that presents one as `not_a_session`.

A results token is the token the broker mints from a result entry's grant (`BROKER_EXCHANGE_RESULT_WORKFLOWS`) for one GitHub Actions run.
The run itself holds only the broker's proxy placeholder: the broker's airlock proxy puts the token, with a DPoP proof of the broker's own key, into each write the proxy block of the profile `DISPATCH_RESULTS_TOKEN` allows, so the job holds no Dispatch credential.
The token holds the OAuth scope `results` alone and the project scope `results`, and names a person, one project, the session of its workflow and the run (`ci`).
That person stays inside Dispatch: the result such a token writes names the run's session and principal as its recorder and no person, and the access log names the run's session as the caller.
`brokerTokenVerifier` builds the verifier with `ciphertoken.Options.ServesResults` set too, so Dispatch accepts such a token and marks its credential results-only with the run (`model.Credential.ResultsOnly`, `model.Credential.CI`), with no OAuth scope.
Dispatch serves it on the routes whose declaration states `ResultsScope` (`routeDecl.ResultsScope`, in each route's file under `internal/dispatch/api`), today `POST /api/v1/projects/{key}/results` alone, where a CI job writes the result of a check of the spec files at its commit.
No `/api/v2` route states it: that route awaits its `/api/v2` route (`testdata/v1-awaiting-v2-routes.txt`).
Every other route of the table, every `/api/v2` route among them, and `GET /ws/live`, answers it `403 RESULTS_ONLY_TOKEN` with no `WWW-Authenticate` challenge (`refuseLimitedToken`), before the route's scopes, the sign-in check, the `Idempotency-Key` and the handler.
A service whose verifier does not set that switch, the Envoy listener among them, answers a results token `401`.

An approve-only token is the token the secrets broker mints for a person's approve grant.
Where the broker serves the approve capability, a box session trades its sign-in for a placeholder of that grant.
The broker's proxy replaces the placeholder with the token, which is bound to the broker pod's own key.
The proxy never releases the token to the box.
It holds the OAuth scope `approve` alone and the project scope `person`, and names a person and a session and no service and no project.
`brokerTokenVerifier` builds the verifier with `ciphertoken.Options.ServesApproveOnly` set, so Dispatch accepts such a token as its person with the scopes `person` and `approve`, never `p0`, and marks its credential approve-only (`model.Credential.ApproveOnly`).
Dispatch serves it on the routes its approve list names, the routes whose declaration states `ApproveOnly` (`routeDecl.ApproveOnly`, in each route's file under `internal/dispatch/api`, which `approveList` in `approve_policy.go` reads): every route that needs `approve` less the mint and the change of a personal token (`POST /api/v1/me/agent-tokens`, `PATCH /api/v1/me/agent-tokens/{id}`), whose token would be an approve credential on the box, and with the answer of an approval request.
Each route on the list is an `/api/v1` route.
The token may call, on `/api/v2`, the route each of them has as its successor in the route table and no other, so the list is written once and the two versions cannot drift.
A successor that takes several operations by the body's `state` takes the token for the states the list's entries name: `PUT /api/v2/credential-requests/{id}/state` for `approved` and `denied` and not `dismissed`, `PUT /api/v2/asks/{id}/state` for `answered` and not `resolved`, `retracted` or `declined`, and `PUT /api/v2/issues/{key}/decisions/{block_id}/state` for `kept`.
Any other state such a route declares is `403 APPROVE_ONLY_TOKEN` once the decoder has read the body within the route's bound: after the route's scope, login, project and session checks, and before the authority gate's rules, the keyed layer and the handler (`gateApproveOnlyStates`).
A state the route does not declare is the decoder's `400 STATE_INVALID`.
The `/api/v2` document lists the `403` on the operations the token may not call whole but those of the delivery and Legion rows of the INFRA-979 tree and of the test hooks, which list no refusal codes.
The list is compiled against the route table once, as the table is built (`applyApprovePolicy`), and the table's rows carry what it admits.
A table the list does not map onto is refused when it is built, so Dispatch does not start: an entry that names a route the table does not mount or names a route twice, a successor that is missing, deleted or not mounted, a state the successor does not declare or a state for a successor that takes none, a state for a successor the decoder does not read, where no state check holds the token, and no state for a successor that takes several operations by state.
Every other route of the table, and `GET /ws/live`, answers it `403 APPROVE_ONLY_TOKEN` (`contracts.DispatchApproveOnlyToken`, generated from `packages/contracts`) with no `WWW-Authenticate` challenge (`refuseLimitedToken`), before the route's scopes and everything else it does.
The answer route serves every kind of ask, so `recordAnswer`, which both versions' answers call, refuses such a token the answer of any ask that is not an approval request with the same `403 APPROVE_ONLY_TOKEN`, once the ask's kind is read inside the answer's transaction and before anything is written (`approveOnlyAnswerRefusal`): a question's answer, its free text among it, is no approval.
The same refusal comes first for a keyed answer: a request that carries an `Idempotency-Key` has the ask's kind read alone, after the route's id is resolved and, on `/api/v2`, after the body is read within its bound and its state is checked, and before the keyed layer looks the key up, claims it or replays what it holds (`gateApproveOnlyAskAnswer`).
So the token is never handed an answer that another request of its person stored under that key, a saved answer included, and an ask it may not answer claims no key.
An id that names no ask gets the route's own `404`: `404 ASK_NOT_FOUND` on `/api/v2`, and `404 NOT_FOUND` on `/api/v1`.
A kind that Dispatch cannot read is a server error, and the request does not go through: `500 INTERNAL` when the read fails, and `503 DATABASE_UNAVAILABLE` when Dispatch has no database.
A request with no key does no keyed lookup, so it keeps the refusals the engine gave it.
On `/api/v2`, `PUT /api/v2/asks/{id}/state` holds a body that repeats the answer the person gave, which is a genuine no-op that answers `200` and writes nothing for the person's own credential, to the same `403`.
On `/api/v1`, an answer that names no `expected_answer_at` to an answered ask is never a no-op: the engine's existing-answer conflict (`409 ASK_CLOSED`) comes before the kind is read.
Both refuse the write, but not the same way.
A service whose verifier does not set the switch answers such a token `401`, and the NATS auth service refuses it as `not_a_session`.

A job's token is the token the broker mints from a job entry: `BROKER_EXCHANGE_JOB_ACCOUNTS` for a pod, `BROKER_EXCHANGE_JOB_WORKFLOWS` for a GitHub Actions workflow, and `BROKER_VM_EXCHANGE_JOB_ACCOUNTS` for a machine.
The entry names an identity, its projects and, where it fixes one, a session, and it names no person.
The token names that identity as its service (a pod's `system:serviceaccount:<namespace>:<name>`, a workflow's `<repository>/<workflow path>@<ref>`, or a Google account's address), names no person and holds no OAuth scope.
Its project scope is one of two:
`named` with the one project its entry names, or `public` with the private projects its entry lists, 0 to 16 of them, beside which it reaches every public project.
`brokerTokenActor` resolves it to the session it names, with `Service` set to that identity, no `Owner` and no scope, and carries its project scope and its list on the credential (`model.Credential.ProjectScope` and `Projects`).
A `named` job's token sets `Actor.Project`, so the project check below judges its writes as it judges a person's named token for the same project: both write another project's objects as a credential that names no project does, except an object of a private project that the token does not name, which gets the answer of a target that does not exist, and both are refused a write that belongs to the deployment with `403 PROJECT_SCOPE_DEPLOYMENT`.
A `public` job's token names no one project, so the project check holds it to none: it writes wherever Dispatch's own rules let a token that names no project write, a write that belongs to the deployment included.
The private projects of its list limit no write at this release.
It holds no OAuth scope, so every route whose `scopes` name `person` or `approve` refuses it `403 OAUTH_SCOPE_REQUIRED` at its scope gate.
With `DISPATCH_LEGION_STATUS_SCOPE` on, a job's token, `named` or `public`, holds neither `person` nor `legion-status`, so Dispatch refuses it a Legion issue's status write, the removal of its `legion` label and the move after which it is no longer a Legion issue, with `403 LEGION_STATUS_SCOPE_REQUIRED`, as it refuses every credential that holds neither (below).
The sign-in check below lets it write, and Dispatch records each write under the token's session, for its service, and under no person.
`GET /api/v1/whoami` answers it with `owner` null, `service` its identity, `session` its session, `scopes` `[]`, `project` its one project for a `named` token and null for a `public` one, and `project_scope` `named` or `public`, which tells it from a machine's token, whose `project_scope` is `person` and whose every write the sign-in check refuses.
`GET /api/v2/me` answers `person` null where whoami answers `owner` null.
The access log's `credential` names it `broker-token:service:<identity>` (below).
The Envoy listener and the NATS auth service take both shapes too, through the same verifier (`internal/ciphertoken`).

A Legion daemon's own broker token holds the OAuth scope `legion-status` and no other.
The broker grants that scope only to the token of an account entry whose fixed session is `legion-daemon:<PROJECT>` of the entry's own project, and Dispatch reads it only on a token scoped to one project.
No other credential holds it: a personal token cannot (`400 TOKEN_SCOPES_INPUT`), and no credential holds it beside `person`.
With `DISPATCH_LEGION_STATUS_SCOPE` on, a write of a Legion issue's status, the removal of its `legion` label, and a move after which it is no longer a Legion issue need `legion-status` or `person` (`/api/v1/issues/{key}` (PATCH) and `/api/v1/issues/{key}/status-change` (POST) in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
The daemon passes with its own broker token.
The shared token, a personal token without `person`, a project's other broker tokens, a job's token and a pod's Kubernetes token hold neither scope, so with the setting on Dispatch refuses them these writes, whatever session the request body names, but for one.
An architect of an issue above writes a Legion issue's status `done`, `backlog`, `icebox` or `triage` once its claim is ready: its broker token proves its session, and the daemon's own token has published that session as the architect of an issue above the Legion issue, of the Legion issue's own project, before the call and after it (`internal/dispatch/api/legion_status_scope.go`).
With `include_children` it writes `backlog`, `icebox` or `triage` only, with `unlink_children` or `include_parent` nothing, and its removal of the `legion` label and its move out from under every labelled issue stay refused.

A credential that names one project writes every project's objects that a credential naming no project may write.
The one exception is a private project that the credential does not name.
One function holds that test: `access.CredentialCovers` (`internal/dispatch/access/credential.go`).
Each caller passes it the visibility of the target's project (`projects.visibility`), which it reads in the statement or the transaction that reads that project, before the route writes anything.
A write to a private project that the credential does not name writes nothing.
The caller gets exactly the answer, in status, code and message, that it gets at the same check for a target that does not exist, so it cannot tell the two apart.
Every mutating route declares what its write belongs to (the `WriteClass` of its declaration, in its file under `internal/dispatch/api`;
a `GET` route declares nothing), in four classes:
*a project's* — the issue-key rows, the project-key rows, the artifact-id rows, the ask-id rows, the comment-id rows, and the message rows that carry an issue;
*a project the body names* — the issue create and the question of an answer run (`POST /api/v1/going/requests`), whose project the address does not name, so `createIssue` and `createGoingRequest` each make the same check once that project is settled;
*the calling session's* — an agent conversation's own artifact and messages, the two routes a session answers its own delivery on (or, for a delivery sent for a `role:` route, one sent for a role the listener's role lookup names it the live holder of, which a session that took the role from the one the delivery went to answers it by, and, for a delivery sent to a `session:` route, one sent to a session the listener names it a successor of, which a session that replaced that session answers it by), and the caller-private `me` rows;
and *the deployment's* — the project create, a project's default repository, the delivery settings and session groups, the broadcast, and the credential and machine-login decisions.
`Register` wraps every mutating route in three checks (`internal/dispatch/api/project_scope.go`), which run after the caller is resolved and before the handler, so no route is left to check any of them for itself.

The project check resolves the project the addressed object belongs to
— an issue key, a project key, an artifact id, an ask id, a comment id or a message id, each by one read
— and lets through a target of every project that `access.CredentialCovers` covers.
It fails closed, so a target that resolves to no project at all (an object belonging to none) or to nothing at all (no such row, or an id Postgres will not read as a uuid) is still `403 PROJECT_SCOPE`.
That refusal names the project the credential names, and nothing of the credential.
An object of a private project that the credential does not name gets the same `403 PROJECT_SCOPE`, with the same message.
So a scoped caller can tell an object that it may write from an id nobody holds: a write to the one reaches its handler, and a write to the other is refused.
It cannot tell an id nobody holds from an object of a private project that it does not name.
Failing closed does not close that existence oracle and does not claim to.
Nothing is read out that way: no GET route is project-scoped.
Each resolver sends the raw path value to Postgres, as the handler behind it does, so the check reads a path exactly as the handler then addresses its row by it
— Postgres's uuid parser takes a hyphen after any group of four digits, and a check that parsed ids in Go admitted those spellings unjudged.
A deployment-wide write is `403 PROJECT_SCOPE_DEPLOYMENT`, naming the credential's project and the route:
a credential that names one project may not create another or change a setting that is not any project's.
`POST /api/v1/issues` takes its project from the body rather than from its address, so its handler makes the same check the moment that project is settled
— before the ref is resolved to an issue already imported, and before anything is written.
The checks before it read no project, so a credential that names one project gets one answer for a private project that it does not name and for a project that does not exist, whatever else the body holds: at that check, `404 NOT_FOUND`, and a create with no title gets it too.
A project key that is empty or is not a project key keeps its `400`, and a credential that names no project is answered as before.
`POST /api/v1/going/requests` takes its project from the body too, and its handler makes the same check before it records the question.
A credential that names one project may ask of any project, and of every project at once.
Such a credential gets `404 PROJECT_NOT_FOUND` for a private project that it does not name and for a project that does not exist, with one body for both.
A credential that names no project is answered as before: its question of a project that does not exist is recorded.
A `blocked_by` target and a parent may each be an issue of any project.
The issue create and `PATCH /api/v1/issues/{key}` make the same check for the parent and for each `blocked_by` target, before any lock is taken (`foreignDependencyTargets`) and again under the locks (`writeBlockedBy` for a target, and `validateIssueParent` or the create's own read of its parent for the parent).
For a credential that names one project, the first check reads every key in one statement and refuses the first key that no issue holds or that is of a private project the credential does not name, in the order that the reads under the locks ask: the parent, then the targets in key order.
Such a parent is `400 PARENT_INPUT` and such a target `400 BLOCKED_BY_INPUT`, each with the message of a key that does not exist.
The check comes before a create's near-copy gate and its other checks of the body, and before a `PATCH` settles the documents of an issue it closes, so a key that does not exist and a private key get one answer whatever else the body holds.
A result and its retraction are appended to the check's issue, which a parent of another project can put in another project, and which the path does not name.
The two results routes, `POST /api/v1/issues/{key}/results` and its dry run (`POST /api/v1/issues/{key}/results/dry-run`), leave out each check of a private project that the credential does not name when they resolve the body's `check`.
So such a check alone is `400 UNKNOWN_CHECK`, the answer for a check that does not exist, and a `409 CHECK_AMBIGUOUS` names no issue of that project.
Then they make the same check for the check's issue once, before anything is written.
`POST /api/v1/results/{id}/retract` makes it in the project check, beside the check of the result's own issue, before the request's `Idempotency-Key` is read and before the body is read, and again before it takes that issue's owner lock.
For a check of a private project that the credential does not name, it answers `403 PROJECT_SCOPE` with the message of a result that does not exist, whatever the request holds.
A status change's cascade can write an issue of another project, since a parent may be one: an ancestor that `include_parent` moves, and an issue under the issue that `include_children` moves or `unlink_children` unlinks.
`POST /api/v1/issues/{key}/status-change` and its dry run make the same check for each issue a step of the call writes, under the issues' owner locks and before the first step (`planStatusChangeUnderLocks`).
The call leaves out each issue of a private project that the credential does not name, and each issue that it reaches only through such an issue (a descendant below it, or an ancestor above it): it does not move or unlink those issues, and neither its answer nor its dry run names them.
The parent status rule still judges an issue of such a project, and the `issues` of a `409 PARENT_STATUS_CONFLICT` leave it out.
An acceptance write of `PATCH /api/v1/issues/{key}` (`refuse_open_foreign_children`) is still refused while such an issue is an open child of the issue, and the `issues` and `error` of its `409 FOREIGN_CHILD_OPEN` leave that child out.

The session check holds the rows classed *the calling session's* whose path names a session
— the `agents/{session_id}` writes and `PUT /api/v1/me/agents/{session_id}/state` — to the session the caller's credential proved:
addressing another session's conversation is `403 SESSION_SCOPE`, naming the session the credential acts for, the route and the session addressed.
Only a broker-issued token proves a session;
a cookie, a personal token, a Kubernetes service-account token and the shared token prove none and are untouched, so a person still uploads into the conversation they name.

The sign-in check refuses every write by a broker-issued credential that names a service and no person, unless its project scope is `named` or `public`: the two shapes of a job's token (above), and under `named` an exchange account entry's token that names no person (below).
So it refuses an access token the broker issued to a machine nobody has signed in on, whose project scope is `person`, with `403 SIGN_IN_REQUIRED`, naming that service and `agent-secrets login`, the command that signs a person in on the machine.
The rule names the project scopes that write and refuses every other, so it fails closed: a project scope the broker answers later is refused until this rule names it.
It stands in front of every mutating route whatever its class, and outermost of the three, so such a caller is told it may make no write at all rather than which project the write it tried belongs to.
Its reads are untouched: the machine reads everything its session may read, and what it may not do is write, because nobody signed in on that machine and no job entry lists it, so nobody stands behind the write.
A broker token that names a person, a job's token and every other credential pass this check.
A broker token that names a service, no person and no project under the project scope `named` passes it too, where before this release it was refused `401 BROKER_TOKEN_NOT_A_SESSION`: the broker mints it from a `BROKER_EXCHANGE_ACCOUNTS` entry that names no person and no project (`<service account>==`), its service is that account, and each of its writes is recorded as the token's session acting for the account and for no person.
Every verifier admits that shape only when its service is a Kubernetes account (`system:serviceaccount:<namespace>:<name>`) and it holds no OAuth scope, as the broker mints it.
Such a token holds no OAuth scope, so a route that needs `person` or `approve` refuses it `403 OAUTH_SCOPE_REQUIRED`, and so does a write that needs `p0` (above).
`GET /api/v1/whoami` answers `sign_in_required` from the same decision this check makes: true for a machine nobody has signed in on whose token may write, and false for every other credential, a job's token and this account token and every read-only token among them.
A read-only token may name a service and no person too, an account entry's narrowed to reading among them, but it never reaches this check: the read-only refusal above answers it `403 READ_ONLY_TOKEN` first, because signing a person in is no remedy for it.

The project check is a no-op for a credential that carries no project
— a browser cookie, a personal agent token, a Kubernetes service-account token, the shared token, an access token the broker scoped to a person rather than to one project, and a `named` token of an account entry that names no project.
The session check is a no-op only for a credential that proves no session
— a browser cookie, a personal agent token, a Kubernetes service-account token and the shared token; every broker-issued token proves its session, and the session check holds it to that session's own rows.
That is the rule and not a transitional measure: every caller that exists today writes exactly what it wrote before.
A read-only token may carry a project, as a token narrowed from one scoped to a project does, but none of the three checks reads it, because the read-only refusal answers it first on every mutating route.
A job's `public` token carries no project either, so the project check is a no-op for it, and the session check holds it to the session it proved, as it holds every broker token.
A job's `named` token carries its one project, and the project check judges it as it judges a person's named token for that project.

GitHub App credentials come either from the `DISPATCH_APP_*` variables or from `~/.local/share/dispatch/app.json`; the variables take precedence.
Two of them carry rules beyond their row:

Each item below names a variable, then its purpose.

- `DISPATCH_APP_PEM_B64`

  GitHub App private key, as a PEM or the base64 of a PEM: a value holding `-----BEGIN` is the PEM itself, and any other is base64-decoded.
  A key that does not parse stops boot with an error naming the variable, never the key.
  With `DISPATCH_DEV_SIGNIN=1` this is the only source a key may come from (a `pem` in `app.json` is refused), it must be a throwaway, and `DISPATCH_GITHUB_API_BASE` must name a loopback host.

- `DISPATCH_GITHUB_API_BASE`

  GitHub API origin override for App calls (tests and e2e point it at a fake); empty means `https://api.github.com`.
  It must be an absolute http(s) URL with a host; a GitHub Enterprise base keeps its path (`/api/v3`).
  A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone; any other value that is no such URL is refused too, printed only as the URL rule prints a URL.
  The server and `redeliver-webhooks` both refuse it before anything connects.
  With `DISPATCH_DEV_SIGNIN=1` and an App private key loaded, it must name `127.0.0.1`, `[::1]` or `localhost`.
  That checks the host, not what listens there: every App call hands a signed App JWT to whatever owns the port, so the key must be a throwaway.

When no GitHub App credentials are configured, the server still starts, but the GitHub proxy answers `503 GITHUB_TOKEN_UNAVAILABLE`, and saving a project's architecture source answers `409 SOURCE_ACCESS` naming the missing key.

For a Google Cloud deployment, use `envoy-infra:gcp:Dispatch` from `packages/envoy/infra`.
It supplies the private Cloud SQL connection, the tailnet entry point, and the pod environment this binary needs;
see that component's README for its inputs, the IAM grant it writes and the one the consumer writes.

## Server guides

Add a guide as a page in `docs/site/src/content/docs/dispatch/server/`, not to this index.

- [Webhook redelivery](../../../../docs/site/src/content/docs/dispatch/server/webhook-redelivery.md)

- [Closing stale pull requests](../../../../docs/site/src/content/docs/dispatch/server/closing-stale-pull-requests.md)

- [Merge window](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md)

- [CI reconcile](../../../../docs/site/src/content/docs/dispatch/server/ci-reconcile.md)

- [Moving uploaded files to the bucket](../../../../docs/site/src/content/docs/dispatch/server/moving-uploaded-files.md)

- [Identity](../../../../docs/site/src/content/docs/dispatch/server/identity.md)

- [Local Postgres](../../../../docs/site/src/content/docs/dispatch/server/local-postgres.md)

- [A large test database](../../../../docs/site/src/content/docs/dispatch/server/large-test-database.md)

- [Running locally](../../../../docs/site/src/content/docs/dispatch/server/running-locally.md)

- [The live socket behind a proxy](../../../../docs/site/src/content/docs/dispatch/server/live-socket-behind-a-proxy.md)

- [Checking a deploy](../../../../docs/site/src/content/docs/dispatch/server/checking-a-deploy.md)

- [Running more than one process](../../../../docs/site/src/content/docs/dispatch/server/processes.md)

- [Background loops](../../../../docs/site/src/content/docs/dispatch/server/background-loops.md)

- [Database migrations](README/database-migrations.md)

- [Stored-order check](../../../../docs/site/src/content/docs/dispatch/server/stored-order-check.md)

- [Reference graph](../../../../docs/site/src/content/docs/dispatch/server/reference-graph.md)

- [Search](../../../../docs/site/src/content/docs/dispatch/server/search.md)

- [Answering a question](../../../../docs/site/src/content/docs/dispatch/server/answering-a-question.md)

- [Keyed writes](../../../../docs/site/src/content/docs/dispatch/server/keyed-writes.md)

- [Access log](../../../../docs/site/src/content/docs/dispatch/server/access-log.md)

- [Reads at a past time](../../../../docs/site/src/content/docs/dispatch/server/reads-at-a-past-time.md)

- [Dispatch topics](../../../../docs/site/src/content/docs/dispatch/server/topics.md)

- [Document edit operations](../../../../docs/site/src/content/docs/dispatch/server/document-edit-operations.md)

- [Element weights](../../../../docs/site/src/content/docs/dispatch/server/element-weights.md)

- [API errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md)

- [Backfills](../../../../docs/site/src/content/docs/dispatch/server/backfills.md)

- [Giving a project to another owner](../../../../docs/site/src/content/docs/dispatch/server/project-ownership.md)

## Input errors

[Input errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md#input-errors)

## Document errors

[Document errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md#document-errors)

## Comment errors

[Comment errors](../../../../docs/site/src/content/docs/dispatch/server/api-errors.md#comment-errors)

### The `merge-window` check run

[The `merge-window` check run](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md#the-merge-window-check-run)

### Profiling

[Profiling](../../../../docs/site/src/content/docs/dispatch/server/running-locally.md#profiling)

### Two builds at once

[Two builds at once](../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once)

### The Legion state intake

[The Legion state intake](../../../../docs/site/src/content/docs/dispatch/server/background-loops.md#the-legion-state-intake)

### Pre-deploy census

[Pre-deploy census](README/database-migrations.md#pre-deploy-census)

### The node and tuple store census

[The node and tuple store census](README/database-migrations.md#the-node-and-tuple-store-census)

### Backfilling the node and tuple store

[Backfilling the node and tuple store](../../../../docs/site/src/content/docs/dispatch/server/backfills.md#backfilling-the-node-and-tuple-store)

### The type migrations of the block schema

[The type migrations of the block schema](README/database-migrations.md#the-type-migrations-of-the-block-schema)

### The view over the store

[The view over the store](README/database-migrations.md#the-view-over-the-store)


## Reads at a past time

Read [Reads at a past time](../../../../docs/site/src/content/docs/dispatch/server/reads-at-a-past-time.md).
The reasons, which `asof.AbsentFields` gives for each member:

- The route roster and the Envoy listener keep no past state, so a route's status and holder and a claim holder's liveness are left out.

- The reference graph keeps no history, so the counts of nodes that reference an item, the references of a block, and the link of an ask hit whose block is in a document that changed after the cut are left out.

- The component model keeps no history, so the members of an explicit component attachment are left out.

- No event records the field: the design gates, the snoozes, a block's token, embedding and place, the id of an untyped block of a version that `document_indexed_versions` does not hold, the ids of a table's rows and cells, a document version's token where Dispatch stored none (all before 2026-11-03), and the state of a delivery attempt that no receipt or reply event dates.

- `pull_request_heads` keeps only the present state of each pull request, so an issue read at a cut leaves out its pull request.

- No event dates the orphaning of a comment's anchor that an accept or a reject of a suggestion recorded before its `409 ANCHOR_ORPHANED` appended a `comment.anchor_refreshed` of its own, or that a delete of the suggestion recorded: only an anchor refresh event dates an orphaning (`asof.CommentAnchorsOrphanedNotGivenStatement`).
  So whether the anchor's mark was gone is left out at a cut where the comment's newest event gives the anchor as not orphaned and the record shows it orphaned before the comment's next event, with no refresh that dates it.
  A delete that orphaned the anchor itself has the field left out too at each cut before it: the record does not tell it from an older `409` before the delete.

- The backfill of anchor blocks (`backfill-anchor-blocks`, `docs.Service.BackfillAnchorBlocks`) writes the block id into a comment's or an ask's anchor that names none, an anchor written before anchors named their block, with no event.
  So where the anchor of the item's newest event at the cut names no block, the record next after the cut decides: the item's first state event after the cut, or its row where no such event follows (`asof.CommentAnchorBlocksNotGivenStatement`, `asof.AskAnchorBlocksNotGivenStatement`).
  Where that record names a block, the anchor's `block_id` is left out at the cut, and so is the `anchor_block` that the read of one comment or one ask gives, which depends on it.
  Where it names none, the answer keeps the unpinned anchor from the event at the cut.
  A `block_id` that the newest event at the cut names is given as that event holds it, and no answer at a cut reads the id from the row.
  An event log's events keep the anchor that each event wrote, which is each event's own record.

- The boot fill of review hashes (`docs.FillReviewContentHashes`) writes `content_sha256`, and `content_sha256_source` as `backfill`, into a review written before reviews held the hash of the bytes they approve, with no event.
  No record gives the time of the fill, so no record gives whether the review held its hash at a cut.
  So where the source of a document's latest review is `backfill`, an answer at any cut, before the fill or after it, leaves both out of the document's approval.
  An approval whose review its insert pinned (`insert`) gives both at a cut, and one whose review holds no hash gives neither.
  `GET /api/v1/artifacts/{id}/reviews` answers no `as_of`, and an event log's review events keep their own payload, which the fill does not change.

- The restore of a decided ask's wording (`docs.Service.RestoreDecidedWordings`) writes its question, options, `multiple` and urgency with no event.
  So these four are left out at a cut where the wording of the ask's newest event at the cut is not the wording just after it by the record: the previous wording of its next edit, the wording of its next other event, or the row's (`asof.AsksWordingUnknownStatement`).
  So is each member that an answer draws from that wording: the question's tree, which an answer carries for a request that sends `Dispatch-Trees: 1` (the trees of the options go out with the options), the question of the ask that an agent's answer is on, and the snippet of an ask hit of a search, with its tree.
  An event log's ask events keep their wording, which is each event's own record.
  `GET /api/v1/asks/open` leaves out no wording: the restore writes only an ask decided before the edit that it undoes, so the record gives the wording of each ask open at the cut.

- A check's version and digest, and whether a check's words moved after a result, come from the block index, which can be written after the version is saved: a write leaves it to the block-index reconciliation for a version of more than 2,000 blocks or whose tree does not render as its markdown, and the reconciliation re-indexes a version in place.
  No record gives the time of that write, so an answer at any cut leaves out each check's `version` and `sha256` and each result's `check_words_moved`, whatever the block index holds.

- An ask's part ids and revision: no writer stores them in an ask's events, so no record gives them at a cut.
  So every answer at a cut that gives an ask, and an event log's ask events, leave them out, whether or not the ask changed after the cut.

- The person an ask waits on comes from a project default from before the first event of that default.

- A migration filled an approval request's documents with no event, for an ask whose newest event at the cut is older than 2026-11-04T16:42Z.

- The body of a post that its author deleted after the cut, and a body that its event cut at 32,000 UTF-16 units and that an edit replaced after the cut, before `post_body_history` began.

- The block that a reply names: its text, whether it is removed, and the tree of its text, which an answer carries for a request that sends `Dispatch-Trees: 1`.
  The block index keeps no record of the blocks of a comment or a message at the cut, and the block-index reconciliation rewrites them with no event (`refs.IndexOwedItemBlocks`), dated by the post's own last edit.
  So these three are left out for a reply to a comment or a message, whether or not the post changed after the cut.
  The block of a post deleted at any time reads removed with no text, and none of the three is left out.
  A reply to a part of an ask leaves the three out too, since no record gives an ask's part ids and revision at a cut (above).

- An agent's answers at a cut count an event that a person wrote in the window the request asks for, and whose `published_destinations` hold the session's topic, only where the event's `published_at` is at or before the cut.
  The outbox records when it settled an event (`published_at`), not when it published the event to each topic, so no record gives whether the session's topic had an event that the outbox settled after the cut, or has not settled.
  Where the window holds such an event, the answer leaves out both `items` and `total`, and names `/items` and `/total` (`sessionanswers.ErrPublicationAtCutUnknown`).

- A GitHub read now: what each check is compared with, whether a pass stands, the CI result, and where a result's commit stands.

- The program's current deploy, read now: whether a result of a check of production or of the graph, read after merge or on the default branch, counts (`not_counted`).

- Broadening reads the present text, so a search at a cut does not broaden.

## Tests

```sh
cd packages/envoy
export DISPATCH_TEST_DATABASE_URL='postgres://postgres:dispatch@127.0.0.1:55432/dispatch?sslmode=disable'
go test -timeout 20m ./internal/dispatch/api
go test -timeout 20m $(go list ./internal/dispatch/... ./cmd/dispatch/... | grep -v '/internal/dispatch/api$')
go vet ./...
```

`internal/dispatch/api` alone takes close to `go test`'s default ten-minute package deadline (about 600 s), so it runs first and on its own, with 20 minutes, as CI's `envoy-go` job runs it (`docs/testing.md`, "Go's package deadline").

`./scripts/dev-postgres.sh` prints the database URL to set ([Local Postgres](../../../../docs/site/src/content/docs/dispatch/server/local-postgres.md)).
Its server preloads `pg_stat_statements` (`-c shared_preload_libraries=pg_stat_statements`), which the priorities read's bound test, `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan`, reads each statement's database time from; that test stops where the server does not preload the module.
When `dispatch-pg` already exists on the pinned image, the script reads `shared_preload_libraries` from its server; where `pg_stat_statements` is missing (a container created before the script passed that argument), the script refuses it and prints the move-aside commands that dump its databases and restore them into a new container with the module preloaded.
One test: `go test -run TestName ./internal/dispatch/api`, which needs no deadline of its own.

Three suites build only under a tag, and the commands above run none of them.
A claim about two processes, or two builds, on one database needs evidence from them.
Each needs `DISPATCH_TEST_DATABASE_URL`.

```sh
go test -tags memory -count=1 -timeout 60m ./cmd/dispatch        # resident memory of real servers
go test -tags multiprocess -count=1 -timeout 30m ./cmd/dispatch  # two servers, one database
bash scripts/build-dispatch-build.sh --previous-release --out "$TMPDIR/dispatch-previous"
bash scripts/build-dispatch-build.sh --commit edb69e0d7588ec037847182e74a04a343a0664c9 --out "$TMPDIR/dispatch-first-rollout"
DISPATCH_PREVIOUS_BUILD="$TMPDIR/dispatch-previous" DISPATCH_FIRST_ROLLOUT_BUILD="$TMPDIR/dispatch-first-rollout" \
  go test -tags twobuild -count=1 -timeout 30m ./cmd/dispatch   # this build beside earlier ones
```

[Two builds at once](../../../../docs/site/src/content/docs/dispatch/server/processes.md#two-builds-at-once) says what the two-build test runs and why it needs the first-rollout build.
