package main

var _ = declareSettingGroup(settingGroup{
	Order: 70,
	Settings: []setting{
		{Name: "DISPATCH_PROJECT_OWNER_FALLBACK", Required: "when a project has no owner: the boot refuses to serve while one has none",
			Description: "The lowercase email of a full member who has signed in. `envoy-dispatch migrate` or a step-off boot makes that person the owner of every ownerless project. If the setting is unset or does not name a full member, the release pass fails, naming each ownerless project and both repairs: this setting and `envoy-dispatch project-owner <KEY> <email>`. A value that is not a lowercase email refuses startup."},
		{Name: "DISPATCH_NEW_ISSUE_LABEL", Default: "the issue carries no label", Required: "no",
			Description: "Label an issue carries that the search bar files from the words a person typed, when those words match nothing the bar found; it is added to that issue alone."},
		{Name: "DISPATCH_NEW_ISSUE_SESSION", Default: "the issue is made and no conversation is started on it", Required: "no",
			Description: "Envoy session an issue the search bar files from a person's typed words is routed to, written as the session's own id: the bar sets the issue's route to it and posts the person's words to it as the issue's first message."},
		{Name: "DISPATCH_SPEC_ROOTS", Default: "no document is judged for the form of The Spec", Required: "no",
			Description: "Issue keys of the roots of The Spec, separated by commas. Dispatch judges the spec and Verification documents under each root, and the root's terms.md. It refuses an approval request or an approval when one of their texts breaks the form of The Spec. `backfill-block-ids` and `backfill-anchor-blocks` read it too: a settlement they run carries an approval only through the same form gate."},
		{Name: "DISPATCH_PARENT_STATUS_RULE_PROJECTS", Default: "the rule holds in no project", Required: "no",
			Description: "Comma-separated project keys. A closed issue in a listed project must have no open descendants, even in another project. A close, create or move that would break this rule receives `409 PARENT_STATUS_CONFLICT`. Reopening a child reopens its closed listed ancestors to `in_progress`. A parent can remain in Triage, Icebox or Backlog. Dispatch also checks who can change a Legion child's status or move a Legion root to Backlog. " +
				"Before any process of a release serves, the parent status repair reopens closed listed issues with open descendants: `envoy-dispatch migrate` runs it on every run, and a step-off process runs it at startup. A step-on process runs it again once its readiness gate opens. The repair changes no links, leaves every open issue alone, and logs the counts it reopened and failed to reopen. A failed read or reopen fails the migrate run, which stops the rollout, or the step-off start, so that process does not serve; the failed run writes no new receipt. Fix the failure and run it again, or remove the affected project from the setting and run it again with its rule disabled. If the open descendant should be closed or no longer belongs under the parent, close it or change its parent before retrying the repair. " +
				"List a project only after it requires proven sessions and each daemon that writes to it accepts an architect's `todo` for an unstarted child. During a rollout that adds a project, a process of the earlier setting can close a newly listed issue over an open one until it stops; the next start or migrate run repairs it. Removing a project does not require stopping the old processes first. Dispatch refuses startup, and `envoy-dispatch migrate` its run, if a key is invalid or names a project that does not exist."},
		{Name: "DISPATCH_CI_ABSENCE_WRITES", Default: "`off`", Required: "no",
			Description: "`on` allows agent results for named jobs that the listener verifies did not run. Deployment operators enable it only once the configured rollback image can read and settle these results and their supersession markers. Disable it before rolling farther back, and run the CI absence rollback procedure before that image serves."},
	},
})
