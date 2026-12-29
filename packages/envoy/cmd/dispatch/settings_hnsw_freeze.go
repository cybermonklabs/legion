package main

import (
	"math"
)

var _ = declareSettingGroup(settingGroup{
	Order: 1460,
	Settings: []setting{
		{Name: "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", Default: "the server's `autovacuum_freeze_max_age` minus 50000000", Required: "no",
			Integer:     &integerRule{Min: 1, Max: math.MaxInt64, Expected: "a positive int64 age"},
			Description: "Absolute transaction-ID age above which a test process freezes an HNSW heap. A positive int64, only with `DISPATCH_TEST_HOOKS=1`, never in a deployment."},
		{Name: "DISPATCH_TEST_HNSW_FREEZE_INTERVAL", Default: "`1h`", Required: "no",
			Description: "Fixed cadence of a test process's HNSW freeze pass, with its first tick at startup. A positive Go duration at most `1h`, only with `DISPATCH_TEST_HOOKS=1`, never in a deployment."},
	},
})
