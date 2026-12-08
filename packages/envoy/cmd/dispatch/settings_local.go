package main

var _ = declareSettingGroup(settingGroup{
	Order: 120,
	Settings: []setting{
		{Name: "DISPATCH_WEB_DIST", Default: "the `packages/dispatch/web/dist` directory found from the binary's location", Required: "no",
			Description: "Directory of the built dashboard the server serves."},
		{Name: "DISPATCH_RUM_APPLICATION_ID", Required: "when enabling browser RUM",
			Description: "Application ID for Datadog Browser RUM. Set all four `DISPATCH_RUM_*` settings to enable RUM. Dispatch warns at startup and disables RUM if the set is incomplete or the site is unsupported. Leave all four settings and the test override empty to disable RUM without a warning."},
		{Name: "DISPATCH_RUM_CLIENT_TOKEN", Required: "when enabling browser RUM",
			Description: "Browser client token for the RUM application, served only in the dashboard shell. Do not use a Datadog API or application key here."},
		{Name: "DISPATCH_RUM_SITE", Required: "when enabling browser RUM",
			Description: "Supported Datadog site that hosts the RUM application. Dispatch uses this site to choose the fixed intake origin."},
		{Name: "DISPATCH_RUM_ENV", Required: "when enabling browser RUM",
			Description: "Datadog environment name the dashboard reports."},
		{Name: "DISPATCH_API_V1_END", Default: "`/api/v1` has no end", Required: "no",
			Description: "The instant `/api/v1` ends, an RFC 3339 time with its offset such as `2027-01-01T00:00:00Z`, which the `gcp:Dispatch` component's `apiV1End` input sets: while it is ahead an `/api/v1` answer carries a `Sunset` header naming it, and once it has passed a path under `/api/v1` answers `410 API_V1_ENDED`, pointing to `GET /api/v2`. The clock is read on each request, so the end needs no restart. A value that is not an RFC 3339 time refuses startup; empty is unset."},
		{Name: "DISPATCH_DEV_SIGNIN", Required: "no",
			Description: "Set to `1` on a loopback-only local server to sign anyone in by email at `/auth/_dev/signin` without the sign-in issuer; refused alongside any `DISPATCH_SIGNIN_*` setting, `DISPATCH_SIGNIN_DOMAIN` included."},
		{Name: "DISPATCH_DEV_SIGNIN_SHARED_KEY", Default: "a key generated for each process", Required: "no",
			Description: "With `DISPATCH_DEV_SIGNIN=1`, a secret every process of one local harness is given, so a session cookie one of them mints is accepted by the others; each signs with HMAC-SHA256 of it under a dev-only label, never with the value itself, so no value placed here signs a cookie a production server accepts. Refused without `DISPATCH_DEV_SIGNIN=1`."},
		{Name: "DISPATCH_DEV_EMBEDDER", Required: "no",
			Description: "Set to `1` on a local harness to embed meaning search's text by hashing its words, in the process and calling no model service, so searching by meaning works with no AWS or Azure account. Its vectors say only how many words two texts share, and the identity it records (`dev:…`) keeps them apart from a model's. Refused without `DISPATCH_DEV_SIGNIN=1`, and refused alongside `DISPATCH_EMBEDDER` and the `DISPATCH_AZURE_*` settings."},
	},
})
