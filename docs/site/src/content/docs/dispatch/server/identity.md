---
title: Identity
---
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

  Each process whose roles include `api` reads the issuer's discovery document in the background from boot, on the [service-account issuer's schedule](/legion/dispatch/server/credentials-and-scopes/#bearer-credentials), and an issuer that cannot be reached refuses nothing: until the document has been read, `/auth/start` and the callback answer `503 SIGNIN_UNAVAILABLE`, and the rest of Dispatch serves.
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
  once the registry admits the process (step-on: once its readiness gate opens), the leased one-shot job `retire-plain-refresh-tokens` (`cmd/dispatch/boot_repairs.go`) revokes each plain-text token at the pool's revocation endpoint (the `revocation_endpoint` the issuer's discovery document names) as the app client, then clears it and its confirmation while the row still holds that value.
  A sign-in that replaces a plain-text token retires it the same way first.
  A sealed value is never sent to the pool, and a redirect from the revocation endpoint is a failure, never followed.
  A token the job cannot revoke, the issuer's discovery document not yet read included, stays in its row for a later attempt and logs `msg="dispatch: the sign-in pool did not revoke a refresh token stored in plain text"` at ERROR with the email and the error (the pool's HTTP status, when it answered), never the token.
  A sign-in that cannot revoke the token it replaces goes on, since the person just signed in at the pool, and logs `msg="dispatch: a sign-in replaced a refresh token the pool did not revoke; sign this person out at the pool"` at ERROR with the email and the error:
  no later retirement will see that token, so signing the person out at the pool is the only way to end it.
  Each attempt stops after 30 s, failing each token it has not revoked; startup never waits for it.
  The job retries with backoff until an attempt has no database error and no failed token, or, with `DISPATCH_SIGNIN_ISSUER` unset, no database error.
  An attempt logs `msg="dispatch: retired the refresh tokens stored in plain text" retired=<n> failed=<n>`, or the error at ERROR.

  A database backup therefore holds no refresh token the pool would accept only once this release's retirement has revoked every plain-text token, and then only for the tokens still in `people` when it ran:
  those stop working when the pool revokes them.
  A plain-text token that the release of [migration `0068`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/0068_people.up.sql) removed without revoking (a sign-in that replaced it, or a logout that cleared it) stays valid at the pool until it expires, in any backup that holds it.

  A rotation of `DISPATCH_SIGNING_KEY` signs nobody out when it is made in three steps, each rolled to every process before the next:
  (a) add the new key second, after the current one; (b) move it first; (c) remove the old key, no sooner than 30 days after (b), the session cookie's lifetime.
  A cookie made under the old key verifies until it expires, and a refresh token sealed under it is sealed again under the new key by the person's next hourly confirmation.
  Each step passes the [boot's key check](/legion/dispatch/server/processes/) beside processes still on the step before.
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
  A key-set read that fails because the request ended, by its client's close or its own deadline, is the exception: the verifier reports it as `oidc.ErrCancelled`, not as an issuer it cannot reach, so the request is `401 NO_IDENTITY`, with the `IAP assertion refused` WARN line, not `503`.
  An unsafe request that carries an assertion is held to the origin of the address its `Host` names as one with a session cookie is (`enforceCookieOrigin`, `403 ORIGIN_REFUSED`), since a browser sends IAP's cookie with another site's request and IAP adds an assertion to it.
  Dispatch runs no sign-in of its own, so `/auth/start` answers `503 SIGNIN_UNCONFIGURED`, and `POST /auth/logout` signs nobody out of IAP: the next request carries IAP's next assertion.

- Under `iap`, a websocket is the one request whose assertion ages: the live socket and the document socket re-check the assertion their upgrade carried while they are open, and `api.whileCallerResolves` (`internal/dispatch/api/server.go`) says when that rotates the socket (`4001` on the live socket, `4412` on the document socket) and when it cuts it.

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

## The caller header

Every answer to a request whose credential resolved carries `Dispatch-Caller`, the caller that credential resolved as: on both versions' routes, on `GET /auth/whoami`, `POST /auth/logout`, the RUM forward, the GitHub link's start and completion and `/api/github/rest/...`, and in the upgrade answer of `/ws/live` and `/ws/doc/{room}`; a `2xx`, a `304`, a refusal after the credential resolved and a keyed write's replay alike, each naming that request's own credential.
Its value is an RFC 9651 Dictionary whose members are the identity and cut `GET /api/v2/me` answers for the same credential, in that answer's order: `kind`, `person`, `session`, `service`, `project`, `project_scope`, `scopes`, `cut` and `sign_in_required`.
`member_kind`, the membership of the person the credential acts for, and `admin`, whether the caller's own browser sign-in is authorized to manage members, which `GET /api/v2/me` reads from the request's viewer, are not among them, so the header costs no read of its own.
A member `GET /api/v2/me` answers null is left out.
A results-only credential omits its configured person from public identity and caller headers, including refusals after resolution; its internal authorization still uses that person.
A text is an sf-string (`"…"`), or a Display String (`%"…"`) where it is not printable ASCII; `cut` is the text `GET /api/v2/me` answers.
`scopes` is an Inner List of sf-strings, `()` for none, and `sign_in_required` a Boolean, which RFC 9651 writes as the key alone where it is true and `sign_in_required=?0` where it is false.
A personal token of `alice@example.com` holding `person` is answered `Dispatch-Caller: kind="agent", person="alice@example.com", scopes=("person"), sign_in_required=?0`.
A request that presents no credential, or whose credential is refused, gets no `Dispatch-Caller`, and neither does an answer of the sign-in routes (`/auth/start`, `/auth/callback`, `/auth/_dev/signin`), the GitHub link's callback and relay and the CSP reports, which read no credential the request presents, of the dashboard's files, or of an unknown path.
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
