package main

var _ = declareSettingGroup(settingGroup{
	Order: 33,
	Settings: []setting{
		{Name: "DISPATCH_CREATE_HELD_PLAN_FIELDS", Default: "`off`", Required: "no",
			Description: "`on` makes this process create the fields `role`, `agent`, `model`, `fixes_defect` and `attests` of a `plan_task` block, which this release reads and otherwise does not create: an agent can then write them through the API, and the document editor offers none of them. Unset, empty or `off`, a write that brings one of them into a document that holds none of that field is refused; any other value refuses startup." +
				" Give every Dispatch process of a deployment the same value. Leave it off while a server or an open page of the deployment reads block schema version 24 or below: beside a process with it on, such a page is read-only." +
				" It may be on while a project's Legion daemon is older than `legion-v41.0.0` and so does not read the five fields, but write them only in projects whose daemon is that release or later: an older daemon passes over them without an error and runs the project's default steps for a task with `role` and no `steps`." +
				" The setting is temporary: the release that creates the five fields by default removes it."},
	},
})
