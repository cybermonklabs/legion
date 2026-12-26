---
title: Identity
---
## Identity

- A sign-in in flight (its state, its nonce, the page it returns to and when it lapses, ten minutes after it started) travels in the browser's `dispatch_oauth_state` cookie, signed under a key derived from the current signing key for that purpose alone, and no process keeps it:
  a sign-in one process started completes on whichever process the issuer's redirect reaches, given the same `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` on every process:
  the exchange must send the callback URL the sign-in started with, and each process builds it from the address the request's `Host` names among those settings (see `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` in the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), or without `DISPATCH_SERVER_URL` from the request's `Host`.
  Each sign-in completes at most once: the issuer's code is single-use, and the exchange accepts only an ID token carrying the cookie's nonce.

- Through a shared Cognito sign-in pool (`DISPATCH_SIGNIN_GROUP`), the callback names the person by the email in their pool username (`<provider>_<email>`, for a provider the ID token's `identities` names), never by the `email` claim, which a person can write, and signs in only a member of `DISPATCH_SIGNIN_GROUP`;
  anyone else gets a 403 page naming them.

  With Google directly (`DISPATCH_SIGNIN_DOMAIN`, under Google's issuer and a Google web client whose redirect URIs are `<DISPATCH_SERVER_URL>/auth/callback` and `<address>/auth/callback` for each served address), the authorization request asks for offline access with `prompt=consent`, so every exchange returns a refresh token, and names the domain as `hd`, a hint only.

  Either way, Dispatch keeps the issuer's refresh token and confirms the person with it at least hourly, the hour measured on the database's clock (`people.confirmed_at`), so processes whose clocks differ agree on when it lapses.
  The `token_endpoint_auth_methods_supported` list of the issuer's discovery document says what the issuer supports, not what each client may use, so an issuer that holds a client to the one `token_endpoint_auth_method` it registered (RFC 7591 section 2) refuses a client registered for `client_secret_post` alone, under a document that names `client_secret_basic`, with `invalid_client` and no second request in the form: its sign-ins fail, and its refreshes end nothing and are answered `503 SIGNIN_UNAVAILABLE`.
  A Cognito sign-in pool's token endpoint takes `client_secret_basic` and `client_secret_post` from an app client with a secret, as AWS documents.
  Google's document names both, which says only what its endpoint supports: a 2026-11-21 probe of the Google Cloud SDK's installed-app client found both accepted, and no web client was probed.

  Group mode neither reads nor writes `sub`, so there the old holder of a reassigned address keeps the cookies they have until their cookie expires, 30 days after it was issued, unless the pool user is removed from `DISPATCH_SIGNIN_GROUP` or disabled.

  A sealed refresh token is opened under each key of `DISPATCH_SIGNING_KEY` in turn, the GCM tag refusing a key it was not sealed under;
  it names no key, so the `v1:` format is byte for byte the one earlier releases write and read.

- A refresh token stored in plain text can be redeemed by anyone holding a copy of the row and the app client's secret until it expires, and forgetting it does not end it, so Dispatch retires it.
  A sign-in that cannot revoke the token it replaces goes on, since the person just signed in at the pool, and logs `msg="dispatch: a sign-in replaced a refresh token the pool did not revoke; sign this person out at the pool"` at ERROR with the email and the error:
  no later retirement will see that token, so signing the person out at the pool is the only way to end it.

  A database backup therefore holds no refresh token the pool would accept only once the retirement has revoked every plain-text token, and then only for the tokens still in `people` when it ran:
  those stop working when the pool revokes them.

  A rotation of `DISPATCH_SIGNING_KEY` signs nobody out when it is made in three steps, each rolled to every process before the next:
  (a) add the new key second, after the current one; (b) move it first; (c) remove the old key, no sooner than 30 days after (b), the session cookie's lifetime.
  A cookie made under the old key verifies until it expires, and a refresh token sealed under it is sealed again under the new key by the person's next hourly confirmation.
  Each step passes the key check of a process's registration ([`processes.Register`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/processes/processes.go)) beside processes still on the step before.
  Replacing the key in one step fails that check beside a live process that holds only the old key, and on a lone process signs everyone out.
  Removing a key revokes no refresh token at the pool:
  whoever holds a backup and the old key can still redeem the tokens sealed under it until they expire, so after a key leak, sign each person out at the pool.

- `iap` is for a Dispatch behind Google Cloud's Identity-Aware Proxy (IAP), which signs people in at the load balancer in front of it.
  On each request it lets through IAP adds an assertion it signs, `X-Goog-IAP-JWT-Assertion`, and Dispatch names the person from that assertion alone, never from IAP's unsigned `X-Goog-Authenticated-User-Email` or `X-Goog-Authenticated-User-Id`, which any request that reached Dispatch around IAP can carry.
  It verifies the assertion as Google documents ([Securing your app with signed headers](https://cloud.google.com/iap/docs/signed-headers-howto)) through `internal/oidc` (`oidc.IAPVerifier`):
  an ES256 signature by a key of IAP's set at `https://www.gstatic.com/iap/verify/public_key-jwk`, a fixed address, since IAP publishes no discovery document (`oidc.NewKeysAt`), read on the first request and cached as a service-account issuer's set is;
  the issuer `https://cloud.google.com/iap`;
  the audience `DISPATCH_IAP_AUDIENCE` (`/projects/<project number>/global/backendServices/<backend service id>` behind a load balancer);
  and `exp` and `iat` (and an `nbf`, which IAP does not write), each with the 30 seconds of clock skew Google documents; a time that is not a number of seconds from 1970 to 9999 is refused as malformed.
  An assertion carries no `email_verified`; its `email` is the address of the Google account IAP signed in, which Google tells an app to take as the person.

  Under `DISPATCH_IDENTITY=iap`, IAP admits a request as the person if the request carries a Google ID token for an OAuth client in its programmatic-access list.
  See [Google: programmatic authentication](https://docs.cloud.google.com/iap/docs/authentication-howto).
  A box keeps the Google refresh token of the OAuth client of `agent-secrets login` (`cipherclient.DeviceFlow`).
  If the list includes that client, a process on the box can act as Dispatch's human caller and decide its own box-approve request.
  A deployment that runs Dispatch under IAP must leave out of that list every OAuth client whose tokens a box holds.
  Neither Dispatch nor `envoy-infra` checks the list.

- Under `iap`, Dispatch verifies the supplied assertion and applies the domain sign-in's rule on each HTTP request using IAP identity.
  Dispatch keeps no session cookie, refresh token or hourly confirmation for this identity.
  IAP, rather than Dispatch, determines when changes to IAP admission take effect.
  A request with no assertion, one that fails a check, or one whose person the domain sign-in's rule refuses is `401 NO_IDENTITY`;
  a refused assertion logs `msg="dispatch: IAP assertion refused" reason=<class>` and nothing else, since the error of an assertion nobody signed quotes its own unverified `iss` or `aud`, which its sender chose; a refused person logs `msg="dispatch: IAP person refused" email=<email> hd=<hd> reason=<reason>`, read from an assertion IAP signed; both at WARN.
  An IAP assertion is not evidence of same-origin browser intent: a browser can send IAP's cookie with another site's request, and IAP adds the assertion before forwarding it.
  For ordinary browser API writes with no `Authorization` credential, Dispatch applies the same origin protection to IAP assertions as to session cookies; CSP reports are exempt (`enforceCookieOrigin`, `403 ORIGIN_REFUSED`).
  Dispatch runs no sign-in of its own, so `/auth/start` answers `503 SIGNIN_UNCONFIGURED`, and `POST /auth/logout` signs nobody out of IAP: the next request carries IAP's next assertion.

To dev sign-in (`DISPATCH_DEV_SIGNIN`), a request that reaches the process looking local (`ssh -L`, `socat`, a proxy that rewrites `Host` and adds nothing) is indistinguishable from one that is.

