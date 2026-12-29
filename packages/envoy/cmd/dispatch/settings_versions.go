package main

var _ = declareSettingGroup(settingGroup{
	Order: 105,
	Settings: []setting{
		{Name: "DISPATCH_VERSION_PASS", Default: "`on`", Required: "no",
			Description: "`on` starts the version pass (`versions.Pass`) in a process with the `worker` role, and it takes no lease: it marks each stored document owed once, claims owed documents for 5 minutes at a time, and under each document's room lock stores every older version as a delta (`artifact_version_forms.text_form` 2) and keeps the newest and a whole text at least every 15 steps. Each call first reads the live server processes, and a call that finds one of a build before `legion-envoy-v42.0.0` (no `server_process_version_forms` row at 2) writes nothing. The pass waits 2 seconds after a call that changed rows or left claimable documents and 30 seconds otherwise, the first call included. `off` defers it: the process claims and writes nothing of the pass's, and one with the `worker` role logs `dispatch: version pass deferred` once at boot. Every version reads the same with the pass on or off, and a later process with the setting `on` takes up the documents left owed. Read once at boot; any other value refuses startup."},
		{Name: "DISPATCH_TEST_VERSION_PASS_INTERVAL", Default: "`30s`", Required: "no",
			Description: "Wait before the version pass's first call and after each call in a test process, instead of the 30 seconds before the first call and the 2 or 30 seconds after each that a deployment waits; a positive Go duration. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
