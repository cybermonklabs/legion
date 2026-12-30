package main

import (
	"math"
	"strconv"
)

func verdictAppID(env settingValues) (string, error) {
	id, set, err := integerSetting(env, "DISPATCH_VERDICT_APP_ID")
	if err != nil || !set {
		return "", err
	}
	return strconv.FormatInt(id, 10), nil
}

const (
	gitHubReadProfileSetting          = "DISPATCH_GITHUB_READ_BROKER_PROFILE"
	gitHubReadRepositorySetting       = "DISPATCH_GITHUB_READ_REPOSITORY"
	gitHubReadServiceSetting          = "DISPATCH_GITHUB_READ_BROKER_SERVICE"
	mergeWindowContentsProfileSetting = "DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE"
)

var _ = declareSettingGroup(settingGroup{
	Order: 80,
	Settings: []setting{
		{Name: "DISPATCH_APP_CLIENT_ID", Required: "no",
			Description: "GitHub App client ID, which names the App in the JWT its private key signs. Set, the App comes from the `DISPATCH_APP_*` variables instead of `~/.local/share/dispatch/app.json`." +
				" The configured App handles GitHub activity for architecture sources, the CI reconcile pass and the web " +
				"app."},
		{Name: "DISPATCH_APP_PEM_B64", Required: "no",
			Description: "GitHub App private key. With `DISPATCH_APP_CLIENT_ID` set, Dispatch reads a value containing `-----BEGIN` as PEM and base64-decodes any other nonempty value. A bad key stops startup with an error naming the setting, never the key." +
				" If the client ID is unset, Dispatch reads `app.json` from its data directory (by default `~/.local/share/dispatch`)." +
				" Without an App key Dispatch still starts, but the GitHub proxy returns `503 GITHUB_TOKEN_UNAVAILABLE` and saving a project's architecture source returns `409 SOURCE_ACCESS` for the missing key. Architecture import, legacy CI reconcile and verify, and CI-results repair cannot use the App without the key." +
				" With `DISPATCH_DEV_SIGNIN=1`, use only a throwaway key from this setting and a loopback `DISPATCH_GITHUB_API_BASE`; a key in `app.json` is refused."},
		{Name: gitHubReadProfileSetting, Required: "no",
			Description: "Secrets broker profile for repository-scoped GitHub reads. Select a direct installations release with read permissions only: Metadata, Pull requests and Contents for check comparisons, plus Checks, Commit statuses and Actions for delivery and merge window reads that use those APIs. With `DISPATCH_MERGE_WINDOW_REPOS` set to this repository, Dispatch runs delivery intake and the merge window's reconciler and conflict checks without writing to GitHub. Requires `DISPATCH_AGENT_SECRETS_URL`, the repository and service settings, and a readable projected broker token file. Cannot be used with a GitHub App private key. Dispatch checks the local file at startup and asks the broker on the first read."},
		{Name: gitHubReadRepositorySetting, Required: "when `DISPATCH_GITHUB_READ_BROKER_PROFILE` is set",
			Description: "The one GitHub repository (`owner/name`) the broker-backed reader may read. Each grant is narrowed to this exact repository."},
		{Name: gitHubReadServiceSetting, Required: "when `DISPATCH_GITHUB_READ_BROKER_PROFILE` is set",
			Description: "The name `BROKER_SERVICE_LOGINS` assigns to Dispatch's projected Kubernetes service account. The broker verifies that account and pod before releasing a token."},
		{Name: mergeWindowContentsProfileSetting, Required: "when the broker-backed GitHub reader runs a merge window",
			Description: "Separate secrets broker profile for the conflict worker's Git fetches. Use a direct installations release restricted to Contents read and implicit Metadata read, for the repository the GitHub reader names. Dispatch gives the conflict worker only this profile's token."},
		{Name: "DISPATCH_APP_ID", Required: "no", Integer: &integerRule{Min: 1, Max: math.MaxInt64, Expected: "the GitHub App's numeric ID"},
			Description: "The GitHub App's numeric ID. Set the listener's `ENVOY_MERGE_WINDOW_APP_ID` to the same value. Only the listener marks this App's `merge-window` runs as the merge window's own. Dispatch's CI reconcile marks no run: it keeps this App's `merge-window` runs, and the `merge-bot` runs of the merge bot's App (5341240), out of a record's runs by App (`checks_by_app`). A record's newest run of a name keeps the mark it holds at every write of the same `CheckRunID`, an absent mark included, so such a run first found by Dispatch stays ordinary while it is the newest run of its name; an older run the record keeps beside it takes the mark from any copy that carries one."},
		{Name: "DISPATCH_VERDICT_APP_ID", Required: "no", Integer: verdictAppNumber,
			Description: "The verdict App's numeric ID, the App that writes the `legion-verdict` check run: the merge window's view of a head's checks takes a `tester` or `architect` check run only from that App and no `legion-verdict` run from any App, as the listener does under `ENVOY_VERDICT_APP_ID`. Give it the listener's value so both programs accept `tester` and `architect` check runs from the same App. A value that is not a positive decimal number refuses startup. Unset or blank, the window takes no `tester` or `architect` run."},
		{Name: "DISPATCH_APP_SLUG", Required: "no",
			Description: "The GitHub App's slug."},
		{Name: "DISPATCH_APP_NAME", Required: "no",
			Description: "The GitHub App's display name."},
		{Name: "DISPATCH_CANCEL_APP_CLIENT_ID", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Description: "Client ID of the merge-group cancel's own GitHub App, a second App apart from the `DISPATCH_APP_*` one, which names it in the JWT its private key signs. Only the merge-group cancel calls GitHub as this App, each time with a token of one repository: Actions read and Contents read to read, Actions write alone to force-cancel. Set with some and not all of the three `DISPATCH_CANCEL_APP_*` settings, it refuses startup naming those left unset."},
		{Name: "DISPATCH_CANCEL_APP_ID", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Integer:     &integerRule{Min: 1, Max: math.MaxInt64, Expected: "the cancel App's numeric ID, a positive decimal number"},
			Description: "The cancel App's numeric ID, a positive decimal number: the GitHub rate limits every process shares hold that App's own calls under `app:<ID>`, apart from the `DISPATCH_APP_*` App's. Any other value refuses startup."},
		{Name: "DISPATCH_CANCEL_APP_PEM_B64", Required: "when `DISPATCH_MERGE_GROUP_CANCELS` or another `DISPATCH_CANCEL_APP_*` setting is set",
			Description: "The cancel App's private key, as a PEM or the base64 of a PEM, read as `DISPATCH_APP_PEM_B64` is: a key that does not parse refuses startup, naming the variable and never the key. With `DISPATCH_DEV_SIGNIN=1` it must be a throwaway, and `DISPATCH_GITHUB_API_BASE` must name a loopback host."},
		{Name: "DISPATCH_GITHUB_API_BASE", Default: "`https://api.github.com`", Required: "no",
			Description: "GitHub API origin the App calls, an absolute http(s) URL with a host (a GitHub Enterprise base keeps its path, such as `/api/v3`); tests point it at a fake. A GitHub account link reads its account (`GET /user`) and revokes an unlinked account's token (`DELETE /applications/{client_id}/token`) there. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone; any other value that is no absolute http(s) URL with a host is refused too, printed only as the URL rule prints a URL." +
				" The server refuses an invalid value before connecting. With `DISPATCH_DEV_SIGNIN=1` and an App private key loaded, the server requires the URL to name `127.0.0.1`, `[::1]` or `localhost`."},
		{Name: "DISPATCH_GITHUB_WEB_ORIGIN", Default: "`https://github.com`", Required: "no",
			Description: "GitHub web origin whose `/login/oauth/authorize` a GitHub account link start (`POST /auth/github/start`) sends a browser to, and whose `/login/oauth/access_token` exchanges the link's code and refreshes its tokens; tests point it at a fake. An absolute http(s) origin, with no path, user, query or fragment: any other value refuses startup, naming the setting alone."},
		{Name: "DISPATCH_GITHUB_LINK_CALLBACK_URL", Required: "when people link their GitHub accounts; unset, a link start answers `503 GITHUB_LINK_UNCONFIGURED`",
			Description: "The one callback URL the GitHub App registers, which every GitHub account link names as its `redirect_uri` from whichever origin it starts at: `<DISPATCH_SERVER_URL>/auth/github/callback`. The callback exchanges nothing: it sends the browser, the code in the address's fragment, back to the origin the link started at, whose same-origin completion (`POST /auth/github/complete`) exchanges it. An absolute http(s) URL with no user, query or fragment: any other value refuses startup, naming the setting alone. Unset, a link start answers `503 GITHUB_LINK_UNCONFIGURED` and links nothing; the rest of Dispatch serves as before."},
		{Name: "DISPATCH_GITHUB_LINK_CLIENT_SECRET", Required: "when people link their GitHub accounts; unset, a link start answers `503 GITHUB_LINK_UNCONFIGURED`",
			Description: "The GitHub App's existing OAuth client secret, sent with the link's code exchange and refresh. Whitespace at either end is trimmed. Unset or blank, a link start answers `503 GITHUB_LINK_UNCONFIGURED` and sends no browser to GitHub; the rest of Dispatch serves as before. Never returned to a browser or logged."},
		{Name: "DISPATCH_REDELIVERY_HOOK", Required: "no",
			Description: "The hook whose webhook redelivery rate-limit hold Dispatch carries between the GitHub rate limits in its database and the redelivery bucket of the Envoy listener's sweep: the hook a build of Dispatch that ran the sweep itself kept its state under, which is the listener's `ENVOY_WEBHOOK_REDELIVERY_HOOK` where the listener sweeps Dispatch's own App. Every 30 seconds, and at start, Dispatch carries a limit still in force of that build's backoff (scope `redelivery`, or `redelivery.<hook>`) or of the App (scope `app`) into the hook's `hold` in the bucket, and the bucket's hold into the backoff's scope alone, so neither sweep asks GitHub inside a limit the other met, and a Dispatch rolled back to such a build waits out the listener's hold. The hook's `gate` in the same bucket, which the listener's sweep waits for, is the one a Dispatch of this release opens while it holds that build's sweep's lease (`webhook-redelivery`); `envoy-dispatch redelivery-handoff` reads the setting too. Unset or blank is the App hook, the bucket's unprefixed keys. A value that is not 1 to 64 letters, digits, `-` and `_`, or that is a first token of the App hook's own keys, refuses startup naming the setting."},
	},
})
