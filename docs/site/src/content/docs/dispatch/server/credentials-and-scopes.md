---
title: Credentials and scopes
---

## Bearer credentials

Present a DPoP-bound token as `Authorization: DPoP <token>` with its signed `DPoP` proof, as RFC 9449 requires, not as a bearer.
Include the origin that a client signs in `DISPATCH_SERVER_URL`, `DISPATCH_SERVED_ORIGINS` or `DISPATCH_PROOF_ORIGINS`: a proof that names any other origin is refused.
A client signs the URL that it calls, with two exceptions.
The `dispatch` command with token files that calls a Kubernetes Service name signs the origin of `DISPATCH_PUBLIC_URL`, where that is set ([For agents](/legion/dispatch/for-agents/)).
The broker's proxy signs `https://` and the bound host, with no port, also where it sends the request to `BROKER_PROXY_PRIVATE_UPSTREAM`.
A socket's repeated credential check cannot replay the upgrade's single-use proof.
That check spends none of the source address's introspection bucket, so a stranger who empties a shared proxy's bucket cannot close open sockets.
An open document's socket also reads every 15 seconds (`roomReadInterval`) whether its credential still reads the document's project, and closes once it does not.
A session named only in a request body is not proof of its author, so take the session of a broker-token write from the credential; for a run report that the project's daemon sends, Dispatch requires the session of the run's launch instead.
Compare the session that a path names with the one that the credential proves, whatever actor the body names, unless the route lets a credential that holds `person` act for another session: else a body that names the path's session could authorize another session, or replay its kept answer.
A message to a session, or a stop of its turn, needs `person` and is the person's own, so Dispatch does not compare the sessions.
An agent mark on `/api/v2` and an upload into a conversation are still held to the proven session.
A session that is itself the actor carries `proven: true` only where its credential proves it.

Do not copy a sign-in's file unless you intend to give its holder that sign-in's authority.
On a broker that serves no approve capability, Dispatch refuses a process holding the file each route that creates or approves a credential, since such a credential would outlive the sign-in's revoke.
Under `DISPATCH_IDENTITY=iap`, that holds only while IAP's programmatic-access list leaves out the client of `agent-secrets login` ([Identity](/legion/dispatch/server/identity/)).
On a broker that serves the approve capability with the credential-request routes in its `allow` list, its approve-only proxy can instead approve a machine login or a `dispatch login` sign-in without releasing the approve token to the box.
A machine token that names no person and is of no job, deploy or personless-account grant cannot write, because nobody stands behind the write.
Dispatch checks that before it compares the session or the project, so that such a caller learns that it can make no write at all.

A decision's Keep (`POST /api/v1/artifacts/{id}/blocks/{block_id}/keep`, and `PUT /api/v2/issues/{key}/decisions/{block_id}/state` with `kept`) needs `approve` because it records that the person agreed with the decision and takes it out of what waits on their review, so a personal token holding `person` alone is refused it too.
The token of a person's pod cannot answer, decline or hand over an ask, because the pod's agent acts for the person but is not the person deciding.
It can change the issue's assignee, which moves each ask that names no person.

GitHub adds `metadata: read` to a narrowed installation token, so Dispatch accepts that one permission beyond its request.

## Read-only tokens

The GitHub reads of a read-only token's results read (`GET /api/v1/issues/{key}/results` or `GET /api/v2/issues/{key}/checks`) spend the GitHub App installation's rate limit, the one the writers' reads, the delivery reconcile and, in legacy serving, the CI reconcile spend; with `DISPATCH_GITHUB_READ_BROKER_PROFILE` set, they spend the budget of the token that the broker releases instead, but in legacy serving the check runs then cannot be read.
GitHub gives an installation at least 5,000 REST requests an hour and reports the budget in `X-RateLimit-Limit`.
A poll every N seconds of an issue whose read makes R charged reads costs R × 3600 / N of them an hour; GitHub charges no `304` against that budget.
Use the measured per-poll request count when caches or issue state change it.
Repeated results reads can exhaust that budget and hold its other callers off GitHub.
The undo is to end the poll, or to end the read-only token, by its kind.
The person whose token, sign-in or login it is has to send each of the first three revokes:

- Revoke a personal token with `DELETE /api/v2/me/agent-tokens/{id}`.

- One the broker narrowed from a person's sign-in: the sign-in's revoke (`DELETE /api/v2/me/signins/{id}`).

- One narrowed from a dev box's machine login: that login's revoke (`DELETE /api/v2/machine-logins/{id}`), which ends its launcher credential and with it every read token traded from the login's access token (`oauthstore.NarrowedLive`).

- One narrowed from a person's pod, which the roster admits with no entry: delete the pod, which stops its trades once it is gone, but a pod that something makes again is admitted too.
  To keep out every pod of a person or of a namespace, change each roster group that lists the person or `BROKER_PERSON_ROSTER_GROUPS` ([Operate](/legion/broker/operate/#what-to-run)).
  With a namespace, take its entry out of `BROKER_PERSON_POD_ATTESTED_AFTER` too.
  With the last one, also unset `BROKER_PERSON_POD_ISSUER`, `BROKER_PERSON_POD_API` and `BROKER_PERSON_POD_ACCOUNT`, and `BROKER_PERSON_DOMAIN` where `BROKER_PERSON_CONTAINERS` is unset, or the broker does not start.
  A token already issued lives until it expires or `POST /v1/oauth/revoke` ends it.

- A read entry's token, or one narrowed from the identity token of a pod that an exchange entry lists, of a GitHub workflow or of a Google machine, or from a pane session that such a pod's account or machine registered, which no person's revoke ends: taking its entry out of the broker's settings, which the broker reads when it starts, so a restart of every broker process refuses its next trade, and waiting for the token to expire.
  For a read entry's token, take its entry out of `BROKER_EXCHANGE_READ_ACCOUNTS`, and out of `BROKER_EXCHANGE_INTROSPECTORS` where that setting binds the account's tokens.
  For one narrowed from the token of a pod that an exchange entry lists, or from a pane session that its account registered, take that entry out of `BROKER_EXCHANGE_ACCOUNTS` or `BROKER_EXCHANGE_READ_ACCOUNTS`, and out of `BROKER_EXCHANGE_INTROSPECTORS` where that setting binds the account's tokens.
  For either kind, take the account out of `BROKER_RESTRICTED_POD_SERVICES` too where that setting names it as the pod's account, not as the registrar: the broker does not start when a pod's account there has no exchange entry with exactly one pod issuer.
  For an entry taken out of `BROKER_EXCHANGE_ACCOUNTS`, take its account's pair out of `BROKER_EXCHANGE_ISSUE_CREATE_PODS` too where that setting names it: the broker does not start when that setting names an account that no `BROKER_EXCHANGE_ACCOUNTS` entry lists (`markIssueCreatePods` in `internal/cipher/identity/kubernetes/settings.go`).
  For one narrowed from a GitHub workflow's, take the workflow's entry out of `BROKER_EXCHANGE_WORKFLOWS`.
  For one narrowed from a Google machine's, or from a pane session of that machine, take the machine's account out of `BROKER_VM_SERVICES`, since the broker mints a token for every account that setting lists, whether or not `BROKER_VM_EXCHANGE_ACCOUNTS` names it.
  Take that account out of `BROKER_VM_EXCHANGE_ACCOUNTS`, `BROKER_VM_EXCHANGE_JOB_ACCOUNTS`, `BROKER_VM_PROJECTS` and `BROKER_VM_INSTANCES` too, wherever they name it, and out of `BROKER_EXCHANGE_INTROSPECTORS` where that setting binds its tokens: the broker does not start when one of them still does so for an account `BROKER_VM_SERVICES` or the exchange entries do not list.
  Taking the account out also refuses, from their next call until the account is listed again for the same service, the launcher credential of every machine of that account and of every person's sign-in that the machine's identity made; it ends no device-grant login and no `dispatch login` sign-in there, and already-issued access tokens stay valid until they expire (at most `BROKER_ACCESS_TOKEN_SECONDS`).
  Where it is the last account of its service, and `BROKER_SERVICES` names no other, the broker no longer knows that service: it serves no secret that the service owns, it refuses to everybody each secret whose `requesters` tag names the service, and it does not start while a profile in `BROKER_PROFILES_FILE` lists the service as a requester or `BROKER_RESTRICTED_POD_SERVICES` names it.
  Where it is the last account `BROKER_VM_SERVICES` lists, take out `BROKER_SIGNIN_DEVICE_AUDIENCE` too, and `BROKER_GOOGLE_OIDC_AUDIENCE` unless a `google:` entry of `BROKER_API_ACCOUNTS` or a `google:` edge listener of `BROKER_NATS_SERVICES` still needs it, or the broker may not start (`config.Load`).
  Wait for the issued tokens to expire: taking an identity out of the settings revokes no token already issued.

A rate limit GitHub already answered still ends at its own time, whichever undo is taken.

Keep a results job behind the broker's proxy placeholder, because the job must not hold a reusable Dispatch credential.

## Deploy tokens

For a deployment recorder, configure `BROKER_EXCHANGE_DEPLOY_WORKFLOWS` for the reusable recorder, not a direct job in the caller workflow.
The [broker configuration reference](/legion/broker/reference/config/) gives the entry's required identity fields.
Give the recorder a fixed session with no `=`, since no row can name one that holds it, and grant its verified caller service and that session the repository and program pairs it records through `DISPATCH_DEPLOY_RECORDER_ROWS` in the [Dispatch configuration reference](/legion/dispatch/reference/configuration/).
For the permitted routes, read the `DeploysScope` declarations under [`internal/dispatch/api`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/api); the generated [HTTP API reference](/legion/dispatch/reference/api/) and [HTTP API v1 reference](/legion/dispatch/reference/api-v1/) give their contracts.

## Approve-only tokens

Approve-only tokens cannot mint or update personal tokens because that would put an approve credential on the box.
Keep the approve-only ask-kind check outside keyed replay, so a token cannot receive a stored answer to a non-approval ask or claim its key.

Keep delegated request keys separate by subject session and acting session, so neither an ordinary token nor another delegated subject of the same owner can replay the recorded actor.
Refuse a delegated comment on an issue or a document whose body names a session or role outside code, because Dispatch would deliver the comment to that party; the reply to the token's own delivery delivers to nobody that its body names.
Keep each GET whose read class writes state closed to a delegated token, because what it writes is none of the text answers that the token may write.

For command-plan review and reversal, use your own current sign-in in a browser, including when retrying a keyed request.
An agent token is not a substitute, whatever scopes it holds; see the current-sign-in routes in the [HTTP API reference](/legion/dispatch/reference/api/).

## Project scope

<<<<<<< base
A write to a project's object by a broker token of project scope `named`, or of results alone, that names one project is refused where its target resolves to no project, or to nothing.
A personal token that lists one project, or a person's own broker token of project scope `person`, is not refused there.
The project check gives a missing target and an out-of-list private target one refusal, so the refusal itself does not disclose that private object.
Check the body's project, parent and dependency targets before resolving an imported issue or running a near-copy check, so a rejected private target neither exposes an existing issue nor leaves a check record.
The check also comes before a `PATCH` settles the documents of an issue that it closes, so a key that the body adds gets one answer, private or missing, whatever else the body holds.
Do not treat that as a general existence guarantee: an admitted target can still reach later checks that answer differently from a missing target.
Use PostgreSQL-compatible UUID handling in project resolvers: PostgreSQL also accepts hyphens after groups of four digits, so a stricter Go parser can miss a row the handler addresses.
For an ask that the caller cannot see, or a comment's create on an issue that they cannot see, the request goes on with the row marked missing rather than answering `404` at the gate: a refusal that the route makes before it reads the row, and the answer that its `Idempotency-Key` keeps, must be the missing row's, or the difference would show that the row exists.
||||||| f6f9f244
Under the general access test, an ordinary credential that names one project may write every project's objects that a credential naming no project may write, except the objects of a private project that the credential does not name.
Results and delegated tokens are narrower: their writes stay in their own project, with the delegated message-delivery exception described [above](#delegated-tokens).
One function holds that test: `access.CredentialCovers` (`internal/dispatch/access/credential.go`).
Each caller passes it the visibility of the target's project (`projects.visibility`), which it reads in the statement or the transaction that reads that project, before the route writes anything.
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
Three checks stand before the handler of the mutating routes, so no route is left to check any of them for itself: the session check, which the route's caller gate makes on the rows it holds (`gateCallerRule`, `internal/dispatch/api/route_callers.go`), and the sign-in check and the project check, which `Register` wraps every mutating route in after the caller is resolved (`internal/dispatch/api/project_scope.go`).

The project check resolves the project the addressed object belongs to
— an issue key, a project key, an artifact id, an ask id, a comment id or a message id, each by one read
— and lets through a target of every project that `access.CredentialCovers` covers.
It fails closed, so a target that resolves to no project at all (an object belonging to none) or to nothing at all (no such row, or an id Postgres will not read as a uuid) is still refused: `403 PROJECT_SCOPE`, or, for a [delegated token](#delegated-tokens)'s write on a route not marked `DelegationRead`, `403 DELEGATION_ONLY_TOKEN` (`projectScopeRefusal` in `internal/dispatch/api/delegation_policy.go`).
A `403 PROJECT_SCOPE` names the project the credential names, and nothing of the credential.
An object of a private project that the credential does not name gets the same refusal, with the same message.
A project's delivery rank (`POST /api/v1` and `/api/v2/projects/{key}/delivery-rank`) declares that a credential scoped to one project reaches it for that project alone (`routeRow.OwnProjectOnly`), so another project's key gets that refusal, a public project's included.
A write whose path names a document by its id is the one write where the check also reads the caller's own projects: when the person that the credential acts for is not on the access list of a private project that the credential names, a document of that project gets `403 PROJECT_SCOPE` from every credential the project check judges, a delegated token's included.
Every such credential but a delegated token gets that same answer for an id no document has.
Every other write that the credential's list covers passes the project check, whatever its person reads.
A document that such a write names by its issue's or its project's key is then answered by the document check with the `404` of a document, an issue or a project that does not exist, while a key nobody holds is refused by the project check.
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
`POST /api/v2/going-requests` takes its project from the body too, and its handler makes the same check before it records the question.
A credential that names one project may ask of any project, and of every project at once.
Such a credential gets `404 PROJECT_NOT_FOUND` for a private project that it does not name and for a project that does not exist, with one body for both.
A credential that names no project is answered as before: its question of a project that does not exist is recorded.
A dependency target (`needs` or `blocked_by`) and a parent may each be an issue of any project.
The issue create and `PATCH /api/v1/issues/{key}` make the same check for the parent and for each dependency target, before any lock is taken (`foreignDependencyTargets`) and again under the locks (`writeBlockedBy` for a target, and `validateIssueParent` or the create's own read of its parent for the parent).
For a credential that names one project, the first check reads every key in one statement and refuses the first key that no issue holds or that is of a private project the credential does not name, in the order that the reads under the locks ask: the parent, then the targets in key order.
Such a parent is `400 PARENT_INPUT` and such a target uses the selected dependency member's refusal, each with the message of a key that does not exist.
The check comes before a create's near-copy gate and its other checks of the body, and before a `PATCH` settles the documents of an issue it closes, so a key that does not exist and a private key get one answer whatever else the body holds.
Issue creates and patches accept `needs` and `blocked_by` as names for the same dependency list.
A non-null `needs` takes precedence unless both members carry identical JSON bytes.
Identical bytes select `blocked_by`, retaining its input and JSON-decoder refusals; equal decoded lists with different whitespace or escape bytes select `needs`.
The `dispatch issue` command sends identical bytes under both names, so its writes keep the `blocked_by` refusals.
A null under either name is absent: a null `needs` leaves `blocked_by` to decide, and a patch with both null or absent leaves the dependencies unchanged.
Either null is allowed beside the status-change options of a v2 issue patch; `[]` under either name clears the blockers that the writer sees.
A list in a patch replaces only the blockers that the writer sees (`visibleBlockers`).
A hidden blocker stays, and the answer and the events that the writer reads leave it out.
A list that moves no blocker that the writer sees appends an `issue.updated` that does not name `blocked_by` in `changed`, whether or not the issue holds a hidden one.
The limit of 20 blockers counts what the writer sees after the write, so an issue can hold more in all, and only a write that adds a blocker is refused for it.
A patch takes a list of more than 20 keys only where the writer sees each key among the issue's blockers.
It reads those blockers before the check of the targets (`seenBlockersForLongLists`), and the merge counts them again under the locks.
[`issue_relations.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/issue_relations.go) owns the member selection and refusals.
Answers and state events carry both members with equal arrays over current `issue_links` storage, retaining `blocked_by` in the event index and as the graph edge kind.
This write path adds no `graph_tuples` rows or projection columns.
`PATCH /api/v1/issues/{key}` and `PATCH /api/v2/issues/{key}` also take `needs_add` and `needs_remove`, which add and remove the blocked-by links they name and keep every other link the issue holds.
Each route's entry in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) and the [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/) gives how many keys each member takes, their refusals, the cycle code and the `needs_change` the answer carries.
Only a key of `needs_add` is a target: the check before any lock and the check under the locks read those keys alone (`writeNeedsChange` under the locks).
A key of `needs_remove` gets no check, since removing a link closes no cycle, and removes nothing where the writer does not see it among the issue's blockers.
The write takes the dependency locks that a replacement write takes (`lockIssueDependencyWrite`), reads the issue's links under them and merges the change into that read (`mergeNeeds`), so two such writes of one issue run one after the other and each keeps the change of the other.
A result and its retraction are appended to the check's issue, which a parent of another project can put in another project, and which the path does not name.
The result write and its dry run, in both API versions, leave out checks from projects the caller cannot see when they resolve the body's `check`.
If no visible check matches, they answer `400 UNKNOWN_CHECK` without a document version, as they do for a missing check.
A `409 CHECK_AMBIGUOUS` names only visible matches.
The server reads the caller's grants after it queries for the check's version, including on a retry of a versioned check reference.
It checks access before returning a GitHub commit lookup error and before a dry run answers without refreshing the check.
It also checks access before an unversioned write retry reads the check again.
Under the issue locks it checks access before returning a conflict about changed check words, writing a result, or appending its event.
`POST /api/v1/results/{id}/retract` checks the scope of the result's issue and of the check's issue before it reads the `Idempotency-Key` or the body.
It checks the scope of the check's issue again before taking that issue's owner lock.
For a check of a private project that the credential does not name, it answers `403 PROJECT_SCOPE` with the message of a result that does not exist, whatever the request holds.
A status change's cascade can write a descendant of another project: `include_children` moves it or `unlink_children` unlinks it.
`POST /api/v1/issues/{key}/status-change` and its dry run make the same check for each issue a step of the call writes, under the issues' owner locks and before the first step (`planStatusChangeUnderLocks`).
The cascade leaves out each issue of a private project that the credential does not name, and each descendant that it reaches only through such an issue.
It does not move or unlink those issues, and neither its answer nor its dry run names them.
The parent status rule still judges an issue of such a project, and the `issues` of a `409 PARENT_STATUS_CONFLICT` leave it out.
An acceptance write of `PATCH /api/v1/issues/{key}` (`refuse_open_foreign_children`) is still refused while such an issue is an open child of the issue, and the `issues` and `error` of its `409 FOREIGN_CHILD_OPEN` leave that child out.

The sight gate holds every route, read or write, to what its caller sees (`internal/dispatch/api/sight.go`).
Every route states a sight class, and the server refuses to start with a route that states none.
The gate resolves the caller's viewer (`access.Resolve`) and carries it to the prefix layer and the handler.
Every class but `sightOwn` and `sightDeployment` reads that viewer, and refuses a caller whose credential does not resolve or whose lookup fails, such as `503 SIGNIN_UNAVAILABLE` while the identity service cannot answer, with that refusal: no request reaches a handler with a viewer nobody read.
The early part of the route's caller gate stands in front of the sight gate: a caller it refuses there gets that refusal whatever row its path names, a restricted member's and a member's who does not see that row among them.
The late part preserves the checks that must answer first: the results-token, follower, subscription-remover, project-controller, project-daemon and command-bar run rules run after the sight gate and the project check, and the exclusion-roster, access-answer and members' administrator rules after the query decoder and the sight gate; the Legion daemon's rules, and the rule of the step and commit writes, which also admits a credential that holds `person` and leaves it to the write's check of the issue's assignee, judge a credential that does not hold `person` once the body names its writer.
The command-bar run rule builds the run's grant once and hands it to the run's create, which decides it no second time.
Every layer and handler behind the gate reads the caller the gate admitted, and resolves only what that caller does not carry: the code rule `callerreads` (`internal/lint/callerreads`) names each function that may resolve the request's caller (the gate, a layer before or around it, or the one read of what the admitted caller does not carry, a browser's verified principal), with its reason and the functions that may call it, each of which holds an entry of its own unless it is a mount that holds no read itself, a helper whose one read that entry allows, or the agent listener's answer to a command-bar agent's message, which its own gate decides, and fails every other read of the caller decided before the gate or of a credential verifier.
Each entry lists the direct context-key or credential-verifier reads its function may make; an empty list permits calls through the named edges but no direct read.
The follower rule refuses a session the path does not name whether or not its caller sees the ask the path names, and whether or not the ask exists, so its refusal says nothing of which asks exist.
A credential that proves a session is compared with the path independently of the body's actor, so naming the path's session in the body cannot authorize another session or replay its kept answer.
`GET /ws/doc/{room}` refuses a sign-in it could not read as the document service does, `401`, or `503` where the sign-in issuer cannot be reached.
A broker token that names a project writes a project's row under the project check, not the gate: its list decides the write, a write that names a private project's document by its id is held to what its person reads too, and a restricted member's token writes the projects it lists alone, so a public project it does not list answers `403 PROJECT_SCOPE`.
The gate still reads what such a write's person sees, once, in front of the project check, and refuses a caller it could not read, a store error or a timeout among the causes, with that failure, never falling back to the list.
When a handler checks what the caller may see, its viewer includes the project the token names.
A handler can read the grants again, as the result routes do above, without dropping the project the token names.
The gate holds every read by that token, and every write by a credential that names no project, as it holds any other request.
A deployment that holds no private project and no restricted member answers every request as before: an open viewer sees every row while no project is private, and the gate reads no row for it.
=======
Under the general access test, an ordinary credential that names one project may write every project's objects that a credential naming no project may write, except the objects of a private project that the credential does not name.
Results and delegated tokens are narrower: their writes stay in their own project, with the delegated message-delivery exception described [above](#delegated-tokens).
One function holds that test: `access.CredentialCovers` (`internal/dispatch/access/credential.go`).
Each caller passes it the visibility of the target's project (`projects.visibility`), which it reads in the statement or the transaction that reads that project, before the route writes anything.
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
Three checks stand before the handler of the mutating routes, so no route is left to check any of them for itself: the session check, which the route's caller gate makes on the rows it holds (`gateCallerRule`, `internal/dispatch/api/route_callers.go`), and the sign-in check and the project check, which `Register` wraps every mutating route in after the caller is resolved (`internal/dispatch/api/project_scope.go`).

The project check resolves the project the addressed object belongs to
— an issue key, a project key, an artifact id, an ask id, a comment id or a message id, each by one read
— and lets through a target of every project that `access.CredentialCovers` covers.
It fails closed, so a target that resolves to no project at all (an object belonging to none) or to nothing at all (no such row, or an id Postgres will not read as a uuid) is still refused: `403 PROJECT_SCOPE`, or, for a [delegated token](#delegated-tokens)'s write on a route not marked `DelegationRead`, `403 DELEGATION_ONLY_TOKEN` (`projectScopeRefusal` in `internal/dispatch/api/delegation_policy.go`).
A `403 PROJECT_SCOPE` names the project the credential names, and nothing of the credential.
An object of a private project that the credential does not name gets the same refusal, with the same message.
A project's delivery rank (`POST /api/v1` and `/api/v2/projects/{key}/delivery-rank`) declares that a credential scoped to one project reaches it for that project alone (`routeRow.OwnProjectOnly`), so another project's key gets that refusal, a public project's included.
A write whose path names a document by its id is the one write where the check also reads the caller's own projects: when the person that the credential acts for is not on the access list of a private project that the credential names, a document of that project gets `403 PROJECT_SCOPE` from every credential the project check judges, a delegated token's included.
Every such credential but a delegated token gets that same answer for an id no document has.
Every other write that the credential's list covers passes the project check, whatever its person reads.
A document that such a write names by its issue's or its project's key is then answered by the document check with the `404` of a document, an issue or a project that does not exist, while a key nobody holds is refused by the project check.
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
`POST /api/v2/going-requests` takes its project from the body too, and its handler makes the same check before it records the question.
A credential that names one project may ask of any project, and of every project at once.
Such a credential gets `404 PROJECT_NOT_FOUND` for a private project that it does not name and for a project that does not exist, with one body for both.
A credential that names no project is answered as before: its question of a project that does not exist is recorded.
A dependency target (`needs` or `blocked_by`) and a parent may each be an issue of any project.
The issue create and `PATCH /api/v1/issues/{key}` make the same check for the parent and for each dependency target, before any lock is taken (`foreignDependencyTargets`) and again under the locks (`writeBlockedBy` for a target, and `validateIssueParent` or the create's own read of its parent for the parent).
For a credential that names one project, the first check reads every key in one statement and refuses the first key that no issue holds or that is of a private project the credential does not name, in the order that the reads under the locks ask: the parent, then the targets in key order.
Such a parent is `400 PARENT_INPUT` and such a target uses the selected dependency member's refusal, each with the message of a key that does not exist.
The check comes before a create's near-copy gate and its other checks of the body, and before a `PATCH` settles the documents of an issue it closes, so a key that does not exist and a private key get one answer whatever else the body holds.
Issue creates and patches accept `needs` and `blocked_by` as names for the same dependency list.
A non-null `needs` takes precedence unless both members carry identical JSON bytes.
Identical bytes select `blocked_by`, retaining its input and JSON-decoder refusals; equal decoded lists with different whitespace or escape bytes select `needs`.
The `dispatch issue` command sends identical bytes under both names, so its writes keep the `blocked_by` refusals.
A null under either name is absent: a null `needs` leaves `blocked_by` to decide, and a patch with both null or absent leaves the dependencies unchanged.
Either null is allowed beside the status-change options of a v2 issue patch; `[]` under either name clears the blockers that the writer sees.
A list in a patch replaces only the blockers that the writer sees (`visibleBlockers`).
A hidden blocker stays, and the answer and the events that the writer reads leave it out.
A list that moves no blocker that the writer sees appends an `issue.updated` that does not name `blocked_by` in `changed`, whether or not the issue holds a hidden one.
The limit of 20 blockers counts what the writer sees after the write, so an issue can hold more in all, and only a write that adds a blocker is refused for it.
A patch takes a list of more than 20 keys only where the writer sees each key among the issue's blockers.
It reads those blockers before the check of the targets (`seenBlockersForLongLists`), and the merge counts them again under the locks.
[`issue_relations.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/issue_relations.go) owns the member selection and refusals.
Answers and state events carry both members with equal arrays over current `issue_links` storage, retaining `blocked_by` in the event index and as the graph edge kind.
This write path adds no `graph_tuples` rows or projection columns.
`PATCH /api/v1/issues/{key}` and `PATCH /api/v2/issues/{key}` also take `needs_add` and `needs_remove`, which add and remove the blocked-by links they name and keep every other link the issue holds.
Each route's entry in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) and the [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/) gives how many keys each member takes, their refusals, the cycle code and the `needs_change` the answer carries.
Only a key of `needs_add` is a target: the check before any lock and the check under the locks read those keys alone (`writeNeedsChange` under the locks).
A key of `needs_remove` gets no check, since removing a link closes no cycle, and removes nothing where the writer does not see it among the issue's blockers.
The write takes the dependency locks that a replacement write takes (`lockIssueDependencyWrite`), reads the issue's links under them and merges the change into that read (`mergeNeeds`), so two such writes of one issue run one after the other and each keeps the change of the other.
A result and its retraction are appended to the check's issue, which a parent of another project can put in another project, and which the path does not name.
The result write and its dry run, in both API versions, leave out checks from projects the caller cannot see when they resolve the body's `check`.
If no visible check matches, they answer `400 UNKNOWN_CHECK` without a document version, as they do for a missing check.
A `409 CHECK_AMBIGUOUS` names only visible matches.
The server reads the caller's grants after it queries for the check's version, including on a retry of a versioned check reference.
It checks access before returning a GitHub commit lookup error and before a dry run answers without refreshing the check.
It also checks access before an unversioned write retry reads the check again.
Under the issue locks it checks access before returning a conflict about changed check words, writing a result, or appending its event.
`POST /api/v1/results/{id}/retract` checks the scope of the result's issue and of the check's issue before it reads the `Idempotency-Key` or the body.
It checks the scope of the check's issue again before taking that issue's owner lock.
For a check of a private project that the credential does not name, it answers `403 PROJECT_SCOPE` with the message of a result that does not exist, whatever the request holds.
A status change's cascade can write a descendant of another project: `include_children` moves it or `unlink_children` unlinks it.
`POST /api/v1/issues/{key}/status-change` and its dry run make the same check for each issue a step of the call writes, under the issues' owner locks and before the first step (`planStatusChangeUnderLocks`).
The cascade leaves out each issue of a private project that the credential does not name, and each descendant that it reaches only through such an issue.
It does not move or unlink those issues, and neither its answer nor its dry run names them.
The parent status rule still judges an issue of such a project, and the `issues` of a `409 PARENT_STATUS_CONFLICT` leave it out.
An acceptance write of `PATCH /api/v1/issues/{key}` (`refuse_open_foreign_children`) is still refused while such an issue is an open child of the issue, and the `issues` and `error` of its `409 FOREIGN_CHILD_OPEN` leave that child out.

The sight gate holds every route, read or write, to what its caller sees (`internal/dispatch/api/sight.go`).
Every route states a sight class, and the server refuses to start with a route that states none.
The gate resolves the caller's viewer (`access.Resolve`) and carries it to the prefix layer and the handler.
Every class but `sightOwn` and `sightDeployment` reads that viewer, and refuses a caller whose credential does not resolve or whose lookup fails, such as `503 SIGNIN_UNAVAILABLE` while the identity service cannot answer, with that refusal: no request reaches a handler with a viewer nobody read.
The early part of the route's caller gate stands in front of the sight gate: a caller it refuses there gets that refusal whatever row its path names, a restricted member's and a member's who does not see that row among them.
The late part preserves the checks that must answer first: the results-token, follower, subscription-remover, project-controller, project-daemon and command-bar run rules run after the sight gate and the project check, and the exclusion-roster, access-answer and members' administrator rules after the query decoder and the sight gate; the Legion daemon's rules, and the rule of the step and commit writes, which also admits a credential that holds `person` and leaves it to the write's check of the issue's assignee, judge a credential that does not hold `person` once the body names its writer.
The command-bar run rule builds the run's grant once and hands it to the run's create, which decides it no second time.
Every layer and handler behind the gate reads the caller the gate admitted, and resolves only what that caller does not carry: the code rule `callerreads` (`internal/lint/callerreads`) names each function that may resolve the request's caller (the gate, a layer before or around it, or the one read of what the admitted caller does not carry, a browser's verified principal), with its reason and the functions that may call it, each of which holds an entry of its own unless it is a mount that holds no read itself, a helper whose one read that entry allows, or the agent listener's answer to a command-bar agent's message, which its own gate decides, and fails every other read of the caller decided before the gate or of a credential verifier.
Each entry lists the direct context-key or credential-verifier reads its function may make; an empty list permits calls through the named edges but no direct read.
The follower rule refuses a session the path does not name whether or not its caller sees the ask the path names, and whether or not the ask exists, so its refusal says nothing of which asks exist.
A credential that proves a session is compared with the path independently of the body's actor, so naming the path's session in the body cannot authorize another session or replay its kept answer.
`GET /ws/doc/{room}` refuses a sign-in it could not read as the document service does, `401`, or `503` where the sign-in issuer cannot be reached.
A broker token that names a project writes a project's row under the project check, not the gate: its list decides the write, a write that names a private project's document by its id is held to what its person reads too, and a restricted member's token writes the projects it lists alone, so a public project it does not list answers `403 PROJECT_SCOPE`.
Such a write is also held to what the person reads where its handler looks the comment, message or check result of its path up as that person: on `/api/v2` every one of them, and on `/api/v1` the deliveries of a comment or message and the followers of a comment. For an item that the person does not read it answers `403 PROJECT_SCOPE`, as for an item that does not exist.
The gate still reads what such a write's person sees, once, in front of the project check, and refuses a caller it could not read, a store error or a timeout among the causes, with that failure, never falling back to the list.
When a handler checks what the caller may see, its viewer includes the project the token names.
A handler can read the grants again, as the result routes do above, without dropping the project the token names.
The gate holds every read by that token, and every write by a credential that names no project, as it holds any other request.
A deployment that holds no private project and no restricted member answers every request as before: an open viewer sees every row while no project is private, and the gate reads no row for it.
>>>>>>> source
A project counts as private from the start of its change to private: while its newest row in `project_privacy_preparations` is `preparing` or `committed`, new requests are judged as they are once it is private.
<<<<<<< base
A blocker list that a patch sends replaces only the blockers that its writer sees: a hidden blocker stays, and neither the answer nor the events that the writer reads name it.
The limit of 20 blockers counts what the writer sees after the write, so an issue can hold more in all, and only a write that adds a blocker is refused for it.
`needs_remove` removes nothing where the writer does not see the issue that it names among the blockers.
The gate admits every full member to a `sightUntilPrivate` route, so the route's own checks, or those of the layer that holds its documents or asks, must hold its rows: `GET /api/v2/handoffs/{id}`, as under `/api/v1`, gives any full member a private project's handoff, and `GET /api/v2/me/marks` still names a person's own marks on items that they no longer see.
||||||| f6f9f244

- `sightPath`: the path names one row, an issue, a project, a document, an ask, a comment, a message or a check result, or, for the upload into an agent's conversation, the session, held to the rule that reads that conversation's files.
  For a caller that does not see every row, a row it does not see and a row nobody holds get one answer from the gate, before the project check, the body's decoder, the idempotency key or the route read anything: a 404 with the code the route answers for a missing row of that kind, or, on a write by a credential that names one project, the project check's `403 PROJECT_SCOPE`.
  So the upload's `400 INVALID_SESSION_ID` for a malformed session id reaches only a caller that sees every row.
  An ask its path names by its id, and the issue a comment's create names, are judged instead by the hidden-target check in front of the gate, the one check of that row: it hands a request for a row its caller does not see on, marked, so the route answers it exactly as it answers a missing row, the decoder's refusal included, and the gate reads no second check of it.
  A check result is also held to the project of the issue its check belongs to.
  A route whose caller rule refuses a person at a browser (a bearer's, a Legion daemon's, the project repositories' reader's, the covered repositories' service caller's) refuses one at its caller gate, before the sight gate, whatever row its path names.
  A project's membership answer and a run's report routes, whose rules admit no browser and refuse one in their late part, get no sight from the gate for a person at a browser, so that refusal too comes whatever row its path names.

- `sightFiltered`: the handler's statements bind the viewer themselves: search, the search records, the search coverage, the answerer and `GET /api/v2/issues`; or each member of a batch read runs its own route's gate.

- `sightUntilPrivate`: no statement holds the route's rows to the viewer yet.
  The gate admits every full member, whatever is private, and answers a restricted member `403 RESTRICTED_MEMBER`, so the class refuses no caller this deployment serves today and the route answers a full member as it did before the gate;
  what the route's own reads hold they still hold, such as the prefix layer's document clause.
  A later slice holds each of these rows to the projects its caller sees, which is what an outside collaborator needs and this class does not give.
  `GET /ws/live` and `GET /ws/doc/{room}` apply the same rule when the socket opens only, and refuse a restricted member there alone.
  After that, the live socket's heartbeat re-checks the credential;
  the document socket's heartbeat re-checks its credential (`documentSocketStillResolves`) and whether that credential still reads the room's document project (`documentSocketStillReadsRoom`).
  An access-change notification expires the live socket's cached viewer.
  The event feed discards queued frames from the old read and catches up from the last event sent;
  a replay whose log was reset ends with `behind` rather than using the replacement log's rows.
  Scoped delivery reads and agent replay retries use the renewed viewer.
  Document admission also renews its viewer if access changes during the room check.
  These steps do not change which rows the queries can read.

- `sightOpenOnly`: `403 RESTRICTED_MEMBER` to a restricted member: the merge bot, the forward-merge read, GitHub's reads, the credential decisions but a personal token's mint and change, the revoke of a credential grant and the deployment's own writes.
  The GitHub proxy (`/api/github/rest/`) refuses a restricted member the same way.
  So do the creates whose path names no row: an issue and a project.
  Issue create also holds the project its body names to the caller: a project it does not see gets the 404 a project no row holds gets.
  The answerer request holds its body's project to no viewer: a question about a project the caller does not see is recorded and answered as one about a project no row holds, and the run reads only what the caller sees.

- `sightProjectSettings`: a write of a project's settings.
  A full member is held as on a `sightPath` row.
  A restricted member gets `403 RESTRICTED_MEMBER` before any other check of the route, through a sign-in or a personal agent token, for any project that the path names or the token lists, and nothing is written.

- `sightOwn` and `sightDeployment`: the caller's own rows, and rows of no project or conversation.

An id written short (the prefix layer) names only rows the caller sees, so a prefix of a row it does not see matches nothing.
A kept comment list or event feed is keyed by the projects its caller sees.
A limited member's event feed includes a person in `thread_logins` only if that person is visible on a readable item in the event's project now.
This also applies to older pages: adding or removing the naming evidence can change the people listed on a stored event.
Limited feeds are not cached.
Mentions count only when the write recorded their source; a routing subscription alone does not count.

Dispatch omits the routing list from agent-topic envelopes.
It keeps the stored list for browser updates and authorized event-log reads.

## Session scope

The session check holds each row classed *the calling session's* whose path names a session and whose caller rule is `callerOwnSession`
— the upload into an agent's conversation, `POST /api/v1/agents/{session_id}/artifacts` and `POST /api/v2/agents/{session_id}/artifacts` — to the session the caller's credential proved:
addressing another session's conversation is `403 SESSION_SCOPE`, naming the route and the session addressed and pointing at `GET /api/v1/whoami` for the session the credential acts for.
The route's caller gate makes it, from the path value as sent, before any layer reads the request's query, body or path ids, and after the gate's scope part and the Dispatch-Login and sign-in checks (`gateCallerRule`); `register` refuses a row whose path names a session and whose rule holds no session (`callerRuleRefusals`).
A row whose rule is `callerPerson` or `callerPersonApprove`, such as `POST /api/v1/agents/{session_id}/messages` and `PUT /api/v1/me/agents/{session_id}/state`, is a person's own write into another session's conversation, and the check passes it whatever session the credential proved.
Only a broker-issued token proves a session;
a cookie, a personal token, a Kubernetes service-account token and the shared token prove none and are untouched, so a person still uploads into the conversation they name.

## Sign-in required

The sign-in check admits service writes under `named` and `public`.
It also admits `deploys` on routes that declare `DeploysScope`, which limits that token to the two deploy writes.
The `named` and `public` exceptions admit both kinds of [job token](#job-tokens) and the `named` exchange account token that names no person.
A [delegated token](#delegated-tokens) whose subject names a service and no person can also write because Dispatch reads its base scope as `named` (`oauthwire.BaseProjectScope`).
So it refuses an access token the broker issued to a machine nobody has signed in on, whose project scope is `person`, with `403 SIGN_IN_REQUIRED`, naming that service and `agent-secrets login`, the command that signs a person in on the machine.
The rule names the project scopes that write (`writingServiceScopes` in `internal/dispatch/api/project_scope.go`) and refuses every other, so it fails closed: a project scope the broker answers later is refused until this rule names it or `oauthwire.BaseProjectScope` reads it as one this rule names.
It stands in front of every mutating route whatever its class, just inside the scope part of the route's caller gate and the Dispatch-Login check, and outside the rest of the caller gate and the project check, so such a caller is told it may make no write at all rather than which session, which credential or which project the write it tried needs.
On an upload into another session's conversation it answers `403 SIGN_IN_REQUIRED` before the session check would answer `403 SESSION_SCOPE`.
Its reads are untouched: the machine reads everything its session may read, and what it may not do is write, because nobody signed in on that machine and no job entry lists it, so nobody stands behind the write.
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
The session check is a no-op only for a credential that proves no session
— a browser cookie, a personal agent token, a Kubernetes service-account token and the shared token; every broker-issued token proves its session, and the session check holds it to that session's own rows.
That is the rule and not a transitional measure: every caller that exists today writes exactly what it wrote before.
A read-only token may carry a project, as a token narrowed from one scoped to a project does.
Only a caller-introspection `POST` can take it past the limited-token gate to the write layers.
A job's `public` token carries no project either, so the project check is a no-op for it, and the session check holds it to the session it proved, as it holds every broker token.
A job's `named` token carries its one project, and the project check judges it as it judges a person's named token for that project.
=======

- `sightPath`: the path names one row, an issue, a project, a document, an ask, a comment, a message, a check result, a handoff or a broadcast.
  For a caller that does not see every row, a row it does not see and a row nobody holds get one answer from the gate, before the project check, the body's decoder, the idempotency key or the route read anything: a 404 with the code the route answers for a missing row of that kind, or, on a write by a credential that names one project, the project check's `403 PROJECT_SCOPE`.
  A session whose credential proves it can still accept and answer a message that was sent to it and that it may not read.
  An ask that the path names by its id, the target of a mark, the search record of an opened hit and the issue that a comment's create names are judged instead by the hidden-target check in front of the gate, the one check of that row.
  It answers a write to a row that its caller does not see as the route answers a missing row, before the body is decoded or the idempotency key is claimed.
  It hands such a read on, marked, and the route then answers it the same way.
  A check result is also held to the project of the issue its check belongs to.
  A route whose caller rule refuses a person at a browser (a bearer's, a Legion daemon's, the project repositories' reader's, the covered repositories' service caller's) refuses one at its caller gate, before the sight gate, whatever row its path names.
  A project's membership answer and a run's report routes, whose rules admit no browser and refuse one in their late part, get no sight from the gate for a person at a browser, so that refusal too comes whatever row its path names.

- `sightFiltered`: the path names no row that the gate holds, and the route's statements return only what the caller sees: the lists, the Inbox, the marks, the event feeds, search and the agents' conversations among them.
  The row security of the database holds each row to the request's viewer ([the store's README](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md)), and a statement whose rows that cannot decide alone binds the viewer itself.
  Each member of a batch read runs its own route's gate.
  An upload into an agent's conversation checks the session in front of the handler: a limited member who may not see it gets `404 NOT_FOUND`, as for a session that does not exist, before the file is read.

- `sightUntilPrivate`: the route's answer can hold something that is not yet held to the projects its caller sees, such as the priorities, the lenses, the deploys, the merge window's decisions and an agent's live stream.
  The gate admits every full member, whatever is private, and answers a restricted member `403 RESTRICTED_MEMBER`.
  What the route's own reads hold they still hold.
  `GET /ws/live` and `GET /ws/doc/{room}` apply the same rule when the socket opens only, and refuse a restricted member there alone.
  After that, the live socket's heartbeat re-checks the credential;
  the document socket's heartbeat re-checks its credential (`documentSocketStillResolves`) and whether that credential still reads the room's document project (`documentSocketStillReadsRoom`).
  An access-change notification expires the live socket's cached viewer.
  The event feed discards queued frames from the old read and catches up from the last event sent;
  a replay whose log was reset ends with `behind` rather than using the replacement log's rows.
  Scoped delivery reads and agent replay retries use the renewed viewer.
  Document admission also renews its viewer if access changes during the room check.
  Each query of the feed returns only the events that the renewed viewer sees.

- `sightOpenOnly`: `403 RESTRICTED_MEMBER` to a restricted member: the merge bot, the forward-merge read, GitHub's reads, the credential decisions but a personal token's mint and change, the revoke of a credential grant and the deployment's own writes.
  The GitHub proxy (`/api/github/rest/`) refuses a restricted member the same way.
  So do the creates whose path names no row: an issue and a project.
  Issue create also holds the project its body names to the caller: a project it does not see gets the 404 a project no row holds gets.
  The answerer request holds its body's project to no viewer: a question about a project the caller does not see is recorded and answered as one about a project no row holds, and the run reads only what the caller sees.

- `sightProjectSettings`: a write of a project's settings.
  A full member is held as on a `sightPath` row.
  A restricted member gets `403 RESTRICTED_MEMBER` before any other check of the route, through a sign-in or a personal agent token, for any project that the path names or the token lists, and nothing is written.

- `sightOwn` and `sightDeployment`: the caller's own rows, and rows of no project or conversation.

An id written short (the prefix layer) names only rows the caller sees, so a prefix of a row it does not see matches nothing.
Where an agent that the caller may not see acted, an answer gives `{"kind":"system","id":"dispatch"}` as its actor.
A field that holds such an agent's id as text, such as the `session` of a step or a check result, a handoff's `step_session` or an issue's `route_holder`, is empty, null or left out.
A message's `in_reply_to` and `broadcast_id` and a node's `parent` are null where the caller may not see what they name.
A text, a route or a target that somebody typed stays as it was typed, also where it names a hidden agent or issue.
An event feed that is kept is keyed by the projects its caller sees.
A kept comment list is shared by the full members who see the same projects, and a limited member has a list of their own.
A limited member's event feed includes a person in `thread_logins` only if that person is visible on a readable item in the event's project now.
This also applies to older pages: adding or removing the naming evidence can change the people listed on a stored event.
Limited feeds are not cached.
Mentions count only when the write recorded their source; a routing subscription alone does not count.

Dispatch omits the routing list from agent-topic envelopes.
It keeps the stored list for browser updates and authorized event-log reads.

## Session scope

The session check holds each row classed *the calling session's* whose path names a session and whose caller rule is `callerOwnSession`
— the upload into an agent's conversation, `POST /api/v1/agents/{session_id}/artifacts` and `POST /api/v2/agents/{session_id}/artifacts` — to the session the caller's credential proved:
addressing another session's conversation is `403 SESSION_SCOPE`, naming the route and the session addressed and pointing at `GET /api/v1/whoami` for the session the credential acts for.
The route's caller gate makes it, from the path value as sent, before any layer reads the request's query, body or path ids, and after the gate's scope part and the Dispatch-Login and sign-in checks (`gateCallerRule`); `register` refuses a row whose path names a session and whose rule holds no session (`callerRuleRefusals`).
A row whose rule is `callerPerson` or `callerPersonApprove`, such as `POST /api/v1/agents/{session_id}/messages` and `PUT /api/v1/me/agents/{session_id}/state`, is a person's own write into another session's conversation, and the check passes it whatever session the credential proved.
Only a broker-issued token proves a session;
a cookie, a personal token, a Kubernetes service-account token and the shared token prove none and are untouched, so a person still uploads into the conversation they name.

## Sign-in required

The sign-in check admits service writes under `named` and `public`.
It also admits `deploys` on routes that declare `DeploysScope`, which limits that token to the two deploy writes.
The `named` and `public` exceptions admit both kinds of [job token](#job-tokens) and the `named` exchange account token that names no person.
A [delegated token](#delegated-tokens) whose subject names a service and no person can also write because Dispatch reads its base scope as `named` (`oauthwire.BaseProjectScope`).
So it refuses an access token the broker issued to a machine nobody has signed in on, whose project scope is `person`, with `403 SIGN_IN_REQUIRED`, naming that service and `agent-secrets login`, the command that signs a person in on the machine.
The rule names the project scopes that write (`writingServiceScopes` in `internal/dispatch/api/project_scope.go`) and refuses every other, so it fails closed: a project scope the broker answers later is refused until this rule names it or `oauthwire.BaseProjectScope` reads it as one this rule names.
It stands in front of every mutating route whatever its class, just inside the scope part of the route's caller gate and the Dispatch-Login check, and outside the rest of the caller gate and the project check, so such a caller is told it may make no write at all rather than which session, which credential or which project the write it tried needs.
On an upload into another session's conversation it answers `403 SIGN_IN_REQUIRED` before the session check would answer `403 SESSION_SCOPE`.
Its reads are untouched: the machine reads everything its session may read, and what it may not do is write, because nobody signed in on that machine and no job entry lists it, so nobody stands behind the write.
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
The session check is a no-op only for a credential that proves no session
— a browser cookie, a personal agent token, a Kubernetes service-account token and the shared token; every broker-issued token proves its session, and the session check holds it to that session's own rows.
That is the rule and not a transitional measure: every caller that exists today writes exactly what it wrote before.
A read-only token may carry a project, as a token narrowed from one scoped to a project does.
Only a caller-introspection `POST` can take it past the limited-token gate to the write layers.
A job's `public` token carries no project either, so the project check is a no-op for it, and the session check holds it to the session it proved, as it holds every broker token.
A job's `named` token carries its one project, and the project check judges it as it judges a person's named token for that project.
>>>>>>> source

