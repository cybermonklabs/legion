package main

var _ = declareSettingGroup(settingGroup{
	Order: 117,
	Settings: []setting{
		{Name: "DISPATCH_EDITOR_CODE", Default: "`off`", Required: "no",
			Description: "`on` makes the server read and write Markdown with the document editor's own code, which runs inside the server. A server refuses to start with `on` if its build does not hold that code, or if the code does not start. `off` reads and writes with the server's Go code. Any other value refuses startup."},
	},
})
