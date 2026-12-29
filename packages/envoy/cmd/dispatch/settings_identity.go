package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

var _ = declareSettingGroup(settingGroup{
	Order: 200,
	Settings: []setting{
		{Name: "DISPATCH_AGENT_TOKEN", Required: "no",
			Description: "Shared bearer token an agent may authenticate with: one value, or several separated by whitespace while it rotates, the first the current one, all accepted. " +
				"Unset, empty or whitespace-only, no shared token is configured. A request presenting a former value " +
				"gets 401 as any unknown bearer does, and every caller supplies its own credential. " +
				"Personal tokens minted in Settings are the usual agent credential." +
				" To rotate the token, put the new value first and keep the old value second. Move each consumer to " +
				"the new value. Then remove the old value. The API compares the bearer with every configured value " +
				"using constant-time comparison. The document WebSocket refuses the shared token, which acts for no person. Dispatch " +
				"ignores whitespace at the ends of the value. At startup it rejects adjacent separators, including " +
				"CRLF, and repeated values. It gives the entry position, not the value. A match on an older value " +
				"logs `dispatch: request authenticated with a previous shared agent token` at WARN. The line gives " +
				"`entry` (the 1-based position of the configured value the bearer matched), `address`, `user_agent` " +
				"and `path`, not the token. `DISPATCH_TRUSTED_PROXY_RANGES` controls how Dispatch finds the caller address. " +
				fmt.Sprintf("Dispatch logs at most once per address and User-Agent every %g minutes. ", auth.PreviousTokenLogWindow.Minutes()) +
				fmt.Sprintf("It keeps at most the first %d bytes of the address, User-Agent and path. ", auth.PreviousTokenCallerBytes) +
				"A shared address and User-Agent cannot identify an individual caller. " +
				fmt.Sprintf("Dispatch remembers up to %d callers. ", auth.PreviousTokenCallers) +
				"When the caller table is full, Dispatch logs each request from an untracked caller."},
		{Name: "DISPATCH_IDENTITY", Default: "`cookie`", Required: "no",
			Description: "How a browser request names its person: `cookie` (a signed session cookie, issued by Google sign-in through a Cognito sign-in pool or with Google directly where the `DISPATCH_SIGNIN_*` settings configure one, and issued by nothing where they are unset, so no person signs in and the server serves its agent-token API alone), `iap` (behind Google Cloud's Identity-Aware Proxy: the assertion IAP signs for each request in `X-Goog-IAP-JWT-Assertion`, verified against IAP's published keys for `DISPATCH_IAP_AUDIENCE`, names the person by its `email`, and only an account of `DISPATCH_SIGNIN_DOMAIN` is admitted; IAP's unsigned identity headers are never read) or `header:X-Dispatch-User` (tests and local harnesses only: the `X-Dispatch-User` header names the person by email; any other header name is refused, so header identity never reads a credential header such as `Authorization` or `Cookie`)." +
				" When cookie identity has no sign-in configured and dev sign-in is off, it also rejects cookies from " +
				"an earlier configuration. A request requiring a person returns `401 NO_IDENTITY`. " +
				fmt.Sprintf("A cookie could otherwise verify for its %g-day lifetime if `DISPATCH_SIGNING_KEY` still holds its key. No membership check would run. ", auth.SessionMaxAgeSeconds/(24.0*60*60)) +
				"The production Compose deployment defaults to `cookie` identity. GKE supports `iap` identity."},
		{Name: "DISPATCH_IAP_AUDIENCE", Required: "when `DISPATCH_IDENTITY` is `iap`, and refused otherwise",
			Description: "The audience Identity-Aware Proxy signs its assertions for, which each assertion's `aud` must name: `/projects/<project number>/global/backendServices/<backend service id>` behind a load balancer, or another form Google documents, each beginning `/projects/<project number>/`. Dispatch verifies each assertion's ES256 signature against IAP's key set (`https://www.gstatic.com/iap/verify/public_key-jwk`, read on the first request and cached), its issuer `https://cloud.google.com/iap`, and its `exp` and `iat` with 30 seconds of clock skew; a request whose assertion fails any of these, or carries none, is `401 NO_IDENTITY`, and one that finds the key set unreadable is `503 SIGNIN_UNAVAILABLE`."},
		{Name: "DISPATCH_SIGNIN_ISSUER", Required: "when another `DISPATCH_SIGNIN_*` setting is set, except under `iap` identity, which refuses it; with none of them set the server boots and runs no browser sign-in",
			Description: "OpenID Connect issuer people sign in through: a Cognito sign-in pool, with `DISPATCH_SIGNIN_GROUP`, or Google itself (`https://accounts.google.com`), with `DISPATCH_SIGNIN_DOMAIN`; Dispatch reads its endpoints from the issuer's discovery document in the background from startup, and until then answers a sign-in `503 SIGNIN_UNAVAILABLE`. Google sign-in takes the issuer, client ID, client secret and exactly one of the group or the domain, or none of them; header identity and dev sign-in refuse every one of them, and `iap` identity takes the domain alone."},
		{Name: "DISPATCH_SIGNIN_CLIENT_ID", Required: "when another `DISPATCH_SIGNIN_*` setting is set, except under `iap` identity, which refuses it; with none of them set the server boots and runs no browser sign-in",
			Description: "Client ID of Dispatch's confidential client at the issuer: the sign-in pool's app client, or a Google OAuth web client."},
		{Name: "DISPATCH_SIGNIN_CLIENT_SECRET", Required: "when another `DISPATCH_SIGNIN_*` setting is set, except under `iap` identity, which refuses it; with none of them set the server boots and runs no browser sign-in",
			Description: "Client secret of that client."},
		{Name: "DISPATCH_SIGNIN_GROUP", Required: "when another `DISPATCH_SIGNIN_*` setting is set and `DISPATCH_SIGNIN_DOMAIN` is unset, except under `iap` identity, which refuses it; with none of them set the server boots and runs no browser sign-in",
			Description: "The pool group (`cognito:groups`) a person must be in to sign in through a Cognito sign-in pool; refused with Google's issuer. Dispatch confirms the membership at least hourly, and a person no longer in it loses every browser session."},
		{Name: "DISPATCH_SIGNIN_DOMAIN", Required: "when `DISPATCH_IDENTITY` is `iap`, or another `DISPATCH_SIGNIN_*` setting is set and `DISPATCH_SIGNIN_GROUP` is unset; with none of them set the server boots and runs no browser sign-in",
			Description: "The Google Workspace domain whose people may sign in with Google, a lowercase domain name such as `example.com`; with cookie identity it needs `DISPATCH_SIGNIN_ISSUER` `https://accounts.google.com`, and a Google web client whose OAuth consent screen is Internal. Name the organization's primary domain, which Google puts in `hd` for every account of the organization: a secondary domain admits nobody, and a member whose address is on a secondary domain signs in under that address. A person signs in when their Google ID token's `hd` is this domain and Google has verified their `email`; Dispatch confirms that at least hourly, and a person no longer in it loses every browser session. Under `iap` identity it is the only sign-in setting, and admits each request whose verified assertion's `hd` is this domain and whose `sub` names a Google account, named by the assertion's `email`; it is decided again on every request."},
		{Name: "DISPATCH_SIGNIN_WORKSPACE_DOMAINS", Required: "no",
			Description: "The other domains the Google Workspace owns beside `DISPATCH_SIGNIN_DOMAIN`, comma-separated, such as `example.net,example.org`; envoy-infra's `gcp:Dispatch` renders it from its `signInWorkspaceDomains` input. This release accepts the setting and reads none of it, so no other row's `DISPATCH_SIGNIN_*` rule covers it, `DISPATCH_DEV_SIGNIN`'s included: set alone it needs no other sign-in setting, and every identity, dev sign-in among them, takes it."},
		{Name: "DISPATCH_IDENTITY_HEADER_TRUSTED", Required: "when `DISPATCH_IDENTITY` is a header",
			Description: "Set to `1` to acknowledge header identity, which is for tests and local harnesses only; without it a header-identity server refuses to start."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1170,
	Settings: []setting{
		{Name: "DISPATCH_DEV_SIGNIN", Required: "no",
			Description: "Set to `1` on a loopback-only local server to sign anyone in by email at `/auth/_dev/signin` without the sign-in issuer; refused alongside any `DISPATCH_SIGNIN_*` setting, `DISPATCH_SIGNIN_DOMAIN` included." +
				" The local sign-in route is `GET /auth/_dev/signin`. The `login` parameter gives the email. The " +
				"optional `next` parameter gives the return path on the same origin. " +
				"Dispatch exits with status 1 if any of these startup requirements are not met. " +
				"`DISPATCH_IDENTITY` must be `cookie` and all `DISPATCH_SIGNIN_*` settings must be unset. " +
				"The listen address from `DISPATCH_LISTEN_HOST` or `DISPATCH_LISTEN_FD` must use a loopback IP literal. " +
				"The dashboard origin (`DISPATCH_SERVER_URL` or `dispatch.serverUrl`) must name `localhost` or a loopback IP literal such as `127.0.0.1` or `[::1]`. " +
				"Every `DATABASE_URL` host must be loopback or a Unix socket. `DISPATCH_SIGNING_KEY` must be unset. " +
				"`ENVOY_ALLOW_REMOTE_NATS=1` is not allowed while NATS is enabled. `ENVOY_URL` must name a loopback host. " +
				"If set, `DISPATCH_AGENT_SECRETS_URL` must also name a loopback host. An App private key cannot come " +
				"from `app.json`, even with a loopback GitHub base. If an App private key is configured, it " +
				"must come from `DISPATCH_APP_PEM_B64` and `DISPATCH_GITHUB_API_BASE` must name a loopback host. " +
				"A local signed-in " +
				"caller can ask Dispatch to probe or import repositories and to read GitHub as the configured App. " +
				"Use a throwaway App private key. Each App call sends a signed App JWT to the configured GitHub API. " +
				"The dashboard router returns `421 HOST_MISMATCH` when `Host` does not match the configured dashboard " +
				"origin. Each process generates a new session signing key at startup unless " +
				"`DISPATCH_DEV_SIGNIN_SHARED_KEY` gives the local harness a common key. Database writes still " +
				"persist. A local test session can mint a personal agent token with the `" + api.PersonalAgentTokenPrefix + "` prefix. " +
				"Signing out advances the person's session generation in the database. Every server on that database honors those rows. " +
				"Use a dedicated test database. A loopback address can reach a " +
				"shared database through a tunnel or another local process can use it. A process refuses to serve " +
				"beside a live peer with a different signing key. Processes in a local harness can serve together " +
				"when they use the same shared key. After a kill, a restart can wait for the previous process's " +
				"database row to expire. See the operating limits at " +
				"https://cybermonklabs.github.io/legion/dispatch/reference/limits/. Dispatch accepts `1` or an empty " +
				"value. It rejects other values at startup."},
		{Name: "DISPATCH_DEV_SIGNIN_SHARED_KEY", Default: "a key generated for each process", Required: "no",
			Description: "With `DISPATCH_DEV_SIGNIN=1`, a secret every process of one local harness is given, so a session cookie one of them mints is accepted by the others; each signs with HMAC-SHA256 of it under a dev-only label, never with the value itself, so no value placed here signs a cookie a production server accepts. Refused without `DISPATCH_DEV_SIGNIN=1`." +
				" The browser test harness gives both servers a fresh shared value for each two-process dev sign-in " +
				"run. Dispatch encodes the HMAC-SHA256 of the fixed label `dispatch dev sign-in` in base64url. The " +
				"setting is the HMAC key. Production and dev sign-in do not accept each other's cookies or " +
				"refresh-token seals. Dispatch refuses startup if `DISPATCH_SIGNING_KEY` is set."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1560,
	Settings: []setting{
		{Name: "DISPATCH_TEST_OIDC_DISCOVERY_RETRY", Default: "`1s` first wait, `5s` spacing", Required: "no",
			Description: "The first background wait and the minimum time between failed OIDC discovery attempts for both issuers, in place of a deployment's one-second wait and five-second spacing; a positive Go duration of at most `1s`, so an end-to-end test can watch discovery recover without lengthening either wait. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_OIDC_GIVE_UP", Default: "each read's own bound: `10s` after it starts; a lapsed sign-in's membership refresh: `15s` after it starts", Required: "no",
			Description: "When each read a test process makes of an OIDC issuer ends, instead of 10 seconds after it starts: each discovery attempt of the sign-in issuer and of the service-account token issuers, each read of their key sets and of Identity-Aware Proxy's, and each code exchange, refresh and revocation at the sign-in issuer. The same moment bounds each refresh of a lapsed sign-in's membership instead of its 15 seconds. Accepts an RFC 3339 moment or `none` for no end. A test whose own stand-in issuer a loaded machine makes slow sets its own give-up moment, so the process waits for the issuer's answer rather than ending the read first. An OIDC read whose own context ends sooner still ends then; a shared membership refresh does not inherit a single request's cancellation or deadline. Set only with `DISPATCH_TEST_HOOKS=1`, never in a real deployment."},
	},
})
