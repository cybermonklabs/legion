# GitHub user-authorization (OAuth) fixtures

Each file is `{"status", "headers", "body"}`, the shape of `packages/daemon/internal/githubtest/testdata/captured/`.
The file name's last part before `.json` says what the file is; nothing here is a live success.

| Kind in the name | Meaning |
| --- | --- |
| `live` | GitHub's answer as sent, to a request that carried no credential; only the named headers are kept. |
| `live-invalid-input` | GitHub's answer as sent, to a request whose client secret, code, verifier, refresh token or bearer token was a deliberately invalid literal made for the probe (listed below); no real credential was sent. |
| `provider-example` | A response body GitHub publishes verbatim in its documentation or its REST description; `status` and `headers` are not GitHub's example (see below). |
| `provider-documented` | A body assembled from GitHub's documented response-parameter table, with no published literal example; token values are replacement markers. |

The web-flow and refresh documentation the parser follows: https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-user-access-token-for-a-github-app and https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/refreshing-user-access-tokens.
Both pages, and the others named below, were read on 2026-12-08 between 17:56:16Z and 17:56:34Z as Markdown from `https://docs.github.com/api/article/body?pathname=/en/<page path>`.

## Required shapes

| Plan name | File | Kind | Live success? |
| --- | --- | --- | --- |
| `oauth-expiring` | `oauth-expiring.provider-documented.json` | provider-documented | **Missing** (prerequisites in `../INVENTORY.md`) |
| `oauth-nonexpiring` | `oauth-nonexpiring.provider-documented.json` | provider-documented | Not capturable while the App's token-expiry setting is unread; the plan asks for the documented shape |
| `oauth-error` | `token-code-wrong-secret.live-invalid-input.json` (live), `oauth-error-bad-verification-code.provider-example.json`, `oauth-error-redirect-uri-mismatch.provider-example.json`, `oauth-error-unverified-user-email.provider-example.json` | live-invalid-input, provider-example | The live `bad_verification_code` answer is **missing**: GitHub checks client credentials before the code |
| `refresh-rotated` | `refresh-rotated.provider-documented.json` | provider-documented | **Missing** |
| `refresh-invalid` | `refresh-invalid-bad-refresh-token.provider-documented.json` (error code only), `token-refresh-wrong-secret.live-invalid-input.json`, `token-refresh-no-secret.live-invalid-input.json` | provider-documented, live-invalid-input | The live `bad_refresh_token` body is **missing**: it needs the client secret |
| `github-user` | `github-user-private.provider-example.json`, `github-user-public-profile.provider-example.json`, `github-user-bad-credentials.live-invalid-input.json`, `github-user-unauthenticated.live.json` | provider-example, live-invalid-input, live | **Missing** under a real user token; no installation token was used in its place |

## Live answers of the token endpoint

All five were sent from this pod on 2026-12-08 at 17:50:20Z and 17:50:21Z with `Accept: application/json`, form-encoded, to `POST https://github.com/login/oauth/access_token`.
The literals `invalid-client-secret-linux3130-probe`, `invalidcodelinux3130`, `invalid-verifier-linux3130-probe-0000000000000000000000000` and `ghr_invalidLinux3130Probe…` are made up for the probe; none was ever a credential.
Kept headers: `Content-Type`, `Cache-Control`.

```sh
curl -sS -o tok-badsecret-code.body -D tok-badsecret-code.headers -X POST -H 'Accept: application/json' \
  --data-urlencode client_id=Iv23li0ywEuJKtXmGvN1 --data-urlencode client_secret=invalid-client-secret-linux3130-probe \
  --data-urlencode code=invalidcodelinux3130 --data-urlencode code_verifier=invalid-verifier-linux3130-probe-0000000000000000000000000 \
  https://github.com/login/oauth/access_token                                  # token-code-wrong-secret: 200 incorrect_client_credentials
# token-code-no-secret: the same without client_secret                           -> 200 incorrect_client_credentials
# token-refresh-wrong-secret: client_id, client_secret=invalid-client-secret-linux3130-probe,
#   grant_type=refresh_token, refresh_token=<an invalid value of the 80-character ghr_ form>
#                                                                                -> 200 incorrect_client_credentials
# token-refresh-no-secret: the same without client_secret                        -> 200 incorrect_client_credentials
# token-unknown-client: client_id=Iv23liUnknownClient00, the wrong secret and the code
#                                                                                -> 404 {"error":"Not Found"}
```

What they show:

- GitHub answers a refused token request with HTTP **200** and a JSON `error`, not a 4xx, for the App's own client id; only an unknown client id gets 404.
- The live `error_uri` is absolute (`https://docs.github.com/apps/managing-oauth-apps/…`); the documentation's examples print it relative (`/apps/managing-oauth-apps/…`).
- Client credentials are checked before the code, the verifier or the refresh token, so a bad code or a consumed refresh token can be observed only with the App's real client secret.

## Live answers of `GET /user` without a user token

Sent on 2026-12-08 at 17:57:10Z; kept headers `Content-Type`, `X-Github-Api-Version-Selected` and the `X-Ratelimit-*` headers GitHub sent.

```sh
curl -sS -D user-unauth.headers -o user-unauth.body -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' https://api.github.com/user
# github-user-unauthenticated.live.json: 401 "Requires authentication", with the unauthenticated core rate-limit headers
printf 'Authorization: Bearer %s' ghu_invalidLinux3130Probe000000000000 | curl -sS -D user-badtoken.headers -o user-badtoken.body -H @- \
  -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' https://api.github.com/user
# github-user-bad-credentials.live-invalid-input.json: 401 "Bad credentials", and GitHub sent no X-Ratelimit-* header
```

`ghu_invalidLinux3130Probe000000000000` is a made-up literal in a user token's prefix, never a credential.
[INFERENCE] An expired or revoked user access token gets the same 401 `Bad credentials`; this was not observed.

## Provider examples and documented shapes

- `oauth-error-bad-verification-code.provider-example.json`, `oauth-error-redirect-uri-mismatch.provider-example.json` and `oauth-error-unverified-user-email.provider-example.json`: each body is the JSON example of https://docs.github.com/en/apps/oauth-apps/maintaining-oauth-apps/troubleshooting-oauth-app-access-token-request-errors, verbatim.
- `refresh-invalid-bad-refresh-token.provider-documented.json`: the generating page's "Bad refresh token" section names only the code `bad_refresh_token`; GitHub publishes no `error_description` or `error_uri` for it, so the body holds the code alone. Do not read it as the complete live body.
- `oauth-expiring.provider-documented.json` and `refresh-rotated.provider-documented.json`: the six response parameters of the generating page's web-flow step 4 and of the refresh page's step 2, with the documented constant values `expires_in` 28800, `refresh_token_expires_in` 15897600, `scope` "" and `token_type` "bearer". The only published literal expiring example is for OAuth Apps (https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/authorizing-oauth-apps, form-encoded, `scope=repo%2Cgist`), so it was not copied.
- `oauth-nonexpiring.provider-documented.json`: the same table less the three parameters "omitted" when the token does not expire.
- `github-user-private.provider-example.json` and `github-user-public-profile.provider-example.json`: `components.examples["private-user-response-with-public-and-private-profile-information"]` and `["private-user-response-with-public-profile-information"]` of GitHub's REST description (`github/rest-api-description`, `descriptions/api.github.com/api.github.com.json` on `main`, read 2026-12-08T17:50:30Z, commit `b92256ce46b5b43d8b43e016c9a8158167a23b0a`, file sha256 `b3bed8edc0032a53f48c0ee90aa4f99a5895bf1b2123193f17e7554aadf0d6ec`), the 200 examples of `GET /user`. `id` 1 and `login` `octocat` are GitHub's example account.

`status` 200 and `Content-Type: application/json; charset=utf-8` in every provider file are not from GitHub's examples: they are what the live error answers of the same endpoint (above) carried, and GitHub documents neither for a success.

## Sanitization

Every access-token and refresh-token value is a replacement marker that names its role, has neither a token's prefix nor its length, and says it is not a secret, so no token or credential scanner reads it as one: `replaced-access-token-not-a-secret`, `replaced-rotated-access-token-not-a-secret`, `replaced-refresh-token-not-a-secret` and `replaced-rotated-refresh-token-not-a-secret`.
The fake GitHub answers with tokens it mints at run time and takes only each body's shape from these files (`e2e/fake-github-oauth.ts`).
No file holds a code, a verifier, a client secret or a token that GitHub issued.
