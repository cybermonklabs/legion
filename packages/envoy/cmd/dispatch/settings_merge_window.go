package main

var _ = declareSettingGroup(settingGroup{
	Order: 50,
	Settings: []setting{
		{Name: "DISPATCH_MERGE_WINDOW_REPOS", Required: "no",
			Description: "Comma-separated owner/name repositories whose merge-window facts Dispatch records and reconciles; empty turns the window off. Requires NATS; an invalid repository or DISPATCH_NATS_DISABLED=1 refuses startup."},
		{Name: "DISPATCH_MERGE_WINDOW_WORKER_URL", Required: "when DISPATCH_MERGE_WINDOW_REPOS is set",
			Description: "Base URL of the merge window's conflict worker (`cmd/merge-window`), an absolute http(s) URL. Required when DISPATCH_MERGE_WINDOW_REPOS names a repository. A user name, a password, an `@` after its host, a query or a fragment is refused, naming the setting alone."},
		{Name: "DISPATCH_MERGE_WINDOW_QUEUE_CAPS", Default: "no repository has a queue cap", Required: "no",
			Description: "Comma-separated `owner/name=<cap>` entries, each repository one DISPATCH_MERGE_WINDOW_REPOS names, its name compared without regard to case, and named once, and each cap a whole number of at least 1: the merge window frees a pull request for entry into that repository's merge queue only while the queue holds fewer entries than its cap, ready ones first, the highest delivery rank first. A repository with no entry has no cap. Any other entry refuses startup, naming the setting and the entry. `merge-window-tail` reads it too, and `GET /api/v1/merge-window/repos/{owner}/{name}/tail` plans at the cap it sets."},
		{Name: "DISPATCH_MERGE_BOT_MODES", Default: "every repository's merge bot is off", Required: "no",
			Description: "Comma-separated `owner/name=<mode>` entries, each repository one DISPATCH_MERGE_WINDOW_REPOS names, its name compared without regard to case, and named once, and each mode `off` or `print`: in print the merge bot records, at each pass of the merge window that judges the repository, the group of ready pull requests it would build where it differs from the last, and the outcome of each pull-request head that leaves the merge queue, from the queue's reads and GitHub's merge-group runs, and writes nothing to GitHub. A repository with no entry is off. Any other entry refuses startup, naming the setting and the entry."},
		{Name: "DISPATCH_CLOSE_PULL_REQUESTS", Default: "no pull request is closed", Required: "no",
			Description: "Set to `on` to close attributed pull requests of done issues, issues in backlog for at least 1 hour, and priority issues with no running Legion tree or live or unresponsive session claim after more than 7 days without a GitHub update. Each delivery reconcile pass reads at most 20 pull requests afresh and records at most 5 closes. The GitHub App installation needs `pull_requests: write`; when the close step finds the grant missing, it logs it each pass, makes no write in that repository, and does not fail the pass. Leave unset in test, development and load-run Dispatch so a process with real App credentials and its own store does not close real pull requests. Any set value other than `on` refuses startup."},
	},
})
