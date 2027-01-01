package main

var _ = declareSettingGroup(settingGroup{
	Order: 114,
	Settings: []setting{
		{Name: "DISPATCH_TABLE_COPIES", Default: "`on`", Required: "no",
			Description: "`on` starts each job that copies the rows of an old table into a new one and compares the two (`table_copies`), in a process with the `worker` role. `off` starts none of them: no row from before the copy's triggers is copied or compared, and a release that asks for the proof of a copy refuses to start, unless the proof is already stored. The triggers go on in both cases. They copy each new write at its commit, but leave a text whose copy could take long to the job, so with `off` that text is not copied."},
	},
})
