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
A broker token's socket closes at that check once the broker's answer gives the token other rights than the socket was opened with, a lost project among them, because the socket would keep the old ones.
An open event stream, such as a command run's, ends for the same reason.
An open document's socket also reads every 6 seconds (`roomReadInterval`) whether its credential still reads the document's project, and closes once it does not.
A write whose body, GitHub read or archive check ends after its credential did is refused as that credential's next request is, and nothing of the caller's change is written.
The same holds for a write that waited for an issue, a document or another row in use: just before it commits, it asks about its credential again if the last answer is more than four seconds old, or one second for a broker token.
The broker gets one second to answer there, and without an answer the write is refused with `503 BROKER_UNAVAILABLE`, and nothing of the caller's change is written.
After either refusal, answers that Dispatch fetched from GitHub on the way can stay stored, such as those for the checks of a close.
An event stream whose caller no longer resolves ends with no `end` event.
A session named only in a request body is not proof of its author, so take the session of a broker-token write from the credential; for a run report that the project's daemon sends, Dispatch requires the session of the run's launch instead.
Compare the session that a path names with the one that the credential proves, whatever actor the body names, unless the route lets a credential that holds `person` act for another session: else a body that names the path's session could authorize another session, or replay its kept answer.
A message to a session, or a stop of its turn, needs `person` and is the person's own, so Dispatch does not compare the sessions.
A personal token gives that message no project, also where the token lists a single one.
An agent mark on `/api/v2` and an upload into a conversation are still held to the proven session.
A session that is itself the actor carries `proven: true` only where its credential proves it.
A personal token proves no session, so a request under it names the session that acts for its owner: in the body's `actor`, in `session=` on a route that acts as the person or, without the person scope, reads a direct conversation, in the path of a session's answers when it lacks the person scope (they carry the session's direct messages), or, when it holds the person scope, in the path of a follower or subscriber route.
Dispatch records the person of each session a secrets-broker token proves (`session_owners`), and a session acts for the newest of them.
A token of an earlier person does not give the session back while another person holds its name.
A personal token that names a session acting for another person is `403 ACTOR_SESSION_MISMATCH`, which names neither the session nor its person and points at `GET /api/v1/whoami`.
A session of the token's own person is taken from any machine, and so is a session no broker token proved.
A Legion daemon's session, `legion-daemon:<PROJECT>`, is the exception: no personal token may name one, and each gets the same `403 ACTOR_SESSION_MISMATCH`, whether or not the project or its daemon exists.
The events of a direct conversation carry its words, so the event log (`GET /api/v1/events/log`, `GET /api/v2/events`) and the events view of `GET /ws/live` follow the same rule for a credential that names a person and lacks the person scope: they leave out each event of a direct conversation with a session that acts for another person, with no refusal.
A secrets-broker token still reads the events its own session took part in: a conversation with that session, an event the session wrote, or a message delivered to it.
The shared token and a service-account token name no person, so this rule does not judge them.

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

## Workload tokens

A workload that holds no broker token, such as an Agent Substrate actor, signs in with its own token from an issuer that `DISPATCH_WORKLOAD_ISSUERS` lists.
It presents the token as `Authorization: DPoP <token>` with its proof, and names its session in the `Workload-Session` header.
Dispatch verifies the token itself and asks the broker nothing for it.
It admits the session only where the session's registered assignment (`session_assignments`) names the token's workload, account and principal, and where the proof is signed with the key that the assignment names.
A person's account acts as the person; a project's account acts for that one project and no person.
A broker token's session that a registered assignment names is held to that assignment too.
Each request reads the assignment again, so a move or a release refuses the old assignment from its commit; a write that checks its caller in its own transaction reads the row under its share lock, so a move waits for that write.
An open socket closes at its next check of its caller after a move of its session, also a move that `session_moves` records.
The refusals are `401 WORKLOAD_TOKEN_INVALID`, `403 WORKLOAD_ACCOUNT_NOT_LISTED`, `401 WORKLOAD_SESSION_NOT_NAMED`, `403 ASSIGNMENT_MISSING` and `403 ASSIGNMENT_MISMATCH`, and, with `Retry-After`, `503 ASSIGNMENT_FENCING`, `503 ASSIGNMENTS_UNAVAILABLE` and `503 WORKLOAD_ISSUER_UNAVAILABLE`.
[Workload sessions](/legion/dispatch/server/workload-sessions/) gives the settings, the owner's registration routes and the order of a move.

## Read-only tokens

The GitHub reads of a read-only token's results read (`GET /api/v1/issues/{key}/results` or `GET /api/v2/issues/{key}/checks`) spend the GitHub App installation's rate limit, the one the writers' reads, the delivery reconcile and, in legacy serving, the CI reconcile spend; with `DISPATCH_GITHUB_READ_BROKER_PROFILE` set, they spend the budget of the token that the broker releases instead, but in legacy serving the check runs then cannot be read.
GitHub gives an installation at least 5,000 REST requests an hour and reports the budget in `X-RateLimit-Limit`.
A poll every N seconds of an issue whose read makes R charged reads costs R × 3600 / N of them an hour; GitHub charges no `304` against that budget.
Use the measured per-poll request count when caches or issue state change it.
Repeated results reads can exhaust that budget and hold its other callers off GitHub.
The undo is to end the poll, or to end the read-only token, by its kind.
The person whose token, sign-in or login it is has to send each of the first three revokes, but an administrator can revoke any personal token:

- Revoke a personal token with `DELETE /api/v2/tokens/{id}`: your own, or anyone's as a full member whom `DISPATCH_ADMINS` names.
  For anyone's, the credential lists no project and is no approve-only token.
  The token's owner then sees in Settings who revoked it and when.
  The read role finds the id by the token's first characters after `dsp_`: `select id, owner, name from agent_tokens where prefix = '<8 characters>'`, and the same on `agent_read_tokens`.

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

A caller-introspection route also admits the read-only token of the `dispatch-judge` or `legion-full-suite-publisher` service, although each of these two services may otherwise call only the few reads whose declarations state `Judge` or `PublisherReads`.
On `/api/v2`, `Judge` also lists the whole queries that the `dispatch-judge` token may send, because a query of these reads can ask for another document or for more of an issue or an ask.

## Deploy tokens

For a deployment recorder, configure `BROKER_EXCHANGE_DEPLOY_WORKFLOWS` for the reusable recorder that the caller workflow calls, or for a job of the caller workflow itself with the recorder `-` and the GitHub environments reserved for that job.
A `-` recorder without environments is refused, because the environment is what tells that job from the workflow's other jobs.
An entry can also list the GitHub events that may start the run, such as `schedule` and `workflow_dispatch`; a run started by another event gets no token.
The [broker configuration reference](/legion/broker/reference/config/) gives the entry's required identity fields.
Give the recorder a fixed session with no `=`, since no row can name one that holds it, and grant its verified caller service and that session the repository and program pairs it records through `DISPATCH_DEPLOY_RECORDER_ROWS` in the [Dispatch configuration reference](/legion/dispatch/reference/configuration/).
For the permitted routes, read the `DeploysScope` declarations and the caller-introspection routes, which declare `CallerIntrospection`, under [`internal/dispatch/api`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/api); the generated [HTTP API reference](/legion/dispatch/reference/api/) and [HTTP API v1 reference](/legion/dispatch/reference/api-v1/) give their contracts.

## Approve-only tokens

Approve-only tokens cannot mint or update personal tokens because that would put an approve credential on the box.
Keep the approve-only ask-kind check outside keyed replay, so a token cannot receive a stored answer to a non-approval ask or claim its key.

Keep delegated request keys separate by subject session and acting session, so neither an ordinary token nor another delegated subject of the same owner can replay the recorded actor.
Refuse a delegated comment on an issue or a document whose authored prose names a session or role that would receive delivery.
Links in quotes, code and footnote definitions remain citations.
A reply to the token's own delivery sends to nobody named in its body.
A delegated JSON write accepts only the members its operation permits.
A delegated body that is not one JSON object, such as a list, a string or an object with more text after it, is refused with `400 INVALID_JSON` before that rule applies.
`null` counts as an object with no members, so the operation refuses it for what it lacks.
Keep each GET whose read class writes state closed to a delegated token, because what it writes is none of the text answers that the token may write.

For command-plan review and reversal, use your own current sign-in in a browser, including when retrying a keyed request.
An agent token is not a substitute, whatever scopes it holds; see the current-sign-in routes in the [HTTP API reference](/legion/dispatch/reference/api/).

## Legion status scope

Removing a Legion issue's `legion` label requires a person or the project's proven controller.
With `proven_sessions` enabled, changing the parent of Legion work or moving it to `triage`, `icebox`, `backlog` or `done` generally requires the same authority.
A proven managing architect can park an active child, resume an eligible park it made in the same session, or move work within its own Legion tree.
The parent-status rule also covers child status and root backlog moves in listed projects.
[Statuses](/legion/dispatch/issues-and-projects/#statuses)

## Project scope

A write to a project's object by a broker token of project scope `named`, or of results alone, that names one project is refused where its target resolves to no project, or to nothing.
A token that acts for a person is refused the same way where its target is in a private project that the person does not see, although the token names that project.
A results token writes for the project, so this check does not ask what the person of its entry sees.
A Legion daemon's own token sees the project that it names in every read and every write, whoever the person of its entry is, and no other private project.
A route that refuses a restricted member refuses the daemon whose entry names that member too.
A personal token that lists one project, or a person's own broker token of project scope `person`, is not refused there.
A `named` token that lost its one project stays held to that rule: it is refused each write of the whole deployment, and it reaches public projects at most.
A lost project is one that the broker's answer names in `issued_projects` and leaves out of `projects`.
A results token that lost its project writes no result.
A restricted member's token that lost every project that it listed reaches no project, whatever its project scope.
Judge such a token by the lost list and never by its empty one, because an empty list also belongs to an account that never had a project and writes the whole deployment as its service.
A personal token that lists projects cannot make itself a token without that limit: it makes no writing token without `projects`, and gives a token that lists none no new scope.
Both answer `400 PROJECTS_REQUIRED`.
The project check gives a missing target and an out-of-list private target one refusal, so the refusal itself does not disclose that private object.
Check the body's project, parent and dependency targets before resolving an imported issue or running a near-copy check, so a rejected private target neither exposes an existing issue nor leaves a check record.
The check also comes before a `PATCH` settles the documents of an issue that it closes, so a key that the body adds gets one answer, private or missing, whatever else the body holds.
Do not treat that as a general existence guarantee: an admitted target can still reach later checks that answer differently from a missing target.
Use PostgreSQL-compatible UUID handling in project resolvers: PostgreSQL also accepts hyphens after groups of four digits, so a stricter Go parser can miss a row the handler addresses.
For an ask that the caller cannot see, or a comment's create on an issue that they cannot see, the request goes on with the row marked missing rather than answering `404` at the gate: a refusal that the route makes before it reads the row, and the answer that its `Idempotency-Key` keeps, must be the missing row's, or the difference would show that the row exists.
A key that no issue has at that check is marked too, so a comment's create gets the answer for a missing issue even if the issue is created while the request runs.
The gate admits every full member to a `sightUntilPrivate` route, so the route's own checks, or those of the layer that holds its documents or asks, must hold its rows.
`GET /api/v2/me/answers` refuses restricted members, and lists and counts an answer or reply only while the caller's credential can read both its project and its ask; an answer item carries the id of its event as both `event_id` and `answer_event_id`.
