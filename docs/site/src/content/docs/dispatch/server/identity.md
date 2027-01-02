---
title: Identity
---
## Identity

Keep the signing keys and origin settings consistent across processes so a sign-in started on one can complete on another.
A request's hourly re-confirmation is measured on the database's clock (`people.confirmed_at`), so processes whose wall clocks differ agree on when it lapses; the push sender first compares that column with its own clock.
The code exchange must use the callback URL the sign-in started with.
Register the callback of the canonical origin and of each served origin with the sign-in client.
An issuer's authorization code is single-use.

The issuer's `token_endpoint_auth_methods_supported` describes its endpoint, not the method registered for an individual client.
A client registered for `client_secret_post` alone cannot use Dispatch with an issuer that advertises `client_secret_basic` and holds a client to its registered method, because Dispatch selects Basic from that list: its sign-ins fail with `invalid_client`, and its refreshes answer `503 SIGNIN_UNAVAILABLE`.
An issuer that lists neither method is asked by Basic and, where it refuses, by form, until one of them has worked in the process, so its slow refusal can pass a refresh's time limit and leave the person signed in.
A Cognito app client with a secret accepts both methods; Google's discovery document names both, and a 2026-11-21 probe of Google's installed-app client accepted both (no web client was probed).

Through a Cognito pool, remove the pool user for a reassigned address from `DISPATCH_SIGNIN_GROUP` or disable it: group mode ends no session because the account subject changed, so reassignment alone does not end the old holder's cookies.
The address's new holder has the same login, as the same pool user or as another, so before the new holder can sign in, end the old holder's sessions: `update user_sessions set generation = generation + 1 where login = '<address>'`, with the address in lower case; on `UPDATE 0`, check its spelling.
Then revoke the old holder's personal tokens, which outlive the sessions: `update agent_tokens set revoked_at = now() where owner = '<address>' and revoked_at is null`, and the same on `agent_read_tokens`.
Run both again ten seconds later, because a process can accept an ended session from its cache for a few seconds (`IdentityCacheTTL`), and a token made in that time escapes the first run.
In place of the token updates, an administrator (one whom `DISPATCH_ADMINS` names, or under `DISPATCH_ROLE_FRONT=enforce` a member of the role front's admin group) can revoke each token with [`DELETE /api/v2/tokens/{id}`](/legion/dispatch/server/credentials-and-scopes/), which also records who revoked it.
The old holder's machine logins and `agent-secrets login` sign-ins stay too: the new holder revokes both once signed in ([End a machine's login](/legion/broker/guides/revoke-a-session/#end-a-machines-login), [End your sign-in on a machine](/legion/broker/guides/revoke-a-session/#end-your-sign-in-on-a-machine)).
End the old holder's sessions on the broker's approval page with `envoy-broker end-sessions <address>` ([Ending a person's sessions](/legion/broker/operate/#ending-a-persons-sessions)).
Give the new holder another pool user: the same one keeps the old holder's linked GitHub account.

A refresh token stored in plain text can be redeemed with a copy of the row and the app client's secret; deleting the row does not revoke that copy.

Of the errors that a refresh can answer, only `invalid_grant` with status `400` or `401` ends the person's sessions, because an issuer gives it for a refresh token that expired, was revoked or was issued to another client ([RFC 6749, section 5.2](https://www.rfc-editor.org/rfc/rfc6749#section-5.2)); any other failure can be an outage of the issuer, or its refusal of Dispatch's own client, which lasts until the client's settings are corrected.
A refresh whose claims name another email, or no longer an admitted member, ends them too.
Neither ends a session once the refresh token it judged is no longer the stored one, as after a newer sign-in.
Signing out of Dispatch ends only Dispatch's session, not the issuer's.
Retirement protects backups only for tokens it actually revokes.
A token removed from `people` by a logout, or by a sign-in that did not revoke it (a sign-in revokes only a token stored in plain text), remains redeemable at the issuer until it expires or is revoked there.
If a sign-in logs that it replaced a refresh token the pool did not revoke, have that person's tokens revoked by the issuer that gave them, in a Cognito pool with a global sign-out (`AdminUserGlobalSignOut`) and at Google by removing Dispatch's access, since a plain sign-out revokes none; the retirement pass cannot find the replaced token.

Rotate `DISPATCH_SIGNING_KEY` in three steps, rolling each to every process before the next:
(a) add the new key second; (b) move it first; (c) remove the old key no sooner than the session cookie's lifetime after (b), as given by `auth.SessionMaxAgeSeconds`; a GitHub account linked before (b) whose tokens Dispatch did not refresh after it must then be linked again, and shows as connected, so tell its owner.
This overlap lets a process accept cookies from peers still on the preceding step.
Do not first rotate in the release that introduces key sets: that signs people out.
Removing a signing key revokes no refresh token at the issuer.
After a key leak, do step (c) as soon as (b) has rolled, because until then the key's holder can sign a session cookie for any person.
Then revoke every personal token created since the leak (`agent_tokens`, `agent_read_tokens`), delete every push subscription (`delete from push_subscriptions`), and have each person revoke any machine login that they did not make.
Delete the old subscriptions too: a browser registered before the leak can be moved to another person and keeps its `created_at`.
A person's own browser registers again when they next open Dispatch in it.
Have the issuer revoke each person's refresh tokens (at Google, remove Dispatch's access, since a sign-out leaves them), and have people revoke Dispatch's access at GitHub itself, not with **Disconnect GitHub**, which after (c) revokes nothing there: a holder of a backup and the old key can still use a GitHub access token sealed under it and, with the client's secret, redeem a refresh token, until they expire or are revoked.

With IAP, use its signed assertion rather than its unsigned identity headers: a caller that bypasses IAP can supply the unsigned headers itself.
An IAP assertion carries no `email_verified`; Google's guide says to use its `email` in place of the unsigned header.
Google's guide names no `nbf` among its claims either, so an assertion without one is complete.
`IAPClockSkew` is the skew that the guide tells an app to allow for `exp` and `iat`.
An assertion whose signature, issuer or audience does not verify logs only its reason class, because an unverified assertion's `iss` and `aud` are chosen by its sender.
IAP publishes its keys at a fixed address and provides no discovery document ([Google's signed-header guide](https://cloud.google.com/iap/docs/signed-headers-howto)).

Under `DISPATCH_IDENTITY=iap`, leave every OAuth client whose tokens a box holds out of IAP's programmatic-access list.
Otherwise a process with the Google refresh token kept by `agent-secrets login` can act as Dispatch's human caller and approve its own box request ([Google's programmatic-authentication guide](https://docs.cloud.google.com/iap/docs/authentication-howto)).
Neither Dispatch nor `envoy-infra` checks that list.

An IAP assertion does not prove same-origin browser intent: a browser can send IAP's cookie with another site's request, and IAP adds the assertion before forwarding it.
IAP controls when its admission changes take effect for a new request, and a socket already open lasts until the assertion that it opened with expires, about ten minutes; Dispatch's logout does not sign a person out of IAP.

To dev sign-in (`DISPATCH_DEV_SIGNIN`), a request that reaches the process looking local (`ssh -L`, `socat`, a proxy that rewrites `Host` and adds nothing) is indistinguishable from one that is.
Use a dedicated test database for dev sign-in, because tokens it mints and sign-outs it records affect every server that reads that database.

## The role front

`DISPATCH_ROLE_FRONT` says whether an Envoy and Open Policy Agent front in front of Dispatch decides which services may call it.
Unset or `off`, Dispatch reads no `x-theorem-roles` header, and the service lists (`DISPATCH_ACCESS_ACCOUNTS`, `DISPATCH_PROJECT_REPOSITORY_READERS`, `DISPATCH_SESSION_MOVE_CONSUMERS`, `DISPATCH_PRIVACY_STORES`) and `DISPATCH_ADMINS` decide, as before.
Under `enforce`, a verified service-account token is admitted only with the roles the front put in `x-theorem-roles`: `access-read`, `repo-read`, `session-move` (which also covers the legacy move's watch) and `privacy-<store>` take the place of those lists.
A request with no such header, or with two, is `401`.
Dispatch refuses a token with no subject, and a Google ID token of a workload principal (`DISPATCH_ROLE_PRINCIPAL_PREFIX`) or of no verified email address, because a workload acts only through the front's mapping of its Kubernetes token.
Set `DISPATCH_ROLE_GROUP` to the group address form (`access-dispatch-{role}@<domain>`) and, for Google ID tokens, `DISPATCH_OIDC_GOOGLE_AUDIENCE`; `enforce` refuses to start without any service-token issuer.

Under `enforce`, the administrators are the members of the `admin` role's group, from the group set that the front's feed sends to `PUT /api/internal/groups` with the `group-set` role.
Dispatch keeps each group of the set as `workspace.<local part>`.
A set read from Google Workspace more than 15 minutes ago gives no member: the administrators' routes answer `503 GROUP_SET_STALE`, every other administrator check finds none, and Dispatch empties every `workspace.*` group until a fresh set arrives.
The NetworkPolicy must admit only the front to Dispatch's API port, or a caller that reaches Dispatch directly can set the header itself; the Google Cloud component renders that policy from `roleFrontPods` ([Dispatch inputs](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/docs/gcp-dispatch-inputs.md)).

## The caller header

Every answer to a request whose credential resolved carries `Dispatch-Caller`, the caller that credential resolved as: on both versions' routes, on `GET /auth/whoami`, `POST /auth/logout`, the RUM forward, the GitHub link's start and completion and `/api/github/rest/...`, and in the upgrade answer of `/ws/live` and `/ws/doc/{room}`; a `2xx`, a `304`, a refusal after the credential resolved and a keyed write's replay alike, each naming that request's own credential.
Its value is an RFC 9651 Dictionary whose members are the identity and cut `GET /api/v2/me` answers for the same credential, in that answer's order: `kind`, `person`, `session`, `service`, `project`, `project_scope`, `scopes`, `cut` and `sign_in_required`.
`member_kind`, the membership of the person the credential acts for, and `admin`, whether the caller's own browser sign-in is authorized to manage members, which `GET /api/v2/me` reads from the request's viewer, are not among them, so the header costs no read of its own.
`project_lost`, true in that answer for a token that was held to one project and lost it, is not among them either.
A member `GET /api/v2/me` answers null is left out.
A results-only credential omits its configured person from public identity and caller headers, including refusals after resolution; its internal authorization still uses that person.
A text is an sf-string (`"…"`), or a Display String (`%"…"`) where it is not printable ASCII; `cut` is the text `GET /api/v2/me` answers.
`scopes` is an Inner List of sf-strings, `()` for none, and `sign_in_required` a Boolean, which RFC 9651 writes as the key alone where it is true and `sign_in_required=?0` where it is false.
A personal token of `alice@example.com` holding `person` is answered `Dispatch-Caller: kind="agent", person="alice@example.com", scopes=("person"), sign_in_required=?0`.
A request that presents no credential, or whose credential is refused, gets no `Dispatch-Caller`, and neither does an answer of the sign-in routes (`/auth/start`, `/auth/callback`, `/auth/_dev/signin`), the GitHub link's callback and relay and the CSP reports, which read no credential the request presents, of the dashboard's files, or of an unknown path.
The fixed `INTERNAL` 500 that answers a handler's panic and the `REQUEST_TIMEOUT` 503 of a read past its bound carry it where the credential resolved first.
A request whose credential ends while it runs gets no `Dispatch-Caller` on its 401 either; where the later check of the credential fails without an answer, the refusal still names the caller.
A route whose handler reads no caller carries it where the request's credential resolved all the same: a personal token and a broker-issued token resolve on every route of the table, before its handler.
The header is set on each request's own answer and never kept with one, so a comment list answered from what the server kept and a keyed write's replay each name the caller of the request they answer.
Background socket credential checks cannot replace the caller admitted by the foreground upgrade.
A successful browser sign-in remains the caller when a later GitHub-link principal lookup fails; the failed lookup still returns an error.
It is read from the request's one resolution of its caller, so it costs no lookup and no database read of its own.
Each operation of both OpenAPI documents declares it on each of its answers.
A server of a release that predates the header answers without it.

Reusable HTTP responses vary on `Authorization`, `Cookie`, `X-Dispatch-User` and `X-Goog-IAP-JWT-Assertion`, including anonymous responses and `304` answers.
A response carrying `Dispatch-Caller` requires private revalidation, so a token whose scopes change cannot reuse an earlier caller without checking with Dispatch.
A public read with supplied credentials that do not resolve returns the full response instead of `304`, replacing any caller fields a private cache kept before the credential stopped resolving.
A refused read (`GET` or `HEAD`) that carries `Dispatch-Caller` is private and not stored.
A refused write that carries it is private and revalidated, as a successful answer is.
An existing `no-store` policy stays in effect for either.
Body validators, conditional status decisions and cached list bodies do not determine the caller header.
