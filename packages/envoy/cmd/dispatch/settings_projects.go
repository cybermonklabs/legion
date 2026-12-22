package main

var _ = declareSettingGroup(settingGroup{
	Order: 70,
	Settings: []setting{
		{Name: "DISPATCH_PROJECT_OWNER_FALLBACK", Required: "when a project has no owner: the boot refuses to serve while one has none",
			Description: "The lowercase email of a full member who has signed in, whom the boot makes the owner of every project with no owner: a project whose default assignee had never signed in when migration `20261116015736_project_access` gave each project its default assignee as owner. Unset, or naming nobody who is a full member, the boot refuses to start naming each such project and both repairs, this setting and `envoy-dispatch project-owner <KEY> <email>`. A value that is not a lowercase email refuses startup."},
		{Name: "DISPATCH_NEW_ISSUE_LABEL", Default: "the issue carries no label", Required: "no",
			Description: "Label an issue carries that the search bar files from the words a person typed, when those words match nothing the bar found; it is added to that issue alone."},
		{Name: "DISPATCH_NEW_ISSUE_SESSION", Default: "the issue is made and no conversation is started on it", Required: "no",
			Description: "Envoy session an issue the search bar files from a person's typed words is routed to, written as the session's own id: the bar sets the issue's route to it and posts the person's words to it as the issue's first message."},
		{Name: "DISPATCH_SPEC_ROOTS", Default: "no document is judged for the form of The Spec", Required: "no",
			Description: "Issue keys of the roots of The Spec, separated by commas. Dispatch judges the spec and Verification documents under each root, and the root's terms.md. It refuses an approval request or an approval when one of their texts breaks the form of The Spec. `backfill-block-ids` and `backfill-anchor-blocks` read it too: a settlement they run carries an approval only through the same form gate."},
		{Name: "DISPATCH_PARENT_STATUS_RULE_PROJECTS", Default: "the rule holds in no project", Required: "no",
			Description: "Comma-separated project keys. A closed issue in a listed project must have no open descendants, even in another project. A close, create or move that would break this rule receives `409 PARENT_STATUS_CONFLICT`. Reopening a child reopens its closed listed ancestors to `in_progress`. A parent can remain in Triage, Icebox or Backlog. Dispatch also checks who can change a Legion child's status or move a Legion root to Backlog. " +
				"At startup, each process reopens closed listed issues with open descendants before serving. The repair changes no links, leaves every open issue alone, and logs the counts it reopened and failed to reopen. A failed read or reopen prevents the new process from serving. Fix the failure and restart, or remove the affected project from the setting and restart with its rule disabled. If the open descendant should be closed or no longer belongs under the parent, close it or change its parent before retrying the repair. " +
				"List a project only after it requires proven sessions and each daemon that writes to it accepts an architect's `todo` for an unstarted child. Before adding a project, stop or scale to zero every process that serves the earlier setting. With one replica, the `envoy-infra:gcp:Dispatch` component's `Recreate` strategy does this. Removing a project does not require stopping the old processes first. Dispatch refuses startup if a key is invalid or names a project that does not exist."},
		{Name: "DISPATCH_CREATE_TASK_PULL_REQUEST", Default: "off", Required: "no",
			Description: "Set to `on` to let Dispatch introduce `pull_request` into a plan that holds none. With `off` or unset, stored values remain readable and edits can keep them. In production, enable only after every daemon that reads plans from this Dispatch runs a release that reads the attribute. Restart Dispatch to apply the setting. Any other value refuses startup."},
		{Name: "DISPATCH_CREATE_TASK_QUALIFIED_NEEDS", Default: "off", Required: "no",
			Description: "Set to `on` to let a structured write introduce a task's `needs` on another issue in the same issue tree. With `off` or unset, stored needs remain readable and edits can keep them. In production, enable only after every daemon that reads plans from this Dispatch runs a release that supports qualified needs. Restart Dispatch to apply the setting. Any other value refuses startup."},
	},
})
