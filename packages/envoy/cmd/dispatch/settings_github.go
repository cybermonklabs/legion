package main

import (
	"math"
)

const (
	gitHubReadProfileSetting    = "DISPATCH_GITHUB_READ_BROKER_PROFILE"
	gitHubReadRepositorySetting = "DISPATCH_GITHUB_READ_REPOSITORY"
	gitHubReadServiceSetting    = "DISPATCH_GITHUB_READ_BROKER_SERVICE"
)

var _ = declareSettingGroup(settingGroup{
	Order: 800,
	Settings: []setting{
		{Name: "DISPATCH_APP_CLIENT_ID", Required: "no",
			Description: "GitHub App client ID, which names the App in the JWT its private key signs. Set, the App comes from the `DISPATCH_APP_*` variables instead of `~/.local/share/dispatch/app.json`." +
				" The configured App handles GitHub activity for webhook redelivery, architecture sources and the web " +
				"app."},
		{Name: "DISPATCH_APP_PEM_B64", Required: "no",
			Description: "GitHub App private key. With `DISPATCH_APP_CLIENT_ID` set, Dispatch reads a value containing `-----BEGIN` as PEM and base64-decodes any other nonempty value. A bad key stops startup with an error naming the setting, never the key." +
				" If the client ID is unset, Dispatch reads `app.json` from its data directory (by default `~/.local/share/dispatch`)." +
				" Without an App key Dispatch still starts, but the GitHub proxy returns `503 GITHUB_TOKEN_UNAVAILABLE` and saving a project's architecture source returns `409 SOURCE_ACCESS` for the missing key. Architecture import, webhook redelivery, legacy CI reconcile and verify, and CI-results repair cannot use the App without the key." +
				" With `DISPATCH_DEV_SIGNIN=1`, use only a throwaway key from this setting and a loopback `DISPATCH_GITHUB_API_BASE`; a key in `app.json` is refused."},
		{Name: gitHubReadProfileSetting, Required: "no",
			Description: "Secrets broker profile used only for GitHub repository reads that attribute or compare check results. Select a direct installations release with Metadata, Pull requests and Contents read. Requires `DISPATCH_AGENT_SECRETS_URL`, the repository and service settings, and a readable projected broker token file. Cannot be used with a GitHub App private key. Dispatch checks the local file at startup and asks the broker on the first read."},
		{Name: gitHubReadRepositorySetting, Required: "when `DISPATCH_GITHUB_READ_BROKER_PROFILE` is set",
			Description: "The one GitHub repository (`owner/name`) that broker-backed comparisons can read. Each grant is narrowed to this exact repository."},
		{Name: gitHubReadServiceSetting, Required: "when `DISPATCH_GITHUB_READ_BROKER_PROFILE` is set",
			Description: "The name `BROKER_SERVICE_LOGINS` assigns to Dispatch's projected Kubernetes service account. The broker verifies that account and pod before releasing a token."},
		{Name: "DISPATCH_APP_ID", Required: "no", Integer: &integerRule{Min: 1, Max: math.MaxInt64, Expected: "the GitHub App's numeric ID"},
			Description: "The GitHub App's numeric ID. Set the listener's `ENVOY_MERGE_WINDOW_APP_ID` to the same value. Only the listener marks this App's `merge-window` runs as the merge window's own. Dispatch's CI reconcile marks no run: it keeps this App's `merge-window` runs, and the `merge-bot` runs of the merge bot's App (5341240), out of a record's runs by App (`checks_by_app`). A record's newest run of a name keeps the mark it holds at every write of the same `CheckRunID`, an absent mark included, so such a run first found by Dispatch stays ordinary while it is the newest run of its name; an older run the record keeps beside it takes the mark from any copy that carries one. `redeliver-webhooks` records its App's rate limits under this App's own scope when it is set, so a run for another App than the server's own never holds the server's calls; a limit the server recorded still holds the run, since a run for the server's own App is limited with it. Unset, it shares the server's scope."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 820,
	Settings: []setting{
		{Name: "DISPATCH_APP_SLUG", Required: "no",
			Description: "The GitHub App's slug."},
		{Name: "DISPATCH_APP_NAME", Required: "no",
			Description: "The GitHub App's display name."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 840,
	Settings: []setting{
		{Name: "DISPATCH_GITHUB_API_BASE", Default: "`https://api.github.com`", Required: "no",
			Description: "GitHub API origin the App calls, an absolute http(s) URL with a host (a GitHub Enterprise base keeps its path, such as `/api/v3`); tests point it at a fake. A GitHub account link reads its account (`GET /user`) and revokes an unlinked account's token (`DELETE /applications/{client_id}/token`) there. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone; any other value that is no absolute http(s) URL with a host is refused too, printed only as the URL rule prints a URL." +
				" Both the server and `redeliver-webhooks` refuse an invalid value before connecting. With `DISPATCH_DEV_SIGNIN=1` and an App private key loaded, the server requires the URL to name `127.0.0.1`, `[::1]` or `localhost`."},
		{Name: "DISPATCH_GITHUB_WEB_ORIGIN", Default: "`https://github.com`", Required: "no",
			Description: "GitHub web origin whose `/login/oauth/authorize` a GitHub account link start (`POST /auth/github/start`) sends a browser to, and whose `/login/oauth/access_token` exchanges the link's code and refreshes its tokens; tests point it at a fake. An absolute http(s) origin, with no path, user, query or fragment: any other value refuses startup, naming the setting alone."},
		{Name: "DISPATCH_GITHUB_LINK_CALLBACK_URL", Required: "when people link their GitHub accounts; unset, a link start answers `503 GITHUB_LINK_UNCONFIGURED`",
			Description: "The one callback URL the GitHub App registers, which every GitHub account link names as its `redirect_uri` from whichever origin it starts at: `<DISPATCH_SERVER_URL>/auth/github/callback`. The callback exchanges nothing: it sends the browser, the code in the address's fragment, back to the origin the link started at, whose same-origin completion (`POST /auth/github/complete`) exchanges it. An absolute http(s) URL with no user, query or fragment: any other value refuses startup, naming the setting alone. Unset, a link start answers `503 GITHUB_LINK_UNCONFIGURED` and links nothing; the rest of Dispatch serves as before."},
		{Name: "DISPATCH_GITHUB_LINK_CLIENT_SECRET", Required: "when people link their GitHub accounts; unset, a link start answers `503 GITHUB_LINK_UNCONFIGURED`",
			Description: "The GitHub App's existing OAuth client secret, sent with the link's code exchange and refresh. Whitespace at either end is trimmed. Unset or blank, a link start answers `503 GITHUB_LINK_UNCONFIGURED` and sends no browser to GitHub; the rest of Dispatch serves as before. Never returned to a browser or logged."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1550,
	Settings: []setting{
		{Name: "DISPATCH_TEST_RATE_READING_BEFORE_RESET", Default: "`45s`", Required: "no",
			Description: "How long before a counter's reset a test process's GitHub rate reading takes its before-reset pass, in place of the forty-five seconds a deployment leads by; a positive Go duration of at most `60s`, the last minute before a reset, since a pass due earlier than that marks no reset tried and the process would read GitHub again at once, for an end-to-end test that waits for the before-reset reading. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD", Default: "`1m`", Required: "no",
			Description: "How often a test process publishes its GitHub API use. Accepts a positive Go duration up to one minute. Requires `DISPATCH_TEST_HOOKS=1`."},
	},
})
