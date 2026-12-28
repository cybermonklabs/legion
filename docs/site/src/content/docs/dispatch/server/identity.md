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
Do not first rotate in the release that introduces key sets, or roll back to a release that reads the set as one key while several keys are configured: that signs people out.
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

