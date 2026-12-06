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
nothing was asked of the broker) and `503 BROKER_UNAVAILABLE` (the broker gave no answer on the token, so the token was never judged
— a 503 for the reason `OIDC_ISSUER_UNAVAILABLE` is one;
where the broker answered `503` with `Retry-After`, as it does while it cannot read the key set of the issuer of Dispatch's own account token, the answer carries that wait, rounded up to whole seconds, and otherwise none).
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
Every GET route's declaration states one read class (`routeDecl.Read`, `internal/dispatch/api/read_classes.go` for what a class is): a read, which writes nothing but the record of the token's use, the caches Dispatch rebuilds from what it holds, and a search's own record (Search, below), or a GET that writes.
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
The document socket's heartbeat re-checks the browser credential it was admitted with, the sign-in cookie or, under `DISPATCH_IDENTITY=iap`, the IAP assertion its upgrade carried (Identity, above), and nothing the request carries beside it (`api.signInStillResolves`), so a read-only token sent beside a cookie cannot keep that socket open once the cookie ends.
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

## Webhook redelivery

GitHub does not redeliver a webhook delivery that failed.
When NATS is configured and the App's private key (`DISPATCH_APP_PEM_B64`) is present, Dispatch redelivers them itself, following GitHub's documented approach.
At start and every two minutes after (Background loops, below:
each sweep at most two minutes, and more than 0.9 of that, after the last) it lists the App webhook's attempts (`GET /app/hook/deliveries`) and judges each delivery by its GUID, as GitHub's own redelivery script does:
a GUID with an `OK` attempt is delivered, whatever its failures, and it asks GitHub to redeliver each other GUID with an attempt whose status is not `OK` (`POST /app/hook/deliveries/{id}/attempts`).
Both endpoints accept only an App JWT, which is why Dispatch runs this.
The webhook the App delivers to is the Envoy listener's `/webhook/github`.
A redelivery carries the original `X-GitHub-Delivery`, and the listener publishes GitHub envelopes under a JetStream MsgId of it.
So redelivering a delivery that did reach the stream adds nothing to the stream.
`DISPATCH_TEST_REDELIVERY_INTERVAL` replaces the sweep's two minutes for an end-to-end test, and a deployment never sets it.

- Every failed delivery is asked for again, whatever status code its failed attempts carry:
  a 5xx, an attempt GitHub could not complete, and a 4xx alike (the listener's 401 for a signature it cannot check, 400 for a body it cannot use, 422 for a publish NATS refused), since what the listener cannot take now it may take later.
  The first request goes on the next sweep.
  While no attempt is `OK`, the next request waits a backoff of 2, 4, 8, 16 and 32 minutes after the one before, then 60 minutes each time: one, two, four, eight and sixteen two-minute intervals, then thirty.
  It is due nine tenths of that backoff after the sweep that made the request before it (`duty.LeasePeriod`), since a sweep comes more than nine tenths of two minutes after the one before: so the sweep that many intervals on makes it at the latest, and the first retry is the next sweep's.
  A redelivery request GitHub refuses (for example 422) delivers nothing and is asked again on the same schedule, as is an accepted request whose redelivery never appears in GitHub's log.

- The sweep stops asking 72 hours after the first failed attempt it saw for the delivery, since GitHub keeps a delivery 72 hours, or when GitHub answers the redelivery request 404 (it no longer has the delivery).
  It logs `level=ERROR msg="webhook delivery expired undelivered"` once per delivery, with `requests`, `first_delivered_at` and `reason` (`GitHub keeps a delivery 72 hours` or `GitHub no longer has the delivery`).

- A rate-limited answer (403 or 429, as GitHub's REST rate-limit documentation describes one) stops the sweep and counts nothing against the delivery.
  No sweep sends GitHub anything until the time GitHub gave (`Retry-After`, or `x-ratelimit-reset` when no requests remain), and at least one minute, doubling while limits follow one another, up to 64 minutes.
  Both live in `github_rate_limits` (migration `0160`), judged by the database's clock:
  GitHub's own wait under the App's scope, `app`, which every process's App calls obey (Running more than one process, below), and the doubling under the sweep's own, `redelivery`, so a limit met on redelivery requests never holds token mints and installation lookups past GitHub's wait.
  A wait longer than an hour is read as an hour, never as no wait, and a negative `Retry-After` as none (`internal/serverwait`):
  an hour is GitHub's own longest wait, since it counts its primary rate limits per hour, and a longer one would hold every App call of every process for as long, while one cut to an hour costs at most one more request that GitHub answers with a fresh wait.
  Each sweep reads both again right before every request it sends, so one limit stops every sweeper at its next request;
  a request already sent when another sweeper records a limit is not recalled.
  A sweep that finishes clear of a passed backoff deletes it, unless another sweep struck it meanwhile.
  It logs `level=WARN msg="webhook redelivery rate-limited by GitHub"`.
  Redelivery requests go a second apart, as GitHub asks of a large number of POSTs.

- A delivery GitHub has recorded an `OK` attempt for is never asked for again, even when a request for it was recorded as refused (an accepted request whose answer was lost).
  When the sweep had made at least one request for it, it logs `level=INFO msg="webhook delivery recovered"` once, with `requests`, the number of requests the delivery took.

- A process killed between claiming a delivery and recording GitHub's answer (a SIGKILL, an OOM kill, a lost node) leaves a claim that stands for one minute, three GitHub request timeouts.
  Until then a sweep that reads the delivery counts it `claimed_elsewhere` (`claimed-elsewhere` in the command's table, `--dry-run` included):
  the running sweep while the listing still carries its failed attempt, since the index holds an open delivery back until its claim can be void, and the operator command whether the delivery is listed or not.
  After the claim ends the delivery is asked for again (`--dry-run` reports `would-redeliver`), even once its failed attempt is older than the sweep's look-back.
  If GitHub had already taken the dead process's request, its log shows the redelivery by then:
  an `OK` attempt closes the delivery with no second request, and a failed one is redelivered like any other.
  A claim whose answer could not be written logs `level=ERROR msg="webhook redelivery
  outcome not recorded; the delivery is decided again once its claim expires"` with `claim_expires_at`.

- Every sweep logs an INFO `msg="webhook redelivery sweep"` line:
  `failed_attempts` (the failed attempts listed), `deliveries` (the deliveries the sweep decided:
  the GUIDs of the listed failed attempts, less any it left out (below), plus the open deliveries the listing no longer returns that the index says are due, one whose claim was never answered included), `index_entries` (the entries the index read returned, none in the operator command, which reads no index), and one count per outcome, which add up to `deliveries`.
  `closed` is a delivery an earlier sweep settled (GitHub recorded it `OK`, or it expired):
  its failed attempt stays listed until it is older than the sweep's look-back, so after a burst of failures is redelivered, the sweeps of the next hour and six minutes count the burst as `closed`.
  `waiting` is a delivery whose next request is not due yet:
  in the running sweep one the listing returned, one whose index entry is keyed to the sweep's own minute with its request later in that minute, since the index is keyed by the minute and brings back only the deliveries due by it, or one whose entry the sweep adopts because a build without the sweep's index rewrote its record, which the sweep indexes again before it waits, whatever minute that entry is keyed to;
  and in the operator command every open delivery it reads that is not due and not claimed, listed or not.
  `claimed_elsewhere` is a delivery another sweep is asking GitHub for.
  A delivery the sweep's cap of 300 requests left over is not counted; the next sweep takes it.

- A delivery whose GUID the sweep's bucket cannot key is left out of the sweep:
  a GUID outside the characters a NATS key may hold (letters, digits, `-`, `/`, `_`, `=` and `.`), one holding a space or an empty token, or one so long that its index entry's key passes the bucket's bound for a write (`bus.KeyValue.RefusesWrite`).
  No sweep could read or write such a delivery's record or index entry, so it would otherwise fail every sweep, or leave every sweep incomplete with its cursor held, for as long as GitHub lists it.
  Each sweep that lists it logs `level=WARN msg="webhook redelivery left out a delivery whose GUID the bucket cannot key"` with `guid` and `error` (the bucket's refusal), decides the rest, and stays complete.

- A delivery's GUID, event and action are GitHub's text, so every line and error of the sweep shows them, and an index entry's `key`, to a bound (`githubapp.ShownBody`):
  whole up to 512 characters, and past that the first 512 and `… (<n> bytes)`, where `<n>` is the size of the text.
  The GitHub App client (`githubapp`) shows a refusal's body in its errors as `githubapp.ShownBody` shows it, and `<n>` is the size of the body.
  A value of an answer that the client cannot decode, in a time parse error or a JSON type error, is cut alone, and `<n>` is the size of the value.
  That error still names the time layout, or the field and its Go type.
  For a valid time with text after it, the time parse error's reason quotes that text (`extra text`).
  The client cuts that reason alone too, and `<n>` is the size of the reason.
  An error for a request that GitHub did not answer, or whose answer could not be read or passed the size limit, names the request's URL as `githubapp.ShownBody` shows it, and `<n>` is the size of the URL.
  A transport error also cuts its cause, so it still names the cause after a long URL, for example `context deadline exceeded`.
  A line the cause quotes is cut with the cause's text, and `<n>` is the size of the cause's text.
  `githubapp.ShownErr` cuts whole any other error that quotes GitHub's text, such as an error of the bucket that quotes a key, and `<n>` is the size of the error's text.
  No error that `githubapp.ShownErr` answers is longer than 4,414 bytes: two texts as `githubapp.ShownBody` shows them, each at most 2,079 bytes, and 256 bytes for the error's own words.
  A time parse error, a JSON type error or a transport error whose text is still longer after the cuts above is cut whole, and `<n>` is the size of that text.
  A time value past ASCII can make such a text, since package time writes each of its bytes past ASCII as `\xNN`.
  The sweep's errors and lines therefore carry that text the same way.
  A next page link longer than 2048 bytes is refused rather than followed, and shown as `githubapp.ShownBody` shows it.
  The refusal of a shorter link that cannot be parsed, or that leaves GitHub's API origin, shows the link the same way, and so does an error that names a next page GitHub answered with a status other than 200.

- The running sweep lists the last hour and six minutes (`redeliver.Lookback`, the longest backoff plus three sweep intervals), long enough that a delivery coming due still sees GitHub's answer to its last request in the listing.
  To that it adds the open deliveries the listing no longer returns that its index says are due, one still owed a request and one whose claim has run out alike.
  It reads the index from two minutes before its last sweep's start up to now, and over the last three days when it has no cursor yet.
  The operator command reads every record in the bucket instead, so it decides every delivery whose record is still open, neither delivered nor expired, even when its attempts are older than its window.
  After a gap in sweeping (Dispatch down), the running sweep resumes its listing from its cursor, back to GitHub's three days.
  The first sweep ever made, with no cursor, looks back 72 hours.

The cursor, one record per delivery acted on, one index entry per open delivery, keyed `pending.<YYYYMMDD>.<HH>.<MM>.<GUID>` by the minute that delivery next needs a sweep, and the marker that says when a back-fill last gave every open record an entry live in the JetStream KV bucket `envoy_webhook_redelivery`.
Its 72-hour TTL matches GitHub's horizon, and an index entry a sweeper died before deleting expires with the records.
A sweep that meets open records an older build wrote without entries gives each one an entry and then writes the marker, which holds the moment that sweep started, at or before the scan it read the records with.
Once that moment is further behind than the sweep's look-back, the next sweep reads every record again, so the whole-bucket read costs one sweep an hour at most for as long as those back-fills land:
a back-fill that leaves a record unindexed writes no marker, so the sweep after it reads every record again;
a sweep that reads a cursor an older build wrote — one carrying no mark of this build's — back-fills at once rather than waiting out that hour.
The server opens the bucket on the first sweep that finds NATS connected, not at boot, so a NATS that is down at boot skips the sweeps until it answers, each logged as failed.
A compare-and-swap claim, written before the request and replaced by GitHub's answer after it, keeps two Dispatch processes from requesting the same attempt twice, and the operator command honours the same rate limits.

The operator command runs the same sweep over a chosen window.
It does not move the running sweep's cursor.
`--dry-run` lists every failed delivery and what the sweep would do with it, and requests and writes nothing of its own;
a rate limit GitHub answers its listing with is recorded for every process, as any process's is:

```bash
envoy-dispatch redeliver-webhooks --since 72h --dry-run   # list what would be redelivered
envoy-dispatch redeliver-webhooks --since 72h             # redeliver under the sweep's rules
```

Its table shows each delivery's GUID, event and action as `githubapp.ShownBody` shows them, as the sweep's lines do.

It reads the same App credentials and NATS configuration as the server, and opens the database `DATABASE_URL` names for the rate limits every process shares;
it migrates nothing, so it runs against a database the server of its release has already migrated.
It owns nothing on the bus: unlike the server it neither creates nor updates `ENVOY_NOTIFICATIONS`, and it refuses a NATS server that is not the machine it runs on, naming the URL by its position in `NATS_URLS`.
It opens the redelivery bucket as the server does, at `ENVOY_NATS_REPLICAS` copies (creating it, or raising one it finds with fewer), so run it with the server's value;
a value other than a whole number from 1 to 5 stops it before it connects.
It runs no keeper: the server's keeper raises the bucket back to the server's value every 30 seconds, and a refused raise names the bucket, `raise KV_envoy_webhook_redelivery: ENVOY_NATS_REPLICAS=3: context deadline exceeded` under a grant without its stream update.
Run inside the Dispatch container it reaches that deployment's NATS with `ENVOY_ALLOW_REMOTE_NATS=1 envoy-dispatch redeliver-webhooks …`.
It connects as the nkey user `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`) names and runs no `!` command, so it never reads `envoy.natsSeed`:
a run against a NATS that requires a user needs `NATS_NKEY_SEED_FILE`.

## Closing stale pull requests

Set `DISPATCH_CLOSE_PULL_REQUESTS=on` to let the delivery reconcile close stale pull requests after refreshing their heads, whether or not delivery settings are saved.
Unset leaves the close step off, and any other set value, including an empty one, refuses startup.
Leave it unset on test, development and load-run servers that use real GitHub App credentials with their own database.
Dispatch logs whether the step is enabled at startup.

The step considers open pull requests that Dispatch attributes to an issue and whose head branch is in the same repository as the base.
It does not write to locked conversations or archived repositories.
It closes a pull request of a `done` issue, or an issue in `backlog` for at least an hour, unless the issue has an unfinished Legion phase.
If no event records the move to `backlog`, the hour starts at the issue's last update (`issues.updated_at`).
The status of a parent issue does not make a pull request eligible.
For other statuses, the issue must advance a live priority, its own or inherited, and the pull request's GitHub update time must be more than seven days old.
An active Legion phase or an admission entry of the issue or its nearest ancestor labelled `legion` keeps the pull request open, as does a live or unresponsive session's claim on the issue.
Without an Envoy client the step skips idle priority closes; if the listener cannot answer a session lookup, it skips the remaining idle priority closes in that pass.

The step tries unfinished attempts with no refusal, then new `done` and `backlog` entries before new idle priority entries, newest entry first within each group.
Refused writes and locked or archived pull requests use the remaining reads, oldest refusal first.
An unlock or unarchive lets the attempt proceed again.
The step drops a new fork entry so it is not read again for that entry.
Each pass reads at most 20 pull requests afresh and records at most five closes.
Before writing to GitHub it reads the pull request and issue again to confirm that the pull request is still open, attributed to the same issue and eligible for the same entry.
It records the attempt in `pull_request_closes` before writing.
It posts one comment before the close, naming the Dispatch issue, the rule and how to keep the pull request.
A retry first reads the pull request and recovers a missing comment ID from the App's marker, starting one minute before the attempt to allow for differences between clocks.
Before checking whether it can write again, the step repairs an unrecorded close on the original issue, even if attribution or eligibility has changed.
For a closed pull request with a recorded comment, GitHub's issue events decide if Dispatch closed it.
The newest close event must name the App's bot and be at or after the comment.
Dispatch drops attempts for merged pull requests and closed pull requests without that evidence.
If Dispatch sent a close and the pull request is open, it checks the same events for a close by the App.
If the App closed it and someone reopened it, Dispatch records the close without sending another close request.
A GitHub 4xx other than a rate limit clears the sent marker.
A 5xx keeps the marker, which Dispatch clears if the pull request is open and the events show no close by the App.
Dispatch records the close and the issue's `issue.pull_request_closed` event in one transaction.
The event uses the issue status that Dispatch checked before the close request, even if the issue changes status before repair.
If an open pull request is no longer eligible, the step drops an attempt with a posted comment and deletes one without a comment.
A reopen after a `done` or `backlog` close stays open until the issue enters one of those statuses again.
Reopening an idle pull request counts as a GitHub update and starts the seven-day wait over.

`githubapp` mints Dispatch's ordinary installation token with only the reads the installation grants from `readPermissions`: Actions, checks, contents, issues, metadata, pull requests and statuses.
The close step uses that token for its ordinary reads and mints a separate token for the comment and close, after checking the installation's grant.
The close token covers one repository and grants `pull_requests: write` alone, apart from GitHub's implicit `metadata: read`.
It stays out of the read-token cache and is reused only for that repository within the pass.
A missing write grant is logged once per affected installation per pass and skips the writes without failing the pass.
Once the step knows that an installation lacks the grant, it skips fresh reads for that installation except for stored closed heads and attempts with a sent close.
If a sent close did not apply, the attempt costs one fresh read and one issue-events lookup.
The step clears the sent marker and skips later reads once it knows the grant is missing.
If GitHub cannot return a pull request and confirms the App is not installed on its repository, the step skips that repository for the rest of the pass.
A GitHub rate limit stops the close step; other GitHub refusals are logged for the affected pull request.

## Merge window

`DISPATCH_MERGE_WINDOW_REPOS` is a comma-separated list of `owner/name` repositories whose merge window facts Dispatch records and reads again, and whose pull requests the window judges.
An empty list turns the window off.
The worker refuses repository names that start with `.` or `-`.
Dispatch refuses to start if the list has an invalid entry or `DISPATCH_NATS_DISABLED=1` is set with a nonempty list.
`DISPATCH_MERGE_WINDOW_WORKER_URL` is the conflict worker's address (`cmd/merge-window`, `packages/envoy/README.md`, "Merge window conflict worker"), required beside a repository: an absolute http(s) URL with no credential, which the deployment's Dispatch component renders where it runs the worker (`mergeWindowImage`).
No project setting adds a repository.

Roll the listener before Dispatch.
The listener's pull request payload carries `draft`, `stack_read` and the pull request's stack (`stack_number`, `stack_base_ref`, `stack_position`, `stack_size`), and it publishes each merge group GitHub asks checks of or destroys on `notifications.github.<owner>.<repo>.merge_group`.
A payload of an older listener carries no `draft` and no `stack_read`: Dispatch then keeps the pull request's state unread and its stack as it was until the reconcile reads them.
With the window off, or for a repository outside it, the delivery intake does not decode a review, a checks settlement or a merge group (`intakeKey`), so none of them holds one of its in-flight slots.

Three prerequisites come before a repository is named in `DISPATCH_MERGE_WINDOW_REPOS`:

- GitHub sends `merge_group` only to an App that holds Merge queues read and subscribes to the event.
  Until the deployed App has that grant and subscription, merge groups come only from the reconcile's queue read.

- The measurement below used a person's `gh` token.
  Whether the App's installation token can read `mergeQueue`, `stack` and the writers' reviews is not yet measured: measure a complete pass with the App's token first, since a read the token refuses fails every pass at that read.

- Grant the App Checks write for that repository, so the evaluator can post the `merge-window` check run.

Five tables hold the facts, beside `pull_request_heads`, which stays the record of a pull request's current head and branches.
`pull_request_reviews` holds each reviewer's latest opinion, by submission time then review ID, and whether a writers-only read of GitHub returned it (`write_access`).
`pull_request_window_facts` holds draft, fork, stack, queue and closed-head observations.
`pull_request_window_checks` holds checks by pull request and head, including a settlement received before its push.
`merge_window_repositories` holds the default branch, its head, its required check names, and the time of the last complete read.
`merge_window_merge_groups` holds each merge group until it is destroyed and the webhook replay period has passed.
Statements that change rows notify the evaluator on `dispatch_merge_window`.
An older pull request event does not replace head, draft, fork or stack observations.
A queue move, and a push to a pull request queued or waiting for a queue read, requests a new queue read without asserting membership; a queue read writes only the rows whose queue place it changes.
An approval counts only once a writers-only read of GitHub returns it (`latestOpinionatedReviews(writersOnly: true)`), since GitHub counts no approval from an account that cannot write to the repository, and a public repository takes an approving review from any account.
A review event proves no write access: its approval is kept without write access, counts for nothing, and wakes a refresh, which reads the pull request's reviews writers-only.
A writer's approval therefore counts a refresh after its event: about two seconds, and up to four minutes while a complete pass holds the lease.
A writers-only read that fails marks the reviews it asked for unread, so the approval it was to confirm reads as unknown, not absent, until the next complete pass reads that pull request again, approved or not; a refresh that stops marks each approval it did not read the same way, and a read an event fenced off asks for another refresh while the approval is still unconfirmed.
The last observed membership stays unread until a queue read answers it at the current head.
The listener's CI record and settlements share one ordering rule: the newest run of each check, the generation for equal attempts, and the creation time for statuses.
A sparse record preserves failed checks it omits.
A push moves the recorded base only from the commit it extends.
A stack's chain of base branches steps onto no fork's pull request, since a fork's head branch can share a layer's name.

The merge window reconcile reads each repository at start and every five minutes, with a four-minute pass deadline.
It reads the merge queue, the default branch's rules, a search of the approved open pull requests, and directly each open pull request absent from the search that Dispatch holds as approved, as queued or with its reviews unread.
For an unchanged, complete short page of branch rules, Dispatch reuses the decoded rules only after an authenticated `304 Not Modified` for the same repository, branch and installation.
It reads paginated rules in full.
A failed read does not refresh the stored rule facts.
A pass due while the lease is held elsewhere, by a sibling's refresh say, stays owed: it is tried again about two seconds later, with no refresh of this process in between, until it runs or another process's pass serves those five minutes.
A refresh notification (`delivery.MergeWindowRefreshChannel`) wakes one refresh (`WindowReconcile.Refresh`), at least two seconds after the last read began, under the same lease, deadline and pacing as a complete pass.
For each repository in turn, the refresh reads directly each open pull request with an approval no writers-only read has returned, then that repository's merge queue if a queue move is due, then at most 20 of the pull requests an issue link owes the window a read of and whose read is due, the longest owed first; where it took 20 and more were due when it began, it asks for another refresh, which the loop holds two seconds.
A due query that fails (the selection of a repository's queue move and approvals) marks that repository's unconfirmed approvals unread and the refresh goes on; a rate limit or the refresh's deadline ends it and marks unread each approval it did not read, and any other failure leaves its other reads to run.
The complete passes and the refreshes run on one goroutine and one connection of the lease pool (`merge window reconcile`, `WindowReconcile.Run`), so the two never run at once.
A pull request whose reviews are unread is not read again by a refresh: the next complete pass reads it, so one whose reviews run past ten pages, or whose read failed, costs one read a pass, not one a wake.
A queue read answers every queue move recorded before it began, and a move recorded during it leaves another read due; a failed queue read is not repeated before the next complete pass, or before GitHub's own wait after a rate limit.
The search index can trail an approval, so only a direct read changes such a row, and one that finds the pull request closed removes its reviews, so it is read once.
An open pull request gets a head row if none exists.
If the stored head, head branch or base differs from the current read, the window refreshes the row through `Attributor.RefreshPullRequestHead`.
An agreeing row needs no GitHub read for attribution.
If an issue link already owes a read, that read repairs the row instead.
An incomplete attribution read leaves the rank unread and records the retry with the head row.
The complete pass takes old retries before repairs can add new ones, so it does not retry a failed repair in the same pass.
If GitHub answers that a lower layer is closed or merged, the window omits it from the stack even when the attribution read cannot repair its open row.
This observation does not record a merge or change issue attribution.
An authoritative open read or a newer event that says the pull request is open clears it.
An issue write that adds or removes a link to a pull request leaves its head row unread after its commit (`Attributor.LeaveLinkedHeadsUnread`), for the delivery reconcile.
For a repository the window serves, `Attributor.QueueLinkedReads` records a new pending generation in the issue write's transaction and wakes the refresh and evaluator at commit.
It records the change even if the first pull request head is not yet visible.
A pending read without a head uses no GitHub requests or places in the refresh batch.
A head repair that makes the pull request readable wakes its pending refresh.
That statement reads the head rows without a lock and locks only its own rows, last in the write's batch, so the issue write takes no head row and no owner for it, and a head write that holds the pull request's row does not hold the issue write.
A process that dies after the commit leaves the read owed, and the window's complete pass, at its start and every five minutes under its lease, reads it with no notification.
A repository the window does not run for, one it read before included, and a process whose window is off owe no such read and wake nothing; the delivery reconcile reads those rows.
The process and its API each hold that one list (`Attributor.WithMergeWindow`, `api.DepsInput.MergeWindowRepos`).
A complete pass or refresh reads at most 20 owed attributions per repository, oldest first.
The window owes a read after an issue link changes or a head repair cannot finish attribution.
Other unread heads remain the delivery reconcile's responsibility.
The head row stores none of the other facts the attribution reads (the body, the commit messages, the head repository), so that one read of the pull request applies the link, at the refresh the link wakes rather than at the delivery reconcile's next pass; until it does, the row keeps the issue of its last read for the results and the delivery timeline.
While the read is owed, the window says `Not judged: the Dispatch issue of #<n>` where it needs that issue's rank.
The window posts no new success from that rank, and a queued pull request keeps its queued verdict.
Stamping a head row as checked does not settle an owed read.
A read deletes the owed row only where it still holds the generation the read selected, and wakes the evaluator in the same statement, also where the issue did not change: each link change writes a newer generation, so a change made during the read keeps its own read owed.
A read GitHub refuses puts the owed row a minute ahead with its generation (`windowLinkRetryAfter`), so no refresh asks for it again before then and the complete pass asks for it once; a new link change brings it back to now; a rate limit or the deadline leaves it as it is.
A response that supplies no attribution or omits a required input, such as unread commit messages, leaves the read owed.
Only a read that completes attribution settles it.
If a refused head lookup stamps an open head without an issue, the same write marks its attribution pending for the window.
The delivery reconcile keeps its stamp.
A targeted refresh waits until the retry is due.
A merged pull request's pending entry ends without reading GitHub.
A complete pass parks an entry for a closed but unmerged or not-yet-seen pull request without spending a request or a batch place, and the next head write that stores it as open or merged makes the entry due again.
The head write and the pass take the same transaction advisory lock for the pull request before they change its pending read.
If the head write commits first, the pass sees the open or merged head and does not park the entry.
A refresh whose attribution a later link change overtook before its write leaves the head row unread again and owes the window one more read (`leaveUnreadIfOvertaken`).
GraphQL's `stack` field supplies stack membership.
A refused stack field marks the stack unread.
A reconcile write does not replace head or review facts an event wrote after the read began.
The listener's CI record supplies the failed checks of approved heads without a GitHub check rollup.
An absent, expired or failed CI read does not establish readiness.

A queue read failure keeps the last known membership unread and leaves the request pending.
A partial queue response establishes only the entries it identifies.
Another read repairs the unread entries.
Other failed reads leave the time of the last complete pass unchanged.
A review GitHub answers with no author, commit or time is no opinion and is left out: GitHub names no author for an account deleted since it reviewed.
A pull request's opinionated reviews are read at most ten pages deep; one with more has its reviews marked unread.
One repository's failed read does not stop the next one's; a rate limit, on a GraphQL or a REST read, ends the pass.

Each window query is followed by a wait of twice its duration (`githubapp.GraphQLWait`), so the reconcile takes 20 seconds of GraphQL time a minute (`delivery.WindowGraphQLTimePerMinute`); the CI reconcile sends no query, and 40 are left for delivery's search and other reads, inside GitHub's 60 seconds a minute for the App ([GitHub's GraphQL limits](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api)).
A query without a mutation costs one point of GitHub's secondary limit of 2,000 a minute, and a pass's queries cost one primary point each, of an installation's 5,000 an hour (more as the organization grows, up to 12,500, or 10,000 on Enterprise Cloud).
Each pass logs its queries, points, GitHub time, waits, unread facts, and wall time (`dispatch: merge window reconcile pass`).
It counts head lookups that returned or stamped a row separately: missing heads (`heads_written`), mismatched heads or branches (`heads_repaired`), and completed owed attribution reads (`heads_read`).
The `requests` field in each pass and refresh log counts HTTP attempts by method and endpoint template, configured repository, App installation ID, and HTTP status.
It includes retries, attribution reads, installation lookups, and token mints.
An empty installation ID means the client did not know it, and status `0` means the attempt received no HTTP response.
A complete pass measured on 2026-11-29 with `TestWindowReconcileLive` (`DISPATCH_WINDOW_LIVE=1`), which runs the production pass and its waits through `gh` and a user token, so each time includes `gh`'s start:

| Repository | Approved open pull requests | Queries | Points | GitHub time | Waits | Complete pass |
| --- | --- | --- | --- | --- | --- | --- |
| cybermonklabs/legion | 170 | 10 | 10 | 13.9 s | 27.8 s | 42.9 s |
| The deployment repository | 99 | 6 | 6 | 9.2 s | 18.4 s | 28.8 s |

A pass of both takes about 72 seconds, inside the 4 minutes a complete pass must stay within; `TestAHeavyCompletePassStaysWithinItsBound` holds a pass of 55 queries, at 11.1 seconds per 9 queries, to 204 seconds.

### The `merge-window` check run

The window's evaluator (lease `merge-window`, `mergewindow.Run`) posts a check run named `merge-window`, through the App, to the head of each open pull request of those repositories that is approved at any commit or queued, and to each open merge group's commit.
It runs once at start, after each write of the window's facts (`dispatch_merge_window`, which an issue link's mark that owes the window a read, and the end of that read, also notify) and each event commit (`dispatch_events`, which carries a change of a priority, a board rank or an issue link), two seconds apart at least, and every five minutes, when a repository whose last complete read began over 15 minutes ago turns unread.
A pass reads each repository's snapshot (`delivery.LoadWindowSnapshot`), asks the worker whether each approval that is not at its head carries to it by forward merges of the base alone, asks the conflict questions its verdicts need (64 to a request, four requests at once), judges each head (`mergewindow.Evaluate`), and posts changed verdicts.
Worker reads share a five-minute deadline.
Answered questions are reused while their commits remain relevant; transient failures retry with a delay of five seconds to one minute, and deterministic stale stacks wait for changed inputs.
Approval carry uses the worker's commit-parentage rule.
It permits ordinary merge conflict resolution; it does not prove that a merge commit's tree contains no other edits or that the approved diff is unchanged.
The completed input is shared in Postgres under the evaluator's lease.
A changed pass invalidates it before posting, and only a complete pass restores it, so a partial pass or another replica cannot skip a stale verdict.
It is the input of one build: the commit the image build stamps (`buildversion.ConnectionBuild`), the version of the verdict rules and the conflict method's version, so a new release judges each repository once again, and writes only the verdicts that change.
While replicas of two releases share the lease, a pass of one release after a pass of the other judges again.
A conflict answer of another method than this build's (`conflicts.MethodVersion`) is no answer, and before a repository's first complete read, which gives the base, the worker is asked nothing.

A pull request waits while its merge would add a conflict to a ready pull request of higher delivery rank: its issue's resolved priority, then its board rank within one project; two issues of one priority in two projects rank equal, and a pull request with no issue ranks lowest.
A pull request that is not in the merge queue also waits while its merge would add a conflict to an entry that a queue read found in the queue at its head and that lands on the default branch, whatever that entry's rank, until that entry leaves the queue, and the check names that entry as the holder: the queue lands the entry first, so the pull request could not merge before it, and GitHub would only take it out of the queue later for the conflict.
The window asks the worker that question, at any rank, of each queue entry and of each pull request whose queue place it has not read, where that pull request may land on the default branch: its trunk is the default branch or was not read.
The queue read records the head it found each entry at, and where that head differs from the pull request's head and is not the head of the asking pull request or of the layer asked about, the window asks about both heads.
A conflict with either, or a question with no answer, about such a pull request whose queue place was not read gives no new success.
An entry with no head commit that may land on the default branch gives no new success to any pull request outside its stack.
A head that several pull requests share is judged at its highest-ranked ready pull request.
If ready pull requests tie at the top, the head is held only when every tied pull request is held.
If a pull request at that head is already in the queue, the check stays successful until it leaves the queue.
The summary still names a hold or an unread fact for another pull request at that head and says that the shared check cannot hold it during that stay.
If a queue read fails, Dispatch keeps the published check for a last-confirmed queue place at the same head and base, including a layer in a stack that targets the default branch, provided no queue move is pending.
Dispatch can update that check's summary, but cannot create a new success or treat the unread queue place as readiness.
For a stack, the window judges every change the request would land, using the effective ranks of its ready layers.
A ready upper layer lends its rank to each open lower layer it still needs, even if the lower layer was requested alone.
The window recomputes this on each pass.
A stale, unread, or broken stack does not lend rank.
A failed stack read does not establish a trunk for a pull request based on another branch.
Only a selected in-repository branch defines each lower layer.
Members of a valid stack do not hold one another.
Every verdict is `completed`:

| Verdict | Conclusion | Title |
| --- | --- | --- |
| Free | success | `No ready pull request of higher delivery rank conflicts with #<n>` |
| Queued | success | `In the merge queue: #<n> lands` |
| Conflicts with the default branch | success | `#<n> conflicts with main: GitHub holds it until main is merged in` |
| Merge group | success | `Merge group: the queued pull requests land` |
| Held | failure | `Held by #<q>[, #<q2>...]` |
| Not judged | failure | `Not judged: <the first fact not read>` |

A fact not read is an issue link no read decided (`the Dispatch issue of #<n>`, never treated as no issue), a holder's readiness, or the queue place, which a read did not answer, of a pull request of any rank that may land on the default branch (`the state of #<q>`), a stack (`the stack of #<n>`), an approval carry (`the approval carry of #<n>`), a conflict the worker did not answer (`the conflict of #<x> with #<q>`), or GitHub itself, and none of them justifies a new success.
A stale stack says `the stack of #<n>, not up to date`.
The summary has a line per pull request at the head, with its rank and its readiness (`approved at <sha7>` or `queued`), and a held line names each holder, its rank, its readiness and the files git names; it holds 60,000 bytes at most.

A head whose conclusion or title changes gets a new run, and one whose summary alone changes has its run patched, so the CI settlement that wakes a Legion merger comes only when the verdict does.
A temporary patch failure retains the run; only an answer that the run is gone permits its replacement.
`merge_window_verdicts` keeps the run each head was last given, written only once GitHub has answered; a row of a head the window no longer judges goes after seven days.
Create and patch attempts share limits of 60 per rolling minute and 400 per rolling hour across every repository and replica on one App installation.
Reservations are atomic in Postgres; refused requests count, but requests held locally before sending do not.
Failures post first, and deferred writes wait until both limits allow them.
Each pass of the evaluator logs one line for each repository it may call GitHub for (`dispatch: merge window pass`), and its `requests` field counts that repository's GitHub requests as the reconcile pass counts its own (above): by method and endpoint template, configured repository, App installation ID, and HTTP status.
It counts the token mints, the App identity read, the check-run reads and the check-run writes, including a write GitHub refused.
A pass whose check-token mint fails logs the line too, with every other count zero and the requests the mint made.
An App without Checks write is tried again every minute, so these lines show what those tries cost.
The evaluator asks for a token restricted to the configured repository and Checks write.
Without that grant it posts nothing and logs one error per repository until it can mint the token.
The conflict worker receives a separate token restricted to the repository and Contents read.
The ordinary Dispatch client continues to mint only read tokens.

The production App needs Checks write and, for merge-group deliveries, Merge queues read and the `merge_group` event.
The deployment and GitHub ruleset stay unchanged until those changes are approved for the App and installations that will run the window.
GitHub holds each merge-group commit to every required check for 180 minutes (the ruleset's `check_response_timeout_minutes`), so once the check is required a Dispatch down that long fails every merge group; a merge group's success needs no read and no worker.
Until a ruleset requires `merge-window`, GitHub shows the check on approved pull requests but does not block a merge on its result.
In this shadow mode, a Legion merger still waits before adding a pull request to the merge queue if the window holds it.

## CI reconcile

The Envoy listener records a check run and a check suite from the webhook GitHub sends it, and the Legion daemon reads the settlement those records produce.
The redelivery sweep (Webhook redelivery, above) sends again each delivery the listener failed, for the 72 hours GitHub keeps one.
Past that, a run whose end the listener missed holds the head for ever, a head no webhook reached has no record and never settles, and a fork's head has no record at all, since its webhooks name no pull request.
A commit status reaches no record through a webhook at all: GitHub's `status` event carries a commit and no pull request, and the listener drops it.
Dispatch reads one head from GitHub where an event or the listener says that head may be behind; no pass lists a repository's open pull requests.
Two losses past the redelivery window are therefore not repaired.
A run GitHub never delivered whole, on a head other webhooks recorded, is absent from the record, and the head settles without it; with `ENVOY_CI_VERIFY=on` the verify read before the settlement brings it only where GitHub created it before that read.
A pull request whose `opened`, `synchronize` or `reopened` delivery was lost, or one opened before the App was installed, has no row or no head move, so no pass takes that head up until the pull request's next event.

- It is on when NATS is configured and the App's private key (`DISPATCH_APP_PEM_B64`) is present.
  When it is off it logs one line at start, whichever of the two it lacks: `dispatch: CI reconcile off: it needs NATS and the GitHub App private key`.
  It writes through the listener's own CI bucket, `envoy_ci_state`, which every pass binds afresh and none creates:
  the listener stays the one owner of that bucket's TTL and its copies, and a pass that finds no bucket says so and reads GitHub nothing.

- **A head an event left unread.**
  Every 5 minutes (`cireconcile.Interval`, Background loops, below) one Dispatch process, under the lease `ci-reconcile`, takes up the open pull request heads whose CI no pass has looked at since an event moved them: the rows of `pull_request_heads` (migration `20261102122300_pull_request_heads`, Database migrations, below), which each `pull_request` event writes, whose `ci_read_sha` is not their `head_sha` (`cireconcile.unreadHeadsQuery`).
  Every write that moves a row's head leaves `ci_read_sha` as it was (`delivery.UpsertPullRequestHead`), so a new head commit is unread for CI with no writer having to say so.
  A head is taken up only once its event is 10 minutes old (`cireconcile.UnreadGrace`), the listener's own wait before it names a held head, so the head's own check run webhooks reach the listener first; beside a listener that marks records the oldest are taken first, at most 500 a pass (`cireconcile.UnreadPerPass`), and beside one of the release before, where the process knows which listener ran in the last hour, the pass takes up stamped heads too, in the order below (A head the pass reads again beside a listener of the release before).
  For each, the pass asks the CI bucket whether the head's record carries it on by itself, which is no GitHub call (`cistore.Writer.CarriesHead`): a record a webhook marked (`webhook`, `cistore.State.Webhook`) that holds a check run, finished or not, or GitHub Actions' suite waiting for a person to approve its run (below).
  Where it does, the pass stamps the row read at that commit: the record settles, or the listener holds it and asks Dispatch to read it (read requests, below).
  Where it does not -- no record, one of commit statuses or finished suites alone, or one no webhook has marked -- the pass reads the head from GitHub whole, records what it read, and asks the bucket again.
  So a pass costs GitHub the heads whose record no webhook has marked and nothing for the rest.
  The pass keys every record by the name GitHub gives the repository, which each check suite of the read carries as its `full_name`, and remembers it for the row's later heads: a row a rename pair maps is stored lower-cased, while the listener keys a webhook's record by GitHub's own case.
  A head whose record now carries it is stamped, and its record carries it on from there, a restart of Dispatch included: a run GitHub has not finished is the listener's read requests' to read, as is a workflow run waiting for approval.
  The stamp is written only where the row still holds the head the pass read, so a head an event moved meanwhile stays unread.
  Migration `20261130021129` adds the column null on every row, so the first passes of this release take up every open head once, and each costs a read of 2 or 3 requests, 500ms apart, since no record written before this release carries the webhook mark: some 200 of them fill a pass, and those passes end on their bound.

- **A head the pass reads again.**
  A head whose record no webhook has marked is stamped while that lasts only where its record overflowed, which no read mends, or where the pass gives it up (below): a fork's head, whose check runs' webhooks name no pull request, a head whose every delivery was lost, and a head whose record a writer of the release before wrote last -- every record in the bucket at deploy, and one a listener or Dispatch of the release before writes again during the roll, which drops the mark -- until a webhook of the head marks it.
  The listener's webhook writes set the mark and its time, `webhook_at` (`cistore.Store.Record`, `RecordSuite`), and Dispatch's reads keep both and never move them, so the pass cannot tell such a record from one only Dispatch's reads change; the listener asks no read of it either (read requests, below).
  When the pass reads such a head again depends on the listener it runs beside (next item).
  Beside a listener that marks records, the pass reads such a head again after a wait, 10 minutes doubled at each such read up to 6 hours (`cireconcile.UnrecordedRetry`, `UnrecordedRetryMax`), for as long as its pull request is open at that commit, so a rerun, a reopen, a `workflow_run` chain or a late App's check reaches the record at the next read.
  A head whose read found no check run at all is read on the same wait.
  Each such head costs a read at 10, 30, 70, 150, 310 and 630 minutes after its first, then one each 6 hours: about 9 reads, some 27 requests, on its first day, and 4 reads, some 12 requests, each day after, while its pull request stays open at that commit; every open pull request of a repository with no CI costs the same.
  A pull request from a branch of the repository itself that is open and idle when the listener moves to a release that marks records gets no webhook to mark its record, so its head costs the same until its next push.
  A head whose read failed is read again after the verify loop's wait, 1 minute doubled at each failure up to 8 minutes (`verifyRetryAfter`); one whose read no later read mends (the App not installed, GitHub's 404, 410 or 403 with no rate limit behind it, a page past the response limit, a listing past 100 pages) is stamped and named at WARN, `ci reconcile gave up a head: no later read of it mends its failure`: beside a listener that marks records no pass takes it up again at that commit, and beside one of the release before the round reads it again once a round, where the process knows which listener ran in the last hour (below).
  A head whose run write did not land gets no stamp and no other write, no suite and no status, and is read again after that same wait.
  A head the pass waits on is left out of its read of the heads, so it holds no place of the 500.
  Beside a listener that marks records the pass names each head it leaves to wait at INFO, `ci reconcile reads a head again later: its record carries nothing on by itself`, with `retry_in`.
  The waits are the process's own memory and each process the lease hands the pass to keeps its own; a restart forgets them, and the next pass reads each such head at once, since its record carries nothing still.

- **The listener the pass runs beside.**
  The pass tells it by what that listener writes, with no setting (`besideMarks`, `waits.go`): a listener of #6376's release or later sets the mark at every webhook write, and one of the release before neither writes it nor keeps it.
  A pass runs beside a listener that marks records while the newest mark the bucket's records hold is less than an hour old (`cireconcile.MarkWindow`), by the time a listener's webhook wrote it, which no read or write of Dispatch's moves.
  As each pass begins it reads the records the bucket changed since the last read of them that succeeded (`cistore.Writer.ReadMarks`): one STREAM.INFO and one watch of those records.
  The first pass of a process, and one whose last such read began more than an hour before, reads instead the metadata of every record and the records written in the last hour, so no read reaches further back than an hour, and a restart beside a listener that marks records begins beside it and reads no head an event left read.
  A pass whose read of the marks fails logs one WARN, `ci reconcile did not read the webhook marks of the CI bucket`, and goes on with what the process's reads before it found; its line reads `marks_read=false`, and the next pass reads again from where the last read that succeeded ended.
  Such a pass knows which listener ran in the last hour where the process's last read that succeeded began less than an hour before, or where the process has served every period of the last hour (`serve`, `knowsTheLastHour`): a period counts as served as its pass begins, one that a rate limit or a writer that did not bind ends before its read included, and a period another process served starts the count again.
  It then runs as those reads found, so an hour of failed reads beside a listener that marks records leaves that listener's mode an hour after the newest mark read, as an hour with no mark does.
  A process that does not know, one none of whose reads has succeeded or one back from a gap whose reads fail, takes up the unread heads by the release before's rule, reading each at the next pass, and reads no stamped head until a read succeeds or it has served a whole hour.
  What a process knows decides only which heads a pass reads, and no stamp, so a wrong answer costs reads and loses no CI.
  A mark that a listener rolled back below #6376 left in the bucket keeps the pass on #6376's waits for an hour after that listener's last webhook write and no longer, however often Dispatch writes the record.
  A mark that a listener of #6376's release before this field wrote has no `webhook_at`, and reads as the record's last event; the next read Dispatch writes into the record keeps that time as its `webhook_at`.

- **A head the pass reads again beside a listener of the release before.**
  Beside a listener of a release before #6376, no record carries the mark and that listener asks Dispatch for no read, so a held head whose end webhook was lost reaches its record only through the pass's own read, and only an overflowed record carries its head, a marked one that listener left in place included.
  Dispatch of the release before, `legion-envoy-v35.68.1`, read every open head at each pass, so, where the process knows which listener ran in the last hour (above), the pass reads every open head again in its round, stamped or not (`cireconcile.openHeadsQuery`): first the heads it has not read, the newest event first, and then those it read longest ago.
  A head the pass stamps there, an overflowed one or one it gave up, it remembers as read then, so the round reads it again once and not first: an overflowed record carries its head, which costs no GitHub call, and a head given up is read from GitHub once in each round, as the release before read every open head, and named at WARN again.
  A head whose read failed waits the failed read's retry, 1 minute doubled at each failure up to 8 minutes, and then rejoins the round as read at its failed read, so it is read again after every head read before it, about one round later; the release before reached such a head in its next round too.
  No pass clears the stamps of other heads, so the round reaches the heads that passes stamped beside a listener that marks records after a rollback of the listener below #6376, after a restart of Dispatch and after the lease moved the pass to another process alike, and a restart, a move of the lease, a gap or a failed read of the marks changes only which heads a pass reads.
  A stamped head whose read leaves a record that carries nothing ends unread: the pass clears that one row's stamp, where the row still holds the head and the stamp the read found, so once the listener moves forward to a release that marks records again a pass reads the head on #6376's wait.
  That round is bound by the pass's own bound and `cireconcile.RequestPace`, some 200 heads a pass, about what the release before spent: some 2,700 open heads in about 70 minutes.
  Such a head is counted in `heads_waiting` and named by no line of its own, and the pass line reads `listener_marks=false`.
  The pass goes back beside a listener that marks records at the first pass after a webhook writes a mark, and each head its marked record carries is stamped again with no GitHub read.
  A pass whose bucket holds no mark written in the last hour goes back to the release before: after a rollback of the listener below #6376, an hour after that listener's last webhook write, and after an hour in which no webhook wrote a mark, at the round's cost.
  The pass remembers a head it read beside the release before for 6 hours after its read (`UnrecordedRetryMax`), longer than a round takes, so the round's order outlives a round of more than an hour.

- **A project's default repository the App is missing from.**
  At most once an hour (`cireconcile.AppCheckInterval`) a pass compares the repositories projects default to with the repositories the App's installations cover, reading the installation list and each installation's repositories from the client's cache where it is fresh, and names those the App is on nowhere in one WARN, `ci reconcile skipped a repository it holds no token for`, with `repositories_without_app` and `count` (`checkApp`).
  GitHub sends Dispatch no event of such a repository and mints no token for it, so no pull request of it becomes a row and nothing else says so; a person mends it by installing the App or changing the default.
  A repository only an issue names is left out: it is any `owner/name` a person or an agent wrote, and one the App is not on refuses that issue no work.
  A check that cannot read the installations says so at WARN and is made again at the next pass.
  An installation whose repositories it cannot read -- GitHub mints no token for a suspended one -- is named at WARN, `ci reconcile did not read the repositories of an App installation`, with `installation`, `account` and `defaults_unchecked`, the repositories projects default to on that account, which the check cannot see; the check goes on with the other installations, so a default on any other account is still named where the App is missing from it.

- **A head the listener holds on a run whose end may be lost.**
  The listener's summary loop names a record held with no event for 10 minutes (`checks held`, the held line).
  Where that record waits on a check run that has not finished or a suite that holds it (`waitsOnAnEnd`, `packages/envoy/internal/cistore/cached.go`), and a webhook marked it (`cistore.State.Webhook`), it also writes a read request, the key `read.<the record's key>` of the CI bucket, naming the head (`packages/envoy/internal/cistore/read_requests.go`).
  It asks again for the same snapshot only after a wait that doubles at each ask, from 20 minutes up to 6 hours (`readAskAfter`, `readAskMax`), so a head GitHub keeps running for days costs a read at 10, 30, 70, 150, 310 and 630 minutes after its last event and then one each 6 hours; a new observation starts the count again.
  A request is written only where none is pending, so two listener replicas write one.
  A record held for another reason — one that holds no check, overflowed, or holds finished checks with no run id — asks no read, since a read of GitHub mends none of those.
  A record without the webhook mark asks no read either, a fork head's waiting for approval among them: Dispatch's pass reads its head on its own wait (above).
  The verify loop (below) lists the read requests beside the verify requests and answers each: where Dispatch's own row of the pull request says it closed or merged, or holds another head it learned after the listener wrote the request (`event_at` after the request's own time), it deletes the request unread; otherwise it reads the head whole, writes what it read by the record's own rules, and deletes the request at the revision it listed (`cistore.Writer.DoneReading`).
  A row that holds another head it learned before the request may be the older one, as when that head's `synchronize` delivery was lost, so that head is read.
  A run GitHub finished then reaches the record and the head settles; one GitHub still runs leaves the record as it was, and the listener asks again after its wait.
  A read that fails is read again after the verify loop's own backoff; one no later read mends deletes the request and logs `ci verify gave up a read request`.
  The GitHub calls of a read request count under the CI reconcile's caller kind, `ci_reconcile`, as the pass's own do, in the rate reading (`githubrate`), and each answer logs them on its own INFO line, `ci verify read a held head from GitHub`, with `requests`; the verify loop's answers to verify requests count as `other`, as they did before.

- **A fork's workflow run waiting for approval.**
  A suite that holds its head is one of GitHub Actions' that has not completed, or one of GitHub Actions' completed with the conclusion `action_required` on which GitHub lists no pull request: a workflow run waiting for a person to approve it, as GitHub holds the runs of a fork's pull request from a first-time contributor and lists no pull request on a fork's suite (`suiteHolds`, `packages/envoy/internal/cistore/cistore.go`; the record keeps that fact as the suite's `no_pull_request`, from the `pull_requests` list of the webhook body or of Dispatch's read).
  Such a suite has no check run yet, and the workflows that need no approval run beside it; held, the head publishes no settlement until the approved runs are read, where before it settled green on CI GitHub had not run.
  The same suite listing its pull request holds nothing: on a head in the pull request's own repository GitHub waits for approval of a run a bot started -- a workflow that runs on every review, say, when an App's review starts a run nobody approves -- and holding on it would leave the head unsettled for good.
  Another App's suite concludes `action_required` only through a run of its own that concluded so, which the record holds and counts as failing, so such a head settles red rather than waiting.
  Two waits still hold that should not.
  GitHub lists only open pull requests on a suite, so a same-repository head read after its pull request closed -- a verify read when CI ends after the close, say -- finds a bot's review wait listing no pull request, and that closed head is held; a reopen mends it, since the read requests run again for an open head (`openHead`).
  And a fork's head where a bot's review starts a wait after its CI ran holds too.
  A held fork head is read by the pass's own wait while its pull request is open at that commit (above), so approved CI reaches it up to 6 hours late, at the pass's next read, and a fork nobody approves costs those reads for as long as it stays open.
  Dispatch writes such a suite with the status `waiting` (`approvalWaitStatus`, `recordSuite`), its conclusion `action_required` and its `no_pull_request` kept, so it holds by the first rule; a listener's webhook writes it so too.
  A listener of the release before #6376 keeps a suite's status and holds GitHub Actions' suite that has not completed, so it holds such a head as well, where with `no_pull_request` alone, which it drops at its next write, it settled the head green; so Dispatch may deploy before the listener.
  The write replaces the same suite that a writer of the release before wrote `completed` at the same `updated_at`, since a suite is ordered by the status GitHub reported for it (`reportedStatus`), and GitHub's approved suite, at a newer `updated_at`, replaces it.
  A record that a listener of the release before writes again loses the suite's `no_pull_request` and the record's `webhook` mark, and Dispatch's next read writes the suite's back; that write moves neither the settlement nor the quiet period (`recordSuite`), so it voids no claim of that listener and starts no read loop.
  A record that lost the mark is read by the pass as a head the pass reads again (above), which costs reads and loses no CI.

- **A CI-results run an event missed.**
  Dispatch records the results of a completed push run of `.github/workflows/ci-results-push.yaml`, and of a completed run of `.github/workflows/ci-results.yaml` on a schedule at the branch `main`, of a project's default repository: its own GitHub App reads the run and the report each of its jobs uploaded, and it writes every result of the run, or the run's refusal, once (`delivery.CIResults.Read` gives its conditions and codes, and `GET /api/v1/projects/{key}/results` answers each read it recorded; see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
  It hears of such a run from GitHub's `workflow_run` event, which the listener relays whatever pull requests the run names (`contracts.GithubEnvelopes`) and the GitHub intake hands to that reader (Background loops, below), so the pass's is a run whose event was lost, or whose read the intake found pending or failed.
  A pass that took up its heads with no rate limit ending it then lists, for each repository a project defaults to, under the name the repository has now, the runs of each of the two workflows (`cireconcile.readCIResultsRuns`), in windows of creation time of at most 10 runs, one page each, oldest first (`delivery.ListWorkflowRuns`).
  It reads each completed run whose latest attempt no read is recorded of (`spec_check_run_reads`, migration `20261201131239`, Database migrations, below), for the first project by key that defaults to the repository; a run whose read is recorded costs no request, and a pass that binds no CI record writer reads no run either.
  A read is several requests (the run, a push run's caller file, the spec files at the run's commit, the attempt's jobs, and each reporting job's artifacts, its zip and the workflow file it ran), so a pass reads at most 100 runs (`cireconcile.CIResultsReadsPerPass`), lists nothing more once it has, and leaves the runs past the cap to the next pass.
  A repository that holds no such workflow file (GitHub's 404 for the listing), or whose owner the App is installed on no repository of, lists nothing, and that is no failure.
  A listing or a read that fails otherwise is named at WARN, `ci reconcile listed no CI-results runs of a workflow` or `ci reconcile did not read a CI-results run; the next pass reads it again`, and noted on the pass's GitHub read (`githubreads`), and the pass goes on with the next.
  Each page and each read is held as a head's read is: the pass's bound ends it where it stands, a limit in force on the App or one GitHub answers with ends the pass at the listing or the run it reached, and the pass leaves `cireconcile.RequestPace` before each.
  Their calls count under the CI reconcile's caller kind, `ci_reconcile`, in the rate reading, as the heads' do.

- **Where a listing of CI-results runs starts.**
  A listing of one workflow's runs of one repository starts at its watermark, and after each window it finished it moves the watermark on: to the creation time of the oldest run it saw and did not finish (one not completed, one whose read was pending or failed, one the cap left), so the next pass lists that run again; and where it finished every run it saw, to the start of that window, so the next pass lists the newest window again and a run GitHub lists late in it is not missed.
  A window the pass's bound or a rate limit cut short moves nothing, and the window in which the cap first left a run unread is the last the listing reads.
  The watermark is never before 7 days ago (`cireconcile.CIResultsRetention`), the time each job of `ci-results.yaml` keeps its report artifact after it uploads it, past which a read of a run no attempt re-ran finds no report to record.
  Once a day (`cireconcile.CIResultsSweepInterval`) a listing sweeps: it starts at 72 days ago (`cireconcile.CIResultsSweepReach`) whatever its watermark.
  A run can hold a fresh report to record until 72 days after its creation: GitHub lets a run be re-run up to 30 days after its creation (`cireconcile.CIResultsRerunLimit`), cancels a run that reaches 35 days of run time without saying whether a re-run starts that count again, so an attempt may last 35 days (`cireconcile.CIResultsRunTimeLimit`), and the re-run's report is kept 7 days from its upload.
  The listing filters runs by their creation time, and a re-run keeps its run's, so a later attempt of a run created before the watermark, or more than 7 days ago, whose `workflow_run` event was lost, is listed by such a sweep alone.
  A sweep keeps a resume position of its own, which it moves on after each window it finished as the watermark moves: to the oldest run it saw and did not finish, or, where it finished every run, to the end of that window; the position is never before 72 days ago, so a sweep that saw a re-run still running past its run's 30 days goes on listing it until it completes.
  A sweep that the pass's bound, a rate limit or the cap cut short, or that left a run pending or unread after a failed read, goes on in the next pass from that position, before the runs from the watermark; the sweep is done only once its position reaches the watermark, and the next sweep is due a day after that.
  A sweep keeps the pass's pace, its bound and its cap of 100 reads, and a run whose latest attempt has a read recorded costs no read.
  The watermark, the sweep's position and the time of the last sweep are the process's memory alone, so a process's first pass, a new holder's of the lease among them, sweeps the 72 days: a restart costs a listing of 72 days of runs, and no read of a run whose read is recorded.

- A read of one head is every page of its check runs (`filter=all`) and its check suites, and of its commit statuses where the App's token holds Commit statuses (below), read unconditionally, one request after another with `cireconcile.RequestPace` (500ms) between two of them.

- Each run and each completed suite is recorded through the mapping a webhook's own body goes through, so a read over a run the listener already recorded changes no record and publishes no settlement.
  A run GitHub has not finished (queued, in progress, waiting) is recorded too, as its own webhook would have been: a read that recorded a head's finished runs alone would leave the CI store a record of finished checks, and the store would announce `checks settled` for a head whose CI GitHub was still running.
  The record's ordering keeps such a write from taking the head back: a queued or running run never replaces the same run finished, nor a newer run of its name.
  A head's runs are one write of its record, one compare-and-swap (`cistore.Writer.RecordRuns`), so they land together or not at all; a failed write is named at WARN, `ci reconcile did not record the check runs of a head`.
  A write that would take the record past its bound is refused whole: the store writes the record as it was, marked Overflowed, so the head never settles.
  Only a completed suite is recorded: a suite that is not completed can hold the head as a queued run does (`suiteHolds`, `packages/envoy/internal/cistore/cistore.go`), so one left queued with no run of its own would hold it for ever.
  Only the App named by `DISPATCH_VERDICT_APP_ID` can contribute `tester` and `architect` check runs.
  If that setting is unset or blank, Dispatch reads the former name `DISPATCH_REVIEWER_APP_ID`.
  Only a suite whose App can hold a head is recorded, GitHub Actions' (App 15368) or one naming no App (`contracts.GithubSuiteCanHold`), as the listener records only those: another App's suite is no CI result, and written into a settled record it would re-arm it, so the head would be published a second time once the App's run completes its suite, as the merge window's App completes its own when it posts `merge-window`.
  The App is the suite object's own `app.id` as GitHub answers it; every check run is still recorded, whatever its App.
  Like the listener, Dispatch excludes the verdict App's check suites and excludes `legion-verdict` check runs from every App.
  If neither setting names an App, the pass records no `tester` or `architect` runs and leaves out no App's suites by name.
  Set Dispatch and the listener to the same verdict App so both accept `tester` and `architect` check runs from the same App.

- With `ENVOY_CI_VERIFY=on` on the listener, a head's settlement is published only after a GitHub read that began after the listener asked for one (`packages/envoy/internal/cistore/verify.go`, `cireconcile.Reconciler.Verify`).
  A record cannot tell "no more checks" from "their webhooks never reached me": on 2026-11-22 the listener answered GitHub 503 for about a minute while NATS moved, a pass then wrote the runs that had finished in that minute, and the store announced `checks settled` on heads whose CI GitHub was still running.
  When a head is ready to settle and the listener holds its claim, the listener publishes nothing yet: it writes a verify request, the key `verify.<the record's key>` of the CI bucket, naming the settlement episode (the claim's generation), and keeps the KV revision that write got.

- The verify loop (`cireconcile.Reconciler.Verify`) runs every 5 seconds (`cireconcile.VerifyInterval`) in each Dispatch process: it lists the verify requests, each at the revision the bucket holds it at and with the identity of the stream it was read in, and at most once a minute the read requests (below), with no lease; a pass that lists none takes no lease and logs nothing.
  It lists the verify requests from the process's one watch of the verify keys (`cistore.VerifyWatch`), which the first pass makes and which follows every put and delete of the bucket for the process's life: a new watch of the bucket's last message on each key starts at the stream's first sequence, and every answered request leaves a delete marker for the bucket's 7-day TTL, so the server serves each new watch by walking the stream from its oldest verify message.
  Six events make a new watch, a walk of the bucket whole: the bucket deleted and created again; the watcher ended (its connection closed, or nats.go met a failure it does not retry while it made its ordered consumer again); a read whose scan delivers nothing for 8 seconds; a read whose completion check cannot read the bucket's stream; reads of the stream failing without a break for 30 minutes; and a read of the stream answered "stream not found" for the stream the watch reads.
  The watcher's own re-reads wait a backoff of 5 seconds, doubled at each up to 2 minutes and from 5 seconds again once a read completes (`kvwatch.WithRereadBackoff`, which also sets the 8-second scan idle timeout, `kvwatch.BackoffScanIdleTimeout`), and the watcher stops the read it is to re-read when it arms one, which deletes that read's consumer, so no consumer of the watch is left to nats.go in the wait; a listing makes the watcher again when it ended, when its connection closed while a re-read waited, or when a read of the stream was answered "stream not found", by the same backoff: at once, then after 5 seconds, doubled at each up to 2 minutes, and at once again after a listing has found the watch following.
  So a hub that stalls costs each process at most one walk of the bucket whole every 2 minutes once the backoff has reached its cap, starting from 5 seconds again after each read that completes.
  After a NATS reconnect, and at each check of the consumer's idle heartbeats, every 10 seconds, that heard nothing since the check before, nats.go makes the watch's consumer again from the record after the last verify record it delivered, and the server walks every block written since that record, the bucket whole for a watch that has delivered no record yet; a read whose scan delivers nothing for 8 seconds is stopped then, before nats.go's first check, 10 seconds after the consumer's create, and the shutdown deletes the consumer.
  A listing waits up to 4 seconds until the watch follows the bucket, its first read or the read a repair or a re-read began, and answers an error if it does not by then; it forgets a request the bucket stored longer ago than the bucket's MaxAge, which the bucket expires with no delete marker.
  The watch follows the bucket a moment behind its writes, so a request written as a pass lists may be listed only by the next pass.
  The read requests are listed by a watch of the `read.*.*.*.*` keys of its own, made for the listing and ended once it has delivered them (`cistore.Writer.ReadRequests`), which walks the stream from the oldest read message as a new watch of the verify keys does; so the loop lists them at most once a minute (`cireconcile.ReadRequestInterval`), one walk a minute in each process, where a listing every 5 seconds would cost twelve.
  A read request waits 10 minutes before the listener writes it and is no answer a listener holds a settlement on, so the minute costs nothing a person sees.

- A verify pass that lists some requests answers them under the lease `ci-verify`, its own reservation of the lease pool and apart from the pass's own, the verify requests first, and reads each head from GitHub whole: every page of its check runs and check suites, and of its commit statuses where the token holds Commit statuses, with no ETag.
  It writes what it read by the pass's own rules, the runs in one compare-and-swap, and then writes the request's revision and the stream identity as the record's `verified_rev` and `verified_stream` (`cistore.Writer.MarkVerified`): the revision it read before the GitHub read, kept through every retry of that write and never read again after the GitHub read.
  `MarkVerified` refuses an answer read in a stream the bucket is no longer held in, since a bucket deleted and created again numbers its revisions from 1 again.
  A read that fails, a listing that does not end, and a write that does not land write no `verified_rev`; an answer read whole counts even when it is empty.
  The loop reads a head it failed on again 1 minute later, and after each further failure of the episode waits twice as long, up to 8 minutes (`verifyRetryAfter`); the listener writing the request again does not cut that wait short, and a new episode is read at once.
  A status listing GitHub refuses costs the answer the head's statuses alone; a rate limit counts as no failure, and only a limit on the App's budget ends the loop's pass; while GitHub still runs a check suite of the head with runs in it, the loop writes what it read and no answer, and reads the head again a minute later, or at once when the listener writes the request again.
  The loop gives an episode up only for a failure no later read mends, at once: the App not installed on the repository, GitHub's 404, 410 or 403 with no rate limit behind it, a page past the response limit, a listing past 100 pages, or the answer's own write past the record's bound.
  It logs one ERROR, `ci verify gave up an episode: no later read of the head mends its failure`, deletes the request at its revision, and deletes every later request of that episode unread.
  A write of what GitHub answered past the record's bound is no failure: the store writes the record marked Overflowed, which never settles, and the listener lets its claim go when it sees that.
  The loop deletes an answered request only where the key still holds it at that revision (`cistore.Writer.DoneVerifying`), so a request written meanwhile stays for its next read; a request it deleted, or found gone, leaves the watch at once, so one removed with no delete marker, by a purge of its key, is not listed again.

- The listener publishes once the record's `verified_rev` is at or past its request's revision and below the record's own revision, its `verified_stream` is the bucket's stream now, the record is still ready to settle on what the read merged in, and the record still carries the exact claim it asked under, with more than 30 seconds of the claim's life left; that check reads the record fresh, and it is the authorization point (`cistore.Store.ClaimStillHeld`).
  An authorization read that fails keeps the wait and looks again a second later.
  A run the read found unfinished re-arms the record, which takes the claim's snapshot away, so nothing is published and the head waits for that run; an answer for a claim that has gone authorizes nothing, and the record's next claim writes a request of its own, which no earlier answer reaches.
  A request unanswered for 2 minutes is written again, with a new revision, and the listener refreshes its claim, which lives 4 minutes with verify on rather than twice the debounce; each rewrite logs `checks verify request unanswered` at WARN.
  After 5 unanswered requests (10 minutes) the listener gives the episode up: one ERROR, `checks verify gave up; the head is not announced until Dispatch answers a later episode`, the claim released and the record marked (`verify_stopped`, `verify_stops`, `verify_retry_at`).
  No listener claims the head again for 5 minutes after the first give-up of its snapshot, twice as long after each further one, up to 30 minutes; then a new episode asks, so a head given up in an outage is published once Dispatch answers, with no new observation of it.
  A new observation, which changes the snapshot, starts an episode at once; a give-up made once the head's last observation is the bucket's TTL (7 days) old is for good, so its record expires.
  With Dispatch down nothing is published.
  A wait the listener drops deletes its own request.

- A read takes the commit statuses of a head only where the App's token for that repository holds Commit statuses at read (`githubapp.Client.RepositoryTokenWithStatuses`).
  An installation-token mint asks only for the reads that installation grants at read or write, within actions, checks, contents, issues, metadata, pull requests and statuses.
  A missing read is omitted from the token request, so it does not stop the installation's other reads.
  An installation that grants none of those seven reads gets no token and the error names them: Dispatch never sends a mint request without permissions, because GitHub answers one with every permission the installation holds.
  The client reuses grants read less than ten minutes ago by a repository or installation-list lookup; a mint without a fresh grant first reads `GET /app/installations/{id}` under the App JWT, and caches that answer for the same ten minutes.
  A mint with a fresh cached grant makes no extra GitHub lookup.
  A mint GitHub refuses, such as a `422` for a read removed from the grant since the client read it, drops the cached grant, so the next mint reads the grant again.
  Dispatch refuses a token response that grants more than that mint asked for, before the token can be handed out, cached or registered with the rate counter.
  A read decides Commit statuses from the token's own `permissions` in the mint response (`POST /app/installations/{id}/access_tokens`), not from the installation's separately cached grant.
  It lists them once the head's check runs and check suites are recorded: `GET /repos/{owner}/{repo}/commits/{sha}/status`, at `per_page=100`, page by page.
  A status in `success`, `failure` or `error` is recorded through `contracts.GithubStatusObservation`, and a `pending` or `expected` one is not; the record keeps the newest status of each context (`recordStatus`, `packages/envoy/internal/cistore/cistore.go`).
  A failed status read costs the head its statuses alone, named at WARN, `ci reconcile read no commit status of a head`, and a rate limit stops the read, as at any request.
  With `ENVOY_CI_VERIFY=on`, the verify read before each announcement is what takes a settled head's statuses: a required status that lands before the head's last check run completes, as a GitHub Actions `ci` status can land seconds before the job's last check run, is written by that read, which moves the record's snapshot, so the listener asks again and the settlement it publishes names the status.
  With `ENVOY_CI_VERIFY` off, the listener's default, a head that settles from its webhooks gets no extra GitHub read.
  Dispatch reads commit statuses only when the reconcile pass reads an unread head or the listener asks it to read a head that is still waiting for a check.
  Use `ENVOY_CI_VERIFY=on` wherever the daemon or merge window must see required commit statuses before settlement.
  A status that changes after its head has settled reaches no record of a head webhooks write, whatever the setting: the listener drops `status` events, and no read follows a settled head; the Legion daemon's `classify.ClassifySettlement` would merge such a status as `SettlementStatusesOnly` if a settlement carried it, and the merge window's failed checks keep the status the settlement named.
  Deploy the listener first, then each Legion daemon, then Dispatch.
  A rollback of the listener below the release that records commit statuses goes with a rollback of Dispatch: an earlier listener drops the statuses of each record it writes, and nothing writes them back while GitHub's answer for that head stays the same.

- The shared GitHub rate limits in `github_rate_limits` are read before the pass, before each head it reads from GitHub, and before each page of a listing of CI-results runs and each read of such a run, and the first limit — one this process read, or one GitHub answered with — ends the pass where it stands, with the heads and the runs it did not reach left for the pass after it.
  Reads are held under the App's scope and the installation's.
  The pass records no limit of its own beyond that: the App client records GitHub's own answer, as every process's App call does.

- A pass is bound at the interval its loop runs it on, so it always ends before the pass after it is due and always logs its one line; a pass its bound ends leaves the heads and the CI-results runs it did not reach for the next.

- Every pass logs one INFO `msg="ci reconcile pass"` line: `heads_unread`, `heads_recorded`, `heads`, `records`, `rate_limited`, with `rate_limit_scope` and `rate_limit_until` when it stopped at one, and then `requests`, `heads_failed`, `heads_waiting`, `heads_held`, `heads_given_up`, `listener_marks`, `marks_read`, `first_head`, `last_head`, `deadline_reached`, `duration`, `ci_results_run_pages`, `ci_results_runs_listed`, `ci_results_runs_read`, `ci_results_runs_recorded`, `ci_results_runs_refused`, `ci_results_runs_pending`, `ci_results_runs_failed`, `ci_results_runs_capped`, `read_requests_read` and `read_request_requests`.
  `heads_unread` is the heads the pass took up: the open heads an event left unread for CI, and beside a listener of the release before, where the process knows which listener ran in the last hour, every open head it took up, stamped or not; `heads_recorded` is those of them whose record carried them already, which cost no GitHub call, and `heads` those it read from GitHub whole; `first_head` and `last_head` name the first and the last of those, each `owner/repo#number`.
  `requests` is the GitHub requests the pass sent for those heads, and `records` the records it changed, one for each head whose record a write of the pass changed: a head's runs, its suites and its statuses all write the one record of that head (`cistore.Key`).
  `heads_failed` counts the heads whose read failed, `heads_waiting` those whose record carries nothing after their read (no webhook has marked it, or it holds no check run), both left to read again, `heads_held` the heads the pass left out because they wait still, and `heads_given_up` those stamped for a failure no later read mends.
  `listener_marks` says whether the pass ran beside a listener that marks records (`true`) or beside one of the release before (`false`), as it stood once its read of the marks ended, which decides whether a head whose record carries nothing waits or is read at the next pass (A head the pass reads again, above); `marks_read` says whether that read succeeded.
  `ci_results_run_pages` is the pages of the listings of CI-results runs the pass asked GitHub for, `ci_results_runs_listed` the completed runs those listed, and `ci_results_runs_read` those of them it read because no read of their latest attempt was recorded; `requests` counts none of their requests.
  Of the runs read, `ci_results_runs_recorded` counts those whose read recorded the run's results, `ci_results_runs_refused` those whose read refused the run, and `ci_results_runs_pending` those whose attempt GitHub had not completed; a run another reader recorded in between is none of the three.
  `ci_results_runs_failed` counts the runs whose read failed and those whose record of a read the pass could not ask Postgres for, and `ci_results_runs_capped` the runs no read was recorded of that the pass left unread once it had read 100; each waits for a later pass.
  `read_requests_read` and `read_request_requests` are the read requests this process's verify loop answered with a whole read since the line before, and the GitHub requests those reads sent.
  A process that answers read requests and runs no pass writes no pass line, so each answer's requests are also on its own line, `ci verify read a held head from GitHub`, and the hourly App check's requests are counted only in the rate reading, under `ci_reconcile`.
  `DISPATCH_TEST_CI_RECONCILE_INTERVAL` replaces the 5 minutes for an end-to-end test, and a deployment never sets it; it is the pass's bound as well as the loop's period.

- Every pass also records itself in `ci_reconcile_passes`, which is that line in a table anyone can read a day later, and one thing the line does not carry: how the pass ended.
  The pass writes its row when it starts, with its process's `server_processes` instance id and the moment it started, and fills the rest in when it ends: the end time, four counts its line carries (`rest_requests`, the line's `requests`; `records`; `heads`; and `heads_known`, the line's `heads_unread`) and how it ended (`complete`, `deadline`, `rate_limit` or `cancelled`, which are the whole set the column's check allows).
  `heads_known` keeps its name and now counts the heads a pass took up, the line's `heads_unread`, where the release before counted the open heads its listing knew.
  The CI-results counts are on the line alone, and the table has no column for them: each read is recorded once, with its outcome, in `spec_check_run_reads`, and a column would change both OpenAPI documents' `PassCounts` for counts the line carries already.
  The columns the release before this one also filled — the GraphQL queries and points, the REST reads answered `304`, the heads read over REST and the cursor — belong to the open pull request listing that release walked, and this release leaves them null: the release before still writes them while the two serve side by side, and no answer reads them.
  The start and end writes both run on a bounded context of their own, never the pass's, exactly as a lease's own statements do (`duty.LeaseCall`): the pass's context is the thing that has just expired for the pass this record matters most for, a write made on it would land nowhere, and a shutdown that cancelled the start write's read of the row's id would part the pass from a row Postgres had already committed.
  A pass whose process is not registered yet writes no row at all, which is the first pass or two of a process: the loops start before `processes.Register` returns, since registration waits out a live peer whose signing keys do not match.
  A pass whose start write gets no connection from the shared pool within `duty.LeaseCall`'s 5 seconds writes no row either and logs `ci reconcile pass recorded no start`.
  A pass its process's shutdown cancelled records `cancelled`, which its own line does not say (`deadline_reached` names the pass's own bound and nothing else): the row is read a day later, and a reader of it must not take an interrupted pass for a finished one.
  The pass that ends deletes every row older than 48 hours, so one pass every five minutes leaves about 576 rows and the prune needs no loop of its own.
  `GET /api/v1/ci-reconcile/passes` answers the last 24 hours of them, newest first (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
  A row with no end time reads as `running` only while its process is live by the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), the `ci-reconcile` lease is held, and it is the newest row; otherwise it reads as `ended_without_completing`, which is a process killed between a pass's start and its end.
  No one of those three decides it alone: a killed process counts as live for up to a live window, a lease is held by any session the database has not reaped, and neither notices a row a later pass has overtaken.

- Two builds at once: the listener deploys before Dispatch.
  A Dispatch of the release before read requests lists the verify requests alone (`verify.*.*.*.*`), so it never sees a read request, which waits in the bucket for this release or its seven-day TTL; a listener of the release before decodes a read request as a record stored under another key than its own and keeps none of it (`decodeState`).
  A listener of the release before publishes no workflow run that names a pull request, a CI-results run's included, so until the listener deploys, a push run of a branch an open pull request has as its head reaches Dispatch only by the pass's listing.

## Moving uploaded files to the bucket

With `DISPATCH_FILE_STORE_BUCKET` set, new uploads go to the bucket;
the files uploaded before it stay in their rows until `backfill-files` moves them, oldest first, one row at a time:
it writes the object under the row's hash (a write the bucket verifies, S3 against that hash and Cloud Storage against its CRC32C and MD5, and the store refuses before any call when the bytes do not hash to it), reads it back and checks it, and only then clears the row's bytes, in one statement that clears only a row still holding them.
A row it cannot move (a store failure, bytes that do not hash to the row's hash, a row with no hash) is printed as `FAILED version <id>` and passed over, so one bad row holds up no other;
the run exits 1 when any row failed, and can be run again at any time, since each row is done or untouched and the server serves a row until its bytes are cleared.
Two writing passes at once (`backfill-files` and `--restore`, in any pairing) are refused by an advisory lock (`another backfill-files pass holds the
lock`).
`--verify-only` reads back every cleared row against its hash, moves nothing, takes no lock (it runs beside either pass, reading only what that pass has finished), and exits 1 naming each row whose object is missing or wrong.

While a live server process has no bucket (a process without `DISPATCH_FILE_STORE_BUCKET`, or one of a build that writes a `server_processes` row with no `file_store`), that process serves a file only from its row.
So an upload to a process with a bucket keeps its bytes in its row as well as in the bucket, and the move refuses before it touches a row, with exit 1 and a line that names each such process by its instance id, its build and when it started.
`--verify-only` and `--restore` take no bytes out of a row and run beside such a process.
A release that rolls the bucket out, or that runs beside a build before it that writes a `server_processes` row, therefore serves every upload from every process;
run `backfill-files` once every process has the bucket.
A build that writes no `server_processes` row (every release before migration `0135_server_processes`) is not seen by either check, so set the bucket no sooner than the release after the first one that carries this rule, and only after every process of the earlier release is gone ("Two builds at once", below).

`--restore` is the rollback, at any point before or after the clear:
it reads every cleared row's object back, verified against the row's hash, and writes the bytes into the row again, so a server with the setting unset, or an image from before the store existed, serves every file from its row.
The objects stay in the bucket, and a later `backfill-files` moves the rows out once more.
Turning the store off takes a restore before the release that unsets the setting:
a server without it serves a row still holding bytes and answers `503 FILE_STORE_UNAVAILABLE` for every row written while the bucket was set, an upload's as much as a cleared one's;
and an image from before the store serves a cleared row as an empty `200` under the file's own `ETag`, which a browser then caches.
While that release rolls, the processes that still have the bucket keep each new upload's bytes in its row too, since each new process registers that it has none.
Restore first, then roll the release out.

```bash
envoy-dispatch backfill-files                 # move every row still holding bytes; prints each one and a total; exit 1 if any failed
envoy-dispatch backfill-files --verify-only   # read back every moved row; exit 1 naming any that fails
envoy-dispatch backfill-files --restore       # the rollback: write every moved row's bytes back from the bucket
```

It needs `DATABASE_URL` and `DISPATCH_FILE_STORE_BUCKET`, which it opens as the server does (`gs://<bucket>` or an S3 bucket's name, with the same credentials and grant), refuses a bucket whose health probe fails (the one `/healthz` runs) before touching a row, and reads nothing else of the server's configuration.
Clearing a row's bytes leaves dead tuples behind:
the table shrinks on disk only after `VACUUM FULL` or `pg_repack`, while the nightly dump shrinks at once; measure the dump, or vacuum first.

To run a local server against a bucket of your own, point the SDK at an S3-compatible server with `AWS_ENDPOINT_URL_S3=http://127.0.0.1:<port>` (an IP literal:
with `localhost` the SDK addresses the bucket as a subdomain, which does not resolve), `AWS_REGION`, static `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, and `AWS_EC2_METADATA_DISABLED=true`.
The Go tests start one (`internal/tests3`, SeaweedFS in a container, since MinIO's image left Docker Hub) and create the bucket with an anonymous `PUT /<bucket>`.

## Identity

`DISPATCH_IDENTITY` controls how browser requests identify a person, always by lowercase email:

- `cookie` (the default) accepts signed `dsession` cookies, which a sign-in issues (OpenID Connect authorization code), through one of two issuers.
  Beside `DISPATCH_SIGNIN_ISSUER`, `DISPATCH_SIGNIN_CLIENT_ID` and `DISPATCH_SIGNIN_CLIENT_SECRET`, exactly one of `DISPATCH_SIGNIN_GROUP` and `DISPATCH_SIGNIN_DOMAIN` is set;
  both, some without the others, a domain under any issuer but `https://accounts.google.com`, a group under that one, or a domain that is not a lowercase DNS name refuse the boot, each naming what is wrong (`checkSignInSettings`).

  With no `DISPATCH_SIGNIN_*` setting at all the server boots and runs no browser sign-in:
  it issues no `dsession` cookie, and it refuses every one it has issued, answering each request that needs a person `401 NO_IDENTITY` (`requestIdentityFor`).
  A cookie minted while sign-in was on still verifies for its thirty days, since the key signing it is the deployment's `DISPATCH_SIGNING_KEY` and outlives the configuration, and with no issuer nothing is left to confirm that the person it names may still use Dispatch.
  The agent-token API is served as it always is, and `GET /auth/start` answers `503 SIGNIN_UNCONFIGURED`.
  That is what a sandbox deployment runs (`envoy-infra:gcp:Dispatch` with its tailnet inputs unset, which has no origin an OAuth provider takes).
  A partial set is still half a sign-in and refuses the boot, naming every setting it misses (`checkSignInSettings`).
  Dev sign-in (`DISPATCH_DEV_SIGNIN`, below) sets none of these either and keeps its cookies: it mints them itself.

  The issuer's discovery document is read in the background from boot, on the service-account issuer's schedule (above), and an issuer that cannot be reached refuses nothing:
  until the document has been read, `/auth/start` and the callback answer `503 SIGNIN_UNAVAILABLE`, and the rest of Dispatch serves.
  A callback whose code exchange the issuer's token endpoint answers `5xx`, `408` or `429`, whatever OAuth error its body names, answers with a body cut off before it arrives whole, or does not answer, or whose ID token cannot be checked because the issuer's key set cannot be read, is `503 SIGNIN_UNAVAILABLE` too: that closed set is the issuer down.
  Every other answer is the endpoint answering, and the sign-in fails `502`: a `4xx` with or without an OAuth error, a `2xx` that names an error or holds no token, and a `3xx`.
  A sign-in in flight (its state, its nonce, the page it returns to and when it lapses, ten minutes after it started) travels in the browser's `dispatch_oauth_state` cookie, signed under a key derived from the current signing key for that purpose alone, and no process keeps it:
  a sign-in one process started completes on whichever process the issuer's redirect reaches, given the same `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` on every process:
  the exchange must send the callback URL the sign-in started with, and each process builds it from the address the request's `Host` names among those settings (see `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` in the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), or without `DISPATCH_SERVER_URL` from the request's `Host`.
  The callback clears the cookie first, and answers `400` "invalid or expired state" to a cookie that does not verify under a key of the set, has lapsed, or names a state other than the one the issuer returned.
  Each sign-in completes at most once: the issuer's code is single-use, and the exchange accepts only an ID token carrying the cookie's nonce.

- Through a shared Cognito sign-in pool (`DISPATCH_SIGNIN_GROUP`), the callback names the person by the email in their pool username (`<provider>_<email>`, for a provider the ID token's `identities` names), never by the `email` claim, which a person can write, and signs in only a member of `DISPATCH_SIGNIN_GROUP`;
  anyone else gets a 403 page naming them.

  With Google directly (`DISPATCH_SIGNIN_DOMAIN`, under Google's issuer and a Google web client whose redirect URIs are `<DISPATCH_SERVER_URL>/auth/callback` and `<address>/auth/callback` for each served address), the authorization request asks for offline access with `prompt=consent`, so every exchange returns a refresh token, and names the domain as `hd`, a hint only.
  The callback signs in a person whose ID token's `hd` is the domain and whose `email_verified` is true (the JSON `true` or the string `"true"`;
  any other value is false), named by that `email`, lowercased; the token's `hd` decides, never the email's own domain.
  Anyone else gets a 403 page with the reason: not in the domain, email not verified, or no email.
  The code flow reads those claims from the verified token in domain mode alone;
  the shared verifier, which Cognito tokens, pods' tokens and the listener go through, reads none of them.
  A refusal logs `msg="dispatch: sign-in refused" email=<email> hd=<hd> reason=<reason>`, where a pool refusal logs `username=<username>`.

  Either way, Dispatch keeps the issuer's refresh token and confirms the person with it at least hourly, the hour measured on the database's clock (`people.confirmed_at`), so processes whose clocks differ agree on when it lapses.
  A refresh the issuer refuses (`400` or `401` with the OAuth error `invalid_grant`:
  the token expired, was revoked or is not the client's), or one whose ID token no longer passes the rule or names another email, ends every session they hold.
  A refresh that fails any other way (the issuer undiscovered, down or slow, a `5xx` or `429`, another OAuth error, or an answer without an ID token that verifies) ends nothing:
  the request that found the confirmation lapsed is refused `503 SIGNIN_UNAVAILABLE`, the sessions and the refresh token are kept, and the first request after the issuer answers again refreshes and is served.
  A refresh sends the client's secret to the issuer's token endpoint the way the issuer's discovery document lists in `token_endpoint_auth_methods_supported`.
  That is HTTP Basic for `client_secret_basic` (Google's), else the form for `client_secret_post`.
  Each request to the token endpoint has ten seconds, and the whole refresh, which also reads the person's row and, the first time, the discovery document, has fifteen; a refusal ends the sessions when its answer comes within both.
  An issuer whose document names neither is asked by HTTP Basic and, when that fails, may be asked again in the form, so its refusal can need both requests to answer within the fifteen seconds.
  The list says what the issuer supports, not what each client may use, so an issuer that holds a client to the one `token_endpoint_auth_method` it registered (RFC 7591 section 2) refuses a client registered for `client_secret_post` alone, under a document that names `client_secret_basic`, with `invalid_client` and no second request in the form: its sign-ins fail, and its refreshes end nothing and are answered `503 SIGNIN_UNAVAILABLE`.
  A Cognito sign-in pool's token endpoint takes `client_secret_basic` and `client_secret_post` from an app client with a secret, as AWS documents.
  Google's document names both, which says only what its endpoint supports: a 2026-11-21 probe of the Google Cloud SDK's installed-app client found both accepted, and no web client was probed.
  Logout ends Dispatch's session only, not the issuer's.

- A person is their email, so an address passed from one account to another is one person.
  In domain mode `people.sub` records the Google account (`sub`, never reused) that last signed in to the address:
  a sign-in under another `sub` ends every session of the address in the transaction that records the new one (a failed revoke records nothing, so the retry revokes again), logged `msg="dispatch: a sign-in under another Google account ended every session of the address"` at WARN with the email, and the hourly confirmation ends them when the refreshed token's `sub` is not the recorded one.
  A sign-in whose address another account signs in to between its record and its cookie gets `409 SIGNIN_SUPERSEDED` and no cookie:
  after reading the session generation the callback checks that the row still records its `sub`.
  Group mode neither reads nor writes `sub`, so there the old holder of a reassigned address keeps the cookies they have until their cookie expires, 30 days after it was issued, unless the pool user is removed from `DISPATCH_SIGNIN_GROUP` or disabled.

  The refresh token is stored sealed (`people.refresh_token`):
  AES-256-GCM under a key derived from the current key of `DISPATCH_SIGNING_KEY` with HKDF and a fixed purpose label, bound to the person's email, in a format whose `v1:` prefix names its version.
  A value is opened under each key of the set in turn, the GCM tag refusing a key it was not sealed under;
  it names no key, so the `v1:` format is byte for byte the one earlier releases write and read.
  A stored value that does not open (sealed under a key the set does not hold, moved from another person's row, or in plain text) counts as no refresh token:
  each read of it logs `msg="dispatch: a stored refresh token did not open; the person signs in again"` at WARN with the email and never the value, and writes nothing;
  the person's request answers `401 NO_IDENTITY`, and their next sign-in replaces the value.

- A refresh token stored in plain text (by the release before sealing, or by a task of it still serving during a roll or after a rollback) can be redeemed by anyone holding a copy of the row and the app client's secret until it expires, and forgetting it does not end it, so Dispatch retires it:
  at every boot, after migrations, it revokes each plain-text token at the pool's revocation endpoint (the `revocation_endpoint` the issuer's discovery document names) as the app client, then clears it and its confirmation while the row still holds that value.
  A sign-in that replaces a plain-text token retires it the same way first.
  A sealed value is never sent to the pool, and a redirect from the revocation endpoint is a failure, never followed.
  A token the boot cannot revoke, the issuer's discovery document not yet read included, stays in its row for the next boot and logs `msg="dispatch: the sign-in pool did not revoke a refresh token stored in plain text"` at ERROR with the email and the error (the pool's HTTP status, when it answered), never the token.
  A sign-in that cannot revoke the token it replaces goes on, since the person just signed in at the pool, and logs `msg="dispatch: a sign-in replaced a refresh token the pool did not revoke; sign this person out at the pool"` at ERROR with the email and the error:
  no later boot will see that token, so signing the person out at the pool is the only way to end it.
  The boot's retirement stops after 30 seconds, failing each token it has not revoked, and the start goes on;
  it logs `msg="dispatch: retired the refresh tokens stored in plain text" retired=<n> failed=<n>`.

  A database backup therefore holds no refresh token the pool would accept only once a boot of this release has retired every plain-text token, and then only for the tokens still in `people` when it ran:
  those stop working when the pool revokes them.
  A plain-text token `0068`'s release removed without revoking (a sign-in that replaced it, or a logout that cleared it) stays valid at the pool until it expires, in any backup that holds it (Database migrations, below).

  A rotation of `DISPATCH_SIGNING_KEY` signs nobody out when it is made in three steps, each rolled to every process before the next:
  (a) add the new key second, after the current one; (b) move it first; (c) remove the old key, no sooner than 30 days after (b), the session cookie's lifetime.
  A cookie made under the old key verifies until it expires, and a refresh token sealed under it is sealed again under the new key by the person's next hourly confirmation.
  Each step passes the boot's key check beside processes still on the step before (Running more than one process, below).
  Replacing the key in one step fails that check beside a live process that holds only the old key, and on a lone process signs everyone out.
  The release that first ships the key set is never also the release of a first rotation, and no build older than the key set is rolled back to while the setting holds two values:
  such a build reads `"K1 K0"` as one key, which signs everyone out.
  Removing a key revokes no refresh token at the pool:
  whoever holds a backup and the old key can still redeem the tokens sealed under it until they expire, so after a key leak, sign each person out at the pool.

- `iap` is for a Dispatch behind Google Cloud's Identity-Aware Proxy (IAP), which signs people in at the load balancer in front of it.
  On each request it lets through IAP adds an assertion it signs, `X-Goog-IAP-JWT-Assertion`, and Dispatch names the person from that assertion alone, never from IAP's unsigned `X-Goog-Authenticated-User-Email` or `X-Goog-Authenticated-User-Id`, which any request that reached Dispatch around IAP can carry.
  It verifies the assertion as Google documents ([Securing your app with signed headers](https://cloud.google.com/iap/docs/signed-headers-howto)) through `internal/oidc` (`oidc.IAPVerifier`):
  an ES256 signature by a key of IAP's set at `https://www.gstatic.com/iap/verify/public_key-jwk`, a fixed address, since IAP publishes no discovery document (`oidc.NewKeysAt`), read on the first request and cached as a service-account issuer's set is;
  the issuer `https://cloud.google.com/iap`;
  the audience `DISPATCH_IAP_AUDIENCE` (`/projects/<project number>/global/backendServices/<backend service id>` behind a load balancer);
  and `exp` and `iat` (and an `nbf`, which IAP does not write), each with the 30 seconds of clock skew Google documents; a time that is not a number of seconds from 1970 to 9999 is refused as malformed.
  Who may use Dispatch is the domain sign-in's rule (`identity.DomainRule`), so `DISPATCH_SIGNIN_DOMAIN` is required:
  a person is admitted when the assertion's `hd` is that domain and its `sub` names a Google account (`accounts.google.com:<id>`), and is named by the assertion's `email`, lowercased.
  An assertion carries no `email_verified`; its `email` is the address of the Google account IAP signed in, which Google tells an app to take as the person.
  `DISPATCH_SIGNIN_ISSUER`, `DISPATCH_SIGNIN_CLIENT_ID`, `DISPATCH_SIGNIN_CLIENT_SECRET` and `DISPATCH_SIGNIN_GROUP` are refused beside it, and so are dev sign-in and `DISPATCH_IAP_AUDIENCE` under any other identity.

  Under `DISPATCH_IDENTITY=iap`, IAP admits a request as the person if the request carries a Google ID token for an OAuth client in its programmatic-access list.
  See [Google: programmatic authentication](https://docs.cloud.google.com/iap/docs/authentication-howto).
  A box keeps the Google refresh token of the OAuth client of `agent-secrets login` (`cipherclient.DeviceFlow`).
  If the list includes that client, a process on the box can act as Dispatch's human caller and decide its own box-approve request.
  A deployment that runs Dispatch under IAP lists no OAuth client whose tokens a box keeps.

- Under `iap`, IAP signs a fresh assertion for every request, so each request is decided on its own:
  Dispatch keeps no session cookie, refresh token or hourly confirmation for it, and a person IAP or the domain stops admitting is refused from their next request.
  Each person admitted is recorded in `people`.
  A request with no assertion, one that fails a check, or one whose person the rule refuses is `401 NO_IDENTITY`;
  a refused assertion logs `msg="dispatch: IAP assertion refused" reason=<class>` and nothing else, since the error of an assertion nobody signed quotes its own unverified `iss` or `aud`, which its sender chose; a refused person logs `msg="dispatch: IAP person refused" email=<email> hd=<hd> reason=<reason>`, read from an assertion IAP signed; both at WARN.
  An expired assertion logs `msg="dispatch: IAP assertion expired"` at DEBUG alone (below).
  Only an assertion IAP signed counts as expired: one past its `exp` whose ES256 signature IAP's key set verifies, for this audience, with an `exp` and an `iat` that hold, and whose person the rule admits (`oidc.IAPExpiredError`, `identity.ErrCredentialExpired`).
  An expired assertion that is wrong in any other way (a signature IAP's keys do not verify, another key id, RS256, an account the rule refuses, no `iat`) is refused for that, with its WARN line, as a fresh one is: the verifier checks the algorithm, signature, issuer and audience first, with go-oidc's own expiry check off, and reads `exp`, `iat` and `nbf` itself only from a payload that passed them.
  A key set that cannot be read reaches no verdict, and the request is `503 SIGNIN_UNAVAILABLE`.
  An unsafe request that carries an assertion is held to the origin of the address its `Host` names as one with a session cookie is (`enforceCookieOrigin`, `403 ORIGIN_REFUSED`), since a browser sends IAP's cookie with another site's request and IAP adds an assertion to it.
  Dispatch runs no sign-in of its own, so `/auth/start` answers `503 SIGNIN_UNCONFIGURED`, and `POST /auth/logout` signs nobody out of IAP: the next request carries IAP's next assertion.

- Under `iap`, a websocket is the one request whose assertion ages: the live socket and the document socket re-check the assertion their upgrade carried on every heartbeat (15 seconds, `api.whileCallerResolves`), and Google gives an assertion at most ten minutes and the skew.
  Once that assertion has expired, and IAP's keys still verify it and its person is still admitted, the heartbeat rotates the socket rather than cutting it (`identity.ErrCredentialExpired`):
  the live socket closes with `4001` (reason `credential expired`), on which the page reopens it at once and shows nothing, and the document socket with `4412` (`DOC_ADMISSION_REVOKED`), on which the provider reconnects.
  The reopened socket's upgrade carries a fresh assertion, judged again as any upgrade is, so no socket is served past its assertion, and an IAP user's sockets each reopen about every ten minutes.
  Any other refusal on a heartbeat closes the socket as before, an expired assertion that IAP's keys no longer verify (a key IAP withdrew) or whose person the rule no longer admits included: `1008` on the live socket, and no close frame (`1006`) on the document socket.

- `header:X-Dispatch-User` is for tests and local harnesses only, never for a production Dispatch deployment.
  It accepts the `X-Dispatch-User` header's value, lowercases it and records the person.
  It reads that header alone: boot refuses any other header name, so header identity never reads a credential header such as `Authorization` or `Cookie` as a person, and no such header's value reaches the access line or an error the log writes.
  The harness must set `DISPATCH_IDENTITY_HEADER_TRUSTED=1`;
  Dispatch refuses header identity when that flag is absent or when any `DISPATCH_SIGNIN_*` setting is present, so it cannot share a deployment with Google sign-in.

The people Dispatch has seen, either way, are the assignee picker's options and the only names an issue may be assigned to.

`DISPATCH_INSECURE_COOKIE=1` omits the `Secure` attribute for local plain-HTTP testing.
Do not use it on an HTTPS deployment.

`DISPATCH_DEV_SIGNIN=1` adds a second way to get the cookie on a local instance:
`GET /auth/_dev/signin?login=<email>` records the lowercased person and issues the session cookie an issuer sign-in does, with no issuer exchange and no group check.
The route serves only a loopback peer whose request carries no forwarding header, logs every mint at WARN, and boots only under the conditions for `DISPATCH_DEV_SIGNIN` in the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/).
A request that reaches the process looking local (`ssh -L`, `socat`, a proxy that rewrites `Host` and adds nothing) is indistinguishable from one that is.
The per-process key bounds the cookie, not every credential a dev session can write:
a `dsp_` token it mints, and the session and token rows its sign-out changes, live in the database, and every server that reads that database acts on them.
A dev-sign-in server therefore needs a database of its own.
The one exception to the per-process key is a harness that runs several dev-sign-in processes on one database on purpose, as the browser suite's two-process mode does:
`DISPATCH_DEV_SIGNIN_SHARED_KEY` gives them one key, derived from the value under a dev-only label, so their cookies are each other's and never a production server's.

## Local Postgres

Start the local database once:

```sh
cd packages/envoy
./scripts/dev-postgres.sh
```

It prints the `DATABASE_URL` to use for development and tests.
Run again, it starts or reuses the same `dispatch-pg` container, which runs its pinned image:
pgvector on PostgreSQL 18, whose `vector` extension the migrations need.
The migrations also need `btree_gin`, a contrib extension that PostgreSQL includes.
A migration creates each of the two extensions.
The script refuses a `dispatch-pg` on any other image or major and prints the commands that dump that container's databases and restore them into a new container on the pinned image.
The database retains the migrated schema; tests only truncate rows they create.

## A large test database

`go run ./cmd/dispatch-seed` fills an empty database with the data set a statement measurement is taken on:
ten times production's row counts at `--scale 1` — 10 projects, 20,000 issues over parent chains and `blocked_by` links, 40,000 documents with 200,000 versions, 80,000 asks, 370,000 comments, 60,000 messages, 1,250,000 events beside the `ask.opened` event every ask is written with, and a vector for half the issues and for one window of each of half the documents, asks, comments and messages
— and the same shape times the scale at any other.
It is deterministic: one fixed base time, one fixed random seed, and block ids from a counter each version's render holds, b1, b2, … in document order (`renderVersion`, `pmdoc.ParseWithBlockIDs`), so two runs at one scale write the same rows and a reading taken before a change and one taken after it read the same data.
The text is drawn from a Zipf list of 20,000 words, so the `tsvector` columns carry real lexemes at known frequencies.
An issue is embedded whole, through its own `embeddings` row, and a document, an ask, a comment and a message are embedded in windows of their blocks (`document_block`, `ask_part`, `comment_block` and `message_block` rows; Search, below), with no row of their own kind since migrations `20261102233626` to `20261102233629`.
So the seed gives a vector to every other issue in plan order and, for every other document, ask, comment and message in plan order, to its first window by id, which it reads back after writing the windows (`refs.WriteDocumentWindows`, `refs.WriteItemWindows`); an owner with no window gets none.
That is about 285,000 vectors at `--scale 1`, the count the rule before windows gave (a vector for half the rows of each kind), and every window arm of meaning search has rows to read.

```sh
cd packages/envoy
go run ./cmd/dispatch-seed --database-url <url> [--scale <f>] [--no-migrate]
```

`--database-url` is required.
`--scale` defaults to 1 and multiplies every row count, keeping the proportions and the text sizes;
`--scale 0.01` is about 200 issues.
The command migrates the database itself with `store.Migrate`, as the other subcommands do, and never by booting a server, whose background loops would write to the data set it is building;
`--no-migrate` skips that step for a database somebody else migrated from another commit, which is what a before-and-after measurement across two commits needs.
Seed replies inherit their parent's owner and ask thread.
The writer stores the comment each reply answers when `comments.answers` is present, and can seed the schema before that column with `--no-migrate`.
It refuses a database that already holds a `projects` or an `issues` row, naming what it found:
it writes fixed keys, so a second run over the same rows would fail halfway through.

It calls the server's own indexers over what it writes
— `refs.PlanBlocks` for each document's latest version, `refs.IndexItem` for each comment's and message's blocks, `refs.PlanAskParts` for each ask's parts (its question, its options and the answer it holds), the two plans run by the seed's own transaction as a batch of their own (`store.RunWrite`), since it joins no write phase of the server's
— and then settles the state those writes leave owed, so a Dispatch server started on the seeded database rewrites none of it:
the block index, the item blocks, the task counts, the reference excerpts, the event publication, the `document_search` fill's record (`store.Store.FillDocumentSearch`, the server's own pass) and the search table are all already done (the seed drains `search_items_queue` with the worker's own batch, `store.Store.DrainSearchItemsQueue`, where the schema holds that queue), and the per-owner `last_seq` counters match the seeded events, so the first comment, ask, message, upload or title edit written to a seeded issue does not fail the unique `(issue_key, seq)`.
A server's first boot still runs, from their start, the boot passes the seed does not settle, and none of them writes a `document_search` or search table row: among them the `session_titles` fill, the decisions step's first phase, the embeddings `project_key` fill, the keyword fill, the text tree fill, the refs forms index and the coverage counts fill.
Every ask is written with its `ask.opened` event, in the ask's own transaction as the create route writes it, because every read of an ask resolves that event (`events.OpenedEventIDs`) and fails the whole request when the ask has none, which would answer 500 on the ask lists, the ask read, the Inbox and an issue's `open_asks`.
Some of the `issue.updated` events of each issue record its status moves, each with the payload that the status write of Dispatch gives that event: the issue with its new `status`, and a `changed` list that names `status`.
The newest move of an issue is into the status that the issue is in now, so the second fault of `GET /api/v1/priorities` and the listing with `?moved=true` read real moves, and the report counts the moves and the moves into `backlog` or `icebox`, which are the rows of `events_backlog_moves`.
The other filler events take types the keyword fill passes over (`child.added`, `child.status`, `comment.resolved`, `message.accepted` and `artifact.version.created`), and the seed person's filler messages on a document or a project carry an id of their own, so the keyword fill (`textversions.Run`) reads a seeded log to its newest event rather than stopping at the first payload it cannot read.
It ends with one full `search_term_stats` build for every project, so no measured related-terms pass is a first-use full build, and with `vacuum (analyze)`, not `analyze`:
a freshly loaded table has no all-visible pages, so the planner avoids an index-only scan on it however good the statistics are.

That build is the one the database's own schema carries, read once from the catalogue rather than by running a build and catching its error, which could not tell a missing column from a real failure:
a database holding `search_term_totals.snapshot` (migration `20261101182515_search_term_totals_snapshot`) is built by the server's own pass (`api.RefreshEverySearchTermStats`, which the command's `buildEverySearchTermStats` calls), so the row carries the snapshot that makes the first measured pass a step pass;
a database migrated from an older commit, which is what `--no-migrate` seeds for the "before" side of a two-commit measurement, is built by that release's four statements, which write `items` and `refreshed_at` alone.
Either way the step fails the command when it built fewer projects than the seed wrote.

The seed also delivers the words of a person to agent sessions, so the agents' answers read (`GET /api/v1/agents/{session_id}/answers`, `sessionanswers.List`) has items to list.
A delivery is an event of one of the five types that this read lists: `ask.answered`, `comment.created`, `message.created`, `message.answered`, and `ask.resolved` for a decline.
The seed's person writes each delivery, on the comment, message or ask that it carries, at the time of that item.
Each payload has the shape that Dispatch's own writer gives an event of that type.
When a delivery answers or declines an ask, the row of the ask holds the same answer or decline.
Its `published_destinations` holds the topic of its owner and then the topics of one to three sessions, in the order that the outbox records them.

Each delivery is already published, so the outbox has no work to do.
The seed writes no `comment_deliveries` or `message_deliveries` row.
At `--scale 1`, about 2,000 deliveries are in the last 72 hours of the seeded year, and they go to 400 sessions.
One more session, the old one, gets 20 of them, and 10,000 more in the 60 days that end a week before the seeded year ends.
The answers window has one rule, `answerswindow.StartQuery` in `internal/dispatch/answerswindow`, which the seed's report, the seed's test and the measurements all read: the window starts 72 hours before the newest `created_at` of a person's event of the five types whose destinations name a session.
The seed dates every row in its own year, so a measurement reads that start from the database and binds it as `since`, and never binds `now()` less 72 hours.

The command prints every table's row count;
every figure the sizes are stated as a distribution rather than a count (the issues per project, the parent chain depths, the issues with three or more blockers, the documents with 28 versions, the markdown size bands, the anchored comments and asks, the open asks, the root messages, the events with a session actor, the rows with an embedding by kind, the owners of each window kind that hold an embedded window, and the edges of `graph_edges` by kind);
a rare, a medium and a common word with the number of documents each is in, measured rather than assumed;
and the subjects a measurement binds — the largest project, the heavily linked issue, the deepest parent chain, the document carrying anchored comments and a table-row anchor, the head of the longest mention chain, one of the large documents, the session ids for the agent activity read, the `model` value on every vector and the row whose embedding is the query vector to bind.
It also prints the number of person events of each type that the seed delivered to sessions.
For the answers read, it prints the start of the window and three sessions, each with its deliveries in the window and before it.
The first session is the old one, which has the most deliveries before the window.
Of the other sessions, the second has the most deliveries in the window, and the third has the fewest there, but at least one.
When two sessions have the same count, the session with the lower id is chosen.

Measurements are taken with durability on and memory pinned, and every number is recorded beside those settings:
`fsync=on`, `synchronous_commit=on`, `full_page_writes=on`, and a `shared_buffers`, `maintenance_work_mem` and `effective_cache_size` the run names.
A cluster with the write settings off leaves no page all-visible, and a small `shared_buffers` decides a share-of-plan reading on its own.
A full run at `--scale 1` takes about an hour and twenty minutes and leaves a database of about 14 GB.

**What the seeded documents do not carry.**
The seed writes `artifact_versions`, the block index and the reference rows, and it does not build the ygo document state that a version written through the API carries.
Two things follow, and a measurement has to work around both:
an upload over a seeded document (`POST /api/v1/issues/{key}/artifacts` under its name) answers `404`, where an upload over a document the API itself made answers `201`;
and `GET /api/v1/issues/{key}/artifacts/{slug}/text` answers an empty markdown for one, however large its latest version is.
`dispatch census` and every statement this tool exists to measure read the rows and are unaffected.
A write-route measurement therefore creates its own document through the API on the seeded database and writes over that;
the triggers a version insert fires, which is what such a measurement is about, do not depend on who wrote the document's earlier versions.

## Running locally

Run `bun run dispatch:local` at the repository root.
It builds this server from the tree, runs it in cookie identity with the dev sign-in route, on a seeded database, and prints the URL that opens the dashboard signed in;
`packages/dispatch/README.md` ("Local instance") documents it.

The default listen address is `:8766`.
Set `DISPATCH_LISTEN_HOST` and `DISPATCH_PORT` to change it; `DISPATCH_LISTEN_HOST` may be an IPv6 literal with or without brackets (`::1` or `[::1]`).
A bad `DISPATCH_PORT` refuses the boot before anything connects, and an address the server cannot bind ends the process with exit status 1.

A test harness that holds the port instead hands the server a listening TCP socket it opened on port 0, so no other program can take the port the kernel chose before the server serves on it:
`DISPATCH_LISTEN_FD` is the descriptor number the server inherits it as.
The server then binds nothing.
It serves on that socket, and `DISPATCH_LISTEN_HOST` and `DISPATCH_PORT`, when set and not empty, must name the socket's address (`DISPATCH_PORT=0` never does).
A descriptor that is not a listening TCP socket, or a setting that names another address, refuses the boot, and nothing is bound in its place.
`DISPATCH_SERVER_URL` is not derived from the socket.
Either way the server logs the address it serves on once it serves, as `dispatch: listening addr=<host:port> since_start_ms=<n>`, the milliseconds since the process started, which a reader times the counts loop's fill and recount against (Search, below).

### Profiling

Set `DISPATCH_PPROF_PORT` to a port to serve the Go profiler (`net/http/pprof`) on `127.0.0.1:<port>`, on a mux of its own, apart from the server's routes.
It binds the loopback address only, so nothing outside the pod reaches it; unset or empty, nothing listens.
`0` serves it on a port the kernel chooses, which the server logs as `dispatch: pprof listening addr=127.0.0.1:<port>`: a test harness asks for that, since a port it picked and let go of is any program's to take before the server binds it.
Any other value that is not a port 1-65535, or a port already taken, refuses startup naming the variable.
The profiler binds before anything connects, so a slow boot can be profiled too.
The listener closes at once when the process is told to stop, cutting off a profile in flight, so it never delays the shutdown (and the shutdown's own drain cannot be profiled).
A `gcp:Dispatch` deployment turns it on with the component's `pprofPort` input (`packages/envoy/infra/README.md`), which sets the variable on the `envoy-dispatch` container;
setting it by hand on the Deployment rolls the pods and is reverted by the next update.
To take a 30-second CPU profile of a pod:

```sh
kubectl port-forward <pod> <port>:<port>
go tool pprof -seconds 30 http://127.0.0.1:<port>/debug/pprof/profile
```

`/debug/pprof/` lists the other profiles (`heap`, `goroutine`, `allocs`, `threadcreate`, `trace`).
`mutex` and `block` are listed too but record nothing: Dispatch sets no mutex or block sampling rate.

The same port serves the process's `expvar` variables at `/debug/vars` (Go's `cmdline` and `memstats` among them), and `dispatch_rooms`, the document rooms' figures, computed afresh on each read with no database query (`docs.Service.RoomFigures`):

```sh
curl -s http://127.0.0.1:<port>/debug/vars | jq .dispatch_rooms
```

- `resident_rooms`: the rooms held in memory, which with the rooms sockets being admitted reserved are what `DISPATCH_MAX_LIVE_ROOMS` caps.

- `room_records`: the room records the document service keeps.

- `connections`: the browsers connected to rooms and the sockets being admitted to one, the count `DISPATCH_MAX_DOC_CONNECTIONS` caps.

- `pending_updates`: the browser updates the rooms' persistence has yet to take.

- `pending_update_bytes`: the bytes of the updates the rooms' queues hold.

- `durable_appends`: the updates whose append has not landed.

- `append_batches`: the append transactions of browser updates committed since the process started, an update stored alone included.

- `appended_updates`: the browser updates those transactions stored.

- `append_round_trips`: the round trips those transactions sent from the document's lock to its release, failed ones included.

- `batch_sizes`: how many committed batches stored how many updates, by bucket (`1`, `2`, `3-4`, … `129-256`).

- `pools.room_appends`, `pools.rooms`: each pool's connections held (`acquired`) and idle (`idle`), the acquires that found no idle connection (`empty_acquires`), and the time acquires waited in all (`acquire_duration_ns`); zeros for a pool not opened yet.

- `read_cache`: the cold reads' cache's weight in bytes (`bytes`), its entries (`entries`) and its budget (`budget`).

- `preloads`: the cold sockets' loaded states waiting for their room's load.

- `resident_bytes`: the encoded bytes the resident rooms took, each load and every update since: loaded state only.
  It leaves out the updates a room parks after it loaded, while they wait for an edit it has not received;
  parked rows already stored are part of the history a load decodes, so they count.
  ygo bounds those per room by `MaxPendingItems`, which Dispatch sets to `maxUpdateItems` (1<<20, `internal/dispatch/docs/service.go` `New`):
  a count of parked items and, separately, of parked delete ranges, not bytes.

- `settlement_wakeups`: the wakes of the waits for a room's appends.

## The live socket behind a proxy

A page's live updates ride one WebSocket per tab, `GET /ws/live`, over HTTP/1.1.
A browser pools WebSockets apart from its six HTTP connections per host, so a socket that stays open for its whole age never holds one of the slots ordinary requests need (`docs/solutions/dispatch-web/a-never-ending-http-request-from-a-browser-page-pins-chromes-six-connections-once-its-cert-verifier-updates-INFRA-258.md`).
That holds only while the front proxy the browser reaches (the load balancer or ingress) does not advertise HTTP/2 extended CONNECT (RFC 8441, `SETTINGS_ENABLE_CONNECT_PROTOCOL`).
A browser that sees it runs the live socket as a stream of its HTTP/2 session instead, a session the browser marks going away stays open while that stream lasts, and the INFRA-258 hang can return.
`bun scripts/e2e/lib/h2-settings.ts https://<dispatch>` checks it:
it prints the HTTP/2 SETTINGS the proxy sends as one JSON line, and exits 1 when they advertise extended CONNECT, 0 when they do not or the proxy negotiates no HTTP/2, and 2 when it gets no answer (`scripts/e2e/README.md`).
Run it after any change to the proxy.

## Checking a deploy

After a deploy, check through the front proxy that the live socket, the keyed write path and the two keyed sends work.
Run the commands from a checkout of this repository with `bun install` run, each against `https://<dispatch>`, the deployment's dashboard origin, and the two sends from a browser signed in to it.
`<token file>` holds an agent token (the shared one, or a personal `dsp_` token from Settings → Agent tokens), and `<scratch issue>` is the key of an issue the checks may leave comments on.

1. `bun scripts/e2e/lib/h2-settings.ts https://<dispatch>/` exits 0: the proxy does not advertise extended CONNECT (the section above).

2. `curl -s https://<dispatch>/healthz` prints a body with `"idempotency_keys":true`: this build judges `Idempotency-Key` (Keyed writes, below).
   The field is a fact of the build, so a `503` for a database or NATS that is down carries it too;
   a body without it is a Dispatch that would make a retried write twice, and the `dispatch` command sends a failed write again under its key and asks nothing first, so that build must not serve.

3. `bun scripts/e2e/lib/dispatch-keyed-comment.ts --url https://<dispatch> --bearer-file <token file> --issue <scratch issue>` posts one comment twice under one `Idempotency-Key`, as a page whose first answer was lost asks again.
   It passes when the repeat is Dispatch's stored answer and the issue holds the comment once:
   it prints `{"post":2,…,"replayed":"?1","status":201}`, `{"comments_with_body":1}` and `{"ok":true}`, and exits 0 (`scripts/e2e/README.md` lists every line and failure).

4. The same command with `--cli` has this checkout's `dispatch comment` post it, through a proxy on `127.0.0.1` that hands the command a gateway's `502` page in place of Dispatch's answer to its first POST, so the command asks again under its own key.
   It passes when it prints two `proxy` lines for that POST under one `key`, the first `"answered":502` and the second `"replayed":"?1"`, then `{"cli":{"code":0,…,"stdout":"Posted comment <id>"}}`, `{"comments_with_body":1}` and `{"ok":true}`, and exits 0.

5. A page opened while a write commits shows it (INFRA-292).
   Save the `Cookie` request header a browser signed in to the deployment sends (the developer tools' Network panel, any request to `https://<dispatch>`) to `<cookie file>`, and run `bun scripts/e2e/lib/dispatch-live-events.ts --url https://<dispatch> --cookie-file <cookie file> --from-whoami --subscribe-after 30 --until <marker> --timeout 120`.
   It reads `GET /auth/whoami` as you, prints `{"whoami":{"event_head":"<id>","login":"<you>"}}` and `{"subscribing_in":30}`, and only then opens `/ws/live` from that `event_head`, as a page resumes its first subscription.
   Inside those 30 seconds, comment on `<scratch issue>` with `<marker>` in the body: the comment commits after whoami answered and before the socket opens.
   It passes when it prints the comment's `{"event": …}` line and exits 0; it exits 1 when the 120 seconds end first.
   Delete `<cookie file>` afterwards: it signs in as you.

6. `bun scripts/e2e/lib/dispatch-live-events.ts --url https://<dispatch> --bearer-file <token file> --until <marker> --timeout 4200` holds one `events` subscription on `GET /ws/live` for up to 70 minutes, longer than the 30 to 60 minutes a socket lives, under the bearer the file holds.
   It prints one JSON line per frame: `{"event": …}` for each event, `{"close": <code>, "reason": "…"}` when the socket closes, `{"resubscribed": "<id>"}` when it opens the next socket and resumes after the newest event it holds, and `{"duplicate": "<id>"}` for an event it already printed.
   Once a `{"close":4001,"reason":"max age"}` line and the `resubscribed` line after it have printed, comment on any issue with `<marker>` in the body:
   the probe exits 0 when that event arrives on the new socket, and 1 when the 70 minutes end first (2 is a usage error).

7. A send across a reload: on the Agents page, open a live agent's row, set the browser offline (the developer tools' Network panel), send a message, and reload the tab, confirming the browser's prompt to leave.
   Within five minutes set the browser online and open the Agents page again in the same tab.
   The message lands: the row shows it once and the agent receives it once.

8. A broadcast across an outage: tick two live agents, set the browser offline and press Send.
   After 30 seconds the send's row reads `Still sending to 2 agents — Dispatch has not confirmed it
   yet. It keeps trying, and the broadcast is made once.` with **Stop trying**.
   Set the browser online: the page opens the broadcast, which lists each agent once with one delivery.

## Running more than one process

Two `envoy-dispatch` processes serve one Postgres and one NATS, so a release rolls instead of taking Dispatch away from everyone while it deploys.
A rolling update is supported, under two preconditions; the server checks the first itself.

**Every process is given the same `DISPATCH_SIGNING_KEY`.**
A session cookie, or the sign-in's state cookie, minted by one process is presented to whichever process the next request reaches, and every stored refresh token is sealed under a key derived from the current key (Identity, above).
Unset, each process mints a key of its own in its own data directory (`cmd/dispatch/main.go`, `auth.LoadOrCreateSigningKey`), which no other process holds.
The server refuses that through the registry of live server processes (`internal/dispatch/processes`, migration `0135`):
once a process has bound its port, and before it serves, it registers the fingerprint of each of its keys (none reveals its key), and it refuses to start, logging `msg="dispatch: register this server process"` at ERROR with an error that names the other process and the rotation steps, and exiting 1, when a live process's key set does not share its own both ways:
the other's current key among its keys, and its current key among the other's.
The refusal stands only beside a process that stays live:
refused, a process logs at WARN which live process refuses it and waits up to the [registry's admission limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) for that process to stop heartbeating, trying again at each [heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), before it exits 1, serving nothing meanwhile (a SIGTERM or Ctrl-C during the wait is a clean stop:
the process logs `msg="dispatch: stopped while
waiting for admission to the registry of live server processes"` at INFO and exits 0).
So a restart after a kill, whose dead process's row still counts as live, starts once that row lapses, while a live process, heartbeating at the [registry's heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), keeps refusing.
`DISPATCH_TEST_PROCESS_HEARTBEAT` replaces the [default heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) for an end-to-end test, the live window staying three beats of it, and a deployment never sets it.
A process with a minted key therefore refuses beside any live process, and a process refuses beside it;
processes that share one data directory share its key and start.
A pod rolled with a changed secret beside pods that hold only the old key refuses the same way, so the roll stalls on the new pod while the old ones keep serving.
Each step of a rotation (Identity, above) passes the check beside processes still on the step before.
A process whose heartbeat lapsed (frozen, or cut from the database, for longer than the live window) or whose row was pruned drops out of the registry while it runs, so a process started meanwhile is checked without it;
the first one checks its keys again before it counts as live once more, and beside a live process whose keys it does not share it logs `msg="dispatch: this server process no longer shares its signing keys with a live server process"` at ERROR, stops serving as a SIGTERM stops it (the listener closes at once, the requests in flight are answered, its row is deleted), and exits 1.

**Every release keeps the build before it working** (Two builds at once, below):
a rolling update runs the old build and the new build against one database and one NATS at once, and the page and the `dispatch` command of either build reach either process.
A release is an exception to it only where this document says so, and each exception is named here or in the section that owns it.
Each crossing before this rule is named where it happened rather than counted here:
the migrations the Database migrations section below marks as deployed with no server of the earlier release running, which a deployment still on a release before them crosses with Dispatch stopped;
the release that introduced the process registry (`server.started`, below), deployed with no process of the release before it serving beside it;
and the release that moves live updates to `/ws/live` and keys every write (INFRA-258, immediately below), which deploys with no server of the earlier release running because of its API.
An exception still to come rather than past is named where it belongs too: an upgrade of ygo that changes its update encoding (Two builds at once, Stored documents, below), which no build can roll through because the build that cannot read the new encoding is already serving when it arrives.
Turning `DISPATCH_PARENT_STATUS_RULE` on is a crossing of its own, which a setting makes rather than a release (below).

**A build keeps the earlier build's requests answerable while both serve** (Two builds at once, below, states this surface by surface).
A route either build serves answers a body either build sends: a member one build does not declare is ignored rather than refused, so a request still does what it asks for, and a member whose loss would change what a request does ships as a route of its own instead.
A route is added freely and removed only in the release after the one that stops calling it, and a page or command that reaches a build without a route it wants is answered `404 NOT_FOUND` with `no route for <METHOD> <path>`, which it retries so that the next attempt can reach the other build.
So the two surfaces a client crosses a roll on, the body it sends and the route it sends it to, are the earlier build's as much as this one's for the length of the roll.

**The release that moves live updates to `/ws/live` and keys every write (INFRA-258) deploys with no server of the earlier release running**, because of its API rather than its schema.
An earlier server ignores the `Idempotency-Key` header and keeps no key, so while both serve one database a write can run twice:
one an earlier server ran whose answer was lost is run again by its retry on a new server, which holds no key for it, and a retry of one a new server ran runs again on an earlier one.
The page and the `dispatch` command both retry a write whose answer was lost, under its key, and ask nothing first.
Stop the earlier release, or scale it to zero, before this one serves:
a Kubernetes Deployment's `strategy: Recreate`, which `envoy-infra:gcp:Dispatch` uses at its default one replica;
a deployment running more than one replica, which rolls, is scaled to zero first, as for `0117` (Database migrations, below).
The compose auto-deployer stops the old container before it starts the new one.
Releases after this one roll again.
A rollback to an earlier release brings the same hazard back, the other way:
a tab still open, and every `dispatch` client, which sends a failed write again under its key and asks nothing first, retry a write whose answer was lost against the earlier server, which runs it again.
Fix forward instead; if you must roll back, stop this release first, knowing a write in flight at that moment may land twice.
A rollback to a build whose keyed layer passes a caller it cannot resolve on to the handler, rather than answering that caller itself, brings the double write back too, for every `dispatch` client that sends a failed write again with no `/healthz` read (`packages/envoy-client/README.md`), for as long as that build serves:
that build can run a keyed write with no key, so a write whose answer was lost, sent again under its key, can land twice.
Once a deployment's sessions run such a client, do not roll Dispatch back past `b1c42d1d7d` (the first build whose keyed layer answers that caller itself, cybermonklabs/legion#4350); fix forward instead.
Once `0141_drop_broadcast_idempotency_keys` has applied, a rollback past this release also loses broadcasts:
the earlier build's broadcast send reads and writes the table `0141` drops, so every broadcast send fails while the rest of that build keeps working.
A tab opened before the deploy needs a reload:
`GET /api/v1/events` is gone, so it shows `Live updates unavailable`, and its broadcast body still carries `idempotency_key`, which this release refuses by name (`400 INVALID_JSON`, "idempotency_key is the Idempotency-Key header, not a body member"), so that tab sends no broadcast until it reloads.

**Turning `DISPATCH_PARENT_STATUS_RULE` on (INFRA-4731) deploys with no process of the earlier setting serving**, because of the setting rather than the schema or the API.
With the setting on, a process refuses a write that leaves a parent's status out of line with its children's (`409 PARENT_STATUS_CONFLICT`, see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), and its boot runs the one-time fix of the pairs that break that rule (below).
A process with the setting off still takes such a write after the fix ran, and the fix does not run again.
So no process of the earlier setting may serve once a process with the setting on serves, whether the deploy changes the setting or first brings an image that reads it.
Turn the setting on only when two conditions hold.
First, each Legion daemon that writes to this Dispatch runs the releases with the daemon's side of the rule, which send the options of `POST /api/v1/issues/{key}/status-change`.
Second, each project's instructions retry a failed root architect with a status write of `todo` alone, not `backlog` and then `todo`, and that project's daemon and controller have read them.
The rule refuses that `backlog` while an issue under the root is in work.
Stop every process of the earlier setting, or scale it to zero, before a process with the setting on serves.
At its default one replica, `envoy-infra:gcp:Dispatch` does that with a Kubernetes Deployment's `strategy: Recreate`, which stops the old pod before the new one starts (its input `parentStatusRule`, `packages/envoy/infra/README.md`).
A deployment that runs more than one replica rolls, so scale it to zero first, as for INFRA-258 above.

**The release that stores a message for a stopped session (INFRA-626) rolls, so for the length of the update an earlier server and a new server both take a model or thinking switch.**
A switch is the live view's one-line `/model <value>` or `/effort <value>` message, and a new server sends it with `connected_only` whatever its request says when it is a person's own Send or Aside, not one an agent wrote for them, on no issue and no broadcast's copy, the shape the session runs as its own turn (`isSessionSwitch`, `api/messages.go`), so a stopped session refuses it and its attempt records `the session is stopped`:
stored for a stopped session, the line would change that session's model at an unknown later time.
Every other message whose body is such a line - an issue message, a mention, a broadcast copy, a BTW, a session's message, one an agent wrote for its person - reaches the session as a card and changes no model, so a new server queues it for a stopped session like any other message.
A tab opened before the deploy sends the switch without `connected_only`, and a new server holds it to a running session by that rule all the same, so that tab needs no reload for it.
An earlier server that takes the same switch, until the update ends or for good after a rollback, sends it as that release always did:
its registry read does not find a session the listener knows only by its record, so it fails that attempt `no live session`, and it sends the switch to a session whose registry entry still stands, for which the listener stores it if that session's process has gone, as it did before this release.
A tab opened after the deploy sends `connected_only`, which an earlier server ignores, as `decodeJSON` ignores every member a route does not declare (it logs the member and decodes the rest).
So that earlier server sends the switch as that release always did (above), and the page shows no refusal.
After a rollback every press is sent that way until the deployment moves forward again.
An earlier server's delivery sweep resumes an attempt without the flag, since that build does not read the column, so it can send a switch attempt a new server left pending the way the earlier release sends one (above).
That takes a new server killed mid-send, whose drain therefore never settles the attempt, while an earlier server still serves, in a rolling update or a rollback.
The earlier server's sweep can then send that attempt once its claim lapses, one to two minutes after the kill (`model.DeliveryClaimLapse`, and the sweep's one pass a minute), unless a new server's sweep takes it first and sends it with the flag.

What the two processes share, and what each keeps to itself:

- One process publishes the events outbox at a time.
  Each process's outbox reads and sends events only while it holds the publisher hold `dispatch-outbox` (`duty.Hold`, migration `20261101143201_duty_holds`), renewed every second on the outbox's own pool, and stands by while the other holds it;
  `/healthz` says which (`outbox_publisher`).
  A holder that stops sends nothing more, records what NATS already answered, releases the rest of each batch in flight and then the hold, which wakes the standby at once.
  Before closing the database pool, a graceful stop waits for the outbox until the serving exit deadline (25 seconds after shutdown starts).
  If the outbox is still stopping when Dispatch gives up waiting, the warning includes that deadline.
  One that is killed is replaced once its hold lapses, six seconds after its last renewal;
  one whose NATS stays down for three seconds, or whose failed sends meet a connection that does not answer a probe, or whose expiry pass finds by a probe a connection that does not answer (a probe made two seconds after the last one that answered, or as the pass ends when the pass reports a failure or ran two seconds or longer), or whose handover of a kept copy, in a scan batch or the fallback pass, fails a read or its forward and finds by a probe a connection that does not answer, with no failed send needed for either, releases the hold too.
  One that finds its hold lost releases it as well, which stops its renewal and deletes the row only while the row still names it.
  One that is alive but whose renewal is not confirmed within four seconds of the last one that was stops publishing at that moment, and no standby may take the name while its row stands: until its release, right after the line that ends the turn, deletes the row, or until the row lapses two seconds later when that release cannot reach the database first;
  the line that ends the turn carries `stopped` and `stopped_by`, the moment it stopped bounded from below and from above rather than dated by the moment the line was written, and one value, the hold's deadline, whenever the turn ended there;
  the line that begins it (`took the publisher hold`) carries `started`, read before the process began publishing.
  A holder sends nothing once its hold's deadline has passed, a send already waiting for a connection included (`bus.Client.WindowUntil`), so one that freezes and resumes publishes nothing beside the new holder.
  Each owner's events (an issue's, a document's or a project's) keep their order per destination:
  an event goes to a session's subject, or to the owner's topic family, only after every earlier unpublished event of its owner bound there has reached it or had it refused for good (`published_destinations`, `refused_destinations`).
  A refusal is counted and logged at each scan that sends the destination: a batch that stops before the refused send's stand-in goes leaves the event to the next scan, which counts and logs the refusal again.
  The owner's topic family comes first beside that, because a session that follows the topic and is also sent the owner's events on its own subject takes both in stream order:
  no later event of the owner goes to any session's subject while an earlier one's topic send has neither reached the topic family nor been refused for good.
  So while an owner's topic family cannot be published, that owner's sends to session subjects wait too, until the retry that publishes the topic send, and a session that gets nothing from the owner may be waiting on the topic family rather than on its own subject.
  A failed send to a session's own subject holds back only that subject, and a mention's copies (the API's mention send and a fallback row) are outside this order.

- A batch does not block the next.
  The holder runs up to four side by side, each reading only owners no other batch holds in flight, so an event waiting out the five-second wait for the stream's acknowledgement of a role forward holds back its own owner's later events and nothing else;
  every other owner's events are read, sent and recorded beside it.
  An owner is settled, recorded and given back as soon as its own sends are answered rather than at its batch's end, so its next events follow at once.
  The batches run one statement at a time on the [outbox pool's connections](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), so the hold's renewal never waits behind them.

- Each event reaches each receiver once, delivered at least once.
  A holder that dies between NATS's acknowledgement and the write that records it leaves the batch to be sent again by the next holder:
  JetStream drops the repeat by its MsgId inside its 72-hour duplicate window, and a role's holder, to which the outbox forwards a role-routed event itself, drops a repeat forward by its dedupe key.
  Dispatch publishes nothing on `notifications.role.*`.

- A reader's events subscription on its live socket carries the other process's events.
  It is re-sourced from Postgres through a per-process relay on `listen dispatch_events` (migration `0107_events_notify`), so an event committed on either process reaches every open subscription with no reconnect.

- The two delivery durables keep their shape, and each delivers to one process at a time:
  the process that holds that durable's hold (`duty.Hold`, migration `20261101143201_duty_holds`, a row with an [intake lease](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) on the database's clock, renewed at the [intake hold renewal interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)).
  The other processes stand by and try for the hold at the [durable bind interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
  A process that stops hands back every message it was delivered and did not handle and releases the hold, so another process takes the durable over at once and is redelivered those messages within seconds;
  a process that dies is replaced within the [hold's lifetime](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) and one [bind interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
  A take-over recreates the durable at its ack floor on a fresh deliver subject, which fences the old holder off:
  a subscription its client sends again after a reconnect gets nothing.
  It runs whole under that durable's own Postgres consumer lease, which the reconciliation of the build before holds takes too, so no two processes change one durable at once.
  A durable bound by a build before holds, which binds by lookup and holds nothing, is left to that build until it lets go (`delivery/held_durable.go`, `heldDurable`).

- A delivery a process left behind is sent by another.
  A direct message's first attempt is written in the transaction that stores it, and a request's own send outlives a cut connection.
  An attempt a process left pending - killed between its claim and its settle, a direct message, a broadcast recipient's, a comment mention's or a Retry's alike - is sent by whichever process runs the delivery sweep next (`api/delivery_sweep.go`, `resumeOwedDeliveries`, a pass of the maintenance loop below, once a minute), once its claim is a minute old, under its own attempt number and idempotency key, so the session is handed it once.
  An attempt older than `DELIVERY_DUPLICATE_WINDOW_MS` (72 hours), past which a resend is no longer recognised as a repeat, is left for a person's Retry, and a mention attempt nothing can send - its mention gone, its document gone - is settled `failed` with that cause instead.
  When the listener refuses a role-marked message or comment mention with `404 role_not_kept`, it kept nothing.
  Dispatch releases the claim and leaves the attempt pending (`awaitRoleHolder`, `awaitMentionRoleHolder`).
  The delivery sweep retries the original attempt.
  Later copies on the role's kept lane can reach the new holder first.
  Separate retries can also arrive out of order.
  If the listener still refuses after an hour from the attempt's creation, Dispatch records it as `failed` with the listener's reason.

- A send waits out a listener take-over.
  While the active Envoy listener pod is replaced, its successor refuses connections, answers 502, 503 or 504, or does not hold the session yet;
  a send that meets one of those (or a receipt timeout, a 503 coded `maybe_stored`, whose publish the stream never acknowledged, or any other outage status: a 408 from a proxy in front of the listener, a 429, a 5xx but the listener's own 500, which it answers for a record it cannot decode) is tried again under the attempt it holds and the same idempotency key, renewing its claim before each try, for up to 12 seconds from its first try, and only then settles `failed` (`api/envoy_resolve.go`, `listenerTakeoverWindow`).
  A request that sends during a take-over answers up to 12 seconds later, and a mention of a session that is really gone reads `failed: no live session` about 12 seconds after it was made.
  A targeted message to such a session is queued instead at that moment:
  when neither the listener's registry nor its known-session store holds the session, Dispatch publishes the message on the session's own subject, `notifications.agent.<session>`, under the dedupe key the listener's send would have used, and records the attempt `queued` (`api/message_queue_publish.go`).
  The listener finds no record of the session, waits once for its agent wait (`ENVOY_UNPLACEABLE_RETRY_WINDOW`) and then reports the agent wake, and the session reads the copy when it registers again under its id within the stream's 72 hours.
  A process with no NATS (`DISPATCH_NATS_DISABLED=1` without test hooks), a failed publish, a role target, a send whose request set `connected_only`, and a model or thinking switch, which is sent `connected_only` whatever its request says, still settle `failed`.
  A process killed during the wait leaves the attempt to the delivery sweep.

- Times that one process writes and another compares come from the database's clock, never a host's:
  an issue's `claimed_at`, an ask's answer time (the answer route's and a carried approval's, the `created_at` of the `ask.answered` event beside it) and the "snooze must be in the future" check, as the delivery claims' lease, the route roster's age and the GitHub rate limits are.

- Route status and the agents list come from one stored listener answer.
  Every issue read judges its `route_status` against the `route_roster` row (migration `0159`), the listener's last live-session list, and `GET /api/v1/agents` lists that row's sessions, so both processes read a route the same way, list the same agents, and a `route_status` page read on either is cut from the same answer.
  A process that finds the row older than five seconds by the database's clock asks the listener once, however many of its reads wait, and stores the answer, unless the other process stored one from a later call;
  a listener that did not answer is stored too, so every process reads `unknown` and answers the agents list `503 ENVOY_UNAVAILABLE` for the next five seconds together (`api/issue_route_status.go`).
  A refresh of the answer between two page reads can still move issues across a page boundary, as any change does under offset paging.

- GitHub's rate limits hold every process.
  GitHub budgets the App and each installation, not a process, and warns that requests sent while limited may get the integration banned, so a limit one process meets is recorded in `github_rate_limits` (migration `0160`) and every process reads it before it sends GitHub anything (`githubapp.Client.request`, `githubapp/ratelimit`).
  Scope `app` holds the calls the App JWT signs (installation lookups, token mints, the webhook delivery endpoints) and `installation:<id>` the calls under that installation's token, each for the wait GitHub gave, by the database's clock.
  While one is in force a call under it fails at once with no request:
  the GitHub proxy answers `503 GITHUB_RATE_LIMITED` with `Retry-After` (see `internal/dispatch/githubapi` package documentation), a delivery intake read fails and is acknowledged as any failure is and the five-minute reconcile catches up once the limit ends, and the webhook redelivery sweep stops (Webhook redelivery, above).
  A database that cannot be read or written leaves each process to GitHub's own answers, with a log line.
  Installation tokens stay in each process:
  GitHub budgets the installation, not the token, and storing tokens would put live credentials in Postgres and its backups.
  A repository's installation is remembered for ten minutes, so every process finds an App moved to another installation within that.

- No leased background loop runs a pass beside another process's pass of the same loop.
  Each pass takes a named session-level advisory lease for its length (`duty.Exclusive`), so a process whose attempt lands inside another's pass finds it held and logs a skip.
  The thirteen timer loops — the delivery reconcile, the architecture import, the webhook redelivery sweep, the CI reconcile pass (lease `ci-reconcile`, beside the redelivery sweep in what it recovers), the hourly document compaction sweep (lease `document-compaction`, first tick at start, with or without NATS), the block index reconciliation, the reference forms drain (lease `refs-forms`, at the block index's pace on a loop of its own), the term-statistics refresh, the repair of closed and reopened issues' asks, the keyed writes' maintenance sweep (lease `suggestion-outcomes`), the document settlement resumption, the prune of the registry of live server processes and the display tree fill (`texttreefill`, lease `text-tree-fill`)
  — also record each pass in `duty_passes` (migration `0115`), in a row per lease and period, so a process whose tick lands between another's passes
  — the ordinary case, since each ticker draws its phase at boot and a rolling update starts the second process minutes after the first
  — finds the period already served and logs the same skip: each runs once per period across the processes.
  A row per lease and period is what keeps two builds whose interval for one loop differs from each running on every tick after the other's pass: the processes at one period make one pass per period between them, whatever the processes at another period do.

- The three leased woken loops, the reference excerpts, the edit notices and the Legion facts (lease `legion-facts`), take their lease with no period:
  a process that finds it held tries again until a pass of its own runs, since the other process's pass may have read before the change that woke this one.
  The suggestion outcome sweep takes no lease at all:
  each of its pages holds the `suggestion_outcome_cursor` row `for update`, which serialises two processes by itself (Background loops, below).
  The settlement resumption is leased because a settlement reads the store under the document's lock whichever process runs it, so one process per minute arms every owed settlement.

- The embeddings `project_key` fill (lease `embeddings-project-key-fill`, `api.RunEmbeddingProjectKeyFill`) is leased and is no loop of a cadence: it is one pass of one to two hours that labels the rows stored before migration `20261109120000`, started once at boot, and it takes its lease with no period because the cursor row of `20261109120100` says when there is nothing left to do, so the process of a roll that finds the lease held logs the skip and fills nothing.
  That process then tries for the lease again every five minutes until that cursor row reads done, so a holder killed mid-pass costs the labelling one wait rather than lasting until something next boots, and each process's goroutine and its lease-pool connection go back for good once the rows are labelled.
  The search items fill (lease `search-items-fill`, `api.RunSearchItemsFill`, Search below) is leased the same way and for the same reason: it is one pass that writes the row of every searchable item stored before migration `20261201082432`'s triggers, and the record of `search_items_fill` says when it is done.
  Twenty-five names are leased in all: the sixteen leased loops of the two items above, the CI reconcile among them, the CI verify loop (`ci-verify`, taken only by a verify pass that lists a request to answer), one per durable for its intake's take-over (the two delivery durables and the Legion state intake's `legion-state-events`), the two fills, the boot's one-time parent status fix (lease `parent-status-fix`, `api.RunParentStatusFixAtBoot`), the merge window reconcile (lease `merge-window-reconcile`, Merge window, above) and the merge window's evaluator (lease `merge-window`, The `merge-window` check run, above), and the [lease pool](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) holds a connection for each of those callers, for each of the six callers of the three intakes' holds and for each of the two callers of the keyword fill's hold (`store.LeasePoolSize`'s comment in `internal/dispatch/store/pool.go` lists the names; every caller reserves its connection by name at boot and `store.LeaseCallers.Complete` refuses to serve unless the reservations are exactly the pool's size).
  The delivery live hub, the event-stream relay, the process's shared listener connection, with the document rooms' room sync and the woken loops' wakes on it, the document rooms' timers and the GitHub rate reading stay per-process by design (below), the embedding queue and the task progress reconciliation claim their own work, the outbox publishes under its hold (above), and the keyword fill writes under a hold of its own (Background loops, below);
  the embedding queue's coverage pass runs in every process with no lease, each of its steps safe beside another process's, and only the processes whose embedder has the one active identity embed or drop a vector (Search, below);
  the search items worker runs in every process with no lease, since each of its batches takes the one transaction lock every writer of `search_items` takes (Background loops, below);
  `cmd/dispatch/main.go` says at the call site which loop is which and why.

- The parent status fix runs once per database, at boot, before the server listens.
  With `DISPATCH_PARENT_STATUS_RULE=on`, the boot runs it after every caller of the lease pool has reserved its connection, and before it starts the events outbox, any background loop or the HTTP listener (`api.RunParentStatusFixAtBoot`, `cmd/dispatch/main.go`).
  So the process takes no write, and no loop writes, until the fix ends.
  One process takes the lease `parent-status-fix` and runs the fix: it unlinks each open issue from its `done` parent, then moves each not-started ancestor of an issue in work to `in_progress`, the highest first.
  Each change is one write through the `PATCH`'s write core with the rule on, as Dispatch's system actor (`parent-status-rule`), with a comment on the issue it changes.
  That process then writes the record of the fix, the one row of `parent_status_fix` (Database migrations, below).
  A process that finds the lease held waits for the record: it reads the record again every second, logs `msg="dispatch: the boot waits for the parent status fix, which another process runs under its lease"` at INFO every 15 seconds, and serves only once the record is there.
  A boot that finds the record runs nothing, also after the setting was off for a time, so turning the setting off and on again runs no second fix.
  A SIGTERM or Ctrl-C during the wait is a clean stop: the process logs `msg="dispatch: stopped while waiting for the parent status fix"` at INFO and exits 0.
  A change that fails ends the boot with exit 1 and no record, and the next boot plans the fix again from what stands.
  Each change and its comment commit together, so no issue is changed or commented twice.
  With the setting off, the boot reads and writes nothing for the fix, and the fix's connection of the lease pool stays reserved, so the process holds the same count of connections either way.
  Since no second fix runs, a parent and a child that came to break the rule while the setting was off still break it once the setting is on again.
  The rule judges each status change of such a child against its parent, a move within a group too (`parentStatusConflictOf`, `api/parent_status_rule.go`), so a daemon's move of the child from `in_progress` to `testing` under a `done` parent is refused with `409 PARENT_STATUS_CONFLICT`.
  Each such move is refused until a person takes the child off that parent, with `dispatch issue-update <child> --parent ""` or a move under another parent, or closes the child.
  `--unlink-children` on the parent does not do it: the option goes with a status, `done` on the closed parent is `409 ISSUE_CLOSED`, and any other status reopens the parent.

- The delivery live hub, the event-stream relay and the events outbox run in every process, each on a `LISTEN` connection of its own (`api/delivery_live_hub.go`, `api/event_stream_relay.go`, `outbox/lease.go`), and the document rooms' room sync shares the process's listener hub with the woken background loops (`docs/room_sync.go`, Background loops, above).
  Each process serves its own browser sockets - the Delivery and Pipeline pages' `GET /ws/delivery`, every SSE stream, every live document - so each needs the notifications and the recomputed views for them, and sharing them would need a cache across the processes.
  These connections count toward the [Postgres listener connection limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) per process outside the shared pool (`store.listenerConnections`):
  those three, the shared listener hub and the room sync's NOTIFY sender, the hub's and the relay's held only while something subscribes to them.

- A Delivery page configuration warning is logged once across the processes.
  Every read judges each deploy run, and a successful run holding none of `production_job_names`, or whose production job lists no step named `production_apply_step_name`, is named in the log;
  the process whose insert into `delivery_run_warnings` (migration `0161`) writes the run's row logs it, and every other process finds the row and stays quiet.
  A database that cannot record the row leaves the process to log it anyway.

- A test hook acts on every process (`DISPATCH_TEST_HOOKS=1` only, so never in a real deployment).
  A browser suite against two processes holds its page's stream, delivery socket, document and conversation viewer on whichever process the page reached, and calls a hook on whichever its request reaches.
  So each process with the hooks on listens on `dispatch_test_hooks` on a connection of its own, holding on it a session-level advisory lock keyed by that connection's backend pid, which dies with the connection;
  a hook call notifies every process, each acts on itself and acknowledges, and the call answers once every process that held a lock when it was sent has acknowledged or died, or `504 TEST_HOOK_TIMEOUT` after ten seconds naming the lock keys that never answered (`api/test_hooks_fanout.go`).
  `quiesce` therefore answers only once no process has a document open.
  A published frame larger than one notification's 8000 bytes travels in several, sent in one transaction.
  That connection is one more per process outside the shared pool, under the test hooks alone.

- The registry of live server processes is shared.
  Each process stamps its `server_processes` row at the [registry heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), on a [registry pool](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) of its own, and counts as live while that heartbeat is within the [live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) of the database's `now()`;
  it deletes its row once its HTTP drain has ended, so a draining process counts as live until its last request is answered.
  A row a process left behind (killed, its node lost) counts as live for the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) after its last heartbeat, so a process refused beside it at boot waits up to the [registry's admission limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) for it to lapse before it exits 1 (the signing key precondition, above);
  the prune loop deletes such a row 10 minutes after its last heartbeat, under the lease `server-processes`.
  A process whose heartbeat lapsed (frozen, cut from the database) or whose row was pruned checks its keys again, under the registry's lock, before it counts as live once more:
  it writes its row again, logging that it rejoined at WARN, when every live process shares its key set, and otherwise stops, after draining, and exits 1 (the signing key precondition, above).
  Operator subcommands never register.

- A sign-in started on one process completes on the other:
  its state travels in the browser's signed `dispatch_oauth_state` cookie, not in a process (Identity, above), given the same `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` on every process.

- `server.started` names the build every live process serves, once each time that build changes.
  A process that finds every live process serving one stamped, non-empty commit that is its own and that the latest row of `server_build_announcements` does not name inserts a row, with `tuple_kinds` the relation kinds its build writes as tuples of the node and tuple store (`refs.TupleKinds`, the kinds `graph_edges`' tuple arm renders);
  a process whose heartbeat lapsed is no live process, so the fleet it reads can agree on another build's commit, and it inserts nothing for that commit, which it would otherwise name with its own build's kinds;
  any process whose bus is connected publishes each row not yet published, with the event id `dispatch-server-started-<commit>-<seq>` and `started_at` the database's time of the announcement.
  Each process looks every 5 seconds, and an advisory lock keeps two from inserting or publishing at once.
  So a roll announces nothing until its last old process is gone, a restart of every process on one commit announces nothing, and a rollback to an earlier commit announces it again.
  A process whose NATS is down announces into the table and leaves the publish to one whose bus answers.
  Builds before this registry do not register:
  the first release that carries it announces as soon as its own processes agree, and a process of an earlier release that starts during that release still publishes its own start, so that release is deployed with no process of the earlier one serving beside it (production ran one pod with `Recreate` for it).

- Neither NATS nor an OIDC issuer gates the boot.
  A process whose NATS does not answer, or refuses its credential, starts and serves everything that does not need the bus, and each of its NATS clients connects in the background, retrying forever;
  the outbox publishes what was written meanwhile once the bus answers, the webhook redelivery sweep opens its KV bucket on its first pass with NATS connected, and the agent conversation relay answers `503 STREAM_UNAVAILABLE` until then.
  A sign-in issuer or service-account issuer that cannot be reached is discovered in the background (Identity, above);
  until then only what needs it answers `503`.
  `/healthz` reports each as `nats`, `signin` and `service_tokens`, and none of them fails the probe.

- Each build's dashboard assets are in the database.
  Every process publishes its web dist's assets at boot, before it listens (`internal/dispatch/dashboard`, migration `0136`), and answers a local miss under `/assets/` from there (see `internal/dispatch/routes` package documentation), so a page of one build served by one process is served its chunks by a process of another build.
  The published files include the `.br` and `.gz` copy the web build writes beside each JavaScript, CSS and SVG file of at least 1 KiB (`packages/dispatch/web/src/precompressed-assets.ts`).
  They include each chunk's source map too: every web build writes a hidden map of each chunk, the Web Workers' bundles among them, into `dist/source-maps`, outside `dist/assets` (no chunk names its map), and the publish stores each map under `source-maps/<file name>`, linked to the build as its assets are, so the prune deletes a map once no build it keeps links it, as it deletes an asset.
  A chunk that a later build leaves unchanged keeps the map stored first, and the publish logs no collision for the later build's map of it.
  No map is served from the dist: `/source-maps` and every path below it answer `404` to every caller (see `internal/dispatch/routes` package documentation), and a signed-in caller reads a map at `GET /api/v2/source-maps/{file}` (see the [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/)).
  A process that cannot publish (the database refuses the write, or the build holds a file over 8 MiB, a map among them, which CI's `bun run check:asset-sizes` in `packages/dispatch` refuses first) exits before it is ready, so a rolling update keeps the processes it would have replaced.
  A restart on a build already stored writes no bytes.
  The prune after each publish keeps every build a live server process serves and the 20 builds started most recently;
  a failed prune is logged and the boot goes on.

**Two processes share a live document session through Postgres.**
Durable convergence does not depend on it:
every edit is appended under the document's advisory lock, Yjs updates commute, and the stored history is the union of them, so no edit is lost whichever process took it.
Each process holds its own room for a document.
Postgres is the only channel between the rooms (`docs/room_sync.go`), so the message bus can be down and the rooms still sync:

- **Edits.**
  Every durable change notifies `dispatch_doc_head` (`{"r": artifact id, "v": head,
  "p": process id}`) and `dispatch_doc_changed` (the bare artifact id, which the earlier build reads) from inside the transaction that wrote it.
  Every other process that holds a room of the document reads the stored rows its room does not hold from `doc_updates` and applies them as one batch.
  The room stays open, and its browsers see the edit on the socket they already have.

- **Closes.**
  Room sync closes and reloads a room only when its stored history is replaced:
  a rebuild, a prune, a delete, or a compaction that folds rows the room has not taken in yet.
  A compaction keeps the head row, so it closes only a room that is behind at that moment.
  A browser's append that such a fold lets through closes its room at once in the same way (below).
  The service also closes a room in three other cases:
  its issue closes or reopens, the room fails and its eviction closes it (`failRoom`), or the process shuts down with an editor connected to the room.
  No other close disconnects a browser.
  After a close, the browser reconnects and syncs a reloaded room.

- **Appends from a room that is behind.**
  A browser's edit is accepted: it is stored at the head, and the room's cursor takes it in when the catch-up fills the gap.
  It is accepted too when a compaction folded the rows the room holds, because the fold keeps every item the edit builds on.
  The append that stored the edit then closes the room at once (`closeRoomOnReplacedHistory`), and its browsers reconnect to a room reloaded at the head.
  A write computed from the room's content (a settlement's repair, a live write's fork, a version's capture) still needs a room at the head (`ErrRoomBehindHead`).
  A settlement catches its room up under the document's lock and then continues.
  A version whose room is behind is rendered from the stored document (`storedTree`).

- **Cursors and presence.**
  Each process relays its rooms' awareness on `dispatch_doc_awareness` through its NOTIFY connection.
  It sends the changes of one room once per 50 ms at most, and each send carries every reader who moved within that window, at the state the room holds when it ends, so readers moving at the same moment all cross rather than the last of them:
  the relay reads each room's awareness itself (`watchRoomAwareness`) rather than taking ygo's outbound lane, which keeps one awareness blob per room.
  A room that loads for a reader, and a reader that joins a loaded room, ask the other processes for their readers' states, so a reader who opens second sees the first reader's cursor at once.
  A room forgets a client it hears nothing from for 30 seconds (`AwarenessExpiry`), so a cursor relayed from a process that stopped without a word goes away.
  A document socket may hold at most four awareness clients at once (`maxAwarenessClientsPerSocket`).
  A tab sends its own client first, and then echoes the room's other readers back on the same socket, so the other three places hold echoes:
  `@hocuspocus/provider` 2.15.3 sends every client that an awareness change touched, and applying the room's other readers makes such a change.
  The clients a frame names past the four are taken out of it before ygo applies it (`awareness_limit.go`), and a dropped echo tells the room nothing it does not hold already.
  So a tab claiming thousands of client ids neither fills a room's memory, nor shows the room's other readers thousands of cursors, nor becomes thousands of notifications.
  A socket's clients go when it does, and a client that leaves gives its entry back at once rather than two expiries later (`reclaimAwarenessSlots`), so a reader who joins after such a frame is taken in and relayed at once.
  A client's removal is relayed at the clock the relay recorded for that client, so the other processes take it rather than drop it as older than the state they hold.
  A socket whose message names neither a document nor a message type - a three-byte message as much as one that has said nothing by 512 bytes (`maxDocumentMessageHeader`) - is closed rather than read on:
  nothing this service reads looks like that.
  A room also holds about 31 MB of its clients' states (`MaxAwarenessBytesPerRoom`) and, as a last resort, `maxAwarenessClientsPerRoom` client entries - 4,000, the connections one process admits (`maxRoomConnections`, 1,000) each holding the four clients a socket may, which is the same bound another process's relayed clients passed before they crossed - so it stands above every client real readers can put in a room and refuses none of them, here or on another process.

- **Issue close and reopen.**
  Migration `20261101181500`'s trigger notifies `dispatch_issue_open_changed` when an issue's `closed_at` changes, whichever process or build wrote it.
  Every process of this build then closes its rooms of the issue's documents, and their browsers reconnect read-only or read-write as the issue now allows.
  A browser's append also reads the issue's state in its own transaction.
  The append is refused when its room took the edit more than 2 seconds (`closeMargin`) after the close committed.
  An edit that the room took before then is stored, even when its append reaches the database after the close.
  The document's next settlement saves it, whether or not the issue is closed.
  A close through `PATCH` stamps `closed_at` again after it has written the blocks of the asks it withdraws, just before its events and its commit, so the 2 seconds count from about the commit.
  An edit typed while the close's transaction runs is stored, however long the close takes to withdraw the issue's open asks.
  The `issue.closed` event takes `closed_at` from the row, so it carries the stored stamp, and so do the response and every later read.
  A close written before this change carries in its `issue.closed` the earlier stamp, from the start of the close's transaction.
  A close made through the earlier build stamps `closed_at` only at the start of its transaction, so for that close the 2 seconds count from that start.

- **Questions about a room.**
  A process asks the other members about a room on `dispatch_doc_query`, and each member answers on `dispatch_doc_answer`.
  For each question, the asker waits 500 ms at most.
  Then it continues without the members that did not answer, and logs a WARN that names them.
  An agent's write asks up to three questions, so it can wait up to 1.5 seconds in all:

  1. Before the write forks, every member that holds the room stores its updates, so the write sees what a person on another process typed.

  2. Before the commit, the lost-edit check has every member share its room's unstored updates and its connected people.
     `409 EDIT_LOST_TO_CONCURRENT_CHANGE` names the people connected on this process and on every member that answered.

  3. After the commit, every member that holds the room stores its updates again, and `lost_ops` is judged on the document at the stored head.

  A rebuild asks whether any member holds the room.
  It answers `409 DOCUMENT_LIVE` when this process holds one, or when a member that answered holds one.

- **Reads.**
  A read compares the room with the stored head.
  When the room is behind, the read takes the stored document and does not wait for the catch-up, so no read returns text older than the store.

- **Ask authors and the edit queue.**
  The author of an ask block is stored (`doc_ask_block_authors`, migration `20261101181501`), so a settlement on any process names who wrote it.
  The cap of 32 queued conditional edits of one document counts the queue of this process and of every other member (`doc_conditional_edit_queue`, migration `20261101181502`).
  Each process first queues a document's conditional edits in memory and admits them one at a time, and the admitted edits take turns.
  On each process, at most three of a document's conditional edits hold a database connection at once:
  the edit being admitted holds one for its short admission transaction, the edit whose turn it is holds its write transaction, and an edit that has just left holds one to write this process's count, which it does after it hands the turn on (`releaseConditionalEdit`).
  An edit that waits for its admission, or for its turn, holds none.

- **Which process served a socket.**
  Every answer that the document service's handler sends to a `/ws/doc/{room}` request carries `X-Dispatch-Process: <host name>`: the pod's name in production.
  That includes the `101` upgrade and the handler's `401`, `404` and `503` answers.
  A check that opens sockets through a load balancer reads it to record which process each socket reached.
  A host name the process cannot read, or one that holds bytes a header cannot carry, sends no header.
  The `400` answers sent before that handler carry no header.
  They refuse a room id or a query parameter that holds U+0000 or bytes that are not UTF-8.

The processes a question waits for are the members: the processes whose listener connection is named `dispatch-listener <process id>` in `pg_stat_activity`.
Each process makes its id when it starts.
A process that stops loses that connection, and with it its membership, so nothing has to be cleaned up.
A process of the earlier build has no such connection, so it is no member.
Room sync does not take its members from the registry of live server processes (above):
a member must be a process whose LISTEN connection is up now, since only such a process can hear a question and answer it.
The registry counts a process by its heartbeat, for the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) after the last one and through its listener's redials and its shutdown drain, so it would count processes that cannot hear, and each question would wait 500 ms on them.

While a process's listener connection redials, live sync to that process pauses.
The wait between attempts doubles from 1 second to 30 seconds, plus up to half again, so one wait can last 45 seconds (`pglisten.RedialBackoff`).
In that time its rooms do not catch up and do not receive the other processes' awareness, and it is not a member, so no question waits for it.
Reads stay fresh, because a read compares with the stored head.
Appends stay correct, because the append gate reads the head and the issue's state under the document's lock.
When the LISTEN stands again, the process catches up every room it holds and reads the issue state of each one again.

During the roll that releases this behaviour, processes of the earlier build behave as before:

- They still close a room that falls behind, and its browsers reconnect.

- They relay no awareness and apply none, so they show no other process's cursors.

- They do not listen on `dispatch_issue_open_changed`, so they do not act on a close or reopen made through this build.
  Their open rooms of the issue's documents keep the scope that their browsers connected with, unless the close or reopen writes the document.
  A close writes the resolved state of the issue's open asks into the blocks that show them, and a reopen writes them open again (`WriteIssueAskStates`).
  That write moves the document's head, so an earlier-build room of the document closes as a room that falls behind, and its browsers reconnect with the scope the issue now allows.

- They are not members, so no question waits for them.

Every change this build writes still notifies `dispatch_doc_changed`, which the earlier build reads, and an issue that the earlier build closes still closes this build's rooms through the trigger.

**Each process holds its own connections, so a second process doubles them.**
The code fixes each pool's size (`internal/dispatch/store/pool.go`) and defines `store.ConnectionsPerProcess` as the most connections a process opens, as shown in the [pool sizes and total](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).

Before the second process starts, size `max_connections` for the [connection limit for two processes (`2 * ConnectionsPerProcess`)](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) plus the connections of everything else that uses the database.
The default Postgres limit of 100 is below the limit for both processes.

**A connection is closed after its next response once it is 60 seconds old** (`maxConnAge`, `cmd/dispatch/conn_age.go`):
the server stamps each connection's accept time and answers the first request it reads at that age or later with `Connection: close`, and a request carrying an `Upgrade` header, a websocket handshake, keeps its connection.
kube-proxy and the front door spread load per connection, not per request, so while callers reuse their keep-alive connections a process that has just rolled in gets little traffic;
a closed connection makes the client open a new one, which kube-proxy spreads across every ready process.
Shutdown needs none of this: once `Server.Shutdown` begins, Go's server already writes every response with `Connection: close` and closes the connection after it.
One race remains: a client can write a request onto an idle pooled connection at the instant the server closes it.
Clients retry an idempotent request on a new connection, but a proxied `POST` can come back as a `502`.

**The server keeps an idle client connection open for 650 seconds** (`idleTimeout`, `cmd/dispatch/main.go`, which `newHTTPServer` in `cmd/dispatch/conn_age.go` sets as the server's `IdleTimeout`).
An internal Application Load Balancer keeps an idle connection to a backend for 600 seconds, a value Google fixes, and Google asks for a backend idle timeout above it ("Backend HTTP keepalive timeout" on Google's internal Application Load Balancer page).
A server that closes an idle connection first can close it at the instant the balancer sends a request on it, and that request fails with a `502`.
`TestTheServerKeepsAnIdleConnectionOpenPastTheLoadBalancersBackendKeepalive` fails when the timeout is 600 seconds or less.
`maxConnAge` does not change: it closes a connection that is 60 seconds old after its next response, and it never closes an idle one.

**A stopping process has 30 seconds from its SIGTERM** (`stopGrace`, `cmd/dispatch/shutdown.go`).
It closes its listener when the signal arrives, so it accepts no new connection after the signal, and it then answers the requests in flight and stops.
Under `envoy-infra`'s `gcp:Dispatch` the app pod also waits before the signal, and two inputs set that drain:

- `preStopSeconds`, 5 by default and at least 1, is the sleep of the `envoy-dispatch` container's `preStop` hook.
  The kubelet sends the signal only once the hook returns, so the process still answers while the pod's removal from its Service's endpoints reaches every node's proxy, the front door and any load balancer that sends to it.

- `terminationGracePeriodSeconds`, 35 by default, is the pod's grace period.
  The kubelet spends the wait and then the process's 30 seconds inside it, so the component refuses one under `preStopSeconds` plus 30, set or defaulted, naming `terminationGracePeriodSeconds`.

A load balancer that takes longer than 5 seconds to stop sending requests to a stopping pod needs a longer wait, and a grace period raised with it (`packages/envoy/infra/README.md`, "gcp:Dispatch").

### Two builds at once

A release rolls: while build N serves, build N+1 starts beside it on the same Postgres and NATS, and a page or a `dispatch` command of either build can reach a process of either build.
So for each surface the two builds share, this is what build N+1 may change while build N serves:

- **Request bodies.**
  A new member is additive and ignorable.
  A route decodes a body into the members it declares and ignores every other one (`api/server.go`, `decodeJSON`;
  the JSON upload, `jsonArtifactUpload`), and logs the ignored top-level names at debug with the route.
  So a member whose loss changes what a request does (a precondition, a guard, a member that makes the request do something else) ships as a new route, never as a new member:
  build N would ignore it and do the request without it.
  A member a route stops taking stays declared and is refused by name, so a page or command that still sends it is told rather than silently served without it:
  `primary` on the JSON upload, `idempotency_key` on a broadcast, whose key is the `Idempotency-Key` header.
  A test hook (`/_test/…`, mounted only under `DISPATCH_TEST_HOOKS`) refuses every member it does not declare (`decodeJSONTestHook`): no client of another build calls one.

- **Routes.**
  A route is added freely.
  Build N answers a route that only build N+1 serves with the JSON `404 NOT_FOUND` `no route for <METHOD> <path>`, and it answers a known path asked with a method it does not serve the same way (see `internal/dispatch/routes` package documentation).
  The page (`web/src/api/client.ts`) and the `dispatch` command (`packages/envoy-client/src/dispatch-http.ts`) send that request again, with the same body, after 1, 2 and 4 seconds, each wait jittered by a quarter:
  no handler ran, and the next attempt can reach the other build.
  After the last attempt they say that the action is not offered yet because a release is in progress.
  A route is removed only in the release after the one that stops calling it, so no page or command still serving calls a route that is gone.

- **Query values and opaque tokens** (a cursor, a `kind`, an enum value in a query): reader-first.
  The release that reads a new value or token shape ships before the release that sends or mints it.
  A reader that meets a value it does not know answers without it where it can:
  `GET /api/v1/references?kind=` answers no edges of a kind this build does not emit and lists that kind in `unknown_kinds`.

- **Socket frames.**
  A new member is additive: the delivery socket (`/ws/delivery`) ignores a member a frame does not declare (`decodeSocketClientFrame`).
  A new frame type or view kind degrades on build N, which answers it `INVALID_FRAME`:
  the page then closes the socket and reconnects with the backoff of a lost socket (`web/src/api/delivery-live.ts`), until it reaches a process that serves the frame.
  A subscribe frame's `resume` is the exception to the ignoring:
  it is the point the view restarts from, so a member the view's resume does not take is refused by name (`decodeLiveResume`) rather than dropped, which would restart the view somewhere else.

- **Response members.**
  A new member is optional to every reader: a page or command of build N+1 works when build N answers without it.
  A member is removed only once no page or command still serving reads it.

- **Stored documents.**
  Reader-first, by the schema manifest (`internal/dispatch/pmdoc/schema/blocks.json`).
  Every node, mark, typed block, attribute and enum value carries `since`, the schema version from which a build reads it, and `creatable_since`, the version from which a build creates it;
  both are 1 where the manifest names neither.
  A new element is readable one release before it is creatable, unless the page admission below gates it: `legion-envoy-v29.1.0` first declares `requirement`, `plan_task` and `check`, at manifest version 3, and this build gives them `since` 3 and `creatable_since` 3 (Generations and holds, below).
  A server-side write (an agent's edit, a settlement, an import) is bound by this build's manifest alone, so one can still add such an element during a roll; a build of this manifest at an earlier version then answers `409 DOC_NEWER_CONTENT` for that document (the release before the manifest: Generations and holds, below).
  Every write path refuses an element this build reads but may not create yet (`pmdoc`, `refuseUncreatable`), unless the document already holds it, and the editor offers only the elements it may create.
  This build reads and creates `check`'s `subject` and `program`, which manifest version 6 reads and version 7 creates.
  This build reads and creates `plan_task`'s `parent` (read from version 7, created from 8), `owner` (read from 8, created from 9) and `merges` (read from 11, created from 12).
  It reads `decision`, `reading` and `ask`'s `shaped` from manifest version 12 and creates them from version 15, so it refuses a write that adds any of those three to a document not already holding that element.
  It reads the typed block `plan_role` from version 13 and creates it from version 15, so it refuses a write that adds `plan_role` to a document not already holding it.
  It reads `check`'s `ci_repo` from version 14 and creates it from version 15, so it refuses a write that adds `ci_repo` to a document that does not already hold it.
  Manifest version 14, which adds `ci_repo`, moved the `creatable_since` of the other four from 14 to 15 (The type migrations of the block schema, below).
  An element stays readable while stored documents may hold it: no release removes a readable element from the manifest.
  A build that still meets an element it does not know answers `409 DOC_NEWER_CONTENT` for that document, and its document socket closes with `4425` (Document errors, below).
  No route repairs, replaces or rebuilds such a document, since each of those would delete the element;
  settlement writes no version of it and leaves an approval to carry over to a build that reads it; and the excerpt reconciliation leaves its mentions owed.
  A renderer change (the markdown a tree renders as) and a reference-grammar change (what a body's references parse as) are reader-first too:
  a build whose renderer writes an unchanged document differently writes no new version of it, and a rewrite of a body keeps the reference edges to node kinds this build does not know.

- **Stored documents: the document socket, and ygo's encoding.**
  A page's document socket is writable by the whole fleet's numbers (`internal/dispatch/docs/socket_admission.go`, `authorize`):
  each process registers V, the schema version it reads, and R, the highest `since` among the elements it may create, in `server_processes` (migration `20261101030537_server_processes_schema`).
  A page presents its own V and R as `schema_version` and `schema_creatable`, and is writable on an open issue when its R is at most every live process's V and at most the highest R among the live processes, and its V is at least every live process's R and the highest `since` among the elements the document holds; otherwise it is read-only.
  The bound on the highest R makes a page of a newer build read-only after a rollback: no live process creates what that page creates.
  A page that sends no `schema_creatable` predates the manifest, so its R is 1, and a process of a build that predates the fleet columns counts as reading version 0, which no page's R is at or under.
  At each interval of the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) each process checks its open document sockets again and closes each writable one the fleet no longer admits with `4412` (reason `DOC_ADMISSION_REVOKED`; `DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE` and `DOCUMENT_ADMISSION_REVOKED_CLOSE_REASON` in `packages/contracts`);
  the close frame goes out once the message the server has in flight on that socket is out, which it waits at most a second for, so a peer too slow to take it in that second gets no close frame at all and reads the end as `1006`;
  the provider reconnects on either, the new socket is admitted again, and the reconnect's sync restores what was in flight, so the second is a bound on the close code a page reads and on nothing else.
  The same close ends a document socket whose upgrade's IAP assertion has expired (Identity, above), with the same reconnect.
  A change of ygo's own update encoding is the one stored-document change no build can answer and no test here proves: a build that meets history written with an encoding it does not know cannot decode it, and the build that cannot is already serving when the new encoding arrives, so the reader-first rule above has nothing to act on.
  An upgrade of that dependency that changes the encoding is therefore a release deployed with no server of the earlier release running, like the migrations that took that exception, rather than a roll.
  What this build does answer is an element it does not know (`DOC_NEWER_CONTENT`, above) and the encodings two deployed builds already speak, which the two-build documents test drives; neither is the upgrade.
  This is the one statement of that rule; the other documents point here for it.

- **NATS.**
  The settings of the stream `ENVOY_NOTIFICATIONS` and of the delivery durables carry a generation in their metadata (`dispatch.stream-generation`, `dispatch.consumer-generation`).
  A change to the stream's `MaxAge`, `Duplicates` or subjects, or to a durable's config, takes a new generation (`streamConfigGeneration` in `internal/bus/stream.go`, `consumerConfigGeneration` in `internal/dispatch/delivery/intake.go`, each pinned by a test row).
  A build that finds a higher generation deployed leaves the stream as it is and recreates a durable with the deployed config, so build N never reverts what build N+1 set.
  Dispatch keeps the stream's deployed replica count, and keeps its deployed consumer cap where that is higher than its own (`streamMaxConsumers`): the cap, like the replica count and the byte limit, is only ever raised, so it takes no generation and the two builds never lower each other's.
  Every ensure keeps a deployed subject it does not know, unless it overlaps a subject of its own, and each client publishes a topic on the transport the deployed stream's subjects call for (`bus.Client.UsesCoreTransport`), so build N publishes a topic under a subject only build N+1 adds to the stream too, with its message id; a topic build N stores itself is never sent over core NATS, and while the deployed stream does not capture it the publish sends nothing and fails with `bus.ErrSubjectNotDeployed`, so the queue of a message to a session no listener holds settles failed and the build announcer leaves its announcement unpublished for the next pass.
  No subject is retired while a running build publishes to it: retiring one is an operator step (`internal/bus/stream.go`, `streamReconciliation`).
  Each delivery durable has one intake holder at a time, the process that holds its `duty.Hold` (above).

- **Messages.**
  Envelope and payload members are additive:
  the members of the Dispatch events the outbox publishes (`internal/dispatch/outbox/publisher.go`, `envelope`), of `server.started` (`internal/dispatch/startup`) and of the GitHub envelopes the delivery intakes read (`internal/contracts/normalize.go`).
  Every consumer ignores a member it does not know.
  The listener decodes an envelope into the members it declares and hands the payload on unread (`cmd/listener/delivery.go`, `listenerDeliveryHandler`).
  The session plugins parse the envelope and the Dispatch event with schemas that drop or carry through every other member (`packages/envoy-client/src/delivery.ts`, `renderInbound`;
  `DispatchEventSchema` in `packages/contracts/src/dispatch-api.ts`).
  The Legion daemon decodes each envelope and payload into the members it declares (`packages/daemon/internal/intake/decode.go`, `decodeMessage`).
  The intakes decode an envelope into the members it declares, read a payload's string members and skip every other member (`internal/dispatch/delivery/intake.go`, `flatPayload`; `jobs.go`, `receive`).
  A consumer ignores an event type or `kind` it does not know, and acks it:
  the daemon decodes it to no fact and acks it (`decodeDispatchEvent`, `decodeDispatchProjectFact`, `decodeGitHubFact`;
  `consume.go`, `consumeMessage`), and the intakes ack it with no write and no GitHub call (`route`, `receive`).
  The session plugins refuse no type either: they show an event of a type they do not know with its type and payload as they came (`dispatchPayload`).
  So a member whose loss changes what a message means ships as a new type or kind, never as a new member:
  a consumer that does not know the member would act on the message without it.
  A member or a kind is removed only after no running build reads it.
  A new envelope `source`, `urgency` or `expects_reply` value is reader-first:
  the listener drops an envelope that holds a value it does not know and delivers it to no session (`internal/contracts/generated.go`, `Envelope.Validate`).

- **Settings.**
  A loop interval may change: a periodic loop records its passes per lease and period (`duty_passes`, the row `<lease>/<period_ns>`;
  `duty/exclusive.go`), so two builds with different intervals for one loop each run it once per their own period, and two builds at one interval share it as one build does.
  The embedder is coordinated by the code:
  one identity is active at a time (`embedder_active`, migration `20261101030538_embedder_active`), it stays active while a live process carries it, and only the processes configured with it embed, drop or reserve tokens (Search, below), so two builds with different embedders do not drop each other's vectors.
  So is the file store: while a live process has no bucket (`file_store` false or unset), an upload keeps its bytes in its row as well as in the bucket, and `backfill-files` refuses;
  turning the store off takes `backfill-files --restore` before the release that unsets it (Moving uploaded files to the bucket, above).
  Both decisions read only the live rows of `server_processes` (`internal/dispatch/processes`, `Live`).
  A build that writes a row but predates the fleet columns (migration `20261101030537_server_processes_schema`) registers no embedder identity and no `file_store`, so it counts as carrying no identity and as having no bucket.
  A build that writes no `server_processes` row at all (every release before migration `0135_server_processes`, such as `legion-envoy-v19.0.0`, which stops at migration `0134`) is invisible to both decisions:
  while it serves, every process that has a row can have a bucket, so an upload keeps no bytes in its row and `backfill-files` does not refuse, and a process of that build with no bucket then answers `503 FILE_STORE_UNAVAILABLE` for an upload whose bytes are only in the bucket.
  Every build before this rule drops the vectors of every identity but its own, whatever the active one is.
  So turn on the file store, or change the embedder, no sooner than the release after the first one that carries the rule, and only after every process of the earlier release is gone.

- **SQL.**
  Expand-then-contract across two releases (Database migrations, below), unchanged.

- **Owner locks.**
  Both builds' writers of one issue, document or project exclude each other, so a write of either build decides on what the other committed.
  Each process registers the owner lock protocol it serialises those writers by (`server_processes.owner_lock_protocol`, migration `20261115100924_server_processes_owner_lock_protocol`): a build that takes the owner's row first and holds it to its commit, as every build before that migration does, reads the column's default 0, and a build that takes the owner's advisory lock first (`store.LockOwner`) registers 1.
  A build at 1 names 1 in the `dashboard_builds` row its boot publishes too (migration `20261115200014_owner_lock_legacy_gate`), and an earlier build's row reads 0.
  A build that changes how it serialises an owner's writers registers a new protocol and keeps taking what the protocols still live take, the same way.

- **An earlier build in the fleet.**
  An earlier build is in the fleet while a row of it in `server_processes` has heartbeated within the last 10 minutes (`store.OwnerLockLegacyWindow`, the registry's prune age, `processes.PruneAge`), so until it is deregistered or pruned, or for an hour after it last arrived (`store.OwnerLockMarkWindow`).
  An earlier build that serves a dashboard arrives at its dashboard publish, the first thing its boot writes and before any write an owner lock guards: a publish that fails ends its boot, which serves nothing.
  An earlier build that serves no dashboard (its web dist holds no `index.html`, `dashboard.ErrNoBuild`) arrives at its registration instead, after its boot's repairs and background passes have begun writing; the image never runs that way, since it sets `DISPATCH_WEB_DIST` to the web app it ships (`packages/envoy/docker/Dockerfile`).
  The registration of an earlier build's process, and the return of its lapsed row, arrive too.
  Each arrival's insert, a row at 0, fires a trigger that takes the owner lock gate, a transaction advisory lock of its own (`store.OwnerLockGateNamespace`), exclusively, and stamps the arrival's time in `owner_lock_legacy_mark`: the trigger `dashboard_builds_owner_lock_legacy_arrival` runs the function `owner_lock_legacy_arrival`, and `server_processes_owner_lock_legacy_arrival` runs `owner_lock_legacy_registration`.
  The migration stamps that mark too, at the newest earlier publish already in `dashboard_builds` when that is within the hour, so an earlier build whose publish committed before the migration ran, and which has not registered yet, is in the fleet as well; a database no build has published to gets no mark.

- **A writer beside an earlier build.**
  While an earlier build is in the fleet, a build at 1 takes the owner's row too, right after the advisory lock and before the read the write decides on, and takes no gate.
  While none is, it tries the gate shared, without waiting, before its first owner lock, in the owner lock's own statement (`public.owner_lock`), reads the fleet again behind it, and takes the advisory lock alone.
  A try that fails, because an arrival holds the gate or waits for it (Postgres grants no conditional lock request that conflicts with one already waiting), runs that transaction as beside an earlier build: the advisory lock, then the owner's row.
  So an earlier build's arrival waits for every transaction of this build that holds the gate, every owner lock from the moment the arrival asks for the gate takes the owner's row, and every owner lock after the arrival commits reads the earlier build in the fleet.

- **What the owner lock gate costs.**
  A write never waits on the gate, and one that starts while an arrival holds or waits for it takes the owner's row, which gives its read phase a transaction id.
  An arrival waits only for the transactions that already held the gate when it asked for it, and holds the gate from its grant until it commits.
  A publish waits as long as the earlier build lets it, and every earlier build gives up its publish at 60 seconds and exits; a first publish of a build holds the gate across the upload of its assets, which comes after the insert in every earlier build, and a publish of a build already stored uploads nothing.
  A registration holds the registry's lock while it waits, and every process's heartbeat takes that lock within a 2-second bound of its own, so its wait for the gate is bounded at 5 seconds (the function's `lock_timeout`), after which its insert fails with `55P03`.
  Every release before this one then ends a fresh registration's process (read in every tag before this release that registers a process, the 220 from `legion-envoy-v20.0.0` to `legion-envoy-v30.39.0`; a release before migration `0135_server_processes` registers no process at all), which exits 1 before it serves anything, and logs the failed return of a lapsed row as a failed heartbeat and tries it again at its next one; that return is bounded at 2 seconds by its heartbeat's own bound in any case.
  A registration waiting for the gate can hold the registry's lock up to the trigger's lock timeout, which is shorter than the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
  Registrations queue on the registry lock, so when earlier processes without a dashboard register together, their holds can add up.
  This build cannot bound an earlier build's wait for that lock (below).
  After an earlier build's boot, a build at 1 takes the owner's row for an hour, as every write did before it moved to the advisory lock, even once the earlier build has stopped.

- **What the fleet does not see.**
  Three cases are not seen.
  An earlier build whose boot takes more than an hour from its dashboard publish to its registration is not in the fleet from that hour's end until it registers: every step between the two is bounded at 30 to 60 seconds and its admission by the [registry's admission limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), but the seed of the repository projects is not.
  A process of an earlier build silent past the prune age (10 minutes) - frozen, or cut from the database - has its row pruned and is not in the fleet until a heartbeat's admission of it, whose insert is an arrival, commits.
  Each such admission waits for the gate at most 2 seconds, its heartbeat's own bound, so a write of this build that holds the gate longer defers it, and that process serves writes in its row-first order meanwhile.
  Production did not reach this case under the `Recreate` rollout of the release this was written for, which stopped every process of one release before the other started.
  It now runs two replicas under `strategy: RollingUpdate`, which overlaps the old and the new pods for the length of a rollout, so a pod of the earlier release that falls silent past the prune age during a rollout can reach it.
  That is the registry's own model: every other decision over the fleet (the signing keys, the embedder, the schema admission) counts a process silent past its live window as gone.
  A subcommand of an earlier build that an operator runs beside this one neither publishes nor registers, so it is never in the fleet.
  Of those subcommands, `rebuild-refs` takes issues' and documents' rows `for no key update` (from `legion-envoy-v30.21.1` on), and `backfill-block-ids` and `backfill-anchor-blocks` settle a document they open that owes a settlement, which takes its owner's row and appends its events: run those from a build that carries this change.
  The others write no owner's row: `census` reads in one read-only transaction, `stored-order` reads, `backfill-files` writes only file versions' bytes, `redeliver-webhooks` writes the shared GitHub rate limits and asks GitHub to deliver again to the serving processes, and `settings`, `routes` and `openapi` open no database.
  The production deployment runs two of them as Jobs from the image its server is moving to (example-org/deployment, `dispatch/main.go`), and neither writes an owner's row.
  `census` runs before the server's Deployment moves to that image, and runs again only when the Job's template changes, a new image among them, or after a run that failed (`declareCensusJob`): so a roll forward runs the later build's census beside the earlier server, and a rollback the earlier build's census beside the later server.
  `backfill-files` runs once the server has rolled out, and only when a file move or restore is set (`declareFileJob`).

- **What the fleet does not see of this build: a lapse.**
  An earlier build takes the registry's lock before its insert, so the trigger's lock timeout does not bound the wait for the registry lock.
  When earlier registrations keep the lock held longer than the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) less one [heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), a heartbeat of this build can find its row past the live window.
  Every row of this build then reads as not live for up to that excess, until the heartbeat renews it as lapsed, rejoins with a WARN and runs admission again.
  Nothing is lost in that time, by what each reader of live rows decides: the schema admission starts from the reading process's own numbers and never narrows; the boot's dashboard prune keeps the 20 builds started last, which every boot of this build renews; the embedder identity and the file-store reads change anything only in a fleet whose processes already disagree, and then they re-queue derived vectors, or keep an upload's bytes in the bucket alone, where a process with no bucket answers 503 until `backfill-files --restore`; the new-version notice, the startup announcer and the CI pass list change only what they show.
  A lapse drains nothing unless a process whose signing keys differ registers inside it: its admission does not see this build's rows, and each lapsed process of this build is then refused at its next renew, drains and exits 1, and a cookie minted on one side fails on the other.
  Main carries the same path for any lapse, such as a stalled database; the lapse here needs earlier processes with no dashboard, which the image never runs.
  This was found by reading the code (`processes.go` `Live`, `admit`, `renew`), not measured.

The two-build test checks this rule (`cmd/dispatch/twobuild_*_test.go`, `go test -tags twobuild
./cmd/dispatch`, CI job `dispatch-two-builds`).
`packages/envoy/scripts/build-dispatch-build.sh` builds the previous release from its commit, and the test runs it beside this tree on one Postgres, cloned at this tree's schema, and one NATS.
It drives each build's `dispatch` command against the other build's server, reads and edits each build's stored documents and opens their document socket on the other build, passes messages both ways while it checks that the stream and consumer settings stay as they are, races a write of each build on one issue, the previous build's committing first, boots the previous build, with its web app, while a write of this tree is between its owner lock and its write, and boots it with no web app while a write of this tree holds the gate longer than the registration's bound, which refuses that registration and keeps every heartbeat of this tree inside the live window.
On the previous build it makes a document again where this build removed one, and removes a document this build made, once it has read whether that build writes document nodes (`twobuild_nodes_test.go`): beside a build that writes none, it holds the census to naming the removed document's node `orphaned`, the backfill to leaving it, and this build's own passes (the block-index tick's object pass and the decisions step's phase 1) to curing every row the previous build left once that build stops; beside one that writes them, as this tree built as the previous build does (CI job `dispatch-two-builds-same`), it holds each node to that build's own statement and the census to naming none.
Beside the previous release it holds the stored priority membership (`TestTwoBuildsKeepThePriorityMembersEqualToTheWalk` in `twobuild_priority_members_test.go`): after each write of that release to `priority_tuples` or to an issue's parent, the census of `priority_members` reads no difference from the walk and two processes of this tree, one reading the table and one walking, answer `GET /api/v1/priorities` byte for byte alike, and a boot fill that runs while that release writes leaves the census at zero differences.
The test does not require the fill's batches to overlap the previous release's writes: it logs how many of those writes landed before the fill could begin, while it ran and after it finished.
Beside the previous release it holds what each issue resolves by its chain (`TestTwoBuildsKeepTheIssueResolvedEqualToTheWalk` in `twobuild_issue_resolved_test.go`): after each write of that release to an issue's parent, priority or repository or to an issue's component attachment, the census of `issue_resolved` reads no difference from the walks, two processes of this tree, one reading the table and one walking, answer the project's listing byte for byte alike, and that release's own listing answers the same issues; a boot fill that runs while that release writes leaves the census at zero differences.
It also runs the page admission across the earlier build's departure.
Beside the previous release, a page of this tree is admitted by that release's numbers, and it stays writable throughout when they are this tree's own.
The first rollout of the fleet's numbers needs a release before the fleet columns, so `build-dispatch-build.sh` builds the first-rollout build as well, with `--commit edb69e0d7588ec037847182e74a04a343a0664c9` (the release tagged `legion-envoy-v30.20.2`), and the test runs it and holds a page of this tree read-only while that build's process is live and writable once that process has left.
That tag is lightweight and can move, so the commit is the pin: the test fails a first-rollout build of another commit (`firstRolloutRelease` in `twobuild_harness_test.go`), and the CI job fails when the tag names another commit (`FIRST_ROLLOUT_COMMIT`).
The same CI job then runs the browser suite's `cross-build.multiprocess` beside each of the two builds, each build's page against the other build's server, and expects the document writable or read-only as the live registry's numbers admit it (`packages/dispatch/e2e/cross-build.multiprocess.e2e.ts`, `pageWritable`).
In the run beside the first-rollout build, `DISPATCH_E2E_FIRST_ROLLOUT_COMMIT` holds the run to that build's commit and to a registry that reads version 0 while that build is live, so a build of another commit, or a build that registers its schema numbers, fails the run.

Generations and holds protect from the release after the first one that carries them.
The build before them compares stream and consumer settings with no generation, binds its delivery durable by lookup with no hold, and refuses a request member it does not declare.
So each protection binds from the release after the one that introduces it, and that release would ideally change no request member, stream or consumer setting, or loop interval.
This one changes no stream setting from the release before it.
The stream's subjects in the release before this one already carry a team's own topic `notifications.team.>` and its exception lane `notifications.envoy.exceptions.notifications.team.>` (both since `legion-envoy-v30.8.0`) and the listener's own lanes `notifications.envoy.kept.>` and `notifications.envoy.resume.>`, at the same `MaxAge`, `Duplicates` and `Discard`, so the two builds of a roll compile one set of settings between them.
What this release adds is the stamp: generations 1 to 4 exist on this change alone, and generation 4 is the pinned row of the settings it ships (`internal/bus/stream_config_test.go`, `streamGenerations`), which is generation 3's subjects with the team topic and its exception lane added.
So the next build that changes a setting takes generation 5, and a build of this release leaves a stream of that generation alone (`keepStream`).
A build before the stamp keeps a deployed subject that overlaps none of its own (`reconcileSubjects`), so it leaves those subjects in place whatever the stamp says.
The document elements of version 3 are already out: the three typed blocks `requirement`, `plan_task` and `check` ship from `legion-envoy-v29.1.0`, the first release carrying the commit that added them.
Every release from that one on, `legion-envoy-v29.2.0` and this one included, reads and creates them at manifest version 3, and reads a document holding them as a document of its own schema.
A release before it, such as `legion-envoy-v29.0.0` at manifest version 2, declares none of the three and has no newer-content answer at all, so it reads a document holding one as outside the schema, and while it serves, a repair or a rebuild asked of it would rewrite that document without them.
Until every process of such a build is gone, leave such a document to a process of a build at version 3.
Version 4 adds one element, the `check` block's `ci_check` attribute (main's #3972), and it ships the same way: from `legion-envoy-v30.12.0`, the first release carrying it, every release reads and creates it at manifest version 4.
A release before it, such as `legion-envoy-v30.11.0` at version 3, does not declare it and has no newer-content answer either, so it reads a check carrying `ci_check` as outside the schema, and a repair or a rebuild asked of it would drop the attribute.
Until every process of such a build is gone, leave such a document to a process of a build at version 4.
This release's own document change is the page admission over the fleet (Stored documents, above), and it binds the same way.
A server of any build before this one knows no fleet: it compares the page's `schema_version` with its own manifest version exactly (`schemaReadOnly` in that build) and holds a page of any other version read-only, which is what `legion-envoy-v29.0.0` at version 2 does with every page of version 3, and what `legion-envoy-v29.2.0` at version 3 does with a page of any other version.
A process of such a build registers no schema numbers either, so while one is live this build reads the fleet's lowest version as 0 and holds every page it serves read-only, whichever build's page it is.
So during the first rollout onto this release every page is read-only on this build's processes, and a page is writable on a process of the older build only where its version is that build's own.
That lasts until every process of the older build is gone: a process stopped as a deploy stops it deletes its row at the end of its HTTP drain and leaves the fleet then, and one killed without deregistering leaves it up to the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) after its last heartbeat.
Each page is writable again on the socket it opens after that, which is the socket a reload opens: a socket already admitted read-only stays open and read-only, since the re-check closes writable sockets alone.
In that first overlap, a take-over (`delivery/held_durable.go`, `heldDurable.takeOver`) deletes a durable and creates it again at its ack floor, all under the durable's consumer lease, and tries a failed create again for up to 10 seconds while it holds its hold.
The build before holds reconciles the durable under that same lease every 30 seconds and does not read the start the take-over recorded.
So one case is left: a process of the new build killed between the delete and the create (or one that loses its hold, or fails every try, first) gives up the lease with the durable absent.
A process of the build before holds that takes the lease next creates the durable with its own config:
the events durable then delivers from the stream's first message, which replays up to 72 hours of GitHub events, and the jobs durable from the next new message, which skips every job the old durable had not acknowledged.
A take-over of the new build that takes the lease first creates the durable at the recorded start instead.
A body's reference edges bind from that release too:
a build before the guard rewrites a body by deleting every edge its source holds, so it drops the edges to the node kinds it does not know
— a comment's and a message's blocks among them — until a build that knows those kinds rewrites the body.
The file store and the embedder also bind only from the release after their rule:
a build before the rule writes no embedder identity and no `file_store`, or no `server_processes` row at all, and drops the vectors of every identity but its own.
So turn on the file store, or change the embedder, no sooner than the release after the first one that carries the rule, and only after every process of the earlier release is gone.

## Background loops

Dispatch's background loops come in three shapes, so that a database nobody writes costs them nothing except where GitHub gives them no change to wake on.
`cmd/dispatch/main.go` states the classes at the call site.

**Woken loops** run a pass at start and then only when a Postgres notification says their work may have changed, or when a due time their last pass asked for comes round.
With nothing written and nothing due they hold no timer and send no statement.
The loops that run passes (`duty.RunWoken`) start two passes no closer together than a gap of their own: for the four that replaced a ticker (the embedding queue, the reference excerpts, the edit notices and the suggestion outcomes) the period of that ticker, so under load each runs no more often than it did; the Legion facts consumer, which replaced none, states its own below and in its package.

- The embedding queue (`embedqueue.Run`) scans when a write enqueues a row:
  the issue trigger's `embeddings_enqueue` (migration `0151`) and each indexer's `embeddings_enqueue_window` (migration `20261102233625`) notify `dispatch_embeddings` for a new row or a text whose hash changed, and a write that leaves the text as it was notifies nothing.
  The `embeddings` rows the coverage pass writes wake it in process.
  Scans start at least 5 s apart.
  After each scan it reads when the earliest pending row falls due (a failed row's retry, or another process's claim lapsing after its two minutes) and arms one timer for it, never sooner than 5 s away.
  A throttled batch waits 5 s plus its backoff before the next.
  It takes no lease: its claim keeps two processes' scans off each other's rows, and only a process whose embedder has the one active identity claims or embeds anything (Search, below).

- The reference excerpt reconciliation (`docs.Service.RunReferenceExcerptReconciliation`, lease `reference-excerpts`) is woken by a row trigger on `refs` (`0153`) that notifies `dispatch_excerpts_owed` for each document mention left owed an excerpt, whichever build or command wrote it (`rebuild-refs` included).
  Batches of 20 documents start at least 2 s apart, the next as soon as that allows while a full batch leaves documents it can still record.
  A document it cannot read or record is deferred in `reference_excerpt_backoff` (`0152`), keyed by the version that failed:
  one minute after the first failure, doubling to at most six hours, plus up to a fifth again of jitter;
  a success deletes the row, and a newer version starts again from one.
  A document holding an element this build cannot read (`DOC_NEWER_CONTENT`), which a newer build wrote while two builds serve one database, is deferred the same way, its mentions left owed for a build that reads it.
  A deferred document stays out of the batches until it falls due, so documents that keep failing neither hold the loop at 2 s nor keep the ones sorting after them waiting, and the earliest due time is the loop's only timer.
  Each process's first pass also marks owed the excerpts a pre-`0092` build left stale (`refs.MarkStaleExcerpts`), once.

- The edit notice sweep (`docs.Service.RunEditNotices`, lease `edit-notices`) is woken by a row trigger on `document_edit_notices` (`0157`) that notifies `dispatch_edit_notices` each time a writer gives a notice a due time:
  a person's settled version opening or moving its quiet window, from either build.
  A sweep sends the notices that are due, each as one `artifact.human_edited` event, and then reads the earliest due time left (`document_edit_notices_due`) and arms one timer for it, so a notice goes when its quiet window ends.
  Sweeps start at least 5 s apart, the period of the timer it replaced:
  a notice still due after a sweep (past a batch of 20, or one whose send failed) is swept again 5 s later, and a notice goes at most 5 s after its due time.
  A held window, which names nobody and has no due time, neither wakes it nor keeps a timer.

- The suggestion outcome sweep (`api.RunSuggestionOutcomeSweep`) is woken by `dispatch_events` (`0107`), which every event commit notifies whichever process made it.
  Passes start at least 60 s apart.
  A pass reads the events after its cursor (`suggestion_outcome_cursor`, `0154`) and at or below the event log's safe horizon, as the per-process relay behind a reader's events subscription reads:
  event ids are not commit order, so a cursor moved past an event that could still commit would never judge by it.
  The pass takes that horizon once (`events.Horizon.Safe`, the server's one `Horizon`;
  the first pass after a start takes `events.Horizon.Await`, which waits until the event writes of Dispatch's database open at the call end, and ends with its context), and one left with an event above it asks for a pass 60 s on rather than re-reading at once, so a horizon an open event write holds back costs one pass a minute;
  the late commit's own `dispatch_events` notification wakes the loop as any other does.
  A pass also reads the suggestions no pass has judged yet (`write_suggestions.swept`, `0155`), in pages of 1,000, each page in a transaction that holds the cursor row `for update`, and judges only the pending suggestions those can resolve:
  the newly recorded ones, against all their events, and those whose source issue, source document or suggested issue a page's event names.
  An event or suggestion less than 60 s old waits for a later pass, which the pass asks for as its due time, so an agent's writes within a minute are judged together.
  The first pass on a database, whose cursor is null, judges every pending suggestion once, as every pass of the release before it did.
  A failed pass is retried a minute later.
  Like the embedding queue, it takes no lease:
  the cursor row each page holds is what serialises two processes woken by one commit, the first pass included, since the row is there from `0154` with a null `event_id`.
  The second process's page waits on the row and then reads the cursor the first advanced, so it judges what the first did not rather than the same page twice, and no wake is given up to another process's pass.

- The delivery settings both GitHub intakes route by are one cache per process (`delivery.SettingsCache`), read at start and again when `delivery_settings` changes:
  `delivery_settings_changed` notifies `dispatch_delivery_settings` (`0156`) for a change to any column but the freshness ones every GitHub event and reconcile pass rewrite.
  A settings change reaches a running intake without a restart, and neither intake reads the row per message or on a timer;
  a read that fails is tried again 30 s later.
  The release before this one polls the row every 30 s and may run beside it during a roll.

- The Legion facts consumer (`legionfacts.Run`, lease `legion-facts`) keeps each project's `issue_facts` and `issue_filings` true to their inputs, and holds no timer that rewrites a row.
  It is woken by `dispatch_events`, by `dispatch_legion_state`, which the Legion state intake sends for each batch of state events it applies and each whole read, by `delivery_changes`, by `dispatch_workflow_plans` and by `dispatch_workflow_runs` (below), and reads the events after its cursor up to the safe horizon it reads once (`events.Horizon.SafeOrAwait`, which waits on no open transaction past a process's first pass), the intake's observations and the delivery changes (`issue_facts_cursor`).
  It reads the observations by id with no horizon: the intake writes each project's on a runner of its own, so two projects' writes run at once, and every insert this build makes into `legion_observations` takes the observations' lock (`legion.ObservationsLockKey`, the advisory lock `(6901, 0)`) before it draws its ids and holds it to its commit, so the ids this build writes are commit order.
  The previous release's intake takes no such lock, so while a process of that release serves, one of its inserts can commit an id below one the cursor has passed, and that issue's row misses the observation; the whole read each project gets once no live process serves another stamped build (below) covers it.
  An observation stamped after the pass's moment, which a daemon whose clock leads Dispatch's writes, is held: it moves no row, and the page reads the rows of every project past it, so one daemon's clock holds back that daemon's rows alone (`legionfacts.readObservationPage`).
  The observations cursor (`legion_observations`) stands below the first row still held, and the cursor of the rows read ahead (`legion_observations_ahead`) at the last id a page read, with the moment it read them at; each later pass reads the held rows between the two once its moment has passed them.
  A change cursor lost by the change log's one rule (`delivery.CursorLost`, which reads the change's `at` and the cursor row's stamp of the last page that read the change log to its end, judged at each page's own reading of the clock) reads every project whole once; the routine prune of the change the cursor rests on, after a quiet day with passes that read the log to its end within its 24 hours, is no loss.
  A pass that leaves an event above that horizon (`events.Horizon.HeldBack`) or holds an observation asks for its next pass 250 ms on, doubling with each such pass in a row up to 10 s, and a pass that failed asks for its next 10 s on; every other pass answers no due time, and a pass that finds nothing new writes no facts row and only stamps its cursors, whose age the board's header reads (`legionfacts.CursorAge`).
  While an observation is held, the observations cursor keeps the stamp of the last pass that held none, so that age grows with the hold.
  No gap holds a pass a change woke: a change that commits while a pass runs earns the one pass after it, which starts as soon as the running one ends, so a row stands at most the pass running when the event that moved it committed, a lease retry (`legionfacts.PassRetry`) and its own pass behind that event, from the moment the safe horizon can pass it.
  A row holds its issue's facts closed at the newest input they read and how fast each grows after it (`as_of`, `growth`), so a pass that computes an issue whose inputs did not move writes nothing, and a read closes each open part at its own clock (`legionfacts.Row.At`).
  A project the running build has not read whole is read whole once (`issue_facts_computed`).
  A pass writes its rows and its cursors in one transaction, and their triggers record each changed row's change in the change log's outbox (`delivery_changes_pending`, `20261117100001`), taking no lock; the pass moves every pending change into `delivery_changes` right after its commit (`delivery.DrainPending`), a batch of at most 250 rows a transaction.

  - The consumer reads an issue's plans and its runs with no cursor: a plan write (`workflowstore.PutPlan`) appends no event and sends `dispatch_workflow_plans` with its issue's key at its commit, where it appended a tuple, a run write (`workflowstore.PutStep`) does the same on `dispatch_workflow_runs`, and the next pass computes that issue as it computes an event's issue, with the issues above and below it (`legionfacts.WorkflowSignals`).
    A run moves the row where its step is of a role the deployment defines: the run starts that step, and a run that failed and returned its task sends the issue back (`sent_back`).
    Each row keeps the counts of the tuples of its issue's plans and of its runs that its computation read (`plan_tuples` and `run_tuples`, each counted in the statement that reads the plans or the runs), and the first pass after the consumer starts, and the first after each connection of its listener, computes each issue whose stored counts differ from the counts now, one statement per project (`legionfacts.workflowMoved`), so a plan or run write whose notification reached no listener moves its row all the same.

  - A roll runs two builds side by side on one database, and each judges a project's record of its last whole read against its own start.
    A record another build wrote after this process started is a newer build rolling in, which this process yields to: it deletes no row or filing for it, stamping with its own build each its rule computes none for, and the build the record names computes again every row and filing another build wrote or stamped (`written_build` of `issue_facts` and `issue_filings`), woken by the change that write logged, so a roll ends with no row or filing of the older build left.
    The process does not leave such a record alone for ever: once the record is old enough (`legionfacts.registryLag`, the [sum of the registry's live window and heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)), names a stamped commit and no live process serves that commit (`processes.Live`), it reads the project whole and takes the record.
    That is one case of a wider rule: once no live process serves another stamped build, the running build reads each project whole once and takes the record, its own build's record included.
    The registry keeps no row of a process that has stopped, so each page that finds two stamped builds serving at once writes that moment into the row `stamped_builds_roll` of `issue_facts_cursor`, in the transaction that writes its records, and the reset check covers it as it covers the cursors (`legionfacts.resetSinceRead`).
    Once no live process serves another stamped build, a process reads whole each project whose record names its own build and was written at or before that moment, and the whole read moves the record past it; every process of the build reads the one row, so a process that starts after the other build's last process stopped makes that read as well, and a process that finds the record written after the moment reads nothing whole.

  - A reset of the logs between browser scenarios is met twice (`e2e/seed.ts` deletes, in one transaction, the event log's rows, the observations and the facts' cursors, and starts the logs' ids again at 1).
    A horizon above the event log's newest event is one a log since reset proved, so the pass forgets it (`events.Horizon.Reset`) and reads it again, as the keyword fill does, and the first pass after such a reset starts its events cursor in the new log rather than above the ids the new log hands out.
    A reset can also commit between a page's reads and its write, which would write the old logs' positions above the ids the new logs hand out.
    So the write's transaction first locks `issue_facts_cursor` in share row exclusive mode (`legionfacts.lockCursors`), which the reset's delete of the cursor rows conflicts with and `CursorAge`'s read does not, and then reads the cursor rows again: a reset that has deleted them and not yet committed makes the write wait for its commit, and one that has not yet deleted them waits for the write's commit and deletes what it wrote.
    The write is refused, writes nothing and answers that the pass held an input back (`legionfacts.resetSinceRead`) where the cursor rows are not as the page read them, since only the pass that holds the lease writes them, or where the page found none and a position it would write stands above the newest id of the event log or of the observations.
    The loop then asks for its next pass 250 ms on, which finds the cursors where the reset left them.

- The block schema is one value per process, built from the store's type nodes (`schemanodes.Installer`), installed at boot beside the migration run and again when a supertag or attribute node changes:
  the triggers of migration `20261109051232` notify `dispatch_block_schema`.
  A type is data, so a type added by a migration reaches a running server without a restart;
  a read that fails is tried again 30 s later and leaves the schema in use where it is, and so does a value the install refuses; `schemanodes.Installer` makes both checks, the read's (`schemanodes.Read`) and the install's (`pmdoc.Install`).
  Each read runs in one read-only transaction at repeatable read, so a migration that commits while it reads is read whole by the next read, never half.
  A store schema above the version this binary was built for is a store the next release migrated: the process installs it at its own version, with the elements whose `since` is at or below that version and nothing else, and keeps serving, its boot and `/healthz` unaffected, so a release that ships a type migration takes no process of the previous build out of service.
  A read that moved the schema the process serves first writes the numbers it serves now into its registry row (`processes.Registration.RefreshSchema`), then closes every document socket it holds (`docs.Service.CloseDocumentSockets`); the browser connects again presenting the schema its own build compiled, and that admission decides against the schema installed now.
  The subcommands that parse or write documents (`backfill-block-ids`, `backfill-anchor-blocks`, `backfill-graph-store`, `rebuild-refs`) install the store's schema too, after their migration run, so they hold documents to the store's types and not to the file this binary embeds.
  `backfill-files` moves file bytes and parses no document, so it installs no schema.
  Each type change is a migration of its own, which Database migrations lists (The type migrations of the block schema, below).

- The record of GitHub reads, which `/healthz` answers as `github` (see `cmd/dispatch` command documentation), is one copy per process (`githubreads.Copy`), read at start and again each time any process writes `github_read_attempts`:
  the table's row trigger notifies `dispatch_github_read_attempts` (`20261118020802`) with the read's name, and each of the four loops that read GitHub under a lease (the delivery reconcile, the architecture import, the webhook redelivery sweep and the CI reconcile, below) writes its read's row at the end of each pass that asked GitHub anything or met a failure, unless this process's shutdown cut the pass short.
  The copy is kept only where a GitHub App is configured and holds no timer, and the probe reads it alone, so `github` sends the database no statement;
  a read that fails is logged at WARN and keeps the copy it had until the next wake, which is a write by any process or the hub's next successful LISTEN.

The leased woken loops take their lease with no period.
A process that finds it held tries again
— every 2 s for the excerpts, every 5 s for the edit notices, every 10 s for the Legion facts, plus up to a tenth again (`duty.WokenLoop.Retry`)
— until a pass of its own runs, because the other process's pass may have read before the change that woke this one.

**Boot passes** run once at start:

- The drain of the delivery change log's outbox (`delivery.DrainPending`, `20261117100001`) runs once, before the process serves, with no lease: two drains take turns on the change log's lock and move each pending change once.
  A Legion facts pass moves every pending change right after its commit, and the delivery live hub drains before each read of the change log.
  A pending row left by a writer killed between its commit and its drain is moved by the next drain of any process, or else by the next process's boot before it serves (`delivery.DrainPending` states the bound).
  This drain is that boot's: it moves what such a write left while no process was alive, logs `dispatch: moved the delivery changes left pending into the change log` with `moved=<n>` when it moved any, and its own notification wakes every hub listening by then.
  A drain that fails is logged and the boot goes on, since the hub and the Legion facts passes drain again.

- The embedding coverage pass (`embedqueue.Cover`, Search below) runs once, with no lease.
  Its identity steps and the step that records each issue's inputs (`recordIssueSources`) run again after it:
  at once when this process's queue first embeds successfully after the pass skipped the identity steps for a canary the embedder did not answer, and every `identityRecheckInterval` (10 minutes, plus up to a tenth again) for as long as the process runs, so a vector an old-configuration process commits during a roll is dropped, and the inputs of an issue edited since the run before are recorded, so the refresh of its state row stops building and hashing its text.
  Only the process whose embedder has the active identity drops or re-admits anything;
  a process whose identity is not active sends no canary and looks again on the timer, since the identity it is configured with becomes active once no live process carries the one before it.

- The task progress reconciliation (`docs.Service.RunTaskProgressReconciliation`) counts every issue whose stored task count is not its latest version's.
  Every version write records its count in its own transaction, so nothing makes new drift while the process runs but a row another writer held during the pass:
  those are retried up to six more passes, the first a second later and doubling to at most a minute, and drift left after them is logged at WARN and left to the next start.

**Timers that stay**, because nothing announces what they would miss
— a webhook that never arrived (a push to a component source's branch among them, which the architecture import repairs), a delivery that failed, an expired key, a delivery a process that died still owes:

- The delivery reconcile (`delivery.ReconcileInterval`) and the architecture import (`architecture.SyncInterval`) run every 5 minutes through `duty.RunJittered`, the first pass after a random delay within one interval.
  The webhook redelivery sweep (Webhook redelivery, above; `redeliver.Interval`) runs every 2 minutes, its first sweep at start.
  Each waits the interval less up to a tenth of it after every pass (`duty.JitteredWithin`), drawn afresh every time, so no wait is longer than the interval and two processes' passes drift apart rather than ticking in step.
  Each hands its lease a period of 0.9 of its interval (`duty.LeasePeriod`), which every wait is longer than, so a lone process's pass is never refused as a period its own last pass served.
  `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL` replaces the delivery reconcile's 5 minutes for an end-to-end test, and a deployment never sets it.
  `DISPATCH_TEST_REDELIVERY_INTERVAL` replaces the sweep's 2 minutes for an end-to-end test, and a deployment never sets it.
  `DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=1` runs the architecture import's first pass as the process starts, rather than after the random delay, for an end-to-end test that must see a pass inside its window, as `DISPATCH_TEST_RECONCILE_AT_START=1` does for the delivery reconcile, and a deployment never sets either.
  GitHub has no feed of what these three would miss.
  A reconcile pass reads the pull request heads first: the rows a write left unread and the rows an older attribution rule judged, never a row a read has stamped on a timer (`delivery.ListStalePullRequestHeads`).
  It runs whether or not the deployment has delivery settings and outside the deploy repository's permission check (`Reconcile.runOnce`), since every deployment compares a recorded result with those heads;
  the optional [close step](#closing-stale-pull-requests) runs next under the same lease, also outside the settings and deploy repository's permission check.
  Every other step of the pass needs delivery settings and that check, so without the settings only the head refresh and the close step, if enabled, run.

- The CI reconcile pass (`cireconcile.Interval`, lease `ci-reconcile`) runs every 5 minutes through `duty.RunLeased`, its first pass one interval after the start, and takes up the open pull request heads an event moved since a pass last looked (`pull_request_heads.ci_read_sha`), and beside a listener of the release before, where the process knows which listener ran in the last hour, every open head, stamped or not: it stamps a head whose CI record the listener's webhooks made, and reads from GitHub a head with no record, recording every check run, finished or not, every completed check suite, and the head's commit statuses where the App's token holds Commit statuses (CI reconcile, above).
  It lists no repository's open pull requests, so beside a listener that marks records a pass with no unread head reads nothing of GitHub for heads.
  After the heads it lists the runs of the two CI-results workflows of each repository a project defaults to, created since the listing's watermark, never before 7 days ago, and at a process's first pass and once a day after, those created since 72 days ago, the longest a run can hold a fresh report after a re-run, and reads each completed run whose latest attempt no read is recorded of, at most 100 a pass (CI reconcile, above).
  It needs NATS, whose `envoy_ci_state` bucket it binds and never creates, and the App private key; without either it is off and says so at start.
  Configure its verdict App to match the listener, as described in “CI reconcile” above.
  It records only the check suites whose App can hold a head, GitHub Actions' or one naming no App (`contracts.GithubSuiteCanHold`), whatever that App setting holds.
  Its tick records its period in `duty_passes`, so one process serves each period however many run, and `DISPATCH_TEST_CI_RECONCILE_INTERVAL` replaces the 5 minutes for an end-to-end test.
  That interval is the pass's own bound too: a pass that cannot take up every head it set out to take up and read every CI-results run within it ends there, logs its line and leaves the rest for the pass after it, so the lease is free when the next pass is due (CI reconcile, above).

- The GitHub rate reading (`runRateReading`, `cmd/dispatch/ratereading.go`) reads each installation of the App at start, then every 10 minutes (`githubrate.Interval`), and in the last minute before each counter reset of any installation (`githubrate.LastMinute`): the next pass is due at the earliest of the interval and, for each counter reset the reading knows and has not yet tried in its last minute, 45 s before it (`githubrate.BeforeReset`), or at once when that reset is already inside its last minute (`githubrate.Next`).
  So a pass that read an installation outside a counter's last minute and ended inside it is followed at once by a pass that reads that installation there.
  A known reset is the one the last pass that read that counter read: a reading that fails keeps the resets read before it, a pass that reads a counter replaces its reset, and a reset is dropped once it has passed or once its installation is no longer listed.
  A reset is tried once a line of its installation is written in its last minute, whether or not that line read the counter (a refused read, or a refused installation list, inside the minute counts too), and a tried reset asks for no more passes, even if GitHub's next answer names it a second later; a failure inside the last minute therefore leaves that hour with no last-minute reading of the counter, rather than asking GitHub again in a loop until the reset.
  Each installation's `before_reset` is true only when its line was written in the last minute before one of that installation's own known resets (`githubrate.InLastMinute`): the resets this reading read, and for a counter it did not read, the reset read before.
  So a failed reading in a last minute, a refused mint or a read GitHub answered with no counter, is a `before_reset` line carrying its `error`, which says that minute was tried and read nothing; an installation with no known reset says false on a failed reading.
  A pass reads first the installations with an untried reset in its last minute, and still reads every one, one line each.
  GitHub announces no counter, so nothing replaces the timer.

  - A pass lists the installations under the App's JWT (`GET /app/installations`, every page) past the client's ten-minute cache of that list, since the cache's ten minutes are the reading's whole interval.
    For each installation it mints a token and reads the REST core counter from the headers of `GET /repos/OWNER/REPO/actions/workflows?per_page=1` on the first repository `GET /installation/repositories?per_page=1` lists, read once and remembered until GitHub answers it 404, and the GraphQL counter from `resources.graphql` of `GET /rate_limit`.
    Those three reads are sent whatever `github_rate_limits` holds the installation to (`githubapp.Client.ReadPastHold`), since the installation it holds is one that spent its budget, and the reading before the reset is the one that must say so: about 6 + 2N core calls an hour of a held installation from each process, N being the App's installations.
    A limit GitHub answers one of them with is still recorded there, so every other read of the installation stays held.
    A secondary limit is the one hold the reading obeys, since GitHub asks a client to send nothing while one holds and may ban an integration that goes on: once GitHub answers any call of the process with an installation's token with one, the process's `githubrate.Counter` notes it until the end GitHub asked for (`Retry-After`, else a minute, at most an hour), and the reading sends that installation nothing until then (`githubapp.Client.SecondaryUntil`).
    GitHub names the core counter in the headers of every answer, a refusal too, so a refused workflows read still gives it, and so does an answered listing that gives no repository to read it on: a refusal, no repository, a name that is no repository's, or a body that is no JSON.

  - The reading logs one INFO `github_rate_reading` line for each installation listed, as JSON on stderr through a logger of its own, beside the process's text lines: `program` (`dispatch`), `process` (the host name), `project` (empty), `app_id` and `app_slug` (the App's id and current slug as the installation list names them for each installation, with `GET /app` read only where the list names neither, and its failure failing no reading), `owner`, `installation_id`, `installations` (how many the list held), `permissions` (each permission the installation grants the App and its access, as `GET /app/installations` named them, `{}` where it named none, on error lines too; a value that is not text is left out) and `before_reset`, then `core_used`, `core_limit`, `core_reset`, `core_own`, `graphql_used`, `graphql_limit`, `graphql_reset` and `graphql_own`.
    A reading that fails carries `error` in place of the counters: a refused token mint (which `github_rate_limits` still holds under the App's scope), a secondary limit that holds the installation, a read GitHub did not answer or answered with no counter, `GET /rate_limit` refused, or a counter that reset before the own-call snapshot.
    The `error` holds at most 1,024 bytes (`githubrate.ErrorLimit`): a longer one is cut at a whole character and ends with the length it was cut from.
    So a pass logs as many lines as the list held, and a list that fails or holds no installation logs one line with its `error`, which names no installation and so carries no `permissions`.

  - `core_own` and `graphql_own` are this process's own calls on that counter since its last reset, by caller kind: the process's two GitHub clients that call with an installation token count on one `githubrate.Counter` (`githubapp.WithRateCounter`), the API's, which the architecture importer and the delivery intakes and reconcile share, and the CI reconcile's; it learns each token a client mints with its installation, and each call counts under the kind its context carries.
    The kinds are `architecture_import`, `delivery_reconcile` and `ci_reconcile` for those leased passes (the one `githubreads.Begin` of each pass names its read and tags its calls), `webhook_intake` for the two delivery intakes, `api` for the API's routes and the GitHub proxy, `rate_reading` for the reading itself, and `other` for a call nothing tagged; `webhook_redelivery` would appear only were the sweep to call with an installation token, and it calls with the App's JWT alone.
    A call under the App's JWT is in no count, since GitHub charges it to no installation: the webhook redelivery sweep's calls, installation lookups and token mints.
    Neither is GitHub's `GET /rate_limit` endpoint, at the API root or at a GitHub Enterprise Server's `/api/v3` root, which costs nothing, nor an answer of `304 Not Modified`, which GitHub charges an authenticated request nothing for; a read of a repository named `rate_limit` is counted like any other.
    The used counts are REST requests or GraphQL points, while the own counts are answered calls: a GraphQL query can cost several points, and a refused REST call can cost nothing, so subtracting the own counts does not measure every other holder's use.

  - The reading takes no lease and runs in every process with the App's private key, since the own counts are each process's; a pass costs each installation one core call, the workflows read, and one more where the installation's repository is listed again, at its first pass and after GitHub answered the remembered repository 404; an installation whose listing gives no repository is read from that listing alone, one call a pass.

- The keyed writes' maintenance sweep (`api.RunMaintenanceSweep`, lease `suggestion-outcomes`, `api.MaintenanceSweepInterval`) deletes the `Idempotency-Key` rows past their 24 hours, ends and clears the answer runs the going routes leave behind (Answering a question, below), deletes the oldest search records past their 90 days with their opened hits, at most 1,000 a pass (Search, below), and then sends every delivery a process that died left owed (Keyed writes, below), once a minute across the processes:
  its pass records its period in `duty_passes` like the timers above, so the other process's tick inside a period already served skips.
  `DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL` replaces the minute for an end-to-end test, and a deployment never sets it.
  No notification replaces this timer, which is why it is the one piece of maintenance that stayed one:
  a key passes its window by the clock alone, an answer run passes its own and a search record its 90 days by the clock too, and a delivery is owed because the process holding it died, which commits nothing to announce.
  It keeps the lease name the suggestion outcome sweep carried this work under, so during a roll the earlier release's pass and this one still exclude each other on it.

Outside these classes, the document compaction sweep (lease `document-compaction`) runs every hour from a tick at start whether or not NATS is configured, the display tree fill (lease `text-tree-fill`, `texttreefill.Run`) runs every hour from a tick at start and holds its lease for a whole pass, which is as long as it takes to store a tree for every stored text that has none at this build's display-parser version, the outbox's publish scan is woken, never periodic (`outbox.Run`), the settlement resumption still runs every minute, the block index reconciliation (lease `block-index`) and the reference forms drain (lease `refs-forms`, `docs.Service.RunRefsFormsReconciliation`) each run every 30 s (every 2 s while a batch is full) and the repair of closed and reopened issues' asks (lease `issue-ask-repair`, Database migrations below) every 10 minutes after its boot pass, each recording its passes in `duty_passes` with its period, and the per-feature listeners (the delivery live hub, the event stream relay and the events outbox) keep their own connections and keep-alive pings.
Each pass of the settlement resumption arms at most 50 owed documents, closed and open issues' alike: first the documents that no pass tried, then the documents that a pass tried, oldest try first.
The pass records each try in the database (`doc_settlements_pending.tried_at`), so the process that takes the lease next reads the same record.

**The search table's worker and fill** (`api.RunSearchItemsWorker`, `api.RunSearchItemsFill`, Search below) keep `search_items`, and neither has one of the three shapes above.
The worker runs in every process with no lease: every second it drains `search_items_queue`, at once again while a batch of 500 queue rows (`store.SearchItemsQueueBatch`) comes back full.
It polls because nothing notifies: inside a person's transaction a trigger writes at most one queue row and nothing else.
Each batch is one transaction that first takes one advisory lock, `pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`, and only then reads the live tables, so two processes' workers and the fill write the table one batch at a time, and no row read earlier lands over a row read later.
A batch that fails is logged at ERROR and its queue rows wait for the next tick, since they go only with the batch's commit.
The fill is leased as the embeddings `project_key` fill is (Running more than one process, above): one pass in the background, started at boot, that one process of a roll makes under the lease `search-items-fill` while the other tries for the lease again every five minutes until the record reads done.
It walks the five kinds in key order, each batch one transaction under the same lock, and keeps its place in the one row of `search_items_fill`, so a process stopped mid-pass leaves the next pass its cursor.
A batch reads at most 200 items (`store.SearchItemsFillBatch`), and the pass sizes each batch by how long the one before it held the lock, since a worker batch waits behind the fill batch that holds it: a pass, a resumed one too, starts at one item, and so does each kind after the first, because the next kind's items cost what the pass has not measured; a batch past 250 ms (`store.SearchItemsFillBatchTarget`) sets the next to its size scaled down by 250 ms over the time it held, down to one item, so one long batch is corrected at once; and a batch under half of that doubles it, up to 200.
It logs `dispatch: the search items fill began` with its cursor, `dispatch: the search items fill is writing` every 30 s while it runs with the size of its next batch, and `dispatch: the search items fill finished` with its rows, batches and duration; a pass whose record reads done logs `dispatch: the search items fill has nothing to do: every searchable item has its row` and reads nothing else.
A failure is logged at ERROR and the process serves on, and a record that is gone, its row or its table, is logged once and the process does not try again.

**The coverage counts loop** (`embedqueue.RunCounts`, Search below) has none of the three shapes above.
Every process runs it, with an embedder or with none, from the moment the server listens and the registry admits the process, so no start waits for it:
it fills the coverage counts where no fill has ended, then folds the writes' delta rows into them every 10 s, plus up to 1 s, and recounts them, each recount starting 11 minutes less `coverageRecountTimeout` after the one before started (with a jitter while that bound is under a minute), so a write the triggers missed is counted within 11 minutes.
Each fill, fold and recount takes one advisory lock inside its own transaction, so two processes' runs take turns rather than lease the work.

**The keyword fill** (`textversions.Run`) is a held duty, not a loop woken per pass, and it has none of the three shapes above.
It writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log (Search, below).
One process at a time holds its `duty.Hold`, named `search-text-versions-fill`, and fills the table for as long as it serves.
A lease taken per pass would move the fill from one process to another at each pass, and the pause below reads only the answers reads of the process that writes.
The fill starts only after the server listens and the registry of live server processes admits this process (Running more than one process, above).
So the fill never runs inside a migration, and it never runs in a process that the registry refuses or has not admitted yet.
A process that the registry has not admitted serves no answers read, so the pause below would read nothing.
`DISPATCH_SEARCH_FILL=off`, read once at boot, defers the fill: the process starts no fill, takes no hold, writes no row of the table or its cursor, and logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once (`setting=DISPATCH_SEARCH_FILL value=off`).
The same line says whether each table holds a row: `search_text_versions_rows` and `search_text_versions_fill_rows`, each `none` or `some`, read by `select exists(select 1 from public.<table>)`.
The read reads no column and stops at the first visible row, but it may scan dead rows before that one; the statement timeout below bounds that.
Each read runs in a read-only transaction of its own, under three bounds:

- `lock_timeout` of 5 s: Postgres ends a wait for a lock on the table with 55P03.

- `statement_timeout` of 6 s: Postgres ends a read that runs on for any reason with 57014, so no read is left running at the server.

- A client deadline of 10 s for each table, which also covers taking a connection from the pool, a dial or a wait for a free one included.
  At that deadline pgx closes the connection and asks the server to cancel the statement.
  `DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT` replaces that deadline for an end-to-end test with one past the statement timeout, and a deployment never sets it.

The two reads run one after the other before the server listens, so they delay the boot by at most 20 s in all; a lock on a table alone delays it by about 5 s for that table.
`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT` replaces the 5 s lock timeout for an end-to-end test with one of at least 1 ms (the reads send it to Postgres in whole milliseconds, and Postgres reads a `lock_timeout` of `0ms` as none), the statement timeout staying 1 s past it and the client deadline 4 s past that, and a deployment never sets it.
The read takes ACCESS SHARE on its table and holds it until its transaction rolls back or its connection ends, normally milliseconds after the read; no statement timeout bounds how long it holds it.
Row writes go on beside it, but a `TRUNCATE` or another statement that wants ACCESS EXCLUSIVE waits behind it for that long.
A read that fails, a timeout included, gives `unknown` and the error in `search_text_versions_rows_error` or `search_text_versions_fill_rows_error`, and the boot goes on.
So the boot log alone, with no read of the database, shows whether a process started with the fill off found both tables empty.
No route reads the table yet (Search, below), so search answers alike with the fill off, and a later boot with it `on` or unset starts the fill from the cursor where it stands.
`on` and unset start the fill; any other value refuses the boot, naming the variable.

- `textversions.holdOptions` sets the fill's hold lifetime, renewal interval and stop margin.
  Each renewal extends the hold on the database's clock.
  The holder stops writing before the hold expires.
  Each other process stands by.
  A standby tries for the hold at once, on release (`dispatch_duty_holds`), and at each `textversions.standbyRetry` interval.
  If the holder dies, a standby can take the hold within one retry interval after it expires.
  When the process stops, the batch in flight commits or rolls back, and the holder releases its hold before the pool closes.

- The holder runs a pass when it takes the hold, and then each time a commit writes an event (`dispatch_events`).
  These two wakes are the fill's own, on the shared listener (below).
  A pass reads the event log's safe horizon once (`events.Horizon`) and writes the rows of the events above the cursor up to that horizon, in id order.
  While the horizon stands below an id that a read of the horizon saw, the holder reads it again after 1 s, then 2 s, 4 s and 8 s, until the horizon passes that id.
  An event write that rolls back ends with no notification, so nothing else wakes the fill for the events that wait behind it.
  A fill that is caught up holds no timer and sends no statement except the renewal of its hold.

- Before each batch the fill asks `sessionanswers.Latency`, which times the answers reads (`GET /api/v1/agents/{session_id}/answers`) that this process serves.
  The route times each read from the moment it enters the route's handler chain, as the access-log line times it.
  The fill pauses while a read that took longer than 800 ms ended within the last 10 s, and while a read has run longer than 800 ms and has not ended.
  It asks again each second, and it continues when neither condition has held for 10 s.
  A batch that runs while a read becomes slow commits, and the pause holds back the next batch.

- The cursor row is the one row of `search_text_versions_fill`: every event at or below its `event_id` has its rows.
  The fill creates the row when it finds none.
  A new holder, in this process or in another, continues from the cursor, so no event gets its rows twice and no event is missed.
  Each batch checks the log against the cursor (`events.EventLogWasReset`).
  When the log was reset, the batch deletes the rows of both tables and writes the cursor row again at event 0 with no reach, in one transaction, and the fill starts again from the first event.
  An event whose payload the rules cannot read stops the fill at that event.
  The fill then tries the pass again after 1 s, doubling to a minute, and logs the error each time.

- A batch reads at most 500 events and at most 2 MB of the text its vectors are made from.
  Each event of a type the rules read counts its payload, and a post whose event cut its body counts the body its present row holds too: the read of the events bounds those.
  An event that starts a version counts what that version's vector reads besides, measured while the rules decide:
  an issue's row counts the markdown of the primary document version it names (version 1 for `issue.created`, the version it carries forward for `issue.updated` and `issue.closed`, the named version for `artifact.version`), and a post whose event cut its body counts the whole body the rules give it, where that is longer than its row's.
  The rules end the batch before the first event that takes it past 2 MB.
  The title that an `artifact.version`'s row carries forward is not counted, at most 3,000 bytes a row.
  An event that counts more than 2 MB is a batch alone.
  A batch is one transaction.
  It locks the cursor row, checks that `duty_holds` still names this holder live, writes the rows, moves the cursor, stores the reach, and commits.
  A holder that lost its hold writes nothing.
  `lock_timeout` is 5 s, and `statement_timeout` is 10 s plus 1 s for each MB the batch counts.
  `idle_in_transaction_session_timeout` is 10 s, which ends the transaction of a holder frozen inside a batch and frees the cursor row.
  After each batch the holder rests for as long as the batch ran, so the fill takes at most half of the time of one backend.

- The fill logs when it takes, loses or releases its hold, when it pauses and continues, when it finds a reset log, and when it keeps a cut body.
  While it catches up, it logs a progress line at most every 30 s.
  When it is caught up, a pass logs at most once a minute the reach, the lag of the reach behind `now()`, and how many events the cursor is behind the newest event.
  It takes two connections of the lease pool: `search text versions fill`, for its hold statements, batches and reads, and `search text versions fill hold renewal`.

**One shared listener per process.**
Every woken loop waits on the process's one `pglisten.Hub`, the shared LISTEN connection the document rooms' room sync is registered on too (named `dispatch-listener <process id>` in `pg_stat_activity`, logged under the owner `dispatch`), which holds one connection from the store's listener pool and LISTENs on every loop's channel beside the room-sync channels.
A channel is registered only for a loop that will run:
`dispatch_embeddings` only with an embedder, `dispatch_delivery_settings` only with NATS and the GitHub App, `dispatch_legion_settings` only with NATS, and `dispatch_github_read_attempts` only with a GitHub App configured.
No loop waits for the listener: each runs its boot pass whether or not it has connected, and keeps its due-time timers while it has no connection.
Postgres does not replay a notification sent while nothing listened, so the hub signals every loop after each successful LISTEN, the first included, and a change made while it was redialing (backing off 1 to 30 s) is caught up then.

**The GitHub intake** (`delivery.Intake`) checks each message's subject before it decodes anything:
only `notifications.github.<owner>.<repo>.pr.<n>`, with nothing after the number, `notifications.github.<owner>.<repo>.workflow.<file>.<action>` and `notifications.github.<owner>.<repo>.push.branch.<branch>` can carry a kind it handles, and every other subject
— checks, comments, issues, a push of a tag, job events, `pr.<n>.review` — is acknowledged with no decode.
A wanted message runs under its key: a pull request under its repository and number, read from the subject, a push of a branch under its repository, read from the subject, and a workflow run under its payload's `repo` and `run_id`.
The intake hands a push of a branch to the architecture importer, which imports every enabled component source on that repository and branch at once rather than at its next five-minute pass (`delivery.PushImports`, `architecture.Importer.Pushed`).
The intake binds its durable and runs whether or not `delivery_settings` holds a row (`Intake.Run`): a `pull_request` envelope's head row, a push of a branch and a completed CI-results run (below) read no setting, and only the delivery timeline's own work, a merged pull request's row and every other workflow run, waits for the settings (`Intake.route`).
It binds only once the settings cache's first read of `delivery_settings` has answered, whatever it found (`SettingsCache.Read`), so a deployment with settings never routes an envelope by the nothing the cache holds before that read.
Its durable asks for new messages only (`DeliverNewPolicy`), and a take-over that creates it with no start recorded creates it at the stream's next sequence, as an explicit start, so a first bind hands the intake none of the stream's retained history.
A take-over of a durable that exists starts it right after its ack floor, by the rule the session consumers read the floor with (`bus.AckFloor`), and a durable that delivers from the stream's first message (`DeliverAll`), has no start of its own and whose own delivered and acknowledged counts are 0 starts at the stream's next sequence too (`takeOverStart`, which says why each start is what it is).
A start past the stream's end, after the stream was cut or created again, is moved back to the first message the stream holds and logged at `ERROR`, as the session consumers move one (`withinStream`).
A durable lost while the intake delivers from it, deleted or gone with the stream's data, is logged at `ERROR` and created again right after the last ack floor the intake read of it, a start recorded in the hold's token so another holder creates it there too, and the envelopes published before the new create are delivered (`heldDurable.check`).
A push is no delivery fact: a push of a branch calls the importer once, a push of a tag calls nothing, and neither records an `issue.deployed` or moves the Delivery page's event freshness, `last_event_at` (`TestTheIntakeHandsABranchPushToItsImporter`).
A hand-off that fails is logged at `WARN` (`process event`) and the envelope acknowledged, as `Intake.deliver` does for a handler's error other than `ErrHeadNotStored`, since the importer's five-minute pass imports the source all the same.
The intake hands a completed run of `.github/workflows/ci-results-push.yaml` or `.github/workflows/ci-results.yaml` (an envelope whose `action` is `completed`) of a repository a project defaults to, under the name it has now, to the reader of CI-results runs, before it reads the delivery settings, for the first project by key that defaults to the repository (`Intake.readCIResultsRun`, `delivery.CIResults.Read`, CI reconcile above); the read writes no fact of the delivery timeline.
The listener relays the `workflow_run` of such a run whatever pull requests it names, where it publishes no other workflow run that names one (`contracts.GithubEnvelopes`), so a push run of a branch an open pull request has as its head reaches the intake too.
The envelope names the run and its attempt alone, and the reader reads every fact it records from GitHub, so a forged envelope can have Dispatch read a run, and never record one GitHub does not hold.
A recorded or a refused read is logged at INFO, `dispatch delivery: read a CI-results run`, with its `outcome`, `results` and `code`; a read that is pending, an attempt GitHub has not completed, and one that failed are logged at `WARN` (`process event`) and the envelope acknowledged with no read stored, since the CI reconcile pass lists each completed run no read is recorded of and reads it.
The hand-off and that recovery come in the same release, so no such envelope is acknowledged without a pass that reads its run: the pass's next listing stores the read of a run created since its watermark, and the next sweep, which goes on from where it stopped (CI reconcile, above), stores that of a later attempt of an older run.
Messages of one key run in delivery order, each after the one before has finished, since each fetches its pull request's or run's current state from GitHub and writes it, and run at once an older fetch could be written over a newer one;
messages of different keys run at once, at most 4, the durable's `MaxAckPending`.
Its durable's `AckWait`, `MaxAckPending` and filter subject are unchanged.
Every envelope is acknowledged once its handler has run, whatever the handler made of it, with one exception:
a `pull_request` envelope whose pull request's head row could not be stored at all is handed back to NATS instead, after `delivery.headWriteRedeliverAfter` (10 s), for as many as `delivery.headWriteMaxDeliveries` (30) deliveries of it, and acknowledged with an error at the last of them.
No reconcile pass repairs a head row that write did not reach, since the passes read only the rows a write left unread: a row never written is offered to no pass, and a row the write missed keeps the head of the write before it until the pull request's next event.
That hand-back is the process's own answer to the durable rather than the stop's, so it is made only while the process still holds the durable's hold and the hold records the deliver subject the envelope arrived on:
a process whose hold has lapsed publishes nothing, and the next holder's take-over, which recreates the durable at its ack floor, hands it that envelope once.
Once the stop has begun, it is withheld too unless NATS has taken the stop's drain on a live link and answers within `bus.ConnLockWait` (100 ms) that the connection is connected (`intakeDelivery.handBackOwn`), since a stop waits for the handler that makes it.
Outside any stop, the hand-back is published; on a reconnecting link between attempts it is refused at once (the bus sets no reconnect buffer) with an INFO line, and the envelope comes back after the durable's ack wait (`intakeTuning.ackWait`, 5 min) rather than after 10 s.
While an attempt holds nats.go's lock, the publish waits until the attempt ends.
A message whose acknowledgement NATS refused is handed back the same way.
The count the cap is measured against is the consumer's own (`NumDelivered`), so a take-over starts it afresh and the cap bounds the in-flight slots of one consumer rather than the deliveries of all time.
`Intake.StopDelivering` hands the durable over, and the intake's run loop calls it when the process stops, when its hold is lost, and when a check finds the durable delivering elsewhere.
It ends the subscription the bus client holds for it
— after the client has replaced its connection, the one the client bound on the new connection
— and gives up that subscription's registration on the client, so no reconnect binds it again and a later subscribe starts afresh (`bus.Client.DrainSubscription`).
On a live link it ends it by draining it, so the server delivers it nothing more while nats.go hands the callback what the client had already buffered;
with the link down it unsubscribes it instead, and nats.go then drops what that subscription had buffered without calling the callback at all, so those messages are not handed back and there is no drain to wait for — the take-over that follows recreates the durable at its ack floor, so the next holder is handed them at once (`takeOverConfig`).
Either way it holds every message waiting behind its key, and every message the callback is handed meanwhile, until no handler is running.
The messages in their handlers get until the stop's deadline
— `intakeStopBudget`, 15 s after `Run`'s context ends, armed when it ends
— to finish and be acknowledged; the handlers still running then are given up, their GitHub calls cancelled, and their messages negatively acknowledged.
Only then does it negatively acknowledge the held messages, so NATS redelivers them at once to the next holder, which can then not start a pull request's or run's next message while this process still works on the one before it.
The stop's drain and unsubscribe, and the acknowledgements and hand-backs of the handlers it waits for, whether begun before the stop or after, each wait for NATS at most `bus.ConnLockWait` (100 ms), since nats.go holds its connection lock through a reconnect's dial and handshake: a call NATS has not taken by then goes on without its caller (`callNATS`).
A hand-back publish NATS has not taken in that time is published once NATS takes it (`intakeDelivery.publishHandBack`).
The run loop releases the hold only once every hand-back the stop published has reached the server, which a flush of up to 1 s confirms (`heldDurable.handBacksReached`).
With one still pending at the stop's deadline, or a flush that does not answer, `Run` returns and the hold stays renewing on a goroutine of its own (`heldDurable.finalizeHandBacks`).
It releases only once the hand-back has reached the server and a flush on the connection it was written to answers, or once the connection has closed.
Each hand-back marks the intake client's connection until such a flush confirms it (`bus.Client.MarkUnconfirmed`, `bus.Client.ConfirmMarked`), and a marked socket is reset rather than closed, at `Client.Close` and when nats.go gives the connection up as stale and reconnects:
so the hand-back's bytes still in the kernel's send queue are discarded rather than sent after the release, and a flush on the new socket after a reconnect confirms nothing the old one could still send.
A socket that carries no unconfirmed hand-back closes normally, as every other bus client's does.
The release waits for every hand-back the connection carries, not only the latest delivery's: a take-over the intake made again under the same hold can leave an earlier, stopped delivery whose hand-back no flush has confirmed, so a stop whose latest delivery handed nothing back still flushes while the connection carries a mark (`bus.Client.CarriesUnconfirmed`), and a flush confirms only once every marked hand-back has been taken and none was marked behind its PING.
A hold lost meanwhile — its renewals failing, as when the database is out of reach — cannot be kept, so the intake severs its NATS connection instead (`heldDurable.severHandBacks`, `bus.Client.Sever`):
it resets the connection's sockets without waiting for nats.go's lock, so neither a publish waiting behind a held write nor what the kernel had not sent reaches the server, and the bus client dials a new connection.
The hold reports itself lost `intakeHoldMargin` (2 s) before its row lapses, so the sever comes before any standby can recreate the durable.
Every delivery made under a hold has a watcher of that hold of its own (`heldDurable.watchLoss`), which does this on a goroutine nothing else of the intake blocks: at the loss it seals the delivery and severs unless every hand-back it made has landed and a flush answers within 1 s.
The watcher ends once the delivery's stop has sealed it with nothing handed back, or once a flush confirms its hand-backs, so the take-overs an intake makes again under one live hold (after a create or a token write that fails, or a check that finds the durable elsewhere) leave no goroutine behind; a stopped delivery whose hand-back is still unconfirmed keeps its watcher until the loss.
The sever reaches the connection without the bus client's own lock, which a caller holds while it waits for nats.go's, and a socket whose write failed is reset when nats.go closes it, so its unsent bytes are dropped too.
Dispatch shutdown closes that client, which resets each socket that still carries an unconfirmed hand-back, then waits for the finalizer to release the hold through the still-open pool.
Each intake's client writes with a 5 s deadline (`delivery.IntakeWriteDeadline`, nats.go's `FlusherTimeout`), where nats.go's default is a minute: a write to a frozen link holds nats.go's connection lock, and `Client.Close` and nats.go's ping timer wait for that lock.
A reconnect attempt through a frozen link holds the lock too, through its dial and its handshake, each bounded by the bus's 5 s connect timeout.
`Client.Close` waits behind each write queued on that lock, each up to 5 s while the link takes no byte, so no fixed time bounds the close (`delivery.IntakeWriteDeadline` says why).
The close and the release normally finish inside the shutdown reserve, and after the close the finalizer can spend up to the [intake hold renewal interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) releasing the hold.
A process killed before that ends the renewal with its connection, and the standby takes over at the lapse, up to the hold's TTL after its last renewal:
a hand-back that reached the server after a standby had recreated the durable would move that message's pending entry on the standby's consumer.
Every one of those answers, a given-up handler's, a held message's and one a refused acknowledgement makes alike, passes one rule (`intakeDelivery.handBack`).
Outside any stop, the hand-back is published; one made while a write holds nats.go's lock is left running and lands when the lock frees, and one on a reconnecting link is refused at once and comes back after the ack wait.
Once the stop has begun it is withheld unless NATS took the stop's drain on a live link, and after that, withheld when NATS does not answer within `bus.ConnLockWait` that the connection is connected:
nothing then says when the server has the subscription's interest gone, and a hand-back would wait for the reconnect.
It is withheld too once the hold's loss deadline has passed, as the head-write hand-back above is:
from that moment the durable the answer names may be one a take-over has recreated, where it would move the new holder's pending entry for that message and have it delivered a second time.
A holder whose stop runs on past the lapse — one frozen and resumed, one whose handler was given up a margin after the deadline — begins no new hand-back, and the take-over's recreate at the ack floor hands messages it left outstanding to the new holder once.
A hand-back that began before the lapse may still be waiting on NATS, and the hold is released only once each such hand-back has reached the server, as above.
Last it waits for a drain it began to end, cut short by that deadline or by a read of whether NATS is connected, made every 10 ms while it waits, that does not answer within `bus.ConnLockWait` or answers that it is not: nats.go ends a drain under its connection lock, which a reconnect attempt holds.
Cut short, it unsubscribes, with an ERROR line, and what nats.go had buffered for the subscription is not handed back and waits for the take-over; on a slow but healthy link, one read that takes over 100 ms does that.
Once the stop's drain has ended, or it has unsubscribed, no hand-back of that subscription begins any more (`intakeDelivery.seal`):
an unsubscribe does not wait for a subscription callback that is still running, and a callback handing back a message the client had buffered is either admitted and counted before the run loop decides to release the hold, which then waits for it, or withholds its hand-back (`intakeDelivery.admitHandBack`).
The run loop then releases the durable's hold once its hand-backs have reached the server, so a standby takes it over at once rather than at the hold's lapse.
A take-over under way when the context ends — a standby's poll
— spends the same deadline rather than starting one of its own:
its own bounds (`takeOverFinishWithin`, 10 s, and the hold's deadline) end it inside that budget, and no attempt starts once the context has ended.
The server's shutdown waits for `Run`'s stop, which begins at the signal and gives handlers 15 s from it, then closes the intake client and waits each pending hand-back finalizer before it deregisters the process and closes the database pool.
That wait can outlive the usual shutdown reserve only while `Client.Close` waits for nats.go's lock, behind the writes queued on it, each until the 5 s write deadline (above), or behind a reconnect attempt's dial and handshake; a kubelet kill then ends the client and renewal, and the hold lapses.

### The Legion state intake

The Legion state intake (`legion.Intake`, `internal/dispatch/legion/intake.go`) takes every Legion daemon's state events from the durable `legion-state-events` on `notifications.legion.*.state`, under a hold as the GitHub intake's is (`delivery.NewHeldDurable`), and runs whenever the process has NATS, with or without the GitHub App.
A daemon publishes one message for each transaction it committed that moved what Dispatch observes: an issue's phase, tree, slot, wait or step role, a role's claim, the admission block, or its boot.
An issue's step role (`stepRole`) is the role of the deployment whose step the issue runs or is held from, so a move from one step of the deployment to another, which moves no phase, publishes a message that names the step role.
Each message names the store its sequence is counted in (`stateId`, which the state route serves as `daemon.stateId`), and the intake applies no message of another store than the one its starting point read, and no message at all while no good whole read has given the project's cursor a store.
A write of the project's Legion setting that names another daemon, and a delete of the setting, record the store the cursor held as the store of the daemon the setting named before, with the URL the cursor followed (`legion_event_cursors.previous_state_id`, `previous_state_url`).
The intake finishes each message of that store unapplied while the cursor holds no store or another store, and logs `legion intake: a state message of the daemon the project's Legion setting named before is dropped` at INFO, at most once an hour for each project.
Such a message runs on the project's runner, as every message does: it waits behind a whole read in flight, for one `legion.RequestTimeout` at the most, and is judged against the cursor that read leaves.
It calls for no read of its own, and holds one only as a message past the cap below: where a read is owed, is due and no message holds it, it asks for that read, at most once a minute, whatever store the cursor holds, and the intake acknowledges it and makes the read on the project's runner after it.
It asks whatever store the cursor holds because the setting's own daemon can be redeployed into that store, and its messages then carry that store's id, so the intake cannot tell them from the old daemon's; it adds no reason to the read it asks for.
A good read that gives the same store clears both columns.
A write back to the URL recorded names that daemon again and clears both, so its messages then hold and make an owed read as every message does.
A good read made for a message of another store that finds the cursor's store unchanged marks that message's store as no daemon of the project (`legion_event_cursors.foreign_state_ids`, 8 stores at the most), unless it is the store the setting named before, which stays recorded as that store and is never marked (`cursor.marking`), and the intake finishes that store's later messages as it finishes the messages of the store the setting named before, logging each drop as one of another store (`legion intake: a state message of another store than the starting point's is dropped`, at INFO, at most once an hour for each project).
A boot of a marked store, or of the store the setting named before, while the cursor follows the setting's daemon in another store a read verified, calls for a `store` read in place of being dropped, on the project's runner and past the cap below alike, so a daemon that a redeploy started behind the setting's URL in that store is found again; a good read that finds the store takes the mark off, or clears the record of the store the setting named before.
Every write of the setting that resets the cursor clears those marks.
A write that names another URL, or a delete of the setting, while a message holds the owed read ends that hold, whatever daemon the cursor followed, none included, and records that message as released (`legion_event_cursors.released_holders`).
At that message's next delivery while the project has a setting the intake acknowledges it unapplied, takes its record out and no other, marks its store as no daemon of the project unless it is the store recorded or the cursor's own, and logs `legion intake: a write or a delete of the project's Legion setting ended a state message's hold of the owed whole read, so it is acknowledged unapplied` at INFO.
When a record is added and when it goes, a delete and the oldest of more than 8 included, is the rule of `cursor.reset` (`internal/dispatch/legion/cursor.go`), the one place it is stated in full.
A message whose events do not run from its `firstSeq` to its `seq`, one sequence each, does not decode: the intake logs it at ERROR, acknowledges it and moves no cursor.
A transaction whose events pass 900 KB goes out as consecutive messages, split between events (`stateMessageBound`, `packages/daemon/internal/daemon/outbox.go`), and each of them but the last carries `more: true`.
The intake holds those parts in `legion_event_parts` and applies the events of all of them in one batch when the last part arrives, so no row holds a value of a transaction that did not arrive whole.
Messages run under the project their payload names, one at a time per project, and each transaction applied writes the fields it moved, one `legion_reads` row of kind `events` and the project's cursor (`legion_event_cursors`) in one transaction, whose commit wakes the project's board (`legion.StateChannel`).
A project keeps at most 16 messages waiting on its runner, the one running included (`stateMaxWaiting`).
A message that arrives while 16 wait runs beside the runner and makes no read: it owes a read, since its events may be past the snapshot of the read in flight.
This holds for a message of a store the cursor drops too, while a whole read of the project is in flight, since that read can find the store behind the setting's URL and the cursor then takes its later events; and for a boot of such a store that calls for a `store` read (above), read in flight or not, which owes that `store` read as any message of another store does.
The first such message since the read in flight began holds the read after it, even where another message held the read in flight, and goes back to the stream until a minute after the read in flight began, 1 s at the least.
Each later one joins that read: the intake acknowledges it, keeps its `seq` as the highest skipped in its store (`legion_event_cursors.skipped_state_ids` and `skipped_seqs`, 8 stores at the most), and logs `legion intake: a state message is dropped while its project's runner has the most messages waiting and a whole read is owed` at INFO, at most once an hour for each project.
A good read whose store has a skipped `seq` above its `stateSeq` still owes the gap read, whatever it was made for, and the first message past the cap holds it;
a good read whose skipped record holds another store, one that the cursor it leaves does not drop, still owes the `store` read and each reason the messages past the cap added, and the first message past the cap holds it too;
otherwise the read clears the reasons the messages past the cap added, and that message's redelivery is judged as any other message's.
Every whole read empties the skipped sequences as it begins, since it holds every event published before it, so what a read finds there as it lands was skipped while it was in flight;
a good read empties them again once it has decided, a failed read keeps them, and a write of the setting that resets the cursor empties them.
A project with no cursor yet is given one that follows no daemon both by a message past the cap and by the record of a whole read, before either computes what it writes, so the two take turns on the row and neither writes over what the other recorded.
So a project in a read that its daemon does not answer holds 17 messages of the durable's window of 256, and 15 such projects leave room for the messages of every other project.
It reads a daemon's `GET /legion/v1/state?view=observed` whole, on the same project's runner, only where the events cannot carry the state: a project with no starting point, at a take-over, at a write of its Legion setting (`dispatch_legion_settings`, on the shared listener above) or at its next message;
a boot event that does not follow the cursor, or whose `schemaVersion` is not the one the cursor holds;
a message past a gap the stream no longer holds, or a message that does not continue the parts held for it;
a message of another store, so a daemon whose store was replaced is found again;
a message the database refuses for good (a Postgres error of SQLSTATE class 22 or 23), which the intake does not try again in place and logs as `legion intake: the database refuses a state message for good, so it is finished and the project is read whole` at WARN, with the `sqlstate`, on the delivery that acknowledges it;
and a read owed since one failed.
The observed view carries only the members the intake decodes, and a daemon of an earlier build ignores the query and serves its whole state, which the intake reads the same way.
A whole read waits up to 60 s (`legion.RequestTimeout`) and reads at most 64 MiB of the answer (`legion.ResponseLimit`).
An answer over the cap is a failed read.
An answer that declares a `Content-Length` over the cap is refused with that length before any byte of it is read, and any other answer is read one byte past the cap at the most and refused once it reaches that byte (`readBounded`, `internal/dispatch/legion/client.go`).
The read's `legion_reads` row names the cap and that size in its error, the declared length or the 64 MiB and one byte where the read stopped, and its `bytes` is that size, or 2,147,483,647, the most the integer column holds, where the size is larger (`readBytes`).
A project's whole reads start at least a minute apart (`legion.ReadRetryAfter`), whatever their reason, the starting read included: the cursor keeps the start of the project's newest whole read (`legion_event_cursors.last_read_started_at`), which every whole read writes before it calls the daemon, so a read that a stop cuts short keeps its start, and which no write or delete of the setting resets; a good starting read holds back the read after it as every read does.
A message that calls for a read inside that minute makes none: the cursor records the read owed with the message's reason (`legion_event_cursors.read_reasons`).
The first message that owes the read goes back to the stream unacknowledged, with a redelivery delay of the time left in the minute, 1 s at the least (`holdAtLeast`, `delivery.HeldMessage.HandBackAfter`), and the cursor names it as the read's holder (`read_holder`), so its redelivery makes the read;
every later message that joins the owed read is acknowledged.
On the project's runner the holder's redelivery makes the read whatever store the holder is of, a store the cursor drops included, and a holder whose read is not due yet goes back to the stream again; a redelivery past the cap, beside the runner, makes none and goes back to the stream for the time left in the minute, 1 s at the least, due or not, and the cursor counts that hand-back (`judgeCrowded`, `cursor.readFor`).
The cursor stops naming a message as the holder after a good read that leaves no read owed (`cursor.afterRead`), after its tenth hand-back (below), when the first message past the cap since a read in flight began takes the hold of the read after it (above), at a write of the setting that names another URL or a delete of the setting (above), and when a process of an earlier build keeps the intake from the starting point the holder calls for (below).
A delivery that goes back to the stream logs `legion intake: a state message goes back to the stream until its project's owed whole read is due` at INFO as its last line, with the read the message calls for as `reason`, its `delivery` count, its `handBack` count and its `delay`, and logs neither the refusal of a message nor any line of a message acknowledged unapplied.
A read that delivery made before it went back logs its own line first (`legion intake: whole read`, below).
A read that fails sends the holder back until a minute after that read began, 1 s at the least, at most 10 times in all (`stateMaxHolds`).
The cursor counts these hand-backs (`legion_event_cursors.read_holds`), so a take-over, which creates the durable again and starts the message's own delivery count again, does not start the count again, and neither does a write of the setting's own URL (below).
The holder's delivery after its tenth hand-back is acknowledged, whatever its read comes to: on the project's runner it makes the read first where the read is due, as each of its deliveries does, and past the cap it makes none (above).
Where the read was not due, or the read leaves a read owed while the cursor still names that message as the holder, the cursor names no holder from then on, and the intake logs `legion intake: a state message went back to the stream the most times allowed for its project's owed whole read, so it is acknowledged and the read stays owed` at WARN, with its `handBacks` count (`cursor.readFor`).
A good read that leaves no read owed clears the holder as every such read does, and that delivery logs no such line.
A failed read that no message holds waits for the project's next message, boot, settings change or take-over, which makes it once the minute is over: a failed starting read that no message made is one, and so is a read whose message went back 10 times.
A settings change or a take-over makes no read of a project whose owed read a message holds, the starting read included: it joins that read, which the holder's redelivery makes, and queues nothing.
A write of the project's Legion setting either leaves the cursor as it is or resets it.
A write of the URL the setting names already, while a message holds the owed read, leaves it as it is, whether the cursor follows that daemon or no daemon yet: that message's read is the whole read the write calls for, and the count of its hand-backs goes on.
Every other write resets it: the cursor follows no daemon, with no read owed, no holder, no store marked and no held parts, and it keeps the start of the project's newest whole read.
So the project has no starting point until a whole read of the setting's URL is recorded, which the write's wake makes where that read is due and no read recorded first has given the project one.
A whole read of the setting's URL that is in flight as a write of that same URL lands, the holder's read among them, is recorded as any read once it lands, and stands for the read the write calls for: the write's wake runs behind it on the project's runner and makes no starting read after it (`recordWhole`, `cursor.afterRead`).
Where the project's newest whole read began less than a minute before the wake or a take-over, the starting read is not due: where no message holds it, that wake or take-over queues the project's starting point once more for the end of the minute, one deferred call each, and a message that arrives meanwhile holds the starting read as any owed read.
A delete of the setting resets the cursor as a write of another URL does and keeps its row;
its wake reads nothing, since the project has no setting, and a write after it makes its starting read a minute after the project's newest whole read began at the soonest.
`resetCursor` and `cursor.reset` (`internal/dispatch/legion/cursor.go`) hold the whole rule, and rows 6.1 to 6.5 of dispatch://INFRA-3931/artifact/read-rule-cases-md give its cases.
The durable sets no `MaxDeliver`, so the server never drops the holder, and its two-minute ack wait is past the longest delay.
While the holder waits, the durable's ack floor stays below it, so a take-over, which creates the durable again at that floor, replays every message after the holder.
A read waits 60 s at the most and the minute counts from its start, so the bound of 10 hand-backs holds the floor for about 11 minutes at the most, whether or not the daemon answers its reads and however many take-overs come meanwhile, and a take-over replays at most that long of messages, but for the one case `stateMaxHolds` (`internal/dispatch/legion/cursor.go`) names: a released holder whose record 8 newer records pushed out, which may then hold a read again.
So a project has at most one whole read in flight and at most one owed, a burst of messages that call for reads holds at most 17 messages of the durable's window for one read at the most, and a project that owes a read with none in flight holds one message of the window at the most for it, its holder.
Where a message holds the read, a project that goes quiet is at most a minute behind, and its message tries a read that fails again at most 10 times, a minute apart, before the read waits for the project's next message, boot, settings change or take-over.
While a read is owed, the intake applies a message that follows the cursor, and drops a gap, a boot that does not follow, a part that does not continue the held parts and a message of another store, since the owed read holds their events.
A whole read that fails keeps the parts held, and a good one deletes them, since its snapshot holds them.
A message whose first sequence is still past the next one after a good read it called for is no event of the daemon read, since the daemon commits each event before it publishes it.
The intake drops such a message too, and logs each drop at INFO, at most once an hour for each reason and project.
The intake takes no starting point while a Dispatch process of an earlier build is in the fleet: a `server_processes` row at `legion_state_intake` 0 that heartbeated in the last 10 minutes (`processes.EarlierLegionIntake`), since that build still reads each daemon whole every minute.
Meanwhile a message of a project with no starting point applies nothing.
Where the starting read is due, the message is finished, and where the cursor names it as the holder, the cursor names no holder from then on; where that read is not due yet, the message holds it as any owed read, and its redelivery is judged again (`Intake.applyMessage`, `Intake.startBlocked`).
The next message, settings write or take-over after that process has left takes the starting point.
No recurring timer reads a daemon.
Each whole read the intake records logs `legion intake: whole read` at INFO, with the first reason it was owed for as its `reason`, every reason it joined as its `reasons`, whether it was good as `ok`, the read's start on Dispatch's clock as `started`, the time `last_read_started_at` keeps, and, for a failed read, its `error` (`finishWhole`).
A read whose setting no longer names the daemon it read when it lands records nothing but its start, and logs `legion intake: the Legion setting changed during a whole read; it is not recorded` at INFO instead; a read that the intake's stop cuts short records only its start too, and logs neither line.
It stops with the two delivery intakes, under the same 15 s from the signal, before the shutdown closes the database pool.

## Database migrations

Boot applies `internal/dispatch/store/migrations/*.up.sql` in version order and records each version in `schema_migrations`, which it creates under the runner's advisory lock, so processes booting together against an empty database migrate one after the other.
Version 8 is an empty file: that version was recorded from Go by the one-time conversion of pre-Proof `Y.Text` rooms and offset anchors into Proof trees and mark anchors, which every deployed database has already run.

**A migration must leave the release before it able to read and write the schema.**
A rolling update runs the old build and the new build against one database at once (Running more than one process, above), and the old build applies no compatibility shim:
nothing at boot refuses a schema newer than the binary knows, since the runner applies the versions it has not recorded and judges only the versions it has a file of (`internal/dispatch/store/store.go`, `migrate`).
A later release records the identity of each version's first file (`pgmigrate.Migration.RecordedIdentity`, "A recorded version under another file" below), so what it records of a version the old build has a file of is an identity that file accepts.
So a schema change is expand-then-contract across two releases.
The expanding migration adds, with a default or a backfill, and the release that ships it writes both shapes;
the contracting migration — one that drops, renames or narrows — ships no earlier than the next release, once no running build reads the old shape:

- A `not null` column is added with a default
  — a constant default rewrites no row — and the release that ships it writes the column on every insert;
  the release after it may drop the default, once no build inserts a row without the column.

- A rename is two migrations in two releases:
  the new column added and filled (a backfill for the rows already stored), its release writing both columns, then the old column dropped a release later.
  One `alter table … rename column` breaks every statement the earlier release still sends.

- A narrowing — a type made smaller, a nullable column made `not null`, a check added
  — ships behind a release that writes only the values the narrower shape admits, and narrows in the release after it.

No migration is an exception to that rule: a change that cannot be written that way is split into releases that can, so no release stops every server process.
`0113`, `0117` and `20261111210103` below were each deployed with no server of the earlier release running, under an exception this rule no longer has (`20261111210103` ships in `legion-envoy-v30.11.0`), and a deployment still on a release before one of them crosses it once that way, before it runs more than one replica.
So a release from a build below `20261111210103` onto this one or any later one is stop-the-world: stop every server process of the old release, then start the new one.
The two-build guarantee does not cover that release, and it is an outage for as long as the migration and the new release's start take; it covers every release after it.
The pre-deploy census ("Pre-deploy census" below) is unchanged by that rule and still applies to every migration:
it is taken before any migration of the release applies, and a census that refuses fails the deploy before the service moves.
The rule in brief is `internal/dispatch/store/README.md`, beside the migrations directory rather than in it, since the loader below refuses a set holding a file named anything else.

**A column that holds a credential, or a hash of one, is on the list of columns that the deployment's read-only database login does not read before the release that adds it reaches that deployment's production.**
A migration that adds such a column names it, in its pull request, to whoever keeps that list, so that it is on the list by then.
That login reads each table a later migration adds from the moment the table exists, so a column that is not on the list is readable through it from the first deploy of the release that adds it.

A migration added from now on is named `<UTC timestamp>_<name>.up.sql`, the timestamp the moment its author created it, `YYYYMMDDHHMMSS` (`date -u +%Y%m%d%H%M%S`), with its census as `<same timestamp>_<name>.census.sql`.
The numbered versions are the sequence the set grew up with;
every one of those files keeps the number it landed with, and no number is added again:
the series closed at `0161_delivery_run_warnings.up.sql`, which `migrationid` records once for Dispatch, and a set holding a number above it is refused (`migrationid.Check`), so a branch that takes the next number fails on its own, before it merges.
Two pull requests open at once used to take one number each and collide only when the first merged
— nothing conflicts in git — while two timestamps taken a moment apart belong to their own authors.
The version is the file name's leading digits read as a number, as before, so every timestamp orders after every number and timestamps order among themselves by time.
A 14-digit version is past what an `integer` column holds, so `schema_migrations.version` is a `bigint`.
A database created before the change keeps its `integer` column until a boot whose set holds a timestamped migration, which widens it once, in the same locked transaction that creates the table (`prepareVersionTable`):
a boot with no timestamped migration leaves it alone, because the release before this change reads `max(version)` uncast and would fail that read once on every connection that prepared it while it still serves.
So this release is rolled out before any release that carries a timestamped migration:
a deployment that skips it costs the release it replaces one failed `/healthz` schema read on each connection that prepared the uncast read, which pgx then drops.
`schema_version` in `/healthz` is still `max(version)`, the highest version applied
— which is not proof that every version below it is applied, since a migration can merge below one a database already has.
The auto-deployer's rollback guard compares the whole set of recorded versions for that reason, rather than `max(version)` (`packages/envoy/deploy/README.md`, "Auto-deployer").

A migration that merges below one a database has already applied still runs there, exactly once, at the next boot:
the runner applies every version `schema_migrations` does not record, not only those above the highest it does, normally in its own transaction with its version row (`TestMigrateAppliesAMigrationThatArrivedBelowOneAlreadyApplied` and the proofs beside it in `internal/dispatch/store/migrate_out_of_order_test.go`).
Within one boot the runner applies the versions the database lacks in version order, so a fresh database applies the whole set in that order;
but a deployed database applies a migration when the release carrying it deploys.
If T2 deploys before T1 merges, that database applies T2 then T1 while a fresh one applies T1 then T2.
So a migration must not depend on its order relative to one written in a concurrent pull request, another branch open at the same time;
one that needs another's effect is written after that one has merged.

The runner applies every version it has not recorded, so before it touches the database it reads the whole directory the binary embeds (`pgmigrate.LoadBuilt`, every check `pgmigrate.Load` makes but the parse of non-transactional migrations below) and refuses to start, applying nothing and naming every file concerned, when two migrations share a version (it would apply the first and skip the rest as already applied;
keep the version on the file that merged to `main` first, since a database may already have applied it, and give each of the rest the UTC moment it was created), when a file is named other than `<version>_<name>.up.sql`, `<version>_<name>.down.sql` or `<version>_<name>.census.sql` (a `.down.sql` is a rollback script an operator runs by hand, and a `.census.sql` is the migration's census, "Pre-deploy census" below;
each needs its `.up.sql`), when a census is not one `select` or calls a function it may not (below), when a version is not decimal digits of a positive number the `bigint` column holds, and when a file cannot be read.
The directory is embedded with `all:`, which keeps a name beginning with `_` or `.`, so such a name is refused like any other.
An editor's swap file therefore stops a locally built `envoy-dispatch` from booting, and fails the store's tests, until it is removed, and a binary built while it was there keeps refusing to boot until it is rebuilt;
Vim writes its swap file beside the file it edits by default.
What no directive embeds, such as a symlink, a `.git` or a hidden name Go's module paths refuse, never reaches the runner, so only the store's tests catch it (`pgmigrate/pgmigratetest.CheckEmbedsEveryFile` names each cause).
Versions are applied by their number, not by file name, and the store's tests require every file on disk to be embedded (`TestEveryMigrationFileIsEmbedded`) and the identifiers to be the numbered migrations 1 to the number the series closed at (recorded once in `migrationid`), each taken once with none above it, and a real UTC instant above them (`TestMigrationSetTakesNumbersThenTimestamps`, `migrationid.Check`), both reading file names alone.

**A recorded version under another file.**
`schema_migrations` records three facts of each applied migration beside its version.
`name` and `checksum` hold an identity: a file's name, without its directory, and the sha256 of its whole text, in lower-case hex.
For a file with no `-- replaces:` line that identity is the file's own; for one with them it is the one its first line names, the version's first file (`pgmigrate.Migration.RecordedIdentity`), so every release whose file of the version is in the chain accepts it.
`applied_checksum` holds the sha256 of the text the runner applied, so a database that ran an edit of the file this build does not hold, such as another branch's, is told apart from one that ran this build's text.
A row the runner fills, which an earlier runner wrote, records no applied text, since nothing says which text ran.
The runner adds the nullable columns itself to a table an earlier runner made, in the locked transaction that creates the table (`prepareVersionTable`), reading the columns first so that the `alter table` runs once per database:
it takes `ACCESS EXCLUSIVE` on `schema_migrations`, and its wait is bounded by [`pgmigrate.LockTimeout`](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
A wait that outlasts it, behind a `pg_dump` or a census, rolls the transaction back and tries it again, up to `pgmigrate.LockTimeoutAttempts` times with a pause between, as a migration is tried (`pgmigrate.RetryVersionTableLockTimeouts`); a holder that outlives every attempt fails the boot with the lock-timeout error, not a refusal.
Adding the columns is a catalog change that rewrites no row; where the same boot also widens the version column (above), once, for a table from before the timestamps, the one statement does both, and the widen rewrites the table's few hundred rows.
Every statement the release before it sends on the table names its columns, so that release serves beside it while it rolls, and the rows it writes record no name.
In the same transaction, before it applies anything, the runner reads every row and judges it against this build's file of the row's version (`pgmigrate.Reconcile`):

- A row whose name is null, which is every row a runner before this one wrote, and one written by hand, is filled with the recorded identity and never refused; a name that is not null, the empty string included, is judged like any other.
  Each fill logs `pgmigrate: recorded the identity of a migration applied before the runners recorded identities` at INFO, with the table, the version, the name and the checksum.

- A row whose identity is neither the file's own nor one its replaces lines name is refused.

- A row whose identity passes, but whose applied text is neither the file's own text nor one its replaces lines name, is refused: the database ran an edit of the file this build does not hold.

- Any other row passes and is left as it is: the release that recorded it still finds what it records there and boots, as a rolling update and the auto-deployer's version-only rollback need, on a database an earlier release created and a later one migrated forward (`TestTheReleaseBeforeBootsOverADatabaseTheNextReleaseBootedWithAReplacedFile`).
  A second edit of the same file keeps the first replaces line first and adds one naming the first edit's identity after it, so the chain covers every text a database may have applied, and the recorded identity stays the version's first.

- A version no file of the build has is left as it is, as before: an image rolled back meets the versions a later one recorded.

The refusal names the version, what the database records and what the build's file is, and both ways out:

```text
migrations refused, none applied: version 20261117022936 is recorded as 20261117022936_legion_current.up.sql sha256:<recorded>, and this build's file of version 20261117022936 is 20261117022936_legion_current.up.sql sha256:<file>: if this database ran another branch's or an earlier commit's migration, or an edited schema migration, reset it (drop it, create it empty and let the server migrate it); if the edit is intended (a replaces line accepts this database as it is, so it is safe only when the edit changes no schema (a comment, say); a database that ran an edited schema migration is reset instead), add this line to 20261117022936_legion_current.up.sql, after the replaces lines it has (its first replaces line names the identity version 20261117022936 first shipped with): -- replaces: 20261117022936_legion_current.up.sql sha256:<recorded>
```

A file whose replaces lines name other identities adds `, whose replaces lines name only <identity>` after its own.
A refusal of the applied text reads `version <v> is recorded as <identity>, which this build's file of version <v>, <file>, accepts, but the text applied under it has sha256 <text>, which neither that file nor its replaces lines name`, and offers the lines that would accept that text.
The runner gives the key back between that judgment and each migration, so another process can record any version in between: before it applies a migration, the runner judges every row again against its whole set, and applies nothing while any row is refused, in either apply mode.
Such a refusal reads `apply migration <version>: check migration: version …`, and the migrations the boot applied before it stay applied.
A lock timeout, or a failed read or write of the table, reads `read or record what schema_migrations records, none applied: …` instead, and asks for no reset.
The runner takes that step only for a migration the judgment above did not read as recorded.
A version that judgment read, in the transaction that judged every row of the table against the whole set, is applied, so the runner takes no locked transaction or connection of its own for it, where before it took one for every migration of the set: a boot of a migrated database now takes the prepare's transaction alone, and a deployment's boot takes it plus the migrations the release brings.
A migration the judgment did not read as recorded still goes through the whole path above, so a version another process records in between is still found there (`TestABootJudgesOnlyTheMigrationsItsPrepareDidNotReadAsRecorded` counts the judgments, and `TestMigrateAppliesNothingWhileAnotherBootRecordsAConflictingVersion` holds the refusal).
What the operator does:

- A database that ran another branch's or an earlier commit's migration, or an edit of one, such as a development database or a preview stack's, holds a schema this build never wrote: reset it, by dropping the database, creating it empty, and starting the server, which migrates it from the first file.
  This includes a fresh preview or development database that a newer build created and an older build then boots: the older build refuses it, and you reset it.
  It includes too a development or preview database whose rows recorded no name when a branch's build first booted it under this runner, where that branch edits a migration in place and its file does not yet declare main's identity of it in a replaces line: the boot filled the row with the branch's own identity, not main's, and main refuses that identity, so you reset it.
  A branch whose edited file already declares main's identity, as the pre-merge check requires, fills the row with main's identity, and main boots on it.
  A production database meets this refusal only on a rollback by hand to a release it never ran, one older than the release that first applied a migration it holds; roll back only to a release the database ran, as the auto-deployer does, which rolls back to the image that was running, and only when the deploy applied no version.

- A file renamed, or edited on purpose in a way that changes no schema (a comment, say), whose schema the database already holds, takes the line the refusal names, alone on a line of its own and outside every literal; in a `-- pgmigrate:non-transactional` file it goes after the marker, which stays the first line, and the loader refuses a file whose marker stands on any other line, naming it, since such a file would run in a transaction.
  A replaces line accepts the database as it is, so an edit that changes the schema takes none: a database that ran the earlier text would lack the edit's tables or columns, and is reset as above.
  The first replaces line names the identity the version first shipped with, and a later line goes after the ones there, in their order; the next boot accepts the row as it is.
  The line names a `<version>_<name>.up.sql` of the file's own version and 64 lower-case hex digits, and the loader refuses the whole set, naming the file and line, for a line that begins `-- replaces:` and is written any other way, and for one that Postgres reads as part of a string literal, a dollar-quoted body or a continued string, where it would declare nothing.
  A line ending in a carriage return, as a file with CRLF line endings has, is read without it.
  Before the merge, the `envoy-go-build` job compares every migration the base already holds with the head's file of the same version, building `./internal/pgmigrate/cmd/edited-migrations` and running it with `--base <commit>` (built and run, it exits 2 when the check could not be taken; `go run` reports every failure as exit 1).
  The base is the first parent of the commit the run tests, on a pull request and in the merge queue; on the bypass check's run at main's tip (`main-bypass-check.yaml`, whose push can carry several commits) it is the commit main pointed at before that push, passed as ci.yaml's `migration-base` input, and a dispatch on main that names none fails the check.
  On a dispatch of another branch that names none, the base is the branch's merge base with main (`.github/scripts/edited-migrations-base.sh` picks the base for each run).
  It fails a head file whose first replaces line is not the base's first identity, a head file whose replaces lines do not begin with the base's, in the base's order, then one naming the base's file itself, name and checksum, since each of those is an identity or a text a database the base accepts may record, and a base file whose version the head no longer has a file of, each naming the lines to begin with, so the pull request that edits an applied migration, a comment included, meets the refusal before any database does.
  A revert of an edit is refused there too, since a database the edited release created applied the edit's text: the revert keeps the replaces lines.

**The limit.**
A release cannot accept a text it has never seen, so it refuses a database whose migration a later release applied from an edited text: a database that a later release created from empty when that release had edited a migration, and a production database that skipped the release which first shipped a migration, rolled back by hand to that release.
A release boots on a database a later release filled, since a fill records the version's first identity and no applied text.
That is the same row a development database leaves when it ran another branch's edit, and refusing it is what this check is for.
A production database is created once and booted by every later release, so a rollback onto it to a release it ran, and a rolling update over it, still boot: a later release applies no version the earlier one holds, and leaves each row's applied text as it was.
A fill records the file of the build that boots, not the text the database ran, so an edited text a database ran before the runners recorded identities is not detected: the first boot of this runner records its own file's identity for that version, and refuses nothing.
The two-build tests build their database the same way, in production's order: the previous release migrates it from empty, then this tree migrates it forward, and the previous release boots on that (`laneDatabase`, `cmd/dispatch/twobuild_harness_test.go`); the browser step starts the previous release first for the same reason (`packages/dispatch/e2e/harness-listeners.ts`).
So a pull request that edits a migration the previous release holds, with its replaces line, keeps that lane green, as it keeps production booting (`TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration`, whose control is a database the pull request's tree migrated from empty, which the previous release refuses).

Every row a runner before this one wrote has a null name, so a database's first boot of this runner fills each one with the identity this runner records of its file, and refuses none.
A migration edited in place after this runner's first release needs its replaces line, which the pre-merge check requires.
`DATABASE_URL=<url> envoy-dispatch versions`, run as a one-off task of the image about to roll out, reads in a read-only transaction what that image's next boot would do with each row, and exits 1 when a recorded version has no file, a row would be refused, or the table records nothing on the connection's `search_path`, which it reports as `NOTHING CHECKED` rather than as a clean check (`pgmigrate.CheckVersions`); a `search_path` that names no schema is an error, exit 2.
`envoy-broker versions` is the broker's, signing in as a broker pod does (`docs/site/src/content/docs/broker/operate.md`).
The pre-deploy census (`envoy-dispatch census`) reads only which versions are recorded, and judges no identity.

A file whose first line is exactly `-- pgmigrate:non-transactional` runs outside a transaction (`pgmigrate.ExecNonTransactional`).
The store's test `TestTheEmbeddedMigrationsPassEveryCheckLoadMakes` holds the embedded set to `pgmigrate.Load`, which accepts that marker only on one non-unique `CREATE INDEX CONCURRENTLY IF NOT EXISTS` statement, parsed as PostgreSQL parses it; UNIQUE indexes, multiple statements and other commands refuse the whole set there.
A start does not repeat that parse, which compiles libpg_query's WebAssembly, for a set that cannot change after the build: a marked migration the database has not applied is parsed when its turn comes, and refused before its statement runs (`pgmigrate.ExecNonTransactional`), after the pending migrations before it have been applied.
The loader, at a start as in that test, refuses, naming the line, a file that holds the marker as a comment of its own on any other line, as one does with a replaces line written above it: that file would run in a transaction, and its concurrent index would fail on a fresh database.
The runner owns and closes that connection and holds the session-level advisory lock on the same migration key through the build and its separate version insert, excluding transactional runners and schema-version readers too.
Every runner takes that key by polling `pg_try_advisory_lock` as statements of its own, with nothing open between two tries, and never by a blocking call: a backend blocked on a lock keeps the snapshot its statement took, and a concurrent index build waits for every older snapshot, so a blocking wait and the build that holds the key deadlock (SQLSTATE 40P01, measured on PostgreSQL 18.6).
That holds at each of the three places a boot waits for the key (`prepareVersionTable`, `applyMigrationOnce`, `applyNonTransactionalMigration`) and at the auto-deployer's schema read.
If recording the version fails after a successful build, the next boot safely repeats the idempotent statement.
An INVALID index of the migration's own index name, on the table the migration builds on, is the runner's own leftover, from a build its lock bound cancelled or a boot that was killed mid-build: the runner drops it with `drop index concurrently if exists`, logged at WARN, and builds the index again, so one failed build no longer stops every later boot.
An index of that name on another table, valid or INVALID, is refused with a schema-qualified `DROP INDEX CONCURRENTLY` recovery command, because `IF NOT EXISTS` skips on any relation of that name in the schema and the index would never be built on the target table.
A relation of that name that is no index at all is refused by name, with its relkind, to be renamed or removed: `DROP INDEX` on a table fails, so the runner does not offer it.
An index of another name, INVALID or not, is neither dropped nor refused.
The broker's all-in-one-transaction runner refuses a marked file before applying any migration.

Every transactional migration's lock waits are bounded by the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) (`pgmigrate.LockTimeout`), set transaction-local in `pgmigrate.Exec` after the runner's advisory lock.
A non-transactional migration's concurrent build, and the drop of its leftover (below), wait up to five minutes for each lock (`pgmigrate.IndexBuildLockTimeout`), set session-local in `pgmigrate.ExecNonTransactional` after the runner's advisory lock and restored on return.
Before a transactional migration's own statements, `pgmigrate.Exec` takes a first lock, `SHARE UPDATE EXCLUSIVE`, on each table whose autovacuum can hold up the migration's statements: each table that a statement other than an insert, an update or a delete names (`alter table`, `create index`, `create trigger`, `drop trigger`, `drop table`, `truncate`, `lock table`, a foreign key's `references`), the table of each index a `drop index` drops or an `alter index` alters, and each table that a foreign key of a dropped table references, which `drop table` locks `ACCESS EXCLUSIVE` as it drops the key.
It takes them one by one in sorted order, partitions included, under a `lock_timeout` of two seconds (`pgmigrate.FirstLockTimeout`), then sets `lock_timeout` back to the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) before the migration's statements run.
It skips a table the migration creates, and a table on which the runner's login holds none of `UPDATE`, `DELETE` or `TRUNCATE`, which that lock needs; a runner that owns its tables never meets one.
It also takes none on a table whose foreign key references a table that a `truncate … cascade` empties or a `drop table … cascade` drops, though Postgres locks that table `ACCESS EXCLUSIVE` too.
An `alter index` locks its index alone, and `alter index … set (fastupdate = …)` locks it `ACCESS EXCLUSIVE`, which waits for the `ROW EXCLUSIVE` a vacuum of the table holds on each of the table's indexes, so the runner first-locks the table for every form of `alter index`; on a form no vacuum blocks, that costs what any first lock costs (below).
Two seconds is longer than `deadlock_timeout` (1 s), so Postgres cancels a routine autovacuum that holds one of those tables, even where the migration's own statements wait 500 ms.
`SHARE UPDATE EXCLUSIVE` conflicts with an autovacuum, `VACUUM`, `ANALYZE`, `CREATE INDEX`, `CREATE INDEX CONCURRENTLY`, some `ALTER TABLE` forms and another migration, and with no plain read or write (`ACCESS SHARE`, `ROW SHARE`, `ROW EXCLUSIVE`): a read or a write never waits for the first lock and can never be in a deadlock with it.
Once the runner holds it, no autovacuum holds up the migration's own statements on those tables: a routine autovacuum skips a table whose lock it cannot take at once (`VACOPT_SKIP_LOCKED`), and an anti-wraparound one, which waits for that lock instead, waits behind the first lock, and Postgres queues the runner's stronger lock on the table ahead of a waiter whose request conflicts with a lock the runner holds.
The cost: while the migration runs, the first lock holds up Dispatch's own `ANALYZE` (`internal/dispatch/graphcensus/backfill.go`), a manual `VACUUM` or `ANALYZE`, and another session's DDL or index build on those tables.
Postgres cancels none of those holders, and no anti-wraparound autovacuum, so the first lock times out on one that outlasts its two seconds, as any wait does, and the census refuses the migration while an anti-wraparound autovacuum runs ("Pre-deploy census" below); what that wait costs a boot is below.
Non-transactional migrations (`pgmigrate.ExecNonTransactional`, `create index concurrently`) take no first lock, because a concurrent index build cannot run inside a transaction that holds one.
A concurrent build waits, as a `ShareLock` on a `virtualxid`, for every transaction in its database whose snapshot is older than its own, and a `DROP INDEX CONCURRENTLY` of its leftover waits the same way for every transaction that holds any lock on its table.
Serving pods run search statements of up to 15 s all the time (`searchStatementBound` in `internal/dispatch/api/search.go`), so under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) every attempt of a build beside them gave up, and on 2026-11-29 a booting pod restarted on `20261120140004_events_message_state` for that reason.
Five minutes is above the longest statement production records, 165.2 s (`max_exec_time` in `pg_stat_statements`, read on 2026-11-29).
It does not bound a transaction: one that runs several statements, or one of the server's loops whose transactions no `statement_timeout` bounds, can outlast it, and the build then gives up as it did under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
The longer wait blocks no read or write: while it waits, a concurrent build or drop holds only `SHARE UPDATE EXCLUSIVE` on its table, and the drop's last `ACCESS EXCLUSIVE` is on an index that no session can use any more.
Its cost is that the build holds `SHARE UPDATE EXCLUSIVE` longer, which holds up an autovacuum, an `ANALYZE`, another index build or DDL on that table.
It also delays the boot, and each wait is bounded, not the attempt: a build waits more than once (for the table's writers, then for older snapshots), and an attempt that follows a timed-out one first drops its leftover.
Three attempts that each give up on their first wait take 15 min 6 s with the pauses; waits that each run close to five minutes can pass Dispatch's startup probe of 30 minutes (180 tries 10 s apart, `infra/gcp/dispatch_kube.go`), and the kubelet then restarts the pod, as it did under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
The pre-deploy census judges a non-transactional migration's lock holders against the same five minutes ("Pre-deploy census" below).
A migration queued behind a long transaction gives up instead of holding every read and write of its table behind its request.
The runner then rolls the transaction back or closes the owned connection, holds nothing for a doubling pause starting at two seconds (`pgmigrate.LockTimeoutRetryPause`: 2 s after the first attempt, 4 s after the second, `LockTimeoutRetryPause << (n-1)`) so queued requests run, and tries again, up to three attempts (`pgmigrate.LockTimeoutAttempts`, `pgmigrate.RetryLockTimeouts`).
A build that failed, or one still running, may leave an INVALID index of the migration's own name, which the next attempt drops and builds again; each of the drop's lock waits is bounded at the build's five minutes and watched the same way, so a drop queued behind a lock is a timed-out attempt like any other.
An attempt is several lock waits, the first lock's or the drop's and the migration's or build's, so three attempts bound no total: each timeout bounds each wait, not the migration.
Each timed-out attempt is logged at WARN.
A migration that times out on every attempt fails the boot; each of its own statement lock waits lasted at most the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), and each first-lock wait at most two seconds, so it has held its table's reads and writes for no single wait longer than that.
Each wait of a concurrent build or of its drop lasted at most five minutes, and held up no read or write.
The failure names the migration, the bound that ran out (the first lock's two seconds, the index build's five minutes or the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)), the lock it wanted, the sessions it was queued behind with each one's diagnosis (as the census's refusals carry it, "Pre-deploy census" below), and a `pg_stat_activity` query for the sessions holding the lock;
end the holder or let it finish and start the server again.
That query can come back empty: a prepared transaction's locks carry no pid, so the join to `pg_stat_activity` drops them (LEGION-432).
A migration that needs another bound sets its own `SET LOCAL lock_timeout`, which each attempt sets again after the first lock.
On a holder Postgres does not cancel (a manual `VACUUM`, an `ANALYZE`, another session's DDL or index build, an anti-wraparound autovacuum) of a table the runner first-locks, a boot now waits less than before the first lock.
Before the release that added the first lock, each attempt's statements waited for such a holder under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) or the migration's own bound, so the runner waited in three windows, each one lock timeout long with a pause of two seconds between them, and outwaited a holder that ended before the third window closed.
The first lock waits two seconds an attempt, in the windows 0-2 s, 4-6 s and 10-12 s after the first attempt starts, so a holder that ends after the first lock's third window, and before the third of those earlier windows of the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) would have closed, now fails the boot.
A migration's own `SET LOCAL lock_timeout` no longer lengthens its wait on these holders, because it bounds the statements after the first lock and not the first lock.
The secrets broker's runner applies every migration in one transaction, so it does not try again:
rolling one attempt back would roll back the migrations before it too.
On a holder Postgres does not cancel (above), its one attempt now waits two seconds, the first lock's, where it waited for the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).

The runner also applies each migration with `standard_conforming_strings` on, `backslash_quote` at `safe_encoding` and `client_encoding` at `UTF8` (`textSettings` in `internal/pgmigrate/lock.go`), set in the statement that sets `lock_timeout`: transaction-local in `pgmigrate.Exec`, or session-local and restored on return in `pgmigrate.ExecNonTransactional`.
So Postgres reads a migration's text as the census reads it ("Pre-deploy census" below), whatever a session setting, a connection option or a database default says.
A `set` without `local` in a migration stays on its connection after the migration's transaction ends, until the runner resets the connection's session (below).
So no later migration meets the setting.
With `standard_conforming_strings` off, a backslash before a quote in a plain literal escapes that quote, so a text that the census reads as one statement can hold a second statement for Postgres.
With `client_encoding` at `SJIS`, the last byte of a UTF-8 character and a backslash after it can be one character, so that backslash escapes nothing.
With `backslash_quote` off, Postgres refuses a `\'` in an `E'…'` literal, which the census reads as an escaped quote.
The runner needs a database whose encoding is `UTF8`: migration `20261130131125_pull_request_texts` refuses every other encoding, `SQL_ASCII` included, with the line `dispatch: database <name> has encoding <encoding>, and the attribution of a pull request needs UTF8`, and a database whose `lower()` or `upper()` folds an ASCII letter in another way than the collation `"C"` does, with a line that names the collation (`attribution_database_refusal()`).
Its census answers `1` for such a database, so the pre-deploy census stops the deploy before a pod is replaced.
With `client_encoding` at `UTF8`, Postgres converts the text of each migration to the database's encoding, and it stops at the first character that this encoding does not have.
On PostgreSQL 18.6, `select 1 -- em dash —` fails on a `LATIN1` database with `character with byte sequence 0xe2 0x80 0x94 in encoding "UTF8" has no equivalent in encoding "LATIN1"`; a `SQL_ASCII` database runs it, and the guard of `20261130131125` refuses that database all the same.

At the start of each migration the runner also gives `session_authorization`, `role` and `search_path`, in that order, the values that `reset` gives them (`resetSettings` in `internal/pgmigrate/lock.go`): transaction-local in `pgmigrate.Exec`, or session-local and restored on return in `pgmigrate.ExecNonTransactional`.
Postgres resolves a name that a migration writes without its schema by these three settings.
`search_path` lists the schemas that a lookup searches, and its default starts with `"$user"`, the schema named for the session user, which `session_authorization` sets.
`role` sets the current user, whose privileges decide which of those schemas a lookup can use.
`session_authorization` comes first, because a change of it ends a `set role` and changes the user that `role` and `"$user"` depend on.
A migration can change each of the three for the session, with a `set` or through stored code that calls `set_config`, such as a column default, a check constraint, or a domain's check or default.
The change stays on the connection after the migration's transaction ends, until the runner resets the connection's session (below), so no later migration meets it.
The runner still gives the three these values at the start of each migration, whatever session the pooled connection brings.
Without either reset, on PostgreSQL 18.6, an insert ran a column default that put another schema first in the `search_path`.
The next migration on that connection added a column of type `mood`, which then named that schema's domain `mood` in place of the enum that the census read, and Postgres rewrote the table.
The census reads with the same three values ("Pre-deploy census" below), so a migration resolves its names as the census did, whatever an earlier migration did to the session.
The value that `reset` gives comes from a connection option, the role's default or the database's default, and never from a session `set`.
So the census and the runner must connect as the same login with the same connection options, which gives both the same values.
In a deployment, both take `DATABASE_URL` from the same Secret.
The runner gives the three these values for its own check and record of a migration's version too: before the check, and again after the migration's statements (`pgmigrate.Pin`), since stored code that a migration runs can change them for the rest of its transaction.
Without the second reset, stored code that put another schema with its own `schema_migrations` first in the `search_path` made the runner record the version in that table.
The runner does not give the three these values between two statements of one migration, so stored code that one statement runs can change what the names of a later statement of the same migration resolve to.
In a migration that the census exempts, only an added column's default runs code.
The census holds that default to a constant, a cast of a constant, an SQL value function or a stable or immutable `pg_catalog` function with no argument.
So such a change reaches a later statement of an exempt migration only through a cast whose function is user-written and not volatile.
Only an earlier release can have created such a cast, because a pending `create cast` stops the census's catalog reads ("Pre-deploy census" below).

After each migration's transaction ends, the runner gives its advisory key back and then resets the connection's session, before the connection goes back to the pool (`pgmigrate.ResetSession`).
The reset runs `discard all`, which gives every setting its `reset` value, ends a `set role`, and drops the temporary tables and prepared statements that the migration left.
It then runs pgx's `DeallocateAll`, because the pool runs in cache-statement mode, and pgx would otherwise name prepared statements that the server dropped (SQLSTATE `26000`).
The reset runs after the unlock, because `discard all` also releases the session's advisory locks.
A connection whose reset fails is closed, not given back.
The non-transactional path closes its connection, so it needs no reset.
The secrets broker's runner resets its connection the same way, after the one transaction in which it applies its whole set.
Without the reset, a migration's `set statement_timeout = 0` without `local` stayed on the pooled connection for the service's next queries.

The notes below describe some of the migrations, numbered and timestamped alike; not every migration has one.
A new migration describes itself in the header comment of its own `.up.sql`, as `0129_document_edit_notices.up.sql` does, and adds nothing here, so two pull requests that each add a migration do not edit this section.

Migrations `0056`–`0062` make search indexing linear.
Each table has its own migration, so its transaction holds an `ACCESS EXCLUSIVE` lock only for the `DROP EXPRESSION` and trigger setup;
`0062` re-indexes only rows holding sixteen or more underscore-joined segments under `ROW EXCLUSIVE`.
Their censuses answer `0` for 0056–0061, which neither refuse nor rewrite a row, and, for 0062, the candidate rows whose stored vector the new expression changes.

Migration `0063_doc_settlements_pending` creates the table in which every durable document update records the settlement it owes, which the settlement deletes when it commits.
A room's load and the server's minute-by-minute resumption arm the settlement a row names, whether or not the document's issue is closed, so one that a shutdown or a close cuts short still runs.
It creates a table and touches no row; its census answers `0`.

Migrations `0064`–`0066` let an approval request follow its document's versions.
`0064` backfills `requested_version` into every approval ask from its `version`, rebuilds `asks_approval_kind_check` to require it, and adds the nullable `asks.handed_back_reply_id` and an insert trigger that gives an older binary's approval row the same value; it locks `asks` alone.
`0065` sets `comments.created_at`'s default to `clock_timestamp()`, so a comment is stamped when its insert runs, under the owner lock every comment write takes, and an ask's newest reply is the one that committed last; it locks `comments` alone.
This build's two comment inserts (`queueCommentRow`, which the comment route and an issue write's own comment take, and `replyComment`) read `clock_timestamp()` under that lock before the insert, plan their writes on it and write it explicitly, so their comments take the same order.
`0066` adds `handed_back_reply_id`'s foreign key to `comments`, which takes `SHARE ROW EXCLUSIVE` on both tables, as adding any foreign key does:
a write waits behind it, a read does not.
In one migration, the column's key held `asks` `ACCESS EXCLUSIVE` while it waited for `comments`, and a comment write that went on to read `asks` deadlocked with it.
A comment write that goes on to write `asks` (accepting a suggestion, or an edit under a comment's anchor, whose version moves the approval request) can still close a cycle with `0066` while it waits for `comments`, and under the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) either side could lose it:
Postgres checks a waiter once, `deadlock_timeout` (1 s by default) after it starts to wait, so a write that closes the cycle within that second fails `0066` and one that closes it later is itself the victim, answered `500`.
`0066` therefore sets its own `lock_timeout` of 500 ms, shorter than `deadlock_timeout`:
it gives up first (`55P03`, nothing applied), the write finishes, and the runner's next attempt, or the next boot, applies it;
the cost is that a comment write holding `comments` past half a second on every attempt fails that boot too, and so does an autovacuum of either table that Postgres does not cancel for the runner's first lock: an anti-wraparound one, or a routine one where `deadlock_timeout` is not shorter than the first lock's two seconds, since the first lock then gives up before Postgres cancels the autovacuum; the census refuses both (below).
Every census answers `0`: 0053's check guarantees every approval ask a `version` to backfill from, and the other two change no row.

Migration `0067_user_agent_reply_read` creates the table of replies a human has read by id, which the broadcast page writes for the replies it shows and the unread count leaves out, beside the per-session read mark, and its `(login, session_id)` index, which the read mark's prune of one session's rows reads.
It creates a table and touches no row; its census answers `0`.

Migration `0068_people` creates `people`, everyone who has signed in, holding the sign-in pool's refresh token for a person who signed in through it, and drops `users`, the GitHub OAuth token pair of each GitHub login that signed in, which the GitHub proxy acted with before it read GitHub as the App.
It locks `users` alone, `ACCESS EXCLUSIVE` for the drop; `people` is new.
Its census counts the `users` rows the drop deletes.

No migration retires the refresh tokens that `0068`'s release stored in plain text:
every boot does (Identity, above), since a task of that release can write one during the roll, or after a rollback, once every migration has run, and a token written after a boot waits for the next one.
So once the last task of the earlier release is gone, the deployer restarts Dispatch once and then checks three things:
that boot logged `failed=0`; no `a sign-in replaced a refresh token the pool did not revoke` line has appeared since the roll began (each one names a person to sign out at the pool);
and `select count(*) from people where refresh_token is not null and refresh_token not like 'v1:%'` answers `0`.
A boot line with `failed=<n>` above zero names each token it could not revoke in an ERROR line;
the next boot tries again, and signing that person out at the pool ends it at once.
A non-zero count with no such line is a token a task of the earlier release wrote after the last boot, which another restart retires.

The boot revokes only the plain-text tokens still in `people`.
Under `0068`'s release a sign-in that replaced a person's token, or a logout that cleared it, removed it without revoking it, and it stays valid at the pool until it expires in any backup that holds it.
So if any database backup was taken between `0068`'s deploy and the post-roll restart, either delete those backups or sign out at the pool everyone whose `people.signed_in_at` is after `0068`'s deploy.

Migration `0071_agent_artifacts` gives an artifact a third owner, an agent's conversation:
the nullable `artifacts.session_id`, a check that every artifact has exactly one owner (an issue, `issue_key` with its `project_key`;
a project, `project_key` alone; or a session, a non-empty `session_id` alone), and `project_key` made nullable for the session's rows.
`ref_key`, 0009's generated column, becomes a plain column that a `BEFORE INSERT OR UPDATE` trigger (`artifacts_ref_key`) fills, as `0058` did for `search`:
`DROP EXPRESSION` keeps every value and rewrites no row, the trigger computes 0009's expression for every other row and `agent/<session id>/<slug>` for a session's, and `artifacts_ref_key_key` keeps it unique.
It adds the partial index `artifacts_session_id`, which serves the two lookups an upload to an agent's conversation makes by `session_id` (its artifact by name, and whether a slug is taken).
It locks `artifacts` alone, `ACCESS EXCLUSIVE` for milliseconds while the check reads its metadata rows;
its census counts the rows the check would refuse, `project_key is null`, which 0009's `not null` keeps at `0`.

Migration `0082_answers_by_person` adds two partial indexes for `GET /api/v1/me/answers`:
one on `events` for user-authored `ask.answered` events, which the route filters to events whose actor is the answer's user, and one on `comments` for user replies on asks.
Building them takes `SHARE` on `events` and `comments`; its census answers `0` because it refuses and rewrites no row.

Migration `0087_search_vector_bound` creates `search_vector` and replaces the bodies of four search triggers' functions (documents, comments, asks and messages) so that each builds its vector with it ([Search](#search)).
Replacing a function locks no table, and for every text whose vector fits, which is every row already stored, the new functions build the vector the old ones did, so it re-indexes nothing; its census answers `0`.

Migrations `0088_issues_title_lexemes` and `0089_issues_title_lexemes_backfill` store each issue title's lexemes, which the duplicate-title check reads ([Search](#search)).
`0088` adds `issues.title_lexemes` with the constant default `{}`, a catalog change that rewrites no row, so it holds `issues` `ACCESS EXCLUSIVE` for milliseconds (3 ms on 2,905 issues with production's titles), creates `title_lexemes(title)`, the one definition of a title's lexemes, and has the issues trigger build `search` with `search_vector` and fill the column on every insert and every retitle.
`0089` fills it on every issue stored before, under `issues` `EXCLUSIVE` taken before it writes a row:
a read does not wait, while every write of an issue's row, and of a row that references an issue, waits until it commits (0.58 s on those issues at load 85).
The update alone locked each issue's row in the order rows lie on disk, which a reparent, locking its two issues in key order, could cross:
on 60,000 issues the two deadlocked (`40P01`) in each of two runs, and with the table lock the reparent waited for the migration and committed.
Neither refuses a row; both censuses answer `0`.

Migration `0091_artifacts_project_documents` adds the partial index `artifacts_project_documents`, on `artifacts (project_key)` where `issue_key` and `session_id` are null: a project's unlinked documents.
Settlement of a project document holding an ask block no ask of its own indexes reads its project's other documents through it, for the ask the block may be a copy of and for the copies of an ask it retracts, and so do the answer and resolve routes, for the copies of the ask they close (LEGION-651).
Building it takes `SHARE` on `artifacts`; its census answers `0` because it refuses and rewrites no row.

A decided ask that a release before LEGION-651 reworded gets back, in code, the wording its decision was given on:
the `previous` wording of the first `ask.edited` after its latest `ask.answered` or `ask.resolved`, with no `ask.opened` between.
No migration rewrites those rows, since the census refuses one that does (Pre-deploy census, below).
Every boot runs the restoration over every decided ask in one statement (`docs.Service.RestoreDecidedWordings`, bounded at 30 s), reading `events` through `events_ask_payload_id` and writing only the rows whose wording differs;
it logs `dispatch: restored a decided ask's wording` for each with the ask, its document and the question it asks again.
In the same transaction it marks owed, in one upsert, the settlement of each restored block ask's own document, whose block still asks the rewording beside the decision, and of every other document of each restored ask's owner whose latest version holds the ask's block with no ask of its own under that id, a copy that may have matched the rewording and shown the decision on it, and arms those settlements once it commits; then it logs `dispatch: restored
decided asks' wordings` with `restored=<n> copies=<n>`.
On the 2026-10-11 production dump (3,739 asks, 82,153 events) it restores 5 asks, each a block ask on a document of its own, and marks 0 copies owed, in 0.17-0.77 s:
the one other document holding one of those 5 blocks has an ask of its own under that id, so it is no copy, and the first boot of the release that carries it logs `restored=5 copies=0` and settles those 5 documents;
each whose block still asks the rewording gets the decided wording written back and logs `dispatch: wrote a decided ask's wording back into its
block`.
Each document's settlement runs the same statement over its own decided asks before it reconciles them, and marks the restored asks' copies owed the same way, so a rewording a task of the earlier release writes during the roll is undone by that document's next settlement on this release, which also writes the decided wording back into the block and settles its copies again.

A close by a release before the withdrawal left its issue's asks open, and a reopen by one left the asks a close withdrew resolved.
No migration writes the withdrawals, since the census refuses one that rewrites rows (Pre-deploy census, below);
code repairs them instead (`api.RepairIssueAsks`).
Every boot runs a pass, bounded at 30 s, and then every 10 minutes (`api.IssueAskRepairInterval`) one process runs another under the lease `issue-ask-repair`, bounded at 5 minutes, for the life of the process.
Each issue is repaired in its own transaction holding the issue's row:
a closed issue holding open asks gets them withdrawn exactly as a close withdraws them, attributed to the actor of its latest `issue.closed` (an issue with no such event is logged and skipped), so the asks left open on issues closed before the release are withdrawn naming each issue's earlier closer;
an open issue holding `withdrawn` asks gets them restored, attributed to the actor of the event that reopened it;
and a closed issue that holds open asks, or whose documents owe a settlement marked since the last pass (at boot, the last 10 minutes;
on the first interval pass, any), gets the close's final sweep in the same write of each document, which writes block `state` attributes only, never an ask row or a record.
The sweep's write leaves the document owed, and the document's settlement saves that write whether or not the issue is closed.
A restore leaves an approval request `resolved` when its covered document breaks the form of The Spec, as a reopen does (`PATCH /api/v1/issues/{key}` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
Its reason names the findings.
A document whose stored history does not load is logged and left as it is, as the close leaves it.
Each record is dated when the pass writes it.
Both passes run on the dependencies that the routes run on (`routes.AppContext.APIDeps`).
So a pass reads the roots of The Spec (`DISPATCH_SPEC_ROOTS`) as a reopen does.
A pass logs `dispatch: repaired the asks of closed and reopened issues` with `withdrawn=<n> restored=<n>
swept=<n> left_resolved=<n>`; one that fails or runs out of time is logged, and the next pass repairs what it left:
each interval pass that listed its candidates moves the bound to one interval before its own start, and carries every issue it did not repair, failed or not reached, into the next pass.
The bound and the carried issues live in the memory of the process that ran the pass, not in the database:
when the lease moves to another process, that process's pass starts from its own bound and its own carried issues (on its first interval pass, no bound, so it sweeps every closed issue whose documents owe a settlement), and never sees the issues the other process carried.

While a release before this one serves beside it, a reopen made by a process of that release runs none of what this release's reopen does once a settlement of the closed issue's document has saved it:
no reopen mark (`docs.Service.MarkReopenOwedAskDocuments`), no move of the approval request and no carry of the approval to the version that settlement wrote (`docs.Service.FollowClosedIssueVersions`), and no deletion of the editors such settlements kept.
So a document that a closed issue's settlement saved waits for its next edit for the asks of its blocks that no settlement indexed, for the retraction of a restored ask whose block left it while the issue was closed, and for the move of its approval request or the carry of its approval.
Migration `20261115091510_doc_closed_edit_sources` creates `doc_closed_edit_sources`, the editor that a settlement of a closed issue's document credited, which this release keeps when that settlement deletes the document's pending row, and which the settlement after the reopen names on the ask events of the text that editor wrote (`docs.clearSettlementPending`, `docs.settlementPendingStatement`).
This release names that editor on no version that adds none of their text: a version that lists no one, whose latest edit source is only the kept editor, is written in the name of `SettlementActor` (`docs.settlementVersionCredit`).
The earlier release neither reads nor deletes the table:
a pending row that its reopen's write inserts names no editor, so the settlement after such a reopen names `SettlementActor` rather than the kept editor, whichever release runs it, and the kept editor stays until this release's next settlement of the document deletes it;
a pending row that a write of this release inserts before then, naming no editor of its own, names that kept editor, and a settlement of that row by the earlier release names that editor on its version too, since that release does not tell the kept editor apart.
The table is new and its foreign key cascades with the document, so no row is refused or rewritten, and its census answers `0`.

Migration `0092_refs_excerpts` adds three nullable columns to `refs` with no default (`excerpt_block_id`, `excerpt_text`, `excerpt_version`), a catalog change that rewrites no row, and the partial index `refs_excerpt_drift` over the rows whose `excerpt_version` is null:
the stored excerpt `GET /api/v1/references` answers a document mention with, which every version write fills and the reference-excerpt reconciliation fills for every row stored before it (`docs.Service.RunReferenceExcerptReconciliation`).
On the 2026-10-10 production dump the reconciliation's first pass filled 7,498 mentions of 2,150 documents in 248 s at `GOMAXPROCS=2`.
Its census answers `0`.

Migration `0094_issue_links` creates `issue_links`, the issues each issue waits on through `blocked_by`, and its target index, and re-states the `graph_edges` view with the `blocked_by` arm.
The table's two foreign keys take `SHARE ROW EXCLUSIVE` on `issues` for the migration's short transaction, so an issue write waits behind it while an issue read does not, and re-stating the view holds `graph_edges` `ACCESS EXCLUSIVE`, so a reference read waits too.
It touches no row; its census answers `0`.

Migrations `0095_user_threads` through `0099_user_threads_catch_up` build `user_threads`, the table behind the Inbox's Reply rows, which `20261105093500` through `20261105093503` give its dismissal mark and the two indexes the Inbox list and the Dismissed view read.
`0095` creates the table, its partial index `user_threads_unread` and its `(thread_id)` index, the functions `user_threads_login`, `user_threads_record`, `user_threads_comment` and `user_threads_message`, and the trigger on `comments`;
`0096` adds the trigger on `asks` (`insert or update of answer`); `0097` attaches `user_threads_message` to `messages`.
Each trigger is its own migration, so its transaction holds that one table's `SHARE ROW EXCLUSIVE` alone:
a write to it waits behind the migration and a read does not.
`0098` seeds a row for every person and thread they wrote in, under `ACCESS SHARE` on `comments`, `asks`, `messages`, `issues` and `artifacts`, writing only `user_threads`;
every row starts read, its read mark moved to the newest reply already stored, so the deploy turns no stored reply into an unread one.
The triggers are live by then, so a write that lands while it runs on a thread whose participant already has a row is caught by the trigger, and the seed merges with it by taking the later of each time.
A participant the seed is still inserting has no row the trigger's update can see, and the seed's snapshot cannot see that write, so `0099` reads the same writes under `ACCESS SHARE` on `comments`, `asks` and `messages` and moves each row to any write by someone else newer than its `replied_at`, which makes it unread past its read mark;
it moves nothing backwards, and a write the seed saw stays read.
On a copy of the 2026-10-12 production dump (11,497 comments, 3,882 asks, 14,289 messages) the seed wrote 3,819 rows for three logins, all of them read, in 0.93 s, and `0099` ran in 0.11 s under the server's own runner and moved no row, taking `ACCESS SHARE` on the three tables it reads and `ROW EXCLUSIVE` on `user_threads` alone.
All five censuses answer `0`: `0095`-`0097` create functions and triggers and refuse or rewrite no row, and `0098` and `0099` write only the table `0095` creates.

Migration `0113_repo_projects_default_and_issue_repo` adds `repo_projects.is_default` and `issues.repo`.
From its release on, an issue sits at most 32 links below its root, and the API refuses a write past that (`409 PARENT_INPUT`);
the release before it did not, so `0113` refuses to apply while any issue sits more than 32 links below its root or in a parent loop, naming up to 20 of them and the repair:
`PATCH /api/v1/issues/<ancestor>` with `{"parent": null}`, on the release still running.
Its census counts the same issues.
It takes `repo_projects` and `issues` in `ACCESS EXCLUSIVE` before it counts and holds both to commit, so a write of the earlier release that commits while it waits is in the count.

**`0113` was deployed with no server of the earlier release running, and no release older than it is started over it again.**
That instruction was `0113`'s own, not the rule for `0114` and after:
`0113` is applied in production, and a release whose migrations are written to the rule above rolls (Running more than one process, above).
Its own deploy stopped the earlier release, or scaled it to zero, before the new release booted and migrated
— for that deploy, a Kubernetes Deployment's `strategy: Recreate`.
A failed deploy recovers forward, not by rolling the image back.
Only the new release's API holds the limit; nothing in the database does.
Boot has no check that refuses a schema newer than the binary knows:
the runner applies the versions it has not recorded and reads no other (`internal/dispatch/store/store.go`, `migrate`).
So an earlier release left serving after `0113`, or started again over it by a rollback, writes as it always did, and can build a chain past the limit again.
Such a chain, or one written by direct SQL, fails every read of its issues with `500`, a project's list included.
The API repairs an acyclic one: `PATCH` an ancestor that still reads (its `GET` answers `200`) with `{"parent": null}`.
The `PATCH` reads the issue it changes first (`api/issue_patch.go`), so a parent loop none of whose members reads, which only direct SQL can write, needs a database repair:
`update issues set parent_key = null where key = '<a member>'`.
The auto-deployer (`packages/envoy/deploy/README.md`) keeps both rules.
Compose stops and removes the old `dispatch` container before it starts the new one.
When a deploy fails, the auto-deployer stops the failed image and confirms the stop before it reads the schema, and when the schema has moved past the one the previous image runs against, it refuses to start that image again and exits `1` for a forward recovery.

Migration `0117_architecture_sources_per_repo` lets a project import its components from more than one repository.
`architecture_sources` gains `id`, which names a source within its project, and its primary key moves from `(project_key)` to `(project_key, id)`, with a unique index on `(project_key, repo)`, so a repository is a source of a project at most once.
`components` gains `source_id` and a foreign key on `(project_key, source_id)` to its source's row, `on delete cascade`, so deleting a source deletes its components.
Both columns are added with the constant default `0`, which rewrites no row, and the default is then dropped:
every existing source reads `id` 0, every existing component `source_id` 0 (its project's one existing source), and a source added later gets an `id` from 1 on.
It takes `architecture_sources` and `components` in `ACCESS EXCLUSIVE` first and holds both to commit.
Its census counts the components whose project has no source, the rows the foreign key would refuse:

```sql
select count(*) from components c
where not exists (select 1 from architecture_sources s where s.project_key = c.project_key);
```

Only direct SQL writes such a component: the importer writes components under their source's row lock, and deleting a source deletes its components.
A census that refuses on it is repaired on the release still serving, before the deploy, by deleting them:
`delete from components c where not exists (select 1 from architecture_sources s where s.project_key = c.project_key)`; then take the census again.

**`0117` was deployed with no server of the earlier release running:
deploy it that way, and never start a release older than `0117` over it again.**
A deployment still on a release before it crosses it once with Dispatch stopped, before it runs more than one replica.
The last such migration is `20261111210103` (below), and every release after it rolls.
Stop the earlier release, or scale it to zero, before the new release boots and migrates:
a Kubernetes Deployment's `strategy: Recreate`, which `envoy-infra:gcp:Dispatch` uses at its default one replica (`packages/envoy/infra/README.md`);
a deployment running more than one replica, which rolls, is scaled to zero first.
The compose auto-deployer above stops the old container before it starts the new one.
A failed deploy recovers forward, not by rolling the image back.
The earlier release does not work over the new schema, and nothing at boot stops it from serving:

- Its save of a project's source upserts `on conflict (project_key)`, which no unique index covers once `0117` commits, so Postgres refuses the statement and the save answers `500`.

- Its import takes one source row of the project as the project's one source, whichever row Postgres returns first.
  When the model changed, it deletes every component of the project, every source's, and inserts that source's components with no `source_id`, which has no default.
  A model holding a component fails on the not-null column and rolls back, and its failure record writes the error onto every source row of the project.
  A model holding none (no file in that branch's `.dispatch/architecture/`) commits the delete, and every source's components are gone.

- Its delete removes every source of the project and every component of the project.

Migrations `0118_embeddings_pending_since` and `0119_drop_embeddings_backfill_progress` move meaning search's coverage into the server (Search, below).
`0118` adds `embeddings.pending_since` (`not null default now()`:
when the row last became pending, which the coverage route's oldest wait reads;
a row pending at the migration takes its own `created_at`) and `embeddings.dead_model` (nullable:
the embedder identity the row was confirmed dead under), and replaces `embeddings_enqueue` so that a text change also starts the row's wait again and clears `dead_model`.
A row already dead at the migration records `us.cohere.embed-v4:0`, the Bedrock identity every earlier release embedded with, so a deployment that keeps Bedrock does not re-admit it, while a switch to Azure re-admits it once;
a row the earlier release confirms dead during the roll records none and gets the new release's attempts once.
Both columns are additive and the earlier release names neither: it inserts only through `embeddings_enqueue` or with an insert the default fills.
`0119` drops `embeddings_backfill_progress`, the checkpoints of the removed `backfill-embeddings` subcommand.
Dropping a table in the same release as the code that stopped using it is what the rule below forbids for a table a running build reads;
no server of any release read or wrote this one, only that person-run subcommand did, so the drop breaks no build still serving through the roll.
Both censuses answer `0`: `0118`'s updates write only the columns it adds, and `0119` drops nothing a running build still reads.

Migration `0120_artifact_reviews_event_seq` adds `artifact_reviews.event_seq`, the sequence of the `artifact.*` event each review appended on its document's owner, which `docs.QueueReview` writes in the transaction that appends the event and the approval read returns as `seq`.
It is nullable, so a review recorded before it reads with no `seq`, and the release before it, which names no `event_seq` in its insert, rolls beside it.
Adding a nullable column with no default writes the catalog alone, under `artifact_reviews`' `ACCESS EXCLUSIVE` lock for milliseconds;
it refuses and rewrites no row, and its census answers `0`.
Its `event_seq > 0` check is a second statement, added `not valid` as the rule below requires:
an inline check would read every row of the table while it held that lock, and `not valid` still refuses every row written or updated after it.
Nothing validates it later — every row below the migration carries no sequence at all — so the constraint stays `not valid` for good.

`0120` also creates `artifact_reviews_by_artifact_event_seq` on `(artifact_id, event_seq desc nulls
last, created_at desc, id desc)`, `docs.ReviewOrder` per document, so the newest-review reads (`docs.LatestApprovedReview`, `latestReviewBy`) take one index entry rather than sort every review of the document.
It is a plain `create index`, not `concurrently`:
this unmarked migration runs inside one transaction (`internal/dispatch/store/store.go`, `pgmigrate.Exec`), where `concurrently` cannot run.
The build takes no lock the migration does not already hold
— its `alter table` statements hold `artifact_reviews`' `ACCESS EXCLUSIVE` — and holds it while it reads the table's rows, which the census bounds by its 1 GiB limit;
the census still answers `0`, since the build refuses and rewrites no row.
`artifact_reviews_by_artifact` (`0014`, `created_at desc, id desc`) stays, because the release before `0120` orders by it while it serves.

The release before `0120` keeps serving beside it while the app Deployment rolls (below), and again for as long as a rollback lasts, and it inserts every review naming no `event_seq`.
Left null, such a review — newer than every sequenced one
— would rank below them all in `docs.ReviewOrder` (`event_seq desc nulls last`):
a person's approval an old pod wrote would read back as the changes requested before it, and a changes request an old pod wrote would be overridden by the approval before it.
So `0120` also adds a trigger, which the rule below allows a migration to add:
`artifact_reviews_event_seq`, a constraint trigger on `artifact_reviews` deferred to the commit, gives every review inserted without a sequence, by either release, the sequence of the `artifact.*` event its own transaction appended for it (its type, document and version, among the events on the owner that its transaction wrote, which the owner's row lock keeps the newest there until the commit).
An event is the transaction's own when it carries the transaction's `now()` and its row's `xmin` is the transaction or one of its subtransactions (`artifact_reviews_own_row`, which reads it through `pg_xact_status`, so a savepoint's event counts and another transaction's does not, even one that started in the same microsecond and so shares `now()`).
It is deferred because every release inserts a review before it appends the event.
Every row that carries no sequence was therefore committed before `0120`, whose `ACCESS EXCLUSIVE` lock waits out every transaction that has inserted a review, and every sequenced row is newer.
The trigger is on `artifact_reviews`, the table `0120` already locks, so the migration holds no second lock:
a trigger on `events` would need that table's `SHARE ROW EXCLUSIVE` while holding `artifact_reviews`, against a transaction that appended an event and then waits to insert a review (a carried approval), and the census holds every table a migration names to its 1 GiB limit.

`0120` is additive — a nullable column, a `not valid` check, an index and a trigger
— so rolling Dispatch back past it is an image rollback alone, with no schema to restore and no backup to take for it:
the release before it runs over the new schema unchanged, and the trigger gives every review that release writes its sequence.
The auto-deployer is the exception, by its own rule above: once the schema has moved it refuses to start the previous tag, and recovery there is forward.

Migration `0121_block_graph` creates the tables behind a document's blocks as graph nodes ("Reference graph" below):
`document_blocks`, `block_refs`, `document_block_versions`, `document_block_texts` and `document_indexed_versions`, each with a foreign key to `artifacts`, and `block_grammar_owed`, with their indexes, among them the partial `document_block_versions_owed` and `block_grammar_owed_enqueued` through which the block-index reconciliation reads what is owed.
It creates the trigger function `block_grammar_owe`, which no trigger calls until `0123`, and re-states the `graph_edges` view with two more arms:
a block's mentions and its `part_of` edge to its document.
The five foreign keys take `SHARE ROW EXCLUSIVE` on `artifacts` for the migration's short transaction, so an artifact write waits behind it while a read does not, and re-stating the view holds `graph_edges` `ACCESS EXCLUSIVE`, so a reference read waits too.
Its one insert marks every document owed a block index in `document_block_versions`, a table it creates, and the server's reconciliation indexes them with no command run.
It refuses and rewrites no existing row; its census answers `0`.

Migration `0122_artifact_versions_block_index_trigger` creates `document_block_versions_owe` and an `after insert` trigger on `artifact_versions` that marks a document owed a block index whenever any build inserts a version carrying markdown.
A version a build without the block index writes during the roll is then indexed by the reconciliation, and a block-aware build's own index of the version, later in the same transaction, settles the mark.
The trigger takes `SHARE ROW EXCLUSIVE` on `artifact_versions` alone, so a version write waits behind it while a read does not.
It touches no row; its census answers `0`.

Migration `0123_comments_block_grammar_trigger` attaches `block_grammar_owe` to `comments`, `after insert or update of body`, for a body that holds `#b-`:
a comment any build writes that may cite a block is owed an index with the block grammar, which a build that predates the grammar does not give it.
The trigger takes `SHARE ROW EXCLUSIVE` on `comments` alone, so a comment write waits behind it while a read does not.
It touches no row; its census answers `0`.

Migration `0124_asks_block_grammar_trigger` does the same for `asks`, `after insert or update of
question`, for a question that holds `#b-`.
Its trigger takes `SHARE ROW EXCLUSIVE` on `asks` alone, so an ask write waits behind it while a read does not.
It touches no row; its census answers `0`.

Migration `0125_messages_block_grammar_trigger` does the same for `messages`, `after insert or
update of body`, for an issue message (`issue_key` set) whose body holds `#b-`; a direct message is indexed by nothing, so it owes nothing.
Its trigger takes `SHARE ROW EXCLUSIVE` on `messages` alone, so a message write waits behind it while a read does not.
It touches no row; its census answers `0`.

Migration `0126_block_grammar_seed` owes the same index to every comment, ask and issue message already stored whose text holds `#b-`, read with the three triggers' predicates.
The triggers are live by then, so a write that lands while it runs is owed by its trigger, and a row a trigger has already written keeps its `enqueued_at`.
It takes `ACCESS SHARE` on `comments`, `asks` and `messages` and writes only `block_grammar_owed`.
A write of a text it has already owed still waits until it commits, since that write's trigger meets the `(kind, id)` key the seed has inserted and not yet committed, and a writer touching two such texts in the reverse of the seed's order can deadlock with it (`40P01`), which the migration runner does not retry.
Its census answers `0`: the one table it writes is `0121`'s, which holds no row at deploy, and the rows it inserts are new work owed, not a rewrite.

Migration `0127_asks_block_id_key` creates `block_id_key(id)`, the SHA-256 of a block id's UTF-8 bytes, written to be immutable so an index can use it, and rebuilds `asks_block_id_unique` (`0018`) and `asks_anchor_block_id_idx` (`0023`) under their names over it.
A B-tree entry holds at most 2704 bytes, and both indexes keyed the id itself, so an ask block or an ask anchored in a block whose incompressible id a browser's edit made longer failed its write, a settlement opening that ask included;
under the 32-byte key every such write is written.
`asks_block_id_unique` still keeps `(block_artifact_id, block_id)` unique under its name, and each index keeps the first column every read of it leads with, so the earlier release writes and reads through them as before.
Each drop holds `asks` `ACCESS EXCLUSIVE` until the migration commits, so every read and write of an ask waits while the two indexes build over its rows.
Each rebuild is a plain `create index`, not `concurrently`, which cannot run inside this unmarked migration's transaction (`internal/dispatch/store/store.go`, `pgmigrate.Exec`).
How long that wait lasts under production-scale data is unmeasured:
this entry claims no duration, since a run on a throwaway Postgres gives a number off other disks, another cache and no live workload, which a deployer must not plan a lock window by.
It refuses and rewrites no row: rows the old unique index held apart differ in their id, so they differ in its SHA-256.
Its census answers `0`.

Migration `0128_comments_anchor_block_id_key` rebuilds `comments_anchor_block_id_idx` (`0023`) over `0127`'s `block_id_key` the same way, so a comment anchored in a block whose id is any length is written.
Its own migration, so its transaction holds `comments` alone:
the drop holds it `ACCESS EXCLUSIVE`, and every read and write of a comment waits while the one index builds.
That rebuild is a plain `create index` too, not `concurrently`, for the same reason: the runner's one transaction cannot run it.
How long the wait lasts under production-scale data is unmeasured here as well, and this entry claims no duration.
It refuses and rewrites no row; its census answers `0`.

Migration `0129_document_edit_notices` creates `document_edit_notices`, one row per document holding a person's pending edit notice:
the versions its quiet window spans, every person who wrote one, the actor the notice's event carries and when the window ends.
A settlement of a person's browser edit opens or moves the row in its own transaction, and the leased edit-notice sweep deletes each due row and appends its `artifact.human_edited` event in the same transaction, so a notice still pending when a process stops is sent by either process's next sweep.
A settlement of a closed issue's document opens no row, and when it writes a version it deletes the document's row, so neither a reopen inside the quiet time nor the first notice after the reopen reports the edits that it saved.
The migration also adds `doc_settlements_pending.last_person`, the latest person sender of the document's pending edits, which names who edited last.
The table is new and the column a plain nullable add, so no row is refused or rewritten and its census answers `0`;
the foreign key takes `artifacts`' lock for the length of the migration, and the alter waits for `doc_settlements_pending` within the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).

Migration `0130_comments_written_version` adds `comments.written_version`, the version of its document current when a comment was written on it without an anchor (the comment's graph node's `parent_version`, [Reference graph](#reference-graph)), and a `before insert` trigger that sets it to the highest `artifact_versions.number` of the document on every comment with `artifact_id` set and `anchor` null whose insert names none, so the earlier release's inserts during the roll record it too.
The column is nullable with no default, a catalog change that rewrites and scans no row;
its own migration, so its transaction holds `comments` `ACCESS EXCLUSIVE` alone, for milliseconds.
It refuses and rewrites no row; its census answers `0`.

Migration `0131_asks_written_version` does the same for `asks`:
its trigger sets an approval ask's `written_version` to `approval.version`, the version the request names when it opens, which stays while the row's `approval.version` moves with later versions, and that of an ask with `artifact_id` set, `anchor` null and `block_artifact_id` null to the highest version of its document.
Its own migration, so its transaction holds `asks` `ACCESS EXCLUSIVE` alone, for milliseconds.
It refuses and rewrites no row; its census answers `0`.

Migration `0132_component_facts` creates `component_facts`, when each component was made and last changed and the digest of its own fields at its last recorded change, keyed `(project_key, id)` as `components` is, which every import keeps from then on ("Reference graph" below).
Its foreign key to `projects` cascades, and it has none to `components`, whose rows every import deletes and inserts again.
Its one insert seeds a row with all three null for each component already stored: when those were made or last changed was never recorded.
It reads `components` under `ACCESS SHARE`, and the foreign key takes `SHARE ROW EXCLUSIVE` on `projects` for the catalog change.
It refuses and rewrites no existing row; its census answers `0`.

Migration `0133_comments_written_version_backfill` fills `written_version` on the comments with `artifact_id` set and `anchor` null stored before `0130`'s trigger:
each takes the highest version of its document created at or before it, the only record those rows have, so a comment written while a version's transaction was still open can name that version.
A comment the trigger recorded keeps its value, one on a document with no version that old keeps null, and no update trigger fires.
It takes `comments` `EXCLUSIVE` before it writes a row, as `0089` takes `issues`, so no write that locks two of its rows in another order deadlocks with it:
every read goes on, and every comment write waits until it commits.
Its census answers `0`: it fills a column only this release reads and changes no value any reader had, and it cannot name the column, which does not exist when the census is taken.

Migration `0134_asks_written_version_backfill` does the same for `asks`, holding `asks` `EXCLUSIVE`:
an approval ask takes `approval.version` of its `ask.opened` event (the type list of `events_ask_payload_id`, `0030`, lets the lookup read that index), the version the request named when it opened, and keeps null without one;
another ask with `artifact_id` set, `anchor` null and `block_artifact_id` null takes the highest version of its document created at or before it, as `0133` reads a comment's.
Its census answers `0` for the same reasons.

Migration `0135_server_processes` creates two tables:
`server_processes`, the registry of live server processes, and `server_build_announcements`, each build the fleet has announced as `server.started` (Running more than one process, above).
It reads, locks and rewrites nothing that exists, and the release before it neither reads nor writes either table, so that release runs over the new schema unchanged and the census answers `0`.
Migration `20261115051200_server_build_announcements_tuple_kinds` later adds `tuple_kinds` to `server_build_announcements`, a nullable `text[]` with no default: the relation kinds the announced build writes as tuples, from which the release that deletes an old arm of `graph_edges` reads whether the release a rollback would reach answers that arm's kinds from the store too.
A row a build of an earlier release inserts names only `commit` and lists no kinds, which is true of it; the column rewrites no row, the release before it never reads it, and its census answers `0`.

Migration `0136_dashboard_assets` creates `dashboard_builds`, `dashboard_assets` and `dashboard_build_assets`, where every server process publishes its dashboard build's assets at boot and from which it answers a page of another build that asks it for that build's chunks (`internal/dispatch/dashboard`).
It creates tables and touches no row; its census answers `0`.
The release before it never reads or writes these tables, so it serves beside `0136` unaffected while both run
— its own pages are served from its own image, as before
— and rolling Dispatch back past `0136` is an image rollback alone, with no schema to restore:
the tables are left for the next release that carries them, whose boot prunes what no build still needs.

Migration `20261130115613_dashboard_builds_last_live` adds `dashboard_builds.last_live_at`, when a server process of the build last left the registry, and a statement trigger on `server_processes` that stamps it for every build a delete takes a row of: a deregistration, or the prune of a process gone without one (`processes.PruneAge`, which stamps it ten minutes or more after the process left, never earlier).
The live socket's retirement reads it to count its hour from when the fleet last served another build (`GET /ws/live` in the `internal/dispatch/api` package documentation).
The column is a plain nullable add, a catalog change that rewrites no row, and `create trigger` takes `SHARE ROW EXCLUSIVE` on `server_processes`, a few rows, for the migration's short transaction, so a heartbeat waits behind it;
it refuses and rewrites no row, and its census answers `0`.
The release before it names its columns in every statement on `dashboard_builds` and never reads the new one, and the trigger stamps that release's builds too as their processes leave, so the two roll side by side; rolling back past it is an image rollback alone.

Migration `0137_request_keys` creates `request_keys`, the one record of every keyed write (Keyed writes, below), and its two indexes:
`request_keys_created_at`, for the sweep that deletes a key past its 24 hours, and the partial `request_keys_owed_sends` (`created_at`, over rows with no answer yet whose recovery point names a message), for the delivery sweep's read of a keyed send whose process died before its first attempt.
It is a new table that touches no row, which the release before it neither reads nor writes; its census answers `0`.
It follows `0129_document_edit_notices`, `0130_comments_written_version`, `0131_asks_written_version`, `0132_component_facts`, `0133_comments_written_version_backfill`, `0134_asks_written_version_backfill`, `0135_server_processes` and `0136_dashboard_assets`, which already use the preceding migration numbers.
From its release on, nothing reads or writes `broadcast_idempotency_keys` (`0055`), the broadcast's own key table before it;
it was kept through that release so a deploy of it could roll back, and `0141_drop_broadcast_idempotency_keys` drops it in a later release.

Migration `0138_pending_delivery_indexes` adds two partial indexes, `message_deliveries_pending` and `comment_deliveries_pending`, on the delivery attempts still pending, which the delivery sweep reads every minute (Keyed writes, below).
It reads, refuses and rewrites no row, and the release before it neither reads nor depends on them; its census answers `0`.
Each build holds its table's writes (a `SHARE` lock) for as long as it reads the table once.

Migration `0139_related_checks` adds three tables for the related-item check, which this release makes search by meaning first and by the project's rarest words.
`related_checks` holds one row per check of an issue, an ask or a decision block a document edit adds, written by the check itself once it has answered (a check that ran out of time, or whose request ended first, included;
the no-write related route records nothing):
its project and source, the actor, the outcome (`found`, `none` or `not_made`), how it searched (`meaning_and_keywords` or `keywords_only`, none when not made), the reason it was not made (`timeout` for the check's own allowance running out, apart from `cancelled` for the request that ran it ending first:
its client leaving for a write sent without an `Idempotency-Key`, the keyed run's own 10-minute bound for a keyed one) or searched by keywords alone, the lexemes it searched for, its keyword, meaning and total milliseconds and how many items it listed.
`search_term_stats` (how many of a project's searchable items hold each lexeme) and `search_term_totals` (how many searchable items the project has, and when they were counted) are the statistics the check picks its keywords from;
the term-statistics refresh, added with it, rebuilt a project's rows whole at boot and every 10 minutes, where `20261101182508`-`20261101182522` have it apply what changed, and the check only reads them.
Every row names its project with `on
delete cascade`, and a check's row also cascades from its issue, document or ask.
The tables are new, so the migration rewrites and refuses no row and its census answers `0`;
its foreign keys take the referenced tables' locks for milliseconds, as `0070`'s did.

Migration `0140_issue_embedding_spec` makes an issue's meaning-search text its title and its spec:
`issue_embedding_text(title, spec)` is the title, a blank line and the markdown of the latest version of the issue's primary document, or the title alone when that markdown is empty or only white space.
It replaces the function of `0073`'s issues trigger, which still fires on an insert or a title change, and adds a trigger on `artifact_versions` that queues the issue again when a new version of its primary document is written.
Replacing a function's body locks no table, so the migration takes `artifact_versions`' lock alone, for its trigger, as `0073`–`0077` each take one table's.
The coverage pass (Search, below) builds the same text, so an existing issue, whose row holds its title alone, is queued again by the first pass once an embedder runs and re-embedded at its title and spec;
nothing is re-embedded by the migration itself, and its census answers `0`.
While the release before it still serves, its coverage pass points those rows back at the title alone, and each pass of either release queues them again, so a roll that spans passes embeds some issues more than once;
a deployment with no embedder runs no pass and sees none of this.

Migration `0141_drop_broadcast_idempotency_keys` drops `broadcast_idempotency_keys`, the contracting half of `0137`:
a deploy that carries it can no longer roll back to a build from before `0137`, whose broadcast send writes that table.
It reads no row; dropping the table takes `ACCESS
EXCLUSIVE` on `broadcasts` too, because the table's foreign key puts triggers there, so a broadcast read or send waits for the instant the migration's transaction lasts.
Its census answers `0`.
It follows `0139_related_checks` and `0140_issue_embedding_spec`, which already use the preceding migration numbers.
Migrations `0145_events_person_words` and `0146_comment_deliveries_session` add two partial indexes for `GET /api/v1/agents/{session_id}/answers` (`sessionanswers.List`, see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), which every agent host reads on every model request.
`0145` created `events_person_words` on `events (created_at desc, id desc)` where the actor is a person and the type is `ask.answered`, `comment.created`, `message.created` or `message.answered`, and `20261111002445_drop_events_person_words` drops it:
the route reads a fifth type now and takes that window through `events_person_words_with_declines` (`20261111002444`, below) instead.
Through either of those indexes, the releases before `20261125131000` read the window's human events of those types, newest first, and kept those whose `published_destinations` hold the session's own topic.
A GIN index of `published_destinations` over every event would find the session's events directly, but the outbox appends each topic it published an event to that array, and every such append would then also write the new element's entry into the index:
a write load every outbox append would pay for a read only this route makes.
That holds for an index of every row, and not for the partial GIN index `20261125131000` creates (below), which takes an entry only for a person's event of the five types.
`0146` creates `comment_deliveries_session` on `comment_deliveries (session_id, created_at desc)` where `session_id` is not null:
the route reads the session's mentions created since an hour before its window as one range of it.
Each of these two was a plain `create index` inside the runner's transaction, so it held `SHARE` on its table while it built: writes to it wait, reads do not.
On a local Postgres 17 (two CPUs, `maintenance_work_mem` 64 MB) with `events` seeded to 1,000,000 rows (421 MB with its indexes, 126,541 of them in the index), `0145` built in 0.66-1.13 s over three runs and `0146` in 0.11-0.14 s on 50,003 deliveries.
Both censuses answer `0`: an index build refuses and rewrites no row, and the census report already counts and sizes each table it reads.

Migration `20261111002444_events_person_words_with_declines` creates `events_person_words_with_declines` on `events (created_at desc, id desc)` where the actor is a person and the type is `ask.answered`, `comment.created`, `message.created`, `message.answered` or `ask.resolved`, and `20261111002445_drop_events_person_words` drops `0145`'s index behind it.
The answers route lists a decline now — an ask a person chose not to answer — which it reads from the `ask.resolved` events whose `published_destinations` hold the session's own topic, so its read names five types and the four-type index cannot serve it at all.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`):
`events` is the largest table a deployment holds and grows with every write Dispatch makes, so the `SHARE` a plain build holds — which blocks every write to the table for as long as one read of it takes — grows with the table.
The drop lands in the same release because a read of four types implies the five-type predicate:
the release before this one reads `ask.answered`, `comment.created`, `message.created` and `message.answered`, a subset of the values the wider index is partial on, and Postgres proves that implication, so the wider index serves that build's read for as long as it keeps serving requests (`api.TestTheAnswersListHoldsADeclineForEachSessionItReached` explains both reads over a seeded `events` table and holds each to an index scan of it).
`drop index` takes `ACCESS EXCLUSIVE` on `events` for the instant it unlinks the index, inside the runner's transaction, so every read and write of an event waits behind it for that moment, and it reads no row of the table.
Both censuses answer `0`: an index build and an index drop each refuse and rewrite no row.
A failed concurrent build leaves an INVALID index of the new name on `events`, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot, so one failed build stops no later boot.

Migration `20261125131000_events_person_words_destinations` creates `events_person_words_destinations` on `events using gin (published_destinations, created_at) with (fastupdate = off)`, partial on the predicate of `events_person_words_with_declines`: a person's event of the five types.
The answers route (`sessionanswers.List`) tests the session's topic with `published_destinations @> array[<topic>]`, which GIN's `array_ops` serves, where no GIN operator class serves `= any`;
the column is `not null` (`0020_outbox_retry`), and for an array that is not null the two tests hold for the same rows.
So one index condition holds both the session's topic and the window's start, and on a database of production's size and shape the read reads through it only the session's events in its window: no event that only other sessions' topics received, and no delivery to the session older than the window.
Where the window holds far fewer of a person's events, the planner can read them all through `events_person_words_with_declines` and keep the session's, because that read costs fewer buffers there; it is still bounded by the window.
`events_person_words_with_declines` stays for two reasons: this release's read takes it on such a window, and a pod of the release before tests `= any` and reads through it while this release rolls out.
The index takes entries only for a person's event of the five types, at its insert and when the outbox writes the event's array, so the outbox's writes of every other event write nothing to it.
`fastupdate` is off: with GIN's pending list on, every search also reads the whole list beside the index, this read runs on every model request of every agent host, and the inserts that match the predicate are few, so each of them writes its entries into the index at once.
The operator class of `created_at` in a GIN index is `btree_gin`'s, which migration `20261125125703_btree_gin` creates, and a deploy applies `20261125125703` before the deploy that applies this migration:
a pending migration that creates an extension takes the concurrent index exemption from every later pending migration, so the census refuses this build beside it while `events` is above the table limit ("Pre-deploy census" below).
The build runs `concurrently`, outside the runner's transaction, for the reason `20261111002444` gives, and a start applies it before it serves, so its build is time the server is down at the deploy that carries it.
Its census answers `0`.

Migration `20261125131100_events_backlog_moves` creates `events_backlog_moves` on `events (issue_key, seq)`, partial on the conditions `backlogMoveLateral` (`internal/dispatch/api/priority_queries.go`) writes on the event: `type = 'issue.updated'`, `payload->'changed' @> '"status"'::jsonb` and `payload->>'status' in ('icebox', 'backlog')`.
That lateral reads when an issue in `backlog` or `icebox` was moved there, for the second fault of `GET /api/v1/priorities` and for the listing's `?moved=true`.
Postgres uses a partial index only where the query's conditions imply its predicate, so the predicate is written as the lateral writes its conditions and the lateral's text does not change;
a change to `model.IssueStatusesParked` needs a new index whose predicate holds the new list.
Through the index the lateral reads the issue's moves backwards from the newest and stops at the first, where before it read every event of each issue in backlog or icebox and sorted them.
It is built `concurrently` too, after `20261125125703`, and a start applies it before it serves, so its build adds to the time the server is down at the deploy that carries it.
Its census answers `0`.

Migration `20261125143901_issues_last_event_at` adds two nullable columns to `issues`, `last_event_at` (`timestamptz`) and `last_event_at_seq` (`bigint`), with no default and no check: the time and the seq of the issue's newest event.
An event append writes both in the `update issues` that advances `last_seq` (`QueueAppendWithLogins` in `internal/dispatch/events/broker.go`), and `GET /api/v1/priorities` takes each member issue's newest event from them where `last_event_at_seq` equals `last_seq` (`priorityReadQuery` in `internal/dispatch/api/priority_queries.go`), reading no event.
Where the two differ or the pair is null, the read probes the event of `last_seq` through `events_issue_key_seq_key`, so its answer is the same before the fill, in a roll and after a rollback.
Its `alter table` writes only the catalog: it reads no row and rewrites none, and holds `ACCESS EXCLUSIVE` on `issues` for the catalog write alone, under the runner's `lock_timeout`.
The release before names its own columns of `issues`, so it serves on this schema; an event it appends leaves the pair behind `last_seq`, and the read probes that row.
Its census answers `0`.

Migration `20261125144002_issues_last_event_at_backfill` fills that pair once, in one `update`, on each issue whose `last_seq` names an event and whose pair does not name it, from the issue's event of `last_seq`.
It takes a row lock on each issue it writes, and skips each row another transaction holds (`for no key update skip locked`), so it waits on no request's write and is in no deadlock cycle with one.
A row it skipped keeps its pair as it was, and the read probes that row until the row's next append fills the pair.
Its census answers `0`: it writes only the two columns `20261125143901` adds in the same release, so it changes no value any reader had, and it cannot name them, since they do not exist when the census is taken.

Migrations `20261203101732_priority_members`, `20261203101733_priority_members_tuples` and `20261203101734_priority_members_fill` store the `advances` membership that `GET /api/v1/priorities` otherwise walks on every request, the walk from each asserted `advances` relation down `issues.parent_key`.
`priority_members` holds one row for each priority and each issue its walk reaches: `own` where the issue's own newest `advances` tuple for that priority asserts it, `inherited` where an issue 1 to 32 links above it along `parent_key` does, and a row exists exactly when one of the two holds.
It keeps the pairs of a priority that has gone, which the reads leave out as they leave out its relations, and it declares no foreign key, so the census sizes no other table for it.
`20261203101732` creates the table, its index on `issue_key`, the functions `priority_members_lock` and `priority_members_recompute`, and two deferred constraint triggers on `issues`: after an insert with a parent, and after an update that changes `parent_key`.
`20261203101733` creates the deferred constraint trigger on `priority_tuples`, after an insert of an `advances` fact.
`priority_members_recompute` is the table's one writer: each trigger calls it at the commit of the write that fired it, for the subtree of the issue the write names, and the boot fill below calls it for each batch of issues; no Go code writes a row and no script reconciles the table.
It takes `priority_members_lock`, one advisory transaction lock, before it reads a source row, so two writes that each change what the other's recompute reads are recomputed one after the other, and it refuses to run under REPEATABLE READ or SERIALIZABLE, whose snapshot would not see a write committed while it waited for that lock.
An event append's update of `issues` sets no `parent_key`, so it fires no trigger.
Each trigger migration takes `SHARE ROW EXCLUSIVE` on its one table, which waits for that table's writers and for no reader, under a 500 ms `lock_timeout`, and no `ACCESS EXCLUSIVE` lock on any existing table.
The two tables' triggers are two migrations because a priority write locks `priority_tuples` and then `issues`, and an issue write `issues` and then `priority_tuples`: one migration that held the lock of one table while it waited for the other would wait for a write that waits for it, until its `lock_timeout` ended the attempt (`TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders` in `internal/dispatch/store`).
`20261203101734` creates `priority_members_fill`, the fill's one progress row: its cursor, `done`, and `migration_xid`, the migration's own transaction id, later than the commits of both trigger migrations.
Every statement of the two trigger migrations is catalog-only, so the census exempts them from its table-size limit, and `20261203101734` locks only the table it creates (`TestPriorityMembersMigrationsTakeNoAccessExclusiveLockOnReadTables`).
Each census answers `0`.

The fill, `store.FillPriorityMembers`, writes the membership of the issues and relations stored before the triggers existed; every process runs it in the background from boot (`api.RunPriorityMembersFill`), with no lease.
Before its first batch it waits until every write transaction older than `migration_xid` has ended (`pg_snapshot_xmin(pg_current_snapshot())` past it), so a write that began before a trigger existed is visible to it and none is missed.
That wait counts the write transactions of every database on the Postgres server, not this database's alone, so a long write in another database on the same server holds the fill back until it ends.
Each batch is one short transaction on the shared pool that takes `priority_members_lock`, then the progress row `for update`, recomputes the next 500 issues above the cursor in key order (`store.PriorityMembersBatch`), moves the cursor and commits; the batch that finds no issue left sets `done`, so two processes share the batches and each stops once `done` reads true.
It logs `dispatch: the priority_members fill began` with its cursor and batch size, `dispatch: the priority_members fill is filling` every 30 s while it runs, and `dispatch: the priority_members fill finished` with its issues, batches and duration.
A pass that has to wait for older transactions also logs `dispatch: the priority_members fill is waiting for transactions older than the migration` once, and a pass that finds the record done logs `dispatch: the priority_members fill has nothing to do: every issue stored before this release has its membership` and reads nothing else.
A failed pass is logged at ERROR and runs again about 30 s later; a progress row that is gone stops it for good.

Once the fill's record reads `done`, the full read and the summary of `GET /api/v1/priorities` and `GET /api/v2/priorities` take their member issues from `priority_members` (`priorityReadQuery`, `prioritySummaryQuery` in `internal/dispatch/api/priority_queries.go`).
Until then, and at a cut (`as_of`), they send the walking statements, and the two paths answer the same bytes (`TestThePrioritiesReadAnswersAsTheMergeBaseAnswers` in `internal/dispatch/api`).
A process reads the record at its first priorities read, again at most once a second while it reads not done, and keeps a done answer for its life.
`graphcensus.CensusPriorityMembers` compares the table with the read's own walk (`prioritystore.AdvancesMemberWalk`) in one repeatable-read transaction: it prints `census: priority_members table=N walk=N table_md5=… walk_md5=… only_in_table=N only_in_walk=N`, up to 20 rows of each kind of difference, and then `census: priority_members ok` or `census: priority_members REFUSED (N difference(s))`.
The tests run it; the `census` subcommand does not.
A rollback to the release before leaves the table, its functions, its triggers and the progress row in place: that release neither reads nor fills the table, its writes still fire the triggers, which keep the rows right, and a fill it cut short resumes from its cursor once this release boots again.

Migrations `20261205103100_issue_resolved`, `20261205103101_issue_resolved_components` and `20261205103102_issue_resolved_fill` store what each issue resolves by its parent chain, which every listing otherwise climbs for each row it lists: the repository walk's answer and whether it ran out of depth (`refs.IssueRepoTerms`), the priority walk's answer and the issue it comes from (`refs.IssuePriorityTerms`), and the key of the issue whose component attachment the issue takes (`api`'s `issueComponentsTerms`).
`issue_resolved` holds one row for each issue, and keeps out of the row what a reader reads by key: the project's default repository, the owner's mode and reason, and its members.
Its `issue_key` references `issues` with `on delete cascade`, so an issue's delete takes its row with it; the table is empty when the migration creates it, so the key validates no row.
`20261205103100` creates the table, the function `issue_resolved_recompute`, and two deferred constraint triggers on `issues`: after an insert, which recomputes the new issue alone, and after an update that changes `parent_key`, `project_key`, `priority` or `repo`, which recomputes the issue and every issue up to 32 links below it.
`20261205103101` creates the deferred constraint triggers on `issue_components`: after an insert or a delete, and after an update that moves a row to another issue, each recomputing the subtree of the issue the row is of; a write of a row's mode, reason or members moves no owner and fires none, and the issue write keeps to that: it updates an attachment row in place for an edit to `explicit` or `none` (`writeIssueComponents`), so only an edit to or from `inherit`, which adds or removes the row, recomputes the subtree.
`issue_resolved_recompute` is the table's one writer, called by the triggers at the commit of the write that fired them and by the boot fill below; it climbs each issue's chain with the walks' own rules and their 32-link cap, and writes only the rows it changes.
It takes `priority_members_lock`, the advisory transaction lock `priority_members_recompute` takes, before it reads a source row: the two tables' triggers fire on the same writes in orders that differ between transactions, and two locks taken in two orders would let two writers deadlock where one lock cannot.
It refuses to run under REPEATABLE READ or SERIALIZABLE, for the reason `priority_members_recompute` refuses.
An event append's update of `issues` sets none of the four columns, so it fires no trigger.
Each trigger migration takes `SHARE ROW EXCLUSIVE` on its one table, which waits for that table's writers and for no reader, under a 500 ms `lock_timeout`, and no `ACCESS EXCLUSIVE` lock on any existing table; the two are apart so that no migration holds the lock of one table while it waits for the other's (`TestTheIssueResolvedMigrationsTakeNoAccessExclusiveLockOnReadTables` in `internal/dispatch/store`).
`20261205103102` creates `issue_resolved_fill`, the fill's one progress row, with `migration_xid` later than the commits of both trigger migrations.
Each census answers `0`.

The fill, `store.FillIssueResolved`, writes the row of every issue stored before the triggers existed; every process runs it in the background from boot (`api.RunIssueResolvedFill`), with no lease, as the fill of `priority_members` runs: it waits for every write transaction older than `migration_xid`, and each batch is one short transaction that takes `priority_members_lock`, then the progress row `for update`, recomputes the next 500 issues above the cursor (`store.IssueResolvedBatch`), moves the cursor and commits.
It logs `dispatch: the issue_resolved fill began`, `dispatch: the issue_resolved fill is filling` every 30 s, `dispatch: the issue_resolved fill finished`, and, where it has to, `dispatch: the issue_resolved fill is waiting for transactions older than the migration` or `dispatch: the issue_resolved fill has nothing to do: every issue stored before this release has its row`.
A failed pass is logged at ERROR and runs again about 30 s later; a progress row that is gone stops it for good.

Once both fills' records read `done`, a listing of the present that names an `advances` key (`GET /api/v1/issues` and `GET /api/v2/issues`, unpaged or paged, pinned or not) sends the resolved text, which takes each row's repository, priority and component owner from `issue_resolved` and climbs no listed row's chain; only the priority filter keeps its own walk from its candidates (`issuePriorityFilterTerms`), as in every text (`listingResolved` in `internal/dispatch/api/issue_queries.go`).
Until then it sends what the release before sends: the stored text once `priority_members`' fill is done, which walks each row's chain for its other values, else the walking text; a listing that names no `advances` key, and a listing at a cut (`as_of`), keep the walking texts, since the table holds the present alone.
The texts answer the same bytes (`TestAPriorityListAnswersAsTheMergeBaseAnswers`, `TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheResolvedFill`, `TestAPriorityListAnswersAlikeWhileTheResolvedFillRuns`).
A process reads the record at its first such listing, again at most once a second while it reads not done, and keeps a done answer for its life.
`graphcensus.CensusIssueResolved` compares the table with the listing's walks (`refs.IssueChainTerm` and the terms over it) in one repeatable-read transaction: it prints `census: issue_resolved table=N walk=N table_md5=… walk_md5=… only_in_table=N only_in_walk=N`, up to 20 rows of each kind of difference, and then `census: issue_resolved ok` or `census: issue_resolved REFUSED (N difference(s))`.
The tests run it; the `census` subcommand does not.
A rollback to the release before leaves the table, its function, its triggers and the progress row in place: that release neither reads nor fills the table, its writes still fire the triggers, which keep the rows right, and a fill it cut short resumes from its cursor once this release boots again.

Migration `0147_message_deliveries_session_created` created `message_deliveries_session_created` on `message_deliveries (session_id, created_at desc) include (message_id)` where `state` is `sent`, for the same route's read of the session's sent message deliveries created since an hour before its window, and `20261114081436_drop_message_deliveries_session_created` drops it:
the route reads queued deliveries too now and takes that window through `message_deliveries_session_taken` (`20261114081435`, below) instead.
`message_deliveries_session` (`0051`) keys `session_id` alone, so through it that read fetched the session's whole delivery history and filtered it by time:
a long-lived session that receives every broadcast copy read all of its deliveries on every model request.
`0147`'s index held only the read's sent rows and carried the one column it returned, so the read was an index-only scan of the window's range, and a cached generic plan, which knows neither the session nor the window, chose it too:
costed as a plain `(session_id, created_at desc)` index it came within a percent of `0051`, which the generic plan kept.
`0051` stays for the conversation window, which reads every delivery a session ever received.
On the seeded database above, with one session given 60,003 sent deliveries (1,019 since an hour before its window), the read of them went from 58,984 rows fetched and discarded (798 buffers, 20-22 ms) to an index-only scan of the 1,019 (11 buffers, 0.3-0.4 ms), in the custom and the generic plan alike;
the index built in 0.34-0.52 s over three runs on 110,003 deliveries.
A plain `create index` inside the runner's transaction, it held `SHARE` on `message_deliveries` while it built: writes to it waited, reads did not.
Its census answers `0`.

Migration `20261114081434_delivery_queued_state` adds the fourth delivery attempt state, `queued`: the Envoy listener took the message and stored it for a session it knows and that is not running, which reads it when it runs again.
It drops `comment_deliveries_state_check` (`0039`) and `message_deliveries_state_check` (`0046`) without `cascade` and adds each back `not valid` with `queued` beside `pending`, `sent` and `failed`, so no stored row is read:
no row can fail a check wider than the one it was written under.
It adds `message_deliveries.connected_only`, a nullable `text` column with no default whose one other value is `connected_only` (its own check, also `not valid`), set on every attempt of a message whose request asked the listener for a session that is running now:
attempt 1 records the request's `connected_only`, and every later attempt of the message inherits attempt 1's value.
No row records the switch rule: every send of a person's own Send or Aside, not one an agent wrote for them, on no issue, no broadcast's copy, whose body is one `/model <value>` or `/effort <value>` line asks it whatever its row holds (`isSessionSwitch`, `deliverMessageResuming`), so a switch an earlier release stored with no flag is held to a running session on its Retry, Use Aside instead or resume too, and every other message, a BTW and an agent's message for its person among them, is queued.
The release before this one writes only `pending`, `sent` and `failed` and never names the column, so the two builds run against the widened schema at once.
Each statement is one of the census's catalog-only `alter table` forms, so the census exempts the migration from its table size limit at any size, and each takes `ACCESS EXCLUSIVE` on its table for its catalog write alone.
Its census answers `0`: it refuses and rewrites no row.
Rolling back past it is an image rollback alone while no row carries `queued`; once one does, the checks have to be widened again by hand before an earlier set is restored.

Migration `20261114081435_message_deliveries_session_taken` creates `message_deliveries_session_taken` on `message_deliveries (session_id, created_at desc) include (message_id, state)` where `state` is `sent` or `queued`, and `20261114081436_drop_message_deliveries_session_created` drops `0147`'s index behind it.
The answers route reads a session's queued message deliveries beside its sent ones, so its read names two states and `0147`'s `sent`-only index cannot serve it at all.
The index carries `state` beside `message_id` because Postgres drops an index predicate's clause from a scan only where the query's clause and the predicate imply each other, so over two states it keeps the read's own `state in ('sent', 'queued')` as a filter, which an uncarried column would turn into a heap read of every row the scan found.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`):
`message_deliveries` grows with every message and broadcast copy Dispatch sends, and a plain build holds `SHARE` on it, which blocks every write, for as long as one read of the table takes.
The drop lands in the same release because a read of `sent` alone implies the two-state predicate:
the release before this one reads `state = 'sent'`, and the wider index carries every column that read returns, so the planner reads it index-only through the wider index for as long as that build keeps serving requests.
`drop index` takes `ACCESS EXCLUSIVE` on `message_deliveries` for the instant it unlinks the index, inside the runner's transaction, and it reads no row of the table.
Both censuses answer `0`: an index build and an index drop each refuse and rewrite no row.
A failed concurrent build leaves an INVALID index of the new name on `message_deliveries`, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot, so one failed build stops no later boot.

Migration `0142_item_blocks` creates the tables behind the blocks of a comment or message as graph nodes ("Reference graph" below):
`comment_blocks`, `message_blocks`, `comment_block_texts`, `comment_block_state`, `message_block_state`, `comment_block_refs` and `message_block_refs`, each with a foreign key to `comments` or `messages` that cascades, with their indexes, among them the partial `comment_block_state_owed` and `message_block_state_owed` through which the block-index reconciliation reads what is owed.
It adds the nullable `replies_to_block` to `comments` and to `messages`, a catalog change that rewrites and scans no row, with a partial index on each.
It creates the trigger function `item_blocks_owe`, which no trigger calls until `0143`, and re-states the `graph_edges` view with six more arms:
a current block's `part_of` edge to its comment or message, the links a current block holds, and a reply's `replies_to` edge to the block it names, under the storage kinds `comment_block` and `message_block`, which a build without them skips as unknown kinds.
Adding the columns holds `comments` and `messages` `ACCESS EXCLUSIVE`, and re-stating the view holds `graph_edges` `ACCESS EXCLUSIVE`, for the migration's short transaction, so every read and write of a comment or message, and every reference read, waits behind it.
It writes no row: the state rows are seeded by `0143` and `0144`, after their triggers.
It refuses and rewrites no existing row; its census answers `0`.

Migration `0143_comments_item_blocks_trigger` attaches `item_blocks_owe` to `comments`, `after
insert or update of body`: a comment any build writes is owed a block index (`comment_block_state.owed_at`), which a block-aware build clears by indexing the comment in the same transaction, so a comment a build without the index writes during the roll, or after a rollback, stays owed until the reconciliation indexes it.
In the same transaction it then owes an index to every comment already stored, reading `comments` once.
The trigger takes `SHARE ROW EXCLUSIVE` on `comments` alone until the commit, so a comment write waits behind it, while a read does not, and no comment is written between the trigger and the seed.
Its census answers `0`: the one table it writes is `0142`'s, which holds no row at deploy, and the rows it inserts are new work owed, not a rewrite.

Migration `0144_messages_item_blocks_trigger` does the same for `messages`, `after insert`, a direct message included (no release of that build edited a message), and owes an index to every message already stored, reading `messages` once.
Its trigger takes `SHARE ROW EXCLUSIVE` on `messages` alone, so a message write waits behind it while a read does not.
Its census answers `0` for the same reasons.
Migration `20261110224508_post_corrections` replaces that trigger with `after insert or update of body`, the comment twin of `0143`'s, so an edited message is owed a block index as an edited comment is.

Migration `0148_asks_anchor_artifact_id` creates `asks_anchor_artifact_id`, an index over the asks whose `anchor` is set of `case when anchor->>'artifact_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (anchor->>'artifact_id')::uuid end`:
the uuid cast `comments_anchor_artifact` (`0032`) indexes, guarded by the form every server-written anchor carries, since an unguarded cast would fail the boot over an anchor an earlier release could store.
Settlement's sweep reads through it the marks a document's asks record, by the anchor's document alone, so an ask that also names an ask block on another document (`block_artifact_id`) keeps its mark on the document its anchor names.
Building it takes `SHARE` on `asks`, so ask writes wait for the build; it rewrites no row and refuses none, so its census answers `0`.
An anchor whose artifact id is not a lower-case document id is left out of the index, which costs the read nothing
— its text comparison never matched such a spelling either — and each boot logs the count of those asks with a warning when there are any.
The release before it never reads the index and serves beside it unchanged, except that its sweep still drops the mark of an ask holding both columns (no such row is written today), and rolling Dispatch back past `0148` is an image rollback alone:
the index is left for the next release that reads it.

Migration `0150_dpop_proofs` creates `dpop_proofs`, the record of every RFC 9449 DPoP proof Dispatch has accepted, and its expiry index.
A caller presenting an access token the secrets broker issued signs a fresh proof of that token's key for each request (`internal/ciphertoken`), and the row keyed on the proof's `jti` and normalized `htu` is what refuses the same proof presented twice;
the maintenance pass deletes every record past its proof's acceptance window beside the idempotency-key sweep.
It is a new table that touches no row, which the release before it neither reads nor writes; its census answers `0`.

Migration `20261028195714_doc_compaction_owed` creates `doc_compaction_owed`, the documents with rows a compaction could fold, which the hourly compaction sweep reads in place of a scan of `doc_updates`:
every append names its document there in the statement that inserts its row once that row is not the document's first, and a compaction that leaves no row above its fold point, a rebuild, a delete and the sweep (for a document with no row after its first) remove it, each under the document's lock.
It has no foreign key, so no append that names a document locks `artifacts`.
Its one insert names every document holding more than one row;
it reads `doc_updates` under `ACCESS SHARE` and writes only the table it creates, so `doc_updates`, which may be past the census's 1 GiB limit, is not a table it touches.
The release before it neither reads nor writes the table:
a document only that release appends to during the roll is compacted by the new release's queue on its next append or load.
It refuses and rewrites no existing row; its census answers `0`.

Migration `20261101143201_duty_holds` creates `duty_holds (name, holder, token, expires_at)`, one row per name a process holds by renewing it (`duty.Hold`):
the events outbox's publisher holds `dispatch-outbox` there, and each delivery intake holds one name per durable (Running more than one process, above).
`expires_at` is always the database's `now()` plus the hold's TTL, so a lapse is judged on the database's clock and never on two hosts' wall clocks.
`token` is free text the holder records: the outbox's host and process id, and an intake's deliver subject, or `<subject> start=<seq>` while a take-over is pending, from just before the take-over deletes the durable until it has created it again at stream sequence `<seq>` (`delivery/held_durable.go`, `intakeHoldToken`).
A release deletes the row and notifies `dispatch_duty_holds` with the name in one statement, which wakes a standby at once.
It creates a table and touches no row, and the release before it neither reads nor writes it; its census answers `0`.
Its identifier is the UTC moment it was created, as every migration added since the numbered series closed is (Database migrations, above).

Migration `20261118020802_github_read_attempts` creates `github_read_attempts`, the newest attempt of each GitHub read Dispatch makes under a lease, which `/healthz` answers as `github` (see `cmd/dispatch` command documentation).
The key is `read`, and a check holds it to the four names `webhook_redelivery`, `architecture_import`, `delivery_reconcile` and `ci_reconcile`.
`at` is when the attempt was recorded, by the database's clock, `succeeded` whether it sent requests to GitHub and noted no failure, and `cause` the text of its first failure, at most 1,024 bytes;
two checks hold `cause` to that length and null exactly when `succeeded` is true.
The loop that holds a read's lease writes that read's row over the one before it when its pass ends (`store.GitHubReadAttempts.Record`), and a row trigger notifies `dispatch_github_read_attempts` with the read's name at each write, which refreshes every process's copy of the record (Background loops, above).
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261117100000_issue_facts` creates `issue_facts`, one row of each issue's stored Legion facts per project and issue (`internal/dispatch/legionfacts`; Background loops, above, says who writes it, and `GET /api/v1/projects/{key}/legion/board` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) says who reads it), with `issue_facts_closed` on `(project_key, closed_at desc)`, `issue_facts_root` on `(project_key, root_key)`, `issue_facts_written_build` on `(project_key, written_build)` and the partial `issue_facts_merged` on `merged_at`, and `issue_facts_cursor`, the facts consumer's positions in the event log, the Legion state intake's observations and the change log, and the row `stamped_builds_roll`, whose `at` is the last moment a pass found two stamped builds serving at once.
Migration `20261117100003_issue_facts_computed` creates `issue_facts_computed`, the build that last read each project whole (`main.buildCommit`, or the process's own build name where the image build stamped none).
Migration `20261117100007_issue_filings` creates `issue_filings`, each issue a Legion session filed, with its filer's role, issue and phase, its class and its current tree root, and `issue_filings_day`, `issue_filings_filer` and `issue_filings_written_build`.
Migration `20261117100001_delivery_changes_pending` creates the change log's outbox, `delivery_changes_pending`, with the function `delivery_changes_drain` that moves its rows into `delivery_changes` under the change log's lock, a batch at a time, and the plain function `delivery_change_log_pending` that the tables' trigger functions call to record a change there: it inserts one pending row, notifies `delivery_changes` and answers the row's id as a `bigint`, taking no lock.
It widens `delivery_changes_kind_check` to the kinds `issue_facts` and `issue_filings`, and to the three eval kinds, whose triggers a later release adds, in two statements of its one transaction, which drop the check and add it again `not valid`, so no moment passes with the column unchecked.
Migrations `20261117100002_issue_facts_changes` and `20261117100019_issue_filings_changes` add the triggers `issue_facts_changed` and `issue_filings_changed`, which record each changed row as one pending change (`issue_facts`: the project, the issue and its close time before and after; `issue_filings`: the project, the filed issue and its filing time before and after), and record none for an update that moves only `updated_at`.
New tables and triggers on them, and a check constraint dropped and added again `not valid` on `delivery_changes`, which scans no row, so the migration holds `ACCESS EXCLUSIVE` on the table for the catalogue change alone: the previous release neither reads nor writes the new tables, writes only the kinds the old constraint admitted, and each census answers `0`.

Migration `20261127133240_delivery_changes_drain_at` replaces `delivery_changes_drain` so each moved row takes its `at` from the database clock under the change log's lock.
This keeps a delayed outbox row from aging out before a change with an earlier sequence.
The migration changes one function without reading or rewriting any stored row, so its census answers `0`.

Migration `20261128041128_issue_facts_plan_tuples` adds `issue_facts.plan_tuples` and `issue_facts.run_tuples`, each `bigint not null default 0`: the counts of the tuples of the issue's plans and of its runs that the row's computation read, which the Legion facts consumer compares with the counts now to find a plan or run write whose `dispatch_workflow_plans` or `dispatch_workflow_runs` notification it never heard (Background loops, above).
A column with a constant default is a catalogue change that rewrites no row, so the migration holds `ACCESS EXCLUSIVE` on `issue_facts` for its one `alter table` alone; a row it leaves at `0` is written again by the first whole read of each project under the new build, and its census answers `0`.

Migration `20261120222732_block_refs_to_source` creates `block_refs_to_source` on `block_refs (to_kind, to_id, ((artifact_id)::text))`, and `20261120222733_drop_block_refs_to` drops `0121`'s `block_refs_to` on `(to_kind, to_id)` behind it.
`heldByABlock`'s probe of `block_refs` (`refs/graph.go`) compares all three columns, and through `block_refs_to` it read every block link into the node once for each document that mentions it and filtered the source document: 999,000 rows removed for an issue that 1,000 documents mention in their text and in two blocks each.
The new index's first two columns are the old one's, so every read `block_refs_to` served it serves, and `block_refs` keeps one index of targets, with the key the target indexes of `comment_block_refs`, `message_block_refs` and `ask_block_refs` already have.
The build is a plain `create index` in the runner's transaction, not `concurrently`.
Under the `Recreate` rollout of the release it shipped in, production ran one app pod, which migrates before it listens, so no writer ran while the build held `SHARE` on `block_refs` for one scan of the table.
Production now runs two replicas under `strategy: RollingUpdate`, which overlaps the old and the new pods, so where a deployment applies this migration in a rolling update, the build holds off the old pods' writes to `block_refs` for that scan (below).
The census admits it only while `block_refs` is under `CensusTableLimit` and refuses it above, and then the build must be rewritten in the concurrent form (`-- pgmigrate:non-transactional`, `create index concurrently if not exists`, alone in its file) before the deployment can move.
The drop sets `lock_timeout` to `120s` for its own transaction, because it takes `ACCESS EXCLUSIVE` on `block_refs` for the instant it unlinks the index and waits for any read an earlier pod left running or still runs, which can outlast the runner's three attempts under the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
That bound holds on each try, and `store.Migrate` tries a migration up to 3 times after a lock timeout (`pgmigrate.RetryLockTimeouts`), so the drop waits up to 120 s on each of those 3 tries.
Where two builds serve at once, the build holds off the earlier build's writes to `block_refs` for its scan, and the drop its reads and writes for as long as it waits, up to 120 s on each of `store.Migrate`'s 3 tries.
Both censuses answer `0`: an index build and an index drop each refuse and rewrite no row.
The release before them reads `block_refs` by `to_kind` and `to_id` alone, which the new index serves, so it runs unchanged beside them.

Migration `20261101030537_server_processes_schema` adds four columns to `server_processes`:
`schema_version` and `schema_creatable`, the document schema numbers each process reads and creates, which the document socket's admission reads (Two builds at once, above);
`embedder_identity`, the identity of the process's embedder; and `file_store`, whether it stores files in a bucket.
Their defaults are constants (`0`, `0`, `''` and null), so Postgres rewrites no row, and a row at the defaults is a process of the release before it, which names its columns in every statement on the table and so neither reads nor writes these.
Nothing else is read, locked or rewritten, and its census answers `0`.

Migration `20261101030538_embedder_active` creates `embedder_active (one, identity, since)`, at most one row (`one` is the primary key and can only be true):
the embedder identity whose processes embed and drop vectors (Search, below).
It is a new table: nothing existing is read, locked or rewritten, the release before it neither reads nor writes it, and its census answers `0`.

Migration `20261101143203_outbox_claim` gives the outbox's batch read three partial indexes and drops the two the per-row claim read.
`events_outbox_fresh` on `(id)` holds the unpublished events never tried, `events_outbox_retry` on `(next_attempt_at, id)` those waiting on a back-off, and `events_outbox_owner` on `(coalesce(issue_key, artifact_id::text, project_key), id)` each owner's unpublished events;
none holds a published event or a pending subscription command, so the read walks past neither.
It adds `events.publish_error`, nullable text with no default, a catalog change that rewrites no row:
why an event's last attempt failed, cleared once it is published.
It drops `events_unpublished` (`0003`) and `events_unpublished_ready` (`0020`), which only the per-row claim read;
the release before it reads neither the new column nor the new indexes, and its claim still runs without the dropped ones, at a cost.
That claim's predicate, `coalesce(payload ->> 'pending', 'false') <> 'true'`, proves none of the three new indexes' `(payload ->> 'pending') is distinct from 'true'`, so the earlier release reads the whole of `events` in a sequential scan on every scan it makes:
on 1,000,000 event rows, the last 100 unpublished, on Postgres 17, 125 ms and every one of the table's 19,231 pages, where `events_unpublished` took 3.4 ms.
It pays that while it serves beside this release in a rolling update, which is one more reason to deploy this release with `strategy: Recreate` (below), and for as long as a rollback to it lasts.
The migration runs in one transaction, so every lock it takes is held until it commits.
It builds the three indexes first: each reads every row of `events` under `SHARE`, which holds writes to `events` from then until the commit and lets reads go on (no `concurrently`, which a migration's transaction cannot run):
1.1 s on 1,000,000 event rows and 7.2 s on 5,000,000, on Postgres 17 with two cores.
It then adds the column and drops the two old indexes, each under `ACCESS EXCLUSIVE`, which holds reads of `events` too, so reads wait only for those last statements, which rewrite no row, and for the commit.
Its census answers `0`, since it refuses and rewrites no row, and the census reports `events`, the table it locks, with its row count and size.

From `20261101143203`'s release on, `next_attempt_at` is only a back-off, and an unpublished event holds back its owner's later events from each destination it has not reached.
The rows that start doing so at the deploy are the unpublished events that are not pending commands;
count them by attempt before the deploy with `select attempt_count, count(*) from events where published_at is null and
(payload ->> 'pending') is distinct from 'true' group by attempt_count order by attempt_count`.
The release before it takes no publisher hold and still claims and publishes batches of its own, and this release reads those one-minute claims as back-offs alone, so while a rolling update runs both the two publish side by side:
an issue's events can arrive out of order, as they could between two processes of the earlier release, and one event can be sent by both, its second copy dropped by JetStream's MsgId or by its receiver's dedupe.
A deployment that wants neither, nor the earlier release's whole-table claim scans, replaces the running server rather than rolling it for this one release (`strategy: Recreate`).

Migration `20261116112354_events_refused_destinations` adds `events.refused_destinations`, nullable `jsonb` with no default, a catalog change that rewrites no row:
an object of subject to error text, with one entry for each destination that NATS refuses the same way however often it is sent (`bus.ErrRefused`) and whose stand-in NATS refused too.
The outbox writes each such subject there, merged with what the row holds, and never into `published_destinations` (`recordBatch` in `internal/dispatch/outbox/publisher.go`).
Its planner skips the subjects of both columns, so no retry sends a refused destination again (`publishBatch`).
An event whose other destinations are all reached is published, with no attempt counted.
The release before it neither reads nor writes the column and still records a refused destination in `published_destinations`, so the two roll side by side.
It refuses and rewrites no row; its census answers `0`.

Migration `20261101180039_comment_fallback_copies` creates `comment_fallback_copies`, the copies of a new comment the outbox held back for a mention it waits on no longer - one the delivery sweep resends, one a sender still holds queued behind a lane held past a claim lease, and one a Retry overtook while its sender holds it - one row per comment and destination topic, which the outbox's fallback pass publishes once that send fails and settles with nothing published once it lands, or once the author has deleted the comment (`publishFallbackCopies` and `fallbackCopyWithdrawn` in `internal/dispatch/outbox/mentions.go`), and its partial index of the unsettled rows.
It names no other table, so a plain `create table` and `create index` in the runner's transaction lock only the new table, and the release before it neither reads nor writes it, so that release runs over the new schema unchanged and the census answers `0`.
That release does not publish a `comment_fallback_copies` row either:
it has no fallback pass, and its outbox skips an event already published, so a copy a row holds is never sent once it serves alone.
Before rolling back past `20261101180039`, run `select count(*) from comment_fallback_copies where settled_at is null` and roll back only when it answers `0`, or let this build drain the rows first.

Migration `20261124134448_outbox_role_copy_expiries` creates `outbox_role_copy_expiries`, one row for each copy the outbox kept on a role's kept lane whose hour ended with no session taking it, as the listener's expiry notice names it (event, role, its stream sequence, its dedupe key, and when it was kept and dropped), keyed by event, role and `keep_attempt`, the outbox's own count of that pair's expiries (1 for the first), with the outbox's keep of the next attempt as the row's own outcome (`readKeptExpiries` and `keepExpiredCopiesAgain` in `internal/dispatch/outbox/role_expiry.go`), and its partial index of the unsettled rows; `outbox_kept_expiry_cursor`, the one row holding the stream sequence of the last notice the outbox read and the identity of the stream that sequence counts in, so a stream created again is read from its first notice; and `outbox_role_undelivered_notes`, one row for each event recorded undelivered to a role, grouped into one-hour windows per issue and role, each window's message posted on the issue once its hour ends (`postUndeliveredNotes` in `internal/dispatch/outbox/role_undelivered_notes.go`), with its two indexes.
It names no other table, so a plain `create table` and `create index` in the runner's transaction lock only the new tables, and the release before it neither reads nor writes them, so that release runs over the new schema unchanged and the census answers `0`.
That release reads no notice either: the notices the listeners store meanwhile wait in the stream, and the first process of this release reads them from the stream's first one on, so a notice stored while the earlier release served is acted on as long as the stream still holds it.
Before rolling back past `20261124134448`, run `select (select count(*) from outbox_role_copy_expiries where settled_at is null) + (select count(*) from outbox_role_undelivered_notes where posted_at is null)` and roll back only when it answers `0`, or let this build drain the rows first: the release before has no expiry pass, so a row left unsettled is an event that is neither kept again nor recorded undelivered, and a note left unposted is a message nobody posts.

Migration `20261101144855_block_pointer_links` gives `block_refs` a nullable `to_types text[]`, the types a typed block's `block[]` pointer may point at (null:
any), creates the function `block_ref_listed(to_types, to_id)`, true when `to_types` is null or no current `document_blocks` row of the target has a type outside it, and re-states `graph_edges` with `0142`'s arms, its `block_refs` arm listing a row only while `block_ref_listed` holds ("Reference graph" below states the typed block rules).
The column is added with no default, so no row is rewritten, and the previous release, which neither reads nor writes it, keeps writing rows that hold null and so are listed as before.
The column takes `block_refs` `ACCESS EXCLUSIVE` and the view `graph_edges` `ACCESS EXCLUSIVE` for the migration's short transaction, so a block index write and a reference read wait behind it.
It refuses and rewrites no row; its census answers `0`.
The shipped `plan_task` and `check` declare the `block[]` attributes `serves` and `needs`, so a document written since they shipped holds pointer rows, which a build that does not read `to_types` lists as it lists every other `block_refs` row.

Migration `20261101182419_ask_followers_session` creates `ask_followers_session_id` on `ask_followers (session_id)`, for the `followed_by` arm of `graph_edges`, which `refs.BacklinkCounts` now reads directly rather than leaving the planner the whole view.
The arm reads `ask_followers` by `session_id` and had no index for it:
the table's primary key leads with `ask_id`, which cannot serve that predicate, and its only other index, `ask_followers_ask_id_text` (`0032`), is on the ask as well, so every count of a session's backlinks scanned the table.
A plain `create index` inside the runner's transaction, it holds `SHARE` on `ask_followers` while it builds:
the build waits out a write of a follower already open and holds off a new one for that moment, while reads are not held, and the table is small.
Its census answers `0`: one index on an existing column, refusing no row and rewriting none.

Migration `20261101182426_asks_issue_key` creates `asks_issue_key` on `asks (issue_key)`, for the read of every ask of one issue that `GET /api/v1/issues/{key}/asks` makes with no state filter (`api/asks.go` `listIssueAsksQueryAll`) and for the reference closure's read of an issue's asks.
No index served either: `asks_open` (`0001`) is partial on `state = 'open'`, which a read asking for every state cannot use, and every other index of `asks` is keyed on something else, so both scanned the table.
The read orders by `created_at, id` within the issue, so `(issue_key, created_at, id)` would be strictly better
— the index would answer the order too and leave the plan no sort
— and this migration keeps the plain key the spec names, because the sort is over one issue's asks and this release does not change the statement.
A plain `create index` inside the runner's transaction, it holds `SHARE` on `asks` while it builds: ask writes wait, reads do not.
Its census answers `0`: one index on an existing column, refusing no row and rewriting none.

Migration `20261101182433_messages_issue_roots` creates `messages_issue_roots` on `messages (issue_key, created_at, id)`, for the read of an issue's root messages that `GET /api/v1/issues/{key}/messages` makes, `where issue_key = $1 and in_reply_to is null order by created_at, id` (`api/messages.go` `listIssueRootMessagesQuery`).
No index of `messages` led with `issue_key` — `messages_in_reply_to` (`0033`) leads with the parent and `messages_search` (`0061`) is the text index
— so every read of an issue's threads scanned the table, 15.8 s of database time in the 24 hours to 2026-10-30 22:00Z.
The key is the read's predicate and then its order, so the plan takes one range of the index and sorts nothing.
It is deliberately not partial on `in_reply_to is null`:
the reference closure reads an issue's messages whatever they reply to, and one whole index serves both reads.
A plain `create index` inside the runner's transaction, it holds `SHARE` on `messages` while it builds:
message writes wait, reads do not, and the census of 2026-10-30 gives `messages` 5,810 rows and 20 MiB.
Its census answers `0`.

Migration `20261101182440_drop_asks_open_artifact` drops `asks_open_artifact`, `asks (artifact_id) where state = 'open' and artifact_id is not null` (`0009`).
It was built for the one read that lists a document's open asks (`api/asks.go` `listArtifactAsksQueryOpen`), and that read uses `asks_artifact_id` (`0032`) instead, which a plan test holds it to;
the index audit of 2026-10-25 found `asks_open_artifact` unused from 2026-10-16 to 2026-10-25.
An index nothing reads is write cost on every ask that opens, closes or changes its document, and one more plan for the planner to cost on every read of `asks`.
The drop is a contracting change, and the expand-then-contract rule does not hold it to the next release:
an index is not a shape the running code reads, so the release before this one and the release after it both keep working over this schema, with one plan choice fewer.
`drop index` takes `ACCESS EXCLUSIVE` on `asks` for the instant it unlinks the index, inside the runner's transaction, so every read and write of an ask waits behind it for that moment.
Its census answers `0`: the drop reads no row, refuses none and rewrites none, and the census report still names `asks`, the table behind the index, so a deployment sees what it locks.
No operator follow-up: nothing is left to rebuild, and a rollback past it is an image rollback alone, since no release reads the index.

Migration `20261101182447_document_search` creates `document_search`, one row for each document holding its latest version's `search` vector (`artifact_id`, `number`, `created_at`, `search`), and `document_search_vector`, the GIN index over that vector.
Search's document arm, the related-item check's and the related-terms probe's each read every document's latest version through a lateral join and tested `v.search @@ q.tsq` on it before this release, because `artifact_versions.search` has no index and can have none:
`0010` left it out, since an index over every version would also find a word only an old version holds, and `artifact_versions` is 5.2 GiB, above the size the pre-deploy census lets a migration touch.
One row per document is an index over exactly the versions search reads.
The table declares no foreign key to `artifacts` or to `artifact_versions`:
a `references` makes the census size the table it points at, and when this migration was written the census did not admit a `create table`, so a key to `artifact_versions` would have refused every deploy carrying this migration.
Today the census still sizes the table a `references` points at, and it holds that table to the limit unless the migration is exempt ("Pre-deploy census" below), which needs the census to admit every statement of the migration.
Nothing is lost by leaving it out, because every reader joins `artifacts` on `a.kind = 'doc'`, so a row whose document no longer exists cannot surface;
there is no delete path and no trigger for one, since no production code path deletes an artifact or a version.
Both statements lock only the table this same migration creates, which no other session can reach before the commit, so the transaction holds nothing of `artifacts` or `artifact_versions` and takes milliseconds.
Its census answers `0`: the table is new and holds no row, and the migration reads no other table.
No operator follow-up — `20261101182454` keeps the table in step and the boot's fill (`20261101182501` below) covers the documents already stored, both in the same boot.

Migration `20261101182454_artifact_versions_document_search_trigger` creates `artifact_versions_document_search`, the function and the `after insert or update of markdown, search` trigger on `artifact_versions` that writes each version into `20261101182447`'s table under `on conflict (artifact_id) do update … where excluded.number >= document_search.number`, so a late write of an older version and an edit of an old version both leave the latest version's vector in place.
It fires after `0058`'s BEFORE trigger has filled `search`, and `when (new.markdown is not null)` keeps a version with no markdown
— an image or a file upload, whose vector is null — from blanking the document's row, exactly as `0122`'s trigger guards itself.
`update of search` is in the column list so that a writer setting the vector directly cannot leave the table behind.
A function and a trigger are the migration's only two statements, which is what exempts it from the census's table-size limit (`internal/pgmigrate/exempt.go`):
neither reads a row, so the time they hold their lock does not grow with the table.
Its census answers `0`: a trigger runs only on later writes and rewrites no row already stored.

The risk `20261101182454` carries is its lock.
`create trigger` takes `SHARE ROW EXCLUSIVE` on `artifact_versions`, the 5.2 GiB table every document save writes and every search page still reads for its snippet:
a read is not held, since `ACCESS SHARE` does not conflict with it, but every version write waits for the commit, and the migration waits for every version write already in flight.
Every migration runs with `lock_timeout` at [`pgmigrate.LockTimeout`](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), and the runner applies one whose lock wait outlasts it `pgmigrate.LockTimeoutAttempts` times, three, pausing with doubling pauses (two seconds then four seconds) between attempts and holding nothing meanwhile.
A holder that outlives all three fails the migration and the boot with it:
that pod never serves, the release before it keeps serving every request, and the deployment reports the new pod crash-looping.
A retry is safe — the failed attempt's transaction rolled back, so nothing of it is in the database and no version record was written, and the next boot applies the migration again from the same state.

Migration `20261101182501_document_search_backfill` creates `document_search_backfill`, the one row that records how far the fill of `20261101182447`'s table has got:
the keyset cursor (`artifact_id`, the highest document the pass has covered, the all-zero uuid before its first batch) and `done`.
It writes no `document_search` row and reads no large table, so it locks only the table it creates and commits in milliseconds.
Its census answers `0`: a new table, whose one row the migration inserts.

The fill itself is `store.FillDocumentSearch`, which the boot runs immediately after the migrations and before the server serves (`cmd/dispatch/main.go`), not a migration.
A migration is one transaction, and the single statement this used to be
— `insert … select distinct on (artifact_id) … from artifact_versions where markdown is not null order by artifact_id, number desc` — measured 35.5 s on a production-shaped database (`artifact_versions` 3337 MB, 200,000 versions, 40,000 documents), with every row it wrote uncommitted for those 35.5 s.
`20261101182454`'s trigger is live by then, so a version write to a document the statement had already written ran its own `insert … on conflict (artifact_id) do update` on that key and waited for the whole statement;
that writer holds its issue's owner lock (`store.LockOwner`) and its document's room for the whole wait, every other write on that issue queues behind it, and an API writer sets no `lock_timeout`.
Each batch is instead one short transaction that takes the next `store.DocumentSearchFillBatch` documents by keyset above the cursor, writes their latest versions under the same write guard as `20261101182454`'s trigger (`on conflict (artifact_id) do update … where excluded.number >= document_search.number`, so a row the trigger wrote while the pass runs is never replaced by an older one), moves the cursor and commits.
The batch is 1,000 documents, about 0.9 ms a document on the shape above, so a batch is about a second and the pass about forty of them, and a writer that meets a key the pass holds waits for one batch rather than for the whole fill.
The cursor is taken from the ids the batch read and never from the insert's `returning`, because a row the guard skips returns nothing and the cursor would stall on it;
the pass is finished when a batch takes no further id, and each batch is idempotent, so running it twice, or from two processes at once, writes the same table.
A boot after the pass has finished reads that one row and stops, so it costs no read of `artifact_versions` at all.
A failure stops the boot (`slog.Error`, then exit 1), unlike the `asks_anchor_artifact_id` count beside it:
this release's search reads `document_search` alone, so a process serving with the table unfilled would answer a search with documents missing.
The rolling deploy keeps that correct — the release before this one serves every request until the new process has filled the table and begins serving
— and the operator follow-up is that wait:
a pod of this release takes the fill's time (about 35 s on production's shape) to become ready on the first boot after the deploy, and the boot logs each batch and the total.

Migration `20261117100008_session_titles` creates `session_titles`, one row for each session that ever stamped a title: `session_id`, the primary key; `title`, the title its newest titled event stamped, which a check holds to a non-empty string; and `titled_at`, that event's `created_at`.
`delivery.ResolveSessionTitles` reads it by primary key, one `session_id = any($1)` read of `session_titles_pkey` for a page's whole list, where it read `events` on every page read: the `distinct on` read before #3517 cost 42 to 133 ms of a Delivery answer over three projects and 812,386 events, and #3517's ordered read a session of `events_session_actor_created_at_idx` still read `events` each time.
A session with no row is named by its id, as one with no titled event was.
The table is new and declares no foreign key, so the migration locks only it and commits in milliseconds; the release before it neither reads nor writes it, and its census answers `0`.

Migration `20261117100010_issues_unowned_p0` builds `issues_open_p0` on `issues (project_key) where priority = 0 and status <> 'done'`, the open issues whose own priority is 0 (161 rows in production on 2026-11-23, of 13,279 issues).
No index of `issues` held `priority` before it, so a read of the open P0 issues scanned every issue of every project.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`), because every issue write, claim, route and status change writes `issues`:
a concurrent build takes `SHARE UPDATE EXCLUSIVE`, which no read or write of an issue waits for.
A failed build leaves an INVALID index of that name on `issues`, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot.
Its census answers `0`: an ordinary index refuses and rewrites no row.

Migration `20261127112234_issues_done_p0` builds `issues_done_p0` on `issues (key) where priority = 0 and status = 'done'`, the done issues whose own priority is 0, `concurrently` and recovered from a failed build as `20261117100010` is.
Its census answers `0` (`select 0;`) for the same reason: an ordinary, non-unique index refuses and rewrites no row, where a count of the rows it will hold, hundreds of done issues with an own P0 in production, is a census the deploy would refuse to apply.
An issue with no priority of its own takes the priority of the nearest issue above it that has one, at any status and in any project, within `refs.IssueDepthCap` links (dispatch://INFRA-5793), so the open P0 issues are the issues not done whose resolved priority is 0, and a done P0 passes P0 to an open child.
`delivery.ListUnownedP0`, `delivery.CountUnownedP0` and `delivery.OpenP0Keys`, the live hub's set of open P0 keys, read them by one descent (`openP0Descent` in `internal/dispatch/delivery/unowned.go`): from every issue whose own priority is 0, the open ones through `issues_open_p0` and the done ones through `issues_done_p0`, each read repeating its index's predicate so the planner reads the whole of each and no other row of `issues` for them, then through `issues_parent_key` to the children whose own priority is null, their children whose own priority is null, and so on, at most `refs.IssueDepthCap` links, keeping what is not done and, for the unowned reads, has no claim and no route.
A read of one project starts from every project's P0 issues too, since an issue of the project can take P0 from an issue of another, and keeps that project's issues of what the descent reaches.
The live hub reads `OpenP0Keys` as it takes its event feed and in each recompute of a timeline or measures view, and between those reads applies the `resolved_priority` of each `issue.created`, `issue.updated` and `issue.closed` payload, the quiet ones included (`api/delivery_live_hub_intake.go`, `applyEventLocked`).

Migration `20261117100015_events_session_titles` creates `events_session_title`, the function and the constraint trigger `after insert on events`, `deferrable initially deferred`, that writes each titled event of a session actor into `20261117100008`'s table under `on conflict (session_id) do update … where excluded.titled_at > session_titles.titled_at`.
So the newest titled event keeps the title, and an event that carries no title takes none away.
Every event of one transaction has the transaction's start as its `created_at`, and of two titled events of one session in one transaction the one inserted first keeps the title, which is the order the read it replaces took.
Two transactions of one session that start in the same microsecond also give their events one `created_at`: the one that commits first keeps the title, where the read it replaces could name the other, and a later titled event of the session replaces either.
The row is written in the event's own transaction, at its commit: a reader sees the new title exactly when it sees the event, and the title row is locked after every lock the transaction's statements took.
It is a trigger rather than a write in `events.Broker.Append` because a process of an earlier release over this schema, and every test that seeds events with a bare insert, write events without that code.
A function and a trigger are the migration's only two statements, which exempts it from the census's table-size limit (`internal/pgmigrate/exempt.go`): neither reads a row of `events`.
`create trigger` takes `SHARE ROW EXCLUSIVE` on `events`, which waits for every transaction that has inserted an event and holds new inserts back while it waits, under the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) (`pgmigrate.LockTimeout`) a try.
Its census answers `0`: a trigger runs only on later inserts and rewrites no row already stored.

Migration `20261117100016_session_titles_backfill` creates `session_titles_backfill`, the one row that stands for the fill of `20261117100008`'s table for the events stored before `20261117100015`'s trigger: `session_id`, the keyset cursor, `''` before the first batch.
It writes no `session_titles` row and reads no other table, so it locks only the table it creates; its census answers `0`.
The fill is `store.FillSessionTitles`, which the boot runs after `store.FillDocumentSearch` and before the server listens (`cmd/dispatch/main.go`), not a migration, for `20261101182501`'s reason: one statement would read every session's events in one transaction while the trigger is live, and a write of a session the statement had already written would wait for the whole statement at its commit.
Production runs two replicas under `strategy: RollingUpdate`.
A new pod listens only after the migrations and the fill, so the old pods serve requests while the migrations and the fill run.
The old build reads titles from `events`, and `20261117100015`'s trigger stores the titles of the events the old pods write.
A failed fill exits the new pod, stops the rollout and leaves the old pods serving.
Each batch is one short transaction that takes the next `store.SessionTitlesFillBatch` (1,000) sessions above the cursor, writes each one's newest title under the trigger's own guard, so a row the trigger wrote meanwhile is never replaced by an older one, moves the cursor and commits.
The batch that takes no further session deletes the row, so a boot after the pass has finished reads one empty table and stops, and a database emptied of its rows owes no fill.
A failure stops the boot (`slog.Error`, then exit 1): this release reads titles from `session_titles` alone, so a process serving with the table unfilled would name every earlier session by its id.
The operator follow-up is the wait for the migrations and the fill on the first boot of this release:
`packages/envoy/scripts/session-titles-scale.sh` times the four migrations and the fill together on 1.5 million titled session events, more than 1.25 times production's newest event id on 2026-11-24, and they end inside the 60 s that leaves the compose deployer's 90 s room for the rest of the boot.

Migration `20261126203311_delivery_run_jobs_failed` builds `delivery_run_jobs_failed` on `delivery_run_jobs (repo, run_id) where conclusion = 'failure'`, the failed jobs alone.
The Delivery reads of a deploy run's jobs name the jobs they read (`delivery.ListRunJobsForRuns`, `name = any($3)`, a descent of the primary key for each run and name), where the read with no name read every job of each run, 660 ms a call at ten times the stated run rate.
The timeline lists each deploy run with its failed jobs and the job that failed first, which can be any job the run holds, so it reads each run's production jobs by name and its failed jobs through this index (`delivery.listRunJobsFailedForRuns`), whose read grows with the runs' failures and not with every job they ran.
The predicate is the read's own `conclusion = 'failure'`, written into its statement rather than bound, so the planner proves the index under a generic plan too.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`), because the intake and the reconcile write `delivery_run_jobs` on every job listing: a concurrent build takes `SHARE UPDATE EXCLUSIVE`, which no read or write of a job waits for.
A failed build leaves an INVALID index of that name, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot.
Its census answers `0`: an ordinary index refuses and rewrites no row.

Migration `20261117100023_delivery_run_jobs_named` builds `delivery_run_jobs_named` on `delivery_run_jobs (repo, name, run_id)` with `include (started_at, completed_at, conclusion, apply_step, apply_step_conclusion)`.
`delivery.ListRunJobsForRuns` reads deploy jobs by name through this index in an index-only scan, which skips heap pages that the visibility map marks all-visible.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`), so ordinary reads and writes of jobs can continue.
If a failed build leaves an INVALID index of that name on `delivery_run_jobs`, the runner drops it with `DROP INDEX CONCURRENTLY` before it builds the index again on the next attempt or boot.
Its census answers `0`: this non-unique index refuses and rewrites no row.

Migration `20261101182508_search_term_queue` creates `search_term_queue`, the items whose search text has changed since each project's word counts were last written.
The related-terms refresh counted every issue, document, comment, ask and message of every project every ten minutes, 1,882 s of database time in the 24 hours to 2026-10-30;
with this table it applies what changed and counts a project again only where no pass of this build has counted it.
Each row names the kind of item, the item
— a comment, an ask and a message by their own id, an issue by its key, a document by its artifact
— and the issue or the artifact whose project it takes, all copied from the row the trigger was handed, so a pass finds the project of an item that has since been deleted.
It carries the vector the item held before the change, which is what a pass subtracts, and the `pg_current_xact_id()` of the transaction that wrote it, which is what tells a change a pass's own snapshot sees from one committed after it.
The table declares no foreign key, to any table:
a `references` makes the census size the table it points at, and when this migration was written the census did not admit a `create table`, so it would have held that table to the size limit.
A key to an item would also refuse the very row a delete queues.
Today the census still sizes the table a `references` points at, and it holds that table to the limit unless the migration is exempt ("Pre-deploy census" below), which needs the census to admit every statement of the migration.
Both statements lock only the table this migration creates, which no other session can reach before the commit, so it takes milliseconds.
Its census answers `0`: the table is new and the migration reads no other.
No operator follow-up — the queue starts empty, and the first pass of this release counts every project in full, so nothing is owed for the writes made before it.

Migration `20261101182515_search_term_totals_snapshot` adds `snapshot pg_snapshot` and `snapshot_at timestamptz` to `search_term_totals`, both nullable and with no default.
Every pass of this release writes `items`, `refreshed_at`, `snapshot` and `snapshot_at` in the one statement that counts, `refreshed_at` and `snapshot_at` from that statement's `statement_timestamp()` and `snapshot` from the `pg_current_snapshot()` it takes there, and then drops exactly the queue rows that snapshot sees.
A later pass applies the queue on top of those counts only where the row is its own work, which is `snapshot is not null and refreshed_at is not distinct from snapshot_at`; otherwise it counts the project again.
The signal is that comparison and not a null snapshot, because the release before this one updates `items` and `refreshed_at` alone and leaves this release's snapshot in place, so during a roll a rule keyed on a null snapshot would apply the queue on top of counts that rebuild already held.
Adding a nullable column with no default writes `pg_attribute` and rewrites no row;
the `ACCESS EXCLUSIVE` it takes on `search_term_totals`, one row per project, is held for that catalog write alone.
Its census answers `0`: it reads no row, rewrites none and refuses none, and every row already there reads as the null snapshot of a project this release has not counted yet.
No operator follow-up.

Migration `20261101182522_search_term_queue_triggers` creates the five functions and the five triggers that fill `20261101182508`'s queue:
`asks` on `insert or delete or update of question, options, answer, search`, `comments` on `body, search`, `issues` on `key, title, search`, `messages` on `body, search` — the columns each item's search vector is built from (`0057`–`0061`) and the vector itself, since a write that sets `search` directly is a change to what the project holds and nothing else would see it
— and `document_search` on `insert or update of search`, which is where a document's change is taken from, because `20261101182447`'s table already holds exactly the vector the refresh counts and `20261101182454`'s trigger writes it inside the `artifact_versions` write.
The event broker advances `issues.last_seq` and `artifacts.last_seq` on every event and neither column is in a list here, so an event append queues nothing.
Each trigger is one insert that reads no row, which is what holds the writes to the 10% this change allows them.
Eleven statements, a `set` and then each a `create function` or a `create trigger`, which is what exempts the migration from the census's table-size limit (`internal/pgmigrate/exempt.go`):
the exemption is per migration and not per table, so one migration carries all five where five would have taken five lock windows and four more migrations.
`create trigger` takes `SHARE ROW EXCLUSIVE` on its table
— reads are not held, writes wait for the commit
— and the five are taken in one fixed order, `asks`, `comments`, `issues`, `messages`, then `document_search`, so two migrations written to this rule cannot each hold a lock the other waits for.
The four item tables are small (the census of 2026-10-30 gives `comments` 110 MiB and `messages` 20 MiB), and the functions, which lock no table, are created first, so the lock window is the five `create trigger` statements alone.
The migration still holds each table's lock while it waits for the next, and a live writer that writes two of these tables in the other order closes a cycle with it:
a comment write that goes on to write `asks`, as for `0066`, or a version write, whose insert takes `document_search` through `20261101182454`'s trigger and whose task-progress update then takes `issues`.
So it sets its own `lock_timeout` of 500 ms, shorter than `deadlock_timeout` (1 s by default), as `0066` does:
it gives up first (`55P03`, nothing applied), the writer finishes, and the runner applies it again, `pgmigrate.LockTimeoutAttempts` times, three, with doubling pauses (two seconds then four seconds), then at the next boot.
The cost is `0066`'s too: a holder that outlasts half a second on every attempt fails that boot, and so does an autovacuum of `asks`, `comments`, `issues`, `messages` or `document_search` that Postgres does not cancel for the runner's first lock, as for `0066`;
the release before keeps serving, and a retry is safe because the failed attempt's transaction rolled back.
Its census answers `0`: a trigger runs only on later writes and rewrites no row already stored.
The operator follow-up is the queue itself:
each row carries a copy of an item's old vector, a 660 KB document's included, so if the refresh loop stops, `select count(*) from search_term_queue` grows, and the recovery is a full build, which the refresh already runs for a project whose snapshot is null.

Migration `20261101183525_graph_edges_ask_parts_and_block_pointers` re-states `graph_edges` once with the arms of both migrations of this release that wrote it.
`20261101143211` added an ask's parts and `20261101144855` filtered the `block_refs` arm by `block_ref_listed`, each from `0142`'s arms, and timestamps sort them, so the later one replaced the view the earlier one wrote.
This states every arm of both, and is the arm list a later migration re-states from.
It creates nothing and reads no stored row; it refuses and rewrites no row, and its census answers `0`.
It takes the view `ACCESS EXCLUSIVE` for its short transaction, as the two before it do.

Migration `20261103205037_refs_grammar_owed` creates `refs_grammar_owed (kind, id, enqueued_at)`, the queue of text owed an index with the whole reference grammar
— the bare issue keys, the `#id`s naming a document's question blocks and the short ids a text writes — which a build that predates them indexes without.
`kind` is `comment`, `ask`, `message`, `artifact` (a document at its latest version) or `scope`, whose id is a document whose question blocks moved and which owes a re-index of every source whose text belongs to it (`refs.ScopeSources`), and `refs_grammar_owed_enqueued` is the index the drain reads oldest first.
It is a queue of its own rather than a row in `0121`'s `block_grammar_owed` because a server of the previous release drains that table:
during a rolling update it would consume the rows seeded there, index that text with the grammar it knows and delete them, and this release would never re-index them.
It also creates the three trigger functions no trigger calls until the four migrations after it (`refs_grammar_owe`, whose kind is its trigger's argument, `refs_grammar_owe_version` and `refs_grammar_owe_ask_scope`).
It creates a table, an index and three functions and touches no row, and the release before it neither reads nor writes any of them; its census answers `0`.

Migrations `20261103205038_comments_refs_grammar_trigger`, `20261103205039_asks_refs_grammar_trigger`, `20261103205040_messages_refs_grammar_trigger` and `20261103205041_artifact_versions_refs_grammar_trigger` attach those functions, each in its own migration so each transaction holds one table's `SHARE ROW EXCLUSIVE` alone (`0122`-`0125`'s precedent), so a write of that table waits behind it while a read does not.
They enqueue whatever the text says: no cheap SQL predicate finds a bare issue key, a `#id` or a short id, where `0123`-`0125` could test `like '%#b-%'`, and `0122`'s document trigger is the precedent for a trigger that enqueues every write.
What they test is whether the write changed what the index reads
— the text, and the columns that say which document a `#id` in it resolves against (`refs.ScopeOf`)
— since a write that leaves every one of them as it found it cites exactly what it cited.
A comment is owed on insert and on an update that changes `body`, `reply_to`, `artifact_id`, `ask_id`, `issue_key` or the `artifact_id` of its `anchor`, and an ask on insert and on an update that changes `question`, `block_artifact_id`, `artifact_id`, `issue_key` or the `artifact_id` of its `anchor`;
an issue message is owed on insert and on an update of `body`, and a direct message, which no mention is indexed from, is owed nothing.
Each of the two tables carries two triggers for this, one for the insert and one for the update, because a `WHEN` clause of an insert trigger may not name `OLD`.
The rest of an anchor is left out on purpose:
a settlement rewrites `anchor.quote` and `anchor.orphaned` as a quote moves (`docs/marks.go`) and writes `anchor.block_id` (`docs/anchor_blocks.go`) without re-indexing anything, so a trigger on the whole column would leave a row owed, and the drain re-reading an unchanged text, on every settlement that moves a quote.
An ask's `block_id` is left out for the same reason it is named by the scope triggers below:
it keys the question map of the document the block is on (`refs.QuestionMap`) rather than the ask's own scope, so a change to it owes that document's whole scope, which re-indexes the ask with every other source of it.
A markdown version owes its document and that document's scope, since the version declares the question blocks every `#id` in its scope resolves against, and an image's or file's version owes neither.
An ask that gains or changes `block_id` or `block_artifact_id` is the settlement of a question block, so it owes that document's scope, and the document it left as well where its block moved.
A write this release makes settles its own row in the write's transaction (`refs.replaceRefs`), so only a write of an earlier build is left owed.
Each touches no row; each census answers `0`.

Migration `20261103205042_refs_grammar_seed` owes that index to every text already stored:
each comment, each ask, each issue message and each document with a markdown version, and each such document's scope.
Those triggers are live by then, so a write that lands while it runs is owed by its trigger, and a row a trigger has already written keeps its `enqueued_at`.
It takes `ACCESS SHARE` on `comments`, `asks`, `messages`, `artifacts` and `artifact_versions` and writes only `refs_grammar_owed`.
A write of a text already stored still waits until it commits, since that write's trigger meets the `(kind, id)` key the seed has inserted and not yet committed, and a writer touching two stored sources in the reverse of the seed's order can deadlock with it (`40P01`), which the migration runner does not retry.
Its census answers `0`: the one table it writes is `20261103205037`'s, which holds no row at deploy, and the rows it inserts are new work owed, not a rewrite.
The server drains them itself, a fourth batch of `docs.Service.RunBlockIndexReconciliation`, so the links and the edges of text stored before this release appear with no edit and no command run.

Migration `20261117025900_refs_forms_owed` creates `refs_forms_owed (kind, id, enqueued_at)`, the queue of text owed an index with the reference forms this release adds
— an issue's tab addresses (`dispatch://CORE-45/plan`, `/verification`, `/activity`, `/children`, `/artifacts`, `/collaborators`, `/conversation`, `/log`, and the same as dashboard URLs) and a document's dashboard URLs (`https://<origin>/issues/CORE-50/artifact/notes-md`, with `?v=` and `#b-`) — which a build that predates them reads none of, so its re-index of a text deletes the refs rows they wrote.
`kind` is `comment`, `ask`, `message` or `artifact` (a document at its latest version), with no `scope`, since these forms change no `#id`, and `refs_forms_owed_enqueued` is the index the drain reads oldest first.
A row stays owed until a build that reads these forms has indexed that text itself.
It is a queue of its own rather than a row of `refs_grammar_owed`, for three reasons:
a server of the previous release drains that table and settles a row by `(kind, id)` alone, so it would consume these rows with the grammar it knows;
this release drains that table inside the block-index pass, under `block-index`, a lease whose period one process serves for all, so a period an older process served would drain nothing of this step;
and that drain settles a document's row by owing it a block index, which any build's block-index pass may then write with the grammar it knows.
It also creates the two trigger functions the four migrations after it attach (`refs_forms_owe`, whose kind is its trigger's argument, and `refs_forms_owe_version`).
It creates a table, an index and two functions and touches no row, and the release before it neither reads nor writes any of them; its census answers `0`.

Migrations `20261117025901_comments_refs_forms_trigger`, `20261117025902_asks_refs_forms_trigger`, `20261117025903_messages_refs_forms_trigger` and `20261117025904_artifact_versions_refs_forms_trigger` attach those functions on the writes `20261103205038`-`20261103205041` owe `refs_grammar_owed` for, with the same predicates, each in its own migration so each transaction holds one table's `SHARE ROW EXCLUSIVE` alone:
a build that predates these forms re-reads the whole text on each such write, which deletes their rows.
The asks trigger also owes every write of an ask's `options` and of its `answer`, which `20261103205039` does not watch:
they are the ask's other parts, which such a build re-indexes on that write, its answer's one row write (`update asks set state = 'answered', answer = …`) included.
The asks' scope triggers have no counterpart here.
A write this release makes settles its own row in the write's transaction once it has indexed the source's whole text (`refs.Replacement.SettlingForms` and `refs.ItemIndexing.SettlingForms`, each riding in a statement of the write's batch), so only a write of an earlier build is left owed.
Each touches no row; each census answers `0`.

Migration `20261117025905_refs_forms_seed` owes that index to every text already stored: each comment, each ask, each issue message and each document with a markdown version.
Those triggers are live by then, so a write that lands while it runs is owed by its trigger, and a row a trigger has already written keeps its `enqueued_at`.
It takes `ACCESS SHARE` on `comments`, `asks`, `messages`, `artifacts` and `artifact_versions` and writes only `refs_forms_owed`.
A write of a text already stored still waits until the seed commits, since its trigger's insert meets the `(kind, id)` key the seed has inserted and not yet committed, and a writer touching two stored sources in the reverse of the seed's order (comments, asks, messages, documents) can deadlock with it (`40P01`), which the migration runner does not retry.
Its census answers `0`: the one table it writes is `20261117025900`'s, which holds no row at deploy, and the rows it inserts are new work owed, not a rewrite.

Migration `20261117025906_refs_forms_delete_trigger` owes `refs_forms_owed` every source whose edges a delete from `refs` removes, through one statement trigger over the deleted rows (`refs_forms_owe_deleted`), which owes each source of the statement once and keeps a row already owed as it stands.
An older build re-indexes text without writing its source row
— its drain of a `refs_grammar_owed` `scope` row, and its block-index pass of a document left owed one —
and no source trigger sees that, while its delete drops the edges of these forms all the same.
Only the four source kinds are owed, and only a `from_id` in the canonical lowercase spelling a source's `id::text` writes; a synthetic source's id owes nothing and is passed over rather than refused.
It holds `refs`' lock alone for its short transaction and touches no row; its census answers `0`.

Migrations `20261117025907_block_refs_refs_forms_delete_trigger`, `20261117025908_comment_block_refs_refs_forms_delete_trigger`, `20261117025909_message_block_refs_refs_forms_delete_trigger` and `20261117025910_ask_block_refs_refs_forms_delete_trigger` owe the same on a delete from each block table, through a statement trigger of the same shape on each:
`block_refs` owes its document, `comment_block_refs` its comment, `message_block_refs` its issue message and `ask_block_refs` its ask.
Such a build's re-index drops the edges a block holds with a delete of its own, which deletes no `refs` row where the text names the target elsewhere too
— a bare `CORE-1` in one block and `dispatch://CORE-1/plan` in another keep the refs edge, which the bare key still finds, while the second block loses its own —
and its re-index of an ask's parts on a resolution writes no column the asks trigger watches.
A delete that cascades from the owner's own delete owes nothing: the owner is gone, and owes no text.
Each holds its table's lock alone for its short transaction and touches no row; each census answers `0`.

This release settles a source's row only in a transaction that indexed the source's whole text, its blocks too, after every delete that index made:
`refs.replaceRefs` after the block index the same write made before it, an ask's parts index after its question (`refs.PlanAskParts` queued with `ItemIndexing.SettlingForms`, and the question reconciled after the parts on a write that holds the parts alone, as an answer, a resolution and the block index of an owed ask do), a gone source's re-index and `refs.ForgetDocument` after their delete, and `rebuild-refs`' orphan sweep, which deletes the edges of every gone source and then what the queue holds for every gone source, in one transaction.
A write that leaves the source's blocks for later settles nothing of this queue: `rebuild-refs`' re-index of each source, and a document version with no rendering, leave the source owed until this release's own block index of it, which a process of the previous release may otherwise take and write without these forms.
So only a delete by a build that does not settle the queue, or a write of this release that left the blocks to its block index, leaves a source owed.
The server drains the queue itself, in a duty of its own (`docs.Service.RunRefsFormsReconciliation`, lease `refs-forms`, `packages/envoy/AGENTS.md`), so the edges of these forms in text stored before this release, or rewritten by the release before it, appear with no edit and no command run.

Migration `20261102110000_artifact_document_roles` gives `artifacts` a nullable `role`, `verification` for the document an issue holds as `verification.md` and `plan` for its `plan.md`, null for every other document.
The upload route sets it from the slug when it creates the row and never changes it, as `is_primary` never changes, and the Verification and Plan tabs find their document by it rather than by reading names back.
Two checks hold it to those two values and to a markdown document of an issue, and the partial unique index `artifacts_issue_role` holds an issue to one document per role.
The backfill gives the role to the issue documents already stored under those slugs, so the Plan tab works on a plan written before this deploy;
`artifacts_ref_key_key` (`0009`) makes `<issue key>/<slug>` unique, so no issue holds two of either.
The column is nullable with no default, so the previous release keeps writing documents with no role, and the add and the backfill take `artifacts` `ACCESS EXCLUSIVE` in the migration's transaction.
It refuses and rewrites no row; its census answers `0`.

Migration `20261102110100_asks_approval_documents` lets one approval request name more than one document:
a spec and its issue's Verification document are approved in one Inbox card, and the human's answer records a review on each.
`asks.approval` grows a `documents` array, one entry per document with its `artifact_id`, `name`, `version` and `requested_version`, whose first entry is the document the request was opened on;
`approval.artifact_id`, `name`, `version` and `requested_version` go on holding that first document's four values, so the previous release reads such a request as the one-document request it has always read.
The backfill writes the array every stored approval already implies, and the trigger `asks_normalize_approval_documents` writes it for a row the previous release inserts or rewrites during a rolling deploy;
the rebuilt `asks_approval_kind_check` then requires the array, each entry held to the bounds the top-level four have always been held to.
`asks_open_approvals` (`0014`) still indexes the first document alone, and the new `asks_open_approval_documents` indexes every document of an open request, so a read by any of them seeks.
Every statement locks `asks` alone, the index build taking `SHARE`, so an ask write waits for it;
it refuses no stored row and rewrites only the approval blobs it fills in, and its census answers `0`.

Migration `20261102110200_artifact_review_kinds` gives `artifact_reviews` a not-null `kind` defaulted `person`, the other value being `plan_review`:
the approval a plan review records of a plan version (`POST /api/v1/artifacts/{id}/plan-reviews`), which no human is ever asked to give.
A plan review's state is `approved`, so `0120`'s trigger gives its row a sequence as it gives every other review one, and the approval goes stale at a later version exactly as a spec's does.
The constant default rewrites no row, so the statement holds `artifact_reviews` `ACCESS EXCLUSIVE` for the catalog change alone; its census answers `0`.

Migration `20261102122200_check_results` creates `check_results`, one row per result recorded against a `check` block of an issue's Verification document (`dispatch result`).
A row names the issue the result was recorded on, the check's own issue, document, block id, that block's `changed_version` and `text_sha256` when the result was recorded, the `role` (the role its session held on the recording issue, and `""` for none, as `POST /api/v1/issues/{key}/results` (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)) stores it since migration `20261128161114_check_results_no_role`; a row recorded before that keeps the role its request named), the `surface`, `run`, `observed`, `commit_sha`, `negative_control`, the `failed`, `skipped` and `excluded` counts, the `verdict`, the `screenshots`, the session and actor, and the `event_seq` of the `result.recorded` event on the check's issue.
The stored digest and changed version are what say the check's words moved after a result was recorded: a read compares them with the block's digest and changed version now, and the words moved where both differ.
Nothing updates a row — another run is another row — and a table check refuses a `pass` that counts a failed, skipped or excluded case.
`check_results_check` serves the Verification tab's read of one check's results newest first, and `check_results_issue` an issue's own reads.
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261116094741_spec_check_results` creates `spec_check_results`, one row per result of a check of the spec files at the commit a CI run tested, which a CI job wrote with its results token (`POST /api/v1/projects/{key}/results`) or Dispatch's own read of a CI-results run wrote (`20261201131239`, below).
A row names the project, the repository, the check, the commit, the check's procedure digest, the job and the leg read from the run's check run, the check run, the workflow run and its attempt, the verdict (`pass`, `fail` or `could_not_run`), the in-toto statement the read answers, the session of the token (`dispatch:ci-results-read` on a result Dispatch's own read of the run wrote, `20261201131239` below) and `recorded_at`, and `seq`, Dispatch's record order, which the read orders by.
Nothing updates or deletes a row: another run, attempt or leg is another row, and the table has no foreign key, so no delete of another table removes one.
`spec_check_results_commit` on `(project_key, commit_sha, check_id)` serves the read of one project's results at one commit.
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261201131239_spec_check_run_reads` creates `spec_check_run_reads`, one row for each attempt of a CI-results run Dispatch read with its own GitHub App to record the results of the checks of the spec files its jobs' reports hold.
A row names the run's repository (`owner/name` in lower case), the run and its attempt, which are its primary key, the project whose default repository the run is of, the path of the run's workflow file and its event as GitHub names them, the commit the run ran at, the outcome (`recorded`, the read wrote the run's results, or `refused`, the run failed a condition of the read and it wrote none), a refusal's code and words (null on a recorded read, and a table check holds the pair to the outcome), how many results the read wrote (0 on a refusal) and `read_at`.
The one writer (`specresults.RecordRead` and `specresults.RefuseRead`) inserts the row first in the transaction that writes the read's results, with `on conflict (repository, run_id, attempt) do nothing`: a second read of the same run and attempt finds the row and writes nothing, and of two readers at once the second's insert waits on the first's uncommitted row and writes nothing once the first commits.
A result such a read writes names the read as its recorder (`specresults.ReadSession`, the principal of the run's workflow, and the run and attempt read, `model.SpecCheckRecorder.Read`), a member a release before it does not know and a reader of the session and the principal alone reads past.
Only the boot's repository-rename pass writes a row after its insert: it moves a row to its repository's new name, and deletes one whose key the new name already holds (below), so a run listed under the new name finds its read; the table has no foreign key.
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.
Rolling back past it is an image rollback alone.
By hand, `20261201131239_spec_check_run_reads.down.sql` refuses while the table holds a row, saying why, and changes nothing: the results those reads wrote stay in `spec_check_results`, and without the reads' record a release that carries the migration would read each run GitHub still holds the report of again and write its results a second time.
On an empty table it drops the table and deletes the version row, in one transaction, so the next boot of a release that carries the migration applies it again.

Migration `20261203134531_spec_check_run_reads_commit` builds `spec_check_run_reads_project_commit` on `spec_check_run_reads (project_key, head_sha)`, the index through which `GET /api/v1/projects/{key}/results` reads its `run_reads`, every read recorded of a run of one project at one commit (`specresults.ReadsAt`); the table's primary key on `(repository, run_id, attempt)` serves no read by project and commit, so without it each read of the route scans the table.
The build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`), because each read of a CI-results run writes the table: a concurrent build takes `SHARE UPDATE EXCLUSIVE` and no `ACCESS EXCLUSIVE` lock, so no read or write of the table waits for it.
A failed build leaves an INVALID index of that name on `spec_check_run_reads`, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot.
Its census answers `0`: an ordinary index refuses and rewrites no row.
By hand, `20261203134531_spec_check_run_reads_commit.down.sql` drops the index concurrently and keeps the version row, so no boot builds it again; its `.up.sql` statement run by hand does.

Migration `20261117093000_check_results_commit_repo` adds the nullable column `check_results.commit_repo`: the repository the record route took a result's commit to be of, written only where that is a repository the check's issue links a pull request in rather than the one the issue resolves to, and null for every other row, the rows before it included.
Such a repository is one with an open or merged linked pull request that GitHub said holds the commit, and no other: where a linked read did not answer and no repository is shown to hold the commit, no result is stored at all (`502 GITHUB_UNREADABLE`).
The results read compares an `after_merge` or `default_branch` result with that repository's branches where the column names one, and reads a `before_merge` result's pull requests through it.
A nullable column with no default rewrites no row; the ALTER holds ACCESS EXCLUSIVE on `check_results` for the catalog write alone, the previous release neither reads nor writes the column, and its census answers `0`.

Migration `20261128161114_check_results_no_role` widens the role check of `check_results` to take the empty string beside every role of a-z and - it took: the role of a result stored with no role, which is a session's that holds no role of its recording issue, a session's whose credential does not prove it on a project that records proven sessions, and a person's (dispatch://INFRA-3994).
It drops `check_results_role_check` without `cascade` and adds it back `not valid`, so it reads no stored row: none can fail a check wider than the one it was written under.
Both are the census's catalog-only `alter table` forms, so the migration is exempt from the table size limit at any size, it holds `check_results` `ACCESS EXCLUSIVE` for the catalog write alone, and its census answers `0`.
The release before it writes only roles of a-z and -, which the wider check takes, so the two run against it at once.
Rolling back past it is an image rollback alone; once a row holds the empty role, the narrower check cannot be put back without refusing that row.

Migration `20261125125702_after_merge_states` stores merge metadata, commit ancestry answers and deploys for result comparison.
`pull_request_heads.merge_commit_sha` defaults to `''`, and `merged_at` is nullable.
They hold the merge commit and GitHub's merge time.
A merged row takes both from its `pull_request` envelope or GitHub's answer.
A write without merge fields keeps their stored values (`delivery.UpsertPullRequestHead`).
An open row stores neither, because GitHub's open-pull-request `merge_commit_sha` is a test merge.
Stored merges sort by `merged_at`, newest first, then number (`delivery.Attributor.MergeOfIssue`, `MergeIn`, `delivery.LandingOf`).
The results reader fills missing times before choosing a merge.
If a needed time remains unknown, the merged set stays unordered.
`event_at` records an attribution update, not a merge time.
`delivery.AttributionRuleVersion` is 12, so reconciliation offers each stored merged row once more.
Rule 8 breaks a tie between candidates by issue key in byte order.
Rule 10 stops the attribution at the first source that names an issue, so a merged row a later source credited before rule 10 is judged once more.
Rule 12 makes a cited GitHub issue whose linking issue resolves to another repository, or to none, no candidate, so a merged row that rule 10 credited to nobody for such a citation is judged once more, from its branch and its trailers.
Each pass offers at most `delivery.RejudgedHeadsPerPass` rows, whose refresh reads both columns from GitHub.
`pull_request_heads_merged_head_ref` indexes `(lower(repo), head_ref)` for merged rows.
It finds merged pull requests whose head was an integration branch, so the reader can follow its recorded landing.
`commit_holds` records whether a commit holds a merge, keyed by lowercased `(repo, commit_sha, merge_sha)` (`delivery.Branches.CommitHolds`).
Commits cannot change, so both yes and no persist.
A failed read is never stored.
`deploys` records each program's build and deploy time.
Each row names `commit_sha`, lowercased `repo`, `deployed_at`, and its writer in `recorded_by`.
`program` is 1 to 64 characters of `a-z0-9-`.
`source` is `delivery_run` or `route`.
`deploys_run` allows one delivery row per run, unique on `(source, run_id)`.
A route row is a deploy posted to Dispatch.
A program's current row has the latest `deployed_at`, then the highest `id` (`deploys_newest`).
`delivery_runs.run_attempt` is nullable and stores GitHub's actual attempt.
Existing rows remain unknown until a later GitHub event or listing supplies it.
Regular reconciliation repeats its last hour (`reconcileOverlap`).
The existing backfill progress keys do not restart for this column.
An older row outside those reads can remain unknown indefinitely.
A GitHub answer that omits the attempt also leaves it unknown.
Dispatch never substitutes attempt 1.
`deploys.run_completed_at` remembers the delivery completion already processed.
A same-build delivery rerun advances this marker without moving `deployed_at`, so replay cannot replace a later build.
`check_results.check_subject` and `check_program` default to `''` and retain the check attributes read during recording.
They determine which open issues receive deploy events, not the check verdict.
`check_results_live` indexes rows naming a subject.
This build refuses writes introducing either attribute to a document without it.
It backfills nothing.
The rename pass writes `commit_holds.repo` and `deploys.repo` (below).
New columns have constant defaults or none, so they rewrite no rows.
Each ALTER takes ACCESS EXCLUSIVE and each index on an existing table SHARE while it reads the table, and the migration transaction holds both until it commits.
The previous release names insert columns and ignores these fields, so both builds can run together.
Its census answers `0`.
An image rollback leaves these tables and columns intact.
`20261125125702_after_merge_states.down.sql` removes them by hand, with no process of this release serving.
It loses stored holds, deploys, merge commits, merge times and marks.
It deletes the migration's version row, so the next boot of this release applies it again.

Migration `20261128154633_delivery_pull_requests_trailer_keys` adds `delivery_pull_requests.attribution_body_trailer_keys` and `attribution_commit_trailer_keys`, nullable `text[]`: the keys a pull request's `Dispatch:` trailer lines name in its body and in its commit messages, which the attribution ranks above every key the same text only mentions (`dispatchTrailer` in `delivery/attribution.go`).
They are read from GitHub with the other four attribution inputs, so `AttributePullRequests` judges a stored row by the same rule as its head row.
A row stored before the migration holds null in both, and so does a row whose inputs the previous release stores while both builds run, or after an image rollback, since its writes name neither column.
The attribution reads null as no trailer, so such a row would be judged by its mentions alone while its head row is judged by its trailer: two rows of one pull request disagreeing for good.
So the backfill reads it from GitHub once more (`ListUnreadAttributionPullRequests`, `StoreAttributionInputs`): it takes a complete row whose title keys or body trailer keys are null, where it took one whose title keys are null alone, newest merge first and within its call budget, about 58 rows a pass (`attributionBackfillCalls`).
Every write of this build stores all six inputs or none, so the body trailer keys stand for both.
The same migration adds `attribution_inputs_stale`, `boolean not null default false`, which an `edited` envelope of a merged pull request sets (`delivery.ForgetAttributionInputs`): the backfill reads such a row again too, and its stored inputs stay until that read replaces them.
Only a read that began after the edit's forget ends the mark: the forget moves the row's `updated_at`, and the backfill stores only while the row holds the `updated_at` it listed (`delivery.StoreAttributionInputs`), so a read already in flight when the edit arrived stores nothing and the next pass reads the edited text.
A backfill read that GitHub answers gone (404, or no installation) marks only a row whose inputs were never read unfetchable (`MarkPullRequestUnfetchable`); a row with stored inputs stores them back under the same `updated_at` guard, an empty array in place of a null trailer column, which ends the stale mark (`delivery.StoreAttributionInputs`), so the timeline's metrics keep reading a complete row and the backfill does not ask again.
The migration replaces `delivery_pull_requests_attribution_unread` (`0085`) to follow that condition.
The release before this one keeps working across the drop: its backfill's condition is `attribution_title_keys is null and not partial and unfetchable_at is null`, which implies the new predicate, so the new index serves it with the test on the title keys left to the recheck, and an index decides a plan and never an answer.
The two nullable columns with no default are a catalog write alone and rewrite no row.
The ALTER takes `ACCESS EXCLUSIVE` on `delivery_pull_requests`, and the runner's one transaction holds it until the commit, so every read and write of the table waits through the `drop index` and the build of the new index over the delivery population's merged pull requests; the new index's predicate names the new columns, so it cannot be built before the ALTER.
Its census answers `0`.
The previous release names its insert columns and ignores these, so both builds can run together, and an image rollback leaves them in place.

Migration `20261128191029_pull_request_heads_merged_unread_any_issue` rebuilds `pull_request_heads_merged_unread` partial on `state = 'merged' and checked_at is null`, where `20261111060005` made it partial on `issue_key is null` as well.
The reconcile's merged arm now takes a merged row no read has reached since its last write whatever its issue (`delivery.ListStalePullRequestHeads`), since an incomplete write keeps the row's issue and leaves the row unread (`delivery.UpsertPullRequestHead`): a merge whose envelope carried a cut body or named no head repository kept an earlier read's issue, and the time of that read, so the arm never offered it again.
The release before this one keeps working across the drop: its unread term is `state = 'merged' and issue_key is null and checked_at is null`, which implies the new predicate, so the new index serves it with the test on `issue_key` left to the recheck, and an index decides a plan and never an answer.
`drop index` takes `pull_request_heads` in `ACCESS EXCLUSIVE` first and the runner's one transaction holds it until the commit, so every read and write of the table waits through the build of the new index, over a table that holds a row per pull request Dispatch has seen an event for.
The new index is not built first under a name of its own: that order holds `SHARE` and then asks for `ACCESS EXCLUSIVE`, and a head write that records an attribution move holds `ROW SHARE` from its `for no key update` read while its insert waits behind the `SHARE`, which is a deadlock Postgres breaks by aborting one side, and the runner does not retry a migration aborted that way.
Its census answers `0`.

`pull_request_link_reads` holds one pending attribution per pull request, keyed by lowercase canonical `repo` and `number`.
An issue link change or an incomplete head repair writes a generation from `pull_request_link_read_generations`.
The window settles a read only when the selected generation still matches.
The rename pass moves the entry to the new name and folds it into any entry already present.
An index on `(repo, due_at)` serves the window's selection of due reads.
A new table and sequence: nothing existing is read, locked or rewritten, and the release before this one neither reads nor writes them, so both builds can run together; a link a process of that release writes owes the window no read, and the delivery reconcile's pass reads that pull request's head row.
Its census answers `0`.

Migration `20261202010920_pull_request_window_facts_closed_head` adds the nullable `closed_head` column.
The window records the head of a pull request it reads as closed or merged under the same write fence as its other facts.
The stack does not include that pull request while the observation applies.
The migration adds no default or check and rewrites no rows.
The runner bounds acquisition of the table lock.
The migration holds it through commit.
Older builds ignore the column.
A newer build waits for an open read or a newer open event to clear an observation that an older build leaves in place.
Its census answers `0`.

Migration `20261129203708_pull_request_heads_open_unread` sets `checked_at` to null on every open row of `pull_request_heads`, once.
From this release the reconcile's head pass reads an open row only while no read has decided it (`delivery.ListStalePullRequestHeads`), where it read every open row again once its read was 4.5 minutes old.
That re-read was the one repair of an open row stored wrong and stamped: a closed pull request an earlier release stored as open from an event's action, and a row an older attribution rule judged.
Unread, each open row is read once by the first passes of this release, at most `delivery.PullRequestHeadBatch` (200) a pass, and then not again until a write leaves it unread.
The release before this one reads an unread open row as it reads one read long ago, so both builds can run together.
The update takes `ROW EXCLUSIVE` on `pull_request_heads` and a lock on each open row until the runner's one transaction commits, so a head write of an open pull request waits for that commit.
Its census answers `0`.

Migration `20261130021129_pull_request_heads_ci_read` adds `pull_request_heads.ci_read_sha`, the head commit the CI reconcile last took up for the row (CI reconcile, above), and `pull_request_heads_ci_unread`, a partial index on `(event_at, repo, number)` where `state = 'open' and ci_read_sha is distinct from head_sha`, which holds exactly the rows `cireconcile.unreadHeadsQuery` reads.
No writer of the row's head touches the column, so a write that moves `head_sha` leaves the head unread for CI.
The column is null on every row the migration finds, so the first passes of this release take up every open head once, at most `cireconcile.UnreadPerPass` (500) a pass, and stamp a head the webhooks recorded with no GitHub call.
An added nullable column with no default writes no row; the index is built in the runner's one transaction under `SHARE` on `pull_request_heads`, over the open rows alone.
The release before this one neither reads nor writes the column and rolls beside this one.
Its census answers `0`.

Migration `20261116163813_issue_role_holders` creates `issue_role_holders`, the session that holds each Legion role of an issue, which the Legion daemon publishes (`PUT /api/v1/issues/{key}/role-holders` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
The key is `(issue_key, role)`, and a unique index on `(issue_key, session)` keeps a session to one role of an issue.
The `role` check names the six Legion roles, and a row goes with its issue.
The results route reads the table in the write transaction of a result (`POST /api/v1/issues/{key}/results` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), so that the stored role of a result is the role that its session holds on the recording issue, and no role where it holds none; the release that added the table stored the role the request named.
A new table: the foreign key holds `issues` in `SHARE ROW EXCLUSIVE` for the migration's transaction, so an issue write waits behind it while a read does not; otherwise nothing existing is read or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261125002856_issue_role_holders_daemon_proven` adds `issue_role_holders.daemon_proven`, `boolean not null default false`: whether the credential that wrote a pair held `legion-status` and proved a daemon's session, which only a daemon's own broker token does.
That session is `legion-daemon:<project>` of the issue's project, or `legion-daemon:<P>` of another project's daemon whose token names `P`.
`PUT /api/v1/issues/{key}/role-holders` writes it on each pair that a publication stores, a pair that it keeps unchanged included, with `DISPATCH_LEGION_STATUS_SCOPE` on or off (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
A row stored before the migration reads unmarked (`false`), and the next publication of its issue from the daemon's own token marks it.
With `DISPATCH_LEGION_STATUS_SCOPE` on, R26 lets the write of a Legion issue's status by the architect that owns the issue through only where a marked pair names that architect.
The constant default rewrites no row, so the ALTER holds `issue_role_holders` `ACCESS EXCLUSIVE` for the catalog write alone.
The previous release neither reads nor writes the column: a pair that its publication inserts takes the default, unmarked.
The migration's census answers `0`.

Migration `20261120131444_parent_status_fix` creates `parent_status_fix`, the record that the one-time parent status fix ran on this database (Running more than one process, above).
It holds one row at most: `id` is always true, which its primary key and its check hold it to.
`ran_at` is when the fix wrote the row, by the database's clock.
`unlinked` counts the issues that the fix unlinked from a `done` parent, and `moved` counts the issues that it moved to `in_progress`.
With `DISPATCH_PARENT_STATUS_RULE` on, the process that runs the fix writes the row after the fix's last change commits, and every process serves only once the row is there (`api.RunParentStatusFixAtBoot`).
A boot that finds the row runs no fix, also after the setting was off for a time.
A new table: nothing existing is read, locked or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261120204136_spec_writer_guard` adds `projects.proven_sessions`, `boolean not null default false`, the project's proven-sessions setting (`PUT` and `DELETE` for `/api/v1/projects/{key}/proven-sessions` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), and creates `project_role_holder_marks`, one row for each project whose role holders Dispatch has taken a publication of (`PUT /api/v1/issues/{key}/role-holders`).
The check of who writes the spec and the Verification document of an issue that Legion runs reads both (`403 DOCUMENT_WRITER_NOT_ARCHITECT`, Document errors below): it holds only the issues of a marked project, and the setting decides whether an architect's session must be proven.
The role-holder route writes the project's row of `project_role_holder_marks` in the publication's transaction, and nothing deletes it; the migration marks each project that already has a row in `issue_role_holders`, as its next publication would.
The mark is a table of its own and not a column of `projects`: a write of a `projects` row from the role-holder route would take that row's lock under the issue's owner lock, while an issue create takes the project's owner lock and then waits for that row to number the issue, the order that deadlocked (`internal/dispatch/api/project_gated_steps.go`).
The setting is off by default, so every project keeps the behaviour it has until a `PUT` turns it on, and a project the previous release inserts, naming its own columns alone, reads as off.
A column with a constant default writes the catalog alone and rewrites no row; the `ALTER` holds `projects` `ACCESS EXCLUSIVE`, and the foreign key its `SHARE ROW EXCLUSIVE`, until the migration commits, the fill included.
The previous release neither reads nor writes either, and the census answers `0`.

Migration `20261121043859_request_key_steps` creates `request_key_steps`, one row for each committed step of a keyed status change (`POST /api/v1/issues/{key}/status-change`), in the order the steps committed.
A row holds the step's entry as the route answers it, its issue included, so a repeat of the call answers each issue as its step's write answered it, rather than as it stands then.
A row of a step of an option also holds, in `moved`, what that step changed, which the comment on the issue the call names lists; `moved` is null for the step of the issue the call names.
The head of the call's recovery point stays in `request_keys.recovery`, and a row goes with its key through the foreign key's cascade.
Each step adds one row, where the step would otherwise rewrite a growing value in the key's row.
A new table: the foreign key holds `request_keys` in `SHARE ROW EXCLUSIVE` for the migration's transaction, so a keyed request's claim waits behind it while a read does not; otherwise nothing existing is read or rewritten, the previous release neither reads nor writes it, and its census answers `0`.

Migration `20261124122030_issue_role_holders_any_role` widens the `role` check of `issue_role_holders` from the six Legion roles to the role grammar, `^[a-z][a-z0-9-]{0,31}$` other than `controller`, the names `legionclaim.IsRole` takes: a role a Legion deployment defines in its settings holds a role of an issue as the six do, and the route takes it (`PUT /api/v1/issues/{key}/role-holders` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
The check is dropped without `cascade` and added back `not valid`, so no stored row is read: each was written under the narrower check.
It narrows nothing, so it rolls: the release before it writes only the six, which the wider check takes, and reads a role as text.
Both statements are catalog-only, so the census exempts it from the table size limit at any size, and its census answers `0`.

Migration `20261117190118_events_owed_keys` adds `events.owed_keys`, nullable `text[]` with no default: what an event still owes once the outbox's last record of it was written (`recordBatch`, `owedKeys`).
It holds the key of each destination of the event's list that no batch has reached, the owner's topic family spelled `topic-family`, a session's own subject and a role's topic by their subjects, and `any-session` beside them when the event's recipient read failed;
an event the record publishes owes nothing, an empty array, and so does one the outbox cannot read: a row it read but cannot publish (its list holds a null, or its actor or payload does not decode), and a row that does not scan, which the batch still knows by its id and its owner's `last_seq`, the first two columns it reads;
an event no record has written it for holds null.
The record writes the column only while the publisher hold is its own, so a record made after its process lost the hold leaves it as it was, on an event it publishes too, where nothing reads it: both rules read unpublished events alone.
The same `ALTER` adds `events.owed_seq`, nullable `integer`: the owner's `last_seq` the batch that wrote `owed_keys` read beside the routing they come from, written with them and only with them.
A copy of a mention - the API's own send and the outbox's fallback row - waits behind every earlier event of its owner that still owes a send its session may take, or whose `owed_seq` is behind the owner's newest event - a write since the record may have made the session a destination of it (`model.MentionCopyHolderSQL`, read with the role routes in one statement, `model.MentionCopyRuleSQL`) - and null owes the topic family, so an event written before the migration holds those copies until the outbox records it again or publishes it.
The newest event is the newest that is no pending subscription command, which makes no session a destination and which no batch reads, so it leaves the record current.
The read walks `events_outbox_owner`, and reads the owner's newest seq once, backwards over its unique `(owner, seq)` index: the subquery ends with `offset 0`, so the planner does not run it again for each earlier event.
The columns are a catalog change that rewrites no row, and the `ALTER` holds `events` `ACCESS EXCLUSIVE` for that alone; its census answers `0`.
The previous release neither reads nor writes them, so the two roll side by side.
An event that release records keeps the values this release wrote last, or null, and every event written since - by either release - moves its owner's `last_seq` past them, so a copy this release sends waits until this release records the event again: while the previous release holds the publisher hold, copies on an owner with an unpublished earlier event wait longer, and pass none of its events.
This release also writes both again for every unpublished event a batch reads not due, when either changed.

Migration `20261120021308_search_text_versions` creates two new tables, which the keyword fill writes (Background loops, above) and a search at a past time reads (Search, below).
`search_text_versions` holds one row for each version of the text that keyword search reads of an issue, a comment, an issue message or an ask.
Its key is `(kind, id, event_seq)`, and a new version is a new row.
A row is updated in one case alone: the fill's re-read, below, writes again the rows a fill of a lower rules version decided otherwise than this build's rules.
`search_text_versions_fill` holds the fill's one cursor row, with the reach the fill stored, the holder that wrote the last batch, and the version of the event rules that wrote the rows up to the cursor.
`search_text_versions_item_start` on `(kind, id, started_at)` serves the relation's test for a later version of the same item.
`search_text_versions_search` is a GIN index on the vector with `fastupdate = off`, so a search never scans a pending list and an insert never empties one.
Neither table has a foreign key: a key locks the table it names, and a version is history that a later change to its item must not follow or refuse.
It is a new-table migration: it holds only `create table` and `create index` on the two new tables, the release before it neither reads nor writes them, and its census answers `0`.
No migration writes a row of either table.
At production's counts the table and its indexes take about 2 GB (1.9 GB measured on real text, 2,134 MB on the keyed copy) and grow by 30 to 40 MB a day, which is above the census's 1 GiB limit.
So once the table is filled, the census refuses a later migration that names it unless the census admits every statement of that migration.
A change to its shape is a new table that the fill writes again.
The cursor row's `rules` holds the lowest version of the event rules that wrote the rows up to the cursor: each batch keeps the lower of its own version and the one stored, so a newer build that takes the hold after an older one does not hide the older one's events.
Version 2 reads, besides version 1's, `message.edited`, `comment.deleted` and `message.deleted`, and takes a cut post body from the post's body history (`post_body_history`).
A version 1 fill that runs beside a version 2 build during a roll passes over the events of those three types and reads a cut body from a post's row after a later edit or delete changed it; and it lowers `rules` to 1.
So a batch of version 2 that finds `rules` below 2 reads again before it writes past the cursor (`textversions`' `rereadBatch`), in batches bounded as the fill's are, each after the pause and before the rest:
every event of the three types up to the cursor, decided against the row its post held just before it, each version written unless the table holds it;
and each row of a post with a later edit or delete whose body its event cut and that was read from another source than the post's body history, written again as version 2 decides it.
Its last batch raises `rules` to 2, and only it does: a re-read stopped before then, or a later version 1 batch that lowers `rules` again, has the next version 2 batch read again from the log's first event, which writes nothing twice.
Only a build with version 2 writes an event of the three types, so every one in the log was written by the roll that brought them or later, and the re-read misses none.
Its read takes the events of the types that change a post's text through `events_post_text_changes` (below), under a batch's statement time.

Migration `20261121160853_events_post_text_changes` creates `events_post_text_changes` on `events (id)` where the type is `comment.deleted`, `comment.edited`, `message.deleted` or `message.edited`: the events the keyword fill's re-read reads, in id order, which it took from a scan of the whole log before, 7.4 s of an 8.0 s re-read at 900,000 events.
The re-read's statement names the same list as text, not as a bound argument, so a generic plan proves the predicate too (`textversions`' `rereadLogTypes`, held to the migration and to the plan by `TestTheReReadsLogReadUsesItsIndex`).
It is built `concurrently` and non-transactional, as `20261111002444_events_person_words_with_declines` is, so it holds off no write to `events`; its census answers `0`.

Migration `20261102122300_pull_request_heads` creates `pull_request_heads`, the newest head Dispatch holds of every pull request it has seen an event for, so a recorded result can say whether it ran at the commit the work stands at.
This is not `delivery_pull_requests`, which keeps the merged pull requests of the delivery population and no head commit:
this table holds open ones too, by any author and in any repository, one row per pull request.
A row names the `repo` and `number`, the repository under the canonical name it is called today (`refs.Renames.Canonical`, over the rename pairs the server read at boot), so one repository stored under two names keeps one row and one attribution (`20261105075455_repo_projects_renamed_to`, below);
then the `head_sha` (on a merge, the final head of the merged work), the `head_ref` and `base_ref`, the `state` (`open`, `closed` or `merged`), the `issue_key` Dispatch's attribution picks and which of its five sources named it, the title and URL, the pull request's `updated_at` as the event reported it, and when the reconcile or a read-through last read it through the App.
That key comes from the first of the five sources that names an issue Dispatch holds: of that source's issues, the first that resolves to the repository the pull request is in (`attributionCandidates`, which answers that source's issues alone, `firstHeldCandidate` and `attributionHeld` in `delivery/attribution.go`).
A key that names no issue Dispatch holds names nothing, so the walk goes on past it to the next source.
Within the title and body, and within the commit messages, a key on a `Dispatch:` trailer line ranks above every key the same text only mentions (`dispatchTrailer`), so a trailer that names an issue stops the walk before a mention is reached: a body whose trailer names another repository's issue is attributed to nobody, not to an issue of its own repository its prose mentions.
A commit message's trailer lines are read below its subject line alone (`commitTrailerKeys`): a subject is the commit's title, so a commit titled `dispatch: keep the rows` declares no issue, and the keys its subject names are mentions.
A pull request with no trailer, titled after another repository's issue and then its own, therefore keeps its own, since both keys are in one source.
A pull request whose first naming source names no issue of its repository is attributed to nobody, with the source `none`, rather than to an issue a later source mentions, and the commit messages are read only where no earlier source names an issue.
A GitHub issue the body cites is no naming source where the issue that links it resolves to another repository or to none (`attributionCitedHeld`): a bare `#N` names whatever issue links that number, so the walk goes on to the branch and the trailers, and an edit that adds such a `#N` to a body moves no pull request to nobody (`delivery.TestACitationWhoseLinkingIssueFailsTheHoldDoesNotStopTheWalk`).
A pull request whose head branch is in another repository is attributed to nobody as well (`headInOwnRepository`).
The hold is the server's own repository-resolution rule spliced into the statement that reads the candidates (`refs.IssueRepoTerms`, `attributionCandidatesQuery`), so the attribution and the issue page cannot disagree, and of a pull request's first naming source the best candidates up to the [attribution candidate limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) are the ones read (`attributionCandidateBound`).
One rule picks both attributions: this row's `issue_key` (`headAttribution`) and the issue of a `delivery_pull_requests` row, which the reconcile resolves again from the database alone (`AttributePullRequests`).
That row's inputs are read from GitHub at the merge, and again after each `edited` envelope of the merged pull request, which marks them stale for the attribution backfill (`delivery.ForgetAttributionInputs`, before the head write and under the repository's canonical name, so a failure of it hands the envelope back as a failed head write does): an edit of a merged pull request's title or body moves both rows, where it moved the head row alone before.
Raising `delivery.AttributionRuleVersion` is how a change to that rule reaches the open and merged head rows already stored, as rule 10's stop at the first naming source does.
An older event arriving after a newer one leaves the row as it is.
The reconcile reads an open or merged row only while no read of GitHub has decided it, and once per rule version (`delivery.ListStalePullRequestHeads`); it reads no row a read has stamped on a timer.
GitHub's `pull_request` events carry every change of an open pull request (a push is `synchronize`; a close, a merge and a rename of its head branch are `closed`; a reopen is `reopened`; a new base branch is `edited`), the intake writes the row from each, the redelivery sweep (`internal/dispatch/redeliver`) sends again a delivery the listener failed for the 72 hours GitHub keeps it, and the intake's durable keeps what reached the stream while no process consumed it.
Which writes leave a row unread is listed once, at `delivery.UpsertPullRequestHead`.
No write un-merges a merged row.
The head pass offers open rows an older rule judged before merged ones, at most `delivery.RejudgedHeadsPerPass` (50) a pass, after the unread rows.
Its limits are stated once, at `delivery.ListStalePullRequestHeads`; among them, a close or a merge whose delivery was lost and that no branch push carries — a close that keeps its head branch, a rebase merge, a pull request a batch merged whose number its base push does not name, and one whose push was lost too — leaves the row open, and its issue's checks held back, until that pull request's next event.
That head pass runs whether or not the deployment has delivery settings, and before the deploy repository's permission check (`Reconcile.runOnce`):
a recorded result is compared with those heads in every deployment, and behind the settings the pass never ran in one that had none, so a result recorded at a head a later push replaced went on standing at it for ever.
A failed head pass is logged, and named in `delivery_settings.last_error` beside the other steps' failures when the pass reached them.
The head pass also takes every merged row that no read of GitHub has reached since its last write, whatever its issue, and every open or merged row an older rule judged, and offers such a row once after each write that left it unread and once per rule version (`20261128191029_pull_request_heads_merged_unread_any_issue` above, `delivery.AttributionRuleVersion`, `20261105070440_pull_request_heads_attribution_rule` below).
A pull request merged under an older rule keeps whatever that rule concluded, and nothing else ever looks at a merged row again, so without that arm a result at such a merged head would stand at no basis, or at the head of an issue the pull request no longer names, for good.
The row is written outside the reconcile by the `pull_request` envelope, and by the read-through made for a commit that heads no pull request Dispatch knows (`delivery.Attributor.ReadThroughCommitPulls`):
a recorded result makes one, and so does the read of an issue's results, which spends at most one such read per repository and commit every `delivery.CommitPullReadStaleAfter` (`GET /api/v1/issues/{key}/results` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
`pull_request_heads_issue_head` answers the heads one issue's checks are compared with, `pull_request_heads_open_stale` the reconcile's open rows, `pull_request_heads_merged_unread` and `pull_request_heads_merged_rule` its merged rows
— the first partial on `state = 'merged' and checked_at is null` (`20261128191029_pull_request_heads_merged_unread_any_issue`), the second on `state = 'merged'` and keyed by `attribution_rule` (`20261111060005_pull_request_heads_merged_rule`)
— and `pull_request_heads_repo_head` (`20261105112616`, below) the question the results read asks before it reads GitHub:
whether any open or merged stored pull request has this commit of this repository as its head.
A new table, as above; its census answers `0`.

Migration `20261202061244_pull_request_closes` records the comment ID, when Dispatch marked the close request as sent, and when the attempt was refused, dropped or recorded closed.
It saves the issue status that Dispatch checked before its latest close request, or the status at attempt creation if it sent no close request.
It keeps one row per pull request, issue, rule and entry, using the issue's status-entry event for `done` and `backlog` or GitHub's last update time for `idle`.
Its census answers `0`; the previous release neither reads nor writes the table.

Migration `20261102122400_default_branch_commits` creates `default_branch_commits`, what Dispatch's GitHub App answered about one commit of one repository: whether the repository's default branch carries it.
It cached the answer the results read asked for while that one question decided an `after_merge` and a `default_branch` check alike, a yes kept for good and a no re-read after five minutes.
`20261107234701_branch_commits` below took that answer over, keyed by the branch as well and seeded by a merge with its own merge commit on the base branch, and `20261110004829_drop_default_branch_commits` drops this table.
A build from before `20261107234701`'s release still serves on the schema that drop leaves, but its results read finds no cache: every `after_merge` and `default_branch` check reads GitHub on each results read, and logs `dispatch: read a commit's default-branch answer` and `dispatch: record a commit's default-branch answer` at WARN.
A new table, as above; its census answers `0`.

Migration `20261107234701_branch_commits` creates `branch_commits`, what Dispatch's GitHub App answered about one commit of one branch of one repository: whether that branch carries it.
A result for an `after_merge` check stands at a commit on the branch the check's issue's pull request merged into or on the repository's default branch, and one for a `default_branch` check only at a commit on the repository's default branch, so the question the results read asks names a branch and the answer is kept under one; the answer is read when the results are read, never written by a push, so this cache keeps those reads off GitHub.
Its primary key is `(repo, branch, sha)` — the repository, the branch as GitHub names it, and the 40-hex commit — with `on_branch`, GitHub's answer, and `checked_at`, when it was read.
A yes is kept for good, since a rewrite of a branch does not undo that the work reached it, and a no is re-read after five minutes, on every branch alike, since a commit merges later.
Recording a merged pull request writes one row of its own: the merge commit is on its base branch, which GitHub's merge proves and nothing can prove later (`delivery.UpsertPullRequestHead`): in a repository that deletes a branch when its pull request merges and merges by squash, no later compare read can show that commit on the base, and the default branch holds a squash of it instead.
Merges recorded before this release get no such row and nothing backfills them, the merge commit being carried only by the merge event, and neither do merges a process of the release before this one records while the release rolls, since that build writes no `branch_commits` row; on 2026-11-08 no issue that merged into another base holds an `after_merge` result, so that set is empty.
It is a new table and not a `branch` column on `default_branch_commits`, whose primary key was `(repo, sha)`, because a Dispatch release rolls: the release before this one ran `insert ... on conflict (repo, sha) do update` against that schema, and widening that key would have left that statement targeting no unique constraint, so every such write would have failed, while that build's single-row read could have answered another branch's yes as the default branch's.
So the release that added this table wrote nothing to `default_branch_commits` and left it as it was.
The table starts empty, with no backfill: a `default_branch_commits` row named no branch, and the default branch it was asked about may since have been renamed, so no backfill could be faithful and every answer is earned again with one GitHub read.
A new table, as above; its census answers `0`.

Migrations `20261105093500_user_threads_dismissed_at` through `20261105093507_user_agent_thread_dismissed_clear` are the Inbox's dismissal:
a thread stays in a person's Inbox, read or not, until they dismiss it.
`20261105093500` adds `user_threads.dismissed_at`, nullable with no default and no backfill, so the statement writes the catalogue row and nothing else:
no rewrite, no row read, and `ACCESS EXCLUSIVE` for that write alone.
`20261105093501` replaces `user_threads_record` with the same function plus one assignment, so the statement that moves the other participants' `replied_at` on a write by somebody else clears their `dismissed_at` when that write is newer than it;
`create or replace function` locks the function's own catalogue row and no table at all.
`20261105093502` and `20261105093503` create `user_threads_inbox` on `(login, replied_at desc, thread_id desc) where replied_at is not null and dismissed_at is null`, the Inbox list's read, and `user_threads_dismissed` on `(login, dismissed_at desc, thread_id desc) where dismissed_at is not null`, the Dismissed view's read and the cursor it resumes from.
Each column order is its read's own, the login it narrows to and then the order it answers in, so one index scan answers a page with no sort, and each predicate is its read's own filter, so neither state scans the table.
Building either takes `SHARE` on `user_threads`, so the writes its triggers make wait for the build while its readers do not, and a plain `create index` scans the table and sorts every row the predicate keeps, read rows included.
The window is one scan and sort of `user_threads` — a row per person per thread they have written in — with no row rewritten and none refused.
These unmarked migrations run in a transaction, so `create index concurrently` cannot run inside them, as for `0148`.
`20261105093505` creates `user_agent_thread_dismissed (login, message_id, dismissed_at)`, the same mark for an Agent thread, which has no `user_threads` row to carry one, with an index on `(login, dismissed_at desc, message_id desc)` for the Dismissed view's own read of it;
the table holds no row until the migration commits, so no existing table is locked and nothing is backfilled.
Its primary key is `(message_id, login)`, that order and not the other:
the next migration's trigger deletes by the root alone, since the reply that brings a thread back does not name whoever dismissed it, and under `(login, message_id)` every session reply would scan the table.
The Inbox's own reads want one person's whole set of marks, which the `login` index answers, and a dismiss and a restore name both columns, so two indexes serve all three reads.
`20261105093507` is the Agent half's own "a write by somebody else brings the thread back", which `user_threads_record` does for a Reply thread:
a trigger on `messages` that clears a root's mark when a session replies in it after that mark, in the reply's own transaction.
Somebody else on this half is the session, the only writer the Inbox reads in such a thread, so the person's own reply from the Dismissed view leaves the thread dismissed, exactly as their own reply leaves a Reply thread's mark where it stands; a mark at or after the new reply stays.
With it, "dismissed" is what it is on the other half
— a mark exists — so no read compares two times, and the Inbox's own reads leave a dismissed root out without reading its thread, which was 66 ms of the Inbox read's 69 at 10,000 dismissed Agent threads.
`create function` takes no table lock and `create trigger ... after insert on messages` takes `SHARE ROW EXCLUSIVE` on `messages` for the one catalogue write, blocking that table's writers and no reader; neither reads or rewrites a row.
Every census in the run answers `0`, and each up-file names the lock it takes and the row count its window was judged against.

Migration `20261105014808_comments_answers` gives `comments` a nullable `answers`, the comment a reply answers, and re-states `graph_edges` with one more arm, `answers` from the reply to that comment ("Reference graph" below).
A comment write stores the thread head in `reply_to` and the comment it answers in `answers`.
A read of the thread head follows `reply_to`.
A focused read of a reply also follows `answers` below it.
Earlier replies without an `answers` value still follow `reply_to`.
A reply whose `answers` and `reply_to` name the same comment is listed once, by `replies_to`, wherever `replies_to` is listed;
an explicit `answers` query still lists it.
A reply listed under a current comment block is not also listed as an answer to the whole comment, including when that comment is nested;
explicit `answers` queries still return it.
The column is nullable with no default, a catalog change that rewrites no row, and its foreign key to `comments(id)` matches `reply_to`'s (`0001`), so the add holds `comments` `ACCESS EXCLUSIVE` for milliseconds and the partial index `comments_answers` holds `SHARE` while it builds.
Migration `20261105083800_comments_answers_text` adds the partial expression index on `answers::text` used by graph reads and backlink counts, retaining the UUID index for foreign-key checks.
It holds `comments` `SHARE` while the index builds, rewrites no row, and its census answers `0`.
Re-stating the view holds `graph_edges` `ACCESS EXCLUSIVE` for the migration's short transaction, so a reference read waits behind it.
The arm list it re-states is `20261101183525`'s, with the new arm beside the comment reply arm, and it is the arm list a later migration re-states from.
The release before it names the column in no statement and writes every reply with `reply_to` alone, so a reply written during the roll, or after a rollback, carries no `answers` and reads as a reply to its thread's head, which is what every release before this one shows.
It refuses and rewrites no row; its census answers `0`.
Rolling Dispatch back past it is an image rollback alone;
`20261105014808_comments_answers.down.sql` is the by-hand script that also drops the column, which loses which comment each reply answered.

Migration `20261105070440_pull_request_heads_attribution_rule` gives `pull_request_heads` a not-null `attribution_rule` defaulted `0`, the rule that last judged that row's `issue_key` and `attribution_source`, as `delivery.AttributionRuleVersion` numbers it.
`0` is what every row written before the column has:
the rule that took the first candidate the five sources named outright, whatever repository that issue resolved to.
A merged row is the one row nothing revisits:
an open row came round at every reconcile pass of one process, each starting at most five minutes after the one before it ended (until `20261129203708_pull_request_heads_open_unread`), but the merged arm took a merged row only while no read of GitHub had reached it, a merge envelope that names a head repository stamps `checked_at` as such a read, and a read-through runs only for a commit that heads no pull request Dispatch knows.
So a pull request merged under an older rule kept for good whatever that rule concluded, and one that rule credited to nobody left every `before_merge` result at its merged head standing at no basis for ever.
The column bounds the repair: the reconcile's merged arm takes a merged row credited to nobody that this build's rule has not judged, and the read stamps the row at that rule whether or not it could attribute it, so every such row stored before the deploy is judged once more and then left alone, and a later change to the attribution reaches the merged rows already stored by raising that constant by one.
The migration replaces `pull_request_heads_merged_unread` to follow the arm it serves:
`20261102122300` made it partial on `state = 'merged' and issue_key is null and checked_at is null`, and this one leaves it partial on the first two of those alone, since its arm takes such a row whatever its `checked_at` says.
`20261111060005_pull_request_heads_merged_rule` restores the third once the arm widens again, and gives the merged rows an older rule judged an index of their own.
The release before this one keeps working across that drop:
its query is partial on all three columns, so every row that query wants is in the new index, which serves it with the one test on `checked_at` left to the recheck, and an index decides a plan and never an answer, so that release answers the query correctly from a sequential scan too.
Adding a column with a constant default writes the catalog alone and rewrites no row, `not null` included;
that release neither reads nor writes the column and names its columns in every insert, so it keeps writing heads while it still serves.
The ALTER takes `pull_request_heads` in `ACCESS EXCLUSIVE` and the runner's one transaction holds it until the commit, so every read and write of the table waits through the `drop index` and the `create index` that follow, over a table that holds a row per pull request Dispatch has seen an event for.
Its census answers `0`.

Migration `20261105075455_repo_projects_renamed_to` gives `repo_projects` a nullable `renamed_to`, the full `owner/name` that mapping's repository is called today, null for one that was never renamed, which is every row the migration leaves.
One GitHub repository under two names was two repositories to Dispatch:
`sjawhar/legion` was renamed to `cybermonklabs/legion`, both names map to project INFRA, and an issue recorded under the old name was held to no pull request on the new one (`attributionHeld`) while the App, asked about the old name, answered 404 for its installation, so Dispatch could say of no `before_merge` result of such an issue where its commit stood.
The pair lives on this row because this row is where Dispatch already held the old name, the operator set it through the settings route of the release that added it, under the authority that set a mapping, and Dispatch asks GitHub nothing:
a name a repository was renamed away from cannot be read at all, so a rename is declared, never discovered.
The canonical name of a repository is the new name of its pair, else the name itself, compared case-insensitively (`refs.Renames.Canonical`, and `refs.CanonicalRepoSQL` inside a statement), over the pairs the server reads once at boot (below), and these sites read it:
both sides of the attribution's hold (`attributionHeld`) and its link sources, which compare a URL under both names of a pair (`attributionCandidates`); the repository the results route asks GitHub about (`checkIssueRepository`) and a result's linked repository (`commitRepositoryOf`, `linkedPullRequestTerms`); the key every writer of a `pull_request_heads` row uses (`Attributor.RefreshPullRequestHead`, `Attributor.ReadCommitPulls` under `ReadThroughCommitPulls`, and `Intake.recordPullRequestHead`), which re-keys a row stored under an old name and drops that row (`upsertHeadUnderCanonicalName`); the issue reference read, which finds a link under either name (`GET /api/v1/issues/resolve`, `resolveIssueRef`); and the CI reconcile, which reads every repository it covers under the name it has now, so no pass asks GitHub about a name it cannot read (`cireconcile`, `Reconciler.covered`).
A column check refuses a repository renamed to itself, and the route that wrote the pairs refused a pair whose target was itself renamed and a rename of a repository another mapping already pointed at, so the canonical name is one step away and no cycle exists.
The listener holds the other half of a rename:
`ENVOY_GITHUB_REPOSITORY_RENAMES` publishes every GitHub envelope of the current repository a second time under its former name, so the operator configures there each pair the rows hold (`packages/envoy/deploy/README.md`, "Listener configuration").
Adding a nullable column with no default writes the catalog alone, so it holds `repo_projects` in `ACCESS EXCLUSIVE` for milliseconds and rewrites no row;
the release before it neither reads nor writes the column and names its columns in every insert, so it keeps writing mappings while it still serves.
Its census answers `0`.
From the release of `20261119000230_projects_default_repo` (below) on, no route writes the column, and the server reads it once, at boot.

Migration `20261119000230_projects_default_repo` gives `projects` a nullable `default_repo`, the project's default repository:
the `owner/name` an issue of the project resolves to when neither the issue nor an issue above it names a repository (`refs.IssueRepoResolved`), and null for a project with none.
Its check holds a value to the form `parseIssueRepo` writes, never empty and in lower case.
In the same transaction it copies into the column the repository of each `repo_projects` row that carries `is_default`.
`repo_projects_default_per_project` (`0113`) holds those rows to one for each project, so every issue resolves to the repository it resolved to before.
The migration reads `repo_projects` and writes no row of it.
So a Legion daemon that still reads `GET /api/v1/settings/repo-projects` at boot, and a build rolled back to the release before this one, find the rows as the migration left them.
Neither of them sees a default that is set after the migration, which is on the project alone.
A default that the release before this one writes to `repo_projects` while the release rolls stays in `repo_projects` alone, and this release does not read it.
The release before this one names its own columns of `projects` in every read and write, so it serves on this schema, and a project it creates has no default repository.
The `ALTER` holds `projects` in `ACCESS EXCLUSIVE` to commit, the copy included, over one row for each project, and the copy reads `repo_projects` under `ACCESS SHARE`.
Its census counts the defaults the column's check would refuse, an empty name or one not in lower case, because the copy of one fails the migration and the boot with it.
The copy itself counts for nothing, by the rule `0133` states: it fills a column only this release reads and changes no value any reader had.

The same release ends every write of a rename pair, the `renamed_to` of a `repo_projects` row.
The server reads the pairs once, at boot, after it migrates (`store.ReadRepoRenames`), with both names of each pair in lower case, and it reads no pair once the table is gone.
It gives that one value, which nothing changes after the read (`refs.Renames`), to every reader of a repository name, so no other statement names `repo_projects` for a rename.
A read that fails is logged at ERROR and counted as a failure of the pass below, and the server then serves with no pairs.

Before it serves, the boot writes the new name of each pair in place of the old name in every stored repository field of Dispatch (`store.RewriteRenamedRepositories`, a boot task bounded at 30 s), but for the fields it never writes (below).
It writes twenty-three lines of fields in this order, each line in one transaction:
`issues.repo`, `projects.default_repo`, `issue_facts.repo`, `check_results.commit_repo`, `issue_external_links.url`, `pull_request_heads.repo` and `.url`, `pull_request_closes.repo`, `pull_request_reads_owed.repo`, `pull_request_link_reads.repo`, `pull_request_attribution_moves.repo`, `commit_pull_reads.repo`, `branch_commits.repo`, `commit_holds.repo`, `deploys.repo`, `delivery_pull_requests.repo`, `.url` and `.attribution_cited_issues`, `delivery_runs.repo` and `.url` with `delivery_run_jobs.repo`, `delivery_run_warnings.repo`, `delivery_changes.repo`, `delivery_settings.deploy_repo` and `.excluded_repos`, `delivery_reconcile_progress.scope`, `architecture_sources.repo`, `ci_reconcile_passes.cursor_repository` and `spec_check_run_reads.repository`.
A `pull_request_texts` row names its head row by a foreign key with `on update cascade` and `on delete cascade`, so it follows that row's new name, and goes with a head row the pass deletes.
A name matches when its lower case is the pair's old name.
A URL matches when its host is `github.com` or `www.github.com` and its first two path segments are the old `owner/name` in any case, and the pass writes the new `owner/name` there and keeps every other character.
A scope of the delivery reconcile's progress matches where it holds the old name as a token.
The transaction of each line takes the pass's one advisory lock (`repoRenameLockNamespace`, `0`) and a five-second `lock_timeout`, so two processes that boot at once take turns on each line, and the second finds nothing left to write.
Where the new name gives a row the key of another row, the row under the new name stays, and the pass deletes the row under the old name and logs it at WARN with its table and key.
For pending window attributions, the pass instead keeps one entry with the earlier due time and a new generation.
This prevents a read that began before the rename from settling the combined entry.
The lines of `delivery_pull_requests` and `delivery_runs` move each row to the new name as a copy, in one statement for every pair that is the line's first to log a delivery change: a row a webhook write stores under the new name while the line runs is then a collision like any other, and the line waits for that write before it takes the change log's lock, so the two neither deadlock nor fail on the duplicate key.
The lines of `delivery_pull_requests`, `delivery_runs` and `delivery_settings` write only the rows they locked when they began, and the lines of `delivery_pull_requests` and `delivery_runs` the copies they make of those rows under the new name: a row another writer, such as the release before during a roll, stores naming an old name after those locks stays as it is, a run with its jobs, among the rows left that the pass counts below, and the next boot rewrites it.
The pass logs each field it writes at INFO with `field`, `from`, `to` and `rows`, and each line that fails at ERROR with its field, and it then goes on to the next line.
Except for that fold, it writes no other column, including `updated_at`.
It appends no event.
It never writes `repo_projects`, the event log, or the text of documents, comments, asks and messages, which keep their words.
Nor does it write `spec_check_results`: each row records one CI run with its repository as the run's results token, or GitHub's record of the run Dispatch read, named it, which the row's in-toto statement holds too, nothing updates or deletes a row, and no read selects or compares by that column.
Nor does it write `pull_request_texts.head_repo` or `.cited_issues`: no statement of the server writes a texts row, and the table's trigger `pull_request_texts_keys` sets `cited_issues` from the row's body again at each insert and update, so a write of that column would not hold.
It does write `spec_check_run_reads.repository`, the record of Dispatch's own read of a CI-results run, since the repository is part of the record's key: a read recorded under the old name is the read of the run that GitHub lists under the new one, and left behind, the run would be read again and its results written twice.
After its writes it counts the rows of those fields that still name an old name.
It also counts them before its writes, and where that count finds none, it runs no line.
A failure of that first count is not a failure of the pass, which then runs every line.
Every boot logs one summary line, `dispatch: rewrote renamed repositories' old names`, with `pairs`, `rows`, `deleted`, `failures` and `left`:
at INFO when `failures` and `left` are `0`, and at ERROR otherwise, with `left=unknown` where nothing counted the rows.
A failure, a time-out included, does not stop the boot, and the next boot writes what is left.

From the same release on, every write of such a field stores the new name (`refs.Renames.Canonical` and `CanonicalURL`):
an issue's own repository and its external link URLs on a create and a patch, a project's default repository, the delivery settings' repositories, an architecture source's repository, and the issue URLs a pull request's body cites.
The attribution of pull requests, the results read, the writers of `pull_request_heads`, the issue reference read (`GET /api/v1/issues/resolve`) and the CI reconcile still read the pairs (`refs.Renames`, `refs.CanonicalRepoSQL`).
So a row that a failed pass left on an old name still attaches its pull requests.

Migration `20261105112616_pull_request_heads_repo_head` creates `pull_request_heads_repo_head` on `pull_request_heads (lower(repo), head_sha)`, the index behind the question the results read asks before it reads GitHub about a commit:
has any open or merged stored pull request this commit of this repository as its head, whatever issue it is attributed to (`delivery.HeadStoredAt`)?
A `before_merge` result whose commit heads no row attributed to the check's own issue is read through GitHub, which is how a result recorded before its pull request opened comes to stand at that head, and that read can repair nothing for a commit Dispatch already holds an open or merged pull request for:
the pull request's own events keep such a row current, the reconcile reads it whenever a write leaves it unread, and offers it once per rule version, so asking GitHub again from a read teaches nothing.
So the read asks this first, and a child's result on its parent's tab
— whose commit heads the child's own pull request, attributed to the child
— costs no GitHub call at all (`api/results_comparison.go`, `comparisonReader.readThroughHead`).
A closed-unmerged row counts for nothing there:
it is a basis for no result, no pass of Dispatch's reads it again, and a pull request closed at a commit does not stop another being opened from the same head, so counting one would leave every result at that commit standing at no basis for good.
The key is `lower(repo)` because that read compares the repository without case, as every other comparison of a repository does (`refs.CanonicalRepoSQL`):
a row written from a `pull_request` envelope carries GitHub's own spelling (`Acme/Widgets`) while the read is passed the lowercased spelling an issue's repository is stored in (`issues.repo`, or its project's `projects.default_repo`).
No index served that lookup: `pull_request_heads_issue_head` is keyed `(issue_key, head_sha)` and partial on `issue_key is not null`, which answers the heads of one issue and no lookup by repository and head commit, and the primary key is `(repo, number)`, so every results read of such a commit scanned the table.
`create index` takes `SHARE` on `pull_request_heads` while it builds, holding that table's writes for one read of a table that holds a row per pull request Dispatch has seen an event for;
the release before it neither reads nor writes the index, an index deciding a plan and never an answer, so it rolls beside this one.
Its census answers `0`.

Migrations `20261105145242_issues_search_spec` and `20261105145243_artifact_versions_issues_search_trigger` put an issue's primary document into the issue's own keyword vector ([Search](#search)), as `0140` put it into the issue's embedding.
`20261105145242` creates `issue_search_vector(key, title, spec)`, the one definition of that vector — the key and the title at weight `A`, exactly what `0088` wrote, joined with the spec's lexemes at weight `C` — has the issues trigger build `search` with it, and re-indexes the issues whose primary document holds text.
It keeps `0087`'s bound over the joined vector, halving the spec's part until it fits, so no write fails because an issue's spec is large.
The re-index writes `search` directly rather than `0062`'s no-op write of the title, which would queue every issue for re-embedding through `0073`'s trigger;
a direct write of `search` is still seen by `20261101182522`'s `issues_search_term_queue`, which must count those vectors again.
It takes `issues` in `ROW EXCLUSIVE`, and `search_term_queue` through that trigger, and reads each issue's latest primary version under `ACCESS SHARE` through `0140`'s `issue_embedding_spec`, so it names neither `artifacts` nor `artifact_versions` and no deploy is refused over the size of the 5.2 GiB table.
Its census answers `0`: `search` is a derived column no application code writes, every row it rewrites keeps at weight `A` every lexeme its key and title gave, and an issue whose document holds no text is not written at all.
`20261105145243` adds the function and the `after insert` trigger on `artifact_versions` that re-indexes an issue when its primary document gains a version, with `0140`'s join to the primary artifact and `20261101182454`'s `when (new.markdown is not null)` guard.
A function and a trigger are its only two statements, which is what exempts it from the census's table-size limit, and the re-index is the other migration's for that reason: an update is not such a statement, and one in this file would cost the exemption and refuse every deploy carrying it.
It is applied second so that a version an older build writes between the two commits meets no function the database does not have yet; such a version does not re-index its issue, which the next write of that document does.
Its census answers `0`: the trigger runs only on versions written after it.

Migration `20261121060636_search_document_text` creates `search_document_text(markdown)`, the one definition of a document's search text: its ask blocks removed, then `search_text` ([Search](#search)).
It replaces the bodies of `artifact_versions_search` and `20261105145242`'s `issue_search_vector`, which removed the ask blocks after `search_text`, so a block between two underscore runs joined them into one that the parser read in time quadratic in its length.
`create or replace` keeps each trigger bound to its function, so it takes no table lock, and the release before it still calls the functions it knows, whose answers keep their types.
It writes no row.
The two orders give a different text only where text the ask-block pattern matches has an underscore run's character on each side of it, which a real ask block, on a line of its own, never has: only `:::ask{…}:::` written inside a run, in a paragraph or a code block, is indexed differently.
Where the parser reads the joined run as words, as it reads `a_a_…`, both texts give the same vector; where it reads the run as one host name, email address, path or URL, the vector differs in that run's lexemes and in the positions of the words after it, and such a row keeps its vector until its document's next version.
While the release before this one still serves, its related-item check and duplicate check build that text in the old order, so for such a text they compare with a vector built in the other order.
Its census answers `0`.

Migration `20261124011834_search_coverage_counts` creates the counts `GET /api/v1/search/coverage` reads and the triggers that keep them in each write's own transaction ([Search](#search)).
`search_coverage_counts` is the folded base, one row per class (`kind`, `model`, `matched`, `dead`) with how many items it holds;
`search_coverage_deltas` holds one row per class a write statement moved, which the counts loop folds into the base, with `autovacuum_vacuum_scale_factor = 0` and `autovacuum_vacuum_threshold = 10000`, since each fold leaves every row it folds dead while the table's live rows stay near zero;
`search_coverage_issues` holds each issue's row of the report, with two partial indexes the route reads the oldest lacking issue from;
and `search_coverage_filled` holds the one row a fill inserts when it ends, which the migration does not insert, so the counts are not filled until a fill of this release has ended.
The triggers are ordinary ones, since the census admits no `enable always trigger`, so a write under `session_replication_role = replica` fires none of them and the next recount follows it.
On `embeddings` three statement triggers, after insert, update and delete, write one delta row per window class a statement moved and refresh the state row of each issue whose row the statement wrote, an update only where it changed `embedding is null`, `embedded_hash`, `model`, `dead` or `pending_since`, so the queue's claims, which move `next_attempt_at` alone, refresh nothing;
`components`, `artifact_versions`, `check_results` and `handoffs` each carry two statement triggers, after insert and after delete;
row triggers on `issues`, `artifacts` and `artifact_versions` refresh the state row of the issue a write concerns, and one on `search_coverage_issues` writes the delta rows of an issue's class;
and each of the seven counted tables carries one trigger after truncate.
`create trigger` takes `SHARE ROW EXCLUSIVE` on its table, and the migration holds each lock to its commit
— reads are not held, writes of that table wait for the commit
— for as long as its catalog writes take, since it reads no row.
The functions, which lock no table, are created first, and the triggers then table by table in one fixed order, `issues`, `artifacts`, `artifact_versions`, `embeddings`, `components`, `check_results`, `handoffs`, then `search_coverage_issues`:
the order the server's own writes take them in (an issue's write, then its document's, then `0140`'s enqueue into `embeddings`), as `20261101182522` takes its five in one order.
The migration still holds each table's lock while it waits for the next, and a writer that takes two of these tables in another order closes a cycle with it.
So it sets its own `lock_timeout` of 500 ms, shorter than `deadlock_timeout` (1 s by default):
against such a writer it gives up first (`55P03`, nothing applied), the writer finishes, and the runner applies it again, `pgmigrate.LockTimeoutAttempts` times, three, with doubling pauses (two seconds then four seconds), then at the next boot.
Production runs one replica under `Recreate` (`packages/envoy/infra/README.md`), so no writer of this server's own runs during the migration there;
the rule holds where two builds serve at once, where several processes run, and against a writer outside the server.
The cost is `20261101182522`'s: a holder that outlasts half a second on every attempt fails that boot, and so does an autovacuum of one of the seven tables that Postgres does not cancel for the runner's first lock, as for `0066`, and a retry is safe because the failed attempt's transaction rolled back.
Every statement is a `set`, a `create table` of a table that holds no row, a `create index` on such a table, a `create function` or a `create trigger`, which is what exempts the migration from the census's table-size limit (`internal/pgmigrate/exempt.go`) whatever the size of `embeddings` and `artifact_versions`;
its census answers `0`.
The release before it neither reads nor writes the new tables, and the triggers are the database's, so its writes keep the counts as well;
rolled back past it, the triggers stay and write delta rows that no process folds, a few for each write statement, until a release with the counts loop runs again.

Migrations `20261124011835_embeddings_window_unembedded_since` and `20261124011836_embeddings_window_embedded_since` create `embeddings_window_unembedded_since` on `embeddings (kind, dead, pending_since)` and `embeddings_window_embedded_since` on `embeddings (kind, dead, model, pending_since)`, and `20261124011837_drop_embeddings_window_embedded` and `20261124011838_drop_embeddings_window_unembedded` drop `20261118011208`'s `embeddings_window_embedded` and `20261118011258`'s `embeddings_window_unembedded` behind them.
The coverage route reads kept counts (`20261124011834`), and its oldest lacking age is no count:
it is the earliest `pending_since` of a window item neither current nor dead, which the route reads for each window kind as the first entry of `kind = k and not dead` in the unembedded half, and in the embedded half of `kind = k and not dead and model is null` and of `kind = k and not dead and model = m` for each model other than the identity's that the kind's counts name, one probe each, whatever the corpus holds.
Each new index's predicate is the old one's word for word, so the release before this one, whose coverage statement ORs the two predicates, reads the window rows through a BitmapOr of the two new indexes, and the drops land in the same release.
Each build runs `concurrently`, outside the runner's transaction (`-- pgmigrate:non-transactional`), and so is exempt from the census's size limit:
it takes `SHARE UPDATE EXCLUSIVE` on `embeddings`, which no read or write of the table waits on, for two passes over the table and a wait for every older snapshot between them.
On a synthetic corpus of production's size, on the builds Job `scripts/coverage-scale.sh` runs (2026-11-18), the old indexes took 7.5 to 10.6 s (unembedded) and 3.9 to 5.8 s (embedded) to build, and the new ones store more in each entry, so their builds write more;
under `Recreate` the old pod has stopped before the boot that builds them, so that time is downtime.
Each drop takes `ACCESS EXCLUSIVE` on `embeddings` for the instant it unlinks its index, inside the runner's transaction, and reads no row of the table, so the census admits it whatever the size of `embeddings` (`catalogOnlyDrop`).
Each sets `lock_timeout` to `120s` for its own transaction, for `20261120222733`'s reasons: a read of `embeddings` the stopped pod left can still run when the drop asks for its lock, and under the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) a read that outlasts the runner's three attempts, each one lock timeout long with the pauses of two and four seconds between them, would make the boot exit and start again.
So each drop waits up to 120 s on each of `store.Migrate`'s 3 tries, and where two builds serve at once its queued lock holds off the earlier build's reads and writes of `embeddings` for as long as it waits.
The four censuses answer `0`: an index build and an index drop each refuse and rewrite no row.
A failed concurrent build leaves an INVALID index of the new name on `embeddings`, which the runner drops with `DROP INDEX CONCURRENTLY` and builds again on the next boot;
while it is invalid, the probe reads that half's rows another way and answers the same age, more slowly.

Migration `20261203165018_question_map_revisions` keeps the revisions a question-map poll answers `304` from (`GET /api/v1/references/questions` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), in four new tables with no foreign key, each row a key, a `weight bigint` and the `xid` of the transaction that wrote it, indexed on the key and `xid`:
`question_document_revisions` by `artifact_id`, a document;
`question_owner_revisions` by `issue_key` or `artifact_id`, exactly one of the two, the owner of a source, an issue or a document no issue owns;
`question_project_revisions` by `project_key`, a project's access rule;
and `question_version_revisions` by `artifact_id` and `number`, the stamp of one stored version, which no tag names and the parsed question-blocks cache reads (`refs.QuestionBlocksCache`).
A key's revision is the sum of its rows' weights, 0 where it has none, so the migration writes no row, and a key taken again, an issue key a new issue reuses, keeps rising from where it stood, since no row is deleted but by a fold.
Its four bump functions wait on no lock: each first probes the key's index for a row of its own transaction's `xid` and ends there, so a write of many rows of one document bumps it once;
otherwise one statement takes the key's first 16 rows in index order, locks those it can lock without waiting (`for update skip locked`), deletes them and inserts one row whose weight is 1 plus theirs.
So a bump reads at most 17 rows and writes at most 17, never waits on another bump, and the sum rises by exactly one for each bump that commits.
Each bump runs with sequential and bitmap scans off, a setting of the function's call alone, so its plan is the ordered index scan that stops at its limit.
A busy key leaves dead rows fast, so each table is created with `autovacuum_vacuum_scale_factor = 0`, `autovacuum_vacuum_threshold = 1000`, `autovacuum_vacuum_insert_threshold = 1000` and `autovacuum_vacuum_cost_delay = 0`: a vacuum follows each thousand dead rows, whatever the table's size.
Twenty-three plain `after … for each row` triggers, none deferred, move the keys each write of an input of a map names, on `artifact_versions`, `artifacts`, `asks`, `comments`, `document_blocks`, `graph_nodes`, `graph_tuples`, `messages`, `project_access` and `projects`;
seventeen of them carry a `WHEN` clause, so a write that changes no input of a map runs no function, and the six with none are the inserts and deletes of `artifact_versions`, `asks` and `project_access` and the deletes of `artifacts`, `comments` and `messages`.
A trigger moves the keys its own row's old and new values name, and where it must read another row it reads by an index alone: the `graph_nodes` trigger reads the node's artifact through `artifacts_ref_key_key` and its ask, comment or message through `asks_id_text`, `comments_id_text` or `messages_id_text`, and the `graph_tuples` trigger, which runs for a `copied_from` tuple to an ask, reads the `document_blocks` rows that hold the tuple's from node through `document_blocks_node_address`, the join the map's copy statement makes.
An ask's anchor whose `artifact_id` is no uuid names no document there (`pg_input_is_valid`), and the write goes on.
The tables and functions, which lock no existing table, come first, and the triggers then table by table in the alphabetical order of their tables, so the migration takes its locks in one order;
it sets its own `lock_timeout` of 500 ms, as `20261101182522` does, for the same reason and at the same cost.
Every statement is a `set`, a `create table`, a `create index` on a table it creates, a `create function` in plpgsql or a `create trigger`, which exempts the migration from the census's table-size limit (`internal/pgmigrate/exempt.go`) whatever the size of the ten tables;
its census is `select 0`, since it reads, alters and refuses no stored row.
Its three `graph_nodes` triggers are on the census's reviewed list (`reviewedTriggers`, Pre-deploy census below), so a later bounded write of `graph_nodes` is still admitted.
The release before it neither reads nor writes the new tables, and the triggers are the database's, so its writes move the revisions too;
`20261203165018_question_map_revisions.down.sql` drops what the migration made, for an operator to run by hand once no build that reads the revisions serves.

Migration `20261130120654_search_records` creates the two tables of the search record ([Search](#search)).
`search_records` holds one row for each search `runSearch` handles, which the search inserts once it has answered, in one statement on the server's background work, and which the maintenance sweep deletes 90 days after its `searched_at`;
its results are two parallel arrays of each result's kind and id in rank order, and `search_records_searched_at` on `(searched_at, id)` serves the read route's pages and the sweep's oldest-first delete.
`search_opened_hits` holds one row for each hit a person opened from a search in the command bar, at its rank, which the opened-hit route writes, the read route reads by its search through `search_opened_hits_search`, and its search's delete deletes (`on delete cascade`).
It is a new-table migration: the release before it neither reads nor writes either table, so it serves beside this one while the release rolls, its searches storing no record and its answers carrying no `search_id`, and its census answers `0`.

Migration `0009_project_artifacts` deletes malformed derived artifact references, reports their count, and re-derives them from source text on the next write.
It aborts server boot before a migration record or schema change only when an existing artifact has no owning issue.
On success it backfills each artifact's project and generated `ref_key`.

Migration `20261111210103_projects_default_assignee_not_null` fills every project's `default_assignee` and then makes the column not null, so the last step of the chain that decides who a question reaches — the person the ask was handed to, then the issue's assignee, then the project's default — always lands on a person (INFRA-3090).
`0116_project_default_assignee` added the column nullable and nothing ever filled it, so an ask on an unassigned issue of a project nobody had set a default on reached nobody's Inbox, which is the defect this change ends.
The fill reads two sources and takes the first that names somebody who has signed in:
the login holding most of that project's issues (`issues.project_key`, `issues.assignee`), a tie broken by the most recent issue among the tied logins (`issues.created_at`, then `issues.key`);
then the person who created the project, read from its `project.created` event (`events.actor`, the jsonb of `model.Actor`: the `id` of an actor of kind `user`, else any actor's `owner`).
Both sources are held to `people`, because a login no `people` row holds reaches nobody, which is the defect itself, so a stale assignee is passed over rather than stored.
A project an agent session created with the shared bearer names nobody in its event (`api/projects_test.go`, `TestASessionBearerCreatesAProject`), so it is filled from its issues or not at all.
A project neither source names stops the migration with its key in the message, raised from a `DO` block, since a `select` cannot raise.
It locks `projects` alone, in `ACCESS EXCLUSIVE`, taken before the fill reads anything and held to commit, so no project created between the fill and the `ALTER` escapes with a null default;
`issues`, `events` and `people` are read under `ACCESS SHARE`, which no write waits behind, so the census's one-gigabyte table limit reaches none of them.
Its census counts the projects naming no default, which is every project the fill writes, so it refuses the deploy of a database nobody has filled.
That is the point of it: run the fill on the release still serving, which is the migration's own two statements, and then take the census again, so that whoever deploys types no login at all.

```sql
-- 1. The login holding most of the project's issues, the most recent issue breaking a tie.
with assigned as (
	select i.project_key, i.assignee, i.created_at, i.key
	from issues i
	join people p on p.email = i.assignee
), counted as (
	select project_key, assignee, count(*) as held
	from assigned
	group by project_key, assignee
), majority as (
	select distinct on (a.project_key) a.project_key, a.assignee
	from assigned a
	join counted c on c.project_key = a.project_key and c.assignee = a.assignee
	order by a.project_key, c.held desc, a.created_at desc, a.key desc
)
update projects p
set default_assignee = m.assignee
from majority m
where p.key = m.project_key and p.default_assignee is null;

-- 2. The person who created the project, where the first step named nobody.
update projects p
set default_assignee = creator.login
from (
	select distinct on (e.project_key)
		e.project_key,
		coalesce(
			case when e.actor->>'kind' = 'user' then lower(e.actor->>'id') end,
			lower(e.actor->>'owner')) as login
	from events e
	where e.type = 'project.created' and e.project_key is not null
	order by e.project_key, e.id
) creator
join people person on person.email = creator.login
where p.key = creator.project_key and p.default_assignee is null;
```

A project left with no default after both statements is one to name a person on by hand, `PUT /api/v1/projects/<key>/default-assignee` with `{"assignee": "<the person's email>"}`, which this release still serves.
Reaching the migration with one left stops it, and its refusal names the repair that works from there: nothing is serving by then, so it is `update projects set default_assignee = '<the person''s email>' where key = '<KEY>';` on the database itself.

**`20261111210103` is a stop-the-world migration: deploy it with no server of the earlier release running.**
The narrowing shipped in the same release as the fill (`legion-envoy-v30.11.0`), where the rule above splits a narrowing across two releases, because the deployment then ran one replica under a Kubernetes Deployment's `strategy: Recreate` (`packages/envoy/infra/README.md`):
no server of the earlier release served while the migration ran, and the release that boots over it names a default on every project it creates.
That held under the `Recreate` rollout of that release; production now runs two replicas under `strategy: RollingUpdate`, which overlaps the old and the new pods, so a deployment still on a release before `20261111210103` stops every server of the old release before it starts this one (Database migrations, above).
An older release started over the new schema creates a project with no default, which the column now refuses (`23502`), so that create answers `500`;
recover a failed deploy forward, as `0113` and `0117` require.

Above one replica, unless `replaceUnderHold` is set, a migration runs while the build before it is still serving.
The app Deployment of `envoy-infra:gcp:Dispatch` rolls above one replica unless `replaceUnderHold` is set (`packages/envoy/infra/README.md`), so from the start of a rollout until the last pod of the previous release is gone
— and again for as long as a rollback lasts — the previous image's queries run against the new schema.
A migration may therefore only add: a table, an index, a trigger, a column that is nullable or defaulted, a constraint added `not valid`.
In the same release as the code that depends on it, it may not drop or rename a column or a table, change a column's type, or tighten a constraint the running build's queries would violate.
Each of those is split across two releases: the first makes the schema accept both shapes, and the second removes the old one once no pod serves it.

The census below does not cover this.
It reports locks, sizes and counts — what a migration would wait behind and how much it would rewrite
— not whether the previous build's queries still answer against the new schema;
that one-release gap is the author's to reason about, and the two-build test (Two builds at once, above) boots the previous release on this tree's schema and drives it.
The [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) (`pgmigrate.LockTimeout`) also bites harder under a rolling update than under `Recreate`, which stops the previous pods before the new one boots:
while a deployment rolls, the old build's connections are still open and still holding locks on the tables the migration wants, so a migration that applies cleanly against an idle database can fail the new pod's boot.

### Giving a project to another owner

Every project has one owner, the full member who changes its access list and whether it is public or private (`projects.owner`).
An operator gives any project to another full member with the database credential alone, with no server running if need be:

```sh
envoy-dispatch project-owner <KEY> <email>
```

It reads `DATABASE_URL`, as every other subcommand does, and makes the change in one transaction that appends `project.access_changed` with change `owner`, written by the actor `{"kind": "system", "id": "envoy-dispatch project-owner"}` (`access.SetOwner`).
Who owned the project before, and whether that person is still a member, makes no difference.
It exits 0 once the change commits;
2 for a key no project holds, for an email that is not a full member's (a restricted member, or a login nobody has signed in with), and for arguments that are not exactly a key and an email, writing nothing;
and 1 when the database cannot be opened or written.
No write clears an owner: an update that would is refused with `check_violation` (`23514`, the trigger `projects_owner_kept`), and so is an owner that is empty or not lowercase (the column's check).
Giving a project to the person who owns it already writes nothing, and the command says so.

Migration `20261116015736_project_access` gives each project its default assignee as owner where that person has signed in.
An insert that names no owner, every project create included, takes its default assignee as owner (`projects_owner_from_default`).
A project whose default assignee had never signed in when the migration ran would keep no owner, so the migration's census counts such projects, and a count above `0` refuses the deploy.
Repair them before it, on the release still serving: give each a default assignee who has signed in with `PUT /api/v1/projects/{key}/default-assignee`, then deploy again.
They are listed there by the query `20261116015736_project_access.census.sql`'s header gives:

```sql
select key, default_assignee from projects p
where not exists (select 1 from people where email = p.default_assignee);
```

Should a project still have no owner at boot, the boot refuses to serve while any project has none, naming each one by its key, and both repairs, and no person's email, since it writes the refusal to its log (`store.EnsureProjectOwners`, run at boot, before the server serves):
set `DISPATCH_PROJECT_OWNER_FALLBACK` to the lowercase email of a full member who has signed in, and the next boot makes that person the owner of every such project, each grant recorded as the command's is (`project.access_changed`, written by the actor `{"kind": "system", "id": "DISPATCH_PROJECT_OWNER_FALLBACK"}`);
or give each one an owner with the command above.

### Pre-deploy census

`envoy-dispatch census` is run before a new image goes out, with the service's `DATABASE_URL` and under the service's own database credentials, and it is a gate:
a census that refuses stops the deploy before the service moves, and nothing accepts a refusal and rolls past it.
The `envoy-infra:gcp:Dispatch` component registers no census task, so a deployment runs it itself against its database before it updates the image:
as a Kubernetes Job from the new image, or by hand as the one-off pod in `packages/envoy/infra/README.md` ("The pods"), which runs `census` and `versions` alike.

```bash
DATABASE_URL=postgres://... envoy-dispatch census
```

The census is one `repeatable read, read only` transaction over the migrations this binary carries that the database has not applied:
every migration whose version `schema_migrations` does not record, the rule the runner applies them by (a database without that table records none, so everything is pending).
For each it prints the tables the migration locks above ACCESS SHARE (`pgmigrate.CensusTables`), with each table's total size, its row count and the sessions holding locks on it;
the transactions open longer than a minute anywhere in the database, and those whose age it cannot see (another role's without `pg_read_all_stats`, any with `track_activities` off, or a WAL sender's), which it tells from a session in no transaction by the virtual transaction id every transaction locks;
and the count the migration's own census answers.
Postgres reads `pg_stat_activity` once per transaction and serves that copy until the transaction ends, while `pg_locks` is read anew each time, so before each read of lock holders and of long transactions the census discards that copy (`pg_stat_clear_snapshot()`), and it measures a transaction's age at that read (`clock_timestamp()`), not at its own start.
The transaction gives `session_authorization`, `role` and `search_path` the values that `reset` gives them, as the runner does for each migration ("Database migrations" above), so a name resolves for the census as it resolves for the runner.
Those tables are:

- the ones its statements name (`pgmigrate.TouchedTables`:
  the targets of `alter table`, `create index … on`, `drop table`, `truncate`, `create trigger … on`, `drop trigger … on`, `update` with or without an alias, `delete from`, `insert into`, `lock table`, and a foreign key's `references`), read as Postgres's lexer reads the migration:
  not in its comments, its string literals or the body of a function it defines, and in a `DO` block's body, which it runs;

- the table behind each index it drops or alters;

- every table a foreign key reaches from a table whose rows it writes, or from a table it drops, read from `pg_constraint` when the census is taken, and from the `references` an earlier pending migration adds, which applies first at boot (in a `create table` or `alter table`, inside a `DO` block too, behind an `if not exists` over `pg_constraint` or not):
  a row inserted or updated (an upsert's `do update` included) is checked against the table its key references, a dropped table's own foreign keys go with it and take ACCESS EXCLUSIVE on each table they reference, and a row deleted, or one whose key an update changes, is checked against every table that references it or cascades into it, and on from there.
  The report prints such a table as `touches <table>
  through a foreign key with <table>`, and checks its holders and that it can be read, but neither counts its rows nor holds it to the size limit:
  the migration locks it to check or act on the rows that key connects, or, for a drop, only for the catalog change, reading no row.

A table a statement only reads (`insert … select from`, `create view … as`) is not listed: its ACCESS SHARE waits only behind an ACCESS EXCLUSIVE holder.
Each store's tests apply every migration in its declared execution mode and require that reading to be the tables a transactional migration locks above ACCESS SHARE (`pgmigratetest.CheckTouchedTablesAgainstLocks`); a concurrent build releases its table locks before the command-end event, so its actual index target is checked in the catalog there instead.
A migration written in a form the patterns do not know (`reindex`, `cluster`, `create policy … on`, `merge into`) fails the audit and needs a pattern.
They apply the real set to an empty database, where a foreign key locks nothing, since it locks only the rows it checks or cascades into;
the audit's own tests seed rows to hold the foreign-key reading to the locks it predicts.
A table only a `DO` block's body names is not held to the other half, a table read that the migration never locks:
the block can branch on rows the empty database does not hold (`if exists (select 1 from things) then update others …`).
The census checks such a table all the same.
A fresh database, one that records no version and holds no table, has no row a migration could refuse and no session to wait on:
the census prints `census: fresh database, nothing to check` and passes, so a new stack's first deploy takes the census like every later one.
It refuses:

- a migration whose census answers non-zero, naming the migration, the count and the census file;

- a table a migration names above 1 GiB (`pgmigrate.CensusTableLimit`, table, indexes and TOAST), whose rows it then does not count:
  a migration that locks a table that size needs another shape (`CONCURRENTLY`, batches).
  A migration is exempt when the census admits every one of its statements, as Postgres's own parser reads them (libpg_query, run in pure Go by `github.com/wasilibs/go-pgquery`).
  The census admits a statement of the kinds below (`catalogOnlyStatements` in `internal/pgmigrate/exempt.go`), under the rules of its item:
  each changes only the catalog or the transaction's own settings, or takes a lock, and reads no existing row of the table, so the time it holds its lock does not grow with the table.

  - `create function` (or procedure) in `plpgsql` or `sql`, or with an SQL-standard body (`begin atomic`, `return`), which is `sql`:
    Postgres writes `pg_proc`, and the language's validator checks the body without reading a row.
    The census does not admit a function in another language, since creating a C function loads its library, which can run any code.

  - `create trigger`, of any form:
    Postgres writes `pg_trigger`, and the trigger runs only on later writes, never on the rows already there.

  - `drop trigger`, `drop function`, `drop index` and `drop table`, with `restrict`, which is the default:
    Postgres deletes the catalog rows of the object, and the files of a dropped index or table, and it reads no row.
    The census does not admit a drop with `cascade`, since what it drops besides the object it names is not in the statement the census reads.
    It does not admit a drop of anything else (a view, a schema, a procedure) either.

  - `set` and `reset` of a run-time parameter, local or session, `set role` included:
    a setting takes no lock, reads no row and names no table, so a migration that bounds its own lock wait with `set local lock_timeout` keeps the exemption its other statements earn.
    Only a `set` or `reset` of `lock_timeout` or `statement_timeout` keeps the catalog reads on.
    Every other `set` or `reset`, and a `reset all`, stops them (below): a `set local` for its own migration alone, and any other for its own migration and every later one.

  - `alter table`, of a table, when the census admits each of its subcommands (`catalogOnlyAlterTable`):
    `drop constraint` and `drop column` without `cascade`, `add constraint … check … not valid`, `add constraint … foreign key … not valid`, `add column` under the rules of the next item, `alter column … set default` of any expression, `alter column … drop default`, `alter column … drop not null` and `alter column … drop expression`.
    None of them reads an existing row.
    Postgres deletes the catalog rows of a dropped constraint, and its index with them.
    It marks a dropped column as dropped in `pg_attribute`, and each row keeps the column's bytes until the next write of that row.
    It tests a `not valid` constraint on no existing row, of the table or of the table a foreign key references.
    `set default` and `drop default` change only what later inserts write, `drop not null` checks no row, and `drop expression` keeps the values a stored generated column holds.
    The census admits no other subcommand: `set not null` scans the table for nulls, `alter column … type` rewrites it, and `validate constraint` and a validated `add constraint` scan it.
    It does not admit `alter view`, `alter materialized view`, `alter index`, `alter sequence`, `alter foreign table` or `alter type … add attribute`, which Postgres parses as an `alter table` too.
    Each admitted subcommand still takes ACCESS EXCLUSIVE briefly under the runner's `lock_timeout`: the exemption removes a size refusal, not the lock bound.

  - `add column`, in such an `alter table`, of a column whose types and default the census admits (`catalogOnlyColumn`):
    Postgres then writes only the catalog, whatever the type, and stores a non-null default as the value every existing row reads.
    The column may carry `collate`, `storage` and `compression`, since each changes only what the catalog says of the column.
    The census judges every type the statement names, the column's type and the type its default casts to, by the rules below (`admittedType`).
    It admits a base type, an enum, a range, a composite type made with `create type … as`, and an array of one of these.

    - The type name must have one or two parts, and the type must resolve in the database the census reads.
      The census reads the catalog before any pending migration applies, so a type or a function that an `add column` uses must ship in an earlier release than the column.
      The census does not find one that an earlier pending migration creates, and then it does not admit the column.

    - A type name of one part must not be one of the six serial names (`smallserial`, `serial2`, `serial`, `serial4`, `bigserial`, `serial8`), in the column or in a cast, whatever type of that name exists.
      Postgres gives a column of such a name a sequence and a `nextval` default, which rewrites the table.
      Postgres resolves the name in a cast as it resolves any other type name, so the rule refuses more casts than it must, and no default a migration ships casts to one.
      The census also refuses an array of one of these names, in the column or in a cast.

    - The type must not be a domain, with constraints or without.
      Postgres rewrites the table for a domain with constraints, and the census reads only the type's kind (`typtype`) to refuse every domain.

    - The type must not be the row type of a table, a view or another relation.
      A pending `drop table` or `drop view` does not stop the catalog reads, and after it the same name can resolve to a type in a later schema of the `search_path`, which the census did not read.
      That type can be a domain with a constraint, or a type whose cast from the default calls a volatile function.

    - When the type is an array, its element type must not be a domain or the row type of a relation either.
      The drop can change what the element type resolves to in the same way, and the census refuses an array of a domain as it refuses the domain.

    A default, when the column has one, must be one of these four kinds:

    - a constant (a number, a string, a bit string, a boolean or `null`), or an `array[…]` of constants that holds no other array.

    - a cast of one of those to a type that the census admits by the rules above, such as `'x'::text` or `'x'::varchar(5)`.

    - a SQL value function, such as `current_timestamp`, `current_date` or `current_user`.

    - a call with no argument, written `f()` or `pg_catalog.f()`, of a `pg_catalog` function that is no aggregate, no window function and no set-returning function, and that the catalog marks stable or immutable, such as `now()` (`admittedCall`).
      The census judges `pg_catalog.f()` by the function in `pg_catalog` alone, since Postgres searches only that schema for a qualified name.
      It admits `f()` only when `pg_catalog` is the first schema of the census's `search_path` other than the temporary schema, and no function outside `pg_catalog` has the name, in any schema.
      Postgres's call resolution also takes a function whose arguments all have defaults, and of two candidates in different schemas the one in the earlier schema of the `search_path` wins.
      So `s1.now(a int default 0)` takes the call `now()` when `s1` comes before `pg_catalog`, and a pending `create function` can create such a function, which the census does not see.
      With `pg_catalog` first, the function of `pg_catalog` wins over the function of every other schema, a function that a pending migration creates included.
      Postgres never searches the temporary schema for a function.
      The rule about the name also covers a runner whose `search_path` is not the census's, for every function that exists when the census runs.

    The census admits no other default.
    A volatile function (`gen_random_uuid()`, `clock_timestamp()`) makes Postgres rewrite the table to give each row a value of its own, and a function of another schema can read any table while Postgres holds ACCESS EXCLUSIVE.
    The census does not admit an operator (`1 + 1`), a column reference, a subquery, or a cast of a cast or of a function either.
    Postgres can put a cast of its own between the default and the column (`int8(int4)` puts `0` into a `bigint`), and a volatile cast function makes it rewrite the table.
    So the census does not admit a column with a default when a cast to the column's type, to the default's cast type or to the element type of either calls a volatile function, which no cast of a stock PostgreSQL 18 does.
    The census admits `not null` only beside an admitted default that is not a null constant, cast or not, since Postgres scans the table for nulls when the default gives the column no value.
    A `pg_catalog` function that returns null at run time (`inet_client_addr()`) passes the census, and Postgres then fails on the first row and the migration rolls back: a failed deploy, not a long lock.
    The census admits `references`, with its `deferrable` and `initially` clauses, only on a column with no `default` clause at all, not even `default null`, since Postgres checks the key against every row when the column has one.
    The census admits no other column constraint and no explicit `null`: `check` scans the table, `unique` and `primary key` build an index over its rows, and an identity or a stored generated column rewrites it.

  - `rename column` (`alter table … rename column`), of a table:
    Postgres rewrites the column's `pg_attribute` row, and no row of the table holds a column's name.
    The census admits no other rename, a table, an index or a constraint rename among them.
    It reads every pending migration against the database as it stands before any of them applies, and it finds a table or an index by its name.
    So when a later pending migration names a renamed table or index, the census finds nothing under the new name and reads neither its size nor its lock holders: the later migration escapes the census.
    A constraint rename counts, because Postgres renames the index of a primary key, a unique constraint or an exclusion constraint with it.

  - `create table`, without `inherits`, `partition of` or `as`:
    the new table holds no row, so Postgres reads no existing row to create it with its columns, its constraints, its `like` clauses and its references to existing tables.
    Postgres checks no foreign key of the new table, and it locks the table a key references without reading it.
    `inherits` and `partition of` join the new table to an existing one, so the census does not admit them.
    `create table … as`, `select … into` and `create materialized view` fill a table with the rows their query reads, and the census does not admit them either.

  - `create index`, on a table that an earlier `create table` of the same migration creates without `if not exists`, named exactly as that `create table` names it, when that name resolves to no relation in the database the census reads:
    the build reads the rows of that table, and the new table has none.
    The name must resolve to no relation before the migration, so that it can resolve to nothing but the new table.
    The census does not admit an index on any other table, nor one on the table of a `create table if not exists`, since the build reads the rows of a table that already exists.
    `create index concurrently` has an exception of its own (below).

  - `create view` and `create or replace view`:
    Postgres writes the view's catalog rows and analyzes its query, which reads no row of the tables it names.
    The query runs only when a session reads the view.

  - `lock table`, in any mode:
    it takes a lock and reads no row.
    The lock lasts to the end of the migration, and the census must admit every other statement of the migration too, so the time the migration holds the lock does not grow with the table either.
    The runner's `lock_timeout` bounds its wait, as it bounds the wait of every statement.

  The census reads the catalog of the database it judges, in its read-only transaction, for an added column's type, for the cast and the function of its default, and for whether the table of a created index is new.
  No other kind needs a catalog read to be admitted.
  The census reads no catalog to admit a statement of the migrations below, so it admits none of their added columns, `text` included, and none of their created indexes:

  - a migration that sets or resets any setting other than `lock_timeout` and `statement_timeout`, `set local` included, or runs `reset all`.
    A setting can make the migration's names resolve to other objects than the census's names do, as `search_path`, `role` and `session_authorization` can, since the default `search_path` starts with `"$user"`.
    A setting can also change how Postgres reads a migration's text, as `standard_conforming_strings` can.
    The runner sets that setting and two others for each migration, and it gives `search_path`, `role` and `session_authorization` their `reset` values ("Database migrations" above), but the census cannot list every setting of either kind.
    So the census lists the two settings that it knows to do neither: `lock_timeout` and `statement_timeout`, which bound how long a statement waits or runs.
    The census compares the setting's name without regard to case, as Postgres does, so `set "Search_Path" = public` stops the reads and `set "Lock_Timeout" = '1s'` does not.

  - every migration after a pending migration that sets or resets such a setting for the session, without `local`, or runs `reset all`.
    Such a setting stays on the runner's connection after its migration's transaction ends, until the runner resets the connection's session before the connection goes back to its pool ("Database migrations" above).
    So no later migration meets the setting.
    The census still turns off the catalog reads of the later migrations, which only refuses more.
    At the start of each migration the runner sets `lock_timeout`, the three text settings and the three settings that resolve names, and no other setting.
    The census tells `lock_timeout` and `statement_timeout` from the other settings, because those two keep the reads on.
    It tells none of the other six settings that the runner sets from the rest, which only refuses more.
    A `set local` ends with its migration's transaction, so the later migrations still read the catalog.

  - a migration that holds a statement that is not on the list below, and every migration after it.
    The census reads the catalog as it stands before any pending migration applies.
    So the catalog that a later migration meets is the catalog the census reads only while each earlier statement leaves type and function names as they are.
    The list holds the statements that this repository's migrations write and that are known to leave these names as they are:

    - `insert`, `update`, `delete` and `select`, with a `with` or without, but not `select … into`, which creates a table and fills it as `create table … as` does.

    - `lock table`, `create trigger` and `create index`.

    - `create table` and `create view`, with or without `or replace`, when `pg_catalog` holds no type of the same name.
      The new row type can hide a type of the same name in a later schema of the `search_path`.
      But no cast targets the new row type, and it is not a domain, so Postgres adds a column of that type in the catalog alone.
      A `create table int4` stops the reads all the same: the census reads a later column of type `int4` as the `pg_catalog` type, and under a `search_path` that lists `pg_catalog` after the new table's schema, Postgres reads it as the new row type.

    - `alter table` of a table, and `alter index` other than a rename, when no subcommand has `cascade`.
      A `drop column … cascade` or a `drop constraint … cascade` can drop objects that the statement does not name.

    - `rename column` of a table, which renames no type.

    - `drop index`, `drop trigger`, `drop function`, `drop table` and `drop view`, with `restrict`, which is the default.
      Without `cascade`, Postgres does not drop a function that a cast calls, or a table or a view whose row type a cast or a function names.

    - `create function` and `create procedure` in `plpgsql` or `sql`, with or without `or replace`, when `pg_catalog` holds no function of the same name and no cast calls a function of that name.
      The census matches the name in any schema.
      The census admits a default that calls a `pg_catalog` function such as `now()`, and it reads that function in the catalog as the catalog is before the pending migrations.
      A function of the same name that a pending migration creates in another schema can take the call.
      A `create or replace function pg_catalog.now()` can make `now()` volatile, and on PostgreSQL 18.6 Postgres then rewrote the table for a later added column whose default calls `now()`.
      A volatile cast function makes Postgres rewrite the table for an added column with a default.

    - `set` and `reset` of `lock_timeout` and `statement_timeout`.
      A `set` or `reset` of any other setting stops the reads as the two items above say, so a `set local` stops them for its own migration alone.

    A statement on the list stops the reads all the same when it names a relation of `pg_catalog`, or a relation whose rules read one, or when it calls `set_config`.
    The census reads the whole statement for these: a `from`, a `join` or a `with`, the table that an `insert`, `update`, `delete` or `merge` writes, the table of a `lock`, a `create index` or a `create trigger`, a `references`, a `like` or an `inherits`, an expression such as a column's default, and an SQL-standard function body.
    The census counts a view over a `pg_catalog` relation, such as a view over `pg_proc` or a view of `information_schema`, and a table with a rule that reads one, as a relation of `pg_catalog`, through views over views to any depth.
    A write to `pg_proc` or `pg_cast`, by a superuser or through such a view, can make a cast's function volatile or add a cast, and an update of `pg_settings` changes a setting.
    The census reads the catalog as it was before the write, and it does not tell a read of such a relation from a write.
    A statement that names such a relation also takes the exemption from every later migration (below).
    A call of `set_config` changes a setting as a `set` does, `search_path` included.
    A view's query or a rule that calls `set_config`, of a relation that the statement names, stops the reads too, through views over views to any depth.
    A `select` of a view runs the view's query, and an `insert`, `update` or `delete` runs the rules of its table.
    The census counts every rule of such a relation, whatever the statement does, which only refuses more.

    Every other statement stops the reads, for its own migration and for every later one, and it also takes the exemption from every later migration (below).
    A `do` block, a `call`, an `alter function`, an `alter role … set` and an `alter database … set` stop them.
    So do `create table … as`, `select … into`, `create materialized view`, a drop with `cascade` and a function in another language.
    So do `create event trigger` and `alter event trigger`.
    So does every statement that creates, alters, renames or drops a type, a domain, a cast, a schema, an extension or a role.
    A rename of a table, a view, a materialized view or a foreign table stops the reads for every later migration, because the relation's row type keeps the casts that target it under its new name.
    After such a rename, a later migration's type name can resolve to that row type in an earlier schema of the `search_path`, through a cast that the census did not read.
    `create table`, `create view`, `drop table` and `drop view` do not stop the reads, because they are on the list.
    The census lists the statements that keep the reads on, and not the statements that stop them.
    A statement that a list of the second kind misses admits a column that Postgres rewrites the table for.
    A statement that this list misses only costs the later migrations their catalog reads and their exemption, which is a refusal.

  - every migration after a pending migration that does not parse in the census's Postgres 17 grammar, since the census cannot see what such a migration changes.
    A migration can parse on the PostgreSQL 18 server and not in the census (a `virtual` generated column).
    Such a migration is not exempt itself either, and no later migration is exempt (below).

  The census reads every statement that a pending migration's text shows, whoever may run it, a superuser included.
  It also reads the query of every view and every rule of a relation that a statement names, for a relation of `pg_catalog` and for a call of `set_config`.
  It does not read the body of a function, whether a statement, a view's query or a rule calls it, and it does not read a trigger's body.
  Nor does it read the code of a column default, a check or a domain, which changes no later migration's names, and a later statement's only through a cast function ("Database migrations" above).
  The limit is the rest of what stored code does, such as create a type or enable an event trigger.

  A marked single non-unique `CREATE INDEX CONCURRENTLY IF NOT EXISTS` has a separate size exception: its scans do not hold off ordinary writes, not because the build is catalog-only.
  The census still reports its table size, skips counting rows above the limit, and checks its holders and census as usual.
  Neither exception applies while an enabled event trigger on `ddl_command_start`, `ddl_command_end` or `sql_drop`, which every drop fires, carries no command tags or tags naming `CREATE FUNCTION`, `CREATE PROCEDURE`, `CREATE TRIGGER`, `DROP FUNCTION`, `DROP TRIGGER`, `DROP INDEX`, `ALTER TABLE`, `CREATE INDEX`, `CREATE TABLE`, `CREATE VIEW` or `DROP TABLE`, since it runs code of its own, and the size refusal then names it.
  A `rename column` fires its event triggers under the tag `ALTER TABLE`, and `lock table`, `set` and `reset` fire no event trigger.
  A trigger whose tags name none of those commands counts for nothing.
  The census reads those event triggers once for the whole database, so an enabled one that counts takes the exemption from every migration, a migration holding no drop included, which is the side that refuses rather than the side that applies.
  A pending migration takes both exceptions from every later pending migration, and the size refusal names that migration and says why, when it holds a statement that can create or enable an event trigger that the census does not see, or when it does not parse:

  - `create event trigger` and `alter event trigger`, whatever the trigger's tags.

  - a statement that names a relation of `pg_catalog`, or a relation whose rules read one, as the list of statements that keep the catalog reads on counts them (above), whether the statement is on that list or not.
    An `update pg_catalog.pg_event_trigger set evtenabled = 'O'` enables a disabled event trigger, as `alter event trigger … enable` does, and an `update` of a view over `pg_event_trigger` does the same.
    For each relation name that a statement gives, the census reads every relation of that name in every schema, whatever schema the name gives and whatever the `search_path` is.
    It makes this read in its own transaction, whether or not it reads the catalog for the migration.
    A pending `set` of `search_path`, a `drop table`, a `drop view`, a rename or a `set schema` can change which relation the name finds, and the census reads the catalog before any of them applies.
    So a statement that names a table counts when a view over a `pg_catalog` relation in another schema has the table's name, as the view `information_schema.columns` has the name `columns`.
    A name that no relation has does not count, because the statement that creates the relation is judged itself.
    A statement on the list that stops the reads only because it creates a function, a table or a view whose name `pg_catalog` holds, or because it calls `set_config` itself or through a view or a rule, takes no exception away.
    A function that such a statement creates or replaces runs only when a statement calls it.

  - every statement of a kind that is not on the list of statements that keep the catalog reads on, such as a `do` block, a `call`, a `create extension`, an `alter extension` or a `create table … as`.
    A `do` block and a `call` run code that the census does not read.
    The script of an extension can create an event trigger, as the scripts of pg_graphql and Citus do.
    A `set` or a `reset` of any setting takes no exception away: a setting creates and enables no event trigger, and the census counts every event trigger that is not disabled.

  - a migration that does not parse, since the census cannot see whether it creates an event trigger.

  The report still prints the table's size beside the limit and says why the migration is exempt, and its lock holders refuse it as they refuse any other.
  A trigger named only in a comment, a string literal or a function body exempts nothing, and one statement of any other kind beside it ends the exemption.

  - A table above the limit is also admitted, table by table, for bounded writes (`boundedWrites` in `internal/pgmigrate/bounded_writes.go`), when every statement of the migration that touches it, as the census reads touches, is one of these, as Postgres's own parser reads it:

    - an `insert` into the table of a `values` list of at most 1,000 rows (`pgmigrate.BoundedWriteRows`), each value a literal, with no `with`, `returning` or `overriding`, and with no `on conflict` or with `on conflict … do nothing`, under any conflict target or none.
      A conflict target only names the index Postgres checks, and Postgres evaluates none of it on a row, so a target of index expressions with a predicate (`on conflict (from_kind, from_id, kind, md5(to_id), source_event, asserted) where to_kind = 'value' and source_event <> 0 do nothing`) counts as no target does.

    - an `update` of the table, under its name or an alias, with no `with`, `from` or `returning`, that sets columns to literals and names at most 1,000 rows by its primary key, in a `where` clause of `pk = v`, `pk in (v, …)`, `(pk1, pk2) in ((v, v), …)` or `pk1 = v and pk2 = v`, which names each column of the key once and nothing else.
      It sets no column of the primary key and no column a foreign key references, since a change of such a key checks the table that references it.
      Each key value is a string constant or `null`, which takes the column's type, an integer constant for a `smallint`, `integer` or `bigint` column, or a cast to the column's own type: a comparison Postgres searches the key's index by, where `seq = 1.5` casts a `bigint` column to `numeric` and scans the table.

  - A literal is what Postgres stores as an added column's default without a rewrite, and none of them reads a table: a constant (a negative number and `null` among them), an `array[…]` of constants, a cast of one of those to a type the census admits for a column (`'{"a":1}'::jsonb`), a SQL value function (`current_timestamp`), or a call of no argument of a stable or immutable `pg_catalog` function under the rules for a default (`now()`).
    A cast and a call need the catalog reads, so a migration without them has only the others.
    An operator, a subquery, a call with arguments (`jsonb_build_object(…)`), a function outside `pg_catalog` and a column reference are not literals, and neither is `default`, since the census does not read the default it stands for.
    Such a write takes ROW EXCLUSIVE, which holds off no read and no write of another row, and reads and writes only the rows it names, so its time grows with its rows and not with the table:
    on this pod's PostgreSQL 18.6, over `graph_tuples` at 3,000,000 rows and 1.2 GiB, an insert of 1,000 literal rows took 63 to 194 ms and an update of 1,000 rows by `seq` 170 to 344 ms, where 10,000 took 1.0 s and 2.9 s (`pgmigrate.BoundedWriteRows` holds the measurement).

  - The table is held to more, since each of these makes a write of one row able to read the whole table:
    no rule (`pg_rewrite`), no row-level security (`relrowsecurity`), and, for an `update` without `only`, no child table.
    The census reads the table's keys, rules and triggers as they stand before any pending migration applies, so no earlier pending migration may touch the table with more than bounded writes, and neither the migration nor an earlier pending one may hold a statement whose effect the census cannot read, the ones that take the exceptions above from every later migration.
    Nor may the migration hold a statement after which its names can resolve to another table, a `set` of any setting but `lock_timeout` and `statement_timeout` among them.
    Three kinds of earlier pending migration do not count as touching the table with more than bounded writes, since none changes what the census judges those writes by:
    a single non-unique `create index concurrently` of the table;
    a migration exempt above as catalog-only that only adds columns to the table, each nullable with no default and no constraint (`alter table t add column c text`);
    and a migration exempt above as catalog-only that names the table only as the table its foreign keys reference, each by columns of the table's primary key (`alter table other add constraint other_t foreign key (t_id) references t (id) not valid`).
    An index adds no key, rule, row-level security, child table or trigger, a column with nothing on it is in no key and no foreign key references it, an update may not set a primary-key column anyway, and the triggers Postgres makes for a foreign key are internal ones, which the census leaves out of the table's triggers.
    A column with a default still counts, since an insert that leaves the column out runs its default for each row, and so does a key to a column outside the primary key, since an update may set such a column.
    The census reads the primary key in the catalog, so a migration that has no catalog reads still counts for every table its keys reference.
    An enabled trigger of the table, and the default of a column an insert leaves out, run for each row written, and the census reads neither, as it reads no function's body.
    A column default does not refuse, but an enabled trigger can read any table, so the admission is refused while the table has one that is not on the census's reviewed list (`reviewedTriggers`), whose entry says why its body is bounded; an admitted table's report prints the number of statements, the bound and the table's enabled triggers.
    The list holds `graph_nodes`' five triggers: `graph_nodes_block_schema_written` and `graph_nodes_block_schema_removed` (migration `20261109051232`), each running `block_schema_changed`, which reads no table and sends one `dispatch_block_schema` notification, one per transaction however many rows it writes, and `graph_nodes_question_revisions_inserted`, `graph_nodes_question_revisions_changed` and `graph_nodes_question_revisions_deleted` (migration `20261203165018`), each running `graph_nodes_question_revisions` only for an `artifact`, `ask`, `comment` or `message` node inserted or deleted reserved for its author, changing its `visibility`, or changing its `made_by` while either side is reserved, which reads at most one row of the node's own thing for each side and bumps at most eight kept revisions, each bump reading and writing at most 17 rows and waiting on no lock.
    An enabled event trigger does not take the admission away either, since an `insert` and an `update` fire none.
    A migration that writes rows of such a table any other way is refused with what is not bounded (`…, and lock table is not one`, `…, and an insert of 1,001 rows, above the 1,000 a bounded write may hold, is not one`), and one that writes none of its rows and is not exempt above is refused on the size alone;

- a session holding a lock on a touched table whose transaction has been open at least a minute (`pgmigrate.CensusLongTransaction`):
  the migration would give up on that lock during the rollout;

- a session holding a lock on a touched table whose transaction's age the census cannot see.
  `pg_stat_activity` shows another role's `xact_start` and `state` only to a superuser, a member of that role or a member of `pg_read_all_stats`, so without that grant every holder of another role (an operator's session, a dump) refuses, since the census cannot tell it is young, and the refusal names the grant;
  granting the census's role `pg_read_all_stats` lets it read the age of a holder of another role, and then it judges such a holder as it judges one of its own role, and the refusal never names the grant for a holder of the census's own role.
  A session with `track_activities` off shows its state as `disabled` and no `xact_start` to every role, so it refuses too, and the refusal says so.
  Postgres never shows a WAL sender's `xact_start`, to any role, and a `replication=database` connection runs SQL, so it can hold a lock in a transaction of any age:
  a holder that shows no `xact_start` and a state other than `idle` refuses, of the census's own role too, and the refusal names its state.
  Only an `idle` holder with no `xact_start` passes:
  `pg_stat_activity` read it between transactions, in the query that read its lock, so the transaction holding that lock began or ended within that query.
  A session caught at a statement's start or end reads `active` with no `xact_start` and refuses too, spuriously and only at that instant, so the census taken again passes it;

- an autovacuum worker holding a lock on a touched table, only when Postgres will not cancel it for the migration.
  Postgres cancels an autovacuum that holds a lock another session waits for once that session has waited `deadlock_timeout`, so an autovacuum passes at any age, with the grant or without (to a role without it, autovacuum is the holder that runs as no role), except an anti-wraparound vacuum, which Postgres does not cancel, or one on a server whose `deadlock_timeout` is not shorter than the lock timeout that waits on that table:
  for a transactional migration's first-locked tables (computed by the same function `pgmigrate.Exec` uses), the runner's `SHARE UPDATE EXCLUSIVE` first lock's bound (`pgmigrate.FirstLockTimeout`, two seconds), for a non-transactional migration, the five minutes its build and its drop wait under (`pgmigrate.IndexBuildLockTimeout`), and for tables the runner does not first-lock, the [runner's default lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) or the migration's own `SET LOCAL lock_timeout`, each read in a savepoint of the census's (a value Postgres refuses there refuses the migration).
  At the default one-second `deadlock_timeout`, a routine autovacuum on the first-locked tables of `0066` (`asks`, `comments`), `20261101182522_search_term_queue_triggers` (`asks`, `comments`, `issues`, `messages`, `document_search`) or `20261124011834_search_coverage_counts` (the seven tables it counts) is cancelled during the two-second first lock and does not refuse the deploy, nor does one on a non-transactional migration's table, which Postgres cancels within the build's five minutes, while an anti-wraparound autovacuum, a routine autovacuum on a table not first-locked, or a server with `deadlock_timeout` at or above two seconds refuses.
  Postgres marks a vacuum anti-wraparound when it launches it, in its activity, which only a role with `pg_read_all_stats` can read, and which Postgres records only with `track_activities` on;
  where the census cannot read it, it refuses every vacuum of a table past its freeze age (`age(relfrozenxid)` or the multixact age at its `autovacuum_freeze_max_age`), one launched before the table passed it included;

- a touched table the census cannot read within the [default migration lock timeout](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) (`pgmigrate.LockTimeout`), because another session holds a lock every read waits behind, or within the statement timeout (a minute, `pgmigrate.CensusStatementTimeout`), naming the holders;

- a census that fails or answers anything but one integer in one row;

- a database that records no version yet holds tables, on its first migration: the runner would apply every migration from `0001` over them.

Every refusal a lock holder causes (an old transaction, one whose age the census cannot see, an autovacuum Postgres will not cancel, a table it could not read) carries each such holder's diagnosis, read when the census refused, since the holder has usually gone by the time anyone looks:
its state, transaction start, `backend_xid`, wait event and query from `pg_stat_activity`, and every lock it holds or waits for from `pg_locks`.
Its query is printed with every literal, number and comment replaced (read with `standard_conforming_strings` on), so the values a query carries in those do not reach the report;
what Postgres hides from the census's role prints as `not visible`.
A diagnosis that cannot be read says so with its SQLSTATE, and the refusal stands as it is.
To read the same by hand for a session `<pid>`:

```sql
select a.state, a.xact_start, a.backend_xid::text, a.wait_event_type, a.wait_event, a.query,
	l.locktype, l.mode, l.granted, l.relation::regclass::text
from pg_stat_activity a left join pg_locks l on l.pid = a.pid
where a.pid = <pid>
order by l.granted desc, l.locktype, l.relation::regclass::text, l.mode;
```

So a migration that changes values readers already had, whose census counts the rows it rewrites, cannot pass the census wherever such a row exists, and a release that must repair existing rows does so in code instead:
an idempotent pass at boot, and on the path that reads the rows, so a task of the earlier release still running during the roll cannot undo it.
The restoration of decided asks' wordings (`docs.Service.RestoreDecidedWordings`, Database migrations above) is one.
The repair of closed and reopened issues' asks (`api.RepairIssueAsks`, Database migrations above) is the exception:
it repairs at boot and then every 10 minutes (`api.IssueAskRepairInterval`), never on a read, because those rows are read by every issue, ask, Inbox and count route, and a read that repaired them would put a close's document writes on all of them.
During a roll a close or reopen by a process of the earlier release stays unconverged for at most one interval and one pass, and the Inbox, `GET /api/v1/asks/open` and the counts keep leaving out the open asks of a closed issue to cover that window.

A migration declares its census in `<version>_<name>.census.sql` beside it:
one `select` (or `with … select`) answering one integer, how many existing rows the migration would refuse (a validating constraint's violators) or rewrite.
Every migration from `censusRequiredFrom` (`internal/dispatch/store/store_test.go`, 56) on declares one, which from now on is every migration added:
a timestamped version is above every number.
one that cannot refuse or rewrite a row says so with `select 0` and a comment (`0054_message_delivery_acceptance.census.sql`;
`0053_asks_approval_kind_check.census.sql`, the check's own predicate negated, is the other shape).
A census is written against the schema just before its migration, and the store's tests run every shipped census at exactly that schema and require it to answer (`TestEveryShippedCensusAnswersAtTheSchemaBeforeItsMigration`).
A deployment takes every census before any migration of its release applies, so a census names only what exists before its release.
One that names a table or column the database does not have refuses, even behind an earlier pending migration that may be what creates it:
the census cannot tell that from a typo without applying that migration, which takes the very locks it measures.
A release whose census reads what an earlier migration of the same release creates, renames or gives a new type therefore refuses every deploy, until a release carrying the earlier migration without the later one deploys first.
The store's tests find such a pair before it ships (`TestEveryShippedCensusNamesTheNewMigrationsItReads`, `pgmigratetest.CheckCensusNamesTheMigrationsItReads`):
a census that reads a table, column, function or type a migration from `censusRequiredFrom` on creates, renames or, for a column, gives a new type names that migration in a comment saying it ships in an earlier release.
A rename or a new type keeps the catalog row, so the check compares every object's name, and every column's type, before and after each migration.
Where releases split is not in the repository, so the comment is the author's word;
when both would ship together, split the release, or write the census without what the earlier one makes, which for a new table or column holds no row at deploy (`select 0` with a comment).
The runner never runs a census.
Exit 0 passes, 1 refuses (every reason is in the report), 2 the census could not be taken (no `DATABASE_URL`, no connection, a `search_path` naming no schema that exists, where `current_schema()` is null and the runner can create nothing, a migration set `pgmigrate.Load` refuses).

**A census is production-executed code, reviewed like the migration beside it.**
It runs as the service's own database role.
The read-only transaction stops every write, and the census's statement is sent through the extended protocol whatever the connection string asks for, so it cannot carry a second statement (a `commit` of its own, then a write).
Read-only does not stop `pg_terminate_backend` (which, as that role, ends the service's own sessions), `pg_cancel_backend`, advisory locks (`pg_try_advisory_*` included) or `pg_sleep`, nor a function that runs a query given as text (`query_to_xml` and its kin, `ts_stat`, `ts_rewrite`):
`pgmigrate.Load` refuses a census naming any of them, bare or quoted and in any case, anywhere outside its comments and string literals, and refuses a Unicode escape (`U&"…"`, `U&'…'`) outright, since one can spell any name and no census needs it.
`Load` finds the comments and literals as Postgres 18's lexer does (nested comments, `E'…'` escapes, continued and dollar-quoted literals), and the census runs with `standard_conforming_strings` on, `backslash_quote` at `safe_encoding` and `client_encoding` at `UTF8`, the settings the runner applies each migration with, so Postgres reads its literals the same way.
Review is the control past that, since any non-zero integer a census answers is printed.

**What the report prints:** counts, sizes (in KiB, MiB and GiB, or in bytes where a size above the limit would round to the limit's figure), versions, file names, the names of the enabled triggers of a table admitted for bounded writes, and session metadata (pid, role, application name, state, transaction age as Postgres measured it, to the microsecond, the figure the minute's bound is compared with;
never query text, "not visible" for a field Postgres hides, and "autovacuum worker" for one).
For a census that fails, its file name and the SQLSTATE;
Postgres's own message only when the error points into the census's own text (a position, which a parse or analysis error carries), since then it quotes that text and its identifiers.
An error raised while the census runs carries none, and its message is never printed:
a data exception's quotes the row value that failed to cast, and a `reg*` cast's (`regclass`, `regtype`, `regproc`) quotes the row's text under a class-42 SQLSTATE;
the advice about an earlier migration creating a missing name is given only for a name the census's own text spells.
The census writes nothing.
An argument `envoy-dispatch` does not know is refused with exit 2, never served, so an image that predates a subcommand cannot boot and migrate when a deployment asks it for one.

### The node and tuple store census

`envoy-dispatch census --store` is the other census: the node and tuple store (`store/migrations/20261109013400_graph_store.up.sql`) held against the tables that project it (`20261109022248_graph_projections.up.sql`), rather than the pending migrations held against the database.
It reads `DATABASE_URL` like every other subcommand, migrates nothing, writes nothing, and keeps the same exit convention: 0 when nothing refuses, 1 when the report refuses, 2 when the census could not be taken.
It is one `repeatable read, read only` transaction on a connection of its own, so everything it reports is one snapshot.
It records the read sequence that snapshot saw, the highest `graph_tuples.seq` it holds, or 0 for a store that holds no tuple, as R29 of the parent change has a query, a census and an approval each record the read sequence they read.
It reads that sequence inside its own transaction, so the sequence names the commit every count it prints answers, and not the end of the log when the census finishes.
The summary line after the kinds prints it last, `census: store rows_checked=<rows> differences=<differences> read_seq=<seq>`, in plain digits where the counts carry thousands separators, since it is a position to hold against `graph_tuples.seq` and not a count.

For each projected kind it counts the nodes the store holds at any state but `gone` against the projection rows, in both directions, and reports each difference by its cause and by the row it was found at:
a row naming no node, a row naming a node the store does not hold, a row naming one the store holds `gone` — which is the separate assertion that no gone node holds a projection row — a row whose shared fields disagree with its node's, and a node no row projects, named with the state it is at (`a live node no row projects`).
A state a later release adds, such as `proposed`, is a node a row projects as one at `live` is, so a build of this release reads no difference for it during a roll or after a rollback.
The shared fields are digested rather than printed, and for the three projected kinds they include the tuples that answer the row, read as the store reads a current relation (the newest tuple per kind and far end, kept while it asserts), and not the node row alone:
a row that names its node is answered from the tuples by `graph_edges`, `refs.Edges` and `refs.BacklinkCounts`, so a missing or retracted tuple takes a link out of every read while each node row still stands.
A comment's `created_at`, `author`, the artifact its `anchor` names, the artifact its `artifact_id` names and the author `graphstore.AuthorOf` reads off `author` are held against its node's `made_at` and `made_by` and its current `anchored_to`, `owned_by` and `authored_by` tuples.
A block's document and the block its `parent_block_id` names, or the document where it names none, are held against its current `in_document` and `part_of` tuples.
A block that states no parent at all digests differently from one the document holds directly, which is how the census tells a block the index has not reached yet from a block at a document's top level.
The kinds are:

- `comment` against `comments`, `block` against `document_blocks` and `block_ref` against `block_refs`, the three kinds a table projects, whose counts the report prints.
  A `block_refs` row is one link out of a block and its node is that block's, so several rows share one node: that kind's node side is every live block node that states a link now other than its `in_document` and `part_of`, whether a row names it or not, and every row of a block is held, as the set of links that block's rows name, against every such link its node states now, so a link with no tuple, a tuple with no row and a link out of a block no `block_refs` row names are all read.
  A block whose address is past the store's address bound (`graphstore.MaxAddressBytes`, which `refs.MaxBlockNodeBytes` is), and a `block_refs` row whose far end is past it, are no node and no tuple of the store by design, and both sides leave those rows out.

- `person`, `session`, `role` and a role's page, which no table projects.
  Their row side is the actors and sessions the projected tables and the delivery records name: the people and sessions `comments.author` names as `graphstore.AuthorOf` reads an actor, the sessions `comment_deliveries` and `message_deliveries` recorded reaching, and the roles `comment_deliveries.target`, `messages.target` and `issues.route` address now, with one page per role.
  A role's row side also holds every role an event of the log ever addressed: the `route` of every `issue.created`, `issue.updated` and `issue.closed` event, the `target` of every `message.created` and `message.answered` event, and the `target` of each mention a `comment.created` event names.
  A node is history and never goes, so an issue routed to one role and then re-routed to another still owes the first its node and its page, and the census reads the route history the events hold rather than only the current route.
  The publisher writes a role's node and its page from those same fields of each event it publishes, whether or not it routed anything to the role: a route an agent's write sets, which wakes nobody, a targeted message's role, which no route reaches, and a role a comment mentions on an issue routed elsewhere.
  A session's row side also holds every session a `comment.delivery` receipt of the event log says the listener took an attempt to.
  The census reads each of these row sides once a run, in one statement, and binds the names into every statement that reads that kind's rows; `backfill-graph-store` reads the same definition for roles and for sessions.
  A session's own page is no part of this census.

  An address past the store's bound is no part of the store on purpose: a role name longer than the bound is no node and no page, a comment anchored to or owned by a document whose `ref_key` is longer states no such tuple, and a session named past it is no node either.
  The census leaves each such address out of both comparisons and counts it as a class of its own, reporting the count as `addresses_past_bound` on the kind's line rather than as a difference, in both directions.

- The project of every node: `issue`, `artifact`, `ask`, `message`, `comment` and `block`, the kinds whose node names the project a read of it is limited by (`graphstore.Node`'s `Project`), or, for an object no project owns, the parties it is between (`Parties`).
  Each row of those kinds is held to what its node must carry, by the rule its writer follows (`graphcensus.scopedRows`): an issue's project; a document's project, or its conversation's session for a conversation's file; an ask's and a comment's issue's project, else its document's, else that document's conversation; a message's issue's project, or, on no issue, the parties of its thread's root (`graphstore.ThreadParties`: who wrote the root, and the session it was sent to); a block's document's.
  It prints one line per kind, `census: project kind=<kind> rows=<n> missing=<n> gone=<n> differs=<n> unscoped=<n> orphaned=<n>`: a row whose node the store does not hold, a row whose node is gone (a node at any other state, a later release's `proposed` included, is there) or is another row's, a row whose node names another project or other parties than the row's, a row whose node names neither, and a node no row stands behind.
  A second line per kind, `census: project past_bound kind=<kind> addresses=<n>`, counts its rows whose address is past the store's bound - a document whose `ref_key` is, a block whose address is, a comment on such a document - which no writer projects; they are in no count of the first line and no finding, as the store lines' `addresses_past_bound=` are.
  `gone` and `orphaned` are read for an issue, a document, an ask and a message, whose rows only their own creates write and only a document's removal deletes; the store census above reads both directions for a comment and a block.
  A document the removal can take - one of an issue that is not its spec, plays no role and is a document - gives up its address to the next document of that issue and name, so a node there may be an earlier row's: the census reads the newest state statement a create, removal or backfill made as this row's only when the row's own `artifact.created` caused it, or when it is at the sentinel and the row has no such event; a later release's mark is passed over.
  Every release appends that event for such a document, so no shared time makes an earlier row's statement read as a later one's.
  Every other document keeps its address while the store holds it, and a node not `gone` is enough for it; not all of them record an `artifact.created` of their own (`issue.created` records a spec, and a conversation's upload appends no event).
  A removal made to take another shape of document must add it to `graphcensus.removableDocument` in the same change, which `TestEveryDocumentARemovalCanTakeIsReadByItsCreateEvent` holds.

  - This build's removal states the node gone as it deletes the row, and a build before this one writes no node, so during a roll or after a rollback each class can appear on a healthy database: `gone` is a document an earlier build created at an address this build's removal stated gone, which `backfill-graph-store` gives a live node, and `orphaned` is a document an earlier build removed after this build wrote its node, which this build's block-index tick states gone during the roll (`docs/block_index_roll.go`, `writeObjectNodesAnotherBuildWrote`); an orphaned node a delete outside the builds made has no in-band cure.

  - A build before this one writes a comment's node and a block's node with no project, and this build's block-index tick gives a node only to a comment whose row names none and marks no document whose blocks that build stated at the document's version, so a comment such a build writes during a roll or after a rollback, and a block it states that no later write of this build states again, is `unscoped` until `backfill-graph-store` runs again once every server runs this build (Backfilling the node and tuple store, below).

  - Any count of the five refuses the census, and the first rows and nodes of them are named on `census: project incomplete <kind> <id>: <class>` lines (`graphcensus.ProjectComplete`, the same read), each ending with its cure: `; run envoy-dispatch backfill-graph-store` for `missing`, `gone` and `unscoped`, which the backfill writes, but for a row naming a party the store refuses (one empty or holding white space), which no writer and no pass of the backfill writes a node for and whose line says no command cures it; for `orphaned`, `; no in-band cure, unless an older build's removal made it during a two-build roll: this build's block-index tick then states that node gone`, since no backfill reads a node no row stands behind; and for `differs`, which a node in another project is at any state, that no command cures it: a node's project never moves, and a person must compare the row with its node.
    The refusal line names the same cures.
    An address past the store's bound is left out, as its writer leaves it out of the store.

It passes only when it checked more than zero rows of every kind it covers and found zero differences in both directions.
A total over the kinds is no such proof: two empty sides of one kind agree, so a kind that checked no row prints `census: store kind=<kind> checked no row` and the verdict refuses naming it.
A database the store does not exist in yet holds no kind to read: the census prints `census: store absent` and refuses, since it read nothing.

Two writes can state one fact twice by design and nothing reads wrong for it — a tuple at the `source_event` sentinel is outside both repeat keys, and the backfill writes every fact it cannot date from a row's own event at that sentinel — so the census counts nodes and projection rows, never tuples.

`envoy-dispatch census --store --sizing` adds the growth pass after that census, each line a driver can look for by its leading fields:
the write rate by kind over the last 28 days of `events`; the row count and total relation size of every table this branch's migrations touch; the tuples and nodes one write of each kind states, with how many such writes the window holds or, for a kind no table holds yet, is assumed to hold; the rows a day that puts in `graph_tuples` and in `graph_nodes`; the bytes a row each is measured at; and where each reaches in a year against `pgmigrate.CensusTableLimit`.
The kinds are a term for each kind R20 gives the five children of the parent change, each printed on a `census: sizing tuples-a-write ` line and a `census: sizing share ` line that names the child that moves it (`moved_by=`, one of the five names below), its writes inside the window and its share of the tuples a day.
Where a write states facts beyond its node, each such fact is a term of its own, counted over the writes that state it:

- `this-change`, this change itself: a comment's node and its three base attributes (visibility, state, and project or parties), and its `authored_by`, `anchored_to`, `owned_by` and aliases where its row names each; the node and three base attributes of an issue, an artifact, an ask and a message, and the `gone` state a document's removal states of its node (`artifact_removed`); a comment delivery's `delivered_to`; a block a version inserts afresh, restores, drops (its `gone` state) or moves to another parent (the old parent's retraction and the new one's assertion); a block reference's assertion and the retraction that may end it; and a person, a session, a role and a role's page, each counted over the ones the window records for the first time.

- `inbox-child`, the child that moves the inbox, the messages and the read state: a message's `authored_by` and `part_of`, and the tuples its target and its broadcast become; a reply's meaning tuple and its `part_of`; a comment's mentions; a person's part in a thread; the `delivered_to` of each write to every other participant of its thread and of an ask to the person it waits on, and the move of that person; the body blocks of a comment, a message and an ask, their links and their removal; a delivery attempt's node; and the message deliveries, read marks, clears, dismissals and snoozes.

- `blocks-child`, the child that moves issues, their documents, a block's text and rank, results and components: the text and rank values of each block whose text a version wrote; an issue's `child_of` and `needs`; an artifact's `part_of` its issue and a document version's node; a result's node with its values and tuples, its screenshots and its retraction; a component's node with its `part_of`, `depends_on` and `affects`; and a criterion's `authored_by`.

- `asks-child`, the child that moves decisions, readings, asks and their answers: an ask's `answer_state`, question, options, `authored_by`, `anchored_to` and `owned_by` that `ask.opened` states, and what its other `ask.*` events state, an edit, an answer, a resolution and a follower; a Keep; an ask block copy's `copied_from` (`ask_copy`), and an ask node's `invalid` reason and its retraction (`ask_invalid`, over `block.invalid`); and an agent's decision and its reading.

- `lenses-child`, the child that moves interactions, lenses, lens kinds, constraints and risks: an interaction and its frames, a lens and its finding blocks, a lens kind, a constraint and a risk.

Each term a table can count is read from tables that exist before this branch's first migration, so the growth pass runs on a database the store does not exist in yet, which is where R4 takes its readings; there the census prints `census: store absent` and passes on the growth pass alone, which refuses nothing.
No such table holds a block's parent, so the moved parents are counted by parsing each version the block index indexed in the window beside the one it indexed before, placing the blocks as `refs.PlaceBlocks` places them, and matching the two versions' blocks by their text, since a version's markdown names no paragraph's id; blocks of one document with equal text are matched in document order, so that term is exact except there, and its share line carries `versions_read=` and `versions_unreadable=`.
Each version is parsed against the block schema the store's type nodes declare, read in the census's own transaction, and against the schema this binary embeds only where the store holds no type node, so a type the store holds and the file lacks does not read as unreadable.
A kind production writes no row of before its child ships (a criterion, a decision, a reading, and every kind of `lenses-child`) has no history to read, so its term carries an assumed rate instead of reading zero, its `driver=` states that rate and the reason for it, and its share line ends `rate=assumed`.
A decision, a reading and a criterion are blocks of a document, whose node and placement the block terms count already, so each of those terms counts only the tuples it states beyond a block's.
It last prints the block-index reconciliation's backlog on two `census: sizing backlog ` lines, because a loop that falls behind fails nothing and nobody would otherwise see it:
`owed_documents=` is how many documents are owed a block index (`document_block_versions.version` null, or this build's mark `store_owed_at` set, by the backfill or by the block-index tick's marking of the documents the events after its build's cursor name, of a marking rule a build of this binary's rule lists, as the tick's own count reads it), and `oldest_owed_at=` is when the oldest of those debts was incurred, with `oldest_owed_age_seconds=` beside it and `against=` naming the time that age is measured to.
No column dates a null version, so a debt is dated by the write that owed it — the `created_at` of the latest markdown version the document holds, or the document's own `created_at` where it holds no version — and a document holding the backfill's mark is dated the same way, and the line says so under `dated_by=`.
The age is measured against the newest write the database recorded (the `created_at` of its highest `events` id) and not against `now()`, so two runs print one age; a database that recorded no event prints `none` and an age of zero.
The growth pass refuses nothing on size.
Once the store is backfilled `graph_tuples` stays past the limit, so a pass that refused on size would refuse every run;
the gate is the migration census's bounded-write rule instead, under which a pending migration writes rows of a table above the limit only as an insert of at most 1,000 literal rows or an update of at most 1,000 rows by their primary key (`pgmigrate.BoundedWriteRows`, "Pre-deploy census" above).
Beside each table at or above the limit now, and each store table that projection puts past the limit inside a year, the pass names that rule on a line of its own, with the table's verdict now (`absent` for a table the database does not hold) and its year's (`unprojected` for a table other than the two store tables):
`census: sizing bounded-writes table=graph_tuples now=inside year=past: a pending migration that writes rows of graph_tuples may write them only with bounded writes once it is above the limit (pgmigrate's census: an insert of at most 1,000 literal rows, or an update of at most 1,000 rows by their primary key)`.
So `--store --sizing` exits 1 only where the store census itself refuses and 2 where it could not make a read, and the pass's last line is always `census: sizing ok`.
A backlog refuses nothing either: how large a backlog is too large depends on the write rate the lines above it carry, and the driver that watches it decides.
Every figure comes from a count or from a timestamp the database already holds, so two runs over one unchanged database print the same output.
A store table holding fewer than ten thousand rows is too small to measure a bytes-a-row from, and the projection uses 783 bytes a row instead, measured when the store was built (1,050,010 tuples at a `pg_total_relation_size` of 822,673,408 bytes on PostgreSQL 18.6, table, seven indexes and TOAST);
the output says so on the line that uses it.
`--sizing` without `--store` is a usage error: it is that census's growth pass and not a census of its own.

### Backfilling the node and tuple store

`envoy-dispatch backfill-graph-store` writes the nodes and tuples of the comments, document blocks and block references written before the store existed — every row of the three projected tables that names no node, since migration `20261109022248` added the columns and filled none of them.
It walks each kind in batches, writing a batch's nodes, its tuples and the projection columns that name them in one transaction, so a row and its node commit together or not at all, exactly as a live write does.
A comment batch takes each comment's owner lock before writing and rechecks that its row still exists and names no node, so a second run's cached batch cannot restore a comment whose row went after the batch read it.
It appends no event of its own, and a fact whose row's own event cannot be found carries the store's sentinel (`source_event` 0) as its cause:
a comment's own event is the `comment.created` that stored it, a block's is the event that recorded the version its row was written at, and a block reference's is its `source_seq`, which is that event's id already.
Each of those reads probes an index of its own, so the run reads no whole table once for each row: a block batch reads the `artifact.version` event of each document and version among its rows through `events_artifact_version_number` (migration `20261119020700`), and a comment batch reads each comment's `comment.created` event through `events_comment_created_id` (migration `20261119020800`) (`TestTheBackfillsEventReadsProbeTheirIndexes`).
The walks over the blocks and the block references read each batch from the last one's key on, in their order, through `document_blocks_naming_no_node` (migration `20261119020900`) and `block_refs_naming_no_node` (migration `20261119021000`), each partial on the rows naming no node (`TestTheBackfillsWalksReadOnlyTheirBatch`); `node_id` and `from_node` are hash indexed, which keeps no order, and the comment walk reads `comments_pkey`.
Before its passes the run analyzes `node_kind` of the three tables (`TestTheBackfillAnalyzesTheColumnsItsWalksReadBy`): the release adds those columns after any analysis, and with no statistics of them the planner guesses that a fraction of a percent of the rows name no node and reads every such row through a bitmap for each batch instead of one batch through the index.
A block-reference batch's read again under its locks checks each row's block node by that node's key, a subquery Postgres runs for each row (`TestTheHeldBlockRefReadProbesEachRowsBlockNode`): as a join, right after the block pass wrote the block nodes and before any analysis counted them, the plan read every block node once per batch.
The run refuses to start, naming each, while any of these four indexes is absent or invalid (`graphcensus.BackfillIndexes`, `TestTheBackfillRefusesToRunWithoutItsIndexes`, `TestTheBackfillRefusesToRunOverAnInvalidIndex`): it prints `backfill-graph-store: refused: the index(es) … are absent or invalid`, then the statements that build each one again by hand, and exits 1, before it writes anything.
The command migrates the database before it runs, so by then each index's version is recorded, and the runner applies a recorded version no more: an index the refusal names went missing or invalid after its migration ran (its down file run by hand, or a concurrent build by hand that failed), and no boot builds it again.
The remedy is the printed statements, run with `psql` one a line, each on its own outside a transaction as `psql`'s default autocommit runs them: a `set search_path` to the schema the tables are in, a `drop index concurrently if exists` of an index that stands invalid (its migration's `create … if not exists` would leave it as it is), and the migration's own `create index concurrently if not exists …`; then run the backfill again.
Without these indexes each event read was a read of `events` whole, and each batch read and sorted every row still naming no node, so the run's time grew with the square of the data: over a seeded database of 12,884 issues, 270,529 document blocks and 64,460 events, the block pass took 43.9 minutes, against 20.7 seconds over a tenth of that.
With them, on one machine and beside a serving build, the block pass took 85.7 s over 270,564 blocks (0.32 ms a block) against 7.2 s over a tenth (0.26 ms), the block-reference pass 0.26 ms a reference against 0.19 ms, and the comment pass 0.65 ms a comment against 0.43 ms, where the build before them took 6.24 ms a block over the full database.
Measured again in one pod against the build before these changes, over the same full database, the whole run took 228 s against 3,249 s: 0.58 ms a block against 5.55 ms, 0.69 ms a block reference against 0.74 ms, and 1.27 ms a comment against 61.0 ms.
Each tuple takes its row's own `created_at` as its time and its row's own `source_seq` as its `legacy_source_seq`, so a backfilled edge is dated and sequenced exactly as the `graph_edges` arm it replaces dates and sequences it.
Once every row of a kind the store can hold names its node, the run reports that kind `complete=true`, which is the moment the arm of `graph_edges` over that kind's table answers nothing.

It then gives every role the census's row side names, in a row now or in an event, and that has no node its node, its page and the page's `part_of` the role, as the publisher writes them for the events it publishes: the publisher writes none for an event it published before it wrote roles, so without this pass every role an older database names is a census difference.
The input is the census's own role row side, so the roles the pass gives a node are exactly the roles the census holds to one; each role's node is caused by the first event that named it, or by the sentinel for a role only a row names, and a role that already holds both nodes is left alone.
The report counts them on its `kind=role` line, and `remaining=` is how many roles the census names still lack a node or a page.

It then writes a live node for every issue, document, ask and message written before its kind's writer wrote one, or created by an earlier build at an address whose node is gone, or whose node names neither a project nor parties, and gives every comment and block node written before a node named its project that project, or its conversation's party.
Each pass walks only the rows its marker does not mark - a node not `gone` naming a project or parties for an issue, a document, an ask and a message, whose rows name no node in a column of their own, and for a document the removal can take such a node whose newest create, removal or backfill statement is the row's own (as the census above reads it), and the node's own `project_key` and `parties` for a comment and a block - and writes the marker in the transaction that states the facts, so a second run writes nothing.
A node that is its row's own and not `gone` is written again keeping the state and the visibility another write gave it, a later release's included, and states only the project or parties it lacks; a node held `gone`, or one another row left, is written as its new row makes it, and comes back `live`.
A batch of documents takes each document's owner lock first - its issue's, or the document's own where no issue owns it - which is the lock a removal of an issue's document takes, and writes only nodes whose document still has the id the batch read.
A document made again at the address, even within the same microsecond, has another id, so a removal or a re-created document that commits while the batch reads leaves no live node behind and no node describing the removed row.
A node the backfill makes is made by its row's own author at its row's own `created_at`; a node the store already holds keeps the `made_at` and `made_by` it has.
The row's author states the node live, and the backfill itself states gone a document's node that stood live for an earlier row; each statement is dated at the row's `created_at` or one microsecond past the newest statement the store holds about the node where that is later, so a read as of a time reads the order the store appended in.
A document's statements are caused by its own `artifact.created` event where the backfill finds one; an issue's, an ask's and a message's, and a document's with no such event, are at the sentinel.
A filled project is stated at the node's own `made_at`, by its `made_by`, under its cause (`graphstore.FillScopes`); and the fill of a block's project takes its document's revision fence first, as every writer of a block's node does.
The report prints a `kind=` line for each of `issue`, `artifact`, `ask`, `message`, `comment_project` and `block_project`; `envoy-dispatch census --store` then reads `missing=0 gone=0 differs=0 unscoped=0` for every project-owned kind, and `orphaned=0` unless an earlier build removed a document whose node this one wrote, which this build's block-index tick states gone during the roll.
A build before this one keeps writing comment and block nodes with no project while it serves, during a roll or after a rollback, and no tick of this build gives those nodes one (the node and tuple store census, above), so the backfill runs a second time once every server runs this build: that run gives the comments and blocks the earlier build wrote meanwhile their project and writes nothing over the rows the first run marked.

A block's parent is the one fact it does not write.
The parent is the nesting of the rendered version, which no column of `document_blocks` holds, and the version's stored markdown cannot give it either, since a paragraph's id is no part of that text; only the server renders the document the ids belong to.
So the run marks each document it touched, and the reconciliation's index pass writes every block's node, its `part_of` tuple and `parent_block_id`, which is that column's one writer, and clears the mark.
The mark is `document_block_versions.store_owed_at`, a column migration `20261116221539` adds and only this release reads or writes, and not the null `version` that `rebuild-refs` sets and every release reads; beside it `store_owed_rule`, which migration `20261120122600` adds, records the marking rule of the build that set it (below).
A process of the release before this one, during a roll or after a rollback, reads a null `version` as its own debt: it indexes the document, writes the rows and states nothing in the store, and the document would be owed nothing again.
It never reads or clears `store_owed_at`, so this release's reconciliation, which lists a document holding it as it lists one whose `version` is null, still reaches the document and states every parent (`TestABackfillWhoseMarkThePreviousReleaseDrainedStillReachesEveryParent`).
The batch that names a document's block nodes writes the mark in its own transaction, so a run stopped after any batch leaves every document of its committed batches marked (`TestABackfillKilledAfterOneBatchLeavesThatBatchsDocumentsOwed`).
So `census --store` reads a difference on every backfilled block until that reconciliation has drained the mark, at twenty documents a tick;
`TestTheBlockParentCensusReachesZeroAfterTheBackfill` is that whole route end to end.

A document that the release before this one edits during a roll, after this build's drain has cleared its mark, carries no mark, and neither does a document that release creates after the drain, the spec of an issue it creates included, nor a comment it writes after the backfill:
that release writes the version's rows and the comment's row with no node, states nothing in the store and never sets `store_owed_at`.
So every block-index tick reads the events after its build's cursor, whether or not another build serves, and marks owed every document an `artifact.version` or `artifact.created` event names, and every document of each issue an `issue.created` event names, whose `document_block_versions.store_version` is not its `version`.
`store_version` is the version whose blocks this build's index pass last stated in the store, and only that pass writes it, so a document this build wrote and indexed is not marked again.
A document the release before indexed after the store stated it, one it created, whose `store_version` is null, and one whose `version` is still owed an index (null) are marked, and so is a version that only drops, moves or rewords a block, which leaves no row naming no node (`TestAVersionThePreviousReleaseWritesThatOnlyDropsABlockReachesTheStore`).
A version event names its document in `payload->>'artifact_id'`, and the event that creates a document carries the whole artifact and names it in `payload->'artifact'->>'id'`.
An issue's create records its spec's version 1 with the `issue.created` event alone, which names the issue in its `issue_key` and no document, so the tick marks every `doc` artifact of that issue, read from `artifacts` by issue key.
The tick also reads `comment.created` and `comment.answered` events, each of which names the comment it stores in `payload->>'id'`, and gives each such comment whose row names no node the backfill's own write for that row, in the tick's transaction: its node, the facts its row projects and who wrote it, with that event as their cause (`TestACommentThePreviousReleaseWritesAfterTheBackfillReachesTheStore`).
That is the backfill's contract applied to the rows the log names: a row that names its node is left alone, so it is no reconcile.
The tick does all of this before it lists the owed documents, so the same tick drains a document it marks when its batch has room.
Because every tick reads its events, which build's ticks come first in each period of the shared block-index lease, and so whether this build ticks while the release before serves at all, decides nothing (`TestAVersionThePreviousReleaseWritesWhileItHoldsTheLeaseReachesTheStore`), and neither does a rollback or a roll forward that stops one build before it starts the other (`TestAVersionThePreviousReleaseWritesWhileThisBuildIsStoppedReachesTheStore`).
The cursor is one row per build commit of `block_index_event_cursors`, a table migration `20261118115645` creates and the previous release never reads, and its `event_id` is the highest event id the build's ticks have read or passed; its `marking_rule` (migration `20261120122600`) is the marking rule of that build.
A build that holds a row starts at its own row, however old, and reads every event since, one page a tick.
A build with no row of its own inserts one at its first tick that reads a proven safe horizon: at the highest `event_id` a row of a build of its own marking rule holds; where no such row exists, at the horizon the newest backfill of its own rule recorded when it began; and where neither exists, at that tick's horizon, so the cursor never starts at the beginning of the log (`TestAVersionThePreviousReleaseWritesBeforeTheNextBuildStartsReachesTheStore`, `TestADocumentThePreviousReleaseCreatesBeforeThisBuildsFirstTickReachesTheStore`, `TestASecondBuildsFirstTickReadsNoEventBelowTheCursorAnotherBuildLeft`).
A build reads no cursor and no horizon of another rule, since that build or that backfill marked what its own rule owes (`TestABuildOfANewerMarkingRuleReadsFromTheBackfillHorizon`, `TestAHigherRuleStartsAtItsOwnHorizonAboveALowerRulesBackfill`, `TestABuildWithOnlyALowerRulesHorizonStartsAtItsSafeHorizon`).
The backfill's horizons are the rows of `graph_backfill_horizon`, which the same migration creates and migration `20261120122600` keys by `marking_rule`: one row for each rule.
Before it reads any row, `backfill-graph-store` takes a mark of the event log, waits until no transaction that can still write an event took its transaction id before the mark (`events.Horizon.WriterFloor`), and records the newest event id the mark saw, at or below which every event was final by then, so every event the run cannot have seen is above it; it prints it as `backfill-graph-store: horizon=<id>`, and each run replaces the row of its own marking rule and leaves every other rule's (`TestABackfillOfALowerMarkingRuleLeavesAHigherRulesHorizon`).
The cursor moves with each tick, so each tick reads only the events since the last one, and nothing scans a whole table.
A tick reads at most 1,000 events, in id order, after the cursor and at or below the safe horizon (`events.Horizon.Safe`), because event ids are not commit order and an uncapped read could pass an event that is still committing.
A full page moves the cursor to the last event it read and brings the next tick 2 s later; otherwise the cursor moves to the horizon, and it never moves past it.
The mark is the backfill's own, set in one statement that takes the documents' `document_block_versions` rows in ascending `artifact_id` order and no owner row.
The tick's transaction takes its cursor row first, then those rows, and only then the comments' nodes, tuples and rows, since every writer under the revision fence takes a document's `document_block_versions` row before any node it writes; the marks, the comments and the cursor's move commit together.
The tick's `dispatch: block index` line carries `events=`, the events it read, `marked=`, the documents it marked, `comments=`, the comments it gave their nodes, and `another_build=`, whether a live process of the registry (`server_processes`) registered a commit other than this process's own (`main.buildCommit`, which `docs.Deps.BuildCommit` carries), which decides nothing of what the tick marks (`TestAVersionThePreviousReleaseWritesAfterTheDrainReachesTheStore`) and decides whether it owes the object pass (below).
The migration's census answers `0`: the two tables are new and hold no row at deploy.

The marking rule versions what a block-index pass and the tick owe: which documents a build marks and which comments its tick writes.
The code declares it once, `refs.BlockIndexMarkingRule`, which is 1, the first rule this code ships, and raises it whenever what a pass owes changes; `TestTheMarkingRuleNamesTheStatementsItMarksWith` pins a digest of the statements that decide it for each value of the rule, so a change to one of them that keeps the rule fails.
Every statement that marks a document writes its build's rule into `store_owed_rule` and keeps the higher of the stored rule and its own where a mark already stands; one that marks only a document holding no mark reads a mark of a lower rule as none and raises it (`TestEveryMarkingStatementKeepsOrRaisesTheRuleAsR13States`).
The column is `not null default 1`: the release before this one and the trigger `document_block_versions_owe` insert rows without naming it, so a mark no later rule wrote is rule 1's.
A pass of rule r lists a document whose mark is of rule r or lower, and one marked by a higher rule only where its `store_version` is null or below its `version`, which is work of its own there; it wins the fence at the version the row stands at only where a mark stands and the same holds; and it clears the mark only where the mark's rule is r or lower, decided in the fence's own statement against the row as it then stands (`TestALowerRulesDrainLeavesAHigherRulesMark`, `TestAHigherRulesPassListsAndClearsALowerRulesMark`, `TestAHigherRulesMarkWrittenDuringALowerRulesPassSurvivesItsStand`).
So a build of rule 1 that drains a document a build of rule 2 marked, during a roll or after a rollback, states the version and leaves the mark for the build of rule 2.
The tick's `owed_documents` and the sizing's backlog count only the documents the build lists (`TestABuildsBacklogCountsOnlyTheDocumentsItLists`).
Migration `20261120122600`'s census answers `0`: each column's constant default is kept in the catalog and rewrites no row, and every row that stands reads rule 1.

A row the release before this one deleted is nothing the run reads.
That release, indexing a version of a document the store has stated, deletes the `document_blocks` row of each block the version drops and the `block_refs` row of each link a block stops holding, and it states no node `gone` and retracts no tuple.
No row is left to read, and a node stated `gone` because its row is missing would be a repair.
What the run reads instead is the two versions the document's own row records: `version`, which that release writes, and `store_version`, the version at which this release's index pass last stated the document's blocks, which the same migration adds and only that pass writes.
A document whose `store_version` is below its `version` is one another release indexed after the store stated it, and the run marks it too.
The reconciliation's index pass over its latest version finds the store last stated the document at a version other than the latest one any release indexed, so it reads what the store still asserts of the document beside the rows and decides from the version's render: a block the store holds live that the version does not hold is stated `gone`, as a block a version drops is, and a link the store asserts that no block of the version holds is retracted (`TestTheBlockAndTheLinkThePreviousReleaseDroppedAreGoneAfterTheBackfill`).
A version of the document that this release writes before the run does the same, in its own index pass.
No release deletes a comment's row: no route of either deletes one, and a document is removed only while no comment points at it, so a comment leaves nothing to state `gone`.

It is no repair.
Its input is each row's own content and the two versions each document's row records: it never reads one side of a projection to write the other, so a row its marker marks is left alone and a kind whose rows disagree with the store is for the census to report.
Two reads of the store's own statements decide no fact and only order what it writes: for a document the removal can take, the cause of its node's newest state statement, its marker (above); and the time of a node's newest statement, which it dates past where the row's `created_at` is no later, so a read of the node as of a time keeps the order the store appended in.
It is safe to run again at any time, after a rollback as well: every pass walks only the rows its marker does not mark - a row that names no node, or for an issue, a document, an ask and a message a row no node at a state but `gone` stands for, or for a document the removal can take a row whose node's live statement is another row's - writes the marker in the transaction that writes its tuples, and reads no marked row, its guards included; a document is marked only while it holds no mark and the store has not stated its latest indexed version; and no release before this one drains the mark.
The pointer pass skips a link whose block's node the store does not hold or holds `gone`, read off `graph_nodes` and not off the block's `document_blocks` row, which is `graph_edges`' own test of the tuple arm: a link stamped against a gone node would answer from neither arm.
So a run interrupted anywhere carries on from where it stopped, and a run over tables whose every row names its node writes no node, no tuple and no node column (`TestASecondBackfillWritesNothingOverMarkedRows`).
It migrates the database first, as the other backfills do, and exits 1 when it skipped a row or left one naming no node.

### The type migrations of the block schema

`20261109051232` seeds the types, and each later change to a type is a migration of its own, which the store applies in this order:
Migration `20261113230000` is the first type change after `20261109051232` seeded the types: it adds `check`'s `ci_check` attribute node and moves every block type to version 4, the version `pmdoc/schema/blocks.json` declared at the time.
Migration `20261115130000` gives each type and attribute node the element versions of the manifest, `since` and `creatable_since`, which reach a store only as a migration.
Migration `20261123080000` adds `plan_task`'s `steps` attribute node and moves every block type to version 5, the version `pmdoc/schema/blocks.json` declared at the time.
It is the first type change written after the store's backfill (`backfill-graph-store`), which the releases from legion-envoy v34.11.0 on may have run over `graph_nodes` and `graph_tuples`, so it writes both tables by bounded writes alone (`boundedWrites`, Pre-deploy census, above): literal rows, and each block type's supertag node by its primary key, to the whole attributes the earlier type migrations left with the version moved (`TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema`).
Migration `20261125125701` adds `check`'s `subject` and `program` attribute nodes.
It sorts below `20261125125703_btree_gin` on purpose: a pending `create extension` takes the census's size exemptions from every later pending migration, and this migration needs them.
Each is read from version 6 and created from version 7.
It moves every block type to version 6, the version `pmdoc/schema/blocks.json` declared at the time.
Like `20261123080000`, it uses bounded writes alone.
Migration `20261127114415` adds `plan_task`'s `parent` attribute node, read from version 7 and created from version 8, and moves every block type to version 7 in the same shape.
It sorts above `20261125125703_btree_gin`, so it needs a store where `btree_gin` is applied already: its release follows the release that first holds `btree_gin`, as that migration's release note requires of every later migration, and `TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema` takes the census of each type migration with the migrations through `btree_gin` applied first.
Migration `20261128205540` adds `plan_task`'s `owner` attribute node, read from version 8 and created from version 9, and moves every block type to version 8.
It requires `btree_gin` to be applied first, as `20261127114415` does.
Migration `20261129030553` requires `20261128205540` to be applied first.
It adds `plan_task`'s `merges` attribute node, read from version 11 and created from version 12, and moves every block type to version 11.
This makes `owner` creatable without changing its node.
Migration `20261129151022` requires `20261129030553` to be applied first.
It also sorts above `20261129073743_pull_request_window_facts`, whose `create sequence` is off the census's keep-on list ([Pre-deploy census](#pre-deploy-census)) and takes the census's size exemptions from every later pending migration, so it needs a store where `20261129073743` is applied already: its release follows `legion-envoy-v35.69.0`, and `TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema` takes its census with the migrations through `20261129073743` applied first.
It makes `decision` and `reading` block types and adds their attribute nodes and `ask`'s `shaped`, each read from version 12 and created from version 13, marks `ask`'s `invalid` `markdown: false`, and moves every block type to version 12 in the same bounded shape.
The attribute nodes of `plan_task`'s `parent`, `owner` and `merges` stay as `20261127114415`, `20261128205540` and `20261129030553` wrote them, so this makes `merges` creatable without changing its node.
Migration `20261201075933` requires `20261129151022` to be applied first.
It adds the typed block `plan_role`, after `reading`, with its `type` and `model` attribute nodes, read from version 13 and created from version 14, and moves every block type from 12 to 13, writing on each type node the attributes `20261129151022` left on it but the version.
It moves `creatable_since` from 13 to 14 on `decision` and `reading` and on the attribute nodes of `decision`'s eight attributes and `ask`'s `shaped`, which `20261129151022` wrote, and leaves their `since` at 12, so a build at version 13 creates none of them: a raise of the version by a change that is not an element's writer sets that element's `creatable_since` to the new version plus one.
It also requires `20261129073743_pull_request_window_facts` to be applied first: that migration's `create sequence` takes the census's size exemptions from every later pending migration, as `btree_gin`'s `create extension` does, so its release, `legion-envoy-v35.69.0`, is applied before this one, and `TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema` takes this migration's census with the migrations through `20261129073743` applied first.
`TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema` runs it over a backfilled store of the release before (`releaseBeforePlanRole` in `supertag_nodes_test.go`), where the census judges it alone among the type migrations numbered through it, and the runner then applies `20261201081635` after it.
Migration `20261201081635` requires `20261201075933` to be applied first, for the order of the versions: it moves every block type from 13 to 14, writing on each type node the attributes `20261201075933` left on it but the version.
It adds `check`'s `ci_repo` attribute node, a string read from version 14 and created from version 15, and moves all eight block types, `plan_role` among them, to version 14 in the same bounded shape.
It moves `creatable_since` from 14 to 15 on `decision`, `reading` and `plan_role` and on the attribute nodes of `decision`'s eight attributes and `ask`'s `shaped`, and leaves their `since` as it was, so a build at version 14 creates none of them, by the same rule: this change writes none of them.
It requires `20261129073743` to be applied first, as `20261201075933` does, so its release follows `legion-envoy-v35.69.0` too.

### The view over the store

Migration `20261109215947_graph_edges_tuples` re-states `graph_edges` with one arm over the current tuples and a `node_kind is null` test on each of the four arms whose relations the store now writes.
The new arm takes, for each `(from_kind, from_id, kind, to_kind, to_id)`, the newest tuple, which is an edge only while that newest one asserts, with `to_kind <> 'value'` so no attribute's value is an edge.
It renders a block's `in_document` as the `part_of` to its document the view has always answered, a block's `mentions` and its pointer kinds, and a comment's `anchored_to` and `owned_by`, the list `refs.TupleKinds` holds and the announcer writes into `server_build_announcements.tuple_kinds`;
the tuple's `at` is the row's `created_at` and its `legacy_source_seq` the row's `source_seq`.
No other kind the store writes is an edge of this view — `authored_by`, `delivered_to`, `held_by`, the alias tuples, `attribute_of`, and a session's or a page's `part_of` — and a `part_of` whose source is a block is left out too, since the view has no block-to-block row and a top-level block would otherwise be rendered twice.

Each row decides which arm answers it: each of the four old arms answers only the rows of its own table whose `node_kind` is null, and the tuple arm answers an edge of those kinds only while the projection row that names it carries its node — the `document_blocks` row of the block for `in_document`, the `block_refs` row of the pair for a pointer or a mention, and the `comments` row of the comment for `anchored_to` and `owned_by`.
One transaction writes both sides of a row — the writer that states a row's tuples names its node on the row — so the view answers each row exactly once, at every point of the backfill and not only at its end, and a row a previous release wrote during a roll, a row written after a rollback and a block past `refs.MaxBlockNodeBytes` each keep their answer from the old arm.
The join is what keeps a rollback whole, since a build of the previous release retracts nothing in the store: a row it deletes leaves its tuple standing and answers from neither arm, and a row it deletes and writes again with no node answers once, from its old arm.
The arm also answers no row for a node whose current `state` is `gone`, the test the backfill's pointer guard takes too, and a pointer a version dropped is retracted in the same statement that deletes its `block_refs` row.
`refs.BacklinkCounts` moves the same four arms the same way, each reading its own table for the rows that name no node and the tuples, through the same join, for the rest, so a count and the list behind it cannot disagree.
A pointer's allowed targets come from the attribute node once the store answers it (`block_pointer_targets`), read as `pmdoc/schemanodes.Read` installs the schema: through the current `attribute_of` tuple and from a live attribute node, so a change to an attribute's `targets` reaches every link of that attribute with no pass over documents nobody edits.
The reads of the `block_refs` rows themselves, a document's links out (`refs.Edges`) and `refs.BlockLinks`, make the same test of a row that names its node (`refs.blockRefListed`), so no reader lists a link another hides; a row that names no node keeps the `to_types` its index copied.
`TestGraphEdgesLosesEveryArmOverAMovedKind` reads the arm list back out of the catalogue and reads the whole view, the previous release's view over the same rows and each arm on its own before the backfill, after it, beside rows a previous release wrote and after a rollback that deletes and rewrites rows, with every backlink count and the store census beside them.

## Stored-order check

`envoy-dispatch stored-order [--artifact <uuid>]... [--since <RFC 3339 time>]` reads, and never writes, whether each document's stored history replays:
folding its `doc_updates` rows in version order must give every row's `content_changed` (measured against the render the rows before it fold to, true when either side does not render) and every version's markdown at its `doc_update_version`, and no row may be stored ahead of one it depends on.
A row after which the fold parks structs is that only when no later row carries what it parked again:
the room stores a peer's edit that arrives ahead of the edit it builds on at once, so a restart keeps it, and the commit that integrates it once that edit arrives stores it again, so the check folds the history a second time without such rows and reports them as `pending` only when that fold differs.
A row still parked when the history ends is counted as `awaiting`, not a mismatch:
the store alone cannot tell an edit whose predecessor has not arrived from a dependency never stored, and a dependency the room held and the store lost also leaves every later version rendering text the fold lacks.
It reads `DATABASE_URL` as the other subcommands do and runs no migration; with no `--artifact` it checks every document.
Each document is read in one repeatable-read transaction, which stays open while the check renders the document at every checked update:
tens of thousands of updates hold one snapshot for minutes, and an open snapshot on the primary holds back vacuum.
On production, pass `--since` or point `DATABASE_URL` at a read replica.

The oldest retained row is the base: compaction folds older history into it and a rebuild seeds the history there, so its own class is not checked and a version recording an update below it is compared with nothing.
Compaction runs on its own, and no setting holds it off:
a resident room's rows fold once 16 of them are older than two minutes or one is older than fifteen minutes, and an hourly sweep folds every document due that rule.
So a version created inside the checked window can record an update a compaction has already folded into the base.
The check counts those versions `versions_compacted` and prints a reason naming the base;
a document's first version, recorded before any row of it was stored, names no update and is skipped as it always was.
A document the counted versions leave with no version compared is `unchecked`, never clean, whatever classes the fold measured, and a document with versions at or above the base is clean only on what it compared.
A history a prune rewrote after the base (a checkpoint standing, a gap, a version past the head or behind an earlier one) is refused.
`--since` folds rows and versions created before that time without checking them, so history an earlier build wrote is not read as this build's:
run it with the start of the window under test, and read `versions_compacted` for how much of that window a compaction folded away.

The check holds only for one renderer: run it from the same commit as the Dispatch whose history it reads.
A version an earlier build rendered (a change to `pmdoc`'s Markdown output) differs from this build's render of the same state.

Output, every line starting `stored-order: `:
one line per document (`<uuid> base=… updates_checked=… updates_skipped=… versions_checked=… versions_skipped=… versions_compacted=… mismatches=…`, with `compacted="<reason>"` for a document whose versions record updates below its base, `awaiting="<reason>"` for one holding rows still parked, and `refused="<reason>"` for a refused document), one line per mismatch (`class update=… stored=… expected=…`, `pending update=… parked_items=… parked_delete_ranges=…`, or `version number=… doc_update_version=… stored_md5=… stored_length=… fold_md5=… fold_length=…`), and last a summary (`documents=… clean=… mismatched=… refused=… failed=… unchecked=…`).
It prints no document text.
A document whose check compared no update and no version, one whose versions inside the window all sit below the base included, is `unchecked`, never clean.
Exit 0 when every document checked is clean, 1 on any mismatch, refusal, read failure, missing `DATABASE_URL`, unchecked document `--artifact` names, or a run that checked no document at all (an empty database included), 2 on a usage error.
So exit 0 always means the check compared something.

`packages/envoy/loadtest/browsertype` is the browser side of a load test this check judges:
it connects peers to documents' rooms as people, each named in the server's identity header (`-identity-header`, `X-Dispatch-User` by default, on a server run with `DISPATCH_IDENTITY=header:X-Dispatch-User` and `DISPATCH_IDENTITY_HEADER_TRUSTED=1`, since a room admits no agent token), and types inside existing paragraphs at a set rate (`browsertype -h` lists its flags).
A paragraph whose text holds a `-protect` value (repeatable) is never edited, so the text a load generator's own writes quote stays as it wrote it.

## Reference graph

Mentions (`dispatch://` references, and dashboard URLs at an address of the server's: `DISPATCH_SERVER_URL`, a served address or a former address) in document versions, ask questions, comment bodies, and issue messages are indexed into `refs` on every write;
migration `0032_refs_provenance` gives each edge a `kind`, `created_at`, and `source_seq` (the `events.id` that introduced it), and creates the `graph_edges` view, which unions those mentions with the structural relations already stored on the node tables (`child_of`, `attached_to`, `anchored_to`, `owned_by`, `replies_to`, `followed_by`).
A tab of an issue that is a view of the issue, as the dashboard's pages file (`packages/contracts/src/dashboard-pages.json`, which the server embeds as the copy `internal/dispatch/text/dashboard-pages.json`) names them, is a mention of the issue: its page (`/issues/<KEY>/activity`) and its reference (`dispatch://<KEY>/activity`, and `dispatch://<KEY>/log` for the Conversation tab) are each an edge to the issue, and a document's page by the singular `/issues/<KEY>/artifact/<slug>` names the document as the plural does.
The name of a typed block's `block[]` attribute is an edge kind too:
each block the attribute points at is an edge of that kind from the typed block (migration `20261101144855`, Database migrations above).
`GET /api/v1/references?to=<ref>` lists everything that points at a node and `?from=<ref>` everything it points to, cross-project.
A row whose other end is a node kind the running build does not know (a newer build's, read during a rolling deploy) is left out of every list and every count that build serves (`nodeRegistry`, `refs/graph.go`, names the kinds it knows).
The migration refuses to run when an ask or comment anchor carries a non-uuid `artifact_id`.

Each block of a document is a node of the graph too (migration `0121`).
Its reference is the document's with `#b-` and the block's id, percent-encoded as `encodeBlockId` (`@legion/contracts`) writes it:
`dispatch://KEY/spec#b-<id>`, `dispatch://KEY/artifact/<slug>#b-<id>` or `dispatch://PROJECT/artifact/<slug>#b-<id>`.
Text cites a block only while its id holds at most 256 bytes decoded (`text.MaxBlockIDBytes`), and any node only while its target id, the id its edge is stored under (`text.TargetID`:
an issue's key, a document's `<KEY or PROJECT>/<slug>`, a document block's `<KEY or PROJECT>/<slug>#<id>`, a comment's or message's block's or an ask's part's `<item kind>/<item id>#<id>` (`ask/<ask uuid>#<part id>`), an ask's, a comment's or a message's id), holds at most 2048 bytes (`text.MaxTargetBytes`), since `refs` and `block_refs` hold it in B-tree keys and neither a slug nor an item id has a bound of its own:
text citing past either is written with no edge.
The bounds decide only what the graph indexes.
Every write is taken whatever the length of a block id it names (a seeded spec, an upload, an `insert`, a rebuild, an accepted suggestion, a browser's edit);
a block carrying an id past 256 bytes is no node, and the server logs a warning naming the document, the longest id's length and the bound, and writes the version.
A route reads the reference it is given whatever its length (`text.ParseRef`):
`?to=`, `?from=` and `GET /api/v1/block-links` read a node of any name, and a block whose id is past 256 bytes is `404 NOT_FOUND`, no node.
An ask block and an anchor in a block are written under an id of any length (migrations `0127` and `0128`, Database migrations above).
A mention written inside a block starts at the innermost block holding it, so `?to=` a cited node names that block, whose `document` is the citing document;
a document's own read also lists the links at its blocks, each edge naming its block as `block`, and `?kind=part_of` on a document lists each of its current blocks.
A block reference pinned to a version of its document, `#b-<id>@v<N>` with N at most 9223372036854775807, reads the block as that version held it:
the node's `pin` carries the block's text at `N` and says whether the block is `unchanged`, `changed` or `removed` since.
`GET /api/v1/block-links?from=<document>&to=<document>` lists the links from the blocks of one document to the blocks of another.
A typed block's `block[]` attribute holds canonical block references joined by one space, and its `targets` limit the types of the blocks it points at:
an agent's or API write introducing a pointer to an existing block of another type is refused, a browser's write never is, and every block-aware read lists a pointer's edge only while its target has an allowed type, so retyping the target hides or shows it.
Text stored before the release, and text an earlier build writes during the roll, is indexed by the server's block-index reconciliation (lease `block-index`), with no command run.

A comment and a message are blocks too (migrations `0142`-`0144`).
The server splits a body into its top-level blocks as the document parser reads them, each block the text as its author wrote it (a body the parser refuses, such as one holding block HTML, splits at blank lines into blocks of type `text`;
a body of only whitespace has none), and names them `b1`, `b2`, …, never minting a number twice in one item.
A block's reference is its item's with `#b-` and the id:
`dispatch://KEY/comment/<id>#b-<id>`, `dispatch://PROJECT/artifact/<slug>/comment/<id>#b-<id>` or `dispatch://KEY/message/<id>#b-<id>`, and a comment's or message's dashboard page with a `#b-` fragment names it too.
Its graph node is kind `block`, id `comment/<uuid>#<id>` or `message/<uuid>#<id>`, whose `parent` is the comment or message;
`graph_edges` stores it under the kinds `comment_block` and `message_block`, which a build without item blocks skips as unknown kinds.
A mention in a comment or issue message starts at the block holding it, so `?to=` a cited node names that block and counts each citing block once;
a comment's or message's own read lists the links at its blocks, each naming its block as `block`.
A direct message writes no mention.
An edit of a comment keeps each block's id:
with the ids the dashboard editor carried (`blocks` and `base_revision` on `PATCH /api/v1/comments/{id}`), a block keeps the id whose span starts in it, so a moved, reworded, split (the part holding the start), joined (the first) or restored block keeps it;
without them, or against a revision another save replaced, ids follow the text.
Each indexed edit of a comment is a revision, and a comment block reference pinned to revision N, `#b-<id>@v<N>`, reads the block as N held it, with `pin` saying `unchanged`, `changed` or `removed` since;
a message numbers no revisions, so nothing holds its blocks as an earlier reading left them and a message block takes no pin (`400 INVALID_REFERENCE` on a route, no reference in text).
A reply names the block it answers with `reply_to_block` (a comment) or `in_reply_to_block` (a message), a `replies_to` edge to that block, and every comment and message a route or event returns carries `reply_block`, `null` when it names none.
`GET /api/v1/comments/{id}/blocks` and `GET /api/v1/messages/{id}/blocks` list an item's current blocks.
A comment or message an earlier build writes during the roll, or after a rollback, is owed its blocks (`owed_at`, set by the triggers of `0143` and `0144`), which the same block-index reconciliation indexes, at most 200 a tick, with no command run.

An ask's parts are blocks too (migrations `20261101143211` and `20261101143212`):
its question, each of its options and its current answer, in that order (`refs.AskParts`), each a text of its own rather than a span of one body, since an ask has no body
— the question as the row holds it, an option as `<label> — <description>` or its label alone, and the answer as the one line an `ask.answered` summary renders it.
What identifies a part is its type and its text, and for the answer part its answerer, so the same answer from another person is a part of its own (`askAnswerPart`).
Parts are named `b1`, `b2`, … as an item's blocks are, and an edit keeps each id the same way, except that an answer is replaced rather than reworded:
`itemblocks.Align` takes the types a new block replaces instead of rewording as an argument of its own, which every caller fills, and the ask's index passes the answer part's (`refs.AskAnswerPart`), where a comment's and a message's pass none.
A later answer is a new part, so a reference to the answer it replaced reads `removed` where one to a reworded option reads `changed`.
A part's reference is the ask's with `#b-` and the id:
`dispatch://KEY/ask/<id>#b-<part>` or `dispatch://PROJECT/artifact/<slug>/ask/<id>#b-<part>`, and an ask's dashboard page with a `#b-` fragment names it too;
pinned, `#b-<part>@v<N>` names a revision of the ask's parts, as a comment's block pins a revision of the comment, and reads the part as that revision held it.
Its graph node is kind `block`, id `ask/<ask uuid>#<part id>`, whose `parent` is the ask;
`graph_edges` stores it under the kind `ask_block`, which a build without ask parts skips as an unknown kind.
An ask's detail read, its owner's ask list, the Inbox and the ask payloads the events route serves carry the part id of each option and of the answer, with the ask's `revision`, the number a pin names (`attachAskPartIDs`);
a write's own response carries neither, nor does an ask the index has not reached, whose revision reads 0.
An ask's own read lists the edges at its parts, each naming its part as `block`, and leaves out both its `replies_to` edges, its clarification thread, and its parts' `part_of` edges unless `?kind=` names them (`refs.AskBacklinkExclusions`).
A reply names a part of an ask only when its request names the ask, `ask_id` with `reply_to_block`:
a reply to a comment names a block of that comment, whether or not the comment's thread hangs under an ask, and so does the delivery callback `POST /api/v1/comments/{id}/reply`.
A reference to a part no current revision of the ask holds is `404 NOT_FOUND` `no part "<part>" in ask <id>`.
An ask any build writes is owed a part index (`20261101143212`'s trigger on `asks`), which the same block-index reconciliation drains.

```bash
DATABASE_URL=postgres://... envoy-dispatch rebuild-refs
```

reparses every source and reconciles the index with the text (surviving edges keep their provenance, edges of deleted sources are removed), marks every document owed a block index and every comment, message and ask owed a block index of its own blocks, an ask's parts included, which the server's block-index reconciliation then indexes, and prints `rebuild-refs: documents=N asks=N comments=N messages=N orphans=N edges=N blocks_owed=N items_owed=N`, `blocks_owed` being the documents it marked and `items_owed` the comments, messages and asks.
It reads `DISPATCH_SERVER_URL`, or `dispatch.serverUrl` in `envoy.json`, the same way the server does and refuses an empty value:
dashboard-URL mentions are recognised only against it and the addresses beside it, so an empty URL would drop them all.
It reads `DISPATCH_SERVED_ORIGINS` and `DISPATCH_FORMER_ORIGINS` too, and refuses before it opens the database what the server refuses at its start (`rebuildRefsOrigins`), so a link at a served or a former address keeps its edge.

A picture in a message, comment, reply, ask question, answer or resolution reason is CommonMark's image syntax whose address is the picture's own Dispatch reference, versioned:
`![<file name>](dispatch://<owner>/artifact/<slug>@v<N>)`, where the owner is an issue key, a project key, or `agent/<session id>` for an agent's conversation.
The reference inside is indexed as any mention is.
An agent's conversation's file is `dispatch://agent/<session id>/artifact/<slug>[@vN]`, the session id as written, and its dashboard page `/agents/<session id>/artifacts/<slug>[?v=N]` names the same artifact;
a session id holding a `/`, `?`, `#` or whitespace names nothing.
`graph_edges` has no structural edge for such a file (no `attached_to`, since it belongs to no issue):
it appears in the graph through the mentions that cite it.

Every node the graph reads carries six facts, whatever its kind:
`made_by` and `made_at` (who made it and when), `changed_by` and `changed_at` (who last changed its own text or fields and when, its maker while nothing has changed it since), `parent` (`{kind, id, ref?}`, the node it belongs to, `id` that node's own id) and `parent_version` (the version of that parent it belongs to:
for a document's block its changed version, for a comment's block its changed revision;
for an ask or comment written on a document the version its anchor names, for a block ask the version that first held its block, for an approval request the version it named when it opened, else the version current when it was written).
A reply that names a block is part of that block.
A fact Dispatch never recorded is `[]` for an actor list and `null` otherwise:
a component's makers are never recorded and its times only from this release on, a document block's maker, and a block ask's version, are known only when the block is in the document's first version or Dispatch indexed the version before the one that first held it, and a comment block's making time is not known for a block found at the first indexing of a comment already edited by then (each kind's loader, which `nodeRegistry` in `refs/visibility.go` names, reads its sources).
A session's facts are the ones its row in the node and tuple store records: its maker and its making time, with `changed_by` and `changed_at` equal to them, since the store records no later change, and no parent (`loadStoreNodes`, `refs/graph.go`).
Migrations `0130`-`0134` (Database migrations above) add what the facts read:
the version current when an unanchored comment or ask is written on a document, recorded at insert and filled for the rows already stored, and `component_facts`, which every import keeps.
`dispatch read` prints the facts of the node it reads on a `Node:` line, before `Referenced by:`.

## Search

Migration 0010 added stored generated `search` columns.
Migrations `0057`–`0061` made them plain columns that a `BEFORE INSERT OR UPDATE` trigger per table fills (`issues_search`, `artifact_versions_search`, `comments_search`, `asks_search`, `messages_search`), so no application code writes or refreshes a search vector.
Every indexed text, headline, and duplicate-title comparison passes through `search_text` (0056), which puts a space after every sixteenth underscore-joined segment.
A document's markdown, and so an issue's spec, passes through `search_document_text` (`20261121060636`), which removes the ask blocks and then applies `search_text`:
removed after it, a block between two runs joined them into one run that nothing broke, which the text-search parser read again from each letter, so 41,000 bytes of `a_` runs between ask blocks took 5 s per vector.
The document and issue triggers, the related-item check and the duplicate check each call it, so the text each compares with a stored vector is built as every vector written since that migration was.
A query is not normalised and is limited to 1,000 characters.
`websearch_to_tsquery` ANDs a person's words, so a question of theirs answers nothing as soon as one of its words is in no item at all.
That AND is what every search runs, whatever the question's length, and a question it answers is answered from it and nothing else.
Only a question it answers nothing at all for is searched a second time, for the `searchBroadenWords` (5) rarest words of the question ORed, each stemmed by the same `websearch_to_tsquery`, the words the question excludes ANDed onto them so that a `-word` still leaves its rows out (`searchRarestWords`).
Rarest is the document frequency the project's own term statistics hold (`search_term_stats`, the counts the related-item check weighs its terms by: `relatedCoordinationRank`), and a word those statistics do not know is kept only once the words they do know are spent.
The bound is what keeps that second search a search:
ORing all thirty of one ask's own words matched about 43,000 items of a corpus of 79,555, where the AND of them matched the one ask the question was written from, and with each leg read `contracts.SearchKindDepth` deep that ask left the page altogether.
`ts_rank_cd` ranks what either search matched, which puts a row holding all of the words first.
The operator forms a person writes — a `"phrase"`, an `OR`, a `-word` — are `websearch_to_tsquery`'s own reading throughout, and the answer names the ones it read (`query.operators`, `contracts.SearchOperator*`) and whether that second search is what answered (`query.broadened`).

Three filters narrow every leg of a search beside `project`, each in the arm itself rather than over the page, so a filtered search reads its own matches as deep as any other search reads (`searchRowFilters`):
`status` is the status of the issue a row belongs to, and a row whose kind has no issue — a project document, and a comment or ask on one — matches no status at all;
`author` is the actor that wrote the item the row names, matched on its id (a person's login or a session's id), an issue's and a document's being their creator;
and `updated_since` (RFC 3339) is when the item itself was last written, not when anything on its issue moved, since an issue's `updated_at` moves whenever anything on it does.
The answer carries the filters it applied (`filters`), as it carries how it read the words.

A search carrying `number_project`, `status`, `author`, `updated_since` or `keywords_only` is sent to `GET /api/v1/search/results`, which answers exactly what `GET /api/v1/search` answers and is served by the same handler.
It has a path of its own because a build released before those members answers it `404 no route`, where it answers `GET /api/v1/search` with the members dropped: unnarrowed rows under the filters a person chose, which is the wrong answer rather than a refusal, and the two builds of a rolling release serve at once.
`GET /api/v1/search` still reads all nine, so a page served by an earlier release that sends a filter there is still answered narrowed; what moved is the declared contract, and so every generated client, which offers the five on the results route alone.

Search covers issue titles, the latest settled document text, comments, asks (questions, option labels and descriptions, free-text answers and the options an answer chose), and messages.
An issue's own vector carries its key and its title at weight `A`, as `0088` left them, and the markdown of the latest version of its primary document at weight `C` (`20261105145242`), so an issue whose title holds none of its spec's words is still found by them, and below every issue whose key or title holds them:
`ts_rank_cd`, which ranks every keyword arm, scores `A` at 1.0 and `C` at 0.2.
The spec is read as the document arm reads that same document, through `search_document_text`, and a new version of it re-indexes its issue through `20261105145243`'s trigger on `artifact_versions`, as `0140`'s queues the issue's embedding.
An ask hit's excerpt is cut from that same indexed text (the question, then `ask_search_suffix`), never from the options' raw JSON, and the hit carries `ask`, where the ask stands when the search ran:
`open`, `answered` with its latest answer, or `resolved` with its resolution and, when anyone answered it, the last answer it had, which for an ask that document settlement retracted while it was answered is read from its `ask.answered` events, since its row keeps none.
Live document text takes up to the 2 s settle delay to appear in search results.

Every trigger builds its vector with `search_vector` (0087; the issues trigger's through `issue_search_vector`, `20261105145242`, which bounds the key, the title and the spec joined and cuts the spec's half alone).
Postgres holds at most 1,048,575 bytes of lexemes and positions in one vector.
Prose stays far below that, since its words repeat, but text of words no two alike passes it well inside a document's 1 MiB:
about 700 KB of `w000001 w000002 …`, or 475 KB of UUIDs.
`search_vector` indexes a text whole when its vector fits, and otherwise the longest of its first half, quarter, eighth, … that fits, cut between two words, so keyword search finds such a document, comment, ask or message by the whole words in that opening part and not by the words after it;
a text with no whitespace before the cut is found by none of its own.
An issue's key is always indexed whole.
Meaning search, where an embedder is configured (below), ranks by the embedding of a window of neighbouring blocks, not by the text's search vector, so it can still return such a text for a query whose words the vector does not hold, and it names the block of the window that ranks highest for the query (`block_id` on the hit).

**A search at a past time reads the keyword table.**
`search_text_versions` (migration `20261120021308`, Database migrations above) holds one row for each version of the text that keyword search reads.
For an issue it is the title, with the version of the primary document that the issue held.
For a comment or an issue message it is the body, and for an ask it is the question, a space and `ask_search_suffix` of its options and answer.
A version starts at the event that changed that text, and an event that changes no searchable text starts no version.
An edit of a comment or an issue message starts a version of its new body, and a delete of one starts a version of the empty body.
Where an event cut a post's body, the fill reads the whole body from the post's present row, else from its body history (`post_body_history`), the body the next edit or delete kept, else from a comment's first blocks.
The functions that make the item's own `search` column make the vector of each version, so the vector of an item unchanged since its version started equals that column.
The keyword fill writes the rows from the event log while Dispatch serves (Background loops, above); after a fill of an earlier rules version wrote during a roll, it reads again what that version passed over or decided otherwise (Database migrations, above).
`store.TextVersionsAt(ctx, cut)` answers `store.TextVersions`, the relation of the version of each item that held at the cut.
A statement joins it as `from <SQL()> v` and matches, ranks and cuts snippets in itself, as the arms of the present search do over the items' own tables.
`TextVersionsAt` refuses a cut that the fill has not reached with `*store.TextVersionsNotReachedError`, which names the reach (`internal/dispatch/store/README.md`).
The relation's `deleted_at` is the post's own delete mark on every version of a deleted comment or message, at every cut, so a reader gives no deleted post's words, and a search at a cut finds no post deleted after the cut.
`GET /api/v1/search` and `GET /api/v1/search/results` search at a past time through the relation (Reads at a past time, below).

**The search table holds every searchable item, and nothing reads it yet.**
`search_items` (migration `20261201082431`) holds one row for each item the five keyword arms search: every issue, every document of kind `doc` whose latest version holds markdown, every comment, every ask and every message on an issue.
A row holds the item's kind and id, its project, its issue, its author, its own written time, the node `refs.VisibleEnd` reads for the item (a document's by its `ref_key`), its name, its text, made by the functions that make the kind's `search` column, and its vector, the vector today's arm of its kind matches, copied as it stands: an issue's, a comment's, an ask's and a message's is the item's own `search` column, and a document's is its `document_search` vector, so a document's name and slug are in its text and its name and not in its vector.
The name is an issue's key and title, joined by `store.SearchNameOfIssue`, or a document's name and slug, joined by `store.SearchNameOfDocument`, which leaves the name's extension out of the name and off the end of the slug and drops the slug's words where they are the name's; both put their words through `store.SearchNameWords`, which writes them in lower case and reads each `-`, `_` and `.` as a space, so `infra-controller.md` and `Infra_Controller` are the one name `infra controller`.
It holds no issue status, no `updated_at` and nothing of who may see an item, so a change of either writes nothing to it.
No person's write writes it: the triggers of migration `20261201082432` write at most one row of `search_items_queue` inside the write (none for a message on no issue, which no arm searches), and the worker writes the item's row from the live tables within a second or two (Background loops, above).
The fill writes the rows of the items stored before those triggers, once, and records itself done in `search_items_fill`; a database with no searchable item at `20261201082431` reads done from the migration.
No route reads the table in this release: a later release builds its indexes on the filled table and moves the keyword arms onto it.

Meaning search embeds with Cohere Embed v4 at the place `DISPATCH_EMBEDDER` names:
AWS Bedrock (`bedrock`, the default, on the AWS SDK's own region and credentials) or Azure AI Foundry (`azure`, the `DISPATCH_AZURE_*` settings, with the deployment's API key or a keyless sign-in that exchanges a federated token with Microsoft Entra).
Bedrock with no AWS region logs `dispatch: meaning search
unavailable` and leaves meaning search off;
then, and whenever the query's embedding fails, a search answers by keyword alone with `degraded: embedder_unavailable`.
A local harness embeds without a model service:
`DISPATCH_DEV_EMBEDDER=1`, which the server reads only beside `DISPATCH_DEV_SIGNIN=1`, hashes a text's words into a vector in the process (`embed/dev.go`), so two texts rank near each other by the words they share and nothing else.
Each vector records its embedder's identity in `embeddings.model`, `us.cohere.embed-v4:0` on Bedrock and `azure:<endpoint host>/<deployment>` on Azure, and search compares a query vector only with stored vectors of its own identity.
An issue's write enqueues its text through its table's trigger (0073, as 0140 replaced it) in the same transaction.
Every other kind is embedded in windows of its blocks, written through `embeddings_enqueue_window`, which also deletes the owner's windows the new set does not name.
No write writes them: a document's version write and a comment's, a message's or an ask's own write record the blocks and mark their owner owed its windows in the same transaction, and the block-index tick's window arm writes them within a tick, in a transaction of its own.
So a write holds its owner's lock for its own rows alone, and a comment's and a document's windows, and so their meaning-search hits, appear one reconciliation tick after the write rather than within it (INFRA-988).
A window holds at most 1,200 characters of block text, a heading starts a new one, and its text is the context that gives those blocks their meaning - the document's title and the heading above, the issue's title for a comment or a message, the question for an ask's part - and then the blocks themselves, so a passage at the end of a long document carries a vector of its own.
The block-index tick (Background loops, above) writes the windows of every owner whose blocks a write recorded since it last windowed it, gives windows to every owner that holds blocks and no window of them, and, once an owner's window carries a vector of its current text, deletes that owner's whole-text embeddings row.
An issue's text is its title and its spec, the latest version of its primary document (its title alone while that is blank), and a new version of the spec queues the issue again through `0140`'s trigger on `artifact_versions`, so meaning search, and the related-item check below, find an issue with a terse title by what its spec says.
The server also runs a coverage pass (`embedqueue.Cover`) once when it starts, so a deployment runs nothing by hand to embed what it already holds:
the pass adds a row for every searchable issue that has none (one written before the trigger existed, or with it off, as a restore or a replication writes), points a row whose issue's text changed with the trigger off at the current text, records, for every issue whose row then holds its current text, the inputs that text was built from (`recordIssueSources`), takes every vector another identity made out of the index and queues its item again, gives a row that died under another identity this identity's attempts once, and settles a dead row whose text has nothing to embed (empty or only white space) with no vector, as the queue settles a pending one.
The window kinds take those last three steps alone:
which windows exist is the block index's to say, so a row the pass invented would be embedded for ever at a text no reader can reach.
The two steps that act on another identity's rows wait until the configured embedder has answered:
an embedding this process's queue made has succeeded, or, when none has yet and such rows exist, the pass embeds a short fixed canary text and it succeeds.
Until then the pass leaves those vectors and dead rows as they are and logs one WARN naming the identity, the canary's error and how many of each it left, so a misnamed Azure deployment (which answers `404 DeploymentNotFound`) or a refused credential drops nothing, and a throttled canary waits too;
a pass with no such rows calls the embedder not at all.
After the boot pass those two steps run again, and so does the step that records issues' inputs (Background loops, above):
at once when this process's queue first embeds successfully after the pass skipped the two, and every `identityRecheckInterval` (10 minutes, plus up to a tenth again) for as long as the process runs, a canary first when the queue has not proved the embedder.
The rest of the pass runs again only at the next start:
a live write enqueues its own text through its trigger or through the block-index tick that windows its blocks, and what is written with the trigger off waits for that start.
Each step is a statement of at most 500 rows in its own short transaction, repeated until it changes nothing, and is safe beside a live write and beside another process's pass, so the pass takes no lease.
`GET /api/v1/search/coverage` reports what that leaves:
the identity, its place and model (all three null with no embedder), and in total and per kind the searchable items, how many carry a current vector of that identity, how many lack one, how many failed for good, and how long the oldest lacking item has waited.
The same report names, under `not_indexed`, every kind of node neither leg of search holds a row of — a component, a session, a document version, a result and a handoff — each with how many of it the database holds, read from the table that holds it.
A kind nothing indexes is named rather than left out, so a reader cannot read it as a kind that is covered with nothing left to embed; it carries no current, lacking or failed count, and it is in no total.
The report reads counts the writes keep, never the rows it counts, so what one call reads does not grow with the corpus (migration `20261124011834_search_coverage_counts`, `embedqueue`'s `coverageRead`).
A count is kept for each class, a kind with a model, whether its items are matched (embedded at their current text) and whether they are dead.
`search_coverage_counts` holds the base, and each write statement on `embeddings`, `issues`, `artifacts`, `artifact_versions`, `components`, `check_results` or `handoffs` inserts, through its table's triggers and in its own transaction, one row into `search_coverage_deltas` for each class it moved, never a counter row that every write would update.
An issue's class is read from its state row in `search_coverage_issues`, which the triggers refresh when a write changes the issue's title or `created_at`, its primary document, its spec or what its embeddings row says of a vector;
a queue claim, which moves `next_attempt_at` alone, refreshes nothing.
The report sums the base and the delta rows not yet folded in one statement, so every number reads one snapshot, and reads each covered kind's oldest lacking age as the first entry of an index:
for a window kind, of `embeddings_window_unembedded_since` (a row with no vector of its current text) and of `embeddings_window_embedded_since` (a row embedded at its current text, under each model other than the identity's that the kind's counts name, and under none);
for the issue, of the state rows' two partial indexes.
The session count is `route_roster`'s one row.
It reads at most 100,001 delta rows: with more than 100,000 not yet folded it answers `503 SEARCH_COVERAGE_FOLD_BEHIND` rather than read more.

The counts loop (`embedqueue.RunCounts`) keeps the base.
The server starts it at every start, with an embedder or with none, since the counts follow every write whatever embeds, and it takes and writes nothing until the server listens, so no start waits for a count.
Where no fill has ended since the migration (`search_coverage_filled` holds no row), its first run is the fill:
the recount over counts that hold nothing yet, which records that it ended in the transaction of its last group's count, so a fill that a stop cuts off leaves the counts not filled and the next start fills again.
Until a fill ends, the route answers `503 SEARCH_COVERAGE_NOT_FILLED` ("the search coverage counts are not filled yet; try again later").
A fill that fails, or that runs past its own timeout (`coverageFillTimeout`), is logged at ERROR (`dispatch embedqueue: coverage counts fill failed; it runs again later`) and runs again after a capped exponential backoff with full jitter:
each wait is a random time between 0 and its bound, the first bound 10 s, each later one twice the one before, none past 10 minutes.
A start whose counts were filled already recounts at once instead.
Then the fold runs every 10 s, plus a jitter of up to 1 s:
one statement deletes every delta row its snapshot sees and adds their sums to the base, so a delta row of a write that has not committed at that snapshot stays for the next fold.
The recount counts every class from its rows again, so a write that fired no trigger, one made with its table's triggers disabled or under `session_replication_role = replica`, is in the counts after the next recount, within 11 minutes of the write.
It counts group by group, the issue (after it refreshes each issue's state row whose inputs changed), the window kinds, and each not-indexed kind a count keeps, each in one statement that counts the group's rows, replaces the group's base and deletes the group's delta rows it saw, all at one snapshot;
so a write that commits while it runs keeps its delta row for the next fold, and the recount loses and doubles nothing.
The whole recount runs under one deadline, `coverageRecountTimeout`, and starts at most 11 minutes less one recount after the one before.
The fold and the recount take turns on one advisory lock, which each takes inside its own transaction.
A failed fold is logged at ERROR and runs again at the next period;
a failed recount is logged at ERROR and runs again after the fill's backoff.
The log names the fill's start and its end with its length (`coverage counts fill started`, `coverage counts filled`, `elapsed_ms`), and each recount's (`coverage counts recount started`, `coverage counts recounted`).

The recount's window statement (`embedqueue`'s `windowClasses`), the one statement of the counts that reads every window row, tests no window's text:
it reads the window rows through the two window indexes, whose predicates hold the test that leaves out a text with nothing to embed, so Postgres runs that test at each write of a row rather than at each read.
Both predicates test the kind by a regex that matches the window kinds alone (`kind ~ '^(document_block|comment_block|message_block|ask_part)$'`), not by `kind in (...)`:
a list of kinds is a condition that other indexes of `embeddings` read (`embeddings_pkey`, `embeddings_kind_project`, `embeddings_window_owner`), and no btree index reads that regex.
The statement's condition is the two predicates joined by OR, which no single window index answers, so Postgres reads the pair by one bitmap heap scan over a BitmapOr of both indexes:
it reads each heap page that holds a window once, whatever the visibility map holds, and runs the blank test on no window.
It groups its rows by the kind's position in the list of window kinds rather than by `kind`, so no index's order is of use to it either.
The recount's transaction for the window kinds, and the report's, set `enable_seqscan = off`, `enable_sort = off`, `max_parallel_workers_per_gather = 0`, `jit = off` and `work_mem = '128MB'` before the statement (`embedqueue`'s `planCoverage`), and read no statistics to decide anything:
with sequential scans off, that bitmap is the only way left to read the window rows, so the plan does not rest on the planner's estimates, which are wrong for this table (both predicates compare `embedded_hash` with `content_hash`, which the planner cannot estimate);
its cost is every entry of both indexes and each heap page that holds a window once, whatever the visibility map holds, whatever the statistics record and whatever share of the windows is embedded, as after an embedder change drops every vector;
the larger `work_mem` keeps the bitmap exact, so no page is checked against the predicates' regex again;
and the other three settings take the planner's remaining choices by estimate, a sort, parallel workers and JIT, away from it.
Index scans stay on: they are the report's probes, each of which reads the first entry of the one index whose predicate and keys its condition names.
`packages/envoy/scripts/coverage-scale.sh` times the fill and the recount at production's size and a larger scale, the recount in six states of `embeddings`: freshly vacuumed, a third of its pages written since and analyzed, every page written since and analyzed, every page written since while the statistics still record about half of them all-visible, and after an embedder change has dropped every vector, first with those statistics and then analyzed.
The refresh of an issue's state row judges its vector against the inputs the pass last recorded for it in `embedding_issue_sources` (the id and row version of the latest version of its primary document, its row's `content_hash` and its title):
where they are still the issue's own, its text is the one its row's `content_hash` is the hash of, and only an issue whose inputs changed since they were recorded, or that has none recorded, has its text built and hashed, as the pass builds it (an issue whose title is empty, or starts with white space or with anything but printable ASCII, also builds its text, to test whether it has anything to embed).
So an issue edited since the record step last ran costs its refresh time, not a wrong count (`embedqueue`'s `issueSource` names the one theoretical exception).
The record step writes `embedding_issue_sources` alone, never a row of `embeddings`, and records an issue only where its row holds the hash of its current text, so an issue whose row is stale is hashed by its refresh until a boot pass repairs the row and, after the repair, records it.

The report's statement runs in a read-only transaction under a `statement_timeout` of 10 s:
past it the statement counts nothing and the route answers `503 SEARCH_COVERAGE_TIMEOUT`, to be asked again later.
The bound is the database's own so that it ends the statement while its caller still waits (the coverage probe gives up at 30 s), which then gets that answer rather than a cut connection and a `500`;
and it holds where the caller's own cancel cannot arrive: pgx answers a caller's context that ends mid-statement by sending Postgres a CancelRequest, which needs a connection of its own, and a saturated server may refuse one.
The boot pass reads the same report, under the same bound, for its closing log line;
a report that finds the counts not filled yet while the process still runs, as the first start after their migration does since the fill starts only once the server listens, is logged at INFO (`dispatch embedqueue: coverage pass; the search coverage counts are not filled yet, so it reports no coverage`, with what the pass changed),
and one that fails there for any other reason, past its bound among them, is logged at WARN (`dispatch embedqueue: coverage pass report failed`, with what the pass changed);
either way the pass returns, since every step before it is done, rather than failing and running again whole every `identityRecheckInterval`.
The `backfill-embeddings` subcommand, which did the pass's first job by hand, is gone, with its checkpoint table (0119).

One embedder identity is active at a time, the one row of `embedder_active` (migration `20261101030538_embedder_active`, `internal/dispatch/embedqueue/active.go`).
Each process registers its embedder's identity in `server_processes` (`embedder_identity`), and the active identity stays active while any live process carries it, so a restart or a roll of the processes that carry it keeps it.
When no live process carries it, the identity of the earliest-started live process that carries one becomes active (a compare-and-set, logged at INFO with both identities);
with none, the identity of the process that looks, and with no row yet, the first process to look records its own.
Only a process whose identity is active drops other identities' vectors, re-admits rows dead under another identity, embeds queue rows and reserves tokens;
any other process leaves every row as it is, and its coverage pass logs `identityStepsSkipped=true` with the `activeIdentity`.
Its meaning search embeds the query with its own identity and finds no vector of it, so it answers with its text matches only, not degraded and not an error, and its coverage route counts for its own identity.
Two processes reserving with different token ceilings take no more than one process with the larger ceiling would.

Moving a deployment to another place or Azure deployment is a release like any other.
While both builds serve, the processes of the old identity keep it active and embed, and the processes of the new one answer meaning search by text alone.
Once the last process of the old identity has left the registry, the new identity becomes active:
its pass drops every vector the old identity made, and search finds by meaning only what the new identity has embedded, and the coverage route counts the rest as lacking, until the pass and the queue have re-embedded it at the place's background pace;
a new place that cannot embed leaves the old vectors in the database, unused by search, until it can.
A model change on Azure takes a new deployment name, since the identity names the deployment, not the model behind it.

Every match is ranked on one list across the kinds, by one score, rather than on a list of its own merged with the others by the position it holds there.
Each leg contributes its own score — the keyword leg's `ts_rank_cd` with length normalisation (flag 32), the meaning leg's cosine similarity — weighted onto the one scale the two can be added on (`searchKeywordWeight` 1, `searchMeaningWeight` 0.4), and the sum is divided by 61, the score reciprocal rank fusion gave the first row of a list, which is the scale `rank` has been published on since LEGION-386.
A row both legs find scores the sum of both, which is above what either leg alone gives it.
No kind is ranked ahead of another, in the legs or in the page: a kind leads only by scoring highest.
Hits that score alike are ordered by recency and id, so the order is total and consecutive `offset`s walk it once while the corpus holds still.
An issue the query names by key leads the page by `searchOwnKeyLead`, which is above every score the legs can reach together.
A query that is one issue key is read in each form a person writes it (`searchKeyForms`): `INFRA-1042`, `infra-1042`, `INFRA 1042` with a space where the hyphen is, and the number alone.
Only the first two match an issue's own vector, which holds its key as one hyphenated lexeme (`'infra' <-> '-1042'`), so the statement is given the keys themselves (`q.own_keys`) and its issue arm matches an issue named by key as well as one its tsquery finds.
The number alone names the issue of that number in the project the request reads it in, or in every project at once, and then every one of them heads the list, in project order, before any other row.
That project is `project` when the request narrows by one, since an issue the filter leaves out cannot be on the page whatever else a request says, and otherwise `number_project`, the project of the page the search was made from.
`number_project` narrows nothing: a search carrying it answers every project's rows, as a search carrying nothing does, and the answer's `filters` never echoes it.
It is the one thing the page a person searches from decides, so the bar can search everything from an issue page and still put that issue first for its own number.
The forms are read in Go rather than by a pattern inside the statement, because the statement then matches a list of keys against the issues primary key, which an index answers, where a pattern tested over every row of `issues` is a scan of that table on every search.
A number alone is the one form that costs a read of its own (`searchOwnIssueKeys`), since only `issues` knows which projects hold that number.
Each leg keeps its best `contracts.SearchKindDepth` (100) hits:
the answer's `total` counts every match of every kind, and `reachable` the hits the pages can return, so an `offset` at or past `reachable` answers no hits with both counts.
`?kind=`, repeated once per kind wanted (`issue`, `document`, `comment`, `ask`, `message`), ranks, counts and pages those kinds alone, so `results`, `total`, `reachable`, `limit` and `offset` are the named kinds' rows, in the keyword path and in the meaning one alike;
a request naming no kind searches every kind, as the route always has.
The filter runs in the one CTE both statements open with, before anything is ranked, counted or paged, so a kind left out takes no place in a page and is in no count.
The named kinds are written into the statement as literal SQL from the server's own list of five, never bound, so the statement's parameters are the ones the related-item check's own statements number on from.
A kind the index does not hold is `400 INVALID_QUERY`: a party and a component are read from their own routes, not from this index.

**Each search keeps a record** (`search_records`, migration `20261130120654_search_records`, Database migrations above).
The request log holds no query text (Access log, below), so the record is what says, for 90 days, what a search asked, where it came from, why it fell back to keywords and how long each of its steps took.
Every search `runSearch` handles stores exactly one: each search of `GET /api/v1/search`, `GET /api/v1/search/results` and `GET /api/v2/search-results`, whose path is the record's `source`, and each search the answerer makes for an answer run (Answering a question, below), whose `source` is `answerer`.
A route search's id is made at its handler's entry, before the search runs, and each of the three routes' answers carries it as `search_id`, a member a client built before it ignores and an answer of a build before it does not carry.
A record names its caller as the request's access-log line names it (`caller_kind` and `caller_id`), and its `client`, the request's `User-Agent`, each cut to 256 bytes as the line cuts it (`accesslog.Clip`); where either holds text a database column cannot store, every run of bytes that are not UTF-8, and every U+0000, is replaced by U+FFFD before the cut (`text.StorableReplacement`), so a `User-Agent` such as Latin-1's `é` still stores its record;
an answerer search names the caller and the client of the request that asked the question (`searchorigin.ForAnswerRun`).
It holds the words, made storable the same way and cut to their first 1,000 UTF-16 units (`contracts.SearchQueryMax`, the longest query a search route takes), with `words_cut` true where the search's words were longer, as an answerer search's can be: a question holds up to 2,000 units and the model's later queries have no bound, and the cut keeps every row within 9,000 bytes and changes nothing the search ran or answered.
It holds in `filters` what the search narrowed by, each left out where it named none: the first 10 projects it names with `project_count`, how many it names, `number_project`, `status`, `author`, the window's `since` and `until`, the kinds, and `as_of`, the cut of a search at a past time.
It holds `keywords_only`, `page_limit`, `page_offset`, `total` (null where the search failed), `broadened`, and `shape`, the statement's shape as the request line names it (`keyword`, `meaning-every`, `none` and the rest).
It holds the ranked results as each result's kind and id in rank order, with no title, snippet or other text, so the largest row stays under 9,000 bytes.
`fallback_reason` is why the meaning half fell back to keywords, read from the contexts and not from the error's text, and null where it did not:
`no_embedder`; `embed_timeout`, the query embedding's own 3 s bound ended it; `embed_cancelled`, the search's own context ended while it embedded, as when a person types on in the command bar or an answer run's deadline passes; or `embed_failed`, an embedder's error or a wrong number of vectors.
The fifth, `meaning_timeout`, is a meaning statement that reached its 15 s bound followed by the one keyword read of at most 1 s after it (`runMeaningSearchWithFallback`), whatever that read found: the search that answers the read's hits with `degraded: "meaning_timeout"` and the one that answers `503 SEARCH_TIMEOUT` because it found none both hold it, and a search with under 1 ms left for the read runs none and holds no reason.
`embedder` and `text_version` name the vector set the meaning statement read, the embedder's identity and `refs.EmbeddedTextVersion`, and are both null for a search that read none: a keyword-only one, one that fell back, and one that ran no statement.
`steps` lists each step that ran, in order, as `{name, us, outcome}`: `keys`, `numnode`, `embed`, `statement`, `rarest_words` and `broadened_statement`, `keyword_fallback` (the keyword read right after a meaning statement its bound ended, whose own step ends `timed_out`), `post_marks`, and on a route `asks_at_cut` and `display`.
No two overlap, so their sum is at most `total_us`, which for a route search is its handler's whole time, and `embed_us` is the `embed` step's.
`status` is `ok`, `timed_out` (a statement its bound ended, which a route answers `503 SEARCH_TIMEOUT`), `canceled` (the search's own context ended) or `failed`, a failure after `runSearch` answered included;
`http_status` is the status the route wrote, 499 where the request's access-log line names 499 (a failure that was its client's own close, `accesslog.MarkedClosedByClient`), and null for an answerer search.
`pipeline_version` is the first 16 hex characters of the SHA-256 of what a search rests on beside the data, the build's commit, the embedder's identity and the embedded text's version (`searchPipelineInputs`), which the server computes once as it starts, so a reader of two days of records tells one pipeline's searches from another's.

A route search's record is stored once its handler has written its answer, with the status it wrote, and an answerer search's when `runSearch` returns, each in one insert on the server's background work, which a shutdown waits for (`storeSearchRecord`).
So no answer waits on the insert, a search whose client went away still stores its record, and a search at a past time stores its own now (Reads at a past time, below).
A request refused before `runSearch` takes it, a `400` of its parameters or `409 AS_OF_SEARCH_NOT_FILLED`, stores none.
A record that cannot be stored is counted in `envoy_dispatch_search_record_failures_total` (`/metrics` in the `cmd/dispatch` command documentation) and logged at WARN with its id, its source and the store's error (`dispatch: a search's record could not be stored; the search answered as it would have`), and the search answers as it would have.
The three search routes stay reads (`readWritesNothing`), so a read-only token still searches and its searches are recorded too: the record's insert is one of the writes a read may make (`read_classes.go`).

A signed-in caller reads the records it may see through `GET /api/v1/search-records`, one row of the table served at `/api/v2/search-records` too, so `dispatch api` reads it at `/api/v1`.
It lists the records whose `searched_at` is in `[from, to)`, oldest first, a page of `limit` (1 to 500, 100 by default) at a time from a position, `after` or `before` an item's `searched_at,id`, with the exact `total` the window and the filters keep.
`from` and `to` are required and at most 24 hours apart (`searchRecordsWindowMax`): a request without both, or with a wider window, is `400 SEARCH_RECORDS_WINDOW_OVER_24_HOURS`, so no read counts or scans more than one day of records.
`searched_at` is when a search began, and its record is stored once it has answered, up to 30 s after that answer (`searchRecordStoreTimeout`), so a read that pages to the end of a window ends that window at least the search's own time plus 30 s before now to miss no record still being stored.
`caller_kind`, `client_prefix` (the client's start, compared as written), `source`, `keywords_only`, `fallback_reason` (`none` for the searches that did not fall back) and `status` each keep the records they name, and `real_callers=true` keeps the searches of real callers alone.
Each item carries every column of its record, `less_embed_us` (`total_us` less `embed_us`), `real_caller`, its results by rank, and the hits a person opened from it, oldest first.
A real caller is the answerer, a person (`caller_kind` `user`) or an agent session, told by its client: one that starts with `dispatch/`, `pi-envoy/`, `claude-envoy/`, `codex-envoy/` or `Bun/` (`realCallerClientPrefixes`), and not `dispatch-client/`, the search quality probe's `dispatch-search-quality/` or the Go and Python defaults test clients send.
One statement holds the rule (`realCallerSQL`), which the filter and each item's `real_caller` both read, so it is decided when a record is read and not when it is stored: a client the list gains reads as an agent session's in the records already stored too.
A reader reads a record under the rules that hold every other record (`searchRecordSeenSQL`): a record whose filters name projects (the projects it keeps and its `number_project`) only where the reader sees each of them (`access.ProjectClause`, `access.HiddenPrivateProjectClause`), and one whose search named more projects than the 10 it keeps only where the reader sees every project of the deployment, judged at the read, since the record cannot name the rest; a record that names none only where the reader is no restricted member (`access.OpenClause`); a record whose caller names a person - a browser (`user`), a personal agent token (`token`, by its owner) or a broker token acting for a person (`broker-token`, by that person, not `service:` or a results token's `ci-results:` session) - only where the reader may see that person (`access.PersonClause`); and a record of a session only where the reader may see that session (`access.SessionClause`); any other caller adds no rule.
A record the reader may not see is neither listed nor counted in `total`.
A listed record shows its words, filters, caller and client, but a result or an opened hit names its kind, id, `dispatch://` address, owner and title only where the reader may see it: its node resolves for the reader (`refs.TargetNodes`) and the reader sees its project (`access`).
Every other, one gone since the search included, is listed by its rank alone.
The route answers the present alone (`asOfNoHistory`): it takes no `as_of`, and refuses a read-only token that carries a cut `403 AS_OF_TOKEN_NOT_SERVED`.

The dashboard's command bar reports each result a person opens from it through `POST /api/v1/search-records/{id}/opened-hits`, or its `/api/v2` path: the `search_id` of the answer the bar's list shows, and the hit's `kind`, `id` and `rank`, its 1-based place in that answer's `results` plus the answer's `offset`, not its place on screen.
Dispatch stores one row of `search_opened_hits` for each request it takes, and only for the caller's own search where the record holds that hit at that rank:
another caller's search is `403 SEARCH_RECORD_NOT_YOURS`, a hit the record does not hold at that rank `409 OPENED_HIT_NOT_AT_RANK`, and an id no record has `404 SEARCH_RECORD_NOT_FOUND`, and each stores nothing.
A search stores its record after its answer, so a hit opened at once can arrive first and be refused as unknown;
the bar then sends it once more a second later under a new `Idempotency-Key`, since Dispatch keeps a `4xx` under its key (Keyed writes, below) and would answer the first key with that refusal again.

A record is kept 90 days after its search, its opened hits with it: each pass of the keyed writes' maintenance sweep (Background loops, above) deletes, in one statement, the 1,000 oldest records whose `searched_at` is more than 90 days before the database's clock, oldest first, and their opened hits by cascade (`sweepSearchRecords`).
A pass that finds more leaves them to the next a minute later, so the sweep deletes up to 1.44 million records a day.

Search snippets are escaped text with only server-inserted `<mark>` elements around matches.
Native issue creation rejects a near copy of an open issue of the same project with `409 POSSIBLE_DUPLICATE` and up to five candidates;
`force` bypasses that refusal, and external references skip the check.
An issue title is at most 1,000 characters (`contracts.IssueTitleMax`, UTF-16 units after trimming), on creation and on a retitle, and a longer one is `400 CAP_EXCEEDED` before the near-copy check runs.
The check scores the project's issues whose status is not `done`, less the new issue's ancestors (its parent and every issue above it), on the share of the new text's rarest words that a candidate's title vector and its primary document's latest vector hold together:
the terms are the related-item check's own (`pickRelatedTerms`, `api/related_terms.go`), and the statement drives from them into `issues.search` and `document_search`, so each term is one probe of a GIN index and no candidate's spec vector is read more than once per term.
Every lexeme an issue key contributes is dropped from those terms, so a spec that cites the nearest issue it ruled out is not refused for citing it.
Because no key is scored, titles filed from one template, one for each issue they concern, would score as copies of each other;
so the scoring statement leaves a candidate out when both titles name issue keys (`[A-Z][A-Z0-9]{1,9}-[0-9]+`, which also reads a word such as `SHA-256`) and the new title names neither the candidate's own key nor any key the candidate's title names (`duplicateNamesAnotherIssue`, a condition inside the statement, before its limit of five candidates).
A key in a spec does not count.
A text whose picked terms number fewer than `duplicateMinTerms` (3), or that holds no more than three lexemes of its own, is not scored at all:
a share of one or two terms is 1.0 against any issue that holds them.
Such a text is judged by equality instead (`duplicateEqualLexemesQuery`):
the gate refuses an open issue of the project, outside the new issue's ancestors, whose title lexemes and whose primary document's lexemes are exactly the new title's and the new spec's as Dispatch would store it, and it names nothing else.
A candidate at or above `duplicateRefuseScore` refuses the create once the refusal's row in `near_copy_checks` is known to be written;
when that row cannot be written, the create goes in unchecked and its `201` names the candidate in `advice.suggestions.near_copy_check` (below);
the closest one at or above `duplicateNudgeScore` and below the refusal is named to the filer as `advice.suggestions.likely_duplicate`, which refuses nothing.
Both bars are set by `TestNearCopyRefusalReplay` over a frozen export of a project's history (`scripts/near-copy-replay.sh`), and a change to the term picker or to the scoring statement invalidates that calibration.
A candidate's snippet marks the words its title shares with the new one, and the `POSSIBLE_DUPLICATE` message quotes a candidate's whole title.
The check runs once for every create, forced or not, in a read transaction of its own bounded by `duplicateGateTimeout` (2 s) on the context and by `statement_timeout` inside it:
one bound, because with two, a read that ends between the two deadlines would refuse an unforced create while recording for a forced one that the check did not answer.
A create whose check does not answer is written either way, forced or not, and the `201` says so in `advice.suggestions.near_copy_check`:
the create went in without the near-copy check an unforced create otherwise meets.
A forced one also records `forced` with an empty `past` on its `issue.created` event, which is how the weekly audit tells it from an override.

Each answer the gate gives a create is one row of `near_copy_checks` (`api/near_copy_checks.go`), read through `GET /api/v1/near-copy-checks` and `GET /api/v1/near-copy-checks/{id}`:
`refused`, `forced`, `nudged`, `passed` or `not_made`, with the reason a check was not made (`bound`, `failed` or `unrecorded`), the candidates it read with their scores, and, for a refused create alone, the spec it refused.
Each row also holds how long the create waited on the gate's read, its transaction's rollback included (`read_ms`), and the step the read was in when it answered or ended (`read_stage`: `connect`, taking a pool connection and opening the read transaction; `terms`, picking the new text's rarest words; `keys`, reading the lexemes the project's issue keys give; or `score`, scoring the project's open issues, which every answered read ends in), so a `bound` or `failed` row says at which step its read was waiting;
both are null on a row written before Dispatch recorded them (`20261125005337_near_copy_checks_read_time`).
A refusal is answered only once its row is known to be written, so every `409 POSSIBLE_DUPLICATE` has its row;
otherwise the refusal refuses nothing, and the create goes in as `not_made`, reason `unrecorded`, its row written in its own transaction under the id the refusal used, so it replaces a refused row whose insert landed unseen.
Every other create's row is written after the commit, bounded to one second (`nearCopyRecordTimeout`), and tried once more in the background for up to 30 s (`retryRecord`) when a timeout or a lock stopped it, as a `related_checks` row is;
a row that still cannot be written is logged, and the create stands.

`POST /api/v1/issues`, `POST /api/v1/issues/{key}/asks` and `POST /api/v1/artifacts/{id}/asks` run the related-item check once the write has committed, and so does each decision block a document edit (`POST /api/v1/artifacts/{id}/edits`) adds, on the block's question (the check replaced LEGION-550's 300 ms keyword suggestions).
The check never refuses the write, but the response waits for it, at most 5 s (`relatedCheckAllowance`);
an edit's blocks are checked together under that one bound, the first five of them, and each block past five is answered as not made.
It searches the write's own project in two stages started together:

- Stage 1 picks the text's rarest words and runs search's keyword query over them.
  Each lexeme is scored by its count in the text times its idf, BM25's `ln(1 + (N − df + 0.5)/(df + 0.5))`, where df is how many of the project's searchable items hold it and N how many items the project has.
  At most 25 are kept, highest score first;
  a lexeme no other item holds, one held by more than a tenth of the project's items and more than 10, a number and a hash are dropped, and a word whose df would take the chosen words' summed df past 3,000 is skipped for the next by score, which bounds how many rows the OR of them matches and so its time.
  The query's keyword arms are ranked by idf-weighted coordination, the sum of the idf of the chosen words an item holds plus a thousandth of `ts_rank_cd` to order items holding the same words, where search ranks them by `ts_rank_cd` alone, so an item holding three of the text's rare words outranks one repeating one of them.
  The rest of the query, the per-kind lists and their fusion, is search's own.

- Stage 2, when an embedder is configured, embeds the text and runs search's meaning query, which fuses the same keyword arms with the nearest vectors.
  If it answers within 3 s of the check's start, its result is the check's (searched by meaning and keywords);
  otherwise stage 1's is (searched by keywords only, with the reason).
  If stage 1 has not answered when the 5 s end, the check was not made, for time (reason `timeout`);
  if the request that ran it ends first (its client leaving, for a write sent without an `Idempotency-Key`;
  for a keyed write, which no client's leaving ends, the keyed run's own 10-minute bound), it was not made, cancelled (reason `cancelled`), which says nothing of the search's time.

df and N come from `search_term_stats` and `search_term_totals` (`0139`), which the term-statistics refresh (`api.RunSearchTermStatsRefresh`, lease `search-term-stats`) keeps up to date for every project at boot and every 10 minutes; the check only reads them.
Each pass applies what changed: the triggers of `20261101182522` queue every item whose search text a write changed, with the vector it held before, and a pass subtracts that vector, adds what the item holds now, and moves the item count by the items that appeared less those that were there
— the counts a rebuild from every item would write, for a fraction of its work.
A pass counts a project from its items again where no pass of this build has counted it:
a project created since the last pass, a project whose row another writer touched (`20261101182515`), and every project on the first pass after this release is deployed.
A pass drains a project's whole queue, every row its own snapshot sees, before it moves `refreshed_at`;
a change committed after that snapshot waits for the next pass, so no change is applied twice and none is lost.
Each project a pass changes is logged on a line of its own, with `mode=step` or `mode=full` and how many items it applied.
A word written since the last pass is counted live, at most 50 per check, and a project with no statistics yet starts a refresh of its own in the background and has every word counted live meanwhile.

The result, under `advice.suggestions` (for a decision block, in `advice.decision_block_checks`, one `{block_id, question, suggestions}` per block in document order), always says what the check did.
`outcome` is `found`, `none` or `not_made`;
`search` is `meaning_and_keywords` or `keywords_only`, with `search_note` saying why keywords only, and is absent when the check was not made;
`missing` is the reason exactly when it was not made (the text holds no word to search for, the search behind it did not answer within 5s, the request that ran it ended before the check finished, the search behind it failed, …), so a client built before `outcome` still says so;
and `search_query` is two or three of the words it used, spelled as the title spells them, for a reader's own `dispatch search`.
`related` holds the three items most like what was filed, one per issue or document, each ask item carrying `ask`, where it stands (`open`;
`answered`, with its latest answer, who gave it, when and the options chosen;
or `resolved`, with the resolution and the last answer a person gave before it, if any).
`other_projects` rides beside `related`, never inside it, on a write that asks a person a question: an ask, a new decision block, and `POST /api/v1/projects/{key}/related`.
It holds at most two answered question asks of projects other than the one asked for, each carrying its `ask` state, its answer and the project it stands in (`owner.project`), found by meaning alone and offered with no claim that they answer the question.
An ask is offered only when it is a question, somebody answered it, the answer carries text, and it scores at or above the meaning floor the meaning search already uses.
An issue create and the `GET` form answer none, so a client that predates the field reads what it read before, and the dashboard's new-issue dialog is unchanged.
The leg runs beside the asking project's own meaning query, on a connection of its own, and reuses the one embedding the check already made.
The check waits for it at most 300 ms after that query answered, and never past the meaning search's own allowance, holding the asking project's answer while it waits, so the wait never costs the check its meaning result;
a leg that is slower than that, that fails, or that finds nothing leaves the asking project's result whole, with no cross-project item and no reason recorded.
An issue create forced past the near-copy refusal also names those issues in `title_matches`, and its `issue.created` event records them under `forced.past`;
an unforced create names its likely duplicate in `likely_duplicate` instead, and never fills `title_matches`.
The search leaves out everything the write's owner holds
— the new issue and its spec, or the issue or project document an ask or a block sits on and everything inside it
— so nothing is ever suggested that the writer already has.
Up to three open issues take the places before any item of another kind, and everything a `done` issue owns comes last, since an issue is what a filer can act on and keyword search otherwise puts an issue already closed as a duplicate above the open issue it was closed into.
`GET` and `POST /api/v1/projects/{key}/related` (`dispatch related`) both run the check on a title and a text and write nothing; the `POST` form answers `other_projects` and the `GET` form does not.

Every check of a write is recorded in `related_checks` (`0139`):
its outcome, how it searched, the reason, the words, and its keyword, meaning and total milliseconds.
`meaning_ms` is the whole meaning stage, so for a question's check it holds the wait for the other projects' answers too, up to 300 ms after the asking project's own query answered.
The row is written once the write that ran the check has committed, in a transaction of its own.
`GET /api/v1/related-checks` counts them by source, outcome, search mode and reason, with the keyword and total times' p50, p95, maximum and how many took more than 300 ms, within `[from, to)` and, when given, one project and one source kind.
It also answers `other_project_offers`, how many ask creates of the window offered at least one answered question of another project: a count of writes and not of items, read from `write_suggestions` under the same filters, and zero for a source kind no such row carries.
The two records are written at different moments and only the check's own row is retried, so a count at a window's edge can name one fewer write than the window's total:

```bash
printf 'Authorization: Bearer %s' "$(cat "$DISPATCH_TOKEN_FILE")" | curl -sf -H @- "$DISPATCH_URL/api/v1/related-checks?project=<KEY>&from=<time>&to=<time>"
```

Every suggestion an issue's or an ask's check offers is recorded in `write_suggestions`, whose `outcome` the server's outcome sweep (`api.RunSuggestionOutcomeSweep`) advances from `ignored` to `acted_on` (the suggested item was cited from the source, or the suggested issue was updated directly) or `overridden` (the source got further activity instead)
— a count of how often the suggestion was right, without refusing anything on its strength.
Each item of `other_projects` is recorded there too, under the role `other_project` and with its rank, which migration `20261111212235_write_suggestions_other_project` admits beside `related` and `decision`;
only an ask create writes such a row, because the table keys a row by the ask the check ran for and a decision block's check holds the document block's own id and no ask id.
No check writes the role `decision` any more, and the rows written under it before stay as they are.
The sweep is woken by event commits and judges a suggestion once the events that can resolve it are a minute old, reading only the events written since its last pass (Background loops, above);
a pending suggestion nothing writes to costs it nothing.
A ranking or latency change is measured on a restored copy of the production corpus:
`packages/envoy/scripts/corpus-copy.sh` restores one, `search-smoke.sh` prints what a searcher sees for a list of queries from any build, and `search-latency-compare.sh` runs `TestSearchLatencyOnCorpus` from a base checkout and this one alternately and gates on the difference (`packages/envoy/scripts/README.md`, "Measuring search on a copy of the corpus").

## Answering a question

Where the server generates text is one setting, `DISPATCH_ANSWERER` (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), and `GET /api/v1/going/capability` answers `{"model_configured": <bool>}` and nothing else, so any caller Dispatch admits learns whether a deployment can answer without learning its endpoint, its deployment name or its credential.

`POST /api/v1/going/requests` takes a question and the project to ask it of, records the run and answers `201` with it;
the answer itself arrives on `GET /api/v1/going/requests/{id}/stream` as server-sent events, each frame carrying `id:` its sequence, `event:` its name (`text`, `item`, `cut`, `changed`, `none`, `end`, `error`) and `data:` that frame's own JSON (`packages/contracts/src/going.ts` declares the vocabulary once, for this server and for the page that reads it).
The two are separate requests because the server wraps every `POST` in its idempotency layer and that layer holds a whole answer rather than streaming it (Keyed writes, below), and because a deployment of more than one pod spreads two requests across pods:
the run's frames are rows of `going_events`, so any pod serves any reader, and a reader that drops resumes with `Last-Event-ID` after the last sequence it saw.
A repeat of the `POST` under one `Idempotency-Key` answers the first run's id, and its stream replays the same stored frames.
A run belongs to the credential that asked it, which the stream compares its reader with, so the `POST` refuses a credential that names nobody
— the deployment's shared token, which resolves as `{}` — with `403 GOING_ASKER_NAMES_NOBODY` and records nothing:
no reader of such a run could ever be served it.

What the model is given is what the caller may already read:
the hits of the server's own search of that project, and each hit's own stored text, at most 2,000 runes a hit and 30,000 in one run, after which a hit is still named to the model with no body and stays something the answer may cite.
The model may search twice more through one tool, the server supplying the project, the limit and the offset so it cannot widen the search, and a fourth search is refused back to the model.
The citation rule is the server's and not the model's:
a text frame carries plain text alone, every ASCII punctuation byte of it escaped, which closes markdown's own constructs, and every word a renderer would link on its own
— a `www.` host, a scheme's `://`, a `mailto:` or `xmpp:`, an address
— dropped from the answer whole, since a renderer decodes an escape before it looks for such a link;
so an answer's links are its `item` frames and nothing else
— a link to something the model was given raises `item` once for that thing, every other link and every image is counted in `changed`, and either way no byte of the target reaches the reader, who is written the link's own visible text unless that text joins a word a renderer would link on its own, which is dropped whole as every such word is.
An answer is cut at 120 words with `cut`, one the model wrote no text for at all ends `none`, and either way `end` closes the stream.

A run has 30 seconds, and that window belongs to the record:
`going_requests.ends_at` is written by the `POST`, never held as a timer in the process running the answer.
A pod that dies mid-run therefore stores no terminal frame, and the next reader on any pod ends the stream itself with `error` `ANSWER_DID_NOT_ARRIVE`, as the maintenance sweep does for a run nobody reads (Background loops, above), which also deletes a run an hour old.
At that moment the running answer, a reader and the sweep may each try to end one run, so the table settles which of them does rather than whichever is first:
`going_events` carries a partial unique index over the run for a terminal frame name, every terminal write is an insert that does nothing on a conflict, and the writer that loses reads the stored frame and reports that one.
So a reader sees exactly one ending, never two and never none.

The delete of a comment or an issue message whose text a run gave its model ends that run's stream for every reader after it, as the stream route's description in `GET /api/v1` says (`goingWithdrawal`, `internal/dispatch/api/going.go`).

## Keyed writes

Every `POST` and `PATCH` route, and on `/api/v2` `PUT` and `DELETE` routes too, takes an optional `Idempotency-Key` request header naming the intent behind the write, the same on every retry of it and new for every new one (the IETF `Idempotency-Key` draft; Google AIP-155).
The dashboard mints one per press and the `dispatch` CLI one per command's write, and both retry under it by one rule (`retriesUnderKey` in `@legion/contracts`):
a failed fetch, an attempt silent too long, a 5xx, a 408, a 429 and a `409 KEY_IN_FLIGHT`.
No route requires the header: a write without one runs as it always did, unkeyed, so a script or the Legion daemon's outbox keeps working.
On `/api/v1` a `PUT` and a `DELETE` take no key, being idempotent already;
on `/api/v2` they are keyed, so a repeated `PUT` or `DELETE` is answered as its first was, and the routes of the INFRA-979 tree (`/api/v2/delivery/…`, `/api/v2/settings/delivery`, `/api/v2/projects/{key}/legion/…`), which keep their `/api/v1` shape, and the test hooks keep `/api/v1`'s rule.
A `/api/v2` `PUT` whose whole body equals the object's present state and fields, sent by the caller the object records as having set them (anyone, for an object that records no setter; for a credential request, a caller the broker would let decide it, `record.MayDecide`), answers `200` with the object and writes nothing (`putChangesNothing`), and it is held first to the scopes and authorities the write it stands in for needs, so a caller the write would not let write is refused as the write refuses it;
a `/api/v2` `PUT` answers `200` with the object, the follower `PUT` included, which `/api/v1` answers `204`.
The fingerprint holds the route's pattern, so one key sent to a `/api/v1` route and then to its `/api/v2` route is two requests under one key, `422 KEY_REUSED`.
A key is 1 to 128 letters, digits, `.`, `_`, `:` and `-`, bare or double-quoted, and belongs to the caller who sent it:
a person's canonical login (from the dashboard or through a personal token), a CI job's run for its results token (`ci-run:<repository>#<check run>`, since the person its result entry names sent nothing), a service token's subject, or the shared agent token.
Dispatch keeps each key's answer for 24 hours (`request_keys`, migration `0137`; the maintenance sweep deletes older rows, Background loops above).

A keyed write finishes on the server whatever its client does.
Its handler runs with the client's cancellation taken off, bounded at ten minutes (past which its work rolls back and the key is released, as for a 5xx) and counted in the server's background wait, so a shutdown lets it finish within its 30 s stop grace;
one still running past that dies with the process, and the lease handover below takes its key over once its lease lapses.
While it runs it renews its key's 60 s lease every 20 s, until its ten minutes are up, so a client that gave up and asks again is answered `409 KEY_IN_FLIGHT` for as long as the first run lives, then that run's stored answer;
only a run whose process died is taken over, once its lease lapses.
A write Dispatch takes longer to finish than its client waits still lands once.
A repeat while the first still runs is never spooled, so a retried upload is never written to disk while its first attempt runs:
its body is read off the connection and discarded, hashed on the way, and once it has arrived the key is read again and judged by that digest.
The first still running is `KEY_IN_FLIGHT`;
a different body is `KEY_REUSED`, whether the first has answered or not;
a first that answered meanwhile is replayed;
one that committed and lost its answer is `KEY_COMMITTED` unless the route kept a recovery point, as the upload routes do;
and one that gave the key up meanwhile is `KEY_IN_FLIGHT` with `Retry-After: 1`, whose retry runs the request.
An `Expect: 100-continue` repeat is `KEY_IN_FLIGHT` at once, with nothing read.
The key is claimed, and its answer recorded, on a context the client's leaving does not end, bounded at 10 s.

Every other answer Dispatch gives before it has read a request's body - `KEY_INVALID`, the closed-issue upload refusal, `LOGIN_CHANGED`, a refused path parameter, a refusal before decoding - is written only once the rest of the body has been read and discarded, never spooled, up to the route's limit (26 MiB on the upload routes, 1,576,960 bytes - six times the 256 KiB handoff body cap, plus 4 KiB - on the handoff write, 1 MiB on every other).
A browser that sends a whole upload before it reads the answer (WebKit, Firefox) otherwise met the connection's close as a reset and never saw the answer.
A body past the limit is answered `413 CAP_EXCEEDED` (the upload routes and the handoff write) or `413 REQUEST_TOO_LARGE` in that answer's place, and the connection closes;
a `401` is the one early answer that stands, since a caller nobody resolves is refused before any limit is judged.
Both reads wait at most a minute for a body: one that stops arriving is given its answer with `Connection: close`.
An `Expect: 100-continue` request answered early is never asked for its body: Dispatch sends no `100 Continue`, sends the answer and closes the connection.

Each item below names a status and code, then its meaning.

- The first answer, with `Idempotency-Replayed: ?1`

  A repeat under a key whose first request finished, with the same method, route, path values, query, media type and body:
  the stored status, every header the first answer set and its body, and nothing runs again.
  What a repeat answers on each route, and when a kept answer is not replayed, is `IDEMPOTENCY_KEY_HEADER`'s description in `packages/contracts/src/dispatch-api-constants.ts`.

- The first status with `ANSWER_NOT_KEPT`

  A repeat whose first answer Dispatch gives no copy of: one larger than the 1 MiB a key keeps, or one that holds a comment or a message that was deleted or a document version name a delete replaced.
  What a caller does with it - what a request that wrote made is read back, and a call that wrote nothing may be sent again under a new key - is `IDEMPOTENCY_ANSWER_NOT_KEPT`'s description in `packages/contracts/src/dispatch-api-constants.ts`.

- `409 KEY_IN_FLIGHT`, `Retry-After: 1`

  A repeat while the key's first request still runs (its lease renewed every 20 s while it does); nothing ran, and the caller asks again under the same key.
  A repeat once the lease has lapsed, 60 s after the last renewal, takes over a key whose holder died before it committed anything, and runs the request.

- `409 KEY_COMMITTED`, no `Retry-After`

  A repeat whose first request committed a write but whose answer was lost:
  its lease lapsed in flight, or it ended in a 5xx or a panic after committing (every transaction a keyed request commits that wrote a row marks the key's `committed_at` in that same transaction;
  a lock-only `SELECT … FOR UPDATE` marks nothing, and a COMMIT refused after the mark leaves none).
  The write landed and is not run again; there is no answer to replay, so the caller reads what it wrote.
  Also a repeat of a keyed `POST /api/v1/me/agent-tokens` or `POST /api/v2/me/agent-tokens` that minted, once that first request has finished, answer lost or not:
  the mint's answer carries the plaintext token, so it is never kept under the key, never replayed, and no second token is minted (a mint refused with a 4xx commits nothing, so its key is released and a repeat runs it again).

- `422 KEY_REUSED`

  The key was already used for a different request; the message names its method and path, and this request did not run.
  A changed request needs a new key.

- `400 KEY_INVALID`

  The header is not 1 to 128 of those characters, or was sent twice.

- `409 LOGIN_CHANGED`

  The write names its presser in `Dispatch-Login` (every write the page makes does, `POST`, `PATCH`, `PUT` and `DELETE` alike) and its caller is someone else, or no person at all (any bearer):
  nothing ran and the key was not read, so it is untouched.
  A caller that resolves to nobody (a lapsed cookie) gets the `401` written further in instead, the keyed layer's for a keyed write and the handler's for any other, and a write without the header is not checked.
  The page drops every write that login pressed.

- `400 REQUEST_BODY_UNREADABLE`

  The client did not finish sending the body the layer reads before the handler; nothing ran and the key was not claimed, so the same key may be sent again.

A 5xx, a 401, a 408 and a 429 are not stored:
the key is released and the next attempt runs the request again, unless the request had already committed a write.
A repeat of a write that committed can answer from its recovery point; if the key holds neither a recovery point nor an answer, the repeat answers `409 KEY_COMMITTED`.
Four kinds of write that deliver to sessions keep their own recovery point beside the key, so a repeat of `POST /api/v1/agents/{session_id}/messages`, `POST /api/v1/broadcasts`, `POST /api/v1/issues/{key}/messages`, or a comment (`POST /api/v1/issues/{key}/comments`, `POST /api/v1/artifacts/{id}/comments`), and of the same paths under `/api/v2`, answers what it made as it stands now, under the first's `201`, however the first request ended, and puts on its way whatever delivery a dead process left owed;
a broadcast's repeat answers at once and sends what it owes behind the answer.
A comment's or an issue message's replay reads every member fresh and keeps from the first answer only its `advice` and `ask_waiting_on`, and only when that answer was a 2xx.
Neither send route takes a body `idempotency_key` any more.

The issue, project and agent upload routes (`POST /api/v1/issues/{key}/artifacts`, `/projects/{key}/artifacts` and `/agents/{session_id}/artifacts`, and the same paths under `/api/v2`) keep the artifact id and version number in their recovery point.
A repeat answers `201` with `Idempotency-Replayed: ?1` and the kept body byte for byte, or reads the stored artifact and version without write advice if the answer is unavailable.
A key committed before these routes kept recovery points still answers `409 KEY_COMMITTED` if its answer was lost and the key is within its 24-hour window.

A status change (`POST /api/v1/issues/{key}/status-change`) keeps a recovery point beside its key as well (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
A repeat of one that finished answers its `200` from the point, with each entry's `issue`, and the answer's `issue`, as its step's write answered it.
A repeat that claims the key of one that stopped before it marked the point finished runs only the writes that the point does not hold, and its `changed` lists the point's entries first.

A delivery a dead process left owed is made whether anyone asks again or not.
Every write that delivers to sessions claims each attempt before its send and settles it after, on a context its client's cancellation does not reach.
The maintenance loop's pass, once a minute, first settles `failed`, with its receipt, every owed attempt nothing can send:
a mention attempt whose comment no longer holds the mention (`not
sent: the comment no longer mentions this target`) or whose document is no longer a project's (`not sent: the document is gone`), each checked again under its owner's lock so a comment that holds its mention again keeps its attempt owed.
A closed issue is not one of them: a message and a comment on a closed issue are delivered like any other, so an attempt stranded on an issue that closed under it is sent, not settled.
A document that is no longer a project's owns no receipt, so that settle fails and each pass logs one `level=ERROR msg="dispatch: settle an owed delivery nothing can send"` per such attempt, which stays pending and out of every send batch until an operator restores its document or deletes its rows.
It then sends each attempt that is still pending under a claim that has lapsed, is its message's or mention's latest, and was opened over a minute ago and inside the 72-hour duplicate window (`DELIVERY_DUPLICATE_WINDOW_MS`), the exact attempt it found under its own attempt number, so the listener drops a frame that did land;
and the first attempt of a keyed send whose process died between committing its message and opening that attempt.
An attempt that cannot be sent never takes a place in a send batch.
A send to one session answers once its own attempt has settled, which keeps a person's sends to one session in the order they pressed them;
a broadcast answers once its messages are committed, with its deliveries behind the answer.

The layer reads a keyed body before its handler runs, spooling at most the route's own limit:
26 MiB for the upload routes (`POST /api/v1/issues/{key}/artifacts`, `/projects/{key}/artifacts`, `/agents/{session_id}/artifacts`, and the same paths under `/api/v2`), 1,576,960 bytes for the handoff write (`POST /api/v1/issues/{key}/handoffs/{phase}`, `POST /api/v2/issues/{key}/handoffs`), 1 MiB for every other.
A body past it is answered its route's `413` by the layer itself, and the handler does not run.
A body the client did not finish sending is `400 REQUEST_BODY_UNREADABLE`;
one Dispatch cannot spool to its temporary directory is Dispatch's own failure, a 5xx with the key echoed, which the client asks again.

Every answer the layer judged echoes the key back (`Idempotency-Key: <key>`) - not the `400 KEY_INVALID`, the refusal of a caller it could not resolve, or the `413` of a body past its route's limit, each of which it answers before it judges the key and none of which runs the handler - and `/healthz` answers `idempotency_keys: true` on every build that judges the header - a fact of the binary, so it is true whatever the database or NATS answer, on a `503` too.
A check tells a Dispatch that runs this layer from one that ignores the header, and would run a retried write a second time, by one or the other: the deploy check reads `/healthz` (`scripts/e2e/lib/dispatch-keyed-comment.ts`).
The agents' client reads no `/healthz`: every Dispatch that carries `b1c42d1d7d` runs this layer on every write route, so it sends a failed write again under its key and asks nothing first, whatever the echo says.
It reads the echo to settle a refusal: a fresh 4xx, or a `422 KEY_REUSED`, that echoes exactly its key is final (`answerEvent`, `packages/envoy-client/README.md`), so a change that drops or moves the echo turns such a refusal back into an unsettled write.
It also reads the echo to judge a 2xx: a 2xx without exactly the write's key is something in Dispatch's place, so a change that drops the echo from a 2xx turns every write's success into an unsettled write.

## Access log

Dispatch writes one line per served request, always, with no setting to turn it off.
It is written at INFO when the request ends, through the process's own logger:

```
time=2026-10-25T05:55:15.446Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues caller_kind=session caller=session-0123456789abcdef host=a.example.test address=203.0.113.9 peer=192.0.2.1 user_agent=dispatch-cli/1.0 status=201 elapsed_ms=10 bytes=412 db_ms=6 db_calls=4 db_wait_ms=0 roster_wait_ms=0 credential=shared-token
```

Dispatch writes one `dispatch: agent stop` Info line for each call to the live stream relay.
After the relay result and any withdrawal write attempt, Dispatch reads the listener registry and logs the result in separate work that the HTTP response does not wait for.
The listener client's call window bounds the lookup.
The line names the target session, caller kind, person, acting session, registered plugin and version, turn, outcome, and withdrawal counts (`withdrawn_recorded`, `withdrawn_skipped`).
`elapsed_ms` ends when the relay answers or the HTTP wait ends, before database writes or the registry lookup.
The line includes `cause` for a failed relay answer and reports registry and database failures with `session_plugin_error` and `record_error`.
It carries no message body.
While serving, Dispatch writes a separate `dispatch: late agent stop answer` Info line for a valid late reply received before the cutoff.
It has the same correlation fields and withdrawal counts.
Its `elapsed_ms` ends when Dispatch accepts the late answer.

Each item below names a field of the line, then what it holds.

- `method`

  The request's HTTP method.

- `route`

  The route's own pattern (`/api/v1/issues/{key}`), so one route's requests group together whatever ids their paths carry;
  `unmatched` for a path under `/api`, `/v1`, `/auth`, `/ws` or `/healthz` that no route answers.
  `/auth/start` and `/auth/callback` answer a former address's host with the `404` of a path no route serves, and log that request under their own pattern, once.
  `refused` is the route of a request that the router refuses before any route reads it: the `400 FORWARDED_FOR_INVALID` of a request from a peer in `DISPATCH_TRUSTED_PROXY_RANGES` whose `X-Forwarded-For` that proxy could not have written (`accesslog.Refused`).
  Its line holds the same fields as every other line, its `caller_kind` is `anonymous`, and its `address` is the connection's own address.

- `path`

  The request path as it was sent, still escaped (`a%2Fb` stays `a%2Fb`), without its query string.

- `caller_kind`

  How the caller authenticated: `user` (a signed-in person), `session` (the session a bearer named in its `actor`, or the one a broker-issued token proved), `token` (a personal agent token with no session named), `service` (a verified service-account token), `broker-token` (an access token the secrets broker issued, on a line no session was named on), `shared-token` (`DISPATCH_AGENT_TOKEN` with no session named), or `anonymous` (a public route, a request whose credential was refused, an `unmatched` path, or a `refused` request).

- `caller`

  Who that is: the person's lowercase email, the session id, the personal token's owner, the service-account subject, or the person a broker-issued token acts for.
  `shared-token` and `anonymous` name nobody.

- `host`

  The `Host` the request was sent to, as the client wrote it, with its case and its port.
  It says which of the server's addresses the caller uses: `DISPATCH_SERVER_URL`, a served address or a former address.
  So an operator moves an address to `DISPATCH_FORMER_ORIGINS`, and later removes it, only when no caller that matters still uses it.
  A forwarded header changes nothing here.
  The line of a Google sign-in callback names the person (`caller`) and the address the sign-in came back to (`host`).

- `address`

  The caller's address, `auth.ForwardedAddress`, which one middleware around the router reads once for each request under `DISPATCH_TRUSTED_PROXY_RANGES`.
  On a connection from a peer in a listed range, it is the second entry from the right of the one `X-Forwarded-For` line, the client address that a proxy such as Google's internal Application Load Balancer appends before the address of its forwarding rule, and for an IPv6 client the /64 that holds it.
  An entry to the left of that one is text the caller wrote, and the line never names it.
  A request from such a peer whose header that proxy could not have written is answered `400 FORWARDED_FOR_INVALID`, and its line names the connection's own address, under the route `refused`.
  On any other connection it is the rightmost `X-Forwarded-For` entry, the address the load balancer in front of Dispatch saw, or the connection's own address when there is none.

- `peer`

  The connection's own address without its port: the hop that reached Dispatch.
  Unlike `address`, a caller cannot forge it, so a caller that reaches Dispatch directly is still named.

- `user_agent`

  The request's `User-Agent`.
  With `address`, it tells apart callers that share one credential.

- `status`

  The response status.
  A handler that panicked before writing is logged as `500`; the client gets a closed connection, not a status.
  A request that its client closed before the answer (a page that navigated away, a search the bar replaced) and that failed for that reason is logged as `499`, nginx's status for it, and no `ERROR` line calls it a server fault; it is still answered the error it met, which reaches the client only where the client half-closed and still reads.
  A client that gave up waiting closes the same way, so a `499` also covers a request the web page abandoned at its 30-second deadline, one a proxy timed out, and one whose commit the close interrupted with its outcome unknown: its `elapsed_ms` tells a slow request (about `30000` for the page) from a page that moved on.
  A cancel that Dispatch made itself (a handler's own deadline or context) is still a `500` with its `msg="dispatch: API handler failed"` line.
  A keyed write (`Idempotency-Key`, Keyed writes above) runs to its end whatever its client does, so its line keeps the status the write answered.

- `elapsed_ms`

  How long the request took, in milliseconds.
  A websocket's line is written when its connection ends, so it carries the connection's whole life.

- `bytes`

  The response body the handler wrote.
  A websocket upgrade is `101` with `0` bytes: its frames are written on the connection it took.

- `db_ms`

  The milliseconds the request spent in database statements made on its own context: each statement from its send to its end, as the store's pgx tracer sees it (`store.requestTimer`).
  A query ends when its rows close, so the time the handler spends reading and scanning its rows is inside its time; a batch runs from its send to the close of its results.
  Statements the request runs side by side each add their own time, so `db_ms` can pass `elapsed_ms`.
  Work Dispatch runs on a context of its own adds nothing: the listener fetch behind `roster_wait_ms` and its write of the stored copy, the work a request hands to the background (a broadcast's delivery, a question's answering run and the store of display trees, each on a context that masks the request's line, `api.detachedFrom`), and a websocket's heartbeat checks of its caller.

- `db_calls`

  How many statements those were: each statement sent on its own (a transaction's `begin` and `commit` among them), each query of a batch, and each copy.
  When pgx prepares a statement before it runs it, the prepare is inside that statement's time and is not counted on its own.

- `db_wait_ms`

  The milliseconds the request waited for a pooled connection: from the start of each acquire to the connection the pool handed over, which takes in the time to open a connection when the pool opens one for it.
  It is not part of `db_ms`.

- `roster_wait_ms`

  The milliseconds the request spent reading the listener's session list for a `route_status` or an agents list (`readRouteRoster`): its read of the stored copy every process shares, and any wait for a fetch from the listener when that copy is older than 5 s.
  `0` when the request read no roster, as a list with no routed issue does.
  The read of the stored copy is a statement, so its time is in `db_ms` and `db_calls` too.

- `credential`

  Only on a `session` line: the credential behind the session.
  `token:<owner>`, `service:<subject>`, `shared-token`, or, for a broker-issued token, `broker-token:<person>`, which is `broker-token:service:<service>` for a token that names no person (a machine's, or a job's, whose service is the identity its job entry lists).
  For every one but a broker-issued token's, that session id is the caller's own text; under a broker-issued token the credential itself named it.

- `search_key`

  Only on a search's line (`GET /api/v1/search`, `GET /api/v1/search/results` and `GET /api/v2/search-results`): 16 hex characters, the first 64 bits of an HMAC-SHA256 of the normalized request.
  The request is one JSON array of `q` after trimming, `project` (a `/api/v2` search that names one `project` included), the projects of a `/api/v2` search that names two or more, `number_project`, `status`, `author`, `updated_since` or a `/api/v2` search's `from` (RFC 3339 in UTC with nanoseconds, or empty), a `/api/v2` search's `to` (the same, or empty), `kind` (the normalized kind set), `limit`, `offset`, `keywords_only`, whether the caller reads display trees, and `as_of`, the cut a search at a past time reads, by its `as_of` or by a token that carries one (RFC 3339 in UTC with nanoseconds, or empty for a search of the present); the caller is not in it.
  So a search at a past time and the same search of the present carry two keys, as do the same search at two cuts, while one cut spelled in two time zones carries one.
  One search sent again carries one key, and two searches that differ in any of those carry two, so the log counts repeats of a search without holding its text.
  The key of the HMAC is 32 random bytes the server makes when it starts and never writes out, so no setting names it, two processes key the same search differently, and nobody who reads the log can hash a guessed query to match it.

- `search_shape`

  Only on a search's line: the statement the search chose, named before it ran, so a search answered `503 SEARCH_TIMEOUT` or closed by its client names it too.
  `keyword` (`keywords_only`), `keyword-degraded` (keywords because no embedder answered), `meaning-every` (meaning search of every project), `meaning-scoped` (of one project, once the embeddings' project fill is done) or `meaning-joined` (a search narrowed by `status`, `author` or `updated_since`, or of one project before that fill is done), each followed by `+broadened` when a query that matched nothing ran a second time over its rarest words; `none` for a query of stop words alone, which runs no statement; `busy` for a meaning search answered `503 SEARCH_BUSY` because the process's four meaning slots were all held, which calls no embedder and runs no statement.
  A search at a past time (`as_of`) names `keyword` or `keyword-degraded` for the keyword statement at its cut, and for the meaning statement it runs at its cut `meaning-as-of-scoped` (of one project, once the embeddings' project fill is done, whatever filter it names) or `meaning-as-of` (of every project, or of one project before that fill is done), and is never broadened.

- `search_fallback`

  `keyword` when a canceled meaning statement caused a bounded keyword read, whose answer the search then gave: its hits, marked `degraded: "meaning_timeout"`, on a `200`, or `503 SEARCH_TIMEOUT` where it failed or found nothing.
  With `DISPATCH_SEARCH_HEDGE_AFTER` set, a search whose meaning statement runs past the hedge names `keyword` the same way once its meaning statement has run out, and `keyword-cancelled` where, after the hedge started the keyword read, the meaning statement answered or failed otherwise than at its bound, and the search discarded the read, cancelling it if it still ran: on a `200` that is a full answer.
  So a `200` naming `keyword` is a marked answer, whichever way the keyword read was started, and a line naming neither ran no keyword read beside or after its meaning statement.
  `search_shape` keeps the original meaning statement's shape, even when the fallback returns hits.

- `cut`

  Only on the line of a request served at a past time.
  `as_of` when the query's `as_of` set the cut, or `token` when the cut came from the caller's read-only token, even if the request also sent `as_of`.
  No `cut` appears on a request served at the present, including a cut token's read of `GET /api/v1/whoami` or `GET /api/v2/me`, or on a request refused before it was served at the cut.
  The field carries no time of the cut.

- `web_build`

  Only on a dashboard page's line: the build the page names, its entry chunk (`/assets/index-*.js`) or, under Vite's dev server, its build id.
  A request carries it in `Dispatch-Web-Build` (`contracts.DispatchWebBuildHeader`), on every read, write, upload and builds check the page makes; the live socket's upgrade carries it as the query parameter `web_build` (`contracts.LiveSocketWebBuildParam`), since a browser sets no header on a websocket, and the header wins where a request carries both.
  The line reads that parameter on the live socket's line alone, and parses no other route's query for it.
  It grants nothing: authentication and permission never read it.
  A line with none is an agent's, a CLI's, or a page loaded from a build before pages named theirs.

- `upload_source`

  `file-picker` on a signed-in person's successful `201` from `POST /api/v1/agents/{session_id}/artifacts`.
  The multipart body must contain exactly one `upload_source` value equal to `file-picker`.
  No other upload route logs this source.
  A replay logs it only if Dispatch kept the upload metadata and writes the kept response without error.

- `artifact_id`

  The committed artifact's ID, present with `upload_source`.

- `artifact_version`

  The number of the committed version, present with `upload_source`.
  A replay names the original version, even if a newer version exists.

- `dispatch_message_id`

  The stored message ID on a signed-in person's successful `201` from a direct session send on v1 or v2.
  A replay names the same message ID.

- `message_source`

  `live-view` on a direct send's line if the request carries exactly one `Dispatch-Message-Source` value equal to `live-view`.
  A replay logs it only if both the original request and the retry carry that value.

- `aborted`

  Only when the handler panicked (an artifact download whose store fails mid-stream aborts this way): `true`.
  The line is still written, and the panic still reaches the server.

The four fields after `bytes` are on every line, `0` when the request spent nothing there, and they come right after it: a production look (`packages/dispatch/e2e/acceptance/priorities-production.sh`) reads `status`, `elapsed_ms` and `bytes` as fields next to each other, so no field goes between them.
The line never carries a token, a cookie, a query string, a request body or a response body; a search's line carries `search_key` in place of its query, and a live socket's line carries `web_build` from the one query parameter that names it.
The text in it a caller wrote, `method`, `path`, a session's `caller`, `host`, `address`, `user_agent` and `web_build`, is each cut to 256 bytes.

A websocket resolves its caller again on every heartbeat, and that resolution does not change the line: it names the caller the connection was admitted as.

Every route the server answers writes one:
every `/api/v1` route, the document websocket and the live socket (`/ws/live`), `/auth/*`, the GitHub proxy `/api/github/rest/`, and the 404 an `unmatched` path gets (a known path called with a method its route does not serve is one too).
The dashboard's own pages and assets write none, so a browser's page loads do not bury the callers.
`/healthz`, which a load balancer calls every few seconds, `/livez`, which a liveness or startup probe calls, and `/metrics`, which a scraper calls, write none either.
Three answers are given before any route runs and write none:
the `403` a cookie request from another origin gets (a cookie write at a former address included), the `421` a request for another host gets on a server with local sign-in, and the `307` redirect Go's router gives an unclean path (`/api/v1//issues`) or a prefix route called without its trailing slash (`/api/github/rest`).
A fourth is given before any route runs and writes one, so the log shows who still calls `/api/v1` once it has ended:
the `410 API_V1_ENDED` a path under `/api/v1` gets once `DISPATCH_API_V1_END` has passed (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), its `route` the pattern of the route that would have answered it, or `unmatched` where none would, as for the `404` of an unknown path.
Another answer, the `400 FORWARDED_FOR_INVALID` of a request from a peer in `DISPATCH_TRUSTED_PROXY_RANGES` whose `X-Forwarded-For` that proxy could not have written, is given before any route runs and writes one line, with the route `refused`.
Match the line as `msg="dispatch: request"`: the previous-shared-token warning's message starts with the same words.
The line is one synchronous write to stderr per request, so a log pipe that blocks stalls requests.

## Reads at a past time

A read route of kind *answers* takes `as_of`, a past time, and answers what existed at that time, the cut, from the records that Dispatch keeps.
`as_of` is an RFC 3339 time with a date, a time and an offset, with or without a fraction of a second, such as `2026-11-10T12:00:00Z`.
A fraction of a second follows a period: RFC 3339 does not allow a comma there, though Go's `time.Parse` reads one.
The time in UTC is in the year 1 or later: PostgreSQL does not read an earlier year in a `timestamptz` literal.
Dispatch rounds it down to the microsecond, the precision of PostgreSQL (`asof.ParseCut`).
The description of each GET row in `GET /api/v1` and in the OpenAPI document says how the route answers `as_of` and a token that carries a cut (`asOfDescription`, `internal/dispatch/api/read_classes.go`), but that of a `/api/v2` row whose query the decoder reads, which says nothing of `as_of` (below).
For a route of kind answers it also says what the route answers at a cut (`readEntry.AtACut`), and names each member that its answer can leave out.
A route that is not a GET row says nothing of `as_of`, and refuses it (below).

**Each GET row has one of three kinds** (`readEntry.AsOf`, `internal/dispatch/api/read_classes.go`), which the route's own declaration states in its read class: `routeDecl.Read` in a route file, or `routeRow.Read` in the row file of an `/api/v2` row.
`register` refuses to mount a GET row whose declaration leaves the kind unset, as it refuses a row with no read class.
It also refuses `asOfCaller` on each row but `GET /api/v1/whoami` and `GET /api/v2/me`, a row of kind answers whose read class has no `AtACut`, and a row of another kind whose read class has one.

- *Answers* (`asOfAnswers`): the route answers `as_of` and the cut of a read-only token.
  The descriptions on the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) name the members each of these routes can leave out.
  Each declares `as_of` on its query struct (`internal/dispatch/api/routes_shapes.go`), but `GET /api/v1/search`.
  A client sends a search at a cut to `GET /api/v1/search/results`, as it sends there each member that `GET /api/v1/search` does not declare (`everyBuildReadsSearch`, `packages/contracts/src/dispatch-api-constants.ts`).
  `TestEveryAnswersRouteDeclaresAsOfInTheOpenAPIDocument` holds the committed OpenAPI document to these declarations.

- *No history* (`asOfNoHistory`): each other GET row but whoami and `GET /api/v2/me`, every `/api/v2` row among them: `/api/v2` stands at main's freeze (R2 of dispatch://INFRA-4071/spec).
  Such a route answers the present only, and refuses `as_of` with `400 AS_OF_NOT_SERVED` before its handler runs.
  A `/api/v2` row whose query the decoder reads declares no `as_of`, and refuses it with `400 QUERY_KEY_UNKNOWN` instead, as it refuses every key it does not declare.
  A read of this kind (`readWritesNothing`) refuses a read-only token that carries a cut with `403 AS_OF_TOKEN_NOT_SERVED`.
  A GET that writes refuses each read-only token with `403 READ_ONLY_TOKEN`, a token that carries a cut too.
  The reference graph (`GET /api/v1/references`, `GET /api/v1/issues/{key}/references`), an issue's coverage, the live sessions (`GET /api/v1/agents`), the credential requests, the read marks (`GET /api/v1/me/replies`) and the search coverage are of this kind, because no record keeps their past.

- *Caller* (`asOfCaller`): `GET /api/v1/whoami` and its `/api/v2` successor `GET /api/v2/me`.
  Each describes the caller now.
  Whoami refuses `as_of` with `400 AS_OF_NOT_SERVED`, except from a read-only token that carries a cut, whose `as_of` Dispatch does not read; `GET /api/v2/me` refuses it with `400 QUERY_KEY_UNKNOWN`.
  Each answers a read-only token that carries a cut, and its `cut` member names that cut.

A route of the route table that is not a GET row refuses `as_of` with `400 AS_OF_NOT_SERVED` too, or with `400 QUERY_KEY_UNKNOWN` where the decoder reads its query.
`GET /ws/live` and `/ws/doc/{room}` are not rows of the table, and `asOfGate` does not read their `as_of`.
A token that may read a route may send `as_of` to it, a read-only token with no cut included.

**How a read at a cut runs.**
`asOfGate` (`internal/dispatch/api/server.go`) is the one reader of `as_of`.
It runs inside the read-only gate, and outside the row's scopes, the prefix layer, the stored-text check and the keyed layer.
On a route of kind answers it reads the database's `now()` once, and refuses a cut later than that time.
It resolves the caller before it puts the cut on the context, because a resolution can write the caller's own bookkeeping.
The route then runs its present statements under the cut (`asof.WithCut`), and the store binds each statement to the cut (`store.Pool` and `asof.Bind`, `internal/dispatch/store/README.md`).
So a read at a cut applies the filters, the joins, the order and the pages of the read at the present, and the `person` scope holds it in the same way.
Each statement that the shared pool binds at a cut must be a read: `asof.Bind` refuses any other statement, and the pool refuses at a cut each connection that it hands out and each copy (`RefusedAtCutError`).
The database holds each of them to reading too: the shared pool runs every statement at a cut in a read-only transaction, so PostgreSQL refuses a read that calls a function that writes, such as `nextval`, which `asof.Bind` passes.
That costs a statement of `Query`, `QueryRow` or `Exec` two round trips more, and a batch one round trip for each of its statements (`internal/dispatch/store/README.md`).
The separate pools `Rooms`, `RoomAppends`, `Compaction` and `Horizon` check no cut, and send their SQL as the caller wrote it (`internal/dispatch/store/README.md`).
A read at a cut reads a table outside the shadows only where that table is a base table that a shadow reads, or where `asof.MachineryTables` or `asof.CutReadTables` lists it with its reason: `TestAPastTimeStatementReadsNoShadowedTableDirectly` fails on any other table.
A source that is not SQL (the live document room, the route roster, the Envoy listener, GitHub, the embedder) is read at a cut only through a branch of the route that reads it.
Which nodes the reader may see is read as it stands now (`refs.VisibleKind` and `refs.VisibleEnd` over `graph_nodes`, which keeps no history), so an answer at a cut gives no node that the reader may not see today.
An ask's answer state at a cut is the one its newest state event at the cut carries: the asks shadow names no ask node (`asksShadow`, `internal/dispatch/asof/shadows_asks.go`), so no read at a cut reads a tuple, and the shadow gives an ask whose row names its node its answer only while it is answered and its resolution only while it is resolved, as a read of the present gives that node's.
At a cut the text route serves the newest version's markdown in the form the request reads (with or without `Dispatch-Asks: 1`), with its `asks` read the same way.
At a cut, `GET /api/v1/issues/{key}/results` also reads nothing from GitHub, and writes no pull request head, no branch commit and no event.
A search at a cut still stores its record (Search, above), on the server's context with the cut taken off (`asof.WithoutCut`), since the shared pool refuses every write at a cut, and the record names the cut as its `as_of` filter.

**The headers of an answer at a cut.**
Each answer (a `2xx` or a `304`) of a route of kind answers to a request at a cut carries `Dispatch-As-Of: <cut>` (`contracts.DispatchAsOfHeader`), the cut in UTC with six fractional digits.
A refusal carries no such header.
A build before this change ignores a query parameter that it does not know, and answers the present with no `Dispatch-As-Of`.
So a client refuses an answer to a request with `as_of` that does not carry the header (`AsOfNotAnswered`, `packages/envoy-client/src/dispatch-http.ts`).
An answer that leaves out members names each one once in `Dispatch-As-Of-Absent` (`contracts.DispatchAsOfAbsentHeader`), sorted, for example `/open_asks/*/referenced_by_count,/route_status` (`asof.HeaderValue`).
An answer that leaves out no member carries no such header.
The value is a comma-separated list of RFC 6901 JSON Pointers, in which `*` stands for each member of an array.
The answer leaves such a member out of its object, and never writes it as `null`, because `null` already means "none" on these answers.
A member whose payload key an older event does not have, because its column held nothing at that time, is not left out: the answer gives its default.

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

**A read-only token that carries a cut** (`model.Credential.Cut`, the broker's `as_of`) reads at that cut.
On a route of kind answers, Dispatch answers as of the token's cut, whatever `as_of` the request sends (none, an earlier one or a later one), and reads no `as_of`.
It does not compare the token's cut with `now()`, because the broker refuses a cut later than the trade.
`GET /api/v1/whoami` answers the token and names its cut.
Each other read of the read class, and `GET /ws/live`, answer `403 AS_OF_TOKEN_NOT_SERVED` (`contracts.DispatchAsOfTokenNotServed`) before the handler runs, with the message `this token reads Dispatch as of <cut>; <route> holds no past answer`.
The live socket checks the cut before it gives `READ_ONLY_TOKEN`.
A route outside the read class answers the token `403 READ_ONLY_TOKEN`, as it answers each read-only token.

**The errors and their codes**, each generated from `packages/contracts`:

- `400 INVALID_AS_OF` (`contracts.DispatchInvalidAsOf`): an `as_of` that is not an RFC 3339 time with a date, a time and an offset, a comma before the fraction of a second, a time before the year 1 in UTC, a cut later than the database's `now()`, or an `as_of` that the request sends more than once.
  A query that names `as_of` (a pair whose key, as sent or decoded, is `as_of`) and does not decode is refused the same, because the pair that `url.ParseQuery` drops can be the `as_of`.
  Examples are `as_of=%zz`, an `as_of` whose value ends in a `%` that escapes nothing, and an `as_of` pair that holds a semicolon.
  A route that does not answer `as_of` refuses such a query with `400 AS_OF_NOT_SERVED`, as it refuses every `as_of`.
  A query that names no `as_of` is served as before, whatever else in it does not decode.

- `400 AS_OF_NOT_SERVED` (`contracts.DispatchAsOfNotServed`): an `as_of` sent to a route that does not answer it, with the message `as_of: <route> holds no history; it answers the present only`.
  A route of kind answers gives the same code for a filter that the records at the cut cannot evaluate, and names that filter: `route_status` and `pinned` on `GET /api/v1/issues`, whatever their value, and `at` on `GET /api/v1/issues/{key}/results`.
  `GET /api/v1/issues/{key}/asks`, `GET /api/v1/issues/{key}/comments` and `GET /api/v1/issues/{key}/messages` give it for `order`, whatever its value, because a page of threads (`?order=activity`) is answered at the present only (`refuseThreadPageAtCut`).

- `403 AS_OF_TOKEN_NOT_SERVED`: a read-only token that carries a cut, on a read that holds no past answer (above).

- `409 AS_OF_SEARCH_NOT_FILLED` (`contracts.DispatchAsOfSearchNotFilled`): a search at a cut that the fill of the keyword table has not reached (below).

**A search at a cut.**
`GET /api/v1/search` and `GET /api/v1/search/results` run a past-time statement of their own at a cut (`search.go`).
The keyword legs of issues, comments, messages and asks read the keyword table of past text through `store.TextVersionsAt` (Search, above), and rank and cut snippets from the text at the cut.
The document leg reads each document's newest `artifact_versions` row at the cut and tests the `search` vector of that row.
It reads a document whose newest version at the cut is its newest version now through `document_search`.
The meaning legs use the window of an item only when the item did not change after the cut, and the window was embedded at or before the cut with the query's model.
A post deleted after the cut gives no hit and no snippet.
An ask whose wording at the cut no record gives, because a restore of its decided wording changed it with no event (above), is found by the keyword leg by the wording of its newest event at the cut.
Its hit leaves out its `snippet`, and its `snippet_tree` for a request that sends `Dispatch-Trees: 1`, and names them in `Dispatch-As-Of-Absent`.
The meaning leg keeps the window of an ask only where the ask's text at the cut is its present text, so it does not find such an ask while its present text is the wording that the restore gave back.
A search at a cut does not broaden a query that matches nothing, because the term statistics count only the present text.
Its keyword statement has the same 15 s bound as a search of the present, and its meaning statement 9 s of it.
A meaning statement that runs out falls back to the keyword statement at the cut under the other 6 s (`searchBoundsAtACut`, `search.go`), so its two statements together run within the 15 s.
It keeps that split whatever `DISPATCH_SEARCH_HEDGE_AFTER` is: the keyword statement that setting starts beside a running meaning statement is a search of the present's alone (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)).
The keyword statement at a cut reads the keyword table of past text and took 2.9 s on production's data, where a search of the present gives its fallback 1 s.
While the meaning statement at a cut held the whole 15 s, such a search on production answered `503 SEARCH_TIMEOUT` and found nothing, and a fallback of 1 s after it cannot hold a keyword statement of 2.9 s.
As at the present, a nonempty fallback page is answered with `degraded: "meaning_timeout"`, and an empty or failed one with `503 SEARCH_TIMEOUT` (`GET /api/v1/search` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
That 503's message names the bound that ran out, 9 s for the meaning statement at a cut.
Before the fill of the keyword table reaches the cut, a search at that cut is `409 AS_OF_SEARCH_NOT_FILLED`, and it reads no row.
Where the fill has reached a time, its message names that time, and so does the `Dispatch-As-Of-Filled-Through` header (`contracts.DispatchAsOfFilledThroughHeader`).
Where the fill has reached no time yet, its message says so, and the answer carries no such header.
While the fill's cursor row records rules older than `store.TextVersionsRules` (2), the fill has reached no time: the fill first reads again the `message.edited`, `comment.deleted` and `message.deleted` events that the first rules passed.

**Windows count from the cut.**
At a cut, `GET /api/v1/agents/{session_id}/answers` takes `since` as 72 hours before the cut when the request sends none.
It refuses a `since` more than 7 days before the cut with `400 INVALID_QUERY`, and answers no item for a `since` after the cut.
An agent host's own poll sends `since` 72 hours before the present (`packages/envoy-client/src/session-answers.ts`).
So under a token that carries a cut, that poll gets the items from that time to the cut, which are none when the cut is more than 72 hours old, and it is never refused.
At a cut, `GET /api/v1/asks/open` counts each `age_seconds` from the cut.

**Two members already named `as_of`** keep their meaning: the database time at which the answer stands.
`GET /api/v1/asks/open` answers `as_of`, and at a cut that member is the cut.
`GET /api/v1/me/replies` answers `as_of`, the time of the snapshot that Mark all read passes back, and that route keeps no history and refuses the parameter `as_of`.
Neither member tells a client that Dispatch read at a cut, because a build before this change sends them too.
Only `Dispatch-As-Of` does.

**The error of a cut.**
Nothing records when a transaction committed.
So the cut compares the time at which the transaction of each record began: `events.created_at`, and the `created_at` of each append-only table, each the `now()` of the transaction that wrote the row.
Dispatch answers a cut at or before the database's `now()` whatever transactions are still open, so a write that began before the cut and committed after it reads as made at its start.
A priority tuple's `at` is its handler's clock, a time later than the start of its transaction, so its error is the length of that transaction.
Three measurements of production (INFRA-4620's plan, 2026-11-19) bound the error of a cut by the length of one write transaction.
The longest write request in a sample of the access log took 46,578 ms (`POST /api/v1/issues/{key}/results`), and a request's time bounds its transaction's time.
The sample was the write requests of at least 1 s from 2026-11-16 00:55Z to 2026-11-19 21:22Z, 20,000 lines, which is the most that Cloud Logging gives one read.
In the whole event log, the largest amount by which an event was older than an event with a lower id was 249 s (2026-10-26, `artifact.version`).
Within one issue, the largest amount by which an event was older than an event with a lower `seq` was 8.9 s.

At a cut, an issue's `closed_at` is the one that its newest `issue.created`, `issue.updated` or `issue.closed` at the cut gives, never the row's, and at a cut inside a close's own transaction it can be later than the cut.
A close written by a release older than the first one that answers `as_of` records there the start of its transaction, earlier than the stamp its row held by at most the length of that transaction, which is the error of a cut, so the answer does not leave `closed_at` out.

**What a read at a cut costs.**
`TestAsOfCostOnACorpusCopy` (`internal/dispatch/api/as_of_cost_test.go`) times the statements of the past-time reads against a copy of production's events, and skips unless `DISPATCH_ASOF_CORPUS_URL` names one.
`TestAsOfMeaningCostOnASyntheticCorpus` (`as_of_meaning_cost_test.go`) times a search with meaning on a corpus it makes up at production's counts, 1,647,646 windows of random vectors among them, and skips unless `DISPATCH_ASOF_SYNTHETIC_URL` names an empty database.
Each opens its database with `jit` off, as Cloud SQL runs: with `jit` on, compiling a search with meaning at a cut took 7.5 s of 8.3 s.
On a copy of 1,307,926 events in a gVisor pod (to 2026-11-27T09:05Z), the listing of every issue at a cut took, on its first run, 2.9 s at 2026-10-26T12:00Z (1,410 issues), 4.9 s at 2026-11-10T00:00Z (5,465 issues) and 12.7 s at the copy's newest event (14,289 issues), where the present listing of the 14,289 issues took 1.5 s, and 0.8 s as the median of three.
The listing names `issues` in about 11 places, and each reads the state of every issue through the shadow: its newest state payload, its claim, its `last_seq` and `updated_at` from its other events, and, through two recursive walks up its parents at the cut, its components and its repository, so its time grows with the issues at the cut.
The read of the issue with the most events took 1.3 s to 2.9 s on its first run at a cut, and 0.6 s to 0.8 s as the median of three where it ran three times, where the present read took 0.8 s on its first run and 0.2 s as the median.
A search at a cut ranks the matches of each kind of post on their rank first, and reads the post and its issue at the cut only for the rows that can enter the kind's first 100 (`searchAsOfBoundedPosts`); a filter of status, author or time, a query of excluded words alone, and a query whose plain words are all stop words read every match.
On a copy of 1,127,985 events in the pod, with PostgreSQL restarted before each query and the copy in the pod's page cache, a keyword search for the commonest word at the copy's newest event took 6.3 s on its first run and 5.7 s warm, a common word 2.9 s and 2.6 s, and no past-time first run took more than 6.3 s.
With the copy out of the page cache, each first run read its pages from the pod's disk and took up to 15.1 s, as the present search for the commonest word took 16.6 s there, against 4.8 s with the copy in the page cache.
A query of excluded words alone at the copy's newest event, which matches nearly every post, took 19 s warm.
On the synthetic corpus, on 16 vCPUs, vacuumed and analyzed as production's tables are, with each statement at a cut in a read-only transaction of its own, a search with meaning at a cut took at most 3.4 s on its first run after a restart of PostgreSQL and at most 2.9 s warm, against at most 8.3 s and 8.0 s at the present.
On its first run right after the build it took at most 2.9 s, and the present search at most 7.5 s.
Random vectors spread the HNSW graph unlike production's embeddings, so that is no measure of production's meaning arms, and the copy of the events holds no document text, so the document leg was timed on empty text.

## Dispatch topics

Document events publish retained envelopes on `notifications.dispatch.document.<PROJECT>.<slug>.<type>`.
Use `go run ./cmd/natstail -subject 'notifications.dispatch.document.>' -count 1` to print one matching envelope from the `envoy.natsUrls` configured in `envoy.json`.
`natstail` owns nothing on the bus - it neither creates nor updates `ENVOY_NOTIFICATIONS` - and refuses a NATS server that is not this machine's:
prefix the command with `ENVOY_ALLOW_REMOTE_NATS=1` where `envoy.json` names a shared server, as an agent devbox's does.
It connects as the nkey user `NATS_NKEY_SEED_FILE` (or `NATS_NKEY_SEED`) names, never `envoy.natsSeed`, so a run against a NATS that requires a user sets `NATS_NKEY_SEED_FILE` too.

## Document edit operations

`POST /api/v1/artifacts/{id}/edits` and `POST /api/v2/artifacts/{id}/edits` accept an `ops` array.
Quote targets resolve against the document's plain text rather than Markdown source:
inline-code and link text match without their syntax, and a table-cell target is its cell text.
A quote holding a table with a row shorter than its delimiter row, the header included, is matched as the text it is.

Each item below names an operation and its required fields, then its behavior.

- `replace` (`find`, `with`)

  Replace one plain-text target.
  Every `replace` names `with`, and `with: ""` deletes the target on purpose: a `replace` takes `op`, `find`, `with` and `occurrence` alone, and one with no `with`, or carrying any other member whatever it holds (`markdown`, `markdown: ""`, `text`, `replacement`), is `400 REPLACE_FIELDS` naming the operation and the member, with nothing written, where it was read as an empty `with` and deleted the target, or applied beside a member it never read.
  Each route reads the request body a second time for each operation's member names (`api.replaceFieldsRefusal`), since a decoded operation's `with` is empty both for no `with` and for `with: ""`, and a member the operation type does not declare decodes to nothing.
  `dispatch doc-edit` refuses both shapes before it sends anything, exit 2 naming `ops[<index>]` and the field.

- `delete` (`find`)

  Delete one plain-text target.

- `insert` (`markdown`, exactly one of `after` or `before`)

  Insert a sibling block before or after a quote or heading's enclosing document block.
  `"start"` and `"end"` select document edges.
  Pipe-table row fragments at a table-cell target are the exception: they extend that table before or after the containing row.
  Use `replace` for inline continuation.

Table-row fragments contain body rows only: omit the table header and delimiter row.
Short rows are padded to the table width while all operations in the edit request add at most 10,000 cells;
a larger request is rejected as `INVALID_OP` on `markdown`.
A row holding text in a cell past the table's width is rejected as `TABLE_WIDTH`; blank cells there are dropped.

## Element weights

One write's markdown, and the markdown a document stores, make at most 65,536 elements (`pmdoc.MaxDocumentElements`), weighed node by node over the tree goldmark parses, front matter apart.
Every route that takes caller markdown refuses past that with `413 CAP_EXCEEDED`, and its message lists these weights, written once in `pmdoc/elements.go` (`weighed`):

| Node | Weight |
| --- | --- |
| a block (paragraph, heading, quote, list, list item, code block, rule, table, table row, footnote definition, typed block) | 3 |
| the empty block an empty container is read as holding: the paragraph of a list item, quote, footnote definition or typed block holding nothing (or of a list item opening with another block), and the row of a table with no body row | 3 more |
| a table cell | 4 |
| a hard line break, beside its line of text | 3 |
| an image | 3 |
| a piece of inline HTML, a tag or a comment | 2 |
| an autolink | 2 |
| a footnote reference | 2 |
| an escape: a backslash before punctuation, or a character reference | 1 |
| a piece of inline syntax, a mark, a line of text | 1 |

Every node the Proof tree makes other than a text is an element of the live document carrying attributes, and costs the server about what two inline nodes do;
each node class that weighed less let the heaviest document of it the limit admitted hold past the 256 MiB one request may, until it was weighed as above.
`TestEveryNodeOfTheSchemaWeighsWhatItMakes` holds every node type of the schema to at least two elements for each element its cheapest markdown makes and one for each text, and fails for a node type the schema gains until it is given that markdown and a weight.
What each node type weighs:

| Proof node | Made of | Weight | Attributes |
| --- | --- | --- | --- |
| `doc` | the document | 0, one a document | none |
| `frontmatter` | front matter | 0, one a document, apart from the count | none |
| `paragraph` | a paragraph, or a tight list item's text | 3, or 3 as an empty container's | block id |
| `heading` | a heading | 3 | block id, level, id |
| `blockquote` | a quote | 3, and 3 when empty | block id |
| `bullet_list`, `ordered_list` | a list | 3 | block id, spread, order |
| `list_item` | a list item; a task item's marker is 1 more | 3, and 3 when empty or opening with another block | block id, label, list type, checked, spread |
| `code_block` | fenced or indented code | 3 | block id, language |
| `hr` | a thematic break | 3 | block id |
| `table` | a table | 3, and 3 with no body row | block id |
| `table_header_row`, `table_row` | a row | 3 | block id |
| `table_header`, `table_cell` | a cell and its paragraph | 4 | block id, alignment, spans |
| `footnote_definition` | a footnote definition | 3, and 3 when empty | block id, label |
| `callout`, `ask`, `requirement`, `plan_task`, `plan_role`, `check` (typed blocks) | a `:::name{…}` block | 3, and 3 when empty | block id and the schema's attributes |
| `text` | a run of text; each mark a run carries is the inline syntax that opens it | 1 | none (marks) |
| `hardbreak` | a hard line break | 3, beside its line's 1 | isInline |
| `image` | an image; its alt text's nodes weigh 1 each | 3 | source, alt, title |
| `html` | a piece of inline HTML | 2 | the HTML |
| `footnote_reference` | a footnote reference | 2 | label |
## Input errors

Each item below names a status and code, then its meaning.

- `400 NUL_CHARACTER`

  Caller text holds a NUL character (U+0000), which PostgreSQL's text and jsonb cannot store:
  any string in a JSON body a route decodes, member names included, a multipart upload's field or markdown file, or any route's path or query parameter.
  It covers every parameter, field and member a request carries, including ones the route does not read.
  The message names where it stands (`title`, `options[1].label`, `file`, `path parameter session_id`, `query parameter label`), with a NUL in a name the caller wrote shown as `\u0000`, and the character's position, counted from 1 in UTF-16 units; nothing is written.
  A NUL a browser edit puts in a live document is written as U+FFFD, which is what CommonMark reads one as, in the document's version and every read, a block's id included, an anchor's quote and an ask block's question and options, and a quote, a `# Title` quote and a `heading:` anchor are matched against that text.

- `400 INVALID_UTF8`

  Caller text holds a byte that is not UTF-8, which PostgreSQL's text cannot store:
  a multipart upload's field, its markdown file or a binary file part's `Content-Type` (`file Content-Type`), or any route's path or query parameter (`%FF`).
  JSON cannot carry one, since decoding writes it as U+FFFD.
  The message names the field, the byte and its position, as `NUL_CHARACTER` does; nothing is written.

- `400 ARTIFACT_INPUT`

  An artifact upload's multipart body the parser cannot read, such as a part header holding a control character, named with the parser's reason.
  A body past the upload's size limit stays `413 CAP_EXCEEDED`, and a file part the server cannot spool to its temporary directory is `500 INTERNAL`, logged.
  A markdown document uploaded to an agent's conversation is refused with this code too:
  it holds files and images, and a document belongs to an issue or a project.

- `400 DUE_DATE_INPUT`

  An issue create or PATCH (`POST` / `PATCH /api/v1/issues` and `/api/v2/issues`) carries a `due_date` that is neither JSON `null` nor a calendar day `YYYY-MM-DD` from `0001-01-01` to `9999-12-31` formatting back to itself with no trimming; nothing is written and no event is appended.

- `400 INVALID_SESSION_ID`

  An agent artifact route's `session_id` is empty or holds `/`, `?`, `#`, whitespace, a control character or a character that ends a reference in text, so no reference could name what it owns; nothing is written.

- `400 QUERY_KEY_UNKNOWN`

  On `/api/v2` but the rows of the INFRA-979 tree and the test hooks (`/api/v2/_test/…`), and on the `/api/v1` path of a decoded row served in both versions: the query names a key the route does not declare, a misspelt filter among them.
  The body is `{code, error, key, declared}`, `key` the key and `declared` every key the route declares, sorted, `session` among them; nothing is read or written.

- `400 INVALID_QUERY`, `400 INVALID_LIMIT`, `400 INVALID_OFFSET`

  On `/api/v2` but the rows of the INFRA-979 tree and the test hooks, and on the `/api/v1` path of a decoded row served in both versions, a query value outside what its key takes, named with the key and what it takes: a value no `enum` lists, a boolean that is not `true` or `false`, a time that is not RFC 3339, an integer outside its bounds, a `sort` field the route does not sort by, a key given twice that takes one value;
  a `limit` outside the route's bounds (`INVALID_LIMIT`, naming the bound), or an `offset` that is no integer of 0 or more (`INVALID_OFFSET`).
  A delivery read of the INFRA-979 tree answers `400 INVALID_QUERY` at both versions only for a time its own handler cannot take: a `from`, `to` or `at` that is not RFC 3339, or a window that is empty or longer than 84 days.

- `400 POSITION_INVALID`

  `/api/v2` alone: a log's `after` past its last written position, or an `after` or `before` not written as the log's position field is, naming the parameter and the field.

- `400 STATE_INVALID`, `400 INVALID_KIND`

  On `/api/v2`, and on the `/api/v1` path of a decoded row served in both versions, a body keyed by `state` (a `PUT` to a `…/state` route) whose `state` names no state the route takes, or none, and a mark whose `kind` names no kind it takes, each naming the ones it takes.

- `404 NO_ROUTE`

  `/api/v2` alone: no route serves the method and path; the body's `hint` is `GET /api/v2 lists every route`.
  `/api/v1` answers the same case `404 NOT_FOUND`, "no route for …".

- `410 API_V1_ENDED`

  `/api/v1` alone, once the instant `DISPATCH_API_V1_END` names has passed (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)); the body's `hint` is `GET /api/v2`.

- `409 ID_AMBIGUOUS`

  The id in a route's path is written short
  — 8 or more characters of the hex digits and hyphens an id starts with, read without case — and two items or more carry it.
  The body carries `candidates`, each with its `kind`, its whole `id`, its `ref` (the whole `dispatch://` reference), the issue key or project document that owns it, and its `first_line`, which is left out for a direct conversation the caller is not in.
  Write more of the id.
  An id written short that names one item is resolved before the route's handler runs, so the handler, the project-scope check and the response all read the whole id;
  one that names none answers the 404 that route answers for a whole id that names none, and a value that is no short id at all
  — fewer than 8 characters, or not hex — gets the answer it has always had.
  The ids this covers are an ask's, a comment's, a message's, a document's and a document block's;
  an id in a request body (`reply_to`, `ask_id`, `in_reply_to`) and the `artifact=` filters are read whole, since the programs that write them hold the whole id.

## Document errors

Each item below names a status and code, then its meaning.

- `404 TARGET_NOT_FOUND`

  The quote requested by an anchor or document edit is absent, or the block id a block read (`GET /api/v1/artifacts/{id}/blocks/{block_id}`) names is not in the live document.
  It also answers a reply's `quote` that the block it names does not hold, or an `occurrence` past that quote's last match, on each route that takes `reply_to_block` or `in_reply_to_block`.

- `409 TARGET_AMBIGUOUS`

  A quote matches more than once without an `occurrence`; the response includes candidate ranges and context.
  It also answers a reply's `quote` that its block holds more than once, sent without an `occurrence`, on the same routes, with no candidate ranges: a position inside one block means nothing to the reply's writer.

- `400 TARGET_SPANS_BLOCKS`

  A document edit quote crosses textblock boundaries.

- `400 REPLACE_FIELDS`

  A `replace` names no `with` (a JSON `null` is none), or carries a member besides `op`, `find`, `with` and `occurrence`, whatever that member holds (`markdown`, `markdown: ""`, `text`, `replacement`); nothing in the batch is written.
  Such a replace was read as an empty `with`, which deleted the text its `find` matched, or applied beside a member it never read; `with: ""` still deletes the match on purpose.
  The message names the operation and each such member: `operation 1: replace names no with, which would delete the text find matches, and carries markdown, which replace does not take; …`.

- `400 TABLE_WIDTH`

  A table-row fragment holds text in a cell past its target table's width; blank cells there are dropped.

- `409 ANCHOR_MISSING`

  A browser submitted a `mark_id` that the server did not observe in the live tree, in the second it waits for the document's next update and in one last read of the document when that wait ends.
  A mark no ask or comment row records is swept from the document a minute after a settlement first saw it.
  A mark whose `by` names a user with a browser on the room is kept instead, so a composer left open sends, and a mark a closed or offline tab left behind goes a minute after that user's last browser left the room.

- `409 ANCHOR_ORPHANED`

  An operation needs a mark whose anchored text has been deleted.

- `400 INVALID_ANCHOR`

  An anchor must provide exactly one of a nonempty `quote` or nonempty `mark_id`, with its document artifact.

- `400 INVALID_MARKDOWN`

  Uploaded document content cannot be represented by the Proof schema, such as a table row holding text in a cell past its delimiter row's width, which a pipe inside code or a link that is not backslash-escaped makes.
  A Markdown document nests at most 100 blocks (quotes, lists and their items, typed blocks, and footnote definitions), of them at most 32 typed blocks inside one another whatever other blocks stand between them, and one textblock's inline markdown at most 100 marks (emphasis, strong, strikethrough, links, images, and code);
  deeper content is refused naming the line.
  An accepted suggestion whose blocks nest within those bounds but land deep enough that the document would nest past one is `INVALID_OP` on `replace_with`, naming how many blocks, or typed blocks, the result nests.
  Malformed edit replacements report `INVALID_OP`.
  A typed block's `block[]` value that is not canonical block references joined by exactly one space is refused naming the attribute and the value, as any attribute value the schema refuses is.
  A write introducing a `block[]` pointer to an existing block whose type the attribute's `targets` do not allow is refused naming the typed block, the attribute, the reference, the target's type and the allowed types, on every route but `POST /edits`, which answers it `INVALID_OP` on `attributes`;
  a browser's edit is never refused for a pointer.
  An upload that moves an open anchor's quote where that anchor cannot stand - an ask's quote into a code block, or any open ask's, comment's or suggestion's quote into the front matter - and leaves no copy where it can is refused naming the anchor, its quote and where the text landed:
  move the text out, or resolve the anchor first.
  A copy there beside the original is taken, and the anchor stays on the original.

- `400 INVALID_CI_CHECK`

  A document write leaves a check block carrying `ci_check` that breaks one of the four rules of a check CI proves (`docs.CICheckRuleIn`), and the message names the block, its `ci_check` and the rule: `check <id> (ci_check "<name>"): <rule>`.
  The rules, in the order they are read: `a check proved by CI carries no run`; `ci_check takes when of before_merge`; `a check proved by CI names its negative control`;
  and, read in the write's transaction, `this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one`.
  A write that leaves a check block carrying `ci_repo` that breaks one of the two rules of `ci_repo` (`docs`' `ciRepoRule`) is refused the same way, and the message names the block, its `ci_repo` and the rule: `check <id> (ci_repo "<value>"): <rule>`.
  Those rules, in the order they are read: `ci_repo names the repository whose CI runs ci_check, so a check carrying ci_repo carries ci_check`;
  and `ci_repo names one GitHub repository as owner/repo`, an owner and a name GitHub allows (`refs.SplitGitHubRepo`), so `acme`, `acme/widgets/extra` and `acme/..` each break it.
  A block is held to the three rules of `ci_check` that read the block alone, then to the two of `ci_repo`, and last to the recorded result.
  Every route that writes a document refuses it - an issue's create, an upload of a document or a version, `POST /edits` and its attribute operations (never wrapped into `INVALID_OP`), and a rebuild from supplied markdown - for each check block the write adds and each one whose `ci_check`, `ci_repo`, `run`, `when` or `negative_control` it changes, compared by block id with the document before the write;
  an edit elsewhere in a document never meets another writer's block.
  A blank `ci_check` names no run, and a blank `ci_repo` names no repository.
  This build creates no `ci_repo`, which block schema version 15 creates, so it holds the rules of `ci_repo` in a document that already holds one.
  A browser's edit is never refused: settlement removes the `ci_check` and the `ci_repo` of a block whose `ci_check` breaks a rule, and the `ci_repo` alone of a block whose `ci_repo` breaks one, and posts one `block.invalid` naming the block, the rule as `reason` and `block_type: "check"`.

- `403 DOCUMENT_WRITER_NOT_ARCHITECT`

  On an issue Legion runs, a version of the issue's spec (its primary document) or of its Verification document is written only by a person, by an architect of the issue, or by an architect of an issue above it (`internal/dispatch/api/spec_writer.go`).
  A person is a request whose credential holds the `person` scope, a person at a browser among them, or Dispatch's own system writer.
  An architect is the session of an `architect` row of the role holders on the issue's parent chain (`PUT /api/v1/issues/{key}/role-holders`).
  The chain climbs only to a parent of the issue's own project, so it ends at the first ancestor of another project, as at a root.
  Legion runs an issue when it or an issue of its own project above it carries the label `legion`, in any case.
  Each route that writes such a version refuses every other writer with this code, before it stores anything or appends an event, and the server logs one line for each refusal:
  an upload, an edit or a named version of the document, a file uploaded to the issue under the name `verification.md` among them;
  the reword, the retraction or the resolution of a block ask in it;
  a create under a parent, which writes the new issue's spec;
  and a close and a reopen, which write the asks in the spec, a move under a parent, which changes who can write it, and a `labels` or `parent` write that takes the issue out of Legion, after which any session can write it (`PATCH /api/v1/issues/{key}`, `POST /api/v1/issues/{key}/status-change`).
  A create and a move are judged on the issue as the write leaves it, with the architects of the new parent's chain.
  Under a parent of another project, the issue is judged as a root, which the check does not judge.
  Every move under a parent is also judged, wherever the new parent is, as it stands, on the chain of each issue of the moved subtree that Legion runs before the move: the issue's own chain when Legion runs it, and else the chain of each issue under it that carries the label `legion` and that it reaches through parents of its own project.
  So when the moved subtree holds such an issue, only a person, or an architect at or above each of those issues that is also at or above the new parent when the new parent's check judges the move, can make it, and the refusal names the first issue whose chain refuses the writer.
  An architect that took the label off its own tree, or moved its own issue out to the root, cannot then move another tree's issue under it to get the right to write it.
  The session of the project's Legion daemon, `legion-daemon:<project>`, passes a close, a reopen and a write that takes an issue out of Legion too, but it passes neither check of a move.
  While the project's `proven_sessions` is on (`PUT` and `DELETE` for [`/api/v1/projects/{key}/proven-sessions`](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), an architect's session and the daemon's pass only on a credential that proves that session, a broker token of it.
  The message names the session, the write and the issue, who can make the write, the role the session holds on the issue and each architect session Dispatch records on the chain, and it ends:

  - The refusal of a move under a parent, and of a write that takes the issue out of Legion (an unlink by `unlink_children` among them), ends ``A suggestion or a comment cannot carry this write: ask one of the writers this message names, a person by `dispatch ask`.``

  - The refusal of a document write, a create, a close or a reopen ends `Propose the change with a suggestion or a comment.`

  A refusal for proof names the project instead, says that the request's credential does not prove the session, and ends with neither sentence.
  The check holds the issues of a project only once Dispatch has taken a role-holder publication for an issue of that project, which marks it (`project_role_holder_marks`), so nothing changes for a project until its daemon publishes its first role holders.
  A create under no parent is not checked, nor is an anchored comment, ask or suggestion: such a write adds only its writer's mark around words others wrote, and a comment or a suggestion is how a worker proposes a change to the architect.

- `409 DOC_SCHEMA`

  A stored tree is outside the Proof schema, such as one holding a node more than 1,000 levels below the document, a node attribute value nesting more than 100 arrays and objects, or a mark attribute value nesting more than 99;
  settlement writes no version of such a tree.
  Every route that starts from that tree answers it alike, with one message - reading its text or blocks (`/text`, `/blocks`), editing it (`POST /edits`) and naming a version (`POST /versions`) - and a schema refusal of a tree the request itself produced is a `500`.
  The message names the repair, a replacement from markdown, says that it discards every part of the document's current content that the markdown leaves out, and says that a person decides whether to replace the document.
  The replacement is an upload of markdown under the same document name;
  an upload preserves every open ask block, and is refused `400 INVALID_ASK_BLOCK` for an ask block that breaks the ask content rule, as a new document is.
  The document websocket admits no connection to such a room:
  it completes the upgrade and closes with code `4409` (reason `DOC_SCHEMA`, `DOCUMENT_SCHEMA_CLOSE_CODE` and `DOCUMENT_SCHEMA_CLOSE_REASON` in `packages/contracts`, generated into Go) before any sync, so a browser editor never receives a tree it would normalize and write back.

- `409 DOC_NEWER_CONTENT`

  A stored tree holds an element this Dispatch process's build does not know:
  a node, mark or typed block its schema manifest does not name, an attribute a typed block does not declare, or a value an enum attribute does not list.
  Two builds serve one database during a release, so a newer build can have written it;
  a tree that also holds a known element in a broken shape is this code, not `DOC_SCHEMA`.
  Every route that starts from that tree answers it alike, with one message that names the element, says to try again in one minute, and says that a replacement deletes the element.
  No route repairs it: an upload or replacement over it is refused with this code and leaves the document unchanged, and settlement writes no version of it.
  The document websocket admits no connection to such a room:
  it completes the upgrade and closes with code `4425` (reason `DOC_NEWER_CONTENT`, `DOCUMENT_NEWER_CONTENT_CLOSE_CODE` and `DOCUMENT_NEWER_CONTENT_CLOSE_REASON` in `packages/contracts`, generated into Go) before any sync.
  The Hocuspocus provider reconnects on that code with its backoff, so a later connection can reach a build that reads the document.

- `409 DOCUMENT_UNLOADABLE`

  A document's stored history does not decode, so nothing can read or open it.
  A rebuild from its latest saved version (`POST /api/v1/artifacts/{id}/rebuild`) discards every edit made after that version, and a person decides whether to do it;
  the dashboard offers that rebuild for this code alone.
  A room or store that could not serve the document stays `503 DOC_SERVICE_UNAVAILABLE`, which is retried, not rebuilt.

- `409 DOCUMENT_LIVE`

  A rebuild found the document resident in this server or in another Dispatch process on the database (it asks every member, and waits 500 ms at most for the answers):
  open in an editor, or left by its last editor less than 90 seconds ago (a room stays resident a minute after its last peer leaves, and the sweep that evicts it runs every 30 seconds).
  Nothing was deleted.
  The message says whether this process or another one holds the document, names the latest saved version N a rebuild from it would discard every later edit back to, and tells the caller to stop and ask a person whether to rebuild the document after two minutes;
  it offers no other repair.
  A rebuild also answers this code when the document's head moved while it ran, because of another rebuild or an edit;
  that message names the same saved version and says that another rebuild may already have repaired the document, so the caller reads it again and asks a person only if it still does not load.
  One `DOCUMENT_LIVE` names no version and no discard: `document <id> is already being rebuilt`, while a rebuild of it runs in this process, which says only that and offers no repair.
  One builder makes every other one (`liveRebuildRefusal`, `docs/rebuild.go`).

- `409 DOCUMENT_LOADS`

  A rebuild found that the document's durable history loads.
  Nothing was deleted.
  The message names the latest saved version, says that Dispatch rebuilds only a document whose stored history cannot load, and tells the caller to stop and ask a person what to do with the document;
  it offers no repair.

## Comment errors

Each item below names a status and code, then its meaning.

- `400 INVALID_COMMENT`

  A reply must target a thread-root comment.
  A reply's `quote` and `occurrence` are refused with it too, the message naming the field: an `occurrence` without `quote`, a `quote` without `reply_to_block`, an empty `quote`, and an `occurrence` below 0.

- `403 NOT_AUTHOR`

  Only a comment's author may edit it.

## Tests

```sh
cd packages/envoy
export DISPATCH_TEST_DATABASE_URL='postgres://postgres:dispatch@127.0.0.1:55432/dispatch?sslmode=disable'
go test -timeout 20m ./internal/dispatch/api
go test -timeout 20m $(go list ./internal/dispatch/... ./cmd/dispatch/... | grep -v '/internal/dispatch/api$')
go vet ./...
```

`internal/dispatch/api` alone takes close to `go test`'s default ten-minute package deadline (about 600 s), so it runs first and on its own, with 20 minutes, as CI's `envoy-go` job runs it (`docs/testing.md`, "Go's package deadline").

`./scripts/dev-postgres.sh` prints the database URL to set (Local Postgres, above).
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

"Two builds at once", above, says what the two-build test runs and why it needs the first-rollout build.
