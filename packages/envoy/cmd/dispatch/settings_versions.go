package main

var _ = declareSettingGroup(settingGroup{
	Order: 106,
	Settings: []setting{
		{Name: "DISPATCH_VERSION_PASS", Default: "`on`", Required: "no",
			Description: "`on` starts the version pass (`versions.Pass`) in a process with the `worker` role, and it takes no lease: it marks each stored document owed once, claims owed documents for 5 minutes at a time, and under each document's room lock stores every older version as a delta (`artifact_version_forms.text_form` 2) and keeps the newest and a whole text at least every 15 steps. Each call first reads the live server processes, and a call that finds one of a build before `legion-envoy-v42.0.0` (no `server_process_version_forms` row at 2) writes nothing. The pass waits 2 seconds after a call that changed rows or left claimable documents and 30 seconds otherwise, the first call included. `off` defers it: the process claims and writes nothing of the pass's, and one with the `worker` role logs `dispatch: version pass deferred` once at boot. Every version reads the same with the pass on or off, and a later process with the setting `on` takes up the documents left owed. Read once at boot; any other value refuses startup."},
		{Name: "DISPATCH_VERSION_FOLD", Default: "`off`", Required: "no",
			Description: "`on` starts the version fold (`versions.Fold`) in a process with the `worker` role, and it takes no lease: in each document of a project with at least 100 old versions it moves the search words of the old versions, 20 versions at a time, into a section that holds each word once (`artifact_version_sections`). It claims documents for 5 minutes at a time, and leaves one for later where another transaction holds a lock that it needs. It waits 2 seconds after a call that folded versions and 30 seconds otherwise, the first call included. `off` starts no fold: what is folded stays so and is read as before. Set `on` only once every server process, and the release that a rollback would bring back, holds migration `20270102060002_version_words_folded`, because an earlier release finds the same versions in a search at a past time but takes longer."},
	},
})
