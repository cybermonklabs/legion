package main

var _ = declareSettingGroup(settingGroup{
	Order: 50,
	Settings: []setting{
		{Name: "DISPATCH_MERGE_WINDOW_REPOS", Required: "no",
			Description: "Comma-separated owner/name repositories whose merge-window facts Dispatch records and reconciles; empty turns the window off. Requires NATS; an invalid repository or DISPATCH_NATS_DISABLED=1 refuses startup."},
		{Name: "DISPATCH_MERGE_WINDOW_WORKER_URL", Required: "when DISPATCH_MERGE_WINDOW_REPOS is set",
			Description: "Base URL of the merge window's conflict worker (`cmd/merge-window`), an absolute http(s) URL. Required when DISPATCH_MERGE_WINDOW_REPOS names a repository. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_CLOSE_PULL_REQUESTS", Default: "no pull request is closed", Required: "no",
			Description: "Set to `on` to close attributed pull requests of done issues, issues in backlog for at least 1 hour, and priority issues with no running Legion tree or live or unresponsive session claim after more than 7 days without a GitHub update. Each delivery reconcile pass reads at most 20 pull requests afresh and records at most 5 closes. The GitHub App installation needs `pull_requests: write`; when the close step finds the grant missing, it logs it each pass, makes no write in that repository, and does not fail the pass. Leave unset in test, development and load-run Dispatch so a process with real App credentials and its own store does not close real pull requests. Any set value other than `on` refuses startup."},
	},
})
