package main

var _ = declareSettingGroup(settingGroup{
	Order: 71,
	Settings: []setting{
		{Name: "DISPATCH_NEW_ISSUE_LABEL", Default: "the issue carries no label", Required: "no",
			Description: "Initial label an issue carries that the search bar files from unmatched words. A deployment setting that PUT /api/v2/settings/new-issue stores wins over this value across restarts, until DELETE /api/v2/settings/new-issue removes it."},
		{Name: "DISPATCH_NEW_ISSUE_SESSION", Default: "the issue is made and no conversation is started on it", Required: "no",
			Description: "Initial session ID for an issue the search bar files from unmatched words. The search bar routes the new issue to that session. It also sends the typed words to that session as the issue's first message through POST /api/internal/issues/{key}/search-intake, unless the reader turned on Answer card in the search bar, under Preview in Settings. While the session holds a controller role, the settings read names no session, so the search bar neither routes the issue nor sends a first message, and the relay does not send a first message to a session that holds a controller role when it sends. A deployment setting that PUT /api/v2/settings/new-issue stores wins over this value across restarts, until DELETE /api/v2/settings/new-issue removes it."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 73,
	Settings: []setting{
		{Name: "DISPATCH_PARENT_STATUS_RULE_PROJECTS", Default: "the rule holds in no project", Required: "no",
			Description: "Comma-separated project keys. A closed issue in a listed project must have no open descendants, even in another project. A close, create or move that would break this rule receives `409 PARENT_STATUS_CONFLICT`. Reopening a child reopens its closed listed ancestors to `in_progress`. A parent can remain in Triage, Icebox or Backlog. Dispatch also checks who can change a Legion child's status or move a Legion root to Backlog. " +
				"Before any process of a release serves, the parent status repair reopens closed listed issues with open descendants: `envoy-dispatch migrate` runs it on every run, and a step-off process runs it at startup. A step-on process runs it again once its readiness gate opens. The repair changes no links, leaves every open issue alone, and logs the counts it reopened and failed to reopen. A failed read or reopen fails the migrate run, which stops the rollout, or the step-off start, so that process does not serve; the failed run writes no new receipt. Fix the failure and run it again, or remove the affected project from the setting and run it again with its rule disabled. If the open descendant should be closed or no longer belongs under the parent, close it or change its parent before retrying the repair. " +
				"List a project only after it requires proven sessions and each daemon that writes to it accepts an architect's `todo` for an unstarted child. During a rollout that adds a project, a process of the earlier setting can close a newly listed issue over an open one until it stops; the next start or migrate run repairs it. Removing a project does not require stopping the old processes first. Dispatch refuses startup, and `envoy-dispatch migrate` its run, if a key is invalid or names a project that does not exist."},
	},
})
