package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

var _ = declareSettingGroup(settingGroup{
	Order: 20,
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
		{Name: "DISPATCH_IAP_AUDIENCE", Required: "when accepted `DISPATCH_IDENTITY` is `iap`; refused beside another accepted identity",
			Description: "The audience Identity-Aware Proxy signs its assertions for, which each assertion's `aud` must name: `/projects/<project number>/global/backendServices/<backend service id>` behind a load balancer, or another form Google documents, each beginning `/projects/<project number>/`. Dispatch verifies each assertion's ES256 signature against IAP's key set (`https://www.gstatic.com/iap/verify/public_key-jwk`, read on the first request and cached), its issuer `https://cloud.google.com/iap`, and its `exp` and `iat` with 30 seconds of clock skew; a request whose assertion fails any of these, or carries none, is `401 NO_IDENTITY`, and one that finds the key set unreadable is `503 SIGNIN_UNAVAILABLE`."},
		{Name: "DISPATCH_SIGNIN_ISSUER", Required: "when another `DISPATCH_SIGNIN_*` setting except `DISPATCH_SIGNIN_WORKSPACE_DOMAINS` is set and not refused or open other than through a refused setting of the same group, under cookie identity; refused under `iap`, header identity or dev sign-in",
			Description: "OpenID Connect issuer people sign in through: a Cognito sign-in pool, with `DISPATCH_SIGNIN_GROUP`, or Google itself (`https://accounts.google.com`), with `DISPATCH_SIGNIN_DOMAIN`; Dispatch reads its endpoints from the issuer's discovery document in the background from startup, and until then answers a sign-in `503 SIGNIN_UNAVAILABLE`. Google sign-in takes the issuer, client ID, client secret and exactly one of the group or the domain, or none of them; header identity and dev sign-in refuse every one of them, and `iap` identity takes the domain alone."},
		{Name: "DISPATCH_SIGNIN_CLIENT_ID", Required: "when another `DISPATCH_SIGNIN_*` setting except `DISPATCH_SIGNIN_WORKSPACE_DOMAINS` is set and not refused or open other than through a refused setting of the same group, under cookie identity; refused under `iap`, header identity or dev sign-in",
			Description: "Client ID of Dispatch's confidential client at the issuer: the sign-in pool's app client, or a Google OAuth web client."},
		{Name: "DISPATCH_SIGNIN_CLIENT_SECRET", Required: "when another `DISPATCH_SIGNIN_*` setting except `DISPATCH_SIGNIN_WORKSPACE_DOMAINS` is set and not refused or open other than through a refused setting of the same group, under cookie identity; refused under `iap`, header identity or dev sign-in",
			Description: "Client secret of that client."},
		{Name: "DISPATCH_SIGNIN_GROUP", Required: "when another `DISPATCH_SIGNIN_*` setting except `DISPATCH_SIGNIN_WORKSPACE_DOMAINS` is set and not refused or open other than through a refused setting of the same group, under cookie identity: one of `DISPATCH_SIGNIN_GROUP` or `DISPATCH_SIGNIN_DOMAIN`; refused under `iap`, header identity or dev sign-in",
			Description: "The pool group (`cognito:groups`) a person must be in to sign in through a Cognito sign-in pool; refused with Google's issuer. Dispatch confirms the membership at least hourly, and a person no longer in it loses every browser session."},
		{Name: "DISPATCH_SIGNIN_DOMAIN", Required: "when accepted `DISPATCH_IDENTITY` is `iap`; under cookie identity, one of `DISPATCH_SIGNIN_GROUP` or `DISPATCH_SIGNIN_DOMAIN` when another `DISPATCH_SIGNIN_*` setting except `DISPATCH_SIGNIN_WORKSPACE_DOMAINS` is set and not refused or open other than through a refused setting of the same group; refused under header identity or dev sign-in",
			Description: "The Google Workspace domain whose people may sign in with Google, a lowercase domain name such as `example.com`; with cookie identity it needs `DISPATCH_SIGNIN_ISSUER` `https://accounts.google.com`, and a Google web client whose OAuth consent screen is Internal. Name the organization's primary domain, which Google puts in `hd` for every account of the organization: a secondary domain admits nobody, and a member whose address is on a secondary domain signs in under that address. A person signs in when their Google ID token's `hd` is this domain and Google has verified their `email`; Dispatch confirms that at least hourly, and a person no longer in it loses every browser session. Under `iap` identity it is the only sign-in setting, and admits each request whose verified assertion's `hd` is this domain and whose `sub` names a Google account, named by the assertion's `email`; it is decided again on every request."},
		{Name: "DISPATCH_SIGNIN_WORKSPACE_DOMAINS", Required: "no",
			Description: "The other domains the Google Workspace owns beside `DISPATCH_SIGNIN_DOMAIN`, comma-separated, such as `example.net,example.org`; envoy-infra's `gcp:Dispatch` renders it from its `signInWorkspaceDomains` input. This release accepts the setting and reads none of it, so no other row's `DISPATCH_SIGNIN_*` rule covers it, `DISPATCH_DEV_SIGNIN`'s included: set alone it needs no other sign-in setting, and every identity, dev sign-in among them, takes it."},
		{Name: "DISPATCH_IDENTITY_HEADER_TRUSTED", Required: "when accepted `DISPATCH_IDENTITY` is `header:X-Dispatch-User`; must be `1`",
			Description: "Set to `1` to acknowledge header identity, which is for tests and local harnesses only; without it a header-identity server refuses to start."},
	},
})
