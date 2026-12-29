package main

import (
	"fmt"
	"testing"
	"time"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	migrateTestRetryBudgetSetting: func(t *testing.T) {
		refusedWith(t, map[string]string{migrateTestRetryBudgetSetting: "6s"}, "DISPATCH_TEST_HOOKS=1 required")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", migrateTestRetryBudgetSetting: "0s"}, "expected a positive Go duration")
		if boot := resolveWith(t, map[string]string{}); boot.MigrateTestRetryBudget != 0 {
			t.Errorf("default migration retry budget = %s; want the zero value that keeps production's", boot.MigrateTestRetryBudget)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", migrateTestRetryBudgetSetting: "6s"}); boot.MigrateTestRetryBudget != 6*time.Second {
			t.Errorf("migration retry budget = %s; want 6s", boot.MigrateTestRetryBudget)
		}
	},
	"DISPATCH_TEST_DB_SAMPLE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.DBSampleInterval != 0 {
			t.Errorf("DISPATCH_TEST_DB_SAMPLE_INTERVAL unset: DBSampleInterval = %v, want zero", boot.DBSampleInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":              "1",
			"DISPATCH_TEST_DB_SAMPLE_INTERVAL": quick.String(),
		})
		if boot.DBSampleInterval != quick {
			t.Errorf("DISPATCH_TEST_DB_SAMPLE_INTERVAL: DBSampleInterval = %v, want %v", boot.DBSampleInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DB_SAMPLE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DB_SAMPLE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DB_SAMPLE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_DB_SIZE_INTERVAL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.DBSizeInterval != 0 {
			t.Errorf("DISPATCH_TEST_DB_SIZE_INTERVAL unset: DBSizeInterval = %v, want zero", boot.DBSizeInterval)
		}
		const quick = 2 * time.Second
		boot := resolveWith(t, map[string]string{
			"DISPATCH_TEST_HOOKS":            "1",
			"DISPATCH_TEST_DB_SIZE_INTERVAL": quick.String(),
		})
		if boot.DBSizeInterval != quick {
			t.Errorf("DISPATCH_TEST_DB_SIZE_INTERVAL: DBSizeInterval = %v, want %v", boot.DBSizeInterval, quick)
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_DB_SIZE_INTERVAL": invalid},
				fmt.Sprintf("DISPATCH_TEST_DB_SIZE_INTERVAL=%q (expected a positive Go duration)", invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_DB_SIZE_INTERVAL": "1s"}, "DISPATCH_TEST_HOOKS=1 required")
	},
	"DISPATCH_TEST_DB_SIZE_RETRY": func(t *testing.T) {
		const name = "DISPATCH_TEST_DB_SIZE_RETRY"
		if boot := resolveWith(t, nil); boot.DBSizeRetry != 0 {
			t.Errorf("%s unset: DBSizeRetry = %v, want zero for the production default", name, boot.DBSizeRetry)
		}
		for _, valid := range []time.Duration{time.Second, time.Minute} {
			boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: valid.String()})
			if boot.DBSizeRetry != valid {
				t.Errorf("%s=%s: DBSizeRetry = %v", name, valid, boot.DBSizeRetry)
			}
			if boot.DBSizeInterval != 0 {
				t.Errorf("%s changed the ordinary size interval to %s", name, boot.DBSizeInterval)
			}
		}
		for _, invalid := range []string{"not-a-duration", "-1s", "0s"} {
			refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: invalid},
				fmt.Sprintf("%s=%q (expected a positive Go duration)", name, invalid))
		}
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", name: "61s"}, "expected at most 1m0s")
		refusedWith(t, map[string]string{name: "1s"}, "DISPATCH_TEST_HOOKS=1 required with "+name)
	},
})
