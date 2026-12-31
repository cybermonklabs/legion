package main

import "github.com/sjawhar/envoy/internal/dispatch/api"

var _ = declareSettingGroup(settingGroup{
	Order: 120,
	Settings: []setting{
		{Name: "DISPATCH_WEB_DIST", Default: "the `packages/dispatch/web/dist` directory found from the binary's location", Required: "no",
			Description: "Directory of the built dashboard the server serves."},
		{Name: "DISPATCH_RUM_APPLICATION_ID", Required: "when enabling browser RUM",
			Description: "Application ID for Datadog Browser RUM. Set all four `DISPATCH_RUM_*` settings to enable RUM. Dispatch warns at startup and disables RUM if the set is incomplete or the site is unsupported. Leave all four settings empty to disable RUM without a warning."},
		{Name: "DISPATCH_RUM_CLIENT_TOKEN", Required: "when enabling browser RUM",
			Description: "Browser client token for the RUM application, served only in the dashboard shell. Do not use a Datadog API or application key here."},
		{Name: "DISPATCH_RUM_SITE", Required: "when enabling browser RUM",
			Description: "Supported Datadog site that hosts the RUM application. Dispatch uses this site to choose the fixed intake origin."},
		{Name: "DISPATCH_RUM_ENV", Required: "when enabling browser RUM",
			Description: "Datadog environment name the dashboard reports."},
		{Name: "DISPATCH_API_V1_END", Default: "`/api/v1` has no end", Required: "no",
			Description: "The instant `/api/v1` ends, an RFC 3339 time with its offset such as `2027-01-01T00:00:00Z`, which the `gcp:Dispatch` component's `apiV1End` input sets: while it is ahead an `/api/v1` answer carries a `Sunset` header naming it, and once it has passed a path under `/api/v1` answers `410 API_V1_ENDED`, pointing to `GET /api/v2`. The clock is read on each request, so the end needs no restart. A value that is not an RFC 3339 time refuses startup; empty is unset." +
				" Before the cutoff, v1 responses send `Sunset` with `Deprecation` and `Link`. After the cutoff, the " +
				"router refuses every v1 path, including unknown paths and test hooks. It returns `410 API_V1_ENDED`, " +
				"gives the cutoff in `error`, and points to `GET /api/v2` in `hint` and the successor `Link`. Set the " +
				"cutoff only after all deployment clients stop calling v1."},
		{Name: "DISPATCH_DEV_SIGNIN", Required: "no",
			Description: "Set to `1` on a loopback-only local server to sign anyone in by email at `/auth/_dev/signin` without the sign-in issuer; refused alongside any `DISPATCH_SIGNIN_*` setting but `DISPATCH_SIGNIN_WORKSPACE_DOMAINS`, `DISPATCH_SIGNIN_DOMAIN` included." +
				" The local sign-in route is `GET /auth/_dev/signin`. The `login` parameter gives the email. The " +
				"optional `next` parameter gives the return path on the same origin. " +
				"Dispatch exits with status 1 if any of these startup requirements are not met. " +
				"`DISPATCH_IDENTITY` must be `cookie` and every `DISPATCH_SIGNIN_*` setting but `DISPATCH_SIGNIN_WORKSPACE_DOMAINS` must be unset. " +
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
		{Name: "DISPATCH_DEV_EMBEDDER", Required: "no",
			Description: "Set to `1` on a local harness to embed meaning search's text by hashing its words, in the process and calling no model service, so searching by meaning works with no AWS or Azure account. Its vectors say only how many words two texts share, and the identity it records (`dev:…`) keeps them apart from a model's. Refused without `DISPATCH_DEV_SIGNIN=1`, and refused alongside `DISPATCH_EMBEDDER` and the `DISPATCH_AZURE_*` settings."},
		{Name: "DISPATCH_FINAL_METRICS_LOG", Required: "no",
			Description: "Set to `1` so the server writes every `envoy_dispatch_` series it registers, the series a load test's judge scrapes, to its log at the end of its shutdown, once every request is answered, every live socket and the events outbox have stopped and the commit stamps its last frames need have had 2 s to come: one `dispatch: final metrics <line>` per line of their `/metrics` text, then `dispatch: final metrics end` with `lines` and `complete` (`false` when the database stopped answering or the outbox missed its stop budget). A load test's copy sets it, so a process that ends inside a measured window still counts to its end; a real deployment leaves it unset. Any other value is refused."},
	},
})
