---
title: Workload sessions at Envoy and Dispatch
---

A workload of an OIDC issuer that the deployment lists, such as an actor, signs in to Envoy and to Dispatch as a session with its own token and a proof of the session's key.
Neither service calls the secrets broker for it.
The session's owner registers where the session runs at each service, and each service admits the session only where its own record says it runs.
This page is the contract of that path: the configuration, the registration routes, the sign-in and the fence on a move.

## Configuration

Each service reads two settings.
Envoy's NATS auth service runs in the broker's process and reads its own two, with the same values as Envoy's listener.

| Service | Issuers | Accounts | Store |
| --- | --- | --- | --- |
| Envoy's listener | `ENVOY_WORKLOAD_ISSUERS` | `ENVOY_WORKLOAD_ACCOUNTS` | `ENVOY_LOGIN_DATABASE_URL`, the NATS login's database |
| Envoy's NATS auth service | `BROKER_NATS_WORKLOAD_ISSUERS` | `BROKER_NATS_WORKLOAD_ACCOUNTS` | the login's database, `BROKER_NATS_LOGIN_DATABASE_URL`, which these settings require |
| Dispatch | `DISPATCH_WORKLOAD_ISSUERS` | `DISPATCH_WORKLOAD_ACCOUNTS` | Dispatch's database |

- Issuers: whitespace-separated `<name>=<issuer URL>=<audience>=<account claim>=<instance claim>`, the form of the broker's `BROKER_OIDC_ISSUERS`.
  The audience is the service's own HTTPS origin on that stack.
  The claims are JSON Pointers: the account claim names the account (for an actor, its atespace) and the instance claim names the workload (for an actor, its UID).

- Accounts: whitespace-separated `oidc:<issuer name>:<account>=<principal>=<owner>`, one entry for each account.
  The principal is `person:<login>` or `project:<KEY>`, exactly one person or project.
  The owner is the service identity that alone registers the account's sessions.
  At Envoy it is a `system:serviceaccount:<namespace>:<name>` subject or a Google service account address.
  At Dispatch it is `<issuer name>/system:serviceaccount:<namespace>:<name>`, the issuer being an entry of `DISPATCH_OIDC_ISSUER`, or the subject alone where `DISPATCH_OIDC_ISSUER` is one bare URL.
  A person's account names theorem-session's watch; a project's account names that project's Legion daemon.

- Unset issuers turn the path off: no workload token is taken, the listener mounts no registration route, and Dispatch answers its routes `404 FEATURE_OFF`.
  Accounts without issuers, an account that names an unlisted issuer, an account listed twice, an owner or a principal of any other form are refused at start.

- The listener's workload sign-in and Dispatch's run in their verifier of secrets-broker tokens, so each needs that verifier's settings (the listener's broker-token settings, Dispatch's `DISPATCH_AGENT_SECRETS_URL`), though neither calls the broker for a workload token.
  The listener also needs `ENVOY_LOGIN_DATABASE_URL`.

- The NATS auth service needs `BROKER_NATS_URLS`, `BROKER_NATS_LOGIN_DATABASE_URL` and `BROKER_NATS_SERVER_NAMES` with the `connection-cut` entry of `BROKER_NATS_SERVICES`, and the broker refuses to start with the issuers and without any of them.
  Each admission waits for the cut of the assignment before it (below), and only the broker's connection cut finishes one: without it, each sign-in would be refused `ASSIGNMENT_FENCING` for ever.

## Registering an assignment

| | Envoy | Dispatch |
| --- | --- | --- |
| Register | `POST /v1/session-assignments` on the listener's API | `POST /api/session-assignments` |
| Release | `POST /v1/session-assignments/release` | `POST /api/session-assignments/release` |
| Caller | `Authorization: Bearer` the owner's own token, which the listener verifies (`ENVOY_OIDC_ISSUER` and `ENVOY_OIDC_AUDIENCE`, or `ENVOY_GOOGLE_AUDIENCE`); where `ENVOY_OIDC_ACCOUNTS` lists accounts, the owner must be one of them | `Authorization: Bearer` the owner's own service-account token, which `DISPATCH_OIDC_ISSUER` verifies |

The caller must be the owner that the accounts setting names for the body's `account`.
A project's controller, another project's daemon and the workload itself are refused `403 OWNER_NOT_LISTED`.

The body is JSON with exactly these members, the names of the broker's `POST /v1/oauth/exchange/pod-sessions` where they mean the same:

| Member | Meaning |
| --- | --- |
| `session` | The session name. |
| `principal` | `person:<login>` or `project:<KEY>`: must equal the account's principal. |
| `runtime` | `actor` for a workload of a listed issuer, or `pod` for a pod whose secrets-broker token attests its Sandbox. |
| `issuer` | The URL of a listed issuer. For `pod`, the issuer of the account that authorizes the owner. |
| `account` | The account claim's value, the atespace, under that issuer. |
| `workload_uid` | For `actor`, the value of the token's instance claim; for `pod`, the pod's Sandbox UID. |
| `thumbprint` | The RFC 7638 SHA-256 thumbprint, base64url with no padding (43 characters), of the public key of the session's proof. Required for `actor`; for `pod`, optional and checked against the key the broker token is bound to. |
| `generation` | The owner's order of its writes for the session, 0 or more. |

The answer `200` is the assignment as stored: the same members, `released`, `applied` (whether this write changed the row), and `in_force_at` (from when the assignment is admitted, RFC 3339, by the database's clock).

Order of writes: one write of a session at a time (a row lock).
A write of a lower generation than the stored one changes nothing and is answered the stored row with `applied: false`, so a late write is harmless.
A write of the same generation with the same members is answered with `applied: false`; with other members it is `409 GENERATION_REUSED`.
A write of a higher generation is applied.
A session belongs to the account of its first registration: a write that names another account is `409 SESSION_HELD_BY_ANOTHER_ACCOUNT`.

A registration takes only a name of the account's own person or project.
It refuses a Legion daemon's session name (`legion-daemon:<project>`) and a name that opens `pod/`, for `actor` and for `pod`: no owner registers either.
At each registration it also refuses a name that the service's own record ties to another person, another project or a service.
At Dispatch that is a session that a person other than the account's person proved (`session_owners`); for a project's account, whose sessions act for no person, it is a session that any person proved.
At Envoy it is a session whose known-session record names another person, another project or a service, a session of no broker token, or a session whose principal the record does not hold.
A session that neither record names is free to register.

Release: the body is `{"sessions": [...]}`, 1 to 4096 names.
Each named session whose account the caller owns is released, as a move to nowhere (below).
The answer is `200 {"sessions": <names asked>, "released": <rows released>}`; a repeat answers the same.
A later registration of a released session applies only at a generation above the released row's; one at the released generation changes nothing, so a write sent before the release does not bring the session back.
Each service refuses a released session `ASSIGNMENT_MISSING`, a pod's session too.

Refusals, each `{code, error}`:

| Status | Code | When |
| --- | --- | --- |
| 400 | `INVALID_REQUEST` | The body is not the JSON object above. |
| 401 | the service's own | No caller credential, or one it does not verify: at Dispatch `UNAUTHORIZED` or `OIDC_TOKEN_INVALID`, and `503 OIDC_ISSUER_UNAVAILABLE` while the issuer cannot be read. |
| 400 | `SESSION_INVALID` | The session name is empty, not printable, holds white space, `*` or `>`, or is longer than 200 bytes: the broker's rule for a session name. |
| 400 | `SESSION_RESERVED` | The session name is a Legion daemon's (`legion-daemon:`) or opens `pod/`. |
| 400 | `RUNTIME_INVALID` | `runtime` is neither `actor` nor `pod`, or it is `pod` under a project's account, which has no pod. |
| 400 | `WORKLOAD_UID_INVALID` | `workload_uid` is empty or longer than 256 bytes, or holds white space. |
| 400 | `THUMBPRINT_INVALID` | `thumbprint` is not 43 base64url characters. |
| 400 | `THUMBPRINT_REQUIRED` | `runtime` is `actor` and `thumbprint` is empty. |
| 400 | `GENERATION_INVALID` | `generation` is negative. |
| 403 | `ISSUER_NOT_LISTED` | `issuer` is no listed issuer's URL. |
| 403 | `ACCOUNT_NOT_LISTED` | No accounts entry names `issuer` and `account`. |
| 403 | `PRINCIPAL_NOT_LISTED` | `principal` is not the account's principal. |
| 403 | `OWNER_NOT_LISTED` | The caller is not the account's owner. |
| 409 | `SESSION_HELD_BY_ANOTHER_ACCOUNT` | The session is registered under another account. |
| 409 | `SESSION_OF_ANOTHER_OWNER` | The service's record ties the session to another person, another project or a service. |
| 409 | `GENERATION_REUSED` | The same generation with other members. |
| 400 | `SESSIONS_INVALID` | A release names no session or more than 4096. |
| 503 | `ASSIGNMENTS_UNAVAILABLE` | The store, or the record of whose sessions these are, could not be read or written; retry after `Retry-After`. |

## Signing in

A workload session presents its token for that service's audience and names its session:

| | Token | Session | Proof |
| --- | --- | --- | --- |
| Envoy's listener and Dispatch | `Authorization: DPoP <token>` | `Workload-Session: <name>` | `DPoP: <proof>`, RFC 9449, over the request, with `ath` of the token |
| Envoy's NATS | CONNECT `auth_token` | CONNECT `user`: `workload-session:<name>` | CONNECT `sig`: the connection proof a broker-token session sends, over the hub's nonce |

Each service verifies the token against its own issuers (signature by the issuer's published keys, `iss`, its own audience, `exp` and `nbf`), reads the account from the account claim and the workload from the instance claim, and reads the account's entry and the session's assignment.
The proof must be signed by the key whose thumbprint the assignment names: Envoy checks it as `decideSession` checks a broker token's connection proof (`VerifyConnectionProof`), and the listener and Dispatch as `VerifyHeld` checks a broker token's DPoP proof.
A person's account gives the session of that person, as a pod's session of that person is given, with no approval right: each service marks it as a person's pod, so Dispatch refuses it the person's own decisions (`403 PERSON_POD_TOKEN`) as it refuses a pod.
A project's account gives a session held to that one project, with no person and no service; where a caller is named by its person or its service (Idempotency-Keys, the listener's relay sockets, the access log), such a session is named by its principal, `project:<KEY>`, which every session of the project shares.
At Envoy the session's authority, from which its context id and its role sends follow, is for a person's account the one a person's pod's token states with no projects: scope `person`, owner `theorem-session`, `on_behalf_of` `person:<login>`.
For a project's account it is scope `named` with the one project, owner `legion-<project token>` as for a session of that project's Legion daemon, and `on_behalf_of` the account's principal, `project:<KEY>`.

An actor's session runs on the `legacy` mail path alone.
Its answer names no path and no program, so Envoy's NATS auth service reads it as a program that knows `legacy` only.
A session whose stored path is `native` would sign in with two subscribes and no publish, and servers that let in `native` alone would refuse it.
So do not move a session on `native` to an actor yet.

| Refusal | Dispatch | Envoy's listener (log reason) | Envoy's NATS refusal label |
| --- | --- | --- | --- |
| The token is not of a listed issuer, or its signature, audience, `exp` or `nbf` fails | `401 WORKLOAD_TOKEN_INVALID` | `401 BROKER_TOKEN_NOT_ACTIVE` (`not_active`) | `workload_token_invalid` |
| No accounts entry names its account | `403 WORKLOAD_ACCOUNT_NOT_LISTED` | `401` (`not_a_session`) | `workload_account_not_listed` |
| It names no session | `401 WORKLOAD_SESSION_NOT_NAMED` | `401` (`not_a_session`) | `workload_session_not_named` |
| No assignment, or a released one | `403 ASSIGNMENT_MISSING` | `401` (`not_a_session`) | `assignment_missing` |
| The assignment names another runtime, issuer, account, workload or principal | `403 ASSIGNMENT_MISMATCH` | `401` (`not_a_session`) | `assignment_mismatch` |
| The move is recorded and the old session's refusal is not yet in force | `503 ASSIGNMENT_FENCING`, `Retry-After` | `503 ASSIGNMENT_FENCING`, `Retry-After` (`unavailable`) | `assignment_fencing` |
| No proof | `401 BROKER_TOKEN_PROOF_INVALID` | `401` (`proof_invalid`) | `proof_invalid` |
| A proof by a key the assignment does not name | `401 BROKER_TOKEN_KEY_MISMATCH` | `401` (`key_mismatch`) | `key_mismatch` |
| The store cannot be read | `503 ASSIGNMENTS_UNAVAILABLE`, `Retry-After` | `503 ASSIGNMENTS_UNAVAILABLE`, `Retry-After` (`unavailable`) | `assignment_unread` |
| The issuer's keys cannot be read | `503 WORKLOAD_ISSUER_UNAVAILABLE`, `Retry-After` | `503 identity_unchecked`, `Retry-After` (`unavailable`) | `workload_issuer_unread` |

A session of a pod keeps its broker token.
Where its session has an assignment, each service admits it only while that assignment is in force, names `runtime: pod`, and names the Sandbox and the person that the broker attests (and the key, where it names one); otherwise it is refused as `ASSIGNMENT_MISMATCH`.
A session with no assignment is admitted as before.

## The fence on a move

A session's first registration, a write that changes `runtime`, `workload_uid`, `thumbprint` or `principal`, a registration over a released row, and a release are moves.
Each service fences on its own record; the owner registers the move at each service apart.

1. The transaction that records the move refuses the old assignment from its commit: each request reads the row again, whatever answer its holder keeps.
   At Dispatch a write that checks its caller in its own transaction reads the row under its share lock, so the move waits for that write, and a write that starts after the move reads the moved row.
   At Envoy the same transaction writes a connection cut for the old assignment: each NATS connection of a session carries a label of the assignment it was admitted under, and the cut ends those connections at every hub server.
   At both, open sockets of the old session end at their next check of their caller; at Dispatch that check also reads the session's current move (`session_moves`).

2. The new assignment is admitted only from `in_force_at`, which is the commit plus the service's hold: 30 seconds at Envoy, longer than the listener's relay socket check (20 seconds), and 10 seconds at Dispatch, longer than any answer a holder keeps.
   At Envoy it is also admitted only once the cut of every earlier assignment of the session is finished.
   Until then the new session is refused `ASSIGNMENT_FENCING` and gets no grant.

3. Until a service records the move, its row names the old assignment: it admits the old session and refuses the new one `ASSIGNMENT_MISMATCH`.

So no service admits both sessions at one time, once every replica runs with the settings.
While the settings roll out, a connection that a replica admitted before it had them carries no label of an assignment, so no cut ends it, and a replica without them admits the old session after a move.
So register no session until ten minutes after the last replica of each of the three services (Envoy's listener, Envoy's NATS auth service and Dispatch) runs with the settings: ten minutes is the longest a NATS login lasts.
A move back is the same rule in the other direction.
