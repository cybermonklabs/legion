package main

var _ = declareSettingGroup(settingGroup{
	Order: 900,
	Settings: []setting{
		{Name: "DISPATCH_SEARCH_FILL", Default: "`on`", Required: "no",
			Description: "`on` starts the keyword fill, which writes `search_text_versions`, the keyword table of each past version of the searchable text, from the event log while the server serves, and after each fill pass the spec vector pass, which narrows each issue version that a later version of the same issue replaced and marks it in `search_text_versions_spec`; `off` defers both: the process starts no fill, takes no hold, narrows nothing and writes no row of that table, its cursor or its marks, and logs `dispatch: the keyword fill is deferred; this process fills no keyword table` once at boot, with whether that table and its cursor each hold a row (`none`, `some`, or `unknown` with the read's error, which never stops the boot). A search at a past time reads the table only at a cut the fill has reached, so with the fill off it answers each cut up to the reach the fill stored and refuses a later one, and the present search answers alike either way. Read once at boot; any other value refuses startup."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1490,
	Settings: []setting{
		{Name: "DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT", Default: "`5s`", Required: "no",
			Description: "The lock timeout of each read a test process booted with `DISPATCH_SEARCH_FILL=off` makes of the tables the keyword fill writes, in place of the five seconds a deployment waits; the statement timeout stays one second past it and the client's deadline four seconds past that, unless `DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT` sets the deadline, so a lock wait still ends with Postgres's lock timeout and a read that runs on with its statement timeout. A Go duration of at least `1ms`, since the reads send it to Postgres in whole milliseconds and Postgres reads `0ms` as no lock timeout, for an end-to-end test only and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_READ_TIMEOUT", Default: "`10s`, four seconds past the statement timeout", Required: "no",
			Description: "How long a test process booted with `DISPATCH_SEARCH_FILL=off` waits on its own deadline for each read of whether a table the keyword fill writes holds a row, in place of the four seconds past the statement timeout a deployment waits (ten seconds in all at a deployment's lock timeout); Postgres's own lock timeout (`DISPATCH_TEST_SEARCH_FILL_LOCK_TIMEOUT`) and statement timeout still end the read at the server. A Go duration longer than the statement timeout, for an end-to-end test that stages it past its run so that only Postgres ends the read, and never a real deployment. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1510,
	Settings: []setting{
		{Name: "DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY", Default: "`10s`", Required: "no",
			Description: "How often a test process's keyword fill, standing by, tries for the fill's hold with no wake, in place of the ten seconds a deployment waits; a positive Go duration of at most `10s`, so a test shortens the retry and never lengthens it, for an end-to-end test that watches a process over several retries. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD", Required: "no",
			Description: "Set to `1` to use a shorter keyword-fill hold in failover tests. The processes still take, renew, and lose the hold in PostgreSQL. Requires `DISPATCH_TEST_HOOKS=1`."},
	},
})

var _ = declareSettingGroup(settingGroup{
	Order: 1540,
	Settings: []setting{
		{Name: "DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT", Default: "`5s`", Required: "no",
			Description: "How long a test process's keyword fill may take to release its hold as the process stops, in place of the five seconds (the hold's renewal interval) a deployment allows; a positive Go duration of at most `5s`, the renewal interval, which bounds every release whatever the value, so a longer one is refused at boot; for an end-to-end test whose database stops answering at shutdown, which waits the release out. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
