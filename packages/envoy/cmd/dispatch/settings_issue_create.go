package main

var _ = declareSettingGroup(settingGroup{
	Order: 96,
	Settings: []setting{
		{Name: "DISPATCH_ISSUE_CREATE_SCOPE", Default: "`off`", Required: "no",
			Description: "Set to `on` to refuse issue creation, with `403 ISSUE_CREATE_SCOPE_REQUIRED`, to a credential that holds neither `person` nor `issue-create`, and to one that holds `issue-create` without `person` and names a project other than the issue's. Both issue APIs, external imports and the Legion daemon's outage route use this refusal before writing anything. Every other access, P0 and parent rule still applies. Unset or `off` preserves existing create behavior; any other value refuses startup. Leave it off until scope clients, controller grants, shared instructions and canonical child-view selection are deployed."},
		{Name: "DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION", Default: "`off`", Required: "no",
			Description: "`on` requires `architect_session` on an outside task take. While unset or `off`, only a proven daemon for the executing project that has an active native plan grant for the named run and a proven current architect may omit it. A supplied session must match the current architect in either phase. Enable enforcement after the daemons that take outside work send the field. Other values refuse startup."},
		{Name: "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS", Default: "no project", Required: "no",
			Description: "Project keys, separated by white space, whose proven Legion daemon may open its own project's outage issue through `POST /api/v2/projects/{key}/legion-outages` while `DISPATCH_ISSUE_CREATE_SCOPE` is on. The daemon's broker token never holds `issue-create`, so this grant is the only way its outage issue opens under enforcement: it covers that one route in that one project, and the same daemon's create on either issue API is still refused. With the scope on and the project not named, the opening is refused `403 ISSUE_CREATE_SCOPE_REQUIRED` and the request key is released, so the daemon's next attempt opens the issue once the project is named. A join to an outage issue already open, and an end, need no grant. A word that is no project key, or a key named twice, refuses startup."},
	},
})
