package main

var _ = declareSettingGroup(settingGroup{
	Order: 94,
	Settings: []setting{
		{Name: "DISPATCH_SEARCH_FILL", Default: "`on`", Required: "no",
			Description: "`on` starts the keyword fill, which writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log while the server serves, and after each fill pass the spec vector pass, which narrows each issue version that a later version of the same issue replaced and marks it in `search_text_versions_spec`; `off` defers both: the process starts no fill, takes no hold, narrows nothing and writes no row of that table, its cursor or its marks, and logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once at boot, with whether that table and its cursor each hold a row (`none`, `some`, or `unknown` with the read's error, which never stops the boot). A search at a past time reads the table only at a cut the fill has reached, so with the fill off it answers each cut up to the reach the fill stored and refuses a later one, and the present search answers alike either way. Read once at boot; any other value refuses startup."},
	},
})
