package main

var _ = declareSettingGroup(settingGroup{
	Order: 130,
	Settings: []setting{
		{Name: "DISPATCH_TEST_STORES_MOVE_BATCH", Default: "`200`", Required: "no",
			Description: "How many tuples one batch of a test process's boot copies when it moves the priority store and the workflow store into the graph store, in place of the 200 a deployment copies; a positive whole number, for a test whose few rows the copy spreads over many batches. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_STORES_MOVE_STOP_AFTER", Required: "no",
			Description: "The number of the batch of that copy after whose commit a test process's boot exits non-zero, before any other statement, so a test can read a move that stopped partway and the boot that resumes it from its record; a positive whole number. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_STORES_MOVE_HOLD_FILE", Required: "no",
			Description: "A file a test process's move holds the advisory lock `stores-moved` for, before its first batch, until the file exists, so a test can read a second process wait on that lock. Set only with `DISPATCH_TEST_HOOKS=1`."},
		{Name: "DISPATCH_TEST_STORES_MOVE_SWAP_ATTEMPTS", Default: "`120`", Required: "no",
			Description: "How many attempts a test process's boot makes of the move's swap, each giving up after half a second's wait for a lock and the next after a pause of 2 seconds, before the boot exits non-zero, in place of the 120 a deployment makes; a positive whole number. Set only with `DISPATCH_TEST_HOOKS=1`."},
	},
})
