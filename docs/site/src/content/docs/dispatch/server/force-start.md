---
title: Force start
---
## Force start

`DISPATCH_FORCE_START_OWNER` names the deployment owner's lowercase email, as Dispatch identifies that person.
Before serving, each boot seeds that person's explicit `force-start` grant if absent.
The grant records `deployment-configuration` as its giver, and the person need not have signed in yet.
Unset, no grant is seeded.
Each boot logs one seed outcome: `written`, `already_present`, or `unset`.
The insertion's affected-row count distinguishes a new grant from one already present.
Changing or unsetting this value does not revoke a stored grant.
A cookie request reads the person's current stored grant only when it requires or delegates `force-start`, or reports current authority: `GET /auth/whoami`, `GET /api/v1/whoami` and `GET /api/v2/me`.
The API keeps that grant or read error for the request alone.
The next request reads it afresh, so revocation takes effect without waiting for the cookie to expire.
Ordinary identity-only reads and writes send no grant lookup.
Other browser users, ordinary broker tokens and new personal tokens gain no `force-start` by default.

`GET /auth/whoami` answers `force_start`, always a boolean on this server.
It is true only when the signed-in person's current stored grant includes `force-start`, read anew on each request through `Store.PersonHoldsForceStart`.
The page's shared Force start control passively observes AuthGate's existing `whoAmIQuery` (`["whoami"]`), rather than sending another request.
It appears only for a successful answer with `force_start === true`.
An older server omits the field, and the control stays hidden without a fallback read.
A failed refresh hides the control even when the query cache retains a previous grant.
A failed grant read is `503 EVENT_HEAD_READ_FAILED`, never `200` with a true, false or missing flag.
The Force start POST still checks the scope of its own credential.

`POST /api/v2/issues/{key}/force-start-requests` creates a request in the collection.
It requires only the `force-start` operation scope, with ordinary authentication, project access and read-only protections.
It accepts an optional body actor for attribution, never for authority.
An unconfigured project is `404 LEGION_NOT_CONFIGURED` before any request or event is created.
A configured daemon that cannot be reached produces no fabricated refusal.
The POST and the decision `PUT` below both answer a [delegated token](/legion/dispatch/server/credentials-and-scopes/#delegated-tokens) `403 DELEGATION_ONLY_TOKEN`.

The request and `issue.force_start_requested` commit together.
The authorization record contains `request_id`, `project`, `issue`, `last_seq`, raw `labels`, `actor`, `credential_kind`, resolved `scopes`, `created_at` and `deadline`.
`last_seq` is the sequence of that exact request event.
`credential_kind` is `cookie`, `personal_token` or `broker_token`.
A cookie records its owner and no act.
A personal token records its owner, token id and token name.
A broker token records its owner and credential-proven session.
A session named only by a query or body remains unproven in `actor.act`, and enters no proven-session field.
No credential secret or hash enters the record.

The request window is 60 seconds, from `FORCE_START_REQUEST_WINDOW_MS` in `packages/contracts`, generated into Go as `contracts.ForceStartRequestWindow`.
The POST waits for the stored daemon decision through the cross-process database event relay, subscribing before its final read.
A wake supplies no decision of its own.
The create returns HTTP 201 with `{request_id, issue, state, generation?}`.
The state is `started`, `refused` or `pending`.
Refused also carries `code` and `message` naming the prerequisite.
No observed decision within the window returns the created request in `pending`, with its id and no outcome or invented prerequisite refusal.
A disconnected caller receives no terminal outcome.

`GET /api/v2/issues/{key}/force-start-requests/{request_id}` requires the issue's ordinary read access, not Force start permission.
It returns `{request, result}`, with `result: null` while pending, even after the deadline.
A terminal result contains `request_id`, `issue`, `state` and any known `generation`, with `code` and `message` for refused.
This read creates no operation and writes nothing.
The POST's `Idempotency-Key` binds that same request id through `request_keys` in the authorization transaction.
A repeated keyed action recovers its current state even when the first answer was pending or lost after commit.
A stored 201 pending answer never freezes the later state.

`PUT /api/v2/issues/{key}/force-start-requests/{request_id}/state` publishes the daemon's durable decision.
Its body is a union keyed by `state`: `started` or `refused`, with optional `generation`.
Refused requires the prerequisite `code` and `message`.
Pending is not a daemon decision and is `400 STATE_INVALID` on this transition.
Only the broker-proven `legion-daemon:<PROJECT>` session for the issue's own project, holding `legion-status`, can write it.
Compatibility settings and role-holder grants do not widen that rule (`ownProjectDaemon`).
`gateForceStartPublisher` answers a keyed `PUT` from a caller that is not the issue's own project daemon `404 ISSUE_NOT_FOUND` for an issue no one has or one of a private project, and `403 ROLE_HOLDER_FORBIDDEN` otherwise (`forceStartPublisher`), before its `Idempotency-Key` is looked up, claimed or replayed, so it keeps nothing under that key.
The daemon publishes under `legion-force-start:<request id>`, and a key belongs to its caller's owner, not its session ([keyed writes](/legion/dispatch/server/keyed-writes/)), so without that check another session of the daemon's owner that sent the `PUT` first would have its refusal kept under the daemon's key for 24 hours, and the daemon's own publication would be answered that refusal or `422 KEY_REUSED`.
An unkeyed `PUT` is held to the same check by its handler (`forceStartPublisher`), and the daemon's own repeat under its key is answered by the keyed layer's replay.
The first decision and `issue.force_start_decided` commit together.
The same decision returns unchanged, and a conflicting replacement is `409 FORCE_START_DECISION_CONFLICT`.
An already committed daemon decision is accepted after the request deadline.
Dispatch never rejudges eligibility or generation, so a stored started decision remains started across restarts and later generations.
Both transport events are quiet, with no routed-agent wake, and remain available to durable daemon intake and the event feed.

`GET /api/v2/force-start-grants` is an audit read of every actual `explicit_scope_grants` row.
Any authenticated credential may read it, including read-only, results-only, approve-only and credentials without Force start.
A read-only token that carries a cut is answered `403 AS_OF_TOKEN_NOT_SERVED` before the handler runs, as on every read that holds no past answer ([reads at a past time](/legion/dispatch/server/reads-at-a-past-time/)).
It uses the ordinary bounded `{items, total, limit, offset}` collection envelope.
The existing collection default and maximum limits apply, and pages enumerate every stored grant.
Each item has exactly `holder`, `granted_by` and `granted_at`.
The holder is `{person}` or `{token: {owner, id}}`.
No secret, hash, synthetic default or log-derived grant is returned.
Other methods, query values and request bodies cannot create or change a grant.
This exception admits no other read or write to a limited credential.

The request and decision tables are additive.
An image rollback leaves them and their stored decisions in place, although an older server has no recovery endpoint.
A pre-feature daemon may ignore the additive request event, but Dispatch never reports that acknowledgement as a start.
Successful starts require a daemon that implements the durable decision protocol.
Clients of this protocol must treat pending and refused as non-success, and retain a pending request's id for recovery.
