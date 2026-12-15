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
			Description: "Keys of the projects that the parent-status rule holds in, separated by commas: a closed issue of such a project has no open issue below it, at any depth and in any project. A close of an issue of such a project while an issue below it is open, and a create or a move of an open issue under a closed issue that is, or has above it, a closed issue of such a project, are refused with `409 PARENT_STATUS_CONFLICT`. A reopen of an issue moves each closed issue of such a project above it to `in_progress` in the same write, and a hold (`triage`, `icebox`, `backlog`) of a parent is never refused. At each start, Dispatch moves to `in_progress` each closed issue of such a project with an open issue below it, through the same reopen, and logs how many it moved; it changes no link and moves no open issue. List a project only once each Legion daemon that writes to it runs the engine that reads this rule. A value that is not project keys separated by commas refuses startup, and so does a key that no project has, named."},
	},
})
