package main

import (
	"math"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
)

func verificationAppIDs(env settingValues) ([]string, error) {
	return contracts.ParseVerificationAppIDs(env.get(contracts.VerificationAppIDsSetting))
}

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
				" The configured App handles GitHub activity for webhook redelivery, architecture sources and the web " +
				"app."},
		{Name: "DISPATCH_APP_PEM_B64", Required: "no",
			Description: "GitHub App private key. With `DISPATCH_APP_CLIENT_ID` set, Dispatch reads a value containing `-----BEGIN` as PEM and base64-decodes any other nonempty value. A bad key stops startup with an error naming the setting, never the key." +
				" If the client ID is unset, Dispatch reads `app.json` from its data directory (by default `~/.local/share/dispatch`)." +
				" Without an App key Dispatch still starts, but the GitHub proxy returns `503 GITHUB_TOKEN_UNAVAILABLE` and saving a project's architecture source returns `409 SOURCE_ACCESS` for the missing key. Architecture import, webhook redelivery, legacy CI reconcile and verify, and CI-results repair cannot use the App without the key." +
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
			Description: "The GitHub App's numeric ID. Set the listener's `ENVOY_MERGE_WINDOW_APP_ID` to the same value. Only the listener marks this App's `merge-window` and `Legion merge order` runs as the merge window's own. Dispatch's CI reconcile marks none of them, nor a `merge-bot` run: it keeps this App's `merge-window` runs, and the `merge-bot` runs of the merge bot's App (5341240), out of a record's runs by App (`checks_by_app`). A record's newest run of a name keeps the mark it holds at every write of the same `CheckRunID`, an absent mark included, so such a run first found by Dispatch stays ordinary while it is the newest run of its name; an older run the record keeps beside it takes the mark from any copy that carries one. `redeliver-webhooks --since` records its App's rate limits under this App's own scope when it is set, so a run for another App than the server's own never holds the server's calls; a limit the server recorded still holds the run, since a run for the server's own App is limited with it. Unset, it shares the server's scope."},
		{Name: contracts.VerificationAppIDsSetting, Default: "no App", Required: "no",
			Description: "Comma-separated numeric ids of the GitHub Apps that post Dispatch's own check run, `Dispatch verification`: set it to the listener's `ENVOY_VERIFICATION_APP_ID`, which lists the same Apps. " +
				"With an App named, Dispatch's CI reconcile marks a new `Dispatch verification` run of one of these Apps as Dispatch's own, as the listener does, and keeps a record's mark at every write of the same `CheckRunID`, so a run that only the reconcile finds holds and reddens no settlement; it drops a run of that name from any other App, which then has no place in the record. " +
				"Unset or blank, the reconcile records a `Dispatch verification` run as any other run. Each id is a whole number above 0 with no leading zero; any other entry, an empty one included, refuses startup."},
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
				" Both the server and `redeliver-webhooks` refuse an invalid value before connecting. With `DISPATCH_DEV_SIGNIN=1` and an App private key loaded, the server requires the URL to name `127.0.0.1`, `[::1]` or `localhost`."},
		{Name: "DISPATCH_GITHUB_WEB_ORIGIN", Default: "`https://github.com`", Required: "no",
			Description: "GitHub web origin whose `/login/oauth/authorize` a GitHub account link start (`POST /auth/github/start`) sends a browser to, and whose `/login/oauth/access_token` exchanges the link's code and refreshes its tokens; tests point it at a fake. An absolute http(s) origin, with no path, user, query or fragment: any other value refuses startup, naming the setting alone."},
		{Name: "DISPATCH_GITHUB_LINK_CALLBACK_URL", Required: "when people link their GitHub accounts; unset, a link start answers `503 GITHUB_LINK_UNCONFIGURED`",
			Description: "The one callback URL the GitHub App registers, which every GitHub account link names as its `redirect_uri` from whichever origin it starts at: `<DISPATCH_SERVER_URL>/auth/github/callback`. The callback exchanges nothing: it sends the browser, the code in the address's fragment, back to the origin the link started at, whose same-origin completion (`POST /auth/github/complete`) exchanges it. An absolute http(s) URL with no user, query or fragment: any other value refuses startup, naming the setting alone. Unset, a link start answers `503 GITHUB_LINK_UNCONFIGURED` and links nothing; the rest of Dispatch serves as before."},
		{Name: "DISPATCH_GITHUB_LINK_CLIENT_SECRET", Required: "when people link their GitHub accounts; unset, a link start answers `503 GITHUB_LINK_UNCONFIGURED`",
			Description: "The GitHub App's existing OAuth client secret, sent with the link's code exchange and refresh. Whitespace at either end is trimmed. Unset or blank, a link start answers `503 GITHUB_LINK_UNCONFIGURED` and sends no browser to GitHub; the rest of Dispatch serves as before. Never returned to a browser or logged."},
		{Name: "DISPATCH_REDELIVERY_HOOK", Required: "no",
			Description: "The hook the webhook redelivery sweep keeps its state under in the redelivery bucket, under keys that start with it and a dot: its cursor, its listing's progress, its back-fill marker, and the records and index entries of its deliveries, which it alone reads, decides and asks GitHub for. GitHub gives an event one GUID on every webhook it reaches, so two Apps' sweeps over one bucket need a hook each but one, or each would decide the other's delivery of an event both received and ask its own App for it, which GitHub answers 404. Unset or blank keeps the bucket's unprefixed keys, which hold the state of whichever App's sweep ran unset before, not of whatever App `DISPATCH_APP_*` names now. So a deployment that changes `DISPATCH_APP_*` to another App leaves the sweep of the App those keys belong to unset, which keeps their history, and gives the new App's sweep a hook of its own. One to 64 letters, digits, `-` and `_`, and none of `guid`, `pending`, `cursor`, `index`, `listing` and `since`; any other value refuses startup. `redeliver-webhooks` reads it too, and refuses such a value before it connects to anything."},
	},
})
