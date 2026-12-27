package main

import (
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
	cursorFillBatchSetting: func(t *testing.T) {
		refusedWith(t, map[string]string{cursorFillBatchSetting: "16"}, "DISPATCH_TEST_HOOKS=1 required")
		refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", cursorFillBatchSetting: "0"}, "expected a positive integer")
		if boot := resolveWith(t, map[string]string{}); boot.CursorFillBatchSize != 0 {
			t.Fatalf("default cursor-fill batch override = %d; want 0 to keep the production batch", boot.CursorFillBatchSize)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", cursorFillBatchSetting: "16"}); boot.CursorFillBatchSize != 16 {
			t.Fatalf("cursor-fill batch override = %d; want 16", boot.CursorFillBatchSize)
		}
	},
})
