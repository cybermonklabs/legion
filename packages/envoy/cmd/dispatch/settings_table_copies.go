package main

var _ = declareSettingGroup(settingGroup{
	Order: 114,
	Settings: []setting{
		{Name: "DISPATCH_TABLE_COPIES", Default: "`on`", Required: "no",
			Description: "`on` starts each job that copies the rows of an old table into a new one and compares the two (`table_copies`), and the job that deletes the facts that repeat a link (`link_facts_deletion`), in a process with the `worker` role. `off` starts none of them: no such fact is deleted, no row from before the copy's triggers is copied or compared, and a release that asks for the proof of a copy refuses to start, unless the proof is already stored. The triggers, which copy each new write, go on in both cases. Those of `text_editions` leave to the job a text whose copy could take long, and each further text of a commit whose copies took more than half a second. With `off`, such a text waits until a job runs again."},
	},
})
